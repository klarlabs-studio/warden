package git

import (
	"errors"
	"os/exec"
	"strings"
)

// exitedWith reports whether err is git exiting with code.
func exitedWith(err error, code int) bool {
	var exit *exec.ExitError
	return errors.As(err, &exit) && exit.ExitCode() == code
}

// CommitAt resolves rev to a commit. It tells "there is no such commit"
// (found false, nil error) apart from git failing (an error), so a caller
// that falls through on a missing ref does not also fall through on a broken
// repository, a corrupt object or a git it cannot run.
func (r *Repo) CommitAt(rev string) (sha string, found bool, err error) {
	return r.commitAt(r.run, rev)
}

func (r *Repo) commitAt(run func(...string) (string, error), rev string) (sha string, found bool, err error) {
	out, err := run("rev-parse", "--verify", "--quiet", rev+"^{commit}")
	switch {
	case err == nil:
		return out, true, nil
	case exitedWith(err, 1):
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
func (r *Repo) MainlineFork(commit, mainline string) (fork string, found bool, err error) {
	// The line's commits that commit does not contain, newest first. The walk
	// stops where the line enters commit's history, so it costs the distance
	// from mainline back to the fork, not the whole history.
	out, err := r.runObjects("rev-list", "--first-parent", mainline, "^"+commit, "--")
	if err != nil {
		return "", false, err
	}
	if out == "" { // commit contains mainline itself
		return r.commitAt(r.runObjects, mainline)
	}
	lines := strings.Split(out, "\n")
	return r.commitAt(r.runObjects, strings.TrimSpace(lines[len(lines)-1])+"^1")
}
