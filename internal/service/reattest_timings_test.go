package service

import (
	"testing"

	"go.klarlabs.de/warden/internal/domain"
)

// A squash-merge re-attestation describes no run of its own, so it must not
// carry the source run's timings as if they were its own: rebound to the new
// commit and key, they would read as edited (timings_signed: false). The
// source's signed timings stay intact inside carried_original.
func TestService_ReattestDoesNotRebindTheSourceTimings(t *testing.T) {
	dir, svc := newRepoSvc(t)
	a := commit(t, dir, svc, "A") // the validated source
	b := commit(t, dir, svc, "B") // squash-like: same tree, no note

	src := attestRecord(a, "rA")
	d := int64(1200)
	src.Timings = &domain.RunTimings{
		DurationMS: d,
		Steps:      []domain.StepTiming{{Step: "lint", Batch: 1, Status: domain.TimingPass, Outcome: domain.StepExecuted, DurationMS: &d}},
	}
	src = signAs(t, svc, src)
	payload, err := src.TimingsSigningPayload()
	if err != nil {
		t.Fatal(err)
	}
	if src.Timings.Signature, err = svc.signer.Sign(payload); err != nil {
		t.Fatal(err)
	}
	if !src.TimingsSigned() {
		t.Fatal("fixture: the source's timings must verify")
	}
	if err := svc.Repo().WriteNote(a, src); err != nil {
		t.Fatal(err)
	}

	if _, err := svc.Reattest(b, false); err != nil {
		t.Fatal(err)
	}
	rec, err := svc.Repo().ReadNote(b)
	if err != nil || rec == nil {
		t.Fatalf("no note on b: %v", err)
	}
	if rec.Timings != nil {
		t.Errorf("a re-attestation ran nothing and must carry no timings of its own, got %+v", rec.Timings)
	}
	if !rec.Attests(b) || !rec.VerifySignature() {
		t.Error("the re-attestation itself must still attest and verify")
	}
	orig := rec.CarriedOriginal
	if orig == nil || orig.Timings == nil || !orig.TimingsSigned() {
		t.Fatalf("the carried original must keep its signed timings, got %+v", orig)
	}
}
