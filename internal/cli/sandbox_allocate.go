package cli

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/spf13/cobra"

	"github.com/mobile-next/mobilenext-cli/internal/api"
)

const (
	// sandboxPollInterval is shorter than a device's: most Macs are ready in a few seconds.
	sandboxPollInterval = 2 * time.Second
	noSandboxFree       = "no_sandbox_available"
)

var (
	errSandboxTimeout = errors.New("no sandbox was ready in time")
	errSandboxFailed  = errors.New("the sandbox failed to start")
)

type sandboxAllocateFlags struct {
	session string
	noWait  bool
	timeout time.Duration
}

func newSandboxAllocateCmd(env *runtimeEnv) *cobra.Command {
	flags := &sandboxAllocateFlags{}
	cmd := &cobra.Command{
		Use:   "allocate",
		Short: "Get a Mac",
		Long: `Get a Mac, and wait until it takes commands. Most are ready within seconds, and some take up
to a minute. When none is free it waits in line.

Ctrl-C, or running out of --timeout, gives back a sandbox that is still starting.

JSON: {"id","status","os","image","session","user","createdAt"}. "user" is null when the server does
not send it.`,
		Example: `  mobilenext sandbox allocate
  export ` + sandboxEnv + `=$(mobilenext sandbox allocate --jq .id)`,
		Args: exactArgs(),
		RunE: func(cmd *cobra.Command, _ []string) error { return runSandboxAllocate(cmd.Context(), env, flags) },
	}
	cmd.Flags().StringVar(&flags.session, "session", "", "add the sandbox to this session `id`, such as the one of your device")
	cmd.Flags().BoolVar(&flags.noWait, "no-wait", false, "do not wait in line, or for the sandbox to start")
	cmd.Flags().DurationVar(&flags.timeout, "timeout", defaultAllocateTimeout, "give up after this long, at most 1h")
	return cmd
}

func runSandboxAllocate(ctx context.Context, env *runtimeEnv, flags *sandboxAllocateFlags) error {
	if flags.session != "" && !isUUID(flags.session) {
		return usagef("%q is not a valid --session id", flags.session)
	}
	if flags.timeout <= 0 || flags.timeout > maxQueueWait {
		return usagef("--timeout must be at most 1h")
	}
	client, err := env.client()
	if err != nil {
		return err
	}

	attempt := &sandboxAllocation{env: env, client: client, sessionID: flags.session, noWait: flags.noWait}
	if attempt.sessionID == "" {
		session, err := client.CreateSession(ctx)
		if err != nil {
			return fmt.Errorf("create a session: %w", err)
		}
		attempt.sessionID, attempt.newSession = session.ID, true
	}
	sandbox, err := attempt.run(ctx, flags.timeout)
	if err != nil {
		return err
	}
	return env.print(sandbox, sandboxRows(sandbox))
}

// sandboxAllocation is one attempt to get a sandbox, and what it has to undo if it is given up.
type sandboxAllocation struct {
	env        *runtimeEnv
	client     *api.Client
	sessionID  string
	newSession bool
	noWait     bool

	queueID   string
	sandboxID string
	// unanswered is true while the server may be acting on a request whose answer was lost.
	unanswered bool
}

func (a *sandboxAllocation) run(ctx context.Context, timeout time.Duration) (*api.Sandbox, error) {
	waiting, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	sandbox, err := a.request(waiting, timeout)
	if err == nil && !a.noWait {
		sandbox, err = a.waitUntilReady(waiting, sandbox)
	}
	if err == nil {
		return sandbox, nil
	}

	// Decided before the cleanup, which can itself outlast the timeout.
	timedOut := waiting.Err() != nil && ctx.Err() == nil
	cancel()
	a.abandon(ctx)
	if timedOut {
		return nil, fmt.Errorf("%w (%s)", errSandboxTimeout, timeout)
	}
	return nil, err
}

