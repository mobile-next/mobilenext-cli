package cli

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/mobile-next/mobilenext-cli/internal/auth"
	"github.com/mobile-next/mobilenext-cli/internal/upgrade"
)

const (
	noUpdateCheckEnv = "MOBILENEXT_NO_UPDATE_CHECK"

	// updateCheckPrefix starts the name of the empty file that marks the day of the last check.
	updateCheckPrefix  = "update-check-"
	updateCheckTimeout = 5 * time.Second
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
	// Stdout too, as in x=$(mobilenext app list) stderr is still the terminal.
	if e.OutTerminal && e.ErrTerminal {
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

// mayAnnounce leaves out upgrade itself, what a shell runs to complete a command, and sandbox
// exec, whose stderr is that of the command in the sandbox.
func mayAnnounce(cmd *cobra.Command) bool {
	switch cmd.CommandPath() {
	case "mobilenext upgrade", "mobilenext sandbox exec":
		return false
	}
	return isDocumented(cmd) && (cmd.Parent() == nil || cmd.Parent().Name() != "completion")
}

// claimUpdateCheck reports whether this command is the first of the day, and so does the check.
// Of commands that run side by side only one can create the file. Without a place for it there
// is no check, or there would be one with every command.
func (e *runtimeEnv) claimUpdateCheck() bool {
	dir, err := auth.ConfigDir(e.Getenv)
	if err != nil {
		return false
	}
	if err := os.MkdirAll(dir, privateDirMode); err != nil {
		return false
	}
	today := updateCheckPrefix + time.Now().UTC().Format(time.DateOnly)
	mark := filepath.Join(dir, today)
	file, err := os.OpenFile(mark, os.O_CREATE|os.O_EXCL|os.O_WRONLY, privateFileMode) //nolint:gosec // In the user's own config directory.
	if err != nil {
		return false
	}
	_ = file.Close()

	entries, _ := os.ReadDir(dir)
	for _, entry := range entries {
		day, marked := strings.CutPrefix(entry.Name(), updateCheckPrefix)
		if _, err := time.Parse(time.DateOnly, day); marked && err == nil && entry.Name() != today {
			_ = os.Remove(filepath.Join(dir, entry.Name()))
		}
	}
	return true
}
