package cli

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/spf13/cobra"

	"github.com/mobile-next/mobilenext-cli/internal/api"
	"github.com/mobile-next/mobilenext-cli/internal/auth"
	"github.com/mobile-next/mobilenext-cli/internal/upgrade"
)

// The exit codes documented in exitCodesHelp.
const (
	exitOK          = 0
	exitFailure     = 1
	exitUsage       = 2
	exitAuth        = 4
	exitNotFound    = 5
	exitConflict    = 6
	exitLimit       = 7
	exitTimeout     = 8
	exitInterrupted = 130
)

// codeTimeout is the error code of anything that took too long.
const codeTimeout = "timeout"

// The codes the server and the CLI both use for a device.
const (
	codeNotAllocated = "device_not_allocated"
	codeProvisioning = "device_provisioning"
)

// newExitCodesTopic is only help: a command that does not run is a topic to cobra.
func newExitCodesTopic() *cobra.Command {
	return &cobra.Command{Use: "exit-codes", Short: "What the exit codes mean", Long: exitCodesHelp}
}

const exitCodesHelp = `Exit codes:
  0    success
  1    the command failed
  2    wrong usage
  4    not logged in, or the credential was refused
  5    not found, or not yours
  6    not possible in the current state, such as a file that is not ready
  7    out of minutes, or over a limit of your plan
  8    timed out
  130  interrupted`

// The hints more than one error shares. Every command a hint names is checked by a test.
const (
	hintListDevices   = "run `mobilenext device list` to see your devices"
	hintModels        = "run `mobilenext device models` to see what you can allocate"
	hintAllocate      = "run `mobilenext device allocate --platform android`, or ios, to get one"
	hintAnotherDevice = "run the same command again, or choose another device from `mobilenext device models`"
	hintLongerTimeout = "run the same command again with a longer --timeout, at most 1h"
	hintStillStarting = "wait until `mobilenext device list` no longer shows it as allocating"
	hintListSandboxes = "run `mobilenext sandbox list` to see them; commands only run on the ones you allocated"
	hintBalance       = "run `mobilenext billing balance` to see what is left and what to fix"
	hintLogin         = "run `mobilenext auth login`, which a person approves in a browser, or set " +
		auth.TokenEnv + " to an API key"
)

// usageError is a command line the CLI could not act on.
type usageError struct {
	err error
}

func (e *usageError) Error() string { return e.err.Error() }
func (e *usageError) Unwrap() error { return e.err }

func usagef(format string, args ...any) error {
	return &usageError{err: fmt.Errorf(format, args...)} //nolint:err113 // Text for a person; callers match the type.
}

// hintedError carries what to do next, for an error whose code alone does not say.
type hintedError struct {
	err  error
	hint string
}

func (e *hintedError) Error() string { return e.err.Error() }
func (e *hintedError) Unwrap() error { return e.err }

func withHint(err error, hint string) error {
	return &hintedError{err: err, hint: hint}
}

type errorOutput struct {
	Error errorDetail `json:"error"`
}

type errorDetail struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	// Hint is what to do next, usually a command to run.
	Hint string `json:"hint,omitempty"`
}

// outcome is how an error is reported.
type outcome struct {
	exit int
	code string
	hint string
}

// reportError prints err, which cmd returned, and returns the exit code for it.
func (e *runtimeEnv) reportError(ctx context.Context, cmd *cobra.Command, err error) int {
	if status, found := errors.AsType[exitError](err); found {
		return int(status)
	}
	result := e.classify(ctx, cmd, err)
	if hinted, found := errors.AsType[*hintedError](err); found {
		result.hint = hinted.hint
	}
	message := err.Error()
	apiErr, fromAPI := errors.AsType[*api.Error](err)
	if fromAPI {
		message = apiErr.Message
	}

	if e.wantsJSON() {
		detail := errorDetail{Code: result.code, Message: message, Hint: result.hint}
		if err := writeJSON(e.Err, errorOutput{Error: detail}, false); err != nil {
			e.notify(message)
		}
		return result.exit
	}

	if fromAPI {
		message = fmt.Sprintf("%s (%s)", message, result.code)
	}
	e.notify("Error: " + message)
	if result.hint != "" {
		e.notify("Hint: " + result.hint)
	}
	return result.exit
}

