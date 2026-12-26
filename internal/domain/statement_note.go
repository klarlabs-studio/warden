package domain

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"
)

// StatementNote is what a record decoded from a format 2 note keeps of it: the
// signed bytes themselves. The signature is checked over these, never over the
// record's fields, and the record attests nothing until git has confirmed the
// tree (Confirm).
type StatementNote struct {
	// Provenance is the predicate, nil when the note was refused.
	Provenance *Provenance

	commit    string // the subject
	message   []byte // what the signatures cover
	sigs      []string
	refusal   error
	confirmed bool
}

// Refusal is why the note proves nothing, whoever signed it, or nil.
func (n *StatementNote) Refusal() error {
	if n.refusal == nil && !n.confirmed {
		return refused(RefusedTree, "its tree was not compared with the commit's")
	}
	return n.refusal
}

// Confirm compares the note with the tree git has for the commit it names (""
// when git has none) and with the clock. Whoever reads a note from a repository
// calls it.
func (n *StatementNote) Confirm(tree string, now time.Time) {
	if n.refusal != nil {
		return
	}
	n.confirmed = true
	switch p := n.Provenance; {
	case tree == "":
		n.refusal = refused(RefusedTree, "commit %s is not in this repository, so nothing but the note names its tree", n.commit)
	case p.Tree != tree:
		n.refusal = refused(RefusedTree, "the note names tree %s, which is not the commit's", p.Tree)
	case p.FinishedAt.After(now.Add(StatementClockSkew)):
		n.refusal = refused(RefusedFuture, "the run ended at %s, in the future", p.FinishedAt.Format(time.RFC3339))
	}
}

// ConfirmOriginal refuses a re-attested note whose original, confirmed by
// itself, is refused.
func (n *StatementNote) ConfirmOriginal(original *StatementNote) {
	if err := original.Refusal(); n.refusal == nil && err != nil {
		n.refusal = refused(RefusedTree, "the original: %v", err)
	}
}

// signedBy reports whether one of the envelope's signatures is by key.
func (n *StatementNote) signedBy(algorithm, key string) bool {
	for _, sig := range n.sigs {
		if verifyBy(algorithm, key, sig, n.message) {
			return true
		}
	}
	return false
}

// decodeStatement reads a note that is an envelope. It returns the record that
// warden's commands judge; a note that breaks a rule of the format gives a
// record that says why and attests nothing. An envelope of another type or
// another version is one that a later warden wrote.
func decodeStatement(note []byte) *RunRecord {
	n := &StatementNote{}
	reject := func(err error) *RunRecord {
		n.refusal = err
		return &RunRecord{Statement: n}
	}
	env, err := parseEnvelope(note)
	if err != nil {
		if refusalCode(err) == RefusedPayloadType {
			return &RunRecord{NewerFormat: true}
		}
		return reject(err)
	}
	p, commit, err := readStatement(env.payload)
	if err != nil {
		if refusalCode(err) == RefusedPredicateType {
			return &RunRecord{NewerFormat: true}
		}
		return reject(err)
	}
	if p.FinishedAt.Before(p.StartedAt) {
		return reject(refused(RefusedSchema, "the run ended before it started"))
	}
	n.Provenance, n.commit, n.sigs = p, commit, env.sigs
	n.message = StatementPAE(StatementPayloadType, env.payload)
	rec := recordOf(n)
	if p.Kind == "reattested" {
		n.refusal = carryOriginal(rec, p)
	}
	return rec
}

// carryOriginal completes the record of a re-attested note from the original it
// carries, and says why the two do not belong together. Whether the original's
// signer is trusted, and whether the steps that ran again are all that had to,
// is for the verifier (Service.recheckObstacles, carriedOriginalHolds).
func carryOriginal(rec *RunRecord, p *Provenance) error {
	var carried struct {
		From     string          `json:"from"`
		Original json.RawMessage `json:"original"`
	}
	if err := json.Unmarshal(p.Reattested, &carried); err != nil {
		return refused(RefusedSchema, "reattested: %v", err)
	}
	orig := decodeStatement(carried.Original)
	switch {
	case orig.NewerFormat:
		return refused(RefusedSchema, "the original is not a statement of this version")
	case orig.Statement.refusal != nil:
		return refused(RefusedSchema, "the original: %v", orig.Statement.refusal)
	}
	o := orig.Statement.Provenance
	here, there := p.fingerprint(), o.fingerprint()
	switch mm := there.Mismatches(here); {
	case o.Kind != "gate":
		// One level only: an original that is itself carried proves nothing.
		return refused(RefusedKind, "the original is not a gate of its own commit but %s", o.Kind)
	case orig.CommitSHA != carried.From:
		return refused(RefusedCommit, "the original is for commit %s, not for %s", orig.CommitSHA, carried.From)
	case o.Tree != p.Tree:
		return refused(RefusedTree, "the original is for tree %s", o.Tree)
	case here.OperatorConfig == "" || there.OperatorConfig == "":
		return refused(RefusedSchema, "a re-attested note and its original name the runner's operatorConfig")
	case len(mm) > 0:
		return refused(RefusedPolicy, "the original was made under another %s", strings.Join(mm, ", "))
	}
	scope := &TreeScope{Version: TreeScopeVersion, Tree: o.Tree, Fingerprint: there}
	for _, s := range o.Steps {
		if s.CommitScoped {
			scope.CommitScoped = append(scope.CommitScoped, s.Name)
		}
	}
	orig.TreeScope = scope
	rec.ReattestedFrom, rec.CarriedOriginal = carried.From, orig
	if len(p.Steps) == 0 {
		// Nothing ran again: the note only points to the original, and says
		// nothing of its own that a reader could take for more.
		rec.StepsRun, rec.StepOutcomes, rec.Evidence = orig.StepsRun, orig.StepOutcomes, orig.Evidence
		rec.Profile, rec.CoversFrom = orig.Profile, ""
		return nil
	}
	rec.Rechecked, rec.RecheckBase, rec.RecheckScope = slices.Clone(rec.StepsRun), p.DiffBase, &here
	return nil
}

