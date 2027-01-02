package cli

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"strings"

	"go.klarlabs.de/warden/internal/domain"
	"go.klarlabs.de/warden/internal/service"
)

// cmdReattest handles `warden reattest`: give an un-noted commit — typically a
// squash-merge commit on the base branch — a provenance note carried from the
// already-validated commit whose tree it reproduces, re-signed locally. It
// closes the squash-merge gap so `warden doctor`/`audit` on the base branch stay
// green, without a hosted bot or a CI signing key: the maintainer, whose key is
// already trusted, vouches locally. Exits non-zero when no content-identical
// validated commit exists (so nothing was written).
func cmdReattest(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("reattest", flag.ContinueOnError)
	fs.SetOutput(stderr)
	commit := fs.String("commit", "HEAD", "commit to re-attest")
	all := fs.Bool("all", false, "re-attest every recoverable commit since adoption (see --branch)")
	branch := fs.String("branch", "", "branch to sweep with --all (default: current)")
	push := fs.Bool("push", false, "push the re-attestation note to the remote")
	dryRun := fs.Bool("dry-run", false, "report what --all would do and write nothing")
	runner := fs.String("runner", "", "this runner's identity (as for `run --proof-key tree`): a source run with commit-scoped steps is re-attested only by re-running them on the commit, under a matching fingerprint (ADR 0013)")
	check := fs.Bool("check", false, "say whether reattest would carry --source's gate over, and write nothing")
	source := fs.String("source", "", "with --check: the head whose gate would be carried over")
	tree := fs.String("tree", "", "with --check: the tree the merge would have, e.g. that of a forge's test merge")
	asJSON := fs.Bool("json", false, "with --check: print the result as JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	given := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { given[f.Name] = true })
	if *check {
		for _, name := range []string{"commit", "all", "branch", "push", "dry-run"} {
			if given[name] {
				_, _ = fmt.Fprintf(stderr, "warden: --%s does not apply to --check, which writes nothing\n", name)
				return 2
			}
		}
		for _, name := range []string{"source", "tree", "runner"} {
			if f := fs.Lookup(name); given[name] && f.Value.String() == "" {
				_, _ = fmt.Fprintf(stderr, "warden: --%s is empty, so what it asks cannot be checked\n", name)
				return 2
			}
		}
		if *source == "" {
			_, _ = fmt.Fprintln(stderr, "warden: --check needs --source <head>")
			return 2
		}
	} else if given["source"] || given["tree"] || given["json"] {
		_, _ = fmt.Fprintln(stderr, "warden: --source, --tree and --json apply to --check")
		return 2
	}
	if rejectExtraArgs(fs, stderr, "reattest", "commit") {
		return 2
	}
	svc, err := newService(autoApprover{})
	if err != nil {
		return fail(stderr, err)
	}
	if *check {
		res, err := svc.ReattestCheck(context.Background(), *source, service.ReattestCheckOptions{Tree: *tree, Runner: *runner})
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "warden: could not tell: %v\n", err)
			return exitCouldNotTell
		}
		return reportReattestCheck(stdout, stderr, res, *asJSON)
	}
	if *all {
		if *dryRun {
			return reattestPlan(svc, *branch, stdout, stderr)
		}
		return reattestAll(svc, *branch, *push, *runner, stdout, stderr)
	}
	if *dryRun {
		// Only the sweep has a plan worth previewing; for one commit the answer
		// is the command itself. Saying so beats silently ignoring the flag.
		_, _ = fmt.Fprintln(stderr, "warden: --dry-run applies to --all")
		return 2
	}
	res, err := svc.ReattestWith(*commit, service.ReattestOptions{Push: *push, Runner: *runner})
	if err != nil {
		return fail(stderr, err)
	}
	return reportReattest(stdout, res, *push)
}

// exitCouldNotTell is --check's exit when this clone cannot answer: 0 is yes,
// 1 is no, 2 a usage error.
const exitCouldNotTell = 3

