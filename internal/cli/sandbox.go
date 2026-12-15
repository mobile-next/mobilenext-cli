package cli

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/mobile-next/mobilenext-cli/internal/api"
)

// sandboxEnv names the sandbox to act on when --sandbox does not.
const sandboxEnv = "MOBILENEXT_SANDBOX"

var (
	errNoSandbox       = errors.New("you have no sandbox")
	errNotYourSandbox  = errors.New("not a running sandbox of this organization")
	errNoSession       = errors.New("this sandbox belongs to a chat, not to a session; release it from the chat")
	errSandboxStarting = errors.New("the sandbox is still starting")
)

func newSandboxCmd(env *runtimeEnv) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "sandbox",
		Short: "Build apps on a Mac in the cloud",
		Long: `Build apps on a Mac in the cloud. A sandbox is a fresh Mac with Xcode, git and gh. git and gh
are signed in to the GitHub repositories your organization connected in the web console.

Commands act on --sandbox, else on $` + sandboxEnv + `, else on your only sandbox.

Release a sandbox when you are done. It also ends on its own after a few hours, and everything
on it is deleted, so copy out what you need.

Sandboxes are not open to every account yet.`,
		Example: `  mobilenext sandbox allocate
  mobilenext sandbox exec "gh repo clone acme/shop && cd shop && xcodebuild -scheme Shop build"
  mobilenext sandbox pull shop/build/Shop.ipa
  mobilenext sandbox release`,
	}
	addCommands(cmd, newSandboxAllocateCmd(env), newSandboxListCmd(env), newSandboxGetCmd(env),
		newSandboxReleaseCmd(env), newSandboxExecCmd(env), newSandboxPushCmd(env), newSandboxPullCmd(env))
	return cmd
}

func sandboxFlag(env *runtimeEnv, cmd *cobra.Command) {
	cmd.Flags().Var(&idValue{target: &env.sandbox}, "sandbox", "sandbox `id` (default $"+sandboxEnv+", or your only sandbox)")
}

func (e *runtimeEnv) chosenSandbox() string {
	if e.sandbox != "" {
		return e.sandbox
	}
	return e.Getenv(sandboxEnv)
}

// sandboxArg takes at most one sandbox id, as an argument or with --sandbox.
func sandboxArg(cmd *cobra.Command, args []string) error {
	if len(args) == 0 {
		return nil
	}
	if cmd.Flags().Changed("sandbox") {
		return usagef("name the sandbox once, as an argument or with --sandbox")
	}
	return idArg("sandbox-id")(cmd, args)
}

// shell returns the shell of the sandbox to act on. A named sandbox is not looked up: the
// server refuses one that is not the caller's.
func (e *runtimeEnv) shell(ctx context.Context, client *api.Client) (*api.Shell, error) {
	if id := e.chosenSandbox(); id != "" {
		if !isUUID(id) {
			return nil, usagef("%q is not a valid sandbox id", id)
		}
		return client.Shell(id), nil
	}
	sandbox, err := findSandbox(ctx, client, "")
	if err != nil {
		return nil, err
	}
	if sandbox.Status != api.SandboxStatusReady {
		return nil, errSandboxStarting
	}
	return client.Shell(sandbox.ID), nil
}

// findSandbox returns a sandbox of the organization by id. Without an id it returns the
// caller's only one, and never guesses between several.
func findSandbox(ctx context.Context, client *api.Client, id string) (*api.Sandbox, error) {
	sandboxes, err := client.ListSandboxes(ctx, id == "")
	if err != nil {
		return nil, err
	}
	if id != "" {
		for i := range sandboxes {
			if sandboxes[i].ID == id {
				return &sandboxes[i], nil
			}
		}
		return nil, fmt.Errorf("%w: %s", errNotYourSandbox, id)
	}
	switch len(sandboxes) {
	case 0:
		return nil, errNoSandbox
	case 1:
		return &sandboxes[0], nil
	default:
		labels := make([]string, len(sandboxes))
		for i := range sandboxes {
			labels[i] = "  " + sandboxes[i].ID + "  " + sandboxes[i].Status
		}
		return nil, withHint(
			usagef("you have several sandboxes:\n%s", strings.Join(labels, "\n")),
			"choose one with --sandbox, such as --sandbox "+sandboxes[0].ID,
		)
	}
}

