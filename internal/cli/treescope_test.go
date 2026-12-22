package cli

import (
	"bytes"
	"encoding/json"
	"io"
	"runtime"
	"strings"
	"testing"

	"go.klarlabs.de/warden/internal/domain"
)

func TestParseRunArgs_ProofKey(t *testing.T) {
	cases := []struct {
		args   []string
		key    domain.ProofKey
		runner string
		bad    bool
	}{
		{args: nil, key: domain.ProofKeyCommit},
		{args: []string{"--proof-key", "tree"}, bad: true}, // a tree scope needs a runner identity
		{args: []string{"--proof-key=commit"}, key: domain.ProofKeyCommit},
		{args: []string{"--proof-key", "tree", "--runner", "kiln/netrun"}, key: domain.ProofKeyTree, runner: "kiln/netrun"},
		{args: []string{"--proof-key=tree", "--runner=kiln/netrun"}, key: domain.ProofKeyTree, runner: "kiln/netrun"},
		{args: []string{"--proof-key"}, bad: true},
		{args: []string{"--proof-key", "branch"}, bad: true},
		{args: []string{"--runner"}, bad: true},
		{args: []string{"--runner", "kiln"}, bad: true}, // a runner identity binds only a tree scope
	}
	for _, c := range cases {
		opts, err := parseRunArgs(c.args)
		if c.bad {
			if err == nil {
				t.Errorf("%v: want an error", c.args)
			}
			continue
		}
		if err != nil {
			t.Errorf("%v: %v", c.args, err)
			continue
		}
		if opts.proofKey != c.key || opts.runner != c.runner {
			t.Errorf("%v: got %+v", c.args, opts)
		}
	}
}

func TestCmdRun_ProofKeyIsForPrePush(t *testing.T) {
	repoWithConfig(t, "")
	var out, errb bytes.Buffer
	if code := cmdRun([]string{"pre-commit", "--proof-key", "tree", "--runner", "r"}, &out, &errb); code != 2 {
		t.Fatalf("exit %d, want 2\n%s", code, errb.String())
	}
}

func TestCmdVerify_TreeKeyInvocations(t *testing.T) {
	repoWithConfig(t, "")
	for _, args := range [][]string{
		{"--proof-key", "bogus"},
		{"--proof-key", "tree", "--key", "abc"},                                        // no --branch
		{"--proof-key", "tree", "--branch", "main"},                                    // no pinned key: the roster is the checkout's
		{"--proof-key", "tree", "--branch", "main", "--key", "abc", "--range", "a..b"}, // single commit only
		{"--proof-key", "tree", "--branch", "main", "--key", "abc", "--allow-external"},
		{"--proof-key", "tree", "--branch", "main", "--key", "abc", "--min-profile", "strict"},
		{"--branch", "main"}, // only means something under the tree key
		{"--runner", "kiln"}, // likewise
		{"--exclude", "abc"}, // likewise
		{"--note-object", strings.Repeat("a", 40), "--key", "abc"},                                               // a pinned note is lent only under tree or equivalent
		{"--trusted-anchor", strings.Repeat("a", 40), "--key", "abc"},                                            // an anchor is judged only under tree or equivalent
		{"--proof-key", "tree", "--branch", "main", "--runner", "r", "--key", "abc", "--trusted-anchor", "main"}, // not an object id
		{"--proof-key", "equivalent", "--key", "abc", "--push-base", strings.Repeat("a", 40)},                    // the push diff is the tree key's alone
		{"--proof-key", "tree", "--branch", "main", "--runner", "r", "--key", "abc", "--push-base", "HEAD^"},     // not an object id
		{"--proof-key", "tree", "--branch", "main", "--runner", "r", "--key", "abc", "--note-object", "HEAD"},    // not an object id
		{"--proof-key", "commit", "--note-object", strings.Repeat("a", 40), "--key", "abc"},                      // the commit key judges the commit's own note
		{"--retired-key", "abc@" + strings.Repeat("a", 40), "--key", "abc"},                                      // #501: a pinned retired key is the proof keys' alone
		{"--proof-key", "tree", "--branch", "main", "--runner", "r", "--retired-key", "abc@main"},                // the bound must be a full commit id
		{"--proof-key", "equivalent", "--retired-key", "abc"},                                                    // no bound at all
		{"--proof-key", "equivalent", "--retired-key", "@" + strings.Repeat("a", 40)},                            // no key
	} {
		var out, errb bytes.Buffer
		if code := cmdVerify(args, &out, &errb); code != 2 {
			t.Errorf("%v: exit %d, want 2\n%s%s", args, code, out.String(), errb.String())
		}
	}
}

