//go:build unix

package gateprefix

import (
	"bufio"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"go.klarlabs.de/warden/internal/application"
)

// The fakes are small sh scripts in a temporary directory. They stand in for
// a program that runs its arguments as a command (the prefix) and for warden's
// own helper (`warden hold --ready FILE`), which writes FILE with O_EXCL and
// holds until its stdin closes. Nothing waits on a sleep: the tests learn what
// happened from FIFOs the fakes keep open while they live, and from the
// adapter, which returns only once a process it waited for has ended.

// script writes an executable sh script and returns its path.
func script(t *testing.T, dir, name, body string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body), 0o700); err != nil {
		t.Fatal(err)
	}
	return p
}

// fakeHelper is `warden hold --ready FILE`: noclobber makes the write fail on
// anything already at FILE, as O_EXCL does. When $HELPER_FIFO is set it opens
// it first and keeps it open, writing its pid, so a test can learn the pid and
// see the helper end (EOF).
func fakeHelper(t *testing.T, dir string) string {
	return script(t, dir, "helper", `[ "$1" = hold ] && [ "$2" = --ready ] || exit 64
if [ -n "$HELPER_FIFO" ]; then exec 3>"$HELPER_FIFO"; echo $$ >&3; fi
set -C
printf ready > "$3" || exit 1
exec cat >/dev/null
`)
}

// lastArg is sh that sets $f to the ready file, the command's last argument.
const lastArg = `for a; do f=$a; done
`

func newPrefix(args []string, helper string) *Prefix {
	return &Prefix{Args: args, Helper: []string{helper}, Output: io.Discard, Grace: 5 * time.Second, Poll: time.Millisecond}
}

// fifo makes a named pipe and opens its read end once a writer opens it.
func fifo(t *testing.T, dir, name string) (path string, opened <-chan *os.File) {
	t.Helper()
	path = filepath.Join(dir, name)
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatal(err)
	}
	ch := make(chan *os.File, 1)
	go func() {
		f, err := os.Open(path)
		if err != nil {
			t.Error(err)
			close(ch)
			return
		}
		ch <- f
	}()
	t.Cleanup(func() {
		select { // a read end the test never took
		case f, ok := <-ch:
			if ok {
				_ = f.Close()
			}
		default:
		}
	})
	return path, ch
}

func readPID(t *testing.T, f *os.File) (int, *bufio.Reader) {
	t.Helper()
	t.Cleanup(func() { _ = f.Close() })
	r := bufio.NewReader(f)
	line, err := r.ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(line))
	if err != nil {
		t.Fatal(err)
	}
	return pid, r
}

func enter(t *testing.T, p *Prefix) (*slotState, string) {
	t.Helper()
	s, err := p.Enter(context.Background(), "shop")
	if err != nil {
		t.Fatalf("Enter: %v", err)
	}
	st, ok := s.(*slotState)
	if !ok {
		t.Fatalf("slot is %T", s)
	}
	return st, s.Notice()
}

// #542 test 4: a prefix that runs its command admits the gate while it is
// still alive, and ends only after the release.
func TestPrefix_AdmitsWhileAliveAndEndsAfterRelease(t *testing.T) {
	dir := t.TempDir()
	life := filepath.Join(dir, "life")
	pre := script(t, dir, "prefix", `echo start >> "`+life+`"
"$@"; rc=$?
echo end >> "`+life+`"
exit $rc
`)
	s, notice := enter(t, newPrefix([]string{pre}, fakeHelper(t, dir)))
	if notice != "" {
		t.Fatalf("notice %q from a prefix that admitted the gate", notice)
	}
	if got := readFile(t, life); got != "start\n" {
		t.Fatalf("during the gate the prefix's life is %q, want it alive (start, no end)", got)
	}
	if n := s.Release(); n != "" {
		t.Errorf("release notice %q from a prefix that ended normally", n)
	}
	if got := readFile(t, life); got != "start\nend\n" {
		t.Errorf("after the release the prefix's life is %q, want it ended", got)
	}
	if _, err := os.Stat(s.dir); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the ready directory %s is left behind (%v)", s.dir, err)
	}
}

