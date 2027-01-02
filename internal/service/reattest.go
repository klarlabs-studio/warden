package service

import (
	"fmt"

	"go.klarlabs.de/warden/internal/domain"
)

// ReattestResult reports what Reattest did for one commit.
type ReattestResult struct {
	Target     string // the commit we tried to re-attest
	Source     string // the tree-equal, validated commit its note was carried from ("" if none found)
	Wrote      bool   // a re-attestation note was written
	AlreadyHad bool   // the target already carried a valid note; nothing to do
	// NotRechecked names the commit-scoped steps of the source run that were
	// not re-run on Target (ADR 0011). When non-empty, a note written here (or
	// found there, with AlreadyHad) is NOT a proof of Target: verify refuses
	// it, and the fix is to run the gate on Target.
	NotRechecked []domain.StepName
	// RecheckWhy says why a step declared tree_safe is in NotRechecked (see
	// VerifyResult.RecheckWhy).
	RecheckWhy []string
	// Refused reports that a note was due but none was written: the source
	// run had commit-scoped steps and they could not be re-run on Target
	// (ADR 0013), or this machine has no key to sign the record of a re-run.
	// RecheckWhy says why.
	Refused bool
	// Rechecked names the commit-scoped steps re-run on Target, when the
	// note written is a rechecked one (ADR 0013).
	Rechecked []domain.StepName
	// RecheckRefused names why Target's existing rechecked note is not a
	// proof of it (AlreadyHad), as verify recomputes it.
	RecheckRefused []string
	// Yielded is the id of the note this clone gave up, when the remote had
	// another proof of Target by the time of the push. That one stands.
	Yielded string
}

// Proven reports whether Target now carries a note that proves it.
func (r ReattestResult) Proven() bool {
	return (r.Wrote || r.AlreadyHad) && !r.Refused && len(r.NotRechecked) == 0 && len(r.RecheckRefused) == 0
}

// ReattestOptions are the caller's choices for a re-attestation.
type ReattestOptions struct {
	// Push publishes the note.
	Push bool
	// Runner is the runner identity the caller declares (ADR 0010 §4). A
	// source run with commit-scoped steps is re-attested only by re-running
	// them, which needs its tree scope to match this machine's fingerprint,
	// runner included (ADR 0013 §2); without one, it is refused.
	Runner string
}

// Reattest gives an un-noted commit a provenance note by carrying over the note
// of an already-validated commit whose tree it EXACTLY reproduces — the
// squash-merge case, where GitHub collapses a gated PR into a new commit id with
// the same content. It is deliberately conservative: it writes a note only when
// it finds a source commit whose tree SHA matches AND whose own note is intact,
// commit-bound, and validly signed. No match → it writes nothing (fail safe): a
// re-attestation never asserts validation that didn't happen, only relocates one
// that did onto content-identical bytes. The new note is re-signed with THIS
// machine's key and marked ReattestedFrom, so it is trusted-signed under the
// roster and transparently a re-attestation.
func (s *Service) Reattest(commitish string, push bool) (ReattestResult, error) {
	return s.ReattestWith(commitish, ReattestOptions{Push: push})
}

