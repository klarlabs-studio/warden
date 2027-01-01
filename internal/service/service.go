// Package service is Warden's composition root: it wires the git adapter, the
// axi-backed kernel factory, the built-in step registry, and the pipeline
// Runner into one facade that every delivery surface (CLI, axi, MCP) drives.
package service

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"

	"go.klarlabs.de/warden/internal/application"
	"go.klarlabs.de/warden/internal/domain"
	"go.klarlabs.de/warden/internal/infrastructure/buildcache"
	"go.klarlabs.de/warden/internal/infrastructure/cache"
	"go.klarlabs.de/warden/internal/infrastructure/config"
	"go.klarlabs.de/warden/internal/infrastructure/detect"
	"go.klarlabs.de/warden/internal/infrastructure/forge"
	"go.klarlabs.de/warden/internal/infrastructure/git"
	"go.klarlabs.de/warden/internal/infrastructure/hooks"
	"go.klarlabs.de/warden/internal/infrastructure/kernel"
	"go.klarlabs.de/warden/internal/infrastructure/sbom"
	"go.klarlabs.de/warden/internal/infrastructure/signing"
	"go.klarlabs.de/warden/internal/infrastructure/steplogs"
	"go.klarlabs.de/warden/internal/infrastructure/steps"
	"go.klarlabs.de/warden/internal/infrastructure/toolchain"
	"go.klarlabs.de/warden/internal/infrastructure/workspace"
	"go.klarlabs.de/warden/internal/policy"
)

// DefaultRemote is the git remote Warden pushes to when config does not say.
const DefaultRemote = "origin"

// Service is the wired facade. Construct it once per command with New.
type Service struct {
	repo    *git.Repo
	configs *config.Repository
	forge   *forge.GH
	runner  *application.Runner
	signer  provenanceSigner
	// toolchain observes this machine's executables and platform for a tree
	// scope's fingerprint, at run and at verify (ADR 0010).
	toolchain application.Toolchain
	version   string
	remote    string
	// equivalenceJudged, when set, is called after each equivalence
	// candidate's note has been read and judged: a test seam, nil in
	// production, for the window in which another process can change it.
	equivalenceJudged func(p string)
	// hookPin, when set, is the release a shim Init or SetHook installs
	// pins (#468); otherwise the running version.
	hookPin string
	// keepExisting: see KeepExistingHooks.
	keepExisting bool
	// noxScan: see AddNoxScan.
	noxScan bool
	// retired are the retired keys single-commit verification accepts within
	// their bound, set only by WithRetiredKeys for a roster-mode verify
	// (#497). verify --range never reads them: it takes its own from the
	// base ref.
	retired []domain.RetiredKey
	// yielded maps a commit to this clone's note that the remote's replaced
	// (noteYielded).
	yielded map[string]string
	// verifiedAncestry, set only by WithPinnedRetiredKeys (#501, #503),
	// checks a pinned retired key's bound over hash-verified objects: the
	// caller's pin is judged on history warden has verified, not on grafts
	// or replace refs in the clone.
	verifiedAncestry bool
	// statusLimits, when set, replaces the time limits of status publish's
	// network calls: a test seam, nil in production.
	statusLimits *statusLimits
	// readOnly is set by NewReadOnly: verify reads what is in the clone.
	readOnly bool
}

// NewReadOnly opens the repository containing startDir to judge the notes it
// holds, for a checkout the caller only wants to read. Nothing is fetched or
// written, no program the checkout's Git configuration names is run, and
// neither a signer nor the forge is set up. Every git of the process is held
// to that until restore is called.
func NewReadOnly(startDir, version string) (svc *Service, restore func(), err error) {
	restore = git.ReadOnly()
	repo, err := git.Open(startDir)
	if err != nil {
		restore()
		return nil, nil, err
	}
	return &Service{repo: repo, configs: config.NewRepository(repo.Dir), version: version, remote: DefaultRemote, readOnly: true}, restore, nil
}

// isAncestor reports whether a is b or an ancestor of b: over verified
// objects for a proof-key verify, otherwise as git has the history.
func (s *Service) isAncestor(a, b string) (bool, error) {
	if s.verifiedAncestry {
		return s.repo.VerifiedIsAncestor(a, b)
	}
	return s.repo.IsAncestor(a, b)
}

// WithPinnedRetiredKeys returns a Service for one verify that also accepts
// each retired key the caller pinned with --retired-key, for its last_signed
// and that commit's ancestors only, the bound read over verified objects: for
// the proof keys (#501), the commit key and attest (#503). The retired keys
// come from the caller, as --key does, never from the checkout. None pinned
// returns s unchanged.
func (s *Service) WithPinnedRetiredKeys(retired []domain.RetiredKey) *Service {
	if len(retired) == 0 {
		return s
	}
	c := s.WithRetiredKeys(retired)
	c.verifiedAncestry = true
	return c
}

