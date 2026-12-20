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
