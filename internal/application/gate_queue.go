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
// the helper go. So a prefix that fails, refuses or is missing can only cost
// the queue, never the gate: the gate always runs, and its result is always
// its own.
type GateQueue interface {
	// Enter waits until the prefix admits the gate, or until it ends without
	// admitting it. It returns an error only when ctx ends first (the push was
	// cancelled): then the prefix and its helper are gone and no gate may
	// run. Every other failure is a notice, and the gate runs without the
	// prefix.
	Enter(ctx context.Context, repo string) (GateSlot, error)
}

// ErrGateQueueCancelled is what Enter returns when the prefix ended with an
// exit status the user named as "cancelled" (#546), before it admitted the
// gate. No gate may run, as for a cancelled push.
var ErrGateQueueCancelled = errors.New("gate prefix cancelled")

// GateQueueCancelled is ErrGateQueueCancelled with how the prefix ended.
type GateQueueCancelled struct {
	// How is how the prefix ended, such as "exit 9".
	How string
}

func (e *GateQueueCancelled) Error() string {
	return "gate prefix cancelled (" + e.How + "); no gate ran, push again to requeue"
}

// Is makes errors.Is(err, ErrGateQueueCancelled) hold.
func (e *GateQueueCancelled) Is(target error) bool { return target == ErrGateQueueCancelled }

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
// --attest-only. It records the wait and returns the release, to be called
// once the steps are over; calling it again does nothing. A nil queue means no prefix: nothing is waited for
// and nothing changes.
func (r *Runner) enterGateQueue(ctx context.Context, run *domain.Run, attestOnly bool) (release func(), err error) {
	if r.GateQueue == nil || attestOnly {
		return func() {}, nil
	}
	start := r.now()
	slot, err := r.GateQueue.Enter(ctx, r.repoName())
	if err != nil {
		return nil, err
	}
	run.RecordQueued(r.now().Sub(start))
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
