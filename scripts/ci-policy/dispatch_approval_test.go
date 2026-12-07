package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// workflowJobs is the part of a workflow the approval policy reads.
type workflowJobs struct {
	Jobs map[string]struct {
		Environment any    `yaml:"environment"`
		Needs       any    `yaml:"needs"`
		If          string `yaml:"if"`
		Uses        string `yaml:"uses"`
	} `yaml:"jobs"`
}

func readWorkflowJobs(t *testing.T, name string) workflowJobs {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", ".github", "workflows", name))
	if err != nil {
		t.Fatal(err)
	}
	var wf workflowJobs
	if err := yaml.Unmarshal(data, &wf); err != nil {
		t.Fatal(err)
	}
	return wf
}

func needsList(needs any) []string {
	switch v := needs.(type) {
	case string:
		return []string{v}
	case []any:
		out := make([]string, 0, len(v))
		for _, n := range v {
			if s, ok := n.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

// TestPrivilegedDispatchRequiresEnvironmentApproval pins the jobs that hold
// publishing credentials or write access to a protected GitHub environment.
// The environment's required reviewers are the approval; its deployment-ref
// policy and environment-scoped secrets are what stop a dispatch of a modified
// workflow from another branch reaching the credentials. A job outside the
// environment would read repository secrets with no approval at all.
func TestPrivilegedDispatchRequiresEnvironmentApproval(t *testing.T) {
	for _, tc := range []struct {
		workflow, job, environment string
	}{
		{"release.yml", "goreleaser", "release"},
		{"release.yml", "npm", "release"},
		{"release.yml", "major-tag", "release"},
		{"tap-credential-check.yml", "check", "release"},
		{"linux-test-image.yml", "publish", "test-image"},
	} {
		t.Run(tc.workflow+"/"+tc.job, func(t *testing.T) {
			wf := readWorkflowJobs(t, tc.workflow)
			job, ok := wf.Jobs[tc.job]
			if !ok {
				t.Fatalf("job %q not found", tc.job)
			}
			if job.Environment != tc.environment {
				t.Errorf("environment = %v, want %q", job.Environment, tc.environment)
			}
		})
	}
	// No job may be added to these workflows outside the environment.
	for _, name := range []string{"release.yml", "tap-credential-check.yml", "linux-test-image.yml"} {
		for jobName, job := range readWorkflowJobs(t, name).Jobs {
			if job.Environment == nil {
				t.Errorf("%s: job %q runs outside a protected environment", name, jobName)
			}
		}
	}
}

// TestNoxRemediateDispatchWaitsForApproval covers the one privileged workflow
// whose work runs in a reusable-workflow call: such a job cannot name an
// environment, so a dispatch-only approval job gates it instead. The weekly
// schedule skips the approval job and must still run.
func TestNoxRemediateDispatchWaitsForApproval(t *testing.T) {
	wf := readWorkflowJobs(t, "nox-remediate.yml")
	approve, ok := wf.Jobs["approve"]
	if !ok {
		t.Fatal("nox-remediate has no approval job")
	}
	if approve.Environment != "remediation" {
		t.Errorf("approve environment = %v, want remediation", approve.Environment)
	}
	if strings.TrimSpace(approve.If) != "github.event_name == 'workflow_dispatch'" {
		t.Errorf("approve must run exactly for manual dispatch, got if: %q", approve.If)
	}
	remediate := wf.Jobs["remediate"]
	if got := needsList(remediate.Needs); len(got) != 1 || got[0] != "approve" {
		t.Errorf("remediate needs = %v, want [approve]", got)
	}
	// A rejected approval fails the approval job; only success (dispatch,
	// approved) or skipped (schedule) may let the remediation run.
	for _, want := range []string{"!cancelled()", "needs.approve.result == 'success'", "needs.approve.result == 'skipped'"} {
		if !strings.Contains(remediate.If, want) {
			t.Errorf("remediate if %q lacks %q", remediate.If, want)
		}
	}
	if strings.Contains(remediate.If, "failure") || strings.Contains(remediate.If, "always()") {
		t.Errorf("remediate if %q could run after a rejected approval", remediate.If)
	}
	// The cleanup sits downstream of the skipped approval job on scheduled
	// runs; the default success() would skip it there.
	cleanup := wf.Jobs["close-superseded"]
	if !strings.Contains(cleanup.If, "!cancelled()") || !strings.Contains(cleanup.If, "needs.remediate.result == 'success'") {
		t.Errorf("close-superseded if %q must run exactly when remediate succeeded", cleanup.If)
	}
}
