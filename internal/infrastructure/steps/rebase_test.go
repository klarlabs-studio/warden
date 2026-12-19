package steps

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"go.klarlabs.de/warden/internal/application"
	"go.klarlabs.de/warden/internal/domain"
)

// newGitRepo initializes a temp git repo with one commit and returns its dir.
// It skips the test when git is unavailable so the suite stays green without a
// git CLI.
func newGitRepo(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}
	dir := t.TempDir()
	runGit(t, dir, "init", "-q", "-b", "main")
	runGit(t, dir, "config", "user.email", "warden-test")
	runGit(t, dir, "config", "user.name", "Warden Test")
	runGit(t, dir, "config", "commit.gpgsign", "false")
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, dir, "add", "README.md")
	runGit(t, dir, "commit", "-q", "-m", "initial commit")
	return dir
}

func runGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
}

func TestRebaseStepNoUpstream(t *testing.T) {
	dir := newGitRepo(t)
	res, err := NewRebaseStep().Run(context.Background(), application.StepContext{WorktreeDir: dir})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Status != domain.StepPass {
		t.Errorf("status = %s, want pass", res.Status)
	}
	if !strings.Contains(res.Summary, "no integration base") {
		t.Errorf("summary = %q, want it to say there is no integration base", res.Summary)
	}
	// Nothing was rebased, so the step did not execute.
	if res.Outcome != domain.StepSkipped || !strings.Contains(res.OutcomeReason, "no integration base") {
		t.Errorf("a rebase with no base must be marked skipped, got %q (%q)", res.Outcome, res.OutcomeReason)
	}
}

