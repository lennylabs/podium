# Post-quantum cryptography: upgrade path and configuration

| Field | Value |
|:--|:--|
| Status | Draft, companion to `designs/pqc-cnsa2-plan.md` revision 17 |
| Date | 2026-12-04 |
| Branch | `design/pqc-cnsa2-plan` |
| Releases | 0.8.0 ships option B and, in a separate pull request, SHA-384 digests in delivery record `/3`. Release N, the first release after 0.8.0, ships the rest of the plan's Tier 1. Release N+1 ships Tier 2. |
| Audience | Registry operators, consumer operators (MCP server and `podium sync`), SDK users, layer authors, and auditors who verify Podium signatures or audit chains |

This page describes what changes when a deployment upgrades through 0.8.0, release N, and release N+1, which settings control the new behavior, and how to reach a CNSA 2.0 posture. The plan states the reason for each decision and defines the backlog IDs used here (T1.x, T2.x, and D1 to D7). The name of the SHA-384 webhook header is open (plan open question 5).

## Summary

- **SHA-384 delivery digests arrive in 0.8.0.** Option B's new delivery record `/3` carries SHA-384 digests, so they need no configuration.
- **No-settings upgrade to release N.** A deployment that upgrades to release N and changes no setting keeps working. Release N changes no default that affects a working configuration, with three exceptions listed in [Release N](#release-n):
  - keys that are already unsafe are refused;
  - attestation bundles from third-party tools whose artifact subjects lack a SHA-256 digest are ignored;
  - `podium verify --content-hash` refuses an unknown or upper-case digest tag.
- **ML-DSA-87 signing.** It is opt-in on release N through the existing key rotation, and the default for newly generated keys on release N+1.
- **Stored SHA-384 values** arrive on release N+1 through the first-start rewrite. N+1 is a release that migrates stored values, so rolling it back means restoring a backup.
- **The `cnsa2` profile** is opt-in and constrains cryptographic algorithms only. Wherever Podium uses cryptography, the profile refuses anything other than CNSA 2.0 unless the operator names that surface as an exception.
  - It does not turn on protections. Whether a connection uses TLS, whether a consumer verifies signatures, and which addresses Podium binds stay with the existing settings.
  - The posture table reports which surfaces lack TLS, which have TLS that can fall back to plaintext, and which have unverified deliveries.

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
  - An exception on a surface that startup decides produces a warning when it covers no violation. These are `signing`, the `sslmode`, password, and client certificate of `postgres`, `objectstore`, `git-objects`, and `attestation`.
  - The other surfaces are checked per connection or per request, so startup cannot tell whether their exceptions are still needed.
- **SDK entries.** The SDKs accept only bare entries for their own transport surfaces, refuse a `:cnsa1` entry on those surfaces, and ignore entries for surfaces they do not use.
- **Posture flags.** The startup posture table gives each surface one or more flags. The table reflects configuration, and per-connection flags accumulate at run time. Only a non-CNSA use without an exception refuses. The flags are:
  - *CNSA*: CNSA 2.0 cryptography.
  - *excepted*: non-CNSA cryptography under a named exception.
  - *no TLS*: the connection runs without TLS. This comes from the deployer's configuration, or from a peer downgrade that the policy client counts, such as an `https` redirect to `http`.
  - *opportunistic*: TLS that can fall back to plaintext, namely Postgres `prefer` and `allow`, and SMTP STARTTLS unless `PODIUM_NOTIFICATION_SMTP_TLS=required`.
  - *unauthenticated*: TLS that does not verify the peer, such as Postgres `require`.
  - *unverified*: a consumer verification policy of `never`.
  - *identifier*: a SHA-256 value with no security role.
- **No profile push.** Each process reads its own profile. The registry never sends its profile to consumers.
- **Older releases.** A release older than N ignores both variables and runs `default` without a warning. Each release-N process reports its profile in its startup posture line, in `podium version`, and in the SDK client's string form.
- **Shared environment.** An SDK reads `PODIUM_CRYPTO_PROFILE` from the process environment. A shell that exports `cnsa2` for `podium-mcp` also applies it to an SDK application started from that shell.

### Exception surfaces

| Surface | Covers | Evaluated | Levels |
|:--|:--|:--|:--|
| `signing` | Registry, delivery, and anchor keys that are not ML-DSA-87 | startup | bare |
| `stored-rows` | Stored-row signatures that cover `content_hash` (SHA-256). Reported automatically on release N until the first N+1 start. It is not a valid entry; naming it produces a warning. | by release | none |
| `content-pin` | `sha256:` content pins in requests and artifact references | per request | bare |
| `identity` | Token signatures from OIDC providers and runtime issuers, PKCE, and the TLS of discovery, JWKS, the device flow, and the web UI code exchange | per connection | bare or `:cnsa1` (bare only in the SDKs) |
| `objectstore` | The registry's object store and its IAM credentials client, SigV4 request signing (always used), and consumers' presigned fetches | startup (SigV4) and per connection | bare or `:cnsa1` (bare only in the SDKs) |
| `postgres` | The metadata store and pgvector: TLS, the client certificate, password authentication (SCRAM-SHA-256 or MD5, whatever `sslmode` says), and the fallback modes `prefer` and `allow` | startup (`sslmode`, password, client certificate) and per connection (server TLS) | bare or `:cnsa1` (bare only for `prefer` and `allow`) |
| `git-transport` | Git over HTTPS and SSH | per connection | bare or `:cnsa1` |
| `git-objects` | SHA-1 Git object IDs | startup | bare |
| `webhook-receiver` | Inbound webhook HMAC-SHA256 from Git forges | per delivery, so a deployment without push webhooks needs no entry | bare |
| `attestation` | Keyless, certificate, and P-256 attestation signers. `:cnsa1` admits P-384 signers, key-based or certificate with P-384 leaf, log, and timestamp keys. | startup | bare or `:cnsa1` |
| `sigstore` | TLS to the Sigstore and TUF endpoints, attestation fetch from GitHub, and Rekor log hashing | per connection | bare or `:cnsa1` (bare only in the SDKs) |
| `webhooks` | Outbound webhook and notification webhook deliveries | per connection | bare or `:cnsa1` |
| `smtp` | Notification email | per connection | bare or `:cnsa1` |
| `audit-export` | HTTP and OTLP audit destinations | per connection | bare or `:cnsa1` |
| `tracing` | OTLP trace export | per connection | bare or `:cnsa1` |
| `embedding` | The embedding provider | per connection | bare or `:cnsa1` |
| `vector` | The external vector store | per connection | bare or `:cnsa1` |
| `registry-client` | A consumer's connection to the registry | per connection | bare or `:cnsa1` (bare only in the SDKs) |
| `url-probes` | The HEAD probes that registry ingest and `podium lint` send to every link target in an artifact body. They apply whenever ingest or lint runs online. `PODIUM_INGEST_OFFLINE=true` or `podium lint --offline` turns them off. | per connection | bare or `:cnsa1` |

The SDKs use `registry-client`, `identity`, `sigstore`, and `objectstore` for their transport surfaces. `attestation` is a signer surface, so the SDKs accept `attestation:cnsa1`.

### Signing keys

| Setting | Values | Default | Notes |
|:--|:--|:--|:--|
| `podium admin signing-key generate --algorithm` and `rotate --algorithm` (new flag) | `ed25519`, `ml-dsa-87` | `generate`: the release default, `ed25519` on release N and `ml-dsa-87` on release N+1. `rotate`: the algorithm of the key it replaces. | The command reads no environment variable, as today. The rotation keeps the previous public key on a `verify:` line. |
| First-start key generation | none | The release default, or `ml-dsa-87` under `cnsa2` | Applies to the registry key and the anchor key when no key file exists. For another algorithm, run `generate --algorithm` before the first start. |
| `PODIUM_SIGN_KEY_PATH` (contents) | Lines may hold ML-DSA-87 values | unchanged | A `private:` line holds a 32-byte seed for ML-DSA-87 and a 64-byte value for Ed25519. A `public:` or `verify:` line holds 2592 bytes for ML-DSA-87 and 32 bytes for Ed25519. The reader identifies the algorithm from the length. |
| `PODIUM_SIGNATURE_VERIFY_KEY` and the SDK key lists (contents) | May list ML-DSA-87 public keys of about 3456 base64 characters | unchanged | A 32-byte seed pasted here reads as an Ed25519 public key and fails at the first verification with `materialize.signature_invalid`. |
| `PODIUM_AUDIT_SIGNING_KEY_PATH` (contents) | May hold an ML-DSA-87 key | unchanged | The registry still refuses an anchor key equal to a registry key, for keys of any algorithm. The anchor loader and `cnsa2` ignore `verify:` lines in this file. |
| `PODIUM_RUNTIME_KEYS_PATH` (contents) | May hold `ML-DSA-87` entries and `PS256`, `PS384`, and `PS512` entries | unchanged | An entry below the key minimum refuses startup and names the entry. |

### Settings whose meaning changes under `cnsa2`

| Setting | Under `default` | Under `cnsa2` |
|:--|:--|:--|
| `PODIUM_VERIFY_SIGNATURES` | unchanged | Unchanged. When the consumer verifies, it accepts only ML-DSA-87 keys. A value of `never` is flagged *unverified*. |
| `PODIUM_POSTGRES_DSN` and the pgvector DSN | unchanged, including every `sslmode` value | The effective `sslmode` is resolved as lib/pq resolves it: from the DSN, `PGSSLMODE`, the `require` default, `sslrootcert=system`, and `~/.postgresql/root.crt`. `require`, `verify-ca`, and `verify-full` negotiate CNSA TLS and check the server's leaf key, and the verifying modes also check its chain. `prefer` and `allow` need bare `postgres`. `disable` is flagged *no TLS*. A configured password needs `postgres` in every mode. A configured client certificate (the DSN's `sslcert`, `PGSSLCERT`, or `~/.postgresql/postgresql.crt`) must hold an ML-DSA-87 key, or a P-384 key at `postgres:cnsa1`. |
| `PODIUM_AUDIT_TLS_CERT_FILE` and the OTLP client certificate | unchanged | The key must be ML-DSA-87, or P-384 at the `:cnsa1` level of its surface. |
| `OTEL_EXPORTER_OTLP[_TRACES]_CERTIFICATE`, `_CLIENT_CERTIFICATE`, `_CLIENT_KEY`, and `_TIMEOUT` | Read by Podium's policy package, with the same meaning as today | Same, plus the client certificate check |
| `PODIUM_REGISTRY`, webhook receiver URLs, and every other outbound URL | unchanged | An `https` URL negotiates CNSA TLS. A plain-HTTP URL or a `git://` remote works as configured and is flagged *no TLS*. |
| `PODIUM_NOTIFICATION_SMTP_TLS` (new, independent of the profile) | `opportunistic` (default): STARTTLS when the server offers it, as today. `required`: a notification is not sent without STARTTLS. An empty value refuses startup. | Same values. STARTTLS uses the CNSA configuration. `opportunistic` is flagged *opportunistic*. |
| Git over SSH | `golang.org/x/crypto/ssh` defaults | CNSA 1.0 lists only: `ecdh-sha2-nistp384`, `aes256-gcm`, `ecdsa-sha2-nistp384` host keys, and P-384 agent signers. A server that negotiates these needs `git-transport:cnsa1`; any other server needs bare `git-transport`. |