// End to end on a real repository, without WARDEN_E2E: a gate run asked for
// the tree key proves P; C, a new commit with P's tree, verifies through P's
// proof under the tree key, and only under it.
func TestTreeKey_ProveThenReuseOnARealRepository(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell check")
	}
	t.Setenv("WARDEN_CONFIG_DIR", t.TempDir())
	dir := repoWithConfig(t, "steps: { pre_push: [probe] }\ncommands: { probe: 'true' }\nrules: []\nnotify: false\n")
	gitIn(t, dir, "add", ".warden.yaml")
	gitIn(t, dir, "commit", "--no-verify", "-m", "P")
	p := strings.TrimSpace(gitOut(t, dir, "rev-parse", "HEAD"))
	branch := strings.TrimSpace(gitOut(t, dir, "rev-parse", "--abbrev-ref", "HEAD"))
	remote := t.TempDir()
	gitIn(t, remote, "init", "--bare")
	gitIn(t, dir, "remote", "add", "origin", remote)
	gitIn(t, dir, "push", "--no-verify", "origin", branch)

	var out, errb bytes.Buffer
	if code := cmdRun([]string{"pre-push", "--attest-only", "--proof-key", "tree", "--runner", "test-runner"}, &out, &errb); code != 0 {
		t.Fatalf("prove P: exit %d\n%s\n%s", code, out.String(), errb.String())
	}
	if strings.Contains(out.String(), "tree-scoped proof not recorded") {
		t.Fatalf("no tree scope written:\n%s", out.String())
	}
	gitIn(t, dir, "commit", "--allow-empty", "--no-verify", "-m", "C: same tree")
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

	// The default proof key: C is unverified, exactly as before.
	if code, exp := verify(); code != 1 || exp.Validated || exp.ProvenCommit != "" {
		t.Fatalf("commit key: exit %d, %+v", code, exp)
	}
	code, exp := verify("--proof-key", "tree", "--branch", branch, "--runner", "test-runner")
	if code != 0 || !exp.Validated || exp.ProofKey != "tree" || exp.ProvenCommit != p || exp.Commit != c {
		t.Fatalf("tree key: exit %d, %+v", code, exp)
	}
	// #460: the inputs read from refs are named, with where they came from;
	// pinned ones say "caller".
	if exp.PushBase == nil || exp.PushBase.Commit == "" || exp.PushBase.Source == "" {
		t.Errorf("tree key: push_base not reported: %+v", exp.PushBase)
	}
	_, exp = verify("--proof-key", "tree", "--branch", branch, "--runner", "test-runner", "--trusted-anchor", p, "--push-base", p)
	if exp.TrustedAnchor == nil || *exp.TrustedAnchor != (refInput{Commit: p, Source: "caller"}) {
		t.Errorf("pinned anchor: trusted_anchor = %+v, want P from the caller", exp.TrustedAnchor)
	}
	if exp.PushBase == nil || *exp.PushBase != (refInput{Commit: p, Source: "caller"}) {
		t.Errorf("pinned push base: push_base = %+v, want P from the caller", exp.PushBase)
	}
	// Another runner identity is another fingerprint.
	code, exp = verify("--proof-key", "tree", "--branch", branch, "--runner", "other")
	if code != 1 || exp.Validated || len(exp.TreeRefusals) != 1 || exp.TreeRefusals[0].Commit != p ||
		!strings.Contains(strings.Join(exp.TreeRefusals[0].Reasons, ";"), "runner") {
		t.Fatalf("other runner: exit %d, %+v", code, exp)
	}

	// A caller that ruled P out (kiln#216) gets no reuse from it, and the
	// refusal says it was the caller's.
	code, exp = verify("--proof-key", "tree", "--branch", branch, "--runner", "test-runner", "--exclude", p)
	if code != 1 || exp.Validated || len(exp.TreeRefusals) != 1 || exp.TreeRefusals[0].Commit != p ||
		strings.Join(exp.TreeRefusals[0].Reasons, ";") != "excluded by the caller" {
		t.Fatalf("excluded P: exit %d, %+v", code, exp)
	}

	// kiln#239: a pinned note object is the one judged, and is named back.
	// The ref may name another note for P; the answer is the object's.
	note := strings.TrimSpace(gitOut(t, dir, "notes", "--ref", "warden", "list", p))
	gitIn(t, dir, "update-ref", "-d", "refs/notes/warden")
	code, exp = verify("--proof-key", "tree", "--branch", branch, "--runner", "test-runner", "--note-object", note)
	if code != 0 || !exp.Validated || exp.ProvenCommit != p || exp.ProvenNote != note || !exp.ProvenNoteHashVerified {
		t.Fatalf("pinned note: exit %d, %+v", code, exp)
	}
	// The field kiln requires is in the JSON itself, by its wire name.
	var raw bytes.Buffer
	if code := cmdVerify([]string{"--commit", c, "--key", key, "--json", "--proof-key", "tree", "--branch", branch, "--runner", "test-runner", "--note-object", note}, &raw, io.Discard); code != 0 ||
		!strings.Contains(raw.String(), `"proven_note_hash_verified": true`) && !strings.Contains(raw.String(), `"proven_note_hash_verified":true`) {
		t.Fatalf("exit %d: no proven_note_hash_verified true in:\n%s", code, raw.String())
	}
	gitIn(t, dir, "notes", "--ref", "warden", "add", "-C", note, p)
	// #442: unpinned, the verdict names the note object it judged too: the
	// blob refs/notes/warden held for P when warden read it, hash-verified.
	if code, exp := verify("--proof-key", "tree", "--branch", branch, "--runner", "test-runner"); code != 0 || exp.ProvenNote != note || !exp.ProvenNoteHashVerified {
		t.Fatalf("unpinned: exit %d, proven_note %q (want %s) hash-verified %v", code, exp.ProvenNote, note, exp.ProvenNoteHashVerified)
	}
	var unpinned bytes.Buffer
	if code := cmdVerify([]string{"--commit", c, "--key", key, "--proof-key", "tree", "--branch", branch, "--runner", "test-runner"}, &unpinned, io.Discard); code != 0 ||
		!strings.Contains(unpinned.String(), "judged note object "+note+", read from refs/notes/warden") {
		t.Fatalf("unpinned human output must name the note judged and where it was read:\n%s", unpinned.String())
	}
	var pinnedOut bytes.Buffer
	if code := cmdVerify([]string{"--commit", c, "--key", key, "--proof-key", "tree", "--branch", branch, "--runner", "test-runner", "--note-object", note}, &pinnedOut, io.Discard); code != 0 ||
		!strings.Contains(pinnedOut.String(), "judged note object "+note+", read from the object store") {
		t.Fatalf("pinned human output:\n%s", pinnedOut.String())
	}

	// The human output names the proven commit.
	var human, errh bytes.Buffer
	if code := cmdVerify([]string{"--commit", c, "--key", key, "--proof-key", "tree", "--branch", branch, "--runner", "test-runner"}, &human, &errh); code != 0 ||
		!strings.Contains(human.String(), "proven by "+p[:12]) {
		t.Fatalf("exit %d, output:\n%s%s", code, human.String(), errh.String())
	}
}

