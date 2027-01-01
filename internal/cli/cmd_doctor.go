package cli

import (
	"cmp"
	"flag"
	"fmt"
	"io"
	"strings"
	"time"

	"go.klarlabs.de/warden/internal/domain"
	"go.klarlabs.de/warden/internal/service"
)

// cmdDoctor handles `warden doctor`, auditing which commits since adoption carry
// a validation note and whether each note's evidence chain is intact (§9).
func cmdDoctor(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("doctor", flag.ContinueOnError)
	fs.SetOutput(stderr)
	branchFlag := fs.String("branch", "", "branch to audit (default: current)")
	ci := fs.Bool("ci", false, "exit "+fmt.Sprint(exitDoctorDrift)+" on drift, so CI can tell drift from a doctor that could not run")
	var keys doctorKeys
	fs.Var(&keys, "key", "signer key or fingerprint to judge signers against, replacing the trusted_keys roster at the tip; repeat it or give a comma-separated list")
	requireAnchor := fs.Bool("require-anchor", false, "refuse to run (exit 1) when there is no trusted_keys roster at the tip and no --key, instead of reporting with signers unjudged")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if rejectExtraArgs(fs, stderr, "doctor", "branch") {
		return 2
	}

	if !*ci {
		defer printReleaseNotice(stderr) // also where doctor has nothing to report
	}

	svc, err := newService(autoApprover{})
	if err != nil {
		return fail(stderr, err)
	}
	report, err := svc.DoctorWith(*branchFlag, service.DoctorOptions{Keys: keys, RequireAnchor: *requireAnchor})
	if err != nil {
		return fail(stderr, err)
	}
	printDoctor(stdout, report)
	printRunnerSetting(stdout, svc)

	// Gate on Unverified alone. It excludes commits a gated push span published,
	// and commits on a branch the pre-push gate never had a chance to run on —
	// both of which printDoctor already reports as fine, one of them with "These
	// are not bypasses" written directly above this exit code.
	if report.Counts().Unverified > 0 {
		// Signal drift so CI can gate on it, without treating it as a crash.
		if *ci {
			return exitDoctorDrift
		}
		return 1
	}
	return 0
}

// exitDoctorDrift is `warden doctor --ci`'s exit code for "the branch has
// unverified commits".
//
// Without it, drift and a doctor that could not run at all are both 1 — an
// unadopted repo, a shallow clone with no history to walk, a broken notes fetch.
// A CI job cannot tell them apart, so the failure mode is a check that reports
// tidy, actionable drift when warden in fact never audited anything. That is the
// same shape as #212 §2's original complaint (a check that looks like coverage),
// which is not a bug worth reintroducing while fixing it.
//
// It lives behind --ci rather than replacing the default, because gating on
// `warden doctor` exiting 1 is an existing contract.
const exitDoctorDrift = 3

// printRunnerSetting shows the clone's runner setting, when it has one, and
// what came of it last. The program's own words are not kept: they can hold a
// secret, and this output lands in CI logs.
func printRunnerSetting(w io.Writer, svc *service.Service) {
	program, last, on, asked := svc.RunnerSetting()
	if !on {
		return
	}
	_, _ = fmt.Fprintf(w, "runner setting: %q (warden.runnerCommand in this clone's git config)\n", program)
	switch {
	case !asked:
		_, _ = fmt.Fprintln(w, "  no gate has asked it yet")
	case last.Error != "":
		_, _ = fmt.Fprintf(w, "  %s: that run recorded no tree scope: %s\n", last.At.Format(time.RFC3339), last.Error)
	default:
		_, _ = fmt.Fprintf(w, "  %s: %s, a digest of what the program printed; run it yourself to see that\n", last.At.Format(time.RFC3339), last.Identity)
	}
}

