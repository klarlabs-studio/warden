package steps

import (
	"errors"
	"os/exec"
	"syscall"
	"time"

	"go.klarlabs.de/warden/internal/application"
	"go.klarlabs.de/warden/internal/domain"
)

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

// keepFailureLog hands a failed command's complete output to the run's sink
// and records the path on res (#531). It is best effort: a log that cannot be
// kept is said once per run and never fails the step, whose verdict is
// already decided.
func (s ShellStep) keepFailureLog(sc application.StepContext, res *domain.StepResult, out []byte) {
	if sc.FailureLogs == nil {
		return
	}
	path, err := sc.FailureLogs.Keep(s.name, out)
	if err != nil {
		if sc.OnOutput != nil && !errors.Is(err, application.ErrFailureLogNotKept) {
			sc.OnOutput("warden: could not keep " + string(s.name) + "'s full output: " + err.Error())
		}
		return
	}
	res.LogPath = path
}
