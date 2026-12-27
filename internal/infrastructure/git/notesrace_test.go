package git

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"go.klarlabs.de/warden/internal/domain"
)

// noteFor builds a minimal record bound to sha.
func noteFor(sha, runID string) domain.RunRecord {
	return domain.RunRecord{
		RunID:             runID,
		CommitSHA:         sha,
		EvidenceChainRoot: "h0",
		Evidence:          []domain.EvidenceEntry{{Hash: "h0"}},
	}
}

// twoWriters sets up a bare remote and two clones of it — a stand-in for a
// developer's machine and a CI runner, which since 0.22.0 both write
// refs/notes/warden (#186).
func twoWriters(t *testing.T) (bare string, a, b *Repo, shaA, shaB string) {
	t.Helper()
	bare = t.TempDir()
	if out, err := exec.Command("git", "init", "--bare", bare).CombinedOutput(); err != nil {
		t.Fatalf("init bare: %v %s", err, out)
	}

	seed := newTestRepo(t)
	gitRun(t, seed, "remote", "add", "origin", bare)
	gitRun(t, seed, "push", "-u", "origin", "HEAD:refs/heads/main")

	clone := func() string {
		d := t.TempDir()
		if out, err := exec.Command("git", "clone", bare, d).CombinedOutput(); err != nil {
			t.Fatalf("clone: %v %s", err, out)
		}
		gitRun(t, d, "config", "user.email", "warden-notes-race")
		gitRun(t, d, "config", "user.name", "warden-notes-race")
		return d
	}
	dirA, dirB := clone(), clone()
	a, b = &Repo{Dir: dirA}, &Repo{Dir: dirB}

	// Each writer has its own commit to attest — the ordinary case: a developer
	// notes their commit while CI notes a different one.
	gitRun(t, dirA, "commit", "--allow-empty", "--no-verify", "-m", "from A")
	gitRun(t, dirB, "commit", "--allow-empty", "--no-verify", "-m", "from B")
	return bare, a, b, gitRev(t, dirA, "HEAD"), gitRev(t, dirB, "HEAD")
}

// The losing side of a notes race must still publish.
//
// Notes are per-object, so two writers attesting DIFFERENT commits is a clean
// union with nothing to resolve. Before #186 the second push was rejected
// non-fast-forward and the error discarded: the note stayed on one machine, and
// the commit read as an ungated bypass to everyone else — including the CI
// gate, which then accused the author of a bypass that never happened.
func TestPushNotes_SecondWriterStillPublishes(t *testing.T) {
	bare, a, b, shaA, shaB := twoWriters(t)

	if err := a.WriteNote(shaA, noteFor(shaA, "run-a")); err != nil {
		t.Fatal(err)
	}
	if err := a.PushNotes("origin"); err != nil {
		t.Fatalf("first writer must publish cleanly: %v", err)
	}

	// B has not fetched since; its notes ref is behind, so this push is
	// non-fast-forward — the race.
	if err := b.WriteNote(shaB, noteFor(shaB, "run-b")); err != nil {
		t.Fatal(err)
	}
	if err := b.PushNotes("origin"); err != nil {
		t.Fatalf("the second writer must reconcile and publish, not lose its note: %v", err)
	}

	// Both notes must now be on the remote. Reading through a third clone is the
	// only check that matters: a note that exists solely on the machine that
	// wrote it is not provenance anyone else can use.
	third := t.TempDir()
	if out, err := exec.Command("git", "clone", bare, third).CombinedOutput(); err != nil {
		t.Fatalf("clone: %v %s", err, out)
	}
	r := &Repo{Dir: third}
	if err := r.FetchNotes("origin"); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ sha, run string }{{shaA, "run-a"}, {shaB, "run-b"}} {
		rec, err := r.ReadNote(tc.sha)
		if err != nil {
			t.Fatalf("read note %s: %v", tc.sha, err)
		}
		if rec == nil {
			t.Errorf("note for %s never reached the remote", tc.sha)
			continue
		}
		if rec.RunID != tc.run {
			t.Errorf("note for %s = run %q, want %q", tc.sha, rec.RunID, tc.run)
		}
	}
}

