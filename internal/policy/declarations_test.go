package policy

import (
	"maps"
	"testing"

	"go.klarlabs.de/warden/internal/domain"
)

func TestWithTrustedDeclarations(t *testing.T) {
	commitCfg := domain.Config{
		Commands:     map[string]string{"a": "./a.sh", "b": "./b.sh", "c": "./c-new.sh"},
		TreeSafe:     []string{"a", "b", "c"},
		CommitScoped: []string{"d"},
	}
	base := domain.Config{
		Commands:     map[string]string{"a": "./a.sh", "c": "./c-old.sh"},
		TreeSafe:     []string{"a", "c"},
		CommitScoped: []string{"e"},
	}
	p := Resolve(commitCfg, Input{Hook: domain.PrePush})
	p.Commands = commitCfg.Commands
	before := maps.Clone(p.TreeSafeSteps)

	got := WithTrustedDeclarations(p, base)

	wantSafe := map[domain.StepName]bool{"a": true} // b: base silent; c: command replaced
	if !maps.Equal(got.TreeSafeSteps, wantSafe) {
		t.Errorf("TreeSafeSteps = %v, want %v", got.TreeSafeSteps, wantSafe)
	}
	wantScoped := map[domain.StepName]bool{"d": true, "e": true}
	if !maps.Equal(got.CommitScopedSteps, wantScoped) {
		t.Errorf("CommitScopedSteps = %v, want %v", got.CommitScopedSteps, wantScoped)
	}
	if !maps.Equal(p.TreeSafeSteps, before) || p.CommitScopedSteps["e"] {
		t.Error("the input policy's maps were modified; the fingerprint is computed from them")
	}
}
