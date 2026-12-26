package steps

import (
	"slices"
	"strings"
	"testing"

	"go.klarlabs.de/warden/internal/domain"
)

// What the tools print, copied from prek 0.6.2 and Lefthook 2.3.3.
const (
	prekOutput = `check words..............................................................Passed
go formatting........................................(no files to check)Skipped
version 1.2.3 is set.....................................................Passed
- hook id: noisy
- duration: 0.00s

  fake.....Passed a.txt
`
	lefthookOutput = "› lefthook v2.3.3 · pre-commit\n\n│ words\n│ fakes\n\n    ✓ imitated  · 0.01 seconds\n  \n" +
		"\x1b[38;2;56;56;56m────────────────────────────────────\x1b[m\n✓ 2 passed · 1 skipped · 13ms\n" +
		"  ○ gofmt  · no matching files\n  ✓ words  · 7ms              \n  ✓ fakes  · 6ms\n"
)

// #566: a passing hook-manager step says which hooks ran and which did not, as
// the tool printed it.
func TestHookReport(t *testing.T) {
	for name, tc := range map[string]struct {
		step domain.StepName
		out  string
		want string
	}{
		"prek or pre-commit": {"pre-commit-hooks", prekOutput, "pre-commit-hooks: the tool reports 2 hooks run (check words, version 1.2.3 is set) and 1 skipped (go formatting)"},
		"prek alone":         {"prek-pre-push", "one....Passed\n", "prek-pre-push: the tool reports 1 hook run (one)"},
		"Lefthook":           {"lefthook-pre-commit", lefthookOutput, "lefthook-pre-commit: the tool reports 2 hooks run (words, fakes) and 1 skipped (gofmt)"},
		"nothing readable":   {"pre-commit-hooks", "all good\n", ""},
		"another step":       {"lint", prekOutput, ""},
		"control characters": {"pre-commit-hooks", "a\x1b[2Jb....Passed\n", "pre-commit-hooks: the tool reports 1 hook run (a[2Jb)"},
	} {
		if got := hookReport(tc.step, tc.out); got != tc.want {
			t.Errorf("%s:\n got %q\nwant %q", name, got, tc.want)
		}
	}
}

func TestHookReport_IsShort(t *testing.T) {
	var out strings.Builder
	for i := range 30 {
		out.WriteString(strings.Repeat("x", 300) + string(rune('a'+i%26)) + "...Passed\n")
	}
	got := hookReport("pre-commit-hooks", out.String())
	if !strings.Contains(got, "30 hooks run") || !strings.Contains(got, "and 20 more") || len(got) > 1200 {
		t.Errorf("%d bytes: %q", len(got), got)
	}
}

// Every name import gives such a step is known here.
func TestHookReport_KnowsTheImportedSteps(t *testing.T) {
	for _, s := range []domain.StepName{"pre-commit-hooks", "pre-push-hooks", "prek-pre-commit", "prek-pre-push", "lefthook-pre-commit", "lefthook-pre-push"} {
		if !slices.Contains(domain.HookManagerSteps, s) {
			t.Errorf("%s is missing", s)
		}
	}
}
