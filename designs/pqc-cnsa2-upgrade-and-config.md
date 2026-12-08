# Post-quantum cryptography: upgrade path and configuration

| Field | Value |
|:--|:--|
| Status | Draft, companion to `designs/pqc-cnsa2-plan.md` revision 31 |
| Date | 2026-12-07 |
| Branch | `design/pqc-cnsa2-plan` |
| Releases | 0.8.0 (released) shipped SHA-384 digests in delivery record version 3. Release N is 0.9.0, which also carries issue #345, and ships the plan's Tier 1 and Tier 2. |
| Audience | Registry operators, consumer operators (MCP server and `podium sync`), SDK users, layer authors, and auditors who verify Podium signatures or audit chains |

This page describes what changes when a deployment upgrades from 0.8.0 to 0.9.0, which settings control the new behavior, and how to reach a CNSA 2.0 posture. The plan states the reason for each decision, and the T-numbers here refer to its backlog. The name of the SHA-384 webhook header is open (plan open question 5).

## Summary

- **New registries sign with ML-DSA-87.** A registry started for the first time on 0.9.0 generates ML-DSA-87 registry and anchor keys and serves delivery record version 4. Consumers older than 0.9.0 receive an upgrade notice from it.
- **New deployments are CNSA 2.0 by default.** Every signature key, integrity digest, and keyed MAC that Podium generates for a new deployment uses a CNSA 2.0 algorithm: ML-DSA-87 keys, SHA-384 audit links in a new `audit-event.v2` record schema for a new deployment, SHA-384 erasure tombstones, and SHA-384 lock digests where the accepted attestation lists one. Podium's own TLS clients support the CNSA hybrid group `SecP384r1MLKEM1024`. The exceptions are named: existing keys and the audit chain of an existing deployment, which their operator moves with a startup warning; the audit chain of `podium-mcp`, which writes v2 only when configured or when it appends to a v2 file; the SHA-256 webhook header kept beside the SHA-384 header for external receivers; keyless `podium sign`, `podium attest --format checksums`, the generated GitHub attestation workflow, and the SHA-256 attestation subjects and `/1` lock digests that Sigstore and the hidden-version filter need; SHA-256 identifiers; the MACs and hashes that a peer's protocol fixes; and TLS sessions, whose groups and cipher suites the peer chooses. A later release switches the audit chain of every deployment and every `podium-mcp` to SHA-384.
- **Existing registries keep their keys and audit format.** An existing registry keeps its Ed25519 key, serves version 3 as 0.8.0 does, and keeps writing v1 audit records to every destination. It logs a warning for each, with the procedure: the existing key rotation, and `PODIUM_AUDIT_SCHEMA=2`.
- **Few changes without a setting.** Apart from issue #345 and the built-in `cli` and `sdk` minimums of 0.8.0, which refuse 0.7.0 CLIs and SDKs, an existing deployment that upgrades to 0.9.0 and changes no setting keeps working. The changes are listed in [0.9.0](#090-release-n): keys that are already unsafe are refused, record version 2 is no longer served, `podium sign --content-hash sha384:` under an Ed25519 key is refused, a `sha256:` plan digest is refused, erasure tombstones become SHA-384, lock digests change where an attestation lists a SHA-384 digest, `podium attest` writes SHA-384 subject digests, webhooks gain a SHA-384 header, and the posture log warns about 256-bit elliptic-curve keys and a SHA-256 audit chain.
- **Author attestations accept P-384 and ML-DSA-87 keys.** Authors can move off P-256 keys, and the procedure ends by deleting the P-256 signer from each trust policy.
- **The `cnsa2` profile** is opt-in and constrains cryptographic algorithms only. Wherever Podium uses cryptography, the profile refuses anything other than CNSA 2.0 unless the operator names that surface as an exception, and it reports the hashes that a peer's protocol fixes. It does not turn on protections: whether a connection uses TLS, whether a consumer verifies signatures, and which addresses Podium binds stay with the existing settings.

## Configuration space

### Profile settings

| Setting | Values | Default | Read by |
|:--|:--|:--|:--|
| `PODIUM_CRYPTO_PROFILE` | `default`, `cnsa2` | `default` | The registry (`podium-server` and `podium serve`) at startup, `podium-mcp` at startup, `podium` commands per invocation, and the Python and TypeScript SDK clients at construction |
| `PODIUM_CRYPTO_EXCEPTIONS` | Comma-separated entries, each `<surface>` or `<surface>:cnsa1` where the surface allows it | empty | The same processes. It has no effect under `default`. |

Rules for both settings:

- **Empty values.** An empty or white-space value of `PODIUM_CRYPTO_PROFILE` refuses startup or construction in every process. An unset variable means `default`.
- **Exception levels.** A bare entry admits the `default` behavior on that surface. A `:cnsa1` entry admits, on a TLS surface, TLS 1.3 with AES-256-GCM, a P-384-based or ML-KEM-1024-based group, and a P-384 or ML-DSA-87 leaf key, with RSA of at least 3072 bits for JWS and certificate-chain signatures only. On `attestation` it admits P-384 key-based signers. It never admits SHA-256, MD5, HMAC-SHA256, TLS 1.2, or a 256-bit curve.
- **Name checks.** An unknown surface name refuses the start of a Go process with a message that lists the valid names. A name that a later release retires produces a warning in that release.
- **SDK entries.** The SDKs use the names of their own surfaces (`registry-client`, `identity`, `sigstore`, `objectstore`, `attestation`, `signing`, and `content-pin`) and ignore names they do not use or do not know. They accept only bare entries for their TLS surfaces and refuse a `:cnsa1` entry on one with a named error; `attestation:cnsa1` is accepted.
- **No profile push.** Each process reads its own profile. The registry never sends its profile to consumers.
- **Older releases.** A release older than 0.9.0 ignores both variables and runs `default` without a warning. The registry and `podium-mcp` report the profile in their posture log, and `podium version` reports it.
- **Shared environment.** An SDK reads `PODIUM_CRYPTO_PROFILE` and `PODIUM_CRYPTO_EXCEPTIONS` from the process environment. A shell that exports them for `podium-mcp` also applies them to an SDK application started from that shell.

### Exception surfaces

