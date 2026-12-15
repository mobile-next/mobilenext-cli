package cli

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/mobile-next/mobilenext-cli/internal/api"
)

// deviceEnv names the device to act on when --device does not.
const deviceEnv = "MOBILENEXT_DEVICE"

var (
	errNoDevice      = errors.New("you have no device")
	errEmptyDevice   = errors.New("the device id is empty")
	errNotYourDevice = errors.New("not one of your devices")
	errStillStarting = errors.New("the device is still starting")
	errWrongPlatform = errors.New("wrong platform")
	errFileNotReady  = errors.New("the file is not ready to install")
)

func newDeviceCmd(env *runtimeEnv) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "device",
		Short: "Allocate real phones and control them",
		Long: `Allocate real phones and control them.

Commands act on --device, else on $` + deviceEnv + `, else on your only device in the
organization you are logged in to.

A device uses paid minutes until you release it. One that gets no command for about
10 minutes is released for you.`,
		Example: `  mobilenext device allocate --platform ios --version ">=18"
  mobilenext device snapshot
  mobilenext device io tap @e5
  mobilenext device screenshot -o home.png
  mobilenext device release`,
	}
	addCommands(cmd,
		newDeviceAllocateCmd(env), newDeviceListCmd(env), newDeviceGetCmd(env), newDeviceReleaseCmd(env),
		newDeviceModelsCmd(env), newDeviceInstallCmd(env), newDeviceAppCmd(env), newDeviceIOCmd(env),
		newDeviceScreenshotCmd(env), newDeviceSnapshotCmd(env), newDeviceURLCmd(env), newDeviceLogsCmd(env),
		newDeviceOrientationCmd(env),
	)
	return cmd
}

// deviceFlag registers --device on a command, or on a group for all its commands.
func deviceFlag(env *runtimeEnv, cmd *cobra.Command) {
	flags := cmd.Flags()
	if cmd.HasSubCommands() {
		flags = cmd.PersistentFlags()
	}
	flags.Var(&deviceValue{target: &env.device}, "device", "device `id` (default $"+deviceEnv+", or your only device)")
}

// deviceValue is --device. An empty one is refused, not read as absent: it is what an unset
// shell variable looks like, and the command would act on another device.
type deviceValue struct {
	target *string
}

func (v *deviceValue) Set(id string) error {
	if id == "" {
		return errEmptyDevice
	}
	*v.target = id
	return nil
}

func (v *deviceValue) String() string {
	if v.target == nil {
		return ""
	}
	return *v.target
}

func (v *deviceValue) Type() string { return "id" }

func (e *runtimeEnv) chosenDevice() string {
	if e.device != "" {
		return e.device
	}
	return e.Getenv(deviceEnv)
}

// control returns the controls of the device to act on. A device named by its serial is not
// looked up: the server refuses one that is not the caller's, and looking would slow every
// command. An allocation id is, because it only names the device while that is starting.
func (e *runtimeEnv) control(ctx context.Context) (*api.Control, error) {
	client, err := e.client()
	if err != nil {
		return nil, err
	}
	id := e.chosenDevice()
	if id != "" && !isUUID(id) {
		return client.Control(id), nil
	}
	device, err := findDevice(ctx, client, id)
	if err != nil {
		return nil, err
	}
	if !isRunning(device) {
		return nil, errStillStarting
	}
	return client.Control(device.ID), nil
}

// findDevice returns the caller's device with this id, or allocation id. Without an id it
// returns their only running one, and never guesses between several.
func findDevice(ctx context.Context, client *api.Client, id string) (*api.Device, error) {
	devices, err := client.ListDevices(ctx)
	if err != nil {
		return nil, err
	}
	if id == "" {
		return onlyRunningHere(ctx, client, devices)
	}
	for i := range devices {
		if devices[i].ID == id || devices[i].AllocationID == id {
			return &devices[i], nil
		}
	}
	return nil, fmt.Errorf("%w: %q", errNotYourDevice, id)
}

