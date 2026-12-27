package service

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.klarlabs.de/warden/internal/application"
	"go.klarlabs.de/warden/internal/domain"
)

var passed = application.RunResult{Outcome: domain.OutcomePassed}

// A disk that never answers costs a finished run historyTime and no more.
func TestHistoryFinish_DoesNotWaitForADisk(t *testing.T) {
	never := make(chan struct{})
	defer close(never)
	h := &historyRun{append: func(string, *domain.HistoryEntry) error { <-never; return nil }}
	start := time.Now()
	notice := h.finish(t.Context(), passed, nil)
	if took := time.Since(start); took > historyTime+2*time.Second {
		t.Errorf("waited %v", took)
	}
	if !strings.Contains(notice, "run history") {
		t.Errorf("notice %q", notice)
	}
}

// An interrupt while the line is written ends the run at once.
func TestHistoryFinish_InterruptEndsIt(t *testing.T) {
	never, writing := make(chan struct{}), make(chan struct{})
	defer close(never)
	ctx, cancel := context.WithCancel(t.Context())
	h := &historyRun{append: func(string, *domain.HistoryEntry) error { close(writing); <-never; return nil }}
	var cancelled time.Time
	go func() { <-writing; cancelled = time.Now(); cancel() }()
	if notice := h.finish(ctx, passed, nil); notice != "" {
		t.Errorf("it ran into the time limit instead: %q", notice)
	}
	if took := time.Since(cancelled); took > historyTime/2 {
		t.Errorf("ended %v after the interrupt", took)
	}
	if h.entry.Result != domain.HistoryPass {
		t.Errorf("result %q: the run had passed before the interrupt", h.entry.Result)
	}
}

func TestHistoryFinish_NamesAFailedWrite(t *testing.T) {
	h := &historyRun{append: func(string, *domain.HistoryEntry) error { return errors.New("disk full") }}
	if notice := h.finish(t.Context(), passed, nil); !strings.Contains(notice, "disk full") {
		t.Errorf("notice %q", notice)
	}
	var none *historyRun
	if notice := none.finish(t.Context(), passed, nil); notice != "" {
		t.Errorf("no history, and still %q", notice)
	}
}

func TestHistoryResult(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for name, tc := range map[string]struct {
		ctx  context.Context
		res  application.RunResult
		err  error
		want domain.HistoryResult
	}{
		"passed":       {res: passed, want: domain.HistoryPass},
		"reused":       {res: application.RunResult{Outcome: domain.OutcomePassed, ReusedGate: &application.ReusedGate{}}, want: domain.HistoryReused},
		"rejected":     {res: application.RunResult{Outcome: domain.OutcomeRejected}, want: domain.HistoryFail},
		"no approval":  {res: application.RunResult{Outcome: domain.OutcomeNeedsApproval}, want: domain.HistoryFail},
		"failed":       {res: application.RunResult{Outcome: domain.OutcomeFailed}, want: domain.HistoryFail},
		"missing tool": {res: application.RunResult{Outcome: domain.OutcomeFailed, Blocker: domain.BlockerEnvironment}, want: domain.HistoryEnvironment},
		"error":        {err: errors.New("x"), want: domain.HistoryError},
		"queue cancel": {err: &application.GateQueueEnded{Cancelled: true}, want: domain.HistoryInterrupted},
		"queue broken": {err: &application.GateQueueEnded{}, want: domain.HistoryEnvironment},
		"interrupted":  {ctx: ctx, res: application.RunResult{Outcome: domain.OutcomeFailed}, want: domain.HistoryInterrupted},
	} {
		if tc.ctx == nil {
			tc.ctx = t.Context()
		}
		if got := historyResult(tc.ctx, tc.res, tc.err); got != tc.want {
			t.Errorf("%s: %q, want %q", name, got, tc.want)
		}
	}
}

// It is the user's setting, in the user's own file.
func TestHistoryEnabled(t *testing.T) {
	for body, want := range map[string]bool{
		"":                           historyByDefault,
		"history: true\n":            true,
		"history: false\n":           false,
		"history: perhaps\n":         false,
		"histroy: false\n":           false, // meant to switch it off, so it stays off
		"history: true\nfuture: 1\n": true,
	} {
		dir := t.TempDir()
		if err := os.Chmod(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("WARDEN_CONFIG_DIR", dir)
		if got := HistoryEnabled(); got != want {
			t.Errorf("%q: %v, want %v", body, got, want)
		}
	}
}
