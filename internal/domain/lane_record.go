package domain

import (
	"fmt"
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

// LaneResults is that note: the newest run of each lane.
type LaneResults struct {
	Schema string               `json:"schema"`
	Runs   map[string]RunRecord `json:"runs"`
}

// IsLane reports whether name is a lane warden can be asked to run.
func IsLane(name string) bool { return name == LaneSchedule || name == LaneRelease }

// LaneNotesRef is the notes ref of a platform's lane results.
func LaneNotesRef(platform string) (string, error) {
	if !platformRe.MatchString(platform) {
		return "", fmt.Errorf("%q is not an os/arch platform", platform)
	}
	return "refs/notes/warden-lane/" + strings.ReplaceAll(platform, "/", "-"), nil
}
