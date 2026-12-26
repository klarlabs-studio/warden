package cli

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"

	"go.klarlabs.de/warden/internal/domain"
	"go.klarlabs.de/warden/internal/service"
)

// notedRepo is a repository whose HEAD carries the note of a real gate, and
// that note.
func notedRepo(t *testing.T, config string) (svc *service.Service, head string, rec domain.RunRecord) {
	t.Helper()
	t.Setenv("WARDEN_CONFIG_DIR", t.TempDir())
	dir := gitRepo(t)
	writeConfig(t, dir, "steps:\n  pre_push: [credentials]\n"+config)
	if code, out, errb := run("run", "pre-push", "--attest-only"); code != 0 && code != 4 {
		t.Fatalf("gate: %d %s %s", code, out, errb)
	}
	svc, err := newService(autoApprover{})
	if err != nil {
		t.Fatal(err)
	}
	if head, err = svc.Repo().HeadSHA(); err != nil {
		t.Fatal(err)
	}
	note, err := svc.Repo().ReadNote(head)
	if err != nil || note == nil || !note.Holds(head) {
		t.Fatalf("no sound note: %+v, %v", note, err)
	}
	return svc, head, *note
}

// sameAsVerify checks that attest --sign, for each predicate, signs exactly
// when verify accepts the note under the same arguments.
func sameAsVerify(t *testing.T, accepted bool, args ...string) {
	t.Helper()
	code, out, _ := run(append([]string{"verify"}, args...)...)
	if (code == 0) != accepted {
		t.Fatalf("verify %v: exit %d, want accepted = %v\n%s", args, code, accepted, out)
	}
	for _, predicate := range []string{predicateWarden, predicateVSA} {
		code, out, errb := run(append([]string{"attest", "--sign", "--predicate", predicate}, args...)...)
		if !accepted {
			if code != 1 || out != "" || !strings.Contains(errb, "signs only a note that verify accepts") || !strings.Contains(errb, "unverified ") {
				t.Errorf("%s %v: exit %d, stdout %q, stderr %q; want a refusal that says why", predicate, args, code, out, errb)
			}
			// Without --sign the statement is made as before.
			if code, out, errb := run(append([]string{"attest", "--predicate", predicate}, args...)...); code != 0 || !strings.Contains(out, statementType) {
				t.Errorf("%s %v without --sign: exit %d %q", predicate, args, code, errb)
			}
			continue
		}
		var env DSSE
		if err := json.Unmarshal([]byte(out), &env); err != nil || code != 0 || len(env.Signatures) != 1 {
			t.Errorf("%s %v: exit %d %q, %v", predicate, args, code, errb, err)
			continue
		}
		payload, err := base64.StdEncoding.DecodeString(env.Payload)
		if err != nil || !strings.Contains(string(payload), statementType) {
			t.Errorf("%s %v: payload %q, %v", predicate, args, payload, err)
		}
	}
}

// vsaSaysFailed checks that a summary made without --sign says what verify
// says too: FAILED, and no level that a full gate earns.
func vsaSaysFailed(t *testing.T) {
	t.Helper()
	code, out, errb := run("attest", "--predicate", "vsa")
	var st vsaStatement
	if err := json.Unmarshal([]byte(out), &st); err != nil || code != 0 {
		t.Fatalf("exit %d %q, %v", code, errb, err)
	}
	if st.Predicate.VerificationResult != "FAILED" {
		t.Errorf("verificationResult = %q, want FAILED", st.Predicate.VerificationResult)
	}
	for _, level := range st.Predicate.VerifiedLevels {
		if level == levelGated || level == levelSigned || level == levelTrusted {
			t.Errorf("a note that verify refuses has the level %s", level)
		}
	}
}

func TestAttestSign_SignsOnlyANoteThatVerifyAccepts(t *testing.T) {
	t.Run("keys", func(t *testing.T) {
		_, head, rec := notedRepo(t, "")
		const other = "0123456789abcdef"
		sameAsVerify(t, true)
		sameAsVerify(t, true, "--key", rec.SignerFingerprint())
		sameAsVerify(t, false, "--key", other)
		sameAsVerify(t, true, "--retired-key", rec.SignerFingerprint()+"@"+head)
		sameAsVerify(t, false, "--retired-key", other+"@"+head)
	})
	t.Run("roster", func(t *testing.T) {
		svc, head, rec := notedRepo(t, "")
		dir := svc.Repo().Dir
		writeConfig(t, dir, "trusted_keys: ["+rec.SignerFingerprint()+"]\n")
		sameAsVerify(t, true)
		writeConfig(t, dir, "trusted_keys: [\"0123456789abcdef\"]\n")
		sameAsVerify(t, false)
		sameAsVerify(t, true, "--key", rec.SignerFingerprint())
		sameAsVerify(t, false, "--commit", head)
	})
	t.Run("notes", func(t *testing.T) {
		svc, head, sound := notedRepo(t, "")
		for name, tc := range map[string]struct {
			change   func(*domain.RunRecord)
			unsigned bool
			accepted bool
		}{
			// A machine without pinned keys summarizes the note of its own gate.
			"unsigned":       {func(*domain.RunRecord) {}, true, true},
			"other commit":   {func(r *domain.RunRecord) { r.CommitSHA = strings.Repeat("1", 40) }, false, false},
			"no evidence":    {func(r *domain.RunRecord) { r.Evidence, r.EvidenceChainRoot = nil, "" }, false, false},
			"not re-checked": {func(r *domain.RunRecord) { r.ReattestedFrom, r.NotRechecked = head, []domain.StepName{"credentials"} }, false, false},
			"partial scope":  {func(r *domain.RunRecord) { r.Scope = &domain.RunScope{Kind: domain.SelectionAffected} }, false, false},
		} {
			rec := sound
			tc.change(&rec)
			rec.Signature, rec.Timings, rec.TreeScope = "", nil, nil
			if tc.unsigned {
				rec.PublicKey = ""
			} else {
				payload, err := rec.SigningPayload()
				if err != nil {
					t.Fatal(err)
				}
				if rec.Signature, _, err = svc.SignPayload(payload); err != nil {
					t.Fatal(err)
				}
			}
			if err := svc.Repo().WriteNote(head, rec); err != nil {
				t.Fatal(err)
			}
			t.Log(name)
			sameAsVerify(t, tc.accepted)
			if !tc.accepted {
				vsaSaysFailed(t)
			}
		}
	})
	t.Run("external run", func(t *testing.T) {
		t.Setenv("WARDEN_CONFIG_DIR", t.TempDir())
		gitRepo(t)
		if code, _, errb := run("attest-external", "--checks", "lint", "--provider", "github-actions", "--run-id", "1", "--repository", "a/b"); code != 0 {
			t.Fatalf("attest-external: %s", errb)
		}
		sameAsVerify(t, false)
		vsaSaysFailed(t)
	})
}
