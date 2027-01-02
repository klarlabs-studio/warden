package git

import (
	"bytes"
	"context"
	"crypto/sha1" //nolint:gosec // git object ids
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"os"
	"path/filepath"
	"strings"
	"time"

	"go.klarlabs.de/warden/internal/domain"
)

// FastForwardTo advances local branch to sha, but only if branch still points
// at expectedTip. The compare-then-move guard is Warden's protection against a
// concurrent commit landing during a run: if the tip has changed, moving the
// ref would silently discard that work, so it returns ErrBranchMoved instead
// (§4.3).
func (r *Repo) FastForwardTo(branch, sha, expectedTip string) error {
	current, err := r.run("rev-parse", branch)
	if err != nil {
		return err
	}
	if current != expectedTip {
		return fmt.Errorf("%w: %s is at %s, expected %s", ErrBranchMoved, branch, current, expectedTip)
	}
	if sha == expectedTip {
		return nil
	}
	ref := "refs/heads/" + branch
	// A branch checked out in ANOTHER worktree must not move underneath it: that
	// worktree's index and files would silently describe the old commit (#425).
	if elsewhere, err := r.checkedOutElsewhere(ref); err != nil {
		return err
	} else if elsewhere != "" {
		return fmt.Errorf("%w: %s is checked out in another worktree (%s); not moving it underneath that checkout",
			ErrBranchMoved, branch, elsewhere)
	}
	// update-ref with the old value makes the move atomic: git itself re-checks
	// the tip, closing the race between our rev-parse above and the write.
	msg := "warden: push " + shortSHA(expectedTip) + " -> " + shortSHA(sha)
	if _, err := r.run("update-ref", "-m", msg, ref, sha, expectedTip); err != nil {
		return err
	}
	// The branch checked out HERE moves with its index and working tree. Moving
	// only the ref left them at the old commit, so `git status` showed a staged
	// revert of everything the new commit added, and the next commit made it
	// real (#425). A two-way read-tree carries the developer's uncommitted
	// edits across and refuses when one touches a path the move changes; then
	// the ref goes back, so a refusal leaves everything as it was.
	if head, err := r.run("symbolic-ref", "-q", "HEAD"); err == nil && head == ref {
		if out, err := r.run("read-tree", "-m", "-u", expectedTip, sha); err != nil {
			_, _ = r.run("update-ref", "-m", "warden: restore after refused checkout", ref, expectedTip, sha)
			return fmt.Errorf("%w: your uncommitted changes overlap what the new commit changes, so %s was left at %s: %s",
				ErrBranchMoved, branch, shortSHA(expectedTip), out)
		}
	}
	return nil
}

// checkedOutElsewhere returns the path of another worktree that has ref checked
// out, or "" when none does.
func (r *Repo) checkedOutElsewhere(ref string) (string, error) {
	here, err := r.run("rev-parse", "--show-toplevel")
	if err != nil {
		return "", err
	}
	list, err := r.run("worktree", "list", "--porcelain")
	if err != nil {
		return "", err
	}
	var path string
	for _, line := range strings.Split(list, "\n") {
		switch {
		case strings.HasPrefix(line, "worktree "):
			path = strings.TrimPrefix(line, "worktree ")
		case line == "branch "+ref && !samePath(path, here):
			return path, nil
		}
	}
	return "", nil
}

// WorktreeTops are the top levels of the clone's worktrees, those whose folder
// is gone included.
func (r *Repo) WorktreeTops() ([]string, error) {
	list, err := r.run("worktree", "list", "--porcelain", "-z")
	if err != nil {
		return nil, err
	}
	var tops []string
	for line := range strings.SplitSeq(list, "\x00") {
		if top, ok := strings.CutPrefix(line, "worktree "); ok {
			tops = append(tops, top)
		}
	}
	return tops, nil
}

// ConfiguredWorktree is the main worktree of the git directory common when it is
// set there, as git does for a submodule, or "". WorktreeTops lists such a
// worktree by its git directory. bare means that there is no main worktree.
func (r *Repo) ConfiguredWorktree(common string) (top string, bare bool, err error) {
	top, err = r.run("--git-dir="+common, "config", "--get", "core.worktree")
	if exitedWithOne(err) {
		is, err := r.run("--git-dir="+common, "config", "--type=bool", "--default=false", "--get", "core.bare")
		return "", is == "true", err
	}
	if err != nil {
		return "", false, err
	}
	if !filepath.IsAbs(top) {
		top = filepath.Join(common, top)
	}
	return top, false, nil
}

func samePath(a, b string) bool {
	ea, errA := filepath.EvalSymlinks(a)
	eb, errB := filepath.EvalSymlinks(b)
	if errA != nil || errB != nil {
		return filepath.Clean(a) == filepath.Clean(b)
	}
	return ea == eb
}

func shortSHA(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}

