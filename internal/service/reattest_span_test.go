package service

import (
	"slices"
	"testing"

	"go.klarlabs.de/warden/internal/domain"
)

// doctorReport classifies shas exactly as Audit does, span coverage included,
// so a test can compare doctor's reading with verify --range's.
func doctorReport(s *Service, shas ...string) domain.AuditReport {
	rep := domain.AuditReport{}
	for _, sha := range shas {
		rep.Commits = append(rep.Commits, s.classify(sha, domain.TrustAnchor{}))
	}
	s.markCovered(&rep)
	return rep
}

func statusOf(t *testing.T, rep domain.AuditReport, sha string) domain.CommitStatus {
	t.Helper()
	for _, c := range rep.Commits {
		if c.SHA == sha {
			return c
		}
	}
	t.Fatalf("%s not in the report", sha)
	return domain.CommitStatus{}
}

// A push span inherits its tip's standing. When the tip's note does not
// prove it for want of commit-scoped steps, the commits its span published
// were proven no better: doctor (and so audit, evidence and fleet) must not
// count them as covered while verify --range calls them not-rechecked.
func TestDoctor_SpanOfANotRecheckedNoteAgreesWithVerifyRange(t *testing.T) {
	dir, svc := newRepoSvc(t)
	base := commitConfig(t, dir, msgLintConfig, "chore: adopt warden")
	a := commit(t, dir, svc, "feat: a")
	tip := commit(t, dir, svc, "feat: tip")
	rec := spanRecord(base, tip)
	rec.StepsRun = []domain.StepName{"test"}
	rec.NotRechecked = []domain.StepName{"commit-msg"}
	if err := svc.Repo().WriteNote(tip, signAs(t, svc, rec)); err != nil {
		t.Fatal(err)
	}
	pub, _ := svc.SigningKey()
	keys := []string{domain.KeyFingerprint(pub)}

	rng, err := svc.VerifyRange(base, tip, RangeVerifyOptions{TrustedKeys: keys})
	if err != nil {
		t.Fatal(err)
	}
	if v := verdict(t, rng, a); v.Reason != domain.ReasonNotRechecked || v.CoveredBy != tip {
		t.Fatalf("verify --range: %s = %+v, want not-rechecked under %s", a, v, tip)
	}

	rep := doctorReport(svc, tip, a)
	st := statusOf(t, rep, a)
	if !slices.Equal(st.NotRechecked, []domain.StepName{"commit-msg"}) {
		t.Errorf("doctor: covered commit %s NotRechecked = %v, want the tip's [commit-msg]", a, st.NotRechecked)
	}
	tally := rep.Counts()
	if tally.Covered != 0 || tally.Verified != 0 || tally.NotRechecked != 2 || tally.Total() != 2 {
		t.Errorf("doctor tally = %+v: both commits are not-rechecked, as verify --range says", tally)
	}
}

// #439. A re-attestation must not carry the source run's push span: on the
// target branch (covers_from..target) names every commit landed since the PR
// branched, and would hide an unattested --no-verify push among them.
func TestReattest_DoesNotCarryTheSourceSpan(t *testing.T) {
	dir, svc := newRepoSvc(t)
	base := commitConfig(t, dir, treeOnlyConfig, "chore: adopt warden")
	trunk := gitIn(t, dir, "rev-parse", "--abbrev-ref", "HEAD")
	gitIn(t, dir, "checkout", "-q", "-b", "feature")
	p := commit(t, dir, svc, "feat: the PR")
	src := signAs(t, svc, spanRecord(base, p)) // the PR's gated push published (base, P]
	if err := svc.Repo().WriteNote(p, src); err != nil {
		t.Fatal(err)
	}
	// Meanwhile on the trunk: a --no-verify push nobody gated, then the
	// squash commit, tree-identical to P (both commits are empty).
	gitIn(t, dir, "checkout", "-q", trunk)
	bypass := commit(t, dir, svc, "chore: pushed with --no-verify")
	c := commit(t, dir, svc, "squashed PR")
	if gitIn(t, dir, "rev-parse", p+"^{tree}") != gitIn(t, dir, "rev-parse", c+"^{tree}") {
		t.Fatal("fixture: C must reproduce P's tree")
	}
	pub, _ := svc.SigningKey()
	keys := []string{domain.KeyFingerprint(pub)}

	res, err := svc.Reattest(c, false)
	if err != nil || !res.Wrote {
		t.Fatalf("reattest: %+v, %v", res, err)
	}
	note, _ := svc.Repo().ReadNote(c)
	if note.CoversFrom != "" {
		t.Errorf("re-attestation copied the source span covers_from=%s", short7(note.CoversFrom))
	}
	if v, _ := svc.Verify(c, keys...); !v.Validated {
		t.Fatalf("the span-less re-attestation must still verify by carried trust: %+v", v)
	}
	// Keyless (the merge-time repair job) too.
	keyless := *note
	keyless.PublicKey, keyless.Signature = "", ""
	if err := svc.Repo().WriteNote(c, keyless); err != nil {
		t.Fatal(err)
	}
	if v, _ := svc.Verify(c, keys...); !v.Validated || !v.CarriedTrust {
		t.Fatalf("a keyless span-less re-attestation must verify by carried trust: %+v", v)
	}

	// A legacy re-attestation that DID copy the span must not cover the
	// bypass either: both span readers ignore covers_from on any
	// re-attested note.
	legacy := src
	legacy.CommitSHA, legacy.ReattestedFrom = c, p
	legacy.CarriedOriginal = src.Root()
	legacy.PublicKey, legacy.Signature = "", ""
	for _, tc := range []struct {
		name string
		rec  domain.RunRecord
	}{{"new", *note}, {"legacy", legacy}} {
		name, rec := tc.name, tc.rec
		if err := svc.Repo().WriteNote(c, rec); err != nil {
			t.Fatal(err)
		}
		if v, _ := svc.Verify(c, keys...); !v.Validated {
			t.Fatalf("%s: C must verify: %+v", name, v)
		}
		rng, err := svc.VerifyRange(base, c, RangeVerifyOptions{TrustedKeys: keys})
		if err != nil {
			t.Fatal(err)
		}
		if v := verdict(t, rng, bypass); v.CoveredBy != "" || v.OK() {
			t.Errorf("%s: verify --range let C's carried span cover the bypass: %+v", name, v)
		}
		if rng.OK() {
			t.Errorf("%s: the range holds an ungated push and must fail", name)
		}
		st := statusOf(t, doctorReport(svc, c, bypass), bypass)
		if st.Covered() {
			t.Errorf("%s: doctor counts the bypass as covered by %s", name, short7(st.CoveredBy))
		}
	}
}

func short7(s string) string {
	if len(s) > 7 {
		return s[:7]
	}
	return s
}
