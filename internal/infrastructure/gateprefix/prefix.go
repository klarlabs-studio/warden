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
// stdin, the helper exits and the prefix ends. So whatever the prefix does,
// the gate runs and its result is its own: a prefix that fails, refuses or is
// missing is one notice, and the gate runs without it.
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
}

// ownerOK reports whether a ready file belongs to this user. A file of
// another owner never admits the gate. A variable so a test can play the
// other owner, which it cannot be.
var ownerOK = ownedByMe

// Enter starts the prefix and waits until it admits the gate or ends. Only a
// cancelled ctx is an error: the prefix and the helper are then ended, and no
// gate may run. There is no timeout of warden's own: a long wait is the
// point, and the prefix's own limit decides.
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
		return failed(startError(argv[0], err)), nil
	}
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	s := &slotState{dir: dir, cmd: cmd, stdin: stdin, exited: exited, grace: p.grace()}

	tick := time.NewTicker(p.poll())
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			s.end()
			return nil, ctx.Err()
		case err := <-exited:
			s.ended = true
			s.cleanup()
			return failed(exitText(err)), nil
		case <-tick.C:
			if ready(file) {
				return s, nil
			}
		}
	}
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
	exited chan error
	grace  time.Duration
	// ended is set once the prefix's exit has been received from exited.
	ended bool
	// exitErr is how a prefix ended that a cancel stopped.
	exitErr error
}

// failed is the slot of a prefix that did not admit the gate: the notice
// says so, and the gate runs without it.
func failed(why string) *slotState {
	return &slotState{notice: "gate prefix failed (" + why + "), running the gate without it"}
}

func (s *slotState) Notice() string { return s.notice }

// Release closes the helper's stdin and waits for the prefix to end. A prefix
// that had already ended, or that ends with a failure, is said in one line;
// the gate is over by now, and its result stands.
func (s *slotState) Release() string {
	if s.cmd == nil || s.ended {
		s.cleanup()
		return ""
	}
	var early error
	endedEarly := false
	select {
	case early = <-s.exited:
		endedEarly = true
		s.ended = true
	default:
	}
	_ = s.stdin.Close()
	var err error
	if endedEarly {
		err = early
	} else {
		select {
		case err = <-s.exited:
		case <-time.After(s.grace):
			killGroup(s.cmd)
			err = <-s.exited
		}
		s.ended = true
	}
	s.cleanup()
	switch {
	case endedEarly:
		return "gate prefix ended before the gate finished (" + exitText(early) + "); the gate's result is its own"
	case err != nil:
		return "gate prefix ended with " + exitText(err) + " after the gate; the gate's result is its own"
	}
	return ""
}

// end stops a prefix that is still waiting: its whole process group, then
// its exit.
func (s *slotState) end() {
	killGroup(s.cmd)
	_ = s.stdin.Close()
	s.exitErr = <-s.exited
	s.ended = true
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

// startError says why a prefix could not start, naming the program.
func startError(program string, err error) string {
	if errors.Is(err, exec.ErrNotFound) || errors.Is(err, os.ErrNotExist) {
		return program + ": not found"
	}
	return err.Error()
}

// Unusable is a gate prefix that is configured but cannot be used, such as a
// user setting that cannot be read. The gate runs without it, and the reason
// is said when the gate would have waited.
type Unusable struct{ Reason string }

// Enter admits the gate at once, with the reason as its notice.
func (u Unusable) Enter(context.Context, string) (application.GateSlot, error) {
	return &slotState{notice: "gate prefix not used (" + u.Reason + "), running the gate without it"}, nil
}
