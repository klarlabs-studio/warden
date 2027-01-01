package cli

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// attestedRepo is a repository whose HEAD carries a signed note, published to its
// remote, and the fingerprint that signed it.
func attestedRepo(t *testing.T) (dir, head, fingerprint string) {
	t.Helper()
	t.Setenv("WARDEN_CONFIG_DIR", t.TempDir())
	dir = gitRepo(t)
	writeConfig(t, dir, "commands:\n  unit: \"true\"\nsteps:\n  pre_push: [unit]\n")
	gitHere(t, "add", ".warden.yaml")
	gitHere(t, "commit", "--no-verify", "-m", "policy")
	bare := filepath.Join(t.TempDir(), "remote.git")
	gitHere(t, "init", "-q", "--bare", bare)
	gitHere(t, "remote", "add", "origin", bare)
	gitHere(t, "push", "-q", "--no-verify", "origin", "main")
	if code, out, errb := run("run", "pre-push", "--attest-only"); code != 0 {
		t.Fatalf("gate: %d %s%s", code, out, errb)
	}
	svc, err := newService(autoApprover{})
	if err != nil {
		t.Fatal(err)
	}
	head = gitHere(t, "rev-parse", "HEAD")
	rec, err := svc.Repo().ReadNote(head)
	if err != nil || rec == nil {
		t.Fatalf("no note: %v", err)
	}
	return dir, head, rec.SignerFingerprint()
}

// namePrograms sets every Git setting that names a program to one that leaves
// a mark, and returns what reads the marks.
func namePrograms(t *testing.T) func() string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the programs are shell scripts")
	}
	dir := t.TempDir()
	marks := filepath.Join(dir, "marks")
	program := func(name string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte("#!/bin/sh\necho "+name+" >> '"+marks+"'\nexit 1\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		return path
	}
	hooks := filepath.Join(dir, "hooks")
	if err := os.Mkdir(hooks, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, hook := range []string{"reference-transaction", "post-index-change"} {
		if err := os.WriteFile(filepath.Join(hooks, hook), []byte("#!/bin/sh\necho "+hook+" >> '"+marks+"'\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for key, value := range map[string]string{
		"core.fsmonitor": program("fsmonitor"), "core.hooksPath": hooks, "core.sshCommand": program("ssh"),
		"core.pager": program("pager"), "core.alternateRefsCommand": program("alternates"),
		"gpg.program": program("gpg"), "gpg.ssh.program": program("gpg-ssh"), "log.showSignature": "true",
		"diff.external": program("diff"), "protocol.ext.allow": "always",
		"remote.origin.url": "ext::" + program("remote"),
	} {
		gitHere(t, "config", key, value)
	}
	return func() string {
		out, _ := os.ReadFile(marks)
		return strings.Join(strings.Fields(string(out)), " ")
	}
}

// attest --read-only runs nothing the checkout's Git configuration names, and
// still checks the signature.
func TestAttestReadOnly_RunsNothingTheCheckoutNames(t *testing.T) {
	_, head, key := attestedRepo(t)
	marks := namePrograms(t)
	code, out, errb := run("attest", "--read-only", "--key", key)
	if code != 0 || !strings.Contains(out, `"signatureValid": true`) || !strings.Contains(out, `"trusted": true`) || !strings.Contains(out, head) {
		t.Fatalf("exit %d\n%s%s", code, out, errb)
	}
	if got := marks(); got != "" {
		t.Errorf("ran: %s", got)
	}
	// A commit that is not here must not be fetched from a promisor remote.
	gitHere(t, "config", "extensions.partialClone", "origin")
	gitHere(t, "config", "remote.origin.promisor", "true")
	if code, _, _ := run("attest", "--read-only", "--commit", strings.Repeat("1", 40), "--key", key); code == 0 {
		t.Error("a missing commit was attested")
	}
	if got := marks(); got != "" {
		t.Errorf("fetching a missing object ran: %s", got)
	}
	// The same setup is live for a plain attest, which fetches the notes.
	run("attest", "--key", key)
	if marks() == "" {
		t.Error("nothing ran without the flag: the setup proves nothing")
	}
}

// It fetches nothing, writes nothing, and takes no trust from the checkout.
func TestAttestReadOnly_ReadsOnlyWhatIsThere(t *testing.T) {
	dir, head, key := attestedRepo(t)
	writeConfig(t, dir, "trusted_keys: ["+key+"]\n")
	code, out, errb := run("attest", "--read-only")
	if code != 0 || !strings.Contains(out, `"trusted": false`) {
		t.Errorf("the checkout's own roster was used: %d %s%s", code, out, errb)
	}
	// The note is at the remote only.
	gitHere(t, "update-ref", "-d", "refs/notes/warden")
	config := t.TempDir()
	t.Setenv("WARDEN_CONFIG_DIR", config)
	refs := gitHere(t, "for-each-ref")
	code, _, errb = run("attest", "--read-only", "--commit", head)
	if code != 1 || !strings.Contains(errb, "no provenance note") {
		t.Errorf("exit %d %s", code, errb)
	}
	if got := gitHere(t, "for-each-ref"); got != refs {
		t.Errorf("refs changed:\n%s\n%s", refs, got)
	}
	if entries, _ := os.ReadDir(config); len(entries) != 0 {
		t.Errorf("wrote into the user's folder: %v", entries)
	}
}

// A note edited after signing is reported as such.
func TestAttestReadOnly_SeesABrokenSignature(t *testing.T) {
	_, head, key := attestedRepo(t)
	note := gitHere(t, "notes", "--ref=warden", "show", head)
	gitHere(t, "notes", "--ref=warden", "add", "-f", "-m", strings.Replace(note, `"unit"`, `"other"`, 1), head)
	_, out, errb := run("attest", "--read-only", "--key", key)
	if !strings.Contains(out, `"signatureValid": false`) || !strings.Contains(out, `"trusted": false`) {
		t.Errorf("%s%s", out, errb)
	}
}

func TestAttestReadOnly_DoesNotSign(t *testing.T) {
	attestedRepo(t)
	if code, _, errb := run("attest", "--read-only", "--sign"); code != 2 || !strings.Contains(errb, "--sign") {
		t.Errorf("exit %d %s", code, errb)
	}
}

// A re-attested commit is judged by the longer rules (the carried original,
// the steps run again). Read-only must come to the same verdict.
func TestAttestReadOnly_JudgesAReattestedCommitAsAttestDoes(t *testing.T) {
	_, head, key := attestedRepo(t)
	squashed := gitHere(t, "commit-tree", head+"^{tree}", "-p", head+"^", "-m", "squashed")
	gitHere(t, "update-ref", "refs/heads/main", squashed)
	if code, out, errb := run("reattest", "--commit", squashed, "--push"); code != 0 {
		t.Fatalf("reattest: %d %s%s", code, out, errb)
	}
	code, plain, errb := run("attest", "--key", key)
	if code != 0 || !strings.Contains(plain, `"trusted": true`) {
		t.Fatalf("attest: %d %s%s", code, plain, errb)
	}
	code, only, errb := run("attest", "--read-only", "--key", key)
	if code != 0 || only != plain {
		t.Errorf("read-only differs: %d %s\n%s\nwant\n%s", code, errb, only, plain)
	}
}