// WithRetiredKeys returns a Service whose single-commit verification also
// accepts each retired key, for its last_signed and that commit's ancestors
// only (ADR 0014 §3, #497). It is for the committed roster's retired_keys:
// a caller that pins keys with --key does not use it, since pins replace the
// roster, retired keys included. VerifyRange ignores it.
func (s *Service) WithRetiredKeys(retired []domain.RetiredKey) *Service {
	c := *s
	c.retired = slices.Clone(retired)
	return &c
}

// New opens the repository containing startDir and wires the full pipeline.
// approver decides the run's approval gate; delivery layers pass an
// implementation suited to their context (terminal prompt, programmatic, …).
func New(startDir, version string, approver application.Approver) (*Service, error) {
	repo, err := git.Open(startDir)
	if err != nil {
		return nil, err
	}
	configs := config.NewRepository(repo.Dir)
	gh := forge.NewGH(repo.Dir)
	factory := kernel.NewFactory(steps.Default())
	// Step cache lives under the git dir (per-clone, never committed). A failure
	// to locate it just disables caching.
	if gitDir, err := repo.GitDir(); err == nil {
		factory = factory.WithCache(cache.Open(gitDir))
	}
	gitAdapter := git.NewAdapter(repo)
	runner := &application.Runner{
		Git:        gitAdapter,
		DepDrift:   gitAdapter,
		Configs:    configs,
		Kernels:    factory,
		Approver:   approver,
		Forge:      gh,
		SBOM:       sbom.New(),
		Workspaces: workspace.NewRunSource(repo),
		BuildCache: buildcache.Manager{Report: func(line string) { _, _ = fmt.Fprintln(os.Stderr, "warden: "+line) }},
		StepLogs:   steplogs.Store{},
		GateQueue:  gateQueue(),
		Toolchain:  toolchain.Prober{},
		Settings:   application.Settings{Version: version, Remote: DefaultRemote},
	}
	// Provenance signing is best-effort: if the key can't be loaded (e.g. a
	// locked-down home in CI), runs still validate and write unsigned notes —
	// loudly, and refusably via signing.required.
	signer := resolveSigner(repo, configs)
	if signer != nil {
		runner.Signer = signer
		if gitDir, err := repo.GitDir(); err == nil {
			factory.WithPredictions(cache.OpenPredictions(gitDir, version, signer))
			if passes := openGatePasses(gitDir, version); passes != nil {
				runner.GatePasses = passes
				runner.ReadNoteOf = readNoteOf(repo.ReadNoteOf)
				runner.ReadLocalNoteOf = readNoteOf(repo.ReadLocalNoteOf)
				runner.PushURLDigest = repo.PushURLDigest
			}
		}
	}
	svc := &Service{repo: repo, configs: configs, forge: gh, runner: runner, signer: signer, toolchain: runner.Toolchain, version: version, remote: DefaultRemote}
	runner.Reuse = reuseJudge{svc}
	runner.ConfigAt = svc.configAt
	runner.ContainerOf = func(e domain.ExecutionConfig) error {
		_, err := steps.ResolveContainer(e)
		return err
	}
	if c, ok := svc.runnerCommand(); ok {
		runner.RunnerIdentity = c
	}
	repo.Yields, repo.Yielded = svc.noteYields, svc.noteYielded
	return svc, nil
}

// BuildCacheDir is the clone's build-cache directory, the one runs redirect
// toolchain caches into and bound after they finish.
func (s *Service) BuildCacheDir() (string, error) {
	gitDir, err := s.repo.GitDir()
	if err != nil {
		return "", err
	}
	return application.BuildCacheDir(gitDir), nil
}

// provenanceSigner is a Signer that can also identify itself for display and
// for pinning — what `warden key show` needs on top of the signing operations.
type provenanceSigner interface {
	application.Signer
	Fingerprint() string
}

// resolveSigner picks the signing scheme the repo asked for.
//
// A config that cannot be read, or an SSH signer that cannot be prepared, falls
// back to warden's own key rather than to nothing: an unsigned note is a strictly
// worse outcome than a differently-signed one, and the fallback is announced by
// the run's unsigned/degraded reporting if it ends up producing nothing either.
func resolveSigner(repo *git.Repo, configs application.ConfigRepository) provenanceSigner {
	cfg, err := configs.Load()
	if err != nil || !strings.EqualFold(cfg.Signing.Signer, signerSSH) {
		if s := loadSigner(); s != nil {
			return s
		}
		return nil
	}
	// An empty ssh_key falls back to git's own user.signingkey, which is already
	// set in any repo that signs commits — so the common case needs no
	// warden-specific configuration at all.
	keyPath := cfg.Signing.SSHKey
	if keyPath == "" && repo != nil {
		keyPath = repo.ConfigValue("user.signingkey")
	}
	if s, err := signing.LoadSSH(keyPath); err == nil {
		return s
	}
	if s := loadSigner(); s != nil {
		return s
	}
	return nil
}

