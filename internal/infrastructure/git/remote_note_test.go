package git

import (
	"context"
	"strings"
	"testing"
)

// remoteNoteRig is a "remote" (a bare repository holding n's history and
// notes) and a separate clone that has neither notes nor the noted commits'
// note blobs, as a runner's checkout may be.
type remoteNoteRig struct {
	n      *noteRepo
	remote string
	local  *Repo
}

func newRemoteNoteRig(t *testing.T) *remoteNoteRig {
	t.Helper()
	n := newNoteRepo(t, "sha1")
	remote := t.TempDir()
	gitRun(t, remote, "init", "-q", "--bare")
	gitRun(t, n.r.Dir, "push", "-q", "--no-verify", remote, "HEAD:refs/heads/main", NotesRef+":"+NotesRef)
	local := newObjectRepo(t, "sha1")
	gitRun(t, local.Dir, "fetch", "-q", remote, "refs/heads/main:refs/remotes/origin/main")
	return &remoteNoteRig{n: n, remote: remote, local: local}
}

// localRefs lists every ref of the clone.
func localRefs(t *testing.T, r *Repo) string {
	t.Helper()
	return mustGit(t, r.Dir, "for-each-ref", "--format=%(refname)")
}

// ADR 0015 §2.2: the remote note is read from a notes commit fetched into a
// private ref, never into refs/notes/warden, hash-verified, and the private
// ref is gone once released.
func TestRemoteNote_ReadFromAPrivateRefThatIsReleased(t *testing.T) {
	g := newRemoteNoteRig(t)
	refs, err := g.local.LsRemote(context.Background(), g.remote, NotesRef, "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	notes := refs[NotesRef]
	if notes == "" || refs["HEAD"] == "" {
		t.Fatalf("ls-remote %v: want the notes ref and HEAD", refs)
	}
	before := localRefs(t, g.local)

	ref, release, err := g.local.FetchPrivate(context.Background(), g.remote, notes)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(ref, PrivateRefPrefix) {
		t.Fatalf("fetched into %s, want a ref under %s", ref, PrivateRefPrefix)
	}
	if strings.Contains(localRefs(t, g.local), NotesRef) {
		t.Fatal("the remote's notes were written to refs/notes/warden")
	}
	obj, blob, err := g.local.ReadNoteAt(notes, g.n.c)
	if err != nil {
		t.Fatal(err)
	}
	if obj == nil || obj.Record.CommitSHA != g.n.c || blob != g.n.noteBlobOf(t, g.n.c) || obj.HashedID != blob {
		t.Fatalf("read %+v blob %s; want c's note, blob %s, hash-verified", obj, blob, g.n.noteBlobOf(t, g.n.c))
	}
	if obj, blob, err := g.local.ReadNoteAt(notes, g.n.e); err != nil || obj != nil || blob != "" {
		t.Fatalf("a commit with no note: %+v %q %v", obj, blob, err)
	}

	release()
	if got := localRefs(t, g.local); got != before {
		t.Fatalf("refs after release:\n%s\nwant as before:\n%s", got, before)
	}
	release() // idempotent
}

// Two runs never share a private ref: each names its own, so one releasing
// cannot pull the other's objects out from under it.
func TestRemoteNote_EachFetchHasItsOwnRef(t *testing.T) {
	g := newRemoteNoteRig(t)
	refs, err := g.local.LsRemote(context.Background(), g.remote, NotesRef)
	if err != nil {
		t.Fatal(err)
	}
	a, releaseA, err := g.local.FetchPrivate(context.Background(), g.remote, refs[NotesRef])
	if err != nil {
		t.Fatal(err)
	}
	b, releaseB, err := g.local.FetchPrivate(context.Background(), g.remote, refs[NotesRef])
	if err != nil {
		t.Fatal(err)
	}
	if a == b {
		t.Fatalf("two fetches share %s", a)
	}
	releaseA()
	if _, err := g.local.runObjects("rev-parse", "--verify", b); err != nil {
		t.Fatalf("releasing one run's ref removed the other's: %v", err)
	}
	releaseB()
}

// A fetch that fails leaves no ref behind, and a cancelled one is refused.
func TestRemoteNote_AFailedFetchLeavesNothing(t *testing.T) {
	g := newRemoteNoteRig(t)
	before := localRefs(t, g.local)
	missing := strings.Repeat("ab", 20)
	if _, _, err := g.local.FetchPrivate(context.Background(), g.remote, missing); err == nil {
		t.Fatal("fetching an object the remote does not have must fail")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	refs, _ := g.local.LsRemote(context.Background(), g.remote, NotesRef)
	if _, _, err := g.local.FetchPrivate(ctx, g.remote, refs[NotesRef]); err == nil {
		t.Fatal("a cancelled fetch must fail")
	}
	if got := localRefs(t, g.local); got != before {
		t.Fatalf("refs after failed fetches:\n%s\nwant as before:\n%s", got, before)
	}
	if _, _, err := g.local.FetchPrivate(context.Background(), g.remote, "HEAD"); err == nil {
		t.Fatal("only a full object id may be fetched")
	}
}

// The URL a fetch would use, with insteadOf applied, is what the command
// maps to a forge repository: the one git actually talks to.
func TestRemoteFetchURL_AppliesInsteadOf(t *testing.T) {
	g := newRemoteNoteRig(t)
	gitRun(t, g.local.Dir, "remote", "add", "origin", "gh:acme/widget.git")
	gitRun(t, g.local.Dir, "config", "url.git@github.com:.insteadOf", "gh:")
	got, err := g.local.RemoteFetchURL("origin")
	if err != nil || got != "git@github.com:acme/widget.git" {
		t.Fatalf("RemoteFetchURL = %q, %v", got, err)
	}
	if _, err := g.local.RemoteFetchURL("nope"); err == nil {
		t.Fatal("a remote that does not exist must be an error")
	}
}
