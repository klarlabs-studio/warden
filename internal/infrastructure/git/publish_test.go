package git

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"go.klarlabs.de/warden/internal/domain"
)

// gitRev runs `git rev-parse <ref>` in dir and returns the SHA, failing the
// test on error. It reads refs without going through the (unexported) run
// helper so setup stays independent of the code under test.
func gitRev(t *testing.T, dir, ref string) string {
	t.Helper()
	out, err := exec.Command("git", "-C", dir, "rev-parse", ref).CombinedOutput()
	if err != nil {
		t.Fatalf("git rev-parse %s: %v: %s", ref, err, out)
	}
	return strings.TrimSpace(string(out))
}

// gitRun runs a git subcommand with its working directory set to dir.
func gitRun(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
}

func TestApplyPatch(t *testing.T) {
	dir := newTestRepo(t)
	repo := &Repo{Dir: dir}

	t.Run("empty patch is a no-op", func(t *testing.T) {
		if err := repo.ApplyPatch("   \n"); err != nil {
			t.Fatalf("ApplyPatch(empty): %v", err)
		}
	})

	t.Run("applies a unified diff to the working tree", func(t *testing.T) {
		readme := filepath.Join(dir, "README.md")

		// Produce a genuine unified diff by making a change, capturing git diff,
		// then reverting — this guarantees the patch's index/context lines match.
		if err := os.WriteFile(readme, []byte("goodbye\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		out, err := exec.Command("git", "-C", dir, "diff").CombinedOutput()
		if err != nil {
			t.Fatalf("git diff: %v: %s", err, out)
		}
		patch := string(out)
		gitRun(t, dir, "checkout", "--", "README.md")

		// Confirm the revert took, then apply the captured patch.
		if data, _ := os.ReadFile(readme); string(data) != "hello\n" {
			t.Fatalf("revert failed, README = %q", data)
		}
		if err := repo.ApplyPatch(patch); err != nil {
			t.Fatalf("ApplyPatch: %v", err)
		}
		if data, _ := os.ReadFile(readme); string(data) != "goodbye\n" {
			t.Errorf("after ApplyPatch README = %q, want %q", data, "goodbye\n")
		}
	})

	t.Run("a malformed patch is a reported error", func(t *testing.T) {
		if err := repo.ApplyPatch("this is not a diff at all"); err == nil {
			t.Fatal("ApplyPatch(garbage): want error, got nil")
		}
	})
}

func TestFastForwardTo(t *testing.T) {
	dir := newTestRepo(t)
	repo := &Repo{Dir: dir}

	// A: the initial commit. Create branch "target" at A, then advance main to a
	// new commit B. target still points at A.
	shaA := gitRev(t, dir, "HEAD")
	gitRun(t, dir, "branch", "target", shaA)

	if err := os.WriteFile(filepath.Join(dir, "b.txt"), []byte("b\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitRun(t, dir, "add", "b.txt")
	gitRun(t, dir, "commit", "-q", "-m", "commit B")
	shaB := gitRev(t, dir, "HEAD")

	t.Run("advances a branch when the tip is unchanged", func(t *testing.T) {
		if err := repo.FastForwardTo("target", shaB, shaA); err != nil {
			t.Fatalf("FastForwardTo: %v", err)
		}
		if got := gitRev(t, dir, "target"); got != shaB {
			t.Errorf("target = %s, want %s", got, shaB)
		}
	})

	t.Run("refuses when the tip moved", func(t *testing.T) {
		// target now points at B; claiming it still points at A must fail with
		// ErrBranchMoved rather than clobber the branch.
		err := repo.FastForwardTo("target", shaB, shaA)
		if !errors.Is(err, ErrBranchMoved) {
			t.Fatalf("FastForwardTo(stale tip) err = %v, want ErrBranchMoved", err)
		}
	})

	t.Run("propagates an error for an unknown branch", func(t *testing.T) {
		if err := repo.FastForwardTo("no-such-branch", shaB, shaA); err == nil {
			t.Fatal("FastForwardTo(unknown branch): want error, got nil")
		}
	})
}

// setupBareRemote creates a bare repo and wires it as remote "origin" on the
// work repo, pushing main so the commit exists on both sides.
func setupBareRemote(t *testing.T, workDir string) string {
	t.Helper()
	bare := t.TempDir()
	gitRun(t, bare, "init", "-q", "--bare")
	gitRun(t, workDir, "remote", "add", "origin", bare)
	gitRun(t, workDir, "push", "-q", "origin", "main")
	return bare
}

func TestPushAndNotesRoundTrip(t *testing.T) {
	dir := newTestRepo(t)
	repo := &Repo{Dir: dir}
	bare := setupBareRemote(t, dir)

	sha, err := repo.HeadSHA()
	if err != nil {
		t.Fatal(err)
	}

	// Push a fresh branch so Push's own code path is exercised.
	gitRun(t, dir, "branch", "feature", "main")
	if err := repo.Push("origin", "feature", domain.ForceNever); err != nil {
		t.Fatalf("Push: %v", err)
	}
	if got := gitRev(t, bare, "refs/heads/feature"); got != sha {
		t.Errorf("remote feature = %s, want %s", got, sha)
	}

	// Write a note locally and push the notes ref to the bare remote.
	rec := domain.RunRecord{RunID: "run-xyz", WardenVersion: "0.1.0"}
	if err := repo.WriteNote(sha, rec); err != nil {
		t.Fatalf("WriteNote: %v", err)
	}
	if err := repo.PushNotes("origin"); err != nil {
		t.Fatalf("PushNotes: %v", err)
	}
	if got := gitRev(t, bare, NotesRef); got == "" {
		t.Error("notes ref missing on remote after PushNotes")
	}

	// A second clone fetches the notes and reads the record back — the full
	// provenance round-trip across machines.
	parent := t.TempDir()
	cloneDir := filepath.Join(parent, "clone")
	gitRun(t, parent, "clone", "-q", bare, cloneDir)
	cloneRepo := &Repo{Dir: cloneDir}
	if err := cloneRepo.FetchNotes("origin"); err != nil {
		t.Fatalf("FetchNotes: %v", err)
	}
	got, err := cloneRepo.ReadNote(sha)
	if err != nil {
		t.Fatalf("ReadNote (clone): %v", err)
	}
	if got == nil || got.RunID != "run-xyz" {
		t.Errorf("clone ReadNote = %+v, want RunID run-xyz", got)
	}
}

func TestMergeBase(t *testing.T) {
	dir := newTestRepo(t)
	repo := &Repo{Dir: dir}

	base := gitRev(t, dir, "HEAD")
	// A new commit on main; merge-base of HEAD and the original commit is that
	// original commit.
	if err := os.WriteFile(filepath.Join(dir, "m.txt"), []byte("m\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitRun(t, dir, "add", "m.txt")
	gitRun(t, dir, "commit", "-q", "-m", "advance")

	got, err := repo.MergeBase(base)
	if err != nil {
		t.Fatalf("MergeBase: %v", err)
	}
	if got != base {
		t.Errorf("MergeBase = %s, want %s", got, base)
	}
}

// TestUnmergedRemoteCommits draws the line push.force:lease could not: our own
// rebased commits (safe to replace) versus someone else's (destroyed by a force).
func TestUnmergedRemoteCommits(t *testing.T) {
	dir := newTestRepo(t)
	repo := &Repo{Dir: dir}
	bare := setupBareRemote(t, dir)

	t.Run("no remote branch: nothing can be lost", func(t *testing.T) {
		got, err := repo.UnmergedRemoteCommits("origin", "nope")
		if err != nil || len(got) != 0 {
			t.Errorf("got %v, %v; want empty", got, err)
		}
	})

	gitRun(t, dir, "checkout", "-q", "-b", "shared")
	gitRun(t, dir, "commit", "-q", "--allow-empty", "--no-verify", "-m", "mine")
	gitRun(t, dir, "push", "-q", "origin", "shared")

	t.Run("in sync: nothing remote-only", func(t *testing.T) {
		gitRun(t, dir, "fetch", "-q", "origin")
		got, err := repo.UnmergedRemoteCommits("origin", "shared")
		if err != nil || len(got) != 0 {
			t.Errorf("got %v, %v; want empty", got, err)
		}
	})

	t.Run("our own commit rebased: the remote form has an equivalent, so nothing is lost", func(t *testing.T) {
		// Rewrite our commit (new sha, same patch) as a rebase onto a new base would.
		gitRun(t, dir, "commit", "-q", "--amend", "--no-verify", "--allow-empty", "-m", "mine, reworded")
		gitRun(t, dir, "fetch", "-q", "origin")
		got, err := repo.UnmergedRemoteCommits("origin", "shared")
		if err != nil {
			t.Fatal(err)
		}
		// Both are empty commits, so they are patch-equivalent: git cherry marks
		// the remote's copy '-' and a force-push loses nothing.
		if len(got) != 0 {
			t.Errorf("got %v, want empty — replacing our own commit destroys nothing", got)
		}
	})

	t.Run("a colleague's commit is reported, so the force can be refused", func(t *testing.T) {
		other := t.TempDir()
		gitRun(t, other, "clone", "-q", bare, ".")
		gitRun(t, other, "config", "user.email", "warden-test")
		gitRun(t, other, "config", "user.name", "you")
		gitRun(t, other, "checkout", "-q", "shared")
		if err := os.WriteFile(filepath.Join(other, "theirs.txt"), []byte("theirs\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		gitRun(t, other, "add", "-A")
		gitRun(t, other, "commit", "-q", "--no-verify", "-m", "COLLEAGUE WORK")
		gitRun(t, other, "push", "-q", "origin", "shared")

		gitRun(t, dir, "fetch", "-q", "origin")
		got, err := repo.UnmergedRemoteCommits("origin", "shared")
		if err != nil {
			t.Fatal(err)
		}
		if len(got) == 0 {
			t.Fatal("a colleague's commit must be reported as remote-only")
		}
		joined := strings.Join(got, "\n")
		if !strings.Contains(joined, "COLLEAGUE WORK") {
			t.Errorf("got %q, want it to name the colleague's commit", joined)
		}
	})
}

// TestUnmergedRemoteCommitsRebaseShiftsContext covers the case that deadlocked
// the gate in practice: our own commit, rebased onto a base that edited lines
// NEAR ours, so the diff context moves and the patch-id changes with it.
//
// git cherry then marks the remote's pre-rewrite copy '+' rather than '-', the
// push is refused as "discards remote work", and the advice it prints (`git
// pull --rebase`) cannot help — the next push rebases again and reproduces the
// same divergence. The branch becomes unpushable through the gate.
//
// The pre-existing rebase case above uses empty commits, whose patch-ids cannot
// diverge, so it passes whether or not this works.
func TestUnmergedRemoteCommitsRebaseShiftsContext(t *testing.T) {
	dir := newTestRepo(t)
	repo := &Repo{Dir: dir}
	setupBareRemote(t, dir)

	// A file with room above the line we will change, so a later edit above it
	// shifts our hunk's context without touching our line.
	write := func(t *testing.T, lines []string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// patch-id ignores hunk line numbers, so a pure shift changes nothing. What
	// changes it is the CONTENT of the context: the insertion below lands inside
	// the three-line window git quotes around our change, while leaving two
	// untouched lines between the two edits so the rebase still applies cleanly.
	base := []string{"alpha", "beta", "gamma", "delta", "epsilon", "zeta", "target: old", "omega"}
	write(t, base)
	gitRun(t, dir, "add", "-A")
	gitRun(t, dir, "commit", "-q", "--no-verify", "-m", "base")
	gitRun(t, dir, "push", "-q", "origin", "main")

	// Our work: change the target line, on a branch, pushed.
	gitRun(t, dir, "checkout", "-q", "-b", "feature")
	ours := append([]string(nil), base...)
	ours[6] = "target: new"
	write(t, ours)
	gitRun(t, dir, "add", "-A")
	gitRun(t, dir, "commit", "-q", "--no-verify", "-m", "OUR WORK: retarget")
	gitRun(t, dir, "push", "-q", "origin", "feature")

	// main advances, inserting lines directly above ours — the ordinary reason a
	// branch goes BEHIND and has to be rebased.
	gitRun(t, dir, "checkout", "-q", "main")
	advanced := []string{"alpha", "beta", "gamma", "delta", "inserted: one", "epsilon", "zeta", "target: old", "omega"}
	write(t, advanced)
	gitRun(t, dir, "add", "-A")
	gitRun(t, dir, "commit", "-q", "--no-verify", "-m", "main moves")

	// Rebase our branch onto it, exactly as warden's pre-push rebase step does.
	gitRun(t, dir, "checkout", "-q", "feature")
	gitRun(t, dir, "rebase", "-q", "main")
	gitRun(t, dir, "fetch", "-q", "origin")

	// Guard rail: if these ever agree, the scenario has stopped reproducing and
	// this test is no longer testing anything.
	if before, after := patchID(t, dir, "origin/feature"), patchID(t, dir, "feature"); before == after {
		t.Fatalf("patch-ids did not diverge (%s) — scenario no longer reproduces", before)
	}

	got, err := repo.UnmergedRemoteCommits("origin", "feature")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Errorf("got %v, want empty — the remote holds the pre-rewrite form of OUR commit, "+
			"so replacing it destroys nothing and the push must not be refused", got)
	}
}

// patchID returns the patch-id of rev's tip, the identity git cherry compares.
func patchID(t *testing.T, dir, rev string) string {
	t.Helper()
	show := exec.Command("git", "show", rev)
	show.Dir = dir
	out, err := show.Output()
	if err != nil {
		t.Fatal(err)
	}
	id := exec.Command("git", "patch-id", "--stable")
	id.Dir = dir
	id.Stdin = bytes.NewReader(out)
	res, err := id.Output()
	if err != nil {
		t.Fatal(err)
	}
	return strings.Fields(string(res))[0]
}

// TestFastForwardTo_CheckedOutBranch pins #425: moving the branch checked out
// in this worktree must move its index and files too, keep the developer's
// unrelated edits, and change nothing when an edit overlaps the move.
func TestFastForwardTo_CheckedOutBranch(t *testing.T) {
	setup := func(t *testing.T) (dir, base, next string) {
		dir = newTestRepo(t)
		base = commitFile(t, dir, "c.txt")
		gitRun(t, dir, "switch", "-q", "-c", "side")
		if err := os.WriteFile(filepath.Join(dir, "c.txt"), []byte("changed upstream\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		gitRun(t, dir, "commit", "-q", "-am", "change c")
		next = commitFile(t, dir, "n.txt")
		gitRun(t, dir, "switch", "-q", "main")
		return dir, base, next
	}

	t.Run("index and worktree follow the branch", func(t *testing.T) {
		dir, base, next := setup(t)
		if err := (&Repo{Dir: dir}).FastForwardTo("main", next, base); err != nil {
			t.Fatalf("FastForwardTo: %v", err)
		}
		if got := gitRev(t, dir, "HEAD"); got != next {
			t.Fatalf("HEAD = %s, want %s", got, next)
		}
		if st := anchorGit(t, dir, "status", "--porcelain", "--untracked-files=no"); st != "" {
			t.Errorf("worktree differs from the new HEAD (the #425 phantom diff):\n%s", st)
		}
		if b, _ := os.ReadFile(filepath.Join(dir, "n.txt")); string(b) != "n.txt\n" {
			t.Errorf("n.txt = %q, want the new commit's file checked out", b)
		}
	})

	t.Run("an unrelated uncommitted edit survives", func(t *testing.T) {
		dir, base, next := setup(t)
		if err := os.WriteFile(filepath.Join(dir, "mine.txt"), []byte("mine.txt\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := (&Repo{Dir: dir}).FastForwardTo("main", next, base); err != nil {
			t.Fatalf("FastForwardTo: %v", err)
		}
		if b, err := os.ReadFile(filepath.Join(dir, "mine.txt")); err != nil || string(b) != "mine.txt\n" {
			t.Errorf("the developer's untracked file was lost: %q %v", b, err)
		}
	})

	t.Run("an overlapping edit refuses and changes nothing", func(t *testing.T) {
		dir, base, next := setup(t)
		if err := os.WriteFile(filepath.Join(dir, "c.txt"), []byte("my local edit\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		err := (&Repo{Dir: dir}).FastForwardTo("main", next, base)
		if !errors.Is(err, ErrBranchMoved) {
			t.Fatalf("err = %v, want ErrBranchMoved for an overlapping edit", err)
		}
		if got := gitRev(t, dir, "main"); got != base {
			t.Errorf("main = %s, want it restored to %s", got, base)
		}
		if b, _ := os.ReadFile(filepath.Join(dir, "c.txt")); string(b) != "my local edit\n" {
			t.Errorf("the developer's edit was lost: %q", b)
		}
	})

	t.Run("a branch checked out in another worktree is not moved", func(t *testing.T) {
		dir, base, next := setup(t)
		gitRun(t, dir, "branch", "other", base)
		gitRun(t, dir, "worktree", "add", "-q", filepath.Join(t.TempDir(), "wt"), "other")
		err := (&Repo{Dir: dir}).FastForwardTo("other", next, base)
		if !errors.Is(err, ErrBranchMoved) {
			t.Fatalf("err = %v, want a refusal for a branch checked out elsewhere", err)
		}
		if got := gitRev(t, dir, "other"); got != base {
			t.Errorf("other = %s, want it left at %s", got, base)
		}
	})
}
