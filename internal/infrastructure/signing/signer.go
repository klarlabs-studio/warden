// Package signing provides warden's ed25519 provenance signer: a per-machine
// keypair, generated on first use and persisted under the user config dir, that
// signs passing pre-push run records so CI can verify not just that a chain is
// intact but that a trusted key produced it (§9).
package signing

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"go.klarlabs.de/warden/internal/domain"
)

// keyFile is the seed file name under the warden config dir. It holds the
// base64 ed25519 seed (32 bytes) and nothing else, mode 0600.
const keyFile = "signing.key"

// Signer holds a loaded ed25519 keypair and satisfies application.Signer.
type Signer struct {
	priv   ed25519.PrivateKey
	pubB64 string
}

// DefaultDir is warden's per-user config directory (e.g.
// ~/Library/Application Support/warden or ~/.config/warden), where the signing
// key lives. WARDEN_CONFIG_DIR overrides it, chiefly for tests and CI.
func DefaultDir() (string, error) {
	if dir := os.Getenv("WARDEN_CONFIG_DIR"); dir != "" {
		return dir, nil
	}
	base, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("locate user config dir: %w", err)
	}
	return filepath.Join(base, "warden"), nil
}

// Algorithm identifies warden's own per-machine scheme. It is the empty string
// so that a record written by this signer is byte-identical to one written
// before the field existed — see domain.RunRecord.Algorithm.
func (s *Signer) Algorithm() string { return domain.AlgorithmEd25519 }

// Load returns the signer for dir, generating and persisting a fresh keypair on
// first use. The key file is created 0600 inside dir (0700).
//
// First use can race: two warden processes started together on a machine
// with no key yet (two worktrees' hooks or watchers, parallel jobs sharing a
// config dir) both find none. The key file therefore appears atomically and
// exactly once (create), and every process that lost the race loads the
// winner's key: none reads a half-written file, and none signs with a key
// that exists nowhere.
func Load(dir string) (*Signer, error) {
	path := filepath.Join(dir, keyFile)
	raw, err := readKeyFile(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return generate(dir, path)
	case err != nil:
		return nil, fmt.Errorf("read signing key: %w", err)
	}
	return parseSeed(path, raw)
}

// readKeyFile reads the key file. A file that exists but is still empty or
// short is one another process is writing (create, the fallback when the
// filesystem has no hard links): it is read again for a moment before it is
// taken as what it holds.
func readKeyFile(path string) ([]byte, error) {
	raw, err := os.ReadFile(path)
	for i := 0; err == nil && len(strings.TrimSpace(string(raw))) < seedB64Len && i < 50; i++ {
		time.Sleep(20 * time.Millisecond)
		raw, err = os.ReadFile(path)
	}
	return raw, err
}

// seedB64Len is the length of a base64 ed25519 seed.
var seedB64Len = base64.StdEncoding.EncodedLen(ed25519.SeedSize)

func parseSeed(path string, raw []byte) (*Signer, error) {
	seed, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(raw)))
	if err != nil || len(seed) != ed25519.SeedSize {
		return nil, fmt.Errorf("signing key at %s is malformed", path)
	}
	return fromSeed(ed25519.NewKeyFromSeed(seed)), nil
}

// generate mints a new keypair and makes it the key file, unless another
// process made one first, in which case that key is the machine's and is
// returned instead. The seed is written whole to a private temporary file
// and hard-linked into place: the link either creates the key file with its
// full content or fails because the file exists. A filesystem without hard
// links gets an exclusive create, whose brief empty window readKeyFile
// waits out.
func generate(dir, path string) (*Signer, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("create config dir: %w", err)
	}
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("generate signing key: %w", err)
	}
	content := []byte(base64.StdEncoding.EncodeToString(priv.Seed()) + "\n")
	created, err := createOnce(dir, path, content)
	if err != nil {
		return nil, fmt.Errorf("write signing key: %w", err)
	}
	if !created {
		raw, err := readKeyFile(path)
		if err != nil {
			return nil, fmt.Errorf("read signing key: %w", err)
		}
		return parseSeed(path, raw)
	}
	return fromSeed(priv), nil
}

// linkFile is os.Link; a test replaces it to exercise the no-hard-link path.
var linkFile = os.Link

// createOnce makes path hold content if it does not exist yet, atomically,
// and reports whether this call created it.
func createOnce(dir, path string, content []byte) (bool, error) {
	tmp, err := os.CreateTemp(dir, ".signing.key.*")
	if err != nil {
		return false, err
	}
	tmpPath := tmp.Name()
	defer func() { _ = os.Remove(tmpPath) }()
	_, werr := tmp.Write(content)
	serr := tmp.Sync()
	cerr := tmp.Close()
	if err := errors.Join(werr, serr, cerr); err != nil {
		return false, err
	}
	err = linkFile(tmpPath, path)
	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, fs.ErrExist):
		return false, nil
	}
	// No hard links here: create the key file exclusively instead.
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, fs.ErrExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	_, werr = f.Write(content)
	serr = f.Sync()
	cerr = f.Close()
	return true, errors.Join(werr, serr, cerr)
}

func fromSeed(priv ed25519.PrivateKey) *Signer {
	pub := priv.Public().(ed25519.PublicKey)
	return &Signer{priv: priv, pubB64: base64.StdEncoding.EncodeToString(pub)}
}

// PublicKey returns the base64 ed25519 public key that verifies this signer.
func (s *Signer) PublicKey() string { return s.pubB64 }

// Fingerprint is the short, stable identifier to pin as a trusted signer.
func (s *Signer) Fingerprint() string { return domain.KeyFingerprint(s.pubB64) }

// Sign returns a base64 ed25519 signature over payload.
func (s *Signer) Sign(payload []byte) (string, error) {
	sig := ed25519.Sign(s.priv, payload)
	return base64.StdEncoding.EncodeToString(sig), nil
}
