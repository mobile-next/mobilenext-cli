// Package cli is the mobilenext command tree.
package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"runtime"
	"time"

	"github.com/itchyny/gojq"
	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/mobile-next/mobilenext-cli/internal/api"
	"github.com/mobile-next/mobilenext-cli/internal/auth"
)

// apiURLEnv points the CLI at another server.
const apiURLEnv = "MOBILENEXT_API_URL"

// maxTypos is how far from a command a word can be and still suggest it.
const maxTypos = 2

// Streams is everything the CLI reads from and writes to outside the API.
type Streams struct {
	In  io.Reader
	Out io.Writer
	Err io.Writer
	// InTerminal, OutTerminal and ErrTerminal say which of them a person is looking at.
	InTerminal  bool
	OutTerminal bool
	ErrTerminal bool
	Getenv      func(string) string

	// pollInterval is the pause between checks on a device that is starting.
	pollInterval time.Duration
	// jobRoot and copyLimit, when set, replace defaultJobRoot and maxCopyBytes in tests.
	jobRoot   string
	copyLimit int64
	// releasesURL and program, when set, replace the download page and the path of this
	// program in tests.
	releasesURL string
	program     string
}

// jobFolder is the directory in the sandbox where commands keep their files.
func (s *Streams) jobFolder() string {
	if s.jobRoot != "" {
		return s.jobRoot
	}
	return defaultJobRoot
}

// maxCopy is the most bytes a file copied into or out of a sandbox can have.
func (s *Streams) maxCopy() int64 {
	if s.copyLimit != 0 {
		return s.copyLimit
	}
	return maxCopyBytes
}

// SystemStreams returns the process's own streams.
func SystemStreams() Streams {
	return Streams{
		In: os.Stdin, Out: os.Stdout, Err: os.Stderr,
		InTerminal:  isTerminal(os.Stdin),
		OutTerminal: isTerminal(os.Stdout),
		ErrTerminal: isTerminal(os.Stderr),
		Getenv:      os.Getenv,

		pollInterval: allocatePollInterval,
	}
}

func isTerminal(file *os.File) bool {
	return term.IsTerminal(int(file.Fd()))
}

// runtimeEnv is what every command shares.
type runtimeEnv struct {
	Streams

	version string
	json    bool
	jq      string
	// filter runs --jq.
	filter  func(value any) gojq.Iter
	device  string
	sandbox string
	// rawOut and rawErr pass on the output of a command in a sandbox, colors and all.
	rawOut io.Writer
	rawErr io.Writer
	// update gets the latest version, when this command checks for one.
	update chan string
}

// Run executes one command line and returns the process exit code.
func Run(ctx context.Context, streams Streams, version string, args []string) int {
	rawOut, rawErr := streams.Out, streams.Err
	if streams.OutTerminal {
		streams.Out = terminalWriter{streams.Out}
	}
	if streams.ErrTerminal {
		streams.Err = terminalWriter{streams.Err}
	}
	env := &runtimeEnv{Streams: streams, version: version, rawOut: rawOut, rawErr: rawErr}
	root := newRootCmd(env) //nolint:contextcheck // Commands get ctx from ExecuteContext below.
	root.SetArgs(args)
	root.SetIn(streams.In)
	root.SetOut(streams.Out)
	root.SetErr(streams.Err)

	cmd, err := root.ExecuteContextC(ctx)
	env.finishUpdateCheck(ctx)
	if err != nil {
		return env.reportError(ctx, cmd, err)
	}
	return exitOK
}

func newRootCmd(env *runtimeEnv) *cobra.Command {
	root := &cobra.Command{
		Use:   "mobilenext",
		Short: "The command line for the Mobile Next cloud",
		Long: `The command line for the Mobile Next cloud.

Output is a table in a terminal and JSON when piped. Errors go to stderr, in the
same format as the output: {"error":{"code","message","hint"}}, where hint says
what to do next. The error is the last line on stderr; a warning can come before it.
A few commands print text or bytes whatever the output is; their help says so.

` + "`mobilenext docs --full`" + ` prints the whole reference on one page.

Environment:
  MOBILENEXT_TOKEN    API key or token to use instead of the stored login
  MOBILENEXT_DEVICE   device to act on, instead of passing --device
  MOBILENEXT_SANDBOX  sandbox to act on, instead of passing --sandbox
  MOBILENEXT_API_URL  API to talk to (default ` + api.DefaultBaseURL + `).
                      MOBILENEXT_TOKEN is sent there, so only name a server you trust
  MOBILENEXT_NO_UPDATE_CHECK  set to 1 to not look for a newer version once a day

` + "`mobilenext help exit-codes`" + ` lists the exit codes.`,
		Example: `  mobilenext auth login
  mobilenext device allocate --platform android --app ./app-release.apk --launch
  mobilenext device snapshot
  mobilenext device io tap @e5
  mobilenext session list --active --jq '.data[].id'`,
		Version:       env.version,
		SilenceErrors: true,
		SilenceUsage:  true,
		PersistentPreRunE: func(cmd *cobra.Command, _ []string) error {
			if err := env.prepareJQ(cmd.Context()); err != nil {
				return err
			}
			env.startUpdateCheck(cmd.Context(), cmd)
			return nil
		},
	}
	root.SetFlagErrorFunc(func(_ *cobra.Command, err error) error { return &usageError{err: err} })
	root.PersistentFlags().BoolVar(&env.json, "json", false, "output JSON (the default when stdout is not a terminal)")
	root.PersistentFlags().StringVar(&env.jq, "jq", "", "filter the JSON output with a jq `expression`")

	addCommands(root, newAppCmd(env), newArtifactCmd(env), newAuthCmd(env), newBillingCmd(env),
		newDeviceCmd(env), newDocsCmd(env), newFileCmd(env), newSandboxCmd(env), newSessionCmd(env), newUpgradeCmd(env), newExitCodesTopic())
	return root
}