func (e *runtimeEnv) classify(ctx context.Context, cmd *cobra.Command, err error) outcome {
	_, isUsage := errors.AsType[*usageError](err)
	apiErr, fromAPI := errors.AsType[*api.Error](err)
	switch {
	case isUsage:
		return outcome{exitUsage, "usage_error", "run `" + cmd.CommandPath() + " --help`"}
	case errors.Is(err, auth.ErrNotLoggedIn):
		return outcome{exitAuth, "not_logged_in", hintLogin}
	// ctx is cancelled only by a signal; a request's own deadline is not an interruption.
	case ctx.Err() != nil:
		return outcome{exitInterrupted, "interrupted", ""}
	case fromAPI:
		return e.classifyAPI(apiErr)
	default:
		return classifyLocal(err)
	}
}

// classifyLocal covers what the CLI itself finds out.
func classifyLocal(err error) outcome {
	for _, known := range []struct {
		err    error
		result outcome
	}{
		{errNoDevice, outcome{exitNotFound, "no_device", hintAllocate}},
		{errNotYourDevice, outcome{exitNotFound, codeNotAllocated, hintListDevices}},
		{errStaleRef, outcome{exitNotFound, "ref_not_found", "the screen changed; run `mobilenext device snapshot` for new refs"}},
		{errStillStarting, outcome{exitConflict, codeProvisioning, hintStillStarting}},
		{errFileNotReady, outcome{exitConflict, "file_not_ready", ""}},
		{errWrongPlatform, outcome{exitFailure, "platform_mismatch", ""}},
		{errAllocateTimeout, outcome{exitTimeout, "allocate_timeout", hintLongerTimeout}},
		{errAllocateFailed, outcome{exitFailure, "allocate_failed", hintAnotherDevice}},
		{errNoSandbox, outcome{exitNotFound, "no_sandbox", "run `mobilenext sandbox allocate` to get one"}},
		{errNotYourSandbox, outcome{exitNotFound, "sandbox_not_found", hintListSandboxes}},
		{errSandboxStarting, outcome{exitConflict, "sandbox_provisioning", "wait until `mobilenext sandbox get` shows it as ready"}},
		{errSandboxTimeout, outcome{exitTimeout, "allocate_timeout", hintLongerTimeout}},
		{errSandboxFailed, outcome{exitFailure, "allocate_failed", "run `mobilenext sandbox allocate` again"}},
		{errStopUnsure, outcome{exitTimeout, "stop_unconfirmed", "run `mobilenext sandbox exec ps -ax` to check before running it again"}},
		{errExecTimeout, outcome{exitTimeout, codeTimeout, "run it again with a longer --timeout"}},
		{errNotStarted, outcome{exitFailure, "command_not_started", "run `mobilenext sandbox exec df -h /tmp` to see how much space is free"}},
		{errJobGone, outcome{exitFailure, "command_lost", ""}},
		{errNoExitCode, outcome{exitFailure, "command_lost", ""}},
		{errLostOutput, outcome{exitFailure, "sandbox_lost", "run `mobilenext sandbox get` to see whether it is still there"}},
		{errLostCommand, outcome{exitFailure, "sandbox_lost", "run `mobilenext sandbox get` to see whether it is still there"}},
		{errCopyMissing, outcome{exitNotFound, "file_not_found", "a path is relative to the home of the build user, or absolute"}},
		{errCopyOntoDir, outcome{exitConflict, "destination_is_folder", "end the path in the sandbox with the file name, or remove the folder"}},
		{errCopyTooLarge, outcome{exitLimit, "file_too_large", ""}},
		{errFilter, outcome{exitFailure, "jq_failed", "do not repeat a command that changes something just to see its output"}},
		{errHomebrew, outcome{exitConflict, "installed_by_homebrew", ""}},
		{upgrade.ErrBadRelease, outcome{exitFailure, "bad_release", "nothing was changed; try again later"}},
		{api.ErrStalled, outcome{exitTimeout, codeTimeout, "run the command again"}},
		{context.DeadlineExceeded, outcome{exitTimeout, codeTimeout, "run the command again"}},
	} {
		if errors.Is(err, known.err) {
			return known.result
		}
	}
	return outcome{exitFailure, "failed", ""}
}