// behindBase builds feature one commit ahead of main's old tip, with main
// advanced by a commit feature lacks; upstream tracks main. conflict makes
// both sides edit README.md.
func behindBase(t *testing.T, conflict bool) string {
	t.Helper()
	dir := newGitRepo(t)
	runGit(t, dir, "branch", "upstream", "main")
	runGit(t, dir, "checkout", "-q", "-b", "feature", "main")
	runGit(t, dir, "branch", "--set-upstream-to=upstream", "feature")
	runGit(t, dir, "checkout", "-q", "upstream")
	upFile := "up.txt"
	if conflict {
		upFile = "README.md"
	}
	if err := os.WriteFile(filepath.Join(dir, upFile), []byte("upstream\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, dir, "add", upFile)
	runGit(t, dir, "commit", "-q", "-m", "upstream advance")
	runGit(t, dir, "checkout", "-q", "feature")
	featFile := "feat.txt"
	if conflict {
		featFile = "README.md"
	}
	if err := os.WriteFile(filepath.Join(dir, featFile), []byte("feature\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, dir, "add", featFile)
	runGit(t, dir, "commit", "-q", "-m", "feature work")
	return dir
}

// #462: the gate never rewrites the branch it was handed. A branch behind its
// base that merges cleanly passes as it is: the commit checked is the commit
// the developer pushes.
func TestRebaseStepNeverRewritesABranchBehindItsBase(t *testing.T) {
	dir := behindBase(t, false)
	before := gitHead(t, dir)

	res, err := NewRebaseStep().Run(context.Background(), application.StepContext{WorktreeDir: dir})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if after := gitHead(t, dir); after != before {
		t.Fatalf("the step moved HEAD from %s to %s: it rewrote the branch", before, after)
	}
	if res.Status != domain.StepPass {
		t.Fatalf("status = %s, want pass; summary=%q findings=%+v", res.Status, res.Summary, res.Findings)
	}
	if !strings.Contains(res.Summary, "upstream") || !strings.Contains(res.Summary, "not rebased") {
		t.Errorf("summary = %q, want it to name the base and say the branch was not rebased", res.Summary)
	}
	if _, err := os.Stat(filepath.Join(dir, "up.txt")); err == nil {
		t.Error("the base's file appeared in the worktree: the branch was rewritten")
	}
}

// A branch that conflicts with its base is refused with the exact commands to
// bring it up to date, and left exactly as it was.
func TestRebaseStepRefusesAConflictWithTheCommandAndLeavesTheBranch(t *testing.T) {
	dir := behindBase(t, true)
	before := gitHead(t, dir)

	res, err := NewRebaseStep().Run(context.Background(), application.StepContext{WorktreeDir: dir})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if after := gitHead(t, dir); after != before {
		t.Fatalf("the step moved HEAD from %s to %s", before, after)
	}
	if res.Status != domain.StepFail || len(res.Findings) == 0 {
		t.Fatalf("want a failing step with a finding, got status=%s findings=%+v", res.Status, res.Findings)
	}
	msg := res.Findings[0].Message
	for _, want := range []string{"conflicts with upstream", "git merge upstream", "git rebase upstream", "README.md"} {
		if !strings.Contains(msg, want) {
			t.Errorf("the refusal should contain %q:\n%s", want, msg)
		}
	}
	// The branch is not published, so rewriting it needs no force at all.
	if strings.Contains(msg, "--force") {
		t.Errorf("an unpublished branch needs no force, the advice names one:\n%s", msg)
	}
	if st := gitStatus(t, dir); st != "" {
		t.Errorf("the refused step left the worktree dirty:\n%s", st)
	}
}

func gitStatus(t *testing.T, dir string) string {
	t.Helper()
	cmd := exec.Command("git", "status", "--porcelain")
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(out))
}

// An attest-only run attests the commit it was handed. Rebasing it would check
// a different tree — the runner then refuses the note, so a tag or push that
// is not at the base's tip could never be attested. Found on a build box: a
// release tag behind main was rebased onto main on every tick and failed with
// "tree rewritten during an attest-only run".
func TestRebaseStepSkipsUnderAttestOnly(t *testing.T) {
	dir := newGitRepo(t)
	runGit(t, dir, "branch", "upstream", "main")
	runGit(t, dir, "checkout", "-q", "-b", "feature", "main")
	runGit(t, dir, "branch", "--set-upstream-to=upstream", "feature")
	runGit(t, dir, "checkout", "-q", "upstream")
	if err := os.WriteFile(filepath.Join(dir, "up.txt"), []byte("up\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, dir, "add", "up.txt")
	runGit(t, dir, "commit", "-q", "-m", "upstream advance")
	runGit(t, dir, "checkout", "-q", "feature")
	before := gitHead(t, dir)

	res, err := NewRebaseStep().Run(context.Background(), application.StepContext{WorktreeDir: dir, AttestOnly: true})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if after := gitHead(t, dir); after != before {
		t.Fatalf("attest-only rebase moved HEAD from %s to %s", before, after)
	}
	if res.Status != domain.StepPass || res.Outcome != domain.StepSkipped {
		t.Errorf("want a skipped pass, got status=%s outcome=%q", res.Status, res.Outcome)
	}
	if !strings.Contains(res.OutcomeReason, "attest-only") {
		t.Errorf("reason = %q, want it to name attest-only", res.OutcomeReason)
	}
}

func gitHead(t *testing.T, dir string) string {
	t.Helper()
	out, err := exec.Command("git", "-C", dir, "rev-parse", "HEAD").Output()
	if err != nil {
		t.Fatalf("rev-parse HEAD: %v", err)
	}
	return strings.TrimSpace(string(out))
}

func TestRebaseStepName(t *testing.T) {
	if NewRebaseStep().Name() != domain.StepRebase {
		t.Errorf("Name() = %s, want rebase", NewRebaseStep().Name())
	}
}

// A branch brought up to date by merging its base already contains it, so the
// step must leave the merge commit alone. `git rebase` would linearise it into a
// different commit that no longer fast-forwards what was published (#409).
func TestRebaseStepKeepsABranchThatAlreadyContainsItsBase(t *testing.T) {
	dir := newGitRepo(t)
	runGit(t, dir, "branch", "upstream", "main")
	runGit(t, dir, "checkout", "-q", "-b", "feature", "main")
	runGit(t, dir, "branch", "--set-upstream-to=upstream", "feature")
	if err := os.WriteFile(filepath.Join(dir, "feat.txt"), []byte("feat\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, dir, "add", "feat.txt")
	runGit(t, dir, "commit", "-q", "-m", "feature work")
	runGit(t, dir, "checkout", "-q", "upstream")
	if err := os.WriteFile(filepath.Join(dir, "up.txt"), []byte("up\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, dir, "add", "up.txt")
	runGit(t, dir, "commit", "-q", "-m", "upstream advance")
	runGit(t, dir, "checkout", "-q", "feature")
	runGit(t, dir, "merge", "-q", "--no-edit", "upstream")
	before := strings.TrimSpace(gitOutput(t, dir, "rev-parse", "HEAD"))

	res, err := NewRebaseStep().Run(context.Background(), application.StepContext{WorktreeDir: dir})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Status != domain.StepPass {
		t.Fatalf("status = %s, want pass; summary=%q", res.Status, res.Summary)
	}
	if after := strings.TrimSpace(gitOutput(t, dir, "rev-parse", "HEAD")); after != before {
		t.Fatalf("HEAD moved from the merge commit %s to %s: the step rewrote history it had no reason to", before, after)
	}
	if !strings.Contains(res.Summary, "already contains") {
		t.Errorf("summary = %q, want it to say the branch already contains its base", res.Summary)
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
	return string(out)
}

// An orphan branch shares no history with the base: nothing to check, so the
// step skips and says why, and changes nothing.
func TestRebaseStepSkipsABranchWithNoHistoryInCommon(t *testing.T) {
	dir := newGitRepo(t)
	runGit(t, dir, "branch", "upstream", "main")
	runGit(t, dir, "checkout", "-q", "--orphan", "pages")
	runGit(t, dir, "rm", "-rq", "--cached", ".")
	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte("pages\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, dir, "add", "index.html")
	runGit(t, dir, "commit", "-q", "-m", "pages")
	runGit(t, dir, "branch", "--set-upstream-to=upstream", "pages")
	before := gitHead(t, dir)

	res, err := NewRebaseStep().Run(context.Background(), application.StepContext{WorktreeDir: dir})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if after := gitHead(t, dir); after != before {
		t.Fatalf("the step moved HEAD from %s to %s", before, after)
	}
	if res.Status != domain.StepPass || res.Outcome != domain.StepSkipped || !strings.Contains(res.OutcomeReason, "no history in common") {
		t.Errorf("want a skipped pass naming the missing common history, got status=%s outcome=%q reason=%q", res.Status, res.Outcome, res.OutcomeReason)
	}
}

// A git that cannot run the check (older than 2.38, no merge-tree
// --write-tree) fails the step: an unchecked branch is not a clean one.
func TestRebaseStepFailsClosedWhenGitCannotCheck(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake git is a POSIX shell script")
	}
	dir := behindBase(t, false)
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git not on PATH")
	}
	bin := t.TempDir()
	fake := "#!/bin/sh\nif [ \"$1\" = merge-tree ]; then echo \"error: unknown option \\`write-tree'\" >&2; exit 129; fi\nexec \"" + realGit + "\" \"$@\"\n"
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(fake), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	res, err := NewRebaseStep().Run(context.Background(), application.StepContext{WorktreeDir: dir})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Status != domain.StepFail || len(res.Findings) == 0 || !strings.Contains(res.Findings[0].Message, "git 2.38") {
		t.Errorf("want a failing step that names the git it needs, got status=%s findings=%+v", res.Status, res.Findings)
	}
}

// fakeGit puts a git first on PATH that appends each invocation's arguments
// to the returned log and, when the arguments equal failOn exactly, exits
// with failCode instead of running git.
func fakeGit(t *testing.T, failOn string, failCode int) (log string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the fake git is a POSIX shell script")
	}
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git not on PATH")
	}
	bin := t.TempDir()
	log = filepath.Join(bin, "invocations")
	script := fmt.Sprintf("#!/bin/sh\nprintf '%%s\\n' \"$*\" >> %q\nif [ \"$*\" = %q ]; then echo 'fatal: fake failure' >&2; exit %d; fi\nexec %q \"$@\"\n",
		log, failOn, failCode, realGit)
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return log
}

func invocations(t *testing.T, log string) []string {
	t.Helper()
	data, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSpace(string(data)), "\n")
}

// #466 W7: the step never runs git rebase, not even one it aborts: on the
// clean path or the conflicting one.
func TestRebaseStepNeverInvokesGitRebase(t *testing.T) {
	for _, conflict := range []bool{false, true} {
		t.Run(fmt.Sprint("conflict=", conflict), func(t *testing.T) {
			dir := behindBase(t, conflict)
			log := fakeGit(t, "", 0)
			if _, err := NewRebaseStep().Run(context.Background(), application.StepContext{WorktreeDir: dir}); err != nil {
				t.Fatalf("Run: %v", err)
			}
			calls := invocations(t, log)
			if len(calls) < 2 {
				t.Fatalf("the fake git saw too little to judge: %q", calls)
			}
			for _, call := range calls {
				if f := strings.Fields(call); len(f) > 0 && f[0] == "rebase" {
					t.Errorf("the step ran `git %s`", call)
				}
			}
		})
	}
}

// #466 W6 and the exact lease: a published branch is rewritten only with a
// lease on the tip warden saw, never a bare --force or --force-with-lease.
func TestRebaseStepConflictAdviceLeasesThePublishedTip(t *testing.T) {
	dir := behindBase(t, true)
	published := strings.TrimSpace(gitOutput(t, dir, "rev-parse", "HEAD~1"))
	runGit(t, dir, "update-ref", "refs/remotes/origin/feature", published)

	res, err := NewRebaseStep().Run(context.Background(), application.StepContext{WorktreeDir: dir, Branch: "feature", Remote: "origin"})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Status != domain.StepFail || len(res.Findings) == 0 {
		t.Fatalf("want a refused conflict, got %s %+v", res.Status, res.Findings)
	}
	msg := res.Findings[0].Message
	if want := "git push --force-with-lease=feature:" + published + " origin feature"; !strings.Contains(msg, want) {
		t.Errorf("the advice should lease the published tip: want %q in\n%s", want, msg)
	}
	for i := strings.Index(msg, "--force"); i >= 0; {
		if !strings.HasPrefix(msg[i:], "--force-with-lease=") {
			t.Errorf("bare force in the advice at %q:\n%s", msg[i:], msg)
		}
		next := strings.Index(msg[i+1:], "--force")
		if next < 0 {
			break
		}
		i += 1 + next
	}
}

// #466 W5: only "no merge base" (exit 1) means no common history. git
// failing any other way is not an orphan branch, and is not skipped.
func TestRebaseStepFailsClosedWhenMergeBaseFails(t *testing.T) {
	dir := behindBase(t, false)
	fakeGit(t, "merge-base upstream HEAD", 128)
	res, err := NewRebaseStep().Run(context.Background(), application.StepContext{WorktreeDir: dir})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Status != domain.StepFail || res.Outcome == domain.StepSkipped {
		t.Errorf("a failing merge-base must fail the step, got status=%s outcome=%q summary=%q", res.Status, res.Outcome, res.Summary)
	}
}

// #466 4: in a shallow clone "no merge base" means the history is cut off,
// not that there is none. Say so, with the command that fetches it.
func TestRebaseStepReportsAShallowCloneInsteadOfSkipping(t *testing.T) {
	src := behindBase(t, false)
	clone := filepath.Join(t.TempDir(), "clone")
	runGit(t, t.TempDir(), "clone", "-q", "--depth", "1", "--no-single-branch", "file://"+src, clone)
	if out := strings.TrimSpace(gitOutput(t, clone, "rev-parse", "--is-shallow-repository")); out != "true" {
		t.Fatalf("the fixture is wrong: the clone is not shallow (%s)", out)
	}
	res, err := NewRebaseStep().Run(context.Background(), application.StepContext{WorktreeDir: clone, Branch: "feature", Remote: "origin", PRBase: "upstream"})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Status != domain.StepFail || len(res.Findings) == 0 {
		t.Fatalf("a shallow clone that cannot be checked must fail, got status=%s outcome=%q summary=%q", res.Status, res.Outcome, res.Summary)
	}
	msg := res.Findings[0].Message
	for _, want := range []string{"shallow", "git fetch --unshallow origin"} {
		if !strings.Contains(msg, want) {
			t.Errorf("the refusal should contain %q:\n%s", want, msg)
		}
	}
}
