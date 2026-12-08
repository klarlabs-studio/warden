package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// TestReleaseBuildsWithTheToolchainGoModNames pins the Go that builds a
// release to go.mod's toolchain line. A `go-version: 1.26.x` spec lets
// setup-go take whichever 1.26 the runner has cached, and setup-go's
// GOTOOLCHAIN=local then ignores go.mod's toolchain line: v0.47.1 was built
// with the cached go1.26.10 while go.mod already named a newer toolchain, so a
// changelog's "built with Go X" was not what shipped. Every job that builds
// release binaries must read go.mod and then check the Go it got.
func TestReleaseBuildsWithTheToolchainGoModNames(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", ".github", "workflows", "release.yml"))
	if err != nil {
		t.Fatal(err)
	}
	var wf struct {
		Env  map[string]string `yaml:"env"`
		Jobs map[string]struct {
			Steps []struct {
				Name string            `yaml:"name"`
				Uses string            `yaml:"uses"`
				Run  string            `yaml:"run"`
				With map[string]string `yaml:"with"`
			} `yaml:"steps"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal(data, &wf); err != nil {
		t.Fatal(err)
	}
	if _, ok := wf.Env["GO_VERSION"]; ok {
		t.Error("release.yml must not carry a GO_VERSION range; go.mod's toolchain line is the version")
	}
	for _, job := range []string{"goreleaser", "npm"} {
		steps := wf.Jobs[job].Steps
		if len(steps) == 0 {
			t.Fatalf("release.yml has no %s job", job)
		}
		setup, check := -1, -1
		for i, s := range steps {
			if strings.HasPrefix(s.Uses, "actions/setup-go@") {
				setup = i
				if s.With["go-version-file"] != "go.mod" || s.With["go-version"] != "" {
					t.Errorf("%s: setup-go must read go-version-file: go.mod and nothing else, got %v", job, s.With)
				}
			}
			if strings.Contains(s.Run, "go env GOVERSION") && strings.Contains(s.Run, "^toolchain ") {
				check = i
			}
		}
		if setup < 0 {
			t.Errorf("%s: no setup-go step", job)
		}
		if check < 0 || check < setup {
			t.Errorf("%s: no step after setup-go compares go env GOVERSION with go.mod's toolchain line", job)
		}
	}
}
