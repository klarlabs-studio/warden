package cli

import (
	"strings"
	"testing"
)

const agentStepNotice = "the default pre-push steps no longer include"

// #561: the default push gate asks no AI, and says so to a project that set an
// agent step up but never listed it, which would otherwise lose it in silence.
func TestDefaultPushGateHasNoAgentSteps(t *testing.T) {
	for _, tc := range []struct {
		name, config string
		notice       string // the steps the notice names; "" for no notice
	}{
		{"nothing set up", "agent: auto\n", ""},
		{"an agent without a profile was never run", "agent: claude\n", ""},
		{"a command", "commands: { review: ./review.sh }\n", "review"},
		{"commands for two", "commands: { review: ./review.sh, intent: ./intent.sh }\n", "intent, review"},
		{"an empty command", "commands: { review: \"\" }\n", ""},
		{"a rule's agent", "rules:\n  - match: { risk: high }\n    then: { agent: { review: claude } }\n", "review"},
		{"a rule's agent that has no command", "rules:\n  - match: { risk: high }\n    then: { agent: { review: nobody } }\n", ""},
		{"a rule that adds the step", "commands: { review: ./review.sh }\nrules:\n  - match: { branch: main }\n    then: { steps: { pre_push: { add: [review] } } }\n", ""},
		{"a profile's agent", "profile: permissive\nagent: claude\n", "intent, review, document"},
		{"only pre_commit is listed", "commands: { review: ./review.sh }\nsteps: { pre_commit: [lint] }\n", "review"},
		{"the project lists its steps without it", "commands: { review: ./review.sh }\nsteps: { pre_push: [lint] }\n", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := gitRepo(t)
			writeConfig(t, dir, tc.config)
			code, out, errb := run("policy", "explain", "--hook", "pre-push")
			if code != 0 {
				t.Fatalf("policy explain: exit %d\n%s%s", code, out, errb)
			}
			if tc.notice == "" {
				if strings.Contains(errb, agentStepNotice) {
					t.Fatalf("unexpected notice:\n%s", errb)
				}
				return
			}
			if n := strings.Count(errb, agentStepNotice); n != 1 {
				t.Fatalf("want the notice once, got %d:\n%s", n, errb)
			}
			if want := "warden: " + tc.notice + ": set up in the configuration"; !strings.Contains(errb, want) {
				t.Errorf("notice must start with %q:\n%s", want, errb)
			}
			if !strings.Contains(errb, "steps.pre_push") {
				t.Errorf("notice must name the key to set:\n%s", errb)
			}
		})
	}
}

// A project that names the steps keeps them, in its own order.
func TestListedAgentStepsAreKept(t *testing.T) {
	dir := gitRepo(t)
	writeConfig(t, dir, "commands: { review: ./review.sh }\nsteps: { pre_push: [intent, review, lint, document] }\n")
	code, out, errb := run("policy", "explain", "--hook", "pre-push")
	if code != 0 {
		t.Fatalf("policy explain: exit %d\n%s%s", code, out, errb)
	}
	last := -1
	for _, s := range []string{"intent", "review", "lint", "document"} {
		i := strings.Index(out, s)
		if i <= last {
			t.Fatalf("listed step %s missing or out of order:\n%s", s, out)
		}
		last = i
	}
	if strings.Contains(errb, agentStepNotice) {
		t.Errorf("unexpected notice:\n%s", errb)
	}
}
