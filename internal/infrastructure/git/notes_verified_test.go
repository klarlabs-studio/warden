package git

import (
	"fmt"
	"os/exec"
	"slices"
	"strings"
	"testing"
)

// noteRepo is a repository with three commits, C and D carrying a warden
// note each and E carrying none.
type noteRepo struct {
	r       *Repo
	c, d, e string
}

func newNoteRepo(t *testing.T, format string) *noteRepo {
	t.Helper()
	r := newObjectRepo(t, format)
	commit := func(msg string) string {
		t.Helper()
		gitRun(t, r.Dir, "-c", "user.name=warden-test", "-c", "user.email=warden-test@invalid",
			"commit", "-q", "--allow-empty", "--no-verify", "-m", msg)
		return strings.TrimSpace(mustGit(t, r.Dir, "rev-parse", "HEAD"))
	}
	n := &noteRepo{r: r}
	n.c, n.d, n.e = commit("c"), commit("d"), commit("e")
	for _, sha := range []string{n.c, n.d} {
		gitRun(t, r.Dir, "-c", "user.name=warden-test", "-c", "user.email=warden-test@invalid",
			"notes", "--ref=warden", "add", "-m", fmt.Sprintf(`{"commit_sha":%q}`, sha), sha)
	}
	return n
}

// noteBlobOf is the id of sha's note blob, as git lists it.
func (n *noteRepo) noteBlobOf(t *testing.T, sha string) string {
	t.Helper()
	return strings.TrimSpace(mustGit(t, n.r.Dir, "notes", "--ref=warden", "list", sha))
}

func wantRecordFor(t *testing.T, r *Repo, sha string) {
	t.Helper()
	rec, err := r.ReadNote(sha)
	if err != nil {
		t.Fatalf("ReadNote(%s): %v", sha[:8], err)
	}
	if rec == nil || rec.CommitSHA != sha {
		t.Fatalf("ReadNote(%s) = %+v, want the record written for it", sha[:8], rec)
	}
}

// The verified reads give git's answers on an intact repository.
func TestVerifiedNotes_AgreeWithGit(t *testing.T) {
	for _, format := range []string{"sha1", "sha256"} {
		t.Run(format, func(t *testing.T) {
			n := newNoteRepo(t, format)
			wantRecordFor(t, n.r, n.c)
			wantRecordFor(t, n.r, n.d)
			if rec, err := n.r.ReadNote(n.e); err != nil || rec != nil {
				t.Errorf("ReadNote(un-noted E) = %+v, %v; want no record and no error", rec, err)
			}
			got, err := n.r.NotedCommits()
			if err != nil {
				t.Fatal(err)
			}
			if want := []string{n.c, n.d}; !sameSet(got, want) {
				t.Errorf("NotedCommits = %v, want %v", got, want)
			}
		})
	}
}

// With no notes ref at all, nothing is noted and nothing fails.
func TestVerifiedNotes_NoNotesRef(t *testing.T) {
	n := newNoteRepo(t, "sha1")
	gitRun(t, n.r.Dir, "update-ref", "-d", NotesRef)
	if rec, err := n.r.ReadNote(n.c); err != nil || rec != nil {
		t.Errorf("ReadNote without a notes ref = %+v, %v; want nothing", rec, err)
	}
	if got, err := n.r.NotedCommits(); err != nil || len(got) != 0 {
		t.Errorf("NotedCommits without a notes ref = %v, %v; want none", got, err)
	}
}

