package domain

import (
	"regexp"
	"slices"
	"strings"
)

// StepName identifies a pipeline step. Built-in steps have reserved names;
// custom steps supplied by a repo author use any other name and run through
// the subprocess adapter.
type StepName string

// stepNameRe is the allowlist for a syntactically safe step name: an
// alphanumeric start followed by alphanumerics, '-' or '_'. It deliberately
// excludes path separators, '.', whitespace and shell metacharacters.
var stepNameRe = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]*$`)

// Valid reports whether s is a syntactically safe step name. This is the
// security allowlist that keeps a repo-authored custom step name from smuggling
// a path separator or shell metacharacter into
// exec.LookPath("warden-step-"+name): a name like "x/evil" or "../../bin/sh"
// would otherwise be treated by LookPath as a relative path and execute a
// repo-committed binary instead of resolving a trusted step off PATH. All
// built-in step names satisfy this pattern.
func (s StepName) Valid() bool {
	return stepNameRe.MatchString(string(s))
}

// Built-in steps. DefaultSteps says which of them run when config lists none.
const (
	StepIntent   StepName = "intent"
	StepRebase   StepName = "rebase"
	StepReview   StepName = "review"
	StepTest     StepName = "test"
	StepDocument StepName = "document"
	StepLint     StepName = "lint"
	// StepCredentials refuses a push whose changed files carry a live-looking
	// credential. Named "credentials" rather than "secrets" so it does not
	// shadow the `secrets` command step the gitleaks recipe tells repos to add.
	StepCredentials StepName = "credentials"
	// StepPush is the terminal write-external action the daemon performs
	// itself on a full pass (§4.3). It is never listed in user config; the
	// runner appends it to a passing pre-push run.
	StepPush StepName = "push"
)

// StepSecurityScan is the conventional name for a repo's security scan. It is
// deliberately NOT a built-in: the step is still defined by a command in
// `commands:`, and a repo is free to point it at whatever scanner it uses. The
// name is reserved here only so warden can recognize it and, when the command
// is one whose report it can read, gate on the findings the change introduced
// rather than on the tree's total state (see infrastructure/steps.
// SecurityScanStep). A repo that names its scan step something else keeps the
// plain run-the-command behavior.
const StepSecurityScan StepName = "security-scan"

// builtinSteps is the set of step names Warden implements natively. Custom
// steps are anything not in this set.
var builtinSteps = map[StepName]bool{
	StepIntent:      true,
	StepRebase:      true,
	StepReview:      true,
	StepTest:        true,
	StepDocument:    true,
	StepLint:        true,
	StepCredentials: true,
	StepPush:        true,
}

// IsBuiltin reports whether s is a Warden built-in step.
func (s StepName) IsBuiltin() bool { return builtinSteps[s] }

// builtinAgentSteps are the built-in steps executed by a coding agent (see
// infrastructure/steps registry). Editing the worktree is part of what these do
// — a document agent writes docs, an intent/review agent may amend — so for
// scheduling they count as tree-writers and never share a parallel batch.
var builtinAgentSteps = map[StepName]bool{
	StepIntent:   true,
	StepReview:   true,
	StepDocument: true,
}

// IsAgentStep reports whether s is a built-in coding-agent step. Custom steps
// assigned an agent by a rule are detected separately via ResolvedPolicy.AgentFor.
func (s StepName) IsAgentStep() bool { return builtinAgentSteps[s] }

// DefaultSteps returns the default step subset for a hook when config omits an
// explicit list: lint only for pre-commit; rebase, test, lint and credentials
// for pre-push.
//
// No default step asks an AI (#561): the default gate is fast and gives the
// same answer for the same change. A project that wants intent, review or
// document lists it under steps:, and UnlistedAgentSteps finds the projects
// that set one up without listing it.
//
// rebase comes first because it decides the tree the others validate. The rest
// only read, so they share a single parallel batch. credentials is among them
// because a leaked token is the one failure a follow-up commit cannot undo: it
// must be caught before anything leaves the machine. It reads only the changed
// files, so it costs nothing measurable.
func DefaultSteps(h Hook) []StepName {
	switch h {
	case PreCommit:
		return []StepName{StepLint}
	case PrePush:
		return []StepName{StepRebase, StepTest, StepLint, StepCredentials}
	default:
		return nil
	}
}

// UnlistedAgentSteps returns the built-in agent steps cfg gives something to
// run while leaving the pre-push list to the defaults, which no longer contain
// them (#561). They ran at every push before, so the project has to be told. A
// step counts when it has a command, when a rule hands it an agent that has
// one, or when the profile hands it the top-level agent. A step a rule adds to
// pre-push is listed.
func UnlistedAgentSteps(cfg Config) []StepName {
	key := PrePush.ConfigKey()
	if _, listed := cfg.Steps[key]; listed {
		return nil
	}
	var out []StepName
	for _, s := range []StepName{StepIntent, StepReview, StepDocument} {
		runs := strings.TrimSpace(cfg.Commands[string(s)]) != "" ||
			(cfg.Profile != "" && AgentPreset(cfg.Agent) != "")
		added := false
		for _, r := range cfg.Rules {
			agent := r.Then.Agent[s]
			runs = runs || (agent != "" && strings.TrimSpace(ResolveAgentCommand(cfg.AgentCommands, agent)) != "")
			added = added || slices.Contains(r.Then.Steps[key].Add, s)
		}
		if runs && !added {
			out = append(out, s)
		}
	}
	return out
}

// stagedOnlyScans are the commands `warden import` wrote as security-scan for
// two pre-commit hooks up to 0.53. As their projects ship them, both hooks look
// only at staged or new files, and when a push is gated there are none: the
// step passed and scanned nothing. The value scans the files of the tree.
var stagedOnlyScans = map[string]string{
	"pre-commit run --all-files gitleaks":   "gitleaks dir . --redact",
	"pre-commit run --all-files trufflehog": "trufflehog filesystem . --results=verified --fail",
}

// StagedOnlyScan reports whether cfg runs such a command as security-scan at
// pre-push, and the command to put in its place. Only the exact command
// counts: another one is the user's own.
func StagedOnlyScan(cfg Config) (command, replacement string, found bool) {
	command = strings.TrimSpace(cfg.Commands[string(StepSecurityScan)])
	replacement, found = stagedOnlyScans[command]
	return command, replacement, found && slices.Contains(cfg.Steps[PrePush.ConfigKey()], StepSecurityScan)
}

// DeferredSteps returns the steps in later that ran is missing — the checks a
// split policy postpones to a subsequent hook. It is the domain rule behind
// "lint is green, tests are unrun": a hook that reports a bare pass invites the
// reader to conclude the whole tree is validated, which is only true when
// nothing is deferred. Order follows later; duplicates collapse.
func DeferredSteps(ran, later []StepName) []StepName {
	done := make(map[StepName]bool, len(ran))
	for _, s := range ran {
		done[s] = true
	}
	var out []StepName
	seen := make(map[StepName]bool, len(later))
	for _, s := range later {
		if done[s] || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	return out
}

// DescribeSteps is JoinSteps with each step that did not execute qualified by
// its outcome: "lint; review: skipped, no agent configured". With no notes it is
// exactly JoinSteps, so an ordinary run reads as it always did; once any step
// carries a clause the separator becomes "; " so the clause's own comma cannot
// be mistaken for the list's.
func DescribeSteps(steps []StepName, labels map[StepName]string) string {
	qualified := false
	parts := make([]string, len(steps))
	for i, s := range steps {
		parts[i] = string(s)
		if l, ok := labels[s]; ok {
			parts[i] += ": " + l
			qualified = true
		}
	}
	if !qualified {
		return strings.Join(parts, ", ")
	}
	return strings.Join(parts, "; ")
}

// JoinSteps renders a step list as a comma-separated string for a one-line
// human-facing summary ("lint, test"). An empty list renders as "".
func JoinSteps(steps []StepName) string {
	parts := make([]string, len(steps))
	for i, s := range steps {
		parts[i] = string(s)
	}
	return strings.Join(parts, ", ")
}

// HookManagerSteps are the names `warden import` gives to steps that run a hook
// manager's own configuration (#558).
var HookManagerSteps = []StepName{
	"pre-commit-hooks", "pre-push-hooks",
	"prek-pre-commit", "prek-pre-push",
	"lefthook-pre-commit", "lefthook-pre-push",
}
