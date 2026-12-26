package service

import (
	"encoding/json"
	"strings"
	"testing"

	"go.klarlabs.de/warden/internal/domain"
)

// After a squash merge the source commit is on no branch, so a fresh clone does
// not have it. Its tree is then not git's word but the note's, and both formats
// refuse the note until the commit is fetched, from the ref that warden keeps
// it under. A commit that is there with another tree is refused as well.
func TestReattested_SourceCommitNotInTheClone(t *testing.T) {
	_, stmtKey := statementKey("trusted")
	// asJSON is what a note holds, in either format.
	asJSON := func(t *testing.T, v any) string {
		t.Helper()
		data, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	statement := func(f *recheckFixture, from, tree string, orig, again []any) fields {
		outer := statement2(f.c, tree, again...)
		pred(outer)["kind"], pred(outer)["diffBase"] = "reattested", f.base
		pred(outer)["reattested"] = fields{"from": from, "original": seal(t, statement2(from, tree, orig...), "trusted")}
		return seal(t, outer, "trusted")
	}
	for _, tc := range []struct {
		name, config string
		// note is C's note; from is the commit whose proof it carries.
		note func(t *testing.T, f *recheckFixture, from, tree string) any
		key  func(f *recheckFixture) string
	}{
		{"format 1, relocated", onlyTreeScoped, func(t *testing.T, f *recheckFixture, from, _ string) any {
			orig := attestRecord(from, "rP")
			orig.StepsRun = []domain.StepName{"test"}
			orig = signAs(t, f.svc, orig)
			rec := orig
			rec.CommitSHA, rec.ReattestedFrom, rec.CarriedOriginal = f.c, from, &orig
			// Unsigned: whoever relocates it needs no key, so its trust comes
			// from the original and the trees.
			rec.PublicKey, rec.Signature = "", ""
			return rec
		}, func(f *recheckFixture) string { return f.keys[0] }},
		{"format 1, rechecked", recheckConfig, func(t *testing.T, f *recheckFixture, from, _ string) any {
			rec := f.note(t)
			if from != f.p {
				rec.ReattestedFrom = from
				rec = f.withOriginal(t, &rec, func(o *domain.RunRecord) { o.CommitSHA = from })
			}
			return signAs(t, f.svc, rec)
		}, func(f *recheckFixture) string { return f.keys[0] }},
		{"format 2, relocated", onlyTreeScoped, func(_ *testing.T, f *recheckFixture, from, tree string) any {
			return statement(f, from, tree, []any{step2("test", false)}, []any{})
		}, func(*recheckFixture) string { return stmtKey }},
		{"format 2, rechecked", recheckConfig, func(_ *testing.T, f *recheckFixture, from, tree string) any {
			return statement(f, from, tree, []any{step2("test", false), step2("commit-msg", true)}, []any{step2("commit-msg", true)})
		}, func(*recheckFixture) string { return stmtKey }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newRecheckFixture(t, tc.config, nil)
			tree := gitIn(t, f.dir, "rev-parse", f.c+"^{tree}")
			attach := func(from string) {
				gitIn(t, f.dir, "notes", "--ref=warden", "add", "-f", "-m", asJSON(t, tc.note(t, f, from, tree)), f.c)
			}
			attach(f.p)
			gitIn(t, f.dir, "update-ref", "refs/warden/attested/"+f.p, f.p)

			clone := t.TempDir()
			gitIn(t, clone, "clone", "-q", "--single-branch", "file://"+f.dir, ".")
			fetchNotes := func() { gitIn(t, clone, "fetch", "-q", "origin", "+refs/notes/warden:refs/notes/warden") }
			fetchNotes()
			svc, err := New(clone, "test", autoApprover{})
			if err != nil {
				t.Fatal(err)
			}
			verify := func() VerifyResult {
				t.Helper()
				res, err := svc.Verify(f.c, tc.key(f))
				if err != nil {
					t.Fatal(err)
				}
				return res
			}
			if _, err := svc.repo.TreeSHA(f.p); err == nil {
				t.Fatal("fixture: the clone has the source commit")
			}
			if res := verify(); res.Validated {
				t.Error("accepted without the source commit")
			}
			gitIn(t, clone, "fetch", "-q", "origin", "refs/warden/attested/*:refs/warden/attested/*")
			if res := verify(); !res.Validated {
				t.Errorf("refused with the source commit fetched: defect %q, %s", res.Record.AttestDefect(f.c), strings.Join(res.RecheckWhy, "; "))
			}
			// The base is in the clone, with another tree than the note says.
			attach(f.base)
			fetchNotes()
			if res := verify(); res.Validated {
				t.Error("accepted for a source commit with another tree")
			}
		})
	}
}
