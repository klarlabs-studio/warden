package git

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The three reads of the staged state agree on the index of the commit, leave
// it untouched, and go back to the repository's own after release.
func TestUseCommitIndex(t *testing.T) {
	dir := newTestRepo(t)
	repo, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	write := func(name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	add := func(index, name string) {
		t.Helper()
		cmd := exec.Command("git", "add", name)
		cmd.Dir = dir
		cmd.Env = append(ScrubHookEnv(os.Environ()), "GIT_INDEX_FILE="+index)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git add: %v\n%s", err, out)
		}
	}
	own := filepath.Join(repo.Dir, ".git", "index")
	other := filepath.Join(repo.Dir, ".git", "other")
	if err := copyIndex(own, other); err != nil {
		t.Fatal(err)
	}
	write("staged.txt", "staged\n")
	add(own, "staged.txt")
	write("commit.txt", "commit\n")
	add(other, "commit.txt")
	before, err := os.ReadFile(other)
	if err != nil {
		t.Fatal(err)
	}

	paths := func() []string {
		t.Helper()
		stats, err := repo.StagedPaths()
		if err != nil {
			t.Fatal(err)
		}
		return stats.Paths
	}
	ownTree, err := repo.IndexTree()
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{other, filepath.Join(".git", "other")} {
		release, err := repo.UseCommitIndex(path)
		if err != nil {
			t.Fatal(err)
		}
		if got := paths(); !slices.Equal(got, []string{"commit.txt"}) {
			t.Errorf("%s: changed files %q", path, got)
		}
		tree, err := repo.IndexTree()
		if err != nil || tree == ownTree {
			t.Errorf("%s: tree %s (own %s), %v", path, tree, ownTree, err)
		}
		wt, err := repo.CreateWorktreeFromHead(false)
		if err != nil {
			t.Fatal(err)
		}
		state, err := wt.TreeState()
		if err != nil || state.Index != tree {
			t.Errorf("%s: the worktree holds %s, the commit %s (%v)", path, state.Index, tree, err)
		}
		if err := wt.Remove(); err != nil {
			t.Error(err)
		}
		held := repo.commitIndex
		release()
		if _, err := os.Stat(held); !os.IsNotExist(err) {
			t.Errorf("%s: the copy is still there (%v)", path, err)
		}
	}
	if got := paths(); !slices.Equal(got, []string{"staged.txt"}) {
		t.Errorf("after release: changed files %q", got)
	}
	if after, err := os.ReadFile(other); err != nil || !slices.Equal(before, after) {
		t.Errorf("git's index was written to (%v)", err)
	}
}

// "link/../index" is beside what link points to, not beside link.
func TestUseCommitIndex_FollowsALinkAsGitDoes(t *testing.T) {
	dir := newTestRepo(t)
	repo, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	git := func(index string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(ScrubHookEnv(os.Environ()), "GIT_INDEX_FILE="+index)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	nested := filepath.Join(dir, "nested", "dir")
	if err := os.MkdirAll(nested, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(nested, filepath.Join(dir, "link")); err != nil {
		t.Skip("no symbolic links here")
	}
	// Two good indexes: an empty one beside the link, the right one below it.
	git(filepath.Join(dir, "index"), "read-tree", "--empty")
	git(filepath.Join(dir, "nested", "index"), "read-tree", "HEAD")
	for _, path := range []string{"link/../index", dir + "/link/../index"} {
		release, err := repo.UseCommitIndex(path)
		if err != nil {
			t.Fatal(err)
		}
		if tree, err := repo.IndexTree(); err != nil || tree != git(path, "write-tree") {
			t.Errorf("%s: warden reads tree %s, git %s (%v)", path, tree, git(path, "write-tree"), err)
		}
		release()
	}
}

func TestUseCommitIndex_UnreadableIsAnError(t *testing.T) {
	dir := newTestRepo(t)
	repo, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{"garbage": "not an index", "empty": ""} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, path := range []string{"missing", "garbage", "empty", ".git", ""} {
		if _, err := repo.UseCommitIndex(path); err == nil || !strings.Contains(err.Error(), "cannot be read") {
			t.Errorf("%q: %v, want an error", path, err)
		}
		if repo.commitIndex != "" {
			t.Errorf("%q: the repository still reads %s", path, repo.commitIndex)
		}
	}
}
