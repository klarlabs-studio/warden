package mcpserver

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"go.klarlabs.de/mcp"

	"go.klarlabs.de/warden/internal/domain"
)

// "Is HEAD gated?" is the question an agent asks most, so it must cost no
// arguments. An empty commit defaults to HEAD rather than erroring or verifying
// whatever the empty string resolves to.
func TestHandleVerify_DefaultsToHEAD(t *testing.T) {
	f := &fakeFacade{verify: ProvenanceRecord{Validated: true}}
	out, err := handleVerify(f, VerifyInput{})
	if err != nil {
		t.Fatalf("handleVerify: %v", err)
	}
	if f.verifyArg.commit != "HEAD" {
		t.Errorf("commit passed through = %q, want HEAD", f.verifyArg.commit)
	}
	if out.SHA != "HEAD" {
		t.Errorf("SHA = %q, want the resolved default in the output too", out.SHA)
	}
	if !out.Validated {
		t.Error("Validated must carry the facade's verdict")
	}
}

// An explicit commit and pinned keys must reach the facade unchanged — pinning a
// key is the difference between "a warden ran here" and "a warden I trust ran
// here", so silently dropping it would weaken the check without saying so.
func TestHandleVerify_PassesCommitAndKeysThrough(t *testing.T) {
	f := &fakeFacade{}
	keys := []string{"3a76a2b850d0e957", "beefcafe"}
	if _, err := handleVerify(f, VerifyInput{Commit: "abc123", TrustedKeys: keys}); err != nil {
		t.Fatalf("handleVerify: %v", err)
	}
	if f.verifyArg.commit != "abc123" {
		t.Errorf("commit = %q, want abc123", f.verifyArg.commit)
	}
	if len(f.verifyArg.keys) != 2 || f.verifyArg.keys[0] != keys[0] {
		t.Errorf("trusted keys = %v, want %v", f.verifyArg.keys, keys)
	}
}

// A commit with no note is a well-formed negative answer, not an error: the
// caller asked a yes/no question and "no" is a legitimate reply.
func TestHandleVerify_UnvalidatedIsNotAnError(t *testing.T) {
	f := &fakeFacade{verify: ProvenanceRecord{Validated: false}}
	out, err := handleVerify(f, VerifyInput{Commit: "deadbeef"})
	if err != nil {
		t.Fatalf("an unvalidated commit must not error: %v", err)
	}
	if out.Validated {
		t.Error("Validated must be false")
	}
	if out.RunID != "" || len(out.Steps) != 0 {
		t.Error("record-derived fields must stay empty when there is no record")
	}
}

// The record's own fields describe what the gate ACTUALLY did, so they must be
// projected from the note rather than re-derived from current policy.
func TestHandleVerify_ProjectsTheRecord(t *testing.T) {
	f := &fakeFacade{verify: ProvenanceRecord{
		Validated: true,
		Signed:    true, SignatureValid: true, Signer: "3a76a2b850d0e957", Trusted: true,
		Record: &domain.RunRecord{
			RunID:          "run-1",
			StepsRun:       []domain.StepName{domain.StepLint, domain.StepTest},
			MatchedRules:   []string{"branch:main"},
			WardenVersion:  "0.20.4",
			ReattestedFrom: "cafe1234",
			CoversFrom:     "base9999",
		},
	}}
	out, err := handleVerify(f, VerifyInput{Commit: "abc"})
	if err != nil {
		t.Fatalf("handleVerify: %v", err)
	}
	if out.RunID != "run-1" || out.WardenVersion != "0.20.4" {
		t.Errorf("record fields not projected: %+v", out)
	}
	if len(out.Steps) != 2 {
		t.Errorf("Steps = %v, want the note's two steps", out.Steps)
	}
	// A re-attestation asserts "the same validated content under a new commit
	// id", never a fresh validation. An auditor must be able to tell them apart.
	if out.ReattestedFrom != "cafe1234" {
		t.Error("ReattestedFrom must survive; it distinguishes a carried-over record from a fresh run")
	}
	// A re-attestation has no push span of its own (#439): the copied one
	// names the source branch's push, not this commit's history.
	if out.CoversFrom != "" {
		t.Errorf("CoversFrom = %q on a re-attestation, want none: the span is the source branch's", out.CoversFrom)
	}
	gate := *f.verify.Record
	gate.ReattestedFrom = ""
	f.verify.Record = &gate
	if out, _ := handleVerify(f, VerifyInput{Commit: "abc"}); out.CoversFrom != "base9999" {
		t.Error("CoversFrom must survive on a gate run's record; it is the signed push span")
	}
	if !out.Trusted || !out.SignatureValid {
		t.Error("signature verdict must carry through")
	}
}

