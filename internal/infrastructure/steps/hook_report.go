package steps

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"go.klarlabs.de/warden/internal/domain"
)

// prekHook is a hook's line of prek and pre-commit: the name, dots, a reason
// for a skip, and the state at the very end.
var prekHook = regexp.MustCompile(`^(.*?)\.*(?:\([^()]*\))?(Passed|Skipped)$`)

// lefthookSummary starts the list of hooks Lefthook 2.3 prints last, and
// lefthookHook is a line of it.
var (
	lefthookSummary = regexp.MustCompile(`^✓ \d+ passed\b`)
	lefthookHook    = regexp.MustCompile(`^ +([✓○]) (.+?) +· `)
)

// hookReport is what a passing step of a hook manager says about its hooks
// (#566): how many ran and which were skipped. It is empty for every other
// step and for output it cannot read.
//
// It repeats the tool's words and is no evidence: a hook can print a line that
// looks the same. So it is shown and goes no further; the note does not have it.
func hookReport(step domain.StepName, out string) string {
	if !slices.Contains(domain.HookManagerSteps, step) {
		return ""
	}
	var ran, skipped []string
	if strings.HasPrefix(string(step), "lefthook-") {
		ran, skipped = lefthookHooks(out)
	} else {
		ran, skipped = prekHooks(out)
	}
	if len(ran)+len(skipped) == 0 {
		return ""
	}
	noun := "hooks"
	if len(ran) == 1 {
		noun = "hook"
	}
	report := fmt.Sprintf("%s: the tool reports %d %s run%s", step, len(ran), noun, nameList(ran))
	if len(skipped) > 0 {
		report += fmt.Sprintf(" and %d skipped%s", len(skipped), nameList(skipped))
	}
	return report
}

func prekHooks(out string) (ran, skipped []string) {
	for line := range strings.Lines(out) {
		m := prekHook.FindStringSubmatch(strings.TrimRight(line, "\r\n"))
		switch {
		case m == nil:
		case m[2] == "Passed":
			ran = append(ran, m[1])
		default:
			skipped = append(skipped, m[1])
		}
	}
	return ran, skipped
}

func lefthookHooks(out string) (ran, skipped []string) {
	inSummary := false
	for line := range strings.Lines(out) {
		line = strings.TrimRight(line, "\r\n")
		if lefthookSummary.MatchString(line) {
			ran, skipped, inSummary = nil, nil, true
			continue
		}
		m := lefthookHook.FindStringSubmatch(line)
		switch {
		case !inSummary || m == nil:
		case m[1] == "✓":
			ran = append(ran, m[2])
		default:
			skipped = append(skipped, m[2])
		}
	}
	return ran, skipped
}

// The report is one line, so names are cut and only the first ones are given.
const (
	hookNamesShown = 10
	hookNameLength = 60
)

func nameList(names []string) string {
	if len(names) == 0 {
		return ""
	}
	var shown []string
	for _, name := range names[:min(len(names), hookNamesShown)] {
		clean := []rune(strings.Map(func(r rune) rune {
			if unicode.IsPrint(r) {
				return r
			}
			return -1
		}, name))
		if len(clean) > hookNameLength {
			clean = append(clean[:hookNameLength-1], '…')
		}
		shown = append(shown, string(clean))
	}
	list := strings.Join(shown, ", ")
	if more := len(names) - len(shown); more > 0 {
		list += fmt.Sprintf(" and %d more", more)
	}
	return " (" + list + ")"
}
