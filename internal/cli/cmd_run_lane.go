package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"go.klarlabs.de/warden/internal/application"
	"go.klarlabs.de/warden/internal/domain"
)

// cmdRunLane handles `warden run <schedule|release>`, the command a
// scheduler or a release job calls (ADR 0025). It is not a hook: its exit code
// says whether the lane's checks passed and their result was published.
func cmdRunLane(lane string, args []string, stdout, stderr io.Writer) int {
	if len(args) > 0 {
		_, _ = fmt.Fprintf(stderr, "warden: usage: warden run %s (it takes no arguments)\n", lane)
		return 2
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	svc, err := newService(autoApprover{}) // nothing here asks for approval
	if err != nil {
		return fail(stderr, err)
	}
	res, err := svc.RunLane(ctx, lane)
	for _, e := range res.NotHere {
		_, _ = fmt.Fprintf(stdout, "warden: not run here: %s (counts on %s)\n", e.Step, e.Platform)
	}
	if errors.Is(err, application.ErrNothingToRunHere) {
		printWarnings(stdout, application.RunResult{Warnings: res.Warnings})
		_, _ = fmt.Fprintf(stderr, "warden: %v\n", err)
		return exitEnvironment
	}
	if err != nil {
		return failRun(stderr, withCause(ctx, err))
	}
	printFindings(stdout, res.Findings)
	renderAdvisories(stdout, res.RunResult)
	printFailureLogs(stdout, res.RunResult)
	printWarnings(stdout, res.RunResult)
	if res.Outcome != domain.OutcomePassed {
		_, _ = fmt.Fprintf(stdout, "warden: %s did not pass for %s, recorded as %s: %s\n", lane, short(res.Commit), res.Verdict, res.Message)
		reportUnpublished(stderr, res)
		return exitForBlocker(res.Blocker)
	}
	_, _ = fmt.Fprintf(stdout, "warden: %s passed for %s on %s: %s\n", lane, short(res.Commit),
		strings.Join(res.Platforms, ", "), domain.DescribeSteps(res.Policy.Steps, res.StepLabels))
	if reportUnpublished(stderr, res) {
		return exitProvenanceIncomplete
	}
	return 0
}

// reportUnpublished says that a result did not reach the remote, and whether
// that is so.
func reportUnpublished(w io.Writer, res application.LaneResult) bool {
	if len(res.Unpublished) == 0 {
		return false
	}
	_, _ = fmt.Fprintf(w, "warden: the result is in this clone only: %s\n", strings.Join(res.Unpublished, "; "))
	return true
}
