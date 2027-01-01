package domain

import (
	"slices"
	"strings"
	"testing"
)

func TestDescribeElsewhere(t *testing.T) {
	got := DescribeElsewhere([]ElsewhereStep{
		{Step: "test-amd64", When: []string{LaneSchedule, LaneRelease}, Platform: "linux/amd64"},
		{Step: "fuzz", When: []string{LaneSchedule}},
	})
	want := "test-amd64 (on a schedule and before a release, counts on linux/amd64); fuzz (on a schedule)"
	if got != want {
		t.Errorf("DescribeElsewhere = %q, want %q", got, want)
	}
	if got := DescribeElsewhere(nil); got != "" {
		t.Errorf("nothing elsewhere reads %q", got)
	}
}

func TestValidate_Platforms(t *testing.T) {
	for name, tc := range map[string]struct {
		platforms map[string]string
		want      string // part of the error; "" means valid
	}{
		"a command step":    {map[string]string{"unit": "linux/amd64"}, ""},
		"any os and arch":   {map[string]string{"unit": "freebsd/riscv64"}, ""},
		"no architecture":   {map[string]string{"unit": "linux"}, "os/arch"},
		"empty":             {map[string]string{"unit": ""}, "os/arch"},
		"a variant":         {map[string]string{"unit": "linux/arm/v7"}, "os/arch"},
		"no such command":   {map[string]string{"untt": "linux/amd64"}, "commands.untt"},
		"an unsafe name":    {map[string]string{"../x": "linux/amd64"}, "invalid step name"},
		"warden's own step": {map[string]string{"credentials": "linux/amd64"}, "warden's own step"},
		"nothing declared":  {nil, ""},
	} {
		t.Run(name, func(t *testing.T) {
			err := Config{Commands: map[string]string{"unit": "true"}, Platforms: tc.platforms}.Validate()
			switch {
			case tc.want == "" && err != nil:
				t.Errorf("refused: %v", err)
			case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
				t.Errorf("error = %v, want one naming %q", err, tc.want)
			}
		})
	}
}

// An advisory step never stops the push; a step on another platform does.
func TestValidate_PlatformsRefusesAnAdvisoryStep(t *testing.T) {
	err := Config{Commands: map[string]string{"unit": "true"}, Advisory: []string{"unit"}, Platforms: map[string]string{"unit": "linux/amd64"}}.Validate()
	if err == nil || !strings.Contains(err.Error(), "advisory") {
		t.Errorf("error = %v", err)
	}
}

// A re-checked note takes a step from its original with the platform it has
// there.
func TestCompareToReference_CarriedStepsKeepTheirPlatform(t *testing.T) {
	ref := ResolvedPolicy{Steps: []StepName{"unit"}, Commands: map[string]string{"unit": "true"}, Platforms: map[StepName]string{"unit": "linux/amd64"}}
	for platform, missing := range map[string]bool{"linux/amd64": false, "linux/arm64": true} {
		original := RunRecord{StepsRun: []StepName{"unit"}, StepPlatforms: map[StepName]string{"unit": platform}}
		got := CompareToReference(ref, RunRecord{CarriedOriginal: &original}, "unit")
		if slices.Contains(got.Missing, "unit") != missing || slices.Contains(got.ListedOnOtherPlatform, "unit") != missing {
			t.Errorf("carried from %s: missing %v, other platform %v", platform, got.Missing, got.ListedOnOtherPlatform)
		}
	}
}

func TestOverlayOnto_Platforms(t *testing.T) {
	base := Config{Platforms: map[string]string{"unit": "linux/amd64", "e2e": "linux/amd64"}}
	got := Config{Platforms: map[string]string{"unit": "linux/arm64"}}.OverlayOnto(base)
	if got.Platforms["unit"] != "linux/arm64" || got.Platforms["e2e"] != "linux/amd64" {
		t.Errorf("platforms = %v: per key, the child wins", got.Platforms)
	}
}

// Moving a step to another platform, or no longer saying which one it ran on,
// is judged like dropping it: the reference decides.
func TestCompareToReference_AStepOnAnotherPlatform(t *testing.T) {
	ref := ResolvedPolicy{Steps: []StepName{"unit"}, Commands: map[string]string{"unit": "true"}, Platforms: map[StepName]string{"unit": "linux/amd64"}}
	for name, tc := range map[string]struct {
		platforms map[StepName]string
		missing   bool
	}{
		"the reference's platform": {map[StepName]string{"unit": "linux/amd64"}, false},
		"another platform":         {map[StepName]string{"unit": "linux/arm64"}, true},
		"no platform recorded":     {nil, true},
	} {
		t.Run(name, func(t *testing.T) {
			got := CompareToReference(ref, RunRecord{StepsRun: []StepName{"unit"}, StepPlatforms: tc.platforms})
			if slices.Contains(got.Missing, "unit") != tc.missing || slices.Contains(got.ListedOnOtherPlatform, "unit") != tc.missing {
				t.Errorf("missing %v, other platform %v, want %v", got.Missing, got.ListedOnOtherPlatform, tc.missing)
			}
		})
	}
	// A reference that declares no platform asks for none.
	ref.Platforms = nil
	if got := CompareToReference(ref, RunRecord{StepsRun: []StepName{"unit"}}); len(got.Missing) != 0 {
		t.Errorf("missing %v without a declared platform", got.Missing)
	}
}

func TestRun_StepPlatforms(t *testing.T) {
	run := NewRun("r", PrePush, ResolvedPolicy{Steps: []StepName{"unit", "lint"}}, "main")
	for _, res := range []StepResult{{Step: "unit", Status: StepPass, Platform: "linux/amd64"}, {Step: "lint", Status: StepPass}} {
		if err := run.RecordStep(res); err != nil {
			t.Fatal(err)
		}
	}
	got := run.StepPlatforms()
	if len(got) != 1 || got["unit"] != "linux/amd64" {
		t.Errorf("StepPlatforms = %v", got)
	}
}

func TestCacheable_NotAStepWithAPlatform(t *testing.T) {
	p := ResolvedPolicy{Cache: map[StepName][]string{"unit": {"**"}}}
	if !p.Cacheable("unit") {
		t.Fatal("the fixture step is not cacheable at all")
	}
	p.Platforms = map[StepName]string{"unit": "linux/amd64"}
	if p.Cacheable("unit") {
		t.Error("a cached pass may come from another platform")
	}
}
