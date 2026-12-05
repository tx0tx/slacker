package slack

import (
	"context"
	"encoding/json"
	"fmt"
	"iter"
	"maps"
)

// Pages calls a cursor-paginated method until Slack returns no next_cursor, yielding each
// page's raw JSON. args are as for Call; the cursor is added to them. The first error is
// yielded and ends the sequence. Rate limits are paced and retried per page.
func (c *Client) Pages(ctx context.Context, method string, args any) iter.Seq2[json.RawMessage, error] {
	return func(yield func(json.RawMessage, error) bool) {
		form, err := toForm(args)
		if err != nil {
			yield(nil, fmt.Errorf("slack: %s: %w", method, err))
			return
		}
		form = maps.Clone(form) // the cursor must not leak into the caller's url.Values
		for {
			var page json.RawMessage
			if err = c.Call(ctx, method, form, &page); err != nil {
				yield(nil, err)
				return
			}
			if !yield(page, nil) {
				return
			}
			var env Response
			if err = json.Unmarshal(page, &env); err != nil {
				yield(nil, fmt.Errorf("slack: %s: decode response: %w", method, err))
				return
			}
			next := env.ResponseMetadata.NextCursor
			if next == "" {
				return
			}
			form.Set("cursor", next)
		}
	}
}

// Items yields the elements of the array field key (such as "channels" for
// conversations.list or "members" for users.list) across every page of method.
//
//	for ch, err := range slack.Items[Channel](ctx, c, "conversations.list", args, "channels") { ... }
func Items[T any](ctx context.Context, c *Client, method string, args any, key string) iter.Seq2[T, error] {
	return func(yield func(T, error) bool) {
		var zero T
		for page, err := range c.Pages(ctx, method, args) {
			var items []T
			if err == nil {
				items, err = pageItems[T](page, method, key)
			}
			if err != nil {
				yield(zero, err)
				return
			}
			for _, it := range items {
				if !yield(it, nil) {
					return
				}
			}
		}
	}
}

// pageItems decodes the array field key of one page; a missing field is an empty page.
func pageItems[T any](page json.RawMessage, method, key string) ([]T, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(page, &fields); err != nil {
		return nil, fmt.Errorf("slack: %s: decode response: %w", method, err)
	}
	raw, ok := fields[key]
	if !ok {
		return nil, nil
	}
	var items []T
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil, fmt.Errorf("slack: %s: decode %q: %w", method, key, err)
	}
	return items, nil
}
