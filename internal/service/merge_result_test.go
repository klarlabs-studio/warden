package service

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"go.klarlabs.de/warden/internal/domain"
	"go.klarlabs.de/warden/internal/infrastructure/git"
)

const mergeGateConfig = "hooks: { pre_push: true }\nsteps: { pre_push: [lint] }\ncommands: { lint: \"test ! -e poison\" }\nrules: []\n"

// mergeRepo is a clone with a bare origin: main carries the config, feature
// (checked out) carries H, and origin/main has moved on to B.
type mergeRepo struct {
	dir, remote string
	svc         *Service
	h, b        string
}

func newMergeRepo(t *testing.T, mainFile, mainBody, featureFile, featureBody string) *mergeRepo {
	t.Helper()
	return newMergeRepoWith(t, mergeGateConfig, mainFile, mainBody, featureFile, featureBody)
}

func newMergeRepoWith(t *testing.T, config, mainFile, mainBody, featureFile, featureBody string) *mergeRepo {
	t.Helper()
	dir, svc := newRepoSvc(t)
	remote := t.TempDir()
	if out, err := exec.Command("git", "init", "-q", "--bare", remote).CombinedOutput(); err != nil {
		t.Fatalf("init bare: %v %s", err, out)
	}
	gitIn(t, dir, "branch", "-M", "main")
	gitIn(t, dir, "remote", "add", "origin", remote)
	commitConfig(t, dir, config, "chore: adopt warden")
	gitIn(t, dir, "push", "-q", "--no-verify", "origin", "main")
	gitIn(t, dir, "checkout", "-q", "-b", "feature")
	h := writeCommit(t, dir, featureFile, featureBody, "feat: the change")
	gitIn(t, dir, "push", "-q", "--no-verify", "origin", "feature")

	// main moves on, on the remote only: the clone has not fetched it.
	gitIn(t, dir, "checkout", "-q", "main")
	b := writeCommit(t, dir, mainFile, mainBody, "feat: main moved on")
	gitIn(t, dir, "push", "-q", "--no-verify", "origin", "main")
	gitIn(t, dir, "reset", "-q", "--hard", "HEAD^")
	gitIn(t, dir, "update-ref", "refs/remotes/origin/main", "HEAD")
	gitIn(t, dir, "checkout", "-q", "feature")
	return &mergeRepo{dir: dir, remote: remote, svc: svc, h: h, b: b}
}

func TestAttestMergeResult_GatesAndPublishesTheUpdateBranchCommit(t *testing.T) {
	r := newMergeRepo(t, "main.txt", "main moved on\n", "feature.txt", "the change\n")
	status := gitIn(t, r.dir, "status", "--porcelain")

	out, err := r.svc.AttestMergeResult(context.Background(), "origin/main")
	if err != nil {
		t.Fatal(err)
	}
	if out.Head != r.h || out.Base != r.b {
		t.Fatalf("merged %s into %s; want B=%s (fetched) into H=%s", out.Base, out.Head, r.b, r.h)
	}
	if !out.Attested() {
		t.Fatalf("not attested: outcome %s, provenance %q, ref %q (%s); %s",
			out.Run.Outcome, out.Run.Provenance, out.Ref, out.RefError, out.Run.Message)
	}
	m := out.Commit
	parents, err := r.svc.Repo().ParentsOf(m)
	if err != nil || !slices.Equal(parents, []string{r.h, r.b}) {
		t.Fatalf("parents of M' = %v, %v; want [H B]", parents, err)
	}
	rec, err := r.svc.Repo().ReadNote(m)
	if err != nil || rec == nil || !rec.Attests(m) || !rec.VerifySignature() || !rec.FullScope() || rec.IsExternal() {
		t.Fatalf("M' note: %+v %v", rec, err)
	}
	// Published: the note and the commit, under the ref a verifier fetches.
	if ls := gitIn(t, r.dir, "ls-remote", "origin", git.MergeRefPrefix+m); !strings.HasPrefix(ls, m) {
		t.Fatalf("remote has no merge ref: %q", ls)
	}
	if ls := gitIn(t, r.dir, "ls-remote", "origin", "refs/notes/warden"); ls == "" {
		t.Fatal("the note was not published")
	}
	// Nothing moved.
	if got := gitIn(t, r.dir, "rev-parse", "HEAD"); got != r.h {
		t.Errorf("HEAD moved to %s", got)
	}
	if got := gitIn(t, r.dir, "rev-parse", "refs/remotes/origin/feature"); got != r.h {
		t.Errorf("the branch was pushed: origin/feature is %s", got)
	}
	if got := gitIn(t, r.dir, "status", "--porcelain"); got != status {
		t.Errorf("working tree changed: %q", got)
	}

	// The forge's update-branch: the same merge, its own metadata.
	gitIn(t, r.dir, "merge", "-q", "--no-ff", "--no-verify", "-m", "Merge pull request: update branch", "origin/main")
	c := gitIn(t, r.dir, "rev-parse", "HEAD")
	pub, _ := r.svc.SigningKey()
	res, err := r.svc.VerifyEquivalent(c, EquivalentOptions{}, domain.KeyFingerprint(pub))
	if err != nil {
		t.Fatal(err)
	}
	if !res.Validated || res.ProofKey != domain.ProofKeyEquivalent || res.ProvenCommit != m {
		t.Fatalf("the forge's merge: validated %v via %q (%s); refusals %+v %q",
			res.Validated, res.ProvenCommit, res.ProofKey, res.TreeCandidates, res.TreeRefusal)
	}
}

