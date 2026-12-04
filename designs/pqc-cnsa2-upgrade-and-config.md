# Post-quantum cryptography: upgrade path and configuration

| Field | Value |
|:--|:--|
| Status | Draft, companion to `designs/pqc-cnsa2-plan.md` revision 11 |
| Date | 2026-12-04 |
| Branch | `design/pqc-cnsa2-plan` |
| Releases | Release N is the first release after option B's 0.8.0 and ships the plan's Tier 1. Release N+1 ships Tier 2. |
| Audience | Registry operators, consumer operators (MCP server and `podium sync`), SDK users, layer authors, and auditors who verify Podium signatures or audit chains |

This page describes what changes when a deployment upgrades through releases N and N+1, which settings control the new behavior, and how to reach a CNSA 2.0 posture. The plan states the reasons for each decision and cites the backlog IDs (T1.x, T2.x, D1 to D7) used here. Setting names that the plan marks as open (open question 2 and open question 5) are labelled *proposed*.

## Summary

- A deployment that upgrades and changes no setting keeps working. Release N changes no default that affects an existing configuration, except refusals of keys that are already unsafe and a one-time cache refetch, listed in [Release N](#release-n).
- ML-DSA-87 signing is opt-in on release N through the existing key rotation, and becomes the default for newly generated keys on release N+1.
- SHA-384 delivery digests arrive on release N without configuration: a release-N consumer asks for delivery record `/4`, and a release-N registry serves it.
- Stored SHA-384 values arrive on release N+1 through the first-start rewrite, which a binary revert to release N undoes safely.
- The `cnsa2` profile is opt-in. It refuses every surface that does not meet CNSA 2.0 unless the operator names that surface as an exception, and it reports the result at startup.

## Configuration space

### Profile settings

| Setting | Values | Default | Read by |
|:--|:--|:--|:--|
| `PODIUM_CRYPTO_PROFILE` | `default`, `cnsa2` | `default` | The registry (`podium-server` and `podium serve`) at startup, `podium-mcp` at startup, `podium` commands per invocation, and the Python and TypeScript SDK clients at construction |
| `PODIUM_CRYPTO_EXCEPTIONS` | Comma-separated entries, each `<surface>` or `<surface>:cnsa1` | empty | The same processes. It has no effect under `default`. |

Rules for both settings:

- An empty or white-space value of `PODIUM_CRYPTO_PROFILE` refuses startup or construction in every process. An unset variable means `default`.
- A bare exception entry admits the `default` behavior on that surface. A `:cnsa1` entry admits the CNSA 1.0 algorithms (ECDSA P-384, ECDH P-384, and RSA of at least 3072 bits) on that surface and nothing weaker.
- An unknown surface name refuses startup with a message that lists the valid names. A name that a later release retires produces a warning.
- The SDKs accept only bare entries for their own transport surfaces, refuse a `:cnsa1` entry on those surfaces, and ignore entries for surfaces they do not use.
- Each process reads its own profile. The registry never sends its profile to consumers.
- A release older than N ignores both variables and runs `default` without a warning. Each release-N process reports its profile on its startup posture line, in `podium version`, and in the SDK client's string form, so an operator can confirm which processes honor it.
- An SDK reads `PODIUM_CRYPTO_PROFILE` from the process environment. A shell that exports `cnsa2` for `podium-mcp` also applies it to an SDK application started from that shell.

### Exception surfaces

| Surface | Covers | Levels | Typical reason to except it |
|:--|:--|:--|:--|
| `signing` | Registry, delivery, and anchor keys that are not ML-DSA-87 | bare | An Ed25519 key remains during the rotation of D3 |
| `stored-rows` | Stored-row signatures that cover `content_hash` (SHA-256) | bare | Required on release N until the first N+1 start |
| `content-pin` | `sha256:` content pins | bare | Authored manifests or requests use `sha256:` pins |
| `listener` | A non-loopback bind of the registry, the registry metrics listener, or the MCP server metrics listener | bare | Every Helm chart install, and any deployment whose TLS front end runs on another host |
| `identity` | OIDC and runtime-key token signatures | bare or `:cnsa1` | SaaS identity providers sign RS256 with RSA-2048 keys (bare). A self-hosted provider that signs ES384 or RSA-3072 needs `:cnsa1`. |
| `objectstore` | Object-storage TLS and the IAM credentials client | bare or `:cnsa1` | AWS S3 and other cloud stores offer no CNSA key exchange |
| `postgres` | Postgres TLS, `sslmode`, and the client certificate | bare or `:cnsa1` | Managed Postgres, or the chart's bundled Postgres with `sslmode=disable` |
| `git-transport` | Git over HTTPS and SSH | bare or `:cnsa1` | GitHub, GitLab, and Bitbucket offer no CNSA key exchange or P-384 host key |
| `git-objects` | SHA-1 Git object IDs | bare | Every Git layer, because repositories use SHA-1 |
| `webhooks` | Outbound webhook and notification signatures | bare | Receivers that verify only `X-Podium-Signature: sha256=` while they move to the SHA-384 header |
| Proposed: the audit destinations, OTLP, the embedding provider, the vector stores, Sigstore and TUF, attestation fetch and the GitHub API, the registry client, presigned URLs, the verification policy `never`, and the TypeScript SDK transport surfaces | The outbound connection or policy of that name | bare or `:cnsa1` (bare only in the SDKs) | The peer offers no CNSA key exchange, or the deployment uses keyless Sigstore attestations |

### Signing keys

| Setting | Values | Default | Notes |
|:--|:--|:--|:--|
| `PODIUM_SIGNING_KEY_ALGORITHM` (new) | `ed25519`, `ml-dsa-87` | `ed25519` on release N, `ml-dsa-87` on release N+1 | Sets the algorithm of the registry key and the anchor key that a registry generates on first start, and the default of `--algorithm`. Existing key files keep their algorithm. |
| `podium admin signing-key generate --algorithm` and `rotate --algorithm` (new flag) | `ed25519`, `ml-dsa-87` | The value of `PODIUM_SIGNING_KEY_ALGORITHM` | The rotation keeps the previous public key on a `verify:` line |
| `PODIUM_SIGN_KEY_PATH` (contents) | Lines may hold ML-DSA-87 values | unchanged | A `private:` line holds a 32-byte seed for ML-DSA-87 and a 64-byte value for Ed25519. A `public:` or `verify:` line holds 2592 bytes for ML-DSA-87 and 32 bytes for Ed25519. The reader identifies the algorithm from the length. |
| `PODIUM_SIGNATURE_VERIFY_KEY` and the SDK key lists (contents) | May list ML-DSA-87 public keys of about 3456 base64 characters | unchanged | A 32-byte seed pasted here reads as an Ed25519 public key and fails at the first verification with `materialize.signature_invalid` |
| `PODIUM_AUDIT_SIGNING_KEY_PATH` (contents) | May hold an ML-DSA-87 key | unchanged | The registry still refuses an anchor key equal to a registry key, for keys of any algorithm |
| `PODIUM_RUNTIME_KEYS_PATH` (contents) | May hold `ML-DSA-87` and `PS256`, `PS384`, and `PS512` entries | unchanged | An entry below the key minimum refuses startup and names the entry |

### Settings whose meaning changes under `cnsa2`

| Setting | Under `default` | Under `cnsa2` |
|:--|:--|:--|
| `PODIUM_VERIFY_SIGNATURES` | unchanged | Forced to `always`. A value of `never` needs its surface excepted. |
| `PODIUM_POSTGRES_DSN` and the pgvector DSN | unchanged, including every `sslmode` value | `sslmode=verify-full` is required, and the client certificate (DSN `sslcert`, `PGSSLCERT`, or `~/.postgresql/postgresql.crt`) must hold an ML-DSA-87 key, or a P-384 key at `postgres:cnsa1` |
| `PODIUM_BIND`, `PODIUM_METRICS_ADDR`, and the MCP server metrics address | unchanged | A non-loopback address refuses startup unless `listener` is excepted. A registry loopback bind counts as fronted, so the bind guards treat it as non-loopback. |
| `PODIUM_ALLOW_PUBLIC_BIND` | unchanged | Required for a loopback-only `cnsa2` registry with no identity provider |
| `PODIUM_METRICS_TOKEN` | unchanged | Required for the registry's `/metrics` on a loopback bind |
| `PODIUM_AUDIT_TLS_CERT_FILE` and the OTLP client certificate | unchanged | The key must be ML-DSA-87, or P-384 at the `:cnsa1` level of its surface |
| `OTEL_EXPORTER_OTLP[_TRACES]_CERTIFICATE`, `_CLIENT_CERTIFICATE`, `_CLIENT_KEY`, and `_TIMEOUT` | Read by Podium's policy package with the same meaning as today | Same, plus the client certificate check |
| `PODIUM_REGISTRY`, webhook receiver URLs, and every other outbound URL | unchanged | A plain-HTTP URL to a non-loopback host is refused unless its surface is excepted. Git refuses `git://` remotes and non-loopback `http://` remotes. |

### Wire signals

| Signal | Sender | Values | Effect |
|:--|:--|:--|:--|
| `X-Podium-Delivery-Record` header, batch member `delivery_record` | Consumer | `3` (option B) | Option B serves `/3` for exactly `3` and `/2` otherwise |
| `X-Podium-Delivery-Digest` header, batch member `delivery_digest` (new) | Release-N consumer | `sha384` | A release-N registry that also receives `3` serves `/4`. Option B and 0.7.0 registries ignore it. |
| Response marker `delivery_record` | Registry | `2`, `3`, or `4` | The consumer reconstructs the version that the marker names and refuses a `delivery_hash` whose tag does not match it |
| Second webhook signature header (proposed name open) | Registry | `sha384=<hex>` under the receiver's secret | Sent beside `X-Podium-Signature: sha256=<hex>`. Under `cnsa2` the SHA-256 header is omitted unless `webhooks` is excepted. |

### SDK runtime requirements

| SDK | Without an ML-DSA-87 key | With an ML-DSA-87 key, or under `cnsa2` |
|:--|:--|:--|
| TypeScript | Node 20 or later, as today | Node 24.8.0 or later with OpenSSL 3.5 or later. Under `cnsa2` the SDK also needs `node:https` and refuses a caller-supplied `fetcher` unless every surface it serves is excepted. |
| Python | cryptography 42 or later for the `verify` extra, as today | cryptography 48 or later with OpenSSL 3.5 or later. Under `cnsa2` the SDK refuses construction unless its transport surfaces are excepted, because Python can restrict TLS 1.3 only process-wide through `OPENSSL_CONF`. |

When an ML-DSA-87 key is configured, an SDK runs a known-answer test at construction and refuses with `config.signature_provider_unavailable` if the runtime fails it. The test rejects Node 24.6 and 24.7, which ignore the context string. `selfTest()` runs the same test on demand.

### Helm chart values

The chart gains values for `PODIUM_CRYPTO_PROFILE` and `PODIUM_CRYPTO_EXCEPTIONS` and omits both variables when the values are unset. Under `cnsa2` the chart refuses to render unless `listener` is excepted, because the chart binds `0.0.0.0` for kubelet probes and may render an Ingress that terminates client TLS outside Podium's view. It also refuses the bundled Postgres unless `postgres` is excepted. A chart-rendered in-pod TLS front end is open question 6 of the plan.

### Behavior with no setting

These rules apply to every deployment on release N:

- A verifier takes the signature algorithm from the trusted key.
- The registry-managed signer and verifier accept only `sha256` with 32 bytes and `sha384` with 48 bytes, in lower-case hex. Content pin syntax stays case-insensitive.
- Identity-provider and runtime keys need RSA of at least 2048 bits, and ECDSA keys need the curve that matches their algorithm. A JWKS key below the minimum is skipped and logged.
- Every outbound connection goes through the policy package, which reproduces each surface's current behavior under `default`.
- Ingest ignores and reports an attestation bundle whose artifact subject lacks a well-formed `sha256` digest.

## Configuration recipes

### Default deployment

Change nothing. Upgrade to release N, and to release N+1 after it, following [the upgrade path](#upgrade-path).

### `cnsa2` on Kubernetes with SaaS dependencies

A chart install that uses a SaaS identity provider, AWS S3, GitHub layers, and the generated GitHub attestation workflow sets:

```text
PODIUM_CRYPTO_PROFILE=cnsa2
PODIUM_CRYPTO_EXCEPTIONS=listener,identity,objectstore,git-transport,git-objects,stored-rows
```

It adds `postgres` when it uses the bundled or a managed Postgres, `content-pin` when it uses content pins, `signing` until the ML-DSA-87 rotation completes, and the Sigstore surface when it accepts keyless attestations. The startup posture table then lists each of these as excepted. Release N+1 removes the need for `stored-rows`.

### `cnsa2` with self-hosted dependencies

A deployment can reach the smallest exception list when all of the following hold:

- its identity provider signs ML-DSA-87 tokens;
- its Postgres server selects AES-256-GCM and the CNSA groups, runs with `verify-full`, and authenticates Podium by an ML-DSA-87 client certificate, because SCRAM-SHA-256 password authentication is a Tier 4 exception;
- its object store sits behind an OpenSSL 3.5 front end;
- its registry binds loopback behind an OpenSSL 3.5 proxy restricted to `TLS_AES_256_GCM_SHA384`, `SecP384r1MLKEM1024`, and `MLKEM1024`;
- its authors sign attestations with ML-DSA-87 keys.

Such a deployment needs `stored-rows` on release N, and `git-objects` on every release if it has Git layers, because repositories use SHA-1 object IDs. A dependency that runs a Go TLS server (MinIO, the OpenTelemetry Collector, Caddy, or Traefik) selects AES-128-GCM and needs an OpenSSL front end or an exception.

### Single machine

A workstation registry that binds `127.0.0.1` under `cnsa2` counts as fronted. Without an identity provider it sets `PODIUM_ALLOW_PUBLIC_BIND=true` (or `--allow-public-bind`), and its `/metrics` needs `PODIUM_METRICS_TOKEN`.

## Upgrade path

### Release N

**What changes with no setting changed:**

- Consumers ask for delivery record `/4`. The first revalidation after a consumer upgrades fetches each cached record in full, because the entity tag covers the record version. Plan for a one-time increase in registry load.
- A JWKS key below the RSA minimum or with a mismatched curve is skipped. An identity provider whose JWKS holds only such keys fails every login.
- A runtime keys file entry below the minimum refuses startup.
- Attestation bundles from third-party tooling whose artifact subjects lack `sha256` are ignored and reported. A bundle that mixes such a subject with valid ones is ignored whole.
- `podium attest` writes both `sha256` and `sha384` subject digests.
- Webhook and notification deliveries carry the second, SHA-384 signature header.
- `podium verify --content-hash` refuses an upper-case or unknown digest tag.

**Upgrade order.** Under `default`, registries and consumers upgrade in either order. A release-N consumer receives `/3` from an option B registry and `/4` from a release-N registry. A `cnsa2` consumer refuses `/2` and `/3`, so its registry upgrades first.

**Optional: rotate the registry key to ML-DSA-87.**

1. Upgrade every registry replica and every consumer to release N. Run `podium verify --self-test` on each consumer host and `selfTest()` in each SDK application. A TypeScript application needs Node 24.8.0 or later, and a Python application needs cryptography 48 or later with OpenSSL 3.5 or later.
2. Add the registry's new ML-DSA-87 public key to every consumer beside the Ed25519 key.
3. Run `podium admin signing-key rotate --algorithm ml-dsa-87`, staged across replicas as for any rotation.
4. Take a backup, then run `sign-stored-rows`. After this step a rollback below release N needs a reverse rotation or the backup.
5. Remove the Ed25519 key from each consumer while it runs in `always-revalidate` or `offline-first` mode. A consumer that returns to `offline-only` first empties its content cache or loads every cached artifact once.

Each ML-DSA-87 signature adds about 6.2 KB to a response or a stored row, and a 100-entry batch grows by about 617 KB. The anchor key rotates the same way. Auditors keep the Ed25519 public key to verify earlier anchors, and verify new anchors with OpenSSL 3.5 or later under the context string `podium/audit-anchor/v1`.

**Optional: enable `cnsa2`.**

1. Upgrade every process that should honor the profile to release N, and confirm each one reports the profile.
2. Start with the exceptions that the startup refusal lists, because the refusal names every violation at once.
3. Fix the stored registrations it names, such as a `git://` layer remote, through the running registry.
4. Remove each exception that is no longer needed, and restart every other writer of a shared audit file so that it continues with SHA-384 links.

**Optional: sign attestations with ML-DSA-87 (layer authors).**

1. Run `podium attest --format statement --public-key <file>`. It writes each statement, the bytes to sign, and, for a signer with a raw-message limit such as AWS KMS, the 64-byte external μ value.
2. Sign with the empty context: `openssl pkeyutl -sign -rawin` with a local key, AWS KMS or Google Cloud KMS with an `ML_DSA_87` key, or an HSM.
3. Run `podium attest import --statement <file> --signature <file> --public-key <file>`. It recomputes the bytes, checks the subjects against the layer, builds the bundle, and verifies it.
4. Keep the existing P-256 bundle beside the new one until every consumer runs release N, and register the new public key in the layer's trust policy.

OpenSSL writes ML-DSA private keys with the seed and the expanded key by default. Convert them with `openssl pkey -provparam ml-dsa.output_formats=seed-only` for tools that read seed-only keys.

**Optional: verify release signatures.** Release N publishes `SHA384SUMS` with a detached ML-DSA-87 signature. Verify it with OpenSSL 3.5 or later against the public key published in the repository.

### Release N+1

1. Upgrade consumers to release N or later.
2. Stop every release-N registry process, take a backup, and start release N+1. The first start writes `content_digest` for every row and re-signs it. On Helm the chart's migrate Job runs the rewrite, and the upgrade runs without `--atomic`.
3. Remove the `stored-rows` exception from `cnsa2` deployments.
4. Write `sha384:` content pins only after the registry runs N+1.

**What changes with no setting changed:**

- Newly generated registry and anchor keys are ML-DSA-87. A new registry whose consumers run a release older than N, or run on older runtimes, sets `PODIUM_SIGNING_KEY_ALGORITHM=ed25519`. This default changes no earlier than the end of Node 22 LTS in April 2027, and the release raises the SDK runtime floors.
- `podium sign` signs `content_digest`. `podium verify <artifact>` tries `content_digest` and then `content_hash`, so signatures made on earlier releases still verify.
- The lock `package_digest` moves to `/2`. `LockVersion` stays 2. A committed lock changes digests when team members on N and N+1 sync it, so a team upgrades its CLI together.

### SHA-384 audit chain by default

Release N+1 or N+2 makes new audit links SHA-384 for every deployment, as `cnsa2` deployments have from release N. Podium verifiers accept files that mix 64-digit and 96-digit links. External chain verifiers and SIEM rules that recompute `prev_hash`, and auditors who rebuild the anchor message, update before this release. The anchor message carries `sha384:` for a 96-digit head.

### Version skew

| Combination | Result |
|:--|:--|
| Option B registry, release-N consumer | Works with `/3`. A `cnsa2` consumer refuses. |
| Release-N registry, option B consumer | Works with `/3`. After the rotation, the consumer refuses ML-DSA-87 signatures. |
| 0.7.0 registry, release-N consumer | Works with `/2` under option B's rules |
| Mixed release N-1 and N replicas | Under `default`, consumers alternate between `/3` and `/4`, which works with extra cache refetches. A key file with an ML-DSA-87 line makes N-1 replicas refuse to start. |
| Mixed release N and N+1 replicas | Not supported. Stop every release-N registry process first. |
| Release N+1 registry, release-N consumer | Works |
| New release N+1 registry, consumer older than N | The consumer refuses the ML-DSA-87 key unless the registry sets `PODIUM_SIGNING_KEY_ALGORITHM=ed25519` |
| Any process older than N with `PODIUM_CRYPTO_PROFILE=cnsa2` | Runs `default` without a warning |
| Release N-1 directly to N+1 | Not supported. Upgrade through release N. |

### Rolling back

**From release N to N-1.** Every item below fails closed on release N-1. Apply the remedy before reverting the binary.

| Data written on release N | Behavior on N-1 | Remedy |
|:--|:--|:--|
| An ML-DSA-87 line in the registry key file | The registry, `podium-mcp`, and the SDKs refuse the key file | Rotate back with `podium admin signing-key rotate --algorithm ed25519` on N |
| Stored rows re-signed under ML-DSA-87 | Every row fails stored-row admission | Run `sign-stored-rows` on N after the reverse rotation, or restore the backup taken before the re-sign |
| An ML-DSA-87 anchor key | The registry refuses to start | Restore the Ed25519 anchor key |
| ML-DSA-87 or `PS*` runtime keys | The registry refuses to start | Remove the entries |
| P-384 or ML-DSA-87 signers in a trust policy | The policy, or the registry start, is refused | Remove them, keeping a P-256 signer |
| 96-digit audit links | Verification reports a false gap on every pass | Start a new audit file |
| `/4` records in an MCP cache | Offline modes refuse each record | Empty the content cache |

**From release N+1 to N.** Revert the binary. Release N accepts stored-row signatures over `content_digest` and ignores the added column.

**Below option B's 0.8.0.** Restore the backup taken before the 0.8.0 upgrade, as option B requires.

### Steps that a binary revert does not undo

- Re-signing stored rows under ML-DSA-87 (rotation step 4).
- A retention or erasure rewrite of an audit file under SHA-384, after which no SHA-256 link remains for an older verifier.
- Any rollback below option B's 0.8.0.

## Upgrade notes checklist

The upgrade notes and changelog for each release state these items.

**Release N:**

- The `/4` request and the one-time refetch.
- The key minimums for JWKS and runtime keys, with the skip and refusal behavior.
- The ignored third-party bundles.
- The second webhook header.
- The digest tag strictness of `podium verify --content-hash`.
- The ML-DSA-87 rotation procedure, its runtime floors, and its rollback remedies.
- The `cnsa2` profile, its exceptions, and its enablement procedure.
- The external attestation signing flow.
- The release signature.
- The FIPS build variant, labelled as using the in-process module until Go 1.27.5.

**Release N+1:**

- The first-start rewrite.
- The ML-DSA-87 default for new keys and `PODIUM_SIGNING_KEY_ALGORITHM`.
- The raised SDK floors.
- `podium sign` on `content_digest`.
- The lock `package_digest` change.
- The order for `sha384:` pins.

**SHA-384 audit chain release:**

- The audit link and anchor message change for external verifiers.
