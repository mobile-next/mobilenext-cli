package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/mobile-next/mobilenext-cli/internal/api"
)

// deviceEnv names the device to act on when --device does not.
const deviceEnv = "MOBILENEXT_DEVICE"

var (
	errNoDevice      = errors.New("you have no device")
	errNotYourDevice = errors.New("not one of your devices")
)

func newDeviceCmd(env *runtimeEnv) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "device",
		Short: "Allocate real phones and control them",
		Long: `Allocate real phones and control them.

Commands act on --device, else on $` + deviceEnv + `, else on your only device.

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
	flags.StringVar(&env.device, "device", "", "device `id` (default $"+deviceEnv+", or your only device)")
}

func (e *runtimeEnv) chosenDevice() string {
	if e.device != "" {
		return e.device
	}
	return e.Getenv(deviceEnv)
}

// control returns the controls of the device to act on. A named device is not looked up: the
// server refuses one that is not the caller's, and the lookup would slow every command.
func (e *runtimeEnv) control(ctx context.Context) (*api.Control, error) {
	client, err := e.client()
	if err != nil {
		return nil, err
	}
	if id := e.chosenDevice(); id != "" {
		return client.Control(id), nil
	}
	device, err := findDevice(ctx, client, "")
	if err != nil {
		return nil, err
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
		return onlyRunning(devices)
	}
	for i := range devices {
		if devices[i].ID == id || devices[i].AllocationID == id {
			return &devices[i], nil
		}
	}
	return nil, withHint(fmt.Errorf("%w: %q", errNotYourDevice, id), hintListDevices)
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
	case len(devices) > 0:
		return nil, withHint(fmt.Errorf("%w that is running", errNoDevice), "run `mobilenext device list` to see what state they are in")
	default:
		return nil, errNoDevice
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
		Long: `List the devices you hold, including those still starting. Teammates' devices are not
listed; see ` + "`mobilenext session list --active`" + `.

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
	if len(items) == 0 && !env.wantsJSON() {
		env.notify("Nothing found.")
		return nil
	}
	rows := make([][]string, 0, len(items)+1)
	rows = append(rows, header)
	for i := range items {
		rows = append(rows, row(&items[i]))
	}
	return env.print(&api.Page[T]{Object: "list", Data: items}, rows)
}

func newDeviceGetCmd(env *runtimeEnv) *cobra.Command {
	return &cobra.Command{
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
}

// optionalArg takes at most one device id. An empty one is refused, not read as absent: it
// is what an unset shell variable looks like.
func optionalArg(cmd *cobra.Command, args []string) error {
	if len(args) > 1 {
		return usagef("unexpected argument %q; usage: %s", args[1], cmd.UseLine())
	}
	if len(args) == 1 && args[0] == "" {
		return usagef("the device id is empty")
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
	return &cobra.Command{
		Use:   "release [device-id]",
		Short: "Give a device back and stop paying for it",
		Long: `Give a device back and stop paying for it. It is wiped.

A device that is still starting is cancelled; name it by the id in ` + "`mobilenext device list`" + `.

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
			released, err := client.ReleaseDevice(cmd.Context(), id)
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
			file, err := env.storedFile(cmd.Context(), client, args[0])
			if err != nil {
				return err
			}
			env.notify("Installing " + file.Name + "...")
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
// that is not a path has to be a file id.
func (e *runtimeEnv) storedFile(ctx context.Context, client *api.Client, app string) (*api.File, error) {
	if _, err := os.Stat(app); err != nil && isUUID(app) {
		return client.GetFile(ctx, app)
	}
	return client.UploadFile(ctx, app, api.UploadOptions{OnTransfer: e.notifyUpload})
}

func (e *runtimeEnv) notifyUpload(size int64) {
	e.notify("Uploading " + formatSize(size) + "...")
}
