package domain

import (
	"fmt"
	"strings"
)

// LaneSchema names the note a platform's notes ref holds for a commit.
const LaneSchema = "warden.lane-results/v1"

// LaneResults is that note: the newest passed run of each lane.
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
