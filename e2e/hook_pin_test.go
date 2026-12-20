package e2e

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// These pin #468: the hook shims record a released, checksum-verified warden,
// and nothing but an explicit command may change that, and only to a release.
// The e2e binary is built with `go build`, so it carries a pseudo-version: the
// exact non-release build the issue is about.

var pinLine = regexp.MustCompile(`(?m)^# pinned: (\S+)$`)

func shimPath(h *harness, hook string) string {
	return filepath.Join(h.dir, ".git", "hooks", hook)
}

func pinOf(t *testing.T, h *harness, hook string) string {
	t.Helper()
	data, err := os.ReadFile(shimPath(h, hook))
	if err != nil {
		t.Fatal(err)
	}
	m := pinLine.FindSubmatch(data)
	if m == nil {
		t.Fatalf("no pin in the %s shim:\n%s", hook, data)
	}
	return string(m[1])
}

// pinTo rewrites a shim's pin to version, the way a released warden wrote it.
func pinTo(t *testing.T, h *harness, hook, version string) {
	t.Helper()
	path := shimPath(h, hook)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	was := pinOf(t, h, hook)
	if err := os.WriteFile(path, []byte(strings.ReplaceAll(string(data), was, version)), 0o755); err != nil {
		t.Fatal(err)
	}
	if got := pinOf(t, h, hook); got != version {
		t.Fatalf("the fixture is wrong: pin %q, want %q", got, version)
	}
}

func releasedPins(t *testing.T) *harness {
	t.Helper()
	h, _ := pushRepo(t)
	for _, hook := range []string{"pre-commit", "pre-push"} {
		pinTo(t, h, hook, "v0.47.1")
	}
	return h
}

// A gate run by a non-release build leaves the released pins alone, and says
// what it would take to change them.
func TestE2E_ARunNeverRepinsTheHooks(t *testing.T) {
	h := releasedPins(t)
	out, code := h.warden("run", "pre-push", "--attest-only")
	if code != 0 {
		t.Fatalf("the gate run failed (%d):\n%s", code, out)
	}
	for _, hook := range []string{"pre-commit", "pre-push"} {
		if got := pinOf(t, h, hook); got != "v0.47.1" {
			t.Errorf("a run re-pinned %s to %s", hook, got)
		}
	}
	if strings.Contains(out, "repinned") {
		t.Errorf("a run reports re-pinning:\n%s", out)
	}
	for _, want := range []string{"pins v0.47.1", "warden hooks repin"} {
		if !strings.Contains(out, want) {
			t.Errorf("the run should say %q:\n%s", want, out)
		}
	}
}

// `warden hooks repin` from a non-release build refuses: it would pin a
// version no shim can download and verify.
func TestE2E_RepinRefusesANonReleaseBuild(t *testing.T) {
	h := releasedPins(t)
	out, code := h.warden("hooks", "repin")
	if code != 2 {
		t.Fatalf("repin from a non-release build: exit %d, want 2:\n%s", code, out)
	}
	if !strings.Contains(out, "not a release") {
		t.Errorf("the refusal should say the build is not a release:\n%s", out)
	}
	if got := pinOf(t, h, "pre-push"); got != "v0.47.1" {
		t.Errorf("a refused repin moved the pin to %s", got)
	}
}

// An explicit release is pinned exactly; anything that is not a plain
// vMAJOR.MINOR.PATCH is refused and changes nothing.
func TestE2E_RepinToANamedRelease(t *testing.T) {
	h := releasedPins(t)
	out, code := h.warden("hooks", "repin", "v0.48.2")
	if code != 0 {
		t.Fatalf("repin v0.48.2: exit %d:\n%s", code, out)
	}
	for _, hook := range []string{"pre-commit", "pre-push"} {
		if got := pinOf(t, h, hook); got != "v0.48.2" {
			t.Errorf("%s pins %s, want v0.48.2", hook, got)
		}
	}
	for _, bad := range []string{"v0.48.3-0.20261219204400-1116054efd96", "v0.48.2+dirty", "dev+1116054efd96", "latest", "0.48"} {
		out, code := h.warden("hooks", "repin", bad)
		if code != 2 {
			t.Errorf("repin %s: exit %d, want 2:\n%s", bad, code, out)
		}
		if got := pinOf(t, h, "pre-push"); got != "v0.48.2" {
			t.Fatalf("repin %s moved the pin to %s", bad, got)
		}
	}
}
