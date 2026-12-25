package main

import (
	"os"
	"path/filepath"
	"testing"

	"gopkg.in/yaml.v3"
)

// relictaConfig is the part of .relicta.yaml that decides whether relicta
// can act on the outside world or on a tracked file.
type relictaConfig struct {
	AI struct {
		Enabled bool `yaml:"enabled"`
	} `yaml:"ai"`
	Changelog struct {
		File *string `yaml:"file"`
	} `yaml:"changelog"`
	Plugins []struct {
		Name    string `yaml:"name"`
		Enabled bool   `yaml:"enabled"`
	} `yaml:"plugins"`
	Versioning struct {
		GitTag  *bool `yaml:"git_tag"`
		GitSign *bool `yaml:"git_sign"`
		GitPush *bool `yaml:"git_push"`
	} `yaml:"versioning"`
	Workflow struct {
		RequireApproval     bool  `yaml:"require_approval"`
		AutoCommitChangelog *bool `yaml:"auto_commit_changelog"`
	} `yaml:"workflow"`
}

// Relicta prepares warden's releases and nothing more (docs/releasing.md).
// The signed annotated tag is made with git after the owner's yes, the tag
// starts release.yml, and CHANGELOG.md is written by hand. Relicta's
// defaults tag, write CHANGELOG.md and publish a GitHub release, so each of
// those must be off, and explicitly: a missing key means relicta's default.
// relicta 4.3.0 inserts a CHANGELOG.md section on publish even with
// auto_commit_changelog off, so the file must be empty too.
func TestRelictaNeverTagsPushesOrPublishes(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", ".relicta.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var c relictaConfig
	if err := yaml.Unmarshal(raw, &c); err != nil {
		t.Fatal(err)
	}
	off := func(name string, v *bool) {
		if v == nil || *v {
			t.Errorf("%s must be set to false", name)
		}
	}
	off("versioning.git_tag", c.Versioning.GitTag)
	off("versioning.git_sign", c.Versioning.GitSign)
	off("versioning.git_push", c.Versioning.GitPush)
	off("workflow.auto_commit_changelog", c.Workflow.AutoCommitChangelog)
	if c.Changelog.File == nil || *c.Changelog.File != "" {
		t.Error(`changelog.file must be "": CHANGELOG.md is written by hand`)
	}
	if !c.Workflow.RequireApproval {
		t.Error("workflow.require_approval must be true: the owner's yes comes before the tag")
	}
	if c.AI.Enabled {
		t.Error("ai.enabled must be false: notes come from the commits, with no model and no key")
	}
	seenGitHub := false
	for _, p := range c.Plugins {
		if p.Enabled {
			t.Errorf("plugin %q must be disabled: release.yml publishes from the signed tag", p.Name)
		}
		seenGitHub = seenGitHub || p.Name == "github"
	}
	if !seenGitHub {
		t.Error("the github plugin must be listed as disabled: 'relicta init' writes it enabled")
	}
}
