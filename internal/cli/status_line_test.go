package cli

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"go.klarlabs.de/warden/internal/application"
	"go.klarlabs.de/warden/internal/domain"
)

// ADR 0015 §1: a missing warden/gate status is reported on one line a
// program can read, beside the human warning. Kiln may parse this line, so
// its wording is pinned exactly: changing it is a breaking change.
func TestPrintWarnings_PinsTheNotPublishedLine(t *testing.T) {
	for _, reason := range application.StatusReasons() {
		t.Run(string(reason), func(t *testing.T) {
			res := application.RunResult{Outcome: domain.OutcomePassed, Provenance: "published",
				Status:   &application.StatusPublication{State: application.StatusNotPublished, Reason: reason},
				Warnings: []string{"gate passed but its commit status was NOT published: gh: Bad credentials ghp_SECRET"}}
			var out bytes.Buffer
			printWarnings(&out, res)
			want := "warden: status=not-published reason=" + string(reason) + "\n"
			lines := strings.SplitAfter(out.String(), "\n")
			n := 0
			for _, l := range lines {
				if strings.HasPrefix(l, "warden: status=") {
					n++
					if l != want {
						t.Fatalf("status line %q, want %q", l, want)
					}
				}
			}
			if n != 1 {
				t.Fatalf("want exactly one status line, got %d:\n%s", n, out.String())
			}
			if !strings.Contains(out.String(), "NOT published") {
				t.Fatalf("the human warning must stay beside the line:\n%s", out.String())
			}
		})
	}
}

// A posted status (success, or a partial gate's pending) and a run that
// meant to post none print no status line: pending is not not-published.
func TestPrintWarnings_NoStatusLineWhenNothingIsMissing(t *testing.T) {
	for name, st := range map[string]*application.StatusPublication{
		"success": {State: application.StatusSuccess},
		"pending": {State: application.StatusPending},
		"none":    nil,
	} {
		t.Run(name, func(t *testing.T) {
			var out bytes.Buffer
			printWarnings(&out, application.RunResult{Outcome: domain.OutcomePassed, Provenance: "published", Status: st})
			if strings.Contains(out.String(), "status=") {
				t.Fatalf("printed a status line for %s:\n%s", name, out.String())
			}
		})
	}
}

// The JSON result carries the same: state and reason under "status", and
// nothing when no status was meant to be posted.
func TestRunSummary_CarriesTheStatus(t *testing.T) {
	enc := func(res application.RunResult) string {
		t.Helper()
		b, err := json.Marshal(runSummary(res))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	got := enc(application.RunResult{Outcome: domain.OutcomePassed,
		Status: &application.StatusPublication{State: application.StatusNotPublished, Reason: application.StatusReasonPostFailed}})
	if !strings.Contains(got, `"status":{"state":"not-published","reason":"post-failed"}`) {
		t.Fatalf("summary %s", got)
	}
	got = enc(application.RunResult{Outcome: domain.OutcomePassed, Status: &application.StatusPublication{State: application.StatusPending}})
	if !strings.Contains(got, `"status":{"state":"pending"}`) {
		t.Fatalf("summary %s", got)
	}
	if got = enc(application.RunResult{Outcome: domain.OutcomePassed}); strings.Contains(got, `"status"`) {
		t.Fatalf("no status was meant to be posted, yet: %s", got)
	}
}
