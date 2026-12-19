package git

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// newObjectRepo makes an empty repository in the given object format.
func newObjectRepo(t *testing.T, format string) *Repo {
	t.Helper()
	dir := t.TempDir()
	gitRun(t, dir, "init", "-q", "--object-format="+format)
	return &Repo{Dir: dir}
}

// writeBlob stores content as a loose blob and returns its id.
func writeBlob(t *testing.T, dir, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "blob")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := gitCmd(dir, "hash-object", "-w", path)
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(out))
}

// loosePath is where git keeps the loose object oid.
func loosePath(dir, oid string) string {
	return filepath.Join(dir, ".git", "objects", oid[:2], oid[2:])
}

// plantLoose overwrites the loose file of victim with source's: what a
// process that can write .git/objects does to make one id read as another
// object's bytes (kiln#239). git does not hash-check a loose object on read.
func plantLoose(t *testing.T, dir, victim, source string) {
	t.Helper()
	raw, err := os.ReadFile(loosePath(dir, source))
	if err != nil {
		t.Fatal(err)
	}
	target := loosePath(dir, victim)
	if err := os.Chmod(target, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

// The attack this guards: object A's loose file holds the bytes of another
// valid record B. git serves B under A's id, so without a hash check warden
// would judge B and report A. Both object formats, with replace objects
// disabled in the environment as the reviewer ran it: the defense must not
// rest on git's read.
func TestReadNoteObject_RefusesBytesThatDoNotHashToTheID(t *testing.T) {
	for _, format := range []string{"sha1", "sha256"} {
		t.Run(format, func(t *testing.T) {
			t.Setenv("GIT_NO_REPLACE_OBJECTS", "1")
			r := newObjectRepo(t, format)
			a := writeBlob(t, r.Dir, `{"run_id":"rA"}`+"\n")
			b := writeBlob(t, r.Dir, `{"run_id":"rB"}`+"\n")

			if rec, err := r.ReadNoteObject(a); err != nil || rec.RunID != "rA" {
				t.Fatalf("an intact object must read as itself: %+v, %v", rec, err)
			}

			plantLoose(t, r.Dir, a, b)
			served := strings.TrimSpace(mustGit(t, r.Dir, "cat-file", "blob", a))
			if served != `{"run_id":"rB"}` {
				t.Fatalf("the fixture is wrong: git should serve B's bytes under A, served %q", served)
			}

			rec, err := r.ReadNoteObject(a)
			if err == nil {
				t.Fatalf("judged B's record (run %q) under A's id", rec.RunID)
			}
			if !strings.Contains(err.Error(), "does not hash to its id") || !strings.Contains(err.Error(), b) {
				t.Errorf("the error must say the bytes are another object's, and whose: %v", err)
			}
		})
	}
}

// The bytes hashed are the bytes git served, not a trimmed copy: a record
// with surrounding whitespace still reads, and still hash-checks.
func TestReadNoteObject_HashesTheBytesAsStored(t *testing.T) {
	r := newObjectRepo(t, "sha1")
	oid := writeBlob(t, r.Dir, "\n  {\"run_id\":\"rW\"}\n\n")
	rec, err := r.ReadNoteObject(oid)
	if err != nil || rec.RunID != "rW" {
		t.Fatalf("read %+v, %v", rec, err)
	}
}

// An id of the other format names nothing in this repository, whatever git
// would make of it: refused before anything is read.
func TestReadNoteObject_RefusesAnIDOfTheOtherFormat(t *testing.T) {
	r := newObjectRepo(t, "sha1")
	_, err := r.ReadNoteObject(strings.Repeat("a", 64))
	if err == nil || !strings.Contains(err.Error(), "sha1") {
		t.Fatalf("a sha256 id in a sha1 repository: %v", err)
	}
}

func TestBlobID(t *testing.T) {
	// git hash-object of the empty blob, in each format.
	if got := blobID("sha1", nil); got != "e69de29bb2d1d6434b8b29ae775ad8c2e48c5391" {
		t.Errorf("sha1 empty blob = %s", got)
	}
	if got := blobID("sha256", nil); got != "473a0f4c3be8a93681a267e3b1e9a7dcda1185436fe141f7749120a303721813" {
		t.Errorf("sha256 empty blob = %s", got)
	}
}

func mustGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := gitCmd(dir, args...).Output()
	if err != nil {
		t.Fatalf("git %v: %v", args, err)
	}
	return string(out)
}
