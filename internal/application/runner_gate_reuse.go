package application

import (
	"context"
	"fmt"
	"time"

	"go.klarlabs.de/warden/internal/domain"
)

// GatePasses stores this machine's signed gate passes (ADR 0016).
type GatePasses interface {
	// Lookup returns the pass matching q exactly at now, or false.
	Lookup(q domain.GatePassQuery, now time.Time) (domain.GatePass, bool)
	// Save signs and stores a pass. A failure only costs the next reuse.
	Save(p domain.GatePass) error
}

// PushURLReader is a digest of every URL git pushes to for a remote, as git
// resolves them. An error means the destination is not known: no reuse.
type PushURLReader func(remote string) (string, error)

// NoteReader reads a commit's note hash-verified and names the note blob it
// read. No note is (nil, "", nil).
type NoteReader func(sha string) (rec *domain.RunRecord, blob string, err error)

// ReusedGate describes a pre-push that reused this machine's passed gate
// instead of running it (ADR 0016 §1.3).
type ReusedGate struct {
	Commit   string    `json:"commit"`
	NoteBlob string    `json:"note_blob"`
	PassedAt time.Time `json:"passed_at"`
}

// gateReuseAllowed reports whether this run may reuse, or record, a gate
// pass at all: a plain pre-push of the branch, with the note published by
// the run. --attest-only pushes nothing, a named commit is on no branch, a
// composed or kept-local note is the caller's, a proof key other than the
// default commit key or a runner id asks for a note this run would write
// differently, and without a signer, a
// store and a note reader there is nothing to stand on.
func (r *Runner) gateReuseAllowed() bool {
	s := r.Settings
	return r.GatePasses != nil && r.ReadNoteOf != nil && r.PushURLDigest != nil && r.Signer != nil &&
		!s.AttestOnly && s.Commit == "" && !s.KeepNoteLocal && s.ComposeRecord == nil &&
		(s.ProofKey == "" || s.ProofKey == domain.ProofKeyCommit) && s.RunnerID == ""
}

// pushTarget is the remote a pass is for. What credentials finds depends on it,
// so a pass for one remote is none for another. A gate without git's push names
// warden's own: it judged for every remote.
func (r *Runner) pushTarget() string {
	if r.Settings.PushTarget != "" {
		return r.Settings.PushTarget
	}
	return r.Settings.Remote
}

// gatePassQuery is what a pass for this push must match: the commit and its
// tree, the branch and remote, the push base (the remote branch's value the
// gate measures from), and the resolved policy. Any part that cannot be read
// means no query, and the gate runs.
func (r *Runner) gatePassQuery(resolved domain.ResolvedPolicy, branch, commit string) (domain.GatePassQuery, bool) {
	tree, err := r.Git.CommitTree(commit)
	if err != nil || tree == "" {
		return domain.GatePassQuery{}, false
	}
	base, err := r.Git.PushSpanBase(r.Settings.Remote, branch)
	if err != nil {
		return domain.GatePassQuery{}, false
	}
	policy, err := domain.DigestJSON(resolved)
	if err != nil {
		return domain.GatePassQuery{}, false
	}
	url, err := r.PushURLDigest(r.pushTarget())
	if err != nil || url == "" {
		return domain.GatePassQuery{}, false
	}
	return domain.GatePassQuery{Commit: commit, Tree: tree, Branch: branch, Remote: r.pushTarget(), PushURL: url, PushBase: base, PolicyDigest: policy}, true
}

// reusablePass is the stored pass for q, if the commit's note is still the
// very note that gate wrote and still is a full, first-hand gate of this
// commit by this machine's key (ADR 0016 §1.2). Anything less runs the gate.
func (r *Runner) reusablePass(q domain.GatePassQuery) (pass domain.GatePass, rec *domain.RunRecord, local, ok bool) {
	pass, ok = r.GatePasses.Lookup(q, r.now())
	if !ok {
		return domain.GatePass{}, nil, false, false
	}
	rec, blob, local, err := r.noteOfPass(q.Commit)
	if err != nil || rec == nil || blob == "" || blob != pass.NoteBlob {
		return domain.GatePass{}, nil, false, false
	}
	if !rec.Attests(q.Commit) || !rec.VerifySignature() ||
		rec.PublicKey != r.Signer.PublicKey() || rec.Algorithm != r.Signer.Algorithm() ||
		!rec.FullScope() || rec.ReattestedFrom != "" || rec.IsExternal() {
		return domain.GatePass{}, nil, false, false
	}
	return pass, rec, local, true
}

