package scripts_test

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"go.klarlabs.de/warden/internal/domain"
	"go.klarlabs.de/warden/internal/infrastructure/signing"
)

// verify-note.sh exit codes (docs/note-format.md).
const (
	noteVerified  = 0
	noteRefused   = 1
	noteNotJudged = 3
)

// #560: a published note can be checked with git, jq, openssl and ssh-keygen,
// without warden. The notes here are signed by warden's own code, so the
// recipe is held to the bytes warden signs, not to its own idea of them.
func TestVerifyNoteWithoutWarden(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX script")
	}
	for _, tool := range []string{"bash", "git", "jq", "openssl", "ssh-keygen"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s not available", tool)
		}
	}
	dir := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=warden-ci", "-c", "commit.gpgsign=false", "-c", "core.hooksPath=/dev/null"}, args...)...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-q")
	git("commit", "-q", "--allow-empty", "-m", "first")
	other := git("rev-parse", "HEAD")
	git("commit", "-q", "--allow-empty", "-m", "second")
	sha := git("rev-parse", "HEAD")

	_, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	signEd := func(r *domain.RunRecord) {
		r.PublicKey = base64.StdEncoding.EncodeToString(priv.Public().(ed25519.PublicKey))
		p, err := r.SigningPayload()
		if err != nil {
			t.Fatal(err)
		}
		r.Signature = base64.StdEncoding.EncodeToString(ed25519.Sign(priv, p))
	}
	keyPath := filepath.Join(t.TempDir(), "id")
	if out, err := exec.Command("ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-C", "", "-f", keyPath).CombinedOutput(); err != nil {
		t.Fatalf("ssh-keygen: %v\n%s", err, out)
	}
	sshSigner, err := signing.LoadSSH(keyPath)
	if err != nil {
		t.Fatal(err)
	}
	signSSH := func(r *domain.RunRecord) {
		r.Algorithm, r.PublicKey = sshSigner.Algorithm(), sshSigner.PublicKey()
		p, err := r.SigningPayload()
		if err != nil {
			t.Fatal(err)
		}
		if r.Signature, err = sshSigner.Sign(p); err != nil {
			t.Fatal(err)
		}
	}
	record := func() domain.RunRecord {
		return domain.RunRecord{
			RunID: "run_1", Timestamp: "2026-12-25T00:00:00Z", WardenVersion: "0.0.0", CommitSHA: sha,
			Agent: map[domain.StepName]string{}, StepsRun: []domain.StepName{"lint", "test"},
			// Go escapes < > & and U+2028 in JSON; the recipe must reproduce it.
			MatchedRules:      []string{"paths <a> & \"b\" \u2028 ü"},
			EvidenceChainRoot: "h1",
			Evidence: []domain.EvidenceEntry{
				{Kind: "lint.pass", Source: "warden", Hash: "h1", Timestamp: 1798156800123456789},
				{Kind: "test.pass", Source: "warden", Hash: "h2", PreviousHash: "h1"},
			},
		}
	}
	// Outside the signed payload, so it must not disturb the signature.
	timings := &domain.RunTimings{StartedAt: "a", FinishedAt: "b", Signature: "x"}

	for _, tc := range []struct {
		name   string
		edit   func(*domain.RunRecord) // before signing
		sign   func(*domain.RunRecord)
		tamper func(*domain.RunRecord) // after signing
		key    string                  // "" for the signer's own fingerprint
		want   int
	}{
		{name: "ed25519", sign: signEd, want: noteVerified},
		{name: "ssh", sign: signSSH, want: noteVerified},
		{name: "ed25519 with timings", sign: signEd, tamper: func(r *domain.RunRecord) { r.Timings = timings }, want: noteVerified},
		{name: "ssh edited after signing", sign: signSSH, tamper: func(r *domain.RunRecord) { r.StepsRun = append(r.StepsRun, "review") }, want: noteRefused},
		{name: "ed25519 edited after signing", sign: signEd, tamper: func(r *domain.RunRecord) { r.StepsRun = append(r.StepsRun, "review") }, want: noteRefused},
		{name: "another trusted key", sign: signEd, key: "0123456789abcdef", want: noteRefused},
		{name: "unsigned", sign: func(*domain.RunRecord) {}, key: "0123456789abcdef", want: noteRefused},
		{name: "made for another commit", edit: func(r *domain.RunRecord) { r.CommitSHA = other }, sign: signEd, want: noteRefused},
		{name: "names no commit", edit: func(r *domain.RunRecord) { r.CommitSHA = "" }, sign: signEd, want: noteRefused},
		{name: "no evidence", edit: func(r *domain.RunRecord) { r.Evidence, r.EvidenceChainRoot = nil, "" }, sign: signEd, want: noteRefused},
		{name: "broken chain", edit: func(r *domain.RunRecord) { r.Evidence[1].PreviousHash = "h9" }, sign: signEd, want: noteRefused},
		{name: "wrong chain root", edit: func(r *domain.RunRecord) { r.EvidenceChainRoot = "h2" }, sign: signEd, want: noteRefused},
		{name: "unknown algorithm", sign: func(r *domain.RunRecord) { r.Algorithm = "new"; signEd(r) }, want: noteRefused},
		// Sound notes whose weaker claim only warden can judge: never a pass.
		{name: "re-attested", edit: func(r *domain.RunRecord) { r.ReattestedFrom = other }, sign: signEd, want: noteNotJudged},
		{name: "external run", edit: func(r *domain.RunRecord) { r.ExternalRun = &domain.ExternalRunRef{} }, sign: signEd, want: noteNotJudged},
		{name: "partial scope", edit: func(r *domain.RunRecord) { r.Scope = &domain.RunScope{} }, sign: signEd, want: noteNotJudged},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := record()
			if tc.edit != nil {
				tc.edit(&r)
			}
			tc.sign(&r)
			if tc.tamper != nil {
				tc.tamper(&r)
			}
			note, err := json.Marshal(r)
			if err != nil {
				t.Fatal(err)
			}
			git("notes", "--ref=warden", "add", "-f", "-m", string(note), sha)
			key := tc.key
			if key == "" {
				key = r.SignerFingerprint()
			}
			if tc.name == "unknown algorithm" {
				key = domain.KeyFingerprint(r.PublicKey)
			}
			script, err := filepath.Abs("verify-note.sh")
			if err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command("bash", script, sha, key)
			cmd.Dir = dir
			out, _ := cmd.CombinedOutput()
			if got := cmd.ProcessState.ExitCode(); got != tc.want {
				t.Fatalf("exit %d, want %d\n%s", got, tc.want, out)
			}
			// The verdict is only "verified" when the exit code says so.
			if got := strings.HasPrefix(string(out), "verified:"); got != (tc.want == noteVerified) {
				t.Errorf("output disagrees with exit %d:\n%s", tc.want, out)
			}
		})
	}

	// A field this script does not know may weaken the claim. Signed, so the
	// signature holds and only the field stands in the way of a pass.
	t.Run("field from a newer warden", func(t *testing.T) {
		r := record()
		signEd(&r)
		payload, err := r.SigningPayload()
		if err != nil {
			t.Fatal(err)
		}
		newer := strings.TrimSuffix(string(payload), "}") + `,"newer_claim":true`
		sig := base64.StdEncoding.EncodeToString(ed25519.Sign(priv, []byte(newer+"}")))
		git("notes", "--ref=warden", "add", "-f", "-m", newer+`,"signature":"`+sig+`"}`, sha)
		script, _ := filepath.Abs("verify-note.sh")
		cmd := exec.Command("bash", script, sha, r.SignerFingerprint())
		cmd.Dir = dir
		out, _ := cmd.CombinedOutput()
		if cmd.ProcessState.ExitCode() != noteNotJudged || !strings.Contains(string(out), "newer_claim") {
			t.Fatalf("exit %d, want %d\n%s", cmd.ProcessState.ExitCode(), noteNotJudged, out)
		}
	})

	t.Run("no note", func(t *testing.T) {
		script, _ := filepath.Abs("verify-note.sh")
		cmd := exec.Command("bash", script, other, "0123456789abcdef")
		cmd.Dir = dir
		if out, _ := cmd.CombinedOutput(); cmd.ProcessState.ExitCode() != noteRefused {
			t.Fatalf("exit %d, want %d\n%s", cmd.ProcessState.ExitCode(), noteRefused, out)
		}
	})
}
