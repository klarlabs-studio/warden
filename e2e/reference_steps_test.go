package e2e

import (
	"encoding/json"
	"os/exec"
	"slices"
	"strings"
	"testing"

	"go.klarlabs.de/warden/internal/domain"
)

// ADR 0020: verify names the steps a note did not run that the target
// branch's policy requires. The reference is the policy at the tip of the
// target the caller names (--against), never anything the note or the branch
// chooses. The fixtures build each shape by hand, so the right answer is
// known without asking warden.

const refBase = "steps: { pre_push: [lint, unit] }\ncommands: { lint: \"true\", unit: \"true\" }\nrules: []\n"

const refMissingUnit = "steps the target policy runs that this note did not: unit"

// refRepo adopts warden with cfg on main and publishes a gated main.
func refRepo(t *testing.T, cfg string) *goldenRepo {
	t.Helper()
	g := newGoldenRepo(t)
	g.writeFile(".warden.yaml", cfg)
	if out, code := g.warden("init", "--pin", e2ePin); code != 0 {
		t.Fatalf("init: %d %s", code, out)
	}
	if out, code := g.warden("trust", "add"); code != 0 {
		t.Fatalf("trust add: %d %s", code, out)
	}
	g.git("add", ".warden.yaml")
	g.git("commit", "--no-verify", "-m", "adopt")
	g.gate()
	return g
}

// pushFeature gates HEAD and pushes the feature branch, as a developer's
// push does.
func (g *goldenRepo) pushFeature() string {
	g.t.Helper()
	if out, code := g.warden("run", "pre-push"); code != 0 && code != 3 {
		g.t.Fatalf("gate on feature: %d %s", code, out)
	}
	g.git("push", "--no-verify", "-u", "origin", "feature")
	return g.revParse("HEAD")
}

func (g *goldenRepo) noteOf(rev string) domain.RunRecord {
	g.t.Helper()
	cmd := exec.Command("git", "notes", "--ref=warden", "show", rev)
	cmd.Dir = g.dir
	out, err := cmd.Output()
	if err != nil {
		g.t.Fatalf("no note on %s: %v", rev, err)
	}
	var rec domain.RunRecord
	if err := json.Unmarshal(out, &rec); err != nil {
		g.t.Fatal(err)
	}
	return rec
}

type referenceJSON struct {
	Validated bool `json:"validated"`
	Reference *struct {
		Ref string `json:"ref"`
		SHA string `json:"sha"`
	} `json:"reference"`
	Missing []string `json:"steps_missing_from_reference"`
	Extra   []string `json:"steps_not_in_reference"`
}

func (g *goldenRepo) verifyAgainstJSON(rev string) (referenceJSON, int) {
	g.t.Helper()
	out, code := g.warden("verify", "--commit", rev, "--against", "origin/main", "--json")
	var doc referenceJSON
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		g.t.Fatalf("verify --json: %v\n%s", err, out)
	}
	return doc, code
}

