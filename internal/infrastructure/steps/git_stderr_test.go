package steps

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"go.klarlabs.de/warden/internal/application"
	"go.klarlabs.de/warden/internal/domain"
)

// git prints hints and warnings on stderr beside a correct answer: git 2.54
// does so whenever GIT_GRAFT_FILE is set (#607).
const graftHint = `hint: Support for <GIT_DIR>/info/grafts is deprecated
hint: and will be removed in a future Git version.`

// hintingGit puts a git first on PATH that answers as git does and also prints
// graftHint on stderr. answer, when set, replaces what merge-base says.
func hintingGit(t *testing.T, answer string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the stand-in git is a POSIX shell script")
	}
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git not on PATH")
	}
	bin := t.TempDir()
	script := fmt.Sprintf("#!/bin/sh\ncat >&2 <<'HINT'\n%s\nHINT\n", graftHint)
	if answer != "" {
		script += fmt.Sprintf("if [ \"$1\" = merge-base ]; then echo %q; exit 0; fi\n", answer)
	}
	script += fmt.Sprintf("exec %q \"$@\"\n", realGit)
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func TestGitOutReadsStdoutOnly(t *testing.T) {
	dir := newGitRepo(t)
	hintingGit(t, "")
	out, err := gitOut(context.Background(), dir, "rev-parse", "--abbrev-ref", "HEAD")
	if err != nil || out != "main\n" {
		t.Errorf("out %q, err %v; want the answer alone", out, err)
	}
	// What git says belongs to the error.
	_, err = gitOut(context.Background(), dir, "rev-parse", "--verify", "no-such-ref")
	if err == nil || !strings.Contains(err.Error(), "fatal:") {
		t.Errorf("err %v, want git's message in it", err)
	}
}

// The base commit, however it is found, is the commit id alone.
func TestResolveBaseSHAWithAHint(t *testing.T) {
	dir := repoWithBaseAndHead(t, report("old"), report("old"))
	want := strings.TrimSpace(gitOutput(t, dir, "rev-parse", "main"))
	hintingGit(t, "")
	for name, configured := range map[string]string{"found": "", "configured": "main"} {
		got, err := resolveBaseSHA(context.Background(), dir, "feature", configured)
		if err != nil || got != want {
			t.Errorf("%s: base %q, err %v; want %s", name, got, err, want)
		}
	}
}

// What was reported: every old finding counted as new.
func TestSecurityScanComparesWithTheBaseDespiteAHint(t *testing.T) {
	installFakeNox(t)
	dir := repoWithBaseAndHead(t, report("old"), report("old"))
	hintingGit(t, "")
	res := runScan(t, scanContext(dir, domain.SecurityScanConfig{}))
	if res.Status != domain.StepPass {
		t.Errorf("status %s: %s", res.Status, findingsText(res))
	}
	// A finding the change brings still stops the push.
	writeFile(t, dir, "nox-report.json", report("old", "new"))
	commitAll(t, dir, "a new finding")
	if res := runScan(t, scanContext(dir, domain.SecurityScanConfig{})); res.Status != domain.StepFail {
		t.Errorf("status %s, want fail: %s", res.Status, findingsText(res))
	}
}

func TestBaseCacheStaysInTheGitDirWithAHint(t *testing.T) {
	dir := newGitRepo(t)
	hintingGit(t, "")
	if got, want := baseCacheDir(context.Background(), dir), filepath.Join(dir, ".git", "warden", "scan-base"); got != want {
		t.Errorf("cache dir %q, want %q", got, want)
	}
}

// With the hint, "true" was not recognized, and a shallow clone that cannot be
// checked was reported as having no history in common: skipped, and passed.
func TestRebaseStepSeesAShallowCloneDespiteAHint(t *testing.T) {
	src := behindBase(t, false)
	clone := filepath.Join(t.TempDir(), "clone")
	runGit(t, t.TempDir(), "clone", "-q", "--depth", "1", "--no-single-branch", "file://"+src, clone)
	hintingGit(t, "")
	res, err := NewRebaseStep().Run(context.Background(), application.StepContext{WorktreeDir: clone, Branch: "feature", Remote: "origin", PRBase: "upstream"})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Status != domain.StepFail || len(res.Findings) == 0 || !strings.Contains(res.Findings[0].Message, "git fetch --unshallow origin") {
		t.Fatalf("status %s outcome %q: %+v", res.Status, res.Outcome, res.Findings)
	}
}

func TestRebaseStepNamesOnlyConflictingFilesDespiteAHint(t *testing.T) {
	dir := behindBase(t, true)
	hintingGit(t, "")
	res, err := NewRebaseStep().Run(context.Background(), application.StepContext{WorktreeDir: dir})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Status != domain.StepFail || len(res.Findings) == 0 || !strings.Contains(res.Findings[0].Message, "conflicts with upstream (README.md)") {
		t.Fatalf("status %s: %+v", res.Status, res.Findings)
	}
}

// git's own message still reaches the reader when the check cannot run.
func TestRebaseStepKeepsGitsMessage(t *testing.T) {
	dir := behindBase(t, false)
	fakeGit(t, "merge-tree --write-tree --name-only --no-messages upstream HEAD", 129)
	res, err := NewRebaseStep().Run(context.Background(), application.StepContext{WorktreeDir: dir})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Status != domain.StepFail || len(res.Findings) == 0 || !strings.Contains(res.Findings[0].Message, "fatal: fake failure") {
		t.Fatalf("status %s: %+v", res.Status, res.Findings)
	}
}

// Whatever git answers, only a full commit id is a base, and nothing is
// scanned against anything else.
func TestABaseThatIsNoCommitIDIsRefused(t *testing.T) {
	for _, answer := range []string{"main", "0123abc", "--output=x", "0000000000000000000000000000000000000000 extra"} {
		t.Run(answer, func(t *testing.T) {
			dir := newGitRepo(t)
			hintingGit(t, answer)
			for _, configured := range []string{"", "main"} {
				got, err := resolveBaseSHA(context.Background(), dir, "main", configured)
				if err == nil || got != "" || !strings.Contains(err.Error(), "not a full commit id") {
					t.Errorf("configured %q: base %q, err %v", configured, got, err)
				}
			}
		})
	}
}

// A local branch named like the remote one makes git warn and pick the local
// one, which can be HEAD itself: nothing would then count as new. The warning
// stopped the gate before, by accident; it still does.
func TestAnAmbiguousBaseIsRefused(t *testing.T) {
	installFakeNox(t)
	dir := repoWithBaseAndHead(t, report("old"), report("old", "new"))
	runGit(t, dir, "update-ref", "refs/remotes/origin/main", "main")
	runGit(t, dir, "branch", "origin/main", "HEAD")
	cfg := domain.SecurityScanConfig{Base: "origin/main"}
	res := runScan(t, scanContext(dir, cfg))
	if res.Status != domain.StepFail || !strings.Contains(findingsText(res), "ambiguous") {
		t.Errorf("status %s: %s", res.Status, findingsText(res))
	}
}
