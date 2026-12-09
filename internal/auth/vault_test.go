package auth

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zalando/go-keyring"
)

// fakeKeyring wires a Vault to an in-memory store so chunking, deletion,
// and fallback behavior are tested without touching the real OS keyring.
func fakeKeyring(t *testing.T) (*Vault, map[string]string) {
	t.Helper()
	store := map[string]string{}
	vault := NewVault()
	vault.set = func(account, chunk string) error {
		store[account] = chunk
		return nil
	}
	vault.get = func(account string) (string, error) {
		chunk, ok := store[account]
		if !ok {
			return "", keyring.ErrNotFound
		}
		return chunk, nil
	}
	vault.del = func(account string) error {
		if _, ok := store[account]; !ok {
			return keyring.ErrNotFound
		}
		delete(store, account)
		return nil
	}
	return vault, store
}

// unsupportedKeyring forces the file fallback, as on a platform with no
// Secret Service.
func unsupportedKeyring(vault *Vault) {
	vault.set = func(string, string) error { return keyring.ErrUnsupportedPlatform }
	vault.get = func(string) (string, error) { return "", keyring.ErrUnsupportedPlatform }
	vault.del = func(string) error { return keyring.ErrUnsupportedPlatform }
}

// testPayload builds n deterministic bytes that cannot accidentally
// reassemble from the wrong chunks.
func testPayload(n int) []byte {
	payload := make([]byte, 0, n)
	for i := 0; len(payload) < n; i++ {
		payload = append(payload, []byte(fmt.Sprintf("cookie-part-%04d;", i))...)
	}
	return payload[:n]
}

func TestVaultChunkingRoundTrip(t *testing.T) {
	vault, store := fakeKeyring(t)
	// >5000 bytes forces at least three 2000-byte chunks.
	payload := testPayload(5003)

	if err := vault.Save(context.Background(), payload); err != nil {
		t.Fatalf("Save: %v", err)
	}

	// Header entry + ceil(5003/2000) = 3 chunks.
	const wantEntries = 4
	if len(store) != wantEntries {
		t.Errorf("stored %d entries, want %d (%v)", len(store), wantEntries, store)
	}
	var header struct {
		N int `json:"n"`
	}
	if err := json.Unmarshal([]byte(store[chunkAccount(0)]), &header); err != nil {
		t.Fatalf("header entry not JSON: %v", err)
	}
	if header.N != len(payload) {
		t.Errorf("header n=%d, want %d", header.N, len(payload))
	}
	for account, chunk := range store {
		if account == chunkAccount(0) {
			continue
		}
		if len(chunk) > chunkSize {
			t.Errorf("chunk %q is %d bytes, over the %d cap", account, len(chunk), chunkSize)
		}
	}

	got, err := vault.Load(context.Background())
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !bytes.Equal(got, payload) {
		t.Errorf("round-trip mismatch: got %d bytes, want %d", len(got), len(payload))
	}
	if vault.Source() != StorageKeyring {
		t.Errorf("Source() = %q, want %q", vault.Source(), StorageKeyring)
	}
}

func TestVaultDeleteRemovesAllChunks(t *testing.T) {
	vault, store := fakeKeyring(t)
	if err := vault.Save(context.Background(), testPayload(5003)); err != nil {
		t.Fatalf("Save: %v", err)
	}
	if len(store) < 3 {
		t.Fatalf("expected multiple chunks, got %d entries", len(store))
	}
	if err := vault.Delete(context.Background()); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if len(store) != 0 {
		t.Errorf("store still holds %d entries after Delete: %v", len(store), store)
	}
	if _, err := vault.Load(context.Background()); !errors.Is(err, ErrNoSession) {
		t.Errorf("Load after Delete = %v, want ErrNoSession", err)
	}
}

func TestVaultSaveSweepsStaleChunks(t *testing.T) {
	vault, store := fakeKeyring(t)
	if err := vault.Save(context.Background(), testPayload(5600)); err != nil {
		t.Fatalf("Save big: %v", err)
	}
	small := testPayload(100)
	if err := vault.Save(context.Background(), small); err != nil {
		t.Fatalf("Save small: %v", err)
	}
	// The old 3-chunk payload must not linger past the new 1-chunk one.
	if len(store) != 2 {
		t.Errorf("store holds %d entries after shrink, want 2: %v", len(store), store)
	}
	got, err := vault.Load(context.Background())
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !bytes.Equal(got, small) {
		t.Errorf("Load returned %d bytes, want the shrunk payload of %d", len(got), len(small))
	}
}

func TestVaultFileFallback0600(t *testing.T) {
	vault := NewVault()
	unsupportedKeyring(vault)
	vault.configDir = t.TempDir()
	payload := testPayload(5003)

	if err := vault.Save(context.Background(), payload); err != nil {
		t.Fatalf("Save: %v", err)
	}
	if vault.Source() != StorageFile {
		t.Errorf("Source() = %q, want %q", vault.Source(), StorageFile)
	}
	path := vault.FilePath()
	if filepath.Base(path) != "session.json" {
		t.Errorf("FilePath() = %q, want session.json", path)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat session file: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Errorf("session file mode = %o, want 600", perm)
	}
	// The temp+rename write must leave no partial file behind.
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		t.Fatalf("readdir: %v", err)
	}
	for _, entry := range entries {
		if entry.Name() != "session.json" {
			t.Errorf("unexpected leftover file %q", entry.Name())
		}
	}

	got, err := vault.Load(context.Background())
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !bytes.Equal(got, payload) {
		t.Errorf("file round-trip mismatch: got %d bytes, want %d", len(got), len(payload))
	}

	if err := vault.Delete(context.Background()); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("session file still present after Delete: %v", err)
	}
	if _, err := vault.Load(context.Background()); !errors.Is(err, ErrNoSession) {
		t.Errorf("Load after Delete = %v, want ErrNoSession", err)
	}
}

