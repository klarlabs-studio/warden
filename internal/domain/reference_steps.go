package domain

import (
	"slices"
	"strings"
)

// ReferenceComparison is a note's steps against the steps the target branch's
// policy runs for the same change (ADR 0020). It is a report, never a
// verdict: only --require-reference-steps turns Missing, or a comparison that
// could not be made, into a failure.
type ReferenceComparison struct {
	// Ref is the reference as the caller named it, SHA the commit it resolved
	// to, once; verify prints and uses that commit, so a stale ref is visible.
	Ref string `json:"ref"`
	SHA string `json:"sha,omitempty"`
	// Own is set when the reference is the verified commit itself: the
	// target's own policy, compared with nothing.
	Own bool `json:"own,omitempty"`
	// Error says why no comparison was made: a reference that does not
	// resolve, a config there that does not load, no merge base. It changes
	// no verdict unless the caller requires reference steps.
	Error string `json:"error,omitempty"`
	// OutcomesRecorded is false for a note that records no step outcomes:
	// its steps are then compared by name only, and a step listed but
	// skipped cannot be told from one that ran.
	OutcomesRecorded bool `json:"outcomes_recorded"`
	// Missing are the reference's steps the note did not run, in the
	// reference's order: absent from the note, or listed but skipped (or
	// unobserved) where the reference has something to execute for them.
	// ListedButSkipped are those of Missing the note lists. Extra are the
	// note's steps the reference does not have, in the note's order.
	Missing          []StepName `json:"-"`
	ListedButSkipped []StepName `json:"listed_but_skipped,omitempty"`
	// ListedButAdvisory are those of Missing that ran as an advisory step:
	// the note does not say how they ended, so they meet no requirement.
	ListedButAdvisory []StepName `json:"listed_but_advisory,omitempty"`
	Extra             []StepName `json:"-"`
	// Unlisted are the steps the reference lists for a release or a schedule
	// that the commit's configuration no longer lists there (ADR 0025).
	Unlisted []ElsewhereStep `json:"-"`
	// Replatformed are those both list, on different platforms.
	Replatformed []LanePlatform `json:"-"`
	// ListedOnOtherPlatform are those of Missing the note lists without
	// having run them on the platform the reference counts them on.
	ListedOnOtherPlatform []StepName `json:"listed_on_other_platform,omitempty"`
}

// CompareToReference names the steps the reference policy runs that the note
// did not run, and the reverse.
//
// Where the note records outcomes, a listed step that was skipped, or that
// has no observed outcome, did not run: it counts as missing when the
// reference has something to execute for it (ConfiguredToExecute), so a skip
// the reference would make too (no command, no agent, rebase with nothing to
// rebase onto) is not named. Cached and predicted steps were satisfied by a
// pass that ran. A step that was advisory in the note may have failed, and the
// note does not say: it counts as missing, unless the reference has it as
// advisory too or has nothing to run for it. Apart from that, a note without
// outcomes is compared by name. Where the reference declares a platform for a
// step, the note must record a run on it (ADR 0025), so a change that moves a
// step to another platform is named like one that drops it.
//
// carried are the steps that a re-checked note takes from its original (ADR
// 0013), named by whoever verified both notes. The note itself lists only what
// it re-ran, so each carried step is judged on the original, by the outcome it
// has there. A step the note lists itself is judged on the note alone.
func CompareToReference(ref ResolvedPolicy, rec RunRecord, carried ...StepName) ReferenceComparison {
	out := compareSteps(ref, rec)
	if len(carried) == 0 || rec.CarriedOriginal == nil {
		return out
	}
	original := rec.CarriedOriginal
	there := compareSteps(ref, *original)
	fromOriginal := func(s StepName) bool {
		return slices.Contains(carried, s) && slices.Contains(original.StepsRun, s) && !slices.Contains(rec.StepsRun, s)
	}
	out.OutcomesRecorded = out.OutcomesRecorded && there.OutcomesRecorded
	out.Missing = slices.DeleteFunc(out.Missing, func(s StepName) bool {
		return fromOriginal(s) && !slices.Contains(there.Missing, s)
	})
	if len(out.Missing) == 0 {
		out.Missing = nil
	}
	for _, add := range []struct{ to, from *[]StepName }{
		{&out.ListedButSkipped, &there.ListedButSkipped},
		{&out.ListedButAdvisory, &there.ListedButAdvisory},
		{&out.ListedOnOtherPlatform, &there.ListedOnOtherPlatform},
		{&out.Extra, &there.Extra},
	} {
		for _, s := range *add.from {
			if fromOriginal(s) {
				*add.to = append(*add.to, s)
			}
		}
	}
	return out
}

