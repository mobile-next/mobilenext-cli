// Package api is a client for the Mobile Next REST API (public-api.json).
package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	// DefaultBaseURL is the production API.
	DefaultBaseURL = "https://app.mobilenext.ai"

	schemeHTTPS = "https"

	requestTimeout = 60 * time.Second
	// completeTimeout covers the server reading back and hashing a whole upload.
	completeTimeout = 10 * time.Minute
	// defaultStallTimeout also covers storage taking in an upload before it answers.
	defaultStallTimeout = 2 * time.Minute
	// maxResponseBytes bounds a JSON response held in memory.
	maxResponseBytes = 32 << 20
	// maxErrorMessage bounds how much of a non-JSON error body is shown.
	maxErrorMessage = 200
)

// ErrInvalidBaseURL is returned for a base URL that could expose the token.
var ErrInvalidBaseURL = errors.New("API URL must be https (plain http is allowed for localhost only)")

// Error is a refusal from the API.
type Error struct {
	Status  int
	Code    string
	Message string
}

func (e *Error) Error() string {
	return fmt.Sprintf("%s (%s)", e.Message, e.Code)
}

type errorBody struct {
	Error struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

// Client calls the REST API with one credential.
type Client struct {
	base      *url.URL
	token     string
	userAgent string
	http      *http.Client
	// storage moves file bytes over presigned links, which need no token.
	storage *http.Client
	// stallTimeout is how long a transfer may go without moving a byte.
	stallTimeout time.Duration
}

// NewClient returns a client for base, which ParseBaseURL has validated.
func NewClient(base *url.URL, token, userAgent string) *Client {
	return &Client{
		base: base, token: token, userAgent: userAgent, stallTimeout: defaultStallTimeout,
		// The API does not redirect. Following one could take the token off https.
		http:    &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
		storage: &http.Client{CheckRedirect: checkStorageRedirect},
	}
}

// ParseBaseURL validates the API origin. The token is sent to it, so it must be https,
// or a loopback host for local development.
func ParseBaseURL(raw string) (*url.URL, error) {
	parsed, err := url.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("invalid API URL: %w", err)
	}
	if parsed.Host == "" || !isSafeTransport(parsed) {
		return nil, fmt.Errorf("%w: %q", ErrInvalidBaseURL, raw)
	}
	return parsed, nil
}

func isSafeTransport(u *url.URL) bool {
	if u.Scheme == schemeHTTPS {
		return true
	}
	if u.Scheme != "http" {
		return false
	}
	ip := net.ParseIP(u.Hostname())
	return u.Hostname() == "localhost" || (ip != nil && ip.IsLoopback())
}

func (c *Client) get(ctx context.Context, path string, query url.Values, out any) error {
	return c.do(ctx, http.MethodGet, path, query, nil, out)
}

// do sends one JSON request. in and out may be nil.
func (c *Client) do(ctx context.Context, method, path string, query url.Values, in, out any) error {
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()

	return c.send(ctx, method, path, query, in, out)
}

// send is do without its own deadline.
func (c *Client) send(ctx context.Context, method, path string, query url.Values, in, out any) error {
	var body io.Reader
	if in != nil {
		encoded, err := json.Marshal(in)
		if err != nil {
			return fmt.Errorf("encode request: %w", err)
		}
		body = bytes.NewReader(encoded)
	}

	target := c.base.JoinPath(path) //nolint:gosec // Callers escape the ids in path.
	target.RawQuery = query.Encode()
	req, err := http.NewRequestWithContext(ctx, method, target.String(), body)
	if err != nil {
		return fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", c.userAgent)
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("call the Mobile Next API: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	return decodeResponse(resp, out)
}

func decodeResponse(resp *http.Response, out any) error {
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return fmt.Errorf("read response: %w", err)
	}
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return parseError(resp.StatusCode, body)
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("decode response: %w", err)
	}
	return nil
}

// parseError reads the API's error shape, and falls back to the body for anything a proxy
// in front of the API may have answered.
func parseError(status int, body []byte) *Error {
	var parsed errorBody
	if err := json.Unmarshal(body, &parsed); err == nil && parsed.Error.Code != "" {
		return &Error{Status: status, Code: parsed.Error.Code, Message: parsed.Error.Message}
	}

	message := string(bytes.TrimSpace(body))
	if len(message) > maxErrorMessage {
		message = message[:maxErrorMessage] + "..."
	}
	if message == "" {
		message = http.StatusText(status)
	}
	return &Error{Status: status, Code: statusCodeName(status), Message: message}
}

// statusCodeName is "bad_gateway" for 502, in the style of the API's own codes.
func statusCodeName(status int) string {
	name := strings.ToLower(http.StatusText(status))
	if name == "" {
		return "unexpected_status"
	}
	return strings.NewReplacer(" ", "_", "-", "_", "'", "").Replace(name)
}
