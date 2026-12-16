package git

import (
	"errors"
	"os/exec"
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
	out, err := r.run("rev-parse", "--verify", "--quiet", rev+"^{commit}")
	switch {
	case err == nil:
		return out, true, nil
	case exitedWith(err, 1):
		return "", false, nil
	default:
		return "", false, err
	}
}

// MergeBaseFound is the best common ancestor of a and b. found is false when
// they share no history (git's exit 1); any other failure is an error.
func (r *Repo) MergeBaseFound(a, b string) (base string, found bool, err error) {
	out, err := r.run("merge-base", a, b)
	switch {
	case err == nil && out != "":
		return out, true, nil
	case err == nil, exitedWith(err, 1):
		return "", false, nil
	default:
		return "", false, err
	}
}
