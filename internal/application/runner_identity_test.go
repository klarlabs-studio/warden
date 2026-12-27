package application

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"go.klarlabs.de/warden/internal/domain"
)

// fakeIdentity answers with one value after the other, the last one for good.
type fakeIdentity struct {
	answers []string
	err     error
	asked   int
	dirs    []string
}

func (f *fakeIdentity) Identity(_ context.Context, dir string) (string, error) {
	f.dirs = append(f.dirs, dir)
	i := min(f.asked, len(f.answers)-1)
	f.asked++
	if f.err != nil {
		return "", f.err
	}
	return f.answers[i], nil
}

func TestRunner_RunnerSettingRecordsATreeScope(t *testing.T) {
	for name, tc := range map[string]struct {
		identity *fakeIdentity
		prepare  func(*Runner)
		runner   string // in the scope; "" means no scope
		notice   string
	}{
		"the same before and after": {identity: &fakeIdentity{answers: []string{"id1"}}, runner: "id1"},
		"changed during the checks": {identity: &fakeIdentity{answers: []string{"id1", "id2"}}, notice: "something else"},
		"it fails":                  {identity: &fakeIdentity{answers: []string{""}, err: errors.New("no rustc")}, notice: "no rustc"},
		"the caller chose a runner": {identity: &fakeIdentity{answers: []string{"id1"}}, runner: "ci",
			prepare: func(r *Runner) { r.Settings.ProofKey, r.Settings.RunnerID = domain.ProofKeyTree, "ci" }},
	} {
		t.Run(name, func(t *testing.T) {
			r, git, _ := treeRunner(t, treeCfg(tidyCommands, "test", "lint"))
			git.trees = map[string]string{"sha1": "tree-abc"}
			r.Settings.RunnerID = ""
			at := &depFreeGit{fakeGit: git}
			r.RunnerIdentity, r.Git = tc.identity, at
			if tc.prepare != nil {
				tc.prepare(r)
			}
			res, err := r.Run(context.Background(), domain.PrePush)
			if err != nil || res.Outcome != domain.OutcomePassed || git.note.RunID == "" {
				t.Fatalf("%v, %v; the setting never decides the gate", res.Outcome, err)
			}
			got := ""
			if git.note.TreeScope != nil {
				got = git.note.TreeScope.Fingerprint.Runner
			}
			if got != tc.runner || !strings.Contains(res.TreeScopeNotice, tc.notice) || tc.notice == "" && res.TreeScopeNotice != "" {
				t.Errorf("runner %q, notice %q; want %q and %q", got, res.TreeScopeNotice, tc.runner, tc.notice)
			}
			if len(at.depFreeAt) != tc.identity.asked || len(at.depFreeAt) > 0 && at.depFreeAt[0] != "sha1" {
				t.Errorf("asked %d times in checkouts made at %v, want one of the commit for each", tc.identity.asked, at.depFreeAt)
			}
		})
	}
}

func TestGateReuse_WithATreeScopeNeedsTheSameRunner(t *testing.T) {
	for name, tc := range map[string]struct {
		scope    string
		identity RunnerIdentity
		want     bool
	}{
		"the same":                     {"id1", &fakeIdentity{answers: []string{"id1"}}, true},
		"another":                      {"id1", &fakeIdentity{answers: []string{"id2"}}, false},
		"unknown now":                  {"id1", &fakeIdentity{answers: []string{""}, err: errors.New("x")}, false},
		"the setting is gone":          {"id1", nil, false},
		"a note without a scope":       {"", &fakeIdentity{answers: []string{"id1"}}, true},
		"neither scope nor setting is": {"", nil, true},
	} {
		t.Run(name, func(t *testing.T) {
			git := &depFreeGit{fakeGit: &fakeGit{wt: &fakeWorktree{dir: "/at-the-commit"}}}
			r := &Runner{RunnerIdentity: tc.identity, Git: git}
			rec := &domain.RunRecord{}
			if tc.scope != "" {
				rec.TreeScope = &domain.TreeScope{Fingerprint: domain.Fingerprint{Runner: tc.scope}}
			}
			if got := r.runnerUnchanged(context.Background(), rec, "sha1"); got != tc.want {
				t.Errorf("reuse %v, want %v", got, tc.want)
			}
			// The checkout may hold another commit's toolchain file by now.
			if f, ok := tc.identity.(*fakeIdentity); ok && tc.scope != "" && (fmt.Sprint(f.dirs) != "[/at-the-commit]" || fmt.Sprint(git.depFreeAt) != "[sha1]") {
				t.Errorf("asked in %v, made at %v, want a worktree of the pushed commit", f.dirs, git.depFreeAt)
			}
		})
	}
}

// Through a real second push: the first gate asks before and after its checks.
func TestGateReuse_ASecondPushAsksForTheRunner(t *testing.T) {
	for then, want := range map[string]bool{"id1": true, "id2": false} {
		t.Run(then, func(t *testing.T) {
			rig := newReuseRig(t)
			rig.r.Toolchain = &fakeToolchain{}
			rig.git.trees = map[string]string{"sha1": "tree-abc"}
			rig.r.RunnerIdentity = &fakeIdentity{answers: []string{"id1", "id1", then}}
			rig.r.Git = &depFreeGit{fakeGit: rig.git}
			rig.first(t)
			if rig.git.note.TreeScope == nil {
				t.Fatal("the first push recorded no tree scope")
			}
			if _, reused := rig.second(t); reused != want {
				t.Errorf("reused %v, want %v", reused, want)
			}
		})
	}
}

// A re-attestation re-runs steps on the runner its source was proven on, and
// must be on it before the steps and after them, in the re-run's own tree.
func TestRunner_ExpectRunner(t *testing.T) {
	for name, tc := range map[string]struct {
		identity RunnerIdentity
		want     string // in the error; "" passes
	}{
		"the same":           {&fakeIdentity{answers: []string{"id1"}}, ""},
		"another":            {&fakeIdentity{answers: []string{"id2"}}, "id2"},
		"changed meanwhile":  {&fakeIdentity{answers: []string{"id1", "id2"}}, "after the checks"},
		"it fails":           {&fakeIdentity{answers: []string{""}, err: errors.New("no rustc")}, "no rustc"},
		"no setting anymore": {nil, "is not set"},
	} {
		t.Run(name, func(t *testing.T) {
			r, git, _ := treeRunner(t, treeCfg(tidyCommands, "test", "lint"))
			git.trees = map[string]string{"sha1": "tree-abc"}
			r.Settings.RunnerID, r.Settings.ProofKey, r.Settings.ExpectRunner = "", "", "id1"
			r.Settings.ComposeRecord = func(*domain.RunRecord) error { return nil }
			r.RunnerIdentity, r.Git = tc.identity, &depFreeGit{fakeGit: git}
			_, err := r.Run(context.Background(), domain.PrePush)
			if tc.want == "" {
				if err != nil || !git.wroteNote {
					t.Errorf("note written: %v, %v", git.wroteNote, err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) || git.wroteNote {
				t.Errorf("note written: %v, error %v, want %q and no note", git.wroteNote, err, tc.want)
			}
		})
	}
}
