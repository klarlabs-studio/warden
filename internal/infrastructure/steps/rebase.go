package steps

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"

	"go.klarlabs.de/warden/internal/application"
	"go.klarlabs.de/warden/internal/domain"
)

// RebaseStep checks the branch against its INTEGRATION BASE: a branch that
// would conflict with it is refused with the commands to bring it up to date.
//
// It never rewrites the branch (#462). It used to rebase the worktree onto the
// base, and warden then published the rebased commit in place of the one the
// developer pushed: a history rewrite nobody asked for, which invalidates every
// reviewed sha and drops merge commits the developer chose. The commit checked
// is now always the commit pushed, and rewriting it stays the developer's own,
// explicit act. The step keeps its name so existing configurations still load.
type RebaseStep struct{}

// NewRebaseStep returns the rebase step.
func NewRebaseStep() RebaseStep { return RebaseStep{} }

func (RebaseStep) Name() domain.StepName { return domain.StepRebase }

func (RebaseStep) Run(ctx context.Context, sc application.StepContext) (domain.StepResult, error) {
	if sc.AttestOnly {
		// An attest-only run vouches for the commit it was handed. A rebase
		// would check a different tree, which the runner then rightly refuses
		// to attest — so a tag or push behind the base could never be noted.
		const why = "attest-only checks the commit as it is"
		return domain.StepResult{
			Step: domain.StepRebase, Status: domain.StepPass,
			Outcome: domain.StepSkipped, OutcomeReason: why,
			Summary: "rebase: " + why + ", skipped",
		}, nil
	}
	base, why := resolveIntegrationBase(ctx, sc)
	if base == "" {
		// Nothing to rebase onto, so nothing was done: SKIPPED, not executed.
		return domain.StepResult{
			Step: domain.StepRebase, Status: domain.StepPass,
			Outcome: domain.StepSkipped, OutcomeReason: why,
			Summary: "rebase: " + why + ", skipped",
		}, nil
	}

	// A branch that already contains its base cannot conflict with it, so there
	// is nothing for a rebase to prove — and running one anyway is not a no-op:
	// `git rebase` linearises the merge commit a developer used to bring the
	// branch up to date, producing a different commit that no longer
	// fast-forwards what they published (#409). Leave history as it is.
	if _, err := gitOut(ctx, sc.WorktreeDir, "merge-base", "--is-ancestor", base, "HEAD"); err == nil {
		return domain.StepResult{
			Step: domain.StepRebase, Status: domain.StepPass,
			Summary: "already contains " + base + "; nothing to rebase",
		}, nil
	}

	// Histories with nothing in common (an orphan branch such as gh-pages)
	// have nothing to merge: merge-tree refuses them, and so would a review.
	if _, err := gitOut(ctx, sc.WorktreeDir, "merge-base", base, "HEAD"); err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() == 1 {
			why := "no history in common with " + base
			return domain.StepResult{
				Step: domain.StepRebase, Status: domain.StepPass,
				Outcome: domain.StepSkipped, OutcomeReason: why,
				Summary: "rebase: " + why + ", skipped",
			}, nil
		}
	}

	// Merge the base in memory: no commit, no ref, no worktree change.
	out, err := gitOut(ctx, sc.WorktreeDir, "merge-tree", "--write-tree", "--name-only", "--no-messages", base, "HEAD")
	var exit *exec.ExitError
	switch {
	case err == nil:
		return domain.StepResult{
			Step: domain.StepRebase, Status: domain.StepPass,
			Summary: "behind " + base + " and merges cleanly; not rebased (warden checks the commit you push and never rewrites it)",
		}, nil
	case errors.As(err, &exit) && exit.ExitCode() == 1:
		return domain.StepResult{
			Step:     domain.StepRebase,
			Status:   domain.StepFail,
			Findings: []domain.Finding{{Severity: domain.SeverityHigh, Message: conflictMessage(sc, base, out)}},
			Summary:  "conflicts with " + base,
		}, nil
	default:
		// Fail closed: an unchecked branch is not a branch that merges cleanly.
		return domain.StepResult{
			Step:   domain.StepRebase,
			Status: domain.StepFail,
			Findings: []domain.Finding{{
				Severity: domain.SeverityHigh,
				Message:  "could not check the branch against " + base + " (git merge-tree --write-tree needs git 2.38 or later): " + strings.TrimSpace(out),
			}},
			Summary: "could not check against " + base,
		}, nil
	}
}

