package cli

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"runtime"
	"strings"

	"github.com/spf13/cobra"

	"github.com/mobile-next/mobilenext-cli/internal/api"
	"github.com/mobile-next/mobilenext-cli/internal/auth"
)

// maxTokenBytes bounds what --with-token reads from stdin.
const maxTokenBytes = 4096

// errNoOrganization is a token the server knows, but would refuse for everything else.
var errNoOrganization = errors.New("this login has no organization it can act on; it may be suspended")

type loginFlags struct {
	device          bool
	withToken       bool
	insecureStorage bool
}

// loginStatus is the output of `auth login` and `auth status`.
type loginStatus struct {
	Host   string      `json:"host"`
	Source auth.Source `json:"source"`
	User   *api.Me     `json:"user"`
}

func newAuthCmd(env *runtimeEnv) *cobra.Command {
	cmd := &cobra.Command{Use: "auth", Short: "Log in and out, and see who you are"}
	addCommands(cmd, newAuthLoginCmd(env), newAuthLogoutCmd(env), newAuthStatusCmd(env), newAuthTokenCmd(env))
	return cmd
}

func newAuthLoginCmd(env *runtimeEnv) *cobra.Command {
	flags := &loginFlags{}
	cmd := &cobra.Command{
		Use:   "login",
		Short: "Log in to Mobile Next",
		Long: `Log in to Mobile Next.

Opens your browser, where you pick the organization this login acts on. To use
another organization, log in again. Without a browser (over SSH, in CI) it prints a
URL and a code to enter on any machine; that login acts on your first organization.

For CI, set MOBILENEXT_TOKEN to an API key instead of logging in.

The token is kept in the OS keyring. On a machine without one, --insecure-storage
keeps it in a plaintext file under ~/.config/mobilenext that only you can read, or
under AppData on Windows, where it is as private as that folder.`,
		Example: `  mobilenext auth login
  mobilenext auth login --device
  mobilenext auth login --with-token < key.txt`,
		Args: exactArgs(),
		RunE: func(cmd *cobra.Command, _ []string) error { return runLogin(cmd.Context(), env, flags) },
	}
	cmd.Flags().BoolVar(&flags.device, "device", false, "log in with a code instead of this machine's browser")
	cmd.Flags().BoolVar(&flags.withToken, "with-token", false, "read an API key or token from stdin")
	cmd.Flags().BoolVar(&flags.insecureStorage, "insecure-storage", false, "keep the token in a plaintext file instead of the OS keyring")
	return cmd
}

func runLogin(ctx context.Context, env *runtimeEnv, flags *loginFlags) error {
	if flags.device && flags.withToken {
		return usagef("--device and --with-token cannot be combined")
	}
	base, err := env.baseURL()
	if err != nil {
		return err
	}
	store, err := auth.NewStore(env.Getenv)
	if err != nil {
		return fmt.Errorf("open credentials: %w", err)
	}

	token, err := obtainToken(ctx, env, base, flags)
	if err != nil {
		return err
	}
	// Checked before it is saved, so a bad key never replaces a working login.
	status, err := describeLogin(ctx, env, base, token)
	if err != nil {
		return err
	}
	if status.User.Organization == "" {
		return errNoOrganization
	}
	status.Source = auth.SourceKeyring
	save := store.SaveToKeyring
	if flags.insecureStorage {
		status.Source = auth.SourceFile
		save = store.SaveToFile
	}
	if err := save(base.Host, token); err != nil {
		return fmt.Errorf("save the login: %w", err)
	}

	if env.Getenv(auth.TokenEnv) != "" {
		env.notify("Warning: " + auth.TokenEnv + " is set, and is used instead of this login.")
	}
	return env.print(status, [][]string{
		{fmt.Sprintf("Logged in as %s, acting on organization %s.", status.User.Email, describeOrganization(status.User))},
	})
}

func obtainToken(ctx context.Context, env *runtimeEnv, base *url.URL, flags *loginFlags) (string, error) {
	if flags.withToken {
		return readToken(env)
	}

	flow := &auth.Flow{Base: base, UserAgent: env.userAgent(), Notify: env.notify, OpenBrowser: auth.OpenBrowser}
	login := flow.Browser
	if flags.device || !auth.HasBrowser(runtime.GOOS, env.Getenv) {
		login = flow.Device
	}
	token, err := login(ctx)
	if err != nil {
		return "", fmt.Errorf("log in: %w", err)
	}
	return token, nil
}

func readToken(env *runtimeEnv) (string, error) {
	if env.InTerminal {
		return "", usagef("--with-token reads stdin: pipe the token in, so it does not show on screen")
	}
	line, err := bufio.NewReader(io.LimitReader(env.In, maxTokenBytes)).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", fmt.Errorf("read the token: %w", err)
	}
	token := strings.TrimSpace(line)
	if token == "" {
		return "", usagef("--with-token got an empty stdin")
	}
	return token, nil
}