func printDoctor(w io.Writer, r domain.AuditReport) {
	_, _ = fmt.Fprintf(w, "branch %s since adoption %s:\n", r.Branch, adoptionLabel(r.Adoption))
	for i := range r.Commits {
		c := &r.Commits[i]
		switch {
		case c.HasNote:
			// Not a blanket "TAMPERED": that word was printed for three different
			// failures, and the commonest — a note left behind by a rebase — is not
			// tampering at all. Only a broken chain earns it.
			//
			// The glyph must not contradict the label either: "✓ … TAMPERED" reads
			// as a pass at a glance, and a glance is all most of these lines get.
			glyph, state := noteState(c)
			_, _ = fmt.Fprintf(w, "  %s %s  %s  %s  (%s, %d steps, %s)\n",
				glyph, short(c.SHA), c.Date, truncate(c.Subject, 40), c.RunID, len(c.Steps), state)
		default:
			l := gapLabel(c)
			_, _ = fmt.Fprintf(w, "  %s %s  %s  %s  %s\n",
				l.glyph, short(c.SHA), c.Date, truncate(c.Subject, 40), l.text())
		}
	}
	t := r.Counts()
	_, _ = fmt.Fprint(w, summaryLine("", t))
	_, _ = fmt.Fprintln(w, anchorLine(r.Anchor))
	if r.NeverPushed {
		_, _ = fmt.Fprintf(w, "branch %s has no remote-tracking ref: nothing here has been pushed, so the\n"+
			"pre-push gate that writes the note has never run. These are not bypasses.\n", r.Branch)
	}
	if n := len(r.Reattestable()); n > 0 {
		_, _ = fmt.Fprintf(w, "%d of the %d were gated under a different commit id (squash-merge); recover them with:\n"+
			"  warden reattest --all --branch %s --push\n", n, t.Unverified, r.Branch)
	}
}

// summaryLine renders the counts line shared by doctor and audit.
//
// "verified" now means the note ATTESTS the commit, not merely that one exists.
// A defective note is called out separately rather than folded into verified
// with a parenthetical: `warden verify` refuses those commits outright, and a
// summary that calls them verified is the tool contradicting itself on the one
// line most readers stop at.
// Covered and unknown commits are named rather than folded into either side:
// summing them into unverified made a fully-gated multi-commit push read as a
// pile of unchecked commits, and dropping them silently would leave a summary
// whose numbers no longer add up to the history it just listed.
func summaryLine(prefix string, t domain.Tally) string {
	s := fmt.Sprintf("%s%d verified, %d unverified since adoption", prefix, t.Verified, t.Unverified)
	if t.Defective > 0 {
		s += fmt.Sprintf(" (%d of them carry a note that does not hold: unbound, broken, empty or with a signature that does not verify)", t.Defective)
	}
	if t.Covered > 0 {
		s += fmt.Sprintf("; %d covered by a gated push span", t.Covered)
	}
	if t.NotRechecked > 0 {
		s += fmt.Sprintf("; %d re-attested with commit-scoped steps never run on them (not verified, not a bypass: run the gate on each)", t.NotRechecked)
	}
	if t.Affected > 0 {
		s += fmt.Sprintf("; %d gated by an affected-scope run (a partial check: not verified, not a bypass)", t.Affected)
	}
	if t.Unknown > 0 {
		s += fmt.Sprintf("; %d unattributable (never pushed, provenance predating push spans, or gated only under a key this machine does not trust)", t.Unknown)
	}
	return s + "\n"
}

// doctorKeys is doctor's --key: repeatable, each value a key or a comma-separated
// list. A value that names no key is a usage error rather than nothing: an
// unset variable in `--key "$KEYS"` would otherwise quietly fall back to the
// roster, or to judging nobody.
type doctorKeys []string

func (k *doctorKeys) String() string { return strings.Join(*k, ",") }

func (k *doctorKeys) Set(v string) error {
	parts := splitList(v)
	if len(parts) == 0 {
		return fmt.Errorf("--key %q names no key", v)
	}
	*k = append(*k, parts...)
	return nil
}

// anchorLine names what signers were judged against (ADR 0014 §5), so a
// green run cannot be read as a trust check it never made.
func anchorLine(a domain.TrustAnchor) string {
	switch {
	case a.Source == domain.AnchorPins:
		return fmt.Sprintf("signers judged against %d pinned key(s)", len(a.Keys))
	case a.Judges() && len(a.Retired) > 0:
		return fmt.Sprintf("signers judged against the roster at %s (%d trusted, %d retired)", short(a.At), len(a.Keys), len(a.Retired))
	case a.Judges():
		return fmt.Sprintf("signers judged against the roster at %s (%d trusted)", short(a.At), len(a.Keys))
	default:
		return "signers not judged: no trusted_keys roster and no --key"
	}
}