// git spreads a large notes tree over two-character directories (fanout);
// the verified walk finds notes at any depth.
func TestVerifiedNotes_FanoutTree(t *testing.T) {
	n := newNoteRepo(t, "sha1")
	var stream strings.Builder
	const extra = 300
	for i := 1; i <= extra; i++ {
		fmt.Fprintf(&stream, "commit refs/heads/many\nmark :%d\ncommitter warden-test <warden-test@invalid> %d +0000\ndata 2\n%d\n", i, i, i%10)
		if i > 1 {
			fmt.Fprintf(&stream, "from :%d\n", i-1)
		}
	}
	fmt.Fprintf(&stream, "commit %s\ncommitter warden-test <warden-test@invalid> 0 +0000\ndata 0\nfrom %s^0\n", NotesRef, NotesRef)
	for i := 1; i <= extra; i++ {
		fmt.Fprintf(&stream, "N inline :%d\ndata 2\n{}\n", i)
	}
	cmd := exec.Command("git", "fast-import", "--quiet")
	cmd.Dir = n.r.Dir
	cmd.Stdin = strings.NewReader(stream.String())
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("fast-import: %v\n%s", err, out)
	}
	if top := mustGit(t, n.r.Dir, "ls-tree", NotesRef); !strings.Contains(top, " tree ") {
		t.Fatalf("the fixture is wrong: the notes tree has no fanout:\n%s", top)
	}
	wantRecordFor(t, n.r, n.c)
	wantRecordFor(t, n.r, n.d)
	got, err := n.r.NotedCommits()
	if err != nil {
		t.Fatal(err)
	}
	listed := strings.Fields(mustGit(t, n.r.Dir, "notes", "--ref=warden", "list"))
	var want []string
	for i := 1; i < len(listed); i += 2 {
		want = append(want, listed[i])
	}
	if len(want) != extra+2 || !sameSet(got, want) {
		t.Errorf("NotedCommits found %d, git lists %d (want %d)", len(got), len(want), extra+2)
	}
}

// warden#460 (2): a note blob whose bytes are another commit's note, loose
// or packed, is refused, not read as C's record.
func TestVerifiedNotes_RefuseANoteBlobWhoseBytesAreAnotherNote(t *testing.T) {
	for _, format := range []string{"sha1", "sha256"} {
		for kind, swap := range swaps {
			t.Run(format+"/"+kind, func(t *testing.T) {
				n := newNoteRepo(t, format)
				swap(t, n.r, format, n.noteBlobOf(t, n.c), n.noteBlobOf(t, n.d))
				rec, err := n.r.ReadNote(n.c)
				if err == nil {
					t.Fatalf("ReadNote(C) = %+v with C's note blob holding D's note; want it refused", rec)
				}
				wantMismatch(t, "ReadNote", err)
			})
		}
	}
}

// A notes tree whose bytes are an older notes tree hides D's note: refused,
// not read as "D carries no note".
func TestVerifiedNotes_RefuseANotesTreeWhoseBytesAreAnotherTree(t *testing.T) {
	n := newNoteRepo(t, "sha1")
	newTree := strings.TrimSpace(mustGit(t, n.r.Dir, "rev-parse", NotesRef+"^{tree}"))
	oldTree := strings.TrimSpace(mustGit(t, n.r.Dir, "rev-parse", NotesRef+"^^{tree}"))
	plantLoose(t, n.r.Dir, newTree, oldTree)
	if rec, err := n.r.ReadNote(n.d); err == nil {
		t.Fatalf("ReadNote(D) = %+v, nil through a substituted notes tree; want it refused", rec)
	} else {
		wantMismatch(t, "ReadNote", err)
	}
	if got, err := n.r.NotedCommits(); err == nil {
		t.Fatalf("NotedCommits = %v, nil through a substituted notes tree; want it refused", got)
	}
}

// A replace ref on a note blob does not change what is read.
func TestVerifiedNotes_IgnoreReplaceRefs(t *testing.T) {
	n := newNoteRepo(t, "sha1")
	gitRun(t, n.r.Dir, "replace", n.noteBlobOf(t, n.c), n.noteBlobOf(t, n.d))
	wantRecordFor(t, n.r, n.c)
}

func sameSet(a, b []string) bool {
	a, b = slices.Clone(a), slices.Clone(b)
	slices.Sort(a)
	slices.Sort(b)
	return slices.Equal(a, b)
}
