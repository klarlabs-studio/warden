package service

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"go.klarlabs.de/warden/internal/domain"
)

// stubToolchain probes every name to a fixed digest, so a test controls
// exactly what "the toolchain on this machine" is.
type stubToolchain struct {
	platform string
	digests  map[string]string
	operator string
}

func (s stubToolchain) OperatorConfig() (string, error) {
	if s.operator == "" {
		return "sha256:operator", nil
	}
	return s.operator, nil
}

func (s stubToolchain) Probe(names []string) []domain.ToolProbe {
	out := make([]domain.ToolProbe, 0, len(names))
	for _, n := range names {
		d := s.digests[n]
		if d == "" {
			d = "sha256:" + n
		}
		out = append(out, domain.ToolProbe{Name: n, Path: "/usr/bin/" + n, Digest: d})
	}
	return out
}

func (s stubToolchain) Platform() string {
	if s.platform == "" {
		return "linux/amd64"
	}
	return s.platform
}

const treeConfig = `commands:
  test: "go test ./..."
  lint: "golangci-lint run ./..."
steps:
  pre_push: [lint, test]
rules:
  - match:
      branch: main
    then:
      require_approval: true
`

// treeFixture is the up-to-date-merge shape: P is proven, C is a new commit
// with P's exact tree and no note of its own.
type treeFixture struct {
	dir  string
	svc  *Service
	p, c string
	opts TreeProofOptions
	keys []string
}

func newTreeFixture(t *testing.T, config string) *treeFixture {
	t.Helper()
	dir, svc := newRepoSvc(t)
	svc.toolchain = stubToolchain{}
	p := commitConfig(t, dir, config, "P: the proven PR head")
	c := commit(t, dir, svc, "C: the merge, same tree")
	pub, _ := svc.SigningKey()
	return &treeFixture{dir: dir, svc: svc, p: p, c: c,
		opts: TreeProofOptions{Branch: "main", Runner: "kiln/netrun"},
		keys: []string{domain.KeyFingerprint(pub)}}
}

// prove writes the note a tree-keyed gate run on P for branch writes, signed
// by the service's key, after letting mutate adjust record and scope.
func (f *treeFixture) prove(t *testing.T, branch string, mutate func(rec *domain.RunRecord)) {
	t.Helper()
	f.proveAt(t, f.p, branch, mutate)
}

// proveAt writes the note a tree-keyed gate run on commit p writes.
func (f *treeFixture) proveAt(t *testing.T, p, branch string, mutate func(rec *domain.RunRecord)) {
	t.Helper()
	fp, _, _, err := f.svc.treeFingerprint(p, branch, f.opts.Runner, "")
	if err != nil {
		t.Fatal(err)
	}
	tree, err := f.svc.repo.TreeSHA(p)
	if err != nil {
		t.Fatal(err)
	}
	rec := attestRecord(p, "rP")
	rec.TreeScope = &domain.TreeScope{Version: domain.TreeScopeVersion, Tree: tree, Fingerprint: fp}
	if mutate != nil {
		mutate(&rec)
	}
	rec = signAs(t, f.svc, rec)
	signScope(t, f.svc.signer.Sign, &rec)
	if err := f.svc.Repo().WriteNote(p, rec); err != nil {
		t.Fatal(err)
	}
}

func signScope(t *testing.T, sign func([]byte) (string, error), rec *domain.RunRecord) {
	t.Helper()
	if rec.TreeScope == nil {
		return
	}
	payload, err := rec.TreeScopeSigningPayload()
	if err != nil {
		t.Fatal(err)
	}
	if rec.TreeScope.Signature, err = sign(payload); err != nil {
		t.Fatal(err)
	}
}

