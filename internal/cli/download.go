package cli

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/spf13/cobra"
)

const (
	stdoutPath = "-"
	// newFileMode is for everyone, less the user's umask, like any file a program makes.
	newFileMode = 0o666
	ownerWrite  = 0o200
)

var errUnsafeFilename = errors.New("the stored filename cannot be used here; pass --output")

type downloadFlags struct {
	output string
	force  bool
}

type downloadResult struct {
	ID    string `json:"id"`
	Path  string `json:"path"`
	Bytes int64  `json:"bytes"`
}

func (f *downloadFlags) register(cmd *cobra.Command) {
	cmd.Flags().StringVarP(&f.output, "output", "o", "", "`path` to save to, or - for stdout")
	cmd.Flags().BoolVar(&f.force, "force", false, "replace an existing file")
}

// download is something that can be saved to a file.
type download struct {
	id   string
	name string
	size int64
	// write writes the bytes. An error means they are not to be kept.
	write func(w io.Writer) error
	// result, when set, is the JSON output for a file saved at path.
	result func(path string) any
}

// checkOutput refuses a terminal before anything is fetched.
func (f *downloadFlags) checkOutput(env *runtimeEnv) error {
	if f.output == stdoutPath && env.OutTerminal {
		return usagef("refusing to write a file to the terminal; redirect stdout")
	}
	return nil
}

func (f *downloadFlags) save(env *runtimeEnv, item *download) error {
	if f.output == stdoutPath {
		return item.write(env.Out)
	}

	path := f.output
	if path == "" {
		// The name comes from whoever made the file, so it may only name a file here.
		if !isLocalName(item.name) {
			return errUnsafeFilename
		}
		path = item.name
	}
	if err := checkTarget(path, f.force); err != nil {
		return err
	}
	if err := writeAtomically(path, f.force, item.write); err != nil {
		return err
	}
	var result any = downloadResult{ID: item.id, Path: path, Bytes: item.size}
	if item.result != nil {
		result = item.result(path)
	}
	return env.print(
		result,
		[][]string{{fmt.Sprintf("Saved %s (%s).", path, formatSize(item.size))}},
	)
}

// isLocalName reports whether name is only a file name here, one that cannot lead into
// another folder.
func isLocalName(name string) bool {
	return filepath.IsLocal(name) && filepath.Base(name) == name && name != "."
}

func checkTarget(path string, force bool) error {
	// Lstat, so that a link that leads nowhere still counts as something there.
	info, err := os.Lstat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil
	case err != nil:
		return fmt.Errorf("check %s: %w", path, err)
	case info.IsDir():
		return usagef("%s is a directory; --output needs a file path", path)
	case !force:
		return errExists(path)
	default:
		return nil
	}
}

func errExists(path string) error {
	return withHint(usagef("%s already exists", path), "pass --force to replace it, or --output to save elsewhere")
}

// writeAtomically writes next to path and then puts the file in place, so path never holds part
// of a file or bytes that failed a check. Unless replace is set, it never takes the place of a
// file, also not one that appeared while it was writing.
func writeAtomically(path string, replace bool, write func(w io.Writer) error) error {
	temp, err := createBeside(path)
	if err != nil {
		return fmt.Errorf("save file: %w", err)
	}
	defer func() { _ = os.Remove(temp.Name()) }()

	if err := errors.Join(write(temp), temp.Close()); err != nil {
		return fmt.Errorf("save file: %w", err)
	}
	if replace {
		err = os.Rename(temp.Name(), path)
	} else {
		err = placeNew(temp.Name(), path)
	}
	if errors.Is(err, fs.ErrExist) && !replace {
		return errExists(path)
	}
	if err != nil {
		return fmt.Errorf("save file: %w", err)
	}
	return nil
}

// createBeside makes a hidden file next to path with the mode path will have: that of the file
// it replaces, or what the user's umask allows. Setting it here means there is no later step
// that could fail, or leave a private file readable for a moment.
func createBeside(path string) (*os.File, error) {
	mode := fs.FileMode(newFileMode)
	if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() {
		mode = info.Mode().Perm() | ownerWrite
	}
	name := filepath.Join(filepath.Dir(path), ".mobilenext-"+rand.Text())
	return os.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode) //nolint:gosec,wrapcheck // A new name; wrapped by the caller.
}

// placeNew gives the file at temp the name path, or fails with fs.ErrExist.
func placeNew(temp, path string) error {
	// A link is made whole or not at all, and never over something else.
	err := os.Link(temp, path)
	if err == nil || errors.Is(err, fs.ErrExist) {
		return err //nolint:wrapcheck // Wrapped by the caller.
	}
	// Some file systems, such as exFAT, have no links. An empty file holds the name there.
	holder, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, newFileMode) //nolint:gosec // The user names the file.
	if err != nil {
		return err //nolint:wrapcheck // Wrapped by the caller.
	}
	_ = holder.Close()
	return os.Rename(temp, path) //nolint:wrapcheck // Wrapped by the caller.
}
