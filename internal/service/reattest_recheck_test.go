package service

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"go.klarlabs.de/warden/internal/domain"
)

// ADR 0011 / #436: a re-attestation carries only the tree-scoped verdicts of
// the run it relocates. A commit-scoped step (one whose verdict can depend on
// the commit rather than the tree) was never checked on the target commit, so
// a note that relocates one is not a proof of the target.

// msgLintConfig gates on a commit-message lint: it reads the commit, not the
// tree, so a pass on the PR head says nothing about the squash commit.
const msgLintConfig = `commands:
  test: "go test ./..."
  commit-msg: "git log -1 --format=%s | grep -qE '^(feat|fix|docs|chore)(\\(.+\\))?: '"
steps:
  pre_push: [test, commit-msg]
`

// treeOnlyConfig has no commit-scoped step: go test and golangci-lint are
// direct executables that read the tree (ADR 0010 §5).
const treeOnlyConfig = `commands:
  test: "go test ./..."
  lint: "golangci-lint run ./..."
steps:
  pre_push: [lint, test]
`

// squashFixture is the squash-merge path: P is the gated PR head on a feature
// branch, C the squash commit on the base branch. tree(C) == tree(P), and C's
// message is not one P's commit-message lint would accept.
type squashFixture struct {
	dir     string
	svc     *Service
	base    string
	p, c    string
	keys    []string
	stepsOf []domain.StepName
}