// Two pushes: the branch drops `unit` in its first push, then pushes again.
// The second note's span starts at the first push, whose policy already lacks
// `unit`, so a push-base reference would go silent. The target tip still
// requires `unit`: both notes name it.
func TestGoldenFleet_AStepDroppedInAnEarlierPushIsStillNamed(t *testing.T) {
	t.Parallel()
	g := refRepo(t, refBase)
	g.git("checkout", "-b", "feature")
	g.writeFile(".warden.yaml", strings.Replace(refBase, "[lint, unit]", "[lint]", 1))
	g.git("add", ".warden.yaml")
	g.git("commit", "--no-verify", "-m", "drop unit")
	first := g.pushFeature()
	g.commit("second push")
	second := g.pushFeature()

	if rec := g.noteOf(second); rec.CoversFrom != first {
		t.Fatalf("fixture: the second push's span must start at the first push, covers_from=%q want %q", rec.CoversFrom, first)
	}
	for name, rev := range map[string]string{"first push": first, "second push": second} {
		out, code := g.warden("verify", "--commit", rev, "--against", "origin/main")
		if code != 0 || !strings.Contains(out, refMissingUnit) || !strings.Contains(out, "reference: origin/main at ") ||
			!strings.Contains(out, "outcomes not recorded: compared by step name only") {
			t.Errorf("%s: %d\n%s", name, code, out)
		}
		doc, _ := g.verifyAgainstJSON(rev)
		if !doc.Validated || doc.Reference == nil || doc.Reference.SHA != g.revParse("origin/main") || len(doc.Missing) != 1 || doc.Missing[0] != "unit" {
			t.Errorf("%s --json: %+v", name, doc)
		}
		if _, code := g.warden("verify", "--commit", rev, "--against", "origin/main", "--require-reference-steps", "--key", g.noteOf(rev).SignerFingerprint(), "--quiet"); code != 1 {
			t.Errorf("%s with --require-reference-steps exited %d, want 1", name, code)
		}
	}
	// Without a named target there is nothing to compare with, and verify
	// says so rather than read the silence as a pass.
	out, code := g.warden("verify", "--commit", second)
	if code != 0 || !strings.Contains(out, "no base policy to compare") || strings.Contains(out, refMissingUnit) {
		t.Errorf("verify without --against: %d\n%s", code, out)
	}
	// On one commit the failure is a gate: it needs a pinned key, never the
	// roster of the checkout under test.
	if out, code := g.warden("verify", "--commit", second, "--against", "origin/main", "--require-reference-steps"); code != 2 || !strings.Contains(out, "--key") {
		t.Errorf("--require-reference-steps without --key: %d\n%s", code, out)
	}
	// --range takes its BASE as the reference, with no flag, and says these
	// unprofiled notes were compared by name only.
	out, code = g.warden("verify", "--range", "origin/main..feature")
	if code != 0 || strings.Count(out, refMissingUnit) != 2 || !strings.Contains(out, "outcomes not recorded: compared by step name only") {
		t.Errorf("verify --range names it for both commits: %d\n%s", code, out)
	}
	jout, _ := g.warden("verify", "--range", "origin/main..feature", "--json")
	var rdoc struct {
		Commits []map[string]any `json:"commits"`
	}
	if err := json.Unmarshal([]byte(jout), &rdoc); err != nil || len(rdoc.Commits) != 2 {
		t.Fatalf("verify --range --json: %v\n%s", err, jout)
	}
	for _, c := range rdoc.Commits {
		if v, ok := c["reference_outcomes_recorded"]; !ok || v != false {
			t.Errorf("a range commit compared by name must say outcomes were not recorded: %v", c)
		}
	}
	if _, code := g.warden("verify", "--range", "origin/main..feature", "--require-reference-steps", "--quiet"); code != 1 {
		t.Errorf("verify --range --require-reference-steps exited %d, want 1", code)
	}
}

// A branch forked before the target added `unit` never dropped anything, but
// it merges into a target that requires `unit`: the target tip is the
// reference, so it is named. A merge-base reference would miss it.
func TestGoldenFleet_AStaleForkIsJudgedByTheTargetTip(t *testing.T) {
	t.Parallel()
	g := refRepo(t, strings.Replace(refBase, "[lint, unit]", "[lint]", 1))
	g.git("checkout", "-b", "feature")
	g.commit("work on an old fork point")
	tip := g.pushFeature()
	g.git("checkout", "main")
	g.writeFile(".warden.yaml", refBase)
	g.git("add", ".warden.yaml")
	g.git("commit", "--no-verify", "-m", "main adds unit")
	g.gate()

	out, code := g.warden("verify", "--commit", tip, "--against", "origin/main")
	if code != 0 || !strings.Contains(out, refMissingUnit) {
		t.Errorf("a stale fork: %d\n%s", code, out)
	}
}

// A step renamed on the branch: `unit` is missing and `unit-tests` is extra.
// It is a report until a caller asks for the failure.
func TestGoldenFleet_ARenamedStepIsMissingAndExtra(t *testing.T) {
	t.Parallel()
	g := refRepo(t, refBase)
	g.git("checkout", "-b", "feature")
	g.writeFile(".warden.yaml", "steps: { pre_push: [lint, unit-tests] }\ncommands: { lint: \"true\", unit-tests: \"true\" }\nrules: []\n")
	g.git("add", ".warden.yaml")
	g.git("commit", "--no-verify", "-m", "rename unit")
	tip := g.pushFeature()

	doc, code := g.verifyAgainstJSON(tip)
	if code != 0 || len(doc.Missing) != 1 || doc.Missing[0] != "unit" || len(doc.Extra) != 1 || doc.Extra[0] != "unit-tests" {
		t.Errorf("a renamed step: %d %+v", code, doc)
	}
	if _, code := g.warden("verify", "--commit", tip, "--against", "origin/main", "--require-reference-steps", "--key", g.noteOf(tip).SignerFingerprint(), "--quiet"); code != 1 {
		t.Errorf("a renamed step under --require-reference-steps exited %d, want 1", code)
	}
}

