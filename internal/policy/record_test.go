package policy

import (
	"slices"
	"testing"

	"go.klarlabs.de/warden/internal/domain"
)

// ForRecord rebuilds the policy a recorded run was gated under from what the
// record signs (its steps and agents) and the configuration at its tree, so
// its commit-scoped steps can be recomputed without trusting anyone's list.
func TestForRecord_CommitScopedFromSignedStepsAndAgents(t *testing.T) {
	cfg := domain.Config{
		Commands: map[string]string{
			"test":       "go test ./...",
			"commit-msg": "git log -1 --format=%s | grep -q feat",
			"lint":       "golangci-lint run",
			"review":     "go vet ./...",
		},
		CommitScoped: []string{"lint"},
	}
	cases := []struct {
		name   string
		steps  []domain.StepName
		agents map[domain.StepName]string
		want   []domain.StepName
	}{
		{"tree-only", []domain.StepName{"test"}, nil, nil},
		{"history-reading command", []domain.StepName{"test", "commit-msg"}, nil, []domain.StepName{"commit-msg"}},
		{"declared commit_scoped", []domain.StepName{"lint", "test"}, nil, []domain.StepName{"lint"}},
		{"rule-assigned agent, read from the record", []domain.StepName{"review"}, map[domain.StepName]string{"review": "claude"}, []domain.StepName{"review"}},
		{"built-ins", []domain.StepName{domain.StepRebase, domain.StepCredentials, "test"}, nil, []domain.StepName{domain.StepRebase, domain.StepCredentials}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := domain.CommitScopedSteps(ForRecord(cfg, tc.steps, tc.agents))
			if !slices.Equal(got, tc.want) {
				t.Errorf("commit-scoped = %v, want %v", got, tc.want)
			}
		})
	}
}

// The record's steps win over what the config would resolve today: the
// question is what THAT run did.
func TestForRecord_StepsComeFromTheRecord(t *testing.T) {
	cfg := domain.Config{Commands: map[string]string{"x": "./x.sh"}}
	p := ForRecord(cfg, []domain.StepName{"test"}, nil)
	if !slices.Equal(p.Steps, []domain.StepName{"test"}) {
		t.Errorf("Steps = %v", p.Steps)
	}
}
