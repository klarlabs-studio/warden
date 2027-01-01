package cli

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"slices"
	"time"
)

// refuseRelease is why the flags cannot ask for the release condition, "" when
// they can. A flag that would be ignored is refused: its caller means it to
// hold.
func refuseRelease(fs *flag.FlagSet, keys string, maxAge time.Duration) string {
	allowed := []string{"release", "max-age", "commit", "key", "json", "quiet", "against"}
	var msg string
	fs.Visit(func(f *flag.Flag) {
		if !slices.Contains(allowed, f.Name) {
			msg = "--release cannot be used with --" + f.Name
		}
	})
	switch {
	case fs.Lookup("release").Value.String() != "true":
		return "--max-age needs --release"
	case msg != "":
		return msg
	case flagGiven(fs, "against") && fs.Lookup("against").Value.String() == "":
		// An unset variable in a release job must not drop the comparison.
		return "--against needs a target, e.g. origin/main"
	case len(splitList(keys)) == 0:
		return "--release needs --key: who may vouch for a release is not read from the commit under test"
	case maxAge < 0:
		return "--max-age cannot be negative"
	}
	return ""
}

func flagGiven(fs *flag.FlagSet, name string) (given bool) {
	fs.Visit(func(f *flag.Flag) { given = given || f.Name == name })
	return given
}

// runVerifyRelease exits 0 when the release condition is met and 1 when it is
// not, or cannot be judged.
func runVerifyRelease(commit, against string, keys []string, maxAge time.Duration, jsonOut, quiet bool, stdout, stderr io.Writer) int {
	svc, err := newService(autoApprover{})
	if err != nil {
		return fail(stderr, err)
	}
	res, err := svc.VerifyRelease(commit, against, keys, maxAge)
	if err != nil {
		return fail(stderr, err)
	}
	code := 0
	if !res.Met {
		code = 1
	}
	switch {
	case quiet:
	case jsonOut:
		if err := json.NewEncoder(stdout).Encode(res); err != nil {
			return fail(stderr, err)
		}
	default:
		verdict := "met"
		if !res.Met {
			verdict = "not met"
		}
		_, _ = fmt.Fprintf(stdout, "warden: release condition %s for %s\n", verdict, short(res.Commit))
		switch {
		case res.ReferenceError != "":
			_, _ = fmt.Fprintf(stdout, "  unmet: %s\n", res.ReferenceError)
		case res.Reference != "":
			_, _ = fmt.Fprintf(stdout, "  with the release steps of %s at %s\n", res.Reference, short(res.ReferenceSHA))
		}
		for _, s := range res.Steps {
			if s.Met {
				_, _ = fmt.Fprintf(stdout, "  ok    %s on %s, run of %s\n", s.Step, s.Platform, s.At)
			} else {
				_, _ = fmt.Fprintf(stdout, "  unmet %s: %s\n", s.Step, s.Why)
			}
		}
	}
	return code
}
