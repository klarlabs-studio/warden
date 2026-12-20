package cli

import (
	"bytes"
	"strings"
	"testing"

	"go.klarlabs.de/warden/internal/domain"
)

// #470 (1): "never downgrade" is strict. A pin that is not a release (dev,
// garbage, an overflowing number) may be newer than the running release, so
// it is never auto-replaced: only an empty pin or a parseable older release.
func TestAutoRepins_NeverReplacesAPinItCannotOrder(t *testing.T) {
	for _, pin := range []string{"dev+1116054efd96", "latest", "garbage", "v9999999999999999999999.0.0", "v0.48.3-0.20261219232304-fd37c1b8fc8a+dirty", "v0.49.0-rc.1"} {
		if autoRepins(pin, "v0.48.0") {
			t.Errorf("autoRepins(%q, v0.48.0) = true; a pin that cannot be ordered must not be replaced", pin)
		}
	}
	if !autoRepins("", "v0.48.0") || !autoRepins("v0.47.1", "v0.48.0") {
		t.Error("an empty pin or an older release must still be re-pinned")
	}
}

// #470 (5): a version with surrounding whitespace is not a release: it would
// be written into the shim and break the download URL.
func TestIsReleaseVersion_RejectsWhitespace(t *testing.T) {
	for _, v := range []string{" v1.2.3", "v1.2.3 ", "v1.2.3\n", "\tv1.2.3"} {
		if domain.IsReleaseVersion(v) {
			t.Errorf("IsReleaseVersion(%q) = true", v)
		}
	}
	if !domain.IsReleaseVersion("v1.2.3") {
		t.Error("IsReleaseVersion(v1.2.3) = false")
	}
}

// #470 (4): 0.48.0 and v0.48.0 are one version; no drift is reported.
func TestRepinTargets_IgnoresTheVPrefix(t *testing.T) {
	installed := map[domain.Hook]bool{domain.PrePush: true}
	if got := repinTargets(installed, map[domain.Hook]string{domain.PrePush: "0.48.0"}, "v0.48.0"); len(got) != 0 {
		t.Errorf("pin 0.48.0, running v0.48.0: targets %v, want none", got)
	}
	if got := repinTargets(installed, map[domain.Hook]string{domain.PrePush: "v0.48.0"}, "0.48.0"); len(got) != 0 {
		t.Errorf("pin v0.48.0, running 0.48.0: targets %v, want none", got)
	}
}

// #470 (3): when the pin is newer than the running release, the notice says
// so and suggests upgrading warden, never a repin to the older release.
func TestHookPins_ANewerPinSuggestsUpgradingWarden(t *testing.T) {
	gitRepo(t)
	if code, _, errb := run("init", "--pin", "v0.48.0", "--hooks=pre-push"); code != 0 {
		t.Fatalf("init: %d %s", code, errb)
	}
	var out bytes.Buffer
	hookPins(&out, "v0.47.0")
	msg := out.String()
	if strings.Contains(msg, "warden hooks repin v0.47.0") {
		t.Errorf("the notice suggests a downgrade:\n%s", msg)
	}
	for _, want := range []string{"newer", "upgrade warden"} {
		if !strings.Contains(msg, want) {
			t.Errorf("the notice should say %q:\n%s", want, msg)
		}
	}
}

// #470 (5): a --pin or repin argument with whitespace is refused, not
// written into the shim.
func TestPinArguments_RejectWhitespace(t *testing.T) {
	gitRepo(t)
	if code, _, _ := run("init", "--pin", " v1.2.3 ", "--hooks=pre-push"); code != 2 {
		t.Errorf("init --pin ' v1.2.3 ': exit %d, want 2", code)
	}
	if code, _, errb := run("init", "--pin", "v1.2.3", "--hooks=pre-push"); code != 0 {
		t.Fatalf("init: %d %s", code, errb)
	}
	if code, _, _ := run("hooks", "repin", "v1.2.4\n"); code != 2 {
		t.Errorf("hooks repin 'v1.2.4\\n': exit %d, want 2", code)
	}
}
