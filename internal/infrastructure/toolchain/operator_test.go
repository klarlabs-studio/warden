package toolchain

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// ADR 0013 §2: the fingerprint binds the operator's configuration outside
// the tree that changes what a step checks: git config at the system,
// global and command scopes (the runner checks each worktree out with git,
// so core.autocrlf or a filter driver changes the bytes), and the WARDEN_*
// overrides the run reads. Repository config is the tree's, and the
// variables warden sets for a step describe the run, not the machine.

func digestWith(t *testing.T, gitconfig string) string {
	t.Helper()
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, ".gitconfig"), []byte(gitconfig), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "xdg"))
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_COUNT", "")
	for _, kv := range os.Environ() {
		if k, _, _ := strings.Cut(kv, "="); strings.HasPrefix(k, "WARDEN_") {
			t.Setenv(k, "")
			_ = os.Unsetenv(k)
		}
	}
	d, err := Prober{}.OperatorConfig()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(d, "sha256:") {
		t.Fatalf("digest %q", d)
	}
	return d
}

func TestOperatorConfig_GlobalGitConfigChangesIt(t *testing.T) {
	a := digestWith(t, "[core]\n\tautocrlf = false\n")
	b := digestWith(t, "[core]\n\tautocrlf = true\n")
	if a == b {
		t.Error("core.autocrlf changes the bytes a step sees; the digest must change")
	}
	if c := digestWith(t, "[core]\n\tautocrlf = false\n"); c != a {
		t.Error("the same configuration must give the same digest")
	}
}

func TestOperatorConfig_CommandScopeChangesIt(t *testing.T) {
	a := digestWith(t, "")
	t.Setenv("GIT_CONFIG_COUNT", "1")
	t.Setenv("GIT_CONFIG_KEY_0", "core.symlinks")
	t.Setenv("GIT_CONFIG_VALUE_0", "false")
	b, err := Prober{}.OperatorConfig()
	if err != nil {
		t.Fatal(err)
	}
	if a == b {
		t.Error("config given in the environment reaches warden's git; the digest must change")
	}
}

func TestOperatorConfig_WardenOverridesChangeIt_StepVariablesDoNot(t *testing.T) {
	a := digestWith(t, "")
	t.Setenv("WARDEN_CHANGED_FILES", "a.go")
	t.Setenv("WARDEN_BRANCH", "main")
	t.Setenv("WARDEN_SOURCE_GATED", "1")
	same, err := Prober{}.OperatorConfig()
	if err != nil {
		t.Fatal(err)
	}
	if same != a {
		t.Error("the variables warden sets for a step describe the run, not the machine")
	}
	// WARDEN_CONFIG_DIR is where the key and the allowlist live, not a
	// setting: a hermetic run gets a fresh one every time, and the signer
	// is bound by the record digest.
	t.Setenv("WARDEN_CONFIG_DIR", t.TempDir())
	located, err := Prober{}.OperatorConfig()
	if err != nil {
		t.Fatal(err)
	}
	if located != a {
		t.Error("where warden keeps its key is not a setting that changes a verdict")
	}
	t.Setenv("WARDEN_BUILD_CACHE_MAX", "1g")
	other, err := Prober{}.OperatorConfig()
	if err != nil {
		t.Fatal(err)
	}
	if other == a {
		t.Error("a WARDEN_* override the run reads must change the digest")
	}
}

func TestOperatorConfig_RepositoryConfigDoesNotChangeIt(t *testing.T) {
	a := digestWith(t, "")
	repo := t.TempDir()
	run := func(args ...string) {
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	run("init", "-q")
	run("config", "core.autocrlf", "true")
	t.Chdir(repo)
	b, err := Prober{}.OperatorConfig()
	if err != nil {
		t.Fatal(err)
	}
	if a != b {
		t.Error("repository config is the tree's, not the operator's")
	}
}
