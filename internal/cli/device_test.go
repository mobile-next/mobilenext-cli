package cli

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
)

const (
	serial       = "00008150-001C30842678401C"
	sessionID    = "0b0c3c0e-8f0e-4c55-9d1c-8f2f7c1d2a3b"
	allocationID = "7d2a90c1-5b0e-4f7a-8c11-2e9f0a4b6d33"
	artifactID   = "9d1c8f2f-7c1d-4a3b-8b0c-3c0e8f0e4c55"
	queueID      = "11111111-2222-4333-8444-555555555555"

	allocatePath = "POST /api/v1/sessions/" + sessionID + "/devices"
	noDevices    = `{"devices":[]}`
)

func deviceJSON(id, state string) string {
	return fmt.Sprintf(`{"id":%q,"name":"iPhone 16","platform":"ios","version":"18.6","state":%q,`+
		`"provider":{"type":"mobilenext","allocationId":%q,"sessionId":%q}}`, id, state, allocationID, sessionID)
}

func devicesJSON(devices ...string) string {
	return `{"devices":[` + strings.Join(devices, ",") + `]}`
}

// rpcCall is one JSON-RPC request the fake server got.
type rpcCall struct {
	Method string         `json:"method"`
	Params map[string]any `json:"params"`
}

// rpcCalls decodes what was sent to /rpc, in order.
func (f *fakeAPI) rpcCalls(t *testing.T) []rpcCall {
	t.Helper()
	var calls []rpcCall
	for _, request := range f.requests {
		if request.route != "POST /rpc" {
			continue
		}
		call := rpcCall{}
		if err := json.Unmarshal([]byte(request.body), &call); err != nil {
			t.Fatal(err)
		}
		calls = append(calls, call)
	}
	return calls
}

func (f *fakeAPI) lastRPC(t *testing.T) rpcCall {
	t.Helper()
	calls := f.rpcCalls(t)
	if len(calls) == 0 {
		t.Fatal("nothing was sent to /rpc")
	}
	return calls[len(calls)-1]
}

// answers maps an RPC method to its successive results, or "error:<code>". The last one repeats.
type answers map[string][]string

// rpc answers /rpc from results, and any other method with the server's own refusal.
func rpc(results answers) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		call := rpcCall{}
		_ = json.NewDecoder(r.Body).Decode(&call)
		left := results[call.Method]
		if len(left) == 0 {
			respond(http.StatusOK, `{"jsonrpc":"2.0","id":1,"error":{"code":-32601,"message":"Method not found","data":"no `+call.Method+`"}}`)(w, r)
			return
		}
		if len(left) > 1 {
			results[call.Method] = left[1:]
		}
		if code, isError := strings.CutPrefix(left[0], "error:"); isError {
			respond(http.StatusOK, `{"jsonrpc":"2.0","id":1,"error":{"code":`+code+`,"message":"refused"}}`)(w, r)
			return
		}
		respond(http.StatusOK, `{"jsonrpc":"2.0","id":1,"result":`+left[0]+`}`)(w, r)
	}
}

// activeSession answers that the session of the test's devices is in this organization.
func activeSession() http.HandlerFunc {
	return respond(http.StatusOK, `{"id":"`+sessionID+`","devices":[]}`)
}

func deviceAPI(t *testing.T, results answers) (*fakeAPI, terminal) {
	t.Helper()
	fake := newFakeAPI(t, map[string]http.HandlerFunc{"POST /rpc": rpc(results), "GET /api/v1/sessions/" + sessionID: activeSession()})
	return fake, loggedIn(fake)
}

