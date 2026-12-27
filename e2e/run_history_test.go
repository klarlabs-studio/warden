//go:build unix

package e2e

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// historyRepo is a repository gated by config, for a user with these settings.
func historyRepo(t *testing.T, config, settings string) (g *goldenRepo, env []string, file string) {
	t.Helper()
	g = newGoldenRepoNoRemote(t)
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte(settings), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(g.dir, ".warden.yaml"), []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	g.git("add", ".warden.yaml")
	g.git("commit", "--no-verify", "-m", "gate")
	return g, []string{"WARDEN_CONFIG_DIR=" + dir}, filepath.Join(g.dir, ".git", "warden", "history.jsonl")
}

func historyLines(t *testing.T, file string) []map[string]any {
	t.Helper()
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatalf("no history: %v", err)
	}
	var out []map[string]any
	for line := range strings.Lines(string(data)) {
		var entry map[string]any
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatalf("%v: %s", err, line)
		}
		out = append(out, entry)
	}
	return out
}

const secretWord = "hunter2-in-the-output"

// One line per run, whatever its result, and nothing in it but times, results
// and step names.
func TestE2E_RunHistoryAndReport(t *testing.T) {
	t.Parallel()
	g, env, file := historyRepo(t, "steps:\n  pre_commit: [unit]\n  pre_push: [unit]\ncommands:\n  unit: \"echo "+secretWord+"; test ! -e broken-file\"\n", "")
	if out, code := g.wardenEnv(env, "run", "pre-commit"); code != 0 {
		t.Fatalf("pass: %d\n%s", code, out)
	}
	if err := os.WriteFile(filepath.Join(g.dir, "broken-file"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	g.git("add", "broken-file")
	for range 2 {
		if out, code := g.wardenEnv(env, "run", "pre-commit"); code != 1 {
			t.Fatalf("fail: %d\n%s", code, out)
		}
	}
	lines := historyLines(t, file)
	if len(lines) != 3 {
		t.Fatalf("%d lines, want 3", len(lines))
	}
	for i, want := range []string{"pass", "fail", "fail"} {
		if lines[i]["result"] != want || lines[i]["hook"] != "pre-commit" {
			t.Errorf("line %d: %v", i, lines[i])
		}
	}
	if lines[1]["tree"] != lines[2]["tree"] || lines[0]["tree"] == lines[1]["tree"] || lines[0]["tree"] == "" {
		t.Error("the tree does not tell the same content from another")
	}
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	for _, private := range []string{secretWord, "broken-file", g.dir, "main", "echo"} {
		if strings.Contains(string(data), private) {
			t.Errorf("the history holds %q:\n%s", private, data)
		}
	}
	if fi, err := os.Stat(file); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("mode %v, %v", fi.Mode(), err)
	}

	out, code := g.wardenEnv(env, "report")
	if code != 0 {
		t.Fatalf("report: %d\n%s", code, out)
	}
	for _, want := range []string{"3 runs", "unit", "2 failures", "repeated", "local, not signed"} {
		if !strings.Contains(out, want) {
			t.Errorf("the report does not say %q:\n%s", want, out)
		}
	}
	if out, code := g.wardenEnv(env, "clean"); code != 0 || !strings.Contains(out, "run history") {
		t.Errorf("clean: %d\n%s", code, out)
	}
	if _, err := os.Stat(file); !os.IsNotExist(err) {
		t.Errorf("clean left the history: %v", err)
	}
}

// Somebody else holding the lock for ever costs the shortening, never time
// and never the line.
func TestE2E_RunHistoryNeverWaitsForTheLock(t *testing.T) {
	g, env, file := historyRepo(t, "steps:\n  pre_commit: [unit]\ncommands:\n  unit: \"true\"\n", "")
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		t.Fatal(err)
	}
	lock, err := os.OpenFile(filepath.Join(filepath.Dir(file), "history.lock"), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lock.Close() }()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if out, code := g.wardenEnv(env, "run", "pre-commit"); code != 0 {
		t.Fatalf("run: %d\n%s", code, out)
	}
	if took := time.Since(start); took > 20*time.Second {
		t.Errorf("the run took %v: it waited for the lock", took)
	}
	if n := len(historyLines(t, file)); n != 1 {
		t.Errorf("%d lines, want 1", n)
	}
}

