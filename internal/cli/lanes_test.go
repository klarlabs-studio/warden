package cli

import (
	"runtime"
	"strings"
	"testing"
)

// otherPlatform is a platform this machine is not.
func otherPlatform() string { return "plan9/" + runtime.GOARCH }

func lanesRepo(t *testing.T, yaml string) string {
	t.Helper()
	t.Setenv("WARDEN_CONFIG_DIR", t.TempDir())
	dir := gitRepo(t)
	writeConfig(t, dir, yaml)
	gitHere(t, "add", ".warden.yaml")
	gitHere(t, "commit", "--no-verify", "-m", "policy")
	return dir
}

const lanesSteps = "commands:\n  unit: \"true\"\n  unit-elsewhere: \"exit 1\"\nsteps:\n  pre_push: [unit]\n  release: [unit-elsewhere]\n"

// A step that runs before a release is named in the push's result as not run
// here, never among the steps that passed.
func TestRunPrePush_NamesACheckNotRunHere(t *testing.T) {
	lanesRepo(t, lanesSteps+"platforms:\n  unit-elsewhere: "+otherPlatform()+"\n")
	code, out, errb := run("run", "pre-push", "--attest-only")
	if code != 0 && code != 4 {
		t.Fatalf("gate: %d %s %s", code, out, errb)
	}
	want := "warden: not run here: unit-elsewhere (before a release, counts on " + otherPlatform() + ")\n"
	if !strings.Contains(out, want) {
		t.Errorf("output lacks %q:\n%s", want, out)
	}
	for _, line := range strings.Split(out, "\n") {
		if strings.Contains(line, "passed") && strings.Contains(line, "unit-elsewhere") {
			t.Errorf("named as passed: %s", line)
		}
	}
	if code, out, _ := run("policy", "explain", "--hook", "pre-push"); code != 0 || !strings.Contains(out, "not run here:    unit-elsewhere (before a release") {
		t.Errorf("policy explain: %d\n%s", code, out)
	}
}

// A listed step runs only where its result can count. Elsewhere the gate
// stops: it neither runs the step nor passes without it.
func TestRunPrePush_AStepForAnotherPlatformStopsTheGate(t *testing.T) {
	lanesRepo(t, "commands:\n  unit: \"echo ran-it; true\"\nsteps:\n  pre_push: [unit]\nplatforms:\n  unit: "+otherPlatform()+"\n")
	code, out, errb := run("run", "pre-push", "--attest-only")
	if code != exitEnvironment {
		t.Fatalf("exit = %d, want %d: %s %s", code, exitEnvironment, out, errb)
	}
	all := out + errb
	want := "unit counts only on " + otherPlatform() + "; here it would run on " + runtime.GOOS + "/" + runtime.GOARCH + ", so it was not run"
	if !strings.Contains(all, want) {
		t.Errorf("output lacks %q:\n%s", want, all)
	}
	if strings.Contains(all, "ran-it") {
		t.Errorf("the command ran:\n%s", all)
	}
}

// The note says which platform a step with a declared one ran on, signed; and
// a branch that declares another platform than the target is named like one
// that dropped the step.
func TestVerifyReference_NamesAStepMovedToAnotherPlatform(t *testing.T) {
	here := runtime.GOOS + "/" + runtime.GOARCH
	config := func(platform string) string {
		return "commands:\n  unit: \"true\"\nsteps:\n  pre_push: [unit]\nplatforms:\n  unit: " + platform + "\n"
	}
	dir := lanesRepo(t, config(otherPlatform()))
	gitHere(t, "branch", "target")
	writeConfig(t, dir, config(here))
	gitHere(t, "add", ".warden.yaml")
	gitHere(t, "commit", "--no-verify", "-m", "unit counts here")
	head := gitHere(t, "rev-parse", "HEAD")
	if code, out, errb := run("run", "pre-push", "--attest-only"); code != 0 && code != 4 {
		t.Fatalf("gate: %d %s %s", code, out, errb)
	}
	svc, err := newService(autoApprover{})
	if err != nil {
		t.Fatal(err)
	}
	rec, err := svc.Repo().ReadNote(head)
	if err != nil || rec == nil {
		t.Fatalf("no note: %v", err)
	}
	if rec.StepPlatforms["unit"] != here {
		t.Fatalf("note platforms = %v, want unit on %s", rec.StepPlatforms, here)
	}
	payload, err := rec.SigningPayload()
	if err != nil || !strings.Contains(string(payload), `"step_platforms"`) {
		t.Errorf("the platform is not in the signed payload: %v %s", err, payload)
	}
	_, out, errb := run("verify", "--against", "target")
	want := "unit (no run on the platform it counts on)"
	if !strings.Contains(out+errb, want) {
		t.Errorf("verify lacks %q:\n%s%s", want, out, errb)
	}
	code, out, errb := run("verify", "--range", "target..HEAD")
	if !strings.Contains(out+errb, want) {
		t.Errorf("verify --range lacks %q: %d\n%s%s", want, code, out, errb)
	}
}