func TestEveryIOCommandSendsWhatTheDeviceExpects(t *testing.T) {
	screen := `{"elements":[{"ref":"@e1","rect":{"x":0,"y":0,"width":100,"height":200},` +
		`"children":[{"ref":"@e2","rect":{"x":10,"y":20,"width":30,"height":40}}]}]}`
	for line, want := range map[string]string{
		"tap 100,200":                    `device.io.tap {"x":100,"y":200}`,
		"tap @e2":                        `device.io.tap {"x":25,"y":40}`,
		"doubletap @e1":                  `device.io.doubletap {"x":50,"y":100}`,
		"longpress 1,2 --duration 2s":    `device.io.longpress {"duration":2000,"x":1,"y":2}`,
		"swipe 1,2,3,4":                  `device.io.swipe {"duration":0,"x1":1,"x2":3,"y1":2,"y2":4}`,
		"drag @e1,@e2 --hold 500ms":      `device.io.drag {"duration":800,"from":{"x":50,"y":100},"hold":500,"to":{"x":25,"y":40}}`,
		"drag @e2,300,400":               `device.io.drag {"duration":800,"from":{"x":25,"y":40},"hold":0,"to":{"x":300,"y":400}}`,
		"pinch out":                      `device.io.pinch {"direction":"out","distance":0,"duration":300}`,
		"pinch in --at @e2 --distance 9": `device.io.pinch {"direction":"in","distance":9,"duration":300,"x":25,"y":40}`,
		"button home":                    `device.io.button {"button":"HOME"}`,
		"keys cmd+a backspace":           `device.io.keys {"keys":["cmd+a","backspace"]}`,
		"text hello":                     `device.io.text {"text":"hello"}`,
		"text -- -5":                     `device.io.text {"text":"-5"}`,
		"fill hello":                     `device.io.fill {"text":"hello"}`,
		"keyboard hide":                  `device.io.keyboard.hide {}`,
		"clipboard set hello":            `device.clipboard.set {"text":"hello"}`,
	} {
		method, params, _ := strings.Cut(want, " ")
		fake, user := deviceAPI(t, answers{"device.dump.ui": {screen}, method: {`{"status":"ok","dismissed":true}`}})
		args := append([]string{"device", "io", "--device", serial}, strings.Fields(line)...)
		user.run(args...).expectExit(t, exitOK)

		got := fake.lastRPC(t)
		if got.Params["deviceId"] != serial {
			t.Errorf("%s: device = %v", line, got.Params["deviceId"])
		}
		delete(got.Params, "deviceId")
		sent, err := json.Marshal(got.Params)
		if err != nil {
			t.Fatal(err)
		}
		if got.Method != method || string(sent) != params {
			t.Errorf("%s: sent %s %s, want %s", line, got.Method, sent, want)
		}
	}
}

func TestSnapshotFlagPrintsTheScreenAfterTheAction(t *testing.T) {
	// One answer serves both the lookup of a ref, which reads elements, and the text snapshot.
	screen := `{"elements":[{"ref":"@e1","rect":{"x":0,"y":0,"width":100,"height":200}}],"text":"@e1 [Button] \"Add\"\n"}`
	for line, want := range map[string]string{
		"tap @e1":           "device.io.tap Tapped 50,100.",
		"doubletap 1,2":     "device.io.doubletap Tapped 1,2.",
		"longpress 1,2":     "device.io.longpress Pressed 1,2.",
		"swipe 1,2,3,4":     "device.io.swipe Swiped 1,2 to 3,4.",
		"drag @e1,3,4":      "device.io.drag Dragged 50,100 to 3,4.",
		"pinch out":         "device.io.pinch Pinched out.",
		"pinch in --at @e1": "device.io.pinch Pinched in.",
		"button back":       "device.io.button Pressed BACK.",
		"keys cmd+a":        "device.io.keys Pressed cmd+a.",
		"text hello":        "device.io.text Entered the text.",
		"fill hello":        "device.io.fill Entered the text.",
	} {
		method, message, _ := strings.Cut(want, " ")
		fake, user := deviceAPI(t, answers{"device.dump.ui": {screen}, method: {`{"status":"ok"}`}})
		args := append([]string{"device", "io", "--device", serial}, strings.Fields(line)...)
		got := user.run(append(args, "--snapshot")...)
		got.expectExit(t, exitOK)

		if wantOut := message + "\n\n@e1 [Button] \"Add\"\n"; got.stdout != wantOut {
			t.Errorf("%s: stdout = %q, want %q", line, got.stdout, wantOut)
		}
		calls := fake.rpcCalls(t)
		if len(calls) < 2 || calls[len(calls)-2].Method != method || calls[len(calls)-1].Method != "device.dump.ui" ||
			calls[len(calls)-1].Params["format"] != "text" {
			t.Errorf("%s: sent %v, want %s and then a text snapshot", line, calls, method)
		}
	}
}

func TestSnapshotFlagIsJSONWhenAsked(t *testing.T) {
	_, user := deviceAPI(t, answers{
		"device.io.tap": {`{"status":"ok"}`}, "device.dump.ui": {`{"elements":[{"ref":"@e1","anything":"kept"}]}`},
	})
	got := user.run("device", "io", "tap", "1,2", "--snapshot", "--json", "--device", serial)
	got.expectExit(t, exitOK)
	if got.stdout != `{"status":"ok","snapshot":{"elements":[{"ref":"@e1","anything":"kept"}]}}`+"\n" {
		t.Fatalf("stdout = %q", got.stdout)
	}
}

