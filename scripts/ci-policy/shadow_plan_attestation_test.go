package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

type workflowSteps struct {
	Jobs map[string]struct {
		Permissions map[string]string `yaml:"permissions"`
		Steps       []struct {
			ID   string            `yaml:"id"`
			Name string            `yaml:"name"`
			If   string            `yaml:"if"`
			Uses string            `yaml:"uses"`
			Run  string            `yaml:"run"`
			With map[string]string `yaml:"with"`
		} `yaml:"steps"`
	} `yaml:"jobs"`
}

func readWorkflowSteps(t *testing.T, name string) workflowSteps {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", ".github", "workflows", name))
	if err != nil {
		t.Fatal(err)
	}
	var wf workflowSteps
	if err := yaml.Unmarshal(data, &wf); err != nil {
		t.Fatal(err)
	}
	return wf
}

// TestShadowPlanArtifactIsAttested pins the producer side: the capture job
// attests the exact archive digest upload-artifact recorded, on every run that
// can obtain an OIDC token (fork pull requests cannot, and ci-shadow never
// measures them).
func TestShadowPlanArtifactIsAttested(t *testing.T) {
	job := readWorkflowSteps(t, "ci.yml").Jobs["shadow-plan"]
	if job.Permissions["id-token"] != "write" || job.Permissions["attestations"] != "write" || job.Permissions["contents"] != "read" {
		t.Fatalf("shadow-plan permissions = %v, want contents read, id-token and attestations write", job.Permissions)
	}
	upload, attest := -1, -1
	for i, s := range job.Steps {
		if strings.HasPrefix(s.Uses, "actions/upload-artifact@") {
			upload = i
			if s.ID != "upload" {
				t.Errorf("plan upload step id = %q, want upload", s.ID)
			}
		}
		if strings.HasPrefix(s.Uses, "actions/attest-build-provenance@") {
			attest = i
			if s.With["subject-digest"] != "sha256:${{ steps.upload.outputs.artifact-digest }}" {
				t.Errorf("attested subject-digest = %q, want the uploaded artifact's digest", s.With["subject-digest"])
			}
			if !strings.Contains(s.If, "github.event.pull_request.head.repo.full_name == github.repository") {
				t.Errorf("attest condition %q must cover same-repository pull requests", s.If)
			}
		}
	}
	if upload < 0 || attest < upload {
		t.Fatalf("attestation (step %d) must follow the plan upload (step %d)", attest, upload)
	}
}

// TestShadowVerifiesPlanBeforeReadingIt pins the consumer side: ci-shadow
// checks the archive's digest, its attestation and its members before the plan
// becomes measurement input, and uses no unverified extraction.
func TestShadowVerifiesPlanBeforeReadingIt(t *testing.T) {
	job := readWorkflowSteps(t, "ci-shadow.yml").Jobs["measure"]
	if job.Permissions["attestations"] != "read" {
		t.Errorf("measure needs attestations: read to verify the plan, got %v", job.Permissions)
	}
	var script string
	for _, s := range job.Steps {
		if s.ID == "original" {
			script = s.Run
		}
	}
	if script == "" {
		t.Fatal("no step with id original")
	}
	// The verifier must be the reviewed copy, never the candidate's.
	if !strings.Contains(script, `verifier="$GITHUB_WORKSPACE/trusted/.github/scripts/verify_plan_artifact.py"`) {
		t.Error("the plan verifier must come from the trusted checkout")
	}
	order := []string{
		`python3 "$verifier" select`,
		"/actions/artifacts/$id/zip",
		"gh attestation verify",
		"--signer-workflow \"$REPOSITORY/.github/workflows/ci.yml\"",
		`python3 "$verifier" extract`,
		"cp \"$RUNNER_TEMP/warden-shadow/original/plan.json\"",
	}
	last := -1
	for _, want := range order {
		i := strings.Index(script, want)
		if i < 0 {
			t.Fatalf("original step lacks %q", want)
		}
		if i < last {
			t.Errorf("%q runs before an earlier check", want)
		}
		last = i
	}
	if strings.Contains(script, "gh run download") {
		t.Error("the plan must be fetched as the attested archive, not extracted unverified by gh run download")
	}
}
