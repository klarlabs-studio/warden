package domain

import (
	"fmt"
	"slices"
	"strings"
)

// LaneSchema names the note a platform's notes ref holds for a commit.
const LaneSchema = "warden.lane-results/v1"

// How a lane run ended. LaneBlocked is a run the machine, or a question only
// a person can answer, stopped: it says nothing against the commit, and it is
// not a pass.
const (
	LanePassed  = "passed"
	LaneFailed  = "failed"
	LaneBlocked = "blocked"
)

// LaneResults is that note: by lane, the runs of one machine platform that
// still stand (CurrentLaneRuns), newest first.
type LaneResults struct {
	Schema string                 `json:"schema"`
	Runs   map[string][]RunRecord `json:"runs"`
}

// Supersedes reports whether a, not b, is what a result stands at. Timestamps
// are RFC 3339 in UTC, so they compare as text; in the same second the run
// that did not pass stands.
func Supersedes(a, b RunRecord) bool {
	if a.Timestamp != b.Timestamp {
		return a.Timestamp > b.Timestamp
	}
	return a.LaneVerdict != LanePassed && b.LaneVerdict == LanePassed
}

// CurrentLaneRuns are the runs that hold the newest result of at least one
// step on a platform, newest first. A later run that left a step out takes
// nothing back from the earlier one that ran it. Of runs that name no step,
// the newest stands.
func CurrentLaneRuns(runs []RunRecord) []RunRecord {
	sorted := slices.Clone(runs)
	slices.SortStableFunc(sorted, func(a, b RunRecord) int {
		switch {
		case Supersedes(a, b):
			return -1
		case Supersedes(b, a):
			return 1
		}
		return 0
	})
	seen := map[string]bool{}
	var out []RunRecord
	for i := range sorted {
		stands := i == 0
		for step, platform := range sorted[i].StepPlatforms {
			if key := string(step) + " " + platform; !seen[key] {
				seen[key], stands = true, true
			}
		}
		if stands {
			out = append(out, sorted[i])
		}
	}
	return out
}

// IsLane reports whether name is a lane warden can be asked to run.
func IsLane(name string) bool { return name == LaneSchedule || name == LaneRelease }

// LaneNotesRef is the notes ref of a machine platform's lane results.
func LaneNotesRef(platform string) (string, error) {
	if !platformRe.MatchString(platform) {
		return "", fmt.Errorf("%q is not an os/arch platform", platform)
	}
	return "refs/notes/warden-lane/" + strings.ReplaceAll(platform, "/", "-"), nil
}