func TestWithoutTheSnapshotFlagNoSnapshotIsTaken(t *testing.T) {
	fake, user := deviceAPI(t, answers{"device.io.tap": {`{"status":"ok"}`}})
	user.run("device", "io", "tap", "1,2", "--device", serial).expectExit(t, exitOK)
	if calls := fake.rpcCalls(t); len(calls) != 1 {
		t.Fatalf("sent %v", calls)
	}
}

func TestAFailedSnapshotStillReportsTheActionAsDone(t *testing.T) {
	for _, flags := range [][]string{nil, {"--json"}} {
		fake, user := deviceAPI(t, answers{"device.io.tap": {`{"status":"ok"}`}, "device.dump.ui": {"error:-32603"}})
		got := user.run(append([]string{"device", "io", "tap", "1,2", "--snapshot", "--device", serial}, flags...)...)
		// A failure could be retried, and tap twice.
		got.expectExit(t, exitOK)
		if got.stdout != `{"status":"ok"}`+"\n" {
			t.Errorf("%v: stdout = %q", flags, got.stdout)
		}
		expectContains(t, got.stderr, "Warning: the snapshot failed")
		// The way to the screen names the device, which may not be the only one.
		expectContains(t, got.stderr, "`mobilenext device snapshot --device "+serial+"`")
		if calls := fake.rpcCalls(t); calls[0].Method != "device.io.tap" {
			t.Fatalf("sent %v", calls)
		}
	}
}

func TestSnapshotFlagIsOnlyOnActionsThatChangeTheScreen(t *testing.T) {
	_, user := deviceAPI(t, nil)
	for _, line := range []string{"clipboard set hi", "clipboard get", "keyboard status", "keyboard hide"} {
		args := append([]string{"device", "io", "--device", serial}, strings.Fields(line)...)
		user.run(append(args, "--snapshot")...).expectExit(t, exitUsage)
	}
}

func TestFillWithAnEmptyTextClearsTheField(t *testing.T) {
	fake, user := deviceAPI(t, answers{"device.io.fill": {`{"status":"ok"}`}})
	user.run("device", "io", "fill", "", "--device", serial).expectExit(t, exitOK)
	if text, sent := fake.lastRPC(t).Params["text"]; !sent || text != "" {
		t.Fatalf("text = %v, sent = %v", text, sent)
	}
}

func TestWrongDeviceUsageNeverReachesTheServer(t *testing.T) {
	fake, user := deviceAPI(t, nil)
	for _, line := range []string{
		"io tap 100",
		"io tap 1,2,3",
		"io tap -- -1,2",
		"io tap e5",
		"io drag @e1",
		"io pinch sideways",
		"io longpress 1,2 --duration 1m",
		"io bogus",
		"url example.com",
		"orientation set sideways",
		"screenshot --format gif",
		"screenshot --quality 50",
		"screenshot --clip 1,2,3",
		"logs --filter nonsense",
		"logs --filter bogus=1",
		"logs --level loud",
		"app launch com.acme --env NOPE",
		"allocate",
		"allocate --platform windows",
		"allocate --platform ios --version >=",
		"allocate --platform ios --version >=latest",
		"allocate --platform ios --version 18.x",
		"allocate --platform ios --name *",
		"screenshot --scale 0",
		"screenshot --scale NaN",
		"screenshot --format jpeg --quality 0",
		"io pinch out --distance -5",
		"io drag 1,2,3,4 --hold 2562047h --duration 2562047h",
		"allocate --platform ios --launch",
		"allocate --platform ios --timeout 2h",
	} {
		args := append([]string{"device"}, strings.Fields(line)...)
		if got := user.run(args...); got.exit != exitUsage {
			t.Errorf("%q: exit = %d, want %d (%s)", line, got.exit, exitUsage, got.stderr)
		}
	}
	user.run("device", "release", "").expectExit(t, exitUsage)
	if len(fake.requests) != 0 {
		t.Fatalf("the API was called: %s", fake.routes())
	}
}

