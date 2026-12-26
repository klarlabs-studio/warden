package cli

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"go.klarlabs.de/warden/internal/domain"
)

// statementRepo is a repository whose second commit, head, waits for a format 2
// note. Its policy, and that of base, requires unit.
type statementRepo struct {
	base, head, tree string
	key              ed25519.PrivateKey
	pin              string
}

func newStatementRepo(t *testing.T) *statementRepo {
	t.Helper()
	t.Setenv("WARDEN_CONFIG_DIR", t.TempDir())
	dir := gitRepo(t)
	writeConfig(t, dir, "commands:\n  unit: \"true\"\nsteps:\n  pre_push: [unit]\n")
	gitHere(t, "add", ".warden.yaml")
	gitHere(t, "commit", "--no-verify", "-m", "policy")
	r := &statementRepo{base: gitHere(t, "rev-parse", "HEAD")}
	gitHere(t, "commit", "--no-verify", "--allow-empty", "-m", "change")
	r.head, r.tree = gitHere(t, "rev-parse", "HEAD"), gitHere(t, "rev-parse", "HEAD^{tree}")
	seed := sha256.Sum256([]byte("a signer of format 2 notes in tests"))
	r.key = ed25519.NewKeyFromSeed(seed[:])
	r.pin = domain.KeyFingerprint(r.public())
	return r
}

func (r *statementRepo) public() string {
	return base64.StdEncoding.EncodeToString(r.key.Public().(ed25519.PublicKey))
}

type fields = map[string]any

// note puts a signed statement for head on head, after change.
func (r *statementRepo) note(t *testing.T, change func(statement, predicate fields)) string {
	t.Helper()
	now := time.Now().UTC().Format(time.RFC3339)
	predicate := fields{
		"kind": "gate", "tree": r.tree, "scope": fields{"kind": "full"},
		"steps":  []any{fields{"name": "unit", "result": "pass", "outcome": "executed", "commitScoped": false}},
		"policy": fields{"digest": "sha256:" + strings.Repeat("1", 64)},
		"runner": fields{"platform": "linux/amd64", "tool": fields{"name": "warden", "version": "v0.57.0"}, "programs": []any{}},
		"runId":  "run_2", "startedAt": now, "finishedAt": now,
		"signer": fields{"algorithm": "ed25519", "publicKey": r.public()},
	}
	statement := fields{
		"_type": domain.StatementType, "predicateType": domain.ProvenanceV2, "predicate": predicate,
		"subject": []any{fields{"name": "git+commit", "digest": fields{"gitCommit": r.head}}},
	}
	if change != nil {
		change(statement, predicate)
	}
	payload, err := json.Marshal(statement)
	if err != nil {
		t.Fatal(err)
	}
	sig := ed25519.Sign(r.key, domain.StatementPAE(domain.StatementPayloadType, payload))
	note, err := json.Marshal(fields{
		"payloadType": domain.StatementPayloadType, "payload": base64.StdEncoding.EncodeToString(payload),
		"signatures": []any{fields{"sig": base64.StdEncoding.EncodeToString(sig)}},
	})
	if err != nil {
		t.Fatal(err)
	}
	gitHere(t, "notes", "--ref=warden", "add", "-f", "-m", string(note), r.head)
	return string(note)
}

func TestStatementNote_IsReadByEveryCommand(t *testing.T) {
	r := newStatementRepo(t)
	note := r.note(t, nil)
	for _, tc := range []struct {
		args []string
		code int
		says string
	}{
		{[]string{"verify"}, 0, "signed statement"},
		{[]string{"verify", "--key", r.pin}, 0, "signed by trusted " + r.pin},
		{[]string{"verify", "--key", r.public()}, 0, "signed statement"},
		{[]string{"verify", "--key", "0123456789abcdef"}, 1, "unverified"},
		{[]string{"verify", "--key", r.pin, "--against", r.base, "--require-reference-steps"}, 0, "reference:"},
		{[]string{"verify", "--range", r.base + ".." + r.head, "--key", r.pin, "--require-reference-steps"}, 0, "verified 1 commit(s)"},
		{[]string{"verify", "--key", r.pin, "--min-profile", "strict"}, 1, ""},
		{[]string{"verify", "--key", r.pin, "--proof-key", "tree", "--branch", "main", "--runner", "box"}, 0, "signed statement"},
		{[]string{"why"}, 0, "run_2"},
		{[]string{"doctor", "--key", r.pin}, 0, "signed statement"},
		{[]string{"attest", "--predicate", "vsa", "--key", r.pin}, 0, "PASSED"},
		{[]string{"attest", "--sign", "--key", r.pin}, 1, "signed statement already"},
	} {
		code, out, errb := run(tc.args...)
		if both := out + errb; code != tc.code || !strings.Contains(both, tc.says) || strings.Contains(both, "chain-intact") || strings.Contains(both, "upgrade warden") {
			t.Errorf("%v: exit %d, want %d and %q\n%s", tc.args, code, tc.code, tc.says, both)
		}
	}

	// Nothing replaces it: this warden still writes format 1.
	for _, args := range [][]string{
		{"run", "pre-push", "--attest-only"},
		{"attest-external", "--checks", "lint", "--provider", "github-actions", "--run-id", "1", "--repository", "a/b"},
	} {
		run(args...)
		if got := gitHere(t, "notes", "--ref=warden", "show", r.head); got != note {
			t.Fatalf("%v replaced the note:\n%s", args, got)
		}
	}

	// Nor is it carried to another commit with the same tree.
	gitHere(t, "commit", "--no-verify", "--allow-empty", "-m", "same tree")
	if code, out, errb := run("verify", "--key", r.pin, "--proof-key", "tree", "--branch", "main", "--runner", "box"); code != 1 || !strings.Contains(out+errb, "tree scope") {
		t.Errorf("the note was lent to another commit: exit %d\n%s%s", code, out, errb)
	}
	writeRoster(t, r.pin)
	if code, out, errb := run("reattest"); code == 0 || !strings.Contains(out+errb, "format 2") {
		t.Errorf("reattest: exit %d, want a refusal that names format 2\n%s%s", code, out, errb)
	}
}

