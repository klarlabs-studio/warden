package cache

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"go.klarlabs.de/warden/internal/domain"
)

type testSigner struct{ priv ed25519.PrivateKey }

func newTestSigner(t *testing.T) testSigner {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	return testSigner{priv: priv}
}

func (s testSigner) PublicKey() string {
	return base64.StdEncoding.EncodeToString(s.priv.Public().(ed25519.PublicKey))
}
func (s testSigner) Algorithm() string { return domain.AlgorithmEd25519 }
func (s testSigner) Sign(p []byte) (string, error) {
	return base64.StdEncoding.EncodeToString(ed25519.Sign(s.priv, p)), nil
}

func gatePassFixture(now time.Time) (domain.GatePassQuery, domain.GatePass) {
	q := domain.GatePassQuery{Commit: "c1", Tree: "t1", Branch: "main", Remote: "origin", PushURL: "u1", PushBase: "b1", PolicyDigest: "p1"}
	return q, domain.GatePass{Commit: q.Commit, Tree: q.Tree, Branch: q.Branch, Remote: q.Remote, PushURL: q.PushURL,
		PushBase: q.PushBase, PolicyDigest: q.PolicyDigest, NoteBlob: "n1", CreatedAt: now}
}

// ADR 0016 §1.1: a saved pass is found for exactly its push, signed by this
// machine's key; a pass written for another key, or edited on disk, is not.
func TestGatePasses_SaveThenLookup(t *testing.T) {
	dir := t.TempDir()
	now := time.Now().UTC()
	signer := newTestSigner(t)
	store := OpenGatePasses(dir, "v1", signer)
	q, pass := gatePassFixture(now)
	if err := store.Save(pass); err != nil {
		t.Fatal(err)
	}
	got, ok := store.Lookup(q, now)
	if !ok || got.NoteBlob != "n1" || got.Signature == "" {
		t.Fatalf("lookup of the saved pass: ok %v, %+v", ok, got)
	}
	if _, ok := OpenGatePasses(dir, "v1", newTestSigner(t)).Lookup(q, now); ok {
		t.Error("a pass signed by another key must not be found")
	}
	if _, ok := OpenGatePasses(dir, "v2", signer).Lookup(q, now); ok {
		t.Error("a pass from another warden version must not be found")
	}
	if _, ok := OpenGatePasses(dir, "v1", nil).Lookup(q, now); ok {
		t.Error("without a signer nothing is found")
	}

	path := store.path(q.Branch, q.Remote)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var edited map[string]any
	if err := json.Unmarshal(raw, &edited); err != nil {
		t.Fatal(err)
	}
	edited["push_base"] = "b2"
	data, _ := json.Marshal(edited)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	q2 := q
	q2.PushBase = "b2"
	if _, ok := store.Lookup(q2, now); ok {
		t.Error("a pass edited on disk must not be found")
	}
	if entries, _ := filepath.Glob(filepath.Join(dir, "warden", "gate-passes", "gate-pass-*")); len(entries) != 0 {
		t.Errorf("temporary files left behind: %v", entries)
	}
}
