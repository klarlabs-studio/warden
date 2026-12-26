package service

import (
	"os"
	"path/filepath"
	"strings"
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

// A repository with no .warden.yaml still gets a starter config: there is no
// policy yet to keep. It no longer records the hook selection (#474).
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
	if cfg.Hooks != (domain.HookConfig{}) {
		t.Errorf("starter config hooks = %+v, want none: hooks: is deprecated (#474)", cfg.Hooks)
	}
	if _, err := os.Stat(filepath.Join(dir, ".warden.yaml")); err != nil {
		t.Fatal(err)
	}
}

// #473 review (B2): init keeps an existing config only if it can read it.
// An unreadable file or a directory in its place was refused on main (the
// hooks rewrite read it); keeping it unread would arm the hooks and report
// a policy "unchanged" that nobody can load. Refused before anything is
// written: no shim, no adoption point.
func TestInitRefusesAnExistingConfigItCannotRead(t *testing.T) {
	for name, plant := range map[string]func(t *testing.T, path string){
		"unreadable": func(t *testing.T, path string) {
			if err := os.WriteFile(path, []byte("hooks: { pre_push: true }\n"), 0o000); err != nil {
				t.Fatal(err)
			}
			if f, err := os.Open(path); err == nil {
				_ = f.Close()
				t.Skip("this user can read a mode-000 file (root)")
			}
		},
		"a directory": func(t *testing.T, path string) {
			if err := os.Mkdir(path, 0o755); err != nil {
				t.Fatal(err)
			}
		},
		"a dangling symlink": func(t *testing.T, path string) {
			if err := os.Symlink(filepath.Join(t.TempDir(), "elsewhere.yaml"), path); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			dir, svc := newRepoSvc(t)
			pinHooks(t, svc)
			plant(t, filepath.Join(dir, ".warden.yaml"))
			if _, err := svc.Init([]domain.Hook{domain.PrePush}, false); err == nil {
				t.Fatal("Init kept a .warden.yaml it cannot read")
			}
			installed, err := svc.InstalledHooks()
			if err != nil {
				t.Fatal(err)
			}
			if installed[domain.PrePush] {
				t.Error("a refused init armed the hook")
			}
		})
	}
}

// #473 review (B3): a .warden.yaml that is a dangling symlink is not "no
// config". main followed it and wrote the starter config at the link's
// target, outside the repository.
func TestInitNeverWritesThroughASymlink(t *testing.T) {
	dir, svc := newRepoSvc(t)
	pinHooks(t, svc)
	target := filepath.Join(t.TempDir(), "outside.yaml")
	if err := os.Symlink(target, filepath.Join(dir, ".warden.yaml")); err != nil {
		t.Fatal(err)
	}
	_, err := svc.Init([]domain.Hook{domain.PrePush}, false)
	if _, statErr := os.Lstat(target); statErr == nil {
		t.Fatal("init wrote the starter config through the symlink, outside the repository")
	}
	// The link is a config someone put there, not an absent one: refused as
	// unreadable, not as a starter config that cannot be created.
	if err == nil || !strings.Contains(err.Error(), "cannot be read") {
		t.Errorf("init must refuse the dangling link as an unreadable config: %v", err)
	}
}

