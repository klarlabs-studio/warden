package gitpush

import (
	"errors"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"testing"
)

func TestParse(t *testing.T) {
	for line, want := range map[string]struct{ push, dry bool }{
		"git push":                                    {true, false},
		"git push --dry-run origin main":              {true, true},
		"/usr/libexec/git-core/git push -n":           {true, true},
		"git-push -n":                                 {true, true},
		"git push origin main --dry-run":              {true, true},
		"git push --dr origin":                        {true, true},
		"git push -fn origin":                         {true, true},
		"git push -nf origin":                         {true, true},
		"git push -vn4 origin":                        {true, true},
		"git push --dry-run --no-dry-run":             {true, false},
		"git push --no-dr -n":                         {true, true},
		"git push -n --no-dr":                         {true, false},
		"git push --delete origin x":                  {true, false},
		"git push --no-verify":                        {true, false},
		"git push -o -n origin":                       {true, false},
		"git push -on origin":                         {true, false},
		"git push -vo -n origin":                      {true, false},
		"git push -no x origin":                       {true, true},
		"git push -o x -n origin":                     {true, true},
		"git push --push-option -n origin":            {true, false},
		"git push --pus -n origin":                    {true, false},
		"git push --push-option=x -n origin":          {true, true},
		"git push --repo -n":                          {true, false},
		"git push --recurse-submodules no -n":         {true, true},
		"git push --exec x -n origin":                 {true, true},
		"git push --force-with-lease -n origin":       {true, true},
		"git push --force-with-lease=a:b origin":      {true, false},
		"git push --signed -n":                        {true, true},
		"git push origin -- -n":                       {true, false},
		"git push --end-of-options -n":                {true, false},
		"git push -n -- origin":                       {true, true},
		"git push origin main:-n":                     {true, false},
		"git -C push --no-pager -c a=b push -n":       {true, true},
		"git -c alias.x=push status":                  {false, false},
		"git --git-dir push commit -n":                {false, false},
		"git --git-dir=x push -n":                     {true, true},
		"git commit -n":                               {false, false},
		"git":                                         {false, false},
		"sh -c git push -n":                           {false, false},
		"C:/Program_Files/Git/git.exe push --dry-run": {true, true},
	} {
		if push, dry := parse(strings.Fields(line)); push != want.push || dry != want.dry {
			t.Errorf("%s: push %v, dry %v; want %v, %v", line, push, dry, want.push, want.dry)
		}
	}
	if push, _ := parse(nil); push {
		t.Error("an empty command line is no push")
	}
}

func TestWalk(t *testing.T) {
	tree := func(last int, lines ...string) func(int) (process, error) {
		return func(pid int) (process, error) {
			line := lines[len(lines)-1-(pid-last)]
			if line == "?" {
				return process{}, os.ErrPermission
			}
			if pid == last {
				return process{argv: strings.Fields(line)}, nil
			}
			return process{parent: pid - 1, argv: strings.Fields(line)}, nil
		}
	}
	for name, tc := range map[string]struct {
		up   []string // the nearest first
		last int      // the id of the last one, 2 unless set
		dry  bool
		err  error
	}{
		"git":                         {up: []string{"git push -n"}, dry: true},
		"a hook manager between":      {up: []string{"sh -c x", "lefthook run pre-push", "/bin/sh .git/hooks/pre-push", "git push -n", "zsh"}, dry: true},
		"the nearest push":            {up: []string{"sh x", "git push", "sh y", "git push -n"}},
		"an alias":                    {up: []string{"git push -n", "git try"}, dry: true},
		"no push":                     {up: []string{"zsh", "login"}, err: ErrNoPush},
		"by hand in a gate's step":    {up: []string{"sh -c check", "/x/warden run pre-push", "git push -n"}, err: ErrNoPush},
		"git is process 1":            {up: []string{"sh x", "git push -n"}, last: 1, dry: true},
		"process 1 is something else": {up: []string{"sh x", "init"}, last: 1, err: ErrNoPush},
		"a push in a gate's step":     {up: []string{"git push -n", "sh -c check", "warden run pre-push", "git push"}, dry: true},
		"a process nobody may read":   {up: []string{"sh x", "?", "git push -n"}, err: os.ErrPermission},
		"further up than any manager": {up: strings.Split(strings.Repeat("sh,", 40)+"git push -n", ","), err: ErrNoPush},
	} {
		if tc.last == 0 {
			tc.last = 2
		}
		dry, err := walk(len(tc.up)+tc.last-1, tree(tc.last, tc.up...))
		if dry != tc.dry || !errors.Is(err, tc.err) {
			t.Errorf("%s: %v, %v; want %v, %v", name, dry, err, tc.dry, tc.err)
		}
	}
}

// The real process table: exact arguments, with spaces and empty ones.
func TestReadProcess(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		if _, err := DryRun(); !errors.Is(err, errors.ErrUnsupported) {
			t.Fatalf("err = %v, want unsupported", err)
		}
		t.Skip("no process can be read here")
	}
	args := []string{"-c", "read x", "a name", "", "two  words", "", "-n"}
	cmd := exec.Command("sh", args...)
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = in.Close(); _ = cmd.Wait() }()
	p, err := readProcess(cmd.Process.Pid)
	if err != nil || p.parent != os.Getpid() {
		t.Fatalf("parent %d, err %v; want %d", p.parent, err, os.Getpid())
	}
	if got, want := strings.Join(p.argv, "|"), strings.Join(append([]string{"sh"}, args...), "|"); got != want {
		t.Errorf("argv %q, want %q", got, want)
	}
	if _, err := readProcess(1 << 30); err == nil {
		t.Error("a process that does not exist must be an error")
	}
}
