package domain

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// The shared test vectors: testdata/statement-v2 holds a file per case, for
// every tool that reads these notes. They are made here, from fixed keys, and
// `go test ./internal/domain -run StatementVectors -update` writes them.
var updateVectors = flag.Bool("update", false, "write testdata/statement-v2")

const vectorDir = "../../testdata/statement-v2"

type statementVector struct {
	Description string            `json:"description"`
	Question    StatementQuestion `json:"question"`
	// Note is the note's text, byte for byte.
	Note    string `json:"note"`
	Verdict string `json:"verdict"`
	Reason  string `json:"reason,omitempty"`
}

// vectorKey is a key for these tests only, made from its public name.
func vectorKey(name string) (ed25519.PrivateKey, string) {
	seed := sha256.Sum256([]byte("warden statement test vector: " + name))
	priv := ed25519.NewKeyFromSeed(seed[:])
	return priv, base64.StdEncoding.EncodeToString(priv.Public().(ed25519.PublicKey))
}

type object = map[string]any

func hexOf(c string) string { return strings.Repeat(c, 40) }

func digestOf(c string) string { return "sha256:" + strings.Repeat(c, 64) }

// plainStatement is the statement of a full gate. Each case changes one thing.
func plainStatement() object {
	_, pub := vectorKey("pinned")
	step := func(name, outcome string, commitScoped bool) object {
		return object{"name": name, "result": "pass", "outcome": outcome, "commitScoped": commitScoped}
	}
	return object{
		"_type":         StatementType,
		"subject":       []any{object{"name": "git+commit", "digest": object{"gitCommit": hexOf("a")}}},
		"predicateType": ProvenanceV2,
		"predicate": object{
			"kind":   "gate",
			"tree":   hexOf("b"),
			"scope":  object{"kind": "full"},
			"steps":  []any{step("lint", "executed", false), step("test", "executed", false), step("review", "skipped", true)},
			"policy": object{"digest": digestOf("1"), "branch": "main"},
			"runner": object{
				"platform": "linux/amd64", "wardenVersion": "v0.56.0",
				"tools": []any{object{"name": "go", "digest": digestOf("2")}, object{"name": "make"}},
			},
			"repository": "https://git.example/project.git",
			"pushBase":   hexOf("c"),
			"diffBase":   hexOf("d"),
			"runId":      "run_1",
			"startedAt":  "2027-01-01T11:58:00Z",
			"finishedAt": "2027-01-01T12:00:00Z",
			"signer":     object{"algorithm": "ed25519", "publicKey": pub},
			"details":    object{"anything": []any{"a reader does not need this"}},
		},
	}
}

func predicate(st object) object { return st["predicate"].(object) }

func stepOf(st object, i int) object { return predicate(st)["steps"].([]any)[i].(object) }

