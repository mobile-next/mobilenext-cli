package upgrade

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"
)

const (
	ownerMode = 0o700
	// oldPrefix starts the name of a replaced program that Windows did not let us delete.
	oldPrefix = ".mobilenext-old-"
	// tryTimeout is for the first start of a new program, which macOS and virus scanners check.
	tryTimeout = 30 * time.Second
)

// IsHomebrew reports whether Homebrew installed the program at path, and so has to upgrade it.
func IsHomebrew(path string) bool {
	return strings.Contains(filepath.ToSlash(path), "/Cellar/")
}

// Replace puts program, which is the given version, in place of the one at path. The old one
// stays until the new one has shown that it runs here.
func Replace(ctx context.Context, path string, program []byte, version string) error {
	// Beside the old one, because a rename only works within a file system. Windows needs the .exe.
	staged := filepath.Join(filepath.Dir(path), ".mobilenext-"+rand.Text()+filepath.Ext(path))
	defer func() { _ = os.Remove(staged) }()
	if err := os.WriteFile(staged, program, ownerMode); err != nil { //nolint:gosec // It has to run.
		return fmt.Errorf("save the new version: %w", err)
	}
	// Whoever could run the old one can run the new one.
	old, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("look at this version: %w", err)
	}
	if err := os.Chmod(staged, old.Mode().Perm()|ownerMode); err != nil {
		return fmt.Errorf("save the new version: %w", err)
	}
	if err := try(ctx, staged, version); err != nil {
		return err
	}
	if err := swap(staged, path, runtime.GOOS); err != nil {
		return fmt.Errorf("replace %s: %w", path, err)
	}
	return nil
}

func try(ctx context.Context, program, version string) error {
	ctx, cancel := context.WithTimeout(ctx, tryTimeout)
	defer cancel()
	output, err := exec.CommandContext(ctx, program, "--version").Output()
	if ctx.Err() != nil {
		return fmt.Errorf("try the new version: %w", ctx.Err())
	}
	if err != nil {
		return fmt.Errorf("%w: it does not run here: %w", ErrBadRelease, err)
	}
	if words := strings.Fields(string(output)); len(words) == 0 || words[len(words)-1] != version {
		return fmt.Errorf("%w: it is not version %s", ErrBadRelease, version)
	}
	return nil
}

// isReplaced reports whether name is, as a whole, one that swap gives to a replaced program:
// oldPrefix, the 26 characters of rand.Text and .exe.
func isReplaced(name string) bool {
	return regexp.MustCompile(`^` + regexp.QuoteMeta(oldPrefix) + `[A-Z2-7]{26}(\.exe)?$`).MatchString(name)
}

// swap puts the file at staged in place of the one at path.
func swap(staged, path, goos string) error {
	if goos != windows {
		return os.Rename(staged, path) //nolint:wrapcheck // Wrapped by the caller.
	}

	// Windows does not replace or delete a program that runs, but it does rename one. The old
	// one is then deleted by the next upgrade.
	dir := filepath.Dir(path)
	old := filepath.Join(dir, oldPrefix+rand.Text()+filepath.Ext(path))
	entries, _ := os.ReadDir(dir)
	for _, entry := range entries {
		if entry.Type().IsRegular() && isReplaced(entry.Name()) {
			_ = os.Remove(filepath.Join(dir, entry.Name()))
		}
	}
	if err := os.Rename(path, old); err != nil {
		return err //nolint:wrapcheck // Wrapped by the caller.
	}
	if err := os.Rename(staged, path); err != nil {
		return errors.Join(err, os.Rename(old, path))
	}
	_ = os.Remove(old)
	return nil
}
