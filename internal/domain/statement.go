package domain

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"slices"
	"time"
)

// The envelope and types of a note in format 2 (ADR 0023,
// docs/note-format-v2.md).
const (
	StatementPayloadType = "application/vnd.in-toto+json"
	StatementType        = "https://in-toto.io/Statement/v1"
	ProvenanceV2         = "https://warden.klarlabs.de/provenance/v2"
)

// StatementPAE is DSSE's pre-authentication encoding: the bytes a signature of
// an envelope covers.
func StatementPAE(payloadType string, payload []byte) []byte {
	return fmt.Appendf(nil, "DSSEv1 %d %s %d %s", len(payloadType), payloadType, len(payload), payload)
}

// Provenance is the predicate of a format 2 note. The schema in
// schema/provenance-v2.schema.json defines it; this type only reads it.
type Provenance struct {
	Kind       string               `json:"kind"`
	Tree       string               `json:"tree"`
	Scope      ProvenanceScope      `json:"scope"`
	Steps      []ProvenanceStep     `json:"steps"`
	Policy     ProvenancePolicy     `json:"policy"`
	Reference  *ProvenanceReference `json:"reference,omitempty"`
	Runner     ProvenanceRunner     `json:"runner"`
	Repository string               `json:"repository,omitempty"`
	PushBase   string               `json:"pushBase,omitempty"`
	DiffBase   string               `json:"diffBase,omitempty"`
	RunID      string               `json:"runId"`
	StartedAt  time.Time            `json:"startedAt"`
	FinishedAt time.Time            `json:"finishedAt"`
	Signer     ProvenanceSigner     `json:"signer"`
	External   json.RawMessage      `json:"external,omitempty"`
	Reattested json.RawMessage      `json:"reattested,omitempty"`
	Details    json.RawMessage      `json:"details,omitempty"`
}

// ProvenanceScope says whether everything was checked.
type ProvenanceScope struct {
	Kind       string   `json:"kind"`
	Workspaces []string `json:"workspaces,omitempty"`
}

// ProvenanceStep is one step of the run: its verdict and, apart from it, what
// was observed.
type ProvenanceStep struct {
	Name         StepName    `json:"name"`
	Result       string      `json:"result"`
	Outcome      StepOutcome `json:"outcome"`
	CommitScoped bool        `json:"commitScoped"`
	NotRechecked bool        `json:"notRechecked,omitempty"`
}

// ProvenancePolicy names the resolved policy by digest.
type ProvenancePolicy struct {
	Digest  string      `json:"digest"`
	Branch  string      `json:"branch,omitempty"`
	Profile *ProfileRef `json:"profile,omitempty"`
}

// ProvenanceReference is warden's comparison with a target branch's policy.
type ProvenanceReference struct {
	Ref           string     `json:"ref"`
	Commit        string     `json:"commit"`
	RequiredSteps []StepName `json:"requiredSteps"`
	MissingSteps  []StepName `json:"missingSteps"`
}

// ProvenanceRunner is the machine the steps ran on, as far as warden saw it.
// A tool has no path: a path can contain a user name.
type ProvenanceRunner struct {
	Platform       string           `json:"platform"`
	WardenVersion  string           `json:"wardenVersion"`
	Tools          []ProvenanceTool `json:"tools"`
	Name           string           `json:"name,omitempty"`
	OperatorConfig string           `json:"operatorConfig,omitempty"`
}

// ProvenanceTool is a program a step's command starts; without a digest it was
// not found.
type ProvenanceTool struct {
	Name   string `json:"name"`
	Digest string `json:"digest,omitempty"`
}

// ProvenanceSigner is the key the note says it was signed with.
type ProvenanceSigner struct {
	Algorithm string `json:"algorithm"`
	PublicKey string `json:"publicKey"`
}

// StatementRefusal is why a format 2 note is not accepted. The code is part of
// the shared test vectors and does not change; the text is for people.
type StatementRefusal struct{ Code, Why string }

func (r *StatementRefusal) Error() string { return r.Code + ": " + r.Why }

