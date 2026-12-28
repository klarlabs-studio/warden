# Offline Linux test pilot

This opt-in pilot prepares a Linux environment before a hook runs. Existing CI
jobs and `.warden.yaml` remain enabled and unchanged. No CI savings are claimed.

## Build and execute

From the repository root:

```sh
# Apple silicon; Docker, Podman and nerdctl are also accepted build engines.
sh .github/warden/linux-test/build.sh container linux/arm64
# On a Linux Docker host:
sh .github/warden/linux-test/build.sh docker linux/amd64
```

The build context contains only the recipe, command, go.mod and go.sum. The base
image index, Go version and coverctl version are pinned. Build downloads happen
before validation. Module caches are baked in; validation uses GOPROXY=off,
GOSUMDB=off, GOTOOLCHAIN=local and -mod=readonly. Dependency changes require a new
image. The resulting image identity must be inspected and reviewed separately;
a pinned recipe does not establish identical rebuild outputs.
Python, Node and jq are installed for the reporting, npm and action regression
tests; resolved distro package versions are retained inside the image at
`/opt/warden-distro-packages.txt`. Those distro versions are resolved at build
time, so only the reviewed finished image establishes their exact identity.

Warden runs containers as the host UID, which may have no entry in the image's
passwd database. OpenSSH refuses that identity even when its binaries are
present. The image includes libnss-wrapper; the command supplies private,
temporary passwd/group files for an unmapped UID and checks real SSH key
generation before testing. This leaves the image's account files unchanged.
The image publishing and build-based pilot workflows validate as UID/GID 10001
with HOME=/tmp, rather than relying on a root-only pass. Coverage floors remain
unchanged, including the per-file SSH interoperability floors.
The recipe also declares that identity: the image's default `USER` is
10001:10001 (still without a passwd entry, so the nss_wrapper path stays
exercised), and `/opt/go`, including the offline module cache, is created by
that UID. Any other UID, such as Warden's host UID locally, reads the cache as
before. Its `HEALTHCHECK` runs `go env GOVERSION`: a one-shot runner has no
service to probe, and nox reports `HEALTHCHECK NONE` as IAC-341.

Images from publication run `39990134467` predate this fix. They passed the
root CI run but fail the SSH coverage floors under Warden's unmapped host UID.
Do not adopt those images for local-to-CI reuse. Run `40009451684` published
non-root-validated replacements; the profiles below now pin the images from run
`42615292578` (source `28366a5`), which rebuilt them for the golang.org/x
dependency refresh and passed the same non-root validation on both
architectures. Old signatures establish the publisher, not suitability for
Warden's non-root execution.

The `Linux test pilot` workflow runs manually or on pull requests changing the
pilot or dependency manifests. It runs the same command under Docker with
`--network none`, records its exact image inspection, and preserves coverage.
It is an additional shadow run, with no authority to suppress CI. It does not
publish an image. Manual runs should select a reviewed revision. Pull request runs have read-only
permissions and no persisted checkout credentials.

## Publish a reviewed image

After the publishing workflow is merged, dispatch `Publish Linux test image`
against `main`. Other branches and forks cannot run its publishing job. Each
native Linux runner builds and tests its own architecture with network disabled
during validation. Only a successful offline run reaches the registry push.
The workflow publishes separate amd64 and arm64 images under
`ghcr.io/klarlabs-studio/warden/linux-test`, with source commit, architecture,
run and attempt in the tag. There is no floating `latest` tag or combined index.

The workflow pulls the published digest, checks its Docker config identity
against the image tested locally, signs the registry digest using keyless
Cosign, and verifies that signature with the exact workflow identity. Each
architecture's artifact includes `receipt.json`, build/pull inspection,
signature verification output and coverage. A failed publication can leave an
unsigned image; require successful signature verification before adoption.
Package visibility and pull access must also be checked for the intended users.

Use `registry_reference` from a successful receipt as the immutable pull
reference. Verify it before pulling (Cosign v3):

