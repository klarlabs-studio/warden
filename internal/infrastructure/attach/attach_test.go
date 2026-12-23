package attach

import (
	"context"
	"net"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"go.klarlabs.de/warden/internal/application"
	"go.klarlabs.de/warden/internal/domain"
)

// safeBuffer is a concurrency-safe writer for the client goroutine.
type safeBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (s *safeBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}
func (s *safeBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// clientCount exposes the registered client count for test synchronization.
func (s *Server) clientCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.clients)
}

func TestServerClientRoundTrip(t *testing.T) {
	gitDir := t.TempDir()
	srv := NewServer(gitDir)
	if srv == nil {
		t.Fatal("NewServer returned nil — socket could not be created")
	}
	defer srv.Close()

	var buf safeBuffer
	done := make(chan error, 1)
	go func() { done <- Attach(context.Background(), gitDir, &buf) }()

	// Wait for the client to register before broadcasting, else early events drop.
	deadline := time.Now().Add(2 * time.Second)
	for srv.clientCount() == 0 {
		if time.Now().After(deadline) {
			t.Fatal("client never connected")
		}
		time.Sleep(5 * time.Millisecond)
	}

	srv.OnStep(application.StepEvent{Step: "test", Phase: application.StepStarted})
	srv.OnStep(application.StepEvent{Step: "test", Phase: application.StepOutput, Line: "=== RUN"})
	srv.OnStep(application.StepEvent{Step: "test", Phase: application.StepFinished,
		Result: domain.StepResult{Step: "test", Status: domain.StepPass}})
	srv.OnStep(application.StepEvent{Step: "review", Phase: application.StepFinished,
		Result: domain.StepResult{Step: "review", Status: domain.StepPass, Outcome: domain.StepSkipped, OutcomeReason: "no agent configured"}})
	srv.OnStep(application.StepEvent{Step: "lint", Phase: application.StepFinished,
		Result: domain.StepResult{Step: "lint", Status: domain.StepFail,
			Findings: []domain.Finding{{Severity: domain.SeverityHigh, File: "a.go", Line: 3, Message: "bad"}}}})
	srv.PublishDone(application.RunResult{Outcome: domain.OutcomePassed, Message: "pushed"})

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Attach: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Attach did not return after the done event")
	}

	out := buf.String()
	for _, want := range []string{"▶ test", "=== RUN", "✓ test\n", "✓ review: skipped, no agent configured", "✗ lint", "a.go:3", "bad", "passed", "pushed"} {
		if !strings.Contains(out, want) {
			t.Errorf("stream missing %q:\n%s", want, out)
		}
	}
}

func TestAttach_NoRun(t *testing.T) {
	// No server listening → ErrNoRun.
	if err := Attach(context.Background(), t.TempDir(), &safeBuffer{}); err != ErrNoRun {
		t.Errorf("expected ErrNoRun, got %v", err)
	}
}

func TestServer_NilIsNoOp(t *testing.T) {
	var s *Server // NewServer can return nil; every method must tolerate it
	s.OnStep(application.StepEvent{})
	s.PublishDone(application.RunResult{})
	s.Close()
}

// Live is the background watcher's "is a gate running?" probe. It must be true
// exactly while a run publishes, and a socket file a crashed run left behind
// must read as no run — otherwise a stale file would pause the watcher forever.
func TestLive(t *testing.T) {
	gitDir := t.TempDir()
	if Live(gitDir) {
		t.Fatal("live with no socket")
	}
	srv := NewServer(gitDir)
	if srv == nil {
		t.Fatal("NewServer returned nil")
	}
	if !Live(gitDir) {
		t.Fatal("not live while a run publishes")
	}
	srv.Close()
	if Live(gitDir) {
		t.Fatal("live after the run closed its socket")
	}

	// A crashed run leaves the socket file with no listener behind it.
	stale := t.TempDir()
	srv = NewServer(stale)
	if srv == nil {
		t.Fatal("NewServer returned nil")
	}
	srv.ln.(*net.UnixListener).SetUnlinkOnClose(false)
	_ = srv.ln.Close()
	if _, err := os.Lstat(SocketPath(stale)); err != nil {
		t.Fatalf("expected a leftover socket file: %v", err)
	}
	t.Cleanup(func() { _ = os.Remove(SocketPath(stale)) })
	if Live(stale) {
		t.Fatal("a stale socket file read as a live run")
	}
	// A new run replaces the stale socket.
	next := NewServer(stale)
	if next == nil || !Live(stale) {
		t.Fatal("a stale socket blocked the next run from publishing")
	}
	next.Close()
}

// A second run must not unlink the socket of a run still in progress: that
// run's watchers, and the background watcher's gate probe, would lose it.
func TestNewServerLeavesALiveSocketAlone(t *testing.T) {
	gitDir := t.TempDir()
	first := NewServer(gitDir)
	if first == nil {
		t.Fatal("NewServer returned nil")
	}
	defer first.Close()
	if second := NewServer(gitDir); second != nil {
		second.Close()
		t.Fatal("a second run took over a live socket")
	}
	if !Live(gitDir) {
		t.Fatal("the first run's socket was removed")
	}
}

// #532: an attached viewer reads the same label as the run's own output; the
// outcome fields stay empty for an agent step that executed.
func TestRender_AgentThatRanHasNoVerdict(t *testing.T) {
	ev := eventFromStep(application.StepEvent{Step: "review", Phase: application.StepFinished,
		Result: domain.StepResult{Step: "review", Status: domain.StepPass, Agent: "claude"}})
	if ev.StepOutcome != "" || ev.StepReason != "" {
		t.Errorf("outcome fields changed: %+v", ev)
	}
	var b strings.Builder
	render(&b, ev)
	if got := b.String(); got != "✓ review: ran, no verdict read\n" {
		t.Errorf("line = %q", got)
	}
}
