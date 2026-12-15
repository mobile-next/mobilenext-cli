package auth

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"runtime"
	"strings"
	"testing"

	"github.com/zalando/go-keyring"
)

const wantToken = "mob_from_login"

func newFlow(t *testing.T, handler http.HandlerFunc) *Flow {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	base, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	return &Flow{Base: base, Notify: func(string) {}}
}

func visit(t *testing.T, target string) int {
	t.Helper()
	resp, err := http.Get(target)
	if err != nil {
		t.Error(err)
		return 0
	}
	_ = resp.Body.Close()
	return resp.StatusCode
}

func TestBrowserLoginExchangesTheCodeItsOwnRedirectBrought(t *testing.T) {
	var challenge string
	flow := newFlow(t, func(w http.ResponseWriter, r *http.Request) {
		sum := sha256.Sum256([]byte(r.FormValue("code_verifier")))
		if r.FormValue("code") != "the-code" || base64.RawURLEncoding.EncodeToString(sum[:]) != challenge {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_, _ = io.WriteString(w, `{"access_token":"`+wantToken+`"}`)
	})
	flow.OpenBrowser = func(_ context.Context, target string) error {
		login, err := url.Parse(target)
		if err != nil {
			return err
		}
		challenge = login.Query().Get("code_challenge")
		redirect, state := login.Query().Get("redirect_uri"), login.Query().Get("state")
		go func() {
			if status := visit(t, redirect+"?code=forged&state=wrong"); status != http.StatusNotFound {
				t.Errorf("a forged redirect got HTTP %d", status)
			}
			visit(t, redirect+"?code=the-code&state="+state)
		}()
		return nil
	}

	token, err := flow.Browser(t.Context())
	if err != nil || token != wantToken {
		t.Fatalf("token = %q, err = %v", token, err)
	}
}

func TestBrowserLoginReportsADenial(t *testing.T) {
	flow := newFlow(t, http.NotFound)
	flow.OpenBrowser = func(_ context.Context, target string) error {
		login, err := url.Parse(target)
		if err != nil {
			return err
		}
		go visit(t, login.Query().Get("redirect_uri")+"?error=access_denied&state="+login.Query().Get("state"))
		return nil
	}
	if _, err := flow.Browser(t.Context()); !errors.Is(err, ErrLoginFailed) {
		t.Fatalf("err = %v", err)
	}
}

func TestDeviceLoginWaitsForApproval(t *testing.T) {
	polls := 0
	flow := newFlow(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == deviceCodePath {
			_, _ = io.WriteString(w, `{"device_code":"d1","user_code":"ABCD-EFGH","verification_uri":"https://x","expires_in":60,"interval":1}`)
			return
		}
		request := deviceTokenRequest{}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil || request.DeviceCode != "d1" {
			t.Errorf("request = %+v, err = %v", request, err)
		}
		polls++
		if polls == 1 {
			_, _ = io.WriteString(w, `{"error":"authorization_pending"}`)
			return
		}
		_, _ = io.WriteString(w, `{"access_token":"`+wantToken+`"}`)
	})
	token, err := flow.Device(t.Context())
	if err != nil || token != wantToken || polls != 2 {
		t.Fatalf("token = %q, polls = %d, err = %v", token, polls, err)
	}
}

func newTestStore(t *testing.T) *Store {
	t.Helper()
	keyring.MockInit()
	dir := t.TempDir()
	store, err := NewStore(func(string) string { return dir })
	if err != nil {
		t.Fatal(err)
	}
	return store
}

