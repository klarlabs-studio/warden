package git

import "testing"

func TestPushTarget_AsGitResolvesIt(t *testing.T) {
	dir := newTestRepo(t)
	r, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	branch, err := r.CurrentBranch()
	if err != nil {
		t.Fatal(err)
	}
	expect := func(named, want string) {
		t.Helper()
		if got := r.PushTarget(branch, named); got != want {
			t.Errorf("named %q: %q, want %q", named, got, want)
		}
	}
	must := func(args ...string) {
		t.Helper()
		if _, err := r.run(args...); err != nil {
			t.Fatal(err)
		}
	}
	expect("", "origin")
	must("remote", "add", "only", "../x.git")
	expect("", "only")
	must("remote", "add", "second", "../y.git")
	expect("", "origin")
	must("config", "branch."+branch+".remote", "second")
	expect("", "second")
	must("config", "remote.pushDefault", "only")
	expect("", "only")
	must("config", "branch."+branch+".pushRemote", "second")
	expect("", "second")
	expect("../z.git", "../z.git")
	if got := r.PushTarget("", ""); got != "" {
		t.Errorf("without a branch: %q", got)
	}
	if got := r.PushTarget("", "second"); got != "second" {
		t.Errorf("named, without a branch: %q", got)
	}
}
