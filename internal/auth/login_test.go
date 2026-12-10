package auth

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ojas/musicli/internal/cookies"
)

func TestParseCookieHeader(t *testing.T) {
	tests := []struct {
		name    string
		header  string
		want    map[string]string
		wantErr error
	}{
		{
			name:   "simple pair",
			header: "a=b; c=d",
			want:   map[string]string{"a": "b", "c": "d"},
		},
		{
			name:   "quoted value containing semicolon and equals",
			header: `sid="va=l;ue"; other=x`,
			want:   map[string]string{"sid": "va=l;ue", "other": "x"},
		},
		{
			name:   "quoted empty value",
			header: `a=""; b=c`,
			want:   map[string]string{"a": "", "b": "c"},
		},
		{
			name:   "value keeps later equals signs",
			header: "a=b=c=d",
			want:   map[string]string{"a": "b=c=d"},
		},
		{
			name:   "spaces around names and values",
			header: " a = b ;  c  =  d  ",
			want:   map[string]string{"a": "b", "c": "d"},
		},
		{
			name:   "empty segments skipped",
			header: "a=b;;c=d;",
			want:   map[string]string{"a": "b", "c": "d"},
		},
		{
			name:   "segment without equals skipped",
			header: "a=b; garbage; c=d",
			want:   map[string]string{"a": "b", "c": "d"},
		},
		{
			name:    "empty header",
			header:  "",
			wantErr: ErrEmptyCookieHeader,
		},
		{
			name:    "whitespace header",
			header:  "   \n ",
			wantErr: ErrEmptyCookieHeader,
		},
		{
			name:    "only separators",
			header:  " ; ; ",
			wantErr: ErrEmptyCookieHeader,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			jar, err := ParseCookieHeader(tt.header)
			if tt.wantErr != nil {
				if !errors.Is(err, tt.wantErr) {
					t.Fatalf("ParseCookieHeader = %v, want %v", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("ParseCookieHeader: %v", err)
			}
			if len(jar) != len(tt.want) {
				t.Fatalf("got %d cookies, want %d", len(jar), len(tt.want))
			}
			for _, cookie := range jar {
				want, ok := tt.want[cookie.Name]
				if !ok {
					t.Errorf("unexpected cookie %q", cookie.Name)
					continue
				}
				if cookie.Value != want {
					t.Errorf("cookie %q = %q, want %q", cookie.Name, cookie.Value, want)
				}
			}
		})
	}
}

func TestNormalizeBrowser(t *testing.T) {
	tests := []struct {
		input   string
		want    string
		wantErr bool
	}{
		{input: "chrome", want: "chrome"},
		{input: "Chrome", want: "chrome"},
		{input: "  BRAVE ", want: "brave"},
		{input: "librewolf", want: "librewolf"},
		{input: "firefox", want: "firefox"},
		{input: "", want: ""}, // empty → sweetcookie's default browser list
		{input: "ie", wantErr: true},
		{input: "arc", wantErr: true}, // not in the documented --import set
	}
	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			got, err := normalizeBrowser(tt.input)
			if tt.wantErr {
				if !errors.Is(err, ErrUnknownBrowser) {
					t.Fatalf("normalizeBrowser(%q) = %v, want ErrUnknownBrowser", tt.input, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("normalizeBrowser(%q): %v", tt.input, err)
			}
			if got != tt.want {
				t.Errorf("normalizeBrowser(%q) = %q, want %q", tt.input, got, tt.want)
			}
		})
	}
}

func TestCookiesFromCDPRejectsUnknownBrowser(t *testing.T) {
	// The CDP source is implemented (login_cdp.go); an unknown --browser
	// name must fail fast with the typed error instead of launching
	// anything — CI has no browser, so error paths are all unit tests
	// can safely touch.
	_, err := cookiesFrom(context.Background(), LoginOptions{Source: SourceCDP, Browser: "netscape"})
	if !errors.Is(err, ErrUnknownBrowser) {
		t.Fatalf("CDP source = %v, want ErrUnknownBrowser", err)
	}
}

func TestCookiesFromUnknownSource(t *testing.T) {
	_, err := cookiesFrom(context.Background(), LoginOptions{Source: "carrier-pigeon"})
	if !errors.Is(err, ErrUnknownSource) {
		t.Fatalf("cookiesFrom = %v, want ErrUnknownSource", err)
	}
}

func TestCookiesFromFileMissingPath(t *testing.T) {
	_, err := cookiesFrom(context.Background(), LoginOptions{Source: SourceFile, Path: ""})
	if !errors.Is(err, ErrMissingInput) {
		t.Fatalf("cookiesFrom = %v, want ErrMissingInput", err)
	}
}

