package cli

import (
	"bytes"
	"strings"
	"testing"
)

// Kiln decides whether it may send --retired-key by reading this help
// (kiln internal/infrastructure/provenance/tree.go, serves): it takes the
// flag's usage, finds "with --proof-key ", and reads the text up to the
// first ":" as the proof keys the flag serves. #503 lets the commit key take
// the flag too; that must not change what Kiln reads. This test applies
// Kiln's own parse to the help warden prints.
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
	if !strings.Contains(after, "commit key") {
		t.Errorf("the commit-key use must be described after the opening: %s", desc)
	}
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
