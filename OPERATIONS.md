# Operations

Manual steps that supplement the automated workflows. Each item lists what to do, why, and when it's needed.

> Status legend:
>
> - **[ ]** not yet done.
> - **[x]** done; kept here as a reference / runbook.

---

## Quick reference

### Repo secrets to create

| Secret             | Used by                              | Required?                                                                 |
| :----------------- | :----------------------------------- | :------------------------------------------------------------------------ |
| `TAP_BUCKET_TOKEN` | `release.yml` → `publish-tap-bucket` | Yes, to publish Homebrew / Scoop updates                                  |
| `CODECOV_TOKEN`    | `test.yml` → `go` (coverage upload)  | Optional; the Codecov GitHub App handles uploads via OIDC without a token |

### What's not a secret

| Thing                  | Why no secret needed                                           |
| :--------------------- | :------------------------------------------------------------- |
| PyPI uploads           | OIDC via Trusted Publisher, bound on PyPI's side               |
| npm uploads            | OIDC via npm trusted publishing, bound on npm's side           |
| Codecov uploads        | The Codecov GitHub App grants OIDC-based access                |
| GHCR container pushes  | `GITHUB_TOKEN` already has `packages: write` per the workflow  |
| Postgres / MinIO in CI | Service containers set their own credentials inline            |
| `PODIUM_SIGSTORE_*`    | Sigstore live tests are manual-only; never run from a workflow |

### GitHub one-time settings (not secrets)

| Setting                          | Where                                        |
| :------------------------------- | :------------------------------------------- |
| `pypi` environment               | Settings → Environments → New environment    |
| Codecov GitHub App               | github.com/apps/codecov → Install on repo    |
| PyPI Trusted Publisher binding   | pypi.org → manage project → publishing       |
| npm trusted publisher            | npmjs.com → package settings → Trusted Publisher |
| `lennylabs/homebrew-tap` repo    | New public repo seeded from `tmp/homebrew-tap/` |
| `lennylabs/scoop-bucket` repo    | New public repo seeded from `tmp/scoop-bucket/` |
| GHCR package visibility (public) | github.com/lennylabs/podium/pkgs/container/podium-server → Package settings |
| Branch protection on `main`      | Settings → Branches → required status checks |
| Tag protection on `v*`           | Settings → Tags → New rule                   |
| Dependabot security updates      | Settings → Code security and analysis        |

