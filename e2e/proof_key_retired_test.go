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
