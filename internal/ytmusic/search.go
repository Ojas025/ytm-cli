package ytmusic

import (
	"context"
	"fmt"
	"sort"
	"strings"
)

// YouTube Music encodes search filters as opaque protobuf blobs. The values
// below are the ones the web player sends; they are reproduced verbatim,
// percent-encoding included, because that is the form the endpoint accepts.
const (
	searchFilterPrefix = "EgWKAQ"
	// searchSuffix is appended when spelling correction stays enabled.
	searchSuffix = "AWoMEA4QChADEAQQCRAF"
	// searchSuffixExact disables YouTube's "did you mean" rewriting.
	searchSuffixExact = "AUICCAFqDBAOEAoQAxAEEAkQBQ%3D%3D"
	// librarySuffix scopes the same filters to the user's own library.
	librarySuffix    = "AWoKEAUQCRADEAoYBA%3D%3D"
	libraryAllParams = "agIYBA%3D%3D"
	// Playlists do not follow the prefix/suffix scheme.
	playlistParams      = "Eg-KAQwIABAAGAAgACgBMABqChAEEAMQCRAFEAo%3D"
	playlistParamsExact = "Eg-KAQwIABAAGAAgACgBMABCAggBagoQBBADEAkQBRAK"
	exactAllParams      = "EhGKAQ4IARABGAEgASgAOAFAAUICCAE%3D"
)

// searchFilters maps the ytmogo command name to the filter token YouTube uses.
var searchFilters = map[string]string{
	"song":     "II",
	"video":    "IQ",
	"album":    "IY",
	"artist":   "Ig",
	"profile":  "JY",
	"podcast":  "JQ",
	"episode":  "JI",
	"playlist": "", // handled separately
}

// SearchKinds lists the filters ytmogo exposes, in help order.
func SearchKinds() []string {
	kinds := make([]string, 0, len(searchFilters))
	for kind := range searchFilters {
		kinds = append(kinds, kind)
	}
	sort.Strings(kinds)
	return kinds
}

type SearchOptions struct {
	Kind string
	// Library restricts results to the signed-in account's own library.
	Library bool
	// Exact turns off YouTube's spelling correction.
	Exact bool
	Limit int
}

func (c *Client) Search(ctx context.Context, query string, opts SearchOptions) (SearchResult, error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return SearchResult{}, fmt.Errorf("query required")
	}
	if opts.Kind != "" {
		if _, ok := searchFilters[opts.Kind]; !ok {
			return SearchResult{}, fmt.Errorf("unknown search kind %q (use one of %s)", opts.Kind, strings.Join(SearchKinds(), ", "))
		}
	}
	body := map[string]any{"query": query}
	if params := searchParams(opts); params != "" {
		body["params"] = params
	}
	items, err := c.collectItems(ctx, "search", body, opts.Limit)
	if err != nil {
		return SearchResult{}, err
	}
	kind := opts.Kind
	if kind == "" {
		kind = "all"
	}
	return SearchResult{Type: kind, Query: query, Total: len(items), Items: items}, nil
}

func searchParams(opts SearchOptions) string {
	filter, hasFilter := searchFilters[opts.Kind]

	if opts.Library {
		if !hasFilter || opts.Kind == "" {
			return libraryAllParams
		}
		if opts.Kind == "playlist" {
			// A library playlist search has no dedicated blob; the generic
			// library scope covers it.
			return libraryAllParams
		}
		return searchFilterPrefix + filter + librarySuffix
	}

	if opts.Kind == "playlist" {
		if opts.Exact {
			return playlistParamsExact
		}
		return playlistParams
	}

	if !hasFilter || opts.Kind == "" {
		if opts.Exact {
			return exactAllParams
		}
		return ""
	}

	suffix := searchSuffix
	if opts.Exact {
		suffix = searchSuffixExact
	}
	return searchFilterPrefix + filter + suffix
}

// Suggestions returns YouTube's autocomplete entries for a partial query.
func (c *Client) Suggestions(ctx context.Context, query string) ([]string, error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return nil, fmt.Errorf("query required")
	}
	response, err := c.request(ctx, "music/get_search_suggestions", map[string]any{"input": query})
	if err != nil {
		return nil, err
	}
	suggestions := []string{}
	for _, renderer := range findRenderersOrdered(response, "searchSuggestionRenderer", "historySuggestionRenderer") {
		text := navString(renderer.Renderer, "navigationEndpoint", "searchEndpoint", "query")
		if text == "" {
			text = runsText(renderer.Renderer, "suggestion", "runs")
		}
		if text != "" {
			suggestions = append(suggestions, text)
		}
	}
	return suggestions, nil
}