func TestHandleVerify_PropagatesError(t *testing.T) {
	f := &fakeFacade{verifyErr: errors.New("boom")}
	if _, err := handleVerify(f, VerifyInput{}); err == nil {
		t.Fatal("expected the facade error to propagate")
	}
}

// A range gate must never take its trust anchor from the head it is checking. So
// with no keys pinned the roster is resolved from the BASE ref — the trusted
// side. This is the security-relevant default in the whole surface.
func TestHandleVerifyRange_ResolvesRosterFromBaseWhenNoKeysPinned(t *testing.T) {
	f := &fakeFacade{}
	if _, err := handleVerifyRange(f, VerifyRangeInput{Base: "origin/main"}); err != nil {
		t.Fatalf("handleVerifyRange: %v", err)
	}
	if !f.rangeVerifyArg.opts.UseRoster {
		t.Error("with no keys pinned the roster must be read from the base ref, not the head under test")
	}
}

// An explicitly pinned key set is an out-of-band anchor and wins outright, so
// the base-ref roster must not also be consulted.
func TestHandleVerifyRange_PinnedKeysSuppressTheRoster(t *testing.T) {
	f := &fakeFacade{}
	_, err := handleVerifyRange(f, VerifyRangeInput{Base: "origin/main", TrustedKeys: []string{"abc"}})
	if err != nil {
		t.Fatalf("handleVerifyRange: %v", err)
	}
	if f.rangeVerifyArg.opts.UseRoster {
		t.Error("explicitly pinned keys must win outright over the base-ref roster")
	}
	if len(f.rangeVerifyArg.opts.TrustedKeys) != 1 {
		t.Errorf("pinned keys = %v, want them passed through", f.rangeVerifyArg.opts.TrustedKeys)
	}
}

// SkipMerges defaults TRUE, matching the CLI: a merge commit's parents are gated
// individually, so gating the merge itself reports a failure for a commit that
// was never separately validated. The pointer distinguishes unset from false.
func TestHandleVerifyRange_SkipMergesDefaultsTrueButIsOverridable(t *testing.T) {
	f := &fakeFacade{}
	if _, err := handleVerifyRange(f, VerifyRangeInput{Base: "origin/main"}); err != nil {
		t.Fatalf("handleVerifyRange: %v", err)
	}
	if !f.rangeVerifyArg.opts.SkipMerges {
		t.Error("skip_merges must default to true")
	}

	off := false
	if _, err := handleVerifyRange(f, VerifyRangeInput{Base: "origin/main", SkipMerges: &off}); err != nil {
		t.Fatalf("handleVerifyRange: %v", err)
	}
	if f.rangeVerifyArg.opts.SkipMerges {
		t.Error("an explicit skip_merges=false must be honored, not read as unset")
	}
}

func TestHandleVerifyRange_DefaultsHeadToHEAD(t *testing.T) {
	f := &fakeFacade{}
	if _, err := handleVerifyRange(f, VerifyRangeInput{Base: "origin/main"}); err != nil {
		t.Fatalf("handleVerifyRange: %v", err)
	}
	if f.rangeVerifyArg.head != "HEAD" {
		t.Errorf("head = %q, want HEAD", f.rangeVerifyArg.head)
	}
}

