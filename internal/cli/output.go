package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"
	"time"
	"unicode"

	"github.com/itchyny/gojq"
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
	return e.json || e.jq != ""
}

// printText writes text as it is, less anything that could control the terminal.
func (e *runtimeEnv) printText(text string) error {
	if _, err := fmt.Fprintln(e.Out, printable(text)); err != nil {
		return fmt.Errorf("write output: %w", err)
	}
	return nil
}

// notify writes a line for the person running the command. It never mixes with the output.
func (e *runtimeEnv) notify(message string) {
	_, _ = fmt.Fprintln(e.Err, message)
}

// print writes value as JSON, or as the rows of a table in a terminal.
func (e *runtimeEnv) print(value any, rows [][]string) error {
	if e.jq != "" {
		return e.printFiltered(value)
	}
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

// parseJQ runs before any command, so a mistyped expression cannot fail after a delete.
func (e *runtimeEnv) parseJQ() error {
	if e.jq == "" {
		return nil
	}
	query, err := gojq.Parse(e.jq)
	if err != nil {
		return usagef("invalid --jq expression: %w", err)
	}
	e.jqQuery = query
	return nil
}

// printFiltered prints each result of the jq expression on its own line, strings unquoted.
func (e *runtimeEnv) printFiltered(value any) error {
	// gojq works on plain JSON values, not structs.
	encoded, err := json.Marshal(value)
	if err != nil {
		return fmt.Errorf("encode output: %w", err)
	}
	var plain any
	if err := json.Unmarshal(encoded, &plain); err != nil {
		return fmt.Errorf("encode output: %w", err)
	}

	for results := e.jqQuery.Run(plain); ; {
		result, ok := results.Next()
		if !ok {
			return nil
		}
		if err, failed := result.(error); failed {
			return fmt.Errorf("apply --jq: %w", err)
		}
		if text, isText := result.(string); isText {
			if _, err := fmt.Fprintln(e.Out, text); err != nil {
				return fmt.Errorf("write output: %w", err)
			}
			continue
		}
		if err := writeJSON(e.Out, result, false); err != nil {
			return err
		}
	}
}

func writeTable(out io.Writer, rows [][]string) error {
	table := tabwriter.NewWriter(out, 0, 0, columnGap, ' ', 0)
	for _, row := range rows {
		cells := make([]string, len(row))
		for i, cell := range row {
			cells[i] = printable(cell)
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

// printable drops control characters, so a name set by someone else cannot move the cursor
// or rewrite the terminal. Newlines stay out of cells too; errors keep theirs.
func printable(text string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && r != '\n' {
			return -1
		}
		return r
	}, text)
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
