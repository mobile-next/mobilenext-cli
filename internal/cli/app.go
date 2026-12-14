package cli

import (
	"context"
	"strconv"

	"github.com/spf13/cobra"

	"github.com/mobile-next/mobilenext-cli/internal/api"
)

func newAppCmd(env *runtimeEnv) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "app",
		Short: "See the apps your stored files belong to",
		Long: `See the apps your stored files belong to.

An app is created by the server when you upload the first file with its platform and
bundle id. To add a build, use ` + "`mobilenext file upload`" + `.`,
	}
	addCommands(cmd, newAppListCmd(env), newAppGetCmd(env))
	return cmd
}

func newAppListCmd(env *runtimeEnv) *cobra.Command {
	paging, filter := &listFlags{}, api.AppFilter{}
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List apps that have a ready file",
		Long: `List apps that have a ready file, newest first.

JSON: {"object":"list","data":[{"id","platform","bundleId","name","fileCount","latestFile",...}],"nextCursor"}`,
		Example: `  mobilenext app list --platform ios
  mobilenext app list --search shop --jq '.data[].latestFile.id'`,
		Args: exactArgs(),
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := checkPlatform(filter.Platform); err != nil {
				return err
			}
			client, err := env.client()
			if err != nil {
				return err
			}
			fetch := func(ctx context.Context, page api.PageRequest) (*api.Page[api.App], error) {
				return client.ListApps(ctx, filter, page)
			}
			header := []string{"ID", "PLATFORM", "BUNDLE ID", "NAME", "FILES", "LATEST", "UPDATED"}
			return runList(cmd.Context(), env, paging, fetch, header, func(app *api.App) []string {
				return []string{
					app.ID, app.Platform, app.BundleID, orDash(deref(app.Name)),
					strconv.Itoa(app.FileCount), latestVersion(app.LatestFile), formatTime(app.UpdatedAt),
				}
			})
		},
	}
	paging.register(cmd)
	platformFlag(cmd, &filter.Platform)
	cmd.Flags().StringVar(&filter.Search, "search", "", "only apps whose name or bundle id contains this `text`")
	return cmd
}

func newAppGetCmd(env *runtimeEnv) *cobra.Command {
	return &cobra.Command{
		Use:     "get <app-id>",
		Short:   "Show one app",
		Example: `  mobilenext app get 7d2a90c1-5b0e-4f7a-8c11-2e9f0a4b6d33`,
		Args:    idArg("app-id"),
		RunE: func(cmd *cobra.Command, args []string) error {
			client, err := env.client()
			if err != nil {
				return err
			}
			app, err := client.GetApp(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			rows := [][]string{
				{"ID", app.ID},
				{"Platform", app.Platform},
				{"Bundle ID", app.BundleID},
				{"Name", orDash(deref(app.Name))},
				{"Files", strconv.Itoa(app.FileCount)},
				{"Latest version", latestVersion(app.LatestFile)},
			}
			if app.LatestFile != nil {
				rows = append(rows, []string{"Latest file", app.LatestFile.ID})
			}
			return env.print(app, append(rows, []string{"Created", formatTime(app.CreatedAt)}, []string{"Updated", formatTime(app.UpdatedAt)}))
		},
	}
}

func latestVersion(file *api.LatestFile) string {
	if file == nil {
		return "-"
	}
	return versionLabel(file.Version, file.BuildNumber)
}

// versionLabel is "4.2.0 (4201)", or as much of it as is known.
func versionLabel(version, build *string) string {
	label := orDash(deref(version))
	if build != nil {
		label += " (" + *build + ")"
	}
	return label
}
