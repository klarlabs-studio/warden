package tui

import (
	"fmt"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"go.klarlabs.de/warden/internal/application"
	"go.klarlabs.de/warden/internal/domain"
)

// spinnerFrames animate the running step; tickInterval drives the redraw.
var spinnerFrames = []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}

const tickInterval = 100 * time.Millisecond

// tickMsg drives the spinner/elapsed animation.
type tickMsg struct{}

func tick() tea.Cmd {
	return tea.Tick(tickInterval, func(time.Time) tea.Msg { return tickMsg{} })
}

type stepStatus int

const (
	stepPending stepStatus = iota
	stepRunning
	stepPass
	stepFail
)

type stepView struct {
	name     domain.StepName
	status   stepStatus
	started  time.Time
	finished time.Time
	// lastLine is the most recent output line the step emitted, shown as a live
	// tail beneath a running step.
	lastLine string
	// note qualifies a finished step that passed without executing, e.g.
	// "skipped, no agent configured", or an agent step that ran: "ran, no
	// verdict read" (#532). Empty when a command step executed.
	note string
}

// elapsed returns how long the step has run (live if still running).
func (s stepView) elapsed(now time.Time) time.Duration {
	if s.started.IsZero() {
		return 0
	}
	if s.status == stepRunning {
		return now.Sub(s.started)
	}
	return s.finished.Sub(s.started)
}

type phase int

const (
	phaseRunning phase = iota
	phaseApproving
	phaseDone
)

// model is the bubbletea model for a live run.
type model struct {
	events   chan tea.Msg
	hook     domain.Hook
	steps    []stepView
	findings []domain.Finding
	phase    phase
	// findingsCollapsed folds the findings list to a count line (toggle: f).
	findingsCollapsed bool

	// approval gate state, set while phaseApproving.
	approval application.ApprovalRequest
	resp     chan application.Decision

	// frame advances every tick to animate the spinner; now is refreshed each
	// tick so elapsed counters tick up. start/end bound the whole run.
	frame int
	now   time.Time
	start time.Time
	end   time.Time

	result application.RunResult
	runErr error
}

func newModel(hook domain.Hook, steps []domain.StepName, events chan tea.Msg) model {
	views := make([]stepView, len(steps))
	for i, s := range steps {
		views[i] = stepView{name: s, status: stepPending}
	}
	now := time.Now()
	return model{events: events, hook: hook, steps: views, phase: phaseRunning, now: now, start: now}
}

func (m model) Init() tea.Cmd { return tea.Batch(m.listen(), tick()) }

// listen blocks on the events channel and delivers the next message, so the
// synchronous runner's events drive the async UI.
func (m model) listen() tea.Cmd {
	return func() tea.Msg { return <-m.events }
}

func (m model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case stepMsg:
		m.applyStep(application.StepEvent(msg))
		return m, m.listen()

	case approvalMsg:
		m.phase = phaseApproving
		m.approval = msg.req
		m.resp = msg.resp
		return m, m.listen()

	case doneMsg:
		m.result = msg.res
		m.runErr = msg.err
		m.phase = phaseDone
		m.end = time.Now()
		return m, tea.Quit

	case tickMsg:
		m.frame++
		m.now = time.Now() // refresh so the running step's counter ticks up
		return m, tick()   // keep animating until the run completes (Quit stops it)

	case editorDoneMsg:
		return m, nil // the terminal is restored; the pending event listener persists

	case tea.KeyMsg:
		return m.handleKey(msg)
	}
	return m, nil
}

func (m *model) applyStep(e application.StepEvent) {
	for i := range m.steps {
		if m.steps[i].name != e.Step {
			continue
		}
		if e.Phase == application.StepStarted {
			m.steps[i].status = stepRunning
			m.steps[i].started = time.Now()
			return
		}
		if e.Phase == application.StepOutput {
			if line := strings.TrimSpace(e.Line); line != "" {
				m.steps[i].lastLine = line
			}
			return
		}
		m.steps[i].finished = time.Now()
		m.steps[i].lastLine = "" // a finished step drops its live tail
		if e.Result.Status == domain.StepFail {
			m.steps[i].status = stepFail
		} else {
			m.steps[i].status = stepPass
		}
		if l, ok := e.Result.Label(); ok {
			m.steps[i].note = l
		}
		m.findings = append(m.findings, e.Result.Findings...)
		return
	}
}

func (m model) handleKey(k tea.KeyMsg) (tea.Model, tea.Cmd) {
	if k.Type == tea.KeyCtrlC {
		return m, tea.Quit
	}

	// Findings controls work in any phase (a pending event listener persists, so
	// these return no new command). `f` folds the list; 1-9 opens the Nth
	// finding at its line in $EDITOR.
	key := strings.ToLower(k.String())
	if key == "f" && len(m.findings) > 0 {
		m.findingsCollapsed = !m.findingsCollapsed
		return m, nil
	}
	if len(key) == 1 && key[0] >= '1' && key[0] <= '9' {
		if n := int(key[0] - '0'); n <= len(m.findings) {
			return m, openFinding(m.findings[n-1])
		}
	}

	if m.phase != phaseApproving {
		return m, nil
	}
	switch key {
	case "y":
		m.resp <- application.Decision{Approved: true, Principal: "warden-tui", Rationale: "approved in TUI", Channel: domain.ApprovalTUI}
		m.phase = phaseRunning
		return m, m.listen()
	case "n":
		m.resp <- application.Decision{Approved: false, Principal: "warden-tui", Rationale: "declined in TUI", Channel: domain.ApprovalTUI}
		m.phase = phaseRunning
		return m, m.listen()
	}
	return m, nil
}

