package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"go.klarlabs.de/warden/internal/application"
	"go.klarlabs.de/warden/internal/domain"
	"go.klarlabs.de/warden/internal/service"
)

func TestParseRunArgs_MergeResult(t *testing.T) {
	opts, err := parseRunArgs([]string{"--merge-result", "origin/main"})
	if err != nil || opts.mergeResult != "origin/main" {
		t.Fatalf("got %+v, %v", opts, err)
	}
	if opts, err = parseRunArgs([]string{"--merge-result=upstream/release/1.x"}); err != nil || opts.mergeResult != "upstream/release/1.x" {
		t.Fatalf("got %+v, %v", opts, err)
	}
	for _, bad := range [][]string{
		{"--merge-result"},
		{"--merge-result", "main"}, // no remote
		{"--proof-key", "equivalent"},
	} {
		if _, err := parseRunArgs(bad); err == nil {
			t.Errorf("%v: want an error", bad)
		}
	}
}

// Up to date: nothing to attest, exit 0. A conflict: nothing attested, exit 1.
func TestCmdRun_MergeResultUpToDateAndConflict(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell check")
	}
	t.Setenv("WARDEN_CONFIG_DIR", t.TempDir())
	dir := repoWithConfig(t, "steps: { pre_push: [probe] }\ncommands: { probe: 'true' }\nrules: []\nnotify: false\n")
	gitIn(t, dir, "branch", "-M", "main")
	gitIn(t, dir, "add", ".warden.yaml")
	gitIn(t, dir, "commit", "--no-verify", "-m", "adopt")
	remote := t.TempDir()
	gitIn(t, remote, "init", "--bare")
	gitIn(t, dir, "remote", "add", "origin", remote)
	gitIn(t, dir, "push", "--no-verify", "origin", "main")
	gitIn(t, dir, "checkout", "-b", "feature")
	writeAndCommit(t, dir, "shared.txt", "the feature's\n", "H")

	var out, errb bytes.Buffer
	if code := cmdRun([]string{"pre-push", "--merge-result", "origin/main"}, &out, &errb); code != 0 ||
		!strings.Contains(out.String(), "already contains origin/main") {
		t.Fatalf("up to date: exit %d\n%s%s", code, out.String(), errb.String())
	}

	gitIn(t, dir, "checkout", "main")
	writeAndCommit(t, dir, "shared.txt", "main's\n", "B")
	gitIn(t, dir, "push", "--no-verify", "origin", "main")
	gitIn(t, dir, "checkout", "feature")
	out.Reset()
	if code := cmdRun([]string{"pre-push", "--merge-result", "origin/main"}, &out, &errb); code != 1 ||
		!strings.Contains(out.String(), "conflicts") {
		t.Fatalf("conflict: exit %d\n%s%s", code, out.String(), errb.String())
	}
	if refs := gitOut(t, dir, "for-each-ref", "refs/warden/merge/"); refs != "" {
		t.Fatalf("a conflict published a merge result: %s", refs)
	}
}

func TestCmdRun_MergeResultIsForPrePush(t *testing.T) {
	repoWithConfig(t, "")
	var out, errb bytes.Buffer
	if code := cmdRun([]string{"pre-commit", "--merge-result", "origin/main"}, &out, &errb); code != 2 {
		t.Fatalf("exit %d, want 2\n%s", code, errb.String())
	}
}

func TestCmdVerify_EquivalentKeyInvocations(t *testing.T) {
	repoWithConfig(t, "")
	for _, args := range [][]string{
		{"--proof-key", "equivalent"}, // no pinned key: the roster is the checkout's
		{"--proof-key", "equivalent", "--key", "abc", "--branch", "main"},
		{"--proof-key", "equivalent", "--key", "abc", "--runner", "kiln"},
		{"--proof-key", "equivalent", "--key", "abc", "--range", "a..b"},
		{"--proof-key", "equivalent", "--key", "abc", "--allow-external"},
		{"--proof-key", "equivalent", "--key", "abc", "--min-profile", "strict"},
		{"--exclude", "abc"}, // only means something under the equivalent key
	} {
		var out, errb bytes.Buffer
		if code := cmdVerify(args, &out, &errb); code != 2 {
			t.Errorf("%v: exit %d, want 2\n%s%s", args, code, out.String(), errb.String())
		}
	}
}

