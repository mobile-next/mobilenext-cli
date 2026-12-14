package api

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"time"
)

// Artifact is a file kept from a session.
type Artifact struct {
	ID      string `json:"id"`
	Object  string `json:"object"`
	Session string `json:"session"`
	// Device is nil for an artifact about the whole session.
	Device      *ArtifactDevice `json:"device"`
	Kind        string          `json:"kind"`
	Name        string          `json:"name"`
	ContentType string          `json:"contentType"`
	Size        int64           `json:"size"`
	CreatedAt   time.Time       `json:"createdAt"`
	ExpiresAt   time.Time       `json:"expiresAt"`
}

// ArtifactDevice names the allocation an artifact came from, not the device's serial.
type ArtifactDevice struct {
	ID string `json:"id"`
}

// ArtifactFilter narrows an artifact listing.
type ArtifactFilter struct {
	Kind string
	// Allocation is an allocation id.
	Allocation string
}

func artifactPath(sessionID, id string) string {
	return sessionPath(sessionID) + "/artifacts/" + url.PathEscape(id)
}

// ListArtifacts returns a page of a session's unexpired artifacts, newest first.
func (c *Client) ListArtifacts(
	ctx context.Context, sessionID string, filter ArtifactFilter, page PageRequest,
) (*Page[Artifact], error) {
	query := url.Values{}
	page.apply(query)
	setString(query, "kind", filter.Kind)
	setString(query, "device", filter.Allocation)
	return getPage[Artifact](ctx, c, sessionPath(sessionID)+"/artifacts", query)
}

// GetArtifact returns one artifact's metadata.
func (c *Client) GetArtifact(ctx context.Context, sessionID, id string) (*Artifact, error) {
	artifact := &Artifact{}
	if err := c.get(ctx, artifactPath(sessionID, id), nil, artifact); err != nil {
		return nil, err
	}
	return artifact, nil
}

// DeleteArtifact deletes an artifact immediately.
func (c *Client) DeleteArtifact(ctx context.Context, sessionID, id string) error {
	return c.do(ctx, http.MethodDelete, artifactPath(sessionID, id), nil, nil, nil)
}

// DownloadArtifact writes an artifact's bytes to w.
func (c *Client) DownloadArtifact(ctx context.Context, sessionID, id string, w io.Writer) error {
	return c.download(ctx, artifactPath(sessionID, id)+"/download", w)
}
