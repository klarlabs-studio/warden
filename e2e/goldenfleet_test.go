package e2e

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"go.klarlabs.de/warden/internal/domain"
)

// The golden fleet.
//
// Every provenance-classification bug this project has shipped had the same
// shape: the unit tests asserted the code did what its author INTENDED, and the
// author's intent was the thing that was wrong. Tests written from the same
// mental model as the code cannot catch a wrong mental model. What caught them
// was running warden across real repositories and noticing a number that could
// not be true — 100% bypassed here, 65.5% there.
//
// This file makes that check systematic instead of lucky. It builds repositories
// whose provenance shape is CONSTRUCTED, so the correct classification is known
// independently of what warden computes, then asserts warden agrees. It encodes
// reality rather than intent, which is the only kind of test that could have
// caught those bugs before they shipped:
//
//   - a multi-commit push, where warden notes only the tip and vouches for the
//     span (reported as bypasses until #160)
//   - a gap beside pre-span provenance, which is genuinely ambiguous and must be
//     reported as neither verified nor bypassed (reported as bypasses until #163)
//   - a real --no-verify, which must still be reported as a bypass, because a
//     metric that never fires is as useless as one that always does
//
// If a future refactor makes any of those read differently, this fails — with
// the scenario named, not with a diff of numbers.

// goldenRepo is a repository built to a known provenance shape.
type goldenRepo struct {
	t   *testing.T
	dir string
	// remote is the bare repo the gate pushes to; doctor walks
	// adoption..origin/<branch>, so the shape only exists once published.
	remote string
}

func newGoldenRepo(t *testing.T) *goldenRepo {
	t.Helper()
	dir := t.TempDir()
	remote := t.TempDir()
	// main explicitly: without init.defaultBranch the bare remote's HEAD names
	// master, and a reader of the remote's default branch finds none.
	if out, err := exec.Command("git", "init", "--bare", "-b", "main", remote).CombinedOutput(); err != nil {
		t.Fatalf("init bare: %v %s", err, out)
	}
	g := &goldenRepo{t: t, dir: dir, remote: remote}
	g.git("init")
	// A non-address identity: git does not validate this field, and a literal
	// that looks like an email trips secret scanners on a pure fixture.
	g.git("config", "user.email", "warden-golden-fleet")
	g.git("config", "user.name", "warden-golden-fleet")
	g.git("commit", "--allow-empty", "-m", "root")
	g.git("branch", "-M", "main")
	g.git("remote", "add", "origin", remote)
	g.git("push", "--no-verify", "-u", "origin", "main")
	return g
}

// newGoldenRepoNoRemote builds a repository that has never been pushed and has
// no remote configured at all — the shape a local-only or abandoned repo has.
func newGoldenRepoNoRemote(t *testing.T) *goldenRepo {
	t.Helper()
	g := &goldenRepo{t: t, dir: t.TempDir()}
	g.git("init")
	g.git("config", "user.email", "warden-golden-fleet")
	g.git("config", "user.name", "warden-golden-fleet")
	g.git("commit", "--allow-empty", "-m", "root")
	g.git("branch", "-M", "main")
	return g
}

func (g *goldenRepo) git(args ...string) {
	g.t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = g.dir
	if out, err := cmd.CombinedOutput(); err != nil {
		g.t.Fatalf("git %v: %v: %s", args, err, out)
	}
}

// warden runs the binary under test in the repo, with stdin closed.
//
// Closing stdin is not incidental: `warden run pre-push` reads the pushed-ref
// list from a non-terminal stdin, so an inherited pipe that never reaches EOF
// hangs the gate indefinitely.
func (g *goldenRepo) warden(args ...string) (string, int) {
	g.t.Helper()
	return g.wardenEnv(nil, args...)
}

// wardenEnv is warden with extra environment, for the cases where the
// ENVIRONMENT is the thing under test.
func (g *goldenRepo) wardenEnv(extra []string, args ...string) (string, int) {
	g.t.Helper()
	cmd := exec.Command(wardenBin, args...)
	cmd.Dir = g.dir
	cmd.Env = append(hookEnv(), "WARDEN_CONFIG_DIR="+g.t.TempDir())
	cmd.Env = append(cmd.Env, extra...)
	cmd.Stdin = strings.NewReader(pushedRefs(g.t, g.dir, args))
	out, err := cmd.CombinedOutput()
	code := 0
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	} else if err != nil {
		g.t.Fatalf("warden %v: %v", args, err)
	}
	return string(out), code
}

// adopt writes a passing config and records the adoption point.
func (g *goldenRepo) adopt() {
	g.t.Helper()
	cfg := "hooks: { pre_push: true }\nsteps: { pre_push: [lint] }\ncommands: { lint: \"true\" }\nrules: []\n"
	if err := os.WriteFile(filepath.Join(g.dir, ".warden.yaml"), []byte(cfg), 0o644); err != nil {
		g.t.Fatal(err)
	}
	if out, code := g.warden("init", "--pin", e2ePin); code != 0 {
		g.t.Fatalf("init: %d %s", code, out)
	}
	if out, code := g.warden("trust", "add"); code != 0 {
		g.t.Fatalf("trust add: %d %s", code, out)
	}
}

// revParse resolves a ref to a SHA, for asserting that something did NOT move.
func (g *goldenRepo) revParse(ref string) string {
	g.t.Helper()
	cmd := exec.Command("git", "rev-parse", ref)
	cmd.Dir = g.dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		g.t.Fatalf("rev-parse %s: %v: %s", ref, err, out)
	}
	return strings.TrimSpace(string(out))
}

// commit adds an empty commit without gating it.
func (g *goldenRepo) commit(msg string) {
	g.t.Helper()
	g.git("commit", "--allow-empty", "--no-verify", "-m", msg)
}

// gate runs the full pre-push pipeline, which writes the note, then publishes so
// the commits are reachable from origin/main where doctor looks.
func (g *goldenRepo) gate() {
	g.t.Helper()
	if out, code := g.warden("run", "pre-push"); code != 0 && code != 3 {
		g.t.Fatalf("gate: %d %s", code, out)
	}
	g.git("push", "--no-verify", "origin", "main")
}

// classify returns warden's own verdict per commit, read from the JSON fleet
// report so the assertion is on structured state rather than on rendered text.
func (g *goldenRepo) classify() fleetCounts {
	g.t.Helper()
	out, _ := g.warden("fleet", "status", "--json", g.dir)
	var rep struct {
		Repos []fleetCounts `json:"repos"`
	}
	if err := json.Unmarshal([]byte(out), &rep); err != nil {
		g.t.Fatalf("fleet --json did not parse: %v\n%s", err, out)
	}
	if len(rep.Repos) != 1 {
		g.t.Fatalf("expected one repo in the report, got %d", len(rep.Repos))
	}
	return rep.Repos[0]
}

type fleetCounts struct {
	Adopted        bool `json:"adopted"`
	Commits        int  `json:"commits"`
	Verified       int  `json:"verified"`
	Covered        int  `json:"covered"`
	Affected       int  `json:"affected"`
	NotRechecked   int  `json:"not_rechecked"`
	Bypassed       int  `json:"bypassed"`
	Reattestable   int  `json:"reattestable"`
	Unattributable int  `json:"unattributable"`
	Unpushed       int  `json:"unpushed"`
	Defective      int  `json:"defective"`
	Untrusted      int  `json:"untrusted"`
	// TrustAnchor is what fleet judged the repository's signers against.
	TrustAnchor string `json:"trust_anchor"`
}