// doctor and audit report the same schema, so an agent learns one shape. The
// tallies are computed once here rather than by each caller.
func TestHandleDoctorAndAudit_ShareTheSchemaAndCountCorrectly(t *testing.T) {
	rep := domain.AuditReport{
		Adoption: "adopt00",
		Branch:   "main",
		Commits: []domain.CommitStatus{
			{SHA: "a", HasNote: true, ChainIntact: true},
			{SHA: "b", HasNote: true, ChainIntact: false},
			{SHA: "c"},                              // never gated
			{SHA: "d", ReattestableFrom: "gated99"}, // recoverable gap
		},
	}
	f := &fakeFacade{doctor: rep, audit: rep}

	doc, err := handleDoctor(f, BranchInput{Branch: "main"})
	if err != nil {
		t.Fatalf("handleDoctor: %v", err)
	}
	aud, err := handleAudit(f, BranchInput{Branch: "main"})
	if err != nil {
		t.Fatalf("handleAudit: %v", err)
	}

	// verified counts only notes that ATTEST their commit; commit "b"'s does not,
	// so it is defective and counts as unverified too. This asserted 2/1/2 back
	// when "verified" meant "has a note" — an agent reading that field was told a
	// commit was verified that `verify` refuses outright.
	if doc.Verified != 1 || doc.Defective != 1 || doc.Unverified != 3 {
		t.Errorf("counts = verified %d defective %d unverified %d, want 1/1/3",
			doc.Verified, doc.Defective, doc.Unverified)
	}
	// The recoverable share of the gap must be distinguishable from commits that
	// were genuinely never gated — otherwise "2 unverified" reads as two holes
	// when one is a squash-merge whose content WAS validated.
	if doc.Reattestable != 1 {
		t.Errorf("Reattestable = %d, want 1", doc.Reattestable)
	}
	if len(doc.Commits) != 4 {
		t.Errorf("Commits = %d, want per-commit detail", len(doc.Commits))
	}
	if doc.Verified != aud.Verified || len(doc.Commits) != len(aud.Commits) {
		t.Error("doctor and audit must report the same schema")
	}
	if f.doctorBranch != "main" || f.auditBranch != "main" {
		t.Error("branch must pass through to both")
	}
}

func TestHandleDoctor_PropagatesError(t *testing.T) {
	if _, err := handleDoctor(&fakeFacade{doctorErr: errors.New("no repo")}, BranchInput{}); err == nil {
		t.Fatal("expected the facade error to propagate")
	}
}

// A trust refusal must reach the caller as its own message, not as the
// dispatcher's generic "internal error". The refusal names the opt-in that
// resolves it, and an agent that cannot read it has no move but to give up or
// retry identically. Both properties must hold at once: the message travels
// (errors.As finds a ToolInputError, which the dispatcher renders) AND the
// original sentinel still matches (errors.Is), so callers keep their handling.
func TestHandleRunTrigger_RefusalIsLegibleAndStillMatchesTheSentinel(t *testing.T) {
	sentinel := errors.New("run_trigger is refused: this repo is not trusted; run `warden trust add`")
	deny := RunGate(func() error { return sentinel })

	_, err := handleRunTrigger(&fakeFacade{}, deny, newRegistry(), RunTriggerInput{Hook: "pre-push"})
	if err == nil {
		t.Fatal("expected a refusal")
	}
	if !errors.Is(err, sentinel) {
		t.Errorf("the original error must stay matchable with errors.Is, got %v", err)
	}
	var inputErr *mcp.ToolInputError
	if !errors.As(err, &inputErr) {
		t.Fatal("the refusal must carry a ToolInputError so the dispatcher shows its message rather than 'internal error'")
	}
	if !strings.Contains(inputErr.Message, "not trusted") {
		t.Errorf("the actionable detail must survive, got %q", inputErr.Message)
	}
}

// errVisible must be safe to apply unconditionally at a call site.
func TestErrVisible_NilStaysNil(t *testing.T) {
	if err := errVisible(nil); err != nil {
		t.Errorf("errVisible(nil) = %v, want nil", err)
	}
}

// The provenance tools are pure reads. They must be reachable without the trust
// opt-in that run_trigger requires, because that checkpoint exists to stop
// arbitrary shell from an untrusted .warden.yaml — and reading a note cannot do
// that. A refusing gate must not make them unavailable.
func TestProvenanceTools_DoNotConsultTheRunGate(t *testing.T) {
	refuse := RunGate(func() error { return errors.New("untrusted repo") })
	srv := NewServer(&fakeFacade{}, "1.2.3", refuse)
	if srv == nil {
		t.Fatal("NewServer returned nil")
	}
	// The handlers take no gate argument at all — that is the structural
	// guarantee. Exercise them to confirm they answer regardless.
	f := &fakeFacade{verify: ProvenanceRecord{Validated: true}}
	if _, err := handleVerify(f, VerifyInput{}); err != nil {
		t.Errorf("verify must answer under a refusing gate: %v", err)
	}
	if _, err := handleDoctor(f, BranchInput{}); err != nil {
		t.Errorf("doctor must answer under a refusing gate: %v", err)
	}
	if _, err := handleAudit(f, BranchInput{}); err != nil {
		t.Errorf("audit must answer under a refusing gate: %v", err)
	}
	if _, err := handleVerifyRange(f, VerifyRangeInput{Base: "origin/main"}); err != nil {
		t.Errorf("verify_range must answer under a refusing gate: %v", err)
	}
}

