package testenv

import (
	"os/exec"
	"strings"
	"testing"
)

// The machine's own setting, here master, does not reach a test's repository.
func TestNameDefaultBranch_WinsOverTheMachine(t *testing.T) {
	t.Setenv("GIT_CONFIG_COUNT", "1")
	t.Setenv("GIT_CONFIG_KEY_0", "init.defaultBranch")
	t.Setenv("GIT_CONFIG_VALUE_0", "master")
	t.Setenv("GIT_CONFIG_KEY_1", "")
	t.Setenv("GIT_CONFIG_VALUE_1", "")
	branch := func() string {
		t.Helper()
		dir := t.TempDir()
		for _, args := range [][]string{{"init", "-q", dir}, {"-C", dir, "symbolic-ref", "--short", "HEAD"}} {
			out, err := exec.Command("git", args...).CombinedOutput()
			if err != nil {
				t.Fatalf("git %v: %v %s", args, err, out)
			}
			if args[0] == "-C" {
				return strings.TrimSpace(string(out))
			}
		}
		return ""
	}
	if got := branch(); got != "master" {
		t.Fatalf("fixture: %q, want the machine's master", got)
	}
	NameDefaultBranch()
	if got := branch(); got != "main" {
		t.Errorf("a new repository is on %q, want main", got)
	}
}
