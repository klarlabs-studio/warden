package service

import (
	"encoding/binary"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// forgeCommitOver makes a commit object naming tree, with victim's parents,
// and plants its loose file under victim's id.
func forgeCommitOver(t *testing.T, dir, victim, tree string) {
	t.Helper()
	parents := strings.Fields(gitIn(t, dir, "rev-list", "--parents", "-n", "1", victim))[1:]
	args := []string{"commit-tree", tree}
	for _, p := range parents {
		args = append(args, "-p", p)
	}
	args = append(args, "-m", "forged")
	forged := strings.TrimSpace(gitIn(t, dir, args...))
	plantLoose(t, dir, victim, forged)
	if got := gitIn(t, dir, "cat-file", "commit", victim); !strings.Contains(got, "tree "+tree) {
		t.Fatalf("the fixture is wrong: git should serve %s as a commit of %s:\n%s", victim[:12], tree[:12], got)
	}
}

// forgeBlobOver writes content as a blob and plants its loose file under
// victim's id: git then serves content as victim.
func forgeBlobOver(t *testing.T, dir, victim, content string) {
	t.Helper()
	forged := strings.TrimSpace(gitInStdin(t, dir, content, "hash-object", "-w", "--stdin"))
	plantLoose(t, dir, victim, forged)
	if got := gitIn(t, dir, "cat-file", "blob", victim); got != strings.TrimSpace(content) && got != content {
		t.Fatalf("the fixture is wrong: git should serve the forged bytes under %s, serves:\n%s", victim[:12], got)
	}
}

// warden#456: whether a commit-scoped step blocks reuse is decided by the
// trusted base's committed configuration: only the base can declare a step
// tree_safe, never the PR. That configuration is read through the base
// commit, its tree and its .warden.yaml blob, and git checks none of them on
// that read. Here the PR declares its history-reading step tree_safe itself,
// so reuse is refused. With the base's .warden.yaml blob's loose file
// replaced by one making the same declaration, a verify that trusts the bytes
// lends the proof on a declaration nobody committed to the base.
func TestVerifyTree_RefusesABaseConfigurationWhoseBytesAreAnotherBlob(t *testing.T) {
	t.Setenv("GIT_NO_REPLACE_OBJECTS", "1")
	f := newBaseFixture(t, checkConfig, checkConfig+declareCheckTreeSafe)
	wantRefused(t, f.verify(t), "commit-scoped steps: check")

	base := strings.TrimSpace(gitIn(t, f.dir, "rev-parse", "refs/remotes/origin/main"))
	forgeBlobOver(t, f.dir, strings.TrimSpace(gitIn(t, f.dir, "rev-parse", base+":.warden.yaml")), checkConfig+declareCheckTreeSafe)
	res, err := f.svc.VerifyTreeKeyed(f.c, f.opts, f.keys...)
	if err == nil && res.Validated {
		t.Fatalf("lent P's proof on a forged base declaration: proven %s", res.ProvenCommit)
	}
	wantForgedObjectNamed(t, err, res)
}

// wantForgedObjectNamed asserts the verify refused because an object did not
// hash to its id, as an error or as the refusal's reason: never a refusal
// for some other cause that would hide the tampering.
func wantForgedObjectNamed(t *testing.T, err error, res VerifyResult) {
	t.Helper()
	why := res.TreeRefusal
	for _, c := range res.TreeCandidates {
		why += " " + strings.Join(c.Refusals, " ")
	}
	if err != nil {
		why += " " + err.Error()
	}
	if !strings.Contains(why, "does not hash to its id") {
		t.Errorf("the forged object must be named: err %v; refusals %+v %q", err, res.TreeCandidates, res.TreeRefusal)
	}
}

// A candidate whose commit object is another commit naming this commit's
// tree must never be lent. git's own peel already notices this one
// (`cat-file --batch-check` reports the object missing); warden's reader
// must refuse it too, not take the forged tree.
func TestVerifyTree_RefusesACandidateCommitWhoseBytesAreAnotherCommit(t *testing.T) {
	t.Setenv("GIT_NO_REPLACE_OBJECTS", "1")
	f := newTreeFixture(t, treeConfig)
	f.prove(t, "main", nil)
	c2 := writeCommit(t, f.dir, "unproven.go", "package unproven\n", "C2: files P's gate never saw")
	tree2 := strings.TrimSpace(gitIn(t, f.dir, "rev-parse", c2+"^{tree}"))
	if res, err := f.svc.VerifyTreeKeyed(c2, f.opts, f.keys...); err != nil || res.Validated {
		t.Fatalf("the fixture is wrong: C2 has its own tree: %v, %q", err, res.ProvenCommit)
	}

	forgeCommitOver(t, f.dir, f.p, tree2)
	if res, err := f.svc.VerifyTreeKeyed(c2, f.opts, f.keys...); err == nil && res.Validated {
		t.Fatalf("lent P's proof to C2 through a forged commit object: proven %s", res.ProvenCommit)
	}
	opts := f.opts
	opts.NoteObject = noteObject(t, f.dir, f.p)
	if res, err := f.svc.VerifyTreeKeyed(c2, opts, f.keys...); err == nil && res.Validated {
		t.Fatalf("pinned: lent P's proof to C2 through a forged commit object")
	}
}

func gitInStdin(t *testing.T, dir, stdin string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Stdin = strings.NewReader(stdin)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git %v: %v", args, err)
	}
	return string(out)
}

