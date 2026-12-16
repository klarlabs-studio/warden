package policy

import (
	"maps"
	"slices"

	"go.klarlabs.de/warden/internal/domain"
)

// ForRecord is the policy a recorded pre-push run was gated under, rebuilt
// from what the record signs and the configuration at the commit's tree
// (ADR 0011). It exists to recompute a carried run's commit-scoped steps
// without trusting anybody's list of them.
//
// Steps and agents come from the record (StepsRun, Agent): rules decide both,
// and the record states the outcome, so no rule has to be re-matched. The
// commands, the security-scan mode and the commit_scoped/tree_safe
// declarations are whole-config settings, read from cfg.
func ForRecord(cfg domain.Config, steps []domain.StepName, agents map[domain.StepName]string) domain.ResolvedPolicy {
	p := Resolve(cfg, Input{Hook: domain.PrePush})
	p.Steps = slices.Clone(steps)
	p.Agents = maps.Clone(agents)
	if p.Agents == nil {
		p.Agents = map[domain.StepName]string{}
	}
	p.Commands = cfg.Commands
	p.AgentCommands = cfg.AgentCommands
	return p
}