// signerSSH is the config value selecting SSH signing.
const signerSSH = "ssh"

// loadSigner loads (or first-time generates) the provenance signing key, or
// returns nil if the key dir is unavailable — signing is optional (§9).
func loadSigner() *signing.Signer {
	dir, err := signing.DefaultDir()
	if err != nil {
		return nil
	}
	s, err := signing.Load(dir)
	if err != nil {
		return nil
	}
	return s
}

// SigningKey returns the machine's provenance public key (base64) and its short
// fingerprint for `warden key show`. Both are empty when signing is unavailable.
func (s *Service) SigningKey() (publicKey, fingerprint string) {
	if s.signer == nil {
		return "", ""
	}
	return s.signer.PublicKey(), s.signer.Fingerprint()
}

// SignPayload signs arbitrary bytes with the machine's provenance key,
// returning the base64 signature and the key's fingerprint.
//
// It exists so `warden attest --sign` can produce a DSSE envelope without the
// CLI reaching inside the service for the signer. The same key that signs
// notes signs the envelope, which is what keeps one trust decision — the
// trusted-signer roster — governing both.
//
// Empty signer is an error rather than an unsigned result: a caller that asked
// for a signature and silently got none would ship an envelope nobody can
// verify.
func (s *Service) SignPayload(payload []byte) (signature, fingerprint string, err error) {
	if s.signer == nil {
		return "", "", fmt.Errorf("no signing key available; run `warden key show` to create one")
	}
	sig, err := s.signer.Sign(payload)
	if err != nil {
		return "", "", err
	}
	return sig, s.signer.Fingerprint(), nil
}

// CIStatus reports the CI check status for a branch's pull request (branch ""
// = current). Used by `warden ci`.
func (s *Service) CIStatus(ctx context.Context, branch string) (domain.CIStatus, error) {
	if !s.forge.Available() {
		return domain.CIStatus{}, fmt.Errorf("gh CLI not found on PATH; install it to query CI status")
	}
	if branch == "" {
		b, err := s.repo.CurrentBranch()
		if err != nil {
			return domain.CIStatus{}, err
		}
		branch = b
	}
	return s.forge.Checks(ctx, branch)
}

// Repo exposes the underlying repository for git-native surfaces (doctor).
func (s *Service) Repo() *git.Repo { return s.repo }

// GitDir returns the repository's git directory, where per-run state (the attach
// socket, the step cache) lives.
func (s *Service) GitDir() (string, error) { return s.repo.GitDir() }

// CommonDir is the git dir that all worktrees of the clone share.
func (s *Service) CommonDir() (string, error) { return s.repo.CommonDir() }

// Config loads the repo's parsed .warden.yaml.
func (s *Service) Config() (domain.Config, error) { return s.configs.Load() }

// TrustedKeysAt returns the trusted_keys roster as committed at ref, resolving
// any extends chain against that same ref. A range gate calls this with its BASE
// so the trusted-signer roster comes from the trusted side of base..head, never
// the head being checked — otherwise a PR could add its own key to .warden.yaml
// and self-certify. A ref with no committed roster yields nil, leaving the gate
// at attested/signed depth (it never fails closed on a missing roster).
func (s *Service) TrustedKeysAt(ref string) ([]string, error) {
	cfg, err := config.ResolveAtRef(func(rel string) ([]byte, bool, error) {
		return s.repo.FileAtRef(ref, rel)
	})
	if err != nil {
		return nil, err
	}
	return cfg.TrustedKeys, nil
}

// RosterAt returns the trusted_keys roster and the retired_keys (ADR 0014
// §3) committed at ref, resolved through extends against that same ref.
func (s *Service) RosterAt(ref string) ([]string, []domain.RetiredKey, error) {
	cfg, err := config.ResolveAtRef(func(rel string) ([]byte, bool, error) {
		return s.repo.FileAtRef(ref, rel)
	})
	if err != nil {
		return nil, nil, err
	}
	return cfg.TrustedKeys, cfg.RetiredKeys, nil
}

