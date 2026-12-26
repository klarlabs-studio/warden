package application

import (
	"context"
	"errors"
	"strings"
	"testing"

	"go.klarlabs.de/warden/internal/domain"
)

// #559: what runs between a passed gate and the push. It runs only when a
// push follows, before anything is sent, and its failure stops that push.
func TestRunner_BeforePush(t *testing.T) {
	boom := errors.New("the hook failed")
	for _, tc := range []struct {
		name   string
		setup  func(*Runner, *fakeGit, *fakeKernel)
		fails  bool
		calls  int
		own    bool // warden's own push
		pushed bool
	}{
		{name: "git pushes", calls: 1},
		{name: "git pushes, the hook fails", fails: true, calls: 1},
		{name: "warden pushes", setup: func(_ *Runner, g *fakeGit, _ *fakeKernel) { g.rewritesHistory = true }, calls: 1, own: true, pushed: true},
		{name: "warden pushes, the hook fails", setup: func(_ *Runner, g *fakeGit, _ *fakeKernel) { g.rewritesHistory = true }, fails: true, calls: 1, own: true},
		{name: "attest only", setup: func(r *Runner, _ *fakeGit, _ *fakeKernel) { r.Settings.AttestOnly = true }},
		{name: "the gate fails", setup: func(_ *Runner, _ *fakeGit, k *fakeKernel) {
			k.results = map[domain.StepName]domain.StepResult{"test": {Step: "test", Status: domain.StepFail, Summary: "no"}}
		}},
		{name: "the note is not published, so git's push is stopped", setup: func(_ *Runner, g *fakeGit, _ *fakeKernel) { g.pushNotesErr = errors.New("offline") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			git := &fakeGit{root: t.TempDir(), branch: "f", head: "tip", wt: &fakeWorktree{dir: t.TempDir(), headSHA: "tip"}}
			kernel := &fakeKernel{outcomes: map[domain.StepName]domain.StepStatus{}}
			r := newRunner(t, git, kernel, fakeApprover{approve: true}, prePushCfg())
			if tc.setup != nil {
				tc.setup(r, git, kernel)
			}
			var calls []*OwnPush
			r.Settings.BeforePush = func(_ context.Context, p *OwnPush) error {
				calls = append(calls, p)
				if git.pushed {
					t.Error("called after the push")
				}
				if tc.fails {
					return boom
				}
				return nil
			}
			res, err := r.Run(t.Context(), domain.PrePush)
			if len(calls) != tc.calls {
				t.Fatalf("%d calls, want %d (%v)", len(calls), tc.calls, err)
			}
			if tc.fails != errors.Is(err, boom) {
				t.Errorf("err = %v", err)
			}
			if tc.calls > 0 && tc.own != (calls[0] != nil) {
				t.Errorf("own push = %v", calls[0])
			}
			if tc.own && (calls[0].Commit != "tip" || calls[0].Branch != "f" || calls[0].Remote != "origin") {
				t.Errorf("own push %+v", calls[0])
			}
			if git.pushed != tc.pushed {
				t.Errorf("pushed = %v, want %v", git.pushed, tc.pushed)
			}
			if tc.fails && (res.GitCompletesPush || strings.Contains(res.Message, "push")) {
				t.Errorf("a stopped push reads as one that goes on: %+v", res.Message)
			}
		})
	}
}
