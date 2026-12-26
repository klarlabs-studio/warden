package cli

import (
	"slices"
	"strings"
	"testing"

	"go.klarlabs.de/warden/internal/application"
)

func TestParseRunArgs_ExistingHook(t *testing.T) {
	opts, err := parseRunArgs([]string{"--existing-hook", "/h", "--", "origin", "--attest-only"})
	if err != nil || opts.existingHook != "/h" || opts.attestOnly || !slices.Equal(opts.hookArgs, []string{"origin", "--attest-only"}) {
		t.Errorf("%+v %v: what follows -- is git's", opts, err)
	}
	for _, args := range [][]string{
		{"--existing-hook"},
		{"--", "origin"},
		{"--existing-hook", "/h", "--attest-only"},
		{"--existing-hook", "/h", "--merge-result", "origin/main"},
	} {
		if _, err := parseRunArgs(args); err == nil {
			t.Errorf("%v must be refused", args)
		}
	}
}

func TestEnableFlags(t *testing.T) {
	for _, tc := range []struct {
		args string
		pin  string
		keep bool
		ok   bool
	}{
		{"enable pre-push", "", false, true},
		{"enable pre-push --pin v1.0.0", "v1.0.0", false, true},
		{"enable pre-push --keep-existing", "", true, true},
		{"enable pre-push --keep-existing --pin v1.0.0", "v1.0.0", true, true},
		{"enable pre-push --pin", "", false, false},
		{"enable pre-push --keep", "", false, false},
	} {
		pin, keep, rest, ok := enableFlags(strings.Fields(tc.args))
		if ok != tc.ok || (ok && (pin != tc.pin || keep != tc.keep || len(rest) != 2)) {
			t.Errorf("%s: %q %v %v %v", tc.args, pin, keep, rest, ok)
		}
	}
	// Disabling takes no flags: restoring is what it does.
	if _, _, rest, ok := enableFlags([]string{"disable", "pre-push", "--keep-existing"}); ok && len(rest) == 2 {
		t.Error("disable must not accept --keep-existing")
	}
}

func TestOwnPushRefs(t *testing.T) {
	push := &application.OwnPush{Remote: "origin", Branch: "f", Commit: "new1"}
	refs := "refs/tags/v1 t1 refs/tags/v1 0000\nHEAD old1 refs/heads/f base\n"
	if got := ownPushRefs(refs, push); got != "HEAD new1 refs/heads/f base\n" {
		t.Errorf("only the branch warden pushes, with its commit: %q", got)
	}
	if got := ownPushRefs("", push); got != "refs/heads/f new1 refs/heads/f 0000\n" {
		t.Errorf("no line from git: %q", got)
	}
}