// End to end on a real repository, without WARDEN_E2E: H is the pushed PR
// head and main has moved on. The gate run with --merge-result gates and
// publishes M', the merge update-branch makes, and nothing else. The forge's merge C, which
// differs from M' only in its metadata, verifies through M' under the
// equivalent key, and only under it.
func TestMergeResult_ProveThenVerifyOnARealRepository(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell check")
	}
	t.Setenv("WARDEN_CONFIG_DIR", t.TempDir())
	dir := repoWithConfig(t, "steps: { pre_push: [probe] }\ncommands: { probe: 'true' }\nrules: []\nnotify: false\n")
	gitIn(t, dir, "branch", "-M", "main")
	gitIn(t, dir, "add", ".warden.yaml")
	gitIn(t, dir, "commit", "--no-verify", "-m", "adopt")
	remote := t.TempDir()
	gitIn(t, remote, "init", "--bare")
	gitIn(t, dir, "remote", "add", "origin", remote)
	gitIn(t, dir, "push", "--no-verify", "origin", "main")

	gitIn(t, dir, "checkout", "-b", "feature")
	writeAndCommit(t, dir, "feature.txt", "the change\n", "H")
	h := strings.TrimSpace(gitOut(t, dir, "rev-parse", "HEAD"))
	gitIn(t, dir, "push", "--no-verify", "origin", "feature")
	gitIn(t, dir, "checkout", "main")
	writeAndCommit(t, dir, "main.txt", "main moved on\n", "B")
	b := strings.TrimSpace(gitOut(t, dir, "rev-parse", "HEAD"))
	gitIn(t, dir, "push", "--no-verify", "origin", "main")
	gitIn(t, dir, "checkout", "feature")

	var out, errb bytes.Buffer
	code := cmdRun([]string{"pre-push", "--merge-result", "origin/main"}, &out, &errb)
	if code != 0 {
		t.Fatalf("gate: exit %d, want 0\n%s\n%s", code, out.String(), errb.String())
	}
	if got := strings.TrimSpace(gitOut(t, dir, "rev-parse", "HEAD")); got != h {
		t.Fatalf("HEAD moved to %s", got)
	}
	if got := strings.TrimSpace(gitOut(t, remote, "rev-parse", "refs/heads/feature")); got != h {
		t.Fatalf("the branch moved on the remote: %s", got)
	}
	if strings.Contains(gitOut(t, dir, "notes", "--ref=warden", "list"), " "+h) {
		t.Fatal("H was gated again: a merge-result run gates only the merge result")
	}
	if !strings.Contains(out.String(), "merge result ") || !strings.Contains(out.String(), " attested") {
		t.Fatalf("no merge result reported:\n%s", out.String())
	}
	m := strings.TrimSpace(gitOut(t, dir, "for-each-ref", "--format=%(objectname)", "refs/warden/merge/"))
	if len(m) != 40 {
		t.Fatalf("want exactly one merge ref, got %q", m)
	}
	if parents := strings.Fields(gitOut(t, dir, "rev-list", "--parents", "-n", "1", m)); len(parents) != 3 || parents[1] != h || parents[2] != b {
		t.Fatalf("M' %s parents %v; want [H B]", m, parents)
	}
	if !strings.Contains(out.String(), m[:12]) {
		t.Fatalf("the report does not name M' %s:\n%s", m[:12], out.String())
	}

	// The forge's update-branch.
	gitIn(t, dir, "merge", "--no-ff", "--no-verify", "-m", "Merge pull request: update branch", "origin/main")
	c := strings.TrimSpace(gitOut(t, dir, "rev-parse", "HEAD"))
	key := signerFingerprint(t)
	verify := func(args ...string) (int, verifyExport) {
		t.Helper()
		var out, errb bytes.Buffer
		code := cmdVerify(append([]string{"--commit", c, "--json", "--key", key}, args...), &out, &errb)
		var exp verifyExport
		if err := json.Unmarshal(out.Bytes(), &exp); err != nil {
			t.Fatalf("verify %v: %v\n%s\n%s", args, err, out.String(), errb.String())
		}
		return code, exp
	}
	if code, exp := verify(); code != 1 || exp.Validated {
		t.Fatalf("commit key: exit %d, %+v", code, exp)
	}
	code, exp := verify("--proof-key", "equivalent")
	if code != 0 || !exp.Validated || exp.ProofKey != string(domain.ProofKeyEquivalent) || exp.ProvenCommit != m || exp.Commit != c {
		t.Fatalf("equivalent key: exit %d, %+v", code, exp)
	}
	code, exp = verify("--proof-key", "equivalent", "--exclude", m)
	if code != 1 || exp.Validated || len(exp.TreeRefusals) != 1 || exp.TreeRefusals[0].Commit != m ||
		strings.Join(exp.TreeRefusals[0].Reasons, ";") != "excluded by the caller" {
		t.Fatalf("excluded M': exit %d, %+v", code, exp)
	}

	var human, errh bytes.Buffer
	if code := cmdVerify([]string{"--commit", c, "--key", key, "--proof-key", "equivalent"}, &human, &errh); code != 0 ||
		!strings.Contains(human.String(), "proven by "+m[:12]) {
		t.Fatalf("exit %d, output:\n%s%s", code, human.String(), errh.String())
	}
}