Each item below expands on these with the exact steps. Local-dev environment variables for live tests are in [Live integration environment variables](#live-integration-environment-variables).

---

## One-time setup

Required before the first `vX.Y.Z` tag fires the release workflow successfully.

### [ ] Configure PyPI Trusted Publisher

The release workflow's `publish-py` job uses [PyPI Trusted Publishing](https://docs.pypi.org/trusted-publishers/) (OIDC-based, no API token stored as a secret). Do this once:

The PyPI distribution name is `podium-sdk` (the plain `podium` name was taken). The Python import name stays `podium` — users run `pip install 'podium-sdk[verify]'` then `from podium import Client`.

1. Reserve the project name. The first release must be uploaded manually so PyPI knows the package exists:
   ```bash
   cd sdks/podium-py
   python -m pip install build twine
   python -m build
   python -m twine upload dist/*    # use a temporary API token; revoke after.
   ```
2. Go to [pypi.org/manage/project/podium-sdk/settings/publishing/](https://pypi.org/manage/project/podium-sdk/settings/publishing/).
3. Add a new trusted publisher with:
   - **Owner**: `lennylabs`
   - **Repository**: `podium`
   - **Workflow**: `release.yml`
   - **Environment**: `pypi`

After this, every tagged release uploads automatically with no token rotation.

### [x] Create the GitHub `pypi` environment

The `publish-py` job pins itself to `environment: pypi` so the trusted-publisher binding is honored.

1. Go to repo Settings → Environments → New environment → `pypi`.
2. Optional: require manual approval before deploys to this environment if you want a human gate before each PyPI upload.

### [ ] Configure npm trusted publishing

The `publish-ts` job publishes `@lennylabs/podium-sdk` through npm trusted publishing. npm exchanges the job's GitHub Actions OIDC token for a short-lived publish credential, so the repository stores no npm token and no credential expires between releases. Trusted publishing needs npm 11.5.1 or later, which the job installs.

A newly created trusted publisher must complete its first successful publish within 2 days, or npm expires it, and an expired one can no longer be used or edited. Create it within the 2 days before the release tag is pushed.

1. npmjs.com → the `@lennylabs/podium-sdk` package → **Settings** → **Trusted Publisher** → **GitHub Actions**.
2. Organization or user: `lennylabs`. Repository: `podium`. Workflow filename: `release.yml`. Environment: leave empty. Allowed actions: select `npm publish`.
3. Save. The same configuration from the command line, with npm 11.15 or later and a logged-in maintainer account:

   ```bash
   npm trust github @lennylabs/podium-sdk --repo lennylabs/podium --file release.yml --allow-publish
   npm trust list @lennylabs/podium-sdk
   ```

4. After a release has published through trusted publishing, set **Publishing access** on the same page to **Require two-factor authentication and disallow tokens**, revoke the npm access token that the job used before, and delete the `NPM_TOKEN` repository secret with `gh secret delete NPM_TOKEN`. The workflow no longer reads the secret, so it matters only to a revert of the workflow change.

A trusted publisher can be configured only on a package that already exists, which the reservation below covers. A trusted publisher cannot be edited: after an expiry, a renamed workflow file, or a moved repository, revoke it, create a new one, and publish within 2 days.

> **Manual publish from a workstation.** A maintainer's interactive `npm login` session publishes with a two-factor code: `npm publish --access public --tag <dist-tag> --otp=123456`, or the same command without `--otp` and a response to the prompt. npm 11 requires `--tag` for a pre-release or a version below the published `latest`. **Disallow tokens** leaves this path open.

### [x] Create the `@lennylabs` npm organization

The package name in `sdks/podium-ts/package.json` is `@lennylabs/podium-sdk` — a _scoped_ package. The `@lennylabs` scope is owned by an npm organization, so the organization has to exist before you can publish to that scope.

1. Sign in (or create an account) at [npmjs.com](https://www.npmjs.com).
2. Top-right avatar → **Add organization**, or go directly to [npmjs.com/org/create](https://www.npmjs.com/org/create).
3. Organization name: `lennylabs`. This claims the `@lennylabs` scope.
4. Plan: the free tier is sufficient for public packages.
5. After creation, the owning account is automatically an organization owner; add co-maintainers later through the org's members page.

The `@podium` scope was already taken on npm, which is why this project uses `@lennylabs/podium-sdk` rather than `@podium/sdk`. If `lennylabs` is also taken when you get to this step, pick another scope (`@lennylabs-podium`, `@podiumio`, etc.) and update the `name` field in `sdks/podium-ts/package.json` to match. The Python distribution name (`podium-sdk` on PyPI) and the npm scope name do not have to be aligned.

### [x] Reserve `@lennylabs/podium-sdk` with a first publish

With the organization in place, the first publish under the scope creates the package and reserves its name. The release workflow cannot create the package, so the first publish is a manual one:

```bash
cd sdks/podium-ts
npm install
npm login                              # interactive; use the org-owning account
npm publish --access public --tag dev  # creates @lennylabs/podium-sdk on npm
```

`package.json` carries the pre-release version `0.0.0-dev`, and npm 11 refuses to publish a pre-release, or a version below the published `latest`, without `--tag`.

`--access public` is required for scoped packages — they default to private, which is a paid feature.

The release workflow cannot create the package, because npm trusted publishing applies only to a package that already exists.

### [ ] Confirm GHCR access and make the package public

The `container` job pushes to `ghcr.io/lennylabs/podium-server`. The `GITHUB_TOKEN` provided to workflows already has `packages: write` per the workflow's `permissions:` block, so no extra credentials are required.

After the first successful release the package appears at `https://github.com/lennylabs/podium/pkgs/container/podium-server` — but **GHCR packages start private**. Make it public so users can `docker pull` without authenticating:

1. Visit the package page (link above), or browse from [github.com/orgs/lennylabs/packages](https://github.com/orgs/lennylabs/packages).
2. Right-side menu → **Package settings**.
3. Scroll to **Danger Zone** → **Change visibility** → **Public**.
4. Optionally, link the package to the source repo on the same page (improves discoverability and adds the repo's README to the package page).

This is a one-time action per package; subsequent pushes preserve the visibility.

### [ ] Set up the Homebrew tap and Scoop bucket

The `release.yml` `publish-tap-bucket` job updates `Formula/podium.rb` in `lennylabs/homebrew-tap` and `bucket/podium.json` in `lennylabs/scoop-bucket` on every successful release. Both repos are **org-wide** (one repo, one file per project), so when future Lenny Labs projects ship CLIs, they reuse the same auxiliary repos.

1. **Create `lennylabs/homebrew-tap` on GitHub** (public, MIT-licensed). The `homebrew-` prefix is required by Homebrew; the rest is convention. Users will tap it as `brew tap lennylabs/tap`.
2. **Create `lennylabs/scoop-bucket` on GitHub** (public, MIT-licensed). Users will add it as `scoop bucket add lennylabs https://github.com/lennylabs/scoop-bucket`.
3. Seed each repo from the scaffolds under `tmp/`:
   - `tmp/homebrew-tap/` → initial commit on `lennylabs/homebrew-tap`.
   - `tmp/scoop-bucket/` → initial commit on `lennylabs/scoop-bucket`.
4. Add a `LICENSE` file (MIT) and any branch-protection rules you want on the auxiliary repos. Neither is strictly required for the workflow to function.

### [ ] Add the `TAP_BUCKET_TOKEN` repo secret

The `publish-tap-bucket` job needs to push commits to the two auxiliary repos created above. The default `GITHUB_TOKEN` is scoped to `lennylabs/podium` only and can't write across repos.

1. Go to [github.com/settings/personal-access-tokens](https://github.com/settings/personal-access-tokens) → **Generate new token** → **Fine-grained token**.
2. Owner: `lennylabs` (the org that owns the tap + bucket repos). If `lennylabs` doesn't appear in the dropdown, enable fine-grained PATs at Org Settings → Personal access tokens → Settings.
3. Repository access: **Only select repositories** → pick `lennylabs/homebrew-tap` and `lennylabs/scoop-bucket`.
4. Permissions → Repository permissions → **Contents: Read and write**. Leave everything else at "No access".
5. Pick an expiration (max one year). Set a calendar reminder to rotate.
6. Generate, copy.
7. Add to GitHub: `lennylabs/podium` → Settings → Secrets and variables → Actions → New repository secret named `TAP_BUCKET_TOKEN`.

If the token is owned by your personal account but the repos are org-owned, the token won't see them. Keep them on the same side.

### [ ] Configure branch protection on `main`

Prevents direct pushes and enforces CI before merge. GitHub setting, not a repo file:

1. Go to Settings → Branches → Branch protection rules → Add rule.
2. Branch name pattern: `main`.
3. Enable:
   - **Require a pull request before merging** → require 1 approving review, dismiss stale reviews on new commits.
   - **Require status checks to pass** → mark these required:
     - `go` (from `test.yml`)
     - `podium-py` (from `test.yml`)
     - `podium-ts` (from `test.yml`)
     - `speccov` (from `spec-coverage.yml`)
     - `analyze (go)`, `analyze (python)`, `analyze (javascript-typescript)` (from `codeql.yml`)
   - **Require branches to be up to date before merging**.
   - **Require linear history** (no merge commits; PRs land via squash or rebase).
   - **Restrict who can push** → leave unchecked (the branch is protected; PR review handles authorization).
4. Save.

Bypass for maintainers is optional. For a project still in pre-release, allowing the project owner to push directly during emergencies is reasonable; tighten once 1.0 is out.

### [ ] Configure tag protection on `v*`

Pairs with the `validate-tag` job in `release.yml`. The workflow gate prevents publishing from a feature-branch tag; tag protection prevents the tag from being created at all by anyone without admin access.

1. Go to Settings → Tags → New rule.
2. Tag name pattern: `v*`.
3. Save.

By default this restricts creation, deletion, and updating of matching tags to users with admin access. For a single-maintainer project that's the owner; once the project adds maintainers, grant them the role through team membership rather than loosening this rule.

Tag protection plus the `validate-tag` workflow gate gives defense in depth:

- Tag protection stops most accidents — a contributor with write access can't push a `v*` tag at all.
- `validate-tag` catches the remaining case — an admin who mistakenly tags an unmerged commit gets a CI failure before any artifact publishes.

### [x] Set up Codecov

The `go` job in `test.yml` uploads coverage to Codecov. Two paths, depending on how Codecov is configured for the repo:

**GitHub App (recommended)** — no token required:

1. Install the [Codecov GitHub App](https://github.com/apps/codecov) on the `lennylabs/podium` repo.
2. That's it. `codecov-action@v5` exchanges a GitHub Actions OIDC token for short-lived Codecov credentials at upload time; no static secret lives in the repo.

**Upload token (fallback)** — useful for redundancy or if you ever flip the repo to private:

1. Sign in to [codecov.io](https://codecov.io) with GitHub.
2. Repo dashboard → **Settings** → **General** → **Repository Upload Token**.
3. Copy. Add to GitHub: repo Settings → Secrets and variables → Actions → New repository secret named `CODECOV_TOKEN`.

`codecov-action@v5` uses the token when present, falls back to OIDC otherwise. The workflow already sets `fail_ci_if_error: false`, so a missing or flaky upload doesn't block PR merges or releases either way.

### [x] Enable Dependabot security updates

GitHub's free product, on by default for public repos. Confirm at Settings → Code security and analysis → Dependabot alerts and Dependabot security updates are both **On**. The non-security version-bump PRs come from the `.github/dependabot.yml` config that's already committed.

---

## Live integration environment variables

Tier 2 tests inspect these and self-skip when unset. `make test` runs only the in-process suite; `make test-live` (or any `go test ./...` invocation with the variables set) exercises real backends. Tests gate on individual variables, so partial coverage works: set only the Postgres group and the rest stay skipped.

### Quickstart with docker-compose

The repo ships a `docker-compose.yml` and matching `make` targets that spin up Postgres (with pgvector preinstalled) and MinIO locally. The same images run as service containers in `nightly.yml` and `release.yml`, so behavior on the laptop matches CI.

```bash
make services-up        # start Postgres + MinIO
make test-live          # full Go suite with env vars pointing at the local services
make services-down      # stop the services (keeps volumes)
```

The `make` targets run Compose under the project name `podium`, whatever the checkout's directory is called, because the compose file pins container names such as `podium-postgres`. A git worktree or a clone in another directory therefore manages the same containers and volumes as a checkout named `podium`, and `make services-up` from it reuses that stack rather than failing on a container-name conflict. Set `COMPOSE_PROJECT_NAME` to use another project name.

`make test-live` sets the Postgres + S3 variables inline; you don't need to source anything. For ad-hoc commands (`go test ./pkg/objectstore/...`), copy `.env.example` to `.env.local` and source it from your shell or direnv.

Need a different backend (managed Postgres, real S3, etc.)? Override the `LIVE_*` make variables on the command line:

```bash
make test-live LIVE_POSTGRES_DSN="postgres://…" LIVE_S3_ENDPOINT="s3.amazonaws.com"
```

### Postgres (store + pgvector)

| Variable                     | Required?            | Purpose                                                                                                                                                          | Example                                                              |
| :--------------------------- | :------------------- | :--------------------------------------------------------------------------------------------------------------------------------------------------------------- | :------------------------------------------------------------------- |
| `PODIUM_POSTGRES_DSN`        | Yes for either suite | `pkg/store/postgres_test.go` RegistryStore conformance + pgvector fallback.                                                                                      | `postgres://podium:podium@localhost:5432/podium?sslmode=disable`     |
| `PODIUM_POSTGRES_DSN_VECTOR` | Optional             | When set, `pkg/vector/pgvector_test.go` uses this DSN instead of `PODIUM_POSTGRES_DSN`. Useful when the deployment splits metadata and vectors across databases. | `postgres://podium:podium@localhost:5432/podium_vec?sslmode=disable` |

The target database needs the `vector` extension installed (`CREATE EXTENSION vector;`).

### S3-compatible object storage

| Variable                      | Required? | Purpose                                                                       | Example          |
| :---------------------------- | :-------- | :---------------------------------------------------------------------------- | :--------------- |
| `PODIUM_S3_ENDPOINT`          | Yes       | Host:port for MinIO / Ceph / real S3. Skips when unset.                       | `localhost:9000` |
| `PODIUM_S3_BUCKET`            | Yes       | Pre-created bucket name.                                                      | `podium-test`    |
| `PODIUM_S3_REGION`            | Optional  | Defaults to `us-east-1`.                                                      | `us-west-2`      |
| `PODIUM_S3_ACCESS_KEY_ID`     | Optional  | Anonymous access when unset.                                                  | `minioadmin`     |
| `PODIUM_S3_SECRET_ACCESS_KEY` | Optional  | Pairs with the access key.                                                    | `minioadmin`     |
| `PODIUM_S3_USE_SSL`           | Optional  | Set to `"false"` for plain HTTP. Any other value (including unset) means TLS. | `false`          |

### Sigstore (keyless signing)

`TestSigstoreKeyless_LiveSmoke` in `pkg/sign/sigstore_live_test.go` skips unless `PODIUM_SIGSTORE_FULCIO_URL`, `PODIUM_SIGSTORE_REKOR_URL`, `PODIUM_SIGSTORE_TSA_URL`, `PODIUM_SIGSTORE_OIDC_TOKEN`, `PODIUM_SIGSTORE_TRUSTED_ROOT_FILE`, `PODIUM_SIGSTORE_CERT_IDENTITY`, and `PODIUM_SIGSTORE_CERT_OIDC_ISSUER` are all set. Run it manually against the staging instance, never production. See `RELEASING.md` → "Sigstore live tests are manual" for the cadence and the reason a credentialed CI lane is not wired.

| Variable                              | Purpose                                                                       | Example                        |
| :------------------------------------ | :---------------------------------------------------------------------------- | :----------------------------- |
| `PODIUM_SIGSTORE_FULCIO_URL`          | Fulcio CA endpoint. Use the staging instance for manual runs.                | `https://fulcio.sigstage.dev`  |
| `PODIUM_SIGSTORE_REKOR_URL`           | Rekor v2 transparency log. Use the staging instance for manual runs.         | `<staging Rekor v2 shard URL>` |
| `PODIUM_SIGSTORE_TSA_URL`             | RFC 3161 timestamp authority. Use the staging instance for manual runs.      | `https://timestamp.sigstage.dev/api/v1/timestamp` |
| `PODIUM_SIGSTORE_OIDC_TOKEN`          | OIDC token Fulcio binds into the cert. The configured issuer must accept it.  | `eyJ…`                         |
| `PODIUM_SIGSTORE_TRUSTED_ROOT_FILE`   | Path to the Sigstore `trusted_root.json` for the chosen instance.            | `/path/to/sigstage-trusted_root.json` |
| `PODIUM_SIGSTORE_CERT_IDENTITY`       | Email or URI subject alternative name the token's identity receives in the Fulcio certificate. | `<email or URI SAN>` |
| `PODIUM_SIGSTORE_CERT_OIDC_ISSUER`    | Issuer URL of the OIDC token.                                                 | `<issuer URL>`                 |
| `PODIUM_SIGSTORE_RECORD_DIR`          | Optional. Absolute path of a directory the smoke writes `bundle.json`, `trusted_root.json`, and `meta.json` into after `Verify` passes. The path is absolute because `go test` runs the test in `pkg/sign`. | `/tmp/sigstore-staging-record` |

### What's not gated by env vars today

The cloud vector backends (Pinecone, Weaviate, Qdrant) and embedding providers (OpenAI, Voyage, Cohere, Ollama) have production implementations but only Tier 1 mocks. No `*_live_test.go` exists for them yet, so the corresponding API-key variables are unused by the suite. Adding live coverage for those is tracked under [Future infra](#future-infra) implicitly; revisit when the cost / value tradeoff makes sense.

### About fallbacks and config-shape coverage

Two of the variables above have fallback behavior:

- `PODIUM_POSTGRES_DSN_VECTOR` falls back to `PODIUM_POSTGRES_DSN`.
- `PODIUM_S3_ACCESS_KEY_ID` / `_SECRET_ACCESS_KEY` are optional (anonymous access otherwise).

**You do not need to run the full integration suite multiple times to cover both branches of these fallbacks.** The fallback code is three lines of `os.Getenv` resolution that converges on a single `Open(dsn)` / `NewS3(cfg)` call; the database or S3 behavior under test is identical regardless of which variable supplied the value. Re-running the integration suite to exercise a `dsn == ""` branch costs minutes and adds zero behavioral coverage.

If you want airtight coverage of the resolution logic itself:

- Write a small unit test using `t.Setenv` that asserts each branch picks the right DSN / cred combo.
- Run integration tests once with a realistic config.

Separately, the underlying backends behave differently along some axes that are worth a deliberate second pass when a deployment changes:

- **TLS on vs off** (`PODIUM_S3_USE_SSL`): presigned URL signing and certificate validation paths differ. CI runs against MinIO with TLS off; a one-off run against real S3 with TLS on is the right way to validate.
- **Anonymous vs credentialed S3**: the SDK takes a different code path. If a deployment uses one or the other, run that configuration once before shipping.
- **Split vs shared Postgres DSN**: only matters when a deployment actually splits them.

These are deployment-config validations, not fallback-coverage testing. Add a matrix job in CI when a deployment shape genuinely depends on the variant; otherwise one pass is enough.

### Pasteable template

Fill in the values you have; leave the rest empty. The unset ones skip cleanly.

```sh
# Tier 2 live integrations. Empty values stay skipped.
export PODIUM_POSTGRES_DSN="postgres://podium:podium@localhost:5432/podium?sslmode=disable"
export PODIUM_POSTGRES_DSN_VECTOR=""

export PODIUM_S3_ENDPOINT="localhost:9000"
export PODIUM_S3_BUCKET="podium-test"
export PODIUM_S3_REGION=""
export PODIUM_S3_ACCESS_KEY_ID="minioadmin"
export PODIUM_S3_SECRET_ACCESS_KEY="minioadmin"
export PODIUM_S3_USE_SSL="false"

export PODIUM_SIGSTORE_FULCIO_URL=""
export PODIUM_SIGSTORE_REKOR_URL=""
export PODIUM_SIGSTORE_OIDC_TOKEN=""
export PODIUM_SIGSTORE_TRUSTED_ROOT_FILE=""
export PODIUM_SIGSTORE_TSA_URL=""
export PODIUM_SIGSTORE_CERT_IDENTITY=""
export PODIUM_SIGSTORE_CERT_OIDC_ISSUER=""
```

In CI, every variable above maps to a repo Secret (Settings → Secrets and variables → Actions). `integration-live.yml` provides Postgres and MinIO via service containers, so only Sigstore needs a real secret today.

---

## Per-release checklist

These run alongside the `RELEASING.md` flow. Most are reminders rather than blockers.

- [ ] CHANGELOG has a populated section for the version being cut.
- [ ] No `0.0.0-dev` / `unknown` strings remain in any source file (`grep -r '0\.0\.0-dev' --include='*.go' .`).
- [ ] `make test` passes locally on the release commit.
- [ ] The four version files agree on the release number (see RELEASING.md for the list).
- [ ] Last night's `nightly.yml` run is green for `main`. If not, fix before tagging — the release runs the same battery and will fail too.
- [ ] If the release touches `pkg/sign` or the `SignatureProvider` contract, run `TestSigstoreKeyless_LiveSmoke` manually against the Sigstore staging instance (see `RELEASING.md` → "Sigstore live tests are manual"). The release workflow does not exercise it.
- [ ] After the release workflow runs, smoke-test one published artifact (download a binary, run `podium version`).

---

## Future infra

Items that aren't required today but become useful as the project grows. Track here so they don't get lost.

- [ ] **Code signing for macOS binaries**. Without a Developer ID signature + notarization, macOS users get a Gatekeeper warning. Requires an Apple Developer account ($99/year) and the right CI machinery.
- [ ] **Code signing for Windows binaries**. Same story with a code-signing certificate from DigiCert / Sectigo / similar.
- [ ] **Reproducible builds**. Verify by building twice with `SOURCE_DATE_EPOCH` pinned and comparing hashes.
- [ ] **SBOM generation**. Attach a CycloneDX or SPDX SBOM to each GitHub Release; useful for downstream supply-chain auditors. Tools: [Syft](https://github.com/anchore/syft), [Go's built-in `-buildvcs`](https://go.dev/blog/govulncheck).
- [ ] **Provenance attestations**. SLSA Build L3 attestations via [slsa-github-generator](https://github.com/slsa-framework/slsa-github-generator).
- [ ] **Documentation site rebuild on release**. The docs/ site is served from GitHub Pages; configure a workflow that rebuilds on tag push.
- [ ] **Status page or uptime monitoring**. If the project hosts a registry instance, a public status page (Statuspage, BetterStack, or self-hosted) becomes useful.
- [ ] **Release notification channel**. A webhook posting "v0.2.0 released" to Slack / Discord / a mailing list keeps users informed without checking GitHub.
- [ ] **Vulnerability scanning of container images**. Trivy or Grype in a scheduled workflow against the ghcr.io tags.

---

## How this file is maintained

When you complete an item, flip `[ ]` to `[x]` and leave the description in place as a runbook for the next maintainer (or for re-bootstrapping after a credential rotation). Delete items only when they no longer apply.

When you add a new external dependency or manual procedure, capture it here before the knowledge ages out of memory.
