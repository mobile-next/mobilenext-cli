package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"maps"
	"strings"
)

// deviceParams are the named parameters of one device method.
type deviceParams map[string]any

// Control drives one device.
type Control struct {
	client   *Client
	deviceID string
}

// Control returns the controls of a device the caller holds.
func (c *Client) Control(deviceID string) *Control {
	return &Control{client: c, deviceID: deviceID}
}

// DeviceID is the device being driven.
func (d *Control) DeviceID() string { return d.deviceID }

// Point is a place on the screen, in the same units as Element.Rect.
type Point struct {
	X int `json:"x"`
	Y int `json:"y"`
}

// Tap taps once.
func (d *Control) Tap(ctx context.Context, at Point) error {
	return d.call(ctx, "device.io.tap", deviceParams{"x": at.X, "y": at.Y}, nil)
}

// DoubleTap taps twice quickly.
func (d *Control) DoubleTap(ctx context.Context, at Point) error {
	return d.call(ctx, "device.io.doubletap", deviceParams{"x": at.X, "y": at.Y}, nil)
}

// LongPress holds a finger down.
func (d *Control) LongPress(ctx context.Context, at Point, milliseconds int64) error {
	return d.call(ctx, "device.io.longpress", deviceParams{"x": at.X, "y": at.Y, "duration": milliseconds}, nil)
}

// Swipe flicks from one point to another. A zero duration uses the platform's default.
func (d *Control) Swipe(ctx context.Context, from, to Point, milliseconds int64) error {
	params := deviceParams{"x1": from.X, "y1": from.Y, "x2": to.X, "y2": to.Y, "duration": milliseconds}
	return d.call(ctx, "device.io.swipe", params, nil)
}

// Drag presses at from, holds, moves to to, and lifts.
func (d *Control) Drag(ctx context.Context, from, to Point, hold, milliseconds int64) error {
	params := deviceParams{"from": from, "to": to, "hold": hold, "duration": milliseconds}
	return d.call(ctx, "device.io.drag", params, nil)
}

// Pinch moves two fingers "in" (zoom out) or "out" (zoom in). A nil center is the middle of
// the screen, and a zero distance is scaled to the screen.
func (d *Control) Pinch(ctx context.Context, center *Point, direction string, distance int, milliseconds int64) error {
	params := deviceParams{"direction": direction, "distance": distance, "duration": milliseconds}
	if center != nil {
		params["x"], params["y"] = center.X, center.Y
	}
	return d.call(ctx, "device.io.pinch", params, nil)
}

// PressButton presses a hardware button.
func (d *Control) PressButton(ctx context.Context, button string) error {
	return d.call(ctx, "device.io.button", deviceParams{"button": button}, nil)
}

// PressKeys presses key combinations in order.
func (d *Control) PressKeys(ctx context.Context, keys []string) error {
	return d.call(ctx, "device.io.keys", deviceParams{"keys": keys}, nil)
}

// TypeText types into the focused field.
func (d *Control) TypeText(ctx context.Context, text string) error {
	return d.call(ctx, "device.io.text", deviceParams{"text": text}, nil)
}

// FillText replaces the focused field's text.
func (d *Control) FillText(ctx context.Context, text string) error {
	return d.call(ctx, "device.io.fill", deviceParams{"text": text}, nil)
}

// KeyboardVisible reports whether the on-screen keyboard is showing.
func (d *Control) KeyboardVisible(ctx context.Context) (bool, error) {
	result := struct {
		Visible bool `json:"visible"`
	}{}
	err := d.call(ctx, "device.io.keyboard.status", nil, &result)
	return result.Visible, err
}

// HideKeyboard reports whether there was a keyboard to dismiss.
func (d *Control) HideKeyboard(ctx context.Context) (bool, error) {
	result := struct {
		Dismissed bool `json:"dismissed"`
	}{}
	err := d.call(ctx, "device.io.keyboard.hide", nil, &result)
	return result.Dismissed, err
}

// Clipboard returns the clipboard's text.
func (d *Control) Clipboard(ctx context.Context) (string, error) {
	result := struct {
		Text string `json:"text"`
	}{}
	err := d.call(ctx, "device.clipboard.get", nil, &result)
	return result.Text, err
}

