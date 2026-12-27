package e2e

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"go.klarlabs.de/warden/internal/domain"
)

// statusRepo is the affected-scope fixture with status publishing on and a
// fake gh first on PATH that records every status warden asks the forge for,
// so assertions are on what branch protection would read, not on warden's
// own account of it.
type statusRepo struct {
	*scopeRepo
	withGH []string
	ghLog  string
	seen   int
}

func newStatusRepo(t *testing.T) *statusRepo {
	t.Helper()
	s := &scopeRepo{execRepo: newExecRepo(t, execConfig+"status: { enabled: true }\n"), cfgDir: t.TempDir()}
	s.fixture = s.revParse("HEAD")
	ghLog := filepath.Join(t.TempDir(), "gh.log")
	bin := t.TempDir()
	stub := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> \"" + ghLog + "\"\nexit 0\n"
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte(stub), 0o755); err != nil {
		t.Fatal(err)
	}
	return &statusRepo{scopeRepo: s, ghLog: ghLog,
		withGH: []string{"PATH=" + bin + string(os.PathListSeparator) + os.Getenv("PATH")}}
}

// gate runs the pre-push gate with the fake gh, under extra environment.
func (s *statusRepo) gate(extra []string, args ...string) (domain.RunRecord, string) {
	s.t.Helper()
	_, rec, out := s.gateEnv(append(append([]string{}, s.withGH...), extra...), args...)
	return rec, out
}

// statuses returns "<state> <sha>" for each status posted since the last
// call, in order.
func (s *statusRepo) statuses() []string {
	s.t.Helper()
	data, err := os.ReadFile(s.ghLog)
	if err != nil && !os.IsNotExist(err) {
		s.t.Fatal(err)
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
	out := got[s.seen:]
	s.seen = len(got)
	return out
}

// partialOnLeaf gates the fixture (full: no anchor), then commits a leaf
// change and returns its sha, not yet gated.
func (s *statusRepo) partialOnLeaf() string {
	s.t.Helper()
	rec, out := s.gate(nil)
	if !rec.FullScope() {
		s.t.Fatalf("the first gate must be full:\n%s", out)
	}
	if got, want := s.statuses(), []string{"success " + s.fixture}; !reflect.DeepEqual(got, want) {
		s.t.Fatalf("full gate posted %v, want %v\n%s", got, want, out)
	}
	s.change(leafChange, "leaf change")
	return s.revParse("HEAD")
}

// #520: a partial check must not satisfy a required warden/gate, and a full
// run of the same commit completes it.
func TestGoldenFleet_APartialGatePostsPendingAndAFullRunCompletesIt(t *testing.T) {
	t.Parallel()
	s := newStatusRepo(t)
	head := s.partialOnLeaf()

	// A leaf change runs 2 of 7 workspaces: pending, and the run says why.
	rec, out := s.gate(nil)
	if rec.FullScope() {
		t.Fatalf("the leaf change must be checked on an affected scope:\n%s", out)
	}
	if got, want := s.statuses(), []string{"pending " + head}; !reflect.DeepEqual(got, want) {
		t.Fatalf("a partial gate posted %v, want %v\n%s", got, want, out)
	}
	if !strings.Contains(out, "posted as pending, not success") || !strings.Contains(out, "--attest-only") {
		t.Errorf("the run must say its status is pending and how to complete it:\n%s", out)
	}

	// A full-scope run of the same commit completes it: success, last.
	rec, out = s.gate(nil, "--attest-only")
	if !rec.FullScope() {
		t.Fatalf("--attest-only must check every workspace:\n%s", out)
	}
	if got, want := s.statuses(), []string{"success " + head}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the full run posted %v, want %v\n%s", got, want, out)
	}
}

// #521 review: a partial run AFTER a full one on the same commit must not
// undo it. The author did what the warning asks (--attest-only), then pushed
// (or pushed the gated commit to a second branch): the commit already carries
// a full-scope note this run trusts, so the run checks every workspace again,
// keeps a full note and posts success. Never pending, never a downgrade.
func TestGoldenFleet_APartialRunAfterATrustedFullOneStaysFull(t *testing.T) {
	t.Parallel()
	s := newStatusRepo(t)
	head := s.partialOnLeaf()

	rec, out := s.gate(nil, "--attest-only")
	if !rec.FullScope() {
		t.Fatalf("--attest-only must check every workspace:\n%s", out)
	}
	if got, want := s.statuses(), []string{"success " + head}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the full run posted %v, want %v\n%s", got, want, out)
	}

	ran, rec, out := s.gateEnv(s.withGH)
	if !rec.FullScope() || rec.Scope == nil || rec.Scope.Full == nil || rec.Scope.Full.Rule != domain.FullRuleAlreadyFull {
		t.Fatalf("the second run must stay full under %q, got scope %+v\n%s", domain.FullRuleAlreadyFull, rec.Scope, out)
	}
	if !reflect.DeepEqual(ran, allExecWorkspaces) {
		t.Fatalf("a full run checks every workspace: ran %v\n%s", ran, out)
	}
	if got, want := s.statuses(), []string{"success " + head}; !reflect.DeepEqual(got, want) {
		t.Fatalf("after a trusted full run, a second run posted %v, want %v\n%s", got, want, out)
	}
}

// The same sequence, but the full note on the commit is from a signer this
// run does not trust (another machine's key, no roster): it vouches for
// nothing here, so the second run is the partial check it was before, and
// posts pending.
func TestGoldenFleet_AFullNoteFromAnUntrustedSignerDoesNotKeepItFull(t *testing.T) {
	t.Parallel()
	s := newStatusRepo(t)
	head := s.partialOnLeaf()

	// A stranger's key gates the commit: a fresh config directory is a fresh
	// signing key. Its note is full-scope and signed, but not by us.
	stranger := []string{"WARDEN_CONFIG_DIR=" + t.TempDir()}
	rec, out := s.gate(stranger, "--attest-only")
	if !rec.FullScope() {
		t.Fatalf("--attest-only must check every workspace:\n%s", out)
	}
	if got := s.statuses(); len(got) != 1 || got[0] != "success "+head {
		t.Fatalf("the stranger's full run posted %v\n%s", got, out)
	}

	rec, out = s.gate(nil)
	if rec.FullScope() {
		t.Fatalf("an untrusted full note must not keep the run full: scope %+v\n%s", rec.Scope, out)
	}
	if got, want := s.statuses(), []string{"pending " + head}; !reflect.DeepEqual(got, want) {
		t.Fatalf("posted %v, want %v\n%s", got, want, out)
	}
}
