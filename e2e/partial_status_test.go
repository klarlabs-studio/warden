package e2e

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// #520: a partial check must not satisfy a required warden/gate. The fake
// gh records every status warden asks the forge for, so the assertion is on
// what branch protection would have read, not on warden's own account of it.
func TestGoldenFleet_APartialGatePostsPendingAndAFullRunCompletesIt(t *testing.T) {
	cfg := execConfig + "status: { enabled: true }\n"
	s := &scopeRepo{execRepo: newExecRepo(t, cfg), cfgDir: t.TempDir()}
	s.fixture = s.revParse("HEAD")

	ghLog := filepath.Join(t.TempDir(), "gh.log")
	bin := t.TempDir()
	stub := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> \"" + ghLog + "\"\nexit 0\n"
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte(stub), 0o755); err != nil {
		t.Fatal(err)
	}
	withGH := []string{"PATH=" + bin + string(os.PathListSeparator) + os.Getenv("PATH")}

	// statuses returns "<state> <sha>" for each status posted since the last
	// call, in order.
	seen := 0
	statuses := func() []string {
		t.Helper()
		data, err := os.ReadFile(ghLog)
		if err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		var got []string
		for _, l := range strings.Split(strings.TrimSpace(string(data)), "\n") {
			i := strings.Index(l, "/statuses/")
			if i < 0 {
				continue
			}
			sha := strings.Fields(l[i+len("/statuses/"):])[0]
			state := ""
			for _, f := range strings.Fields(l) {
				if v, ok := strings.CutPrefix(f, "state="); ok {
					state = v
				}
			}
			got = append(got, state+" "+sha)
		}
		out := got[seen:]
		seen = len(got)
		return out
	}

	// The first gate has no anchor, so it is full: success.
	_, rec, out := s.gateEnv(withGH)
	if !rec.FullScope() {
		t.Fatalf("the first gate must be full:\n%s", out)
	}
	if got, want := statuses(), []string{"success " + s.fixture}; !reflect.DeepEqual(got, want) {
		t.Fatalf("full gate posted %v, want %v\n%s", got, want, out)
	}

	// A leaf change runs 2 of 7 workspaces: pending, and the run says why.
	s.change(leafChange, "leaf change")
	head := s.revParse("HEAD")
	_, rec, out = s.gateEnv(withGH)
	if rec.FullScope() {
		t.Fatalf("the leaf change must be checked on an affected scope:\n%s", out)
	}
	if got, want := statuses(), []string{"pending " + head}; !reflect.DeepEqual(got, want) {
		t.Fatalf("a partial gate posted %v, want %v\n%s", got, want, out)
	}
	if !strings.Contains(out, "posted as pending, not success") || !strings.Contains(out, "--attest-only") {
		t.Errorf("the run must say its status is pending and how to complete it:\n%s", out)
	}

	// A full-scope run of the same commit completes it: success, last.
	_, rec, out = s.gateEnv(withGH, "--attest-only")
	if !rec.FullScope() {
		t.Fatalf("--attest-only must check every workspace:\n%s", out)
	}
	if got, want := statuses(), []string{"success " + head}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the full run posted %v, want %v\n%s", got, want, out)
	}
}
