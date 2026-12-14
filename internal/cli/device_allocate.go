package cli

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/mobile-next/mobilenext-cli/internal/api"
)

const (
	allocatePollInterval   = 5 * time.Second
	defaultAllocateTimeout = 15 * time.Minute
	// maxQueueWait is the longest the server keeps a place in line.
	maxQueueWait = time.Hour
	// cleanupTimeout bounds giving back a device after Ctrl-C.
	cleanupTimeout = 20 * time.Second
	// maxMissedPolls is how many checks in a row may not see the allocation. A device changes
	// tables on the server as it becomes ready, so one miss means nothing.
	maxMissedPolls = 6
)

var (
	errAllocateTimeout = errors.New("no device was ready in time")
	errAllocateFailed  = errors.New("the device failed to start")
)

type allocateFlags struct {
	platform string
	name     string
	versions []string
	app      string
	launch   bool
	session  string
	noWait   bool
	timeout  time.Duration
}

func newDeviceAllocateCmd(env *runtimeEnv) *cobra.Command {
	flags := &allocateFlags{}
	cmd := &cobra.Command{
		Use:   "allocate",
		Short: "Get a real device",
		Long: `Get a real device, and wait until it can be used. Android usually takes under a minute, and
iOS a few. When all your slots are taken it waits in line, which costs nothing.

The device uses paid minutes until you release it. Ctrl-C, or running out of --timeout,
gives back a device that is still starting.

--app installs an app as the device starts, which is the only way to get one on an iPhone.
It also picks the platform.

--version takes a comparison and can be repeated; all must match. --name may end in *.

JSON: {"id","name","platform","version","state","allocationId","sessionId",...}`,
		Example: `  mobilenext device allocate --platform android
  mobilenext device allocate --platform ios --version ">=18" --version "<26" --name "iPhone 16*"
  mobilenext device allocate --app ./Shop.ipa --launch
  export ` + deviceEnv + `=$(mobilenext device allocate --platform ios --jq .id)`,
		Args: exactArgs(),
		RunE: func(cmd *cobra.Command, _ []string) error { return runAllocate(cmd.Context(), env, flags) },
	}
	cmd.Flags().StringVar(&flags.platform, "platform", "", "`ios|android` (required without --app)")
	cmd.Flags().StringVar(&flags.name, "name", "", "device `name`, such as \"iPhone 16\" or \"Pixel*\"")
	cmd.Flags().StringArrayVar(&flags.versions, "version", nil, "OS `version`, such as 18.6, \">=18\" or \"<26\"")
	cmd.Flags().StringVar(&flags.app, "app", "", "install this app: a `path`, or the id of a stored file")
	cmd.Flags().BoolVar(&flags.launch, "launch", false, "launch the app once it is installed")
	cmd.Flags().StringVar(&flags.session, "session", "", "add the device to this session `id` instead of a new one")
	cmd.Flags().BoolVar(&flags.noWait, "no-wait", false, "return at once, without waiting in line or for the device to start")
	cmd.Flags().DurationVar(&flags.timeout, "timeout", defaultAllocateTimeout, "give up after this long, at most 1h")
	return cmd
}

func (f *allocateFlags) check() error {
	if err := checkPlatform(f.platform); err != nil {
		return err
	}
	switch {
	case f.platform == "" && f.app == "":
		return usagef("pass --platform ios or --platform android")
	case f.launch && f.app == "":
		return usagef("--launch needs --app")
	case f.session != "" && !isUUID(f.session):
		return usagef("%q is not a valid --session id", f.session)
	case f.timeout <= 0 || f.timeout > maxQueueWait:
		return usagef("--timeout must be at most 1h")
	default:
		return nil
	}
}

