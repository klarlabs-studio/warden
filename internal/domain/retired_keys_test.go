package domain

import (
	"strings"
	"testing"
)

const sha40 = "0123456789abcdef0123456789abcdef01234567"

// retired_keys (ADR 0014 §3): each entry names a real key and the exact
// commit it may vouch up to. A typo would silently trust nobody, or trust a
// key without bound, so both are refused.
func TestConfig_ValidateRetiredKeys(t *testing.T) {
	for _, tc := range []struct {
		name string
		rk   RetiredKey
		want string
	}{
		{"valid", RetiredKey{Key: "0123456789abcdef", LastSigned: sha40}, ""},
		{"bad key", RetiredKey{Key: "not-a-key", LastSigned: sha40}, "retired_keys[0]"},
		{"no bound", RetiredKey{Key: "0123456789abcdef"}, "last_signed"},
		{"abbreviated bound", RetiredKey{Key: "0123456789abcdef", LastSigned: "0123456"}, "last_signed"},
		{"a ref, not a commit", RetiredKey{Key: "0123456789abcdef", LastSigned: "main"}, "last_signed"},
	} {
		err := Config{RetiredKeys: []RetiredKey{tc.rk}}.Validate()
		switch {
		case tc.want == "" && err != nil:
			t.Errorf("%s: unexpected error %v", tc.name, err)
		case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
			t.Errorf("%s: error %v, want it to mention %q", tc.name, err, tc.want)
		}
	}
}

// Through extends, retired keys union like trusted_keys, and a child cannot
// widen the base's bound for the same key: that would extend a retired key's
// reach in a diff that does not look like a trust change.
func TestOverlayOnto_RetiredKeysBaseBoundWins(t *testing.T) {
	other := "1111111111111111111111111111111111111111"
	base := Config{RetiredKeys: []RetiredKey{{Key: "0123456789abcdef", LastSigned: sha40}}}
	child := Config{RetiredKeys: []RetiredKey{
		{Key: "0123456789abcdef", LastSigned: other},
		{Key: "fedcba9876543210", LastSigned: other},
	}}
	got := child.OverlayOnto(base).RetiredKeys
	if len(got) != 2 || got[0] != base.RetiredKeys[0] || got[1].Key != "fedcba9876543210" {
		t.Errorf("retired_keys = %+v, want the base's entry kept and the child's new key added", got)
	}
}

// An anchor with only retired keys still judges signers: it names who may
// vouch, and for how long.
func TestTrustAnchor_RetiredKeysAloneJudge(t *testing.T) {
	a := TrustAnchor{Source: AnchorRoster, Retired: []RetiredKey{{Key: "0123456789abcdef", LastSigned: sha40}}}
	if !a.Judges() {
		t.Error("a roster of retired keys is still an anchor")
	}
}