| Surface | Covers | Decided | Levels |
|:--|:--|:--|:--|
| `signing` | Registry, delivery, and anchor keys that are not ML-DSA-87 | startup | bare |
| `content-pin` | `sha256:` content pins in requests and artifact references, and `sha256:` values given to registry-managed `podium sign` and `podium verify --content-hash` (keyless signing falls under `attestation`) | per request | bare |
| `identity` | Token signatures from OIDC providers and runtime issuers, and the TLS of discovery, JWKS, the device flow, and the web UI code exchange | startup (runtime keys file) and per connection | bare or `:cnsa1` |
| `objectstore` | The TLS of the registry's object store, its IAM credentials client, and consumers' presigned fetches | per connection | bare or `:cnsa1` |
| `postgres` | The TLS of the metadata store and pgvector, the client certificate, and the fallback modes `prefer` and `allow` | startup (`sslmode`, client certificate) and per connection (server TLS) | bare or `:cnsa1`; bare only for `prefer` and `allow` |
| `git-transport` | Git over HTTPS and SSH | per connection | bare or `:cnsa1`; bare only for SSH |
| `attestation` | Keyless, certificate, and P-256 key-based attestation signers; `:cnsa1` admits P-384 key-based signers | startup (configured signers) and per bundle | bare or `:cnsa1` |
| `sigstore` | TLS to the Sigstore and TUF endpoints and attestation fetch from GitHub | per connection | bare or `:cnsa1` |
| `webhooks` | Outbound webhook and notification webhook deliveries, including the SHA-256 header | per connection | bare or `:cnsa1` |
| `smtp` | Notification email | per connection | bare or `:cnsa1` |
| `audit-export` | HTTP and OTLP audit destinations | per connection | bare or `:cnsa1` |
| `tracing` | OTLP trace export | per connection | bare or `:cnsa1` |
| `embedding` | The embedding provider | per connection | bare or `:cnsa1` |
| `vector` | The external vector store | per connection | bare or `:cnsa1` |
| `registry-client` | A consumer's connection to the registry | per connection | bare or `:cnsa1` |
| `url-probes` | The HEAD probes that registry ingest and `podium lint` send to every link target in an artifact body. `PODIUM_INGEST_OFFLINE=true` or `podium lint --offline` turns them off. | per connection | bare or `:cnsa1` |

### Hashes fixed by a protocol

These primitives have no CNSA form. The posture reports each one as *by protocol* under its surface, and none needs an exception entry. The list is closed and fixed in the spec.

| Primitive | Surface | Operator action |
|:--|:--|:--|
| SigV4 request signing (HMAC-SHA256) | `objectstore` | None available |
| Postgres password authentication as the server selects it: SCRAM-SHA-256, MD5, or cleartext | `postgres` | Set `password_encryption = scram-sha-256` and `scram-sha-256` lines in `pg_hba.conf`, or authenticate with a client certificate. lib/pq cannot refuse a method the server requests. |
| PKCE `S256` | `identity` | None available |
| Git SHA-1 object IDs | `git-transport` | Require attestation on Git layers where content integrity matters |
| Inbound forge webhook HMAC-SHA256 (GitHub and Bitbucket) | the webhook receiver | None available. GitLab sends a shared token, which involves no hash. |

### Posture

The registry and `podium-mcp` log a posture table at startup; CLI commands and the SDKs log none. Each row names a surface, its state, and the effective setting as text, for example `postgres: excepted, sslmode=require`. Under `cnsa2` the states are *cnsa2*, *excepted:cnsa1*, *excepted*, *by protocol*, *no cryptography*, and *unanchored*. *No cryptography* covers a connection without TLS, a registry with `PODIUM_SIGN=none`, an outbound receiver with no secret, and a consumer whose verification policy is `never`. *Unanchored* is an audit chain with no anchor signer, reported with its link algorithm. A startup-decided exception that covers no violation is marked in its row.

Under both profiles, the table warns about each use of a 256-bit elliptic curve:

- an Ed25519 registry or anchor key;
- a consumer key set that holds an Ed25519 key beside an ML-DSA-87 key;
- a P-256 key-based signer in a registry or consumer trust policy;
- an `ES256` or `EdDSA` runtime key;
- a P-256 or Ed25519 TLS client certificate key.

It also warns about a registry's audit chain that is still `audit-event.v1`; `podium-mcp` reports its own v1 chain without a warning. Under `default` these rows refuse nothing. A JWKS key that is `ES256` or `EdDSA` logs a warning the first time its key ID is fetched, and an Ed25519 or P-256 SSH user key from an agent logs a warning at its first use. A bundle whose only verified time is a Rekor v1 signed entry timestamp logs a line once per signer and instance. A refresh of a Sigstore trusted root that changes its set of CA, timestamp-authority, or log keys logs a notice.

### Signing keys

| Setting | Values | Default | Notes |
|:--|:--|:--|:--|
| `podium admin signing-key generate --algorithm` and `rotate --algorithm` (new flag) | `ed25519`, `ml-dsa-87` | `generate`: `ml-dsa-87`. `rotate`: the algorithm of the key it replaces. | The command reads no environment variable, as today. `rotate` keeps the previous public key on a `verify:` line and warns when it writes an Ed25519 key. |
| First-start key generation | none | `ml-dsa-87` | Applies to the registry key and the anchor key when no key file exists. A new registry whose consumers run a release older than 0.9.0, or whose SDK consumers run Node 22 or cryptography earlier than 48, runs `generate --algorithm ed25519` for both keys before the first start. |
| `PODIUM_SIGN_KEY_PATH` (contents) | Lines may hold ML-DSA-87 values | unchanged | A `private:` line holds a 32-byte seed for ML-DSA-87 and a 64-byte value for Ed25519. A `public:` or `verify:` line holds 2592 bytes for ML-DSA-87 and 32 bytes for Ed25519. The reader identifies the algorithm from the length. |
| `PODIUM_SIGNATURE_VERIFY_KEY` and the SDK key lists (contents) | May list ML-DSA-87 public keys of about 3456 base64 characters | unchanged | A 32-byte seed pasted here reads as an Ed25519 public key and fails at the first verification with `materialize.signature_invalid`. A 0.8.0 consumer refuses an ML-DSA-87 key at startup; give the key only to consumers that run 0.9.0. |
| `PODIUM_AUDIT_SIGNING_KEY_PATH` (contents) | May hold an ML-DSA-87 key | unchanged | The registry still refuses an anchor key equal to a registry key, for keys of any algorithm. Replace an Ed25519 anchor key with `generate --algorithm ml-dsa-87` at a new path. |
| `PODIUM_RUNTIME_KEYS_PATH` (contents) | May hold `ML-DSA-87` entries | unchanged | An entry below the key minimum refuses startup and names the entry. `ES384`, `RS256` with RSA of at least 2048 bits, and `ML-DSA-87` are the recommended runtime algorithms. |

### Delivery records

