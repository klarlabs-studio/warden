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

// #554: status said "unsigned" in a repository without trusted_keys, while
// verify said the same note was "signed by <fingerprint>". Signing and the
// roster are two facts; status must say each as verify sees it, in all four
// combinations of a signing key and a roster.
func TestGoldenFleet_StatusAndVerifyAgreeOnSigning(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		key, roster bool
	}{
		{"key, no roster", true, false},
		{"no key, no roster", false, false},
		{"key, roster", true, true},
		{"no key, roster", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newGoldenRepo(t)
			g.adopt()
			var env []string
			fp := ""
			if tc.key {
				env = []string{"WARDEN_CONFIG_DIR=" + t.TempDir()}
				show, _ := g.wardenEnv(env, "key", "show")
				m := regexp.MustCompile(`fingerprint: (\S+)`).FindStringSubmatch(show)
				if m == nil {
					t.Fatalf("key show: %s", show)
				}
				fp = m[1]
			} else {
				// A config directory that is a file: no key can be created or read.
				blocked := filepath.Join(t.TempDir(), "not-a-dir")
				if err := os.WriteFile(blocked, []byte("x"), 0o600); err != nil {
					t.Fatal(err)
				}
				env = []string{"WARDEN_CONFIG_DIR=" + blocked}
			}
			if tc.roster {
				member := fp
				if member == "" {
					pub, _, err := ed25519.GenerateKey(nil)
					if err != nil {
						t.Fatal(err)
					}
					member = domain.KeyFingerprint(base64.StdEncoding.EncodeToString(pub))
				}
				cfg := goldenConfig + "trusted_keys:\n  - " + member + "\n"
				if err := os.WriteFile(filepath.Join(g.dir, ".warden.yaml"), []byte(cfg), 0o644); err != nil {
					t.Fatal(err)
				}
				g.git("add", ".warden.yaml")
				g.git("commit", "--no-verify", "-m", "a roster")
			}
			g.commit("a gated change")
			if out, code := g.wardenEnv(env, "run", "pre-push"); code != 0 && code != 3 {
				t.Fatalf("gate: %d %s", code, out)
			}

			status, _ := g.wardenEnv(env, "status")
			line := ""
			for _, l := range strings.Split(status, "\n") {
				if strings.HasPrefix(l, "provenance: ") {
					line = l
				}
			}
			verify, vcode := g.wardenEnv(env, "verify", "--commit", "HEAD")
			t.Logf("status:  %s\nverify:  %s", line, strings.TrimSpace(verify))

			if tc.key {
				if !strings.Contains(verify, "signed by "+fp) && !strings.Contains(verify, "signed by trusted "+fp) {
					t.Fatalf("fixture: verify does not name the signer:\n%s", verify)
				}
				if !strings.Contains(line, "signed by "+fp) || strings.Contains(line, "unsigned") {
					t.Errorf("status contradicts verify, which says the note is signed by %s:\n%s", fp, line)
				}
			} else {
				if !strings.Contains(verify, "unsigned") {
					t.Fatalf("fixture: verify does not say the note is unsigned:\n%s", verify)
				}
				if !strings.Contains(line, "unsigned") || strings.Contains(line, "signed by") {
					t.Errorf("status contradicts verify, which says the note is unsigned:\n%s", line)
				}
			}
			// What status promises for an unsigned machine under a roster.
			if !tc.key && tc.roster && (vcode == 0 || !strings.Contains(line, "verify refuses")) {
				t.Errorf("status must say verify refuses, and verify must (exit %d):\n%s\n%s", vcode, line, verify)
			}
			if tc.roster != strings.Contains(line, "enforcing a roster") {
				t.Errorf("status misstates the roster (roster=%v):\n%s", tc.roster, line)
			}
		})
	}
}
