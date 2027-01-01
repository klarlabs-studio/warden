package cli

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"go.klarlabs.de/warden/internal/domain"
	gitrepo "go.klarlabs.de/warden/internal/infrastructure/git"
)

const laneConfig = `commands:
  unit: "true"
  e2e: "true"
  fuzz: "true"
steps:
  pre_push: [unit]
  schedule: [fuzz]
  release: [e2e]
`

func here() string { return runtime.GOOS + "/" + runtime.GOARCH }

// laneRepo is lanesRepo with a bare remote that has main.
func laneRepo(t *testing.T, yaml string) (bare, head string) {
	t.Helper()
	lanesRepo(t, yaml)
	bare = filepath.Join(t.TempDir(), "remote.git")
	gitHere(t, "init", "-q", "--bare", bare)
	gitHere(t, "remote", "add", "origin", bare)
	gitHere(t, "push", "-q", "--no-verify", "origin", "main")
	return bare, gitHere(t, "rev-parse", "HEAD")
}

func published(t *testing.T, bare, head string) map[string]domain.RunRecord {
	t.Helper()
	runs, err := (&gitrepo.Repo{Dir: bare}).ReadLaneResults(head, here())
	if err != nil {
		t.Fatal(err)
	}
	return runs
}

// The command a scheduler calls runs the lane's steps and publishes a signed
// result per platform; the push's note and the branch are not touched.
func TestRunLane_PublishesASignedResultOfItsOwn(t *testing.T) {
	bare, head := laneRepo(t, laneConfig)
	code, out, errb := run("run", "release")
	if code != 0 || !strings.Contains(out, "release passed") || !strings.Contains(out, here()) || !strings.Contains(out, "e2e") {
		t.Fatalf("exit %d\n%s%s", code, out, errb)
	}
	rec, ok := published(t, bare, head)["release"]
	if !ok {
		t.Fatal("no published result")
	}
	if rec.CommitSHA != "" || rec.LaneCommit != head || !rec.VerifySignature() ||
		len(rec.StepsRun) != 1 || rec.StepsRun[0] != "e2e" || rec.StepPlatforms["e2e"] != here() ||
		rec.StepOutcomes["e2e"].Outcome != domain.StepExecuted {
		t.Errorf("record %+v", rec)
	}
	if got := gitHere(t, "for-each-ref", "--format=%(refname)", "refs/notes/warden"); got != "" {
		t.Errorf("the push's notes ref: %q", got)
	}
	if code, out, _ := run("verify"); code == 0 {
		t.Errorf("a release run validates the commit: %s", out)
	}
	if code, out, errb := run("run", "schedule"); code != 0 {
		t.Fatalf("schedule: %d %s%s", code, out, errb)
	}
	if got := published(t, bare, head); len(got) != 2 {
		t.Errorf("after both lanes: %v", got)
	}
}

// A run that did not pass is recorded too: otherwise an earlier pass of the
// commit would go on standing for it, and a red night would not be seen.
func TestRunLane_ALaterFailureReplacesAnEarlierPass(t *testing.T) {
	flag := filepath.Join(t.TempDir(), "fail")
	bare, head := laneRepo(t, strings.Replace(laneConfig, `e2e: "true"`, `e2e: "test ! -f `+flag+`"`, 1))
	if code, out, errb := run("run", "release"); code != 0 {
		t.Fatalf("first run: %d\n%s%s", code, out, errb)
	}
	if rec := published(t, bare, head)["release"]; rec.LaneVerdict != domain.LanePassed {
		t.Fatalf("verdict %q", rec.LaneVerdict)
	}
	if err := os.WriteFile(flag, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, errb := run("run", "release")
	if code != 1 || strings.Contains(out, "release passed") || !strings.Contains(out, "recorded as failed") {
		t.Fatalf("exit %d\n%s%s", code, out, errb)
	}
	rec := published(t, bare, head)["release"]
	if rec.LaneVerdict != domain.LaneFailed || rec.LaneCommit != head || !rec.VerifySignature() {
		t.Errorf("record %+v", rec)
	}
}

// A run the machine stopped is recorded as that, not as a failed check.
func TestRunLane_ARunTheMachineStoppedIsRecordedAsBlocked(t *testing.T) {
	bare, head := laneRepo(t, strings.Replace(laneConfig, `e2e: "true"`, `e2e: "no-such-program-here"`, 1))
	code, out, errb := run("run", "release")
	if code != exitEnvironment || !strings.Contains(out, "recorded as blocked") {
		t.Fatalf("exit %d\n%s%s", code, out, errb)
	}
	if rec := published(t, bare, head)["release"]; rec.LaneVerdict != domain.LaneBlocked {
		t.Errorf("verdict %q", rec.LaneVerdict)
	}
}

// A step that counts on another platform is another machine's: it is named,
// and where nothing is left to run the command does not read as green.
func TestRunLane_AStepForAnotherPlatformIsNamed(t *testing.T) {
	other := "platforms:\n  e2e: " + otherPlatform() + "\n"
	bare, head := laneRepo(t, strings.Replace(laneConfig, "release: [e2e]", "release: [e2e, fuzz]", 1)+other)
	code, out, errb := run("run", "release")
	if code != 0 || !strings.Contains(out, "not run here: e2e (counts on "+otherPlatform()+")") {
		t.Fatalf("exit %d\n%s%s", code, out, errb)
	}
	if rec := published(t, bare, head)["release"]; len(rec.StepsRun) != 1 || rec.StepsRun[0] != "fuzz" {
		t.Errorf("steps %v", rec.StepsRun)
	}

	bare, head = laneRepo(t, laneConfig+other)
	code, out, errb = run("run", "release")
	if code != exitEnvironment || !strings.Contains(out+errb, otherPlatform()) {
		t.Fatalf("nothing to run here: exit %d\n%s%s", code, out, errb)
	}
	if got := published(t, bare, head); len(got) != 0 {
		t.Errorf("published %v", got)
	}
}

func TestRunLane_Refusals(t *testing.T) {
	laneRepo(t, "commands:\n  unit: \"true\"\nsteps:\n  pre_push: [unit]\n")
	if code, _, errb := run("run", "release"); code != exitEnvironment || !strings.Contains(errb, "steps.release") {
		t.Errorf("no steps listed: %d %s", code, errb)
	}
	if code, _, _ := run("run", "release", "--attest-only"); code != 2 {
		t.Errorf("a flag of the push gate: %d", code)
	}
}

// A step that changes the checked files passed on something that is not the
// commit, so the run is recorded as failed.
func TestRunLane_AStepThatChangesFilesDoesNotPass(t *testing.T) {
	bare, head := laneRepo(t, strings.Replace(laneConfig, `e2e: "true"`, `e2e: "echo '#' >> .warden.yaml"`, 1))
	code, out, errb := run("run", "release")
	if code != 1 || !strings.Contains(out, "recorded as failed") {
		t.Fatalf("exit %d\n%s%s", code, out, errb)
	}
	if rec := published(t, bare, head)["release"]; rec.LaneVerdict != domain.LaneFailed {
		t.Errorf("verdict %q", rec.LaneVerdict)
	}
}
