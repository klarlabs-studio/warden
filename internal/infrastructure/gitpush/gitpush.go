// Package gitpush finds out whether the push that started a hook is a dry run.
// git runs the pre-push hook for `git push --dry-run` as for any push and says
// so nowhere: not in the arguments, the list of refs or the environment. Only
// the command line of the git process does.
package gitpush

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// ErrNoPush says that no git push is among the processes that started this one.
var ErrNoPush = errors.New("no git push among the processes that started warden")

// maxDepth bounds the walk. A hook manager puts a handful of processes between
// git and warden, never this many.
const maxDepth = 32

// process is one process: its parent and its command line.
type process struct {
	parent int
	argv   []string
}

// DryRun reports whether the git push that started this process is a dry run.
// The nearest one counts: it is the one whose hook this is.
//
// An error means that nobody knows: ErrNoPush, or a process that could not be
// read. It wraps errors.ErrUnsupported on a system where none can be.
func DryRun() (bool, error) {
	return walk(os.Getppid(), readProcess)
}

func walk(pid int, read func(int) (process, error)) (bool, error) {
	for range maxDepth {
		if pid <= 0 {
			return false, ErrNoPush
		}
		p, err := read(pid)
		if err != nil && pid == 1 {
			return false, ErrNoPush // the system's own first process
		}
		if err != nil {
			return false, fmt.Errorf("process %d: %w", pid, err)
		}
		if push, dry := parse(p.argv); push {
			return dry, nil
		}
		// A gate's own step may run warden again. The push further up is the
		// outer gate's, not this one's.
		if isGate(p.argv) {
			return false, ErrNoPush
		}
		pid = p.parent
	}
	return false, ErrNoPush
}

func program(argv []string) string {
	if len(argv) == 0 {
		return ""
	}
	return strings.TrimSuffix(filepath.Base(argv[0]), ".exe")
}

func isGate(argv []string) bool {
	return len(argv) > 1 && strings.HasPrefix(program(argv), "warden") && argv[1] == "run"
}

// gitValues are git's own options that take their value as the next argument.
var gitValues = map[string]bool{
	"-C": true, "-c": true, "--git-dir": true, "--work-tree": true, "--namespace": true,
	"--config-env": true, "--attr-source": true, "--super-prefix": true, "--shallow-file": true,
}

// parse reads a command line. push says whether it is a git push, dry whether
// that is a dry run.
func parse(argv []string) (push, dry bool) {
	switch program(argv) {
	case "git-push":
		return true, dryRun(argv[1:])
	case "git":
	default:
		return false, false
	}
	for i := 1; i < len(argv); i++ {
		switch arg := argv[i]; {
		case arg == "push":
			return true, dryRun(argv[i+1:])
		case gitValues[arg]:
			i++
		case !strings.HasPrefix(arg, "-"):
			return false, false // another command
		}
	}
	return false, false
}

// pushValues are the options of git push that need a value, which may be the
// next argument. --force-with-lease and --signed take one only after "=".
var pushValues = []string{"repo", "receive-pack", "exec", "push-option", "recurse-submodules"}

// dryRun reads the arguments of git push as git does: options count also after
// the refs, long ones may be shortened, short ones bundled, and the last word
// wins. git has accepted the command line by the time its hook runs, so a
// shortened option is not ambiguous.
func dryRun(args []string) bool {
	dry := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--" || arg == "--end-of-options":
			return dry
		case strings.HasPrefix(arg, "--"):
			name, _, hasValue := strings.Cut(arg[2:], "=")
			switch {
			case shortens(name, "dry-run"):
				dry = true
			case strings.HasPrefix(name, "no-") && shortens(name, "no-dry-run"):
				dry = false
			case !hasValue && needsValue(name):
				i++
			}
		case strings.HasPrefix(arg, "-"):
			for j, c := range arg[1:] {
				if c == 'n' {
					dry = true
				}
				if c == 'o' { // the rest is its value, or else the next argument
					if j == len(arg)-2 {
						i++
					}
					break
				}
			}
		}
	}
	return dry
}

// shortens reports whether git takes name for option: any unique beginning.
func shortens(name, option string) bool { return strings.HasPrefix(option, name) }

func needsValue(name string) bool {
	for _, option := range pushValues {
		if shortens(name, option) {
			return true
		}
	}
	return false
}
