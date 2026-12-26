package cli

import (
	"testing"

	"go.klarlabs.de/warden/internal/application"
	"go.klarlabs.de/warden/internal/domain"
)

func TestParseRunArgsByHand(t *testing.T) {
	for _, tc := range []struct {
		args []string
		ok   bool
	}{
		{[]string{"--publish"}, true},
		{[]string{"--local"}, true},
		{[]string{"--publish", "--local"}, false},
		{[]string{"--attest-only", "--publish"}, false},
		{[]string{"--attest-only", "--local"}, false},
		{[]string{"--local", "--merge-result", "origin/main"}, false},
		{[]string{"--publish", "--existing-hook", "x"}, false},
	} {
		if _, err := parseRunArgs(tc.args); (err == nil) != tc.ok {
			t.Errorf("%v: err = %v, want ok = %v", tc.args, err, tc.ok)
		}
	}
}

// Only a pass that was meant to stay local may be a success: a publication
// that was asked for and failed is not.
func TestKeptLocal(t *testing.T) {
	kept := application.RunResult{ByHand: true, Outcome: domain.OutcomePassed, Provenance: "local"}
	withheld := kept
	withheld.Provenance, withheld.NoteWithheld = "missing", true
	if !keptLocal(kept) || !keptLocal(withheld) {
		t.Error("a passed gate by hand is kept local, with its note or without one")
	}
	for name, change := range map[string]func(*application.RunResult){
		"publication failed": func(r *application.RunResult) { r.PublishFailed = true },
		"no note":            func(r *application.RunResult) { r.Provenance = "missing" },
		"checks failed":      func(r *application.RunResult) { r.Outcome = domain.OutcomeFailed },
		"git's own push":     func(r *application.RunResult) { r.ByHand = false },
	} {
		res := kept
		change(&res)
		if keptLocal(res) {
			t.Errorf("%s: must not count as kept local", name)
		}
	}
}
