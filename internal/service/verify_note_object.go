package service

import (
	"fmt"

	"go.klarlabs.de/warden/internal/domain"
	"go.klarlabs.de/warden/internal/infrastructure/git"
)

// judgedNote is the note object a candidate's proof is judged by, and the
// one a verdict names (proven_note). Pinned (kiln#239), it is the object the
// caller named, read from the object store and never from what
// refs/notes/warden names: a caller that reads the ref before and after a
// verify, and lends the object it read, can rely on every check having been
// made on that object, even if the ref moved in between. Unpinned (#442), it
// is the blob the ref held for the candidate when warden read it, so the
// verdict says which object it judged rather than leaving the caller to
// infer it from a second read.
type judgedNote struct {
	oid string
	rec *domain.RunRecord
	// hashedID is the blob id recomputed from the bytes read (kiln#239).
	hashedID string
}

// hashVerified says the object judged is the one named: its bytes were
// hashed and hash to oid.
func (pin *judgedNote) hashVerified() bool {
	return pin != nil && pin.hashedID != "" && pin.hashedID == pin.oid
}

// readPinned reads the note object oid. An object that is not a readable run
// record is an error: the caller named one object, and it cannot be judged.
func (s *Service) readPinned(oid string) (*judgedNote, error) {
	obj, err := s.repo.ReadNoteObject(oid)
	if err != nil {
		return nil, err
	}
	return &judgedNote{oid: oid, rec: obj.Record, hashedID: obj.HashedID}, nil
}

// pinnedStart begins a verify of commitish whose proof may only come from
// the pinned object. The commit's own note never answers: the caller asked
// whether that object stands for the commit, and the answer must be the
// object's. It is read for one thing only: a signature on it that does not
// verify is evidence of tampering, and refuses here as it does unpinned. No
// note of a candidate is read from the ref, and no notes are fetched.
func (s *Service) pinnedStart(commitish, oid string) (VerifyResult, *judgedNote, error) {
	sha, err := s.repo.ResolveSHA(commitish)
	if err != nil {
		return VerifyResult{}, nil, fmt.Errorf("resolve %q: %w", commitish, err)
	}
	res := VerifyResult{SHA: sha}
	own, err := s.repo.ReadNote(sha)
	if err != nil {
		return res, nil, err
	}
	if own != nil && own.Signed() && !own.VerifySignature() {
		res.TreeRefusal = ownNoteTampered
	}
	pin, err := s.readPinned(oid)
	if err != nil {
		return res, nil, err
	}
	return res, pin, nil
}

// ownNoteTampered refuses a lent proof whatever its source.
const ownNoteTampered = "the commit's own note carries a signature that does not verify"

// candidates lists the one commit the pinned object can be lent from: the
// commit its record names, when that commit is another commit with tree. A
// record of no such commit refuses as a candidate, so the refusal is reported
// with the commit it names.
func (pin *judgedNote) candidates(s *Service, target, tree string) (commits []string, refused []TreeCandidate) {
	p := pin.rec.CommitSHA
	refuse := func(reason string) ([]string, []TreeCandidate) {
		return nil, []TreeCandidate{{Commit: p, Refusals: []string{"note object " + shortSHA(pin.oid) + " " + reason}}}
	}
	switch {
	case p == "":
		return refuse("names no commit")
	case !git.IsObjectID(p):
		// Read from the blob, it would otherwise be resolved as a revision
		// (HEAD^, main) and mean whatever that name is at verify time.
		return refuse(fmt.Sprintf("names commit %q, which is not a full object id", p))
	case p == target:
		return refuse("attests the commit itself: verify it under the commit key")
	}
	// A full id may still name a tag that peels to a commit: the record must
	// name the commit itself.
	if peeled, err := s.repo.ResolveSHA(p + "^{commit}"); err != nil || peeled != p {
		return refuse("attests " + shortSHA(p) + ", which is not a commit in this repository")
	}
	trees, err := s.repo.TreesOf([]string{p})
	switch {
	case err != nil || trees[p] == "":
		return refuse("attests " + shortSHA(p) + ", which is not a commit in this repository")
	case trees[p] != tree:
		return refuse("attests " + shortSHA(p) + ", a commit with another tree")
	}
	return []string{p}, nil
}

// lend marks res as validated by judged, the note of commit p, under key,
// and names the note object judged.
func lend(res *VerifyResult, judged *judgedNote, p string, key domain.ProofKey) {
	rec := judged.rec
	res.Validated, res.Trusted = true, true
	res.Record = rec
	res.Signed, res.SignatureValid, res.Signer = true, true, rec.SignerFingerprint()
	res.CarriedTrust, res.External, res.ExternalRefused, res.Affected, res.ScopeRefused = false, false, false, false, false
	res.NotRechecked, res.RecheckWhy, res.RecheckRefused = nil, nil, false
	res.ProofKey, res.ProvenCommit = key, p
	res.ProvenNote = judged.oid
	res.ProvenNoteHashVerified = judged.hashVerified()
}
