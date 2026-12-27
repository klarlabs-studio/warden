package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"go.klarlabs.de/warden/internal/application"
	"go.klarlabs.de/warden/internal/domain"
	"go.klarlabs.de/warden/internal/service"
)

const runUsage = "usage: warden run <pre-commit|pre-push> [--attest-only | --publish | --local] [--timings-json PATH] [--proof-key tree --runner ID] [--merge-result REMOTE/BASE] [--existing-hook FILE [-- ARGS...]]"

// runOptions are the flags `warden run` takes after the hook name.
type runOptions struct {
	attestOnly bool
	// timingsPath, when set, receives the run's step timings as a
	// domain.TimingsReport, on a pass and a failure alike (#432).
	timingsPath string
	// proofKey is the proof key the caller chose (ADR 0010); tree adds a
	// signed tree scope to a passing pre-push note. runner is the runner
	// identity that scope binds, and means nothing without it.
	proofKey domain.ProofKey
	// proofKeyGiven: --proof-key was given, so the runner setting is not used.
	proofKeyGiven bool
	runner        string
	// mergeResult, "<remote>/<base>", makes a pre-push run gate the merge
	// result a forge's update-branch would make of HEAD and that base, in
	// place of HEAD (ADR 0012). A caller's flag, never a .warden.yaml key.
	mergeResult string
	// publish makes a gate started by hand publish its note and commit; local
	// says that no publication is wanted, so its absence is a success (ADR 0016
	// §1.4).
	publish, local bool
	// existingHook is the hook the repository had before warden, which the
	// shim names, and hookArgs git's own arguments to it (#559).
	existingHook string
	hookArgs     []string
}

// flagValue reads a "--name VALUE" or "--name=VALUE" flag at args[*i],
// advancing *i past a separate value. ok is false when args[*i] is not name.
func flagValue(args []string, i *int, name string) (value string, ok bool, err error) {
	a := args[*i]
	switch {
	case a == name:
		if *i+1 >= len(args) {
			return "", true, fmt.Errorf("%s needs a value", name)
		}
		*i++
		value = args[*i]
	case strings.HasPrefix(a, name+"="):
		value = strings.TrimPrefix(a, name+"=")
	default:
		return "", false, nil
	}
	if value == "" {
		return "", true, fmt.Errorf("%s needs a value", name)
	}
	return value, true, nil
}

// parseRunArgs reads the flags after the hook name. It is parsed by hand
// rather than through a FlagSet because the hook name is positional and git
// invokes this with its own argv.
func parseRunArgs(args []string) (runOptions, error) {
	opts := runOptions{proofKey: domain.ProofKeyCommit}
	for i := 0; i < len(args); i++ {
		a := args[i]
		if v, ok, err := flagValue(args, &i, "--proof-key"); ok {
			if err != nil {
				return opts, err
			}
			if opts.proofKey, err = domain.ParseProofKey(v); err != nil {
				return opts, err
			}
			opts.proofKeyGiven = true
			continue
		}
		if v, ok, err := flagValue(args, &i, "--merge-result"); ok {
			if err != nil {
				return opts, err
			}
			if _, _, err := service.ParseMergeBase(v); err != nil {
				return opts, err
			}
			opts.mergeResult = v
			continue
		}
		if v, ok, err := flagValue(args, &i, "--existing-hook"); ok {
			if err != nil {
				return opts, err
			}
			opts.existingHook = v
			continue
		}
		if a == "--" {
			opts.hookArgs = args[i+1:]
			break
		}
		if v, ok, err := flagValue(args, &i, "--runner"); ok {
			if err != nil {
				return opts, err
			}
			opts.runner = v
			continue
		}
		switch {
		case a == "--attest-only":
			opts.attestOnly = true
		case a == "--publish":
			opts.publish = true
		case a == "--local":
			opts.local = true
		case a == "--timings-json":
			if i+1 >= len(args) {
				return opts, errors.New("--timings-json needs a file path")
			}
			i++
			opts.timingsPath = args[i]
		case strings.HasPrefix(a, "--timings-json="):
			opts.timingsPath = strings.TrimPrefix(a, "--timings-json=")
			if opts.timingsPath == "" {
				return opts, errors.New("--timings-json needs a file path")
			}
		default:
			return opts, fmt.Errorf("unknown argument %q", a)
		}
	}
	if opts.attestOnly && (opts.publish || opts.local) || opts.publish && opts.local {
		return opts, errors.New("--attest-only, --publish and --local exclude each other")
	}
	if (opts.publish || opts.local) && (opts.mergeResult != "" || opts.existingHook != "") {
		return opts, errors.New("--publish and --local are for a gate started by hand")
	}
	if opts.existingHook == "" && opts.hookArgs != nil {
		return opts, errors.New("arguments after -- are git's, for --existing-hook")
	}
	if opts.existingHook != "" && (opts.attestOnly || opts.mergeResult != "") {
		return opts, errors.New("--existing-hook is for a push git makes; --attest-only and --merge-result push nothing")
	}
	if opts.proofKey == domain.ProofKeyEquivalent {
		return opts, errors.New("--proof-key equivalent is a verify key: a run proves a merge result with --merge-result <remote>/<base>")
	}
	if opts.runner != "" && opts.proofKey != domain.ProofKeyTree {
		return opts, errors.New("--runner binds a tree-scoped proof; it needs --proof-key tree")
	}
	if opts.proofKey == domain.ProofKeyTree && strings.TrimSpace(opts.runner) == "" {
		return opts, errors.New("--proof-key tree needs --runner ID: the runner identity covers the toolchain and environment the probe cannot see")
	}
	return opts, nil
}

