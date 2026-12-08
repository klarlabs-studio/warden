package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

const (
	contractPrefix = "${{ needs.test-modules.outputs.container == 'true' && '"
	contractSuffix = "' || '' }}"
)

// ContractFromCallerInput returns the JSON contract inside the caller's
// test-container-contract expression, which passes it only when the pinned
// image can build the commit and passes nothing (host tests) otherwise.
func ContractFromCallerInput(expr string) (string, error) {
	expr = strings.TrimSpace(expr)
	if !strings.HasPrefix(expr, contractPrefix) || !strings.HasSuffix(expr, contractSuffix) {
		return "", fmt.Errorf("test-container-contract must be gated on test-modules, got %q", expr)
	}
	return strings.TrimSuffix(strings.TrimPrefix(expr, contractPrefix), contractSuffix), nil
}

// TestCallerRunsHostTestsWhenTheImageCannotBuildTheCommit pins the module
// gate: a job compares the candidate's modules with the image's source commit,
// and the caller hands the shared workflow the container contract only when
// they match. Otherwise it passes no contract and no reuse SHA, which the
// shared workflow runs as its ordinary host tests.
func TestCallerRunsHostTestsWhenTheImageCannotBuildTheCommit(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", ".github", "workflows", "ci.yml"))
	if err != nil {
		t.Fatal(err)
	}
	var wf struct {
		Jobs map[string]struct {
			Needs       []string          `yaml:"needs"`
			If          string            `yaml:"if"`
			Permissions map[string]string `yaml:"permissions"`
			Outputs     map[string]string `yaml:"outputs"`
			With        map[string]any    `yaml:"with"`
			Steps       []struct {
				ID   string            `yaml:"id"`
				Uses string            `yaml:"uses"`
				Run  string            `yaml:"run"`
				Env  map[string]string `yaml:"env"`
				With map[string]any    `yaml:"with"`
			} `yaml:"steps"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal(data, &wf); err != nil {
		t.Fatal(err)
	}
	modules, ok := wf.Jobs["test-modules"]
	if !ok {
		t.Fatal("no test-modules job")
	}
	if len(modules.Permissions) != 1 || modules.Permissions["contents"] != "read" {
		t.Errorf("test-modules permissions = %v, want contents: read only", modules.Permissions)
	}
	if modules.Outputs["container"] != "${{ steps.match.outputs.container }}" {
		t.Errorf("test-modules container output = %q", modules.Outputs["container"])
	}
	var image, script string
	for _, s := range modules.Steps {
		if strings.HasPrefix(s.Uses, "actions/checkout@") {
			if s.With["ref"] != "${{ github.event.pull_request.head.sha || github.sha }}" || s.With["persist-credentials"] != false {
				t.Errorf("test-modules must read the candidate commit without credentials, got %v", s.With)
			}
		}
		if s.ID == "match" {
			image, script = s.Env["IMAGE"], s.Run
		}
	}
	for _, want := range []string{"image_modules.py", "--repo .", "--receipt .github/warden/linux-test/profiles/amd64/publication.json", `--image "$IMAGE"`} {
		if !strings.Contains(script, want) {
			t.Errorf("match step lacks %q", want)
		}
	}
	// The script writes to the GITHUB_OUTPUT the runner set; no path from the
	// command line reaches its output file.
	if strings.Contains(script, "--github-output") || strings.Contains(script, "GITHUB_OUTPUT") {
		t.Errorf("match step must leave the output path to the runner, got %q", script)
	}

	caller := wf.Jobs["ci"]
	found := false
	for _, n := range caller.Needs {
		found = found || n == "test-modules"
	}
	if !found || caller.If != "${{ !cancelled() }}" {
		t.Errorf("ci must need test-modules and still run when it fails (needs %v, if %q)", caller.Needs, caller.If)
	}
	raw, err := ContractFromCallerInput(fmt.Sprint(caller.With["test-container-contract"]))
	if err != nil {
		t.Fatal(err)
	}
	var contract map[string]string
	if err := json.Unmarshal([]byte(raw), &contract); err != nil {
		t.Fatal(err)
	}
	if image == "" || contract["image"] != image {
		t.Errorf("test-modules compares image %q, but the contract runs %q", image, contract["image"])
	}
}

// TestImageWorkflowsExerciseTheImageOnATreeItCanBuild pins the same gate in
// the two workflows that run the pinned image directly. When the candidate's
// modules differ, the image cannot build it offline, so they exercise the
// verified image on its own source tree instead, and say so; every check of
// the image itself still runs. The decision is a step output read through
// steps.modules.outputs, never a file path the workflow chooses.
func TestImageWorkflowsExerciseTheImageOnATreeItCanBuild(t *testing.T) {
	for _, tc := range []struct {
		workflow string
		want     []string
	}{
		{"linux-test-contract.yml", []string{
			"id: modules",
			"image_modules.py",
			`--receipt ".github/warden/linux-test/profiles/$ARCH/publication.json"`,
			`--image "$IMAGE"`,
			"CONTAINER: ${{ steps.modules.outputs.container }}",
			"git checkout --detach",
			"::notice",
		}},
		{"native-container-reuse.yml", []string{
			"id: modules",
			"image_modules.py",
			"--repo source",
			"--receipt protected/.github/warden/linux-test/profiles/amd64/publication.json",
			"CONTAINER: ${{ steps.modules.outputs.container }}",
			"git -C source worktree add --detach",
			"::notice",
			`"$GITHUB_WORKSPACE/fixture"`,
		}},
	} {
		t.Run(tc.workflow, func(t *testing.T) {
			data, err := os.ReadFile(filepath.Join("..", "..", ".github", "workflows", tc.workflow))
			if err != nil {
				t.Fatal(err)
			}
			text := string(data)
			for _, want := range tc.want {
				if !strings.Contains(text, want) {
					t.Errorf("%s lacks %q", tc.workflow, want)
				}
			}
			for _, banned := range []string{"--github-output", "GITHUB_OUTPUT=", "$RUNNER_TEMP/modules"} {
				if strings.Contains(text, banned) {
					t.Errorf("%s must read the decision from the step output, found %q", tc.workflow, banned)
				}
			}
			// The tree is chosen before the image runs, never after.
			if i, j := strings.Index(text, "image_modules.py"), strings.Index(text, "docker run"); j >= 0 && i > j {
				t.Errorf("%s runs the image before choosing the tree", tc.workflow)
			}
			if i, j := strings.Index(text, "image_modules.py"), strings.Index(text, "native-container-reuse.sh"); j >= 0 && i > j {
				t.Errorf("%s runs the fixture before choosing the tree", tc.workflow)
			}
		})
	}
}
