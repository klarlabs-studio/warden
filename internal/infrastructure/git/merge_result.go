package git

import (
	"fmt"
	"strings"
)

// MergeRefPrefix holds the merge results a gate attested (ADR 0012): one ref
// per commit, refs/warden/merge/<sha>. A merge result is on no branch, so
// without it a verifier could not fetch the commit the note sits on, and a
// local gc would collect it. The ref carries no trust: anyone who can push
// may write one, and a verifier trusts only a signed note it checks itself.
const MergeRefPrefix = "refs/warden/merge/"

// MergeResult builds the commit a forge's "update branch" makes when it
// merges base into head: the tree git's merge of the two produces, and the
// parents [head, base] in that order. Nothing moves: no branch, no index and
// no working tree. conflict is true, with no commit, when the merge does not
// resolve cleanly; histories that share nothing are an error.
func (r *Repo) MergeResult(head, base, message string) (sha string, conflict bool, err error) {
	if err := refuseOption(head, base); err != nil {
		return "", false, err
	}
	tree, err := r.run("merge-tree", "--write-tree", "--no-messages", head, base)
	switch {
	case exitedWithOne(err):
		return "", true, nil
	case err != nil:
		return "", false, err
	}
	// The first line is the tree; anything after it would describe conflicts,
	// and a clean merge has none.
	tree, _, _ = strings.Cut(tree, "\n")
	// --no-gpg-sign: the commit is attested by warden's note, and a signing
	// setup that needs a touch or a passphrase must not stall the gate.
	sha, err = r.run("commit-tree", "--no-gpg-sign", "-p", head, "-p", base, "-m", message, tree)
	if err != nil {
		return "", false, err
	}
	return sha, false, nil
}

// CheckRemoteBranch reports whether remote/branch names a remote-tracking
// branch, refs/remotes/<remote>/<branch>, as git itself would accept it
// (git check-ref-format). It reads no repository.
func CheckRemoteBranch(remote, branch string) error {
	if remote == "" || branch == "" || strings.Contains(remote, "/") {
		return fmt.Errorf("%q / %q is not a remote and a branch", remote, branch)
	}
	ref := "refs/remotes/" + remote + "/" + branch
	if out, err := gitCmd("", "check-ref-format", ref).CombinedOutput(); err != nil {
		return fmt.Errorf("%s/%s is not a branch name git accepts: %v %s", remote, branch, err, strings.TrimSpace(string(out)))
	}
	return nil
}

// ParentsOf returns commit's parents in order: none for a root commit, two
// for a merge, the first parent first.
func (r *Repo) ParentsOf(commit string) ([]string, error) {
	if err := refuseOption(commit); err != nil {
		return nil, err
	}
	// Read hash-verified, parents from the commit's own bytes (warden#456):
	// the equivalent key lends a proof on "same parents", and rev-list may
	// answer from a commit-graph file without reading the commit at all.
	o, err := r.openObjects()
	if err != nil {
		return nil, err
	}
	defer func() { _ = o.Close() }()
	_, parents, err := r.commitOf(o, commit)
	if err != nil {
		return nil, fmt.Errorf("git: no commit %s: %w", commit, err)
	}
	return parents, nil
}

// IsAncestor reports whether a is an ancestor of b (a commit is its own). A
// commit git cannot find is an error, never a "no".
func (r *Repo) IsAncestor(a, b string) (bool, error) {
	if err := refuseOption(a, b); err != nil {
		return false, err
	}
	_, err := r.run("merge-base", "--is-ancestor", a, b)
	switch {
	case err == nil:
		return true, nil
	case exitedWithOne(err):
		return false, nil
	default:
		return false, err
	}
}

// FetchBranch updates <remote>/<branch> from the remote, so a merge result is
// built against the base the remote has now, not the one this clone last saw.
func (r *Repo) FetchBranch(remote, branch string) error {
	if err := refuseOption(remote, branch); err != nil {
		return err
	}
	_, err := r.run("fetch", "--quiet", remote, "+refs/heads/"+branch+":refs/remotes/"+remote+"/"+branch)
	return err
}

// PushMergeRef records sha under MergeRefPrefix and pushes that ref to
// remote. Unlike the anchors that ride along with the notes, its failure is
// reported: a merge result a verifier cannot fetch is a proof nobody can use.
func (r *Repo) PushMergeRef(remote, sha string) error {
	if err := refuseOption(remote, sha); err != nil {
		return err
	}
	ref := MergeRefPrefix + sha
	if _, err := r.run("update-ref", ref, sha); err != nil {
		return err
	}
	_, err := r.run("push", "--no-verify", "--quiet", remote, ref+":"+ref)
	return err
}

// FetchMergeRefs fetches the merge results the remote holds, so a verifier's
// clone has the commits their notes sit on. The refspec is not forced: a
// merge ref names its own commit and never moves.
func (r *Repo) FetchMergeRefs(remote string) error {
	if err := refuseOption(remote); err != nil {
		return err
	}
	_, err := r.run("fetch", "--quiet", remote, MergeRefPrefix+"*:"+MergeRefPrefix+"*")
	return err
}

// refuseOption rejects an argument git would read as an option.
func refuseOption(args ...string) error {
	for _, a := range args {
		if a == "" || strings.HasPrefix(a, "-") {
			return fmt.Errorf("git: invalid argument %q", a)
		}
	}
	return nil
}
