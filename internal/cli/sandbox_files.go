package cli

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/mobile-next/mobilenext-cli/internal/api"
)

const (
	// maxCopyBytes is the platform's limit on a file that goes into or out of a sandbox.
	maxCopyBytes = 500 << 20
	// uploadChunk in base64 fits the megabyte that the server takes in one call.
	uploadChunk = 512 << 10
	// downloadChunk in base64 fits the half megabyte that the server sends back.
	downloadChunk = 320 << 10

	executableBits = 0o111
	// readableBits are those of the group and the others.
	readableBits = 0o044
	// ownerBits are always set: the user who pushes a file can read and replace it.
	ownerBits = 0o600
)

var (
	errCopyTooLarge = errors.New("a file copied into or out of a sandbox can be at most 500 MB")
	errCopyChanged  = errors.New("the copy does not match the original; it may have changed meanwhile")
	errCopyMissing  = errors.New("no such file in the sandbox, or not a regular file")
	errCopyOntoDir  = errors.New("the destination in the sandbox is a folder")
)

type copyResult struct {
	From  string `json:"from"`
	To    string `json:"to"`
	Bytes int64  `json:"bytes"`
}

func newSandboxPushCmd(env *runtimeEnv) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "push <local> <remote>",
		Short: "Copy a file into a sandbox",
		Long: `Copy a file into a sandbox, and check that it arrived whole. The path in the sandbox is
relative to the home of the build user, or absolute; a folder, or a path that ends with /, keeps
the filename. Missing folders are made, and an existing file is replaced.

It copies one file of at most 500 MB. For a folder, make an archive with tar first. To get source
code there, ` + "`gh repo clone`" + ` in the sandbox is faster.

JSON: {"from","to","bytes"}`,
		Example: `  mobilenext sandbox push ./signing.p12 signing.p12
  mobilenext sandbox push ./build.sh shop/`,
		Args: pathArgs("local", "remote"),
		RunE: func(cmd *cobra.Command, args []string) error {
			client, err := env.client()
			if err != nil {
				return err
			}
			shell, err := env.shell(cmd.Context(), client)
			if err != nil {
				return err
			}
			return pushFile(cmd.Context(), env, shell, args[0], args[1])
		},
	}
	sandboxFlag(env, cmd)
	return cmd
}

func newSandboxPullCmd(env *runtimeEnv) *cobra.Command {
	force := false
	cmd := &cobra.Command{
		Use:   "pull <remote> [local]",
		Short: "Copy a file out of a sandbox",
		Long: `Copy a file out of a sandbox, and check that it arrived whole. The path in the sandbox is
relative to the home of the build user, or absolute.

It is saved under its own name in the current directory, unless a local path or folder is given.
An existing file is only replaced with --force. With - as the local path the bytes go to stdout,
and nothing else does.

It copies one file of at most 500 MB. For a folder, make an archive with tar first.

JSON: {"from","to","bytes"}`,
		Example: `  mobilenext sandbox pull shop/build/Shop.ipa
  mobilenext sandbox pull build.log - | tail`,
		Args: func(cmd *cobra.Command, args []string) error {
			if len(args) > 1 {
				return pathArgs("remote", "local")(cmd, args)
			}
			return pathArgs("remote")(cmd, args)
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			flags := &downloadFlags{force: force}
			if len(args) > 1 {
				flags.output = args[1]
			}
			if err := flags.checkOutput(env); err != nil {
				return err
			}
			client, err := env.client()
			if err != nil {
				return err
			}
			shell, err := env.shell(cmd.Context(), client)
			if err != nil {
				return err
			}
			return pullFile(cmd.Context(), env, shell, args[0], flags)
		},
	}
	sandboxFlag(env, cmd)
	cmd.Flags().BoolVar(&force, "force", false, "replace an existing local file")
	return cmd
}

// pathArgs takes paths, and refuses an empty one: it is what an unset shell variable looks like.
func pathArgs(names ...string) cobra.PositionalArgs {
	count := exactArgs(names...)
	return func(cmd *cobra.Command, args []string) error {
		if err := count(cmd, args); err != nil {
			return err
		}
		for i, arg := range args {
			if arg == "" {
				return usagef("<%s> is empty", names[i])
			}
		}
		return nil
	}
}

