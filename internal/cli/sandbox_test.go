package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const (
	sandboxID      = "33333333-2222-4333-8444-555555555555"
	otherSandboxID = "44444444-2222-4333-8444-555555555555"

	allocateSandboxPath = "POST /api/v1/sessions/" + sessionID + "/sandboxes"
	sandboxRoute        = "/api/v1/sessions/" + sessionID + "/sandboxes/" + sandboxID
)

func sandboxJSON(id, status string) string {
	return fmt.Sprintf(`{"id":%q,"status":%q,"os":"macos","image":"macos-26","sessionId":%q,"allocatedBy":"dev@example.com"}`,
		id, status, sessionID)
}

func sandboxList(sandboxes ...string) http.HandlerFunc {
	return respond(http.StatusOK, `{"object":"list","data":[`+strings.Join(sandboxes, ",")+`]}`)
}

// sandboxMac is a fake server whose sandbox is this machine: commands run in its bash.
type sandboxMac struct {
	*fakeAPI

	home string
	// dropAnswers loses the answer of this many calls after the command has run.
	dropAnswers atomic.Int32
	// holdAnswer keeps back the answer of the next call until the CLI stops waiting for it.
	holdAnswer atomic.Bool
	// refuse answers every call with an error, as the server does for a sandbox it lost.
	refuse atomic.Bool
	// refuseWith, when set, is the JSON-RPC code of every answer.
	refuseWith atomic.Int32
}

func newSandboxMac(t *testing.T) (*sandboxMac, terminal) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("a sandbox is a Mac, and these commands need its shell")
	}
	mac := &sandboxMac{home: t.TempDir()}
	mac.fakeAPI = newFakeAPI(t, map[string]http.HandlerFunc{
		"GET /api/v1/sandboxes": sandboxList(sandboxJSON(sandboxID, "ready")),
		"POST /rpc":             mac.serve,
	})
	return mac, loggedIn(mac.fakeAPI)
}