func TestTheOnlyRunningDeviceIsTheDefault(t *testing.T) {
	starting := deviceJSON(allocationID, "allocating")
	for name, tt := range map[string]struct {
		devices string
		exit    int
	}{
		"one":             {devicesJSON(deviceJSON(serial, "online"), starting), exitOK},
		"several":         {devicesJSON(deviceJSON(serial, "online"), deviceJSON("other", "online")), exitUsage},
		"none":            {noDevices, exitNotFound},
		"one not ready":   {devicesJSON(starting), exitNotFound},
		"one that failed": {devicesJSON(deviceJSON(allocationID, "error")), exitNotFound},
	} {
		fake, user := deviceAPI(t, answers{"devices.list": {tt.devices}, "device.io.button": {`{"status":"ok"}`}})
		got := user.run("device", "io", "button", "home")
		if got.exit != tt.exit {
			t.Errorf("%s: exit = %d, want %d (%s)", name, got.exit, tt.exit, got.stderr)
		}
		if tt.exit == exitOK && fake.lastRPC(t).Params["deviceId"] != serial {
			t.Errorf("%s: acted on %v", name, fake.lastRPC(t).Params["deviceId"])
		}
	}

	// The environment does not choose one: with several, only --device does.
	_, user := deviceAPI(t, answers{"devices.list": {devicesJSON(deviceJSON(serial, "online"), deviceJSON("other", "online"))}})
	user.env["MOBILENEXT_DEVICE"] = serial
	user.run("device", "io", "button", "home").expectExit(t, exitUsage)
}

func TestADeviceErrorKeepsItsCause(t *testing.T) {
	fake := newFakeAPI(t, map[string]http.HandlerFunc{
		"POST /rpc": respond(http.StatusOK, `{"jsonrpc":"2.0","id":1,"error":{"code":-32020,"message":"Device not allocated",`+
			`"data":"device is not allocated to this user"}}`),
	})
	got := loggedIn(fake).run("device", "io", "tap", "1,2", "--device", "nope")
	got.expectExit(t, exitNotFound)
	expectContains(t, got.stderr, `{"code":"device_not_allocated","message":"device is not allocated to this user"`+
		`,"hint":"run `+"`mobilenext device list`"+` to see your devices"}`)
}

func TestAStaleRefIsRefused(t *testing.T) {
	fake, user := deviceAPI(t, answers{"device.dump.ui": {`{"elements":[{"ref":"@e1"}]}`}})
	user.run("device", "io", "tap", "@e9", "--device", serial).expectExit(t, exitNotFound)
	if last := fake.lastRPC(t); last.Method != "device.dump.ui" {
		t.Fatalf("sent %s", last.Method)
	}
}

func TestSnapshotIsTextWhenPipedAndJSONWhenAsked(t *testing.T) {
	text := `{"text":"@e1 [Window]\n  @e2 [Button] \"Add\"\n"}`
	_, user := deviceAPI(t, answers{"device.dump.ui": {text}})
	if got := user.run("device", "snapshot", "--device", serial); got.stdout != "@e1 [Window]\n  @e2 [Button] \"Add\"\n" {
		t.Fatalf("stdout = %q", got.stdout)
	}

	_, user = deviceAPI(t, answers{"device.dump.ui": {`{"elements":[{"ref":"@e1","anything":"kept"}]}`}})
	got := user.run("device", "snapshot", "--device", serial, "--json")
	if got.stdout != `{"elements":[{"ref":"@e1","anything":"kept"}]}`+"\n" {
		t.Fatalf("stdout = %q", got.stdout)
	}
}

func TestScreenshotFormatFollowsTheFilename(t *testing.T) {
	t.Chdir(t.TempDir())
	image := []byte("pretend this is a jpeg")
	fake, user := deviceAPI(t, answers{
		"device.screenshot": {`{"format":"jpeg","data":"data:image/jpeg;base64,` + base64.StdEncoding.EncodeToString(image) + `"}`},
	})
	user.run("device", "screenshot", "--device", serial, "-o", "home.jpg", "--clip", "1,2,3,4").expectExit(t, exitOK)
	saved, err := os.ReadFile("home.jpg")
	if err != nil || !bytes.Equal(saved, image) {
		t.Fatalf("saved %q, %v", saved, err)
	}
	if params := fake.lastRPC(t).Params; params["format"] != "jpeg" || fmt.Sprint(params["clip"]) != "map[height:4 width:3 x:1 y:2]" {
		t.Fatalf("params = %v", params)
	}
	if got := user.run("device", "screenshot", "--device", serial, "-o", "-"); got.stdout != string(image) {
		t.Fatalf("stdout = %q", got.stdout)
	}
}

