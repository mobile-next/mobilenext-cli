package cli

import (
	"net/http"
	"testing"
)

func TestCrashesListNamesEachCrashWithTheIDGetTakes(t *testing.T) {
	fake, user := deviceAPI(t, answers{"device.crashes.list": {
		`[{"processName":"Milliways","timestamp":"2026-12-17 10:21:07","id":"Milliways-2026-12-17-102107.ips"}]`,
	}})
	got := user.run("device", "crashes", "list", "--device", serial)
	got.expectExit(t, exitOK)
	want := `{"object":"list","data":[{"id":"Milliways-2026-12-17-102107.ips","process":"Milliways",` +
		`"timestamp":"2026-12-17 10:21:07"}]}` + "\n"
	if got.stdout != want {
		t.Fatalf("stdout = %q, want %q", got.stdout, want)
	}
	if call := fake.lastRPC(t); call.Method != "device.crashes.list" || call.Params["deviceId"] != serial {
		t.Fatalf("sent %v", call)
	}
}

func TestADeviceWithoutCrashesListsNone(t *testing.T) {
	// A device answers null for an empty list.
	_, user := deviceAPI(t, answers{"device.crashes.list": {"null"}})
	got := user.run("device", "crashes", "list", "--device", serial)
	got.expectExit(t, exitOK)
	if got.stdout != `{"object":"list","data":[]}`+"\n" {
		t.Fatalf("stdout = %q", got.stdout)
	}
}

func TestAnAnswerWithoutAResultIsNoEmptyList(t *testing.T) {
	// null is an empty list, but a reply with no result at all is broken.
	fake := newFakeAPI(t, map[string]http.HandlerFunc{"POST /rpc": respond(http.StatusOK, `{"jsonrpc":"2.0","id":1}`)})
	got := loggedIn(fake).run("device", "crashes", "list", "--device", serial)
	if got.exit == exitOK {
		t.Fatalf("exit = 0, stdout = %q", got.stdout)
	}
}

func TestCrashesGetPrintsTheReportAsTextUnlessJSONIsAsked(t *testing.T) {
	report := `{"id":"data_app_crash@1793890484176","content":"FATAL EXCEPTION: main\n\tat Cart.apply(Cart.kt:42)"}`
	fake, user := deviceAPI(t, answers{"device.crashes.get": {report}})
	got := user.run("device", "crashes", "get", "data_app_crash@1793890484176", "--device", serial)
	got.expectExit(t, exitOK)
	if got.stdout != "FATAL EXCEPTION: main\n\tat Cart.apply(Cart.kt:42)\n" {
		t.Fatalf("stdout = %q", got.stdout)
	}
	if call := fake.lastRPC(t); call.Method != "device.crashes.get" || call.Params["id"] != "data_app_crash@1793890484176" {
		t.Fatalf("sent %v", call)
	}

	_, user = deviceAPI(t, answers{"device.crashes.get": {report}})
	got = user.run("device", "crashes", "get", "data_app_crash@1793890484176", "--device", serial, "--json")
	got.expectExit(t, exitOK)
	if got.stdout != report+"\n" {
		t.Fatalf("stdout = %q", got.stdout)
	}
}

// deviceFails answers every device method with an error from the device, as mobilecli words it.
func deviceFails(t *testing.T, message string) terminal {
	t.Helper()
	fake := newFakeAPI(t, map[string]http.HandlerFunc{
		"POST /rpc": respond(http.StatusOK, `{"jsonrpc":"2.0","id":1,"error":{"code":-32603,"message":"Internal error",`+
			`"data":"`+message+`"}}`),
	})
	return loggedIn(fake)
}

func TestAnUnknownCrashIDPointsToTheList(t *testing.T) {
	for _, message := range []string{
		"failed to get crash on device " + serial + ": crash list not found",
		"failed to get crash on device " + serial + ": crash list not found: no such file",
		"crash nope not found",
	} {
		got := deviceFails(t, message).run("device", "crashes", "get", "nope", "--device", serial)
		got.expectExit(t, exitNotFound)
		expectContains(t, got.stderr, `"code":"crash_not_found"`)
		expectContains(t, got.stderr, "`mobilenext device crashes list --device "+serial+"`")
	}
}

func TestOtherCrashErrorsAreNotAMissingReport(t *testing.T) {
	got := deviceFails(t, "error finding device: device not found").run("device", "crashes", "get", "nope", "--device", serial)
	if got.exit == exitOK {
		t.Fatal("exit = 0")
	}
	if got.exit == exitNotFound {
		t.Fatalf("a device error reads as a missing crash: %s", got.stderr)
	}
}