// A step dropped on the target itself is a policy change of the target, not a
// gate that claimed more than it ran. Verifying the dropping commit against
// the target compares it with its own policy, and verify says so.
func TestGoldenFleet_AStepDroppedOnTheTargetIsItsOwnPolicy(t *testing.T) {
	t.Parallel()
	g := refRepo(t, refBase)
	g.writeFile(".warden.yaml", strings.Replace(refBase, "[lint, unit]", "[lint]", 1))
	g.git("add", ".warden.yaml")
	g.git("commit", "--no-verify", "-m", "main drops unit")
	g.gate()
	tip := g.revParse("HEAD")

	out, code := g.warden("verify", "--commit", tip, "--against", "origin/main")
	if code != 0 || !strings.Contains(out, "the reference is this commit's own policy") || strings.Contains(out, refMissingUnit) {
		t.Errorf("a step dropped on the target: %d\n%s", code, out)
	}
}

// The reference's own rules decide what this change needed: a docs-only
// change that the target's rule lets skip `unit` is not named.
func TestGoldenFleet_TheReferencesRulesApplyToTheChange(t *testing.T) {
	t.Parallel()
	cfg := strings.Replace(refBase, "rules: []\n",
		"rules:\n  - match: { paths: [\"docs/**\"] }\n    then: { steps: { pre_push: { skip: [unit] } } }\n", 1)
	g := refRepo(t, cfg)
	g.git("checkout", "-b", "feature")
	g.writeFile("docs/guide.md", "a guide\n")
	g.git("add", "docs/guide.md")
	g.git("commit", "--no-verify", "-m", "docs only")
	tip := g.pushFeature()
	if rec := g.noteOf(tip); strings.Contains(strings.Join(stepNames(rec.StepsRun), ","), "unit") {
		t.Fatalf("fixture: the docs-only gate must skip unit: %v", rec.StepsRun)
	}

	doc, code := g.verifyAgainstJSON(tip)
	if code != 0 || len(doc.Missing) != 0 {
		t.Errorf("a docs-only change the reference lets skip unit: %d %+v", code, doc)
	}
}

// Review of a6a58e8c, (2): a branch that keeps the name `test` but empties
// its command records test as skipped (a built-in shell step with no command
// is skipped; a custom step with none fails the gate instead). Where the note
// records outcomes, a listed but skipped step did not run: it is named, as
// listed but skipped, because the target has a command for it. `review` is
// listed with no agent in the target too, so its skip is not named.
func TestGoldenFleet_AStepEmptiedOnTheBranchIsListedButSkipped(t *testing.T) {
	t.Parallel()
	base := "profile: permissive\nsteps: { pre_push: [lint, test, review] }\ncommands: { lint: \"true\", test: \"true\" }\nrules: []\n"
	g := refRepo(t, base)
	g.git("checkout", "-b", "feature")
	g.writeFile(".warden.yaml", strings.Replace(base, `test: "true"`, `test: ""`, 1))
	g.git("add", ".warden.yaml")
	g.git("commit", "--no-verify", "-m", "empty test's command")
	tip := g.pushFeature()
	if rec := g.noteOf(tip); rec.StepOutcomes["test"].Outcome != domain.StepSkipped || !strings.Contains(strings.Join(stepNames(rec.StepsRun), ","), "test") {
		t.Fatalf("fixture: test must be listed and skipped: %v %+v", rec.StepsRun, rec.StepOutcomes)
	}

	const want = "steps the target policy runs that this note did not: test (listed but skipped)"
	out, code := g.warden("verify", "--commit", tip, "--against", "origin/main")
	if code != 0 || !strings.Contains(out, want) || strings.Contains(out, "review") {
		t.Errorf("a step emptied on the branch: %d\n%s", code, out)
	}
	doc, _ := g.verifyAgainstJSON(tip)
	if len(doc.Missing) != 1 || doc.Missing[0] != "test" {
		t.Errorf("--json: %+v", doc)
	}
	if _, code := g.warden("verify", "--commit", tip, "--against", "origin/main", "--require-reference-steps", "--key", g.noteOf(tip).SignerFingerprint(), "--quiet"); code != 1 {
		t.Errorf("with --require-reference-steps exited %d, want 1", code)
	}
}

