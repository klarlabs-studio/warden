package e2e

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// incrementalBuild stands for a compiler with an incremental cache: it
// rebuilds only when the source is newer than the output, by file time, which
// is the rule cargo follows. The "tests" then judge the output, not the source.
// It asks find, because the -nt of macOS's sh sees whole seconds only.
const incrementalBuild = `#!/bin/sh
out="${CARGO_TARGET_DIR:-target}/answer"
mkdir -p "$(dirname "$out")"
if [ ! -f "$out" ] || [ -n "$(find answer.txt -newer "$out")" ]; then cp answer.txt "$out"; fi
echo "judged $(cat "$out") for source $(cat answer.txt)"
[ "$(cat "$out")" = 42 ]
`

// waitForFile polls for path, so a test orders two processes by what they did
// and not by how long they took.
func waitForFile(t *testing.T, path string) {
	t.Helper()
	for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if _, err := os.Stat(path); err == nil {
			return
		}
	}
	t.Fatalf("%s did not appear", path)
}

// waitLoop is the shell loop of a build that has said started and waits for the
// file proceed. The shell exits instead once nobody can write that file anymore:
// with its folder, or with this test process. Killing warden leaves its build
// running, and a test that is cut off cleans nothing up. Both are words for a shell.
func waitLoop(started, proceed string) string {
	wanted := "[ -f " + started + " ]"
	if runtime.GOOS != "windows" { // whose shell counts processes its own way
		wanted += fmt.Sprintf(" && kill -0 %d 2>/dev/null", os.Getpid())
	}
	return "until [ -f " + proceed + " ]; do { " + wanted + "; } || exit 1; sleep 0.05; done"
}

// buildCacheRepo is a repository whose HEAD answers 41, which its checks
// refuse, with an answer of 42 staged on top, which they accept. The gate's
// step runs gatePrelude before it builds.
func buildCacheRepo(t *testing.T, gatePrelude string) *harness {
	t.Helper()
	h := newHarness(t)
	h.write("Cargo.toml", "")
	h.write("build.sh", incrementalBuild)
	h.write("answer.txt", "42\n")
	h.write(".warden.yaml", `
commands: { test: "if [ $WARDEN_HOOK = pre_push ]; then `+gatePrelude+` fi; sh build.sh" }
steps: { pre_commit: [test], pre_push: [test] }
`)
	h.git("add", ".")
	h.git("commit", "-m", "good")
	remote := t.TempDir()
	h.git("init", "--bare", remote)
	h.git("remote", "add", "origin", remote)
	h.git("push", "origin", "HEAD:main")
	h.write("answer.txt", "41\n")
	h.git("commit", "-am", "bad")
	h.write("answer.txt", "42\n")
	h.git("add", "answer.txt")
	return h
}

// gateOf starts the gate of HEAD and returns what waits for its end.
func gateOf(t *testing.T, h *harness, env ...string) (wait func() (string, int)) {
	t.Helper()
	cmd := exec.Command(wardenBin, "run", "pre-push", "--local")
	cmd.Dir = h.dir
	cmd.Env = h.env(env...)
	var out strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill() })
	return func() (string, int) {
		_ = cmd.Wait()
		return out.String(), cmd.ProcessState.ExitCode()
	}
}

