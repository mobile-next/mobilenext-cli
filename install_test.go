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
	"slices"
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

func programName() string {
	if runtime.GOOS == "windows" {
		return "mobilenext.exe"
	}
	return "mobilenext"
}

func (r release) serve(t *testing.T) string {
	t.Helper()
	var packed bytes.Buffer
	archive := zip.NewWriter(&packed)
	file, err := archive.Create(programName())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.Write([]byte(r.program)); err != nil {
		t.Fatal(err)
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}

	// Both, as install.sh takes arm64 on an Apple silicon Mac where Go runs as amd64.
	start := "mobilenext-1.2.3-" + strings.Replace(runtime.GOOS, "darwin", "macos", 1)
	names := []string{start + "-amd64.zip", start + "-arm64.zip"}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		const files = "/download/v1.2.3/"
		switch {
		case req.URL.Path == "/latest":
			http.Redirect(w, req, "/tag/v1.2.3", http.StatusFound)
		case req.URL.Path == "/tag/v1.2.3":
		case req.URL.Path == "/install.ps1":
			http.ServeFile(w, req, "install.ps1")
		case req.URL.Path == files+"checksums.txt" && r.checksums != nil:
			for _, name := range names {
				_, _ = w.Write([]byte(r.checksums(packed.Bytes(), name)))
			}
		case slices.Contains(names, strings.TrimPrefix(req.URL.Path, files)):
			_, _ = w.Write(packed.Bytes())
		default:
			http.NotFound(w, req)
		}
	}))
	t.Cleanup(server.Close)
	return server.URL
}

// install runs install.sh in a home of its own and returns that home and what it said.
func install(t *testing.T, releases string, env ...string) (string, string, error) {
	t.Helper()
	return installIn(t, t.TempDir(), releases, env...)
}