// ApplyPatch applies a unified diff to the working tree (used to re-apply
// pre-commit auto-fixes computed in the worktree, §4.2). An empty patch is a
// no-op. Fixes land in the working tree, not the index, preserving whatever the
// developer had and had not staged.
func (r *Repo) ApplyPatch(patch string) error {
	if strings.TrimSpace(patch) == "" {
		return nil
	}
	// The patch is captured raw and already ends with a newline; only append one
	// if a caller passed a trimmed patch, never double it.
	if !strings.HasSuffix(patch, "\n") {
		patch += "\n"
	}
	cmd := gitCmd(r.Dir, "apply", "--binary")
	cmd.Stdin = strings.NewReader(patch)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("git apply: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return nil
}

// Push publishes branch to remote with --no-verify: Warden performs this push
// itself only after its own pipeline has already validated the change, so the
// pre-push hook must be bypassed — otherwise the push would re-trigger Warden
// and recurse indefinitely. It is the terminal external action of a passing
// pre-push run (§4.3).
func (r *Repo) Push(remote, branch string, force domain.PushForce) error {
	args := []string{"push", "--no-verify"}
	// A rewrite needs an explicit force, because warden owns the push: git's
	// pre-push hook is told nothing about the developer's --force flag, so a
	// plain push here fails as non-fast-forward no matter what they typed.
	if force == domain.ForceLease {
		if lease := r.remoteTrackingSHA(remote, branch); lease != "" {
			// Pin the lease to the REMOTE-TRACKING ref — what this clone last
			// fetched — not to the remote's live value. Pinning to the live value
			// would make the lease vacuously true and degrade it to a bare --force,
			// discarding exactly the protection it exists for: a commit someone
			// else pushed since our last fetch must invalidate the rewrite.
			args = append(args, "--force-with-lease="+branch+":"+lease)
		}
	}
	_, err := r.run(append(args, remote, branch)...)
	return err
}

// remoteTrackingSHA returns this clone's last-fetched value for remote/branch,
// or "" when no such ref exists (a branch that has never been pushed). It
// cannot fail: an absent ref is a clean miss, not an error, so callers get a
// plain string rather than an error they would only ever compare against nil.
func (r *Repo) remoteTrackingSHA(remote, branch string) string {
	out, err := r.run("rev-parse", "--verify", "--quiet", "refs/remotes/"+remote+"/"+branch)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(out)
}

// PushSpanBase returns the commit this push starts from: the newest commit
// reachable from branch that the remote ALREADY has. Everything after it in
// (base, branch] is what this push publishes, which is exactly the span a
// passing run vouches for (see domain.RunRecord.CoversFrom).
//
// It is computed against every ref under refs/remotes/<remote>/, not just this
// branch's tracking ref, so it stays correct after a rebase: the rebased
// commits are all new to the remote, and the boundary lands on the merge-base
// with whatever the remote already had. Returns "" when no boundary exists
// (an unrelated or entirely new history), which records no span rather than
// guessing one.
func (r *Repo) PushSpanBase(remote, branch string) (string, error) {
	out, err := r.run("rev-list", "--boundary", branch, "--not", "--remotes="+remote)
	if err != nil {
		return "", err
	}
	// `--boundary` prefixes with '-' the commits just outside the set — i.e. the
	// ones the remote already has. The first is the nearest.
	for line := range strings.SplitSeq(out, "\n") {
		if rest, ok := strings.CutPrefix(strings.TrimSpace(line), "-"); ok {
			return rest, nil
		}
	}
	return "", nil
}

// CommitsInSpan lists the commits in (base, head], i.e. those a push with this
// span published. An empty base yields nothing: a span warden could not
// determine covers nothing, rather than everything.
func (r *Repo) CommitsInSpan(base, head string) ([]string, error) {
	if base == "" || head == "" {
		return nil, nil
	}
	out, err := r.run("rev-list", base+".."+head)
	if err != nil {
		return nil, err
	}
	var shas []string
	for line := range strings.SplitSeq(out, "\n") {
		if s := strings.TrimSpace(line); s != "" {
			shas = append(shas, s)
		}
	}
	return shas, nil
}

// PushRewritesHistory reports whether pushing branch to remote would discard
// commits the remote currently has — i.e. the remote tip is not an ancestor of
// the local tip. That is the signal warden uses in place of the --force flag it
// never sees. A branch with no remote-tracking ref (never pushed) rewrites
// nothing. Errors resolve to false: warden must not force on a guess.
func (r *Repo) PushRewritesHistory(remote, branch string) (bool, error) {
	remoteTip := r.remoteTrackingSHA(remote, branch)
	if remoteTip == "" {
		return false, nil
	}
	local, err := r.run("rev-parse", "--verify", branch)
	if err != nil {
		return false, err
	}
	return r.RewritesRemoteAt(remote, branch, strings.TrimSpace(local))
}

// RewritesRemoteAt reports whether updating remote/branch to sha would discard
// commits the remote has: the remote-tracking tip is not an ancestor of sha.
// It asks about a commit rather than the branch ref, so the decision can be made
// BEFORE warden moves the branch — a push that is going to be refused must not
// have rewritten the local branch on its way to the refusal (#409). A branch the
// remote does not have rewrites nothing.
func (r *Repo) RewritesRemoteAt(remote, branch, sha string) (bool, error) {
	remoteTip := r.remoteTrackingSHA(remote, branch)
	if remoteTip == "" {
		return false, nil
	}
	// Exit 0 means remoteTip is an ancestor of sha: an ordinary fast-forward.
	if _, err := r.run("merge-base", "--is-ancestor", remoteTip, sha); err != nil {
		return true, nil
	}
	return false, nil
}

// UnmergedRemoteCommits lists commits on remote/branch with no patch-equivalent
// in the local branch, using `git cherry` — the same patch-id equivalence rebase
// itself uses to drop commits already applied upstream.
//
// This is the distinction PushRewritesHistory cannot make. "The remote tip is
// not an ancestor of ours" is true both when we rebased our OWN commits (the
// remote holds their pre-rewrite form, and force-pushing loses nothing) and when
// someone else pushed new work to a shared branch (force-pushing destroys it).
// git cherry marks the first case '-' (an equivalent patch exists locally) and
// the second '+'. Only '+' commits are at risk.
//
// --force-with-lease does NOT cover this: the lease only asserts that the remote
// has not moved since our last fetch, so once we have fetched the colleague's
// commit the lease is satisfied and the push destroys it anyway.
func (r *Repo) UnmergedRemoteCommits(remote, branch string) ([]string, error) {
	remoteRef := remote + "/" + branch
	if _, err := r.run("rev-parse", "--verify", "--quiet", remoteRef+"^{commit}"); err != nil {
		return nil, nil // no remote branch yet: nothing can be lost
	}
	out, err := r.run("cherry", branch, remoteRef)
	if err != nil {
		return nil, err
	}
	var lost []string
	for line := range strings.SplitSeq(out, "\n") {
		sha, ok := strings.CutPrefix(strings.TrimSpace(line), "+ ")
		if !ok {
			continue // "- <sha>": an equivalent patch is already in our history
		}
		sha = strings.TrimSpace(sha)
		if r.isOurPreRewriteCommit(branch, sha) {
			continue
		}
		subject, err := r.run("log", "-1", "--format=%h %s", sha)
		if err != nil {
			subject = sha
		}
		lost = append(lost, strings.TrimSpace(subject))
	}
	return lost, nil
}

// reflogScanLimit bounds how far back a branch's reflog is searched. Its own
// pre-rewrite tips are the most recent entries, so the answer is found in the
// first few; the limit exists so a long-lived branch cannot turn this into a
// walk of thousands of ancestry checks.
const reflogScanLimit = 50

// isOurPreRewriteCommit reports whether sha is our own earlier form of work
// rather than somebody else's, for a commit git cherry could not match by
// patch-id.
//
// patch-id is not a reliable test of "same change". It ignores hunk line
// numbers but NOT the context lines quoted around a hunk, so rebasing onto a
// base that edited anything within three lines of our change alters the patch-id
// even though the change itself is untouched. That is the ordinary case: a
// branch goes BEHIND and is rebased onto the updated base (by warden's own
// pre-push rebase step before #462, by the developer since), the patch-id moves, and git cherry reports our own pre-rewrite
// commit as work that exists only on the remote. The push is then refused, and
// the advice it prints (`git pull --rebase`) cannot break the cycle because the
// next push rebases again and diverges again. The branch becomes unpushable
// through the gate, which pushes the developer toward `--no-verify` — a gate
// bypass with no provenance, the exact outcome the lease exists to prevent.
//
// Two conditions must BOTH hold, because either alone is too generous:
//
//   - the commit was once reachable from this branch locally (its reflog), so it
//     is a state this branch actually passed through rather than something
//     fetched from the remote; and
//   - it is committed by us, so a colleague's commit that we pulled in and then
//     dropped during an interactive rebase is still protected — the reflog alone
//     would have let that one be discarded.
//
// Anything unreadable — no reflog, no configured identity — answers false and
// the commit stays reported. Refusing to force is always the safe direction.
func (r *Repo) isOurPreRewriteCommit(branch, sha string) bool {
	self, err := r.run("config", "user.email")
	if err != nil || strings.TrimSpace(self) == "" {
		return false
	}
	committer, err := r.run("log", "-1", "--format=%ce", sha)
	if err != nil || !strings.EqualFold(strings.TrimSpace(committer), strings.TrimSpace(self)) {
		return false
	}
	out, err := r.run("reflog", "show", "--format=%H", branch)
	if err != nil {
		return false
	}
	seen := 0
	for line := range strings.SplitSeq(out, "\n") {
		tip := strings.TrimSpace(line)
		if tip == "" {
			continue
		}
		seen++
		if seen > reflogScanLimit {
			break
		}
		if _, err := r.run("merge-base", "--is-ancestor", sha, tip); err == nil {
			return true
		}
	}
	return false
}

// WriteNote attaches rec as JSON to commit sha under refs/notes/warden. The -f
// flag overwrites any prior note so a re-validated commit reflects its latest
// run (§9). A note in a newer format than this is kept: domain.ErrNewerNote.
func (r *Repo) WriteNote(sha string, rec domain.RunRecord) error {
	return r.writeNoteIn(NotesRef, sha, rec)
}

// writeNoteIn writes rec into ref. with is as for updateNotes.
func (r *Repo) writeNoteIn(ref, sha string, rec domain.RunRecord, with ...string) error {
	if rec.Statement != nil {
		return errors.New("git: a format 2 note is not written as a run record")
	}
	payload, err := json.Marshal(rec)
	if err != nil {
		return fmt.Errorf("git: marshal run record: %w", err)
	}
	return r.updateNotes(ref, func(scratch string) error {
		if old, _, err := r.readNoteIn(scratch, sha); err == nil && old != nil && (old.Record.NewerFormat || old.Record.Statement != nil) {
			return domain.ErrNewerNote
		}
		_, err := r.run("notes", "--ref="+scratch, "add", "-f", "-m", string(payload), sha)
		return err
	}, with...)
}

// WriteLocalNote keeps rec and the commit it is on in this clone only.
func (r *Repo) WriteLocalNote(sha string, rec domain.RunRecord) error {
	return r.writeNoteIn(LocalNotesRef, sha, rec, "update "+LocalAnchorRefPrefix+sha+" "+sha)
}

// ReadLocalNoteOf is ReadNoteOf for a note WriteLocalNote wrote.
func (r *Repo) ReadLocalNoteOf(sha string) (obj *NoteObject, blob string, err error) {
	return r.readNoteIn(LocalNotesRef, sha)
}

// PromoteLocalNote makes the local note blob the commit's note, byte for byte,
// so that it can be published. It never replaces a note that is there. The local
// note goes, with its anchor, only while it still is blob: another gate can have
// put a new one there.
func (r *Repo) PromoteLocalNote(sha, blob string) error {
	if err := r.updateNotes(NotesRef, func(scratch string) error {
		_, err := r.run("notes", "--ref="+scratch, "add", "-C", blob, sha)
		return err
	}); err != nil {
		return err
	}
	_, now, err := r.ReadNoteOf(sha)
	if err != nil {
		return err
	}
	if now != blob {
		return fmt.Errorf("git: the note of %s is %s, not the local note %s", sha, now, blob)
	}
	// The promotion is done: what fails to be tidied up stays.
	_ = r.updateNotes(LocalNotesRef, func(scratch string) error {
		if _, left, _, _, err := r.noteContentIn(scratch, sha); err != nil || left != blob {
			return err
		}
		_, err := r.run("notes", "--ref="+scratch, "remove", sha)
		return err
	}, "delete "+LocalAnchorRefPrefix+sha)
	return nil
}

// ReadNote returns the warden run record on sha, or (nil, nil) when the commit
// carries no note. Absence is not an error: most commits predate adoption or
// were made outside Warden.
//
// The notes commit, its trees and the note blob are read hash-verified and
// past replace refs (#460): each record is signed and bound to its commit, but
// a substituted blob could otherwise present another validly signed record for
// the same commit, and a substituted tree could hide the note. Either is now an
// error, never a record or an absence. The notes ref itself is not verified.
func (r *Repo) ReadNote(sha string) (*domain.RunRecord, error) {
	obj, _, err := r.ReadNoteOf(sha)
	if err != nil || obj == nil {
		return nil, err
	}
	return obj.Record, nil
}

// ReadNoteOf reads sha's note from refs/notes/warden, hash-verified, and
// names the note object it read (#442): the blob the ref held for sha at
// the moment of the read, and so the one a verdict built on the record
// judged. HashedID is recomputed from the bytes, as ReadNoteObject does. A
// commit with no note is (nil, "", nil).
func (r *Repo) ReadNoteOf(sha string) (obj *NoteObject, blob string, err error) {
	return r.readNoteIn(NotesRef, sha)
}

func (r *Repo) readNoteIn(notes, sha string) (obj *NoteObject, blob string, err error) {
	content, blob, format, found, err := r.noteContentIn(notes, sha)
	if err != nil || !found {
		return nil, "", err
	}
	rec, err := r.decodeNote(content)
	if err != nil {
		return nil, "", fmt.Errorf("git: unmarshal run record for %s: %w", sha, err)
	}
	return &NoteObject{Record: rec, HashedID: blobID(format, content)}, blob, nil
}

// decodeNote decodes a note's bytes. A format 2 note names a tree, and proves
// nothing until that is compared with the tree git has for the commit it names.
func (r *Repo) decodeNote(content []byte) (*domain.RunRecord, error) {
	rec, err := domain.DecodeNote(content)
	if err != nil || rec.Statement == nil || rec.CommitSHA == "" {
		return rec, err
	}
	for _, one := range []*domain.RunRecord{rec, rec.CarriedOriginal} {
		if one == nil {
			continue
		}
		tree, err := r.TreeSHA(one.CommitSHA)
		if err != nil {
			tree = "" // no such commit here: the note is refused, not trusted
		}
		one.Statement.Confirm(tree, time.Now())
	}
	if rec.CarriedOriginal != nil {
		rec.Statement.ConfirmOriginal(rec.CarriedOriginal.Statement)
	}
	return rec, nil
}

// noteContentIn is the bytes of sha's note, verified, with the note object's id
// and the repository's object format. notes is a notes ref or the full id of a
// notes commit.
func (r *Repo) noteContentIn(notes, sha string) (content []byte, blob, format string, found bool, err error) {
	oid, err := r.resolveObject(sha)
	if exitedWithOne(err) {
		return nil, "", "", false, nil // no such object, so no note on it
	}
	if err != nil {
		return nil, "", "", false, err
	}
	o, err := r.openObjects()
	if err != nil {
		return nil, "", "", false, err
	}
	defer func() { _ = o.Close() }()
	tree, found, err := r.notesTreeAt(o, notes)
	if err != nil || !found {
		return nil, "", "", false, err
	}
	blob, found, err = noteEntry(o, tree, oid)
	if err != nil || !found {
		return nil, "", "", false, err
	}
	typ, content, err := o.read(blob)
	if err != nil {
		return nil, "", "", false, err
	}
	if typ != "blob" {
		return nil, "", "", false, fmt.Errorf("git: the note on %s is a %s, not a blob", oid, typ)
	}
	return content, blob, o.format, true, nil
}

// notesTree is the root tree of refs/notes/warden's commit, verified; found
// is false when the ref does not exist.
func (r *Repo) notesTree(o *objectReader) (tree string, found bool, err error) {
	return r.notesTreeAt(o, NotesRef)
}

// notesTreeAt is notesTree for the notes commit notes names.
func (r *Repo) notesTreeAt(o *objectReader, notes string) (tree string, found bool, err error) {
	commit, err := r.resolveObject(notes)
	if exitedWithOne(err) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	_, content, err := o.peelCommit(commit)
	if err != nil {
		return "", false, err
	}
	tree, _, err = commitHeaders(content)
	return tree, err == nil, err
}

// noteEntry finds the note blob for oid in a notes tree, at whatever fanout
// depth git stored it ("ab/cdef…" as well as "abcdef…").
func noteEntry(o *objectReader, tree, oid string) (blob string, found bool, err error) {
	prefix := ""
	for {
		entries, err := o.tree(tree)
		if err != nil {
			return "", false, err
		}
		next := ""
		for _, e := range entries {
			path := prefix + e.name
			switch {
			case entryIsFile(e.mode) && path == oid:
				return e.oid, true, nil
			case entryIsTree(e.mode) && len(e.name) == 2 && strings.HasPrefix(oid, path):
				next = e.oid
			}
		}
		if next == "" {
			return "", false, nil
		}
		tree, prefix = next, oid[:len(prefix)+2]
	}
}

// AnchorAttested keeps an attested commit reachable by pointing a ref at it.
//
// #212 §3 blamed lost worktree provenance on notes staying local. They do not —
// the gate pushes them. The real mechanism is worse and quieter: a note SURVIVES
// gc while the commit it annotates does not. Delete the branch (which
// `gh pr merge --delete-branch` does by default, and which removing a worktree
// does too) and the attested commit becomes unreachable; the next gc prunes the
// object and leaves the note dangling over nothing.
//
// Reattest then fails in the most unhelpful way available: NotedCommits still
// lists the SHA, TreeSHA on it errors, and the candidate is skipped silently —
// so the squash commit reports "no warden note" and looks like it was never
// gated, rather than like something that was gated and then collected.
//
// An anchor ref costs one loose ref per attested commit and makes the object
// permanently reachable, so the evidence outlives the branch that carried it.
// Best-effort by the caller: failing a push over a durability hint would be a
// worse trade than the gap it prevents.
func (r *Repo) AnchorAttested(sha string) error {
	_, err := r.run("update-ref", AnchorRefPrefix+sha, sha)
	return err
}

// PushNotes publishes refs/notes/warden to remote so provenance travels with a
// shared branch (§9). The anchors of commits ride along: a remote that keeps the
// note but prunes the commit has the same dangling-note problem locally cured
// above. An anchor sends its commit with all its files, so only the commits
// this publication is about are sent, and never every anchor in the clone.
func (r *Repo) PushNotes(remote string, commits ...string) error {
	// --no-verify for the same reason as Push: a notes push would otherwise
	// re-trigger the pre-push hook.
	_, err := r.run("push", "--no-verify", remote, NotesRef+":"+NotesRef)
	if err != nil {
		err = r.reconcileNotes(remote, err)
	}
	if err == nil {
		r.pushAnchors(remote, commits)
	}
	return err
}

// reconcileNotes publishes the notes after a rejected push.
func (r *Repo) reconcileNotes(remote string, err error) error {
	// A rejected notes push is usually non-fast-forward: something else wrote the
	// ref since this clone last fetched it. That was rare while a developer's
	// machine was the only writer. It is routine now that CI attests merge
	// commits too (#186) — and the losing side's note stayed local forever, so
	// the commit verified on one laptop and read as an ungated bypass everywhere
	// else.
	//
	// Notes are per-object, so the overwhelmingly common case — this machine
	// noted its commit, CI noted a different one — is a clean union with nothing
	// to resolve. Reconcile and retry once.
	return r.mergeAndRetryNotes(remote, err)
}

// mergeAndRetryNotes reconciles a rejected notes push with the remote ref and
// pushes again.
//
// pushErr — the ORIGINAL rejection — is carried into every error returned here,
// because the recovery's own symptom is rarely the useful half of the story.
func (r *Repo) mergeAndRetryNotes(remote string, pushErr error) error {
	// A ref of its own: another gate in this clone may be reconciling too.
	incoming, err := scratchNotesRef()
	if err != nil {
		return err
	}
	if _, err := r.run("fetch", "--force", remote, NotesRef+":"+incoming); err != nil {
		return fmt.Errorf("git: notes push rejected (%v), and the remote ref could not be fetched to reconcile: %w", pushErr, err)
	}
	defer func() { _, _ = r.run("update-ref", "-d", incoming) }()

	var yielded []NoteConflict
	if err := r.updateNotes(NotesRef, func(scratch string) (err error) {
		yielded, err = r.mergeNotes(scratch, incoming)
		return err
	}); err != nil {
		return fmt.Errorf("git: notes push rejected (%v), and the notes could not be merged with the remote's — "+
			"resolve refs/notes/warden by hand: %w", pushErr, err)
	}
	// Told also when the push fails: this clone's note is replaced by then.
	for _, c := range yielded {
		if r.Yielded != nil {
			r.Yielded(c)
		}
	}
	if _, err := r.run("push", "--no-verify", remote, NotesRef+":"+NotesRef); err != nil {
		return fmt.Errorf("git: notes push still rejected after reconciling with the remote: %w", err)
	}
	return nil
}

// NoteConflict is a commit with one note in this clone and another at the
// remote, both newer than what the two last had in common.
type NoteConflict struct {
	Commit             string
	OursID, TheirsID   string // the note objects
	OursRec, TheirsRec *domain.RunRecord
}

// mergeNotes merges the notes of incoming into those of ours, a ref that only
// this call uses.
//
// Two different attestations of the same commit are a conflict and an error.
// Resolving that would mean silently discarding one side's record of a run that
// actually happened, which is not a decision a git hook should make on
// someone's behalf. The one exception is a note of ours that Yields gives up: a
// re-attestation, where the remote's note is a proof. A replaced note stays in
// the history of the notes.
func (r *Repo) mergeNotes(ours, incoming string) (yielded []NoteConflict, err error) {
	conflicts, err := r.noteConflicts(ours, incoming)
	if err != nil {
		return nil, err
	}
	for _, c := range conflicts {
		if r.Yields == nil || !r.Yields(c) {
			return nil, fmt.Errorf("the remote holds a different note for %s, a commit this run also attested", c.Commit)
		}
	}
	for _, c := range conflicts {
		if _, err := r.run("notes", "--ref="+ours, "add", "-f", "-C", c.TheirsID, c.Commit); err != nil {
			return nil, err
		}
	}
	if _, err := r.run("notes", "--ref="+ours, "merge", incoming); err != nil {
		// A failed notes merge can leave a partial worktree state that breaks
		// the next attempt: clear it, if it is this one's and not one that
		// somebody is resolving by hand.
		if of, _ := r.run("symbolic-ref", "-q", "NOTES_MERGE_REF"); of == ours {
			_, _ = r.run("notes", "--ref="+ours, "merge", "--abort")
		}
		return nil, err
	}
	return conflicts, nil
}

// noteConflicts are the commits both sides noted differently since they last
// agreed. A note that cannot be read is an error: then nobody can judge it.
func (r *Repo) noteConflicts(oursRef, incoming string) ([]NoteConflict, error) {
	was := map[string]string{}
	base, err := r.run("merge-base", oursRef, incoming)
	switch {
	case err == nil:
		if was, err = r.noteIDs(base); err != nil {
			return nil, err
		}
	case !exitedWithOne(err): // 1 is git's word for no common ancestor
		return nil, err
	}
	ours, err := r.noteIDs(oursRef)
	if err != nil {
		return nil, err
	}
	theirs, err := r.noteIDs(incoming)
	if err != nil {
		return nil, err
	}
	var out []NoteConflict
	for commit, id := range ours {
		other := theirs[commit]
		if other == "" || other == id || was[commit] == id || was[commit] == other {
			continue // git merges these itself, or reports them
		}
		mine, mineID, err := r.readNoteIn(oursRef, commit)
		if err != nil {
			return nil, err
		}
		their, theirID, err := r.readNoteIn(incoming, commit)
		if err != nil {
			return nil, err
		}
		if mine == nil || their == nil || mineID != id || theirID != other {
			return nil, fmt.Errorf("the notes of %s cannot be read as they are listed", commit)
		}
		out = append(out, NoteConflict{Commit: commit, OursID: id, TheirsID: other, OursRec: mine.Record, TheirsRec: their.Record})
	}
	return out, nil
}

// noteListLimit bounds the list of a notes commit, which can be the remote's.
// It is enough for about half a million notes.
const noteListLimit = 64 << 20

// noteIDs maps each commit noted in the notes commit at to its note's id.
func (r *Repo) noteIDs(at string) (map[string]string, error) {
	out, err := r.runAtMost(noteListLimit, "ls-tree", "-r", at)
	if err != nil {
		return nil, err
	}
	ids := map[string]string{}
	for _, line := range splitLines(out) {
		// "<mode> blob <id>\t<commit, as ab/cdef… or abcdef…>"
		meta, path, ok := strings.Cut(line, "\t")
		if f := strings.Fields(meta); ok && len(f) == 3 {
			ids[strings.ReplaceAll(path, "/", "")] = f[2]
		}
	}
	return ids, nil
}

// FetchNotes retrieves refs/notes/warden from remote, letting doctor verify
// provenance written by other machines (§9).
func (r *Repo) FetchNotes(remote string) error {
	_, err := r.run("fetch", remote, NotesRef+":"+NotesRef)
	return err
}

// RemoteNotes is how a remote's notes stand to this clone's.
type RemoteNotes int

const (
	// NotesNothingNew: FetchNotes would bring nothing.
	NotesNothingNew RemoteNotes = iota
	// NotesBehind: FetchNotes would bring notes this clone does not have.
	NotesBehind
	// NotesDiverged: each has notes the other lacks, so FetchNotes is refused
	// and this clone's stay.
	NotesDiverged
)

// RemoteNotes asks remote how its notes stand to this clone's, and writes
// nothing into the clone: a commit of theirs that is not held here is fetched
// into a directory of its own, which is removed again. A remote that cannot be
// asked is an error.
func (r *Repo) RemoteNotes(ctx context.Context, remote string) (RemoteNotes, error) {
	url := r.RemoteURL(remote)
	if url == "" {
		return NotesNothingNew, nil
	}
	refs, err := r.LsRemote(ctx, url, NotesRef)
	if err != nil {
		return NotesNothingNew, redactErr(err, url)
	}
	theirs := refs[NotesRef]
	if theirs == "" {
		return NotesNothingNew, nil
	}
	ours, err := r.run("rev-parse", "--verify", "-q", NotesRef)
	if err != nil {
		return NotesBehind, nil
	}
	var env []string
	if _, err := r.run("cat-file", "-e", theirs+"^{commit}"); err != nil {
		objects, err := r.run("rev-parse", "--path-format=absolute", "--git-path", "objects")
		if err != nil {
			return NotesNothingNew, err
		}
		aside, err := os.MkdirTemp("", "warden-notes-*")
		if err != nil {
			return NotesNothingNew, err
		}
		defer func() { _ = os.RemoveAll(aside) }()
		env = []string{"GIT_OBJECT_DIRECTORY=" + aside, "GIT_ALTERNATE_OBJECT_DIRECTORIES=" + objects}
		// An empty refmap: no configured refspec moves a ref of this clone.
		if err := r.runEnv(env, "-c", "gc.auto=0", "-c", "maintenance.auto=false",
			"fetch", "-q", "--no-tags", "--no-write-fetch-head", "--refmap=", url, NotesRef); err != nil {
			return NotesNothingNew, redactErr(err, url)
		}
	}
	ancestor := func(a, b string) bool {
		return r.runEnv(env, "merge-base", "--is-ancestor", a, b) == nil
	}
	switch {
	case ancestor(theirs, ours):
		return NotesNothingNew, nil
	case ancestor(ours, theirs):
		return NotesBehind, nil
	}
	return NotesDiverged, nil
}

// runEnv is run with env added to git's environment.
func (r *Repo) runEnv(env []string, args ...string) error {
	cmd := gitCmd(r.Dir, args...)
	cmd.Env = append(cmd.Env, env...)
	_, err := runCmd(cmd, args)
	return err
}

// IsShallow reports whether history was cut off in this clone.
func (r *Repo) IsShallow() bool {
	out, err := r.run("rev-parse", "--is-shallow-repository")
	return err == nil && out == "true"
}

// CommitsSince returns the SHAs reachable from ref back to (but excluding)
// adoptionSHA, newest first. This scopes doctor's audit to commits made after
// Warden was adopted, so pre-adoption history isn't flagged as unverified (§9).
//
// domain.AdoptionRoot is the adoption point of a repository that adopted before
// its first commit: nothing predates it, so every commit reachable from ref is
// returned, the root included.
func (r *Repo) CommitsSince(ref, adoptionSHA string) ([]string, error) {
	spec := adoptionSHA + ".." + ref
	if adoptionSHA == domain.AdoptionRoot {
		spec = ref
	}
	out, err := r.run("rev-list", spec, "--")
	if err != nil {
		return nil, err
	}
	return splitLines(out), nil
}

// IndexTree returns the tree of what is staged.
func (r *Repo) IndexTree() (string, error) {
	out, err := r.runStaged("write-tree")
	return strings.TrimSpace(out), err
}

// TreeSHA returns a commit's tree object SHA — its content fingerprint,
// independent of history or commit metadata. Two commits with the same TreeSHA
// have byte-identical working trees, which is what lets a squash-merge commit be
// re-attested from the already-validated commit it reproduces.
//
// The commit is read hash-verified (warden#456), and its tree named from its
// own bytes: a tree-keyed proof is lent on this answer.
func (r *Repo) TreeSHA(commit string) (string, error) {
	o, err := r.openObjects()
	if err != nil {
		return "", err
	}
	defer func() { _ = o.Close() }()
	tree, _, err := r.commitOf(o, commit)
	return tree, err
}

// FileAtRef returns the bytes of the repo-relative path as committed at ref.
// found is false when ref carries no such file (git show exits non-zero), which
// callers treat as "no committed policy there" rather than an error — a bad ref
// surfaces earlier, where the range is resolved. path uses forward slashes,
// matching git's object namespace. This reads committed bytes at a trusted ref
// (a range gate's base), never the working tree it is checking.
func (r *Repo) FileAtRef(ref, path string) (data []byte, found bool, err error) {
	// Read hash-verified, commit, trees and blob (warden#456): trust decisions
	// read configuration here (a base's tree_safe and commit_scoped lists, a
	// range gate's policy), and git does not check the objects behind
	// `show ref:path`. A ref that does not resolve, or names no commit, and a
	// path that is not there are "not found", as before; bytes that do not
	// hash to their id are an error, never "no committed policy".
	o, err := r.openObjects()
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = o.Close() }()
	oid, err := r.resolveObject(ref)
	if err != nil || oid == "" {
		return nil, false, nil
	}
	_, content, err := o.peelCommit(oid)
	var mismatch *HashMismatchError
	switch {
	case errors.As(err, &mismatch):
		return nil, false, err
	case err != nil:
		return nil, false, nil // missing, or not a commit: nothing committed there
	}
	tree, _, err := commitHeaders(content)
	if err != nil {
		return nil, false, err
	}
	return r.fileInTree(o, tree, path)
}

