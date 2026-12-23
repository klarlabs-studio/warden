package cli

import (
	"bytes"
	"strings"
	"testing"

	"go.klarlabs.de/warden/internal/application"
	"go.klarlabs.de/warden/internal/domain"
)

// #526: git opens the connection before the pre-push hook runs, so a long
// gate can outlive it, and the push fails after the gate passed. The last
// line of a pass that git completes says the gate passed and to push again
// if the push fails. It promises nothing about reuse.
func TestPushAgainLine_IsTheLastLineOfAPassGitCompletes(t *testing.T) {
	sha := "0123456789abcdef0123456789abcdef01234567"
	res := application.RunResult{Outcome: domain.OutcomePassed, Provenance: "published", GitCompletesPush: true,
		Record: &domain.RunRecord{CommitSHA: sha}, Warnings: []string{"some warning"}}
	var out bytes.Buffer
	if code := runPrePushExit(res, &out); code != 0 {
		t.Fatalf("exit %d, want 0", code)
	}
	lines := strings.Split(strings.TrimRight(out.String(), "\n"), "\n")
	last := lines[len(lines)-1]
	for _, want := range []string{"gate passed", sha[:12], "git push"} {
		if !strings.Contains(last, want) {
			t.Fatalf("the last line %q must say %q\n%s", last, want, out.String())
		}
	}
	if strings.Contains(strings.ToLower(last), "reuse") {
		t.Fatalf("the line must not promise reuse: %q", last)
	}
}

// No such line where git does not complete the push: a failed gate, an
// --attest-only run (no push), warden's own push (exit 3), and incomplete
// provenance (exit 4, git's push is stopped).
func TestPushAgainLine_OnlyWhenGitCompletesThePush(t *testing.T) {
	for name, res := range map[string]application.RunResult{
		"failed":                {Outcome: domain.OutcomeFailed, GitCompletesPush: true},
		"attest-only":           {Outcome: domain.OutcomePassed, Provenance: "published", AttestOnly: true},
		"warden pushed":         {Outcome: domain.OutcomePassed, Provenance: "published", PushPerformed: true},
		"provenance incomplete": {Outcome: domain.OutcomePassed, Provenance: "local", GitCompletesPush: true},
	} {
		t.Run(name, func(t *testing.T) {
			var out bytes.Buffer
			runPrePushExit(res, &out)
			if strings.Contains(out.String(), "run git push again") {
				t.Fatalf("printed the push-again line:\n%s", out.String())
			}
		})
	}
}
