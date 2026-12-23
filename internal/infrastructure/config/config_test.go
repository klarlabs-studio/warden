package config

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"go.klarlabs.de/warden/internal/domain"
)

func TestParse_SpecConfig(t *testing.T) {
	const yaml = `
agent: auto
hooks: { pre_commit: true, pre_push: true }
commands: { lint: "golangci-lint run ./...", test: "go test ./..." }
materialize_deps: [build]
symlink_deps: true
writes: [codegen]
steps:
  pre_commit: [lint]
  pre_push: [intent, rebase, review, test, document, lint]
risk: { diff_lines_high: 400, files_touched_high: 15 }
security_scan: { mode: total, base: origin/main, version_check: false, pin_file: .github/workflows/ci.yml }
rules:
  - match: { paths: ["security/**"] }
    then: { require_approval: true, agent: { review: codex } }
`
	cfg, err := Parse([]byte(yaml))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Agent != "auto" || !cfg.Hooks.PrePush {
		t.Errorf("unexpected header fields: %+v", cfg.Hooks)
	}
	if len(cfg.Rules) != 1 || cfg.Rules[0].Then.Agent["review"] != "codex" {
		t.Errorf("rule not parsed: %+v", cfg.Rules)
	}
	if cfg.Risk.DiffLinesHigh != 400 {
		t.Errorf("risk threshold = %d, want 400", cfg.Risk.DiffLinesHigh)
	}
	if cfg.SymlinkDeps == nil || !*cfg.SymlinkDeps {
		t.Errorf("symlink_deps not parsed: %v", cfg.SymlinkDeps)
	}
	if len(cfg.MaterializeDeps) != 1 || cfg.MaterializeDeps[0] != "build" {
		t.Errorf("materialize_deps not parsed: %+v", cfg.MaterializeDeps)
	}
	if len(cfg.Writes) != 1 || cfg.Writes[0] != "codegen" {
		t.Errorf("writes not parsed: %+v", cfg.Writes)
	}
	if cfg.SecurityScan.Mode != domain.ScanModeTotal || cfg.SecurityScan.Base != "origin/main" {
		t.Errorf("security_scan not parsed: %+v", cfg.SecurityScan)
	}
	if cfg.SecurityScan.VersionCheckEnabled() {
		t.Error("security_scan.version_check: false was not parsed")
	}
	if cfg.SecurityScan.PinFile != ".github/workflows/ci.yml" {
		t.Errorf("security_scan.pin_file = %q", cfg.SecurityScan.PinFile)
	}
}

func TestParse_RejectsBadSecurityScanMode(t *testing.T) {
	// The setting decides how strict the security gate is. A typo must fail the
	// load, not silently resolve to the default.
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, FileName), []byte("security_scan: { mode: strict }\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := NewRepository(dir).Load(); err == nil {
		t.Fatal("expected an error on an unknown security_scan.mode")
	}
}

func TestParse_UnknownFieldRejected(t *testing.T) {
	if _, err := Parse([]byte("bogus_field: true\n")); err == nil {
		t.Fatal("expected error on unknown field")
	}
}

func TestRepository_LoadMissingIsZero(t *testing.T) {
	cfg, err := NewRepository(t.TempDir()).Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Rules) != 0 || cfg.Agent != "" {
		t.Errorf("missing config should be zero, got %+v", cfg)
	}
}

func TestRepository_SaveLoadRoundTrip(t *testing.T) {
	dir := t.TempDir()
	repo := NewRepository(dir)
	want := domain.Config{Agent: "codex", Hooks: domain.HookConfig{PrePush: true}}
	if err := repo.Save(want); err != nil {
		t.Fatal(err)
	}
	if _, err := filepath.Glob(filepath.Join(dir, FileName)); err != nil {
		t.Fatal(err)
	}
	got, err := repo.Load()
	if err != nil {
		t.Fatal(err)
	}
	if got.Agent != "codex" || !got.Hooks.PrePush {
		t.Errorf("round trip = %+v, want agent=codex prePush=true", got)
	}
}