// The fingerprint's diff reads the files that differ between the base and
// the commit. A forged blob among them changes no verdict a gate would care
// about here, which is the point: a verify must not validate on bytes nobody
// committed, harmless-looking or not. The lend below is accepted intact, and
// refused, naming the object, once one file's bytes are another blob's.
func TestVerifyTree_RefusesWhenTheFingerprintDiffReadsAForgedObject(t *testing.T) {
	t.Setenv("GIT_NO_REPLACE_OBJECTS", "1")
	f := newBaseFixture(t, checkConfig+declareCheckTreeSafe, checkConfig+declareCheckTreeSafe)
	if res := f.verify(t); !res.Validated {
		t.Fatalf("the fixture is wrong: the lend should be accepted intact: %+v %q", res.TreeCandidates, res.TreeRefusal)
	}
	forgeBlobOver(t, f.dir, strings.TrimSpace(gitIn(t, f.dir, "rev-parse", f.c+":f.txt")), "feature\nand more\n")
	res, err := f.svc.VerifyTreeKeyed(f.c, f.opts, f.keys...)
	if err == nil && res.Validated {
		t.Fatalf("validated on a forged file the fingerprint's diff read: proven %s", res.ProvenCommit)
	}
	wantForgedObjectNamed(t, err, res)
}

// The merge base and the trusted base are found by walking history. A
// forged commit on that walk must refuse the lend, not move the base.
func TestVerifyTree_RefusesWhenTheBaseWalkReadsAForgedCommit(t *testing.T) {
	t.Setenv("GIT_NO_REPLACE_OBJECTS", "1")
	f := newBaseFixture(t, checkConfig+declareCheckTreeSafe, checkConfig+declareCheckTreeSafe)
	if res := f.verify(t); !res.Validated {
		t.Fatalf("the fixture is wrong: the lend should be accepted intact: %+v %q", res.TreeCandidates, res.TreeRefusal)
	}
	base := strings.TrimSpace(gitIn(t, f.dir, "rev-parse", "refs/remotes/origin/main"))
	other := strings.TrimSpace(gitIn(t, f.dir, "commit-tree", base+"^{tree}", "-m", "another commit, same tree"))
	plantLoose(t, f.dir, base, other)
	res, err := f.svc.VerifyTreeKeyed(f.c, f.opts, f.keys...)
	if err == nil && res.Validated {
		t.Fatalf("validated over a forged base commit: proven %s", res.ProvenCommit)
	}
	wantForgedObjectNamed(t, err, res)
}