// TestE2E_GateJudgesItsOwnBuildWhileAHookRuns: a hook run in the same checkout
// builds other content while a gate is under way. The gate's verdict must be
// about the gate's commit.
func TestE2E_GateJudgesItsOwnBuildWhileAHookRuns(t *testing.T) {
	t.Parallel()
	sync := t.TempDir()
	started, proceed := filepath.Join(sync, "started"), filepath.Join(sync, "proceed")
	h := buildCacheRepo(t, "touch '"+started+"'; "+waitLoop("'"+started+"'", "'"+proceed+"'")+";")

	wait := gateOf(t, h)
	waitForFile(t, started)
	if out, code := h.warden("run", "pre-commit"); code != 0 {
		t.Fatalf("the staged content is good, its run exited %d:\n%s", code, out)
	}
	if err := os.WriteFile(proceed, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if out, code := wait(); code != 1 {
		t.Fatalf("the gate of a commit that fails its checks exited %d, want 1:\n%s", code, out)
	}
}

// TestE2E_GateJudgesItsOwnBuildAfterAWaitInTheQueue: the hook run comes and
// goes while the gate waits for its prefix, so the two never build at once.
func TestE2E_GateJudgesItsOwnBuildAfterAWaitInTheQueue(t *testing.T) {
	t.Parallel()
	sync := t.TempDir()
	started, proceed := filepath.Join(sync, "started"), filepath.Join(sync, "proceed")
	queue := filepath.Join(sync, "queue.sh")
	script := "#!/bin/sh\ntouch '" + started + "'\n" + waitLoop("'"+started+"'", "'"+proceed+"'") + "\nexec \"$@\"\n"
	if err := os.WriteFile(queue, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	conf := t.TempDir()
	if err := os.WriteFile(filepath.Join(conf, "config.yaml"), []byte("pre_push_prefix: ['"+queue+"']\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	h := buildCacheRepo(t, "true;")

	// This suite can itself run in a gate's step, where warden does not queue.
	wait := gateOf(t, h, "WARDEN_CONFIG_DIR="+conf, "WARDEN_HOOK=")
	waitForFile(t, started)
	if out, code := h.warden("run", "pre-commit"); code != 0 {
		t.Fatalf("the staged content is good, its run exited %d:\n%s", code, out)
	}
	if err := os.WriteFile(proceed, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if out, code := wait(); code != 1 {
		t.Fatalf("the gate of a commit that fails its checks exited %d, want 1:\n%s", code, out)
	}
}

// TestE2E_BuildCacheStaysWarmBetweenRuns is the other side: runs that do not
// overlap keep sharing the cache.
func TestE2E_BuildCacheStaysWarmBetweenRuns(t *testing.T) {
	t.Parallel()
	h := buildCacheRepo(t, "true;")
	for i := 0; i < 2; i++ {
		if out, code := h.warden("run", "pre-commit"); code != 0 {
			t.Fatalf("run %d exited %d:\n%s", i, code, out)
		}
		got, err := os.ReadFile(filepath.Join(h.dir, ".git", "warden", "build-cache", "cargo-target", "answer"))
		if err != nil || string(got) != "42\n" {
			t.Fatalf("run %d left %q, %v in the build cache, want its output", i, got, err)
		}
	}
	if out, code := gateOf(t, h)(); code != 1 {
		t.Fatalf("the gate after a finished hook run exited %d, want 1:\n%s", code, out)
	}
}

// TestE2E_GateJudgesItsOwnBuildAfterAKilledRun: a hook run is killed so hard
// that it cannot stop its build, which goes on and writes its output while the
// next gate is under way.
func TestE2E_GateJudgesItsOwnBuildAfterAKilledRun(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("a Windows child cannot keep its parent's file lock")
	}
	sync := t.TempDir()
	at := func(name string) string { return filepath.Join(sync, name) }
	touch := func(name string) {
		if err := os.WriteFile(at(name), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	h := buildCacheRepo(t, "touch '"+at("gate")+"'; "+waitLoop("'"+at("gate")+"'", "'"+at("gate-go")+"'")+";")
	// The hook run's build has read its source when warden is killed. It runs
	// as a child of the step's shell, as a compiler does.
	h.write("slow.sh", `read answer < answer.txt
touch '`+at("hook")+`'
`+waitLoop("'"+at("hook")+"'", "'"+at("hook-go")+"'")+`
echo "$answer" > "$CARGO_TARGET_DIR/answer"
touch '`+at("hook-done")+`'
sleep 1
`)
	config, err := os.ReadFile(filepath.Join(h.dir, ".warden.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	h.write(".warden.yaml", strings.Replace(string(config), "sh build.sh", "[ $WARDEN_HOOK = pre_push ] || sh slow.sh; sh build.sh", 1))
	h.git("add", "slow.sh", ".warden.yaml")

	hook := exec.Command(wardenBin, "run", "pre-commit")
	hook.Dir = h.dir
	hook.Env = h.env()
	if err := hook.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { touch("hook-go") }) // never leave the build behind
	waitForFile(t, at("hook"))
	if err := hook.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = hook.Wait()

	wait := gateOf(t, h)
	waitForFile(t, at("gate"))
	touch("hook-go")
	waitForFile(t, at("hook-done"))
	touch("gate-go")
	if out, code := wait(); code != 1 {
		t.Fatalf("the gate of a commit that fails its checks exited %d, want 1:\n%s", code, out)
	}

	// The build has written its output, and the cache is free again once the
	// last process of the killed run has ended, which is a moment later.
	for deadline := time.Now().Add(time.Minute); ; time.Sleep(100 * time.Millisecond) {
		out, code := gateOf(t, h)()
		if code != 1 {
			t.Fatalf("the gate after the build ended exited %d, want 1:\n%s", code, out)
		}
		if !strings.Contains(out, "builds without it") {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the cache is still held a minute after the build ended:\n%s", out)
		}
	}
}
