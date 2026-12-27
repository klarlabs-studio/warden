package toolchain

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"go.klarlabs.de/warden/internal/infrastructure/git"
	"go.klarlabs.de/warden/internal/infrastructure/proc"
	"go.klarlabs.de/warden/internal/infrastructure/rootfile"
)

const (
	runnerCommandTimeout = 10 * time.Second
	runnerOutputLimit    = 64 << 10
	runnerStateLimit     = 4 << 10
)

// Why a RunnerCommand gave no identity. The program's own words are never among
// them: they can hold a secret, or be the repository's.
var (
	ErrRunnerPath      = errors.New("it has to be one absolute path to a program, without arguments")
	ErrRunnerInside    = errors.New("the program is inside this repository, where a change could choose its own runner; keep it outside")
	ErrRunnerWorktrees = errors.New("this clone's worktrees cannot be listed, so the program may be in one of them")
	ErrRunnerFailed    = errors.New("the program failed; run it yourself to see why")
	ErrRunnerTimeout   = fmt.Errorf("the program did not end within %s", runnerCommandTimeout)
	ErrRunnerSilent    = errors.New("the program printed nothing")
	ErrRunnerTooMuch   = fmt.Errorf("the program printed more than %d KiB", runnerOutputLimit>>10)

	runnerErrors = []error{ErrRunnerPath, ErrRunnerInside, ErrRunnerWorktrees, ErrRunnerFailed, ErrRunnerTimeout, ErrRunnerSilent, ErrRunnerTooMuch}
)

// RunnerCommand identifies this machine as a runner by what a program prints:
// the versions of the tools the checks use, which warden's own probe cannot see
// when a step is a script. The user names it in the clone's own git config.
type RunnerCommand struct {
	// Program is the absolute path of the program. It gets no arguments.
	Program string
	// Clone lists the clone's git directory and the top levels of all its
	// worktrees. The program may be in none of them.
	Clone func() ([]string, error)
	// GitDir is the git directory all worktrees share. The last answer is kept
	// there for doctor.
	GitDir string
	// Timeout bounds the program; 0 means runnerCommandTimeout.
	Timeout time.Duration
}

// RunnerAnswer is the last answer of a RunnerCommand: a digest, or why not.
type RunnerAnswer struct {
	At time.Time `json:"at"`
	// Program is a digest of the setting that was asked.
	Program  string `json:"program"`
	Identity string `json:"identity,omitempty"`
	Error    string `json:"error,omitempty"`
}

// Identity runs the program in dir, a checkout of the commit it is asked about,
// and returns a digest of its output.
func (c RunnerCommand) Identity(ctx context.Context, dir string) (string, error) {
	answer := RunnerAnswer{At: time.Now().UTC().Truncate(time.Second), Program: digest([]byte(c.Program))}
	out, err := c.run(ctx, dir)
	if err != nil {
		answer.Error = err.Error()
	} else {
		answer.Identity = digest(out)
	}
	if body, merr := json.Marshal(answer); merr == nil && c.GitDir != "" {
		_ = rootfile.Replace(c.GitDir, "warden", "runner.json", body) // only doctor reads it
	}
	return answer.Identity, err
}

func digest(b []byte) string { return fmt.Sprintf("sha256:%x", sha256.Sum256(b)) }

func (c RunnerCommand) run(ctx context.Context, dir string) ([]byte, error) {
	program, err := c.program()
	if err != nil {
		return nil, err
	}
	timeout := c.Timeout
	if timeout == 0 {
		timeout = runnerCommandTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, program) //nolint:gosec // the user's own setting, never the repository's
	cmd.Args[0] = c.Program                  // a tool can go by the name of the link to it
	cmd.Dir, cmd.Env = dir, git.ScrubHookEnv(os.Environ())
	stdout := &limited{}
	cmd.Stdout = stdout
	proc.Isolate(cmd)
	err = cmd.Run()
	out := bytes.TrimSpace(stdout.Bytes())
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return nil, ErrRunnerTimeout
	case err != nil:
		return nil, ErrRunnerFailed
	case stdout.over:
		return nil, ErrRunnerTooMuch
	case len(out) == 0:
		return nil, ErrRunnerSilent
	}
	return out, nil
}