// ForgeConfigAt reads the forge policy from ref, for exactly the reason
// TrustedKeysAt does: a range gate must never take its trust decisions from the
// head it is inspecting.
//
// This one matters more than the roster, not less. `forge.accept_authored` is
// the setting that lets an un-noted commit pass, so reading it from the head
// would let a pull request turn the gate off in its own first commit and then
// walk through it. Read from the base — the side already trusted — it can only
// be enabled by a change that itself passed the gate.
func (s *Service) ForgeConfigAt(ref string) (domain.ForgeConfig, error) {
	cfg, err := config.ResolveAtRef(func(rel string) ([]byte, bool, error) {
		return s.repo.FileAtRef(ref, rel)
	})
	if err != nil {
		return domain.ForgeConfig{}, err
	}
	return cfg.Forge, nil
}

// ProfileAt returns the compliance profile the config committed at ref resolves
// to, following its extends chain at that same ref, and false when it names
// none. A range gate calls it with its BASE: the profile a change must meet is
// policy of the branch it targets, so a head that lowers `profile:` is still
// judged by the base's.
//
// Nothing here degrades: a config that will not load, or names a profile this
// warden does not know, is an error. Treating it as "no profile" would let a
// broken base config switch enforcement off.
func (s *Service) ProfileAt(ref string) (domain.ComplianceProfile, bool, error) {
	cfg, err := config.ResolveAtRef(func(rel string) ([]byte, bool, error) {
		return s.repo.FileAtRef(ref, rel)
	})
	if err != nil {
		return domain.ComplianceProfile{}, false, err
	}
	if cfg.Profile == "" {
		return domain.ComplianceProfile{}, false, nil
	}
	p, err := domain.ParseComplianceProfile(cfg.Profile)
	if err != nil {
		return domain.ComplianceProfile{}, false, err
	}
	return p, true, nil
}

// Explain resolves the effective policy for a hypothetical invocation, using
// real diff stats when the invocation matches the current worktree and a
// zero-diff otherwise (so `policy explain --branch other` still works).
func (s *Service) Explain(hook domain.Hook, branch string, paths []string) (domain.ResolvedPolicy, error) {
	cfg, err := s.Config()
	if err != nil {
		return domain.ResolvedPolicy{}, err
	}
	if branch == "" {
		if branch, err = s.repo.CurrentBranch(); err != nil {
			return domain.ResolvedPolicy{}, err
		}
	}
	diff := domain.DiffStats{Paths: paths}
	risk := cfg.Risk.Thresholds().Classify(diff)
	resolved := policy.Resolve(cfg, policy.Input{Hook: hook, Branch: branch, Paths: paths, Risk: risk})
	resolved.Commands = cfg.Commands
	return resolved, nil
}

// PredictStaged warms only explicitly opted-in non-mutating staged checks.
func (s *Service) PredictStaged(ctx context.Context) (application.RunResult, error) {
	return s.runner.PredictStaged(ctx)
}

// CheckWorkingTree runs the live watcher's container checks against a
// working-tree snapshot (tree on top of commit base). See
// application.Runner.CheckWorkingTree for what it never does.
func (s *Service) CheckWorkingTree(ctx context.Context, base, tree string) (application.RunResult, error) {
	return s.runner.CheckWorkingTree(ctx, base, tree)
}

// RunLane runs the checks of a schedule or release lane (ADR 0025).
func (s *Service) RunLane(ctx context.Context, lane string) (application.LaneResult, error) {
	return s.runner.RunLane(ctx, lane)
}

// Run drives a hook invocation end to end.
func (s *Service) Run(ctx context.Context, hook domain.Hook) (application.RunResult, error) {
	// git starts a push gate by naming what it pushes. Without that the gate was
	// started by hand, whatever surface it came from: the command line, the
	// terminal view, axi or MCP.
	set := &s.runner.Settings
	if set.DryRun {
		set.AttestOnly, set.Publish = false, false
	}
	set.ByHand = hook == domain.PrePush && !set.AttestOnly && set.Commit == "" && (set.ExpectedPushTip == "" || set.DryRun)
	history := s.startHistory(hook)
	res, err := s.runner.Run(ctx, hook)
	// The result is final here, and the note published: the line can neither
	// change nor delay them.
	if notice := history.finish(ctx, res, err); notice != "" {
		res.Warnings = append(res.Warnings, notice)
	}
	return res, err
}

// SetObserver attaches a step-progress observer for the next run (used by the
// interactive TUI). Runs are sequential, so setting it on the shared runner is
// safe.
func (s *Service) SetObserver(o application.Observer) { s.runner.Observer = o }

// SetAttestOnly makes the next run gate and attest WITHOUT moving or pushing the
// branch — the CI post-merge mode. See application.Settings.AttestOnly.
func (s *Service) SetAttestOnly(v bool) { s.runner.Settings.AttestOnly = v }