func expectSource(t *testing.T, store *Store, want Source) {
	t.Helper()
	credential, err := store.Load("host")
	if err != nil || credential.Source != want || credential.Token != wantToken {
		t.Fatalf("credential = %+v, err = %v, want it from %s", credential, err, want)
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestATokenIsOnlyForItsOwnHost(t *testing.T) {
	store := newTestStore(t)
	for _, save := range []func(string, string) error{store.SaveToFile, store.SaveToKeyring} {
		must(t, save("app.mobilenext.ai", wantToken))
		if _, err := store.Load("localhost:8080"); !errors.Is(err, ErrNotLoggedIn) {
			t.Fatalf("err = %v", err)
		}
	}
}

func TestTheCredentialsFileIsPrivate(t *testing.T) {
	store := newTestStore(t)
	must(t, store.SaveToFile("host", wantToken))
	info, err := os.Stat(store.path("host"))
	must(t, err)
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %v", info.Mode())
	}
}

func TestATokenIsKeptInOnePlace(t *testing.T) {
	store := newTestStore(t)
	must(t, store.SaveToFile("host", wantToken))
	must(t, store.SaveToKeyring("host", wantToken))
	expectSource(t, store, SourceKeyring)
	if content, err := os.ReadFile(store.path("host")); err != nil || strings.Contains(string(content), wantToken) {
		t.Fatalf("a plaintext copy is left: %s, %v", content, err)
	}

	must(t, store.SaveToFile("host", wantToken))
	expectSource(t, store, SourceFile)
	if _, err := keyring.Get(keyringService, "host"); !errors.Is(err, keyring.ErrNotFound) {
		t.Fatalf("a copy is left in the keyring: %v", err)
	}
}

var errLocked = errors.New("keyring is locked")

func TestLogoutFailsWhileTheKeyringStillHasAToken(t *testing.T) {
	store := newTestStore(t)
	must(t, store.SaveToKeyring("host", wantToken))
	keyring.MockInitWithError(errLocked)
	must(t, store.SaveToFile("host", wantToken))
	if err := store.Delete("host"); !errors.Is(err, errLocked) {
		t.Fatalf("err = %v", err)
	}
	// The file copy is gone all the same, and the next logout still knows.
	if _, err := store.Load("host"); !errors.Is(err, errLocked) {
		t.Fatalf("err = %v", err)
	}
	if err := store.Delete("host"); !errors.Is(err, errLocked) {
		t.Fatalf("err = %v", err)
	}
}

func TestAMachineWithoutAKeyring(t *testing.T) {
	store := newTestStore(t)
	keyring.MockInitWithError(keyring.ErrUnsupportedPlatform)
	if _, err := store.Load("host"); !errors.Is(err, ErrNotLoggedIn) {
		t.Fatalf("load: %v", err)
	}
	if err := store.SaveToKeyring("host", wantToken); err == nil {
		t.Fatal("saved to a keyring that is not there")
	}
	must(t, store.SaveToFile("host", wantToken))
	expectSource(t, store, SourceFile)
	must(t, store.Delete("host"))
	if err := store.Delete("host"); !errors.Is(err, ErrNotLoggedIn) {
		t.Fatalf("second logout: %v", err)
	}
}

func TestALoginFromBeforeNotesIsNoted(t *testing.T) {
	store := newTestStore(t)
	must(t, keyring.Set(keyringService, "host", wantToken))
	expectSource(t, store, SourceKeyring)
	keyring.MockInitWithError(errLocked)
	if err := store.Delete("host"); !errors.Is(err, errLocked) {
		t.Fatalf("logout hid that the keyring has a token: %v", err)
	}
}

func TestLogoutSaysWhenItCouldNotCheckTheKeyring(t *testing.T) {
	store := newTestStore(t)
	keyring.MockInitWithError(errLocked)
	must(t, store.SaveToFile("host", wantToken))
	if err := store.Delete("host"); !errors.Is(err, ErrKeyringUnchecked) || errors.Is(err, ErrNotLoggedIn) {
		t.Fatalf("err = %v", err)
	}
	if err := store.Delete("host"); !errors.Is(err, ErrKeyringUnchecked) || !errors.Is(err, ErrNotLoggedIn) {
		t.Fatalf("second logout: %v", err)
	}
}

func TestATokenTheKeyringKeptIsNotDeleted(t *testing.T) {
	for name, read := range map[string]func() (string, error){
		"still there": func() (string, error) { return wantToken, nil },
		"no answer":   func() (string, error) { return "", errLocked },
	} {
		if err := verifyDeleted(read); !errors.Is(err, errNotDeleted) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	must(t, verifyDeleted(func() (string, error) { return "", keyring.ErrNotFound }))
}

func TestAFailedLoginKeepsTheOldOne(t *testing.T) {
	store := newTestStore(t)
	must(t, store.SaveToFile("host", wantToken))
	keyring.MockInitWithError(errLocked)
	if err := store.SaveToKeyring("host", "mob_new"); !errors.Is(err, errLocked) {
		t.Fatalf("err = %v", err)
	}
	expectSource(t, store, SourceFile)
}

func TestTheLoginServerCannotRedirectALogin(t *testing.T) {
	paths := []string{}
	flow := newFlow(t, func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		http.Redirect(w, r, "/elsewhere", http.StatusTemporaryRedirect)
	})
	if _, err := flow.Device(t.Context()); !errors.Is(err, ErrLoginFailed) {
		t.Fatalf("err = %v", err)
	}
	if strings.Join(paths, " ") != deviceCodePath {
		t.Fatalf("requested %v", paths)
	}
}

func TestHasBrowser(t *testing.T) {
	for _, tt := range []struct {
		goos, variable string
		want           bool
	}{
		{"darwin", "", true},
		{"darwin", "SSH_TTY", false},
		{"darwin", "CI", false},
		{"linux", "", false},
		{"linux", "DISPLAY", true},
	} {
		getenv := func(name string) string {
			if name == tt.variable {
				return "1"
			}
			return ""
		}
		if got := HasBrowser(tt.goos, getenv); got != tt.want {
			t.Errorf("HasBrowser(%s, %s) = %v", tt.goos, tt.variable, got)
		}
	}
}

func TestATokenTheKeyringDroppedIsNotALogin(t *testing.T) {
	for name, read := range map[string]func() (string, error){
		"missing": func() (string, error) { return "", keyring.ErrNotFound },
		"stale":   func() (string, error) { return "mob_previous", nil },
	} {
		if err := verifyStored(wantToken, read); !errors.Is(err, errNotStored) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	if err := verifyStored(wantToken, func() (string, error) { return wantToken, nil }); err != nil {
		t.Error(err)
	}
}

func TestTokensFindsTheOneAnOlderLoginLeftInTheKeyring(t *testing.T) {
	store := newTestStore(t)
	must(t, store.SaveToFile("host", wantToken))
	must(t, keyring.Set(keyringService, "host", "mob_older"))
	if got := strings.Join(store.Tokens("host"), " "); got != wantToken+" mob_older" {
		t.Fatalf("tokens = %q", got)
	}

	must(t, keyring.Set(keyringService, "host", wantToken))
	if got := store.Tokens("host"); len(got) != 1 {
		t.Fatalf("the same token is listed twice: %d", len(got))
	}
	if got := store.Tokens("other"); len(got) != 0 {
		t.Fatalf("another host has %d tokens", len(got))
	}
}
