package cache

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"go.klarlabs.de/warden/internal/application"
	"go.klarlabs.de/warden/internal/domain"
)

// GatePasses stores this machine's signed gate passes (ADR 0016) under
// .git/warden/gate-passes, one file per branch and remote. A write is atomic
// (a temporary file renamed into place), so two racing writers cost a miss,
// never a pass that matches the wrong push. Every failure is a miss: the gate
// then runs, as it would without the store.
type GatePasses struct {
	dir     string
	signer  application.Signer
	version string
	binary  string
}

// OpenGatePasses returns the gate-pass store of the repository whose git dir
// is gitDir. Passes are signed and checked with signer; a nil signer, or a
// binary whose digest cannot be read, stores and finds nothing.
func OpenGatePasses(gitDir, version string, signer application.Signer) *GatePasses {
	return &GatePasses{dir: filepath.Join(gitDir, "warden", "gate-passes"), signer: signer, version: version, binary: predictionExecutableDigest()}
}

func (g *GatePasses) path(branch, remote string) string {
	key := domain.DigestBytes([]byte(remote + "\x00" + branch))
	return filepath.Join(g.dir, strings.TrimPrefix(key, "sha256:")+".json")
}

func (g *GatePasses) usable() bool { return g != nil && g.signer != nil && g.binary != "" }

// Lookup returns the stored pass for q's branch and remote when it matches q
// exactly (domain.GatePass.Matches) at now.
func (g *GatePasses) Lookup(q domain.GatePassQuery, now time.Time) (domain.GatePass, bool) {
	if !g.usable() {
		return domain.GatePass{}, false
	}
	f, err := openRegular(g.path(q.Branch, q.Remote))
	if err != nil {
		return domain.GatePass{}, false
	}
	defer func() { _ = f.Close() }()
	raw, err := io.ReadAll(io.LimitReader(f, (1<<20)+1))
	if err != nil || len(raw) > 1<<20 {
		return domain.GatePass{}, false
	}
	var pass domain.GatePass
	if json.Unmarshal(raw, &pass) != nil {
		return domain.GatePass{}, false
	}
	if !pass.Matches(q, g.binary, g.version, g.signer.PublicKey(), g.signer.Algorithm(), now) {
		return domain.GatePass{}, false
	}
	return pass, true
}

// Save fills in what identifies this machine and binary, signs the pass and
// stores it in place of the branch's previous one.
func (g *GatePasses) Save(pass domain.GatePass) error {
	if !g.usable() {
		return errNoGatePassStore
	}
	pass.Purpose, pass.Version = domain.GatePassPurpose, 1
	pass.BinaryDigest, pass.WardenVersion = g.binary, g.version
	pass.PublicKey, pass.Algorithm, pass.Signature = g.signer.PublicKey(), g.signer.Algorithm(), ""
	payload, err := pass.SigningPayload()
	if err != nil {
		return err
	}
	if pass.Signature, err = g.signer.Sign(payload); err != nil {
		return err
	}
	data, err := json.Marshal(pass)
	if err != nil {
		return err
	}
	if err := realDir(g.dir); err != nil {
		return err
	}
	f, err := os.CreateTemp(g.dir, "gate-pass-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(f.Name()) }()
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), g.path(pass.Branch, pass.Remote))
}

type gatePassError string

func (e gatePassError) Error() string { return string(e) }

const errNoGatePassStore = gatePassError("no gate-pass store: no signer, or the warden binary could not be read")

// PublicKey is the key passes in this store are signed and checked with.
func (g *GatePasses) PublicKey() string {
	if g == nil || g.signer == nil {
		return ""
	}
	return g.signer.PublicKey()
}