// SetPublish makes a gate started by hand publish its note and commit
// (--publish). It never pushes a branch.
func (s *Service) SetPublish(v bool) { s.runner.Settings.Publish = v }

// SetStartedByGit says that git started the next pre-push gate, whether or not
// its list of refs arrived.
func (s *Service) SetStartedByGit(v bool) { s.runner.Settings.StartedByGit = v }

// SetStillWanted sets what is asked right before the next pre-push gate
// publishes or pushes anything. An error ends the run instead.
func (s *Service) SetStillWanted(f func() error) { s.runner.Settings.StillWanted = f }

// SetDryRun says that git makes a dry run: the next pre-push gate checks and
// publishes nothing, whatever else is set.
func (s *Service) SetDryRun(v bool) { s.runner.Settings.DryRun = v }

// SetProofKey sets the proof key the next run records under, and the runner
// identity a tree scope binds (ADR 0010). Both come from the caller's flags.
func (s *Service) SetProofKey(key domain.ProofKey, runner string) {
	s.runner.Settings.ProofKey = key
	s.runner.Settings.RunnerID = runner
}

// IgnoreRunnerSetting makes the next run record what SetProofKey says and no
// more: the caller chose the proof key itself.
func (s *Service) IgnoreRunnerSetting() {
	s.runner.RunnerIdentity = nil
}

// StepsList returns the configured (or default) step subset for each hook.
func (s *Service) StepsList() (preCommit, prePush []domain.StepName, err error) {
	cfg, err := s.Config()
	if err != nil {
		return nil, nil, err
	}
	return hookSteps(cfg, domain.PreCommit), hookSteps(cfg, domain.PrePush), nil
}

// IdleSteps names the steps of a hook that pass as skipped because nothing is
// configured for them to run, each with the reason (#567). It resolves the
// policy for a change that matches no path rule; an agent step a rule gives an
// agent says so.
func (s *Service) IdleSteps(hook domain.Hook) (map[domain.StepName]string, error) {
	cfg, err := s.Config()
	if err != nil {
		return nil, err
	}
	resolved := application.EffectivePolicy(cfg, hook, "", domain.DiffStats{})
	out := map[domain.StepName]string{}
	for _, step := range hookSteps(cfg, hook) {
		reason := resolved.NothingToRun(step)
		if reason == "" {
			continue
		}
		out[step] = reason + ", skipped"
		for _, r := range cfg.Rules {
			if step.IsAgentStep() && r.Then.Agent[step] != "" {
				out[step] = reason + ", skipped unless a rule names one"
			}
		}
	}
	return out, nil
}

// hookSteps resolves a hook's configured step list, falling back to the default.
func hookSteps(cfg domain.Config, hook domain.Hook) []domain.StepName {
	if cfg.Steps != nil {
		if s, ok := cfg.Steps[hook.ConfigKey()]; ok {
			return s
		}
	}
	return domain.DefaultSteps(hook)
}

// ApplyFixPatch re-applies a pre-commit auto-fix patch to the live working tree.
func (s *Service) ApplyFixPatch(patch string) error { return s.repo.ApplyPatch(patch) }

// InitResult is what Init did, in the terms the operator needs to hear it.
//
// The adoption point fields exist because moving that point is not a
// setup detail: it is the claim "from here on, this history was gated",
// and narrowing it silently turns "these commits were never gated" into
// "there are no such commits" while the report stays green.
type InitResult struct {
	// Lang is the project language detected when writing a starter
	// config, LangUnknown when a config already existed or none was
	// recognized.
	Lang domain.Language
	// ConfigKept reports that a .warden.yaml already existed and Init left
	// it untouched (#445): it is the repository's shared policy, and which
	// hooks one clone installs is not written into it.
	ConfigKept bool
	// Adoption is the point in force after Init.
	Adoption string
	// Previous is the point that was in force before, empty on a repo
	// that had never adopted warden.
	Previous string
	// Moved reports whether Init changed the adoption point.
	Moved bool
	// LeftAudit is how many commits dropped out of doctor's range because
	// the point moved forward. Only meaningful when Moved is true and
	// Previous is set.
	LeftAudit int
}

// Adopted reports whether the repository had already adopted warden
// before this Init ran.
func (r InitResult) Adopted() bool { return r.Previous != "" }

