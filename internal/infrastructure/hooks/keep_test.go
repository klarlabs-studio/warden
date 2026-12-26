package hooks

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"go.klarlabs.de/warden/internal/domain"
)

const foreignHook = "#!/bin/sh\n# not warden's\ngit lfs pre-push \"$@\"\n"

func foreignRepo(t *testing.T, mode os.FileMode) (gitDir, path string) {
	t.Helper()
	gitDir = t.TempDir()
	path = filepath.Join(gitDir, "hooks", "pre-push")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(foreignHook), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
	return gitDir, path
}

func content(t *testing.T, path string) (string, os.FileMode) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	fi, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data), fi.Mode()
}

var prePush = []domain.Hook{domain.PrePush}

// #559: keeping is a rename and restoring is the rename back: the file's
// bytes and mode never change.
func TestKeep_RenamesAndRestoresExactly(t *testing.T) {
	gitDir, path := foreignRepo(t, 0o700)
	if err := Install(gitDir, prePush, "v1.0.0", true); err != nil {
		t.Fatal(err)
	}
	if body, mode := content(t, KeptPath(gitDir, domain.PrePush)); body != foreignHook || mode.Perm() != 0o700 {
		t.Errorf("kept as %v:\n%s", mode, body)
	}
	if body, _ := content(t, path); !strings.Contains(body, `--existing-hook "$0.before-warden" -- "$@"`) {
		t.Errorf("the shim does not run the kept hook:\n%s", body)
	}
	if got := KeptHooks(gitDir)[domain.PrePush]; got != KeptRuns {
		t.Errorf("state %q", got)
	}
	// Re-pinning keeps the arrangement.
	if err := Install(gitDir, prePush, "v1.0.1", false); err != nil {
		t.Fatal(err)
	}
	if got := KeptHooks(gitDir)[domain.PrePush]; got != KeptRuns {
		t.Errorf("after a re-pin: %q", got)
	}
	if err := Remove(gitDir, domain.PrePush); err != nil {
		t.Fatal(err)
	}
	if body, mode := content(t, path); body != foreignHook || mode.Perm() != 0o700 {
		t.Errorf("restored as %v:\n%s", mode, body)
	}
	if _, err := os.Lstat(KeptPath(gitDir, domain.PrePush)); !os.IsNotExist(err) {
		t.Errorf("the kept file is still there: %v", err)
	}
}

// A shim without a kept hook does not mention one.
func TestKeep_ChangesNoOtherShim(t *testing.T) {
	gitDir := t.TempDir()
	if err := Install(gitDir, prePush, "v1.0.0", true); err != nil {
		t.Fatal(err)
	}
	body, _ := content(t, filepath.Join(gitDir, "hooks", "pre-push"))
	if !strings.HasSuffix(body, "exec \"$_wd_bin\" run \"$_wd_hook\"\n") || KeptHooks(gitDir)[domain.PrePush] != "" {
		t.Errorf("shim ends with %q", body[len(body)-60:])
	}
}

// What cannot be kept safely is refused, and nothing changes: not this hook,
// and not the other one asked for with it.
func TestKeep_RefusalChangesNothing(t *testing.T) {
	for name, tc := range map[string]struct {
		keep  bool
		spoil func(t *testing.T, gitDir, path string)
		want  string
	}{
		"without the flag": {false, func(*testing.T, string, string) {}, "--keep-existing"},
		"writable by group": {true, func(t *testing.T, _, path string) {
			if err := os.Chmod(path, 0o775); err != nil {
				t.Fatal(err)
			}
		}, "writable by group or others"},
		"a symbolic link": {true, func(t *testing.T, _, path string) {
			target := filepath.Join(t.TempDir(), "real")
			if err := os.Rename(path, target); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, path); err != nil {
				t.Fatal(err)
			}
		}, "symbolic link"},
		"not executable": {true, func(t *testing.T, _, path string) {
			if err := os.Chmod(path, 0o644); err != nil {
				t.Fatal(err)
			}
		}, "not executable"},
		// Lefthook installs its own hooks again whenever its configuration has
		// changed, and warden's would be gone without a word.
		"Lefthook's hook": {true, func(t *testing.T, _, path string) {
			if err := os.WriteFile(path, []byte("#!/bin/sh\ncall_lefthook()\n{\n  lefthook \"$@\"\n}\ncall_lefthook run \"pre-push\" \"$@\"\n"), 0o755); err != nil {
				t.Fatal(err)
			}
		}, "warden import"},
		"the name is taken": {true, func(t *testing.T, gitDir, _ string) {
			if err := os.WriteFile(KeptPath(gitDir, domain.PrePush), []byte("an older one"), 0o755); err != nil {
				t.Fatal(err)
			}
		}, "already there"},
	} {
		t.Run(name, func(t *testing.T) {
			gitDir, path := foreignRepo(t, 0o755)
			tc.spoil(t, gitDir, path)
			before, mode := content(t, path)
			err := Install(gitDir, domain.AllHooks, "v1.0.0", tc.keep)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
			if after, m := content(t, path); after != before || m != mode {
				t.Errorf("the hook changed: %v", m)
			}
			if _, err := os.Lstat(filepath.Join(gitDir, "hooks", "pre-commit")); !os.IsNotExist(err) {
				t.Errorf("the other hook was installed by a call that failed: %v", err)
			}
		})
	}
}

