package e2e

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"go.klarlabs.de/warden/internal/domain"
)

// Golden fleet, ADR 0011 (#436): the squash-merge path through the real
// binary. A PR head is gated on its branch; the forge squash-merges it onto
// main under a new commit id and a new message; `warden reattest` relocates
// the proof. The constructed truth: the commit-message lint never ran on the
// squash commit, and run there it FAILS. So the squash commit is not proven,
// whatever any note says, and the gate run on it must be red.

const recheckLint = `git log -1 --format=%s | grep -qE '^(feat|fix|chore)(\(.+\))?: '`

// squashRepo is a golden repo whose warden invocations share one signing key,
// so the source note is signed by a key on the roster.
type squashRepo struct {
	*goldenRepo
	keyDir string
}

func (s *squashRepo) run(args ...string) (string, int) {
	s.t.Helper()
	return s.wardenEnv([]string{"WARDEN_CONFIG_DIR=" + s.keyDir}, args...)
}

// noteOf returns the raw provenance note on rev.
func (s *squashRepo) noteOf(rev string) string {
	s.t.Helper()
	cmd := exec.Command("git", "notes", "--ref=warden", "show", rev)
	cmd.Dir = s.dir
	out, err := cmd.Output()
	if err != nil {
		s.t.Fatalf("read note of %s: %v", rev, err)
	}
	return string(out)
}

func (s *squashRepo) fingerprint() string {
	s.t.Helper()
	out, code := s.run("key", "show")
	if code != 0 {
		s.t.Fatalf("key show: %d %s", code, out)
	}
	m := regexp.MustCompile(`fingerprint:\s*([0-9a-f]+)`).FindStringSubmatch(out)
	if m == nil {
		s.t.Fatalf("no fingerprint in: %s", out)
	}
	return m[1]
}

