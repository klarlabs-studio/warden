package cli

import (
	"bytes"
	"strings"
	"testing"

	"go.klarlabs.de/warden/internal/domain"
	"go.klarlabs.de/warden/internal/service"
)

// ADR 0015 §2.7: exit 2 is a bad invocation, decided before anything is
// read or posted.
func TestStatusPublish_BadInvocationsExitTwo(t *testing.T) {
	full := strings.Repeat("a", 40)
	for _, tc := range []struct {
		name string
		args []string
		says string
	}{
		{"no commit", []string{"--key", "fp"}, "--commit"},
		{"no key", []string{"--commit", full}, "--key"},
		{"a trusted anchor that is a revision", []string{"--commit", full, "--key", "fp", "--trusted-anchor", "main"}, "--trusted-anchor"},
		{"an unknown profile", []string{"--commit", full, "--key", "fp", "--min-profile", "lax"}, "--min-profile"},
		{"a stray argument", []string{"--commit", full, "--key", "fp", "extra"}, "extra"},
		{"a malformed retired key", []string{"--commit", full, "--retired-key", "fp"}, "retired-key"},
		{"an unknown flag", []string{"--commit", full, "--key", "fp", "--force"}, "force"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out, errb bytes.Buffer
			if code := cmdStatusPublish(tc.args, &out, &errb); code != 2 {
				t.Fatalf("exit %d, want 2\n%s%s", code, out.String(), errb.String())
			}
			if !strings.Contains(errb.String(), tc.says) {
				t.Fatalf("stderr does not name %q:\n%s", tc.says, errb.String())
			}
		})
	}
}

// Each outcome has its exit code and says what happened, plainly. A stale
// success names the commit, the context and the note's new state, and says
// it is not retried.
func TestStatusPublish_ReportsEachOutcome(t *testing.T) {
	sha := "0123456789abcdef0123456789abcdef01234567"
	repo := domain.ForgeRepo{Host: "github.com", Owner: "acme", Name: "widget"}
	base := service.StatusPublishResult{Commit: sha, Repo: repo, Context: "warden/gate", Base: strings.Repeat("b", 40),
		BaseSource: "remote HEAD", NoteBlob: strings.Repeat("c", 40)}
	with := func(f func(*service.StatusPublishResult)) service.StatusPublishResult {
		r := base
		f(&r)
		return r
	}
	for _, tc := range []struct {
		name  string
		res   service.StatusPublishResult
		code  int
		says  []string
		never []string
	}{
		{"posted", with(func(r *service.StatusPublishResult) {
			r.Outcome = service.StatusPublishPosted
			r.Notices = []string{"the commit's own .warden.yaml asks for status \"ci / Test\""}
		}), 0, []string{"posted warden/gate success", "0123456789ab", "acme/widget", "ci / Test"}, nil},
		{"refused", with(func(r *service.StatusPublishResult) {
			r.Outcome = service.StatusPublishRefused
			r.Refusals = []string{"the note records an affected scope"}
			r.Notices = []string{"git: the private ref refs/warden/private/1-ab stayed"}
		}), 1, []string{"NOT posted", "affected scope", "refs/warden/private/1-ab stayed"}, []string{"posted warden/gate success"}},
		{"forge refused", with(func(r *service.StatusPublishResult) {
			r.Outcome, r.Detail = service.StatusPublishForgeRefused, "HTTP 422"
		}), 1, []string{"refused", "HTTP 422"}, nil},
		{"note changed", with(func(r *service.StatusPublishResult) {
			r.Outcome, r.NoteNow = service.StatusPublishNoteChanged, "replaced by note dddd"
		}), 1, []string{"changed", "error", "replaced by note dddd"}, nil},
		{"post unknown", with(func(r *service.StatusPublishResult) {
			r.Outcome, r.Detail = service.StatusPublishPostUnknown, "the success post was cut off (context canceled); whether it reached the forge is unknown"
		}), 1, []string{"unknown", "unchanged", "context canceled"}, []string{"refused"}},
		{"stale", with(func(r *service.StatusPublishResult) {
			r.Outcome, r.NoteNow, r.Detail = service.StatusPublishStale, "gone: the remote holds no warden notes", "HTTP 401"
		}), 1, []string{"STALE", sha, "warden/gate", "gone", "HTTP 401", "not retried"}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out, errb bytes.Buffer
			if code := reportStatusPublish(tc.res, &out, &errb); code != tc.code {
				t.Fatalf("exit %d, want %d", code, tc.code)
			}
			all := out.String() + errb.String()
			for _, s := range tc.says {
				if !strings.Contains(all, s) {
					t.Errorf("output does not say %q:\n%s", s, all)
				}
			}
			for _, s := range tc.never {
				if strings.Contains(all, s) {
					t.Errorf("output says %q:\n%s", s, all)
				}
			}
		})
	}
}

// The command is listed, and `warden status` still shows the gate state.
func TestStatusPublish_IsInTheHelp(t *testing.T) {
	var out bytes.Buffer
	cmdHelp(&out)
	if !strings.Contains(out.String(), "warden status publish --commit") {
		t.Fatalf("help does not list status publish:\n%s", out.String())
	}
}
