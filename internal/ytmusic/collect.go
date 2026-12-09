package ytmusic

import (
	"context"
	"net/url"
)

// YouTube paginates shelves in two different ways depending on how old the
// surface is: the legacy form wants the token as query parameters, the current
// one wants it in the request body. ytmogo detects which token a response
// carried and replays it the matching way.
type continuation struct {
	Token  string
	Legacy bool
}

func continuationFrom(response any) continuation {
	if token := findFirstString(nav(response, "continuations"), "continuation"); token != "" {
		return continuation{Token: token, Legacy: true}
	}
	for _, renderer := range findRenderers(response, "nextContinuationData") {
		if token := navString(renderer, "continuation"); token != "" {
			return continuation{Token: token, Legacy: true}
		}
	}
	for _, renderer := range findRenderers(response, "continuationItemRenderer") {
		if token := navString(renderer, "continuationEndpoint", "continuationCommand", "token"); token != "" {
			return continuation{Token: token}
		}
	}
	return continuation{}
}

// collectItems runs the request and follows continuations until it has `limit`
// items or the shelf runs dry.
func (c *Client) collectItems(ctx context.Context, endpoint string, body map[string]any, limit int) ([]Item, error) {
	response, err := c.request(ctx, endpoint, body)
	if err != nil {
		return nil, err
	}
	items := extractItems(response)
	next := continuationFrom(response)

	for next.Token != "" && (limit <= 0 || len(items) < limit) {
		page, err := c.continueRequest(ctx, endpoint, body, next)
		if err != nil {
			// A failed continuation should not throw away the page we already
			// have; report what we got.
			c.debugf("continuation failed: %v", err)
			break
		}
		more := extractItems(page)
		if len(more) == 0 {
			break
		}
		items = append(items, more...)
		next = continuationFrom(page)
	}

	if limit > 0 && len(items) > limit {
		items = items[:limit]
	}
	return items, nil
}

func (c *Client) continueRequest(ctx context.Context, endpoint string, body map[string]any, next continuation) (map[string]any, error) {
	if next.Legacy {
		query := url.Values{}
		query.Set("ctoken", next.Token)
		query.Set("continuation", next.Token)
		query.Set("type", "next")
		return c.requestRaw(ctx, endpoint, body, query)
	}
	return c.request(ctx, endpoint, map[string]any{"continuation": next.Token})
}

// keepTracks drops everything that is not a playable entry. Track shelves open
// with UI rows — "Shuffle all", "Play all" — that render as ordinary list items
// but carry no video of their own.
func keepTracks(items []Item) []Item {
	kept := make([]Item, 0, len(items))
	for _, item := range items {
		if item.VideoID == "" {
			continue
		}
		kept = append(kept, item)
	}
	return kept
}

func clampItems(items []Item, limit int) []Item {
	if limit > 0 && len(items) > limit {
		return items[:limit]
	}
	return items
}
