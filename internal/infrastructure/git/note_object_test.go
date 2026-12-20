package git

import (
	"bytes"
	"crypto/sha1" //nolint:gosec // git's object format in a test fixture
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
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

			if obj, err := r.ReadNoteObject(a); err != nil || obj.Record.RunID != "rA" || obj.HashedID != a {
				t.Fatalf("an intact object must read as itself, hashed: %+v, %v", obj, err)
			}

			plantLoose(t, r.Dir, a, b)
			served := strings.TrimSpace(mustGit(t, r.Dir, "cat-file", "blob", a))
			if served != `{"run_id":"rB"}` {
				t.Fatalf("the fixture is wrong: git should serve B's bytes under A, served %q", served)
			}

			obj, err := r.ReadNoteObject(a)
			if err == nil {
				t.Fatalf("judged B's record (run %q) under A's id", obj.Record.RunID)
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
	obj, err := r.ReadNoteObject(oid)
	if err != nil || obj.Record.RunID != "rW" {
		t.Fatalf("read %+v, %v", obj, err)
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

// blobIDOf is the id git would give content, without writing it.
func blobIDOf(t *testing.T, dir, content string) string {
	t.Helper()
	cmd := gitCmd(dir, "hash-object", "--stdin")
	cmd.Stdin = strings.NewReader(content)
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(out))
}

// forgePack packs the blob source alone, then rewrites the pack's .idx so
// its one entry is named victim: a self-consistent index (fanout, sorted
// names and trailer checksum all valid) that maps victim's id to source's
// bytes. git trusts the index on read, as it trusts a loose file's path.
func forgePack(t *testing.T, dir, format, victim, source string) {
	t.Helper()
	packDir := filepath.Join(dir, ".git", "objects", "pack")
	cmd := gitCmd(dir, "pack-objects", filepath.Join(packDir, "pack"))
	cmd.Stdin = strings.NewReader(source + "\n")
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	idxPath := filepath.Join(packDir, "pack-"+strings.TrimSpace(string(out))+".idx")
	idx, err := os.ReadFile(idxPath)
	if err != nil {
		t.Fatal(err)
	}
	newHash := sha1.New
	if format == "sha256" {
		newHash = sha256.New
	}
	size := newHash().Size()
	const header, fanout = 8, 256 * 4
	if !bytes.Equal(idx[:4], []byte{0xff, 't', 'O', 'c'}) || binary.BigEndian.Uint32(idx[4:8]) != 2 ||
		binary.BigEndian.Uint32(idx[header+fanout-4:header+fanout]) != 1 {
		t.Fatalf("not a one-object v2 index")
	}
	name, err := hex.DecodeString(victim)
	if err != nil || len(name) != size {
		t.Fatalf("victim id %q", victim)
	}
	for i := range 256 {
		n := uint32(0)
		if i >= int(name[0]) {
			n = 1
		}
		binary.BigEndian.PutUint32(idx[header+4*i:], n)
	}
	copy(idx[header+fanout:], name)
	h := newHash()
	h.Write(idx[:len(idx)-size])
	copy(idx[len(idx)-size:], h.Sum(nil))
	if err := os.Chmod(idxPath, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(idxPath, idx, 0o600); err != nil {
		t.Fatal(err)
	}
}

// The packed variant of the swap: A was never written, and the only place
// git finds it is a forged pack index that maps it to B's bytes.
func TestReadNoteObject_RefusesAPackIndexThatMapsTheIDToOtherBytes(t *testing.T) {
	for _, format := range []string{"sha1", "sha256"} {
		t.Run(format, func(t *testing.T) {
			t.Setenv("GIT_NO_REPLACE_OBJECTS", "1")
			r := newObjectRepo(t, format)
			a := blobIDOf(t, r.Dir, `{"run_id":"rA"}`+"\n")
			b := writeBlob(t, r.Dir, `{"run_id":"rB"}`+"\n")
			forgePack(t, r.Dir, format, a, b)
			if _, err := os.Stat(loosePath(r.Dir, a)); !os.IsNotExist(err) {
				t.Fatalf("the fixture is wrong: A must exist only in the pack: %v", err)
			}
			if served := strings.TrimSpace(mustGit(t, r.Dir, "cat-file", "blob", a)); served != `{"run_id":"rB"}` {
				t.Fatalf("the fixture is wrong: git should serve B's bytes under A, served %q", served)
			}

			obj, err := r.ReadNoteObject(a)
			if err == nil {
				t.Fatalf("judged B's record (run %q) under A's packed id", obj.Record.RunID)
			}
			if !strings.Contains(err.Error(), "does not hash to its id") || !strings.Contains(err.Error(), b) {
				t.Errorf("the error must say the bytes are another object's, and whose: %v", err)
			}
		})
	}
}

// cat-file blob peels an annotated tag to the blob it names, so a tag id
// reads as the note's bytes. They hash to the note's id, not the tag's: the
// tag is refused, never judged as the note.
func TestReadNoteObject_RefusesAnAnnotatedTagOfANote(t *testing.T) {
	r := newObjectRepo(t, "sha1")
	note := writeBlob(t, r.Dir, `{"run_id":"rN"}`+"\n")
	gitRun(t, r.Dir, "-c", "user.name=warden-test", "-c", "user.email=warden-test@invalid", "tag", "-a", "-m", "a tag of a note", "t", note)
	tag := strings.TrimSpace(mustGit(t, r.Dir, "rev-parse", "refs/tags/t"))
	if served := strings.TrimSpace(mustGit(t, r.Dir, "cat-file", "blob", tag)); served != `{"run_id":"rN"}` {
		t.Fatalf("the fixture is wrong: git should peel the tag to the note, served %q", served)
	}
	obj, err := r.ReadNoteObject(tag)
	if err == nil {
		t.Fatalf("judged the note (run %q) under its tag's id", obj.Record.RunID)
	}
	if !strings.Contains(err.Error(), "does not hash to its id") || !strings.Contains(err.Error(), note) {
		t.Errorf("the error must name the note the tag peeled to: %v", err)
	}
}

// #442: ReadNoteOf names the note object it read for a commit, the blob the
// notes ref holds for it, and the id its bytes hash to, in both formats.
func TestReadNoteOf_NamesTheNoteObjectItRead(t *testing.T) {
	for _, format := range []string{"sha1", "sha256"} {
		t.Run(format, func(t *testing.T) {
			r := newObjectRepo(t, format)
			tree := strings.TrimSpace(mustGit(t, r.Dir, "hash-object", "-w", "-t", "tree", os.DevNull))
			commit := strings.TrimSpace(mustGit(t, r.Dir, "-c", "user.name=warden-test", "-c", "user.email=warden-test@invalid", "commit-tree", tree, "-m", "c"))
			blob := writeBlob(t, r.Dir, `{"run_id":"r1"}`)
			// The note is a commit: name an identity, as a CI runner has none.
			mustGit(t, r.Dir, "-c", "user.name=warden-test", "-c", "user.email=warden-test@invalid", "notes", "--ref", "warden", "add", "-C", blob, commit)

			obj, got, err := r.ReadNoteOf(commit)
			if err != nil || obj == nil {
				t.Fatalf("ReadNoteOf = %v, %v", obj, err)
			}
			if got != blob || obj.HashedID != blob {
				t.Errorf("note object %s hashed %s, want %s for both", got, obj.HashedID, blob)
			}
			if obj.Record.RunID != "r1" {
				t.Errorf("record %+v", obj.Record)
			}

			bare := strings.TrimSpace(mustGit(t, r.Dir, "-c", "user.name=warden-test", "-c", "user.email=warden-test@invalid", "commit-tree", tree, "-m", "no note"))
			if obj, got, err := r.ReadNoteOf(bare); obj != nil || got != "" || err != nil {
				t.Errorf("a commit with no note = (%v, %q, %v), want nothing", obj, got, err)
			}
		})
	}
}
