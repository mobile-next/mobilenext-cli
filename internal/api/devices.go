package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"time"
)

const (
	// installTimeout covers the server copying a large app to a device.
	installTimeout = 10 * time.Minute

	// DeviceStateAllocating marks a device that is still starting.
	DeviceStateAllocating = "allocating"
	// DeviceStateError marks a device that failed to start.
	DeviceStateError = "error"
)

// Device is a device allocated to the caller.
type Device struct {
	// ID is what every device command takes: the serial, or the allocation id while the
	// device is still starting and has no serial.
	ID           string `json:"id"`
	Name         string `json:"name"`
	Model        string `json:"model"`
	Platform     string `json:"platform"`
	Type         string `json:"type"`
	Version      string `json:"version"`
	State        string `json:"state"`
	AllocationID string `json:"allocationId"`
	SessionID    string `json:"sessionId"`
}

// UnmarshalJSON lifts the ids out of the nested "provider" object the server sends.
func (d *Device) UnmarshalJSON(data []byte) error {
	type plain Device
	wire := struct {
		*plain

		Provider struct {
			AllocationID string `json:"allocationId"`
			SessionID    string `json:"sessionId"`
		} `json:"provider"`
	}{plain: (*plain)(d)}
	if err := json.Unmarshal(data, &wire); err != nil {
		return err //nolint:wrapcheck // The caller names the request.
	}
	if wire.Provider.AllocationID != "" {
		d.AllocationID, d.SessionID = wire.Provider.AllocationID, wire.Provider.SessionID
	}
	return nil
}

// DeviceModel is a device the fleet offers.
type DeviceModel struct {
	Platform     string      `json:"platform"`
	Type         string      `json:"type"`
	Name         string      `json:"name"`
	Version      string      `json:"version"`
	FormFactor   string      `json:"formFactor"`
	ScreenSize   *ScreenSize `json:"screenSize,omitempty"`
	Availability string      `json:"availability"`
}

// ScreenSize is in points (iOS) or dp (Android). Scale converts it to pixels.
type ScreenSize struct {
	Width  int `json:"width"`
	Height int `json:"height"`
	Scale  int `json:"scale"`
}

// DeviceFilter is one criterion a device must meet.
type DeviceFilter struct {
	Attribute string `json:"attribute"`
	Operator  string `json:"operator"`
	Value     string `json:"value"`
}

// AllocateRequest asks for a device.
type AllocateRequest struct {
	Filters            []DeviceFilter `json:"filters"`
	InstallApps        []string       `json:"installApps,omitempty"`
	LaunchAfterInstall bool           `json:"launchAfterInstall,omitempty"`
	// Queue, when set, waits for a free slot instead of being refused.
	Queue *QueueRequest `json:"queue,omitempty"`
}

// QueueRequest is a place in line.
type QueueRequest struct {
	// ID is empty on the first request and repeated on every later one.
	ID string `json:"id,omitempty"`
	// ExpiresIn is in seconds.
	ExpiresIn int `json:"expiresIn,omitempty"`
}

// Allocation is the answer to an AllocateRequest: a place in line, or an allocation that is
// starting or already has its device.
type Allocation struct {
	ID string
	// Device is nil while the device is starting.
	Device *Device
	// Queued is nil once the request has left the line.
	Queued *QueuePosition
}

// QueuePosition is a place in line.
type QueuePosition struct {
	ID       string
	Position int
}

// allocationResponse is the union of what the route answers. public-api.json promises a
// SessionDevice for 201, but the server sends {allocationId, device}; both are read.
type allocationResponse struct {
	Object       string  `json:"object"`
	ID           string  `json:"id"`
	Position     int     `json:"position"`
	AllocationID string  `json:"allocationId"`
	Device       *Device `json:"device"`
}

// InstalledFile is the result of installing a stored file.
type InstalledFile struct {
	File     string `json:"file"`
	Status   string `json:"status"`
	BundleID string `json:"bundleId"`
	Launched bool   `json:"launched"`
}

// ReleasedDevice is the result of a release.
type ReleasedDevice struct {
	Status string `json:"status"`
	// DurationSeconds is how long the device was held, when the server knows.
	DurationSeconds int64 `json:"durationSeconds"`
}

