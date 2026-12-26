package cli

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"go.klarlabs.de/warden/internal/domain"
	"go.klarlabs.de/warden/internal/service"
)

// cmdReport handles `warden report`: where the time of this clone's gate runs
// went, from the local run history (#562).
func cmdReport(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("report", flag.ContinueOnError)
	fs.SetOutput(stderr)
	days := fs.Int("days", 0, "only runs of the last N days (default: all that are kept)")
	hookName := fs.String("hook", "", "only this hook: pre-commit or pre-push")
	asJSON := fs.Bool("json", false, "print the report as JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if rejectExtraArgs(fs, stderr, "report", "") {
		return 2
	}
	if *days < 0 {
		_, _ = fmt.Fprintln(stderr, "warden: --days must not be negative")
		return 2
	}
	var hook domain.Hook
	if *hookName != "" {
		var err error
		if hook, err = domain.ParseHook(*hookName); err != nil {
			_, _ = fmt.Fprintf(stderr, "warden: %v\n", err)
			return 2
		}
	}
	svc, err := newService(autoApprover{})
	if err != nil {
		return fail(stderr, err)
	}
	var since time.Time
	if *days > 0 {
		since = time.Now().AddDate(0, 0, -*days)
	}
	rep, err := svc.History(since, hook)
	if err != nil {
		return fail(stderr, err)
	}
	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(rep); err != nil {
			return fail(stderr, err)
		}
		return 0
	}
	if !service.HistoryEnabled() {
		_, _ = fmt.Fprintln(stdout, "The run history is off (config.yaml in warden's user config directory). New runs are not recorded.")
	}
	renderReport(stdout, &rep)
	return 0
}

func renderReport(w io.Writer, rep *domain.HistoryReport) {
	p := func(format string, a ...any) { _, _ = fmt.Fprintf(w, format, a...) }
	if rep.Runs == 0 {
		p("No runs are recorded for this clone.\n")
		return
	}
	const day = "2006-01-02"
	p("%s, %s to %s (local, not signed)\n", plural(rep.Runs, "run"), rep.From.Local().Format(day), rep.To.Local().Format(day))
	var results []string
	for _, r := range []domain.HistoryResult{domain.HistoryPass, domain.HistoryReused, domain.HistoryFail,
		domain.HistoryEnvironment, domain.HistoryInterrupted, domain.HistoryError} {
		if n := rep.Results[r]; n > 0 {
			results = append(results, fmt.Sprintf("%d %s", n, historyWord(r)))
		}
	}
	p("  %s\n", strings.Join(results, ", "))

	p("\nTime per step, longest first\n")
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(tw, "  step\tran\tmedian\t95% within\ttotal\tcached or skipped")
	for i := range rep.Steps {
		s := &rep.Steps[i]
		_, _ = fmt.Fprintf(tw, "  %s\t%d\t%s\t%s\t%s\t%d\n", printable(s.Name), s.Ran.Count, measured(s.Ran.MedianMS), measured(s.Ran.P95MS), fmtMillis(s.Ran.TotalMS), s.NotRun)
	}
	_ = tw.Flush()
	p("  Steps run side by side, so their times add up to work, not to time on the clock.\n")

	p("\nChecks and waiting\n")
	p("  checks   %s\n", describeDurations(rep.Checks))
	if rep.Waiting.Count > 0 {
		p("  waiting  %s, for the gate prefix\n", describeDurations(rep.Waiting))
	}

	p("\nThe same content checked again\n")
	if rep.Repeats.Runs == 0 {
		p("  no repeated runs\n")
	} else {
		var after []string
		for _, r := range []domain.HistoryResult{domain.HistoryFail, domain.HistoryEnvironment, domain.HistoryInterrupted, domain.HistoryError, domain.HistoryPass} {
			if n := rep.Repeats.After[r]; n > 0 {
				after = append(after, fmt.Sprintf("%d after one that %s", n, historyWord(r)))
			}
		}
		p("  %d repeated, %s in all: %s\n", rep.Repeats.Runs, fmtMillis(rep.Repeats.WallMS), strings.Join(after, ", "))
	}

	p("\nMost frequent failures\n")
	failing := slices.DeleteFunc(slices.Clone(rep.Steps), func(s domain.StepReport) bool { return s.Failures == 0 })
	slices.SortStableFunc(failing, func(a, b domain.StepReport) int { return b.Failures - a.Failures })
	if len(failing) == 0 {
		p("  none\n")
	}
	for i := range failing {
		p("  %s: %s, last on %s\n", printable(failing[i].Name), plural(failing[i].Failures, "failure"), failing[i].LastFailure.Local().Format(day))
	}
	if rep.Unread > 0 {
		p("\n%s of the history could not be read and %s left out.\n", plural(rep.Unread, "line"), map[bool]string{true: "is", false: "are"}[rep.Unread == 1])
	}
}

func historyWord(r domain.HistoryResult) string {
	switch r {
	case domain.HistoryPass:
		return "passed"
	case domain.HistoryReused:
		return "reused a passed gate"
	case domain.HistoryFail:
		return "failed"
	case domain.HistoryEnvironment:
		return "stopped on the machine"
	case domain.HistoryInterrupted:
		return "was interrupted"
	}
	return "ended in an error"
}

func plural(n int, word string) string {
	if n == 1 {
		return "1 " + word
	}
	return fmt.Sprintf("%d %ss", n, word)
}

// measured is a percentile, or "-" when there are too few values for one.
func measured(ms *int64) string {
	if ms == nil {
		return "-"
	}
	return fmtMillis(*ms)
}

func describeDurations(d domain.Durations) string {
	if d.MedianMS == nil {
		return fmt.Sprintf("%s in %s", fmtMillis(d.TotalMS), plural(d.Count, "run"))
	}
	return fmt.Sprintf("%s in %s, median %s, 95%% within %s", fmtMillis(d.TotalMS), plural(d.Count, "run"), fmtMillis(*d.MedianMS), fmtMillis(*d.P95MS))
}

// printable drops control characters: a step can write to the history, and a
// name read back from it must not drive the terminal.
func printable(s string) string {
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r >= 0x7f && r < 0xa0 {
			return -1
		}
		return r
	}, s)
}
