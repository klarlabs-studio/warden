package steps

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"syscall"
	"time"

	"go.klarlabs.de/warden/internal/application"
	"go.klarlabs.de/warden/internal/domain"
)

// keptFailureRuns bounds how many runs' failure logs a clone keeps (#531).
// Older run directories are removed when a newer run writes one.
const keptFailureRuns = 20

// signalOf names the signal that ended a command, or "" when it exited with a
// status (#531). A command run through `sh -c` that a signal kills directly
// reports it here; a child the shell outlived comes back as a 128+n status,
// which domain.StepResult.EndDescription reads.
func signalOf(err error) string {
	var ee *exec.ExitError
	if !errors.As(err, &ee) {
		return ""
	}
	ws, ok := ee.Sys().(syscall.WaitStatus)
	if !ok || !ws.Signaled() {
		return ""
	}
	return domain.SignalName(int(ws.Signal()))
}

// quietBeforeEnd is how long a command wrote nothing before it ended: since
// its last write, or since it started when it wrote nothing at all.
func quietBeforeEnd(started, ended time.Time, lastWrite int64) time.Duration {
	last := started
	if lastWrite > 0 {
		last = time.Unix(0, lastWrite)
	}
	if d := ended.Sub(last); d > 0 {
		return d
	}
	return 0
}

// keepFailureLog writes a failed command's complete output to an owner-only
// file in the run's log directory and records its path on res (#531). It is
// best effort: a log that cannot be written is said once and never fails the
// step, whose verdict is already decided.
func (s ShellStep) keepFailureLog(sc application.StepContext, res *domain.StepResult, out []byte) {
	if sc.FailureLogDir == "" {
		return
	}
	path, err := writeFailureLog(sc.FailureLogDir, string(s.name), out)
	if err != nil {
		if sc.OnOutput != nil {
			sc.OnOutput("warden: could not keep " + string(s.name) + "'s full output: " + err.Error())
		}
		return
	}
	res.LogPath = path
}

func writeFailureLog(dir, name string, out []byte) (string, error) {
	if name == "" || filepath.Base(name) != name || name == "." || name == ".." {
		return "", errors.New("unusable step name for a file: " + name)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	// MkdirAll leaves an existing directory's mode alone; the log may hold
	// anything a test printed.
	if err := os.Chmod(dir, 0o700); err != nil {
		return "", err
	}
	path := filepath.Join(dir, name+".log")
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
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
	pruneFailureRuns(filepath.Dir(dir), filepath.Base(dir))
	return path, nil
}

// pruneFailureRuns keeps the newest keptFailureRuns run directories under
// root, and always the current one.
func pruneFailureRuns(root, current string) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return
	}
	type run struct {
		name string
		mod  time.Time
	}
	var runs []run
	for _, e := range entries {
		if !e.IsDir() || e.Name() == current {
			continue
		}
		if fi, err := e.Info(); err == nil {
			runs = append(runs, run{e.Name(), fi.ModTime()})
		}
	}
	if len(runs) < keptFailureRuns {
		return
	}
	sort.Slice(runs, func(i, j int) bool { return runs[i].mod.After(runs[j].mod) })
	for _, r := range runs[keptFailureRuns-1:] {
		_ = os.RemoveAll(filepath.Join(root, r.name))
	}
}