### Delivery record `/3` (0.8.0)

Option B adds delivery record `/3`, which frames the serving layer. A consumer asks for it with `X-Podium-Delivery-Record: 3` or the batch member `delivery_record: 3`, and the response carries the marker `delivery_record: 3`. In 0.8.0, `/3` also frames:

- `content_digest`, the SHA-384 digest of the content serialization;
- for each resource, its SHA-384 hash beside the SHA-256 hash.

The `delivery_hash` of `/3` is `sha384:<hex>`. The registry computes these values per response, and serves `content_digest` and each resource's SHA-384 hash as response members. Record `/2` is unchanged and stays on SHA-256. A 0.7.0 registry serves `/2`, which a `default` consumer accepts and a `cnsa2` consumer refuses.

### Webhook signatures

Every outbound webhook and notification delivery carries a second header with `sha384=<hex>` under the receiver's secret, beside `X-Podium-Signature: sha256=<hex>`. The header's name is open. Under `cnsa2` the SHA-256 header is omitted unless `webhooks` is excepted.

### SDK runtime requirements

| SDK | Without an ML-DSA-87 key | With an ML-DSA-87 key | Under `cnsa2` |
|:--|:--|:--|:--|
| TypeScript | Node 20 or later, as today | Node 24.8.0 or later, with OpenSSL 3.5 or later | Plain-HTTP URLs go through `node:http`. Each TLS surface without an exception goes through a CNSA agent, which needs Node 24.8.0 or later and `node:https`. Presigned URLs arrive in responses and are checked per connection. A caller-supplied `fetcher` is refused unless every surface it serves is excepted. |
| Python | cryptography 42 or later for the `verify` extra, as today | cryptography 48 or later, with OpenSSL 3.5 or later | Construction is refused only when one of its surfaces would negotiate TLS without an exception, because Python restricts TLS 1.3 only process-wide, through `OPENSSL_CONF`. Plain-HTTP URLs need no exception. |

