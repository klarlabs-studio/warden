# Releasing warden

A release is a signed, annotated `vX.Y.Z` tag on a commit of `main`. The tag
starts `.github/workflows/release.yml`, which builds, signs and publishes the
GitHub release, the npm packages and the Homebrew cask, then moves the
floating `v0` tag.

[Relicta](https://github.com/relicta-tech/relicta) prepares the release:
the version plan, notes drawn from the commits, and the approval record. It
never tags, pushes or publishes, and it writes no tracked file.
`.relicta.yaml` turns each of those off, and
`scripts/ci-policy/relicta_config_test.go` fails if one is turned back on.
`CHANGELOG.md` stays hand-written, with its summary and upgrade notes.

## Who does what

| Role | Does |
|---|---|
| Preparer | prepares the release PR and relicta's plan and notes |
| Supervisor | reviews and merges, records the owner's yes, makes and pushes the tag, checks the result |
| Owner | decides: approves the release, and the `release` environment's steps |

## Steps, in order

1. **Prepare (preparer).** On a branch off `main`, open
   `chore(release): prepare vX.Y.Z`:
   - date the `CHANGELOG.md` section, with a summary and numbered upgrade
     notes in the order a user must follow them;
   - move the pinned versions in `docs/ci-job-contracts.md`,
     `docs/gitlab-ci.md` and `templates/verify.yml` to the new version;
   - check the version against relicta on an up-to-date `main`:
     `relicta plan --no-ai --skip-cognitive`.
2. **Merge (supervisor).** Squash-merge once every required check is green.
   `main` must then be green on the merge commit, the `attest` job included.
3. **Plan and notes on the release commit (preparer).** On a clean `main` at
   the merge commit:

   ```sh
   relicta plan --no-ai --skip-cognitive --force
   relicta bump      # records the version; changes no file
   relicta notes
   ```

   The next version must equal the `CHANGELOG.md` section. Send the
   supervisor the commit, the notes, the `CHANGELOG.md` section and what a
   user must do on upgrade, in one message.
4. **The owner's yes (owner).** The owner reviews ready releases once a day.
   Nothing below happens before the yes. The yes is recorded with
   `relicta approve`, by the owner or by the supervisor on the owner's word
   (`relicta approve --yes`), and is quoted in the release PR. Relicta
   records the machine's user account, not who gave the yes, so the quote is
   the record of who decided.
5. **Tag (supervisor).** `relicta status` must say `approved` for that
   version, and `git rev-parse HEAD` must equal the commit the owner said
   yes to, as listed in the release PR; the same version on another commit
   is not the approved release. Relicta 4.3.0 does not bind an approval to
   its commit ([relicta#443](https://github.com/relicta-tech/relicta/issues/443)),
   so this check is the binding. Then, on that commit:

   ```sh
   git tag -s vX.Y.Z -m "warden vX.Y.Z"
   git verify-tag vX.Y.Z
   git push origin vX.Y.Z
   ```

6. **Release (release.yml; owner).** The `release` environment's reviewers
   approve the run. The `major-tag` job moves `v0` only after the
   `goreleaser` and `npm` jobs succeed, and waits for its own approval.
7. **Check (supervisor).**
   - The release run is green, with all assets attached.
   - `checksums.txt` verifies with `cosign verify-blob`, an archive matches
     its checksum, and the binary prints `warden vX.Y.Z`.
   - npm and its platform packages are at the new version; the cask's
     sha256 matches.
   - `v0` points at the new tag.
8. **Close the relicta run (preparer).** After step 7, in the clone that
   holds the plan:

   ```sh
   git fetch origin '+refs/tags/v0:refs/tags/v0'
   relicta publish --skip-tag --skip-push --skip-plugins
   ```

   The release has moved `v0`. Without the first line git refuses to replace
   the old `v0` in your clone, and relicta stops because it cannot fetch. With
   this configuration `publish` only marks the run published; it creates no
   tag, pushes nothing and writes no file.
9. **Upgrade (each machine's operator).** Upgrade warden, then
   `warden hooks repin vX.Y.Z` in each clone, then any configuration the
   upgrade notes name, in their order.

## Never

- `relicta release`: it plans, approves and publishes in one call, so it
  records an approval nobody gave.
- `relicta approve --yes` without the owner's yes.
- A tag before the owner's yes, or on a commit other than the one relicta
  planned.
- An AI provider in `.relicta.yaml`: notes come from the commits.
