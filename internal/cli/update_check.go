package cli

import (
	"context"
	"os"
	"path/filepath"
	"time"

	"github.com/spf13/cobra"

	"github.com/mobile-next/mobilenext-cli/internal/auth"
	"github.com/mobile-next/mobilenext-cli/internal/upgrade"
)

const (
	noUpdateCheckEnv = "MOBILENEXT_NO_UPDATE_CHECK"

	updateCheckInterval = 24 * time.Hour
	updateCheckTimeout  = 5 * time.Second
	// updateCheckWait is how long a command that is done waits for the check, once a day.
	updateCheckWait = time.Second

	privateDirMode  = 0o700
	privateFileMode = 0o600
)

// startUpdateCheck looks for a newer version while the command runs, at most once a day.
func (e *runtimeEnv) startUpdateCheck(ctx context.Context, cmd *cobra.Command) {
	if !e.wantsUpdateNotice() || !upgrade.IsRelease(e.version) || !mayAnnounce(cmd) || !e.claimUpdateCheck() {
		return
	}
	found := make(chan string, 1)
	e.update = found
	go func() {
		ctx, cancel := context.WithTimeout(ctx, updateCheckTimeout)
		defer cancel()
		// A failure is not worth a word: the next check is tomorrow.
		latest, _ := e.releases().Latest(ctx)
		found <- latest
	}()
}

// finishUpdateCheck tells about a newer version. It comes before the error of the command,
// which has to be the last line.
func (e *runtimeEnv) finishUpdateCheck(ctx context.Context) {
	if e.update == nil {
		return
	}
	select {
	case latest := <-e.update:
		if !upgrade.IsNewer(latest, e.version) {
			return
		}
		if program, err := e.programPath(); err == nil {
			e.notify(e.upgradeNotice(latest, program))
		}
	case <-time.After(updateCheckWait):
	case <-ctx.Done():
	}
}

// wantsUpdateNotice leaves out scripts, where a line that only shows now and then could break
// something, and CI. It is for a person at a terminal, or an agent, which reads what a command
// says.
func (e *runtimeEnv) wantsUpdateNotice() bool {
	if e.Getenv(noUpdateCheckEnv) != "" || e.Getenv("CI") != "" {
		return false
	}
	if e.ErrTerminal {
		return true
	}
	// Claude Code, Cursor, Gemini CLI and Codex.
	for _, name := range []string{"CLAUDECODE", "CURSOR_AGENT", "GEMINI_CLI", "CODEX_THREAD_ID"} {
		if e.Getenv(name) != "" {
			return true
		}
	}
	return false
}

// mayAnnounce leaves out upgrade itself, and what a shell runs to complete a command.
func mayAnnounce(cmd *cobra.Command) bool {
	return cmd.Name() != "upgrade" && isDocumented(cmd) && (cmd.Parent() == nil || cmd.Parent().Name() != "completion")
}

// claimUpdateCheck reports whether a check is due, and notes that it was done. Without a place
// for the note there is no check, or there would be one with every command.
func (e *runtimeEnv) claimUpdateCheck() bool {
	dir, err := auth.ConfigDir(e.Getenv)
	if err != nil {
		return false
	}
	path, now := filepath.Join(dir, "update-check"), time.Now()
	if content, err := os.ReadFile(path); err == nil { //nolint:gosec // In the user's own config directory.
		last, err := time.Parse(time.RFC3339, string(content))
		// A time in the future is from a clock that was wrong.
		if err == nil && !last.After(now) && now.Sub(last) < updateCheckInterval {
			return false
		}
	}
	if err := os.MkdirAll(dir, privateDirMode); err != nil {
		return false
	}
	return os.WriteFile(path, []byte(now.Format(time.RFC3339)), privateFileMode) == nil
}
