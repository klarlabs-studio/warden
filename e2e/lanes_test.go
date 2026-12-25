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

// #545: a fast lane, a required lane and an expensive optional lane, built only
// from what warden already has (pre-commit and pre-push steps, timeouts,
// advisory steps, signed notes). Each scene states what somebody who sees
// only the RESULT gets, as warden behaves today. A dropped required step
// passes plain verify, which names it only against a target (ADR 0020); a
// skipped one still passes plain verify unnamed without a profile, and
// a tool's own time limit reads as `fail` in the timings, since warden did
// not stop it (ADR 0019, decision 4).
//
// The steps are shell one-liners with fixed sleeps and exits, so the scenario
// needs no toolchain. One WARDEN_CONFIG_DIR serves every call, so one key
// signs every note and `verify --key` can pin it.

const lanesBase = "steps:\n" +
	"  pre_commit: [fast]\n" +
	"  pre_push: [fast, unit, slow, mutation]\n" +
	"commands:\n" +
	"  fast: \"true\"\n" +
	"  unit: \"test -f unit.ok\"\n" +
	"  slow: \"sleep 1\"\n" +
	"  mutation: \"echo 'mutation score 61%, below 70%'; exit 1\"\n" +
	"timeouts:\n" +
	"  fast: \"5s\"\n" +
	"  slow: \"30s\"\n" +
	"advisory: [mutation]\n" +
	"rules: []\n"

type lanes struct {
	*goldenRepo
	cfgDir string
}

func (l *lanes) run(args ...string) (string, int) {
	l.t.Helper()
	return l.wardenEnv([]string{"WARDEN_CONFIG_DIR=" + l.cfgDir}, args...)
}

func (l *lanes) commitFiles(msg string, files map[string]string) {
	l.t.Helper()
	for p, c := range files {
		l.writeFile(p, c)
		l.git("add", p)
	}
	l.git("commit", "--no-verify", "-m", msg)
}

func (l *lanes) fingerprint() string {
	l.t.Helper()
	out, code := l.run("key", "show")
	m := regexp.MustCompile(`fingerprint:\s+([0-9a-f]+)`).FindStringSubmatch(out)
	if code != 0 || m == nil {
		l.t.Fatalf("key show: %d %s", code, out)
	}
	return m[1]
}

func (l *lanes) headHasNote() bool {
	l.t.Helper()
	cmd := exec.Command("git", "notes", "--ref=warden", "show", "HEAD")
	cmd.Dir = l.dir
	return cmd.Run() == nil
}

// timingLine returns the gate's printed timings line for a step, e.g.
// "  slow   2s   fail".
func timingLine(out, step string) string {
	re := regexp.MustCompile(`(?m)^\s+` + regexp.QuoteMeta(step) + `\s+\S+\s+(\S+)\s*$`)
	if m := re.FindStringSubmatch(out); m != nil {
		return m[1]
	}
	return ""
}

