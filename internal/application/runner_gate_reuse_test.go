package application

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"go.klarlabs.de/warden/internal/domain"
)

// memPasses is a GatePasses that keeps one pass in memory and matches it the
// way the signed store does on the query and the age. The store's own checks
// (signature, binary, version) are covered in the cache package.
type memPasses struct {
	pass  *domain.GatePass
	saves int
}

func (m *memPasses) Lookup(q domain.GatePassQuery, now time.Time) (domain.GatePass, bool) {
	if m.pass == nil {
		return domain.GatePass{}, false
	}
	p := *m.pass
	age := now.Sub(p.CreatedAt)
	if p.Commit != q.Commit || p.Tree != q.Tree || p.Branch != q.Branch || p.Remote != q.Remote || p.PushURL != q.PushURL ||
		p.PushBase != q.PushBase || p.PolicyDigest != q.PolicyDigest || age < 0 || age > domain.GatePassTTL {
		return domain.GatePass{}, false
	}
	return p, true
}

func (m *memPasses) Save(p domain.GatePass) error {
	m.pass = &p
	m.saves++
	return nil
}

// reuseRig is a runner whose first pre-push passes and is left to git, with
// a gate-pass store and a note reader over the fake git's note.
type reuseRig struct {
	r      *Runner
	git    *fakeGit
	kernel *fakeKernel
	passes *memPasses
	blob   string
	noNote bool
	// url and urlErr are what the push URL digest reads.
	url    string
	urlErr error
	// foreign makes the note read back differ from the one the run wrote
	// (another run id): another writer in between.
	foreign bool
	// haveNote is set once the first gate wrote its note; the fake's own
	// wroteNote is then reset to see whether the retry writes one.
	haveNote bool
}

func newReuseRig(t *testing.T) *reuseRig {
	t.Helper()
	g := &fakeGit{root: t.TempDir(), branch: "main", head: "sha1", spanBase: "base1", wt: &fakeWorktree{dir: "/wt", headSHA: "sha1"}}
	k := &fakeKernel{outcomes: map[domain.StepName]domain.StepStatus{}}
	rig := &reuseRig{git: g, kernel: k, passes: &memPasses{}, blob: "blob1", url: "sha256:origin-url"}
	r := newRunner(t, g, k, fakeApprover{approve: true}, prePushCfg())
	r.Signer = newFakeSigner(t)
	// git's hook input names the tip: only a push git is making reuses.
	r.Settings.ExpectedPushTip = "sha1"
	r.Settings.PushTarget = r.Settings.Remote
	// The CLI's default proof key, as every real pre-push sets it.
	r.Settings.ProofKey = domain.ProofKeyCommit
	r.GatePasses = rig.passes
	r.PushURLDigest = func(string) (string, error) { return rig.url, rig.urlErr }
	r.ReadNoteOf = func(string) (*domain.RunRecord, string, error) {
		if (!g.wroteNote && !rig.haveNote) || rig.noNote {
			return nil, "", nil
		}
		rec := g.note
		if rig.foreign {
			rec.RunID = "run_other"
		}
		return &rec, rig.blob, nil
	}
	rig.r = r
	return rig
}

// first runs the gate that passes; it must run steps and save a pass.
func (rig *reuseRig) first(t *testing.T) {
	t.Helper()
	res, err := rig.r.Run(context.Background(), domain.PrePush)
	if err != nil {
		t.Fatal(err)
	}
	if res.Outcome != domain.OutcomePassed || !res.GitCompletesPush || res.ReusedGate != nil {
		t.Fatalf("first push: outcome %s, git completes %v, reused %v", res.Outcome, res.GitCompletesPush, res.ReusedGate)
	}
	if len(rig.kernel.ran) == 0 {
		t.Fatal("the first push must run the steps")
	}
	if rig.passes.saves != 1 {
		t.Fatalf("a pass git completes must be saved once, saved %d", rig.passes.saves)
	}
	rig.kernel.ran = nil
	rig.haveNote = true
	rig.git.wroteNote, rig.git.notesPushed = false, false
}

// second runs the retry and reports whether it reused the pass.
func (rig *reuseRig) second(t *testing.T) (RunResult, bool) {
	t.Helper()
	note := rig.git.note
	res, err := rig.r.Run(context.Background(), domain.PrePush)
	if err != nil {
		t.Fatal(err)
	}
	reused := res.ReusedGate != nil
	if reused != (len(rig.kernel.ran) == 0) {
		t.Fatalf("reused %v but ran %v", reused, rig.kernel.ran)
	}
	if reused && (rig.git.wroteNote || rig.git.note.Signature != note.Signature) {
		t.Fatal("a reused gate must not write a note")
	}
	return res, reused
}

