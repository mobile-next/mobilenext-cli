package cli

import (
	"context"
	"io"
	"time"

	"github.com/spf13/cobra"

	"github.com/mobile-next/mobilenext-cli/internal/api"
)

const (
	minExpiry = 10 * time.Minute
	maxExpiry = 90 * 24 * time.Hour

	nameFlag      = "name"
	expiresInFlag = "expires-in"
)

func newFileCmd(env *runtimeEnv) *cobra.Command {
	cmd := &cobra.Command{Use: "file", Short: "Upload and manage app builds (.apk and .ipa)"}
	addCommands(cmd, newFileUploadCmd(env), newFileListCmd(env), newFileGetCmd(env), newFileDownloadCmd(env),
		newFileUpdateCmd(env), newFileDeleteCmd(env), newFileUsageCmd(env))
	return cmd
}

func newFileUploadCmd(env *runtimeEnv) *cobra.Command {
	opts, build, expiresIn := api.UploadOptions{}, api.FileBuild{}, time.Duration(0)
	cmd := &cobra.Command{
		Use:   "upload <path>",
		Short: "Upload an app build",
		Long: `Upload an app build and wait until it is ready to install.

A build your organization already stores is not uploaded again: the stored file is
returned, with its original name and build details.

JSON: the file, as in ` + "`mobilenext file get`" + `.`,
		Example: `  mobilenext file upload ./app-release.apk
  mobilenext file upload ./Shop.ipa --branch main --commit 3dbd301 --expires-in 24h --jq .id`,
		Args: exactArgs("path"),
		RunE: func(cmd *cobra.Command, args []string) error {
			if cmd.Flags().Changed(expiresInFlag) {
				seconds, err := expirySeconds(expiresIn)
				if err != nil {
					return err
				}
				opts.ExpiresIn = seconds
			}
			if build != (api.FileBuild{}) {
				opts.Build = &build
			}
			opts.OnTransfer = env.notifyUpload

			client, err := env.client()
			if err != nil {
				return err
			}
			file, err := client.UploadFile(cmd.Context(), args[0], opts)
			if err != nil {
				return err
			}
			return env.print(file, fileRows(file))
		},
	}
	cmd.Flags().StringVar(&opts.Name, nameFlag, "", "display `name`")
	cmd.Flags().DurationVar(&expiresIn, expiresInFlag, 0, "delete after this long, 10m to 2160h (default 720h, 30 days)")
	cmd.Flags().StringVar(&build.Branch, "branch", "", "git `branch` the build came from")
	cmd.Flags().StringVar(&build.Commit, "commit", "", "git `commit` the build came from")
	cmd.Flags().StringVar(&build.CIRunURL, "ci-run-url", "", "https `URL` of the CI run that built it")
	return cmd
}

func expirySeconds(expiresIn time.Duration) (int64, error) {
	if expiresIn < minExpiry || expiresIn > maxExpiry {
		return 0, usagef("--%s must be from 10m to 2160h (90 days)", expiresInFlag)
	}
	return int64(expiresIn / time.Second), nil
}

func newFileListCmd(env *runtimeEnv) *cobra.Command {
	paging, filter := &listFlags{}, api.FileFilter{}
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List stored files",
		Long: `List your organization's stored files, newest first.

JSON: {"object":"list","data":[{"id","status","platform","bundleId","version","build",...}],"nextCursor"}`,
		Example: `  mobilenext file list --bundle-id com.acme.shop
  mobilenext file list --app <app-id> --branch main --limit 1 --jq '.data[0].id'`,
		Args: exactArgs(),
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := checkPlatform(filter.Platform); err != nil {
				return err
			}
			client, err := env.client()
			if err != nil {
				return err
			}
			fetch := func(ctx context.Context, page api.PageRequest) (*api.Page[api.File], error) {
				return client.ListFiles(ctx, filter, page)
			}
			header := []string{"ID", "NAME", "PLATFORM", "BUNDLE ID", "VERSION", "SIZE", "STATUS", "CREATED"}
			return runList(cmd.Context(), env, paging, fetch, header, func(file *api.File) []string {
				return []string{
					file.ID, file.Name, orDash(deref(file.Platform)), orDash(deref(file.BundleID)),
					versionLabel(file.Version, file.BuildNumber), formatSize(file.Filesize), file.Status, formatTime(file.CreatedAt),
				}
			})
		},
	}
	paging.register(cmd)
	platformFlag(cmd, &filter.Platform)
	cmd.Flags().StringVar(&filter.App, "app", "", "only files of this `app-id`")
	cmd.Flags().StringVar(&filter.BundleID, "bundle-id", "", "only this bundle `id`")
	cmd.Flags().StringVar(&filter.Branch, "branch", "", "only builds of this git `branch`")
	cmd.Flags().StringVar(&filter.Commit, "commit", "", "only builds of this git `commit`")
	cmd.Flags().StringVar(&filter.Status, "status", "",
		"only this status: `pendingUpload|processing|ready|failed` (default ready and processing)")
	cmd.Flags().StringVar(&filter.SHA256, "sha256", "", "only the file with this `hash`")
	cmd.Flags().StringVar(&filter.Search, "search", "", "only files whose name, filename or bundle id contains this `text`")
	return cmd
}

