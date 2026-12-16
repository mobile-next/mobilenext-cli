package upgrade

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
)

// The test program also plays the one that is upgraded, so this works on every system.
func TestMain(m *testing.M) {
	switch {
	case len(os.Args) > 1 && os.Args[1] == "--version":
		_, _ = fmt.Fprintln(os.Stdout, "mobilenext version 1.2.3")
	case len(os.Args) > 1 && os.Args[1] == "wait":
		_, _ = io.Copy(io.Discard, os.Stdin)
	default:
		os.Exit(m.Run())
	}
}

func TestReplaceAProgramThatRuns(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	program, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "mobilenext.exe")
	// One byte more tells the old one from the new one.
	if err := os.WriteFile(path, append(slices.Clip(program), 0), 0o700); err != nil {
		t.Fatal(err)
	}
	expect := func(files int) {
		t.Helper()
		content, err := os.ReadFile(path)
		if left, _ := os.ReadDir(dir); err != nil || len(content) != len(program) || len(left) != files {
			t.Fatalf("%d bytes, want %d; err = %v, files = %v", len(content), len(program), err, left)
		}
	}

	running := exec.Command(path, "wait")
	input, err := running.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := running.Start(); err != nil {
		t.Fatal(err)
	}
	err = Replace(t.Context(), path, program, "1.2.3")
	if err != nil {
		t.Errorf("while it runs: %v", err)
	}
	if runtime.GOOS == windows {
		expect(2)
	} else {
		expect(1)
	}

	// The next upgrade deletes what Windows kept.
	_ = input.Close()
	_ = running.Wait()
	if err := Replace(t.Context(), path, program, "1.2.3"); err != nil {
		t.Fatal(err)
	}
	expect(1)
}
