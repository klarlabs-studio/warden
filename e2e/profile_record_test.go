package e2e

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"os"
	"os/exec"
	"reflect"
	"strings"
	"testing"

	"go.klarlabs.de/warden/internal/domain"
)

// noOpStepsNoteGolden is the note an unprofiled repo writes when its gate has
// steps that pass without doing anything: a shell step with no command and an
// agent step with no agent. It was captured from the warden that predates the
// signed step outcomes, so it states independently what an unprofiled note
// looked like before profiles could add fields to the record. Regenerate only
// on a change that is meant to alter unprofiled notes: WARDEN_E2E_UPDATE=1.
const noOpStepsNoteGolden = "testdata/unprofiled_noop_steps_note.golden"

// readNote returns the raw provenance note on HEAD.
func (g *goldenRepo) readNote() string {
	g.t.Helper()
	cmd := exec.Command("git", "notes", "--ref=warden", "show", "HEAD")
	cmd.Dir = g.dir
	note, err := cmd.Output()
	if err != nil {
		g.t.Fatalf("read note: %v", err)
	}
	return string(note)
}

// An unprofiled repo's note records what was observed of each step (ADR 0007
// amendment, 2026-12-25): the shell step with no command and the agent step
// with no agent read as skipped, and verify names them. Nothing else of the
// profile is claimed: no profile, no approval, no authorship. The rest of the
// note is exactly the golden.
func TestGoldenFleet_UnprofiledNoteRecordsStepOutcomesOnly(t *testing.T) {
	g := newGoldenRepo(t)
	cfg := "hooks: { pre_push: true }\nsteps: { pre_push: [rebase, lint, test, review] }\ncommands: { lint: \"true\" }\nrules: []\n"
	g.writeFile(".warden.yaml", cfg)
	if out, code := g.warden("init", "--pin", e2ePin); code != 0 {
		t.Fatalf("init: %d %s", code, out)
	}
	if out, code := g.warden("trust", "add"); code != 0 {
		t.Fatalf("trust add: %d %s", code, out)
	}
	g.git("add", ".warden.yaml")
	// The commit declares an agent and the gate runs under an agent marker:
	// without a profile neither is read, so the note is still the golden.
	g.git("commit", "--no-verify", "-m", "adopt warden\n\nCo-Authored-By: Claude <noreply@anthropic.com>\nClaude-Session: https://claude.ai/code/session_golden")

	if out, code := g.wardenEnv([]string{"CLAUDE_CODE_CHILD_SESSION=1", "GEMINI_CLI=1"}, "run", "pre-push"); code != 0 && code != 3 {
		t.Fatalf("an unprofiled gate must pass as before, got %d: %s", code, out)
	}
	full := g.readNote()
	// Step timings (#432) are in every note now, deliberately OUTSIDE the
	// signed payload: an older verifier drops them and verifies the bytes it
	// always did. Everything else must still be exactly the golden.
	note := withoutTimings(t, full)
	got := maskNote(note)
	if os.Getenv("WARDEN_E2E_UPDATE") != "" {
		if err := os.WriteFile(noOpStepsNoteGolden, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(noOpStepsNoteGolden)
	if err != nil {
		t.Fatalf("read golden: %v", err)
	}
	if got != string(want) {
		t.Errorf("the note of an unprofiled repo changed:\n got: %s\nwant: %s", got, want)
	}
	for _, leak := range []string{"profile", "approval", "authorship", "anthropic", "GEMINI"} {
		if strings.Contains(note, leak) {
			t.Errorf("an unprofiled note carries %q: %s", leak, note)
		}
	}
	var rec domain.RunRecord
	if err := json.Unmarshal([]byte(full), &rec); err != nil {
		t.Fatal(err)
	}
	// rebase has nothing to rebase onto here, test has no command, review no
	// agent: each is skipped, and only lint ran.
	wantOutcomes := map[domain.StepName]domain.StepOutcome{"rebase": domain.StepSkipped, "lint": domain.StepExecuted, "test": domain.StepSkipped, "review": domain.StepSkipped}
	for s, o := range wantOutcomes {
		if got := rec.StepOutcomes[s].Outcome; got != o {
			t.Errorf("%s outcome = %q, want %q: %+v", s, got, o, rec.StepOutcomes)
		}
	}
	vout, vcode := g.warden("verify", "--commit", "HEAD")
	if vcode != 0 {
		t.Errorf("the note no longer verifies (%d): %s", vcode, vout)
	}
	if !strings.Contains(vout, "skipped: rebase, test, review") {
		t.Errorf("verify does not name the skipped steps:\n%s", vout)
	}
	if !strings.Contains(full, `"timings"`) {
		t.Errorf("the note must carry its step timings: %s", full)
	}
}

// withoutTimings re-serializes a note with its timings removed, exactly as
// warden serializes a record, so the rest compares byte for byte.
func withoutTimings(t *testing.T, note string) string {
	t.Helper()
	var rec domain.RunRecord
	if err := json.Unmarshal([]byte(note), &rec); err != nil {
		t.Fatalf("parse note: %v\n%s", err, note)
	}
	rec.Timings = nil
	b, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// A profiled gate writes the profile, what happened to each step, and how the
// approval gate was answered into the signed note — and states only what it
// observed: the shell step with no command and the agent step with no agent
// are recorded as skipped, not executed, and no isolation is claimed.
func TestGoldenFleet_ProfiledNoteRecordsObservedOutcomes(t *testing.T) {
	g := newGoldenRepo(t)
	cfg := "hooks: { pre_push: true }\nprofile: permissive\nsteps: { pre_push: [lint, test, review] }\ncommands: { lint: \"true\" }\nrules: []\n"
	g.writeFile(".warden.yaml", cfg)
	if out, code := g.warden("init", "--pin", e2ePin); code != 0 {
		t.Fatalf("init: %d %s", code, out)
	}
	if out, code := g.warden("trust", "add"); code != 0 {
		t.Fatalf("trust add: %d %s", code, out)
	}
	g.git("add", ".warden.yaml")
	g.git("commit", "--no-verify", "-m", "adopt warden under a profile")

	if out, code := g.warden("run", "pre-push"); code != 0 && code != 3 {
		t.Fatalf("a permissive gate must pass, got %d: %s", code, out)
	}
	raw := g.readNote()
	var rec domain.RunRecord
	if err := json.Unmarshal([]byte(raw), &rec); err != nil {
		t.Fatalf("parse note: %v\n%s", err, raw)
	}
	p, err := domain.ParseComplianceProfile("permissive")
	if err != nil {
		t.Fatal(err)
	}
	if rec.Profile == nil || *rec.Profile != domain.NewProfileRef(p) {
		t.Errorf("profile = %+v, want permissive@1 with the built-in digest", rec.Profile)
	}
	want := map[domain.StepName]domain.StepObservation{
		domain.StepLint:   {Outcome: domain.StepExecuted},
		domain.StepTest:   {Outcome: domain.StepSkipped},
		domain.StepReview: {Outcome: domain.StepSkipped},
	}
	if !reflect.DeepEqual(rec.StepOutcomes, want) {
		t.Errorf("step outcomes = %+v, want %+v", rec.StepOutcomes, want)
	}
	if rec.Approval == nil || *rec.Approval != (domain.ApprovalRef{Channel: domain.ApprovalNone}) {
		t.Errorf("approval = %+v, want not required", rec.Approval)
	}
	for _, overclaim := range []string{"isolated", "tree_unchanged"} {
		if strings.Contains(raw, overclaim) {
			t.Errorf("the note claims %q, which nothing observed: %s", overclaim, raw)
		}
	}
	if !rec.VerifySignature() {
		t.Fatal("the profiled note must verify")
	}
	if vout, vcode := g.warden("verify", "--commit", "HEAD"); vcode != 0 {
		t.Errorf("verify refused the profiled note (%d): %s", vcode, vout)
	}
	wout, wcode := g.warden("why")
	if wcode != 0 {
		t.Fatalf("why: %d %s", wcode, wout)
	}
	for _, line := range []string{
		"outcomes:      lint executed, test skipped, review skipped",
		"profile:       permissive@1 (definition matches this warden's)",
		"approval:      not required",
	} {
		if !strings.Contains(wout, line) {
			t.Errorf("why must show %q:\n%s", line, wout)
		}
	}

	// The outcomes are covered by the signature: upgrading the skipped review
	// to executed in the note breaks it.
	forged := strings.Replace(raw, `"review":{"outcome":"skipped"}`, `"review":{"outcome":"executed"}`, 1)
	if forged == raw {
		t.Fatalf("test setup: the review outcome was not found in the note: %s", raw)
	}
	var tampered domain.RunRecord
	if err := json.Unmarshal([]byte(forged), &tampered); err != nil {
		t.Fatal(err)
	}
	if tampered.VerifySignature() {
		t.Error("a note whose review was rewritten to executed must fail its signature")
	}
}

// A note written before outcomes were recorded without a profile carries no
// step_outcomes, and its signature covers a payload without them. The fixture
// builds exactly that: a fresh note with the field removed, signed again over
// the payload without it by a key of its own. verify, without a key and with
// that key pinned, accepts it as before and says the outcomes are not
// recorded, never "nothing skipped".
func TestGoldenFleet_ANoteWithoutOutcomesSaysNotRecorded(t *testing.T) {
	g := newGoldenRepo(t)
	g.writeFile(".warden.yaml", "steps: { pre_push: [lint, review] }\ncommands: { lint: \"true\" }\nrules: []\n")
	if out, code := g.warden("init", "--pin", e2ePin); code != 0 {
		t.Fatalf("init: %d %s", code, out)
	}
	g.git("add", ".warden.yaml")
	g.git("commit", "--no-verify", "-m", "adopt")
	if out, code := g.warden("run", "pre-push"); code != 0 && code != 3 {
		t.Fatalf("gate: %d %s", code, out)
	}
	var rec domain.RunRecord
	if err := json.Unmarshal([]byte(g.readNote()), &rec); err != nil {
		t.Fatal(err)
	}
	if rec.StepOutcomes == nil {
		t.Fatal("fixture: the fresh note has no step_outcomes to remove")
	}
	rec.StepOutcomes = nil
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	rec.PublicKey, rec.Signature = base64.StdEncoding.EncodeToString(pub), ""
	payload, err := rec.SigningPayload()
	if err != nil {
		t.Fatal(err)
	}
	rec.Signature = base64.StdEncoding.EncodeToString(ed25519.Sign(priv, payload))
	if !rec.VerifySignature() {
		t.Fatal("fixture: the old-style note must carry a signature that verifies")
	}
	old, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	g.git("notes", "--ref=warden", "add", "-f", "-m", string(old), "HEAD")

	for _, args := range [][]string{
		{"verify", "--commit", "HEAD"},
		{"verify", "--commit", "HEAD", "--key", rec.SignerFingerprint()},
	} {
		out, code := g.warden(args...)
		if code != 0 || !strings.Contains(out, "outcomes: not recorded") || strings.Contains(out, "skipped:") {
			t.Errorf("%v on a note without outcomes: %d\n%s", args[1:], code, out)
		}
	}
	jout, _ := g.warden("verify", "--commit", "HEAD", "--json")
	var doc struct {
		Steps *domain.NotExecutedSteps `json:"steps_not_executed"`
	}
	if err := json.Unmarshal([]byte(jout), &doc); err != nil || doc.Steps == nil || doc.Steps.Recorded {
		t.Errorf("--json for a note without outcomes: %v\n%s", err, jout)
	}
}
