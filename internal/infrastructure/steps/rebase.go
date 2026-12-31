package steps

import (
	"bytes"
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
	// Only exit 1 says that, and only in a complete history: in a shallow
	// clone the common history may simply not be here (#466). git failing
	// any other way is not an answer, and fails the step.
	if _, err := gitOut(ctx, sc.WorktreeDir, "merge-base", base, "HEAD"); err != nil {
		var exit *exec.ExitError
		switch {
		case !errors.As(err, &exit) || exit.ExitCode() != 1:
			return failed("could not find the history this branch shares with " + base + ": " + gitSaid(err)), nil
		case isShallow(ctx, sc.WorktreeDir):
			return failed(fmt.Sprintf("this is a shallow clone, and the history this branch shares with %s is not in it, so the branch cannot be checked against it. Fetch the history and push again:\n  git fetch --unshallow %s",
				base, remoteOf(sc))), nil
		default:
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
			Findings: []domain.Finding{{Severity: domain.SeverityHigh, Message: conflictMessage(ctx, sc, base, out)}},
			Summary:  "conflicts with " + base,
		}, nil
	default:
		// Fail closed: an unchecked branch is not a branch that merges cleanly.
		return failed("could not check the branch against " + base + " (git merge-tree --write-tree needs git 2.38 or later): " + gitSaid(err)), nil
	}
}

// failed is the step refusing, for the reason given.
func failed(why string) domain.StepResult {
	return domain.StepResult{
		Step:     domain.StepRebase,
		Status:   domain.StepFail,
		Findings: []domain.Finding{{Severity: domain.SeverityHigh, Message: why}},
		Summary:  "rebase check failed",
	}
}

// isShallow reports whether dir's repository is a shallow clone.
func isShallow(ctx context.Context, dir string) bool {
	out, err := gitOut(ctx, dir, "rev-parse", "--is-shallow-repository")
	return err == nil && strings.TrimSpace(out) == "true"
}

func remoteOf(sc application.StepContext) string {
	if sc.Remote == "" {
		return "origin"
	}
	return sc.Remote
}

// conflictMessage names the conflicting files and the exact commands that
// bring the branch up to date. The default keeps the published history (a
// merge); rewriting it is offered only as the developer's own explicit act.
func conflictMessage(ctx context.Context, sc application.StepContext, base, mergeTreeOut string) string {
	remote := remoteOf(sc)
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
	// A published branch is replaced only under a lease on the tip warden saw
	// (#466): a bare --force, or a lease on whatever the last fetch left, can
	// discard someone else's commits. An unpublished one needs no force.
	push := "git push"
	if sc.Branch != "" {
		if tip, err := gitOut(ctx, sc.WorktreeDir, "rev-parse", "--verify", "--quiet", "refs/remotes/"+remote+"/"+sc.Branch+"^{commit}"); err == nil {
			push = fmt.Sprintf("git push --force-with-lease=%s:%s %s %s", sc.Branch, strings.TrimSpace(tip), remote, sc.Branch)
		}
	}
	return fmt.Sprintf("%s conflicts with %s (%s). warden does not rebase or push for you; bring the branch up to date, resolve the conflict, and push again:\n"+
		"  git fetch %s\n"+
		"  git merge %s\n"+
		"or, to rewrite the branch yourself:\n"+
		"  git rebase %s\n"+
		"  %s",
		branch, base, strings.Join(files, ", "), remote, base, base, push)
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

// gitOut runs git in dir and returns what it answered: its stdout, and only
// that. git prints hints and warnings on stderr beside a correct answer, which
// read with it turn a commit id into a sentence (#607). When git fails, the
// error carries what it said (gitSaid).
func gitOut(ctx context.Context, dir string, args ...string) (string, error) {
	out, _, err := gitRun(ctx, dir, args...)
	return out, err
}

// gitRun is gitOut that also returns stderr. The environment is scrubbed of
// git's hook variables: dir is the disposable worktree, and a GIT_INDEX_FILE
// inherited from the invoking hook points at the live checkout's index —
// relatively, so it does not even resolve from here (see scrubbedEnv). LC_ALL
// keeps git's words the ones warden knows.
func gitRun(ctx context.Context, dir string, args ...string) (stdout, stderr string, err error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	cmd.Env = append(scrubbedEnv(), "LC_ALL=C")
	var out, said bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &said
	if err := cmd.Run(); err != nil {
		return out.String(), said.String(), &gitError{err: err, said: strings.TrimSpace(said.String())}
	}
	return out.String(), said.String(), nil
}

// gitError is a git command that failed, with what git said about it. It
// unwraps to the *exec.ExitError, whose exit code some callers read.
type gitError struct {
	err  error
	said string
}

func (e *gitError) Error() string {
	if e.said == "" {
		return e.err.Error()
	}
	return e.err.Error() + ": " + e.said
}

func (e *gitError) Unwrap() error { return e.err }

// gitSaid is git's own message for a failed command, or how it failed when it
// said nothing.
func gitSaid(err error) string {
	var ge *gitError
	if errors.As(err, &ge) && ge.said != "" {
		return ge.said
	}
	return err.Error()
}
