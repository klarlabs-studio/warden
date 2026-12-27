package service

import (
	"strings"
	"testing"

	"go.klarlabs.de/warden/internal/domain"
	"go.klarlabs.de/warden/internal/infrastructure/git"
)

// The remote's note was judged before the push. Another process can have
// written since, so the one that is there afterwards decides.
func TestReattest_JudgesTheNoteThatReplacedIts(t *testing.T) {
	for name, tampered := range map[string]bool{"the remote's proof": false, "a note that proves nothing": true} {
		t.Run(name, func(t *testing.T) {
			f := newSquashFixture(t, treeOnlyConfig, "lint", "test")
			remote, box := t.TempDir(), t.TempDir()
			gitIn(t, remote, "init", "-q", "--bare")
			gitIn(t, f.dir, "remote", "add", "origin", remote)
			gitIn(t, f.dir, "push", "-q", "--no-verify", "origin", "HEAD:refs/heads/main")
			gitIn(t, box, "clone", "-q", remote, ".")
			gitIn(t, box, "config", "user.name", "box")
			gitIn(t, box, "config", "user.email", "box")
			full := attestRecord(f.c, "box")
			full.StepsRun = []domain.StepName{"lint", "test"}
			other := &git.Repo{Dir: box}
			if err := other.WriteNote(f.c, signAs(t, f.svc, full)); err != nil {
				t.Fatal(err)
			}
			if err := other.PushNotes("origin"); err != nil {
				t.Fatal(err)
			}
			repo := f.svc.Repo()
			yielded := repo.Yielded
			repo.Yielded = func(c git.NoteConflict) {
				yielded(c)
				if tampered {
					if err := repo.WriteNote(f.c, attestRecord(f.c, "unsigned")); err != nil {
						t.Error(err)
					}
				}
			}
			res, err := f.svc.Reattest(f.c, true)
			switch {
			case tampered && (err == nil || !strings.Contains(err.Error(), "not proven")):
				t.Errorf("reattest: %+v, %v, want it not proven", res, err)
			case !tampered && (err != nil || res.Yielded == ""):
				t.Errorf("reattest: %+v, %v, want the remote's note to stand", res, err)
			}
		})
	}
}
