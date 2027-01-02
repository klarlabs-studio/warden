package service

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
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

// elsewhere is another writer of the remote's notes, such as CI: it adds a
// note to a commit and pushes, and this clone does not fetch it.
func elsewhere(t *testing.T, bare string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "ci")
	gitIn(t, bare, "clone", "-q", bare, dir)
	gitIn(t, dir, "fetch", "-q", "origin", "refs/notes/warden:refs/notes/warden")
	gitIn(t, dir, "-c", "user.name=ci", "-c", "user.email=ci@example.invalid", "notes", "--ref=warden", "add", "-f", "-m", "ci", "origin/main")
	gitIn(t, dir, "push", "-q", "--no-verify", "origin", "refs/notes/warden")
	return gitIn(t, dir, "rev-parse", "refs/notes/warden")
}

// Both have notes the other lacks, so reattest's fetch is refused and it judges
// the local ones. That holds whether or not this clone has the remote's commit.
func TestReattestCheck_DivergedNotesAreJudgedAsReattestWould(t *testing.T) {
	f := beforeMerge(t, true)
	bare := filepath.Join(t.TempDir(), "remote.git")
	gitIn(t, f.dir, "init", "-q", "--bare", bare)
	gitIn(t, f.dir, "remote", "add", "origin", bare)
	gitIn(t, f.dir, "push", "-q", "--no-verify", "origin", "HEAD:refs/heads/main", "refs/notes/warden")
	gitIn(t, bare, "symbolic-ref", "HEAD", "refs/heads/main")
	theirs := elsewhere(t, bare)
	golden := ReattestCheckOptions{Runner: "golden"}
	// Only behind: reattest would fetch and read more than is here.
	if res := check(t, f, golden); res.ExitCode() != 3 {
		t.Errorf("behind: exit %d, %q %q", res.ExitCode(), whyNot(res), unknown(res))
	}
	gitIn(t, f.dir, "-c", "user.name=me", "-c", "user.email=me@example.invalid", "notes", "--ref=warden", "add", "-f", "-m", "local", "HEAD")
	res := check(t, f, golden)
	if res.ExitCode() != 0 {
		t.Fatalf("diverged: exit %d, %q %q", res.ExitCode(), whyNot(res), unknown(res))
	}
	if !slices.ContainsFunc(res.Conditions, func(c ReattestCondition) bool { return strings.Contains(c.Why, "has other notes") }) {
		t.Errorf("nothing says the remote has other notes: %+v", res.Conditions)
	}
	if err := exec.Command("git", "-C", f.dir, "cat-file", "-e", theirs).Run(); err == nil {
		t.Error("the check brought the remote's notes into the clone")
	}
}

// A retired key vouches up to its last_signed, by ancestry. A shallow clone can
// have cut that history away, and then "not trusted" is not something it read.
func TestReattestCheck_ARetiredKeysBoundInAShallowClone(t *testing.T) {
	f := beforeMerge(t, true)
	mid := gitIn(t, f.dir, "commit-tree", f.p+"^{tree}", "-p", f.p, "-m", "feat: later")
	last := gitIn(t, f.dir, "commit-tree", f.p+"^{tree}", "-p", mid, "-m", "feat: last signed")
	gitIn(t, f.dir, "update-ref", "refs/heads/retired-at", last)
	commitRotation(t, f.dir, "0000000000000000", f.svc.signer.Fingerprint(), last)
	golden := ReattestCheckOptions{Runner: "golden"}
	if res := check(t, f, golden); res.ExitCode() != 0 {
		t.Fatalf("the fixture is wrong: with the history, the note holds: %q %q", whyNot(res), unknown(res))
	}
	if err := os.WriteFile(filepath.Join(f.dir, ".git", "shallow"), []byte(last+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	res := f.svc.ReattestCheck(context.Background(), f.p, golden)
	if res.ExitCode() != 3 || !strings.Contains(unknown(res), "shallow") {
		t.Errorf("exit %d, not met %q, unknown %q", res.ExitCode(), whyNot(res), unknown(res))
	}
}