// addCommands makes parent a group: alone it prints help, and an unknown subcommand is an
// error. Cobra's own default prints help and exits 0 for a mistyped nested command.
func addCommands(parent *cobra.Command, children ...*cobra.Command) {
	parent.AddCommand(children...)
	parent.Args = cobra.ArbitraryArgs
	parent.SuggestionsMinimumDistance = maxTypos
	parent.RunE = func(cmd *cobra.Command, args []string) error {
		if len(args) == 0 {
			return cmd.Help()
		}
		err := usagef("unknown command %q for %q", args[0], cmd.CommandPath())
		if similar := cmd.SuggestionsFor(args[0]); len(similar) > 0 {
			return withHint(err, "did you mean `"+cmd.CommandPath()+" "+similar[0]+"`?")
		}
		return err
	}
}

// exactArgs is cobra.ExactArgs as a usage error that names what is missing.
func exactArgs(names ...string) cobra.PositionalArgs {
	return func(cmd *cobra.Command, args []string) error {
		if len(args) < len(names) {
			return usagef("missing argument <%s>; usage: %s", names[len(args)], cmd.UseLine())
		}
		if len(args) > len(names) {
			return usagef("unexpected argument %q; usage: %s", args[len(names)], cmd.UseLine())
		}
		return nil
	}
}

// idArg takes ids. They are checked here because an empty or odd one, such as an unset shell
// variable, would reach a different endpoint.
func idArg(names ...string) cobra.PositionalArgs {
	count := exactArgs(names...)
	return func(cmd *cobra.Command, args []string) error {
		if err := count(cmd, args); err != nil {
			return err
		}
		for i, arg := range args {
			if !isUUID(arg) {
				return usagef("%q is not a valid <%s>", arg, names[i])
			}
		}
		return nil
	}
}

func isUUID(text string) bool {
	return regexp.MustCompile(`^[0-9a-fA-F]{8}(-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12}$`).MatchString(text)
}

func (e *runtimeEnv) userAgent() string {
	return fmt.Sprintf("mobilenext-cli/%s (%s; %s)", e.version, runtime.GOOS, runtime.GOARCH)
}

func (e *runtimeEnv) baseURL() (*url.URL, error) {
	raw := e.Getenv(apiURLEnv)
	if raw == "" {
		raw = api.DefaultBaseURL
	}
	base, err := api.ParseBaseURL(raw)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", apiURLEnv, err)
	}
	return base, nil
}

// credential returns the server in use and the token for it.
func (e *runtimeEnv) credential() (*url.URL, auth.Credential, error) {
	base, err := e.baseURL()
	if err != nil {
		return nil, auth.Credential{}, err
	}
	// Before the store, which needs a home directory and a container may have none.
	if credential, found := auth.FromEnv(e.Getenv); found {
		return base, credential, nil
	}
	store, err := auth.NewStore(e.Getenv)
	if err != nil {
		return nil, auth.Credential{}, fmt.Errorf("open credentials: %w", err)
	}
	credential, err := store.Load(base.Host)
	if err != nil {
		return nil, auth.Credential{}, fmt.Errorf("load credentials: %w", err)
	}
	return base, credential, nil
}

// client returns an API client for the stored login.
func (e *runtimeEnv) client() (*api.Client, error) {
	base, credential, err := e.credential()
	if err != nil {
		return nil, err
	}
	return api.NewClient(base, credential.Token, e.userAgent()), nil
}

func isUnauthorized(err error) bool {
	var apiErr *api.Error
	return errors.As(err, &apiErr) && apiErr.Status == http.StatusUnauthorized
}
