// Package auth implements ytm-cli's session lifecycle: storing login cookies
// in a chunked keyring vault with a file fallback, acquiring them from
// several sources (browser import, pasted header, cookies file, CDP),
// verifying them with one authenticated call, and keeping the session alive
// through proactive cookie rotation.
package auth

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/zalando/go-keyring"
)

const (
	// keyringService and keyringAccount name the primary storage slot. The
	// account doubles as the base name of every chunk entry, so all pieces of
	// one session sort together and can be enumerated for deletion.
	keyringService = "ytm-cli"
	keyringAccount = "google-session"

	// chunkSize keeps every keyring entry well under the Windows Credential
	// Manager's 2560-byte cap: the JSON header and entry-name overhead eat
	// the rest of the budget, so raw chunks stay conservative at 2000 bytes.
	chunkSize = 2000

	// maxVaultBytes refuses absurd header lengths so one corrupt keyring
	// entry cannot make Load allocate gigabytes.
	maxVaultBytes = 64 << 20

	// maxChunks bounds Delete's cleanup loop; a legitimate session needs far
	// fewer (maxVaultBytes/chunkSize pieces), so hitting the bound means the
	// header is corrupt and the loop must stop regardless.
	maxChunks = 1024

	// sessionFileRel is the file-fallback location under the user config
	// dir; sessionFilePerm/sessionDirPerm keep it private to the user —
	// the file holds raw session cookies.
	sessionFileRel  = "ytm-cli/session.json"
	sessionFilePerm = 0o600
	sessionDirPerm  = 0o700
)

// Storage backends reported by Vault.Source, so `auth status` can say where
// the session actually lives.
const (
	StorageKeyring = "keyring"
	StorageFile    = "file"
)

// ErrNoSession reports that the vault holds no usable session: nothing was
// ever stored, or what is stored cannot be parsed. Callers surface it as
// "run `ytm-cli auth login`".
var ErrNoSession = errors.New("no session stored")

// Vault persists the session blob. The primary backend is the system
// keyring (chunked, because Windows caps credential sizes); when the
// keyring is unavailable the vault transparently falls back to a 0600 file
// so a headless Linux box without a Secret Service can still log in.
//
// The keyring functions are fields rather than direct calls so tests can
// inject a fake store without touching the real OS keyring.
type Vault struct {
	set func(account, chunk string) error
	get func(account string) (string, error)
	del func(account string) error

	// configDir overrides os.UserConfigDir for the file fallback; tests
	// point it at a temp dir so no real user config is touched.
	configDir string

	// source records which backend last served a successful operation.
	source string
}

// NewVault returns a vault backed by the system keyring with an automatic
// file fallback when the platform has no usable keyring.
func NewVault() *Vault {
	return &Vault{
		set: func(account, chunk string) error { return keyring.Set(keyringService, account, chunk) },
		get: func(account string) (string, error) { return keyring.Get(keyringService, account) },
		del: func(account string) error { return keyring.Delete(keyringService, account) },
	}
}

// chunkAccount names entry i of the chunked payload: entry 0 is the header
// ("google-session"), entry i+1 is data chunk i ("google-session #2", …).
func chunkAccount(i int) string {
	if i == 0 {
		return keyringAccount
	}
	return fmt.Sprintf("%s #%d", keyringAccount, i+1)
}

// vaultHeader is entry 0's payload: the total length of the data that the
// following chunks reassemble to, so Load knows when it has everything and
// Delete knows how many entries to remove.
type vaultHeader struct {
	N int `json:"n"`
}

// chunksFor rounds the payload length up to a chunk count; zero-length
// payloads store only the header.
func chunksFor(n int) int {
	if n <= 0 {
		return 0
	}
	return (n + chunkSize - 1) / chunkSize
}

// parseHeader decodes and bounds-checks the header entry. Anything
// unparsable or out of range is treated as "no session" rather than
// trusted: a corrupt vault must fail closed.
func parseHeader(raw string) (int, error) {
	var header vaultHeader
	if err := json.Unmarshal([]byte(raw), &header); err != nil {
		return 0, ErrNoSession
	}
	if header.N <= 0 || header.N > maxVaultBytes {
		return 0, ErrNoSession
	}
	return header.N, nil
}

