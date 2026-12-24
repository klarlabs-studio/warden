//go:build unix

package gateprefix

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"go.klarlabs.de/warden/internal/application"
)

// #546: a prefix that ends with an exit status the user named as "cancelled",
// before it admitted the gate, runs no gate. Every other end is today's
// fail-open notice, and an admitted gate is a gate result whatever the
// prefix's exit.

func TestPrefix_ListedCancelExitRunsNoGate(t *testing.T) {
	dir := t.TempDir()
	p := newPrefix([]string{script(t, dir, "cancelled", "exit 9\n")}, fakeHelper(t, dir))
	p.CancelExits = []int{9}
	slot, err := p.Enter(context.Background(), "shop")
	if slot != nil {
		t.Fatalf("a cancelled wait admitted the gate (notice %q)", slot.Notice())
	}
	if !errors.Is(err, application.ErrGateQueueCancelled) {
		t.Fatalf("err = %v, want the cancellation", err)
	}
	want := "gate prefix cancelled (exit 9); no gate ran, push again to requeue"
	if err.Error() != want {
		t.Errorf("message %q, want %q", err.Error(), want)
	}
}

func TestPrefix_OtherExitsStayFailOpen(t *testing.T) {
	dir := t.TempDir()
	helper := fakeHelper(t, dir)
	for _, tc := range []struct {
		name   string
		exit   string
		cancel []int
	}{
		{"an unlisted status", "exit 8\n", []int{9}},
		{"no cancel statuses set", "exit 9\n", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newPrefix([]string{script(t, dir, "pre-"+strings.ReplaceAll(tc.name, " ", "-"), tc.exit)}, helper)
			p.CancelExits = tc.cancel
			slot, err := p.Enter(context.Background(), "shop")
			if err != nil {
				t.Fatalf("err = %v; a prefix failure must not stop the gate", err)
			}
			if n := slot.Notice(); !strings.HasPrefix(n, "gate prefix failed (exit ") || !strings.HasSuffix(n, "running the gate without it") {
				t.Errorf("notice %q, want today's fail-open notice", n)
			}
			_ = slot.Release()
		})
	}
}

// The supervisor's case: the prefix did start the gate (the ready file is
// written) and then exits with a listed status before warden's poll saw the
// file. That is an admitted gate, never "cancelled, no gate ran".
func TestPrefix_AdmittedThenCancelStatusIsAGateResult(t *testing.T) {
	dir := t.TempDir()
	pre := script(t, dir, "prefix", lastArg+`printf ready > "$f"
exit 9
`)
	p := newPrefix([]string{pre}, fakeHelper(t, dir))
	p.CancelExits = []int{9}
	p.Poll = time.Hour // the prefix's end is seen before any poll
	slot, err := p.Enter(context.Background(), "shop")
	if err != nil {
		t.Fatalf("err = %v; the gate was admitted, so it must run", err)
	}
	if n := slot.Notice(); n != "" {
		t.Errorf("notice %q for an admitted gate", n)
	}
	if n := slot.Release(); n != "gate prefix ended before the gate finished (exit 9); the gate's result is its own" {
		t.Errorf("release notice %q", n)
	}
}

// The same status after the gate has run, when the whole wrapper ends with
// it: the gate's result stands, and the release says how the prefix ended.
func TestPrefix_CancelStatusAfterTheGateIsAGateResult(t *testing.T) {
	dir := t.TempDir()
	pre := script(t, dir, "prefix", `"$@"
exit 9
`)
	p := newPrefix([]string{pre}, fakeHelper(t, dir))
	p.CancelExits = []int{9}
	slot, err := p.Enter(context.Background(), "shop")
	if err != nil || slot.Notice() != "" {
		t.Fatalf("Enter: %v, notice %q", err, slot.Notice())
	}
	if n := slot.Release(); n != "gate prefix ended with exit 9; the gate's result is its own" {
		t.Errorf("release notice %q", n)
	}
}

// A signal is not an exit status: a prefix killed by one is never read as
// cancelled, whatever number the user listed.
func TestPrefix_KilledPrefixIsNotACancel(t *testing.T) {
	dir := t.TempDir()
	p := newPrefix([]string{script(t, dir, "killed", "kill -9 $$\n")}, fakeHelper(t, dir))
	p.CancelExits = []int{9, 137}
	slot, err := p.Enter(context.Background(), "shop")
	if err != nil {
		t.Fatalf("err = %v; a killed prefix stays fail-open", err)
	}
	if n := slot.Notice(); !strings.Contains(n, "killed by") {
		t.Errorf("notice %q", n)
	}
}