func TestVaultLoadPrefersKeyringButFindsFile(t *testing.T) {
	// A session saved while the keyring was down must be found after the
	// keyring starts working again (fallback is transparent to Load).
	broken := NewVault()
	unsupportedKeyring(broken)
	broken.configDir = t.TempDir()
	payload := testPayload(64)
	if err := broken.Save(context.Background(), payload); err != nil {
		t.Fatalf("Save: %v", err)
	}

	healthy, _ := fakeKeyring(t)
	healthy.configDir = broken.configDir
	got, err := healthy.Load(context.Background())
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !bytes.Equal(got, payload) {
		t.Errorf("Load = %d bytes, want the file fallback payload", len(got))
	}
	if healthy.Source() != StorageFile {
		t.Errorf("Source() = %q, want %q", healthy.Source(), StorageFile)
	}
}

func TestVaultCorruptOrEmptyIsErrNoSession(t *testing.T) {
	t.Run("empty keyring", func(t *testing.T) {
		vault, _ := fakeKeyring(t)
		if _, err := vault.Load(context.Background()); !errors.Is(err, ErrNoSession) {
			t.Errorf("Load = %v, want ErrNoSession", err)
		}
	})

	t.Run("corrupt header", func(t *testing.T) {
		vault, store := fakeKeyring(t)
		store[chunkAccount(0)] = "not-json"
		if _, err := vault.Load(context.Background()); !errors.Is(err, ErrNoSession) {
			t.Errorf("Load = %v, want ErrNoSession", err)
		}
	})

	t.Run("header without chunks", func(t *testing.T) {
		vault, store := fakeKeyring(t)
		store[chunkAccount(0)] = `{"n":4000}`
		if _, err := vault.Load(context.Background()); !errors.Is(err, ErrNoSession) {
			t.Errorf("Load = %v, want ErrNoSession", err)
		}
	})

	t.Run("absurd header length", func(t *testing.T) {
		vault, store := fakeKeyring(t)
		store[chunkAccount(0)] = fmt.Sprintf(`{"n":%d}`, maxVaultBytes+1)
		if _, err := vault.Load(context.Background()); !errors.Is(err, ErrNoSession) {
			t.Errorf("Load = %v, want ErrNoSession", err)
		}
	})

	t.Run("corrupt fallback file", func(t *testing.T) {
		vault := NewVault()
		unsupportedKeyring(vault)
		vault.configDir = t.TempDir()
		if err := os.MkdirAll(filepath.Dir(vault.FilePath()), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(vault.FilePath(), []byte("garbage"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := vault.Load(context.Background()); !errors.Is(err, ErrNoSession) {
			t.Errorf("Load = %v, want ErrNoSession", err)
		}
	})

	t.Run("empty fallback file", func(t *testing.T) {
		vault := NewVault()
		unsupportedKeyring(vault)
		vault.configDir = t.TempDir()
		if err := os.MkdirAll(filepath.Dir(vault.FilePath()), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(vault.FilePath(), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := vault.Load(context.Background()); !errors.Is(err, ErrNoSession) {
			t.Errorf("Load = %v, want ErrNoSession", err)
		}
	})
}

func TestVaultSaveRejectsOversizedPayload(t *testing.T) {
	vault, _ := fakeKeyring(t)
	err := vault.Save(context.Background(), make([]byte, maxVaultBytes+1))
	if err == nil {
		t.Fatal("Save accepted an oversized payload")
	}
	if strings.Contains(err.Error(), "cookie") {
		t.Errorf("error should not echo payload content: %v", err)
	}
}

func TestSessionEnvelopeRoundTrip(t *testing.T) {
	vault, _ := fakeKeyring(t)
	session := Session{
		Source:  string(SourceImport),
		Browser: "chrome",
		Profile: "Default",
		Account: "Test User",
		Cookies: "SAPISID=secret; __Secure-1PAPISID=also-secret",
	}
	if err := SaveSession(context.Background(), vault, session); err != nil {
		t.Fatalf("SaveSession: %v", err)
	}
	got, err := LoadSession(context.Background(), vault)
	if err != nil {
		t.Fatalf("LoadSession: %v", err)
	}
	if got.Account != session.Account || got.Source != session.Source ||
		got.Browser != session.Browser || got.Cookies != session.Cookies {
		t.Errorf("envelope mismatch: %+v", got)
	}
	if got.SavedAt.IsZero() {
		t.Error("SaveSession did not stamp SavedAt")
	}

	// A vault whose payload is not a session envelope reads as no session.
	if err := vault.Save(context.Background(), []byte("not an envelope")); err != nil {
		t.Fatalf("Save: %v", err)
	}
	if _, err := LoadSession(context.Background(), vault); !errors.Is(err, ErrNoSession) {
		t.Errorf("LoadSession = %v, want ErrNoSession", err)
	}
}
