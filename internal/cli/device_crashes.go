package cli

import (
	"errors"

	"github.com/spf13/cobra"

	"github.com/mobile-next/mobilenext-cli/internal/api"
)

func newDeviceCrashesCmd(env *runtimeEnv) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "crashes",
		Short: "Read the crash reports on the device",
		Long: `Read the crash reports on the device: the apps that crashed, with their stack traces.

When an app closes on its own, list the crashes, then read one with get.`,
		Example: `  mobilenext device crashes list
  mobilenext device crashes get <crash-id>`,
	}
	addCommands(cmd, newDeviceCrashesListCmd(env), newDeviceCrashesGetCmd(env))
	deviceFlag(env, cmd)
	return cmd
}

func newDeviceCrashesListCmd(env *runtimeEnv) *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List the crash reports on the device",
		Long: `List the crash reports on the device, with the id that get takes.

JSON: {"object":"list","data":[{"id","process","timestamp"}]}`,
		Example: `  mobilenext device crashes list --json`,
		Args:    exactArgs(),
		RunE: func(cmd *cobra.Command, _ []string) error {
			control, err := env.control(cmd.Context())
			if err != nil {
				return err
			}
			crashes, err := control.ListCrashes(cmd.Context())
			if err != nil {
				return err
			}
			return printList(env, crashes, []string{"ID", "PROCESS", "TIME"}, func(crash *api.Crash) []string {
				return []string{crash.ID, orDash(crash.Process), orDash(crash.Timestamp)}
			})
		},
	}
}

func newDeviceCrashesGetCmd(env *runtimeEnv) *cobra.Command {
	return &cobra.Command{
		Use:   "get <crash-id>",
		Short: "Print one crash report, with its stack trace",
		Long: `Print one crash report, with its stack trace. Take the id from ` + "`mobilenext device crashes list`" + `.

The output is the report as text, even when piped.

JSON: {"id","content"}`,
		Example: `  mobilenext device crashes get <crash-id>`,
		Args:    exactArgs("crash-id"),
		RunE: func(cmd *cobra.Command, args []string) error {
			control, err := env.control(cmd.Context())
			if err != nil {
				return err
			}
			report, err := control.GetCrash(cmd.Context(), args[0])
			if errors.Is(err, api.ErrCrashNotFound) {
				// The list has to be of the same device, which may not be the only one.
				return withHint(err, "run `mobilenext device crashes list --device "+control.DeviceID()+"` to see the ids")
			}
			if err != nil {
				return err
			}
			if env.askedForJSON() {
				return env.print(report, nil)
			}
			return env.printText(report.Content)
		},
	}
}
