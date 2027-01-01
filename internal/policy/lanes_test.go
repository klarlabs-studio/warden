package policy

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"go.klarlabs.de/warden/internal/domain"
)

func lanesConfig() domain.Config {
	return domain.Config{
		Commands: map[string]string{"unit": "true", "unit-amd64": "true", "fuzz": "true"},
		Steps: map[string][]domain.StepName{
			"pre_push": {"unit"},
			"schedule": {"unit-amd64", "fuzz", "unit"},
			"release":  {"unit-amd64"},
		},
		Platforms: map[string]string{"unit-amd64": "linux/amd64"},
	}
}

func TestResolve_NamesTheChecksAPushDoesNotRun(t *testing.T) {
	got := Resolve(lanesConfig(), Input{Hook: domain.PrePush}).Elsewhere
	want := []domain.ElsewhereStep{
		{Step: "unit-amd64", When: []string{"schedule", "release"}, Platform: "linux/amd64"},
		{Step: "fuzz", When: []string{"schedule"}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Elsewhere = %+v, want %+v", got, want)
	}
	if got := Resolve(lanesConfig(), Input{Hook: domain.PreCommit}).Elsewhere; got != nil {
		t.Errorf("at a commit: %+v", got)
	}
}

// A rule that adds a scheduled step to this push runs it here.
func TestResolve_AStepARuleAddsIsNotElsewhere(t *testing.T) {
	cfg := lanesConfig()
	cfg.Rules = []domain.Rule{{Then: domain.Then{Steps: map[string]domain.StepEdit{"pre_push": {Add: []domain.StepName{"fuzz"}}}}}}
	for _, e := range Resolve(cfg, Input{Hook: domain.PrePush}).Elsewhere {
		if e.Step == "fuzz" {
			t.Errorf("fuzz runs at this push and is named as not run here: %+v", e)
		}
	}
}

// A repository with one platform and no other lane writes nothing and
// notices nothing: neither the policy nor the config encoding changes.
func TestResolve_NothingDeclaredChangesNothing(t *testing.T) {
	cfg := domain.Config{Commands: map[string]string{"unit": "true"}, Steps: map[string][]domain.StepName{"pre_push": {"unit"}}}
	for name, v := range map[string]any{"config": cfg, "policy": Resolve(cfg, Input{Hook: domain.PrePush})} {
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		for _, key := range []string{"Platforms", "Elsewhere"} {
			if strings.Contains(string(raw), key) {
				t.Errorf("%s encodes %s without one being declared", name, key)
			}
		}
	}
}
