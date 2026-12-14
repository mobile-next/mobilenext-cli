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
	"path/filepath"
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

func newTestStore(t *testing.T, env map[string]string) (*Store, string) {
	t.Helper()
	keyring.MockInit()
	dir := t.TempDir()
	store, err := NewStore(func(name string) string {
		if name == "XDG_CONFIG_HOME" {
			return dir
		}
		return env[name]
	})
	if err != nil {
		t.Fatal(err)
	}
	return store, filepath.Join(dir, "mobilenext", "credentials.json")
}

func TestATokenIsOnlyForItsOwnHost(t *testing.T) {
	store, _ := newTestStore(t, nil)
	for _, save := range []func(string, string) error{store.SaveToFile, store.SaveToKeyring} {
		if err := save("app.mobilenext.ai", wantToken); err != nil {
			t.Fatal(err)
		}
		if _, err := store.Load("localhost:8080"); !errors.Is(err, ErrNotLoggedIn) {
			t.Fatalf("err = %v", err)
		}
	}
}

func TestTheCredentialsFileIsPrivate(t *testing.T) {
	store, path := newTestStore(t, nil)
	if err := store.SaveToFile("host", wantToken); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %v, err = %v", info.Mode(), err)
	}

	// Moving to the keyring leaves no plaintext copy behind.
	if err := store.SaveToKeyring("host", wantToken); err != nil {
		t.Fatal(err)
	}
	credential, err := store.Load("host")
	if err != nil || credential.Source != SourceKeyring {
		t.Fatalf("credential = %+v, err = %v", credential, err)
	}
}

func TestTheEnvironmentWins(t *testing.T) {
	store, _ := newTestStore(t, map[string]string{TokenEnv: "mob_env"})
	if err := store.SaveToFile("host", wantToken); err != nil {
		t.Fatal(err)
	}
	credential, err := store.Load("host")
	if err != nil || credential.Token != "mob_env" || credential.Source != SourceEnv {
		t.Fatalf("credential = %+v, err = %v", credential, err)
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