func sessionPath(sessionID string) string {
	return "/api/v1/sessions/" + url.PathEscape(sessionID)
}

// CreateSession creates an empty session.
func (c *Client) CreateSession(ctx context.Context) (*Session, error) {
	session := &Session{}
	if err := c.do(ctx, http.MethodPost, "/api/v1/sessions", nil, nil, session); err != nil {
		return nil, err
	}
	if session.ID == "" {
		return nil, fmt.Errorf("%w: a session without an id", errBadAnswer)
	}
	return session, nil
}

// AllocateDevice asks for a device in a session. Repeat a queued request every few seconds
// with its queue id to keep the place in line.
func (c *Client) AllocateDevice(ctx context.Context, sessionID string, request AllocateRequest) (*Allocation, error) {
	ctx, cancel := context.WithTimeout(ctx, installTimeout)
	defer cancel()

	response := allocationResponse{}
	if err := c.send(ctx, http.MethodPost, sessionPath(sessionID)+"/devices", nil, request, &response); err != nil {
		return nil, err
	}
	if response.Object == "queued_allocation" {
		// Repeating the request without the id would join the line again, at the back.
		if response.ID == "" {
			return nil, fmt.Errorf("%w: a place in line without an id", errBadAnswer)
		}
		return &Allocation{Queued: &QueuePosition{ID: response.ID, Position: response.Position}}, nil
	}
	allocation := &Allocation{ID: response.AllocationID, Device: response.Device}
	if allocation.ID == "" {
		allocation.ID = response.ID
	}
	if allocation.ID == "" || (allocation.Device != nil && allocation.Device.ID == "") {
		return nil, fmt.Errorf("%w: an allocation without an id", errBadAnswer)
	}
	return allocation, nil
}

// CancelQueuedAllocation leaves the line. It succeeds when the place is already gone.
func (c *Client) CancelQueuedAllocation(ctx context.Context, id string) error {
	return c.do(ctx, http.MethodDelete, "/api/v1/queued-allocations/"+url.PathEscape(id), nil, nil, nil)
}

// ListDevices returns the caller's devices, including those still starting.
func (c *Client) ListDevices(ctx context.Context) ([]Device, error) {
	result := struct {
		Devices []Device `json:"devices"`
	}{}
	if err := c.call(ctx, "devices.list", struct{}{}, &result); err != nil {
		return nil, err
	}
	// The server sends [] for none. Without a list it is not known whether a device is running.
	if result.Devices == nil {
		return nil, fmt.Errorf("%w: no list of devices", errBadAnswer)
	}
	return result.Devices, nil
}

// ListDeviceModels returns what the fleet offers.
func (c *Client) ListDeviceModels(ctx context.Context) ([]DeviceModel, error) {
	result := struct {
		Devices []DeviceModel `json:"devices"`
	}{}
	if err := c.call(ctx, "fleet.listDevices", struct{}{}, &result); err != nil {
		return nil, err
	}
	return result.Devices, nil
}

// ReleaseDevice returns a device, or cancels one that is still starting. The REST route only
// does the former.
func (c *Client) ReleaseDevice(ctx context.Context, id string) (*ReleasedDevice, error) {
	released := &ReleasedDevice{}
	if err := c.call(ctx, "fleet.release", deviceParams{"deviceId": id}, released); err != nil {
		return nil, err
	}
	return released, nil
}

// InstallFile installs a stored file on a running device.
func (c *Client) InstallFile(ctx context.Context, device *Device, fileID string, launch bool) (*InstalledFile, error) {
	ctx, cancel := context.WithTimeout(ctx, installTimeout)
	defer cancel()

	request := struct {
		File               string `json:"file"`
		LaunchAfterInstall bool   `json:"launchAfterInstall"`
	}{File: fileID, LaunchAfterInstall: launch}
	installed := &InstalledFile{}
	path := sessionPath(device.SessionID) + "/devices/" + url.PathEscape(device.ID) + "/install"
	if err := c.send(ctx, http.MethodPost, path, nil, request, installed); err != nil {
		return nil, err
	}
	return installed, nil
}
