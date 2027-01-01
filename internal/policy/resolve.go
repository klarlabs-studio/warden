// Package policy is Warden's rule-resolution domain service. It resolves a
// domain Config into a ResolvedPolicy for a concrete hook invocation, applying
// rule matching and stacking (§5.2). It is a pure domain service: it depends
// only on the domain model and the standard library — no I/O, no infrastructure
// — so config loading and persistence live in infrastructure/config instead.
package policy

import (
	"maps"
	"slices"
	"sort"
	"time"

	"go.klarlabs.de/warden/internal/domain"
)

// parseTimeouts converts the config's step→duration-string map into parsed
// durations, treating a non-positive value as "no limit" ("0" is the explicit
// no-limit marker). Unparseable and negative values are rejected upstream at
// config load (see domain.Config.Validate), so the err/positivity guards here
// are defense-in-depth for a config built programmatically past Validate.
func parseTimeouts(raw map[string]string) map[domain.StepName]time.Duration {
	if len(raw) == 0 {
		return nil
	}
	out := make(map[domain.StepName]time.Duration, len(raw))
	for step, s := range raw {
		if d, err := time.ParseDuration(s); err == nil && d > 0 {
			out[domain.StepName(step)] = d
		}
	}
	return out
}

// cacheGlobs re-keys the config's step→globs map by StepName.
func cacheGlobs(raw map[string][]string) map[domain.StepName][]string {
	if len(raw) == 0 {
		return nil
	}
	out := make(map[domain.StepName][]string, len(raw))
	for step, globs := range raw {
		if len(globs) > 0 {
			out[domain.StepName(step)] = globs
		}
	}
	return out
}

// Input carries everything a resolution needs about the invocation under
// evaluation.
type Input struct {
	Hook   domain.Hook
	Branch string
	Paths  []string
	Risk   domain.Risk
}

// matched is a rule that fired, tagged with its declaration index and
// specificity so per-field overlay can pick a winner.
type matched struct {
	rule        domain.Rule
	index       int
	specificity int
	name        string
}

// Resolve computes the effective policy for the invocation. Matching rules
// stack: per field the most specific matching rule wins, ties broken by
// declaration order (later wins); step add/skip are unioned across all
// matching rules (§5.2).
func Resolve(cfg domain.Config, in Input) domain.ResolvedPolicy {
	matches := matchingRules(cfg, in)

	res := domain.ResolvedPolicy{
		Hook:      in.Hook,
		Execution: cfg.Execution,
		Agents:    map[domain.StepName]string{},
		AutoFix:   map[domain.StepName]int{},
		Commands:  cfg.Commands,
		Risk:      in.Risk,
		// Concurrent step execution is on unless explicitly disabled.
		Parallel:        cfg.Parallel == nil || *cfg.Parallel,
		Timeouts:        parseTimeouts(cfg.Timeouts),
		Cache:           cacheGlobs(cfg.Cache),
		PredictiveCache: cfg.PredictiveCache,
		// The security gate's posture is a whole-config setting, not something a
		// per-branch rule overlays: "which findings fail a push" should not vary
		// silently with the branch you happen to be on.
		SecurityScan: cfg.SecurityScan,
		Diagnostics:  diagnostics(cfg.Diagnostics),
	}

	res.ConfigurationDigest, _ = domain.DigestJSON(cfg)

	res.Steps = resolveSteps(cfg, in.Hook, matches)
	// Materialize gitignored deps by default; symlink_deps: true opts out.
	res.MaterializeDeps = cfg.SymlinkDeps == nil || !*cfg.SymlinkDeps
	res.WriteSteps = stepSet(cfg.Writes)
	res.CommitScopedSteps = stepSet(cfg.CommitScoped)
	res.TreeSafeSteps = stepSet(cfg.TreeSafe)
	res.AdvisorySteps = stepSet(cfg.Advisory)
	res.LightSteps = stepSet(cfg.LightSteps)
	resolveOverlays(&res, matches)
	resolveLanes(&res, cfg)
	resolveProfile(&res, cfg)
	res.Workspaces = resolveWorkspaces(cfg, in.Hook)

	for _, m := range matches {
		res.MatchedRules = append(res.MatchedRules, m.name)
	}
	return res
}