- **Version 3** (0.8.0) frames the SHA-384 `content_digest` and the SHA-384 digest of each resource beside its SHA-256 content hash. Its `delivery_hash` is `sha384:<96 hex>` and its signature is a 64-byte Ed25519 signature.
- **Version 4** (0.9.0) uses the same serialization under the tag `podium/delivery-record/4` and carries an ML-DSA-87 signature with the context `podium/delivery/v1`.
- **Which version a registry serves.** A 0.9.0 registry serves every request the version its signing key selects, whatever version the request names: version 3 for an Ed25519 key and version 4 for an ML-DSA-87 key. A 0.9.0 consumer names 4 and implements both. A 0.8.0 consumer that receives version 4 refuses it with `materialize.record_version_unsupported` and a message that tells the user to update the client.
- **Upgrade notice.** The built-in client minimums do not change with the signing key. A 0.8.0 client receives the upgrade notice from the version 4 refusal on every load. A 0.7.0 client reads no record version, so 0.9.0 sets the built-in `cli` and `sdk` minimums to 0.8.0 and refuses 0.7.0 clients with `registry.client_version_unsupported` and an upgrade message. The floor identifies a client by its name and version, so a 0.7.0 SDK that sends a program-set client name, or no version, passes it and reports `materialize.content_hash_mismatch`. The floor admits a version whose release part is 0.0.0, which SDKs run from a source tree report. An operator who wants 0.8.0 clients refused on every request sets `PODIUM_CLIENT_MIN_VERSIONS`.
- **Signing off.** A registry with `PODIUM_SIGN=none` serves version 3 with no delivery signature, as 0.8.0 does.
- **Locks.** The lock records `delivery_record: 3` whichever version the registry served, so a committed lock stays usable by teammates on 0.8.0.
- **Version 2.** Issue #345 makes 0.9.0 consumers require version 3 or later, and a 0.9.0 registry no longer serves version 2: every request receives the version the registry's signing key selects, whatever version it names. Scripts and external verifiers that read version 2 move to version 3 or 4.

### Settings whose meaning changes under `cnsa2`

| Setting | Under `default` | Under `cnsa2` |
|:--|:--|:--|
| `PODIUM_VERIFY_SIGNATURES` | unchanged | Unchanged. When the consumer verifies, it accepts only ML-DSA-87 keys and version 4 records. A value of `never` is reported as *no cryptography*. |
| `PODIUM_POSTGRES_DSN` and the pgvector DSN | unchanged, including every `sslmode` value | The connection is resolved as lib/pq resolves it, from the DSN, the environment, and the service file. `require`, `verify-ca`, and `verify-full` negotiate CNSA TLS and check the server's leaf key, and the verifying modes also check its chain. A verifying mode with `sslsni=0` is refused. `prefer` and `allow` need bare `postgres`. `disable` is reported as *no cryptography*. Password authentication is *by protocol*. A configured client certificate must hold an ML-DSA-87 key, or a P-384 key at `postgres:cnsa1`. |
| `PODIUM_AUDIT_TLS_CERT_FILE` and the OTLP client certificate | unchanged | The key must be ML-DSA-87, or P-384 at the `:cnsa1` level of its surface. |
| `OTEL_EXPORTER_OTLP[_TRACES]_CERTIFICATE`, `_CLIENT_CERTIFICATE`, `_CLIENT_KEY`, and `_TIMEOUT` | Read by the exporter, as today | Read by Podium's policy package into the client it passes to the exporter, plus the client certificate check |
| `PODIUM_REGISTRY`, webhook receiver URLs, and every other outbound URL | unchanged | An `https` URL negotiates CNSA TLS. A plain-HTTP URL or a `git://` remote works as configured and is reported as *no cryptography*. |
| `PODIUM_NOTIFICATION_SMTP_TLS` (new, independent of the profile) | `opportunistic` (default): STARTTLS when the server offers it, as today. `required`: a notification is not sent without STARTTLS. An empty value refuses startup. | Same values. STARTTLS uses the CNSA configuration. |
| `PODIUM_AUDIT_SCHEMA` (new) | `2` switches the process to `audit-event.v2`; on a registry it records a marker that keeps the deployment there. Any other value, or an empty one, refuses startup. Unset: a registry first started on 0.9.0 on an empty store writes v2, an upgraded registry writes v1, and `podium-mcp` writes v1 unless it appends to a file whose last record is v2. | v2 in every case; a registry records the marker |
| Git over SSH | `golang.org/x/crypto/ssh` defaults | Needs bare `git-transport`, because no library or forge offers an ML-KEM-1024 key exchange |

### Sigstore time sources

An instance entry in `sigstore.instances` and in the consumer policy file takes `timestamp: required`, which refuses a Rekor v1 signed entry timestamp as a verified time and requires an RFC 3161 timestamp. The registry key `sigstore.public_good.timestamp` and the consumer policy member `public_good.timestamp` apply the same option to the built-in `public-good` instance, and the stricter source wins where several apply, as for the default mode. Turn the option on only after every registry replica runs 0.9.0. The default stays `optional`. Turning the option on re-evaluates stored attestation links, so versions whose only verified time was a signed entry timestamp stop being served as verified. Both SDKs implement the option. A consumer policy file committed with the option breaks the sync of teammates on 0.8.0, which refuse unknown members, so a team upgrades together before adding it.

- **What it protects.** The Rekor v1 key of the public-good instance is P-256 and has no end date. If it were recovered, every past public-good certificate could be reused for its identity. An RFC 3161 timestamp comes from a P-384 timestamp authority.
- **What it refuses today.** GitHub Actions build provenance for public repositories, as sampled on 2026-11-25, carries only a signed entry timestamp, so `timestamp: required` on `public-good` refuses it until the action adds an RFC 3161 timestamp. Keyless `podium sign` and the GitHub instance already use RFC 3161 timestamps.
- **The TUF root.** The public-good TUF root signs its root and targets roles with 3 of 5 P-256 keys. `PODIUM_ATTESTATION_TRUSTED_ROOT_FILE` pins a trusted root and turns off the refresh, at the cost of manual root updates.

### Audit records

A deployment writes `audit-event.v1` or `audit-event.v2` records, and its version only rises. A store that holds no manifest row and no data-migration record is new: the first rollback-floor record any command writes to it is written in the same transaction as the marker `audit-schema-2`, so a deployment first started on 0.9.0 writes v2 records and an upgraded one, even with no artifacts, stays v1. A v2 record's `hash` is a 96-digit SHA-384 value, and its `prev_hash` has 96 digits, or 64 when it names a v1 record or a record without `schema_version`. An upgraded deployment keeps writing v1 records to every destination, including `stdout`, HTTP, and OTLP streams, until its operator sets `PODIUM_AUDIT_SCHEMA=2` or enables `cnsa2`, either of which records the marker; removing the setting later keeps v2, and so does a rollback, because the marker stays. `podium admin migrate-to-standard` sets or clears the target's marker to match the source. `podium-mcp` writes a local audit stream only when `PODIUM_AUDIT_SINK` is set; it then writes v2 when `PODIUM_AUDIT_SCHEMA=2` or `cnsa2` is set, or when it appends to a file whose last record is v2, and v1 otherwise. A writer appending to a file raises its version to that of the record it chains from, and a retention or erasure rewrite re-chains every kept record under the file's highest version, or v2 under `cnsa2` or `PODIUM_AUDIT_SCHEMA=2`. Every erasure tombstone written from 0.9.0, in either schema version and in the change-event log, is `redacted-<sha384(user_id + salt)>`.

