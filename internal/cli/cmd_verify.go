package cli

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	"go.klarlabs.de/warden/internal/domain"
	"go.klarlabs.de/warden/internal/service"
)

// cmdVerify handles `warden verify`, the CI provenance-skip primitive. It exits
// 0 when the commit carries an intact warden validation note (CI can trust it
// and skip re-running the checks warden already ran) and non-zero otherwise
// (CI should run the checks). Designed for: `warden verify && exit 0 || make ci`.
// With --key, the note must also be signed by a pinned trusted key, turning
// provenance-skip from "a warden ran here" into "a warden I trust ran here".
func cmdVerify(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("verify", flag.ContinueOnError)
	fs.SetOutput(stderr)
	requirementsFile := fs.String("requirements", "", "protected JSON execution requirements (single-commit only)")
	containerSteps := fs.String("container-steps", "", "require trusted container execution for these comma-separated steps (single-commit only)")
	containerImageID := fs.String("container-image-id", "", "require this inspected sha256 image ID for --container-steps")
	minProfile := fs.String("min-profile", "", "require conformance to at least this compliance profile (permissive, standard, strict), recomputed from the note's signed observations (a single commit needs --key; a --range also enforces its base ref's profile)")
	commit := fs.String("commit", "HEAD", "commit to verify")
	against := fs.String("against", "", "name the steps the note did not run that the policy at the tip of this target branch runs for the same change (ADR 0020), e.g. origin/main, and the release and schedule checks it lists that the commit no longer does; --range uses its BASE. "+
		"With --release, the target's release steps must have passed too. "+
		"Compares step names and, where the note records them, outcomes: a step kept by name whose command does nothing (unit: \"true\") and an advisory step that failed are not detected")
	requireReference := fs.Bool("require-reference-steps", false, "fail when the note did not run a step the target policy runs, or when no comparison could be made (needs --against or --range). "+
		"On the target tip itself nothing is compared, so a run on the target after the merge does not fail. A note without recorded step outcomes is compared by name alone, so a step it lists but skipped passes. "+
		"On one commit it is a gate and needs a pinned --key")
	rangeSpec := fs.String("range", "", "gate every commit in a BASE..HEAD range (e.g. origin/main..HEAD); exits non-zero if any commit lacks trusted provenance")
	requireSigned := fs.Bool("require-signed", false, "require each note to carry a signature that verifies (implied by --key)")
	skipMerges := fs.Bool("skip-merges", true, "in --range, skip merge commits (their parents are gated individually)")
	jsonOut := fs.Bool("json", false, "emit the verdict as JSON: per-commit verdicts in --range; for one commit, its scope and validated workspaces")
	quiet := fs.Bool("quiet", false, "print nothing; communicate only via exit code")
	keys := fs.String("key", "", "comma-separated trusted signer key(s) or fingerprint(s); require a matching signature")
	// External-run attestations assert something weaker than a local one: CI ran
	// the checks and warden recorded the reference (ADR 0003). Refused unless
	// asked for, because every existing caller of this command means "warden ran
	// the checks" and upgrading must not quietly widen that.
	allowExternal := fs.Bool("allow-external", false, "also accept an attestation of an EXTERNAL CI run, not just a local warden run")
	requireExternal := fs.Bool("require-external", false, "accept ONLY an external CI-run attestation (for a branch where CI is the attester of record)")
	// Tree-keyed reuse (ADR 0010) is the caller's choice alone: these flags,
	// never .warden.yaml, so the commit under test cannot enable it.
	proofKeyFlag := fs.String("proof-key", "commit", "commit: accept only the commit's own note; tree: also accept a trusted proof of another commit with the same tree and a matching fingerprint (needs --branch, --runner and --key); equivalent: also accept a trusted proof of a commit with the same tree and the same parents, such as a --merge-result proof of the merge a forge's update-branch made (needs --key)")
	treeBranch := fs.String("branch", "", "with --proof-key tree: the branch the commit is gated for, which decides its effective policy")
	treeRunner := fs.String("runner", "", "with --proof-key tree (required): the runner identity the proof must have recorded")
	trustedAnchor := fs.String("trusted-anchor", "", "with --proof-key tree or equivalent: the full id of the reviewed commit reuse is judged against (#460), in place of <remote>/HEAD, /main or /master, which warden reads as the repository has them and cannot verify; read hash-verified. --json reports trusted_anchor with its source: caller, or the ref read")
	pushBase := fs.String("push-base", "", "with --proof-key tree: the full id of the commit the push diff is measured from (#460), in place of the remote branch refs, which warden cannot verify; it must be an ancestor of the commit. --json reports push_base with its source: caller, the ref read, or empty tree")
	noteObject := fs.String("note-object", "", "with --proof-key tree or equivalent: the full object id of the one note a proof may be lent from; it is read from the object store, never from refs/notes/warden, in one read that is hash-verified (bytes that do not hash to the id are refused, and --json reports proven_note_hash_verified: true, kiln#239), and must attest another commit with this commit's tree. proven_note then names the object judged, not one any ref or remote holds: also check proven_commit, and that the object is the one you expect to lend")
	release := fs.Bool("release", false, "ask whether the commit may be released: every step of steps.release, as committed there, passed on it in a run signed by a --key (required), read from this clone and the remote (ADR 0025). Without --against the list of release steps comes from the commit itself, so a release job should give --against")
	maxAge := fs.Duration("max-age", 0, "with --release: how old the run that counts may be, e.g. 72h; 0 is any age")
	var retiredPins retiredKeyPins
	fs.Var(&retiredPins, "retired-key", retiredKeyUsage)
	exclude := fs.String("exclude", "", "with --proof-key tree or equivalent: comma-separated commits whose proofs not to lend, ruled out by the caller (kiln#216); the next candidate is tried. Each is resolved like --commit, read hash-verified, and must name a commit, or the verify fails. With --note-object the only candidate is the commit the pinned note attests: excluding it lends nothing, it never falls through to another note")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if rejectExtraArgs(fs, stderr, "verify", "commit") {
		return 2
	}
	if *release || *maxAge != 0 {
		if msg := refuseRelease(fs, *keys, *maxAge); msg != "" {
			_, _ = fmt.Fprintln(stderr, "warden: "+msg)
			return 2
		}
		return runVerifyRelease(*commit, *against, splitList(*keys), *maxAge, *jsonOut, *quiet, stdout, stderr)
	}
	proofKey, err := domain.ParseProofKey(*proofKeyFlag)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "warden: %v\n", err)
		return 2
	}

	requirementsSet := false
	containerStepsSet := false
	minProfileSet := false
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "requirements":
			requirementsSet = true
		case "container-steps":
			containerStepsSet = true
		case "min-profile":
			minProfileSet = true
		}
	})
	var requiredContainerSteps []domain.StepName
	for _, name := range splitList(*containerSteps) {
		step := domain.StepName(name)
		if !step.Valid() {
			_, _ = fmt.Fprintln(stderr, "warden: invalid --container-steps name")
			return 2
		}
		requiredContainerSteps = append(requiredContainerSteps, step)
	}
	if (containerStepsSet && len(requiredContainerSteps) == 0) || (*containerImageID != "" && (len(requiredContainerSteps) == 0 || !domain.ValidContainerImageID(*containerImageID))) || (*rangeSpec != "" && len(requiredContainerSteps) > 0) {
		_, _ = fmt.Fprintln(stderr, "warden: --container-steps requires step names and single-commit verification; --container-image-id requires --container-steps and a sha256 image ID")
		return 2
	}
	var requirements domain.ExecutionRequirements
	if requirementsSet {
		if *requirementsFile == "" || *rangeSpec != "" {
			_, _ = fmt.Fprintln(stderr, "warden: --requirements needs a file and single-commit verification")
			return 2
		}
		var err error
		requirements, err = loadExecutionRequirements(*requirementsFile)
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "warden: invalid requirements: %v\n", err)
			return 2
		}
	}
	mins, code := parseMinProfile(minProfileSet, *minProfile, *rangeSpec, *keys, requirements, stderr)
	if code != 0 {
		return code
	}
	treeReq := treeVerifyRequest{key: proofKey, branch: *treeBranch, runner: *treeRunner, exclude: splitList(*exclude), noteObject: *noteObject, trustedAnchor: *trustedAnchor, pushBase: *pushBase, retired: retiredPins}
	if msg := treeReq.refuse(*keys, *rangeSpec, requirementsSet || containerStepsSet || len(mins) > 0, *allowExternal || *requireExternal); msg != "" {
		_, _ = fmt.Fprintln(stderr, "warden: "+msg)
		return 2
	}
	if msg := refuseReference(*against, *requireReference, *rangeSpec, *keys, proofKey); msg != "" {
		_, _ = fmt.Fprintln(stderr, "warden: "+msg)
		return 2
	}
	svc, err := newService(autoApprover{})
	if err != nil {
		return fail(stderr, err)
	}

	policy, err := externalPolicy(*allowExternal, *requireExternal)
	if err != nil {
		return fail(stderr, err)
	}
	// A range gate resolves its roster from the BASE ref (the trusted side), so it
	// gets its own resolution path — see runVerifyRange.
	if *rangeSpec != "" {
		return runVerifyRange(svc, rangeRequest{spec: *rangeSpec, keys: *keys, retired: retiredPins, requireSigned: *requireSigned, skipMerges: *skipMerges, mins: mins, policy: policy, requireReference: *requireReference},
			*jsonOut, *quiet, stdout, stderr)
	}

	// An explicit --key wins; otherwise fall back to the committed .warden.yaml
	// roster, so a repo enforces trusted provenance without passing fingerprints.
	trusted, fromRoster := resolveTrustedKeys(svc, *keys)
	reuse := proofKey == domain.ProofKeyTree || proofKey == domain.ProofKeyEquivalent
	if reuse || len(retiredPins) > 0 {
		// Reuse trusts only what the caller pins (#501), and a pinned
		// retired key is a pin like --key (#503): never the roster in the
		// checkout under test, even when --key is empty and only
		// --retired-key was given.
		trusted, fromRoster = splitList(*keys), false
	}
	retired := 0
	switch {
	case fromRoster:
		svc, retired = withRosterRetired(svc)
	case !reuse:
		// The proof keys take the pins through their options.
		svc = svc.WithPinnedRetiredKeys(retiredPins)
	}
	pinned := len(trusted) > 0 || len(retiredPins) > 0
	var res service.VerifyResult
	switch {
	case proofKey == domain.ProofKeyTree:
		res, err = svc.VerifyTreeKeyed(*commit, service.TreeProofOptions{Branch: *treeBranch, Runner: *treeRunner, Exclude: treeReq.exclude, NoteObject: *noteObject, TrustedAnchor: *trustedAnchor, PushBase: *pushBase, RetiredKeys: retiredPins}, trusted...)
	case proofKey == domain.ProofKeyEquivalent:
		res, err = svc.VerifyEquivalent(*commit, service.EquivalentOptions{Exclude: treeReq.exclude, NoteObject: *noteObject, TrustedAnchor: *trustedAnchor, RetiredKeys: retiredPins}, trusted...)
	case requirementsSet:
		res, err = svc.VerifyRequirementsWithProfiles(*commit, policy, requirements, mins, trusted...)
	case len(mins) > 0:
		res, err = svc.VerifyMinProfile(*commit, policy, mins, trusted...)
	default:
		res, err = svc.VerifyWithPolicy(*commit, policy, trusted...)
	}
	if err != nil {
		return fail(stderr, err)
	}
	if !reuse {
		res.RetiredKeys = retiredPins
	}
	var reference *domain.ReferenceComparison
	if *against != "" && res.Validated {
		// The commit the verification resolved, not the word the caller gave:
		// one resolution, compared and printed.
		cmp, err := svc.ReferenceSteps(*against, res.SHA, res.Record, res.Carried...)
		if err != nil {
			return fail(stderr, err)
		}
		reference = &cmp
	}
	referenceMissing := *requireReference && reference != nil && (len(reference.Missing)+laneChanges(*reference) > 0 || reference.Error != "")

	containerRefused := len(requiredContainerSteps) > 0 && (!res.Validated || !res.Trusted || res.External || res.Record == nil || !res.Record.ContainerChecks(requiredContainerSteps, *containerImageID))
	if containerRefused {
		res.Validated = false
	}
	signatureMissing := *requireSigned && !res.SignatureValid && !res.CarriedTrust
	if signatureMissing {
		res.Validated = false
	}
	if referenceMissing {
		res.Validated = false
	}
	if *jsonOut && !*quiet {
		// Checks this command adds over the service's verification, judged
		// apart from the scope: an affected note never passes the container
		// check above, which requires a validated result.
		containerMissing := len(requiredContainerSteps) > 0 &&
			(!res.Trusted || res.External || res.Record == nil || !res.Record.ContainerChecks(requiredContainerSteps, *containerImageID))
		claim := svc.ClaimScope(res, res.Validated, !signatureMissing && !containerMissing)
		if code := printVerifyJSON(stdout, stderr, res, claim, containerMissing, signatureMissing, reference, referenceMissing); code != 0 {
			return code
		}
	} else if !*quiet {
		if fromRoster {
			if retired > 0 {
				_, _ = fmt.Fprintf(stdout, "warden: requiring a trusted signer from .warden.yaml (%d key(s), %d retired, each only up to its last_signed)\n", len(trusted), retired)
			} else {
				_, _ = fmt.Fprintf(stdout, "warden: requiring a trusted signer from .warden.yaml (%d key(s))\n", len(trusted))
			}
		}
		switch {
		case len(res.RequirementFailures) > 0:
			_, _ = fmt.Fprintf(stdout, "unverified %s — %s; run the checks\n", short(res.SHA), strings.Join(res.RequirementFailures, "; "))
		case containerRefused:
			_, _ = fmt.Fprintf(stdout, "unverified %s — required trusted container execution evidence is missing or does not match; run the checks\n", short(res.SHA))
		case signatureMissing && (res.Record == nil || !res.Record.NewerFormat):
			_, _ = fmt.Fprintf(stdout, "unverified %s — a valid signature is required\n", short(res.SHA))
		case referenceMissing:
			next := "; run the checks"
			if n := len(reference.ListedButAdvisory); n > 0 && n == len(reference.Missing) {
				next = "" // the line says what to do; the same checks would end the same way
			}
			if len(reference.Missing) == 0 && reference.Error == "" {
				// Only the lists or their platforms: no run changes those.
				next = "; restore the target's lists and platforms, or have the change reviewed"
			}
			_, _ = fmt.Fprintf(stdout, "unverified %s — %s: %s%s\n", short(res.SHA), referenceReason(*reference), referenceLine(*reference), next)
		case proofKey == domain.ProofKeyTree, proofKey == domain.ProofKeyEquivalent:
			printVerifyTree(stdout, res, proofKey, pinned, *noteObject != "")
		default:
			printVerify(stdout, res, pinned)
			if res.Validated {
				printConformance(stdout, res.Conformance)
				printReference(stdout, reference)
			}
		}
	}
	if res.Validated {
		return 0
	}
	return 1
}