// SetClipboard replaces the clipboard's text.
func (d *Control) SetClipboard(ctx context.Context, text string) error {
	return d.call(ctx, "device.clipboard.set", deviceParams{"text": text}, nil)
}

// Orientation returns "portrait" or "landscape".
func (d *Control) Orientation(ctx context.Context) (string, error) {
	result := struct {
		Orientation string `json:"orientation"`
	}{}
	err := d.call(ctx, "device.io.orientation.get", nil, &result)
	return result.Orientation, err
}

// SetOrientation rotates the screen.
func (d *Control) SetOrientation(ctx context.Context, orientation string) error {
	return d.call(ctx, "device.io.orientation.set", deviceParams{"orientation": orientation}, nil)
}

// OpenURL opens a link in the app that handles it.
func (d *Control) OpenURL(ctx context.Context, target string) error {
	return d.call(ctx, "device.url", deviceParams{"url": target}, nil)
}

// InstalledApp is an app on a device. Its fields are named as in App and File.
type InstalledApp struct {
	BundleID    string `json:"bundleId"`
	Name        string `json:"name,omitempty"`
	Version     string `json:"version,omitempty"`
	BuildNumber string `json:"buildNumber,omitempty"`
	// Activity is the screen in front, on the foreground app only.
	Activity string `json:"activity,omitempty"`
}

// UnmarshalJSON reads the names that devices use, which are Android's on every platform.
func (a *InstalledApp) UnmarshalJSON(data []byte) error {
	wire := struct {
		PackageName string `json:"packageName"`
		AppName     string `json:"appName"`
		Version     string `json:"version"`
		VersionCode string `json:"versionCode"`
		Activity    string `json:"activity"`
	}{}
	if err := json.Unmarshal(data, &wire); err != nil {
		return err //nolint:wrapcheck // The caller names the request.
	}
	*a = InstalledApp{
		BundleID: wire.PackageName, Name: wire.AppName, Version: wire.Version, BuildNumber: wire.VersionCode, Activity: wire.Activity,
	}
	return nil
}

// LaunchOptions are passed to an app as it starts.
type LaunchOptions struct {
	Locales  []string
	Activity string
	Args     []string
	Env      map[string]string
}

// ListApps returns the installed apps.
func (d *Control) ListApps(ctx context.Context) ([]InstalledApp, error) {
	apps := []InstalledApp{}
	err := d.call(ctx, "device.apps.list", nil, &apps)
	return apps, err
}

// ForegroundApp returns the app in front.
func (d *Control) ForegroundApp(ctx context.Context) (*InstalledApp, error) {
	app := &InstalledApp{}
	if err := d.call(ctx, "device.apps.foreground", nil, app); err != nil {
		return nil, err
	}
	return app, nil
}

// LaunchApp starts an app.
func (d *Control) LaunchApp(ctx context.Context, bundleID string, opts LaunchOptions) error {
	params := deviceParams{"bundleId": bundleID}
	if len(opts.Locales) > 0 {
		params["locales"] = opts.Locales
	}
	if opts.Activity != "" {
		params["activity"] = opts.Activity
	}
	if len(opts.Args) > 0 {
		params["args"] = opts.Args
	}
	if len(opts.Env) > 0 {
		params["env"] = opts.Env
	}
	return d.call(ctx, "device.apps.launch", params, nil)
}

// TerminateApp stops an app.
func (d *Control) TerminateApp(ctx context.Context, bundleID string) error {
	return d.call(ctx, "device.apps.terminate", deviceParams{"bundleId": bundleID}, nil)
}

// UninstallApp removes an app and its data.
func (d *Control) UninstallApp(ctx context.Context, bundleID string) error {
	return d.call(ctx, "device.apps.uninstall", deviceParams{"bundleId": bundleID}, nil)
}

// Rect is an area of the screen.
type Rect struct {
	X      int `json:"x"`
	Y      int `json:"y"`
	Width  int `json:"width"`
	Height int `json:"height"`
}

// Center is where a tap on the area lands.
func (r Rect) Center() Point {
	const half = 2
	return Point{X: r.X + r.Width/half, Y: r.Y + r.Height/half}
}

// ScreenshotOptions shape a screenshot. Zero values leave the choice to the device.
type ScreenshotOptions struct {
	Format  string
	Quality int
	Scale   float64
	MaxSize int
	Clip    *Rect
}

