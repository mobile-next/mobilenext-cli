package api

import (
	"context"
	"net/http"
	"net/url"
	"time"
)

const (
	filesPath = "/api/v1/files"

	// FileStatusReady marks a verified, installable file.
	FileStatusReady = "ready"
)

// File is one stored app binary.
type File struct {
	ID            string     `json:"id"`
	Object        string     `json:"object"`
	Status        string     `json:"status"`
	App           *string    `json:"app"`
	Platform      *string    `json:"platform"`
	Filename      string     `json:"filename"`
	Filesize      int64      `json:"filesize"`
	SHA256        string     `json:"sha256"`
	Name          string     `json:"name"`
	BundleID      *string    `json:"bundleId"`
	Version       *string    `json:"version"`
	BuildNumber   *string    `json:"buildNumber"`
	MinOSVersion  *string    `json:"minOsVersion"`
	IsSimulator   bool       `json:"isSimulator"`
	Build         *FileBuild `json:"build"`
	Source        string     `json:"source"`
	Organization  string     `json:"organization"`
	User          *string    `json:"user"`
	FailureReason *string    `json:"failureReason"`
	CreatedAt     time.Time  `json:"createdAt"`
	LastUsedAt    *time.Time `json:"lastUsedAt"`
	ExpiresAt     time.Time  `json:"expiresAt"`
}

// FileBuild says where a build came from.
type FileBuild struct {
	Branch   string `json:"branch,omitempty"`
	Commit   string `json:"commit,omitempty"`
	CIRunURL string `json:"ciRunUrl,omitempty"`
}

// FileUsage is the organization's stored bytes against its quota.
type FileUsage struct {
	UsedBytes int64 `json:"usedBytes"`
	// QuotaBytes is nil when storage is unlimited.
	QuotaBytes *int64 `json:"quotaBytes"`
}

// FileFilter narrows a file listing.
type FileFilter struct {
	App      string
	Platform string
	BundleID string
	Branch   string
	Commit   string
	Status   string
	SHA256   string
	Search   string
}

// FileUpdate changes a file. Nil fields are left as they are.
type FileUpdate struct {
	Name *string `json:"name,omitempty"`
	// ExpiresIn is in seconds from now.
	ExpiresIn *int64 `json:"expiresIn,omitempty"`
}

type downloadLink struct {
	URL string `json:"url"`
}

func filePath(id string) string {
	return filesPath + "/" + url.PathEscape(id)
}

// ListFiles returns a page of the organization's unexpired files, newest first.
func (c *Client) ListFiles(ctx context.Context, filter FileFilter, page PageRequest) (*Page[File], error) {
	query := url.Values{}
	page.apply(query)
	setString(query, "app", filter.App)
	setString(query, "platform", filter.Platform)
	setString(query, "bundleId", filter.BundleID)
	setString(query, "branch", filter.Branch)
	setString(query, "commit", filter.Commit)
	setString(query, "status", filter.Status)
	setString(query, "sha256", filter.SHA256)
	setString(query, "q", filter.Search)
	return getPage[File](ctx, c, filesPath, query)
}

// GetFile returns a file in any status.
func (c *Client) GetFile(ctx context.Context, id string) (*File, error) {
	file := &File{}
	if err := c.get(ctx, filePath(id), nil, file); err != nil {
		return nil, err
	}
	return file, nil
}

// UpdateFile changes a file's name or expiry.
func (c *Client) UpdateFile(ctx context.Context, id string, update FileUpdate) (*File, error) {
	file := &File{}
	if err := c.do(ctx, http.MethodPatch, filePath(id), nil, update, file); err != nil {
		return nil, err
	}
	return file, nil
}

// DeleteFile deletes a file immediately.
func (c *Client) DeleteFile(ctx context.Context, id string) error {
	return c.do(ctx, http.MethodDelete, filePath(id), nil, nil, nil)
}

// GetFileUsage returns the organization's storage usage.
func (c *Client) GetFileUsage(ctx context.Context) (*FileUsage, error) {
	usage := &FileUsage{}
	if err := c.get(ctx, filesPath+"/usage", nil, usage); err != nil {
		return nil, err
	}
	return usage, nil
}