func newSquashFixture(t *testing.T, config string, steps ...domain.StepName) *squashFixture {
	t.Helper()
	dir, svc := newRepoSvc(t)
	base := commitConfig(t, dir, config, "chore: adopt warden")
	trunk := gitIn(t, dir, "rev-parse", "--abbrev-ref", "HEAD")
	gitIn(t, dir, "checkout", "-q", "-b", "feature")
	if err := os.WriteFile(filepath.Join(dir, "f.txt"), []byte("feature\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitIn(t, dir, "add", "f.txt")
	gitIn(t, dir, "commit", "-q", "--no-verify", "-m", "feat: add f")
	p := gitIn(t, dir, "rev-parse", "HEAD")
	gitIn(t, dir, "checkout", "-q", trunk)
	gitIn(t, dir, "merge", "-q", "--squash", "feature")
	gitIn(t, dir, "commit", "-q", "--no-verify", "-m", "squashed everything")
	c := gitIn(t, dir, "rev-parse", "HEAD")
	if gitIn(t, dir, "rev-parse", p+"^{tree}") != gitIn(t, dir, "rev-parse", c+"^{tree}") {
		t.Fatal("fixture: the squash commit must reproduce the PR head's tree")
	}
	pub, _ := svc.SigningKey()
	f := &squashFixture{dir: dir, svc: svc, base: base, p: p, c: c,
		keys: []string{domain.KeyFingerprint(pub)}, stepsOf: steps}
	rec := attestRecord(p, "rP")
	rec.StepsRun = steps
	if err := svc.Repo().WriteNote(p, signAs(t, svc, rec)); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *squashFixture) verifyC(t *testing.T) VerifyResult {
	t.Helper()
	res, err := f.svc.Verify(f.c, f.keys...)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

// ADR 0013: a source run with commit-scoped steps is re-attested only by
// re-running them; the partial note of ADR 0011 is no longer written. Here
// no --runner is declared, so nothing is re-run and nothing is written.
func TestReattest_CommitScopedStepsAreReRunOrNothingIsWritten(t *testing.T) {
	f := newSquashFixture(t, msgLintConfig, "test", "commit-msg")

	res, err := f.svc.Reattest(f.c, false)
	if err != nil {
		t.Fatal(err)
	}
	if res.Wrote || !res.Refused || res.Source != f.p || res.Proven() {
		t.Fatalf("want a refusal naming P as the source, got %+v", res)
	}
	if !slices.Equal(res.NotRechecked, []domain.StepName{"commit-msg"}) {
		t.Errorf("NotRechecked = %v, want [commit-msg]", res.NotRechecked)
	}
	if !slices.ContainsFunc(res.RecheckWhy, func(s string) bool { return strings.Contains(s, "--runner") }) {
		t.Errorf("RecheckWhy = %q, want it to say a runner is needed", res.RecheckWhy)
	}
	if note, _ := f.svc.Repo().ReadNote(f.c); note != nil {
		t.Errorf("a partial note was written: %+v", note)
	}
}

// writeLegacyPartial writes the partial re-attestation (ADR 0011) exactly
// as a warden before ADR 0013 wrote it: verify, range verify and doctor
// must keep refusing the ones that exist.
func (f *squashFixture) writeLegacyPartial(t *testing.T) {
	t.Helper()
	writeLegacyPartialFor(t, f.svc, f.p, f.c)
}

// writeLegacyPartialFor writes, on c, the partial re-attestation of p's run
// a warden before ADR 0013 wrote.
func writeLegacyPartialFor(t *testing.T, svc *Service, p, c string) {
	t.Helper()
	src, err := svc.Repo().ReadNote(p)
	if err != nil || src == nil {
		t.Fatalf("P's note: %v", err)
	}
	uncarried, _ := svc.notRecheckedWhy(c, &domain.RunRecord{ReattestedFrom: p, CarriedOriginal: src.Root()}, nil)
	rec := *src
	rec.CommitSHA, rec.ReattestedFrom, rec.CoversFrom = c, p, ""
	if len(uncarried) > 0 {
		rec.NotRechecked = uncarried
		rec.StepsRun = withoutSteps(src.Root().StepsRun, uncarried)
	}
	rec.CarriedOriginal = src.Root()
	rec.Timings, rec.TreeScope = nil, nil
	if err := svc.Repo().WriteNote(c, signAs(t, svc, rec)); err != nil {
		t.Fatal(err)
	}
}

// The failing lint is the point: run on C, commit-msg would reject
// "squashed everything". A note that let C pass carried a verdict about P's
// message onto a commit whose message nobody checked.
func TestReattest_SquashCommitMessageWouldFailTheLint(t *testing.T) {
	f := newSquashFixture(t, msgLintConfig, "test", "commit-msg")
	lint := exec.Command("sh", "-c", "git log -1 --format=%s | grep -qE '^(feat|fix|docs|chore)(\\(.+\\))?: '")
	lint.Dir = f.dir
	if lint.Run() == nil {
		t.Fatal("fixture: the squash commit's message must fail the lint")
	}
	f.writeLegacyPartial(t)
	if f.verifyC(t).Validated {
		t.Fatal("C verified although its commit-message lint would fail")
	}
}

func TestReattest_GateWithoutCommitScopedStepsIsUnchanged(t *testing.T) {
	f := newSquashFixture(t, treeOnlyConfig, "lint", "test")

	res, err := f.svc.Reattest(f.c, false)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Wrote || len(res.NotRechecked) != 0 {
		t.Fatalf("want a plain relocation, got %+v", res)
	}
	note, _ := f.svc.Repo().ReadNote(f.c)
	if note == nil || len(note.NotRechecked) != 0 || !slices.Equal(note.StepsRun, f.stepsOf) {
		t.Fatalf("note changed shape for a tree-only gate: %+v", note)
	}
	raw, _ := json.Marshal(note)
	if strings.Contains(string(raw), "not_rechecked") {
		t.Error("a tree-only re-attestation must be byte-compatible: no not_rechecked key")
	}
	if v := f.verifyC(t); !v.Validated || len(v.NotRechecked) != 0 || v.RecheckRefused {
		t.Errorf("a tree-only re-attestation must verify exactly as before: %+v", v)
	}
	// Unpinned verify too.
	if v, _ := f.svc.Verify(f.c); !v.Validated {
		t.Errorf("unpinned verify must still accept it: %+v", v)
	}
}

// A legacy re-attestation (written by an older warden, or by anyone: the
// carried original needs no trust from the writer) does not say what it did
// not re-run. verify recomputes it from the signed source record and the
// configuration at the target's tree, so the shape cannot bypass the rule.
func TestVerify_LegacyReattestationWithCommitScopedStepsIsRefused(t *testing.T) {
	f := newSquashFixture(t, msgLintConfig, "test", "commit-msg")
	src, _ := f.svc.Repo().ReadNote(f.p)
	legacy := *src
	legacy.CommitSHA = f.c
	legacy.ReattestedFrom = f.p
	legacy.CarriedOriginal = src.Root()
	for _, keyless := range []bool{false, true} {
		rec := legacy
		if keyless {
			rec.PublicKey, rec.Signature = "", ""
		} else {
			rec = signAs(t, f.svc, rec)
		}
		if err := f.svc.Repo().WriteNote(f.c, rec); err != nil {
			t.Fatal(err)
		}
		v := f.verifyC(t)
		if v.Validated {
			t.Fatalf("keyless=%v: verify accepted a legacy re-attestation of a commit-scoped gate", keyless)
		}
		if !slices.Equal(v.NotRechecked, []domain.StepName{"commit-msg"}) {
			t.Errorf("keyless=%v: NotRechecked = %v, want the recomputed [commit-msg]", keyless, v.NotRechecked)
		}
		if !v.RecheckRefused {
			t.Errorf("keyless=%v: the legacy note is otherwise sound; RecheckRefused should say so", keyless)
		}
	}
}

// A legacy re-attestation of a tree-only gate keeps verifying (decision 3).
func TestVerify_LegacyReattestationOfTreeOnlyGateStillVerifies(t *testing.T) {
	f := newSquashFixture(t, treeOnlyConfig, "lint", "test")
	src, _ := f.svc.Repo().ReadNote(f.p)
	rec := *src
	rec.CommitSHA, rec.ReattestedFrom, rec.CarriedOriginal = f.c, f.p, src.Root()
	rec.PublicKey, rec.Signature = "", ""
	if err := f.svc.Repo().WriteNote(f.c, rec); err != nil {
		t.Fatal(err)
	}
	if v := f.verifyC(t); !v.Validated || v.CarriedTrust != true {
		t.Errorf("a keyless legacy re-attestation of a tree-only gate must verify by carried trust: %+v", v)
	}
}

// When the classification cannot be made, nothing is carried.
func TestVerify_ReattestationWithUnreadableConfigIsRefused(t *testing.T) {
	f := newSquashFixture(t, "steps: [this is not\n", "test", "lint")
	f.writeLegacyPartial(t)
	v := f.verifyC(t)
	if v.Validated {
		t.Fatal("verify accepted a re-attestation it could not classify")
	}
	if !slices.Equal(v.NotRechecked, []domain.StepName{"test", "lint"}) {
		t.Errorf("NotRechecked = %v, want every step when the config cannot be read", v.NotRechecked)
	}
}

// A keyless machine cannot write a partial note that an older verifier would
// refuse (an unsigned note passes an older, unpinned verify on Attests alone),
// so it writes nothing and says why.
func TestReattest_KeylessRefusesCommitScopedRelocation(t *testing.T) {
	f := newSquashFixture(t, msgLintConfig, "test", "commit-msg")
	f.svc.signer = nil
	commitConfig(t, f.dir, msgLintConfig+"trusted_keys: ["+f.keys[0]+"]\n", "chore: roster")
	// The roster commit moved HEAD; re-target the squash commit explicitly.
	res, err := f.svc.Reattest(f.c, false)
	if err != nil {
		t.Fatal(err)
	}
	if res.Wrote {
		t.Fatal("a keyless machine wrote a partial re-attestation")
	}
	if !res.Refused || !slices.Equal(res.NotRechecked, []domain.StepName{"commit-msg"}) {
		t.Errorf("want Refused with NotRechecked [commit-msg], got %+v", res)
	}
	if note, _ := f.svc.Repo().ReadNote(f.c); note != nil {
		t.Error("nothing may be written")
	}
}

// Re-running reattest over its own partial note is a no-op, not a rewrite
// loop, and still reports what is missing.
func TestReattest_PartialNoteIsNotRewritten(t *testing.T) {
	f := newSquashFixture(t, msgLintConfig, "test", "commit-msg")
	f.writeLegacyPartial(t)
	first, _ := f.svc.Repo().ReadNote(f.c)
	res, err := f.svc.Reattest(f.c, false)
	if err != nil {
		t.Fatal(err)
	}
	if res.Wrote || !res.AlreadyHad || !slices.Equal(res.NotRechecked, []domain.StepName{"commit-msg"}) {
		t.Fatalf("want AlreadyHad with NotRechecked, got %+v", res)
	}
	second, _ := f.svc.Repo().ReadNote(f.c)
	if first.Signature != second.Signature {
		t.Error("the partial note was rewritten")
	}
}

// The gate replaces a partial note: Kiln's fallback is to run the gate on C,
// and its note must win.
func TestReattest_GateNoteReplacesPartialNote(t *testing.T) {
	f := newSquashFixture(t, msgLintConfig, "test", "commit-msg")
	f.writeLegacyPartial(t)
	gated := attestRecord(f.c, "rC")
	gated.StepsRun = []domain.StepName{"test", "commit-msg"}
	if err := f.svc.Repo().WriteNote(f.c, signAs(t, f.svc, gated)); err != nil {
		t.Fatal(err)
	}
	if v := f.verifyC(t); !v.Validated {
		t.Errorf("C's own gate note must verify: %+v", v)
	}
}

func TestVerifyRange_ReattestationWithCommitScopedSteps(t *testing.T) {
	f := newSquashFixture(t, msgLintConfig, "test", "commit-msg")
	f.writeLegacyPartial(t)
	res, err := f.svc.VerifyRange(f.base, f.c, RangeVerifyOptions{TrustedKeys: f.keys})
	if err != nil {
		t.Fatal(err)
	}
	var got *domain.CommitVerdict
	for i := range res.Commits {
		if res.Commits[i].SHA == f.c {
			got = &res.Commits[i]
		}
	}
	if got == nil {
		t.Fatal("C not in the range")
	}
	if got.Reason != domain.ReasonNotRechecked || !slices.Equal(got.NotRechecked, []domain.StepName{"commit-msg"}) {
		t.Errorf("C verdict = %+v, want %s naming commit-msg", got, domain.ReasonNotRechecked)
	}
	if res.OK() {
		t.Error("the range must fail")
	}
}

func TestDoctor_ClassifiesPartialReattestation(t *testing.T) {
	f := newSquashFixture(t, msgLintConfig, "test", "commit-msg")
	f.writeLegacyPartial(t)
	st := f.svc.classify(f.c, domain.TrustAnchor{})
	if !st.HasNote || !st.ChainIntact || !slices.Equal(st.NotRechecked, []domain.StepName{"commit-msg"}) {
		t.Fatalf("classify(C) = %+v, want an intact note with NotRechecked [commit-msg]", st)
	}
	rep := domain.AuditReport{Commits: []domain.CommitStatus{st}}
	tally := rep.Counts()
	if tally.NotRechecked != 1 || tally.Verified != 0 || tally.Unverified != 0 || tally.Total() != 1 {
		t.Errorf("tally = %+v: a partial re-attestation is neither verified nor a gap", tally)
	}
}

// Old verifiers (ADR 0011 §3). An older warden drops not_rechecked on
// unmarshal. Each of its three acceptance paths must refuse the note.
func TestReattest_PartialNoteIsRefusedByOlderVerifiers(t *testing.T) {
	f := newSquashFixture(t, msgLintConfig, "test", "commit-msg")
	f.writeLegacyPartial(t)
	note, _ := f.svc.Repo().ReadNote(f.c)
	old := dropJSONField(t, *note, "not_rechecked")
	if old.VerifySignature() {
		t.Error("older verifier: the outer signature must not verify without not_rechecked")
	}
	if !old.Attests(f.c) {
		t.Fatal("fixture: the note itself is intact")
	}
	// Unpinned: Signed && !SignatureValid → refused.
	if !old.Signed() {
		t.Error("older unpinned verifier would accept an unsigned note on Attests alone")
	}
	// Carried trust, as warden ≤ 0.48 computed it: only commit, source,
	// key and algorithm may differ from the original.
	if legacyCarriedPayloadMatches(t, old) {
		t.Error("older verifier: the carried-original check must fail (StepsRun differs)")
	}
}

func dropJSONField(t *testing.T, rec domain.RunRecord, field string) domain.RunRecord {
	t.Helper()
	raw, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	if _, ok := m[field]; !ok {
		t.Fatalf("fixture: the note has no %s field", field)
	}
	delete(m, field)
	raw, _ = json.Marshal(m)
	var out domain.RunRecord
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// legacyCarriedPayloadMatches is carriedOriginalHolds' payload comparison as
// it stood before ADR 0011.
func legacyCarriedPayloadMatches(t *testing.T, rec domain.RunRecord) bool {
	t.Helper()
	orig := rec.CarriedOriginal
	if orig == nil {
		return false
	}
	carried := rec
	carried.CommitSHA = orig.CommitSHA
	carried.ReattestedFrom = orig.ReattestedFrom
	carried.PublicKey = orig.PublicKey
	carried.Algorithm = orig.Algorithm
	a, err1 := carried.SigningPayload()
	b, err2 := orig.SigningPayload()
	return err1 == nil && err2 == nil && string(a) == string(b)
}
