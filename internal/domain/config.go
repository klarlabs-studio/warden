package domain

import (
	"fmt"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// Config is the parsed .warden.yaml (§5.1). Field tags mirror the documented
// YAML surface exactly. Zero values are meaningful: an omitted section falls
// back to the documented defaults during policy resolution, not here.
type Config struct {
	// Extends names a base config to inherit from (a path relative to this
	// config, or absolute). The base is loaded first and this config overlays it,
	// so an org can share one .warden.yaml across repos and each repo overrides
	// only what it needs.
	Extends string `yaml:"extends"`

	// Profile selects a built-in compliance profile: permissive, standard or
	// strict, optionally pinned as name@version (a bare name always means
	// version 1). The profile's defaults become the lowest layer under the
	// extends chain and its floors are checked against the merged result, so
	// neither extends nor rules can lower it (ADR 0007). Requires warden >=
	// 0.36.0: older releases reject the key.
	//
	// omitempty matters here, in both encodings. Save must not write
	// `profile: ""` into a config, because a warden that predates the key
	// rejects it; and the configuration digest of a repo without a profile is
	// part of signed execution contracts, so it must not change.
	Profile string `yaml:"profile,omitempty" json:"Profile,omitempty"`

	// Agent is the default coding-agent selection ("auto" or a binary name).
	Agent string `yaml:"agent"`

	Hooks HookConfig `yaml:"hooks"`

	// PrePushPrefix is accepted and IGNORED (#542). The gate prefix is the
	// user's own setting, in warden's per-user configuration: a repository
	// must not choose what wraps its own gate. The key is read so a file that
	// names it still loads, and the user is told once that it has no effect.
	// Kept out of every digest (json:"-") and never written back (omitempty).
	PrePushPrefix any `yaml:"pre_push_prefix,omitempty" json:"-"`
	// PrePushPrefixCancelExits is accepted and IGNORED for the same reason
	// (#546): the prefix's cancel statuses are the user's setting.
	PrePushPrefixCancelExits any `yaml:"pre_push_prefix_cancel_exits,omitempty" json:"-"`

	Execution ExecutionConfig `yaml:"execution"`

	// Commands maps a built-in shell-backed step to the command it runs.
	Commands map[string]string `yaml:"commands"`

	// Timeouts maps a step to a max duration (e.g. "5m", "30s"). A step that
	// exceeds it is killed and fails, so a wedged test or agent can't hang the
	// gate. Unset or "0" = no timeout; a malformed or negative value is rejected
	// at config load (see Validate) rather than silently meaning "no limit".
	Timeouts map[string]string `yaml:"timeouts"`

	// Cache maps a step to the input path globs it depends on. When every matched
	// file is byte-identical to the step's last passing run, warden skips the
	// step (a cache hit). Only non-mutating steps are cacheable; correctness
	// rests on declaring all of a step's inputs (like bazel/turbo).
	Cache map[string][]string `yaml:"cache"`

	// PredictiveCache opts specific read-only shell checks into exact staged-tree caching.
	PredictiveCache []string `yaml:"predictive_cache"`

	// Diagnostics maps a shell check (lint, test, or a commands: custom step)
	// to a SARIF 2.1.0 file, relative to the repository root, that its command
	// writes. When the check FAILS, warden reads that file and reports its
	// results as located findings beside the command's verbatim output. A
	// passing check's file is never read: the exit status stays the only
	// verdict, and a pass stays eligible for a staged prediction. Requires
	// warden >= 0.38.0 on every machine that reads the config: older releases
	// reject the key.
	//
	// omitempty matters in both encodings, as for Profile: Save must not write
	// the key into a config that does not use it, and the configuration digest
	// of a repo without it is part of signed execution contracts.
	Diagnostics map[string]string `yaml:"diagnostics,omitempty" json:"Diagnostics,omitempty"`

	// Workspaces configures monorepo mode (design 0006): which ecosystems'
	// workspaces are discovered, and which changes select which of them. It
	// is a preview: this release validates and resolves it, and `policy
	// explain` shows it, but no step runs per workspace yet. Requires the
	// release that ships it on every machine that reads the config: older
	// releases reject the key.
	//
	// omitempty matters in both encodings, as for Profile.
	Workspaces *WorkspacesConfig `yaml:"workspaces,omitempty" json:"Workspaces,omitempty"`

	// PerWorkspace maps a shell check to the command it runs per workspace
	// instead of once for the repository. A step is defined here or under
	// commands:, never both. A preview, like Workspaces.
	PerWorkspace map[string]PerWorkspaceStep `yaml:"per_workspace,omitempty" json:"PerWorkspace,omitempty"`

	// SymlinkDeps opts out of dependency materialization. By default warden
	// copies gitignored dependency directories (node_modules) into the
	// disposable worktree as REAL files, so any tool works — including Next.js 16
	// / Turbopack, which rejects a node_modules symlink whose target resolves
	// outside the worktree root. Hardlinks are near-instant on the same
	// filesystem (and fall back to a byte copy across filesystems). Set
	// `symlink_deps: true` to force the old fast symlink instead — fine for
	// tsc/eslint/vitest/Node (which follow symlinks) and cheaper when node_modules
	// is large and the worktree temp dir is on a different filesystem.
	SymlinkDeps *bool `yaml:"symlink_deps"`

	// MaterializeDeps is deprecated: materialization is now the default (see
	// SymlinkDeps). The field is still parsed for backward compatibility but no
	// longer changes behavior.
	MaterializeDeps []string `yaml:"materialize_deps"`

	// Writes lists steps that mutate the worktree and must therefore run as
	// sequential barriers rather than in a parallel batch. Warden already treats
	// rebase, auto-fix, and coding-agent steps as writers; use this for a custom
	// step (a codegen or formatter command) that edits tracked files, so a
	// concurrent lint/test never reads a half-written tree. e.g. `writes: [codegen]`.
	Writes []string `yaml:"writes"`

	// CommitScoped lists steps whose verdict depends on the commit rather than
	// only on its tree: a commit-message lint, a signed-commit check, a version
	// from `git describe`, a changelog from history, anything that reads the
	// parent commits or the WARDEN_BRANCH / WARDEN_CHANGED_FILES context. A run
	// containing one never yields a reusable tree-scoped proof (ADR 0010).
	// warden already classifies rebase, credentials, agent steps, a delta
	// security-scan and commands that visibly read that context; list a step
	// here when a script it runs does so internally. e.g. `commit_scoped: [changelog]`.
	CommitScoped []string `yaml:"commit_scoped,omitempty" json:"CommitScoped,omitempty"`

	// TreeSafe lists steps whose command warden cannot see into (a script, a
	// make target, an npm script, an interpreter) but whose author asserts
	// that the verdict reads only the tree: no git history, no WARDEN_BRANCH
	// or WARDEN_CHANGED_FILES. Such steps are commit-scoped by default, so a
	// tree-scoped proof fails closed (ADR 0010 §5); listing one here lets its
	// proof be reused. It never overrides commit_scoped, the built-in
	// classifications, or a command that visibly reads the commit.
	TreeSafe []string `yaml:"tree_safe,omitempty" json:"TreeSafe,omitempty"`

	// Advisory lists command steps whose result is shown and never stops the
	// push (ADR 0017): a failing exit, a timeout or a missing program is
	// printed and the gate goes on. The step is never reported as passed,
	// the note records only that it was advisory, and it never satisfies a
	// required step. Refused for credentials and for any step the profile
	// requires. e.g. `advisory: [review]` with `commands: { review: "…" }`.
	//
	// Release first, config second: an older warden refuses this field.
	// Omitted from the configuration digest when empty.
	Advisory []string `yaml:"advisory,omitempty" json:"Advisory,omitempty"`

	// AgentCommands maps an agent name (as selected by `agent` or a rule's
	// per-step agent override) to the shell command that invokes it. The
	// template may reference {prompt}, {step}, and {repo}; e.g.
	//   agent_commands: { claude: "claude -p {prompt}", codex: "codex exec {prompt}" }
	// An agent step with no matching command is an advisory skip — Warden never
	// guesses a coding-agent CLI contract.
	AgentCommands map[string]string `yaml:"agent_commands"`

	// Steps lists the step subset per hook. Keys are "pre_commit"/"pre_push".
	Steps map[string][]StepName `yaml:"steps"`

	// Parallel toggles concurrent execution of independent (read-only) steps.
	// Unset (nil) defaults to enabled; set `parallel: false` to force the
	// classic one-step-at-a-time pipeline.
	Parallel *bool `yaml:"parallel"`

	// Notify toggles a desktop notification when an interactive pre-push run
	// finishes. Unset (nil) defaults to enabled; set `notify: false` to silence.
	Notify *bool `yaml:"notify"`

	// NotifyAfter is the minimum run duration before a PASSING interactive
	// pre-push fires a desktop notification (e.g. "30s", "2m"). Empty defaults
	// to 10s. A failed/blocked push always notifies regardless of duration.
	// Ignored when notify is false. A malformed or negative value is rejected at
	// config load (see Validate) rather than silently ignored.
	NotifyAfter string `yaml:"notify_after"`

	Risk RiskConfig `yaml:"risk"`

	// SecurityScan tunes the `security-scan` step: what it fails on (a delta
	// against the merge-base, or the tree's total state) and whether it refuses
	// to run on scanner version drift. See SecurityScanConfig.
	SecurityScan SecurityScanConfig `yaml:"security_scan"`

	// PR configures optional pull-request creation after a passing push.
	PR PRConfig `yaml:"pr"`

	// Status configures publishing the gate verdict to the forge as a commit
	// status, for repositories whose CI cannot run. Off by default.
	Status StatusConfig `yaml:"status"`

	// Push configures how warden performs the push it owns — notably whether a
	// rebased branch may be rewritten (see PushConfig). Nil takes the defaults.
	Push *PushConfig `yaml:"push"`

	// TrustedKeys is the committed roster of signer fingerprints (or full base64
	// public keys) whose provenance the repo trusts. When non-empty, a bare
	// `warden verify` / `verify --range` (no `--key` flag) escalates from
	// "attested" to "trusted-signed" against this set — so committing a roster
	// turns on trust enforcement repo-wide, and `warden-gate` needs no hand-passed
	// fingerprints. Because it rides on Config, it inherits through `extends:`: an
	// org base policy names its signers once and every repo unions them in (a repo
	// can add its own, visibly, in a reviewed diff; it cannot silently drop the
	// org's). Get a fingerprint with `warden key show`; list the roster with
	// `warden key list`.
	TrustedKeys []string `yaml:"trusted_keys"`

	// RetiredKeys are signers that left trusted_keys in a routine rotation
	// (ADR 0014 §3). A note validly signed by one counts as anchored only on
	// its LastSigned commit and that commit's ancestors; on any later commit
	// it is refused. Deleting a key outright instead refuses every note it
	// signed: that is revocation. A key also listed in TrustedKeys is
	// trusted without bound.
	//
	// Release first, config second: an older warden refuses this field.
	// Omitted from the configuration digest when empty, so adding the field
	// changes no existing digest (signed execution contracts carry it).
	RetiredKeys []RetiredKey `yaml:"retired_keys,omitempty" json:"RetiredKeys,omitempty"`

	// Forge configures whether a range gate accepts commits the forge itself
	// created — squash merges, web edits, Dependabot and nox remediation.
	Forge ForgeConfig `yaml:"forge"`

	// Signing configures the WRITE side of provenance signing.
	Signing SigningConfig `yaml:"signing"`

	// AgentTrace configures notarization of an Agent Trace record.
	AgentTrace AgentTraceConfig `yaml:"agent_trace"`

	// Platforms maps a command step to the one platform its result counts on,
	// as os/arch ("linux/amd64"). A step that is not named counts wherever it
	// runs. A named one runs only where it can count: on that platform, or in
	// a container of it (ADR 0025). The note then records the platform.
	//
	// Release first, config second: an older warden refuses this field.
	// Omitted from the configuration digest when empty.
	Platforms map[string]string `yaml:"platforms,omitempty" json:"Platforms,omitempty"`

	// LightSteps names the pre-push steps that need no slot in the user's gate
	// queue (ADR 0026). They run first, and the queue is entered for the rest
	// only when they pass. None by default.
	//
	// Release first, config second: an older warden refuses this field.
	// Omitted from the configuration digest when empty.
	LightSteps []string `yaml:"light_steps,omitempty" json:"LightSteps,omitempty"`

	Rules []Rule `yaml:"rules"`
}

// AgentTraceConfig controls whether warden notarizes an Agent Trace record.
//
// Off by default. Agent Trace is a draft RFC, and a gate should not start
// depending on a moving spec because someone upgraded warden — opting in is how
// a repo says it accepts that.
type AgentTraceConfig struct {
	// Path is the repo-relative Agent Trace record to notarize. Empty disables
	// notarization entirely.
	Path string `yaml:"path"`
	// Required fails the run when the record is absent or unreadable, instead of
	// gating without it.
	//
	// The default is deliberately permissive: a human commit legitimately has no
	// agent trace, so a missing record is the normal case rather than an error.
	// Set this in a repo where every change is expected to carry one and its
	// absence is itself the finding.
	Required bool `yaml:"required"`
}

// SigningConfig controls how a run record is signed.
//
// The READ side has been configurable since trusted_keys: a verifier can demand
// a signature, and demand one from a named key. The WRITE side had nothing —
// so a repo could not state the one thing that makes the read side meaningful,
// namely that an unsigned note is never produced in the first place.
//
// Signing is otherwise best-effort by design: an unwritable config dir, a
// malformed key file, or a failure inside Sign leaves the note unsigned rather
// than failing a push that already succeeded. That default is right — a
// developer should not be blocked from pushing because a key directory went
// read-only — but it is SILENT, so a repo can accumulate unsigned notes for
// months and only find out when a CI `verify --require-signed` starts failing.
type SigningConfig struct {
	// Signer selects the signing scheme: "local" (default) is warden's own
	// per-machine ed25519 key; "ssh" uses the developer's SSH key — the same one
	// git signs commits with when gpg.format=ssh.
	//
	// The local key is generated per machine and means nothing to anyone else, so
	// a trusted_keys roster of warden fingerprints has to be hand-maintained with
	// no way to check an entry against any identity system. An SSH key is one a
	// forge already publishes and can revoke.
	Signer string `yaml:"signer"`
	// SSHKey is the key to sign with when Signer is "ssh". Empty falls back to
	// git's user.signingkey, which is already set in any repo signing commits —
	// so the common case needs no warden-specific configuration at all. Either
	// the private or the .pub path works.
	SSHKey string `yaml:"ssh_key"`
	// Required refuses to write an unsigned note, failing the run instead.
	//
	// Default false, so nothing changes for an existing repo. Set it where the
	// provenance is load-bearing: a repo whose CI gates on --require-signed
	// should not be able to produce notes that gate will later reject, because
	// by then the commit is in history and whoever could have fixed it has moved
	// on. Enforcement only at verification time is enforcement too late.
	Required bool `yaml:"required"`
}

// ValidTrustedKey reports whether s is a usable trusted-key roster entry: a
// 16-hex-char fingerprint (as `warden key show` prints) or a full base64 ed25519
// public key. Rejecting anything else at config load stops a typo'd entry from
// silently trusting no one (or, worse, reading as a match it isn't).
func ValidTrustedKey(s string) bool {
	if isFingerprint(s) {
		return true
	}
	if KeyFingerprint(s) != "" { // a full base64 ed25519 public key
		return true
	}
	// An SSH public key line, or OpenSSH's own SHA256 fingerprint — the forms a
	// forge publishes, so a roster can name an identity someone else maintains.
	return SSHKeyFingerprint(s) != "" || strings.HasPrefix(s, "SHA256:")
}

// RetiredKey is a signer retired from the roster with the last commit it may
// vouch for (ADR 0014 §3).
type RetiredKey struct {
	Key        string `yaml:"key"`
	LastSigned string `yaml:"last_signed"`
}

// isFullCommitID reports whether s is a full lowercase SHA-1 or SHA-256
// commit id.
func isFullCommitID(s string) bool {
	if len(s) != 40 && len(s) != 64 {
		return false
	}
	for _, c := range s {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

func isFingerprint(s string) bool {
	if len(s) != 16 {
		return false
	}
	for _, c := range s {
		isHex := (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')
		if !isHex {
			return false
		}
	}
	return true
}

// Validate rejects a parsed config that carries an unsafe step name. Every
// StepName that can enter the resolved pipeline — the per-hook `steps:` lists
// and the step names named by rules (auto_fix, per-step agent, add/skip/
// insert_after) — must pass StepName.Valid so a custom step cannot smuggle a
// path separator or shell metacharacter into the custom-step binary lookup. It
// is called by the config loader after parsing so an invalid name fails the
// load rather than reaching exec.LookPath. Built-in names always pass.
func (c Config) Validate() error {
	if err := c.Execution.Validate(); err != nil {
		return err
	}
	if c.Profile != "" {
		if _, err := ParseComplianceProfile(c.Profile); err != nil {
			return err
		}
	}
	for _, name := range c.PredictiveCache {
		if !StepName(name).Valid() {
			return fmt.Errorf("invalid step name %q in predictive_cache", name)
		}
	}
	if err := c.validateDiagnostics(); err != nil {
		return err
	}
	if err := c.validateWorkspaces(); err != nil {
		return err
	}
	for hook, names := range c.Steps {
		for _, n := range names {
			if !n.Valid() {
				return fmt.Errorf("invalid step name %q in steps.%s: names must match [a-zA-Z0-9][a-zA-Z0-9_-]*", string(n), hook)
			}
		}
	}
	for _, n := range c.Writes {
		if !StepName(n).Valid() {
			return fmt.Errorf("invalid step name %q in writes", n)
		}
	}
	for _, n := range c.CommitScoped {
		if !StepName(n).Valid() {
			return fmt.Errorf("invalid step name %q in commit_scoped", n)
		}
	}
	if err := c.validateAdvisory(); err != nil {
		return err
	}
	if err := c.validatePlatforms(); err != nil {
		return err
	}
	for _, n := range c.LightSteps {
		if !StepName(n).Valid() {
			return fmt.Errorf("invalid step name %q in light_steps", n)
		}
	}
	for _, n := range c.TreeSafe {
		if !StepName(n).Valid() {
			return fmt.Errorf("invalid step name %q in tree_safe", n)
		}
		if slices.Contains(c.CommitScoped, n) {
			return fmt.Errorf("step %q is listed in both commit_scoped and tree_safe", n)
		}
	}
	for i, r := range c.Rules {
		for n := range r.Then.AutoFix {
			if !n.Valid() {
				return fmt.Errorf("invalid step name %q in rules[%d].then.auto_fix", string(n), i)
			}
		}
		for n := range r.Then.Agent {
			if !n.Valid() {
				return fmt.Errorf("invalid step name %q in rules[%d].then.agent", string(n), i)
			}
		}
		for hook, edit := range r.Then.Steps {
			for _, n := range edit.Add {
				if !n.Valid() {
					return fmt.Errorf("invalid step name %q in rules[%d].then.steps.%s.add", string(n), i, hook)
				}
			}
			for _, n := range edit.Skip {
				if !n.Valid() {
					return fmt.Errorf("invalid step name %q in rules[%d].then.steps.%s.skip", string(n), i, hook)
				}
			}
			if edit.InsertAfter != "" && !edit.InsertAfter.Valid() {
				return fmt.Errorf("invalid step name %q in rules[%d].then.steps.%s.insert_after", string(edit.InsertAfter), i, hook)
			}
		}
	}
	// notify_after, when set, must be a valid non-negative Go duration. Rejecting
	// it here — at load, next to the other field checks — surfaces a typo (e.g.
	// "10" with no unit, or "10ss") as a clear config error instead of silently
	// snapping back to the 10s default and leaving the operator to wonder why
	// their threshold never took effect.
	if c.NotifyAfter != "" {
		if err := validateDuration("notify_after", c.NotifyAfter); err != nil {
			return err
		}
	}
	// Each timeout, when set, must likewise be a valid non-negative Go duration.
	// The stakes are higher than notify_after: a malformed value ("30" with no
	// unit, "5mm") parses to nothing downstream and silently means "no limit", so
	// a wedged step would hang the gate unbounded — the exact opposite of what a
	// safety timeout is for. "0" is allowed as the explicit no-limit marker.
	for step, s := range c.Timeouts {
		if err := validateDuration(fmt.Sprintf("timeout for step %q", step), s); err != nil {
			return err
		}
	}
	// A security_scan.mode typo must not resolve to a default: the setting is
	// exactly "how strict is the security gate", and silently choosing for the
	// operator is how a repo that asked for `total` ends up gating on a delta.
	if err := c.SecurityScan.Validate(); err != nil {
		return err
	}
	// Each trusted-key entry must be a real fingerprint or public key — a bad one
	// would silently trust nobody, quietly disabling the very gate it configures.
	for i, k := range c.TrustedKeys {
		if !ValidTrustedKey(k) {
			return fmt.Errorf("invalid trusted_keys[%d] %q: expected a 16-hex fingerprint (see `warden key show`) or a base64 ed25519 public key", i, k)
		}
	}
	for i, r := range c.RetiredKeys {
		if !ValidTrustedKey(r.Key) {
			return fmt.Errorf("invalid retired_keys[%d].key %q: expected a 16-hex fingerprint (see `warden key show`) or a base64 ed25519 public key", i, r.Key)
		}
		// A full commit id, never a ref or an abbreviation: the bound must
		// not move when a branch does, or resolve differently in a clone.
		if !isFullCommitID(r.LastSigned) {
			return fmt.Errorf("invalid retired_keys[%d].last_signed %q: expected the full commit id of the last commit the key may vouch for", i, r.LastSigned)
		}
	}
	return c.validatePush()
}

// validateDiagnostics rejects a diagnostics entry warden could not act on: a
// step that does not run a shell command, or a path that is not a plain
// location inside the repository. A typo here would otherwise read as a check
// with nothing to report.
func (c Config) validateDiagnostics() error {
	for step, file := range c.Diagnostics {
		name := StepName(step)
		if !name.Valid() {
			return fmt.Errorf("invalid step name %q in diagnostics", step)
		}
		// security-scan runs its command through its own reader (it gates on
		// the scanner's report), so a declared file would never be read there.
		if name == StepSecurityScan || (name.IsBuiltin() && name != StepLint && name != StepTest) {
			return fmt.Errorf("invalid diagnostics.%s: only shell checks (lint, test, or a step defined under commands:) can declare a SARIF file", step)
		}
		if !ValidDiagnosticsPath(file) {
			return fmt.Errorf("invalid diagnostics.%s %q: must be a relative path inside the repository, written with forward slashes, without \"..\"", step, file)
		}
	}
	return nil
}

// ValidDiagnosticsPath reports whether p names a file inside the repository:
// relative, slash-separated, clean, and without ".." or empty elements.
func ValidDiagnosticsPath(p string) bool {
	if p == "" || strings.ContainsAny(p, "\\\x00") || strings.HasPrefix(p, "/") || path.Clean(p) != p || p == "." {
		return false
	}
	for _, elem := range strings.Split(p, "/") {
		if elem == ".." || elem == "." || elem == "" {
			return false
		}
	}
	// A drive letter or volume name is absolute on Windows.
	return filepath.IsLocal(filepath.FromSlash(p))
}

// validateDuration reports why a config duration string is unusable, or nil if
// it is a valid non-negative Go duration. field names the setting for the error
// (e.g. "notify_after"). Empty is the caller's to allow or reject before calling.
func validateDuration(field, value string) error {
	d, err := time.ParseDuration(value)
	if err != nil {
		return fmt.Errorf("invalid %s %q: must be a Go duration such as \"30s\" or \"5m\": %w", field, value, err)
	}
	if d < 0 {
		return fmt.Errorf("invalid %s %q: must not be negative", field, value)
	}
	return nil
}

// HookConfig is the `hooks:` section of .warden.yaml. It is deprecated
// (#474): nothing decides which hooks are installed or run from it, warden
// no longer writes it, and a command run in a repository whose config sets
// it warns. It still parses, so existing configs keep loading; a later minor
// release removes it. Hooks are armed per clone, by `warden init --hooks`
// and `warden hooks enable|disable`.
type HookConfig struct {
	PreCommit bool `yaml:"pre_commit"`
	PrePush   bool `yaml:"pre_push"`
}

// Enabled reports whether the given hook is switched on.
func (h HookConfig) Enabled(hook Hook) bool {
	switch hook {
	case PreCommit:
		return h.PreCommit
	case PrePush:
		return h.PrePush
	default:
		return false
	}
}

// RiskConfig carries the tunable risk thresholds.
type RiskConfig struct {
	DiffLinesHigh    int `yaml:"diff_lines_high"`
	FilesTouchedHigh int `yaml:"files_touched_high"`
}

// Thresholds resolves the config to a RiskThresholds, substituting documented
// defaults for any unset (zero) field.
func (r RiskConfig) Thresholds() RiskThresholds {
	t := DefaultRiskThresholds()
	if r.DiffLinesHigh > 0 {
		t.DiffLinesHigh = r.DiffLinesHigh
	}
	if r.FilesTouchedHigh > 0 {
		t.FilesTouchedHigh = r.FilesTouchedHigh
	}
	return t
}

// Rule is a single policy rule: match conditions and the overrides they apply
// when all conditions hold (§5.2).
type Rule struct {
	Match Match `yaml:"match"`
	Then  Then  `yaml:"then"`
}

// Match holds the conditions of a rule. A rule matches when every set field is
// satisfied. An unset field is not a condition.
type Match struct {
	Branch string   `yaml:"branch"`
	Paths  []string `yaml:"paths"`
	Risk   Risk     `yaml:"risk"`
}

// Then holds the overrides a matching rule contributes.
type Then struct {
	// AutoFix maps a step to its retry budget (auto_fix.<step>: N).
	AutoFix map[StepName]int `yaml:"auto_fix"`
	// RequireApproval forces an approval pause for the run.
	RequireApproval *bool `yaml:"require_approval"`
	// Agent maps a step to the coding-agent binary it should use.
	Agent map[StepName]string `yaml:"agent"`
	// Steps carries per-hook add/skip/insert directives.
	Steps map[string]StepEdit `yaml:"steps"`
}

// StepEdit mutates the step list for a hook (§5.1). Add is unioned across
// matching rules; Skip removes; InsertAfter positions an Add.
type StepEdit struct {
	Add         []StepName `yaml:"add"`
	Skip        []StepName `yaml:"skip"`
	InsertAfter StepName   `yaml:"insert_after"`
}

// Specificity scores a match for stacking tie-breaks: more conditions set =
// more specific (§5.2). Branch/risk/paths each count once.
func (m Match) Specificity() int {
	n := 0
	if m.Branch != "" {
		n++
	}
	if m.Risk != "" {
		n++
	}
	if len(m.Paths) > 0 {
		n++
	}
	return n
}

// validateAdvisory checks advisory: (ADR 0017). An advisory step is a command
// step whose failure is shown and not judged, so it needs a command, may not
// be credentials (a secret in a commit cannot be taken back), and may not be
// a step the profile requires (an advisory step never satisfies one).
func (c Config) validateAdvisory() error {
	var required []StepName
	if c.Profile != "" {
		if p, err := ParseComplianceProfile(c.Profile); err == nil {
			required = append(p.RequiredSteps(PreCommit), p.RequiredSteps(PrePush)...)
		}
	}
	for _, n := range c.Advisory {
		s := StepName(n)
		switch {
		case !s.Valid():
			return fmt.Errorf("invalid step name %q in advisory", n)
		case s == StepCredentials:
			return fmt.Errorf("advisory: credentials cannot be advisory: a secret in a commit cannot be taken back, so it must stop the commit")
		case s == StepRebase:
			return fmt.Errorf("advisory: rebase is not a command step: it ignores commands.rebase, so it cannot be advisory")
		case slices.Contains(required, s):
			return fmt.Errorf("advisory: %s cannot be advisory under profile %s, which requires it; an advisory step never satisfies a required one", n, c.Profile)
		case strings.TrimSpace(c.Commands[n]) == "":
			return fmt.Errorf("advisory: %s has no command; advisory applies to command steps, so set commands.%s", n, n)
		}
	}
	if c.Profile == "" {
		return nil
	}
	p, err := ParseComplianceProfile(c.Profile)
	if err != nil || !p.AgentBoundary().Active() {
		return nil
	}
	for _, s := range []StepName{StepIntent, StepReview, StepDocument} {
		if strings.TrimSpace(c.Commands[string(s)]) != "" {
			return fmt.Errorf("commands.%s: profile %s governs %s as an agent step (isolation, environment, required execution), so it cannot be a command; remove commands.%s, or name the command another step", s, p, s, s)
		}
	}
	return nil
}