// fileInTree walks tree to path, every object read verified.
func (r *Repo) fileInTree(o *objectReader, tree, path string) (data []byte, found bool, err error) {
	parts := strings.Split(path, "/")
	for i, part := range parts {
		if part == "" || part == "." || part == ".." {
			return nil, false, nil
		}
		typ, content, err := o.read(tree)
		if errors.Is(err, errObjectMissing) {
			return nil, false, nil
		}
		if err != nil {
			return nil, false, err
		}
		if typ != "tree" {
			return nil, false, fmt.Errorf("git: %s is a %s, not a tree", tree, typ)
		}
		entries, err := treeEntries(o.format, content)
		if err != nil {
			return nil, false, err
		}
		var entry *treeEntry
		for j := range entries {
			if entries[j].name == part {
				entry = &entries[j]
				break
			}
		}
		switch {
		case entry == nil:
			return nil, false, nil
		case i < len(parts)-1:
			if !entryIsTree(entry.mode) {
				return nil, false, nil
			}
			tree = entry.oid
		case !entryIsFile(entry.mode):
			return nil, false, fmt.Errorf("git: %s is not a file", path)
		default:
			typ, data, err := o.read(entry.oid)
			if errors.Is(err, errObjectMissing) {
				return nil, false, nil
			}
			if err != nil {
				return nil, false, err
			}
			if typ != "blob" {
				return nil, false, fmt.Errorf("git: %s is a %s, not a file", path, typ)
			}
			return data, true, nil
		}
	}
	return nil, false, nil
}

