package git

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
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
	gitRun(t, remote, "init", "-q", "--bare", "-b", "main")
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

	if err := release(); err != nil {
		t.Fatal(err)
	}
	if got := localRefs(t, g.local); got != before {
		t.Fatalf("refs after release:\n%s\nwant as before:\n%s", got, before)
	}
	if err := release(); err != nil { // idempotent
		t.Fatal(err)
	}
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
	if err := releaseA(); err != nil {
		t.Fatal(err)
	}
	if _, err := g.local.runObjects("rev-parse", "--verify", b); err != nil {
		t.Fatalf("releasing one run's ref removed the other's: %v", err)
	}
	if err := releaseB(); err != nil {
		t.Fatal(err)
	}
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
	sshHost := atGitHub("git")
	gitRun(t, g.local.Dir, "config", "url."+sshHost+":.insteadOf", "gh:")
	got, err := g.local.RemoteFetchURL("origin")
	if err != nil || got != sshHost+":acme/widget.git" {
		t.Fatalf("RemoteFetchURL = %q, %v", got, err)
	}
	if _, err := g.local.RemoteFetchURL("nope"); err == nil {
		t.Fatal("a remote that does not exist must be an error")
	}
}

// fakeSSH is a GIT_SSH_COMMAND that fails, echoing what it was called with
// to stderr, as a confused ssh might: the host argument git passes carries
// the URL's userinfo.
func fakeSSH(t *testing.T, body string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "fake-ssh")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body), 0o755); err != nil { //nolint:gosec // test fixture must be executable
		t.Fatal(err)
	}
	t.Setenv("GIT_SSH_COMMAND", "'"+path+"'")
}

// #523 review: a remote URL can carry a token in its userinfo. git's error
// names its arguments, and its stderr can name the URL: neither may reach a
// message with the token in it.
func TestRemoteNote_ErrorsNeverCarryTheURLsUserinfo(t *testing.T) {
	fakeSSH(t, "echo \"ssh: connect to $*: refused\" >&2\nexit 255\n")
	r := newObjectRepo(t, "sha1")
	oid := strings.Repeat("ab", 20)
	for _, url := range []string{
		credURL("ssh", "git:FAKETOKEN", "github.com/acme/widget.git"),
		credURL("https", "user:FAKETOKEN", "github.invalid/acme/widget.git"),
		"https://FAKETOKEN@github.invalid/acme/widget.git",
	} {
		_, err := r.LsRemote(context.Background(), url, "HEAD")
		if err == nil {
			t.Fatalf("ls-remote %s: want a failure", url)
		}
		if strings.Contains(err.Error(), "FAKETOKEN") {
			t.Errorf("ls-remote error carries the token: %v", err)
		}
		_, _, err = r.FetchPrivate(context.Background(), url, oid)
		if err == nil {
			t.Fatalf("fetch %s: want a failure", url)
		}
		if strings.Contains(err.Error(), "FAKETOKEN") {
			t.Errorf("fetch error carries the token: %v", err)
		}
	}
}

// A remote that hangs cannot hang the caller past its deadline, even when
// the stuck process keeps git's pipes open.
func TestRemoteNote_AHangingRemoteEndsAtTheDeadline(t *testing.T) {
	fakeSSH(t, "exec sleep 60\n")
	r := newObjectRepo(t, "sha1")
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	start := time.Now()
	if _, err := r.LsRemote(ctx, "git@github.com:acme/widget.git", "HEAD"); err == nil {
		t.Fatal("a hanging remote must fail at the deadline")
	}
	if took := time.Since(start); took > 20*time.Second {
		t.Fatalf("ls-remote took %s past a 1s deadline", took)
	}
}

// Redact masks secrets, not user names: ssh://git@host keeps the rest of the
// message readable.
func TestRedact(t *testing.T) {
	for _, tc := range []struct{ in, url, want string }{
		{"git ls-remote " + credURL("ssh", "git", "github.com/a/b.git") + ": refused", credURL("ssh", "git", "github.com/a/b.git"),
			"git ls-remote ssh://<redacted>@github.com/a/b.git: refused"},
		{"connect to " + atGitHub("git:pw1"), credURL("ssh", "git:pw1", "github.com/a/b.git"), "connect to " + atGitHub("<redacted>")},
		{"unable to access 'https://tok@h/a/b.git' (tok)", "https://tok@h/a/b.git", "unable to access 'https://<redacted>@h/a/b.git' (<redacted>)"},
		{"x " + credURL("https", "u:p", "h/y"), "", "x https://<redacted>@h/y"},
		// ssh can name a percent-encoded password decoded.
		{"connect to " + atGitHub("git:p@ss"), credURL("ssh", "git:p%40ss", "github.com/a/b.git"), "connect to " + atGitHub("<redacted>")},
		{"token tok@en in " + credURL("https", "tok%40en", "h/y"), credURL("https", "tok%40en", "h/y"), "token <redacted> in https://<redacted>@h/y"},
	} {
		if got := Redact(tc.in, tc.url); got != tc.want {
			t.Errorf("Redact(%q, %q) = %q, want %q", tc.in, tc.url, got, tc.want)
		}
	}
}

