package service

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"go.klarlabs.de/warden/internal/domain"
)

type fields = map[string]any

// statementKey is a signer of format 2 notes: the same name, the same key.
func statementKey(name string) (ed25519.PrivateKey, string) {
	seed := sha256.Sum256([]byte("format 2 in tests: " + name))
	key := ed25519.NewKeyFromSeed(seed[:])
	return key, base64.StdEncoding.EncodeToString(key.Public().(ed25519.PublicKey))
}

func step2(name string, commitScoped bool) fields {
	return fields{"name": name, "result": "pass", "outcome": "executed", "commitScoped": commitScoped}
}

// statement2 is a gate of commit under the policy and runner of the tests.
func statement2(commit, tree string, steps ...any) fields {
	now := time.Now().UTC().Format(time.RFC3339)
	return fields{
		"_type": domain.StatementType, "predicateType": domain.ProvenanceV2,
		"subject": []any{fields{"name": "git+commit", "digest": fields{"gitCommit": commit}}},
		"predicate": fields{
			"kind": "gate", "tree": tree, "scope": fields{"kind": "full"}, "steps": append([]any{}, steps...),
			"policy": fields{"digest": "sha256:" + strings.Repeat("1", 64)},
			"runner": fields{
				"platform": "linux/amd64", "tool": fields{"name": "warden", "version": "v0.57.0"}, "name": "box",
				"programs":       []any{fields{"name": "go", "digest": "sha256:" + strings.Repeat("2", 64)}},
				"operatorConfig": "sha256:" + strings.Repeat("3", 64),
			},
			"runId": "run_2", "startedAt": now, "finishedAt": now, "signer": fields{"algorithm": "ed25519"},
		},
	}
}

func pred(st fields) fields { return st["predicate"].(fields) }

func seal(t *testing.T, st fields, signer string) fields {
	t.Helper()
	key, public := statementKey(signer)
	pred(st)["signer"].(fields)["publicKey"] = public
	payload, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	sig := ed25519.Sign(key, domain.StatementPAE(domain.StatementPayloadType, payload))
	return fields{
		"payloadType": domain.StatementPayloadType, "payload": base64.StdEncoding.EncodeToString(payload),
		"signatures": []any{fields{"sig": base64.StdEncoding.EncodeToString(sig)}},
	}
}

