package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os/exec"
	"runtime"
	"strings"
	"time"
)

const (
	// oauthClientID is the only native client the server knows today, so the consent page
	// names mobilecli. Change it once the server has a client for this CLI.
	oauthClientID = "mobilecli"

	authorizePath = "/login/oauth/authorize"
	tokenPath     = "/login/oauth/token" //nolint:gosec // A URL path, not a credential.
	callbackPath  = "/callback"

	// browserTimeout outlasts the server's 10-minute consent page.
	browserTimeout    = 15 * time.Minute
	readHeaderTimeout = 10 * time.Second
	shutdownTimeout   = 2 * time.Second

	// The CLI still has to fetch, check and save the token, so this does not say "logged in".
	successPage = "<h2>Approved</h2><p>Go back to the terminal to finish logging in. You can close this tab.</p>"
	failurePage = "<h2>Login failed</h2><p>You can close this tab and try again in the terminal.</p>"
)

type tokenResponse struct {
	AccessToken string `json:"access_token"` //nolint:tagliatelle // OAuth wire format.
	Error       string `json:"error,omitempty"`
}

type callback struct {
	code string
	err  string
}

// Browser runs the OAuth authorization code flow with PKCE on a loopback redirect
// (RFC 8252). The person picks the organization on the consent page.
func (f *Flow) Browser(ctx context.Context) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, browserTimeout)
	defer cancel()

	listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		return "", fmt.Errorf("listen for the browser: %w", err)
	}
	redirectURI := "http://" + listener.Addr().String() + callbackPath

	// rand.Text is 26 base32 characters; a PKCE verifier needs at least 43.
	verifier, state := rand.Text()+rand.Text(), rand.Text()
	loginURL := f.authorizeURL(redirectURI, verifier, state)

	if err := f.OpenBrowser(ctx, loginURL); err != nil {
		f.Notify("Open this URL in a browser on this machine to log in:\n\n  " + loginURL + "\n")
	} else {
		f.Notify("Opened your browser to log in. If it did not open, visit:\n\n  " + loginURL + "\n")
	}

	result, err := waitForCallback(ctx, listener, state)
	if err != nil {
		return "", err
	}
	if result.err != "" {
		return "", fmt.Errorf("%w: %s", ErrLoginFailed, result.err)
	}
	return f.exchangeCode(ctx, result.code, verifier, redirectURI)
}

func (f *Flow) authorizeURL(redirectURI, verifier, state string) string {
	challenge := sha256.Sum256([]byte(verifier))
	target := f.Base.JoinPath(authorizePath)
	target.RawQuery = url.Values{
		"response_type":         {"code"},
		"client_id":             {oauthClientID},
		"redirect_uri":          {redirectURI},
		"code_challenge":        {base64.RawURLEncoding.EncodeToString(challenge[:])},
		"code_challenge_method": {"S256"},
		"state":                 {state},
	}.Encode()
	return target.String()
}

// waitForCallback serves the loopback redirect until a request carries this login's state.
// Requests without it are refused and do not end the login: any local page can send one.
func waitForCallback(ctx context.Context, listener net.Listener, state string) (callback, error) {
	received := make(chan callback, 1)
	server := &http.Server{
		ReadHeaderTimeout: readHeaderTimeout,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			query := r.URL.Query()
			if r.URL.Path != callbackPath || query.Get("state") != state {
				http.NotFound(w, r)
				return
			}
			result := callback{code: query.Get("code"), err: query.Get("error")}
			page := successPage
			if result.code == "" {
				page = failurePage
				if result.err == "" {
					result.err = "the browser returned no code"
				}
			}
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			// The login is decided by now, so a browser that hung up changes nothing.
			_, _ = io.WriteString(w, page)
			select {
			case received <- result:
			default:
			}
		}),
	}

	served := make(chan error, 1)
	go func() { served <- server.Serve(listener) }()
	// Shutdown lets the page finish loading; Close would cut it off.
	defer func() {
		shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), shutdownTimeout)
		defer cancel()
		_ = server.Shutdown(shutdownCtx)
	}()

	select {
	case result := <-received:
		return result, nil
	case err := <-served:
		return callback{}, fmt.Errorf("listen for the browser: %w", err)
	case <-ctx.Done():
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return callback{}, fmt.Errorf("%w: no answer from the browser within %s", ErrLoginFailed, browserTimeout)
		}
		return callback{}, fmt.Errorf("wait for the browser: %w", ctx.Err())
	}
}

func (f *Flow) exchangeCode(ctx context.Context, code, verifier, redirectURI string) (string, error) {
	form := url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"client_id":     {oauthClientID},
		"code_verifier": {verifier},
		"redirect_uri":  {redirectURI},
	}
	resp, err := f.post(ctx, tokenPath, "application/x-www-form-urlencoded", strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	token := tokenResponse{}
	if err := resp.decode("the token endpoint", &token); err != nil {
		return "", err
	}
	if token.AccessToken == "" {
		return "", fmt.Errorf("%w: the token endpoint sent no token", ErrLoginFailed)
	}
	return token.AccessToken, nil
}

// HasBrowser reports whether a browser opened here would be in front of the person: not
// over SSH, in CI, or on a Unix machine without a display.
func HasBrowser(goos string, getenv func(string) string) bool {
	if getenv("SSH_CONNECTION") != "" || getenv("SSH_TTY") != "" || getenv("CI") != "" {
		return false
	}
	if goos == "darwin" || goos == "windows" {
		return true
	}
	return getenv("DISPLAY") != "" || getenv("WAYLAND_DISPLAY") != ""
}

// OpenBrowser opens target in the default browser.
func OpenBrowser(ctx context.Context, target string) error {
	// The browser outlives the login.
	ctx = context.WithoutCancel(ctx)

	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.CommandContext(ctx, "open", target) //nolint:gosec // target is the login URL built above.
	case "windows":
		cmd = exec.CommandContext(ctx, "rundll32", "url.dll,FileProtocolHandler", target) //nolint:gosec // target is the login URL built above.
	default:
		cmd = exec.CommandContext(ctx, "xdg-open", target) //nolint:gosec // target is the login URL built above.
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("open browser: %w", err)
	}
	// xdg-open can run as long as the browser does, so this only reaps it.
	go func() { _ = cmd.Wait() }()
	return nil
}
