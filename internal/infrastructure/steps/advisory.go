package steps

import (
	"context"
	"fmt"
	"strings"
	"unicode/utf8"

	"go.klarlabs.de/warden/internal/application"
	"go.klarlabs.de/warden/internal/domain"
)

// advisoryOutputLimit bounds the command output an advisory step keeps in its
// local summary.
const advisoryOutputLimit = 4096

// AdvisoryStep runs a step whose result is shown and never decides the gate
// (Config.Advisory, ADR 0017). A failing exit, a timeout or a missing program
// is printed and the gate goes on; a zero exit is not reported as a pass
// either. The result carries no findings, no execution contract and no reuse:
// findings enter the note's public evidence and the pull-request comment, and
// a contract or a reuse would let the step count as a required step that ran.
type AdvisoryStep struct {
	inner application.Step
}

// NewAdvisoryStep wraps inner as an advisory step.
func NewAdvisoryStep(inner application.Step) AdvisoryStep { return AdvisoryStep{inner: inner} }

func (s AdvisoryStep) Name() domain.StepName { return s.inner.Name() }

func (s AdvisoryStep) Run(ctx context.Context, sc application.StepContext) (domain.StepResult, error) {
	res, err := s.inner.Run(ctx, sc)
	if err != nil {
		// warden itself could not run the step (not the command failing):
		// that stays an error, like for every other step.
		return res, err
	}
	// The output is shown whatever the exit: a reviewer that exits 0 may
	// still list findings, and showing them is the point. It is shown even
	// when a live stream carried it, because in a hook that stream goes to
	// an attach client or the TUI, if any, never to the hook's own terminal.
	summary := string(s.inner.Name()) + ": " + advisoryEnding(res) + ", advisory"
	if out := advisoryOutput(res); out != "" {
		summary += "\n" + out
	}
	return domain.StepResult{
		Step:          res.Step,
		Status:        domain.StepPass,
		Outcome:       domain.StepAdvisory,
		Summary:       summary,
		Fixed:         res.Fixed,
		Environment:   res.Environment,
		AgentBoundary: res.AgentBoundary,
		Agent:         res.Agent,
		Deadline:      res.Deadline,
	}, nil
}

// advisoryEnding says how the command ended, never "passed": "exit 0",
// "exit 1", "timed out", or "did not run (…)" when it never got to run.
func advisoryEnding(res domain.StepResult) string {
	if res.Status == domain.StepPass {
		// A cache hit or a staged prediction ran nothing now: say so, rather
		// than read as a command that just exited 0.
		if res.Reuse != nil || res.ExecutionOutcome() == domain.StepCached {
			return "exit 0 on an earlier run (cached, not run now)"
		}
		return "exit 0"
	}
	rule := ""
	if len(res.Findings) > 0 {
		rule = res.Findings[0].Rule
	}
	switch {
	case rule == "step/timeout":
		return "timed out"
	case res.Blocker != domain.BlockerNone:
		why := string(res.Blocker)
		if i := strings.Index(res.Summary, "("); i >= 0 && strings.HasSuffix(res.Summary, ")") {
			why = res.Summary[i+1 : len(res.Summary)-1]
		}
		return "did not run (" + why + ")"
	case res.ExitCode > 0:
		return fmt.Sprintf("exit %d", res.ExitCode)
	default:
		return "failed without an exit status"
	}
}

// advisoryOutput is what the command printed, for the local summary only:
// its own output when the step kept it, otherwise what its findings carried.
// A long output keeps its start and, longer, its end, where tools print their
// verdict, and says how much was left out.
func advisoryOutput(res domain.StepResult) string {
	out := strings.TrimSpace(res.Output)
	if out == "" {
		var parts []string
		for _, f := range res.Findings {
			if m := strings.TrimSpace(f.Message); m != "" {
				parts = append(parts, m)
			}
		}
		out = strings.Join(parts, "\n")
	}
	return keepEnds(out, advisoryOutputLimit)
}

// keepEnds shortens s to about limit bytes: a quarter from the start, the
// rest from the end, each cut on a rune boundary, with a line naming how
// many bytes were left out.
func keepEnds(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	head := limit / 4
	for head > 0 && !utf8.RuneStart(s[head]) {
		head--
	}
	tail := len(s) - (limit - head)
	for tail < len(s) && !utf8.RuneStart(s[tail]) {
		tail++
	}
	return s[:head] + fmt.Sprintf("\n… %d bytes left out …\n", tail-head) + s[tail:]
}