// ReattestWith is Reattest with the caller's options (see ReattestOptions).
func (s *Service) ReattestWith(commitish string, opts ReattestOptions) (ReattestResult, error) {
	push := opts.Push
	_ = s.repo.FetchNotes(s.remote) // best-effort; the source note may live on the remote

	target, err := s.repo.ResolveSHA(commitish)
	if err != nil {
		return ReattestResult{}, fmt.Errorf("resolve %q: %w", commitish, err)
	}
	if rec, _ := s.repo.ReadNote(target); rec != nil && rec.Attests(target) &&
		s.noteHoldsUnderRoster(target, rec) {
		// Already noted locally — but --push asks for the REMOTE to carry it, and
		// a note written by an earlier push-less run is exactly the case that
		// needs publishing. Returning here without pushing would report success
		// while the note stays local forever.
		had := ReattestResult{Target: target, AlreadyHad: true}
		if rec.IsPlainReattest() {
			had.NotRechecked, had.RecheckWhy = s.notRecheckedWhy(target, rec, nil)
		} else {
			had.Rechecked = rec.Rechecked
			had.RecheckRefused = s.reattestRecheckObstacles(target, rec)
		}
		if push {
			if err := s.repo.PushNotes(s.remote, target, rec.ReattestedFrom); err != nil {
				return had, fmt.Errorf("note not published: %w", err)
			}
			if had.Yielded, err = s.whatYielded(target); err != nil {
				return had, err
			}
			if had.Yielded != "" {
				// What was found out about the old note says nothing about this one.
				return ReattestResult{Target: target, AlreadyHad: true, Yielded: had.Yielded}, nil
			}
		}
		return had, nil
	}
	targetTree, err := s.repo.TreeSHA(target)
	if err != nil {
		return ReattestResult{}, fmt.Errorf("tree of %s: %w", target, err)
	}
	trust, err := s.reattestSourceSet()
	if err != nil {
		return ReattestResult{Target: target}, err
	}
	if !trust.Judges() {
		// No local key AND no roster: there is nothing this run could recognize as
		// a validated source, so it would search the whole history and report
		// "nothing to re-attest" — indistinguishable from a repo with no gaps.
		// A keyless runner is a supported case now (#212 §7), but only in a repo
		// that says whose attestations count.
		return ReattestResult{Target: target}, fmt.Errorf(
			"no signing key and no trusted_keys in .warden.yaml: nothing identifies a validated commit to carry provenance from")
	}
	source, srcRec, err := s.treeEqualSource(target, targetTree, trust)
	if err != nil {
		return ReattestResult{}, err
	}
	if source == "" {
		return ReattestResult{Target: target}, nil // fail safe: nothing content-identical is validated
	}
	if srcRec.Statement != nil {
		return refuseStatementSource(target, source), nil
	}

	// Only the tree-scoped verdicts travel (ADR 0011). The commit-scoped
	// ones were reached for the source commit, not this one: its message,
	// its diff against its base, its branch. They are named on the note, and
	// leave StepsRun, so the note says exactly which verdicts it carries and
	// no verifier, old or new, reads it as a proof of target.
	uncarried, why, signed := s.uncarriedSteps(target, source, srcRec)
	if !signed {
		return ReattestResult{Target: target, Source: source, NotRechecked: uncarried, RecheckWhy: why, Refused: true}, nil
	}
	if len(uncarried) > 0 {
		// The commit-scoped verdicts are re-reached for target, or nothing is
		// written (ADR 0013): the partial note of ADR 0011 is gone.
		return s.reattestByRerun(target, source, srcRec, uncarried, why, opts)
	}

	rec := *srcRec
	rec.CommitSHA = target
	rec.ReattestedFrom = source
	// The source run's push span is the SOURCE branch's history, not this
	// one's: on main (covers_from, target] would name every commit landed
	// since the PR branched, a --no-verify push among them (#439). A
	// relocation vouches for its target alone. The span stays, signed, in
	// the carried original.
	rec.CoversFrom = ""
	if len(uncarried) > 0 {
		rec.NotRechecked = uncarried
		rec.StepsRun = withoutSteps(srcRec.Root().StepsRun, uncarried)
	}
	// Carry the ORIGINAL record whole, signature and all. That record verifies
	// against the source commit and nothing else, which is what makes it worth
	// carrying: a verifier can check it under the roster and then check that the
	// two trees are identical, straight from git objects. Neither step trusts us
	// (#212 §7). Root() keeps this exactly one level deep however many times the
	// content has been relocated.
	rec.CarriedOriginal = srcRec.Root()
	// A re-attestation runs nothing, so it has no timings of its own. The
	// source run's timings are signed over the SOURCE commit and key; rebound
	// to this commit they would read as edited. They stay, signed and intact,
	// in the carried original (ADR 0009).
	rec.Timings = nil
	// Likewise the tree scope: its signature binds the source record's
	// digest, and a re-attestation is never a tree proof (ADR 0010 §7). The
	// source's scope stays, signed and intact, in the carried original.
	rec.TreeScope = nil

	// Sign as ourselves ON TOP when we can. This is not what makes the
	// re-attestation trustworthy any more — the carried original is — but it
	// keeps older verifiers, which know only "is this note trusted-signed",
	// working exactly as before on a developer machine.
	rec.Signature = ""
	if s.signer != nil {
		rec.PublicKey = s.signer.PublicKey()
		payload, err := rec.SigningPayload()
		if err != nil {
			return ReattestResult{}, err
		}
		if rec.Signature, err = s.signer.Sign(payload); err != nil {
			return ReattestResult{}, fmt.Errorf("sign re-attestation: %w", err)
		}
	} else {
		// A keyless runner is the case §7 is about: a merge-time repair job whose
		// key is ephemeral and therefore never on the roster. It still produces a
		// note a roster-enforcing verifier accepts, because what it publishes is
		// somebody else's signed statement plus a checkable fact about trees.
		rec.PublicKey = ""
	}

	if err := s.repo.WriteNote(target, rec); err != nil {
		return ReattestResult{}, fmt.Errorf("write re-attestation note: %w", err)
	}
	_ = s.repo.AnchorAttested(target) // keep the evidence reachable (#212 §3)
	wrote := ReattestResult{Target: target, Source: source, Wrote: true, NotRechecked: uncarried, RecheckWhy: why}
	if push {
		if err := s.repo.PushNotes(s.remote, target, source); err != nil {
			return wrote, fmt.Errorf("note written locally but not published: %w", err)
		}
		if wrote.Yielded, err = s.whatYielded(target); err != nil {
			return wrote, err
		}
	}
	return wrote, nil
}