// request asks for a sandbox until the request leaves the line.
func (a *sandboxAllocation) request(ctx context.Context, timeout time.Duration) (*api.Sandbox, error) {
	var queue *api.QueueRequest
	if !a.noWait {
		queue = &api.QueueRequest{ExpiresIn: int(timeout.Seconds())}
	}
	for position := 0; ; {
		a.unanswered = true
		answer, err := a.client.AllocateSandbox(ctx, a.sessionID, queue)
		if err != nil {
			apiErr, fromAPI := errors.AsType[*api.Error](err)
			a.unanswered = !isRefusal(err) && (!fromAPI || apiErr.Code != noSandboxFree)
			return nil, err
		}
		a.unanswered = false
		if answer.Queued == nil {
			a.queueID, a.sandboxID = "", answer.Sandbox.ID
			return answer.Sandbox, nil
		}

		a.queueID = answer.Queued.ID
		queue = &api.QueueRequest{ID: a.queueID}
		if answer.Queued.Position != position {
			position = answer.Queued.Position
			a.env.progress(fmt.Sprintf("No sandbox is free. Waiting in line, number %d...", position))
		}
		if err := sleep(ctx, a.env.pollInterval); err != nil {
			return nil, err
		}
	}
}

func (a *sandboxAllocation) waitUntilReady(ctx context.Context, sandbox *api.Sandbox) (*api.Sandbox, error) {
	if sandbox.Status == api.SandboxStatusProvisioning {
		a.env.progress("Starting a sandbox...")
	}
	for sandbox.Status == api.SandboxStatusProvisioning {
		if err := sleep(ctx, min(a.env.pollInterval, sandboxPollInterval)); err != nil {
			return nil, err
		}
		latest, err := a.client.GetSandbox(ctx, a.sessionID, a.sandboxID)
		if err != nil {
			if isTransient(err) {
				continue
			}
			return nil, err
		}
		sandbox = latest
	}
	if sandbox.Status != api.SandboxStatusReady {
		return nil, fmt.Errorf("%w: its status is %s", errSandboxFailed, sandbox.Status)
	}
	return sandbox, nil
}

// sleep pauses for a while, or until ctx ends.
func sleep(ctx context.Context, pause time.Duration) error {
	select {
	case <-ctx.Done():
		return fmt.Errorf("stopped waiting: %w", ctx.Err())
	case <-time.After(pause):
		return nil
	}
}

// abandon gives back whatever the attempt holds, so that no Mac is left running unseen.
func (a *sandboxAllocation) abandon(ctx context.Context) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
	defer cancel()

	if a.queueID != "" {
		// A place that is not polled is dropped within a minute anyway.
		_ = a.client.CancelQueuedAllocation(ctx, a.queueID)
	}
	if a.sandboxID == "" && !a.unanswered {
		return
	}
	for range cleanupAttempts {
		if a.giveBack(ctx) {
			a.env.notify("Gave back the sandbox.")
			return
		}
		if sleep(ctx, a.env.pollInterval) != nil {
			break
		}
	}
	a.env.notify("Warning: could not confirm that no sandbox was left running. " +
		"Check `mobilenext sandbox list --mine`, and release any you do not want.")
}

func (a *sandboxAllocation) giveBack(ctx context.Context) bool {
	id := a.sandboxID
	if id == "" {
		// The answer with the id never came. Only a session that this attempt made, and that
		// has just one sandbox, says which one is meant.
		if id = a.onlySandbox(ctx); id == "" {
			return false
		}
	}
	return a.client.ReleaseSandbox(ctx, a.sessionID, id) == nil
}

func (a *sandboxAllocation) onlySandbox(ctx context.Context) string {
	if !a.newSession {
		return ""
	}
	sandboxes, err := a.client.ListSandboxes(ctx, true)
	if err != nil {
		return ""
	}
	found := ""
	for i := range sandboxes {
		if string(sandboxes[i].Session) != a.sessionID {
			continue
		}
		if found != "" {
			return ""
		}
		found = sandboxes[i].ID
	}
	return found
}