// onlyRunningHere leaves out devices of the caller's other organizations, which the server
// lists too. One of those has to be named to be acted on, and so does one whose organization
// is not known.
func onlyRunningHere(ctx context.Context, client *api.Client, devices []api.Device) (*api.Device, error) {
	if len(devices) == 0 {
		return nil, errNoDevice
	}
	candidates := make([]api.Device, 0, len(devices))
	for i := range devices {
		if !isRunning(&devices[i]) {
			continue
		}
		here, err := isHere(ctx, client, devices[i].SessionID)
		if err != nil {
			return nil, err
		}
		if here {
			candidates = append(candidates, devices[i])
		}
	}
	device, err := onlyRunning(candidates)
	if err == nil && device.SessionID == "" {
		return nil, withHint(usagef("it is not known which organization your device is in"), "name it with --device "+device.ID)
	}
	return device, err
}

// isHere reports whether a session is in the organization of the login. An unknown session
// counts, so that it makes a choice ambiguous instead of disappearing from it.
func isHere(ctx context.Context, client *api.Client, sessionID string) (bool, error) {
	if sessionID == "" {
		return true, nil
	}
	_, err := client.GetSession(ctx, sessionID)
	if apiErr, fromAPI := errors.AsType[*api.Error](err); fromAPI && apiErr.Status == http.StatusNotFound {
		return false, nil
	}
	return err == nil, err
}

// releaseByID releases a device by its serial or its allocation id. The server only knows
// the allocation id while the device is starting, so after that it is looked up.
func releaseByID(ctx context.Context, client *api.Client, id string) (*api.ReleasedDevice, error) {
	released, err := client.ReleaseDevice(ctx, id)
	if err == nil || !isUUID(id) {
		return released, err
	}
	device, findErr := findDevice(ctx, client, id)
	if findErr != nil && !errors.Is(findErr, errNotYourDevice) {
		// The device may be running for all that is known, so this is not "not found".
		return nil, findErr
	}
	if findErr != nil || device.ID == id {
		return nil, err
	}
	return client.ReleaseDevice(ctx, device.ID)
}

func onlyRunning(devices []api.Device) (*api.Device, error) {
	var running []*api.Device
	for i := range devices {
		if isRunning(&devices[i]) {
			running = append(running, &devices[i])
		}
	}
	switch {
	case len(running) == 1:
		return running[0], nil
	case len(running) > 1:
		labels := make([]string, len(running))
		for i, device := range running {
			labels[i] = fmt.Sprintf("  %s  %s", device.ID, deviceTitle(device))
		}
		return nil, withHint(
			usagef("you have several devices:\n%s", strings.Join(labels, "\n")),
			"choose one with --device, such as --device "+running[0].ID,
		)
	default:
		return nil, withHint(
			fmt.Errorf("%w that is running in this organization", errNoDevice),
			"run `mobilenext device list` to see the ones you have",
		)
	}
}

func isRunning(device *api.Device) bool {
	return device.State != api.DeviceStateAllocating && device.State != api.DeviceStateError
}

func deviceTitle(device *api.Device) string {
	return strings.TrimSpace(device.Name + ", " + device.Platform + " " + device.Version)
}

func newDeviceListCmd(env *runtimeEnv) *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List the devices you hold",
		Long: `List the devices you hold, in every organization you belong to, including those still
starting. Teammates' devices are not listed; see ` + "`mobilenext session list --active`" + `.

JSON: {"object":"list","data":[{"id","name","platform","version","state","allocationId","sessionId",...}]}`,
		Example: `  mobilenext device list --jq '.data[].id'`,
		Args:    exactArgs(),
		RunE: func(cmd *cobra.Command, _ []string) error {
			client, err := env.client()
			if err != nil {
				return err
			}
			devices, err := client.ListDevices(cmd.Context())
			if err != nil {
				return err
			}
			return printList(env, devices, []string{"ID", "NAME", "PLATFORM", "VERSION", "STATE", "SESSION"},
				func(device *api.Device) []string {
					return []string{
						device.ID, device.Name, device.Platform, device.Version, device.State, orDash(device.SessionID),
					}
				})
		},
	}
}

// printList prints a list the server does not page.
func printList[T any](env *runtimeEnv, items []T, header []string, row func(*T) []string) error {
	if items == nil {
		items = []T{}
	}
	return printPage(env, &api.Page[T]{Object: "list", Data: items}, header, row)
}