// noteOfPass is the commit's note or, when it has none, the one a gate by hand
// kept in this clone (ADR 0016 §1.4).
func (r *Runner) noteOfPass(commit string) (rec *domain.RunRecord, blob string, local bool, err error) {
	rec, blob, err = r.ReadNoteOf(commit)
	if err != nil || rec != nil || blob != "" || r.ReadLocalNoteOf == nil {
		return rec, blob, false, err
	}
	rec, blob, err = r.ReadLocalNoteOf(commit)
	return rec, blob, true, err
}

// reuseGate is the pre-push run that reuses a passed gate: no step runs and
// no note is written. It publishes the notes and the status again, as a pass
// does, so a note or status lost with the transport is retried, and leaves
// the push to git. ok is false when the gate must run. A run cancelled while
// publishing returns an aborted result, which stops git's push.
func (r *Runner) reuseGate(ctx context.Context, resolved domain.ResolvedPolicy, branch, seedTip string, cfg domain.Config) (RunResult, bool) {
	// A run already cancelled reuses nothing: the gate's own path aborts it
	// before any push.
	if ctx.Err() != nil {
		return RunResult{}, false
	}
	// Only a push git is making: its hook input names the tip. A gate run by
	// hand is asked to run, and so is a dry run: reuse publishes.
	if !r.gateReuseAllowed() || r.Settings.ExpectedPushTip == "" || r.Settings.PushTarget == "" || r.Settings.ByHand {
		return RunResult{}, false
	}
	// Only a push git would complete: warden opening a PR, or a rewrite that
	// needs a force, is warden's own push, and that is not what failed.
	if cfg.PR.Enabled && r.Forge != nil && r.Forge.Available() {
		return RunResult{}, false
	}
	if rewrites, err := r.Git.PushRewritesHistory(r.Settings.Remote, branch); err != nil || rewrites {
		return RunResult{}, false
	}
	q, ok := r.gatePassQuery(resolved, branch, seedTip)
	if !ok {
		return RunResult{}, false
	}
	pass, rec, local, ok := r.reusablePass(q)
	if !ok {
		return RunResult{}, false
	}
	// A profile that requires a trace for a declared agent judges the
	// signals of THIS push: the environment may now declare an agent the
	// first push did not. The note's trace must satisfy it, or the gate runs.
	if !r.authorshipStillHolds(resolved, cfg, rec) {
		return RunResult{}, false
	}
	if !r.runnerUnchanged(ctx, rec, seedTip) {
		return RunResult{}, false
	}
	// Whoever withdrew the push gets no gate instead, and nothing is published.
	if err := r.stillWanted(); err != nil {
		return RunResult{Hook: domain.PrePush, Outcome: domain.OutcomeAborted, Message: err.Error() + "; nothing was published or pushed"}, true
	}
	// The gate ran by hand: its note becomes the commit's note, unchanged. If
	// it cannot, the gate runs.
	if local && r.Git.PromoteLocalNote(seedTip, pass.NoteBlob) != nil {
		return RunResult{}, false
	}
	provenance := "local"
	var warnings []string
	_ = r.Git.AnchorAttested(seedTip)
	if err := r.Git.PushNotes(r.Settings.Remote, seedTip); err != nil {
		warnings = append(warnings, "provenance note NOT published: "+err.Error()+
			". This commit will read as ungated to everyone else until the note reaches the remote.")
	} else {
		provenance = "published"
	}
	msg := fmt.Sprintf("gate passed at %s for %s; reused, no steps run (note %s)",
		pass.CreatedAt.UTC().Format(time.RFC3339), short12(seedTip), short12(pass.NoteBlob))
	if provenance != "published" {
		msg = "checks passed; provenance incomplete; git push stopped before publication (" + msg + ")"
	}
	res := RunResult{
		Hook:    domain.PrePush,
		Outcome: domain.OutcomePassed,
		Record:  rec,
		// Only what this push does not run: the result lists no steps.
		Policy:           domain.ResolvedPolicy{Elsewhere: resolved.Elsewhere},
		Message:          msg,
		Provenance:       provenance,
		GitCompletesPush: true,
		Warnings:         warnings,
		ReusedGate:       &ReusedGate{Commit: seedTip, NoteBlob: pass.NoteBlob, PassedAt: pass.CreatedAt},
	}
	if cfg.Status.IsEnabled() {
		var warn string
		res.Status, warn = r.publishStatus(ctx, cfg.Status, provenance, seedTip, StatusSuccess, reusedStatusDescription(rec, resolved.Elsewhere...))
		if warn != "" {
			res.Warnings = append(res.Warnings, warn)
		}
	}
	// Cancelled while publishing: the pass must not let git's push through.
	// The run aborts, as the gate does when cancelled before its push.
	if ctx.Err() != nil {
		return RunResult{Hook: domain.PrePush, Outcome: domain.OutcomeAborted, Message: "run cancelled before push"}, true
	}
	return res, true
}