func TestRepository_LoadResolvesExtends(t *testing.T) {
	repoDir := t.TempDir()
	// Base config committed inside the repo (a versioned org-policy file); the
	// containment rule requires an extends target to stay within the repo root.
	baseDir := filepath.Join(repoDir, "policy")
	if err := os.MkdirAll(baseDir, 0o755); err != nil {
		t.Fatal(err)
	}
	base := filepath.Join(baseDir, "base.yaml")
	if err := os.WriteFile(base, []byte("agent: claude\ncommands:\n  lint: \"golangci-lint run\"\n  test: \"go test ./...\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	child := "extends: policy/base.yaml\ncommands:\n  test: \"go test -race ./...\"\n"
	if err := os.WriteFile(filepath.Join(repoDir, FileName), []byte(child), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg, err := NewRepository(repoDir).Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Agent != "claude" {
		t.Errorf("agent not inherited from base: %q", cfg.Agent)
	}
	if cfg.Commands["lint"] != "golangci-lint run" {
		t.Errorf("base command not inherited: %q", cfg.Commands["lint"])
	}
	if cfg.Commands["test"] != "go test -race ./..." {
		t.Errorf("child override lost: %q", cfg.Commands["test"])
	}
}

func TestResolveAtRef(t *testing.T) {
	// ResolveAtRef reads committed bytes via a reader keyed on repo-relative path,
	// standing in for `git show <base>:<path>`. It must mirror Load: overlay the
	// extends chain, reject an escape, detect a cycle, cap size.
	reader := func(files map[string]string) FileReaderAtRef {
		return func(rel string) ([]byte, bool, error) {
			data, ok := files[rel]
			return []byte(data), ok, nil
		}
	}

	t.Run("resolves the roster as the union of the extends chain", func(t *testing.T) {
		cfg, err := ResolveAtRef(reader(map[string]string{
			FileName:           "extends: policy/base.yaml\ntrusted_keys:\n  - 1111111111111111\n",
			"policy/base.yaml": "agent: claude\ntrusted_keys:\n  - 2222222222222222\n",
		}))
		if err != nil {
			t.Fatal(err)
		}
		// The roster is the UNION of base + child (a child can't silently drop a
		// base-trusted key), and the base's agent is inherited — same semantics as
		// Load, now resolved from committed bytes at a ref.
		if len(cfg.TrustedKeys) != 2 {
			t.Errorf("roster should union the chain, got %v", cfg.TrustedKeys)
		}
		if !slices.Contains(cfg.TrustedKeys, "1111111111111111") || !slices.Contains(cfg.TrustedKeys, "2222222222222222") {
			t.Errorf("roster union missing a key: %v", cfg.TrustedKeys)
		}
		if cfg.Agent != "claude" {
			t.Errorf("base field not inherited at ref: %q", cfg.Agent)
		}
	})

	// The child's own signing/forge/status/push blocks once vanished in the
	// merge, so a repo extending a base silently got the base's values. Parsed
	// from real YAML, an explicit `false` must also survive as a choice.
	t.Run("the child's signing, forge, status and push blocks apply", func(t *testing.T) {
		cfg, err := ResolveAtRef(reader(map[string]string{
			FileName: "extends: policy/base.yaml\nsigning: { required: true }\nforge: { accept_authored: false }\n" +
				"status: { enabled: false }\npush: { force: never }\nagent_trace: { required: true }\n",
			"policy/base.yaml": "signing: { signer: ssh }\nforge: { accept_authored: true }\n" +
				"status: { enabled: true, context: org/gate }\nagent_trace: { path: trace.json }\n",
		}))
		if err != nil {
			t.Fatal(err)
		}
		if !cfg.Signing.Required || cfg.Signing.Signer != "ssh" {
			t.Errorf("signing = %+v, want the child's required with the base's signer", cfg.Signing)
		}
		if cfg.Forge.Policy() != domain.ForgeReject {
			t.Error("a child's accept_authored: false must override the base's true")
		}
		if cfg.Status.IsEnabled() || cfg.Status.StatusContext() != "org/gate" {
			t.Errorf("status = %+v, want the child's enabled: false with the base's context", cfg.Status)
		}
		if cfg.PushForceMode() != domain.ForceNever {
			t.Errorf("push.force = %q, want the child's never", cfg.PushForceMode())
		}
		if !cfg.AgentTrace.Required || cfg.AgentTrace.Path != "trace.json" {
			t.Errorf("agent_trace = %+v, want the child's required with the base's path", cfg.AgentTrace)
		}
	})

	t.Run("a missing root config yields a zero config", func(t *testing.T) {
		cfg, err := ResolveAtRef(reader(map[string]string{}))
		if err != nil {
			t.Fatal(err)
		}
		if len(cfg.TrustedKeys) != 0 {
			t.Errorf("expected no roster, got %v", cfg.TrustedKeys)
		}
	})

	t.Run("an extends escape is rejected in ref space", func(t *testing.T) {
		for _, esc := range []string{"../../shared.yaml", "/etc/warden/shared.yaml"} {
			_, err := ResolveAtRef(reader(map[string]string{FileName: "extends: " + esc + "\n"}))
			if err == nil {
				t.Errorf("extends %q must be rejected", esc)
			}
		}
	})

	t.Run("an extends cycle errors", func(t *testing.T) {
		_, err := ResolveAtRef(reader(map[string]string{
			FileName: "extends: b.yaml\n",
			"b.yaml": "extends: .warden.yaml\n",
		}))
		if err == nil {
			t.Error("an extends cycle must error")
		}
	})

	t.Run("an oversized config errors", func(t *testing.T) {
		_, err := ResolveAtRef(func(rel string) ([]byte, bool, error) {
			return make([]byte, maxConfigBytes+1), true, nil
		})
		if err == nil {
			t.Error("a config over the byte cap must error")
		}
	})
}

func TestRepository_ExtendsEscapeRejected(t *testing.T) {
	// A repo config must not inherit from a file outside the repo root, whether
	// via a ".." escape or an absolute path — such a file is un-versioned and
	// could smuggle commands: that later run via `sh -c`.
	cases := map[string]string{
		"parent-escape": "extends: ../../shared.yaml\n",
		"absolute":      "extends: /etc/warden/shared.yaml\n",
	}
	for name, child := range cases {
		t.Run(name, func(t *testing.T) {
			repoDir := t.TempDir()
			if err := os.WriteFile(filepath.Join(repoDir, FileName), []byte(child), 0o644); err != nil {
				t.Fatal(err)
			}
			_, err := NewRepository(repoDir).Load()
			if err == nil {
				t.Fatal("expected extends escaping the repo root to error")
			}
			if !strings.Contains(err.Error(), "escapes repo root") {
				t.Errorf("unexpected error: %v", err)
			}
		})
	}
}

func TestRepository_InvalidStepNameRejected(t *testing.T) {
	// A custom step name containing a path separator would be treated by
	// exec.LookPath("warden-step-"+name) as a relative path; reject it at load.
	repoDir := t.TempDir()
	yaml := "steps:\n  pre_push: [lint, \"x/evil\"]\n"
	if err := os.WriteFile(filepath.Join(repoDir, FileName), []byte(yaml), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := NewRepository(repoDir).Load()
	if err == nil {
		t.Fatal("expected an invalid step name to error")
	}
	if !strings.Contains(err.Error(), "invalid step name") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestRepository_LoadRejectsOversizedConfig(t *testing.T) {
	repoDir := t.TempDir()
	big := strings.Repeat("# padding comment line\n", (maxConfigBytes/23)+2)
	if err := os.WriteFile(filepath.Join(repoDir, FileName), []byte(big), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := NewRepository(repoDir).Load()
	if err == nil {
		t.Fatal("expected an oversized config to error")
	}
	if !strings.Contains(err.Error(), "exceeds") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestRepository_ExtendsCycleErrors(t *testing.T) {
	dir := t.TempDir()
	a := filepath.Join(dir, FileName)
	b := filepath.Join(dir, "b.yaml")
	if err := os.WriteFile(a, []byte("extends: b.yaml\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(b, []byte("extends: .warden.yaml\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := NewRepository(dir).Load(); err == nil {
		t.Error("an extends cycle must error")
	}
}

// What `warden init` hands a new user is the first thing they read about
// warden's policy. It used to be the whole Config struct — sixty-odd lines,
// most of them `extends: ""`, `limits: null`, `trusted_keys: []` — with the
// dozen that mattered scattered through it.
func TestSave_WritesOnlyWhatIsSet(t *testing.T) {
	cfg := domain.Config{
		Agent: "auto",
		Hooks: domain.HookConfig{PreCommit: true, PrePush: true},
		// An empty command is a placeholder the author is meant to fill in:
		// named by the caller, so it must survive.
		Commands: map[string]string{"lint": "go vet ./...", "test": ""},
		Steps: map[string][]domain.StepName{
			"pre_commit": {"lint"},
			"pre_push":   {"test", "lint"},
		},
		Risk: domain.RiskConfig{DiffLinesHigh: 400, FilesTouchedHigh: 15},
		// One field of a nested struct: its unset siblings must go too.
		Signing: domain.SigningConfig{Required: true},
	}
	dir := t.TempDir()
	if err := NewRepository(dir).Save(cfg); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(dir, FileName))
	if err != nil {
		t.Fatal(err)
	}
	const want = `agent: auto
hooks:
    pre_commit: true
    pre_push: true
commands:
    lint: go vet ./...
    test: ""
steps:
    pre_commit:
        - lint
    pre_push:
        - test
        - lint
risk:
    diff_lines_high: 400
    files_touched_high: 15
signing:
    required: true
`
	if string(data) != want {
		t.Errorf("saved config:\n%s\nwant:\n%s", data, want)
	}
}

// Dropping a key is only safe if it changes nothing. The sparse file and the
// full dump of the same Config must load to the same thing — through the real
// loader, strict field matching included.
func TestSave_SparseFileLoadsLikeTheFullOne(t *testing.T) {
	disabled := false
	tests := map[string]domain.Config{
		"hooks only": {Hooks: domain.HookConfig{PrePush: true}},
		"starter": {
			Agent:    "auto",
			Hooks:    domain.HookConfig{PreCommit: true, PrePush: true},
			Commands: map[string]string{"lint": "", "test": ""},
			Steps:    map[string][]domain.StepName{"pre_commit": {"lint"}, "pre_push": {"test", "lint"}},
			Risk:     domain.RiskConfig{DiffLinesHigh: 400, FilesTouchedHigh: 15},
		},
		"nested and pointer settings": {
			Hooks:       domain.HookConfig{PreCommit: true},
			Execution:   domain.ExecutionConfig{Mode: "host"},
			Timeouts:    map[string]string{"test": "5m"},
			SymlinkDeps: &disabled,
			Signing:     domain.SigningConfig{Signer: "ssh", Required: true},
		},
	}
	for name, cfg := range tests {
		t.Run(name, func(t *testing.T) {
			full, err := yaml.Marshal(cfg)
			if err != nil {
				t.Fatal(err)
			}
			fullDir, sparseDir := t.TempDir(), t.TempDir()
			if err := os.WriteFile(filepath.Join(fullDir, FileName), full, 0o644); err != nil {
				t.Fatal(err)
			}
			if err := NewRepository(sparseDir).Save(cfg); err != nil {
				t.Fatal(err)
			}
			want, err := NewRepository(fullDir).Load()
			if err != nil {
				t.Fatalf("load the full dump: %v", err)
			}
			got, err := NewRepository(sparseDir).Load()
			if err != nil {
				t.Fatalf("load the sparse file: %v", err)
			}
			// Compared as settings, not as Go values: `timeouts: {}` decodes
			// to an empty map and an absent key to a nil one. Policy
			// resolution reads both as "no timeouts".
			gotYAML, err := yaml.Marshal(got)
			if err != nil {
				t.Fatal(err)
			}
			wantYAML, err := yaml.Marshal(want)
			if err != nil {
				t.Fatal(err)
			}
			if string(gotYAML) != string(wantYAML) {
				t.Errorf("sparse file loads differently:\n got:\n%s\nwant:\n%s", gotYAML, wantYAML)
			}
			if reflect.DeepEqual(got, domain.Config{}) {
				t.Error("the sparse file loaded as an empty config")
			}
			sparse, _ := os.ReadFile(filepath.Join(sparseDir, FileName))
			if len(sparse) >= len(full) {
				t.Errorf("sparse file (%d bytes) is not smaller than the full dump (%d bytes)", len(sparse), len(full))
			}
		})
	}
}

// A child's explicit `advisory: []` makes the base's advisory steps blocking
// again; leaving the key out inherits them (ADR 0017).
func TestRepository_LoadAdvisoryThroughExtends(t *testing.T) {
	for _, tc := range []struct {
		name, child string
		want        []string
	}{
		{"inherited", "extends: policy/base.yaml\n", []string{"review"}},
		{"cleared by an empty list", "extends: policy/base.yaml\nadvisory: []\n", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repoDir := t.TempDir()
			if err := os.MkdirAll(filepath.Join(repoDir, "policy"), 0o755); err != nil {
				t.Fatal(err)
			}
			base := "commands:\n  review: \"./scripts/review.sh\"\nadvisory: [review]\n"
			if err := os.WriteFile(filepath.Join(repoDir, "policy", "base.yaml"), []byte(base), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(repoDir, FileName), []byte(tc.child), 0o644); err != nil {
				t.Fatal(err)
			}
			cfg, err := NewRepository(repoDir).Load()
			if err != nil {
				t.Fatal(err)
			}
			if len(cfg.Advisory) != len(tc.want) || (len(tc.want) > 0 && cfg.Advisory[0] != tc.want[0]) {
				t.Errorf("advisory = %v, want %v", cfg.Advisory, tc.want)
			}
		})
	}
}