// A multi-commit push: warden validates ONE tree — the tip's — and vouches for
// the span. The earlier commits carry no note and are NOT bypasses.
//
// This read as two bypasses until #160, which is what made a repo of ordinary
// pushes look like systemic neglect.
func TestGoldenFleet_MultiCommitPushIsNotABypass(t *testing.T) {
	t.Parallel()
	g := newGoldenRepo(t)
	g.adopt()
	g.commit("first of three")
	g.commit("second of three")
	g.commit("third of three")
	g.gate()

	got := g.classify()
	if got.Bypassed != 0 {
		t.Errorf("bypassed = %d, want 0: three commits went out in ONE gated push", got.Bypassed)
	}
	if got.Verified == 0 {
		t.Error("the push tip must be verified")
	}
	// The earlier commits are not merely "not bypasses" — they are positively
	// accounted for as covered by the span, which is what keeps the buckets
	// summing to the commit count.
	if got.Covered == 0 {
		t.Error("the pre-tip commits of the push must be counted as covered, not dropped")
	}
}

// The number CI actually gates on is `warden doctor`'s exit code, and it was the
// one surface the assertions above did not reach. They read the fleet rollup,
// which excluded span-covered commits correctly; doctor's own tally did not, so
// this exact repo printed "✓ (covered by the gated push …)" for every commit and
// exited 1 anyway. Two classifications of one fact, and the test suite only ever
// asked the one that was right.
func TestGoldenFleet_DoctorExitsZeroOnAGatedMultiCommitPush(t *testing.T) {
	t.Parallel()
	g := newGoldenRepo(t)
	g.adopt()
	g.commit("first of three")
	g.commit("second of three")
	g.commit("third of three")
	g.gate()

	out, code := g.warden("doctor")
	if code != 0 {
		t.Errorf("doctor exited %d on a fully gated three-commit push, want 0\n%s", code, out)
	}
}

