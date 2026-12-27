package e2e

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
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
	return newSquashRepoWith(t, config, "squashed", nil, onMain...)
}

// newSquashRepoWith is newSquashRepo with the squash commit's message and
// extra arguments for the PR head's gate (a tree-keyed proof, say).
func newSquashRepoWith(t *testing.T, config, squashMsg string, gateArgs []string, onMain ...func(*squashRepo)) (s *squashRepo, head, squash string) {
	t.Helper()
	s = &squashRepo{goldenRepo: newGoldenRepo(t), keyDir: t.TempDir()}
	// {{KEY}} in config is this machine's key fingerprint, for a roster.
	config = strings.ReplaceAll(config, "{{KEY}}", s.fingerprint())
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
	if out, code := s.run(append([]string{"run", "pre-push"}, gateArgs...)...); code != 0 && code != 3 {
		t.Fatalf("gate on the PR head: %d\n%s", code, out)
	}
	head = s.revParse("HEAD")

	s.git("checkout", "-q", "main")
	for _, f := range onMain {
		f(s)
	}
	s.git("merge", "-q", "--squash", "feature")
	s.git("commit", "--no-verify", "-q", "-m", squashMsg)
	s.git("push", "--no-verify", "-q", "origin", "main")
	squash = s.revParse("HEAD")
	if s.revParse(head+"^{tree}") != s.revParse(squash+"^{tree}") {
		t.Fatal("fixture: the squash commit must reproduce the PR head's tree")
	}
	return s, head, squash
}

