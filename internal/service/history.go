package service

import (
	"context"
	"errors"
	"fmt"
	"time"

	"go.klarlabs.de/warden/internal/application"
	"go.klarlabs.de/warden/internal/domain"
	"go.klarlabs.de/warden/internal/infrastructure/runhistory"
	"go.klarlabs.de/warden/internal/infrastructure/signing"
	"go.klarlabs.de/warden/internal/infrastructure/userconfig"
)

// historyByDefault is whether a user who set nothing gets a run history: yes,
// because one nobody switched on is empty when it is needed (ADR 0022, D5).
const historyByDefault = true

// historyTime bounds how long a finished run waits for its line, whatever the
// disk does. A line takes about a millisecond.
const historyTime = 250 * time.Millisecond

// HistoryEnabled reports whether this user keeps a run history. It is the
// user's setting, never the repository's. A config.yaml that cannot be read,
// or that holds something warden ignored, switches it off unless it sets
// history: what it would have said is not known.
func HistoryEnabled() bool {
	dir, err := signing.DefaultDir()
	if err != nil {
		return false
	}
	s, err := userconfig.Load(dir)
	if err != nil {
		return false
	}
	if s.History != nil {
		return *s.History
	}
	return historyByDefault && len(s.Ignored) == 0
}

// History summarizes this clone's runs since the given time; the zero time
// means all, and "" every hook.
func (s *Service) History(since time.Time, hook domain.Hook) (domain.HistoryReport, error) {
	common, err := s.repo.CommonDir()
	if err != nil {
		return domain.HistoryReport{}, err
	}
	all, unread, err := runhistory.ReadClone(common)
	if err != nil {
		return domain.HistoryReport{}, err
	}
	entries := make([]domain.HistoryEntry, 0, len(all))
	for i := range all {
		if !all[i].At.Before(since) && (hook == "" || all[i].Hook == hook) {
			entries = append(entries, all[i])
		}
	}
	rep := domain.ReportHistory(entries)
	rep.Unread = unread
	return rep, nil
}

// historyRun is a run on its way into the history; nil when none is kept.
type historyRun struct {
	gitDir string
	entry  domain.HistoryEntry
	append func(gitDir string, e *domain.HistoryEntry) error
}

func (s *Service) startHistory(hook domain.Hook) *historyRun {
	if !HistoryEnabled() {
		return nil
	}
	gitDir, err := s.repo.CommonDir() // it outlives a linked worktree
	if err != nil {
		return nil // the run says why
	}
	h := &historyRun{gitDir: gitDir, append: runhistory.Append, entry: domain.HistoryEntry{
		Schema: domain.HistorySchema, At: time.Now().UTC(), Hook: hook, Warden: s.version,
	}}
	// The content the run starts on. A run whose content cannot be named is
	// recorded all the same; it is just never recognized as a repeat.
	if hook == domain.PreCommit {
		h.entry.Tree, _ = s.repo.IndexTree()
	} else {
		tip := s.runner.Settings.ExpectedPushTip
		if tip == "" {
			tip, _ = s.repo.HeadSHA()
		}
		h.entry.Tree, _ = s.repo.TreeSHA(tip)
	}
	return h
}

// finish writes the line, and returns a notice when it could not. It returns
// after historyTime at the latest, and at once when the run is interrupted
// meanwhile.
func (h *historyRun) finish(ctx context.Context, res application.RunResult, runErr error) string {
	if h == nil {
		return ""
	}
	h.entry.Run = res.RunID
	h.entry.WallMS = time.Since(h.entry.At).Milliseconds()
	h.entry.QueuedMS = res.QueuedMS
	h.entry.Result = historyResult(ctx, res, runErr)
	h.entry.Steps = domain.HistorySteps(res.Timings)
	if res.Timings != nil {
		h.entry.ValidationMS = &res.Timings.DurationMS
	}

	interrupted := ctx.Done()
	if ctx.Err() != nil {
		interrupted = nil // already interrupted: this line says so
	}
	done := make(chan error, 1)
	go func() { done <- h.append(h.gitDir, &h.entry) }()
	limit := time.NewTimer(historyTime)
	defer limit.Stop()
	select {
	case err := <-done:
		if err != nil {
			return fmt.Sprintf("this run is not in the run history: %v", err)
		}
		return ""
	case <-limit.C:
		return fmt.Sprintf("this run may not be in the run history: writing it took longer than %v", historyTime)
	case <-interrupted:
		return ""
	}
}

func historyResult(ctx context.Context, res application.RunResult, runErr error) domain.HistoryResult {
	var queue *application.GateQueueEnded
	switch {
	case ctx.Err() != nil:
		return domain.HistoryInterrupted
	case errors.As(runErr, &queue):
		// No gate ran: somebody cancelled the wait, or the queue is broken.
		if queue.Cancelled {
			return domain.HistoryInterrupted
		}
		return domain.HistoryEnvironment
	case errors.Is(runErr, application.ErrGateQueueUnusable):
		return domain.HistoryEnvironment
	case runErr != nil:
		return domain.HistoryError
	case res.ReusedGate != nil:
		return domain.HistoryReused
	case res.Outcome == domain.OutcomePassed:
		return domain.HistoryPass
	case res.Blocker != domain.BlockerNone:
		return domain.HistoryEnvironment
	case res.Outcome == domain.OutcomeAborted:
		return domain.HistoryError
	}
	return domain.HistoryFail
}
