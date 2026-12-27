package e2e

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"go.klarlabs.de/warden/internal/domain"
)

// runnerProgram writes a program outside the repository that prints what, and
// names it in the clone's own git config.
func (s *squashRepo) runnerProgram(what string) (rewrite func(string)) {
	s.t.Helper()
	path := filepath.Join(s.t.TempDir(), "runner-id")
	rewrite = func(script string) {
		if err := os.WriteFile(path, []byte("#!/bin/sh\n"+script+"\n"), 0o755); err != nil {
			s.t.Fatal(err)
		}
	}
	rewrite("echo " + what)
	s.git("config", "--local", "warden.runnerCommand", path)
	return rewrite
}

// scopeOf is the runner in the tree scope of rev's note, "" without a scope.
func (s *squashRepo) scopeOf(rev string) string {
	s.t.Helper()
	return s.scopeIn(s.noteOf(rev))
}

func (s *squashRepo) scopeIn(note string) string {
	s.t.Helper()
	var rec domain.RunRecord
	if err := json.Unmarshal([]byte(note), &rec); err != nil {
		s.t.Fatal(err)
	}
	if rec.TreeScope == nil {
		return ""
	}
	return rec.TreeScope.Fingerprint.Runner
}

// The setting does what --proof-key tree --runner ID does, for the plain gate
// the managed hook runs and for reattest.
func TestGoldenFleet_ARunnerCommandGivesEveryPushATreeScope(t *testing.T) {
	t.Parallel()
	config := "hooks: { pre_push: true }\nsteps: { pre_push: [lint, msg] }\ntrusted_keys: [\"{{KEY}}\"]\n" +
		"commands:\n  lint: \"true\"\n  msg: \"git log -1 --format=%s | grep -q .\"\nrules: []\n"
	s, _, _ := newSquashRepo(t, config)
	rewrite := s.runnerProgram("rustc 1.90")

	head := func(name string) string {
		s.git("checkout", "-q", "-b", name)
		s.git("commit", "--allow-empty", "--no-verify", "-q", "-m", "feat: "+name)
		if err := os.WriteFile(filepath.Join(s.dir, name), []byte(name), 0o600); err != nil {
			t.Fatal(err)
		}
		s.git("add", name)
		s.git("commit", "--no-verify", "-q", "-m", "feat: "+name)
		return s.revParse("HEAD")
	}
	merge := func(name string) string {
		s.git("checkout", "-q", "main")
		s.git("merge", "-q", "--no-ff", "-m", "merge "+name, name)
		s.git("push", "--no-verify", "-q", "origin", "main")
		return s.revParse("HEAD")
	}

	one := head("one")
	if out, code := s.run("run", "pre-push"); code != 0 {
		t.Fatalf("gate: %d\n%s", code, out)
	}
	if got := s.scopeOf(one); !strings.HasPrefix(got, "sha256:") {
		t.Fatalf("the note's runner is %q, want a digest of what the program printed", got)
	}
	if strings.Contains(s.noteOf(one), "rustc") {
		t.Error("the note is public and must not carry the program's words")
	}
	if out, code := s.run("reattest", "--commit", merge("one")); code != 0 || !strings.Contains(out, "re-ran msg") {
		t.Errorf("reattest without --runner: %d\n%s", code, out)
	}
	if out, _ := s.run("doctor", "--ci"); !strings.Contains(out, "runner-id") || !strings.Contains(out, s.scopeOf(one)) || strings.Contains(out, "rustc") {
		t.Errorf("doctor has to name the setting and its last digest, and not the program's words:\n%s", out)
	}

	// Another toolchain between the gate and the merge: nothing is carried.
	head("two")
	if out, code := s.run("run", "pre-push"); code != 0 {
		t.Fatalf("gate: %d\n%s", code, out)
	}
	rewrite("echo rustc 1.91")
	if out, code := s.run("reattest", "--commit", merge("two")); code != 1 || !strings.Contains(out, "runner") {
		t.Errorf("reattest after an upgrade: %d, want a refusal that names the runner\n%s", code, out)
	}

	// A program that fails costs the scope, never the gate.
	three := head("three")
	rewrite("echo token-1234 >&2; exit 3")
	if out, code := s.run("run", "pre-push"); code != 0 || !strings.Contains(out, "run it yourself") || strings.Contains(out, "token") || s.scopeOf(three) != "" {
		t.Errorf("gate with a failing program: %d, runner %q\n%s", code, s.scopeOf(three), out)
	}

	// A script of the repository, named from a linked worktree: it lies in the
	// main one. The gate passes, without a scope.
	script := filepath.Join(s.dir, "runner.sh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\necho trust me\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	s.git("config", "--local", "warden.runnerCommand", script)
	linked := &squashRepo{goldenRepo: &goldenRepo{t: t, dir: filepath.Join(t.TempDir(), "linked")}, keyDir: s.keyDir}
	s.git("worktree", "add", "-q", "-b", "four", linked.dir)
	linked.git("commit", "--allow-empty", "--no-verify", "-q", "-m", "feat: four")
	if out, code := linked.run("run", "pre-push"); code != 0 || !strings.Contains(out, "inside this repository") || linked.scopeOf("HEAD") != "" {
		t.Errorf("gate with a script of the repository: %d\n%s", code, out)
	}
}

// Which tools run can depend on the commit: rustup reads the version from a file
// in the tree. A re-attestation asks in the tree of the commit it is for, not in
// the checkout, which can be on another one.
func TestGoldenFleet_AReattestationAsksInTheTargetsTree(t *testing.T) {
	t.Parallel()
	config := "hooks: { pre_push: true }\nsteps: { pre_push: [lint, msg] }\ntrusted_keys: [\"{{KEY}}\"]\n" +
		"commands:\n  lint: \"true\"\n  msg: \"git log -1 --format=%s | grep -q .\"\nrules: []\n"
	s, _, _ := newSquashRepo(t, config)
	rewrite := s.runnerProgram("unused")
	rewrite("cat toolchain")
	toolchain := func(version string) {
		if err := os.WriteFile(filepath.Join(s.dir, "toolchain"), []byte(version), 0o600); err != nil {
			t.Fatal(err)
		}
		s.git("add", "toolchain")
		s.git("commit", "--no-verify", "-q", "-m", "feat: toolchain "+version)
	}
	s.git("checkout", "-q", "-b", "one")
	toolchain("1.90")
	if out, code := s.run("run", "pre-push"); code != 0 || s.scopeOf("HEAD") == "" {
		t.Fatalf("gate: %d\n%s", code, out)
	}
	s.git("checkout", "-q", "main")
	s.git("merge", "-q", "--no-ff", "-m", "merge one", "one")
	s.git("push", "--no-verify", "-q", "origin", "main")
	merge := s.revParse("HEAD")

	s.git("checkout", "-q", "-b", "later")
	toolchain("1.91")
	if out, code := s.run("reattest", "--commit", merge); code != 0 || !strings.Contains(out, "re-ran msg") {
		t.Errorf("reattest from a checkout with another toolchain: %d\n%s", code, out)
	}
}

// onTerminal runs warden on a terminal of its own, where a push gate is shown
// live.
func (s *squashRepo) onTerminal(args ...string) (string, int) {
	s.t.Helper()
	script, err := exec.LookPath("script")
	if err != nil {
		s.t.Skip("no script(1) here to make a terminal")
	}
	line := append([]string{"-q", "/dev/null", wardenBin}, args...)
	if runtime.GOOS == "linux" {
		line = []string{"-qec", "'" + strings.Join(append([]string{wardenBin}, args...), "' '") + "'", "/dev/null"}
	}
	cmd := exec.Command(script, line...)
	cmd.Dir, cmd.Env = s.dir, append(hookEnv(), "WARDEN_CONFIG_DIR="+s.keyDir, "TERM=xterm")
	keys, err := cmd.StdinPipe() // nobody types, and nothing says that the input is over
	if err != nil {
		s.t.Fatal(err)
	}
	defer func() { _ = keys.Close() }()
	out, _ := cmd.CombinedOutput()
	return string(out), cmd.ProcessState.ExitCode()
}

// --proof-key wins over the setting on a terminal too.
func TestGoldenFleet_TheProofKeyFlagWinsOnATerminal(t *testing.T) {
	t.Parallel()
	s, _, _ := newSquashRepo(t, "hooks: { pre_push: true }\nsteps: { pre_push: [lint] }\ntrusted_keys: [\"{{KEY}}\"]\ncommands: { lint: \"true\" }\nrules: []\n")
	s.runnerProgram("rustc 1.90")
	s.git("checkout", "-q", "-b", "one")
	for _, tc := range []struct {
		args   []string
		scoped bool
	}{{[]string{"run", "pre-push"}, true}, {[]string{"run", "pre-push", "--proof-key", "commit"}, false}} {
		s.git("commit", "--allow-empty", "--no-verify", "-q", "-m", "feat: next")
		out, code := s.onTerminal(tc.args...)
		if !strings.Contains(out, "\x1b[") {
			t.Fatalf("%v: that was no terminal (%d)\n%s", tc.args, code, out)
		}
		// A gate by hand keeps its note in this clone.
		if got := s.scopeIn(s.gitOut("notes", "--ref=warden-local", "show", "HEAD")); (got != "") != tc.scoped {
			t.Errorf("%v: exit %d, runner %q, want a tree scope: %v\n%s", tc.args, code, got, tc.scoped, out)
		}
	}
}

// The program is asked in a checkout of its own: what it leaves there reaches
// neither the checks nor the user's files.
func TestGoldenFleet_TheRunnersProgramTouchesNoCheckedTree(t *testing.T) {
	t.Parallel()
	s, _, _ := newSquashRepo(t, "hooks: { pre_push: true }\nsteps: { pre_push: [clean] }\ntrusted_keys: [\"{{KEY}}\"]\n"+
		"commands:\n  clean: \"test ! -e left-behind && ! grep -q '^# touched' .warden.yaml\"\nrules: []\n")
	rewrite := s.runnerProgram("unused")
	rewrite("test -f .warden.yaml || exit 3; echo x > left-behind; echo '# touched' >> .warden.yaml; echo rustc 1.90")
	s.git("checkout", "-q", "-b", "one")
	s.git("commit", "--allow-empty", "--no-verify", "-q", "-m", "feat: one")
	if out, code := s.run("run", "pre-push"); code != 0 || s.scopeOf("HEAD") == "" {
		t.Errorf("gate: %d\n%s", code, out)
	}
	if _, err := os.Stat(filepath.Join(s.dir, "left-behind")); err == nil {
		t.Error("the program ran in the user's checkout")
	}
}