// A genuine conflict — both writers attesting the SAME commit with different
// records — must be reported, not resolved.
//
// Auto-resolving would mean silently discarding one side's record of a run that
// actually happened. That is not a decision a git hook should make on somebody's
// behalf, and picking a winner quietly is how provenance stops meaning anything.
func TestPushNotes_ConflictingNoteForTheSameCommitIsReported(t *testing.T) {
	_, a, b, shaA, _ := twoWriters(t)

	// Give B the same commit as A, so both attest one object.
	gitRun(t, b.Dir, "fetch", "origin")
	if err := a.WriteNote(shaA, noteFor(shaA, "run-a")); err != nil {
		t.Fatal(err)
	}
	if err := a.PushNotes("origin"); err != nil {
		t.Fatal(err)
	}
	// B attests the same commit with a DIFFERENT record.
	if err := b.WriteNote(shaA, noteFor(shaA, "run-b-different")); err != nil {
		t.Fatal(err)
	}

	err := b.PushNotes("origin")
	if err == nil {
		t.Fatal("a conflicting note must not be silently resolved")
	}
	if !strings.Contains(err.Error(), "by hand") {
		t.Errorf("the error must tell the operator what to do: %v", err)
	}

	// The failed merge must not leave a partial state that breaks the next
	// attempt — a half-merged notes ref is worse than the rejection.
	if err := b.WriteNote(shaA, noteFor(shaA, "run-b-again")); err != nil {
		t.Errorf("the repo must still be usable after a conflicting merge: %v", err)
	}
}

// onlyNotesRef: no scratch ref is left behind.
func onlyNotesRef(t *testing.T, r *Repo) {
	t.Helper()
	out, err := exec.Command("git", "-C", r.Dir, "for-each-ref", "--format=%(refname)", "refs/notes/").Output()
	if err != nil || strings.TrimSpace(string(out)) != NotesRef {
		t.Errorf("the notes refs are %q (%v), want only %s", out, err, NotesRef)
	}
}

// The happy path must not have grown a fetch: the overwhelming majority of
// pushes are uncontended, and paying a round-trip on every one of them to
// handle a rare race would be the wrong trade.
func TestPushNotes_UncontendedPushDoesNotReconcile(t *testing.T) {
	_, a, _, shaA, _ := twoWriters(t)
	if err := a.WriteNote(shaA, noteFor(shaA, "run-a")); err != nil {
		t.Fatal(err)
	}
	if err := a.PushNotes("origin"); err != nil {
		t.Fatal(err)
	}
	onlyNotesRef(t, a)
}

// conflictOn notes each commit in both clones, a's note first at the remote.
func conflictOn(t *testing.T, a, b *Repo, commits ...string) {
	t.Helper()
	gitRun(t, b.Dir, "fetch", "origin")
	gitRun(t, b.Dir, "fetch", a.Dir, "HEAD")
	for _, sha := range commits {
		if err := a.WriteNote(sha, noteFor(sha, "run-a")); err != nil {
			t.Fatal(err)
		}
		if err := b.WriteNote(sha, noteFor(sha, "run-b")); err != nil {
			t.Fatal(err)
		}
	}
	if err := a.PushNotes("origin"); err != nil {
		t.Fatal(err)
	}
}

// Where Yields agrees, the remote's note replaces ours, and all else this
// clone noted is published beside it.
func TestPushNotes_AYieldingNoteTakesTheRemotes(t *testing.T) {
	_, a, b, shaA, shaB := twoWriters(t)
	conflictOn(t, a, b, shaA)
	if err := b.WriteNote(shaB, noteFor(shaB, "run-only-b")); err != nil {
		t.Fatal(err)
	}
	_, mine, err := b.ReadNoteOf(shaA)
	if err != nil {
		t.Fatal(err)
	}
	var told []NoteConflict
	b.Yields = func(c NoteConflict) bool { return c.OursRec.RunID == "run-b" && c.TheirsRec.RunID == "run-a" }
	b.Yielded = func(c NoteConflict) { told = append(told, c) }
	if err := b.PushNotes("origin"); err != nil {
		t.Fatal(err)
	}
	if len(told) != 1 || told[0].Commit != shaA || told[0].OursID != mine {
		t.Errorf("told %+v, want %s and its replaced note %s", told, shaA, mine)
	}
	if err := a.FetchNotes("origin"); err != nil {
		t.Fatal(err)
	}
	for _, r := range []*Repo{a, b} {
		for sha, run := range map[string]string{shaA: "run-a", shaB: "run-only-b"} {
			if rec, err := r.ReadNote(sha); err != nil || rec == nil || rec.RunID != run {
				t.Errorf("%s: the note of %s is %+v (%v), want %s", r.Dir, sha, rec, err, run)
			}
		}
	}
}

