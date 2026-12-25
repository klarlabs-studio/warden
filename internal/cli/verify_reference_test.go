package cli

import (
	"strings"
	"testing"

	"go.klarlabs.de/warden/internal/domain"
)

// Review of 7f3380da, (a): on one commit, --require-reference-steps is a gate
// like --min-profile, so it needs a pinned --key; the roster in the checkout
// under test cannot vouch for that checkout. The plain --against report keeps
// the fallback: it decides nothing. --range reads its roster from BASE.
func TestRefuseReference_RequireNeedsAPinnedKeyOnOneCommit(t *testing.T) {
	for name, tc := range map[string]struct {
		against, rangeSpec, keys string
		require, refused         bool
	}{
		"require, no key":        {"origin/main", "", "", true, true},
		"require, pinned key":    {"origin/main", "", "abc123", true, false},
		"report only, no key":    {"origin/main", "", "", false, false},
		"range, require, no key": {"", "origin/main..HEAD", "", true, false},
		"require, no reference":  {"", "", "abc123", true, true},
	} {
		t.Run(name, func(t *testing.T) {
			msg := refuseReference(tc.against, tc.require, tc.rangeSpec, tc.keys, domain.ProofKeyCommit)
			if (msg != "") != tc.refused {
				t.Errorf("refused = %q, want refused %v", msg, tc.refused)
			}
		})
	}
	if msg := refuseReference("origin/main", true, "", "", domain.ProofKeyCommit); !strings.Contains(msg, "--key") {
		t.Errorf("the refusal must name --key: %q", msg)
	}
}

// Review of 7f3380da, (c): a comparison that could not be made is not "did
// not run a step": it has a reason and a text of its own.
func TestReasonHint_ReferenceUnavailableIsItsOwnReason(t *testing.T) {
	missing, unavailable := reasonHint(domain.ReasonReferenceSteps), reasonHint(domain.ReasonReferenceUnavailable)
	if missing == unavailable || strings.Contains(unavailable, "did not run") || !strings.Contains(unavailable, "comparison") {
		t.Errorf("hints: missing %q, unavailable %q", missing, unavailable)
	}
}
