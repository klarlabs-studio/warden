package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"

	"github.com/mattn/go-isatty"

	"go.klarlabs.de/warden/internal/infrastructure/releasecheck"
	"go.klarlabs.de/warden/internal/service"
)

// noCheckWhenSet are the variables that mean CI, a git hook or a step of a
// gate. With any of them set, whatever its value, nothing is asked (#592).
var noCheckWhenSet = []string{
	"CI", "CONTINUOUS_INTEGRATION", "GITHUB_ACTIONS", "GITLAB_CI", "JENKINS_URL", "TF_BUILD",
	"BUILDKITE", "CIRCLECI", "TRAVIS", "TEAMCITY_VERSION", "DRONE", "BITBUCKET_BUILD_NUMBER",
	"GIT_DIR", "GIT_INDEX_FILE", "GIT_PREFIX", "WARDEN_HOOK",
}

// Seams for tests: whether a person is at a terminal, and the way out.
var (
	atTerminal = func() bool {
		return isatty.IsTerminal(os.Stdin.Fd()) && isatty.IsTerminal(os.Stderr.Fd())
	}
	releaseTransport http.RoundTripper
)

// releaseNotice is what is known about a newer release, for version and doctor
// alone: never for a command that does warden's work.
func releaseNotice() releasecheck.Result {
	unchecked := releasecheck.Result{Status: releasecheck.NotChecked}
	switch strings.ToLower(strings.TrimSpace(os.Getenv("WARDEN_UPDATE_CHECK"))) {
	case "off", "false", "0":
		return unchecked
	}
	set := func(name string) bool { _, ok := os.LookupEnv(name); return ok }
	if !atTerminal() || slices.ContainsFunc(noCheckWhenSet, set) {
		return unchecked
	}
	dir, on := service.UpdateCheck()
	if !on {
		return unchecked
	}
	return releasecheck.Check(context.Background(), dir, Version, releaseTransport)
}

// printReleaseNotice adds one line when a newer release is out. It goes to
// stderr, so what other programs read stays as it is.
func printReleaseNotice(stderr io.Writer) {
	r := releaseNotice()
	if r.Status != releasecheck.Available {
		return
	}
	security := ""
	if r.SecurityFix {
		security = "; a release in between fixes a security problem"
	}
	_, _ = fmt.Fprintf(stderr, "warden %s is out, you have %s%s\n", r.Latest, r.Current, security)
}

// cmdVersion handles `warden version [--json]`.
func cmdVersion(args []string, stdout, stderr io.Writer) int {
	if slices.Contains(args, "--json") {
		if err := json.NewEncoder(stdout).Encode(struct {
			Version     string              `json:"version"`
			UpdateCheck releasecheck.Result `json:"update_check"`
		}{Version, releaseNotice()}); err != nil {
			return fail(stderr, err)
		}
		return 0
	}
	_, _ = fmt.Fprintln(stdout, "warden "+Version)
	printReleaseNotice(stderr)
	return 0
}