// parseMinProfile resolves --min-profile and refuses the invocations a minimum
// profile cannot be checked under. It returns a non-zero exit code on refusal.
//
// A minimum profile is a consumer-side control, so for a single commit it
// demands an explicitly pinned --key: the roster fallback reads .warden.yaml
// from the checkout under test, which is the input being judged. The same holds
// for a version 2 requirements file that names a profile. A --range is
// different: it reads its roster from the BASE ref, the trusted side, so it
// takes the flag without --key; with neither a key nor a base roster every
// noted commit fails the profile's trust clause, and says so.
func parseMinProfile(set bool, value, rangeSpec, keys string, requirements domain.ExecutionRequirements, stderr io.Writer) (mins []domain.ComplianceProfile, code int) {
	if set {
		p, err := domain.ParseComplianceProfile(value)
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "warden: invalid --min-profile: %v\n", err)
			return nil, 2
		}
		mins = append(mins, p)
	}
	if rangeSpec != "" {
		return mins, 0
	}
	if (len(mins) > 0 || requirements.Profile != nil) && len(splitList(keys)) == 0 {
		_, _ = fmt.Fprintln(stderr, "warden: a minimum profile needs a pinned --key; a roster read from the checkout under test cannot vouch for that checkout")
		return nil, 2
	}
	return mins, 0
}

