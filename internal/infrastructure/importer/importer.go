// Package importer bootstraps a Warden config from the automation a repo
// already carries. Adopting Warden should be one command, not a hand-written
// .warden.yaml, so Detect inspects the conventional places a project keeps its
// lint/test/security commands — Makefile, package.json, pre-commit, prek,
// Lefthook, Husky, GitHub workflows — and maps what it finds onto Warden's built-in
// steps. It is pure
// parsing infrastructure: it reads files and returns a domain.Config plus
// human-readable notes; it never writes or executes anything.
package importer

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"

	"go.klarlabs.de/warden/internal/domain"
)

// stepSecurityScan is the custom step Warden inserts when a repo already runs a
// security/audit command. It is not a built-in — the shell command backs it.
const stepSecurityScan domain.StepName = "security-scan"

// Detect inspects the repo root and returns a starter Config together with
// notes describing what was imported. It is best-effort: every source is
// optional and a missing or malformed file is skipped rather than failing the
// whole detection. When several sources define the same command the higher
// priority one wins — Makefile > package.json > pre-commit > workflows —
// because a
// Makefile target is the most deliberate, project-blessed entrypoint and a
// workflow `run:` line is the most heuristic. When nothing is found the returned
// Config is the zero value and the notes say so, so callers can tell the
// difference between "imported nothing" and "imported an empty config".
func Detect(root string) (domain.Config, []string, error) {
	c := &collector{commands: map[string]string{}, tools: map[domain.Hook][]domain.StepName{}}

	// Ordered by descending priority: the first source to define a command
	// keeps it, so later sources only fill gaps. The hook managers (pre-commit,
	// prek, Lefthook, Husky) get steps of their own, which no other source hides.
	c.fromMakefile(root)
	c.fromPackageJSON(root)
	c.fromHookFile(root)
	c.fromLefthook(root)
	c.fromWorkflows(root)
	c.fromHusky(root)

	if len(c.commands) == 0 {
		return domain.Config{}, append(c.notes,
			"no commands detected in Makefile, package.json, .pre-commit-config.yaml, prek, .husky, lefthook, or GitHub workflows — nothing imported"), nil
	}

	cfg := domain.Config{
		Agent:    "auto",
		Commands: c.commands,
		Steps:    c.steps(),
		Risk:     domain.RiskConfig(domain.DefaultRiskThresholds()),
	}
	for _, h := range domain.AllHooks {
		for _, s := range c.tools[h] {
			cfg.Writes = append(cfg.Writes, string(s))
		}
	}
	return cfg, c.notes, nil
}

// collector accumulates commands and notes across sources, enforcing the
// first-writer-wins priority via setCommand.
type collector struct {
	commands map[string]string
	notes    []string
	// tools are the steps of hook managers, by the Git hook they belong to.
	tools map[domain.Hook][]domain.StepName
}

// steps lists only steps that have a command. A listed lint or test without one
// passes as "skipped", and reads as a check nobody performed; the note says how
// to add it (#558).
func (c *collector) steps() map[string][]domain.StepName {
	has := func(s domain.StepName) []domain.StepName {
		if c.commands[string(s)] == "" {
			return nil
		}
		return []domain.StepName{s}
	}
	lint, test, preCommitTools := has(domain.StepLint), has(domain.StepTest), c.tools[domain.PreCommit]
	c.explainMissing(lint == nil, test == nil)

	preCommit := slices.Concat(lint, preCommitTools)
	if len(preCommit) == 0 {
		preCommit = []domain.StepName{domain.StepCredentials}
		c.notes = append(c.notes, "pre-commit: nothing was found for this hook, so it only looks for leaked credentials, warden's own check")
	}
	// The hooks of pre-commit run again at pre-push, whose note is the proof: a
	// commit made with --no-verify is checked there. The Husky script is the
	// exception, it reads the staged files.
	again := slices.DeleteFunc(slices.Clone(preCommitTools), func(s domain.StepName) bool { return s == stepHuskyPreCommit })
	return map[string][]domain.StepName{
		domain.PreCommit.ConfigKey(): preCommit,
		domain.PrePush.ConfigKey(): slices.Concat([]domain.StepName{domain.StepRebase}, lint, again,
			c.tools[domain.PrePush], has(stepSecurityScan), test),
	}
}

func (c *collector) explainMissing(lint, test bool) {
	if lint {
		c.notes = append(c.notes, `lint is left out: nothing found names your linter. When you know it, add this line under "commands:", and lint to steps.pre_commit and steps.pre_push:
      lint: "<your lint command>"
  The profiles standard and strict need it.`)
	}
	if test {
		c.notes = append(c.notes, `test is left out: nothing found names your tests. When you know the command, add this line under "commands:", and test to steps.pre_push:
      test: "<your test command>"
  The profiles standard and strict need it.`)
	}
}

// setCommand records cmd=val the first time cmd is seen, keeping the earlier
// (higher-priority) source and noting where it came from.
func (c *collector) setCommand(cmd, val, note string) {
	if val == "" {
		return
	}
	if _, ok := c.commands[cmd]; ok {
		return
	}
	c.commands[cmd] = val
	c.notes = append(c.notes, note)
}

// --- Makefile -------------------------------------------------------------