// One conflict that must be reported keeps every note as it was, also those
// that would have given way.
func TestPushNotes_OneNoteThatStaysKeepsThemAll(t *testing.T) {
	_, a, b, shaA, _ := twoWriters(t)
	first := gitRev(t, a.Dir, "HEAD~1")
	conflictOn(t, a, b, shaA, first)
	before := gitRev(t, b.Dir, NotesRef)
	b.Yields = func(c NoteConflict) bool { return c.Commit == shaA }
	b.Yielded = func(c NoteConflict) { t.Errorf("told that %s gave way", c.Commit) }
	if err := b.PushNotes("origin"); err == nil || !strings.Contains(err.Error(), "by hand") {
		t.Errorf("err %v, want the conflict reported", err)
	}
	if after := gitRev(t, b.Dir, NotesRef); after != before {
		t.Errorf("the notes moved from %s to %s", before, after)
	}
}

// A note only this clone changed since both sides agreed is no conflict: it is
// newer than the remote's and must not be given up for it.
func TestPushNotes_ANoteOnlyWeChangedDoesNotYield(t *testing.T) {
	_, a, b, shaA, shaB := twoWriters(t)
	conflictOn(t, a, b, shaB)
	gitRun(t, b.Dir, "update-ref", "-d", NotesRef)
	if err := a.WriteNote(shaA, noteFor(shaA, "old")); err != nil {
		t.Fatal(err)
	}
	if err := a.PushNotes("origin"); err != nil {
		t.Fatal(err)
	}
	if err := b.FetchNotes("origin"); err != nil {
		t.Fatal(err)
	}
	// From here on both sides change: b renews A's note, and both renew B's.
	for sha, run := range map[string]string{shaA: "newer", shaB: "b-again"} {
		if err := b.WriteNote(sha, noteFor(sha, run)); err != nil {
			t.Fatal(err)
		}
	}
	if err := a.WriteNote(shaB, noteFor(shaB, "a-again")); err != nil {
		t.Fatal(err)
	}
	if err := a.PushNotes("origin"); err != nil {
		t.Fatal(err)
	}
	b.Yields = func(NoteConflict) bool { return true }
	if err := b.PushNotes("origin"); err != nil {
		t.Fatal(err)
	}
	for sha, run := range map[string]string{shaA: "newer", shaB: "a-again"} {
		if rec, err := b.ReadNote(sha); err != nil || rec == nil || rec.RunID != run {
			t.Errorf("the note of %s is %+v (%v), want %s", sha, rec, err, run)
		}
	}
}

// gateNoteDuring makes b's git write another gate's note for sha, in the same
// clone, just before the git command whose arguments contain at runs. It is
// the other process of a race, at the worst moment.
func gateNoteDuring(t *testing.T, b *Repo, ref, at, sha string) (note func() string) {
	t.Helper()
	gitPath, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin, done := t.TempDir(), filepath.Join(t.TempDir(), "done")
	body, err := json.Marshal(noteFor(sha, "run-other-gate"))
	if err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\ncase \" $* \" in *'" + at + "'*) if [ ! -e '" + done + "' ]; then\n" +
		"  '" + gitPath + "' -C '" + b.Dir + "' notes --ref=" + ref + " add -f -m '" + string(body) + "' " + sha + " >'" + done + "' 2>&1\n" +
		"fi;; esac\nexec '" + gitPath + "' \"$@\"\n"
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o755); err != nil { //nolint:gosec // a program
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return func() string {
		t.Helper()
		if _, err := os.Stat(done); err != nil {
			t.Fatalf("no git command with %q ran, so there was no race", at)
		}
		obj, _, err := b.readNoteIn(ref, sha)
		if err != nil || obj == nil {
			return ""
		}
		return obj.Record.RunID
	}
}