// ADR 0016 §1.3: the retry of a push whose gate passed runs no step, writes
// no note, publishes the notes again and leaves the push to git.
func TestGateReuse_ASecondPushOfTheSamePushReusesThePass(t *testing.T) {
	rig := newReuseRig(t)
	rig.first(t)
	res, reused := rig.second(t)
	if !reused {
		t.Fatalf("the same push must reuse the pass: %+v", res)
	}
	if res.Outcome != domain.OutcomePassed || !res.GitCompletesPush || res.Provenance != "published" {
		t.Fatalf("outcome %s, git completes %v, provenance %q", res.Outcome, res.GitCompletesPush, res.Provenance)
	}
	if !rig.git.notesPushed {
		t.Error("a reused gate must publish the notes again")
	}
	if rig.git.pushed {
		t.Error("warden must leave the push to git")
	}
	if !strings.Contains(res.Message, "reused, no steps run") || !strings.Contains(res.Message, "blob1") {
		t.Errorf("message %q must say the pass was reused and name the note", res.Message)
	}
	if res.ReusedGate.Commit != "sha1" || res.ReusedGate.NoteBlob != "blob1" {
		t.Errorf("reused gate = %+v", res.ReusedGate)
	}
}

// A notes push that failed with the transport is retried by the reuse.
func TestGateReuse_RetriesANotesPushThatFailed(t *testing.T) {
	rig := newReuseRig(t)
	rig.git.pushNotesErr = errTest("connection lost")
	res, err := rig.r.Run(context.Background(), domain.PrePush)
	if err != nil {
		t.Fatal(err)
	}
	if res.Provenance != "local" || rig.passes.saves != 1 {
		t.Fatalf("a written but unpublished note still saves the pass: provenance %q, saves %d", res.Provenance, rig.passes.saves)
	}
	rig.kernel.ran, rig.git.pushNotesErr = nil, nil
	rig.haveNote, rig.git.wroteNote = true, false
	res, reused := rig.second(t)
	if !reused || res.Provenance != "published" || !rig.git.notesPushed {
		t.Fatalf("the retry must reuse and publish the note: reused %v, provenance %q", reused, res.Provenance)
	}
}

// ADR 0016 §1.2 and §6: anything but exactly the same push, the same note
// and a full first-hand gate of this machine runs the gate again.
func TestGateReuse_AnythingElseRunsTheGate(t *testing.T) {
	for name, change := range map[string]func(*testing.T, *reuseRig){
		"the remote branch moved":       func(_ *testing.T, rig *reuseRig) { rig.git.spanBase = "base2" },
		"the remote's push URL changed": func(_ *testing.T, rig *reuseRig) { rig.url = "sha256:another-url" },
		"the push URL cannot be read":   func(_ *testing.T, rig *reuseRig) { rig.urlErr = errTest("no such remote") },
		"the policy changed": func(_ *testing.T, rig *reuseRig) {
			cfg := prePushCfg()
			cfg.Commands = map[string]string{"test": "go test ./..."}
			rig.r.Configs = fakeConfigs{cfg: cfg}
		},
		"another tree": func(_ *testing.T, rig *reuseRig) {
			rig.git.trees = map[string]string{"sha1": "tree-other"}
		},
		"older than an hour": func(_ *testing.T, rig *reuseRig) {
			rig.r.Now = func() time.Time { return time.Unix(0, 0).UTC().Add(domain.GatePassTTL + time.Second) }
		},
		"the note blob changed": func(_ *testing.T, rig *reuseRig) { rig.blob = "blob2" },
		"the note is gone":      func(_ *testing.T, rig *reuseRig) { rig.noNote = true },
		"another signer":        func(t *testing.T, rig *reuseRig) { rig.r.Signer = newFakeSigner(t) },
		"an unsigned note":      func(_ *testing.T, rig *reuseRig) { rig.git.note.Signature = "" },
		"a re-attested note": func(_ *testing.T, rig *reuseRig) {
			rig.git.note.ReattestedFrom = "sha0"
			rig.r.sign(&rig.git.note)
		},
		"an external-run note": func(_ *testing.T, rig *reuseRig) {
			rig.git.note.ExternalRun = &domain.ExternalRunRef{Provider: "github-actions", RunID: "1"}
			rig.r.sign(&rig.git.note)
		},
		"an affected-scope note": func(_ *testing.T, rig *reuseRig) {
			rig.git.note.Scope = &domain.RunScope{Version: 1, Kind: domain.SelectionAffected}
			rig.r.sign(&rig.git.note)
		},
		"a note for another commit": func(_ *testing.T, rig *reuseRig) {
			rig.git.note.CommitSHA = "sha9"
			rig.r.sign(&rig.git.note)
		},
		"a push nobody knows the target of":     func(_ *testing.T, rig *reuseRig) { rig.r.Settings.PushTarget = "" },
		"a push to another remote":              func(_ *testing.T, rig *reuseRig) { rig.r.Settings.PushTarget = "public" },
		"--attest-only":                         func(_ *testing.T, rig *reuseRig) { rig.r.Settings.AttestOnly = true },
		"run by hand, without git's hook input": func(_ *testing.T, rig *reuseRig) { rig.r.Settings.ExpectedPushTip = "" },
		"--proof-key tree":                      func(_ *testing.T, rig *reuseRig) { rig.r.Settings.ProofKey = domain.ProofKeyTree },
		"a runner id":                           func(_ *testing.T, rig *reuseRig) { rig.r.Settings.RunnerID = "kiln-box-1" },
		"the push now rewrites history": func(_ *testing.T, rig *reuseRig) {
			rig.git.rewritesHistory = true
			cfg := prePushCfg()
			cfg.Push = &domain.PushConfig{Force: domain.ForceLease}
			rig.r.Configs = fakeConfigs{cfg: cfg}
		},
	} {
		t.Run(name, func(t *testing.T) {
			rig := newReuseRig(t)
			rig.first(t)
			change(t, rig)
			if res, reused := rig.second(t); reused {
				t.Fatalf("%s must run the gate, reused %+v", name, res.ReusedGate)
			}
		})
	}
}