// printConformance lists, for a passing note, exactly which profile clauses
// were checked and which this release leaves unchecked, so a pass is never
// read as covering more than it did.
func printConformance(w io.Writer, reports []service.ConformanceReport) {
	for _, r := range reports {
		_, _ = fmt.Fprintf(w, "  conforms to %s; checked: %s\n", r.Min, strings.Join(r.Checked, "; "))
		if len(r.Deferred) > 0 {
			_, _ = fmt.Fprintf(w, "  not checked by this release: %s\n", strings.Join(r.Deferred, "; "))
		}
	}
}

// resolveTrustedKeys returns the effective trusted-signer set for a
// single-commit `warden verify` and whether it came from the committed roster.
// An explicit --key list wins outright; otherwise the working-tree .warden.yaml
// `trusted_keys` roster supplies it, so committing a roster turns on
// trusted-signed enforcement without a flag on every call. A config-load error
// degrades to "no roster" — verify never hard-fails on it.
//
// Reading the roster from the working tree is safe here because single-commit
// verify is a local convenience (you trust your own checkout). CI provenance-skip
// that gates a commit it did not produce should pin --key explicitly rather than
// trust an in-tree roster; a range gate does this structurally by reading the
// roster from its base ref (see resolveRangeTrustedKeys).
func resolveTrustedKeys(svc *service.Service, keyFlag string) (keys []string, fromRoster bool) {
	if strings.TrimSpace(keyFlag) != "" {
		return splitList(keyFlag), false
	}
	cfg, err := svc.Config()
	if err != nil || (len(cfg.TrustedKeys) == 0 && len(cfg.RetiredKeys) == 0) {
		return nil, false
	}
	return cfg.TrustedKeys, true
}

// withRosterRetired returns svc judging the committed roster's retired keys
// within their bound (ADR 0014 §3, #497), and how many there are. Only for a
// roster-mode verify: pinned keys replace the roster, retired keys included.
func withRosterRetired(svc *service.Service) (judged *service.Service, retired int) {
	cfg, err := svc.Config()
	if err != nil || len(cfg.RetiredKeys) == 0 {
		return svc, 0
	}
	return svc.WithRetiredKeys(cfg.RetiredKeys), len(cfg.RetiredKeys)
}

// runVerifyRange gates a BASE..HEAD range: it exits 0 only when every commit
// carries provenance to the required depth, and non-zero (with per-commit
// reasons) otherwise. This is the primitive a PR required-check or a
// pre-receive hook wraps — see docs/adr/0002. The CLI passes intent (an explicit
// --key, or "use the committed roster"); the service resolves the roster from the
// trusted BASE ref, so the trust invariant lives in the core, not here.
func runVerifyRange(svc *service.Service, req rangeRequest, jsonOut, quiet bool, stdout, stderr io.Writer) int {
	base, head, ok := parseRange(req.spec)
	if !ok {
		_, _ = fmt.Fprintf(stderr, "warden: --range must be BASE..HEAD (two-dot), e.g. origin/main..HEAD; got %q\n", req.spec)
		return 2
	}
	opts := service.RangeVerifyOptions{
		RequireSigned:         req.requireSigned,
		SkipMerges:            req.skipMerges,
		ExternalPolicy:        req.policy,
		MinProfiles:           req.mins,
		RequireReferenceSteps: req.requireReference,
	}
	if k := strings.TrimSpace(req.keys); k != "" || len(req.retired) > 0 {
		// Explicit pins win outright, retired ones included (#503).
		opts.TrustedKeys, opts.RetiredKeys = splitList(k), req.retired
	} else {
		opts.UseRoster = true // let the service read the roster from the base ref
	}
	res, err := svc.VerifyRange(base, head, opts)
	if err != nil {
		return fail(stderr, err)
	}
	if !quiet {
		if res.RosterFromBase && !jsonOut {
			_, _ = fmt.Fprintf(stdout, "warden: requiring a trusted signer from %s:.warden.yaml (%d key(s))\n", base, len(res.Effective.TrustedKeys))
		}
		if !jsonOut {
			for _, p := range res.Profiles {
				_, _ = fmt.Fprintf(stdout, "warden: requiring compliance profile %s (%s)\n", p.Profile, profileSource(p, base))
			}
		}
		if jsonOut {
			if code := printRangeJSON(stdout, stderr, res); code != 0 {
				return code
			}
		} else {
			printRange(stdout, res)
		}
	}
	if res.OK() {
		return 0
	}
	return 1
}

