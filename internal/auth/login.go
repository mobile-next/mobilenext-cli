package auth

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"
)

const (
	httpTimeout      = 30 * time.Second
	maxResponseBytes = 1 << 20
)

// ErrLoginFailed is the reason a login did not produce a token.
var ErrLoginFailed = errors.New("login failed")

// Flow logs a person in through their browser.
type Flow struct {
	// Base is the API origin.
	Base      *url.URL
	UserAgent string
	// Notify shows progress to the person logging in.
	Notify func(message string)
	// OpenBrowser opens a URL on this machine.
	OpenBrowser func(ctx context.Context, target string) error
}

type response struct {
	status int
	body   []byte
}

func (f *Flow) postJSON(ctx context.Context, path string, in any) (*response, error) {
	encoded, err := json.Marshal(in)
	if err != nil {
		return nil, fmt.Errorf("encode login request: %w", err)
	}
	return f.post(ctx, path, "application/json", bytes.NewReader(encoded))
}

func (f *Flow) post(ctx context.Context, path, contentType string, body io.Reader) (*response, error) {
	ctx, cancel := context.WithTimeout(ctx, httpTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, f.Base.JoinPath(path).String(), body) //nolint:gosec // path is a constant.
	if err != nil {
		return nil, fmt.Errorf("build login request: %w", err)
	}
	req.Header.Set("Content-Type", contentType)
	req.Header.Set("User-Agent", f.UserAgent)

	resp, err := (&http.Client{CheckRedirect: refuseRedirect}).Do(req)
	if err != nil {
		return nil, fmt.Errorf("reach the login server: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return nil, fmt.Errorf("read login response: %w", err)
	}
	return &response{status: resp.StatusCode, body: data}, nil
}

// refuseRedirect hands a redirect back as the answer. Following one could take a login code
// to another server, or off https.
func refuseRedirect(*http.Request, []*http.Request) error {
	return http.ErrUseLastResponse
}

func (r *response) isBusy() bool {
	return r.status == http.StatusTooManyRequests || r.status >= http.StatusInternalServerError
}

// decode reads a 200 body into out. The body of any other status is not shown: the status
// and the endpoint's purpose say enough.
func (r *response) decode(step string, out any) error {
	if r.status != http.StatusOK {
		return fmt.Errorf("%w: %s answered HTTP %d", ErrLoginFailed, step, r.status)
	}
	if err := json.Unmarshal(r.body, out); err != nil {
		return fmt.Errorf("%w: %s sent an unreadable answer: %w", ErrLoginFailed, step, err)
	}
	return nil
}