// Init installs the selected hooks, writes a starter config if absent,
// and records the adoption point (§9) on a repository that has not
// adopted warden yet.
//
// On a repository that already has an adoption point, Init re-arms the
// hooks and LEAVES THE POINT ALONE unless reAdopt is set. Re-running a
// setup step is an ordinary thing for a person to do — an
// idempotent-looking line in `make install-hooks`, a README that says
// "run warden init" followed twice — and the old behavior advanced the
// point to HEAD every time. Every commit in between silently left
// doctor's audit range: not reported as unverified, reported as not
// existing.
//
// That is the wrong direction for a failure in a provenance tool, and it
// is the same family as every other bug this project has shipped — a
// guarantee that quietly stops covering something while still reading as
// green. Moving the point is now a deliberate act, and the caller is
// handed the numbers to say what it cost.
func (s *Service) Init(selected []domain.Hook, reAdopt bool) (InitResult, error) {
	// Everything that can refuse is asked before anything is written. The
	// old order installed the hooks and wrote the config first, so a refusal
	// further down — no commit to adopt at, a hook that is not warden's —
	// exited non-zero having armed a gate, and the armed gate then rejected
	// the commit the error message told the user to go and make.
	gitDir, err := s.hooksGitDir(len(selected) > 0)
	if err != nil {
		return InitResult{}, err
	}
	if err := hooks.Check(gitDir, selected, s.keepExisting); err != nil {
		return InitResult{}, err
	}
	// An existing config is kept unread and unwritten (#445), so it must at
	// least be one that can be read: refusing here, with the other checks,
	// writes nothing (#473 review).
	if s.configs.Exists() {
		if err := s.configs.CheckReadable(); err != nil {
			return InitResult{}, err
		}
	}
	// A read failure is not "never adopted". Treating it as one is how the
	// point would get overwritten by the very error path meant to protect
	// it.
	previous, err := s.repo.ReadAdoption()
	if err != nil {
		return InitResult{}, fmt.Errorf("read existing adoption point: %w", err)
	}
	keep := previous != "" && !reAdopt
	var head string
	if !keep {
		if head, err = s.adoptionTarget(); err != nil {
			return InitResult{}, err
		}
	}

	kept := s.configs.Exists()
	lang, err := s.writeStarterConfig()
	if err != nil {
		return InitResult{}, err
	}
	pin, err := s.pinVersion()
	if err != nil {
		return InitResult{}, err
	}
	if err := hooks.Install(gitDir, selected, pin, s.keepExisting); err != nil {
		return InitResult{}, err
	}
	res := InitResult{Lang: lang, ConfigKept: kept, Previous: previous}

	if keep {
		res.Adoption = previous
		return res, nil
	}
	if previous != "" && previous != head {
		// Count before writing: this is the only moment both points are
		// known, and the number is the whole reason the flag is explicit.
		// A count we cannot take is reported as unknown by staying zero
		// rather than guessed at.
		if left, err := s.repo.CommitsSince(head, previous); err == nil {
			res.LeftAudit = len(left)
		}
	}
	if err := s.repo.WriteAdoption(head); err != nil {
		return res, err
	}
	res.Adoption = head
	res.Moved = previous != head
	return res, nil
}

// adoptionTarget is the point a fresh adoption is recorded at: HEAD, or
// domain.AdoptionRoot in a repository that has no commit yet.
//
// An unborn HEAD in a repository that does have commits — `git switch
// --orphan` — is refused. Neither answer is right there: there is no HEAD to
// adopt at, and adopting at the root would pull the whole existing history of
// every other branch into the audit as unverified.
func (s *Service) adoptionTarget() (string, error) {
	unborn, err := s.repo.Unborn()
	if err != nil {
		return "", fmt.Errorf("read HEAD for adoption point: %w", err)
	}
	if !unborn {
		head, err := s.repo.HeadSHA()
		if err != nil {
			return "", fmt.Errorf("read HEAD for adoption point: %w", err)
		}
		return head, nil
	}
	has, err := s.repo.HasCommits()
	if err != nil {
		return "", fmt.Errorf("read history for adoption point: %w", err)
	}
	if has {
		return "", errors.New("the checked-out branch has no commits yet, but this repository does — " +
			"run `warden init` from a branch that has history, or after the first commit here; nothing was changed")
	}
	return domain.AdoptionRoot, nil
}

// SetHook installs or removes a single hook's shim in this clone. It never
// writes .warden.yaml (#445): the committed config is the repository's
// shared policy, and one clone's hook selection is not part of it.
func (s *Service) SetHook(hook domain.Hook, enabled bool) error {
	gitDir, err := s.hooksGitDir(enabled)
	if err != nil {
		return err
	}
	if enabled {
		pin, err := s.pinVersion()
		if err != nil {
			return err
		}
		return hooks.Install(gitDir, []domain.Hook{hook}, pin, s.keepExisting)
	}
	return hooks.Remove(gitDir, hook)
}

