package auth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	revokePath = "/login/oauth/revoke"
	// revokeTimeout keeps a server that does not answer from holding up a logout.
	revokeTimeout = 10 * time.Second

	// unsupportedTokenType is how RFC 7009 says that a token is not one a logout can revoke.
	unsupportedTokenType = "unsupported_token_type"
)

var (
	// ErrAPIKey means the token is an API key, which only the web console deletes.
	ErrAPIKey = errors.New("an API key is not revoked by a logout")

	errNotRevoked = errors.New("the server did not revoke the token")
)

// Revoke ends a login on the server (RFC 7009), so that no copy of its token works any more.
// A token the server does not know counts as revoked.
func (f *Flow) Revoke(ctx context.Context, token string) error {
	ctx, cancel := context.WithTimeout(ctx, revokeTimeout)
	defer cancel()

	form := url.Values{"token": {token}}
	resp, err := f.post(ctx, revokePath, "application/x-www-form-urlencoded", strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	if resp.status == http.StatusOK {
		return nil
	}

	answer := tokenResponse{}
	if json.Unmarshal(resp.body, &answer) == nil && answer.Error == unsupportedTokenType {
		return ErrAPIKey
	}
	return fmt.Errorf("%w: HTTP %d", errNotRevoked, resp.status)
}
