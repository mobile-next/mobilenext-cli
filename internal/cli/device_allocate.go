package cli

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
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
	cleanupTimeout  = 30 * time.Second
	cleanupAttempts = 4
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
gives back a device that is still starting. Every device is charged a minimum session, also
one that is given back in its first few minutes; waiting in line is not charged.

--app installs an app as the device starts, which is the only way to get one on an iPhone.
It also picks the platform. The upload comes first, and does not count towards --timeout.
--launch opens the app when it can; take a snapshot to see whether it did.

--version takes a comparison and can be repeated; all must match. --name is a name from
` + "`mobilenext device models`" + `, and takes a * at the end or at both ends.

JSON: {"id","name","platform","version","state","allocationId","sessionId","webUrl",...}. "webUrl" is the
session's page in the web console, where you can watch the device.`,
		Example: `  mobilenext device allocate --platform android
  mobilenext device allocate --platform ios --version ">=18" --version "<26" --name "Apple iPhone 16*"
  mobilenext device allocate --platform android --name "*Pixel 9*"
  mobilenext device allocate --app ./Shop.ipa --launch`,
		Args: exactArgs(),
		RunE: func(cmd *cobra.Command, _ []string) error { return runAllocate(cmd.Context(), env, flags) },
	}
	cmd.Flags().StringVar(&flags.platform, "platform", "", "`ios|android` (required without --app)")
	cmd.Flags().StringVar(&flags.name, "name", "", "device `name`, such as \"Google Pixel 9\" or \"*iPhone*\"")
	cmd.Flags().StringArrayVar(&flags.versions, "version", nil, "OS `version`, such as 18.6, \">=18\" or \"<26\"")
	cmd.Flags().StringVar(&flags.app, "app", "", "install this app: a `path`, or the id of a stored file")
	cmd.Flags().BoolVar(&flags.launch, "launch", false, "launch the app once it is installed")
	cmd.Flags().StringVar(&flags.session, "session", "", "add the device to this session `id` instead of a new one")
	cmd.Flags().BoolVar(&flags.noWait, "no-wait", false, "do not wait in line, or for the device to start")
	cmd.Flags().DurationVar(&flags.timeout, "timeout", defaultAllocateTimeout,
		"give up waiting in line and for the device after this long, at most 1h")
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

// constraints translates --version and --name to the server's filters. The server reads a
// version it does not understand as 0, which would match every device, so it is checked here.
func (f *allocateFlags) constraints() ([]api.DeviceFilter, error) {
	number := regexp.MustCompile(`^\d+(\.\d+)*$`)
	filters := make([]api.DeviceFilter, 0, len(f.versions)+1)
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
		if !number.MatchString(filter.Value) {
			return nil, usagef("--version %q must be a number such as 18.6, with >, >=, < or <= before it", version)
		}
		filters = append(filters, filter)
	}
	if f.name == "" {
		return filters, nil
	}

	filter := api.DeviceFilter{Attribute: "name", Operator: "EQUALS", Value: f.name}
	prefix, open := strings.CutSuffix(f.name, "*")
	if text, anywhere := strings.CutPrefix(prefix, "*"); open && anywhere {
		filter.Operator, filter.Value = "CONTAINS", text
	} else if open {
		filter.Operator, filter.Value = "STARTS_WITH", prefix
	}
	if filter.Value == "" {
		return nil, usagef("--name %q has no name", f.name)
	}
	return append(filters, filter), nil
}

