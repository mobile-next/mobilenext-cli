package cli

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/zalando/go-keyring"

	"github.com/mobile-next/mobilenext-cli/internal/api"
	"github.com/mobile-next/mobilenext-cli/internal/auth"
)

func deleteAPI(t *testing.T) *fakeAPI {
	t.Helper()
	return newFakeAPI(t, map[string]http.HandlerFunc{"DELETE /api/v1/files/" + fileID: respond(http.StatusNoContent, "")})
}

func TestAJQMistakeIsFoundBeforeAnythingIsDeleted(t *testing.T) {
	fake := deleteAPI(t)
	for _, expression := range []string{".[", "no_such_function", "$nope"} {
		loggedIn(fake).run("file", "delete", fileID, "--yes", "--jq", expression).expectExit(t, exitUsage)
	}
	if len(fake.requests) != 0 {
		t.Fatalf("the API was called: %s", fake.routes())
	}

	// One that only shows on the data cannot be found first, so it says the delete happened.
	got := loggedIn(fake).run("file", "delete", fileID, "--yes", "--jq", ".id.nope")
	got.expectExit(t, exitFailure)
	expectContains(t, got.stderr, "the command worked")
}

func TestAnEndlessJQExpressionStopsOnCtrlC(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	loggedIn(deleteAPI(t)).runContext(ctx, "file", "delete", fileID, "--yes", "--jq", "def f: f; f").expectExit(t, exitInterrupted)
}

func TestNamesCannotControlTheTerminal(t *testing.T) {
	rightToLeft, csi := string(rune(0x202e)), string(rune(0x9b))
	evil := `"Evil\u001b[2J` + csi + `2J` + rightToLeft + `\nforged row"`
	fake := newFakeAPI(t, map[string]http.HandlerFunc{
		"GET /api/v1/apps": respond(http.StatusOK, `{"object":"list","data":[{"id":"a1","name":`+evil+`}]}`),
	})
	person := loggedIn(fake)
	person.interactive = true
	for _, args := range [][]string{{"app", "list"}, {"app", "list", "--json"}, {"app", "list", "--jq", ".data[].name"}} {
		got := person.run(args...)
		got.expectExit(t, exitOK)
		if strings.ContainsAny(got.stdout+got.stderr, "\x1b"+csi+rightToLeft) {
			t.Errorf("%v: control characters reached the terminal: %q", args, got.stdout)
		}
	}
	if table := person.run("app", "list").stdout; strings.Count(table, "\n") != 2 {
		t.Errorf("a name made a row of its own:\n%s", table)
	}

	// A program gets the value as it is.
	if got := loggedIn(fake).run("app", "list", "--jq", ".data[].name"); !strings.Contains(got.stdout, "\x1b[2J") {
		t.Errorf("stdout = %q", got.stdout)
	}
}

func TestDownloadNeverReplacesAFileThatAppearedMeanwhile(t *testing.T) {
	t.Chdir(t.TempDir())
	fake := downloadAPI(t, appBytes)
	inner := fake.Config.Handler
	fake.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/storage" {
			if err := os.WriteFile("shop.apk", []byte("someone else's"), 0o600); err != nil {
				t.Error(err)
			}
		}
		inner.ServeHTTP(w, r)
	})
	loggedIn(fake).run("file", "download", fileID).expectExit(t, exitUsage)
	if kept, err := os.ReadFile("shop.apk"); err != nil || string(kept) != "someone else's" {
		t.Fatalf("kept %q, %v", kept, err)
	}
}

func TestReplacingAFileKeepsItPrivate(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows has no file modes")
	}
	t.Chdir(t.TempDir())
	if err := os.WriteFile("shop.apk", nil, 0o600); err != nil {
		t.Fatal(err)
	}
	loggedIn(downloadAPI(t, appBytes)).run("file", "download", fileID, "--force").expectExit(t, exitOK)
	if info, err := os.Stat("shop.apk"); err != nil || info.Mode().Perm() != 0o600 || info.Size() == 0 {
		t.Fatalf("info = %+v, %v", info, err)
	}
}

