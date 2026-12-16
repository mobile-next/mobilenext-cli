package cli

import (
	"archive/zip"
	"bytes"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const newProgram = "#!/bin/sh\necho mobilenext version 1.1.0\n"

// releasePage offers version 1.1.0 of program as the latest.
func releasePage(t *testing.T, program, checksum string) *fakeAPI {
	t.Helper()
	var packed bytes.Buffer
	archive := zip.NewWriter(&packed)
	file, err := archive.Create("mobilenext")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.Write([]byte(program)); err != nil {
		t.Fatal(err)
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	if checksum == "" {
		checksum = digestOf(packed.String())
	}

	name := "mobilenext-1.1.0-" + strings.Replace(runtime.GOOS, "darwin", "macos", 1) + "-" + runtime.GOARCH + ".zip"
	return newFakeAPI(t, map[string]http.HandlerFunc{
		"HEAD /latest":                       http.RedirectHandler("/tag/v1.1.0", http.StatusFound).ServeHTTP,
		"GET /download/v1.1.0/checksums.txt": respond(http.StatusOK, checksum+"  "+name+"\n"),
		"GET /download/v1.1.0/" + name:       respond(http.StatusOK, packed.String()),
	})
}

// installed is version of the CLI in a folder of its own.
func installed(t *testing.T, releases *fakeAPI, version string) terminal {
	t.Helper()
	program := filepath.Join(t.TempDir(), "mobilenext")
	if err := os.WriteFile(program, []byte("old"), 0o755); err != nil {
		t.Fatal(err)
	}
	return terminal{
		version: version, releases: releases.URL, program: program,
		env: map[string]string{"XDG_CONFIG_HOME": t.TempDir()},
	}
}

func (tt terminal) expectProgram(t *testing.T, want string) {
	t.Helper()
	if content, err := os.ReadFile(tt.program); string(content) != want {
		t.Fatalf("program = %q, err = %v", content, err)
	}
	if left, _ := os.ReadDir(filepath.Dir(tt.program)); len(left) != 1 {
		t.Fatalf("left behind: %v", left)
	}
}

func TestUpgradeReplacesTheProgram(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the new program is a shell script")
	}
	user := installed(t, releasePage(t, newProgram, ""), "1.0.0")

	got := user.run("upgrade", "--check")
	got.expectExit(t, exitOK)
	if got.stdout != `{"version":"1.0.0","latest":"1.1.0","upgradeAvailable":true,"upgraded":false}`+"\n" {
		t.Fatalf("stdout = %s", got.stdout)
	}
	user.expectProgram(t, "old")

	got = user.run("upgrade")
	got.expectExit(t, exitOK)
	if got.stdout != `{"version":"1.1.0","latest":"1.1.0","upgradeAvailable":false,"upgraded":true}`+"\n" {
		t.Fatalf("stdout = %s", got.stdout)
	}
	user.expectProgram(t, newProgram)
	if info, err := os.Stat(user.program); err != nil || info.Mode().Perm() != 0o755 {
		t.Fatalf("info = %v, err = %v", info, err)
	}

	user.version = "1.1.0"
	expectContains(t, user.run("upgrade").stdout, `"upgraded":false`)
}

func TestUpgradeKeepsTheProgramWhenTheNewOneIsNotRight(t *testing.T) {
	for name, tt := range map[string]struct{ program, checksum, says string }{
		"wrong checksum": {newProgram, strings.Repeat("0", 64), "does not match"},
		"does not run":   {"#!/bin/sh\nexit 1\n", "", "does not run here"},
		"other version":  {"#!/bin/sh\necho mobilenext version 1.0.5\n", "", "not version 1.1.0"},
	} {
		if runtime.GOOS == "windows" && tt.checksum == "" {
			continue
		}
		user := installed(t, releasePage(t, tt.program, tt.checksum), "1.0.0")
		got := user.run("upgrade")
		got.expectExit(t, exitFailure)
		if !strings.Contains(got.stderr, tt.says) || !strings.Contains(got.stderr, `"code":"bad_release"`) {
			t.Errorf("%s: stderr = %s", name, got.stderr)
		}
		user.expectProgram(t, "old")
	}
}

func TestUpgradeLeavesOtherInstallationsAlone(t *testing.T) {
	releases := releasePage(t, newProgram, "")
	fromSource := installed(t, releases, "1.0.0-3-gabcdef")
	got := fromSource.run("upgrade")
	got.expectExit(t, exitFailure)
	expectContains(t, got.stderr, "built from source")

	brewed := installed(t, releases, "1.0.0")
	brewed.program = "/opt/homebrew/Cellar/mobilenext/1.0.0/bin/mobilenext"
	got = brewed.run("upgrade")
	got.expectExit(t, exitConflict)
	expectContains(t, got.stderr, "brew upgrade mobilenext")
	if strings.Contains(releases.routes(), "GET") {
		t.Errorf("downloaded something: %s", releases.routes())
	}
}

func TestANewerVersionIsAnnouncedOnceADay(t *testing.T) {
	const notice = "mobilenext 1.1.0 is available, and this is 1.0.0. Upgrade with: mobilenext upgrade\n"
	releases := releasePage(t, newProgram, "")
	user := installed(t, releases, "1.0.0")
	user.interactive = true

	// In front of the error, which is the last line.
	got := user.run("app", "list")
	got.expectExit(t, exitAuth)
	if !strings.HasPrefix(got.stderr, notice+"Error: ") {
		t.Fatalf("stderr = %q", got.stderr)
	}
	if again := user.run("app", "list"); strings.Contains(again.stderr, "available") || releases.routes() != "HEAD /latest" {
		t.Fatalf("stderr = %q, requests = %s", again.stderr, releases.routes())
	}

	// A day later, and after a clock that was wrong.
	dir := filepath.Join(user.env["XDG_CONFIG_HOME"], "mobilenext")
	for _, last := range []string{"2026-01-01", "2999-01-01"} {
		marks, err := filepath.Glob(filepath.Join(dir, updateCheckPrefix+"*"))
		if err != nil || len(marks) != 1 {
			t.Fatalf("marks = %v, err = %v", marks, err)
		}
		if err := os.Rename(marks[0], filepath.Join(dir, updateCheckPrefix+last)); err != nil {
			t.Fatal(err)
		}
		expectContains(t, user.run("app", "list").stderr, notice)
	}
}

func TestOnlyOneOfManyCommandsChecks(t *testing.T) {
	user := installed(t, releasePage(t, newProgram, ""), "1.0.0")
	var claims atomic.Int32
	var group sync.WaitGroup
	for range 20 {
		group.Go(func() {
			env := &runtimeEnv{Streams: Streams{Getenv: func(name string) string { return user.env[name] }}}
			if env.claimUpdateCheck() {
				claims.Add(1)
			}
		})
	}
	group.Wait()
	if claims.Load() != 1 {
		t.Fatalf("%d commands check", claims.Load())
	}
}

func TestWhoHearsAboutANewerVersion(t *testing.T) {
	for name, tt := range map[string]struct {
		interactive bool
		env         string
		version     string
		command     string
		want        bool
	}{
		"a person":           {true, "", "1.0.0", "app list", true},
		"an agent":           {false, "CLAUDECODE", "1.0.0", "app list", true},
		"a script":           {false, "", "1.0.0", "app list", false},
		"CI":                 {true, "CI", "1.0.0", "app list", false},
		"turned off":         {true, noUpdateCheckEnv, "1.0.0", "app list", false},
		"built from source":  {true, "", "dev", "app list", false},
		"the latest":         {true, "", "1.1.0", "app list", false},
		"a sandbox's stderr": {true, "", "1.0.0", "sandbox exec true", false},
		"shell completion":   {true, "", "1.0.0", "completion zsh", false},
		"completing a word":  {true, "", "1.0.0", "__complete app l", false},
	} {
		user := installed(t, releasePage(t, newProgram, ""), tt.version)
		user.interactive = tt.interactive
		user.env[tt.env] = "1"
		got := user.run(strings.Fields(tt.command)...)
		if heard := strings.Contains(got.stderr, "1.1.0 is available"); heard != tt.want {
			t.Errorf("%s: heard = %v, stderr = %q", name, heard, got.stderr)
		}
	}
}

func TestADownloadPageThatDoesNotAnswerHoldsNobodyUp(t *testing.T) {
	stuck := make(chan struct{})
	releases := newFakeAPI(t, map[string]http.HandlerFunc{"HEAD /latest": func(http.ResponseWriter, *http.Request) { <-stuck }})
	defer close(stuck)
	user := installed(t, releases, "1.0.0")
	user.interactive = true

	start := time.Now()
	user.run("app", "list").expectExit(t, exitAuth)
	if took := time.Since(start); took > updateCheckTimeout-time.Second {
		t.Fatalf("took %s", took)
	}
}

func TestOutputThatIsReadByAScriptGetsNoNotice(t *testing.T) {
	for _, tt := range []struct{ out, err, want bool }{{true, true, true}, {false, true, false}, {true, false, false}} {
		env := &runtimeEnv{Streams: Streams{
			OutTerminal: tt.out, ErrTerminal: tt.err, Getenv: func(string) string { return "" },
		}}
		if got := env.wantsUpdateNotice(); got != tt.want {
			t.Errorf("stdout in a terminal: %v, stderr: %v: notice = %v", tt.out, tt.err, got)
		}
	}
}

func TestTheUpdateCheckOnlyDeletesItsOwnMarks(t *testing.T) {
	config := t.TempDir()
	dir := filepath.Join(config, "mobilenext")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"update-check-2026-01-01", "update-check-backup.json"} {
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	env := &runtimeEnv{Streams: Streams{Getenv: func(string) string { return config }}}
	if !env.claimUpdateCheck() {
		t.Fatal("no check")
	}
	if _, err := os.Stat(filepath.Join(dir, "update-check-backup.json")); err != nil {
		t.Error(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "update-check-2026-01-01")); err == nil {
		t.Error("the mark of an earlier day is left")
	}
}
