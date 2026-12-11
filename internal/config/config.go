// Package config reads ytm-cli's user configuration from
// ~/.config/ytm-cli/config.toml (XDG_CONFIG_HOME honoured). The file is a
// deliberately tiny TOML subset — [section] headers and key = "value" pairs —
// parsed by hand so the CLI carries no TOML dependency for two settings.
package config

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// Supported theme values. The TUI treats "" as ThemeDark.
const (
	ThemeDark  = "dark"
	ThemeLight = "light"
)

// Config holds user overrides read from the config file. The zero value is
// usable and equals the built-in defaults.
type Config struct {
	// Keybinds maps action names (the keymap's field names, e.g. "quit",
	// "playNext") to space-separated keys, replacing the defaults.
	Keybinds map[string]string
	// Theme selects the colour scheme: ThemeDark (default) or ThemeLight.
	Theme string
}

// Default returns the built-in configuration used when no file exists.
func Default() Config {
	return Config{Theme: ThemeDark}
}

// Path reports the config file location. XDG_CONFIG_HOME wins when set so
// the CLI follows the freedesktop convention without a flag.
func Path() (string, error) {
	if x := os.Getenv("XDG_CONFIG_HOME"); x != "" {
		return filepath.Join(x, "ytm-cli", "config.toml"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("config path: %w", err)
	}
	return filepath.Join(home, ".config", "ytm-cli", "config.toml"), nil
}

// Load reads the user's config file. A missing file yields the defaults with
// no error (first run); a malformed file yields an error naming the line, so
// the CLI refuses to start with silently ignored settings.
func Load() (Config, error) {
	path, err := Path()
	if err != nil {
		return Default(), err
	}
	return LoadFile(path)
}

// LoadFile parses one config file; see Parse for the grammar.
func LoadFile(path string) (Config, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return Default(), nil
	}
	if err != nil {
		return Default(), fmt.Errorf("read config %s: %w", path, err)
	}
	cfg, err := Parse(string(b))
	if err != nil {
		return Default(), fmt.Errorf("%s: %w", path, err)
	}
	return cfg, nil
}

// Parse reads the tiny TOML subset: `#` comment lines, `[section]` headers
// (keybinds, appearance) and `key = value` pairs with optional double
// quotes around the value. A trailing `# comment` is allowed after a value.
// Anything else is an error carrying the 1-based line number.
func Parse(s string) (Config, error) {
	cfg := Default()
	cfg.Keybinds = make(map[string]string)
	section := ""

	for i, raw := range strings.Split(s, "\n") {
		lineNo := i + 1
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}

		if strings.HasPrefix(line, "[") {
			if !strings.HasSuffix(line, "]") {
				return cfg, fmt.Errorf("line %d: malformed section header %q", lineNo, line)
			}
			section = strings.TrimSpace(line[1 : len(line)-1])
			if section != "keybinds" && section != "appearance" {
				return cfg, fmt.Errorf("line %d: unknown section %q (want keybinds or appearance)", lineNo, section)
			}
			continue
		}

		key, rawVal, ok := strings.Cut(line, "=")
		if !ok {
			return cfg, fmt.Errorf("line %d: expected key = \"value\", got %q", lineNo, line)
		}
		key = strings.TrimSpace(key)
		val, err := parseValue(rawVal)
		if err != nil {
			return cfg, fmt.Errorf("line %d: %w", lineNo, err)
		}
		if key == "" {
			return cfg, fmt.Errorf("line %d: empty key", lineNo)
		}
		if val == "" {
			return cfg, fmt.Errorf("line %d: %q has an empty value", lineNo, key)
		}

		switch section {
		case "":
			return cfg, fmt.Errorf("line %d: %q appears before any [section]", lineNo, key)
		case "keybinds":
			cfg.Keybinds[key] = val
		case "appearance":
			if key != "theme" {
				return cfg, fmt.Errorf("line %d: unknown appearance key %q (want theme)", lineNo, key)
			}
			if val != ThemeDark && val != ThemeLight {
				return cfg, fmt.Errorf("line %d: theme must be %q or %q, got %q", lineNo, ThemeDark, ThemeLight, val)
			}
			cfg.Theme = val
		}
	}
	return cfg, nil
}

// parseValue extracts the value from the right-hand side of a pair,
// accepting both quoted (TOML) and bare words, and ignoring a trailing
// comment. Quoted values may contain spaces and `#`.
func parseValue(raw string) (string, error) {
	v := strings.TrimSpace(raw)
	if strings.HasPrefix(v, `"`) {
		end := strings.Index(v[1:], `"`)
		if end < 0 {
			return "", errors.New("unterminated quoted value")
		}
		rest := strings.TrimSpace(v[end+2:])
		if rest != "" && !strings.HasPrefix(rest, "#") {
			return "", fmt.Errorf("unexpected text after value: %q", rest)
		}
		return v[1 : end+1], nil
	}
	if i := strings.Index(v, "#"); i >= 0 {
		v = strings.TrimSpace(v[:i])
	}
	return v, nil
}