func runAllocate(ctx context.Context, env *runtimeEnv, flags *allocateFlags) error {
	if err := flags.check(); err != nil {
		return err
	}
	client, err := env.client()
	if err != nil {
		return err
	}
	// Read before a device is held, so nothing can fail once it is.
	base, err := env.baseURL()
	if err != nil {
		return err
	}
	request, platform, err := flags.request(ctx, env, client)
	if err != nil {
		return err
	}

	attempt := &allocation{
		env: env, client: client, request: request, platform: platform, sessionID: flags.session, noWait: flags.noWait,
	}
	if attempt.sessionID == "" {
		session, err := client.CreateSession(ctx)
		if err != nil {
			return fmt.Errorf("create a session: %w", err)
		}
		attempt.sessionID, attempt.newSession = session.ID, true
	}

	device, err := attempt.run(ctx, flags.timeout)
	if err != nil {
		return err
	}
	// The device is in the session it was asked for, also when an answer leaves the session out.
	if device.SessionID == "" {
		device.SessionID = attempt.sessionID
	}
	result := allocated{Device: device, WebURL: sessionWebURL(base, attempt.sessionID)}
	return env.print(result, append(deviceRows(device), []string{"Web", orDash(result.WebURL)}))
}

// allocated is a new device, with the page where a person can watch it.
type allocated struct {
	*api.Device

	WebURL string `json:"webUrl,omitempty"`
}

// sessionWebURL is the page of a session in the web console, which the API's host serves too.
// A session id is a UUID; anything else gets no link rather than one to another page. The link
// keeps only the scheme, host and path of base: a password or a query there is not for printing.
func sessionWebURL(base *url.URL, sessionID string) string {
	if !isUUID(sessionID) {
		return ""
	}
	page := url.URL{Scheme: base.Scheme, Host: base.Host, Path: base.Path}
	return page.JoinPath("dashboard", "sessions", sessionID).String() //nolint:gosec // A UUID has nothing to escape.
}

// request builds what to ask for, and returns it with the platform: --platform, or the app's.
// Everything that can be refused is, before an upload.
func (f *allocateFlags) request(
	ctx context.Context, env *runtimeEnv, client *api.Client,
) (api.AllocateRequest, string, error) {
	constraints, err := f.constraints()
	if err != nil {
		return api.AllocateRequest{}, "", err
	}
	request := api.AllocateRequest{LaunchAfterInstall: f.launch}
	platform := f.platform
	if f.app != "" {
		file, err := env.storedFile(ctx, client, f.app, platform)
		if err != nil {
			return api.AllocateRequest{}, "", err
		}
		platform = deref(file.Platform)
		request.InstallApps = []string{"file:" + file.ID}
	}
	request.Filters = append([]api.DeviceFilter{{Attribute: "platform", Operator: "EQUALS", Value: platform}}, constraints...)
	return request, platform, nil
}

// allocation is one attempt to get a device, and what it has to undo if it is given up.
type allocation struct {
	env       *runtimeEnv
	client    *api.Client
	request   api.AllocateRequest
	platform  string
	sessionID string
	// newSession means nothing but this attempt can have put a device in the session yet.
	newSession bool
	noWait     bool

	queueID      string
	allocationID string
	// unanswered is true while the server may be acting on a request whose answer has not
	// arrived: it keeps going after the CLI hangs up.
	unanswered bool
	// doubtful is true when there is most likely no device, but looking costs nothing.
	doubtful bool
}

func (a *allocation) run(ctx context.Context, timeout time.Duration) (*api.Device, error) {
	waiting, cancel := context.WithTimeout(ctx, timeout)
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

	// Decided before the cleanup, which can itself outlast the timeout.
	timedOut := waiting.Err() != nil && ctx.Err() == nil
	cancel()
	// Whatever went wrong, nothing may be left running and billed.
	a.abandon(ctx)
	if timedOut {
		return nil, fmt.Errorf("%w (%s)", errAllocateTimeout, timeout)
	}
	return nil, err
}

