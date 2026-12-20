package service

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.klarlabs.de/warden/internal/domain"
)

// noteObject is the object id of the note refs/notes/warden names for c.
func noteObject(t *testing.T, dir, c string) string {
	t.Helper()
	return gitIn(t, dir, "notes", "--ref", "warden", "list", c)
}

// pointNoteAt makes refs/notes/warden name object for c, as a gate that
// rewrites the note does.
func pointNoteAt(t *testing.T, dir, c, object string) {
	t.Helper()
	gitIn(t, dir, "notes", "--ref", "warden", "add", "-f", "-C", object, c)
}

func (f *treeFixture) verifyPinned(t *testing.T, object string) VerifyResult {
	t.Helper()
	opts := f.opts
	opts.NoteObject = object
	res, err := f.svc.VerifyTreeKeyed(f.c, opts, f.keys...)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

// treeDowngrade writes two trusted notes for P, A matching this machine's
// fingerprint and B made on another runner, and leaves the ref naming B.
func treeDowngrade(t *testing.T, f *treeFixture) (a, b string) {
	t.Helper()
	f.prove(t, "main", func(rec *domain.RunRecord) { rec.RunID = "rA" })
	a = noteObject(t, f.dir, f.p)
	f.prove(t, "main", func(rec *domain.RunRecord) {
		rec.RunID = "rB"
		rec.TreeScope.Fingerprint.Runner = "someone-elses-runner"
	})
	b = noteObject(t, f.dir, f.p)
	if a == b {
		t.Fatal("the two notes are one object")
	}
	return a, b
}

// kiln#239: the tree-scope checks judge exactly the object the caller lends,
// whatever the notes ref names around the verify.
func TestVerifyTreePinned_JudgesTheObjectNotTheRef(t *testing.T) {
	f := newTreeFixture(t, treeConfig)
	a, b := treeDowngrade(t, f)

	// The ref names B; the caller lends A: A is judged, and accepted.
	res := f.verifyPinned(t, a)
	if !res.Validated || res.ProofKey != domain.ProofKeyTree || res.ProvenCommit != f.p || res.ProvenNote != a {
		t.Fatalf("pinned A: validated %v key %q proven %q note %q; refusals %+v %q",
			res.Validated, res.ProofKey, res.ProvenCommit, res.ProvenNote, res.TreeCandidates, res.TreeRefusal)
	}
	if res.Record == nil || res.Record.RunID != "rA" {
		t.Fatalf("lent a record other than the pinned object: %+v", res.Record)
	}

	// The ref names A, which a ref-reading verify would accept; the caller
	// lends B, whose tree scope was made on another runner: refused.
	pointNoteAt(t, f.dir, f.p, a)
	if plain := f.verify(t); !plain.Validated {
		t.Fatal("the fixture is wrong: the ref's note should be accepted")
	}
	wantRefused(t, f.verifyPinned(t, b), "fingerprint differs")
}

// The pinned object is read from the object store alone: with no notes ref
// at all, and with a valid note of C's own, the answer is the object's.
func TestVerifyTreePinned_ReadsNoNotesRef(t *testing.T) {
	f := newTreeFixture(t, treeConfig)
	f.prove(t, "main", nil)
	a := noteObject(t, f.dir, f.p)
	if err := f.svc.Repo().WriteNote(f.c, signAs(t, f.svc, attestRecord(f.c, "rC"))); err != nil {
		t.Fatal(err)
	}

	res := f.verifyPinned(t, a)
	if !res.Validated || res.ProofKey != domain.ProofKeyTree || res.ProvenCommit != f.p {
		t.Fatalf("with C's own note: key %q proven %q; the pinned object must answer", res.ProofKey, res.ProvenCommit)
	}

	gitIn(t, f.dir, "update-ref", "-d", "refs/notes/warden")
	if res := f.verifyPinned(t, a); !res.Validated || res.ProvenNote != a {
		t.Fatalf("without a notes ref: validated %v; refusals %+v %q", res.Validated, res.TreeCandidates, res.TreeRefusal)
	}
}

// The object must belong to a candidate: a trusted record of the commit
// itself, or of a commit with another tree, is not one.
func TestVerifyTreePinned_RefusesAnObjectOfNoCandidate(t *testing.T) {
	f := newTreeFixture(t, treeConfig)
	if err := f.svc.Repo().WriteNote(f.c, signAs(t, f.svc, attestRecord(f.c, "rC"))); err != nil {
		t.Fatal(err)
	}
	wantRefused(t, f.verifyPinned(t, noteObject(t, f.dir, f.c)), "attests the commit itself")

	other := writeCommit(t, f.dir, "x.txt", "another tree\n", "X: another tree")
	if err := f.svc.Repo().WriteNote(other, signAs(t, f.svc, attestRecord(other, "rX"))); err != nil {
		t.Fatal(err)
	}
	wantRefused(t, f.verifyPinned(t, noteObject(t, f.dir, other)), "another tree")
}

// The tree key's own refusals still hold for a pinned object.
func TestVerifyTreePinned_NeedsAPinnedSigner(t *testing.T) {
	f := newTreeFixture(t, treeConfig)
	f.prove(t, "main", nil)
	opts := f.opts
	opts.NoteObject = noteObject(t, f.dir, f.p)
	res, err := f.svc.VerifyTreeKeyed(f.c, opts)
	if err != nil {
		t.Fatal(err)
	}
	wantRefused(t, res, "pinned signer")
}

// What is not a readable note object is an error, never a refusal of
// something else: the caller named one object and it cannot be judged.
func TestVerifyPinned_UnreadableObjects(t *testing.T) {
	f := newTreeFixture(t, treeConfig)
	f.prove(t, "main", nil)
	a := noteObject(t, f.dir, f.p)
	notJSON := strings.TrimSpace(gitIn(t, f.dir, "hash-object", "-w", "--stdin"))
	for name, object := range map[string]string{
		"abbreviated":   a[:12],
		"a revision":    "refs/notes/warden:" + f.p,
		"missing":       strings.Repeat("0", len(a)),
		"a commit":      f.p,
		"not a record":  notJSON,
		"an option":     "--all",
		"with a suffix": a + "^{blob}",
		// cat-file blob peels an annotated tag to the note it points at;
		// those bytes do not hash to the tag's id, so it is refused.
		"an annotated tag of a note": annotatedTag(t, f.dir, a),
	} {
		t.Run(name, func(t *testing.T) {
			opts := f.opts
			opts.NoteObject = object
			if _, err := f.svc.VerifyTreeKeyed(f.c, opts, f.keys...); err == nil {
				t.Fatalf("note object %q judged", object)
			}
			if _, err := f.svc.VerifyEquivalent(f.c, EquivalentOptions{NoteObject: object}, f.keys...); err == nil {
				t.Fatalf("equivalent: note object %q judged", object)
			}
		})
	}
}

func (f *equivFixture) verifyPinned(t *testing.T, object string) VerifyResult {
	t.Helper()
	opts := f.opts
	opts.NoteObject = object
	res, err := f.svc.VerifyEquivalent(f.c, opts, f.keys...)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func TestVerifyEquivalentPinned_JudgesTheObjectNotTheRef(t *testing.T) {
	f := newEquivFixture(t, equivConfig, "")
	f.prove(t, f.p, nil)
	a := noteObject(t, f.dir, f.p)
	f.prove(t, f.p, func(rec *domain.RunRecord) {
		rec.RunID = "rB"
		rec.DependenciesDrifted = []domain.DepDrift{{Lockfile: "package-lock.json"}}
	})
	b := noteObject(t, f.dir, f.p)

	res := f.verifyPinned(t, a)
	if !res.Validated || res.ProofKey != domain.ProofKeyEquivalent || res.ProvenCommit != f.p || res.ProvenNote != a || res.Record.RunID != "rM" {
		t.Fatalf("pinned A: validated %v key %q proven %q note %q; refusals %+v %q",
			res.Validated, res.ProofKey, res.ProvenCommit, res.ProvenNote, res.TreeCandidates, res.TreeRefusal)
	}

	pointNoteAt(t, f.dir, f.p, a)
	wantRefused(t, f.verifyPinned(t, b), "dependencies drifted")

	gitIn(t, f.dir, "update-ref", "-d", "refs/notes/warden")
	if res := f.verifyPinned(t, a); !res.Validated {
		t.Fatalf("without a notes ref: refusals %+v %q", res.TreeCandidates, res.TreeRefusal)
	}
}

func TestVerifyEquivalentPinned_ExcludedOrForeignObjectsAreRefused(t *testing.T) {
	f := newEquivFixture(t, equivConfig, "")
	f.prove(t, f.p, nil)
	a := noteObject(t, f.dir, f.p)

	f.opts.Exclude = []string{f.p}
	wantRefused(t, f.verifyPinned(t, a), excludedByCaller)
	f.opts.Exclude = nil

	f.prove(t, f.h, nil)
	wantRefused(t, f.verifyPinned(t, noteObject(t, f.dir, f.h)), "another tree")
}

// The commit a pinned record names is read from the blob, so it must be a
// full object id: a signed "HEAD^" or "main" would mean whatever that name
// is at verify time (#449 review).
func TestVerifyTreePinned_RefusesARecordNamingARevision(t *testing.T) {
	for name, refusal := range map[string]string{
		"HEAD^": "not a full object id",
		"UPPER": "not a full object id",
		"a tag": "not a commit",
	} {
		t.Run(name, func(t *testing.T) {
			f := newTreeFixture(t, treeConfig)
			named := name
			switch name {
			case "UPPER":
				named = strings.ToUpper(f.p)
			case "a tag":
				gitIn(t, f.dir, "tag", "-a", "-m", "P", "p-tag", f.p)
				named = gitIn(t, f.dir, "rev-parse", "p-tag")
			}
			f.prove(t, "main", func(rec *domain.RunRecord) { rec.CommitSHA = named })
			if got := gitIn(t, f.dir, "rev-parse", named+"^{commit}"); got != f.p {
				t.Fatalf("fixture: %s resolves to %s, not P", named, got)
			}
			wantRefused(t, f.verifyPinned(t, noteObject(t, f.dir, f.p)), refusal)
		})
	}
}

// tamperC leaves on C a note whose signature no longer verifies.
func tamperC(t *testing.T, svc *Service, c string) {
	t.Helper()
	rec := signAs(t, svc, attestRecord(c, "rC"))
	rec.RunID = "rC-edited-after-signing"
	if err := svc.Repo().WriteNote(c, rec); err != nil {
		t.Fatal(err)
	}
}

// A pinned verify does not let C's own note answer, but a broken signature
// on it is evidence of tampering and refuses, as it does unpinned.
func TestVerifyPinned_RefusesWhenTheCommitsOwnNoteIsTampered(t *testing.T) {
	const tampered = "the commit's own note carries a signature that does not verify"
	tf := newTreeFixture(t, treeConfig)
	tf.prove(t, "main", nil)
	a := noteObject(t, tf.dir, tf.p)
	tamperC(t, tf.svc, tf.c)
	wantRefused(t, tf.verify(t), tampered)
	wantRefused(t, tf.verifyPinned(t, a), tampered)

	ef := newEquivFixture(t, equivConfig, "")
	ef.prove(t, ef.p, nil)
	a = noteObject(t, ef.dir, ef.p)
	tamperC(t, ef.svc, ef.c)
	wantRefused(t, ef.verify(t), tampered)
	wantRefused(t, ef.verifyPinned(t, a), tampered)
}

// plantLoose overwrites the loose file of victim with source's, as a process
// that can write .git/objects does: git then serves source's bytes under
// victim's id, and does not hash-check a loose object on read.
func plantLoose(t *testing.T, dir, victim, source string) {
	t.Helper()
	path := func(oid string) string { return filepath.Join(dir, ".git", "objects", oid[:2], oid[2:]) }
	raw, err := os.ReadFile(path(source))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path(victim), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path(victim), raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

// The reviewer's attack on kiln#239: the caller pins B, a signed note that
// is refused on its own merits; another process has put the bytes of A, a
// note that is accepted, in B's loose file. A pinned verify must not judge
// A and report B as the note it proved: the object is refused outright.
func TestVerifyPinned_RefusesAnObjectWhoseBytesAreAnotherNote(t *testing.T) {
	t.Setenv("GIT_NO_REPLACE_OBJECTS", "1")
	f := newTreeFixture(t, treeConfig)
	a, b := treeDowngrade(t, f)
	wantRefused(t, f.verifyPinned(t, b), "fingerprint differs")

	plantLoose(t, f.dir, b, a)
	opts := f.opts
	opts.NoteObject = b
	res, err := f.svc.VerifyTreeKeyed(f.c, opts, f.keys...)
	if err == nil {
		t.Fatalf("judged A's bytes under B: validated %v, proven note %q, run %q",
			res.Validated, res.ProvenNote, runOf(res))
	}
	if !strings.Contains(err.Error(), "does not hash to its id") {
		t.Errorf("the error must name the mismatch: %v", err)
	}
	if _, err := f.svc.VerifyEquivalent(f.c, EquivalentOptions{NoteObject: b}, f.keys...); err == nil {
		t.Error("equivalent: judged A's bytes under B")
	}
}

func runOf(res VerifyResult) string {
	if res.Record == nil {
		return ""
	}
	return res.Record.RunID
}

// annotatedTag makes an annotated tag pointing at object and returns the
// tag object's id.
func annotatedTag(t *testing.T, dir, object string) string {
	t.Helper()
	gitIn(t, dir, "-c", "user.name=warden-test", "-c", "user.email=warden-test@invalid", "tag", "-a", "-m", "tag of a note", "note-tag-"+object[:8], object)
	return strings.TrimSpace(gitIn(t, dir, "rev-parse", "refs/tags/note-tag-"+object[:8]))
}

// kiln#239: a pinned verdict says the object judged was hash-verified, on
// the path that hashed it, under both keys. (#442: so does an unpinned one,
// whose read has been hash-verified since #457; see below.)
func TestVerifyPinned_VerdictSaysTheObjectWasHashVerified(t *testing.T) {
	tf := newTreeFixture(t, treeConfig)
	tf.prove(t, "main", nil)
	a := noteObject(t, tf.dir, tf.p)
	if res := tf.verifyPinned(t, a); !res.Validated || res.ProvenNote != a || !res.ProvenNoteHashVerified {
		t.Fatalf("tree, pinned: validated %v note %q hash-verified %v", res.Validated, res.ProvenNote, res.ProvenNoteHashVerified)
	}

	ef := newEquivFixture(t, equivConfig, "")
	ef.prove(t, ef.p, nil)
	a = noteObject(t, ef.dir, ef.p)
	if res := ef.verifyPinned(t, a); !res.Validated || res.ProvenNote != a || !res.ProvenNoteHashVerified {
		t.Fatalf("equivalent, pinned: validated %v note %q hash-verified %v", res.Validated, res.ProvenNote, res.ProvenNoteHashVerified)
	}
}

// The verdict's claim rests on the hashed id equalling the pinned one, not
// on a read having happened: ReadNoteObject already refuses a mismatch, and
// this keeps the claim honest if a later reader does not.
func TestPinnedNote_HashVerifiedNeedsTheHashedIDToBeThePinnedOne(t *testing.T) {
	const a, b = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	for name, tc := range map[string]struct {
		pin  *judgedNote
		want bool
	}{
		"hashed to the pinned id": {&judgedNote{oid: a, hashedID: a}, true},
		"hashed to another id":    {&judgedNote{oid: a, hashedID: b}, false},
		"never hashed":            {&judgedNote{oid: a}, false},
		"an empty pin":            {&judgedNote{}, false},
		"no pin":                  {nil, false},
	} {
		if got := tc.pin.hashVerified(); got != tc.want {
			t.Errorf("%s: hashVerified() = %v, want %v", name, got, tc.want)
		}
	}
}

// #442: an unpinned verdict names the note object it judged, the blob
// refs/notes/warden held for P when warden read it, hash-verified, under
// both keys. A caller comparing note ids before and after no longer has to
// trust that a second read saw what the verify saw: the verify says which
// object it judged.
func TestVerifyUnpinned_NamesTheNoteObjectItJudged(t *testing.T) {
	tf := newTreeFixture(t, treeConfig)
	tf.prove(t, "main", nil)
	a := noteObject(t, tf.dir, tf.p)
	if res := tf.verify(t); !res.Validated || res.ProvenNote != a || !res.ProvenNoteHashVerified {
		t.Fatalf("tree, unpinned: validated %v note %q (want %s) hash-verified %v", res.Validated, res.ProvenNote, a, res.ProvenNoteHashVerified)
	}

	ef := newEquivFixture(t, equivConfig, "")
	ef.prove(t, ef.p, nil)
	a = noteObject(t, ef.dir, ef.p)
	if res := ef.verify(t); !res.Validated || res.ProvenNote != a || !res.ProvenNoteHashVerified {
		t.Fatalf("equivalent, unpinned: validated %v note %q (want %s) hash-verified %v", res.Validated, res.ProvenNote, a, res.ProvenNoteHashVerified)
	}
}