// resolveLanes carries the declared platforms into the policy and, for a push,
// names the checks of steps.schedule and steps.release that it does not run.
func resolveLanes(res *domain.ResolvedPolicy, cfg domain.Config) {
	for step, platform := range cfg.Platforms {
		if res.Platforms == nil {
			res.Platforms = make(map[domain.StepName]string, len(cfg.Platforms))
		}
		res.Platforms[domain.StepName(step)] = platform
	}
	if res.Hook != domain.PrePush {
		return
	}
	at := map[domain.StepName]int{}
	for _, lane := range []string{domain.LaneSchedule, domain.LaneRelease} {
		for _, s := range cfg.Steps[lane] {
			if slices.Contains(res.Steps, s) {
				continue
			}
			i, seen := at[s]
			if !seen {
				i = len(res.Elsewhere)
				at[s] = i
				res.Elsewhere = append(res.Elsewhere, domain.ElsewhereStep{Step: s, Platform: res.Platforms[s]})
			}
			if !slices.Contains(res.Elsewhere[i].When, lane) {
				res.Elsewhere[i].When = append(res.Elsewhere[i].When, lane)
			}
		}
	}
}

// diagnostics keys Config.Diagnostics by step name, or nil when none is set.
func diagnostics(in map[string]string) map[domain.StepName]string {
	if len(in) == 0 {
		return nil
	}
	out := make(map[domain.StepName]string, len(in))
	for step, file := range in {
		out[domain.StepName(step)] = file
	}
	return out
}

// stepSet builds a StepName set from a config string list (e.g. Config.Writes),
// or nil when empty.
func stepSet(names []string) map[domain.StepName]bool {
	if len(names) == 0 {
		return nil
	}
	set := make(map[domain.StepName]bool, len(names))
	for _, n := range names {
		set[domain.StepName(n)] = true
	}
	return set
}

// matchingRules returns the rules whose every set condition is satisfied, in
// declaration order, each annotated with specificity.
func matchingRules(cfg domain.Config, in Input) []matched {
	var out []matched
	for i, r := range cfg.Rules {
		if !ruleMatches(r.Match, in) {
			continue
		}
		out = append(out, matched{
			rule:        r,
			index:       i,
			specificity: r.Match.Specificity(),
			name:        ruleName(r, i),
		})
	}
	return out
}

// ruleMatches reports whether every set field of m holds for the invocation.
func ruleMatches(m domain.Match, in Input) bool {
	if m.Branch != "" && !domain.GlobMatch(m.Branch, in.Branch) {
		return false
	}
	if m.Risk != "" && m.Risk != in.Risk {
		return false
	}
	if len(m.Paths) > 0 && !anyPathMatches(m.Paths, in.Paths) {
		return false
	}
	return true
}

// anyPathMatches is true if any glob matches any changed path (glob-any, §5.2).
func anyPathMatches(globs, paths []string) bool {
	for _, g := range globs {
		for _, p := range paths {
			if domain.GlobMatch(g, p) {
				return true
			}
		}
	}
	return false
}

// resolveSteps starts from the base step list for the hook (config-supplied or
// default) and applies unioned add/skip directives from all matching rules.
func resolveSteps(cfg domain.Config, hook domain.Hook, matches []matched) []domain.StepName {
	base := baseSteps(cfg, hook)

	// Collect unioned skip and positioned adds across all matching rules.
	skip := map[domain.StepName]bool{}
	type add struct {
		step  domain.StepName
		after domain.StepName
	}
	var adds []add
	seenAdd := map[domain.StepName]bool{}

	key := hook.ConfigKey()
	for _, m := range matches {
		edit, ok := m.rule.Then.Steps[key]
		if !ok {
			continue
		}
		for _, s := range edit.Skip {
			skip[s] = true
		}
		for _, s := range edit.Add {
			if seenAdd[s] {
				continue
			}
			seenAdd[s] = true
			adds = append(adds, add{step: s, after: edit.InsertAfter})
		}
	}

	// Build result: base minus skips, then insert adds.
	var steps []domain.StepName
	for _, s := range base {
		if !skip[s] {
			steps = append(steps, s)
		}
	}
	for _, a := range adds {
		if skip[a.step] {
			continue
		}
		steps = insertAfter(steps, a.step, a.after)
	}
	return steps
}