func TestAnEnvironmentTokenNeedsNoHomeDirectory(t *testing.T) {
	t.Setenv("HOME", "")
	fake := newFakeAPI(t, map[string]http.HandlerFunc{"GET /api/v1/apps": respond(http.StatusOK, `{"object":"list","data":[]}`)})
	loggedIn(fake).run("app", "list").expectExit(t, exitOK)
}

func TestALoginWithoutAnOrganizationDoesNotReplaceAWorkingOne(t *testing.T) {
	keyring.MockInit()
	user := terminal{
		env:   map[string]string{"MOBILENEXT_API_URL": accountAPI(t).URL, "XDG_CONFIG_HOME": t.TempDir()},
		stdin: goodToken,
	}
	user.run("auth", "login", "--with-token").expectExit(t, exitOK)

	suspended := newFakeAPI(t, map[string]http.HandlerFunc{"GET /api/v1/me": respond(http.StatusOK, `{"id":"u1","email":"dev@example.com"}`)})
	user.env["MOBILENEXT_API_URL"] = suspended.URL
	user.run("auth", "login", "--with-token").expectExit(t, exitFailure)
	user.run("auth", "token").expectExit(t, exitAuth)
}

func TestAnEmptyDeviceFlagIsRefused(t *testing.T) {
	fake, user := deviceAPI(t, answers{"devices.list": {devicesJSON(deviceJSON(serial, "online"))}})
	for _, args := range [][]string{
		{"device", "app", "uninstall", "com.acme", "--device", ""},
		{"device", "release", "--device="},
		{"device", "io", "tap", "1,2", "--device", ""},
		{"device", "release", serial, "--device", serial},
	} {
		user.run(args...).expectExit(t, exitUsage)
	}
	if len(fake.requests) != 0 {
		t.Fatalf("the API was called: %s", fake.routes())
	}
}

func TestADeviceOfAnotherOrganizationIsNeverTheDefault(t *testing.T) {
	elsewhere := strings.ReplaceAll(deviceJSON("other-serial", "online"), sessionID, queueID)
	fake, user := deviceAPI(t, answers{"devices.list": {devicesJSON(elsewhere)}, "fleet.release": {`{"status":"ok"}`}})
	user.run("device", "release").expectExit(t, exitNotFound)
	if last := fake.lastRPC(t); last.Method != "devices.list" {
		t.Fatalf("sent %s", last.Method)
	}
	user.run("device", "release", "other-serial").expectExit(t, exitOK)
}

func TestAnAllocationIDKeepsWorkingOnceTheDeviceRuns(t *testing.T) {
	results := answers{
		"devices.list":  {devicesJSON(deviceJSON(serial, "online"))},
		"fleet.release": {"error:-32020", `{"status":"ok"}`}, "device.io.tap": {`{"status":"ok"}`},
	}
	fake, user := deviceAPI(t, results)
	for _, args := range [][]string{{"device", "io", "tap", "1,2", "--device", allocationID}, {"device", "release", allocationID}} {
		user.run(args...).expectExit(t, exitOK)
		if id := fake.lastRPC(t).Params["deviceId"]; id != serial {
			t.Errorf("%v: acted on %v", args, id)
		}
	}

	_, user = deviceAPI(t, answers{"devices.list": {devicesJSON(deviceJSON(allocationID, "allocating"))}})
	user.run("device", "io", "tap", "1,2", "--device", allocationID).expectExit(t, exitConflict)
}