// A re-attested note in format 2 (docs/note-format-v2.md): the original counts
// by itself, one level deep, and what ran again counts as it ended here.
func TestStatementReattested(t *testing.T) {
	type note struct {
		orig, outer             fields // the statements, before signing
		origSigner, outerSigner string
		sealOriginal            func(fields) any // default: seal with origSigner
	}
	const (
		sound   = domain.VerifyReason("")
		refused = domain.VerifyReason("refused")
	)
	// Every case writes its own note on the same commits.
	fixtures := map[string]*recheckFixture{
		recheckConfig:  newRecheckFixture(t, recheckConfig, nil),
		onlyTreeScoped: newRecheckFixture(t, onlyTreeScoped, nil),
	}
	runner := func(st fields) fields { return pred(st)["runner"].(fields) }
	for _, tc := range []struct {
		name   string
		config string // default: recheckConfig, where commit-msg is commit-scoped
		change func(f *recheckFixture, n *note)
		want   domain.VerifyReason
	}{
		{name: "carried and re-run", want: sound},
		{name: "the original by a key nobody trusts", want: refused, change: func(_ *recheckFixture, n *note) { n.origSigner = "stranger" }},
		{name: "the re-run by a key nobody trusts", want: refused, change: func(_ *recheckFixture, n *note) { n.outerSigner = "stranger" }},
		{name: "the original changed after signing", want: refused, change: func(_ *recheckFixture, n *note) {
			n.sealOriginal = func(env fields) any {
				env["payload"] = base64.StdEncoding.EncodeToString([]byte(strings.Replace(string(mustDecode(env["payload"].(string))), "run_2", "run_3", 1)))
				return env
			}
		}},
		{name: "no original", want: refused, change: func(_ *recheckFixture, n *note) { n.sealOriginal = func(fields) any { return nil } }},
		{name: "the original is for another commit", want: refused, change: func(f *recheckFixture, n *note) {
			n.orig["subject"] = []any{fields{"name": "git+commit", "digest": fields{"gitCommit": f.base}}}
		}},
		{name: "another tree", want: refused, change: func(_ *recheckFixture, n *note) { pred(n.orig)["tree"] = strings.Repeat("a", 40) }},
		{name: "another policy", want: refused, change: func(_ *recheckFixture, n *note) {
			pred(n.orig)["policy"] = fields{"digest": "sha256:" + strings.Repeat("9", 64)}
		}},
		{name: "another runner", want: refused, change: func(_ *recheckFixture, n *note) { runner(n.orig)["name"] = "laptop" }},
		{name: "another program", want: refused, change: func(_ *recheckFixture, n *note) {
			runner(n.orig)["programs"] = []any{fields{"name": "go", "digest": "sha256:" + strings.Repeat("8", 64)}}
		}},
		{name: "settings not named", want: refused, change: func(_ *recheckFixture, n *note) {
			delete(runner(n.orig), "operatorConfig")
			delete(runner(n.outer), "operatorConfig")
		}},
		{name: "the original only affected workspaces", want: refused, change: func(_ *recheckFixture, n *note) {
			pred(n.orig)["scope"] = fields{"kind": "affected", "workspaces": []any{"api"}}
		}},
		{name: "the original is itself re-attested", want: refused, change: func(f *recheckFixture, n *note) {
			inner := statement2(f.base, pred(n.orig)["tree"].(string), step2("test", false))
			pred(n.orig)["kind"] = "reattested"
			pred(n.orig)["reattested"] = fields{"from": f.base, "original": seal(t, inner, n.origSigner)}
		}},
		{name: "another base", want: refused, change: func(f *recheckFixture, n *note) { pred(n.outer)["diffBase"] = f.p }},
		{name: "no base", want: refused, change: func(_ *recheckFixture, n *note) { delete(pred(n.outer), "diffBase") }},
		{name: "a commit-scoped step did not run again", want: refused, change: func(_ *recheckFixture, n *note) {
			pred(n.outer)["steps"] = []any{step2("test", false)}
		}},
		{name: "a required step in neither", want: refused, change: func(_ *recheckFixture, n *note) {
			pred(n.orig)["steps"] = []any{step2("commit-msg", true)}
		}},
		{name: "a step in both, worse here", want: domain.ReasonReferenceSteps, change: func(_ *recheckFixture, n *note) {
			worse := step2("test", false)
			worse["result"] = "advisory"
			pred(n.outer)["steps"] = []any{step2("commit-msg", true), worse}
		}},
		{name: "a carried step was advisory", want: domain.ReasonReferenceSteps, change: func(_ *recheckFixture, n *note) {
			pred(n.orig)["steps"].([]any)[0].(fields)["result"] = "advisory"
		}},
		{name: "a carried step was skipped", want: domain.ReasonReferenceSteps, change: func(_ *recheckFixture, n *note) {
			pred(n.orig)["steps"].([]any)[0].(fields)["outcome"] = "skipped"
		}},

		// With nothing to run again the note only points to the original, so
		// who wrote it does not matter (ADR 0011).
		{name: "only relocated", config: onlyTreeScoped, want: sound},
		{name: "only relocated, by a trusted key", config: onlyTreeScoped, want: sound, change: func(_ *recheckFixture, n *note) { n.outerSigner = "trusted" }},
		{name: "only relocated, by a trusted key, the original by a key nobody trusts", config: onlyTreeScoped, want: refused, change: func(_ *recheckFixture, n *note) {
			n.outerSigner, n.origSigner = "trusted", "stranger"
		}},
		{name: "nothing ran again although something had to", want: refused, change: func(_ *recheckFixture, n *note) { pred(n.outer)["steps"] = []any{} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			config := tc.config
			if config == "" {
				config = recheckConfig
			}
			f := fixtures[config]
			tree := gitIn(t, f.dir, "rev-parse", f.c+"^{tree}")
			n := note{origSigner: "trusted", outerSigner: "trusted",
				orig:  statement2(f.p, tree, step2("test", false), step2("commit-msg", true)),
				outer: statement2(f.c, tree, step2("commit-msg", true)),
			}
			pred(n.outer)["kind"], pred(n.outer)["diffBase"] = "reattested", f.base
			if strings.HasPrefix(tc.name, "only relocated") {
				pred(n.orig)["steps"], pred(n.outer)["steps"] = []any{step2("test", false)}, []any{}
				n.outerSigner = "stranger"
			}
			if tc.change != nil {
				tc.change(f, &n)
			}
			var original any = seal(t, n.orig, n.origSigner)
			if n.sealOriginal != nil {
				original = n.sealOriginal(original.(fields))
			}
			carried := fields{"from": f.p}
			if original != nil {
				carried["original"] = original
			}
			pred(n.outer)["reattested"] = carried
			data, err := json.Marshal(seal(t, n.outer, n.outerSigner))
			if err != nil {
				t.Fatal(err)
			}
			gitIn(t, f.dir, "notes", "--ref=warden", "add", "-f", "-m", string(data), f.c)

			_, trusted := statementKey("trusted")
			res := f.verify(t, trusted)
			if res.Validated != (tc.want != refused) {
				t.Fatalf("verify: validated %v, defect %q, %q", res.Validated, res.Record.AttestDefect(f.c), res.RecheckWhy)
			}
			if got := f.svc.classify(f.c, domain.TrustAnchor{Source: domain.AnchorPins, Keys: []string{trusted}}); got.Verified() != (tc.want != refused) {
				t.Errorf("doctor: verified %v, defect %q, signer %q, %q", got.Verified(), got.NoteDefect, got.SignerRefused, got.RecheckRefused)
			}
			if tc.want == refused {
				return
			}
			cmp, err := f.svc.ReferenceSteps(f.base, f.c, res.Record, res.Carried...)
			if err != nil || cmp.Error != "" {
				t.Fatalf("%v %s", err, cmp.Error)
			}
			if missing := slices.Equal(cmp.Missing, []domain.StepName{"test"}); missing != (tc.want == domain.ReasonReferenceSteps) {
				t.Errorf("against the base: %+v, want missing %v", cmp, !missing)
			}
		})
	}
}

const onlyTreeScoped = "commands:\n  test: \"go test ./...\"\nsteps:\n  pre_push: [test]\n"

func mustDecode(s string) []byte {
	b, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		panic(err)
	}
	return b
}