// A kept hook that is gone is never dropped in silence: neither a re-pin nor
// a removal goes on without it.
func TestKeep_MissingKeptHookStopsChanges(t *testing.T) {
	gitDir, path := foreignRepo(t, 0o755)
	if err := Install(gitDir, prePush, "v1.0.0", true); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(KeptPath(gitDir, domain.PrePush)); err != nil {
		t.Fatal(err)
	}
	shimBefore, _ := content(t, path)
	for name, err := range map[string]error{
		"install": Install(gitDir, prePush, "v1.0.1", false),
		"remove":  Remove(gitDir, domain.PrePush),
	} {
		if err == nil || !strings.Contains(err.Error(), "missing") {
			t.Errorf("%s: %v", name, err)
		}
	}
	if after, _ := content(t, path); after != shimBefore {
		t.Error("the shim changed")
	}
}

// An older warden rewrites the shim without the kept hook. That is visible,
// and writing the shim again brings the hook back.
func TestKeep_AnOlderShimIsReportedAndRepaired(t *testing.T) {
	gitDir, path := foreignRepo(t, 0o755)
	if err := Install(gitDir, prePush, "v1.0.0", true); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(shim(domain.PrePush, "v0.53.0", false)), 0o755); err != nil {
		t.Fatal(err)
	}
	if got := KeptHooks(gitDir)[domain.PrePush]; got != KeptIgnored {
		t.Fatalf("state %q", got)
	}
	if err := Install(gitDir, prePush, "v1.0.1", false); err != nil {
		t.Fatal(err)
	}
	if got := KeptHooks(gitDir)[domain.PrePush]; got != KeptRuns {
		t.Errorf("state %q", got)
	}
}

// After warden's shim was replaced by hand, disabling touches neither file.
func TestKeep_AReplacedShimIsLeftAlone(t *testing.T) {
	gitDir, path := foreignRepo(t, 0o755)
	if err := Install(gitDir, prePush, "v1.0.0", true); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("#!/bin/sh\n# by hand\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := Remove(gitDir, domain.PrePush); err == nil {
		t.Error("a hook that is not warden's must be left in place")
	}
	if body, _ := content(t, path); !strings.Contains(body, "by hand") {
		t.Error("the replaced hook changed")
	}
	if body, _ := content(t, KeptPath(gitDir, domain.PrePush)); body != foreignHook {
		t.Error("the kept hook changed")
	}
}

// The hook script changes no variable a user could have exported: the shell
// would hand the changed value on, and the kept hook must see the environment
// git gave. Every name the script sets therefore begins with _wd_.
func TestShim_SetsOnlyItsOwnVariables(t *testing.T) {
	body := shim(domain.PrePush, "1.2.3", true)
	set := regexp.MustCompile(`(?m)(?:^|[;(]|\bthen|\bdo|\{)[ \t]*([A-Za-z_][A-Za-z0-9_]*)=`)
	names := map[string]bool{}
	for _, m := range set.FindAllStringSubmatch(body, -1) {
		names[m[1]] = true
		if !strings.HasPrefix(m[1], "_wd_") {
			t.Errorf("the script sets %s", m[1])
		}
	}
	if len(names) < 10 {
		t.Fatalf("found only %v: the pattern no longer reads the script", names)
	}

	// And as it runs, with the names it used to set exported.
	binDir := t.TempDir()
	fake := "#!/bin/sh\ncase \"$1\" in --version) echo 'warden 1.2.3' ;; *) echo \"$hook $ver $bin $from_path $running\" ;; esac\n"
	if err := os.WriteFile(filepath.Join(binDir, "warden"), []byte(fake), 0o755); err != nil {
		t.Fatal(err)
	}
	unboundPreflight(t, binDir)
	for _, name := range []string{"hook", "ver", "bin", "from_path", "running"} {
		t.Setenv(name, "mine")
	}
	out, err := runShim(t, body, binDir)
	if err != nil || strings.TrimSpace(out) != "mine mine mine mine mine" {
		t.Errorf("the exported values became %q (%v)", out, err)
	}
}