// NotedCommits returns the commits that carry a refs/notes/warden record — the
// search space a re-attestation draws its already-validated source from. The
// notes trees are read hash-verified (#460), in git's order.
func (r *Repo) NotedCommits() ([]string, error) {
	o, err := r.openObjects()
	if err != nil {
		return nil, err
	}
	defer func() { _ = o.Close() }()
	tree, found, err := r.notesTree(o)
	if err != nil || !found {
		return nil, err
	}
	var commits []string
	var walk func(tree, prefix string) error
	walk = func(tree, prefix string) error {
		entries, err := o.tree(tree)
		if err != nil {
			return err
		}
		for _, e := range entries {
			path := prefix + e.name
			switch {
			case entryIsTree(e.mode) && len(e.name) == 2 && isHex(e.name):
				if err := walk(e.oid, path); err != nil {
					return err
				}
			case entryIsFile(e.mode) && IsObjectID(path):
				commits = append(commits, path)
			}
		}
		return nil
	}
	return commits, walk(tree, "")
}

// EarliestNotedAncestor returns the oldest commit reachable from ref that
// carries a warden note, and its parent — the point at which the gate demonstrably
// began operating on this branch.
//
// It exists because the recorded adoption point lives in .git/warden/adoption:
// local, untracked, per-clone state. That is fine for `warden doctor` on the
// machine that ran `warden init`, and useless for evidence, which has to be
// reproducible by someone who just cloned the repository — an auditor, CI, a
// colleague. refs/notes/warden IS shared, so the first noted commit is the same
// answer everywhere, derived from the same data the notes themselves are.
//
// The parent is returned as the adoption point because CommitsSince is
// exclusive of its base: adopting AT the first noted commit would leave that
// commit out of its own evidence. A noted root commit has no parent, so the
// answer there is domain.AdoptionRoot — the same point `warden init` records
// in a repository that has no commit yet, so the clone that adopted and a
// clone that derives agree on the range.
func (r *Repo) EarliestNotedAncestor(ref string) (string, error) {
	noted, err := r.NotedCommits()
	if err != nil {
		return "", err
	}
	if len(noted) == 0 {
		return "", nil
	}
	inHistory := make(map[string]bool, len(noted))
	for _, sha := range noted {
		inHistory[sha] = true
	}

	// Walk the branch oldest-first and take the first one that is noted, so the
	// answer is a commit on THIS branch rather than any noted commit anywhere
	// in the repository.
	out, err := r.run("rev-list", "--reverse", ref)
	if err != nil {
		return "", err
	}
	for _, sha := range splitLines(out) {
		if !inHistory[sha] {
			continue
		}
		// Its parent, so the first gated commit is inside the window. A root
		// commit has none. Returning the root itself — as this did — put the
		// one commit the gate demonstrably ran on OUTSIDE the window, because
		// the base of a range is excluded from it.
		parent, perr := r.run("rev-parse", "--verify", "--quiet", sha+"^")
		if perr != nil || parent == "" {
			return domain.AdoptionRoot, nil
		}
		return parent, nil
	}
	return "", nil
}

