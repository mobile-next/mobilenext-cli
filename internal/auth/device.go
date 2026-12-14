package auth

import (
	"context"
	"fmt"
	"time"
)

const (
	// deviceClientID is public, not a secret (RFC 8628). The server accepts only this one.
	deviceClientID  = "ed38b523-56e8-4719-837b-7074fac152b5"
	deviceGrantType = "urn:ietf:params:oauth:grant-type:device_code"

	deviceCodePath  = "/login/device/code"
	deviceTokenPath = "/login/device/token"

	// slowDown is what RFC 8628 adds to the interval when the server asks for less.
	slowDown = 5 * time.Second
)

//nolint:tagliatelle // OAuth wire format.
type deviceCodeRequest struct {
	ClientID string `json:"client_id"`
}

//nolint:tagliatelle // OAuth wire format.
type deviceCodeResponse struct {
	DeviceCode      string `json:"device_code"`
	UserCode        string `json:"user_code"`
	VerificationURI string `json:"verification_uri"`
	ExpiresIn       int    `json:"expires_in"`
	Interval        int    `json:"interval"`
}

//nolint:tagliatelle // OAuth wire format.
type deviceTokenRequest struct {
	ClientID   string `json:"client_id"`
	DeviceCode string `json:"device_code"`
	GrantType  string `json:"grant_type"`
}

// Device runs the device code flow (RFC 8628): the person types a short code in a browser
// on any machine. The server binds the token to the person's first organization.
func (f *Flow) Device(ctx context.Context) (string, error) {
	resp, err := f.postJSON(ctx, deviceCodePath, deviceCodeRequest{ClientID: deviceClientID})
	if err != nil {
		return "", err
	}
	code := deviceCodeResponse{}
	if err := resp.decode("the device code endpoint", &code); err != nil {
		return "", err
	}
	if code.DeviceCode == "" || code.Interval <= 0 || code.ExpiresIn <= 0 {
		return "", fmt.Errorf("%w: the device code endpoint sent an incomplete answer", ErrLoginFailed)
	}

	f.Notify(fmt.Sprintf("Open this URL in any browser:\n\n  %s\n\nand enter the code: %s\n", code.VerificationURI, code.UserCode))
	return f.pollForToken(ctx, code)
}

func (f *Flow) pollForToken(ctx context.Context, code deviceCodeResponse) (string, error) {
	interval := time.Duration(code.Interval) * time.Second
	deadline := time.Now().Add(time.Duration(code.ExpiresIn) * time.Second)
	request := deviceTokenRequest{ClientID: deviceClientID, DeviceCode: code.DeviceCode, GrantType: deviceGrantType}

	for time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return "", fmt.Errorf("wait for approval: %w", ctx.Err())
		case <-time.After(interval):
		}

		resp, err := f.postJSON(ctx, deviceTokenPath, request)
		// A dropped connection or a busy server does not end the login: the code is still
		// valid, and the person may be typing it.
		if err != nil || resp.isBusy() {
			interval += slowDown
			continue
		}

		token := tokenResponse{}
		if err := resp.decode("the token endpoint", &token); err != nil {
			return "", err
		}
		switch {
		case token.AccessToken != "":
			return token.AccessToken, nil
		case token.Error == "authorization_pending":
		case token.Error == "slow_down":
			interval += slowDown
		case token.Error == "expired_token":
			return "", errCodeExpired()
		default:
			return "", fmt.Errorf("%w: %s", ErrLoginFailed, token.Error)
		}
	}
	return "", errCodeExpired()
}

func errCodeExpired() error {
	return fmt.Errorf("%w: the code expired before it was approved", ErrLoginFailed)
}