// renderTimings prints how long the gate waited for its prefix (#542), when
// it had one, then how long each step took, then each parallel batch. A
// single-step batch is the step itself and is not repeated. Nothing is printed
// for a run that timed nothing.
func renderTimings(w io.Writer, tm *domain.RunTimings, queuedMS *int64) {
	if queuedMS != nil {
		_, _ = fmt.Fprintf(w, "warden: queued %s for the gate prefix (not part of validation)\n", fmtMillis(*queuedMS))
	}
	if tm == nil || len(tm.Steps) == 0 {
		return
	}
	_, _ = fmt.Fprintf(w, "warden: step timings (validation %s)\n", fmtMillis(tm.DurationMS))
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	for _, s := range tm.Steps {
		if s.DurationMS == nil {
			_, _ = fmt.Fprintf(tw, "  %s\t-\tnot run\n", s.Step)
			continue
		}
		state := string(s.Status)
		if s.Outcome != "" && s.Outcome != domain.StepExecuted && string(s.Outcome) != state {
			state += ", " + string(s.Outcome)
		}
		_, _ = fmt.Fprintf(tw, "  %s\t%s\t%s\n", s.Step, fmtMillis(*s.DurationMS), state)
	}
	_ = tw.Flush()
	for _, b := range tm.Batches {
		if !b.Parallel {
			continue
		}
		_, _ = fmt.Fprintf(w, "  batch %d (parallel: %s): %s\n", b.Index, domain.JoinSteps(b.Steps), fmtMillis(b.DurationMS))
	}
}

// fmtMillis renders a duration at a precision that suits its size: whole
// milliseconds under a second, tenths under a minute, seconds above.
func fmtMillis(ms int64) string {
	d := time.Duration(ms) * time.Millisecond
	switch {
	case d < time.Second:
		return d.String()
	case d < time.Minute:
		return d.Round(100 * time.Millisecond).String()
	default:
		return d.Round(time.Second).String()
	}
}

// writeTimingsReport writes the run's timings as a domain.TimingsReport. A
// run that ended in runErr reached no verdict and is reported as "error".
func writeTimingsReport(path string, res application.RunResult, runErr error) error {
	report := domain.TimingsReport{
		Schema:   domain.TimingsSchema,
		RunID:    res.RunID,
		Hook:     res.Hook,
		Outcome:  res.Outcome,
		Timings:  res.Timings,
		QueuedMS: res.QueuedMS,
	}
	if runErr != nil {
		report.Outcome = domain.TimingsOutcomeError
	}
	if res.Record != nil {
		report.CommitSHA = res.Record.CommitSHA
	}
	b, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(b, '\n'), 0o600)
}

// reportTimings writes the timings file when one was asked for. Timings are
// reporting, never part of the verdict: a file that cannot be written is a
// warning, and the run keeps its own exit code. A run that errored before
// validation started timed nothing and writes nothing.
func reportTimings(path string, res application.RunResult, runErr error, stderr io.Writer) {
	if path == "" || (runErr != nil && res.Timings == nil) {
		return
	}
	if err := writeTimingsReport(path, res, runErr); err != nil {
		_, _ = fmt.Fprintf(stderr, "warden: could not write step timings to %s: %v\n", path, err)
	}
}