```sh
cosign verify \
  --certificate-identity 'https://github.com/klarlabs-studio/warden/.github/workflows/linux-test-image.yml@refs/heads/main' \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  ghcr.io/klarlabs-studio/warden/linux-test@sha256:REVIEWED_DIGEST
```

Signing establishes the publisher of that image digest. It does not approve a
CI job policy, attest a candidate commit, or sign the accompanying receipt.
Review the selected source commit and inspection evidence before pinning policy.
Docker's `docker_config_id` and the registry manifest digest remain distinct
identities. Apple users must inspect the pulled image's manifest identity;
never substitute the Docker config ID for it. Publishing does not change
`.warden.yaml`, the shadow policy, or any CI skip decision.

For local Warden adoption, merge these settings into a dedicated test-only
configuration (the execution settings apply to every configured shell step):

```yaml
execution:
  mode: auto
  runtime: auto
  image: local/warden-linux-test:pilot
  platform: linux/arm64
  network: none
commands:
  test: /usr/local/bin/warden-linux-test
steps:
  pre_push: [test]
```

Runtime auto-discovery chooses Apple on supported Macs, then Docker-compatible
engines. Supplying the image opts into containers; no image keeps host execution.
The image here contains the test toolchain, not every tool used by Warden's own
lint and security steps. Do not enable it globally for those steps.

## Toolchain security refresh

