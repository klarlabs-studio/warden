package git

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"math/big"
	"strconv"
	"strings"
	"time"
)

// notesUpdateTries bounds how often a change of a notes ref starts again
// because another process changed the ref meanwhile.
const notesUpdateTries = 50

// notesUpdateRefused is how often in a row git may fail to set a ref that
// nobody changed: another process can hold its lock for a moment.
const notesUpdateRefused = 10

// updateNotes changes the notes ref ref (its full name). change works on
// scratch, a ref of its own that starts as a copy, and ref then moves to the
// result only if it still is what the copy was made of. Otherwise another gate
// in this clone wrote a note meanwhile, and change starts again from there.
//
// git notes reads the ref, writes a commit and sets the ref, without a look at
// what it is by then: of two notes added at the same moment one is lost, and
// both commands succeed.
//
// with are lines for git update-ref --stdin: other refs that move together with
// ref, or not at all.
func (r *Repo) updateNotes(ref string, change func(scratch string) error, with ...string) error {
	refused := 0
	for try := range notesUpdateTries {
		if try > 0 {
			pause(try)
		}
		before, err := r.refValue(ref)
		if err != nil {
			return err
		}
		after, err := r.changedCopy(before, change)
		if err != nil {
			return err
		}
		if after == before {
			return nil
		}
		old := before
		if old == "" {
			old = strings.Repeat("0", len(after)) // ref must not exist
		}
		if err = r.moveRefs(append([]string{"update " + ref + " " + after + " " + old}, with...)); err == nil {
			return nil
		}
		now, lookErr := r.refValue(ref)
		if lookErr != nil {
			return lookErr
		}
		if now != before {
			refused = 0
			continue
		}
		refused++
		if refused == notesUpdateRefused {
			return err
		}
	}
	return fmt.Errorf("git: %s changed each of %d times this clone tried to add to it", ref, notesUpdateTries)
}

// moveRefs carries out lines for git update-ref --stdin, all of them or none.
func (r *Repo) moveRefs(lines []string) error {
	args := []string{"update-ref", "-m", "warden: notes", "--stdin"}
	cmd := gitCmd(r.Dir, args...)
	cmd.Stdin = strings.NewReader(strings.Join(lines, "\n") + "\n")
	_, err := runCmd(cmd, args)
	return err
}

// changedCopy is the notes commit change makes of before, "" for no notes.
func (r *Repo) changedCopy(before string, change func(scratch string) error) (after string, err error) {
	scratch, err := scratchNotesRef()
	if err != nil {
		return "", err
	}
	defer func() { _, _ = r.run("update-ref", "-d", scratch) }()
	if before != "" {
		if _, err := r.run("update-ref", scratch, before); err != nil {
			return "", err
		}
	}
	if err := change(scratch); err != nil {
		return "", err
	}
	return r.refValue(scratch)
}

// refValue is the object ref names, or "" when there is no such ref.
func (r *Repo) refValue(ref string) (string, error) {
	id, err := r.run("rev-parse", "-q", "--verify", ref)
	if exitedWithOne(err) {
		return "", nil
	}
	return id, err
}

// scratchNotesPrefix begins the name of every scratch ref. The time it was made
// follows, since the commit it points at can be much older.
const scratchNotesPrefix = "refs/notes/warden-tmp-"

// scratchNotesAge is how old a scratch ref is when its process is surely gone.
const scratchNotesAge = 24 * time.Hour

// scratchNotesRef names a ref nobody else uses. It is under refs/notes/, or git
// notes refuses it, and is never pushed.
func scratchNotesRef() (string, error) {
	name := make([]byte, 8)
	if _, err := rand.Read(name); err != nil {
		return "", err
	}
	return fmt.Sprintf("%s%d-%s", scratchNotesPrefix, time.Now().Unix(), hex.EncodeToString(name)), nil
}

// pruneScratchNotes removes the scratch refs that killed runs left behind. Like
// the worktrees' sweep it is best-effort.
func (r *Repo) pruneScratchNotes() {
	refs, err := r.run("for-each-ref", "--format=%(refname)", scratchNotesPrefix+"*")
	if err != nil {
		return
	}
	for _, ref := range splitLines(refs) {
		made, _, _ := strings.Cut(strings.TrimPrefix(ref, scratchNotesPrefix), "-")
		at, err := strconv.ParseInt(made, 10, 64)
		if err == nil && time.Since(time.Unix(at, 0)) > scratchNotesAge {
			_, _ = r.run("update-ref", "-d", ref)
		}
	}
}

// pause waits a little, longer with each try and never the same for two
// processes.
func pause(try int) {
	limit := int64(min(try, 10)) * int64(10*time.Millisecond)
	n, err := rand.Int(rand.Reader, big.NewInt(limit))
	if err != nil {
		n = big.NewInt(limit)
	}
	time.Sleep(time.Duration(n.Int64()))
}
