package cli

import (
	"context"
	"fmt"

	"github.com/spf13/cobra"

	"github.com/mobile-next/mobilenext-cli/internal/api"
)

const (
	maxPageSize = 100

	platformIOS     = "ios"
	platformAndroid = "android"
)

// listFlags are the paging flags every list command has.
type listFlags struct {
	limit  int
	cursor string
	all    bool
	// limitSet tells an explicit --limit 0 from an absent flag.
	limitSet func() bool
}

func (f *listFlags) register(cmd *cobra.Command) {
	f.limitSet = func() bool { return cmd.Flags().Changed("limit") }
	cmd.Flags().IntVar(&f.limit, "limit", 0, "page size, 1 to 100 (default 25)")
	cmd.Flags().StringVar(&f.cursor, "cursor", "", "continue from the `nextCursor` of a previous page")
	cmd.Flags().BoolVar(&f.all, "all", false, "follow every page")
}

func (f *listFlags) request() (api.PageRequest, error) {
	if f.limitSet() && (f.limit < 1 || f.limit > maxPageSize) {
		return api.PageRequest{}, usagef("--limit must be from 1 to %d", maxPageSize)
	}
	request := api.PageRequest{Limit: f.limit, Cursor: f.cursor}
	if f.all && f.limit == 0 {
		request.Limit = maxPageSize
	}
	return request, nil
}

// runList fetches what the flags ask for and prints it. row turns an item into cells.
func runList[T any](
	ctx context.Context, env *runtimeEnv, flags *listFlags, fetch api.Fetch[T], header []string, row func(*T) []string,
) error {
	request, err := flags.request()
	if err != nil {
		return err
	}
	page, err := fetchPages(ctx, flags.all, request, fetch)
	if err != nil {
		return err
	}

	return printPage(env, page, header, row)
}

// printPage prints a list. Cells are only made when there is a table to put them in.
func printPage[T any](env *runtimeEnv, page *api.Page[T], header []string, row func(*T) []string) error {
	if env.wantsJSON() {
		return env.print(page, nil)
	}
	if len(page.Data) == 0 {
		env.notify("Nothing found.")
		return nil
	}
	rows := make([][]string, 0, len(page.Data)+1)
	rows = append(rows, header)
	for i := range page.Data {
		rows = append(rows, row(&page.Data[i]))
	}
	if err := env.print(page, rows); err != nil {
		return err
	}
	if page.NextCursor != "" {
		env.notify("\nMore results: add --all, or --cursor " + page.NextCursor)
	}
	return nil
}

func fetchPages[T any](ctx context.Context, all bool, request api.PageRequest, fetch api.Fetch[T]) (*api.Page[T], error) {
	if all {
		page, err := api.FetchAll(ctx, request, fetch)
		if err != nil {
			return nil, fmt.Errorf("list every page: %w", err)
		}
		return page, nil
	}
	return fetch(ctx, request)
}

// platformFlag registers --platform; checkPlatform validates it.
func platformFlag(cmd *cobra.Command, target *string) {
	cmd.Flags().StringVar(target, "platform", "", "only this platform: `ios|android`")
}

func checkPlatform(platform string) error {
	switch platform {
	case "", platformIOS, platformAndroid:
		return nil
	default:
		return usagef("--platform must be ios or android, not %q", platform)
	}
}
