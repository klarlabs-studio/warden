//go:build unix

package gateprefix

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.klarlabs.de/warden/internal/application"
)

// #572: a prefix that was started and ends before it admitted the gate runs no
// gate, however it ends. An exit status the user named as "cancelled" (#546)
// only changes the message. An admitted gate is a gate result whatever the
// prefix's exit.

func TestPrefix_ListedCancelExitRunsNoGate(t *testing.T) {
	dir := t.TempDir()
	p := newPrefix([]string{script(t, dir, "cancelled", "exit 9\n")}, fakeHelper(t, dir))
	p.CancelExits = []int{9}
	slot, err := p.Enter(context.Background(), "shop")
	if slot != nil {
		t.Fatalf("a cancelled wait admitted the gate (notice %q)", slot.Notice())
	}
	if !errors.Is(err, application.ErrGateQueueEnded) {
		t.Fatalf("err = %v, want the cancellation", err)
	}
	want := "gate prefix cancelled (exit 9); no gate ran, push again to requeue"
	if err.Error() != want {
		t.Errorf("message %q, want %q", err.Error(), want)
	}
}

func TestPrefix_EveryOtherEndRunsNoGate(t *testing.T) {
	dir := t.TempDir()
	helper := fakeHelper(t, dir)
	notExecutable := filepath.Join(dir, "not-executable")
	if err := os.WriteFile(notExecutable, []byte("#!/bin/sh\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, prefix, how string
	}{
		{"a failure", script(t, dir, "fails", "exit 8\n"), "exit 8"},
		{"a success that ran nothing", script(t, dir, "nothing", "exit 0\n"), "exit 0"},
		{"a listed number, but a signal", script(t, dir, "killed", "kill -9 $$\n"), "killed by SIGKILL"},
		{"warden cannot be started", script(t, dir, "no-warden", "exec '"+dir+"/no-such-warden' \"$@\"\n"), "exit 12"}, // 126 or 127, by shell
		{"a program without the right to run", notExecutable, "permission denied"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newPrefix([]string{tc.prefix}, helper)
			p.CancelExits = []int{9, 137}
			p.Setting = "/home/me/config.yaml"
			slot, err := p.Enter(context.Background(), "shop")
			if slot != nil || !errors.Is(err, application.ErrGateQueueEnded) {
				t.Fatalf("slot %v, err %v; want no gate", slot, err)
			}
			for _, want := range []string{tc.how, "no gate ran", "push again", "pre_push_prefix in /home/me/config.yaml"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("message lacks %q: %s", want, err)
				}
			}
			if strings.Contains(err.Error(), "cancelled") {
				t.Errorf("nobody cancelled it: %s", err)
			}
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