// rangeRequest is what `verify --range` asks the range gate for.
type rangeRequest struct {
	spec, keys    string
	retired       []domain.RetiredKey
	requireSigned bool
	skipMerges    bool
	mins          []domain.ComplianceProfile
	policy        service.ExternalPolicy
	// requireReference fails a commit missing a step the BASE policy runs.
	requireReference bool
}

// profileSource says where a range gate's profile came from, for the human
// report.
func profileSource(p service.RangeProfile, base string) string {
	switch {
	case p.FromBase && p.FromFlag:
		return "from " + base + ":.warden.yaml and --min-profile"
	case p.FromBase:
		return "from " + base + ":.warden.yaml"
	default:
		return "from --min-profile"
	}
}

// parseRange splits a two-dot "BASE..HEAD" spec. It rejects the three-dot
// symmetric-difference form (git's `A...B`) — a provenance gate must walk a
// definite ancestry range, not a symmetric diff — and any spec missing an
// endpoint.
func parseRange(spec string) (base, head string, ok bool) {
	if strings.Contains(spec, "...") {
		return "", "", false
	}
	b, h, found := strings.Cut(spec, "..")
	if !found || b == "" || h == "" {
		return "", "", false
	}
	return b, h, true
}

// printVerify renders a verify result, including signature provenance.
func printVerify(w io.Writer, res service.VerifyResult, pinned bool) {
	if res.Validated {
		_, _ = fmt.Fprintf(w, "validated %s", short(res.SHA))
		if res.Record != nil {
			_, _ = fmt.Fprintf(w, " (%s, %d steps, %s", res.Record.RunID, len(res.Record.StepsRun), res.Record.Integrity())
			_, _ = fmt.Fprintf(w, "%s)", signerNote(res))
			if res.Record.Scope != nil {
				_, _ = fmt.Fprintf(w, "\n  scope: %s", res.Record.Scope.Summary())
			}
		}
		_, _ = fmt.Fprintln(w)
		return
	}
	// A sound note refused only for its KIND is not a missing note. Reporting
	// "no intact warden note" about one sitting right there sends the reader
	// hunting for the wrong thing entirely.
	if res.ExternalRefused && res.External {
		_, _ = fmt.Fprintf(w, "unverified %s — carries an EXTERNAL CI-run attestation, which is not "+
			"accepted by default; pass --allow-external to accept it\n", short(res.SHA))
		return
	}
	if res.ExternalRefused && !res.External {
		_, _ = fmt.Fprintf(w, "unverified %s — --require-external was given and this is a local warden "+
			"attestation, not a record of a CI run\n", short(res.SHA))
		return
	}
	// A rechecked note (ADR 0013) that does not hold: name every reason
	// verify recomputed. Its steps did run; something else failed.
	if res.Record != nil && !res.Record.IsPlainReattest() && len(res.RecheckWhy) > 0 {
		_, _ = fmt.Fprintf(w, "unverified %s — %s: %s\n", short(res.SHA), domain.ReasonRecheckRefused, strings.Join(res.RecheckWhy, "; "))
		return
	}
	// Refused only because it re-attests commit-scoped verdicts that never
	// ran on this commit (ADR 0011). The reason names the steps and the fix.
	if res.RecheckRefused {
		_, _ = fmt.Fprintf(w, "unverified %s — %s: %s\n", short(res.SHA), domain.ReasonNotRechecked,
			service.NotRecheckedReason(res.SHA, res.NotRechecked, res.RecheckWhy...))
		return
	}
	// Refused only for its scope: a sound, trusted note of a partial check.
	// Name it as that, with the scope it records, rather than as unverified
	// for some reason the reader would go looking for.
	if res.ScopeRefused && res.Record != nil {
		_, _ = fmt.Fprintf(w, "unverified %s — %s: the note attests an affected-scope run (%s), "+
			"not a full validation; verifiers refuse it by default; run the checks\n",
			short(res.SHA), domain.ReasonAffectedScope, res.Record.Scope.Summary())
		return
	}
	// THERE IS NO NOTE. This has to be settled before any branch that describes
	// a note's properties, because `Signed` is false for two different worlds:
	// a note carrying no signature, and no note at all. With a pinned roster the
	// second was reaching `pinned && !res.Signed` and being reported as the
	// first — telling the reader to go looking for an unsigned note that does
	// not exist.
	//
	// Record is the exact discriminator: VerifyWithPolicy returns an ERROR when
	// the note cannot be read, so a nil Record means absent, never unreadable.
	if res.Record == nil {
		_, _ = fmt.Fprintf(w, "unverified %s — %s; run the checks\n", short(res.SHA), noNoteHint)
		return
	}
	if res.Record.NewerFormat {
		_, _ = fmt.Fprintf(w, "unverified %s — %s\n", short(res.SHA), domain.DefectNewerFormat)
		return
	}
	// Give a specific reason when a pinned key is what failed.
	if pinned && res.Signed && res.SignatureValid && !res.Trusted {
		_, _ = fmt.Fprintf(w, "unverified %s — signed by untrusted key %s; run the checks\n", short(res.SHA), res.Signer)
		return
	}
	if pinned && res.Signed && !res.SignatureValid {
		_, _ = fmt.Fprintf(w, "unverified %s — signature does not verify; run the checks\n", short(res.SHA))
		return
	}
	if pinned && !res.Signed {
		_, _ = fmt.Fprintf(w, "unverified %s — note is unsigned but a trusted key was required; run the checks\n", short(res.SHA))
		return
	}
	// A note exists, and the signature is not what failed. What is left is that
	// it does not ATTEST this commit: an empty evidence chain, or a record bound
	// to a different commit because history was rewritten under it. Saying "no
	// intact warden note" about a note sitting right there is the same wrong
	// diagnosis in the opposite direction — `warden doctor` calls this case
	// UNBOUND, and `warden why` will print the record.
	_, _ = fmt.Fprintf(w, "unverified %s — a warden note exists but does not attest this commit "+
		"(empty evidence chain, or bound to another commit after a rewrite); run `warden why %s`\n",
		short(res.SHA), short(res.SHA))
}

// gateDepth names, for the human summary, how strict this gate was — so a green
// result is not mistaken for more assurance than it checked. It reads the
// EFFECTIVE options (roster already resolved from the base ref).
func gateDepth(opts service.RangeVerifyOptions) string {
	switch {
	case len(opts.TrustedKeys) > 0:
		return "trusted-signed"
	case opts.RequireSigned:
		return "signed"
	default:
		return "attested"
	}
}

// noNoteHint is what both verify reports say about a commit without a note.
// The absence is observed; its cause is not. A push with --no-verify, a commit
// made outside warden and a commit the forge made (an update-branch merge, a
// merge commit) all look the same here, so the text names all three and
// asserts none.
const noNoteHint = "no warden note: no gate recorded this commit " +
	"(a push with --no-verify, a commit made outside warden, " +
	"or one the forge made, such as an update-branch merge)"

