package e2e

import (
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// #559: warden next to a hook that is already there. The scenarios use the
// real shim, the real git and, for the case people cannot start without, the
// real git-lfs. They assert what is on the remote and on disk, not only exit
// codes.

const keptName = "pre-push.before-warden"

// recorder is a pre-push hook that logs its arguments, its stdin and warden's
// variables, and then ends with the status in its .exit file.
func recorder(log string) string {
	return "#!/bin/sh\n" +
		"{ echo \"args $*\"; sed 's/^/ref /'; env | grep '^WARDEN_' | sed 's/^/leak /'; } >> '" + log + "'\n" +
		"if [ -e '" + log + ".exit' ]; then exit \"$(cat '" + log + ".exit')\"; fi\nexit 0\n"
}

// existingHook puts body in place as the repository's own hook and arms
// warden next to it.
func existingHook(t *testing.T, h *harness, hook, body string) {
	t.Helper()
	if out, code := h.warden("hooks", "disable", hook); code != 0 {
		t.Fatalf("disable: %d %s", code, out)
	}
	if err := os.WriteFile(shimPath(h, hook), []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	if out, code := h.warden("hooks", "enable", hook, "--pin", e2ePin); code == 0 || !strings.Contains(out, "--keep-existing") {
		t.Fatalf("without the flag warden must refuse and name it: %d %s", code, out)
	}
	if got := readFile(t, shimPath(h, hook)); got != body {
		t.Fatalf("a refusal changed the hook:\n%s", got)
	}
	if out, code := h.warden("hooks", "enable", hook, "--pin", e2ePin, "--keep-existing"); code != 0 {
		t.Fatalf("enable --keep-existing: %d %s", code, out)
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func takeLog(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	_ = os.Remove(path)
	return string(data)
}

func (h *harness) commitFile(name, content string) string {
	h.t.Helper()
	h.write(name, content)
	h.git("add", name)
	h.git("commit", "--no-verify", "-m", "change "+name)
	return strings.TrimSpace(gitOut(h.t, h.dir, "rev-parse", "HEAD"))
}

func remoteRef(t *testing.T, remote, ref string) string {
	t.Helper()
	out, _ := exec.Command("git", "-C", remote, "rev-parse", "-q", "--verify", ref).Output()
	return strings.TrimSpace(string(out))
}

// git's own push: warden first, then the hook with git's arguments and refs.
func TestE2E_ExistingPrePushHookRunsAfterTheGate(t *testing.T) {
	t.Parallel()
	h, remote := pushRepo(t)
	log := filepath.Join(t.TempDir(), "hook.log")
	existingHook(t, h, "pre-push", recorder(log))
	before := remoteRef(t, remote, "refs/heads/main")

	head := h.commitFile("one.txt", "1\n")
	out, code := h.gitTry("push", "origin", "main")
	if code != 0 {
		t.Fatalf("push: %d\n%s", code, out)
	}
	got := takeLog(t, log)
	if want := "args origin " + remote + "\nref refs/heads/main " + head + " refs/heads/main " + before + "\n"; got != want {
		t.Errorf("the hook saw\n%q\nwant\n%q", got, want)
	}
	if remoteRef(t, remote, "refs/heads/main") != head {
		t.Error("the push did not land")
	}

	// The gate fails: the hook never runs, so nothing it would send leaves.
	h.write(".warden.yaml", strings.Replace(cfgLintTestPass, "\"true\"", "\"false\"", 1))
	h.git("add", ".warden.yaml")
	h.git("commit", "--no-verify", "-m", "a failing gate")
	if out, code := h.gitTry("push", "origin", "main"); code == 0 {
		t.Fatalf("a failing gate must stop the push:\n%s", out)
	}
	if got := takeLog(t, log); got != "" {
		t.Errorf("the hook ran although the gate failed:\n%s", got)
	}
	h.git("reset", "--hard", "HEAD~1")

	// The hook fails: nothing is pushed, and nothing says it was.
	h.commitFile("two.txt", "2\n")
	if err := os.WriteFile(log+".exit", []byte("7"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, code = h.gitTry("push", "origin", "main")
	if code == 0 || remoteRef(t, remote, "refs/heads/main") != head {
		t.Fatalf("a failing hook must stop the push: %d\n%s", code, out)
	}
	if !strings.Contains(out, "existing pre-push hook") || !strings.Contains(out, "exit 7") {
		t.Errorf("the output must name the hook and its exit:\n%s", out)
	}
	for _, lie := range []string{"git pushes it now", "git is completing the push", "warden: pushed", "already pushed"} {
		if strings.Contains(out, lie) {
			t.Errorf("nothing was pushed, and the output says %q:\n%s", lie, out)
		}
	}
	// The retry reuses the pass (ADR 0016) and still runs the hook.
	_ = os.Remove(log + ".exit")
	takeLog(t, log)
	out, code = h.gitTry("push", "origin", "main")
	if code != 0 || !strings.Contains(out, "reused") || takeLog(t, log) == "" {
		t.Errorf("the retry must reuse the gate and run the hook: %d\n%s", code, out)
	}

	// A tag moves no branch: no gate, but the hook runs as git would run it.
	h.git("tag", "--no-sign", "v1")
	if out, code := h.gitTry("push", "origin", "v1"); code != 0 {
		t.Fatalf("tag push: %d %s", code, out)
	}
	if got := takeLog(t, log); !strings.Contains(got, "ref refs/tags/v1 ") {
		t.Errorf("the hook did not see the tag: %q", got)
	}
}

// warden's own push, which git runs no hook for: the kept hook runs before
// it, with the commit that is really pushed.
func TestE2E_ExistingPrePushHookRunsBeforeWardensOwnPush(t *testing.T) {
	t.Parallel()
	h, remote := pushRepo(t)
	log := filepath.Join(t.TempDir(), "hook.log")
	existingHook(t, h, "pre-push", recorder(log))
	old := publishFeature(t, h)
	h.git("commit", "--amend", "--no-verify", "-m", "feature one, reworded")
	head := strings.TrimSpace(gitOut(t, h.dir, "rev-parse", "HEAD"))

	if err := os.WriteFile(log+".exit", []byte("1"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, code := h.gitTry("push", "--force-with-lease", "origin", "feature")
	if code == 0 || remoteFeature(t, remote) != old {
		t.Fatalf("a failing hook must stop warden's own push: %d\n%s", code, out)
	}
	if strings.Contains(out, "warden: pushed") || strings.Contains(out, "already pushed") {
		t.Errorf("nothing was pushed, and the output says so:\n%s", out)
	}
	_ = os.Remove(log + ".exit")
	takeLog(t, log)

	out, _ = h.gitTry("push", "--force-with-lease", "origin", "feature")
	if remoteFeature(t, remote) != head || !strings.Contains(out, "warden: pushed") {
		t.Fatalf("warden did not push:\n%s", out)
	}
	if got, want := takeLog(t, log), "args origin "+remote+"\nref refs/heads/feature "+head+" refs/heads/feature "+old+"\n"; got != want {
		t.Errorf("the hook saw\n%q\nwant\n%q", got, want)
	}
}

// The existing pre-commit hook runs first: what it stages is what is checked.
func TestE2E_ExistingPreCommitHookRunsFirst(t *testing.T) {
	t.Parallel()
	h, _ := pushRepo(t)
	h.write(".warden.yaml", "commands: { lint: \"! grep -q dirty f.txt\" }\nsteps: { pre_commit: [lint], pre_push: [lint] }\n")
	h.write("f.txt", "clean\n")
	h.git("add", ".")
	h.git("commit", "--no-verify", "-m", "a lint that refuses dirty")
	existingHook(t, h, "pre-commit", "#!/bin/sh\nprintf 'clean, formatted\\n' > f.txt && git add f.txt\n")
	h.write("f.txt", "dirty\n")
	h.git("add", "f.txt")
	if out, code := h.gitTry("commit", "-m", "formatted by the hook"); code != 0 {
		t.Fatalf("commit: %d\n%s", code, out)
	}
	if got := gitOut(t, h.dir, "show", "HEAD:f.txt"); !strings.HasPrefix(got, "clean, formatted") {
		t.Errorf("committed %q", got)
	}
	if err := os.WriteFile(shimPath(h, "pre-commit")+".before-warden", []byte("#!/bin/sh\nexit 3\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	h.write("f.txt", "clean again\n")
	h.git("add", "f.txt")
	out, code := h.gitTry("commit", "-m", "must not exist")
	if code == 0 || !strings.Contains(out, "existing pre-commit hook") || strings.Contains(out, "pre-commit passed") {
		t.Fatalf("a failing hook must stop the commit: %d\n%s", code, out)
	}
}

// Linked worktrees share one hooks directory: arming and disabling from one
// of them restores the very file, and a push from it runs both.
func TestE2E_ExistingHookFromALinkedWorktree(t *testing.T) {
	t.Parallel()
	h, remote := pushRepo(t)
	log := filepath.Join(t.TempDir(), "hook.log")
	body := recorder(log)
	linked := &harness{t: t, dir: filepath.Join(t.TempDir(), "linked")}
	h.git("worktree", "add", "-b", "side", linked.dir)
	if out, code := h.warden("hooks", "disable", "pre-push"); code != 0 {
		t.Fatalf("disable: %s", out)
	}
	path := shimPath(h, "pre-push")
	if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o700); err != nil {
		t.Fatal(err)
	}
	if out, code := linked.warden("init", "--pin", e2ePin, "--keep-existing"); code != 0 {
		t.Fatalf("init from the linked worktree: %d %s", code, out)
	}
	if out, _ := h.warden("status"); !strings.Contains(out, "existing hook") {
		t.Errorf("status does not name the existing hook:\n%s", out)
	}
	head := linked.commitFile("side.txt", "s\n")
	if out, code := linked.gitTry("push", "origin", "side"); code != 0 {
		t.Fatalf("push from the linked worktree: %d\n%s", code, out)
	}
	if remoteRef(t, remote, "refs/heads/side") != head || !strings.Contains(takeLog(t, log), head) {
		t.Error("the push from the linked worktree did not run the hook")
	}
	if out, code := linked.warden("hooks", "disable", "pre-push"); code != 0 {
		t.Fatalf("disable from the linked worktree: %d %s", code, out)
	}
	fi, err := os.Stat(path)
	if err != nil || fi.Mode().Perm() != 0o700 || readFile(t, path) != body {
		t.Errorf("the old hook is not back as it was: %v %v", fi, err)
	}
	if _, err := os.Lstat(filepath.Join(filepath.Dir(path), keptName)); !os.IsNotExist(err) {
		t.Errorf("the kept copy is still there: %v", err)
	}
}

// Interrupting ends the hook and everything it started, and pushes nothing.
func TestE2E_InterruptEndsTheExistingHook(t *testing.T) {
	t.Parallel()
	h, remote := pushRepo(t)
	dir := t.TempDir()
	started, late := filepath.Join(dir, "started"), filepath.Join(dir, "late")
	existingHook(t, h, "pre-push", "#!/bin/sh\n(sleep 6; echo alive > '"+late+"') &\necho up > '"+started+"'\nwait\n")
	before := remoteRef(t, remote, "refs/heads/main")
	head := h.commitFile("one.txt", "1\n")

	cmd := exec.Command(wardenBin, "run", "pre-push", "--existing-hook", filepath.Join(filepath.Dir(shimPath(h, "pre-push")), keptName), "--", "origin", remote)
	cmd.Dir = h.dir
	cmd.Env = append(hookEnv(), "WARDEN_CONFIG_DIR="+t.TempDir())
	cmd.Stdin = strings.NewReader("refs/heads/main " + head + " refs/heads/main " + before + "\n")
	var out strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(60 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		if _, err := os.Stat(started); err == nil {
			break
		}
		if time.Now().After(deadline) {
			_ = cmd.Process.Kill()
			t.Fatalf("the hook never started:\n%s", out.String())
		}
	}
	_ = cmd.Process.Signal(os.Interrupt)
	if err := cmd.Wait(); err == nil {
		t.Errorf("an interrupted run must not exit 0:\n%s", out.String())
	}
	time.Sleep(7 * time.Second)
	if _, err := os.Stat(late); !os.IsNotExist(err) {
		t.Error("a child of the hook outlived the interrupt")
	}
	if strings.Contains(out.String(), "git pushes it now") {
		t.Errorf("an interrupted run says it pushes:\n%s", out.String())
	}
}

// The real thing: an LFS object arrives with git's push and with warden's own
// push, and does not leave when the gate fails. git-lfs is required, not
// optional: a skip here would read as a pass.
func TestE2E_GitLFSNextToWarden(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("git-lfs"); err != nil {
		t.Fatal("git-lfs is not on PATH; this scenario proves that warden works next to it")
	}
	h, remote := pushRepo(t)
	if out, code := h.warden("hooks", "disable", "pre-push"); code != 0 {
		t.Fatalf("disable: %s", out)
	}
	h.git("lfs", "install", "--local")
	h.git("config", "lfs.url", "file://"+remote)
	original := readFile(t, shimPath(h, "pre-push"))
	if !strings.Contains(original, "git lfs pre-push") {
		t.Fatalf("not the hook of git-lfs:\n%s", original)
	}
	if out, code := h.warden("init", "--pin", e2ePin, "--keep-existing"); code != 0 {
		t.Fatalf("init: %d %s", code, out)
	}
	h.git("switch", "-c", "feature")
	h.git("lfs", "track", "*.bin")
	h.git("add", ".gitattributes")
	object := func(rev string) string {
		t.Helper()
		for line := range strings.Lines(gitOut(t, h.dir, "show", rev+":big.bin")) {
			if oid, ok := strings.CutPrefix(strings.TrimSpace(line), "oid sha256:"); ok {
				return filepath.Join(remote, "lfs", "objects", oid[:2], oid[2:4], oid)
			}
		}
		t.Fatal("big.bin is not an LFS pointer")
		return ""
	}

	h.commitFile("big.bin", "first content\n")
	if out, code := h.gitTry("push", "-u", "origin", "feature"); code != 0 {
		t.Fatalf("push: %d\n%s", code, out)
	}
	if got := readFile(t, object("HEAD")); got != "first content\n" {
		t.Errorf("object on the remote: %q", got)
	}

	h.write("big.bin", "second content\n")
	h.git("add", "big.bin")
	h.git("commit", "--amend", "--no-verify", "-m", "rewritten")
	out, _ := h.gitTry("push", "--force-with-lease", "origin", "feature")
	if !strings.Contains(out, "warden: pushed") {
		t.Fatalf("the fixture is wrong: warden did not push itself:\n%s", out)
	}
	if got := readFile(t, object("HEAD")); got != "second content\n" {
		t.Errorf("object on the remote after warden's own push: %q", got)
	}

	h.write(".warden.yaml", strings.Replace(cfgLintTestPass, "\"true\"", "\"false\"", 1))
	h.git("add", ".warden.yaml")
	h.commitFile("big.bin", "must stay here\n")
	if out, code := h.gitTry("push", "origin", "feature"); code == 0 {
		t.Fatalf("a failing gate must stop the push:\n%s", out)
	}
	if _, err := os.Stat(object("HEAD")); !os.IsNotExist(err) {
		t.Errorf("an object left the machine although the gate failed: %v", err)
	}

	if out, code := h.warden("hooks", "disable", "pre-push"); code != 0 {
		t.Fatalf("disable: %s", out)
	}
	if got := readFile(t, shimPath(h, "pre-push")); got != original {
		t.Errorf("the hook of git-lfs is not back:\n%s", got)
	}
}

// onTerminal runs git push on a pseudo-terminal, waits until the transcript
// shows prompt, types keys and returns the whole transcript.
func (h *harness) onTerminal(prompt, keys string) string {
	h.t.Helper()
	if _, err := exec.LookPath("script"); err != nil {
		h.t.Fatal("script(1) is needed to provide a terminal")
	}
	inner := "git push origin main; echo push-exit=$?"
	args := []string{"-qec", inner, "/dev/null"}
	if runtime.GOOS == "darwin" || strings.HasSuffix(runtime.GOOS, "bsd") {
		args = []string{"-q", "/dev/null", "sh", "-c", inner}
	}
	ctx, cancel := context.WithTimeout(h.t.Context(), 90*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "script", args...)
	cmd.Dir = h.dir
	cmd.Env = append(hookEnv(), "WARDEN_CONFIG_DIR="+h.t.TempDir())
	stdin, err := cmd.StdinPipe()
	if err != nil {
		h.t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		h.t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		h.t.Fatal(err)
	}
	var seen strings.Builder
	buf, typed := make([]byte, 4096), false
	for {
		n, err := stdout.Read(buf)
		seen.Write(buf[:n])
		if !typed && strings.Contains(seen.String(), prompt) {
			typed = true
			time.Sleep(300 * time.Millisecond) // the hook is reading by now
			_, _ = io.WriteString(stdin, keys)
		}
		if err != nil {
			break
		}
	}
	_ = stdin.Close()
	_ = cmd.Wait()
	if ctx.Err() != nil || !typed {
		h.t.Fatalf("the push hung or never asked:\n%s", seen.String())
	}
	return seen.String()
}

// On a terminal the hook can ask, as git-lfs does for a password, and Ctrl-C
// ends it with everything it started.
func TestE2E_ExistingHookOnATerminal(t *testing.T) {
	h, remote := pushRepo(t)
	dir := t.TempDir()
	answer, late := filepath.Join(dir, "answer"), filepath.Join(dir, "late")
	existingHook(t, h, "pre-push", "#!/bin/sh\n(sleep 4; echo alive > '"+late+"') &\nbg=$!\n"+
		"printf 'password? ' > /dev/tty\nread a < /dev/tty\nprintf '%s' \"$a\" > '"+answer+"'\nkill $bg\n")
	head := h.commitFile("one.txt", "1\n")
	if out := h.onTerminal("password? ", "secret\n"); !strings.Contains(out, "push-exit=0") {
		t.Fatalf("push:\n%s", out)
	}
	if got := readFile(t, answer); got != "secret" || remoteRef(t, remote, "refs/heads/main") != head {
		t.Errorf("the hook read %q", got)
	}

	h.commitFile("two.txt", "2\n")
	_ = os.Remove(answer)
	out := h.onTerminal("password? ", "\x03")
	time.Sleep(5 * time.Second)
	if _, err := os.Stat(late); !os.IsNotExist(err) {
		t.Error("a child of the hook outlived Ctrl-C")
	}
	if got := remoteRef(t, remote, "refs/heads/main"); got != head {
		t.Errorf("Ctrl-C did not stop the push:\n%s", out)
	}
}