// The fingerprint's merge base is found against the branch under test, here
// a release branch whose history no other read of the verify touches. A
// forged commit on it must refuse the lend: falling back to another base
// would let the forgery choose the diff the effective policy is resolved
// from. Intact, the lend is accepted.
func TestVerifyTree_RefusesWhenTheMergeBaseWalkReadsAForgedCommit(t *testing.T) {
	t.Setenv("GIT_NO_REPLACE_OBJECTS", "1")
	f := newBaseFixture(t, checkConfig+declareCheckTreeSafe, checkConfig+declareCheckTreeSafe)
	base := strings.TrimSpace(gitIn(t, f.dir, "rev-parse", "refs/remotes/origin/main"))
	release := strings.TrimSpace(gitIn(t, f.dir, "commit-tree", base+"^{tree}", "-p", base, "-m", "release: cut"))
	gitIn(t, f.dir, "update-ref", "refs/remotes/origin/release", release)
	opts := f.opts
	opts.Branch = "release"
	if res, err := f.svc.VerifyTreeKeyed(f.c, opts, f.keys...); err != nil || !res.Validated {
		t.Fatalf("the fixture is wrong: the lend should be accepted intact: %v %+v %q", err, res.TreeCandidates, res.TreeRefusal)
	}

	other := strings.TrimSpace(gitIn(t, f.dir, "commit-tree", base+"^{tree}", "-p", base, "-m", "release: another cut"))
	plantLoose(t, f.dir, release, other)
	res, err := f.svc.VerifyTreeKeyed(f.c, opts, f.keys...)
	if err == nil && res.Validated {
		t.Fatalf("validated over a forged commit on the release branch: proven %s", res.ProvenCommit)
	}
	wantForgedObjectNamed(t, err, res)
}

// forgeGraphParent writes the repository's commit-graph and rewrites
// commit's first parent in it to parent. No object changes: every object
// still hash-verifies, and only what reads parents from the graph (git's
// walks, `rev-parse X^1`) sees the forgery.
func forgeGraphParent(t *testing.T, dir, commit, parent string) {
	t.Helper()
	gitIn(t, dir, "commit-graph", "write", "--reachable")
	path := filepath.Join(dir, ".git", "objects", "info", "commit-graph")
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	const size = 20 // these fixtures are sha1
	chunks := map[string]int{}
	for i := 0; i <= int(b[6]); i++ {
		off := 8 + 12*i
		chunks[string(b[off:off+4])] = int(binary.BigEndian.Uint64(b[off+4 : off+12]))
	}
	index := map[string]int{}
	for i := 0; chunks["OIDL"]+(i+1)*size <= chunks["CDAT"]; i++ {
		index[hex.EncodeToString(b[chunks["OIDL"]+i*size:chunks["OIDL"]+(i+1)*size])] = i
	}
	c, ok1 := index[commit]
	p, ok2 := index[parent]
	if !ok1 || !ok2 {
		t.Fatalf("not in the graph: %s %v, %s %v", commit, ok1, parent, ok2)
	}
	binary.BigEndian.PutUint32(b[chunks["CDAT"]+c*(size+16)+size:], uint32(p))
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	// Whether git follows the forged graph varies by version and platform
	// (Apple git 2.54 does; CI's Linux git did not): logged, not required.
	if got := strings.TrimSpace(gitIn(t, dir, "rev-parse", commit+"^1")); got != parent {
		t.Logf("this git reads %s's parent from the commit, not the forged graph; the verify's answer is still checked", commit[:8])
	}
}