func newSandboxListCmd(env *runtimeEnv) *cobra.Command {
	mine := false
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List the sandboxes of your organization",
		Long: `List the running and starting sandboxes of your organization. Commands only run on the ones
you allocated yourself.

JSON: {"object":"list","data":[{"id","status","os","image","session","user","userName","userEmail",
"createdAt"}]}. "session" is null for a sandbox that belongs to a chat. "user", "userName" and
"userEmail" are there when the server sends them.`,
		Example: `  mobilenext sandbox list --mine --jq '.data[].id'`,
		Args:    exactArgs(),
		RunE: func(cmd *cobra.Command, _ []string) error {
			client, err := env.client()
			if err != nil {
				return err
			}
			sandboxes, err := client.ListSandboxes(cmd.Context(), mine)
			if err != nil {
				return err
			}
			return printList(env, sandboxes, []string{"ID", "STATUS", "IMAGE", "USER", "CREATED"},
				func(sandbox *api.Sandbox) []string {
					return []string{
						sandbox.ID, sandbox.Status, sandbox.Image, sandboxUser(sandbox), formatTime(sandbox.CreatedAt),
					}
				})
		},
	}
	cmd.Flags().BoolVar(&mine, "mine", false, "only the ones you allocated")
	return cmd
}

func newSandboxGetCmd(env *runtimeEnv) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "get [sandbox-id]",
		Short: "Show one sandbox",
		Long: `Show one sandbox.

JSON: {"id","status","os","image","session","user","userName","userEmail","createdAt"}, as in
` + "`mobilenext sandbox list`.",
		Example: `  mobilenext sandbox get --jq .status`,
		Args:    sandboxArg,
		RunE: func(cmd *cobra.Command, args []string) error {
			client, err := env.client()
			if err != nil {
				return err
			}
			sandbox, err := findSandbox(cmd.Context(), client, env.sandboxID(args))
			if err != nil {
				return err
			}
			return env.print(sandbox, sandboxRows(sandbox))
		},
	}
	sandboxFlag(env, cmd)
	return cmd
}

func (e *runtimeEnv) sandboxID(args []string) string {
	if len(args) == 1 {
		return args[0]
	}
	return e.chosenSandbox()
}

func sandboxRows(sandbox *api.Sandbox) [][]string {
	return [][]string{
		{"ID", sandbox.ID},
		{"Status", sandbox.Status},
		{"Image", sandbox.Image},
		{"Session", orDash(string(sandbox.Session))},
		{"User", sandboxUser(sandbox)},
		{"Created", formatTime(sandbox.CreatedAt)},
	}
}

// sandboxUser prefers what a person recognises, like sessionUser.
func sandboxUser(sandbox *api.Sandbox) string {
	return orDash(cmp.Or(sandbox.UserEmail, string(sandbox.User)))
}

func newSandboxReleaseCmd(env *runtimeEnv) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "release [sandbox-id]",
		Short: "Delete a sandbox and everything on it",
		Long: `Delete a sandbox and everything on it. This cannot be undone. One that is still starting is
cancelled.

Any member of the organization can release any of its sandboxes; without an id, only your own
is considered.

JSON: {"id","released"}`,
		Example: `  mobilenext sandbox release`,
		Args:    sandboxArg,
		RunE: func(cmd *cobra.Command, args []string) error {
			client, err := env.client()
			if err != nil {
				return err
			}
			sandbox, err := findSandbox(cmd.Context(), client, env.sandboxID(args))
			if err != nil {
				return err
			}
			if sandbox.Session == "" {
				return errNoSession
			}
			if err := client.ReleaseSandbox(cmd.Context(), string(sandbox.Session), sandbox.ID); err != nil {
				return err
			}
			return env.print(map[string]any{"id": sandbox.ID, "released": true}, [][]string{{"Released " + sandbox.ID + "."}})
		},
	}
	sandboxFlag(env, cmd)
	return cmd
}