// The codes of StatementRefusal, in the order the checks are made.
const (
	RefusedEnvelope      = "envelope"
	RefusedPayloadType   = "payload-type"
	RefusedUnsigned      = "unsigned"
	RefusedSigner        = "signer"
	RefusedRetired       = "retired-signer"
	RefusedPredicateType = "predicate-type"
	RefusedSchema        = "schema"
	RefusedCommit        = "commit"
	RefusedTree          = "tree"
	RefusedKind          = "kind"
	RefusedScope         = "scope"
	RefusedNotRechecked  = "not-rechecked"
	RefusedStep          = "required-step"
	RefusedPolicy        = "policy"
	RefusedReference     = "reference"
	RefusedStale         = "too-old"
	RefusedFuture        = "future"
)

// StatementQuestion is what a verifier asks of a format 2 note, and what it
// found out by itself: nothing in it comes from the note.
type StatementQuestion struct {
	// Commit is the full id in question, Tree its tree as git reports it.
	Commit string `json:"commit"`
	Tree   string `json:"tree"`
	// Keys are the pinned ed25519 public keys, in base64.
	Keys []string `json:"keys"`
	// RetiredKeys count only where Covers is true.
	RetiredKeys []StatementRetiredKey `json:"retiredKeys,omitempty"`
	// Now and MaxAgeSeconds bound the run's end; zero means no bound on age.
	Now           time.Time `json:"now"`
	MaxAgeSeconds int64     `json:"maxAgeSeconds,omitempty"`
	// RequiredSteps must have run: executed, cached or predicted.
	RequiredSteps []StepName `json:"requiredSteps,omitempty"`
	// PolicyDigest, when set, must be the note's.
	PolicyDigest string `json:"policyDigest,omitempty"`
	// ReferenceCommit, when set, is the target branch's tip: the note must
	// have been compared with it and miss no step.
	ReferenceCommit string `json:"referenceCommit,omitempty"`
}

// StatementRetiredKey is a retired signer and whether git says that Commit is
// the last commit it may vouch for, or an ancestor of it.
type StatementRetiredKey struct {
	Key    string `json:"key"`
	Covers bool   `json:"covers"`
}

// StatementClockSkew is how far a run may end after the verifier's clock.
const StatementClockSkew = 5 * time.Minute

// JudgeStatement reads a format 2 note and answers q. The signature is checked
// before anything in the payload is read. A nil error means accepted.
func JudgeStatement(note []byte, q StatementQuestion) (*Provenance, error) {
	payload, err := openEnvelope(note, q)
	if err != nil {
		return nil, err
	}
	p, commit, err := readStatement(payload)
	if err != nil {
		return nil, err
	}
	if err := judgeProvenance(p, commit, q); err != nil {
		return nil, err
	}
	return p, nil
}

func refused(code, why string, args ...any) error {
	return &StatementRefusal{Code: code, Why: fmt.Sprintf(why, args...)}
}

// openEnvelope returns the payload once a key the caller pinned has signed it.
func openEnvelope(note []byte, q StatementQuestion) ([]byte, error) {
	v, err := strictJSON(note)
	if err != nil {
		return nil, refused(RefusedEnvelope, "%v", err)
	}
	env, ok := v.(map[string]any)
	if !ok {
		return nil, refused(RefusedEnvelope, "the note is not an object")
	}
	payloadType, _ := env["payloadType"].(string)
	encoded, isText := env["payload"].(string)
	sigs, isList := env["signatures"].([]any)
	if !isText || !isList || len(env) != 3 {
		return nil, refused(RefusedEnvelope, "the note is not a DSSE envelope of payloadType, payload and signatures")
	}
	if payloadType != StatementPayloadType {
		return nil, refused(RefusedPayloadType, "payloadType is not %s", StatementPayloadType)
	}
	payload, err := base64.StdEncoding.Strict().DecodeString(encoded)
	if err != nil {
		return nil, refused(RefusedEnvelope, "the payload is not base64")
	}
	if len(sigs) == 0 {
		return nil, refused(RefusedUnsigned, "the envelope has no signature")
	}
	message := StatementPAE(payloadType, payload)
	signedBy := func(key string) bool {
		for _, s := range sigs {
			// keyid is only a hint: the key itself decides.
			entry, _ := s.(map[string]any)
			sig, _ := entry["sig"].(string)
			if sig != "" && verifyEd25519Signature(key, sig, message) {
				return true
			}
		}
		return false
	}
	if slices.ContainsFunc(q.Keys, signedBy) {
		return payload, nil
	}
	retired := false
	for _, r := range q.RetiredKeys {
		if signedBy(r.Key) {
			if r.Covers {
				return payload, nil
			}
			retired = true
		}
	}
	if retired {
		return nil, refused(RefusedRetired, "signed by a retired key, after the last commit it may vouch for")
	}
	return nil, refused(RefusedSigner, "no signature of a pinned key holds")
}