// When the commit under test is on the default branch's line, its trusted
// base is its parent, and that parent must come from the commit's own
// verified bytes, not from a commit-graph. (P's own trusted base is found by
// the verified walk, and every base must vouch, so a forged parent alone
// cannot win reuse; it can still change the answer.) Intact, the base
// declares the step tree_safe and the lend is accepted. A forged graph
// naming another commit X, whose configuration marks the step
// commit_scoped, as the parent must not change that: the base is what the
// commits say it is.
func TestVerifyTree_TrustedBaseIgnoresAForgedCommitGraph(t *testing.T) {
	f := newBaseFixture(t, checkConfig+declareCheckTreeSafe, checkConfig+declareCheckTreeSafe)
	gitIn(t, f.dir, "update-ref", "refs/remotes/origin/main", f.c)
	if res := f.verify(t); !res.Validated {
		t.Fatalf("the fixture is wrong: the lend should be accepted intact: %+v %q", res.TreeCandidates, res.TreeRefusal)
	}

	base := strings.TrimSpace(gitIn(t, f.dir, "rev-parse", f.c+"^1"))
	narrowed := strings.TrimSpace(gitInStdin(t, f.dir, checkConfig+declareCheckTreeSafe+"commit_scoped: [check]\n", "hash-object", "-w", "--stdin"))
	tree := strings.TrimSpace(gitInStdin(t, f.dir, "100644 blob "+narrowed+"\t.warden.yaml\n", "mktree"))
	x := strings.TrimSpace(gitIn(t, f.dir, "commit-tree", tree, "-p", base, "-m", "X: marks check commit_scoped"))
	gitIn(t, f.dir, "update-ref", "refs/heads/x", x)
	forgeGraphParent(t, f.dir, f.c, x)
	if res := f.verify(t); !res.Validated {
		t.Fatalf("a forged commit-graph changed the trusted base: %+v %q", res.TreeCandidates, res.TreeRefusal)
	}
}

// A commit missing from the release branch's history leaves the verified
// merge base unknowable: the walk fails. That must refuse, not fall back to
// another base: whoever removed the object would choose the diff the
// effective policy is resolved from. Intact, the lend is accepted.
func TestVerifyTree_RefusesWhenTheMergeBaseWalkIsMissingAnObject(t *testing.T) {
	f := newBaseFixture(t, checkConfig+declareCheckTreeSafe, checkConfig+declareCheckTreeSafe)
	base := strings.TrimSpace(gitIn(t, f.dir, "rev-parse", "refs/remotes/origin/main"))
	r1 := strings.TrimSpace(gitIn(t, f.dir, "commit-tree", base+"^{tree}", "-p", base, "-m", "release: cut"))
	r2 := strings.TrimSpace(gitIn(t, f.dir, "commit-tree", base+"^{tree}", "-p", r1, "-m", "release: fix"))
	gitIn(t, f.dir, "update-ref", "refs/remotes/origin/release", r2)
	opts := f.opts
	opts.Branch = "release"
	if res, err := f.svc.VerifyTreeKeyed(f.c, opts, f.keys...); err != nil || !res.Validated {
		t.Fatalf("the fixture is wrong: the lend should be accepted intact: %v %+v %q", err, res.TreeCandidates, res.TreeRefusal)
	}

	if err := os.Remove(filepath.Join(f.dir, ".git", "objects", r1[:2], r1[2:])); err != nil {
		t.Fatal(err)
	}
	res, err := f.svc.VerifyTreeKeyed(f.c, opts, f.keys...)
	if err == nil && res.Validated {
		t.Fatalf("validated after falling back past a broken merge-base walk: proven %s", res.ProvenCommit)
	}
	why := res.TreeRefusal
	if err != nil {
		why += " " + err.Error()
	}
	if !strings.Contains(why, "the history is incomplete") {
		t.Errorf("the refusal must name the incomplete history: err %v; %q", err, res.TreeRefusal)
	}
}

// A release branch that does not exist on the remote yet is the gate's own
// fallback case, and stays one: the lend is still judged.
func TestVerifyTree_FallsBackWhenTheBranchIsNotOnTheRemote(t *testing.T) {
	f := newBaseFixture(t, checkConfig+declareCheckTreeSafe, checkConfig+declareCheckTreeSafe)
	opts := f.opts
	opts.Branch = "not-pushed-yet"
	res, err := f.svc.VerifyTreeKeyed(f.c, opts, f.keys...)
	if err != nil {
		t.Fatalf("a branch not on the remote must fall back, not error: %v", err)
	}
	if !res.Validated {
		t.Fatalf("refused: %+v %q", res.TreeCandidates, res.TreeRefusal)
	}
}
