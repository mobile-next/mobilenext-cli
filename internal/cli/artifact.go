package cli

import (
	"context"
	"io"

	"github.com/spf13/cobra"

	"github.com/mobile-next/mobilenext-cli/internal/api"
)

const (
	sessionIDArg  = "session-id"
	artifactIDArg = "artifact-id"
)

func newArtifactCmd(env *runtimeEnv) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "artifact",
		Short: "Get the screenshots, videos, logs and reports of a session",
		Long: `Get the screenshots, videos, logs and reports kept from a session. They are deleted when they
expire, which depends on your plan.`,
	}
	addCommands(cmd, newArtifactListCmd(env), newArtifactGetCmd(env), newArtifactDownloadCmd(env), newArtifactDeleteCmd(env))
	return cmd
}

func newArtifactListCmd(env *runtimeEnv) *cobra.Command {
	paging, filter := &listFlags{}, api.ArtifactFilter{}
	cmd := &cobra.Command{
		Use:   "list <session-id>",
		Short: "List a session's artifacts",
		Long: `List a session's artifacts, newest first.

JSON: {"object":"list","data":[{"id","session","device","kind","name","size","expiresAt",...}],"nextCursor"}`,
		Example: `  mobilenext artifact list <session-id> --kind video
  mobilenext artifact list "$(mobilenext device get --jq .sessionId)"`,
		Args: idArg(sessionIDArg),
		RunE: func(cmd *cobra.Command, args []string) error {
			if filter.Allocation != "" && !isUUID(filter.Allocation) {
				return withHint(
					usagef("--allocation takes an allocation id, not a device serial"),
					"run `mobilenext session get <session-id>` and use the id of one of its devices",
				)
			}
			client, err := env.client()
			if err != nil {
				return err
			}
			fetch := func(ctx context.Context, page api.PageRequest) (*api.Page[api.Artifact], error) {
				return client.ListArtifacts(ctx, args[0], filter, page)
			}
			header := []string{"ID", "KIND", "NAME", "SIZE", "CREATED", "EXPIRES"}
			return runList(cmd.Context(), env, paging, fetch, header, func(artifact *api.Artifact) []string {
				return []string{
					artifact.ID, artifact.Kind, artifact.Name, formatSize(artifact.Size),
					formatTime(artifact.CreatedAt), formatTime(artifact.ExpiresAt),
				}
			})
		},
	}
	paging.register(cmd)
	// Not checked here: the server adds kinds over time.
	cmd.Flags().StringVar(&filter.Kind, "kind", "", "only this kind: `screenshot|report|log|video`")
	cmd.Flags().StringVar(&filter.Allocation, "allocation", "", "only artifacts of the device with this allocation `id`")
	return cmd
}

func newArtifactGetCmd(env *runtimeEnv) *cobra.Command {
	return &cobra.Command{
		Use:     "get <session-id> <artifact-id>",
		Short:   "Show one artifact",
		Example: `  mobilenext artifact get <session-id> <artifact-id>`,
		Args:    idArg(sessionIDArg, artifactIDArg),
		RunE: func(cmd *cobra.Command, args []string) error {
			client, err := env.client()
			if err != nil {
				return err
			}
			artifact, err := client.GetArtifact(cmd.Context(), args[0], args[1])
			if err != nil {
				return err
			}
			allocation := "-"
			if artifact.Device != nil {
				allocation = artifact.Device.ID
			}
			return env.print(artifact, [][]string{
				{"ID", artifact.ID},
				{"Kind", artifact.Kind},
				{"Name", artifact.Name},
				{"Type", artifact.ContentType},
				{"Size", formatSize(artifact.Size)},
				{"Allocation", allocation},
				{"Created", formatTime(artifact.CreatedAt)},
				{"Expires", formatTime(artifact.ExpiresAt)},
			})
		},
	}
}

func newArtifactDownloadCmd(env *runtimeEnv) *cobra.Command {
	flags := &downloadFlags{}
	cmd := &cobra.Command{
		Use:   "download <session-id> <artifact-id>",
		Short: "Download an artifact",
		Long: `Download an artifact. It is saved under its name in the current directory, unless --output
says otherwise. With --output - the bytes go to stdout, and nothing else does.

JSON: {"id","path","bytes"}`,
		Example: `  mobilenext artifact download <session-id> <artifact-id> -o run.mp4`,
		Args:    idArg(sessionIDArg, artifactIDArg),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := flags.checkOutput(env); err != nil {
				return err
			}
			client, err := env.client()
			if err != nil {
				return err
			}
			artifact, err := client.GetArtifact(cmd.Context(), args[0], args[1])
			if err != nil {
				return err
			}
			return flags.save(env, &download{
				id: artifact.ID, name: artifact.Name, size: artifact.Size,
				write: func(w io.Writer) error { return client.DownloadArtifact(cmd.Context(), args[0], artifact, w) },
			})
		},
	}
	flags.register(cmd)
	return cmd
}

func newArtifactDeleteCmd(env *runtimeEnv) *cobra.Command {
	yes := false
	cmd := &cobra.Command{
		Use:     "delete <session-id> <artifact-id>",
		Short:   "Delete an artifact now",
		Long:    "Delete an artifact now, for everyone in your organization. This cannot be undone.",
		Example: `  mobilenext artifact delete <session-id> <artifact-id> --yes`,
		Args:    idArg(sessionIDArg, artifactIDArg),
		RunE: func(cmd *cobra.Command, args []string) error {
			client, err := env.client()
			if err != nil {
				return err
			}
			if !yes {
				err := env.confirmDelete(cmd.Context(), func() (string, error) {
					artifact, err := client.GetArtifact(cmd.Context(), args[0], args[1])
					if err != nil {
						return "", err
					}
					return artifact.Kind + " " + artifact.Name, nil
				})
				if err != nil {
					return err
				}
			}
			if err := client.DeleteArtifact(cmd.Context(), args[0], args[1]); err != nil {
				return err
			}
			return env.print(map[string]any{"id": args[1], "deleted": true}, [][]string{{"Deleted " + args[1] + "."}})
		},
	}
	yesFlag(cmd, &yes)
	return cmd
}
