package domain

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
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

// ProvenanceReference names the steps a target branch's policy needs to have
// run for this change. Whether they did is for the reader to judge from Steps.
type ProvenanceReference struct {
	Ref           string     `json:"ref"`
	Commit        string     `json:"commit"`
	RequiredSteps []StepName `json:"requiredSteps"`
}

// ProvenanceRunner is the machine the steps ran on, as far as the tool that
// signed saw it. A program has no path: a path can contain a user name.
type ProvenanceRunner struct {
	Platform       string              `json:"platform"`
	Tool           ProvenanceTool      `json:"tool"`
	Programs       []ProvenanceProgram `json:"programs"`
	Name           string              `json:"name,omitempty"`
	OperatorConfig string              `json:"operatorConfig,omitempty"`
}

// ProvenanceTool is the tool that ran the steps and signed. It need not be
// warden.
type ProvenanceTool struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

// ProvenanceProgram is a program a step's command starts; without a digest it
// was not found.
type ProvenanceProgram struct {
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
	RefusedRepository    = "repository"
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
	// KeyFingerprints are pinned keys by fingerprint: the first 8 bytes of the
	// SHA-256 of the raw public key, in hex.
	KeyFingerprints []string `json:"keyFingerprints,omitempty"`
	// RetiredKeys count only where Covers is true.
	RetiredKeys []StatementRetiredKey `json:"retiredKeys,omitempty"`
	// Now and MaxAgeSeconds bound the run's end; zero means no bound on age.
	Now           time.Time `json:"now"`
	MaxAgeSeconds int64     `json:"maxAgeSeconds,omitempty"`
	// RequiredSteps must have passed (an advisory step did not) and not been
	// skipped. A cached or predicted pass satisfies them.
	RequiredSteps []StepName `json:"requiredSteps,omitempty"`
	// ExecutedOnly narrows RequiredSteps to steps that were executed in this
	// very run: neither cached nor predicted.
	ExecutedOnly bool `json:"executedOnly,omitempty"`
	// PolicyDigest, when set, must be the note's.
	PolicyDigest string `json:"policyDigest,omitempty"`
	// Repository, when set, must be the note's, character for character.
	Repository string `json:"repository,omitempty"`
	// ReferenceCommit, when set, is the target branch's tip: the note must
	// name the steps that commit's policy requires, and satisfy each.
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
// before anything in the payload is read, except signer.publicKey when the
// caller pinned a fingerprint. A nil error means accepted.
func JudgeStatement(note []byte, q StatementQuestion) (*Provenance, error) {
	payload, signers, err := openEnvelope(note, q)
	if err != nil {
		return nil, err
	}
	p, commit, err := readStatement(payload)
	if err != nil {
		return nil, err
	}
	if p.Signer.Algorithm == "ed25519" && !slices.Contains(signers, p.Signer.PublicKey) {
		return nil, refused(RefusedSigner, "the signature is not by the key that signer names")
	}
	if err := judgeProvenance(p, commit, q); err != nil {
		return nil, err
	}
	return p, nil
}

func refused(code, why string, args ...any) error {
	return &StatementRefusal{Code: code, Why: fmt.Sprintf(why, args...)}
}

// openEnvelope returns the payload once a key the caller pinned has signed it,
// and the pinned keys that did.
func openEnvelope(note []byte, q StatementQuestion) (payload []byte, signers []string, err error) {
	env, err := parseEnvelope(note)
	if err != nil {
		return nil, nil, err
	}
	message := StatementPAE(StatementPayloadType, env.payload)
	signedBy := func(key string) bool {
		return slices.ContainsFunc(env.sigs, func(sig string) bool { return verifyEd25519Signature(key, sig, message) })
	}
	keys := q.Keys
	if named := namedSigner(env.payload); slices.Contains(q.KeyFingerprints, KeyFingerprint(named)) && named != "" {
		keys = append(slices.Clone(keys), named)
	}
	retired := false
	for _, r := range q.RetiredKeys {
		if r.Covers {
			keys = append(slices.Clone(keys), r.Key)
		} else if signedBy(r.Key) {
			retired = true
		}
	}
	for _, key := range keys {
		if signedBy(key) {
			signers = append(signers, key)
		}
	}
	switch {
	case len(signers) > 0:
		return env.payload, signers, nil
	case retired:
		return nil, nil, refused(RefusedRetired, "signed by a retired key, after the last commit it may vouch for")
	}
	return nil, nil, refused(RefusedSigner, "no signature of a pinned key holds")
}

// namedSigner is signer.publicKey of a payload nobody has verified yet, or "".
// It says only which key to try: the caller has pinned its fingerprint, and the
// signature must still hold.
func namedSigner(payload []byte) string {
	v, err := strictJSON(payload)
	if err != nil {
		return ""
	}
	st, _ := v.(map[string]any)
	predicate, _ := st["predicate"].(map[string]any)
	signer, _ := predicate["signer"].(map[string]any)
	key, _ := signer["publicKey"].(string)
	return key
}

// envelope is a DSSE envelope of the statement's type with at least one
// signature. keyid is left out: it is only a hint, and the key itself decides.
type envelope struct {
	payload []byte
	sigs    []string
}

// parseEnvelope reads an envelope and checks its form, not its signatures.
func parseEnvelope(note []byte) (envelope, error) {
	none := envelope{}
	if len(note) > MaxStatementSize {
		return none, refused(RefusedEnvelope, "the note is larger than %d bytes", MaxStatementSize)
	}
	v, err := strictJSON(note)
	if err != nil {
		return none, refused(RefusedEnvelope, "%v", err)
	}
	env, ok := v.(map[string]any)
	if !ok {
		return none, refused(RefusedEnvelope, "the note is not an object")
	}
	payloadType, _ := env["payloadType"].(string)
	encoded, isText := env["payload"].(string)
	entries, isList := env["signatures"].([]any)
	if !isText || !isList || len(env) != 3 {
		return none, refused(RefusedEnvelope, "the note is not a DSSE envelope of payloadType, payload and signatures")
	}
	if payloadType != StatementPayloadType {
		return none, refused(RefusedPayloadType, "payloadType is not %s", StatementPayloadType)
	}
	payload, ok := strictBase64(encoded)
	if !ok {
		return none, refused(RefusedEnvelope, "the payload is not standard base64 with padding and without line breaks")
	}
	if len(entries) == 0 {
		return none, refused(RefusedUnsigned, "the envelope has no signature")
	}
	out := envelope{payload: payload}
	for _, entry := range entries {
		if !wellFormedSignature(entry) {
			return none, refused(RefusedEnvelope, "a signature entry is not sig, in standard base64, and an optional keyid")
		}
		fields, _ := entry.(map[string]any)
		sig, _ := fields["sig"].(string)
		out.sigs = append(out.sigs, sig)
	}
	return out, nil
}

// strictBase64 decodes the standard alphabet with padding and nothing else.
// Go's decoder skips line breaks, which other decoders refuse.
func strictBase64(s string) ([]byte, bool) {
	if strings.ContainsAny(s, "\r\n") {
		return nil, false
	}
	b, err := base64.StdEncoding.Strict().DecodeString(s)
	return b, err == nil
}

func wellFormedSignature(entry any) bool {
	fields, ok := entry.(map[string]any)
	if !ok {
		return false
	}
	for name, v := range fields {
		text, isText := v.(string)
		if !isText || name != "sig" && name != "keyid" {
			return false
		}
		if _, ok := strictBase64(text); name == "sig" && !ok {
			return false
		}
	}
	sig, _ := fields["sig"].(string)
	return sig != ""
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
	names := map[StepName]bool{}
	for _, s := range st.Predicate.Steps {
		if names[s.Name] {
			return nil, "", refused(RefusedSchema, "step %s appears twice", s.Name)
		}
		names[s.Name] = true
	}
	return &st.Predicate, st.Subject[0].Digest.GitCommit, nil
}

// satisfies reports whether the step called name passed and was not skipped.
// An advisory step may have failed, so it satisfies nothing. A cached or
// predicted pass counts unless executedOnly.
func (p *Provenance) satisfies(name StepName, executedOnly bool) bool {
	return slices.ContainsFunc(p.Steps, func(s ProvenanceStep) bool {
		return s.Name == name && s.Result == "pass" && s.Outcome != StepSkipped &&
			(!executedOnly || s.Outcome == StepExecuted)
	})
}

func judgeProvenance(p *Provenance, commit string, q StatementQuestion) error {
	switch {
	case p.Signer.Algorithm != "ed25519":
		return refused(RefusedSigner, "%s signatures are not supported here", p.Signer.Algorithm)
	case q.Commit == "" || commit != q.Commit:
		return refused(RefusedCommit, "the note is for commit %s", commit)
	case q.Tree == "" || p.Tree != q.Tree:
		return refused(RefusedTree, "the note names tree %s, which is not the commit's", p.Tree)
	case p.Kind != "gate":
		return refused(RefusedKind, "%s: the signer did not run these steps on this commit", p.Kind)
	case p.Scope.Kind != "full":
		return refused(RefusedScope, "only some workspaces were checked")
	case slices.ContainsFunc(p.Steps, func(s ProvenanceStep) bool { return s.NotRechecked }):
		return refused(RefusedNotRechecked, "a step never ran on this commit")
	}
	for _, name := range q.RequiredSteps {
		if !p.satisfies(name, q.ExecutedOnly) {
			return refused(RefusedStep, "required step %s has no pass that counts", name)
		}
	}
	if q.PolicyDigest != "" && p.Policy.Digest != q.PolicyDigest {
		return refused(RefusedPolicy, "the note has another policy digest")
	}
	if q.Repository != "" && p.Repository != q.Repository {
		return refused(RefusedRepository, "the note is for repository %q", p.Repository)
	}
	if q.ReferenceCommit != "" {
		switch r := p.Reference; {
		case r == nil:
			return refused(RefusedReference, "the note does not say what the target branch requires")
		case r.Commit != q.ReferenceCommit:
			return refused(RefusedReference, "the requirements are those of %s, not of the branch's tip", r.Commit)
		default:
			for _, name := range r.RequiredSteps {
				if !p.satisfies(name, false) {
					return refused(RefusedReference, "step %s, which the target branch requires, has no pass that counts", name)
				}
			}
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