func toJSON(t *testing.T, v any) []byte {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// signature is one entry of an envelope over payload, by the named key.
func signature(payload []byte, key string) object {
	priv, pub := vectorKey(key)
	return object{"keyid": KeyFingerprint(pub), "sig": base64.StdEncoding.EncodeToString(ed25519.Sign(priv, StatementPAE(StatementPayloadType, payload)))}
}

func envelopeOf(payload []byte, sigs ...any) object {
	return object{"payloadType": StatementPayloadType, "payload": base64.StdEncoding.EncodeToString(payload), "signatures": append([]any{}, sigs...)}
}

func vectorQuestion() StatementQuestion {
	_, pinned := vectorKey("pinned")
	return StatementQuestion{
		Commit: hexOf("a"), Tree: hexOf("b"), Keys: []string{pinned},
		Now: time.Date(2027, 1, 1, 12, 10, 0, 0, time.UTC), MaxAgeSeconds: 3600,
	}
}

// statementVectors makes every case: file name to vector.
func statementVectors(t *testing.T) map[string]statementVector {
	t.Helper()
	_, retiredKey := vectorKey("retired")
	out := map[string]statementVector{}
	add := func(name, description, reason string, q StatementQuestion, note []byte) {
		v := statementVector{Description: description, Question: q, Note: string(note), Verdict: "accept"}
		if reason != "" {
			v.Verdict, v.Reason = "refuse", reason
		}
		if _, twice := out[name]; twice {
			t.Fatalf("two vectors named %s", name)
		}
		out[name] = v
	}
	// claim: a well-signed statement with one change. asked: a changed question.
	claim := func(name, description, reason string, change func(object)) {
		st := plainStatement()
		change(st)
		payload := toJSON(t, st)
		add(name, description, reason, vectorQuestion(), toJSON(t, envelopeOf(payload, signature(payload, "pinned"))))
	}
	plain := toJSON(t, plainStatement())
	asked := func(name, description, reason string, change func(*StatementQuestion), key string) {
		q := vectorQuestion()
		change(&q)
		add(name, description, reason, q, toJSON(t, envelopeOf(plain, signature(plain, key))))
	}
	form := func(name, description, reason string, note []byte) {
		add(name, description, reason, vectorQuestion(), note)
	}
	pinned := signature(plain, "pinned")
	set := func(field string, v any) func(object) { return func(st object) { predicate(st)[field] = v } }

	form("accept-plain", "a full gate of this commit, signed by a pinned key", "", toJSON(t, envelopeOf(plain, pinned)))
	claim("accept-cached-step", "a step's earlier pass was reused; the plan requires no step", "", func(st object) { stepOf(st, 1)["outcome"] = "cached" })
	claim("accept-other-details", "content of details is not judged", "", set("details", object{"new": object{"in": "a later release"}}))
	form("accept-second-signature", "one signature of a pinned key and one of a key nobody pinned", "", toJSON(t, envelopeOf(plain, signature(plain, "other"), pinned)))
	form("accept-second-signature-broken", "one signature of a pinned key holds, another does not. DSSE accepts this; a reader may refuse it", "",
		toJSON(t, envelopeOf(plain, signature([]byte("something else"), "other"), pinned)))
	form("accept-wrong-keyid", "keyid is only a hint: the pinned key's signature holds", "", toJSON(t, envelopeOf(plain, object{"keyid": "0000000000000000", "sig": pinned["sig"]})))
	asked("accept-required-steps", "the required steps ran", "", func(q *StatementQuestion) { q.RequiredSteps = []StepName{"lint", "test"} }, "pinned")
	asked("accept-retired-key", "a retired key, on a commit it may vouch for", "", func(q *StatementQuestion) {
		q.Keys, q.RetiredKeys = nil, []StatementRetiredKey{{Key: retiredKey, Covers: true}}
	}, "retired")
	reference := func(commit string, missing ...any) object {
		return object{"ref": "origin/main", "commit": commit, "requiredSteps": []any{"lint", "test"}, "missingSteps": append([]any{}, missing...)}
	}
	withReference := func(name, description, reason string, ref any) {
		st := plainStatement()
		if ref != nil {
			predicate(st)["reference"] = ref
		}
		payload, q := toJSON(t, st), vectorQuestion()
		q.ReferenceCommit = hexOf("e")
		add(name, description, reason, q, toJSON(t, envelopeOf(payload, signature(payload, "pinned"))))
	}
	withReference("accept-reference", "compared with the target branch's tip, and no step is missing", "", reference(hexOf("e")))

	// The envelope.
	tampered := plainStatement()
	predicate(tampered)["runId"] = "run_2"
	form("refuse-changed-payload", "the payload is not the one that was signed", RefusedSigner, toJSON(t, envelopeOf(toJSON(t, tampered), pinned)))
	asked("refuse-unpinned-key", "a valid signature of a key nobody pinned", RefusedSigner, func(*StatementQuestion) {}, "other")
	form("refuse-borrowed-keyid", "the keyid of a pinned key on another key's signature", RefusedSigner,
		toJSON(t, envelopeOf(plain, object{"keyid": pinned["keyid"], "sig": signature(plain, "other")["sig"]})))
	asked("refuse-retired-key", "a retired key, on a commit after its last one", RefusedRetired, func(q *StatementQuestion) {
		q.RetiredKeys = []StatementRetiredKey{{Key: retiredKey}}
	}, "retired")
	form("refuse-no-signature", "an envelope without signatures", RefusedUnsigned, toJSON(t, envelopeOf(plain)))
	otherType := envelopeOf(plain, pinned)
	otherType["payloadType"] = "application/json"
	form("refuse-payload-type", "another payloadType", RefusedPayloadType, toJSON(t, otherType))
	priv, _ := vectorKey("pinned")
	form("refuse-signature-without-type", "signed over the bare payload, not over DSSE's encoding", RefusedSigner,
		toJSON(t, envelopeOf(plain, object{"keyid": pinned["keyid"], "sig": base64.StdEncoding.EncodeToString(ed25519.Sign(priv, plain))})))
	form("refuse-old-note", "a note from before this format", RefusedEnvelope, toJSON(t, object{"run_id": "run_1", "commit_sha": hexOf("a")}))
	good := toJSON(t, envelopeOf(plain, pinned))
	form("refuse-data-after-envelope", "a second JSON value after the envelope", RefusedEnvelope, append(slices.Clone(good), []byte(" {}")...))
	form("refuse-envelope-key-twice", "payload is given twice; readers differ in which one they take", RefusedEnvelope,
		append([]byte(`{"payload":"e30=",`), good[1:]...))

	// The statement's form. The signature holds in each.
	raw := func(name, description, reason string, payload []byte) {
		form(name, description, reason, toJSON(t, envelopeOf(payload, signature(payload, "pinned"))))
	}
	claim("refuse-provenance-v1", "an older predicate type", RefusedPredicateType, func(st object) { st["predicateType"] = "https://warden.klarlabs.de/provenance/v1" })
	claim("refuse-provenance-v3", "a predicate type nobody knows yet", RefusedPredicateType, func(st object) { st["predicateType"] = "https://warden.klarlabs.de/provenance/v3" })
	claim("refuse-unknown-field", "a field this version does not have", RefusedSchema, set("partial", true))
	claim("refuse-field-in-other-case", "Tree is not tree", RefusedSchema, set("Tree", hexOf("f")))
	claim("refuse-unknown-outcome", "an outcome this version does not have", RefusedSchema, func(st object) { stepOf(st, 0)["outcome"] = "assumed" })
	claim("refuse-missing-field", "no tree", RefusedSchema, func(st object) { delete(predicate(st), "tree") })
	claim("refuse-no-steps", "no step at all", RefusedSchema, set("steps", []any{}))
	claim("refuse-short-commit", "the subject is an abbreviated commit id", RefusedSchema, func(st object) {
		st["subject"] = []any{object{"name": "git+commit", "digest": object{"gitCommit": "aaaaaaaaaaaa"}}}
	})
	claim("refuse-two-subjects", "this commit and another one", RefusedSchema, func(st object) {
		st["subject"] = append(st["subject"].([]any), object{"name": "git+commit", "digest": object{"gitCommit": hexOf("f")}})
	})
	claim("refuse-tree-as-subject", "the tree beside the commit in the subject: in-toto would match on either", RefusedSchema, func(st object) {
		st["subject"] = []any{object{"name": "git+commit", "digest": object{"gitCommit": hexOf("f"), "gitTree": hexOf("b")}}}
	})
	raw("refuse-statement-key-twice", "predicateType is given twice", RefusedSchema, append([]byte(`{"predicateType":"`+ProvenanceV2+`",`), plain[1:]...))
	raw("refuse-data-after-statement", "a second JSON value after the statement", RefusedSchema, append(slices.Clone(plain), []byte("{}")...))
	claim("refuse-ends-before-start", "the run ended before it started", RefusedSchema, set("startedAt", "2027-01-01T12:00:01Z"))

	// The claim.
	claim("refuse-other-commit", "another commit, with the same tree", RefusedCommit, func(st object) {
		st["subject"] = []any{object{"name": "git+commit", "digest": object{"gitCommit": hexOf("f")}}}
	})
	claim("refuse-other-tree", "a tree that is not this commit's", RefusedTree, set("tree", hexOf("f")))
	claim("refuse-external-run", "another system ran the checks", RefusedKind, func(st object) {
		predicate(st)["kind"] = "external"
		predicate(st)["external"] = object{"provider": "github-actions", "runId": "1", "repository": "a/b"}
	})
	claim("refuse-reattested", "the run was on another commit", RefusedKind, func(st object) {
		predicate(st)["kind"] = "reattested"
		predicate(st)["reattested"] = object{"from": hexOf("f")}
	})
	claim("refuse-external-as-gate", "kind says gate, and there is an external run", RefusedSchema, set("external", object{"provider": "p", "runId": "1", "repository": "a/b"}))
	claim("refuse-affected-scope", "only some workspaces were checked", RefusedScope, set("scope", object{"kind": "affected", "workspaces": []any{"apps/web"}}))
	claim("refuse-workspaces-in-full-scope", "scope says full and names a selection", RefusedSchema, set("scope", object{"kind": "full", "workspaces": []any{"apps/web"}}))
	claim("refuse-not-rechecked", "a step never ran on this commit", RefusedNotRechecked, func(st object) { stepOf(st, 2)["notRechecked"] = true })
	asked("refuse-required-step-skipped", "a required step was skipped", RefusedStep, func(q *StatementQuestion) { q.RequiredSteps = []StepName{"lint", "review"} }, "pinned")
	asked("refuse-required-step-absent", "a required step is not in the note", RefusedStep, func(q *StatementQuestion) { q.RequiredSteps = []StepName{"security-scan"} }, "pinned")
	asked("refuse-other-policy", "not the policy digest the caller pinned", RefusedPolicy, func(q *StatementQuestion) { q.PolicyDigest = digestOf("9") }, "pinned")
	withReference("refuse-no-reference", "no comparison with the target branch", RefusedReference, nil)
	withReference("refuse-old-reference", "compared with a commit that is no longer the target branch's tip", RefusedReference, reference(hexOf("f")))
	withReference("refuse-reference-step-missing", "a step of the target branch did not run", RefusedReference, reference(hexOf("e"), "test"))
	asked("refuse-too-old", "the run ended longer ago than the caller allows", RefusedStale, func(q *StatementQuestion) { q.Now = q.Now.Add(2 * time.Hour) }, "pinned")
	asked("refuse-future", "the run ended after the verifier's clock", RefusedFuture, func(q *StatementQuestion) { q.Now = q.Now.Add(-time.Hour) }, "pinned")
	return out
}

func TestStatementVectors(t *testing.T) {
	vectors := statementVectors(t)
	if *updateVectors {
		if err := os.MkdirAll(vectorDir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for name, v := range vectors {
		var want bytes.Buffer
		enc := json.NewEncoder(&want)
		enc.SetEscapeHTML(false)
		enc.SetIndent("", "  ")
		if err := enc.Encode(v); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(vectorDir, name+".json")
		if *updateVectors {
			if err := os.WriteFile(path, want.Bytes(), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		// The file is what others read, so the file is what is judged.
		data, err := os.ReadFile(path)
		if err != nil {
			t.Errorf("%s: %v (run with -update)", name, err)
			continue
		}
		if !bytes.Equal(data, want.Bytes()) {
			t.Errorf("%s is not what this test makes (run with -update, and say so: others pin these files)", name)
		}
		var onDisk statementVector
		if err := json.Unmarshal(data, &onDisk); err != nil {
			t.Fatal(err)
		}
		_, err = JudgeStatement([]byte(onDisk.Note), onDisk.Question)
		var refusal *StatementRefusal
		switch {
		case onDisk.Verdict == "accept" && err != nil:
			t.Errorf("%s: refused: %v", name, err)
		case onDisk.Verdict == "refuse" && (!errors.As(err, &refusal) || refusal.Code != onDisk.Reason):
			t.Errorf("%s: %v, want a refusal for %s", name, err, onDisk.Reason)
		}
		if strings.HasPrefix(name, "accept-") != (onDisk.Verdict == "accept") {
			t.Errorf("%s has the verdict %s", name, onDisk.Verdict)
		}
	}
	files, err := filepath.Glob(filepath.Join(vectorDir, "*.json"))
	if err != nil || len(files) != len(vectors) {
		t.Errorf("%d files for %d vectors (%v)", len(files), len(vectors), err)
	}
}

// Every code a refusal can have is in a vector, so no reader misses one.
func TestStatementVectors_CoverEveryRefusal(t *testing.T) {
	var seen []string
	for _, v := range statementVectors(t) {
		seen = append(seen, v.Reason)
	}
	for _, code := range []string{RefusedEnvelope, RefusedPayloadType, RefusedUnsigned, RefusedSigner, RefusedRetired,
		RefusedPredicateType, RefusedSchema, RefusedCommit, RefusedTree, RefusedKind, RefusedScope, RefusedNotRechecked,
		RefusedStep, RefusedPolicy, RefusedReference, RefusedStale, RefusedFuture} {
		if !slices.Contains(seen, code) {
			t.Errorf("no vector is refused for %s", code)
		}
	}
}
