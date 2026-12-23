package domain

import (
	"crypto/ed25519"
	"encoding/base64"
	"testing"
	"time"
)

func signedGatePass(t *testing.T, priv ed25519.PrivateKey, p GatePass) GatePass {
	t.Helper()
	p.Signature = ""
	payload, err := p.SigningPayload()
	if err != nil {
		t.Fatal(err)
	}
	p.Signature = base64.StdEncoding.EncodeToString(ed25519.Sign(priv, payload))
	return p
}

// ADR 0016 §1.2 and §2.1: a pass matches only exactly the push it was
// recorded for, by this binary, version and key, within the hour, and only
// with its signature intact.
func TestGatePass_MatchesOnlyExactlyItsPush(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	key := base64.StdEncoding.EncodeToString(pub)
	at := time.Date(2026, 12, 23, 6, 0, 0, 0, time.UTC)
	q := GatePassQuery{Commit: "c1", Tree: "t1", Branch: "main", Remote: "origin", PushURL: "u1", PushBase: "b1", PolicyDigest: "p1"}
	base := GatePass{Purpose: GatePassPurpose, Version: 1, BinaryDigest: "bin", WardenVersion: "v1",
		Commit: "c1", Tree: "t1", Branch: "main", Remote: "origin", PushURL: "u1", PushBase: "b1", PolicyDigest: "p1",
		NoteBlob: "n1", CreatedAt: at, PublicKey: key, Algorithm: AlgorithmEd25519}
	good := signedGatePass(t, priv, base)
	if !good.Matches(q, "bin", "v1", key, AlgorithmEd25519, at.Add(time.Minute)) {
		t.Fatal("the pass must match its own push")
	}
	otherPub, otherPriv, _ := ed25519.GenerateKey(nil)
	otherKey := base64.StdEncoding.EncodeToString(otherPub)
	for name, check := range map[string]func() bool{
		"another commit":   func() bool { q2 := q; q2.Commit = "c2"; return good.Matches(q2, "bin", "v1", key, "", at) },
		"another tree":     func() bool { q2 := q; q2.Tree = "t2"; return good.Matches(q2, "bin", "v1", key, "", at) },
		"another branch":   func() bool { q2 := q; q2.Branch = "dev"; return good.Matches(q2, "bin", "v1", key, "", at) },
		"another remote":   func() bool { q2 := q; q2.Remote = "fork"; return good.Matches(q2, "bin", "v1", key, "", at) },
		"another base":     func() bool { q2 := q; q2.PushBase = "b2"; return good.Matches(q2, "bin", "v1", key, "", at) },
		"another push URL": func() bool { q2 := q; q2.PushURL = "u2"; return good.Matches(q2, "bin", "v1", key, "", at) },
		"no push URL": func() bool {
			p := base
			p.PushURL = ""
			q2 := q
			q2.PushURL = ""
			return signedGatePass(t, priv, p).Matches(q2, "bin", "v1", key, "", at)
		},
		"another policy":   func() bool { q2 := q; q2.PolicyDigest = "p2"; return good.Matches(q2, "bin", "v1", key, "", at) },
		"another binary":   func() bool { return good.Matches(q, "bin2", "v1", key, "", at) },
		"no binary digest": func() bool { return good.Matches(q, "", "v1", key, "", at) },
		"another version":  func() bool { return good.Matches(q, "bin", "v2", key, "", at) },
		"another key":      func() bool { return good.Matches(q, "bin", "v1", otherKey, "", at) },
		"another algorithm": func() bool {
			return good.Matches(q, "bin", "v1", key, AlgorithmSSH, at)
		},
		"older than an hour": func() bool { return good.Matches(q, "bin", "v1", key, "", at.Add(GatePassTTL+time.Second)) },
		"from the future":    func() bool { return good.Matches(q, "bin", "v1", key, "", at.Add(-time.Second)) },
		"an altered field": func() bool {
			p := good
			p.PushBase = "b2"
			q2 := q
			q2.PushBase = "b2"
			return p.Matches(q2, "bin", "v1", key, "", at)
		},
		"signed by another key": func() bool {
			p := signedGatePass(t, otherPriv, base)
			return p.Matches(q, "bin", "v1", key, "", at)
		},
		"unsigned": func() bool { p := good; p.Signature = ""; return p.Matches(q, "bin", "v1", key, "", at) },
		"another purpose": func() bool {
			p := base
			p.Purpose = PredictionPurpose
			return signedGatePass(t, priv, p).Matches(q, "bin", "v1", key, "", at)
		},
		"no note blob": func() bool {
			p := base
			p.NoteBlob = ""
			return signedGatePass(t, priv, p).Matches(q, "bin", "v1", key, "", at)
		},
	} {
		if check() {
			t.Errorf("%s: matched", name)
		}
	}
}