// Save stores data in the keyring as chunked entries, falling back to the
// file backend when the platform keyring refuses to work. ctx lets callers
// abandon a slow D-Bus round-trip.
func (v *Vault) Save(ctx context.Context, data []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if len(data) > maxVaultBytes {
		return fmt.Errorf("vault payload is %d bytes, over the %d byte limit", len(data), maxVaultBytes)
	}
	header, err := json.Marshal(vaultHeader{N: len(data)})
	if err != nil {
		return err
	}
	chunks := splitChunks(data)
	keyErr := v.saveKeyring(header, chunks)
	if keyErr == nil {
		v.source = StorageKeyring
		return nil
	}
	// Only a keyring that cannot work at all (unsupported platform, or the
	// backend's hard size limit meaning our chunking assumption is wrong)
	// demotes to the file; any other error is a real failure the user
	// should see instead of a silent storage downgrade.
	if !errors.Is(keyErr, keyring.ErrUnsupportedPlatform) && !errors.Is(keyErr, keyring.ErrSetDataTooBig) {
		return keyErr
	}
	if err := v.saveFile(data); err != nil {
		return fmt.Errorf("keyring unavailable (%w) and file fallback failed: %v", keyErr, err)
	}
	v.source = StorageFile
	return nil
}

// splitChunks cuts the payload into chunkSize pieces.
func splitChunks(data []byte) [][]byte {
	if len(data) == 0 {
		return nil
	}
	chunks := make([][]byte, 0, chunksFor(len(data)))
	for start := 0; start < len(data); start += chunkSize {
		end := start + chunkSize
		if end > len(data) {
			end = len(data)
		}
		chunks = append(chunks, data[start:end])
	}
	return chunks
}

// saveKeyring writes the header first (so a partial save still tells Load
// something is missing rather than serving stale data), then each chunk,
// and finally sweeps entries a previous larger save may have left behind.
func (v *Vault) saveKeyring(header []byte, chunks [][]byte) error {
	written := 0
	if err := v.set(chunkAccount(0), string(header)); err != nil {
		return fmt.Errorf("keyring header entry: %w", err)
	}
	written = 1
	for i, chunk := range chunks {
		if err := v.set(chunkAccount(i+1), string(chunk)); err != nil {
			// Roll back so no half-written session lingers in the keyring.
			for j := 0; j < written; j++ {
				_ = v.deleteEntry(j)
			}
			return fmt.Errorf("keyring chunk %d: %w", i+1, err)
		}
		written++
	}
	v.deleteExtra(written)
	return nil
}

// Load returns the stored payload, preferring the keyring and falling back
// to the file when the keyring is empty or unusable (a session saved while
// the keyring was down must still be found afterwards).
func (v *Vault) Load(ctx context.Context) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	data, keyErr := v.loadKeyring()
	if keyErr == nil {
		v.source = StorageKeyring
		return data, nil
	}
	data, fileErr := v.loadFile()
	if fileErr == nil {
		v.source = StorageFile
		return data, nil
	}
	// Neither backend holds a session. Prefer the most informative error:
	// a keyring that is broken-but-unreadable (session may be trapped in
	// it) beats a corrupt file, which beats a plain "never logged in".
	// A keyring that is simply empty or unsupported means "nothing
	// stored", same as a missing file.
	if keyErr != nil && !errors.Is(keyErr, keyring.ErrNotFound) &&
		!errors.Is(keyErr, keyring.ErrUnsupportedPlatform) &&
		!errors.Is(keyErr, ErrNoSession) {
		return nil, keyErr
	}
	if fileErr != nil && !errors.Is(fileErr, os.ErrNotExist) && !errors.Is(fileErr, ErrNoSession) {
		return nil, fileErr
	}
	if errors.Is(keyErr, ErrNoSession) || errors.Is(fileErr, ErrNoSession) {
		return nil, ErrNoSession // something is stored, but it is unreadable
	}
	return nil, ErrNoSession
}

// loadKeyring reassembles header + chunks. A missing chunk or a length
// mismatch means the payload is torn, which fails closed as ErrNoSession.
func (v *Vault) loadKeyring() ([]byte, error) {
	raw, err := v.get(chunkAccount(0))
	if err != nil {
		return nil, err
	}
	n, err := parseHeader(raw)
	if err != nil {
		return nil, err
	}
	out := make([]byte, 0, n)
	for i := 0; i < chunksFor(n); i++ {
		part, err := v.get(chunkAccount(i + 1))
		if err != nil {
			if errors.Is(err, keyring.ErrNotFound) {
				return nil, ErrNoSession
			}
			return nil, fmt.Errorf("keyring chunk %d: %w", i+1, err)
		}
		out = append(out, part...)
	}
	if len(out) != n {
		return nil, ErrNoSession
	}
	return out, nil
}

