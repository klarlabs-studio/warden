package e2e

import (
	"crypto/ed25519"
	"encoding/base64"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"go.klarlabs.de/warden/internal/domain"
)

// ADR 0014 §3, built to a known shape: this machine gates a push, the roster
// then rotates to a new key and retires this machine's key at that push's
// tip, and this machine gates one more push. The right answer exists
// independently of warden: the first push is within the retired key's bound
// and stays verified; the second is after it and is refused.
func TestGoldenFleet_ARetiredKeyVouchesUpToLastSigned(t *testing.T) {
	t.Parallel()
	g := newGoldenRepo(t)
	g.adopt()
	env := []string{"WARDEN_CONFIG_DIR=" + t.TempDir()}
	if out, code := g.wardenEnv(env, "trust", "add"); code != 0 {
		t.Fatalf("trust add: %d %s", code, out)
	}
	show, _ := g.wardenEnv(env, "key", "show")
	m := regexp.MustCompile(`fingerprint: (\S+)`).FindStringSubmatch(show)
	if m == nil {
		t.Fatalf("key show: %s", show)
	}
	oldFP := m[1]
	gate := func() {
		if out, code := g.wardenEnv(env, "run", "pre-push"); code != 0 && code != 3 {
			t.Fatalf("gate: %d %s", code, out)
		}
		g.git("push", "--no-verify", "origin", "main")
	}

	g.commit("first push")
	gate()
	firstTip := g.revParse("HEAD")

	pub, _, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	newFP := domain.KeyFingerprint(base64.StdEncoding.EncodeToString(pub))
	roster := goldenConfig + "trusted_keys:\n  - " + newFP + "\nretired_keys:\n  - key: " + oldFP + "\n    last_signed: " + firstTip + "\n"
	if err := os.WriteFile(filepath.Join(g.dir, ".warden.yaml"), []byte(roster), 0o644); err != nil {
		t.Fatal(err)
	}
	g.git("add", ".warden.yaml")
	g.git("commit", "--no-verify", "-m", "rotate: retire the old key at the first push")
	g.commit("second push, still signed by the retired key")
	gate()
	secondTip := g.revParse("HEAD")

	out, code := g.wardenEnv(env, "doctor", "--ci")
	if code != 3 {
		t.Errorf("doctor --ci exited %d, want 3: the second push is past the retired key's bound\n%s", code, out)
	}
	lines := map[string]string{}
	for _, l := range strings.Split(out, "\n") {
		for _, sha := range []string{firstTip, secondTip} {
			if strings.HasPrefix(l, "  ") && strings.Contains(l, " "+sha[:12]+" ") {
				lines[sha] = l
			}
		}
	}
	if l := lines[firstTip]; !strings.Contains(l, "✓") || strings.Contains(l, "NOT ANCHORED") {
		t.Errorf("the first push is within the bound and must stay verified: %q", l)
	}
	if l := lines[secondTip]; !strings.Contains(l, "signed by retired key "+oldFP+" on a commit that is not its last_signed "+firstTip[:12]+" or one of its ancestors") {
		t.Errorf("the second push is past the bound and must be refused, naming it: %q", l)
	}
	if !strings.Contains(out, "(1 trusted, 1 retired)") {
		t.Errorf("the anchor line must count the retired key:\n%s", out)
	}

	// verify agrees with doctor about both commits (#497), and pinned keys
	// replace the roster, retired keys included.
	for _, tc := range []struct {
		args []string
		ok   bool
		why  string
	}{
		{[]string{"verify", "--commit", firstTip}, true, "within the bound, as doctor says"},
		{[]string{"verify", "--commit", secondTip}, false, "past the bound, as doctor says"},
		{[]string{"verify", "--key", newFP, "--commit", firstTip}, false, "a pinned --key ignores retired_keys"},
	} {
		if out, code := g.wardenEnv(env, tc.args...); (code == 0) != tc.ok {
			t.Errorf("%v exited %d (%s):\n%s", tc.args, code, tc.why, out)
		}
	}
	// attest's statement says what verify says (#500): within the bound the
	// signer is trusted, past it not.
	for sha, want := range map[string]bool{firstTip: true, secondTip: false} {
		out, code := g.wardenEnv(env, "attest", "--commit", sha)
		if code != 0 {
			t.Fatalf("attest %s exited %d:\n%s", sha[:12], code, out)
		}
		if got := regexp.MustCompile(`"trusted":\s*true`).MatchString(out); got != want {
			t.Errorf("attest %s: trusted=%v, want %v:\n%s", sha[:12], got, want, out)
		}
	}
}