// baseSteps returns the hook's configured step list, or the built-in default
// when config omits it.
func baseSteps(cfg domain.Config, hook domain.Hook) []domain.StepName {
	if cfg.Steps != nil {
		if s, ok := cfg.Steps[hook.ConfigKey()]; ok {
			return append([]domain.StepName(nil), s...)
		}
	}
	return domain.DefaultSteps(hook)
}

// insertAfter places step immediately after the named anchor; if the anchor is
// empty or absent, step is appended.
func insertAfter(steps []domain.StepName, step, after domain.StepName) []domain.StepName {
	if after == "" {
		return append(steps, step)
	}
	for i, s := range steps {
		if s != after {
			continue
		}
		out := make([]domain.StepName, 0, len(steps)+1)
		out = append(out, steps[:i+1]...)
		out = append(out, step)
		out = append(out, steps[i+1:]...)
		return out
	}
	return append(steps, step)
}

// resolveOverlays applies per-field last-most-specific-wins overlays for
// agent, auto_fix, and require_approval (§5.2).
func resolveOverlays(res *domain.ResolvedPolicy, matches []matched) {
	// Order matches by (specificity asc, index asc) so that later, more
	// specific writes overwrite earlier ones — leaving the winner in place.
	ordered := append([]matched(nil), matches...)
	sort.SliceStable(ordered, func(i, j int) bool {
		if ordered[i].specificity != ordered[j].specificity {
			return ordered[i].specificity < ordered[j].specificity
		}
		return ordered[i].index < ordered[j].index
	})

	for _, m := range ordered {
		t := m.rule.Then
		maps.Copy(res.Agents, t.Agent)
		maps.Copy(res.AutoFix, t.AutoFix)
		if t.RequireApproval != nil {
			res.RequireApproval = *t.RequireApproval
		}
	}
}

// resolveProfile records the compliance profile in force and applies the
// top-level `agent:` under it.
//
// `agent:` has been parsed and merged since the start but never applied: only
// rules[].then.agent selected an agent. Turning it on for every repo would start
// model calls on every push in repos that set it long ago and forgot, so it
// applies only where a profile is in force — a deliberate, reviewed opt-in —
// and only when it names a bundled preset, whose command and behavior warden
// knows. "auto" and custom agents stay inert. A rule's per-step agent still
// wins over it.
func resolveProfile(res *domain.ResolvedPolicy, cfg domain.Config) {
	if cfg.Profile == "" {
		return
	}
	p, err := domain.ParseComplianceProfile(cfg.Profile)
	if err != nil {
		return // Validate rejects this at load; a hand-built config gets no profile
	}
	res.Profile = &domain.ResolvedProfile{
		Name:   p.String(),
		Level:  p.Level().String(),
		Digest: p.Digest(),
		Floors: p.FloorStatus(cfg),
	}
	if domain.AgentPreset(cfg.Agent) == "" {
		return
	}
	for _, s := range res.Steps {
		if s.IsAgentStep() && res.Agents[s] == "" {
			res.Agents[s] = cfg.Agent
		}
	}
}

// resolveWorkspaces carries the workspaces and per_workspace blocks into the
// policy, with defaults spelled out, or returns nil when the config sets
// neither. Notice says what per-workspace steps do in this hook.
func resolveWorkspaces(cfg domain.Config, hook domain.Hook) *domain.ResolvedWorkspaces {
	if cfg.Workspaces == nil && len(cfg.PerWorkspace) == 0 {
		return nil
	}
	out := &domain.ResolvedWorkspaces{
		Select: domain.WorkspaceSelectAll,
		Rules:  cfg.SelectionRules(),
		Active: true,
	}
	if w := cfg.Workspaces; w != nil {
		out.Discover = w.Discover
		if w.Select != "" {
			out.Select = w.Select
		}
		out.Concurrency = w.Concurrency
	}
	out.Notice = domain.WorkspaceExecutionNotice(hook, out.Select)
	if len(cfg.PerWorkspace) > 0 {
		out.Steps = make(map[domain.StepName]domain.PerWorkspaceStep, len(cfg.PerWorkspace))
		for step, def := range cfg.PerWorkspace {
			out.Steps[domain.StepName(step)] = def
		}
	}
	return out
}
