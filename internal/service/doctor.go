package service

import (
	"fmt"
	"slices"

	"go.klarlabs.de/warden/internal/domain"
)

// Doctor fetches the target branch and warden notes from origin, then walks
// commits since the adoption point, classifying each into the domain audit
// model: verified (note present, chain checked) or unverified (no note — a
// --no-verify push or an external one). This service only orchestrates I/O; the
// classification and chain verification are domain logic (§9). Note-fetch
// failures are non-fatal: doctor still reports on local state.
func (s *Service) Doctor(branch string) (domain.AuditReport, error) {
	adoption, err := s.repo.ReadAdoption()
	if err != nil {
		return domain.AuditReport{}, err
	}
	if branch == "" {
		if branch, err = s.repo.CurrentBranch(); err != nil {
			return domain.AuditReport{}, err
		}
		// The checked-out branch can exist by name before it has a commit.
		// That is an answer, not a failure to walk history: say it instead
		// of handing back git's complaint about an unknown revision.
		if unborn, uerr := s.repo.Unborn(); uerr == nil && unborn {
			return domain.AuditReport{}, fmt.Errorf("branch %s has no commits yet — there is nothing to audit", branch)
		}
	}

	// Best-effort sync; provenance is a side-channel that must not hard-fail.
	// It happens before the adoption fallback below, which reads those notes.
	_ = s.repo.FetchNotes(s.remote)

	// The recorded adoption point is local, untracked, per-clone state written
	// by `warden init`. A fresh clone therefore has none — and refusing there
	// makes an audit something only one machine can produce, which is exactly
	// what evidence cannot be. The notes ref is shared, so fall back to the
	// point where the gate demonstrably began operating on this branch.
	if adoption == "" {
		ref := s.remote + "/" + branch
		derived, derr := s.repo.EarliestNotedAncestor(ref)
		if derr != nil || derived == "" {
			derived, derr = s.repo.EarliestNotedAncestor(branch)
		}
		if derr == nil && derived != "" {
			adoption = derived
		}
	}
	if adoption == "" {
		return domain.AuditReport{}, fmt.Errorf(
			"no adoption point and no warden notes on %s — nothing here has been gated, so there is nothing to report; run `warden init` to start", branch)
	}

	ref := s.remote + "/" + branch
	shas, err := s.repo.CommitsSince(ref, adoption)
	// neverPushed: no remote-tracking ref exists, so nothing on this branch has
	// ever reached the pre-push gate that writes the note. Its gaps are not
	// bypasses — see domain.CommitStatus.NoRemoteRef.
	neverPushed := false
	if err != nil {
		// Fall back to the local branch when there is no remote tracking ref.
		if shas, err = s.repo.CommitsSince(branch, adoption); err != nil {
			return domain.AuditReport{}, fmt.Errorf("walk commits since adoption: %w", err)
		}
		neverPushed = true
	}

	report := domain.AuditReport{Adoption: adoption, Branch: branch, NeverPushed: neverPushed}
	for _, sha := range shas {
		report.Commits = append(report.Commits, s.classify(sha))
	}
	// Span coverage BEFORE reattestation: a commit published by a gated push is
	// not a gap at all, so it should never be offered as something to reattest.
	s.markCovered(&report)
	s.markUnpushed(&report)
	s.markPreSpanProvenance(&report)
	s.markReattestable(&report)
	return report, nil
}

// markUnpushed annotates every un-noted commit when the branch has no
// remote-tracking ref.
//
// warden's note is written by the PRE-PUSH gate, so a branch that was never
// pushed never reached it. Reporting those commits as bypasses says someone
// routed around a gate that was never reachable — the same unevidenced
// accusation that pre-span gaps drew before they were separated out.
//
// Measured on a real fleet, this was 61 of 74 reported bypasses: one local-only
// repo, renamed away weeks earlier, with no remote at all.
func (s *Service) markUnpushed(r *domain.AuditReport) {
	if !r.NeverPushed {
		return
	}
	for i := range r.Commits {
		if !r.Commits[i].HasNote {
			r.Commits[i].NoRemoteRef = true
		}
	}
}