func newDeviceGetCmd(env *runtimeEnv) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "get [device-id]",
		Short:   "Show one device you hold",
		Example: `  mobilenext device get --jq .sessionId`,
		Args:    optionalArg,
		RunE: func(cmd *cobra.Command, args []string) error {
			client, err := env.client()
			if err != nil {
				return err
			}
			device, err := findDevice(cmd.Context(), client, env.deviceArg(args))
			if err != nil {
				return err
			}
			return env.print(device, deviceRows(device))
		},
	}
	deviceFlag(env, cmd)
	return cmd
}

// optionalArg takes at most one device id. An empty one is refused, not read as absent: it
// is what an unset shell variable looks like.
func optionalArg(cmd *cobra.Command, args []string) error {
	if len(args) > 1 {
		return usagef("unexpected argument %q; usage: %s", args[1], cmd.UseLine())
	}
	if len(args) == 1 && args[0] == "" {
		return usagef("%w", errEmptyDevice)
	}
	if len(args) == 1 && cmd.Flags().Changed("device") {
		return usagef("name the device once, as an argument or with --device")
	}
	return nil
}

func (e *runtimeEnv) deviceArg(args []string) string {
	if len(args) == 1 {
		return args[0]
	}
	return e.chosenDevice()
}

func deviceRows(device *api.Device) [][]string {
	return [][]string{
		{"ID", device.ID},
		{"Name", device.Name},
		{"Platform", device.Platform},
		{"Version", device.Version},
		{"State", device.State},
		{"Session", orDash(device.SessionID)},
		{"Allocation", orDash(device.AllocationID)},
	}
}

type releaseResult struct {
	ID              string `json:"id"`
	Released        bool   `json:"released"`
	DurationSeconds int64  `json:"durationSeconds,omitempty"`
}

func newDeviceReleaseCmd(env *runtimeEnv) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "release [device-id]",
		Short: "Give a device back and stop paying for it",
		Long: `Give a device back and stop paying for it. It is wiped.

A device that is still starting is cancelled. One that is given back in its first few minutes
is charged the minimum session.

JSON: {"id","released","durationSeconds"}`,
		Example: `  mobilenext device release
  mobilenext device release 00008150-001C30842678401C`,
		Args: optionalArg,
		RunE: func(cmd *cobra.Command, args []string) error {
			client, err := env.client()
			if err != nil {
				return err
			}
			id := env.deviceArg(args)
			if id == "" {
				device, err := findDevice(cmd.Context(), client, "")
				if err != nil {
					return err
				}
				id = device.ID
			}
			// A serial is not looked up: the server also releases a device it lost track of.
			released, err := releaseByID(cmd.Context(), client, id)
			if err != nil {
				return err
			}
			message := "Released " + id + "."
			if released.DurationSeconds > 0 {
				message = "Released " + id + " after " + formatSeconds(released.DurationSeconds) + "."
			}
			return env.print(
				releaseResult{ID: id, Released: true, DurationSeconds: released.DurationSeconds}, [][]string{{message}},
			)
		},
	}
	deviceFlag(env, cmd)
	return cmd
}

func formatSeconds(seconds int64) string {
	return (time.Duration(seconds) * time.Second).String()
}

func newDeviceModelsCmd(env *runtimeEnv) *cobra.Command {
	platform := ""
	cmd := &cobra.Command{
		Use:   "models",
		Short: "List the devices you can allocate",
		Long: `List the devices you can allocate.

JSON: {"object":"list","data":[{"platform","name","version","formFactor","availability",...}]}`,
		Example: `  mobilenext device models --platform ios`,
		Args:    exactArgs(),
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := checkPlatform(platform); err != nil {
				return err
			}
			client, err := env.client()
			if err != nil {
				return err
			}
			all, err := client.ListDeviceModels(cmd.Context())
			if err != nil {
				return err
			}
			models := make([]api.DeviceModel, 0, len(all))
			for i := range all {
				if platform == "" || all[i].Platform == platform {
					models = append(models, all[i])
				}
			}
			return printList(env, models, []string{"NAME", "PLATFORM", "VERSION", "FORM", "AVAILABILITY"},
				func(model *api.DeviceModel) []string {
					return []string{model.Name, model.Platform, model.Version, orDash(model.FormFactor), orDash(model.Availability)}
				})
		},
	}
	platformFlag(cmd, &platform)
	return cmd
}