An SDK runs a known-answer test at construction when a configured delivery key, or a signer in its attestation policy, is ML-DSA-87. It refuses with `config.signature_provider_unavailable` if the runtime fails the test. The test rejects Node 24.6 and 24.7, which ignore the context string. `selfTest()` runs the same test on demand. The declared runtime floors do not change.

### Helm chart values

The chart gains values for `PODIUM_CRYPTO_PROFILE` and `PODIUM_CRYPTO_EXCEPTIONS`, and omits both variables when the values are unset. It refuses nothing on behalf of the profile.

- **Bundled Postgres.** It connects with a password over `sslmode=disable`, so it needs `postgres` and is flagged *excepted* and *no TLS*.
- **Inbound path.** The chart's service port is plaintext, and an Ingress that terminates client TLS is outside Podium's view.

A chart-rendered TLS front end inside the pod is open question 6 of the plan.

### Behavior with no setting

These rules apply to every deployment on release N:

- A verifier takes the signature algorithm from the trusted key.
- The registry-managed signer and verifier accept only `sha256` with 32 bytes and `sha384` with 48 bytes, in lower-case hex. This rule ships in 0.8.0 with record `/3`. Content pin syntax stays case-insensitive.
- Identity-provider and runtime keys need RSA of at least 2048 bits, and ECDSA keys need the curve that matches their algorithm. A JWKS key below the minimum is skipped and logged.
- Every outbound connection goes through the policy package, which reproduces each surface's current behavior under `default`.
- Ingest ignores and reports an attestation bundle whose artifact subject lacks a well-formed `sha256` digest.

