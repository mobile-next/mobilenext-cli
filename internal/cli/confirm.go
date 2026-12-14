package cli

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/spf13/cobra"
)

var errNotConfirmed = errors.New("nothing was deleted")

func yesFlag(cmd *cobra.Command, yes *bool) {
	cmd.Flags().BoolVarP(yes, "yes", "y", false, "do not ask first (required when not in a terminal)")
}

// confirmDelete asks by name, because an id alone is easy to get wrong. describe is only
// called when there is someone to ask.
func (e *runtimeEnv) confirmDelete(ctx context.Context, describe func() (string, error)) error {
	if !e.InTerminal || !e.ErrTerminal {
		return withHint(usagef("deleting needs --yes when not in a terminal"), "run it again with --yes")
	}
	what, err := describe()
	if err != nil {
		return err
	}
	_, _ = fmt.Fprintf(e.Err, "Delete %s, for your whole organization? [y/N] ", printable(what))

	answer, err := readLine(ctx, e.In)
	if err != nil {
		return err
	}
	switch strings.ToLower(strings.TrimSpace(answer)) {
	case "y", "yes":
		return nil
	default:
		return errNotConfirmed
	}
}

// readLine stops waiting on Ctrl-C, which a plain read of stdin would not notice.
func readLine(ctx context.Context, in io.Reader) (string, error) {
	answers := make(chan string, 1)
	go func() {
		// An error means no answer, which counts as "no".
		line, _ := bufio.NewReader(in).ReadString('\n')
		answers <- line
	}()
	select {
	case answer := <-answers:
		return answer, nil
	case <-ctx.Done():
		return "", fmt.Errorf("wait for an answer: %w", ctx.Err())
	}
}
