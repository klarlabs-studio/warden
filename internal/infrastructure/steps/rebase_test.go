package steps

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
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

func TestRebaseStepCleanRebase(t *testing.T) {
	dir := newGitRepo(t)

	// Build an upstream that has advanced with a non-conflicting commit, and a
	// feature branch tracking it that adds a different file. Rebasing the feature
	// branch onto the advanced upstream should apply cleanly.
	runGit(t, dir, "branch", "upstream", "main")
	runGit(t, dir, "checkout", "-q", "-b", "feature", "main")
	// Configure feature's upstream to the local upstream branch.
	runGit(t, dir, "branch", "--set-upstream-to=upstream", "feature")

	// Advance upstream with its own file.
	runGit(t, dir, "checkout", "-q", "upstream")
	if err := os.WriteFile(filepath.Join(dir, "up.txt"), []byte("up\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, dir, "add", "up.txt")
	runGit(t, dir, "commit", "-q", "-m", "upstream advance")

	// Add a distinct commit on feature.
	runGit(t, dir, "checkout", "-q", "feature")
	if err := os.WriteFile(filepath.Join(dir, "feat.txt"), []byte("feat\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, dir, "add", "feat.txt")
	runGit(t, dir, "commit", "-q", "-m", "feature work")

	res, err := NewRebaseStep().Run(context.Background(), application.StepContext{WorktreeDir: dir})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Status != domain.StepPass {
		t.Fatalf("status = %s, want pass; summary=%q findings=%+v", res.Status, res.Summary, res.Findings)
	}
	if !strings.Contains(res.Summary, "rebased onto") {
		t.Errorf("summary = %q, want it to mention rebased onto", res.Summary)
	}
	// After the rebase the upstream file must be present in the worktree.
	if _, err := os.Stat(filepath.Join(dir, "up.txt")); err != nil {
		t.Errorf("upstream file missing after rebase: %v", err)
	}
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
