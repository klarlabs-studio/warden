package cli

import (
	"bytes"
	"strings"
	"testing"
)

// Kiln decides whether it may send --retired-key by reading this help. Two
// readers, both copied below and applied to the help warden prints:
//   - for the proof keys (kiln internal/infrastructure/provenance/tree.go,
//     serves): it finds "with --proof-key " in the flag's usage and reads
//     the text up to the first ":" as the proof keys the flag serves. #503
//     lets the commit key take the flag too; that must not change what this
//     reads.
//   - for the commit key (kiln#334, provenance.go,
//     verifyTakesRetiredForCommit): the flag's usage must contain the exact
//     words "applies to the commit key too".
func TestRetiredKeyUsage_KilnReadsItsOpening(t *testing.T) {
	var out, errb bytes.Buffer
	if code := cmdVerify([]string{"-h"}, &out, &errb); code != 2 {
		t.Fatalf("verify -h: exit %d", code)
	}
	usage := kilnFlagUsage(errb.String(), "retired-key")
	if usage == "" {
		t.Fatalf("no --retired-key in verify's help:\n%s", errb.String())
	}
	desc := strings.Join(strings.Fields(usage), " ")
	if !strings.Contains(desc, "-retired-key value with --proof-key tree or equivalent: ") {
		t.Fatalf("the usage must open with %q, which Kiln parses:\n%s", "with --proof-key tree or equivalent:", desc)
	}
	for key, want := range map[string]bool{"tree": true, "equivalent": true, "commit": false, "": false} {
		if got := kilnServes(desc, key); got != want {
			t.Errorf("Kiln would read --retired-key as serving %q: %v, want %v", key, got, want)
		}
	}
	_, after, _ := strings.Cut(desc, "with --proof-key tree or equivalent:")
	if !strings.Contains(after, "applies to the commit key too") {
		t.Errorf("the commit-key use must be described after the opening: %s", desc)
	}
	if !kilnTakesRetiredForCommit(errb.String()) {
		t.Errorf("Kiln would not send --retired-key for the commit key: its usage must say %q:\n%s", "applies to the commit key too", desc)
	}
}

// kilnTakesRetiredForCommit copies Kiln's verifyTakesRetiredForCommit.
func kilnTakesRetiredForCommit(help string) bool {
	desc := strings.Join(strings.Fields(kilnFlagUsage(help, "retired-key")), " ")
	return kilnHasFlag(help, "retired-key") && strings.Contains(desc, "applies to the commit key too")
}

// kilnHasFlag, kilnFlagUsage and kilnServes copy Kiln's hasFlag, flagUsage
// and serves.
func kilnHasFlag(usage, name string) bool {
	for line := range strings.SplitSeq(usage, "\n") {
		rest, ok := strings.CutPrefix(strings.TrimLeft(line, " \t"), "-"+name)
		if ok && line != strings.TrimLeft(line, " \t") && (rest == "" || rest[0] == ' ' || rest[0] == '\t') {
			return true
		}
	}
	return false
}

func kilnFlagUsage(usage, name string) string {
	var out []string
	in := false
	for line := range strings.SplitSeq(usage, "\n") {
		trimmed := strings.TrimLeft(line, " \t")
		if strings.HasPrefix(trimmed, "-") && line != trimmed && !strings.HasPrefix(line, "\t") && !strings.HasPrefix(line, "    \t") {
			if in {
				break
			}
			in = kilnHasFlag(line, name)
		}
		if in {
			out = append(out, line)
		}
	}
	return strings.Join(out, "\n")
}

func kilnServes(desc, key string) bool {
	_, rest, ok := strings.Cut(desc, "with --proof-key ")
	if !ok {
		return false
	}
	scope, _, ok := strings.Cut(rest, ":")
	if !ok {
		return false
	}
	for _, k := range strings.FieldsFunc(strings.ReplaceAll(strings.ReplaceAll(scope, " or ", ","), " and ", ","), func(r rune) bool { return r == ',' }) {
		if strings.TrimSpace(k) == key {
			return true
		}
	}
	return false
}