- **Switching an existing deployment to v2.** Tell external receivers first: chain verifiers and SIEM rules that recompute `prev_hash` accept 96-digit values, and receivers that validate against the published schema validate by `schema_version`. Upgrade every Podium binary that writes each audit file to 0.9.0, because a 0.8.0 writer appends v1 records after v2 records and a 0.8.0 `podium admin retention` or `podium admin erase`, with `--local` or with `--audit-path` naming the file, rewrites v2 records with SHA-256. The registry and `podium-mcp` share `~/.podium/audit.log` when `podium-mcp` runs with `PODIUM_AUDIT_SINK` naming the default file (`default`, an empty value, or the path itself), and the `podium` CLI's local audit commands act on the same file. Then set `PODIUM_AUDIT_SCHEMA=2` on the registry and on every `podium-mcp` that writes the same file, and restart them. A v1 record that chains from a v2 record is reported once as a version regression (`audit.version_regressed`), and verification continues past it; the remedy is a new file. A `podium-mcp` set to v2 on a file it shares with a registry, or a 0.9.0 `podium admin retention` or `erase` run with `PODIUM_AUDIT_SCHEMA=2` or `cnsa2` against the registry's file, moves that registry, its streams included, to v2 permanently; run those commands with the registry's own settings.
- **A later release** makes v2 the default for every deployment. It is announced one release ahead with a **Required:** item for receivers.
- **Auditors** verify an anchor over the 48 decoded bytes of a 96-digit chain head. An unrotated Ed25519 anchor key signs such heads too.

### Webhook signatures

Every outbound webhook and notification delivery carries a second header with `sha384=<hex>` under the receiver's secret, beside `X-Podium-Signature: sha256=<hex>`. The header's name is open. Under `cnsa2` the SHA-256 header is omitted unless `webhooks` has a bare exception.

### SDK runtime requirements

| SDK | Declared floor (unchanged) | With an ML-DSA-87 key | Under `cnsa2` |
|:--|:--|:--|:--|
| TypeScript | `^22.22.2 || ^24.15.0 || >=26.0.0` | Node 24.15.0 or later, or 26. Node 22 has no WebCrypto ML-DSA. | Construction is refused for a configured TLS surface that is not excepted, and each request is refused whose URL (a configured, discovered, or presigned URL, or a redirect target) uses TLS on such a surface, or that would go through an `https://` proxy on such a surface. The SDK follows redirects itself: it drops credentials on any change of origin or scheme, refuses an `https` to `http` redirect, and refuses a cross-origin 307 or 308 for a request with a body. A caller-supplied `fetcher` is refused unless every surface it serves is excepted, and construction is refused while Node's environment-proxy mode is on and any proxy variable names an `https://` proxy. A `cnsa2` process installs no global undici dispatcher that changes TLS or proxies, which the SDK cannot detect. A plain-HTTP URL needs no exception. |
| Python | cryptography 42 or later for the `verify` extra | cryptography 48 or later, with OpenSSL 3.5 or later | As TypeScript, with a caller-supplied `opener` in place of the `fetcher`; an opener installed with `urllib.request.install_opener` does not apply, because the SDK uses its own for every request that has no caller-supplied `opener` |

When a configured delivery key, or a signer in its attestation policy, is ML-DSA-87, an SDK checks at construction that its runtime provides ML-DSA-87 with context strings, and refuses with `config.signature_provider_unavailable` and a message that names the runtime requirement if it does not. Under `default` both SDKs use their runtime's TLS groups, which offer `X25519MLKEM768` on Node 22.22, 24.15, and 26 and on Python with OpenSSL 3.5 or later. To also offer `SecP384r1MLKEM1024`, point `OPENSSL_CONF` at one file with `nodejs_conf` and `openssl_conf` sections that set `Groups = DEFAULT:SecP384r1MLKEM1024`; the same file serves Node and Python processes. An SDK on the registry's host reads the registry key file by default, so on a new 0.9.0 single-node install it receives the ML-DSA-87 key without any configuration.

### Helm chart values

The chart gains values for `PODIUM_CRYPTO_PROFILE` and `PODIUM_CRYPTO_EXCEPTIONS`, and omits both variables when the values are unset. It refuses nothing on behalf of the profile.

- **Keys.** The chart's key Secret comes from `podium admin signing-key generate`, which produces ML-DSA-87 keys from 0.9.0. The registry cannot rotate a key held in the read-only Secret, so a rotation replaces the Secret by the multi-replica procedure.
- **Bundled Postgres.** It connects with a password over `sslmode=disable`, so it is reported as *no cryptography* with password authentication *by protocol*, and needs no entry.
- **Inbound path.** The chart's service port is plaintext, and an Ingress that terminates client TLS is outside Podium's view.

### Behavior with no setting

These rules apply to every deployment on 0.9.0:

- A verifier takes the signature algorithm from the trusted key, and a delivery record's version selects its envelope.
- Stored-row and `podium sign <artifact>` signatures cover `content_digest` under an ML-DSA-87 key and `content_hash` under an Ed25519 key. The `--content-hash` forms sign and verify the value they are given under either key type, except that `podium sign` refuses a `sha384:` value under an Ed25519 key; `podium verify` checks such an envelope made by 0.8.0, with a warning.
- Identity-provider and runtime keys need RSA of at least 2048 bits, and ECDSA keys need the curve that matches their algorithm. A JWKS key below the minimum is skipped and logged.
- Podium's own outbound clients go through the policy package, which returns today's client under `default`. Third-party libraries keep their own clients under `default`.
- A new deployment's registry writes `audit-event.v2` records; `podium-mcp` and an existing deployment write v1 until `PODIUM_AUDIT_SCHEMA=2` or `cnsa2`. Erasure tombstones are SHA-384.
- Sync records the `/2` lock `package_digest` where the accepted subject lists it.
- Podium's own TLS clients advertise `SecP384r1MLKEM1024`. A server selects it when it ranks the group in a tier of its own, which T1.11 of the plan documents for OpenSSL front ends.
- The posture table is logged at startup, with warnings for 256-bit elliptic-curve keys.

## Configuration recipes

The startup refusal under `cnsa2` lists every violation that configuration shows, at once. It cannot see whether a peer of a per-connection surface supports CNSA 2.0, and such a peer shows up as a refusal at run time. Before relying on a list, add an exception for every per-connection surface whose peer lacks CNSA support.

### Default deployment

