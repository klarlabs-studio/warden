// Package gateprefix runs the user's gate prefix (#542): a program that runs
// its arguments as a command, such as a queue or a load gate, put in front of
// the heavy part of a pre-push gate.
//
// The prefix never runs the gate. warden starts
//
//	prefix… <warden> hold --ready <file>
//
// where <file> is a fresh path in a directory only this user can read. The
// helper writes the file and holds until its stdin closes. When warden sees
// the file it runs the gate's steps itself; afterwards it closes the helper's
// stdin, the helper exits and the prefix ends.
//
// A prefix that is not installed is one notice, and the gate runs without it.
// One that was started and ends before the helper wrote the file runs no gate
// (#572): whoever set up a queue wants its turn kept, and a stopped push can
// be repeated. Once the gate is admitted its result is its own, whatever the
// prefix does.
package gateprefix

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"go.klarlabs.de/warden/internal/application"
)

// RepoPlaceholder is the one placeholder a prefix argument may hold: it
// becomes the gated repository's name.
const RepoPlaceholder = "<repo>"

// Prefix is a configured gate prefix.
type Prefix struct {
	// Args is the user's prefix: a program and its arguments, never a shell
	// string. Empty means no prefix.
	Args []string
	// Helper is the command that holds the slot, usually warden's own
	// executable; warden appends `hold --ready <file>`.
	Helper []string
	// Output receives what the prefix and the helper print.
	Output io.Writer
	// Grace is how long a release waits for the prefix to end after closing
	// the helper's stdin, before it ends the prefix's process group.
	Grace time.Duration
	// Poll is how often the ready file is looked for.
	Poll time.Duration
	// CancelExits are the prefix's exit statuses that mean the wait was
	// cancelled from the queue's side (#546), named by the user. No other end
	// admits the gate either (#572); a listed one is only said as a cancel.
	CancelExits []int
	// Setting is the file that names the prefix, for the message of a prefix
	// that ends without admitting the gate.
	Setting string
}

// ownerOK reports whether a ready file belongs to this user. A file of
// another owner never admits the gate. A variable so a test can play the
// other owner, which it cannot be.
var ownerOK = ownedByMe

// Enter starts the prefix and waits until it admits the gate or ends. It is an
// error, and no gate may run, when ctx is cancelled (the prefix and the helper
// are then ended) and when a prefix that is installed cannot be started or
// ends first. There is no timeout of warden's own: a long wait is the point,
// and the prefix's own limit decides.
func (p *Prefix) Enter(ctx context.Context, repo string) (application.GateSlot, error) {
	if len(p.Args) == 0 {
		return &slotState{}, nil
	}
	dir, err := os.MkdirTemp("", "warden-gate-")
	if err != nil {
		return failed(fmt.Sprintf("could not make its ready directory: %v", err)), nil
	}
	file := filepath.Join(dir, "ready-"+randomHex())
	argv := append(expand(p.Args, repo), p.Helper...)
	argv = append(argv, "hold", "--ready", file)

	cmd := exec.Command(argv[0], argv[1:]...)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		_ = os.RemoveAll(dir)
		return failed(err.Error()), nil
	}
	cmd.Stdout, cmd.Stderr = p.output(), p.output()
	// The prefix and whatever it starts share a process group, so a cancel
	// or a stuck release ends all of them, the helper included.
	ownGroup(cmd)
	cmd.WaitDelay = p.grace()
	if err := cmd.Start(); err != nil {
		_ = os.RemoveAll(dir)
		if notInstalled(err) {
			return failed(argv[0] + ": not found"), nil
		}
		return nil, p.ended(err)
	}
	s := &slotState{dir: dir, cmd: cmd, stdin: stdin, done: make(chan struct{}), grace: p.grace()}
	go func() {
		s.exitErr = cmd.Wait()
		close(s.done)
	}()

	tick := time.NewTicker(p.poll())
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			s.end()
			return nil, ctx.Err()
		case <-s.done:
			// The ready file decides, not the exit: a prefix that admitted
			// the gate and then ended, with any status, ran no cancel. The
			// gate runs, and Release says how the prefix ended.
			if ready(file) {
				return s, nil
			}
			s.cleanup()
			return nil, p.ended(s.exitErr)
		case <-tick.C:
			if ready(file) {
				return s, nil
			}
		}
	}
}

// ended is a prefix that did not admit the gate, as the error that stops it.
func (p *Prefix) ended(err error) error {
	return &application.GateQueueEnded{How: exitText(err), Cancelled: p.cancelled(err), Setting: p.Setting}
}

// cancelled reports whether a prefix's end is one of the exit statuses the
// user named as a cancel. Only a plain exit counts: a prefix killed by a
// signal, or one that could not be waited for, never does.
func (p *Prefix) cancelled(err error) bool {
	var ee *exec.ExitError
	if !errors.As(err, &ee) {
		return false
	}
	if _, bySignal := signalOf(ee); bySignal {
		return false
	}
	return slices.Contains(p.CancelExits, ee.ExitCode())
}

