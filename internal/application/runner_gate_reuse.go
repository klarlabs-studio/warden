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
// composed or kept-local note is the caller's, and without a signer, a store
// and a note reader there is nothing to stand on.
func (r *Runner) gateReuseAllowed() bool {
	s := r.Settings
	return r.GatePasses != nil && r.ReadNoteOf != nil && r.Signer != nil &&
		!s.AttestOnly && s.Commit == "" && !s.KeepNoteLocal && s.ComposeRecord == nil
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
	return domain.GatePassQuery{Commit: commit, Tree: tree, Branch: branch, Remote: r.Settings.Remote, PushBase: base, PolicyDigest: policy}, true
}

// reusablePass is the stored pass for q, if the commit's note is still the
// very note that gate wrote and still is a full, first-hand gate of this
// commit by this machine's key (ADR 0016 §1.2). Anything less runs the gate.
func (r *Runner) reusablePass(q domain.GatePassQuery) (domain.GatePass, *domain.RunRecord, bool) {
	pass, ok := r.GatePasses.Lookup(q, r.now())
	if !ok {
		return domain.GatePass{}, nil, false
	}
	rec, blob, err := r.ReadNoteOf(q.Commit)
	if err != nil || rec == nil || blob == "" || blob != pass.NoteBlob {
		return domain.GatePass{}, nil, false
	}
	if !rec.Attests(q.Commit) || !rec.VerifySignature() ||
		rec.PublicKey != r.Signer.PublicKey() || rec.Algorithm != r.Signer.Algorithm() ||
		!rec.FullScope() || rec.ReattestedFrom != "" || rec.IsExternal() {
		return domain.GatePass{}, nil, false
	}
	return pass, rec, true
}

// reuseGate is the pre-push run that reuses a passed gate: no step runs and
// no note is written. It publishes the notes and the status again, as a pass
// does, so a note or status lost with the transport is retried, and leaves
// the push to git. ok is false when the gate must run.
func (r *Runner) reuseGate(ctx context.Context, resolved domain.ResolvedPolicy, branch, seedTip string, cfg domain.Config) (RunResult, bool) {
	if !r.gateReuseAllowed() {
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
	pass, rec, ok := r.reusablePass(q)
	if !ok {
		return RunResult{}, false
	}
	provenance := "local"
	var warnings []string
	_ = r.Git.AnchorAttested(seedTip)
	if err := r.Git.PushNotes(r.Settings.Remote); err != nil {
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
		Hook:             domain.PrePush,
		Outcome:          domain.OutcomePassed,
		Record:           rec,
		Message:          msg,
		Provenance:       provenance,
		GitCompletesPush: true,
		Warnings:         warnings,
		ReusedGate:       &ReusedGate{Commit: seedTip, NoteBlob: pass.NoteBlob, PassedAt: pass.CreatedAt},
	}
	if cfg.Status.IsEnabled() {
		run := r.newRun(domain.PrePush, resolved, branch)
		var warn string
		res.Status, warn = r.publishGateStatus(ctx, cfg.Status, provenance, seedTip, run, rec)
		if warn != "" {
			res.Warnings = append(res.Warnings, warn)
		}
	}
	return res, true
}

// recordGatePass saves the pass after a passing pre-push whose note was
// written and whose push git completes. Best-effort, like the prediction
// cache: a pass that is not saved only costs the next reuse.
func (r *Runner) recordGatePass(resolved domain.ResolvedPolicy, branch, commit, spanBase string) {
	if !r.gateReuseAllowed() {
		return
	}
	q, ok := r.gatePassQuery(resolved, branch, commit)
	if !ok || q.PushBase != spanBase {
		return
	}
	_, blob, err := r.ReadNoteOf(commit)
	if err != nil || blob == "" {
		return
	}
	_ = r.GatePasses.Save(domain.GatePass{
		Commit: q.Commit, Tree: q.Tree, Branch: q.Branch, Remote: q.Remote,
		PushBase: q.PushBase, PolicyDigest: q.PolicyDigest,
		NoteBlob: blob, CreatedAt: r.now().UTC(),
	})
}