// filters translates the flags to the server's filters.
func (f *allocateFlags) filters() ([]api.DeviceFilter, error) {
	filters := []api.DeviceFilter{{Attribute: "platform", Operator: "EQUALS", Value: f.platform}}
	for _, version := range f.versions {
		filter := api.DeviceFilter{Attribute: "version", Operator: "EQUALS", Value: strings.TrimSpace(version)}
		// The two-character operators come first, or ">=18" would read as ">" and "=18".
		for _, comparison := range []struct{ prefix, operator string }{
			{">=", "GREATER_THAN_OR_EQUALS"},
			{"<=", "LESS_THAN_OR_EQUALS"},
			{">", "GREATER_THAN"},
			{"<", "LESS_THAN"},
		} {
			if rest, found := strings.CutPrefix(filter.Value, comparison.prefix); found {
				filter.Operator, filter.Value = comparison.operator, strings.TrimSpace(rest)
				break
			}
		}
		if filter.Value == "" {
			return nil, usagef("--version %q has no version", version)
		}
		filters = append(filters, filter)
	}
	if f.name != "" {
		filter := api.DeviceFilter{Attribute: "name", Operator: "EQUALS", Value: f.name}
		if prefix, found := strings.CutSuffix(f.name, "*"); found {
			filter.Operator, filter.Value = "STARTS_WITH", prefix
		}
		if filter.Value == "" {
			return nil, usagef("--name %q has no name", f.name)
		}
		filters = append(filters, filter)
	}
	return filters, nil
}

func runAllocate(ctx context.Context, env *runtimeEnv, flags *allocateFlags) error {
	if err := flags.check(); err != nil {
		return err
	}
	// Checked before an upload; the platform may still come from the app.
	if _, err := flags.filters(); err != nil {
		return err
	}
	client, err := env.client()
	if err != nil {
		return err
	}

	request := api.AllocateRequest{LaunchAfterInstall: flags.launch}
	if flags.app != "" {
		file, err := env.storedFile(ctx, client, flags.app)
		if err != nil {
			return err
		}
		if flags.platform == "" {
			flags.platform = deref(file.Platform)
		}
		request.InstallApps = []string{"file:" + file.ID}
	}
	if request.Filters, err = flags.filters(); err != nil {
		return err
	}

	attempt := &allocation{env: env, client: client, request: request, sessionID: flags.session, noWait: flags.noWait}
	if attempt.sessionID == "" {
		session, err := client.CreateSession(ctx)
		if err != nil {
			return fmt.Errorf("create a session: %w", err)
		}
		attempt.sessionID, attempt.ownsSession = session.ID, true
	}

	device, err := attempt.run(ctx, flags.timeout)
	if err != nil {
		return err
	}
	return env.print(device, deviceRows(device))
}

// allocation is one attempt to get a device, and what it has to undo if it is given up.
type allocation struct {
	env       *runtimeEnv
	client    *api.Client
	request   api.AllocateRequest
	sessionID string
	// ownsSession means every device of the session came from this attempt.
	ownsSession bool
	noWait      bool

	queueID      string
	allocationID string
}

func (a *allocation) run(ctx context.Context, timeout time.Duration) (*api.Device, error) {
	waiting, cancel := context.WithTimeoutCause(ctx, timeout, errAllocateTimeout)
	defer cancel()

	if !a.noWait {
		a.request.Queue = &api.QueueRequest{ExpiresIn: int(timeout.Seconds())}
	}
	device, err := a.leaveLine(waiting)
	if err == nil && device == nil {
		device, err = a.waitUntilReady(waiting)
	}
	if err == nil {
		return device, nil
	}

	// Given up, by Ctrl-C or the timeout. Any other error is the server's: there is no device.
	if waiting.Err() != nil {
		a.abandon(ctx)
		if ctx.Err() == nil {
			return nil, fmt.Errorf("%w (%s)", errAllocateTimeout, timeout)
		}
	}
	return nil, err
}