// `warden import --write` replaces an existing regular .warden.yaml, as
// documented (re-importing, init then import), atomically. It refuses a
// symlink, so it never writes through one to a file outside the
// repository (#473 review, B3); the link and its target stay as they were.
func TestImportWriteReplacesARegularFileAndRefusesASymlink(t *testing.T) {
	makefile := []byte("lint:\n\ttrue\ntest:\n\ttrue\n")

	t.Run("a regular file is replaced", func(t *testing.T) {
		dir, svc := newRepoSvc(t)
		path := filepath.Join(dir, ".warden.yaml")
		if err := os.WriteFile(path, []byte("# hand-written\nrules: []\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "Makefile"), makefile, 0o644); err != nil {
			t.Fatal(err)
		}
		cfg, _, err := svc.ImportConfig(true)
		if err != nil {
			t.Fatal(err)
		}
		if len(cfg.Commands) == 0 {
			t.Fatal("the fixture is wrong: the importer detected nothing")
		}
		got, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(got), "hand-written") || !strings.Contains(string(got), "commands:") {
			t.Errorf("import --write did not replace the config:\n%s", got)
		}
		if info, err := os.Lstat(path); err != nil || !info.Mode().IsRegular() {
			t.Errorf("the replaced config is not a regular file: %v %v", info, err)
		}
		leftovers, _ := filepath.Glob(filepath.Join(dir, ".warden.yaml.*"))
		if len(leftovers) != 0 {
			t.Errorf("the atomic write left temp files: %v", leftovers)
		}
	})

	t.Run("a symlink is refused", func(t *testing.T) {
		dir, svc := newRepoSvc(t)
		target := filepath.Join(t.TempDir(), "outside.yaml")
		original := []byte("# outside the repository\n")
		if err := os.WriteFile(target, original, 0o644); err != nil {
			t.Fatal(err)
		}
		link := filepath.Join(dir, ".warden.yaml")
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "Makefile"), makefile, 0o644); err != nil {
			t.Fatal(err)
		}
		if _, _, err := svc.ImportConfig(true); err == nil || !strings.Contains(err.Error(), "not a regular file") {
			t.Errorf("import --write through a symlink: %v, want a refusal naming it", err)
		}
		if got, _ := os.ReadFile(target); string(got) != string(original) {
			t.Errorf("the link's target was written:\n%s", got)
		}
		if info, err := os.Lstat(link); err != nil || info.Mode()&os.ModeSymlink == 0 {
			t.Errorf("the symlink was replaced: %v %v", info, err)
		}
	})
}

// #474: hooks: is deprecated, so neither the starter config nor an imported
// one writes it.
func TestStarterAndImportedConfigsHaveNoHooksKey(t *testing.T) {
	t.Run("init", func(t *testing.T) {
		dir, svc := newRepoSvc(t)
		pinHooks(t, svc)
		if _, err := svc.Init([]domain.Hook{domain.PrePush}, false); err != nil {
			t.Fatal(err)
		}
		if data, _ := os.ReadFile(filepath.Join(dir, ".warden.yaml")); strings.Contains(string(data), "hooks:") {
			t.Fatalf("the starter config has hooks:\n%s", data)
		}
	})
	t.Run("import", func(t *testing.T) {
		dir, svc := newRepoSvc(t)
		if err := os.WriteFile(filepath.Join(dir, "Makefile"), []byte("lint:\n\ttrue\ntest:\n\ttrue\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, _, err := svc.ImportConfig(true); err != nil {
			t.Fatal(err)
		}
		if data, _ := os.ReadFile(filepath.Join(dir, ".warden.yaml")); strings.Contains(string(data), "hooks:") {
			t.Fatalf("the imported config has hooks:\n%s", data)
		}
	})
}

// Init writes a nox scan only when it was asked to, whether nox is installed
// or not.
func TestInit_AddsAScanOnlyWhenAsked(t *testing.T) {
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "nox"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	for _, asked := range []bool{false, true} {
		dir, svc := newRepoSvc(t)
		pinHooks(t, svc)
		if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module m\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if !svc.CanOfferNoxScan() {
			t.Fatal("nox is installed and there is no config: init may offer the scan")
		}
		if asked {
			svc.AddNoxScan()
		}
		if _, err := svc.Init([]domain.Hook{domain.PrePush}, false); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(filepath.Join(dir, ".warden.yaml"))
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Contains(string(data), "nox scan"); got != asked {
			t.Errorf("asked %v, scan written %v:\n%s", asked, got, data)
		}
		if svc.CanOfferNoxScan() {
			t.Error("there is a config now, so there is nothing to offer")
		}
	}
}