// Another gate in the same clone writes a note while the notes are reconciled.
// Whatever happens to this push, that note stays.
func TestPushNotes_ANoteWrittenMeanwhileIsKept(t *testing.T) {
	for name, tc := range map[string]struct {
		at    string // the git command it comes before
		same  bool   // it is for the commit in conflict, not for another one
		stays bool   // a second conflict makes the reconciliation fail
	}{
		"for the commit in conflict, before it is replaced": {at: " add -f -C ", same: true},
		"for the commit in conflict, before the merge":      {at: " merge ", same: true},
		"for another commit, before the merge":              {at: " merge "},
		"for another commit, before the notes are put back": {at: "warden: notes"},
		"for another commit, when nothing can be merged":    {at: "merge-base", stays: true},
	} {
		t.Run(name, func(t *testing.T) {
			_, a, b, shaA, shaB := twoWriters(t)
			commits := []string{shaA}
			if tc.stays {
				commits = append(commits, gitRev(t, a.Dir, "HEAD~1"))
			}
			conflictOn(t, a, b, commits...)
			b.Yields = func(c NoteConflict) bool { return c.OursRec.RunID == "run-b" && c.Commit == shaA }
			sha := shaB
			if tc.same {
				sha = shaA
			}
			other := gateNoteDuring(t, b, NotesRef, tc.at, sha)
			err := b.PushNotes("origin")
			if got := other(); got != "run-other-gate" {
				t.Errorf("the other gate's note is now %q (push: %v)", got, err)
			}
		})
	}
}

// Without a common ancestor every note is new to the other side. An error is
// not that: then nobody knows what changed, and nothing may be replaced.
func TestPushNotes_AFailingMergeBaseIsNoMissingAncestor(t *testing.T) {
	_, a, b, shaA, _ := twoWriters(t)
	conflictOn(t, a, b, shaA)
	b.Yields = func(NoteConflict) bool { t.Error("asked to give a note up"); return true }
	gitPath, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	script := "#!/bin/sh\ncase \" $* \" in *' merge-base '*) echo 'fatal: unable to read tree' >&2; exit 128;; esac\nexec '" + gitPath + "' \"$@\"\n"
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o755); err != nil { //nolint:gosec // a program
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	if err := b.PushNotes("origin"); err == nil {
		t.Error("the push went through")
	}
	if rec, err := b.ReadNote(shaA); err != nil || rec == nil || rec.RunID != "run-b" {
		t.Errorf("the note is %+v (%v), want this clone's own", rec, err)
	}
}

// Two gates in one clone can write their notes at the same moment.
func TestWriteNote_TwoAtOnceKeepBoth(t *testing.T) {
	_, _, b, _, shaB := twoWriters(t)
	first := gitRev(t, b.Dir, "HEAD~1")
	if err := b.WriteNote(first, noteFor(first, "run-before")); err != nil {
		t.Fatal(err)
	}
	other := gateNoteDuring(t, b, NotesRef, "warden: notes", first)
	if err := b.WriteNote(shaB, noteFor(shaB, "run-b")); err != nil {
		t.Fatal(err)
	}
	if got := other(); got != "run-other-gate" {
		t.Errorf("the other gate's note is now %q", got)
	}
	if rec, err := b.ReadNote(shaB); err != nil || rec == nil || rec.RunID != "run-b" {
		t.Errorf("the own note is %+v (%v)", rec, err)
	}
}

// Many gates in one clone, and its linked worktrees, end at the same moment.
func TestWriteNote_ManyAtOnceKeepAll(t *testing.T) {
	_, _, b, _, _ := twoWriters(t)
	var commits []string
	for i := range 8 {
		gitRun(t, b.Dir, "commit", "--allow-empty", "--no-verify", "-m", fmt.Sprint("gate ", i))
		commits = append(commits, gitRev(t, b.Dir, "HEAD"))
	}
	var gates sync.WaitGroup
	for _, sha := range commits {
		gates.Go(func() {
			if err := b.WriteNote(sha, noteFor(sha, "run-"+sha)); err != nil {
				t.Errorf("%s: %v", sha, err)
			}
		})
	}
	gates.Wait()
	for _, sha := range commits {
		if rec, err := b.ReadNote(sha); err != nil || rec == nil || rec.RunID != "run-"+sha {
			t.Errorf("the note of %s is lost: %+v (%v)", sha, rec, err)
		}
	}
	onlyNotesRef(t, b)
}

// A merge of notes that somebody resolves by hand is not warden's to abort.
func TestPushNotes_LeavesAMergeByHandAlone(t *testing.T) {
	_, a, b, shaA, _ := twoWriters(t)
	conflictOn(t, a, b, shaA)
	gitRun(t, b.Dir, "fetch", "origin", NotesRef+":refs/notes/by-hand")
	if out, err := exec.Command("git", "-C", b.Dir, "notes", "--ref=warden", "merge", "refs/notes/by-hand").CombinedOutput(); err == nil {
		t.Fatalf("no conflict to resolve: %s", out)
	}
	if err := b.PushNotes("origin"); err == nil {
		t.Error("the conflict went through")
	}
	if _, err := os.Stat(filepath.Join(b.Dir, ".git", "NOTES_MERGE_WORKTREE", shaA)); err != nil {
		t.Errorf("the merge by hand is gone: %v", err)
	}
}