func (f *treeFixture) verify(t *testing.T) VerifyResult {
	t.Helper()
	res, err := f.svc.VerifyTreeKeyed(f.c, f.opts, f.keys...)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func wantRefused(t *testing.T, res VerifyResult, reason string) {
	t.Helper()
	if res.Validated {
		t.Fatalf("C validated through %s; want refused for %q", res.ProvenCommit, reason)
	}
	var all []string
	if res.TreeRefusal != "" {
		all = append(all, res.TreeRefusal)
	}
	for _, c := range res.TreeCandidates {
		all = append(all, c.Refusals...)
	}
	for _, r := range all {
		if strings.Contains(r, reason) {
			return
		}
	}
	t.Fatalf("refusals %q do not name %q", all, reason)
}

func TestVerifyTree_ReusesAnExactMatchAndNamesTheProvenCommit(t *testing.T) {
	f := newTreeFixture(t, treeConfig)
	f.prove(t, "main", nil)

	res := f.verify(t)
	if !res.Validated || !res.Trusted {
		t.Fatalf("an exact tree + fingerprint match was refused: %+v", res.TreeCandidates)
	}
	if res.ProofKey != domain.ProofKeyTree || res.ProvenCommit != f.p || res.SHA != f.c {
		t.Errorf("proof key %q, proven %s, sha %s; want tree, %s, %s", res.ProofKey, res.ProvenCommit, res.SHA, f.p, f.c)
	}
	if res.Record == nil || res.Record.CommitSHA != f.p {
		t.Error("the result must carry P's record, the proof it rests on")
	}
	// Read-only: verifying writes no note on C.
	if rec, _ := f.svc.Repo().ReadNote(f.c); rec != nil {
		t.Error("a tree-keyed verify wrote a note")
	}
}

// Default behavior is unchanged: the same repository, verified as every
// caller verifies today, does not accept P's proof for C.
// ADR 0013 §2: version 2 adds the operator configuration to the
// fingerprint; a version 1 scope, written before it, still lends a plain
// tree proof, judged on what it binds.
func TestVerifyTree_AVersionOneScopeIsStillReadable(t *testing.T) {
	f := newTreeFixture(t, treeConfig)
	f.prove(t, "main", func(rec *domain.RunRecord) {
		// A version 1 scope predates the operator configuration.
		rec.TreeScope.Version, rec.TreeScope.Fingerprint.OperatorConfig = domain.TreeScopeVersionV1, ""
	})
	if res := f.verify(t); !res.Validated || res.ProvenCommit != f.p {
		t.Fatalf("a version 1 tree scope no longer lends its proof: %+v", res.TreeCandidates)
	}
}

func TestVerifyTree_DefaultVerifyStillRefusesC(t *testing.T) {
	f := newTreeFixture(t, treeConfig)
	f.prove(t, "main", nil)

	res, err := f.svc.VerifyWithPolicy(f.c, ExternalReject, f.keys...)
	if err != nil {
		t.Fatal(err)
	}
	if res.Validated || res.ProvenCommit != "" || res.ProofKey != "" {
		t.Fatalf("a commit-keyed verify accepted another commit's proof: %+v", res)
	}
	// And P itself still verifies as a plain commit proof.
	if res, _ := f.svc.VerifyWithPolicy(f.p, ExternalReject, f.keys...); !res.Validated {
		t.Fatal("a tree-scoped note no longer verifies for its own commit")
	}
}

// An older warden reads the note through a struct without tree_scope: it
// verifies P, and has nothing that could cover C.
func TestVerifyTree_OldWardenReadingATreeScopedNote(t *testing.T) {
	f := newTreeFixture(t, treeConfig)
	f.prove(t, "main", nil)
	rec, err := f.svc.Repo().ReadNote(f.p)
	if err != nil || rec == nil || rec.TreeScope == nil {
		t.Fatalf("fixture: no tree-scoped note on P: %v", err)
	}
	raw, _ := json.Marshal(rec)
	var fields map[string]json.RawMessage
	_ = json.Unmarshal(raw, &fields)
	delete(fields, "tree_scope")
	stripped, _ := json.Marshal(fields)
	var old domain.RunRecord
	if err := json.Unmarshal(stripped, &old); err != nil {
		t.Fatal(err)
	}
	if !old.VerifySignature() || !old.Attests(f.p) || old.Attests(f.c) {
		t.Fatal("an older warden must read the note as a valid proof of P and of P only")
	}
}

func TestVerifyTree_CommitWithItsOwnNoteNeedsNoReuse(t *testing.T) {
	f := newTreeFixture(t, treeConfig)
	f.prove(t, "main", nil)
	if err := f.svc.Repo().WriteNote(f.c, signAs(t, f.svc, attestRecord(f.c, "rC"))); err != nil {
		t.Fatal(err)
	}
	res := f.verify(t)
	if !res.Validated || res.ProofKey != domain.ProofKeyCommit || res.ProvenCommit != f.c {
		t.Fatalf("C's own note: validated %v, key %q, proven %s", res.Validated, res.ProofKey, res.ProvenCommit)
	}
}

func TestVerifyTree_Refusals(t *testing.T) {
	cases := []struct {
		name   string
		config string
		// prove adjusts the proof before it is signed; setup changes the
		// verifier's side after.
		prove  func(rec *domain.RunRecord)
		branch string
		setup  func(t *testing.T, f *treeFixture)
		reason string
	}{
		{name: "policy differs on the gated branch", branch: "feature", reason: "fingerprint differs: policy"},
		{name: "different toolchain", setup: func(_ *testing.T, f *treeFixture) {
			f.svc.toolchain = stubToolchain{digests: map[string]string{"go": "sha256:go-1.27"}}
		}, reason: "toolchain: go"},
		{name: "different platform", setup: func(_ *testing.T, f *treeFixture) {
			f.svc.toolchain = stubToolchain{platform: "darwin/arm64"}
		}, reason: "platform"},
		{name: "different runner", setup: func(_ *testing.T, f *treeFixture) {
			f.opts.Runner = "kiln/other"
		}, reason: "runner"},
		{name: "different warden version", prove: func(rec *domain.RunRecord) {
			rec.TreeScope.Fingerprint.WardenVersion = "0.1.0"
		}, reason: "warden version"},
		{name: "commit-scoped step declared", config: treeConfig + "commit_scoped: [test]\n", reason: "commit-scoped steps: test"},
		{name: "commit-scoped step recorded by the prover", prove: func(rec *domain.RunRecord) {
			rec.TreeScope.CommitScoped = []domain.StepName{"lint"}
		}, reason: "commit-scoped steps: lint"},
		{name: "commit-scoped built-in step", config: strings.Replace(treeConfig, "[lint, test]", "[credentials, lint, test]", 1), reason: "commit-scoped steps: credentials"},
		{name: "an opaque script fails closed", config: strings.Replace(treeConfig, `test: "go test ./..."`, `test: "./scripts/test.sh"`, 1), reason: "commit-scoped steps: test"},
		{name: "a make target fails closed", config: strings.Replace(treeConfig, `test: "go test ./..."`, `test: "make test"`, 1), reason: "commit-scoped steps: test"},
		{name: "git -C history read", config: strings.Replace(treeConfig, `test: "go test ./..."`, `test: "git -C . log -1"`, 1), reason: "commit-scoped steps: test"},
		{name: "untrusted (fork) signer", setup: func(_ *testing.T, f *treeFixture) {
			pub, _, _ := ed25519.GenerateKey(nil)
			f.keys = []string{domain.KeyFingerprint(base64.StdEncoding.EncodeToString(pub))}
		}, reason: "not signed by a pinned key"},
		{name: "no pinned signer", setup: func(_ *testing.T, f *treeFixture) { f.keys = nil }, reason: "needs a pinned signer"},
		{name: "external run", prove: func(rec *domain.RunRecord) {
			rec.ExternalRun = &domain.ExternalRunRef{Provider: "github-actions", RunID: "1", Repository: "o/r", Commit: rec.CommitSHA}
		}, reason: "external"},
		{name: "affected-scope run", prove: func(rec *domain.RunRecord) {
			rec.Scope = &domain.RunScope{Version: 1, Kind: domain.SelectionAffected}
		}, reason: "not full-scope"},
		{name: "re-attestation", prove: func(rec *domain.RunRecord) {
			rec.ReattestedFrom = strings.Repeat("a", 40)
		}, reason: "re-attestation"},
		{name: "no tree scope", prove: func(rec *domain.RunRecord) { rec.TreeScope = nil }, reason: "no tree scope"},
		{name: "unknown scope version", prove: func(rec *domain.RunRecord) { rec.TreeScope.Version = 3 }, reason: "version 3"},
		{name: "scope names another tree", prove: func(rec *domain.RunRecord) {
			rec.TreeScope.Tree = strings.Repeat("b", 40)
		}, reason: "scope names tree"},
		{name: "scope signature does not verify", setup: func(t *testing.T, f *treeFixture) {
			rec, _ := f.svc.Repo().ReadNote(f.p)
			rec.TreeScope.Fingerprint.Runner = f.opts.Runner + " " // edited after signing
			f.opts.Runner = rec.TreeScope.Fingerprint.Runner
			if err := f.svc.Repo().WriteNote(f.p, *rec); err != nil {
				t.Fatal(err)
			}
		}, reason: "tree scope signature does not verify"},
		{name: "record signature does not verify", setup: func(t *testing.T, f *treeFixture) {
			rec, _ := f.svc.Repo().ReadNote(f.p)
			rec.StepsRun = []domain.StepName{"lint"}
			if err := f.svc.Repo().WriteNote(f.p, *rec); err != nil {
				t.Fatal(err)
			}
		}, reason: "signature does not verify"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			config := tc.config
			if config == "" {
				config = treeConfig
			}
			f := newTreeFixture(t, config)
			branch := tc.branch
			if branch == "" {
				branch = "main"
			}
			f.prove(t, branch, tc.prove)
			if tc.setup != nil {
				tc.setup(t, f)
			}
			wantRefused(t, f.verify(t), tc.reason)
		})
	}
}

