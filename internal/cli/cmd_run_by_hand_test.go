package cli

import (
	"errors"
	"os"
	"strings"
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

// git pushes on exit 0: only a commit the remote has, or a clear --local, may
// let a push go on whose refs warden never saw.
func TestLostRefs(t *testing.T) {
	for name, tc := range map[string]struct {
		pushed, rewritten, local bool
		err                      error
		want                     int
		says                     string
	}{
		"already pushed":         {pushed: true, want: 0, says: "already on origin"},
		"not pushed":             {want: 4, says: "is not on origin yet"},
		"rebased, not forced":    {rewritten: true, want: 4, says: "--force-with-lease"},
		"the remote is silent":   {err: errors.New("no route"), want: 4, says: "no route"},
		"only the check, please": {local: true, want: 0, says: "no note was published"},
	} {
		notice, code := lostRefs("origin", "abc", tc.pushed, tc.rewritten, tc.err, tc.local)
		if code != tc.want || !strings.Contains(notice, tc.says) || !tc.local && !strings.Contains(notice, "use_stdin: true") {
			t.Errorf("%s: %d %q", name, code, notice)
		}
	}
}

func TestStartedByGit(t *testing.T) {
	t.Setenv("WARDEN_HOOK", "")
	t.Setenv("GIT_PREFIX", "")
	if !startedByGit() {
		t.Error("git sets GIT_PREFIX, also to nothing")
	}
	t.Setenv("WARDEN_HOOK", "pre-push")
	if startedByGit() {
		t.Error("inside a step the variable belongs to the outer push")
	}
	t.Setenv("WARDEN_HOOK", "")
	if err := os.Unsetenv("GIT_PREFIX"); err != nil {
		t.Fatal(err)
	}
	if startedByGit() {
		t.Error("a shell does not set GIT_PREFIX")
	}
}
