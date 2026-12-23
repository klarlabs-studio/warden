package domain

import (
	"encoding/json"
	"time"
)

// GatePass is local evidence that this machine's pre-push gate passed for
// one commit, under one policy, from one push base, and that the note it
// wrote is the one named (#526). It lets a second push of the same commit,
// after the transport failed, go through without running the steps again.
//
// It is never an attestation: the signed note is, and it is not rewritten
// on reuse. The purpose discriminator keeps the signature from being read
// as a RunRecord's, as for Prediction.
type GatePass struct {
	Purpose       string `json:"purpose"`
	Version       int    `json:"version"`
	BinaryDigest  string `json:"binary_digest"`
	WardenVersion string `json:"warden_version"`
	Commit        string `json:"commit"`
	Tree          string `json:"tree"`
	Branch        string `json:"branch"`
	Remote        string `json:"remote"`
	// PushURL is a digest of every URL git pushes to for Remote, as git
	// resolves them (pushurl, insteadOf). The remote's name alone is not the
	// destination: the per-user key is the same in every clone, and a
	// remote's URL can be changed. Only a digest, as a URL can hold
	// credentials.
	PushURL string `json:"push_url_digest"`
	// PushBase is the remote branch's value the gate measured from (its
	// span start, the record's CoversFrom). A remote that moved since is
	// another push: the gate runs again.
	PushBase string `json:"push_base"`
	// PolicyDigest is DigestJSON of the resolved policy the gate ran:
	// steps, commands, matched rules. Another policy runs again.
	PolicyDigest string `json:"policy_digest"`
	// NoteBlob is the id of the note the gate wrote. Reuse requires the
	// commit's note to still be exactly this blob.
	NoteBlob  string    `json:"note_blob"`
	CreatedAt time.Time `json:"created_at"`
	PublicKey string    `json:"public_key"`
	Algorithm string    `json:"algorithm"`
	Signature string    `json:"signature,omitempty"`
}

// GatePassPurpose names a GatePass's signature, distinct from a RunRecord's
// and a Prediction's.
const GatePassPurpose = "warden-gate-pass"

// GatePassTTL bounds reuse to the retry after a failed transport, not a
// later push: long enough for "git push again", short enough that a stale
// pass is not carried into another working session.
const GatePassTTL = time.Hour

// SigningPayload is the pass without its signature.
func (p GatePass) SigningPayload() ([]byte, error) { p.Signature = ""; return json.Marshal(p) }

// VerifySignature reports whether the pass is signed by its PublicKey.
func (p GatePass) VerifySignature() bool {
	payload, err := p.SigningPayload()
	if err != nil {
		return false
	}
	return verifyBy(p.Algorithm, p.PublicKey, p.Signature, payload)
}

// GatePassQuery is what a pre-push run asks a stored pass to match exactly
// (ADR 0016 §1.2).
type GatePassQuery struct {
	Commit, Tree, Branch, Remote, PushURL, PushBase, PolicyDigest string
}

// Matches reports whether p is a pass for exactly q, signed by publicKey
// under algorithm, recorded by this binary and version, and at most
// GatePassTTL old at now. Every field is compared; nothing is inferred.
func (p GatePass) Matches(q GatePassQuery, binary, version, publicKey, algorithm string, now time.Time) bool {
	age := now.Sub(p.CreatedAt)
	return p.Purpose == GatePassPurpose && p.Version == 1 &&
		binary != "" && p.BinaryDigest == binary && p.WardenVersion == version &&
		p.Commit == q.Commit && p.Tree == q.Tree && p.Branch == q.Branch && p.Remote == q.Remote &&
		p.PushURL != "" && p.PushURL == q.PushURL &&
		p.PushBase == q.PushBase && p.PolicyDigest == q.PolicyDigest && p.NoteBlob != "" &&
		p.PublicKey == publicKey && p.Algorithm == algorithm &&
		age >= 0 && age <= GatePassTTL && p.VerifySignature()
}
