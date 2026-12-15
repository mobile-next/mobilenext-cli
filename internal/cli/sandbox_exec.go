package cli

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/mobile-next/mobilenext-cli/internal/api"
)

const (
	// maxCommandBytes keeps a command well under what macOS lets one take.
	maxCommandBytes = 256 << 10
	// outputChunk is how much of each stream one call brings back. In base64, both together
	// stay under the half megabyte at which the server cuts output.
	outputChunk = 128 << 10
	// pollTicks quarter-seconds is how long one call waits for output. The server allows 30
	// seconds for the whole call.
	pollTicks = 60
	// maxFailedPolls is how many calls in a row may fail before the CLI stops following a
	// command that is itself running on.
	maxFailedPolls = 5
	// retryPause is the wait before a failed call is made again.
	retryPause = 2 * time.Second
	// stopTimeout bounds stopping the command after Ctrl-C. Some Macs take one call at a time,
	// so the stop can have to wait for a call that is itself waiting for output.
	stopTimeout = 30 * time.Second
	// progressWait is the most a line for a person may hold up stopping a command.
	progressWait = 200 * time.Millisecond

	// defaultJobRoot is the directory in the sandbox where commands keep their files.
	defaultJobRoot = "/tmp"

	decodeBase64 = `/usr/bin/perl -MMIME::Base64 -0777 -ne 'print decode_base64($_)'`
)

var (
	errExecTimeout  = errors.New("the command took too long and was stopped")
	errStopUnsure   = errors.New("the command took too long, and could not be confirmed stopped; it may still be running in the sandbox")
	errScript       = errors.New("the sandbox did not answer as expected")
	errLostCommand  = errors.New("lost contact with the sandbox; the command may still be running there")
	errCommandSized = errors.New("the command is too long; push it as a script and run that")
	errWriteOutput  = errors.New("write output")
	errLostOutput   = errors.New("lost contact with the sandbox; the command ended, but not all of its output came back")
	errNotStarted   = errors.New("could not start the command in the sandbox; its disk may be full")
	errJobGone      = errors.New("the command's files in the sandbox are gone, with its output and exit code")
	errJobStarting  = errors.New("an earlier call that starts the command has not finished")
	errNoExitCode   = errors.New("the command ended without writing down its exit code; the sandbox's disk may be full")
)

// exitError ends the CLI with the exit code of a command that ran in a sandbox. The command
// has already said what went wrong.
type exitError int

func (e exitError) Error() string { return "exit code " + strconv.Itoa(int(e)) }

type execFlags struct {
	dir     string
	env     []string
	timeout time.Duration
}

