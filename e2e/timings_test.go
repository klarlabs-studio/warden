package e2e

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"go.klarlabs.de/warden/internal/domain"
)

func readTimingsReport(t *testing.T, path string) domain.TimingsReport {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("the run wrote no timings file: %v", err)
	}
	var rep domain.TimingsReport
	if err := json.Unmarshal(raw, &rep); err != nil {
		t.Fatalf("parse timings: %v\n%s", err, raw)
	}
	if rep.Schema != domain.TimingsSchema || rep.Timings == nil {
		t.Fatalf("timings report = %s", raw)
	}
	return rep
}

func timingFor(t *testing.T, rep domain.TimingsReport, step domain.StepName) domain.StepTiming {
	t.Helper()
	for _, s := range rep.Timings.Steps {
		if s.Step == step {
			return s
		}
	}
	t.Fatalf("no timing for %s: %+v", step, rep.Timings.Steps)
	return domain.StepTiming{}
}

// A passing gate reports every step's duration, the parallel batch they ran
// in, and the same figures in the note, signed by the note's key — and the
// note still verifies.
func TestGoldenFleet_StepTimingsOnAPassingGate(t *testing.T) {
	t.Parallel()
	g := newGoldenRepo(t)
	g.commitConfig("hooks: { pre_push: true }\nsteps: { pre_push: [lint, test] }\ncommands: { lint: \"sleep 0.3\", test: \"true\" }\nrules: []\n")
	if out, code := g.warden("init", "--pin", e2ePin); code != 0 {
		t.Fatalf("init: %d %s", code, out)
	}
	if out, code := g.warden("trust", "add"); code != 0 {
		t.Fatalf("trust add: %d %s", code, out)
	}
	path := filepath.Join(t.TempDir(), "timings.json")

	out, code := g.warden("run", "pre-push", "--attest-only", "--timings-json", path)
	if code != 0 {
		t.Fatalf("attest-only: %d %s", code, out)
	}
	rep := readTimingsReport(t, path)
	head := g.revParse("HEAD")
	if rep.Outcome != domain.OutcomePassed || rep.CommitSHA != head || rep.RunID == "" {
		t.Errorf("report header = %+v, want a passed run attesting %s", rep, head)
	}
	lint := timingFor(t, rep, "lint")
	if lint.DurationMS == nil || *lint.DurationMS < 300 || lint.Status != domain.TimingPass {
		t.Errorf("lint slept 300ms; got %+v", lint)
	}
	if len(rep.Timings.Batches) != 1 || !rep.Timings.Batches[0].Parallel {
		t.Errorf("lint and test are read-only and share one parallel batch: %+v", rep.Timings.Batches)
	}

	var rec domain.RunRecord
	if err := json.Unmarshal([]byte(g.readNote()), &rec); err != nil {
		t.Fatal(err)
	}
	if rec.Timings == nil || rec.Timings.DurationMS != rep.Timings.DurationMS {
		t.Errorf("the note's timings %+v must match the run's %+v", rec.Timings, rep.Timings)
	}
	if !rec.VerifySignature() || !rec.TimingsSigned() {
		t.Errorf("record signed: %v, timings signed: %v; want both", rec.VerifySignature(), rec.TimingsSigned())
	}

	vout, vcode := g.warden("verify", "--commit", "HEAD", "--json")
	if vcode != 0 {
		t.Fatalf("verify: %d %s", vcode, vout)
	}
	var v struct {
		Validated     bool               `json:"validated"`
		Timings       *domain.RunTimings `json:"timings"`
		TimingsSigned *bool              `json:"timings_signed"`
	}
	if err := json.Unmarshal([]byte(vout), &v); err != nil {
		t.Fatalf("verify --json: %v\n%s", err, vout)
	}
	if !v.Validated || v.Timings == nil || v.TimingsSigned == nil || !*v.TimingsSigned {
		t.Errorf("verify --json must expose signed timings: %s", vout)
	}
}

// A failing gate writes no note, so the timings file is the only record of
// where its time went: the failed step with its duration, and the step it
// pre-empted as not run.
func TestGoldenFleet_StepTimingsOnAFailingGate(t *testing.T) {
	t.Parallel()
	g := newGoldenRepo(t)
	g.commitConfig("hooks: { pre_push: true }\nparallel: false\nsteps: { pre_push: [lint, test] }\ncommands: { lint: \"false\", test: \"true\" }\nrules: []\n")
	if out, code := g.warden("init", "--pin", e2ePin); code != 0 {
		t.Fatalf("init: %d %s", code, out)
	}
	path := filepath.Join(t.TempDir(), "timings.json")

	out, code := g.warden("run", "pre-push", "--attest-only", "--timings-json", path)
	if code != 1 {
		t.Fatalf("a failing check must exit 1, got %d: %s", code, out)
	}
	rep := readTimingsReport(t, path)
	if rep.Outcome != domain.OutcomeFailed || rep.CommitSHA != "" {
		t.Errorf("report header = %+v, want a failed run that attested nothing", rep)
	}
	if lint := timingFor(t, rep, "lint"); lint.Status != domain.TimingFail || lint.DurationMS == nil {
		t.Errorf("lint = %+v, want a timed failure", lint)
	}
	if test := timingFor(t, rep, "test"); test.Status != domain.TimingNotRun || test.DurationMS != nil {
		t.Errorf("test = %+v, want not_run with no duration", test)
	}
}