func writeAndCommit(t *testing.T, dir, name, body, msg string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	gitIn(t, dir, "add", name)
	gitIn(t, dir, "commit", "--no-verify", "-m", msg)
}

// A merge-result run is a pre-push run: the machine (a held lock, a missing
// toolchain) exits 75/78 as it would there, even when an error came with
// the run, and never reads as "the gate rejected the change".
func TestMergeResultExitCode(t *testing.T) {
	ran := func(outcome domain.Outcome, blocker domain.Blocker, provenance string) service.MergeResultOutcome {
		return service.MergeResultOutcome{Commit: "m", Run: application.RunResult{Outcome: outcome, Blocker: blocker, Provenance: provenance, AttestOnly: true}}
	}
	machine := errors.New("the run stopped")
	attested := ran(domain.OutcomePassed, domain.BlockerNone, "published")
	attested.Ref = "refs/warden/merge/m"
	cases := []struct {
		name string
		out  service.MergeResultOutcome
		err  error
		want int
	}{
		{"attested", attested, nil, 0},
		{"up to date", service.MergeResultOutcome{UpToDate: true}, nil, 0},
		{"conflict", service.MergeResultOutcome{Conflict: true}, nil, 1},
		{"rejected", ran(domain.OutcomeFailed, domain.BlockerNone, ""), nil, 1},
		{"lock held", ran(domain.OutcomeFailed, domain.BlockerContention, ""), nil, exitContention},
		{"lock held, with an error", ran(domain.OutcomeFailed, domain.BlockerContention, ""), machine, exitContention},
		{"toolchain missing, with an error", ran(domain.OutcomeFailed, domain.BlockerEnvironment, ""), machine, exitEnvironment},
		{"config cannot run, with an error", ran(domain.OutcomeFailed, domain.BlockerConfig, ""), machine, exitEnvironment},
		{"no run, an error", service.MergeResultOutcome{}, machine, 1},
		{"no run, the base unreachable", service.MergeResultOutcome{}, fmt.Errorf("%w: network down", service.ErrMergeBaseUnavailable), exitContention},
		{"no run, a detached HEAD", service.MergeResultOutcome{}, fmt.Errorf("%w: detached", service.ErrMergeResultCheckout), exitEnvironment},
		{"no run, another remote", service.MergeResultOutcome{}, fmt.Errorf("%w: upstream", service.ErrMergeResultUsage), 2},
		{"note not published", ran(domain.OutcomePassed, domain.BlockerNone, "missing"), nil, exitProvenanceIncomplete},
		{"note local only", ran(domain.OutcomePassed, domain.BlockerNone, "local"), nil, exitProvenanceIncomplete},
		{"merge ref not published", ran(domain.OutcomePassed, domain.BlockerNone, "published"), nil, exitProvenanceIncomplete},
	}
	for _, tc := range cases {
		if got := mergeResultExitCode(tc.out, tc.err); got != tc.want {
			t.Errorf("%s: exit %d, want %d", tc.name, got, tc.want)
		}
	}
}