// installIn is install with dir as the current folder.
func installIn(t *testing.T, dir, releases string, env ...string) (string, string, error) {
	t.Helper()
	if !slices.Contains([]string{"darwin", "linux"}, runtime.GOOS) || !slices.Contains([]string{"amd64", "arm64"}, runtime.GOARCH) {
		t.Skip("there is no release that install.sh could install here")
	}
	home := t.TempDir()
	script, err := os.Open("install.sh")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = script.Close() }()
	// On stdin, as with curl | sh.
	cmd := exec.Command("sh")
	cmd.Stdin = script
	cmd.Dir = dir
	cmd.Env = append([]string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + home, "SHELL=/bin/zsh", "MOBILENEXT_RELEASES_URL=" + releases,
		// This machine may have a real one.
		"MOBILENEXT_NO_HOMEBREW=1",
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
	if err != nil || !strings.Contains(string(profile), `/.mobilenext/bin':"$PATH"`) {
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

func TestNothingInTheNameOfTheFolderIsRun(t *testing.T) {
	releases := release{checksums: listed, program: fakeProgram}.serve(t)
	dir := filepath.Join(t.TempDir(), `it's "$(touch ran)" \ $HOME`)
	for shell, profile := range map[string]string{"sh": ".profile", "fish": ".config/fish/config.fish"} {
		home, output, err := install(t, releases, "MOBILENEXT_INSTALL_DIR="+dir, "SHELL=/bin/"+shell)
		if err != nil {
			t.Fatalf("%v\n%s", err, output)
		}
		if _, err := exec.LookPath(shell); err != nil {
			continue
		}
		cmd := exec.Command(shell, "-c", `. "$PROFILE_FILE"; mobilenext --version`)
		cmd.Dir = home
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "PROFILE_FILE=" + filepath.Join(home, profile)}
		if got, err := cmd.CombinedOutput(); err != nil || string(got) != "mobilenext version 1.2.3\n" {
			t.Errorf("%s: output = %q, err = %v", shell, got, err)
		}
		if _, err := os.Stat(filepath.Join(home, "ran")); err == nil {
			t.Errorf("%s: the name of the folder was run", shell)
		}
	}
}

func TestInstallPicksTheProfileThatBashReads(t *testing.T) {
	releases := release{checksums: listed, program: fakeProgram}.serve(t)
	for existing, onMac := range map[string]string{".bash_profile": ".bash_profile", ".profile": ".profile", "": ".bash_profile"} {
		home := t.TempDir()
		if existing != "" {
			if err := os.WriteFile(filepath.Join(home, existing), nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if _, output, err := install(t, releases, "HOME="+home, "SHELL=/bin/bash"); err != nil {
			t.Fatalf("%v\n%s", err, output)
		}
		want := ".bashrc"
		if runtime.GOOS == "darwin" {
			want = onMac
		}
		if content, err := os.ReadFile(filepath.Join(home, want)); !strings.Contains(string(content), ".mobilenext/bin") {
			t.Errorf("with %q: %s = %q, err = %v", existing, want, content, err)
		}
	}
}

func TestInstallRefusesAFolderItCannotUse(t *testing.T) {
	releases := release{checksums: listed, program: fakeProgram}.serve(t)
	taken := t.TempDir()
	if err := os.Mkdir(filepath.Join(taken, "mobilenext"), 0o700); err != nil {
		t.Fatal(err)
	}
	for dir, says := range map[string]string{
		taken:                             "is a folder",
		filepath.Join(t.TempDir(), "a:b"): "cannot be in PATH",
		t.TempDir() + "\n":                "cannot be in PATH",
	} {
		if _, output, err := install(t, releases, "MOBILENEXT_INSTALL_DIR="+dir); err == nil || !strings.Contains(output, says) {
			t.Errorf("%s: err = %v\n%s", dir, err, output)
		}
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

// fakeBrew is a folder with a brew that notes what it was asked to do, and ends with exit.
func fakeBrew(t *testing.T, exit string) (string, string) {
	t.Helper()
	dir := t.TempDir()
	calls := filepath.Join(dir, "calls")
	// It reads all of stdin, as Homebrew may.
	script := "#!/bin/sh\ncat >/dev/null\necho \"$@\" >> '" + calls + "'\nexit " + exit + "\n"
	if err := os.WriteFile(filepath.Join(dir, "brew"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return dir, calls
}

func TestInstallUsesHomebrewWhereItCan(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("Homebrew does not run as root")
	}
	releases := release{checksums: listed, program: fakeProgram}.serve(t)
	for name, tt := range map[string]struct {
		brewExit         string
		env              string
		earlier          bool
		brewed, download bool
	}{
		"there is Homebrew":   {brewExit: "0", brewed: true},
		"Homebrew fails":      {brewExit: "1", brewed: true, download: true},
		"not wanted":          {brewExit: "0", env: "MOBILENEXT_NO_HOMEBREW=1", download: true},
		"a version":           {brewExit: "0", env: "MOBILENEXT_VERSION=1.2.3", download: true},
		"an earlier download": {brewExit: "0", earlier: true, download: true},
	} {
		t.Run(name, func(t *testing.T) {
			brew, calls := fakeBrew(t, tt.brewExit)
			home := t.TempDir()
			program := filepath.Join(home, ".mobilenext", "bin", "mobilenext")
			if tt.earlier {
				if err := os.MkdirAll(filepath.Dir(program), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(program, []byte("old"), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			env := []string{"HOME=" + home, "PATH=" + brew + ":" + os.Getenv("PATH"), "MOBILENEXT_NO_HOMEBREW="}
			if tt.env != "" {
				env = append(env, tt.env)
			}
			if _, output, err := install(t, releases, env...); err != nil {
				t.Fatalf("%v\n%s", err, output)
			}

			asked, _ := os.ReadFile(calls)
			if brewed := string(asked) == "install mobile-next/tap/mobilenext\n"; brewed != tt.brewed {
				t.Errorf("brew was asked to %q", asked)
			}
			if content, _ := os.ReadFile(program); (string(content) == fakeProgram) != tt.download {
				t.Errorf("program = %q", content)
			}
			// With Homebrew alone there is nothing to add to PATH.
			if _, err := os.Stat(filepath.Join(home, ".zshrc")); (err == nil) != tt.download {
				t.Errorf("profile: %v", err)
			}
		})
	}
}

func TestInstallWithoutUnzipRunsNothingFromTheCurrentFolder(t *testing.T) {
	// Everything the script needs, but unzip. Each tool gets the real PATH back, as it can itself
	// be a script that looks for the next one.
	tools := t.TempDir()
	for _, tool := range []string{
		"awk", "basename", "cat", "chmod", "cp", "curl", "cut", "dirname", "grep", "id", "mkdir", "mktemp", "mv", "python3", "rm",
		"sed", "sha256sum", "shasum", "sysctl", "uname",
	} {
		path, err := exec.LookPath(tool)
		if tool == "python3" && err != nil {
			t.Skip("there is no python3")
		}
		if err != nil {
			continue
		}
		wrapper := "#!/bin/sh\nPATH='" + os.Getenv("PATH") + "' exec '" + path + "' \"$@\"\n"
		if err := os.WriteFile(filepath.Join(tools, tool), []byte(wrapper), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	planted := t.TempDir()
	if err := os.WriteFile(filepath.Join(planted, "zipfile.py"), []byte("open('ran', 'w')\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	releases := release{checksums: listed, program: fakeProgram}.serve(t)
	home, output, err := installIn(t, planted, releases, "PATH="+tools)
	if err != nil {
		t.Fatalf("%v\n%s", err, output)
	}
	if _, err := os.Stat(filepath.Join(planted, "ran")); err == nil {
		t.Error("ran zipfile.py from the current folder")
	}
	if content, err := os.ReadFile(filepath.Join(home, ".mobilenext", "bin", "mobilenext")); string(content) != fakeProgram {
		t.Errorf("program = %q, err = %v", content, err)
	}
}

func TestInstallIntoARelativeFolder(t *testing.T) {
	releases := release{checksums: listed, program: fakeProgram}.serve(t)
	here, elsewhere := t.TempDir(), t.TempDir()
	if err := os.Mkdir(filepath.Join(elsewhere, "tools"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, output, err := installIn(t, here, releases, "MOBILENEXT_INSTALL_DIR=tools", "CDPATH="+elsewhere); err != nil {
		t.Fatalf("%v\n%s", err, output)
	}
	if _, err := os.Stat(filepath.Join(here, "tools", "mobilenext")); err != nil {
		t.Error(err)
	}
}

func TestInstallAddsTheLineAgainWhenItWasCommentedOut(t *testing.T) {
	releases := release{checksums: listed, program: fakeProgram}.serve(t)
	home, output, err := install(t, releases)
	if err != nil {
		t.Fatalf("%v\n%s", err, output)
	}
	profile := filepath.Join(home, ".zshrc")
	content, err := os.ReadFile(profile)
	if err != nil {
		t.Fatal(err)
	}
	line := strings.TrimSpace(string(content))
	if err := os.WriteFile(profile, []byte("# "+line+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, output, err := install(t, releases, "HOME="+home); err != nil {
		t.Fatalf("%v\n%s", err, output)
	}
	if content, _ = os.ReadFile(profile); !strings.Contains(string(content), "\n"+line+"\n") {
		t.Errorf("profile = %q", content)
	}
}

func TestInstallWarnsAboutAnotherOneThatComesFirst(t *testing.T) {
	releases := release{checksums: listed, program: fakeProgram}.serve(t)
	dir, other := t.TempDir(), t.TempDir()
	dir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(other, "mobilenext"), []byte(fakeProgram), 0o700); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]bool{other + ":" + dir: true, dir + ":" + other: false} {
		_, output, err := install(t, releases, "MOBILENEXT_INSTALL_DIR="+dir, "PATH="+path+":"+os.Getenv("PATH"))
		if err != nil {
			t.Fatalf("%v\n%s", err, output)
		}
		if warned := strings.Contains(output, "Warning: "+other+"/mobilenext comes first"); warned != want {
			t.Errorf("warned = %v, want %v:\n%s", warned, want, output)
		}
	}
}