// A history that cannot be written changes no result, and is one notice. A
// pipe in its place must not hang the run either.
func TestE2E_RunHistoryThatCannotBeWritten(t *testing.T) {
	t.Parallel()
	g, env, file := historyRepo(t, "steps:\n  pre_commit: [unit]\ncommands:\n  unit: \"true\"\n", "")
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(file, 0o600); err != nil {
		t.Fatal(err)
	}
	out, code := g.wardenEnv(env, "run", "pre-commit")
	if code != 0 || strings.Count(out, "run history") != 1 {
		t.Errorf("exit %d, want 0 and one notice:\n%s", code, out)
	}
}

// #589: the history is the clone's. The runs of a linked worktree are in it,
// also after the worktree is gone.
func TestE2E_RunHistoryIsTheClones(t *testing.T) {
	t.Parallel()
	g, env, file := historyRepo(t, "steps:\n  pre_commit: [unit]\ncommands:\n  unit: \"true\"\n", "")
	linked := &goldenRepo{t: t, dir: filepath.Join(t.TempDir(), "linked")}
	g.git("worktree", "add", "-q", "--detach", linked.dir)
	for _, in := range []*goldenRepo{g, linked} {
		if out, code := in.wardenEnv(env, "run", "pre-commit"); code != 0 {
			t.Fatalf("gate: %d\n%s", code, out)
		}
	}
	for _, in := range []*goldenRepo{g, linked} {
		if out, code := in.wardenEnv(env, "report"); code != 0 || !strings.Contains(out, "2 runs") {
			t.Errorf("report: %d, want both runs\n%s", code, out)
		}
	}
	g.git("worktree", "remove", "--force", linked.dir)
	if out, code := g.wardenEnv(env, "report"); code != 0 || !strings.Contains(out, "2 runs") {
		t.Errorf("report without the worktree: %d, want both runs\n%s", code, out)
	}
	if lines := historyLines(t, file); len(lines) != 2 {
		t.Errorf("%d lines in the clone's history", len(lines))
	}
}

// An interrupted run ends as before, and leaves its line.
func TestE2E_RunHistoryOfAnInterruptedRun(t *testing.T) {
	up := filepath.Join(t.TempDir(), "up")
	g, env, file := historyRepo(t, "steps:\n  pre_commit: [slow]\ncommands:\n  slow: \": > '"+up+"'; sleep 60\"\n", "")
	cmd := exec.Command(wardenBin, "run", "pre-commit")
	cmd.Dir = g.dir
	cmd.Env = append(hookEnv(), env...)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	for range 300 {
		if _, err := os.Stat(up); err == nil {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	start := time.Now()
	if err := cmd.Process.Signal(os.Interrupt); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err == nil {
		t.Error("an interrupted run must fail")
	}
	if took := time.Since(start); took > 10*time.Second {
		t.Errorf("the run ended %v after the interrupt", took)
	}
	if lines := historyLines(t, file); len(lines) != 1 || lines[0]["result"] != "interrupted" {
		t.Errorf("history: %v", lines)
	}
}

// It is on for a user who set nothing (the owner's decision D5), and `history:
// false` in the user's own file switches it off.
func TestE2E_RunHistoryIsOnUnlessSwitchedOff(t *testing.T) {
	t.Parallel()
	g, env, file := historyRepo(t, "steps:\n  pre_commit: [unit]\ncommands:\n  unit: \"true\"\n", "history: false\n")
	if out, code := g.wardenEnv(env, "run", "pre-commit"); code != 0 {
		t.Fatalf("run: %d\n%s", code, out)
	}
	if _, err := os.Stat(file); !os.IsNotExist(err) {
		t.Errorf("switched off, and a history was written: %v", err)
	}
	if out, code := g.wardenEnv(env, "report"); code != 0 || !strings.Contains(out, "history is off") {
		t.Errorf("report: %d\n%s", code, out)
	}
	if out, code := g.warden("run", "pre-commit"); code != 0 {
		t.Fatalf("run: %d\n%s", code, out)
	}
	if n := len(historyLines(t, file)); n != 1 {
		t.Errorf("%d lines for a user who set nothing, want 1", n)
	}
}
