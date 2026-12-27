package e2e

import (
	"encoding/json"
	"os/exec"
	"strings"
	"testing"

	"go.klarlabs.de/warden/internal/domain"
)

// ADR 0012 (#446): the operator's gate attests M', the commit update-branch
// would make; the forge then makes M, which differs from M' only in its
// metadata; a verifier in its own clone accepts M on M''s proof under the
// equivalent key. The known shape: M and M' have one tree and one parent list,
// built by git independently of warden.

const mergeCfg = "hooks: { pre_push: true }\nsteps: { pre_push: [lint] }\ncommands: { lint: \"true\" }\nrules: []\n"

// updateBranchShape publishes main with cfg and a PR head H on feature, then
// moves main on the remote. It returns H and B.
func updateBranchShape(t *testing.T, cfg string) (g *goldenRepo, h, b string) {
	t.Helper()
	g = newGoldenRepo(t)
	g.commitConfig(cfg)
	g.git("push", "--no-verify", "origin", "main")
	g.git("checkout", "-b", "feature")
	g.writeFile("feature.txt", "the change\n")
	g.git("add", "feature.txt")
	g.git("commit", "--no-verify", "-m", "the PR head")
	h = g.revParse("HEAD")
	g.git("push", "--no-verify", "origin", "feature")

	g.git("checkout", "main")
	g.writeFile("main.txt", "main moved on\n")
	g.git("add", "main.txt")
	g.git("commit", "--no-verify", "-m", "main moved on")
	b = g.revParse("HEAD")
	g.git("push", "--no-verify", "origin", "main")
	g.git("checkout", "feature")
	return g, h, b
}