func TestLogsReadTheWholeBacklogThenStop(t *testing.T) {
	fake, user := deviceAPI(t, answers{"device.logs.read": {
		`{"cursor":10,"entries":[],"more":true,"collecting":true}`,
		`{"cursor":20,"entries":[{"message":"one"}],"more":true,"collecting":true}`,
		`{"cursor":30,"entries":[{"message":"two"}],"more":false,"collecting":true}`,
	}})
	got := picked(t, user.run("device", "logs", "--device", serial, "--since", "5m", "--level", "error", "--filter", "tag!=noise"), ".message")
	got.expectExit(t, exitOK)
	if got.stdout != "one\ntwo\n" {
		t.Fatalf("stdout = %q", got.stdout)
	}

	calls := fake.rpcCalls(t)
	progress := make([]string, 0, len(calls))
	for _, call := range calls {
		progress = append(progress, fmt.Sprintf("%v/%v", call.Params["cursor"], call.Params["since"]))
	}
	// Since stays until entries start: the server needs it to find where to begin.
	if got := strings.Join(progress, " "); got != "<nil>/300 10/300 20/<nil>" {
		t.Fatalf("cursor/since = %s", got)
	}
	if calls[0].Params["minLevel"] != "error" || fmt.Sprint(calls[0].Params["filter"]) != "[tag!=noise]" {
		t.Fatalf("params = %v", calls[0].Params)
	}
}

func TestLogsFollowUntilTheLimit(t *testing.T) {
	fake, user := deviceAPI(t, answers{"device.logs.read": {
		`{"cursor":1,"entries":[{"message":"one"}],"more":false,"collecting":true}`,
		`{"cursor":2,"entries":[{"message":"two"}],"more":false,"collecting":true}`,
	}})
	got := user.run("device", "logs", "--device", serial, "--follow", "--limit", "2")
	got.expectExit(t, exitOK)
	if got.stdout != "{\"message\":\"one\"}\n{\"message\":\"two\"}\n" {
		t.Fatalf("stdout = %q", got.stdout)
	}
	if params := fake.lastRPC(t).Params; params["waitMs"] != float64(20000) || params["limit"] != float64(1) {
		t.Fatalf("params = %v", params)
	}
}

// allocateAPI answers an allocation with each of allocated in turn, the last one repeating.
func allocateAPI(t *testing.T, results answers, allocated ...string) (*fakeAPI, terminal) {
	t.Helper()
	handlers := map[string]http.HandlerFunc{
		"POST /rpc":             rpc(results),
		"POST /api/v1/sessions": respond(http.StatusCreated, `{"id":"`+sessionID+`","object":"session"}`),
		allocatePath: func(w http.ResponseWriter, r *http.Request) {
			status := http.StatusAccepted
			if strings.Contains(allocated[0], `"device":`) {
				status = http.StatusCreated
			}
			respond(status, allocated[0])(w, r)
			if len(allocated) > 1 {
				allocated = allocated[1:]
			}
		},
		"DELETE /api/v1/queued-allocations/" + queueID: respond(http.StatusNoContent, ""),
	}
	fake := newFakeAPI(t, handlers)
	return fake, loggedIn(fake)
}

const (
	queuedAnswer   = `{"object":"queued_allocation","id":"` + queueID + `","status":"queued","position":1}`
	startingAnswer = `{"object":"on_demand_allocation","allocationId":"` + allocationID + `",` +
		`"sessionId":"` + sessionID + `","state":"allocating"}`
)

