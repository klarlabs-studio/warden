// Package cli is Warden's command-line delivery surface. Run dispatches
// subcommands over the shared service facade; the hook shims installed by
// `warden init` invoke `warden run <hook>` here.
package cli

import (
	"fmt"
	"io"
	"os"
)

// Run parses args (including argv[0]) and dispatches a subcommand, returning a
// process exit code. stdout/stderr are injected for testability.
func Run(args []string, stdout, stderr io.Writer) int {
	beginInvocation(args, stderr)
	if len(args) < 2 {
		return cmdHelp(stdout)
	}
	cmd, rest := args[1], args[2:]

	switch cmd {
	case "status":
		if len(rest) > 0 && rest[0] == "publish" {
			return cmdStatusPublish(rest[1:], stdout, stderr)
		}
		return cmdStatus(stdout, stderr)
	case "init":
		return cmdInit(rest, stdout, stderr)
	case "clean":
		return cmdClean(rest, stdout, stderr)
	case "import":
		return cmdImport(rest, stdout, stderr)
	case "audit":
		return cmdAudit(rest, stdout, stderr)
	case "evidence":
		return cmdEvidence(rest, stdout, stderr)
	case "hooks":
		return cmdHooks(rest, stdout, stderr)
	case "run":
		return cmdRun(rest, stdout, stderr)
	case "policy":
		return cmdPolicy(rest, stdout, stderr)
	case "steps":
		return cmdSteps(rest, stdout, stderr)
	case "workspaces":
		return cmdWorkspaces(rest, stdout, stderr)
	case "doctor":
		return cmdDoctor(rest, stdout, stderr)
	case "fleet":
		return cmdFleet(rest, stdout, stderr)
	case "ci":
		return cmdCI(rest, stdout, stderr)
	case "verify":
		return cmdVerify(rest, stdout, stderr)
	case "attest":
		return cmdAttest(rest, stdout, stderr)
	case "attest-external":
		return cmdAttestExternal(rest, stdout, stderr)
	case "reattest":
		return cmdReattest(rest, stdout, stderr)
	case "key":
		return cmdKey(rest, stdout, stderr)
	case "hold":
		return cmdHold(rest, os.Stdin, stderr)
	case "trust":
		return cmdTrust(rest, stdout, stderr)
	case "why":
		return cmdWhy(rest, stdout, stderr)
	case "recipes":
		return cmdRecipes(rest, stdout, stderr)
	case "watch":
		return cmdWatch(rest, stdout, stderr)
	case "feedback":
		return cmdFeedback(rest, stdout, stderr)
	case "attach":
		return cmdAttach(rest, stdout, stderr)
	case "report":
		return cmdReport(rest, stdout, stderr)
	case "axi":
		return cmdAxi(rest, stdout, stderr)
	case "mcp":
		return cmdMCP(rest, stdout, stderr)
	case "help", "-h", "--help":
		return cmdHelp(stdout)
	case "version", "--version":
		return cmdVersion(rest, stdout, stderr)
	default:
		_, _ = fmt.Fprintf(stderr, "warden: unknown command %q\n", cmd)
		return 2
	}
}

func cmdHelp(w io.Writer) int {
	_, _ = fmt.Fprint(w, `warden — configurable git commit/push gate

Usage:
  warden status                               show gate state, armed hooks, policy
  warden status publish --commit c --key fp [--retired-key fp@c] [--min-profile p] [--remote r] [--trusted-anchor c]
                                              post warden/gate for a commit whose trusted, full note is on
                                              the remote; status: is read from the remote main's tip
  warden init [--hooks=pre-commit,pre-push]   initialize gate, install hooks (--keep-existing: next to hooks already there)
  warden import [--write]                     generate .warden.yaml from existing CI/Makefile/scripts
  warden audit [--branch b] [--format json|md] export a commit-provenance report
  warden evidence [--from D] [--to D] [--format md|json|oscal] [--frameworks soc2,iso27001]
                                              audit as GRC evidence: period-scoped population,
                                              exceptions with reasons, control mapping and limits
  warden hooks enable|disable <hook>          install or remove a hook in this clone (never edits .warden.yaml)
  warden hooks repin [vX.Y.Z]                 re-pin armed hooks to the running release, or the one named
  warden run <pre-commit|pre-push>            run the gate (invoked by hooks)
  warden run <schedule|release>               run the checks of steps.schedule or steps.release and
                                              publish a signed result per platform (for a scheduler)
  warden hold --ready FILE                    for a gate prefix (#542): write FILE, hold until stdin closes
  warden policy explain [--hook h] [--branch b] [--paths glob,...] [--chart]
  warden steps list                           list built-in + custom steps
  warden workspaces [--affected [--base rev]] [--json]
                                              (preview) list the monorepo's workspaces at HEAD, or
                                              the ones a change from --base affects, with reasons
  warden doctor [--branch b] [--ci]           audit provenance since adoption (--ci: exit 3 on drift)
  warden ci plan --policy f --key k [--json] plan CI job reuse from protected contracts
  warden ci [--branch b] [--wait]             report CI status for the branch's PR
  warden verify [--commit c] [--key fp] [--quiet|--json]  exit 0 if the commit is warden-validated (CI skip)
  warden verify --range base..head [--require-signed] [--key fp] [--json]  gate every commit in a range
  warden attest [--commit c] [--key fp]       emit a commit's provenance as an in-toto statement (SLSA/sigstore interop)
                                              (--read-only: fetch and write nothing, run nothing the
                                              checkout's Git configuration names; Git settings passed in
                                              the environment, as with GIT_CONFIG_COUNT, are ignored on purpose)
  warden reattest [--commit c] [--push]       re-attest a squash-merge commit from the tree-identical validated commit
  warden reattest --all [--branch b] [--push] sweep a branch: re-attest every recoverable squash-merge gap
  warden reattest --all --dry-run             show what the sweep would do, writing nothing
  warden reattest --check --source h [--tree t] before a merge: would reattest carry h's gate over? 0 yes, 1 no, 3 could not tell
  warden key show                             print this machine's provenance signing key
  warden key list                             print the repo's trusted-signer roster (.warden.yaml trusted_keys)
  warden trust add|list|remove [path]         allow the agent surfaces to run THIS repo's commands
  warden why [commit]                         explain what the gate did for a commit (from its note)
  warden recipes [name]                        list / print paste-able check recipes (gitleaks, semgrep, …)
  warden watch                                 re-run the fast checks on save (dev feedback loop)
  warden watch --staged [--once]                precompute opted-in staged container checks
  warden feedback status [--format json|sarif|problems]  what the staged watcher last observed, with freshness
  warden attach                                watch a running gate live from another terminal
  warden report [--days N] [--hook H] [--json] where the time of this clone's gate runs goes, from the
                                              local run history (config.yaml: history: false
                                              switches it off)
  warden clean [--all [--dry-run]]             remove the build cache, step logs and run history (--all: the build caches of every worktree)
  warden clean --legacy-containers             and stopped pre-v0.38.0 containers
  warden axi <verb>                           agent surface (TOON output)
  warden mcp serve                            MCP server over stdio
  warden version [--json]                     the version, and whether a newer release is out
`)
	return 0
}

// fail prints an error to stderr and returns a non-zero code.
func fail(stderr io.Writer, err error) int {
	_, _ = fmt.Fprintf(stderr, "warden: %v\n", err)
	return 1
}