func (e *runtimeEnv) classifyAPI(err *api.Error) outcome {
	if isUnauthorized(err) || err.Code == "unauthorized" || err.Code == "token_expired" {
		// Logging in does not help while the variable overrides the login.
		if e.Getenv(auth.TokenEnv) != "" {
			return outcome{exitAuth, err.Code, "set " + auth.TokenEnv + " to a valid API key, or unset it to use `mobilenext auth login`"}
		}
		return outcome{exitAuth, err.Code, hintLogin}
	}
	if known, found := apiOutcomes()[err.Code]; found {
		known.code = err.Code
		return known
	}
	// The server adds codes over time. The status says enough for an exit code.
	return outcome{exitForStatus(err.Status), err.Code, ""}
}

func exitForStatus(status int) int {
	switch status {
	case http.StatusNotFound:
		return exitNotFound
	case http.StatusConflict:
		return exitConflict
	case http.StatusPaymentRequired, http.StatusTooManyRequests:
		return exitLimit
	case http.StatusRequestTimeout, http.StatusGatewayTimeout:
		return exitTimeout
	default:
		return exitFailure
	}
}

// apiOutcomes says what to do about the server's error codes. One that is missing still gets
// an exit code, from its status.
func apiOutcomes() map[string]outcome {
	return map[string]outcome{
		codeNotAllocated:     {exit: exitNotFound, hint: hintListDevices},
		"sandbox_not_found":  {exit: exitNotFound, hint: hintListSandboxes},
		"device_not_found":   {exit: exitNotFound, hint: hintListDevices},
		"file_not_found":     {exit: exitNotFound, hint: "run `mobilenext file list` to see your files"},
		"app_not_found":      {exit: exitNotFound, hint: "run `mobilenext app list` to see your apps"},
		"session_not_found":  {exit: exitNotFound, hint: "run `mobilenext session list` to see your sessions"},
		"artifact_not_found": {exit: exitNotFound, hint: "run `mobilenext artifact list <session-id>`; artifacts are deleted when they expire"},

		codeProvisioning:          {exit: exitConflict, hint: hintStillStarting},
		"device_unavailable":      {exit: exitConflict, hint: "try again; if it keeps failing, release the device and allocate another"},
		"file_not_ready":          {exit: exitConflict, hint: "run `mobilenext file get <file-id>` to see its status"},
		"no_device_available":     {exit: exitConflict, hint: hintModels},
		"incompatible_os_version": {exit: exitFailure, hint: hintModels},
		"no_compatible_device":    {exit: exitFailure, hint: hintModels},
		"platform_mismatch":       {exit: exitFailure, hint: "run `mobilenext device get` to see the device's platform"},
		"install_requires_new_device": {
			exit: exitFailure, hint: "run `mobilenext device allocate --app <file-id>`; an iPhone only takes an app as it starts",
		},

		"insufficient_credits": {exit: exitLimit, hint: hintBalance},
		"overage_cap_reached":  {exit: exitLimit, hint: hintBalance},
		"billing_blocked":      {exit: exitLimit, hint: hintBalance},
		"concurrency_limit": {
			exit: exitLimit, hint: "run `mobilenext device release` on a device you no longer need, or leave out --no-wait to wait in line",
		},
		"plan_required":         {exit: exitLimit, hint: hintBalance},
		"sandbox_limit_reached": {exit: exitLimit, hint: "run `mobilenext sandbox list` and release one that is no longer needed"},
		"no_sandbox_available":  {exit: exitConflict, hint: "leave out --no-wait to wait in line"},
		"sandboxes_not_available": {
			exit: exitFailure, hint: "sandboxes are not open to every account yet; write to support@mobilenext.ai",
		},
		"server_draining":        {exit: exitConflict, hint: "try again in a few seconds"},
		"account_suspended":      {exit: exitFailure, hint: "write to support@mobilenext.ai"},
		"queue_full":             {exit: exitLimit, hint: "try again in a few minutes"},
		"rate_limited":           {exit: exitLimit, hint: "try again in a few minutes"},
		"file_too_large":         {exit: exitLimit},
		"storage_quota_exceeded": {exit: exitLimit, hint: "run `mobilenext file delete <file-id>` on files you no longer need"},

		"queue_timeout":  {exit: exitTimeout, hint: hintLongerTimeout},
		"device_timeout": {exit: exitTimeout, hint: "run `mobilenext device snapshot` to see what state the device is in"},

		"readwrite_required": {exit: exitFailure, hint: "ask an admin of your organization for read/write access"},
		"forbidden":          {exit: exitFailure, hint: "ask an admin of your organization for read/write access"},
	}
}