// CommitsInRange returns the SHAs reachable from head back to (but excluding)
// base — the `base..head` set, newest first — for an arbitrary two-endpoint
// range gate (`warden verify --range`). When skipMerges is set, merge commits
// are omitted: a true merge introduces no tree change warden authored and its
// parents are each gated on their own, so requiring a note on the merge itself
// would false-positive.
func (r *Repo) CommitsInRange(base, head string, skipMerges bool) ([]string, error) {
	args := []string{"rev-list"}
	if skipMerges {
		args = append(args, "--no-merges")
	}
	args = append(args, base+".."+head)
	out, err := r.run(args...)
	if err != nil {
		return nil, err
	}
	return splitLines(out), nil
}

// CommitMeta returns the author, ISO-8601 commit date, and subject line for a
// commit, formatted for human-readable doctor output. A NUL separator keeps
// the fields unambiguous even when a value contains other whitespace.
func (r *Repo) CommitMeta(sha string) (author, date, subject string, err error) {
	out, err := r.run("show", "-s", "--format=%an%x00%cI%x00%s", sha)
	if err != nil {
		return "", "", "", err
	}
	parts := strings.Split(out, "\x00")
	if len(parts) != 3 {
		return "", "", "", fmt.Errorf("git: unexpected commit meta for %s: %q", sha, out)
	}
	return parts[0], parts[1], parts[2], nil
}

