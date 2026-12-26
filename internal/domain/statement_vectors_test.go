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
	// History lets a reader work out question.retiredKeys[].covers itself.
	History *vectorHistory `json:"history,omitempty"`
}

// vectorHistory is what git would say: the parents of each commit, and the last
// commit each retired key may vouch for.
type vectorHistory struct {
	Parents    map[string][]string `json:"parents"`
	LastSigned map[string]string   `json:"lastSigned"`
}

// covers reports whether commit is last or one of its ancestors.
func (h vectorHistory) covers(last, commit string) bool {
	if _, known := h.Parents[last]; !known {
		return false
	}
	return last == commit || slices.ContainsFunc(h.Parents[last], func(p string) bool { return h.covers(p, commit) })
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
				"platform": "linux/amd64", "tool": object{"name": "warden", "version": "v0.56.0"},
				"programs": []any{object{"name": "go", "digest": digestOf("2")}, object{"name": "make"}},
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
		q, st := vectorQuestion(), plainStatement()
		change(&q)
		_, public := vectorKey(key)
		predicate(st)["signer"].(object)["publicKey"] = public
		payload := toJSON(t, st)
		add(name, description, reason, q, toJSON(t, envelopeOf(payload, signature(payload, key))))
	}
	form := func(name, description, reason string, note []byte) {
		add(name, description, reason, vectorQuestion(), note)
	}
	pinned := signature(plain, "pinned")
	set := func(field string, v any) func(object) { return func(st object) { predicate(st)[field] = v } }

	form("accept-plain", "a full gate of this commit, signed by a pinned key", "", toJSON(t, envelopeOf(plain, pinned)))
	claim("accept-cached-step", "a step's earlier pass was reused; the plan requires no step", "", func(st object) { stepOf(st, 1)["outcome"] = "cached" })
	claim("accept-other-producer", "another tool ran the steps and signed; a pinned key decides, not the tool's name", "", func(st object) {
		predicate(st)["runner"].(object)["tool"] = object{"name": "another-gate", "version": "1.0"}
	})
	claim("accept-other-details", "content of details is not judged", "", set("details", object{"new": object{"in": "a later release"}}))
	form("accept-second-signature", "one signature of a pinned key and one of a key nobody pinned", "", toJSON(t, envelopeOf(plain, signature(plain, "other"), pinned)))
	form("accept-second-signature-broken", "one signature of a pinned key holds, another does not. DSSE accepts this; a reader may refuse it", "",
		toJSON(t, envelopeOf(plain, signature([]byte("something else"), "other"), pinned)))
	form("accept-wrong-keyid", "keyid is only a hint: the pinned key's signature holds", "", toJSON(t, envelopeOf(plain, object{"keyid": "0000000000000000", "sig": pinned["sig"]})))
	asked("accept-required-steps", "the required steps ran", "", func(q *StatementQuestion) { q.RequiredSteps = []StepName{"lint", "test"} }, "pinned")
	// ask: a changed statement and a changed question.
	ask := func(name, description, reason string, change func(object), question func(*StatementQuestion)) {
		st, q := plainStatement(), vectorQuestion()
		change(st)
		question(&q)
		payload := toJSON(t, st)
		add(name, description, reason, q, toJSON(t, envelopeOf(payload, signature(payload, "pinned"))))
	}
	needsTest := func(q *StatementQuestion) { q.RequiredSteps = []StepName{"lint", "test"} }
	needsTestExecuted := func(q *StatementQuestion) { needsTest(q); q.ExecutedOnly = true }
	testWas := func(field, value string) func(object) { return func(st object) { stepOf(st, 1)[field] = value } }
	ask("accept-required-step-cached", "a required step was satisfied by its earlier pass on the same input", "", testWas("outcome", "cached"), needsTest)
	ask("accept-required-step-predicted", "a required step was satisfied by a prediction; it did not run", "", testWas("outcome", "predicted"), needsTest)
	ask("accept-executed-only", "the required steps were executed in this run, as the caller asks", "", func(object) {}, needsTestExecuted)
	ask("refuse-executed-only-cached", "the caller asks for execution, and a required step was cached", RefusedStep, testWas("outcome", "cached"), needsTestExecuted)
	ask("refuse-executed-only-predicted", "the caller asks for execution, and a required step was predicted", RefusedStep, testWas("outcome", "predicted"), needsTestExecuted)
	ask("refuse-required-step-advisory", "a required step was advisory: it may have failed", RefusedStep, testWas("result", "advisory"), needsTest)
	// The history: 1 - 2 - 3 - 4, and a side branch 2 - 5 merged in 4. The
	// question is always about commit a, which stands in for one of them.
	retired := func(name, description string, covers bool, last, asks string) {
		id := func(c string) string {
			if c == asks {
				return hexOf("a")
			}
			return hexOf(c)
		}
		h := vectorHistory{LastSigned: map[string]string{retiredKey: id(last)}, Parents: map[string][]string{
			id("1"): {}, id("2"): {id("1")}, id("3"): {id("2")}, id("5"): {id("2")}, id("4"): {id("3"), id("5")},
		}}
		if got := h.covers(id(last), hexOf("a")); got != covers {
			t.Fatalf("%s: the history says covers = %v", name, got)
		}
		reason := RefusedRetired
		if covers {
			reason = ""
		}
		asked(name, description, reason, func(q *StatementQuestion) {
			q.Keys, q.RetiredKeys = nil, []StatementRetiredKey{{Key: retiredKey, Covers: covers}}
		}, "retired")
		v := out[name]
		v.History = &h
		out[name] = v
	}
	retired("accept-retired-key", "a retired key, on an ancestor of the last commit it may vouch for", true, "3", "1")
	retired("accept-retired-key-last-commit", "a retired key, on the very last commit it may vouch for", true, "3", "3")
	retired("accept-retired-key-merged", "an ancestor through a merge's second parent", true, "4", "5")
	retired("refuse-retired-key", "a retired key, on a commit after its last one", false, "2", "3")
	retired("refuse-retired-key-side-branch", "a commit on another branch is no ancestor of the key's last one", false, "3", "5")
	retired("refuse-retired-key-unknown-commit", "the key's last commit is not in the history", false, "9", "1")
	reference := func(commit string, more ...any) object {
		return object{"ref": "origin/main", "commit": commit, "requiredSteps": append([]any{"lint", "test"}, more...)}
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
	withReference("accept-reference", "the target branch's tip requires two steps, and both passed", "", reference(hexOf("e")))

	// The envelope.
	tampered := plainStatement()
	predicate(tampered)["runId"] = "run_2"
	form("refuse-changed-payload", "the payload is not the one that was signed", RefusedSigner, toJSON(t, envelopeOf(toJSON(t, tampered), pinned)))
	asked("refuse-unpinned-key", "a valid signature of a key nobody pinned", RefusedSigner, func(*StatementQuestion) {}, "other")
	_, otherKey := vectorKey("other")
	named := func(name, description, reason, signedWith string, change func(*StatementQuestion)) {
		q := vectorQuestion()
		change(&q)
		add(name, description, reason, q, toJSON(t, envelopeOf(plain, signature(plain, signedWith))))
	}
	named("refuse-signer-names-another-key", "both keys are pinned, but the signature is not by the one that signer names", RefusedSigner, "other",
		func(q *StatementQuestion) { q.Keys = append(q.Keys, otherKey) })
	byFingerprint := func(q *StatementQuestion) { q.KeyFingerprints, q.Keys = []string{KeyFingerprint(q.Keys[0])}, nil }
	named("accept-pinned-fingerprint", "the caller pins a fingerprint; the key that signer names has it, and its signature holds", "", "pinned", byFingerprint)
	named("refuse-pinned-fingerprint-other-signature", "signer names a key with the pinned fingerprint, but another key signed", RefusedSigner, "other", byFingerprint)
	form("refuse-borrowed-keyid", "the keyid of a pinned key on another key's signature", RefusedSigner,
		toJSON(t, envelopeOf(plain, object{"keyid": pinned["keyid"], "sig": signature(plain, "other")["sig"]})))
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

	withBreak := func(s any) string { text := s.(string); return text[:20] + "\n" + text[20:] }
	broken := envelopeOf(plain, pinned)
	broken["payload"] = withBreak(broken["payload"])
	form("refuse-payload-line-break", "a line break inside the base64 of the payload; decoders differ on it", RefusedEnvelope, toJSON(t, broken))
	form("refuse-signature-line-break", "a line break inside the base64 of the only signature", RefusedEnvelope,
		toJSON(t, envelopeOf(plain, object{"keyid": pinned["keyid"], "sig": withBreak(pinned["sig"])})))
	form("refuse-signature-unknown-field", "a signature entry with a field that is not keyid or sig", RefusedEnvelope,
		toJSON(t, envelopeOf(plain, object{"keyid": pinned["keyid"], "sig": pinned["sig"], "role": "advisory"})))
	form("refuse-envelope-key-twice-escaped", "payload is given twice, once written with an escape", RefusedEnvelope,
		append([]byte(`{"p\u0061yload":"e30=",`), good[1:]...))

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
	claim("refuse-step-twice", "two steps with the same name, one passed and one skipped", RefusedSchema, func(st object) {
		again := object{"name": "test", "result": "pass", "outcome": "skipped", "commitScoped": false}
		predicate(st)["steps"] = append(predicate(st)["steps"].([]any), again)
	})
	nested := func(levels int) any {
		var v any = []any{}
		for range levels - 1 {
			v = []any{v}
		}
		return v
	}
	// The statement, its predicate and details are three levels.
	claim("accept-nested-to-the-limit", "64 levels of objects and lists, the most a reader has to take", "", set("details", object{"deep": nested(MaxStatementDepth - 3)}))
	claim("refuse-nested-too-deeply", "65 levels of objects and lists", RefusedSchema, set("details", object{"deep": nested(MaxStatementDepth - 2)}))
	claim("refuse-ssh-signer", "signer.algorithm is ssh; a reader that supports SSH signatures judges those by their own rules", RefusedSigner,
		func(st object) { predicate(st)["signer"].(object)["algorithm"] = "ssh" })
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
		original := plainStatement()
		original["subject"].([]any)[0].(object)["digest"] = object{"gitCommit": hexOf("f")}
		payload := toJSON(t, original)
		predicate(st)["reattested"] = object{"from": hexOf("f"), "original": envelopeOf(payload, signature(payload, "pinned"))}
	})
	claim("refuse-external-as-gate", "kind says gate, and there is an external run", RefusedSchema, set("external", object{"provider": "p", "runId": "1", "repository": "a/b"}))
	claim("refuse-affected-scope", "only some workspaces were checked", RefusedScope, set("scope", object{"kind": "affected", "workspaces": []any{"apps/web"}}))
	claim("refuse-workspaces-in-full-scope", "scope says full and names a selection", RefusedSchema, set("scope", object{"kind": "full", "workspaces": []any{"apps/web"}}))
	claim("refuse-not-rechecked", "a step never ran on this commit", RefusedNotRechecked, func(st object) { stepOf(st, 2)["notRechecked"] = true })
	asked("refuse-required-step-skipped", "a required step was skipped", RefusedStep, func(q *StatementQuestion) { q.RequiredSteps = []StepName{"lint", "review"} }, "pinned")
	asked("refuse-required-step-absent", "a required step is not in the note", RefusedStep, func(q *StatementQuestion) { q.RequiredSteps = []StepName{"security-scan"} }, "pinned")
	asked("refuse-other-policy", "not the policy digest the caller pinned", RefusedPolicy, func(q *StatementQuestion) { q.PolicyDigest = digestOf("9") }, "pinned")
	repository := func(url string) func(*StatementQuestion) {
		return func(q *StatementQuestion) { q.Repository = url }
	}
	ask("accept-repository", "the repository the caller pinned", "", func(object) {}, repository("https://git.example/project.git"))
	ask("refuse-other-repository", "not the repository the caller pinned", RefusedRepository, func(object) {}, repository("https://git.example/fork.git"))
	ask("refuse-no-repository", "the caller pinned a repository, and the note names none", RefusedRepository,
		func(st object) { delete(predicate(st), "repository") }, repository("https://git.example/project.git"))
	withReference("refuse-no-reference", "the note does not say what the target branch requires", RefusedReference, nil)
	advisory := plainStatement()
	stepOf(advisory, 1)["result"] = "advisory"
	predicate(advisory)["reference"] = reference(hexOf("e"))
	advisoryPayload, advisoryQuestion := toJSON(t, advisory), vectorQuestion()
	advisoryQuestion.ReferenceCommit = hexOf("e")
	add("refuse-reference-step-advisory", "a step the target branch requires was advisory: it may have failed", RefusedReference, advisoryQuestion,
		toJSON(t, envelopeOf(advisoryPayload, signature(advisoryPayload, "pinned"))))
	withReference("refuse-old-reference", "the requirements of a commit that is no longer the target branch's tip", RefusedReference, reference(hexOf("f")))
	withReference("refuse-reference-step-missing", "a step the target branch requires is not in the note", RefusedReference, reference(hexOf("e"), "security-scan"))
	withReference("refuse-reference-step-skipped", "a step the target branch requires was skipped", RefusedReference, reference(hexOf("e"), "review"))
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
		RefusedStep, RefusedPolicy, RefusedRepository, RefusedReference, RefusedStale, RefusedFuture} {
		if !slices.Contains(seen, code) {
			t.Errorf("no vector is refused for %s", code)
		}
	}
}

// A note over the size limit is refused before it is parsed. No vector: the
// file would be larger than all others together.
func TestJudgeStatement_RefusesATooLargeNote(t *testing.T) {
	sized := func(size int) []byte {
		pad := func(n int) []byte {
			st := plainStatement()
			predicate(st)["details"] = object{"pad": strings.Repeat("x", n)}
			payload := toJSON(t, st)
			return toJSON(t, envelopeOf(payload, signature(payload, "pinned")))
		}
		note := pad((size - len(pad(0))) / 4 * 3)
		return append(note, bytes.Repeat([]byte(" "), size-len(note))...)
	}
	if _, err := JudgeStatement(sized(MaxStatementSize), vectorQuestion()); err != nil {
		t.Errorf("%d bytes: %v", MaxStatementSize, err)
	}
	var refusal *StatementRefusal
	if _, err := JudgeStatement(sized(MaxStatementSize+1), vectorQuestion()); !errors.As(err, &refusal) || refusal.Code != RefusedEnvelope {
		t.Errorf("%d bytes: %v, want a refusal for %s", MaxStatementSize+1, err, RefusedEnvelope)
	}
}