func newDeviceInstallCmd(env *runtimeEnv) *cobra.Command {
	launch := false
	cmd := &cobra.Command{
		Use:   "install <path | file-id>",
		Short: "Install an app on a running Android device",
		Long: `Install an app on a running Android device: a local .apk, which is uploaded first, or the
id of a stored file.

A running iPhone cannot take an app. Pass it when you allocate the device instead:
` + "`mobilenext device allocate --app ./Shop.ipa`" + `.

JSON: {"file","status","bundleId","launched"}`,
		Example: `  mobilenext device install ./app-debug.apk --launch`,
		Args:    exactArgs("path | file-id"),
		RunE: func(cmd *cobra.Command, args []string) error {
			client, err := env.client()
			if err != nil {
				return err
			}
			// Before the upload, which can be long.
			device, err := findDevice(cmd.Context(), client, env.chosenDevice())
			if err != nil {
				return err
			}
			if !isRunning(device) {
				return errStillStarting
			}
			if device.Platform == platformIOS {
				return withHint(
					fmt.Errorf("%w: a running iPhone cannot take an app", errWrongPlatform),
					"run `mobilenext device allocate --app <path>` to get one with the app on it",
				)
			}
			file, err := env.storedFile(cmd.Context(), client, args[0], device.Platform)
			if err != nil {
				return err
			}
			env.progress("Installing " + oneLine(file.Name) + "...")
			installed, err := client.InstallFile(cmd.Context(), device, file.ID, launch)
			if err != nil {
				return err
			}
			if launch && !installed.Launched {
				env.notify("Warning: the app was installed, but did not launch.")
			}
			return env.print(installed, [][]string{{"Installed " + installed.BundleID + "."}})
		},
	}
	deviceFlag(env, cmd)
	cmd.Flags().BoolVar(&launch, "launch", false, "launch the app once it is installed")
	return cmd
}

// storedFile turns what the user named into a stored file: a path is uploaded, and anything
// that is not a path has to be a file id. A file for another platform than the one wanted is
// refused, before the upload when its name tells.
func (e *runtimeEnv) storedFile(ctx context.Context, client *api.Client, app, platform string) (*api.File, error) {
	var file *api.File
	if _, err := os.Stat(app); err != nil && isUUID(app) {
		if file, err = client.GetFile(ctx, app); err != nil {
			return nil, err
		}
	} else {
		if err := checkAppPlatform(platformOf(app), platform); err != nil {
			return nil, err
		}
		if file, err = e.upload(ctx, client, app, api.UploadOptions{}); err != nil {
			return nil, err
		}
	}
	if file.Status != api.FileStatusReady {
		return nil, fmt.Errorf("%w: its status is %s", errFileNotReady, file.Status)
	}
	return file, checkAppPlatform(deref(file.Platform), platform)
}

// platformOf tells the platform from the filename, or returns "".
func platformOf(path string) string {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".apk":
		return platformAndroid
	case ".ipa":
		return platformIOS
	default:
		return ""
	}
}

func checkAppPlatform(app, wanted string) error {
	if app != "" && wanted != "" && app != wanted {
		return fmt.Errorf("%w: the app is for %s, and the device is %s", errWrongPlatform, app, wanted)
	}
	return nil
}

// upload stores an app, and says how to go on when it fails half way.
func (e *runtimeEnv) upload(ctx context.Context, client *api.Client, path string, opts api.UploadOptions) (*api.File, error) {
	opts.OnTransfer = func(size int64) { e.progress("Uploading " + formatSize(size) + "...") }
	file, err := client.UploadFile(ctx, path, opts)
	if failed, found := errors.AsType[*api.UploadError](err); found && !errors.Is(err, api.ErrFileRejected) {
		return nil, withHint(err, "run the same command again to finish it; `mobilenext file get "+failed.FileID+"` shows how far it got")
	}
	return file, err
}