func readStatement(payload []byte) (*Provenance, string, error) {
	v, err := strictJSON(payload)
	if err != nil {
		return nil, "", refused(RefusedSchema, "%v", err)
	}
	if st, ok := v.(map[string]any); ok && st["predicateType"] != ProvenanceV2 {
		return nil, "", refused(RefusedPredicateType, "predicateType is not %s", ProvenanceV2)
	}
	schema, err := strictJSON(provenanceV2Schema)
	if err != nil {
		return nil, "", fmt.Errorf("read the schema: %w", err)
	}
	root, _ := schema.(map[string]any)
	if err := checkSchema(root, root, v, "statement"); err != nil {
		return nil, "", refused(RefusedSchema, "%v", err)
	}
	var st struct {
		Subject []struct {
			Digest struct {
				GitCommit string `json:"gitCommit"`
			} `json:"digest"`
		} `json:"subject"`
		Predicate Provenance `json:"predicate"`
	}
	if err := json.Unmarshal(payload, &st); err != nil {
		return nil, "", refused(RefusedSchema, "%v", err)
	}
	return &st.Predicate, st.Subject[0].Digest.GitCommit, nil
}

func judgeProvenance(p *Provenance, commit string, q StatementQuestion) error {
	switch {
	case q.Commit == "" || commit != q.Commit:
		return refused(RefusedCommit, "the note is for commit %s", commit)
	case q.Tree == "" || p.Tree != q.Tree:
		return refused(RefusedTree, "the note names tree %s, which is not the commit's", p.Tree)
	case p.Kind != "gate":
		return refused(RefusedKind, "%s: warden did not run these steps on this commit", p.Kind)
	case p.Scope.Kind != "full":
		return refused(RefusedScope, "only some workspaces were checked")
	case slices.ContainsFunc(p.Steps, func(s ProvenanceStep) bool { return s.NotRechecked }):
		return refused(RefusedNotRechecked, "a step never ran on this commit")
	}
	for _, name := range q.RequiredSteps {
		ran := func(s ProvenanceStep) bool { return s.Name == name && s.Outcome != StepSkipped }
		if !slices.ContainsFunc(p.Steps, ran) {
			return refused(RefusedStep, "required step %s did not run", name)
		}
	}
	if q.PolicyDigest != "" && p.Policy.Digest != q.PolicyDigest {
		return refused(RefusedPolicy, "the note has another policy digest")
	}
	if q.ReferenceCommit != "" {
		switch r := p.Reference; {
		case r == nil:
			return refused(RefusedReference, "the note has no comparison with the target branch")
		case r.Commit != q.ReferenceCommit:
			return refused(RefusedReference, "the comparison is with %s, not with the branch's tip", r.Commit)
		case len(r.MissingSteps) > 0:
			return refused(RefusedReference, "step %s of the target branch did not run", r.MissingSteps[0])
		}
	}
	if p.FinishedAt.Before(p.StartedAt) {
		return refused(RefusedSchema, "the run ended before it started")
	}
	if p.FinishedAt.After(q.Now.Add(StatementClockSkew)) {
		return refused(RefusedFuture, "the run ended at %s, in the future", p.FinishedAt)
	}
	if q.MaxAgeSeconds > 0 && q.Now.Sub(p.FinishedAt) > time.Duration(q.MaxAgeSeconds)*time.Second {
		return refused(RefusedStale, "the run ended at %s", p.FinishedAt)
	}
	return nil
}
