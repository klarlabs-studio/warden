package e2e

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// TestE2E_BuildCacheLimitCoversAllWorktrees: real git worktrees, and a gate in
// one of them. The caches of the others go when they are the oldest or their
// folder is gone, never while a run uses them, nor while only the build of a
// killed run does.
func TestE2E_BuildCacheLimitCoversAllWorktrees(t *testing.T) {
	h := newHarness(t)
	h.write("Cargo.toml", "")
	h.write(".warden.yaml", `
commands: { test: 'head -c 4096 /dev/zero > "$CARGO_TARGET_DIR/out"; if [ -n "$HOLD" ]; then touch "$HOLD"; until [ -f "$HOLD.go" ]; do sleep 0.05; done; fi' }
steps: { pre_commit: [test], pre_push: [test] }
`)
	h.git("add", ".")
	h.git("commit", "-m", "first")
	parent := t.TempDir()
	cacheOf := func(name string) string {
		return filepath.Join(h.dir, ".git", "worktrees", name, "warden", "build-cache")
	}
	// start runs a hook in the worktree name; run also waits for it.
	start := func(name, hook string, env ...string) (*exec.Cmd, func() string) {
		args := []string{"run", hook}
		if hook == "pre-push" {
			args = append(args, "--local")
		}
		cmd := exec.Command(wardenBin, args...)
		cmd.Dir = filepath.Join(parent, name)
		cmd.Env = append(os.Environ(), env...)
		var out strings.Builder
		cmd.Stdout, cmd.Stderr = &out, &out
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = cmd.Process.Kill() })
		return cmd, func() string {
			if err := cmd.Wait(); err != nil {
				t.Fatalf("run in %s: %v\n%s", name, err, out.String())
			}
			return out.String()
		}
	}
	run := func(name, hook string, env ...string) string {
		_, wait := start(name, hook, env...)
		return wait()
	}
	unlimited := "WARDEN_BUILD_CACHE_MAX=0"
	for _, name := range []string{"busy", "killed", "old", "gone", "last"} {
		h.git("worktree", "add", "-q", "-b", name, filepath.Join(parent, name))
		run(name, "pre-commit", unlimited)
		if _, err := os.Stat(cacheOf(name)); err != nil {
			t.Fatalf("no build cache to begin with: %v", err)
		}
	}
	sync := t.TempDir()
	finish := func() {
		for _, name := range []string{"busy", "killed"} {
			_ = os.WriteFile(filepath.Join(sync, name+".go"), nil, 0o600)
		}
	}
	t.Cleanup(finish) // never leave a build behind
	_, busy := start("busy", "pre-commit", unlimited, "HOLD="+filepath.Join(sync, "busy"))
	killed, _ := start("killed", "pre-commit", unlimited, "HOLD="+filepath.Join(sync, "killed"))
	waitForFile(t, filepath.Join(sync, "busy"))
	waitForFile(t, filepath.Join(sync, "killed"))
	if err := killed.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_, _ = killed.Process.Wait()
	longAgo := time.Now().Add(-99 * time.Hour)
	for _, name := range []string{"busy", "killed", "old"} {
		_ = os.Chtimes(cacheOf(name)+".used", longAgo, longAgo)
		_ = os.Chtimes(filepath.Join(filepath.Dir(cacheOf(name)), "history.jsonl"), longAgo, longAgo)
	}
	if err := os.RemoveAll(filepath.Join(parent, "gone")); err != nil {
		t.Fatal(err)
	}

	const limit = "WARDEN_BUILD_CACHE_MAX=6KiB"
	if out := run("last", "pre-commit", limit); strings.Contains(out, "build cache /") {
		t.Errorf("a commit's hook cleaned up:\n%s", out)
	}
	out := run("last", "pre-push", limit)
	for name, kept := range map[string]bool{"last": true, "busy": true, "killed": runtime.GOOS != "windows", "old": false, "gone": false} {
		if _, err := os.Stat(cacheOf(name)); (err == nil) != kept {
			t.Errorf("cache of %s: %v, want kept = %v\n%s", name, err, kept, out)
		}
		if said := strings.Contains(out, filepath.Join("worktrees", name, "warden", "build-cache")+" (4.0 KiB)"); said == kept {
			t.Errorf("removal of %s said = %v, want %v\n%s", name, said, !kept, out)
		}
	}
	if _, err := os.Stat(filepath.Join(h.dir, ".git", "worktrees", "gone", "gitdir")); err != nil {
		t.Errorf("git's entry of the worktree without a folder: %v", err)
	}
	finish()
	busy()
}