// program is the file to run, with its links resolved once: what was judged is
// what runs. Neither it nor any link on the way to it may be in the clone, since
// the change a proof is for could then decide what machine it was proven on.
func (c RunnerCommand) program() (string, error) {
	if !filepath.IsAbs(c.Program) {
		return "", ErrRunnerPath
	}
	program, links, err := follow(c.Program)
	if err != nil {
		return "", ErrRunnerPath
	}
	if fi, err := os.Stat(program); err != nil || !fi.Mode().IsRegular() {
		return "", ErrRunnerPath
	}
	dirs, err := c.Clone()
	if err != nil || len(dirs) == 0 {
		return "", ErrRunnerWorktrees
	}
	for _, dir := range dirs {
		root, err := os.Stat(dir)
		if errors.Is(err, os.ErrNotExist) {
			continue // a worktree whose folder is gone
		}
		if err != nil {
			return "", ErrRunnerWorktrees
		}
		if slices.ContainsFunc(append(links, program), func(path string) bool { return within(path, root) }) {
			return "", ErrRunnerInside
		}
	}
	return program, nil
}

// maxLinks is how many links lead to a program at most.
const maxLinks = 40

// follow resolves the absolute path as the system does, one link after the
// other, whether the link is a file or a folder on the way. links are the places
// of all those links, with the folders before them already resolved.
func follow(path string) (file string, links []string, err error) {
	start := func(path string) (top string, rest []string) {
		volume := filepath.VolumeName(path)
		return volume + string(filepath.Separator), strings.Split(filepath.ToSlash(path[len(volume):]), "/")
	}
	at, rest := start(path)
	for len(rest) > 0 {
		var part string
		part, rest = rest[0], rest[1:]
		switch part {
		case "", ".":
			continue
		case "..":
			at = filepath.Dir(at)
			continue
		}
		next := filepath.Join(at, part)
		fi, err := os.Lstat(next)
		if err != nil {
			return "", nil, err
		}
		if fi.Mode()&os.ModeSymlink == 0 {
			if len(rest) > 0 && !fi.IsDir() {
				return "", nil, fmt.Errorf("%s is not a folder", next)
			}
			at = next
			continue
		}
		if links = append(links, next); len(links) > maxLinks {
			return "", nil, fmt.Errorf("more than %d links", maxLinks)
		}
		to, err := os.Readlink(next)
		if err != nil {
			return "", nil, err
		}
		if !filepath.IsAbs(to) {
			rest = append(strings.Split(filepath.ToSlash(to), "/"), rest...)
			continue
		}
		top, parts := start(to)
		at, rest = top, append(parts, rest...)
	}
	return at, links, nil
}

// within reports whether path is below the directory root. It goes by the
// folder's identity: one folder can have several spellings.
func within(path string, root os.FileInfo) bool {
	for dir := filepath.Dir(path); ; dir = filepath.Dir(dir) {
		if at, err := os.Stat(dir); err == nil && os.SameFile(at, root) {
			return true
		}
		if dir == filepath.Dir(dir) {
			return false
		}
	}
}

var runnerDigest = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

// Last is this program's answer kept from the last run, if there is one. A step
// can write that file, so only a digest or one of warden's own reasons is passed on.
func (c RunnerCommand) Last() (RunnerAnswer, bool) {
	body, err := rootfile.Read(c.GitDir, "warden", "runner.json", runnerStateLimit)
	var a RunnerAnswer
	if err != nil || json.Unmarshal(body, &a) != nil || a.Program != digest([]byte(c.Program)) {
		return RunnerAnswer{}, false
	}
	known := slices.ContainsFunc(runnerErrors, func(e error) bool { return e.Error() == a.Error })
	if a.Error == "" && runnerDigest.MatchString(a.Identity) || a.Identity == "" && known {
		return a, true
	}
	return RunnerAnswer{}, false
}

// limited keeps the first runnerOutputLimit bytes and takes the rest, so the
// program never waits for a reader.
type limited struct {
	bytes.Buffer
	over bool
}

func (l *limited) Write(p []byte) (int, error) {
	n := len(p)
	if room := runnerOutputLimit - l.Len(); n > room {
		l.over, p = true, p[:room]
	}
	_, err := l.Buffer.Write(p)
	return n, err
}

// ReadFrom hides bytes.Buffer's, which knows no limit.
func (l *limited) ReadFrom(r io.Reader) (int64, error) {
	return io.Copy(struct{ io.Writer }{l}, r)
}
