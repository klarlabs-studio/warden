package service

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"go.klarlabs.de/warden/internal/application"
	"go.klarlabs.de/warden/internal/domain"
	"go.klarlabs.de/warden/internal/infrastructure/git"
)

// MergeResultOutcome is what AttestMergeResult did (ADR 0012).
type MergeResultOutcome struct {
	// Head and Base are the commits merged: the checkout's HEAD and the
	// remote base's tip, as fetched.
	Head, Base string
	// BaseRef names the base as the caller gave it ("origin/main").
	BaseRef string
	// Commit is the merge result built, empty when none was.
	Commit string
	// UpToDate is set when Head already contains Base: update-branch makes
	// no merge, and Head's own note covers the branch.
	UpToDate bool
	// Conflict is set when the merge does not resolve cleanly: there is no
	// merge result, so nothing is attested.
	Conflict bool
	// Run is the gate run of Commit, when one ran.
	Run application.RunResult
	// Ref is the ref Commit was published under, when it was. RefError says
	// why it was not, after a passing run.
	Ref      string
	RefError string
}

// Attested reports whether the merge result was gated, noted and published
// with the ref a verifier fetches it by.
func (o MergeResultOutcome) Attested() bool {
	return o.Commit != "" && o.Run.Outcome == domain.OutcomePassed && o.Run.Provenance == "published" && o.Ref != ""
}

// What stops a merge-result run before any gate runs, classified so the
// caller can tell the machine from the invocation (errors.Is). An error that
// is none of these (histories that share nothing, say) is about the change.
var (
	// ErrMergeResultUsage: the request itself is wrong (a base on another
	// remote than the gate's, a ref git does not accept).
	ErrMergeResultUsage = errors.New("invalid --merge-result")
	// ErrMergeBaseUnavailable: the base could not be fetched or resolved,
	// which a retry can fix (the network, the remote).
	ErrMergeBaseUnavailable = errors.New("the base could not be fetched")
	// ErrMergeResultCheckout: the checkout cannot build a merge result (no
	// commit, a detached HEAD), which a retry cannot fix.
	ErrMergeResultCheckout = errors.New("the checkout has no branch head to merge into")
)

// ParseMergeBase splits a --merge-result value, "<remote>/<branch>", at its
// first slash; the branch may contain more. Both must form a ref git
// accepts: the branch is spliced into a refspec and a ref name.
func ParseMergeBase(ref string) (remote, branch string, err error) {
	remote, branch, ok := strings.Cut(ref, "/")
	if !ok || remote == "" || branch == "" || strings.HasPrefix(remote, "-") || strings.HasPrefix(branch, "-") {
		return "", "", fmt.Errorf("--merge-result takes <remote>/<base branch>, e.g. origin/main; got %q", ref)
	}
	if err := git.CheckRemoteBranch(remote, branch); err != nil {
		return "", "", fmt.Errorf("--merge-result %q: %w", ref, err)
	}
	return remote, branch, nil
}

// AttestMergeResult builds the commit a forge's update-branch would make from
// the checkout's HEAD and baseRef, and gates it (ADR 0012): M' = merge(H, B),
// parents [H, B], the tree git's merge produces, gated in its own worktree
// as an attest-only run of that commit, its note published with the notes
// and the commit itself under refs/warden/merge/<M'> so a verifier can read
// its tree and parents.
//
// The base is fetched first, so M' is the merge the forge would make now. A
// conflict attests nothing. Nothing moves: no branch, no index, no working
// tree. It is the caller's request, never the configuration's.
func (s *Service) AttestMergeResult(ctx context.Context, baseRef string) (MergeResultOutcome, error) {
	out := MergeResultOutcome{BaseRef: baseRef}
	remote, base, err := ParseMergeBase(baseRef)
	if err != nil {
		return out, fmt.Errorf("%w: %w", ErrMergeResultUsage, err)
	}
	// The note and the merge ref are published to the gate's remote, and a
	// verifier fetches them from there. A base on another remote would put
	// the proof where nobody looks, beside a base nobody there reviews.
	gateRemote := s.runner.Settings.Remote
	if remote != gateRemote {
		return out, fmt.Errorf("%w %s: the base must be on %s, the remote this gate publishes its proofs to", ErrMergeResultUsage, baseRef, gateRemote)
	}
	if err := s.repo.FetchBranch(remote, base); err != nil {
		return out, fmt.Errorf("%w: fetch %s: %w", ErrMergeBaseUnavailable, baseRef, err)
	}
	if out.Head, err = s.repo.HeadSHA(); err != nil {
		return out, fmt.Errorf("%w: %w", ErrMergeResultCheckout, err)
	}
	if out.Base, err = s.repo.ResolveSHA("refs/remotes/" + remote + "/" + base); err != nil {
		return out, fmt.Errorf("%w: %s: %w", ErrMergeBaseUnavailable, baseRef, err)
	}
	if out.UpToDate, err = s.repo.IsAncestor(out.Base, out.Head); err != nil || out.UpToDate {
		return out, err
	}
	branch, err := s.repo.CurrentBranch()
	if err != nil || branch == "" || branch == "HEAD" {
		return out, fmt.Errorf("%w: current branch: %v", ErrMergeResultCheckout, err)
	}
	// The message a forge writes for update-branch. It is metadata, which the
	// equivalence ignores; matching it only keeps a step that reads it as
	// close to the forge's commit as warden can make it.
	msg := fmt.Sprintf("Merge branch '%s' into %s", base, branch)
	commit, conflict, err := s.repo.MergeResult(out.Head, out.Base, msg)
	if err != nil || conflict {
		out.Conflict = conflict
		return out, err
	}
	out.Commit = commit

	saved := s.runner.Settings
	defer func() { s.runner.Settings = saved }()
	s.runner.Settings.AttestOnly = true
	s.runner.Settings.Commit = commit
	// Git's pushed-ref pins describe the push of HEAD, not this commit.
	s.runner.Settings.ExpectedPushBranch, s.runner.Settings.ExpectedPushTip = "", ""
	if out.Run, err = s.runner.Run(ctx, domain.PrePush); err != nil {
		return out, err
	}
	if out.Run.Outcome != domain.OutcomePassed || out.Run.Provenance == "missing" {
		return out, nil
	}
	if err := s.repo.PushMergeRef(gateRemote, commit); err != nil {
		out.RefError = err.Error()
		return out, nil
	}
	out.Ref = git.MergeRefPrefix + commit
	return out, nil
}

// configAt adapts configurationAt to the runner's ConfigAt.
func (s *Service) configAt(rev string) (domain.Config, error) {
	cfg, _, err := s.configurationAt(rev)
	return cfg, err
}
