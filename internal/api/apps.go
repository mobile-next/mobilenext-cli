package api

import (
	"context"
	"net/url"
	"time"
)

// App groups the stored files of one platform and bundle id.
type App struct {
	ID         string      `json:"id"`
	Object     string      `json:"object"`
	Platform   string      `json:"platform"`
	BundleID   string      `json:"bundleId"`
	Name       *string     `json:"name"`
	IconURL    *string     `json:"iconUrl"`
	FileCount  int         `json:"fileCount"`
	LatestFile *LatestFile `json:"latestFile"`
	CreatedAt  time.Time   `json:"createdAt"`
	UpdatedAt  time.Time   `json:"updatedAt"`
}

// LatestFile is an app's newest ready file.
type LatestFile struct {
	ID          string    `json:"id"`
	Object      string    `json:"object"`
	Name        string    `json:"name"`
	Version     *string   `json:"version"`
	BuildNumber *string   `json:"buildNumber"`
	CreatedAt   time.Time `json:"createdAt"`
	ExpiresAt   time.Time `json:"expiresAt"`
}

// AppFilter narrows an app listing.
type AppFilter struct {
	Platform string
	Search   string
}

// ListApps returns a page of apps that have at least one ready file.
func (c *Client) ListApps(ctx context.Context, filter AppFilter, page PageRequest) (*Page[App], error) {
	query := url.Values{}
	page.apply(query)
	setString(query, "platform", filter.Platform)
	setString(query, "q", filter.Search)
	return getPage[App](ctx, c, "/api/v1/apps", query)
}

// GetApp returns one app.
func (c *Client) GetApp(ctx context.Context, id string) (*App, error) {
	app := &App{}
	if err := c.get(ctx, "/api/v1/apps/"+url.PathEscape(id), nil, app); err != nil {
		return nil, err
	}
	return app, nil
}
