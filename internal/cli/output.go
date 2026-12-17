package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"
	"time"
	"unicode"
)

const (
	columnGap = 3
	byteUnit  = 1024
)

// wantsJSON reports whether output is for a program rather than a person.
func (e *runtimeEnv) wantsJSON() bool {
	return e.askedForJSON() || !e.OutTerminal
}

// askedForJSON is for the few commands whose text is meant for programs too.
func (e *runtimeEnv) askedForJSON() bool {
	return e.json
}

// printText writes text as it is.
func (e *runtimeEnv) printText(text string) error {
	if _, err := fmt.Fprintln(e.Out, text); err != nil {
		return fmt.Errorf("write output: %w", err)
	}
	return nil
}

// notify writes a line the caller must not miss, also in a log.
func (e *runtimeEnv) notify(message string) {
	_, _ = fmt.Fprintln(e.Err, message)
}

// progress writes a line for a person who is waiting. It only goes to a terminal, so that a
// program or a log finds just warnings and the error on stderr.
func (e *runtimeEnv) progress(message string) {
	if e.ErrTerminal {
		e.notify(message)
	}
}

// print writes value as JSON, or as the rows of a table in a terminal.
func (e *runtimeEnv) print(value any, rows [][]string) error {
	if e.wantsJSON() {
		return writeJSON(e.Out, value, e.OutTerminal)
	}
	return writeTable(e.Out, rows)
}

func writeJSON(out io.Writer, value any, indent bool) error {
	encoder := json.NewEncoder(out)
	encoder.SetEscapeHTML(false)
	if indent {
		encoder.SetIndent("", "  ")
	}
	if err := encoder.Encode(value); err != nil {
		return fmt.Errorf("write output: %w", err)
	}
	return nil
}

func writeTable(out io.Writer, rows [][]string) error {
	table := tabwriter.NewWriter(out, 0, 0, columnGap, ' ', 0)
	for _, row := range rows {
		cells := make([]string, len(row))
		for i, cell := range row {
			cells[i] = oneLine(cell)
		}
		if _, err := fmt.Fprintln(table, strings.Join(cells, "\t")); err != nil {
			return fmt.Errorf("write output: %w", err)
		}
	}
	if err := table.Flush(); err != nil {
		return fmt.Errorf("write output: %w", err)
	}
	return nil
}

// terminalWriter keeps text set by someone else, such as the name of a file, from moving the
// cursor or rewriting the screen. Both streams go through it when they are a terminal; a
// program on the other end of a pipe gets the bytes as they are.
type terminalWriter struct {
	out io.Writer
}

func (w terminalWriter) Write(p []byte) (int, error) {
	if _, err := io.WriteString(w.out, printable(string(p))); err != nil {
		return 0, fmt.Errorf("write to the terminal: %w", err)
	}
	return len(p), nil
}

func printable(text string) string {
	return strings.Map(func(r rune) rune {
		if (unicode.IsControl(r) && r != '\n' && r != '\t') || unicode.Is(unicode.Bidi_Control, r) {
			return -1
		}
		return r
	}, text)
}

// oneLine keeps a value from looking like more than one, in a table or in a question.
func oneLine(text string) string {
	return strings.Join(strings.Fields(printable(text)), " ")
}

// orDash shows an absent value.
func orDash(value string) string {
	if value == "" {
		return "-"
	}
	return value
}

func deref(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

func formatTime(value time.Time) string {
	return value.Local().Format("2006-01-02 15:04") //nolint:gosmopolitan // Shown to the person at this machine.
}

func formatSize(size int64) string {
	if size < byteUnit {
		return fmt.Sprintf("%d B", size)
	}
	value, unit := float64(size)/byteUnit, 0
	for value >= byteUnit && unit < len("KMGTP")-1 {
		value /= byteUnit
		unit++
	}
	return fmt.Sprintf("%.1f %cB", value, "KMGTP"[unit])
}