// PushAnchor puts ONE commit's anchor ref on the remote, and reports whether
// it worked.
//
// pushAnchors below is the best-effort, deliberately silent version: it
// is a durability hint and nothing depends on it. Publishing a commit status
// does depend on it — GitHub refuses a status for a SHA it has never seen with
// "No commit found for SHA" — so that path needs a push it can check, for the
// single commit it cares about, whether or not the notes push happened to run.
func (r *Repo) PushAnchor(remote, sha string) error {
	if err := r.AnchorAttested(sha); err != nil {
		return err
	}
	_, err := r.run("push", "--no-verify", remote, AnchorRefPrefix+sha+":"+AnchorRefPrefix+sha)
	return err
}

// pushAnchors publishes the anchor refs, so the remote keeps the attested
// commits reachable too. Wholly best-effort and deliberately silent: anchors are
// a durability hint, and a repository that refuses refs/warden/* still gets
// working provenance — it just loses the ability to reattest after its own gc.
func (r *Repo) pushAnchors(remote string, commits []string) {
	args := []string{"push", "--no-verify", remote}
	for _, sha := range commits {
		if ref := AnchorRefPrefix + sha; sha != "" && r.hasRef(ref) {
			args = append(args, ref+":"+ref)
		}
	}
	if len(args) > 3 {
		_, _ = r.run(args...)
	}
}