func TestGoldenFleet_LanesShowEachStateAsItIsToday(t *testing.T) {
	l := &lanes{goldenRepo: newGoldenRepo(t), cfgDir: t.TempDir()}
	l.commitFiles("lanes", map[string]string{".warden.yaml": lanesBase, "unit.ok": ""})
	key := l.fingerprint()

	// Fast lane: the pre-commit gate runs only the fast step.
	out, code := l.run("run", "pre-commit")
	if code != 0 || timingLine(out, "fast") != "pass" || timingLine(out, "unit") != "" || timingLine(out, "mutation") != "" {
		t.Fatalf("pre-commit ran more than the fast lane: %d\n%s", code, out)
	}

	// Fresh pass: required steps pass, the advisory one fails without
	// stopping the gate and never reads as passed. The note binds HEAD and
	// a pinned verify accepts it.
	out, code = l.run("run", "pre-push", "--attest-only")
	if code != 0 {
		t.Fatalf("fresh pass: %d\n%s", code, out)
	}
	if got := timingLine(out, "mutation"); got != "advisory" {
		t.Errorf("mutation timing = %q, want advisory:\n%s", got, out)
	}
	passed := l.revParse("HEAD")
	if out, code := l.run("verify", "--commit", passed, "--key", key); code != 0 || !strings.Contains(out, "validated") {
		t.Fatalf("pinned verify of the gated commit: %d %s", code, out)
	}
	var vj struct {
		Validated bool              `json:"validated"`
		Timings   domain.RunTimings `json:"timings"`
	}
	out, _ = l.run("verify", "--commit", passed, "--key", key, "--json")
	if err := json.Unmarshal([]byte(out), &vj); err != nil {
		t.Fatalf("verify --json: %v\n%s", err, out)
	}
	byStep := map[domain.StepName]domain.StepTiming{}
	for _, s := range vj.Timings.Steps {
		byStep[s.Step] = s
	}
	if byStep["mutation"].Status != domain.TimingAdvisory || byStep["unit"].Status != domain.TimingPass || byStep["slow"].DurationMS == nil {
		t.Errorf("signed timings do not tell the lanes apart: %+v", vj.Timings.Steps)
	}

	// Stale: a later commit is not covered by its parent's pass.
	l.commitFiles("later", map[string]string{"later.txt": "x"})
	if out, code := l.run("verify", "--key", key); code != 1 || !strings.Contains(out, "no warden note") {
		t.Errorf("a later, ungated commit verified: %d %s", code, out)
	}
	if _, code := l.run("verify", "--commit", passed, "--key", key); code != 0 {
		t.Errorf("the gated commit stopped verifying after a later commit")
	}

	// Missing, as a forge-made merge: no note, and the message leaves the
	// forge case open instead of naming a developer bypass.
	l.git("checkout", "-q", "-b", "side", passed)
	l.commitFiles("side change", map[string]string{"side.txt": "y"})
	l.git("checkout", "-q", "main")
	l.git("-c", "user.name=forge", "merge", "--no-ff", "--no-verify", "-m", "Merge branch 'side'", "side")
	if out, code := l.run("verify", "--key", key); code != 1 || !strings.Contains(out, "the forge made") {
		t.Errorf("a forge-style merge without a note: %d %s", code, out)
	}

	// Timed out on warden's own budget: the gate fails and writes no note,
	// and the timings say timed_out, not fail (ADR 0019), in the printed table
	// and in --timings-json.
	overBudget := strings.Replace(strings.Replace(lanesBase, "slow: \"30s\"", "slow: \"1s\"", 1), "sleep 1", "sleep 5", 1)
	l.commitFiles("slow over its budget", map[string]string{".warden.yaml": overBudget})
	timingsJSON := filepath.Join(t.TempDir(), "timings.json")
	out, code = l.run("run", "pre-push", "--attest-only", "--timings-json", timingsJSON)
	if code != 1 || !strings.Contains(out, "timed out after 1s") || l.headHasNote() {
		t.Fatalf("a step over its budget: %d note=%v\n%s", code, l.headHasNote(), out)
	}
	if got := timingLine(out, "slow"); got != "timed_out" {
		t.Errorf("slow timing = %q, want timed_out:\n%s", got, out)
	}
	var doc struct {
		Timings domain.RunTimings `json:"timings"`
	}
	data, err := os.ReadFile(timingsJSON)
	if err != nil || json.Unmarshal(data, &doc) != nil {
		t.Fatalf("--timings-json: %v\n%s", err, data)
	}
	found := false
	for _, s := range doc.Timings.Steps {
		if s.Step == "slow" {
			found = true
			if s.Status != domain.TimingTimedOut {
				t.Errorf("--timings-json says %q for slow, want timed_out", s.Status)
			}
		}
	}
	if !found {
		t.Errorf("--timings-json has no entry for slow:\n%s", data)
	}

	// Timed out on the tool's own limit (go test's ten minutes): to warden
	// a plain non-zero exit. GAP (#545): nothing but the tool's text tells it
	// from an assertion failure.
	l.commitFiles("tool limit", map[string]string{".warden.yaml": strings.Replace(lanesBase, "sleep 1", "echo 'panic: test timed out after 10m0s'; exit 2", 1)})
	out, code = l.run("run", "pre-push", "--attest-only")
	if code != 1 || l.headHasNote() || strings.Contains(out, "timed out after 30s") {
		t.Fatalf("a tool's own time limit: %d\n%s", code, out)
	}
	if got := timingLine(out, "slow"); got != "fail" {
		t.Errorf("slow timing = %q, want fail:\n%s", got, out)
	}

	// A known-wrong candidate fails its required step: no note, no verify.
	l.commitFiles("back to the base", map[string]string{".warden.yaml": lanesBase})
	l.git("rm", "-q", "unit.ok")
	l.git("commit", "--no-verify", "-m", "wrong candidate")
	if out, code := l.run("run", "pre-push", "--attest-only"); code != 1 || l.headHasNote() {
		t.Fatalf("the wrong candidate passed: %d\n%s", code, out)
	}
	if _, code := l.run("verify", "--key", key); code != 1 {
		t.Error("the wrong candidate verified")
	}

	// Changed policy: the required `unit` step is dropped from the config.
	// The gate passes with fewer steps and plain verify accepts it, saying it
	// has no base policy to compare; named against a target (here HEAD~1,
	// standing in for the branch the change targets), verify names `unit`,
	// and --require-reference-steps fails it (ADR 0020).
	l.commitFiles("drop unit", map[string]string{".warden.yaml": strings.Replace(lanesBase, "[fast, unit, slow, mutation]", "[fast, slow, mutation]", 1)})
	if out, code := l.run("run", "pre-push", "--attest-only"); code != 0 {
		t.Fatalf("the weaker policy did not pass: %d\n%s", code, out)
	}
	if out, code := l.run("verify", "--key", key); code != 0 || !strings.Contains(out, "no base policy to compare") {
		t.Errorf("plain verify on the weaker policy: %d\n%s", code, out)
	}
	if out, code := l.run("verify", "--key", key, "--against", "HEAD~1"); code != 0 || !strings.Contains(out, "steps the target policy runs that this note did not: unit") {
		t.Errorf("verify --against on the weaker policy: %d\n%s", code, out)
	}
	if _, code := l.run("verify", "--key", key, "--against", "HEAD~1", "--require-reference-steps", "--quiet"); code != 1 {
		t.Errorf("verify --require-reference-steps on the weaker policy exited %d, want 1", code)
	}
	out, _ = l.run("why")
	if !regexp.MustCompile(`(?m)^steps run:\s+fast slow mutation$`).MatchString(out) {
		t.Errorf("why does not show the steps that ran:\n%s", out)
	}

	// Skipped: `review` listed with no agent configured. Without a profile
	// the note lists it like a step that ran; `why` says outcomes are not
	// recorded. GAP: only a profile records the difference.
	l.commitFiles("review, no agent", map[string]string{".warden.yaml": strings.Replace(lanesBase, "[fast, unit, slow, mutation]", "[fast, unit, review]", 1)})
	l.commitFiles("unit back", map[string]string{"unit.ok": ""})
	if out, code := l.run("run", "pre-push", "--attest-only"); code != 0 || !strings.Contains(out, "skipped") {
		t.Fatalf("review without an agent: %d\n%s", code, out)
	}
	out, _ = l.run("why")
	if !strings.Contains(out, "review") || !strings.Contains(out, "outcomes:      not recorded") {
		t.Errorf("why on a skipped step:\n%s", out)
	}
}