// uncarriedSteps is the steps of source's run whose verdicts do not travel to
// target, and why. signed is false when there are some and this machine
// cannot sign the record of their re-run. Unsigned, the note would pass an
// older warden's unpinned verify on Attests alone, so nothing is written
// rather than something an older verifier would accept.
func (s *Service) uncarriedSteps(target, source string, src *domain.RunRecord) (steps []domain.StepName, why []string, signed bool) {
	steps, why = s.notRecheckedWhy(target, &domain.RunRecord{ReattestedFrom: source, CarriedOriginal: src.Root()}, nil)
	if len(steps) > 0 && s.signer == nil {
		return steps, append(why, "this machine has no signing key, and the record of a re-run must be signed"), false
	}
	return steps, why, true
}

// ReattestAll re-attests every commit on branch since the adoption point whose
// content a validated tree-identical commit already covers. It exists because
// the per-SHA form does not survive contact with reality: a repo can run the
// provenance gate on every PR and still show a majority-unverified base branch,
// because squash-merge mints a new commit id for each merge and nobody
// remembers to relocate the note by hand. One command over the whole gap is what
// makes the repair actually happen.
//
// It is exactly as conservative as Reattest — the same tree-equality and
// trusted-signer rules decide each commit, so this is a batch of the same safe
// operation, never a weaker one. Commits with no validated tree-identical source
// are skipped, not forced. Results come back oldest-first, one per commit
// written; a single push at the end publishes them together.
//
// push means "make the remote match", NOT "publish what this call happened to
// write". Sweeping without --push and then re-running with it is the obvious
// two-step workflow, and gating the push on this invocation having written
// something would silently leave those notes local forever — the run reports
// success while the remote never learns. So push is unconditional whenever it
// is asked for; PushNotes is idempotent and a no-op push costs one cheap
// round trip.
// onProgress, when non-nil, is called before each commit is attempted, with the
// commit and its 1-based position in the sweep. A sweep over a trunk's whole
// backlog is minutes of silence otherwise — the field report watched ~94
// commits produce no output for over ten minutes, which is indistinguishable
// from a hang and is the point most people reach for Ctrl-C.
func (s *Service) ReattestAll(branch string, push bool, onProgress func(sha string, n, total int)) ([]ReattestResult, error) {
	return s.ReattestAllWith(branch, ReattestOptions{Push: push}, onProgress)
}

