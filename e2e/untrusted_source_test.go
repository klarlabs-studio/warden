package e2e

import (
	"encoding/json"
	"strings"
	"testing"
)

// #485. The PR head is gated by this repository's key; its squash lands on
// main with no note. An observer that does not trust that key (fleet runs
// with its own configuration directory, which holds another key) sees the
// squash's exact tree gated by a validly signed run it cannot trust. That is
// unattributable, not a bypass: the gate demonstrably ran on this content.
// It is not reattestable either, since reattest would refuse the source.
func TestGoldenFleet_SquashGatedByAnUntrustedKeyIsNotABypass(t *testing.T) {
	t.Parallel()
	config := "hooks: { pre_push: true }\nsteps: { pre_push: [lint] }\ncommands: { lint: \"true\" }\nrules: []\n"
	s, head, squash := newSquashRepo(t, config)

	got := s.classify()
	if got.Commits != 2 || got.Bypassed != 0 || got.Unattributable != 1 || got.Reattestable != 0 {
		t.Fatalf("fleet = %+v: want the squash unattributable, not bypassed", got)
	}

	out, _ := s.warden("audit", "--format", "json")
	var rep struct {
		Commits []struct {
			SHA                 string `json:"sha"`
			Validated           bool   `json:"validated"`
			UntrustedSourceFrom string `json:"untrusted_source_from"`
			UntrustedSigner     string `json:"untrusted_signer"`
		} `json:"commits"`
	}
	if err := json.Unmarshal([]byte(out), &rep); err != nil {
		t.Fatalf("audit --format json: %v\n%s", err, out)
	}
	fp := s.fingerprint()
	found := false
	for _, c := range rep.Commits {
		if c.SHA == squash {
			found = true
			if c.Validated || c.UntrustedSourceFrom != head || c.UntrustedSigner == "" || !strings.HasPrefix(fp, c.UntrustedSigner) {
				t.Errorf("squash: validated %v, untrusted source %q, signer %q; want unvalidated, %s, a prefix of %s",
					c.Validated, c.UntrustedSourceFrom, c.UntrustedSigner, head, fp)
			}
		}
	}
	if !found {
		t.Fatalf("audit --format json does not list the squash %s\n%s", squash, out)
	}
	out, _ = s.warden("doctor")
	if strings.Contains(out, "bypass") && !strings.Contains(out, "0 bypass") || !strings.Contains(out, "UNATTRIBUTABLE") || !strings.Contains(out, "untrusted key") {
		t.Errorf("doctor must call the squash unattributable, naming the untrusted key, and no bypass:\n%s", out)
	}

	// The repository's own key holder trusts it: the same squash is the
	// ordinary reattestable gap, as before.
	out, _ = s.run("doctor")
	if !strings.Contains(out, "reattestable from "+head[:7]) {
		t.Errorf("for the key holder the squash must stay reattestable from the head:\n%s", out)
	}
}
