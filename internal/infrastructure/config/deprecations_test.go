package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.klarlabs.de/warden/internal/domain"
)

// #474 (owner decision): hooks: is deprecated. A config that has the key,
// whatever its value, is reported, and still loads.
func TestDeprecations_ReportsHooksAndStillLoads(t *testing.T) {
	for name, body := range map[string]string{
		"flow":      "hooks: { pre_commit: true, pre_push: true }\nrules: []\n",
		"block":     "hooks:\n  pre_push: false\nrules: []\n",
		"empty":     "hooks: {}\nrules: []\n",
		"all false": "hooks: { pre_commit: false, pre_push: false }\n",
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, FileName), []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
			repo := NewRepository(dir)
			got := repo.Deprecations()
			if len(got) != 1 || !strings.Contains(got[0], "hooks:") ||
				!strings.Contains(got[0], "warden init --hooks") || !strings.Contains(got[0], "warden hooks enable|disable") {
				t.Fatalf("Deprecations() = %q", got)
			}
			if _, err := repo.Load(); err != nil {
				t.Fatalf("a deprecated key must still load: %v", err)
			}
		})
	}
}

func TestDeprecations_NoneWithoutTheKey(t *testing.T) {
	dir := t.TempDir()
	if got := NewRepository(dir).Deprecations(); len(got) != 0 {
		t.Fatalf("no config: %q", got)
	}
	if err := os.WriteFile(filepath.Join(dir, FileName), []byte("rules: []\n# hooks: in a comment is not the key\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := NewRepository(dir).Deprecations(); len(got) != 0 {
		t.Fatalf("no hooks key: %q", got)
	}
}

// A config with no hook selection is saved with no hooks: key: it was
// written whole, as both values, so every starter config carried the key
// warden now warns about.
func TestSave_WritesNoHooksKey(t *testing.T) {
	dir := t.TempDir()
	if err := NewRepository(dir).Save(domain.Config{Agent: "auto", Commands: map[string]string{"lint": "true"}}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(dir, FileName))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "hooks:") {
		t.Fatalf("Save wrote hooks:\n%s", data)
	}
}