// reasonHint turns a machine reason into a one-line explanation for the human
// report.
func reasonHint(r domain.VerifyReason) string {
	switch r {
	case domain.ReasonReferenceSteps:
		return "the note did not run a step the target policy runs, and --require-reference-steps was given"
	case domain.ReasonReferenceUnavailable:
		return "no comparison with the target policy could be made, and --require-reference-steps was given"
	case domain.ReasonExternal:
		return "attestation kind does not satisfy the external-run policy"
	case domain.ReasonMissing:
		return noNoteHint
	case domain.ReasonUnreadable:
		return "warden note is present but could not be decoded (malformed JSON — a hand-edit, or `git notes merge` concatenating two records); restore the blob, re-committing will not fix it"
	case domain.ReasonNewerFormat:
		return domain.DefectNewerFormat
	case domain.ReasonBrokenChain:
		return "note present but does not attest this commit (broken/transplanted)"
	case domain.ReasonUnsigned:
		return "note is unsigned or its signature does not verify"
	case domain.ReasonUntrusted:
		return "signed by a key outside the trusted set"
	case domain.ReasonProfile:
		return "provenance is sound, but the note does not conform to a required compliance profile"
	case domain.ReasonAffectedScope:
		return "provenance is sound, but the note attests an affected-scope run (per-workspace checks for the affected workspaces only), which is not accepted as a full validation; a push span it covers is refused with it"
	case domain.ReasonRecheckRefused:
		return "recheck-refused: the note is a rechecked re-attestation (ADR 0013) that does not hold; each reason follows"
	case domain.ReasonNotRechecked:
		return "provenance is sound, but the note re-attests a tree-identical commit's run whose commit-scoped steps never ran on this commit (ADR 0011); run the gate on this commit"
	case domain.ReasonForgeAuthored:
		return "authored by the forge (squash merge, web edit, or a bot), signed by its key — no developer machine was in this commit's path, so no local gate could have run; allow these with forge.accept_authored in .warden.yaml"
	default:
		return "ok"
	}
}

// countCovered tallies commits that passed via a covering push-span rather
// than a note of their own.
func countCovered(res service.RangeVerifyResult) int {
	n := 0
	for i := range res.Commits {
		if res.Commits[i].CoveredBy != "" {
			n++
		}
	}
	return n
}

// countProfileUnchecked tallies commits that passed while a profile applied
// without being checked against it (forge-accepted: no record to recompute).
func countProfileUnchecked(res service.RangeVerifyResult) int {
	n := 0
	for i := range res.Commits {
		if res.Commits[i].ProfileUnchecked {
			n++
		}
	}
	return n
}

// countForgeAccepted tallies commits that passed because the forge signed them,
// not because warden gated them.
func countForgeAccepted(res service.RangeVerifyResult) int {
	n := 0
	for i := range res.Commits {
		if res.Commits[i].ForgeSigner != "" {
			n++
		}
	}
	return n
}

// printRange renders the human-readable range-gate result: a per-failure line
// for anything that did not pass, then a one-line verdict naming the depth.
func printRange(w io.Writer, res service.RangeVerifyResult) {
	fails := res.Failures()
	for i := range fails {
		v := &fails[i]
		hint := reasonHint(v.Reason)
		if v.Reason == domain.ReasonReferenceSteps && len(v.ReferenceMissing) == 0 {
			hint = "a release or schedule check differs from the target, and --require-reference-steps was given"
		}
		_, _ = fmt.Fprintf(w, "  ✗ %s — %s\n", short(v.SHA), hint)
		for _, f := range v.ProfileFailures {
			_, _ = fmt.Fprintf(w, "      %s\n", f)
		}
		if v.Reason == domain.ReasonRecheckRefused {
			for _, why := range v.NotRecheckedWhy {
				_, _ = fmt.Fprintf(w, "      %s\n", why)
			}
		}
		if len(v.NotRechecked) > 0 {
			_, _ = fmt.Fprintf(w, "      %s\n", service.NotRecheckedReason(v.SHA, v.NotRechecked, v.NotRecheckedWhy...))
		}
		if v.Reason == domain.ReasonReferenceSteps || v.Reason == domain.ReasonReferenceUnavailable {
			printRangeReference(w, "      ", res.BaseRef, *v)
		}
	}
	// A commit that passed but did not run a step the BASE policy runs is
	// named, so the green below is never read as "ran everything the target
	// runs" (ADR 0020). It decides nothing without --require-reference-steps.
	for i := range res.Commits {
		if v := res.Commits[i]; v.OK() && (len(v.ReferenceMissing)+len(v.ReferenceUnlisted)+len(v.ReferenceReplatformed) > 0 || v.ReferenceError != "") {
			_, _ = fmt.Fprintf(w, "  ! %s\n", short(v.SHA))
			printRangeReference(w, "      ", res.BaseRef, v)
		}
	}
	if len(fails) == 0 {
		_, _ = fmt.Fprintf(w, "verified %d commit(s) in %s..%s (%s)\n", len(res.Commits), short(res.Base), short(res.Head), gateDepth(res.Effective))
		// Say how many passed by span rather than by their own note, so a reader
		// can tell "individually attested" from "published by a gated push" —
		// green should not hide which claim is being made.
		if n := countCovered(res); n > 0 {
			_, _ = fmt.Fprintf(w, "  (%d covered by a gated push's signed span, not individually attested)\n", n)
		}
		// A forge-accepted commit was never gated by anything. Reporting it
		// beside the total would let a green range imply checks that did not
		// run, which is the one thing this gate exists not to do.
		if n := countForgeAccepted(res); n > 0 {
			_, _ = fmt.Fprintf(w, "  (%d accepted as forge-authored — the forge signed them; warden ran NO checks on them)\n", n)
		}
		// Name the profiles only when one applied: without one, the gate is the
		// gate it always was and must not read as profile-checked.
		if len(res.Profiles) > 0 {
			_, _ = fmt.Fprintf(w, "  every noted commit conforms to %s\n", profileList(res.Profiles))
		}
		if n := countProfileUnchecked(res); n > 0 {
			_, _ = fmt.Fprintf(w, "  (%d forge-accepted commit(s) NOT profile-checked — no warden record to recompute)\n", n)
		}
		return
	}
	want := gateDepth(res.Effective) + " provenance"
	if len(res.Profiles) > 0 {
		want += " conforming to " + profileList(res.Profiles)
	}
	_, _ = fmt.Fprintf(w, "FAILED: %d of %d commit(s) in %s..%s lack %s\n", len(fails), len(res.Commits), short(res.Base), short(res.Head), want)
}

// profileList joins a range gate's profiles for one line of output.
func profileList(ps []service.RangeProfile) string {
	names := make([]string, len(ps))
	for i, p := range ps {
		names[i] = p.Profile.String()
	}
	return strings.Join(names, " and ")
}

