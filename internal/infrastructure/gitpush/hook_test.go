package gitpush

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// reportEnv makes this test binary act as the program a pre-push hook starts:
// it writes what it sees of its git push into the directory the variable names.
const reportEnv = "WARDEN_TEST_GITPUSH_REPORT"

func TestMain(m *testing.M) {
	if dir := os.Getenv(reportEnv); dir != "" {
		report(dir)
		return
	}
	os.Exit(m.Run())
}

func report(dir string) {
	// Written under another name first: the test reads it as soon as it is there.
	write := func(name, text string) {
		tmp := filepath.Join(dir, name+".tmp")
		if err := os.WriteFile(tmp, []byte(text), 0o600); err != nil {
			panic(err)
		}
		if err := os.Rename(tmp, filepath.Join(dir, name)); err != nil {
			panic(err)
		}
	}
	push, err := Find()
	if err != nil {
		write("found", "error: "+err.Error())
		return
	}
	write("found", fmt.Sprintf("%d %v", push.pid, push.DryRun))
	if _, err := os.Stat(filepath.Join(dir, "wait")); err != nil {
		return
	}
	for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if push.Gone() {
			write("gone", "")
			return
		}
	}
}

// hookRepo is a repository with a remote, whose pre-push hook starts this test
// binary as its last command, the way warden's own hook starts warden.
func hookRepo(t *testing.T, start string) (dir, reports string) {
	t.Helper()
	root := t.TempDir()
	dir, reports = filepath.Join(root, "repo"), filepath.Join(root, "reports")
	if err := os.Mkdir(reports, 0o700); err != nil {
		t.Fatal(err)
	}
	git := func(args ...string) {
		t.Helper()
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	remote := filepath.Join(root, "remote.git")
	git("init", "-q", "--bare", remote)
	git("init", "-q", "-b", "main", dir)
	git("-C", dir, "-c", "user.name=t", "-c", "user.email=t", "commit", "-q", "--allow-empty", "-m", "a")
	git("-C", dir, "remote", "add", "origin", remote)
	git("-C", dir, "config", "core.hooksPath", ".git/hooks") // not the machine's own
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	hook := "#!/bin/sh\n" + strings.ReplaceAll(start, "PROGRAM", "'"+filepath.ToSlash(exe)+"'") + "\n"
	if err := os.WriteFile(filepath.Join(dir, ".git", "hooks", "pre-push"), []byte(hook), 0o700); err != nil {
		t.Fatal(err)
	}
	return dir, reports
}

func startPush(t *testing.T, dir, reports string, args ...string) *exec.Cmd {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir, "push"}, args...)...)
	cmd.Env = append(os.Environ(), reportEnv+"="+reports)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	return cmd
}

func readReport(t *testing.T, reports, name string) string {
	t.Helper()
	for end := time.Now().Add(15 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		data, err := os.ReadFile(filepath.Join(reports, name))
		if err == nil {
			return string(data)
		}
		if !errors.Is(err, os.ErrNotExist) {
			t.Logf("%s: %v", name, err)
		}
	}
	t.Fatalf("the hook reported no %q", name)
	return ""
}

// With a real git, a real hook and the shell git starts for it, on every system
// where processes can be read. Windows is what this is for (#576): its tests
// run there, a stand-in would prove nothing.
func TestFind_FromARealHook(t *testing.T) {
	skipWhereNoProcessCanBeRead(t)
	for name, tc := range map[string]struct {
		start string
		args  []string
		dry   bool
	}{
		"a push":                       {"exec PROGRAM", []string{"origin", "main"}, false},
		"a dry run":                    {"exec PROGRAM", []string{"--dry-run", "origin", "main"}, true},
		"a dry run, short, last":       {"exec PROGRAM", []string{"origin", "main", "-n"}, true},
		"a dry run, not by exec":       {"PROGRAM\nexit 0", []string{"-n", "origin", "main"}, true},
		"a dry run, a shell between":   {"sh -c \"PROGRAM; exit 0\"", []string{"-n", "origin", "main"}, true},
		"a dry run, two shells":        {"env sh -c \"sh -c \\\"PROGRAM; exit 0\\\"; exit 0\"", []string{"-n", "origin", "main"}, true},
		"a branch with a dry-run name": {"exec PROGRAM", []string{"origin", "main:--dry-run-x"}, false},
	} {
		t.Run(name, func(t *testing.T) {
			dir, reports := hookRepo(t, tc.start)
			cmd := startPush(t, dir, reports, tc.args...)
			_ = cmd.Wait()
			got := readReport(t, reports, "found")
			if _, dry, _ := strings.Cut(got, " "); dry != strconv.FormatBool(tc.dry) {
				t.Errorf("the hook saw %q, want a push with dry run %v", got, tc.dry)
			}
		})
	}
}

func TestGone_FromARealHook(t *testing.T) {
	skipWhereNoProcessCanBeRead(t)
	dir, reports := hookRepo(t, "exec PROGRAM")
	if err := os.WriteFile(filepath.Join(reports, "wait"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := startPush(t, dir, reports, "origin", "main")
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	found := readReport(t, reports, "found")
	// The git the hook saw, which on Windows is not the one started here: the
	// git on PATH there starts the real one.
	id, _, _ := strings.Cut(found, " ")
	pid, err := strconv.Atoi(id)
	if err != nil {
		t.Fatalf("the hook saw %q", found)
	}
	git, err := os.FindProcess(pid)
	if err != nil {
		t.Fatal(err)
	}
	if err := git.Kill(); err != nil {
		t.Fatal(err)
	}
	readReport(t, reports, "gone")
}

func skipWhereNoProcessCanBeRead(t *testing.T) {
	t.Helper()
	if _, _, err := readState(os.Getpid()); errors.Is(err, errors.ErrUnsupported) {
		t.Skip("no process can be read on this system")
	}
}
