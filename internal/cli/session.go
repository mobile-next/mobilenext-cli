package cli

import (
	"context"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/mobile-next/mobilenext-cli/internal/api"
)

const maxSessionDays = 90

func newSessionCmd(env *runtimeEnv) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "session",
		Short: "See sessions and the devices in them",
		Long: `See sessions and the devices in them.

A session groups the devices, machines and chats of one piece of work.`,
	}
	addCommands(cmd, newSessionListCmd(env), newSessionGetCmd(env))
	return cmd
}

func newSessionListCmd(env *runtimeEnv) *cobra.Command {
	paging, filter := &listFlags{}, api.SessionFilter{}
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List your organization's sessions",
		Long: `List your organization's sessions, newest first.

JSON: {"object":"list","data":[{"id","title","userEmail","devices","instances","createdAt",...}],"nextCursor"}`,
		Example: `  mobilenext session list --mine --active
  mobilenext session list --days 7 --platform ios --all --json`,
		Args: exactArgs(),
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := checkPlatform(filter.Platform); err != nil {
				return err
			}
			if cmd.Flags().Changed("days") && (filter.Days < 1 || filter.Days > maxSessionDays) {
				return usagef("--days must be from 1 to %d", maxSessionDays)
			}
			client, err := env.client()
			if err != nil {
				return err
			}
			fetch := func(ctx context.Context, page api.PageRequest) (*api.Page[api.Session], error) {
				return client.ListSessions(ctx, filter, page)
			}
			header := []string{"ID", "CREATED", "USER", "DEVICES", "TITLE"}
			return runList(cmd.Context(), env, paging, fetch, header, func(session *api.Session) []string {
				return []string{
					session.ID, formatTime(session.CreatedAt), sessionUser(session),
					deviceSummary(session.Devices), orDash(deref(session.Title)),
				}
			})
		},
	}
	paging.register(cmd)
	platformFlag(cmd, &filter.Platform)
	cmd.Flags().BoolVar(&filter.Active, "active", false, "only sessions that still hold a device")
	cmd.Flags().BoolVar(&filter.Mine, "mine", false, "only sessions you started")
	cmd.Flags().IntVar(&filter.Days, "days", 0, "only sessions from the last `N` days, 1 to 90")
	return cmd
}

func newSessionGetCmd(env *runtimeEnv) *cobra.Command {
	return &cobra.Command{
		Use:     "get <session-id>",
		Short:   "Show one session with its devices and machines",
		Example: `  mobilenext session get 0b0c3c0e-8f0e-4c55-9d1c-8f2f7c1d2a3b --jq '.devices[].info.serial'`,
		Args:    idArg("session-id"),
		RunE: func(cmd *cobra.Command, args []string) error {
			client, err := env.client()
			if err != nil {
				return err
			}
			session, err := client.GetSession(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			return env.print(session, sessionRows(session))
		},
	}
}

func sessionRows(session *api.Session) [][]string {
	rows := slices.Grow([][]string{
		{"ID", session.ID},
		{"Title", orDash(deref(session.Title))},
		{"User", sessionUser(session)},
		{"Created", formatTime(session.CreatedAt)},
	}, len(session.Devices)+len(session.Instances))
	for i := range session.Devices {
		device := &session.Devices[i]
		rows = append(rows, []string{"Device", strings.Join([]string{
			deviceLabel(device), device.Status, "serial " + orDash(device.Info.Serial),
		}, ", ")})
	}
	for i := range session.Instances {
		instance := &session.Instances[i]
		rows = append(rows, []string{"Machine", strings.Join([]string{instance.Image, instance.Status, instance.ID}, ", ")})
	}
	return rows
}

// sessionUser prefers what a person recognises. Only listings carry the email.
func sessionUser(session *api.Session) string {
	if session.UserEmail != "" {
		return session.UserEmail
	}
	return session.User
}

func deviceLabel(device *api.SessionDevice) string {
	return strings.TrimSpace(device.Info.Name + " " + device.Info.Platform + " " + device.Info.OSVersion)
}

func deviceSummary(devices []api.SessionDevice) string {
	labels := make([]string, len(devices))
	for i := range devices {
		labels[i] = orDash(devices[i].Info.Name) + " (" + devices[i].Status + ")"
	}
	return orDash(strings.Join(labels, ", "))
}