func signerFingerprint(t *testing.T) string {
	t.Helper()
	svc, err := newService(autoApprover{})
	if err != nil {
		t.Fatal(err)
	}
	pub, _ := svc.SigningKey()
	if pub == "" {
		t.Fatal("no signing key")
	}
	return domain.KeyFingerprint(pub)
}

// kiln reads `warden verify -h` to decide what this warden does (kiln#239):
// -note-object must be scoped to the keys it serves ("with --proof-key tree
// or equivalent:") and must state that the object is hash-verified, so kiln
// can refuse to lend a proof through a warden that would judge whatever
// bytes the object store serves under the id. Changing either phrase breaks
// that contract; this test is the reminder.
func TestVerifyUsage_NoteObjectStatesItIsHashVerified(t *testing.T) {
	var out, errb bytes.Buffer
	cmdVerify([]string{"-h"}, &out, &errb)
	usage := out.String() + errb.String()
	_, after, ok := strings.Cut(usage, "  -note-object string\n")
	if !ok {
		t.Fatalf("no -note-object flag in:\n%s", usage)
	}
	desc, _, _ := strings.Cut(after, "\n  -")
	desc = strings.Join(strings.Fields(desc), " ")
	if !strings.HasPrefix(desc, "with --proof-key tree or equivalent:") {
		t.Errorf("-note-object no longer opens with the keys it serves: %q", desc)
	}
	if !strings.Contains(desc, "hash-verified") {
		t.Errorf("-note-object no longer states the object is hash-verified: %q", desc)
	}
}

// kiln#216/#260: kiln sends -exclude on a tree-keyed verify only when its
// usage scopes it to the tree key, so one flag serves both keys and says so.
func TestVerifyUsage_ExcludeServesTreeAndEquivalent(t *testing.T) {
	var out, errb bytes.Buffer
	cmdVerify([]string{"-h"}, &out, &errb)
	usage := out.String() + errb.String()
	_, after, ok := strings.Cut(usage, "  -exclude string\n")
	if !ok {
		t.Fatalf("no -exclude flag in:\n%s", usage)
	}
	desc, _, _ := strings.Cut(after, "\n  -")
	desc = strings.Join(strings.Fields(desc), " ")
	if !strings.HasPrefix(desc, "with --proof-key tree or equivalent:") {
		t.Errorf("-exclude does not open with the keys it serves: %q", desc)
	}
	if strings.Count(usage, "  -exclude ") != 1 {
		t.Errorf("want exactly one -exclude flag:\n%s", usage)
	}
}
