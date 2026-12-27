package e2e

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// systemPrograms is a PATH with warden and what the system itself brings, and
// nothing else: no scanner, queue, builder or agent of any other tool.
func systemPrograms(t *testing.T) string {
	t.Helper()
	const system = "/usr/bin:/bin"
	for _, dir := range strings.Split(system, ":") {
		for _, tool := range []string{"nox", "kiln", "netrun", "vee", "mnemos", "relicta", "warden"} {
			if _, err := os.Stat(filepath.Join(dir, tool)); err == nil {
				t.Fatalf("%s has %s, so this test would prove nothing", dir, tool)
			}
		}
	}
	bin := t.TempDir()
	if err := os.Symlink(wardenBin, filepath.Join(bin, "warden")); err != nil {
		t.Fatal(err)
	}
	return bin + ":" + system
}

// standalone runs programs in one repository with a given PATH and a home of
// its own.
type standalone struct {
	t         *testing.T
	dir, home string
	path      string
}

func (s standalone) run(name string, args ...string) string {
	s.t.Helper()
	program, err := exec.LookPath(name)
	if name == "warden" {
		program, err = wardenBin, nil
	}
	if err != nil {
		s.t.Fatal(err)
	}
	cmd := exec.Command(program, args...)
	cmd.Dir = s.dir
	cmd.Env = []string{"HOME=" + s.home, "PATH=" + s.path, "TMPDIR=" + s.t.TempDir(), "WARDEN_CONFIG_DIR=" + filepath.Join(s.home, "warden")}
	out, err := cmd.CombinedOutput()
	if err != nil {
		s.t.Fatalf("%s %v: %v\n%s", name, args, err, out)
	}
	return string(out)
}

func (s standalone) write(name, body string) {
	s.t.Helper()
	if err := os.WriteFile(filepath.Join(s.dir, name), []byte(body), 0o644); err != nil {
		s.t.Fatal(err)
	}
}

// goProject is a repository with a Go module and a remote: a project whose
// language init recognizes.
func goProject(t *testing.T, path string) (s standalone, remote string) {
	t.Helper()
	s = standalone{t: t, dir: t.TempDir(), home: t.TempDir(), path: path}
	remote = t.TempDir()
	s.run("git", "init", "-q", "--bare", "-b", "main", remote)
	s.run("git", "init", "-q", "-b", "main")
	s.run("git", "config", "user.name", "warden-e2e")
	s.run("git", "config", "user.email", "warden-e2e")
	s.run("git", "remote", "add", "origin", remote)
	s.write("go.mod", "module example.test/m\n\ngo 1.26\n")
	s.run("git", "add", ".")
	s.run("git", "commit", "-q", "-m", "a project")
	s.run("git", "push", "-q", "origin", "main")
	return s, remote
}

// warden does its whole job alone: from init to verify, with only the system's
// own programs beside it.
func TestE2E_FromInitToVerifyWithSystemProgramsOnly(t *testing.T) {
	t.Parallel()
	s, remote := goProject(t, systemPrograms(t))
	if out := s.run("warden", "init", "--pin", e2ePin); strings.Contains(out, "nox") {
		t.Errorf("init speaks of a program that is not here:\n%s", out)
	}
	config, err := os.ReadFile(filepath.Join(s.dir, ".warden.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(config), "security-scan") {
		t.Errorf("init wrote a step nobody here can run:\n%s", config)
	}
	s.write(".warden.yaml", "commands:\n  lint: test -f go.mod\n  test: grep -q module go.mod\nsteps:\n  pre_commit: [lint, credentials]\n  pre_push: [rebase, test, lint, credentials]\n")
	s.run("git", "switch", "-q", "-c", "feature")
	s.run("git", "add", ".")
	if out := s.run("git", "commit", "-m", "with a gate"); !strings.Contains(out, "pre-commit passed (lint, credentials)") {
		t.Errorf("the commit was not gated:\n%s", out)
	}
	if out := s.run("git", "push", "origin", "feature"); !strings.Contains(out, "gate passed") {
		t.Errorf("the push was not gated:\n%s", out)
	}
	sha := strings.TrimSpace(s.run("git", "rev-parse", "HEAD"))
	if got := strings.TrimSpace(gitIn(t, remote, "rev-parse", "feature")); got != sha {
		t.Errorf("the remote has %s, want %s", got, sha)
	}
	gitIn(t, remote, "notes", "--ref=warden", "show", sha)
	if out := s.run("warden", "verify", "--commit", sha, "--require-signed"); !strings.Contains(out, "validated "+sha[:12]) {
		t.Errorf("verify: %s", out)
	}
	for _, args := range [][]string{{"status"}, {"doctor"}, {"steps", "list"}, {"report"}} {
		s.run("warden", args...)
	}
}

// Where nox is installed init says how to add a scan, and does not add it: the
// file is shared, and everybody who works with it would need nox.
func TestE2E_InitSuggestsAScanAndDoesNotAddIt(t *testing.T) {
	t.Parallel()
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "nox"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	path := systemPrograms(t) + ":" + bin
	s, _ := goProject(t, path)
	out := s.run("warden", "init", "--pin", e2ePin)
	for _, want := range []string{"nox is installed", "security-scan: \"nox scan . -severity-threshold high\"", "would then need nox"} {
		if !strings.Contains(out, want) {
			t.Errorf("init does not say %q:\n%s", want, out)
		}
	}
	config, err := os.ReadFile(filepath.Join(s.dir, ".warden.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(config), "nox") || strings.Contains(string(config), "security-scan") {
		t.Errorf("init added the scan without being asked:\n%s", config)
	}

	// A file that is already there stays as it is, and needs no advice.
	const own = "commands:\n  security-scan: nox scan .\nsteps:\n  pre_push: [security-scan]\n"
	s, _ = goProject(t, path)
	s.write(".warden.yaml", own)
	if out := s.run("warden", "init", "--pin", e2ePin); strings.Contains(out, "nox") {
		t.Errorf("init gives advice about a file it does not write:\n%s", out)
	}
	if got, _ := os.ReadFile(filepath.Join(s.dir, ".warden.yaml")); string(got) != own {
		t.Errorf("init changed an existing file:\n%s", got)
	}
}
