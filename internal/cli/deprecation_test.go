package cli

import (
	"strings"
	"testing"
)

// #474: a command run in a repository whose .warden.yaml has hooks: warns
// once, on stderr, naming the commands that arm hooks; the command itself
// is unaffected.
func TestCommandsWarnOnceAboutHooks(t *testing.T) {
	dir := gitRepo(t)
	writeConfig(t, dir, "hooks: { pre_commit: true, pre_push: true }\nrules: []\n")
	code, _, errb := run("status")
	if code != 0 {
		t.Fatalf("status: exit %d\n%s", code, errb)
	}
	if n := strings.Count(errb, "`hooks:` in .warden.yaml is deprecated"); n != 1 {
		t.Fatalf("want the deprecation once on stderr, got %d:\n%s", n, errb)
	}
	for _, want := range []string{"warden init --hooks", "warden hooks enable|disable"} {
		if !strings.Contains(errb, want) {
			t.Errorf("the warning must name %q:\n%s", want, errb)
		}
	}
	// Every invocation warns, not just the first in the process.
	if _, _, errb := run("status"); !strings.Contains(errb, "is deprecated") {
		t.Errorf("a second command did not warn:\n%s", errb)
	}
}

func TestNoHooksKeyNoWarning(t *testing.T) {
	dir := gitRepo(t)
	writeConfig(t, dir, "rules: []\n")
	if _, _, errb := run("status"); strings.Contains(errb, "deprecated") {
		t.Fatalf("warned without hooks::\n%s", errb)
	}
}

// Machine-readable output stays parseable even when a consumer merges
// stderr into it: under --json, axi or mcp the notice is not printed.
func TestNoDeprecationNoticeForMachineOutput(t *testing.T) {
	for _, args := range [][]string{
		{"verify", "--json"},
		{"verify", "-json"},
		{"workspaces", "--json"},
	} {
		dir := gitRepo(t)
		writeConfig(t, dir, "hooks: { pre_commit: true, pre_push: true }\nrules: []\n")
		if _, _, errb := run(args...); strings.Contains(errb, "deprecated") {
			t.Errorf("%v printed the deprecation notice:\n%s", args, errb)
		}
	}
}

// #479 review: Run receives the whole argv, so the subcommand is args[1].
// Every machine-readable output is recognized: --json, axi, mcp, a
// --format other than text or md (audit, evidence, feedback, whose default
// is json), and policy explain --chart.
func TestMachineReadable(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want bool
	}{
		{[]string{"warden", "axi", "status"}, true},
		{[]string{"warden", "mcp"}, true},
		{[]string{"warden", "verify", "--json"}, true},
		{[]string{"warden", "verify", "-json=true"}, true},
		{[]string{"warden", "audit", "--format", "json"}, true},
		{[]string{"warden", "audit", "--format=json"}, true},
		{[]string{"warden", "evidence", "-format", "oscal"}, true},
		{[]string{"warden", "feedback", "--format", "sarif"}, true},
		{[]string{"warden", "feedback", "--format", "problems"}, true},
		{[]string{"warden", "feedback"}, true}, // its default is json
		{[]string{"warden", "policy", "explain", "--chart"}, true},
		{[]string{"warden", "policy", "explain", "-chart=true"}, true},
		{[]string{"warden", "status"}, false},
		{[]string{"warden", "audit"}, false},                     // text
		{[]string{"warden", "audit", "--format", "md"}, false},   // human
		{[]string{"warden", "evidence"}, false},                  // md
		{[]string{"warden", "evidence", "--format=text"}, false}, // human
		{[]string{"warden", "feedback", "--format", "text"}, false},
		{[]string{"warden", "policy", "explain"}, false},
		{[]string{"warden", "policy", "explain", "--chart=false"}, false},
		{[]string{"warden", "run", "pre-push", "--", "--json"}, false}, // after --, not ours
		{[]string{"warden"}, false},
	} {
		if got := machineReadable(tc.args); got != tc.want {
			t.Errorf("machineReadable(%q) = %v, want %v", tc.args, got, tc.want)
		}
	}
}

// End to end through Run, in a repository whose config sets hooks:.
func TestMachineFormatsPrintNoNotice(t *testing.T) {
	for _, args := range [][]string{
		{"audit", "--format", "json"},
		{"evidence", "--format", "json"},
		{"policy", "explain", "--chart"},
		{"feedback"},
	} {
		dir := gitRepo(t)
		writeConfig(t, dir, "hooks: { pre_commit: true, pre_push: true }\nrules: []\n")
		if _, _, errb := run(args...); strings.Contains(errb, "is deprecated") {
			t.Errorf("%v printed the deprecation notice:\n%s", args, errb)
		}
	}
	// The human formats of the same commands still warn.
	dir := gitRepo(t)
	writeConfig(t, dir, "hooks: { pre_commit: true, pre_push: true }\nrules: []\n")
	if _, _, errb := run("policy", "explain"); !strings.Contains(errb, "is deprecated") {
		t.Errorf("policy explain (text) did not warn:\n%s", errb)
	}
}
