package api

import (
	"context"
	"encoding/json"
	"net/url"
	"time"
)

// Session groups the devices, sandboxes and chats of one piece of work.
type Session struct {
	ID        string           `json:"id"`
	Object    string           `json:"object"`
	Title     *string          `json:"title"`
	User      string           `json:"user"`
	UserName  *string          `json:"userName,omitempty"`
	UserEmail string           `json:"userEmail,omitempty"`
	Devices   []SessionDevice  `json:"devices"`
	Sandboxes []SessionSandbox `json:"sandboxes,omitempty"`
	Chats     []ChatRef        `json:"chats,omitempty"`
	CreatedAt time.Time        `json:"createdAt"`
}

// SessionDevice is one device allocation.
type SessionDevice struct {
	// ID is the allocation id, not the device's own id: see DeviceInfo.Serial.
	ID         string     `json:"id"`
	Object     string     `json:"object"`
	Status     string     `json:"status"`
	Info       DeviceInfo `json:"info"`
	CreatedAt  time.Time  `json:"createdAt"`
	ReleasedAt *time.Time `json:"releasedAt"`
}

// DeviceInfo describes a device.
type DeviceInfo struct {
	Platform  string `json:"platform"`
	Type      string `json:"type,omitempty"`
	Name      string `json:"name"`
	OSVersion string `json:"osVersion"`
	// Serial is absent while the device is provisioning.
	Serial string `json:"serial,omitempty"`
}

// UnmarshalJSON also takes the sandboxes from "instances", their name in older servers, when
// "sandboxes" is absent. That can go one release after every server sends "sandboxes".
func (s *Session) UnmarshalJSON(data []byte) error {
	type plain Session
	decoded := struct {
		*plain

		Instances []SessionSandbox `json:"instances"`
	}{plain: (*plain)(s)}
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err //nolint:wrapcheck // As json.Unmarshal would return it.
	}
	if s.Sandboxes == nil {
		s.Sandboxes = decoded.Instances
	}
	return nil
}

// SessionSandbox is a build machine allocated to a session.
type SessionSandbox struct {
	ID         string     `json:"id"`
	Object     string     `json:"object"`
	Status     string     `json:"status"`
	OS         string     `json:"os"`
	Image      string     `json:"image"`
	Machine    Machine    `json:"machine"`
	CreatedAt  time.Time  `json:"createdAt"`
	ReadyAt    *time.Time `json:"readyAt"`
	ReleasedAt *time.Time `json:"releasedAt"`
}

// Machine is the compute behind a sandbox.
type Machine struct {
	Arch     string `json:"arch"`
	CPUCores int    `json:"cpuCores"`
	MemoryMB int    `json:"memoryMb"`
	DiskMB   int    `json:"diskMb"`
}

// ChatRef names a chat of a session.
type ChatRef struct {
	ID string `json:"id"`
}

// SessionFilter narrows a session listing.
type SessionFilter struct {
	Days     int
	Mine     bool
	Active   bool
	Platform string
}

// ListSessions returns a page of the organization's sessions, newest first.
func (c *Client) ListSessions(ctx context.Context, filter SessionFilter, page PageRequest) (*Page[Session], error) {
	query := url.Values{}
	page.apply(query)
	setInt(query, "days", filter.Days)
	setTrue(query, "mine", filter.Mine)
	setTrue(query, "active", filter.Active)
	setString(query, "platform", filter.Platform)
	return getPage[Session](ctx, c, "/api/v1/sessions", query)
}

// GetSession returns one session.
func (c *Client) GetSession(ctx context.Context, id string) (*Session, error) {
	session := &Session{}
	if err := c.get(ctx, sessionPath(id), nil, session); err != nil {
		return nil, err
	}
	return session, nil
}