// markCovered annotates each un-noted commit that a gated push span published.
//
// warden validates ONE tree per run — the tip's — so it deliberately writes no
// note for the intermediate commits of a multi-commit push. It records the span
// instead. `verify --range` has read that back since #86; `doctor` did not, so a
// perfectly ordinary commit-commit-commit-push reported two UNVERIFIED commits
// forever, and anything counting from doctor (notably `fleet status`) reported
// them as BYPASSED — inflating the one number meant to trigger an intervention.
//
// The covering note must itself hold for its own commit, exactly as in the range
// gate: a span must not be a cheaper path to "verified" than a note is. A note
// that attests its commit but whose signature does not verify (ADR 0014 row 9)
// covers nothing; its span commits are marked CoverRefusedBy instead, so they
// read as what they are rather than falling through to "bypassed". They stay
// gaps, so a span that does hold can still cover them.
func (s *Service) markCovered(report *domain.AuditReport) {
	gaps := map[string]int{}
	for i := range report.Commits {
		if !report.Commits[i].HasNote {
			gaps[report.Commits[i].SHA] = i
		}
	}
	if len(gaps) == 0 {
		return
	}
	for i := range report.Commits {
		c := &report.Commits[i]
		if !c.HasNote {
			continue // a commit with no note cannot vouch for anything
		}
		rec, err := s.repo.ReadNote(c.SHA)
		if err != nil || rec == nil || rec.SpanBase() == "" || !rec.Attests(c.SHA) {
			continue
		}
		covered, err := s.repo.CommitsInSpan(rec.SpanBase(), c.SHA)
		if err != nil {
			continue
		}
		defect := rec.NoteDefect(c.SHA)
		for _, sha := range covered {
			j, isGap := gaps[sha]
			if !isGap {
				continue
			}
			if defect != "" {
				if report.Commits[j].CoverRefusedBy == "" {
					report.Commits[j].CoverRefusedBy, report.Commits[j].CoverRefusedWhy = c.SHA, defect
				}
				continue
			}
			report.Commits[j].CoveredBy = c.SHA
			// A span that holds wins over one that does not, in whichever
			// order the tips are reached: a covered commit carries no refusal.
			report.Commits[j].CoverRefusedBy, report.Commits[j].CoverRefusedWhy = "", ""
			// A span inherits its tip's scope: the commits an affected
			// run published were checked no more fully than its tip.
			report.Commits[j].MarkAffected(rec)
			// And its standing: a tip whose commit-scoped steps never
			// ran on it proves its span no better than itself, so the
			// span reads not-rechecked, as verify --range reads it.
			report.Commits[j].NotRechecked = slices.Clone(c.NotRechecked)
			report.Commits[j].NotRecheckedWhy = slices.Clone(c.NotRecheckedWhy)
			delete(gaps, sha)
		}
	}
}

// markPreSpanProvenance flags gaps whose surrounding provenance predates push
// spans, so they are reported as unattributable rather than as bypasses.
//
// The signal is the nearest DESCENDANT with a note — the commit that would have
// been the push tip, and therefore the note that would have carried the span had
// warden been able to write one. Walking newest-first, that is simply the last
// note seen before reaching the gap.
//
// A gap with no noted descendant at all is left alone: nothing vouches for it
// and nothing suggests anything ever would have, so the ordinary bypass reading
// stands.
func (s *Service) markPreSpanProvenance(report *domain.AuditReport) {
	// CommitsSince returns newest-first, so iterate in that order and carry the
	// most recent noted commit's warden version down onto the gaps beneath it.
	preSpan := false
	seenNote := false
	for i := range report.Commits {
		c := &report.Commits[i]
		if c.HasNote {
			note, err := s.repo.ReadNote(c.SHA)
			if err != nil || note == nil {
				continue
			}
			preSpan = domain.PredatesSpanRecording(note.WardenVersion)
			seenNote = true
			continue
		}
		if seenNote && preSpan && !c.Covered() && !c.CoverRefused() {
			c.PreSpanProvenance = true
		}
	}
}

