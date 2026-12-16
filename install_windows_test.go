package main

import (
	"bufio"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows/registry"
)

// buildProgram builds the CLI as the version, and returns the bytes of the program.
func buildProgram(t *testing.T, version string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "mobilenext.exe")
	if output, err := exec.Command("go", "build", "-ldflags", "-X main.version="+version, "-o", path, ".").CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, output)
	}
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(content)
}

// installPS1 runs install.ps1 as the README says to, with both PowerShells.
func installPS1(t *testing.T, shell, releases, dir string, env ...string) (string, error) {
	t.Helper()
	// Windows itself only comes with the first of the two.
	if _, err := exec.LookPath(shell); err != nil && os.Getenv("GITHUB_ACTIONS") == "" {
		t.Skipf("there is no %s", shell)
	}
	cmd := exec.Command(shell, "-NoProfile", "-ExecutionPolicy", "Bypass", "-Command", "irm "+releases+"/install.ps1 | iex")
	cmd.Dir = t.TempDir()
	cmd.Env = append(os.Environ(), "MOBILENEXT_RELEASES_URL="+releases, "MOBILENEXT_INSTALL_DIR="+dir, "MOBILENEXT_NO_MODIFY_PATH=1")
	cmd.Env = append(cmd.Env, env...)
	output, err := cmd.CombinedOutput()
	return string(output), err
}

func filesIn(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	return names
}

func expectVersion(t *testing.T, program, want string) {
	t.Helper()
	got, err := exec.Command(program, "--version").Output()
	if err != nil || strings.TrimSpace(string(got)) != "mobilenext version "+want {
		t.Fatalf("version = %q, err = %v, want %s", got, err, want)
	}
}

func TestInstallOnWindowsAlsoWhileItRuns(t *testing.T) {
	old := buildProgram(t, "1.0.0")
	releases := release{checksums: listed, program: buildProgram(t, "1.2.3")}.serve(t)
	for _, shell := range []string{"powershell", "pwsh"} {
		t.Run(shell, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "it's [some] $tools")
			program := filepath.Join(dir, "mobilenext.exe")
			if output, err := installPS1(t, shell, releases, dir); err != nil {
				t.Fatalf("%v\n%s", err, output)
			}
			expectVersion(t, program, "1.2.3")

			// An older one that waits for its input.
			if err := os.WriteFile(program, []byte(old), 0o600); err != nil {
				t.Fatal(err)
			}
			running := exec.Command(program, "auth", "login", "--with-token")
			input, err := running.StdinPipe()
			if err != nil {
				t.Fatal(err)
			}
			if err := running.Start(); err != nil {
				t.Fatal(err)
			}
			if output, err := installPS1(t, shell, releases, dir, "MOBILENEXT_VERSION=v1.2.3"); err != nil {
				t.Errorf("while it runs: %v\n%s", err, output)
			}
			expectVersion(t, program, "1.2.3")
			if files := filesIn(t, dir); len(files) != 2 {
				t.Errorf("the program that runs should still be there: %v", files)
			}

			_ = input.Close()
			_ = running.Wait()
			if output, err := installPS1(t, shell, releases, dir); err != nil {
				t.Fatalf("%v\n%s", err, output)
			}
			if files := filesIn(t, dir); len(files) != 1 {
				t.Errorf("left behind: %v", files)
			}
		})
	}
}

func TestInstallOnWindowsKeepsTheOldVersionWhenTheNewOneIsNotRight(t *testing.T) {
	good, zeros := buildProgram(t, "1.2.3"), strings.Repeat("0", 64)
	for name, tt := range map[string]struct {
		release release
		env     string
		says    string
	}{
		"no checksums": {release{program: good}, "A=", "404"},
		"not listed": {release{program: good, checksums: func(_ []byte, name string) string {
			return zeros + "  other-" + name + "\n"
		}}, "A=", "does not list"},
		"wrong checksum": {release{program: good, checksums: func(_ []byte, name string) string {
			return zeros + "  " + name + "\n"
		}}, "A=", "does not match"},
		"other version": {release{program: buildProgram(t, "1.0.5"), checksums: listed}, "A=", "does not run"},
		"not a version": {release{program: good, checksums: listed}, "MOBILENEXT_VERSION=../evil", "is not a version"},
	} {
		for _, shell := range []string{"powershell", "pwsh"} {
			t.Run(name+" "+shell, func(t *testing.T) {
				dir := t.TempDir()
				program := filepath.Join(dir, "mobilenext.exe")
				if err := os.WriteFile(program, []byte("old"), 0o600); err != nil {
					t.Fatal(err)
				}
				output, err := installPS1(t, shell, tt.release.serve(t), dir, tt.env)
				// A long message is broken into lines.
				if err == nil || !strings.Contains(strings.Join(strings.Fields(output), " "), tt.says) {
					t.Errorf("err = %v, want %q in:\n%s", err, tt.says, output)
				}
				if content, _ := os.ReadFile(program); string(content) != "old" || len(filesIn(t, dir)) != 1 {
					t.Errorf("program = %.20q, files = %v", content, filesIn(t, dir))
				}
			})
		}
	}
}

