package cli

import (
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
		if !filepath.IsLocal(item.name) || filepath.Base(item.name) != item.name || item.name == "." {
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
	return env.print(
		downloadResult{ID: item.id, Path: path, Bytes: item.size},
		[][]string{{fmt.Sprintf("Saved %s (%s).", path, formatSize(item.size))}},
	)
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

// writeAtomically writes next to path and renames, so path never holds part of a file or
// bytes that failed a check. Unless replace is set, it never takes the place of a file, also
// not one that appeared while it was writing.
func writeAtomically(path string, replace bool, write func(w io.Writer) error) error {
	temp, err := os.CreateTemp(filepath.Dir(path), ".mobilenext-*")
	if err != nil {
		return fmt.Errorf("save file: %w", err)
	}
	defer func() { _ = os.Remove(temp.Name()) }()

	if err := errors.Join(write(temp), temp.Close()); err != nil {
		return fmt.Errorf("save file: %w", err)
	}

	mode, claimed, err := claim(path, replace)
	if err != nil {
		return err
	}
	if err := errors.Join(os.Chmod(temp.Name(), mode), os.Rename(temp.Name(), path)); err != nil {
		if claimed {
			_ = os.Remove(path)
		}
		return fmt.Errorf("save file: %w", err)
	}
	return nil
}

// claim makes sure path may be written, and returns the mode the file should have: its own
// when it is replaced, else what the user's umask allows. It reports whether it made an empty
// file to hold the place.
func claim(path string, replace bool) (fs.FileMode, bool, error) {
	if replace {
		if info, err := os.Stat(path); err == nil {
			return info.Mode().Perm(), false, nil
		}
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, newFileMode) //nolint:gosec // The user names the file.
	if errors.Is(err, fs.ErrExist) && !replace {
		return 0, false, errExists(path)
	}
	if err != nil {
		return 0, false, fmt.Errorf("save file: %w", err)
	}
	info, statErr := file.Stat()
	if err := errors.Join(statErr, file.Close()); err != nil {
		_ = os.Remove(path)
		return 0, false, fmt.Errorf("save file: %w", err)
	}
	return info.Mode().Perm(), true, nil
}
