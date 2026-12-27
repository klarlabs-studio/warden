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

const goldenConfig = "hooks: { pre_push: true }\nsteps: { pre_push: [lint] }\ncommands: { lint: \"true\" }\nrules: []\n"

// ADR 0014 rows 3 and 9, built to a known shape: a repository whose committed
// roster names a key that is not this machine's, and a gated two-commit push
// signed by this machine. The right answer exists independently of warden:
// nothing the roster names vouches for either commit. Before ADR 0014 doctor
// called the tip verified and the other commit covered.
func TestGoldenFleet_ARosterJudgesTheSigner(t *testing.T) {
	t.Parallel()
	g := newGoldenRepo(t)
	g.adopt()
	env := []string{"WARDEN_CONFIG_DIR=" + t.TempDir()}
	if out, code := g.wardenEnv(env, "trust", "add"); code != 0 {
		t.Fatalf("trust add: %d %s", code, out)
	}
	show, code := g.wardenEnv(env, "key", "show")
	m := regexp.MustCompile(`fingerprint: (\S+)`).FindStringSubmatch(show)
	if code != 0 || m == nil {
		t.Fatalf("key show: %d %s", code, show)
	}
	machineFP := m[1]

	pub, _, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	otherFP := domain.KeyFingerprint(base64.StdEncoding.EncodeToString(pub))
	if err := os.WriteFile(filepath.Join(g.dir, ".warden.yaml"), []byte(goldenConfig+"trusted_keys:\n  - "+otherFP+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	g.git("add", ".warden.yaml")
	g.git("commit", "--no-verify", "-m", "roster: a key that is not this machine's")
	g.commit("work, first of two")
	g.commit("work, second of two")
	if out, code := g.wardenEnv(env, "run", "pre-push"); code != 0 && code != 3 {
		t.Fatalf("gate: %d %s", code, out)
	}
	g.git("push", "--no-verify", "origin", "main")

	out, code := g.wardenEnv(env, "doctor", "--ci")
	if code != 3 {
		t.Errorf("doctor --ci exited %d, want 3: nothing the roster names vouches for the push\n%s", code, out)
	}
	for _, want := range []string{
		"NOT ANCHORED: signed by a key outside the roster (" + machineFP + ")",
		"whose note fails: signed by a key outside the roster",
		"signers judged against the roster at",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("doctor output missing %q:\n%s", want, out)
		}
	}

	// Pins replace the roster, as in verify: pinning this machine's key is a
	// trust decision the operator makes, and under it the push is verified.
	out, code = g.wardenEnv(env, "doctor", "--ci", "--key", machineFP)
	if !strings.Contains(out, "signers judged against 1 pinned key(s)") || strings.Contains(out, "NOT ANCHORED") {
		t.Errorf("doctor --key %s (exit %d) should judge against the pin and accept the push:\n%s", machineFP, code, out)
	}

	got := g.classify()
	if got.TrustAnchor != "roster" {
		t.Errorf("fleet trust_anchor = %q, want roster: the repository commits one (ADR 0014 §7)", got.TrustAnchor)
	}
	if got.Untrusted < 2 || got.Bypassed != 0 {
		t.Errorf("fleet: untrusted = %d, bypassed = %d; want the tip and its span untrusted, nothing bypassed (%+v)", got.Untrusted, got.Bypassed, got)
	}
	sum := got.Verified + got.Covered + got.Affected + got.NotRechecked + got.Bypassed + got.Reattestable +
		got.Unattributable + got.Unpushed + got.Defective + got.Untrusted
	if sum != got.Commits {
		t.Errorf("buckets sum to %d but there are %d commits (%+v)", sum, got.Commits, got)
	}
}

// ADR 0014 §5: no anchor under --require-anchor, and a roster warden cannot
// read, are both "could not run" (exit 1), never a report with signers
// unjudged.
func TestGoldenFleet_DoctorFailsClosedOnTheAnchor(t *testing.T) {
	t.Parallel()
	g := newGoldenRepo(t)
	g.adopt()
	g.commit("gated")
	g.gate()

	if out, code := g.warden("doctor", "--ci"); code != 0 || !strings.Contains(out, "signers not judged: no trusted_keys roster and no --key") {
		t.Errorf("without an anchor doctor runs and says it did not judge signers (exit %d):\n%s", code, out)
	}
	if got := g.classify(); got.TrustAnchor != "none" {
		t.Errorf("fleet trust_anchor = %q, want none: flagged, not failed (ADR 0014 §7)", got.TrustAnchor)
	}
	if out, code := g.warden("fleet", "status", g.dir); code != 0 || !strings.Contains(out, "1 without a trust anchor (signers not judged): ") {
		t.Errorf("fleet must name the repository without an anchor and still exit 0 (exit %d):\n%s", code, out)
	}
	if out, code := g.warden("doctor", "--ci", "--require-anchor"); code != 1 || !strings.Contains(out, "no trust anchor") {
		t.Errorf("--require-anchor with no anchor: exit %d, want 1 (could not run)\n%s", code, out)
	}

	if err := os.WriteFile(filepath.Join(g.dir, ".warden.yaml"), []byte(goldenConfig+"trusted_keys: [unterminated\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	g.git("add", ".warden.yaml")
	g.git("commit", "--no-verify", "-m", "a roster warden cannot read")
	g.git("push", "--no-verify", "origin", "main")
	if out, code := g.warden("doctor", "--ci"); code != 1 || !strings.Contains(out, "cannot read the trusted_keys roster") {
		t.Errorf("an unreadable roster: exit %d, want 1 (could not run), never signers unjudged\n%s", code, out)
	}
}
