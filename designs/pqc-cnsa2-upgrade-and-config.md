# Post-quantum cryptography: upgrade path and configuration

| Field | Value |
|:--|:--|
| Status | Draft, companion to `designs/pqc-cnsa2-plan.md` revision 12 |
| Date | 2026-12-04 |
| Branch | `design/pqc-cnsa2-plan` |
| Releases | Release N is the first release after option B's 0.8.0 and ships the plan's Tier 1. Release N+1 ships Tier 2. |
| Audience | Registry operators, consumer operators (MCP server and `podium sync`), SDK users, layer authors, and auditors who verify Podium signatures or audit chains |

This page describes what changes when a deployment upgrades through releases N and N+1, which settings control the new behavior, and how to reach a CNSA 2.0 posture. The plan states the reason for each decision and defines the backlog IDs used here (T1.x, T2.x, and D1 to D7). The name of the SHA-384 webhook header is open (plan open question 5).

## Summary

- **No-settings upgrade.** A deployment that upgrades and changes no setting keeps working. Release N changes no default that affects a working configuration, with three exceptions listed in [Release N](#release-n):
  - keys that are already unsafe are refused;
  - attestation bundles from third-party tools whose artifact subjects lack a SHA-256 digest are ignored;
  - each cached record is refetched once.
- **ML-DSA-87 signing.** It is opt-in on release N through the existing key rotation, and the default for newly generated keys on release N+1.
- **SHA-384 delivery digests** arrive on release N without configuration. A release-N consumer asks for delivery record `/4`, and a release-N registry serves it.
- **Stored SHA-384 values** arrive on release N+1 through the first-start rewrite. N+1 is a release that migrates stored values, so rolling it back means restoring a backup.
- **The `cnsa2` profile** is opt-in. It refuses every surface that does not meet CNSA 2.0 unless the operator names that surface as an exception, and it reports the result at startup.

## Configuration space

### Profile settings

| Setting | Values | Default | Read by |
|:--|:--|:--|:--|
| `PODIUM_CRYPTO_PROFILE` | `default`, `cnsa2` | `default` | The registry (`podium-server` and `podium serve`) at startup, `podium-mcp` at startup, `podium` commands per invocation, and the Python and TypeScript SDK clients at construction |
| `PODIUM_CRYPTO_EXCEPTIONS` | Comma-separated entries, each `<surface>` or `<surface>:cnsa1` | empty | The same processes. It has no effect under `default`. |

Rules for both settings:

- **Empty values.** An empty or white-space value of `PODIUM_CRYPTO_PROFILE` refuses startup or construction in every process. An unset variable means `default`.
- **Exception levels.** A bare exception entry admits the `default` behavior on that surface. A `:cnsa1` entry admits only the CNSA 1.0 algorithms on that surface: ECDSA P-384, ECDH P-384, and RSA of at least 3072 bits.
- **Name checks.**
  - An unknown surface name refuses startup with a message that lists the valid names.
  - A name that a later release retires produces a warning.
  - An exception that covers no violation produces a warning.
- **SDK entries.** The SDKs accept only bare entries for their own transport surfaces, refuse a `:cnsa1` entry on those surfaces, and ignore entries for surfaces they do not use.
- **No profile push.** Each process reads its own profile. The registry never sends its profile to consumers.
- **Older releases.** A release older than N ignores both variables and runs `default` without a warning. Each release-N process reports its profile in its startup posture line, in `podium version`, and in the SDK client's string form.
- **Shared environment.** An SDK reads `PODIUM_CRYPTO_PROFILE` from the process environment. A shell that exports `cnsa2` for `podium-mcp` also applies it to an SDK application started from that shell.

### Exception surfaces

| Surface | Covers | Levels |
|:--|:--|:--|
| `signing` | Registry, delivery, and anchor keys that are not ML-DSA-87 | bare |
| `stored-rows` | Stored-row signatures that cover `content_hash` (SHA-256), until the first N+1 start | bare |
| `content-pin` | `sha256:` content pins | bare |
| `listener` | A non-loopback bind of the registry, the registry metrics listener, or the MCP server metrics listener | bare |
| `identity` | Token signatures from OIDC providers and runtime issuers, and the TLS of discovery, JWKS, the device flow, and the web UI code exchange | bare or `:cnsa1` |
| `objectstore` | The registry's object store, its IAM credentials client, and consumers' presigned fetches | bare or `:cnsa1` |
| `postgres` | The metadata store and pgvector: TLS, `sslmode`, the client certificate, and SCRAM-SHA-256 authentication | bare or `:cnsa1` |
| `git-transport` | Git over HTTPS and SSH | bare or `:cnsa1` |
| `git-objects` | SHA-1 Git object IDs | bare |
| `attestation` | Keyless, certificate, and P-256 key-based attestation signers, the Sigstore and TUF endpoints, and attestation fetch from GitHub. `:cnsa1` admits P-384 key-based signers. | bare or `:cnsa1` |
| `webhooks` | Outbound webhook and notification webhook deliveries | bare or `:cnsa1` |
| `smtp` | Notification email | bare or `:cnsa1` |
| `audit-export` | HTTP and OTLP audit destinations | bare or `:cnsa1` |
| `tracing` | OTLP trace export | bare or `:cnsa1` |
| `embedding` | The embedding provider | bare or `:cnsa1` |
| `vector` | The external vector store | bare or `:cnsa1` |
| `registry-client` | A consumer's connection to the registry | bare or `:cnsa1` (bare only in the SDKs) |
| `url-probes` | URL checks at ingest | bare or `:cnsa1` |
| `verify-policy` | A consumer verification policy of `never` | bare |

The SDKs use `registry-client`, `identity`, `attestation`, and `objectstore` for their transport surfaces.

### Signing keys

| Setting | Values | Default | Notes |
|:--|:--|:--|:--|
| `PODIUM_SIGN_KEY_ALGORITHM` (new) | `ed25519`, `ml-dsa-87` | `ed25519` on release N, `ml-dsa-87` on release N+1 | Sets the algorithm of the registry key and the anchor key that a registry generates on first start, and the default of `podium admin signing-key generate --algorithm`. Under `cnsa2` generated keys are ML-DSA-87 regardless. An empty or white-space value refuses startup. |
| `podium admin signing-key generate --algorithm` and `rotate --algorithm` (new flag) | `ed25519`, `ml-dsa-87` | `generate`: the value of `PODIUM_SIGN_KEY_ALGORITHM`. `rotate`: the algorithm of the key it replaces. | The rotation keeps the previous public key on a `verify:` line. |
| `PODIUM_SIGN_KEY_PATH` (contents) | Lines may hold ML-DSA-87 values | unchanged | A `private:` line holds a 32-byte seed for ML-DSA-87 and a 64-byte value for Ed25519. A `public:` or `verify:` line holds 2592 bytes for ML-DSA-87 and 32 bytes for Ed25519. The reader identifies the algorithm from the length. |
| `PODIUM_SIGNATURE_VERIFY_KEY` and the SDK key lists (contents) | May list ML-DSA-87 public keys of about 3456 base64 characters | unchanged | A 32-byte seed pasted here reads as an Ed25519 public key and fails at the first verification with `materialize.signature_invalid`. |
| `PODIUM_AUDIT_SIGNING_KEY_PATH` (contents) | May hold an ML-DSA-87 key | unchanged | The registry still refuses an anchor key equal to a registry key, for keys of any algorithm. |
| `PODIUM_RUNTIME_KEYS_PATH` (contents) | May hold `ML-DSA-87` entries and `PS256`, `PS384`, and `PS512` entries | unchanged | An entry below the key minimum refuses startup and names the entry. |

### Settings whose meaning changes under `cnsa2`

| Setting | Under `default` | Under `cnsa2` |
|:--|:--|:--|
| `PODIUM_VERIFY_SIGNATURES` | unchanged | Forced to `always`. A value of `never` needs `verify-policy`. |
| `PODIUM_POSTGRES_DSN` and the pgvector DSN | unchanged, including every `sslmode` value | `sslmode=verify-full` is required, and the client certificate (the DSN's `sslcert`, `PGSSLCERT`, or `~/.postgresql/postgresql.crt`) must hold an ML-DSA-87 key, or a P-384 key at `postgres:cnsa1`. Password authentication uses SCRAM-SHA-256 and needs `postgres`. |
| `PODIUM_BIND`, `PODIUM_METRICS_ADDR`, and the MCP server metrics address | unchanged | A non-loopback address refuses startup unless `listener` is excepted. A registry loopback bind counts as fronted, so the bind guards treat it as non-loopback. |
| `PODIUM_ALLOW_PUBLIC_BIND` | unchanged | Required for a loopback-only `cnsa2` registry with no identity provider |
| `PODIUM_METRICS_TOKEN` | unchanged | Required for the registry's `/metrics` on a loopback bind |
| `PODIUM_AUDIT_TLS_CERT_FILE` and the OTLP client certificate | unchanged | The key must be ML-DSA-87, or P-384 at the `:cnsa1` level of its surface. |
| `OTEL_EXPORTER_OTLP[_TRACES]_CERTIFICATE`, `_CLIENT_CERTIFICATE`, `_CLIENT_KEY`, and `_TIMEOUT` | Read by Podium's policy package, with the same meaning as today | Same, plus the client certificate check |
| `PODIUM_REGISTRY`, webhook receiver URLs, and every other outbound URL | unchanged | A plain-HTTP URL to a non-loopback host is refused unless its surface is excepted. Git refuses `git://` remotes and non-loopback `http://` remotes. |

### Wire signals

| Signal | Sender | Values | Effect |
|:--|:--|:--|:--|
| `X-Podium-Delivery-Record` header, batch member `delivery_record` | Consumer | `3` (option B) | Option B serves `/3` for exactly `3`, and `/2` otherwise. |
| `X-Podium-Delivery-Digest` header, batch member `delivery_digest` (new) | Release-N consumer | `sha384` | A release-N registry that also receives `3` serves `/4`. Option B and 0.7.0 registries ignore the signal. |
| Response marker `delivery_record` | Registry | `2`, `3`, or `4` | The consumer reconstructs the version that the marker names, and refuses a `delivery_hash` whose tag does not match it. |
| Second webhook signature header (name open) | Registry | `sha384=<hex>` under the receiver's secret | Sent beside `X-Podium-Signature: sha256=<hex>`. Under `cnsa2` the SHA-256 header is omitted unless `webhooks` is excepted. |

### SDK runtime requirements

| SDK | Without an ML-DSA-87 key | With an ML-DSA-87 key, or under `cnsa2` |
|:--|:--|:--|
| TypeScript | Node 20 or later, as today | Node 24.8.0 or later, with OpenSSL 3.5 or later. Under `cnsa2` the SDK also needs `node:https`, and refuses a caller-supplied `fetcher` unless every surface it serves is excepted. |
| Python | cryptography 42 or later for the `verify` extra, as today | cryptography 48 or later, with OpenSSL 3.5 or later. Under `cnsa2` the SDK refuses construction unless its transport surfaces are excepted, because Python can restrict TLS 1.3 only process-wide, through `OPENSSL_CONF`. |

An SDK runs a known-answer test at construction when a configured delivery key, or a signer in its attestation policy, is ML-DSA-87. It refuses with `config.signature_provider_unavailable` if the runtime fails the test. The test rejects Node 24.6 and 24.7, which ignore the context string. `selfTest()` runs the same test on demand. The declared runtime floors do not change.

### Helm chart values

The chart gains values for `PODIUM_CRYPTO_PROFILE` and `PODIUM_CRYPTO_EXCEPTIONS`, and omits both variables when the values are unset. Under `cnsa2` the chart refuses to render unless `listener` is excepted, because the chart binds `0.0.0.0` for kubelet probes and may render an Ingress that terminates client TLS outside Podium's view. It also refuses to render unless `postgres` is excepted, because the bundled Postgres runs with `sslmode=disable` and managed Postgres offers no CNSA key exchange. A chart-rendered TLS front end inside the pod is open question 6 of the plan.

### Behavior with no setting

These rules apply to every deployment on release N:

- A verifier takes the signature algorithm from the trusted key.
- The registry-managed signer and verifier accept only `sha256` with 32 bytes and `sha384` with 48 bytes, in lower-case hex. Content pin syntax stays case-insensitive.
- Identity-provider and runtime keys need RSA of at least 2048 bits, and ECDSA keys need the curve that matches their algorithm. A JWKS key below the minimum is skipped and logged.
- Every outbound connection goes through the policy package, which reproduces each surface's current behavior under `default`.
- Ingest ignores and reports an attestation bundle whose artifact subject lacks a well-formed `sha256` digest.

## Configuration recipes

The startup refusal under `cnsa2` lists every remaining violation at once. Use it to confirm a list before relying on it.

### Default deployment

Change nothing. Upgrade to release N, and to release N+1 after it, following [the upgrade path](#upgrade-path).

### `cnsa2` on Kubernetes with SaaS dependencies

This recipe is for a chart install on release N that uses:

- a SaaS identity provider;
- AWS S3;
- managed or bundled Postgres;
- GitHub layers;
- the generated GitHub attestation workflow;
- Ed25519 keys, because the ML-DSA-87 rotation hasn't run yet.

It sets:

```text
PODIUM_CRYPTO_PROFILE=cnsa2
PODIUM_CRYPTO_EXCEPTIONS=listener,identity,objectstore,postgres,git-transport,git-objects,attestation,signing,stored-rows
```

Add these entries as they apply:

- `content-pin` when the deployment uses content pins;
- `webhooks`, `smtp`, `audit-export`, `tracing`, `embedding`, `vector`, or `url-probes` for each of those surfaces it configures against a peer without CNSA key exchange.

Remove entries as they stop applying:

- `signing`, after step 6 of the rotation;
- `stored-rows`, after the first N+1 start.

### `cnsa2` with self-hosted dependencies

A deployment reaches the shortest exception list when all of these hold:

- Its identity provider signs ML-DSA-87 tokens.
- Its Postgres server runs with `verify-full`, selects AES-256-GCM and the CNSA groups, and authenticates Podium by an ML-DSA-87 client certificate. Password authentication uses SCRAM-SHA-256, which needs `postgres`.
- Its object store and every other peer sit behind an OpenSSL 3.5 or later front end.
- Its registry binds loopback behind an OpenSSL 3.5 or later proxy restricted to `TLS_AES_256_GCM_SHA384`, `SecP384r1MLKEM1024`, and `MLKEM1024`.
- Its registry and anchor keys are ML-DSA-87.
- Its authors sign attestations with ML-DSA-87 keys.

Such a deployment needs `stored-rows` on release N. It also needs `git-objects` on every release if it has Git layers, because repositories use SHA-1 object IDs. A dependency that runs a Go TLS server (MinIO, the OpenTelemetry Collector, Caddy, or Traefik) selects AES-128-GCM, so it needs an OpenSSL front end or an exception.

### Single machine

A workstation registry under `cnsa2` sets `PODIUM_CRYPTO_PROFILE=cnsa2` before its first start, so that the keys it generates are ML-DSA-87. It names `stored-rows` on release N, and `git-objects` if it has Git layers.

Its `127.0.0.1` bind counts as fronted, which has two consequences:

- without an identity provider, it sets `PODIUM_ALLOW_PUBLIC_BIND=true` (or passes `--allow-public-bind`);
- its `/metrics` needs `PODIUM_METRICS_TOKEN`.

A registry started earlier with Ed25519 keys names `signing` until it rotates.

## Upgrade path

### Release N

**What changes with no setting changed:**

- **Delivery record.** Consumers ask for delivery record `/4`. The first revalidation after a consumer upgrades fetches each cached record in full, because the entity tag covers the record version. The registry sees a one-time increase in load.
- **Key minimums.** A JWKS key below the RSA minimum, or with a mismatched curve, is skipped. An identity provider whose JWKS holds only such keys fails every login. A runtime keys file entry below the minimum refuses startup.
- **Third-party attestation bundles.** Ingest ignores and reports bundles whose artifact subjects lack `sha256`. A bundle that mixes such a subject with valid ones is ignored whole, so under a `require` policy the other artifacts in that bundle lose their attestation.
- **Attestation output.** `podium attest` writes both `sha256` and `sha384` subject digests.
- **Webhooks.** Webhook and notification deliveries carry the second, SHA-384 signature header.
- **Digest tags.** `podium verify --content-hash` refuses an upper-case or unknown digest tag with exit code 2.

**Upgrade order.** Under `default`, registries and consumers upgrade in either order. A release-N consumer receives `/3` from an option B registry and `/4` from a release-N registry. A `cnsa2` consumer refuses `/2` and `/3`, so its registry upgrades first.

**Optional: rotate the registry key to ML-DSA-87.**

1. Upgrade every registry replica and every consumer to release N. Run `podium verify --self-test` on each consumer host and `selfTest()` in each SDK application. A TypeScript application needs Node 24.8.0 or later, and a Python application needs cryptography 48 or later with OpenSSL 3.5 or later.
2. Add the registry's new ML-DSA-87 public key to every consumer beside the Ed25519 key.
3. Run `podium admin signing-key rotate --algorithm ml-dsa-87`, staged across replicas as for any rotation.
4. Take a backup, then run `sign-stored-rows`. After this step a rollback below release N needs the reverse procedure in [Rolling back](#rolling-back) or the backup.
5. Remove the Ed25519 key from each consumer while it runs in `always-revalidate` or `offline-first` mode. A consumer that returns to `offline-only` first empties its content cache, or loads every cached artifact once.
6. When `sign-stored-rows` reports no row under the Ed25519 `key_id`, delete the Ed25519 `verify:` line from the registry key file, and restart the registry.

Each ML-DSA-87 signature adds about 6.2 KB to a response or a stored row, and a 100-entry batch grows by about 617 KB. The anchor key rotates the same way. Auditors keep the Ed25519 public key to verify earlier anchors, and verify new anchors with OpenSSL 3.5 or later under the context string `podium/audit-anchor/v1`.

**Optional: enable `cnsa2`.**

1. Upgrade every process that should honor the profile to release N, and confirm that each one reports the profile.
2. Start with the exceptions that the startup refusal lists.
3. Fix the stored registrations it names, such as a `git://` layer remote, through the running registry.
4. Remove each exception that is no longer needed.
5. Restart every other writer of a shared audit file, so that it continues with SHA-384 links.

**Optional: sign attestations with ML-DSA-87 (layer authors).**

1. Run `podium attest --format statement --root <root> --commit <commit> --public-key <file>`. For each statement it writes the statement, `<stem>.pae` (the bytes to sign), and `<stem>.mu` for an ML-DSA-87 key, the 64-byte value that a KMS with a raw-message limit signs instead. For a P-384 key it writes `<stem>.sha384` in place of `<stem>.mu`. Run the command in the signing environment, because a KMS that signs `<stem>.mu` cannot see the statement it covers.
2. Sign with the empty context. Use `openssl pkeyutl -sign -rawin` with a local key, AWS KMS or Google Cloud KMS with an `ML_DSA_87` key, or an HSM.
3. Run `podium attest import --root <root> --commit <commit> --public-key <file> --statement <file> --signature <file>`. Repeat the `--statement` and `--signature` pair for each statement, and pass `--signature-format base64` when the signer printed base64. The command recomputes the bytes, checks the subjects against the layer, builds the bundle, and verifies it.
4. Keep the existing P-256 bundle beside the new one. Register the new public key in a trust policy only after every registry and consumer that loads that policy runs release N.

OpenSSL writes ML-DSA private keys with the seed and the expanded key by default. Convert them with `openssl pkey -provparam ml-dsa.output_formats=seed-only` for tools that read seed-only keys.

**Optional: verify release signatures.** Release N publishes `SHA384SUMS` with a detached ML-DSA-87 signature. Verify it with OpenSSL 3.5 or later against the public key published in the repository.

### Release N+1

Release N+1 migrates stored values and follows the repository's procedure for such releases.

1. Upgrade consumers to release N or later.
2. Stop every release-N registry process, and take a backup.
3. Outside the default SQLite layout, run `sign-stored-rows --dry-run`, review the report, and run `sign-stored-rows --plan-digest=<digest>`. The registry refuses to start over a store that the rewrite has not recorded. On Helm the chart's migrate Job runs the rewrite, and the upgrade runs without `--atomic`.
4. Start release N+1. It writes `content_digest` for every row and re-signs it.
5. Remove the `stored-rows` exception from `cnsa2` deployments.
6. Write `sha384:` content pins only after the registry runs N+1.

**What changes with no setting changed:**

- **New keys.** Newly generated registry and anchor keys are ML-DSA-87. A new registry whose consumers run a release older than N, or run on older runtimes, sets `PODIUM_SIGN_KEY_ALGORITHM=ed25519`. `rotate` keeps the algorithm of the key it replaces. This default changes no earlier than the end of Node 22 LTS in April 2027.
- **`podium sign`.** It signs `content_digest`. `podium verify <artifact> --signature` tries `content_digest` and then `content_hash`, so signatures made on earlier releases still verify outside `cnsa2`. A signature made on N+1 does not verify on release N.
- **Lock files.** The lock `package_digest` moves to `/2`. `LockVersion` stays 2. A committed lock changes digests whenever team members on N and N+1 sync it, so a team upgrades its CLI together.

### SHA-384 audit chain by default

Release N+1 or N+2 makes new audit links SHA-384 for every deployment, as `cnsa2` deployments have had since release N. Podium verifiers accept files that mix 64-digit and 96-digit links. Before this release, two groups update their tooling:

- external chain verifiers, and SIEM rules that recompute `prev_hash`;
- auditors who rebuild the anchor message, which carries `sha384:` for a 96-digit head.

### Version skew

| Combination | Result |
|:--|:--|
| Option B registry, release-N consumer | Works with `/3`. A `cnsa2` consumer refuses. |
| Release-N registry, option B consumer | Works with `/3`. After the rotation, the consumer refuses ML-DSA-87 signatures. |
| 0.7.0 registry, release-N consumer | Works with `/2`, under option B's rules |
| Mixed release N-1 and N replicas | Under `default`, consumers alternate between `/3` and `/4`, which works with extra cache refetches. A key file with an ML-DSA-87 line makes N-1 replicas refuse to start. |
| Mixed release N and N+1 replicas | Not supported. Stop every release-N registry process first. |
| Release N+1 registry, release-N consumer | Works |
| New release N+1 registry, consumer older than N | The consumer refuses the ML-DSA-87 key unless the registry sets `PODIUM_SIGN_KEY_ALGORITHM=ed25519`. |
| Any process older than N with `PODIUM_CRYPTO_PROFILE=cnsa2` | Runs `default` without a warning |
| Release N-1 directly to N+1 | Not supported. Upgrade through release N. |

### Rolling back

**From release N to N-1.** Every item below fails closed on release N-1. Apply the remedies on release N, in order, before reverting the binaries.

| Data written on release N | Behavior on N-1 | Remedy on release N |
|:--|:--|:--|
| An ML-DSA-87 registry key, and stored rows re-signed under it | The registry, `podium-mcp`, and the SDKs refuse a key file with a 2592-byte line, and every re-signed row fails stored-row admission | Run `podium admin signing-key rotate --algorithm ed25519`, then run `sign-stored-rows` until it reports no row under the ML-DSA-87 `key_id`. Delete the ML-DSA-87 `verify:` line, restart, and remove the ML-DSA-87 key from every consumer's `PODIUM_SIGNATURE_VERIFY_KEY`, key file, and SDK key list. A backup taken before rotation step 4 is the alternative. |
| An ML-DSA-87 anchor key | The registry refuses to start | Generate or restore an Ed25519 anchor key, and keep the ML-DSA-87 public key for auditors. |
| ML-DSA-87 or `PS*` runtime keys | The registry refuses to start | Remove the entries. |
| P-384 or ML-DSA-87 signers in a trust policy | The policy, or the registry start, is refused | Remove them, keeping a P-256 signer. |
| 96-digit audit links | Verification reports a false gap on every pass | Start a new audit file. |
| `/4` records in an MCP cache | Offline modes refuse each record | Empty the content cache. |
| `PODIUM_CRYPTO_PROFILE=cnsa2` | N-1 ignores it and runs `default` without a warning | Treat the deployment as not under `cnsa2` until it runs release N again. |

**From release N+1 to N.** Restore the backup taken before the first N+1 start. Writes made on N+1 are lost, and `sha384:` content pins written after the upgrade no longer resolve.

**Below option B's 0.8.0.** Restore the backup taken before the 0.8.0 upgrade, as option B requires.

### Steps that a binary revert does not undo

- Re-signing stored rows under ML-DSA-87 (rotation step 4).
- The first N+1 start.
- A retention or erasure rewrite of an audit file under SHA-384, after which no SHA-256 link remains for an older verifier.
- Any rollback below option B's 0.8.0.

## Upgrade notes checklist

The upgrade notes and the changelog for each release state these items.

**Release N:**

- The `/4` request and the one-time refetch.
- The key minimums for JWKS and runtime keys, with the skip and refusal behavior.
- Ignored third-party bundles, and their effect under `require`.
- The second webhook header.
- The digest tag strictness of `podium verify --content-hash`.
- The ML-DSA-87 rotation procedure, its runtime checks, and its rollback remedies.
- The `cnsa2` profile, its surfaces, and its enablement procedure.
- The external attestation signing flow.
- The release signature.
- The FIPS build variant, labelled as using the in-process module until Go 1.27.5.

**Release N+1:**

- The procedure for a release that migrates stored values, and its backup-restore rollback.
- The ML-DSA-87 default for new keys, and `PODIUM_SIGN_KEY_ALGORITHM`.
- `podium sign` on `content_digest`, including the reverse-direction break.
- The lock `package_digest` change.
- The order for `sha384:` pins.

**SHA-384 audit chain release:**

- The audit link and anchor message change, for external verifiers.