// borrowUserPath opens the registry key with the PATH of the user, and puts the PATH back when
// the test ends. It only runs where CI says that the machine is thrown away.
func borrowUserPath(t *testing.T) registry.Key {
	t.Helper()
	if os.Getenv("TEST_CHANGES_USER_PATH") != "1" {
		t.Skip("it changes the PATH of the user")
	}
	key, err := registry.OpenKey(registry.CURRENT_USER, "Environment", registry.QUERY_VALUE|registry.SET_VALUE)
	if err != nil {
		t.Fatal(err)
	}
	before, _, err := key.GetStringValue("Path")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := errors.Join(key.SetExpandStringValue("Path", before), key.Close()); err != nil {
			t.Errorf("the PATH is not what it was: %v", err)
		}
	})
	return key
}

func TestInstallOnWindowsAddsToThePath(t *testing.T) {
	key := borrowUserPath(t)
	const variable = `%USERPROFILE%\of-the-user`
	if err := key.SetExpandStringValue("Path", variable); err != nil {
		t.Fatal(err)
	}

	releases := release{checksums: listed, program: buildProgram(t, "1.2.3")}.serve(t)
	dir := t.TempDir()
	for _, shell := range []string{"powershell", "pwsh", "powershell"} {
		output, err := installPS1(t, shell, releases, dir, "MOBILENEXT_NO_MODIFY_PATH=")
		if err != nil {
			t.Fatalf("%v\n%s", err, output)
		}
		got, kind, err := key.GetStringValue("Path")
		if err != nil || got != dir+";"+variable || kind != registry.EXPAND_SZ {
			t.Fatalf("%s: path = %q, kind = %d, err = %v", shell, got, kind, err)
		}
		if strings.Contains(output, "Warning") {
			t.Errorf("%s: %s", shell, output)
		}
	}

	// Another one in front of it.
	other := t.TempDir()
	if err := os.WriteFile(filepath.Join(other, "mobilenext.exe"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := key.SetExpandStringValue("Path", other+";"+dir); err != nil {
		t.Fatal(err)
	}
	output, err := installPS1(t, "powershell", releases, dir, "MOBILENEXT_NO_MODIFY_PATH=")
	if err != nil || !strings.Contains(output, "Warning: "+other+`\mobilenext.exe comes first`) {
		t.Errorf("err = %v\n%s", err, output)
	}
}

// With irm | iex the script runs in the session of the caller, and must leave it as it was.
func TestInstallOnWindowsLeavesTheSessionAlone(t *testing.T) {
	borrowUserPath(t)
	releases := release{checksums: listed, program: buildProgram(t, "1.2.3")}.serve(t)
	cmd := exec.Command("powershell", "-NoProfile", "-ExecutionPolicy", "Bypass", "-Command",
		"[Net.ServicePointManager]::SecurityProtocol = 'Tls11'; irm "+releases+"/install.ps1 | iex; mobilenext --version; "+
			"\"after: $ErrorActionPreference [$version] [$dir] $([Net.ServicePointManager]::SecurityProtocol)\"")
	cmd.Env = append(os.Environ(), "MOBILENEXT_RELEASES_URL="+releases, "MOBILENEXT_INSTALL_DIR="+t.TempDir(), "MOBILENEXT_NO_MODIFY_PATH=")
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, output)
	}
	// The terminal it ran in can use it at once.
	if !strings.Contains(string(output), "mobilenext version 1.2.3") {
		t.Errorf("not found right after the installation:\n%s", output)
	}
	last := ""
	for lines := bufio.NewScanner(strings.NewReader(string(output))); lines.Scan(); {
		last = lines.Text()
	}
	if last != "after: Continue [] [] Tls11" {
		t.Errorf("last line = %q", last)
	}
}
