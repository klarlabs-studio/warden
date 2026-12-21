package application

import (
	"errors"
	"testing"

	"go.klarlabs.de/warden/internal/domain"
)

// ADR 0013 §2: the fingerprint binds the operator's configuration, and a
// fingerprint is never computed without it.
func TestComputeFingerprint_BindsTheOperatorConfiguration(t *testing.T) {
	resolved := domain.ResolvedPolicy{Steps: []domain.StepName{"test"}, Commands: map[string]string{"test": "go test ./..."}}
	fp, err := ComputeFingerprint(resolved, "v", "kiln", &fakeToolchain{operator: "sha256:op"})
	if err != nil {
		t.Fatal(err)
	}
	if fp.OperatorConfig != "sha256:op" {
		t.Errorf("OperatorConfig = %q, want the toolchain's digest", fp.OperatorConfig)
	}
	if _, err := ComputeFingerprint(resolved, "v", "kiln", &fakeToolchain{operatorErr: errors.New("git config unreadable")}); err == nil {
		t.Error("an unreadable operator configuration must leave no fingerprint")
	}
}
