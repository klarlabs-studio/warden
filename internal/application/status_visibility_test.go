package application

import (
	"errors"
	"strings"
	"testing"

	"go.klarlabs.de/warden/internal/domain"
)

// ADR 0015 §1: when status publishing is on and the gate passed, the result
// says what became of warden/gate, so a caller can see a missing status
// without parsing a warning. The reason comes from a fixed set and never
// carries the forge's own words, which can include a token.
func TestRunner_ReportsWhatBecameOfTheGateStatus(t *testing.T) {
	const leaked = "gh: Bad credentials ghp_0123456789abcdefSECRET (HTTP 401)"
	tests := []struct {
		name   string
		setup  func(t *testing.T, f *scopeFixture)
		state  string
		reason StatusReason
		posts  int
	}{
		{"posted", nil, StatusSuccess, "", 1},
		{"partial gate posts pending, which is not not-published", func(t *testing.T, f *scopeFixture) {
			f.git.ancestors = []AnchorCandidate{f.anchor(t, "anc1", f.signer, nil)}
		}, StatusPending, "", 1},
		{"the forge refused the post", func(t *testing.T, f *scopeFixture) {
			f.forge.statusErr = errors.New(leaked)
		}, StatusNotPublished, StatusReasonPostFailed, 1},
		{"no forge on this machine", func(t *testing.T, f *scopeFixture) {
			f.forge.available = false
		}, StatusNotPublished, StatusReasonForgeUnavailable, 0},
		{"the commit could not be put on the remote", func(t *testing.T, f *scopeFixture) {
			f.git.anchorErr = errors.New(leaked)
		}, StatusNotPublished, StatusReasonAnchorPushFailed, 0},
		{"the note never reached the remote", func(t *testing.T, f *scopeFixture) {
			f.git.pushNotesErr = errors.New(leaked)
		}, StatusNotPublished, StatusReasonNoteNotPublished, 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := newScopeFixture(t)
			if tc.setup != nil {
				tc.setup(t, f)
			}
			res, _, err := f.run(t)
			if err != nil {
				t.Fatal(err)
			}
			if res.Outcome != domain.OutcomePassed {
				t.Fatalf("fixture: want a passing gate, got %s", res.Outcome)
			}
			if len(f.forge.statuses) != tc.posts {
				t.Fatalf("posted %+v, want %d post(s)", f.forge.statuses, tc.posts)
			}
			if res.Status == nil {
				t.Fatal("status publishing is on and the gate passed: the result must say what became of the status")
			}
			if res.Status.State != tc.state || res.Status.Reason != tc.reason {
				t.Fatalf("status %+v, want state %q reason %q", *res.Status, tc.state, tc.reason)
			}
			if strings.Contains(string(res.Status.Reason), "ghp_") || strings.Contains(string(res.Status.Reason), "credentials") {
				t.Fatalf("the reason carries forge output: %q", res.Status.Reason)
			}
			if tc.state == StatusNotPublished && !res.Status.Reason.Known() {
				t.Fatalf("reason %q is not one of the fixed set", res.Status.Reason)
			}
		})
	}
}

// No status is meant to be posted: the result says nothing about one.
func TestRunner_SaysNothingAboutAStatusNobodyAskedFor(t *testing.T) {
	f := newScopeFixture(t)
	f.cfg.Status = domain.StatusConfig{}
	res, _, err := f.run(t)
	if err != nil {
		t.Fatal(err)
	}
	if res.Outcome != domain.OutcomePassed || len(f.forge.statuses) != 0 {
		t.Fatalf("fixture: outcome %s, statuses %+v", res.Outcome, f.forge.statuses)
	}
	if res.Status != nil {
		t.Fatalf("status publishing is off, yet the result reports %+v", *res.Status)
	}
}

// The reasons are a contract: Kiln may read them. Renaming one is a breaking
// change for whoever counts them, so the set is pinned here.
func TestStatusReasons_ArePinned(t *testing.T) {
	got := []string{}
	for _, r := range StatusReasons() {
		got = append(got, string(r))
	}
	want := []string{"note-not-published", "forge-unavailable", "anchor-push-failed", "post-failed"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("reasons %v, want %v", got, want)
	}
	if StatusNotPublished != "not-published" || StatusSuccess != "success" || StatusPending != "pending" {
		t.Fatal("the status states are a contract and must not be renamed")
	}
	if StatusReason("post-failed: 401").Known() {
		t.Fatal("a reason outside the set must not count as known")
	}
}
