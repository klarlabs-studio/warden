package git

import (
	"os/exec"
	"strings"
	"testing"
)

func TestTreesOfAndMergeBaseOf(t *testing.T) {
	dir := newTestRepo(t)
	run := func(args ...string) string {
		t.Helper()
		c := exec.Command("git", args...)
		c.Dir = dir
		out, err := c.CombinedOutput()
		if err != nil {
			t.Fatalf("%v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	a := run("rev-parse", "HEAD")
	run("commit", "--allow-empty", "-m", "same tree")
	b := run("rev-parse", "HEAD")
	r := &Repo{Dir: dir}

	missing := strings.Repeat("e", 40)
	trees, err := r.TreesOf([]string{a, b, missing})
	if err != nil {
		t.Fatal(err)
	}
	want := run("rev-parse", a+"^{tree}")
	if trees[a] != want || trees[b] != want {
		t.Errorf("trees = %v, want both %s", trees, want)
	}
	if _, ok := trees[missing]; ok {
		t.Error("a missing commit was given a tree")
	}
	if got, err := r.TreesOf(nil); err != nil || len(got) != 0 {
		t.Errorf("no commits: %v, %v", got, err)
	}

	if mb, err := r.MergeBaseOf(b, a); err != nil || mb != a {
		t.Errorf("merge-base = %q, %v; want %s", mb, err, a)
	}
	if _, err := r.MergeBaseOf(b, "origin/nowhere"); err == nil {
		t.Error("a missing ref has a merge-base")
	}
}