Change nothing. Upgrade to 0.9.0 following [the upgrade path](#upgrade-path). A new install's registry gets ML-DSA-87 keys and a v2 audit chain; `podium-mcp` writes a local audit stream only when `PODIUM_AUDIT_SINK` is set, and then v1 unless configured. An existing registry logs warnings about its Ed25519 key and its v1 audit chain until its operator rotates the key and sets `PODIUM_AUDIT_SCHEMA=2`.

### `cnsa2` on Kubernetes with SaaS dependencies

This recipe is for a chart install on 0.9.0 that uses:

- a SaaS identity provider;
- S3;
- a managed Postgres over TLS;
- GitHub layers with push webhooks;
- the generated GitHub attestation workflow.

It sets:

```text
PODIUM_CRYPTO_PROFILE=cnsa2
PODIUM_CRYPTO_EXCEPTIONS=identity,objectstore,postgres,git-transport,attestation,sigstore,url-probes
```

Adjust the list:

- Drop `postgres` when the bundled Postgres is used, because it runs without TLS.
- Add `signing` while the registry still holds an Ed25519 key, and remove it after the rotation.
- Add `content-pin` when requests or artifact references use `sha256:` content pins, or when scripts run `podium sign` or `podium verify --content-hash` with `sha256:` values.
- Add `webhooks`, `smtp`, `audit-export`, `tracing`, `embedding`, or `vector` for each of those surfaces it configures against a peer without CNSA key exchange.
- Set `PODIUM_INGEST_OFFLINE=true` in place of `url-probes`.

### `cnsa2` with self-hosted dependencies

A deployment reaches the shortest exception list when all of these hold:

- Its identity provider signs ML-DSA-87 tokens.
- Its Postgres server selects AES-256-GCM and the CNSA groups, presents an ML-DSA-87 certificate, and authenticates Podium by an ML-DSA-87 client certificate.
- Its object store, its Git server, and every other peer sit behind an OpenSSL 3.5 or later front end.
- Its registry and anchor keys are ML-DSA-87.
- Its authors sign attestations with ML-DSA-87 keys.

Such a deployment still needs `url-probes`, or `PODIUM_INGEST_OFFLINE=true`, whenever artifacts link public URLs, and `content-pin` if it uses `sha256:` content pins or signs `sha256:` values with `podium sign --content-hash`. SigV4, Git SHA-1 object IDs, and inbound webhook HMAC are reported *by protocol*.

A dependency that runs a Go TLS server (MinIO, the OpenTelemetry Collector, Caddy, or Traefik) selects AES-128-GCM, so it needs an OpenSSL front end or an exception. The inbound path is outside the profile. The plan's T1.11 describes an OpenSSL front end for it.

### Single machine

A workstation registry started on 0.9.0 generates ML-DSA-87 keys under either profile. Under `cnsa2` it names these exceptions as they apply:

- `url-probes`, or it sets `PODIUM_INGEST_OFFLINE=true`;
- `content-pin` if it uses `sha256:` content pins or runs `podium sign` or `podium verify --content-hash` with `sha256:` values;
- `objectstore` if it uses an S3-compatible store without CNSA TLS;
- `git-transport` for a Git host without CNSA TLS.

Its bind and the bind guards behave as they do without the profile. A registry started before 0.9.0 names `signing` until it rotates.

### `cnsa2` consumer

A `podium-mcp` or `podium sync` consumer under `cnsa2` names these exceptions as they apply:

- `registry-client` when its registry sits behind a front end without CNSA support, which today includes every chart Ingress;
- `objectstore` for presigned fetches from a cloud store;
- `signing` while its registry serves version 3 and it holds the Ed25519 key;
- `content-pin` when it loads `sha256:` pinned references;
- `identity` when it signs in against a SaaS identity provider;
- `attestation` and `sigstore` when its attestation policy accepts keyless or certificate signers.

A Python or TypeScript SDK consumer under `cnsa2` names a bare entry for every TLS surface it uses, regardless of the peer's algorithms (`registry-client`, and `objectstore`, `identity`, and, for the Python SDK's trusted-root refresh, `sigstore` where it uses them), because the SDKs refuse every TLS surface that is not excepted. It names `signing`, `content-pin`, and `attestation` as above.

## Upgrade path

### 0.9.0 (release N)

0.9.0 is not a rollback floor for this plan's changes. A binary revert to 0.8.0 works for a registry that has not rotated, has not generated ML-DSA-87 keys, and still writes v1 audit records. Its rollback floor stays 0.8.0. Issue #345 makes 0.9.0 consumers require record version 3 or later and removes `require_layer_verification`; it states no client minimums. 0.9.0 stops serving version 2 and sets the built-in `cli` and `sdk` minimums to 0.8.0, because a 0.7.0 client cannot read the version 3 or 4 records that a 0.9.0 registry serves. The `mcp` minimum stays 0.8.0.

#### Upgrade checklist

An item that starts with **Required:** names a change that refuses a start, a render, or a command, or breaks a client, until the item is handled.

**Before the upgrade**

- **Required:** Upgrade every registry to 0.8.0 or later before any consumer moves to 0.9.0, because a 0.9.0 consumer requires record version 3 or later.
- **Required:** Remove or replace each runtime keys file entry below the key minimum (RSA under 2048 bits, or an ECDSA key whose curve does not match its algorithm), because it refuses the start.
- **Required:** Check each identity provider's JWKS for keys below the minimum. A JWKS that holds only such keys fails every login.
- **Required:** Upgrade 0.7.0 `podium` CLIs and SDKs to 0.8.0 or later before the registry moves to 0.9.0, because a 0.9.0 registry refuses them with `registry.client_version_unsupported`. A 0.7.0 SDK that sets its own client name is not identified by the floor and fails its loads with `materialize.content_hash_mismatch`.
- **Required:** Move scripts that run `podium sign --content-hash sha384:...` under an Ed25519 key to a `sha256:` value before any CLI moves to 0.9.0, because a 0.9.0 CLI refuses that signature. A `sha256:` value works on 0.8.0 and on 0.9.0 under either key type.
- **Required:** Raise any operator minimum for `cli` or `sdk` below 0.8.0, in `PODIUM_CLIENT_MIN_VERSIONS` or the `client_min_versions` key of `registry.yaml`, because an operator minimum below the built-in minimum refuses the start.
- On a machine where a new 0.9.0 registry writes `~/.podium/audit.log`, upgrade every Podium binary that writes that file with the registry: a 0.8.0 `podium-mcp` run with `PODIUM_AUDIT_SINK` naming the default file (`default`, an empty value, or the path itself) appends v1 records, which verification reports as a version regression, and a 0.8.0 `podium admin retention` or `podium admin erase`, with `--local` or with `--audit-path` naming any v2 file, rewrites v2 records with SHA-256, after which the file no longer verifies.
- **Required:** Move scripts and external verifiers that send no record header and read version 2 to version 3 or 4, because a 0.9.0 registry serves no version 2 and such a script fails on the version 3 or 4 record.
- Erasure tombstones written from 0.9.0 are `redacted-<sha384(user_id + salt)>`; update SIEM rules that match the SHA-256 form.
- **Required:** Remove `require_layer_verification` from Python and TypeScript SDK constructors, where #345 removes the option and a Python constructor that still passes it raises `TypeError`, and remove `PODIUM_REQUIRE_LAYER_VERIFICATION` from consumer configurations.
- Upgrade the CLI of every member of a team that commits a lock file together, because a 0.9.0 sync records `/2` package digests where the attestation lists them and a 0.8.0 sync of the same lock writes `/1` digests back.
- **Required:** Remove any empty or white-space `PODIUM_CRYPTO_PROFILE` value, because it refuses the start in every process.
- **Required:** On a new registry whose consumers stay on 0.8.0 for a while, or whose SDK consumers run Node 22 or cryptography earlier than 48, run `podium admin signing-key generate --algorithm ed25519` for the registry key and the anchor key before the first start.

