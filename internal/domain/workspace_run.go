package domain

import (
	"fmt"
	"slices"
	"strings"
)

// Full rules that only a run applies. Select never returns them: they say why
// a run checked every workspace without asking Select at all.
const (
	// FullRuleSelectAll: the configuration says `workspaces.select: all`
	// (the default).
	FullRuleSelectAll FullRule = "select-all"
	// FullRuleAttestOnly: an --attest-only run is always full. CI is where
	// full-scope anchors come from, so it never rests on one.
	FullRuleAttestOnly FullRule = "attest-only"
	// FullRuleNoSigner: no signer is available. An affected-scope note is
	// worthless unsigned (nothing could later tell it from a hand-edited
	// one), so the run checks every workspace instead.
	FullRuleNoSigner FullRule = "no-signer"
	// FullRuleNoAnchor: no first-parent ancestor within the search bound
	// carries a trusted full-scope note of the same configuration that ran
	// every per-workspace step of this run. With nothing to measure the change
	// from, the run checks every workspace, and its note becomes an anchor.
	FullRuleNoAnchor FullRule = "no-anchor"
	// FullRuleWriterOrder: a step whose writes are kept (rebase, auto_fix,
	// writes:) runs at or after a per-workspace step, so the tree the
	// selection was computed on is not the tree that gets committed.
	FullRuleWriterOrder FullRule = "writer-order"
	// FullRuleAlreadyFull: the commit being pushed already carries a
	// full-scope note this run would accept as an anchor (signed by a
	// trusted key, the same configuration and step templates, its own tree),
	// so an affected run would replace a full gate with a partial one (#521
	// review). The run checks every workspace again instead, so the note it
	// writes stays full and its status stays success.
	FullRuleAlreadyFull FullRule = "already-full"
)

// FullSelection selects every workspace of head, for the given reason. It is
// the selection a run uses when it does not apply Select: its Kind is
// SelectionFull and every workspace carries ReasonFull, exactly as a full
// result of Select would.
func FullSelection(head WorkspaceGraph, why ForcedFull) (Selection, error) {
	digest, err := head.Digest()
	if err != nil {
		return Selection{}, fmt.Errorf("workspace graph: %w", err)
	}
	sel := Selection{
		Version:         SelectionVersion,
		Kind:            SelectionFull,
		Full:            &why,
		Workspaces:      []SelectedWorkspace{},
		Removed:         []string{},
		HeadGraphDigest: digest,
		Changed:         []string{},
		Rules:           SelectionRules{}.canonical(),
	}
	for _, w := range head.Canonical().Workspaces {
		sel.Workspaces = append(sel.Workspaces, SelectedWorkspace{
			Path: w.Path, Name: w.Name, Reasons: []SelectionReason{{Kind: ReasonFull}},
		})
	}
	return sel, nil
}

// Only returns the part of g whose workspaces belong to one of ecosystems,
// with edges into the rest dropped. An empty list keeps every workspace.
// Discovery reads every ecosystem it knows; a run uses only the ones
// `workspaces.discover` names.
func (g WorkspaceGraph) Only(ecosystems []string) WorkspaceGraph {
	if len(ecosystems) == 0 {
		return g.Canonical()
	}
	kept := map[string]bool{}
	for _, w := range g.Workspaces {
		if slices.Contains(ecosystems, w.Ecosystem) {
			kept[w.Path] = true
		}
	}
	var out []Workspace
	for _, w := range g.Workspaces {
		if !kept[w.Path] {
			continue
		}
		var deps []string
		for _, d := range w.Deps {
			if kept[d] {
				deps = append(deps, d)
			}
		}
		w.Deps = deps
		out = append(out, w)
	}
	return WorkspaceGraph{Workspaces: out}.Canonical()
}