func TestLooksNetscape(t *testing.T) {
	tests := []struct {
		name string
		data string
		want bool
	}{
		{
			name: "banner",
			data: "# Netscape HTTP Cookie File\n# comment\n\n.youtube.com\tTRUE\t/\tTRUE\t0\ta\tb\n",
			want: true,
		},
		{
			name: "record without banner",
			data: ".youtube.com\tTRUE\t/\tTRUE\t0\ta\tb\n",
			want: true,
		},
		{
			name: "httponly record",
			data: "#HttpOnly_.youtube.com\tTRUE\t/\tTRUE\t0\ta\tb\n",
			want: true,
		},
		{
			name: "json store",
			data: "[\n  {\"name\": \"a\", \"value\": \"b\"}\n]\n",
			want: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := looksNetscape([]byte(tt.data)); got != tt.want {
				t.Errorf("looksNetscape = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestParseNetscape(t *testing.T) {
	content := strings.Join([]string{
		"# Netscape HTTP Cookie File",
		"# generated — do not edit",
		"",
		".youtube.com\tTRUE\t/\tTRUE\t1893456000\tSAPISID\tnetscape-secret",
		"#HttpOnly_.youtube.com\tTRUE\t/\tFALSE\t0\t__Secure-1PSIDTS\tts-value",
		"malformed line without tabs",
		"\t\t\t\t\t\tnovalue",
		".example.com\tTRUE\t/\tFALSE\t1700000000\tfoo\tbar",
	}, "\n")

	jar, err := parseNetscape([]byte(content))
	if err != nil {
		t.Fatalf("parseNetscape: %v", err)
	}
	// malformed + novalue lines are dropped, three real records survive.
	if len(jar) != 3 {
		t.Fatalf("got %d cookies, want 3: %+v", len(jar), jar)
	}
	first := jar[0]
	if first.Name != "SAPISID" || first.Value != "netscape-secret" {
		t.Errorf("first cookie = %s=%s", first.Name, first.Value)
	}
	if first.Domain != "youtube.com" {
		t.Errorf("first cookie domain = %q, want youtube.com (leading dot stripped)", first.Domain)
	}
	if !first.Secure {
		t.Error("first cookie should be Secure")
	}
	if first.Expires.IsZero() {
		t.Error("first cookie should carry its expiry")
	}
	second := jar[1]
	if !second.HttpOnly {
		t.Error("#HttpOnly_ prefixed record should be HttpOnly")
	}
	if second.Name != "__Secure-1PSIDTS" {
		t.Errorf("second cookie = %q", second.Name)
	}
}

func TestParseNetscapeEmptyFile(t *testing.T) {
	if _, err := parseNetscape([]byte("# Netscape HTTP Cookie File\n")); !errors.Is(err, cookies.ErrNoCookies) {
		t.Fatalf("parseNetscape = %v, want cookies.ErrNoCookies", err)
	}
}

func TestLoadCookiesFileJSONStore(t *testing.T) {
	// The fork's JSON store format (internal/cookies/store.go) must keep
	// working alongside Netscape.
	dir := t.TempDir()
	path := filepath.Join(dir, "cookies.json")
	body := `[{"name":"SAPISID","value":"json-secret","domain":".youtube.com","path":"/","secure":true,"http_only":true}]`
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	jar, err := loadCookiesFile(context.Background(), path)
	if err != nil {
		t.Fatalf("loadCookiesFile: %v", err)
	}
	if len(jar) != 1 || jar[0].Name != "SAPISID" || jar[0].Value != "json-secret" {
		t.Errorf("unexpected jar: %+v", jar)
	}
}

func TestLoadCookiesFileNetscape(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "cookies.txt")
	body := ".youtube.com\tTRUE\t/\tTRUE\t0\tSAPISID\tfrom-netscape\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	jar, err := loadCookiesFile(context.Background(), path)
	if err != nil {
		t.Fatalf("loadCookiesFile: %v", err)
	}
	if len(jar) != 1 || jar[0].Value != "from-netscape" {
		t.Errorf("unexpected jar: %+v", jar)
	}
}

func TestHeaderFromJarDeduplicates(t *testing.T) {
	jar := []*http.Cookie{
		{Name: "a", Value: "1"},
		{Name: "b", Value: "2"},
		{Name: "a", Value: "duplicate"},
	}
	got := headerFromJar(jar)
	if got != "a=1; b=2" {
		t.Errorf("headerFromJar = %q, want %q", got, "a=1; b=2")
	}
}

func TestReadPaste(t *testing.T) {
	jar, err := readPaste(strings.NewReader("SAPISID=secret; __Secure-3PAPISID=other"))
	if err != nil {
		t.Fatalf("readPaste: %v", err)
	}
	if len(jar) != 2 {
		t.Fatalf("got %d cookies, want 2", len(jar))
	}
	if _, err := readPaste(strings.NewReader("   ")); !errors.Is(err, ErrEmptyCookieHeader) {
		t.Errorf("readPaste(blank) = %v, want ErrEmptyCookieHeader", err)
	}
	if _, err := readPaste(nil); !errors.Is(err, ErrEmptyCookieHeader) {
		t.Errorf("readPaste(nil) = %v, want ErrEmptyCookieHeader", err)
	}
}
