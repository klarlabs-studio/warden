package cli

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"

	"go.klarlabs.de/warden/internal/domain"
	"go.klarlabs.de/warden/internal/service"
)

// cmdAttest handles `warden attest`, projecting a commit's refs/notes/warden
// record into an in-toto Statement so warden provenance can feed the wider
// supply-chain ecosystem (sigstore, GUAC, policy engines) instead of staying a
// warden-only note shape. It is a read-only projection — no writes.
//
// --sign wraps the statement in a DSSE envelope signed with the same key that
// signs notes, so the claim reaches a downstream consumer verifiable against
// warden's public key rather than against whatever carried it. Without it the
// output is a bare statement, which a carrier must re-sign — and a re-signed
// statement attests to the carrier.
//
// Exits non-zero when the commit carries no note (nothing to attest). A bare
// statement reports the trust of the note in the predicate's `verification`
// block, not in the exit code (use `warden verify` to gate on trust). --sign
// signs only a note that `warden verify` accepts with the same arguments, and
// exits 1 otherwise.
func cmdAttest(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("attest", flag.ContinueOnError)
	fs.SetOutput(stderr)
	commit := fs.String("commit", "HEAD", "commit to attest")
	keys := fs.String("key", "", "trusted signer key(s)/fingerprint(s) used to set predicate.verification.trusted; falls back to .warden.yaml trusted_keys")
	predicate := fs.String("predicate", predicateWarden, "predicate to emit: "+predicateWarden+" (the full record) or "+predicateVSA+" (SLSA Verification Summary Attestation)")
	sign := fs.Bool("sign", false, "emit a signed DSSE envelope instead of a bare statement, so the claim is verifiable with warden's public key alone; only for a note that verify accepts with the same --commit, --key and --retired-key")
	readOnly := fs.Bool("read-only", false, "for a checkout you only want to read: nothing is fetched or written, no program its Git configuration names is run, and trust comes from --key and --retired-key alone, never from its .warden.yaml. Git settings passed in the environment (GIT_CONFIG_COUNT...) are ignored, on purpose. Not with --sign")
	var retiredPins retiredKeyPins
	fs.Var(&retiredPins, "retired-key", "a retired signer, repeatable, pinned as <fingerprint>@<full commit id of its last_signed> (#503): trusted only on its last_signed or an ancestor of it, read hash-verified. A pin like --key: with either, .warden.yaml is not read")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if rejectExtraArgs(fs, stderr, "attest", "commit") {
		return 2
	}
	// Reject an unknown predicate rather than silently emitting the default. A
	// caller who asked for a shape and got a different one would ship the wrong
	// statement into their supply chain without ever being told.
	if *predicate != predicateWarden && *predicate != predicateVSA {
		_, _ = fmt.Fprintf(stderr, "warden: unknown predicate %q (want %s or %s)\n", *predicate, predicateWarden, predicateVSA)
		return 2
	}

	if *readOnly && *sign {
		_, _ = fmt.Fprintln(stderr, "warden: --sign cannot be used with --read-only: it needs the signing key and its settings")
		return 2
	}

	var (
		svc     *service.Service
		trusted []string
		err     error
	)
	if *readOnly {
		var restore func()
		if svc, restore, err = service.NewReadOnly(mustCwd(), Version); err != nil {
			return fail(stderr, err)
		}
		defer restore()
		trusted = splitList(*keys)
		svc = svc.WithPinnedRetiredKeys(retiredPins)
	} else {
		if svc, err = newService(autoApprover{}); err != nil {
			return fail(stderr, err)
		}
		var fromRoster bool
		trusted, fromRoster = resolveTrustedKeys(svc, *keys)
		if len(retiredPins) > 0 {
			// A pinned retired key is a pin like --key: the roster is not read.
			trusted, fromRoster = splitList(*keys), false
		}
		// The statement's `trusted` must say what verify says (#500, #503).
		if fromRoster {
			svc, _ = withRosterRetired(svc)
		} else {
			svc = svc.WithPinnedRetiredKeys(retiredPins)
		}
	}
	res, err := svc.Verify(*commit, trusted...)
	if err != nil {
		return fail(stderr, err)
	}
	if res.Record == nil {
		_, _ = fmt.Fprintf(stderr, "warden: no provenance note on %s — nothing to attest\n", short(res.SHA))
		return 1
	}
	if res.Record.NewerFormat {
		_, _ = fmt.Fprintf(stderr, "warden: nothing to attest on %s: %s\n", short(res.SHA), domain.DefectNewerFormat)
		return 1
	}
	if res.Record.Statement != nil && *predicate != predicateVSA {
		_, _ = fmt.Fprintf(stderr, "warden: the note on %s is a signed statement already (format 2): git notes --ref=warden show %s\n", short(res.SHA), short(res.SHA))
		return 1
	}
	if *sign && !res.Validated {
		_, _ = fmt.Fprintln(stderr, "warden: attest --sign signs only a note that verify accepts:")
		printVerify(stderr, res, len(trusted) > 0 || len(retiredPins) > 0)
		return 1
	}

	var statement any = buildStatement(res)
	if *predicate == predicateVSA {
		// The remote only makes the URIs resolvable; a local-only repo still
		// produces a valid statement, identified by commit alone.
		var remote string
		var sourceRefs []string
		if repo := svc.Repo(); repo != nil {
			remote = repo.RemoteURL("origin")
			// A failure to list refs is not a failure to attest. The refs are a
			// SHOULD that narrows what a consumer must consider; losing them
			// weakens the statement without making it wrong, whereas refusing to
			// emit would withhold a verification that did happen.
			sourceRefs, _ = repo.RefsPointingAt(res.SHA)
		}
		statement = buildVSA(res, remote, sourceRefs)
	}

	out := statement
	if *sign {
		// Signed here rather than by whatever carries the statement onward. A
		// build platform that re-signed it would produce an envelope attesting
		// to itself, leaving a consumer able to conclude only "the builder says
		// warden said this" — which is not what warden said.
		envelope, err := signStatement(statement, svc)
		if err != nil {
			return fail(stderr, err)
		}
		out = envelope
	}

	enc := json.NewEncoder(stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(out); err != nil {
		return fail(stderr, err)
	}
	return 0
}

// in-toto Statement (https://in-toto.io/Statement/v1) carrying a warden
// provenance predicate. A warden-specific predicateType is deliberate: warden
// attests *source* provenance (a commit was linted/tested/reviewed under
// policy), which is not SLSA *build* provenance — claiming slsa.dev/provenance
// would misrepresent it. Consumers key off predicateType and read the fields.
const (
	statementType     = "https://in-toto.io/Statement/v1"
	wardenPredicateID = "https://warden.klarlabs.de/provenance/v1"
)

type intotoStatement struct {
	Type          string          `json:"_type"`
	Subject       []intotoSubject `json:"subject"`
	PredicateType string          `json:"predicateType"`
	Predicate     attestPredicate `json:"predicate"`
}

type intotoSubject struct {
	Name   string            `json:"name"`
	Digest map[string]string `json:"digest"`
	// Annotations carries in-toto subject annotations. SLSA's VSA asks for
	// `source_refs` here; omitempty keeps it out of statements that have none,
	// so a commit with no refs pointing at it emits no empty object.
	Annotations map[string]any `json:"annotations,omitempty"`
}

type attestPredicate struct {
	RunID         string                      `json:"runId"`
	Timestamp     string                      `json:"timestamp,omitempty"`
	WardenVersion string                      `json:"wardenVersion,omitempty"`
	StepsRun      []domain.StepName           `json:"stepsRun,omitempty"`
	MatchedRules  []string                    `json:"matchedRules,omitempty"`
	Evidence      *evidenceBlock              `json:"evidence,omitempty"`
	Dependencies  []domain.DependencyManifest `json:"dependencies,omitempty"`
	Signer        *signerBlock                `json:"signer,omitempty"`
	// Scope is the note's signed workspace scope (design 0006), copied as
	// recorded. Absent for a note without one, which attests a full run.
	Scope        *domain.RunScope  `json:"scope,omitempty"`
	Verification verificationBlock `json:"verification"`
}

type evidenceBlock struct {
	ChainRoot string                 `json:"chainRoot"`
	Entries   []domain.EvidenceEntry `json:"entries"`
}

type signerBlock struct {
	Fingerprint string `json:"fingerprint"`
	PublicKey   string `json:"publicKey"`
}

type verificationBlock struct {
	// Attested is true when the note exists, its evidence chain is intact, and it
	// binds to this exact commit (RunRecord.Attests). SignatureValid whether the
	// signature verifies against its embedded key. Trusted whether that signer is
	// in the pinned/roster key set (only meaningful when one was supplied).
	Attested       bool `json:"attested"`
	SignatureValid bool `json:"signatureValid"`
	Trusted        bool `json:"trusted"`
	// FullScope is false when the note attests an affected-scope run, which
	// `warden verify` refuses by default. Present on every statement, so a
	// consumer never has to infer "full" from an absent field.
	FullScope bool `json:"fullScope"`
}

// buildStatement projects a verified note into the in-toto Statement. It never
// invents data: every predicate field comes from the signed RunRecord or the
// verification result.
func buildStatement(res service.VerifyResult) intotoStatement {
	rec := res.Record
	pred := attestPredicate{
		RunID:         rec.RunID,
		Timestamp:     rec.Timestamp,
		WardenVersion: rec.WardenVersion,
		StepsRun:      rec.StepsRun,
		MatchedRules:  rec.MatchedRules,
		Dependencies:  rec.Dependencies,
		Verification: verificationBlock{
			Attested:       res.Validated || rec.Attests(res.SHA),
			SignatureValid: res.SignatureValid,
			Trusted:        res.Trusted,
			FullScope:      rec.FullScope(),
		},
		Scope: rec.Scope,
	}
	if len(rec.Evidence) > 0 {
		pred.Evidence = &evidenceBlock{ChainRoot: rec.EvidenceChainRoot, Entries: rec.Evidence}
	}
	if rec.Signed() {
		pred.Signer = &signerBlock{Fingerprint: rec.SignerFingerprint(), PublicKey: rec.PublicKey}
	}
	return intotoStatement{
		Type:          statementType,
		Subject:       []intotoSubject{{Name: "git+commit", Digest: map[string]string{"gitCommit": res.SHA}}},
		PredicateType: wardenPredicateID,
		Predicate:     pred,
	}
}
