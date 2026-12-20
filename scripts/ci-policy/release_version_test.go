package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// #470: a release binary must report exactly its tag. The -X stamp in
// .goreleaser.yaml was a no-op while cli.Version was initialized by a call,
// and releases were right only because build info carried the tag; a dirty
// or off-tag build would have shipped a +dirty or pseudo-version, which
// never auto-repins and makes `warden init` refuse without --pin. Both
// release jobs build binaries, so both check what they built.
func TestReleaseBinariesReportExactlyTheirTag(t *testing.T) {
	gr, err := os.ReadFile(filepath.Join("..", "..", ".goreleaser.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(gr), "-X go.klarlabs.de/warden/internal/cli.Version={{ .Tag }}") {
		t.Error(".goreleaser.yaml must stamp cli.Version with the tag ({{ .Tag }}, v-prefixed like `warden --version`)")
	}
	wf, err := os.ReadFile(filepath.Join("..", "..", ".github", "workflows", "release.yml"))
	if err != nil {
		t.Fatal(err)
	}
	const step = "- name: Check the built binary reports exactly the tag"
	if n := strings.Count(string(wf), step); n != 2 {
		t.Errorf("release.yml has %d version checks, want one in each job that builds binaries (goreleaser, npm)", n)
	}
	if !strings.Contains(string(wf), `"warden ${GITHUB_REF_NAME}"`) {
		t.Error("the check must compare --version with the tag the release was dispatched for")
	}
}

// #472 review: in the goreleaser job the check must run BEFORE
// `goreleaser release`, which publishes the GitHub release and the brew
// cask: a check after it reports a wrong binary that has already shipped.
// So the job builds, checks, and only then releases.
func TestReleaseChecksTheVersionBeforePublishing(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", ".github", "workflows", "release.yml"))
	if err != nil {
		t.Fatal(err)
	}
	var wf struct {
		Jobs map[string]struct {
			Steps []struct {
				Name string            `yaml:"name"`
				Uses string            `yaml:"uses"`
				With map[string]string `yaml:"with"`
			} `yaml:"steps"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal(data, &wf); err != nil {
		t.Fatal(err)
	}
	job, ok := wf.Jobs["goreleaser"]
	if !ok {
		t.Fatal("release.yml has no goreleaser job")
	}
	build, check, release := -1, -1, -1
	for i, st := range job.Steps {
		args := strings.Fields(st.With["args"])
		switch {
		case strings.HasPrefix(st.Uses, "goreleaser/goreleaser-action@") && len(args) > 0 && args[0] == "build" && build < 0:
			build = i
		case st.Name == "Check the built binary reports exactly the tag":
			check = i
		case strings.HasPrefix(st.Uses, "goreleaser/goreleaser-action@") && len(args) > 0 && args[0] == "release":
			release = i
		}
	}
	if release < 0 || check < 0 {
		t.Fatalf("the goreleaser job needs both the version check (step %d) and `args: release` (step %d)", check, release)
	}
	if check > release {
		t.Errorf("the version check (step %d) runs after `goreleaser release` (step %d), which has already published", check, release)
	}
	if build < 0 || build > check {
		t.Errorf("the check (step %d) needs a `goreleaser build` before it (step %d) to have a binary to check", check, build)
	}
}