// A push warden itself performs (a step rewrote the branch) saves no pass:
// that push is not git's, and not what a transport failure leaves behind.
func TestGateReuse_NoPassWhenAStepRewroteTheBranch(t *testing.T) {
	rig := newReuseRig(t)
	rig.git.wt = &fakeWorktree{dir: "/wt", headSHA: "sha2"}
	res, err := rig.r.Run(context.Background(), domain.PrePush)
	if err != nil {
		t.Fatal(err)
	}
	if res.GitCompletesPush {
		t.Fatal("a rewritten branch must not be left to git")
	}
	if rig.passes.saves != 0 {
		t.Fatalf("a push warden performed saved %d passes", rig.passes.saves)
	}
}

type errTest string

func (e errTest) Error() string { return string(e) }

// #533 review, point 1: the note and the pass are bound to the commit the
// gate checked. A commit that lands in the checkout after the checks gets
// neither, and git's push is stopped.
func TestGateReuse_ACommitAfterTheChecksGetsNoNoteAndNoPass(t *testing.T) {
	rig := newReuseRig(t)
	rig.git.headAfterFF = "sha9"
	_, err := rig.r.Run(context.Background(), domain.PrePush)
	if !errors.Is(err, ErrBranchMoved) {
		t.Fatalf("want ErrBranchMoved, got %v", err)
	}
	if rig.git.wroteNote || rig.git.notesPushed || rig.git.pushed || rig.passes.saves != 0 {
		t.Fatalf("wrote a note %v, pushed notes %v, pushed %v, saved %d passes",
			rig.git.wroteNote, rig.git.notesPushed, rig.git.pushed, rig.passes.saves)
	}
}

// #533 review, point 6: the pass names the note this run wrote. A note that
// is another run's by the time it is read back gets no pass.
func TestGateReuse_NoPassForANoteThisRunDidNotWrite(t *testing.T) {
	rig := newReuseRig(t)
	rig.foreign = true
	if _, err := rig.r.Run(context.Background(), domain.PrePush); err != nil {
		t.Fatal(err)
	}
	if rig.passes.saves != 0 {
		t.Fatalf("saved %d passes for a note this run did not write", rig.passes.saves)
	}
}

// #533 review, point 4: a cancelled run never lets the push through on a
// reused pass, whether it is cancelled before the reuse or while it
// publishes.
func TestGateReuse_ACancelledRunDoesNotPass(t *testing.T) {
	t.Run("before", func(t *testing.T) {
		rig := newReuseRig(t)
		rig.first(t)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		res, err := rig.r.Run(ctx, domain.PrePush)
		if err != nil || res.ReusedGate != nil || res.Outcome == domain.OutcomePassed || rig.git.notesPushed {
			t.Fatalf("a cancelled run must abort: outcome %s, reused %+v, notes pushed %v, err %v",
				res.Outcome, res.ReusedGate, rig.git.notesPushed, err)
		}
	})
	t.Run("while publishing", func(t *testing.T) {
		rig := newReuseRig(t)
		rig.first(t)
		ctx, cancel := context.WithCancel(context.Background())
		rig.git.afterPushNotes = cancel
		res, err := rig.r.Run(ctx, domain.PrePush)
		if err != nil || res.Outcome != domain.OutcomeAborted || res.GitCompletesPush {
			t.Fatalf("a run cancelled while publishing must abort, got %s (git completes %v), err %v", res.Outcome, res.GitCompletesPush, err)
		}
	})
}