// Each way a format 2 note can say less than a full gate, or be wrong, is
// refused by verify on one commit, by the range gate, and is not verified for
// doctor.
func TestStatementNote_WeakerClaimsAreRefused(t *testing.T) {
	r := newStatementRepo(t)
	step := func(p fields) fields { return p["steps"].([]any)[0].(fields) }
	for name, change := range map[string]func(statement, predicate fields){
		"another commit": func(st, _ fields) {
			st["subject"] = []any{fields{"name": "git+commit", "digest": fields{"gitCommit": strings.Repeat("a", 40)}}}
		},
		"another tree": func(_, p fields) { p["tree"] = strings.Repeat("b", 40) },
		"another signer": func(_, p fields) {
			p["signer"].(fields)["publicKey"] = base64.StdEncoding.EncodeToString(make([]byte, 32))
		},
		"an unknown field": func(_, p fields) { p["surprise"] = true },
		"in the future":    func(_, p fields) { p["finishedAt"] = "2999-01-01T00:00:00Z" },
		"not re-checked":   func(_, p fields) { step(p)["notRechecked"] = true },
		"affected only":    func(_, p fields) { p["scope"] = fields{"kind": "affected", "workspaces": []any{"api"}} },
		"external": func(_, p fields) {
			p["kind"], p["external"] = "external", fields{"provider": "ci", "runId": "7", "repository": "a/b"}
		},
		"re-attested": func(_, p fields) {
			p["kind"], p["reattested"] = "reattested", fields{"from": strings.Repeat("c", 40)}
		},
	} {
		t.Run(name, func(t *testing.T) {
			r.note(t, change)
			for _, args := range [][]string{{"verify"}, {"verify", "--key", r.pin}, {"verify", "--range", r.base + ".." + r.head, "--key", r.pin}} {
				if code, out, errb := run(args...); code != 1 || strings.Contains(out+errb, "TAMPERED") {
					t.Errorf("%v: exit %d, want 1\n%s%s", args, code, out, errb)
				}
			}
			if name != "external" { // doctor counts external notes in format 1 too
				if _, out, _ := run("doctor", "--key", r.pin); strings.Contains(out, "✓") {
					t.Errorf("doctor counts it as verified:\n%s", out)
				}
			} else {
				if code, out, _ := run("verify", "--key", r.pin, "--allow-external"); code != 0 {
					t.Errorf("--allow-external: exit %d\n%s", code, out)
				}
			}
		})
	}
}

// An advisory or skipped step in a format 2 note does not meet the target's
// policy.
func TestStatementNote_StepsKeepTheirOutcome(t *testing.T) {
	for field, value := range map[string]string{"result": "advisory", "outcome": "skipped"} {
		r := newStatementRepo(t)
		r.note(t, func(_, p fields) { p["steps"].([]any)[0].(fields)[field] = value })
		for _, args := range [][]string{
			{"verify", "--key", r.pin, "--against", r.base, "--require-reference-steps"},
			{"verify", "--range", r.base + ".." + r.head, "--key", r.pin, "--require-reference-steps"},
		} {
			if code, out, _ := run(args...); code != 1 || !strings.Contains(out, "unit ("+map[string]string{"advisory": "advisory", "skipped": "listed but skipped"}[value]) {
				t.Errorf("%s %s, %v: exit %d\n%s", field, value, args, code, out)
			}
		}
	}
}

func writeRoster(t *testing.T, pin string) {
	t.Helper()
	writeConfig(t, ".", "commands:\n  unit: \"true\"\nsteps:\n  pre_push: [unit]\ntrusted_keys: [\""+pin+"\"]\n")
}
