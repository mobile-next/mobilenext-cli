package api

import "context"

// Me is the authenticated user.
type Me struct {
	ID       string          `json:"id"`
	Object   string          `json:"object"`
	Name     string          `json:"name,omitempty"`
	Email    string          `json:"email"`
	Features map[string]bool `json:"features"`
	// Organization is the one every request with this credential acts on.
	Organization string `json:"organization,omitempty"`
	// OrganizationName is left out for the Personal organization, which has none.
	OrganizationName string `json:"organizationName,omitempty"`
}

// GetMe returns the authenticated user.
func (c *Client) GetMe(ctx context.Context) (*Me, error) {
	me := &Me{}
	if err := c.get(ctx, "/api/v1/me", nil, me); err != nil {
		return nil, err
	}
	return me, nil
}
