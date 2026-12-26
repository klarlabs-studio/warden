package application

import (
	"context"
	"errors"
	"testing"

	"go.klarlabs.de/warden/internal/domain"
)

// The push a gate belongs to can go away at any moment. The last look comes
// right before each publication, so also after the other hook, which may take
// long.
func TestRunner_StillWanted(t *testing.T) {
	gone := errors.New("gone")
	for _, tc := range []struct {
		name  string
		own   bool // warden's own push
		late  bool // it goes while the other hook runs
		noted bool // the note was published by then
	}{
		{name: "git pushes"},
		{name: "git pushes, gone during the other hook", late: true, noted: true},
		{name: "warden pushes", own: true},
		{name: "warden pushes, gone during the other hook", own: true, late: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			git := &fakeGit{root: t.TempDir(), branch: "f", head: "tip", rewritesHistory: tc.own, wt: &fakeWorktree{dir: t.TempDir(), headSHA: "tip"}}
			r := newRunner(t, git, &fakeKernel{outcomes: map[domain.StepName]domain.StepStatus{}}, fakeApprover{approve: true}, prePushCfg())
			isGone := !tc.late
			r.Settings.BeforePush = func(context.Context, *OwnPush) error { isGone = true; return nil }
			r.Settings.StillWanted = func() error {
				if isGone {
					return gone
				}
				return nil
			}
			res, err := r.Run(t.Context(), domain.PrePush)
			if !errors.Is(err, gone) {
				t.Errorf("err = %v, want the reason", err)
			}
			if git.pushed || res.GitCompletesPush {
				t.Error("the branch was pushed")
			}
			if git.notesPushed != tc.noted || git.wroteNote != tc.noted || (len(git.anchored) > 0) != tc.noted {
				t.Errorf("note pushed %v, written %v, anchored %v; want %v", git.notesPushed, git.wroteNote, git.anchored, tc.noted)
			}
		})
	}
}

func TestReuseGate_NotForAPushThatIsGone(t *testing.T) {
	rig := newReuseRig(t)
	rig.first(t)
	rig.git.notesPushed, rig.git.anchored = false, nil
	rig.r.Settings.StillWanted = func() error { return errors.New("gone") }
	rig.kernel.ran = nil
	res, err := rig.r.Run(t.Context(), domain.PrePush)
	if err != nil {
		t.Fatal(err)
	}
	if len(rig.kernel.ran) > 0 {
		t.Errorf("steps ran: %v", rig.kernel.ran)
	}
	if res.Outcome != domain.OutcomeAborted || res.GitCompletesPush {
		t.Errorf("the push goes on: %+v", res)
	}
	if rig.git.notesPushed || len(rig.git.anchored) > 0 {
		t.Error("the reused pass was published")
	}
}
