// Package gitpush looks at the git push that started a hook: whether it is a
// dry run, and whether it still runs. git runs the pre-push hook for `git push --dry-run` as for any push and says
// so nowhere: not in the arguments, the list of refs or the environment. Only
// the command line of the git process does.
package gitpush

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// ErrNoPush says that no git push is among the processes that started this one.
var ErrNoPush = errors.New("no git push among the processes that started warden")

// maxDepth bounds the walk. A hook manager puts a handful of processes between
// git and warden, never this many.
const maxDepth = 32

// process is one process: its parent, its command line and when it started.
// The start tells it from a later process with the same id.
type process struct {
	parent  int
	argv    []string
	started int64
}

// Push is the git push that started this process.
type Push struct {
	// DryRun says that git pushes nothing.
	DryRun bool
	// Repository is what the command line names as the target: a remote's name
	// or a URL. It is empty when the command line leaves it to git's settings.
	Repository string

	pid     int
	started int64
}

// Find returns the git push that started this process. The nearest one counts:
// it is the one whose hook this is.
//
// An error means that nobody knows: ErrNoPush, or a process that could not be
// read. It wraps errors.ErrUnsupported on a system where none can be.
func Find() (*Push, error) {
	return walk(os.Getppid(), readProcess)
}

// Gone reports whether that git has ended, killed or not. A process whose state
// cannot be read is not gone: warden must not end a gate on a guess.
func (p *Push) Gone() bool {
	started, alive, err := readState(p.pid)
	return err == nil && (!alive || started != p.started)
}

// ErrGone ends a gate whose git push has ended, for example because it was
// withdrawn: nobody is left to push, so nothing may be published.
var ErrGone = errors.New("the git push that started this gate is gone, so the gate stopped")

// Check returns ErrGone once that git has ended. A nil Push is never gone.
func (p *Push) Check() error {
	if p != nil && p.Gone() {
		return ErrGone
	}
	return nil
}

// Watch returns a context that ends with ErrGone as its cause soon after that
// git has ended. stop ends the watch.
func (p *Push) Watch(ctx context.Context, every time.Duration) (watched context.Context, stop func()) {
	if p == nil {
		return ctx, func() {}
	}
	ctx, cancel := context.WithCancelCause(ctx)
	go func() {
		tick := time.NewTicker(every)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				if err := p.Check(); err != nil {
					cancel(err)
					return
				}
			}
		}
	}()
	return ctx, func() { cancel(context.Canceled) }
}

func walk(pid int, read func(int) (process, error)) (*Push, error) {
	for range maxDepth {
		if pid <= 0 {
			return nil, ErrNoPush
		}
		p, err := read(pid)
		if err != nil && pid == 1 {
			return nil, ErrNoPush // the system's own first process
		}
		if err != nil {
			return nil, fmt.Errorf("process %d: %w", pid, err)
		}
		if push, dry, repository := parse(p.argv); push {
			return &Push{DryRun: dry, Repository: repository, pid: pid, started: p.started}, nil
		}
		// A gate's own step may run warden again. The push further up is the
		// outer gate's, not this one's.
		if isGate(p.argv) {
			return nil, ErrNoPush
		}
		pid = p.parent
	}
	return nil, ErrNoPush
}

func program(argv []string) string {
	if len(argv) == 0 {
		return ""
	}
	// Windows and macOS start git as GIT too.
	return strings.TrimSuffix(strings.ToLower(filepath.Base(argv[0])), ".exe")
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
// that is a dry run, repository what it names as the target.
func parse(argv []string) (push, dry bool, repository string) {
	switch program(argv) {
	case "git-push":
		dry, repository = options(argv[1:])
		return true, dry, repository
	case "git":
	default:
		return false, false, ""
	}
	for i := 1; i < len(argv); i++ {
		switch arg := argv[i]; {
		case arg == "push":
			dry, repository = options(argv[i+1:])
			return true, dry, repository
		case gitValues[arg]:
			i++
		case !strings.HasPrefix(arg, "-"):
			return false, false, "" // another command
		}
	}
	return false, false, ""
}

// pushValues are the options of git push that need a value, which may be the
// next argument. --force-with-lease and --signed take one only after "=".
var pushValues = []string{"repo", "receive-pack", "exec", "push-option", "recurse-submodules"}

// options reads the arguments of git push as git does: options count also after
// the refs, long ones may be shortened, short ones bundled, and the last word
// wins. git has accepted the command line by the time its hook runs, so a
// shortened option is not ambiguous. The first argument that is no option names
// the repository; --repo does where there is none.
func options(args []string) (dry bool, repository string) {
	named, fallback := false, ""
	name := func(arg string) {
		if !named {
			named, repository = true, arg
		}
	}
	defer func() {
		if !named {
			repository = fallback
		}
	}()
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--" || arg == "--end-of-options":
			if i+1 < len(args) {
				name(args[i+1])
			}
			return dry, repository
		case strings.HasPrefix(arg, "--"):
			option, value, hasValue := strings.Cut(arg[2:], "=")
			switch {
			case shortens(option, "dry-run"):
				dry = true
			case strings.HasPrefix(option, "no-") && shortens(option, "no-dry-run"):
				dry = false
			case shortens(option, "no-repo") && len(option) > len("no-re"):
				fallback = ""
			case needsValue(option):
				if !hasValue && i+1 < len(args) {
					i++
					value = args[i]
				}
				if len(option) > len("re") && shortens(option, "repo") {
					fallback = value
				}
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
		default:
			name(arg)
		}
	}
	return dry, repository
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