// compareSteps is CompareToReference for the steps one note lists itself.
func compareSteps(ref ResolvedPolicy, rec RunRecord) ReferenceComparison {
	out := ReferenceComparison{OutcomesRecorded: rec.StepOutcomes != nil}
	for _, s := range ref.Steps {
		if !slices.Contains(rec.StepsRun, s) {
			out.Missing = append(out.Missing, s)
			continue
		}
		if rec.wasAdvisory(s) && !ref.AdvisorySteps[s] && ref.NothingToRun(s) == "" {
			out.Missing = append(out.Missing, s)
			out.ListedButAdvisory = append(out.ListedButAdvisory, s)
			continue
		}
		if want := ref.Platforms[s]; want != "" && rec.StepPlatforms[s] != want {
			out.Missing = append(out.Missing, s)
			out.ListedOnOtherPlatform = append(out.ListedOnOtherPlatform, s)
			continue
		}
		if !out.OutcomesRecorded {
			continue
		}
		obs, observed := rec.StepOutcomes[s]
		if (!observed || obs.Outcome == StepSkipped) && ref.ConfiguredToExecute(s) {
			out.Missing = append(out.Missing, s)
			out.ListedButSkipped = append(out.ListedButSkipped, s)
		}
	}
	for _, s := range rec.StepsRun {
		if slices.Contains(ref.Steps, s) {
			continue
		}
		// A step the note lists but skipped is not one it ran: where the
		// note records outcomes, it is not extra.
		if out.OutcomesRecorded {
			if obs, observed := rec.StepOutcomes[s]; !observed || obs.Outcome == StepSkipped {
				continue
			}
		}
		out.Extra = append(out.Extra, s)
	}
	return out
}

// wasAdvisory reports whether step s ran as an advisory step. Its evidence says
// so in every note since advisory steps exist, with outcomes or without.
func (r RunRecord) wasAdvisory(s StepName) bool {
	kind := string(s) + "." + string(StepAdvisory)
	return r.StepOutcomes[s].Outcome == StepAdvisory ||
		slices.ContainsFunc(r.Evidence, func(e EvidenceEntry) bool { return e.Kind == kind })
}

// ConfiguredToExecute reports whether the policy alone gives step s something
// to execute, by the same choice a gate makes for the step's implementation:
// an agent step runs its own command or a configured agent with a command, a
// built-in shell step its command, and a custom step its command or its
// binary; credentials always runs. Rebase and per-workspace steps are false:
// whether they do work depends on the repository and the change at run time,
// not on policy, so their skip is never read as the policy's.
func (p ResolvedPolicy) ConfiguredToExecute(s StepName) bool {
	if p.Workspaces != nil {
		if _, ok := p.Workspaces.Steps[s]; ok {
			return false
		}
	}
	command := strings.TrimSpace(p.Commands[string(s)]) != ""
	switch {
	case s == StepRebase:
		return false
	case s == StepCredentials:
		return true
	case s.IsAgentStep():
		agent := p.AgentFor(s)
		return command || (agent != "" && strings.TrimSpace(ResolveAgentCommand(p.AgentCommands, agent)) != "")
	case s.IsBuiltin():
		return command
	default:
		return true
	}
}

// NothingToRun names why step s passes as skipped under p at every run (#567):
// a built-in step without its command, an agent step without an agent. It is
// empty for a step with something to run, and where only the run can tell:
// rebase and per-workspace steps. A custom step is never skipped; without a
// command or binary it stops the gate.
func (p ResolvedPolicy) NothingToRun(s StepName) string {
	if s == StepRebase || !s.IsBuiltin() || p.ConfiguredToExecute(s) {
		return ""
	}
	if p.Workspaces != nil {
		if _, ok := p.Workspaces.Steps[s]; ok {
			return ""
		}
	}
	if s.IsAgentStep() {
		return "no agent"
	}
	return "no command"
}
