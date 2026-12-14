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
	stdoutPath       = "-"
	downloadFileMode = 0o644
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
	if err := writeAtomically(path, item.write); err != nil {
		return err
	}
	return env.print(
		downloadResult{ID: item.id, Path: path, Bytes: item.size},
		[][]string{{fmt.Sprintf("Saved %s (%s).", path, formatSize(item.size))}},
	)
}

func checkTarget(path string, force bool) error {
	info, err := os.Stat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil
	case err != nil:
		return fmt.Errorf("check %s: %w", path, err)
	case info.IsDir():
		return usagef("%s is a directory; --output needs a file path", path)
	case !force:
		return withHint(usagef("%s already exists", path), "pass --force to replace it, or --output to save elsewhere")
	default:
		return nil
	}
}

// writeAtomically writes next to path and renames, so path never holds part of a file or
// bytes that failed a check.
func writeAtomically(path string, write func(w io.Writer) error) error {
	temp, err := os.CreateTemp(filepath.Dir(path), ".mobilenext-*")
	if err != nil {
		return fmt.Errorf("save file: %w", err)
	}
	defer func() { _ = os.Remove(temp.Name()) }()

	writeErr := write(temp)
	// CreateTemp makes the file private; a download is an ordinary file.
	if err := errors.Join(writeErr, temp.Chmod(downloadFileMode), temp.Close()); err != nil {
		return fmt.Errorf("save file: %w", err)
	}
	if err := os.Rename(temp.Name(), path); err != nil {
		return fmt.Errorf("save file: %w", err)
	}
	return nil
}