func (r *Repo) hasRef(ref string) bool {
	_, err := r.run("rev-parse", "--quiet", "--verify", ref)
	return err == nil
}

// CommitSignature reports the OpenPGP/SSH signature on a commit object itself —
// not on warden's note. It exists so a caller can tell a commit the FORGE
// created (GitHub signs squash merges, web edits and bot commits with its own
// web-flow key) from one a developer made without the gate.
//
// Three values, and the third is the one that matters. `git` reports
// verification status in %G?: `G` good, `U` good-but-untrusted-owner, `B` bad,
// `E` cannot be checked, `N` none. `E` is the common case in CI, where the
// signer's public key is simply not in the runner's keyring — and it is NOT a
// verification. Returning `good` only for G/U keeps the caller from mistaking
// "there is a signature claiming to be GitHub's" for "GitHub signed this": the
// key id in a signature packet is attacker-supplied text until a key verifies
// it.
//
// The asymmetry between the two identifiers is the whole security story, and it
// is git's, not warden's. Measured: for a commit whose signing key is absent
// from the keyring, git reports %G?=E, %GF EMPTY — it cannot name a key that
// validated nothing — and %GK STILL POPULATED, because the key id is a field
// inside the signature packet, put there by whoever produced it.
//
// So a caller matching on identity must use the fingerprint and never the
// 64-bit key id. The blanking below is belt-and-braces over git already
// returning "", kept because it makes the guarantee local to this function
// rather than a property of git's format strings that a later edit could
// silently rely on.
func (r *Repo) CommitSignature(sha string) (keyID, fingerprint string, good bool, err error) {
	out, err := r.run("show", "-s", "--format=%G?%x00%GK%x00%GF", sha)
	if err != nil {
		return "", "", false, err
	}
	parts := strings.Split(out, "\x00")
	if len(parts) != 3 {
		return "", "", false, fmt.Errorf("git: unexpected signature fields for %s: %q", sha, out)
	}
	status := strings.TrimSpace(parts[0])
	keyID = strings.TrimSpace(parts[1])
	fingerprint = strings.TrimSpace(parts[2])
	// G: good. U: good signature, key's owner-trust is unset — which says
	// something about the local keyring's opinion of the owner, not about the
	// cryptography, and warden pins an exact fingerprint anyway.
	good = status == "G" || status == "U"
	if !good {
		fingerprint = "" // never hand back an unvalidated identity
	}
	return keyID, fingerprint, good, nil
}