func TestAllocateWaitsInLineAndThenForTheDevice(t *testing.T) {
	fake, user := allocateAPI(t,
		// The device is missing from one check while it moves between the server's tables.
		answers{"devices.list": {devicesJSON(deviceJSON(allocationID, "allocating")), noDevices, devicesJSON(deviceJSON(serial, "online"))}},
		queuedAnswer, startingAnswer)
	got := picked(t, user.run("device", "allocate", "--platform", "ios", "--version", ">=18", "--version", "<26", "--name", "iPhone*"),
		".id, .sessionId, .allocationId")
	got.expectExit(t, exitOK)
	if want := serial + "\n" + sessionID + "\n" + allocationID + "\n"; got.stdout != want {
		t.Fatalf("stdout = %q, want %q", got.stdout, want)
	}

	var bodies []string
	for _, request := range fake.requests {
		if request.route == allocatePath {
			bodies = append(bodies, request.body)
		}
	}
	filters := `{"filters":[{"attribute":"platform","operator":"EQUALS","value":"ios"},` +
		`{"attribute":"version","operator":"GREATER_THAN_OR_EQUALS","value":"18"},` +
		`{"attribute":"version","operator":"LESS_THAN","value":"26"},` +
		`{"attribute":"name","operator":"STARTS_WITH","value":"iPhone"}],"queue":`
	want := []string{filters + `{"expiresIn":900}}`, filters + `{"id":"` + queueID + `"}}`}
	normalized := make([]string, 0, len(bodies))
	for _, body := range bodies {
		normalized = append(normalized, strings.NewReplacer(`>`, ">", `<`, "<").Replace(body))
	}
	if strings.Join(normalized, "\n") != strings.Join(want, "\n") {
		t.Fatalf("sent:\n%s\nwant:\n%s", strings.Join(normalized, "\n"), strings.Join(want, "\n"))
	}
}

func TestAllocateSaysHowLongThePlatformTakesToStart(t *testing.T) {
	for platform, want := range map[string]string{
		"android": "Starting a device. This usually takes 30 seconds...",
		"ios":     "Starting a device. This usually takes 100 seconds...",
	} {
		_, user := allocateAPI(t, answers{"devices.list": {devicesJSON(deviceJSON(serial, "online"))}}, startingAnswer)
		user.interactive = true
		got := user.run("device", "allocate", "--platform", platform)
		got.expectExit(t, exitOK)
		expectContains(t, got.stderr, want)
	}
}

func TestAllocateLinksToTheSessionsPage(t *testing.T) {
	fake, user := allocateAPI(t, answers{"devices.list": {devicesJSON(deviceJSON(serial, "online"))}}, startingAnswer)
	page := fake.URL + "/dashboard/sessions/" + sessionID

	got := user.run("device", "allocate", "--platform", "ios")
	got.expectExit(t, exitOK)
	expectContains(t, got.stdout, `"webUrl":"`+page+`"`)
	expectContains(t, got.stdout, `"id":"`+serial+`"`)

	fake, user = allocateAPI(t, answers{"devices.list": {devicesJSON(deviceJSON(serial, "online"))}}, startingAnswer)
	user.interactive = true
	got = user.run("device", "allocate", "--platform", "ios")
	got.expectExit(t, exitOK)
	expectContains(t, got.stdout, fake.URL+"/dashboard/sessions/"+sessionID)
}

func TestOnlyASessionUUIDGetsALink(t *testing.T) {
	base, err := url.Parse("https://app.mobilenext.ai")
	if err != nil {
		t.Fatal(err)
	}
	if got := sessionWebURL(base, sessionID); got != "https://app.mobilenext.ai/dashboard/sessions/"+sessionID {
		t.Errorf("link = %q", got)
	}
	for _, id := range []string{"", "../billing", "abc"} {
		if got := sessionWebURL(base, id); got != "" {
			t.Errorf("%q: link = %q", id, got)
		}
	}

	// A password or a query in the API's address is never printed; a path is kept.
	secret, err := url.Parse("https://user:hunter2@fleet.example.com/api/?token=abc#frag")
	if err != nil {
		t.Fatal(err)
	}
	if got := sessionWebURL(secret, sessionID); got != "https://fleet.example.com/api/dashboard/sessions/"+sessionID {
		t.Errorf("link = %q", got)
	}
}

func TestAllocateLinksTheSessionAlsoWhenTheAnswerLeavesItOut(t *testing.T) {
	ready := `{"allocationId":"` + allocationID + `","device":{"id":"` + serial + `","name":"iPhone 16","platform":"ios",` +
		`"state":"online","provider":{"type":"mobilenext","allocationId":"` + allocationID + `"}}}`
	fake, user := allocateAPI(t, nil, ready)
	got := user.run("device", "allocate", "--platform", "ios")
	got.expectExit(t, exitOK)
	expectContains(t, got.stdout, `"sessionId":"`+sessionID+`"`)
	expectContains(t, got.stdout, `"webUrl":"`+fake.URL+"/dashboard/sessions/"+sessionID+`"`)
}

