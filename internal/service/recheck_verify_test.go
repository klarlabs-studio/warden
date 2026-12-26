package service

import (
	"crypto/ed25519"
	"encoding/base64"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"go.klarlabs.de/warden/internal/domain"
)

// ADR 0013 §5: verify of a rechecked note. The fixture is a squash C of a
// feature head P whose gated run carried a tree scope; C's note re-ran the
// commit-scoped steps (commit-msg) and carries P's tree-scoped verdict
// (test).

var recheckFP = domain.Fingerprint{WardenVersion: "test", Policy: "sha256:p", Platform: "linux/amd64", Runner: "kiln", OperatorConfig: "sha256:op"}

type recheckFixture struct {
	dir, base, p, c, srcNote string
	svc                      *Service
	keys                     []string
	orig                     domain.RunRecord
}

func newRecheckFixture(t *testing.T, config string, featureFiles map[string]string) *recheckFixture {
	t.Helper()
	return newRecheckFixtureRoster(t, config, featureFiles, false)
}

// newRecheckFixtureRoster is newRecheckFixture with, when roster is set,
// this machine's key on the roster committed at the trusted anchor, so an
// unpinned verify (and doctor) can trust it.
func newRecheckFixtureRoster(t *testing.T, config string, featureFiles map[string]string, roster bool) *recheckFixture {
	t.Helper()
	dir, svc := newRepoSvc(t)
	if roster {
		pub, _ := svc.SigningKey()
		config += "trusted_keys: [\"" + domain.KeyFingerprint(pub) + "\"]\n"
	}
	base := commitConfig(t, dir, config, "chore: adopt warden")
	trunk := gitIn(t, dir, "rev-parse", "--abbrev-ref", "HEAD")
	gitIn(t, dir, "checkout", "-q", "-b", "feature")
	if featureFiles == nil {
		featureFiles = map[string]string{"f.txt": "feature\n"}
	}
	for name, body := range featureFiles {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		gitIn(t, dir, "add", name)
	}
	gitIn(t, dir, "commit", "-q", "--no-verify", "-m", "feat: add files")
	p := gitIn(t, dir, "rev-parse", "HEAD")
	gitIn(t, dir, "checkout", "-q", trunk)
	gitIn(t, dir, "merge", "-q", "--squash", "feature")
	gitIn(t, dir, "commit", "-q", "--no-verify", "-m", "feat: squashed")
	c := gitIn(t, dir, "rev-parse", "HEAD")
	// The reviewed line: origin/main is C, so C's trusted base is its first
	// parent, the trunk before it landed.
	gitIn(t, dir, "update-ref", "refs/remotes/origin/main", c)
	gitIn(t, dir, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/main")

	pub, _ := svc.SigningKey()
	f := &recheckFixture{dir: dir, base: base, p: p, c: c, svc: svc, keys: []string{domain.KeyFingerprint(pub)}}
	orig := attestRecord(p, "rP")
	orig.StepsRun = []domain.StepName{"test", "commit-msg"}
	orig.TreeScope = &domain.TreeScope{Version: domain.TreeScopeVersion, Tree: gitIn(t, dir, "rev-parse", p+"^{tree}"),
		Fingerprint: recheckFP, CommitScoped: []domain.StepName{"commit-msg"}}
	orig = signAs(t, svc, orig)
	signScope(t, svc.signer.Sign, &orig)
	if err := svc.Repo().WriteNote(p, orig); err != nil {
		t.Fatal(err)
	}
	_, blob, err := svc.Repo().ReadNoteOf(p)
	if err != nil || blob == "" {
		t.Fatalf("P's note object: %q %v", blob, err)
	}
	f.orig, f.srcNote = orig, blob
	return f
}

// note is a well-formed rechecked note for C, before signing.
func (f *recheckFixture) note(t *testing.T) domain.RunRecord {
	t.Helper()
	orig := f.orig
	rec := attestRecord(f.c, "rC")
	rec.ReattestedFrom = f.p
	rec.CarriedOriginal = &orig
	rec.StepsRun = []domain.StepName{"commit-msg"}
	rec.Rechecked = []domain.StepName{"commit-msg"}
	rec.RecheckBase = f.base
	rec.SourceNote = f.srcNote
	scope := recheckFP
	rec.RecheckScope = &scope
	return rec
}

func (f *recheckFixture) write(t *testing.T, rec domain.RunRecord) {
	t.Helper()
	if err := f.svc.Repo().WriteNote(f.c, rec); err != nil {
		t.Fatal(err)
	}
}

func (f *recheckFixture) verify(t *testing.T, keys ...string) VerifyResult {
	t.Helper()
	res, err := f.svc.Verify(f.c, keys...)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

const recheckConfig = msgLintConfig

func TestRechecked_AWellFormedNoteIsAProof(t *testing.T) {
	f := newRecheckFixture(t, recheckConfig, nil)
	f.write(t, signAs(t, f.svc, f.note(t)))
	res := f.verify(t, f.keys...)
	if !res.Validated || !res.Trusted || res.CarriedTrust {
		t.Fatalf("a well-formed rechecked note must be a proof under its own trusted signer: %+v", res)
	}
	if len(res.NotRechecked) > 0 || res.RecheckRefused {
		t.Errorf("nothing is left unchecked: %+v", res)
	}
	// Unpinned, the signer must be on the roster at the trusted anchor;
	// this fixture's roster is empty, so the note is refused there.
	if un := f.verify(t); un.Validated {
		t.Error("unpinned: a rechecked note from a signer on no roster must be refused")
	}
	// With the key on the roster committed at the anchor, it holds unpinned.
	r := newRecheckFixtureRoster(t, recheckConfig, nil, true)
	r.write(t, signAs(t, r.svc, r.note(t)))
	if un := r.verify(t); !un.Validated {
		t.Errorf("unpinned, with the signer on the anchor's roster: %q", un.RecheckWhy)
	}
}

func TestRechecked_Refusals(t *testing.T) {
	other := func(t *testing.T, rec domain.RunRecord) domain.RunRecord {
		pub, priv, err := ed25519.GenerateKey(nil)
		if err != nil {
			t.Fatal(err)
		}
		rec.PublicKey, rec.Signature = base64.StdEncoding.EncodeToString(pub), ""
		payload, _ := rec.SigningPayload()
		rec.Signature = base64.StdEncoding.EncodeToString(ed25519.Sign(priv, payload))
		return rec
	}
	for _, tc := range []struct {
		name string
		edit func(t *testing.T, f *recheckFixture, rec *domain.RunRecord) domain.RunRecord
		want string
	}{
		{"own signer untrusted", func(t *testing.T, f *recheckFixture, rec *domain.RunRecord) domain.RunRecord {
			return other(t, *rec)
		}, "signer"},
		{"wrong recheck base", func(t *testing.T, f *recheckFixture, rec *domain.RunRecord) domain.RunRecord {
			rec.RecheckBase = f.p
			return signAs(t, f.svc, *rec)
		}, "recheck base"},
		{"commit-scoped step not rechecked", func(t *testing.T, f *recheckFixture, rec *domain.RunRecord) domain.RunRecord {
			rec.Rechecked, rec.StepsRun = nil, []domain.StepName{"test"}
			rec.Rechecked = []domain.StepName{"test"}
			return signAs(t, f.svc, *rec)
		}, "commit-msg"},
		{"rechecked step not run", func(t *testing.T, f *recheckFixture, rec *domain.RunRecord) domain.RunRecord {
			rec.StepsRun = []domain.StepName{"test"}
			return signAs(t, f.svc, *rec)
		}, "not in the re-run"},
		{"source note names another object", func(t *testing.T, f *recheckFixture, rec *domain.RunRecord) domain.RunRecord {
			rec.SourceNote = strings.Repeat("0", len(f.srcNote))
			return signAs(t, f.svc, *rec)
		}, "source note"},
		{"carried original is not the source note", func(t *testing.T, f *recheckFixture, rec *domain.RunRecord) domain.RunRecord {
			orig := *rec.CarriedOriginal
			orig.RunID = "forged"
			orig = signAs(t, f.svc, orig)
			signScope(t, f.svc.signer.Sign, &orig)
			rec.CarriedOriginal = &orig
			return signAs(t, f.svc, *rec)
		}, "source note"},
		{"carried original has no tree scope", func(t *testing.T, f *recheckFixture, rec *domain.RunRecord) domain.RunRecord {
			return f.withOriginal(t, rec, func(o *domain.RunRecord) { o.TreeScope = nil })
		}, "tree scope"},
		{"tree scope of a version that binds no operator configuration", func(t *testing.T, f *recheckFixture, rec *domain.RunRecord) domain.RunRecord {
			return f.withOriginal(t, rec, func(o *domain.RunRecord) { o.TreeScope.Version = 1 })
		}, "tree scope version"},
		{"recheck scope differs from the tree scope", func(t *testing.T, f *recheckFixture, rec *domain.RunRecord) domain.RunRecord {
			scope := recheckFP
			scope.Tools = []domain.ToolProbe{{Name: "nox", Path: "/old/nox", Digest: "sha256:old"}}
			rec.RecheckScope = &scope
			return signAs(t, f.svc, *rec)
		}, "toolchain: nox"},
		{"not_rechecked non-empty", func(t *testing.T, f *recheckFixture, rec *domain.RunRecord) domain.RunRecord {
			rec.NotRechecked = []domain.StepName{"commit-msg"}
			return signAs(t, f.svc, *rec)
		}, "not rechecked"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newRecheckFixture(t, recheckConfig, nil)
			rec := f.note(t)
			f.write(t, tc.edit(t, f, &rec))
			res := f.verify(t, f.keys...)
			if res.Validated {
				t.Fatalf("verify accepted it: %+v", res)
			}
			if res.CarriedTrust {
				t.Error("carried trust must never apply to a rechecked note")
			}
			if !slices.ContainsFunc(res.RecheckWhy, func(s string) bool { return strings.Contains(s, tc.want) }) {
				t.Errorf("RecheckWhy = %q, want a reason naming %q", res.RecheckWhy, tc.want)
			}
		})
	}
}

// withOriginal replaces C's carried original, and P's note with it, so the
// source note still holds it: the refusal is about the original itself.
func (f *recheckFixture) withOriginal(t *testing.T, rec *domain.RunRecord, edit func(*domain.RunRecord)) domain.RunRecord {
	t.Helper()
	orig := f.orig
	if orig.TreeScope != nil {
		scope := *orig.TreeScope
		orig.TreeScope = &scope
	}
	edit(&orig)
	orig = signAs(t, f.svc, orig)
	signScope(t, f.svc.signer.Sign, &orig)
	if err := f.svc.Repo().WriteNote(f.p, orig); err != nil {
		t.Fatal(err)
	}
	_, blob, err := f.svc.Repo().ReadNoteOf(f.p)
	if err != nil {
		t.Fatal(err)
	}
	rec.CarriedOriginal, rec.SourceNote = &orig, blob
	return signAs(t, f.svc, *rec)
}

// B3 (#478 review): the rules are re-matched against C's own diff. P's run
// matched no rule, but C's change from its trusted base touches risky/,
// which requires scan: neither P's run nor the re-run checked it.
const recheckRiskyConfig = `commands:
  test: "go test ./..."
  scan: "golangci-lint run ./..."
  commit-msg: "git log -1 --format=%s | grep -qE '^(feat|fix|docs|chore)(\\(.+\\))?: '"
steps:
  pre_push: [test, commit-msg]
rules:
  - match: { paths: ["risky/**"] }
    then: { steps: { pre_push: { add: [scan] } } }
`

func TestRechecked_RulesAreReMatchedAgainstTheCommitsOwnDiff(t *testing.T) {
	f := newRecheckFixture(t, recheckRiskyConfig, map[string]string{"risky/x.txt": "x\n"})
	f.write(t, signAs(t, f.svc, f.note(t)))
	res := f.verify(t, f.keys...)
	if res.Validated {
		t.Fatal("verify accepted a rechecked note though C's diff requires scan, which never ran")
	}
	if !slices.ContainsFunc(res.RecheckWhy, func(s string) bool { return strings.Contains(s, "scan") }) {
		t.Errorf("RecheckWhy = %q, want it to name scan", res.RecheckWhy)
	}
}

// ADR 0013 §6: an older warden drops each signed field and refuses on
// every path it has.
func TestRechecked_OlderVerifiersRefuseIt(t *testing.T) {
	f := newRecheckFixture(t, recheckConfig, nil)
	rec := signAs(t, f.svc, f.note(t))
	for _, field := range []string{"rechecked", "recheck_base", "source_note", "recheck_scope"} {
		old := dropJSONField(t, rec, field)
		if old.VerifySignature() {
			t.Errorf("without %s the note's own signature still verifies", field)
		}
		if legacyCarriedPayloadMatches(t, old) {
			t.Errorf("without %s an older carried-trust check would accept it", field)
		}
	}
}

// A rule C's diff matches can make a step P's run carried as tree-scoped
// commit-scoped for C: here it gives test an agent, which reviews the
// change, not the tree. P's verdict for test does not carry; test must be
// rechecked.
const recheckAgentConfig = `commands:
  test: "go test ./..."
  commit-msg: "git log -1 --format=%s | grep -qE '^(feat|fix|docs|chore)(\\(.+\\))?: '"
steps:
  pre_push: [test, commit-msg]
rules:
  - match: { paths: ["risky/**"] }
    then: { agent: { test: claude } }
`

func TestRechecked_AStepCommitScopedForTheCommitMustBeRechecked(t *testing.T) {
	f := newRecheckFixture(t, recheckAgentConfig, map[string]string{"risky/x.txt": "x\n"})
	f.write(t, signAs(t, f.svc, f.note(t)))
	res := f.verify(t, f.keys...)
	if res.Validated {
		t.Fatal("verify accepted a rechecked note though test is commit-scoped for C and was not rechecked")
	}
	if !slices.ContainsFunc(res.RecheckWhy, func(s string) bool { return strings.Contains(s, "test is commit-scoped") }) {
		t.Errorf("RecheckWhy = %q, want it to name test as commit-scoped", res.RecheckWhy)
	}
}

// ADR 0013 §5: verify --range and doctor read the same verdict.
func TestRechecked_RangeAndDoctorReadTheSameVerdict(t *testing.T) {
	for _, tc := range []struct {
		name  string
		edit  func(f *recheckFixture, rec *domain.RunRecord)
		valid bool
	}{
		{"well formed", func(*recheckFixture, *domain.RunRecord) {}, true},
		{"wrong recheck base", func(f *recheckFixture, rec *domain.RunRecord) { rec.RecheckBase = f.p }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newRecheckFixtureRoster(t, recheckConfig, nil, true)
			rec := f.note(t)
			tc.edit(f, &rec)
			f.write(t, signAs(t, f.svc, rec))

			rng, err := f.svc.VerifyRange(f.base, f.c, RangeVerifyOptions{TrustedKeys: f.keys})
			if err != nil {
				t.Fatal(err)
			}
			v := rng.Commits[len(rng.Commits)-1]
			if v.SHA != f.c {
				t.Fatalf("range verdicts end at %s, want C", v.SHA)
			}
			st := f.svc.classify(f.c, domain.TrustAnchor{})
			tally := domain.AuditReport{Commits: []domain.CommitStatus{st}}.Counts()
			if tc.valid {
				if v.Reason != "" || len(st.RecheckRefused) > 0 || tally.Verified != 1 {
					t.Errorf("range %q, doctor %q, tally %+v: a sound rechecked note is verified everywhere", v.Reason, st.RecheckRefused, tally)
				}
				return
			}
			if v.Reason != domain.ReasonRecheckRefused || !slices.ContainsFunc(v.NotRecheckedWhy, func(s string) bool { return strings.Contains(s, "recheck base") }) {
				t.Errorf("range verdict = %q %q, want recheck-refused naming the base", v.Reason, v.NotRecheckedWhy)
			}
			if !slices.ContainsFunc(st.RecheckRefused, func(s string) bool { return strings.Contains(s, "recheck base") }) {
				t.Errorf("doctor RecheckRefused = %q, want the base named", st.RecheckRefused)
			}
			if len(st.NotRechecked) > 0 || tally.Unverified != 1 || tally.Verified != 0 || tally.NotRechecked != 0 {
				t.Errorf("tally %+v (NotRechecked %v): a refused rechecked note is unverified, not 'not rechecked'", tally, st.NotRechecked)
			}
		})
	}
}