func TestAttestMergeResult_UpToDateBuildsNothing(t *testing.T) {
	r := newMergeRepo(t, "main.txt", "x\n", "feature.txt", "y\n")
	gitIn(t, r.dir, "merge", "-q", "--no-ff", "--no-verify", "-m", "already up to date", "origin/main")
	gitIn(t, r.dir, "fetch", "-q", "origin")
	gitIn(t, r.dir, "merge", "-q", "--no-ff", "--no-verify", "-m", "now up to date", "origin/main")
	out, err := r.svc.AttestMergeResult(context.Background(), "origin/main")
	if err != nil || !out.UpToDate || out.Commit != "" || out.Attested() {
		t.Fatalf("up to date: %+v %v", out, err)
	}
}

func TestAttestMergeResult_ConflictAttestsNothing(t *testing.T) {
	r := newMergeRepo(t, "shared.txt", "main's\n", "shared.txt", "the feature's\n")
	notes := gitTry(r.dir, "rev-parse", "-q", "--verify", "refs/notes/warden")
	out, err := r.svc.AttestMergeResult(context.Background(), "origin/main")
	if err != nil || !out.Conflict || out.Commit != "" || out.Attested() {
		t.Fatalf("conflict: %+v %v", out, err)
	}
	if after := gitTry(r.dir, "rev-parse", "-q", "--verify", "refs/notes/warden"); after != notes {
		t.Fatal("a conflict wrote a note")
	}
}

// The base brings in something the gate rejects: H passes alone, the merge
// result does not, and nothing is attested for it.
func TestAttestMergeResult_AFailingMergeIsNotAttested(t *testing.T) {
	r := newMergeRepo(t, "poison", "the base breaks the PR\n", "feature.txt", "fine alone\n")
	out, err := r.svc.AttestMergeResult(context.Background(), "origin/main")
	if err != nil {
		t.Fatal(err)
	}
	// Failed, by the step: not aborted for some other reason.
	if out.Commit == "" || out.Run.Outcome != domain.OutcomeFailed || out.Attested() || out.Ref != "" {
		t.Fatalf("a failing merge result was attested: %+v", out)
	}
	if rec, _ := r.svc.Repo().ReadNote(out.Commit); rec != nil {
		t.Fatal("a failing merge result carries a note")
	}
}

func TestParseMergeBase(t *testing.T) {
	for in, want := range map[string][2]string{"origin/main": {"origin", "main"}, "up/release/1.x": {"up", "release/1.x"}} {
		r, b, err := ParseMergeBase(in)
		if err != nil || r != want[0] || b != want[1] {
			t.Errorf("%q: %q %q %v", in, r, b, err)
		}
	}
	for _, bad := range []string{"main", "/main", "origin/", "-x/main", "origin/-x", "",
		// Not branch names git accepts (git check-ref-format).
		"origin/ma..in", "origin/main.lock", "origin/ma in", "origin/a@{1}", "origin/main/", "origin/a~1", "origin/a:b",
		"or..igin/main"} {
		if _, _, err := ParseMergeBase(bad); err == nil {
			t.Errorf("%q parsed", bad)
		}
	}
}