func TestAllocateReturnsADeviceThatIsAlreadyRunning(t *testing.T) {
	ready := `{"allocationId":"` + allocationID + `","device":` + deviceJSON(serial, "online") + `}`
	fake, user := allocateAPI(t, nil, ready)
	got := picked(t, user.run("device", "allocate", "--platform", "ios", "--session", sessionID), ".id")
	if got.stdout != serial+"\n" {
		t.Fatalf("stdout = %q, stderr = %q", got.stdout, got.stderr)
	}
	if fake.routes() != allocatePath {
		t.Fatalf("requests: %s", fake.routes())
	}
}

func TestAllocateWithoutWaitingNeitherQueuesNorPolls(t *testing.T) {
	fake, user := allocateAPI(t, nil, startingAnswer)
	got := picked(t, user.run("device", "allocate", "--platform", "android", "--no-wait"), ".id, .state")
	if got.stdout != allocationID+"\nallocating\n" {
		t.Fatalf("stdout = %q, stderr = %q", got.stdout, got.stderr)
	}
	if strings.Contains(fake.requests[1].body, "queue") || len(fake.requests) != 2 {
		t.Fatalf("requests: %s, body %s", fake.routes(), fake.requests[1].body)
	}
}

func TestAllocateReportsADeviceThatFailsToStart(t *testing.T) {
	_, user := allocateAPI(t, answers{"devices.list": {devicesJSON(deviceJSON(allocationID, "error"))}}, startingAnswer)
	got := user.run("device", "allocate", "--platform", "ios")
	got.expectExit(t, exitFailure)
	expectContains(t, got.stderr, "failed to start")
}

func TestAllocateGivesTheDeviceBackWhenItGivesUp(t *testing.T) {
	results := func() answers {
		return answers{
			"devices.list":  {devicesJSON(deviceJSON(allocationID, "allocating"), `{"id":"not-mine","state":"online"}`)},
			"fleet.release": {`{"status":"ok"}`},
		}
	}

	fake, user := allocateAPI(t, results(), startingAnswer)
	got := user.run("device", "allocate", "--platform", "ios", "--timeout", "500ms")
	got.expectExit(t, exitTimeout)
	expectContains(t, got.stderr, "in time")
	expectReleased(t, fake)

	fake, user = allocateAPI(t, results(), startingAnswer)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	fake.onRequest = func(route string) {
		if route == "POST /rpc" {
			cancel()
		}
	}
	user.runContext(ctx, "device", "allocate", "--platform", "ios").expectExit(t, exitInterrupted)
	expectReleased(t, fake)
}

func expectReleased(t *testing.T, fake *fakeAPI) {
	t.Helper()
	var released []any
	for _, call := range fake.rpcCalls(t) {
		if call.Method == "fleet.release" {
			released = append(released, call.Params["deviceId"])
		}
	}
	if len(released) != 1 || released[0] != allocationID {
		t.Fatalf("released %v, want only %s", released, allocationID)
	}
}

func TestAllocateLeavesTheLineWhenItGivesUp(t *testing.T) {
	fake, user := allocateAPI(t, answers{"devices.list": {noDevices}}, queuedAnswer)
	user.run("device", "allocate", "--platform", "ios", "--timeout", "500ms").expectExit(t, exitTimeout)
	expectContains(t, fake.routes(), "DELETE /api/v1/queued-allocations/"+queueID)
}

func TestInstallUploadsAPathAndInstallsItOnTheSessionsDevice(t *testing.T) {
	install := "POST /api/v1/sessions/" + sessionID + "/devices/" + serial + "/install"
	fake := newFakeAPI(t, map[string]http.HandlerFunc{
		"POST /rpc": rpc(answers{
			"devices.list": {strings.ReplaceAll(devicesJSON(deviceJSON(serial, "online")), `"ios"`, `"android"`)},
		}),
		"GET /api/v1/sessions/" + sessionID: activeSession(),
		"POST /api/v1/files":                respond(http.StatusOK, fileJSON("ready", "")),
		install: respond(http.StatusOK,
			`{"file":"`+fileID+`","status":"installed","bundleId":"com.acme.shop","launched":true}`),
	})
	got := picked(t, loggedIn(fake).run("device", "install", writeApp(t, "shop.apk"), "--launch"), ".bundleId")
	if got.stdout != "com.acme.shop\n" {
		t.Fatalf("stdout = %q, stderr = %q", got.stdout, got.stderr)
	}
	if body := fake.requests[len(fake.requests)-1].body; body != `{"file":"`+fileID+`","launchAfterInstall":true}` {
		t.Fatalf("body = %s", body)
	}
}