// ConfigDeprecations are notices for what the repository's configuration sets
// that has no effect: deprecated keys (#474), and an agent step it sets up but
// does not list, now that no default step asks an AI (#561). It also names an
// imported security-scan that scans nothing. A configuration that does not load
// gives only the first; loading it reports why.
func (s *Service) ConfigDeprecations() []string {
	notes := s.configs.Deprecations()
	cfg, err := s.Config()
	if err != nil {
		return notes
	}
	if unlisted := domain.UnlistedAgentSteps(cfg); len(unlisted) > 0 {
		notes = append(notes, fmt.Sprintf("%s: set up in the configuration but not run at push: the default pre-push steps no longer include intent, review and document. List the steps you want under steps.pre_push in .warden.yaml; the defaults are now [%s] (#561).",
			domain.JoinSteps(unlisted), domain.JoinSteps(domain.DefaultSteps(domain.PrePush))))
	}
	if command, replacement, found := domain.StagedOnlyScan(cfg); found {
		tool, _, _ := strings.Cut(replacement, " ")
		notes = append(notes, fmt.Sprintf("security-scan scans nothing at pre-push: it runs %#q, and that hook, as its project ships it, looks only at staged or new files, which a push does not have. The step passes all the same, so earlier passes of it prove nothing. In .warden.yaml, under commands:, replace the line with\n    security-scan: %q\n  It needs %s to be installed.",
			command, replacement, tool))
	}
	return notes
}

// PinHooksTo makes the shims Init and SetHook install pin version, which
// must be a release (#468): a shim downloads and checksum-verifies exactly
// its pinned version when no warden is on PATH.
func (s *Service) PinHooksTo(version string) error {
	if !domain.IsPinnableRelease(version) {
		return fmt.Errorf("%s is not a release: a hook pins only a released, verifiable warden", version)
	}
	s.hookPin = version
	return nil
}

// KeepExistingHooks makes Init and SetHook keep a hook that is not warden's
// and run it next to the gate, instead of refusing (#559).
func (s *Service) KeepExistingHooks() { s.keepExisting = true }

// KeptHooks reports, per hook, what became of the one that was there before
// warden. Empty when git runs hooks from another directory.
func (s *Service) KeptHooks() (map[domain.Hook]hooks.Kept, error) {
	if conflict, err := s.HookPathConflict(); err != nil || conflict != "" {
		return nil, err
	}
	gitDir, err := s.hooksGitDir(false)
	if err != nil {
		return nil, err
	}
	return hooks.KeptHooks(gitDir), nil
}

// SetBeforePush sets what runs after a passed gate and before the push.
func (s *Service) SetBeforePush(f func(context.Context, *application.OwnPush) error) {
	s.runner.Settings.BeforePush = f
}

func (s *Service) pinVersion() (string, error) {
	if s.hookPin != "" {
		return s.hookPin, nil
	}
	// The fallback pins only a release too (#470): a caller that forgot
	// PinHooksTo must not install a shim pinning a build nobody can verify.
	if !domain.IsPinnableRelease(s.version) {
		return "", fmt.Errorf("this warden (%s) is not a release, so a hook cannot pin it: name a release to pin", s.version)
	}
	return s.version, nil
}

// RepinHook rewrites an installed hook's shim so it records version. Like
// every hook command, it never touches .warden.yaml (#445).
//
// The pin is version, which must be a release (#468): the shim downloads and
// checksum-verifies exactly that version when no warden is on PATH, and a
// pseudo-version or dirty build has nothing to download or verify.
func (s *Service) RepinHook(hook domain.Hook, version string) error {
	if !domain.IsPinnableRelease(version) {
		return fmt.Errorf("%s is not a release: a hook pins only a released, verifiable warden", version)
	}
	gitDir, err := s.hooksGitDir(true)
	if err != nil {
		return err
	}
	return hooks.Install(gitDir, []domain.Hook{hook}, version, false)
}

// InstalledHooks reports managed shims in Git's active hook directory. A shim
// hidden by core.hooksPath is not evidence that the gate is armed.
func (s *Service) InstalledHooks() (map[domain.Hook]bool, error) {
	if conflict, err := s.HookPathConflict(); err != nil {
		return nil, err
	} else if conflict != "" {
		return map[domain.Hook]bool{}, nil
	}
	gitDir, err := s.hooksGitDir(false)
	if err != nil {
		return nil, err
	}
	return hooks.Installed(gitDir), nil
}

// HookPins reports the warden version each installed shim was written at. The
// shims prefer a warden on PATH, so a pin that differs from the running binary
// is skew a status surface should name rather than leave to be discovered in a
// provenance note after the fact.
func (s *Service) HookPins() (map[domain.Hook]string, error) {
	gitDir, err := s.hooksGitDir(false)
	if err != nil {
		return nil, err
	}
	return hooks.Pinned(gitDir), nil
}

