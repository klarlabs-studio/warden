package domain

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

func histMS(n int64) *int64 { return &n }

func histDay(d int) time.Time { return time.Date(2026, 12, d, 10, 0, 0, 0, time.UTC) }

// The numbers here are worked out by hand from the entries.
func TestReportHistory(t *testing.T) {
	unit := func(n int64, st TimingStatus) HistoryStep {
		return HistoryStep{Name: "unit", Status: st, Outcome: StepExecuted, MS: histMS(n)}
	}
	lint := func(n int64, o StepOutcome) HistoryStep {
		return HistoryStep{Name: "lint", Status: TimingPass, Outcome: o, MS: histMS(n)}
	}
	entries := []HistoryEntry{
		// Out of order on purpose: overlapping runs end in any order.
		{At: histDay(3), Hook: PrePush, Tree: "a", Result: HistoryPass, WallMS: 900, ValidationMS: histMS(500), QueuedMS: histMS(300), Steps: []HistoryStep{unit(500, TimingPass), lint(100, StepExecuted)}},
		{At: histDay(1), Hook: PrePush, Tree: "a", Result: HistoryFail, WallMS: 400, ValidationMS: histMS(100), QueuedMS: histMS(200), Steps: []HistoryStep{unit(100, TimingFail), {Name: "lint", Status: TimingNotRun}}},
		{At: histDay(2), Hook: PrePush, Tree: "a", Result: HistoryEnvironment, WallMS: 300, ValidationMS: histMS(200), Steps: []HistoryStep{unit(200, TimingTimedOut), lint(1, StepCached)}},
		// The same tree under the other gate is no repeat, and a reused gate is none either.
		{At: histDay(4), Hook: PreCommit, Tree: "a", Result: HistoryPass, WallMS: 350, ValidationMS: histMS(300), Steps: []HistoryStep{unit(300, TimingPass)}},
		{At: histDay(5), Hook: PrePush, Tree: "a", Result: HistoryReused, WallMS: 20},
		{At: histDay(6), Hook: PrePush, Tree: "b", Result: HistoryPass, WallMS: 450, ValidationMS: histMS(400), Steps: []HistoryStep{unit(400, TimingPass), lint(0, StepSkipped)}},
		// Without a tree nothing says that these two are the same.
		{At: histDay(7), Hook: PrePush, Result: HistoryInterrupted, WallMS: 10},
		{At: histDay(8), Hook: PrePush, Result: HistoryInterrupted, WallMS: 10},
	}
	first, last, lastFail := histDay(1), histDay(8), histDay(2)
	want := HistoryReport{
		Schema: HistoryReportSchema, Runs: 8, From: &first, To: &last,
		Results: map[HistoryResult]int{HistoryPass: 3, HistoryFail: 1, HistoryEnvironment: 1, HistoryReused: 1, HistoryInterrupted: 2},
		// 100 200 300 400 500: the third is the median, the fifth the 95th.
		Checks:  Durations{Count: 5, TotalMS: 1500, MedianMS: histMS(300), P95MS: histMS(500)},
		Waiting: Durations{Count: 2, TotalMS: 500},
		Steps: []StepReport{
			{Name: "unit", Ran: Durations{Count: 5, TotalMS: 1500, MedianMS: histMS(300), P95MS: histMS(500)}, Failures: 2, LastFailure: &lastFail},
			{Name: "lint", Ran: Durations{Count: 1, TotalMS: 100}, NotRun: 2},
		},
		Repeats: Repeats{Runs: 2, WallMS: 1200, After: map[HistoryResult]int{HistoryFail: 1, HistoryEnvironment: 1}},
	}
	if got := ReportHistory(entries); !reflect.DeepEqual(got, want) {
		t.Errorf("got  %+v\nwant %+v", got, want)
	}
	if entries[0].At != histDay(3) {
		t.Error("the caller's entries were reordered")
	}
}

func TestReportHistory_Empty(t *testing.T) {
	if rep := ReportHistory(nil); rep.Runs != 0 || rep.From != nil || rep.Checks.MedianMS != nil {
		t.Errorf("%+v", rep)
	}
}

func TestHistorySteps_BoundsNames(t *testing.T) {
	steps := HistorySteps(&RunTimings{Steps: []StepTiming{{Step: StepName(strings.Repeat("ü", 200)), Status: TimingNotRun}}})
	if len(steps) != 1 || steps[0].Name != strings.Repeat("ü", 64) || steps[0].MS != nil {
		t.Errorf("%+v", steps)
	}
}