// rangeExport is the stable JSON shape a CI job or the Phase-2 action consumes.
// Profiles is additive: absent when no profile was enforced.
type rangeExport struct {
	Base     string                 `json:"base"`
	Head     string                 `json:"head"`
	Depth    string                 `json:"depth"`
	OK       bool                   `json:"ok"`
	Total    int                    `json:"total"`
	Failed   int                    `json:"failed"`
	Profiles []rangeProfileExport   `json:"profiles,omitempty"`
	Commits  []domain.CommitVerdict `json:"commits"`
}

// rangeProfileExport is one enforced minimum profile and where it came from.
type rangeProfileExport struct {
	Profile  string `json:"profile"`
	FromBase bool   `json:"from_base"`
	FromFlag bool   `json:"from_flag"`
}

// exportProfiles converts a range gate's profiles for JSON output.
func exportProfiles(ps []service.RangeProfile) []rangeProfileExport {
	var out []rangeProfileExport
	for _, p := range ps {
		out = append(out, rangeProfileExport{Profile: p.Profile.String(), FromBase: p.FromBase, FromFlag: p.FromFlag})
	}
	return out
}

// printRangeJSON emits the range result as JSON. It returns a non-zero CLI code
// only on an encode failure; the pass/fail exit is decided by the caller from
// res.OK so --json and text share one exit contract.
func printRangeJSON(stdout, stderr io.Writer, res service.RangeVerifyResult) int {
	out := rangeExport{
		Base:     res.Base,
		Head:     res.Head,
		Depth:    gateDepth(res.Effective),
		OK:       res.OK(),
		Total:    len(res.Commits),
		Failed:   len(res.Failures()),
		Profiles: exportProfiles(res.Profiles),
		Commits:  res.Commits,
	}
	enc := json.NewEncoder(stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(out); err != nil {
		return fail(stderr, err)
	}
	return 0
}

// signerNote describes the signature state for a validated line.
func signerNote(res service.VerifyResult) string {
	switch {
	case res.CarriedTrust:
		// Say whose run this actually was, and on which commit. Printing "signed by
		// trusted <fp>" here would be the misreading #212 §7 already fell for once:
		// it looks like the note in front of you was signed by that key, when in
		// fact the key signed a DIFFERENT commit and this note inherits the claim
		// through identical trees.
		src, signer := "", ""
		if res.Record != nil {
			src = short(res.Record.ReattestedFrom)
			if orig := res.Record.CarriedOriginal; orig != nil {
				signer = orig.SignerFingerprint()
			}
		}
		return fmt.Sprintf(", re-attested from %s whose run was signed by trusted %s (identical trees)", src, signer)
	case res.Trusted:
		return fmt.Sprintf(", signed by trusted %s", res.Signer)
	case res.SignatureValid:
		return fmt.Sprintf(", signed by %s", res.Signer)
	case res.Signed:
		return ", signature INVALID"
	default:
		return ", unsigned"
	}
}

// externalPolicy maps the two flags onto a policy, refusing the combination that
// asks for both at once.
//
// --allow-external and --require-external are not a spectrum a caller can hold
// simultaneously: one widens what is accepted and the other narrows it. Picking
// a winner silently would mean a gate enforcing something other than what its
// invocation says, which is the failure this whole area keeps producing.
func externalPolicy(allow, require bool) (service.ExternalPolicy, error) {
	switch {
	case allow && require:
		return service.ExternalReject, fmt.Errorf(
			"--allow-external and --require-external are contradictory: one widens what is accepted, the other narrows it")
	case require:
		return service.ExternalRequire, nil
	case allow:
		return service.ExternalAllow, nil
	default:
		return service.ExternalReject, nil
	}
}

// loadExecutionRequirements bounds policy input and rejects unknown fields and trailing JSON.
func loadExecutionRequirements(path string) (domain.ExecutionRequirements, error) {
	var result domain.ExecutionRequirements
	if err := loadProtectedJSON(path, &result); err != nil {
		return result, err
	}
	return result, result.Validate()
}

func loadProtectedJSON(path string, result any) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	const limit = 1 << 20
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return err
	}
	if len(data) > limit {
		return fmt.Errorf("file exceeds 1 MiB")
	}
	if err := rejectDuplicateJSONKeys(json.NewDecoder(strings.NewReader(string(data)))); err != nil {
		return err
	}
	dec := json.NewDecoder(strings.NewReader(string(data)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(result); err != nil {
		return err
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return fmt.Errorf("expected a single JSON object")
	}
	return nil
}

// Reject ambiguous policy objects rather than accepting the last duplicate key.
func rejectDuplicateJSONKeys(dec *json.Decoder) error {
	token, err := dec.Token()
	if err != nil {
		return err
	}
	delimiter, ok := token.(json.Delim)
	if !ok {
		return nil
	}
	switch delimiter {
	case '{':
		seen := make(map[string]bool)
		for dec.More() {
			key, err := dec.Token()
			if err != nil {
				return err
			}
			name, ok := key.(string)
			if !ok {
				return fmt.Errorf("invalid JSON object key")
			}
			if seen[name] {
				return fmt.Errorf("duplicate JSON object key %q", name)
			}
			seen[name] = true
			if err := rejectDuplicateJSONKeys(dec); err != nil {
				return err
			}
		}
	case '[':
		for dec.More() {
			if err := rejectDuplicateJSONKeys(dec); err != nil {
				return err
			}
		}
	default:
		return fmt.Errorf("unexpected JSON delimiter")
	}
	_, err = dec.Token()
	return err
}

// verifyExport is single-commit `verify --json`: the verdict, and what CI may
// rely on per workspace (design 0006, Phase B). The exit code is the same as
// without --json; the warden-verify action reads its scope outputs from here
// rather than from the human text.
type verifyExport struct {
	Commit    string `json:"commit"`
	Validated bool   `json:"validated"`
	Trusted   bool   `json:"trusted"`
	Signer    string `json:"signer,omitempty"`
	External  bool   `json:"external"`
	// Scope is "full" when the commit validated, "affected" when a sound,
	// trusted note was refused only for attesting an affected-scope run, and
	// "none" otherwise.
	Scope service.ScopeClaimKind `json:"scope"`
	// ValidatedWorkspaces are the workspaces checked on exactly this tree:
	// every one for a full scope, the selection for an affected one, none
	// otherwise. Always an array.
	ValidatedWorkspaces []string `json:"validated_workspaces"`
	// Failures names the checks a refused note failed, for a reader.
	Failures []string `json:"failures,omitempty"`
	// RecordScope is the scope the note records, when the claim rests on it.
	RecordScope *domain.RunScope `json:"record_scope,omitempty"`
	// Reference is the target policy the note's steps were compared with
	// (--against, ADR 0020); absent when none was named. The two lists name
	// what the note did not run that the reference runs, and the reverse.
	Reference        *domain.ReferenceComparison `json:"reference,omitempty"`
	ReferenceMissing []domain.StepName           `json:"steps_missing_from_reference,omitempty"`
	ReferenceExtra   []domain.StepName           `json:"steps_not_in_reference,omitempty"`
	// ReferenceUnlisted is CommitVerdict's field for one commit.
	ReferenceUnlisted     []domain.ElsewhereStep `json:"lane_steps_missing_from_reference,omitempty"`
	ReferenceReplatformed []domain.LanePlatform  `json:"lane_steps_on_other_platform,omitempty"`
	// Timings are the step durations the note records (#432), and whether
	// they carry a valid signature by the note's own key. Metadata: neither
	// affects validated, trusted or the exit code.
	Timings       *domain.RunTimings `json:"timings,omitempty"`
	TimingsSigned *bool              `json:"timings_signed,omitempty"`
	// ProofKey and ProvenCommit are set only by --proof-key tree (ADR 0010)
	// and --proof-key equivalent (ADR 0012): how a validated verdict was
	// reached, and the commit whose proof it rests on — commit itself, or
	// another commit with the same tree (and, for equivalent, parents).
	ProofKey     string `json:"proof_key,omitempty"`
	ProvenCommit string `json:"proven_commit,omitempty"`
	// ProvenNote is the note object the proof was read from: the one the
	// caller pinned with --note-object (kiln#239), or, unpinned, the blob
	// refs/notes/warden held for proven_commit when warden read it (#442).
	// It names the object judged, not one any ref or remote holds: a
	// consumer must also check proven_commit, and that the object is the one
	// it expects to lend.
	ProvenNote string `json:"proven_note,omitempty"`
	// ProvenNoteHashVerified is true when proven_note's bytes were read once
	// and recomputed to hash to proven_note (kiln#239), pinned or not. A
	// consumer lending a proof should require it: a warden that does not
	// check omits it.
	ProvenNoteHashVerified bool `json:"proven_note_hash_verified,omitempty"`
	// TrustedAnchor and PushBase are the inputs a reuse verify read and where
	// each came from (#460): "caller" when pinned, otherwise the ref read,
	// which nothing verifies, or "empty tree" for the gate's no-base case.
	TrustedAnchor *refInput `json:"trusted_anchor,omitempty"`
	// RetiredKeys are the retired signers the caller pinned (#501), each
	// with the last_signed bound it vouches within.
	RetiredKeys []retiredKeyExport `json:"retired_keys,omitempty"`
	PushBase    *refInput          `json:"push_base,omitempty"`
	// TreeRefusals are the tree-identical proofs that were refused, with
	// every reason, so "refused" reads apart from "no proof". Under the
	// equivalent key these are the same-tree candidates too.
	TreeRefusals []treeRefusalExport `json:"tree_refusals,omitempty"`
	// NotRechecked names, on a refused re-attestation, the commit-scoped
	// steps that never ran on this commit (ADR 0011). The fix is to run the
	// gate on it.
	NotRechecked []domain.StepName `json:"not_rechecked,omitempty"`
}

// refInput is one commit a verify took as given, and where from.
type refInput struct {
	Commit string `json:"commit"`
	Source string `json:"source"`
}

func refInputOf(commit, source string) *refInput {
	if commit == "" {
		return nil
	}
	return &refInput{Commit: commit, Source: source}
}

type treeRefusalExport struct {
	Commit  string   `json:"commit"`
	Reasons []string `json:"reasons"`
}

func printVerifyJSON(stdout, stderr io.Writer, res service.VerifyResult, claim service.ScopeClaim, containerMissing, signatureMissing bool, reference *domain.ReferenceComparison, referenceMissing bool) int {
	out := verifyExport{
		Commit:              res.SHA,
		Validated:           res.Validated,
		Trusted:             res.Trusted,
		Signer:              res.Signer,
		External:            res.External,
		Scope:               claim.Kind,
		ValidatedWorkspaces: claim.ValidatedWorkspaces,
		Failures:            append([]string{}, res.RequirementFailures...),
	}
	if claim.Kind != service.ScopeClaimNone && res.Record != nil {
		out.RecordScope = res.Record.Scope
	}
	if res.Record != nil && res.Record.Timings != nil {
		signed := res.Record.TimingsSigned()
		out.Timings, out.TimingsSigned = res.Record.Timings, &signed
	}
	out.ProofKey, out.ProvenCommit, out.ProvenNote = string(res.ProofKey), res.ProvenCommit, res.ProvenNote
	out.ProvenNoteHashVerified = res.ProvenNote != "" && res.ProvenNoteHashVerified
	out.TrustedAnchor = refInputOf(res.AnchorCommit, res.AnchorSource)
	for _, r := range res.RetiredKeys {
		out.RetiredKeys = append(out.RetiredKeys, retiredKeyExport{Key: r.Key, LastSigned: r.LastSigned})
	}
	out.PushBase = refInputOf(res.PushBaseCommit, res.PushBaseSource)
	for _, c := range res.TreeCandidates {
		out.TreeRefusals = append(out.TreeRefusals, treeRefusalExport{Commit: c.Commit, Reasons: c.Refusals})
	}
	if res.TreeRefusal != "" && !res.Validated {
		out.Failures = append(out.Failures, res.TreeRefusal)
	}
	switch {
	case res.Validated:
		out.Failures = nil
	case res.ScopeRefused:
		out.Failures = append(out.Failures, string(domain.ReasonAffectedScope))
	}
	if !res.Validated && res.Record != nil && !res.Record.IsPlainReattest() && len(res.RecheckWhy) > 0 {
		out.Failures = append(out.Failures, string(domain.ReasonRecheckRefused)+": "+strings.Join(res.RecheckWhy, "; "))
	}
	if !res.Validated && len(res.NotRechecked) > 0 {
		out.NotRechecked = res.NotRechecked
		out.Failures = append(out.Failures, string(domain.ReasonNotRechecked)+": "+service.NotRecheckedReason(res.SHA, res.NotRechecked, res.RecheckWhy...))
	}
	if containerMissing && !res.Validated {
		out.Failures = append(out.Failures, "required trusted container execution evidence is missing or does not match")
	}
	if signatureMissing {
		out.Failures = append(out.Failures, "a valid signature is required")
	}
	if reference != nil {
		out.Reference = reference
		out.ReferenceMissing, out.ReferenceExtra = reference.Missing, reference.Extra
		out.ReferenceUnlisted, out.ReferenceReplatformed = reference.Unlisted, reference.Replatformed
	}
	if referenceMissing {
		out.Failures = append(out.Failures, string(referenceReason(*reference))+": "+referenceLine(*reference))
	}
	if !res.Validated && res.Record != nil && res.Record.NewerFormat {
		out.Failures = append(out.Failures, string(domain.ReasonNewerFormat)+": "+domain.DefectNewerFormat)
	}
	if !res.Validated && len(out.Failures) == 0 {
		out.Failures = append(out.Failures, "no intact, trusted note attests this commit")
	}
	return writeJSON(stdout, stderr, out)
}

// refuseReference rejects the reference flags where they cannot apply: a
// tree or equivalent proof is judged by its own rules, and requiring
// reference steps needs a reference to compare with.
//
// On one commit, requiring reference steps is a gate, like --min-profile: it
// needs a pinned --key, because the roster read from the checkout under test
// cannot vouch for that checkout. The plain --against report keeps the roster
// fallback; it decides nothing. --range reads its roster from BASE.
func refuseReference(against string, require bool, rangeSpec, keys string, key domain.ProofKey) string {
	switch {
	case require && rangeSpec == "" && against != "" && len(splitList(keys)) == 0:
		return "--require-reference-steps on one commit is a gate: it needs a pinned --key; a roster read from the checkout under test cannot vouch for that checkout"
	case against != "" && rangeSpec != "":
		return "--against names the target of one commit; --range uses its BASE as the reference"
	case against != "" && (key == domain.ProofKeyTree || key == domain.ProofKeyEquivalent):
		return "--against applies to a commit's own note, not to --proof-key " + string(key)
	case require && against == "" && rangeSpec == "":
		return "--require-reference-steps needs --against TARGET or --range BASE..HEAD"
	}
	return ""
}

// printReference adds what a validated note's steps are compared with (ADR
// 0020). Without a named target there is no reference, and verify says so
// rather than let the silence read as "ran everything required".
func printReference(w io.Writer, ref *domain.ReferenceComparison) {
	if ref == nil {
		_, _ = fmt.Fprintln(w, "  no base policy to compare: pass --against TARGET (or use --range) to name the steps the target branch requires")
		return
	}
	if ref.Error != "" {
		_, _ = fmt.Fprintf(w, "  no comparison: %s\n", ref.Error)
		return
	}
	_, _ = fmt.Fprintf(w, "  reference: %s at %s\n", ref.Ref, short(ref.SHA))
	if ref.Own {
		_, _ = fmt.Fprintln(w, "  the reference is this commit's own policy: nothing to compare it with")
		return
	}
	if !ref.OutcomesRecorded {
		_, _ = fmt.Fprintln(w, "  outcomes not recorded: compared by step name only, so a step listed but skipped reads as run")
	}
	if len(ref.Missing)+laneChanges(*ref) > 0 {
		_, _ = fmt.Fprintf(w, "  %s\n", referenceLine(*ref))
	}
	if len(ref.Extra) > 0 {
		_, _ = fmt.Fprintf(w, "  steps this note ran that the target policy does not: %s\n", domain.JoinSteps(ref.Extra))
	}
}

func referenceLine(ref domain.ReferenceComparison) string {
	if ref.Error != "" {
		return "no comparison: " + ref.Error
	}
	lanes := lanesLine(ref)
	if len(ref.Missing) == 0 {
		return lanes
	}
	parts := make([]string, len(ref.Missing))
	for i, s := range ref.Missing {
		parts[i] = string(s)
		if slices.Contains(ref.ListedButSkipped, s) {
			parts[i] += " (listed but skipped)"
		}
		if slices.Contains(ref.ListedButAdvisory, s) {
			parts[i] += " (advisory, so it may have failed)"
		}
		if slices.Contains(ref.ListedOnOtherPlatform, s) {
			parts[i] += " (no run on the platform it counts on)"
		}
	}
	line := "steps the target policy runs that this note did not: " + strings.Join(parts, ", ")
	if len(ref.ListedButAdvisory) > 0 {
		are, them := " is", "it a normal step"
		if len(ref.ListedButAdvisory) > 1 {
			are, them = " are", "them normal steps"
		}
		target := targetName(ref.Ref)
		line += "; " + domain.JoinSteps(ref.ListedButAdvisory) + are + " advisory in this change and required on " + target +
			": make " + them + " again, or change the rule on " + target + " first"
	}
	if lanes != "" {
		line += "; " + lanes
	}
	return line
}

func laneChanges(ref domain.ReferenceComparison) int {
	return len(ref.Unlisted) + len(ref.Replatformed)
}

// lanesLine names the release and schedule checks the commit no longer lists
// or counts on another platform, "" when there are none.
func lanesLine(ref domain.ReferenceComparison) string {
	var lines []string
	if len(ref.Unlisted) > 0 {
		parts := make([]string, len(ref.Unlisted))
		for i, e := range ref.Unlisted {
			parts[i] = fmt.Sprintf("%s (%s)", e.Step, strings.Join(e.When, ", "))
		}
		lines = append(lines, "checks the target lists that this commit no longer lists there: "+strings.Join(parts, ", "))
	}
	if len(ref.Replatformed) > 0 {
		platform := func(p string) string {
			if p == "" {
				return "any platform"
			}
			return p
		}
		parts := make([]string, len(ref.Replatformed))
		for i, e := range ref.Replatformed {
			parts[i] = fmt.Sprintf("%s (%s: %s on the target, %s here)", e.Step, strings.Join(e.Lanes, ", "), platform(e.Reference), platform(e.Platform))
		}
		lines = append(lines, "checks the target counts on another platform: "+strings.Join(parts, ", "))
	}
	return strings.Join(lines, "; ")
}

// targetName is the target branch as the caller named it. A CI job often has
// only the base commit.
func targetName(ref string) string {
	if domain.IsFullObjectName(ref) {
		return "the base " + short(ref)
	}
	return strings.TrimPrefix(strings.TrimPrefix(ref, "refs/heads/"), "refs/remotes/")
}

// printRangeReference is printReference for one commit of a range, whose
// reference is the range's BASE.
func printRangeReference(w io.Writer, indent, base string, v domain.CommitVerdict) {
	if v.ReferenceError != "" {
		_, _ = fmt.Fprintf(w, "%sno comparison with the BASE policy: %s\n", indent, v.ReferenceError)
		return
	}
	if v.ReferenceOutcomesRecorded != nil && !*v.ReferenceOutcomesRecorded {
		_, _ = fmt.Fprintf(w, "%soutcomes not recorded: compared by step name only, so a step listed but skipped reads as run\n", indent)
	}
	if len(v.ReferenceMissing)+len(v.ReferenceUnlisted)+len(v.ReferenceReplatformed) > 0 {
		_, _ = fmt.Fprintf(w, "%s%s\n", indent, referenceLine(domain.ReferenceComparison{Ref: base, Unlisted: v.ReferenceUnlisted, Replatformed: v.ReferenceReplatformed, Missing: v.ReferenceMissing, ListedButSkipped: v.ReferenceSkipped, ListedButAdvisory: v.ReferenceAdvisory, ListedOnOtherPlatform: v.ReferenceOtherPlatform}))
	}
	if len(v.ReferenceExtra) > 0 {
		_, _ = fmt.Fprintf(w, "%ssteps this note ran that the target policy does not: %s\n", indent, domain.JoinSteps(v.ReferenceExtra))
	}
}

// referenceReason is the reason a required reference comparison failed: a
// missing step, or no comparison at all.
func referenceReason(ref domain.ReferenceComparison) domain.VerifyReason {
	if ref.Error != "" {
		return domain.ReasonReferenceUnavailable
	}
	return domain.ReasonReferenceSteps
}
