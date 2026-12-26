package cli

import (
	"bufio"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"go.klarlabs.de/warden/internal/domain"
	"go.klarlabs.de/warden/internal/service"
)

// cmdInit handles `warden init [--hooks=...]`, installing the selected hooks,
// writing a starter config, and recording the adoption point.
func cmdInit(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("init", flag.ContinueOnError)
	fs.SetOutput(stderr)
	hooksFlag := fs.String("hooks", "", "comma-separated hooks to install (default: pre-commit,pre-push)")
	pinFlag := fs.String("pin", "", "the warden release the installed hooks pin, vX.Y.Z (default: the running warden, which must then be a release)")
	reAdopt := fs.Bool("re-adopt", false, "move the adoption point to HEAD on an already-adopted repository (narrows the audit range)")
	keep := fs.Bool("keep-existing", false, "keep a hook that is already there, such as Git LFS's, and run it next to warden instead of refusing")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if rejectExtraArgs(fs, stderr, "init", "") {
		return 2
	}

	selected, err := parseHooksFlag(*hooksFlag)
	if err != nil {
		return fail(stderr, err)
	}

	pin, err := hookPinFor(*pinFlag)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "warden: "+err.Error())
		return 2
	}
	svc, err := newService(autoApprover{})
	if err != nil {
		return fail(stderr, err)
	}
	if err := svc.PinHooksTo(pin); err != nil {
		return fail(stderr, err)
	}
	if *keep {
		svc.KeepExistingHooks()
	}
	suggest := svc.CanOfferNoxScan()
	if suggest && isInteractive() && askYes(os.Stdin, stdout, noxQuestion) {
		svc.AddNoxScan()
		suggest = false
	}
	res, err := svc.Init(selected, *reAdopt)
	if err != nil {
		return fail(stderr, err)
	}

	verb := "initialized"
	if res.Adopted() {
		verb = "re-armed"
	}
	_, _ = fmt.Fprintf(stdout, "warden %s. installed hooks:", verb)
	for _, h := range selected {
		_, _ = fmt.Fprintf(stdout, " %s", h)
	}
	_, _ = fmt.Fprintln(stdout)
	writeKeptHooks(stdout, svc)
	if res.ConfigKept {
		_, _ = fmt.Fprintln(stdout, ".warden.yaml exists and is unchanged: it is the repository's shared policy, and the hooks installed here are this clone's choice.")
	}
	if res.Lang != domain.LangUnknown {
		_, _ = fmt.Fprintf(stdout, "detected %s — pre-filled lint/test commands in .warden.yaml (adjust as needed).\n", res.Lang)
	}
	if suggest {
		_, _ = fmt.Fprint(stdout, noxSuggestion)
	}
	writeAdoptionOutcome(stdout, res)
	return 0
}

// nox is offered, never added by itself: .warden.yaml is shared, and a step
// that runs nox stops the push of everybody who does not have it.
const (
	noxQuestion = "nox is installed here. Add a security scan with it to .warden.yaml?\n" +
		"Everybody who works on this project would then need nox. [y/N] "
	noxSuggestion = "nox is installed here. To scan at every push, add this to .warden.yaml:\n" +
		"  commands:\n    security-scan: \"" + domain.NoxScanCommand + "\"\n" +
		"  and security-scan to the list steps.pre_push.\n" +
		"  Everybody who works on this project would then need nox. Another scanner works there too.\n"
)

// askYes asks a question and reports whether the answer is yes. Anything else,
// the end of the input included, is no.
func askYes(in io.Reader, out io.Writer, question string) bool {
	_, _ = fmt.Fprint(out, question)
	line, _ := bufio.NewReader(io.LimitReader(in, 1024)).ReadString('\n')
	switch strings.ToLower(strings.TrimSpace(line)) {
	case "y", "yes":
		return true
	}
	return false
}

// writeAdoptionOutcome says what happened to the adoption point, in every
// case including the one where nothing happened.
//
// The old message was the same sentence either way — "adoption point
// recorded at current HEAD" — on a first init and on a second one that
// had just moved the point forward and dropped every commit in between
// out of `warden doctor`'s range. A provenance tool narrowing its own
// audit is the one thing it must never do quietly.
func writeAdoptionOutcome(stdout io.Writer, res service.InitResult) {
	switch {
	case !res.Adopted() && res.Adoption == domain.AdoptionRoot:
		_, _ = fmt.Fprintln(stdout, "no commits yet — adopted from the first commit: every commit here is in `warden doctor`'s audit range.\n"+
			"  edit .warden.yaml to configure policy; commit it with your first change.")
	case !res.Adopted():
		_, _ = fmt.Fprintf(stdout, "adoption point recorded at %s; edit .warden.yaml to configure policy.\n",
			shortSHA(res.Adoption))
	case !res.Moved:
		_, _ = fmt.Fprintf(stdout,
			"adoption point kept at %s — this repository had already adopted warden.\n"+
				"  pass --re-adopt to move it to HEAD; doing so drops the commits in between out of `warden doctor`.\n",
			adoptionLabel(res.Adoption))
	default:
		_, _ = fmt.Fprintf(stdout, "adoption point MOVED %s -> %s.\n",
			adoptionLabel(res.Previous), adoptionLabel(res.Adoption))
		if res.LeftAudit > 0 {
			_, _ = fmt.Fprintf(stdout,
				"  %d commit(s) are no longer in `warden doctor`'s audit range.\n", res.LeftAudit)
		}
	}
}

// shortSHA abbreviates for display without pretending a missing value is
// a real one. `short` alone renders "" as "", which reads as a SHA that
// failed to print rather than as one that was never recorded.
func shortSHA(sha string) string {
	if sha == "" {
		return "(none)"
	}
	return short(sha)
}