// authorshipStillHolds applies the profile's trace requirement for declared
// agents (strict@1) to this push's signals and the reused note's trace.
func (r *Runner) authorshipStillHolds(resolved domain.ResolvedPolicy, cfg domain.Config, rec *domain.RunRecord) bool {
	p, ok, err := runProfile(resolved)
	if err != nil {
		return false
	}
	if !ok || !p.RequiresTraceForDeclaredAgents() {
		return true
	}
	signals, err := r.observeAuthorship(rec.CoversFrom, rec.CommitSHA)
	if err != nil {
		return false
	}
	return requireTraceForDeclaredAgent(p, signals, rec.AgentTrace, cfg) == nil
}

// reusedStatusDescription describes the reused note's own steps, never the
// current policy's: a step the note records as cached or skipped is not
// shown as run, and "reused" says no step ran now.
func reusedStatusDescription(rec *domain.RunRecord, elsewhere ...domain.ElsewhereStep) string {
	const head = "warden gate passed, reused"
	if len(rec.StepsRun) == 0 {
		return describeStatus(head, elsewhere, "")
	}
	notes := map[domain.StepName]string{}
	for step, obs := range rec.StepOutcomes {
		switch {
		case obs.Outcome != "" && obs.Outcome != domain.StepExecuted:
			notes[step] = string(obs.Outcome)
		case obs.Agent != "":
			// An agent ran it: that is all exit 0 says (#532).
			notes[step] = domain.AgentRanLabel
		}
	}
	if rec.StepOutcomes == nil {
		// Without recorded outcomes the note does not say which steps ran.
		if len(elsewhere) == 0 {
			return head + " (steps as recorded in the note)"
		}
		return describeStatus(head, elsewhere, "") + "; steps as recorded in the note"
	}
	return describeStatus(head, elsewhere, domain.DescribeSteps(rec.StepsRun, notes))
}

// recordGatePass saves the pass after a passing pre-push whose note was
// written and whose push git completes. Best-effort, like the prediction
// cache: a pass that is not saved only costs the next reuse. The note read
// back must be the one this run wrote (its run id and signature); a note
// that changed in between gets no pass.
func (r *Runner) recordGatePass(resolved domain.ResolvedPolicy, branch, commit, spanBase string, written *domain.RunRecord) {
	if !r.gateReuseAllowed() || written == nil || written.Signature == "" {
		return
	}
	q, ok := r.gatePassQuery(resolved, branch, commit)
	if !ok || q.PushBase != spanBase {
		return
	}
	read := r.ReadNoteOf
	if r.Settings.ByHand && !r.Settings.Publish {
		read = r.ReadLocalNoteOf
	}
	if read == nil {
		return
	}
	rec, blob, err := read(commit)
	if err != nil || rec == nil || blob == "" || rec.RunID != written.RunID || rec.Signature != written.Signature {
		return
	}
	_ = r.GatePasses.Save(domain.GatePass{
		Commit: q.Commit, Tree: q.Tree, Branch: q.Branch, Remote: q.Remote, PushURL: q.PushURL,
		PushBase: q.PushBase, PolicyDigest: q.PolicyDigest,
		NoteBlob: blob, CreatedAt: r.now().UTC(),
	})
}
