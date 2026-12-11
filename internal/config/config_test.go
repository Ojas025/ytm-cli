package config

// config_test.go pins the config grammar: defaults on a missing file, the
// tiny-TOML parse rules, line-numbered errors, and XDG path handling.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseFullFile(t *testing.T) {
	src := `
# ytm-cli configuration
[keybinds]
quit = "Q"          # trailing comment
playNext = "shift+a"
volUp = +           # bare value works too

[appearance]
theme = "light"
`
	cfg, err := Parse(src)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if cfg.Theme != ThemeLight {
		t.Errorf("Theme = %q, want light", cfg.Theme)
	}
	want := map[string]string{"quit": "Q", "playNext": "shift+a", "volUp": "+"}
	for k, v := range want {
		if cfg.Keybinds[k] != v {
			t.Errorf("Keybinds[%q] = %q, want %q", k, cfg.Keybinds[k], v)
		}
	}
	if len(cfg.Keybinds) != len(want) {
		t.Errorf("Keybinds = %v, want exactly %d entries", cfg.Keybinds, len(want))
	}
}

func TestParseMissingFileYieldsDefaults(t *testing.T) {
	cfg, err := LoadFile(filepath.Join(t.TempDir(), "nope.toml"))
	if err != nil {
		t.Fatalf("LoadFile(missing): %v, want nil (first run)", err)
	}
	if cfg.Theme != ThemeDark || len(cfg.Keybinds) != 0 {
		t.Fatalf("defaults = %+v, want dark theme and no overrides", cfg)
	}
}

func TestParseErrors(t *testing.T) {
	cases := []struct {
		name string
		src  string
		want string // substring of the error
	}{
		{"unknown section", "[nope]\nq = \"Q\"", `unknown section "nope"`},
		{"key before section", "quit = \"Q\"", "before any [section]"},
		{"missing assignment", "[keybinds]\nquit", "expected key"},
		{"empty value", "[keybinds]\nquit = \"\"", "empty value"},
		{"unknown appearance key", "[appearance]\nfont = \"x\"", `unknown appearance key "font"`},
		{"bad theme", "[appearance]\ntheme = \"neon\"", `theme must be "dark" or "light"`},
		{"unterminated quote", "[keybinds]\nquit = \"Q", "unterminated quoted value"},
		{"trailing junk", "[appearance]\ntheme = \"light\" oops", "unexpected text after value"},
		{"bare value with spaces", "[appearance]\ntheme = light oops", `theme must be "dark" or "light"`},
		{"malformed header", "[keybinds\nq = \"Q\"", "malformed section header"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Parse(tc.src)
			if err == nil {
				t.Fatalf("Parse(%q) = nil error, want %q", tc.src, tc.want)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %q, want substring %q", err, tc.want)
			}
		})
	}
}

func TestParseErrorsCarryLineNumber(t *testing.T) {
	src := "[keybinds]\nquit = \"Q\"\n\nnope"
	_, err := Parse(src)
	if err == nil || !strings.Contains(err.Error(), "line 4") {
		t.Fatalf("error = %v, want line 4", err)
	}
}

func TestPathHonoursXDG(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", "/tmp/xdg-test")
	got, err := Path()
	if err != nil {
		t.Fatalf("Path: %v", err)
	}
	want := filepath.Join("/tmp/xdg-test", "ytm-cli", "config.toml")
	if got != want {
		t.Fatalf("Path = %q, want %q", got, want)
	}
}

func TestLoadFileRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	body := "[appearance]\ntheme = \"light\"\n[keybinds]\nquit = \"Q\"\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	cfg, err := LoadFile(path)
	if err != nil {
		t.Fatalf("LoadFile: %v", err)
	}
	if cfg.Theme != ThemeLight || cfg.Keybinds["quit"] != "Q" {
		t.Fatalf("cfg = %+v, want light + quit=Q", cfg)
	}
}

func TestParseKeepsKeybindsEmptyWhenAbsent(t *testing.T) {
	cfg, err := Parse("# nothing here\n")
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if cfg.Keybinds == nil {
		t.Fatal("Keybinds is nil — callers expect a non-nil map")
	}
	if cfg.Theme != ThemeDark {
		t.Fatalf("Theme = %q, want dark", cfg.Theme)
	}
}
