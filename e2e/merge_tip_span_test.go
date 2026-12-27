package e2e

import (
	"os/exec"
	"strings"
	"testing"
)

// #491, built to a known shape: a published branch is updated the documented
// way, by merging the base into it, and the merge is the tip of one gated
// push that also carries a commit never pushed before. The right answer
// exists independently of warden: that commit went out through the gate, in
// the merge tip's span. verify --range (merges skipped, the default) used to
// ignore the merge's note and call the commit a bypass.
func TestGoldenFleet_AMergeTipsSpanCoversUnderSkipMerges(t *testing.T) {
	t.Parallel()
	g := newGoldenRepo(t)
	g.adopt()
	g.commit("base")
	g.gate()
	base := g.revParse("HEAD")

	gateBranch := func(branch string) {
		if out, code := g.warden("run", "pre-push"); code != 0 && code != 3 {
			t.Fatalf("gate on %s: %d %s", branch, code, out)
		}
		g.git("push", "--no-verify", "-u", "origin", branch)
	}
	g.git("checkout", "-b", "feature")
	g.commit("X: the branch's first gated push")
	gateBranch("feature")

	g.commit("A: never pushed on its own")
	a := g.revParse("HEAD")
	g.git("checkout", "main")
	g.commit("main moves on")
	g.gate()
	g.git("checkout", "feature")
	g.git("merge", "--no-ff", "--no-edit", "main")
	gateBranch("feature") // one push: A and the merge tip
	tip := g.revParse("HEAD")

	// The fixture is only meaningful if A carries no note of its own and the
	// merge tip's span is what covers it.
	show := exec.Command("git", "notes", "--ref=warden", "show", a)
	show.Dir = g.dir
	if err := show.Run(); err == nil {
		t.Fatal("fixture: A must not carry a note of its own")
	}

	out, code := g.warden("verify", "--range", base+".."+tip)
	if code != 0 {
		t.Fatalf("verify --range %s..%s (merges skipped) exited %d, want 0: A went out in the merge tip's gated span\n%s",
			base[:12], tip[:12], code, out)
	}
	if strings.Contains(out, a[:12]+" — no warden note") {
		t.Errorf("A reported as un-noted:\n%s", out)
	}
}
