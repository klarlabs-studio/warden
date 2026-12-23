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

// ForRun sets up the logs of run id in the clone whose git dir is gitDir,
// before any step runs (#531): it makes the run's directory fresh and keeps a
// root on it, so whatever a step later does to the git dir or to that
// directory's name, the logs go where the run made them. It also prunes older
// runs. An error means the run keeps no logs.
func (Store) ForRun(gitDir string, id domain.RunID) (application.FailureLogSink, error) {
	run := string(id)
	if run == "" || filepath.Base(run) != run || run == "." || run == ".." {
		return nil, fmt.Errorf("run id %q cannot name a directory", run)
	}
	root, err := os.OpenRoot(gitDir)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	for _, dir := range []string{"warden", logsDir} {
		if err := ensureRealDir(root, dir); err != nil {
			return nil, err
		}
	}
	logs, err := root.OpenRoot(logsDir)
	if err != nil {
		return nil, err
	}
	// Fresh: a directory that already exists was not made by this run.
	if err := logs.Mkdir(run, 0o700); err != nil {
		_ = logs.Close()
		return nil, err
	}
	runRoot, err := logs.OpenRoot(run)
	if err != nil {
		_ = logs.Remove(run)
		_ = logs.Close()
		return nil, err
	}
	prune(logs, run)
	return &sink{path: filepath.Join(gitDir, logsDir, run), run: run, logs: logs, runRoot: runRoot}, nil
}

type sink struct {
	path, run string

	mu      sync.Mutex
	closed  bool
	logs    *os.Root
	runRoot *os.Root
}

// writeLog writes a log's content; a variable so a test can fail it.
var writeLog = func(f *os.File, b []byte) error {
	_, err := f.Write(b)
	return err
}

// Keep writes out as the named step's log and returns its path. A log whose
// write fails is removed rather than left half written.
func (s *sink) Keep(step domain.StepName, out []byte) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return "", errors.New("the run's logs are closed")
	}
	name := string(step)
	if name == "" || filepath.Base(name) != name || name == "." || name == ".." {
		return "", fmt.Errorf("step name %q cannot name a file", name)
	}
	file := name + ".log"
	f, err := s.runRoot.OpenFile(file, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", err
	}
	err = f.Chmod(0o600)
	if err == nil {
		err = writeLog(f, out)
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = s.runRoot.Remove(file)
		return "", err
	}
	return filepath.Join(s.path, file), nil
}

// Close ends the run's logs: it releases the roots, and removes the run's
// directory when no log was kept, so a passing run leaves nothing behind.
func (s *sink) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	s.closed = true
	err := s.runRoot.Close()
	// Remove refuses a directory that is not empty: kept logs stay.
	_ = s.logs.Remove(s.run)
	if cerr := s.logs.Close(); err == nil {
		err = cerr
	}
	return err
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

// prune keeps the newest keptRuns run directories under the logs root, the
// current one always.
func prune(logs *os.Root, current string) {
	d, err := logs.Open(".")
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
		fi, err := logs.Lstat(e.Name())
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
		_ = logs.RemoveAll(r.name)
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