// #542 test 2: a prefix that is not installed is one notice, and the gate runs
// without it.
func TestPrefix_MissingPrefixIsANotice(t *testing.T) {
	dir := t.TempDir()
	helper := fakeHelper(t, dir)
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"no such file", []string{filepath.Join(dir, "no-such-prefix")}, "not found"},
		{"not on PATH", []string{"warden-test-no-such-prefix"}, "not found"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, notice := enter(t, newPrefix(tc.args, helper))
			if !strings.Contains(notice, tc.want) || !strings.HasSuffix(notice, "running the gate without it") {
				t.Errorf("notice %q, want %q … running the gate without it", notice, tc.want)
			}
			if n := s.Release(); n != "" {
				t.Errorf("release of a failed prefix says %q", n)
			}
		})
	}
}

// #542 test 6: the helper dies during the gate. The gate is not stopped; the
// release says the prefix ended early.
func TestPrefix_HelperKilledDuringTheGate(t *testing.T) {
	dir := t.TempDir()
	path, opened := fifo(t, dir, "helper.fifo")
	t.Setenv("HELPER_FIFO", path)
	pre := script(t, dir, "prefix", `"$@"`+"\n")
	s, notice := enter(t, newPrefix([]string{pre}, fakeHelper(t, dir)))
	if notice != "" {
		t.Fatalf("notice %q", notice)
	}
	f := <-opened
	pid, r := readPID(t, f)
	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, r) // EOF: the helper is gone
	<-s.done                      // and warden has seen the prefix end
	n := s.Release()
	// The prefix (sh) passes on its command's end: exit 128+9.
	if n != "gate prefix ended before the gate finished (exit 137); the gate's result is its own" {
		t.Errorf("release notice %q, want one line that the prefix ended early, and how", n)
	}
}

// #542 test 8: the prefix's arguments reach it unchanged, with no shell, and
// <repo> is the only thing filled in.
func TestPrefix_ArgumentsPassThroughUnchanged(t *testing.T) {
	dir := t.TempDir()
	got := filepath.Join(dir, "args")
	pre := script(t, dir, "prefix", `while [ "$1" != -- ]; do printf '%s\n' "$1" >> "`+got+`"; shift; done
shift
exec "$@"
`)
	args := []string{pre, "a b", `"quoted"`, "it's", "$HOME", "*", "gate:<repo>", "<repo>", "--"}
	s, notice := enter(t, newPrefix(args, fakeHelper(t, dir)))
	defer s.Release()
	if notice != "" {
		t.Fatalf("notice %q", notice)
	}
	want := "a b\n\"quoted\"\nit's\n$HOME\n*\ngate:shop\nshop\n"
	if g := readFile(t, got); g != want {
		t.Errorf("the prefix got\n%q\nwant\n%q", g, want)
	}
}

// #542 test 9: canceling the push while the prefix waits ends the prefix and
// the helper, and no gate is admitted.
func TestPrefix_CancelWhileWaiting(t *testing.T) {
	dir := t.TempDir()
	hpath, hopened := fifo(t, dir, "helper.fifo")
	ppath, popened := fifo(t, dir, "prefix.fifo")
	// The helper holds without ever writing the ready file: the prefix is
	// still "waiting" as far as warden can tell. It never reads its stdin, so
	// only ending the whole process group ends it.
	helper := script(t, dir, "helper", `exec 3>"`+hpath+`"; echo $$ >&3; exec tail -f /dev/null </dev/null
`)
	pre := script(t, dir, "prefix", `exec 4>"`+ppath+`"; echo $$ >&4; "$@"
`)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := newPrefix([]string{pre}, helper).Enter(ctx, "shop")
		done <- err
	}()
	_, pr := readPID(t, <-popened)
	_, hr := readPID(t, <-hopened)
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Errorf("Enter = %v, want the cancellation", err)
	}
	_, _ = io.Copy(io.Discard, pr) // EOF: the prefix is gone
	_, _ = io.Copy(io.Discard, hr) // EOF: the helper is gone
}