func (m model) View() string {
	var b strings.Builder
	b.WriteString(styHeading.Render("warden "+string(m.hook)) + "\n\n")

	var running domain.StepName
	for _, s := range m.steps {
		var line string
		if s.status == stepRunning {
			running = s.name
			line = styRun.Render("  "+spinnerFrames[m.frame%len(spinnerFrames)]+" "+string(s.name)) +
				styMuted.Render("  "+fmtDur(s.elapsed(m.now)))
			if s.lastLine != "" { // live output tail, dimmed and truncated
				line += "\n" + styMuted.Render("      "+truncateLine(s.lastLine, 72))
			}
		} else {
			line = "  " + m.stepGlyph(s.status) + " " + string(s.name)
			if s.note != "" { // not a plain pass: say so, never a bare ✓
				line += styMuted.Render(": " + s.note)
			}
			if !s.finished.IsZero() { // completed → show how long it took
				line += styMuted.Render("  " + fmtDur(s.elapsed(m.now)))
			}
		}
		b.WriteString(line + "\n")
	}

	if len(m.findings) > 0 {
		if m.findingsCollapsed {
			b.WriteString("\n" + styHeading.Render(fmt.Sprintf("findings (%d)", len(m.findings))) +
				styMuted.Render("  press f to expand") + "\n")
		} else {
			b.WriteString("\n" + styHeading.Render("findings") + "\n")
			for i, f := range m.findings {
				num := "  "
				if i < 9 { // 1-9 are openable; the rest still list, just unnumbered
					num = styMuted.Render(fmt.Sprintf("%d ", i+1))
				}
				b.WriteString("  " + num + renderFinding(f) + "\n")
			}
			b.WriteString(styMuted.Render("  f fold · 1-9 open in $EDITOR") + "\n")
		}
	}

	switch m.phase {
	case phaseApproving:
		b.WriteString("\n" + styRun.Render(fmt.Sprintf("approval required (risk=%s) — approve? [y/N]", m.approval.Risk)) + "\n")
	case phaseDone:
		b.WriteString("\n" + renderOutcome(m.result) + "\n")
		b.WriteString(styMuted.Render("total "+fmtDur(m.end.Sub(m.start))) + "\n")
	default:
		hint := "working…"
		if running != "" {
			hint = string(running) + "…"
		}
		b.WriteString("\n" + styMuted.Render(spinnerFrames[m.frame%len(spinnerFrames)]+" "+hint+"   (ctrl+c to abort)") + "\n")
	}
	return b.String()
}

// truncateLine clips s to max runes, adding an ellipsis, so a long output line
// never wraps and breaks the step list's layout.
func truncateLine(s string, width int) string {
	r := []rune(s)
	if len(r) <= width {
		return s
	}
	if width < 1 {
		return ""
	}
	return string(r[:width-1]) + "…"
}

// fmtDur formats a duration as a compact elapsed time: seconds under a minute
// (e.g. "1.4s"), else minutes+seconds ("1m03s").
func fmtDur(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	if d < time.Minute {
		return fmt.Sprintf("%.1fs", d.Seconds())
	}
	return fmt.Sprintf("%dm%02ds", int(d.Minutes()), int(d.Seconds())%60)
}

// stepGlyph renders a non-running step's status marker. The running step is
// drawn with the animated spinner in View.
func (m model) stepGlyph(s stepStatus) string {
	switch s {
	case stepRunning:
		return styRun.Render(spinnerFrames[m.frame%len(spinnerFrames)])
	case stepPass:
		return styPass.Render("✓")
	case stepFail:
		return styFail.Render("✗")
	default:
		return styMuted.Render("○")
	}
}

// findingPreviewLines caps how much of a finding the live frame shows.
//
// A shell step's finding message is the command's ENTIRE combined output, so a
// failing `go test` can be hundreds of lines. The frame is drawn inline and
// redrawn in place: once it exceeds the terminal height, everything above the
// last screenful is lost, and what the developer is left with is the tail —
// often just `FAIL` (#114). Previewing keeps the frame legible; the full output
// is printed to stdout after teardown, where scrollback keeps it.
const findingPreviewLines = 6

func renderFinding(f domain.Finding) string {
	loc := f.File
	if f.Line > 0 {
		loc = fmt.Sprintf("%s:%d", f.File, f.Line)
	}
	msg, truncated := previewLines(f.Message, findingPreviewLines)
	out := styMuted.Render(fmt.Sprintf("[%s] %s %s", f.Severity, loc, msg))
	if truncated {
		out += styMuted.Render(" … (full output below)")
	}
	return out
}

// previewLines returns at most n lines of s, and whether anything was dropped.
func previewLines(s string, n int) (string, bool) {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(lines) <= n {
		return s, false
	}
	return strings.Join(lines[:n], "\n"), true
}

func renderOutcome(res application.RunResult) string {
	style := styPass
	if res.Outcome != domain.OutcomePassed {
		style = styFail
	}
	return style.Render(string(res.Outcome)) + " — " + res.Message
}