## Configuration recipes

The startup refusal under `cnsa2` lists every violation that configuration shows, at once. It cannot see whether a peer of a per-connection surface supports CNSA 2.0, and such a peer shows up as a refusal at run time. Before relying on a list, add an exception for every per-connection surface whose peer lacks CNSA support.

### Default deployment

Change nothing. Upgrade to 0.8.0, release N, and release N+1 in turn, following [the upgrade path](#upgrade-path).

### `cnsa2` on Kubernetes with SaaS dependencies

This recipe is for a chart install on release N that uses:

- a SaaS identity provider;
- S3;
- the bundled Postgres, or a managed Postgres with a password;
- GitHub layers with push webhooks;
- the generated GitHub attestation workflow;
- Ed25519 keys, because the ML-DSA-87 rotation hasn't run yet.

It sets:

```text
PODIUM_CRYPTO_PROFILE=cnsa2
PODIUM_CRYPTO_EXCEPTIONS=identity,objectstore,postgres,git-transport,git-objects,webhook-receiver,attestation,sigstore,url-probes,signing
```

Add these entries as they apply:

- `content-pin` when requests or artifact references use content pins;
- `webhooks`, `smtp`, `audit-export`, `tracing`, `embedding`, or `vector` for each of those surfaces it configures against a peer without CNSA key exchange.

Two substitutions are possible:

- set `PODIUM_INGEST_OFFLINE=true` in place of `url-probes`;
- drop `signing` after step 8 of the rotation.

### `cnsa2` with self-hosted dependencies

A deployment reaches the shortest exception list when all of these hold:

- Its identity provider signs ML-DSA-87 tokens.
- Its Postgres server selects AES-256-GCM and the CNSA groups, presents an ML-DSA-87 certificate, and authenticates Podium by an ML-DSA-87 client certificate instead of a password.
- Its object store and every other peer sit behind an OpenSSL 3.5 or later front end.
- Its registry and anchor keys are ML-DSA-87.
- Its authors sign attestations with ML-DSA-87 keys.

Such a deployment still needs:

- `objectstore`, because S3-compatible stores always sign requests with SigV4;
- `url-probes`, or `PODIUM_INGEST_OFFLINE=true`, whenever artifacts link public URLs;
- `content-pin` if it uses content pins;
- `git-objects` if it has Git layers, and `webhook-receiver` if Git forges send it push webhooks.

A dependency that runs a Go TLS server (MinIO, the OpenTelemetry Collector, Caddy, or Traefik) selects AES-128-GCM, so it needs an OpenSSL front end or an exception. The inbound path is outside the profile. The plan's T1.11 describes an OpenSSL front end for it.

### Single machine

A workstation registry under `cnsa2` sets `PODIUM_CRYPTO_PROFILE=cnsa2` before its first start, so that the keys it generates are ML-DSA-87. It names these exceptions as they apply:

- `url-probes`, or it sets `PODIUM_INGEST_OFFLINE=true`;
- `content-pin` if it uses content pins;
- `objectstore` if it uses an S3-compatible store;
- `postgres` if it uses Postgres with a password;
- `git-objects` for any Git layer, `git-transport` for a Git host without CNSA TLS, and `webhook-receiver` if Git forges send it push webhooks.

Its bind and the bind guards behave as they do without the profile. A registry started earlier with Ed25519 keys names `signing` until it rotates.

### `cnsa2` consumer

A `podium-mcp`, `podium sync`, or SDK consumer under `cnsa2` names these exceptions as they apply:

- `registry-client` when its registry sits behind a front end without CNSA support, which today includes every chart Ingress;
- `objectstore` for presigned fetches from a cloud store;
- `signing` while it holds an Ed25519 registry key;
- `content-pin` when it loads pinned references;
- `identity` when it signs in against a SaaS identity provider;
- `attestation` and `sigstore` when its attestation policy accepts keyless signers.

## Upgrade path

### 0.8.0

0.8.0 ships option B and the SHA-384 additions to record `/3`. Option B describes its own upgrade, including its backup-restore rollback floor. For this plan, two things matter:

- once registry and consumer both run 0.8.0, delivery digests are SHA-384;
- the registry-managed signer and verifier refuse unknown digest tags.

### Release N

**What changes with no setting changed:**

- **Key minimums.** A JWKS key below the RSA minimum, or with a mismatched curve, is skipped. An identity provider whose JWKS holds only such keys fails every login. A runtime keys file entry below the minimum refuses startup.
- **Third-party attestation bundles.** Ingest ignores and reports bundles whose artifact subjects lack `sha256`. A bundle that mixes such a subject with valid ones is ignored whole, so under a `require` policy the other artifacts in that bundle lose their attestation.
- **Attestation output.** `podium attest` writes both `sha256` and `sha384` subject digests.
- **Webhooks.** Webhook and notification deliveries carry the second, SHA-384 signature header.
- **Digest tags.** `podium verify --content-hash` refuses an upper-case or unknown digest tag with exit code 2.

**Upgrade order.** Under `default`, registries and consumers upgrade in either order. A `cnsa2` consumer refuses `/2`, so its registry runs 0.8.0 or later.

**Optional: rotate the registry key to ML-DSA-87.** This follows the existing rotation procedure in `docs/signing-and-attestation/registry/delivery-keys.md`.

1. Upgrade every registry replica and every consumer to release N. Run `podium verify --self-test` on each consumer host and `selfTest()` in each SDK application. A TypeScript application needs Node 24.8.0 or later, and a Python application needs cryptography 48 or later with OpenSSL 3.5 or later.
2. Back up the key file and the store.
3. Run `podium admin signing-key rotate --algorithm ml-dsa-87`, with `--staged-out` across replicas.
4. Give every consumer the printed key set, which holds the ML-DSA-87 key beside the Ed25519 key.
5. Restart the registry.
6. Run `sign-stored-rows`.
7. Remove the Ed25519 key from each consumer while it runs in `always-revalidate` or `offline-first` mode. A consumer that returns to `offline-only` first empties its content cache, or loads every cached artifact once.
8. When `sign-stored-rows` reports no row under the Ed25519 `key_id`, delete the Ed25519 `verify:` line from the registry key file, and restart the registry.

From step 3 for the registry, which rewrites its key file in place, and step 4 for consumers, a rollback below release N needs the reverse procedure in [Rolling back](#rolling-back), or the backup from step 2.

Each ML-DSA-87 signature adds about 6.2 KB to a response or a stored row, and a 100-entry batch grows by about 617 KB.

The anchor key is not part of the verification key set. Replace it with `podium admin signing-key generate --algorithm ml-dsa-87` at a new path, or with `rotate` followed by deleting the `verify:` line, and restart. Give auditors the new public key. They keep the Ed25519 key for earlier anchors, and verify new anchors with OpenSSL 3.5 or later under the context string `podium/audit-anchor/v1`.

**Optional: enable `cnsa2`.**

1. Upgrade every process that should honor the profile to release N, and confirm that each one reports the profile.
2. Start with the exceptions that the startup refusal lists, plus every per-connection surface whose peer lacks CNSA support.
3. Fix the stored registrations it names through the running registry. An example is a layer whose Git transport needs an exception.
4. Remove each startup-decided exception that the warning names. Remove a per-connection exception only after its peer is known to support CNSA 2.0, because a run-time refusal is the first sign of a mistake.
5. Restart every other writer of a shared audit file, so that it continues with SHA-384 links.

**Optional: sign attestations with ML-DSA-87 (layer authors).**

1. Run `podium attest --format statement --root <root> --commit <commit> --public-key <file>`. For each statement `podium-statement-<n>.json` it writes:
   - `podium-statement-<n>.pae`, the bytes to sign;
   - for an ML-DSA-87 key, `podium-statement-<n>.mu`, the 64-byte value that a KMS with a raw-message limit signs instead;
   - for a P-384 key, `podium-statement-<n>.sha384` in place of the `.mu` file.

   Run the command in the signing environment, because a KMS that signs the `.mu` file cannot see the statement it covers.
2. Sign each statement:
   - ML-DSA-87: sign the `.pae` file with the empty context (`openssl pkeyutl -sign -rawin`), or sign the `.mu` file with a KMS in its external-μ mode.
   - P-384: sign the `.pae` file with SHA-384 (`openssl pkeyutl -sign -rawin -digest sha384`), or sign the prehash in the `.sha384` file.

   AWS KMS, Google Cloud KMS, and HSMs work the same way.
3. Run `podium attest import --root <root> --commit <commit> --public-key <file> --statement <file> --signature <file>`.
   - Repeat the `--statement` and `--signature` pair for each statement.
   - Pass `--signature-format base64` when the signer printed base64.
   - Bundle operands may be combined with the pairs in one run, and pruning considers every bundle that the run writes.

   The command recomputes the bytes, checks the subjects against the layer, builds the bundle, and verifies it.
4. Keep the existing P-256 bundle beside the new one. Register the new public key in a trust policy only after every registry and consumer that loads that policy runs release N.

OpenSSL writes ML-DSA private keys with the seed and the expanded key by default. Convert them with `openssl pkey -provparam ml-dsa.output_formats=seed-only` for tools that read seed-only keys.

**Optional: verify release signatures.** Release N publishes `SHA384SUMS` with a detached ML-DSA-87 signature. Verify it with OpenSSL 3.5 or later against the public key published in the repository.

### Release N+1

Release N+1 migrates stored values and follows the repository's procedure for such releases.

1. Upgrade consumers to release N or later.
2. Stop every release-N registry process, and take a backup.
3. Outside the default SQLite layout, run `sign-stored-rows --dry-run` from the N+1 binary, review the report, and run `sign-stored-rows --plan-digest=<digest>`. The registry refuses to start over a store that the rewrite has not recorded. On Helm the chart's migrate Job runs the rewrite, and the upgrade runs without `--atomic`.
4. Start release N+1. It writes `content_digest` for every row and re-signs it, and the posture stops reporting `stored-rows`.
5. Write `sha384:` content pins only after the registry runs N+1.

**What changes with no setting changed:**

- **New keys.** Newly generated registry and anchor keys are ML-DSA-87. A new registry whose consumers run a release older than N, or run on older runtimes, runs `podium admin signing-key generate --algorithm ed25519` for its registry key and anchor key before the first start. `rotate` keeps the algorithm of the key it replaces. This default changes no earlier than the end of Node 22 LTS in April 2027.
- **`podium sign`.** It signs `content_digest`. `podium verify <artifact> --signature` tries `content_digest` and then `content_hash`, so signatures made on earlier releases still verify outside `cnsa2`. A signature made on N+1 does not verify on release N.
- **Lock files.** The lock `package_digest` moves to `/2`. `LockVersion` stays 2. A committed lock changes digests whenever team members on N and N+1 sync it, so a team upgrades its CLI together.

### SHA-384 audit chain by default

Release N+1 or N+2 makes new audit links SHA-384 for every deployment, as `cnsa2` deployments have had since release N. Podium verifiers accept files that mix 64-digit and 96-digit links. Before this release, two groups update their tooling:

- external chain verifiers, and SIEM rules that recompute `prev_hash`;
- auditors who rebuild the anchor message, which carries `sha384:` for a 96-digit head.

### Version skew

| Combination | Result |
|:--|:--|
| 0.8.0 or later registry, 0.8.0 or later consumer | `/3` with SHA-384 delivery digests |
| 0.7.0 registry, 0.8.0 or later consumer | `/2`, under option B's rules. A `cnsa2` consumer refuses. |
| Release-N registry, 0.8.0 consumer | Works. After the rotation, the consumer refuses ML-DSA-87 signatures. |
| Mixed release N-1 and N replicas | Works under `default`. A key file with an ML-DSA-87 line makes N-1 replicas refuse to start. |
| Mixed release N and N+1 replicas | Not supported. Stop every release-N registry process first. |
| Release N+1 registry, release-N consumer | Works |
| New release N+1 registry, consumer older than N | The consumer refuses the ML-DSA-87 key unless the registry's keys were generated with `--algorithm ed25519` before its first start. |
| Any process older than N with `PODIUM_CRYPTO_PROFILE=cnsa2` | Runs `default` without a warning |
| 0.8.0 directly to N+1 | Not supported. Upgrade through release N. |

### Rolling back

**From release N to 0.8.0.** Every item below fails closed on 0.8.0. Apply the remedies on release N, in order, before reverting the binaries.

| Data written on release N | Behavior on 0.8.0 | Remedy on release N |
|:--|:--|:--|
| An ML-DSA-87 registry key, and stored rows re-signed under it | The registry, `podium-mcp`, and the SDKs refuse a key file or key list with a 2592-byte value, and every re-signed row fails stored-row admission | Rotate back with the existing rotation procedure, using `--algorithm ed25519`. Give every consumer the printed key set before the restart (with `--staged-out` across replicas), and restart. Run `sign-stored-rows` until it reports no row under the ML-DSA-87 `key_id`, delete that `verify:` line, restart, and remove the ML-DSA-87 key from every consumer's set. The alternative is to restore the key file and store from the backup of rotation step 2, together, and remove the ML-DSA-87 key from every consumer's set. |
| An ML-DSA-87 anchor key | The registry refuses to start | Generate or restore an Ed25519 anchor key, and keep the ML-DSA-87 public key for auditors. |
| ML-DSA-87 or `PS*` runtime keys | The registry refuses to start | Remove the entries. |
| P-384 or ML-DSA-87 signers in a trust policy | The policy, or the registry start, is refused | Remove them, keeping a P-256 signer. |
| 96-digit audit links | Verification reports a false gap on every pass | Start a new audit file. |
| `PODIUM_CRYPTO_PROFILE=cnsa2` | 0.8.0 ignores it and runs `default` without a warning | Treat the deployment as not under `cnsa2` until it runs release N again. |
| Webhook receivers that verify only the SHA-384 header | 0.8.0 sends only `X-Podium-Signature: sha256=` | Re-enable SHA-256 verification on each receiver. |

**From release N+1 to N.** Restore the backup taken before the first N+1 start, and revert the registry and its consumers together.

- Writes made on N+1 are lost. Versions ingested on N+1 disappear from the registry while offline caches may keep them, and `sha384:` content pins written after the upgrade no longer resolve.
- Consumers need no cache clear for the record format, because N+1 serves the same `/3` as N.
- The restore also removes the N+1 completion marker, so the next N+1 upgrade runs the rewrite again.

**Below 0.8.0.** Restore the backup taken before the 0.8.0 upgrade, as option B requires.

### Steps that a binary revert does not undo

- Rotating the registry key file to ML-DSA-87 (rotation step 3), or giving consumers an ML-DSA-87 key (rotation step 4).
- The first N+1 start.
- A retention or erasure rewrite of an audit file under SHA-384, after which no SHA-256 link remains for an older verifier.
- Any rollback below 0.8.0.

## Upgrade notes checklist

The upgrade notes and the changelog for each release state these items.

**0.8.0:**

- SHA-384 digests in record `/3`.
- The digest tag rule of the registry-managed signer and verifier.

**Release N:**

- The key minimums for JWKS and runtime keys, with the skip and refusal behavior.
- Ignored third-party bundles, and their effect under `require`.
- The second webhook header.
- `PODIUM_NOTIFICATION_SMTP_TLS`.
- The digest tag strictness of `podium verify --content-hash`.
- The ML-DSA-87 rotation procedure, its runtime checks, and its rollback remedies.
- The `cnsa2` profile, its surfaces, its posture flags, and its enablement procedure.
- The external attestation signing flow.
- The release signature.
- The FIPS build variant, labelled as using the in-process module until Go 1.27.5.

**Release N+1:**

- The procedure for a release that migrates stored values, and its backup-restore rollback.
- The ML-DSA-87 default for new keys, and `generate --algorithm ed25519` for registries that serve older consumers.
- `podium sign` on `content_digest`, including the reverse-direction break.
- The lock `package_digest` change.
- The order for `sha384:` pins.

**SHA-384 audit chain release:**

- The audit link and anchor message change, for external verifiers.
