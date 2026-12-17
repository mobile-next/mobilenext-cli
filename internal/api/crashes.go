package api

import (
	"context"
	"errors"
	"strings"
)

// ErrCrashNotFound is a crash id the device does not have.
var ErrCrashNotFound = errors.New("no crash report has this id on the device")

// Crash is one crash report on a device.
type Crash struct {
	ID        string `json:"id"`
	Process   string `json:"process"`
	Timestamp string `json:"timestamp"`
}

// CrashReport is the whole of one crash report, stack trace and all.
type CrashReport struct {
	ID      string `json:"id"`
	Content string `json:"content"`
}

// ListCrashes returns the crash reports on the device.
func (d *Control) ListCrashes(ctx context.Context) ([]Crash, error) {
	var wire []struct {
		ID          string `json:"id"`
		ProcessName string `json:"processName"`
		Timestamp   string `json:"timestamp"`
	}
	err := d.call(ctx, "device.crashes.list", nil, &wire)
	if err != nil && !errors.Is(err, errNoResult) {
		return nil, err
	}
	crashes := make([]Crash, 0, len(wire))
	for _, crash := range wire {
		crashes = append(crashes, Crash{ID: crash.ID, Process: crash.ProcessName, Timestamp: crash.Timestamp})
	}
	return crashes, nil
}

// GetCrash returns one crash report. An id the device does not have is ErrCrashNotFound.
func (d *Control) GetCrash(ctx context.Context, id string) (*CrashReport, error) {
	report := &CrashReport{}
	if err := d.call(ctx, "device.crashes.get", deviceParams{"id": id}, report); err != nil {
		if isCrashNotFound(err, id) {
			return nil, ErrCrashNotFound
		}
		return nil, err
	}
	return report, nil
}

// isCrashNotFound reads mobilecli's message for an id it does not have: "crash list not found"
// on older versions and on iOS, and "crash <id> not found" on Android since. Nothing else counts,
// so that a device that is gone is never mistaken for a missing report.
func isCrashNotFound(err error, id string) bool {
	apiErr, fromAPI := errors.AsType[*Error](err)
	if !fromAPI {
		return false
	}
	return strings.Contains(apiErr.Message, "crash list not found") || strings.Contains(apiErr.Message, "crash "+id+" not found")
}
