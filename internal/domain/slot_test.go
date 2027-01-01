package domain

import (
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestSlotSplit(t *testing.T) {
	light := func(names ...StepName) map[StepName]bool {
		m := map[StepName]bool{}
		for _, n := range names {
			m[n] = true
		}
		return m
	}
	for name, tc := range map[string]struct {
		policy      ResolvedPolicy
		first, rest []StepName
		held        string // "step: part of the reason", "" for none
	}{
		"none declared": {ResolvedPolicy{Steps: []StepName{"test", "lint"}}, nil, []StepName{"test", "lint"}, ""},
		"a light check goes ahead of a heavy one": {
			ResolvedPolicy{Steps: []StepName{"test", "lint"}, LightSteps: light("lint")},
			[]StepName{"lint"}, []StepName{"test"}, ""},
		"the order within each half stays": {
			ResolvedPolicy{Steps: []StepName{"credentials", "rebase", "lint", "security-scan", "test"}, LightSteps: light("security-scan", "lint", "rebase", "credentials")},
			[]StepName{"credentials", "rebase", "lint", "security-scan"}, []StepName{"test"}, ""},
		"a step with auto-fix": {
			ResolvedPolicy{Steps: []StepName{"lint", "test"}, LightSteps: light("lint"), AutoFix: map[StepName]int{"lint": 1}},
			nil, []StepName{"lint", "test"}, "lint: change files"},
		"a step declared to write": {
			ResolvedPolicy{Steps: []StepName{"gen", "test"}, LightSteps: light("gen"), WriteSteps: light("gen")},
			nil, []StepName{"gen", "test"}, "gen: change files"},
		"an agent step": {
			ResolvedPolicy{Steps: []StepName{"review", "test"}, LightSteps: light("review")},
			nil, []StepName{"review", "test"}, "review: change files"},
		"after a heavy step that changes files": {
			ResolvedPolicy{Steps: []StepName{"gen", "lint"}, LightSteps: light("lint"), WriteSteps: light("gen")},
			nil, []StepName{"gen", "lint"}, "lint: after gen"},
		"after a rebase that is not light": {
			ResolvedPolicy{Steps: []StepName{"rebase", "lint", "test"}, LightSteps: light("lint")},
			nil, []StepName{"rebase", "lint", "test"}, "lint: after rebase"},
		"a light check before the rebase still goes first": {
			ResolvedPolicy{Steps: []StepName{"credentials", "rebase", "test"}, LightSteps: light("credentials")},
			[]StepName{"credentials"}, []StepName{"rebase", "test"}, ""},
		"a rebase never moves ahead of a step": {
			ResolvedPolicy{Steps: []StepName{"test", "rebase"}, LightSteps: light("rebase")},
			nil, []StepName{"test", "rebase"}, "rebase: after test"},
	} {
		t.Run(name, func(t *testing.T) {
			first, rest, held := tc.policy.SlotSplit()
			if !slices.Equal(first, tc.first) || !reflect.DeepEqual(rest, tc.rest) {
				t.Errorf("first %v rest %v, want %v and %v", first, rest, tc.first, tc.rest)
			}
			switch step, why, _ := strings.Cut(tc.held, ": "); {
			case tc.held == "" && len(held) != 0:
				t.Errorf("held %+v", held)
			case tc.held != "" && (len(held) != 1 || string(held[0].Step) != step || !strings.Contains(held[0].Why, why)):
				t.Errorf("held %+v, want %s because %q", held, step, why)
			}
		})
	}
}

func TestLightSteps_ConfigRules(t *testing.T) {
	if err := (Config{LightSteps: []string{"../x"}}).Validate(); err == nil || !strings.Contains(err.Error(), "light_steps") {
		t.Errorf("an unsafe name: %v", err)
	}
	base := Config{LightSteps: []string{"lint"}}
	if got := (Config{}).OverlayOnto(base).LightSteps; !slices.Equal(got, []string{"lint"}) {
		t.Errorf("inherited %v", got)
	}
	// It takes steps out of the queue, so the repository's own list replaces
	// the base's, and an empty one takes the base's away.
	if got := (Config{LightSteps: []string{}}).OverlayOnto(base).LightSteps; len(got) != 0 {
		t.Errorf("an empty list left %v", got)
	}
}
