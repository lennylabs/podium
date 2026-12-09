# Releasing Podium

Maintainer-facing notes for cutting a Podium release.

One-time setup steps (PyPI and npm trusted publishing, GHCR access) live in [`OPERATIONS.md`](OPERATIONS.md). The release signing keys are set up as [Release signing keys](#release-signing-keys) describes. The release workflow assumes those are in place.

> [!IMPORTANT]
> **Required before merge.** The release public keys committed under `docs/assets/release-keys/` are placeholders, marked on the line before each PEM block, until the owner creates the AWS KMS keys and the IAM role and replaces them, as [Release signing keys](#release-signing-keys) describes. The release workflow refuses to sign, and so publishes nothing, while a committed key is a placeholder. Remove this note in the commit that replaces the placeholders.

## Versioning

Podium follows [Semantic Versioning](https://semver.org/spec/v2.0.0.html): `MAJOR.MINOR.PATCH`.

- **MAJOR**: incompatible change to a public surface (CLI flags, HTTP API, manifest schema, SPI signature).
- **MINOR**: backward-compatible addition.
- **PATCH**: backward-compatible fix.

Pre-1.0, the convention loosens: breaking changes can land in MINOR bumps (`0.1.0 → 0.2.0`). Hold the major-bump-on-break rule once `1.0.0` ships.

### Pre-release suffixes

Versions in flight carry a suffix that semver orders before the plain version:

```
0.2.0-dev  <  0.2.0-alpha.1  <  0.2.0-rc.1  <  0.2.0
```

`main` always carries the `-dev` suffix for the next planned release. A plain `go build` on `main` produces a binary that prints, for example, `podium 0.2.0-dev`, which is recognizably unreleased.

## Where the version lives

| Place | Notes |
|:--|:--|
| `internal/buildinfo/buildinfo.go` | Default `Version` constant. Source of truth when no ldflags are passed. **Needs a manual edit per release.** |
| `deploy/helm/podium/Chart.yaml` | `version` and `appVersion`, both equal to `buildinfo.Version`. The chart's default image tag is `appVersion`, and the release pushes the registry image as `ghcr.io/lennylabs/podium-server` tagged `vX.Y.Z`, `X.Y.Z`, and `latest`, so a chart at the released version installs the released image. `TestChart_VersionTracksTheRelease` fails when the chart and `buildinfo.Version` disagree. **Needs a manual edit per release, in the same commit as `buildinfo.go`.** |
| `README.md`, `docs/about/status.md` | The release series (`X.Y.x`) in the status line. `TestStatusPages_NameTheCurrentReleaseSeries` fails when a series on either page differs from the series of a release `buildinfo.Version`; it skips a `-dev` version. **Needs a manual edit on a MINOR or MAJOR bump.** |
| `pkg/store/rollback_floor.go` | `RollbackFloor` and `FloorLevel`, the release's rollback floor and floor level. A start, `layer-keys migrate`, `sign-stored-rows`, and `podium admin migrate-to-standard` on its target record the floor in the store, and every open of the store checks the recorded floors against the floor level. They do not track `buildinfo.Version`: the pull request that adds a key migration or a stored-value rewrite sets both to the version of the release that will ship it, a pull request that changes only a stored form sets `RollbackFloor` to the earliest version that reads the new form, and the release that first reads a form a later release will write sets `FloorLevel` to its own version. `TestRollbackFloor_BuildValues` fails when the floor exceeds the floor level. **No edit in the prep commit** unless the step 3 review finds a value the release's changes do not match. |
| `sdks/podium-py/pyproject.toml` | Marks the version as dynamic; setuptools-scm derives it from the git tag. **No manual edit per release.** |
| `sdks/podium-ts/package.json` | Permanent `"0.0.0-dev"` placeholder. The release workflow rewrites it from the git tag before `npm publish`. **No manual edit per release.** |
| Git tag | Authoritative for a release: `vX.Y.Z`. Drives the Go binary version (the release workflow injects the tag into `buildinfo.Version` with `-ldflags`), the Python wheel version (via setuptools-scm), and the npm package version (via the workflow's `npm version` step). |
| `Makefile` `build` target | Injects the `git describe --tags --dirty --always` output into the binary via `-ldflags`, as a Semantic Versioning version without the leading `v` and with the commits since the tag as build metadata, such as `0.8.0+3.gabc1234`. |

The two SDKs are fully tag-driven; only `buildinfo.go` and `Chart.yaml` require a manual edit per release, plus the status-line release series on a MINOR or MAJOR bump. The Go default is in source code so a plain `go build` on `main` still reports a recognizable `0.X.Y-dev` even when no ldflags are passed.

## Cutting a release

1. **Pick the version.** Walk the CHANGELOG and the merged diff since the previous tag. Decide MAJOR, MINOR, or PATCH.

   On a MINOR or MAJOR bump, re-verify the product comparison in spec §1.5 and in `docs/getting-started/why-podium.md` first: each listed product's name, availability, and stated capabilities, plus new products in the covered categories. A correction to §1.5 lands under `.claude/rules/spec-driven-development.md` and merges before the prep PR. `.claude/rules/release-process.md` states the full check.

   Run `go run ./tools/sigstoreroot -check` as well. When it reports that the embedded public-good Sigstore trusted root is not current, run `go run ./tools/sigstoreroot` and land the changed `pkg/sign/embedded/public-good.trusted_root.json` in its own pull request before the prep PR. A release binary counts the age of that root from its build date (§4.7.11), so the release workflow refuses a tag whose embedded root differs from the current TUF target. The `sigstore-root` workflow runs the same check on each prep PR whose head branch is `release/*` and weekly against `main`, and `.claude/rules/release-process.md` carries the same step. The reviewer of a pull request that changes the embedded root compares each certificate authority, timestamp authority, transparency log, and certificate transparency log key that the change adds or removes with Sigstore's announcements of key rotations, and records the comparison in the review. The TUF refresh that wrote the file verifies it against the TUF root keys, so the comparison is the check that remains if those keys were compromised.

2. **Bump the Go default version and the chart** (drop the `-dev` suffix):
   - `internal/buildinfo/buildinfo.go`: `Version = "0.2.0"`.
   - `deploy/helm/podium/Chart.yaml`: `version: 0.2.0` and `appVersion: 0.2.0`.
   - On a MINOR or MAJOR bump, the status lines of `README.md` and `docs/about/status.md`: `0.2.x`.

   The two SDKs need no edit at this step — setuptools-scm and the release workflow's `npm version` step will derive `0.2.0` from the tag.

3. **Review the built-in client minimums.** Check `pkg/clientfloor/builtin.go` against the release's breaking changes. A built-in minimum for `cli`, `mcp`, or `sdk` names the oldest client release that works correctly against this registry. Raise it when the merged diff since the previous tag removes or changes an endpoint, a wire member, or the delivery record that an older client uses, and otherwise leave it as it is; an absent minimum admits every release. Record the minimums in the release's upgrade notes. Set a built-in minimum equal to the release being prepared in the prep commit with the version bump, because an untagged build reports the previous release's version, and the registry would refuse the clients built from the same source. The prep of a pre-release such as `vX.Y.Z-rc.1` sets that minimum to the pre-release version, `X.Y.Z-rc.1`, because Semantic Versioning orders it below `X.Y.Z` and a minimum of `X.Y.Z` would refuse the pre-release's own clients. The prep of the release sets it to `X.Y.Z`. `TestBuiltinMinimums_TrackTheRelease` fails when a built-in minimum is above `buildinfo.Version`, and from 0.8.0 on when the `cli`, `mcp`, or `sdk` minimum is below 0.8.0 or, for a 0.8.0 pre-release, below that pre-release, because the registry serves no delivery record version 2, which the clients before 0.8.0 receive. An operator can raise a minimum with `PODIUM_CLIENT_MIN_VERSIONS` and cannot lower it, so a built-in minimum set too high cannot be worked around without a new release. `.claude/rules/release-process.md` states the full step.

   **Review the rollback floor** in the same step. Check `pkg/store/rollback_floor.go` against the merged diff since the previous tag, the release's `CHANGELOG.md` entries, and its upgrade notes. When the release adds a key migration or a stored-value rewrite, `RollbackFloor` and `FloorLevel` both name the version being prepared. When it changes only the form in which the store holds a value, `RollbackFloor` names the earliest version that reads the new form. When the release first reads a stored form that a later release will write, `FloorLevel` names the version being prepared. Otherwise both keep the values of the previous release. A pull request that added such a change and left the constants unchanged is fixed in the prep commit, because a release that ships the previous floor records it, and a rollback below the new floor over a store the release rewrote is then not refused. State the release's floor in its upgrade notes. `TestRollbackFloor_BuildValues` checks only that the floor does not exceed the floor level, so this review is the check that the values are right.

4. **Update `CHANGELOG.md`.** Summarize the unreleased section into a dated header `## [0.2.0] - YYYY-MM-DD`, and add the compare link at the bottom. The summary keeps everything a user or an operator acts on or observes (breaking changes, removals, configuration and defaults, startup refusals, error codes, security fixes, and upgrade and rollback steps), merges the entries for one feature, folds fixes to unreleased work into the feature they fix, and drops unobservable detail in favor of a link to the documentation. `.claude/rules/release-process.md` states the full rules and the check against the unreleased entries.

5. **Clear the "unreleased" markers for the version.** Retitle `## 0.2.0 (unreleased)` in `docs/deployment/operations/upgrade-notes.md` to `## 0.2.0` and delete the sentence that names the previous release as current, point each `docs/_redirects.yaml` entry that targets `upgrade-notes#020-unreleased` at `upgrade-notes#020`, and rewrite any other note that calls the version's behavior unreleased. `grep -rnIi -e 'unreleased' -e 'current release is' docs README.md spec site/src test` lists them; the matches in `docs/about/changelog.md` stay. `.claude/rules/release-process.md` states the full step.

6. **Commit, tag, push.**
   ```bash
   git commit -am "Release v0.2.0"
   git tag -a v0.2.0 -m "v0.2.0"
   git push origin main
   git push origin v0.2.0
   ```

7. **CI builds and publishes.** The release workflow builds the Go binaries with the tag, `v0.2.0`, injected into `buildinfo.Version`, `python -m build` (under setuptools-scm) for the Python wheel, and `npm version --no-git-tag-version 0.2.0 && npm publish` for the TS SDK. All three report `0.2.0`. The workflow publishes binaries to GitHub Releases, the wheel + sdist to PyPI, the npm package, and the container image to ghcr.io.

8. **Open the next development cycle.** On `main`, bump the Go default and the chart:
   - `buildinfo.go`: `Version = "0.3.0-dev"`.
   - `Chart.yaml`: `version: 0.3.0-dev` and `appVersion: 0.3.0-dev`.

   Commit as `Begin 0.3.0 development`. Both SDKs pick up the next dev version automatically (`0.2.1.dev<N>+g<sha>` for Python from setuptools-scm; `0.0.0-dev` is the permanent TS local placeholder).

## Patch releases

A patch release branches from the released tag, not from `main`:

```bash
git checkout -b release/0.2.x v0.2.0
# cherry-pick or land the fix
# review the built-in client minimums and the rollback floor (step 3)
# bump to 0.2.1 in the four version files
git commit -am "Release v0.2.1"
git tag -a v0.2.1 -m "v0.2.1"
git push origin release/0.2.x
git push origin v0.2.1
```

The `main` line continues toward `0.3.0` independently. Merge the fix back into `main` if it isn't already there. When the patch release raised `RollbackFloor` or `FloorLevel` in `pkg/store/rollback_floor.go`, the merge back raises them on `main` to at least the patch release's values, so the next release does not refuse the stores the patch release wrote. When a later series has already shipped, every later series that operators may upgrade to needs its own patch release with the raised values, because a shipped release refuses the stores the patch release wrote, and the patch release's upgrade notes name the releases an operator can upgrade to from it.

A patch release reviews the built-in client minimums in `pkg/clientfloor/builtin.go` and the rollback floor in `pkg/store/rollback_floor.go` as step 3 describes. A fix normally leaves both unchanged, and the release's upgrade notes still state them. A fix that adds a key migration or a stored-value rewrite makes the patch release its own rollback floor.

The patch branch carries the embedded Sigstore trusted root of the old tag, and the release workflow refuses a tag whose embedded root is not current. Run `go run ./tools/sigstoreroot -check` on `release/0.2.x`, and when it fails, cherry-pick the commit that refreshed `pkg/sign/embedded/public-good.trusted_root.json` on `main` onto `release/0.2.x` before the prep commit, or run `go run ./tools/sigstoreroot` there and commit the result on its own. The `sigstore-root` workflow checks each pull request into a `release/*` branch.

## What CI does on a tag

A push of `vX.Y.Z` triggers the release workflow. A `validate-tag` job runs first and rejects tags whose commit is not reachable from `main` or any `release/*` branch — a safety net that prevents publishing from a feature branch or stale fork.

Once that gate passes, the test jobs run in parallel and every publish job lists all of them in `needs:`, so a single failure blocks every artifact:

| Job | Covers |
|:--|:--|
| `go` | Full Go suite: `make lint`, `make speccov-drift`, `make matrix-audit`, `make test`, `make coverage-budget`. It first runs `go run ./tools/sigstoreroot -check`, which fails when the embedded public-good Sigstore trusted root differs from the current target of the Sigstore TUF repository. |
| `python` | `pytest` against `sdks/podium-py` on `cryptography` 48 or later, which runs the ML-DSA-87 tests, then the delivery-check tests again on `cryptography` 47, which has no ML-DSA-87 and exercises the runtime refusal. |
| `typescript` | `vitest` against `sdks/podium-ts` on Node 22, which has no ML-DSA-87: the ML-DSA-87 tests skip and the runtime refusal runs. |
| `typescript-mldsa` | `vitest` against `sdks/podium-ts` on Node 24.15.0 or later, which runs the ML-DSA-87 tests. |
| `postgres` | Live `pkg/store` and `pkg/vector` against a `pgvector/pgvector:pg16` service container. |
| `s3` | Live `pkg/objectstore` against a MinIO service container. |

Once every test job passes, the workflow:

1. Cross-compiles the binaries for `linux/{amd64,arm64}`, `darwin/arm64`, and `windows/amd64`, refuses a binary whose build settings carry the `podiumtest` tag or that accepts its hidden test flag, and attests each binary with `actions/attest-build-provenance`. The build job alone holds `id-token: write` and `attestations: write` for that step. The workflow that `podium attest init` writes installs a release binary only after `gh attestation verify <file> --repo lennylabs/podium --cert-identity https://github.com/lennylabs/podium/.github/workflows/release.yml@refs/tags/vX.Y.Z --cert-oidc-issuer https://token.actions.githubusercontent.com --deny-self-hosted-runners` accepts it. That identity trusts whoever can push a `v*` tag of lennylabs/podium, because the release workflow runs on any such tag, so the `v*` tags are protected by a tag ruleset that restricts their creation, update, and deletion to the maintainers. The same workflow also verifies the release's ECDSA P-384 signature over `SHA384SUMS`, with the P-384 release key it carries, and the binary's line in that file. A release whose binaries lack attestations, or that publishes no signed `SHA384SUMS`, cannot be installed by that workflow; `MinInstallVersion` in `pkg/attest/ghactions/workflow.go` names the first release with both, 0.9.0.
2. Builds and pushes multi-arch container images to `ghcr.io/lennylabs/podium-server`.
3. Writes `SHA384SUMS` over the binaries, the archives, and `podium-server-image.txt`, which names the container image by its manifest digest, and signs it with the ML-DSA-87 and ECDSA P-384 keys in AWS KMS (the `sign` job). [Release signing keys](#release-signing-keys) describes the keys, the preflight that runs first, and what a signing failure leaves published.
4. Creates a GitHub Release named `vX.Y.Z` with the CHANGELOG section as the body, the binaries, the archives, and the signature files. Pre-release tags (with a hyphen) are marked accordingly.
5. Publishes `podium-sdk` (the PyPI distribution name; imports as `podium`) via Trusted Publishing, after the `sign` job.
6. Publishes `@lennylabs/podium-sdk` to npm with provenance, after the `sign` job.

The same test jobs (minus the coverage budget and matrix audit, which are advisory) also run on `nightly.yml` against `main` at 03:00 UTC. A green nightly is the strongest signal that a release-from-`main` will succeed.

The workflow lives in `.github/workflows/release.yml`.

### Publish credentials and partial publishes

The publish jobs authenticate as follows:

| Job | Credential | Expires |
|:--|:--|:--|
| `publish-py` | PyPI Trusted Publishing through the job's OIDC token and the `pypi` environment. No secret is stored. | No |
| `publish-ts` | npm trusted publishing through the job's OIDC token. The trusted publisher of `@lennylabs/podium-sdk` names `lennylabs/podium` and `release.yml`. No secret is stored. | No |
| `container` | The workflow's built-in `GITHUB_TOKEN`. | No |
| `release-keys`, `sign` | The AWS IAM role that `RELEASE_SIGNING_AWS_ROLE_ARN` names, assumed through the job's OIDC token. No secret is stored. | No |
| `publish-tap-bucket` | Repository secret `TAP_BUCKET_TOKEN`, a fine-grained personal access token with `contents: write` on `lennylabs/homebrew-tap` and `lennylabs/scoop-bucket`. | When created with an expiration date |

A `publish-ts` failure with `npm error code E404` on the `PUT https://registry.npmjs.org/@lennylabs%2fpodium-sdk` request means npm did not accept the job's credential: npm reports an authorization failure as a missing package, and it logs the failed OIDC token exchange only at `--loglevel verbose`. The causes are a trusted publisher that expired before its first publish, one whose allowed actions omit `npm publish`, one that names another repository or workflow file, and a job without `id-token: write`. `npm trust list @lennylabs/podium-sdk` shows the configuration. A trusted publisher cannot be edited, so revoke it, create a new one as `OPERATIONS.md` describes, and re-run the job within 2 days.

**Check the trusted publisher before tagging.** Until the first release has published through trusted publishing, the trusted publisher must be created within the 2 days before the tag is pushed. After that first publish it does not expire.

The publish selects the npm dist-tag from the version: `next` for a pre-release, `latest` for a version above the published `latest`, and `release-X.Y` for a patch to an older series. Move a dist-tag afterwards with `npm dist-tag add @lennylabs/podium-sdk@X.Y.Z <tag>`.

**Check the tap token before tagging.** `TAP_BUCKET_TOKEN` is the one publish credential that can expire. Confirm on the GitHub token settings page that it expires after the planned release date. `gh secret list` shows when each repository secret was last updated, which identifies the token in use.

**Recover from a partial publish.** `publish-py` and `publish-ts` run independently after the `sign` job, so one registry can hold the new version while the other still holds the previous one. Neither registry accepts a second upload of a version it already holds: PyPI rejects a file name it has already received, and npm rejects a version that was ever published, including an unpublished one. A re-run of the whole workflow therefore fails again on the job that already succeeded. The workflow has no `workflow_dispatch` trigger, so the recovery is a re-run of the failed jobs in the original tag run:

1. Fix the cause. For a trusted publisher that expired or does not match, revoke it and create a new one on npmjs.com. For an expired `TAP_BUCKET_TOKEN`, generate a new token and store it with `gh secret set TAP_BUCKET_TOKEN`. A re-run reads the current configuration and secret values.
2. Re-run only the failed jobs of the release run with `gh run rerun <run-id> --failed`, or a single job with `gh run rerun <run-id> --job <job-id>`. `gh run view <run-id> --json jobs` lists the job IDs. GitHub accepts re-runs for 30 days after the original run.
3. Confirm that both registries report the version, for example with `npm view @lennylabs/podium-sdk version` and the project page at `https://pypi.org/project/podium-sdk/`.

When the failure requires a change to the package contents rather than a credential, the failed registry cannot receive the same version with different contents. Cut a patch release instead, so both registries carry the next version.

### Release signing keys

Each release publishes `SHA384SUMS` with an ML-DSA-87 signature (`SHA384SUMS.ml-dsa-87.sig`) and an ECDSA P-384 signature (`SHA384SUMS.p384.sig`). [Verifying a release](docs/deployment/operations/verifying-releases.md) is the user-facing description. AWS KMS holds both private keys, and the release workflow reaches them through GitHub OIDC federation, so the tag-triggered workflow signs without a stored secret. `scripts/release-sign.sh` drives the KMS calls and `tools/releasesig` computes and checks the files.

The public halves are committed in two places, which a test keeps identical:

- `docs/assets/release-keys/podium-release-ml-dsa-87.pem` and `docs/assets/release-keys/podium-release-p384.pem`, which the documentation site publishes.
- `pkg/attest/ghactions/release-p384.pem`, a copy of the P-384 key that the workflow of `podium attest init` carries, so a binary built from the commit writes workflows that check releases under that key.

**The preflight.** The `release-keys` job runs after `validate-tag` and before every publish job. It fetches the public half of each KMS key and compares it with the committed key, and it fails when a repository variable is unset, when a committed key is a placeholder, or when a KMS key differs from the committed one. The `container`, `publish-py`, `publish-ts`, and `sign` jobs wait on it, so a release with missing or mismatched keys publishes nothing. The `sign` job repeats the comparison, signs, and verifies both signatures and every asset against the committed keys before the `release` job uploads the files.

**A signing failure after the preflight.** The `container` job pushes the image before the `sign` job runs, because `SHA384SUMS` names the image's manifest digest. The `release`, `publish-py`, and `publish-ts` jobs wait on `sign`, and `publish-tap-bucket` waits on `release`. A `sign` failure, such as a failed `kms:Sign` call or a signature that does not verify against the committed keys, therefore leaves the image pushed to `ghcr.io/lennylabs/podium-server` under the tags `vX.Y.Z`, `X.Y.Z`, and `latest`, and publishes nothing else: no GitHub Release, no PyPI or npm package, and no tap or bucket update. Fix the cause and re-run the failed jobs of the original tag run with `gh run rerun <run-id> --failed`; the re-run signs the digest of the image already pushed and then publishes the rest. To abandon the release instead, delete the `vX.Y.Z` and `X.Y.Z` image versions from the package page and point `latest` back at the previous release's image, for example with `docker buildx imagetools create -t ghcr.io/lennylabs/podium-server:latest ghcr.io/lennylabs/podium-server:<previous X.Y.Z>`, so no tag names an image that `SHA384SUMS` does not cover.

**One-time setup.**

1. In AWS KMS, create two asymmetric signing keys in one region: key spec `ML_DSA_87` and key spec `ECC_NIST_P384`, each with key usage `SIGN_VERIFY`.
2. Create an IAM OIDC identity provider for `https://token.actions.githubusercontent.com` with the audience `sts.amazonaws.com`, if the account has none.
3. Create an IAM role whose trust policy admits `sts:AssumeRoleWithWebIdentity` from that provider when `token.actions.githubusercontent.com:aud` is `sts.amazonaws.com` and `token.actions.githubusercontent.com:sub` matches `repo:lennylabs/podium:ref:refs/tags/v*`. Grant the role `kms:GetPublicKey` and `kms:Sign` on the two keys and nothing else.
4. Set the repository variables (Settings, Secrets and variables, Actions, Variables): `RELEASE_SIGNING_AWS_ROLE_ARN`, `RELEASE_SIGNING_AWS_REGION`, `RELEASE_SIGNING_ML_DSA_KEY_ID`, and `RELEASE_SIGNING_P384_KEY_ID`. The key IDs take a key ID or a key ARN.
5. Write each public key as PEM, with `aws kms get-public-key --key-id <id> --query PublicKey --output text | base64 -d | openssl pkey -pubin -inform DER -out <file>` (OpenSSL 3.5 or later for the ML-DSA-87 key), over the placeholder files: `docs/assets/release-keys/podium-release-ml-dsa-87.pem`, `docs/assets/release-keys/podium-release-p384.pem`, and `pkg/attest/ghactions/release-p384.pem`. The files hold the PEM block alone, with no placeholder line.
6. Regenerate the golden workflows, which carry the P-384 key, with `UPDATE_GOLDEN=1 go test ./pkg/attest/ghactions/`, replace the key block in the two install steps of the workflow that `docs/signing-and-attestation/authors/github-actions.md` shows, and run `go test ./tools/releasesig/ ./pkg/attest/ghactions/ ./test/e2e/ -run 'Release|AttestInit'`.
7. Run `scripts/release-sign.sh check-keys` with the four variables exported and AWS credentials that may read the keys. It prints one `matches` line per key.

**Changing a key.** Replace the committed public key in the same pull request that changes the repository variable. A workflow that an earlier `podium attest init` wrote installs the release that wrote it, which the earlier key signed, so it keeps working. A workflow written by a binary with the new key checks releases under the new key.

### Sigstore live tests are manual

`pkg/sign/sigstore_live_test.go` is a Tier 2 suite the release gate does not run. The single test in it is `TestSigstoreKeyless_LiveSmoke`. The release gate runs the mocked `pkg/sign/sigstore_test.go` suite over bundles that `internal/testharness/sigstoreharness` generates (round-trip, tampered hash, foreign trust root, Fulcio and timestamp-authority outage, identity and issuer mismatch, a timestamp, inclusion proof, or checkpoint that does not verify, an entry that does not bind the bundle, and certificate validity at the timestamp time), and the release gate also runs `pkg/sign/keyless_samples_test.go`, which verifies a real staging signature offline, so the signing logic is covered between manual runs; the live smoke adds end-to-end coverage of a Fulcio certificate, an RFC 3161 timestamp from the staging timestamp authority, and a Rekor v2 inclusion proof and checkpoint from a running Sigstore instance.

**Decision: keep the live smoke manual and documented.** A credentialed CI lane is not wired. The live test gates on an ambient OIDC token (`PODIUM_SIGSTORE_OIDC_TOKEN`) that the configured Fulcio issuer accepts. A CI lane would have to mint a GitHub Actions OIDC token and bind it as a trusted issuer on the Fulcio instance, and even the staging instance writes each signed artifact into a public transparency log. The staging-lane option is recorded below as a follow-up the maintainer can opt into.

**Cadence.** Run the live smoke manually before any release whose diff touches `pkg/sign` or the `SignatureProvider` contract. For releases that do not touch the signing path, the mocked suite in `pkg/sign/sigstore_test.go` is sufficient.

Point the manual run at the Sigstore staging instance (`fulcio.sigstage.dev`, the staging Rekor v2 shard, and `timestamp.sigstage.dev`) rather than production. Staging is free and keeps the public production transparency log clean. The test skips unless `PODIUM_SIGSTORE_FULCIO_URL`, `PODIUM_SIGSTORE_REKOR_URL`, `PODIUM_SIGSTORE_TSA_URL`, `PODIUM_SIGSTORE_OIDC_TOKEN`, `PODIUM_SIGSTORE_TRUSTED_ROOT_FILE`, `PODIUM_SIGSTORE_CERT_IDENTITY`, and `PODIUM_SIGSTORE_CERT_OIDC_ISSUER` are all set.

```bash
export PODIUM_SIGSTORE_FULCIO_URL=https://fulcio.sigstage.dev
export PODIUM_SIGSTORE_REKOR_URL=<the staging Rekor v2 shard URL from the staging signing_config>
export PODIUM_SIGSTORE_TSA_URL=https://timestamp.sigstage.dev/api/v1/timestamp
export PODIUM_SIGSTORE_OIDC_TOKEN=$(gcloud auth print-identity-token)   # or any IdP the staging issuer accepts
export PODIUM_SIGSTORE_TRUSTED_ROOT_FILE=/path/to/sigstage-trusted_root.json
export PODIUM_SIGSTORE_CERT_IDENTITY=<the email or URI SAN the token's identity receives>
export PODIUM_SIGSTORE_CERT_OIDC_ISSUER=<the issuer Fulcio records in the certificate>
go test ./pkg/sign/... -count=1 -v -run TestSigstoreKeyless_LiveSmoke
```

`PODIUM_SIGSTORE_CERT_OIDC_ISSUER` names the issuer Fulcio writes into the certificate, which is not always the issuer of the token. The staging login provider at `https://oauth2.sigstage.dev/auth` federates upstream identity providers, and for a token obtained through it Fulcio records the upstream issuer: a Google login yields `https://accounts.google.com`. A token minted directly by an issuer Fulcio trusts, such as a GitHub Actions token, records that issuer. A value that names the login provider instead fails `Verify` with `OIDC issuer mismatch` and the issuer the certificate carries. The tokens the staging login provider issues expire about a minute after login, so sign immediately after obtaining one.

The `-run` pattern must name the test exactly. A pattern that matches nothing (for example an outdated `TestSigstore_Live`) reports `PASS` while running zero tests, so the manual smoke would be skipped while appearing to succeed.

`PODIUM_SIGSTORE_TRUSTED_ROOT_FILE` is the `trusted_root.json` target of the staging Sigstore TUF repository. The Rekor endpoint must be a v2 log; a Rekor v1 URL fails `Sign` with `rekor: HTTP 404`. Running the smoke with `PODIUM_SIGSTORE_RECORD_DIR` set to an absolute directory writes the verified bundle as `bundle.json`, a copy of the trusted root as `trusted_root.json`, and `meta.json` into that directory after `Verify` passes. The value is absolute because `go test` runs the test with `pkg/sign` as its working directory, so a relative value resolves under `pkg/sign/`. A recording replaces the sample under `pkg/sign/testdata/keyless` only by a deliberate change: copy `bundle.json` to `staging.sigstore.json`, `trusted_root.json` to `staging.trusted_root.json`, and `meta.json` to `staging.meta.json`. Record with a non-personal OIDC identity, because a committed leaf certificate carries its subject alternative name.

#### Staging-Sigstore release lane (future option)

A release-lane job that runs the live smoke against staging Sigstore on every signing-path release is feasible after the OIDC plumbing is in place. It is not wired today. To add it:

- Grant the signing job `permissions: id-token: write`, mint the Actions OIDC token (`ACTIONS_ID_TOKEN_REQUEST_URL` / `ACTIONS_ID_TOKEN_REQUEST_TOKEN`) with the audience the staging Fulcio issuer expects, and export it as `PODIUM_SIGSTORE_OIDC_TOKEN`.
- Register the GitHub Actions OIDC issuer as a trusted issuer on the staging Fulcio instance (or reuse sigstage's existing GitHub issuer binding), and ship the staging `trusted_root.json` as `PODIUM_SIGSTORE_TRUSTED_ROOT_FILE`.
- Gate the job to releases whose diff touches `pkg/sign`, so unrelated releases are not written into staging Rekor.

The payoff is per-release automated coverage of the live signing path. The cost is the issuer-binding setup plus an external-dependency flake surface on the release-blocking path, and each run writes to the staging transparency log. Given the OIDC-token constraint, the manual procedure above is the default.

## Hotfix without a tag

If something goes sideways between tags and a fix has to ship before the next planned release, you have two options:

- **Cut an unscheduled minor**: bump `0.2.0-dev` straight to `0.2.0`, tag, release, then bump `main` to `0.3.0-dev`. Use this when the fix is significant enough to warrant a release on its own.
- **Cut a patch from the most recent tag**: see the patch-release workflow above. Use this when `main` carries unfinished work that shouldn't ship with the fix.

Pick the patch path when in doubt; it isolates the fix from in-flight changes.