// stateLabel is how a commit without a note of its own is named. doctor,
// audit text and audit markdown all render it from gapLabel, so the three
// cannot name one commit differently (#493): audit used to call a covered
// commit "unverified" and an unpushed one "no warden note".
type stateLabel struct{ glyph, word, detail string }

// text is the label as doctor and audit text print it.
func (l stateLabel) text() string {
	if l.word == "" {
		return "(" + l.detail + ")"
	}
	return l.word + " (" + l.detail + ")"
}

// markdown is the label as an audit markdown status cell.
func (l stateLabel) markdown() string {
	if l.word == "" {
		return l.detail
	}
	return strings.ToLower(l.word) + " (" + l.detail + ")"
}

// gapLabel names a commit that carries no note of its own, in the order of
// the commit-state partition.
func gapLabel(c *domain.CommitStatus) stateLabel {
	switch {
	case c.Covered() && len(c.NotRechecked) > 0:
		// Its span tip is a re-attestation whose commit-scoped steps never
		// ran on it; the span proves no more than its tip (ADR 0011).
		return stateLabel{"~", "", "covered by " + short(c.CoveredBy) + ", NOT RE-CHECKED: " + stepList(c.NotRechecked) +
			whyList(c.NotRecheckedWhy) + " never ran on it; run the gate on " + short(c.CoveredBy)}
	case c.Covered() && c.Affected:
		return stateLabel{"~", "", "covered by the gated push " + short(c.CoveredBy) + ", " + c.Scope + ": partial check"}
	case c.Covered():
		// Published by a gated push, just not individually attested — warden
		// validates one tree per run and vouches for the span. Reporting this
		// as UNVERIFIED read as "never checked" and was simply wrong.
		return stateLabel{"✓", "", "covered by the gated push " + short(c.CoveredBy)}
	case c.CoverRefused():
		// A push record claims it was gated, but the record's proof fails
		// (ADR 0014 row 9). Not covered, and not called a bypass.
		return stateLabel{"✗", "UNVERIFIED", coverRefusedLabel(c)}
	case c.Unpushed():
		// The pre-push gate is what writes the note, and this branch never
		// reached it. Reporting these as bypasses accused someone of evading
		// a gate that was never reachable.
		return stateLabel{"?", "UNPUSHED", "never pushed; the pre-push gate has not run"}
	case c.GatedUntrusted():
		// Row 12 (ADR 0014): under an anchor, gated only outside it.
		return stateLabel{"✗", "UNVERIFIED", untrustedSourceLabel(c) + ", outside the trust anchor"}
	case c.Unattributable() && c.UntrustedSourceFrom != "":
		return stateLabel{"?", "UNATTRIBUTABLE", untrustedSourceLabel(c)}
	case c.Unattributable():
		return stateLabel{"?", "UNATTRIBUTABLE", "no push span this warden can read"}
	case c.Reattestable():
		// The content WAS gated — under the pre-squash commit id. Say which
		// one, so the reader sees a recoverable binding gap rather than an
		// unchecked commit.
		return stateLabel{"✗", "UNVERIFIED", "reattestable from " + short(c.ReattestableFrom)}
	default:
		return stateLabel{"✗", "UNVERIFIED", "no warden note"}
	}
}

// noteState renders the glyph and state of a commit that carries a note. An
// intact note of an affected-scope run gets its own glyph: "✓" would read as
// verified, and `warden verify` refuses that note by default.
func noteState(c *domain.CommitStatus) (glyph, state string) {
	l := noteLabel(c)
	return l.glyph, l.text
}

// commitNoteLabel is how a commit that carries a note is named: its glyph,
// its state as doctor and audit text print it, and its audit markdown
// status. All three come from noteLabel, as gapLabel does for gaps, so a
// note state cannot be named in one output and missed in another: audit
// markdown once had its own switch, and called a row-3 note "verified".
type commitNoteLabel struct{ glyph, text, markdown string }