func newFileGetCmd(env *runtimeEnv) *cobra.Command {
	return &cobra.Command{
		Use:     "get <file-id>",
		Short:   "Show one file",
		Example: `  mobilenext file get 2f1c8e4a-1f2b-4a1e-9a2c-0b7f5d3e6a11`,
		Args:    idArg("file-id"),
		RunE: func(cmd *cobra.Command, args []string) error {
			client, err := env.client()
			if err != nil {
				return err
			}
			file, err := client.GetFile(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			return env.print(file, fileRows(file))
		},
	}
}

func newFileDownloadCmd(env *runtimeEnv) *cobra.Command {
	flags := &downloadFlags{}
	cmd := &cobra.Command{
		Use:   "download <file-id>",
		Short: "Download a file",
		Long: `Download a file and check it against its SHA-256.

It is saved under its original filename in the current directory, unless --output says
otherwise. With --output - the bytes go to stdout, and nothing else does.

JSON: {"id","path","bytes"}`,
		Example: `  mobilenext file download <file-id>
  mobilenext file download <file-id> --output build/app.apk --force`,
		Args: idArg("file-id"),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := flags.checkOutput(env); err != nil {
				return err
			}
			client, err := env.client()
			if err != nil {
				return err
			}
			file, err := client.GetFile(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			return flags.save(env, &download{
				id: file.ID, name: file.Filename, size: file.Filesize,
				write: func(w io.Writer) error { return client.DownloadFile(cmd.Context(), file, w) },
			})
		},
	}
	flags.register(cmd)
	return cmd
}

func newFileUpdateCmd(env *runtimeEnv) *cobra.Command {
	name, expiresIn := "", time.Duration(0)
	cmd := &cobra.Command{
		Use:   "update <file-id>",
		Short: "Change a file's name or expiry",
		Example: `  mobilenext file update <file-id> --name "Checkout fix"
  mobilenext file update <file-id> --expires-in 2160h`,
		Args: idArg("file-id"),
		RunE: func(cmd *cobra.Command, args []string) error {
			update := api.FileUpdate{}
			if cmd.Flags().Changed(nameFlag) {
				update.Name = &name
			}
			if cmd.Flags().Changed(expiresInFlag) {
				seconds, err := expirySeconds(expiresIn)
				if err != nil {
					return err
				}
				update.ExpiresIn = &seconds
			}
			if update == (api.FileUpdate{}) {
				return usagef("nothing to change: pass --%s or --%s", nameFlag, expiresInFlag)
			}
			client, err := env.client()
			if err != nil {
				return err
			}
			file, err := client.UpdateFile(cmd.Context(), args[0], update)
			if err != nil {
				return err
			}
			return env.print(file, fileRows(file))
		},
	}
	cmd.Flags().StringVar(&name, nameFlag, "", "display `name`; empty goes back to the filename")
	cmd.Flags().DurationVar(&expiresIn, expiresInFlag, 0, "delete this long from now, 10m to 2160h")
	return cmd
}

func newFileDeleteCmd(env *runtimeEnv) *cobra.Command {
	yes := false
	cmd := &cobra.Command{
		Use:     "delete <file-id>",
		Short:   "Delete a file now",
		Long:    "Delete a file now, for everyone in your organization. This cannot be undone.",
		Example: `  mobilenext file delete <file-id> --yes`,
		Args:    idArg("file-id"),
		RunE: func(cmd *cobra.Command, args []string) error {
			client, err := env.client()
			if err != nil {
				return err
			}
			if !yes {
				err := env.confirmDelete(cmd.Context(), func() (string, error) {
					file, err := client.GetFile(cmd.Context(), args[0])
					if err != nil {
						return "", err
					}
					return file.Name + ", " + versionLabel(file.Version, file.BuildNumber), nil
				})
				if err != nil {
					return err
				}
			}
			if err := client.DeleteFile(cmd.Context(), args[0]); err != nil {
				return err
			}
			return env.print(map[string]any{"id": args[0], "deleted": true}, [][]string{{"Deleted " + args[0] + "."}})
		},
	}
	yesFlag(cmd, &yes)
	return cmd
}

func newFileUsageCmd(env *runtimeEnv) *cobra.Command {
	return &cobra.Command{
		Use:     "usage",
		Short:   "Show how much storage your organization uses",
		Example: `  mobilenext file usage --jq .usedBytes`,
		Args:    exactArgs(),
		RunE: func(cmd *cobra.Command, _ []string) error {
			client, err := env.client()
			if err != nil {
				return err
			}
			usage, err := client.GetFileUsage(cmd.Context())
			if err != nil {
				return err
			}
			quota := "unlimited"
			if usage.QuotaBytes != nil {
				quota = formatSize(*usage.QuotaBytes)
			}
			return env.print(usage, [][]string{{"Used", formatSize(usage.UsedBytes)}, {"Quota", quota}})
		},
	}
}

func fileRows(file *api.File) [][]string {
	rows := [][]string{
		{"ID", file.ID},
		{"Name", file.Name},
		{"Status", file.Status},
		{"Platform", orDash(deref(file.Platform))},
		{"Bundle ID", orDash(deref(file.BundleID))},
		{"Version", versionLabel(file.Version, file.BuildNumber)},
		{"Size", formatSize(file.Filesize)},
		{"SHA-256", file.SHA256},
		{"App", orDash(deref(file.App))},
	}
	if file.FailureReason != nil {
		rows = append(rows, []string{"Failure", *file.FailureReason})
	}
	if file.Build != nil {
		rows = append(rows, []string{"Branch", orDash(file.Build.Branch)}, []string{"Commit", orDash(file.Build.Commit)})
	}
	return append(rows, []string{"Created", formatTime(file.CreatedAt)}, []string{"Expires", formatTime(file.ExpiresAt)})
}
