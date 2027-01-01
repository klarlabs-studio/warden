package cli

import (
	"testing"
	"time"

	"go.klarlabs.de/warden/internal/application"
	"go.klarlabs.de/warden/internal/domain"
)

// ADR 0016 §1.3: a reused gate is named in the agent surfaces' summary.
func TestRunSummary_CarriesTheReusedGate(t *testing.T) {
	at := time.Date(2026, 12, 23, 6, 0, 0, 0, time.UTC)
	s := runSummary(application.RunResult{Outcome: domain.OutcomePassed, ReusedGate: &application.ReusedGate{Commit: "c1", NoteBlob: "n1", PassedAt: at}})
	if s.ReusedGate == nil || s.ReusedGate.Commit != "c1" || s.ReusedGate.NoteBlob != "n1" || s.ReusedGate.PassedAt != "2026-12-23T06:00:00Z" {
		t.Fatalf("reused gate = %+v", s.ReusedGate)
	}
	if runSummary(application.RunResult{Outcome: domain.OutcomePassed}).ReusedGate != nil {
		t.Fatal("a gate that ran must not read as reused")
	}
}

// An agent reads the same as a person: what this run says nothing about.
func TestRunSummary_NamesWhatDidNotRunHere(t *testing.T) {
	elsewhere := []domain.ElsewhereStep{{Step: "unit-amd64", When: []string{domain.LaneRelease}}}
	s := runSummary(application.RunResult{Outcome: domain.OutcomePassed, Policy: domain.ResolvedPolicy{Elsewhere: elsewhere}})
	if len(s.NotRunHere) != 1 || s.NotRunHere[0].Step != "unit-amd64" {
		t.Errorf("not_run_here = %+v", s.NotRunHere)
	}
}
