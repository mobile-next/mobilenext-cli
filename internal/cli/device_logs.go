package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/mobile-next/mobilenext-cli/internal/api"
)

const (
	defaultLogSince = time.Minute
	maxLogSince     = 30 * 24 * time.Hour
	maxLogPage      = 1000
	// followWait is how long one read waits for a new entry. The server allows 20 seconds.
	followWait = 20 * time.Second
)

type logFlags struct {
	follow  bool
	since   time.Duration
	limit   int
	level   string
	filters []string
}

func newDeviceLogsCmd(env *runtimeEnv) *cobra.Command {
	flags := &logFlags{}
	cmd := &cobra.Command{
		Use:   "logs",
		Short: "Print the device's log",
		Long: `Print the device's log: logcat on Android, the unified log on iOS. It prints the last minute
and stops. --follow keeps printing until Ctrl-C, which also keeps the device from being
released for inactivity.

--filter is key=value to keep entries, or key!=value to drop them, and can be repeated; all
must match. Keys are pid, process, tag, level, subsystem, category and message. message
matches part of the text, and the others the whole value. Case is ignored. On iOS, process
is the name of the app's executable, not its bundle id.

JSON: one entry per line: {"timestamp","level","process","pid","tag","message",...}`,
		Example: `  mobilenext device logs --since 5m --level error
  mobilenext device logs --follow --filter process=com.acme.shop
  mobilenext device logs --filter message=timeout --jq .message`,
		Args: exactArgs(),
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := flags.check(); err != nil {
				return err
			}
			control, err := env.control(cmd.Context())
			if err != nil {
				return err
			}
			return printLogs(cmd.Context(), env, control, flags)
		},
	}
	deviceFlag(env, cmd)
	cmd.Flags().BoolVar(&flags.follow, "follow", false, "keep printing new entries")
	cmd.Flags().DurationVar(&flags.since, "since", defaultLogSince, "start this far back")
	cmd.Flags().IntVar(&flags.limit, "limit", 0, "stop after this many entries")
	cmd.Flags().StringVar(&flags.level, "level", "", "only this severity and above: `verbose|debug|info|warn|error|fatal`")
	cmd.Flags().StringArrayVar(&flags.filters, "filter", nil, "`key=value` or key!=value")
	return cmd
}

func (f *logFlags) check() error {
	if f.since < time.Second || f.since > maxLogSince {
		return usagef("--since must be from 1s to 720h (30 days)")
	}
	if f.limit < 0 {
		return usagef("--limit cannot be negative")
	}
	switch f.level {
	case "", "verbose", "debug", "info", "warn", "error", "fatal":
	default:
		return usagef("--level must be verbose, debug, info, warn, error or fatal, not %q", f.level)
	}
	filter := regexp.MustCompile(`^(pid|process|tag|level|subsystem|category|message)!?=`)
	for _, text := range f.filters {
		if !filter.MatchString(text) {
			return usagef("--filter %q must be key=value or key!=value; see --help for the keys", text)
		}
	}
	return nil
}

// printLogs reads page after page. The cursor carries each read on from the last one.
func printLogs(ctx context.Context, env *runtimeEnv, control *api.Control, flags *logFlags) error {
	query := api.LogQuery{
		Since: int64(flags.since.Seconds()), Limit: maxLogPage, Filter: flags.filters, MinLevel: flags.level,
	}
	for printed := 0; flags.limit == 0 || printed < flags.limit; {
		if flags.limit > 0 {
			query.Limit = min(maxLogPage, flags.limit-printed)
		}
		page, err := control.ReadLogs(ctx, query)
		if err != nil {
			return err
		}
		for _, entry := range page.Entries {
			if err := env.printLogEntry(entry); err != nil {
				return err
			}
		}
		printed += len(page.Entries)

		if !page.More && !flags.follow {
			return nil
		}
		if !page.More && !page.Collecting {
			env.notify("The device stopped logging.")
			return nil
		}
		query = nextLogQuery(query, page)
	}
	return nil
}

func nextLogQuery(query api.LogQuery, page *api.LogPage) api.LogQuery {
	query.Cursor = &page.Cursor
	// Since is measured from now, so keeping it once entries have started would skip the
	// oldest of a long backlog. Before that, the server still needs it to find the start.
	if len(page.Entries) > 0 || !page.More {
		query.Since = 0
	}
	query.WaitMs = 0
	if !page.More {
		query.WaitMs = followWait.Milliseconds()
	}
	return query
}

func (e *runtimeEnv) printLogEntry(raw json.RawMessage) error {
	if e.wantsJSON() {
		// One entry per line, also in a terminal: a log is read line by line.
		if e.jq == "" {
			return writeJSON(e.Out, raw, false)
		}
		return e.printFiltered(raw)
	}

	entry := api.LogEntry{}
	if err := json.Unmarshal(raw, &entry); err != nil {
		return fmt.Errorf("decode a log entry: %w", err)
	}
	source := entry.Process
	if entry.Tag != "" {
		source = strings.TrimSpace(source + " " + entry.Tag)
	}
	return e.printText(fmt.Sprintf("%s %s %s[%d]: %s", entry.Timestamp, strings.ToUpper(entry.Level), source, entry.PID, entry.Message))
}
