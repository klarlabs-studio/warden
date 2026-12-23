package domain

import (
	"strings"
	"testing"
)

func TestConfig_ValidateAdvisory(t *testing.T) {
	review := map[string]string{"review": "some-reviewer ."}
	for _, tc := range []struct {
		name    string
		cfg     Config
		wantErr string
	}{
		{"a command step may be advisory", Config{Commands: review, Advisory: []string{"review"}}, ""},
		{"any command step, not only review", Config{Commands: map[string]string{"audit": "npm audit"}, Advisory: []string{"audit"}}, ""},
		{"credentials never", Config{Commands: map[string]string{"credentials": "x"}, Advisory: []string{"credentials"}}, "credentials cannot be advisory"},
		{"a step with no command", Config{Advisory: []string{"review"}}, "has no command"},
		{"rebase ignores its command", Config{Commands: map[string]string{"rebase": "x"}, Advisory: []string{"rebase"}}, "not a command step"},
		{"an invalid name", Config{Advisory: []string{"no spaces"}}, "invalid step name"},
		{"a step the profile requires", Config{Profile: "standard@1", Commands: map[string]string{"lint": "x"}, Advisory: []string{"lint"}}, "which requires it"},
		{"a step the profile does not require", Config{Profile: "standard@1", Commands: map[string]string{"audit": "x"}, Advisory: []string{"audit"}}, ""},
		{"a command for an agent step without a profile", Config{Commands: review}, ""},
		{"a command for an agent step under a profile that governs agents", Config{Profile: "strict@1", Commands: review}, "cannot be a command"},
		{"and under standard, which governs them too", Config{Profile: "standard@1", Commands: review}, "cannot be a command"},
		{"permissive governs no agent step", Config{Profile: "permissive@1", Commands: review, Advisory: []string{"review"}}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.cfg.validateAdvisory()
			switch {
			case tc.wantErr == "" && err != nil:
				t.Errorf("unexpected error: %v", err)
			case tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)):
				t.Errorf("err = %v, want one containing %q", err, tc.wantErr)
			}
		})
	}
}