// reportReattestCheck prints what a check found and returns its exit code: 0
// when nothing stands in the way.
func reportReattestCheck(stdout, stderr io.Writer, res service.ReattestCheckResult, asJSON bool) int {
	code := 0
	switch {
	case res.CouldNotTell:
		code = exitCouldNotTell
	case !res.Would:
		code = 1
	}
	if asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(res); err != nil {
			return fail(stderr, err)
		}
		return code
	}
	first := func(state string) string {
		for _, c := range res.Conditions {
			if c.State == state {
				return c.Why
			}
		}
		return ""
	}
	switch {
	case res.Would:
		again := "running nothing again"
		if len(res.Steps) > 0 {
			again = "running " + stepList(res.Steps) + " again there (how that ends is not known)"
		}
		_, _ = fmt.Fprintf(stdout, "warden: reattest would carry %s's gate to a commit with %s's tree, %s.\n", short(res.Carries), short(res.Source), again)
	case res.CouldNotTell:
		_, _ = fmt.Fprintf(stdout, "warden: could not tell whether reattest would carry a gate to the merge of %s: %s.\n", short(res.Source), first("could not tell"))
	default:
		_, _ = fmt.Fprintf(stdout, "warden: reattest would NOT carry a gate to the merge of %s: %s.\n", short(res.Source), first("not met"))
	}
	for _, c := range res.Conditions {
		line := c.State
		if c.Why != "" {
			line += ": " + c.Why
		}
		_, _ = fmt.Fprintf(stdout, "  %-12s %s\n", c.Name, line)
	}
	return code
}

// reportReattest renders one commit's re-attestation and returns the exit
// code: 0 when the commit now carries a proof, 1 otherwise.
func reportReattest(stdout io.Writer, res service.ReattestResult, push bool) int {
	pushed := ""
	if push {
		pushed = " and pushed"
	}
	switch {
	case res.Yielded != "":
		_, _ = fmt.Fprintf(stdout, "warden: %s was already proven on the remote by the time of the push; that note stands.\n", short(res.Target))
		return 0
	case res.Refused:
		_, _ = fmt.Fprintf(stdout, "warden: not re-attesting %s from %s: its run's commit-scoped steps (%s) must be re-run on %s, and were not: %s. Nothing was written; run the gate on %s.\n",
			short(res.Target), short(res.Source), stepList(res.NotRechecked), short(res.Target), strings.Join(res.RecheckWhy, "; "), short(res.Target))
		return 1
	case res.AlreadyHad && len(res.RecheckRefused) > 0:
		_, _ = fmt.Fprintf(stdout, "warden: %s already carries a rechecked note that is NOT a proof: %s: %s.\n",
			short(res.Target), domain.ReasonRecheckRefused, strings.Join(res.RecheckRefused, "; "))
		return 1
	case len(res.NotRechecked) > 0:
		return reportNotRechecked(stdout, res, push)
	case res.AlreadyHad:
		_, _ = fmt.Fprintf(stdout, "warden: %s already carries a valid note; nothing to re-attest.\n", short(res.Target))
		return 0
	case res.Wrote && len(res.Rechecked) > 0:
		_, _ = fmt.Fprintf(stdout, "warden: re-attested %s from tree-identical validated %s: carried its tree-scoped verdicts and re-ran %s on %s%s.\n",
			short(res.Target), short(res.Source), stepList(res.Rechecked), short(res.Target), pushed)
		return 0
	case res.Wrote:
		_, _ = fmt.Fprintf(stdout, "warden: re-attested %s from tree-identical validated %s%s.\n", short(res.Target), short(res.Source), pushed)
		return 0
	default:
		_, _ = fmt.Fprintf(stdout, "warden: no validated commit reproduces %s's tree; not re-attesting.\n", short(res.Target))
		return 1
	}
}