// ReattestAllWith is ReattestAll with the caller's options: Runner lets the
// sweep re-run commit-scoped steps (ADR 0013); Push publishes once, after.
func (s *Service) ReattestAllWith(branch string, opts ReattestOptions, onProgress func(sha string, n, total int)) ([]ReattestResult, error) {
	push := opts.Push
	report, err := s.Doctor(branch)
	if err != nil {
		return nil, err
	}
	// Preserve before repairing. Anchoring arrived after most notes were written,
	// so an existing repository is full of attested commits that only a deleted
	// branch still holds; the next gc turns them into dangling notes and the
	// squash commits they could have covered become unrecoverable. Do it first,
	// so a sweep interrupted halfway has still saved what it found.
	s.anchorNotedCommits()

	var out []ReattestResult
	gaps := report.Reattestable()
	for i := range gaps {
		sha := gaps[i].SHA
		if onProgress != nil {
			onProgress(sha, i+1, len(gaps))
		}
		// Push per-commit is suppressed: one push after the batch beats N.
		res, err := s.ReattestWith(sha, ReattestOptions{Runner: opts.Runner})
		if err != nil {
			return out, fmt.Errorf("re-attest %s: %w", sha[:min(12, len(sha))], err)
		}
		if res.Wrote || res.Refused {
			out = append(out, res)
		}
	}
	if push {
		var commits []string
		for i := range out {
			commits = append(commits, out[i].Target, out[i].Source)
		}
		if err := s.repo.PushNotes(s.remote, commits...); err != nil {
			return out, fmt.Errorf("notes not published: %w", err)
		}
		for i := range out {
			if out[i].Yielded, err = s.whatYielded(out[i].Target); err != nil {
				return out, err
			}
		}
	}
	return out, nil
}

// ReattestPlan reports what a sweep WOULD do, writing nothing.
//
// Omitting --push was not a dry run and was widely read as one: it still wrote
// local notes, and the field report watched its note count climb from 222 to
// 301 during what it took to be a preview. A repair tool aimed at a trunk needs
// a way to be asked before it is trusted.
//
// It answers with the same rules the sweep uses — the target is judged by the
// roster, the source must be tree-identical and trusted — so the plan is not an
// approximation of the run, it is the run's own decision made twice.
func (s *Service) ReattestPlan(branch string) ([]ReattestResult, error) {
	report, err := s.Doctor(branch)
	if err != nil {
		return nil, err
	}
	_ = s.repo.FetchNotes(s.remote) // same best-effort fetch Reattest performs
	sources, err := s.reattestSourceSet()
	if err != nil {
		return nil, err
	}

	var out []ReattestResult
	gaps := report.Reattestable()
	for i := range gaps {
		target := gaps[i].SHA
		if rec, _ := s.repo.ReadNote(target); rec != nil && rec.Attests(target) &&
			s.noteHoldsUnderRoster(target, rec) {
			continue // already holds; the sweep would skip it too
		}
		tree, err := s.repo.TreeSHA(target)
		if err != nil {
			continue
		}
		source, srcRec, err := s.treeEqualSource(target, tree, sources)
		if err != nil || source == "" {
			continue // the sweep would write nothing here
		}
		if srcRec.Statement != nil {
			out = append(out, refuseStatementSource(target, source))
			continue
		}
		uncarried, why := s.notRecheckedWhy(target, &domain.RunRecord{ReattestedFrom: source, CarriedOriginal: srcRec.Root()}, nil)
		out = append(out, ReattestResult{Target: target, Source: source, NotRechecked: uncarried, RecheckWhy: why,
			Refused: len(uncarried) > 0 && s.signer == nil})
	}
	return out, nil
}