The source recipe and repository toolchain use Go 1.26.12, which carries the
`mime`, `mime/multipart` and `net/http` security fixes released on 2026-12-08.
Its `golang:1.26.12-bookworm` base also carries Debian's `linux` 6.1.194-1
(`linux-libc-dev`, the kernel API headers cgo builds against). The previous
base, `golang:1.26.11-bookworm`, carried 6.1.192-2, which nox reported against
more than a hundred critical and high kernel advisories that bookworm-security
fixed in 6.1.194-1. The image holds no kernel, but the scanner reads the base
image's package list, so the base itself has to carry the fixed version.
The pinned images below still contain the toolchain they were built with until
they are republished from this recipe (`linux-test-image.yml`) and their
profiles and the CI contract are re-pinned; the running image's `run.sh`
asserts its own baked toolchain, so the old pins keep working meanwhile.
The base digest is `d82c8c8d…` (#450), Docker Hub's rebuild of
`golang:1.26.12-bookworm`, which carries linux 6.1.195-1, shadow
1:4.13.1+dfsg1-0+deb12u1, glibc 2.36-9+deb12u15 and util-linux
2.38.1-5+deb12u4 on both architectures; the previous `3b99e9aa…` carried
the versions `.nox/baseline.json` waived. Those waivers are removed once
images republished from this recipe are pinned.
The recipe also applies pending Debian security updates (`apt-get upgrade`)
before installing packages, because the golang base image trails
bookworm-security (pam, zlib and libzstd advisories at the time of writing).
Before that, the recipe used Go 1.26.11 for GO-2026-6859 (`net/http`), and
before that Go 1.26.10.
Run `40009451684` published the replacements after native amd64 and arm64 offline
validation as UID 10001. Their manifests, config identities, platforms and exact
publisher signatures were independently verified before pinning. Earlier images
from run `39997734827` contain Go 1.26.7, for which the shared govulncheck job
reported reachable standard-library advisories. Updating source cannot update an
immutable image; use the refreshed references below. Run `42615292578`
republished both architectures from `28366a5` so the baked module cache
contains the refreshed golang.org/x dependencies. A dependency bump used to
fail `ci / Test` with "module lookup disabled by GOPROXY=off" until its image
was republished and pinned. Now the `Match test image modules` job compares the
commit's go.sum, and its go.mod apart from the `toolchain` line, with the
image's source commit from the amd64 publication receipt. When they differ,
`ci / Test` runs the shared workflow's host tests (race and coverage, with
module downloads), and the pinned-contract and native-fixture workflows run
the verified image on its own source tree. Republishing and pinning the image
after the merge returns those commits to the offline contract. Run `42892705142` republished both architectures from
`6b209b8` (#385), whose refreshed `golang:1.26.10-bookworm` base carries patched
brotli, openssl, cyrus-sasl2 and expat packages; nox reported the previous
images' versions as critical/high. Run `48267150320` republished both
architectures from `6b6dc38` (#415, v0.48.0) on `golang:1.26.12-bookworm`: Go
1.26.12 and linux-libc-dev 6.1.194-1, which clear the standard-library and
kernel-headers advisories reported against the previous images.
On 2026-12-16 new Debian advisories made that base stale again (#444):
`linux` 6.1.194-1 (53 high/critical, fixed in 6.1.195-1) and `shadow`
1:4.13+dfsg1-1+deb12u2 (CVE-2026-150246, fixed in 1:4.13.1+dfsg1-0+deb12u1).
Both fixes are in bookworm-security, but upstream had not rebuilt
`golang:1.26.12-bookworm`, so no newer digest existed to pin. Run `50369224235`
republished both architectures from `5718ab6` (amd64
`sha256:e55f0a57beee398cadbe148f4787fb8d7451fe34594fff0cb7f0569a477de9a4`,
arm64 `sha256:5ec8b247ddd755f960b2a2b85697c021bb11c02d41c59475d2c19665cd2e381a`);
each image's `/opt/warden-distro-packages.txt` records the fixed versions,
installed by the recipe's `apt-get upgrade`. nox reads the base image, not the
published one, so the 54 findings are waived in `.nox/baseline.json` as fixed,
citing that run and those digests. Those images are now the pinned ones: the
profiles, receipts (byte-identical to the run's `receipt.json`), policy
templates and the CI contract name them. Read from each image's
`/var/lib/dpkg/status` (amd64) and package receipt (both), they also carry
glibc 2.36-9+deb12u15 and util-linux 2.38.1-5+deb12u4, which the earlier
baseline entries for those packages require. Before this re-pin, CI ran the run
`48267150320` images, which carry none of the fixes the waivers describe. Once
upstream ships a base that carries the fixes, bump the `FROM` digest and drop
those entries.
On 2026-12-19 three expat advisories followed (DEBIAN-CVE-2026-113351,
-117610, -118370; expat 2.5.0-1+deb12u5, fixed in 2.5.0-1+deb12u6). Upstream's
rebuilt `golang:1.26.12-bookworm` (`d82c8c8...`) still shipped deb12u5, so the
recipe pins `libexpat1=2.5.0-1+deb12u6` (#458). Run `50526914076` republished
both architectures from `b434168` (amd64
`sha256:2d57c1935f7b2e37d20df45bfb68b8ba6cb30ef45087fe68009f381301ef0cb9`,
arm64 `sha256:14a4e58b4ec5a4aaa58e5c81d23c51c36cc22b081f5fba79322b31cf4c65f1b9`).
Both carry libexpat1 2.5.0-1+deb12u6, read with `dpkg-query` inside each image,
along with every fix above. The three findings were waived in
`.nox/baseline.json` until nox could read the pin (#512, below). Drop the pin
with the `FROM` bump to a base that ships deb12u6.

#450 moved the `FROM` to that rebuilt base (`d82c8c8...`, #476), which ships
the linux, shadow, glibc, util-linux, pam, zlib and libzstd fixes the base
waivers waited for, and run `50595820202` republished both architectures from
`1c5dce4` (amd64
`sha256:fc99dda93ebf08bfffdca37b26b981b2fc35b22360524f87dc233a60c243aeb8`,
config `sha256:255e7693003923955a72848e724f8410b38c14b1abe85fa82a5bcf6a186ef6e4`;
arm64 `sha256:37ae31a4f192c46db6ca266a1bebc5cb3b9ee20580f547dfb7c77d0200b091b3`,
config `sha256:f6ed6a9f494f938834391d11d3cd006c0fa4fd024ab48fe76ba36c2e3ab28f15`).
Both are cosign-verified against `linux-test-image.yml@refs/heads/main`, their
config ids equal the receipts, and `dpkg-query` inside each reports libexpat1
2.5.0-1+deb12u6, linux-libc-dev 6.1.195-1, login and passwd
1:4.13.1+dfsg1-0+deb12u1, libc6 2.36-9+deb12u15 and util-linux
2.38.1-5+deb12u4. They are now the pinned images. The base still ships expat
deb12u5, so the expat pin stays.

Since 1.73.0 nox reads a pinned `apt-get install name=version` in this recipe
over the base image's packages, so the three expat waivers are gone (#512). nox
1.75.2 reports the three advisories as high when the pin is taken out of the
recipe, and not at all with it. An unpinned `apt-get upgrade` does not count.

The base waivers that base made obsolete are gone (#450): 65 entries of
`.nox/baseline.json`, removed by `scripts/nox_image_waivers.py` from two nox
1.72.0 scans kept in `evidence/` (the tree before #476 and `main` after
#482). An entry went only when its finding was reported against this
Dockerfile before and its advisory (rule, file, package, vuln id) is
reported nowhere after; matching by fingerprint alone is not enough, because
nox reports the same advisory under a new fingerprint when a live lookup
returns different metadata. Re-running the script on the evidence
reproduces the edit byte for byte.

## Independently prepare per-commit expectations

Reviewed publication pins are checked in under `profiles/amd64` and
`profiles/arm64`. Each contains a dedicated `.warden.yaml`, the observed
publication receipt and a Docker policy template. arm64 also has an Apple
template using the independently verified registry manifest identity. Verify
the pulled Apple identity against that manifest before using the template.
Both configurations retain runtime auto-discovery. Choose the template matching
the engine that actually ran; a Docker note will fail the Apple template and
vice versa. The effective configuration digests are pinned, with regression
checks against the normal config loader. Editing or merging these settings into
another configuration changes that digest and requires a separately reviewed
template.

Use these configurations only in a disposable test checkout: replacing this
repository's normal `.warden.yaml` would remove its lint and security steps.
Pull the pinned image before running Warden; hook validation never needs to
download a runtime or image. For Apple silicon:

```sh
container image pull ghcr.io/klarlabs-studio/warden/linux-test@sha256:37ae31a4f192c46db6ca266a1bebc5cb3b9ee20580f547dfb7c77d0200b091b3
# In a disposable checkout, copy profiles/arm64/.warden.yaml to .warden.yaml,
# commit it, then run the test-only pre-push gate.
warden run pre-push --attest-only
```

`Linux test contract` is a manual/reusable workflow using those same immutable
image references and `/usr/local/bin/warden-linux-test` command. It verifies the
publisher signature before pulling, checks the exact Docker config ID and
platform, and runs as UID/GID 10001 with HOME=/tmp and no network access. It
never rebuilds the image or reads
the candidate's policy/config to choose its command. Dependency changes that
need uncached modules fail offline and require a newly published, reviewed image.
It has no skipping logic and runs automatically only for changes to these pins,
their regression test or its workflow, rather than on every PR. The
separate build-based pilot remains available to test proposed recipe/module
changes before publishing a replacement image.

The main CI caller now selects this same signed amd64 Docker contract through
the shared workflow interface merged in `klarlabs-studio/.github#88`. It runs
the pinned command once, including the coverage check from the produced profile.
Its `test-reuse-sha` input comes only from the protected verification job described
below. The independent telemetry shadow policy stays all-run. The caller pins the
reviewed shared merge commit.

The shared container path tests the PR head, which is the commit local evidence
can attest. The previous host job tested GitHub's synthetic merge checkout.
The separate E2E/runtime jobs retain their normal merge checkout. Any additional
merge-result unit-test requirement needs its own gate; local head evidence cannot
establish that result. The shared pin also includes upstream timeout, nox and
govulncheck updates since the previous pinned revision.

## Protected test reuse in this repository

### Native integration fixture

`Native container reuse integration` runs on a native Linux amd64 runner for
pull requests touching anything that runs inside or decides about the container
gate (`scripts/`, the linux-test profiles, `ci.yml`, the container executor,
`go.mod`/`go.sum`), weekly, and by manual dispatch. It builds the reviewed
verifier, verifies the published image, and runs the full offline test profile
through Warden in a disposable repository. The repository publishes its signed
note to a local bare remote. A fresh consumer fetches that note and checks the
independently prepared policy. Missing evidence, an untrusted signer, a different
platform and a note copied to another commit must all keep the test running.

The signer is generated for this fixture alone. Its private directory is never
uploaded, and it is never added to the production roster. Public artifacts
retain the actual note, policies, plans and gate timing. This establishes a
controlled integration result, not a developer-machine observation, a skipped
production job or measured CI savings. Cross-architecture compiler failures on
an Apple silicon host cannot substitute for this native execution.

The read-only `Verify protected test reuse` job builds the verifier and preparer
from reviewed commit `b49211699ddc8567c3f17754129272817309ddb8`, outside the
candidate checkout. It executes no candidate code. Its protected amd64 Docker
policy and publication receipt must match the exact contract supplied to shared
CI: image, config identity, platform, command, network and publisher.

Adopting a republished image is therefore two pull requests, not one:

1. Merge the new receipts, profiles and `ci.yml` contract. While this pull
   request is open, its pin check warns instead of failing and no test is
   reused, because the protected ref can only point at a reviewed merge.
2. Run `scripts/advance-protected-ref.sh <merge-sha>` with that merge commit.
   It moves this ref and the matching ref in `native-container-reuse.yml`,
   refuses a commit that is not on `origin/main`, and checks the receipts at
   the new ref. Commit the result and open the second pull request.

#377 did only the first: the verifier compared the new contract with the old
receipts and errored inside its tolerated step, while CI stayed green. Once
`main` carries a contract that the protected ref's receipts do not, the
`Protected reuse pins current` job fails on every push to `main`, pull requests
fail their `Check protected pins match the caller contract` step, and
`TestProtectedReusePinsMatchContract` fails the pre-push gate. That test reads
the receipts at the pinned ref, not the working tree. It skips on a branch
whose contract differs from `origin/main`'s, and on the one commit that lands
the contract on `main`: no ref that commit could have pinned existed yet, and
failing there left the merge of step 1 without an attestation. Every later
commit fails until step 2 merges. The `Protected reuse pins current` job sets
`WARDEN_REQUIRE_CURRENT_PINS=1`, which withdraws that allowance, so `main` is
red from the merge of step 1 on. In CI's shallow test checkout the test skips;
the workflow jobs cover it.

Candidate notes without a container test environment for this contract, which
includes every host-gated push, end the verifier before it builds anything.
That check reads untrusted note content and can only withhold reuse.

Only same-repository pull requests are eligible. The candidate SHA, comparison
base SHA and branch come from GitHub event metadata. Candidate Git objects supply
dependency inputs; notes never supply expectations. The signed, trusted,
commit-bound planner must approve the complete one-job test inventory before the
job emits the candidate SHA. The shared workflow accepts that SHA only if it
matches its own candidate. This is an accepted caller decision, not a new test
observation. Lint, builds, vulnerability checks, E2E and runtime tests still run.

Missing notes, errors, partial plans or contract/context mismatches emit no reuse
SHA. Failed or skipped verification jobs do not suppress ordinary CI. Forks and
push-to-main runs always execute the container test. Policy/plan observations are
retained as artifacts; an eligible result is not a claim that a forge job skipped.

The expected comparison is the pull request's base SHA, not a base copied from
the note. A local pre-push run against an earlier remote feature-branch tip or
another branch context will not qualify. The normal host gate and Apple arm64
profiles cannot replace the Linux amd64 Docker test. Use a dedicated matching
profile and inspect actual CI execution before claiming savings. To refresh the
contract, review and advance the protected source pin as well as the caller and
profile pins; runtime comparisons reject drift between them.

GitHub must protect changes to the caller workflow itself through repository
review rules. A pinned verifier cannot secure a caller that has been changed to
ignore its result.

### Measured economics (2026-11)

Reuse moves the Linux amd64 test from CI to the pushing machine. Measured with
the profile and image pinned at `dfe86bf`, except where noted:

| Observation | n | Median | Range |
|---|---|---|---|
| CI container test step | 33 | 103 s | 86–118 s |
| CI test job, total | 33 | 110 s | 91–135 s |
| CI test job when reused (#360) | 1 | 5 s | – |
| Reuse verifier job, every same-repository PR | 17 | 19 s | 16–31 s |
| Container gate, native amd64 runner (fixture) | 7 | 90 s | 67–93 s |
| Host gate, Apple M5 (default profile) | 3 | 81 s | 76–109 s |
| Container gate, amd64 emulated on Apple silicon (#360, earlier image) | 1 | 518 s | – |

A reused PR saves about 105 s of CI. On a native amd64 machine the gate costs
about 9 s more than the host gate, so reuse pays. On Apple silicon the emulated
gate costs about 437 s more, a net loss of roughly five minutes per push. An
arm64 run cannot qualify, because the CI contract covers only linux/amd64. The
default host gate never produces a reusable note, so the verifier's 19 s is
currently spent with no reuse.

Limits: the native figures come from GitHub runners, not workstations; the
emulated figure is one sample on the previous image. Making reuse pay on Apple
silicon would need a separate arm64 CI contract, which is not planned.

Build the preparer from a reviewed checkout, outside the candidate:

```sh
go build -o /tmp/warden-ci-policy ./scripts/ci-policy
/tmp/warden-ci-policy --repo /path/to/candidate \
  --template /protected/test-policy-template.json \
  --base FULL_PRE_PUSH_BASE_SHA --commit FULL_CANDIDATE_SHA \
  --branch EXPECTED_LOCAL_BRANCH > /tmp/expected-policy.json
```

The template has the CI job policy schema. A reusable step must specify the
reviewed command, effective configuration digest, image identity, identity kind,
platform and network. Omit `context_digest` and `inputs`: the preparer fills
those from Git objects, never from a candidate note or working file. Null job
entries retain their always-run meaning. For example, replace the descriptive
values below with reviewed exact expectations before using it:

```json
{
  "version": 1,
  "jobs": {
    "test": {
      "version": 1,
      "steps": {
        "test": {
          "command": "/usr/local/bin/warden-linux-test",
          "configuration_digest": "REVIEWED_EFFECTIVE_CONFIG_SHA256",
          "image_id": "REVIEWED_IMAGE_SHA256",
          "image_id_kind": "manifest",
          "platform": "linux/arm64",
          "network": "none"
        }
      }
    },
    "lint": null
  }
}
```

The template must resolve outside the candidate checkout and be supplied by the
protected consumer. Path separation alone does not establish trust: candidate
code must not execute with write access to the protected checkout or template.
Unknown/duplicate fields, mutable revisions, submodules and non-regular manifests
are rejected. The generated policy must still pass the normal signed,
commit-bound verification and exact execution-contract comparison.

The base must be the comparison base used before the local push, not the remote
branch tip after that push. CI must establish it independently. Branch names
also participate in context identity. A mismatch keeps CI running. This helper
does not infer either value from the note.

Apple reports a manifest identity; Docker reports a config identity. arm64 and
amd64 differ too. These are separate expectations. An Apple arm64 pass does not
replace an amd64 Docker job. The opted-in shared CI job uses the pinned image
and command; ordinary callers without a container contract retain host testing. End-to-end runtime suites remain
separate; `go test ./...` does not enable WARDEN_E2E.
Optional platform/tool suites (for example PowerShell) can still skip inside
this Linux image. A matching Go command alone does not establish CI equivalence.
The pilot instruments `-coverpkg=./...` so CLI integration tests contribute to
service coverage in the race profile. The previous shared host job collected coverage in a
second coverctl test pass. The opt-in contract consumes the existing profile;
coverage floors are unchanged.