// loadFile reads the file fallback: a JSON envelope with the payload
// base64-encoded, so corruption (truncated write, hand edits) is detectable
// rather than silently served.
func (v *Vault) loadFile() ([]byte, error) {
	raw, err := os.ReadFile(v.FilePath())
	if err != nil {
		return nil, err
	}
	var stored struct {
		N    int    `json:"n"`
		Data string `json:"data"`
	}
	if err := json.Unmarshal(raw, &stored); err != nil {
		return nil, ErrNoSession
	}
	if stored.N <= 0 || stored.N > maxVaultBytes {
		return nil, ErrNoSession
	}
	data, err := base64.StdEncoding.DecodeString(stored.Data)
	if err != nil || len(data) != stored.N {
		return nil, ErrNoSession
	}
	return data, nil
}

// FilePath reports the file-fallback location (used by `auth logout` to
// confirm cleanup). Best-effort: an unavailable config dir yields "".
func (v *Vault) FilePath() string {
	dir := v.configDir
	if dir == "" {
		resolved, err := os.UserConfigDir()
		if err != nil {
			return ""
		}
		dir = resolved
	}
	return filepath.Join(dir, sessionFileRel)
}

// saveFile writes atomically: a temp file in the same directory (0600 from
// the start, so the session is never briefly world-readable) then rename,
// which cannot leave a half-written session behind on any POSIX system.
func (v *Vault) saveFile(data []byte) error {
	path := v.FilePath()
	if path == "" {
		return errors.New("no user config dir for the session file")
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, sessionDirPerm); err != nil {
		return err
	}
	stored, err := json.Marshal(struct {
		N    int    `json:"n"`
		Data string `json:"data"`
	}{N: len(data), Data: base64.StdEncoding.EncodeToString(data)})
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "session-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := func() { _ = os.Remove(tmpPath) }
	if err := tmp.Chmod(sessionFilePerm); err != nil {
		_ = tmp.Close()
		cleanup()
		return err
	}
	if _, err := tmp.Write(stored); err != nil {
		_ = tmp.Close()
		cleanup()
		return err
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		cleanup()
		return err
	}
	return nil
}

// Delete removes the session from BOTH backends and joins whatever failed.
// Attempting both unconditionally means a partially failed keyring wipe
// still reports the file cleanup, and vice versa — never lose one side's
// result to the other's error. A backend that simply has nothing counts as
// clean.
func (v *Vault) Delete(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	keyErr := v.deleteKeyring()
	fileErr := v.deleteFile()
	err := errors.Join(keyErr, fileErr)
	if err == nil {
		v.source = ""
	}
	return err
}

// deleteKeyring removes every chunk. The header gives the exact entry
// count for a normal delete; entries beyond it (stale leftovers from an
// interrupted save) are then probed until the first gap — entries are
// written contiguously, so a gap means nothing follows.
func (v *Vault) deleteKeyring() error {
	// A platform whose keyring is unsupported cannot hold any entry at
	// all, so there is nothing to clean up there (the file side still runs).
	if _, err := v.get(chunkAccount(0)); errors.Is(err, keyring.ErrUnsupportedPlatform) {
		return nil
	}
	limit := 0
	if raw, err := v.get(chunkAccount(0)); err == nil {
		if n, parseErr := parseHeader(raw); parseErr == nil {
			limit = chunksFor(n) + 1 // header entry + data chunks
		}
	}
	// An unreadable header leaves limit at 0, so the probe below starts at
	// entry 0 and sweeps whatever is there.
	var errs []error
	for i := 0; i < limit && i < maxChunks; i++ {
		if err := v.deleteEntry(i); err != nil {
			errs = append(errs, err)
		}
	}
	for i := limit; i < maxChunks; i++ {
		err := v.del(chunkAccount(i))
		if errors.Is(err, keyring.ErrNotFound) {
			break
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("keyring entry %q: %w", chunkAccount(i), err))
			break
		}
		// A stale entry was removed; keep probing for more.
	}
	return errors.Join(errs...)
}

// deleteEntry removes one known entry, tolerating it already being gone.
func (v *Vault) deleteEntry(i int) error {
	account := chunkAccount(i)
	if err := v.del(account); err != nil && !errors.Is(err, keyring.ErrNotFound) {
		return fmt.Errorf("keyring entry %q: %w", account, err)
	}
	return nil
}

// deleteExtra sweeps keyring entries past from, after a save that may have
// replaced a larger payload.
func (v *Vault) deleteExtra(from int) {
	for i := from; i < maxChunks; i++ {
		if err := v.del(chunkAccount(i)); err != nil {
			return // missing (nothing left) or unusable (already reported on save)
		}
	}
}

// deleteFile removes the fallback file; "never existed" is success.
func (v *Vault) deleteFile() error {
	path := v.FilePath()
	if path == "" {
		return nil
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("file session %s: %w", path, err)
	}
	return nil
}

// Source reports which backend last served a successful operation —
// "keyring" or "file" — for `auth status`. Empty until the first
// successful Save/Load.
func (v *Vault) Source() string {
	return v.source
}