// ReadNoteObject returns the run record stored in the note object oid, read
// from the object store alone: no notes ref is consulted (kiln#239). oid must
// be a full object id of this repository's object format, not a revision, and
// must name a blob; replace refs are ignored.
//
// The object is read once, and its bytes must hash to oid. git does not
// verify a loose object on read: a process that can write .git/objects can
// put another object's file under oid's path, and git then serves that
// object's bytes as oid's. Without the check, warden would judge one note
// while reporting another as the one it proved. One read also leaves no
// window between learning the object's type and reading its content.
func (r *Repo) ReadNoteObject(oid string) (*NoteObject, error) {
	if !IsObjectID(oid) {
		return nil, fmt.Errorf("git: note object %q is not a full object id", oid)
	}
	format, err := r.ObjectFormat()
	if err != nil {
		return nil, err
	}
	if len(oid) != hashHexLen(format) {
		return nil, fmt.Errorf("git: note object %s is not a %s object id, the format of this repository", oid, format)
	}
	// cat-file blob refuses anything that is not a blob: one read is the
	// type check and the content together.
	out, err := runCmd(objectsCmd(r.Dir, "cat-file", "blob", oid), []string{"cat-file", "blob", oid})
	if err != nil {
		return nil, fmt.Errorf("git: note object %s cannot be read as a note (a blob): %w", oid, err)
	}
	content := []byte(out)
	hashed := blobID(format, content)
	if hashed != oid {
		return nil, fmt.Errorf("git: note object %s does not hash to its id: the object store holds the bytes of blob %s under it, so it is refused", oid, hashed)
	}
	rec, err := r.decodeNote(content)
	if err != nil {
		return nil, fmt.Errorf("git: note object %s is not a run record: %w", oid, err)
	}
	return &NoteObject{Record: rec, HashedID: hashed}, nil
}

// NoteObject is a note object as ReadNoteObject read it.
type NoteObject struct {
	Record *domain.RunRecord
	// HashedID is the blob id recomputed from the bytes read. It is what
	// lets a verdict say the object was hash-verified: a caller compares it
	// with the id it asked for, so only a read that hashed can make the claim.
	HashedID string
}

// ObjectFormat is the repository's object format: "sha1" or "sha256".
func (r *Repo) ObjectFormat() (string, error) {
	format, err := r.run("rev-parse", "--show-object-format")
	if err != nil {
		return "", fmt.Errorf("git: object format: %w", err)
	}
	if hashHexLen(format) == 0 {
		return "", fmt.Errorf("git: unknown object format %q", format)
	}
	return format, nil
}

// hashHexLen is the length of a full object id in format, or 0 for a format
// warden does not know.
func hashHexLen(format string) int {
	switch format {
	case "sha1":
		return 40
	case "sha256":
		return 64
	}
	return 0
}

// blobID is git's object id of a blob holding content, in format.
func blobID(format string, content []byte) string {
	return objectID(format, "blob", content)
}

// objectID is git's object id of an object of type typ holding content, in
// format: the hash of "<type> <length>\x00" followed by the content.
func objectID(format, typ string, content []byte) string {
	var h hash.Hash
	if format == "sha256" {
		h = sha256.New()
	} else {
		// A sha1 repository's object ids are SHA-1: verifying one needs
		// SHA-1, and nothing stronger can stand in. Substituting another
		// object under an existing id takes a second preimage.
		// nox:ignore CRYPTO-001 -- git's sha1 object format dictates the hash; checked, not chosen
		h = sha1.New() //nolint:gosec // git's object id, not a security primitive chosen here
	}
	// hash.Hash.Write never returns an error.
	_, _ = fmt.Fprintf(h, "%s %d\x00", typ, len(content))
	_, _ = h.Write(content)
	return hex.EncodeToString(h.Sum(nil))
}

// IsObjectID reports whether s is a full SHA-1 or SHA-256 object id in
// lowercase hex, which git reads as that object and nothing else.
func IsObjectID(s string) bool {
	if len(s) != 40 && len(s) != 64 {
		return false
	}
	for _, c := range s {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}
