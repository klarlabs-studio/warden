package e2e

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.klarlabs.de/warden/internal/domain"
)

// #501, built to a known shape: the PR head P is proven under the tree key by
// a key that is then retired. The merge C verifies through P's proof when the
// caller pins that key as retired with its last_signed at P, and not when the
// bound stops before P. Trust comes only from the pins: a roster in the
// working tree that names the old key changes nothing.
func TestGoldenFleet_TreeProofHonoursAPinnedRetiredKey(t *testing.T) {
	t.Parallel()
	g, p, c, oldKey := upToDateMerge(t, "hooks: { pre_push: true }\nsteps: { pre_push: [lint, test] }\ncommands: { lint: \"true\", test: \"true\" }\nrules: []\n", nil)
	pub, _, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	newKey := domain.KeyFingerprint(base64.StdEncoding.EncodeToString(pub))
	beforeP := g.revParse(p + "^")
	tree := []string{"--proof-key", "tree", "--branch", "main", "--runner", "golden"}

	type out struct {
		treeVerifyOut
		RetiredKeys []struct {
			Key        string `json:"key"`
			LastSigned string `json:"last_signed"`
		} `json:"retired_keys"`
	}
	verify := func(args ...string) (out, int) {
		t.Helper()
		raw, code := g.warden(append(append([]string{"verify", "--commit", c, "--json"}, tree...), args...)...)
		var v out
		if err := json.Unmarshal([]byte(raw), &v); err != nil {
			t.Fatalf("verify %v: %v\n%s", args, err, raw)
		}
		return v, code
	}
	reasons := func(v out) string {
		var all []string
		for _, r := range v.TreeRefusals {
			all = append(all, r.Reasons...)
		}
		return strings.Join(all, "; ")
	}

	if v, code := verify("--key", newKey); code != 1 || v.Validated || !strings.Contains(reasons(v), "not signed by a pinned key") {
		t.Errorf("the old key unpinned: %d %+v", code, v)
	}
	v, code := verify("--key", newKey, "--retired-key", oldKey+"@"+p)
	if code != 0 || !v.Validated || v.ProvenCommit != p {
		t.Fatalf("pinned retired at P: %d %+v, want C proven through %s", code, v, p[:12])
	}
	if len(v.RetiredKeys) != 1 || v.RetiredKeys[0].Key != oldKey || v.RetiredKeys[0].LastSigned != p {
		t.Errorf("--json must report the pinned retired key: %+v", v.RetiredKeys)
	}
	if v, code := verify("--key", newKey, "--retired-key", oldKey+"@"+beforeP); code != 1 || v.Validated || !strings.Contains(reasons(v), "is not its last_signed") {
		t.Errorf("bound before P: %d %+v", code, v)
	}

	// A working-tree roster trusting the old key is not a source of trust
	// for reuse, with or without --key: only the pins count.
	cfg, err := os.ReadFile(filepath.Join(g.dir, ".warden.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	g.writeFile(".warden.yaml", string(cfg)+"trusted_keys: [\""+oldKey+"\"]\n")
	if v, code := verify("--retired-key", oldKey+"@"+beforeP); code != 1 || v.Validated {
		t.Errorf("only a retired key pinned, past its bound, with the old key on the checkout's roster: %d %+v", code, v)
	}
	if v, code := verify("--retired-key", oldKey+"@"+p); code != 0 || !v.Validated {
		t.Errorf("only a retired key pinned, within its bound: %d %+v", code, v)
	}
}

// #503, same shape: P's own note is signed by a key that is then retired.
// The commit key (verify --commit, attest, verify --range) trusts it exactly
// where the caller pins the key as retired with a bound at P or after, and
// nowhere else. Pins replace the roster: a working-tree roster that trusts
// the old key outright changes nothing once anything is pinned, and a
// retired key that signed nothing here vouches for nothing on its own.
func TestGoldenFleet_CommitKeyHonoursAPinnedRetiredKey(t *testing.T) {
	t.Parallel()
	g, p, _, oldKey := upToDateMerge(t, "steps: { pre_push: [lint, test] }\ncommands: { lint: \"true\", test: \"true\" }\nrules: []\n", nil)
	pub, _, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	newKey := domain.KeyFingerprint(base64.StdEncoding.EncodeToString(pub))
	beforeP := g.revParse(p + "^")
	within, past := oldKey+"@"+p, oldKey+"@"+beforeP

	verify := func(args ...string) int {
		t.Helper()
		_, code := g.warden(append([]string{"verify", "--commit", p, "--require-signed", "--quiet"}, args...)...)
		return code
	}
	for _, tc := range []struct {
		name string
		args []string
		want int
	}{
		{"pinned key only", []string{"--key", newKey}, 1},
		{"retired key pinned at P", []string{"--key", newKey, "--retired-key", within}, 0},
		{"retired key pinned before P", []string{"--key", newKey, "--retired-key", past}, 1},
		{"only the retired key pinned, at P", []string{"--retired-key", within}, 0},
		{"only an unrelated retired key pinned", []string{"--retired-key", newKey + "@" + p}, 1},
	} {
		if code := verify(tc.args...); code != tc.want {
			t.Errorf("verify --commit P %s: exit %d, want %d", tc.name, code, tc.want)
		}
	}
	raw, code := g.warden("verify", "--commit", p, "--json", "--key", newKey, "--retired-key", within)
	var v struct {
		Validated   bool `json:"validated"`
		RetiredKeys []struct {
			Key        string `json:"key"`
			LastSigned string `json:"last_signed"`
		} `json:"retired_keys"`
	}
	if err := json.Unmarshal([]byte(raw), &v); err != nil || code != 0 || !v.Validated ||
		len(v.RetiredKeys) != 1 || v.RetiredKeys[0].Key != oldKey || v.RetiredKeys[0].LastSigned != p {
		t.Errorf("--json must validate and name the pinned retired key: %d %v %s", code, err, raw)
	}

	attested := func(args ...string) bool {
		t.Helper()
		raw, code := g.warden(append([]string{"attest", "--commit", p}, args...)...)
		var st struct {
			Predicate struct {
				Verification struct {
					Trusted bool `json:"trusted"`
				} `json:"verification"`
			} `json:"predicate"`
		}
		if err := json.Unmarshal([]byte(raw), &st); code != 0 || err != nil {
			t.Fatalf("attest %v: %d %v\n%s", args, code, err, raw)
		}
		return st.Predicate.Verification.Trusted
	}
	if !attested("--key", newKey, "--retired-key", within) {
		t.Error("attest: a note within the pinned bound must read trusted")
	}
	if attested("--key", newKey, "--retired-key", past) {
		t.Error("attest: a note past the pinned bound must not read trusted")
	}

	rng := func(retired string) int {
		t.Helper()
		_, code := g.warden("verify", "--range", beforeP+".."+p, "--require-signed", "--key", newKey, "--retired-key", retired)
		return code
	}
	if code := rng(within); code != 0 {
		t.Errorf("verify --range with the retired key pinned at P: exit %d", code)
	}
	if code := rng(past); code != 1 {
		t.Errorf("verify --range with the retired key pinned before P: exit %d", code)
	}

	// A working-tree roster that trusts the old key outright: without pins
	// it decides, with any pin it is not read.
	cfg, err := os.ReadFile(filepath.Join(g.dir, ".warden.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	g.writeFile(".warden.yaml", string(cfg)+"trusted_keys: [\""+oldKey+"\"]\n")
	if code := verify(); code != 0 {
		t.Fatalf("fixture: the roster must trust the old key when nothing is pinned: exit %d", code)
	}
	if code := verify("--retired-key", past); code != 1 {
		t.Errorf("a pinned retired key past its bound, with the old key on the checkout's roster: exit %d, want 1", code)
	}
	if attested("--retired-key", past) {
		t.Error("attest: the checkout's roster must not be read once a retired key is pinned")
	}
}

// Review of #510: with only a retired key pinned, an empty --key must not
// come to mean "any signer". P's note is rewritten unsigned, and re-signed by
// a key nobody pinned; under a retired-key-only pin bound at P, both are
// refused by the commit key and by --range, with and without
// --require-signed. P's real note under the same pin passes, so each refusal
// is about the signer, not the bound.
func TestGoldenFleet_ARetiredOnlyPinTrustsNoOtherSigner(t *testing.T) {
	t.Parallel()
	g, p, _, oldKey := upToDateMerge(t, "steps: { pre_push: [lint, test] }\ncommands: { lint: \"true\", test: \"true\" }\nrules: []\n", nil)
	g.git("checkout", "-q", p)
	original := g.readNote()
	var rec domain.RunRecord
	if err := json.Unmarshal([]byte(original), &rec); err != nil {
		t.Fatal(err)
	}
	unsigned := rec
	unsigned.PublicKey, unsigned.Signature, unsigned.Algorithm = "", "", ""
	stranger := rec
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	stranger.PublicKey, stranger.Signature = base64.StdEncoding.EncodeToString(pub), ""
	payload, err := stranger.SigningPayload()
	if err != nil {
		t.Fatal(err)
	}
	stranger.Signature = base64.StdEncoding.EncodeToString(ed25519.Sign(priv, payload))
	if !stranger.VerifySignature() || stranger.SignerFingerprint() == oldKey {
		t.Fatal("fixture: the stranger's note must verify under a key other than the retired one")
	}
	setNote := func(body string) {
		t.Helper()
		g.git("notes", "--ref=warden", "add", "-f", "-m", body, p)
	}
	encode := func(r domain.RunRecord) string {
		t.Helper()
		b, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}

	pin := []string{"--retired-key", oldKey + "@" + p}
	checks := map[string][]string{
		"verify --commit":                  append([]string{"verify", "--commit", p, "--quiet"}, pin...),
		"verify --commit --require-signed": append([]string{"verify", "--commit", p, "--quiet", "--require-signed"}, pin...),
		"verify --range":                   append([]string{"verify", "--range", p + "^.." + p, "--quiet"}, pin...),
		"verify --range --require-signed":  append([]string{"verify", "--range", p + "^.." + p, "--quiet", "--require-signed"}, pin...),
	}
	for name, args := range checks {
		setNote(original)
		if out, code := g.warden(args...); code != 0 {
			t.Fatalf("control: %s on P's own note, signed by the pinned retired key: exit %d\n%s", name, code, out)
		}
	}
	for variant, body := range map[string]string{"unsigned": encode(unsigned), "signed by a stranger": encode(stranger)} {
		setNote(body)
		for name, args := range checks {
			if out, code := g.warden(args...); code != 1 {
				t.Errorf("%s note, %s with only a retired key pinned: exit %d, want 1\n%s", variant, name, code, out)
			}
		}
	}
}