func TestAnAppForAnotherPlatformIsNotUploaded(t *testing.T) {
	iPhone := devicesJSON(deviceJSON(serial, "online"))
	android := strings.ReplaceAll(iPhone, `"ios"`, `"android"`)
	for name, tt := range map[string]struct {
		devices string
		args    []string
	}{
		"apk on an iPhone":      {iPhone, []string{"device", "install", writeApp(t, "shop.apk")}},
		"ipa on an iPhone":      {iPhone, []string{"device", "install", writeApp(t, "shop.ipa")}},
		"ipa on an Android":     {android, []string{"device", "install", writeApp(t, "shop.ipa")}},
		"apk on a new iPhone":   {noDevices, []string{"device", "allocate", "--platform", "ios", "--app", writeApp(t, "shop.apk")}},
		"bad version, with app": {noDevices, []string{"device", "allocate", "--app", writeApp(t, "shop.apk"), "--version", ">=latest"}},
	} {
		fake, user := deviceAPI(t, answers{"devices.list": {tt.devices}})
		if got := user.run(tt.args...); got.exit == exitOK {
			t.Errorf("%s: worked", name)
		}
		if strings.Contains(fake.routes(), "POST /api/v1/") {
			t.Errorf("%s: requests: %s", name, fake.routes())
		}
	}
}

func TestAFailedUploadNamesTheFileItLeftBehind(t *testing.T) {
	var fake *fakeAPI
	fake = newFakeAPI(t, map[string]http.HandlerFunc{
		"POST /api/v1/files": func(w http.ResponseWriter, r *http.Request) {
			respond(http.StatusCreated, fileJSON("pendingUpload", `,"upload":{"method":"PUT","url":"`+fake.URL+`/storage"}`))(w, r)
		},
		"PUT /storage": respond(http.StatusServiceUnavailable, ""),
	})
	got := loggedIn(fake).run("file", "upload", writeApp(t, "shop.apk"))
	got.expectExit(t, exitFailure)
	expectContains(t, got.stderr, "`mobilenext file get "+fileID+"`")
}

func TestAllocateGivesTheDeviceBackAfterAnyFailure(t *testing.T) {
	gone := `{"status":"ok"}`
	for name, tt := range map[string]struct {
		results answers
		answer  string
		want    string
	}{
		"the server stops listing it": {
			answers{"devices.list": {noDevices}, "fleet.release": {gone}}, startingAnswer, allocationID,
		},
		"checking on it is refused": {
			answers{"devices.list": {"error:-32003"}, "fleet.release": {gone}}, startingAnswer, allocationID,
		},
		"it became ready while being given back": {
			answers{
				"devices.list":  {"error:-32003", noDevices, devicesJSON(deviceJSON(serial, "online"))},
				"fleet.release": {"error:-32027", "error:-32020", gone},
			}, startingAnswer, serial,
		},
		"the answer makes no sense": {
			answers{"devices.list": {devicesJSON(deviceJSON(serial, "online"))}, "fleet.release": {gone}}, `{}`, serial,
		},
	} {
		fake, user := allocateAPI(t, tt.results, tt.answer)
		if got := user.run("device", "allocate", "--platform", "ios"); got.exit == exitOK {
			t.Errorf("%s: worked", name)
		}
		last := fake.lastRPC(t)
		if last.Method != "fleet.release" || last.Params["deviceId"] != tt.want {
			t.Errorf("%s: last sent %s %v, want a release of %s", name, last.Method, last.Params, tt.want)
		}
	}
}

func TestAllocateNeverGivesBackADeviceItCannotName(t *testing.T) {
	nameless := `{"id":"someone-elses","state":"online"}`
	sibling := strings.Replace(deviceJSON("sibling", "online"), allocationID, queueID, 1)
	for name, tt := range map[string]struct {
		devices string
		args    []string
	}{
		"no id, and a session of the user's own": {devicesJSON(nameless, sibling), []string{"--session", sessionID}},
		"no id, and two devices in the session":  {devicesJSON(deviceJSON(serial, "online"), sibling), nil},
	} {
		fake, user := allocateAPI(t, answers{"devices.list": {tt.devices}, "fleet.release": {`{"status":"ok"}`}}, `{}`)
		got := user.run(append([]string{"device", "allocate", "--platform", "ios"}, tt.args...)...)
		expectContains(t, got.stderr, "could not confirm")
		for _, call := range fake.rpcCalls(t) {
			if call.Method == "fleet.release" {
				t.Errorf("%s: released %v", name, call.Params["deviceId"])
			}
		}
	}
}