// conflictMessage names the conflicting files and the exact commands that
// bring the branch up to date. The default keeps the published history (a
// merge); rewriting it is offered only as the developer's own explicit act.
func conflictMessage(sc application.StepContext, base, mergeTreeOut string) string {
	remote := sc.Remote
	if remote == "" {
		remote = "origin"
	}
	branch := sc.Branch
	if branch == "" {
		branch = "this branch"
	}
	var files []string
	for i, line := range strings.Split(strings.TrimSpace(mergeTreeOut), "\n") {
		if line = strings.TrimSpace(line); i > 0 && line != "" {
			files = append(files, line) // the first line is the merged tree's id
		}
	}
	return fmt.Sprintf("%s conflicts with %s (%s). warden does not rebase or push for you; bring the branch up to date, resolve the conflict, and push again:\n"+
		"  git fetch %s\n"+
		"  git merge %s\n"+
		"or, to rewrite the branch yourself:\n"+
		"  git rebase %s\n"+
		"  git push --force-with-lease",
		branch, base, strings.Join(files, ", "), remote, base, base)
}

// resolveIntegrationBase names the ref this branch is meant to merge INTO, or
// "" plus a reason when there is nothing sensible to rebase onto.
//
// It must not be the branch's own remote-tracking ref. That was the original
// behavior (`@{upstream}`) and it is correct only while the branch has never
// been rewritten: after a local rebase onto an updated main — the standard way
// to satisfy "head branch is not up to date with the base branch" —
// `origin/<branch>` still holds the commit that was just replaced, so
// `origin/<branch>..HEAD` contains MAIN's commits. The step then replays main
// onto the superseded tip and fails on main's own conflicts, refusing a push
// that was never wrong (#102).
//
// Order matches the integration point becoming less certain: the PR base the
// repo configured, then the remote's default head, then an upstream that
// genuinely points somewhere else.
func resolveIntegrationBase(ctx context.Context, sc application.StepContext) (base, why string) {
	remote := sc.Remote
	if remote == "" {
		remote = "origin"
	}
	ownRef := remote + "/" + sc.Branch

	// 1. The repo said where PRs from here go; that is the integration point.
	if sc.PRBase != "" {
		ref := remote + "/" + strings.TrimSpace(sc.PRBase)
		if refExists(ctx, sc.WorktreeDir, ref) && ref != ownRef {
			return ref, ""
		}
	}
	// 2. The remote's default branch, e.g. origin/HEAD -> origin/main.
	if head, err := gitOut(ctx, sc.WorktreeDir, "rev-parse", "--abbrev-ref", remote+"/HEAD"); err == nil {
		if ref := strings.TrimSpace(head); ref != "" && ref != ownRef && refExists(ctx, sc.WorktreeDir, ref) {
			return ref, ""
		}
	}
	// 3. An explicitly-set upstream, but ONLY when it is not this branch's own
	//    remote ref — rebasing onto that is the bug this ordering exists to
	//    avoid, not a fallback.
	if up, err := gitOut(ctx, sc.WorktreeDir, "rev-parse", "--abbrev-ref", "--symbolic-full-name", "@{upstream}"); err == nil {
		if ref := strings.TrimSpace(up); ref != "" && ref != ownRef {
			return ref, ""
		}
	}
	// Nothing but our own ref is available: a brand-new branch, or a repo whose
	// only branch is the one being pushed. Rebasing onto ourselves is a no-op at
	// best and the #102 failure at worst, so skip and say so.
	return "", "no integration base (only " + ownRef + ")"
}

// refExists reports whether ref resolves in dir.
func refExists(ctx context.Context, dir, ref string) bool {
	_, err := gitOut(ctx, dir, "rev-parse", "--verify", "--quiet", ref+"^{commit}")
	return err == nil
}

// gitOut runs git in dir and returns combined output. The environment is
// scrubbed of git's hook variables: dir is the disposable worktree, and a
// GIT_INDEX_FILE inherited from the invoking hook points at the live checkout's
// index — relatively, so it does not even resolve from here (see scrubbedEnv).
func gitOut(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	cmd.Env = scrubbedEnv()
	out, err := cmd.CombinedOutput()
	return string(out), err
}
