package domain

import (
	"bytes"
	"crypto/ed25519"
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func sampleFingerprint() Fingerprint {
	return Fingerprint{
		WardenVersion: "0.49.0",
		Policy:        "sha256:policy",
		Tools: []ToolProbe{
			{Name: "go", Path: "/usr/local/go/bin/go", Digest: "sha256:go"},
			{Name: "sh", Path: "/bin/sh", Digest: "sha256:sh"},
		},
		Platform: "darwin/arm64",
		Runner:   "kiln/netrun",
	}
}

// signedTreeScopedRecord builds a record signed the way the runner signs a
// tree-scoped one: the record first, then its scope under the same key.
func signedTreeScopedRecord(t *testing.T) (RunRecord, ed25519.PrivateKey) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	rec := RunRecord{
		RunID:     "run-1",
		CommitSHA: "abc123",
		StepsRun:  []StepName{"lint", "test"},
		Evidence: []EvidenceEntry{
			{Kind: "step", Hash: "h1"},
			{Kind: "step", Hash: "h2", PreviousHash: "h1"},
		},
		EvidenceChainRoot: "h1",
		PublicKey:         b64(pub),
		// Attached BEFORE the record is signed, as the runner does, so a
		// payload that wrongly included it would be caught below.
		TreeScope: &TreeScope{Version: TreeScopeVersion, Tree: "tree1", Fingerprint: sampleFingerprint()},
	}
	payload, err := rec.SigningPayload()
	if err != nil {
		t.Fatal(err)
	}
	rec.Signature = b64(ed25519.Sign(priv, payload))
	sp, err := rec.TreeScopeSigningPayload()
	if err != nil {
		t.Fatal(err)
	}
	rec.TreeScope.Signature = b64(ed25519.Sign(priv, sp))
	return rec, priv
}

func TestSigningPayload_ExcludesTreeScope(t *testing.T) {
	rec := RunRecord{RunID: "run-1", CommitSHA: "abc123", PublicKey: "key"}
	without, err := rec.SigningPayload()
	if err != nil {
		t.Fatal(err)
	}
	rec.TreeScope = &TreeScope{Version: TreeScopeVersion, Tree: "tree1", Fingerprint: sampleFingerprint()}
	with, err := rec.SigningPayload()
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(with, without) {
		t.Fatalf("tree_scope entered the signed payload:\n%s", with)
	}
}