func TestARefusalStaysTheErrorWhenTheCleanupOutlastsTheTimeout(t *testing.T) {
	_, user := allocateAPI(t, answers{"devices.list": {"error:-32003"}, "fleet.release": {"error:-32003"}}, startingAnswer)
	user.slow = true
	got := user.run("device", "allocate", "--platform", "ios", "--timeout", "300ms")
	expectContains(t, got.stderr, `"code":"forbidden"`)
}

func TestATeammatesSessionDoesNotHideADevice(t *testing.T) {
	theirs := strings.ReplaceAll(deviceJSON("second", "online"), sessionID, queueID)
	found := activeSession()
	fake := newFakeAPI(t, map[string]http.HandlerFunc{
		"POST /rpc":                         rpc(answers{"devices.list": {devicesJSON(deviceJSON(serial, "online"), theirs)}}),
		"GET /api/v1/sessions/" + sessionID: found,
		"GET /api/v1/sessions/" + queueID:   found,
	})
	got := loggedIn(fake).run("device", "app", "uninstall", "com.acme")
	got.expectExit(t, exitUsage)
	expectContains(t, got.stderr, "several devices")
}

func TestAnAllocationTheListLeavesOutCanStillBeReleased(t *testing.T) {
	fake, user := deviceAPI(t, answers{"devices.list": {noDevices}, "fleet.release": {`{"status":"ok"}`}})
	user.run("device", "release", allocationID).expectExit(t, exitOK)
	if id := fake.lastRPC(t).Params["deviceId"]; id != allocationID {
		t.Fatalf("released %v", id)
	}
}

func TestAReleaseThatCannotLookTheDeviceUpIsNotNotFound(t *testing.T) {
	_, user := deviceAPI(t, answers{"fleet.release": {"error:-32020"}, "devices.list": {"error:-32050"}})
	got := user.run("device", "release", allocationID)
	got.expectExit(t, exitTimeout)
	expectContains(t, got.stderr, `"code":"device_timeout"`)

	// The refusal is the answer, whatever a look would say.
	fake, user := deviceAPI(t, answers{"fleet.release": {"error:-32003"}, "devices.list": {"error:-32050"}})
	expectContains(t, user.run("device", "release", allocationID).stderr, `"code":"forbidden"`)
	if calls := len(fake.rpcCalls(t)); calls != 1 {
		t.Fatalf("%d calls", calls)
	}

	// No list is not an empty list.
	_, user = deviceAPI(t, answers{"fleet.release": {"error:-32020"}, "devices.list": {`{}`}})
	user.run("device", "release", allocationID).expectExit(t, exitFailure)

	_, user = deviceAPI(t, answers{"fleet.release": {"error:-32020"}, "devices.list": {noDevices}})
	user.run("device", "release", allocationID).expectExit(t, exitNotFound)
}

func TestLogoutWarnsWhenTheKeyringIsLocked(t *testing.T) {
	user := terminal{
		env:   map[string]string{"MOBILENEXT_API_URL": accountAPI(t).URL, "XDG_CONFIG_HOME": t.TempDir()},
		stdin: goodToken,
	}
	keyring.MockInitWithError(errors.New("locked"))
	user.run("auth", "login", "--with-token", "--insecure-storage").expectExit(t, exitOK)
	got := user.run("auth", "logout")
	got.expectExit(t, exitOK)
	expectContains(t, got.stderr, "could not be checked")
	expectContains(t, got.stdout, `"loggedOut":true`)
}

