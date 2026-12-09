# Release process

Project-wide steps for cutting a Podium release. These steps apply when bumping the version, writing the changelog entry, and tagging a release. [`RELEASING.md`](../../RELEASING.md) is the fuller maintainer reference for the publish pipeline, the SDK version derivation, and the Sigstore live smoke. This rule is the operative checklist for preparing and tagging a release.

## Top-level principle

A release is prepared by a PR and cut by a tag push. A prep PR bumps the version and the changelog on a `release/X.Y.Z` branch and merges to `main`. An annotated `vX.Y.Z` tag is then pushed against the merged commit, and the tag push triggers the publish pipeline. The version lives in source so a plain `go build` reports it, and the SDKs derive their version from the tag.

## Versioning

Podium follows [Semantic Versioning](https://semver.org/spec/v2.0.0.html) (`MAJOR.MINOR.PATCH`). Before `1.0.0`, a backward-incompatible change lands in a MINOR bump. Choose the increment by reading `CHANGELOG.md` and the merged diff since the previous tag.

## Where the version lives

- `deploy/helm/podium/Chart.yaml`: `version` and `appVersion`, both equal to `buildinfo.Version`. The chart's default image tag is `appVersion`, which the release pushes as a bare `X.Y.Z` tag of `ghcr.io/lennylabs/podium-server`. `TestChart_VersionTracksTheRelease` fails when they disagree. Edit them in the same commit as `buildinfo.go`.
- `internal/buildinfo/buildinfo.go`: the `Version` constant. Edit it by hand each release. It is the `go build` fallback; the release pipeline overrides it from the tag via `-ldflags`.
- `pkg/store/rollback_floor.go`: `RollbackFloor` and `FloorLevel`, the release's rollback floor and floor level (spec §13.4 *Rollback floors*). They do not track `buildinfo.Version`, and the prep commit edits them only when the step 3 review finds a value the release's changes do not match. The pull request that adds a key migration or a stored-value rewrite sets both to the version of the release that will ship it, and the release names that floor in its upgrade notes. A pull request that changes only the form in which the store holds a value sets `RollbackFloor` to the earliest version that reads the new form, and the release that first reads a form a later release will write sets `FloorLevel` to its own version. `TestRollbackFloor_BuildValues` fails when the floor exceeds the floor level.
- `pkg/attest/ghactions/workflow.go`: `MinInstallVersion`, the earliest release with attested binaries, which the workflow of `podium attest init` installs at least. It changes only if a release ships without attestations.
- `README.md` and `docs/about/status.md`: the release series (`X.Y.x`) in the status line. Edit them on a MINOR or MAJOR bump. `TestStatusPages_NameTheCurrentReleaseSeries` fails when a series on either page differs from the series of a release `buildinfo.Version`.
- `sdks/podium-py/pyproject.toml` and `sdks/podium-ts/package.json`: tag-derived. setuptools-scm derives the Python version from the tag, and the workflow rewrites the npm version from the tag. Neither needs a manual edit per release.
- The git tag `vX.Y.Z`: authoritative for a release.

## Before a MINOR or MAJOR release

Re-verify the product comparison in spec §1.5 and in `docs/getting-started/why-podium.md` before the prep PR of a MINOR or MAJOR release. Check each listed product's name, availability, and stated capabilities against its current public documentation, and look for new products in the categories the comparison covers. §1.5 is spec text, so a correction lands under [`spec-driven-development.md`](spec-driven-development.md) and merges before the prep PR, and it updates the "current as of" date on the Why Podium page. A check that finds nothing stale is recorded in the prep PR description. A PATCH release skips this step.

## Before every release

Check the embedded public-good Sigstore trusted root (spec §4.7.11) with `go run ./tools/sigstoreroot -check`. A release binary counts the age of that root from its build date, so the root must be the current target of the Sigstore TUF repository when the tag is built. When the check reports that `pkg/sign/embedded/public-good.trusted_root.json` differs, run `go run ./tools/sigstoreroot` and land the changed file in its own PR before the prep PR. The prep PR does not carry it. The `sigstore-root` workflow runs the same check on each prep PR whose head branch is `release/*` and weekly against `main`, and the release workflow runs it again on the tag, retrying a failed fetch twice.

## Preparing the release PR

1. Branch from `main`: `git checkout -b release/X.Y.Z`.
2. Bump `internal/buildinfo/buildinfo.go` `Version` to `X.Y.Z`, and set `version` and `appVersion` in `deploy/helm/podium/Chart.yaml` to `X.Y.Z`. On a MINOR or MAJOR bump, also set the release series in the status lines of `README.md` and `docs/about/status.md` to `X.Y.x`.
3. Review the built-in client minimums in `pkg/clientfloor/builtin.go` against the release's breaking changes. For each of `cli`, `mcp`, and `sdk`, list the changes in the merged diff since the previous tag that make a client of an earlier release fail or behave wrongly against this registry: a removed or changed endpoint, a removed or changed wire member, a delivery-record or signature change, or a newly refused request. Set the built-in minimum of that client name to the oldest release that handles them, or leave it absent when nothing breaks. Set a minimum equal to the release being prepared in the prep commit, with the version bump, because an untagged build reports the previous release's version and the registry would refuse the clients built from the same source. The prep of a pre-release such as `vX.Y.Z-rc.1` sets that minimum to the pre-release version, `X.Y.Z-rc.1`, because Semantic Versioning orders it below `X.Y.Z` and a minimum of `X.Y.Z` would refuse the pre-release's own clients; the prep of the release sets it to `X.Y.Z`. `TestBuiltinMinimums_TrackTheRelease` fails when a built-in minimum is above `buildinfo.Version`. State the built-in minimums of the release in the release's section of `docs/deployment/operations/upgrade-notes.md`, including when they are unchanged. A raised minimum is a backward-incompatible change and needs its own `CHANGELOG.md` entry.
   In the same step, review the rollback floor in `pkg/store/rollback_floor.go` against the merged diff since the previous tag, the release's `CHANGELOG.md` entries, and its upgrade notes. When the release adds a key migration or a stored-value rewrite, `RollbackFloor` and `FloorLevel` both name the version being prepared. When it changes only the form in which the store holds a value, `RollbackFloor` names the earliest version that reads the new form. When the release first reads a stored form that a later release will write, `FloorLevel` names the version being prepared. Otherwise both keep the values of the previous release. Fix a value the release's changes do not match in the prep commit, because a release that ships the previous floor records it, and a rollback below the new floor over a store the release rewrote is then not refused. State the release's floor in its upgrade notes. `TestRollbackFloor_BuildValues` checks only that the floor does not exceed the floor level.
4. Add a `CHANGELOG.md` entry:
   - Insert a `## [X.Y.Z] - YYYY-MM-DD` section below `## [Unreleased]`, dated the release day.
   - Update the `[Unreleased]` compare link to `compare/vX.Y.Z...HEAD`.
   - Add the `[X.Y.Z]: https://github.com/lennylabs/podium/releases/tag/vX.Y.Z` reference link.
   - Group entries under `Added`, `Changed`, `Fixed`, `Removed`, and `Documentation`. Cover user-facing changes, and omit test-only and CI-only changes.
   - Summarize the `[Unreleased]` entries into the release section rather than moving them verbatim. The entries accumulate one per pull request, so a release collects several entries for one feature, follow-up fixes to work that never shipped, and implementation detail. The summary follows these rules:
     - Keep everything a user or an operator acts on or observes: backward-incompatible changes, removals, new and changed configuration with its defaults, startup refusals, new error codes, security fixes, upgrade and rollback steps, and each new capability at the level of what it does.
     - Merge the entries that describe one feature into one entry, and fold a fix to a feature the previous release did not ship into that feature's entry. A fix to unreleased work is not a `Fixed` entry.
     - Drop implementation detail a reader cannot observe, intermediate behavior that never shipped, and detail the documentation already states. Link the documentation page or the upgrade notes section that carries the detail.
     - Cite no spec sections, per the specification references rule in [`doc-style.md`](doc-style.md#specification-references). An entry names no section number, such as `(§7.3.1)` or `spec §4.7.11`, because the documentation site reproduces each released section. Where a reader needs more detail, link the documentation page or the upgrade notes section that carries it. This applies to the `[Unreleased]` entries a pull request adds as well as to the release summary.
     - Check the summary against the unreleased entries before committing: every dropped sentence is redundant with another entry, unobservable, or stated on a linked page. The upgrade notes keep the operational detail the summary leaves out.
   - Match the `## [X.Y.Z] - YYYY-MM-DD` header format exactly. The release workflow extracts this section verbatim as the GitHub Release body, so a malformed header drops the release notes.
5. Clear the markers that name `X.Y.Z` as unreleased:
   - Retitle the `## X.Y.Z (unreleased)` heading of `docs/deployment/operations/upgrade-notes.md` to `## X.Y.Z`, and delete the sentence under it that names the previous release as the current one.
   - Point every `docs/_redirects.yaml` entry that targets the old heading's anchor, such as `upgrade-notes#XYZ-unreleased`, at the new anchor, such as `upgrade-notes#XYZ`. The anchor drops the dots of the version.
   - Rewrite or delete any other note that describes `X.Y.Z` behavior as unreleased or as behavior on `main`.

   This command lists the markers:

   ```bash
   grep -rnIi -e 'unreleased' -e 'current release is' docs README.md spec site/src test
   ```

   The matches in `docs/about/changelog.md` describe the `Unreleased` section of `CHANGELOG.md` and stay. Every other match is a marker to clear.
6. Confirm `go build ./...`, `go test ./internal/buildinfo/`, and `go test ./test/chart/` pass.
7. Commit as `chore(release): prep vX.Y.Z` with a DCO sign-off (`git commit -s`). The prep commit touches only `CHANGELOG.md`, `internal/buildinfo/buildinfo.go`, `deploy/helm/podium/Chart.yaml`, `pkg/clientfloor/builtin.go` when step 3 changes a minimum, `pkg/store/rollback_floor.go` when step 3 corrects a floor value, and the pages and redirects that steps 3 and 5 change, plus `README.md` and `docs/about/status.md` on a MINOR or MAJOR bump.
8. Open a PR with base `main`. Let CI pass before merging, including `codecov/patch`, which reports separately from the test lanes and lands after them. See the Codecov section of [`test-coverage.md`](test-coverage.md) for how to read it.

## Tagging the release

After the prep PR merges to `main`:

```bash
git checkout main && git pull
git tag -a vX.Y.Z -m "vX.Y.Z"
git push origin vX.Y.Z
```

The tag push triggers `.github/workflows/release.yml`. A `validate-tag` job rejects any tag whose commit is not reachable from `main` or a `release/*` branch, so tag from one of those branches. A `release-keys` job compares the AWS KMS release signing keys with the public keys committed under `docs/assets/release-keys/`, and every publish job waits on it, so a release whose keys are unset, placeholders, or mismatched publishes nothing. Once the test battery passes, the workflow refuses a binary built with the `podiumtest` tag, attests each binary with `actions/attest-build-provenance`, signs `SHA384SUMS` over the binaries, the archives, and the container image digest with the ML-DSA-87 and ECDSA P-384 KMS keys (the workflow that `podium attest init` writes verifies the binary it installs against the attestation, with the exact identity of `release.yml` at the tag, and against the P-384 signature), and publishes the cross-compiled binaries and the signature files to the GitHub Release, the wheel and sdist to PyPI, the npm package, and the container image to ghcr.io. [`RELEASING.md`](../../RELEASING.md#release-signing-keys) describes the signing keys and their setup.

Push the tag after the prep PR merges, against the merged commit on `main`. The prep PR itself carries no tag.

The `v*` tags of lennylabs/podium are protected by a tag ruleset that limits their creation, update, and deletion to the maintainers. The binary attestations name `release.yml@refs/tags/vX.Y.Z` as their identity, so anyone who could push such a tag could obtain an attestation that the workflow of `podium attest init` accepts. Keep the ruleset in place.

## Patch releases

A patch release branches from the released tag rather than from `main`, so unfinished `main` work does not ship with the fix:

```bash
git checkout -b release/X.Y.x vX.Y.Z
# land the fix, review the built-in client minimums and the rollback floor (step 3),
# bump buildinfo.Version and Chart.yaml, add the CHANGELOG entry
git add <the fix's files> internal/buildinfo/buildinfo.go deploy/helm/podium/Chart.yaml CHANGELOG.md
git commit -s -m "chore(release): prep vX.Y.Z+1"
git push origin release/X.Y.x
# open the PR, merge it, then tag vX.Y.Z+1 from release/X.Y.x
```

Merge the fix back into `main` when it is not already there. When the patch release raised `RollbackFloor` or `FloorLevel` in `pkg/store/rollback_floor.go`, the merge back raises them on `main` to at least the patch release's values, so the next release does not refuse the stores the patch release wrote. When a later series has already shipped, every later series that operators may upgrade to needs its own patch release with the raised values, because a shipped release refuses the stores the patch release wrote, and the patch release's upgrade notes name the releases an operator can upgrade to from it.

A patch release reviews the built-in client minimums in `pkg/clientfloor/builtin.go` and the rollback floor in `pkg/store/rollback_floor.go` as step 3 of the prep PR states. A fix normally leaves both unchanged, and the release's upgrade notes still state them. A fix that adds a key migration or a stored-value rewrite makes the patch release its own rollback floor.

The branch carries the embedded Sigstore trusted root of the old tag, which the release workflow refuses once it is not current. Run `go run ./tools/sigstoreroot -check` on `release/X.Y.x`, and when it fails, cherry-pick the commit that refreshed `pkg/sign/embedded/public-good.trusted_root.json` on `main` onto `release/X.Y.x` before the prep commit, or run `go run ./tools/sigstoreroot` there and commit the result on its own. The `sigstore-root` workflow checks each pull request into a `release/*` branch.

## Before tagging a signing-path release

When the release diff touches `pkg/sign` or the `SignatureProvider` contract, run the Sigstore live smoke against the staging instance first. The release gate does not run it. The procedure is in `RELEASING.md`.

## Where these rules apply

- The prep PR of a MINOR or MAJOR release, for the comparison re-check.
- Every release, for the check of the embedded Sigstore trusted root.
- A change to the `Version` constant in `internal/buildinfo/buildinfo.go`, to the version fields of `deploy/helm/podium/Chart.yaml`, or to the release series in the status lines of `README.md` and `docs/about/status.md`.
- A change to the built-in client minimums in `pkg/clientfloor/builtin.go`.
- A change to `RollbackFloor` or `FloorLevel` in `pkg/store/rollback_floor.go`.
- A new `CHANGELOG.md` release section.
- A documentation page or redirect that names the release being prepared as unreleased.
- A `vX.Y.Z` tag push.

## Escape hatches

- An unscheduled release that must ship before the next planned one follows the patch-release path from the most recent tag, or an unscheduled MINOR bump from `main`. `RELEASING.md` records both.
- A pre-release uses a suffix that semver orders before the plain version (`X.Y.Z-rc.1`). The release workflow marks a hyphenated tag as a prerelease automatically.

## Maintenance

When the release workflow or the version locations change, update this rule and `RELEASING.md` together.