// noteHoldsUnderRoster reports whether an existing note is good enough to leave
// alone, given the roster the repository currently enforces.
//
// Re-attestation used to stop at Attests() — evidence, chain, and commit
// binding — which says nothing about WHO signed. That let an untrusted note
// squat: anything able to write a note to a commit could permanently block a
// trusted one, because reattest saw a "valid" note and declined to replace it.
// The only repair was removing the note and force-pushing the shared notes ref,
// which a protected repository may not allow at all.
//
// The asymmetry was the tell. treeEqualSource already refused to COPY FROM a
// note that was not trusted-signed, while this path refused to REPLACE one. So
// warden was stricter about what it carried over than about what it defended.
//
// Whether the repository enforces at all is decided by the CONFIGURED roster:
// a repository with neither trusted_keys nor retired_keys has not opted into
// judging signers, and any attesting note holds there exactly as before.
//
// A note signed by a retired key holds within that key's bound, judged as
// doctor judges it (ADR 0014 §3, #500): each signer at its own commit, the
// note at target and a carried original at the commit it attests. Without
// that, a sweep after a rotation, run from a machine without the old key,
// replaced good original notes, and a push tip's replacement lost the span
// that covered the commits below it.
//
// What counts as trusted, once it does enforce, is reattestTrustSet() — the
// roster PLUS this machine's key. That second term is not laxity, it is
// required for termination: Reattest re-signs with the local key, so in a
// repository whose roster lists some other signer, judging against the roster
// alone would find warden's own re-attestation untrusted and redo it on every
// run, forever.
func (s *Service) noteHoldsUnderRoster(target string, rec *domain.RunRecord) bool {
	judge, ok := s.reattestHoldJudge()
	if !ok {
		return true
	}
	if rec.VerifySignature() && judge(rec, target) {
		return true
	}
	// A re-attestation whose carried original holds under the roster is already
	// good, however it was signed — including not at all, which is what a keyless
	// merge-time runner produces (#212 §7). Without this, every sweep would find
	// those notes untrusted and rewrite them forever, and --dry-run would report
	// work that never finishes.
	return s.carriedOriginalHolds(target, rec, judge)
}

// reattestHoldJudge is how reattest judges a note it might replace, under a
// roster: the roster's trusted keys plus this machine's key (reattestTrustSet,
// for termination), and each retired key within its bound. ok is false when
// there is no roster, or no readable one, so nothing is judged and nothing
// replaced.
func (s *Service) reattestHoldJudge() (signerJudge, bool) {
	cfg, err := s.Config()
	if err != nil || (len(cfg.TrustedKeys) == 0 && len(cfg.RetiredKeys) == 0) {
		return nil, false
	}
	return s.anchorJudge(domain.TrustAnchor{Keys: s.reattestTrustSet(), Retired: cfg.RetiredKeys}), true
}

// reattestRecheckObstacles judges a rechecked note as reattest judges any
// note it keeps: under the roster with retired keys in their bound when
// there is one, otherwise against this machine's key as before.
func (s *Service) reattestRecheckObstacles(target string, rec *domain.RunRecord) []string {
	if judge, ok := s.reattestHoldJudge(); ok {
		return s.recheckObstaclesBy(target, rec, nil, func(declAnchor) (signerJudge, error) { return judge, nil })
	}
	return s.recheckObstacles(target, rec, s.reattestTrustSet(), nil)
}

// reattestTrustSet is the set of signers a re-attestation may carry provenance
// from: the committed roster plus this machine's own key. Carrying over only
// from a trusted (or our own) source stops an untrusted self-signed note — one
// an attacker could push to refs/notes/warden for a tree-identical commit — from
// being laundered into a locally-trusted re-attestation. Our own key is always
// included so the canonical case (re-attesting a squash-merge of a PR head we
// ourselves validated) works even in a repo that pins no roster.
func (s *Service) reattestTrustSet() []string {
	var set []string
	if cfg, err := s.Config(); err == nil {
		set = append(set, cfg.TrustedKeys...)
	}
	if s.signer != nil {
		set = append(set, s.signer.Fingerprint())
	}
	return set
}

// reattestSourceSet is whose notes a re-attestation may carry (ADR 0014 §6).
// Under a roster it is the roster alone: doctor judges against the roster,
// so a source signed only by this machine's key would yield a note doctor
// refuses. Without a roster it is this machine's key, as before. The machine
// key stays in exactly one place, reattestTrustSet, which decides whether a
// re-attestation already written still holds, so a sweep terminates.
//
// A configuration warden cannot read is not one without a roster (ADR 0014
// §5): falling back to the machine key there would carry a source the
// roster may not name. It is an error, and nothing is written.
//
// It is returned as an anchor so a retired key (ADR 0014 §3) vouches as a
// source exactly as far as doctor lets it vouch for a note: up to its
// last_signed, by ancestry.
func (s *Service) reattestSourceSet() (domain.TrustAnchor, error) {
	cfg, err := s.Config()
	if err != nil {
		return domain.TrustAnchor{}, fmt.Errorf("cannot read .warden.yaml to find whose notes a re-attestation may carry: %w", err)
	}
	if len(cfg.TrustedKeys) > 0 || len(cfg.RetiredKeys) > 0 {
		return domain.TrustAnchor{Source: domain.AnchorRoster, Keys: cfg.TrustedKeys, Retired: cfg.RetiredKeys}, nil
	}
	if s.signer != nil {
		return domain.TrustAnchor{Source: domain.AnchorPins, Keys: []string{s.signer.Fingerprint()}}, nil
	}
	return domain.TrustAnchor{Source: domain.AnchorNone}, nil
}