// describeLogin asks the server who a token belongs to and which organization it acts on.
func describeLogin(ctx context.Context, env *runtimeEnv, base *url.URL, token string) (*loginStatus, error) {
	me, err := api.NewClient(base, token, env.userAgent()).GetMe(ctx)
	if err != nil {
		return nil, fmt.Errorf("check the login: %w", err)
	}
	return &loginStatus{Host: base.Host, User: me}, nil
}

// describeOrganization is the name of the organization with its id, or the id alone for one
// without a name.
func describeOrganization(me *api.Me) string {
	if me.OrganizationName == "" {
		return orDash(me.Organization)
	}
	return fmt.Sprintf("%s (%s)", me.OrganizationName, me.Organization)
}

func newAuthLogoutCmd(env *runtimeEnv) *cobra.Command {
	return &cobra.Command{
		Use:   "logout",
		Short: "End the stored login",
		Long: `End the stored login.

This revokes the token on the server, so no copy of it works any more, and deletes it from
this machine. If the server cannot be reached, the token is still deleted here, with a
warning: a copy then works until it expires.

An API key is only deleted from this machine. It works until you delete it in the web
console. A token in MOBILENEXT_TOKEN is left alone.

JSON: {"host","loggedOut","revoked"}. "revoked" is false when a token may still work.`,
		Args: exactArgs(),
		RunE: func(cmd *cobra.Command, _ []string) error { return runLogout(cmd.Context(), env) },
	}
}

func runLogout(ctx context.Context, env *runtimeEnv) error {
	base, err := env.baseURL()
	if err != nil {
		return err
	}
	store, err := auth.NewStore(env.Getenv)
	if err != nil {
		return fmt.Errorf("open credentials: %w", err)
	}

	// Revoked first: once it is deleted here, there is no token left to revoke.
	revoked := revokeLogins(ctx, env, base, store.Tokens(base.Host))
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("log out: %w", err)
	}
	err = store.Delete(base.Host)
	unchecked := errors.Is(err, auth.ErrKeyringUnchecked)
	if err != nil && !unchecked && !errors.Is(err, auth.ErrNotLoggedIn) {
		return fmt.Errorf("log out: %w", err)
	}
	loggedOut := !errors.Is(err, auth.ErrNotLoggedIn)
	if unchecked {
		env.notify("Warning: the OS keyring could not be checked. If you ever logged in with it on this machine, " +
			"log out again once it works.")
	}

	if env.Getenv(auth.TokenEnv) != "" {
		env.notify("Warning: " + auth.TokenEnv + " is still set, and is still used.")
	}
	message := "Logged out of " + base.Host + "."
	if !loggedOut {
		message = "There was no login for " + base.Host + "."
	}
	return env.print(map[string]any{"host": base.Host, "loggedOut": loggedOut, "revoked": revoked}, [][]string{{message}})
}

// revokeLogins ends the logins on the server, and reports whether there were any and all of
// them ended. A failure is only a warning, so a person can always log out of a machine.
func revokeLogins(ctx context.Context, env *runtimeEnv, base *url.URL, tokens []string) bool {
	flow := &auth.Flow{Base: base, UserAgent: env.userAgent()}
	revoked := len(tokens) > 0
	for _, token := range tokens {
		err := flow.Revoke(ctx, token)
		if err == nil {
			continue
		}
		revoked = false
		switch {
		case ctx.Err() != nil:
			return false
		case errors.Is(err, auth.ErrAPIKey):
			env.notify("Warning: this login was an API key. It works until you delete it in the web console.")
		default:
			env.notify(fmt.Sprintf("Warning: the login was not revoked, so a copy of its token works until it expires: %v", err))
		}
	}
	return revoked
}

func newAuthStatusCmd(env *runtimeEnv) *cobra.Command {
	return &cobra.Command{
		Use:     "status",
		Short:   "Show who is logged in, and the organization in use",
		Example: `  mobilenext auth status --jq .user.organization`,
		Args:    exactArgs(),
		RunE: func(cmd *cobra.Command, _ []string) error {
			base, credential, err := env.credential()
			if err != nil {
				return err
			}
			status, err := describeLogin(cmd.Context(), env, base, credential.Token)
			if err != nil {
				return err
			}
			status.Source = credential.Source

			return env.print(status, [][]string{
				{"Host", status.Host},
				{"User", status.User.Email},
				{"Organization", describeOrganization(status.User)},
				{"Token from", string(status.Source)},
			})
		},
	}
}

func newAuthTokenCmd(env *runtimeEnv) *cobra.Command {
	return &cobra.Command{
		Use:     "token",
		Short:   "Print the token in use",
		Long:    "Print the token in use, as plain text even when piped. Anyone who has it can act as you.",
		Example: `  curl -H "Authorization: Bearer $(mobilenext auth token)" https://app.mobilenext.ai/api/v1/me`,
		Args:    exactArgs(),
		RunE: func(_ *cobra.Command, _ []string) error {
			_, credential, err := env.credential()
			if err != nil {
				return err
			}
			if _, err := fmt.Fprintln(env.Out, credential.Token); err != nil {
				return fmt.Errorf("write output: %w", err)
			}
			return nil
		},
	}
}