// fingerprint is what a step's result depends on besides the tree, as far as
// the note says it.
func (p *Provenance) fingerprint() Fingerprint {
	f := Fingerprint{
		WardenVersion: p.Runner.Tool.Name + " " + p.Runner.Tool.Version, Policy: p.Policy.Digest,
		Platform: p.Runner.Platform, Runner: p.Runner.Name, OperatorConfig: p.Runner.OperatorConfig,
	}
	for _, t := range p.Runner.Programs {
		f.Tools = append(f.Tools, ToolProbe{Name: t.Name, Digest: t.Digest})
	}
	return f
}

// recordOf is the record of a statement: what the note says in the fields the
// commands read. What format 2 does not say stays empty, which every command
// reads as not recorded.
func recordOf(n *StatementNote) *RunRecord {
	p := n.Provenance
	rec := &RunRecord{
		Statement:    n,
		RunID:        p.RunID,
		Timestamp:    p.FinishedAt.UTC().Format(time.RFC3339),
		CommitSHA:    n.commit,
		CoversFrom:   p.PushBase,
		Profile:      p.Policy.Profile,
		PublicKey:    p.Signer.PublicKey,
		StepsRun:     []StepName{},
		StepOutcomes: map[StepName]StepObservation{},
	}
	if p.Runner.Tool.Name == "warden" {
		rec.WardenVersion = p.Runner.Tool.Version
	}
	if p.Signer.Algorithm == AlgorithmSSH {
		rec.Algorithm = AlgorithmSSH
	}
	// The signature that holds, or the first: a record with none is unsigned,
	// and one whose signature does not hold must not read as unsigned.
	rec.Signature = n.sigs[0]
	for _, sig := range n.sigs {
		if verifyBy(rec.Algorithm, rec.PublicKey, sig, n.message) {
			rec.Signature = sig
			break
		}
	}
	for _, s := range p.Steps {
		outcome, kind := s.Outcome, "pass"
		if s.Result != "pass" {
			// An advisory step may have failed, whatever else was observed.
			outcome, kind = StepAdvisory, string(StepAdvisory)
		}
		rec.StepsRun = append(rec.StepsRun, s.Name)
		rec.StepOutcomes[s.Name] = StepObservation{Outcome: outcome}
		rec.Evidence = append(rec.Evidence, EvidenceEntry{Kind: string(s.Name) + "." + kind, Source: string(s.Name)})
		if s.NotRechecked {
			rec.NotRechecked = append(rec.NotRechecked, s.Name)
		}
	}
	if p.Scope.Kind != "full" {
		// Version 0 is never read as full.
		rec.Scope = &RunScope{Kind: SelectionAffected, HeadTree: p.Tree}
		for _, w := range p.Scope.Workspaces {
			rec.Scope.Selected = append(rec.Scope.Selected, SelectedWorkspace{Path: w})
		}
	}
	if p.Kind == "external" {
		ext := ExternalRunRef{Commit: n.commit}
		// The schema has checked the shape; the names differ from format 1.
		var from struct {
			Provider, RunID, Repository, URL string
		}
		if err := json.Unmarshal(p.External, &from); err != nil {
			n.refusal = refused(RefusedSchema, "external: %v", err)
		}
		ext.Provider, ext.RunID, ext.Repository, ext.URL = from.Provider, from.RunID, from.Repository, from.URL
		for _, s := range rec.StepsRun {
			ext.Checks = append(ext.Checks, string(s))
		}
		rec.ExternalRun = &ext
	}
	return rec
}

func refusalCode(err error) string {
	if r, ok := err.(*StatementRefusal); ok {
		return r.Code
	}
	return ""
}

// DefectStatement begins the defect of a format 2 note that breaks a rule of
// the format; the rule follows in brackets.
const DefectStatement = "this note is not a valid statement"

// statementDefect is AttestDefect for a format 2 note.
func (r RunRecord) statementDefect(sha string) string {
	if err := r.Statement.Refusal(); err != nil {
		return fmt.Sprintf(DefectStatement+" (%v)", err)
	}
	switch {
	case !r.VerifySignature():
		// Unlike format 1, a statement is nothing without its signature.
		return DefectSignatureInvalid
	case !r.BindsTo(sha):
		return DefectUnbound
	}
	return ""
}
