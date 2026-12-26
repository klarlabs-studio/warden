package domain

import (
	"cmp"
	"maps"
	"math"
	"slices"
	"time"
)

// HistorySchema names the line warden keeps per gate run on this machine
// (#562, ADR 0022).
const HistorySchema = "warden.history/v1"

// HistoryResult says how a run ended.
type HistoryResult string

const (
	HistoryPass HistoryResult = "pass"
	// HistoryReused: no step ran, because this machine had passed the same
	// push before (ADR 0016).
	HistoryReused HistoryResult = "reused"
	// HistoryFail: the gate rejected the change, or nobody approved it.
	HistoryFail HistoryResult = "fail"
	// HistoryEnvironment: the machine stopped the run, not the change.
	HistoryEnvironment HistoryResult = "environment"
	HistoryInterrupted HistoryResult = "interrupted"
	// HistoryError: the run ended without a verdict for any other reason.
	HistoryError HistoryResult = "error"
)

// HistoryEntry is one gate run. It holds times, results and the names of the
// steps, and nothing a step printed, a file is called or a person typed. It is
// a local measurement that a step can change, and never evidence.
type HistoryEntry struct {
	Schema string    `json:"schema"`
	Run    string    `json:"run,omitempty"`
	At     time.Time `json:"at"`
	Hook   Hook      `json:"hook"`
	// Tree is the content the run was started on, to recognize it again.
	Tree         string        `json:"tree,omitempty"`
	Result       HistoryResult `json:"result"`
	WallMS       int64         `json:"wall_ms"`
	QueuedMS     *int64        `json:"queued_ms,omitempty"`
	ValidationMS *int64        `json:"validation_ms,omitempty"`
	Steps        []HistoryStep `json:"steps,omitempty"`
	Warden       string        `json:"warden,omitempty"`
}

// HistoryStep is one step of a run. MS is absent for a step the run never
// reached.
type HistoryStep struct {
	Name    string       `json:"name"`
	Status  TimingStatus `json:"status"`
	Outcome StepOutcome  `json:"outcome,omitempty"`
	MS      *int64       `json:"ms,omitempty"`
}

// maxHistoryName bounds a step's name, the only words in an entry that come
// from the repository.
const maxHistoryName = 64

// HistorySteps are a run's timings as an entry keeps them.
func HistorySteps(tm *RunTimings) []HistoryStep {
	if tm == nil {
		return nil
	}
	steps := make([]HistoryStep, 0, len(tm.Steps))
	for _, s := range tm.Steps {
		name := []rune(string(s.Step))
		steps = append(steps, HistoryStep{
			Name: string(name[:min(len(name), maxHistoryName)]), Status: s.Status, Outcome: s.Outcome, MS: s.DurationMS,
		})
	}
	return steps
}

// executed reports whether the step did its work, so that its time says how
// long the work takes. A cached or skipped step's time does not.
func (s HistoryStep) executed() bool {
	switch s.Outcome {
	case StepCached, StepPredicted, StepSkipped:
		return false
	}
	return s.MS != nil
}

func (s HistoryStep) failed() bool {
	return s.Status == TimingFail || s.Status == TimingTimedOut || s.Status == TimingError
}

// Durations summarizes measured times.
type Durations struct {
	Count   int   `json:"count"`
	TotalMS int64 `json:"total_ms"`
	// MedianMS and P95MS are absent below minDurations values, where they
	// would say more than was measured.
	MedianMS *int64 `json:"median_ms,omitempty"`
	P95MS    *int64 `json:"p95_ms,omitempty"`
}

const minDurations = 5

// summarize uses the nearest-rank percentile: always a value that was measured.
func summarize(ms []int64) Durations {
	d := Durations{Count: len(ms)}
	for _, v := range ms {
		d.TotalMS += v
	}
	if len(ms) >= minDurations {
		sorted := slices.Sorted(slices.Values(ms))
		rank := func(p float64) *int64 { return &sorted[int(math.Ceil(p*float64(len(sorted))))-1] }
		d.MedianMS, d.P95MS = rank(0.5), rank(0.95)
	}
	return d
}

