package git

import (
	"errors"
	"fmt"
	"os/exec"
	"strings"
)

// exitedWithOne reports whether err is git exiting with code 1: the "not
// found" of `rev-parse --verify --quiet`, `merge-base --is-ancestor` and the
// like, as against a failure.
func exitedWithOne(err error) bool {
	var exit *exec.ExitError
	return errors.As(err, &exit) && exit.ExitCode() == 1
}

// CommitAt resolves rev to a commit. It tells "there is no such commit"
// (found false, nil error) apart from git failing (an error), so a caller
// that falls through on a missing ref does not also fall through on a broken
// repository, a corrupt object or a git it cannot run.
//
// The ref is resolved without reading any object, and the commit it names is
// read hash-verified (warden#456), through any annotated tags: a trusted
// base is anchored here. A rev that does not resolve, or names no commit, is
// not found; bytes that do not hash to their id are an error.
func (r *Repo) CommitAt(rev string) (sha string, found bool, err error) {
	oid, err := r.resolveObject(rev)
	switch {
	case exitedWithOne(err) || (err == nil && oid == ""):
		return "", false, nil
	case err != nil:
		return "", false, err
	}
	o, err := r.openObjects()
	if err != nil {
		return "", false, err
	}
	defer func() { _ = o.Close() }()
	sha, _, err = o.peelCommit(oid)
	var mismatch *HashMismatchError
	switch {
	case errors.As(err, &mismatch):
		return "", false, err
	case err != nil:
		return "", false, nil
	}
	return sha, true, nil
}

func commitAt(run func(...string) (string, error), rev string) (sha string, found bool, err error) {
	out, err := run("rev-parse", "--verify", "--quiet", rev+"^{commit}")
	switch {
	case err == nil:
		return out, true, nil
	case exitedWithOne(err):
		return "", false, nil
	default:
		return "", false, err
	}
}

// MainlineFork is where commit's history meets mainline's first-parent
// line: the newest commit on that line that commit contains. It is commit
// itself when commit is on the line, and never a commit that reached the
// line only through a merge's second parent: such a commit's own ancestors
// are the merged branch, not the line. found is false when commit contains
// no commit of the line; any git failure is an error.
//
// The walk runs over verified objects only (warden#456): both histories are
// read hash-verified into a private repository, and git walks that. The fork
// decides which configuration is the trusted base's, and git does not check
// the commits a rev-list walks.
func (r *Repo) MainlineFork(commit, mainline string) (fork string, found bool, err error) {
	err = r.inVerifiedView(func(v *verifiedView) error {
		fork, found, err = mainlineForkIn(v, commit, mainline)
		return err
	})
	return fork, found, err
}

func mainlineForkIn(v *verifiedView, commit, mainline string) (fork string, found bool, err error) {
	c, found, err := v.commitTip(commit)
	if err != nil {
		return "", false, err
	}
	if !found {
		return "", false, fmt.Errorf("git: no commit %s", commit)
	}
	m, found, err := v.commitTip(mainline)
	if err != nil {
		return "", false, err
	}
	if !found {
		return "", false, fmt.Errorf("git: no commit %s", mainline)
	}
	if err := v.addCommits(c, m); err != nil {
		return "", false, err
	}
	return mainlineFork(v.git, c, m)
}

// mainlineFork is MainlineFork's walk, run by run.
func mainlineFork(run func(...string) (string, error), commit, mainline string) (fork string, found bool, err error) {
	// The line's commits that commit does not contain, newest first. The walk
	// stops where the line enters commit's history, so it costs the distance
	// from mainline back to the fork, not the whole history.
	out, err := run("rev-list", "--first-parent", mainline, "^"+commit, "--")
	if err != nil {
		return "", false, err
	}
	if out == "" { // commit contains mainline itself
		return commitAt(run, mainline)
	}
	lines := strings.Split(out, "\n")
	return commitAt(run, strings.TrimSpace(lines[len(lines)-1])+"^1")
}