func newSandboxExecCmd(env *runtimeEnv) *cobra.Command {
	flags := &execFlags{}
	cmd := &cobra.Command{
		Use:   "exec <command> [args]...",
		Short: "Run a command in a sandbox",
		Long: `Run a command in a sandbox, print its output as it comes, and exit with its exit code.

One argument is a bash command line, so pipes, && and $VARIABLES work in it. Several are a
program and its arguments, passed on exactly as they are. Flags of exec itself go before the
command.

It runs as long as it needs. Ctrl-C or --timeout stops it. It gets no input, and starts in the
home of the build user unless --cwd says otherwise. Each command is a new shell: cd and exports
do not carry over to the next one.

The output is the command's own, also when piped. With --json it comes at the end, as
{"exitCode","stdout","stderr"}.

An exit code can come from the command or from mobilenext itself. mobilenext always prints an
error with its own.`,
		Example: `  mobilenext sandbox exec "cd shop && xcodebuild -scheme Shop build | tail -20"
  mobilenext sandbox exec --cwd shop --env CI=1 -- npm run "build ios"
  mobilenext sandbox exec --timeout 20m ./build.sh`,
		Args: func(cmd *cobra.Command, args []string) error {
			if len(args) == 0 || args[0] == "" {
				return exactArgs("command")(cmd, nil)
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, args []string) error { return runExec(cmd.Context(), env, flags, args) },
	}
	sandboxFlag(env, cmd)
	// What follows the command belongs to it.
	cmd.Flags().SetInterspersed(false)
	cmd.Flags().StringVar(&flags.dir, "cwd", "", "`directory` in the sandbox to run in")
	cmd.Flags().StringArrayVar(&flags.env, "env", nil, "environment variable `KEY=VALUE`")
	cmd.Flags().DurationVar(&flags.timeout, "timeout", 0, "stop the command after this long (default: never)")
	return cmd
}

// script turns the flags and the command into bash.
func (f *execFlags) script(args []string) (string, error) {
	var script strings.Builder
	for _, variable := range f.env {
		key, value, found := strings.Cut(variable, "=")
		if !found || !regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`).MatchString(key) {
			return "", usagef("--env %q must be KEY=VALUE", variable)
		}
		// A variable can be read-only, such as UID.
		script.WriteString("export " + key + "=" + shellQuote(value) + " || exit 1\n")
	}
	if f.dir != "" {
		script.WriteString("cd -- " + remotePath(f.dir) + " || exit 1\n")
	}
	if len(args) == 1 {
		script.WriteString(args[0])
	} else {
		quoted := make([]string, len(args))
		for i, arg := range args {
			quoted[i] = shellQuote(arg)
		}
		script.WriteString(strings.Join(quoted, " "))
	}
	script.WriteString("\n")
	if script.Len() > maxCommandBytes {
		return "", usagef("%w", errCommandSized)
	}
	return script.String(), nil
}

func shellQuote(text string) string {
	return "'" + strings.ReplaceAll(text, "'", `'\''`) + "'"
}

// remotePath quotes a path in the sandbox, and lets ~ mean the home directory there.
func remotePath(path string) string {
	if path == "~" {
		return `"$HOME"`
	}
	if rest, inHome := strings.CutPrefix(path, "~/"); inHome {
		return `"$HOME"/` + shellQuote(rest)
	}
	if strings.HasPrefix(path, "-") {
		path = "./" + path
	}
	return shellQuote(path)
}

type execResult struct {
	ExitCode int    `json:"exitCode"`
	Stdout   string `json:"stdout"`
	Stderr   string `json:"stderr"`
}

func runExec(ctx context.Context, env *runtimeEnv, flags *execFlags, args []string) error {
	if flags.timeout < 0 {
		return usagef("--timeout cannot be negative")
	}
	script, err := flags.script(args)
	if err != nil {
		return err
	}
	client, err := env.client()
	if err != nil {
		return err
	}
	shell, err := env.shell(ctx, client)
	if err != nil {
		return err
	}

	// A reader that went away, as head does, makes writing fail instead of ending the CLI on
	// the spot, so that the command is stopped too.
	broken := make(chan os.Signal, 1)
	signal.Notify(broken, syscall.SIGPIPE)
	defer signal.Stop(broken)

	// The command's own output is passed on untouched, colors included.
	job := &job{env: env, shell: shell, id: rand.Text(), stdout: env.rawOut, stderr: env.rawErr}
	var stdout, stderr bytes.Buffer
	if env.askedForJSON() {
		job.stdout, job.stderr = &stdout, &stderr
	}
	exitCode, err := job.run(ctx, script, flags.timeout)
	if err != nil {
		return err
	}
	if env.askedForJSON() {
		result := execResult{ExitCode: exitCode, Stdout: stdout.String(), Stderr: stderr.String()}
		if err := env.print(result, nil); err != nil {
			return err
		}
	}
	if exitCode != 0 {
		return exitError(exitCode)
	}
	return nil
}

// job is a command running in a sandbox. The server waits 30 seconds for a call, and a build
// takes longer, so the command runs in the background there and writes to files, and short
// calls fetch what it wrote. Every call can be repeated: one that starts a job that exists
// only looks at it.
type job struct {
	env    *runtimeEnv
	shell  *api.Shell
	id     string
	stdout io.Writer
	stderr io.Writer

	outRead int64
	errRead int64
	// finished is set once the exit code is known: what is left is reading the output.
	finished bool
	// pending is a write of output that was given up on, and may still end.
	pending *pendingWrite
	// mayHaveStarted is set when a call that starts the command got no answer: it may have.
	mayHaveStarted bool
	// errMidLine is set while what went to stderr does not end a line.
	errMidLine bool
}

// jobState is what one call finds.
type jobState struct {
	// exit is empty while the command runs.
	exit string
	out  []byte
	err  []byte
}

func (j *job) run(ctx context.Context, script string, timeout time.Duration) (int, error) {
	running := ctx
	if timeout > 0 {
		limited, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		running = limited
	}

	exitCode, err := j.follow(running, ctx, j.startScript(script))
	// A command can end just as its time is up, while a call waits for output or a write.
	if err != nil && running.Err() != nil && ctx.Err() == nil && !j.finished && j.endedWithin(ctx, timeout) {
		if err = j.finishPending(ctx); err == nil {
			exitCode, err = j.follow(ctx, ctx, "")
		}
	}
	if err == nil {
		j.cleanUp(ctx)
		return exitCode, nil
	}
	// The sandbox comes first: writing to stderr can wait on a reader that does not read.
	unsure, err := j.settle(ctx, running, timeout, err)
	// The CLI's own words start on a line of their own.
	if j.errMidLine {
		wait, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer cancel()
		_ = write(wait, j.stderr, []byte("\n"))
	}
	if unsure {
		j.env.notify("Warning: could not confirm that the command was stopped in the sandbox.")
	}
	return 0, err
}

// settle deals with a command that the CLI stopped following because of err: it removes the
// files of one that ended, and stops one that would run on without anyone listening. It
// returns whether a stop could not be confirmed, and the error to report.
func (j *job) settle(ctx, running context.Context, timeout time.Duration, err error) (bool, error) {
	switch {
	case j.finished:
		j.cleanUp(ctx)
		return false, err
	case running.Err() == nil && !errors.Is(err, errWriteOutput):
		return false, err
	}
	stopped := j.stop(ctx)
	switch {
	case running.Err() == nil || ctx.Err() != nil:
		return !stopped, err
	case !stopped:
		return false, fmt.Errorf("%w (%s)", errStopUnsure, timeout)
	default:
		return false, fmt.Errorf("%w (%s)", errExecTimeout, timeout)
	}
}

// follow starts the command with start, if not empty, and passes on its output until it ends.
// running limits the command, and parent only the reading of what is left once it ended.
func (j *job) follow(running, parent context.Context, start string) (int, error) {
	ctx := running
	for failed := 0; ; {
		state, err := j.look(ctx, start)
		if err != nil {
			j.noteFailure(start, err)
			if failed++; failed >= maxFailedPolls || !j.worthRepeating(ctx, start, err) {
				return 0, j.explain(ctx, start, err)
			}
			if err := sleep(ctx, min(retryPause, j.env.pollInterval)); err != nil {
				return 0, err
			}
			continue
		}
		failed, start = 0, ""

		// Once the command ended, its timeout no longer applies, also to passing on output.
		if state.exit != "" {
			j.finished, ctx = true, parent
		}
		if err := j.pass(ctx, state); err != nil {
			return 0, err
		}
		// A full chunk means there may be more to fetch.
		if state.exit != "" && len(state.out) < outputChunk && len(state.err) < outputChunk {
			exitCode, err := strconv.Atoi(state.exit)
			if err != nil {
				return 0, fmt.Errorf("%w: exit code %q", errScript, state.exit)
			}
			return exitCode, nil
		}
	}
}

// noteFailure remembers a call that may have started the command without saying so.
func (j *job) noteFailure(start string, err error) {
	j.mayHaveStarted = j.mayHaveStarted || start != "" && isTransient(err)
}

// worthRepeating reports whether a failed look may work the next time. Until the command has
// started (start is not empty) a refusal is the answer. What the sandbox says about the job
// itself it would say again.
func (j *job) worthRepeating(ctx context.Context, start string, err error) bool {
	if errors.Is(err, errNotStarted) || errors.Is(err, errJobGone) || errors.Is(err, errNoExitCode) {
		return false
	}
	return ctx.Err() == nil && (start == "" || isTransient(err))
}

func (j *job) explain(ctx context.Context, start string, err error) error {
	switch _, refused := errors.AsType[*api.Error](err); {
	case ctx.Err() != nil, errors.Is(err, errNotStarted), errors.Is(err, errJobGone), errors.Is(err, errNoExitCode):
		return err
	case start != "" && refused && !isTransient(err) && !j.mayHaveStarted:
		// The server does not say why it refuses a sandbox that is not the caller's. A refusal
		// that says more, such as an expired token, keeps its own hint.
		if apiErr, _ := errors.AsType[*api.Error](err); j.env.classifyAPI(apiErr).hint != "" {
			return err
		}
		return withHint(err, hintListSandboxes)
	case j.finished:
		return fmt.Errorf("%w: %v", errLostOutput, err) //nolint:errorlint // As below.
	default:
		// Not %w: an API error inside would be reported instead, without the warning that
		// the command may still run.
		return fmt.Errorf("%w: %v", errLostCommand, err) //nolint:errorlint // See above.
	}
}

// pass passes on output. What was read only counts once it was written, so a write given up
// on is fetched again, or finished by finishPending.
func (j *job) pass(ctx context.Context, state *jobState) error {
	if err := j.deliver(ctx, j.stdout, state.out, &j.outRead); err != nil {
		return err
	}
	if len(state.err) > 0 {
		j.errMidLine = state.err[len(state.err)-1] != '\n'
	}
	return j.deliver(ctx, j.stderr, state.err, &j.errRead)
}

// pendingWrite is a write that pass gave up waiting for.
type pendingWrite struct {
	done   chan error
	size   int64
	offset *int64
}

func (j *job) deliver(ctx context.Context, w io.Writer, data []byte, offset *int64) error {
	if len(data) == 0 {
		return nil
	}
	done := make(chan error, 1)
	go func() {
		_, err := w.Write(data)
		done <- err
	}()
	j.pending = &pendingWrite{done: done, size: int64(len(data)), offset: offset}
	return j.finishPending(ctx)
}

// finishPending waits for the last write to end, unless ctx ends first: a reader that does
// not read must not keep a timeout or Ctrl-C from stopping the command.
func (j *job) finishPending(ctx context.Context) error {
	if j.pending == nil {
		return nil
	}
	select {
	case err := <-j.pending.done:
		pending := j.pending
		j.pending = nil
		if err != nil {
			return fmt.Errorf("%w: %w", errWriteOutput, err)
		}
		*pending.offset += pending.size
		return nil
	case <-ctx.Done():
		return ctx.Err() //nolint:wrapcheck // As any other wait for ctx.
	}
}

// write gives up on a reader that does not read when ctx ends. The write itself is left behind.
func write(ctx context.Context, w io.Writer, data []byte) error {
	done := make(chan error, 1)
	go func() {
		_, err := w.Write(data)
		done <- err
	}()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return ctx.Err() //nolint:wrapcheck // As any other wait for ctx.
	}
}

func (j *job) dir() string { return j.env.jobFolder() + "/mobilenext-exec-" + j.id }

// startScript starts the command, unless an earlier call with the same id did. The pid file is
// written last, and the command waits for it, so a job without one never ran: a full disk or
// an unwritable /tmp leaves nothing, and look reports that. A folder without one is a start
// that an earlier call, whose answer was lost, has not finished: this call waits for it a while.
//
// The command gets a process group of its own (set -m), so that all of it can be stopped. It
// runs in a bash of its own, the one of the call, so $$ is its own and the variables here are
// not, and it has the PATH that the server sets up for the call.
func (j *job) startScript(script string) string {
	encoded := base64.StdEncoding.EncodeToString([]byte(script))
	written := `[ "$(wc -c < "$d/cmd")" -eq ` + strconv.Itoa(len(script)) + ` ]`
	return `if mkdir -m 700 "$d" 2>/dev/null; then
if printf %s '` + encoded + `' | ` + decodeBase64 + ` > "$d/cmd" && ` + written + ` && : > "$d/out" && : > "$d/err"; then
set -m
( set +m; trap '' HUP; i=0
until [ -f "$d/pid" ]; do i=$((i+1)); [ $i -le 500 ] || exit 1; sleep 0.01; done
"${BASH:-bash}" "$d/cmd"; echo $? > "$d/exit.new" && mv "$d/exit.new" "$d/exit" ) > "$d/out" 2> "$d/err" < /dev/null &
p=$!
set +m
{ echo $p > "$d/pid.new" && mv "$d/pid.new" "$d/pid"; } 2>/dev/null || kill -KILL -- -$p 2>/dev/null
fi
[ -f "$d/pid" ] || rm -rf "$d"
else
i=0; while [ -d "$d" ] && [ ! -f "$d/pid" ] && [ $i -lt 100 ]; do sleep 0.05; i=$((i+1)); done
fi
[ -d "$d" ] && [ ! -f "$d/pid" ] && { reply starting "" "" ""; exit 0; }
`
}

// look waits a while for something new, and returns it. The exit code is read before the
// output, so output written in between is not mistaken for all of it.
//
// A job whose files are not all there never started, or was removed. One whose process is gone
// without an exit code could not write it down. Neither is worth waiting for.
func (j *job) look(ctx context.Context, start string) (*jobState, error) {
	script := fmt.Sprintf(`d=%s
%sif [ ! -f "$d/pid" ] || [ ! -f "$d/out" ] || [ ! -f "$d/err" ]; then reply nofiles "" "" ""; exit 0; fi
o=%d; e=%d; i=0
while [ $i -lt %d ] && [ ! -f "$d/exit" ] && [ $(wc -c < "$d/out") -le $o ] && [ $(wc -c < "$d/err") -le $e ]; do
sleep 0.25; i=$((i+1))
done
x=$(cat "$d/exit" 2>/dev/null)
if [ -z "$x" ] && ! kill -0 "$(cat "$d/pid")" 2>/dev/null; then
x=$(cat "$d/exit" 2>/dev/null)
[ -n "$x" ] || { reply noexit "" "" ""; exit 0; }
fi
part() { /usr/bin/perl -MMIME::Base64 -e 'my ($f, $data); open($f, "<", $ARGV[0]) or exit 1;
seek($f, $ARGV[1], 0) or exit 1; defined(read($f, $data, $ARGV[2])) or exit 1; print encode_base64($data, "")' "$1" "$2" %d; }
po=$(part "$d/out" $o) && pe=$(part "$d/err" $e) || { reply unreadable "$x" "" ""; exit 0; }
reply ok "$x" "$po" "$pe"
`, shellQuote(j.dir()), start, j.outRead, j.errRead, pollTicks, outputChunk)

	const fields = 4
	reply, err := runScript(ctx, j.shell, script, fields)
	if err != nil {
		return nil, err
	}
	switch {
	case reply[0] == "nofiles" && start != "":
		return nil, errNotStarted
	case reply[0] == "nofiles":
		return nil, errJobGone
	case reply[0] == "noexit":
		// Nothing of the command is left to wait for, so its files can go.
		j.finished = true
		return nil, errNoExitCode
	case reply[0] == "starting":
		return nil, errJobStarting
	case reply[0] == "unreadable":
		// Its exit code says whether the command ended, and so whether to remove its files.
		j.finished = j.finished || reply[1] != ""
		return nil, fmt.Errorf("%w: could not read the command's output there", errScript)
	case reply[0] != "ok":
		return nil, fmt.Errorf("%w: %q", errScript, reply[0])
	}
	state := &jobState{exit: reply[1]}
	var outErr, errErr error
	state.out, outErr = base64.StdEncoding.DecodeString(reply[2])
	state.err, errErr = base64.StdEncoding.DecodeString(reply[3])
	if err := errors.Join(outErr, errErr); err != nil {
		return nil, fmt.Errorf("%w: %w", errScript, err)
	}
	return state, nil
}

// stop interrupts the command, as Ctrl-C would, and kills what is left of it after 2 seconds.
// Noting an exit code ends a call that still waits for output. Once nothing of the command is
// left, its files go, and stop reports success.
func (j *job) stop(ctx context.Context) bool {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), stopTimeout)
	defer cancel()

	// A terminal can be stuck too, as with Ctrl-S: the stop does not wait for it.
	if j.env.ErrTerminal {
		wait, cancel := context.WithTimeout(ctx, progressWait)
		_ = write(wait, j.env.Err, []byte("Stopping the command...\n"))
		cancel()
	}
	_, err := runScript(ctx, j.shell, `d=`+shellQuote(j.dir())+`
p=$(cat "$d/pid") || exit 1
kill -INT -- -$p 2>/dev/null
i=0; while [ $i -lt 20 ] && kill -0 -- -$p 2>/dev/null; do sleep 0.1; i=$((i+1)); done
kill -KILL -- -$p 2>/dev/null
[ -f "$d/exit" ] || echo 130 > "$d/exit"
i=0; while [ $i -lt 20 ] && kill -0 -- -$p 2>/dev/null; do sleep 0.1; i=$((i+1)); done
kill -0 -- -$p 2>/dev/null && exit 1
rm -rf -- "$d"/*
reply stopped
`, 1)
	return err == nil
}

// endedWithin reports whether the command ended on its own within timeout. The sandbox's own
// clock times it, from writing it down to writing down its exit code, as a sandbox that takes
// one call at a time can answer this one long after the command ended.
func (j *job) endedWithin(ctx context.Context, timeout time.Duration) bool {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), stopTimeout)
	defer cancel()
	reply, err := runScript(ctx, j.shell, `d=`+shellQuote(j.dir())+`
t=$(/usr/bin/perl -MTime::HiRes=stat -e 'my @c = stat($ARGV[0]) or exit 1; my @x = stat($ARGV[1]) or exit 1;
print int(($x[9] - $c[9]) * 1000)' "$d/cmd" "$d/exit") || t=-1
reply "$t"
`, 1)
	if err != nil {
		return false
	}
	took, err := strconv.ParseInt(reply[0], 10, 64)
	return err == nil && took >= 0 && time.Duration(took)*time.Millisecond <= timeout
}

// cleanUp removes the files of a command whose output has all been read: they hold its
// output, and the values of --env. The empty folder stays, so that a call to start it that
// arrives late finds it there and does not run the command again. Whatever is left is in the
// way of nothing, so a failure is not worth a word.
func (j *job) cleanUp(ctx context.Context) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), stopTimeout)
	defer cancel()
	_, _ = j.shell.Run(ctx, "rm -rf -- "+shellQuote(j.dir())+"/*")
}

// runScript runs a short script that ends with reply, a function that sends back values. They
// are found by a mark made for this call: a login shell can print lines of its own.
func runScript(ctx context.Context, shell *api.Shell, script string, fields int) ([]string, error) {
	mark := rand.Text()
	result, err := shell.Run(ctx, `reply() { printf '\n%s' `+mark+`; for f in "$@"; do printf ':%s' "$f"; done; echo; }
`+script)
	if err != nil {
		return nil, err
	}
	_, line, found := strings.Cut(result.Stdout, "\n"+mark+":")
	line, _, whole := strings.Cut(line, "\n")
	values := strings.Split(line, ":")
	if !found || !whole || len(values) != fields {
		return nil, fmt.Errorf("%w (exit code %d): %s", errScript, result.ExitCode, strings.TrimSpace(result.Stderr))
	}
	return values, nil
}