// makefileTargetRE matches a rule's target name at the start of a line, e.g.
// "lint:" or "security-scan: deps". It deliberately ignores indented recipe
// lines and variable assignments (a "=" immediately after the name).
var makefileTargetRE = regexp.MustCompile(`^([A-Za-z0-9][A-Za-z0-9_-]*)\s*:([^=]|$)`)

// fromMakefile maps well-known Makefile targets to commands. A dedicated "lint"
// target is preferred over the finer-grained fmt/vet/format/check ones, since a
// project that has both usually means "lint" to be the umbrella.
func (c *collector) fromMakefile(root string) {
	data, err := os.ReadFile(filepath.Join(root, "Makefile"))
	if err != nil {
		return
	}
	targets := map[string]bool{}
	for _, line := range strings.Split(string(data), "\n") {
		if line == "" || line[0] == '\t' || line[0] == ' ' || line[0] == '.' {
			continue
		}
		if m := makefileTargetRE.FindStringSubmatch(line); m != nil {
			targets[m[1]] = true
		}
	}

	if t := firstPresent(targets, "lint", "vet", "fmt", "format", "check"); t != "" {
		c.setCommand("lint", "make "+t, "Makefile: lint <- target '"+t+"'")
	}
	if targets["test"] {
		c.setCommand("test", "make test", "Makefile: test <- target 'test'")
	}
	if t := firstPresent(targets, "security", "audit", "sec", "scan"); t != "" {
		c.setCommand(string(stepSecurityScan), "make "+t, "Makefile: security-scan <- target '"+t+"'")
	}
}

// firstPresent returns the first candidate that exists in set, or "".
func firstPresent(set map[string]bool, candidates ...string) string {
	for _, c := range candidates {
		if set[c] {
			return c
		}
	}
	return ""
}

// --- package.json ---------------------------------------------------------

// fromPackageJSON reads the npm scripts block. We record the canonical npm
// invocation (npm run lint / npm test / npm audit) rather than the script body,
// since that is the stable entrypoint a contributor already runs.
func (c *collector) fromPackageJSON(root string) {
	data, err := os.ReadFile(filepath.Join(root, "package.json"))
	if err != nil {
		return
	}
	var pkg struct {
		Scripts map[string]string `json:"scripts"`
	}
	if err := json.Unmarshal(data, &pkg); err != nil {
		return
	}
	if _, ok := pkg.Scripts["lint"]; ok {
		c.setCommand("lint", "npm run lint", "package.json: lint <- scripts.lint")
	}
	if _, ok := pkg.Scripts["test"]; ok {
		c.setCommand("test", "npm test", "package.json: test <- scripts.test")
	}
	if _, ok := pkg.Scripts["audit"]; ok {
		c.setCommand(string(stepSecurityScan), "npm audit", "package.json: security-scan <- scripts.audit")
	}
}

// --- GitHub workflows -----------------------------------------------------

// lintHints and testHints are substrings that flag a workflow run: line as a
// lint or test step. This is a heuristic — the notes it produces say so.
var (
	lintHints = []string{"golangci", "eslint", "clippy", "ruff", "lint"}
	testHints = []string{"pytest", "go test", "cargo test", "npm test", "test"}
)

// fromWorkflows scans .github/workflows/*.yml for run: steps and takes the first
// line that looks like a lint or a test command. Workflows are the lowest
// priority source because a run: line is the least explicit signal of intent.
func (c *collector) fromWorkflows(root string) {
	dir := filepath.Join(root, ".github", "workflows")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	files := make([]string, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		if ext := strings.ToLower(filepath.Ext(e.Name())); ext == ".yml" || ext == ".yaml" {
			files = append(files, e.Name())
		}
	}
	sort.Strings(files) // deterministic "first match" across files

	var lint, test string
	for _, name := range files {
		if lint != "" && test != "" {
			break
		}
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			continue
		}
		var node any
		if err := yaml.Unmarshal(data, &node); err != nil {
			continue
		}
		for _, run := range collectRunStrings(node) {
			if lint == "" && matchesHint(run, lintHints) {
				lint = firstLine(run)
			}
			if test == "" && matchesHint(run, testHints) {
				test = firstLine(run)
			}
		}
	}
	c.setCommand("lint", lint, "workflows: lint <- run step (heuristic, best-effort — verify)")
	c.setCommand("test", test, "workflows: test <- run step (heuristic, best-effort — verify)")
}

// collectRunStrings walks a decoded YAML tree and returns every string value
// bound to a "run" key, in document order. This copes with the arbitrary
// nesting of jobs.<id>.steps[].run without modeling the whole workflow schema.
func collectRunStrings(node any) []string {
	var out []string
	switch v := node.(type) {
	case map[string]any:
		for key, val := range v {
			if key == "run" {
				if s, ok := val.(string); ok {
					out = append(out, s)
				}
			}
			out = append(out, collectRunStrings(val)...)
		}
	case []any:
		for _, item := range v {
			out = append(out, collectRunStrings(item)...)
		}
	}
	return out
}

// matchesHint reports whether run contains any hint substring (case-insensitive).
func matchesHint(run string, hints []string) bool {
	low := strings.ToLower(run)
	for _, h := range hints {
		if strings.Contains(low, h) {
			return true
		}
	}
	return false
}

// firstLine returns the first non-empty trimmed line of a (possibly multi-line)
// run: block, which is the actual command in the common single-command case.
func firstLine(run string) string {
	for _, line := range strings.Split(run, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			return line
		}
	}
	return strings.TrimSpace(run)
}