// A profiled note's signed observations reach the agent as recorded; an
// unprofiled note's output has none of the keys, so existing consumers see
// exactly what they saw before.
func TestHandleVerify_ProjectsProfileObservations(t *testing.T) {
	ref := domain.ProfileRef{Name: "strict", Version: 1, Digest: "d"}
	obs := map[domain.StepName]domain.StepObservation{domain.StepReview: {Outcome: domain.StepSkipped}}
	appr := &domain.ApprovalRef{Required: true, Channel: domain.ApprovalAuto, Principal: "warden-auto"}
	f := &fakeFacade{verify: ProvenanceRecord{Validated: true, Record: &domain.RunRecord{
		RunID: "run-1", Profile: &ref, StepOutcomes: obs, Approval: appr,
	}}}
	out, err := handleVerify(f, VerifyInput{Commit: "abc"})
	if err != nil {
		t.Fatal(err)
	}
	if out.Profile == nil || *out.Profile != ref || out.StepOutcomes[domain.StepReview].Outcome != domain.StepSkipped || out.Approval != appr {
		t.Errorf("profile observations not projected: %+v", out)
	}

	f = &fakeFacade{verify: ProvenanceRecord{Validated: true, Record: &domain.RunRecord{RunID: "run-2"}}}
	out, err = handleVerify(f, VerifyInput{Commit: "abc"})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"profile", "step_outcomes", "approval"} {
		if strings.Contains(string(raw), key) {
			t.Errorf("unprofiled verify output carries %q: %s", key, raw)
		}
	}
}

// min_profile is parsed at the boundary: a valid one reaches the facade, an
// unknown one is refused rather than dropped.
func TestHandleVerifyRange_MinProfile(t *testing.T) {
	f := &fakeFacade{}
	if _, err := handleVerifyRange(f, VerifyRangeInput{Base: "origin/main", MinProfile: "strict@1"}); err != nil {
		t.Fatalf("handleVerifyRange: %v", err)
	}
	if got := f.rangeVerifyArg.opts.MinProfiles; len(got) != 1 || got[0].String() != "strict@1" {
		t.Errorf("min profiles = %v, want strict@1", got)
	}
	if _, err := handleVerifyRange(&fakeFacade{}, VerifyRangeInput{Base: "origin/main", MinProfile: "paranoid"}); err == nil {
		t.Error("an unknown min_profile must be an error, never ignored")
	}
	f = &fakeFacade{}
	if _, err := handleVerifyRange(f, VerifyRangeInput{Base: "origin/main"}); err != nil || len(f.rangeVerifyArg.opts.MinProfiles) != 0 {
		t.Errorf("no min_profile asks for none: %v %v", err, f.rangeVerifyArg.opts.MinProfiles)
	}
}

// An affected-scope note reaches the agent as refused for its scope, with the
// signed scope and full_scope=false. full_scope is always present, so an agent
// never reads "full" into a missing key, and a commit with no note is not full.
func TestHandleVerify_ProjectsScope(t *testing.T) {
	scope := &domain.RunScope{Version: 1, Kind: domain.SelectionAffected, Workspaces: []string{"a", "b"}}
	f := &fakeFacade{verify: ProvenanceRecord{ScopeRefused: true, Trusted: true, Record: &domain.RunRecord{RunID: "run-1", Scope: scope}}}
	out, err := handleVerify(f, VerifyInput{Commit: "abc"})
	if err != nil {
		t.Fatal(err)
	}
	if out.Validated || !out.ScopeRefused || out.FullScope || out.Scope != scope {
		t.Errorf("affected scope not projected: %+v", out)
	}

	for name, rec := range map[string]*domain.RunRecord{"unscoped note": {RunID: "run-2"}, "no note": nil} {
		f = &fakeFacade{verify: ProvenanceRecord{Validated: rec != nil, Record: rec}}
		out, err = handleVerify(f, VerifyInput{Commit: "abc"})
		if err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(out)
		if err != nil {
			t.Fatal(err)
		}
		want := `"full_scope":` + map[bool]string{true: "true", false: "false"}[rec != nil]
		if !strings.Contains(string(raw), want) || strings.Contains(string(raw), `"scope"`) {
			t.Errorf("%s: output %s, want %s and no scope", name, raw, want)
		}
	}
}