// newSquashRepo adopts with config, gates a "feat:" PR head on a feature
// branch, squash-merges it onto main as "squashed", and returns the repo with
// main checked out at the squash commit. onMain, when set, runs on main after
// the PR branched and before the squash.
func newSquashRepo(t *testing.T, config string, onMain ...func(*squashRepo)) (s *squashRepo, head, squash string) {
	t.Helper()
	s = &squashRepo{goldenRepo: newGoldenRepo(t), keyDir: t.TempDir()}
	if err := os.WriteFile(filepath.Join(s.dir, ".warden.yaml"), []byte(config), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"init", "--pin", e2ePin}, {"trust", "add"}} {
		if out, code := s.run(args...); code != 0 {
			t.Fatalf("%v: %d %s", args, code, out)
		}
	}
	s.git("add", "-A")
	s.git("commit", "--no-verify", "-q", "-m", "chore: adopt warden")
	// Gate the adoption commit too, so the audit has exactly one commit in
	// question: the squash.
	if out, code := s.run("run", "pre-push", "--attest-only"); code != 0 {
		t.Fatalf("gate on the adoption commit: %d\n%s", code, out)
	}
	s.git("push", "--no-verify", "-q", "origin", "main")

	s.git("checkout", "-q", "-b", "feature")
	if err := os.WriteFile(filepath.Join(s.dir, "f.txt"), []byte("feature\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	s.git("add", "f.txt")
	s.git("commit", "--no-verify", "-q", "-m", "feat: add f")
	// A real gated push of the PR branch, so its note claims the span it
	// published, (adoption, head], as a PR's note does.
	if out, code := s.run("run", "pre-push"); code != 0 && code != 3 {
		t.Fatalf("gate on the PR head: %d\n%s", code, out)
	}
	head = s.revParse("HEAD")

	s.git("checkout", "-q", "main")
	for _, f := range onMain {
		f(s)
	}
	s.git("merge", "-q", "--squash", "feature")
	s.git("commit", "--no-verify", "-q", "-m", "squashed")
	s.git("push", "--no-verify", "-q", "origin", "main")
	squash = s.revParse("HEAD")
	if s.revParse(head+"^{tree}") != s.revParse(squash+"^{tree}") {
		t.Fatal("fixture: the squash commit must reproduce the PR head's tree")
	}
	return s, head, squash
}

func TestGoldenFleet_SquashOfACommitScopedGateIsNotProven(t *testing.T) {
	config := "hooks: { pre_push: true }\nsteps: { pre_push: [lint, msg] }\n" +
		"commands:\n  lint: \"true\"\n  msg: \"" + strings.ReplaceAll(recheckLint, `\`, `\\`) + "\"\nrules: []\n"
	s, head, squash := newSquashRepo(t, config)
	fp := s.fingerprint()

	// The proof of the PR head stands on its own.
	if out, code := s.run("verify", "--commit", head, "--key", fp); code != 0 {
		t.Fatalf("verify of the PR head: %d\n%s", code, out)
	}

	out, code := s.run("reattest", "--commit", squash)
	if code != 1 || !strings.Contains(out, "PARTIAL") || !strings.Contains(out, "msg") {
		t.Fatalf("reattest: %d, want 1 naming the partial relocation and msg\n%s", code, out)
	}
	if strings.Contains(out, "warden: re-attested ") {
		t.Errorf("a partial relocation must not read as a repair:\n%s", out)
	}

	out, code = s.run("verify", "--commit", squash, "--key", fp)
	if code == 0 || !strings.Contains(out, string(domain.ReasonNotRechecked)) || !strings.Contains(out, "run the gate on this commit") {
		t.Fatalf("verify of the squash: %d, want refused with the reason and the fix\n%s", code, out)
	}
	out, _ = s.run("verify", "--commit", squash, "--key", fp, "--json")
	var v struct {
		Validated    bool              `json:"validated"`
		NotRechecked []domain.StepName `json:"not_rechecked"`
	}
	if err := json.Unmarshal([]byte(out), &v); err != nil {
		t.Fatalf("verify --json: %v\n%s", err, out)
	}
	if v.Validated || !slices.Equal(v.NotRechecked, []domain.StepName{"msg"}) {
		t.Errorf("verify --json = %+v, want refused naming [msg]", v)
	}
	if out, code := s.run("verify", "--range", head+"^.."+squash, "--key", fp); code == 0 || !strings.Contains(out, "never run on") {
		t.Errorf("verify --range: %d, want the squash refused\n%s", code, out)
	}

	// doctor/fleet: gated content, neither verified nor a bypass. The
	// adoption commit carries its own gate note.
	got := s.classify()
	if got.Commits != 2 || got.NotRechecked != 1 || got.Verified != 1 || got.Bypassed+got.Unattributable != 0 {
		t.Errorf("fleet = %+v: want the squash counted as not re-checked and nothing else unproven", got)
	}

	// The fix the refusal names: run the gate on the squash commit. Its
	// commit-message lint fails there, which is exactly the verdict the
	// relocated note would have hidden.
	if out, code := s.run("run", "pre-push", "--attest-only"); code == 0 {
		t.Fatalf("the gate on the squash commit passed; its message must fail the lint\n%s", out)
	}
	if _, code := s.run("verify", "--commit", squash, "--key", fp); code == 0 {
		t.Error("the squash commit verified after its own gate failed")
	}
}

func TestGoldenFleet_SquashOfATreeOnlyGateIsUnchanged(t *testing.T) {
	config := "hooks: { pre_push: true }\nsteps: { pre_push: [lint] }\ncommands: { lint: \"true\" }\nrules: []\n"
	s, _, squash := newSquashRepo(t, config)
	fp := s.fingerprint()
	if out, code := s.run("reattest", "--commit", squash); code != 0 || !strings.Contains(out, "warden: re-attested ") {
		t.Fatalf("reattest: %d\n%s", code, out)
	}
	if out, code := s.run("verify", "--commit", squash, "--key", fp); code != 0 {
		t.Fatalf("verify of a tree-only squash: %d\n%s", code, out)
	}
	if got := s.classify(); got.Commits != 2 || got.NotRechecked != 0 || got.Verified != 2 {
		t.Errorf("fleet = %+v", got)
	}
}

// #439. The PR head's note spans (adoption, head]: what its gated push
// published. A re-attestation must not carry that span to main, where
// (adoption, squash] also holds every commit landed meanwhile. Here one of
// them is a --no-verify push nobody gated, and it must stay a bypass.
func TestGoldenFleet_ReattestationDoesNotCoverABypassOnMain(t *testing.T) {
	config := "hooks: { pre_push: true }\nsteps: { pre_push: [lint] }\ncommands: { lint: \"true\" }\nrules: []\n"
	var bypass string
	s, head, squash := newSquashRepo(t, config, func(s *squashRepo) {
		// Empty, so the squash still reproduces the PR head's tree.
		s.git("commit", "--no-verify", "-q", "--allow-empty", "-m", "chore: pushed round the gate")
		s.git("push", "--no-verify", "-q", "origin", "main")
		bypass = s.revParse("HEAD")
	})
	fp := s.fingerprint()
	adoption := s.revParse(bypass + "^")
	src := s.noteOf(head)
	if !strings.Contains(src, `"covers_from"`) {
		t.Fatalf("fixture: the PR head's note must claim a span to carry:\n%s", src)
	}

	if out, code := s.run("reattest", "--commit", squash); code != 0 || !strings.Contains(out, "warden: re-attested ") {
		t.Fatalf("reattest: %d\n%s", code, out)
	}
	var note domain.RunRecord
	if err := json.Unmarshal([]byte(s.noteOf(squash)), &note); err != nil {
		t.Fatal(err)
	}
	if note.CoversFrom != "" || note.CarriedOriginal == nil || note.CarriedOriginal.CoversFrom == "" {
		t.Errorf("want the span dropped from the re-attestation and kept, signed, in the carried original: outer %q, carried %+v",
			note.CoversFrom, note.CarriedOriginal)
	}
	if out, code := s.run("verify", "--commit", squash, "--key", fp); code != 0 {
		t.Fatalf("verify of the squash: %d\n%s", code, out)
	}
	out, code := s.run("verify", "--range", adoption+".."+squash, "--key", fp)
	if code == 0 || !strings.Contains(out, bypass[:12]) {
		t.Errorf("verify --range: %d, want the ungated push named and the range refused\n%s", code, out)
	}
	// The gap is not covered. Whether doctor calls it a bypass or
	// unattributable depends on the warden_version the binary stamps on its
	// notes (domain.PredatesSpanRecording): a release build says bypass, a
	// CI build without a stamped version says unattributable. Either way it
	// is an unproven gap, never covered.
	if got := s.classify(); got.Covered != 0 || got.Bypassed+got.Unattributable != 1 || got.Verified != 2 {
		t.Errorf("fleet = %+v, want the --no-verify push as the one unproven gap, not covered", got)
	}
}