// A script change changes the tree, so nothing covers C at all: that is "no
// proof", which must read differently from a refused one.
func TestVerifyTree_ScriptChangeLeavesNoCandidate(t *testing.T) {
	f := newTreeFixture(t, treeConfig)
	f.prove(t, "main", nil)
	if err := os.WriteFile(filepath.Join(f.dir, "check.sh"), []byte("exit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"add", "check.sh"}, {"commit", "--no-verify", "-m", "script"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = f.dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	head, _ := f.svc.Repo().HeadSHA()
	res, err := f.svc.VerifyTreeKeyed(head, f.opts, f.keys...)
	if err != nil {
		t.Fatal(err)
	}
	if res.Validated || len(res.TreeCandidates) != 0 {
		t.Fatalf("a changed tree found candidates: %+v", res.TreeCandidates)
	}
}

func TestVerifyTree_NeedsTheBranch(t *testing.T) {
	f := newTreeFixture(t, treeConfig)
	f.opts.Branch = ""
	if _, err := f.svc.VerifyTreeKeyed(f.c, f.opts, f.keys...); err == nil {
		t.Fatal("a tree-keyed verify without --branch must be refused as a bad invocation")
	}
}

// An opaque step the repo declares tree_safe is reusable again: the author's
// assertion, committed in the tree both commits share AND on the trusted base
// (#440). The base here is P's parent on origin/main, which makes the same
// declaration; tree_safe_base_test.go covers a change declaring it alone.
func TestVerifyTree_TreeSafeDeclarationAllowsAnOpaqueStep(t *testing.T) {
	config := strings.Replace(treeConfig, `test: "go test ./..."`, `test: "make test"`, 1) + "tree_safe: [test]\n"
	f := newTreeFixture(t, config)
	gitIn(t, f.dir, "update-ref", "refs/remotes/origin/main", f.p)
	f.p = commit(t, f.dir, f.svc, "P on top of the adopting base")
	f.c = commit(t, f.dir, f.svc, "C: same tree")
	f.prove(t, "main", nil)
	if res := f.verify(t); !res.Validated || res.ProvenCommit != f.p {
		t.Fatalf("a declared tree-safe step was refused: %+v", res.TreeCandidates)
	}
}

func TestVerifyTree_NeedsTheRunner(t *testing.T) {
	f := newTreeFixture(t, treeConfig)
	f.opts.Runner = ""
	if _, err := f.svc.VerifyTreeKeyed(f.c, f.opts, f.keys...); err == nil {
		t.Fatal("a tree-keyed verify without a runner identity must be refused as a bad invocation")
	}
}

func TestVerifyTree_ReportsEveryRefusalOfACandidate(t *testing.T) {
	f := newTreeFixture(t, treeConfig+"commit_scoped: [test]\n")
	f.prove(t, "main", nil)
	f.svc.toolchain = stubToolchain{platform: "darwin/arm64"}
	res := f.verify(t)
	if len(res.TreeCandidates) != 1 || res.TreeCandidates[0].Commit != f.p {
		t.Fatalf("candidates = %+v", res.TreeCandidates)
	}
	got := strings.Join(res.TreeCandidates[0].Refusals, "\n")
	for _, want := range []string{"commit-scoped steps: test", "platform"} {
		if !strings.Contains(got, want) {
			t.Errorf("refusals %q lack %q", got, want)
		}
	}
}

// Two commits with C's tree are proven. A caller that has ruled out the one
// warden lends first (kiln#216: its note never reached the remote) excludes
// it and gets the other; excluding both leaves C unverified, and each
// exclusion is reported as the caller's, apart from warden's own refusals.
func TestVerifyTree_ExcludeSkipsACandidateTheCallerRuledOut(t *testing.T) {
	f := newTreeFixture(t, treeConfig)
	p2 := commit(t, f.dir, f.svc, "P2: another commit with the same tree")
	f.prove(t, "main", nil)
	f.proveAt(t, p2, "main", nil)

	first := f.verify(t)
	if !first.Validated || (first.ProvenCommit != f.p && first.ProvenCommit != p2) {
		t.Fatalf("no candidate lent: %+v", first.TreeCandidates)
	}
	other := f.p
	if first.ProvenCommit == f.p {
		other = p2
	}

	f.opts.Exclude = []string{first.ProvenCommit}
	res := f.verify(t)
	if !res.Validated || res.ProvenCommit != other || res.ProofKey != domain.ProofKeyTree {
		t.Fatalf("excluding %s: validated %v through %q; want %s", first.ProvenCommit, res.Validated, res.ProvenCommit, other)
	}
	if res.Record == nil || res.Record.CommitSHA != other {
		t.Fatal("the result must carry the lent commit's record")
	}

	f.opts.Exclude = []string{f.p, p2}
	res = f.verify(t)
	wantRefused(t, res, "excluded by the caller")
	if len(res.TreeCandidates) != 2 {
		t.Fatalf("candidates = %+v; want both, excluded", res.TreeCandidates)
	}
}

// An exclusion is a commit-ish like --commit, resolved before it is compared:
// an abbreviated id excludes the same commit as the full one.
func TestVerifyTree_ExcludeResolvesItsCommits(t *testing.T) {
	f := newTreeFixture(t, treeConfig)
	f.prove(t, "main", nil)
	f.opts.Exclude = []string{f.p[:12]}
	wantRefused(t, f.verify(t), "excluded by the caller")

	for _, bad := range []string{"no-such-commit", "", "--all"} {
		f.opts.Exclude = []string{bad}
		if _, err := f.svc.VerifyTreeKeyed(f.c, f.opts, f.keys...); err == nil {
			t.Errorf("exclusion %q names no commit; it must fail the verify, not be ignored", bad)
		}
	}
}

// Exclusion only narrows reuse: C's own note still answers first.
func TestVerifyTree_ExcludeLeavesTheCommitsOwnNote(t *testing.T) {
	f := newTreeFixture(t, treeConfig)
	rec := signAs(t, f.svc, attestRecord(f.c, "rC"))
	if err := f.svc.Repo().WriteNote(f.c, rec); err != nil {
		t.Fatal(err)
	}
	f.opts.Exclude = []string{f.c}
	res := f.verify(t)
	if !res.Validated || res.ProofKey != domain.ProofKeyCommit || res.ProvenCommit != f.c {
		t.Fatalf("C's own note: validated %v, key %q, proven %q", res.Validated, res.ProofKey, res.ProvenCommit)
	}
}

// A re-attestation must not carry the source's tree scope: its signature
// binds the source record's digest, so rebound it would read as tampered, and
// a re-attestation is never a tree proof anyway (ADR 0010 §7).
func TestService_ReattestDropsTheTreeScope(t *testing.T) {
	f := newTreeFixture(t, treeConfig)
	f.prove(t, "main", nil)

	if _, err := f.svc.Reattest(f.c, false); err != nil {
		t.Fatal(err)
	}
	rec, err := f.svc.Repo().ReadNote(f.c)
	if err != nil || rec == nil {
		t.Fatalf("no re-attestation on C: %v", err)
	}
	if rec.TreeScope != nil {
		t.Errorf("the re-attestation carries the source's tree scope: %+v", rec.TreeScope)
	}
	if rec.CarriedOriginal == nil || rec.CarriedOriginal.TreeScope == nil || !rec.CarriedOriginal.TreeScopeSigned() {
		t.Error("the carried original must keep its signed tree scope intact")
	}
}