// leaveLine asks for the device until the request leaves the line. It returns nil, nil for a
// device that has to be waited for.
func (a *allocation) leaveLine(ctx context.Context) (*api.Device, error) {
	for position := 0; ; {
		a.unanswered = true
		answer, err := a.client.AllocateDevice(ctx, a.sessionID, a.request)
		if err != nil {
			// A refusal is an answer: there is no device. With an app it can also mean that
			// the device was there and the app did not install.
			a.unanswered = !isRefusal(err)
			a.doubtful = isRefusal(err) && len(a.request.InstallApps) > 0 && a.newSession
			return nil, err
		}
		a.unanswered = false
		if answer.Queued == nil {
			a.queueID, a.allocationID = "", answer.ID
			return a.started(answer)
		}

		a.queueID = answer.Queued.ID
		a.request.Queue = &api.QueueRequest{ID: a.queueID}
		if answer.Queued.Position != position {
			position = answer.Queued.Position
			a.env.progress(fmt.Sprintf("All your device slots are taken. Waiting in line, number %d...", position))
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
			Platform: a.platform, State: api.DeviceStateAllocating,
		}, nil
	}
	a.env.progress(startingMessage(a.platform))
	return nil, nil //nolint:nilnil // Documented on leaveLine.
}

// startingMessage says how long a device of platform usually takes to start. With --app the
// platform is the one the server stored for the file, which may be one this CLI does not know.
func startingMessage(platform string) string {
	switch platform {
	case platformAndroid:
		return "Starting a device. This usually takes 30 seconds..."
	case platformIOS:
		return "Starting a device. This usually takes 100 seconds..."
	default:
		return "Starting a device. This can take a few minutes..."
	}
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
			// The server normally clears it away. Releasing it frees the slot if it did not.
			a.doubtful = true
			return nil, errAllocateFailed
		case device.State == api.DeviceStateAllocating:
			missed = 0
		default:
			return device, nil
		}
	}
}

// findAllocation returns nil for an empty id: the server leaves the id out for some devices,
// and those are not a match.
func findAllocation(devices []api.Device, allocationID string) *api.Device {
	if allocationID == "" {
		return nil
	}
	for i := range devices {
		if devices[i].AllocationID == allocationID {
			return &devices[i]
		}
	}
	return nil
}

func isRefusal(err error) bool {
	apiErr, fromAPI := errors.AsType[*api.Error](err)
	return fromAPI && apiErr.Status >= http.StatusBadRequest && apiErr.Status < http.StatusInternalServerError
}

// isTransient reports whether a failed check is worth repeating: the device is starting
// whether or not this one request got through.
func isTransient(err error) bool {
	apiErr, fromAPI := errors.AsType[*api.Error](err)
	return !fromAPI || apiErr.Status >= http.StatusInternalServerError || apiErr.Status == http.StatusTooManyRequests
}

func (a *allocation) pause(ctx context.Context) error {
	return sleep(ctx, a.env.pollInterval)
}

// abandon gives back whatever the attempt holds. A device can be between two of the server's
// tables when it is asked for, so one miss does not mean there is none.
func (a *allocation) abandon(ctx context.Context) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
	defer cancel()

	if a.queueID != "" {
		// A place that is not polled is dropped within a minute anyway.
		_ = a.client.CancelQueuedAllocation(ctx, a.queueID)
	}
	if a.doubtful {
		a.giveBack(ctx)
		return
	}
	if a.allocationID == "" && !a.unanswered {
		return
	}
	for range cleanupAttempts {
		if a.giveBack(ctx) {
			a.env.notify("Gave back the device. One stopped in its first few minutes is charged the minimum session.")
			return
		}
		if a.pause(ctx) != nil {
			break
		}
	}
	a.env.notify("Warning: could not confirm that no device was left running. " +
		"Check `mobilenext device list`, and release any you do not want.")
}

// giveBack releases the attempt's device, and reports whether it did.
func (a *allocation) giveBack(ctx context.Context) bool {
	if a.allocationID != "" {
		_, err := releaseByID(ctx, a.client, a.allocationID)
		return err == nil
	}
	// The answer with the id never came. Only a session that this attempt made, and that has
	// just one device, says which device is meant.
	if !a.newSession {
		return false
	}
	devices, err := a.client.ListDevices(ctx)
	if err != nil {
		return false
	}
	var found []string
	for i := range devices {
		if devices[i].SessionID == a.sessionID {
			found = append(found, devices[i].ID)
		}
	}
	if len(found) != 1 {
		return false
	}
	_, err = a.client.ReleaseDevice(ctx, found[0])
	return err == nil
}
