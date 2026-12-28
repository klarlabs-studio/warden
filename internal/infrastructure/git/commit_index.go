package git

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
)

// UseCommitIndex makes every later read of the staged state (the pre-commit
// worktree, the changed files, IndexTree) use the index at path: the one git
// names in GIT_INDEX_FILE for the commit it is making. For `git commit -a`,
// `git commit FILE` and `git commit -p` that is not the repository's own
// index, and only it holds what the commit will contain. A relative path is
// relative to the worktree's root, as it is for git.
//
// It is copied once, so all reads see the same content and nothing warden does
// touches git's file. An index that cannot be read is an error and never
// replaced by the repository's own: that one holds something else. Every other
// git call, and every step, still runs without the variable (ScrubHookEnv).
// release removes the copy.
func (r *Repo) UseCommitIndex(path string) (release func(), err error) {
	if !filepath.IsAbs(path) {
		// Not filepath.Join: it drops "link/.." as text, and git follows link.
		path = r.Dir + string(filepath.Separator) + path
	}
	unreadable := func(err error) (func(), error) {
		return nil, fmt.Errorf("the index of this commit (%s) cannot be read: %w", path, err)
	}
	file, err := filepath.EvalSymlinks(path)
	if err != nil {
		return unreadable(err)
	}
	if info, err := os.Stat(file); err != nil {
		return unreadable(err)
	} else if !info.Mode().IsRegular() {
		return unreadable(fmt.Errorf("not a regular file"))
	}
	dir, err := os.MkdirTemp("", "warden-index-*")
	if err != nil {
		return unreadable(err)
	}
	release = func() {
		r.commitIndex = ""
		_ = os.RemoveAll(dir)
	}
	r.commitIndex = filepath.Join(dir, "index")
	if err := copyIndex(file, r.commitIndex); err != nil {
		release()
		return unreadable(err)
	}
	// copyIndex and git both take a missing file for an empty index.
	if _, err := os.Stat(r.commitIndex); err != nil {
		release()
		return unreadable(err)
	}
	if _, err := r.IndexTree(); err != nil {
		release()
		return unreadable(err)
	}
	return release, nil
}

// stagedCmd is gitCmd for a read of the staged state.
func (r *Repo) stagedCmd(args ...string) *exec.Cmd {
	cmd := gitCmd(r.Dir, args...)
	if r.commitIndex != "" {
		cmd.Env = append(cmd.Env, "GIT_INDEX_FILE="+r.commitIndex)
	}
	return cmd
}

// runStaged runs git through stagedCmd and returns stdout untrimmed.
func (r *Repo) runStaged(args ...string) (string, error) {
	return runCmd(r.stagedCmd(args...), args)
}
