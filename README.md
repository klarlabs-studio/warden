<p align="center">
  <img src="assets/logo.svg" alt="warden" width="116" height="116">
</p>

<h1 align="center">warden</h1>

<p align="center">
  <a href="https://github.com/klarlabs-studio/warden/actions/workflows/ci.yml"><img src="https://github.com/klarlabs-studio/warden/actions/workflows/ci.yml/badge.svg" alt="CI"></a>
  <a href="https://github.com/klarlabs-studio/warden/releases/latest"><img src="https://img.shields.io/github/v/release/klarlabs-studio/warden?sort=semver" alt="Release"></a>
  <a href="https://www.npmjs.com/package/@klarlabs-studio/warden"><img src="https://img.shields.io/npm/v/@klarlabs-studio/warden?logo=npm" alt="npm"></a>
  <a href="https://pkg.go.dev/go.klarlabs.de/warden"><img src="https://pkg.go.dev/badge/go.klarlabs.de/warden.svg" alt="Go Reference"></a>
  <a href="LICENSE"><img src="https://img.shields.io/github/license/klarlabs-studio/warden" alt="License: Apache-2.0"></a>
</p>

**Prove what happened to a commit before it leaves your machine.**

Warden answers three questions about every commit, and can prove the answers to
someone who wasn't there:

- **What produced it** — human, or which agent
- **Was it actually checked** — which policy ran, and passed
- **Can I trust that** — signed by an identity your forge already knows

It does that by gating `git commit` and `git push` themselves — **native git
hooks**, no second remote and no changed muscle memory — running your checks in a
**disposable worktree** so a pass means a pass, then writing a signed,
hash-chained note that travels with the repo. CI reads that note and **skips
re-running the checks it already knows passed**.

Policy is a set of stacking **rules** (branch, path glob, risk heuristic), and the
pipeline is extensible with a typed subprocess SDK.

### Why this matters now

Most code review still assumes a human wrote the code. Increasingly one didn't —
and the tools that record AI authorship all work the same way: **the agent that
wrote the code also writes the record saying what it wrote.** That's a
self-report, and nothing stops it being edited afterwards.

