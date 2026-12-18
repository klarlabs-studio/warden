package git

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// mergeFixture is the update-branch shape (ADR 0012): a feature head H that
// is behind its base B, which moved on after the branch forked.
type mergeFixture struct {
	dir  string
	repo *Repo
	h, b string
}

func (f mergeFixture) git(t *testing.T, args ...string) string {
	t.Helper()
	c := exec.Command("git", args...)
	c.Dir = f.dir
	out, err := c.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func (f mergeFixture) commitFile(t *testing.T, name, body, msg string) string {
	t.Helper()
	if err := os.WriteFile(filepath.Join(f.dir, name), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	f.git(t, "add", name)
	f.git(t, "commit", "-q", "--no-verify", "-m", msg)
	return f.git(t, "rev-parse", "HEAD")
}

// newMergeFixture forks feature from main, then gives each side its own
// change; featureFile and mainFile name the files each side writes.
func newMergeFixture(t *testing.T, featureFile, featureBody, mainFile, mainBody string) mergeFixture {
	t.Helper()
	dir := newTestRepo(t)
	f := mergeFixture{dir: dir, repo: &Repo{Dir: dir}}
	f.git(t, "checkout", "-q", "-b", "feature")
	f.h = f.commitFile(t, featureFile, featureBody, "the PR head")
	f.git(t, "checkout", "-q", "main")
	f.b = f.commitFile(t, mainFile, mainBody, "main moved on")
	f.git(t, "checkout", "-q", "feature")
	return f
}

// The merge result is the commit `gh pr update-branch` makes: parents
// [H, B], in that order, and the tree git's own merge produces. It is
// checked against a real `git merge` of B into H, the way a forge's
// update-branch merges, rather than against what the code computes.
func TestMergeResult_IsTheCommitUpdateBranchMakes(t *testing.T) {
	f := newMergeFixture(t, "feature.txt", "the change\n", "main.txt", "the base change\n")

	m, conflict, err := f.repo.MergeResult(f.h, f.b, "Merge branch 'main' into feature")
	if err != nil || conflict || m == "" {
		t.Fatalf("MergeResult = %q, conflict %v, %v", m, conflict, err)
	}
	parents, err := f.repo.ParentsOf(m)
	if err != nil || !slices.Equal(parents, []string{f.h, f.b}) {
		t.Fatalf("parents of M' = %v, %v; want [H B] = [%s %s]", parents, err, f.h, f.b)
	}

	// What the forge does: merge the base into the PR branch. Its message
	// differs, as a forge's metadata does: with the same identity, second and
	// message, git would make M' itself, byte for byte.
	f.git(t, "merge", "-q", "--no-ff", "--no-verify", "-m", "Merge pull request: update branch", "main")
	forge := f.git(t, "rev-parse", "HEAD")
	if forge == m {
		t.Fatal("fixture: the forge's merge must be a different commit (other metadata)")
	}
	if got, want := f.git(t, "rev-parse", m+"^{tree}"), f.git(t, "rev-parse", forge+"^{tree}"); got != want {
		t.Fatalf("tree(M') = %s, tree(M) = %s; the merge result must reproduce git's merge", got, want)
	}
	forgeParents, err := f.repo.ParentsOf(forge)
	if err != nil || !slices.Equal(forgeParents, parents) {
		t.Fatalf("parents of M = %v, %v; want M' parents %v", forgeParents, err, parents)
	}
	// Building it moved nothing: no branch, no index, no working tree.
	if head := f.git(t, "rev-parse", "HEAD"); head != forge {
		t.Fatalf("HEAD moved to %s", head)
	}
	if msg := f.git(t, "log", "-1", "--format=%s", m); msg != "Merge branch 'main' into feature" {
		t.Errorf("message = %q", msg)
	}
}

// A merge that conflicts has no result: there is nothing a forge would
// make without a person resolving it, so nothing to attest.
func TestMergeResult_ConflictHasNoResult(t *testing.T) {
	f := newMergeFixture(t, "README.md", "the feature's readme\n", "README.md", "main's readme\n")
	m, conflict, err := f.repo.MergeResult(f.h, f.b, "Merge")
	if err != nil || !conflict || m != "" {
		t.Fatalf("MergeResult = %q, conflict %v, %v; want a conflict and no commit", m, conflict, err)
	}
}

// Histories that share nothing are an error, not a conflict and not a merge.
func TestMergeResult_UnrelatedHistoriesAreAnError(t *testing.T) {
	f := newMergeFixture(t, "feature.txt", "x\n", "main.txt", "y\n")
	f.git(t, "checkout", "-q", "--orphan", "island")
	f.git(t, "commit", "-q", "--no-verify", "--allow-empty", "-m", "island")
	island := f.git(t, "rev-parse", "HEAD")
	if m, conflict, err := f.repo.MergeResult(f.h, island, "Merge"); err == nil || conflict || m != "" {
		t.Fatalf("unrelated: %q, conflict %v, err %v; want an error", m, conflict, err)
	}
}

func TestIsAncestorAndParents(t *testing.T) {
	f := newMergeFixture(t, "feature.txt", "x\n", "main.txt", "y\n")
	root := f.git(t, "rev-parse", f.h+"^")
	for _, tc := range []struct {
		a, b string
		want bool
	}{{root, f.h, true}, {f.b, f.h, false}, {f.h, f.h, true}} {
		if got, err := f.repo.IsAncestor(tc.a, tc.b); err != nil || got != tc.want {
			t.Errorf("IsAncestor(%s, %s) = %v, %v; want %v", tc.a[:7], tc.b[:7], got, err, tc.want)
		}
	}
	if _, err := f.repo.IsAncestor(strings.Repeat("e", 40), f.h); err == nil {
		t.Error("a missing commit must be an error, not a no")
	}
	if p, err := f.repo.ParentsOf(root); err != nil || len(p) != 0 {
		t.Errorf("root parents = %v, %v; want none", p, err)
	}
	if p, err := f.repo.ParentsOf(f.h); err != nil || !slices.Equal(p, []string{root}) {
		t.Errorf("parents of H = %v, %v", p, err)
	}
	if _, err := f.repo.ParentsOf("--all"); err == nil {
		t.Error("an option must not pass for a commit")
	}
}

// The merge result is made reachable on the remote under its own ref, which
// a verifier fetches to read its tree and parents; it is also kept locally
// so gc does not take the commit a note sits on.
func TestPushMergeRef(t *testing.T) {
	f := newMergeFixture(t, "feature.txt", "x\n", "main.txt", "y\n")
	remote := t.TempDir()
	if out, err := exec.Command("git", "init", "-q", "--bare", remote).CombinedOutput(); err != nil {
		t.Fatalf("init bare: %v %s", err, out)
	}
	f.git(t, "remote", "add", "origin", remote)
	m, _, err := f.repo.MergeResult(f.h, f.b, "Merge")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.repo.PushMergeRef("origin", m); err != nil {
		t.Fatal(err)
	}
	if got := f.git(t, "rev-parse", MergeRefPrefix+m); got != m {
		t.Errorf("local ref = %s", got)
	}
	if out := f.git(t, "ls-remote", "origin", MergeRefPrefix+m); !strings.HasPrefix(out, m+"\t") {
		t.Errorf("remote has %q; want the merge ref", out)
	}
	if err := f.repo.PushMergeRef("nowhere", m); err == nil {
		t.Error("a push that fails must say so: the reachability is what a verifier needs")
	}

	// Another clone gets it with FetchMergeRefs. file:// forces the real
	// transport: a clone from a plain path hardlinks every object.
	other := t.TempDir()
	if out, err := exec.Command("git", "clone", "-q", "file://"+remote, other).CombinedOutput(); err != nil {
		t.Fatalf("clone: %v %s", err, out)
	}
	o := &Repo{Dir: other}
	if _, found, _ := o.CommitAt(m); found {
		t.Fatal("fixture: a plain clone must not have the merge result")
	}
	if err := o.FetchMergeRefs("origin"); err != nil {
		t.Fatal(err)
	}
	if _, found, err := o.CommitAt(m); !found || err != nil {
		t.Fatalf("after FetchMergeRefs the clone lacks %s: %v", m, err)
	}
}

func TestFetchBranch(t *testing.T) {
	f := newMergeFixture(t, "feature.txt", "x\n", "main.txt", "y\n")
	remote := t.TempDir()
	if out, err := exec.Command("git", "init", "-q", "--bare", remote).CombinedOutput(); err != nil {
		t.Fatalf("init bare: %v %s", err, out)
	}
	f.git(t, "remote", "add", "origin", remote)
	f.git(t, "push", "-q", "--no-verify", "origin", "main")
	f.git(t, "update-ref", "refs/remotes/origin/main", f.h+"^")
	if err := f.repo.FetchBranch("origin", "main"); err != nil {
		t.Fatal(err)
	}
	if got := f.git(t, "rev-parse", "refs/remotes/origin/main"); got != f.b {
		t.Fatalf("origin/main = %s, want the remote's %s", got, f.b)
	}
	if err := f.repo.FetchBranch("origin", "no-such-branch"); err == nil {
		t.Error("fetching a branch the remote lacks must fail")
	}
}

// The equivalence verify reads tree, parents and the anchor's first-parent
// line from git objects. A replace ref (refs/replace/*, which a fetch can
// bring in) makes git show another object in a commit's place: the reads
// must see the commit itself, as DiffStatsBetween does.
func TestVerifyReadsIgnoreReplaceRefs(t *testing.T) {
	f := newMergeFixture(t, "feature.txt", "the change\n", "main.txt", "the base change\n")
	m, _, err := f.repo.MergeResult(f.h, f.b, "Merge branch 'main' into feature")
	if err != nil {
		t.Fatal(err)
	}
	realTree := f.git(t, "--no-replace-objects", "rev-parse", m+"^{tree}")

	// A stand-in for M with other parents and another tree.
	other := f.git(t, "commit-tree", "-p", f.b, "-m", "a stand-in", f.git(t, "rev-parse", f.h+"^{tree}"))
	f.git(t, "replace", m, other)
	if got := f.git(t, "rev-parse", m+"^{tree}"); got == realTree {
		t.Fatal("fixture: the replace ref is not in effect")
	}

	if parents, err := f.repo.ParentsOf(m); err != nil || !slices.Equal(parents, []string{f.h, f.b}) {
		t.Errorf("ParentsOf read the replacement: %v %v", parents, err)
	}
	if tree, err := f.repo.TreeSHA(m); err != nil || tree != realTree {
		t.Errorf("TreeSHA read the replacement: %s %v", tree, err)
	}

	// main's tip replaced by a commit whose first parent is H: the line
	// would pass through the feature branch.
	f.git(t, "replace", "-d", m)
	tip := f.git(t, "rev-parse", "main")
	fake := f.git(t, "commit-tree", "-p", f.h, "-m", "main, rewritten", f.git(t, "rev-parse", tip+"^{tree}"))
	f.git(t, "replace", tip, fake)
	fork, found, err := f.repo.MainlineFork(f.h, "main")
	if err != nil || !found || fork == f.h {
		t.Errorf("MainlineFork followed the replacement onto the feature branch: %s %v %v", fork, found, err)
	}
}

// The equivalence reads .warden.yaml at C and at the base for their
// commit-scoped steps: a replace ref must not swap the configuration read.
func TestFileAtRefIgnoresReplaceRefs(t *testing.T) {
	f := newMergeFixture(t, "feature.txt", "the change\n", "main.txt", "the base change\n")
	f.git(t, "checkout", "-q", "main")
	cfg := f.commitFile(t, ".warden.yaml", "commit_scoped: [test]\n", "declare test commit-scoped")
	f.git(t, "rm", "-q", ".warden.yaml")
	f.git(t, "commit", "-q", "--no-verify", "-m", "no config")
	without := f.git(t, "rev-parse", "HEAD")
	f.git(t, "replace", cfg, without)
	if (&Repo{Dir: f.dir}).foundThroughReplace(cfg, ".warden.yaml") {
		t.Fatal("fixture: the replace ref is not in effect")
	}
	data, found, err := f.repo.FileAtRef(cfg, ".warden.yaml")
	if err != nil || !found || string(data) != "commit_scoped: [test]\n" {
		t.Fatalf("FileAtRef read the replacement: %q found %v err %v", data, found, err)
	}
}

// foundThroughReplace is git show without --no-replace-objects: the
// fixture's proof that the replace ref is in effect.
func (r *Repo) foundThroughReplace(ref, path string) bool {
	_, err := runRawIn(r.Dir, "show", ref+":"+path)
	return err == nil
}

// Grafts (<gitdir>/info/grafts) rewrite a commit's parents like a replace
// ref does, and --no-replace-objects does not turn them off: the reads a
// proof's trust rests on must ignore them too (#449 review).
func TestVerifyReadsIgnoreGrafts(t *testing.T) {
	f := newMergeFixture(t, "feature.txt", "the change\n", "main.txt", "the base change\n")
	m, _, err := f.repo.MergeResult(f.h, f.b, "Merge branch 'main' into feature")
	if err != nil {
		t.Fatal(err)
	}
	gitDir := f.git(t, "rev-parse", "--absolute-git-dir")
	if err := os.MkdirAll(filepath.Join(gitDir, "info"), 0o755); err != nil {
		t.Fatal(err)
	}
	// M grafted onto [B, H]; main's tip grafted onto H.
	tip := f.git(t, "rev-parse", "main")
	grafts := m + " " + f.b + " " + f.h + "\n" + tip + " " + f.h + "\n"
	if err := os.WriteFile(filepath.Join(gitDir, "info", "grafts"), []byte(grafts), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := f.git(t, "-c", "advice.graftFileDeprecated=false", "--no-replace-objects", "rev-parse", m+"^1"); got != f.b {
		t.Fatalf("fixture: the graft is not in effect (M^1 = %s)", got)
	}

	if parents, err := f.repo.ParentsOf(m); err != nil || !slices.Equal(parents, []string{f.h, f.b}) {
		t.Errorf("ParentsOf read the graft: %v %v", parents, err)
	}
	fork, found, err := f.repo.MainlineFork(f.h, "main")
	if err != nil || !found || fork == f.h {
		t.Errorf("MainlineFork followed the graft onto the feature branch: %s %v %v", fork, found, err)
	}
}