// HistoryReport is what a clone's history says about where the time goes.
type HistoryReport struct {
	Schema  string                `json:"schema"`
	Runs    int                   `json:"runs"`
	From    *time.Time            `json:"from,omitempty"`
	To      *time.Time            `json:"to,omitempty"`
	Results map[HistoryResult]int `json:"results"`
	// Checks is the time the steps took per run, Waiting the time in front of
	// them, behind the user's gate prefix.
	Checks  Durations    `json:"checks"`
	Waiting Durations    `json:"waiting"`
	Steps   []StepReport `json:"steps"`
	Repeats Repeats      `json:"repeats"`
	// Unread counts lines that were not understood.
	Unread int `json:"unread_lines,omitempty"`
}

// HistoryReportSchema names the document `warden report --json` prints.
const HistoryReportSchema = "warden.history-report/v1"

// StepReport is one step over all runs.
type StepReport struct {
	Name string    `json:"name"`
	Ran  Durations `json:"ran"`
	// NotRun counts passes without work: cached, predicted or skipped.
	NotRun      int        `json:"not_run"`
	Failures    int        `json:"failures"`
	LastFailure *time.Time `json:"last_failure,omitempty"`
}

// Repeats are runs that checked content the same gate had checked before. A
// run that reused a passed gate checked nothing and is no repeat.
type Repeats struct {
	Runs   int   `json:"runs"`
	WallMS int64 `json:"wall_ms"`
	// After counts them by how the run before ended.
	After map[HistoryResult]int `json:"after"`
}

// ReportHistory summarizes entries.
func ReportHistory(entries []HistoryEntry) HistoryReport {
	entries = slices.Clone(entries)
	slices.SortStableFunc(entries, func(a, b HistoryEntry) int { return a.At.Compare(b.At) })
	rep := HistoryReport{
		Schema: HistoryReportSchema, Runs: len(entries),
		Results: map[HistoryResult]int{}, Steps: []StepReport{}, Repeats: Repeats{After: map[HistoryResult]int{}},
	}
	if len(entries) > 0 {
		rep.From, rep.To = &entries[0].At, &entries[len(entries)-1].At
	}
	var checks, waiting []int64
	steps, ran := map[string]*StepReport{}, map[string][]int64{}
	type content struct {
		hook Hook
		tree string
	}
	last := map[content]HistoryResult{}
	for i := range entries {
		e := &entries[i]
		rep.Results[e.Result]++
		if e.ValidationMS != nil {
			checks = append(checks, *e.ValidationMS)
		}
		if e.QueuedMS != nil {
			waiting = append(waiting, *e.QueuedMS)
		}
		if key := (content{e.Hook, e.Tree}); e.Tree != "" && e.Result != HistoryReused {
			if before, seen := last[key]; seen {
				rep.Repeats.Runs++
				rep.Repeats.WallMS += e.WallMS
				rep.Repeats.After[before]++
			}
			last[key] = e.Result
		}
		for _, s := range e.Steps {
			r := steps[s.Name]
			if r == nil {
				r = &StepReport{Name: s.Name}
				steps[s.Name] = r
			}
			switch {
			case s.executed():
				ran[s.Name] = append(ran[s.Name], *s.MS)
			case s.MS != nil:
				r.NotRun++
			}
			if s.failed() {
				r.Failures++
				r.LastFailure = &e.At
			}
		}
	}
	rep.Checks, rep.Waiting = summarize(checks), summarize(waiting)
	for _, name := range slices.Sorted(maps.Keys(steps)) {
		steps[name].Ran = summarize(ran[name])
		rep.Steps = append(rep.Steps, *steps[name])
	}
	slices.SortStableFunc(rep.Steps, func(a, b StepReport) int { return cmp.Compare(b.Ran.TotalMS, a.Ran.TotalMS) })
	return rep
}