// WorkspaceSelection is what a per-workspace step runs over: the selection a
// run computed for it and the graph it was computed on.
type WorkspaceSelection struct {
	Selection Selection
	// Graph is the head graph the selection covers, limited to the
	// ecosystems `workspaces.discover` names. It supplies each selected
	// workspace's ecosystem.
	Graph WorkspaceGraph
}

// Targets returns the selected workspaces a step runs for, sorted by path:
// those of the given ecosystems, or all selected ones when the list is empty.
func (s WorkspaceSelection) Targets(ecosystems []string) []Workspace {
	byPath := map[string]Workspace{}
	for _, w := range s.Graph.Workspaces {
		byPath[w.Path] = w
	}
	var out []Workspace
	for _, sw := range s.Selection.Workspaces {
		w, ok := byPath[sw.Path]
		if !ok {
			continue
		}
		if len(ecosystems) > 0 && !slices.Contains(ecosystems, w.Ecosystem) {
			continue
		}
		out = append(out, w)
	}
	slices.SortFunc(out, func(a, b Workspace) int { return strings.Compare(a.Path, b.Path) })
	return out
}

// Describe renders the selection for a person: "affected" or "full" with the
// rule that forced it, and how many of the discovered workspaces it covers.
func (s WorkspaceSelection) Describe() string {
	n, total := len(s.Selection.Workspaces), len(s.Graph.Workspaces)
	if s.Selection.Kind != SelectionFull || s.Selection.Full == nil {
		return fmt.Sprintf("affected: %d of %d workspace(s)", n, total)
	}
	why := string(s.Selection.Full.Rule)
	if p := s.Selection.Full.Path; p != "" {
		why += " " + p
	}
	return fmt.Sprintf("all %d workspace(s); %s", total, why)
}

// Per-workspace step modes, as WorkspaceOutcome.Mode records them.
const (
	WorkspaceModeEach  = "each"
	WorkspaceModeBatch = "batch"
)

// WorkspaceOutcome is what one workspace's part of a per-workspace step did.
type WorkspaceOutcome struct {
	// Workspace is the workspace's path, its identity.
	Workspace string
	Name      string
	// Status is the verdict of the command that ran for it. For a batch: step
	// one command ran for every selected workspace, so Status is that one
	// command's verdict and says nothing about this workspace alone.
	Status StepStatus
	// Mode is WorkspaceModeEach or WorkspaceModeBatch.
	Mode string
}

// FailedWorkspaces returns the workspaces whose own command failed, in the
// step's order. A batch result names none: its one command failing does not
// say which of its workspaces broke.
func (r StepResult) FailedWorkspaces() []string {
	var out []string
	for _, w := range r.Workspaces {
		if w.Mode == WorkspaceModeEach && w.Status == StepFail {
			out = append(out, w.Workspace)
		}
	}
	return out
}

// WorkspaceExecutionNotice says what per-workspace steps do in hook under
// select mode, for every surface that shows the resolved configuration. It
// states what runs where, and what the note records about it.
func WorkspaceExecutionNotice(hook Hook, mode WorkspaceSelectMode) string {
	switch {
	case hook == PrePush && mode == WorkspaceSelectAffected:
		return "per-workspace steps run at pre-push for the workspaces changed since the nearest ancestor with a trusted full-scope note, and their dependents; the signed note records that affected scope, and verifiers refuse an affected-scope note by default. A run is full, and its note becomes such an anchor, when no anchor is found, no signer is available, under --attest-only, when a selection rule forces full, or when a step that keeps its writes runs at or after a per-workspace step"
	case hook == PrePush:
		return "per-workspace steps run for every discovered workspace at pre-push (select: all); each workspace's result is evidence in the note, which records no workspace scope"
	case mode == WorkspaceSelectAffected:
		return "per-workspace steps run for the workspaces the staged change affects (changed ones and their dependents), and for every workspace when a selection rule forces full or a step that keeps its writes runs at or after one; nothing is signed at pre-commit"
	default:
		return "per-workspace steps run for every discovered workspace (select: all); nothing is signed at pre-commit"
	}
}
