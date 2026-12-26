package domain

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// The codes that depend on what one caller asks, not on the note alone. The
// commands ask these in their own ways (--requirements, --against, …).
var askedByTheCaller = []string{RefusedStep, RefusedPolicy, RefusedRepository, RefusedReference, RefusedStale}

// Every shared vector through the path warden's commands use: a note that the
// strict judge refuses for itself, for its signer or for its commit is not a
// proof there either, and one that it accepts is.
func TestDecodeNote_AgreesWithTheVectors(t *testing.T) {
	files, err := filepath.Glob("../../testdata/statement-v2/*.json")
	if err != nil || len(files) < 70 {
		t.Fatalf("vectors: %d %v", len(files), err)
	}
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		var v struct {
			Question StatementQuestion `json:"question"`
			Note     string            `json:"note"`
			Verdict  string            `json:"verdict"`
			Reason   string            `json:"reason"`
		}
		if err := json.Unmarshal(data, &v); err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		q := v.Question
		proof := func() bool {
			rec, err := DecodeNote([]byte(v.Note))
			if err != nil || rec.Statement == nil {
				return false
			}
			if rec.Attests(q.Commit) {
				t.Errorf("%s: attests before the tree is confirmed", f)
			}
			rec.Statement.Confirm(q.Tree, q.Now)
			trusted := rec.SignedByAny(append(slices.Clone(q.Keys), q.KeyFingerprints...)) || slices.ContainsFunc(q.RetiredKeys, func(r StatementRetiredKey) bool {
				return r.Covers && rec.SignedByAny([]string{r.Key})
			})
			return trusted && rec.Attests(q.Commit) && !rec.IsExternal() && rec.FullScope() && len(rec.NotRechecked) == 0
		}
		want := v.Verdict == "accept" || slices.Contains(askedByTheCaller, v.Reason)
		if got := proof(); got != want {
			t.Errorf("%s: a proof for the commands = %v, want %v (%s %s)", filepath.Base(f), got, want, v.Verdict, v.Reason)
		}
	}
}

// A statement signed with an SSH key holds for the commands under that key and
// under no other, and the signature must be made for warden's namespace.
func TestDecodeNote_ReadsAnSSHSignedStatement(t *testing.T) {
	public, sign := sshKeyFixture(t)
	stranger, strangerSign := sshKeyFixture(t)
	q := vectorQuestion()
	for name, tc := range map[string]struct {
		names string
		sign  func([]byte, string) string
		space string
		holds bool
	}{
		"its own key":       {public, sign, sshSigNamespace, true},
		"another key":       {public, strangerSign, sshSigNamespace, false},
		"another namespace": {public, sign, "git", false},
		"an unpinned key":   {stranger, strangerSign, sshSigNamespace, false},
	} {
		st := plainStatement()
		predicate(st)["signer"] = object{"algorithm": "ssh", "publicKey": tc.names}
		payload := toJSON(t, st)
		sig := tc.sign(StatementPAE(StatementPayloadType, payload), tc.space)
		rec, err := DecodeNote(toJSON(t, envelopeOf(payload, object{"sig": sig})))
		if err != nil || rec.Statement == nil {
			t.Fatalf("%s: %+v %v", name, rec, err)
		}
		rec.Statement.Confirm(q.Tree, q.Now)
		if got := rec.Attests(q.Commit) && rec.SignedValidlyByAny([]string{SSHKeyFingerprint(public)}); got != tc.holds {
			t.Errorf("%s: holds = %v, want %v (%s)", name, got, tc.holds, rec.AttestDefect(q.Commit))
		}
	}
}
