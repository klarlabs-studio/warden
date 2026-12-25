package cli

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"go.klarlabs.de/warden/internal/domain"
	"go.klarlabs.de/warden/internal/service"
)

func outcomesRecord(outcomes map[domain.StepName]domain.StepObservation) *domain.RunRecord {
	return &domain.RunRecord{
		RunID:        "r1",
		StepsRun:     []domain.StepName{"lint", "test", "review"},
		StepOutcomes: outcomes,
	}
}

// ADR 0007 amendment: a validated note names the steps that were not
// executed now, so a skipped step no longer reads as a fresh pass. The exit
// is unchanged: only --min-profile turns a skip into a failure.
func TestPrintVerify_NamesStepsNotExecuted(t *testing.T) {
	rec := outcomesRecord(map[domain.StepName]domain.StepObservation{
		"lint":   {Outcome: domain.StepExecuted},
		"test":   {Outcome: domain.StepCached},
		"review": {Outcome: domain.StepSkipped},
	})
	var b bytes.Buffer
	printVerify(&b, service.VerifyResult{SHA: "abcdef1234567890", Validated: true, Record: rec}, false)
	out := b.String()
	for _, want := range []string{"validated abcdef1", "\n  skipped: review", "\n  reused: test (cached)"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
}

// A note that records no outcomes (written before they were always recorded)
// says so, and is never read as "nothing skipped".
func TestPrintVerify_OutcomesNotRecorded(t *testing.T) {
	var b bytes.Buffer
	printVerify(&b, service.VerifyResult{SHA: "abcdef1234567890", Validated: true, Record: outcomesRecord(nil)}, false)
	if !strings.Contains(b.String(), "\n  outcomes: not recorded") || strings.Contains(b.String(), "skipped") {
		t.Errorf("a note without outcomes:\n%s", b.String())
	}
}

// Every step executed: no extra line, so a fresh full pass reads as before.
func TestPrintVerify_AllExecutedAddsNothing(t *testing.T) {
	rec := outcomesRecord(map[domain.StepName]domain.StepObservation{
		"lint": {Outcome: domain.StepExecuted}, "test": {Outcome: domain.StepExecuted}, "review": {Outcome: domain.StepExecuted},
	})
	var b bytes.Buffer
	printVerify(&b, service.VerifyResult{SHA: "abcdef1234567890", Validated: true, Record: rec}, false)
	if strings.Count(b.String(), "\n") != 1 {
		t.Errorf("a fully executed note grew lines:\n%s", b.String())
	}
}

func TestPrintVerifyJSON_StepsNotExecuted(t *testing.T) {
	for name, tc := range map[string]struct {
		rec  *domain.RunRecord
		want string
	}{
		"recorded": {
			outcomesRecord(map[domain.StepName]domain.StepObservation{
				"lint": {Outcome: domain.StepExecuted}, "test": {Outcome: domain.StepPredicted}, "review": {Outcome: domain.StepSkipped},
			}),
			`{"recorded":true,"skipped":["review"],"reused":[{"step":"test","outcome":"predicted"}]}`,
		},
		"not recorded": {outcomesRecord(nil), `{"recorded":false}`},
	} {
		t.Run(name, func(t *testing.T) {
			var out, errb bytes.Buffer
			printVerifyJSON(&out, &errb, service.VerifyResult{SHA: "abc", Validated: true, Record: tc.rec}, service.ScopeClaim{}, false, false)
			var doc struct {
				Outcomes json.RawMessage `json:"steps_not_executed"`
			}
			if err := json.Unmarshal(out.Bytes(), &doc); err != nil {
				t.Fatal(err)
			}
			var compact bytes.Buffer
			if err := json.Compact(&compact, doc.Outcomes); err != nil {
				t.Fatal(err)
			}
			if compact.String() != tc.want {
				t.Errorf("steps_not_executed = %s\nwant %s", compact.String(), tc.want)
			}
		})
	}
}
