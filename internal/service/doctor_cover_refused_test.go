package service

import (
	"testing"

	"go.klarlabs.de/warden/internal/domain"
)

// ADR 0014 rows 2 and 9 through the real doctor: a push tip whose signed note
// was edited after signing is defective, and the commit its span claims is not
// covered by it. A span must not be a cheaper route to verified than a note.
// Nor is it called a bypass: a push record claims it was gated, that record's
// proof fails, and doctor names exactly that.
func TestService_DoctorRefusesACoverWhoseSignatureFails(t *testing.T) {
	dir, svc := initAdopted(t)
	base := commit(t, dir, svc, "base (gated on its own)")
	mid := commit(t, dir, svc, "mid (inside the push)")
	tip := commit(t, dir, svc, "tip (the push tip)")

	if err := svc.Repo().WriteNote(base, signAs(t, svc, attestRecord(base, "rBase"))); err != nil {
		t.Fatal(err)
	}
	tampered := signAs(t, svc, spanRecord(base, tip))
	tampered.StepsRun = append(tampered.StepsRun, "added-after-signing")
	if tampered.VerifySignature() {
		t.Fatal("fixture: the edited record must no longer verify")
	}
	if err := svc.Repo().WriteNote(tip, tampered); err != nil {
		t.Fatal(err)
	}

	report, err := svc.Doctor("")
	if err != nil {
		t.Fatal(err)
	}
	byS := map[string]domain.CommitStatus{}
	for _, c := range report.Commits {
		byS[c.SHA] = c
	}
	if got := byS[tip]; got.ChainIntact || got.NoteDefect != domain.DefectSignatureInvalid {
		t.Errorf("tip: ChainIntact=%v NoteDefect=%q, want a %q defect", got.ChainIntact, got.NoteDefect, domain.DefectSignatureInvalid)
	}
	m := byS[mid]
	if m.Covered() || m.Bypassed() {
		t.Errorf("mid must be neither covered nor bypassed: %+v", m)
	}
	if !m.CoverRefused() || m.CoverRefusedBy != tip || m.CoverRefusedWhy != domain.DefectSignatureInvalid {
		t.Errorf("mid: CoverRefusedBy=%q Why=%q, want %s / %q", m.CoverRefusedBy, m.CoverRefusedWhy, tip, domain.DefectSignatureInvalid)
	}
	want := domain.Tally{Verified: 1, Defective: 1, Unverified: 2}
	if got := report.Counts(); got.Verified != want.Verified || got.Defective != want.Defective || got.Unverified != want.Unverified || got.Covered != 0 {
		t.Errorf("Counts = %+v, want %+v (base verified; tip defective; mid unverified, not covered)", got, want)
	}
}

// A commit inside two spans, one whose tip note fails and one that holds, is
// covered, and carries no trace of the refusal, whichever tip markCovered
// reaches first: the refusal must not reach audit json, axi, MCP or the
// evidence digest for a covered commit.
func TestService_DoctorAHoldingSpanClearsARefusal(t *testing.T) {
	for _, tc := range []struct {
		name         string
		tamperNewest bool
	}{{"refused tip is the newer", true}, {"refused tip is the older", false}} {
		t.Run(tc.name, func(t *testing.T) {
			dir, svc := initAdopted(t)
			base := commit(t, dir, svc, "base")
			mid := commit(t, dir, svc, "mid (in both spans)")
			older := commit(t, dir, svc, "older tip")
			newer := commit(t, dir, svc, "newer tip")
			if err := svc.Repo().WriteNote(base, signAs(t, svc, attestRecord(base, "rBase"))); err != nil {
				t.Fatal(err)
			}
			write := func(tip string, tamper bool) {
				rec := signAs(t, svc, spanRecord(base, tip))
				if tamper {
					rec.StepsRun = append(rec.StepsRun, "added-after-signing")
				}
				if err := svc.Repo().WriteNote(tip, rec); err != nil {
					t.Fatal(err)
				}
			}
			write(newer, tc.tamperNewest)
			write(older, !tc.tamperNewest)

			report, err := svc.Doctor("")
			if err != nil {
				t.Fatal(err)
			}
			for _, c := range report.Commits {
				if c.SHA != mid {
					continue
				}
				if !c.Covered() || c.CoverRefusedBy != "" || c.CoverRefusedWhy != "" {
					t.Errorf("mid: CoveredBy=%q CoverRefusedBy=%q Why=%q; want covered with no refusal", c.CoveredBy, c.CoverRefusedBy, c.CoverRefusedWhy)
				}
				return
			}
			t.Fatal("mid not in the report")
		})
	}
}