func TestForceReplacesALinkThatLeadsNowhere(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := os.Symlink("gone", "shop.apk"); err != nil {
		t.Skip("no symlinks here")
	}
	user := loggedIn(downloadAPI(t, appBytes))
	user.run("file", "download", fileID).expectExit(t, exitUsage)
	user.run("file", "download", fileID, "--force").expectExit(t, exitOK)
}

func TestAllocateWarnsWhenItCannotTell(t *testing.T) {
	_, user := allocateAPI(t, answers{"devices.list": {noDevices}, "fleet.release": {"error:-32020"}}, startingAnswer)
	got := user.run("device", "allocate", "--platform", "ios")
	got.expectExit(t, exitFailure)
	expectContains(t, got.stderr, "could not confirm")
	// The error is the last line, so a program can find it.
	lines := strings.Split(strings.TrimSpace(got.stderr), "\n")
	expectContains(t, lines[len(lines)-1], `{"error":`)
}

func TestARefusedAllocationLooksForNothing(t *testing.T) {
	fake := newFakeAPI(t, map[string]http.HandlerFunc{
		allocatePath: respond(http.StatusPaymentRequired, `{"error":{"code":"insufficient_credits","message":"no minutes left"}}`),
	})
	loggedIn(fake).run("device", "allocate", "--platform", "ios", "--session", sessionID).expectExit(t, exitLimit)
	if fake.routes() != allocatePath {
		t.Fatalf("requests: %s", fake.routes())
	}
}

func TestNameFilters(t *testing.T) {
	for name, want := range map[string]string{
		"Google Pixel 9":   "EQUALS Google Pixel 9",
		"Apple iPhone 16*": "STARTS_WITH Apple iPhone 16",
		"*iPhone*":         "CONTAINS iPhone",
	} {
		filters, err := (&allocateFlags{name: name}).constraints()
		if err != nil || filters[0].Operator+" "+filters[0].Value != want {
			t.Errorf("%s: %+v, %v", name, filters, err)
		}
	}
}

// Following a hint has to get further than the command line. Hints with a <placeholder> cannot
// be run, and logging in waits for a person.
func TestEveryHintIsACommandThatCanBeRun(t *testing.T) {
	env := &runtimeEnv{}
	outcomes := apiOutcomes()
	hints := make([]string, 0, len(outcomes))
	for _, known := range outcomes {
		hints = append(hints, known.hint)
	}
	for _, err := range []error{
		errNoDevice, errNotYourDevice, errStaleRef, errStillStarting, errAllocateTimeout, errAllocateFailed, errFilter,
		api.ErrStalled, auth.ErrNotLoggedIn,
	} {
		hint := env.classify(t.Context(), nil, err).hint
		if hint == "" {
			t.Errorf("%v has no hint", err)
		}
		hints = append(hints, hint)
	}

	for _, hint := range hints {
		for _, match := range regexp.MustCompile("`mobilenext ([^`<]+)`").FindAllStringSubmatch(hint, -1) {
			args := strings.Fields(match[1])
			if args[0] == "auth" {
				continue
			}
			_, user := deviceAPI(t, answers{"devices.list": {noDevices}})
			if got := user.run(args...); got.exit == exitUsage {
				t.Errorf("%q does not run: %s", match[1], got.stderr)
			}
		}
	}
}

func TestAScreenshotKeepsTheOldOneWhenItFails(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := os.WriteFile("home.png", []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, user := deviceAPI(t, answers{"device.screenshot": {`{"format":"png"}`}})
	user.run("device", "screenshot", "--device", serial, "-o", "home.png").expectExit(t, exitFailure)
	if kept, err := os.ReadFile("home.png"); err != nil || string(kept) != "old" {
		t.Fatalf("kept %q, %v", kept, err)
	}
	if left, _ := filepath.Glob(".mobilenext-*"); len(left) != 0 {
		t.Fatalf("left behind: %v", left)
	}
}
