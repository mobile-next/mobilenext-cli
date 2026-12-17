package cli

import (
	"strings"

	"github.com/spf13/cobra"

	"github.com/mobile-next/mobilenext-cli/internal/api"
)

const bundleIDArg = "bundle-id"

func newDeviceAppCmd(env *runtimeEnv) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "app",
		Short: "Launch and stop the apps on a device",
		Long: `Launch and stop the apps on a device. To add one, use ` + "`mobilenext device install`" + `.

This is about one device. For your stored builds, see ` + "`mobilenext app`" + `.`,
	}
	addCommands(cmd, newDeviceAppListCmd(env), newDeviceAppForegroundCmd(env), newDeviceAppLaunchCmd(env),
		newDeviceAppTerminateCmd(env), newDeviceAppUninstallCmd(env))
	deviceFlag(env, cmd)
	return cmd
}

func newDeviceAppListCmd(env *runtimeEnv) *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List the apps on the device",
		Long: `List the apps on the device.

JSON: {"object":"list","data":[{"bundleId","name","version","buildNumber"}]}`,
		Example: `  mobilenext device app list --json`,
		Args:    exactArgs(),
		RunE: func(cmd *cobra.Command, _ []string) error {
			control, err := env.control(cmd.Context())
			if err != nil {
				return err
			}
			apps, err := control.ListApps(cmd.Context())
			if err != nil {
				return err
			}
			return printList(env, apps, []string{"BUNDLE ID", "NAME", "VERSION"}, func(app *api.InstalledApp) []string {
				return []string{app.BundleID, orDash(app.Name), orDash(app.Version)}
			})
		},
	}
}

func newDeviceAppForegroundCmd(env *runtimeEnv) *cobra.Command {
	return &cobra.Command{
		Use:   "foreground",
		Short: "Show the app in front",
		Long: `Show the app in front.

JSON: {"bundleId","name","version","buildNumber","activity"}`,
		Args: exactArgs(),
		RunE: func(cmd *cobra.Command, _ []string) error {
			control, err := env.control(cmd.Context())
			if err != nil {
				return err
			}
			app, err := control.ForegroundApp(cmd.Context())
			if err != nil {
				return err
			}
			return env.print(app, [][]string{
				{"Bundle ID", app.BundleID},
				{"Name", orDash(app.Name)},
				{"Version", orDash(app.Version)},
				{"Activity", orDash(app.Activity)},
			})
		},
	}
}

func newDeviceAppLaunchCmd(env *runtimeEnv) *cobra.Command {
	opts, variables := api.LaunchOptions{}, []string{}
	cmd := &cobra.Command{
		Use:   "launch <bundle-id>",
		Short: "Launch an app",
		Example: `  mobilenext device app launch com.acme.shop
  mobilenext device app launch com.acme.shop --locale fr-FR --env API_URL=https://staging.acme.com`,
		Args: exactArgs(bundleIDArg),
		RunE: func(cmd *cobra.Command, args []string) error {
			opts.Env = make(map[string]string, len(variables))
			for _, variable := range variables {
				key, value, found := strings.Cut(variable, "=")
				if !found || key == "" {
					return usagef("--env %q must be KEY=VALUE", variable)
				}
				opts.Env[key] = value
			}
			return env.act(cmd.Context(), func(control *api.Control) (string, error) {
				return "Launched " + args[0] + ".", control.LaunchApp(cmd.Context(), args[0], opts)
			})
		},
	}
	cmd.Flags().StringArrayVar(&opts.Args, "arg", nil, "`argument` for the app; on Android key=value, sent as an intent extra")
	cmd.Flags().StringArrayVar(&variables, "env", nil, "environment variable `KEY=VALUE` (iOS only)")
	cmd.Flags().StringSliceVar(&opts.Locales, "locale", nil, "`locale` such as fr-FR")
	cmd.Flags().StringVar(&opts.Activity, "activity", "", "`activity` to open (Android only)")
	return cmd
}

func newDeviceAppTerminateCmd(env *runtimeEnv) *cobra.Command {
	return &cobra.Command{
		Use:     "terminate <bundle-id>",
		Short:   "Stop an app",
		Example: `  mobilenext device app terminate com.acme.shop`,
		Args:    exactArgs(bundleIDArg),
		RunE: func(cmd *cobra.Command, args []string) error {
			return env.act(cmd.Context(), func(control *api.Control) (string, error) {
				return "Stopped " + args[0] + ".", control.TerminateApp(cmd.Context(), args[0])
			})
		},
	}
}

func newDeviceAppUninstallCmd(env *runtimeEnv) *cobra.Command {
	return &cobra.Command{
		Use:     "uninstall <bundle-id>",
		Short:   "Remove an app and its data from the device",
		Example: `  mobilenext device app uninstall com.acme.shop`,
		Args:    exactArgs(bundleIDArg),
		RunE: func(cmd *cobra.Command, args []string) error {
			return env.act(cmd.Context(), func(control *api.Control) (string, error) {
				return "Uninstalled " + args[0] + ".", control.UninstallApp(cmd.Context(), args[0])
			})
		},
	}
}