// forgeUpdateBranch does what `gh pr update-branch` does, in a clone of its
// own: merge the base into the PR branch and push the branch.
func forgeUpdateBranch(t *testing.T, remote string) string {
	t.Helper()
	dir := t.TempDir()
	run := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("forge: git %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	run("clone", "-q", "--branch", "feature", remote, ".")
	run("config", "user.email", "warden-forge")
	run("config", "user.name", "the forge")
	run("merge", "-q", "--no-ff", "--no-verify", "-m", "Merge branch 'main' into feature (by the forge)", "origin/main")
	run("push", "-q", "--no-verify", "origin", "feature")
	return run("rev-parse", "HEAD")
}

// verifierClone is a plain fresh clone, a verifier's: verify itself fetches
// the notes and the merge results it needs. The test reads them first, to
// find M' and its signer.
func verifierClone(t *testing.T, remote string) *goldenRepo {
	t.Helper()
	v := &goldenRepo{t: t, dir: t.TempDir(), remote: remote}
	// file:// forces the real transport: a clone from a plain path hardlinks
	// every object, merge results included, and would prove nothing.
	v.git("clone", "-q", "file://"+remote, ".")
	return v
}

// mergeResultOf is the one merge result the remote holds, and the
// fingerprint of the key that signed its note, read straight from the remote
// so the clone under test stays plain.
func mergeResultOf(t *testing.T, remote string) (sha, key string) {
	t.Helper()
	refs := strings.Fields(gitOutput(t, remote, "for-each-ref", "--format=%(objectname)", "refs/warden/merge/"))
	if len(refs) != 1 {
		t.Fatalf("published merge results: %v; want one", refs)
	}
	var rec domain.RunRecord
	if err := json.Unmarshal([]byte(gitOutput(t, remote, "notes", "--ref=warden", "show", refs[0])), &rec); err != nil {
		t.Fatal(err)
	}
	return refs[0], rec.SignerFingerprint()
}

func TestGoldenFleet_MergeResultCoversTheForgesUpdateBranch(t *testing.T) {
	t.Parallel()
	g, h, b := updateBranchShape(t, mergeCfg)

	out, code := g.warden("run", "pre-push", "--merge-result", "origin/main")
	if code != 0 || !strings.Contains(out, " attested") {
		t.Fatalf("merge result: exit %d\n%s", code, out)
	}
	if g.revParse("HEAD") != h {
		t.Fatal("the merge-result run moved HEAD")
	}

	m := forgeUpdateBranch(t, g.remote)
	v := verifierClone(t, g.remote)
	mp, key := mergeResultOf(t, g.remote)
	if mp == m {
		t.Fatal("fixture: the forge's merge must be its own commit")
	}
	if p := strings.Fields(gitOutput(t, v.dir, "rev-list", "--parents", "-n", "1", m)); len(p) != 3 || p[1] != h || p[2] != b {
		t.Fatalf("the forge's merge has parents %v; want [H B]", p)
	}

	if vv, code := v.verifyTree(m, key); code != 1 || vv.Validated {
		t.Fatalf("the commit key accepted another commit's proof: %d %+v", code, vv)
	}
	vv, code := v.verifyTree(m, key, "--proof-key", "equivalent")
	if code != 0 || !vv.Validated || vv.ProofKey != "equivalent" || vv.ProvenCommit != mp || vv.Commit != m {
		t.Fatalf("equivalent key: %d %+v, want M validated through M' %s", code, vv, mp)
	}
	// The tree key does not cover it: tree(M) is no noted commit's tree but
	// M''s, and M''s proof carries no tree scope.
	if vv, code := v.verifyTree(m, key, "--proof-key", "tree", "--branch", "feature", "--runner", "kiln"); code != 1 || vv.Validated {
		t.Fatalf("the tree key accepted a proof without a tree scope: %d %+v", code, vv)
	}
}

// main moves again after the merge result was proven: the forge's merge has
// another base parent and another tree, so nothing stands for it.
func TestGoldenFleet_MergeResultGoesStaleWhenMainMovesAgain(t *testing.T) {
	t.Parallel()
	g, _, _ := updateBranchShape(t, mergeCfg)
	if out, code := g.warden("run", "pre-push", "--merge-result", "origin/main"); code != 0 {
		t.Fatalf("merge result: exit %d\n%s", code, out)
	}
	g.git("checkout", "main")
	g.writeFile("again.txt", "main moved again\n")
	g.git("add", "again.txt")
	g.git("commit", "--no-verify", "-m", "main moved again")
	g.git("push", "--no-verify", "origin", "main")

	m := forgeUpdateBranch(t, g.remote)
	v := verifierClone(t, g.remote)
	_, key := mergeResultOf(t, g.remote)
	if vv, code := v.verifyTree(m, key, "--proof-key", "equivalent"); code != 1 || vv.Validated {
		t.Fatalf("a stale merge result stood for a newer merge: %d %+v", code, vv)
	}
}

// A step declared commit_scoped: reads the commit's own metadata, which is
// what differs between M and M': the equivalence is refused, by name.
func TestGoldenFleet_MergeResultRefusesACommitScopedStep(t *testing.T) {
	t.Parallel()
	cfg := "hooks: { pre_push: true }\nsteps: { pre_push: [lint, stamp] }\ncommands: { lint: \"true\", stamp: \"true\" }\ncommit_scoped: [stamp]\nrules: []\n"
	g, _, _ := updateBranchShape(t, cfg)
	if out, code := g.warden("run", "pre-push", "--merge-result", "origin/main"); code != 0 {
		t.Fatalf("merge result: exit %d\n%s", code, out)
	}
	m := forgeUpdateBranch(t, g.remote)
	v := verifierClone(t, g.remote)
	mp, key := mergeResultOf(t, g.remote)
	vv, code := v.verifyTree(m, key, "--proof-key", "equivalent")
	if code != 1 || vv.Validated || len(vv.TreeRefusals) != 1 || vv.TreeRefusals[0].Commit != mp ||
		!strings.Contains(strings.Join(vv.TreeRefusals[0].Reasons, "; "), "commit-scoped steps: stamp") {
		t.Fatalf("commit-scoped: %d %+v", code, vv)
	}
}

func gitOutput(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git %v: %v", args, err)
	}
	return strings.TrimSpace(string(out))
}
