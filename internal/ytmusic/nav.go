package ytmusic

import (
	"strconv"
	"strings"
)

// InnerTube answers with deep trees of "renderer" objects whose shape shifts
// between shelves and releases. Rather than model them as Go structs, ytmogo
// navigates the decoded JSON by path and searches it by renderer name — a
// missing key yields a zero value instead of breaking the whole command.

// nav walks root by the given path. String steps index maps, int steps index
// slices. It returns nil as soon as a step does not exist.
func nav(root any, path ...any) any {
	current := root
	for _, step := range path {
		if current == nil {
			return nil
		}
		switch key := step.(type) {
		case string:
			obj, ok := current.(map[string]any)
			if !ok {
				return nil
			}
			current, ok = obj[key]
			if !ok {
				return nil
			}
		case int:
			list, ok := current.([]any)
			if !ok || key < 0 || key >= len(list) {
				return nil
			}
			current = list[key]
		default:
			return nil
		}
	}
	return current
}

func navString(root any, path ...any) string {
	value, _ := nav(root, path...).(string)
	return value
}

func navInt(root any, path ...any) int {
	switch value := nav(root, path...).(type) {
	case float64:
		return int(value)
	case string:
		parsed, err := strconv.Atoi(value)
		if err != nil {
			return 0
		}
		return parsed
	default:
		return 0
	}
}

func navBool(root any, path ...any) bool {
	value, _ := nav(root, path...).(bool)
	return value
}

func navMap(root any, path ...any) map[string]any {
	value, _ := nav(root, path...).(map[string]any)
	return value
}

func navList(root any, path ...any) []any {
	value, _ := nav(root, path...).([]any)
	return value
}

// runsText joins a `runs` array into its plain text, which is how YouTube
// encodes every visible label.
func runsText(root any, path ...any) string {
	runs := navList(root, path...)
	if runs == nil {
		return ""
	}
	var b strings.Builder
	for _, run := range runs {
		b.WriteString(navString(run, "text"))
	}
	return b.String()
}

// findRenderers collects every value stored under the given key anywhere in the
// tree, depth-first and in document order. This is what makes one extractor
// work across search, library, history and playlist responses: they all nest
// the same renderers, just at different depths.
func findRenderers(root any, key string) []map[string]any {
	var found []map[string]any
	var walk func(node any)
	walk = func(node any) {
		switch value := node.(type) {
		case map[string]any:
			for k, v := range value {
				if k == key {
					if renderer, ok := v.(map[string]any); ok {
						found = append(found, renderer)
						continue
					}
				}
				walk(v)
			}
		case []any:
			for _, entry := range value {
				walk(entry)
			}
		}
	}
	walk(root)
	return found
}

// findRenderersOrdered is findRenderers for several renderer names at once,
// preserving the order in which they appear in the response. Map iteration in
// Go is unordered, so sibling keys are visited in a stable sorted order to keep
// results reproducible across runs.
func findRenderersOrdered(root any, keys ...string) []rendererHit {
	return findRendererHits(root, false, keys...)
}

// findRendererHits collects the named renderers. With descend set it also looks
// inside a match, which headers need — an editable playlist header wraps the
// header that actually carries the title. Item renderers must not descend, or a
// nested row would be listed twice.
func findRendererHits(root any, descend bool, keys ...string) []rendererHit {
	wanted := map[string]bool{}
	for _, key := range keys {
		wanted[key] = true
	}
	var found []rendererHit
	var walk func(node any)
	walk = func(node any) {
		switch value := node.(type) {
		case map[string]any:
			for _, k := range sortedKeys(value) {
				v := value[k]
				if wanted[k] {
					if renderer, ok := v.(map[string]any); ok {
						found = append(found, rendererHit{Kind: k, Renderer: renderer})
						if !descend {
							continue
						}
					}
				}
				walk(v)
			}
		case []any:
			for _, entry := range value {
				walk(entry)
			}
		}
	}
	walk(root)
	return found
}

type rendererHit struct {
	Kind     string
	Renderer map[string]any
}

func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	// Insertion sort keeps this dependency-free and the maps are tiny.
	for i := 1; i < len(keys); i++ {
		for j := i; j > 0 && keys[j] < keys[j-1]; j-- {
			keys[j], keys[j-1] = keys[j-1], keys[j]
		}
	}
	return keys
}

// findFirstString returns the first string value stored under key anywhere in
// the tree. Used for one-off values such as a continuation token.
func findFirstString(root any, key string) string {
	var result string
	var walk func(node any) bool
	walk = func(node any) bool {
		switch value := node.(type) {
		case map[string]any:
			for _, k := range sortedKeys(value) {
				v := value[k]
				if k == key {
					if s, ok := v.(string); ok && s != "" {
						result = s
						return true
					}
				}
				if walk(v) {
					return true
				}
			}
		case []any:
			for _, entry := range value {
				if walk(entry) {
					return true
				}
			}
		}
		return false
	}
	walk(root)
	return result
}