// pushFile sends a file in parts, and puts it in place once they add up to the original. A part
// that has to be sent again replaces itself.
func pushFile(ctx context.Context, env *runtimeEnv, shell *api.Shell, from, to string) error {
	info, err := os.Stat(from)
	if err != nil {
		return fmt.Errorf("read file: %w", err)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%w: %s", api.ErrNotRegularFile, from)
	}
	if info.Size() > env.maxCopy() {
		return errCopyTooLarge
	}
	source, err := os.Open(from) //nolint:gosec // The user names the file to copy.
	if err != nil {
		return fmt.Errorf("open file: %w", err)
	}
	defer func() { _ = source.Close() }()

	dir := "/tmp/mobilenext-push-" + rand.Text()
	if _, err := runScript(ctx, shell, "mkdir -m 700 "+dir+" && reply ok\n", 1); err != nil {
		return err
	}
	// The parts are in the way of nothing, so failing to remove them is not worth a word.
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), stopTimeout)
		defer cancel()
		_, _ = shell.Run(cleanup, "rm -rf "+dir)
	}()

	env.progress("Copying " + formatSize(info.Size()) + "...")
	size, digest, err := sendParts(ctx, env, shell, source, dir)
	if err != nil {
		return err
	}
	placed, err := placeFile(ctx, shell, dir, to, filepath.Base(from), digest, copyMode(info.Mode().Perm()))
	if err != nil {
		return err
	}
	return env.print(copyResult{From: from, To: placed, Bytes: size},
		[][]string{{"Copied " + from + " to " + placed + " (" + formatSize(size) + ")."}})
}

// sendParts writes source to numbered files in dir, and returns its size and SHA-256. The
// size is checked again as it is read: a file can grow after it was looked at.
func sendParts(ctx context.Context, env *runtimeEnv, shell *api.Shell, source io.Reader, dir string) (int64, string, error) {
	digest, size := sha256.New(), int64(0)
	buffer := make([]byte, uploadChunk)
	for part := 0; ; part++ {
		n, readErr := io.ReadFull(source, buffer)
		if n > 0 {
			if size += int64(n); size > env.maxCopy() {
				return 0, "", errCopyTooLarge
			}
			_, _ = digest.Write(buffer[:n])
			name, content := fmt.Sprintf("%s/part-%06d", dir, part), base64.StdEncoding.EncodeToString(buffer[:n])
			err := repeat(ctx, env, func() error { return shell.WriteFile(ctx, name, content) })
			if err != nil {
				return 0, "", fmt.Errorf("copy into the sandbox: %w", err)
			}
		}
		if errors.Is(readErr, io.EOF) || errors.Is(readErr, io.ErrUnexpectedEOF) {
			return size, hex.EncodeToString(digest.Sum(nil)), nil
		}
		if readErr != nil {
			return 0, "", fmt.Errorf("read file: %w", readErr)
		}
	}
}

// placeFile joins the parts in dir, checks them, and moves the file to its place.
// copyMode is the mode a pushed file gets: readable to others and executable only as far as
// the original is, and never writable to them. On Windows every file looks readable to all,
// and none executable.
func copyMode(local os.FileMode) os.FileMode {
	return ownerBits | local&(readableBits|executableBits)
}

func placeFile(ctx context.Context, shell *api.Shell, dir, to, name, digest string, mode os.FileMode) (string, error) {
	const fields = 2
	slash := "0"
	if strings.HasSuffix(to, "/") {
		slash = "1"
	}
	reply, err := runScript(ctx, shell, `d=`+dir+`; to=`+remotePath(to)+`
for p in "$d"/part-*; do [ -e "$p" ] && `+decodeBase64+` < "$p"; done > "$d/file"
if [ "$(shasum -a 256 < "$d/file" | cut -d' ' -f1)" != `+digest+` ]; then reply changed ""; exit 0; fi
if [ -d "$to" ] || [ `+slash+` = 1 ]; then to="${to%/}/"`+shellQuote(name)+`; fi
if [ -d "$to" ]; then reply folder "$(printf %s "$to" | base64 | tr -d '\n')"; exit 0; fi
mkdir -p -- "$(dirname -- "$to")" && chmod `+strconv.FormatUint(uint64(mode), 8)+` "$d/file" &&
mv -f -- "$d/file" "$to" && reply ok "$(printf %s "$to" | base64 | tr -d '\n')"
`, fields)
	if err != nil {
		return "", err
	}
	if reply[0] == "changed" {
		return "", errCopyChanged
	}
	placed, err := base64.StdEncoding.DecodeString(reply[1])
	if err != nil {
		return "", fmt.Errorf("%w: %w", errScript, err)
	}
	switch reply[0] {
	case "folder":
		return "", fmt.Errorf("%w: %s", errCopyOntoDir, placed)
	case "ok":
		return string(placed), nil
	default:
		return "", fmt.Errorf("%w: %q", errScript, reply[0])
	}
}