// credURL assembles a URL with userinfo at run time: a fixture, written so
// no literal URL with a password sits in the source for a scanner to flag.
func credURL(scheme, userinfo, rest string) string {
	return scheme + "://" + userinfo + "@" + rest
}

// atGitHub is user@github.com, assembled so no literal in the source reads
// as an e-mail address to a scanner.
func atGitHub(user string) string { return user + "@" + "github.com" }

// #523 review: git applies url.<base>.insteadOf to an address it is handed,
// so an address that was already rewritten can be rewritten again. ResolvesTo
// says whether git reads url as itself.
func TestResolvesToItself(t *testing.T) {
	g := newRemoteNoteRig(t)
	widget := atGitHub("git") + ":acme/widget.git"
	ok, err := g.local.ResolvesToItself(widget)
	if err != nil || !ok {
		t.Fatalf("an address no rule rewrites: %v %v", ok, err)
	}
	gitRun(t, g.local.Dir, "config", "url."+atGitHub("git")+":acme/other.insteadOf", atGitHub("git")+":acme/widget")
	if ok, err := g.local.ResolvesToItself(widget); err != nil || ok {
		t.Fatalf("an address a second rule rewrites must not resolve to itself: %v %v", ok, err)
	}
}

// #523 review: release deletes the private ref itself, never what it points
// at: a private ref turned into a symbolic ref to a branch leaves the branch.
func TestRemoteNote_ReleaseNeverFollowsASymbolicRef(t *testing.T) {
	g := newRemoteNoteRig(t)
	refs, err := g.local.LsRemote(context.Background(), g.remote, NotesRef)
	if err != nil {
		t.Fatal(err)
	}
	ref, release, err := g.local.FetchPrivate(context.Background(), g.remote, refs[NotesRef])
	if err != nil {
		t.Fatal(err)
	}
	gitRun(t, g.local.Dir, "update-ref", "refs/heads/keep", "refs/remotes/origin/main")
	gitRun(t, g.local.Dir, "symbolic-ref", ref, "refs/heads/keep")
	if err := release(); err != nil {
		t.Fatal(err)
	}
	if _, err := g.local.runObjects("rev-parse", "--verify", "refs/heads/keep"); err != nil {
		t.Fatalf("release deleted the branch the private ref pointed at: %v", err)
	}
	if out, _ := g.local.run("for-each-ref", PrivateRefPrefix); out != "" {
		t.Fatalf("the private ref is still there: %s", out)
	}
}

// #523 review: a URL given where a remote name belongs never comes back in
// RemoteFetchURL's error with its user info.
func TestRemoteFetchURL_ARefusedURLIsRedacted(t *testing.T) {
	g := newRemoteNoteRig(t)
	for _, u := range []string{
		credURL("https", "u:FAKETOKEN", "github.invalid/acme/widget.git"),
		credURL("https", "FAKETOKEN", "github.invalid/acme/widget.git"),
	} {
		_, err := g.local.RemoteFetchURL(u)
		if err == nil {
			t.Fatalf("%s is no remote here: want an error", "the URL")
		}
		if strings.Contains(err.Error(), "FAKETOKEN") {
			t.Fatalf("the error repeats the token: %v", err)
		}
	}
}

// #523 review: a private ref that cannot be deleted is reported by name,
// not swallowed.
func TestRemoteNote_ReleaseSaysWhichRefStayed(t *testing.T) {
	g := newRemoteNoteRig(t)
	refs, err := g.local.LsRemote(context.Background(), g.remote, NotesRef)
	if err != nil {
		t.Fatal(err)
	}
	ref, release, err := g.local.FetchPrivate(context.Background(), g.remote, refs[NotesRef])
	if err != nil {
		t.Fatal(err)
	}
	lock := filepath.Join(g.local.Dir, ".git", ref+".lock")
	if err := os.WriteFile(lock, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	err = release()
	if err == nil || !strings.Contains(err.Error(), ref) {
		t.Fatalf("release with the ref locked: %v, want an error naming %s", err, ref)
	}
	if err := os.Remove(lock); err != nil {
		t.Fatal(err)
	}
}