// Review of a6a58e8c, (4): a comparison that cannot be made (here a target
// with no history in common with the commit) is reported and changes no exit
// code; only --require-reference-steps turns it into a failure.
func TestGoldenFleet_AComparisonThatCannotBeMadeIsReported(t *testing.T) {
	t.Parallel()
	g := refRepo(t, refBase)
	tip := g.revParse("HEAD")
	g.git("checkout", "-q", "--orphan", "unrelated")
	g.git("commit", "--no-verify", "-q", "-m", "no shared history")
	g.git("checkout", "-q", "main")

	out, code := g.warden("verify", "--commit", tip, "--against", "unrelated")
	if code != 0 || !strings.Contains(out, "no comparison: ") {
		t.Errorf("without the flag: %d\n%s", code, out)
	}
	if out, code := g.warden("verify", "--commit", tip, "--against", "unrelated", "--require-reference-steps", "--key", g.noteOf(tip).SignerFingerprint()); code != 1 || !strings.Contains(out, "no comparison: ") {
		t.Errorf("with the flag: %d\n%s", code, out)
	}
}

func stepNames(s []domain.StepName) []string {
	out := make([]string, len(s))
	for i, n := range s {
		out[i] = string(n)
	}
	return out
}

// A step runs as advisory and fails. Nothing that comes later may take that for
// a pass: not the same step as a normal one, on the same cached input, and not
// a note carried to another commit with the same tree.
func TestGoldenFleet_AnAdvisoryFailureIsNeverReused(t *testing.T) {
	t.Parallel()
	const normal = "steps: { pre_push: [lint, unit] }\ncommands: { lint: \"true\", unit: \"grep -q good src/state\" }\n" +
		"cache: { unit: [\"src/**\"] }\ntree_safe: [lint, unit]\nrules: []\n"
	g := refRepo(t, refBase)
	keys := t.TempDir()
	warden := func(args ...string) (string, int) { return g.wardenEnv([]string{"WARDEN_CONFIG_DIR=" + keys}, args...) }
	commit := func(cfg, state string) {
		g.writeFile(".warden.yaml", cfg)
		g.writeFile("src/state", state+"\n")
		g.git("add", ".warden.yaml", "src/state")
		g.git("commit", "--no-verify", "-m", state)
	}
	unit := func(rev, kind string) {
		t.Helper()
		var kinds []string
		for _, e := range g.noteOf(rev).Evidence {
			kinds = append(kinds, e.Kind)
		}
		if !slices.Contains(kinds, "unit."+kind) {
			t.Errorf("evidence %v, want unit.%s", kinds, kind)
		}
	}
	g.git("checkout", "-b", "feature")

	commit(normal+"advisory: [unit]\n", "bad")
	if out, code := warden("run", "pre-push", "--attest-only"); code != 0 || !strings.Contains(out, "unit: exit 1, advisory") {
		t.Fatalf("the advisory failure must not stop the gate: %d\n%s", code, out)
	}
	unit("HEAD", "advisory")
	advisory := g.revParse("HEAD")

	// Another commit with the same tree: the carried note still says advisory,
	// and the target, where unit is required, refuses it.
	g.git("commit", "--no-verify", "--allow-empty", "-m", "same tree")
	if out, code := warden("reattest"); code != 0 {
		t.Fatalf("reattest: %d\n%s", code, out)
	}
	key := g.noteOf(advisory).SignerFingerprint()
	if out, code := warden("verify", "--against", "main", "--require-reference-steps", "--key", key); code != 1 || !strings.Contains(out, "unit is advisory in this change") {
		t.Errorf("a carried advisory failure: exit %d, want 1 and unit named\n%s", code, out)
	}

	// The same input with unit as a normal step: it runs, and fails.
	commit(normal, "bad")
	if out, code := warden("run", "pre-push", "--attest-only"); code != 1 || strings.Contains(out, "cached") {
		t.Errorf("the advisory failure stood for a pass: exit %d, want 1\n%s", code, out)
	}

	// The control: an advisory run that passed is in the same cache, and is the
	// only one a normal step may take.
	commit(normal+"advisory: [unit]\n", "good")
	if out, code := warden("run", "pre-push", "--attest-only"); code != 0 || !strings.Contains(out, "unit: exit 0, advisory") {
		t.Fatalf("control: %d\n%s", code, out)
	}
	commit(normal, "good")
	g.git("commit", "--no-verify", "--allow-empty", "-m", "normal again")
	if out, code := warden("run", "pre-push", "--attest-only"); code != 0 || !strings.Contains(out, "cached") {
		t.Errorf("control: the cache must be in play: exit %d\n%s", code, out)
	}
	unit("HEAD", "pass")
}