func TestReleaseTakesTheOnlyDeviceOrANamedOne(t *testing.T) {
	results := answers{
		"devices.list":  {devicesJSON(deviceJSON(serial, "online"))},
		"fleet.release": {`{"status":"ok","durationSeconds":90}`},
	}
	fake, user := deviceAPI(t, results)
	got := user.run("device", "release")
	if want := `{"id":"` + serial + `","released":true,"durationSeconds":90}` + "\n"; got.stdout != want {
		t.Fatalf("stdout = %q, stderr = %q", got.stdout, got.stderr)
	}
	user.run("device", "release", "another").expectExit(t, exitOK)
	if id := fake.lastRPC(t).Params["deviceId"]; id != "another" {
		t.Fatalf("released %v", id)
	}
}

func TestArtifactDownloadFollowsTheLinkWithoutTheToken(t *testing.T) {
	t.Chdir(t.TempDir())
	base := "/api/v1/sessions/" + sessionID + "/artifacts/" + artifactID
	var fake *fakeAPI
	fake = newFakeAPI(t, map[string]http.HandlerFunc{
		"GET " + base: respond(http.StatusOK, `{"id":"`+artifactID+`","kind":"video","name":"run.mp4","size":5}`),
		"GET " + base + "/download": func(w http.ResponseWriter, r *http.Request) {
			respond(http.StatusOK, `{"url":"`+fake.URL+base+`/file?signature=s"}`)(w, r)
		},
		"GET " + base + "/file": func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/storage", http.StatusFound) },
		"GET /storage":          respond(http.StatusOK, "video"),
	})
	loggedIn(fake).run("artifact", "download", sessionID, artifactID).expectExit(t, exitOK)
	if saved, err := os.ReadFile("run.mp4"); err != nil || string(saved) != "video" {
		t.Fatalf("saved %q, %v", saved, err)
	}
	for _, request := range fake.requests[2:] {
		if request.authorization != "" {
			t.Fatalf("%s got the token", request.route)
		}
	}
}

func TestArtifactListSendsItsFilters(t *testing.T) {
	fake := newFakeAPI(t, map[string]http.HandlerFunc{
		"GET /api/v1/sessions/" + sessionID + "/artifacts": respond(http.StatusOK, `{"object":"list","data":[]}`),
	})
	loggedIn(fake).run("artifact", "list", sessionID, "--kind", "video", "--allocation", allocationID).expectExit(t, exitOK)
	if want := "device=" + allocationID + "&kind=video"; fake.requests[0].query != want {
		t.Fatalf("query = %s, want %s", fake.requests[0].query, want)
	}
	loggedIn(fake).run("artifact", "list", sessionID, "--allocation", serial).expectExit(t, exitUsage)
}

func TestBalanceReadsAsTimeInATerminal(t *testing.T) {
	fake := newFakeAPI(t, map[string]http.HandlerFunc{
		"GET /api/v1/billing/balance": respond(http.StatusOK,
			`{"object":"balance","accountType":"starter","overageCapUsd":25,"resources":[{"resource":"mobile","secondsRemaining":11400}]}`),
	})
	person := loggedIn(fake)
	person.interactive = true
	got := person.run("billing", "balance")
	got.expectExit(t, exitOK)
	expectContains(t, got.stdout, "3h10m0s")
	expectContains(t, got.stdout, "$25.00")
}

func TestAnInstalledAppIsNamedLikeAStoredOne(t *testing.T) {
	_, user := deviceAPI(t, answers{
		"device.apps.list": {`[{"packageName":"com.acme.shop","appName":"Shop","version":"4.2.0","versionCode":"4201"}]`},
	})
	got := user.run("device", "app", "list", "--device", serial)
	want := `{"object":"list","data":[{"bundleId":"com.acme.shop","name":"Shop","version":"4.2.0","buildNumber":"4201"}]}` + "\n"
	if got.stdout != want {
		t.Fatalf("stdout = %s, stderr = %s", got.stdout, got.stderr)
	}
}

func TestAnExpiredTokenOverRPCMeansLogIn(t *testing.T) {
	_, user := deviceAPI(t, answers{"devices.list": {"error:-32002"}})
	user.run("device", "list").expectExit(t, exitAuth)
}