// pullFile fetches a file in parts and checks the whole against its SHA-256.
func pullFile(ctx context.Context, env *runtimeEnv, shell *api.Shell, from string, flags *downloadFlags) error {
	const fields = 2
	source := remotePath(from)
	reply, err := runScript(ctx, shell, `f=`+source+`
if [ ! -f "$f" ]; then reply missing ""; exit 0; fi
s=$(wc -c < "$f" | tr -d ' ')
if [ "$s" -gt `+strconv.FormatInt(env.maxCopy(), 10)+` ]; then reply "$s" ""; exit 0; fi
reply "$s" "$(shasum -a 256 < "$f" | cut -d' ' -f1)"
`, fields)
	if err != nil {
		return err
	}
	if reply[0] == "missing" {
		return fmt.Errorf("%w: %s", errCopyMissing, from)
	}
	size, err := strconv.ParseInt(reply[0], 10, 64)
	if err != nil {
		return fmt.Errorf("%w: size %q", errScript, reply[0])
	}
	if size > env.maxCopy() {
		return errCopyTooLarge
	}

	name := path.Base(from)
	// An explicit - is stdout, even beside a folder of that name.
	if info, err := os.Stat(flags.output); flags.output != stdoutPath && err == nil && info.IsDir() {
		// On Windows a \ in the name would lead out of the folder.
		if !isLocalName(name) {
			return usagef("%q cannot be a file name here; give the local path in full", name)
		}
		// Not filepath.Join: it would take dir/link/.. for dir, where the system takes the
		// parent of where the link leads. The result is never -, which would be stdout.
		if !os.IsPathSeparator(flags.output[len(flags.output)-1]) {
			flags.output += string(filepath.Separator)
		}
		flags.output += name
	}
	env.progress("Copying " + formatSize(size) + "...")
	return flags.save(env, &download{
		id: from, name: name, size: size,
		write: func(w io.Writer) error { return fetchParts(ctx, env, shell, source, size, reply[1], w) },
		result: func(to string) any {
			return copyResult{From: from, To: to, Bytes: size}
		},
	})
}

func fetchParts(
	ctx context.Context, env *runtimeEnv, shell *api.Shell, source string, size int64, digest string, w io.Writer,
) error {
	got, hash := int64(0), sha256.New()
	for got < size {
		// Never more than the size looked at, for a file that grows meanwhile.
		var part []byte
		want := min(downloadChunk, size-got)
		err := repeat(ctx, env, func() error {
			reply, err := runScript(ctx, shell, fmt.Sprintf(
				`reply "$(tail -c +%d < %s | head -c %d | base64 | tr -d '\n')"`+"\n", got+1, source, want), 1)
			if err != nil {
				return err
			}
			part, err = base64.StdEncoding.DecodeString(reply[0])
			if err != nil {
				return fmt.Errorf("%w: %w", errScript, err)
			}
			return nil
		})
		if err != nil {
			return fmt.Errorf("copy out of the sandbox: %w", err)
		}
		if len(part) == 0 || int64(len(part)) > want {
			return errCopyChanged
		}
		if _, err := io.MultiWriter(w, hash).Write(part); err != nil {
			return fmt.Errorf("write file: %w", err)
		}
		got += int64(len(part))
	}
	if hex.EncodeToString(hash.Sum(nil)) != digest {
		return errCopyChanged
	}
	return nil
}

// repeat makes a call again when it fails, for calls that can be. A large file takes many, and
// one dropped connection should not cost the whole copy.
func repeat(ctx context.Context, env *runtimeEnv, call func() error) error {
	for failed := 1; ; failed++ {
		err := call()
		if err == nil || ctx.Err() != nil || failed >= maxFailedPolls {
			return err
		}
		if sleep(ctx, min(retryPause, env.pollInterval)) != nil {
			return err
		}
	}
}
