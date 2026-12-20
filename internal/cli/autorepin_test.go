package cli

import (
	"bytes"
	"strings"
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

// testPin is the release CLI tests' hooks pin: the test binary reports the
// unstamped literal, which is not a release and cannot pin itself (#468).
const testPin = "v0.47.1"

// #468, owner decision: a run re-pins on its own only to a stamped release
// strictly newer than the pin. Everything else is a notice.
func TestAutoRepins(t *testing.T) {
	for _, tc := range []struct {
		name, pin, running string
		want               bool
	}{
		{"a newer release re-pins", "v0.47.1", "v0.48.0", true},
		{"a newer release without the v re-pins", "0.47.1", "0.48.0", true},
		{"an unpinned shim gets the release", "", "v0.48.0", true},
		{"an equal release is left alone", "v0.48.0", "v0.48.0", false},
		{"an older release never downgrades", "v0.48.0", "v0.47.1", false},
		{"a pseudo-version is not a release", "v0.47.1", "v0.48.3-0.20261219204400-1116054efd96", false},
		{"a dirty build is not a release", "v0.47.1", "v0.48.3-0.20261219232304-fd37c1b8fc8a+dirty", false},
		{"dev+<rev> is not a release", "v0.47.1", "dev+1116054efd96", false},
		{"a prerelease is not a release", "v0.47.1", "v0.49.0-rc.1", false},
		{"the unstamped literal is not a release", "v0.1.0", defaultVersion, false},
	} {
		if got := autoRepins(tc.pin, tc.running); got != tc.want {
			t.Errorf("%s: autoRepins(%q, %q) = %v, want %v", tc.name, tc.pin, tc.running, got, tc.want)
		}
	}
}

// The run's re-pin, end to end in a real repository: a newer release
// re-pins every armed hook and says what it changed; an older release, a
// prerelease and a development build only name the drift and the command.
// (A release's version comes from its tag, so the e2e binary, built from a
// working tree, cannot be stamped as one; this drives the same code with
// the version as a release would report it.)
func TestHookPins_RepinsOnlyToANewerRelease(t *testing.T) {
	gitRepo(t)
	if code, _, errb := run("init", "--pin", "v0.47.1", "--hooks=pre-commit,pre-push"); code != 0 {
		t.Fatalf("init: %d %s", code, errb)
	}
	pinsNow := func() map[domain.Hook]string {
		t.Helper()
		svc, err := newService(autoApprover{})
		if err != nil {
			t.Fatal(err)
		}
		pins, err := svc.HookPins()
		if err != nil {
			t.Fatal(err)
		}
		return pins
	}
	for _, running := range []string{"v0.47.0", "v0.48.0-rc.1", "v0.48.3-0.20261219232304-fd37c1b8fc8a+dirty", "dev+1116054efd96", "v0.47.1"} {
		var out bytes.Buffer
		hookPins(&out, running)
		for h, pin := range pinsNow() {
			if pin != "v0.47.1" {
				t.Fatalf("running %s re-pinned %s to %s", running, h, pin)
			}
		}
		if strings.Contains(out.String(), "re-pinned") {
			t.Errorf("running %s reports a re-pin:\n%s", running, out.String())
		}
		if running != "v0.47.1" && running != "v0.47.0" && !strings.Contains(out.String(), "warden hooks repin") {
			t.Errorf("running %s must name the command:\n%s", running, out.String())
		}
	}
	var older bytes.Buffer
	hookPins(&older, "v0.47.0")
	if strings.Contains(older.String(), "warden hooks repin v0.47.0") || !strings.Contains(older.String(), "upgrade warden") {
		t.Errorf("an older release must suggest upgrading warden, never a downgrade (#470):\n%s", older.String())
	}

	var out bytes.Buffer
	hookPins(&out, "v0.48.0")
	for h, pin := range pinsNow() {
		if pin != "v0.48.0" {
			t.Errorf("a newer release left %s at %s", h, pin)
		}
	}
	if !strings.Contains(out.String(), "warden: hooks re-pinned v0.47.1 → v0.48.0") {
		t.Errorf("the re-pin must say what changed:\n%s", out.String())
	}
}
