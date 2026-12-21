package service

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"go.klarlabs.de/warden/internal/domain"
)

// ADR 0013 §1-§4, end to end through the real runner: P is proven by a
// tree-keyed run; C, its squash on main, is re-attested by re-running only
// the commit-scoped step (the commit-message lint) against C.

const rerunConfig = `commands:
  test: "true"
  commit-msg: "git log -1 --format=%s | grep -qE '^(feat|fix|docs|chore)(\\(.+\\))?: '"
steps:
  pre_push: [test, commit-msg]
`

type rerunFixture struct {
	dir, p, c string
	svc       *Service
	keys      []string
}

// newRerunFixture proves P (unless proveP is false) and squashes it onto
// main as C with message msg.
func newRerunFixture(t *testing.T, config, msg string, files map[string]string, proveWithScope bool) *rerunFixture {
	t.Helper()
	return newRerunFixtureAfter(t, config, msg, nil, files, proveWithScope)
}

// newRerunFixtureAfter is newRerunFixture whose feature branch first
// commits pushed, recorded as origin/feature, so P's run measures only the
// files of its own last push (kiln#276's shape).
func newRerunFixtureAfter(t *testing.T, config, msg string, pushed, files map[string]string, proveWithScope bool) *rerunFixture {
	t.Helper()
	dir, svc := newRepoSvc(t)
	commitConfig(t, dir, config, "chore: adopt warden")
	trunk := gitIn(t, dir, "rev-parse", "--abbrev-ref", "HEAD")
	gitIn(t, dir, "checkout", "-q", "-b", "feature")
	writeAll := func(m map[string]string) {
		for name, body := range m {
			path := filepath.Join(dir, name)
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
			gitIn(t, dir, "add", name)
		}
	}
	if pushed != nil {
		writeAll(pushed)
		gitIn(t, dir, "commit", "-q", "--no-verify", "-m", "feat: the earlier push")
		gitIn(t, dir, "update-ref", "refs/remotes/origin/feature", "HEAD")
	}
	if files == nil {
		files = map[string]string{"f.txt": "feature\n"}
	}
	writeAll(files)
	gitIn(t, dir, "commit", "-q", "--no-verify", "-m", "feat: add files")
	p := gitIn(t, dir, "rev-parse", "HEAD")

	saved := svc.runner.Settings
	svc.runner.Settings.AttestOnly, svc.runner.Settings.KeepNoteLocal = true, true
	if proveWithScope {
		svc.runner.Settings.ProofKey, svc.runner.Settings.RunnerID = domain.ProofKeyTree, "golden"
	}
	res, err := svc.runner.Run(context.Background(), domain.PrePush)
	svc.runner.Settings = saved
	if err != nil || res.Outcome != domain.OutcomePassed {
		t.Fatalf("prove P: %v %s", err, res.Outcome)
	}
	if rec, _ := svc.Repo().ReadNote(p); rec == nil || (proveWithScope && rec.TreeScope == nil) {
		t.Fatalf("P's note: %+v", rec)
	}

	gitIn(t, dir, "checkout", "-q", trunk)
	gitIn(t, dir, "merge", "-q", "--squash", "feature")
	gitIn(t, dir, "commit", "-q", "--no-verify", "-m", msg)
	c := gitIn(t, dir, "rev-parse", "HEAD")
	gitIn(t, dir, "update-ref", "refs/remotes/origin/main", c)
	gitIn(t, dir, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/main")
	pub, _ := svc.SigningKey()
	return &rerunFixture{dir: dir, p: p, c: c, svc: svc, keys: []string{domain.KeyFingerprint(pub)}}
}

func TestReattest_RerunsTheCommitScopedStepsAndWritesAProof(t *testing.T) {
	f := newRerunFixture(t, rerunConfig, "feat: squashed", nil, true)
	res, err := f.svc.ReattestWith(f.c, ReattestOptions{Runner: "golden"})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Wrote || res.Refused || res.Source != f.p {
		t.Fatalf("want C re-attested from P with the re-run, got %+v", res)
	}
	note, _ := f.svc.Repo().ReadNote(f.c)
	if note == nil || !slices.Equal(note.Rechecked, []domain.StepName{"commit-msg"}) || !slices.Equal(note.StepsRun, []domain.StepName{"commit-msg"}) {
		t.Fatalf("note: %+v", note)
	}
	if note.CarriedOriginal == nil || note.SourceNote == "" || note.RecheckScope == nil || note.RecheckBase == "" || note.CoversFrom != "" {
		t.Fatalf("the composed fields are incomplete: %+v", note)
	}
	v, err := f.svc.Verify(f.c, f.keys...)
	if err != nil {
		t.Fatal(err)
	}
	if !v.Validated {
		t.Fatalf("verify refused the rechecked note: %q", v.RecheckWhy)
	}
}

func TestReattest_RerunRefusals(t *testing.T) {
	for _, tc := range []struct {
		name, msg, runner string
		config            string
		pushed, files     map[string]string
		scope             bool
		want              string
	}{
		{name: "the commit-scoped step fails on C", msg: "squashed everything", runner: "golden", scope: true, want: "commit-msg"},
		{name: "no runner declared", msg: "feat: squashed", runner: "", scope: true, want: "--runner"},
		{name: "another runner", msg: "feat: squashed", runner: "laptop", scope: true, want: "runner"},
		{name: "P proven without a tree scope", msg: "feat: squashed", runner: "golden", scope: false, want: "tree scope"},
		{name: "C requires a step P never ran", msg: "feat: squashed", runner: "golden", scope: true, want: "scan",
			config: strings.Replace(rerunConfig, "commands:\n", "commands:\n  scan: \"true\"\n", 1) +
				"rules:\n  - match: { paths: [\"risky/**\"] }\n    then: { steps: { pre_push: { add: [scan] } } }\n",
			pushed: map[string]string{"risky/x.txt": "x\n"}, files: map[string]string{"docs.md": "docs\n"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			config := tc.config
			if config == "" {
				config = rerunConfig
			}
			f := newRerunFixtureAfter(t, config, tc.msg, tc.pushed, tc.files, tc.scope)
			res, err := f.svc.ReattestWith(f.c, ReattestOptions{Runner: tc.runner})
			if err != nil {
				t.Fatal(err)
			}
			if res.Wrote || !res.Refused {
				t.Fatalf("want a refusal, got %+v", res)
			}
			if !slices.ContainsFunc(res.RecheckWhy, func(s string) bool { return strings.Contains(s, tc.want) }) {
				t.Errorf("RecheckWhy = %q, want a reason naming %q", res.RecheckWhy, tc.want)
			}
			if note, _ := f.svc.Repo().ReadNote(f.c); note != nil {
				t.Errorf("a refused re-attestation wrote a note: %+v", note)
			}
		})
	}
}

// ADR 0013 §5: under --proof-key tree (Kiln), a rechecked note on C is a
// proof only if the fingerprint this machine computes for C, with the
// caller's runner, equals the note's recheck_scope, as ADR 0010 §6 requires
// for any reuse. The commit key alone would accept it from any environment.
func TestVerifyTreeKeyed_RecheckedNoteNeedsThisMachinesFingerprint(t *testing.T) {
	f := newRerunFixture(t, rerunConfig, "feat: squashed", nil, true)
	if res, err := f.svc.ReattestWith(f.c, ReattestOptions{Runner: "golden"}); err != nil || !res.Wrote {
		t.Fatalf("reattest: %v %+v", err, res)
	}
	for _, tc := range []struct {
		runner string
		ok     bool
	}{{"golden", true}, {"laptop", false}} {
		t.Run(tc.runner, func(t *testing.T) {
			res, err := f.svc.VerifyTreeKeyed(f.c, TreeProofOptions{Branch: "main", Runner: tc.runner}, f.keys...)
			if err != nil {
				t.Fatal(err)
			}
			if res.Validated != tc.ok {
				t.Fatalf("validated = %v, want %v (refusal %q, recheck %q)", res.Validated, tc.ok, res.TreeRefusal, res.RecheckWhy)
			}
			if !tc.ok && (!strings.Contains(res.TreeRefusal, "recheck_scope") || !strings.Contains(res.TreeRefusal, "runner")) {
				t.Errorf("the refusal must name the recheck scope and what differs: %q", res.TreeRefusal)
			}
		})
	}
	// The plain commit key is unchanged: it judges the note by §5 without a
	// caller's environment.
	if v, _ := f.svc.Verify(f.c, f.keys...); !v.Validated {
		t.Fatalf("verify: %q", v.RecheckWhy)
	}
}