// #542, the supervisor's test: a ready file the prefix writes itself, or one
// that is not the helper's (another owner, a symlink, another path), never
// stops the gate from running.
func TestPrefix_ReadyFileFromSomeoneElse(t *testing.T) {
	dir := t.TempDir()
	helper := fakeHelper(t, dir)
	run := func(t *testing.T, body string) (string, string) {
		t.Helper()
		pre := script(t, t.TempDir(), "prefix", lastArg+body)
		s, err := newPrefix([]string{pre}, helper).Enter(context.Background(), "shop")
		if err != nil {
			t.Fatalf("Enter: %v (the gate must run)", err)
		}
		return s.Notice(), s.Release()
	}
	// The helper cannot write over the file and ends: no slot, so no gate.
	refused := func(t *testing.T, body string) {
		t.Helper()
		pre := script(t, t.TempDir(), "prefix", lastArg+body)
		slot, err := newPrefix([]string{pre}, helper).Enter(context.Background(), "shop")
		if slot != nil || !errors.Is(err, application.ErrGateQueueEnded) || !strings.Contains(err.Error(), "exit 1") {
			t.Errorf("slot %v, err %v: the file must not admit the gate", slot, err)
		}
	}
	t.Run("prefix writes it and holds", func(t *testing.T) {
		notice, rel := run(t, `printf x > "$f"; exec cat >/dev/null`+"\n")
		if notice != "" || rel != "" {
			t.Errorf("notice %q, release %q: the prefix's own file admits the gate like the helper's", notice, rel)
		}
	})
	t.Run("prefix writes it and exits", func(t *testing.T) {
		run(t, `printf x > "$f"`+"\n") // the gate runs, whatever the notice
	})
	t.Run("another path", func(t *testing.T) {
		notice, rel := run(t, `printf x > "$f.other"; printf x > "$(dirname "$f")/ready"; "$@"`+"\n")
		if notice != "" || rel != "" {
			t.Errorf("notice %q, release %q: a file elsewhere changed nothing, the helper's admits", notice, rel)
		}
	})
	t.Run("a symlink at the path", func(t *testing.T) {
		target := filepath.Join(t.TempDir(), "target")
		if err := os.WriteFile(target, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		refused(t, `ln -s "`+target+`" "$f"; "$@"`+"\n")
	})
	t.Run("another owner", func(t *testing.T) {
		own := ownerOK
		ownerOK = func(os.FileInfo) bool { return false }
		t.Cleanup(func() { ownerOK = own })
		refused(t, `printf x > "$f"; "$@"`+"\n")
	})
}

// No prefix configured: no process, no notice.
func TestPrefix_EmptyIsNoPrefix(t *testing.T) {
	s, notice := enter(t, newPrefix(nil, "/nonexistent"))
	if notice != "" || s.Release() != "" {
		t.Errorf("an empty prefix said something")
	}
}

// A queue that is set but cannot be used admits no gate (#577).
func TestUnusable(t *testing.T) {
	s, err := Unusable{Reason: "pre_push_prefix must be a list", Fix: "write a list", Setting: "/c/config.yaml"}.Enter(context.Background(), "shop")
	if s != nil || !errors.Is(err, application.ErrGateQueueUnusable) {
		t.Fatalf("slot %v, err %v; want no slot and ErrGateQueueUnusable", s, err)
	}
	for _, want := range []string{"pre_push_prefix must be a list", "/c/config.yaml", "no gate ran", "To repair it: write a list."} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("%q lacks %q", err, want)
		}
	}
}

// Noted adds its notice to what the queue says, and is no queue of its own.
func TestNoted(t *testing.T) {
	for name, tc := range map[string]struct {
		queue application.GateQueue
		want  string
	}{
		"no queue":           {nil, "a key was ignored"},
		"a queue, not there": {newPrefix([]string{"/nonexistent/queue"}, "/nonexistent"), "a key was ignored; gate prefix failed"},
	} {
		s, err := Noted{Queue: tc.queue, Text: "a key was ignored"}.Enter(context.Background(), "shop")
		if err != nil {
			t.Fatal(err)
		}
		if n := s.Notice(); !strings.HasPrefix(n, tc.want) {
			t.Errorf("%s: notice %q, want it to begin with %q", name, n, tc.want)
		}
		s.Release()
	}
	if _, err := (Noted{Queue: Unusable{Reason: "x"}, Text: "y"}).Enter(context.Background(), "shop"); !errors.Is(err, application.ErrGateQueueUnusable) {
		t.Errorf("err %v: a notice must not admit a gate the queue refused", err)
	}
}

func readFile(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
