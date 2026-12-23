// Package steplogs keeps the complete output of a failed step (#531) in an
// owner-only file under the clone's git dir, and removes it again.
//
// A gate step runs arbitrary commands and can write to .git/warden, so every
// path here is treated as something a step may have planted: all access goes
// through an os.Root opened on the git dir, so nothing resolves outside it; a
// symlink on the way is refused; the run's directory is created fresh, never
// reused; a log is created with O_EXCL, so neither a planted link nor a named
// pipe is ever opened; and pruning removes only real directories named like a
// run id.
package steplogs

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"sync"

	"go.klarlabs.de/warden/internal/application"
	"go.klarlabs.de/warden/internal/domain"
)

// keptRuns bounds how many runs' logs a clone keeps; older run directories are
// removed when a newer run writes one.
const keptRuns = 20

// logsDir is the logs' directory relative to the git dir.
var logsDir = filepath.Join("warden", "step-logs")

// runName is the form of a run id warden mints: only such directories are
// ever pruned.
var runName = regexp.MustCompile(`^run_\d{8}T\d{6}\.\d{9}$`)

// Store hands each run its sink.
type Store struct{}

// ForRun returns the sink for run id in the clone whose git dir is gitDir.
// Nothing is created until a step fails.
func (Store) ForRun(gitDir string, id domain.RunID) application.FailureLogSink {
	return &sink{gitDir: gitDir, run: string(id)}
}

type sink struct {
	gitDir, run string

	mu   sync.Mutex
	once bool
	err  error
	root *os.Root
}

// Keep writes out as the named step's log and returns its path. The first
// refusal is returned with its reason; later ones in the same run return
// application.ErrFailureLogNotKept, so it is said once.
func (s *sink) Keep(step domain.StepName, out []byte) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.once {
		s.once = true
		s.root, s.err = s.open()
		if s.err != nil {
			return "", s.err
		}
	}
	if s.err != nil {
		return "", application.ErrFailureLogNotKept
	}
	name := string(step)
	if name == "" || filepath.Base(name) != name || name == "." || name == ".." {
		return "", fmt.Errorf("step name %q cannot name a file", name)
	}
	rel := filepath.Join(logsDir, s.run, name+".log")
	f, err := s.root.OpenFile(rel, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", err
	}
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		return "", err
	}
	if _, err := f.Write(out); err != nil {
		_ = f.Close()
		return "", err
	}
	if err := f.Close(); err != nil {
		return "", err
	}
	return filepath.Join(s.gitDir, rel), nil
}

// open makes the run's directory, fresh, and prunes older runs.
func (s *sink) open() (*os.Root, error) {
	if s.run == "" || filepath.Base(s.run) != s.run || s.run == "." || s.run == ".." {
		return nil, fmt.Errorf("run id %q cannot name a directory", s.run)
	}
	root, err := os.OpenRoot(s.gitDir)
	if err != nil {
		return nil, err
	}
	for _, dir := range []string{"warden", logsDir} {
		if err := ensureRealDir(root, dir); err != nil {
			_ = root.Close()
			return nil, err
		}
	}
	// Fresh: a directory that already exists was not made by this run.
	if err := root.Mkdir(filepath.Join(logsDir, s.run), 0o700); err != nil {
		_ = root.Close()
		return nil, err
	}
	prune(root, s.run)
	return root, nil
}

// ensureRealDir makes dir if it is absent and refuses anything there that is
// not a real directory: a symlink on the way could lead elsewhere in the git
// dir.
func ensureRealDir(root *os.Root, dir string) error {
	fi, err := root.Lstat(dir)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return root.Mkdir(dir, 0o700)
	case err != nil:
		return err
	case fi.Mode()&fs.ModeSymlink != 0:
		return fmt.Errorf("%s is a symbolic link; not following it", dir)
	case !fi.IsDir():
		return fmt.Errorf("%s is not a directory", dir)
	}
	return nil
}

// prune keeps the newest keptRuns run directories, the current one always.
func prune(root *os.Root, current string) {
	d, err := root.Open(logsDir)
	if err != nil {
		return
	}
	entries, err := d.ReadDir(-1)
	_ = d.Close()
	if err != nil {
		return
	}
	type run struct {
		name string
		mod  int64
	}
	var runs []run
	for _, e := range entries {
		if e.Name() == current || !runName.MatchString(e.Name()) {
			continue
		}
		fi, err := root.Lstat(filepath.Join(logsDir, e.Name()))
		if err != nil || !fi.Mode().IsDir() {
			continue // a link or a file is never removed
		}
		runs = append(runs, run{e.Name(), fi.ModTime().UnixNano()})
	}
	if len(runs) < keptRuns {
		return
	}
	sort.Slice(runs, func(i, j int) bool { return runs[i].mod > runs[j].mod })
	for _, r := range runs[keptRuns-1:] {
		_ = root.RemoveAll(filepath.Join(logsDir, r.name))
	}
}

// Clean removes every kept log of the clone whose git dir is gitDir. It
// reports whether there was anything to remove, and refuses a step-logs that
// is a symlink rather than follow it.
func Clean(gitDir string) (bool, error) {
	root, err := os.OpenRoot(gitDir)
	if err != nil {
		return false, err
	}
	defer func() { _ = root.Close() }()
	for _, dir := range []string{"warden", logsDir} {
		fi, err := root.Lstat(dir)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			return false, nil
		case err != nil:
			return false, err
		case fi.Mode()&fs.ModeSymlink != 0:
			return false, fmt.Errorf("%s is a symbolic link; not following it", filepath.Join(gitDir, dir))
		case !fi.IsDir():
			return false, fmt.Errorf("%s is not a directory", filepath.Join(gitDir, dir))
		}
	}
	return true, root.RemoveAll(logsDir)
}

// Dir is where the clone whose git dir is gitDir keeps its logs.
func Dir(gitDir string) string { return filepath.Join(gitDir, logsDir) }