**The upgrade**

- New registries generate ML-DSA-87 keys, serve record version 4, and write v2 audit records. Existing registries keep their keys, serve version 3, and keep writing v1 audit records. A registry that regenerates a lost key on its first 0.9.0 start gets an ML-DSA-87 key and serves version 4.

**After the upgrade**

- Optionally, after rotating the registry key to ML-DSA-87, move scripts back to `podium sign --content-hash sha384:...`, which an ML-DSA-87 key signs. `podium verify` still checks the Ed25519 `sha384:` envelopes 0.8.0 made, with a warning.
- If a 0.8.0 registry key signed `sha384:` values supplied by another party, rotate the registry key, because such an envelope is also a valid version 3 delivery signature over the same bytes. A rotation to a new Ed25519 key works while 0.8.0 consumers remain; the hazard ends when every consumer has removed the old key from its key set.
- Read the posture log. It warns about an Ed25519 signing or anchor key, a P-256 key-based signer in a trust policy, `ES256` or `EdDSA` runtime keys, P-256 or Ed25519 client certificate keys, and a v1 audit chain. The log also records `ES256` or `EdDSA` JWKS keys when fetched, and each signer whose bundles rely on a signed entry timestamp.
- Decide on the rotation to ML-DSA-87 ([Rotate the registry key](#optional-rotate-the-registry-key-to-ml-dsa-87)).
- Decide when to switch the audit chain to v2 with `PODIUM_AUDIT_SCHEMA=2`, and tell external audit receivers before doing so ([Audit records](#audit-records)). A later release switches every deployment.
- Decide on `timestamp: required` for each Sigstore instance ([Sigstore time sources](#sigstore-time-sources)).
- Move webhook receivers to the SHA-384 header when convenient. The SHA-256 header stays under `default`.

**Helm chart and GitOps**

- Set the profile values only when adopting `cnsa2`. A rotation replaces the key Secret by the two-rollout procedure, because the registry cannot rotate a read-only Secret.
- A key file generated by a 0.9.0 `podium admin signing-key generate` holds ML-DSA-87 keys, which a 0.8.x registry refuses. Generate with `--algorithm ed25519` for a chart pinned to 0.8.x.
- **Required:** Set the chart's `planDigest` value to the `sha384:` form that a 0.9.0 dry run prints, because 0.9.0 refuses a `sha256:` plan digest.

**Consumers**

- **Required:** Before a registry rotates to ML-DSA-87, upgrade every consumer to 0.9.0, whatever its verification policy, including CI jobs and administrators' CLIs, because a 0.8.0 consumer refuses record version 4 under every policy.
- **Required:** Give an ML-DSA-87 verification key only to consumers that run 0.9.0, on Node 24.15.0 or later or 26 for the TypeScript SDK, and cryptography 48 or later with OpenSSL 3.5 or later for the Python SDK. A 0.8.0 consumer refuses the key at startup with "public key is 2592 bytes, want 32"; the remedy is to upgrade it, never to set `PODIUM_VERIFY_SIGNATURES=never`.
- A 0.8.0 consumer of a registry that serves version 4 fails every load with `materialize.record_version_unsupported` and an upgrade message.
- Remove the Ed25519 key from each consumer once its registry serves version 4. `podium-mcp` warns while its key set holds both keys.

**Builds and plugins**

- `pkg/sign` changes its Ed25519-typed exports (`KeyFile`, `KeyIDFor`, `PublicKeysFromList`, and `RegistryManagedKey`), and `pkg/audit` gains the v2 record schema, for programs that import them.

#### Optional: rotate the registry key to ML-DSA-87

This follows the existing rotation procedure in `docs/signing-and-attestation/registry/delivery-keys.md`, including its two rollouts across replicas.

1. Upgrade every registry replica and every consumer to 0.9.0, whatever its verification policy. Include CI jobs and administrators' CLIs. Run each verifying consumer on a runtime that provides ML-DSA-87. To refuse 0.8.0 clients on every request once the registry serves version 4, set `PODIUM_CLIENT_MIN_VERSIONS` to 0.9.0 for `cli`, `mcp`, and `sdk` in the restart of step 4; this also refuses release candidates that report an earlier version.
2. Back up the key file and the store.
3. Run `podium admin signing-key rotate --algorithm ml-dsa-87`, with `--staged-out` across replicas. Give the printed key set to every consumer.
4. Restart every replica with the rotated file. The registry signs under the ML-DSA-87 key and serves version 4.
5. Run `sign-stored-rows`. It re-signs every stored row over its `content_digest`.
6. Remove the Ed25519 key from each consumer once step 4 has completed on every replica. A consumer in `offline-only` mode first empties its content cache, or loads every cached artifact once.
7. When `sign-stored-rows` reports no row under the Ed25519 `key_id`, delete the Ed25519 `verify:` line from the registry key file and restart the registry.

An attacker who can forge signatures under the retired Ed25519 key can present them to any consumer that still trusts it, so keep the steps between 3 and 7 short. From step 3, a rollback to 0.8.0 needs the reverse procedure in [Rolling back](#rolling-back), or the backup from step 2.

Each ML-DSA-87 signature adds about 6.2 KB to a response or a stored row, and a 100-entry batch grows by about 617 KB.

The anchor key is not part of the verification key set. Replace it with `podium admin signing-key generate --algorithm ml-dsa-87` at a new path, and restart. Give auditors the new public key. The first ML-DSA-87 anchor covers the whole chain before it, so auditors verify history up to that anchor under the new key. They verify anchors with OpenSSL 3.5 or later under the context `podium/audit-anchor/v1`; the signed message is the 48 decoded bytes of a 96-digit chain head, or the 32 bytes of a 64-digit head.

#### Optional: enable `cnsa2`

1. Upgrade every process that should honor the profile to 0.9.0, and confirm that each one reports the profile.
2. Start with the exceptions that the startup refusal lists, plus every per-connection surface whose peer lacks CNSA support.
3. Remove each startup-decided exception that the posture marks as not needed. Remove a per-connection exception only after its peer is known to support CNSA 2.0, because a run-time refusal is the first sign of a mistake.
4. Move every webhook receiver to the SHA-384 header before removing a `webhooks` exception.
5. Empty the content cache of each `offline-only` `cnsa2` consumer, or load every cached artifact once.

To disable `cnsa2`, unset the variable. The SHA-256 webhook header returns, and the refusals stop.

#### Optional: move author attestation keys off P-256

The immediate path uses cosign with a P-384 key:

1. Generate a P-384 key pair and sign with cosign, as for a P-256 key.
2. Keep the existing P-256 bundle beside the new one.
3. Register the new public key in each trust policy only after every registry and consumer that loads the policy runs 0.9.0, and, for an ML-DSA-87 key, after every SDK consumer runs on Node 24.15.0 or later or 26, or cryptography 48 or later with OpenSSL 3.5 or later, and announce the signer change to consumers whose `podium sync` targets set `pin_signers`, because each change of a layer's signer set refuses their sync until they acknowledge it.
4. Once every consumer verifies the new signer, delete the P-256 signer from each trust policy and announce that change too.

An ML-DSA-87 key needs the external signing flow, because no Sigstore tool signs ML-DSA-87:

1. Run `podium attest --format statement --root <root> --commit <commit> --public-key <file>`. For each statement `podium-statement-<n>.json` it writes `podium-statement-<n>.pae`, the bytes to sign, and `podium-statement-<n>.mu`, the 64-byte value that a KMS with a raw-message limit signs instead. Run the command in the signing environment, because a KMS that signs the `.mu` file cannot see the statement it covers.
2. Sign the `.pae` file with the empty context (`openssl pkeyutl -sign -rawin`), or the `.mu` file with a KMS in its external-μ mode. AWS KMS, Google Cloud KMS, and HSMs work the same way.
3. Run `podium attest import --root <root> --commit <commit> --public-key <file> --statement <file> --signature <file>`, repeating the `--statement` and `--signature` pair for each statement. The command recomputes the bytes, checks the subjects against the layer, builds the bundle, and verifies it.
4. Follow steps 2 to 4 of the P-384 path, including the SDK runtime requirement of step 3 for an ML-DSA-87 key.

OpenSSL writes ML-DSA private keys with the seed and the expanded key by default. Convert them with `openssl pkey -provparam ml-dsa.output_formats=seed-only` for tools that read seed-only keys.

#### Optional: verify release signatures

0.9.0 publishes `SHA384SUMS` with two detached signatures: ML-DSA-87, which OpenSSL 3.5 or later verifies, and ECDSA P-384, which any OpenSSL verifies. The public keys are in the repository and on the documentation site.

### Version skew

| Registry (signing key) | Consumer | Result |
|:--|:--|:--|
| 0.7.0 | 0.9.0 | Refused under every profile, because 0.9.0 requires record version 3 or later |
| 0.8.0 | 0.9.0 | Works, with version 3. A 0.8.0 registry reads the requested value 4 as 3. |
| 0.8.0 | 0.9.0 under `cnsa2`, verifying | Refused unless `signing` is excepted |
| 0.9.0 (either key) | 0.7.0 CLI or SDK | Refused with `registry.client_version_unsupported` under the built-in minimum of 0.8.0. A 0.7.0 SDK that sends a program-set client name, or no version, is not identified by the floor and reports `materialize.content_hash_mismatch`. |
| 0.9.0 (either key) | TypeScript SDK run from a source tree (`0.0.0-dev`), or Python SDK from a tree without version metadata (no version sent) | Admitted by the floor |
| 0.9.0 (either key) | Script or external verifier that sends no record header and reads version 2 | Receives version 3 or 4 |
| New 0.9.0 registry writing `~/.podium/audit.log` | 0.8.0 `podium-mcp` with `PODIUM_AUDIT_SINK` naming the default file (`default`, an empty value, or the path itself), or a 0.8.0 `podium admin retention` or `erase` with `--local` or `--audit-path` | `podium-mcp`'s v1 records are reported as version regressions; a 0.8.0 rewrite leaves the file unverifiable. Upgrade every Podium binary that writes the file. |
| 0.8.0 registry writing an audit file | 0.9.0 `podium admin retention`, or `erase` with `--local` or `--audit-path`, run with `PODIUM_AUDIT_SCHEMA=2` or `cnsa2` against that file | The file becomes v2 and the 0.8.0 registry reports a false gap; run the command with the registry's own settings |
| 0.9.0 with an ML-DSA-87 signer in a trust policy | 0.9.0 SDK on Node 22 or cryptography earlier than 48 | Refuses construction with `config.signature_provider_unavailable`; authors register such a signer only after SDK consumers move |
| 0.9.0 (Ed25519) | 0.8.0 | Works, with version 3 |
| 0.9.0 (ML-DSA-87) | 0.8.0, under any verification policy | Every load fails with `materialize.record_version_unsupported`; every request is refused with `registry.client_version_unsupported` only if the operator raised `PODIUM_CLIENT_MIN_VERSIONS` |
| 0.9.0 (ML-DSA-87) | 0.8.0 given the ML-DSA-87 key | Refuses to start with "public key is 2592 bytes, want 32". Upgrade the consumer. |
| 0.9.0 (ML-DSA-87) | 0.9.0 Go consumer, Node 24.15.0 or later or 26, or cryptography 48 with OpenSSL 3.5 | Works, with version 4 |
| 0.9.0 (ML-DSA-87) | 0.9.0 TypeScript SDK on Node 22, or Python SDK on cryptography earlier than 48, configured with the ML-DSA-87 key | Refuses construction with `config.signature_provider_unavailable`, naming the runtime requirement |
| 0.9.0 (ML-DSA-87) | External verifier with a pinned Ed25519 key | Fails in its own code. The changelog announces version 4. |
| Any | Older than 0.9.0 with `PODIUM_CRYPTO_PROFILE=cnsa2` | Runs `default` without a warning |

| State | Reader | Result |
|:--|:--|:--|
| Lock written by a 0.9.0 sync | 0.8.0 `podium sync` | Works, with floor 3. It keeps a `/2` package digest it does not re-check and writes `/1` for one it does. |
| `podium-mcp` cache written by 0.9.0 after a rotation | 0.8.0 `podium-mcp` | Version 4 entries are cache misses; an `offline-only` consumer cannot refetch |
| Registry key file with an ML-DSA-87 line | 0.8.0 replica | Refuses to start with "private key is 32 bytes, want 64" |
| Audit file with `audit-event.v2` records | 0.8.0 | Reports a false gap on every pass, and a 0.8.0 retention or erasure pass rewrites the v2 records with SHA-256 |
| Existing deployment's v1 audit chain | 0.8.0 and 0.9.0 | Works; 0.9.0 continues v1 until `PODIUM_AUDIT_SCHEMA=2` |
| Consumer policy file with `timestamp` | 0.8.0 `podium sync` | Refuses the unknown member |

### Rolling back

**From 0.9.0 to 0.8.0 before a rotation.** Revert the binaries, after applying the rows below that apply. A deployment that still writes v1 audit records needs no audit remedy.

**From 0.9.0 to 0.8.0 after a rotation, or with other 0.9.0 data.** Every item below fails closed on 0.8.0. Apply the remedies on 0.9.0, in order, before reverting the binaries.

| Data or setting on 0.9.0 | Behavior on 0.8.0 | Remedy on 0.9.0 |
|:--|:--|:--|
| An ML-DSA-87 registry key, and stored rows re-signed under it | The registry and `podium-mcp` refuse the key file or key list, and every re-signed row fails stored-row admission | Rotate back with the existing procedure, using `--algorithm ed25519`: give every consumer the printed key set, restart every replica in two rollouts, run `sign-stored-rows` until it reports no row under the ML-DSA-87 `key_id`, delete that `verify:` line, restart, and remove the ML-DSA-87 key from every consumer's set. The alternative is to restore the key file and store from the backup of rotation step 2, together. |
| A new registry's generated ML-DSA-87 keys | The registry refuses to start | Generate Ed25519 keys and rotate to them before reverting, as above |
| Records cached by consumers after the rotation | A 0.8.0 MCP server treats a cached version 4 entry as a cache miss; an `offline-only` consumer cannot refetch | Finish the reverse rotation before reverting consumers, and empty the cache of each `offline-only` consumer |
| An ML-DSA-87 anchor key | The registry refuses to start with `config.audit_anchor_key_unavailable` | Generate or restore an Ed25519 anchor key, and keep the ML-DSA-87 public key for auditors |
| ML-DSA-87 runtime keys | The registry refuses to start | Remove the entries |
| P-384 or ML-DSA-87 signers in a trust policy | The policy, or the registry start, is refused | Remove them, keeping a P-256 signer |
| Audit streams with no file destination, written as v2 | A reverted registry writes v1 records again, which receivers see as a version change; the marker stays, so a re-upgrade resumes v2 | Tell receivers before reverting |
| SHA-384 erasure tombstones | 0.8.0 writes SHA-256 tombstones again, so one user can carry two tombstone forms | None; SIEM rules match both forms |
| An `audit-event.v2` file | 0.8.0 reports a false gap on every pass, and a 0.8.0 retention or erasure pass rewrites its v2 records with SHA-256, after which 0.9.0 reports the file broken | Point the audit destination at a new file in the same change that starts the 0.8.0 binaries; on Helm, use `helm upgrade` with the new path, because `helm rollback` restores the old one. Keep the v2 file for 0.9.0 verifiers, and run retention and erasure on it only with a 0.9.0 binary; erasures made on 0.8.0 do not reach it. |
| `/2` lock `package_digest` values | A 0.8.0 sync keeps a value it does not re-check and writes `/1` for one it does | None |
| `sha384:` content pins in artifact references | A 0.8.0 consumer refuses the pin syntax | Replace them with `sha256:` pins before reverting consumers |
| `timestamp: required` on a Sigstore instance | 0.8.0 ignores the key in `registry.yaml` without a warning and accepts a signed entry timestamp again; a 0.8.0 consumer refuses the policy file's unknown member | Remove the option from consumer policy files, and treat the registry as accepting signed entry timestamps |
| `PODIUM_NOTIFICATION_SMTP_TLS=required` | 0.8.0 ignores it and sends over opportunistic STARTTLS | Treat notification email as opportunistic until 0.9.0 runs again |
| Signatures made with an ML-DSA-87 key | A 0.8.0 `podium verify --signature` or `--content-hash` refuses them, because it reads only Ed25519 keys | Verify them with a 0.9.0 binary or OpenSSL 3.5 or later |
| `PODIUM_CLIENT_MIN_VERSIONS` raised to 0.9.0 | A reverted registry refuses every reverted 0.8.0 client | Lower the minimums to 0.8.0, or unset them |
| #345 removed `PODIUM_REQUIRE_LAYER_VERIFICATION` | A reverted consumer reads the setting again with the default `false` | Set `PODIUM_REQUIRE_LAYER_VERIFICATION=true` on each consumer before reverting it |
| `PODIUM_CRYPTO_PROFILE=cnsa2` | 0.8.0 ignores it and runs `default` without a warning | Treat the deployment as not under `cnsa2` until it runs 0.9.0 again |
| Webhook receivers that verify only the SHA-384 header | 0.8.0 sends only `X-Podium-Signature: sha256=` | Re-enable SHA-256 verification on each receiver |

The 0.8.0 refusal messages name byte lengths rather than algorithms. The troubleshooting page maps "public key is 2592 bytes, want 32" and "private key is 32 bytes, want 64" to an ML-DSA-87 key read by a 0.8.0 process.

**Below 0.8.0.** 0.8.0 is a rollback floor: restore the backup taken before the 0.8.0 upgrade, by the procedure in the 0.8.0 upgrade notes.

### Steps that a binary revert does not undo

- Rotating the registry key file to ML-DSA-87 (rotation step 3), or giving consumers an ML-DSA-87 key.
- The first start of a new 0.9.0 registry, which generates ML-DSA-87 keys.
- The first `audit-event.v2` record in an audit file, written by a new deployment or after `PODIUM_AUDIT_SCHEMA=2` or `cnsa2`.
- Any rollback below 0.8.0.

### Release obligations for the upgrade notes

- The 0.9.0 notes open with the floor statement above (rollback floor 0.8.0) and the built-in client minimums (`cli`, `mcp`, and `sdk` 0.8.0; `cli` and `sdk` are raised from absent), and group the checklist as above. The spec-only commit rewords the spec's sentence about retired record versions, and the T1.4 pull request rewords the HTTP reference and the 0.8.0 upgrade notes, to include a registry that serves a later version the client refuses with an upgrade notice.
- The release that later makes audit schema v2 the default for every deployment is announced in the 0.9.0 notes and again, with a **Required:** receiver item, one release before it ships.
- The 0.9.0 changelog announces record version 4 for external verifiers, the raised `cli` and `sdk` minimums, the end of record version 2, and the refusal of Ed25519 signatures over `sha384:` values, each as its own backward-incompatible entry, the `audit-event.v2` schema for every external audit receiver, the `/2` lock digests, the SHA-384 erasure tombstone, the floor's admission of source-tree versions (release part 0.0.0), the `audit.version_regressed` event, the plan digest's `sha384:` form, and the `Changed` entries for `pkg/sign` and `pkg/audit` importers.
- Each release whose diff touches `pkg/sign` runs the Sigstore live smoke before its tag.
- 0.9.0 is a MINOR release, so its prep pull request re-checks the product comparison and updates the status lines, as `release-process.md` requires.