// A step carried by reattest --runner is in the original note, not among the
// steps of the new one. --require-reference-steps counts it, by the outcome it
// has there, and only where the whole note holds.
func TestRechecked_CarriedStepsMeetTheReference(t *testing.T) {
	for _, tc := range []struct {
		name     string
		edit     func(t *testing.T, f *recheckFixture, rec *domain.RunRecord) domain.RunRecord
		reason   domain.VerifyReason
		skipped  []domain.StepName
		advisory []domain.StepName
	}{
		{name: "carried and passed", edit: func(t *testing.T, f *recheckFixture, rec *domain.RunRecord) domain.RunRecord {
			return signAs(t, f.svc, *rec)
		}},
		{name: "advisory in the original", edit: func(t *testing.T, f *recheckFixture, rec *domain.RunRecord) domain.RunRecord {
			return f.withOriginal(t, rec, func(o *domain.RunRecord) {
				o.Evidence = slices.Clone(o.Evidence)
				o.Evidence[1].Kind = "test.advisory"
			})
		}, reason: domain.ReasonReferenceSteps, advisory: []domain.StepName{"test"}},
		{name: "skipped in the original, and the new note records no outcomes", edit: func(t *testing.T, f *recheckFixture, rec *domain.RunRecord) domain.RunRecord {
			return f.withOriginal(t, rec, func(o *domain.RunRecord) {
				o.StepOutcomes = map[domain.StepName]domain.StepObservation{"test": {Outcome: domain.StepSkipped}, "commit-msg": {Outcome: domain.StepExecuted}}
			})
		}, reason: domain.ReasonReferenceSteps, skipped: []domain.StepName{"test"}},
		{name: "original signed by an untrusted key", edit: func(t *testing.T, f *recheckFixture, rec *domain.RunRecord) domain.RunRecord {
			stranger := *f
			_, stranger.svc = newRepoSvc(t)
			orig := signAs(t, stranger.svc, f.orig)
			signScope(t, stranger.svc.signer.Sign, &orig)
			if err := f.svc.Repo().WriteNote(f.p, orig); err != nil {
				t.Fatal(err)
			}
			_, blob, err := f.svc.Repo().ReadNoteOf(f.p)
			if err != nil {
				t.Fatal(err)
			}
			rec.CarriedOriginal, rec.SourceNote = &orig, blob
			return signAs(t, f.svc, *rec)
		}, reason: domain.ReasonRecheckRefused},
		{name: "original edited after it was signed", edit: func(t *testing.T, f *recheckFixture, rec *domain.RunRecord) domain.RunRecord {
			orig := f.orig
			orig.StepsRun = append(slices.Clone(orig.StepsRun), "extra")
			rec.CarriedOriginal = &orig
			return signAs(t, f.svc, *rec)
		}, reason: domain.ReasonRecheckRefused},
		{name: "no original", edit: func(t *testing.T, f *recheckFixture, rec *domain.RunRecord) domain.RunRecord {
			rec.CarriedOriginal = nil
			return signAs(t, f.svc, *rec)
		}, reason: domain.ReasonRecheckRefused},
		{name: "original not readable", edit: func(t *testing.T, f *recheckFixture, rec *domain.RunRecord) domain.RunRecord {
			rec.SourceNote = strings.Repeat("0", len(f.srcNote))
			return signAs(t, f.svc, *rec)
		}, reason: domain.ReasonRecheckRefused},
		{name: "another tree", edit: func(t *testing.T, f *recheckFixture, rec *domain.RunRecord) domain.RunRecord {
			return f.withOriginal(t, rec, func(o *domain.RunRecord) { o.TreeScope.Tree = strings.Repeat("1", 40) })
		}, reason: domain.ReasonRecheckRefused},
		{name: "another policy", edit: func(t *testing.T, f *recheckFixture, rec *domain.RunRecord) domain.RunRecord {
			return f.withOriginal(t, rec, func(o *domain.RunRecord) { o.TreeScope.Fingerprint.Policy = "sha256:other" })
		}, reason: domain.ReasonRecheckRefused},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newRecheckFixture(t, recheckConfig, nil)
			rec := f.note(t)
			f.write(t, tc.edit(t, f, &rec))

			rng, err := f.svc.VerifyRange(f.base, f.c, RangeVerifyOptions{TrustedKeys: f.keys, RequireReferenceSteps: true})
			if err != nil {
				t.Fatal(err)
			}
			v := rng.Commits[len(rng.Commits)-1]
			if v.SHA != f.c || v.Reason != tc.reason || !slices.Equal(v.ReferenceSkipped, tc.skipped) || !slices.Equal(v.ReferenceAdvisory, tc.advisory) {
				t.Errorf("range: %q %q, missing %v, skipped %v, advisory %v; want %q", v.Reason, v.NotRecheckedWhy, v.ReferenceMissing, v.ReferenceSkipped, v.ReferenceAdvisory, tc.reason)
			}

			// The same on one commit, against a named target.
			res := f.verify(t, f.keys...)
			if res.Validated != (tc.reason != domain.ReasonRecheckRefused) {
				t.Fatalf("verify: validated %v, %q", res.Validated, res.RecheckWhy)
			}
			if !res.Validated {
				if res.Carried != nil {
					t.Errorf("a refused note names carried steps: %v", res.Carried)
				}
				return
			}
			cmp, err := f.svc.ReferenceSteps(f.base, f.c, res.Record, res.Carried...)
			if err != nil || cmp.Error != "" {
				t.Fatalf("%v %s", err, cmp.Error)
			}
			if (len(cmp.Missing) > 0) != (tc.reason != "") || !slices.Equal(cmp.ListedButSkipped, tc.skipped) || !slices.Equal(cmp.ListedButAdvisory, tc.advisory) {
				t.Errorf("one commit: %+v, want skipped %v, advisory %v", cmp, tc.skipped, tc.advisory)
			}
		})
	}
}
