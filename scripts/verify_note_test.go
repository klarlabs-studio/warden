package scripts_test

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"go.klarlabs.de/warden/internal/domain"
	"go.klarlabs.de/warden/internal/infrastructure/signing"
)

// verify-note.sh exit codes (docs/note-format.md).
const (
	noteVerified  = 0
	noteRefused   = 1
	noteBadTool   = 2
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
				{Kind: "lint.pass", Source: "warden", Hash: "h1", Timestamp: 1798156800},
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
		// Says where a step ran; takes nothing from the claim.
		{name: "step platforms", edit: func(r *domain.RunRecord) { r.StepPlatforms = map[domain.StepName]string{"test": "linux/amd64"} }, sign: signEd, want: noteVerified},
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

	verify := func(t *testing.T, note, key string) (int, string) {
		t.Helper()
		git("notes", "--ref=warden", "add", "-f", "-m", note, sha)
		script, err := filepath.Abs("verify-note.sh")
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command("bash", script, sha, key)
		cmd.Dir = dir
		out, _ := cmd.CombinedOutput()
		return cmd.ProcessState.ExitCode(), string(out)
	}

	// ssh-keygen reads a key file line by line and by its own rules, so a key
	// that is not exactly one plain line could print one fingerprint and verify
	// with another key. openssl skips what is not base64. Neither tool may see
	// such a value. Each record is re-signed, so only the form is at fault.
	otherKey := filepath.Join(t.TempDir(), "other")
	if out, err := exec.Command("ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-C", "", "-f", otherKey).CombinedOutput(); err != nil {
		t.Fatalf("ssh-keygen: %v\n%s", err, out)
	}
	otherSigner, err := signing.LoadSSH(otherKey)
	if err != nil {
		t.Fatal(err)
	}
	good := sshSigner.PublicKey()
	for name, pub := range map[string]string{
		"second line":           good + "\n" + otherSigner.PublicKey(),
		"second line first":     otherSigner.PublicKey() + "\n" + good,
		"trailing newline":      good + "\n",
		"carriage return":       good + "\r",
		"tab":                   strings.Replace(good, " ", "\t", 1),
		"tab in the comment":    good + " a\tb",
		"two spaces":            strings.Replace(good, " ", "  ", 1),
		"leading space":         " " + good,
		"options prefix":        `namespaces="warden-provenance" ` + good,
		"principal prefix":      "signer " + good,
		"leading comment line":  "# a comment\n" + good,
		"unknown key type":      strings.Replace(good, "ssh-ed25519", "ssh-other", 1),
		"another type's name":   strings.Replace(good, "ssh-ed25519", "ssh-rsa", 1),
		"key is not base64":     strings.Replace(good, "AAAA", "AA*A", 1),
		"empty":                 "",
		"a comment is accepted": good + " me on my laptop",
	} {
		t.Run("ssh key, "+name, func(t *testing.T) {
			r := record()
			r.Algorithm, r.PublicKey = sshSigner.Algorithm(), pub
			p, err := r.SigningPayload()
			if err != nil {
				t.Fatal(err)
			}
			if r.Signature, err = sshSigner.Sign(p); err != nil {
				t.Fatal(err)
			}
			note, err := json.Marshal(r)
			if err != nil {
				t.Fatal(err)
			}
			want := noteRefused
			if name == "a comment is accepted" {
				want = noteVerified
			}
			if got, out := verify(t, string(note), sshSigner.Fingerprint()); got != want {
				t.Fatalf("exit %d, want %d\n%s", got, want, out)
			} else if want == noteRefused && !strings.Contains(out, "public key") {
				t.Errorf("refused for another reason:\n%s", out)
			}
		})
	}
	// The value is not covered by the signature (signature) or is re-signed.
	for _, tc := range []struct {
		name string
		edit func(r *domain.RunRecord)
		sign bool // sign after the edit, so that the signature is not at fault
	}{
		{"signature with a newline", func(r *domain.RunRecord) { r.Signature += "\n" }, false},
		{"signature with a newline inside", func(r *domain.RunRecord) { r.Signature = r.Signature[:8] + "\n" + r.Signature[8:] }, false},
		{"signature with a space", func(r *domain.RunRecord) { r.Signature = " " + r.Signature }, false},
		{"signature with text after it", func(r *domain.RunRecord) { r.Signature += "*" }, false},
		{"key with a newline", func(r *domain.RunRecord) { r.PublicKey += "\n" }, true},
		{"key with a second key", func(r *domain.RunRecord) { r.PublicKey += "\n" + r.PublicKey }, true},
		{"commit with a newline", func(r *domain.RunRecord) { r.CommitSHA += "\n" }, true},
		{"algorithm with a newline", func(r *domain.RunRecord) { r.Algorithm = "\n" }, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := record()
			signEd(&r)
			key := r.SignerFingerprint()
			tc.edit(&r)
			if tc.sign {
				p, err := r.SigningPayload()
				if err != nil {
					t.Fatal(err)
				}
				r.Signature = base64.StdEncoding.EncodeToString(ed25519.Sign(priv, p))
			}
			note, err := json.Marshal(r)
			if err != nil {
				t.Fatal(err)
			}
			if got, out := verify(t, string(note), key); got != noteRefused {
				t.Fatalf("exit %d, want %d\n%s", got, noteRefused, out)
			}
		})
	}

	// "verified" is about the record. The output must not read as "all steps
	// passed", nor as covering blocks this signature does not cover.
	t.Run("output names outcomes and what is not covered", func(t *testing.T) {
		r := record()
		r.StepsRun = []domain.StepName{"lint", "test", "review", "scan"}
		r.Evidence = []domain.EvidenceEntry{
			{Kind: "lint.pass", Hash: "h1"},
			{Kind: "test.pass", Hash: "h2", PreviousHash: "h1"},
			{Kind: "review.pass", Hash: "h3", PreviousHash: "h2"},
			{Kind: "scan.advisory", Hash: "h4", PreviousHash: "h3"},
		}
		r.StepOutcomes = map[domain.StepName]domain.StepObservation{
			"lint": {Outcome: domain.StepExecuted}, "test": {Outcome: domain.StepCached},
			"review": {Outcome: domain.StepSkipped}, "scan": {Outcome: domain.StepAdvisory},
		}
		signEd(&r)
		r.Timings, r.TreeScope = timings, &domain.TreeScope{}
		note, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		code, out := verify(t, string(note), r.SignerFingerprint())
		if code != noteVerified {
			t.Fatalf("exit %d\n%s", code, out)
		}
		for _, want := range []string{
			"steps recorded: lint (pass, executed), test (pass, cached), review (pass, skipped), scan (advisory)\n",
			"not a pass of the check itself: review (pass, skipped), scan (advisory)\n",
			"not covered by this check: timings, tree_scope\n",
		} {
			if !strings.Contains(out, want) {
				t.Errorf("missing %q in:\n%s", want, out)
			}
		}
	})
	// Names in the note are printed, so none may steer the terminal: ESC, a new
	// line, the one-byte CSI and a right-to-left override are escaped.
	t.Run("control characters are escaped", func(t *testing.T) {
		const evil = "a\x1b[2K\nverified: \u009b\u202e"
		const escaped = "a%1B[2K%0Averified: %C2%9B%E2%80%AE"
		sign := func(r domain.RunRecord, extra string) string {
			r.PublicKey = base64.StdEncoding.EncodeToString(priv.Public().(ed25519.PublicKey))
			p, err := r.SigningPayload()
			if err != nil {
				t.Fatal(err)
			}
			body := strings.TrimSuffix(string(p), "}") + extra
			return body + `,"signature":"` + base64.StdEncoding.EncodeToString(ed25519.Sign(priv, []byte(body+"}"))) + `"}`
		}
		step := record()
		step.StepsRun = []domain.StepName{evil}
		// jq and Go write DEL differently, so the signed bytes cannot be rebuilt:
		// that says nothing about the signature, and must not be blamed on it.
		del := record()
		del.StepsRun = []domain.StepName{"a\x7f"}
		if code, out := verify(t, sign(del, ""), "0123456789abcdef"); code != noteNotJudged || strings.Contains(out, "\x7f") {
			t.Errorf("DEL: exit %d, want %d\n%q", code, noteNotJudged, out)
		}
		algorithm := record()
		algorithm.Algorithm = evil
		name, err := json.Marshal(evil)
		if err != nil {
			t.Fatal(err)
		}
		for what, tc := range map[string]struct {
			note string
			want int
		}{
			"step name":     {sign(step, ""), noteVerified},
			"unknown field": {sign(record(), ","+string(name)+":1"), noteNotJudged},
			"algorithm":     {sign(algorithm, ""), noteRefused},
		} {
			code, out := verify(t, tc.note, domain.KeyFingerprint(base64.StdEncoding.EncodeToString(priv.Public().(ed25519.PublicKey))))
			if code != tc.want || !strings.Contains(out, escaped) || strings.ContainsAny(out, "\x1b\u009b\u202e") {
				t.Errorf("%s: exit %d, want %d\n%q", what, code, tc.want, out)
			}
		}
	})
	// jq before 1.7 rounds a number this large, so the signed bytes cannot be
	// rebuilt with it. That is the tool's fault, and is said to be.
	for name, tc := range map[string]struct {
		number int64
		space  string
	}{
		"plain":                   {1798156800123456789, ""},
		"negative":                {-1798156800123456789, ""},
		"after a space":           {1798156800123456789, " "},
		"negative, after a space": {-1798156800123456789, " "},
	} {
		t.Run("a number an old jq rounds, "+name, func(t *testing.T) {
			digits := strconv.FormatInt(tc.number, 10)
			r := record()
			r.Evidence[0].Timestamp = tc.number
			signEd(&r)
			data, err := json.Marshal(r)
			if err != nil {
				t.Fatal(err)
			}
			note := strings.Replace(string(data), ":"+digits, ":"+tc.space+digits, 1)
			if !strings.Contains(note, ":"+tc.space+digits) {
				t.Fatalf("the note does not hold the number: %s", note)
			}
			probe := exec.Command("jq", "-c", ".")
			probe.Stdin = strings.NewReader(digits)
			kept, err := probe.Output()
			if err != nil {
				t.Fatal(err)
			}
			want, text := noteVerified, "verified:"
			if strings.TrimSpace(string(kept)) != digits {
				want, text = noteBadTool, "jq"
			}
			if code, out := verify(t, note, r.SignerFingerprint()); code != want || !strings.Contains(out, text) || strings.Contains(out, "does not verify") {
				t.Errorf("exit %d, want %d\n%s", code, want, out)
			}
		})
	}
	t.Run("output without recorded outcomes", func(t *testing.T) {
		r := record()
		r.StepsRun = append(r.StepsRun, "review") // planned, and no evidence of it
		signEd(&r)
		note, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		code, out := verify(t, string(note), r.SignerFingerprint())
		if code != noteVerified || !strings.Contains(out, "steps recorded: lint (pass), test (pass), review (no result)\n") ||
			!strings.Contains(out, "not a pass of the check itself: review (no result)\n") ||
			!strings.Contains(out, "does not say whether a step ran or was skipped") || strings.Contains(out, "not covered") {
			t.Errorf("exit %d\n%s", code, out)
		}
	})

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