// An old warden reading a tree-scoped note: it drops the field it does not
// know, verifies the record as a proof of P, and has nothing that could make
// it accept the note for any other commit.
func TestTreeScope_OldWardenReadsTheNoteAsAPlainCommitProof(t *testing.T) {
	rec, _ := signedTreeScopedRecord(t)
	raw, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"tree_scope"`) {
		t.Fatalf("the note does not carry the scope: %s", raw)
	}
	var generic map[string]json.RawMessage
	if err := json.Unmarshal(raw, &generic); err != nil {
		t.Fatal(err)
	}
	delete(generic, "tree_scope") // what an older warden's struct does
	stripped, err := json.Marshal(generic)
	if err != nil {
		t.Fatal(err)
	}
	var old RunRecord
	if err := json.Unmarshal(stripped, &old); err != nil {
		t.Fatal(err)
	}
	if !old.VerifySignature() {
		t.Fatal("an older verifier no longer verifies a tree-scoped note")
	}
	if !old.Attests("abc123") {
		t.Fatal("an older verifier no longer reads the note as a proof of its own commit")
	}
	if old.Attests("def456") {
		t.Fatal("the note attests a commit other than its own")
	}
}

func TestTreeScope_SignatureVerifiesUnderTheRecordKey(t *testing.T) {
	rec, _ := signedTreeScopedRecord(t)
	if !rec.TreeScopeSigned() {
		t.Fatal("a scope signed by the record's key does not verify")
	}
	raw, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	var back RunRecord
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	if !back.TreeScopeSigned() || !back.VerifySignature() {
		t.Fatal("the scope or the record no longer verifies after a round trip")
	}
}

func TestTreeScope_SignatureRefusals(t *testing.T) {
	resign := func(t *testing.T, rec *RunRecord, priv ed25519.PrivateKey) {
		t.Helper()
		sp, err := rec.TreeScopeSigningPayload()
		if err != nil {
			t.Fatal(err)
		}
		rec.TreeScope.Signature = b64(ed25519.Sign(priv, sp))
	}
	cases := map[string]func(t *testing.T, rec *RunRecord, priv ed25519.PrivateKey){
		"edited fingerprint": func(_ *testing.T, rec *RunRecord, _ ed25519.PrivateKey) {
			rec.TreeScope.Fingerprint.Platform = "linux/amd64"
		},
		"edited tree": func(_ *testing.T, rec *RunRecord, _ ed25519.PrivateKey) { rec.TreeScope.Tree = "tree2" },
		"dropped commit-scoped step": func(t *testing.T, rec *RunRecord, priv ed25519.PrivateKey) {
			rec.TreeScope.CommitScoped = []StepName{StepRebase}
			resign(t, rec, priv)
			rec.TreeScope.CommitScoped = nil
		},
		"edited signed record field": func(_ *testing.T, rec *RunRecord, _ ed25519.PrivateKey) {
			rec.StepsRun = []StepName{"lint"}
		},
		"unsigned record": func(_ *testing.T, rec *RunRecord, _ ed25519.PrivateKey) { rec.Signature = "" },
		"no key":          func(_ *testing.T, rec *RunRecord, _ ed25519.PrivateKey) { rec.PublicKey = "" },
		"no scope":        func(_ *testing.T, rec *RunRecord, _ ed25519.PrivateKey) { rec.TreeScope = nil },
		"unsigned scope":  func(_ *testing.T, rec *RunRecord, _ ed25519.PrivateKey) { rec.TreeScope.Signature = "" },
		"record signature replayed as the scope signature": func(_ *testing.T, rec *RunRecord, _ ed25519.PrivateKey) {
			rec.TreeScope.Signature = rec.Signature
		},
		"transplanted from another record by the same key": func(t *testing.T, rec *RunRecord, priv ed25519.PrivateKey) {
			other := *rec
			other.CommitSHA = "def456"
			other.TreeScope = &TreeScope{Version: TreeScopeVersion, Tree: "tree1", Fingerprint: sampleFingerprint()}
			resign(t, &other, priv)
			rec.TreeScope = other.TreeScope
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			rec, priv := signedTreeScopedRecord(t)
			mutate(t, &rec, priv)
			if rec.TreeScopeSigned() {
				t.Fatalf("%s: the scope still verifies", name)
			}
		})
	}
}

func TestTreeScope_PayloadIsDomainSeparated(t *testing.T) {
	rec, _ := signedTreeScopedRecord(t)
	sp, err := rec.TreeScopeSigningPayload()
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(sp, []byte(TreeScopeSignatureContext)) {
		t.Fatalf("payload lacks its context prefix: %q", sp)
	}
	tp, _ := RunRecord{Timings: sampleTimings(), PublicKey: rec.PublicKey}.TimingsSigningPayload()
	if bytes.HasPrefix(tp, []byte(TreeScopeSignatureContext)) {
		t.Fatal("a timings payload shares the tree-scope context")
	}
}

func TestFingerprint_MismatchesNameEachComponent(t *testing.T) {
	base := sampleFingerprint()
	if got := base.Mismatches(sampleFingerprint()); len(got) != 0 {
		t.Fatalf("identical fingerprints mismatch: %v", got)
	}
	cases := map[string]func(f *Fingerprint){
		"warden version": func(f *Fingerprint) { f.WardenVersion = "0.50.0" },
		"policy":         func(f *Fingerprint) { f.Policy = "sha256:other" },
		"platform":       func(f *Fingerprint) { f.Platform = "linux/amd64" },
		"runner":         func(f *Fingerprint) { f.Runner = "kiln/other" },
		"toolchain: go":  func(f *Fingerprint) { f.Tools[0].Digest = "sha256:go2" },
		"toolchain: sh":  func(f *Fingerprint) { f.Tools[1].Path = "/usr/bin/sh" },
		"toolchain: make": func(f *Fingerprint) {
			f.Tools = append(f.Tools, ToolProbe{Name: "make", Path: "/usr/bin/make", Digest: "sha256:make"})
		},
	}
	for want, mutate := range cases {
		other := sampleFingerprint()
		other.Tools = slices.Clone(other.Tools)
		mutate(&other)
		got := base.Mismatches(other)
		if !slices.Contains(got, want) {
			t.Errorf("%s: mismatches = %v", want, got)
		}
	}
}

func TestPolicyDigest(t *testing.T) {
	base := ResolvedPolicy{
		Hook:                PrePush,
		Steps:               []StepName{"lint", "test"},
		Commands:            map[string]string{"lint": "golangci-lint run", "test": "go test ./..."},
		ConfigurationDigest: "sha256:cfg",
		Risk:                RiskLow,
	}
	d0, err := PolicyDigest(base)
	if err != nil {
		t.Fatal(err)
	}
	risky := base
	risky.Risk = RiskHigh
	if d, _ := PolicyDigest(risky); d != d0 {
		t.Fatal("the risk class changed the digest; only the rules it matches may")
	}
	changes := map[string]func(p *ResolvedPolicy){
		"steps":         func(p *ResolvedPolicy) { p.Steps = []StepName{"lint"} },
		"command":       func(p *ResolvedPolicy) { p.Commands = map[string]string{"lint": "x", "test": "go test ./..."} },
		"approval":      func(p *ResolvedPolicy) { p.RequireApproval = true },
		"matched rules": func(p *ResolvedPolicy) { p.MatchedRules = []string{"main-high"} },
		"configuration": func(p *ResolvedPolicy) { p.ConfigurationDigest = "sha256:cfg2" },
		"hook":          func(p *ResolvedPolicy) { p.Hook = PreCommit },
	}
	for name, change := range changes {
		p := base
		change(&p)
		if d, _ := PolicyDigest(p); d == d0 {
			t.Errorf("%s: a policy change left the digest unchanged", name)
		}
	}
}

func TestCommitScopedSteps(t *testing.T) {
	p := ResolvedPolicy{
		Hook: PrePush,
		Steps: []StepName{
			StepCredentials, StepRebase, StepLint, StepTest, StepReview,
			StepSecurityScan, "unit", "changed", "version", "describe", "declared", "assigned", "codegen",
		},
		Commands: map[string]string{
			"lint":          "golangci-lint run ./...",
			"test":          "go test ./...",
			"security-scan": "nox scan .",
			"unit":          "make test",
			"changed":       `go vet $(echo "$WARDEN_CHANGED_FILES" | xargs dirname)`,
			"version":       "VERSION=$(git describe --tags) make build",
			"describe":      "./scripts/check.sh && git log -1 --format=%B | commitlint",
			"declared":      "./scripts/changelog.sh",
			"assigned":      "./scripts/x.sh",
			"codegen":       "go generate ./... && git diff --exit-code",
		},
		Agents:            map[StepName]string{"assigned": "claude"},
		CommitScopedSteps: map[StepName]bool{"declared": true},
	}
	got := CommitScopedSteps(p)
	want := []StepName{StepCredentials, StepRebase, StepReview, StepSecurityScan, "changed", "version", "describe", "declared", "assigned"}
	if !slices.Equal(got, want) {
		t.Fatalf("commit-scoped = %v, want %v", got, want)
	}
	p.SecurityScan.Mode = ScanModeTotal
	if slices.Contains(CommitScopedSteps(p), StepSecurityScan) {
		t.Fatal("a total-mode scan reads only the tree, yet counts as commit-scoped")
	}
}

func TestCommandExecutables(t *testing.T) {
	cases := map[string][]string{
		"go test ./...": {"go"},
		`gofmt -l . | awk '{print}' && go vet ./...`:      {"gofmt", "awk", "go"},
		"CGO_ENABLED=0 go build ./... ; make test":        {"go", "make"},
		"./scripts/check.sh || (cd sub && npm test)":      {"npm"},
		"golangci-lint run --timeout=15m ./...":           {"golangci-lint"},
		"cd web && pnpm test":                             {"pnpm"},
		"test -z \"$(gofmt -l .)\"":                       {"test", "gofmt"},
		"":                                                nil,
		"bash -c 'echo hi'":                               {"bash"},
		"go test ./... && go test -tags e2e ./e2e/":       {"go"},
		"nox scan . -severity-threshold high\n make lint": {"nox", "make"},
	}
	for cmd, want := range cases {
		if got := CommandExecutables(cmd); !slices.Equal(got, want) {
			t.Errorf("%q: executables = %v, want %v", cmd, got, want)
		}
	}
}

func TestParseProofKey(t *testing.T) {
	for in, want := range map[string]ProofKey{"": ProofKeyCommit, "commit": ProofKeyCommit, "tree": ProofKeyTree} {
		got, err := ParseProofKey(in)
		if err != nil || got != want {
			t.Errorf("%q: got %q, %v", in, got, err)
		}
	}
	if _, err := ParseProofKey("TREE "); err == nil {
		t.Error("an unknown proof key parsed")
	}
}

func TestConfig_CommitScoped(t *testing.T) {
	if err := (Config{CommitScoped: []string{"../x"}}).Validate(); err == nil {
		t.Fatal("an unsafe step name in commit_scoped validated")
	}
	merged := Config{CommitScoped: []string{"changelog"}}.OverlayOnto(Config{CommitScoped: []string{"version"}})
	if !slices.Equal(merged.CommitScoped, []string{"version", "changelog"}) && !slices.Equal(merged.CommitScoped, []string{"changelog", "version"}) {
		t.Fatalf("a child dropped its base's commit-scoped marking: %v", merged.CommitScoped)
	}
}

func TestTreeReuseObstacles(t *testing.T) {
	p := ResolvedPolicy{Hook: PrePush, Steps: []StepName{StepLint}, Commands: map[string]string{"lint": "golangci-lint run"}}
	if got := TreeReuseObstacles(p); got != nil {
		t.Fatalf("a tree-pure host gate has obstacles: %v", got)
	}
	p.Execution = ExecutionConfig{Mode: "container", Image: "golang:1.26"}
	if got := TreeReuseObstacles(p); len(got) != 1 || !strings.Contains(got[0], "not pinned by digest") {
		t.Fatalf("an image tag is not an obstacle: %v", got)
	}
	p.Execution.Image = "golang@sha256:" + strings.Repeat("a", 64)
	if got := TreeReuseObstacles(p); got != nil {
		t.Fatalf("a digest-pinned image is an obstacle: %v", got)
	}
	p.Steps = append(p.Steps, StepRebase)
	if got := TreeReuseObstacles(p); len(got) != 1 || got[0] != "commit-scoped steps: rebase" {
		t.Fatalf("obstacles = %v", got)
	}
}
