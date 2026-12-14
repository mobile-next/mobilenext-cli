package api

import (
	"context"
	"errors"
	"net/url"
	"strconv"
)

// ErrRepeatedCursor stops a listing whose server keeps answering the same page.
var ErrRepeatedCursor = errors.New("the API returned the same page twice")

// Page is one page of a list.
type Page[T any] struct {
	Object     string `json:"object"`
	Data       []T    `json:"data"`
	NextCursor string `json:"nextCursor,omitempty"`
}

// PageRequest selects a page. Zero values leave the choice to the server.
type PageRequest struct {
	Limit  int
	Cursor string
}

func (p PageRequest) apply(query url.Values) {
	setInt(query, "limit", p.Limit)
	setString(query, "cursor", p.Cursor)
}

// Fetch reads one page.
type Fetch[T any] func(ctx context.Context, page PageRequest) (*Page[T], error)

// FetchAll follows every page from first and returns them as one.
func FetchAll[T any](ctx context.Context, first PageRequest, fetch Fetch[T]) (*Page[T], error) {
	all := &Page[T]{Object: "list", Data: []T{}}
	seen := map[string]bool{first.Cursor: true}
	for request := first; ; {
		page, err := fetch(ctx, request)
		if err != nil {
			return nil, err
		}
		all.Data = append(all.Data, page.Data...)
		if page.NextCursor == "" {
			return all, nil
		}
		if seen[page.NextCursor] {
			return nil, ErrRepeatedCursor
		}
		seen[page.NextCursor] = true
		request.Cursor = page.NextCursor
	}
}

func getPage[T any](ctx context.Context, c *Client, path string, query url.Values) (*Page[T], error) {
	page := &Page[T]{}
	if err := c.get(ctx, path, query, page); err != nil {
		return nil, err
	}
	if page.Data == nil {
		page.Data = []T{}
	}
	return page, nil
}

func setString(query url.Values, key, value string) {
	if value != "" {
		query.Set(key, value)
	}
}

func setInt(query url.Values, key string, value int) {
	if value != 0 {
		query.Set(key, strconv.Itoa(value))
	}
}

func setTrue(query url.Values, key string, value bool) {
	if value {
		query.Set(key, "true")
	}
}