// Screenshot returns the image bytes.
func (d *Control) Screenshot(ctx context.Context, opts ScreenshotOptions) ([]byte, error) {
	params := deviceParams{"format": opts.Format}
	if opts.Quality != 0 {
		params["quality"] = opts.Quality
	}
	if opts.Scale != 0 {
		params["scale"] = opts.Scale
	}
	if opts.MaxSize != 0 {
		params["maxSize"] = opts.MaxSize
	}
	if opts.Clip != nil {
		params["clip"] = opts.Clip
	}
	result := struct {
		Data string `json:"data"`
	}{}
	if err := d.call(ctx, "device.screenshot", params, &result); err != nil {
		return nil, err
	}

	// The data is a data: URI.
	encoded := result.Data
	if _, payload, found := strings.Cut(encoded, ","); found {
		encoded = payload
	}
	image, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return nil, fmt.Errorf("decode the screenshot: %w", err)
	}
	if len(image) == 0 {
		return nil, fmt.Errorf("%w: an empty screenshot", errBadAnswer)
	}
	return image, nil
}

// Snapshot is what is on the screen, as a tree.
type Snapshot struct {
	Elements []json.RawMessage `json:"elements"`
}

// Element is the part of a screen element the CLI reads.
type Element struct {
	Ref      string    `json:"ref"`
	Rect     Rect      `json:"rect"`
	Children []Element `json:"children"`
}

// SnapshotText returns the screen as indented lines, one element each.
func (d *Control) SnapshotText(ctx context.Context, full bool) (string, error) {
	result := struct {
		Text string `json:"text"`
	}{}
	err := d.call(ctx, "device.dump.ui", deviceParams{"format": "text", "full": full}, &result)
	return result.Text, err
}

// Snapshot returns the screen with every field the device reports.
func (d *Control) Snapshot(ctx context.Context, full bool) (*Snapshot, error) {
	snapshot := &Snapshot{}
	if err := d.call(ctx, "device.dump.ui", deviceParams{"full": full}, snapshot); err != nil {
		return nil, err
	}
	if snapshot.Elements == nil {
		snapshot.Elements = []json.RawMessage{}
	}
	return snapshot, nil
}

// Elements returns the screen for looking up refs.
func (d *Control) Elements(ctx context.Context) ([]Element, error) {
	result := struct {
		Elements []Element `json:"elements"`
	}{}
	err := d.call(ctx, "device.dump.ui", nil, &result)
	return result.Elements, err
}

// LogQuery selects device log entries.
type LogQuery struct {
	// Cursor continues from a previous read. Nil starts at the end of the log, or at Since.
	Cursor *int64 `json:"cursor,omitempty"`
	// Since skips entries older than this many seconds.
	Since    int64    `json:"since,omitempty"`
	Limit    int      `json:"limit,omitempty"`
	Filter   []string `json:"filter,omitempty"`
	MinLevel string   `json:"minLevel,omitempty"`
	// WaitMs waits this long for a first entry.
	WaitMs int64 `json:"waitMs,omitempty"`
}

// LogPage is one read of the device log.
type LogPage struct {
	Cursor  int64             `json:"cursor"`
	Entries []json.RawMessage `json:"entries"`
	More    bool              `json:"more"`
	// Collecting is false once nothing writes to the log any more.
	Collecting bool `json:"collecting"`
}

// LogEntry is one line of a device log.
type LogEntry struct {
	Timestamp string `json:"timestamp"`
	Level     string `json:"level"`
	Process   string `json:"process"`
	Tag       string `json:"tag"`
	PID       int    `json:"pid"`
	Message   string `json:"message"`
}

// ReadLogs reads one page of the device log.
func (d *Control) ReadLogs(ctx context.Context, query LogQuery) (*LogPage, error) {
	request := struct {
		LogQuery

		DeviceID string `json:"deviceId"`
	}{LogQuery: query, DeviceID: d.deviceID}
	page := &LogPage{}
	if err := d.client.call(ctx, "device.logs.read", request, page); err != nil {
		return nil, err
	}
	return page, nil
}

func (d *Control) call(ctx context.Context, method string, params deviceParams, out any) error {
	all := deviceParams{"deviceId": d.deviceID}
	maps.Copy(all, params)
	return d.client.call(ctx, method, all, out)
}
