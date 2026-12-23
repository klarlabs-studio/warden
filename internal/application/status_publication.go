package application

import (
	"context"
	"slices"

	"go.klarlabs.de/warden/internal/domain"
)

// The states a passing run reports for its warden/gate commit status (ADR
// 0015 §1). StatusSuccess and StatusPending are what the run posted;
// StatusNotPublished means it posted nothing. They are a contract: Kiln may
// read them, so renaming one is a breaking change.
const (
	StatusSuccess      = "success"
	StatusPending      = "pending"
	StatusNotPublished = "not-published"
)

// StatusReason says why a status that was meant to be posted was not. It is
// one of a fixed set, never the forge's or git's own words: those can carry a
// token, and a caller that counts reasons needs a closed vocabulary. The
// details stay in the run's warning.
type StatusReason string

const (
	// StatusReasonNoteNotPublished: the note did not reach the remote, so
	// there was nothing on the forge's side for a status to vouch for.
	StatusReasonNoteNotPublished StatusReason = "note-not-published"
	// StatusReasonForgeUnavailable: no forge client on this machine.
	StatusReasonForgeUnavailable StatusReason = "forge-unavailable"
	// StatusReasonAnchorPushFailed: the commit could not be put on the
	// remote under its anchor ref, and the forge refuses a status for a
	// commit it has never seen.
	StatusReasonAnchorPushFailed StatusReason = "anchor-push-failed"
	// StatusReasonPostFailed: the forge refused or failed the post.
	StatusReasonPostFailed StatusReason = "post-failed"
)

// StatusReasons returns every reason, in a fixed order.
func StatusReasons() []StatusReason {
	return []StatusReason{
		StatusReasonNoteNotPublished,
		StatusReasonForgeUnavailable,
		StatusReasonAnchorPushFailed,
		StatusReasonPostFailed,
	}
}

// Known reports whether r is one of the fixed set.
func (r StatusReason) Known() bool { return slices.Contains(StatusReasons(), r) }

// StatusPublication is what became of a passing run's commit status. A run
// reports one only when a status was meant to be posted: status publishing
// on, and the run gating the branch's own commit (not a named commit). Reason
// is set only when State is StatusNotPublished.
type StatusPublication struct {
	State  string
	Reason StatusReason
}

func statusPosted(state string) *StatusPublication { return &StatusPublication{State: state} }

func statusNotPublished(reason StatusReason) *StatusPublication {
	return &StatusPublication{State: StatusNotPublished, Reason: reason}
}

// publishGateStatus posts warden/gate for a passing run of the branch's own
// commit, and reports what became of it. The warning, when there is one,
// carries the detail for a person; the StatusPublication carries only a
// state and a fixed reason, for a caller to read.
func (r *Runner) publishGateStatus(ctx context.Context, cfg domain.StatusConfig, provenance, sha string,
	run *domain.Run, record *domain.RunRecord) (published *StatusPublication, warning string) {
	state, desc := gateStatus(run, record)
	published, warning = r.publishStatus(ctx, cfg, provenance, sha, state, desc)
	if warning == "" && published != nil && published.State == StatusPending {
		warning = partialStatusWarning(cfg.StatusContext())
	}
	return published, warning
}

// publishStatus posts state and desc for sha under the configured context,
// after the checks every warden/gate status needs: the note published, a
// forge client, and the commit reachable on the remote.
func (r *Runner) publishStatus(ctx context.Context, cfg domain.StatusConfig, provenance, sha, state, desc string) (published *StatusPublication, warning string) {
	const ungated = ". This commit will read as ungated to branch protection until it is."
	// The note's own warning already says it did not reach the remote; a
	// status vouching for it would point at nothing the forge can read.
	if provenance != "published" || sha == "" {
		return statusNotPublished(StatusReasonNoteNotPublished), ""
	}
	if r.Forge == nil || !r.Forge.Available() {
		return statusNotPublished(StatusReasonForgeUnavailable),
			"gate passed but its commit status was NOT published: no forge client (gh) is available on this machine" + ungated
	}
	// The forge refuses a status for a commit it has never seen, and when
	// git is completing the push the branch has not reached it yet. Put the
	// commit there under its anchor ref first — explicitly, and checked,
	// rather than relying on the bulk anchor push that rides along with the
	// notes and is silent about failing.
	if err := r.Git.PushAnchor(r.Settings.Remote, sha); err != nil {
		return statusNotPublished(StatusReasonAnchorPushFailed),
			"gate passed but its commit status was NOT published: the commit could not be made reachable on " +
				r.Settings.Remote + " (" + err.Error() + ")" + ungated
	}
	if err := r.Forge.PublishStatus(ctx, sha, state, cfg.StatusContext(), desc); err != nil {
		return statusNotPublished(StatusReasonPostFailed),
			"gate passed but its commit status was NOT published: " + err.Error() + ungated
	}
	return statusPosted(state), ""
}