// classify gathers a commit's metadata and note, delegating the verified/intact
// decision to the domain constructor.
func (s *Service) classify(sha string) domain.CommitStatus {
	author, date, subject, _ := s.repo.CommitMeta(sha)
	note, err := s.repo.ReadNote(sha)
	if err != nil {
		note = nil
	}
	st := domain.NewCommitStatus(sha, author, date, subject, note)
	if st.ChainIntact {
		// Same rule verify applies (ADR 0011), so doctor and verify cannot
		// tell two stories about one note.
		if note.IsPlainReattest() {
			st.NotRechecked, st.NotRecheckedWhy = s.notRecheckedWhy(sha, note, nil)
		} else {
			st.RecheckRefused = s.recheckObstacles(sha, note, nil, nil)
		}
	}
	return st
}

// markReattestable annotates each unverified commit with a validated,
// tree-identical commit that could vouch for it. The overwhelmingly common
// cause of an unverified commit on a base branch is squash-merge: the gated PR
// head and the commit that landed carry the same tree under different ids, so
// the proof exists and is merely unbound. Reporting a bare UNVERIFIED for that
// case reads as "never checked" and is why the gap goes unfixed — naming the
// source turns it into a one-command repair.
//
// It builds the tree index ONCE per audit rather than per commit: the naive
// per-commit search is O(unverified × noted) git invocations, which on a long
// branch is the difference between a snappy doctor and one nobody runs.
// It stays silent (no index, no annotation) when nothing is unverified.
func (s *Service) markReattestable(report *domain.AuditReport) {
	var gaps []int
	for i := range report.Commits {
		// A commit a gated push already covers is not a gap: it needs no repair,
		// and marking it reattestable would put it in two states at once, which
		// double-counts it in any tally that sums the buckets.
		if !report.Commits[i].HasNote && !report.Commits[i].Covered() && !report.Commits[i].CoverRefused() {
			gaps = append(gaps, i)
		}
	}
	if len(gaps) == 0 {
		return
	}
	index, untrusted := s.validatedTrees()
	if len(index) == 0 && len(untrusted) == 0 {
		return
	}
	for _, i := range gaps {
		c := &report.Commits[i]
		tree, err := s.repo.TreeSHA(c.SHA)
		if err != nil {
			continue
		}
		if src, ok := index[tree]; ok && src != c.SHA {
			c.ReattestableFrom = src
			continue
		}
		// No source this machine trusts. A validly signed run of the same tree
		// under a key it does not trust still shows the content was gated: not
		// a bypass, but not a repair to advertise either (#485).
		if src, ok := untrusted[tree]; ok && src.commit != c.SHA {
			c.UntrustedSourceFrom, c.UntrustedSigner = src.commit, src.signer
		}
	}
}

// untrustedSource is a tree-identical commit whose note attests it with a
// valid signature by a key this machine does not trust.
type untrustedSource struct{ commit, signer string }

// validatedTrees maps tree SHA → a commit whose note genuinely attests it, is
// validly signed, and is signed by a TRUSTED key. The second map holds the
// same for signed notes whose key is NOT trusted (#485), excluding external
// runs (ADR 0003), which are a weaker claim than a gate run. It applies exactly the trust
// rule Reattest itself enforces (see treeEqualSource): doctor must not advertise
// a repair that reattest would then refuse, and must never point at an
// untrusted note as if it were provenance. Ties keep the first match; any
// tree-identical validated commit is an equally good source.
func (s *Service) validatedTrees() (index map[string]string, untrusted map[string]untrustedSource) {
	noted, err := s.repo.NotedCommits()
	if err != nil {
		return nil, nil
	}
	trusted := s.reattestTrustSet()
	index = make(map[string]string, len(noted))
	untrusted = map[string]untrustedSource{}
	for _, c := range noted {
		rec, err := s.repo.ReadNote(c)
		if err != nil || rec == nil {
			continue
		}
		if !rec.Attests(c) || !rec.VerifySignature() {
			continue
		}
		tree, err := s.repo.TreeSHA(c)
		if err != nil {
			continue
		}
		if !keyTrusted(rec, trusted) {
			if _, dup := untrusted[tree]; !dup && rec.ExternalRun == nil {
				untrusted[tree] = untrustedSource{commit: c, signer: rec.SignerFingerprint()}
			}
			continue
		}
		if _, dup := index[tree]; !dup {
			index[tree] = c
		}
	}
	return index, untrusted
}