func TestGoldenFleet_SquashOfACommitScopedGateIsNotProven(t *testing.T) {
	t.Parallel()
	config := "hooks: { pre_push: true }\nsteps: { pre_push: [lint, msg] }\n" +
		"commands:\n  lint: \"true\"\n  msg: \"" + strings.ReplaceAll(recheckLint, `\`, `\\`) + "\"\nrules: []\n"
	s, head, squash := newSquashRepo(t, config)
	fp := s.fingerprint()

	// The proof of the PR head stands on its own.
	if out, code := s.run("verify", "--commit", head, "--key", fp); code != 0 {
		t.Fatalf("verify of the PR head: %d\n%s", code, out)
	}

	// ADR 0013: the source run had a commit-scoped step (msg), so the squash
	// is re-attested only by re-running it, which needs a --runner and a
	// tree-keyed proof. Neither is here: nothing is written, and the refusal
	// says so. (The partial note of ADR 0011 is gone.)
	out, code := s.run("reattest", "--commit", squash)
	if code != 1 || !strings.Contains(out, "not re-attesting") || !strings.Contains(out, "msg") ||
		!strings.Contains(out, "--runner") || !strings.Contains(out, "Nothing was written") {
		t.Fatalf("reattest: %d, want 1 refusing, naming msg and the missing runner\n%s", code, out)
	}
	if strings.Contains(out, "warden: re-attested ") {
		t.Errorf("a refusal must not read as a repair:\n%s", out)
	}
	if out, err := exec.Command("git", "-C", s.dir, "notes", "--ref=warden", "show", squash).CombinedOutput(); err == nil {
		t.Fatalf("a refused re-attestation wrote a note:\n%s", out)
	}

	// With no note, the squash is the gap it was: unverified. fleet runs with
	// a config dir that does not trust the key that proved the head, so the
	// gap is unattributable (#485): its tree was gated, under a key fleet
	// cannot vouch for. Not a bypass, and not a repair fleet may advertise.
	if out, code := s.run("verify", "--commit", squash, "--key", fp); code == 0 {
		t.Fatalf("verify of the squash passed with no note\n%s", out)
	}
	got := s.classify()
	if got.Commits != 2 || got.Verified != 1 || got.NotRechecked != 0 ||
		got.Unattributable != 1 || got.Bypassed != 0 || got.Reattestable != 0 {
		t.Errorf("fleet = %+v: want the squash an unattributable gap, neither proven, partially re-attested nor bypassed", got)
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
	t.Parallel()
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
	t.Parallel()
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

// ADR 0013, through the binary: the PR head is gated with a tree-keyed
// proof; its squash on main is re-attested by re-running only the
// commit-message lint on the squash, which the message passes.
func TestGoldenFleet_RecheckedSquashIsProven(t *testing.T) {
	t.Parallel()
	config := "hooks: { pre_push: true }\nsteps: { pre_push: [lint, msg] }\n" +
		"commands:\n  lint: \"true\"\n  msg: \"" + strings.ReplaceAll(recheckLint, `\`, `\\`) + "\"\nrules: []\n"
	// The roster names this machine's key, so fleet (which pins no key)
	// trusts the rechecked note's signer, as ADR 0013 §5 requires.
	s, head, squash := newSquashRepoWith(t, config+"trusted_keys: [\"{{KEY}}\"]\n", "feat: add f (#1)", []string{"--proof-key", "tree", "--runner", "golden"})
	fp := s.fingerprint()

	out, code := s.run("reattest", "--commit", squash, "--runner", "golden")
	if code != 0 || !strings.Contains(out, "re-ran msg on "+squash[:7]) {
		t.Fatalf("reattest --runner: %d, want 0 naming the re-run of msg\n%s", code, out)
	}
	var note domain.RunRecord
	if err := json.Unmarshal([]byte(s.noteOf(squash)), &note); err != nil {
		t.Fatal(err)
	}
	if note.ReattestedFrom != head || len(note.Rechecked) != 1 || note.Rechecked[0] != "msg" || note.SourceNote == "" || note.CoversFrom != "" {
		t.Fatalf("the squash's note is not the composed rechecked note: %+v", note)
	}
	if out, code := s.run("verify", "--commit", squash, "--key", fp); code != 0 {
		t.Fatalf("verify of the rechecked squash: %d\n%s", code, out)
	}
	// The target requires lint, which the note carries, and msg, which it re-ran.
	for _, args := range [][]string{
		{"verify", "--commit", squash, "--against", squash + "^", "--require-reference-steps", "--key", fp},
		{"verify", "--range", squash + "^.." + squash, "--require-reference-steps", "--key", fp},
	} {
		if out, code := s.run(args...); code != 0 || strings.Contains(out, "did not") {
			t.Errorf("%v: %d, want the carried step to count\n%s", args, code, out)
		}
	}
	if got := s.classify(); got.Commits != 2 || got.Verified != 2 || got.NotRechecked != 0 {
		t.Errorf("fleet = %+v: want every commit verified", got)
	}
}

// The same squash with a message the lint rejects: the re-run fails, so
// nothing is written, and the squash stays unproven.
func TestGoldenFleet_RecheckedSquashWithAFailingMessageIsRefused(t *testing.T) {
	t.Parallel()
	config := "hooks: { pre_push: true }\nsteps: { pre_push: [lint, msg] }\n" +
		"commands:\n  lint: \"true\"\n  msg: \"" + strings.ReplaceAll(recheckLint, `\`, `\\`) + "\"\nrules: []\n"
	s, _, squash := newSquashRepoWith(t, config, "squashed", []string{"--proof-key", "tree", "--runner", "golden"})
	fp := s.fingerprint()

	out, code := s.run("reattest", "--commit", squash, "--runner", "golden")
	if code != 1 || !strings.Contains(out, "did not pass") || !strings.Contains(out, "Nothing was written") {
		t.Fatalf("reattest --runner: %d, want 1, the re-run failing and nothing written\n%s", code, out)
	}
	if out, err := exec.Command("git", "-C", s.dir, "notes", "--ref=warden", "show", squash).CombinedOutput(); err == nil {
		t.Fatalf("a failed re-run wrote a note:\n%s", out)
	}
	if out, code := s.run("verify", "--commit", squash, "--key", fp); code == 0 {
		t.Fatalf("verify of the squash passed with no note\n%s", out)
	}
}
