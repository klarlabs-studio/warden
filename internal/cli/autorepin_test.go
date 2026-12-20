package cli

import (
	"testing"

	"go.klarlabs.de/warden/internal/domain"
)

// #468: a run never re-pins the hooks; only `warden hooks repin` does, and
// only to a release. These pin down what counts as one. The end-to-end
// behavior is e2e/hook_pin_test.go.
func TestIsReleaseVersion(t *testing.T) {
	for v, want := range map[string]bool{
		"v0.47.1": true, "0.47.1": true, "v1.0.0": true, "v10.20.30": true,
		"v0.48.3-0.20261219204400-1116054efd96":       false, // pseudo-version
		"v0.48.3-0.20261219232304-fd37c1b8fc8a+dirty": false,
		"v0.48.2+dirty": false, "v0.48.2-rc.1": false, "dev+1116054efd96": false,
		"(devel)": false, "latest": false, "0.48": false, "v0.48.2.1": false,
		"v01.2.3": false, "": false, "v": false,
	} {
		if got := domain.IsReleaseVersion(v); got != want {
			t.Errorf("IsReleaseVersion(%q) = %v, want %v", v, got, want)
		}
	}
}

// The unstamped literal looks like a release and is not one: a binary that
// reports it was never built as one.
func TestIsReleaseExcludesTheUnstampedLiteral(t *testing.T) {
	if isRelease(defaultVersion) {
		t.Errorf("isRelease(%q): the unstamped literal must not pin a hook", defaultVersion)
	}
	if !isRelease("v0.47.1") {
		t.Error("isRelease(v0.47.1) = false")
	}
}

// `warden hooks repin` still moves in either direction, because a person
// asked for it: a deliberate downgrade to a release is theirs to make.
func TestExplicitRepinHonorsADowngrade(t *testing.T) {
	installed := map[domain.Hook]bool{domain.PreCommit: true}
	pins := map[domain.Hook]string{domain.PreCommit: "0.27.0"}
	if got := repinTargets(installed, pins, "0.26.0"); len(got) != 1 {
		t.Errorf("explicit repin should honor a deliberate downgrade, got %v", got)
	}
}

func TestIsNewer(t *testing.T) {
	tests := []struct {
		a, b string
		want bool
	}{
		{"0.27.0", "0.26.0", true},
		{"0.26.0", "0.27.0", false},
		{"0.27.0", "0.27.0", false},
		{"0.27.1", "0.27.0", true},
		{"1.0.0", "0.99.99", true},
		{"v0.27.0", "0.26.0", true}, // leading v tolerated
		{"0.27.0", "v0.26.0", true}, // on either side
		{"0.27.0", "", true},        // unpinned takes its first pin
		{"", "0.27.0", false},       // unparseable is never newer
		{"0.27.0-rc1", "0.26.0", true},
	}

	for _, tt := range tests {
		if got := domain.IsNewer(tt.a, tt.b); got != tt.want {
			t.Errorf("IsNewer(%q, %q) = %v, want %v", tt.a, tt.b, got, tt.want)
		}
	}
}