// writeStarterConfig writes a minimal .warden.yaml only when none exists. An
// existing config is never written, hooks selection included (#445). When it
// does write a starter, it detects the project language and pre-fills
// lint/test commands, returning the detected language for reporting.
func (s *Service) writeStarterConfig() (domain.Language, error) {
	// An existing .warden.yaml is user-authored, full stop: leave it
	// untouched, hooks selection included (#445). It is the repository's
	// shared policy; which hooks one clone installs is that clone's choice.
	// `init --hooks=pre-push` used to write pre_commit: false into the
	// tracked file, and the next commit changed the team's gate policy as a
	// side effect.
	//
	// This used to infer authorship from the parsed config — "has rules or
	// commands" — which silently misread any policy built on built-in steps. A
	// config setting `steps:` and `trusted_keys:` but no `commands:` looked
	// absent and was overwritten wholesale, resetting the trusted-signer roster
	// among everything else. Whether a file exists is not something to deduce
	// from its contents.
	if s.configs.Exists() {
		return domain.LangUnknown, nil
	}

	// Detect every ecosystem (a monorepo has several) and compose a lint+test
	// command per unit, path-scoped, plus a nox security scan when the user
	// asked for one (AddNoxScan). Falls back to empty placeholders for a repo with no recognized
	// ecosystem.
	ecos := detect.Ecosystems(s.repo.Dir)
	var commands map[string]string
	var stepList map[string][]domain.StepName
	if len(ecos) == 0 {
		// No recognized ecosystem: leave placeholders for the author to fill in
		// (and no lone security step).
		commands = map[string]string{"lint": "", "test": ""}
		stepList = map[string][]domain.StepName{
			domain.PreCommit.ConfigKey(): domain.DefaultSteps(domain.PreCommit),
			domain.PrePush.ConfigKey():   domain.DefaultSteps(domain.PrePush),
		}
	} else {
		commands, stepList = domain.ComposeConfig(ecos, s.noxScan)
	}
	cfg := domain.Config{
		Agent:    "auto",
		Commands: commands,
		Steps:    stepList,
		Risk:     domain.RiskConfig(domain.DefaultRiskThresholds()),
	}
	return primaryLanguage(ecos), s.configs.Save(cfg)
}

// primaryLanguage names the repo's headline language for the init summary: the
// root ecosystem's language if present, else the first detected.
func primaryLanguage(ecos []domain.Ecosystem) domain.Language {
	for _, e := range ecos {
		if e.Path == "." {
			return e.Lang
		}
	}
	if len(ecos) > 0 {
		return ecos[0].Lang
	}
	return domain.LangUnknown
}

// CanOfferNoxScan reports whether init may offer a nox security scan: it is
// about to write a starter config with commands, and nox is installed here. It
// is only an offer. The file is shared, and with the step in it everybody who
// works on the project needs nox.
func (s *Service) CanOfferNoxScan() bool {
	if s.configs.Exists() || len(detect.Ecosystems(s.repo.Dir)) == 0 {
		return false
	}
	_, err := exec.LookPath("nox")
	return err == nil
}

// AddNoxScan makes Init write a nox security scan into the starter config: the
// user said yes to it.
func (s *Service) AddNoxScan() { s.noxScan = true }

// SetPushTarget pins the branch and SHA supplied by Git's pre-push hook.
func (s *Service) SetPushTarget(branch, tip string) {
	s.runner.Settings.ExpectedPushBranch = branch
	s.runner.Settings.ExpectedPushTip = tip
}

// SetPushRepository says what git's push names as its target, if anything.
func (s *Service) SetPushRepository(branch, named string) {
	s.runner.Settings.PushTarget = s.repo.PushTarget(branch, named)
}

// readNoteOf adapts the repository's hash-verified note read to the runner's
// NoteReader: the record and the blob id it was read from.
func readNoteOf(read func(string) (*git.NoteObject, string, error)) application.NoteReader {
	return func(sha string) (*domain.RunRecord, string, error) {
		obj, blob, err := read(sha)
		if err != nil || obj == nil {
			return nil, "", err
		}
		return obj.Record, blob, nil
	}
}

// openGatePasses opens the gate-pass store signed with this machine's own
// per-user key (ADR 0016 §2), never the signer the checkout's configuration
// selects: whoever can write the checkout can name their own SSH key there,
// and must not be able to sign a pass with it. Without a per-user key there
// is no store, and no reuse.
func openGatePasses(gitDir, version string) *cache.GatePasses {
	user := loadSigner()
	if user == nil {
		return nil
	}
	return cache.OpenGatePasses(gitDir, version, user)
}
