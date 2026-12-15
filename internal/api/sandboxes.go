package api

import (
	"context"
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

// Sandbox is a Mac allocated in the organization.
type Sandbox struct {
	ID     string `json:"id"`
	Status string `json:"status"`
	OS     string `json:"os"`
	Image  string `json:"image"`
	// SessionID is empty for a sandbox that a chat allocated outside a session.
	SessionID string `json:"sessionId"`
	// AllocatedBy is an email. Only a listing has it.
	AllocatedBy string    `json:"allocatedBy,omitempty"`
	AllocatedAt time.Time `json:"allocatedAt"`
}

// SandboxAllocation is the answer to a request for a sandbox: the sandbox, or a place in line.
type SandboxAllocation struct {
	Sandbox *Sandbox
	Queued  *QueuePosition
}

type sandboxResponse struct {
	Object    string    `json:"object"`
	ID        string    `json:"id"`
	Status    string    `json:"status"`
	Position  int       `json:"position"`
	OS        string    `json:"os"`
	Image     string    `json:"image"`
	CreatedAt time.Time `json:"createdAt"`
}

func (r *sandboxResponse) sandbox(sessionID string) *Sandbox {
	return &Sandbox{ID: r.ID, Status: r.Status, OS: r.OS, Image: r.Image, SessionID: sessionID, AllocatedAt: r.CreatedAt}
}

func sandboxPath(sessionID, id string) string {
	return sessionPath(sessionID) + "/sandboxes/" + url.PathEscape(id)
}

// ListSandboxes returns the organization's running and starting sandboxes, or only the
// caller's.
func (c *Client) ListSandboxes(ctx context.Context, mine bool) ([]Sandbox, error) {
	// One sandbox is the default, so all of them have to be seen.
	all, err := FetchAll(ctx, PageRequest{}, func(ctx context.Context, request PageRequest) (*Page[Sandbox], error) {
		query := url.Values{}
		request.apply(query)
		setTrue(query, "mine", mine)
		page := &Page[Sandbox]{}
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
	return all.Data, nil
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
	return &SandboxAllocation{Sandbox: response.sandbox(sessionID)}, nil
}

// GetSandbox returns a sandbox of a session, in any status.
func (c *Client) GetSandbox(ctx context.Context, sessionID, id string) (*Sandbox, error) {
	response := &sandboxResponse{}
	if err := c.get(ctx, sandboxPath(sessionID, id), nil, response); err != nil {
		return nil, err
	}
	return response.sandbox(sessionID), nil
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
