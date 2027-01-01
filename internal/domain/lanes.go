package domain

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
)

// The keys of steps: beyond the two git hooks (ADR 0025). Warden does not
// start these runs itself: the repository's scheduler and release job do.
const (
	LaneSchedule = "schedule"
	LaneRelease  = "release"
)

// ElsewhereStep is a check that runs at another time than this push.
type ElsewhereStep struct {
	Step StepName
	// When lists the lanes that name it: LaneSchedule, LaneRelease.
	When []string
	// Platform is the one platform its result counts on, or "".
	Platform string `json:",omitempty"`
}

// DescribeElsewhere renders the checks a push did not run, each with when it
// runs instead and, where declared, the platform it counts on.
func DescribeElsewhere(steps []ElsewhereStep) string {
	when := map[string]string{LaneSchedule: "on a schedule", LaneRelease: "before a release"}
	out := make([]string, len(steps))
	for i, e := range steps {
		lanes := make([]string, len(e.When))
		for j, l := range e.When {
			lanes[j] = when[l]
		}
		detail := strings.Join(lanes, " and ")
		if e.Platform != "" {
			detail += ", counts on " + e.Platform
		}
		out[i] = fmt.Sprintf("%s (%s)", e.Step, detail)
	}
	return strings.Join(out, "; ")
}

var platformRe = regexp.MustCompile(`^[a-z0-9]+/[a-z0-9_]+$`)

// validatePlatforms checks platforms: (ADR 0025). Only a command step can be
// held to a platform. rebase and credentials are warden's own, and an advisory
// step never stops the push, while a step on the wrong platform does.
func (c Config) validatePlatforms() error {
	for _, n := range slices.Sorted(maps.Keys(c.Platforms)) {
		switch s := StepName(n); {
		case !s.Valid():
			return fmt.Errorf("invalid step name %q in platforms", n)
		case !platformRe.MatchString(c.Platforms[n]):
			return fmt.Errorf("invalid platforms.%s %q: expected one os/arch, e.g. linux/amd64", n, c.Platforms[n])
		case s == StepRebase || s == StepCredentials:
			return fmt.Errorf("platforms: %s is warden's own step, not a command, so it has no platform", n)
		case slices.Contains(c.Advisory, n):
			return fmt.Errorf("platforms: %s is advisory; a step on another platform stops the gate, so it cannot be both", n)
		case strings.TrimSpace(c.Commands[n]) == "":
			return fmt.Errorf("platforms: %s has no command; set commands.%s", n, n)
		}
	}
	return nil
}

// UnlistedLaneSteps are the steps ref lists for a release or a schedule that
// own no longer lists there, each with the lanes it left: removed, or moved
// elsewhere. Release first, in ref's order.
func UnlistedLaneSteps(ref, own Config) []ElsewhereStep {
	var out []ElsewhereStep
	at := map[StepName]int{}
	for _, lane := range []string{LaneRelease, LaneSchedule} {
		for _, step := range ref.Steps[lane] {
			if slices.Contains(own.Steps[lane], step) {
				continue
			}
			i, ok := at[step]
			if !ok {
				i, at[step] = len(out), len(out)
				out = append(out, ElsewhereStep{Step: step})
			}
			out[i].When = append(out[i].When, lane)
		}
	}
	return out
}
