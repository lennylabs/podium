# Changelog

All notable changes to this project will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

### Added

- **ML-DSA-87 registry signing keys and delivery record version 4**: the registry signing key can be an ML-DSA-87 key. `podium admin signing-key generate` and `rotate` take `--algorithm ed25519|ml-dsa-87`; `generate` defaults to `ml-dsa-87` (see the `Changed` entry below), and `rotate` keeps the algorithm of the key it replaces and warns when it writes an Ed25519 key. An ML-DSA-87 key signs stored rows over their SHA-384 content digest, and `podium sign <artifact>` signs that digest. A registry whose signing key is ML-DSA-87 serves delivery record version 4 to every request, whatever version it names: version 4 frames the version 3 fields under `podium/delivery-record/4` and carries an ML-DSA-87 signature under the context `podium/delivery/v1`. `podium-mcp`, `podium sync`, and `podium verify` name version 4, verify a version 4 signature only under the ML-DSA-87 keys of their set and a version 3 signature only under its Ed25519 keys, and refuse a record above version 4. The entity tag covers the served record version. A `podium sync` lock still records `delivery_record: 3`, and a lock floor of 4 is applied rather than refused. This is a backward-incompatible change for external verifiers and for 0.8.0 consumers of a registry that rotates to ML-DSA-87, which refuse version 4 with `materialize.record_version_unsupported`. See [Delivery signing keys](docs/signing-and-attestation/registry/delivery-keys.md#key-algorithms) and the [upgrade notes](docs/deployment/operations/upgrade-notes.md#ml-dsa-87-registry-keys-and-delivery-record-version-4).
- **ML-DSA-87 keys and delivery record version 4 in the SDKs**: the Python and TypeScript SDKs accept ML-DSA-87 public keys beside Ed25519 keys in `verify_keys` (`verifyKeys`), `PODIUM_SIGNATURE_VERIFY_KEY`, and the key file, name delivery record version 4 in their requests, verify a version 4 signature only under the ML-DSA-87 keys of their set and a version 3 signature only under its Ed25519 keys, and raise `RecordVersionUnsupported` for a record above version 4. A version 4 record reports its framed layer and passes the layer binding as a version 3 record does. A key set that holds an ML-DSA-87 key needs Node 24.15.0 or later, or Node 26, in TypeScript and `cryptography` 48 or later with OpenSSL 3.5 or later in Python; on another runtime the client fails before its first request with `config.signature_provider_unavailable` and a message that names the requirement. The declared runtime floors are unchanged, so Ed25519 key sets keep working on Node 22 and earlier `cryptography` releases. See [Verification in the SDKs](docs/signing-and-attestation/consumers/sdks.md#verification-dependencies).
- **ML-DSA-87 audit anchor keys**: the audit anchor key at `PODIUM_AUDIT_SIGNING_KEY_PATH` can be an ML-DSA-87 key, which signs each anchor under the context `podium/audit-anchor/v1`. The documentation gives the anchor key replacement procedure and the OpenSSL 3.5 commands that verify an anchor. See [Audit and observability](docs/deployment/operations/observability.md#replace-the-anchor-key).
- **Startup warning for an Ed25519 signing key**: a registry that signs under an Ed25519 key logs a warning in its posture table that names the key's `key_id` and the rotation to ML-DSA-87.
- **Cryptography profile**: `PODIUM_CRYPTO_PROFILE` takes `default` or `cnsa2`, and `PODIUM_CRYPTO_EXCEPTIONS` lists the surfaces, bare or at the `:cnsa1` level, where a `cnsa2` process accepts other cryptography. Under `cnsa2` the registry refuses to start with the new code `config.crypto_profile_violation` when its signing, `verify:`, or anchor key is not ML-DSA-87, a runtime key, a configured trust policy signer, a declared SSH layer source, a Postgres `sslmode` of `prefer` or `allow`, or a client certificate is outside the profile and its surface has no entry, and lists every violation at once; `podium-mcp` refuses an Ed25519 key in its verification key set the same way. An empty `PODIUM_CRYPTO_PROFILE`, an unknown value, and an invalid exception entry refuse the start of the registry, `podium-mcp`, and every `podium` command but `podium version`, which reports the profile. The Helm chart renders the two variables from `crypto.profile` and `crypto.exceptions` when set. See [Cryptography profile](docs/reference/configuration.md#cryptography-profile) and the [upgrade notes](docs/deployment/operations/upgrade-notes.md#the-cryptography-profile-and-the-posture-table).
- **Outbound TLS under `cnsa2`**: every outbound client of Podium goes through one outbound policy. Under `default` nothing changes, and Podium's own TLS clients keep offering `SecP384r1MLKEM1024`. Under `cnsa2` each surface without a bare entry has a transport of its own that offers TLS 1.3 with `SecP384r1MLKEM1024` and `MLKEM1024` (and P-384 at `:cnsa1`) and refuses a session without `TLS_AES_256_GCM_SHA384`, an ML-DSA-87 leaf (or P-384 at `:cnsa1`), and an admitted certificate-authority chain; this covers the object store, Postgres and pgvector, Git over HTTPS, the Sigstore and TUF fetches, trace export, webhooks, notification email, the audit destinations, the identity provider, the embedding and vector backends, URL probes, and the consumers' registry and presigned connections. A consumer reports a refused session with the new code `materialize.crypto_profile_violation` and `details.surface`. See [Outbound TLS](docs/reference/configuration.md#outbound-tls).
- **Refusals at use under `cnsa2`**: a consumer whose verification policy is above `never` refuses a version 3 delivery record (`signing`); the registry answers a `sha256:` content pin with `400 materialize.crypto_profile_violation` (`content-pin`), and `podium-mcp` and `podium artifact show` refuse one before the request; `podium sign` and `podium verify` refuse a `sha256:` `--content-hash` value with exit status 1, and an Ed25519 key or the `sigstore-keyless` provider with `config.crypto_profile_violation` and exit status 2; a consumer's attestation check does not count a bundle of a signer the profile refuses, or of an ML-DSA-87 or P-384 key-based signer whose subject lacks a `sha384` digest, and reports `materialize.crypto_profile_violation` (`attestation`); `podium-mcp`, `podium sync`, and `podium verify` refuse a signer of their policy files at start; an ingest cycle of a layer whose stored policy names such a signer fails with `ingest.attestation_policy_invalid` and the new constraint `crypto_profile`, and a bundle the profile refuses at ingest or in `podium attest check` carries the new refusal reason `crypto_profile`; the registry skips JWKS keys outside the profile; webhook and notification requests carry `X-Podium-Signature-384` alone unless `webhooks` has a bare entry; and the registry and the `podium-mcp` local audit stream write `audit-event.v2`. Under every profile, the registry warns at the first fetch of a P-256 or Ed25519 JWKS key, and a process logs an accepted bundle whose only verified time is a signed entry timestamp once per signer and instance. See [Refusals at use](docs/reference/configuration.md#refusals-at-use).
- **The cryptography profile in the SDKs**: the Python and TypeScript SDKs read `PODIUM_CRYPTO_PROFILE` and `PODIUM_CRYPTO_EXCEPTIONS` at construction, ignore entries outside their surfaces, and refuse a `:cnsa1` entry on a TLS surface with `config.invalid`. Under `cnsa2` they refuse an `https` registry URL without `registry-client`, each `https` request and each request through an `https://` proxy on a surface without an entry, a caller-supplied `fetcher` or `opener` whose surfaces lack entries, an Ed25519 key set, a version 3 record, a `sha256:` content pin, and a policy signer the profile refuses; they follow redirects themselves under the rules of the profile, apply the profile to each attestation bundle, and the TypeScript SDK sends its requests through `node:http` and `node:https`, refuses Node's environment-proxy mode with an `https://` proxy, and refuses a request when a dependency has replaced or patched Node's global agent. Under `default` nothing changes. See [Cryptography profile](docs/consuming/custom-via-sdk.md#cryptography-profile).
- **Posture table**: the registry and `podium-mcp` log one `posture:` line per surface at start under every profile, with warnings for each configured use of a 256-bit elliptic curve and for a registry audit chain on version 1. The log also warns at the first use of an Ed25519 or ECDSA P-256 SSH agent key and notes a `public-good` trusted root refresh that changes its keys. See [Posture](docs/reference/configuration.md#posture).
- **SHA-384 attestation digests**: the package and layer digests gain a SHA-384 form under the tags `podium/package-digest/2` and `podium/layer-digest/2`. `podium attest --format statement` writes it in a `sha384` member beside the `sha256` member of every subject; the checksums format stays SHA-256. Registry ingest, `podium-mcp`, `podium sync`, `podium attest check`, `podium attest import`, and both SDKs compare a `sha384` member with the SHA-384 form when a subject carries one, so a subject whose `sha384` member names another value matches nothing. See [`podium attest`](docs/reference/cli.md#output-files) and the [upgrade notes](docs/deployment/operations/upgrade-notes.md#sha-384-attestation-digests-content-pins-and-the-plan-digest).
- **SHA-384 content pins**: a reference can pin a version as `<id>@sha384:<96 hexadecimal digits>`, which selects the version whose content digest matches. The registry computes the digest from bytes that pass stored-row admission, skips and logs a candidate that fails admission, and answers with that candidate's admission error when no candidate matches. The consumers refuse a record whose content digest differs from the pin with `materialize.request_mismatch` and the new constraint `content_digest`. A 0.8.0 consumer or registry refuses the pin. See [Versions and pinning](docs/managing/lifecycle.md#versions-and-pinning).
- **Audit schema version 2**: audit records gain schema version 2, whose `hash` and `prev_hash` are SHA-384 values of 96 hexadecimal digits; the JSON Schema is published as `pkg/audit/schema/audit-event.v2.schema.json` beside version 1. A deployment first started on 0.9.0 writes version 2 to every destination and records the audit marker `audit-schema-2` in its metadata store. An upgraded deployment, and the local stream of `podium-mcp`, keep writing version 1 until `PODIUM_AUDIT_SCHEMA=2` is set, and a registry whose file destination ends with a version 2 record also moves to version 2; a deployment's version only rises. `PODIUM_AUDIT_SCHEMA` takes `2` or no value, and any other value refuses the start with `config.invalid`. A retention or erasure rewrite re-chains under the higher of the file's version and the process's version, and `podium admin migrate-to-standard` matches the target's marker to the source. External chain verifiers, SIEM rules that recompute `prev_hash`, and receivers that validate against the published schema accept version 2 before a new deployment starts or an existing one switches. A later release makes version 2 the default for every deployment and announces it one release ahead. See [Schema versions](docs/reference/audit-events.md#schema-versions) and the [upgrade notes](docs/deployment/operations/upgrade-notes.md#audit-schema-version-2-and-sha-384-erasure-tombstones).
- **`audit.version_regressed` event**: the scheduled verification reports a version 1 record that chains from a version 2 record, which a release before 0.9.0 appends to a shared file, as a version regression rather than a gap. The registry logs a warning and records one `audit.version_regressed` event per such record, keyed by its hash, verification continues past it, and a file whose only finding is a regression records no `audit.gap_detected` event. See [Event types](docs/reference/audit-events.md#event-types).
- **SHA-384 lock package digests**: `podium sync` records `package_digest` in its SHA-384 form when an accepted subject lists it and in its SHA-256 form otherwise, from a filesystem source and a server source alike. The lock stays version 2. See [The lock file](docs/signing-and-attestation/consumers/podium-sync.md#the-lock-file).
- **ML-DSA-87 identity keys**: a runtime record in the `PODIUM_RUNTIME_KEYS_PATH` file can name `ML-DSA-87` with an ML-DSA-87 public key, and an `oidc-jwt` issuer's JWKS can publish an `AKP` key whose `alg` is `ML-DSA-87`. The registry verifies `ML-DSA-87` tokens with the empty context string, as RFC 9964 specifies. The web UI's browser sign-in cannot carry an ML-DSA-87 access token, which is larger than a browser cookie. See [Runtime key algorithms](docs/deployment/modes/clustered.md#runtime-key-algorithms) and [Signing key minimum](docs/deployment/identity/oidc/index.md#signing-key-minimum).
- **P-384 and ML-DSA-87 author keys**: a key-based signer of a layer or consumer trust policy can name an ECDSA P-384 key, verified over SHA-384, or an ML-DSA-87 key, verified with the empty context, beside an ECDSA P-256 key. `podium attest --format statement --public-key <file>` writes each statement's DSSE pre-authentication encoding (`.pae`) and, for an ML-DSA-87 key, its FIPS 204 external μ (`.mu`), and `podium attest import --statement <file> --signature <file>` builds the key-signed bundle from a signature made outside Podium, because no Sigstore tool signs with ML-DSA-87. An SDK on a runtime without ML-DSA-87 refuses a policy whose rule above `none` names an ML-DSA-87 key with `config.signature_provider_unavailable`. A release before 0.9.0 refuses a policy that names a P-384 or ML-DSA-87 key. See [Sign in other environments](docs/signing-and-attestation/authors/other-environments.md#sign-with-a-key).
- **Sigstore timestamp option**: a Sigstore instance takes `timestamp: optional` (the default) or `required`, through the registry key `sigstore.public_good.timestamp`, the `timestamp` key of a `sigstore.instances` entry, and the `public_good` and instance `timestamp` members of a consumer policy file. Under `required` the integrated time of a Rekor v1 signed entry timestamp is no verified time, so a certificate-signed bundle needs an RFC 3161 timestamp. The option joins the registry's policy key only when it is `required`, so turning it on re-evaluates the stored links at the next start. A consumer policy file that holds the new members is refused by releases before 0.9.0. See [Timestamp option](docs/reference/configuration.md#timestamp-option).
- **SHA-384 webhook signatures**: every outbound webhook delivery carries `X-Podium-Signature-384`, which holds `sha384=` followed by the lowercase hex HMAC-SHA-384 of the body under the receiver's secret, beside the unchanged `X-Podium-Signature` header. A notification webhook request signed with `PODIUM_NOTIFICATION_WEBHOOK_SECRET` carries both headers too. A receiver verifies either header. See [Verify a delivery](docs/deployment/operations/outbound-webhooks.md#verify-a-delivery).
- **Required STARTTLS for notification email**: `PODIUM_NOTIFICATION_SMTP_TLS` takes `opportunistic` (the default, the earlier behavior) or `required`, under which the email provider sends no notification when the relay does not offer STARTTLS and logs the failure. A STARTTLS handshake whose relay certificate does not verify fails the delivery under either value. Any other value, and a value of white space alone, refuses the start with `config.invalid`. See [STARTTLS for notification email](docs/deployment/operations/observability.md#starttls-for-notification-email).
- **Signed release checksums**: each release publishes `SHA384SUMS`, which lists the SHA-384 digest of every binary, every archive, and `podium-server-image.txt`, a file that names the container image by its manifest digest, with an ML-DSA-87 signature (`SHA384SUMS.ml-dsa-87.sig`, empty context) and an ECDSA P-384 signature (`SHA384SUMS.p384.sig`) from keys held in AWS KMS. The public keys are in the repository under `docs/assets/release-keys/` and on the documentation site. See [Verifying a release](docs/deployment/operations/verifying-releases.md).

### Changed

- **Identity key minimum**: a runtime record whose RSA key is under 2048 bits, whose ECDSA key is on another curve than its algorithm names, or whose algorithm is outside `RS256`, `RS384`, `RS512`, `ES256`, `ES384`, `ES512`, `EdDSA`, and `ML-DSA-87` as written there refuses the start under every identity provider with `config.runtime_keys_unavailable`, and `podium admin runtime register` refuses such a key. An `oidc-jwt` registry skips a JWKS RSA key under 2048 bits and logs its `kid` once, refuses to start when no key of the set is usable, and rejects a token whose `alg` names another curve's algorithm than its EC key with `auth.untrusted_token`. This is a backward-incompatible change. `identity.ParsePublicKeyPEM` and `identity.RuntimeKeyRegistry.Register` apply the same rule for programs that import the package. See the [upgrade notes](docs/deployment/operations/upgrade-notes.md#identity-key-minimum-and-ml-dsa-87-identity-keys).
- **Built-in client minimums of 0.8.0**: the built-in minimums of the client names `cli`, `mcp`, and `sdk` are 0.8.0, so with no operator minimum a registry refuses every release of the `podium` CLI, the MCP server, and the SDKs before 0.8.0 with `registry.client_version_unsupported`. The 0.7.0 CLI and SDKs name no delivery record version and cannot verify the versions the registry now serves. A start whose `PODIUM_CLIENT_MIN_VERSIONS` or `client_min_versions` names a version below 0.8.0 is refused with `config.invalid`. This is a backward-incompatible change for 0.7.0 CLI and SDK users and for operator minimums below 0.8.0. See [Client versions](docs/reference/configuration.md#client-versions) and the [upgrade notes](docs/deployment/operations/upgrade-notes.md#built-in-client-minimums-and-the-end-of-delivery-record-version-2).
- **Source-tree client versions are admitted**: the client version floor admits a reported version whose major, minor, and patch numbers are all zero, such as the `0.0.0-dev` of a TypeScript SDK used from a source checkout or through `npm link`, under every built-in and operator minimum. See [Client version floor](docs/reference/http-api.md#client-version-floor).
- **No delivery record version 2**: the registry serves delivery record version 3 when its signing key is Ed25519 or it runs with `PODIUM_SIGN=none`, and version 4 when its signing key is ML-DSA-87, to every request and batch item whatever `X-Podium-Delivery-Record` or the batch `delivery_record` member names. Every response carries `delivery_record` and the `content_digest` members. `podium-mcp`, `podium sync`, `podium verify`, a marketplace render, and both SDKs refuse a version 2 record, which a registry before 0.8.0 serves, on every load with `materialize.request_mismatch`, the constraint `delivery_record`, `served: 2`, and `required: 3`. `podium-mcp` reads no revision mark or cached delivery directory that an earlier release recorded for a version 2 answer. This is a backward-incompatible change for consumers of a registry before 0.8.0 and for scripts that read version 2 records. See [Delivery record version](docs/reference/http-api.md#delivery-record-version) and the [upgrade notes](docs/deployment/operations/upgrade-notes.md#built-in-client-minimums-and-the-end-of-delivery-record-version-2).
- **`podium sign --content-hash sha384:` under an Ed25519 key is refused**: the command exits 1 and signs nothing, because an Ed25519 signature over a `sha384:` value is also a valid delivery record version 3 signature over the same bytes, and names the remedies, a `sha256:` value or a rotation to ML-DSA-87. `podium verify --content-hash` still verifies such an envelope made by 0.8.0 and prints a warning. This is a backward-incompatible change for a documented 0.8.0 invocation. See the [upgrade notes](docs/deployment/operations/upgrade-notes.md#sha-384-attestation-digests-content-pins-and-the-plan-digest).
- **SHA-384 `sign-stored-rows` plan digest**: the dry run prints a `sha384:` plan digest under `podium/sign-stored-rows-plan/3`, which also covers each row's content digest under an ML-DSA-87 signing key, and `--plan-digest` accepts only that form. A `sha256:` digest from a 0.8.0 dry run is a usage error that tells the operator to run the dry run again, and the Helm chart's `migration.planDigest` takes the new form. This is a backward-incompatible change. See [Plan digest](docs/reference/cli.md#plan-digest).
- **New registry and anchor keys default to ML-DSA-87**: `podium admin signing-key generate` without `--algorithm` writes an ML-DSA-87 key, and a registry that finds no key file generates an ML-DSA-87 signing key on its first start, and an ML-DSA-87 anchor key when anchoring runs, so a new registry serves delivery record version 4. A registry that regenerates a lost key file also gets an ML-DSA-87 key. Existing key files keep their algorithm. This is a backward-incompatible change for a new registry whose consumers run 0.8.0, which refuse version 4 with `materialize.record_version_unsupported`, and whose SDK consumers run Node 22 or `cryptography` earlier than 48, which refuse the key with `config.signature_provider_unavailable`; such a registry writes Ed25519 key files with `podium admin signing-key generate --algorithm ed25519` before its first start. A 0.8.0 binary refuses a generated ML-DSA-87 key file. See [Generate a key](docs/signing-and-attestation/registry/delivery-keys.md#generate-a-key) and the [upgrade notes](docs/deployment/operations/upgrade-notes.md#new-keys-default-to-ml-dsa-87).
- **SHA-384 erasure tombstones**: an erasure writes `redacted-<sha384(user_id+salt)>` in audit records of both schema versions and in the change events the registry keeps. Tombstones written before 0.9.0 keep their SHA-256 form, so SIEM rules that match tombstones match both forms. See [Retention and erasure](docs/reference/audit-events.md#retention-and-erasure).
- **`sign-stored-rows` opens the store before its audit stream**: the command decides its audit schema version as a start does, so a file destination it cannot open is refused after the store opens. The refused run records no floor and no audit marker.
- **`podium attest init` workflows verify the release signature**: the install step of the workflow that `podium attest init` writes also verifies the ECDSA P-384 signature over the release's `SHA384SUMS`, under the release key the workflow carries, and the binary's line in that file, beside its build provenance check, and fails when the release publishes no signed `SHA384SUMS`. A workflow written by a version older than 0.9.0, such as a source build, installs 0.9.0. Workflows that an earlier release wrote are unchanged. See [Sign with GitHub Actions](docs/signing-and-attestation/authors/github-actions.md#how-the-workflow-runs).
- **Go packages**: `audit.OpenOptions` gains `SchemaVersion`, `audit.Stream` gains `Version` and `Check`, `audit.FileSink` gains `Check`, and `audit.Tombstone` returns the SHA-384 form; the `store.Store` interface gains `RecordRollbackFloor` and `NewAtOpen`. `sign.DefaultAlgorithm` names the algorithm of a newly generated registry-managed key; `sign.SigningKey` returns an ML-DSA-87 seed as well as an Ed25519 key; `ingest.SignerFunc` receives the content digest beside the content hash; `version.DeliveryRecordImplemented` is 4. `sign.AttestationStatement.Lists` takes the hexadecimal SHA-384 form of the digest as a third argument; `attest.Package`, `attest.Subject`, and `attest.Layer` carry the SHA-384 inputs, and `attest.PackageDigest2` and `attest.LayerDigest2` compute the SHA-384 forms; `version.PinContentDigest` is the kind of a `sha384:` pin. `version.ServedRecordVersion` takes whether the registry signs with ML-DSA-87 and replaces `version.RequestedRecordVersion` and its variants; `version.FramesLayer` and the version 2 delivery hash are removed, a body with no `delivery_record` returns a `*version.Version2RecordError`, and `attest.Request` and `attest.BatchRequest` lose `RequireLayerVerification`.

### Removed

- **Layer verification setting**: `PODIUM_REQUIRE_LAYER_VERIFICATION`, `defaults.require_layer_verification` in `sync.yaml`, the `--require-layer-verification` flag and `require-layer-verification` configuration-file key of `podium-mcp`, the `require_layer_verification` argument of the Python SDK, and the `requireLayerVerification` option of the TypeScript SDK are removed, because every consumer refuses version 2 records. The user's own `sync.yaml` and the machine file that still set `defaults.require_layer_verification` are refused as an unknown key with a message that tells the user to delete it, so `podium sync` and `podium verify` exit 2, `podium-mcp` refuses to start, and an SDK client fails its resolution. The Python SDK raises `TypeError` on the removed argument. This is a backward-incompatible change. See the [upgrade notes](docs/deployment/operations/upgrade-notes.md#built-in-client-minimums-and-the-end-of-delivery-record-version-2).

### Fixed

- **Stored tenant trust floors that break a floor rule fail closed**: a multi-tenant registry applied the trust floor of a tenant row as stored when the floor named an unknown or repeated required type, a signer entry with no issuer or with both owner members, or a Sigstore instance that `sigstore.instances` does not configure, such as an instance an operator removed after setting the floor. The registry now treats such a floor as a floor it cannot read, as it already treated a floor whose mode it cannot read. The ingest cycles of the tenant's layers fail before they write anything, and loads of their verified versions, layer registrations, trust updates, and `GET /v1/layers/trust_floor` answer `500 registry.unavailable`. A start stops with an error that names the tenant and the rule when any tenant that holds such a floor has a stored layer, because the start re-evaluates every stored layer of every tenant. To remove an instance that a tenant floor names, add the instance back, start the registry, repair the floor with `PATCH /v1/admin/tenants/{id}`, and then remove the instance. A start without `--layer-path` no longer reads the floor of the `default` tenant for bootstrap layers it does not have. See the [upgrade notes](docs/deployment/operations/upgrade-notes.md#stored-tenant-floors-that-break-a-floor-rule).

- **Raw ECDSA signatures in key-signed bundles**: the registry, `podium-mcp`, `podium sync`, `podium verify`, and `podium attest check` accepted a key-signed bundle whose ECDSA signature was the raw `r||s` concatenation in place of its DER encoding, which the Python and TypeScript SDKs refuse. Every Go verifier now refuses such a bundle with the reason `signature`.
- **Compressed ECDSA author keys in the TypeScript SDK**: the TypeScript SDK accepted a key-based signer whose ECDSA public key holds a compressed point, which Go and the Python SDK refuse. It now refuses such a key when it loads the policy, as the other consumers do.

### Documentation

- **Change process for spec changes**: spec changes are recorded as change folders under `changes/` in place of proposals under `proposals/`, which stay as an archive. Each folder records a change's problem, decisions, steps, and reviews, and each step lands its spec edits, code, tests, and documentation through one pull request. See the [governance page](docs/about/governance.md#decision-making) and [`changes/README.md`](https://github.com/lennylabs/podium/blob/main/changes/README.md).

## [0.8.0] - 2026-12-07

### Added

- **Layer-qualified loads and delivery record version 3**:
  - `GET|HEAD /v1/load_artifact` takes a `layer` parameter and `POST /v1/artifacts:batchLoad` a `layer_pins` map, which load one layer's copy of an ID. The MCP tools, `podium artifact show --layer`, `podium sync`, `podium verify`, and the SDKs select a layer the same way or with `<id>@layer:<layer-ref>`, and search results, the catalog, and batch items name the serving layer in `layer`. A malformed version pin is refused with `400 registry.invalid_argument`.
  - The `X-Podium-Delivery-Record: 3` header or the `delivery_record: 3` body member selects a version 3 delivery record, which frames the serving layer and SHA-384 digests and carries a `sha384:` delivery hash. Other requests receive version 2. The consumers request version 3, refuse a record of another layer with `materialize.request_mismatch`, and refuse a record above version 3 with the new code `materialize.record_version_unsupported` ([#158](https://github.com/lennylabs/podium/issues/158)).
  - `PODIUM_REQUIRE_LAYER_VERIFICATION` (`defaults.require_layer_verification`, `--require-layer-verification`, and the SDK arguments `require_layer_verification` and `requireLayerVerification`), `false` by default, refuses version 2 records. Set it once every registry a consumer reaches runs 0.8.0. A `podium sync` lock that records `delivery_record: 3` also refuses them; remove that line after a registry rollback.

  See [Layer-qualified loads](docs/reference/http-api.md#layer-qualified-loads) and the upgrade notes on [consumers of copies in several layers](docs/deployment/operations/upgrade-notes.md#consumers-of-copies-in-several-layers) and [SHA-384 digests](docs/deployment/operations/upgrade-notes.md#sha-384-digests-in-delivery-record-version-3).
- **Reads of one copy, and copies in the web UI**: `GET /v1/artifact_versions` lists the versions of one copy of an artifact, newest first. `GET /v1/overlap` takes `layer` and `GET|POST /v1/usage` takes `copy_layer` to report on one copy. The web UI marks each search result `from <layer>`, opens one copy at `#/artifact/<id>@layer:<layer-ref>@<version>`, and gives the artifact viewer a version picker. See [Version list](docs/reference/http-api.md#version-list) and [Copies in the web UI](docs/deployment/content/layers.md#copies-in-the-web-ui).
- **Domain listing, and one table on each domain page of the web UI**: `GET /v1/domain_artifacts` lists the visible artifacts of a domain, or of its subtree with `include_subdomains=true`, with a filter, a sort, and paging. The web UI's domain page shows one sortable, filterable table of this listing below its subdomains, in place of the card list and curated rows. See [Domain listing](docs/reference/http-api.md#domain-listing).
- **Client version floor**: the registry refuses `podium`, `podium-mcp`, and SDK releases below a per-client minimum with `400` and the new code `registry.client_version_unsupported`, which the SDKs raise as `ClientVersionUnsupported`. `PODIUM_CLIENT_MIN_VERSIONS` (`client_min_versions`, for example `cli=0.8.0,mcp=0.8.0`) raises the built-in minimum, `PODIUM_CLIENT_UPGRADE_MESSAGE` (`client_upgrade_message`) sets the message, and a value below the built-in minimum refuses startup with `config.invalid`. The built-in `mcp` minimum is 0.8.0, so upgrade every `podium-mcp` with the registry. The floor reads a reported version without one leading `v` or `V`, so the `v0.7.0` that a release binary reports is refused. This is a backward-incompatible change. See the [upgrade notes](docs/deployment/operations/upgrade-notes.md#client-version-floor).
- **Author attestation subjects and bundles in the CLI**: `podium attest` writes the subjects a signer signs for one layer, the layer digest and each package digest, with `--commit`, `--max-subjects` (default 1024), and `--signed-time`. `podium attest import` copies signed Sigstore bundles into the layer's `.podium/attestations/` directory and prunes stale ones unless `--no-prune` is given, and `podium attest check` exits 1 when content lacks a matching subject. `PODIUM_ATTESTATION_MAX_BYTES` (default 1 MiB) and `PODIUM_ATTESTATION_MAX_BUNDLES` (default 64) bound the directory, and `podium layer show <id> --requirements` writes a layer's requirements file. See [`podium attest`](docs/reference/cli.md#podium-attest).
- **`podium attest init` and `podium layer register --trust-preset github-actions`**: `podium attest init` writes a GitHub Actions workflow that signs each layer root with `actions/attest-build-provenance` on each push to the default branch and publishes the signed state to the `podium/signed` branch. `--trust-preset github-actions` reads the repository through the GitHub API with `GH_TOKEN` or `GITHUB_TOKEN` under `PODIUM_GITHUB_API_TIMEOUT` (default `30s`) and registers the layer at `podium/signed` under `require`, or prints explicit trust flags when it cannot. See [Signing with GitHub Actions](docs/signing-and-attestation/authors/github-actions.md).
- **Attested release binaries**: the release workflow attests each published binary with `actions/attest-build-provenance`. Verify one with `gh attestation verify <file> --repo lennylabs/podium --cert-identity https://github.com/lennylabs/podium/.github/workflows/release.yml@refs/tags/vX.Y.Z --cert-oidc-issuer https://token.actions.githubusercontent.com --deny-self-hosted-runners`. See [`podium attest init`](docs/signing-and-attestation/authors/github-actions.md#podium-attest-init).
- **Layer trust policy**: each layer carries `trust_mode` (`none`, `warn`, or `require`; an empty mode takes the new `PODIUM_LAYER_TRUST_DEFAULT`, default `none`), `trust_requirements`, `trust_require_types`, and, for a `local` layer, `trust_layer_root`.
  - A signer names an OIDC issuer and a certificate identity bound to a source and a ref, or an ECDSA P-256 `public_key`, whose bundles are refused with `ingest.attestation_stale` when dated later than the registry clock plus `PODIUM_ATTESTATION_SIGNED_TIME_ALLOWANCE` (default `5m`). A policy can hold several requirements, one of them marked `covers_layer: true`, and `trust_require_types` names types, such as `hook`, whose failure drops the artifact under `warn` too.
  - The layer endpoints, `registry.yaml`, `PODIUM_LAYER_TRUST_REQUIREMENTS_FILE` for `--layer-path` layers, and the new `--trust`, `--trust-signer`, `--trust-source-*`, `--trust-any-source`, `--trust-any-ref`, `--trust-instance`, `--trust-layer-root`, `--trust-public-key`, `--trust-requirements-file`, `--trust-require-type`, and `--clear-trust-*` flags of `podium layer register` and `update` set the policy, and the new `podium layer show <id>` prints it.
  - An invalid policy is refused with `registry.invalid_argument`, and an invalid declaration or `PODIUM_LAYER_TRUST_DEFAULT` refuses startup with the new `config.invalid_layer_trust`.

  See [Layer trust policy](docs/deployment/content/layers.md#layer-trust-policy) and the [upgrade notes](docs/deployment/operations/upgrade-notes.md#signing-and-attestation-in-the-registry).
- **Sigstore instances and trusted roots**: the registry verifies author attestations against the built-in `public-good` Sigstore instance and the instances that `sigstore.instances` in `registry.yaml` adds, such as `github`. It refreshes the `public-good` root every `PODIUM_SIGSTORE_ROOT_REFRESH` (default `24h`, timeout `PODIUM_SIGSTORE_ROOT_REFRESH_TIMEOUT`, default `30s`) and refuses a root older than `PODIUM_SIGSTORE_ROOT_MAX_AGE` (default `2160h`), which a binary built from source reaches until a refresh succeeds. `PODIUM_ATTESTATION_TRUSTED_ROOT_FILE` supplies a static root for an air-gapped registry, and an unusable root or instance refuses startup with `config.invalid`. See the [configuration reference](docs/reference/configuration.md#author-attestation).
- **Ingest verification of author attestations**: every ingest under `warn` or `require` verifies the bundles in the layer's `.podium/attestations/` directory against the layer digest, the attestation mark, and each package digest before it writes. Under `require` a failure refuses the cycle with `422` and one of the new codes `ingest.attestation_missing`, `ingest.attestation_mismatch`, `ingest.attestation_stale`, `ingest.attestation_invalid`, `ingest.attestation_policy_invalid`, or `ingest.attestation_root_stale`, and the stored versions keep serving; under `warn` the failure is recorded. `podium layer show` prints the result, and the audit log gains `layer.attestation_verified`, `layer.attestation_failed`, and `layer.attestation_mark_reset`. See [Ingest verification](docs/signing-and-attestation/registry/ingest.md).
- **Attestation mark reset and policy restore**: `podium layer reingest --reset-attestation-mark [--to-commit <sha>]`, and the same flags on `podium layer update` (`reset_attestation_mark` and `to_commit` in the API), let the next ingest accept an older signed state. `podium layer update --restore-trust-from <file>` restores a policy that `podium layer show <id>` wrote. See [Mark reset and policy restore](docs/reference/cli.md#mark-reset-and-policy-restore).
- **Attestation links, outcomes, package digests, and coverage**: an ingest under `warn` or `require` links each accepted bundle to the versions it names, and each version carries an outcome of `verified`, `failed`, or `not_evaluated`. `load_artifact` responses and batch items carry `attestations` and `attestation_outcome`. `load_artifact` responses also carry the new `package_digest`, which the first 0.8.0 start fills for stored versions, and batch items do not carry it. The new `GET /v1/attestations/{digest}` serves a linked bundle, withholding one that names a version the caller cannot see, and the new `GET /v1/attestation_coverage` counts visible artifacts by outcome. Stored bundles count toward the storage quota. See [Links and outcomes](docs/signing-and-attestation/registry/ingest.md#links-and-outcomes) and the upgrade notes on [bundles that name another layer's versions](docs/deployment/operations/upgrade-notes.md#attestation-bundles-that-name-another-layers-versions).
- **Tenant trust floor**: a tenant carries a trust floor of a minimum mode, required types, and admissible signers, which every layer policy meets. A multi-tenant registry sets it through the tenant members `trust_floor_mode`, `trust_floor_require_types`, and `trust_floor_signers`, and a single-tenant registry through `PODIUM_LAYER_TRUST_FLOOR_FILE` or the `registry.yaml` key `trust_floor`; an unusable floor refuses startup with `config.invalid_layer_trust`. A policy below the floor is refused, an existing layer below it fails each ingest with `ingest.attestation_policy_invalid`, and `GET /v1/layers/trust_floor` reports the floor to a tenant admin. See [Read the floor](docs/signing-and-attestation/registry/tenant-floor.md#read-the-floor).
- **Attestation checks in consumers**. This is a backward-incompatible change.
  - `podium-mcp`, `podium sync`, `podium verify`, marketplace renders, and the SDKs refuse a record that does not answer the request with `materialize.request_mismatch`. Under a consumer trust policy they check author attestations and refuse with the `materialize.attestation_*` codes under `require`.
  - The policy comes from `PODIUM_ATTESTATION_POLICY`, `PODIUM_ATTESTATION_POLICY_FILE`, the `defaults.attestation` block of `sync.yaml`, the machine file `/etc/podium/sync.yaml`, and the `podium-mcp` flags `--attestation-policy` and `--attestation-policy-file`. A policy that does not load fails with `config.attestation_policy_unavailable`, and a `~/.podium/sync.yaml` or machine file that does not parse or holds an unknown key refuses the start of `podium-mcp`. `podium-mcp` reads `~/.podium/sync.yaml` from the home directory that the account database records rather than from `HOME`, so on a Linux account that exists only in LDAP, SSSD, or another directory service it reads no user file, `defaults.registry` included. Such a host sets `PODIUM_REGISTRY` or `--registry` and keeps its policy in the machine file.
  - The sync lock becomes version 2, `pin_signers` refuses a signer change, `PODIUM_ATTESTATION_FETCH_TIMEOUT` (default `30s`) bounds the bundle fetch, `defaults.attestation.overlay: allow` applies the workspace overlay to required IDs, and marketplace plugin names must be portable and distinct without regard to case.
  - `podium-py` depends on PyYAML (`>=6.0.1,<7`) and needs `podium-sdk[attest]` for certificate signers. `podium-ts` needs the optional `@sigstore/verify` 4.1.4, `@sigstore/bundle` 5.0.1, `@sigstore/protobuf-specs` 0.5.2, and `@sigstore/core` 4.0.2 peer dependencies.

  See [Attestation policy](docs/signing-and-attestation/consumers/attestation-policy.md) and the upgrade notes on [podium-mcp](docs/deployment/operations/upgrade-notes.md#attestation-check-in-podium-mcp), [`podium sync`](docs/deployment/operations/upgrade-notes.md#author-attestation-in-podium-sync-marketplace-renders-and-podium-verify), [podium-py](docs/deployment/operations/upgrade-notes.md#attestation-check-in-podium-py), and [podium-ts](docs/deployment/operations/upgrade-notes.md#attestation-check-in-the-typescript-sdk).
- **Output ownership**: when IDs under different consumer trust policy rules contest an output, compared without regard to case and Unicode composition, the ID under `require` keeps it and the other is skipped with `materialize.output_conflict`, and a marketplace render fails. Under a policy above `none`, consumers record outputs in `.podium/outputs.json` under a lock (`PODIUM_LOCK_STALE_AFTER`, default `10s`), and `podium output release <id> --target <dir>` ends an ID's hold. Add `.podium/outputs.json.lock` to the `.gitignore` of each existing workspace. See the [upgrade notes](docs/deployment/operations/upgrade-notes.md#author-attestation-in-podium-sync-marketplace-renders-and-podium-verify).
- **Signing and attestation in the web UI**: the artifact viewer gains an **Attestations** tab (`?tab=attestations`) with each link's verdict, signer, and bundle; the browser verifies nothing. Search and domain tables mark verified and failed artifacts, search gains a "Verified only" switch, `#/layers/coverage` lists each layer's verified share, the layer panel edits trust policies, and `#/admin/trust` shows the tenant trust floor. See [Attestations tab](docs/signing-and-attestation/registry/ingest.md#attestations-tab-in-the-web-ui).
- **The `lint.non_portable_name` warning**: lint warns on a canonical ID or resource path with a segment that some file system resolves to another name, such as a trailing `.`, a Windows device name, or an 8.3 short name such as `GIT~1`. The registry stores such an artifact, and every `podium sync` refuses it, so rename it. This is a backward-incompatible change. See the [upgrade notes](docs/deployment/operations/upgrade-notes.md#author-attestation-in-podium-sync-marketplace-renders-and-podium-verify).
- **Change events across replicas, with resume**: every replica serves `GET /v1/events` from a record in the metadata store, so a subscriber behind a load balancer receives every replica's events, where 0.7.0 delivered one replica's events and lost those of a disconnection. A stream opened with `after=<id>` resumes on any replica, and `podium sync --watch` and the SDKs resume this way. `PODIUM_CHANGE_EVENT_POLL_INTERVAL` (default `1s`) and `PODIUM_CHANGE_EVENT_RETENTION` (default `24h`) tune the record. See the [upgrade notes](docs/deployment/operations/upgrade-notes.md#change-events-across-replicas).
- **Drain before shutdown, and a shutdown deadline**: on its first SIGTERM or SIGINT a registry keeps serving for the new `PODIUM_SHUTDOWN_DRAIN_DELAY` (default 5 seconds, 0 on a standalone registry) while `/readyz` answers `503`, and then drains within the new `PODIUM_SHUTDOWN_TIMEOUT` (default 15 seconds). Raise a process supervisor's stop timeout to cover the drain delay, and set the delay explicitly on standalone registries behind one load balancer. See [Shutdown](docs/reference/configuration.md#shutdown).
- **Disruption controls in the Helm chart**: the chart renders a PodDisruptionBudget from 2 replicas, a topology spread, `readinessProbe` values, and `shutdown.drainDelaySeconds` and `shutdown.timeoutSeconds`, which also set `terminationGracePeriodSeconds` (default 90 seconds). `strategy.rollingUpdate.maxUnavailable` defaults to `0`, where it was `25%`. A render whose `extraEnv` names a shutdown variable fails, so move those values to `shutdown`. This is a backward-incompatible change. See the [upgrade notes](docs/deployment/operations/upgrade-notes.md#drain-before-shutdown-and-chart-disruption-controls).
- **Warnings for layer visibility a registry does not apply**: a registry with no request-time identity verifier, or in public mode, shows every layer to every caller. On such a registry, a layer write that sets no `public` grant returns a `warnings` array, which the CLI and the web UI show, and each start logs a count of such layers. Nothing that worked before is refused. See [Access control](docs/deployment/content/access-control.md#when-visibility-is-not-enforced).

### Changed

- **0.8.0 is a rollback floor**. This is a backward-incompatible change.
  - The metadata store keys artifact versions, vectors, attestation links, and overlap records by layer. Back up the metadata store, a collocated vector store, the signing key, and the configuration, and stop every 0.7.0 process before the first 0.8.0 process starts.
  - The default single-node layout migrates at its first start. Every other store runs `podium-server layer-keys migrate` first, or a start exits with `config.layer_keys_migration_required`, and a migration that cannot open a pgvector or sqlite-vec database refuses with the new `config.vector_store_unavailable`. Helm runs the migrate Job with `migration.mode: layer-keys`, without `--atomic` or `--rollback-on-failure`. `PODIUM_VECTOR_REKEY_TIMEOUT_SECONDS` (default 30) and `PODIUM_PGVECTOR_SETUP_TIMEOUT_SECONDS` (default 60) bound the managed-vector re-key and the pgvector open.
  - The store records `rollback-floor/0.8.0`, and an older build exits with `config.store_from_newer_release` and writes nothing, so a `helm rollback` or a GitOps revert starts no serving pod. A rollback restores the pre-upgrade backup and loses every write 0.8.0 made.

  See the [upgrade checklist](docs/deployment/operations/upgrade-notes.md#upgrade-checklist) and [Rollback floor for per-layer keys](docs/deployment/operations/upgrade-notes.md#rollback-floor-for-per-layer-keys).
- **`podium-mcp` requires `PODIUM_MATERIALIZE_ROOT`, and `load_artifact` takes no destination argument**: the variable names the directory every `load_artifact` call writes into, or is `none` for content-only loads that write no file, and an unset, blank, or miscased value refuses startup with `config.invalid`. The `destination` argument and its aliases `materialize_root` and `path` are removed and ignored, so the model cannot direct a write outside the root. Set the variable to the project directory in each MCP entry, or to `none` for Claude Desktop. This is a backward-incompatible change. See the [upgrade notes](docs/deployment/operations/upgrade-notes.md#required-materialization-root-of-podium-mcp).
- **Copies of one ID in several layers**. This is a backward-incompatible change.
  - An ingest stores an artifact whose ID another layer holds as its own copy, and `ingest.collision` is removed. Version immutability and the artifact quota apply per layer and ID.
  - A load that names no layer serves the first copy in the caller's order: the caller's own user-defined layers, the admin-defined layers, the other visible user-defined layers, and then rows stored with no layer. A version that only another layer holds answers `registry.not_found`, so pin it with `layer` or `@layer:<layer-ref>`. Responses carry `overrides`, and every read and report uses the same copy.
  - The `load_artifact` entity tag becomes `"<content_hash>+<fingerprint>"`, and an `id` that holds `@` is refused with `400 registry.invalid_argument`, where 0.7.0 answered `404`.
  - Against a local catalog, `podium sync` keeps the highest-precedence copy and exits 0, where 0.7.0 exited 1, and `podium lint` warns with the new `lint.shadowed_artifact`. In the Go library, `pkg/registry/filesystem` replaces `CollisionPolicyError` and `CollisionPolicyDrop` with `WalkOptions.OnShadow`.

  See [Copies of one ID in several layers](docs/deployment/content/layers.md#copies-of-one-id-in-several-layers) and the upgrade notes on [copies at ingest](docs/deployment/operations/upgrade-notes.md#copies-of-one-id-at-ingest) and [resolution](docs/deployment/operations/upgrade-notes.md#resolution-of-copies-in-several-layers).
- **Outbound webhooks shared by every replica**: the registry keeps webhook receivers, pending deliveries, and debounce windows in the metadata store, so every replica delivers to the same receivers across restarts. Delivery is at least once, so make each receiver deduplicate on `X-Podium-Delivery-Id`. `PODIUM_WEBHOOK_ATTEMPT_TIMEOUT` (30 seconds) and `PODIUM_WEBHOOK_POLL_INTERVAL` (1 second) bound attempts and polling, `layer.history_rewritten` is sent beside `layer.ingested`, and a debounce batch keeps copies of one ID in different layers apart. `PODIUM_WEBHOOK_STORE_PATH` is removed, so register its receivers again after the upgrade. This is a backward-incompatible change. See the [upgrade notes](docs/deployment/operations/upgrade-notes.md#outbound-webhook-receivers-in-the-metadata-store).
- **Errors of MCP resource requests**: `podium-mcp` answers a failed `resources/list` or `resources/read` with a JSON-RPC error (`-32002` for `registry.not_found`, `-32602` for `registry.invalid_argument`, and `-32603` otherwise) whose `data` is the error envelope, where it returned the envelope as a result with `resources.*` codes. Read `error.data.code`. This is a backward-incompatible change for MCP clients that read the old envelope. See the [upgrade notes](docs/deployment/operations/upgrade-notes.md#errors-of-mcp-resource-requests).
- **An unset or blank `${NAME}` in `registry.yaml` refuses the start** with `config.invalid` naming the line and the variable, where 0.7.0 substituted the empty string. Write `${NAME:-default}` or `${NAME:-}` for a variable that may be absent. `$${` writes a literal `${`, so a `$${NAME}` already in a file changes meaning. This is a backward-incompatible change. See the [upgrade notes](docs/deployment/operations/upgrade-notes.md#name-references-in-registryyaml-backward-incompatible).
- **An identity provider value the registry does not recognize refuses startup**: a `PODIUM_IDENTITY_PROVIDER` or `identity_provider.type` other than `oidc-jwt`, `trusted-headers`, `injected-session-token`, `external`, or `none` refuses startup with `config.identity_provider_unverified`, where earlier releases started and verified no caller. The new `external` value declares that authentication in front of the registry decides access, and a non-loopback bind under it refuses startup with `config.public_bind_refused` unless `PODIUM_ALLOW_PUBLIC_BIND` is set. Replace a free-form label such as `oidc` with `external`. This is a backward-incompatible change. See the [upgrade notes](docs/deployment/operations/upgrade-notes.md#identity-provider-values-the-registry-does-not-recognize).
- **A registry restarted without its identity provider refuses to start**: after a start under `oidc-jwt`, `trusted-headers`, or `injected-session-token`, a start with no identity provider, with `external`, or in public mode exits with `config.identity_provider_removed` and writes nothing. Set `PODIUM_ALLOW_IDENTITY_PROVIDER_REMOVAL=true` or pass `--allow-identity-provider-removal` for the one start that drops the provider on purpose. This is a backward-incompatible change. See the [upgrade notes](docs/deployment/operations/upgrade-notes.md#start-without-the-identity-provider-a-registry-ran-with).
- **Request body limit**: the registry refuses a request body over `PODIUM_REQUEST_MAX_BODY_BYTES` (default 4 MiB), other than a SCIM body, with the new code `413 registry.request_too_large`. This includes `POST /v1/usage` and inbound webhook deliveries, which 0.7.0 cut at 1 MiB. Raise it where clients or Git hosts send larger bodies. This is a backward-incompatible change. See the [upgrade notes](docs/deployment/operations/upgrade-notes.md#request-body-limit-and-canonical-id-length).
- **Canonical IDs are at most 1024 characters**: ingest refuses a longer ID, counted in Unicode code points, with `ingest.invalid_artifact` and the constraint `id_length`, and `podium lint`, a filesystem-source `podium sync`, and a bulk load refuse it too. This is a backward-incompatible change. See [ingest.invalid_artifact causes](docs/reference/error-codes.md#ingestinvalid_artifact-causes).
- **Layer ID rule**: a layer ID is 1 to 64 lowercase ASCII letters, digits, `-`, `_`, or `.`, starting and ending with a letter or a digit, and `overlay` is reserved. A registration that breaks the rule is refused with `400 registry.invalid_argument`, and a `registry.yaml` layer that breaks it refuses the start with `config.invalid`, as does a `--layer-path` directory whose name derives no valid or distinct ID. A stored layer with an invalid ID serves nothing and is marked `invalid_id: true`. This is a backward-incompatible change. See the [upgrade notes](docs/deployment/operations/upgrade-notes.md#layer-id-rule).
- **Readiness during an object-store outage**: `/readyz` answers `200` with `mode: degraded` and `object_store` in the `degraded` list, where it answered `503`, and answers `503` only when the metadata store cannot be read. Its probes run under a 2-second deadline, so a load balancer's health-check timeout must exceed 2 seconds. See the [upgrade notes](docs/deployment/operations/upgrade-notes.md#readiness-during-an-object-store-outage).
- **One store retention sweep per interval across replicas, and one outbox lag event per backlog**: replicas that share a store claim the retention sweep in it, so each `layer.purge_deferred` and `vector.outbox_lagging` is recorded once. The store names the claiming replica by the new `PODIUM_REPLICA_NAME`, or by its host name. See [Background passes across replicas](docs/deployment/operations/upgrade-notes.md#background-passes-across-replicas).
- **The registry-managed signer and verifier accept only `sha256:` and `sha384:` values** of 64 and 96 lowercase hexadecimal digits. In 0.7.0 the verifiers discarded the tag, so a signature over a `sha256:` value also verified for an `md5:` value with the same digits; other values now fail with `materialize.signature_invalid`. Pass `podium sign --content-hash` and `podium verify --content-hash` a lowercase value. This is a backward-incompatible change. See the [upgrade notes](docs/deployment/operations/upgrade-notes.md#sha-384-digests-in-delivery-record-version-3).
- **Sigstore keyless signatures are Sigstore bundles verified by `sigstore-go`**: `podium sign --provider sigstore-keyless` prints a version 0.3 Sigstore bundle that `cosign` reads, and `podium verify` refuses a 0.7.0 keyless envelope with `materialize.signature_invalid`, so sign each kept content hash again. Stored rows and delivery signatures are unaffected. This is a backward-incompatible change. See the [upgrade notes](docs/deployment/operations/upgrade-notes.md#sigstore-keyless-signatures-as-sigstore-bundles).
- **Bounded Git fetches**: every `git` layer clone runs under `PODIUM_GIT_FETCH_TIMEOUT` (`git_fetch_timeout`, default `10m`) and fails past it with `ingest.source_unreachable`, so raise it for a layer whose clone takes longer. The clone fetches the tracked ref at a depth of `PODIUM_GIT_FETCH_DEPTH` (`git_fetch_depth`, default `16`), and a remote that cannot serve the history the force-push check needs, such as a shallow mirror, fails with `ingest.source_unreachable`, where 0.7.0 could report a false force push. The `LayerSourceProvider` SPI gains an optional lineage query. This is a backward-incompatible change. See the upgrade notes on the [snapshot deadline](docs/deployment/operations/upgrade-notes.md#git-snapshot-deadline) and [bounded fetch](docs/deployment/operations/upgrade-notes.md#bounded-git-fetch).
- **The visibility of a `--layer-path` layer under `warn` and `require` follows the direction of a change**: a `.layer-config` that admits fewer callers applies at once, and one that admits more applies only after an ingest accepts a signed state that holds it, which `visibility_pending` reports. See [Visibility of a `--layer-path` layer](docs/signing-and-attestation/registry/ingest.md#visibility-of-a---layer-path-layer).
- **Artifacts that write one output**: when IDs under one consumer trust policy rule, or under rules none of which is `require`, write one file, skill directory, or named entry, the ID that sorts last wins with a `materialize.output_conflict` warning. In 0.7.0 two `mcp-server` artifacts with one entry name merged into one entry and wrote a `.codex/config.toml` that did not parse. A marketplace render fails on such a contest, so rename one artifact or give the `mcp-server` a distinct `name`. This is a backward-incompatible change. See the [upgrade notes](docs/deployment/operations/upgrade-notes.md#artifacts-that-write-one-output).
- **The MCP server no longer lists or loads `mcp-server` artifacts**, because a host fixes its MCP server list at startup. For a request whose `X-Podium-Client` name is `mcp`, the registry leaves them out of search and `load_domain` and answers a load of one as a missing ID. Deliver `mcp-server` artifacts with `podium sync` or an SDK. This is a backward-incompatible change. See the [upgrade notes](docs/deployment/operations/upgrade-notes.md#mcp-server-artifacts-through-the-mcp-server).
- **A workspace `.podium` that is a symbolic link fails**: `podium sync`, `podium init`, `podium profile edit`, and the MCP server's `load_artifact` refuse a `.podium` that is a symbolic link or not a directory, where earlier releases wrote through the link. Replace the link with a directory. This is a backward-incompatible change. See the [upgrade notes](docs/deployment/operations/upgrade-notes.md#workspace-podium-that-is-a-symbolic-link).
- **`podium sync` exits 2 for a `sync.yaml` that cannot be read or does not parse**, with `config.attestation_policy_unavailable`, where it exited 1. `podium sync override` over an unreadable `sync.lock` records its toggles in a new lock. This is a backward-incompatible change.
- **A skill with no `SKILL.md` is refused on its own** with `ingest.invalid_artifact` and the constraint `manifest_unparseable`, where it failed the whole layer. See the [upgrade notes](docs/deployment/operations/upgrade-notes.md#skills-whose-skillmd-is-missing-or-does-not-parse).
- **An unreadable file of a package whose manifest does not parse fails the layer**, because the package digest covers every file. This is a backward-incompatible change. See the [upgrade notes](docs/deployment/operations/upgrade-notes.md#files-of-an-unparseable-package-that-cannot-be-read).
- **An `ARTIFACT.md` below a dot-prefixed directory of a package belongs to that package**, so the package's content hash changes at its next ingest, and a package that declares its version is refused with `ingest.immutable_violation` at the version 0.7.0 stored. Publish such a package at a new version. This is a backward-incompatible change. See the [upgrade notes](docs/deployment/operations/upgrade-notes.md#artifactmd-below-a-dot-prefixed-directory-of-a-package).
- **A filesystem layer whose path is a symbolic link is walked as the directory it names** by a filesystem-source `podium sync`, `podium lint`, and the `podium-mcp` workspace overlay. See the [upgrade notes](docs/deployment/operations/upgrade-notes.md#filesystem-layer-paths-that-are-symbolic-links).
- **Stored-row admission no longer resolves a skill from its `ARTIFACT.md` alone**: a stored skill row whose `SKILL.md` does not parse is served with its stored sensitivity, deprecation flag, and replacement.
- **Searches in the web UI count their search hits once**: a `search_artifacts` request whose `X-Podium-Client` header carries `purpose=preview` counts no search hit, and the web UI sends it while the reader types. See [Built-in usage report](docs/managing/usage.md#built-in-usage-report).
- **Copy controls of the web UI return to rest** two seconds after reporting "Copied", and each press is announced to assistive technology.
- **A freeze window is checked once, when an ingest starts**, so a window that opens during a long Git fetch no longer refuses the cycle. See [Freeze windows and break-glass](docs/managing/lifecycle.md#freeze-windows-and-break-glass).
- **A load reads the rows of one ID**, so a load on a SQLite store with 200 layers and 50,000 versions takes 1.4 ms in place of 170 ms.
- **Command output and documentation pages name no specification sections**. A script that matched a section number in a message must match other text.
- **The TypeScript SDK requires Node.js 22.22.2 or later in the 22 line, 24.15.0 or later in the 24 line, or 26 or later**, where 0.7.0 named Node.js 20 or later, because its pinned `@sigstore` peer dependencies declare those releases. This is a backward-incompatible change. See the [upgrade notes](docs/deployment/operations/upgrade-notes.md#nodejs-releases-of-the-typescript-sdk).
- **`make build` reports a Semantic Versioning version**: the default `VERSION` is the `git describe` output without its leading `v`, with the commit count and hash as build metadata, such as `0.8.0+3.gabc1234`, so a source build after a tag passes the client version floor and a `min_server_version` pin as the tag does.
- **Building from source requires Go 1.27.4**, because the module depends on `sigstore-go` 1.4.1. Release binaries and the container image are unaffected. This is a backward-incompatible change.
- **The vector backend SPI carries layers**: in a custom `RegistrySearchProvider` plugin, writes take the row's layer, queries take a `vector.Filter` applied before the nearest rows are selected, matches report their layer, and the new `DeleteLayer` removes a layer's rows. Rebuild such a plugin against 0.8.0. This is a backward-incompatible change. See [Builds and plugins](docs/deployment/operations/upgrade-notes.md#builds-and-plugins).

### Fixed

- **`min_server_version` against a release binary**: a `min_server_version` pin in `sync.yaml` made a release-built `podium sync` and `podium-mcp` fail with `config.invalid_min_version`, because the check could not read the leading `v` of the binary's tag version, such as `v0.7.0`. The check now reads the version without one leading `v`.
- **A start the configuration refuses writes nothing**: a refused start now stops before it binds the listener, writes files, creates the store, generates the signing key, or ingests. See [Order of startup refusals](docs/reference/configuration.md#order-of-startup-refusals).
- **An environment variable beats `registry.yaml` whatever its value**, including an empty `PODIUM_EMBEDDING_PROVIDER` or `PODIUM_VECTOR_BACKEND` and a value of `0`. A security or default-endpoint setting of white space alone, and an integer or duration that does not parse or lies outside its range, refuse the start with `config.invalid`. This is a backward-incompatible change. See the [upgrade notes](docs/deployment/operations/upgrade-notes.md#environment-values-over-registryyaml).
- **`podium config show --server` reports where each value came from and lists the usage settings**: the source column names the environment variable, `registry.yaml:<key>`, or `default`, and the output lists `usage.flush_interval`, `usage.retention_days`, and `usage.max_client_keys`. See the [upgrade notes](docs/deployment/operations/upgrade-notes.md#sources-in-podium-config-show---server).
- **The identity provider and public mode refusals name the setting that holds the value**, the variable or the `registry.yaml` key.
- **The daily audit-volume cap holds across replicas and restarts**: the metadata store holds the count, which includes every audit event a request emits, where each 0.7.0 replica counted meta-tool reads in memory. `PODIUM_AUDIT_VOLUME_FLUSH_INTERVAL` (default `10s`) sets how often a replica adds its events. Review each tenant's cap against its write activity. See the [upgrade notes](docs/deployment/operations/upgrade-notes.md#audit-volume-count-shared-across-replicas).
- **A stopping registry waits for its background store writers** within `PODIUM_SHUTDOWN_TIMEOUT`, where they ran on after the stores closed.
- **A superseded ingest cycle no longer sends `layer.ingested`**.
- **Registries that start together on a new Postgres store** no longer fail with a duplicate-key error.
- **SQLite writes wait for another writer instead of failing with `database is locked`**, in the SQLite store and the sqlite-vec backend.
- **A `git` layer `root` with a trailing slash ingests**, where it failed with `ingest.source_unreachable`. Review the visibility of such a layer, which serves its artifacts for the first time. See [Git source options](docs/deployment/content/layer-sources.md#git-source-options).
- **An `ssh` ingest closes its SSH agent connection**.
- **A strict `git` layer moved to another ref ingests it**, where `force_push_policy: strict` refused the new ref with `ingest.history_rewritten`. See the [upgrade notes](docs/deployment/operations/upgrade-notes.md#source-changes-of-a-git-layer).
- **A registry start keeps the ingest record of a declared layer**, so force-push detection keeps its last ingested commit.
- **A layer write no longer replaces a write that landed after its read**: each write applies to the revision it read, and one that loses five times gets `503 registry.unavailable`.
- **Writes that the next start would undo on a layer declared in `registry.yaml` are refused**: an update, reorder, or unregister of a declared layer gets `400 registry.invalid_argument`, where it succeeded until the next start. Move such automation to `registry.yaml`. This is a backward-incompatible change. See [Writes on declared layers](docs/deployment/operations/upgrade-notes.md#writes-on-declared-layers).
- **An update or a reorder no longer registers an unregistered layer again**; it gets `404 registry.not_found`. See [Writes on an unregistered layer](docs/deployment/operations/upgrade-notes.md#writes-on-an-unregistered-layer).
- **An ingest that an unregister overtakes no longer leaves its artifacts served** to the next holder of the layer ID.
- **`DOMAIN.md` content is removed with its layer and its file**. See [`DOMAIN.md` records of unregistered layers](docs/deployment/operations/upgrade-notes.md#domainmd-records-of-unregistered-layers).
- **The purge of deprecated versions deletes their vectors**, and defers a tenant whose deletion fails with a `layer.purge_deferred` event.
- **A full re-embed with a failure keeps the previous model's vectors** on pgvector and sqlite-vec.
- **Small resources held in object storage are served from the admitted bytes**, where a changed object could fail the load with `materialize.content_hash_mismatch`.
- **Large resources of an admin diagnostic load**: the `/objects/` links of a load with `as_admin` carry `as_admin=1`, which the object route serves to an admin and refuses to others with `403 auth.forbidden`.
- **A content pin in uppercase resolves**.
- **`load_domain` folding, existence, and domains of imports alone**: a folded subdomain surfaces only artifacts whose home lies under it, an empty notable list no longer answers `domain.not_found`, and subdomains of imported artifacts stay on the map.
- **Bitbucket webhook deliveries verify**: a `bitbucket` layer reads the `sha256=<hex>` form of `X-Hub-Signature` that Bitbucket sends, where 0.7.0 compared the header with a bare hex digest and refused every Bitbucket delivery. A sender that signed with a bare hex digest must now send `sha256=<hex>` in `X-Hub-Signature`, and a `bitbucket` layer no longer reads `X-Hub-Signature-256`. This is a backward-incompatible change. See [Webhooks](docs/deployment/content/layer-sources.md#webhooks).
- **The registry bounds the `latest` versions it records per session** to `PODIUM_SESSION_PIN_LIMIT` per tenant (default 100000) and drops one unused for `PODIUM_SESSION_PIN_IDLE_TIMEOUT` (default 24 hours). `search_artifacts`, `load_artifact`, and the bulk load refuse a `session_id` longer than 256 bytes with `registry.invalid_argument`. This is a backward-incompatible change. See [Session pins](docs/reference/configuration.md#session-pins).
- **Responses no longer carry the text of a dependency error**: such a failure gets a fixed message and a new `trace_id` member, under which the registry log records the error. Search the log by `trace_id`. See the [upgrade notes](docs/deployment/operations/upgrade-notes.md#messages-of-failures-inside-the-registry).
- **A session's `latest` pin belongs to one tenant and one caller**. See the [upgrade notes](docs/deployment/operations/upgrade-notes.md#session-pins-per-tenant-and-caller).
- **An anonymous caller sees public layers only, whatever a layer's `users` and `groups` hold**, where an empty entry admitted every anonymous caller.
- **A `users` or `groups` entry holding a line feed no longer widens a layer**: an empty entry, or an entry or `owner` holding a control character, is refused with `400 registry.invalid_argument`, and refuses startup with `config.invalid` in `registry.yaml` or a `.layer-config`. This is a backward-incompatible change. See the [upgrade notes](docs/deployment/operations/upgrade-notes.md#visibility-entries-that-are-empty-or-hold-a-control-character).
- **The SCIM receiver refuses an empty `userName` or `displayName` on replacement** with HTTP 400 `invalidValue`.
- **Layer IDs in CLI requests and the registration form** are query-encoded and trimmed.
- **`podium layer register`, `update`, and `list` refuse a leftover argument** with exit status 2, where it dropped every flag after it.
- **`podium sync override` sends the caller credential** that `podium sync` sends.
- **`podium sync` labels the workspace overlay `overlay`**, where it used the directory's name.
- **Removing an inject block leaves the operator's bytes unchanged**, and the marker for `ops/db` no longer matches `ops/db-admin`.
- **Artifact IDs that would break a line are quoted in command output** as Go string literals, with `--json` output unchanged.
- **`podium login` prints the identity of a token whose `groups` claim is one string**, and escapes printed values that could write a terminal escape sequence.
- **`resources/read` returns the artifact file once, and reads the workspace overlay** for a read that names no layer.
- **A refused device-code sign-in fails a meta-tool call with `auth.token_expired`**, where `podium-mcp` reported `network.registry_unreachable` and could serve the cache.
- **`podium-mcp` compares a `latest` load only with that identity's earlier loads**, so one user's newer load no longer fails another user's with `materialize.stale_resolution`.
- **`podium-mcp` delivers a verified artifact its cache cannot store**, logging the cache error.
- **Successive `load_artifact` calls keep each other's shared-file contributions** until `podium sync` rewrites the file.
- **The SDKs and the Go consumers agree on more `sync.yaml` files**, refusing the same YAML constructs. `podium sync`, `podium verify`, and `podium-mcp` refuse a `sync.yaml` that begins with a second byte order mark, that holds content after the first document with no `---`, or that has a mapping key that is an alias or tagged `!!binary`, with `config.attestation_policy_unavailable`, where they read such a file apart or dropped part of it.
- **A Go duration whose terms sum beyond the range refuses**, where it wrapped to zero, so a `PODIUM_WEBHOOK_RETRY_BACKOFF` entry such as `9223372036854775808ns9223372036854775808ns` read as no delay and a later term counted from zero.
- **Web UI fixes**: the layer panel withholds the source controls of a layer on the Git file transport from everyone but a tenant admin, the Usage and Similarity pages follow each address the reader opens, the sidebar runs the full page height, checkboxes reach 3:1 contrast, focused table regions draw an outline, and a failed artifact read offers **Try again**.
- **The dry-run notes name every schema change of the store open**: the chart's `migration.mode=dry-run` NOTES and the `sign-stored-rows` reference state that the open adds every missing table, column, and index. See [Upgrading the chart from v0.4.0](docs/deployment/operations/upgrade-notes.md#upgrading-the-chart-from-v040).

### Removed

- **`PODIUM_WEBHOOK_STORE_PATH`**: the receiver file and the in-memory receiver store are gone. A start where the variable is set logs a warning that the file's receivers are not registered, and the [upgrade notes](docs/deployment/operations/upgrade-notes.md#outbound-webhook-receivers-in-the-metadata-store) give a loop that registers them again with their secrets.
- **`ingest.collision`**: an ingest stores another layer's ID as its own copy, as the entry on copies of one ID under Changed describes.
- **The `destination` argument of the MCP `load_artifact` tool**, and its aliases `materialize_root` and `path`: `PODIUM_MATERIALIZE_ROOT` names the destination, as the entry under Changed describes.

### Security

- **`podium verify <artifact>` checks that the served record reproduces its delivery hash**, refusing an altered record with `materialize.content_hash_mismatch`, and the `--signature` form also verifies the delivery signature. See [`podium verify`](docs/reference/cli.md#podium-verify).
- **Each tenant has its own SCIM directory, and each SCIM token acts on one tenant**, where any SCIM token changed every tenant's users and groups. On a multi-tenant registry each `PODIUM_SCIM_TOKENS` entry takes the form `<org>=<token>`, and one that binds no tenant fails startup with the new code `config.invalid_scim_tokens`. `podium admin scim import --org <org> [--merge] <file>` imports a `PODIUM_SCIM_STORE_PATH` file into a tenant. Users whose `userName` values differ only in case hold user creations with the new code `config.scim_name_fold_collision` until `podium admin scim users --org <org> --delete <id>` resolves them. This is a backward-incompatible change. See the [upgrade notes](docs/deployment/operations/upgrade-notes.md#scim-directories-per-tenant).
- **A deactivated SCIM user loses its group grants, and the SCIM receiver applies PATCH**: `PATCH /scim/v2/Users/{id}` and `PATCH /scim/v2/Groups/{id}` apply member, name, and `active` changes, where they got HTTP 405, and a SCIM body over `PODIUM_SCIM_MAX_BODY_BYTES` (default 1 MiB) gets 413. Reactivate each SCIM user that should keep its grants. See the [upgrade notes](docs/deployment/operations/upgrade-notes.md#scim-deactivation-and-patch).
- **SCIM ids are random, and a SCIM push cannot take over another user's group membership**: a `PUT` that takes another resource's `userName` or `displayName` gets HTTP 409 `uniqueness`, and `userName` comparisons ignore letter case. See the [upgrade notes](docs/deployment/operations/upgrade-notes.md#scim-resource-ids-and-name-uniqueness).
- **An email matches `users:` entries and SCIM members only when the identity provider verified it** with `email_verified: true`. `PODIUM_ACCEPT_UNVERIFIED_EMAIL` (`identity_provider.accept_unverified_email`, default `false`) restores the earlier matching, and Microsoft Entra ID callers are listed by object ID. This is a backward-incompatible change. See the [upgrade notes](docs/deployment/operations/upgrade-notes.md#email-matching-requires-email_verified).
- **A user-defined layer is visible to its registrant's subject only**. `PODIUM_DEFAULT_LAYER_VISIBILITY=users`, and any value other than `public`, `organization`, or `private`, refuses startup with `config.invalid`. This is a backward-incompatible change. See the [upgrade notes](docs/deployment/operations/upgrade-notes.md#users-entry-of-a-user-defined-layer-and-the-users-default-visibility).
- **A single-tenant registry can admit one organization only**: `PODIUM_EXPECTED_ORGANIZATION` (`identity_provider.expected_organization`, unset by default) names it, and a caller from another organization is anonymous. A multi-tenant registry with the setting refuses to start with `config.invalid`. See [Organization visibility](docs/deployment/content/access-control.md#organization-visibility).
- **Strict group mapping**: `PODIUM_IDP_GROUP_MAPPING_STRICT=true` (default `false`) drops every group claim value that `PODIUM_IDP_GROUP_MAPPING` does not map. An invalid value, or `true` without a mapping table, refuses startup with `config.invalid_idp_group_mapping`. See the [upgrade notes](docs/deployment/operations/upgrade-notes.md#strict-group-mapping).
- **A cached JWKS stops verifying tokens after a bounded grace**: after a failed refresh, the registry keeps the key set for `jwks_cache_ttl_seconds` plus `jwks_stale_grace_seconds` (`PODIUM_OAUTH_JWKS_STALE_GRACE_SECONDS`, default 300), and then treats token-bearing requests as anonymous until a refresh succeeds. This is a backward-incompatible change. See [Issuer outages](docs/deployment/identity/oidc/index.md#issuer-outages).
- **Malformed and layer-qualified `podium:` scopes narrow and grant nothing**: any scope that begins with `podium:` turns narrowing on, and one that is malformed or carries `@layer:` grants nothing, where such scopes were dropped and the token kept its caller's whole view. Correct the scopes the identity provider issues. This is a backward-incompatible change. See the [upgrade notes](docs/deployment/operations/upgrade-notes.md#malformed-podium-scopes).
- **Layer write and webhook refusals disclose no hidden layer**: a write to a hidden layer gets `404 registry.not_found`, and every refused webhook delivery gets `401 ingest.webhook_invalid`. `github` layers and custom Git provider plugins accept only `X-Hub-Signature-256`, and a plugin that declares `webhook.ConstantWork` computes one HMAC-SHA256 per delivery. This is a backward-incompatible change. See the [upgrade notes](docs/deployment/operations/upgrade-notes.md#layer-write-and-webhook-refusals).
- **The metrics endpoint is protected and carries no sign of hidden content**: `podium_visibility_denied_total` and `visibility.denied` count every not-found load. The new `PODIUM_METRICS_TOKEN` requires a bearer token on `/metrics`, and the new `PODIUM_METRICS_ADDR` serves it on a separate listener; with neither, `/metrics` is served only on a loopback bind with no declared proxy. An invalid value, or a non-loopback `PODIUM_METRICS_ADDR` without a token, refuses startup with `config.invalid`. This is a backward-incompatible change. See the [upgrade notes](docs/deployment/operations/upgrade-notes.md#protected-metrics-endpoint).
- **The quota read reports tenant-wide storage to admins only**: other callers read the storage of the artifacts they can see, and the new `usage.scope` member says which. See the [upgrade notes](docs/deployment/operations/upgrade-notes.md#storage-usage-in-the-quota-read).
- **Registry responses are private to the caller's cache**: responses under `/v1/`, `/scim/v2/`, and `/objects/` carry `private, no-cache`, where `/objects/` sent `public`, and web UI sign-out sends `Clear-Site-Data: "cache"`. Remove CDN rules that override these headers. See the [upgrade notes](docs/deployment/operations/upgrade-notes.md#private-cache-headers-on-registry-responses).
- **Layers no longer interfere through a shared artifact ID**: a user-defined layer could make admin-defined layers reject an ID with `ingest.collision`, and an ingest answer could reveal another layer's content. Each layer now stores its own copy. See the [upgrade notes](docs/deployment/operations/upgrade-notes.md#copies-of-one-id-at-ingest).
- **`podium-mcp` keeps resolutions per registry and identity**, where another identity or registry sharing the cache directory could be served the first identity's resolution. 0.7.0 resolutions are cache misses. See the [upgrade notes](docs/deployment/operations/upgrade-notes.md#resolution-cache-of-podium-mcp-per-identity).
- **Vectors and domain embeddings of hidden layers no longer affect search**: every backend restricts a search to the caller's visible layers before it selects, a search reads at most `PODIUM_VECTOR_SEARCH_MAX_ROWS` vectors (default 1000), and `search_domains` ranks by visible embeddings. Run `podium admin reembed` after the upgrade. See the upgrade notes on [domain embeddings](docs/deployment/operations/upgrade-notes.md#domain-embeddings-per-layer) and [vector search](docs/deployment/operations/upgrade-notes.md#vector-search-restricted-to-visible-layers).
- **Purging an unregistered layer deletes its search vectors**, and defers a layer whose deletion fails, counting it in `podium_layer_purge_deferred_total`. See the [upgrade notes](docs/deployment/operations/upgrade-notes.md#layer-purge-deletes-the-layers-vectors).
- **A `DOMAIN.md` that does not parse hides its folder**, and ingest and `podium lint` warn with the new `lint.domain_unparseable` and `lint.domain_unknown_field`. See the [upgrade notes](docs/deployment/operations/upgrade-notes.md#domainmd-files-that-do-not-parse).
- **`sync.yaml` and `sync.lock` refuse YAML anchors and aliases**, which let a small committed file expand to hundreds of megabytes. `podium sync` and `podium verify` exit 2 with `config.attestation_policy_unavailable`, and `podium-mcp` refuses to start. This is a backward-incompatible change. See the [upgrade notes](docs/deployment/operations/upgrade-notes.md#yaml-anchors-and-aliases-in-syncyaml).
- **YAML that makes the decoder panic, or aliases one large value, no longer stops or stalls a reader**: such a document is refused as one that does not parse.
- **A `MaterializationHook` always receives the artifact's manifest**: frontmatter that does not decode as YAML data, such as a duplicate key, is refused with `ingest.invalid_artifact` and the constraint `manifest_unparseable`, and the MCP server fails such a load with `materialize.hook_failed`. See the [upgrade notes](docs/deployment/operations/upgrade-notes.md#frontmatter-that-does-not-decode-as-yaml-data).
- **Names that a filesystem resolves to `.git` or `.podium` are refused** on every platform: such an ID fails the walk of its layer, such a resource fails ingest with `lint.resource_path_reserved`, and `podium import` and the SDK `materialize()` refuse them. See the [upgrade notes](docs/deployment/operations/upgrade-notes.md#names-that-a-filesystem-resolves-to-git-or-podium).
- **The `podium sync` stale-file cleanup deletes only files that hold the bytes sync wrote, inside the target**, using a `file_hash` in each lock entry. A 0.7.0 lock has no `file_hash`, so the first sync names its out-of-scope files for deletion by hand, and a marketplace render that would remove one fails until the file is removed from the repository. This is a backward-incompatible change. See the [upgrade notes](docs/deployment/operations/upgrade-notes.md#file-hashes-in-the-sync-lock).
- **Committed symbolic links cannot redirect writes or leak files**: a write that a link carries outside the target, into `.git`, or into the sync state fails before anything is written. A config-merge or inject target that links to a file inside the target, such as `GEMINI.md` linked to `AGENTS.md`, is updated through the link, and the link stays, where 0.7.0 replaced the link with a regular file.
- **Harness configuration files encode the strings that manifests supply**, so a manifest value can no longer add keys to a harness file. A declared `mcp-server` `name` is 1 to 64 ASCII letters, digits, `_`, or `-`; ingest refuses another with `ingest.invalid_artifact` and the constraint `mcp_server_name`, and a sync refuses a stored one with `materialize.untranslatable`. See the [upgrade notes](docs/deployment/operations/upgrade-notes.md#mcp-server-names-and-encoded-harness-configuration).
- **A canonical ID holding a control character is refused** at ingest with `ingest.invalid_artifact` and the constraint `id_control_character`, and by a sync with `materialize.untranslatable`.
- **Inject blocks and trust regions cannot be closed from inside, and an `mcp-server` cannot merge into the operator's entry**: an `mcp-server` whose `name` equals a server the operator configured is refused with `materialize.untranslatable` and the constraint `operator_entry`, so rename the artifact or the operator's entry. This is a backward-incompatible change.

### Documentation

- **The 0.8.0 upgrade notes open with a checklist**: the [upgrade checklist](docs/deployment/operations/upgrade-notes.md#upgrade-checklist) lists each change that needs an action and marks the items that refuse a start or break a client "Required". The chart upgrade from v0.4.0 runs the per-layer key migration after `sign-stored-rows`, and the rollback procedure saves and registers webhook receivers again.
- **Signing and attestation has its own documentation section**, `docs/signing-and-attestation/`, with concepts, a tutorial, pages for authors, operators, and consumers, and a troubleshooting page. The keyless signing recipe names cosign 3.1.0 and sigstore-python 4.6.0 as the first releases that sign against a Rekor v2 log.
- **The landing page, the README, and the getting-started pages describe tamper protection and access control as separate features**.
- **The documentation and the specification name the Cursor harness Grok Build (formerly Cursor)**, because Cursor became the Grok Build desktop app on 30 November 2026. The `cursor` harness targets the desktop app and the legacy `cursor-agent` CLI, and the Grok Build Terminal UI (`grok`) reads `.grok/` paths that the harness does not write. The `cursor` harness ID and the `.cursor/` and `.cursor-plugin/` paths are unchanged.
- **The product comparison in the specification and on the Why Podium page is current as of December 2026**.
- **Operations pages for several replicas** state that rate limits apply per replica, the JWKS grace during an IdP outage, which processes reach a loopback `/metrics`, and that an Argo CD sync without pruning keeps a PodDisruptionBudget the chart stops rendering.

## [0.7.0] - 2026-11-19

### Added

- **Built-in usage report**: the registry counts loads, syncs (loads whose request carries `purpose=sync`, which `podium sync` sends), and search hits (appearances in the first 10 results of a search with a query) per UTC day, layer, artifact, client, and harness, in a `usage_daily` table that SQL can query directly. `GET /v1/usage`, `POST /v1/usage`, and `podium usage` report totals for the catalog, each layer, and each artifact over the caller's effective view, with `by_client` and `by_harness` breakdowns, layer, artifact, type, and ID filters, a sort, an optional day, week, or month series, and a paged artifact list. A hidden layer or artifact reads as one that does not exist. A client or harness the request does not provide counts under `unknown`. Each replica adds its buffered counts every `PODIUM_USAGE_FLUSH_INTERVAL` (`1m`) and at a graceful shutdown, a daily pass drops days older than `PODIUM_USAGE_RETENTION_DAYS` (`365`), and a tenant records at most `PODIUM_USAGE_MAX_CLIENT_KEYS` (`32`) distinct clients and as many harnesses per day, counting further values under `other`. `artifacts.searched` audit records carry `context.results`. `docs/managing/usage.md` describes the report.
- **The web UI shows usage and overlap**: a Usage page states each window's on-demand loads and preloads (the report's syncs) with daily series, the split by client and by harness, each layer's share, and an artifact table that filters, sorts, and scrolls. The By layer list and the artifact table also state search hits. Search results, the domain browser, and the artifact viewer's rail show each artifact's last 30 days, and a failed usage read leaves those figures out without an error. A Similarity page, a Similarity tab in the artifact viewer, and a rail section show the catalog overlap report, with a threshold control when the semantic check is on.
- **Audit records name the client**: the MCP server, `podium sync`, the `podium` CLI, and the SDKs send an `X-Podium-Client` header naming themselves `mcp`, `cli`, and `sdk`, and `podium sync` adds `purpose=sync`. The web UI names itself `web`. An SDK program can report its own name and harness with the `client_name` (`clientName`) and `harness` options, and any other caller may send its own name. Every audit destination records the normalized value as `caller.client`. The value is self-reported and never used for authentication, authorization, visibility, quotas, sampling, or tenant selection. Existing audit logs verify unchanged.
- **Audit destination lists**: `PODIUM_AUDIT_LOG_PATH` and `PODIUM_AUDIT_SINK` each take a comma-separated list of destinations, and each process chains every event once and writes it to every destination. A list can name a file, `stdout` (registry only), an `http(s)` receiver, and an `otlp+http(s)` OTLP/HTTP logs endpoint, and it names each destination once, comparing URLs with the scheme and host lowercased, a default port removed, and an empty path read as `/`. `PODIUM_AUDIT_HEADERS_FILE`, `PODIUM_AUDIT_TLS_CA_FILE`, `PODIUM_AUDIT_TLS_CERT_FILE`, and `PODIUM_AUDIT_TLS_KEY_FILE` supply headers and TLS material from files, and `PODIUM_AUDIT_QUEUE_MAX_BYTES` (64 MiB) bounds each destination's queue. Every record carries `schema_version: 1`, the v1 JSON Schema is published at `pkg/audit/schema/audit-event.v1.schema.json`, and the registry and `podium-mcp` export `podium_audit_queue_depth` and `podium_audit_dropped_total`. The Helm chart gains `audit.transportSecret`. `docs/reference/audit-events.md` documents delivery, loss accounting, receiver checks, and the OTLP and ECS mappings.
- **Catalog lint for overlap and duplication**:
  - `podium lint` runs the catalog advisories over every layer it walks, and ingest runs them over the ingested layer as non-blocking advisories. `lint.colliding_descriptions` now uses word-set similarity (Jaccard 0.7 or higher), and the new `lint.near_duplicate_content` warning reports prose bodies and prose resources of different artifacts that are at least 80% similar.
  - The new `lint.semantic_overlap` warning compares embedding projections through the search index, and the registry stores the results in the new `semantic_overlap_records` and `semantic_overlap_computations` tables. It is off by default; `PODIUM_LINT_SEMANTIC_OVERLAP=on` turns it on, `PODIUM_LINT_SEMANTIC_SIMILARITY` sets the threshold (its default depends on the embedding model), `PODIUM_LINT_SEMANTIC_NEIGHBORS` (`10`) bounds the stored peers, and `PODIUM_LINT_SEMANTIC_REFRESH_INTERVAL` (`24h`) sets the sweep. A managed index must use the cosine metric. A registry started with the check on and no embedding source refuses to start with `config.invalid`.
  - `GET /v1/overlap` and `podium overlap` report the advisories across every layer the caller can see. `POST /v1/admin/overlap/rebuild` and `podium admin rebuild-overlap` recompute the semantic records, and answer `404 registry.overlap_rebuild_unavailable` when the check is off.
  - `podium lint --fail-on error|warning` sets the failing severity, `podium lint --json` writes one `{registry, diagnostics, rejected, counts}` object, and the `PODIUM_LINT_*` variables listed in `docs/reference/configuration.md` set the size and similarity thresholds.
- **`podium sync` checks the harness listing budget**: a `listing_budgets:` map in `sync.yaml`, keyed by adapter, sets `max_chars` (`8000`), `entry_overhead_chars` (`5`), `max_entry_chars` (`1536` for `claude-code`), `types` (`[skill]`), and `check` (`off`, `warning` by default, or `error`). Sync reports each excess on standard error and in the `--json` `listing` member, and `check: error` fails the run after the target is written. The check never changes what sync writes.
- **`podium sync` keeps the previous output of an artifact whose manifest stops parsing**: `--on-unparseable keep|remove`, `PODIUM_SYNC_ON_UNPARSEABLE`, or `defaults.on_unparseable` select the behavior, and `keep` is the default. Lock entries now record the artifact's `type`, and an entry written before this release fails any non-empty type filter.
- **Skills carry an `invocation` field**: `invocation: user` makes a skill user-invoked, and each adapter and marketplace emitter writes the harness's user-only control: `disable-model-invocation: true` for claude-code, cursor, and pi, `agents/openai.yaml` with `allow_implicit_invocation: false` for codex, and a command file for opencode and gemini. The Hermes tap omits such a skill. `podium artifact scaffold --type skill --invocation user` writes it.
- **Claude Code's `when_to_use`**: a top-level `when_to_use` in `SKILL.md` resolves the skill's `when_to_use` (below `ARTIFACT.md`, above `metadata`) and lints as a warning. The `claude-code` adapter and the Claude marketplace emitter write the resolved `when_to_use` at the top level of the materialized `SKILL.md`.

### Changed

- **A `git` layer's credential is held apart from its URL**. This is a backward-incompatible change.
  - Registration and update take `repo_username` and a write-only `repo_token`, which no response returns. `podium layer register` and `update` take `--repo-username`, `--repo-token-file`, and `--clear-repo-credential`, and the web UI's dialogs take Username and Token fields. The layer object reports `repo_credential`, whether a credential is stored. A registration whose `http` or `https` `repo` carries URL userinfo is refused with `400 registry.invalid_argument` and `details.constraint: "url_credential"`. `force_repo_overwrite`, `--force-repo-overwrite`, and the `redacted_repo` refusal are removed.
  - A `registry.yaml` layer takes its credential in `source.git.username` and `source.git.token` (`${ENV_VAR}`). One that keeps it in the userinfo of `source.git.repo` still starts, with a notice. A declared credential is re-applied at every start.
  - The SQL stores write the userinfo to `layer_configs.repo_userinfo`, and each start rewrites earlier rows into that form. **The lowest version that runs against a database 0.7.0 has written to is 0.6.0.** Roll back to 0.6.0 and no further, upgrade from 0.5.2 or earlier by stopping every replica first or through 0.6.0, and make credential changes only after the last 0.6.0 replica stops. The 0.7.0 section of `docs/deployment/operations/upgrade-notes.md` gives the mixed-version rules, the re-registration of an `ssh://` layer, and the rollback steps for declared credentials.
- **Public mode requires the operator token for administrative writes**: a registry in public mode admits every layer write (`register`, `unregister`, `update`, `restore`, `reorder`, and `reingest`), `POST /v1/admin/erase`, `POST /v1/admin/reembed`, and `POST /v1/admin/overlap/rebuild` only when the request carries `PODIUM_OPERATOR_TOKEN` in `X-Podium-Operator-Token`, and refuses them with `403 auth.forbidden` otherwise. In public mode, a token shorter than 32 characters, or one that contains whitespace or a control character, refuses startup with `config.invalid`; a registry outside public mode does not validate the token. The CLI sends the variable when it is set, the web UI offers no layer controls in public mode, and a webhook reingest of a layer that reads a host path is refused there. The registry requests of `podium admin`, `podium layer`, `podium quota`, `podium usage`, `podium overlap`, `podium impact`, `podium domain analyze`, `podium sign`, and `podium verify` fail on a redirect to another host, to another port, or from `https` to `http`, and follow an upgrade from `http` on port 80 to `https` on port 443 of the same host. Previously any anonymous caller could perform these operations.
- **A registry with no identity provider refuses a non-loopback bind** at startup with `config.public_bind_refused` unless `--allow-public-bind` or `PODIUM_ALLOW_PUBLIC_BIND` is set. The Docker Compose evaluation stack sets the variable. `PODIUM_IDENTITY_PROVIDER=none` is treated as unset by this refusal and by every other check for an identity provider, so a `none` registry now admits every caller on the admin arm, defaults a new layer to public, and reports no identity provider in the web UI session posture, as an unset one does, where it refused every administrative write.
- **A skill's `SKILL.md` `metadata` carries its Podium fields**: `metadata` can carry `when_to_use`, `tags`, `sensitivity`, `search_visibility`, `deprecated`, `replaced_by`, and `release_notes`, and ingest, search, the public-mode sensitivity floor, load, and the workspace overlays read them. An `ARTIFACT.md` value wins, and a differing `metadata` value fails lint with `lint.skill_artifact_field_mismatch`. `podium artifact scaffold --type skill` writes `--tags`, `--sensitivity`, and `--when-to-use` under `metadata`. A stored skill row whose `metadata` already held one of these keys changes its served sensitivity, deprecation, and `delivery_hash` at its first load, while search keeps its stored columns until the skill is published at a new version. Publish each affected skill at a new version, and prune each `podium-mcp` content cache after the upgrade, as the upgrade notes describe. This is a backward-incompatible change.
- **Published Agent Skills parse, and lint refuses fewer of them**:
  - An artifact whose manifest does not parse is refused on its own with `ingest.invalid_artifact` and `details.constraint: "manifest_unparseable"`, and the rest of the layer ingests. `podium lint` and a filesystem-source `podium sync` report it, process the other artifacts, and exit 1.
  - Nested values under `SKILL.md` `metadata` no longer make a skill unparseable; Podium keeps their bytes and warns with `lint.skill_metadata_nonstring`. The standard `allowed-tools` string is accepted.
  - A top-level `SKILL.md` `version` and a relative link that leaves the package are warnings, and `lint.skill_version_assigned` is info.
  - Prose-reference lint skips links in code, anchor-only links, root-relative links, and non-http schemes, and resolves directory links and links with fragments. A skill that links its own files through a harness path variable, as in `${CLAUDE_SKILL_DIR}/jobs/scan.md`, still fails lint with `lint.prose_reference` errors, and ingest refuses it with `ingest.lint_failed`.
- **Audit delivery changes with the destination lists**. This is a backward-incompatible change.
  - An `http(s)` destination receives NDJSON batches with retry and backoff instead of one unretried `POST` per event. A receiver splits the body on newlines and deduplicates on `hash`.
  - A comma in an audit value separates destinations.
  - A file destination that cannot be opened for appending, and an audit URL that does not parse or names no host, refuse startup.
  - Every retention rewrite closes with `audit.retention_enforced`.
  - `podium-mcp` flushes its local audit stream for up to 5 seconds on SIGINT and SIGTERM.
  - The Helm chart's `config.auditLogPath` defaults to `stdout` and overrides a `PODIUM_AUDIT_LOG_PATH` set in the `existingSecret`. Move such a value to `config.auditLogPath` on upgrade.
- **The MCP server's local audit events no longer carry `context.source`**. Filter on `caller.client.name`, which is `mcp`. This is a backward-incompatible change.
- **Deleting an artifact's folder removes the artifact**: a completed ingest soft-deletes an artifact whose package the source no longer contains, where 0.6.0 kept serving it. Restoring the folder into the same layer within `PODIUM_LAYER_RECOVERY_DAYS` restores it, a skill with no declared version included, and a removed version moved into another layer is refused with `ingest.immutable_violation` until the purge. Restoring an unregistered layer serves again what the unregister removed and keeps an artifact an earlier ingest removed out of service. `podium layer reingest` prints `removed: <id>`, also when the registry refuses the rest of the cycle, and `layer.ingested` carries a `removed` count. The ingests of one layer run one at a time in a registry process, and each claims the layer in the new `layer_configs.ingest_claim` column before it reads the source, so a later ingest on any replica supersedes an earlier one, which then stores and removes nothing more and records no `last_ingested_ref`. An ingest records only `last_ingested_ref` and `last_ingested_at`, so a layer update made during it stands. An ingest a freeze window refuses claims nothing, an ingest that fails after claiming and before its first write hands the claim back, the reingest response carries `superseded`, and `podium layer reingest` prints a `superseded:` line for a superseded ingest.
- **A `latest` load warns when the newest version is deprecated**: the response carries a `deprecation_warning` naming the deprecated version and its replacement, and a `HEAD` revalidation carries it in `X-Podium-Deprecation-Warning` and is answered in full rather than `304`. `podium-mcp` passes the warning to the agent, the Python SDK exposes it, and `podium artifact show` prints it.
- **Search ranks by stored usage**: `search_artifacts` and the `load_domain` notable order rank by the loads of the last 30 days under the serving layer, read from the metadata store. A load raises its artifact's rank on the replica that served it at once, including across the flush that stores it, and on another replica at that replica's first read of the stored counts after the flush, so replicas converge on one order. The order survives a restart, and syncs and search hits no longer count.
- **`podium lint` output and the Go library API change**: an existing catalog can print advisory warnings it did not print before and still exits 0 under the default `--fail-on error`. In the Go library, `lint.Linter` takes `Thresholds`, `(*lint.Linter).AdvisoryRules()` replaces `lint.DescriptionAdvisoryRules()`, `sync.Check` takes the adapter registry, `layer.Drop` gains `Details`, `store.Store` gains the overlap record methods, `SoftDeleteArtifacts`, `ClaimLayerIngest`, and `RecordLayerIngest`, and `store.VectorOutbox` gains `ListVectorPendingKeys`. This is a backward-incompatible change to the library API.
- **Ingest URL checks probe each URL once**, at most `PODIUM_LINT_URL_CONCURRENCY` (`8`, from 1 to 64) at a time.

### Removed

- **The `command` and `context` artifact types**: ingest refuses them with `ingest.invalid_artifact` and `details.constraint: "type_removed"`, stored rows of either type stop serving, and `podium artifact scaffold` refuses both. A command becomes a skill with `invocation: user`, and reference material moves into a skill or a `DOMAIN.md` body. The `claude-cowork` adapter writes nothing for any type. Upgrade every `podium-mcp` and `podium sync` consumer before ingesting converted user-invoked skills. The upgrade notes give the conversion procedure, the rollback behavior, and the cache resets. This is a backward-incompatible change.
- **Credentials in audit URL userinfo** refuse startup with `config.audit_sink_unavailable`. Supply them as an `Authorization` line in `PODIUM_AUDIT_HEADERS_FILE`.

### Fixed

- **The sqlite-vec backend runs one KNN scan per query**: a query over about 4,000 vectors took about 19 seconds and now takes milliseconds.
- **Search and re-embed read `name` and `when_to_use` on SQLite and Postgres**, as ingest does.
- **A re-embed on a registry with no vector search answers `404 registry.reembed_unavailable`** with `retryable: false`, where it answered a retryable `500 registry.unavailable`.
- **Credentials no longer reach vector outbox errors or trace spans**: outbox error text drops URL userinfo, query strings, connection-string passwords, and configured secrets, and exported spans drop URL query strings and fragments, so search text and presigned-URL signatures no longer reach the trace backend.
- **The SDK workspace overlays read `metadata.version` only as YAML decodes it**.
- **A `registry.yaml` that cannot be read or does not parse refuses startup** with `config.invalid`, naming the file and the line, where the registry logged a warning and started on the defaults without the file's identity provider, layers, and store settings. The message quotes no file content, so a substituted `${ENV_VAR}` secret does not reach the log.
- **`podium-mcp` local audit events carry a trace ID with tracing off**: each meta-tool call generates one, stamps it on its local events, and sends it to the registry in the new `X-Podium-Trace-Id` header, so the registry record of the call carries the same `trace_id`. The header carries no trace context and leaves the registry's sampling unchanged, and a valid `traceparent` takes precedence over it. Previously the local events carried none unless trace export was on.
- **`podium artifact scaffold` quotes `description` and `license`**: a `--description` or `--license` value that contains `: ` or `#` produces a manifest that parses and lints, where it produced one that lint refused. A value that is not valid UTF-8 exits 2 before any file is written.
- **The `ingest.lint_failed` message names the failing artifacts**, up to ten in identifier order with each one's lint codes, where it stated only the number of diagnostics, so `podium layer reingest` and the web UI now show which artifact to correct.
- **`${ENV_VAR}` interpolation in `registry.yaml` runs after the file is parsed**: the variable's value replaces the reference inside its scalar value, so a secret that contains `#`, `'`, `"`, `&`, `*`, `: `, or a line break is taken exactly as the variable holds it, quoted or not, where it could truncate the value, change the file's structure, or stop the file from parsing. A reference in a mapping key is no longer replaced, and a reference inside a flow collection such as `[${GROUP}]` needs quotes.

### Documentation

- **Managing the catalog**: a new `docs/managing/` section covers finding overlapping artifacts, reading usage, changing and retiring artifacts and layers, and keeping lint results and listing budgets in check.
- **The upgrade notes describe the audit destination changes and audit chain verification after a rollback to 0.6.0**.
- **Governance names the proposal process for spec changes**, and the unused `docs/rfc/` index is removed.

## [0.6.0] - 2026-11-10

### Added

- **A directory with a `SKILL.md` and no `ARTIFACT.md` is a skill artifact**. Discovery, ingest, `podium sync`, the MCP server, and the SDK workspace overlays recognize it. Its version is `SKILL.md` `metadata.version` in `major.minor.patch` form. When no usable version is declared, the registry assigns `0.0.0-auto.<N>`: a filesystem source reports `0.0.0-auto.0`, and the registry issues a new N for each content change. It rejects a change back to bytes it already stored under another assigned version with `ingest.invalid_artifact` and `details.constraint: "auto_version_duplicate_content"`; declare `metadata.version` to publish such a change. `<id>@0.0.0-auto.<N>` pins an assigned version exactly, and a `<semver>.x` range never selects one. The registry serves a synthesized `ARTIFACT.md` (`type: skill` and the resolved version) in `frontmatter`, which the delivery hash covers, and the `none` adapter and SDK `materialize()` write no `ARTIFACT.md` for such a skill. `podium lint` warns with `lint.skill_version_assigned` when a skill declares no usable version.

### Changed

- **A multi-tenant registry refuses to start without a request-time identity verifier**: a registry started with `PODIUM_MULTI_TENANT=true` exits at startup with the new `config.multitenant_no_verifier` when `PODIUM_IDENTITY_PROVIDER` is unset, when it names a value the registry does not recognize as a provider such as `oidc` or `none`, or when `PODIUM_PUBLIC_MODE=true` is set with no identity provider, unless another startup check refuses the configuration first. The message names `injected-session-token`, `oidc-jwt`, and `trusted-headers`. Such a registry used to start, bind every request to a tenant that holds no data, and answer `/v1/admin/tenants` with `registry.tenant_management_unavailable`. `podium-server sign-stored-rows` refuses the same configuration. A multi-tenant registry that names a recognized provider without a verifier, such as `oauth-device-code`, still fails with `config.identity_provider_unverified`, and that message now states that public mode requires an unset `PODIUM_IDENTITY_PROVIDER` and a registry started without `PODIUM_MULTI_TENANT`. In the `pkg/registry/server` library API, `WithMultiTenant` is removed, and `WithTenantRouter` marks multi-tenant mode. This is a backward-incompatible change and lands in a MINOR bump. No flag, environment variable, or configuration key restores the old behavior.
- **The metadata store gains the nullable column `layer_configs.repo_userinfo`**: this release adds the column and leaves it empty. The stored `repo` and every layer response are unchanged, and a 0.5.2 binary runs against the upgraded database.
- **`SKILL.md` `metadata.version` sets a skill's version**. When `ARTIFACT.md` also declares `version` and `metadata.version` is a `major.minor.patch` value, the two must be equal (`lint.skill_artifact_field_mismatch`), and a reserved `0.0.0-auto.<N>` value in either file is `lint.invalid_version`. A skill that ingests today with a disagreeing or reserved-form value fails ingest with `ingest.lint_failed` until it is corrected. Removing `ARTIFACT.md` from an ingested skill changes its content hash, so a reingest at an unchanged `metadata.version` fails with `ingest.immutable_violation`; bump `metadata.version` or remove it.
- **Discovery treats a directory holding `SKILL.md` as a package**. A `SKILL.md` without frontmatter in a directory outside any package now fails the walk of its layer, and a `SKILL.md` directly at the layer root is an error. A `SKILL.md` inside a package stays a bundled resource, and no existing package's content hash changes.
- **`podium artifact scaffold --type skill` writes `SKILL.md` alone**. The command sets `metadata.version` from `--version`, and it exits 2 when `--tags`, `--when-to-use`, or `--sensitivity` is passed, because those fields belong in a hand-written `ARTIFACT.md`.
- **`podium import` writes plain Agent Skills directories**. It writes `--version` into `SKILL.md` `metadata.version` and never writes `ARTIFACT.md`. It takes the body from each immediate subdirectory's root-level file and skips a subdirectory with none, so a `SKILL.md` nested deeper is no longer imported. It fails on a source `ARTIFACT.md`, on a `metadata.version` that differs from `--version`, on a source file without frontmatter, and on a root with several `.md` files and no `SKILL.md`.

- **The `podium-mcp` content cache stores each delivery's served version and type**: the MCP server reads them from the cache instead of parsing the cached `ARTIFACT.md`. A record cached by an earlier release lacks them and is a cache miss. `always-revalidate` and `offline-first` refetch it, and `offline-only` answers with its cache-miss error, so refill an `offline-only` cache online once after upgrading.
- **Every same-ID collision between registry-side layers is rejected**: a higher-precedence artifact can no longer overlay a lower one under the same canonical ID by declaring `extends:` on it. Ingest rejects the incoming copy with `ingest.collision`, and a filesystem-source `podium sync` drops the higher-precedence copy and exits 1. The reason now ends `rename this artifact or remove the other copy first`. The workspace overlay still replaces a registry-side artifact of the same ID and serves the overlay artifact as authored.
- **`pkg/registry/filesystem` reports walk drops through `WalkOptions.OnDrop func(layer.Drop)`**: it replaces `WalkOptions.OnCollision func(layer.Collision)` and reports both a cross-layer collision and an `ARTIFACT.md` that declares `extends:`. A walk under `CollisionPolicyDrop` without `OnDrop` fails. This is a backward-incompatible change to the library API and lands in a MINOR bump.

### Fixed

- **Search reports an artifact at the version `load_artifact` serves**: `search_artifacts` applied the deprecation, `search_visibility`, and tag filters to each stored version and then kept the highest semver, while `latest` resolves to the most recently ingested non-deprecated version. An artifact whose latest version is `direct-only` stayed in search at an older indexed version, a tag the latest version dropped still matched, and a lower-semver backport ingested after a newer line was listed at the newer version. Search now collapses each artifact to the version `latest` resolves to and filters that version. `load_domain`, the catalog, and the effective view `podium sync` walks use the same rule.
- **`podium admin migrate-to-standard` carries every tenant**: the metadata pump read the `default` org alone, so a source store holding other tenants left their records, manifests, layer configuration, and admin grants behind while it copied their content blobs and, with `--target-audit-log`, their audit events. The command now enumerates every tenant in the source store and carries each tenant's record, including its quotas, `expose_scope_preview` setting, and active state, with its manifests, layer configuration, and admin grants. A deactivated source tenant stays deactivated on the target. When the target already holds a tenant under the same ID, the source's record replaces the target's, so a target whose registry booted before the migration takes the source default org's quotas and `expose_scope_preview` setting. Instance-operator grants come from the target's `PODIUM_OPERATOR_ADMINS`.

### Removed

- **`podium import --type`**: import produces skills only, and passing the flag exits 2.
- **`extends:` is removed**: no artifact inherits frontmatter from another. Ingest rejects an `ARTIFACT.md` whose frontmatter carries a top-level `extends` key, whatever its value, with `ingest.invalid_artifact` and `details.constraint: "extends_removed"` before lint runs, a filesystem-source `podium sync` drops it and exits 1, and `podium lint` reports it as an error. A row an earlier release stored from such an `ARTIFACT.md` is served by no read path: `latest` resolves to the artifact's most recent other version, a same-ID overlay serves the lower layer's copy when no other layer holds a served row of the ID, and an artifact with no other version answers `registry.not_found`. Such a row is not a collision, so when only one layer holds a served row of the ID, that layer ingests new versions of it without `ingest.collision`, and the row still holds its `(id, version)`. An earlier release also admitted a plain copy of an ID from a further layer while an overlay row of the ID was stored. When served rows of such an ID remain in two or more layers, `latest` serves the most recently ingested of them, and every later ingest of the ID from those layers, including a re-ingest of unchanged bytes, is rejected with `ingest.collision`; unregister all but one of those layers, removing a declared layer from the registry configuration first, which also stops serving each unregistered layer's other artifacts, and register a removed source again without the artifact only after the recovery window ends and the purge removes its soft-deleted rows, because before the purge those rows still hold its artifacts' versions and a registration under any layer ID serves none of them at an unchanged version. The registry rewrites, deletes, and re-signs no stored row, and content hashes and signatures are unchanged. The `load_artifact` response no longer carries `extends_pin`, and its entity tag is the quoted content hash, so a validator cached from a response that carried a pin no longer matches. The field-merge table, the hidden-parent rules, the `executable_inheritance` and `sandbox_profile_conflict` constraints, the `lint.license_changed_across_layers` advisory, the `podium artifact scaffold --extends` flag (passing it exits 2), the `extends` dependency edge kind, and the web viewer's extends links are removed. In the Go library, `layer.ExtendsOverlays` and `filesystem.WalkOptions.ResolveExtends` are removed. Upgrade the registry before the consumers. A `podium-mcp` that loaded a now-retired version as `latest` refuses the older version the registry now serves with `materialize.stale_resolution`, whatever the roll order and in every cache mode: stop every MCP server that uses the cache directory and run `podium cache reset-revisions <id>`, or run it with no ID to clear every mark. A `podium-mcp` in `offline-first` or `offline-only` that cached a merged artifact from an earlier registry keeps serving it; also run `podium cache prune --days 0` against its cache directory, which leaves the revision marks in place, and refill an `offline-only` cache in `always-revalidate` or `offline-first` once. This is a backward-incompatible change and lands in a MINOR bump. No flag, environment variable, or configuration key restores the inheritance. Existing databases keep the `extends_pin` column, unused, and new databases do not create it. A 0.5.x binary rolled back onto the database reads an empty `extends_pin` for every row 0.6.0 wrote.

### Documentation

- The clustered deployment page now states that a break-glass reingest names both dual-signoff approvers with `--approver`, and that the caller who runs it does not count as one. The registry has always required two named approvers on the manual reingest route, and an unused code path that would have counted the caller is removed.
- **The status lines name the current release series.** The README and the implementation status page said 0.3.x through the 0.5 releases, and now say 0.6.x. The overview and the quickstart no longer state a version and link to the status page. A test fails when a status line names a series other than the release's.
- **The spec and docs no longer claim transparency-log anchoring of the audit chain**: no deployment submits the audit chain head to a public transparency log, and the specification still recommends that anchoring for high-assurance deployments. The local chain-head anchor runs on every registry server, standalone included, when `PODIUM_AUDIT_ANCHOR_INTERVAL_SECONDS` is above 0 (the default 0 disables it) and the audit sink is a file. It signs the chain head with the anchor key at `PODIUM_AUDIT_SIGNING_KEY_PATH`. The README, the deployment pages, and the landing page no longer list transparency-log anchoring as a clustered feature.
- **The specification's signing section states what the registry signs at ingest**: the registry signs each artifact version it ingests with its registry-managed key unless the signing mode is `none`, and `podium sign` signs outside the ingest flow. The previous text claimed author-key signing at commit time, which no code performs.
- **Multi-tenancy, freeze windows, SCIM, and outbound webhooks are documented as running on every registry server**: a standalone registry runs each of them when its configuration is present. Multi-tenant mode needs `PODIUM_MULTI_TENANT` and an identity provider that authenticates each caller, and the SCIM receiver mounts when `PODIUM_SCIM_TOKENS` lists a token. Schema-per-org isolation and row-level security remain properties of the Postgres backend, and the SQLite store scopes rows by tenant. A single-tenant registry is one started without `PODIUM_MULTI_TENANT` on either backend, and the `registry.tenant_management_unavailable` suggested action no longer says "on a standard backend". The README, the deployment pages, and the landing page describe the clustered tier as adding Postgres tenant isolation and high availability.
- **The product comparison in the specification and on the Why Podium page is current as of November 2026**: both use one set of categories and list the same products. They drop Continue Hub, which has shut down. They use the current names AWS Agent Registry, Cursor team marketplaces, Claude private plugin marketplaces, and agent-skills-platform, and list AWS Agent Registry among the registries. They add Google Cloud Agent Registry, JFrog AI Catalog, agentregistry, Codex workspace plugins, Copilot enterprise-managed plugins, the LiteLLM Skills Gateway, `gh skill`, and rulesync. The closing text of the specification's comparison now states that the skill manifest follows Agent Skills, which AAIF governs, and that `ARTIFACT.md` is specified in the Podium specification. The Why Podium page adds an open-specifications table that states what Podium implements of Agent Skills, `AGENTS.md`, Agent Plugins 1.0, the MCP Skills Extension (SEP-2640), and the Agent Skills discovery index. It also states that Podium has no GitHub Copilot adapter and does not scan artifacts.

## [0.5.2] - 2026-10-09

### Changed

- **Re-registering a layer with its reported `repo` is refused**:
  `POST /v1/layers` under an existing layer ID, with a `repo` equal to the
  value a read reports for a stored `repo` that carries a credential, returns
  `400 registry.invalid_argument` carrying
  `details.constraint: "redacted_repo"`. The `force_repo_overwrite` body field
  and `podium layer register --force-repo-overwrite` admit it.

### Fixed

- **A git layer's URL credential is no longer reported**: a `repo`
  such as `https://x-access-token:<token>@git.acme.com/acme/private.git` is
  still accepted, stored, and used to clone. The layer responses
  (`POST /v1/layers`, `POST|PUT /v1/layers/update`, `GET /v1/layers`, and
  `POST /v1/layers/reorder`), the `ingest.source_unreachable` message of a
  failed clone, the failed-ingest notification, and the boot log line for a
  declared layer no longer carry the credential. A `repo` that is reported as
  `[redacted]`, which is a value written with a scheme that does not parse as a
  URL or an `http` or `https` URL with `@` after its host, reports a failed
  clone with a fixed message that carries no upstream detail. Earlier versions
  returned the stored URL on a layer read that is not admin-gated. Rotate any
  token that was stored in a layer `repo` on an earlier version.

## [0.5.1] - 2026-10-06

### Fixed

- **The Helm chart's default image is the image a release publishes**: the
  chart defaulted to `ghcr.io/lennylabs/podium` at `appVersion` `0.0.0-dev`, an
  image no release publishes, so an install that did not override `image` sat
  in `ImagePullBackOff`. The chart now defaults to
  `ghcr.io/lennylabs/podium-server`, its `version` and `appVersion` track the
  release, and the release pipeline also tags the image with the bare version
  (`X.Y.Z`) that `appVersion` names, alongside `vX.Y.Z` and `latest`. An install
  that sets `image.repository` and `image.tag` explicitly is unaffected.

## [0.5.0] - 2026-10-06

### Added

- **Registry audit events record a `tenant` attribute**: each record
  names the org whose audit stream it belongs to. Events about the registry as
  a whole, operator `tenant.managed` events, events from requests that resolve
  to no provisioned tenant, and records written before this release carry no
  tenant. The attribute is part of the hash chain only when set, so existing
  logs still verify.
- **A verification key set for the registry signing key**: the key file at `PODIUM_SIGN_KEY_PATH` takes zero or more `verify:`
  lines, each a base64 Ed25519 public key trusted for verification only. The
  `public:` key and the `verify:` keys form the registry's verification key
  set. The registry signs every new envelope under the `private:` key and
  admits a stored row whose signature verifies under any key of the set, so a
  rotation that keeps the retired public key on a `verify:` line leaves every
  row the retired key signed loadable. A key file with no `private:` or
  `public:` line, a line that does not decode, or a `public:` line that is not
  the public half of the `private:` line refuses the registry start with
  `config.signature_provider_unavailable`, naming the file.
  `docs/deployment/operator-guide.md` gives the rotation procedure.
- **`sign-stored-rows`**: `podium-server sign-stored-rows` and
  `podium admin sign-stored-rows` re-sign under the signing key every stored
  row that a `verify:` key verifies and whose stored bytes reproduce its stored
  hash or the previous release's digest, and report how many rows remain
  signed under each verification-only key. When the store records that the
  first-start rewrite has completed, the command may run while registries on
  this release serve the store. When that record is absent, the command
  performs the rewrite in place of the first start and records its completion,
  so it runs only while no registry process on the previous release serves the
  store; it binds no listen address and cannot detect such a process. It signs
  each unsigned row that first start would sign, and beyond those it signs an
  unsigned row only under `--include-unsigned`, which attests every unsigned
  row the reviewed dry run lists. `--dry-run` lists every write and makes
  none, prints each row with its stored content hash in ascending order of
  tenant, artifact ID, and version, and ends with a plan digest,
  `sha256:<hex>`. `--plan-digest=<digest>` binds a run to that reviewed plan:
  a run whose own plan has a different digest writes no row, no audit event,
  and no completion record, prints its plan as `plan:` lines, and exits with
  status 3. Outside `--dry-run`, `--include-unsigned` requires `--plan-digest`,
  and `--plan-digest` with `--dry-run`, a malformed digest, and a bare
  `--include-unsigned` are usage errors. The command never generates a key:
  with signing on, an absent key file refuses it with
  `config.signature_provider_unavailable`. With signing off
  (`PODIUM_SIGN=none`), the command rewrites without signing and refuses
  `--include-unsigned` given with `--dry-run` or `--plan-digest` with the same
  code. While no completion is recorded, a registry start in either signing
  mode over a store that holds a manifest row, other than the SQLite store in
  the key file's directory, refuses, rewriting no manifest row, signing no
  row, and recording no completion, and names this command.
- **The Helm chart runs the stored-row migration as a Job**: with `migration.mode` set to `dry-run` or `run` and `replicaCount`
  0, `helm install` and `helm upgrade` render a `post-install` and
  `post-upgrade` hook Job, in both signing modes, that runs
  `podium-server sign-stored-rows` with the Deployment's image, environment,
  Secret references, and mounts, and with `--include-unsigned` when
  `migration.includeUnsigned` is true, its default. The `run` Job passes
  `migration.planDigest`, the digest on the reviewed dry run's last line, as
  `--plan-digest`. A render refuses a migration mode without `replicaCount=0`,
  without `migration.previousImage` or on the image it names, or with
  `signing.mode=none` and `migration.includeUnsigned=true`, and refuses a
  `run` without `migration.planDigest`. The chart reads nothing from the
  cluster, so `helm template`, `helm install`, and `helm upgrade` render one
  set of manifests from one set of values, and GitOps controllers such as
  Argo CD run the upgrade as value commits. In either signing mode, a registry
  pod over a store that holds manifest rows and no completion record exits at
  start, rewriting no manifest row, signing no row, and recording no
  completion, so a serving render over an unmigrated store starts no pod that
  serves. New values: the `migration` block (`mode`, `includeUnsigned`,
  `planDigest`, `previousImage`, `backoffLimit`, `activeDeadlineSeconds`,
  `resources`, `podAnnotations`, and `podLabels`),
  `config.migrationObjectReadTimeout` for `PODIUM_MIGRATION_OBJECT_READ_TIMEOUT`,
  and `config.auditLogPath` for `PODIUM_AUDIT_LOG_PATH`. The release notes of a
  zero-replica render print the stop step's wait command, and those of each
  migration step print the next command.
- **`podium admin signing-key generate|rotate`**: writes the registry
  key file named by the required `--key-file` flag, and reads no environment
  variable and no default path. `rotate` keeps the previous keys as `verify:`
  lines, and `--staged-out` also writes the intermediate file a multi-replica
  rotation deploys first. Both print the verification key set as the
  comma-separated list `PODIUM_SIGNATURE_VERIFY_KEY` takes, followed by one
  `key_id=<hex> role=signing|verify` line per key.
  `docs/deployment/clustered.md` generates the chart's signing key with
  `generate` in place of a standalone first start.
- **Non-blocking SDK login**: the Python SDK gains
  `Client.start_login()` and `Client.finish_login()`, and the TypeScript SDK
  gains `client.startLogin()` and `client.finishLogin()`. The start call
  returns a single-use `PendingLogin` handle with the verification URL, the
  user code, the code lifetime, and the poll interval, and it neither prints
  nor polls. The finish call polls with a timeout and a cancellation input
  (`threading.Event`, `AbortSignal`) and installs the token in memory.
  `DeviceCodeError` gains a `reason` (`denied`, `expired`, `timeout`,
  `cancelled`, `consumed`, or `failed`). `Client.login()` keeps its signature
  and output and now composes the pair; when the device code expires before
  the timeout, it raises reason `expired` where it previously reported
  `login timed out`.
- **`podium-mcp` refuses a stale `latest` load**: the registry
  serves `artifact_revision`, the time it stored the served version, and
  `podium-mcp` refuses a `load_artifact` that resolves `latest` when that
  revision is below one it already accepted for that registry and artifact ID.
  The refusal uses `materialize.stale_resolution` and writes nothing. Pinned
  versions are never compared. `podium cache reset-revisions` deletes the
  marks, and every MCP server that uses the cache directory must be stopped
  first.

### Fixed

- **Erasure is logged with an external audit endpoint, and the chain is
  re-anchored after an erasure**: a registry whose
  `PODIUM_AUDIT_LOG_PATH` names an endpoint now sends `user.erased`, and a
  registry with local anchoring enabled anchors the rewritten chain
  immediately. `user.erased` records the superseded head as
  `superseded_head`.
- **An admin check that cannot be evaluated no longer exposes store detail**: when the
  admin-grant lookup fails, the admin-gated endpoints still refuse with `403 auth.forbidden`, and the
  message is now `admin authorization could not be evaluated`. The registry logs the store error with
  the caller and tenant. Previously the message carried the store error, which on a multi-tenant
  registry named the internal schema ID of a request that resolves to no tenant.
- **Layer endpoints act in the caller's tenant on a multi-tenant registry**: on a registry started with
  `PODIUM_MULTI_TENANT=true`, the layer-management endpoints under `/v1/layers`
  read and write the layer list of the tenant the registry selects for the request,
  and they check the admin role, apply the user-defined layer cap, and
  scope the change events they publish to that tenant. The
  `layer_capabilities.manage_any_layer` member of `GET /v1/ui/session` reports
  the admin role in the same tenant. Previously these endpoints read and wrote
  the default tenant's layers for every caller and checked the admin role
  against the unrouted tenant, so on a registry with an identity provider
  configured and public mode off every admin layer operation was refused,
  including those of bootstrap admins, and an admin's registration was stored as
  a user-defined layer. Layer rows that routed callers registered on a
  multi-tenant registry before this release remain in the default tenant; to
  move one, register it again from the owning tenant and have an admin of the
  default tenant unregister the stale row, because the owner's requests no
  longer reach the default tenant.
- **A layer request that resolves to no tenant is refused on a multi-tenant
  registry**: a request the registry rejects on its other endpoints
  with `401 auth.tenant_unknown`, because its verified organization names no
  provisioned tenant, receives the same rejection on the layer endpoints. Any
  other request that resolves to no tenant lists no layers, is refused with
  `403 auth.forbidden` on every layer write, and reads `manage_any_layer` as
  false, including on a registry started in public mode or with no identity
  provider configured.
- **Webhook receivers are keyed per tenant**: receiver CRUD reads and
  writes only the receivers of the tenant the request resolves to, and the
  registry delivers each event only to the receivers of the event's tenant.
  Previously every tenant on a multi-tenant registry shared one receiver pool,
  so one tenant's admin could list, update, and delete another tenant's
  receivers, and every receiver received the events of every tenant. An event
  with no tenant now reaches no receiver, and a `PODIUM_WEBHOOK_STORE_PATH`
  store refuses to write a receiver with no URL, tenant, or ID.

- **The web UI command palette no longer flashes "Nothing matched"**: on the
  render where the typed query settled, the palette drew the no-match message
  for one frame before the search for that query was sent, and issued an
  unneeded catalog read. The shared request hook now reports that render as
  loading, so no surface treats the previous result as the answer to new
  inputs.
- **`podium layer watch <id>` accepts the layer ID as a positional**:
  the command accepted the layer only through `--id`, so the invocation the
  specification writes, `podium layer watch <id> [--interval <duration>]`,
  printed `error: --registry and --id are required` and exited 2. The
  positional now names the layer, and flags may follow it. `--id` still names
  the layer. A positional and an `--id` naming different layers are refused
  with `error: layer id "<positional>" conflicts with --id "<flag>"` and exit
  2, and a missing layer ID now reads `error: --registry and a layer id are
  required`.
- **The `podium cache prune --dry-run` summary**: a dry run deleted nothing,
  but its summary line read `cache: pruned N bucket(s) (<size> B), kept M`, which said
  the buckets were pruned. The summary under `--dry-run` now reads
  `cache: would prune N bucket(s) (<size> B), would keep M`. The summary of a run
  without `--dry-run` is unchanged.
- **`podium artifact show` prints the body once**: the human output
  of a non-skill artifact printed its body twice, because the `frontmatter`
  field of the `load_artifact` response carries the whole `ARTIFACT.md` and
  the command printed it in full before `manifest_body`. The command now
  prints only the fenced frontmatter block from that field, followed by the
  body. The `--json` output is unchanged.
- **A workspace-overlay skill load returns the `SKILL.md` body**: `load_artifact` on a skill in the `podium-mcp` workspace overlay
  (`PODIUM_OVERLAY_PATH`) returned the skill's `ARTIFACT.md` body, which is
  empty or a `<!-- Skill body lives in SKILL.md. -->` pointer, as
  `manifest_body`. It now returns the `SKILL.md` prose body, the value the
  registry returns for the same skill. The materialized files were already
  correct.
- **The docker-compose evaluation stack pulls MinIO again**: MinIO removed
  `minio/minio` and `minio/mc` from Docker Hub in September 2026, and
  `quay.io/minio` requires authentication, so `docker compose up` on a machine
  without a cached image failed to pull the object store. The stack now runs
  the `pgsty/minio` and `pgsty/mc` community builds of the same server and
  client, pinned by digest. `scripts/install-dev-deps.sh` pulls those images,
  and its native Linux path, which downloaded binaries from `dl.min.io`, now
  stops with a message, because `dl.min.io` no longer serves them.
- **Signature verification in `podium-mcp`**: a response that
  declared `sensitivity: low` skipped the signature check whatever signature it
  carried, and the `noop` provider accepted `noop:<content_hash>`, which any
  party could mint from the `content_hash` every `load_artifact` response
  serves. `podium-mcp` now verifies the response's `delivery_signature` under
  `always`, which is the only policy other than `never` (the `Removed` entry
  covers `medium-and-above`). `noop` refuses every signature it is asked to
  verify, and a `podium-mcp` configured with `noop` under `always` refuses to
  start with `config.signature_provider_unavailable`. A missing signature under
  `always` fails with
  `materialize.signature_missing`, where it was reported as
  `materialize.signature_invalid`. The verification runs before the local read
  event, the sandbox and runtime gates, and the harness adapter, so a refused
  load records no local `artifact.loaded` event, and the `resources/read`
  mirror runs the same verification before it returns an artifact's text.
- **The recorded content hash of an artifact that declares `extends:`**: a `podium sync` against a filesystem registry recorded a different `content_hash` for such an artifact than a `podium sync` against a registry recorded for the same artifact, because the filesystem consumer hashed the manifest it had merged with the parent while the registry hashed the manifest the author wrote. Both now record the content hash over the child's authored `ARTIFACT.md`. A filesystem-source lock entry for such a child therefore no longer moves when only its parent changed.

  A registry excluded a file named `SKILL.md` at any depth inside a skill package from the bundled-resource set, while a filesystem-source consumer excluded only the copy at the package root, so a skill carrying a file such as `references/SKILL.md` carried a different content hash in each mode. Both now exclude the package root's copy alone, and that file is an ordinary bundled resource. A stored row for such a package is republished under a new `version:`, because a registry refuses an ingest of an existing `(artifact_id, version)` whose content hash differs from the stored one.
- **The lock file's recorded content hash across sync modes**: a `podium sync` against a filesystem registry and a `podium sync` against `podium serve --standalone --layer-path` on the same directory now record the same `content_hash` for an artifact. The filesystem consumer hashed `SKILL.md` in place of the manifest for a skill, while the registry hashes the manifest, `SKILL.md`, and every bundled resource, so a frontmatter-only edit to `ARTIFACT.md` changed the materialized output while the recorded `content_hash` stood still, and the same artifact carried a different hash in each mode. Both consumers now derive the hash from the shared `version.CanonicalContentHash`. The content hash of every artifact moves in this release, and the `Changed` entry on the content-hash serialization states what moves and what an operator does about it.
- **The materialization order across sync modes**: both modes now materialize the resolved set in ascending canonical artifact ID order, so config-merge fragments and inject blocks compose identically in every deployment mode and the lock's `artifacts:` list follows. A merged target that previously composed in layer order is rewritten once with the same entries in a different order. Inside a shared target the order governs composition: fragments two artifacts contribute to one key of a JSON config-merge target are folded in that order and composed by value kind, and a marker-block target receives each artifact's own Podium-managed block in that order and merges no keys. In filesystem mode the composition inside a shared target can therefore differ from before, matching what server mode already did. Where two artifacts with distinct canonical IDs set the same scalar key of one JSON config-merge target, such as two `mcp-server` artifacts sharing a `name:`, the value comes from the artifact whose canonical ID sorts last, which can be the one from the lower-precedence layer where filesystem mode previously took the higher-precedence one. Re-read merged targets after the first sync on this version.
- **`$PODIUM_CHANGED` for a `kind: workspace` target reports a change to the files on disk**: a workspace target's `publish` phase now computes the variable as a marketplace target does, by comparing the bytes of every file the sync writes or removes before and after materialization. An edit to an artifact that changes the bytes Podium writes into a shared materialized path reads `true`, whichever artifact's lock entry survived before. A re-sync that rewrites files with a new adapter output format, restores Podium's entry order in a shared config file, or restores a hand-edited or deleted file also reads `true`, so a `skip_if_no_changes` command runs. A re-sync that leaves every file byte-identical reads `false`, including one without a prior `.podium/sync.lock`. The lock file is not compared.
- `podium sync --config` reads the `PODIUM_REGISTRY` environment variable when
  no `--registry` flag is set, ahead of `defaults.registry`, as the `sync.yaml`
  precedence requires. A CI job that supplies the registry only through
  `PODIUM_REGISTRY`, as the scheduled-publish example does, no longer
  fails with `config.no_registry`, and a `PODIUM_REGISTRY` exported alongside
  a config that sets `defaults.registry` now takes precedence over it.
- **The change-event stream applies layer visibility**: the
  registry delivers an event on `GET /v1/events`, and therefore through the SDK
  `subscribe` helpers and the `podium sync` watcher, only when the subscriber's
  identity can see the layer the event names. For each event, the registry
  reads the layer visibility once, when a subscriber's delivery first needs it,
  and applies that read to every subscriber of the event. Artifact and domain
  events are also narrowed by the subscriber's path scopes, and an event
  published for another tenant is withheld. A subscriber that loses visibility
  of a layer, or whose visible layer is unregistered, still receives the
  `layer.config_changed` that withdraws it. A reorder's event names only the
  reordered layers the subscriber can see. A holder of the admin role
  receives only the events its own visibility view admits. Previously every
  subscriber received every event, which disclosed artifact IDs, versions,
  domain paths, and layer names from layers the subscriber could not see.
  Under public mode and with no identity provider configured, the evaluator
  still admits every layer, so a subscriber in those modes receives every event
  of its tenant that its scopes permit.
- **Sigstore-keyless verification checks the signer**:
  `podium verify --provider sigstore-keyless` accepts an envelope only when its
  certificate's email or URI subject alternative name appears in
  `PODIUM_SIGSTORE_CERT_IDENTITY` and its OIDC issuer equals
  `PODIUM_SIGSTORE_CERT_OIDC_ISSUER`, when its timestamp verifies under a
  timestamp authority in the trusted root, when its inclusion proof leads to a
  checkpoint signed by a log key in the trusted root, and when the log entry
  records the content hash, the signature, and the certificate. The certificate
  is checked at the timestamp's time, so an envelope keeps verifying after its
  Fulcio certificate expires. Verification makes no network call. Both variables
  are new. `podium verify --provider sigstore-keyless` refuses every envelope
  with `materialize.signature_invalid` when `PODIUM_SIGSTORE_CERT_IDENTITY`
  yields no entry, when `PODIUM_SIGSTORE_CERT_OIDC_ISSUER` is unset, or when
  `PODIUM_SIGSTORE_TRUSTED_ROOT_FILE` is unset or unusable.
- **Search, materialization, and audit-volume quotas are charged per tenant**: on a multi-tenant registry, each `search_domains`,
  `search_artifacts`, and `load_artifact` request is charged to the tenant the
  request resolves to, under that tenant's own `search_qps` and
  `materialize_rate`, and each audit event counts against the daily budget of
  the tenant its request resolves to. Previously every tenant shared one search
  bucket and one materialization bucket at the `PODIUM_QUOTA_*` values, and the
  per-tenant values set through `/v1/admin/tenants` had no effect. When
  `PODIUM_QUOTA_AUDIT_VOLUME_PER_DAY` was set, every tenant also shared one
  daily audit budget, so one tenant's traffic could block every tenant's
  reingest. `GET /v1/quota` now reports the search QPS, materialization rate,
  and audit-volume limits the registry enforces.

- **The bulk load is charged against the materialization rate**: each item of `POST /v1/artifacts:batchLoad` (`Client.load_artifacts`,
  `loadArtifacts`) now counts as one load against the materialization rate of
  the request's tenant, the budget `load_artifact` draws on. When the rate
  refuses an item, that item and every later item in the request come back as
  per-item `quota.materialize_rate_exceeded` errors with `retryable: true`, and
  the batch status stays 200. Previously the bulk load charged nothing, so a
  caller that `load_artifact` refused could keep loading through it. A client
  that loads above its tenant's rate now receives these per-item errors; back
  off and retry the refused items, or raise the tenant's `materialize_rate`.
- **`podium sign --provider sigstore-keyless` no longer hangs on an
  unresponsive Sigstore endpoint**: each Fulcio,
  timestamp-authority, and Rekor request has its own deadline, 60 seconds by
  default and set by `PODIUM_SIGSTORE_REQUEST_TIMEOUT`. A request that misses
  it fails the command, and the message names the endpoint. An invalid value
  is refused with `config.invalid`. No request is retried.

### Changed

- **The inbound webhook URL carries the layer's tenant ID on a multi-tenant
  registry**: on a multi-tenant registry, `podium layer register`
  returns `/v1/ingest/webhook/{tenant-id}/{layer-id}`, and the
  `/v1/ingest/webhook/{layer-id}` route is not served. Re-register the webhook
  URL on the source repository for every Git layer on a multi-tenant registry,
  default-tenant layers included; the default tenant's segment is its tenant ID.
  Single-tenant registries keep `/v1/ingest/webhook/{layer-id}`.
- **`POST /v1/admin/erase` acts in the request's tenant on a multi-tenant
  registry**: on a registry started with
  `PODIUM_MULTI_TENANT=true`, erasure purges the user's layers and redacts the
  audit records of the tenant the caller's organization selects. A request
  that resolves to no tenant is refused with `403 auth.forbidden`, and under
  `oidc-jwt` an organization that names no provisioned tenant gets
  `401 auth.tenant_unknown`. Audit records that carry no tenant, which
  includes every record written before this release, are left unchanged, and
  the response reports nothing about them.
  `podium admin erase --local --audit-path <PODIUM_AUDIT_LOG_PATH>` redacts
  them while the registry is stopped.
- **Persisted webhook receivers must be registered again**: a
  `PODIUM_WEBHOOK_STORE_PATH` file written by an earlier release keys every
  receiver under `default`. That key matches no tenant ID, including the
  single-tenant `default` org, whose ID is a UUID, so after the upgrade those
  receivers are neither listed nor delivered to. Before upgrading, record each
  receiver's `url`, `event_filter`, and `debounce` from `GET /v1/webhooks`, and
  its secret from the store file, because the API returns the secret masked.
  After upgrading, register each receiver again with `POST /v1/webhooks`,
  passing the recorded `secret`. Removing the old file before the restart
  discards the stale rows. A deployment without `PODIUM_WEBHOOK_STORE_PATH`
  keeps receivers in memory and is unaffected beyond the usual re-registration
  after a restart. This is a backward-incompatible change and lands in a MINOR
  bump. No flag, environment variable, or configuration key restores the former
  keying.

- **SDK `materialize()` rejects a harness other than `none`**:
  `podium-py` and `podium-ts` write only the canonical layout, and
  `materialize()` on a loaded artifact or a batch item now raises an argument
  error (`ValueError` in Python, `Error` in TypeScript) before writing when
  `harness` is any value other than `none`. Previously the argument was
  accepted and ignored. Run `podium sync --harness <name>` for harness-native
  files.

- **The content hash length-frames its parts**: the canonical serialization now prefixes every part with its length
  before the SHA-256, so every content hash Podium computes moves. This reaches
  every stored manifest row, every `@sha256:` pin recorded against one, every
  signature envelope, every `content_hash` recorded in a committed
  `sync.lock`, and every `content_hash` a webhook subscriber recorded
  from an event payload. Podium is pre-1.0, so the change carries no algorithm
  identifier, no negotiation, no dual computation, and no compatibility path for
  the previous digest. This entry is the release's upgrade note.

  **Rules every upgrade follows.** Stop every registry process that uses the
  store before the first process on the new version starts. A registry still
  running the previous binary ingests under the previous digest, and no
  automatic start rewrites a row it writes after the new version's first start
  has examined its tenant. A `sign-stored-rows` run moves such a row to the new
  digest, signing it when a key of the registry's verification key set
  verifies its envelope, and, for an unsigned row the operator attests, under
  `--include-unsigned` with the reviewed dry run's `--plan-digest`. Back up the
  registry store after the stop, so that the backup holds every write the
  previous binary made. Restoring that backup is the only route back to the
  previous binary, and it is the only way to make the whole rewrite run again
  once it has completed; `sign-stored-rows` re-applies the rewrite's rules to
  the stored rows on demand.

  **The start rule.** While no completion of the rewrite is recorded, a
  registry start over a store that holds a manifest row, including a
  soft-deleted one, is refused in either signing mode, unless the store is the
  SQLite store in the directory of the key file at `PODIUM_SIGN_KEY_PATH`, or
  at the default key location `~/.podium/standalone/registry-signing.key` when
  that variable is unset. The refused start applies the additive schema and
  seeds the default tenant and the bootstrap grants, and it rewrites no
  manifest row, signs no row, and records no completion. A store that holds no
  manifest row records completion at its first start. Over every other store,
  a standard deployment included, the rewrite runs through `sign-stored-rows`
  while no registry process on the previous release serves the store: a
  `sign-stored-rows --dry-run`, a review of the rows it lists, and a
  `sign-stored-rows` run with `--plan-digest` set to the `sha256:` value on the
  dry run's last line. The run records completion, and the start that follows
  it proceeds. This entry calls that sequence the reviewed `sign-stored-rows`
  pass. Wherever this entry says that the rewrite runs again over such a store,
  it runs through that pass, and the start is refused until the pass records
  completion.

  **Upgrade a standalone registry.** These steps apply where the store is the
  SQLite store in the key file's directory, which is the zero-configuration
  standalone layout under `~/.podium/standalone/`.

  1. Stop the registry.
  2. Back up `~/.podium/standalone/`, which holds the SQLite database, the
     objects directory, and the signing key file `registry-signing.key`.
  3. Replace the binary.
  4. Start the registry. The first start rewrites every stored content hash
     before it ingests or serves anything, unless `sign-stored-rows` already
     did, re-signs each row it rewrites where signing is configured, which it
     is by default from this release, and attaches a first envelope to each
     stored row that carries none. Read the summary line it logs, as
     "Summary line and untouched rows" below describes.

  **Upgrade a registry on any other store.** These steps apply to a registry
  run as a binary or a container over Postgres or over a SQLite file outside
  the key file's directory.

  1. Set `PODIUM_SIGN_KEY_PATH` to a file on the store's persistent storage,
     or set `PODIUM_SIGN=none`. With signing on and `PODIUM_SIGN_KEY_PATH`
     unset, the start is refused unless the store is the SQLite store beside
     the default key. A deployment that starts more than one registry process
     with signing on provisions the one key file at `PODIUM_SIGN_KEY_PATH`
     before the start, because processes that each generate a key at one path
     overwrite each other's key.
  2. Stop every registry process that uses the store.
  3. Back up the store.
  4. Install the new binary or image.
  5. With signing on, where no file exists at `PODIUM_SIGN_KEY_PATH`, create
     it with `podium admin signing-key generate --key-file <path>` and keep it
     in the deployment's backup. The upgrade start is refused before it loads
     or generates a key, and `sign-stored-rows` never generates one. Where the
     store holds signed rows, point `PODIUM_SIGN_KEY_PATH` at the key that
     signed them instead.
  6. Run `podium-server sign-stored-rows --dry-run --include-unsigned`, review
     the rows it lists, and run
     `podium-server sign-stored-rows --include-unsigned --plan-digest=<digest>`
     with the `sha256:` value on the dry run's last line. v0.4.0 stored every
     row unsigned by default, and `--include-unsigned` attests the unsigned
     rows the reviewed dry run lists. With signing off, both commands drop
     `--include-unsigned`, which the command refuses with signing off, and run
     with `PODIUM_SIGN=none` in their environment.
     Both commands run with the registry's own configuration: the store DSN,
     the object store, and the key file at `PODIUM_SIGN_KEY_PATH`. For a
     container, run them in the new image, whose entrypoint is
     `podium-server`, as `<image> sign-stored-rows ...`. Run step 5's
     `podium admin signing-key generate` on the operator's machine, because
     the image ships only `podium-server`.
  7. Start the registry, and read the summary the run wrote to stdout.

  **Upgrade a Helm chart deployment.** The chart runs the rewrite as a migrate
  Job in either signing mode. The Job has no probe, and the registry pods start
  after the rewrite is recorded. The section "Upgrading the chart from v0.4.0"
  of `docs/deployment/clustered.md` gives the commands, the signing-off values,
  the GitOps commit order, and an install over an existing v0.4.0 store.

  1. Prepare the values file and the signing Secret: this release's image,
     `migration.previousImage` naming the v0.4.0 image, and
     `signing.secretName`, or `signing.mode=none` with
     `migration.includeUnsigned=false`, because the command signs no row with
     signing off.
  2. Run `helm upgrade` with `replicaCount=0`, wait for the registry pods to be
     deleted, and back up the store. The chart's default rolling update would
     otherwise start the new version beside the previous one.
  3. Run a `migration.mode=dry-run` upgrade with `replicaCount=0`, which
     lists the plan and its digest, and review the Job's log.
  4. Run a `migration.mode=run` upgrade with `replicaCount=0` and
     `migration.planDigest` set to that digest, which performs the rewrite and
     records it. The chart refuses to render a migration step without
     `replicaCount=0`. Pass a `--timeout` longer than the pass takes, because
     Helm waits 5 minutes for the hook by default.
  5. Run a final upgrade without the migration values, which serves.

  Do not pass `--rollback-on-failure` or `--atomic` to those upgrades, because
  a rollback reinstalls the previous binary over rewritten rows. A GitOps
  controller such as Argo CD runs the same steps as value commits.

  **Upgrade the docker-compose evaluation stack.** The stack's registry runs
  with `PODIUM_SIGN: "none"` over Postgres, so it takes the reviewed
  `sign-stored-rows` pass with signing off before the upgraded registry starts.
  The service environment carries `PODIUM_SIGN: "none"`, so the command needs
  no other setting.

  1. Stop the registry with `docker compose stop registry`, and back up the
     store.
  2. Update the checkout to this release, and rebuild the image with
     `docker compose build registry`. An image built from a v0.4.0 checkout
     ignores the `sign-stored-rows` argument and starts a v0.4.0 registry
     that never exits.
  3. Run `docker compose run --rm registry sign-stored-rows --dry-run`, and
     review its report.
  4. Run
     `docker compose run --rm registry sign-stored-rows --plan-digest=<digest>`
     with the `sha256:` value on the dry run's last line.
  5. Start the stack with `docker compose up -d`.

  **Roll the consumers.**

  1. Roll consumers to the new binary after the registry serves on it, inside
     the same maintenance window, because a consumer on the previous binary
     fails its loads against the upgraded registry.
  2. Clear each consumer's cache, as "Clearing each consumer's cache" below
     states.
  3. Set `PODIUM_SIGNATURE_VERIFY_KEY` to the registry's public key on every
     consumer that is not on the standalone registry's machine. Without it,
     `podium-mcp` refuses to start and server-source `podium sync` exits with
     status 2, as the entry "The registry signs at ingest by default, and
     `podium-mcp` verifies every load" below states, and a Python or
     TypeScript SDK client verifies no delivery signature. A
     consumer of a registry running with `PODIUM_SIGN=none` sets
     `PODIUM_VERIFY_SIGNATURES=never` instead.
  4. Remove `PODIUM_SIGNATURE_KEY_ID`, the `medium-and-above` value of
     `PODIUM_VERIFY_SIGNATURES` or `defaults.verify_signatures`, and
     `PODIUM_PREFETCH` with the `prefetch` configuration key, as the `Removed`
     entries state.
  5. On a machine where a v0.4.0 standalone registry ran, remove
     `defaults.verify_signatures: never` from `~/.podium/sync.yaml` unless the
     registry runs with `PODIUM_SIGN=none`. v0.4.0's bootstrap wrote that
     line, and no start of this release removes it, so such a consumer
     otherwise verifies no delivery signature.

  **Return to the previous binary.** Restore the backup the upgrade takes,
  revert the registry and every consumer together, and clear each reverted
  consumer's cache. Remove `PODIUM_SIGN=none` from the registry's
  configuration, because v0.4.0 refuses that value with
  `config.invalid_sign_mode`; signing is off by default in v0.4.0. On the
  docker-compose stack, revert the checkout together with the image. On a Helm chart deployment, the "Rollback" section of
  `docs/deployment/clustered.md` gives the procedure.

  **What the rewrite does.** Where the store is the SQLite store in the key
  file's directory, the first start performs the rewrite. For every other
  store, the reviewed `sign-stored-rows` pass performs it before the start; it
  re-signs each row it rewrites where signing is on, and it leaves an unsigned
  row unsigned unless the reviewed run attested it under `--include-unsigned`.
  The rewrite appends one `artifact.signed` event per signed row to the audit
  sink, with the manifest-declared redaction ingest applies. It leaves the
  tenant's dependency rows, layer configs, admin grants, and tenants untouched,
  and it re-ingests nothing. A `podium layer reingest` is neither required nor
  sufficient, because a reingest reaches only the version each artifact
  directory currently declares. A registry that turns signing on after the
  rewrite signs no row it already stores on any later start, and a signing
  registry refuses each row stored unsigned to every reader with
  `materialize.signature_missing` until a reviewed `sign-stored-rows` pass with
  `--include-unsigned` signs it or a new version of the artifact is ingested.

  **Start refusals.** A start can be refused in place of the rewrite. Three
  refusals name `PODIUM_SIGN_KEY_PATH` as the setting to fix, and the message
  says which it is.

  - The key-persistence refusal says that the registry signing key would be
    generated under the process's home, outside the directory that holds the
    store. It fires when signing is on, the store is Postgres or a SQLite file
    outside `~/.podium/standalone/`, and `PODIUM_SIGN_KEY_PATH` is unset,
    whether or not the store holds a signed row. Set `PODIUM_SIGN_KEY_PATH` to
    a file on the store's persistent storage, or set `PODIUM_SIGN=none`. With
    `PODIUM_SIGN=none`, a store other than the SQLite store beside the default
    key that holds rows and no completion record then meets the
    unmigrated-store refusal.
  - A refusal saying that stored rows carry a signature and need their content
    hash rewritten while no signer is configured means that the store holds
    signed rows. It comes from a start only over the SQLite store in the key
    file's directory, and otherwise from `sign-stored-rows` and its dry run.
    Remove `PODIUM_SIGN=none` and point `PODIUM_SIGN_KEY_PATH` at the key that
    signed them.
  - A refusal saying that `PODIUM_SIGN_KEY_PATH` names no file means that the
    store holds signed rows and the start would generate a key. Point the
    variable at the key that signed them. The Helm chart mounts the key from
    the Secret `signing.secretName` names, so on a chart deployment this
    refusal means the Secret does not hold that key under `signing.key`. Where
    no copy of the key survives, no start configuration clears the refusal
    against the deployment's own store. Write a persistent key file first with
    `podium admin signing-key generate --key-file <path>`. Where the store is
    the SQLite store in the key file's directory, start the deployment with
    `PODIUM_SIGN_KEY_PATH` naming that file. Over any other store, run the
    reviewed `sign-stored-rows` pass with `PODIUM_SIGN_KEY_PATH` naming that
    file before the start.

  The unmigrated-store refusal is the start rule above, and it names
  `sign-stored-rows`. When the key-persistence refusal, or the refusal for a
  signing key that did not exist before the start, also applies, the start
  reports that refusal first. The message names the store, one stored row, and
  the key location. Repair it with the reviewed `sign-stored-rows` pass, then
  start the registry. With signing on, the run repeats the dry run's
  `--include-unsigned` setting, and where no file exists at the key location,
  `podium admin signing-key generate --key-file <path>` creates it before the
  dry run, because neither the refused start nor `sign-stored-rows` generates a
  key. With signing off, both commands run with `PODIUM_SIGN=none` in their
  environment.

  A start over any store other than the SQLite store in the key file's
  directory, including an empty one, is also refused before it ingests
  anything when the rewrite leaves no completion record: its listener did not
  bind, a row held the record back, or the record write failed. The start
  stores no manifest row. Where the listener did not bind, the start reports
  the bind error (`serve: bind <addr>: <err>`); in the other two cases its
  message tells the operator to read the `rehash:` lines. Over an empty store, fix the cause and start again. Over a
  store with a held row, the next start meets the unmigrated-store refusal,
  and the reviewed `sign-stored-rows` pass records completion.

  **Summary line and untouched rows.** Where the store is the SQLite store in
  the key file's directory, the first start logs the rewrite's summary line;
  for any other store, the `sign-stored-rows` run writes it to stdout, which
  on a Helm chart deployment is the migrate Job's log. It carries the counts of rows
  rewritten, rows already migrated, and rows left untouched by class, and the
  rewrite logs one line per untouched row naming that row and its class.

  Rows the summary names as untouched keep their stored hash, and the
  registry's stored-row admission refuses each such row before any
  consumer check runs, to every reader, the SDKs and `podium sync` included,
  whatever the consumer's policy. The code and the repair depend on the row's
  class.

  - Every `unreproducible` row, and a `signature_unverified` row still at the
    previous release's digest, is refused with
    `materialize.content_hash_mismatch`.
  - An `unreproducible` row is repaired by publishing a new version of the
    artifact, because the record of the rewrite is set and no later rewrite
    examines it again.
  - A `signature_unverified` row at the framed digest is refused on a signing
    registry with `materialize.signature_invalid`. A `signature_unverified`
    row whose signing key is gone is repaired by listing that key's public
    half on a `verify:` line of the key file, restarting the registry, and
    running `sign-stored-rows`, which moves the row to the new digest and
    re-signs it. Where no copy of that public half survives, publish a new
    version of the artifact.
  - A `body_missing` row is refused with `materialize.content_hash_mismatch`
    and repaired by publishing a new version of the artifact.
  - A `body_unavailable` row is refused with `registry.unavailable` while an
    object read fails or times out. It is repaired by making the object
    readable and raising `PODIUM_MIGRATION_OBJECT_READ_TIMEOUT` where the read
    timed out. The rewrite left its record unset, so it runs again: at the next
    start where the store is the SQLite store in the key file's directory, and
    otherwise through the reviewed `sign-stored-rows` pass.
  - A row the wrong-root guard reclassified as `body_unavailable`, and every
    object-held row while the object store reports its body absent, are
    refused with `materialize.content_hash_mismatch`. Point the object store
    at the right root or bucket. That class holds the record of the rewrite
    back, so the rewrite runs again: at the next restart where the store is
    the SQLite store in the key file's directory, and otherwise through the
    reviewed `sign-stored-rows` pass.
  - A row stored unsigned is refused on a signing registry with
    `materialize.signature_missing`, which a reviewed `sign-stored-rows` pass
    with `--include-unsigned` repairs.

  Where a `rehash:` line reports that no object-storage read returned a body, or
  reports rows that hold the record of the rewrite back, that record stays
  unset and the rewrite runs over those rows again, as the start rule states.
  Where the summary reports every signed row as `signature_unverified` because
  the configured key is a different key from the one that signed those rows,
  restore the backup the upgrade takes and start again with the key that
  signed them, where the store is the SQLite store in the key file's
  directory. Over any other store, run the reviewed `sign-stored-rows` pass
  under that key against the restored store before its start.

  **Repairs on a Helm chart deployment.** The rewrite runs in the migrate Job
  rather than at a start, in either signing mode. Correct the values or the
  referenced Secrets and rerun the dry-run and run steps of
  `docs/deployment/clustered.md`. Raise `config.migrationObjectReadTimeout`
  when the object store reports itself healthy and a rerun dry run still lists
  `class=body_unavailable` rows. A run refused with exit status 3, such as one
  whose object-store reads failed after a clean dry run, wrote nothing and is
  repaired by rerunning the dry-run and run steps. After a backup restore,
  hold the Deployment at zero replicas and rerun steps 3 to 5.

  **Migrating with `podium admin migrate-to-standard`.** The command copies rows
  as the source stores them and clears the target store's record of the
  rewrite, so the rewrite runs again over the copied rows under the signing
  key that signed the source's rows: at the target's next start where the
  target is the SQLite store in the key file's directory, and otherwise
  through the reviewed `sign-stored-rows` pass against the target store, as
  the start rule states. No registry process runs on the target store while
  the command runs, so a target registry that is already running, such as one
  installed ahead of the migration, is stopped before the command's first run.
  The target registry is started, or restarted, only after a run of the
  command that exits 0. Recreate the target store empty before the command
  runs again when a run failed with the immutability error at a copied row, or
  when a registry started on the target store, or the source registry started
  on the new version, at any point after the command's first run against it
  began. On a Helm chart deployment, run the command before any chart release
  serves the target store, install or upgrade at zero replicas with
  `migration.previousImage`, and run the target's rewrite in the migrate Job,
  as the "Migration from single node" section of
  `docs/deployment/clustered.md` states.

  **Why the consumers roll with the registry.** The registry's stored-row
  admission refuses a row the rewrite has not rewritten to every
  reader, whatever binary the reader runs. For a registry-served load, an
  upgraded `podium-mcp` recomputes no content hash: it checks the delivery record the registry serves,
  and only a filesystem-source `podium sync` recomputes the content hash. A
  consumer still on the previous binary, against the upgraded registry,
  receives neither `signature` nor `raw_frontmatter`, so it fails every load
  of a rewritten row with `materialize.content_hash_mismatch`, or earlier with
  its signature refusal wherever its policy requires a signature. Loads fail
  for the consumers that have not yet rolled, between the registry's first
  start on the new binary and the last consumer rolling. A reverted consumer
  refuses each cached bucket the new binary wrote with
  `materialize.content_hash_mismatch`, or earlier with
  `materialize.signature_invalid` wherever its policy requires a signature,
  because the new binary's buckets carry no bucket-level `signature` side file
  and the previous binary checks the signature before the content hash.

  **Clearing each consumer's cache.** The caches do not repair themselves, and
  the clear applies on every binary change in either direction, on the upgrade
  and on a return to the previous binary. On an upgraded consumer a
  pre-upgrade bucket carries no per-ID delivery side files and is a cache
  miss, so no unverified record is served from it: `offline-first` and a
  reachable `always-revalidate` fetch the artifact live, `offline-only` returns
  its offline cache-miss error, and the degraded-network fallback
  surfaces `network.registry_unreachable`. The clear removes the pre-upgrade
  `raw_frontmatter` side files, which hold the IDs of parent artifacts, and the
  pre-upgrade `id@<semver>` resolution pins, which the resolution index
  keeps across a binary change and never expires. The cache directory is
  `$PODIUM_CACHE_DIR` when that variable is set and `~/.podium/cache` when it
  is not. Remove that directory wholesale, or run `podium cache prune --days 0`
  together with `rm -rf <cache dir>/.resolutions`, because prune resolves the
  same default but is age-based and skips the resolution index. Object storage
  is keyed per blob and is unaffected. A `podium sync` rewrites the
  `content_hash` of every entry in its lock file on its first run against the
  new registry. That run reports a target as changed only when the bytes of its
  materialized files change, so a `skip_if_no_changes` command is otherwise
  skipped.

  **Workspace overlays.** A workspace overlay now serves the canonical
  hash over its whole package, so an overlay skill's `content_hash` moves when
  its `SKILL.md` or one of its bundled resources changes.
- **The Helm chart's strategy rendering**: the Deployment renders
  `strategy.rollingUpdate.maxSurge` and `strategy.rollingUpdate.maxUnavailable`
  explicitly under `RollingUpdate`, 25% each by default, and omits
  `rollingUpdate` under `Recreate`, so a release installed with server-side
  apply can switch to `Recreate`. The registry pod's selector labels take
  precedence over a `podLabels` entry with the same key, which previously
  rendered a duplicate key.
- **`load_artifact` serves a delivery attestation, and the response fields
  change**: the `load_artifact` response and each
  `artifacts:batchLoad` item carry `delivery_hash`, a digest over the record the
  registry served, which for an artifact that declares `extends:` is the merged
  record, `delivery_signature`, the registry's signature over it, minted per
  response with the registry-managed key, and `artifact_revision`, the time the
  registry stored the served version. `delivery_hash` covers
  `artifact_revision`, and the entity tag does not include it. The
  `load_artifact` response also carries `extends_pin`, the parent pin the child
  resolved at ingest, present only when the caller can see the parent record.
  The response no longer carries `raw_frontmatter`, `manifest_merged`, or
  `signature`, and a merged manifest above the inline cutoff is served through
  `manifest_body_url` like any other.
  A client that read any of the removed fields reads the new ones:
  `podium-mcp`, server-source `podium sync`, and the Python and TypeScript
  SDKs recompute `delivery_hash` on every registry-served load, independent of
  `PODIUM_VERIFY_SIGNATURES` and of sensitivity, and fail a mismatch with
  `materialize.content_hash_mismatch` before they apply their signature policy
  to `delivery_signature`. Each `ok` `artifacts:batchLoad` item also carries
  `sensitivity`, absent when the artifact declares none, so a client rebuilds
  the item's delivery record from the item alone, and the SDKs return a batch
  item that fails the check with `status: "error"` while the other items load.
  `podium-mcp` now reports a fetched body that fails the fetched-body check,
  which it reported as `materialize.fetch_failed`, and a `resources_base64`
  value that is not canonical base64, which it reported as
  `materialize.invalid_base64`, as `materialize.content_hash_mismatch`.
  Server-source `podium sync` and the SDKs frame `artifact_revision` into the
  record they verify and do not compare it with an earlier value, so
  `materialize.stale_resolution` remains a `podium-mcp` refusal. The Python SDK
  reads a `large_resources` link's URL from its `presigned_url` key alone, so a
  caller-built `LoadedArtifact` link keyed `url`, or given as a bare string,
  raises `MaterializeError`. `podium verify <artifact>` verifies the delivery pair,
  and with `--signature` it verifies that envelope over the content hash. The
  `load_artifact` entity tag folds in the `extends_pin` value the caller is
  served. A captured record still verifies when it is replayed, and
  `podium-mcp` refuses a replayed record that answers a `latest` resolution
  when its artifact revision is below the mark.

  Operator actions: roll the registry and the consumers together, as the
  content-hash entry above states, because a consumer on the previous binary
  refuses every load from the upgraded registry. Configure each consumer that
  is not on a standalone registry's machine with the registry's public key in
  `PODIUM_SIGNATURE_VERIFY_KEY`, and leave `PODIUM_SIGNATURE_PROVIDER` at its
  `registry-managed` default, because the delivery signature is a
  registry-managed envelope whatever key model signed the artifact at ingest;
  `podium-mcp` refuses to start under `sigstore-keyless` with `config.invalid`.
  A registry running with `PODIUM_SIGN=none` serves each delivery record
  unsigned. A registry process signs under a rotated key from its next response
  onward; rotate the key as the "Rotating the signing key" procedure in
  `docs/deployment/operator-guide.md` states, which adds the new key to each
  consumer's set before the registry signs under it.
- **`PODIUM_SIGNATURE_VERIFY_KEY` takes a verification key set**: the variable takes one base64 Ed25519 public key or a comma-separated
  list of them, and `podium-mcp` and `podium verify` accept a delivery
  signature that verifies under any key of the set. When the variable is unset
  they read the key file's `public:` line and every `verify:` line. An entry
  that is empty or does not decode fails `podium verify`, and under a policy
  above `never` refuses the `podium-mcp` start, with
  `config.signature_provider_unavailable`, naming the variable.
- **Every registry-managed envelope carries a `key_id`**: the
  lowercase hex of the first 8 bytes of the SHA-256 digest of the signing
  public key, including an envelope `podium sign` mints. A verifier tries the
  named key first and then every other key of its set, and the `key_id` never
  on its own refuses an envelope a trusted key verifies.
- **`podium-mcp` recovers a cached delivery signature a rotation retired**: a cached record whose delivery signature fails under
  the consumer's current key set is a cache miss in `always-revalidate` and
  `offline-first`, on the revalidation match, the 304 response, the
  `offline-first` cache hit, and the degraded-network fallback. The bridge
  refetches the artifact and replaces the cached record, and when the registry
  is unreachable the load returns the cache-miss outcome for the mode and never
  delivers the failing record. An `offline-only` consumer refuses such a record
  with `materialize.signature_invalid`, so it keeps the retired key in its set,
  or clears and refills its cache in another mode, before the key leaves the
  set.
- **Hidden parents are withheld on more read surfaces**:
  `GET /v1/dependents` returns an edge only when the caller can see both of its
  endpoints, testing the parent record an `extends` edge pinned, and answers
  `200 {"edges":[]}` for a target the caller cannot see. A search result for a
  child carries no `frontmatter` block when that block still names an ancestor
  in the child's pinned chain or when the chain cannot be resolved. The
  cross-layer collision rejection names the artifact and the `extends:` remedy
  and no longer names the layer that already contributes the ID. The web UI
  draws the extends rail from the served `extends_pin`.
- **The registry signs at ingest by default, and `podium-mcp` verifies every
  load**: `PODIUM_SIGN` defaults to
  `registry-key`, and `PODIUM_SIGN=none` or `--sign none` turns ingest signing
  off. `PODIUM_SIGNATURE_PROVIDER` defaults to `registry-managed` and
  `PODIUM_VERIFY_SIGNATURES` to `always`. `podium-mcp` resolves its
  verification key set once at start, from `PODIUM_SIGNATURE_VERIFY_KEY`, one
  key or a comma-separated list, or, when that variable is unset, from the
  `public:` line and every `verify:` line of the registry key file at
  `PODIUM_SIGN_KEY_PATH` (default `~/.podium/standalone/registry-signing.key`),
  and refuses to start with `config.signature_provider_unavailable` when a
  policy above `never` resolves none. A standalone consumer on the registry's
  machine resolves the registry's own key file. A consumer of any other
  deployment sets `PODIUM_SIGNATURE_VERIFY_KEY` to the registry's public key,
  which `docs/deployment/clustered.md` shows how to extract, and a consumer of
  a registry with `PODIUM_SIGN=none` sets `PODIUM_VERIFY_SIGNATURES=never`.
  `podium verify` resolves the verification key set the same way, and
  `podium sign` takes the key file's `private:` line. Roll the registry before
  the consumers, in the window the upgrade note above states, because an
  upgraded consumer refuses every response that carries no `delivery_hash`,
  and a registry on the previous release serves none. On a signing registry,
  the stored-row admission refuses every row stored unsigned to every reader,
  so the rows are signed before the registry serves. The first start signs
  them for the SQLite store in the key file's directory. For every other store, the
  pre-start `podium-server sign-stored-rows --dry-run --include-unsigned`
  review, followed by a run with `--include-unsigned --plan-digest=<digest>`,
  signs them, as the upgrade note states, and a start over any such store that
  holds rows is refused in either signing mode until that run records
  completion. A registry with signing on and no `PODIUM_SIGN_KEY_PATH` refuses to start unless its
  store is the SQLite store beside the default key. The Helm chart requires
  `signing.secretName` naming a Secret that holds the key file, unless
  `signing.mode=none`, and `docker-compose.yml` pins `PODIUM_SIGN: "none"`.
  The standalone bootstrap no longer writes `defaults.verify_signatures: never`
  into `~/.podium/sync.yaml`, and no start removes that line from a machine an
  earlier release wrote it on. Such a machine keeps verifying no delivery
  signature, also when it is later pointed at another registry, until the line
  is removed;
  `podium-mcp` announces a `never` that a `sync.yaml` file supplied with a
  startup line naming the file. `defaults.verify_signatures` resolves across
  the `sync.yaml` scopes, and `podium config show` reports it.
  Server-source `podium sync` resolves its policy and verification key set by
  the `podium-mcp` rules and defaults and reads no `PODIUM_SIGNATURE_PROVIDER`,
  so a sync against a remote registry with no key material exits with status 2
  and `config.signature_provider_unavailable`, and a keyed sync against a
  registry that serves no `delivery_signature` fails with
  `materialize.signature_missing`. A standalone sync on the registry's machine
  resolves the registry's key file with no setup. The Python SDK takes the
  `verify_signatures` and `verify_keys` arguments, and the TypeScript SDK takes
  the `verifySignatures` and `verifyKeys` options. Each SDK defaults to
  `always` only when a verification key is configured, and otherwise to
  `never`. The Python SDK verifies signatures through the `podium-sdk[verify]`
  extra, which installs `cryptography`. Roll the registry before its SDK
  consumers, because a registry on the previous release serves no batch
  `sensitivity`, and a batch item for an artifact that declares one then fails
  with `materialize.content_hash_mismatch`.
- **The registry admits each stored row before it serves the row's content**: a full `load_artifact` and each `artifacts:batchLoad` item recompute
  the row's content hash, check each bundled resource's stored hash and size
  against its bytes, and, on a signing registry, verify the stored signature,
  for every row of the artifact's `extends:` chain. A row that fails is refused
  to every reader, `podium sync` and the SDKs included, with
  `materialize.content_hash_mismatch`, `materialize.signature_invalid`, or
  `materialize.signature_missing`, so on a signing registry a row altered in
  the store is refused whatever the consumer's policy. A refused
  `load_artifact` is returned as HTTP 500, and a refused `artifacts:batchLoad`
  item as an error envelope inside the 200 batch response. Each refusal is not
  retryable and carries a `suggested_action` naming the operator's repair.
  Turning signing on after the upgrade makes every row stored unsigned
  unloadable until a `sign-stored-rows --include-unsigned --dry-run` review
  and a `--include-unsigned --plan-digest=<digest>` run sign it, or a new
  version of it is ingested. During an object-storage outage a full load is
  refused with `registry.unavailable` when any row of the artifact's
  `extends:` chain, parents included, holds an object-held body, while a HEAD
  revalidation and a matching conditional GET still answer from the stored
  content hash.
- **`artifacts:batchLoad` returns small resources inline**: on a
  deployment with an object store, an item carries each bundled resource at or
  below the 256 KB inline cutoff in the reference's `inline` field,
  base64-encoded with `inline_base64` when it is binary, where it carried a
  `presigned_url`. A client that reads only `presigned_url` must read `inline`
  as well. The Python and TypeScript SDKs already do.
- **`replaced_by` on every load**: on a SQLite or Postgres store,
  `load_artifact` and each `artifacts:batchLoad` item return an artifact's
  declared `replaced_by` whether or not the artifact is deprecated, where they
  returned it only for a deprecated artifact, which matches the in-memory
  store.
- `podium layer reingest` reports the ingest outcome in its exit status. It
  exits 1 when the cycle dropped at least one artifact, which covers a
  same-version content conflict, a lint failure, and a rejection such as the
  public-mode sensitivity floor or a cross-layer collision, and it exits 0
  otherwise. On a cycle the registry answers 200, each conflicted and each
  rejected artifact is printed on standard error with its identifier, its error
  code, and its reason, including on a cycle that accepted nothing, where the
  command previously printed the response body to standard output and exited 0.
  A lint drop is reported as the number of diagnostics the cycle raised, and
  `podium lint` against the source names the artifacts behind them. A
  non-blocking advisory and a failed embedding call are reported without
  changing the exit status. A pipeline that gates on this command's exit status
  will now fail a reingest that lost work; pre-1.0, no flag restores the
  previous behavior.
- Under the `trusted-headers` identity provider, a layer's `groups:` filter is
  satisfied by the `X-Podium-User-Groups` value alone. The registry no longer
  expands a `groups:` filter against the directory pushed to the SCIM receiver
  under that provider. This is backward-incompatible and lands in a MINOR bump,
  which the pre-1.0 policy permits: a caller whose access rested on a
  SCIM-pushed membership loses it, and the operator provisions that membership
  at the gateway or moves the deployment to `oidc-jwt`.
- When the SCIM receiver is mounted, which `PODIUM_SCIM_TOKENS` controls, the
  registry reports the configuration at startup with the line
  `SCIM group expansion in layer visibility: <bool> (identity provider "<name>")`.
  A registry that mounts no receiver writes no such line.
- `GET /v1/admin/show-effective` reports
  `user matches layer.groups through the SCIM directory` for a layer admitted
  through the SCIM-pushed directory, which is distinct from
  `user matches layer.users or layer.groups` for one admitted on the caller's
  own group claim.
- The SCIM receiver keeps its mount on every identity provider. Setting
  `PODIUM_SCIM_TOKENS` mounts the endpoint, and the receiver accepts, persists,
  and serves pushes as before.
- A non-empty `PODIUM_IDP_GROUP_MAPPING` that does not resolve to a group
  mapping table fails startup with `config.invalid_idp_group_mapping`, under
  every identity provider. This covers a value carrying an entry without a `=`
  or with an empty name on either side, and a value of separators or whitespace
  alone. The registry previously logged the parse failure, dropped the whole
  table, and started, so every group claim value reached layer visibility
  unmapped. A deployment whose setting carries a typo now refuses to start where
  it previously started with no mapping, which is backward-incompatible and
  lands in a MINOR bump. An unset or empty value still configures no table and
  startup proceeds. Pre-1.0, no flag, environment variable, or configuration key
  restores the previous behavior.
- **Filesystem-source `podium sync` applies the collision rule**: when two registry layer directories contribute the same
  artifact ID and the higher-precedence copy declares no `extends:` on that ID,
  sync drops the higher-precedence copy and materializes the lower-precedence
  one. That is the copy `podium serve --standalone --layer-path` serves on the
  same directory. Sync prints `rejected: <id> (ingest.collision): <reason>` on
  standard error for each dropped artifact, materializes every other artifact,
  writes the lock file without the dropped artifact, and exits 1. `--dry-run`
  reports the drop and exits 1. A `--config` target that dropped an artifact
  counts as a failed target, including a `kind: workspace` target under
  `--check`. `podium sync --watch` exits 1 on interrupt when any cycle it
  reported dropped an artifact, and `podium sync override` reports the drops of
  its re-materialization and exits 1. A sync that previously kept the
  higher-precedence copy and exited 0 now keeps the lower-precedence copy and
  exits 1. To keep overriding the lower copy, declare `extends: <id>` on the
  higher copy. A server-source `podium sync` and the workspace overlay are
  unchanged. This is a backward-incompatible change and lands in a MINOR bump.
  No flag restores the previous behavior.
- **SCIM store refusal**: a non-empty `PODIUM_SCIM_STORE_PATH`
  that the registry cannot read for a reason other than the file's absence, a
  non-empty file that does not parse as the directory document, a parent
  directory the registry cannot create, and a parent directory in which it
  cannot create a file each refuse startup with `config.scim_store_unavailable`.
  The refusal applies under every identity provider and whether or not
  `PODIUM_SCIM_TOKENS` mounts the receiver. A missing file and an empty file
  still load as an empty directory. Previously a read or parse failure logged
  `warning: SCIM persistence disabled` and kept the directory in memory, and an
  unwritable directory surfaced only on the first push. In both cases pushed
  records were lost on restart.
- **Audit anchor key refusals**: with
  `PODIUM_AUDIT_ANCHOR_INTERVAL_SECONDS` above 0 and a file audit sink, an
  anchor key file that cannot be read, parsed, or generated refuses startup with
  `config.audit_anchor_key_unavailable`. Previously it logged a warning and the
  registry ran unanchored. While registry signing is on (`PODIUM_SIGN` or
  `podium serve --sign` resolves to `registry-key`), an anchor public key equal
  to the registry signing key or one of its `verify:` keys refuses startup with
  `config.audit_anchor_key_shared`, which names the `key_id`. Previously that
  configuration started with no warning. With the interval at 0, the registry
  does not read the anchor key.
- **Audit sink refusal while anchoring**: with
  `PODIUM_AUDIT_ANCHOR_INTERVAL_SECONDS` above 0, a file `PODIUM_AUDIT_LOG_PATH`
  that the registry cannot open refuses startup with
  `config.audit_sink_unavailable`. Previously the registry logged
  `warning: audit sink disabled` and ran with no audit sink and no anchoring. An
  `http(s)` value still disables anchoring with a warning, and with the interval
  at 0 an unopenable file sink is still logged and the registry starts. The
  warning text is now `warning: audit sink disabled: <cause>`. A deployment
  carrying one of the configurations this entry, the audit anchor key entry, or
  the SCIM store entry describes stops booting after the upgrade. This is a
  backward-incompatible change and lands in a MINOR bump. No flag, environment
  variable, or configuration key restores the in-memory SCIM fallback or the
  unanchored start.
- **Every harness adapter derives the skill `compatibility` field**: when a skill's `SKILL.md` omits `compatibility`, the Cursor,
  Codex, Gemini, OpenCode, and Pi adapters and the Claude, Codex, Cursor, Pi,
  and Hermes marketplace emitters now derive it from `runtime_requirements` and
  `sandbox_profile`, as the Claude Code adapter already did. An authored value
  is kept unchanged, and the `none` adapter still writes `SKILL.md` unchanged. A
  re-sync or re-publish rewrites the affected `SKILL.md` files. Lock-file
  `content_hash` values do not change, because they hash the authored artifact
  bytes rather than adapter output.
- `ingest.EventEmitter` and `Server.PublishEvent` take a `core.EventScope`
  that names the event's tenant, its layers, the artifact ID or domain path,
  and, on a `layer.config_changed`, the layer's visibility before the change.
  Every caller is updated, and no compatibility form remains.
- **The Sigstore-keyless envelope carries its log proof and a timestamp**: the top-level `log_index` is replaced by a `tlog` object with
  `log_index`, `body`, `hashes`, and `checkpoint`, and a `timestamp` field
  carries an RFC 3161 token. Envelopes from earlier releases are refused.
- **`podium sign --provider sigstore-keyless` uses Rekor v2 and a timestamp
  authority**: `PODIUM_SIGSTORE_FULCIO_URL`,
  `PODIUM_SIGSTORE_REKOR_URL`, and the new `PODIUM_SIGSTORE_TSA_URL` default to
  the Sigstore public-good instances, and a Rekor v1 URL fails the signing.
- **The Sigstore trust root is `trusted_root.json`**:
  `PODIUM_SIGSTORE_TRUSTED_ROOT_FILE` names Sigstore's `trusted_root.json`, and
  its certificate authorities, transparency-log keys, and timestamp authorities
  apply only within their validity windows.
- A tenant quota value of zero for `search_qps`, `materialize_rate`, or
  `audit_volume_per_day` selects the deployment default, where the
  v0.4.0 specification and the `podium admin tenant` flag help described zero
  as no limit. The deployment default comes from `PODIUM_QUOTA_SEARCH_QPS`,
  `PODIUM_QUOTA_MATERIALIZE_RATE`, or `PODIUM_QUOTA_AUDIT_VOLUME_PER_DAY`, so a
  tenant set to 0 is throttled whenever the matching variable is positive. Set
  the tenant value to a negative number to exempt that tenant. A single-tenant
  registry keeps its limits from these variables and does not read its tenant
  record's values for these budgets. On a multi-tenant registry, requests that
  resolve to no tenant share one budget at the deployment defaults.

- On a multi-tenant registry, a tenant's positive `max_user_layers` is now
  enforced ahead of `PODIUM_MAX_USER_LAYERS`, in the same order
  as the search QPS, materialization rate, and audit-volume budgets.
  `PODIUM_MAX_USER_LAYERS` applies to every tenant whose value is zero, and a
  negative tenant value disables the cap. A deployment that relied on the
  variable to override larger tenant values sets those tenants'
  `max_user_layers` to 0, or to the intended cap, with `podium admin tenant
  update`. A single-tenant registry still reads its stored tenant record for
  this cap, unlike the three rate budgets. When that record holds a non-zero
  `max_user_layers`, the record's value now applies ahead of
  `PODIUM_MAX_USER_LAYERS`. `/v1/admin/tenants` is unavailable on a
  single-tenant registry, so the operator cannot change that value there.

### Removed

- **`PODIUM_SIGNATURE_KEY_ID`**: `podium-mcp` and
  `podium verify` no longer read the variable, because the consumer's
  verification key set decides which envelopes it accepts. Remove it from a
  consumer's configuration; a value left in place is ignored.

- **`PODIUM_VERIFY_SIGNATURES=medium-and-above`**: the policy takes
  `never` or `always`, and no value reads an artifact's `sensitivity`. A
  consumer configured with `medium-and-above`, in the environment or in
  `defaults.verify_signatures` in `sync.yaml`, refuses to start with a message
  naming `never` and `always`. Pick `always`, or `never` against a registry
  running with `PODIUM_SIGN=none`, because on a signing registry the stored-row
  admission refuses every row stored unsigned to every reader whatever the
  consumer's policy.

- **The MCP server's startup cache warm-up**: `podium-mcp` no longer
  calls `/v1/artifacts:batchLoad` at startup, and it no longer reads
  `PODIUM_PREFETCH` or the `prefetch` configuration key. Remove both from a
  consumer's configuration; a value left in place is ignored.

- **`DeviceCodeRequired`** from the Python SDK. No code raised it.
  Catch `DeviceCodeError` instead.

- **The `harness` argument of `load_artifacts` and `loadArtifacts`, and the
  `harness` field of `POST /v1/artifacts:batchLoad`**: the registry
  never read the field and runs no harness adapter, so every `ok` item
  already carried the canonical manifest. Remove the argument from calls.
  Python raises `TypeError` when `harness=` is passed. TypeScript rejects
  `harness` in an options object literal at compile time, and `loadArtifacts`
  never sends the key. The registry decodes the request body as it decodes
  every other JSON body, so a `harness` key that an older SDK still sends is
  ignored.

- **`PODIUM_SIGSTORE_TRUST_ROOT_PEM_FILE`**. It is no longer read. Set
  `PODIUM_SIGSTORE_TRUSTED_ROOT_FILE` instead.

- **`podium-mcp` no longer accepts
  `PODIUM_SIGNATURE_PROVIDER=sigstore-keyless`**: the start refuses with
  `config.invalid`, naming `registry-managed`. Every delivery signature is
  registry-managed, so the provider verified no load, and it accepted
  a keyless envelope from any OIDC identity. `podium sign` and `podium verify`
  keep `sigstore-keyless`.
- **`server.WithTenant`**: the `pkg/registry/server` option is
  removed from the library API. The registry resolves the tenant per request
  and per event, so the option has no replacement.

### Documentation

- HTTP API reference: layer tenant selection, the tenant-qualified webhook
  route, tenant-scoped erasure on a multi-tenant registry, the per-tenant `manage_any_layer`
  posture member, and the change-event stream's delivery of public-layer events
  to a caller with no verified subject.
- Deployment pages: the per-tenant layer model, the tenant-qualified webhook
  URL, and the pre-release layer rows left in the default tenant.
- **Embedding-model switch on managed vector backends**: per-row model
  versioning, query-time model filtering, and the stale-row purge apply to the
  collocated stores, pgvector and sqlite-vec. The vector-backends page gives the
  fresh-index procedure for Pinecone, Weaviate, and Qdrant and describes query
  results during the re-embed, and the operator guide links to it.
- The specification's configuration reference gains a row for `PODIUM_IDP_GROUP_MAPPING`, giving its syntax, its
  absence from the config file, the pass-through of a claim value with no entry,
  and the startup failure. The specification's identity section names the variable as the source of the
  `IdpGroupMapping` table and names `config.invalid_idp_group_mapping`.
- The Codex rows of `docs/consuming/configure-your-harness.md` name the artifact
  ID as the key Podium reconciles a `.codex/config.toml` entry by. The hook row
  previously named the native event, which selects the TOML table the entry
  lands in rather than identifying the entry, so a reader could expect two hook
  artifacts on one event to merge into a single entry. Each artifact keeps its
  own marker block, and the `mcp-server` row states the matching consequence for
  a name already present in the file.
- The specification's configuration reference now states the `registry.yaml` lookup. The registry reads the file
  that `PODIUM_CONFIG_FILE` names, and reads `~/.podium/registry.yaml` when the
  variable is unset. `podium serve --config <path>` sets the variable for the
  process. The spec no longer names `/etc/podium/registry.yaml`, which no code
  reads. The CLI reference gains a `PODIUM_CONFIG_FILE` row.
- The specification's layer and versioning sections now state that an `extends:` child picks up a newer parent
  when it is published at a new `version:`, and that a re-ingest of a stored
  child version's unchanged bytes is idempotent and keeps the stored pin and
  folded fields. This corrects the spec text and changes no behavior.
- The specification's MCP server configuration, the CLI reference, and `docs/authoring/bundled-resources.md` list the
  runtime-gate variables `podium-mcp` reads: `PODIUM_HOST_PYTHON`,
  `PODIUM_HOST_NODE`, `PODIUM_HOST_PACKAGES`,
  `PODIUM_ENFORCE_RUNTIME_REQUIREMENTS`, and
  `PODIUM_IGNORE_RUNTIME_REQUIREMENTS`.
- The specification's configuration reference gains rows for `PODIUM_SCIM_TOKENS` and `PODIUM_SCIM_STORE_PATH` and an
  Audit anchoring table for `PODIUM_AUDIT_LOG_PATH`,
  `PODIUM_AUDIT_ANCHOR_INTERVAL_SECONDS`, and `PODIUM_AUDIT_SIGNING_KEY_PATH`.
  The specification states how the SCIM receiver is mounted and persisted, and
  specifies local chain-head anchoring and the key-separation rule.
  `docs/reference/cli.md` and `docs/reference/error-codes.md` list the variables
  and the new codes.
- The specification's `sync.yaml` section defines the variables Podium injects into a `kind: workspace` target's
  workflow: `$PODIUM_WORKDIR`, the absolute target directory;
  `$PODIUM_TARGET_ID`, the target entry's `id`; and `$PODIUM_REGISTRY`, the
  registry source. The `publish` phase also receives `$PODIUM_CHANGED`, and
  each `on_error` list receives the variables of its phase. A workspace
  workflow runs no command under `--dry-run` or `--check`. The specification's publishing section and
  `docs/consuming/publishing.md` describe `$PODIUM_REGISTRY` as a URL or a
  filesystem path. The variable names and phases are unchanged; the Fixed entry
  above records the registry-source precedence change.
- The specification names the flagless `podium admin reembed` as the full re-embed pass, in
  place of an `--all` flag the CLI never had.
- The specification states the change-event stream visibility rule, and its
  layer, layer API, and watch sections point to it. Its webhook section states that the receiver fan-out applies no layer
  visibility filter and that, within the event's tenant, a receiver's event
  filter is the only narrowing applied to it. `docs/consuming/configure-your-harness.md` no longer states
  that the stream applies no per-caller filtering, and
  `docs/reference/http-api.md` describes the filtered stream and the receiver
  delivery scope.
- The specification's quota section states which tenant each search, load, and audit event is charged to,
  how unrouted requests are charged, and how a tenant value relates to the
  deployment default. The specification's configuration reference documents `PODIUM_QUOTA_SEARCH_QPS`,
  `PODIUM_QUOTA_MATERIALIZE_RATE`, and `PODIUM_QUOTA_AUDIT_VOLUME_PER_DAY`.
  `docs/reference/http-api.md`, `docs/reference/cli.md` (the `podium quota`
  description, the `podium admin tenant` flag table, and the
  environment-variable table), `docs/reference/error-codes.md`, and
  `docs/deployment/clustered.md` follow, and the `podium admin tenant` flag help
  in `cmd/podium/admin_tenant.go` states the same zero and negative rule.

- The specification's bulk-load section states how each bulk-load item is charged and reported, its quota section names
  the bulk load as a materialization charge site and states the user-layer cap
  order, and its configuration reference documents `PODIUM_MAX_USER_LAYERS` and states in the
  `PODIUM_QUOTA_MATERIALIZE_RATE` row that an over-limit bulk-load item is
  reported inside the batch's 200 response. `docs/reference/http-api.md`,
  `docs/consuming/custom-via-sdk.md`, `docs/reference/error-codes.md`,
  `docs/reference/cli.md` (the `--max-user-layers` row, the
  `PODIUM_QUOTA_MATERIALIZE_RATE` environment row, and the new
  `PODIUM_MAX_USER_LAYERS` environment row), and `docs/deployment/clustered.md`
  follow, and the `podium admin tenant` flag help states the cap's zero and
  negative rule.
- The specification states the delivery verification procedure every consumer follows,
  from the JSON rule and the exact-name members through canonical base64, the
  byte-compared resource paths, the record framing, and the fetched-body check,
  and it states the registry-managed envelope format.
  `docs/reference/http-api.md` gains a "Verifying a response" section with the
  procedure and the envelope format, `docs/reference/cli.md` describes the
  delivery check in server-source `podium sync`, and
  `docs/consuming/custom-via-sdk.md` gains a "Delivery verification" section
  for the SDKs.

## [0.4.0] - 2026-09-05

This release tightens authorization on the layer surface and fixes the
control-plane JSON field names. Registering a layer that names a filesystem path
on the registry host now requires the tenant administrator role, ingest is
confined to the directory a layer's path resolves to, and `GET /v1/layers`
reports only what the calling identity may read. A patch that asserts an owner
or a visibility field is now applied or refused rather than silently discarded,
and an admin-defined layer's visibility can be narrowed as well as widened. The
control-plane records that reached the wire under their Go field names now carry
the snake_case names the specification fixes. The bundled web UI is replaced by
an application covering the domain browser, search, the artifact viewer, and the
layer panel, and the registry acts as the OAuth client for a browser sign-in
flow. Runtime signing keys are read from operator configuration rather than
registered over HTTP, which closes a path to identity forgery.

Several of these are backward-incompatible and land in this MINOR bump, which
the pre-1.0 policy permits. A client reading a layer, receiver, quota, or admin
response by its Go field name must be updated, a reverse-proxy rule or bookmark
naming the web UI's `/ui/` path must be changed to `/app/`, a deployment running
`injected-session-token` must write its runtime keys to
`PODIUM_RUNTIME_KEYS_PATH` before the registry will start, and a deployment
where a non-administrator registers `local` layers must grant those callers the
tenant administrator role or move the layers to a network Git source. A
`values.yaml` for the Helm chart must be updated for the renamed and removed
keys named below.

### Added

- **Web UI and browser sign-in**: a registry started with `--web-ui` serves an application covering the domain browser, search with the type, scope, and tag filters, the artifact viewer with the manifest body rendered as markdown and its merged frontmatter as a property table, and the layer panel with register, edit, reorder, reingest, unregister, and restore. It replaces the read-only page the flag mounted before, which covered the domain browser and a raw-text artifact view. The registry is the OAuth client for the browser: `GET /v1/ui/auth/sign-in` starts the authorization-code flow, `GET /v1/ui/auth/callback` performs the exchange server-side and returns the identity provider's token in an `HttpOnly` `__Host-podium_session` cookie, `GET /v1/ui/auth/sign-out` clears it, and `GET /v1/ui/session` reports the signed-in caller's posture. The cookie is a second accepted location for the `oidc-jwt` bearer credential, so the flow adds no credential kind and the registry stores no session state. A deployment that configures an identity provider registers its `/v1/ui/auth/callback` URL as a redirect URI with that provider. The error codes gain `auth.csrf_invalid` for a callback whose state does not match and `auth.exchange_failed` for a code exchange the provider refuses. Writes on `/v1/layers` require the caller to own the target layer or to hold the admin role, where any authenticated caller could previously patch, reingest, or unregister another caller's user-defined layer.
- **`git_provider` on a layer**: a layer names the git provider whose signature scheme verifies its inbound webhook deliveries. `POST /v1/layers` and `POST|PUT /v1/layers/update` accept `git_provider` in the request body, and a layer declared in the `registry.yaml` `layers:` block sets it under `source.git.git_provider`, beside the existing `force_push_policy`. The field was assigned nowhere before, so every inbound delivery was verified under GitHub's signature scheme and a GitLab or Bitbucket source could not be configured to deliver at all. A value that names no registered provider, and any value on a `local` source, are refused with `400 registry.invalid_argument` naming the field; an unregistered value in the declared block aborts the boot with an error naming the layer and the value. The declared key is authoritative for a declared layer, because the boot re-seeds every declared entry from the configuration, so a value set over HTTP on such a layer reverts at the next start. An empty value resolves to `github` at the point of use, so a layer stored before this change verifies as it did and no migration is required. No CLI flag sets the field.
- **`layer_capabilities` in the session posture read**: `GET /v1/ui/session` reports an object naming what the requesting caller may do on the layer operations on this deployment. It carries `manage_any_layer`, a boolean reporting whether the deployment's layer endpoints admit this caller on the admin arm, which is the arm that decides a write on a layer the caller does not own and every operation the local-source authorization rule governs. The object and its member are always present, and the member is `false` wherever the deployment determines no capability for the request. A registry started with no identity provider configured, or one started in public mode, admits every caller on that arm and reports the member as `true` there. The value is a snapshot taken when the read was answered, so an operation a client offers on the strength of it can still be refused, and the error envelope the operation's own endpoint returns remains the authority.
- **`email` in the session posture read**: `GET /v1/ui/session` reports the requesting caller's own email as the configured identity provider recorded it. The key is present only where an email resolves and is non-empty, and absent otherwise, and it belongs to the caller that asked and to no other caller. The web UI's account cluster renders that email as the signed-in reader's identity and falls back to the subject where the read carries none, so a deployment whose subject is an opaque provider identifier no longer draws a UUID there. The cluster still appears only where the read reports a subject.
- **Helm chart templates and values** (`deploy/helm/podium`): the chart renders an Ingress from `ingress.enabled` and `ingress.host`, a bundled Postgres StatefulSet and Service from `postgresql.enabled`, and a PersistentVolumeClaim for the filesystem object store from `objects.enabled`. `runtimeKeys.enabled` with `runtimeKeys.secretName` mounts the `PODIUM_RUNTIME_KEYS_PATH` key file for the `injected-session-token` identity provider. The deployment renders the S3 and filesystem object-store settings, `PODIUM_OAUTH_GROUPS_CLAIM`, `PODIUM_IDP_GROUP_MAPPING`, `PODIUM_BOOTSTRAP_ADMINS`, and `PODIUM_DEFAULT_LAYER_VISIBILITY` as environment variables, and accepts `nodeSelector`, `tolerations`, `affinity`, `podAnnotations`, `podLabels`, `extraEnv`, `service.annotations`, and a `RollingUpdate` strategy. `config.publicMode` and `config.allowPublicBind` travel together, because the chart renders a `0.0.0.0` bind for the kubelet probes and public mode refuses a non-loopback bind on its own.

### Changed

- **Runtime signing keys come from operator configuration**: `POST` and `GET /v1/admin/runtime` are removed and answer `404`. That endpoint registered a token-verification signing key under no authorization at all, and under `injected-session-token` the same key store backed the verifier, so an unauthenticated caller could install a key and then mint a token for any identity, a tenant administrator included. The registry reads its runtime public keys at startup from the file named by `PODIUM_RUNTIME_KEYS_PATH`. Under `injected-session-token` a path that is missing, unreadable, or carries no key aborts the boot with `config.runtime_keys_unavailable`. `podium admin runtime register` writes that file and requires `--keys-file`, and it calls no registry. `podium admin runtime list` is removed, because the target is a local JSON file. The evaluation stack in `docker-compose.yml` no longer selects `injected-session-token` and publishes its port on loopback. This is a backward-incompatible change and lands in a MINOR bump. No flag, environment variable, or configuration key restores the HTTP registration surface.
- **Re-embed authorization**: `POST /v1/admin/reembed` requires the per-tenant admin role and is refused on a read-only registry, which is what every sibling admin write already did. It previously checked the request method alone, so any authenticated caller could trigger a full-catalog re-embed, which bills the configured embedding provider and purges the tenant's vector rows that do not match the current model. A registry started with no identity provider configured, and one started in public mode, authenticate no caller and admit the call as before.
- **Visibility patches on an admin-defined layer**: `POST|PUT /v1/layers/update` applies each visibility member the request body carries and preserves each member the body omits, so `"public": false` withdraws that axis, `"organization": false` withdraws that one, and `"groups": []` and `"users": []` empty those lists. The endpoint previously granted on each axis and withdrew on none: a body carrying a false boolean or an empty array left the stored value in place and answered `200` with a record reporting the visibility the patch tried to replace, so an admin-defined layer's visibility could be widened and never narrowed. JSON `null` on a member is that member's empty value and withdraws on the same terms as `[]`, and an emptied list is stored as absent, so the layer object reports it as `null`. `owner` keeps its value reading: a non-empty value replaces the stored owner and an empty one leaves it. A stored record that sets no visibility field matches no visibility condition and reaches no composed view; it remains readable through `GET /v1/layers` by a caller holding the admin role, and a registry started with no identity provider configured, one started in public mode, and one started with no request-time identity verifier admit every caller as before. A layer declared in the `registry.yaml` `layers:` block is re-seeded from that block at every start, so a narrowing applied to a declared layer over HTTP reverts at the next start, on the same terms as `git_provider`. `podium layer update` builds its request body from the flags the operator set rather than from the flags holding a non-zero value, so `--public=false` and `--organization=false` express a withdrawal where the value was previously dropped; `--clear-groups` and `--clear-users` empty their member, which the repeatable `--group` and `--user` flags cannot express, and each is refused with exit 2 when combined with its repeatable flag. The web UI's Edit dialog offers a checkbox for each visibility axis and a removable token per stored group and user on an admin-defined layer, where it previously stated them as fixed. A patch that would store what the layer already holds writes no record, emits no audit event, and wakes no watcher, and it answers `200` with the unchanged layer object as before. `POST /v1/layers/reorder` compares the tenant's precedence sequence before and after the write, so a reorder naming layers in the order they already hold emits nothing; it previously emitted on any non-empty order. A webhook-secret rotation, a `force_push_policy` change, and a `git_provider` change record their `layer.config_changed` audit event and wake no `podium sync --watch` subscriber, because none of them can alter what a profile resolves. This is a backward-incompatible change and lands in a MINOR bump. No flag, environment variable, or configuration key restores the grant-only application or the unconditional emission.
- **Control-plane JSON field names**: the control-plane response records that reached the wire under their Go field names now carry the lower snake_case names the HTTP API specifies. The layer object, returned by `POST /v1/layers`, `POST|PUT /v1/layers/update`, `GET /v1/layers`, `GET /v1/layers?deleted=true`, and `POST /v1/layers/reorder`, renames `ID` to `id`, `SourceType` to `source_type`, `Repo` to `repo`, `Ref` to `ref`, `Root` to `root`, `LocalPath` to `local_path`, `Order` to `order`, `UserDefined` to `user_defined`, `Owner` to `owner`, `Public` to `public`, `Organization` to `organization`, `Groups` to `groups`, `Users` to `users`, `GitProvider` to `git_provider`, `LastIngestedRef` to `last_ingested_ref`, `CreatedAt` to `created_at`, and `DeletedAt` to `deleted_at`. `force_push_policy` and `last_ingested_at` already carried snake_case names and are unchanged. The receiver object, returned by `GET` and `POST /v1/webhooks` and by `GET` and `PUT /v1/webhooks/{id}`, renames `ID` to `id`, `URL` to `url`, `Secret` to `secret`, `EventFilter` to `event_filter`, `Disabled` to `disabled`, `FailureCount` to `failure_count`, `LastDelivery` to `last_delivery`, `LastFailure` to `last_failure`, `CreatedAt` to `created_at`, and `Debounce` to `debounce`. That rename is a projection over the stored receiver, so the operator's `PODIUM_WEBHOOK_STORE_PATH` file keeps its format and an existing file is read as it was. `GET /v1/quota` reports the limits under `limits` under the names `GET /v1/admin/tenants` already reported, renaming `StorageBytes` to `storage_bytes`, `SearchQPS` to `search_qps`, `MaterializeRate` to `materialize_rate`, `AuditVolumePerDay` to `audit_volume_per_day`, and `MaxUserLayers` to `max_user_layers`. Each element of `GET /v1/admin/show-effective`'s `layers` array renames `LayerID` to `layer_id`, `Visible` to `visible`, and `Reason` to `reason`. The bulk arm of `POST /v1/admin/reembed` renames `Total` to `total`, `Succeeded` to `succeeded`, and `Failed` to `failed`, and each failure entry renames `ArtifactID` to `artifact_id`, `Version` to `version`, and `Reason` to `reason`; the endpoint's single-artifact arm was already lowercase and is unchanged. The layer object no longer carries the tenant identifier, which was the registry's own stored tenant repeated on every record of a read that is not admin-gated, and the receiver object no longer carries its `TenantID` for the same reason. `GET /v1/quota`'s top-level `tenant_id` and the `id` of each element of `GET /v1/admin/tenants` name the tenant that is the record's own subject and are unchanged. The receiver object's `debounce` is now the duration string the request body accepts, so a receiver created with `"debounce": "60s"` reads back as `"1m0s"` and that value can be sent to `PUT /v1/webhooks/{id}` without conversion, where the member was a nanosecond integer no request accepts; it is omitted on a receiver that sets no window. A read is not replayed whole, because `secret` is reported masked as `***` and the update stores whatever secret the body names, so a replayed read would overwrite the receiver's secret with the mask. The receiver object's `created_at`, `last_delivery`, and `last_failure` are emitted in UTC, where a registry process running in a non-UTC zone emitted them with that zone's offset. The layer object's `created_at` is emitted in UTC on a Postgres deployment whose session time zone is not UTC, where the driver returned it in the session zone and the standard and standalone deployments reported the same field in two forms. This is a backward-incompatible change and lands in a MINOR bump. No flag, environment variable, configuration key, or content negotiation restores the Go-cased keys. A client reading any of these bodies by its Go field name must be updated to the name above.
- **Admin-only registration fields**: `POST /v1/layers` refuses a registration that asserts `owner`, `public`, `organization`, `groups`, or `users` from a caller the admin arm does not admit, with `403 auth.forbidden` carrying `details.constraint: "admin_only_fields"` and a message naming the asserted fields. Such a registration previously discarded the assertion, stored the layer as user-defined with the implicit `users: [<registrant>]` visibility, and answered `201`. A field is asserted by its value rather than by its presence: `public` or `organization` set to true, a non-empty `groups` or `users`, and an `owner` naming a subject other than the caller's own. A false boolean, an empty array, an empty string, and an `owner` naming the caller's own subject assert nothing, so a registration that asserts none of the fields is unaffected and still answers `201`. The rule keys on the caller's admin arm rather than on the resolved layer class, so it reaches a re-registration of a stored layer the caller owns on the same terms, and a registry started with no identity provider configured, or one started in public mode, admits every caller on that arm and refuses nothing. Where a registration is on both this rule's arm and the local-source authorization rule's arm, the local-source refusal is the one returned. Operators should note that automation registering a layer as a non-admin with `--public`, `--organization`, `--group`, `--user`, or `--user-defined --owner` naming another subject exited `0` on a registration that applied none of it and now fails with a non-zero exit and that envelope. The registration succeeds once the caller holds the tenant `admin` role, or once the flag is dropped. This is a backward-incompatible change and lands in a MINOR bump. No flag, configuration key, or environment variable restores the discard.
- **Local-source layer authorization**: registering a layer that names a filesystem path on the registry host, patching a stored layer's filesystem path, restoring such a layer, and reingesting one now require the tenant `admin` role. Any other caller is refused with `403 auth.forbidden` carrying `details.constraint: "local_source"`, and the refusal names no filesystem path. A `git` source whose repository string resolves to go-git's file transport names a repository path on the registry host, so it is on the same arm and a non-admin registering one is refused; a repository string naming a network endpoint is not. The classification fails closed: a repository string the registry cannot place as a network endpoint is treated as naming a host path and is on the same arm, so a stored `git` layer whose repository string go-git rejects is refused for a non-admin on register, restore, reingest, and every inbound webhook delivery until an admin takes it or its repository string is corrected to a network endpoint. A `git` source is classified on its repository string alone, so a filesystem path stored beside one places nothing on the arm. `unregister` and `reorder` name no path and are unaffected. An inbound webhook delivery triggers a reingest and takes the same arm, so on a registry that authenticates its callers a delivery to a `git` layer whose repository string names a path on the registry host is refused. A delivery to a `local` layer is rejected earlier, with `400 registry.invalid_argument`, because the webhook path accepts a `git` source alone. A registry started with no identity provider configured, or one started in public mode, authenticates no caller, so no caller holds the admin role and every operation the rule governs is admitted there as before. The default is closed: a deployment where a non-admin registers `local` layers today must grant those callers the tenant `admin` role (`PODIUM_BOOTSTRAP_ADMINS` or a per-tenant grant), or move those layers to a `git` source over a network transport, or have an admin register and reingest them. This is a backward-incompatible change and lands in a MINOR bump. No flag, configuration key, or environment variable restores the prior behavior.
- **Layer panel controls**: the web UI renders a control that would take a layer write only where the caller's reported capabilities and the target layer's own fields admit it. A control the prediction refuses is absent rather than disabled, and a control it admits is still disabled by the read-only marker as before. The reordering affordance is the exception: a move names every layer in the moved row's class block and the registry refuses the request whole, so the handles stay present and disabled and the label names the reason, `Precedence — reordering these layers requires the administrator role`. The registry remains the authority, so a refusal the panel could not predict is still reported as the endpoint's error envelope.
- **A set of accepted audiences**: `PODIUM_OAUTH_AUDIENCE` and the config-file key `identity_provider.audience` configure a set of audience values the registry answers to rather than a single value. The environment variable takes a comma-separated list, and the config-file key takes a string or a list of strings; a string is one audience verbatim and is not split on any separator. Entries are trimmed, blank entries are dropped, and repeated entries are collapsed keeping the first occurrence. A token is accepted when its `aud` claim carries at least one configured value, under `oidc-jwt` and under `injected-session-token` alike, and a caller admitted under any configured value has the same effective view, the same grants, and the same audit identity. A token carrying no `aud`, an empty `aud` list, or an `aud` that is the empty string is still rejected, and a setting that resolves to no entry still fails startup with `config.oidc_jwt_audience_unset` or `config.injected_token_audience_unset`. The first configured value is canonical and is the audience the browser sign-in redirect asks the identity provider for, so a deployment enabling that flow lists the value its browser client is issued first. The `oidc-jwt` startup log now names the accepted audiences beside the accepted issuers. `podium config show --server` reports the set joined with commas under `oauth_audience` and attributes the row to `PODIUM_OAUTH_AUDIENCE` when the environment variable set it and to `registry.yaml` otherwise, where it previously reported `default`. A registry configured with one audience behaves as it did.
- **`--local` usage strings**: the `--local` flag help on `podium layer register` and `podium layer update` names the administrator role the registry now requires for a filesystem path.
- **Helm chart defaults** (`deploy/helm/podium`): three defaults each stopped a `helm install` on their own. `config.identityProvider.type` defaulted to `oauth-device-code`, which the registry refuses at startup with `config.identity_provider_unverified`, and is now `oidc-jwt`. `config.embeddingProvider.type` defaulted to `openai`, which exits without `OPENAI_API_KEY`, and is now `none` with hybrid search as an opt-in. `config.bind` was declared and rendered by no template, so the registry kept its loopback bind and the kubelet probes could not reach the pod; it is rendered as `PODIUM_BIND`. `config.identityProvider.authorizationEndpoint` is renamed to `config.identityProvider.issuer`, which is the key `oidc-jwt` reads, and `config.identityProvider.audience` defaults to empty so a value supplied through `existingSecret` is not overridden by a placeholder. The `config.discovery.*` values were reachable by no route, because discovery is config-file-only and this chart renders no ConfigMap, and the inert `ingress:` and `serviceMonitor:` value blocks are removed. `envFrom` renders only when `existingSecret` names a secret, where an empty value previously produced a manifest the API server rejects. A `values.yaml` naming the removed or renamed keys must be updated.
- **Web UI path**: the bundled web UI is served at `/app/` instead of `/ui/`, and a registry started with `--web-ui` redirects `GET /` to it. `/ui/` is no longer served and no alias replaces it, so a reverse-proxy rule or a bookmark naming the old path must be updated. The browser-flow routes are unchanged: `/v1/ui/auth/sign-in`, `/v1/ui/auth/callback`, `/v1/ui/auth/sign-out`, and `/v1/ui/session` keep their paths, so no identity-provider client configuration and no registered redirect URI changes. A registry started without `--web-ui` answers `GET /` exactly as before.

### Fixed

- **Owner and visibility patches on a user-defined layer**: `POST|PUT /v1/layers/update` refuses a patch that asserts `owner`, `public`, `organization`, `groups`, or `users` against a stored user-defined layer, with `400 registry.invalid_argument` carrying `details.constraint: "immutable_visibility"` and a message naming the asserted fields. Such a patch previously discarded the assertion, left the stored record's owner and visibility unchanged, and answered `200`, so a caller was told a widening applied that never did. A field is asserted by the value the patch would store rather than by its presence: `public` or `organization` set to true, a non-empty `groups`, a `users` differing from the layer's stored `users`, and an `owner` naming a subject other than the layer's stored owner each assert the field. A member asserts when the value the patch would store differs from the stored one, so an absent member, a false boolean, an empty `groups`, an empty string, and a restatement assert nothing while emptying a stored `users` asserts and is refused, and a client that reads a layer object and sends it back verbatim is still admitted; the layer object carries `owner` and `users` on every layer, and a stored user-defined layer holds `users: [<owner>]`. The comparison against a stored value is exact, element for element and byte for byte, so a value differing only in element order or in surrounding whitespace asserts the field. The rule reads the stored layer's class rather than the requesting caller, so it binds every caller the layer write rule authorizes, a tenant admin included, and a registry started with no identity provider configured and one started in public mode refuse on the same terms. The refusal rejects the whole request: a `rotate_webhook_secret` carried in the same body mints no secret, no other field the same body carries is applied, no record is written, and no audit event is emitted. A patch the layer write rule or the local-source rule refuses keeps its own `auth.forbidden` envelope, because this rule is evaluated after both. An administrator who needs the layer visible more widely re-registers its ID through `POST /v1/layers` as an admin-defined layer carrying the visibility they declare; that re-registration replaces the stored record, so the registration time becomes the time of the re-registration, the order is recomputed at the tail of the layer list, `last_ingested_ref` and `last_ingested_at` are emptied, a `git` source is issued a new inbound webhook secret that must be registered at the Git host, and the former owner regains a slot against the per-identity user-defined layer cap. A request that received `200` before receives `400` after, which reaches `podium layer update --owner`, `--group`, and `--user`, and `--public` and `--organization` where the flag is set true, against a user-defined layer, and an operator on a deployment with no identity provider who corrected an `--owner` typo that way now reads the refusal and re-registers instead. This is a backward-incompatible change and lands in a MINOR bump. No flag, environment variable, or configuration key restores the discard.
- **Unconfined local layer path**: no authorization governed the filesystem path a layer named, so an authenticated non-admin could register a layer pointing at any directory readable by the registry process and have its contents ingested and served back. The local-source authorization rule above closes that path, and the ingest confinement below bounds what a layer that is admitted may read.
- **Ingest reads through a symbolic link leaving the layer root**: an ingest that reads a layer's configured filesystem path as a directory now reads only within the directory that path resolves to, whichever caller declared the layer and in every deployment mode, including a layer the operator declares in the registry's own configuration. The confinement is not configurable. A relative symbolic link that resolves within the directory is read. A symbolic link whose target is written as an absolute path is refused whatever it resolves to, including a target inside the same layer, and such a link is repaired by rewriting it with a relative target. A read the ingest requires and cannot satisfy fails that layer's whole ingest, which reports `ingest.source_unreachable`, so no artifact and no bundled resource from that snapshot is accepted while the artifacts served before the refusal stay in place until the layer is restructured. A `DOMAIN.md` the refused cycle read before the failing read is still committed, and it emits its `domain.published` event only where that file was added or changed since the previous ingest, so a cycle the confinement refuses repeatedly over an unchanged domain emits no further event.
- **Layer list visibility**: `GET /v1/layers` reports what the calling identity may read, on both the live and the `?deleted=true` arm, and the reorder response reports the same set. A caller holding the tenant `admin` role still receives the tenant's whole layer list. Any other authenticated caller receives the layers visible to that identity. A caller the registry resolves as anonymous receives an empty list, and a caller whose credential fails verification is refused with the same `auth.token_expired`, `auth.untrusted_token`, or `auth.untrusted_runtime` envelope the registry's other routes already answer for that credential. A layer outside that set is absent from the response rather than refused, and no error code reports the narrowing. A registry started with no identity provider configured, and one started in public mode, return the whole layer list to every caller as before. On upgrade, a signed-in non-admin sees fewer rows in `podium layer list` and in the web UI layer panel, and an unauthenticated caller against a registry that configures an identity provider sees none. A caller presenting a stale or forged token to `GET /v1/layers` now receives that refusal where it previously received the full list, and the same caller receives it from `POST /v1/layers/reorder` in place of the `403 auth.forbidden` the write gate answered before, because the registry now reports that it could not verify the credential before it evaluates whether that caller may write.
- **Search over an `extends:` child**: an artifact that inherited `description`, `tags`, `sensitivity`, or `search_visibility` from its parent was indexed and filtered under its own authored values, so `search_artifacts` could not find it by the description `load_artifact` served for it. Ingest now folds the pinned parent into those four indexed columns, and a search result carries the resolved sensitivity.
- **Parent disclosure in a search result**: the `frontmatter` block of a `search_artifacts` result carried the child's `extends:` line, which names a parent the caller may not be able to see. The key is now removed before the block is returned, and the block is empty when the stored frontmatter cannot be decoded.
- **Public-mode sensitivity floor over an inherited value**: a registry in public mode evaluated the floor against the sensitivity an artifact declared itself. An artifact declaring `extends:` and no `sensitivity:` was admitted and then stored at the parent's level, which is the level the floor refuses. The floor is now evaluated again on the inherited value, and such an artifact is rejected with `ingest.public_mode_rejects_sensitive`.
- **`podium sync --watch` against an authenticating registry**: the watcher built its `/v1/events` subscription with no `Authorization` header while the one-shot fetch attached the caller's token, and `/v1/events` is not exempt from identity verification, so a registry configuring an identity provider answered `401` and the watcher reconnected every 500ms without ever triggering a run. The non-2xx response returned silently into the reconnect loop, which made a rejected subscription indistinguishable from an idle one. The subscription carries the caller's bearer token, and a non-2xx subscription response logs its status.
- **`layer.config_changed` reached no subscriber**: `podium sync --watch` subscribes to `artifact.published`, `artifact.deprecated`, and `layer.config_changed`, and nothing published the third. The layer endpoint recorded the audit event on register, unregister, and reorder and stopped there, so an administrative layer change left every watcher serving a stale profile until an unrelated artifact event happened to wake it. Those operations publish the event, which reaches the `/v1/events` stream a watcher holds and any outbound webhook receiver whose filter matches. A personal layer emits `layer.user_registered` and is excluded, because waking every watcher in the tenant for one caller's own composition resolves nothing.
- **Startup guard recommendation**: the guard that refuses a registry whose identity provider has no request-time verifier told the operator that only `injected-session-token` is verified server-side. `oidc-jwt` and `trusted-headers` have request-time verifiers, and the message pointed at the one provider that requires a runtime signing key before it verifies anything, so an operator fronting the registry with a gateway was sent to build a runtime-key onboarding flow instead of setting `trusted-headers`. The message is built from the boot path's own list of verified providers.
- **Hook subtype events materialized without a tool matcher**: an artifact declaring a tool-category hook event such as `pre_shell_execution` materialized on a harness that emits only the generic tool event as a bare generic entry with no tool-name matcher, so its action ran ahead of every tool call rather than the category the author named. A formatter declared for file edits ran on shell and MCP calls, and the action succeeded each time, so nothing reported the misfire. The Claude Code, Codex, and Gemini adapters write the harness's own tool-name matcher beside the generic native event: `^Bash$` for shell, `^mcp__` or `^mcp_` for MCP, and on Claude Code `^Read$`, `^(Edit|Write|NotebookEdit)$`, and `^Task$` for the read, edit, and subagent categories. A generic event, a permission-category event, and `post_tool_use_failure` name no tool category and stay unnarrowed. Cursor emits the subtypes natively and is unchanged. Materialized output for an affected hook changes at the next `podium sync`.
- **Signature and body on an `extends:` child**: the merged record an `extends:` child was served carried the child's content hash beside the root parent's signature envelope, so verification compared a signature over one hash against a different hash and could never succeed. Materialization refuses a signed artifact whose signature fails, which made signing and `extends:` mutually exclusive with no way to author around it. The child's own signature is carried. The body was carried only where the child authored a non-empty one, so a child with no prose was served the root parent's, which reaches a requester who may hold no access to the parent's layer; the body is carried unconditionally, matching `manifest.MergeExtends` and the filesystem resolver.
- **Undeclared frontmatter keys through an `extends:` merge**: both extends resolvers serialized the merged manifest by marshalling a closed struct, which dropped every key it does not declare, including the extension-type fields that the specification names among the keys a child inherits. Serialization runs through one implementation that the server and filesystem resolvers both call, so the two deployment modes serve the same bytes for the same artifact. Restored keys are authored text, so a child whose `extends` reference arrives through a YAML merge key presents an operative `extends` value in the reassembled block and is refused with `registry.invalid_argument`, where the closed round-trip previously dropped that mapping and served a clean block. Comments on restored nodes are cleared before the block is served, because a comment on a parent's key can name the parent to a requester who cannot see the parent's layer.
- **Inherited `audit_redact` on the read event**: the audit emitter derived its redaction key set from the stored leaf record, so a child that inherits its parent's `audit_redact` directive carried no keys of its own and the directive named nothing. The emitter reads the record the caller was served, with the folded directive and the value source it names.
- **An `extends:` pin onto a deprecated parent**: a range or unpinned `extends:` reference filters deprecated versions out of the candidate set, so a re-ingest re-pins onto the live version rather than onto a parent deprecated after the child was first ingested. An exact or content-hash pin naming a deprecated version is refused with `ingest.invalid_artifact`, because the author named that version. A reference whose every stored candidate version is deprecated is refused with a message naming deprecation, so the report does not state that the parent was never published. A child that inherited `deprecated: true` was reported deprecated by `load_artifact` and reported live by `search_artifacts`, `podium sync`, and impact analysis, and closing the ingest path removes the state those readers disagreed on. The same change corrects `latest` in the resolver to the most recently ingested non-deprecated version, which is the definition the specification fixes and which the read path already used, where the resolver previously selected the highest semantic version and read no deprecation flag. An existing child is not repaired, because `(tenant, artifact_id, version)` is immutable, and republishing the child at a new version takes the corrected resolution.
- **Artifact description on the Frontmatter tab**: the artifact viewer's header dropped its description paragraph when the Frontmatter tab was open and the manifest declared the field, so switching tabs made the sentence vanish and the page reflow around it. The header stands on every tab. The top bar's appearance control is drawn as its icon alone and carries an accessible name in place of the visible label.
- **Embedding projection drift**: ingest and `podium admin reembed` composed the embedding text differently for a record holding an empty `when_to_use` or `tags` entry. Both now use one implementation, which drops the empty entry.

Operators upgrading should note that a version already ingested keeps its unfolded `description`, `tags`, `sensitivity`, and `search_visibility`. Re-ingesting unchanged bytes is counted idempotent and skipped before the write, and `podium admin reembed` reads the stored columns, so neither repairs an existing row. The repair is publishing a new version of the child, which is ingested as a new row and takes the fold. A child of a `direct-only` parent stops being indexed once republished, which brings search into agreement with what layer resolution and `load_artifact` already report for that artifact.

### Documentation

- Corrected the specification, the HTTP API reference, and the operator runbook where they offered `oauth-device-code` as a registry-process identity provider. It is client-side acquisition, the registry ships no request-time verifier for it, and a registry configured with it refuses startup with `config.identity_provider_unverified`. The `registry.yaml` example in the specification selects `oidc-jwt` and names `issuer` rather than `authorization_endpoint`, the read-only write set in the specification drops the claim that the registry issues tokens against a local session table, and the web-UI paragraph stops presenting the device-code flow as an authentication mode of a standard deployment.

[Unreleased]: https://github.com/lennylabs/podium/compare/v0.8.0...HEAD
[0.8.0]: https://github.com/lennylabs/podium/releases/tag/v0.8.0
[0.7.0]: https://github.com/lennylabs/podium/releases/tag/v0.7.0
[0.6.0]: https://github.com/lennylabs/podium/releases/tag/v0.6.0
[0.5.2]: https://github.com/lennylabs/podium/releases/tag/v0.5.2
[0.5.1]: https://github.com/lennylabs/podium/releases/tag/v0.5.1
[0.5.0]: https://github.com/lennylabs/podium/releases/tag/v0.5.0
[0.4.0]: https://github.com/lennylabs/podium/releases/tag/v0.4.0

## [0.3.1] - 2026-08-18

The documentation site is now built by a generator in this repository rather
than by Jekyll, and the documentation it publishes was corrected against the
code and the specification.

### Changed

- **Documentation site**: the published site is generated from the markdown under `docs/` by the package in `site/`, replacing the Jekyll and Just-the-Docs build. Frontmatter is a closed key set, and the build gate rejects an unresolvable link, a link to a missing anchor, an unknown code-fence language, an image with no alt text, a heading outline that skips a level, and a text token that misses the WCAG AA contrast ratio on the surface it renders on. Every page is complete HTML, and the browser bundle adds client navigation over it.
- **Changelog page**: the site publishes this file directly, through an `include:` key in the page's frontmatter, so the page follows the file the release process edits.

### Fixed

- **Evaluation stack startup**: `docker-compose.yml` selected the Postgres store and left the embedding configuration unset. A Postgres-backed registry defaults its embedding provider to `openai`, which then requires `OPENAI_API_KEY`, so the registry exited at boot with `missing required configuration for the selected backend(s): OPENAI_API_KEY`. The stack now sets `PODIUM_NO_EMBEDDINGS` and comes up with `docker compose up -d` alone, serving keyword search. Remove that variable and supply a provider with its key to exercise hybrid search.

### Documentation

- Corrected the documentation against the code across two audits, each finding independently confirmed before it was applied. Among them: the default `SignatureProvider` is `noop` rather than Sigstore-keyless; no notification provider is wired unless the operator names one; `registry.yaml` is read from `PODIUM_CONFIG_FILE` or `$HOME/.podium/`, never from `/etc/podium/`; model-versioned vector rows and the stale-row purge are a capability only the collocated backends implement; a resource exactly at the inline cutoff travels inline; and an `extends` pin takes `major.minor.patch` or `major.minor.x`, so the `@1.2` examples could not resolve.
- Resolved contradictions between pages in different sections: SCIM push, freeze windows, and the hash-chained audit log are available on a single node; `podium login` is a no-op only for a filesystem registry or a loopback default; `podium sync` performs no signature or content-hash verification; `mcp-server` is the built-in extension type rather than a first-class type; and public mode enforces a sensitivity floor at ingest.
- Redrew the `podium sync --watch` diagrams. Both described a per-event incremental pipeline that does not exist: the watcher reads only the event type from a newline-delimited JSON stream, holds one debounce timer, and reruns the whole sync.
- Added the mobile layout for the site, at the breakpoints the design defines.

[0.3.1]: https://github.com/lennylabs/podium/releases/tag/v0.3.1

## [0.3.0] - 2026-08-15

AD FS compatibility for the `oidc-jwt` identity provider: the registry accepts the discovery document's `access_token_issuer` as a second token issuer, reads the subject and group claims under operator-named claim names, and reads a group claim emitted as a single string.

### Added

- **Second accepted token issuer under `oidc-jwt`**: the registry accepts a forwarded token whose `iss` matches the configured `identity_provider.issuer` or the `access_token_issuer` the same discovery document publishes. The second value is read once, when that document resolves, and it is compared as a string and never dereferenced, so the signing keys still come from the `jwks_uri` in the configured issuer's `https` document. A document that publishes no `access_token_issuer` leaves the configured issuer as the sole accepted value. When the two values differ, the startup log names both. AD FS is the deployment this rule covers: it serves discovery under `https://<host>/adfs` and stamps the federation-service identifier `http://<host>/adfs/services/trust` on the access token.
- **`PODIUM_OAUTH_SUBJECT_CLAIM` and `PODIUM_OAUTH_GROUPS_CLAIM`**: the config-file keys `identity_provider.subject_claim` and `identity_provider.groups_claim` name the claim the registry reads as the caller's subject and the claim it reads for group membership. When `subject_claim` is set the registry reads that claim alone and rejects a token that does not carry it with `auth.untrusted_token`, with no fallback to `sub`. Both settings are unset by default and are read only under `oidc-jwt`. The recorded subject keys `users:` layer visibility, user-defined layer ownership, per-tenant admin grants, and the instance-operator grant, so a deployment that sets `subject_claim` lists values of the named claim in `PODIUM_OPERATOR_ADMINS` and `PODIUM_BOOTSTRAP_ADMINS`.

### Changed

- **Group-claim encoding**: the `oidc-jwt` and `injected-session-token` verifiers both read a group claim in the multi-value form and in the single-string form an IdP emits for a caller in exactly one group. The single-string form yields one group whose name is the whole claim value, and it is not split on any separator. A deployment whose IdP emits that form previously resolved to an empty group list without an authentication error, so group-scoped layers that were invisible to such a caller become visible on upgrade.

### Fixed

- **Keychain entries larger than the backend limit**: the macOS keychain backend rejects a payload over roughly 3000 bytes, and an AD FS refresh token runs to about 4.7 KB, so `podium login` failed at the save step. The credential store now splits a token larger than 2500 bytes across numbered entries and records the chunk count in a marker under the bare label, reassembles the chunks on load, and clears the previous save's entries before a re-save so a later `podium logout` removes the whole token.
- **`owner` in the Claude and Cursor marketplace manifests**: the root `marketplace.json` carried only `name` and `plugins`, and the Claude schema requires `owner.name`, so Claude Desktop refused to import a Podium-published marketplace repository. The Claude and Cursor manifests now emit `owner.name` set to the marketplace name. The Codex manifest, whose format documents no `owner`, is byte-identical to the released output.

[0.3.0]: https://github.com/lennylabs/podium/releases/tag/v0.3.0

## [0.2.1] - 2026-06-30

Webhook hardening: the outbound webhook receiver endpoints are admin-gated, receiver URLs are validated against an SSRF policy, and a receiver can coalesce a burst of events into one batched delivery.

### Added

- **Receiver SSRF policy**: the registry validates a webhook receiver URL at registration and re-checks it at delivery. By default it requires the `https` scheme and rejects a URL that resolves to a loopback, link-local, or private address, and it does not follow a redirect to such a target. `PODIUM_WEBHOOK_ALLOWED_TARGETS` allowlists hosts or CIDRs for a legitimately-internal receiver and overrides the address rejection, not the `https` requirement. A rejected target returns `registry.invalid_argument` naming the disallowed host.
- **Per-receiver debounce window**: a receiver with `debounce` set coalesces the events it matches in a trailing window into one batch delivery, deduplicated by event type and key, sent with the same retry, backoff, concurrency limit, and HMAC signing as a single-event delivery. The batch envelope is additive; the single-event body is unchanged for a receiver without a window.

### Changed

- **Receiver authorization**: the `/v1/webhooks` receiver CRUD endpoints (`GET`, `POST`, `PUT`, and `DELETE`) require the per-tenant admin role and return `auth.forbidden` for a non-admin caller, alongside the existing read-only rejection for the mutating methods. This closes the gap where any authenticated caller, or an unauthenticated standalone bind, could register a receiver and point the registry at an internal endpoint.

[0.2.1]: https://github.com/lennylabs/podium/releases/tag/v0.2.1

## [0.2.0] - 2026-06-29

Marketplace publishing: a `podium sync` target of `kind: marketplace` renders the catalog into a harness-native git-repo marketplace and runs an operator-configured workflow to push it to a remote.

### Added

- **Marketplace publishing**: a `podium sync` target of `kind: marketplace` renders the effective view into a harness-native git-repo distribution and runs an operator-configured `workflow` of shell commands to clone, commit, and push it to a git remote. One repository carries the Claude (Code, Desktop, Cowork), Codex, and Cursor plugin-marketplace manifests at their fixed locations, while Gemini (extension), Pi (package), and Hermes (tap) take their own repository. The `plugins:` list groups artifacts by scope filter, and the publishing `identity:` governs the visibility-filtered effective view that reaches the marketplace. Podium renders to a folder and never holds a git push credential. `podium sync --config` runs the prepare, render, and publish pipeline per target, and `--check` and `--dry-run` write nothing.
- The `HarnessAdapter` `Source` carries a plugin descriptor, so an adapter can render an artifact into a named plugin.

### Changed

- **`claude-cowork` is publish-only**: the cowork adapter no longer materializes the plugin-layout artifact types (skill, agent, command, rule, hook, and mcp-server) through `podium sync`; they reach Claude Cowork through a `kind: marketplace` marketplace instead. A `type: context` artifact still materializes to `.podium/context/` under `podium sync`. The capability matrix cells for `claude-cowork` are regraded to unsupported for the affected rows.
- `podium sync` enforces the untranslatable rule: a target whose harness cannot represent a selected artifact fails rather than silently skipping it, matching `load_artifact`.

### Documentation

- Added a marketplace-publishing guide and a publish-flow diagram, and reframed the harness, CLI, and error-code references onto the `kind: marketplace` sync target.

[0.2.0]: https://github.com/lennylabs/podium/releases/tag/v0.2.0

## [0.1.6] - 2026-06-17

The `podium-mcp` stdio server returns a spec-compliant MCP `CallToolResult`, so hosts that render `result.content` show meta-tool output instead of an empty result.

### Fixed

- **MCP `tools/call` result format**: `podium-mcp` returns each meta-tool result as an MCP `CallToolResult`. The domain object is carried in `structuredContent` and mirrored as a `content[]` text block, and an error envelope sets `isError`. Hosts that render `result.content` (Claude Code, Claude Desktop, Cursor, and VS Code) previously received no content and showed an empty result for `search_artifacts`; they now display the output. The meta-tool fields move from the result top level to `structuredContent`.

### Documentation

- Documented the `tools/call` result format in the specification, and corrected the `load_artifact` meta-tool description so it states materialization writes the adapted body as a harness-native file in addition to any bundled resources.

[0.1.6]: https://github.com/lennylabs/podium/releases/tag/v0.1.6

## [0.1.5] - 2026-06-10

A standalone server pointed at a filesystem registry now honors per-layer `.layer-config` visibility at boot, instead of stamping one deployment default on every layer.

### Fixed

- **Standalone bootstrap**: a `PODIUM_LAYER_PATH` filesystem registry served by a standalone server applies each layer's declared `.layer-config` visibility. A layer that declares a non-empty visibility boots with it; a layer with no `.layer-config`, or one whose `visibility:` block is empty, falls back to the deployment default (`PODIUM_DEFAULT_LAYER_VISIBILITY`), matching how a declarative `layers:` entry resolves an empty block.

### Documentation

- Documented the optional per-layer `.layer-config` file and its `visibility:` schema in the filesystem-registry directory layout and the solo/filesystem deployment guide.

[0.1.5]: https://github.com/lennylabs/podium/releases/tag/v0.1.5

## [0.1.4] - 2026-06-08

Multi-tenancy and gateway-delegated authentication. Two design proposals land: server-side request authentication for a registry behind an identity-aware gateway (proposal 0001), and runtime tenant provisioning through an operator-authorized API and CLI (proposal 0002). The boot-time `PODIUM_TENANTS` environment variable is replaced by the runtime provisioning path.

### Added

- **Server-side request authentication** (proposal 0001): the `oidc-jwt` and `trusted-headers` identity providers authenticate each caller from a gateway-forwarded token or trusted request headers, selected by `PODIUM_IDENTITY_PROVIDER`. The caller's organization comes from the verified `org_id` claim or the `X-Podium-User-Org` header.
- **Per-request multi-tenant routing**: a registry started with `PODIUM_MULTI_TENANT` resolves each request to the tenant its organization names, and rejects an organization that names no provisioned tenant with `auth.tenant_unknown`. A single-tenant registry binds every request to its sole tenant and does not consult the organization value.
- **Runtime tenant provisioning** (proposal 0002): the operator-authorized `/v1/admin/tenants` API and the `podium admin tenant` CLI create, list, update, and deactivate tenants on a live multi-tenant registry. The instance-operator role is seeded with `PODIUM_OPERATOR_ADMINS` and is distinct from the per-tenant `admin` role. Per-tenant quotas and the scope-preview gate are set at create or update, and create is idempotent. Deactivation is soft: a deactivated tenant stops resolving while its data persists, and reactivation restores it.

### Changed

- `podium domain analyze` takes the path as a positional argument (`podium domain analyze <path>`), matching `podium domain show` and `podium domain search`.

### Removed

- The boot-time `PODIUM_TENANTS` environment variable and the boot-time tenant-provisioning path. A multi-tenant deployment seeds its first operator with `PODIUM_OPERATOR_ADMINS` and provisions tenants at runtime through the API or CLI.
- The `lint.hook_generic_and_subtype` lint rule, which rejected a hook that declared both a generic tool-call event and a subtype event. The rule could not be enforced across independently authored layers, and declaring both events is a legitimate pattern.

### Fixed

- **SDKs**: `load_artifact` content above the 256 KB inline cutoff on a single load is fetched from the presigned manifest-body URL instead of failing (`podium-py`, `podium-ts`).
- **Store**: `Memory.CreateTenant` is idempotent, matching the SQLite and Postgres backends, so re-creating an existing tenant leaves the stored row unchanged.
- **Registry**: graceful shutdown runs through a single server lifecycle context.

### Documentation

- Clarified what `load_artifact` returns inline versus what materializes to disk, for the MCP server and the SDKs.
- Corrected the CLI, HTTP API, error-code, and authoring references against the implementation.

[0.1.4]: https://github.com/lennylabs/podium/releases/tag/v0.1.4

## [0.1.3] - 2026-06-04

Spec-conformance and reliability release. The bulk of the work reconciles the implementation with the specification across the registry, CLI, MCP bridge, and SDKs, and builds out the test infrastructure that verifies it (live integration lanes for Postgres, S3, and the managed vector backends; spec, doc, and matrix coverage gates; and a hand- and agent-runnable end-to-end validation suite). The user-facing changes are grouped below by area; the internal test and CI work is omitted.

### Added

- **Managed vector backends**: Pinecone, Weaviate Cloud, and Qdrant Cloud, alongside the existing `sqlite-vec` and `pgvector`, with both externally-computed embeddings and backend-side integrated inference.
- **Observability**: an opt-in Prometheus `/metrics` endpoint on the registry and the MCP bridge, and OpenTelemetry trace export with W3C context propagation.
- **Per-tenant daily audit-volume quota** and **reverse-dependency in-degree ranking** in search.
- **Transactional vector outbox** with a drain worker, and **per-row embedding-model versioning** with a mixed-model query restriction.
- **Consumer-side `verify_signatures` default** read from `sync.yaml` for standalone deployments, and **config-merge / managed-marker materialization ops**.

### Changed

- `podium status` and `podium config show` resolve the registry and harness from the merged `sync.yaml` (the flag, then the environment, then the config), not only from environment variables; `config show` hints when no configuration is in scope and surfaces effective server settings under `--server`.
- The MCP bridge negotiates down to an older MCP protocol version, rejects a filesystem-source registry, and refuses an incompatible client version.

### Fixed

- **Artifact model, ingest, and lint**: the type system and sizing lint, canonical IDs and the resource boundary, manifest schema parsing, skill and hook ingest lint, prose artifact-reference resolution, document-source provenance, URL status checks, the seccomp baseline, DOMAIN.md body-size lint, and configurable bundled-resource caps; binary inline resources are base64-encoded and served without an object store.
- **Domains**: `DOMAIN.md` composition is ingested and applied at `load_domain`, with discovery rendering, tenant config, and imports.
- **Layers, visibility, and versioning**: extends-merge / collision / visibility composition, the per-identity user-defined layer cap, runtime layer resolution, embedding projection and version resolution, `replaced_by` recovery on load for the SQL backends, and extends-pinned-parent protection from deprecated-version purge. A same-ID `extends` overlay from a lower-precedence layer is no longer rejected as a self-extends cycle.
- **Meta-tools and MCP bridge**: verbatim tool descriptions and input schemas, the materialization pipeline (content-hash verification, hook script path, rule fidelity), the resolution cache (TTL, HEAD revalidation, prune safety), the workspace overlay (watch / re-index, fused `total_matched`), per-harness materialization targets (codex hooks into `config.toml`, cowork buckets, config-merge ownership so gemini accepts `mcpServers`), the server config env vars, and the structured error envelope. The content cache now persists `skill_raw` and the sensitivity/signature envelope, fixing a `content_hash_mismatch` and a skipped signature check on cache hits. `search_artifacts` `total_matched` counts vector-only hits, and the hybrid BM25 half indexes only the searchable projection (name, description, when_to_use, tags) with stopword filtering, so a paraphrased query ranks by vector similarity.
- **External integration and sync**: bundled-resource delivery and the presigned manifest-body channel above the inline cutoff, inbound webhook and reingest pipeline (`last_ingested_at`, `force_push_policy`, break-glass, webhook-secret rotation and redaction), degraded-network cache-mode fallback across the bridge / sync / SDKs, sync honoring `PODIUM_HARNESS` with profile / scope and lock provenance, read CLI and SDK `--json` schemas and caller-credential propagation, and onboarding (`init` walk-up / wizard / hints, login resolution). `cache prune --days 0` is accepted as the "older than now" boundary.
- **Identity and scope preview**: injected-session-token verification, device-code, scope and group mapping, `aud` enforcement, and token watch; scope-preview endpoint correctness and the tenant gate, surfaced in `status` / `sync` / MCP.
- **Audit and observability**: registry audit events under dotted `caller.*` keys, PII redaction, sampling / retention / re-anchor, right-to-be-forgotten erasure (purge, redaction, tombstone, salt guard), gap-detection scheduling, immutable `Cache-Control` on content-addressed reads, health and readiness probes, and offline status / ETag revalidation / learn-from-usage rerank.
- **Deployment and config**: the evaluation compose stack (registry, Dex, bootstrap-admin seeding), read-only write rejection / public-mode bind guard / sensitivity ceiling / read-only probe and recovery, `migrate-to-standard` short-form flags and standalone-tenant resolution, standalone zero-flag and first-run `~/.podium/sync.yaml` auto-bootstrap, fsnotify watch and filesystem `extends`, and enterprise-layer register-class inference and `layer watch --interval`.
- **Retrieval and SPIs**: hybrid domain search with vector-only fusion, description-quality advisories with MCP session correlation, the operational notification on ingest failure, context-first SPI signatures, and a structured SPI error envelope.

### Security

- The `/objects/{content_hash}` data-plane route was exempt from identity verification and served restricted bytes to any caller. Visibility is now enforced on that route, and S3 presigned URLs no longer embed credentials.

[0.1.3]: https://github.com/lennylabs/podium/releases/tag/v0.1.3

## [0.1.2] - 2026-05-11

Distribution-channel additions. No changes to the CLI surface; the binaries themselves are bit-identical to v0.1.1 (modulo the embedded version string).

### Added

- **Per-platform archives** alongside the individual binaries on each GitHub Release: `podium-<os>-<arch>.tar.gz` (Linux + macOS) and `podium-windows-amd64.zip`, each containing `podium`, `podium-server`, and `podium-mcp` with their canonical un-suffixed names. The individual binaries are still attached; the archives are additive for package-manager consumers.
- **Homebrew tap and Scoop bucket update job** in `release.yml`. On each tag push, the workflow patches `Formula/podium.rb` in `lennylabs/homebrew-tap` and `bucket/podium.json` in `lennylabs/scoop-bucket` so `brew install podium` / `scoop install podium` track the latest release. Both auxiliary repos are org-wide — one repo per package manager, one file per Lenny Labs project.
- **`TAP_BUCKET_TOKEN`** repo secret requirement, documented in OPERATIONS.md.

[0.1.2]: https://github.com/lennylabs/podium/releases/tag/v0.1.2

## [0.1.1] - 2026-05-11

Release-pipeline fixes. The v0.1.0 tag was created but never produced
published artifacts (PyPI, npm, GHCR) because of a sequence of CI
configuration failures; v0.1.1 is the first version where the release
workflow runs end-to-end. The behavior of the code itself is unchanged
from what v0.1.0 was supposed to ship — see the [0.1.0] section below
for the feature list.

### Release-pipeline fixes since v0.1.0

- Container builder switched from alpine/musl to debian/glibc;
  sqlite-vec.c uses BSD type names that musl doesn't provide.
- Cross-compile matrix now uses CGO_ENABLED=1 with per-target
  toolchains (gcc on linux/amd64, gcc-aarch64-linux-gnu on
  linux/arm64, mingw on windows/amd64, native clang on darwin/arm64).
- Windows binary build moved to a windows-latest runner with a
  workflow step that fetches sqlite3.h from the SQLite amalgamation.
- npm package gains `repository` / `homepage` / `bugs` / `keywords`
  fields so npm provenance verification accepts the publish.
- Postgres schema gained the `signature` column that the store
  queries already referenced.
- MinIO service swapped from the now-vanished bitnami tag to the
  official `minio/minio` image, with bucket creation via `mc mb` in
  a workflow step.
- A flaky scheduler test that raced with `t.TempDir` cleanup now
  waits for the goroutine to finish on cancel.

[0.1.1]: https://github.com/lennylabs/podium/releases/tag/v0.1.1

## [0.1.0] - 2026-05-11

Initial release. Covers the full v1 surface described in the project specification, across three binaries (`podium`, `podium-server`, `podium-mcp`) and two SDKs (`podium-sdk` on PyPI, `@lennylabs/podium-sdk` on npm).

### What's included

- **Filesystem mode**: `podium sync` materializes an effective view from a local artifact directory through the configured `HarnessAdapter`. Built-in adapters: `none`, `claude-code`, `claude-desktop`, `claude-cowork`, `cursor`, `codex`, `gemini`, `opencode`, `pi`, `hermes`.
- **Server mode**: `podium serve` runs the registry HTTP API. Standalone bootstrap uses embedded SQLite + `sqlite-vec`; standard deployment wires Postgres + `pgvector` + S3-compatible object storage + an OIDC identity provider.
- **`LayerComposer`** with visibility filtering across `public` / `organization` / OIDC `groups` / explicit `users`.
- **Domain composition**: `DOMAIN.md` parsing, glob resolution, cross-layer merge, `extends:` resolution, discovery rendering.
- **Versioning and immutability**: semver, content-hash cache keys, `latest` resolution with `session_id` consistency, tolerant force-push handling.
- **Workspace overlay** with local BM25 search alongside the registry's hybrid retrieval.
- **MCP server**: `podium-mcp` exposes `search_artifacts`, `load_artifact`, `search_domains`, `load_domain` with materialization through the configured adapter.
- **Identity**: OAuth device-code flow with OS keychain storage; injected-session-token flow for service runtimes.
- **SCIM 2.0** + OIDC group claim mapping.
- **Audit log** with hash-chain integrity, retention policies, and GDPR right-to-be-forgotten.
- **Signing**: Sigstore keyless by default; pluggable `SignatureProvider`.
- **Dependency graph**: cross-type reverse index + impact analysis CLI.
- **SDKs**: `podium-sdk` (Python) and `@lennylabs/podium-sdk` (TypeScript) as thin HTTP clients.
- **Plugin surface**: every SPI documented in `docs/deployment/extending.md`, including `LayerSourceProvider`, `GitProvider`, `IdentityProvider`, `HarnessAdapter`, `MaterializationHook`, `SignatureProvider`, `NotificationProvider`, plus search and embedding providers.

[0.1.0]: https://github.com/lennylabs/podium/releases/tag/v0.1.0
