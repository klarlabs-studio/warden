package application

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"sync"

	"go.klarlabs.de/warden/internal/domain"
)

// GateQueue puts the heavy part of a pre-push gate, its steps, behind a
// user-level command prefix (#542): a program the user chose that runs its
// arguments as a command once it lets the gate go, such as a queue or a load
// gate. warden knows nothing about the program.
//
// The prefix never runs the gate. It runs warden's own helper, which says
// "admitted" and holds the slot; warden runs the steps itself and then lets
// the helper go. A prefix that is not installed costs the queue, not the gate.
// One that ends without admitting the gate runs no gate (#572). An admitted
// gate's result is always its own.
type GateQueue interface {
	// Enter waits until the prefix admits the gate, or until it ends without
	// admitting it. An error means that no gate may run, and that the prefix
	// and its helper are gone: ctx ended first (the push was cancelled), or
	// the prefix ended first (ErrGateQueueEnded); or that the setting cannot
	// be used (ErrGateQueueUnusable). A program that is not installed is a
	// notice, and the gate runs without it.
	Enter(ctx context.Context, repo string) (GateSlot, error)
}

// ErrGateQueueUnusable is what Enter returns when a queue is set, or may be,
// and cannot be used (#577). No gate may run: starting it at once is what the
// user set the queue up to avoid.
var ErrGateQueueUnusable = errors.New("gate prefix cannot be used")

// ErrGateQueueEnded is what Enter returns when the prefix was started and
// ended before it admitted the gate (#572). No gate may run, as for a
// cancelled push.
var ErrGateQueueEnded = errors.New("gate prefix ended before it let the gate run")

// GateQueueEnded is ErrGateQueueEnded with how the prefix ended.
type GateQueueEnded struct {
	// How is how the prefix ended, such as "exit 9".
	How string
	// Cancelled is set when How is an exit status the user named as
	// "cancelled" (#546): somebody took the wait out of the queue.
	Cancelled bool
	// Setting is the file that names the prefix, for the message.
	Setting string
}

func (e *GateQueueEnded) Error() string {
	if e.Cancelled {
		return "gate prefix cancelled (" + e.How + "); no gate ran, push again to requeue"
	}
	setting := "pre_push_prefix"
	if e.Setting != "" {
		setting += " in " + e.Setting
	}
	return "gate prefix ended (" + e.How + ") before it let the gate run; no gate ran, push again. " +
		"If it ends like this every time, repair the program or take out " + setting
}

// Is makes errors.Is(err, ErrGateQueueEnded) hold.
func (e *GateQueueEnded) Is(target error) bool { return target == ErrGateQueueEnded }

// GateSlot is the outcome of GateQueue.Enter.
type GateSlot interface {
	// Notice is what the developer must be told about the wait, such as a
	// prefix that failed before it admitted the gate. Empty when the prefix
	// admitted it.
	Notice() string
	// Release lets the helper go once the gate's steps are over, and waits for
	// the prefix to end. It returns a notice when the prefix had ended before
	// it was released (the gate ran on regardless).
	Release() (notice string)
}

// enterGateQueue waits for the run's gate prefix, when one is configured and
// the run is the one it wraps: a pre-push gate that runs its steps here, never
// --attest-only. It records the wait, also one that ended without a gate, and
// returns the release, to be called
// once the steps are over; calling it again does nothing. A nil queue means no prefix: nothing is waited for
// and nothing changes.
func (r *Runner) enterGateQueue(ctx context.Context, run *domain.Run, attestOnly bool) (release func(), err error) {
	if r.GateQueue == nil || attestOnly {
		return func() {}, nil
	}
	start := r.now()
	slot, err := r.GateQueue.Enter(ctx, r.repoName())
	if !errors.Is(err, ErrGateQueueUnusable) { // that one never waited
		run.RecordQueued(r.now().Sub(start))
	}
	if err != nil {
		return nil, err
	}
	if n := slot.Notice(); n != "" {
		run.Warn(n)
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			if n := slot.Release(); n != "" {
				run.Warn(n)
			}
		})
	}, nil
}

// repoName is the name the prefix's <repo> placeholder becomes: the directory
// of the repository, the same for every linked worktree of it. Empty when the
// git dir cannot be read; the prefix then gets an empty name.
func (r *Runner) repoName() string {
	gitDir, err := r.Git.GitDir()
	if err != nil {
		return ""
	}
	return RepoNameOf(gitDir)
}

// RepoNameOf names the repository a git dir belongs to: the directory that
// holds its .git, also for a linked worktree's git dir (.git/worktrees/<x>).
// A bare repository is named by its own directory, without ".git".
func RepoNameOf(gitDir string) string {
	gitDir = filepath.Clean(gitDir)
	if i := strings.LastIndex(filepath.ToSlash(gitDir), "/.git/worktrees/"); i >= 0 {
		return filepath.Base(gitDir[:i])
	}
	if filepath.Base(gitDir) == ".git" {
		return filepath.Base(filepath.Dir(gitDir))
	}
	return strings.TrimSuffix(filepath.Base(gitDir), ".git")
}

// queuedMillis is the run's recorded wait for its gate prefix, in whole
// milliseconds, or nil when it had none.
func queuedMillis(run *domain.Run) *int64 {
	d, ok := run.Queued()
	if !ok {
		return nil
	}
	ms := d.Milliseconds()
	return &ms
}