// #533 review, point 3: strict@1 judges this push's signals. A commit that
// passed without a declared agent and is pushed again from an agent's
// environment runs the gate, which then requires the trace.
func TestGateReuse_StrictJudgesThisPushsAgentSignals(t *testing.T) {
	r, git := authorshipRun(t, "strict", nil, nil, false)
	passes := &memPasses{}
	r.GatePasses = passes
	r.PushURLDigest = func(string) (string, error) { return "sha256:origin-url", nil }
	r.Settings.ExpectedPushTip = "sha1"
	r.Settings.ProofKey = domain.ProofKeyCommit
	haveNote := false
	r.ReadNoteOf = func(string) (*domain.RunRecord, string, error) {
		if !git.wroteNote && !haveNote {
			return nil, "", nil
		}
		rec := git.note
		return &rec, "blob1", nil
	}
	if _, err := r.Run(context.Background(), domain.PrePush); err != nil {
		t.Fatal(err)
	}
	if passes.saves != 1 {
		t.Fatalf("the first push must save a pass, saved %d", passes.saves)
	}
	haveNote, git.wroteNote = true, false
	r.Environ = func() []string { return []string{"CLAUDE_CODE_CHILD_SESSION=1"} }
	res, err := r.Run(context.Background(), domain.PrePush)
	if res.ReusedGate != nil {
		t.Fatal("a push from an agent's environment reused a pass without the required trace")
	}
	if !errors.Is(err, ErrAgentTraceRequired) {
		t.Fatalf("the gate must run and require the trace, got %v", err)
	}
}

// #533 review, point 9: a reused push's status describes the note's own
// steps and says it was reused; a step the note records as skipped is not
// shown as run.
func TestGateReuse_StatusDescribesTheNotesSteps(t *testing.T) {
	rec := &domain.RunRecord{StepsRun: []domain.StepName{"review", "test"},
		StepOutcomes: map[domain.StepName]domain.StepObservation{"review": {Outcome: domain.StepSkipped}, "test": {Outcome: domain.StepExecuted}}}
	got := reusedStatusDescription(rec)
	if !strings.Contains(got, "reused") || !strings.Contains(got, "review: skipped") {
		t.Fatalf("description %q must say reused and name the skipped step", got)
	}
	if got := reusedStatusDescription(&domain.RunRecord{StepsRun: []domain.StepName{"test"}}); strings.Contains(got, "(test") {
		t.Fatalf("without recorded outcomes the steps must not be listed as run: %q", got)
	}
	rig := newReuseRig(t)
	cfg := prePushCfg()
	cfg.Status = domain.StatusConfig{Enabled: boolPtr(true)}
	rig.r.Configs = fakeConfigs{cfg: cfg}
	forge := &fakeForge{available: true}
	rig.r.Forge = forge
	rig.first(t)
	forge.statuses = nil
	if _, reused := rig.second(t); !reused {
		t.Fatal("the same push must reuse the pass")
	}
	if len(forge.statuses) != 1 || !strings.Contains(forge.statuses[0].description, "reused") || forge.statuses[0].state != StatusSuccess {
		t.Fatalf("statuses = %+v", forge.statuses)
	}
}

// countingApprover approves and counts how often it was asked.
type countingApprover struct{ asked *int }

func (a countingApprover) Approve(context.Context, ApprovalRequest) (Decision, error) {
	*a.asked++
	return Decision{Approved: true, Principal: "test"}, nil
}

// #533 review, point 10: an approval given for the first push also counts
// for its retry within the hour; the retry does not ask again.
func TestGateReuse_TheFirstPushsApprovalCountsForItsRetry(t *testing.T) {
	rig := newReuseRig(t)
	asked := 0
	rig.r.Approver = countingApprover{asked: &asked}
	rig.r.Configs = fakeConfigs{cfg: approvalCfg()}
	rig.first(t)
	if asked != 1 {
		t.Fatalf("the first push must ask for approval once, asked %d", asked)
	}
	if _, reused := rig.second(t); !reused {
		t.Fatal("the same push must reuse the pass")
	}
	if asked != 1 {
		t.Fatalf("the retry asked for approval again (%d)", asked)
	}
}
