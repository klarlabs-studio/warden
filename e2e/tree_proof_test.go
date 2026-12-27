package e2e

import (
	"encoding/json"
	"strings"
	"testing"

	"go.klarlabs.de/warden/internal/domain"
)

type treeVerifyOut struct {
	Validated    bool   `json:"validated"`
	ProofKey     string `json:"proof_key"`
	ProvenCommit string `json:"proven_commit"`
	Commit       string `json:"commit"`
	TreeRefusals []struct {
		Commit  string   `json:"commit"`
		Reasons []string `json:"reasons"`
	} `json:"tree_refusals"`
}

// upToDateMerge builds the shape ADR 0010 exists for: a PR head P proven on
// its branch under the tree key, then merged into an unmoved main with
// --no-ff, so the merge commit C has P's exact tree and no note. It returns
// P, C and the fingerprint of the key that signed P's proof.
func upToDateMerge(t *testing.T, cfg string, files map[string]string) (g *goldenRepo, p, c, key string) {
	t.Helper()
	g = newGoldenRepo(t)
	for name, body := range files {
		g.writeFile(name, body)
		g.git("add", name)
	}
	g.commitConfig(cfg)
	g.git("push", "--no-verify", "origin", "main")
	g.git("checkout", "-b", "feature")
	g.writeFile("feature.txt", "the change\n")
	g.git("add", "feature.txt")
	g.git("commit", "--no-verify", "-m", "the PR head")
	p = g.revParse("HEAD")

	if out, code := g.warden("run", "pre-push", "--attest-only", "--proof-key", "tree", "--runner", "golden"); code != 0 {
		t.Fatalf("prove P: %d %s", code, out)
	}
	var rec domain.RunRecord
	if err := json.Unmarshal([]byte(g.readNote()), &rec); err != nil {
		t.Fatal(err)
	}
	if rec.TreeScope == nil || !rec.TreeScopeSigned() || !rec.VerifySignature() {
		t.Fatalf("P's note must carry a signed tree scope beside a verifying record: %+v", rec.TreeScope)
	}

	g.git("checkout", "main")
	g.git("merge", "--no-ff", "--no-verify", "-m", "merge the PR", "feature")
	c = g.revParse("HEAD")
	if g.revParse(c+"^{tree}") != g.revParse(p+"^{tree}") {
		t.Fatal("fixture: an up-to-date merge must reproduce the PR head's tree")
	}
	return g, p, c, rec.SignerFingerprint()
}

func (g *goldenRepo) verifyTree(c, key string, extra ...string) (treeVerifyOut, int) {
	g.t.Helper()
	args := append([]string{"verify", "--commit", c, "--json", "--key", key}, extra...)
	out, code := g.warden(args...)
	var v treeVerifyOut
	if err := json.Unmarshal([]byte(out), &v); err != nil {
		g.t.Fatalf("verify %v: %v\n%s", extra, err, out)
	}
	return v, code
}

// The merge commit verifies through the PR head's proof under the tree key,
// naming P, and only under the tree key.
func TestGoldenFleet_TreeProofCoversAnUpToDateMerge(t *testing.T) {
	t.Parallel()
	g, p, c, key := upToDateMerge(t, "hooks: { pre_push: true }\nsteps: { pre_push: [lint, test] }\ncommands: { lint: \"true\", test: \"true\" }\nrules: []\n", nil)

	if v, code := g.verifyTree(c, key); code != 1 || v.Validated {
		t.Fatalf("the default proof key accepted another commit's proof: %d %+v", code, v)
	}
	v, code := g.verifyTree(c, key, "--proof-key", "tree", "--branch", "main", "--runner", "golden")
	if code != 0 || !v.Validated || v.ProofKey != "tree" || v.ProvenCommit != p || v.Commit != c {
		t.Fatalf("tree key: %d %+v, want C validated through %s", code, v, p)
	}
	// An older verifier sees P's note as P's proof and nothing else: covered
	// in the domain and service tests, where the field is stripped.
}

// Each of these keeps the merge commit unverified, and says why.
func TestGoldenFleet_TreeProofRefusals(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		cfg    string
		files  map[string]string
		args   []string
		reason string
	}{
		"a commit-scoped step": {
			cfg:    "hooks: { pre_push: true }\nsteps: { pre_push: [credentials, lint] }\ncommands: { lint: \"true\" }\nrules: []\n",
			reason: "commit-scoped steps: credentials",
		},
		"a rule that matches only the merged branch": {
			cfg:    "hooks: { pre_push: true }\nsteps: { pre_push: [lint] }\ncommands: { lint: \"true\" }\nrules:\n  - match: { branch: main }\n    then: { require_approval: true }\n",
			reason: "fingerprint differs: policy",
		},
		"a script that may read the branch": {
			// Stricter on main than anywhere else: it passes on the feature
			// branch, and its pass must not be carried onto the merge on main.
			cfg:    "hooks: { pre_push: true }\nsteps: { pre_push: [check] }\ncommands: { check: \"sh ./check.sh\" }\nrules: []\n",
			files:  map[string]string{"check.sh": "if [ \"$WARDEN_BRANCH\" = main ]; then exit 1; fi\n"},
			reason: "commit-scoped steps: check",
		},
		"another runner": {
			cfg:    "hooks: { pre_push: true }\nsteps: { pre_push: [lint] }\ncommands: { lint: \"true\" }\nrules: []\n",
			args:   []string{"--runner", "elsewhere"},
			reason: "fingerprint differs: runner",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			g, p, c, key := upToDateMerge(t, tc.cfg, tc.files)
			args := append([]string{"--proof-key", "tree", "--branch", "main"}, tc.args...)
			if len(tc.args) == 0 {
				args = append(args, "--runner", "golden")
			}
			v, code := g.verifyTree(c, key, args...)
			if code != 1 || v.Validated {
				t.Fatalf("%s: %d %+v, want refused", name, code, v)
			}
			if len(v.TreeRefusals) != 1 || v.TreeRefusals[0].Commit != p ||
				!strings.Contains(strings.Join(v.TreeRefusals[0].Reasons, "; "), tc.reason) {
				t.Fatalf("%s: refusals %+v, want P refused for %q", name, v.TreeRefusals, tc.reason)
			}
		})
	}
}
