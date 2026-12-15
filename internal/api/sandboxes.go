package api

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"time"
)

// A sandbox is a Mac for building apps.

const (
	// SandboxStatusProvisioning marks a sandbox that is still starting.
	SandboxStatusProvisioning = "provisioning"
	// SandboxStatusReady marks one that takes commands.
	SandboxStatusReady = "ready"
)

// OptionalID is an id that can be missing: empty here, and null in JSON.
type OptionalID string

// MarshalJSON writes null for a missing id. Reading null already leaves it empty.
func (id OptionalID) MarshalJSON() ([]byte, error) {
	if id == "" {
		return []byte("null"), nil
	}
	return json.Marshal(string(id)) //nolint:wrapcheck // As json.Marshal would return it.
}

// Sandbox is a Mac allocated in the organization.
type Sandbox struct {
	ID     string `json:"id"`
	Status string `json:"status"`
	OS     string `json:"os"`
	Image  string `json:"image"`
	// Session is empty for a sandbox that a chat allocated outside a session.
	Session OptionalID `json:"session"`
	// User is who allocated it. Servers that send AllocatedBy do not say.
	User OptionalID `json:"user"`
	// UserName and UserEmail are only in a listing.
	UserName  string    `json:"userName,omitempty"`
	UserEmail string    `json:"userEmail,omitempty"`
	CreatedAt time.Time `json:"createdAt"`
}

// SandboxAllocation is the answer to a request for a sandbox: the sandbox, or a place in line.
type SandboxAllocation struct {
	Sandbox *Sandbox
	Queued  *QueuePosition
}

// sandboxResponse is a sandbox as the server sends it, or a place in line for one.
type sandboxResponse struct {
	Sandbox

	Object   string `json:"object"`
	Position int    `json:"position"`

	// The names of older servers.
	SessionID   OptionalID `json:"sessionId"`
	AllocatedBy string     `json:"allocatedBy"`
	AllocatedAt time.Time  `json:"allocatedAt"`
}

// sandbox returns the sandbox under the current names. The fallbacks to the older ones can go
// once the backend that sends "session", "userEmail" and "createdAt" is deployed.
func (r *sandboxResponse) sandbox() *Sandbox {
	sandbox := r.Sandbox
	sandbox.Session = cmp.Or(sandbox.Session, r.SessionID)
	sandbox.UserEmail = cmp.Or(sandbox.UserEmail, r.AllocatedBy)
	sandbox.CreatedAt = cmp.Or(sandbox.CreatedAt, r.AllocatedAt)
	return &sandbox
}

// sandboxIn is sandbox for a route under a session, whose answer may leave the session out.
func (r *sandboxResponse) sandboxIn(sessionID string) *Sandbox {
	sandbox := r.sandbox()
	sandbox.Session = cmp.Or(sandbox.Session, OptionalID(sessionID))
	return sandbox
}

func sandboxPath(sessionID, id string) string {
	return sessionPath(sessionID) + "/sandboxes/" + url.PathEscape(id)
}

// ListSandboxes returns the organization's running and starting sandboxes, or only the
// caller's.
func (c *Client) ListSandboxes(ctx context.Context, mine bool) ([]Sandbox, error) {
	// One sandbox is the default, so all of them have to be seen.
	all, err := FetchAll(ctx, PageRequest{}, func(ctx context.Context, request PageRequest) (*Page[sandboxResponse], error) {
		query := url.Values{}
		request.apply(query)
		setTrue(query, "mine", mine)
		page := &Page[sandboxResponse]{}
		if err := c.get(ctx, "/api/v1/sandboxes", query, page); err != nil {
			return nil, err
		}
		// The server sends [] for none. A page without a list leaves the others unknown.
		if page.Data == nil {
			return nil, fmt.Errorf("%w: a page without a list of sandboxes", errBadAnswer)
		}
		return page, nil
	})
	if err != nil {
		return nil, err
	}
	sandboxes := make([]Sandbox, len(all.Data))
	for i := range all.Data {
		sandboxes[i] = *all.Data[i].sandbox()
	}
	return sandboxes, nil
}

// AllocateSandbox asks for a sandbox in a session. A queued request is repeated with its id
// every few seconds to keep the place in line.
func (c *Client) AllocateSandbox(ctx context.Context, sessionID string, queue *QueueRequest) (*SandboxAllocation, error) {
	request := struct {
		OS    string        `json:"os"`
		Queue *QueueRequest `json:"queue,omitempty"`
	}{OS: "macos", Queue: queue}
	response := &sandboxResponse{}
	if err := c.do(ctx, http.MethodPost, sessionPath(sessionID)+"/sandboxes", nil, request, response); err != nil {
		return nil, err
	}
	if response.ID == "" {
		return nil, fmt.Errorf("%w: an allocation without an id", errBadAnswer)
	}
	if response.Object == "queued_allocation" {
		return &SandboxAllocation{Queued: &QueuePosition{ID: response.ID, Position: response.Position}}, nil
	}
	return &SandboxAllocation{Sandbox: response.sandboxIn(sessionID)}, nil
}

// GetSandbox returns a sandbox of a session, in any status.
func (c *Client) GetSandbox(ctx context.Context, sessionID, id string) (*Sandbox, error) {
	response := &sandboxResponse{}
	if err := c.get(ctx, sandboxPath(sessionID, id), nil, response); err != nil {
		return nil, err
	}
	return response.sandboxIn(sessionID), nil
}

// ReleaseSandbox deletes a sandbox, also one that is still starting.
func (c *Client) ReleaseSandbox(ctx context.Context, sessionID, id string) error {
	return c.do(ctx, http.MethodPost, sandboxPath(sessionID, id)+"/release", nil, nil, nil)
}

// Shell runs commands in one sandbox. Like device control, it goes through /rpc.
type Shell struct {
	client    *Client
	sandboxID string
}

// Shell returns the shell of a sandbox the caller allocated.
func (c *Client) Shell(sandboxID string) *Shell {
	return &Shell{client: c, sandboxID: sandboxID}
}

// ShellResult is how a command ended.
type ShellResult struct {
	Stdout   string `json:"stdout"`
	Stderr   string `json:"stderr"`
	ExitCode int    `json:"exitCode"`
}

// Run runs a short bash command. The server stops waiting after 30 seconds, while the command
// runs on, and cuts output that is longer than about half a megabyte.
func (s *Shell) Run(ctx context.Context, command string) (*ShellResult, error) {
	result := &ShellResult{}
	params := map[string]string{"sandboxId": s.sandboxID, "command": command}
	if err := s.client.call(ctx, "sandbox.tools.bash", params, result); err != nil {
		return nil, err
	}
	return result, nil
}

// WriteFile writes a small text file.
func (s *Shell) WriteFile(ctx context.Context, path, content string) error {
	params := map[string]string{"sandboxId": s.sandboxID, "path": path, "content": content}
	return s.client.call(ctx, "sandbox.tools.write", params, nil)
}