// leaveLine asks for the device until the request leaves the line. It returns nil, nil for a
// device that has to be waited for.
func (a *allocation) leaveLine(ctx context.Context) (*api.Device, error) {
	for position := 0; ; {
		answer, err := a.client.AllocateDevice(ctx, a.sessionID, a.request)
		if err != nil {
			return nil, err
		}
		if answer.Queued == nil {
			a.queueID, a.allocationID = "", answer.ID
			return a.started(answer)
		}

		a.queueID = answer.Queued.ID
		a.request.Queue = &api.QueueRequest{ID: a.queueID}
		if answer.Queued.Position != position {
			position = answer.Queued.Position
			a.env.notify(fmt.Sprintf("All your device slots are taken. Waiting in line, number %d...", position))
		}
		if err := a.pause(ctx); err != nil {
			return nil, err
		}
	}
}

func (a *allocation) started(answer *api.Allocation) (*api.Device, error) {
	if answer.Device != nil {
		if answer.Device.AllocationID == "" {
			answer.Device.AllocationID, answer.Device.SessionID = answer.ID, a.sessionID
		}
		return answer.Device, nil
	}
	if a.noWait {
		return &api.Device{
			ID: answer.ID, AllocationID: answer.ID, SessionID: a.sessionID,
			Platform: a.request.Filters[0].Value, State: api.DeviceStateAllocating,
		}, nil
	}
	a.env.notify("Starting a device. This can take a few minutes...")
	return nil, nil //nolint:nilnil // Documented on leaveLine.
}

func (a *allocation) waitUntilReady(ctx context.Context) (*api.Device, error) {
	for missed := 0; ; {
		if err := a.pause(ctx); err != nil {
			return nil, err
		}
		devices, err := a.client.ListDevices(ctx)
		if err != nil {
			if isTransient(err) {
				continue
			}
			return nil, err
		}

		device := findAllocation(devices, a.allocationID)
		switch {
		case device == nil:
			if missed++; missed >= maxMissedPolls {
				return nil, fmt.Errorf("%w: the server no longer lists it", errAllocateFailed)
			}
		case device.State == api.DeviceStateError:
			return nil, errAllocateFailed
		case device.State == api.DeviceStateAllocating:
			missed = 0
		default:
			return device, nil
		}
	}
}

func findAllocation(devices []api.Device, allocationID string) *api.Device {
	for i := range devices {
		if devices[i].AllocationID == allocationID {
			return &devices[i]
		}
	}
	return nil
}

// isTransient reports whether a failed check is worth repeating: the device is starting
// whether or not this one request got through.
func isTransient(err error) bool {
	var apiErr *api.Error
	return !errors.As(err, &apiErr) || apiErr.Status >= http.StatusInternalServerError
}

func (a *allocation) pause(ctx context.Context) error {
	select {
	case <-ctx.Done():
		return fmt.Errorf("wait for a device: %w", ctx.Err())
	case <-time.After(a.env.pollInterval):
		return nil
	}
}

// abandon gives back whatever the attempt holds, so that nothing is left running and billed.
func (a *allocation) abandon(ctx context.Context) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
	defer cancel()

	if a.queueID != "" {
		// A place that is not polled is dropped within a minute anyway.
		_ = a.client.CancelQueuedAllocation(ctx, a.queueID)
	}
	devices, err := a.client.ListDevices(ctx)
	if err != nil {
		a.env.notify("Warning: could not check for a device left behind. See `mobilenext device list`.")
		return
	}
	for i := range devices {
		device := &devices[i]
		mine := (a.allocationID != "" && device.AllocationID == a.allocationID) ||
			(a.ownsSession && device.SessionID == a.sessionID)
		if !mine {
			continue
		}
		if _, err := a.client.ReleaseDevice(ctx, device.ID); err != nil {
			a.env.notify("Warning: device " + device.ID + " is still allocated. Run `mobilenext device release " + device.ID + "`.")
			continue
		}
		a.env.notify("Gave back the device that was starting.")
	}
}