func (m *sandboxMac) serve(w http.ResponseWriter, r *http.Request) {
	const serverOutputLimit, serverBodyLimit = 512 << 10, 1 << 20
	body, _ := io.ReadAll(r.Body)
	call := struct {
		Method string `json:"method"`
		Params struct {
			SandboxID string `json:"sandboxId"`
			Command   string `json:"command"`
			Path      string `json:"path"`
			Content   string `json:"content"`
		} `json:"params"`
	}{}
	if code := m.refuseWith.Load(); code != 0 {
		respond(http.StatusOK, fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"error":{"code":%d,"message":"refused"}}`, code))(w, r)
		return
	}
	if err := json.Unmarshal(body, &call); err != nil || len(body) > serverBodyLimit || call.Params.SandboxID != sandboxID ||
		m.refuse.Load() {
		respond(http.StatusOK, `{"jsonrpc":"2.0","id":1,"error":{"code":-32000,"message":"Server error","data":"internal error"}}`)(w, r)
		return
	}

	var result any = map[string]any{"path": call.Params.Path}
	if call.Method == "sandbox.tools.write" {
		if err := os.WriteFile(call.Params.Path, []byte(call.Params.Content), 0o600); err != nil {
			panic(err)
		}
	} else {
		result = m.bash(call.Params.Command, serverOutputLimit)
	}
	if m.holdAnswer.CompareAndSwap(true, false) {
		<-r.Context().Done()
		return
	}
	if m.dropAnswers.Add(-1) >= 0 {
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	if err := json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": 1, "result": result}); err != nil {
		panic(err)
	}
}

func (m *sandboxMac) bash(command string, limit int) map[string]any {
	// The real one is a login shell, which can have something to say first.
	cmd := exec.Command("bash", "-c", "echo 'Welcome to your Mac'\n"+command)
	cmd.Dir = m.home
	cmd.Env = append(os.Environ(), "HOME="+m.home)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	_ = cmd.Run()
	cutOff := func(text string) string { return text[:min(len(text), limit)] }
	return map[string]any{
		"stdout": cutOff(stdout.String()), "stderr": cutOff(stderr.String()), "exitCode": cmd.ProcessState.ExitCode(),
	}
}

func TestExecIsTheCommandItself(t *testing.T) {
	for name, tt := range map[string]struct {
		args           []string
		exit           int
		stdout, stderr string
	}{
		"a command line":          {[]string{"echo one | tr a-z A-Z && echo two"}, 0, "ONE\ntwo\n", ""},
		"a program and arguments": {[]string{"printf", "%s|", "a b", "$HOME", "it's"}, 0, "a b|$HOME|it's|", ""},
		"its flags are its own":   {[]string{"echo", "--json", "--cwd"}, 0, "--json --cwd\n", ""},
		"its exit code":           {[]string{"echo oops >&2; exit 7"}, 7, "", "oops\n"},
		"a program's exit code":   {[]string{"false"}, 1, "", ""},
		"a missing program":       {[]string{"no-such-program"}, 127, "", "not found"},
		"no input":                {[]string{"cat; echo done"}, 0, "done\n", ""},
		"a variable":              {[]string{"--env", "NAME=it's \"me\"", `echo "$NAME"`}, 0, "it's \"me\"\n", ""},
		"a directory":             {[]string{"--cwd", "/", "pwd"}, 0, "/\n", ""},
		"a missing directory":     {[]string{"--cwd", "nope", "echo ran"}, 1, "", "nope"},
		"bytes and colors":        {[]string{`printf '\033[31mred\377\000'`}, 0, "\x1b[31mred\xff\x00", ""},
	} {
		t.Run(name, func(t *testing.T) {
			_, user := newSandboxMac(t)
			for _, interactive := range []bool{false, true} {
				user.interactive = interactive
				got := user.run(append([]string{"sandbox", "exec"}, tt.args...)...)
				got.expectExit(t, tt.exit)
				if got.stdout != tt.stdout {
					t.Errorf("stdout = %q, want %q", got.stdout, tt.stdout)
				}
				if tt.stderr == "" && got.stderr != "" {
					t.Errorf("stderr = %q", got.stderr)
				}
				expectContains(t, got.stderr, tt.stderr)
			}
		})
	}
}

func TestExecBringsBackMoreOutputThanOneCallCarries(t *testing.T) {
	_, user := newSandboxMac(t)
	got := user.run("sandbox", "exec", "seq 1 120000; seq 1 60000 >&2")
	got.expectExit(t, exitOK)
	for output, last := range map[string]int{got.stdout: 120000, got.stderr: 60000} {
		lines := strings.Split(strings.TrimSpace(output), "\n")
		if len(lines) != last || lines[last-1] != strconv.Itoa(last) {
			t.Errorf("got %d lines, want %d", len(lines), last)
		}
	}
}

func TestExecShowsOutputWhileTheCommandRuns(t *testing.T) {
	mac, user := newSandboxMac(t)
	var looks atomic.Int32
	mac.onRequest = func(route string) {
		// The command only ends after the CLI came back for more, so with the first output.
		if look := looks.Add(1); route == "POST /rpc" && look > 2 {
			if err := os.WriteFile(filepath.Join(mac.home, "go"), nil, 0o600); err != nil {
				t.Error(err)
			}
		}
	}
	got := user.run("sandbox", "exec", "echo first; while [ ! -f go ]; do sleep 0.05; done; echo second")
	got.expectExit(t, exitOK)
	if got.stdout != "first\nsecond\n" {
		t.Fatalf("stdout = %q", got.stdout)
	}
}

func TestExecAsJSON(t *testing.T) {
	_, user := newSandboxMac(t)
	got := user.run("sandbox", "exec", "--json", "echo out; echo err >&2; exit 3")
	got.expectExit(t, 3)
	if got.stdout != `{"exitCode":3,"stdout":"out\n","stderr":"err\n"}`+"\n" || got.stderr != "" {
		t.Fatalf("stdout = %q, stderr = %q", got.stdout, got.stderr)
	}
}

func TestALostAnswerDoesNotRunACommandTwice(t *testing.T) {
	mac, user := newSandboxMac(t)
	mac.dropAnswers.Store(2)
	got := user.run("sandbox", "exec", "echo x >> ran; cat ran")
	got.expectExit(t, exitOK)
	if got.stdout != "x\n" {
		t.Fatalf("stdout = %q", got.stdout)
	}
}

// expectStopped checks that a command which touches a file over and over no longer does.
func expectStopped(t *testing.T, home string) {
	t.Helper()
	beat := filepath.Join(home, "beat")
	if _, err := os.Stat(beat); err != nil {
		t.Fatalf("the command never ran: %v", err)
	}
	if err := os.Remove(beat); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	if _, err := os.Stat(beat); err == nil {
		t.Fatal("the command is still running in the sandbox")
	}
}

// heartbeat runs in a child process, so that stopping only the shell is not enough.
const heartbeat = `bash -c 'while true; do touch beat; sleep 0.05; done'; echo unreachable`

func TestExecStopsTheCommandOnATimeout(t *testing.T) {
	mac, user := newSandboxMac(t)
	got := user.run("sandbox", "exec", "--timeout", "1s", heartbeat)
	got.expectExit(t, exitTimeout)
	expectContains(t, got.stderr, "was stopped")
	expectStopped(t, mac.home)
}

func TestExecStopsTheCommandOnCtrlC(t *testing.T) {
	mac, user := newSandboxMac(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() {
		for ctx.Err() == nil {
			if _, err := os.Stat(filepath.Join(mac.home, "beat")); err == nil {
				cancel()
			}
			time.Sleep(10 * time.Millisecond)
		}
	}()
	user.runContext(ctx, "sandbox", "exec", heartbeat).expectExit(t, exitInterrupted)
	expectStopped(t, mac.home)
}

func TestExecOnASandboxOfSomeoneElse(t *testing.T) {
	mac, user := newSandboxMac(t)
	got := user.run("sandbox", "exec", "--sandbox", otherSandboxID, "true")
	got.expectExit(t, exitFailure)
	expectContains(t, got.stderr, "`mobilenext sandbox list`")
	if calls := len(mac.rpcCalls(t)); calls != 1 {
		t.Fatalf("%d calls", calls)
	}
}

func TestCopyInAndOut(t *testing.T) {
	// Longer than a part, not a multiple of one, and not text.
	content := bytes.Repeat([]byte("\x00\xff\r\nabc"), 250_000)
	for name, data := range map[string][]byte{"large": content, "empty": {}, "small": []byte("x")} {
		t.Run(name, func(t *testing.T) {
			mac, user := newSandboxMac(t)
			t.Chdir(t.TempDir())
			if err := os.WriteFile("it's here.bin", data, 0o700); err != nil {
				t.Fatal(err)
			}
			got := picked(t, user.run("sandbox", "push", "it's here.bin", "~/new folder/"), ".to, .bytes")
			got.expectExit(t, exitOK)
			there := filepath.Join(mac.home, "new folder", "it's here.bin")
			if want := fmt.Sprintf("%s\n%d\n", there, len(data)); got.stdout != want {
				t.Fatalf("stdout = %q, want %q", got.stdout, want)
			}
			arrived, err := os.ReadFile(there)
			if err != nil || !bytes.Equal(arrived, data) {
				t.Fatalf("%d bytes arrived of %d: %v", len(arrived), len(data), err)
			}
			if info, err := os.Stat(there); err != nil || info.Mode().Perm()&0o100 == 0 {
				t.Errorf("it is no longer executable: %v, %v", info.Mode(), err)
			}

			user.run("sandbox", "pull", "new folder/it's here.bin", "back.bin").expectExit(t, exitOK)
			if back, err := os.ReadFile("back.bin"); err != nil || !bytes.Equal(back, data) {
				t.Fatalf("%d bytes came back of %d: %v", len(back), len(data), err)
			}
			user.run("sandbox", "pull", "new folder/it's here.bin", "back.bin").expectExit(t, exitUsage)
			if got := user.run("sandbox", "pull", "new folder/it's here.bin", "-"); got.stdout != string(data) {
				t.Fatalf("%d bytes on stdout", len(got.stdout))
			}
		})
	}
}

func TestACopySurvivesLostAnswers(t *testing.T) {
	mac, user := newSandboxMac(t)
	path := writeApp(t, "shop.ipa")
	// The first call makes the folder, and is not repeated.
	var calls atomic.Int32
	mac.onRequest = func(route string) {
		if route == "POST /rpc" {
			if calls.Add(1) == 2 {
				mac.dropAnswers.Store(1)
			}
		}
	}
	user.run("sandbox", "push", path, "shop.ipa").expectExit(t, exitOK)
	if arrived, err := os.ReadFile(filepath.Join(mac.home, "shop.ipa")); err != nil || string(arrived) != appBytes {
		t.Fatalf("arrived %q, %v", arrived, err)
	}
}

func TestCopyFromAMissingFile(t *testing.T) {
	_, user := newSandboxMac(t)
	t.Chdir(t.TempDir())
	user.run("sandbox", "pull", "nope.ipa", ".").expectExit(t, exitNotFound)
	if left, _ := os.ReadDir("."); len(left) != 0 {
		t.Fatalf("left behind: %v", left)
	}
}

func TestWrongSandboxUsageNeverReachesTheServer(t *testing.T) {
	fake := newFakeAPI(t, nil)
	for _, args := range [][]string{
		{"exec"},
		{"exec", ""},
		{"exec", "--sandbox", "", "ls"},
		{"exec", "--sandbox", "nope", "ls"},
		{"exec", "--env", "NOPE", "ls"},
		{"exec", "--env", "A B=c", "ls"},
		{"exec", "--timeout", "-1s", "ls"},
		{"exec", strings.Repeat("x", maxCommandBytes)},
		{"push", "a"},
		{"push", "a", ""},
		{"push", "", "a"},
		{"pull"},
		{"pull", ""},
		{"pull", "a", ""},
		{"pull", "a", "b", "c"},
		{"get", "nope"},
		{"release", sandboxID, "--sandbox", sandboxID},
		{"allocate", "--timeout", "2h"},
		{"allocate", "--session", "nope"},
	} {
		if got := loggedIn(fake).run(append([]string{"sandbox"}, args...)...); got.exit != exitUsage {
			t.Errorf("%.60q: exit = %d (%.200s)", args, got.exit, got.stderr)
		}
	}
	if len(fake.requests) != 0 {
		t.Fatalf("the API was called: %s", fake.routes())
	}
}

func TestTheOnlySandboxIsTheDefault(t *testing.T) {
	for name, tt := range map[string]struct {
		sandboxes http.HandlerFunc
		exit      int
	}{
		"none":     {sandboxList(), exitNotFound},
		"several":  {sandboxList(sandboxJSON(sandboxID, "ready"), sandboxJSON(otherSandboxID, "ready")), exitUsage},
		"starting": {sandboxList(sandboxJSON(sandboxID, "provisioning")), exitConflict},
	} {
		fake := newFakeAPI(t, map[string]http.HandlerFunc{"GET /api/v1/sandboxes": tt.sandboxes})
		loggedIn(fake).run("sandbox", "exec", "true").expectExit(t, tt.exit)
		if fake.requests[0].query != "mine=true" || len(fake.requests) != 1 {
			t.Errorf("%s: requests %s, query %q", name, fake.routes(), fake.requests[0].query)
		}
	}
}

func TestReleaseASandbox(t *testing.T) {
	fake := newFakeAPI(t, map[string]http.HandlerFunc{
		"GET /api/v1/sandboxes":             sandboxList(sandboxJSON(sandboxID, "ready")),
		"POST " + sandboxRoute + "/release": respond(http.StatusAccepted, sandboxJSON(sandboxID, "released")),
	})
	loggedIn(fake).run("sandbox", "release").expectExit(t, exitOK)
	loggedIn(fake).run("sandbox", "release", sandboxID).expectExit(t, exitOK)
	loggedIn(fake).run("sandbox", "release", otherSandboxID).expectExit(t, exitNotFound)
	if releases := strings.Count(fake.routes(), "/release"); releases != 2 {
		t.Fatalf("requests: %s", fake.routes())
	}
}

// sandboxAllocateAPI answers an allocation with each answer in turn, and each look at the
// sandbox with each status in turn. The last one of both repeats.
func sandboxAllocateAPI(t *testing.T, answers []http.HandlerFunc, statuses ...string) (*fakeAPI, terminal) {
	t.Helper()
	next := func(w http.ResponseWriter, r *http.Request) {
		answers[0](w, r)
		if len(answers) > 1 {
			answers = answers[1:]
		}
	}
	look := func(w http.ResponseWriter, r *http.Request) {
		respond(http.StatusOK, sandboxJSON(sandboxID, statuses[0]))(w, r)
		if len(statuses) > 1 {
			statuses = statuses[1:]
		}
	}
	fake := newFakeAPI(t, map[string]http.HandlerFunc{
		"POST /api/v1/sessions":                        respond(http.StatusCreated, `{"id":"`+sessionID+`"}`),
		allocateSandboxPath:                            next,
		"GET " + sandboxRoute:                          look,
		"POST " + sandboxRoute + "/release":            respond(http.StatusAccepted, sandboxJSON(sandboxID, "released")),
		"DELETE /api/v1/queued-allocations/" + queueID: respond(http.StatusNoContent, ""),
		"GET /api/v1/sandboxes":                        sandboxList(sandboxJSON(sandboxID, "provisioning")),
	})
	return fake, loggedIn(fake)
}

func TestAllocateASandboxWaitsInLineAndUntilItIsReady(t *testing.T) {
	fake, user := sandboxAllocateAPI(t, []http.HandlerFunc{
		respond(http.StatusAccepted, queuedAnswer), respond(http.StatusCreated, sandboxJSON(sandboxID, "provisioning")),
	}, "provisioning", "ready")
	got := picked(t, user.run("sandbox", "allocate"), ".id, .status, .session")
	got.expectExit(t, exitOK)
	if want := sandboxID + "\nready\n" + sessionID + "\n"; got.stdout != want {
		t.Fatalf("stdout = %q, want %q", got.stdout, want)
	}
	first, second := fake.requests[1].body, fake.requests[2].body
	if first != `{"os":"macos","queue":{"expiresIn":900}}` || second != `{"os":"macos","queue":{"id":"`+queueID+`"}}` {
		t.Fatalf("sent %s, then %s", first, second)
	}
}

func TestAllocateASandboxGivesItBackWhenItGivesUp(t *testing.T) {
	provisioning := respond(http.StatusCreated, sandboxJSON(sandboxID, "provisioning"))
	for name, tt := range map[string]struct {
		answer http.HandlerFunc
		status string
		exit   int
	}{
		"it takes too long":   {provisioning, "provisioning", exitTimeout},
		"it fails":            {provisioning, "failed", exitFailure},
		"the answer was lost": {respond(http.StatusBadGateway, ""), "provisioning", exitFailure},
	} {
		fake, user := sandboxAllocateAPI(t, []http.HandlerFunc{tt.answer}, tt.status)
		user.run("sandbox", "allocate", "--timeout", "500ms").expectExit(t, tt.exit)
		if !strings.HasSuffix(fake.routes(), "/release") {
			t.Errorf("%s: requests: %s", name, fake.routes())
		}
	}

	fake, user := sandboxAllocateAPI(t, []http.HandlerFunc{respond(http.StatusAccepted, queuedAnswer)}, "ready")
	user.run("sandbox", "allocate", "--timeout", "500ms").expectExit(t, exitTimeout)
	expectContains(t, fake.routes(), "DELETE /api/v1/queued-allocations/"+queueID)
}

func TestARefusedSandboxLooksForNothing(t *testing.T) {
	for name, tt := range map[string]struct {
		code         string
		status, exit int
		hint         string
	}{
		"not available, as 400": {"sandboxes_not_available", http.StatusBadRequest, exitFailure, "not open to every account"},
		"not available, as 403": {"sandboxes_not_available", http.StatusForbidden, exitFailure, "not open to every account"},
		"plan required":         {"plan_required", http.StatusForbidden, exitLimit, "billing balance"},
		"limit reached":         {"sandbox_limit_reached", http.StatusTooManyRequests, exitLimit, "sandbox list"},
		"none free":             {"no_sandbox_available", http.StatusServiceUnavailable, exitConflict, "--no-wait"},
	} {
		refusal := respond(tt.status, `{"error":{"code":"`+tt.code+`","message":"no"}}`)
		fake, user := sandboxAllocateAPI(t, []http.HandlerFunc{refusal}, "ready")
		got := user.run("sandbox", "allocate", "--no-wait")
		got.expectExit(t, tt.exit)
		expectContains(t, got.stderr, `"code":"`+tt.code+`"`)
		expectContains(t, got.stderr, tt.hint)
		if len(fake.requests) != 2 {
			t.Errorf("%s: requests: %s", name, fake.routes())
		}
	}
}

func TestACopyThatChangedMeanwhileIsNotKept(t *testing.T) {
	mac, user := newSandboxMac(t)
	t.Chdir(t.TempDir())
	source := filepath.Join(mac.home, "build.log")
	if err := os.WriteFile(source, []byte("first"), 0o600); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	mac.onRequest = func(route string) {
		// After the size and the checksum were taken, and before the bytes are.
		if route == "POST /rpc" {
			if calls.Add(1) == 2 {
				if err := os.WriteFile(source, []byte("other"), 0o600); err != nil {
					t.Error(err)
				}
			}
		}
	}
	got := user.run("sandbox", "pull", "build.log")
	got.expectExit(t, exitFailure)
	expectContains(t, got.stderr, "does not match")
	if left, _ := os.ReadDir("."); len(left) != 0 {
		t.Fatalf("left behind: %v", left)
	}
}

func TestExecThatCannotStartSaysSo(t *testing.T) {
	_, user := newSandboxMac(t)
	// mkdir fails, as it does on a full disk.
	user.jobRoot = filepath.Join(t.TempDir(), "missing")
	done := make(chan result, 1)
	go func() { done <- user.run("sandbox", "exec", "echo ran") }()
	select {
	case got := <-done:
		got.expectExit(t, exitFailure)
		expectContains(t, got.stderr, "could not start the command")
		if got.stdout != "" {
			t.Fatalf("stdout = %q", got.stdout)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("it waits for a command that never started")
	}
}

func TestExecLeavesNothingBehind(t *testing.T) {
	mac, user := newSandboxMac(t)
	root := t.TempDir()
	user.jobRoot = root
	user.run("sandbox", "exec", "--env", "SECRET=1", "echo out; exit 3").expectExit(t, 3)
	user.run("sandbox", "exec", "--timeout", "1s", heartbeat).expectExit(t, exitTimeout)
	expectStopped(t, mac.home)
	expectNoJobFiles(t, root)
}

func TestExecThatCannotWriteDownItsExitCodeSaysSo(t *testing.T) {
	_, user := newSandboxMac(t)
	root := t.TempDir()
	user.jobRoot = root
	t.Cleanup(func() {
		jobs, _ := filepath.Glob(filepath.Join(root, "*"))
		for _, job := range jobs {
			_ = os.Chmod(job, 0o700)
		}
	})
	// A full disk is what makes writing in the command's folder fail. The pause lets the job
	// be started in full first.
	got := user.run("sandbox", "exec", "--env", "ROOT="+root, `sleep 0.5; chmod 500 "$ROOT"/mobilenext-exec-*`)
	got.expectExit(t, exitFailure)
	expectContains(t, got.stderr, "without writing down its exit code")
}

func TestPushStopsAtTheLimitWhenTheFileGrows(t *testing.T) {
	mac, user := newSandboxMac(t)
	user.copyLimit = 2 * uploadChunk
	t.Chdir(t.TempDir())
	if err := os.WriteFile("grows.bin", []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	grown := false
	mac.onRequest = func(route string) {
		// After the size was looked at, and before the bytes are read.
		if route == "POST /rpc" && !grown {
			grown = true
			if err := os.WriteFile("grows.bin", make([]byte, 3*uploadChunk), 0o600); err != nil {
				t.Error(err)
			}
		}
	}
	got := user.run("sandbox", "push", "grows.bin", "grows.bin")
	got.expectExit(t, exitLimit)
	expectContains(t, got.stderr, "at most 500 MB")
	if _, err := os.Stat(filepath.Join(mac.home, "grows.bin")); err == nil {
		t.Fatal("the file was put in place")
	}
}

func TestPushDoesNotPutAFileInsideAFolderOfItsName(t *testing.T) {
	mac, user := newSandboxMac(t)
	t.Chdir(t.TempDir())
	if err := os.WriteFile("build.sh", []byte("echo hi"), 0o600); err != nil {
		t.Fatal(err)
	}
	folder := filepath.Join(mac.home, "shop", "build.sh")
	if err := os.MkdirAll(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	got := user.run("sandbox", "push", "build.sh", "shop/")
	got.expectExit(t, exitConflict)
	expectContains(t, got.stderr, "is a folder")
	if inside, _ := os.ReadDir(folder); len(inside) != 0 {
		t.Fatalf("put inside the folder: %v", inside)
	}
}

func TestOnlyAPlainNameIsAFileNameHere(t *testing.T) {
	unsafe := []string{"", ".", "..", "a/b", "/a"}
	if runtime.GOOS == "windows" {
		unsafe = append(unsafe, `..\report.txt`, `a\b`, `C:report.txt`)
	}
	for _, name := range unsafe {
		if isLocalName(name) {
			t.Errorf("%q counts as a plain file name", name)
		}
	}
	for _, name := range []string{"report.txt", "it's here.bin", "..."} {
		if !isLocalName(name) {
			t.Errorf("%q does not count as a plain file name", name)
		}
	}
}

// onSecondCall runs then on the second call to the sandbox, the first after a command started.
func (m *sandboxMac) onSecondCall(then func()) {
	var calls atomic.Int32
	m.onRequest = func(route string) {
		if route == "POST /rpc" {
			if calls.Add(1) == 2 {
				then()
			}
		}
	}
}

func TestExecThatLosesTheSandboxSaysTheCommandMayRunOn(t *testing.T) {
	mac, user := newSandboxMac(t)
	user.jobRoot = t.TempDir()
	mac.onSecondCall(func() { mac.refuse.Store(true) })
	got := user.run("sandbox", "exec", "--json", "echo started; sleep 2")
	got.expectExit(t, exitFailure)
	expectContains(t, got.stderr, `"code":"sandbox_lost"`)
	expectContains(t, got.stderr, "may still be running")
}

func TestExecThatCannotConfirmTheStopSaysSo(t *testing.T) {
	mac, user := newSandboxMac(t)
	user.jobRoot = t.TempDir()
	// The first call waits for output until the timeout; the second is the stop.
	mac.onSecondCall(func() { mac.refuse.Store(true) })
	got := user.run("sandbox", "exec", "--timeout", "1s", "sleep 3")
	got.expectExit(t, exitTimeout)
	expectContains(t, got.stderr, "may still be running")
}

func TestPushKeepsAPrivateFilePrivate(t *testing.T) {
	mac, user := newSandboxMac(t)
	t.Chdir(t.TempDir())
	for local, want := range map[os.FileMode]os.FileMode{0o600: 0o600, 0o644: 0o644, 0o640: 0o640, 0o755: 0o755, 0o700: 0o700} {
		if err := os.WriteFile("key.p12", []byte("secret"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod("key.p12", local); err != nil {
			t.Fatal(err)
		}
		user.run("sandbox", "push", "key.p12", "key.p12").expectExit(t, exitOK)
		if info, err := os.Stat(filepath.Join(mac.home, "key.p12")); err != nil || info.Mode().Perm() != want {
			t.Errorf("%o arrived as %v, want %o: %v", local, info.Mode().Perm(), want, err)
		}
	}
}

func TestPullRefusesALargeFileFirst(t *testing.T) {
	mac, user := newSandboxMac(t)
	user.copyLimit = 4
	t.Chdir(t.TempDir())
	if err := os.WriteFile(filepath.Join(mac.home, "big.ipa"), []byte("12345"), 0o600); err != nil {
		t.Fatal(err)
	}
	user.run("sandbox", "pull", "big.ipa").expectExit(t, exitLimit)
	if left, _ := os.ReadDir("."); len(left) != 0 {
		t.Fatalf("left behind: %v", left)
	}
}

type brokenPipe struct{}

func (brokenPipe) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

func TestExecStopsTheCommandWhenItsOutputCannotBeWritten(t *testing.T) {
	mac, user := newSandboxMac(t)
	user.out = brokenPipe{}
	user.run("sandbox", "exec", `bash -c 'while true; do touch beat; echo x; sleep 0.05; done'`).expectExit(t, exitFailure)
	expectStopped(t, mac.home)
}

func TestExecErrorsStartOnALineOfTheirOwn(t *testing.T) {
	_, user := newSandboxMac(t)
	got := user.run("sandbox", "exec", "--timeout", "1s", "printf progress >&2; sleep 3")
	got.expectExit(t, exitTimeout)
	expectContains(t, got.stderr, "progress\n{\"error\":")
}

func TestExecReadsAllTheOutputOfACommandThatEndedInTime(t *testing.T) {
	mac, user := newSandboxMac(t)
	mac.onSecondCall(func() { time.Sleep(1500 * time.Millisecond) })
	// The first call finds the command ended, as the pause makes its first look see nothing,
	// and the rest of the output comes after the timeout.
	got := user.run("sandbox", "exec", "--timeout", "1s", "sleep 0.1; seq 1 120000")
	got.expectExit(t, exitOK)
	if lines := strings.Count(got.stdout, "\n"); lines != 120000 {
		t.Fatalf("%d lines", lines)
	}
}

func TestExecWhoseStartAnswersAreAllLostSaysItMayRun(t *testing.T) {
	mac, user := newSandboxMac(t)
	user.jobRoot = t.TempDir()
	mac.dropAnswers.Store(maxFailedPolls)
	got := user.run("sandbox", "exec", "--json", "true")
	got.expectExit(t, exitFailure)
	expectContains(t, got.stderr, `"code":"sandbox_lost"`)
	expectContains(t, got.stderr, "may still be running")
}

// chattyHeartbeat writes output as it beats, after the first beat.
const chattyHeartbeat = `bash -c 'while true; do touch beat; echo x; sleep 0.05; done'`

func TestExecIntoAPipeThatWasClosedStopsTheCommand(t *testing.T) {
	if os.Getenv("MOBILENEXT_TEST_CLOSED_PIPE") != "" {
		// The child: stdout is a pipe nobody reads, as with `| head` once head is done.
		os.Exit(Run(context.Background(), SystemStreams(), "test", []string{"sandbox", "exec", chattyHeartbeat}))
	}
	mac, user := newSandboxMac(t)
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	_ = reader.Close()
	child := exec.Command(os.Args[0], "-test.run=^TestExecIntoAPipeThatWasClosedStopsTheCommand$")
	child.Env = append(os.Environ(), "MOBILENEXT_TEST_CLOSED_PIPE=1",
		"MOBILENEXT_API_URL="+user.env["MOBILENEXT_API_URL"], "MOBILENEXT_TOKEN="+goodToken)
	var stderr bytes.Buffer
	child.Stdout, child.Stderr = writer, &stderr
	_ = child.Run()
	_ = writer.Close()
	if code := child.ProcessState.ExitCode(); code != exitFailure {
		t.Fatalf("exit = %d (%s), stderr: %s", code, child.ProcessState, stderr.String())
	}
	expectStopped(t, mac.home)
}

// stuck is a reader that keeps the pipe open and never reads.
type stuck struct{ release chan struct{} }

func (s stuck) Write(data []byte) (int, error) {
	<-s.release
	return len(data), nil
}

func TestExecStopsTheCommandWhileItsReaderIsStuck(t *testing.T) {
	mac, user := newSandboxMac(t)
	out := stuck{release: make(chan struct{})}
	t.Cleanup(func() { close(out.release) })
	user.out = out
	done := make(chan result, 1)
	go func() { done <- user.run("sandbox", "exec", "--timeout", "1s", chattyHeartbeat) }()
	select {
	case got := <-done:
		got.expectExit(t, exitTimeout)
	case <-time.After(30 * time.Second):
		t.Fatal("a stuck reader keeps the command running")
	}
	expectStopped(t, mac.home)
}

func TestExecWithAVariableThatCannotBeSet(t *testing.T) {
	_, user := newSandboxMac(t)
	got := user.run("sandbox", "exec", "--env", "UID=123", "echo ran")
	got.expectExit(t, exitFailure)
	expectContains(t, got.stderr, "readonly")
	if got.stdout != "" {
		t.Fatalf("stdout = %q", got.stdout)
	}
}

func TestPullTakesNoMoreThanTheSizeItLookedAt(t *testing.T) {
	mac, user := newSandboxMac(t)
	source := filepath.Join(mac.home, "build.log")
	if err := os.WriteFile(source, []byte("first"), 0o600); err != nil {
		t.Fatal(err)
	}
	// After the size and the checksum were taken, and before the bytes are.
	mac.onSecondCall(func() {
		file, err := os.OpenFile(source, os.O_APPEND|os.O_WRONLY, 0)
		if err == nil {
			_, err = file.WriteString(" and more")
			_ = file.Close()
		}
		if err != nil {
			t.Error(err)
		}
	})
	got := user.run("sandbox", "pull", "build.log", "-")
	got.expectExit(t, exitOK)
	if got.stdout != "first" {
		t.Fatalf("stdout = %q", got.stdout)
	}
}

// The same sandbox from a server before and after the change of names. %s is the session.
const (
	oldShape = `{"id":"` + sandboxID + `","object":"sandbox","status":"ready","os":"macos","image":"macos-26",` +
		`"sessionId":%s,"allocatedBy":"dev@example.com","allocatedAt":"2026-12-01T10:00:00Z"}`
	newShape = `{"id":"` + sandboxID + `","object":"sandbox","status":"ready","os":"macos","image":"macos-26",` +
		`"machine":{"arch":"arm64","cpuCores":4,"memoryMb":8192,"diskMb":102400},"session":%s,` +
		`"user":"user-1","userName":"Dev","userEmail":"dev@example.com",` +
		`"createdAt":"2026-12-01T10:00:00Z","readyAt":"2026-12-01T10:00:05Z","releasedAt":null}`
)

func TestASandboxHasTheNewNamesFromEitherServer(t *testing.T) {
	const (
		quoted = `"` + sessionID + `"`
		start  = `{"id":"` + sandboxID + `","status":"ready","os":"macos","image":"macos-26","session":`
		end    = `"userEmail":"dev@example.com","createdAt":"2026-12-01T10:00:00Z"}`
		oldEnd = `,"user":null,` + end
		newEnd = `,"user":"user-1","userName":"Dev",` + end
	)
	for name, tt := range map[string]struct{ shape, session, want string }{
		"old":                {oldShape, quoted, start + quoted + oldEnd},
		"old, empty session": {oldShape, `""`, start + "null" + oldEnd},
		"old, null session":  {oldShape, "null", start + "null" + oldEnd},
		"new":                {newShape, quoted, start + quoted + newEnd},
		"new, empty session": {newShape, `""`, start + "null" + newEnd},
		"new, null session":  {newShape, "null", start + "null" + newEnd},
	} {
		t.Run(name, func(t *testing.T) {
			fake := newFakeAPI(t, map[string]http.HandlerFunc{
				"GET /api/v1/sandboxes":             sandboxList(fmt.Sprintf(tt.shape, tt.session)),
				"POST " + sandboxRoute + "/release": respond(http.StatusAccepted, ""),
			})
			user := loggedIn(fake)
			if got := user.run("sandbox", "list"); got.stdout != `{"object":"list","data":[`+tt.want+"]}\n" {
				t.Errorf("list: %s", got.stdout)
			}
			if got := user.run("sandbox", "get", sandboxID); got.stdout != tt.want+"\n" {
				t.Errorf("get: %s", got.stdout)
			}

			released := user.run("sandbox", "release", sandboxID)
			if tt.session == quoted {
				released.expectExit(t, exitOK)
			} else {
				released.expectExit(t, exitFailure)
				expectContains(t, released.stderr, "belongs to a chat")
				if strings.Contains(fake.routes(), "/release") {
					t.Errorf("requests: %s", fake.routes())
				}
			}

			user.interactive = true
			for _, command := range []string{"list", "get"} {
				expectContains(t, user.run("sandbox", command).stdout, "dev@example.com")
			}
		})
	}
}

func TestAnAllocatedSandboxHasTheNewNamesFromEitherServer(t *testing.T) {
	const route = `{"id":"` + sandboxID + `","object":"sandbox","status":"ready","os":"macos","image":"macos-26",`
	for name, tt := range map[string]struct{ answer, user string }{
		"old": {route + `"createdAt":"2026-12-01T10:00:00Z"}`, "null"},
		"new": {route + `"session":"` + sessionID + `","user":"user-1","createdAt":"2026-12-01T10:00:00Z"}`, `"user-1"`},
	} {
		_, user := sandboxAllocateAPI(t, []http.HandlerFunc{respond(http.StatusCreated, tt.answer)}, "ready")
		want := `{"id":"` + sandboxID + `","status":"ready","os":"macos","image":"macos-26","session":"` + sessionID +
			`","user":` + tt.user + `,"createdAt":"2026-12-01T10:00:00Z"}` + "\n"
		if got := user.run("sandbox", "allocate"); got.stdout != want {
			t.Errorf("%s: %s", name, got.stdout)
		}
	}
}

func TestSandboxCommandsSeeEveryPage(t *testing.T) {
	pages := func(first, second string) terminal {
		return loggedIn(newFakeAPI(t, map[string]http.HandlerFunc{
			"GET /api/v1/sandboxes": func(w http.ResponseWriter, r *http.Request) {
				body := `{"object":"list","data":[` + first + `],"nextCursor":"more"}`
				if r.URL.Query().Get("cursor") == "more" {
					body = `{"object":"list","data":[` + second + `]}`
				}
				respond(http.StatusOK, body)(w, r)
			},
		}))
	}
	one, other := sandboxJSON(sandboxID, "ready"), sandboxJSON(otherSandboxID, "ready")

	got := picked(t, pages(one, other).run("sandbox", "list"), ".data[].id")
	if want := sandboxID + "\n" + otherSandboxID + "\n"; got.stdout != want {
		t.Errorf("list: %q", got.stdout)
	}
	if got := picked(t, pages("", one).run("sandbox", "get"), ".id"); got.stdout != sandboxID+"\n" {
		t.Errorf("the only one is on the second page: %q", got.stdout)
	}
	several := pages(one, other).run("sandbox", "get")
	several.expectExit(t, exitUsage)
	expectContains(t, several.stderr, "several sandboxes")
}

// stuckAfter writes text until it ended with a partial line, then stops reading.
type stuckAfter struct {
	release chan struct{}
	mu      *sync.Mutex
	text    *bytes.Buffer
}

func (s stuckAfter) Write(data []byte) (int, error) {
	s.mu.Lock()
	partial := s.text.Len() > 0 && !bytes.HasSuffix(s.text.Bytes(), []byte("\n"))
	if !partial {
		s.text.Write(data)
	}
	s.mu.Unlock()
	if partial {
		<-s.release
	}
	return len(data), nil
}

func TestExecStopsTheCommandBeforeWritingToAStuckStderr(t *testing.T) {
	for _, interactive := range []bool{false, true} {
		t.Run(fmt.Sprint("interactive=", interactive), func(t *testing.T) { stopWithStuckStderr(t, interactive) })
	}
}

func stopWithStuckStderr(t *testing.T, interactive bool) {
	t.Helper()
	mac, user := newSandboxMac(t)
	errOut := stuckAfter{release: make(chan struct{}), mu: &sync.Mutex{}, text: &bytes.Buffer{}}
	user.errOut, user.interactive = errOut, interactive
	done := make(chan result, 1)
	go func() { done <- user.run("sandbox", "exec", "--timeout", "1s", "printf progress >&2; "+heartbeat) }()
	// The stop comes first, so the heartbeat ends while stderr is still stuck.
	beat := filepath.Join(mac.home, "beat")
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		info, err := os.Stat(beat)
		if err == nil && time.Since(info.ModTime()) > time.Second {
			break
		}
		if time.Now().After(deadline) {
			close(errOut.release)
			<-done
			t.Fatal("the command still runs while stderr is stuck")
		}
	}
	close(errOut.release)
	(<-done).expectExit(t, exitTimeout)
}

// slowReader takes a while for each write.
type slowReader struct{ text *bytes.Buffer }

func (s slowReader) Write(data []byte) (int, error) {
	time.Sleep(1500 * time.Millisecond)
	return s.text.Write(data)
}

func TestExecPassesOnTheOutputOfACommandThatEndedInTimeToASlowReader(t *testing.T) {
	_, user := newSandboxMac(t)
	out := slowReader{text: &bytes.Buffer{}}
	user.out = out
	// The pause makes the first look find the command ended.
	user.run("sandbox", "exec", "--timeout", "1s", "sleep 0.1; echo done").expectExit(t, exitOK)
	if out.text.String() != "done\n" {
		t.Fatalf("stdout = %q", out.text.String())
	}
}

func TestExecDoesNotTakeUnreadableOutputForTheEnd(t *testing.T) {
	_, user := newSandboxMac(t)
	user.jobRoot = t.TempDir()
	got := user.run("sandbox", "exec", "--env", "ROOT="+user.jobRoot, `echo hi; sleep 0.3; chmod 000 "$ROOT"/mobilenext-exec-*/out`)
	got.expectExit(t, exitFailure)
	expectContains(t, got.stderr, "could not read the command's output")
}

func TestExecRemovesTheFilesOfAnEndedCommandWhoseOutputCannotBeWritten(t *testing.T) {
	_, user := newSandboxMac(t)
	root := t.TempDir()
	user.jobRoot, user.out = root, brokenPipe{}
	// The pause makes the first look find the command ended.
	user.run("sandbox", "exec", "--env", "SECRET=1", "sleep 0.1; seq 1 120000").expectExit(t, exitFailure)
	expectNoJobFiles(t, root)
}

func TestExecRunsTheCommandOnlyOnceItCanBeStopped(t *testing.T) {
	_, user := newSandboxMac(t)
	user.jobRoot = t.TempDir()
	got := user.run("sandbox", "exec", "--env", "ROOT="+user.jobRoot, `[ -f "$ROOT"/mobilenext-exec-*/pid ] && echo the pid is known`)
	got.expectExit(t, exitOK)
	if got.stdout != "the pid is known\n" {
		t.Fatalf("stdout = %q", got.stdout)
	}
}

func TestPullOfAFileNamedLikeStdout(t *testing.T) {
	mac, user := newSandboxMac(t)
	t.Chdir(t.TempDir())
	if err := os.WriteFile(filepath.Join(mac.home, "-"), []byte("data"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Into a folder, it is a file.
	if got := user.run("sandbox", "pull", "-", "."); got.exit != exitOK || got.stdout == "data" {
		t.Fatalf("exit = %d, stdout = %q", got.exit, got.stdout)
	}
	if saved, err := os.ReadFile("-"); err != nil || string(saved) != "data" {
		t.Fatalf("saved %q, %v", saved, err)
	}
	// An explicit - is stdout, even with a folder of that name here.
	if err := os.Remove("-"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir("-", 0o700); err != nil {
		t.Fatal(err)
	}
	if got := user.run("sandbox", "pull", "./-", "-"); got.stdout != "data" {
		t.Fatalf("exit = %d, stdout = %q, stderr = %s", got.exit, got.stdout, got.stderr)
	}
}

func TestExecRunsTheCommandInABashOfItsOwn(t *testing.T) {
	_, user := newSandboxMac(t)
	user.jobRoot = t.TempDir()
	got := user.run("sandbox", "exec", "--env", "ROOT="+user.jobRoot,
		`[ "$$" = "$(cat "$ROOT"/mobilenext-exec-*/pid)" ] && echo shared; echo "[$d$i$p]"`)
	got.expectExit(t, exitOK)
	if got.stdout != "[]\n" {
		t.Fatalf("stdout = %q", got.stdout)
	}
}

func TestExecWhoseStartWasLostIsNotCalledRefused(t *testing.T) {
	mac, user := newSandboxMac(t)
	user.jobRoot = t.TempDir()
	// The command starts, the answer is lost, and the next call is refused.
	mac.dropAnswers.Store(1)
	mac.onSecondCall(func() { mac.refuse.Store(true) })
	got := user.run("sandbox", "exec", "--json", "sleep 1")
	got.expectExit(t, exitFailure)
	expectContains(t, got.stderr, "may still be running")
}

func TestTheOnlySandboxIsFoundOnEveryPage(t *testing.T) {
	fake := newFakeAPI(t, map[string]http.HandlerFunc{
		"GET /api/v1/sandboxes": func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Get("cursor") == "" {
				respond(http.StatusOK, `{"object":"list","data":[`+sandboxJSON(sandboxID, "ready")+`],"nextCursor":"next"}`)(w, r)
				return
			}
			respond(http.StatusOK, `{"object":"list","data":[`+sandboxJSON(otherSandboxID, "ready")+`]}`)(w, r)
		},
	})
	loggedIn(fake).run("sandbox", "release").expectExit(t, exitUsage)
	if len(fake.requests) != 2 || fake.requests[1].query != "cursor=next&mine=true" {
		t.Fatalf("requests: %s, query %q", fake.routes(), fake.requests[len(fake.requests)-1].query)
	}
}

func TestTheOnlySandboxIsNotTakenFromAPartialListing(t *testing.T) {
	fake := newFakeAPI(t, map[string]http.HandlerFunc{
		"GET /api/v1/sandboxes": func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Get("cursor") == "" {
				respond(http.StatusOK, `{"object":"list","data":[`+sandboxJSON(sandboxID, "ready")+`],"nextCursor":"next"}`)(w, r)
				return
			}
			respond(http.StatusOK, `{"object":"list","data":null}`)(w, r)
		},
	})
	loggedIn(fake).run("sandbox", "release").expectExit(t, exitFailure)
	if strings.Contains(fake.routes(), "/release") {
		t.Fatalf("requests: %s", fake.routes())
	}
}

func TestExecRemovesTheFilesOfAnEndedCommandWhoseOutputCannotBeRead(t *testing.T) {
	_, user := newSandboxMac(t)
	root := t.TempDir()
	user.jobRoot = root
	got := user.run("sandbox", "exec", "--env", "ROOT="+root, `echo hi; chmod 000 "$ROOT"/mobilenext-exec-*/out`)
	got.expectExit(t, exitFailure)
	expectContains(t, got.stderr, "not all of its output")
	expectNoJobFiles(t, root)
}

func TestExecWithAnExpiredTokenSaysToLogIn(t *testing.T) {
	mac, user := newSandboxMac(t)
	mac.refuseWith.Store(-32002)
	got := user.run("sandbox", "exec", "--sandbox", sandboxID, "true")
	got.expectExit(t, exitAuth)
	expectContains(t, got.stderr, "MOBILENEXT_TOKEN")
	if strings.Contains(got.stderr, "sandbox list") {
		t.Fatalf("stderr = %s", got.stderr)
	}
}

// expectNoJobFiles checks that only the empty folders of commands are left in root.
func expectNoJobFiles(t *testing.T, root string) {
	t.Helper()
	jobs, _ := os.ReadDir(root)
	if len(jobs) == 0 {
		t.Fatal("no folder is left to keep a late start from running the command again")
	}
	for _, job := range jobs {
		if left, _ := os.ReadDir(filepath.Join(root, job.Name())); !job.IsDir() || len(left) != 0 {
			t.Fatalf("left behind in %s: %v", job.Name(), left)
		}
	}
}

func TestExecKeepsACommandThatEndedJustInTime(t *testing.T) {
	mac, user := newSandboxMac(t)
	// It ends well in time, but the call that waits for output is not back before the timeout.
	mac.holdAnswer.Store(true)
	got := user.run("sandbox", "exec", "--timeout", "2s", "echo done")
	got.expectExit(t, exitOK)
	if got.stdout != "done\n" {
		t.Fatalf("stdout = %q", got.stdout)
	}
}

func TestPullIntoAFolderThroughALink(t *testing.T) {
	mac, user := newSandboxMac(t)
	t.Chdir(t.TempDir())
	if err := os.WriteFile(filepath.Join(mac.home, "build.log"), []byte("data"), 0o600); err != nil {
		t.Fatal(err)
	}
	other := t.TempDir()
	if err := os.Mkdir(filepath.Join(other, "build"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(other, "build"), "link"); err != nil {
		t.Fatal(err)
	}
	user.run("sandbox", "pull", "build.log", "link/..").expectExit(t, exitOK)
	if saved, err := os.ReadFile(filepath.Join(other, "build.log")); err != nil || string(saved) != "data" {
		t.Fatalf("saved %q, %v", saved, err)
	}
	if _, err := os.Stat("build.log"); err == nil {
		t.Fatal("saved beside the link")
	}
}

func TestExecThatEndedLateOnASandboxThatAnsweredLateTimedOut(t *testing.T) {
	mac, user := newSandboxMac(t)
	// A sandbox that takes one call at a time answers the check after the command ended.
	mac.onSecondCall(func() { time.Sleep(time.Second) })
	got := user.run("sandbox", "exec", "--timeout", "1s", "sleep 1.5")
	got.expectExit(t, exitTimeout)
}

func TestExecPassesOnOutputThatAStuckReaderHeldUp(t *testing.T) {
	_, user := newSandboxMac(t)
	out := slowReader{text: &bytes.Buffer{}}
	user.out = out
	// The stdout write still waits when the time is up, and the command ended in time.
	got := user.run("sandbox", "exec", "--timeout", "1s", "echo out; echo err >&2; sleep 0.5")
	got.expectExit(t, exitOK)
	if out.text.String() != "out\n" || got.stderr != "err\n" {
		t.Fatalf("stdout = %q, stderr = %q", out.text.String(), got.stderr)
	}
}