// noteLabel names a commit that carries a note, in the order of the
// partition (ADR 0014 §4): a defect, then the signer, then the note's own
// states. Only a Verified() commit reaches the last case.
func noteLabel(c *domain.CommitStatus) commitNoteLabel {
	held := cmp.Or(c.Integrity, "chain-intact")
	switch {
	case !c.ChainIntact:
		// "verified (TAMPERED)" was doubly wrong: it called an unattested
		// commit verified, and named the innocent cases tampering.
		return commitNoteLabel{"⚠", noteDefectLabel(c.NoteDefect), "unverified (" + c.NoteDefect + ")"}
	case c.SignerRefused != "":
		// Row 3 (ADR 0014): intact, but not evidence under the anchor.
		return commitNoteLabel{"✗", held + ", NOT ANCHORED: " + c.SignerRefused + " (not verified)",
			"unverified (not anchored: " + c.SignerRefused + ")"}
	case len(c.RecheckRefused) > 0:
		why := string(domain.ReasonRecheckRefused) + ": " + strings.Join(c.RecheckRefused, "; ") + " (not verified)"
		return commitNoteLabel{"✗", held + ", " + why, why}
	case len(c.NotRechecked) > 0:
		return commitNoteLabel{"~", held + ", NOT RE-CHECKED: " + stepList(c.NotRechecked) + whyList(c.NotRecheckedWhy) + " never ran on this commit; run the gate on it",
			"re-attested, not re-checked: " + stepList(c.NotRechecked) + " (not verified; run the gate)"}
	case c.Affected:
		return commitNoteLabel{"~", held + ", " + c.Scope + ": partial check, not verified",
			"gated, " + c.Scope + " (partial check, not verified)"}
	default:
		return commitNoteLabel{"✓", held, "verified (" + held + ")"}
	}
}

// noteDefectLabel renders why a note failed to attest its commit.
//
// "TAMPERED" is reserved for the one defect that actually suggests it. A note
// that is internally sound but describes a different commit is what a rebase or
// squash leaves behind, and accusing someone of tampering because they rewrote
// their own history is the same unevidenced claim as calling an unpushed commit
// a bypass. The verdict is unchanged — none of these count as verified.
func noteDefectLabel(defect string) string {
	switch defect {
	case domain.DefectChainBroken:
		return "TAMPERED (evidence chain broken)"
	case domain.DefectUnbound:
		return "UNBOUND (note describes another commit — history was rewritten)"
	case domain.DefectUnbindable:
		return "PRE-BINDING (note names no commit; written before warden 0.10 bound records to commits — not recoverable)"
	case domain.DefectNewerFormat:
		return "NOT READ (" + defect + ")"
	case domain.DefectNoEvidence:
		return "NO EVIDENCE (note records no steps)"
	case domain.DefectSignatureInvalid:
		return "SIGNATURE INVALID (note changed after it was signed, or forged)"
	default:
		if strings.HasPrefix(defect, domain.DefectStatement) {
			return "REFUSED (" + defect + ")"
		}
		// An unrecognized defect must still read as "do not trust this", never as
		// a blank that looks like a pass.
		return "UNVERIFIED"
	}
}

// coverRefusedLabel says why a commit in a push span is not covered by it: the
// span's tip note does not hold (ADR 0014 row 9).
func coverRefusedLabel(c *domain.CommitStatus) string {
	return "in the push span of " + short(c.CoverRefusedBy) + ", whose note fails: " + c.CoverRefusedWhy
}

// adoptionLabel renders an adoption point for people. An audit that starts at
// the first commit has no earlier commit to show, and printing the marker bare
// reads as a ref called "root"; saying what it covers does not.
//
// It says only what the range is. The marker is also what a fresh clone
// derives from a noted root commit, where "adopted while empty" would be a
// guess about another machine's history.
func adoptionLabel(adoption string) string {
	switch adoption {
	case "":
		return "(none)"
	case domain.AdoptionRoot:
		return "the first commit (inclusive)"
	default:
		return short(adoption)
	}
}

func short(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}

func truncate(s string, n int) string {
	if len(s) > n {
		return s[:n-1] + "…"
	}
	return s
}

// stepList renders step names comma-separated.
func stepList(steps []domain.StepName) string {
	names := make([]string, len(steps))
	for i, s := range steps {
		names[i] = string(s)
	}
	return strings.Join(names, ", ")
}

// whyList is " [why; …]" for reasons a step declared tree_safe was not
// honored, or "" when there are none.
func whyList(why []string) string {
	if len(why) == 0 {
		return ""
	}
	return " [" + strings.Join(why, "; ") + "]"
}
