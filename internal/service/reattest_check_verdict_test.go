package service

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

type brokenRunner struct{}

func (brokenRunner) Identity(context.Context, string) (string, error) {
	return "", errors.New("the program failed")
}

// Every reason a check can have, and its exit code. The rule: 1 only for a
// refusal reattest would give on facts that were read; 3 for anything that
// could not be set up, asked or read; a refusal wins over something unread.
func TestReattestCheck_ExitCodeOfEveryReason(t *testing.T) {
	const yes, no, unknown = 0, 1, 3
	golden := ReattestCheckOptions{Runner: "golden"}
	unheld := golden
	unheld.Tree = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

	unreachable := func(t *testing.T, f *rerunFixture) {
		gitIn(t, f.dir, "remote", "add", "origin", filepath.Join(t.TempDir(), "gone.git"))
	}
	noNote := func(t *testing.T, f *rerunFixture) { gitIn(t, f.dir, "notes", "--ref=warden", "remove", f.p) }
	noFile := func(t *testing.T, f *rerunFixture) {
		blob := gitIn(t, f.dir, "rev-parse", f.p+":f.txt")
		if err := os.Remove(filepath.Join(f.dir, ".git", "objects", blob[:2], blob[2:])); err != nil {
			t.Fatal(err)
		}
	}
	noAnchor := func(t *testing.T, f *rerunFixture) {
		gitIn(t, f.dir, "symbolic-ref", "-d", "refs/remotes/origin/HEAD")
		gitIn(t, f.dir, "update-ref", "-d", "refs/remotes/origin/main")
	}
	otherKey := func(t *testing.T, f *rerunFixture) {
		commitConfig(t, f.dir, rerunConfig+"trusted_keys: [\"0000000000000000\"]\n", "chore: pin another key")
	}
	noKey := func(t *testing.T, f *rerunFixture) {
		commitConfig(t, f.dir, rerunConfig+"trusted_keys: [\""+f.keys[0]+"\"]\n", "chore: pin the key")
		f.svc.signer = nil
	}
	both := func(a, b func(*testing.T, *rerunFixture)) func(*testing.T, *rerunFixture) {
		return func(t *testing.T, f *rerunFixture) { a(t, f); b(t, f) }
	}
	says := func(id string) func(*testing.T, *rerunFixture) {
		return func(_ *testing.T, f *rerunFixture) { f.svc.runner.RunnerIdentity = saidRunner(id) }
	}
	broken := func(_ *testing.T, f *rerunFixture) { f.svc.runner.RunnerIdentity = brokenRunner{} }

	for _, tc := range []struct {
		name    string
		noScope bool
		arrange func(*testing.T, *rerunFixture)
		opts    ReattestCheckOptions
		source  string // "" is the proven head
		want    int
	}{
		{name: "a matching head", opts: golden, want: yes},
		{name: "a matching runner setting", arrange: says("golden"), want: yes},

		{name: "no note", arrange: noNote, opts: golden, want: no},
		{name: "a note no trusted key signed", arrange: otherKey, opts: golden, want: no},
		{name: "no tree scope", noScope: true, opts: golden, want: no},
		{name: "no runner declared", want: no},
		{name: "another runner declared", opts: ReattestCheckOptions{Runner: "laptop"}, want: no},
		{name: "another runner by the setting", arrange: says("laptop"), want: no},
		{name: "another tree", opts: ReattestCheckOptions{Runner: "golden", Tree: "HEAD"}, want: no},
		{name: "no signing key", arrange: noKey, opts: golden, want: no},

		{name: "an unknown source", source: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", opts: golden, want: unknown},
		{name: "a tree this clone does not hold", opts: unheld, want: unknown},
		{name: "a missing file", arrange: noFile, opts: golden, want: unknown},
		{name: "a runner program that fails", arrange: broken, want: unknown},
		{name: "a remote that cannot be asked", arrange: unreachable, opts: golden, want: unknown},
		{name: "no note here and a remote that cannot be asked", arrange: both(noNote, unreachable), opts: golden, want: unknown},
		{name: "no trusted anchor", arrange: noAnchor, opts: golden, want: unknown},

		{name: "no runner declared and no trusted anchor", arrange: noAnchor, want: no},
		{name: "no runner declared and a missing file", arrange: noFile, want: no},
		{name: "another tree and a remote that cannot be asked", arrange: unreachable, opts: ReattestCheckOptions{Runner: "golden", Tree: "HEAD"}, want: no},
		{name: "no note and a tree this clone does not hold", arrange: noNote, opts: unheld, want: no},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := beforeMerge(t, !tc.noScope)
			if tc.arrange != nil {
				tc.arrange(t, f)
			}
			source := tc.source
			if source == "" {
				source = f.p
			}
			res := f.svc.ReattestCheck(context.Background(), source, tc.opts)
			if got := res.ExitCode(); got != tc.want {
				t.Errorf("exit %d, want %d: %+v", got, tc.want, res.Conditions)
			}
			if res.Would != (tc.want == yes) || res.CouldNotTell != (tc.want == unknown) {
				t.Errorf("would = %v, could not tell = %v, against exit %d", res.Would, res.CouldNotTell, tc.want)
			}
		})
	}
}
