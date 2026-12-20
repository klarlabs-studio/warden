package service

import (
	"os"
	"path/filepath"
	"testing"

	"go.klarlabs.de/warden/internal/domain"
)

// #445: a committed .warden.yaml is the repository's shared policy. Which
// hooks one clone installs is that clone's choice, and must not be written
// into the policy: `init --hooks=pre-push` used to set pre_commit: false in
// the tracked file, with no warning.
func TestInitAndHookTogglesLeaveAnExistingConfigByteIdentical(t *testing.T) {
	dir, svc := newRepoSvc(t)
	pinHooks(t, svc)
	policy := []byte("# the team's gate policy\nhooks: { pre_commit: true, pre_push: true }   # both, always\nsteps:\n  pre_commit: [credentials]\n  pre_push: [credentials]\nrules: []\n")
	path := filepath.Join(dir, ".warden.yaml")
	if err := os.WriteFile(path, policy, 0o644); err != nil {
		t.Fatal(err)
	}
	same := func(after string) {
		t.Helper()
		got, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != string(policy) {
			t.Fatalf("%s rewrote .warden.yaml:\n%s", after, got)
		}
	}

	res, err := svc.Init([]domain.Hook{domain.PrePush}, false)
	if err != nil {
		t.Fatal(err)
	}
	same("init --hooks=pre-push")
	if !res.ConfigKept {
		t.Error("Init must report that it kept the existing config")
	}
	installed, err := svc.InstalledHooks()
	if err != nil {
		t.Fatal(err)
	}
	if !installed[domain.PrePush] || installed[domain.PreCommit] {
		t.Errorf("init --hooks=pre-push installed %v, want only pre-push", installed)
	}

	if err := svc.SetHook(domain.PreCommit, true); err != nil {
		t.Fatal(err)
	}
	same("hooks enable pre-commit")
	if err := svc.SetHook(domain.PrePush, false); err != nil {
		t.Fatal(err)
	}
	same("hooks disable pre-push")
	installed, err = svc.InstalledHooks()
	if err != nil {
		t.Fatal(err)
	}
	if !installed[domain.PreCommit] || installed[domain.PrePush] {
		t.Errorf("after the toggles %v is installed, want only pre-commit", installed)
	}
}

// A repository with no .warden.yaml still gets a starter config recording
// the selection: there is no policy yet to keep.
func TestInitWritesAStarterConfigWhenThereIsNone(t *testing.T) {
	dir, svc := newRepoSvc(t)
	pinHooks(t, svc)
	res, err := svc.Init([]domain.Hook{domain.PrePush}, false)
	if err != nil {
		t.Fatal(err)
	}
	if res.ConfigKept {
		t.Error("a fresh init reports a kept config")
	}
	cfg, err := svc.Config()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Hooks.PreCommit || !cfg.Hooks.PrePush {
		t.Errorf("starter config hooks = %+v, want pre-push only", cfg.Hooks)
	}
	if _, err := os.Stat(filepath.Join(dir, ".warden.yaml")); err != nil {
		t.Fatal(err)
	}
}