// A real --no-verify must still be reported as a bypass. A metric that never
// fires is exactly as useless as one that always does, and every correction so
// far has moved in the direction of counting fewer things — so this is the guard
// that the corrections did not go one step too far.
func TestGoldenFleet_ANoVerifyPushIsStillABypass(t *testing.T) {
	t.Parallel()
	g := newGoldenRepo(t)
	g.adopt()
	g.commit("gated")
	g.gate()

	// Now sneak one past the gate entirely, with content the gate never saw.
	// (An empty commit would reproduce the gated tree: its content WAS
	// gated, so it is not this case. It read as a bypass only because this
	// harness signs each run with a key the observer does not trust; #485.)
	if err := os.WriteFile(filepath.Join(g.dir, "snuck.txt"), []byte("never gated\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	g.git("add", "snuck.txt")
	g.git("commit", "--no-verify", "-m", "snuck past")
	g.git("push", "--no-verify", "origin", "main")

	got := g.classify()
	if got.Bypassed != 1 {
		t.Errorf("bypassed = %d, want 1: a --no-verify push is the case this metric exists to catch", got.Bypassed)
	}
}

// A repo with no gated history at all: every commit since adoption bypassed the
// gate, and warden must say so plainly rather than hedging.
func TestGoldenFleet_NeverGatedIsAllBypassed(t *testing.T) {
	t.Parallel()
	g := newGoldenRepo(t)
	g.adopt()
	for _, m := range []string{"one", "two", "three"} {
		g.commit(m)
	}
	g.git("push", "--no-verify", "origin", "main")

	got := g.classify()
	if got.Bypassed != 3 {
		t.Errorf("bypassed = %d, want 3", got.Bypassed)
	}
	if got.Verified != 0 {
		t.Errorf("verified = %d, want 0", got.Verified)
	}
}

// The buckets must account for every commit exactly once. The fleet rollup sums
// them, so an overlap double-counts and a hole loses a commit — the failure
// TestCommitStates_Partition pins at the type level, checked here against real
// git history rather than constructed structs.
func TestGoldenFleet_BucketsAccountForEveryCommit(t *testing.T) {
	t.Parallel()
	g := newGoldenRepo(t)
	g.adopt()
	g.commit("gated one")
	g.commit("gated two")
	g.gate()
	g.commit("bypassed")
	g.git("push", "--no-verify", "origin", "main")

	got := g.classify()
	sum := got.Verified + got.Covered + got.Bypassed + got.Reattestable + got.Unattributable + got.Unpushed + got.Defective + got.Untrusted
	if sum != got.Commits {
		t.Errorf("buckets sum to %d but there are %d commits since adoption (%+v)", sum, got.Commits, got)
	}
}

// A repo with NO REMOTE has never pushed, so the pre-push gate has never had an
// opportunity to run. Its commits carry no note for a reason that is not a
// bypass, and reporting them as one accuses someone of routing around a gate
// that was never reachable.
//
// This is the same failure as the pre-span one fixed in #163 — calling a gap a
// bypass when the absence of a note is not evidence of anything — and it was
// worth 61 of the 74 bypasses on the real fleet, from a single local-only repo
// that had been renamed away weeks earlier.
//
// Every other fixture here builds a bare remote in newGoldenRepo, so the suite
// structurally could not catch this: the helper encoded "repos have remotes".
func TestGoldenFleet_ARepoThatNeverPushedIsNotBypassed(t *testing.T) {
	t.Parallel()
	g := newGoldenRepoNoRemote(t)
	g.adopt()
	g.commit("local one")
	g.commit("local two")
	g.commit("local three")

	got := g.classify()
	if got.Bypassed != 0 {
		t.Errorf("bypassed = %d, want 0: with no remote the push gate never ran, so nothing went round it", got.Bypassed)
	}
	if got.Unpushed != 3 {
		t.Errorf("unpushed = %d, want 3: the commits must be positively accounted for, not merely uncounted", got.Unpushed)
	}
	sum := got.Verified + got.Covered + got.Bypassed + got.Reattestable + got.Unattributable + got.Unpushed + got.Defective + got.Untrusted
	if sum != got.Commits {
		t.Errorf("buckets sum to %d but there are %d commits (%+v)", sum, got.Commits, got)
	}
	// Same gap as the multi-commit case: doctor printed "These are not bypasses"
	// and then failed on them anyway, because its tally counted every note-less
	// commit as unverified regardless of whether the gate could ever have run.
	out, code := g.warden("doctor")
	if code != 0 {
		t.Errorf("doctor exited %d on a branch that was never pushed, want 0\n%s", code, out)
	}
}

// The forge-merge gap, and the CI mode that closes it.
//
// warden's gate is client-side pre-push, so a commit the forge creates itself —
// a GitHub squash-merge, a web edit, a merged Dependabot PR — can never carry a
// note. Every one of the 11 remaining "bypasses" on the fleet this was written
// against was exactly that: committed by GitHub, not by a person evading
// anything. `--attest-only` is what a post-merge CI job runs to attest the
// merged commit: gate the tree, write the note, leave the branch alone.
func TestGoldenFleet_AttestOnlyClosesTheForgeMergeGap(t *testing.T) {
	t.Parallel()
	g := newGoldenRepo(t)
	g.adopt()

	// Simulate what the forge does: a commit lands on the published branch that
	// warden's pre-push gate never saw.
	g.commit("merged by the forge")
	g.git("push", "--no-verify", "origin", "main")

	before := g.classify()
	if before.Bypassed != 1 {
		t.Fatalf("bypassed = %d, want 1 before the CI job runs (%+v)", before.Bypassed, before)
	}

	// The post-merge CI job.
	if out, code := g.warden("run", "pre-push", "--attest-only"); code != 0 && code != 3 {
		t.Fatalf("attest-only: %d %s", code, out)
	}

	after := g.classify()
	if after.Bypassed != 0 {
		t.Errorf("bypassed = %d, want 0 after attesting the merged commit (%+v)", after.Bypassed, after)
	}
	if after.Verified != before.Verified+1 {
		t.Errorf("verified = %d, want %d: the merged commit must now carry a note", after.Verified, before.Verified+1)
	}
}

// A passing --attest-only run must exit 0 and must not claim it pushed.
//
// This is the interface, and it is what actually broke in production. The two
// tests around it assert the EFFECT — the branch does not move, the commit
// stops being a bypass — and both passed while the run exited 3 ("passed;
// warden performed the push") about a commit warden never touched. Exit 3
// failed the CI step, so the note was written and then never published: the
// gate passed and the commit stayed unattested.
//
// Asserting the effect is not enough when a caller keys on the exit code.
func TestGoldenFleet_AttestOnlyExitsZeroAndClaimsNoPush(t *testing.T) {
	t.Parallel()
	g := newGoldenRepo(t)
	g.adopt()
	g.commit("merged by the forge")
	g.git("push", "--no-verify", "origin", "main")

	out, code := g.warden("run", "pre-push", "--attest-only")
	if code != 0 {
		t.Errorf("exit = %d, want 0: --attest-only pushes nothing, so there is no stale push for git to stand down from\n%s", code, out)
	}
	if strings.Contains(out, "pushed") && !strings.Contains(out, "nothing pushed") {
		t.Errorf("output claims a push that did not happen:\n%s", out)
	}
	if !strings.Contains(out, "attested") {
		t.Errorf("a passing attest-only run should say what it DID (attest), got:\n%s", out)
	}
}

// An --attest-only run that cannot write its note must FAIL, not report success.
//
// This is the exact CI condition: `git notes add` writes a commit on
// refs/notes/warden and needs a committer identity, which actions/checkout does
// not configure. warden treated the failure as best-effort — right for the gate
// path, where the push already happened and provenance is a side-channel —
// swallowed it, printed
//
//	gate passed; attested b27a99d471cc
//
// and exited 0. Every step of the workflow went green and nothing was attested.
// A green run that did nothing is worse than a red one: it stops anybody looking.
//
// Under --attest-only the note is the whole product of the run, so there is
// nothing left to succeed at if it cannot be written.
func TestGoldenFleet_AttestOnlyFailsWhenTheNoteCannotBeWritten(t *testing.T) {
	t.Parallel()
	g := newGoldenRepo(t)
	g.adopt()
	g.commit("merged by the forge")
	g.git("push", "--no-verify", "origin", "main")

	// Strip the committer identity, reproducing a bare CI checkout. Unsetting the
	// REPO config is not enough — a developer's global ~/.gitconfig would supply
	// one and the run would quietly succeed, testing nothing. The global and
	// system files have to be neutralized too, which is precisely the state
	// actions/checkout leaves a runner in.
	g.git("config", "--unset", "user.email")
	g.git("config", "--unset", "user.name")
	noIdentity := []string{
		"GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_CONFIG_SYSTEM=/dev/null",
		"GIT_AUTHOR_NAME=",
		"GIT_AUTHOR_EMAIL=",
		"GIT_COMMITTER_NAME=",
		"GIT_COMMITTER_EMAIL=",
	}

	out, code := g.wardenEnv(noIdentity, "run", "pre-push", "--attest-only")
	if code == 0 {
		t.Errorf("exit = 0 with no identity to write the note: a run that attested nothing must not report success\n%s", out)
	}
	if strings.Contains(out, "attested") && !strings.Contains(out, "could not") {
		t.Errorf("output claims an attestation that was never written:\n%s", out)
	}
}

// --attest-only must not move the branch. The branch is already published —
// that is what triggered the job — and pushing from CI would race the next human
// push and fail on a stale ref.
func TestGoldenFleet_AttestOnlyLeavesTheBranchAlone(t *testing.T) {
	t.Parallel()
	g := newGoldenRepo(t)
	g.adopt()
	g.commit("merged by the forge")
	g.git("push", "--no-verify", "origin", "main")

	head := g.revParse("HEAD")
	remote := g.revParse("refs/remotes/origin/main")

	if out, code := g.warden("run", "pre-push", "--attest-only"); code != 0 && code != 3 {
		t.Fatalf("attest-only: %d %s", code, out)
	}

	if got := g.revParse("HEAD"); got != head {
		t.Errorf("HEAD moved from %s to %s: --attest-only must not rewrite the branch", head, got)
	}
	if got := g.revParse("refs/remotes/origin/main"); got != remote {
		t.Errorf("origin/main moved from %s to %s: --attest-only must not push", remote, got)
	}
}

// A remote can accept branch commits while refusing notes. The local record
// must exist, the remote record must be absent, and the run must say which
// artifact failed rather than treating passing checks as published provenance.
func TestGoldenFleet_UnpublishedNoteIsDegradedSuccess(t *testing.T) {
	t.Parallel()
	g := newGoldenRepo(t)
	g.adopt()
	g.commit("checks can pass while notes publication fails")
	head := g.revParse("HEAD")
	remoteBefore := strings.TrimSpace(gitIn(t, g.remote, "rev-parse", "refs/heads/main"))
	hook := filepath.Join(g.remote, "hooks", "pre-receive")
	if err := os.WriteFile(hook, []byte("#!/bin/sh\nwhile read -r old new ref; do\n  if [ \"$ref\" = refs/notes/warden ]; then exit 1; fi\ndone\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	out, code := g.warden("run", "pre-push")
	if code != 4 || !strings.Contains(out, "provenance=local push_performed=false") {
		t.Fatalf("unpublished note must be visible as degraded success: exit=%d\n%s", code, out)
	}
	if got := strings.TrimSpace(gitIn(t, g.remote, "rev-parse", "refs/heads/main")); got != remoteBefore {
		t.Fatalf("pending branch push moved: %s -> %s", remoteBefore, got)
	}
	if out, code := g.warden("verify", "--commit", head); code != 0 {
		t.Fatalf("local note must attest the checked commit: %d %s", code, out)
	}
	cmd := exec.Command("git", "--git-dir="+g.remote, "notes", "--ref=warden", "show", head)
	if out, err := cmd.CombinedOutput(); err == nil {
		t.Fatalf("remote unexpectedly has the rejected note: %s", out)
	}
	if err := os.Remove(hook); err != nil {
		t.Fatal(err)
	}
	g.git("push", "--no-verify", "origin", "refs/notes/warden:refs/notes/warden")
	cmd = exec.Command("git", "--git-dir="+g.remote, "notes", "--ref=warden", "show", head)
	if out, err := cmd.CombinedOutput(); err != nil || len(out) == 0 {
		t.Fatalf("recovery failed to publish note: %v %s", err, out)
	}
}

// The RENDERED summary must account for every commit too, not just the JSON.
//
// TestGoldenFleet_BucketsAccountForEveryCommit reads the JSON report, so a
// bucket that is tallied but never PRINTED passes it — which is exactly what
// happened when Defective was added: the JSON balanced while the human line
// showed 124 of 131 commits. The printed line is what people actually read, so
// it needs its own guard.
func TestGoldenFleet_RenderedSummaryAccountsForEveryCommit(t *testing.T) {
	t.Parallel()
	g := newGoldenRepo(t)
	g.adopt()
	g.commit("gated one")
	g.commit("gated two")
	g.gate()
	g.commit("bypassed")
	g.git("push", "--no-verify", "origin", "main")

	out, _ := g.warden("fleet", "status", g.dir)
	counts := g.classify()

	var line string
	for _, l := range strings.Split(out, "\n") {
		if strings.Contains(l, "commits since adoption:") {
			line = l
			break
		}
	}
	if line == "" {
		t.Fatalf("no summary line in fleet output:\n%s", out)
	}
	// Sum every "<n> <bucket>" pair in the line, so a bucket added to the report
	// and forgotten in the renderer reads as a shortfall rather than as nothing.
	sum := 0
	pairs := regexp.MustCompile(`(\d+) (verified|covered by a gated push|bypassed|reattestable|unattributable|unpushed|with a defective note|untrusted)`)
	for _, m := range pairs.FindAllStringSubmatch(line, -1) {
		n, err := strconv.Atoi(m[1])
		if err != nil {
			t.Fatalf("unparsable count %q in %q", m[1], line)
		}
		sum += n
	}
	if sum != counts.Commits {
		t.Errorf("the printed summary accounts for %d commits but there are %d\n  line: %s\n  json: %+v",
			sum, counts.Commits, line, counts)
	}
}

// An adopted repo whose every commit was gated must report a clean sheet. The
// happy path deserves a test too: a metric that reports problems on a healthy
// repo is the failure mode that gets the whole thing switched off.
func TestGoldenFleet_FullyGatedRepoIsClean(t *testing.T) {
	t.Parallel()
	g := newGoldenRepo(t)
	g.adopt()
	g.commit("change")
	g.gate()

	got := g.classify()
	if got.Bypassed != 0 || got.Unattributable != 0 {
		t.Errorf("a fully gated repo must report nothing to fix: %+v", got)
	}
	if !got.Adopted {
		t.Error("the repo must be reported as adopted")
	}
}

// A rewriting gate owns the branch push. Required signing must fail before
// that publication, even when every validation step passed.
func TestGoldenFleet_RequiredSigningFailureLeavesRemoteUntouched(t *testing.T) {
	t.Parallel()
	g := newGoldenRepo(t)
	g.adopt()
	cfg := "hooks: { pre_push: true }\nsteps: { pre_push: [amender] }\ncommands: { amender: \"git commit -q --allow-empty --no-verify -m checked-rewrite\" }\nsigning: { required: true }\nrules: []\n"
	if err := os.WriteFile(filepath.Join(g.dir, ".warden.yaml"), []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
	g.git("add", ".warden.yaml")
	g.git("commit", "--no-verify", "-m", "require signing")
	before := strings.TrimSpace(gitIn(t, g.remote, "rev-parse", "refs/heads/main"))
	blockedDir := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(blockedDir, []byte("block key creation"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, code := g.wardenEnv([]string{"WARDEN_CONFIG_DIR=" + blockedDir}, "run", "pre-push")
	if code == 0 || code == 3 || !strings.Contains(out, "unsigned provenance") {
		t.Fatalf("expected signing refusal: exit=%d %s", code, out)
	}
	if got := strings.TrimSpace(gitIn(t, g.remote, "rev-parse", "refs/heads/main")); got != before {
		t.Fatalf("signing failure pushed branch: %s -> %s", before, got)
	}
	for _, dir := range []string{g.dir, g.remote} {
		cmd := exec.Command("git", "-C", dir, "show-ref", "--verify", "refs/notes/warden")
		if out, err := cmd.CombinedOutput(); err == nil {
			t.Fatalf("signing failure wrote notes in %s: %s", dir, out)
		}
	}
}

// A repo that extends an org base and turns on signing.required itself must get
// the refusal it asked for. The merge once dropped the child's signing block, so
// the setting parsed, read correctly in the file, and changed nothing: the run
// wrote an unsigned note and pushed.
func TestGoldenFleet_ExtendsChildRequiredSigningIsEnforced(t *testing.T) {
	t.Parallel()
	g := newGoldenRepo(t)
	g.adopt()
	if err := os.MkdirAll(filepath.Join(g.dir, "policy"), 0o755); err != nil {
		t.Fatal(err)
	}
	base := "hooks: { pre_push: true }\nsteps: { pre_push: [amender] }\ncommands: { amender: \"git commit -q --allow-empty --no-verify -m checked-rewrite\" }\nrules: []\n"
	if err := os.WriteFile(filepath.Join(g.dir, "policy", "base.yaml"), []byte(base), 0o644); err != nil {
		t.Fatal(err)
	}
	child := "extends: policy/base.yaml\nsigning: { required: true }\n"
	if err := os.WriteFile(filepath.Join(g.dir, ".warden.yaml"), []byte(child), 0o644); err != nil {
		t.Fatal(err)
	}
	g.git("add", ".warden.yaml", "policy/base.yaml")
	g.git("commit", "--no-verify", "-m", "extend the org base, require signing")
	before := strings.TrimSpace(gitIn(t, g.remote, "rev-parse", "refs/heads/main"))
	blockedDir := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(blockedDir, []byte("block key creation"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, code := g.wardenEnv([]string{"WARDEN_CONFIG_DIR=" + blockedDir}, "run", "pre-push")
	if code == 0 || code == 3 || !strings.Contains(out, "unsigned provenance") {
		t.Fatalf("the child's signing.required was not enforced: exit=%d %s", code, out)
	}
	if got := strings.TrimSpace(gitIn(t, g.remote, "rev-parse", "refs/heads/main")); got != before {
		t.Fatalf("signing failure pushed branch: %s -> %s", before, got)
	}
	for _, dir := range []string{g.dir, g.remote} {
		cmd := exec.Command("git", "-C", dir, "show-ref", "--verify", "refs/notes/warden")
		if out, err := cmd.CombinedOutput(); err == nil {
			t.Fatalf("signing failure wrote notes in %s: %s", dir, out)
		}
	}
}

func TestGoldenFleet_UncommittedValidationCannotAttest(t *testing.T) {
	t.Parallel()
	for _, stage := range []bool{false, true} {
		g := newGoldenRepo(t)
		g.adopt()
		if err := os.WriteFile(filepath.Join(g.dir, "state.txt"), []byte("bad\n"), 0600); err != nil {
			t.Fatal(err)
		}
		lint := "printf 'good\\n' > state.txt"
		if stage {
			lint += " && git add state.txt"
		}
		// lint writes state.txt and test reads it, so test must run after
		// lint: in a parallel batch the order is not fixed, and under load
		// test can finish first and fail for another reason.
		cfg := "hooks: { pre_push: true }\nparallel: false\nsteps: { pre_push: [lint, test] }\ncommands:\n  lint: \"" + lint + "\"\n  test: \"grep -q good state.txt\"\nrules: []\n"
		if err := os.WriteFile(filepath.Join(g.dir, ".warden.yaml"), []byte(cfg), 0600); err != nil {
			t.Fatal(err)
		}
		g.git("add", "state.txt", ".warden.yaml")
		g.git("commit", "--no-verify", "-m", "committed tree fails check")
		sha := g.revParse("HEAD")
		for _, args := range [][]string{{"run", "pre-push"}, {"run", "pre-push", "--attest-only"}} {
			out, code := g.warden(args...)
			if code == 0 || code == 3 || !strings.Contains(out, "uncommitted changes") {
				t.Fatalf("dirty validation accepted: staged=%t exit=%d %s", stage, code, out)
			}
			if out, code := g.warden("verify", "--commit", sha); code == 0 {
				t.Fatalf("dirty run wrote attestation: %s", out)
			}
		}
	}
}

func TestGoldenFleet_OtherBranchPushIsRefused(t *testing.T) {
	t.Parallel()
	g := newGoldenRepo(t)
	g.adopt()
	cfg := "hooks: { pre_push: true }\nsteps: { pre_push: [test] }\ncommands: { test: \"grep -q good state.txt\" }\nrules: []\n"
	if err := os.WriteFile(filepath.Join(g.dir, ".warden.yaml"), []byte(cfg), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(g.dir, "state.txt"), []byte("good\n"), 0600); err != nil {
		t.Fatal(err)
	}
	g.git("add", ".warden.yaml", "state.txt")
	g.git("commit", "--no-verify", "-m", "passing main")
	g.git("switch", "-c", "bad-feature")
	if err := os.WriteFile(filepath.Join(g.dir, "state.txt"), []byte("bad\n"), 0600); err != nil {
		t.Fatal(err)
	}
	g.git("commit", "--no-verify", "-am", "failing feature")
	badSHA := g.revParse("HEAD")
	g.git("switch", "main")
	hook := "#!/bin/sh\nexec '" + strings.ReplaceAll(wardenBin, "'", "'\\''") + "' run pre-push\n"
	if err := os.WriteFile(filepath.Join(g.dir, ".git", "hooks", "pre-push"), []byte(hook), 0755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("git", "push", "origin", "bad-feature")
	cmd.Dir = g.dir
	cmd.Env = append(hookEnv(), "WARDEN_CONFIG_DIR="+t.TempDir())
	out, err := cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(out), "checked-out branch") {
		t.Fatalf("other branch push accepted: %v %s", err, out)
	}
	cmd = exec.Command("git", "-C", g.remote, "rev-parse", "--verify", "refs/heads/bad-feature")
	if out, err := cmd.CombinedOutput(); err == nil {
		t.Fatalf("unchecked branch reached remote: %s", out)
	}
	if out, code := g.warden("verify", "--commit", badSHA); code == 0 {
		t.Fatalf("unchecked branch gained a note: %s", out)
	}
}

// This scenario has an independently known environment: the host dependency
// marker exists only outside the disposable container tree, and the image is
// preloaded by the caller. The note must describe the execution we observed.
func TestGoldenFleet_ContainerEvidenceRequiresObservedExecution(t *testing.T) {
	image := os.Getenv("WARDEN_CONTAINER_TEST_IMAGE")
	if image == "" {
		t.Skip("set WARDEN_CONTAINER_TEST_IMAGE to a preloaded Linux image")
	}
	runtimeName := os.Getenv("WARDEN_CONTAINER_TEST_RUNTIME")
	if runtimeName == "" {
		runtimeName = "docker"
	}
	g := newGoldenRepo(t)
	g.adopt()
	cfg := fmt.Sprintf(`hooks: { pre_push: true }
execution: { image: %q, runtime: %q }
steps: { pre_push: [lint, test] }
commands:
  lint: 'mkdir .exclusive-install && test ! -e node_modules/host-only && test "$(uname -s)" = Linux'
  test: 'mkdir .exclusive-install && test ! -e node_modules/host-only && test "$(uname -s)" = Linux'
rules: []
`, image, runtimeName)
	if err := os.WriteFile(filepath.Join(g.dir, ".warden.yaml"), []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(g.dir, ".gitignore"), []byte("node_modules\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(g.dir, "node_modules"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(g.dir, "node_modules", "host-only"), []byte("host"), 0o644); err != nil {
		t.Fatal(err)
	}
	g.git("add", ".warden.yaml", ".gitignore")
	g.git("commit", "--no-verify", "-m", "configure container checks")
	if out, code := g.warden("run", "pre-push", "--attest-only"); code != 0 {
		t.Fatalf("container gate: %d %s", code, out)
	}
	cmd := exec.Command("git", "notes", "--ref=warden", "show", "HEAD")
	cmd.Dir = g.dir
	data, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	var record domain.RunRecord
	if err := json.Unmarshal(data, &record); err != nil {
		t.Fatal(err)
	}
	env, ok := record.Environments[domain.StepLint]
	if !ok || env.Runtime != runtimeName || env.Image != image || !domain.ValidContainerImageID(env.ImageID) || !record.VerifySignature() {
		t.Fatalf("incorrect execution artifact: %+v", record)
	}
	head := g.revParse("HEAD")
	if !record.Attests(head) {
		t.Fatal("container evidence not bound to commit")
	}
	for _, tc := range []struct {
		steps, id string
		code      int
	}{{"lint,test", env.ImageID, 0}, {"credentials", env.ImageID, 1}, {"lint", "sha256:" + strings.Repeat("b", 64), 1}} {
		out, code := g.warden("verify", "--key", record.SignerFingerprint(), "--container-steps", tc.steps, "--container-image-id", tc.id)
		if code != tc.code {
			t.Fatalf("verify %s: %d want %d: %s", tc.steps, code, tc.code, out)
		}
	}
	// Assert the emitted artifact, then exercise strict consumer requirements.
	contract, ok := record.Contracts[domain.StepLint]
	if !ok || contract.TreeSHA != g.revParse("HEAD^{tree}") || contract.Inputs == nil {
		t.Fatalf("missing checked-tree contract: %+v", record.Contracts)
	}
	requirements := domain.ExecutionRequirements{Version: 1, Steps: map[domain.StepName]domain.StepRequirements{
		domain.StepLint: {Command: `mkdir .exclusive-install && test ! -e node_modules/host-only && test "$(uname -s)" = Linux`, ConfigurationDigest: contract.ConfigurationDigest, ContextDigest: contract.ContextDigest, Inputs: contract.Inputs, ImageID: env.ImageID, ImageIDKind: env.ImageIDKind, Platform: env.Platform, Network: "none"},
	}}
	policyFile := filepath.Join(t.TempDir(), "requirements.json")
	checkRequirements := func(want int) {
		t.Helper()
		data, err := json.Marshal(requirements)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(policyFile, data, 0600); err != nil {
			t.Fatal(err)
		}
		if out, code := g.warden("verify", "--key", record.SignerFingerprint(), "--requirements", policyFile); code != want {
			t.Fatalf("requirements: %d want %d: %s", code, want, out)
		}
	}
	checkRequirements(0)
	expected := requirements.Steps[domain.StepLint]
	expected.Command = "false"
	requirements.Steps[domain.StepLint] = expected
	checkRequirements(1)
	// A normal note cannot satisfy container requirements by omission.
	record.Environments = nil
	payload, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	note := exec.Command("git", "notes", "--ref=warden", "add", "-f", "-F", "-", "HEAD")
	note.Dir = g.dir
	note.Stdin = strings.NewReader(string(payload))
	if out, err := note.CombinedOutput(); err != nil {
		t.Fatalf("replace note: %v %s", err, out)
	}
	if out, code := g.warden("verify", "--key", record.SignerFingerprint(), "--container-steps", "lint"); code == 0 {
		t.Fatalf("stripped execution evidence accepted: %s", out)
	}
}

func TestGoldenFleet_StagedPredictionIsLocalExactAndInvalidated(t *testing.T) {
	image := os.Getenv("WARDEN_CONTAINER_TEST_IMAGE")
	if image == "" {
		t.Skip("set WARDEN_CONTAINER_TEST_IMAGE to a preloaded Linux image")
	}
	engine := os.Getenv("WARDEN_CONTAINER_TEST_RUNTIME")
	if engine == "" {
		engine = "docker"
	}
	g := newGoldenRepo(t)
	keyDir := t.TempDir()
	warden := func(args ...string) (string, int) {
		return g.wardenEnv([]string{"WARDEN_CONFIG_DIR=" + keyDir}, args...)
	}
	cfg := fmt.Sprintf(`hooks: { pre_commit: true }
execution: { image: %q, runtime: %q }
predictive_cache: [test]
steps: { pre_commit: [test], pre_push: [test] }
commands: { test: 'test "$(cat sample)" = good' }
rules: []
notify: false
`, image, engine)
	if err := os.WriteFile(filepath.Join(g.dir, ".warden.yaml"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(g.dir, "sample"), []byte("initial"), 0o600); err != nil {
		t.Fatal(err)
	}
	g.git("add", ".warden.yaml", "sample")
	g.git("commit", "--no-verify", "-m", "configure staged checks")
	if err := os.WriteFile(filepath.Join(g.dir, "sample"), []byte("good"), 0o600); err != nil {
		t.Fatal(err)
	}
	g.git("add", "sample")
	// The live file disagrees: only the staged contents should be evaluated.
	if err := os.WriteFile(filepath.Join(g.dir, "sample"), []byte("bad"), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, code := warden("watch", "--staged", "--once"); code != 0 {
		t.Fatalf("predict: %d %s", code, out)
	}
	entries, err := filepath.Glob(filepath.Join(g.dir, ".git", "warden", "predictions", "*.json"))
	if err != nil || len(entries) != 1 {
		t.Fatalf("prediction artifact: %v %v", entries, err)
	}
	data, err := os.ReadFile(entries[0])
	if err != nil {
		t.Fatal(err)
	}
	var prediction domain.Prediction
	if err := json.Unmarshal(data, &prediction); err != nil {
		t.Fatal(err)
	}
	treeCommand := exec.Command("git", "write-tree")
	treeCommand.Dir = g.dir
	treeData, treeErr := treeCommand.Output()
	if treeErr != nil {
		t.Fatal(treeErr)
	}
	if !prediction.VerifySignature() || prediction.Contract.TreeSHA != strings.TrimSpace(string(treeData)) || prediction.Purpose != domain.PredictionPurpose {
		t.Fatalf("incorrect signed artifact: %+v", prediction)
	}
	if out, code := warden("run", "pre-commit"); code != 0 || !strings.Contains(out, "matched signed staged prediction") {
		t.Fatalf("reuse: %d %s", code, out)
	}
	if got, err := os.ReadFile(filepath.Join(g.dir, "sample")); err != nil || string(got) != "bad" {
		t.Fatal("live tree was changed")
	}
	// Cache reuse must not create commit-bound provenance.
	note := exec.Command("git", "notes", "--ref=warden", "show", "HEAD")
	note.Dir = g.dir
	if err := note.Run(); err == nil {
		t.Fatal("staged prediction claimed a commit attestation")
	}
	g.git("add", "sample")
	if out, code := warden("run", "pre-commit"); code == 0 || strings.Contains(out, "matched signed staged prediction") {
		t.Fatalf("restaged failing contents reused: %d %s", code, out)
	}
	// A modified cache artifact cannot authorize the old good tree either.
	if err := os.WriteFile(filepath.Join(g.dir, "sample"), []byte("good"), 0o600); err != nil {
		t.Fatal(err)
	}
	g.git("add", "sample")
	prediction.Contract.CommandDigest = "tampered"
	data, _ = json.Marshal(prediction)
	if err := os.WriteFile(entries[0], data, 0o600); err != nil {
		t.Fatal(err)
	}
	if out, code := warden("run", "pre-commit"); code != 0 || strings.Contains(out, "matched signed staged prediction") {
		t.Fatalf("tampered artifact reuse: %d %s", code, out)
	}
}

// newGoldenEmptyRepo is a repository with a remote and no commit at all — the
// state `git init` leaves, and the one a brand-new project adopts warden in.
func newGoldenEmptyRepo(t *testing.T) *goldenRepo {
	t.Helper()
	remote := t.TempDir()
	if out, err := exec.Command("git", "init", "--bare", remote).CombinedOutput(); err != nil {
		t.Fatalf("init bare: %v %s", err, out)
	}
	g := &goldenRepo{t: t, dir: t.TempDir(), remote: remote}
	g.git("init", "-b", "main")
	g.git("config", "user.email", "warden-golden-fleet")
	g.git("config", "user.name", "warden-golden-fleet")
	g.git("remote", "add", "origin", remote)
	return g
}

// A repository adopted before its first commit has no commit that predates the
// gate, so the first commit is inside the audit. Gated, it is verified.
//
// `warden init` used to fail here — after installing the hooks, which then
// refused every commit — so the shape could not exist. The way it could have
// been made to "work" is the one this pins against: recording the first commit
// as the adoption point, which is exclusive, and so auditing nothing.
func TestGoldenFleet_AdoptedWhileEmptyAuditsTheFirstCommit(t *testing.T) {
	t.Parallel()
	g := newGoldenEmptyRepo(t)
	g.adopt()
	g.commit("the first commit")
	g.gate()

	got := g.classify()
	if !got.Adopted {
		t.Fatal("a repo that ran `warden init` before its first commit reads as not adopted")
	}
	if got.Commits != 1 || got.Verified != 1 {
		t.Errorf("commits = %d, verified = %d; want 1 and 1: the first commit was made under the gate and gated", got.Commits, got.Verified)
	}
	if got.Bypassed != 0 {
		t.Errorf("bypassed = %d, want 0", got.Bypassed)
	}
	if out, code := g.warden("doctor", "--ci"); code != 0 {
		t.Errorf("doctor --ci exited %d on a fully gated history:\n%s", code, out)
	}
}

// The other half, and the one that matters: a first commit pushed past the gate
// is a bypass, and must be reported as one. An audit that starts AFTER the
// first commit would report this repository as clean.
func TestGoldenFleet_AdoptedWhileEmptyStillCatchesABypassedFirstCommit(t *testing.T) {
	t.Parallel()
	g := newGoldenEmptyRepo(t)
	g.adopt()
	g.commit("the first commit, never gated")
	g.git("push", "--no-verify", "-u", "origin", "main")

	got := g.classify()
	if got.Commits != 1 {
		t.Fatalf("commits = %d, want 1: the first commit is not in the audit range", got.Commits)
	}
	if got.Bypassed != 1 {
		t.Errorf("bypassed = %d, want 1: the only commit here went past the gate", got.Bypassed)
	}
	if got.Verified != 0 {
		t.Errorf("verified = %d, want 0", got.Verified)
	}
	if out, code := g.warden("doctor", "--ci"); code != 3 {
		t.Errorf("doctor --ci exited %d, want 3 (drift):\n%s", code, out)
	}
}

// A clone has no recorded adoption point; it derives one from the notes. For a
// repository whose root commit carries a note the derived range has to include
// that commit too, or two clones of one history give two different audits.
func TestGoldenFleet_AFreshCloneAuditsTheSameRangeAsTheAdopter(t *testing.T) {
	t.Parallel()
	g := newGoldenEmptyRepo(t)
	g.adopt()
	g.commit("the first commit")
	g.gate()
	g.commit("the second commit")
	g.gate()
	g.git("push", "--no-verify", "origin", "refs/notes/warden:refs/notes/warden")

	clone := &goldenRepo{t: t, dir: t.TempDir(), remote: g.remote}
	// By name: a bare repository's HEAD follows init.defaultBranch, so where
	// that is not "main" a plain clone checks out nothing at all.
	clone.git("clone", "--branch", "main", g.remote, ".")
	clone.git("fetch", "origin", "refs/notes/warden:refs/notes/warden")

	want, got := g.classify(), clone.classify()
	if got.Commits != want.Commits || got.Verified != want.Verified {
		t.Errorf("clone audits %d commit(s), %d verified; the adopting clone audits %d, %d verified",
			got.Commits, got.Verified, want.Commits, want.Verified)
	}
	if want.Commits != 2 || want.Verified != 2 {
		t.Errorf("adopter: commits = %d, verified = %d; want 2 and 2", want.Commits, want.Verified)
	}
}

// #535: a step that writes without writes: shares the worktree with its
// parallel siblings. An untracked write gives the same warning whichever step
// is listed first, every run, and the push still passes; a tracked write fails
// naming the batch and the path.
func TestGoldenFleet_ParallelWriterIsNamed(t *testing.T) {
	t.Parallel()
	const reader = "cat state.txt >/dev/null 2>&1; true"
	const writer = "printf 'good\\\\n' > state.txt"
	warnings := map[string]string{}
	for _, order := range []string{"lint, test", "test, lint"} {
		g := newGoldenRepo(t)
		g.adopt()
		cfg := "steps: { pre_push: [" + order + "] }\ncommands:\n  lint: \"" + writer + "\"\n  test: \"" + reader + "\"\nrules: []\n"
		if err := os.WriteFile(filepath.Join(g.dir, ".warden.yaml"), []byte(cfg), 0o644); err != nil {
			t.Fatal(err)
		}
		g.git("add", ".warden.yaml")
		g.git("commit", "--no-verify", "-m", "an undeclared writer beside a reader")
		out, code := g.warden("run", "pre-push", "--attest-only")
		if code != 0 {
			t.Fatalf("order %s: an untracked write failed the push: exit %d\n%s", order, code, out)
		}
		for _, line := range strings.Split(out, "\n") {
			if strings.Contains(line, "ran in parallel in one worktree") {
				warnings[order] = line
			}
		}
		for _, want := range []string{"steps lint, test", "state.txt", "writes:", "parallel: false", ".gitignore"} {
			if !strings.Contains(warnings[order], want) {
				t.Errorf("order %s: warning lacks %q: %q", order, want, warnings[order])
			}
		}
	}
	if warnings["lint, test"] != warnings["test, lint"] {
		t.Errorf("the warning depends on the order:\n%q\n%q", warnings["lint, test"], warnings["test, lint"])
	}

	// Declared, the writer runs alone and nothing is said.
	g := newGoldenRepo(t)
	g.adopt()
	cfg := "steps: { pre_push: [lint, test] }\nwrites: [lint]\ncommands:\n  lint: \"" + writer + "\"\n  test: \"" + reader + "\"\nrules: []\n"
	if err := os.WriteFile(filepath.Join(g.dir, ".warden.yaml"), []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
	g.git("add", ".warden.yaml")
	g.git("commit", "--no-verify", "-m", "the writer declared")
	if out, code := g.warden("run", "pre-push", "--attest-only"); code != 0 || strings.Contains(out, "ran in parallel") {
		t.Fatalf("declared writer: exit %d\n%s", code, out)
	}

	// A tracked write left at the end is refused as before, now naming the
	// batch and the file.
	g = newGoldenRepo(t)
	g.adopt()
	cfg = "steps: { pre_push: [lint, test] }\ncommands:\n  lint: \"printf 'changed\\\\n' >> .warden.yaml\"\n  test: \"" + reader + "\"\nrules: []\n"
	if err := os.WriteFile(filepath.Join(g.dir, ".warden.yaml"), []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
	g.git("add", ".warden.yaml")
	g.git("commit", "--no-verify", "-m", "a tracked writer")
	out, code := g.warden("run", "pre-push", "--attest-only")
	if code == 0 || !strings.Contains(out, "refusing to attest uncommitted changes") || !strings.Contains(out, "steps lint, test ran in parallel") || !strings.Contains(out, ".warden.yaml") {
		t.Fatalf("a tracked parallel write: exit %d\n%s", code, out)
	}
	if out, code := g.warden("verify", "--commit", g.revParse("HEAD")); code == 0 {
		t.Fatalf("a tracked parallel write left a note:\n%s", out)
	}
}

// An advisory step (ADR 0017): a failing command and a missing program are
// shown and the push goes on; the note records only that each was advisory,
// never a pass, and none of their output; leaving a step out of advisory makes
// the same command block.
func TestGoldenFleet_AdvisoryStepsShowAndNeverBlock(t *testing.T) {
	t.Parallel()
	const marker, quiet = "REVIEWER-SAYS-a.go:3", "SMALLER-FINDING-b.go:7"
	steps := "steps: { pre_push: [lint, review, audit, notes] }\ncommands:\n  lint: \"true\"\n" +
		"  review: \"printf '" + marker + "\\\\n'; exit 1\"\n  audit: \"warden-e2e-no-such-program\"\n" +
		"  notes: \"printf '" + quiet + "\\\\n'\"\n"

	g := newGoldenRepo(t)
	g.adopt()
	cfg := "hooks: { pre_push: true }\n" + steps + "advisory: [review, audit, notes]\nrules: []\n"
	if err := os.WriteFile(filepath.Join(g.dir, ".warden.yaml"), []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
	g.git("add", ".warden.yaml")
	g.git("commit", "--no-verify", "-m", "advisory review and audit")
	out, code := g.warden("run", "pre-push", "--attest-only")
	if code != 0 {
		t.Fatalf("advisory steps stopped the gate: exit %d\n%s", code, out)
	}
	for _, want := range []string{"review: exit 1, advisory", marker, "audit: did not run (", "notes: exit 0, advisory", quiet} {
		if !strings.Contains(out, want) {
			t.Errorf("local output lacks %q:\n%s", want, out)
		}
	}
	for _, line := range strings.Split(out, "\n") {
		if (strings.Contains(line, "review") || strings.Contains(line, "audit") || strings.Contains(line, "notes")) && strings.Contains(line, "pass") && !strings.Contains(line, "gate passed") {
			t.Errorf("an advisory step is reported as passed: %q", line)
		}
	}
	cmd := exec.Command("git", "notes", "--ref=warden", "show", "HEAD")
	cmd.Dir = g.dir
	data, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), marker) || strings.Contains(string(data), quiet) {
		t.Errorf("the note carries the advisory command's output:\n%s", data)
	}
	var record domain.RunRecord
	if err := json.Unmarshal(data, &record); err != nil {
		t.Fatal(err)
	}
	kinds := map[string]bool{}
	for _, e := range record.Evidence {
		kinds[e.Kind] = true
	}
	for _, s := range []string{"review", "audit", "notes"} {
		if !kinds[s+".advisory"] || kinds[s+".pass"] || kinds[s+".fail"] || kinds[s+".finding"] {
			t.Errorf("%s evidence is not advisory-only: %v", s, kinds)
		}
	}
	if !kinds["lint.pass"] || !record.Attests(g.revParse("HEAD")) {
		t.Fatalf("the note does not attest the commit: %v", kinds)
	}
	if _, ok := record.Contracts["review"]; ok {
		t.Error("an advisory step recorded an execution contract, so it could count as a required step")
	}

	// The same command, not advisory, blocks.
	cfg = "hooks: { pre_push: true }\n" + steps + "rules: []\n"
	if err := os.WriteFile(filepath.Join(g.dir, ".warden.yaml"), []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
	g.git("commit", "--no-verify", "-am", "review blocks again")
	if out, code := g.warden("run", "pre-push", "--attest-only"); code == 0 {
		t.Fatalf("a failing review that is not advisory passed:\n%s", out)
	}
}

// #531: a step killed mid-output fails with its signal named and a path to
// its complete output; a step that exits 1 says exit 1 and keeps the same
// log. The log is owner-only, holds what scrolled past, and none of it
// reaches the note.
func TestGoldenFleet_FailedStepSaysHowItEndedAndKeepsItsOutput(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, command, end, last string
	}{
		{"killed mid-output", "printf 'secret-marker-1\\\\ntest decoding ...'; kill -9 $$", "killed by SIGKILL", "test decoding ..."},
		{"exit 1", "printf 'secret-marker-1\\\\nFAIL: TestX\\\\n'; exit 1", "exit 1", "FAIL: TestX\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newGoldenRepo(t)
			g.adopt()
			cfg := "steps: { pre_push: [test] }\ncommands:\n  test: \"" + tc.command + "\"\nrules: []\n"
			if err := os.WriteFile(filepath.Join(g.dir, ".warden.yaml"), []byte(cfg), 0o644); err != nil {
				t.Fatal(err)
			}
			g.git("add", ".warden.yaml")
			g.git("commit", "--no-verify", "-m", "a failing test step")
			// Under --attest-only (CI, a shared box) no log is kept.
			out, code := g.warden("run", "pre-push", "--attest-only")
			if code != 1 || !strings.Contains(out, "step test failed ("+tc.end) || strings.Contains(out, "full output of") {
				t.Fatalf("--attest-only: exit %d, want 1, %q and no log:\n%s", code, tc.end, out)
			}
			out, code = g.warden("run", "pre-push")
			if code != 1 || !strings.Contains(out, "step test failed ("+tc.end) {
				t.Fatalf("exit %d, want 1 and %q:\n%s", code, tc.end, out)
			}
			var path string
			for _, line := range strings.Split(out, "\n") {
				if p, ok := strings.CutPrefix(line, "warden: full output of test: "); ok {
					path = p
				}
			}
			if path == "" {
				t.Fatalf("no log path printed:\n%s", out)
			}
			b, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.HasPrefix(string(b), "secret-marker-1\n") || !strings.HasSuffix(string(b), tc.last) {
				t.Errorf("log = %q", b)
			}
			if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0o600 {
				t.Errorf("log mode %v (err %v), want 0600", fi.Mode().Perm(), err)
			}
			// A notes ref that does not exist prints nothing, which passes too.
			notes, _ := exec.Command("git", "-C", g.dir, "log", "-p", "refs/notes/warden").CombinedOutput()
			if strings.Contains(string(notes), "secret-marker-1") {
				t.Error("step output reached the notes ref")
			}
		})
	}
}

// #542: the user's gate prefix wraps the pre-push gate's steps, with the real
// `warden hold` as its command. The artifacts say what happened: the step
// itself checks that the prefix is alive while it runs, the prefix records
// its arguments and its end, and --attest-only never starts it.
func TestGoldenFleet_GatePrefixWrapsThePrePushSteps(t *testing.T) {
	t.Parallel()
	g := newGoldenRepo(t)
	g.adopt()
	tmp := t.TempDir()
	life, args := filepath.Join(tmp, "life"), filepath.Join(tmp, "args")
	prefix := filepath.Join(tmp, "prefix")
	body := "#!/bin/sh\nwhile [ \"$1\" != -- ]; do printf '%s\\n' \"$1\" >> '" + args + "'; shift; done\nshift\n" +
		"echo start >> '" + life + "'\n\"$@\"; rc=$?\necho end >> '" + life + "'\nexit $rc\n"
	if err := os.WriteFile(prefix, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	cfgDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(cfgDir, "config.yaml"), []byte("pre_push_prefix: ['"+prefix+"', 'gate:<repo>', --]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// The step passes only while the prefix is alive: started, not ended.
	cfg := "steps: { pre_push: [test] }\ncommands:\n  test: \"grep -q start '" + life + "' && ! grep -q end '" + life + "'\"\nrules: []\n"
	if err := os.WriteFile(filepath.Join(g.dir, ".warden.yaml"), []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
	g.git("add", ".warden.yaml")
	g.git("commit", "--no-verify", "-m", "a step that needs the prefix alive")
	env := []string{"WARDEN_CONFIG_DIR=" + cfgDir, "WARDEN_HOOK="}

	out, code := g.wardenEnv(env, "run", "pre-push", "--attest-only")
	if _, err := os.Stat(life); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("--attest-only started the prefix (exit %d):\n%s", code, out)
	}
	out, code = g.wardenEnv(env, "run", "pre-push")
	if code != 0 && code != 3 {
		t.Fatalf("exit %d, want a passing gate:\n%s", code, out)
	}
	if b, _ := os.ReadFile(life); string(b) != "start\nend\n" {
		t.Errorf("prefix life %q, want it started before the step and ended after:\n%s", b, out)
	}
	if b, _ := os.ReadFile(args); string(b) != "gate:"+filepath.Base(g.dir)+"\n" {
		t.Errorf("prefix arguments %q, want gate:<repo> filled in", b)
	}
	if !strings.Contains(out, "warden: queued ") || strings.Contains(out, "gate prefix failed") {
		t.Errorf("output lacks the queued line, or blames the prefix:\n%s", out)
	}
	notes, err := exec.Command("git", "-C", g.dir, "notes", "--ref=warden", "show", "HEAD").CombinedOutput()
	if err != nil {
		t.Errorf("no note for the gated commit: %v %s", err, notes)
	}
}

// #572: a queue that ends without letting the gate run stops the push: the
// step never starts, no note is written, and the exit says "try again". With
// the status named as a cancel (#546) only the message differs. A queue
// program that is not installed is a notice, and the gate runs.
func TestGoldenFleet_AGatePrefixThatEndsRunsNoGate(t *testing.T) {
	t.Parallel()
	g := newGoldenRepo(t)
	g.adopt()
	tmp := t.TempDir()
	ran := filepath.Join(tmp, "step-ran")
	prefix := filepath.Join(tmp, "prefix")
	if err := os.WriteFile(prefix, []byte("#!/bin/sh\nexit 9\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	cfg := "steps: { pre_push: [test] }\ncommands:\n  test: \"touch '" + ran + "'\"\nrules: []\n"
	if err := os.WriteFile(filepath.Join(g.dir, ".warden.yaml"), []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
	g.git("add", ".warden.yaml")
	g.git("commit", "--no-verify", "-m", "a step that leaves a mark")
	user := func(body string) []string {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return []string{"WARDEN_CONFIG_DIR=" + dir, "WARDEN_HOOK="}
	}
	hasNote := func() bool {
		return exec.Command("git", "-C", g.dir, "notes", "--ref=warden", "show", "HEAD").Run() == nil
	}

	listed := "pre_push_prefix: ['" + prefix + "', --]\npre_push_prefix_cancel_exits: [9]\n"
	for body, want := range map[string]string{
		listed: "gate prefix cancelled (exit 9); no gate ran, push again to requeue",
		"pre_push_prefix: ['" + prefix + "', --]\n": "gate prefix ended (exit 9) before it let the gate run; no gate ran",
	} {
		env := user(body)
		out, code := g.wardenEnv(env, "run", "pre-push")
		if code != 75 {
			t.Errorf("exit %d, want 75 (try again):\n%s", code, out)
		}
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
		file := filepath.Join(strings.TrimPrefix(env[0], "WARDEN_CONFIG_DIR="), "config.yaml")
		if body != listed && !strings.Contains(out, "pre_push_prefix in "+file) {
			t.Errorf("output does not name the setting and its file:\n%s", out)
		}
		if _, err := os.Stat(ran); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("the step ran:\n%s", out)
		}
		if hasNote() {
			t.Fatal("a note was written for a gate that did not run")
		}
	}

	// #577: a queue that is misspelled, or a file that cannot be read, stops
	// the push too: nobody can say that no queue was meant.
	for _, body := range []string{"pre_push_prefx: ['" + prefix + "', --]\n", "pre_push_prefix: '" + prefix + " --'\n", "pre_push_prefix: [\n"} {
		out, code := g.wardenEnv(user(body), "run", "pre-push")
		if code != 78 || !strings.Contains(out, "gate prefix cannot be used") || !strings.Contains(out, "no gate ran") || !strings.Contains(out, "To repair it: ") {
			t.Errorf("%q: exit %d, want 78, the reason and the repair:\n%s", body, code, out)
		}
		if _, err := os.Stat(ran); !errors.Is(err, os.ErrNotExist) || hasNote() {
			t.Fatalf("%q: the gate ran:\n%s", body, out)
		}
	}

	out, code := g.wardenEnv(user("pre_push_prefix: ['"+filepath.Join(tmp, "not-installed")+"', --]\n"), "run", "pre-push")
	if code != 0 && code != 3 {
		t.Fatalf("a missing queue program must not stop the gate: exit %d\n%s", code, out)
	}
	if !strings.Contains(out, "not-installed: not found), running the gate without it") {
		t.Errorf("output lacks the notice:\n%s", out)
	}
	if _, err := os.Stat(ran); err != nil || !hasNote() {
		t.Errorf("the gate did not run, or wrote no note (step mark: %v, note: %v):\n%s", err, hasNote(), out)
	}
}
