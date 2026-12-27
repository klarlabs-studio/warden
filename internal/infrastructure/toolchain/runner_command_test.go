//go:build unix

package toolchain

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestMain(m *testing.M) {
	if os.Getenv("WARDEN_TEST_PRINT_NAME") != "" {
		fmt.Println(os.Args[0])
		return
	}
	os.Exit(m.Run())
}

func program(t *testing.T, dir, script string) string {
	t.Helper()
	path := filepath.Join(dir, "runner id")                                              // one path, whatever is in it
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+script+"\n"), 0o755); err != nil { //nolint:gosec // a program
		t.Fatal(err)
	}
	return path
}

// commandIn is a RunnerCommand of a clone with these directories.
func commandIn(t *testing.T, path string, dirs ...string) RunnerCommand {
	t.Helper()
	return RunnerCommand{Program: path, GitDir: t.TempDir(), Clone: func() ([]string, error) { return dirs, nil }}
}

func TestRunnerCommand_IdentifiesByOutput(t *testing.T) {
	repo, bin := t.TempDir(), t.TempDir()
	ask := func(script string) string {
		t.Helper()
		id, err := commandIn(t, program(t, bin, script), repo).Identity(context.Background(), repo)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	one := ask("echo rustc 1.90")
	if one != ask("printf 'rustc 1.90\\n\\n'") || one == ask("echo rustc 1.91") {
		t.Error("the identity must follow the output, less the space around it")
	}
	// It runs in the checkout, where rustup and others look for a version.
	top, err := filepath.EvalSymlinks(repo)
	if err != nil {
		t.Fatal(err)
	}
	if ask("pwd -P") != ask("echo "+top) {
		t.Error("the program did not run in the checkout")
	}
	if ask(`echo "$#"`) != ask("echo 0") {
		t.Error("the program got arguments")
	}
}

func TestRunnerCommand_SaysWhyThereIsNoIdentity(t *testing.T) {
	bin := t.TempDir()
	const secret = "token-1234"
	for name, tc := range map[string]struct {
		script string
		want   error
	}{
		"fails":               {"echo " + secret + "; echo " + secret + " >&2; exit 3", ErrRunnerFailed},
		"prints nothing":      {"echo; echo " + secret + " >&2", ErrRunnerSilent},
		"prints too much":     {"head -c 70000 /dev/zero", ErrRunnerTooMuch},
		"hangs, with a child": {"echo " + secret + "; sleep 60 & sleep 60", ErrRunnerTimeout},
	} {
		t.Run(name, func(t *testing.T) {
			c := commandIn(t, program(t, bin, tc.script), t.TempDir())
			c.Timeout = 5 * time.Second
			if errors.Is(tc.want, ErrRunnerTimeout) {
				c.Timeout = 300 * time.Millisecond
			}
			start := time.Now()
			id, err := c.Identity(context.Background(), bin)
			if !errors.Is(err, tc.want) || id != "" || strings.Contains(err.Error(), secret) {
				t.Errorf("%q, %v; want no identity and %q", id, err, tc.want)
			}
			if took := time.Since(start); took > 20*time.Second {
				t.Errorf("it took %s", took)
			}
			if last, ok := c.Last(); !ok || last.Error != tc.want.Error() || last.Identity != "" {
				t.Errorf("doctor would show %+v, %v", last, ok)
			}
		})
	}
}

// A tool can go by the name it is started with, as version managers' shims do.
func TestRunnerCommand_KeepsTheNameOfALink(t *testing.T) {
	bin := t.TempDir()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	shim := filepath.Join(bin, "shim-name")
	if err := os.Symlink(self, shim); err != nil {
		t.Fatal(err)
	}
	t.Setenv("WARDEN_TEST_PRINT_NAME", "1")
	id, err := commandIn(t, shim, t.TempDir()).Identity(context.Background(), bin)
	if want := digest([]byte(shim)); err != nil || id != want {
		t.Errorf("%s, %v; want the digest %s of its own name", id, err, want)
	}
}

// Nothing the program started goes on after its answer.
func TestRunnerCommand_LeavesNothingRunning(t *testing.T) {
	bin := t.TempDir()
	beat := filepath.Join(bin, "beat")
	c := commandIn(t, program(t, bin, "(while :; do echo x >>'"+beat+"'; sleep 0.05; done) >/dev/null 2>&1 &\nwhile [ ! -s '"+beat+"' ]; do sleep 0.05; done\necho ok"), t.TempDir())
	if _, err := c.Identity(context.Background(), bin); err != nil {
		t.Fatal(err)
	}
	size := func() int64 {
		fi, err := os.Stat(beat)
		if err != nil {
			t.Fatal(err)
		}
		return fi.Size()
	}
	time.Sleep(200 * time.Millisecond)
	before := size()
	time.Sleep(400 * time.Millisecond)
	if after := size(); after != before {
		t.Errorf("a child goes on: %d, then %d bytes", before, after)
	}
}

// Its words can hold a secret, so only their digest is kept.
func TestRunnerCommand_KeepsTheDigestOnly(t *testing.T) {
	c := commandIn(t, program(t, t.TempDir(), "echo token-1234"), t.TempDir())
	if _, ok := c.Last(); ok {
		t.Error("an answer before the first question")
	}
	id, err := c.Identity(context.Background(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if last, ok := c.Last(); !ok || last.Identity != id || last.At.IsZero() {
		t.Errorf("last %+v, %v; want %s", last, ok, id)
	}
	kept, err := os.ReadFile(filepath.Join(c.GitDir, "warden", "runner.json"))
	if err != nil || strings.Contains(string(kept), "token") {
		t.Errorf("kept %s (%v)", kept, err)
	}
}

// An answer belongs to the program that gave it.
func TestRunnerCommand_LastIsOfTheProgramThatIsSet(t *testing.T) {
	c := commandIn(t, program(t, t.TempDir(), "echo one"), t.TempDir())
	if _, err := c.Identity(context.Background(), t.TempDir()); err != nil {
		t.Fatal(err)
	}
	other := c
	other.Program = program(t, t.TempDir(), "echo two")
	if last, ok := other.Last(); ok {
		t.Errorf("the answer of another program: %+v", last)
	}
	if _, ok := c.Last(); !ok {
		t.Error("its own answer is gone")
	}
}

// A gate's step can write the state file, and doctor prints what is in it.
func TestRunnerCommand_LastBelievesNoStrangeFile(t *testing.T) {
	c := commandIn(t, "/x", t.TempDir())
	path := filepath.Join(c.GitDir, "warden", "runner.json")
	if err := os.Mkdir(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	of := `{"program":"` + digest([]byte(c.Program)) + `",`
	good := of + `"at":"2026-12-27T10:00:00Z","identity":"sha256:` + strings.Repeat("a", 64) + `"}`
	for name, body := range map[string]string{
		"text for an identity": of + `"identity":"\u001b[2J all is well"}`,
		"an error of its own":  of + `"error":"all is well"}`,
		"both":                 of + `"identity":"sha256:` + strings.Repeat("a", 64) + `","error":"x"}`,
		"nothing":              of + `"at":"2026-12-27T10:00:00Z"}`,
		"too long":             good + strings.Repeat(" ", runnerStateLimit),
	} {
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if last, ok := c.Last(); ok {
			t.Errorf("%s: %+v", name, last)
		}
	}
	if err := os.WriteFile(path, []byte(good), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok := c.Last(); !ok {
		t.Error("warden's own answer is refused")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatal(err)
	}
	if last, ok := c.Last(); ok { // without a limit this waits for ever
		t.Errorf("from a pipe: %+v", last)
	}
}

// The change a proof is for must not decide which runner it was proven on.
func TestRunnerCommand_IsOnePathOutsideTheClone(t *testing.T) {
	repo, other, bin := t.TempDir(), t.TempDir(), t.TempDir()
	mine, theirs, linked := program(t, bin, "echo mine"), program(t, repo, "echo theirs"), program(t, other, "echo theirs")
	in, out, ok := filepath.Join(bin, "in"), filepath.Join(repo, "out"), filepath.Join(bin, "ok")
	through, dir, loop := filepath.Join(bin, "through"), filepath.Join(bin, "dir"), filepath.Join(bin, "loop")
	relative := filepath.Join(bin, "relative")
	for link, to := range map[string]string{
		in: theirs, out: mine, ok: mine, relative: "ok",
		through: out, dir: filepath.Join(repo, "outdir"), filepath.Join(repo, "outdir"): bin, loop: loop,
	} {
		if err := os.Symlink(to, link); err != nil {
			t.Fatal(err)
		}
	}
	gone := filepath.Join(t.TempDir(), "gone")
	clone := func() ([]string, error) { return []string{repo, gone, other}, nil }
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	for name, tc := range map[string]struct {
		program string
		clone   func() ([]string, error)
		want    error
	}{
		"outside":                 {program: mine},
		"a link outside":          {program: ok},
		"two links outside":       {program: relative},
		"out, in and out again":   {program: through, want: ErrRunnerInside},
		"by a folder's link":      {program: filepath.Join(dir, filepath.Base(mine)), want: ErrRunnerInside},
		"a link to itself":        {program: loop, want: ErrRunnerPath},
		"with an argument":        {program: mine + " --all", want: ErrRunnerPath},
		"an interpreter's script": {program: "/bin/sh " + mine, want: ErrRunnerPath},
		"a name for PATH":         {program: "in", want: ErrRunnerPath},
		"a relative path":         {program: "./in", want: ErrRunnerPath},
		"nothing there":           {program: mine + "x", want: ErrRunnerPath},
		"a directory":             {program: bin, want: ErrRunnerPath},
		"only spaces":             {program: "  ", want: ErrRunnerPath},
		"in the repository":       {program: theirs, want: ErrRunnerInside},
		"with dots":               {program: bin + "/../" + filepath.Base(repo) + "/runner id", want: ErrRunnerInside},
		"a link into it":          {program: in, want: ErrRunnerInside},
		"a link in it":            {program: out, want: ErrRunnerInside},
		"in another worktree":     {program: linked, want: ErrRunnerInside},
		"no list of worktrees":    {program: mine, clone: func() ([]string, error) { return nil, errors.New("x") }, want: ErrRunnerWorktrees},
		"an empty one":            {program: mine, clone: func() ([]string, error) { return nil, nil }, want: ErrRunnerWorktrees},
	} {
		t.Run(name, func(t *testing.T) {
			c := RunnerCommand{Program: tc.program, Clone: clone}
			if tc.clone != nil {
				c.Clone = tc.clone
			}
			id, err := c.Identity(context.Background(), repo)
			if !errors.Is(err, tc.want) || (err == nil) != (id != "") {
				t.Errorf("%q, %v; want %v", id, err, tc.want)
			}
		})
	}

	// A file system that ignores case knows one file by many names.
	named := filepath.Join(t.TempDir(), "repo")
	if err := os.Mkdir(named, 0o750); err != nil {
		t.Fatal(err)
	}
	upper := filepath.Join(filepath.Dir(named), "REPO", filepath.Base(program(t, named, "echo theirs")))
	if _, err := os.Stat(upper); err == nil {
		if id, err := commandIn(t, upper, named).Identity(context.Background(), named); err == nil {
			t.Errorf("%s was accepted as %s", upper, id)
		}
	}
}
