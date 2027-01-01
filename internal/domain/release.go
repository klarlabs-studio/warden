package domain

import (
	"maps"
	"slices"
	"time"
)

// ReleaseStep is how one step of steps.release stands for a commit on one
// platform.
type ReleaseStep struct {
	Step     StepName `json:"step"`
	Platform string   `json:"platform,omitempty"`
	Met      bool     `json:"met"`
	Why      string   `json:"why,omitempty"`
	At       string   `json:"at,omitempty"` // when the run that counts was recorded
}

// ReleaseQuestion is what JudgeRelease judges the results against.
type ReleaseQuestion struct {
	Commit string
	// Steps are steps.release, and Platforms the declared platforms, both as
	// the configuration committed at Commit has them.
	Steps     []StepName
	Platforms map[string]string
	// Trusted reports whether a record is signed by a pinned key.
	Trusted func(*RunRecord) bool
	// MaxAge is how old a run may be at Now; zero is any age.
	MaxAge time.Duration
	Now    time.Time
}

// JudgeRelease judges the release steps of a commit by the release run each
// platform holds for it (ADR 0025). A step with a declared platform needs a
// pass there. Any other step needs a pass somewhere, and no platform may hold
// a run of it that did not pass.
func JudgeRelease(q ReleaseQuestion, runs map[string]RunRecord) []ReleaseStep {
	var out []ReleaseStep
	for _, step := range q.Steps {
		want := q.Platforms[string(step)]
		found := false
		for _, platform := range slices.Sorted(maps.Keys(runs)) {
			rec := runs[platform]
			if (want != "" && platform != want) || rec.StepPlatforms[step] != platform {
				continue
			}
			found = true
			why := q.unmet(step, &rec)
			out = append(out, ReleaseStep{Step: step, Platform: platform, Met: why == "", Why: why, At: rec.Timestamp})
		}
		if !found {
			why := "no release run of this commit has it"
			if want != "" {
				why = "no release run on " + want + " of this commit has it"
			}
			out = append(out, ReleaseStep{Step: step, Platform: want, Why: why})
		}
	}
	return out
}

// unmet is why rec is no pass of step for the commit, "" when it is one.
func (q ReleaseQuestion) unmet(step StepName, rec *RunRecord) string {
	switch {
	case rec.Lane != LaneRelease || rec.LaneCommit != q.Commit || rec.CommitSHA != "":
		return "not a release run of this commit"
	case !rec.VerifySignature() || !q.Trusted(rec):
		return "not signed by a trusted key"
	case !rec.VerifyChain():
		return "the evidence of its run does not hold together"
	case rec.LaneVerdict != LanePassed:
		return rec.LaneVerdict + " in its last run"
	case !slices.Contains(rec.StepsRun, step) || rec.StepOutcomes[step].Outcome != StepExecuted:
		return "skipped or not run"
	}
	if q.MaxAge > 0 {
		at, err := time.Parse(time.RFC3339, rec.Timestamp)
		if err != nil || q.Now.Sub(at) > q.MaxAge {
			return "older than " + q.MaxAge.String()
		}
	}
	return ""
}
