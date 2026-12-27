package e2e

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// #526: the gate passes, and the push itself fails afterwards, as when a
// long gate outlives the SSH connection. Here the remote refuses the push
// once, after the pre-push hook ran. warden's output must say the gate
// passed and to push again, and pushing again must land the commit.
func TestGoldenFleet_AFailedPushAfterAPassSaysToPushAgain(t *testing.T) {
	t.Parallel()
	h, remote := pushRepo(t)
	h.write("b.txt", "change\n")
	h.git("add", "b.txt")
	h.git("commit", "--no-verify", "-m", "change")
	head := strings.TrimSpace(gitIn(t, filepath.Join(h.dir, ".git"), "rev-parse", "HEAD"))

	marker := filepath.Join(remote, "refuse-once")
	// Only a push that updates a branch is refused: warden's own notes and
	// anchor pushes during the gate go through, as they do when only git's
	// connection drops.
	script := "#!/bin/sh\nbranch=no\nwhile read old new ref; do case \"$ref\" in refs/heads/*) branch=yes;; esac; done\n" +
		"if [ $branch = yes ] && [ -e \"" + marker + "\" ]; then rm -f \"" + marker + "\"; echo 'connection lost' >&2; exit 1; fi\nexit 0\n"
	if err := os.WriteFile(filepath.Join(remote, "hooks", "pre-receive"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(marker, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	out, code := h.gitTry("push", "origin", "main")
	if code == 0 {
		t.Fatalf("the remote must refuse the first push:\n%s", out)
	}
	if !strings.Contains(out, "warden: gate passed for "+head[:12]) || !strings.Contains(out, "run git push again") {
		t.Fatalf("after a pass, warden must say the gate passed and to push again:\n%s", out)
	}

	if out, code := h.gitTry("push", "origin", "main"); code != 0 {
		t.Fatalf("pushing again must land the commit, exit %d:\n%s", code, out)
	}
	if got := strings.TrimSpace(gitIn(t, remote, "rev-parse", "refs/heads/main")); got != head {
		t.Fatalf("main on the remote is %s, want %s", got, head)
	}
}