// refuseStatementSource is the result for a source whose note is in format 2.
// Its verdicts cannot be carried in a format 1 note: that would drop the
// signature they rest on.
func refuseStatementSource(target, source string) ReattestResult {
	return ReattestResult{Target: target, Source: source, Refused: true, RecheckWhy: []string{
		"the note of " + shortSHA(source) + " is in format 2, which this warden reads but does not carry to another commit; run the gate on " + shortSHA(target)}}
}

// treeEqualSource finds a commit (other than target) whose tree SHA equals
// targetTree and whose warden note is intact, commit-bound, validly signed, AND
// signed by a trusted key — i.e. a genuinely-validated commit with
// byte-identical content whose signer we already trust. It returns the first
// such match, or ("", nil, nil) when none exists.
func (s *Service) treeEqualSource(target, targetTree string, trusted domain.TrustAnchor) (string, *domain.RunRecord, error) {
	noted, err := s.repo.NotedCommits()
	if err != nil {
		return "", nil, fmt.Errorf("list noted commits: %w", err)
	}
	for _, c := range noted {
		if c == target {
			continue
		}
		tree, err := s.repo.TreeSHA(c)
		if err != nil || tree != targetTree {
			continue
		}
		if rec, why := s.sourceNote(c, trusted); why == "" {
			return c, rec, nil
		}
	}
	return "", nil, nil
}

// sourceNote is c's note if a re-attestation may carry it, and otherwise why
// not. The source must genuinely attest itself, carry a signature that
// verifies, AND be signed by a trusted key — otherwise a forged, unsigned, or
// merely self-signed-but-untrusted note could be laundered into a
// locally-trusted re-attestation.
func (s *Service) sourceNote(c string, trusted domain.TrustAnchor) (rec *domain.RunRecord, why string) {
	rec, err := s.repo.ReadNote(c)
	switch {
	case err != nil:
		return nil, "the note of " + shortSHA(c) + " cannot be read: " + err.Error()
	case rec == nil:
		return nil, shortSHA(c) + " has no note in this clone"
	case rec.IsExternal():
		return nil, "the note of " + shortSHA(c) + " records a run warden did not make"
	case !rec.Attests(c):
		return nil, "the note of " + shortSHA(c) + " does not attest it"
	case !rec.SignedValidlyByAny(s.keysFor(c, rec, trusted)):
		return nil, "the note of " + shortSHA(c) + " is validly signed by no trusted key"
	}
	return rec, ""
}

// anchorNotedCommits points an anchor ref at every commit that carries a note
// and still exists, so gc cannot collect the evidence a future re-attestation
// would be carried from (#212 §3).
//
// It is a backfill: the gate anchors as it attests, but anchoring arrived long
// after most notes were written, so an existing repository holds attested
// commits kept alive only by branches that are already scheduled for deletion.
// Commits that are ALREADY gone are skipped rather than reported — their notes
// dangle over nothing and there is no longer anything to preserve.
//
// Wholly best-effort: this runs inside a repair sweep, and failing that sweep
// because a ref could not be written would be a worse outcome than the gap.
func (s *Service) anchorNotedCommits() {
	noted, err := s.repo.NotedCommits()
	if err != nil {
		return
	}
	for _, c := range noted {
		if _, err := s.repo.TreeSHA(c); err != nil {
			continue // object already collected; the note dangles over nothing
		}
		_ = s.repo.AnchorAttested(c)
	}
}