// Another gate of the commit keeps its note in this clone while the one before
// is made the commit's note. The new one is not what was promoted, so it stays.
func TestPromoteLocalNote_KeepsANewerLocalNote(t *testing.T) {
	for name, at := range map[string]string{"before the promotion": " add -C ", "before the local one goes": " remove "} {
		t.Run(name, func(t *testing.T) {
			_, _, b, _, sha := twoWriters(t)
			if err := b.WriteLocalNote(sha, noteFor(sha, "run-b")); err != nil {
				t.Fatal(err)
			}
			_, blob, err := b.ReadLocalNoteOf(sha)
			if err != nil {
				t.Fatal(err)
			}
			other := gateNoteDuring(t, b, LocalNotesRef, at, sha)
			if err := b.PromoteLocalNote(sha, blob); err != nil {
				t.Fatal(err)
			}
			if rec, err := b.ReadNote(sha); err != nil || rec == nil || rec.RunID != "run-b" {
				t.Errorf("the promoted note is %+v (%v)", rec, err)
			}
			if got := other(); got != "run-other-gate" {
				t.Errorf("the newer local note is now %q", got)
			}
			if got := gitRev(t, b.Dir, LocalAnchorRefPrefix+sha); got != sha {
				t.Errorf("its commit is anchored at %q", got)
			}
		})
	}
}

// Nothing of the local note stays when nobody wrote meanwhile.
func TestPromoteLocalNote_RemovesTheLocalOne(t *testing.T) {
	_, _, b, _, sha := twoWriters(t)
	if err := b.WriteLocalNote(sha, noteFor(sha, "run-b")); err != nil {
		t.Fatal(err)
	}
	_, blob, err := b.ReadLocalNoteOf(sha)
	if err != nil {
		t.Fatal(err)
	}
	if err := b.PromoteLocalNote(sha, blob); err != nil {
		t.Fatal(err)
	}
	if obj, _, err := b.ReadLocalNoteOf(sha); err != nil || obj != nil {
		t.Errorf("the local note is still there: %+v (%v)", obj, err)
	}
	if at, err := b.refValue(LocalAnchorRefPrefix + sha); err != nil || at != "" {
		t.Errorf("its anchor is still there: %q (%v)", at, err)
	}
}

// A killed gate leaves its scratch ref behind. The commit it points at can be
// years old, so only the ref's own name says when it was made.
func TestPruneScratchNotes(t *testing.T) {
	_, _, b, _, sha := twoWriters(t)
	if err := b.WriteNote(sha, noteFor(sha, "run-b")); err != nil {
		t.Fatal(err)
	}
	old := fmt.Sprint(scratchNotesPrefix, time.Now().Add(-25*time.Hour).Unix(), "-ab")
	live, err := scratchNotesRef()
	if err != nil {
		t.Fatal(err)
	}
	notOurs := scratchNotesPrefix + "mine"
	for _, ref := range []string{old, live, notOurs} {
		gitRun(t, b.Dir, "update-ref", ref, NotesRef)
	}
	wt, err := b.addDetachedWorktree("HEAD", false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = wt.Remove() }()
	for ref, stays := range map[string]bool{old: false, live: true, notOurs: true, NotesRef: true} {
		if at, err := b.refValue(ref); err != nil || (at != "") != stays {
			t.Errorf("%s is at %q (%v), want it kept: %v", ref, at, err, stays)
		}
	}
}

func TestRunAtMost(t *testing.T) {
	_, _, b, _, sha := twoWriters(t)
	if out, err := b.runAtMost(41, "rev-parse", "HEAD"); err != nil || out != sha {
		t.Errorf("41 bytes: %q, %v", out, err)
	}
	if out, err := b.runAtMost(40, "rev-parse", "HEAD"); err == nil || out != "" || !strings.Contains(err.Error(), "more than 40 bytes") {
		t.Errorf("one byte too many: %q, %v", out, err)
	}
	if _, err := b.runAtMost(40, "rev-parse", "--verify", "nothing"); err == nil {
		t.Error("git's own failure is lost")
	}
}