Warden doesn't emit those records. It **notarizes** them — hashing whatever
[Agent Trace](https://github.com/cursor/agent-trace) record is present at the
moment it gates the commit and binding that digest into the signed note. Rewrite
a `contributor: ai` range as `human` later and `warden why` says so.

That's the difference between attribution you can *verify* and attribution an
agent *claims*.

Built on [`axi-go`](https://go.klarlabs.de/axi) (execution kernel — typed actions, effect-gated approval, tamper-evident evidence chain), [`fortify`](https://go.klarlabs.de/fortify) (resilience), [`statekit`](https://go.klarlabs.de/statekit) (policy visualization), and [`mcp-go`](https://go.klarlabs.de/mcp) (MCP surface).

## Why not just a Makefile / CI?

`make ci` runs your checks — but in your **dirty working tree** ("passes locally,
fails CI"), and only when you **remember** to run it, leaving **no trace**.
Warden does what a Makefile can't:

- **Runs clean.** Every check runs in a disposable worktree whose *tracked* tree
  is seeded from the commit, not from your dirty working copy — so a pass is a
  pass on what you are actually shipping. (Gitignored dependency directories are
  the deliberate exception: `node_modules` is exposed from your live checkout
  rather than reinstalled, which is fast but means installed deps that have
  drifted from the committed lockfile are the ones your checks see. See
  [Dependencies come from your checkout](#dependencies-come-from-your-checkout).)
- **Can't be forgotten.** Native `git` hooks fire automatically; no discipline
  required, no changed muscle memory.
- **Leaves proof.** Each gated commit gets a signed, hash-chained validation note
  that travels with the repo — so **CI can trust it and skip re-running the
  checks it already knows passed**, cutting minutes and cost on every push
  ([provenance-skip](docs/ci-provenance-skip.md)). That is the same note the
  attribution and audit surfaces read; proof is not a side feature bolted on.
- **Scales with risk.** Rules match on branch / path / diff size, so heavy
  checks and human approval apply only where they matter.

It complements your checks rather than replacing them: point warden at the
commands you already run (`warden import` reads them from your Makefile, npm
scripts, pre-commit config, lefthook, or CI).

## How this relates to what you may already use

Warden overlaps three tool categories and replaces none of them:

| | They answer | Warden answers |
|---|---|---|
| **husky / lefthook / pre-commit** | *"run these checks on commit"* | …in a clean worktree, and leave proof |
| **gittuf** | *"was this ref advanced by an authorized key?"* — authorization | *"did the checks actually run and pass on this tree?"* — validation |
| **sigstore / gitsign** | *"who signed this, per a transparency log"* | warden signs with a local key or your SSH key; `signing.signer` is where a keyless signer would slot in |
| **SLSA** | build provenance, at the artifact layer; the v1.2 **Source Track** is attested by your *forge* | source provenance, one layer earlier — exportable as a VSA-shaped statement (`warden attest --predicate vsa`), carrying warden's verdict rather than a SLSA level ([ADR 0004](docs/adr/0004-slsa-source-track-and-verified-levels.md)) |
| **Agent Trace** | a standard shape for AI attribution | makes someone else's trace **tamper-evident** |

A gittuf policy requiring a warden attestation, or a warden note wrapped in a
cosign envelope, are both sensible. Warden deliberately does not claim
`slsa.dev/provenance`: that predicate means *build* provenance, and saying so
would misrepresent what warden checked.

## Install

warden is one static binary; pick whatever your machine already has — no Go
toolchain required.

```bash
# npx — no install (works anywhere Node is present)
npx @klarlabs-studio/warden init

# curl (Linux/macOS)
curl -fsSL https://raw.githubusercontent.com/klarlabs-studio/warden/main/scripts/install.sh | sh

# Homebrew
brew trust klarlabs-studio/tap        # first time only
brew install --cask klarlabs-studio/tap/warden

# Go devs
go install go.klarlabs.de/warden@latest   # or: go run go.klarlabs.de/warden@latest init
```

Homebrew refuses to load a cask from a third-party tap it has not been told
to trust, so the first install of anything from this tap needs
`brew trust klarlabs-studio/tap` once — per machine, not per tool.

On Windows: `irm https://raw.githubusercontent.com/klarlabs-studio/warden/main/scripts/install.ps1 | iex`.

The `npx @klarlabs-studio/warden` package is a ~15-line launcher: it ships the prebuilt binary
per platform (the [esbuild pattern](https://github.com/evanw/esbuild/tree/main/npm))
and execs it. All logic lives in the one Go binary; every channel above ships
that same binary.

Every self-fetched binary — the installer scripts and the version-pinned git
hook that bootstraps warden on a fresh clone — is **SHA-256-verified against the
release's `checksums.txt` before it is made executable, and fails closed on any
mismatch**; the cached binary is re-verified on every run. See
[SECURITY.md](SECURITY.md#supply-chain-integrity-of-the-self-fetched-binary) for
the integrity model and the signature-verification follow-up.

## Adopt an existing repo in one command

```bash
cd your-repo
warden import --write   # reads your Makefile / package.json / pre-commit / prek / Lefthook / Husky / CI
warden init             # installs hooks + records the adoption point
```

The hooks of pre-commit, prek, Lefthook 2 and Husky run as they are, each tool
with its own configuration, and `import` names what it leaves out. See the
[hook ecosystem bridge](docs/hook-ecosystem-bridge.md) for supported hooks and
the required Git hook-path migration.

`warden init` alone also works — it auto-detects the language (Go, Rust, JS/TS,
Python) and pre-fills sensible lint/test commands.

Adopting a strict linter on a repo with existing debt, or running warden
alongside Copilot review and automation PRs? See the
[adoption guide](docs/adoption-guide.md) for gating the change (not the history)
and the CI/bot settings that keep automated PRs from stalling.

## Quick start

```bash
cd your-repo
warden init                      # installs pre-commit + pre-push hooks, writes .warden.yaml,
                                 # records an adoption point at HEAD
warden policy explain            # print the resolved effective policy for a hypothetical push
```

`warden init` is safe to run again. On a repository that has already
adopted warden it re-arms the hooks and **keeps the existing adoption
point**, so wiring it into a `make install-hooks` target cannot narrow
your audit range. Moving the point needs `--re-adopt`, which prints the
old and new commits and how many just left `warden doctor`'s range.

It also works in a repository with no commit yet — straight after `git init`.
There is no commit that predates the gate to record, so the adoption point is
the start of history and the first commit is inside the audit, gated at
`git commit` like every later one. `warden init` either does all of its work or
none of it: when it has to refuse — a hook it did not install is in the way —
it refuses before writing the config, the hooks or the adoption point.

**warden needs only Git.** It works from `init` to `verify` with no other tool
installed; a test runs that whole way with the system's own programs. Where the
scanner [nox](https://github.com/nox-hq/nox) is installed, `init` offers a
security scan: in a terminal it asks, otherwise it prints the lines to add. It
never adds the step by itself, because everybody who works on the project would
then need nox. Any other scanner works as `security-scan` too.

**A hook is already there, for example from Git LFS?** `warden init
--keep-existing` keeps it and runs it next to warden; without the flag warden
refuses and changes nothing. `warden hooks disable <hook>` puts the old file
back unchanged. See [next to an existing hook](docs/hook-ecosystem-bridge.md#next-to-an-existing-hook).

From then on `git commit` / `git push` are gated. Warden's own push runs with
`--no-verify` so it never re-triggers the hook and recurses.

## How it works

- **pre-commit** (fast, local): seeds a worktree with what the commit will
  contain, runs the fast step subset (default: `lint`), and re-applies any
  auto-fixes to your working tree. Passes → the commit proceeds.
- **pre-push** (full pipeline): seeds a worktree from the branch tip, runs the
  resolved pipeline (default: `rebase`, then `test`, `lint` and `credentials`
  together; no default step asks an AI),
  pauses at an approval gate when a rule requires it, then fast-forwards your
  local branch to whatever the pipeline produced and writes a hash-chained
  provenance note under `refs/notes/warden` for each validated commit. If the
  branch moved mid-run the fast-forward is aborted, never forced.

The hook permits one branch update at a time, matching the checked-out branch
and the commit Git supplied. Check out each target branch and push it separately;
multi-branch pushes and branch-renaming refspecs are refused. Before signing,
Warden also requires the validation worktree's tracked files and index to match
its commit. A formatter's uncommitted edits cannot become proof for that commit.

**A passing push exits 0 and prints no error.** When the pipeline changed
nothing, Warden stands aside and lets git perform and report the push itself, so
`git push` means exactly what it always did and its exit code answers "did it
land?" on its own.

Warden performs the push itself only when git cannot do it unaided: a step
rewrote the commit (an auto-fix, an amending agent step), the push needs a
policy-decided force (`push.force: lease`), or a PR is to be opened. Git resolves
the refs it will push *before* calling the hook and its push protocol is a
compare-and-swap, so its now-stale attempt would be rejected — Warden pushes,
then fails the hook on purpose to pre-empt it. Only on that path does git print
`error: failed to push some refs`, and Warden tells you first:

```
warden: pushed 9d90f7f3657c to origin/feature; local branch fast-forwarded
warden: git will now print 'error: failed to push some refs' — that's expected, not a failure…
```

### Signed provenance

Every validation note is signed with a per-machine ed25519 key (generated on
first run, kept under your user config dir — the private key never leaves the
machine). The signer's public key is bound into its own signature, so the note
proves not just that the evidence chain is intact but that *a specific key*
produced it. `warden verify` reports the signer; pass `--key` to require one:

```bash
warden key show                    # prints the fingerprint to pin
warden verify --key <fingerprint>  # exit 0 only if signed by a trusted key
```

In CI this turns provenance-skip from "a warden ran here" into "a warden **I
trust** ran here" — pin `key:` in the protected workflow for the bundled
`warden-verify` action. Without an explicit key pin, the action returns
`validated=false` so CI runs its checks. Notes
stay verifiable (chain + signature) without pinning; `--key` just adds the trust
gate.

On GitLab, the same check is a CI/CD component, `templates/verify.yml`. It
installs a cosign-verified warden, fetches the notes into GitLab's shallow
clone, and publishes the verdict as a dotenv artifact. Later jobs use it to skip
checks, or the pipeline fails on it. See [GitLab CI](docs/gitlab-ci.md). It is
not yet listed in the GitLab CI/CD Catalog.

Rather than pass fingerprints on every call, commit a **trusted-signer roster**
to `.warden.yaml` — a bare `warden verify` / `--range` then requires a trusted
signer automatically, and it inherits through `extends:` so an org names its
signers once:

```yaml
# .warden.yaml
trusted_keys:
  - 3a76a2b850d0e957   # add yours with `warden key show`; inspect with `warden key list`
```

To rotate a key without re-gating everything it signed, move it to
`retired_keys` with the last commit it may vouch for. Its notes stay verified
on that commit and its ancestors and are refused on any later one. Deleting a
key outright refuses everything it signed: use that for a key that may be
compromised. See [key rotation](docs/key-rotation.md); commit the field only
once every warden that reads the repository knows it.

```yaml
trusted_keys:
  - 9f04c1d2e3b4a5f6   # the new key
retired_keys:
  - key: 3a76a2b850d0e957
    last_signed: 2c9e1f0a7b3d4e5f6a7b8c9d0e1f2a3b4c5d6e7f   # full commit id
```

### When a note can't be signed

Signing is best-effort: an unwritable config dir, a malformed key file or a
failure inside the signer leaves the note **unsigned** rather than failing a push
that already succeeded. A developer shouldn't be blocked from pushing because a
key directory went read-only.

But an unsigned note isn't a smaller version of a signed one — it proves the
checks ran, not *who* ran them, so `verify --require-signed` rejects it. Warden
now says so at the moment it happens:

```
warden: provenance note written UNSIGNED: no signing key is available on this machine.
        It still proves the checks ran, but not WHO ran them — `warden verify
        --require-signed` will reject it. Set signing.required to fail instead.
```

Where the provenance is load-bearing, refuse instead:

```yaml
signing:
  required: true    # default false — fail the run rather than write an unsigned note
```

The read side has been configurable since `trusted_keys`; this is the write-side
counterpart. A repo whose CI gates on `--require-signed` should not be able to
produce notes that gate will later reject — by then the commit is in history and
whoever could have fixed it has moved on. **Enforcement only at verification time
is enforcement too late.**

### Signing with your SSH key

Warden's own key is generated per machine and means nothing to anyone else: a
`trusted_keys` roster of warden fingerprints has to be hand-maintained, with no
way to check an entry against any identity system.

Sign with your **SSH key** instead — the same one git signs commits with — and
the roster names an identity your forge already publishes and can revoke:

```yaml
signing:
  signer: ssh        # default: local (warden's own per-machine ed25519 key)
  # ssh_key: ~/.ssh/id_ed25519   # optional — defaults to git's user.signingkey
```

With `gpg.format = ssh` already configured, that's the whole change: warden picks
up `user.signingkey` on its own. `warden verify` then reports OpenSSH's own
fingerprint — the string `ssh-keygen -lf` prints and your forge shows beside the
key — so a roster entry can be pasted rather than transcribed:

```
validated dca03be43bf2 (…, chain-intact, signed by trusted SHA256:hjc5hW5BZinMwBxv…)
```

`trusted_keys` accepts either form: an `ssh-ed25519 AAAA…` line or a `SHA256:…`
fingerprint.

**Signatures are namespaced.** Warden signs under `warden-provenance`, so a
provenance signature can never be replayed as a git commit signature, or the
reverse — which matters precisely because it's the same key.

**Existing notes are untouched.** The algorithm is recorded as an empty field for
warden's own scheme, so every note ever written stays byte-identical and still
verifies. An algorithm a given warden doesn't recognise verifies *false* rather
than passing.

### Enforcing provenance across a range

Without warden, `scripts/verify-note.sh <commit> <fingerprint>` checks a note with
`git`, `jq` and `openssl`; [the note format](docs/note-format.md) names every field.

`warden verify` checks one commit (the provenance-*skip* primitive). To **gate**
a whole branch or PR — fail if *any* commit lacks trustworthy provenance — use
`--range`:

```bash
# fail unless every commit origin/main..HEAD is warden-validated
warden verify --range origin/main..HEAD

# escalate: each must be signed, and by a key in the trusted set
warden verify --range origin/main..HEAD --require-signed --key <fp1>,<fp2>

warden verify --range origin/main..HEAD --json   # per-commit verdicts for CI
```

It exits non-zero with a per-commit reason — `missing` (no note),
`broken-chain` (a note that doesn't attest the commit — tampered or
transplanted), `unsigned`, or `untrusted`. Unlike `warden doctor`, which flags
only *missing* notes since adoption, `--range` also fails a tampered or
untrusted note, over an arbitrary `BASE..HEAD`. Merge commits are skipped by
default (`--skip-merges`); their parents are gated individually.

To turn this into a **required check** that blocks un-gated PRs from merging,
use the bundled `warden-gate` action — it runs `verify --range` on the PR head
(gating the merge before a squash rewrites history). See
[CI provenance gate](docs/ci-provenance-gate.md) for the workflow and a
self-hosted pre-receive recipe, and [ADR-0002](docs/adr/0002-provenance-enforcement.md)
for the design.

Each note also carries a small **SBOM**: a SHA-256 digest of every dependency
lockfile committed in the attested commit (`go.sum`, `package-lock.json`,
`Cargo.lock`, …), read from the commit's tree — a lockfile a check generated but
nobody committed is not listed.
Because it's part of the signed, hash-chained record, a validated commit ships a
tamper-evident, signed fingerprint of exactly which dependency sets it had —
shown by `warden why`.

### Commits the forge made (`forge.accept_authored`)

Warden's gate is a **client-side pre-push hook**. A commit the *forge* creates —
a squash merge, a web-UI edit, a Dependabot or nox remediation commit — was
never on a machine where warden could run, so it can carry no note. Under a
**required** gate it can therefore never pass, and a repository ends up either
not merging bot pull requests or reaching for the admin override. A check you
routinely override is not enforcing anything.

Since 0.30.0 warden reports that case as what it is rather than as a bypass:

```
✗ 6c17007b897e — authored by the forge (squash merge, web edit, or a bot),
  signed by its key — no developer machine was in this commit's path
```

That much is unconditional, and the commit still **fails**. Naming a cause is
not permission to ignore it. To let such commits through, opt in:

```yaml
forge:
  accept_authored: true
  # keys: [...]   # defaults to GitHub's published web-flow fingerprints
```

**What makes this safe is the signal it uses.** The obvious one — committer
`GitHub <noreply@github.com>` — is free text that anyone sets with a single
flag, so a gate reading it would enforce nothing. GitHub *signs* the commits it
creates, so warden instead requires a signature **git can verify** against a
pinned **full fingerprint**. The 64-bit key id is never matched on: it travels
inside the signature packet, which is to say it comes from the same place as the
thing being checked.

A developer's `--no-verify` push carries their key or none, so it cannot reach
this path.

Three properties worth knowing before you enable it:

- **Off by default.** It genuinely lowers what the gate asserts, so it has to be
  a decision rather than an upgrade's side effect.
- **Read from the range's BASE ref**, like the trusted-signer roster and for the
  same reason: a pull request that could switch this on in its own head would be
  deciding whether it has to be gated at all.
- **Reported separately.** Accepted commits never merge into the verified count:

  ```
  verified 12 commit(s) in a1b2c3d..e4f5a6b (trusted-signed)
    (2 accepted as forge-authored — the forge signed them; warden ran NO checks on them)
  ```

**GitHub-specific.** A self-hosted GitLab or Gitea may not sign what it creates,
and there is nothing safe to key on when it does not — such a repository should
leave the default in place rather than be handed a setting that quietly means
"trust the committer field".

### Publishing the verdict when CI can't run

The required check above assumes something on the forge can run `warden verify`.
Sometimes nothing can. A private repository past its Actions spending limit does
not *fail* its jobs — it never starts them: every required check reports
`failure` with zero steps executed, and every pull request is blocked
indefinitely regardless of the code. The gate still ran on the developer's
machine and still wrote a signed note. It just had no way to say so.

Setting `status.enabled` lets warden report its own verdict instead:

```yaml
# .warden.yaml
status:
  enabled: true          # default false
  # context: warden/gate # the default — override to publish under another name
```

A run that passed **and** pushed then posts a **commit status** through the `gh`
CLI warden already uses for pull requests. A commit status is not an Actions job:
no minutes, no runner, and no token held by warden.

The context is `warden/gate`, a name warden alone writes — so requiring it is an
explicit branch-protection change, which is the honest shape: the repo is
choosing to accept a locally-produced verdict. Publishing under the Action's own
job name was the first attempt and does not work — GitHub keeps a commit status
and a check run as *separate* entries under a shared name and requires both to
pass, so the green status merely sat beside the Action's red check run.

Off by default, because publishing writes to a surface other people read as CI
and nobody should acquire that behaviour by upgrading. **A failing gate publishes
nothing** — there is no state in which warden reports success for a commit it
did not clear. A forge that refuses the status produces a warning, never a
rollback; by then the push has already happened.

And the status is **a pointer, not the evidence**. Anyone with push access can
post a status saying anything; nobody without the signing key can produce a note
`warden verify` accepts. Treat the status as what unblocks the merge button and
the note as what you would audit. See
[publishing the gate verdict where CI cannot run](docs/status-without-ci.md).

When the note reached the remote but the status did not (the post failed, or a
runner republished the note), `warden status publish --commit <sha> --key <fp>`
posts it without rerunning the gate. It posts only for a trusted, full-scope
note it reads from the remote itself, reads `status:` from the remote default
branch's current tip, never from the commit, and writes nothing to the remote
([ADR 0015](docs/adr/0015-status-publish-for-an-existing-note.md); details in
[status-without-ci.md](docs/status-without-ci.md#posting-the-status-for-an-existing-note)).

### Measuring adoption across a fleet

A gate that is routinely bypassed protects nothing **and** removes the signal
that it ever ran. `doctor` answers that one repo at a time — which is exactly the
granularity at which fleet-wide drift stays invisible. `warden fleet status`
rolls it up:

```bash
warden fleet status --root ~/dev        # scan one level for repos
warden fleet status ~/dev/a ~/dev/b     # or name them
warden fleet status --root ~/dev --json # for a dashboard
```

```
6 repos gated, 31 skipped (11 configured but never adopted)
257 commits since adoption: 73 verified, 141 bypassed (54.9%), 43 reattestable

  ✗  proctor                      61/61 bypassed (100.0%)
  ✗  mcp-go                       36/55 bypassed (65.5%)
  !  armada                       configured but never adopted — run `warden init`
  ✓  statekit                     18 verified
```

Four distinctions do the work here:

- **Bypassed is not the same as `doctor`'s "unverified".** A squash-merge unbinds
  a note while the *content* was gated under the pre-squash commit. Those are
  reported as **reattestable**, not as bypasses — counting them would inflate the
  number that is supposed to trigger an intervention, and an alarmist metric gets
  dismissed as noisy.
- **"Configured but never adopted" is not "not a warden repo".** The first is a
  stalled adoption with a one-command fix and someone who already intended it;
  the second isn't a problem. Merging them buries the actionable one.
- **A gap is only a bypass once warden could have proved otherwise.** Push spans
  arrived in v0.19.0. Beside an older note, an intermediate commit of a gated
  push and a real `--no-verify` are indistinguishable — the information was never
  recorded — so those are reported as **unattributable** and counted as neither.
  On the fleet this README was written against, that was the difference between
  52.6% and 27.0%, and between one repo looking like a systemic failure and it
  being the single repo that actually was.
- **Gated by a key you do not trust is not a bypass either (#485).** When a
  gap's exact tree was gated and the run's note is validly signed, but by a key
  this machine does not trust (not pinned, not on the roster), the content went
  through a gate; warden just cannot say whose. It is reported as
  **unattributable**, naming the commit and the key, and is never offered as a
  reattest source. Trust the key if it is yours, or run the gate on the commit.
  Once the branch tip commits a `trusted_keys` roster, the roster decides
  ([ADR 0014](docs/adr/0014-doctor-judges-signers-under-a-roster.md)): such a
  commit, and any note signed by a key the roster does not name, is
  **untrusted** (unverified, still not a bypass). `doctor --key` pins signers
  instead, and `doctor --require-anchor` refuses to run without either. To
  rotate a key without re-gating its history, retire it with `last_signed`
  ([key rotation](docs/key-rotation.md)).
- **A push whose record fails is not covered by it, and not a bypass either
  (ADR 0014).** A note whose signature does not verify was changed after it was
  signed, or forged; it is **defective**, as `warden verify` has always read
  it. The commits in its push span are counted as **untrusted**: the push
  record claims they were gated, but its proof fails, so nothing shows they
  were.
- **A repository without a trust anchor is named, not failed.** fleet reports
  each repository's `trust_anchor` (`roster` or `none`). It lists the adopted
  ones with none: without a `trusted_keys` roster, their signers are not
  judged at all. That is an opt-out, so it never fails the rollup. But a
  green line from such a repository is not a trust check, and the rollup
  says so.
- **A branch that was never pushed cannot have bypassed a *push* gate.** With no
  remote-tracking ref, nothing ever reached pre-push, which is what writes the
  note. Those commits are reported as **unpushed**, not as bypasses. On the same
  fleet that was another 61 of 74 reported bypasses — a single local-only repo,
  renamed away weeks earlier — taking the rate from 26.6% to 4.7%.

Exits non-zero when any commit was genuinely bypassed, so it composes as a CI or
cron check. A reattestable gap does not fail it — `warden reattest --all` rebinds
those.

### Evidence for the person who signs the opinion

`warden audit` and `warden doctor` answer a developer's question: is this
branch's provenance intact. An auditor asks a different one — over this period,
what changed, which changes went through the control, and what are the
exceptions. `warden evidence` answers *that*, from the same records; deliberately
the same, because two commands that could disagree about what happened would make
both useless.

```bash
# the artifact you hand an auditor
warden evidence --from 2026-01-01 --to 2026-03-31 > q1-change-gate.md

warden evidence --from 2026-01-01 --format json    # for a GRC platform to ingest
warden evidence --from 2026-01-01 --format oscal   # NIST assessment-results
warden evidence --frameworks soc2                  # narrow the control mapping
```

Three formats because the artifact has three readers: `md` for the human who
signs the opinion, `json` (versioned `warden.evidence/v1`) for a platform to
ingest on a schedule, `oscal` for tooling that speaks the NIST interchange
format. Four things make it evidence rather than a report:

- **A population, not a sample.** Every commit in the window appears, in exactly
  one of four classifications — gated and verified, covered by a gated push,
  exception, outside the control — and the total reconciles against `git log`.
  The usual failure of home-grown evidence is a list of the changes that went
  well.
- **Exceptions carrying the *specific* reason** warden could not vouch for that
  commit: `no warden note` (a genuine bypass), `never pushed` (the pre-push gate
  was never reachable), `unattributable` (gated by a warden too old to record a
  push span, or gated only under a key this machine does not trust), a note that does not attest the commit, and the
  `squash-merge binding gap`. From the outside those look identical; they have
  different remedies. A row that offers a remediation is a to-do, a row that does
  not is a finding.
- **A stable digest** over the population and its verdicts, not the timestamps
  around them — so a re-run reproduces it and an edit does not.
- **The command that re-derives the verdicts**, printed in the report. The
  document asserts them; the signed notes in the repository are the proof, and
  `warden verify --range <adoption>..main` checks them without trusting the
  document or whoever produced it.

Every mapped control states what it does **not** evidence next to what it does —
approval, check adequacy, deployment, key custody, anything before adoption.
That is not modesty. Evidence is rejected for claiming too much far more often
than for proving too little.

The report also works on a **fresh clone**: the adoption point `warden init`
records lives in `.git/warden/adoption`, which is per-clone, so when that file is
absent warden derives it from `refs/notes/warden` instead — the parent of the
earliest noted commit, i.e. the point at which the gate demonstrably began
operating. When the earliest noted commit is the first commit of the branch,
that is the start of history, and the first commit is in the population. Same population, same digest, on any checkout, because an artifact
only one laptop can produce is not evidence. See
[using warden as audit evidence](docs/grc-evidence.md) for the control mapping,
the JSON document and the worked caveats.

#### `--approvals`: the other half of CC8.1

warden observes the gate, not the review, so change-management evidence stops at
"these checks ran". `--approvals` reads the other half from the forge — the pull
request each change arrived through, who opened it, and who approved it:

```bash
warden evidence --from 2026-01-01 --to 2026-03-31 --approvals
```

It reports four states, kept deliberately apart: approved by someone other than
the author, self-approved only, merged through a pull request nobody approved,
and not associated with a pull request at all. **A self-approval is reported as a
self-approval** — a record of a review that did not happen — and does not count
as review. A bot approval never counts on its own; an automated approval is not a
second pair of eyes, and a control that accepted one would evidence the opposite
of what it claims.

Opt-in, because it costs one forge call per commit. An unreachable or
unauthenticated forge **refuses the run** before any of it is written, rather
than reporting every change as having arrived with no pull request: "nobody
approved this" is a finding, and warden will not manufacture one out of its own
inability to ask. A lookup that fails for one commit is reported as
*undetermined* for that commit and excluded from the approval population, which
the control text then says out loud.

Expect an uncomfortable number the first time. A single-maintainer repository
shows zero independent approvals, because that is true; the report says so and
points at the compensating-control narrative rather than leaving an auditor to
discover it.

It also reports the branch **rule**, not only the outcomes — because the counts
alone cannot tell a control from a habit. Twelve independent approvals read
identically whether the forge demanded them or nobody happened to skip:

```
**Branch rule (`main`).** 2 approving review(s) required; stale approvals
dismissed on new commits; all review threads must be resolved.
```

`enforce_admins` is never left out. A rule that does not bind administrators is
a *default* somebody may merge past, and a report stating "2 reviews required"
without that caveat would be accurate and still mislead — so it says
`NOT enforced against administrators` in the same breath.

Two limits, both stated in the document rather than left to be discovered.
Reading branch protection needs **admin rights**, so an ordinary token gets a
403 — and that is reported as *not determined*, never as "this branch is
unprotected"; a 404 **is** the forge answering that there is no rule, and that
stays a finding. And forges expose no history of their protection settings, so
the rule shown is the one in force **when the report was produced**, not the one
that applied to each historical change.

### Exporting to the supply-chain ecosystem

`warden attest` projects a note into an in-toto Statement so it can feed sigstore,
GUAC or a policy engine instead of staying a warden-only shape:

```bash
warden attest                      # the full warden predicate (evidence chain + SBOM)
warden attest --predicate vsa      # a SLSA Verification Summary Attestation
warden attest --read-only --key <fingerprint>   # in a checkout you only want to read
```

`--read-only` is for a tool that reads a checkout it does not own. It judges the
notes the clone already holds: nothing is fetched or written, and no program the
checkout's Git configuration names is run. The signature is checked as always.
Trust comes from `--key` and `--retired-key` alone, never from the checkout's
`.warden.yaml`, and `--sign` is not available. Git settings passed in the
environment (`GIT_CONFIG_COUNT`, `GIT_CONFIG_PARAMETERS`) are ignored, on
purpose.

A warden note already says *"a verifier ran a policy against this thing, here's
the result"* — which is exactly what a **VSA** says. SLSA defines VSA at the
artifact layer; warden's is the same statement one layer earlier, about the
commit the artifact is built from. Emitting it in that vocabulary means security
teams and CI vendors don't have to learn a warden-specific predicate to answer
"was this checked, and by whom?".

It reports what warden actually verified, and nothing more:

```json
"verificationResult": "PASSED",
"verifiedLevels": ["WARDEN_SOURCE_GATED", "WARDEN_SOURCE_SIGNED", "WARDEN_SOURCE_TRUSTED"]
```

The subject also names the refs the commit was reachable from when the statement
was made, which is what stops a revision being presented under a ref it was never
on:

```json
"annotations": { "source_refs": [
  "refs/heads/main", "refs/remotes/origin/main", "refs/tags/v0.31.1"
]}
```

Those are refs as *your* repository names them. `refs/heads/main` here is not
proof the commit is on main upstream — a local branch name belongs to whoever
holds the checkout. It narrows what a consumer must consider; it does not settle
it. A commit with no refs on it emits no annotation at all rather than an empty
list, because `[]` would claim warden looked and found none.

Those levels are warden-namespaced **on purpose**. Warden does not produce a SLSA
build level and will never claim one — a consumer looking for `SLSA_BUILD_LEVEL_3`
correctly finds nothing here. They also accumulate: a signature proves the *note*
was signed, never that the *commit* was gated, so `SIGNED` cannot appear without
`GATED`, and an unattested note reports `FAILED` with no levels at all.

**Read `verificationResult`, not `verifiedLevels`.** SLSA v1.2 added a *Source*
Track, and this is the one thing to know before wiring warden into SLSA tooling:
conformant consumers MUST ignore level values they don't recognize, so all three
of warden's are ignored and no SLSA level remains. A strict reader sees this
statement assert **no level at all**. That is deliberate — every source level is
something the *source control system* attests, and warden is a client-side hook,
not the system that owns your branch. `verificationResult` is the field that
survives, and it answers the question worth asking: did warden's gate pass on
this commit?

So this is a VSA-*shaped* statement carrying warden's verdict, not a conformant
Source VSA — warden is not an SCS and does not claim to be one. The reasoning,
including why `warden evidence`'s branch-protection data does *not* close the
gap, is in [ADR 0004](docs/adr/0004-slsa-source-track-and-verified-levels.md).

The VSA is the interop view, not a replacement — it has nowhere to put the
hash-chained evidence entries or the dependency SBOM, which are the parts that
make a warden note verifiable rather than merely assertive. That's why the warden
predicate stays the default.

### Notarizing an Agent Trace record

[Agent Trace](https://github.com/cursor/agent-trace) standardizes how AI
contributions are recorded alongside human ones. Every implementation of it is a
**self-report**: the agent that wrote the code also writes the record saying what
it wrote. Useful — and unfalsifiable. Nothing stops the record being edited
afterwards, and nothing ties it to a moment the code was actually checked.

Warden isn't the authoring tool and doesn't pretend to be. What it can do is
**notarize**: at the moment it gates a commit, hash whatever trace record is
present and bind that digest into the signed, hash-chained provenance note.

```yaml
agent_trace:
  path: .agent-trace.json   # empty (default) disables notarization
  # required: true          # fail the run when the record is missing
```

`warden why` then reports whether the record still matches what was signed:

```
agent trace:   .agent-trace.json (notarized, spec 0.1.0)
agent trace:   .agent-trace.json (CHANGED SINCE — the record no longer matches what was signed, spec 0.1.0)
```

The trace stays the agent's claim. What warden adds is evidence of **when that
claim existed** and that **it hasn't changed since** — so rewriting a
`contributor: ai` range as `human` after the fact is detectable, which it is not
anywhere else.

**A missing record is not an error by default.** A human commit legitimately has
no agent trace, so absence is the normal case; `required: true` is for a repo
where every change is expected to carry one and its absence is itself the finding.

**Warden does not validate the record against the schema** beyond the few fields
that identify it as a trace. Agent Trace is a draft RFC and will move; a warden
that rejected next quarter's revision would fail gates over a spec change — a far
worse failure than notarizing a record it doesn't fully understand. The digest is
what carries the guarantee, and that holds whatever the schema becomes.

## Configuration (`.warden.yaml`)

```yaml
extends: ../.warden.base.yaml   # optional — inherit an org base config; this file overrides it
profile: standard   # optional — permissive|standard|strict (or name@1): built-in defaults and floors that
                    # extends: and rules: cannot lower. Requires warden >= 0.37.0 everywhere; older releases
                    # reject the key or cannot verify profiled notes. See docs/agent-profiles.md for what each level enforces today
agent: claude   # default agent for intent/review/document — applied only under a profile, and only
                # when it names a bundled preset (claude, codex); otherwise inert
commands:
  lint: "golangci-lint run ./..."
  test: "go test -race ./..."
  review: "./scripts/review.sh"   # optional — a command for an agent step (intent/review/document) replaces
                                  # the agent: an ordinary command step, exit 0 passes (ADR 0017). Refused
                                  # under a profile that governs agent steps (standard, strict)
advisory: [review]   # optional — command steps that are shown and never stop the push: a failing exit, a
                     # time-out or a missing program is printed ("review: exit 1, advisory") and the gate goes
                     # on. Never reported as passed; the note records only that it was advisory, never its
                     # output; never satisfies a required step. Refused for credentials, rebase and a step
                     # the profile requires. Blocking is leaving it out. Requires a warden that knows the key
# Without commands.<step>, agent steps (intent/review/document) run the command configured for the
# resolved agent, expanding {prompt}/{step}/{repo}. claude and codex work out of
# the box via bundled presets — you only need agent_commands to override those
# or add another agent. No command (and no preset) → the step passes but is
# reported as "review: skipped, no agent configured", never as a review that ran;
# Warden never guesses an agent's CLI.
agent_commands:
  opencode: "opencode run {prompt}"   # example: any other agent
steps:
  pre_commit: [lint]
  pre_push: [rebase, test, lint, credentials]   # the default. credentials: refuse a push carrying a secret (see below).
                                                # review, intent and document run only when listed here
parallel: true   # default — run independent checks concurrently (see below)
writes: [codegen]   # steps whose tree writes must be KEPT — run as sequential barriers (not isolated/discarded)
commit_scoped: [changelog]   # steps whose verdict reads the commit, not just its tree — never reused by a tree-scoped proof (see below)
tree_safe: [unit]   # opaque steps (scripts, make, npm…) you assert read only the tree — otherwise commit-scoped
symlink_deps: false   # default false = copy node_modules into the worktree (works with Turbopack); true = fast symlink
timeouts: { test: "5m", review: "2m" }   # kill + fail a step that hangs longer than this ("0" = no limit; a malformed value is rejected at load, never silently unlimited)
notify: true     # default — desktop notification after a slow interactive pre-push (a failed/blocked push always notifies)
notify_after: 10s   # default — a *passing* run only notifies once it ran at least this long (fast green gates stay silent); must be a valid Go duration or the config is rejected at load
cache: { test: ["**/*.go", "go.mod", "go.sum"] }   # skip a step when its declared inputs are unchanged
diagnostics: { lint: out/lint.sarif }   # optional — a SARIF 2.1.0 file the check writes; read only when the check FAILS,
                                        # for file:line findings. Requires warden >= 0.38.0 everywhere (see docs/background-feedback.md)
# Monorepo mode — PREVIEW. A step defined under per_workspace: runs per workspace:
# for all of them (select: all), or for the workspaces a change affects
# (select: affected): at pre-commit the staged change, at pre-push the change since
# the nearest ancestor with a trusted full-scope note. Under select: affected the
# signed note records that scope, and verifiers refuse an affected-scope note by
# default. Older wardens reject both keys, and a pinned verifier older than 0.39.0
# refuses every scoped note, so add them only once warden >= 0.39.0 runs on every
# machine and CI runner that reads this config (see docs/monorepo.md).
workspaces:
  discover: [js, go]   # required with the block — ecosystems to read workspaces from (js = npm/yarn/pnpm, incl. Nx implicitDependencies; go = go.work; rust = Cargo workspace)
  select: all          # default — `affected` runs per-workspace steps only for changed workspaces and their dependents, and records that scope in the note
  global: ["tools/build/**"]   # changes here select every workspace (added to the lockfile/tool-config defaults)
  ignore: ["docs/**", ".github/**"]   # changed paths no workspace owns that select nothing
  unowned: full        # default — any other unowned change selects every workspace; `ignore` selects none
  concurrency: 4       # optional — commands run at once across ALL per-workspace steps of a run (0 = default: half the CPUs)
per_workspace:   # a step is defined here OR under commands:, never both (a child config's definition replaces its base's)
  test:
    each: "pnpm test"   # once per selected workspace, in its directory; may use {workspace.path} {workspace.name} (warden quotes them: never quote them yourself)
    ecosystems: [js]    # optional — only workspaces of these ecosystems
  typecheck:
    batch: "turbo run typecheck {workspaces.filter}"   # one call; may use {workspaces.paths} {workspaces.names} {workspaces.filter}
risk: { diff_lines_high: 400, files_touched_high: 15 }
security_scan: { mode: delta }   # default — the security-scan step fails only on findings THIS change introduced (see below)
pr: { enabled: true, comment: true }   # open/update a PR on a passing push, post a gate-result comment
status: { enabled: false }   # default — true publishes the gate verdict as a commit status under `warden/gate`, for repos whose CI cannot run (see below)
forge: { accept_authored: false }   # default — true lets a range gate pass commits the FORGE made
                                   # (squash merge, web edit, bot), when a pinned forge key's signature
                                   # verifies. Reported apart from the verified count (see above)
agent_trace: { path: "" }   # notarize an Agent Trace record; empty disables it
signing: { required: false }   # default — true refuses to write an unsigned note instead of warning
signing: { signer: local, required: false }   # signer: local|ssh; required: true refuses to write an unsigned note — true refuses to write an unsigned note instead of warning
push: { force: lease }   # default — a rebased branch is pushed with --force-with-lease pinned to the remote-tracking ref; `never` refuses instead (see below)
rules:
  - match: { branch: main }
    then: { require_approval: true, auto_fix: { test: 1 } }
  - match: { paths: ["security/**", "auth/**"] }
    then:
      agent: { review: codex }
      steps: { pre_push: { insert_after: lint, add: [security-scan] } }
  - match: { risk: high }
    then: { require_approval: true, agent: { review: claude } }
```

All matching rules stack: per field the most specific wins (ties broken by
declaration order); step `add`/`skip` are unioned. `warden policy explain`
prints the result — the intended mitigation for a rule that misconfigures the
gate — including a `schedule:` line that shows exactly which steps run at once.

### A step without a command

`lint` and `test` run the command you set under `commands:`. **Without one the
step passes and checks nothing.** That is on purpose: a project can start with
warden before it has written every command. The same holds for `intent`, `review`
and `document` without an agent or a command.

A run says so (`lint: skipped, no command configured`), and so do `warden status`
and `warden steps list`:

```
  lint           (built-in; no command, skipped)
```

The [profiles](#compliance-profiles) `standard` and `strict` refuse a
configuration that lacks the command of a step they require. A custom step without
a command or program, `security-scan` included, always stops the gate.

### Compliance profiles

`profile: permissive|standard|strict` names a built-in set of defaults and
floors for repositories where agents commit. The defaults sit under your whole
`extends:` chain; the floors (required steps that no rule may skip, commands for
them, and under strict a network-less container and no agent auto-fix) are
checked against the merged config, so a config that falls short fails to load
and names the field and file. A child cannot name a lower profile than it
inherits. `warden policy explain` shows the profile, its digest and each floor.
The key needs warden 0.37.0 or later on every machine and CI runner that reads
the config or verifies its notes. The `@1`
definitions are frozen since 0.37.0. [Compliance profiles](docs/agent-profiles.md) lists what each level
enforces;
[ADR 0007](docs/adr/0007-agent-compliance-profiles.md) is the design.

**Deprecated: `hooks:`** (#474). A `.warden.yaml` that sets
`hooks: { pre_commit: …, pre_push: … }` still loads, but the key has no
effect: hooks are installed per clone with `warden init --hooks` and
`warden hooks enable|disable`. A command run in such a repository prints a
notice once on stderr (not under `--json`, `axi` or `mcp`). Remove the key;
a later minor release will stop accepting it.

### Parallel steps

By default Warden runs independent steps concurrently, so the gate is as slow as
the slowest step, not the sum of all of them:

```
schedule:  rebase → [test ∥ lint ∥ credentials]
```

A concurrent step that may write — a coding-agent step
(`review`/`document`/`intent`), and every step in container mode — runs in its
**own ephemeral worktree** cloned from the run's worktree, and its writes are
discarded when the batch finishes (only its findings are kept). The other
concurrent steps (`lint`, `test`, your commands) are taken to only read, and
**share** the run's worktree, which saves one dependency copy per step.

A command that does write there anyway (a `lint` that fixes, a code generator,
an install that rewrites a lockfile) races its siblings: what they see depends
on which ran first. warden checks the shared worktree once before and once
after each such batch (#535):

- any change gives a warning every run, naming the steps, the files (or that
  HEAD moved, when a step committed) and the fix; nothing that passed before
  fails because of it (a pre-commit fixer's edits are still handed back as
  before);
- a **tracked** change still in the tree when the push is attested is refused
  as before, and the refusal now names the steps and the files still dirty;
- when a step that shared the worktree failed, the same hint is printed
  beside the failure, since the race may be its cause.

Files `.gitignore` covers are not checked: tests write ignored output all the
time. A writer whose output is ignored is not noticed. The fix is the same in
every case: list the writing step under `writes:`, or set `parallel: false`.

A step is instead a **sequential barrier** — it runs alone, in order, in the
shared worktree with its writes preserved — when its changes must be *kept*:
`rebase` (rewrites history), any step given an `auto_fix` budget (its fixes are
folded back into the tree), or a step you list under `writes:`. So to have a step
persist tracked-file changes — a codegen command, or a `document` agent that must
keep its docs — give it an `auto_fix` budget or add it to `writes:`. Set
`parallel: false` to force the classic one-step-at-a-time pipeline.

On an interactive terminal the pre-push run shows a live TUI: a spinner and a
counting-up timer per step, a tail of each running step's output as it streams,
and the approval gate answered inline. Under `git push` the hook's stdin is
git's ref list, so warden asks the approval question on the controlling
terminal (`/dev/tty`) instead; with no controlling terminal (CI, launchd) it
declines, and an unanswered prompt declines after five minutes. A terminal
answering does not prove a person did: an agent driving a pseudo-terminal can
answer too.

### When a step fails

A failed command step says how it ended, next to the verdict, and where its
complete output is:

```
warden: step linux-test failed (exit 137: what a shell reports for a process killed by SIGKILL, often out of memory; no output for the last 4m1s)
warden: full output of linux-test: .git/warden/step-logs/run_…/linux-test.log
```

- **How it ended:** the signal that killed it, or its exit status. A status a
  shell reserves (126, 127, 128+n) is named for what a shell means by it;
  any other status, such as Docker's 125, is left bare. The silence before the
  end is shown when it lasted a second or more, so a hang reads differently
  from a sudden stop.
- **Its output:** the whole of it, not only what scrolled past, in a file only
  you can read, under the clone's `.git/warden/step-logs/`, for a local run
  only. A passing run leaves nothing behind. warden keeps the newest 20 runs'
  logs, and `warden clean` removes them, unless a gate is running, which it
  then says. A log that cannot be kept is said as a warning; the verdict
  stays what the step decided. Only the path is printed; no log content goes
  into a note, a commit status or a comment.
- **Not redacted.** The log holds whatever the command printed, secrets
  included, and stays readable to every later run under your account. That
  is why a run under `--attest-only`, as CI and shared machines run warden,
  keeps no log: there, the runner keeps its own output.
- **Not followed.** A step can write to `.git/warden`, so before the first
  step runs warden makes the run's directory fresh, refusing a symbolic link
  on the way, and from then on writes only through a handle on that
  directory: renaming or replacing anything under `.git/warden` later changes
  nothing. It never opens an existing file, removes a half-written one, and
  prunes only real directories named like a run.

### Step timings

Every gate run reports how long each step took, and for each parallel batch
how long the whole batch took. The figures are printed after the verdict:

```
warden: step timings (validation 4m10s)
  rebase       1.2s   pass
  test         4m8s   fail
  lint         4ms    pass, cached
  credentials  350ms  pass
  document     -      not run
  batch 2 (parallel: test, lint, credentials): 4m8s
```

A runner that keeps its own records passes `--timings-json PATH`. The run then
writes a `warden.timings/v1` document there, whether it passed or failed, and
the exit code stays the run's own:

```sh
warden run pre-push --attest-only --timings-json timings.json
```

The provenance note carries the same figures under `timings`. They are kept
**outside** the payload the record's signature covers, so verifiers older than
this field still verify the note. They carry their own signature by the same
key instead, and `warden verify --json` reports it as `timings_signed`. An SSH
signer is asked for one signature only, for the record, because a hardware key
or a confirming agent would otherwise prompt twice on every push. Its timings
are then written unsigned, and the run says so. A run that ends in an
infrastructure error still writes its timings, with the outcome `error`.
Timings are metadata and never change whether a commit verifies (ADR 0009).

A step warden stopped because its `timeouts:` budget ran out reads
`timed_out` instead of `fail` (ADR 0019). It is still a failure: the gate
fails and writes no note, exactly as before. A tool's own time limit, such as
go test's ten minutes, is a plain non-zero exit to warden and stays `fail`;
give the tool's guard more room than the step's budget if you want warden's
budget to be the one that fires.

### Fast, required and optional lanes

A repository can give developers seconds of feedback on every commit and
still run its expensive checks, without one weakening the other. Nothing
new is needed for it:

- **Fast lane:** `steps.pre_commit` lists only the quick checks, each with a
  budget in `timeouts:`.
- **Required lane:** `steps.pre_push` decides the push. Its note binds the
  one commit it checked, and `warden verify --key` accepts that commit only.
- **Optional lane:** `advisory:` steps run on every push and are shown, and
  never decide it. They never read as passed, and `verify --requirements`
  and `--min-profile` refuse them as required steps (ADR 0017).
- **Scheduled lane:** a scheduler of yours calls `warden run schedule` (see
  below), or `warden run pre-push --attest-only` for the push's own checks.
  warden has no scheduler.
- **Checks at another time:** `steps.schedule` and `steps.release` list checks
  a push does not run. The push names them as `not run here`, never as passed,
  and moving a check there from `steps.pre_push` is judged like dropping it
  (see below).

[`examples/lanes/run.sh`](examples/lanes/run.sh) builds a throwaway
repository (its own HOME, config directory and key; nothing outside it is
touched) and shows each state a reader of the result can meet:

| State | What the result says |
|---|---|
| fresh pass | the steps pass, the advisory one reads `advisory`; `verify` exit 0 |
| stale (a later commit) | `verify` exit 1, "no warden note" |
| missing (a merge the forge made) | `verify` exit 1, "no warden note: no gate recorded this commit (…, or one the forge made, such as an update-branch merge)"; `--merge-result` attests such a merge before it is made |
| timed out on warden's budget | the gate fails and writes no note; the run says "timed out after 1s", and the timings say `timed_out` (ADR 0019) |
| timed out on the tool's own limit | the gate fails and writes no note; to warden a plain non-zero exit, **told apart only by the tool's text** |
| a known-wrong candidate | the gate fails and writes no note; `verify` exit 1 |
| changed policy (a required step dropped) | the gate passes and plain `verify` accepts it, with "no base policy to compare". `verify --against origin/main` (or `verify --range origin/main..HEAD`) names it: "steps the target policy runs that this note did not: unit" (ADR 0020); `--require-reference-steps` makes that a failure |
| skipped (`review` with no agent) | the run says "review: skipped, no agent configured" and the timings `pass, skipped`, but **without a profile the note lists it like a step that ran**; `warden why` says outcomes are not recorded |

The rows in bold are gaps today, kept visible on purpose. The same scenes
run as `TestGoldenFleet_LanesShowEachStateAsItIsToday`.

### Checks at another time, and their platform

A slow check can leave the push without reading as passed:

```yaml
commands:
  test: "go test ./..."
  e2e-freebsd: "./scripts/e2e.sh"
steps:
  pre_push: [test]
  release: [e2e-freebsd]          # or schedule:
platforms:                        # optional
  e2e-freebsd: freebsd/amd64
```

The push prints `not run here: e2e-freebsd (before a release, counts on
freebsd/amd64)`, and the commit status and agent surfaces say so too.

Your scheduler or release job runs them with `warden run schedule` or `warden
run release`. The result, a failure too, is signed and published to a notes ref
of the machine that ran it, `refs/notes/warden-lane/<os>-<arch>`, so the push's
note is never replaced and no machine's run replaces another platform's. A step
this machine cannot run is named and left to another one, and where nothing is
left the command exits 78.

A release job then asks whether the commit may go out:

```bash
warden verify --release --commit <sha> --key <fingerprint>
```

It exits 0 when every step of `steps.release`, as committed at that commit,
passed on exactly that commit in a run signed by a pinned key. A later failure
takes an earlier pass back, and a remote that cannot be asked is not met.
`--max-age 72h` also requires the runs to be that recent.
Without `--against`, the list of release steps comes from the commit itself, so
a release job should give `--against origin/main`: every step of that branch's
`steps.release` must then have passed too, and a branch that cannot be read is
not met. A release run is built without the build cache.

`platforms:` holds a command step to one `os/arch`, as warden sees it: the
machine, or the container it runs the command in. With container execution,
warden asks the engine for a container of a declared `linux/amd64` or
`linux/arm64`. The note records the platform, signed. A listed step that cannot
run on its platform here is not run and stops the gate, exit 78. An advisory
step cannot have one.

Moving a step out of `steps.pre_push`, or changing its platform, is a policy
change like dropping it: `verify --against origin/main` names it, and
`--require-reference-steps` refuses it.
`verify --against` also covers the release and schedule lists and their platforms
([ADR 0025](docs/adr/0025-check-lanes.md)).

### Tree-scoped proofs

A proof is bound to one commit. When a new commit has exactly the tree of a
proven one, as the merge commit of an up-to-date PR does, a runner can ask
warden to accept the existing proof instead of gating again. This is opt-in,
and only by the caller: flags or your clone's own git config turn it on, and
nothing in `.warden.yaml` can.

```sh
# the gate run records a tree scope beside its proof
warden run pre-push --attest-only --proof-key tree --runner "$RUNNER_ID"
# a later commit with the same tree verifies through it
warden verify --commit "$C" --proof-key tree --branch main --runner "$RUNNER_ID" --key <fingerprint>
```

**For every push of one clone**, name a program that prints what your checks
depend on, in that clone's git config. The managed hook stays as it is:

```sh
# print-runner is yours: rustc -V; git --version; docker image digests …
git config --local warden.runnerCommand "$HOME/bin/print-runner"
```

- Each gate then records a tree scope, and its runner is a digest of what the
  program printed. Warden keeps and shows only the digest, never the text;
  `warden doctor` names the setting and what came of it last. `warden reattest`
  without `--runner` uses it too.
- **Print every tool version that can change a result.** Warden itself sees only the
  programs your commands start: for `bash scripts/test.sh` that is `bash`, not
  what the script calls.
- **Print versions, not paths or variables that git changes for a hook.** There, git
  puts its own folder first in `PATH`, and on macOS Apple's git also sets `SDKROOT`.
  A program that prints them names another runner in a push than in a
  `warden reattest` from your shell, and nothing is carried over.
- **The setting is one absolute path to one program,** without arguments. The
  program must not be inside the repository, in any worktree of the clone, nor may
  any link on the way to it: no change may choose its own runner.
- It runs in a checkout of the commit, made for it alone, and has 10 seconds. It should
  only print: the files there are the commit's, and links among them can lead
  elsewhere.
- The setting is as safe as the clone's `.git/config`. Whoever can write that file,
  a gate's own step included, can also make git itself start programs.
- Warden cannot see what your program reads by itself. Do not name one that takes
  its orders from the repository, such as `make`, `npm run` or `cargo xtask`.
- It runs before and after the checks. If it fails, or prints something else the
  second time, the gate goes on without a tree scope and says why.
- `--proof-key` on the command line wins over the setting.

After a key rotation, pin each retired signer with its bound as well:
`--retired-key <fingerprint>@<full commit id of last_signed>`, repeatable,
from the same trusted source as your `--key` (an operator's pinned
configuration, or the `retired_keys` of the roster at a reviewed base). A
proof that key signed is lent only from its `last_signed` or an ancestor of
it, read hash-verified. Like `--key`, it is never read from the checkout,
and the same applies to `--proof-key equivalent`. `verify --commit`,
`verify --range` and `attest` take `--retired-key` too, as a pin like `--key`
(#503); see [key rotation](docs/key-rotation.md).

The scope binds:

- the tree;
- the resolved policy (steps, commands, the rules the branch and diff match,
  and the whole merged config);
- the warden version;
- the path and SHA-256 of every executable the step commands start;
- the platform;
- the caller's runner identity;
- the operator's configuration outside the tree (scope version 2): git config
  at the system, global and command scopes, which changes the bytes a step's
  worktree is checked out with, and the `WARDEN_*` overrides in the
  environment. Only a digest is kept.

It carries its own signature, made by the record's key over a digest of the
record. The scope sits outside the record's signed payload, so an older warden
reads the note as an ordinary proof of its own commit and never reuses it.

Verify reuses a proof only when all of these hold:

- it attests its own commit;
- its signature verifies and its key is pinned with `--key` (a fork's run never
  qualifies);
- it is a local, full-scope run, not a re-attestation;
- the scope's signature verifies;
- the trees are identical;
- the fingerprint equals the one warden computes for the new commit on this
  machine, for the branch named;
- no step is commit-scoped.

The output then names the commit the proof was made for (`proven_commit` in
`--json`). A refused proof is listed with every reason it was refused.

Several commits can share a tree, and verify lends the first one that
qualifies. A caller that rules that proof out for a reason warden cannot see,
such as a note that never reached the remote, passes `--exclude P[,P…]` and
asks again: the excluded commits are listed as `excluded by the caller`, and
the next candidate gets its turn. Excluding only narrows reuse. The same
flag serves `--proof-key equivalent`. Each excluded commit is read
hash-verified and must name a commit, or the verify fails. With
`--note-object` the only candidate is the commit the pinned note attests:
excluding it lends nothing, and never falls through to another note.

#### Re-attesting a squash by re-running its commit-scoped steps

A squash merge reproduces the PR head's tree under a new commit, so its
tree-scoped verdicts carry over, but a commit-scoped step (a commit-message
lint, `credentials`, a delta scan, an agent review) judged the head, not the
squash. `warden reattest --runner ID` re-runs exactly those steps against the
squash commit, measured from the squash's trusted base, and writes a note only
if they all pass (ADR 0013):

```sh
# the PR head was gated with --proof-key tree --runner "$RUNNER_ID"
warden reattest --commit "$C" --runner "$RUNNER_ID" --push
```

It writes nothing, and names every reason, when:

- the head's run has no tree scope, or one whose fingerprint differs from this
  machine's (the scanner version, the operator configuration, the runner);
- the squash's own change requires a step the head's run never checked (a rule
  matched by files from an earlier push, say);
- a re-run step fails, or this machine has no signing key.

Verify accepts such a note only if its own signer is trusted (pinned with
`--key`, or on the roster committed at the default branch; carried trust does
not apply), and only after recomputing what the commit requires, its trusted
base and the source note. Under `--proof-key tree`, the fingerprint verify
computes for the commit on the caller's machine, with its `--runner`, must
also equal the note's recheck scope. An older warden refuses it. Without `--runner`,
`reattest` no longer writes the partial re-attestation of earlier releases; it
refuses, and the gate on the commit is the fix.

To find a refusal before the merge, when its cause can still be fixed, ask
with the head:

```sh
warden reattest --check --source "$HEAD" --runner "$RUNNER_ID" \
  --tree "$(git rev-parse "$TEST_MERGE^{tree}")"
```

It writes nothing: no note, no worktree in the clone, no push, and it fetches
no notes. It picks and judges the note as `reattest` does, with the head
standing in for the merge commit: the note may be that of another commit with
the same tree, which it then names. It answers whether that note may be
carried, whether the merge would have the head's tree, and which steps would
run again (`--json` for scripts). Without `--tree` the tree is not checked.

| Exit | Meaning |
|---|---|
| 0 | nothing stands in the way |
| 1 | `reattest` would refuse; the first obstacle is named |
| 2 | usage, including an empty `--source`, `--tree` or `--runner` |
| 3 | could not tell: the check could not be set up, the remote or the runner program could not be asked, or this clone lacks something (notes, a commit or tree id, history, a partial clone's files); what is missing is named |

A 1 is a refusal `reattest` would give on facts that were read. It wins over
something that could not be read.

It cannot say how the re-run steps will end on the merge commit, and
it holds only while the default branch does not move.

A step is commit-scoped when its verdict reads the commit and not only its
tree. Detection **fails closed**: every shell step is handed `WARDEN_BRANCH`
and `WARDEN_CHANGED_FILES`, so a step warden cannot see into counts as
commit-scoped. That covers:

- `rebase` and `credentials`;
- agent steps;
- a `delta` security scan;
- any step listed under `commit_scoped:`;
- any command that names those variables;
- any command that runs a git subcommand that may read history, such as
  `git log`, `git -C dir describe` or an alias. `git diff` and `git status`
  are fine;
- unless listed under `tree_safe:`, any command that runs something opaque: a
  script path, `make`, `just`, an `npm`/`pnpm`/`yarn` script, a shell or
  interpreter, `go run`, a command word that is not a literal name (`$GIT`,
  `$(…)`), or a custom step binary.

Test and build runners (`go test`, `cargo test` with its `build.rs`,
`pytest`, `uv run`, `bundle exec`, …) run code from the tree, and warden
trusts that code to depend only on the tree. A test or build that reads git
history or `WARDEN_*` must be listed under `commit_scoped:`.

`tree_safe:` is your assertion that such a step reads only the tree. It never
overrides `commit_scoped:` or anything warden sees the command read. A gate
with a commit-scoped step yields no reusable proof, and the run says so.

Verify reads these declarations from **trusted bases**, not only from the
commit (#440). Each commit at stake (the one verified, and the one whose proof
it would use) has a base: where its history meets the default branch's
first-parent line (or a range gate's own base), or, for a commit on that line,
its parent. The default branch is `origin/HEAD`, `main` or `master`, never the
branch under test; name another with `git remote set-head origin <branch>`. A
range gate is only as trustworthy as its base, so rely on it for a protected
branch, not a feature-branch push.
A step is tree-safe only if every base declares it too, for the same command.
The bases' `commit_scoped:` entries count as well as the commit's. A change
that adds `tree_safe:` therefore gets no reuse until the declaration is on the
default branch, even after a rebase-merge. A base whose config cannot be read
allows no reuse. A declaration covers the step's command, not the script's
contents: an edit to a declared script keeps reuse, so keep those reviewed.

`--runner` is required on both sides. It is the only thing that covers what
the tool probe cannot see: tools started by tools, variables like `GOFLAGS`,
and toolchains fetched at run time. A runner such as Kiln should derive it
from a hash of its box config, toolchain pins and relevant environment.
Reuse also trusts the pinned key completely: never sign a run of untrusted
code, such as a fork PR, with a key you pin. See ADR 0010.

A caller that lends a proof it has read can pin it: `--note-object <oid>`
(with `--proof-key tree` or `equivalent`) judges exactly that note object,
read from the object store, and never what `refs/notes/warden` names, so a
note rewritten during the verify cannot be judged in its place. The object
must attest another commit with the same tree; the commit's own note does not
answer, although a signature on it that does not verify still refuses. The
result names it as `proven_note`: the object judged, not one any ref or
remote holds. A consumer must also check `proven_commit`, and that the object
is the one it expects to lend. See ADR 0010, item 8.

Unpinned, a lent proof also names its note in `proven_note` (#442): the blob
`refs/notes/warden` held for `proven_commit` when warden read it, read once
and hash-verified (`proven_note_hash_verified`), so a caller can compare the
id the verify judged with the one it expects instead of inferring it from a
second read of the ref. The human output says where it was read from.

Two more inputs come from refs that warden reads as the repository has them
and cannot verify (#460): the **trusted anchor**, the reviewed commit reuse
declarations are judged against (`<remote>/HEAD`, else `/main`, else
`/master`), and the **push base**, the commit the push diff is measured from
(`<remote>/<branch>`, else `<remote>/<pr base>`, else the default branch).
Whoever can write the clone can move those refs to commits whose objects all
verify, such as an older main that still declared a step `tree_safe`. A
caller that knows the forge's answer pins them: `--trusted-anchor <commit>`
(tree or equivalent) and `--push-base <commit>` (tree; it must be an ancestor
of the commit). Each must be a full object id, read hash-verified. `--json`
reports both as `trusted_anchor` and `push_base`, each with its `commit` and
`source`: `caller` when pinned, otherwise the ref read (`ref
refs/remotes/origin/main`), or `empty tree` for the gate's no-base case.

### Merge-result proofs

When the base branch moves after a pull request was gated, the forge's "update
branch" makes a merge commit M with parents `[head, base]`, and no note covers
it. `--merge-result` lets the operator prove that merge ahead of time, on the
gate they already trust, so a verifier need not run the checks again
(ADR 0012).

```sh
# on the PR branch, after the base moved: gate M' = merge(HEAD, origin/main)
warden run pre-push --merge-result origin/main
# after `gh pr update-branch`, the forge's merge verifies through M'
warden verify --commit "$M" --proof-key equivalent --key <fingerprint>
```

The run builds M′ exactly as update-branch would (parents `[HEAD, base]`, the
tree of git's merge), gates it in its own worktree as an attest-only run, and
publishes its note and the commit, as `refs/warden/merge/<M′>`. Nothing else
moves: HEAD is not gated or pushed again. When HEAD already contains the base
there is nothing to do; when the merge conflicts nothing is attested. A
verifier fetches `refs/warden/merge/*` with the notes. The base must be on the
gate's own remote, where the proof is published. M′'s worktree exposes no
installed dependencies from your checkout (they were installed for HEAD, and
M′ carries the base's lockfiles), so **a merge-result run must install its own
dependencies**: a JavaScript repo whose `test` relies on your `node_modules`
fails the M′ gate, closed rather than open (nothing is attested, and the
verifier runs the gate itself). Install in the step (`npm ci && vitest run`).
A base that cannot be fetched exits 75, a detached HEAD 78, and a base on
another remote 2.

`--proof-key equivalent` accepts M′'s record for M only when the record is a
local, full-scope run signed by a pinned `--key` with no dependency drift, M
and M′ have the same tree and the same ordered two parents, the base parent is
on the remote default branch's first-parent line, and no step that ran is
commit-scoped in M's configuration or the base's. There is no fingerprint and
no runner identity: only commit metadata differs, which a step reads only when
it stamps or lints the commit itself. A command that visibly runs git on
anything but the worktree is refused on its own: `git rev-parse HEAD` and
`git log -1`, and also history reads such as `git log origin/main..HEAD`,
which warden cannot tell apart from them. One that hides it in
a script or a make target must be listed under `commit_scoped:`, or its verdict
on M′ is lent to M. `--exclude` rules out candidates the caller rejects.

### Step cache

Declare a step's input globs under `cache:` and warden skips it when every
matched file is byte-identical to the step's last passing run — so an unchanged
`test` doesn't re-run on a docs-only push. The cache lives in `.git` (per-clone,
never committed); the key also covers the step's command, so changing what the
step runs busts it. Only non-mutating steps are cacheable, and correctness rests
on declaring *all* of a step's inputs (same contract as bazel/turbo). A step's
first cache line appears as `test (cached — inputs unchanged)`. Under the
`strict` profile a pre-push always executes the profile's required steps, since
its verifier does not count a cached one.

### Predictive staged cache

For deterministic, read-only container checks, opt in explicitly:

```yaml
predictive_cache: [lint, test]
execution: { image: team-checks:local, runtime: auto, network: none }
steps: { pre_commit: [lint, test] }
```

Run `warden watch --staged` in another terminal, or `warden watch --staged --once`
for one evaluation. The watcher checks staged contents in disposable worktrees.
Pre-commit reuses recent signed results only when the full staged tree, base HEAD,
command, configuration, context and inspected container identity match. Results
expire after 10 minutes; a miss runs the check normally. Reuse is reported as
cached evidence. Pre-push runs fresh checks, and predictions publish no commit
notes. See [predictive staged checks](docs/predictive-cache.md) for exclusions
and invalidation details.
Editors can read what the watcher observed with `warden feedback status`; see
[background feedback](docs/background-feedback.md). A check can declare the SARIF
file its command writes (`diagnostics: { lint: out/lint.sarif }`); when the
check fails, its results become `file:line` findings beside the command's output.
The exit status stays the only verdict.

## Commands

| Command | Description |
|---|---|
| `warden init [--hooks=pre-commit,pre-push] [--keep-existing]` | initialize, install hooks, record adoption point |
| `warden hooks enable\|disable <hook>` | install or remove one hook's shim in this clone; never writes `.warden.yaml`, the repository's shared policy (#445) |
| `warden hooks repin [vX.Y.Z]` | re-pin the armed hook shims to the running release, or to the release named; only a release (`vMAJOR.MINOR.PATCH`) is ever pinned. A run re-pins on its own only to a newer release and says so; otherwise it names the drift and this command (#468). `init` and `hooks enable` take `--pin vX.Y.Z` |
| `warden run <pre-commit\|pre-push>` | run the gate (invoked by the hook shims) |
| `warden policy explain [--hook h] [--branch b] [--paths glob,...] [--chart]` | print resolved policy (or an XState statechart) |
| `warden steps list` | list built-in + custom steps by hook |
| `warden workspaces [--affected [--base rev]] [--json]` | **preview:** list the monorepo's workspaces committed at HEAD (pnpm, npm, yarn, Nx, `go.work`, Cargo), or the ones a change since the merge-base with `--base` affects, each with its reason; read-only ([monorepo mode](docs/monorepo.md)) |
| `warden import [--write]` | generate `.warden.yaml` from an existing Makefile / package.json / pre-commit / prek / Lefthook / Husky / CI |
| `warden report [--days N] [--hook H] [--json]` | where the time of this clone's gate runs goes: per step, waiting, repeated runs and failures, from the [local run history](#where-the-time-goes) |
| `warden status` | show gate state: armed hooks, adoption point, resolved steps |
| `warden version [--json]` | the version, and whether a [newer release](#a-newer-release) is out |
| `warden doctor [--branch b] [--ci]` | audit which commits since adoption carry a validation note (`--ci`: exit 3 on drift, so CI can tell drift from a doctor that could not run) |
| `warden fleet status [--root d] [PATH...]` | gate coverage and **bypass rate** across many repos |
| `warden audit [--branch b] [--format text\|json\|md]` | export a commit-provenance report (compliance) |
| `warden evidence [--from D] [--to D] [--format md\|json\|oscal] [--frameworks soc2,iso27001] [--approvals]` | the same records as audit evidence: period-scoped population, exceptions with reasons, control mapping with its limits; `--approvals` adds the forge's review record |
| `warden verify [--commit c] [--key fp] [--quiet\|--json]` | exit 0 if a commit is warden-validated — the CI provenance-skip primitive; `--json` adds the monorepo scope and the workspaces checked on that tree |
| `warden verify --range base..head [--require-signed] [--key fp] [--json]` | gate a whole range — exit non-zero if any commit lacks trusted provenance |
| `warden attest [--commit c] [--predicate warden\|vsa] [--sign] [--read-only]` | export a commit's provenance as an in-toto statement (sigstore/GUAC interop); `vsa` emits a SLSA Verification Summary Attestation, `--sign` a signed DSSE envelope |
| `warden reattest [--commit c] [--push] [--runner ID]` | re-attest a squash-merge commit from the tree-identical validated commit; with `--runner`, re-run the source run's commit-scoped steps on it (ADR 0013) |
| `warden reattest --all [--branch b] [--push] [--dry-run]` | sweep a branch: re-attest every recoverable squash-merge gap since adoption (`--dry-run` writes nothing) |
| `warden key show\|list` | print this machine's provenance signing key + fingerprint, or the repo's trusted-signer roster |
| `warden trust add\|list\|remove [path]` | allow the agent surfaces to run **this** repo's commands (per-repo `run_trigger` opt-in) |
| `warden why [commit]` | explain what the gate did for a commit — matched rules, steps, signer — from its note |
| `warden recipes [name]` | list / print paste-able check recipes (gitleaks, semgrep, trivy, coverage-delta, …) |
| `warden watch [--once]` | re-run the fast checks on save — a continuous dev feedback loop; under container execution it checks a working-tree snapshot in a disposable container worktree and writes the feedback document |
| `warden watch --staged [--once]` | warm opted-in staged container checks for local pre-commit reuse |
| `warden feedback status [--format json\|sarif\|problems]` | what the watcher last observed for this worktree, with freshness computed now; `problems` feeds editor problem matchers, `sarif` exports SARIF 2.1.0 ([background feedback](docs/background-feedback.md)) |
| `warden attach` | watch a running gate live from another terminal (Unix socket) |
| `warden ci plan --policy jobs.json --key fingerprint [--json]` | plan named CI jobs against protected execution contracts, with run/skip reasons and verification timing ([job contracts](docs/ci-job-contracts.md)) |
| `warden ci [--branch b] [--wait]` | report (or poll) CI status for the branch's PR |
| `warden axi <verb>` | flags-only agent surface, TOON output (`verify`, `verify-range`, `doctor`, `audit`, `status`, `feedback`, `policy-explain`, `steps`, `run-trigger`) |
| `warden mcp serve` | MCP server over stdio |

### Agent surfaces

Both agent surfaces — `warden mcp serve` (MCP over stdio) and `warden axi <verb>`
(flags-only, TOON output) — expose the same operation set. The provenance reads
are the point: an agent can ask **"is this commit actually gated?"** and get a
structured answer, rather than having to run the gate to find out.

| MCP tool | axi verb | Answers |
|---|---|---|
| `verify` | `verify` | Does this commit carry signed, chain-intact provenance bound to it? |
| `verify_range` | `verify-range` | Is *every* commit in `base..head` gated? (the PR-check shape) |
| `doctor` | `doctor` | Which commits since adoption have no note — where was the gate bypassed? |
| `audit` | `audit` | Full per-commit provenance export, for compliance |
| `status` | `status` | Are the hooks actually armed? What would run? Which key signs here? |
| `feedback_status` | `feedback` | What did the background staged watcher last observe, and does it still describe the worktree? (advisory, never provenance) |
| `policy_explain` | `policy-explain` | What policy resolves for a hypothetical push? |
| `steps_list` | `steps` | Which steps exist per hook? |
| `run_trigger` | `run-trigger` | Run the pipeline (**gated on trust** — see below) |
| `run_status` | — | Poll a run started by `run_trigger`: finished steps, then the verdict |

Everything except `run_trigger` is a pure read, marked `readOnlyHint` on MCP, and
needs no trust opt-in. The two gate verbs put their verdict in the **exit status**
as well as the payload, so they compose in a shell:

```bash
warden axi verify && echo "already validated — CI can skip the checks"
warden axi verify-range --base origin/main --require-signed
```

A failed run reports `blocker` and `retryable` alongside its findings, so an agent
can tell "your change is wrong" (don't retry) from "another process held the
linter's lock" (retry later) without parsing prose.

#### Runs are asynchronous over MCP

A full pipeline routinely takes minutes, so `run_trigger` **returns immediately**
with a `run_id` and `phase: running`. Poll `run_status(run_id)` for the steps that
have finished and, once it ends, the verdict:

```jsonc
// run_trigger → returns in milliseconds
{ "run_id": "run-1", "phase": "running", "steps": [] }

// run_status → while it works
{ "run_id": "run-1", "phase": "running", "steps": [ { "step": "lint", "status": "pass", "outcome": "executed" } ] }

// run_status → when it ends
{ "run_id": "run-1", "phase": "complete", "summary": { "outcome": "passed", … } }
```

`phase: complete` means the run **finished**, not that the gate **passed** — read
`summary.outcome` for the verdict. A run that could not be carried out at all
reports `errored` instead, which is a different thing from a rejected change and
must not be treated as one.

Each step's `outcome` says whether it did its work: `executed`, `cached` (an
identical earlier pass was reused) or `skipped` (an agent step with no agent
configured, a shell step with no command, a rebase with nothing to rebase onto),
with `outcome_reason` saying why. It is not a verdict — `status` is —
but a `pass` that was `skipped` examined nothing. For an agent step, `executed`
means warden invoked the agent, whether the call succeeded or failed; `status`
tells the two apart. A `pass` means the agent exited 0, not that it approved
anything: the text surfaces say "ran, no verdict read" for it. warden starts an
agent that fails up to three times; a pass after a failure warns with the exit
codes and leaves a `<step>.failed-attempt` entry each in the note. The final summary's
`step_outcomes` (and `step_outcomes` in `warden axi run-trigger`) lists the steps
that passed without executing.

Steps appear as they finish, so an agent can start fixing a lint failure while the
test step is still running. Run ids are per-process and don't survive a server
restart. `warden axi run-trigger` stays **synchronous** — a one-shot CLI
invocation should block until it has an answer.

### `run_trigger` trust

The `axi` and `mcp` surfaces are non-interactive: there is no human at a
prompt, so they never approve a gate. A run that needs approval ends
`needs_approval` and a person approves it with `git push` from a terminal (see
[agent profiles](docs/agent-profiles.md#approval-on-the-agent-surfaces-runtime)). That is fine for the read-only
operations above, but
`run_trigger` (and `warden axi run-trigger`) **executes the repository's
`.warden.yaml` `commands` as shell**. Pointing an MCP-enabled agent at an
untrusted cloned repo and letting it call `run_trigger` would therefore be
arbitrary code execution from that repo's config, with the human-approval step a
normal interactive `warden run` keeps.

So `run_trigger` **refuses by default** on these surfaces and runs only when the
operator has explicitly trusted the repo. Grant it **per repository**:

```bash
cd your-repo
warden trust add        # this repo only
warden trust list       # what have I granted?
warden trust remove     # revoke
```

The allowlist lives beside your signing key under the per-user config dir (never
in the repo — a repository must not be able to declare itself trusted), is
`0600`, and is plain text you can read and audit.

Two narrower grants also work:

- **`--trust`** on `warden axi run-trigger`, scoped to that single invocation.
- **`WARDEN_MCP_ALLOW_RUN=1`**, which trusts **every** repo the process is
  pointed at. Prefer `warden trust add`; reach for the env var only where there
  is no persistent config dir to hold an allowlist — a container or a CI job,
  where the whole workspace is disposable anyway.

> **Changed in v0.21.0.** The env var was previously the only opt-in, and it
> authorized a *process*, not a repository. An MCP server is long-lived while an
> agent moves between checkouts, so one grant silently covered every repo the
> server was later pointed at — including one cloned minutes afterwards. The
> per-repo grant names its subject, the same fix git made with `safe.directory`.

Grant trust only for repositories whose `.warden.yaml` you have reviewed. The
normal interactive `warden` flow is unaffected — it still prompts a human.

Trust decides whether an agent may run the gate, not whether it may approve
it. Under a `standard` or `strict`
[compliance profile](docs/agent-profiles.md) these surfaces do not approve:
a run that needs approval ends `needs_approval`, pushes nothing, writes no note,
and tells the agent that a person must approve it by running `git push` from an
interactive terminal.

## Custom steps

Two ways, easy first.

### 1. A command (no code)

Give a step a name and a command. Any step name with a `commands.<name>` entry
runs that command in the worktree; a non-zero exit fails the gate. This is the
common case — a custom check is just a command you already run.

```yaml
commands:
  security-scan: "nox scan . -severity-threshold high"
steps:
  pre_push: [rebase, lint, security-scan, test]
```

### The `security-scan` step

`security-scan` is the one command step Warden interprets rather than just runs.
When its command is a [nox](https://github.com/nox-hq/nox) scan, Warden reads the
scan's `findings.json` and gates on **what your change introduced**, not on the
tree's total state:

```yaml
security_scan:
  mode: delta          # default. total = fail on any unwaived finding, whoever added it
  base: ""             # default: merge-base with the branch's upstream (falls back to origin/HEAD)
  version_check: true  # default: refuse to scan when the local scanner isn't the version CI pins
  pin_file: ""         # default: search .github/workflows/*.yml for the pin
```

**Why delta is the default.** Gating on the tree's absolute state means an
unrelated one-line change inherits the repo's entire historical backlog as a
precondition. Measured across a fleet rollout, five repos had a finished,
unrelated config commit blocked by 7 / 16 / 21 / 44 / 71 pre-existing findings —
and the gate was red in 5 of 7 repos sampled while commits kept landing, i.e. it
was being routed around with `--no-verify`. A gate that is routinely bypassed
protects nothing *and* removes the signal that it ever ran. Delta gating keeps
the property that matters (you cannot add a vulnerability) and drops the wall:
pre-existing findings are reported as a counted warning. Set `mode: total` in a
repo that has genuinely reached zero and wants to stay there.

**Scanner version drift.** Scanners renumber their rule IDs between releases, so
the same hit gets a different fingerprint — and every entry in the committed
baseline stops matching at once. One repo pinned `NOX_VERSION: 1.3.0` in CI while
developers ran 1.15.0: none of its **729** baseline entries matched anything CI
scanned, CI reported 240 phantom criticals, and every release failed for a month
before anyone noticed (the job only ran on tags). Warden now refuses to scan when
the scanner on `PATH` is not the version the repo's workflows pin, naming both
versions and the file that pins them, so the mismatch surfaces at pre-push where
it is cheap. The pin is read from the workflow rather than restated in
`.warden.yaml` — a second copy is a second thing to forget. Warden also reports a
baseline that matches **zero** current findings as drift rather than as hundreds
of new criticals. **Rule of thumb: bump the pin and regenerate the baseline in
the same commit.**

Anything Warden cannot interpret — `make audit`, `npm audit`, a nox command that
directs its own `-output`/`-format` — keeps the plain behavior: run it, fail on a
non-zero exit. The same is true whenever the report cannot be read or the base
commit cannot be scanned: the step degrades toward failing, never toward passing.

### 2. A subprocess step (structured findings)

When a step needs to return per-file findings, request approval, or react to
earlier steps' findings, write a small program that speaks the JSON wire
protocol over stdin/stdout using the `stepsdk` package:

```go
package main

import "go.klarlabs.de/warden/stepsdk"

func main() {
	stepsdk.Run(func(in stepsdk.Input) stepsdk.Output {
		// inspect in.RepoPath (the worktree), in.DiffSummary, in.PriorFindings...
		return stepsdk.Pass()
	})
}
```

Build it as `warden-step-<name>` on `PATH` and reference `<name>` in the step
list. Either way, custom steps run as isolated subprocesses — no repo-authored
code is loaded into the daemon.

#### Findings that can be acted on

A finding needs only `Severity` and `Message`. But your step usually knows more
than that — which rule fired, what breaks if it's ignored, and the command that
fixes it — and whoever reads the finding otherwise has to rediscover all three:

```go
return stepsdk.Fail(stepsdk.Finding{
	Severity: "high",
	Message:  "unused import",
	File:     "main.go",
	Line:     7,
	Rule:     "ST1003",                                    // what you search, waive, or baseline by
	Why:      "an unused import fails the build on CI",    // the justification severity alone doesn't carry
	Fix:      &stepsdk.Fix{Command: "goimports -w main.go"},
})
```

That turns a failed gate into **run → read → fix → re-run** instead of
**run → guess → re-run**, which is the difference between an agent that can
close the loop and one that can't. Humans get the same lines under the finding:

```
  [high] main.go:7 unused import
         rule: ST1003
         why: an unused import fails the build on CI
         fix: goimports -w main.go
```

`Fix` also takes a `Patch` (a unified diff), preferred when you know the change
exactly since it can be reviewed before it's applied. **Both are advisory** —
warden never applies a fix on the strength of a finding. Folding changes into the
tree is a policy decision the repo makes with an `auto_fix` budget, so attaching a
patch can't escalate your step into a tree write.

All four fields are optional and omitted from the wire when unset, so steps
written before they existed keep working unchanged.

### Pinning the scanner when the pin lives elsewhere

The `security-scan` step refuses to run when the scanner on your PATH differs
from the version CI pins — a scanner that renumbers rule IDs between releases
invalidates every baseline fingerprint at once, so the whole triaged corpus
reads as net-new.

It finds the pin by reading the workflow that already declares it. If your fleet
pins the scanner **once**, centrally, in a shared reusable workflow, point at it
across the repository boundary:

```yaml
security_scan:
  pin_file: my-org/.github/.github/workflows/go-ci.yml@main
```

This names *where* the pin lives, never what it is — there is still exactly one
copy of the version number, in the workflow that already defines it. Both shapes
are understood: a scalar (`NOX_VERSION: "1.16.1"` in `env:` or `with:`) and a
reusable workflow's own input **default**, which is how the defining repo states
it.

Resolution is cached for an hour and bounded by a short timeout, and **any**
failure — offline, moved, renamed, no pin in the file — degrades to "no pin
found" rather than blocking a push. `warden status` reports when the check is
inert, so a silent check is never mistaken for a passing one.

### What the `rebase` step checks

**It never rebases, and warden never pushes a commit you did not push (#462).**
The step checks the branch you pushed against its integration base, in memory
(`git merge-tree`), and changes nothing:

- a branch that already contains its base, or is behind it but merges cleanly,
  passes, and the commit that is checked, attested and pushed is your own;
- a branch that conflicts with its base is refused, naming the conflicting
  files and the commands that bring it up to date: `git fetch origin` and
  `git merge origin/main`, or, if you want to rewrite it yourself,
  `git rebase origin/main` and `git push --force-with-lease`.

The step keeps the name `rebase` so existing configurations load unchanged.
Older wardens rebased the branch here and published the rebased commit in
place of yours, which rewrote reviewed history and dropped merge commits.

It checks against the branch's **integration base** — the ref it is meant to
merge into — resolved in order:

1. `pr.base` when the repo configures one (`origin/<base>`),
2. otherwise the remote's default head (`origin/HEAD` → e.g. `origin/main`),
3. otherwise an explicitly-set `@{upstream}`, but only when it points somewhere
   other than this branch's own remote ref.

It deliberately never uses `origin/<this-branch>`. After a local rebase onto an
updated `main`, `origin/<branch>` still holds the commit you just replaced, so
checking against it would report main's own changes as conflicts and refuse a
push that was never wrong.

When no integration base exists (a brand-new branch, or a repo whose only branch
is the one being pushed) the step passes and says so, rather than failing.

### Tools that refuse to run concurrently

Some checkers guard a shared resource with a mutex and refuse to start while
another copy of themselves is running, as `golangci-lint` does ("parallel
golangci-lint is running"). That refusal is **not a verdict on your tree**: the
check never ran. It is also easy to trigger by accident — run the linter in one
terminal, commit from another.

Warden waits it out rather than reporting a lint error that doesn't exist. On a
recognized contention message the step retries (up to a minute), saying so once:

```
warden: another process holds lint's lock, waiting…
```

If the lock is still held when that budget runs out, the gate still fails —
"I could not check" is not "the tree is clean" — but it says which, and exits
`75` instead of `1` (see [Exit codes](#exit-codes)):

```
warden: step lint could not run: another process holds its lock
```

Only golangci-lint's refusal is retried, so a genuine failure fails immediately
and keeps the tool's own output. A tool that waits for a lock by itself and then
runs, as `cargo` does ("Blocking waiting for file lock"), is judged by what it
finds.

**To stop it recurring with golangci-lint**, add `--allow-parallel-runners` to
your lint command. That lock exists to keep concurrent runs from corrupting a
*shared* cache, and warden already points every run at its own
`GOLANGCI_LINT_CACHE` — so the thing the lock protects is already protected, and
two repos need never queue behind each other again:

```yaml
commands:
  lint: "golangci-lint run --allow-parallel-runners ./..."
```

Warden says so in the failure message when it sees you haven't.

### Waiting for a queue before the gate's steps (`pre_push_prefix`)

On a machine where several repositories push at once, every pre-push gate
starts its heavy steps together. If you already have a program that runs its
arguments as a command once a slot is free (a semaphore, a load gate, a job
queue), warden can put the pre-push gate's steps behind it. warden knows
nothing about the program; leave the setting out and nothing changes.

It is **your** setting, never the repository's. Put it in `config.yaml` in
warden's user config directory, beside the signing key (on macOS
`~/Library/Application Support/warden/`, on Linux `~/.config/warden/`;
`WARDEN_CONFIG_DIR` moves it):

```yaml
pre_push_prefix: [queue-tool, wait, --label, "gate:<repo>", --]
```

- A list of arguments, never a shell string. `<repo>` is the only
  placeholder; it becomes the repository's directory name (the same for
  every linked worktree of it).
- **If warden cannot use the file, the push stops** with exit code `78`, the
  reason and how to repair it, and no gate runs. That holds for a wrong or misspelled
  `pre_push_prefix`, a file that is not YAML, a symlink, and a file that another
  user could have written (it or its directory is writable by group or others, or
  owned by someone else).
- A file that says nothing about a queue has none to lose. The gate then runs,
  and warden says what it did not use.
- An unknown key does not take the queue away: warden ignores it and says so. A
  newer warden may know it.
- A `.warden.yaml` that sets `pre_push_prefix:` still loads; the key is
  ignored, and warden says so once. A repository must not choose what wraps
  its own gate.
- Only the pre-push gate's steps wait: not pre-commit, `--attest-only`,
  `verify`, a gate reused after a failed push, or a warden started inside a
  gate's step (such as a test suite that runs warden: its gate is already
  inside one that holds the slot).

**The prefix never runs the gate.** warden starts
`<prefix…> <warden> hold --ready <file>`, with `<file>` a new path in a
private temporary directory. Once your program lets its command run, `warden
hold` creates the file and holds until its stdin closes. warden then runs the
steps itself, and afterwards closes that stdin, so the helper and your
program end and the slot is free again.

**A queue that ends without letting its command run stops the push.** No step
starts, no note is written, and the exit code is `75`, "try again":

```
warden: gate prefix ended (exit 3) before it let the gate run; no gate ran, push again. If it ends like this every time, repair the program or take out pre_push_prefix in ~/.config/warden/config.yaml
```

- That holds for every exit status and signal, for a program that may not be
  run, and for one that cannot start `warden hold`.
- **A program that isn't installed** is one line, and the gate runs without it:
  `warden: gate prefix failed (queue-tool: not found), running the gate without it`.
- **Once your program let its command run, the gate is admitted** and its result
  is its own, even if the program ends early:
  `warden: gate prefix ended before the gate finished (exit 137); the gate's result is its own`.
- A ready file that isn't the helper's (a symlink, another owner's file) never
  admits the gate. The helper will not create its file over it and exits
  with an error; once your program ends, the push stops.
- **To push while the queue is broken,** take `pre_push_prefix` out of
  `config.yaml`; the gate then runs at once.
- warden sets no timeout of its own on the wait: your program's limit
  decides. Ctrl-C ends your program and the helper, and no gate runs.
- The wait is shown apart from validation, and is in `--timings-json` as
  `queued_ms`. It is never written into a note.

```
warden: queued 4m12s for the gate prefix (not part of validation)
warden: step timings (validation 1m3s)
```

**A wait the queue cancels.** Many queue programs let an operator cancel a
waiting entry, to let an urgent job go first, and then exit with a status
of their own. The push stops then too. If you name the statuses that mean
"cancelled" (your program's documentation lists them), warden says that it was
cancelled, and not that your program may be broken:

```yaml
pre_push_prefix: [queue-tool, wait, --]
pre_push_prefix_cancel_exits: [9]
```

```
warden: gate prefix cancelled (exit 9); no gate ran, push again to requeue
```

- Push again to queue again.
- **Before 0.55 the list was needed:** a status you did not list, and a signal,
  ran the gate at once, without the queue. Keep it while an older warden is on
  the machine.
- Whole numbers from 1 to 255. Anything else makes warden refuse the file, and
  the push stops. Like `pre_push_prefix`,
  the key is yours only: in `.warden.yaml` it is ignored with one notice.
- A warden before 0.53 refuses a `config.yaml` that names this key, and runs its
  gates without the prefix, saying why. Upgrade every warden on the machine
  before adding the key.

**A long wait and git's connection.** git connects to the remote *before* it
runs the pre-push hook, and that connection sits idle while the gate waits.
The remote, or something on the way, may close it. The gate still passes and
warden publishes the note over its own connections, but git's own push then
fails, for example:

```
fatal: the remote end hung up unexpectedly
```

The commit is gated and its note is on the remote; only the branch is not.
**Push again**: the same push of the same commit reuses the passed gate (see
[Pushing again after git's push failed](docs/adr/0016-reuse-a-passed-gate-after-a-failed-push.md)),
runs no steps and does not wait for the prefix again:

```
warden: gate passed at … for 363aedaf5860; reused, no steps run (note 6139a39714db)
```

To keep an SSH connection open through a long wait, let ssh send keepalives
for the remote's host in `~/.ssh/config`:

```
Host github.com
  ServerAliveInterval 60
```

#### Steps that need no slot (`light_steps`)

A repository can name the checks that take seconds, so that their answer does
not wait for the queue:

```yaml
steps:
  pre_push: [credentials, rebase, lint, security-scan, test]
light_steps: [credentials, rebase, lint, security-scan]
```

They run first, and the queue is entered for the rest only when they pass. A
step that can change files, or comes after a waiting step that does, runs with
the rest, and the run says why. After the wait, a moved branch, a changed
configuration or a withdrawn push ends the run without a note. A light step
that takes more than two minutes is named. None is light by default, and
without a queue nothing changes ([ADR 0026](docs/adr/0026-light-steps-before-the-queue.md)).

### Where the time goes

warden keeps one line per gate run on your machine, and `warden report` reads
them: the time per step, the wait for a gate prefix, how often the same content
was checked again, and which steps fail most.

A line holds times, results, step names and a hash of the checked content. It
holds no output, file name, branch or command. It stays in the clone's git
directory (`.git/warden/history.jsonl`, at most 1 MiB in normal use), one file for all
its worktrees, and `warden clean` removes it. It is a measurement, not evidence: nothing in warden decides
by it.

Switch it off in your own `config.yaml` (the file named above):

```yaml
history: false
```

Update every warden on the machine first. One that does not know `history:`
refuses the file, and then runs the gate without your `pre_push_prefix`.

### A newer release

`warden version` and `warden doctor` add one line on stderr when a newer release
is out, and say when a release in between fixes a security problem:

```
warden 1.5.0 is out, you have 1.4.2; a release in between fixes a security problem
```

warden only tells. It never downloads or installs anything.

**What is asked.** Two public addresses of warden's repository on
`api.github.com`: the latest release and the published security advisories. The
requests carry nothing about you, your machine or your project, and only version
numbers are taken from the answers.

**When.** At most once a day, and only from `warden version` or `warden doctor`
run by a person at a terminal: never in CI, never in a git hook or a gate, never
with `doctor --ci`. The answer is kept in `release-check.json` in your config
directory. Without a network, or when the answer is slow or unreadable, warden
says nothing and the command works as before. A development build or a
prerelease is not compared.

`warden version --json` has the same in its own field, `update_check`, with
`status` `update_available`, `up_to_date` or `not_checked`.

**Switching it off.** Set `WARDEN_UPDATE_CHECK=off`, or put this in your own
`config.yaml`:

```yaml
update_check: false
```

An older warden on the same machine names `update_check` as a key it does not
know, and keeps no run history unless `history:` is set.

### Container execution

```yaml
execution:
  mode: auto
  runtime: auto                 # apple, docker, podman, or nerdctl also accepted
  image: local/warden-checks:dev # prebuilt or pulled outside the hook
  platform: linux/arm64          # optional; linux/amd64 also accepted
  network: none                 # bridge explicitly permits network access
  attest_observations: false     # opt in after upgrading CI verifiers
  limits:                       # optional; each field may be left out
    memory: 4GiB                # whole MiB/GiB/TiB; swap capped at the same size
    cpus: "1.5"                 # decimal CPUs
    pids: 1024                  # processes and threads
```

Configure `execution.image` to run shell checks in ephemeral Linux containers.
`execution.limits` bounds each container check's memory, CPUs and processes;
it is passed to the engine as a request. `execution.attest_observations: true`
adds initial cgroup and route measurements to the signed note, enabling protected
CI requirements version 3 to enforce them. This defaults off: upgrade CI verifiers
before opting in, since older verifiers reject notes with the new field (see
[resource limits](docs/container-execution.md#resource-limits)).
On Apple-silicon macOS, Warden discovers Apple `container` first; Docker,
Podman, and nerdctl are also supported. `execution.runtime`
pins an engine and `execution.mode: host` explicitly selects host execution.
Container requests fail when unavailable, and signed provenance records the
resolved image and platform for each executed check. See
[container execution](docs/container-execution.md) for configuration, verification,
and supported boundaries.

`profile: strict@2` requires explicit memory, CPU and process limits, enables
signed initial measurements, and rejects checks whose observations cannot confirm
them. CI can require `verify --min-profile strict@2`; specific numeric ceilings
use protected version 3 requirements. `profile: strict@3` adds a required finite
`timeout` on every required shell step and signs the deadline warden enforced.
Bare `strict` retains version 1 semantics.
See [strict version 2](docs/container-execution.md#strict-version-2) for rollout
and engine compatibility.

### Compiled languages: build-cache reuse

A worktree contains **tracked files only** — that's what makes the isolation worth
having. But it also means every gitignored build cache is absent, so a compiled
language would rebuild from scratch on every gated push.

Warden redirects each toolchain's own cache-location variable at a directory
under `.git/` that survives the worktree, so the second run onward is warm:

| Toolchain | Variable | Detected by |
|---|---|---|
| Rust | `CARGO_TARGET_DIR` | `Cargo.toml` |

Measured on a six-crate Rust workspace, the real pre-commit gate: **86s → 4s.**

This is a *redirection*, not a copy — deliberately. Dependency directories are
copied into the worktree with independent regular-file contents (see
`symlink_deps`).
A compiler **writes** to its cache constantly, and hardlinks share inodes, so
copying one that way would corrupt your live cache. Pointing the toolchain at its
own directory avoids that — which is what those variables exist for.

Warden never overrides a variable you already set: if you or your CI has
deliberately placed a cache somewhere, that wins. Warden does not guard such a
cache: don't let two runs with different content use it at once. **Go is absent on purpose** — its
build cache already lives outside the repo, so a fresh worktree is already warm
and redirecting it would only make things worse.

**Where it lives and how big it gets.** The cache is `.git/warden/build-cache/`,
in a linked worktree `.git/worktrees/<name>/warden/build-cache/`. It is never
committed and goes away when the clone or the worktree does. A Rust target dir
grows with every toolchain, profile and dependency bump, so warden bounds **all
build caches of a repository together**. After a pre-push gate, and after a check of
`warden watch`, it removes, always as a whole:

1. the cache of a worktree whose folder is gone. Git's entry of that worktree stays,
   and a worktree under `git worktree lock` counts as there;
2. a cache that is over the bound alone;
3. the least recently used ones, until the rest is within the bound.

A commit never waits for this: its hook removes nothing. Warden never removes a
cache that a run is using, and it prints each removal with its size. The next
build in that worktree is cold. Nothing else changes. With only the pre-commit hook
installed, nothing bounds the cache; `warden clean` removes it.

| Setting | Default | Override |
|---|---|---|
| Bound for the repository | 5 GiB | `WARDEN_BUILD_CACHE_MAX=500MiB` (also `2G`, `1.5GiB`, plain bytes); `0` = remove nothing |
| Checked | at most once an hour per repository | Measuring a large cache takes seconds, so the bound is soft by up to an hour's growth |

The bound is an environment variable, not a `.warden.yaml` key, because an older
warden rejects a config key it does not know. An unreadable value turns eviction
off; warden never deletes the cache on a misread bound.

One run uses the cache at a time. It holds it (an OS file lock on
`.git/warden/build-cache.lock`; `flock` on Unix, `LockFileEx` on Windows) from
before it creates its worktree until its steps are over. That includes the time a
gate waits for `pre_push_prefix`. A second run in the same checkout, such as a commit
while a gate runs, does not wait: it builds without the cache, so it is slower.
Runs in different worktrees use different caches. Eviction takes the
same lock and skips a busy cache. It is best-effort, and it never fails a run or
changes its verdict. `warden status`
shows the size of this worktree's cache, and of all of them together.

To remove it now:

```sh
warden clean                       # remove this worktree's build cache (exits 75 if a run is using it)
warden clean --all                 # remove the build caches of every worktree; one in use stays (exit 75)
warden clean --all --dry-run       # list them: size, last use, worktree
warden clean --legacy-containers   # also remove stopped warden-<nonce> containers left by releases before v0.38.0
```

`--legacy-containers` exists because those containers carry no owner pid or
labels, so the automatic orphan sweep can't attribute them and leaves them
alone. It only matches the exact old name shape (`warden-` + 32 hex digits). It
skips anything carrying a `de.klarlabs.warden.*` label and only lists stopped
containers. It also removes without `--force`, so an engine refuses a running one.

### Steps whose toolchain isn't installed

A validation worktree is a git worktree, so it starts with tracked files only.
When a step's executable isn't there you get the shell's verdict, not the
tool's:

```
> astro build
sh: astro: command not found
```

That is an environment failure, not a build failure, and warden reports it as
one — with the install command derived from the lockfile actually present, and
exit code `78`:

```
warden: step js-build could not run: its toolchain or dependencies are not installed
  [high]  js-build could not run: astro is not installed in the validation worktree.
          This is an environment problem, not a problem with your change.
          Run: pnpm install --frozen-lockfile (in web)
```

The gate still fails: an unbuilt tree is not a validated tree. (Warden links or
copies gitignored `node_modules` from your live checkout into the worktree — see
`symlink_deps` / `materialize_deps` — so this usually means the deps aren't
installed in your checkout either.)

#### Private registries: use `NODE_AUTH_TOKEN`, never `npm config set`

If installing needs auth for a private registry package, **export the token as
an environment variable**:

```bash
export NODE_AUTH_TOKEN="$(gh auth token)"   # in your shell / .envrc, not in the repo
```

Warden passes your environment through to steps unchanged, and a tracked
`.npmrc` referring to `${NODE_AUTH_TOKEN}` resolves against it:

```
@org:registry=https://npm.pkg.github.com
//npm.pkg.github.com/:_authToken=${NODE_AUTH_TOKEN}
```

**Do not** reach for the command every guide suggests:

```bash
# DON'T — this writes a LIVE TOKEN into .npmrc
npm config set //npm.pkg.github.com/:_authToken "$(gh auth token)"
```

`.npmrc` is a **tracked file in most repos**, holding exactly the placeholder
above. `npm config set` overwrites it in place with the real credential, and the
next `git add` stages a secret. The whole point of a gate is that its happy path
should not end in a leak — so warden's built-in `credentials` step refuses the push if
it happens anyway.

### Dependencies come from your checkout

A validation worktree holds **tracked files only**, so it starts with no
`node_modules`. Warden does not reinstall — a per-run `npm ci` is the dominant
cost on a large JS repo, and paying it on every commit would make the gate
something people turn off. It exposes the dependency directories from your live
checkout instead (independently copied by default, symlinked under `symlink_deps`).

That is a deliberate trade, and it has a consequence worth stating plainly:

> The **tracked tree** warden checks is seeded from the commit. The
> **dependency tree** is whatever is installed on your machine right now.

If your `node_modules` has drifted from the committed lockfile — a branch switch
without a reinstall, a local `npm link`, a half-applied upgrade — the checks run
against dependencies the commit does not specify, and CI (installing fresh from
the lockfile) can legitimately disagree.

Warden detects this where it can. For npm projects it compares each committed
lockfile against `node_modules/.package-lock.json`, the manifest npm keeps of
what it actually installed, and records any mismatch in the provenance note as
`dependencies_drifted`. That is a detection, not a guarantee: yarn and pnpm
write no equivalent manifest, and a tree that was never installed reports
nothing. **Silence means nothing was detected, not that the install was
verified.**

If a JS step passes here and fails in CI, an out-of-date install is still the
first thing to rule out:

```bash
npm ci   # or: pnpm install --frozen-lockfile / yarn install --immutable
```

The provenance note is honest about what it saw and no more: `dependencies`
digests the **lockfiles in the worktree**, i.e. the ones the commit carries. It
is a signed statement about the committed dependency set, not a claim that the
run resolved against it — and when drift *is* detected, `dependencies_drifted`
says so in the same signed record, so a verifier reads the caveat instead of
having to know it.

Two smaller consequences of the same mechanism:

- **Regular dependency files are copied independently.** In-place writes stay
  in the disposable worktree. `symlink_deps: true` opts into sharing the live
  directory; preserved links such as workspace dependencies still follow their
  configured targets.
- **Compiler caches are never shared this way.** A compiler writes to its cache
  constantly, so warden redirects each toolchain at its own directory rather
  than linking one — see
  [Compiled languages: build-cache reuse](#compiled-languages-build-cache-reuse).

### The `credentials` step

Runs by default at pre-push. It reads the files your change touched, and what each
commit adds that the target of the push does not have yet. It refuses the push if
any of them carries something shaped like a live credential —
GitHub/npm/AWS/Slack/Stripe/OpenAI/Anthropic/Google tokens, and private keys (PEM of
every type, OpenSSH, SSH2, PGP, PuTTY, cosign, age):

```
warden: step credentials failed
  [high] .npmrc:2 looks like a live GitHub token (ghp_…). A tracked file must not
         carry a credential — move it to an environment variable …
```

A secret that a later commit removed again is found too, because the push would
publish the commit that added it. The message names that commit and says how to get
the secret out. Commits on the default branch of any of your remotes are not read,
and a line says how many. **If that remote is private and the target is public, scan
the history yourself before the first push.**

Matches are redacted in the output. The name of a variable or a command
(`${NODE_AUTH_TOKEN}`, `{{ secrets.X }}`, `$(vault read …)`) and an
obvious dummy (AWS's documented `AKIA…EXAMPLE` key) are not findings — a check that cries
wolf gets deleted, and then it catches nothing. A token written inside one, such as the
default in `${TOKEN:-ghp_…}`, is a finding. The header line of a private key
counts only when key text follows it, so a document can quote one.

It is deliberately shallow: prefix-tagged token formats only, no entropy
heuristics, and only what this push adds. It does not read the history that the
target or a default branch already has, commit messages, a push of tags alone, or
files over 1 MiB, which it names. For real coverage add
`warden recipes gitleaks`. To turn it off, leave `credentials` out of
`steps.pre_push`.

### Exit codes

`warden run` distinguishes "your change is wrong" from "this machine wasn't
ready", so a retry wrapper can tell them apart without parsing prose:

| Code | Meaning | Retry? |
|------|---------|--------|
| `0` | passed (pre-commit, or a pre-push where git completed the push) | — |
| `1` | the gate reached a verdict about your change | no |
| `2` | usage error | no |
| `3` | **passed**, and *warden* performed the push (see below) | no — you're done |
| `4` | checks passed, but provenance publication is incomplete; also a gate started [by hand](#running-the-gate-by-hand) without a terminal, and a push whose list of refs did not reach warden | repair notes; inspect `push_performed` before retrying a branch push |
| `75` | a step couldn't run: another process holds its lock (`EX_TEMPFAIL`); or your [queue](#waiting-for-a-queue-before-the-gates-steps-pre_push_prefix) ended without letting the gate run | **yes**, later |
| `78` | a step couldn't run: its toolchain/deps aren't installed (`EX_CONFIG`) | no — run the remediation |

A passing pre-push usually exits `0`. It exits `3` in the one case where warden
performs the push itself — after a step rewrote the branch, or when a force is
needed — because git's own now-stale push must then be stopped from racing it.
That case is a **success**: your commits are on the remote.

Publication failures report `provenance=missing` (no note written) or
`provenance=local` (note written but unpublished), alongside `push_performed`.
Exit `4` stops a pending git push; when warden already pushed, it cannot undo
that push. Publish the note before retrying or opening a PR. A published note
is reported as `provenance=published`; signature trust remains a separate
verification check. The axi and MCP run summaries expose these fields and
warnings as structured data.

With `status.enabled`, a passing run whose `warden/gate` status was not posted
also prints `warden: status=not-published reason=<reason>` and does **not**
change the exit code; see
[status-without-ci.md](docs/status-without-ci.md#reading-it-from-a-program).

These codes are what `warden run` returns. **Git does not propagate a hook's exit
status** — it only distinguishes zero from non-zero, then reports its own failure
as `1` and prints `error: failed to push some refs`. So the distinct codes are for
whatever calls warden directly (retry wrappers, CI steps, the `axi`/MCP agent
surfaces); at an interactive `git push` you still see git's `1`, which is why
warden prints its own explanation first.

> **Changed in v0.21.0.** The warden-performed push used to exit `1`, sharing a
> code with "the gate rejected your change" — so the most common successful
> outcome was indistinguishable from a rejection. If you have a wrapper script or
> CI step keying on `1`, treat `3` as success.

### Long gates and SSH

git opens its connection to the remote **before** it runs the pre-push hook,
and that connection sits idle for as long as the gate takes. A long gate can
outlive it: the gate passes, warden publishes the note (and the status, with
`status.enabled`), and then git's own push fails. It may fail with exit 141
(SIGPIPE), a `Broken pipe`, or `read from master failed` when SSH multiplexing
is on.

When the gate passes and git completes the push, warden's last line says so:

```
warden: gate passed for 0123456789ab; git pushes it now. If that push fails (a dropped SSH connection, for example), run git push again.
```

If git's push then fails, git's own message tells you why. After a dropped
connection, run `git push` again. If the remote rejected the push (a
protected branch, a non-fast-forward, a server-side hook), pushing again does
not help: fix what the remote names.

**Pushing again reuses the passed gate** (ADR 0016), when it is exactly the
same push and within an hour of the pass:

```
warden: gate passed at 2026-12-23T06:00:00Z for 0123456789ab; reused, no steps run (note 89abcdef0123)
```

No step runs and no new note is written: the note on the commit stays the
one the gate wrote. warden publishes the notes (and the status) again, in case
they were lost with the connection, and git completes the push. The gate
runs again instead if anything differs:

- the commit, its tree, the branch, the remote or any URL git pushes to
  for it, or the remote branch's value the gate measured from (someone
  pushed in between);
- the resolved policy (steps, commands, matched rules) or the warden binary;
- the commit's note, which must still be the gate's own, full-scope note,
  signed by this machine's key;
- more than an hour has passed;
- or warden itself would push (a step rewrote the branch, a force push, or
  `pr.enabled`).

The pass is a signed local record under `.git/warden/gate-passes/`. It is
never published, and `verify`, doctor and CI never read it. It is signed with this
machine's own key, never with a key the checkout's `.warden.yaml` selects.

An approval given for the first push (a rule with `require_approval`) also
counts for its retry within the hour: the same commit and the same push,
so warden does not ask again.

What helps with long gates:

- **Keepalives** keep an idle connection open through NAT and firewalls:
  `ServerAliveInterval 60` (and `ServerAliveCountMax 5`) in `~/.ssh/config`
  for the forge's host.
- **SSH multiplexing** (`ControlMaster`, `ControlPath`) shares one connection
  between git commands. If that shared master drops while the gate runs, the
  push fails with it. To push on a fresh, unshared connection:
  `GIT_SSH_COMMAND='ssh -o ControlMaster=no -o ControlPath=none' git push`.
- **Run the gate first, push after.** `warden run pre-push` runs the same
  gate without git holding a connection open. Push once it has passed: within
  an hour, `git push` reuses that pass and runs no step.

### Running the gate by hand

`warden run pre-push`, started by you and not by `git push`, checks the
current commit and **publishes nothing**: no branch, note, pull request or
status. The signed note stays in this clone, and the next `git push` of the
same commit publishes it.

| flag | effect |
|---|---|
| none | exit 0 on a terminal, exit 4 without one |
| `--local` | exit 0 in both cases: only the check was wanted |
| `--publish` | also publishes the note and the commit, but never a branch |
| `--attest-only` | for CI: publishes the note, exit 0 |

**If another tool's hook runs warden,** it must pass on the list of refs that git
writes to the hook's stdin. In Lefthook, set `use_stdin: true` for the job. If
git started the gate and the list is empty, warden stops the push with exit 4
unless the current commit is already on a branch of `origin`: the branch would
go out without its note. You also see this when there was nothing to push and a
commit you have not pushed is checked out.

**A dry run publishes nothing.** For `git push --dry-run` warden runs the gate,
keeps the pass for the real push, and says "dry run: nothing was published". A
hook kept with `--keep-existing` does not run then. git does not tell a hook
about a dry run, so warden reads git's own command line. Where it cannot, it says
so at the push, and a dry run then publishes. That can happen on Windows when a
hook manager starts warden through a process that has already ended. `git push
--dry-run --no-verify` starts no hook anywhere.

**A push that is gone publishes nothing.** If the `git push` that started the
gate is killed or withdrawn, warden notices within about a second, also while it
waits for a queue, stops the steps and exits with "the git push that started
this gate is gone". It looks once more right before it publishes. On Windows,
what a step's command had started can run on to its end; nothing is published.

When a step rewrites the commit, the branch stays where it is and no note is
written; `git push` applies the rewrite. Agents that start the gate through
`warden axi` or MCP run it by hand too.

## Rebasing a gated branch (`push.force`)

Warden **performs the push itself** — it validates, then pushes, then fails the
hook so git's own (now redundant) push can't race it. Git does not pass the
hook a `--force` flag, but it does tell warden one thing: it runs the pre-push
hook for a ref that does not fast-forward the remote **only when you forced the
push** (`--force`, `--force-with-lease`, `+refspec`). It leaves an unforced one
out of the list it hands the hook. warden then pushes nothing, exits 4 and names
`git push --force-with-lease`.

So when the commit you pushed rewrites the remote branch, you asked for that,
and warden detects it (the remote tip is no longer an ancestor of yours) and,
by default, pushes with `--force-with-lease` **pinned to your remote-tracking
ref** — the value you last fetched. A commit someone else pushed since then
invalidates the lease and the push is refused, so a rewrite can only ever
discard history you have actually seen.

```yaml
push:
  force: lease   # default — rewrite with a lease when the branch was rebased
  # force: never # refuse instead; the push fails as git would
```

An ordinary fast-forward never forces, whatever the setting — the flag is
reserved for the case that needs it.

**The gate never rewrites or force-pushes on its own.** The `rebase` step only
checks the branch (see [What the `rebase` step checks](#what-the-rebase-step-checks)),
so a branch behind its base is pushed as you made it, merge commits included.
As a second line, if any step that writes (an opted-in auto-fix or agent step)
produced a commit that would not fast-forward the remote while yours does,
warden refuses before anything moves: nothing is pushed, your branch is
unchanged, and the message names both commits.

**Why `lease` is the default.** Because warden owns the push, refusing to
rewrite doesn't leave you with git's usual "use `--force`" nudge; it leaves you
with `git push --no-verify`, which skips the gate entirely and writes **no
provenance**. A default that pushes people toward bypassing the gate is worse
for the thing warden protects than one that rewrites a branch you already
rewrote locally. Set `force: never` if your repo would rather the push fail.

## Bypass provenance (`warden doctor`)

`git ... --no-verify` bypasses any hook by design; Warden does not fight that,
but makes it visible after the fact. Each validated commit gets a git note
carrying its `axi-go` evidence chain. `warden doctor` walks commits since the
adoption point and flags any without a matching note — so on a shared branch
every contributor can see which commits were actually validated, with no
central server. Note-push is best-effort: a failed note never blocks the push.

## Development

```bash
go build ./...
go test ./...
```

Architecture (hexagonal): `internal/domain` (policy model), `internal/policy`
(rule resolution), `internal/application` (the pipeline Runner + ports),
`internal/infrastructure/{git,kernel,steps,hooks,explain}` (adapters),
`internal/service` (composition root), `internal/cli` + `internal/mcp`
(delivery), `stepsdk` (public custom-step SDK).

## Contributing

Contributions welcome — see [CONTRIBUTING.md](CONTRIBUTING.md) for the dev setup
and the `make ci` pipeline every change must pass. By participating you agree to
the [Code of Conduct](CODE_OF_CONDUCT.md). Found a security issue? See
[SECURITY.md](SECURITY.md) — please don't open a public issue. Release history
is in the [CHANGELOG](CHANGELOG.md).

## License

Licensed under the [Apache License 2.0](LICENSE). Copyright 2024-2026 Felix Geelhaar.
Releases published under the MIT licence keep it.

For strict CI reuse, see [execution contracts](docs/execution-contracts.md): require trusted, commit-bound container observations matching protected consumer policy.
For named job decisions, the [CI job planner](docs/ci-job-contracts.md) includes a
GitHub `warden-plan` action and opt-in GitLab planning with protected policy and
per-job consumers. Invalid or unavailable plans authorize no reuse.