func (p *Prefix) output() io.Writer {
	if p.Output == nil {
		return io.Discard
	}
	return p.Output
}

func (p *Prefix) grace() time.Duration {
	if p.Grace <= 0 {
		return 10 * time.Second
	}
	return p.Grace
}

func (p *Prefix) poll() time.Duration {
	if p.Poll <= 0 {
		return 50 * time.Millisecond
	}
	return p.Poll
}

// expand fills <repo> in every argument and changes nothing else.
func expand(args []string, repo string) []string {
	out := make([]string, len(args))
	for i, a := range args {
		out[i] = strings.ReplaceAll(a, RepoPlaceholder, repo)
	}
	return out
}

// ready reports whether the helper has admitted the gate: a regular file at
// exactly the path warden named, owned by this user. A symlink, a directory
// or another owner's file never is.
func ready(file string) bool {
	fi, err := os.Lstat(file)
	return err == nil && fi.Mode().IsRegular() && ownerOK(fi)
}

func randomHex() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// slotState is a started prefix, or none.
type slotState struct {
	notice string
	dir    string
	cmd    *exec.Cmd
	stdin  io.Closer
	grace  time.Duration
	// done is closed once the prefix has ended; exitErr is then how.
	done    chan struct{}
	exitErr error
	// released is set by Release, which acts once.
	released bool
}

// failed is the slot of a prefix that could not be tried at all: the notice
// says so, and the gate runs without it.
func failed(why string) *slotState {
	return &slotState{notice: "gate prefix failed (" + why + "), running the gate without it"}
}

func (s *slotState) Notice() string { return s.notice }

// Release closes the helper's stdin and waits for the prefix to end. A prefix
// seen to have ended before its release, or one that ends with a failure, is
// said in one line; the gate is over by now, and its result stands.
func (s *slotState) Release() string {
	if s.cmd == nil || s.released {
		s.cleanup()
		return ""
	}
	s.released = true
	endedEarly := false
	select {
	case <-s.done:
		endedEarly = true
	default:
	}
	_ = s.stdin.Close()
	if !endedEarly {
		select {
		case <-s.done:
		case <-time.After(s.grace):
			killGroup(s.cmd)
			<-s.done
		}
	}
	s.cleanup()
	switch {
	case endedEarly:
		return "gate prefix ended before the gate finished (" + exitText(s.exitErr) + "); the gate's result is its own"
	case s.exitErr != nil:
		// It may have ended at its release or earlier, unseen: say only
		// how it ended, not when.
		return "gate prefix ended with " + exitText(s.exitErr) + "; the gate's result is its own"
	}
	return ""
}

// end stops a prefix that is still waiting: its whole process group, then
// its exit.
func (s *slotState) end() {
	killGroup(s.cmd)
	_ = s.stdin.Close()
	<-s.done
	s.released = true
	s.cleanup()
}

func (s *slotState) cleanup() {
	if s.dir != "" {
		_ = os.RemoveAll(s.dir)
		s.dir = ""
	}
}

// exitText says how a prefix ended: "exit N", "killed by SIGKILL", or the
// error itself.
func exitText(err error) string {
	if err == nil {
		return "exit 0"
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		if sig, ok := signalOf(ee); ok {
			return "killed by " + sig
		}
		return fmt.Sprintf("exit %d", ee.ExitCode())
	}
	return err.Error()
}

// notInstalled reports whether a prefix did not start because there is no such
// program.
func notInstalled(err error) bool {
	return errors.Is(err, exec.ErrNotFound) || errors.Is(err, os.ErrNotExist)
}

// Unusable is a gate prefix that is set, or may be, but cannot be used, such as
// a user setting that cannot be read. It admits no gate (#577).
type Unusable struct {
	// Reason is what is wrong.
	Reason string
	// Fix says how to repair it.
	Fix string
	// Setting is the file that names the prefix.
	Setting string
}

// Enter refuses the gate.
func (u Unusable) Enter(context.Context, string) (application.GateSlot, error) {
	return nil, fmt.Errorf("%w (%s); no gate ran.\nTo repair it: %s. Then push again.\nTo push without a queue, take the pre_push_prefix line out of %s",
		application.ErrGateQueueUnusable, u.Reason, u.Fix, u.Setting)
}

// Noted is Queue with one more thing to say. Without a queue it admits the
// gate at once.
type Noted struct {
	Queue application.GateQueue
	Text  string
}

// Enter waits for Queue, if there is one.
func (n Noted) Enter(ctx context.Context, repo string) (application.GateSlot, error) {
	if n.Queue == nil {
		return &slotState{notice: n.Text}, nil
	}
	slot, err := n.Queue.Enter(ctx, repo)
	if err != nil {
		return nil, err
	}
	return notedSlot{GateSlot: slot, text: n.Text}, nil
}

type notedSlot struct {
	application.GateSlot
	text string
}

func (s notedSlot) Notice() string {
	if n := s.GateSlot.Notice(); n != "" {
		return s.text + "; " + n
	}
	return s.text
}
