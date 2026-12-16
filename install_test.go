package main

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

const fakeProgram = "#!/bin/sh\necho mobilenext version 1.2.3\n"

// release is a fake download page that offers version 1.2.3 as the latest.
type release struct {
	checksums func(zip []byte, name string) string
	program   string
}

func listed(zip []byte, name string) string {
	sum := sha256.Sum256(zip)
	// A line for a longer name must not be taken for this one.
	return strings.Repeat("0", 64) + "  other-" + name + "\n" + hex.EncodeToString(sum[:]) + "  " + name + "\n"
}

func (r release) serve(t *testing.T) string {
	t.Helper()
	var packed bytes.Buffer
	archive := zip.NewWriter(&packed)
	file, err := archive.Create("mobilenext")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.Write([]byte(r.program)); err != nil {
		t.Fatal(err)
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}

	name := ""
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		const files = "/download/v1.2.3/"
		switch {
		case req.URL.Path == "/latest":
			http.Redirect(w, req, "/tag/v1.2.3", http.StatusFound)
		case req.URL.Path == "/tag/v1.2.3":
		case req.URL.Path == files+"checksums.txt" && r.checksums != nil:
			// Every platform's zip is the same here, so the name is the one of this machine.
			_, _ = w.Write([]byte(r.checksums(packed.Bytes(), name)))
		case strings.HasSuffix(req.URL.Path, ".zip") && req.URL.Path == files+name:
			_, _ = w.Write(packed.Bytes())
		default:
			http.NotFound(w, req)
		}
	}))
	t.Cleanup(server.Close)
	name = "mobilenext-1.2.3-" + strings.Replace(runtime.GOOS, "darwin", "macos", 1) + "-" + runtime.GOARCH + ".zip"
	return server.URL
}

// install runs install.sh in a home of its own and returns that home and what it said.
func install(t *testing.T, releases string, env ...string) (string, string, error) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("install.sh is for macOS and Linux")
	}
	home := t.TempDir()
	cmd := exec.Command("sh", "install.sh")
	cmd.Env = append([]string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + home, "SHELL=/bin/zsh", "MOBILENEXT_RELEASES_URL=" + releases,
	}, env...)
	output, err := cmd.CombinedOutput()
	return home, string(output), err
}

func TestInstallPutsTheLatestReleaseOnThePath(t *testing.T) {
	releases := release{checksums: listed, program: fakeProgram}.serve(t)
	home, output, err := install(t, releases)
	if err != nil {
		t.Fatalf("%v\n%s", err, output)
	}
	dir := filepath.Join(home, ".mobilenext", "bin")
	version, err := exec.Command(filepath.Join(dir, "mobilenext"), "--version").Output()
	if err != nil || string(version) != "mobilenext version 1.2.3\n" {
		t.Fatalf("version = %q, err = %v", version, err)
	}
	if left, _ := os.ReadDir(dir); len(left) != 1 {
		t.Errorf("left behind in %s: %v", dir, left)
	}
	profile, err := os.ReadFile(filepath.Join(home, ".zshrc"))
	if err != nil || !strings.Contains(string(profile), `/.mobilenext/bin:$PATH"`) {
		t.Fatalf("profile = %q, err = %v", profile, err)
	}

	// Installing again, as an upgrade does, adds no second line.
	if _, output, err := install(t, releases, "HOME="+home); err != nil {
		t.Fatalf("%v\n%s", err, output)
	}
	if again, _ := os.ReadFile(filepath.Join(home, ".zshrc")); !bytes.Equal(again, profile) {
		t.Errorf("profile = %q", again)
	}
}

func TestInstallTakesAVersionAndAFolder(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "some tools")
	home, output, err := install(t, release{checksums: listed, program: fakeProgram}.serve(t),
		"MOBILENEXT_VERSION=v1.2.3", "MOBILENEXT_INSTALL_DIR="+dir, "MOBILENEXT_NO_MODIFY_PATH=1")
	if err != nil {
		t.Fatalf("%v\n%s", err, output)
	}
	if _, err := os.Stat(filepath.Join(dir, "mobilenext")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(home, ".zshrc")); err == nil {
		t.Error("the profile was changed")
	}
}

func TestInstallKeepsTheOldVersionWhenTheNewOneIsNotRight(t *testing.T) {
	for name, tt := range map[string]struct {
		release release
		env     string
		says    string
	}{
		"no checksums": {release{program: fakeProgram}, "", "no checksums.txt"},
		"not listed": {release{program: fakeProgram, checksums: func(_ []byte, name string) string {
			return strings.Repeat("0", 64) + "  other-" + name + "\n"
		}}, "", "does not list"},
		"wrong checksum": {release{program: fakeProgram, checksums: func(_ []byte, name string) string {
			return strings.Repeat("0", 64) + "  " + name + "\n"
		}}, "", "does not match"},
		"does not run":    {release{program: "#!/bin/sh\nexit 1\n", checksums: listed}, "", "does not run"},
		"not a version":   {release{program: fakeProgram, checksums: listed}, "MOBILENEXT_VERSION=../evil", "is not a version"},
		"no such version": {release{program: fakeProgram, checksums: listed}, "MOBILENEXT_VERSION=9.9.9", "no checksums.txt"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			program := filepath.Join(dir, "mobilenext")
			if err := os.WriteFile(program, []byte("old"), 0o700); err != nil {
				t.Fatal(err)
			}
			_, output, err := install(t, tt.release.serve(t), "MOBILENEXT_INSTALL_DIR="+dir, tt.env)
			if err == nil || !strings.Contains(output, tt.says) {
				t.Errorf("err = %v, want %q in:\n%s", err, tt.says, output)
			}
			if content, _ := os.ReadFile(program); string(content) != "old" {
				t.Errorf("the old version was replaced by %q", content)
			}
			if left, _ := os.ReadDir(dir); len(left) != 1 {
				t.Errorf("left behind: %v", left)
			}
		})
	}
}