// The proof is pushed to the gate's remote, and that is where a verifier
// fetches it from. A merge with another remote's base would publish a proof
// where nobody looks for it, or for a base nobody reviews: refuse it before
// anything is fetched or built.
func TestAttestMergeResult_RefusesAnotherRemotesBase(t *testing.T) {
	r := newMergeRepo(t, "main.txt", "main moved on\n", "feature.txt", "the change\n")
	gitIn(t, r.dir, "remote", "add", "upstream", r.remote)
	out, err := r.svc.AttestMergeResult(context.Background(), "upstream/main")
	if !errors.Is(err, ErrMergeResultUsage) || !strings.Contains(err.Error(), "origin") {
		t.Fatalf("a base on upstream was accepted for a gate that publishes to origin: %+v %v", out, err)
	}
	if out.Commit != "" || gitTry(r.dir, "rev-parse", "-q", "--verify", "refs/remotes/upstream/main") != "" {
		t.Fatalf("something was fetched or built before the refusal: %+v", out)
	}
}

// The base bumps a lockfile; the checkout's installed packages are H's. M”s
// checks must not run on them: the worktree exposes no dependencies from the
// checkout, and the note claims no drift against it.
func TestAttestMergeResult_RunsWithoutTheCheckoutsDependencies(t *testing.T) {
	cfg := "hooks: { pre_push: true }\nsteps: { pre_push: [lint] }\ncommands: { lint: \"test ! -e node_modules\" }\nrules: []\n"
	r := newMergeRepoWith(t, cfg, "package-lock.json", `{"lockfileVersion":3,"packages":{"node_modules/left-pad":{"version":"2.0.0"}}}`+"\n",
		".gitignore", "node_modules\n")
	installed := filepath.Join(r.dir, "node_modules")
	if err := os.MkdirAll(filepath.Join(installed, "left-pad"), 0o755); err != nil {
		t.Fatal(err)
	}
	lock := `{"lockfileVersion":3,"packages":{"node_modules/left-pad":{"version":"1.0.0"}}}`
	if err := os.WriteFile(filepath.Join(installed, ".package-lock.json"), []byte(lock), 0o644); err != nil {
		t.Fatal(err)
	}
	if gitIn(t, r.dir, "status", "--porcelain") != "" {
		t.Fatal("fixture: the installed packages must be ignored, untracked state")
	}

	out, err := r.svc.AttestMergeResult(context.Background(), "origin/main")
	if err != nil {
		t.Fatal(err)
	}
	if !out.Attested() {
		t.Fatalf("M' ran with the checkout's packages: outcome %s, %s", out.Run.Outcome, out.Run.Message)
	}
	rec, err := r.svc.Repo().ReadNote(out.Commit)
	if err != nil || rec == nil {
		t.Fatal(err)
	}
	if len(rec.DependenciesDrifted) != 0 {
		t.Errorf("drift against packages the run never used: %+v", rec.DependenciesDrifted)
	}
}

// What stops a merge-result run before any gate runs is classified, so the
// CLI can tell the machine from the invocation: an unreachable base is
// retryable, a detached HEAD is not, and neither is the change's fault.
func TestAttestMergeResult_ClassifiesWhatStopsItBeforeTheRun(t *testing.T) {
	r := newMergeRepo(t, "main.txt", "main moved on\n", "feature.txt", "the change\n")
	gitIn(t, r.dir, "remote", "set-url", "origin", filepath.Join(t.TempDir(), "gone"))
	if _, err := r.svc.AttestMergeResult(context.Background(), "origin/main"); !errors.Is(err, ErrMergeBaseUnavailable) {
		t.Errorf("base fetch failed: err = %v, want ErrMergeBaseUnavailable", err)
	}

	d := newMergeRepo(t, "main.txt", "main moved on\n", "feature.txt", "the change\n")
	gitIn(t, d.dir, "checkout", "-q", "--detach")
	if _, err := d.svc.AttestMergeResult(context.Background(), "origin/main"); !errors.Is(err, ErrMergeResultCheckout) {
		t.Errorf("detached HEAD: err = %v, want ErrMergeResultCheckout", err)
	}

	if _, err := d.svc.AttestMergeResult(context.Background(), "origin/ma..in"); !errors.Is(err, ErrMergeResultUsage) {
		t.Errorf("bad ref: err = %v, want ErrMergeResultUsage", err)
	}
}

// gitTry runs git and returns trimmed output, empty on failure.
func gitTry(dir string, args ...string) string {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, _ := cmd.Output()
	return strings.TrimSpace(string(out))
}