// reattestAll sweeps a branch, closing every recoverable provenance gap in one
// pass — the form that actually gets run after a squash-merge, as opposed to
// remembering a SHA per merge. An empty sweep is success, not failure: it means
// the branch has no recoverable gap, which is the state we want.
func reattestAll(svc *service.Service, branch string, push bool, runner string, stdout, stderr io.Writer) int {
	results, err := svc.ReattestAllWith(branch, service.ReattestOptions{Push: push, Runner: runner}, func(sha string, n, total int) {
		// Per-commit, before the work: a sweep over a trunk is minutes long and
		// silence is indistinguishable from a hang.
		_, _ = fmt.Fprintf(stdout, "warden: [%d/%d] %s\n", n, total, short(sha))
	})
	if err != nil {
		return fail(stderr, err)
	}
	if len(results) == 0 {
		// Say what actually happened. A no-op sweep WITH --push still published
		// any notes an earlier push-less run left local, and reporting only
		// "nothing to re-attest" would leave the reader unsure whether the remote
		// is now current — which is the whole question they ran this to answer.
		msg := "warden: nothing to re-attest; no unverified commit has a validated tree-identical source."
		if push {
			msg += "\nwarden: pushed notes to the remote (no-op if it was already current)."
		}
		_, _ = fmt.Fprintln(stdout, msg)
		return 0
	}
	proven, unproven := 0, 0
	for i := range results {
		if reportReattest(stdout, results[i], false) == 0 {
			proven++
		} else {
			unproven++
		}
	}
	if unproven > 0 {
		_, _ = fmt.Fprintf(stdout, "warden: %d of these are NOT proven: run the gate on each.\n", unproven)
	}
	suffix := "run `warden reattest --all --push` to publish them"
	if push {
		suffix = "pushed to the remote"
	}
	_, _ = fmt.Fprintf(stdout, "warden: %d commit(s) re-attested; %s.\n", proven, suffix)
	return 0
}

// reattestPlan answers "what would this do" without writing, which omitting
// --push was mistaken for and is not: that still files local notes.
func reattestPlan(svc *service.Service, branch string, stdout, stderr io.Writer) int {
	plan, err := svc.ReattestPlan(branch)
	if err != nil {
		return fail(stderr, err)
	}
	if len(plan) == 0 {
		_, _ = fmt.Fprintln(stdout, "warden: nothing to re-attest; no unverified commit has a validated tree-identical source.")
		return 0
	}
	for i := range plan {
		r := &plan[i]
		_, _ = fmt.Fprintf(stdout, "warden: would re-attest %s from tree-identical validated %s", short(r.Target), short(r.Source))
		switch {
		case r.Refused:
			_, _ = fmt.Fprintf(stdout, ", but would REFUSE: %s, and this machine has no signing key to record that.\n",
				service.NotRecheckedReason(r.Target, r.NotRechecked, r.RecheckWhy...))
		case len(r.NotRechecked) > 0:
			_, _ = fmt.Fprintf(stdout, ", NOT proven: %s.\n", service.NotRecheckedReason(r.Target, r.NotRechecked, r.RecheckWhy...))
		default:
			_, _ = fmt.Fprintln(stdout, ".")
		}
	}
	_, _ = fmt.Fprintf(stdout, "warden: %d commit(s) would be re-attested; nothing was written.\n", len(plan))
	return 0
}

// reportNotRechecked reports a relocation that does not prove its target
// (ADR 0011): the source run had commit-scoped steps, which never ran on the
// target. It exits 1, because the target is still unproven, however the note
// came to be written, refused or already there; the line says why and what
// fixes it.
func reportNotRechecked(stdout io.Writer, res service.ReattestResult, push bool) int {
	reason := service.NotRecheckedReason(res.Target, res.NotRechecked, res.RecheckWhy...)
	switch {
	case res.Refused:
		_, _ = fmt.Fprintf(stdout, "warden: not re-attesting %s from %s: %s. This machine has no signing key, "+
			"and an unsigned partial note would pass an older warden's verify, so nothing was written.\n",
			short(res.Target), short(res.Source), reason)
	case res.AlreadyHad:
		_, _ = fmt.Fprintf(stdout, "warden: %s already carries a re-attestation that is NOT a proof: %s.\n",
			short(res.Target), reason)
	default:
		suffix := ""
		if push {
			suffix = " and pushed it"
		}
		_, _ = fmt.Fprintf(stdout, "warden: recorded a PARTIAL re-attestation of %s from %s%s; it is NOT a proof "+
			"and `warden verify` refuses it: %s.\n", short(res.Target), short(res.Source), suffix, reason)
	}
	return 1
}
