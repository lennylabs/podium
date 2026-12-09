---
title: Upgrade notes
nav_order: 5
description: "Release-specific upgrade steps, newest release first, with the 0.8.0 checklist of required and recommended actions and the migration, rollback, and configuration notes of each release."
---

# Upgrade notes

This page lists the upgrade steps that belong to one release, newest release first. [Upgrading](upgrading) gives the general procedure that every upgrade follows. Each release's entry in `CHANGELOG.md` is the authoritative statement of its changes.

## 0.9.0 (unreleased)

### Built-in client minimums and the end of delivery record version 2

A 0.9.0 registry serves no delivery record version 2. It serves version 3 when its signing key is Ed25519 or when it runs with `PODIUM_SIGN=none`, and version 4 when its signing key is ML-DSA-87, to every request whatever version the request names. Every 0.9.0 consumer, `podium-mcp`, `podium sync`, `podium verify`, a marketplace render, and both SDKs, refuses a version 2 record on every load with `materialize.request_mismatch`, the constraint `delivery_record`, `served: 2`, and `required: 3`. [Delivery record version](../../reference/http-api#delivery-record-version) describes the rule.

- The built-in minimums of `cli`, `mcp`, and `sdk` are 0.8.0. A 0.8.0 registry served version 2 to the 0.7.0 `podium` CLI and SDKs, which name no record version, and a 0.9.0 registry has no version 2 to serve them. A 0.7.0 client cannot verify a version 3 or version 4 record, so the registry refuses it first with `registry.client_version_unsupported` and the upgrade message. With neither `PODIUM_CLIENT_MIN_VERSIONS` nor `client_min_versions` set, the registry refuses every release of the `podium` CLI, `podium-mcp`, and the SDKs before 0.8.0.
- A client that reports a version whose major, minor, and patch numbers are all zero is admitted under every built-in and operator minimum. The TypeScript SDK used from a source checkout or through `npm link` reports `0.0.0-dev`, which a 0.8.0 registry refused whenever `sdk` had a minimum and a 0.9.0 registry admits. A Python SDK pre-release or development build reports a PEP 440 version that is not a Semantic Versioning version and stays admitted.
- An SDK program that configures its own client name in place of `sdk` is not subject to the `sdk` minimum, because the floor reads only the names `cli`, `mcp`, and `sdk`. A 0.7.0 SDK program that sets another client name is therefore not refused by the floor, and its loads fail on the version 3 or version 4 record instead, which the 0.7.0 SDK reports as `materialize.content_hash_mismatch`. Upgrade such programs to 0.8.0 or later.
- **Required:** Upgrade every `podium` CLI and every SDK consumer of the registry from 0.7.0 to 0.8.0 or later before the registry moves to 0.9.0, including CI jobs and administrators' CLIs.
- **Required:** Raise or remove an operator minimum below 0.8.0. A start whose `PODIUM_CLIENT_MIN_VERSIONS` or `client_min_versions` names a version below 0.8.0 for any client name is refused with `config.invalid`, and the message names both versions.
- **Required:** Upgrade every registry that a consumer reaches to 0.8.0 or later before the consumer moves to 0.9.0, because a registry before 0.8.0 serves only version 2. A 0.8.0 registry serves version 3 to the 0.8.0 and 0.9.0 consumers, which name a record version, so the order works when the registry is on 0.8.0 or later first.
- **Required:** Move scripts and external verifiers that read a version 2 delivery record, a `delivery_hash` that is a `sha256:` value, or a response with no `delivery_record` member to version 3 and version 4 records. A 0.9.0 registry serves `delivery_record` and the `content_digest` members on every response and batch item.
- **Required:** Delete the `defaults.require_layer_verification` key from the user's own `~/.podium/sync.yaml` and from the machine file. 0.9.0 refuses version 2 records whatever the setting held, and it refuses either file while it sets the key, as an unknown key with a message that says the key was removed in 0.9.0 and tells the user to delete it: `podium sync` and `podium verify` exit 2 with `config.attestation_policy_unavailable`, the MCP server refuses to start, and an SDK client fails its resolution. A workspace `.podium/sync.yaml` that sets the key is read without it. Delete the key from workspace files as well, so a teammate's file does not carry it into the user's own.
- **Required:** Remove the `require_layer_verification` argument from Python SDK programs, which raise `TypeError` on it. The `requireLayerVerification` option of the TypeScript SDK, `PODIUM_REQUIRE_LAYER_VERIFICATION`, and the `--require-layer-verification` flag and `require-layer-verification` configuration-file key of `podium-mcp` are ignored, so remove them to keep the configuration accurate.
- The record version floor stays: a `podium sync` target whose lock records `delivery_record: 3` keeps the member, which a 0.8.0 teammate's sync still applies. Every record that 0.9.0 accepts meets the floor.
- `podium-mcp` reads no revision mark and no cached delivery directory that an earlier release recorded for a version 2 answer. `podium cache reset-revisions` still deletes those marks.

**Rolling back to 0.8.0.** A 0.8.0 registry restores the 0.8.0 minimums, under which the `podium` CLI and the SDKs have no built-in minimum, and serves version 2 to a request that names no version. A consumer rolled back to 0.8.0 reads `PODIUM_REQUIRE_LAYER_VERIFICATION` and `defaults.require_layer_verification` again, with `false` as the default, so set the setting to `true` on such a consumer to keep refusing version 2 records.

### ML-DSA-87 registry keys and delivery record version 4

The registry signing key can be an ML-DSA-87 key (FIPS 204) as well as an Ed25519 key. `podium admin signing-key generate` and `rotate` take `--algorithm ed25519` or `--algorithm ml-dsa-87`. `generate` defaults to `ml-dsa-87`, and a registry that generates its key at start generates an ML-DSA-87 key, as [New keys default to ML-DSA-87](#new-keys-default-to-ml-dsa-87) describes. `rotate` defaults to the algorithm of the key it replaces and warns on standard error when it writes an Ed25519 key. An existing registry keeps its key and serves delivery record version 3.

A registry that signs under an Ed25519 key logs a warning in its posture table that names the key's `key_id` and the rotation to ML-DSA-87, as [The cryptography profile and the posture table](#the-cryptography-profile-and-the-posture-table) describes. The warning needs no action to keep serving.

A registry whose signing key is ML-DSA-87 serves delivery record version 4 to every request, whatever version the request names. Version 4 carries an ML-DSA-87 delivery signature, and an ML-DSA-87 key signs stored rows over their SHA-384 content digest. Before a registry signs under an ML-DSA-87 key, through `generate`, a first start that generates the key, or a rotation, take these steps:

- **Required:** Upgrade every consumer of the registry to 0.9.0, whatever its verification policy, including CI jobs and administrators' CLIs. A 0.8.0 consumer refuses every version 4 record with `materialize.record_version_unsupported` and a message that tells the user to update the client, under every policy, `PODIUM_VERIFY_SIGNATURES=never` included.
- **Required:** Give an ML-DSA-87 verification key only to consumers that run 0.9.0. A 0.8.0 process refuses an ML-DSA-87 key at start with `public key is 2592 bytes, want 32`, and an ML-DSA-87 key file with `private key is 32 bytes, want 64`. The remedy is to upgrade that process.
- **Required:** Run each SDK consumer that is given the ML-DSA-87 key on a runtime that verifies ML-DSA-87: Node 24.15.0 or a later Node 24 release, or Node 26 or later, for the TypeScript SDK, and `cryptography` 48 or later with OpenSSL 3.5 or later for the Python SDK (`pip install 'cryptography>=48'`). A 0.9.0 SDK on Node 22 or on an earlier `cryptography` refuses a key set that holds an ML-DSA-87 key with `config.signature_provider_unavailable` and a message that names the requirement, before its first registry request. The SDKs' declared floors are unchanged, so an SDK consumer that holds only Ed25519 keys keeps working on the runtimes it runs on today. Node 24 prints an `ExperimentalWarning` for ML-DSA-87 once per process, the first time a client with an ML-DSA-87 key resolves its key set.
- Follow [Rotate the key to ML-DSA-87](../../signing-and-attestation/registry/delivery-keys#rotate-the-key-to-ml-dsa-87), which keeps the Ed25519 key on a `verify:` line until `sign-stored-rows` has re-signed every stored row, and has each consumer drop the Ed25519 key once every registry process signs under the ML-DSA-87 key.

A `podium sync` run that writes an artifact from a version 4 record records `delivery_record: 3` in the lock, so a committed lock stays usable by teammates on 0.8.0.

**Rolling back to 0.8.0 after a rotation.** 0.8.0 refuses an ML-DSA-87 key file at start, and a row re-signed under the ML-DSA-87 key fails its stored-row admission. Rotate back before reverting the binaries: run `podium admin signing-key rotate --key-file <path> --algorithm ed25519`, give every consumer the printed key set, restart every registry process, run `sign-stored-rows` until it reports no row under the ML-DSA-87 `key_id`, delete that `verify:` line, restart, and remove the ML-DSA-87 key from every consumer's set. The alternative is to restore the key file and the store from the backup taken before the rotation, together. A 0.8.0 `podium-mcp` treats a cached version 4 record as a cache miss, so empty the cache of each `offline-only` consumer before reverting it.

**Programs that import Podium's Go packages.** `sign.SigningKey` returns an ML-DSA-87 seed as well as an Ed25519 key. `ingest.SignerFunc` receives the content digest beside the content hash, which `sign.RegistryManagedKey.SignStored` satisfies. `version.DeliveryRecordImplemented` is 4.

### ML-DSA-87 audit anchor keys

The audit anchor key at `PODIUM_AUDIT_SIGNING_KEY_PATH` can be an ML-DSA-87 key. 0.8.0 accepted only an Ed25519 anchor key. An existing anchor key keeps working, and a registry that generates its anchor key at start generates an ML-DSA-87 key. An ML-DSA-87 anchor signature carries the context string `podium/audit-anchor/v1`.

To move the anchor key to ML-DSA-87, write a new key file with `podium admin signing-key generate --algorithm ml-dsa-87` at a new path, point `PODIUM_AUDIT_SIGNING_KEY_PATH` at it, restart the registry, and give auditors the new public key, as [Replace the anchor key](observability#replace-the-anchor-key) describes. Keep the previous public key for the anchors it signed. Auditors verify ML-DSA-87 anchors with OpenSSL 3.5 or later, as [Verify an anchor with OpenSSL](observability#verify-an-anchor-with-openssl) describes.

The registry still refuses an anchor key that the registry signing key file carries, with `config.audit_anchor_key_shared`, for keys of either algorithm.

**Rolling back to 0.8.0 with an ML-DSA-87 anchor key.** 0.8.0 refuses to start with `config.audit_anchor_key_unavailable`. Point `PODIUM_AUDIT_SIGNING_KEY_PATH` at an Ed25519 key file before reverting, by restoring the previous anchor key file or by generating a new one with `--algorithm ed25519`, and keep the ML-DSA-87 public key for auditors.

### New keys default to ML-DSA-87

`podium admin signing-key generate` without `--algorithm` writes an ML-DSA-87 key. A registry that finds no key file at `PODIUM_SIGN_KEY_PATH` on its first start generates an ML-DSA-87 signing key and serves delivery record version 4 from that start. When anchoring runs and no file exists at `PODIUM_AUDIT_SIGNING_KEY_PATH`, the registry generates an ML-DSA-87 anchor key. An existing key file keeps its algorithm, and `rotate` keeps the algorithm of the key it replaces.

- **Required:** On a new registry whose consumers stay on 0.8.0 for a while, or whose SDK consumers run Node 22 or `cryptography` earlier than 48, write Ed25519 key files before the first start: `podium admin signing-key generate --key-file <registry key path> --algorithm ed25519` for the registry key, and the same command at `PODIUM_AUDIT_SIGNING_KEY_PATH` for the anchor key when anchoring is on. An SDK on the registry's machine reads the registry key file by default, so a default single-node install falls under this item.
- A registry that loses its key file and regenerates it on a 0.9.0 start gets an ML-DSA-87 key, whatever the algorithm of the lost key, and serves version 4. The repair of a lost key in [Lost signing key](../../signing-and-attestation/registry/delivery-keys#lost-signing-key) is unchanged.
- **Helm chart and GitOps:** a key file that a 0.9.0 `podium admin signing-key generate` writes holds an ML-DSA-87 key, which a 0.8.x registry refuses. Pass `--algorithm ed25519` when generating a key for a chart pinned to 0.8.x.
- Scripts that call `podium admin signing-key generate` and hand the key to a 0.8.0 process, or to a consumer that cannot verify ML-DSA-87, add `--algorithm ed25519`.

**Rolling back to 0.8.0 after a first start that generated ML-DSA-87 keys.** A binary revert does not undo the generated keys: 0.8.0 refuses the registry key file with `private key is 32 bytes, want 64`, and an ML-DSA-87 anchor key with `config.audit_anchor_key_unavailable`. Before reverting, rotate the registry key to Ed25519 with `podium admin signing-key rotate --key-file <path> --algorithm ed25519` and finish the reverse rotation described under [ML-DSA-87 registry keys and delivery record version 4](#ml-dsa-87-registry-keys-and-delivery-record-version-4), and point `PODIUM_AUDIT_SIGNING_KEY_PATH` at an Ed25519 key file generated with `--algorithm ed25519`, keeping the ML-DSA-87 public key for auditors.

### SHA-384 attestation digests, content pins, and the plan digest

Author attestations, content pins, sync locks, and the `sign-stored-rows` plan digest gain SHA-384 forms. An existing registry, an existing lock, and an existing bundle keep working, apart from the two **Required:** items below.

- **Required:** Move scripts that run `podium sign --content-hash sha384:...` under an Ed25519 registry key to a `sha256:` value before any CLI moves to 0.9.0. A 0.9.0 CLI refuses that invocation, signs nothing, and exits 1, because an Ed25519 signature over the 48 bytes of a `sha384:` value is also a valid delivery record version 3 signature over the same bytes. A `sha256:` value works on 0.8.0 and on 0.9.0 under either key type. After the registry key is rotated to ML-DSA-87, scripts can move back to `sha384:` values, which an ML-DSA-87 key signs under the artifact context. `podium verify --content-hash` still verifies an Ed25519 envelope over a `sha384:` value that 0.8.0 made, and prints a warning.
- If a 0.8.0 registry key signed `sha384:` values that another party supplied, rotate the registry key, because such an envelope is also a valid version 3 delivery signature over the same bytes. A rotation to a new Ed25519 key works while 0.8.0 consumers remain, and the hazard ends when every consumer has removed the old key from its key set.
- **Required:** Run `sign-stored-rows --dry-run` with the 0.9.0 binary and pass the `sha384:` value on its last line to `--plan-digest`, and set the Helm chart's `migration.planDigest` to that value. 0.9.0 refuses a `sha256:` plan digest from a 0.8.0 dry run as a usage error, and a chart render with `migration.mode=run` refuses one with a message that names the dry-run step.
- `podium attest --format statement` writes a `sha384` member beside the `sha256` member of every subject, the SHA-384 form of the package or layer digest. The checksums format, and the GitHub signing workflow that signs it, carry SHA-256 alone. Every 0.9.0 verifier, at registry ingest, in `podium-mcp`, `podium sync`, `podium attest check`, `podium attest import`, and both SDKs, compares a `sha384` member with the SHA-384 form when a subject carries one, so a subject whose `sha384` member names another value matches nothing. A 0.8.0 verifier ignores the member, so bundles signed over 0.9.0 statements verify on 0.8.0.
- A `podium sync` lock records the SHA-384 form of `package_digest`, `sha384:` and 96 hexadecimal digits, for an artifact whose accepted bundle lists it, and the SHA-256 form otherwise. The lock stays version 2. Upgrade the CLI of every member of a team that commits a lock file together, because a 0.8.0 sync of the same lock writes the SHA-256 form back for each entry it checks. Neither release refuses the other's value.
- References can pin a version by its SHA-384 content digest, `<id>@sha384:<96 hexadecimal digits>`. A consumer or registry of 0.8.0 refuses the pin as a malformed version, so write one in `delegates_to:` or `mcpServers:` only after every consumer that loads the reference runs 0.9.0. The registry resolves such a pin by running the stored-row admission check on the candidate versions, and answers with the admission error of a tampered candidate rather than `404` when no candidate matches.

**Rolling back to 0.8.0.** Replace `sha384:` content pins in artifact references with `sha256:` pins before reverting consumers, because 0.8.0 refuses them. A plan digest from a 0.9.0 dry run is refused by 0.8.0, so run the dry run again with the 0.8.0 binary. Lock entries and bundles need no change.

### Audit schema version 2 and SHA-384 erasure tombstones

Audit records gain schema version 2, whose `hash` and `prev_hash` are SHA-384 values of 96 hexadecimal digits. The members are those of version 1, and the JSON Schema is published as `audit-event.v2.schema.json` beside `audit-event.v1.schema.json`. [Schema versions](../../reference/audit-events#schema-versions) describes the rules.

- A deployment first started on 0.9.0 writes version 2 records to every destination. Its first start, or a `sign-stored-rows` or `layer-keys migrate` run before it, records the audit marker `audit-schema-2` in the metadata store.
- An upgraded deployment keeps writing version 1 records to every destination, the `stdout`, HTTP, and OTLP destinations included, even when it holds no artifact. Its existing chain keeps verifying, and no action is needed to keep it.
- `podium-mcp` keeps writing version 1 records to its local stream unless `PODIUM_AUDIT_SCHEMA=2` is set or its file ends with a version 2 record.
- **Required:** Before the first start of a new 0.9.0 deployment, tell the systems that receive its audit stream: chain verifiers and SIEM rules that recompute `prev_hash` accept 96-digit values, and receivers that validate records against the published schema validate each record against the schema its `schema_version` names.
- **Required:** On a machine where a new 0.9.0 registry writes `~/.podium/audit.log`, upgrade every Podium binary that writes that file together with the registry. A 0.8.0 `podium-mcp` run with `PODIUM_AUDIT_SINK` naming the default file (`default`, an empty value, or the path itself) appends version 1 records after version 2 records, which verification reports as version regressions. A 0.8.0 `podium admin retention`, or `podium admin erase` with `--local` or with `--audit-path` naming the file, rewrites version 2 records with SHA-256, after which the file no longer verifies.
- Erasure tombstones written from 0.9.0 are `redacted-<sha384(user_id+salt)>`, `redacted-` followed by 96 hexadecimal digits, in audit records of both versions and in the change events the registry keeps. Tombstones written before 0.9.0 keep their SHA-256 form. **Required:** Update SIEM rules that match tombstones by their length or that recompute them, so they match both forms.
- A version 1 record that chains from a version 2 record is reported as a version regression rather than a gap: the registry logs a warning and records one `audit.version_regressed` event per such record, and a file whose only finding is a regression records no `audit.gap_detected` event. The remedy is to upgrade the binary that wrote the record and point the destination at a new file.
- `PODIUM_AUDIT_SCHEMA` takes `2` or no value. Any other value, `1` included, refuses the start of the registry and of `podium-mcp` with `config.invalid`, and refuses the offline `podium admin erase` and `podium admin retention`.
- The registry logs the version it writes at startup: `registry start: audit records use schema version 1 (audit-event.v1)` on an upgraded deployment.
- `sign-stored-rows` opens the metadata store before its audit stream, so it decides the audit version as a start does. A file destination that it cannot open is now refused after the store is opened. The refused run records no floor and no audit marker.
- A later release makes version 2 the default for every deployment and every `podium-mcp`. Its release notes announce it one release ahead with a **Required:** item for receivers.

**Switching an existing deployment to version 2.** Tell the external receivers first, as the first **Required:** item above describes. Upgrade every Podium binary that writes each audit file to 0.9.0. Then set `PODIUM_AUDIT_SCHEMA=2` on the registry and on every `podium-mcp` that writes the same file, and restart them. The registry records the audit marker, so removing the setting later keeps version 2, and its first version 2 record links to the last version 1 record with 64 digits. Run the offline `podium admin erase --local` and `podium admin retention` with the registry's own settings: a run with `PODIUM_AUDIT_SCHEMA=2` against the registry's file moves that registry to version 2, and so does a `podium-mcp` set to version 2 on a file it shares with the registry.

**Rolling back to 0.8.0 with version 2 audit records.** A binary revert does not undo the first version 2 record in an audit file. 0.8.0 reports a false gap on every verification pass over a version 2 file, and a 0.8.0 retention or erasure pass rewrites its version 2 records with SHA-256, after which 0.9.0 reports the file broken. Point the audit destination at a new file in the same change that starts the 0.8.0 binaries; on Helm, use `helm upgrade` with the new path, because `helm rollback` restores the old one. Keep the version 2 file for 0.9.0 verifiers, and run retention and erasure on it only with a 0.9.0 binary. A reverted registry whose audit destinations name no file writes version 1 records again, which receivers see as a version change, so tell them before reverting; the marker stays in the store, so a return to 0.9.0 resumes version 2. A 0.8.0 erasure writes SHA-256 tombstones again, so one user can carry both forms.

**Programs that import Podium's Go packages.** `audit.OpenOptions` gains `SchemaVersion`, `audit.Stream` gains `Version` and `Check`, and `audit.FileSink` gains `Check`, which reports version regressions beside a broken link. `audit.Tombstone` returns the SHA-384 form. The `store.Store` interface gains `RecordRollbackFloor` and `NewAtOpen`, so a type that implements it adds both.

### Identity key minimum and ML-DSA-87 identity keys

Runtime signing keys and identity provider keys meet a minimum under every deployment, and both accept ML-DSA-87. [Runtime key algorithms](../modes/clustered#runtime-key-algorithms) and [Signing key minimum](../identity/oidc/#signing-key-minimum) state the rules.

- **Required:** Replace or remove each record of the `PODIUM_RUNTIME_KEYS_PATH` file that does not meet the runtime key rule: an RSA key under 2048 bits, an ECDSA key on another curve than its algorithm names, such as `ES256` with a P-384 key, or an algorithm outside `RS256`, `RS384`, `RS512`, `ES256`, `ES384`, `ES512`, `EdDSA`, and `ML-DSA-87` as written there, such as `rs256`. Such a record refuses the start under every identity provider with `config.runtime_keys_unavailable`, and the message names the record's issuer. `openssl pkey -pubin -noout -text` prints a record's key size and curve when given its `public_key_pem` value. A record whose algorithm was written in another case verified no token on 0.8.0 either.
- **Required:** Check the JWKS of each `oidc-jwt` issuer for RSA keys under 2048 bits. A registry whose issuer publishes only such keys refuses to start. A key set that holds such a key beside a usable key keeps working: the registry skips the short key and logs its `kid` and size once per key ID.
- An EC key in the issuer's JWKS verifies only the algorithm of its curve. A token whose `alg` names another curve's algorithm, such as an `ES384` token signed by a P-256 key, is rejected with `auth.untrusted_token`; 0.8.0 accepted it.
- `podium admin runtime register` refuses a key that does not meet the rule, and its help recommends `ES384`, `RS256` with an RSA key of at least 2048 bits, or `ML-DSA-87`.
- A runtime record can name `ML-DSA-87` with an ML-DSA-87 public key, and an issuer's JWKS can publish an `AKP` key whose `alg` is `ML-DSA-87`. The web UI's browser sign-in cannot carry an ML-DSA-87 access token, which is larger than a browser cookie.

**Rolling back to 0.8.0.** 0.8.0 refuses a runtime record that names `ML-DSA-87` at start with `config.runtime_keys_unavailable`, so remove such records before reverting. A 0.8.0 registry skips an `AKP` key in the issuer's JWKS and rejects ML-DSA-87 tokens.

**Programs that import Podium's Go packages.** `identity.ParsePublicKeyPEM` and `identity.RuntimeKeyRegistry.Register` refuse an algorithm outside the list above and a key below the minimum, with an error that wraps `identity.ErrUnsupportedKey` or the new `identity.ErrKeyBelowMinimum`. `identity.CheckKeyMinimum` applies the rule, and `identity.SigningMethodMLDSA87` is the ML-DSA-87 JWS signing method, registered with `golang-jwt` under `ML-DSA-87`.

### P-384 and ML-DSA-87 author keys and the Sigstore timestamp option

A key-based signer of a trust policy can name an ECDSA P-384 key or an ML-DSA-87 key beside an ECDSA P-256 key, and a Sigstore instance takes a timestamp option. Nothing changes until an operator or an author adds one of them.

- **Author keys.** `podium attest --format statement --public-key <file>` writes the bytes an outside signer signs, and `podium attest import --statement <file> --signature <file>` builds the bundle from the signature, because no Sigstore tool signs with ML-DSA-87. cosign signs with a P-384 key that it imports. [Sign in other environments](../../signing-and-attestation/authors/other-environments#sign-with-a-key) gives the recipes and the procedure that retires a P-256 key.
- Register a P-384 or an ML-DSA-87 key in a trust policy only after every registry and consumer that loads the policy runs 0.9.0, because a 0.8.0 registry refuses to store or start with such a policy and a 0.8.0 consumer refuses to load it. For an ML-DSA-87 key, also wait until every SDK consumer runs on Node 24.15.0 or a later Node 24 release, or Node 26 or later, or on `cryptography` 48 or later built against OpenSSL 3.5 or later. An SDK on an older runtime refuses a policy whose rule above `none` names such a key with `config.signature_provider_unavailable`.
- Announce each change of a layer's signers to the consumers whose `podium sync` targets set `pin_signers`, because a change of the signer set refuses their sync until they acknowledge it.
- **Timestamp option.** Decide for each Sigstore instance whether to set `timestamp: required`, which refuses the integrated time of a Rekor v1 signed entry timestamp as the time of a certificate-signed bundle and requires an RFC 3161 timestamp. The registry reads `sigstore.public_good.timestamp` and the `timestamp` key of each `sigstore.instances` entry; consumers read the `public_good` and instance `timestamp` members of their policy files. The default stays `optional`. GitHub Actions provenance for public repositories carries only a signed entry timestamp today, so `required` on `public-good` refuses it. [Configuration → Timestamp option](../../reference/configuration#timestamp-option) describes the option.
- Turn the option on only after every registry replica runs 0.9.0, and set it the same way on every replica, because the option is part of the key under which a registry records a verified link and replicas that disagree re-evaluate each other's links. The next start re-evaluates the stored links, and an artifact whose only verified bundle relied on a signed entry timestamp is then served as `failed`.
- A consumer policy file that holds the `public_good` member or an instance `timestamp` member breaks the sync of teammates on 0.8.0, which refuse unknown members, so a team upgrades together before adding it.

**Rolling back to 0.8.0.** Remove P-384 and ML-DSA-87 keys from every trust policy before reverting, keeping a P-256 key, because 0.8.0 refuses such a policy. A 0.8.0 registry ignores `sigstore.public_good` and the instance `timestamp` key without a warning and accepts signed entry timestamps again. Remove the `public_good` and `timestamp` members from consumer policy files before reverting a consumer, because 0.8.0 refuses them.

### SHA-384 webhook signatures and STARTTLS for notification email

Outbound webhook deliveries and signed notification webhook requests carry a second signature header, and the email notification provider takes a STARTTLS setting. Nothing an existing receiver or relay does has to change.

- Every outbound webhook delivery carries `X-Podium-Signature-384: sha384=<hex>`, the HMAC-SHA-384 of the body under the receiver's secret, beside the unchanged `X-Podium-Signature: sha256=<hex>`. A notification webhook request carries both headers when `PODIUM_NOTIFICATION_WEBHOOK_SECRET` is set. Move each receiver to the SHA-384 header when convenient. [Verify a delivery](outbound-webhooks#verify-a-delivery) gives the check.
- `PODIUM_NOTIFICATION_SMTP_TLS` takes `opportunistic`, the default and the 0.8.0 behavior, or `required`, which sends no notification email when the relay does not offer STARTTLS. Any other value, and a value of white space alone, refuses the start with `config.invalid`. [STARTTLS for notification email](observability#starttls-for-notification-email) describes the setting.

**Rolling back to 0.8.0.** 0.8.0 sends only `X-Podium-Signature: sha256=`, so re-enable SHA-256 verification on each receiver that verifies only the SHA-384 header before reverting. 0.8.0 ignores `PODIUM_NOTIFICATION_SMTP_TLS` and sends notification email over opportunistic STARTTLS, so treat notification email as opportunistic until 0.9.0 runs again.

### Signed release checksums

0.9.0 is the first release that publishes `SHA384SUMS` with an ML-DSA-87 signature and an ECDSA P-384 signature. Nothing has to change on a deployment.

- Verify a download against `SHA384SUMS` with OpenSSL, as [Verifying a release](verifying-releases) describes. OpenSSL 3.5 or later verifies the ML-DSA-87 signature, and earlier releases verify the P-384 signature.
- The workflow that `podium attest init` 0.9.0 writes installs `podium` only after it verifies the release's P-384 signature and the binary's line in `SHA384SUMS`, beside the build provenance check. A workflow that 0.8.0 wrote keeps installing 0.8.0 with the build provenance check alone, and works as before. Run `podium attest init --force` with 0.9.0 to move a repository to the new check.
- A `podium` binary built from source before the 0.9.0 tag writes a workflow that installs 0.9.0, which fails until 0.9.0 is published.

**Rolling back to 0.8.0.** Nothing to undo. A workflow written by 0.9.0 keeps installing 0.9.0.

## 0.8.1 (unreleased)

### The cryptography profile and the posture table

`PODIUM_CRYPTO_PROFILE` takes `default` or `cnsa2`, and `PODIUM_CRYPTO_EXCEPTIONS` names the surfaces where a `cnsa2` process accepts other cryptography. A deployment that sets neither variable runs as `default`, and nothing changes for it apart from the posture table. [Cryptography profile](../../reference/configuration#cryptography-profile) describes both settings.

- **Required:** Remove an empty or white-space `PODIUM_CRYPTO_PROFILE` value from every environment. The registry, `podium-mcp`, and every `podium` command but `podium version` refuse it with `config.invalid` rather than read it as unset.
- **Required:** Remove an unknown surface name from `PODIUM_CRYPTO_EXCEPTIONS`. The registry, `podium-mcp`, and the `podium` commands check the list under both profiles and refuse an unknown surface, a level other than `:cnsa1`, `:cnsa1` on `signing` or `content-pin`, and a surface named twice.
- The registry and `podium-mcp` log a posture table at start, one `posture:` line per surface, under both profiles. The table warns about an Ed25519 registry or anchor key, a `podium-mcp` key set that holds an Ed25519 key beside an ML-DSA-87 key, an ECDSA P-256 key-based signer in a trust policy, an `ES256` or `EdDSA` runtime key, a P-256 or Ed25519 client certificate key, and a registry audit chain on version 1. Under `default` the warnings refuse nothing. The log also warns at the first use of an Ed25519 or ECDSA P-256 key that the SSH agent offers for a Git fetch, and logs a notice when a refresh of the `public-good` trusted root changes its keys. Read the table after the upgrade. The warning for an Ed25519 signing key is a `posture: WARNING: signing:` line, and log rules that matched the earlier `WARNING: registry signing key` line match the new text.
- Under `cnsa2`, the registry refuses to start with `config.crypto_profile_violation` when its own configuration uses cryptography the profile refuses, and the one refusal lists every violation with the entry that admits it. Start with the entries the refusal names, plus an entry for each surface whose peer lacks CNSA 2.0 support, then remove each entry that the posture marks as covering no startup violation. `podium-mcp`, `podium sync`, and `podium verify` refuse a signer of their own attestation policy files the same way.
- Under `cnsa2`, a process also refuses at use what the profile refuses, as [Refusals at use](../../reference/configuration#refusals-at-use) lists. Before a registry moves to `cnsa2`, rotate its signing key to ML-DSA-87 so it serves version 4 delivery records, which a `cnsa2` consumer needs; replace `sha256:` content pins with `sha384:` pins; move webhook and notification receivers to `X-Podium-Signature-384`, or keep a bare `webhooks` entry until they move; and replace certificate signers and P-256 key-based signers in stored trust policies, whose ingest cycles otherwise fail with `ingest.attestation_policy_invalid` (`crypto_profile`). Under `cnsa2` the registry skips every JWKS key but an ML-DSA-87 `AKP` key unless `identity` has an entry, so an identity provider that publishes no such key needs `identity` or `identity:cnsa1`, or the start fails.
- Under `cnsa2`, the registry and the `podium-mcp` local audit stream write `audit-event.v2` records, and the registry records the audit marker, which keeps the deployment on version 2 after the profile is removed. Move audit receivers to version 2 before the change.
- Under both profiles, the registry logs a warning the first time it fetches a JWKS key that is an `EC` key on P-256 or an `OKP` key on Ed25519.
- The Python and TypeScript SDKs read both variables at construction. Under `cnsa2` an SDK client refuses an `https` registry URL unless `PODIUM_CRYPTO_EXCEPTIONS` names `registry-client`, because an SDK cannot restrict the TLS of its runtime, and it refuses a caller-supplied `fetcher` or `opener` unless the surfaces it serves have entries. An SDK application that inherits `PODIUM_CRYPTO_PROFILE=cnsa2` from a shell that exports it for `podium-mcp` is subject to these rules. [Cryptography profile](../../consuming/custom-via-sdk#cryptography-profile) lists them.
- A release before 0.9.0 ignores both variables and runs as `default` without a warning.

**Rolling back to 0.8.0.** 0.8.0 ignores `PODIUM_CRYPTO_PROFILE=cnsa2`, so treat a rolled-back deployment as not under `cnsa2` until it runs 0.9.0 again.

### Stored tenant floors that break a floor rule

A multi-tenant registry now applies every [floor rule](../../signing-and-attestation/registry/tenant-floor#refused-floors) to the trust floor it reads from a tenant row. 0.8.0 applied only the mode rules on read, so it applied a floor as stored when the floor named an unknown or repeated required type, a signer entry with no issuer or with both owner members, or an instance that `sigstore.instances` does not configure. The last case arises when an operator removes an instance from `sigstore.instances` after a tenant floor named it.

After the upgrade, the registry cannot read such a floor. The ingest cycles of the tenant's layers fail, and loads of their verified versions, layer registrations, trust updates, and the trust floor read answer `500 registry.unavailable`. The start re-evaluates every stored layer of every tenant, so a start stops with an error that names the tenant and the rule when any tenant that holds such a floor has a stored layer, a layer under `trust_mode: none` included. A start with `--layer-path` also stops when the `default` tenant holds such a floor. A tenant with such a floor and no stored layer stops no start, and the start logs a warning that names the tenant and the rule.

Before the upgrade, list the floor of each tenant with `GET /v1/admin/tenants` as the operator, and correct each floor that breaks a rule with `PATCH /v1/admin/tenants/{id}`. Before removing an instance from `sigstore.instances`, remove it from every tenant floor that names it. A registry that already stops at the start recovers in this order: add the instance back to `sigstore.instances`, start the registry, repair the floor with `PATCH /v1/admin/tenants/{id}`, and then remove the instance.

## 0.8.0

0.8.0 is a rollback floor. Every 0.7.0 process stops before the first 0.8.0 process starts, and a rollback to 0.7.0 restores the backup that the upgrade takes, as [Rollback floor for per-layer keys](#rollback-floor-for-per-layer-keys) describes. The rollback notes below concern consumers, such as podium-mcp, `podium sync`, the SDKs, and the CLI. Rollback step 6 lists the changes a consumer needs after a restore.

### Upgrade checklist

This list names each change of 0.8.0 that needs an action or a decision, grouped by when and where it applies. An item that starts with **Required:** names a change that refuses a start, a render, or a command, or breaks a client, until the item is handled. Each item links to the subsection that holds the detail.

**Before the upgrade**

- **Required:** Plan the upgrade as a rollback floor. Every 0.7.0 process stops before the first 0.8.0 process starts, and a rollback restores the backup that the upgrade takes and loses every write made after it ([Rollback floor for per-layer keys](#rollback-floor-for-per-layer-keys)).
- **Required:** Rewrite each `${NAME}` reference in `registry.yaml` whose variable can be unset or empty as `${NAME:-default}` or `${NAME:-}`, and write a literal `${` as `$${`. Rewrite each `$${` already in the file that should keep the 0.7.0 reading, because 0.7.0 read `$${NAME}` as `$` followed by the value of `NAME`. An unset or empty variable refuses the start ([`${NAME}` references in `registry.yaml`](#name-references-in-registryyaml-backward-incompatible)).
- **Required:** Check each replica's environment with `podium config show --server`, which prints a warning for each value this item names. It does not report every startup refusal: an unrecognized `PODIUM_IDENTITY_PROVIDER` and a `PODIUM_METRICS_TOKEN` shorter than 32 characters, for example, refuse the start without a warning from it. An environment value now wins over `registry.yaml` whatever it holds, and a security setting of white space alone, an integer or duration that does not parse or lies outside its range, including a setting this release adds, and `PODIUM_VECTOR_SEARCH_MAX_ROWS=0` refuse the start ([Environment values over `registry.yaml`](#environment-values-over-registryyaml)).
- **Required:** Set `PODIUM_IDENTITY_PROVIDER` to `oidc-jwt`, `trusted-headers`, `injected-session-token`, `external`, or `none`, because any other value refuses the start. A registry with `external` on a non-loopback bind also sets `PODIUM_ALLOW_PUBLIC_BIND=true` ([Identity provider values the registry does not recognize](#identity-provider-values-the-registry-does-not-recognize)).
- **Required:** Keep the identity provider a registry ran with, or set `PODIUM_ALLOW_IDENTITY_PROVIDER_REMOVAL=true` for the one start that drops it, because a later start without it exits with `config.identity_provider_removed` ([Start without the identity provider a registry ran with](#start-without-the-identity-provider-a-registry-ran-with)).
- **Required:** Set `PODIUM_DEFAULT_LAYER_VISIBILITY` to `public`, `organization`, or `private`. The value `users` refuses the start ([Users entry of a user-defined layer](#users-entry-of-a-user-defined-layer-and-the-users-default-visibility)).
- **Required:** Rename each `registry.yaml` layer whose ID breaks the layer ID rule, and each `--layer-path` or filesystem-registry directory whose name derives no valid ID or the ID of another directory, because either refuses the start ([Layer ID rule](#layer-id-rule)).
- **Required:** Remove empty entries and entries that hold a control character from the `users` and `groups` lists of `registry.yaml` and `.layer-config`, because they refuse the start. Give each stored layer whose empty entry admitted anonymous callers `public: true` or the entries it is meant for ([Visibility entries that are empty or hold a control character](#visibility-entries-that-are-empty-or-hold-a-control-character)).
- **Required:** Correct each trust policy, `PODIUM_LAYER_TRUST_*` value, and Sigstore or attestation setting the deployment already sets, because an invalid value refuses the start ([Signing and attestation in the registry](#signing-and-attestation-in-the-registry)).
- **Required:** Keep a `PODIUM_SCIM_STORE_PATH` file in a writable directory, because the start renames it, and remove its duplicate users and groups. On a multi-tenant registry, rewrite `PODIUM_SCIM_TOKENS` as `<org>=<token>` entries with one token of at least 16 characters per organization ([SCIM directories per tenant](#scim-directories-per-tenant)).
- **Required:** On a registry that binds a non-loopback address, or declares a proxy in front of it, set `PODIUM_METRICS_TOKEN` (at least 32 characters) and add it to the scrape job, or set `PODIUM_METRICS_ADDR` to a loopback address, because the registry otherwise serves no `/metrics`. A `PODIUM_METRICS_ADDR` that is not a loopback address also needs the token ([Protected metrics endpoint](#protected-metrics-endpoint)).
- **Required:** Where layer access depends on an email `users:` entry or a SCIM `userName`, confirm that the tokens carry `email_verified: true`. Otherwise change those entries to subjects, as Microsoft Entra ID requires, or set `PODIUM_ACCEPT_UNVERIFIED_EMAIL=true` ([Email matching requires `email_verified`](#email-matching-requires-email_verified)).
- **Required:** Correct the malformed `podium:` scopes the identity provider issues, such as `podium:read`, `podium:Load:finance/*`, or a scope with an `@layer:` qualifier, because a token whose only `podium:` scopes are malformed reaches no artifact ([Malformed `podium:` scopes](#malformed-podium-scopes)).
- **Required:** Have each sender that signs `github` layer deliveries send `X-Hub-Signature-256`, and each sender that signs `bitbucket` layer deliveries itself send `sha256=<hex>` in `X-Hub-Signature` ([Layer write and webhook refusals](#layer-write-and-webhook-refusals)).
- **Required:** Raise `PODIUM_REQUEST_MAX_BODY_BYTES` where a client sends request bodies over 4 MiB, or a Git host sends deliveries over 4 MiB, which 0.7.0 refused above 1 MiB, because a larger body is refused with `413 registry.request_too_large` ([Request body limit and canonical ID length](#request-body-limit-and-canonical-id-length)).
- **Required:** Move automation that changes a declared layer's visibility, source, owner, order, or registration through the API to `registry.yaml`, because the API refuses those writes with `400` ([Writes on declared layers](#writes-on-declared-layers)).
- Run `podium lint --registry <path>` from a 0.8.0 `podium` binary on each filesystem layer and on a checkout of each `git` layer, because a 0.7.0 `podium lint` passes the artifacts that 0.8.0 refuses. Fix each artifact it refuses: an ID over 1024 characters or with a control character, an `mcp-server` name outside ASCII letters, digits, `_`, and `-`, a skill without a `SKILL.md` that parses, frontmatter that does not decode, an unreadable file of an unparseable package, and a name that resolves to `.git` or `.podium`. Ingest refuses such artifacts after the upgrade ([Request body limit and canonical ID length](#request-body-limit-and-canonical-id-length), [MCP server names](#mcp-server-names-and-encoded-harness-configuration), [Skills whose `SKILL.md` is missing](#skills-whose-skillmd-is-missing-or-does-not-parse), [Frontmatter](#frontmatter-that-does-not-decode-as-yaml-data), [Files of an unparseable package](#files-of-an-unparseable-package-that-cannot-be-read), and [Names that resolve to `.git`](#names-that-a-filesystem-resolves-to-git-or-podium)).
- Fix each `DOMAIN.md` that a 0.8.0 `podium lint --registry <path>` reports as unparseable on each filesystem layer and on a checkout of each `git` layer, and add a frontmatter block to a prose-only `DOMAIN.md`, because the registry hides such a folder ([`DOMAIN.md` files that do not parse](#domainmd-files-that-do-not-parse)).
- Publish at a new version each package that declares its version and carries an `ARTIFACT.md` below a dot-prefixed directory, such as `.claude/ARTIFACT.md`, or delete those files, because the package's content hash changes and ingest refuses the new content at the version 0.7.0 stored with `ingest.immutable_violation` ([`ARTIFACT.md` below a dot-prefixed directory](#artifactmd-below-a-dot-prefixed-directory-of-a-package)).
- Remove CDN and caching-proxy rules that override the registry's `Cache-Control` for `/objects/` or `/v1/`, because such a rule serves one caller's response to another ([Private cache headers on registry responses](#private-cache-headers-on-registry-responses)).
- Set `PODIUM_GIT_FETCH_TIMEOUT` above the full clone time of the largest `git` layer when that exceeds 10 minutes, and point each layer that tracks a shallow mirror at a repository with the full history ([Git snapshot deadline](#git-snapshot-deadline) and [Bounded Git fetch](#bounded-git-fetch)).
- Give each load balancer that checks `/readyz` a health-check timeout above 2 seconds, such as `timeout check` on HAProxy, and a check interval times failure threshold below the drain delay. Raise each process supervisor's stop timeout to cover the 5-second drain delay ([Readiness during an object-store outage](#readiness-during-an-object-store-outage) and [Drain before shutdown](#drain-before-shutdown-and-chart-disruption-controls)).
- List the SCIM users whose `active` is `false`, the users whose `userName` values differ only in letter case, and the groups that share a `displayName`, and delete the duplicates the identity provider no longer manages ([SCIM deactivation and PATCH](#scim-deactivation-and-patch) and [SCIM resource ids and name uniqueness](#scim-resource-ids-and-name-uniqueness)).
- Compare each user-defined layer's owner with the subject the identity provider issues, because the implicit `users` entry of such a layer matches the subject only ([Users entry of a user-defined layer](#users-entry-of-a-user-defined-layer-and-the-users-default-visibility)).
- Review the visibility of each `git` layer whose `root` ends in `/`, because such a layer serves its artifacts for the first time after the upgrade ([Source changes of a `git` layer](#source-changes-of-a-git-layer)).
- Review each tenant's audit-volume cap against its write activity, because every audit event a request emits now counts and the replicas share the count ([Audit-volume count shared across replicas](#audit-volume-count-shared-across-replicas)).
- Decide on the new identity settings: `PODIUM_IDP_GROUP_MAPPING_STRICT=true` for an identity provider that lets users choose group claim values, `PODIUM_EXPECTED_ORGANIZATION` for a single-tenant registry whose identity provider authenticates other organizations, and `PODIUM_OAUTH_JWKS_STALE_GRACE_SECONDS` for a window longer than 300 seconds during an issuer outage ([Strict group mapping](#strict-group-mapping), [Organization visibility](#organization-visibility-on-a-single-tenant-registry), and [Cached JWKS](#cached-jwks-during-an-issuer-outage)).
- Set `PODIUM_REPLICA_NAME` where host names carry personal or internal names, because the registry stores and logs the replica name ([Background passes across replicas](#background-passes-across-replicas)).

**The upgrade**

- **Required:** Stop every 0.7.0 process, take the backup, run `podium-server layer-keys migrate`, and then start 0.8.0. Every store other than the default single-node SQLite layout refuses the start with `config.layer_keys_migration_required` until the migration runs ([Upgrade procedure](#upgrade-procedure)).
- **Required:** Run the migration with the registry's `PODIUM_PGVECTOR_DSN` when pgvector is in a separate database, and with every pgvector or sqlite-vec database reachable, because a run that cannot open one refuses with `config.vector_store_unavailable` ([What the key migration changes](#what-the-key-migration-changes)).
- **Required:** Save `GET /v1/webhooks` of each tenant before the stop, and register the receivers of the 0.7.0 file again with `POST /v1/webhooks` once 0.8.0 serves, then unset `PODIUM_WEBHOOK_STORE_PATH`. 0.8.0 reads no receiver file, and an event it records before a receiver is registered is not delivered to that receiver ([Outbound webhook receivers in the metadata store](#outbound-webhook-receivers-in-the-metadata-store)).
- Run the `sign-stored-rows` dry run and the run with the same release, because the plan digest of 0.8.0 covers each row's layer ([What the key migration changes](#what-the-key-migration-changes)).
- Before a rollback stops 0.8.0, record the security changes, the webhook receivers, and the layer objects. Then restore the backup with the routes closed and one 0.7.0 replica, and apply the webhook receiver changes first, the security changes next, and the consumer lock edits last, as the procedure lists them ([Rollback to 0.7.0](#rollback-to-070)).

**After the upgrade**

- After every replica has started, run a full provisioning cycle from each identity provider, reactivate each SCIM user that should keep its grants, and remove `PODIUM_SCIM_STORE_PATH` ([SCIM directories per tenant](#scim-directories-per-tenant) and [SCIM deactivation and PATCH](#scim-deactivation-and-patch)).
- Run `podium admin reembed` with no flags in each tenant to rebuild the domain embeddings. On Weaviate Cloud, re-create a collection whose `tenantId` property uses `word` tokenization first ([Domain embeddings per layer](#domain-embeddings-per-layer) and [Vector search restricted to visible layers](#vector-search-restricted-to-visible-layers)).
- Move each layer that `podium layer list` marks `invalid_id: true` to a valid ID, register its new webhook URL on the Git host, and unregister the old ID ([Layer ID rule](#layer-id-rule)).
- Make each outbound webhook receiver deduplicate on `X-Podium-Delivery-Id`, because delivery is at least once ([Outbound webhook receivers in the metadata store](#outbound-webhook-receivers-in-the-metadata-store)).
- Update monitors: watch for `object_store` in the `degraded` list of `/readyz`, raise the thresholds on `podium_visibility_denied_total` and the SIEM rules on `visibility.denied`, which now count missing IDs, and alert on `podium_layer_purge_deferred_total` summed across replicas ([Readiness during an object-store outage](#readiness-during-an-object-store-outage), [Protected metrics endpoint](#protected-metrics-endpoint), and [Background passes across replicas](#background-passes-across-replicas)).
- Update scripts: search the registry log for the `trace_id` of a failure in place of matching error text, expect `404` for a write to a hidden layer and `401` for every rejected webhook delivery, match the new `superseded:` line, and match the `registry.yaml:` prefix in `podium config show --server` ([Messages of failures inside the registry](#messages-of-failures-inside-the-registry), [Layer write and webhook refusals](#layer-write-and-webhook-refusals), [Source changes of a `git` layer](#source-changes-of-a-git-layer), and [Sources in `podium config show --server`](#sources-in-podium-config-show---server)).
- Run storage dashboards as a tenant admin with an unscoped token, or read `usage.scope` from `GET /v1/quota` ([Storage usage in the quota read](#storage-usage-in-the-quota-read)).
- Unregister again each layer that a 0.7.0 update or reorder registered again after its unregister, because such a layer stays registered ([Writes on an unregistered layer](#writes-on-an-unregistered-layer)).
- Reingest each layer whose `DOMAIN.md` files changed or were deleted before the upgrade ([`DOMAIN.md` records of unregistered layers](#domainmd-records-of-unregistered-layers)).
- Rename or remove an artifact that a layer now stores as its own copy of another layer's ID when the layer is not meant to hold a copy ([Copies of one ID at ingest](#copies-of-one-id-at-ingest)).
- Sign each layer's artifacts in an attestation bundle of their own, because a bundle that names a version hidden from a caller is withheld from that caller ([Attestation bundles that name another layer's versions](#attestation-bundles-that-name-another-layers-versions)).
- Raise `PODIUM_SESSION_PIN_LIMIT` or `PODIUM_SESSION_PIN_IDLE_TIMEOUT` for sessions that last longer than a day or keep more pins than the limit ([Session pins per tenant and caller](#session-pins-per-tenant-and-caller)).
- Leave out records whose `caller.client.purpose` is `preview` from audit queries that count search hits ([Search hits of the web UI](#search-hits-of-the-web-ui)).

**Helm chart and GitOps**

- **Required:** Run the upgrade as separate `helm upgrade` steps: `replicaCount=0` with `migration.previousImage`, then `migration.mode=layer-keys` with a `--timeout` longer than the migration, then the serving values. Under Argo CD, commit the same values one sync at a time ([Upgrade procedure](#upgrade-procedure)).
- **Required:** Pass neither `--atomic` nor `--rollback-on-failure`, and run no `helm rollback` or Argo CD revert before the backup is restored. A rollback uses `helm upgrade` with the 0.7.0 chart and the closed values ([Upgrade procedure](#upgrade-procedure) and [Closed routes](#closed-routes)).
- **Required:** Move `PODIUM_SHUTDOWN_DRAIN_DELAY` and `PODIUM_SHUTDOWN_TIMEOUT` from the secret and from `extraEnv` to `shutdown.drainDelaySeconds` and `shutdown.timeoutSeconds`, because a render whose `extraEnv` names either fails ([Drain before shutdown](#drain-before-shutdown-and-chart-disruption-controls)).
- **Required:** Put `PODIUM_METRICS_TOKEN` in the secret that `existingSecret` names and send it as a bearer token from the scrape job, because the chart binds a non-loopback address and renders no port for `PODIUM_METRICS_ADDR` ([Drain before shutdown](#drain-before-shutdown-and-chart-disruption-controls)).
- **Required:** Set `config.allowPublicBind=true` on a release whose identity provider is `external`, because the chart binds a non-loopback address ([Identity provider values the registry does not recognize](#identity-provider-values-the-registry-does-not-recognize)).
- Leave room in the cluster for the surge pods of a rollout and for the replacement pod of a node drain, because `maxUnavailable` defaults to `0` and the chart renders a PodDisruptionBudget from two replicas ([Drain before shutdown](#drain-before-shutdown-and-chart-disruption-controls)).
- Enable pruning on the Argo CD Application, so the PodDisruptionBudget leaves the cluster when `replicaCount` drops below 2 ([Drain before shutdown](#drain-before-shutdown-and-chart-disruption-controls)).
- Set `strategy.type: Recreate` on a single replica with a ReadWriteOnce `objects` claim ([Drain before shutdown](#drain-before-shutdown-and-chart-disruption-controls)).

**Consumers (podium-mcp, podium sync, SDKs, CLI)**

- **Required:** Add `PODIUM_MATERIALIZE_ROOT` to every MCP entry that launches `podium-mcp`: the project directory, or `none` for a host with no project directory ([Required materialization root of podium-mcp](#required-materialization-root-of-podium-mcp)).
- **Required:** Upgrade every `podium-mcp` to 0.8.0 with the registry, because the registry refuses earlier releases under the built-in `mcp` minimum ([Client version floor](#client-version-floor)).
- **Required:** Repair or remove each `sync.yaml` that does not parse or uses YAML anchors or aliases, and each `~/.podium/sync.yaml` or machine file that holds a key the schema does not name, because `podium-mcp`, `podium sync`, and the SDKs refuse it ([Attestation check in podium-mcp](#attestation-check-in-podium-mcp) and [YAML anchors and aliases in `sync.yaml`](#yaml-anchors-and-aliases-in-syncyaml)).
- **Required:** On a Linux host whose accounts exist only in LDAP, SSSD, or another directory service, set `PODIUM_REGISTRY` or `--registry` in the harness entry and move the protective policy to `/etc/podium/sync.yaml` ([Attestation check in podium-mcp](#attestation-check-in-podium-mcp)).
- **Required:** Replace each workspace `.podium` symbolic link with a directory, and each merged or injected harness file that links outside the target with a regular file ([Workspace `.podium` that is a symbolic link](#workspace-podium-that-is-a-symbolic-link)).
- **Required:** Read `error.data.code` from a failed MCP `resources/list` or `resources/read`, which is now a JSON-RPC error ([Errors of MCP resource requests](#errors-of-mcp-resource-requests)).
- **Required:** Deliver `mcp-server` artifacts with `podium sync` or an SDK, because the MCP server no longer returns them ([`mcp-server` artifacts through the MCP server](#mcp-server-artifacts-through-the-mcp-server)).
- **Required:** Move TypeScript SDK applications to Node.js 22.22.2 or later, 24.15.0 or later, or 26 or later, and install the pinned Sigstore peer dependencies for a policy above `none` ([Node.js releases of the TypeScript SDK](#nodejs-releases-of-the-typescript-sdk) and [Attestation check in the TypeScript SDK](#attestation-check-in-the-typescript-sdk)).
- **Required:** Remove from each marketplace repository the files that the first 0.8.0 render names, and rename a marketplace plugin whose name is not portable or that shares a name with another plugin without regard to case ([File hashes in the sync lock](#file-hashes-in-the-sync-lock) and [Author attestation in `podium sync`](#author-attestation-in-podium-sync-marketplace-renders-and-podium-verify)).
- **Required:** Rename one of two artifacts that write one output, or give an `mcp-server` a distinct `name`, because a marketplace render fails on the contest and `podium sync` keeps only the ID that sorts last ([Artifacts that write one output](#artifacts-that-write-one-output)).
- **Required:** Rename each `mcp-server` artifact whose name equals a server in the operator's own harness configuration, such as `github` in `.mcp.json`, or rename that entry, because the sync refuses the artifact with `materialize.untranslatable` and `details.constraint: "operator_entry"` ([MCP server names](#mcp-server-names-and-encoded-harness-configuration)).
- **Required:** Rename each artifact or resource with a path segment that is not a portable name, such as `CON` or `a.`, because every sync refuses it ([Author attestation in `podium sync`](#author-attestation-in-podium-sync-marketplace-renders-and-podium-verify)).
- **Required:** Pass `podium sign --content-hash` and `podium verify --content-hash` a lowercase `sha256:` or `sha384:` value ([SHA-384 digests in delivery record version 3](#sha-384-digests-in-delivery-record-version-3)).
- **Required:** Sign again under 0.8.0 each content hash whose 0.7.0 keyless envelope is kept outside Podium, because 0.8.0 verifies only Sigstore bundles ([Sigstore keyless signatures as Sigstore bundles](#sigstore-keyless-signatures-as-sigstore-bundles)).
- Allow PyYAML 6.0.1 or a later 6.x release, which podium-py now depends on, and install `podium-sdk[attest]` for a policy with certificate signers ([Attestation check in podium-py](#attestation-check-in-podium-py)).
- Read the exit status of `podium verify <artifact>`, which now also recomputes the delivery hash, and treat exit status 2 of `podium sync` as a configuration failure in CI ([Author attestation in `podium sync`](#author-attestation-in-podium-sync-marketplace-renders-and-podium-verify)).
- After the first `podium sync` with 0.8.0, delete by hand the out-of-scope files it names on standard error ([File hashes in the sync lock](#file-hashes-in-the-sync-lock)).
- Pin a version that another layer holds with the `layer` parameter, a `layer_pins` entry, or an `@layer:<layer-ref>` reference, and send a version in `version` in place of `@` in `id` ([Resolution of copies in several layers](#resolution-of-copies-in-several-layers) and [Entity tags and layer-qualified loads](#entity-tags-and-layer-qualified-loads)).
- Upgrade every binary that syncs a target before relying on its `delivery_record: 3` floor, and remove that line from each lock after a registry rollback ([Consumers of copies in several layers](#consumers-of-copies-in-several-layers)).
- Set `PODIUM_REQUIRE_LAYER_VERIFICATION=true` once every registry a consumer reaches runs 0.8.0 ([Consumers of copies in several layers](#consumers-of-copies-in-several-layers)).
- Remove each workspace overlay path that is a symbolic link where the overlay should stay empty, because 0.8.0 serves the artifacts and domains of the directory it names ([Filesystem layer paths that are symbolic links](#filesystem-layer-paths-that-are-symbolic-links)).
- Add `.podium/outputs.json.lock` to the `.gitignore` of each existing workspace ([Author attestation in `podium sync`](#author-attestation-in-podium-sync-marketplace-renders-and-podium-verify)).
- Run each `offline-only` `podium-mcp` once in another mode over the artifacts it needs, because 0.8.0 reads no resolution that 0.7.0 cached ([Resolution cache of podium-mcp per identity](#resolution-cache-of-podium-mcp-per-identity)).
- Upgrade `podium sync --watch` to 0.8.0, which resumes the event stream on any replica ([Change events across replicas](#change-events-across-replicas)).
- Expect `lint.shadowed_artifact` warnings in a CI check that runs `podium lint --fail-on warning` over layers that share an ID ([Copies of one ID at ingest](#copies-of-one-id-at-ingest)).

**Builds and plugins**

- **Required:** Build from source with Go 1.27.4 or later ([Builds and plugins](#builds-and-plugins)).
- **Required:** Rebuild each custom `RegistrySearchProvider` plugin against the changed vector SPI ([Builds and plugins](#builds-and-plugins)).
- **Required:** Have each sender of a custom Git provider plugin's deliveries sign in `X-Hub-Signature-256` ([Layer write and webhook refusals](#layer-write-and-webhook-refusals)).

### Rollback floor for per-layer keys

0.8.0 adds the layer to the keys of the stored artifact versions, the vector outbox, the attestation links, and the semantic overlap records, through the key migration `layer-keys-1`, and to the keys of the search vectors, through the key migration `vector-keys-1`, which runs after it. The key migration `layer-copies-1` runs last and lets two layers hold one artifact ID and version. The lowest version that runs against a store 0.8.0 has written to is 0.8.0, both for a rollback and for mixed-version replicas. A rollback to 0.7.0 restores the backup taken before the upgrade, and it loses every write that 0.8.0 made to the metadata store after the upgrade. 0.8.0 ships no downgrade command.

#### What the key migration changes

- The stored versions and the vector outbox are keyed by tenant, layer, artifact ID, and version. `layer-keys-1` adds a unique index over tenant, artifact ID, and version, which keeps one artifact version in one layer while the migration runs, and `vector-keys-1` adds the same index to a pgvector or sqlite-vec table.
- `layer-copies-1` drops every such index: the index of each tenant's stored versions, the index of the vector outbox, and the index of the pgvector or sqlite-vec table. From then on two layers can each hold a copy of one artifact version, as [Copies of one ID at ingest](#copies-of-one-id-at-ingest) describes. It does not wait for the work list of vectors under old IDs to empty, because each entry names its layer. On a new store it writes only its records.
- Each attestation link records the layer of the version it links, taken from the stored version that holds the link's artifact ID and version. A link whose version no row holds records no layer.
- An outbox row that 0.7.0 queued without a layer takes the layer of its stored version.
- The overlap records and overlap computations are emptied and created again with the layers of their artifacts. The startup pass of the semantic overlap check computes them again.
- The dependency edges gain an index by layer and depending artifact, `idx_deps_from`. Every open of the store creates that index where it is absent, so a `sign-stored-rows` Job that runs before the key migration, as in [Upgrading the chart from v0.4.0](#upgrading-the-chart-from-v040), creates it as well.
- The search vectors are keyed by tenant, layer, artifact ID, and version, as [Vector search restricted to visible layers](#vector-search-restricted-to-visible-layers) describes.

`layer-keys-1` runs as parts, each in one transaction: the whole store on SQLite, and each tenant's schema and then the `public` schema on Postgres. Each part writes a record, `layer-keys-1` on SQLite and `layer-keys-1/<tenant-id>` or `layer-keys-1/public` on Postgres, to the store's table of completed data migrations. `vector-keys-1` runs after every part of `layer-keys-1`: one part on SQLite, recorded as `vector-keys-1`, and on Postgres one part per tenant, recorded as `vector-keys-1/<tenant-id>`, followed by a key part, recorded as `vector-keys-1/key`. `layer-copies-1` runs after every part of `vector-keys-1`: one part on SQLite, recorded as `layer-copies-1`, and on Postgres one part per tenant, recorded as `layer-copies-1/<tenant-id>`, followed by `layer-copies-1/public`, which covers the vector outbox and a pgvector table in the metadata database, and `layer-copies-1/vectors` for a pgvector table in the database that `PODIUM_PGVECTOR_DSN` names when that is another database. With sqlite-vec in the SQLite store's file, the part and its record are one transaction. A pgvector part runs in the vector database under a transaction-scoped advisory lock and writes its record after it commits, so a second run waits for the lock and then finds the part's work done. `vector-keys-1` looks for the pgvector or sqlite-vec table whatever the vector settings say: in the SQLite store's file, and on Postgres in the metadata database and in the database that `PODIUM_PGVECTOR_DSN` names. A part is recorded only after the run has reached those databases and checked the tables it found. While a part has no record, a run that cannot open one of them refuses with `config.vector_store_unavailable` and writes no row and no migration record; once every part is recorded, a run skips such a database. Every start and run checks the key of each table it reaches whatever the records say, and when the key is in the earlier form it runs every part again, each claimed by deleting and inserting its record and capturing no re-key entry, or, where a start may not change the store, refuses as for a missing part. A layerless artifact vector that more than one stored version holds is deleted. Every start and run also looks for each of the unique indexes that `layer-copies-1` drops, whatever its records say. An index it finds is a part that must change, which it drops, or, where a start may not change the store, refuses as for a missing part. Such an index stands only on a store that `layer-keys-1` or `vector-keys-1` changed and on which `layer-copies-1` has not completed: 0.7.0 creates none, and neither does the schema setup of 0.8.0. A run that stops partway leaves the parts it committed, and the next run skips them. On Postgres a second run that starts at the same time waits for each part the first run holds and then skips it. On SQLite a second run waits up to 5 seconds, then fails without writing, and a later run finds the record.

- **Where a start runs it.** A part whose tables are already in the new form writes only its record, so a new store migrates at any start. A part that must change a key, an index, or rows runs at a start only on the SQLite store in the directory of the signing key file, which is the default single-node layout, and only after the start binds its listen address. Such a start whose bind fails runs no such part and exits with the bind error, because a failed bind can mean that another registry process, such as a 0.7.0 process that was not stopped, holds the address and serves the same file; the check does not detect a process that serves the file on another address. On every other store, the start exits before it serves, writes no row and no migration record beyond the additive schema setup, and reports `config.layer_keys_migration_required` with a message that names `podium-server layer-keys migrate`. A store that 0.7.0 wrote is refused whatever rows it holds, including one that holds tenants and layers and no artifact. A `vector-keys-1` part changes something when a pgvector or sqlite-vec index holds a vector to backfill or delete or the old key, and when the store holds a stored version, for which it writes a work-list entry. A `layer-copies-1` part changes something when it finds a unique index over tenant, artifact ID, and version to drop.
- **The command.** `podium-server layer-keys migrate`, or `podium admin layer-keys migrate` where the `podium` binary is installed, reads the configuration a registry start reads, runs every missing part, prints one line per part it committed, and exits without binding a listen address. It opens neither the vector backend nor the embedding provider, so it needs no embedding provider API key and no `PODIUM_NO_EMBEDDINGS`. A rerun prints that it committed no part. Run it with the `PODIUM_PGVECTOR_DSN` of the registry when pgvector is in a separate database: a run without it reaches only the metadata database, and the next start that reaches the pgvector database refuses until the command runs again with it. The command sends no request to Pinecone, Weaviate Cloud, or Qdrant Cloud.
- **Tenant creation on Postgres.** Creating a tenant runs the tenant's part of each key migration before it writes the tenant, so a failed part leaves no tenant. Over an org schema that an earlier failed creation left in the 0.7.0 form and that holds stored versions, the creation cannot run the tenant's `vector-keys-1` part, which reaches the vector store. It then creates no tenant and is refused with `config.layer_keys_migration_required`. `POST /v1/admin/tenants`, and `podium admin tenant create` through it, answer `409` with the code in the error envelope and `retryable: false`, because a retry is refused the same way until the migration runs. `podium admin migrate-to-standard` prints the code on standard error and exits non-zero. Run `podium-server layer-keys migrate`, which runs the tenant's parts, and create the tenant again.
- **A store from a newer release.** A start, `layer-keys migrate`, and `podium admin migrate-to-standard` on its target exit with `config.store_from_newer_release` when the store records a `layer-keys-`, `vector-keys-`, or `layer-copies-` migration that the build does not know. The refusal writes nothing and names the record. Run the release that wrote the record, or restore the backup taken before its upgrade. A store that records a rollback floor above the build's floor level is refused earlier, when the store opens, as [Rollback floor recorded in the store](#rollback-floor-recorded-in-the-store) describes.
- **`podium admin migrate-to-standard`.** The command runs the migration on its target before it copies the first row, which on an empty target writes only the records, and copies each row with its layer. It reads a source that 0.7.0 or 0.8.0 wrote. It copies no vector and no re-key entry; the target registry computes its embeddings again.
- **`sign-stored-rows`.** The plan digest of a dry run covers each row's layer under a new tag, so a dry run of 0.7.0 and a run of 0.8.0 compute different digests. Run the dry run and the run with one release.

#### Upgrade procedure

Run the upgrade in a maintenance window. No 0.7.0 process may run beside a 0.8.0 process or start on the migrated store.

On Helm, every `helm upgrade` below passes the release's values file with `-f` and its per-step values with `--set`, and none passes `--reuse-values`, so a per-step value set in one step does not carry over to the next.

1. **Stop.** Before the stop, save the outbound webhook receivers of each tenant with `GET /v1/webhooks` and an admin token of that tenant. The list masks each secret, so a deployment that keeps receivers in memory also needs each receiver's secret from its own records. Stop every 0.7.0 process that uses the store. On Helm, run `helm upgrade` with this release's image, `--set replicaCount=0`, and `--set migration.previousImage=<the 0.7.0 image>`, and wait until no registry pod remains. A standalone registry stops its process.
2. **Back up.** Back up the metadata store and, for pgvector or sqlite-vec, the vector store, with the registry signing key that signs the store, as [Backup and restore](backup-restore) describes. On a single node this is the snapshot of the standalone directory. Back up the configuration as well: `registry.yaml`, the registry's environment, and on Helm the values file. Object storage needs no backup for this rollback, because objects are content-addressed and the registry deletes none. A managed vector backend needs no backup, because the rollback rebuilds it. Leave the webhook receiver file that `PODIUM_WEBHOOK_STORE_PATH` names in place: step 4 registers its receivers again, and a rollback to 0.7.0 reads it.
3. **Migrate.** On Helm, run `helm upgrade` again with this release's image, `--set replicaCount=0`, `--set migration.previousImage=<the 0.7.0 image>`, and `--set migration.mode=layer-keys`, which renders the migrate Job with `podium-server layer-keys migrate`. Helm waits on a hook Job only up to `--timeout`, 5 minutes by default, so pass a `--timeout` larger than the migration takes and larger than `migration.activeDeadlineSeconds` when that value is set. When Helm marks the release failed while the Job still runs, let the Job finish and run the step again, which skips the committed parts. Pass neither `--rollback-on-failure` (Helm v4) nor `--atomic` (Helm v3), because either reinstalls 0.7.0 over the migrated store, and never run `helm rollback` before the restore of the step 2 backup. A standalone registry runs `podium-server layer-keys migrate`, except on the default single-node layout, whose first start runs the migration.
4. **Start.** On Helm, run `helm upgrade` with the serving values, without `migration.mode`, at the usual replica count. Elsewhere, start 0.8.0. Upgrade every `podium-mcp` that uses the registry to 0.8.0 at the same time, because from this start the registry refuses a 0.7.0 `podium-mcp` under the built-in `mcp` minimum ([Client version floor](#client-version-floor)). 0.8.0 starts with no outbound webhook receiver, and an event it records before a receiver is registered is not delivered to that receiver. Register the receivers again with the loop in [Outbound webhook receivers in the metadata store](#outbound-webhook-receivers-in-the-metadata-store), as soon as the registry serves, and then unset `PODIUM_WEBHOOK_STORE_PATH`. To register them before any client or Git host reaches the registry, start with the values of [Closed routes](#closed-routes), register the receivers through the operator's access, and then run the start again with the serving values.
5. **Later upgrades.** An upgrade from 0.8.0 rolls as usual, unless a later release names a rollback floor of its own. A rollback from such a release to a build below its floor is refused at start, as [Rollback floor recorded in the store](#rollback-floor-recorded-in-the-store) describes.

A render that skips steps 1 to 3 starts no pod that serves 0.8.0: a 0.8.0 pod over a store that 0.7.0 wrote exits at start with `config.layer_keys_migration_required`, and the rollout does not progress. Under the default `RollingUpdate`, the 0.7.0 pods keep serving. Under `Recreate`, the 0.7.0 pods stop first, so the registry serves nothing until steps 1 to 3 run.

0.8.0 needs only the `layer-keys` mode of the migrate Job. A release whose upgrade also needs `sign-stored-rows` runs the two modes as separate steps. A store that a v0.4.0 registry wrote needs both, and [Upgrading the chart from v0.4.0](#upgrading-the-chart-from-v040) runs them in its step 4.

**GitOps controllers.** Argo CD runs the migrate Job as a PostSync hook. Run the upgrade as these value commits, and let each sync finish before the next commit:

1. Commit `replicaCount: 0` with this release's image and `migration.previousImage`. After the sync, wait until no registry pod remains, note the commit that held the 0.7.0 values, and take the backup of step 2.
2. Commit `migration.mode: layer-keys`, and capture the Job's log with the `kubectl` lines that [GitOps controllers](#gitops-controllers) gives for the dry run, writing it to `layer-keys.log`.
3. Commit the serving values, without `migration.mode`.

A sync that repeats the hook runs the migration again, which skips every committed part and writes nothing more.

**Docker Compose evaluation stack.** The stack's store is Postgres, so its first 0.8.0 start exits with `config.layer_keys_migration_required`. Stop the registry, back up the stack's database, for example with `docker compose exec postgres pg_dump`, rebuild the image, run the migration once through the registry service, and start the stack:

```bash
docker compose stop registry
docker compose build registry
docker compose run --rm registry layer-keys migrate
docker compose up -d
```

The stack's rollback follows [Rollback to 0.7.0](#rollback-to-070) with Compose commands: `docker compose stop registry`, a restore of the database from that backup, a checkout of the 0.7.0 tree, `docker compose build registry`, and `docker compose up -d`. The stack publishes the registry on `127.0.0.1:8080` only, which keeps its routes closed; a stack that publishes it further removes that mapping until the rollback opens the routes.

#### Closed routes

The rollback and the return to 0.8.0 run with the registry unreachable to clients and to Git webhooks, and the closure holds through every release operation of the procedure:

- **Helm.** Every `helm upgrade` of the procedure passes `--set ingress.enabled=false --set service.type=ClusterIP`, which the chart renders in place of the values file's routes. The procedure uses `helm upgrade` with the 0.7.0 chart from the `v0.7.0` tag, because `helm rollback` applies the Ingress and the Service of the earlier revision again.
- **Argo CD.** The same two values are committed, and stay committed until the procedure opens the routes.
- **Outside the release.** Remove every route that the release does not render, such as a gateway route, an external load balancer, or a DNS name.
- **Operator access.** Reach the registry with `kubectl port-forward` or from the registry host. The CLI keys its keychain tokens by the registry URL, which through the forward is `localhost`, so run the commands with `PODIUM_SESSION_TOKEN` or `PODIUM_SESSION_TOKEN_FILE` set.
- **SCIM.** The identity provider pushes a provisioning cycle, so the step that needs one adds, outside the release, a route that admits only the identity provider and only `/scim/v2/`, and removes it when the cycle ends.

#### Rollback to 0.7.0

The restore returns access control to the backup: grants revoked after the upgrade, tenants deactivated, visibility narrowed, users that SCIM deprovisioned, and rotated credentials and webhook secrets all return. The procedure keeps every route closed until each such change is applied again, and it runs 0.7.0 with one replica until then, because 0.7.0 keeps the SCIM directory per process.

1. **Record.** While 0.8.0 still runs:
   - List the security changes made after the backup from the audit sinks: the events `admin.granted`, which a revocation also emits, `layer.config_changed`, `layer.user_registered`, `tenant.managed`, `user.erased`, and `layer.attestation_mark_reset` with a time after the backup. Add the operator's own change records for any change those events do not cover.
   - Save the outbound webhook receivers of each tenant with `GET /v1/webhooks` and an admin token of that tenant. The list masks each secret, so take from the operator's records the secret of each receiver registered after the upgrade and of each receiver whose secret was rotated after it, and note each receiver deleted after the upgrade. On a registry that kept receivers in memory, take the secret of every receiver.
   - For the return to 0.8.0, save each layer's object with `podium layer show <id> > <id>.json`, each tenant's trust floor from `podium admin tenant list --json`, which prints the floor members, and a copy of the 0.8.0 configuration.
2. **Stop, close, and restore.** Close the routes and stop every 0.8.0 process: on Helm, `helm upgrade` with `replicaCount=0` and the closed values. Restore the metadata store and, for pgvector or sqlite-vec, the vector store from the upgrade's backup, with the signing key that the backup pairs with the store. Restore the 0.7.0 configuration from the same backup, because 0.8.0 reads `registry.yaml` references and empty environment values differently. The webhook receiver file that `PODIUM_WEBHOOK_STORE_PATH` names holds the receivers it held at the upgrade, because 0.8.0 neither reads nor writes it, so 0.7.0 delivers to them again, including receivers deleted under 0.8.0; step 4 deletes those before step 5 opens the routes. On Pinecone, Qdrant, or Weaviate, create the index or collection again. On a registry whose SCIM file the 0.8.0 start set aside, rename the newest file it set aside, `<path>.imported.<time>` or `<path>.unimported.<time>`, either of which can carry a `-<n>` suffix, back to the path `PODIUM_SCIM_STORE_PATH` names, and set `PODIUM_SCIM_TOKENS` to its 0.7.0 form with bare tokens.
3. **Start 0.7.0, closed, with one replica.** On Helm, run `helm upgrade` with the 0.7.0 chart from the `v0.7.0` tag, the restored values file, `replicaCount=1`, and the closed values. Delete the completed migrate Job, which a hook Job outside the release manifest leaves behind:

   ```bash
   kubectl delete job -l app.kubernetes.io/instance=podium,app.kubernetes.io/component=migrate
   ```

   Under Argo CD, commit the same values. Elsewhere, start one 0.7.0 process with no published route. From this start, 0.7.0 delivers outbound webhooks to the receivers of its file as the file held them at the upgrade, or to none when it kept receivers in memory.
4. **Apply the changes again.** Through the operator's access, from the list of step 1:
   - Compare `GET /v1/webhooks` of each tenant with the list that step 1 saved, by URL, event filter, `disabled`, and `debounce`. Delete each receiver that 0.8.0 had deleted with `DELETE /v1/webhooks/{id}`, register each receiver added under 0.8.0 with `POST /v1/webhooks` and its secret, and set each rotated secret again with `PUT /v1/webhooks/{id}`. Where `disabled` or `debounce` differs, set the saved value with `PUT /v1/webhooks/{id}`: the restored file holds each receiver as it stood at the upgrade, so a receiver disabled under 0.8.0 is enabled again. On a registry that kept receivers in memory, 0.7.0 starts with none, so register every receiver of the saved list with `POST /v1/webhooks` and its secret. Run this first, because the reingests below emit events that 0.7.0 delivers to every receiver it holds.
   - Revoke the grants with `podium admin revoke`, deactivate the tenants with `podium admin tenant deactivate`, narrow the visibility with `podium layer update`, unregister each layer that step 1 lists as unregistered after the backup with `podium layer unregister <id>`, and repeat each erasure with `podium admin erase`. Run these before the reingests below, so no reingest serves a layer that 0.8.0 had removed.
   - Rotate again every Git credential and webhook secret rotated after the backup, with `podium layer update --repo-token-file` and `--rotate-webhook-secret`, and give each Git provider its new secret.
   - Open the SCIM route of [Closed routes](#closed-routes), run a full provisioning cycle from each identity provider, which removes the users and memberships deprovisioned after the upgrade, and close the route again.
   - Reingest every layer with `podium layer reingest <id>`. On Pinecone, Qdrant, or Weaviate, run `podium admin reembed` once per tenant, with an admin credential of that tenant, because the 0.7.0 command takes no tenant flag.

   Every command of this step exists in 0.7.0.
5. **Open.** Before a second replica starts, give it a copy of the first replica's SCIM file at its `PODIUM_SCIM_STORE_PATH`, because a 0.7.0 replica starts from its own file; where that cannot be arranged, keep one replica. Then open the routes: on Helm, `helm upgrade` with the restored values file and no closed values; under Argo CD, commit the restored values; restore the routes outside the release.
6. **Consumers.**
   - On each `podium sync` target and marketplace render whose `.podium/sync.lock` records the top-level `delivery_record: 3`, including the lock committed in each marketplace repository, remove that line and leave the artifact entries as they are. The restored registry serves version 2 records, which such a target refuses before it writes until the line is gone ([Consumers of copies in several layers](#consumers-of-copies-in-several-layers)).
   - On each consumer whose podium-mcp accepted a `latest` answer after the upgrade, stop podium-mcp and run `podium cache reset-revisions`, because a registry restored from an earlier backup serves earlier ingest times.

After step 5, the replicas of a 0.7.0 registry again keep separate SCIM directories that each provisioning push updates only where it lands. That is a 0.7.0 limit that the rollback restores.

The rollback also returns the 0.7.0 behavior of controls that 0.8.0 added, whatever the configuration sets:

- 0.7.0 serves `/metrics` to every caller that reaches the API ([Protected metrics endpoint](#protected-metrics-endpoint)).
- 0.7.0 ignores `PODIUM_IDP_GROUP_MAPPING_STRICT`, so a group claim value with no entry in the mapping table passes through ([Strict group mapping](#strict-group-mapping)).
- 0.7.0 grants a deactivated SCIM user every group it belongs to ([SCIM deactivation and PATCH](#scim-deactivation-and-patch)).
- On a single-tenant registry, 0.7.0 ignores `PODIUM_EXPECTED_ORGANIZATION` and admits callers of every organization through `organization: true` ([Organization visibility on a single-tenant registry](#organization-visibility-on-a-single-tenant-registry)).
- 0.7.0 ignores `PODIUM_CLIENT_MIN_VERSIONS` and `client_min_versions`, so it admits again every client release that an operator minimum retired ([Client version floor](#client-version-floor)).

#### What a rollback loses

The restored store holds the state of the backup, and every write that 0.8.0 made to the metadata store after the upgrade is lost.

| Data | After the rollback |
|:--|:--|
| Artifact versions, `DOMAIN.md` records, and dependency edges ingested after the upgrade | Return when rollback step 4 ingests each layer's source again, in the form the source then holds. A version the source no longer holds does not return. A copy of an ID that another layer also holds does not return when 0.7.0 rejects it with `ingest.collision`, so every caller who sees the ID is served the copy that 0.7.0 accepted. A registry-assigned version is assigned again from the restored rows, so `0.0.0-auto.<N>` can name other bytes; a `sha256:` pin names the same bytes or nothing. |
| Layer registrations, updates, reorders, unregistrations, and restores made through the API | Lost. Layers declared in `registry.yaml` are written again at each start. A lost layer is registered again, and the registration generates a new webhook secret for the Git provider. |
| Tenants created, quota and trust-floor changes, and tenant deactivations | Lost. Rollback step 4 applies the deactivations again. |
| Admin and operator grants | Back to the backup. Rollback step 4 applies the revocations again. |
| The SCIM directory | Dropped with the restore. 0.7.0 reads the file that rollback step 2 renames back, and step 4 provisions the current state. |
| Usage counts | Lost for the days after the upgrade. |
| Attestation records, links, and root records | Dropped with the restore. 0.7.0 reads none of them. The return to 0.8.0 sets the policies and marks again. |
| Overlap records, pending embeddings, and migration records | Back to the backup. 0.7.0 computes overlap records and embeddings again from the rows it holds. |
| Removals and erasures made after the upgrade | Undone. A row, a layer, or a user's layers that 0.8.0 removed return as of the backup, and the next ingest of each source applies the removed-artifact rule again. Rollback step 4 unregisters the layers and repeats the erasures. Their audit redaction stays, because audit events live in their sinks. |
| Vectors | Collocated vectors return with the backup. Rollback step 4 rebuilds a managed backend. |
| Webhook receivers | Dropped with the restore, with their pending deliveries and debounce windows. 0.7.0 reads the receivers of its `PODIUM_WEBHOOK_STORE_PATH` file, which 0.8.0 left untouched, or holds them in memory. Rollback step 4 registers again a receiver registered under 0.8.0, deletes a receiver that 0.8.0 had deleted and the file still holds, and sets each rotated secret, disabled flag, and debounce window again. On a registry that kept receivers in memory, rollback step 4 registers every saved receiver. |

Audit events stay in their sinks, and object storage keeps every object. A sync lock that records `delivery_record: 3` needs the edit of rollback step 6, and a podium-mcp cache needs the reset of the same step.

#### Return to 0.8.0 after a rollback

The restored store is a 0.7.0 store, so the return is a new upgrade from 0.7.0. The trust policies, tenant floors, attestation marks, and attested commits that 0.8.0 stored through the API were dropped with the restore, so each layer falls back to `PODIUM_LAYER_TRUST_DEFAULT`, `none` by default, and the first cycle of a layer with no mark accepts any signed state.

1. **Upgrade, closed.** Run the [upgrade procedure](#upgrade-procedure) with the closed values on every `helm upgrade` and with the 0.8.0 configuration that rollback step 1 saved. Its step 2 takes a new backup of the restored store. The startup ingest runs only for `local` layers and takes their policy from that configuration, so confirm the source directory of each such layer that carries a policy before the start, because its first cycle has no mark.
2. **Apply the floors, then the policies and marks.** In this order:
   - On a multi-tenant registry, set each saved tenant floor with `PATCH /v1/admin/tenants/{id}`. A floor update re-evaluates every live layer of the tenant and requests no cycle, so it runs first: a layer whose own `trust_mode` is empty resolves its mode through the floor. A single-tenant registry takes its floor from `PODIUM_LAYER_TRUST_FLOOR_FILE` or `trust_floor` in the restored configuration and skips this item.
   - For each saved layer, run `podium layer update --id <id> --restore-trust-from <id>.json` with a 0.8.0 `podium` CLI, the release that adds `--restore-trust-from`. The update applies the saved policy, clears the attestation mark, and records the saved `attested_commit`, in one store write. It requests an ingest cycle of the layer only when it changes the stored trust policy, and that cycle reads the policy, the cleared mark, and the recorded commit. When the stored policy already equals the saved one, such as for a layer declared in `registry.yaml` with that policy, or for a layer whose saved policy is empty, no cycle runs: run `podium layer reingest <id>` for that layer. That cycle sets the mark again when the layer's mode resolves to `warn` or `require`; under `none`, the default, a cycle runs no attestation step and sets no mark.
     - The command reads only the object that `podium layer show` wrote for the layer that `--id` names: its `id` equals the `--id` value and its `source_type` is a non-empty string. It sends `trust_mode`, `trust_requirements`, `trust_require_types`, and `trust_layer_root`, clearing each that the object omits or holds as null, with the reset.
     - It sends the saved `attested_commit` only for a layer whose `source_type` is not `local`. For a `local` layer it sends no commit, and the reset clears the layer's recorded commit, which the layer's next cycle that passes the layer step records again.
     - It exits with status 1, sending nothing, when the file cannot be read or its content is refused: content that is not one JSON object, another layer's object, an object with no `source_type`, a member of the wrong type, or an `attested_commit` that the command would send and that is not 40 or 64 lowercase hexadecimal digits. The command sends no commit for a `local` layer, so this refusal never applies to one. Edit the file and run the command again: lower the commit name, or remove the member. A layer of a custom source type whose provider answers no lineage query refuses a commit; remove `attested_commit` from its file.
   - Check each layer: the policy members `trust_mode`, `trust_requirements`, `trust_require_types`, and `trust_layer_root` of `podium layer show <id>` equal those of the saved object, for example with `jq '{trust_mode, trust_requirements, trust_require_types, trust_layer_root, attested_commit}'` on both. For a layer that is not `local`, `attested_commit` equals the saved commit or names a commit that descends from it, because the requested cycle records the attested commit of the source's current signed state. A `local` layer's `attested_commit` stays empty until its next cycle. Check each tenant's floor in `podium admin tenant list --json` the same way.
   - On a single-tenant registry, the start imports the SCIM file again, and on a multi-tenant registry it sets the file aside and imports nothing. On either kind, open the SCIM route, run a full provisioning cycle from each tenant's identity provider, and close it.
3. **Open.** Open the routes with the serving values, and restore the routes outside the release.

### Required materialization root of podium-mcp

From 0.8.0, `podium-mcp` requires `PODIUM_MATERIALIZE_ROOT`, and `load_artifact` takes no destination argument. A 0.7.0 host configuration that does not set the variable makes `podium-mcp` refuse to start with `config.invalid`, before it opens its cache or its audit sink, so the harness reports that the MCP server failed to start. The message names the variable, gives both forms with an example of each, and links this note.

Before the upgrade, add the variable to every MCP entry that launches `podium-mcp`:

- For a harness with a project-level surface, such as Claude Code, Grok Build (formerly Cursor), Codex, Gemini CLI, OpenCode, or Hermes, set it to the project directory: an absolute path, the harness's workspace variable such as `${workspaceFolder}` in the Grok Build desktop app, or `.` when the harness starts the server in the project directory. A relative path resolves against the working directory of `podium-mcp` when it starts. 0.7.0 resolved it against the same directory at each load.
- For a host with no project directory, such as Claude Desktop, set it to `none`. Each `load_artifact` call then fetches and verifies the artifact, returns its manifest body with an empty `materialized_at`, runs no adapter or hook, writes no file to a destination, and touches no output record. The content cache, the resolution index, and the local audit stream are written as on any other load. A 0.7.0 entry that left the variable unset received the same result, so `none` keeps its behavior.
- Only the lowercase value `none` selects content-only loads. A directory that is named `none` is written `./none`. A value with leading or trailing whitespace, and a value such as `NONE` or `None`, refuse startup with `config.invalid` naming the value. 0.7.0 used such a value as a directory name.

The `--materialize-root` flag and the `materialize-root` config-file key take the same values as the variable. An empty flag or key counts as unset, so it does not hide the variable; in 0.7.0 an empty flag or key cleared it. [Configure your harness](../../consuming/configure-your-harness#where-load_artifact-writes) shows the variable in the recipe of each harness.

The `destination` argument of `load_artifact`, and its undocumented aliases `materialize_root` and `path`, are removed from the tool and are ignored when a host or a model passes them. A load writes under `PODIUM_MATERIALIZE_ROOT` alone, so the model cannot direct a write to a path of its choosing. A hook entry or an `mcp-server` entry in a harness settings file runs commands, and a destination the model chose could place such a file outside the project. A host that passed `destination` on each call sets the variable to that directory instead. A host that needs another destination runs a separate `podium-mcp` entry for it.

A rollback to 0.7.0 accepts the configuration that 0.8.0 requires: 0.7.0 reads a directory value as its default root. 0.7.0 reads `none` as a directory named `none` in the working directory of `podium-mcp`, so remove a `none` value from an entry, or leave the variable unset, before the rollback.

### Rollback floor recorded in the store

From 0.8.0, the registry records its rollback floor in the metadata store and refuses to open a store that a release with a higher floor has written. A release's rollback floor is the lowest version that may run on a store after the release has written it. 0.8.0 records the floor 0.8.0.

- **The record.** The floor is a record named `rollback-floor/` followed by the version, such as `rollback-floor/0.8.0`, in the store's table of completed data migrations: `data_migrations` on SQLite and `public.data_migrations` on Postgres. No process removes a floor record, so a store that several floor releases have written holds one record for each.
- **When a process records it.** A start records the floor before it serves. A start that commits a key migration part records it in the transaction of that part, and a start that commits none records it before the first row that the content-hash rewrite writes, or, when the rewrite writes nothing, after every check that can refuse the start, such as `config.identity_provider_removed`, the refusal that names `sign-stored-rows`, and the refusal that protects a stored signature. `layer-keys migrate` records it with the first part it commits. `sign-stored-rows` records it before its first write. A refused start, a `layer-keys migrate` run that commits no part, a `sign-stored-rows --dry-run`, and a `sign-stored-rows` run that writes nothing record no floor. A Helm upgrade that skips the stop and migrate steps therefore leaves no floor behind: its new pods exit at start, and the old pods keep starting on the store when they restart.
- **The refusal.** Every open of the store, by a start, `layer-keys migrate`, `sign-stored-rows` and its dry run, `podium admin migrate-to-standard` on its source or its target, and the `podium admin scim` commands, reads the floor records before it applies the schema. When a record names a version above the build's floor level, or a version that is not written `MAJOR.MINOR.PATCH`, the process exits non-zero with `config.store_from_newer_release` and writes nothing, the schema included. The message names the store, the floor, the build's floor level and version, and the remedies: run a release at or above the floor, or restore the backup taken before the upgrade to the release that recorded the floor.
- **The floor level.** Each build carries its floor and its floor level in its source, independent of the version it reports, so a source build of an unreleased version carries the floor of the migrations it holds. The floor level is the highest floor the build meets, and it equals the floor except in a release that reads a stored form ahead of the release that first writes it.
- **Releases before 0.8.0.** 0.7.0 and earlier releases neither read nor write floor records, so a 0.7.0 process starts on a store that 0.8.0 has written. The rollback to 0.7.0 relies on the stop, the backup, and the restore of [Rollback to 0.7.0](#rollback-to-070).
- **Helm and GitOps.** A `helm rollback`, a `--rollback-on-failure` or `--atomic` upgrade, or an Argo CD revert to a release of 0.8.0 or later whose floor level is below the store's floor starts no serving pod. Each pod exits at start with `config.store_from_newer_release` and restarts until the backup is restored or a release at or above the floor is deployed again.

### Errors of MCP resource requests

From 0.8.0, `podium-mcp` answers a failed `resources/list` or `resources/read` with a JSON-RPC error, where 0.7.0 put the error envelope in the JSON-RPC `result`, which a host could not read as a resource result.

- The error's `code` is `-32002` for `registry.not_found`, `-32602` for `registry.invalid_argument`, and `-32603` for every other failure. Its `message` is the envelope's message with control characters removed and at most 1024 code points kept, and its `data` is the envelope. A device-code credential the identity provider refuses to issue, such as a refused sign-in, is `auth.token_expired`. A registry that cannot be reached, and an identity provider that cannot be reached or answers that it is unavailable, are `network.registry_unreachable`. A registry that answers with an error envelope, such as `registry.unavailable`, keeps the envelope's code. [Error codes](../../reference/error-codes#error-envelope) describes the members.
- A URI that is neither `podium://artifact/<id>` nor `podium://artifact/<id>@layer:<layer-ref>` is refused with `registry.invalid_argument`, where 0.7.0 used `resources.invalid_argument`, and a registry answer that names no artifact with `registry.not_found`, where 0.7.0 used `resources.not_found`. An MCP client that matched the old strings reads `error.data.code` instead.
- A successful `resources/read` keeps its `attestation_warning` in the result. A refused read carries the notices in `error.data.attestation_warning`.
- The text of a successful `resources/read` is the artifact's file once: the `ARTIFACT.md`, or the `SKILL.md` of a skill. 0.7.0 returned the `ARTIFACT.md` followed by its body a second time, and for a skill the `ARTIFACT.md` followed by the `SKILL.md` body. A host that removed the repeated body reads the text as it is. A read of `podium://artifact/<id>` for an ID that the workspace overlay holds returns the overlay's copy, as `load_artifact` does, where 0.7.0 returned the registry's copy.
- A `tools/call` of `load_artifact`, `load_domain`, `search_domains`, or `search_artifacts` whose device-code credential the identity provider refuses to issue fails with `auth.token_expired`, where 0.7.0 reported `network.registry_unreachable` or an offline result. Under `always-revalidate`, the cache no longer answers such a `load_artifact`. An identity provider that cannot be reached, or that answers that it is unavailable, such as with a rate limit or a `5xx` status, is handled as in 0.7.0: `load_artifact` falls back to its cache and the discovery tools return the offline result.

### Client version floor

From 0.8.0, a registry can refuse requests from releases of the `podium` CLI, the MCP server, and the SDKs that are older than a minimum version, with `400 registry.client_version_unsupported` and an upgrade message. [Retiring an old client version](upgrading#retiring-an-old-client-version) gives the procedure, and [Client versions](../../reference/configuration#client-versions) lists the settings.

- The built-in minimum of 0.8.0 for `mcp` is 0.8.0, and the built-in minimums for `cli` and `sdk` are absent. An upgrade that sets neither `PODIUM_CLIENT_MIN_VERSIONS` nor `client_min_versions` therefore refuses every `podium-mcp` release before 0.8.0 with `registry.client_version_unsupported`, and refuses no `podium` CLI and no SDK. Upgrade `podium-mcp` together with the registry. The minimum exists because a 0.7.0 `podium-mcp` misbehaves against a 0.8.0 registry that holds [copies of one ID in several layers](#copies-of-one-id-at-ingest):
  - It keeps one revision mark per artifact ID. After the serving layer of an ID falls back to an older copy in a lower layer, which happens when a higher layer is unregistered, when its owner removes the copy, or when the caller leaves a group, it refuses every later `latest` load of the ID with `materialize.stale_resolution` until the user runs `podium cache reset-revisions`.
  - It passes a `layer` argument of `load_artifact`, which its tool schema does not advertise, through to the registry. It then caches the copy of a lower-precedence layer that the registry serves under the bare ID, and in `offline-first` it keeps serving that copy for later loads of the bare ID.
- The 0.7.0 `podium` CLI and the 0.7.0 SDKs work against a 0.8.0 registry. A request that does not ask for a version 3 delivery record still receives version 2, no wire member that they read was removed, the [new entity tag](#entity-tags-and-layer-qualified-loads) changes only caching, and neither sends `@` in `id` or an `@layer:` reference.
- A later release that stops serving a delivery record version raises the built-in minimum of each client that receives it, so the users of those clients read the floor's message. A client that names no record version receives version 2, which includes the 0.7.0 `podium` CLI and SDKs, so a release that stops serving version 2 raises the `cli` and `sdk` minimums as well. A 0.8.0 client that receives a record version above 3 from a later registry fails the load with `materialize.record_version_unsupported` and a message that tells the user to update the client, as [Later record versions](../../reference/http-api#later-record-versions) describes. A 0.7.0 client reports such a record as `materialize.content_hash_mismatch`.
- Each later release states its built-in minimums in this section. An operator minimum can raise a built-in minimum and cannot lower it: a start whose operator minimum is lower than the built-in minimum of its client name is refused with `config.invalid`, and the message names both versions.
- The refusal runs before authentication, so a caller with no credential can read the minimum of each client name and the message. Do not put internal information in `PODIUM_CLIENT_UPGRADE_MESSAGE`.
- A 0.7.0 client reports the refusal as it reports any other error. The 0.7.0 `podium` CLI prints `error: HTTP 400:`, or `<operation> failed: HTTP 400` and a line break, followed by the response body, which carries the message. The 0.7.0 MCP server and SDKs report the code and the message. A 0.8.0 client prints the message alone (the CLI, which exits 1), returns it as the tool error (the MCP server), or raises `ClientVersionUnsupported` (the SDKs).
- A Python SDK pre-release or development build reports a PEP 440 version, such as `0.8.0rc1`, that is not a Semantic Versioning version, so the registry admits it whatever the minimum.
- A TypeScript SDK used from a source checkout or through `npm link` reports the version `0.0.0-dev` from its `package.json`. That is a Semantic Versioning version lower than every minimum, so the registry refuses such a build whenever `sdk` has a minimum. A published release reports its release version.
- After a rollback to 0.7.0, no client is refused, because 0.7.0 does not read either setting.

### Request body limit and canonical ID length

From 0.8.0, the registry reads at most `PODIUM_REQUEST_MAX_BODY_BYTES` of every request body other than a SCIM request, 4194304 bytes (4 MiB) by default, and caps a canonical ID at 1024 characters. [Request body limit](../../reference/http-api#request-body-limit) describes the refusal, and [Request bodies](../../reference/configuration#request-bodies) describes the setting.

- A request whose body is larger than the limit is refused with `413 registry.request_too_large` and has no effect. In 0.7.0 the bulk load and the layer, tenant, webhook receiver, and admin routes read a body of any size.
- `POST /v1/usage` and inbound webhook deliveries are refused with `413` above the limit. In 0.7.0 the registry read the first 1 MiB of each and dropped the rest, so a larger usage request failed as malformed JSON with `400 registry.invalid_argument`, and a larger delivery failed verification with `401 ingest.webhook_invalid`. The limit on a webhook delivery rises from 1 MiB to 4 MiB, and a delivery over it is refused before the registry reads the named layer.
- A value of `PODIUM_REQUEST_MAX_BODY_BYTES` that is not a positive integer refuses startup with `config.invalid`. Raise the setting if a client sends larger requests, such as a Git host whose push payloads exceed 4 MiB.
- An artifact whose canonical ID is longer than 1024 characters is refused at its next ingest with `ingest.invalid_artifact` and `details.constraint: "id_length"`, dropped by a filesystem-source `podium sync`, and listed by `podium lint`. A version that 0.7.0 stored under such an ID keeps being served, because ingest does not check a stored row again. Shorten such a directory path before the upgrade.
- A bulk load that lists an ID longer than 1024 characters is refused as a whole with `400 registry.invalid_argument` and `details.constraint: "id_length"`, so a version stored under such an ID loads only through `load_artifact`.
- After a rollback to 0.7.0, the registry reads bodies of any size again and truncates usage requests and webhook deliveries at 1 MiB, and it accepts an ID of any length.

### Layer write and webhook refusals

From 0.8.0, the layer write routes and the inbound webhook route disclose no layer that the caller cannot list.

- `DELETE /v1/layers`, `/v1/layers/update`, `/v1/layers/restore`, `/v1/layers/reorder`, and `/v1/layers/reingest` answer a layer the caller cannot see with `404 registry.not_found` and the message of a missing ID. In 0.7.0 they answered `403 auth.forbidden`. A script that runs these operations as a caller who cannot see the layer, such as an unauthenticated caller or a user outside the layer's visibility, now reads `404`. `403` remains for a layer the caller can list and may not write.
- `POST /v1/ingest/webhook/...` answers every delivery whose signature does not verify with `401 ingest.webhook_invalid` and one fixed message, including a delivery that names a missing layer, a layer of an unknown tenant, or a layer that is not a `git` layer. A request with another method, a missing layer ID, or a body over the limit, a registry in read-only mode, and a store failure keep their own answers: `405`, `400`, `413`, `503 registry.read_only`, and `500 registry.unavailable`. In 0.7.0 a missing layer and an unknown tenant answered `404 registry.not_found`, and a non-`git` layer answered `400 registry.invalid_argument`. A Git host shows the `401` in its delivery log for each of these cases.
- The `403 auth.forbidden` message of a refused admin check no longer names the tenant identifier.
- A `github` layer reads the signature from `X-Hub-Signature-256` alone and accepts only its `sha256=` form. GitHub sends that header on every delivery. A sender that signs only with the legacy `X-Hub-Signature` (`sha1=`) header, such as a proxy or a test script, is refused with `401 ingest.webhook_invalid` after the upgrade; have it send `X-Hub-Signature-256`. The same holds for a layer of a custom Git provider plugin: the registry passes the plugin the signature from `X-Hub-Signature-256` alone, so a sender that signs a custom provider's deliveries in `X-Hub-Signature` switches to `X-Hub-Signature-256`.
- A `bitbucket` layer verifies the `sha256=<hex>` signature that Bitbucket Cloud, Bitbucket Server, and Bitbucket Data Center send in `X-Hub-Signature`, and reads no other header. A signature in `X-Hub-Signature-256` is not read for such a layer. In 0.7.0 the registry expected a bare hex digest, so it refused every delivery from Bitbucket with `401 ingest.webhook_invalid`. A sender that signs a `bitbucket` layer's deliveries itself, such as a test script, sends `sha256=` before the digest and sends the value in `X-Hub-Signature`, because 0.7.0 also read a bare digest from `X-Hub-Signature-256`.
- The registry drops a group value that holds a control character, from a token's groups claim and from `X-Podium-User-Groups`. No `groups:` visibility entry can name such a value, so no layer's visibility changes.
- After a rollback to 0.7.0, a `bitbucket` layer refuses every delivery from Bitbucket again, including one from a sender that added the `sha256=` prefix.

### Layer ID rule

From 0.8.0, a layer ID is 1 to 64 characters, each a lowercase ASCII letter, an ASCII digit, `-`, `_`, or `.`, beginning and ending with a letter or a digit, and `overlay` is reserved, as [Layer IDs](../content/layers#layer-ids) describes. 0.7.0 accepted any non-empty ID.

- A registration whose ID breaks the rule is refused with `400 registry.invalid_argument` and `details.constraint: "layer_id"`.
- A `registry.yaml` layer whose `id` breaks the rule refuses the start with `config.invalid`. Rename the entry before the upgrade. The layer stored under the old ID stops being declared, and the start treats it as below.
- The layer of a `--layer-path` directory, and each layer of a filesystem registry, take the ID derived from the directory name: lowercase, with each run of other characters replaced by `-`. A directory named `My Skills` was the layer `My Skills` in 0.7.0 and is the layer `my-skills` in 0.8.0. A directory whose name derives no ID or derives `overlay`, and two directories that derive one ID, refuse the start, and a filesystem-source `podium sync` exits with status 2. Rename such a directory before the upgrade.
- A `layer_roots` key in `sync.yaml` or the machine file that breaks the rule makes the consumer trust policy fail to load with `config.attestation_policy_unavailable`, and one in the file that `PODIUM_LAYER_TRUST_REQUIREMENTS_FILE` names refuses the start. Rename the key to the layer's new ID.

A layer that 0.7.0 stored under an ID that breaks the rule stays stored, and 0.8.0 serves nothing from it. Its artifacts leave every caller's view at the upgrade, and each start logs a warning that names it. To find and move such layers:

1. Run `podium layer list` as a tenant admin. Each such layer carries `invalid_id: true`.
2. For each one, register a layer with the same source under an ID that meets the rule. For a `git` layer, register the new webhook URL on the Git host, because the URL names the layer ID. The new layer ingests the content again.
3. Update each `sync.yaml` `include`, `podium sync override` toggle, `layer_roots` key, and saved reference that named the old ID.
4. Run `podium layer unregister <old-id>`, quoting the ID for the shell. The start warning prints this command with the ID already quoted, in the `$'...'` form where the ID holds a control or non-ASCII character. The unregister soft-deletes the old layer, and its rows are erased when the recovery window ends.

A layer of a `--layer-path` directory whose derived ID differs from the stored one appears twice after the upgrade: the start registers the derived ID and ingests the directory again, and the row stored under the old ID is a layer that breaks the rule. Unregister the old row with step 4.

After a rollback to 0.7.0, the restored backup holds the layers as 0.7.0 stored them. A layer registered under a new ID in 0.8.0 is lost with the other writes after the upgrade.

### Concurrent layer writes

From 0.8.0, a registration, an update, a reorder, and a registry start apply their write of a layer only while no other of these writes has landed on the layer since they read it, as [Concurrent layer writes](../../reference/http-api#concurrent-layer-writes) describes.

- The first 0.8.0 process that opens the metadata store adds a `revision` column to its layer table. Where the upgrade procedure runs `podium-server layer-keys migrate`, that command is the first such process. The column needs no backfill.
- A request that meets a changed layer on each of five attempts is answered `503 registry.unavailable` and stores nothing. A client retries it as it retries other `503` answers.
- A registration under an ID that another caller registers while it runs is evaluated against that layer, so it can be refused with `403 auth.forbidden` where 0.7.0 replaced the layer.
- Every 0.7.0 process stops before the first 0.8.0 process starts, as [Rollback floor for per-layer keys](#rollback-floor-for-per-layer-keys) requires, so every layer write checks and increments the revision from the first 0.8.0 start.
- A rollback to 0.7.0 restores the backup that the upgrade takes, which holds no `revision` column, and the next 0.8.0 start adds the column again.

### Source changes of a `git` layer

From 0.8.0, a write that changes the source of a `git` layer empties its `last_ingested_ref`, as [Changing the source of a `git` layer](../content/layers#changing-the-source-of-a-git-layer) describes.

- An update that changes the layer's `ref`, and a start that writes a declared layer a different `ref` or `repo`, empty `last_ingested_ref` and keep `last_ingested_at`. The next ingest makes no force-push comparison. In 0.7.0 an update kept the commit of the earlier ref, so a layer under `force_push_policy: strict` moved to a ref whose history does not contain that commit refused every later ingest. A layer that 0.7.0 left in that state keeps its stored commit after the upgrade, because no write changes its source. To recover it, run `podium layer update --id <id> --ref podium-recover-<id>` and then `podium layer update --id <id> --ref <ref>` with the intended ref, or unregister the layer and register it again. The intermediate ref must not exist in the repository. A webhook delivery or a reingest can run between the two updates, and the first update emptied `last_ingested_ref`, so an ingest of an existing branch would store that branch's versions with no force-push comparison and remove every artifact the branch lacks. An ingest of a ref that does not exist fails before it writes anything.
- A start that changes only the credential of a declared `repo` URL keeps `last_ingested_ref`.
- A `root` with a trailing `/`, such as `root: artifacts/`, now names the same directory as `artifacts`, as a leading `/` already did in 0.7.0. Every ingest of a layer whose `root` ends in `/` failed with `ingest.source_unreachable` in 0.7.0, so the layer serves its artifacts for the first time after the upgrade. Before the upgrade, review the visibility of each `git` layer whose `root` ends in `/`.
- The attestation mark and the recorded commit stay as they are. A layer under `warn` or `require` moved to a source that does not continue from them needs `podium layer reingest <id> --reset-attestation-mark`, or `--reset-attestation-mark` on the `podium layer update` that changes the `ref`.
- An ingest that is running when such a write lands, or when a registration under the layer's ID lands, stops and reports `superseded: true`. The `superseded:` line of `podium layer reingest` now reads `a later ingest cycle of layer <id>, an unregister of the layer, a change of its attestation record or trust policy, or a write that changed the layer and cleared the claim stopped this cycle before it finished`; a script that matches the 0.7.0 text updates its pattern.
- Every 0.7.0 process stops before the first 0.8.0 process starts, as [Rollback floor for per-layer keys](#rollback-floor-for-per-layer-keys) requires, so every such write empties the reference from the first 0.8.0 start. A rollback to 0.7.0 restores the backup that the upgrade takes.

### Messages of failures inside the registry

From 0.8.0, no response carries the text of an error from the metadata store, its database driver, the object store, or another dependency of the registry. In 0.7.0 such responses, including those to anonymous requests, returned that text, which named the database host and port, schemas that carry tenant IDs, and SQL statements.

- A request that fails inside the registry is answered with the same status and code as before, a fixed message for the code, and a new `trace_id` member. The registry log records the underlying error on a line that carries the same `trace_id`. A script or alert that matched error text such as `connection refused` in a response now searches the registry log for the reported `trace_id`. [Failures inside the registry](../../reference/error-codes#failures-inside-the-registry) describes the envelope.
- The same holds for each `error` item of an `artifacts:batchLoad` response, and `podium-mcp` passes `trace_id` through to the host.
- A `200` reingest response, from `podium layer reingest` or an inbound webhook, reports an artifact that the signing provider, the object store, the embedding provider, or the vector backend failed with a fixed `reason`, such as `the registry could not embed the artifact`, and carries `trace_id`. A `podium admin reembed` response reports each failure with the fixed `reason` `the registry could not embed the artifact`, or `the registry could not embed the DOMAIN.md` for a `DOMAIN.md`, and carries `trace_id`. In 0.7.0 these reasons carried the dependency's error, which could name an embedding provider's internal URL or an object store's bucket and endpoint. A reason about the layer's own content is unchanged.
- A `trace_id` is the request's trace ID, which a caller sets with a valid `traceparent` or `X-Podium-Trace-Id` header, so several requests can share one. The registry log quotes the underlying error on its line, so an error with a newline stays on one line.
- The `403 auth.forbidden` refusal of an operator or layer admin check that the registry cannot evaluate carries a fixed message, `operator authorization could not be evaluated` or `admin authorization could not be evaluated`, and the cause is logged.
- A SCIM read of a user, a group, or a list that the metadata store fails is answered `500` with the detail `scim: the directory could not be read`. In 0.7.0 a failed read of one user or group answered `404`. An identity provider retries the `500`.
- A webhook receiver lookup answers `404 registry.not_found` with the message `no such webhook` only when no such receiver exists. A lookup that the metadata store fails answers `500 registry.unavailable` with a fixed message and `trace_id`. 0.7.0 answered `404` with the store's error text.
- `ingest.source_unreachable` keeps its message, which describes the failure to read the layer's own source to the caller that requested the ingest.

### Protected metrics endpoint

From 0.8.0, the registry serves `/metrics` without a credential only on a loopback bind. In 0.7.0 it served `/metrics` to anyone who could reach the API, and `podium_visibility_denied_total` moved only when a caller loaded an ID that exists in a layer hidden from them, so any caller could test whether a hidden ID exists.

- A registry that binds a non-loopback address, such as `0.0.0.0:8080` in a container or the Helm chart, serves no `/metrics` after the upgrade until one of the new settings is configured, and logs a line at startup that names them. Before the upgrade, choose one:
  - Set `PODIUM_METRICS_TOKEN` to a secret of at least 32 characters, and add an `authorization` block with that token to the Prometheus scrape job, as [Protect the metrics endpoint](observability#protect-the-metrics-endpoint) shows.
  - Set `PODIUM_METRICS_ADDR` and change the scrape target to that port. A Prometheus in the same network namespace, such as a sidecar in the registry's pod, scrapes `127.0.0.1:9090` without a token. A non-loopback address, such as `0.0.0.0:9090`, also needs `PODIUM_METRICS_TOKEN`, and the start is refused without it.
- A registry on a loopback bind needs no change, unless the configuration declares a proxy in front of it: `PODIUM_IDENTITY_PROVIDER=trusted-headers`, `PODIUM_IDENTITY_PROVIDER=external`, or a set `PODIUM_TRUSTED_PROXY_SECRET`. Such a registry withholds `/metrics` until `PODIUM_METRICS_TOKEN` or `PODIUM_METRICS_ADDR` is set. A registry behind an undeclared reverse proxy in its network namespace, such as a proxy on the host of a registry that runs directly on it or in a host-network pod or container, or a sidecar in the registry's pod, sets the token or has the proxy refuse `/metrics`. Setting `PODIUM_METRICS_TOKEN` on any registry requires the token.
- A `PODIUM_METRICS_ADDR` that is not a loopback address requires `PODIUM_METRICS_TOKEN`; without it the start is refused with `config.invalid`.
- The `visibility.denied` audit event is now recorded for every `load_artifact` request and bulk-load item answered as not found, including an ID that does not exist, and it carries no field that tells the two apart. In 0.7.0 it was recorded only for an ID that exists, which a reader of the audit delivery metrics could observe. A SIEM rule that treats each event as a blocked access counts missing IDs as well after the upgrade; confirm a target with an `as_admin=1` load. That load tells whether the ID resolves now, not whether it resolved when the event was written.
- `podium_visibility_denied_total` now counts every `load_artifact` request and bulk-load item answered as not found, including IDs that do not exist. Alert thresholds on this counter rise accordingly. The reference Grafana dashboard titles the panel "Not-found load rate".
- A token shorter than 32 characters, a token with whitespace, and a `PODIUM_METRICS_ADDR` that is not `host:port` refuse the start with `config.invalid`.

### Readiness during an object-store outage

From 0.8.0, `/readyz` answers `200` with `mode: degraded` and `"degraded": ["object_store"]` when the object store fails its probe, so a load balancer keeps every replica in rotation. In 0.7.0 it answered `503` with `mode: not_ready`, and a shared object-store outage took every replica out of rotation at once. `/readyz` still answers `503` `not_ready` when the metadata store cannot be read. A registry in read-only mode keeps `mode: read_only` and lists `object_store` in `degraded`. [`/readyz`](../../reference/http-api#readyz) describes the modes.

- An alert or a monitor that watched for `not_ready` to detect an object-store outage watches for `object_store` in the `degraded` list after the upgrade, which also covers a registry in read-only mode.
- A load balancer that checks `/readyz` needs a health-check timeout above 2 seconds. Each probe runs under a 2-second deadline, and a failing object-store probe can take all of it, because the S3 client retries a refused connection and an object store that stops answering never replies. A shorter timeout gives up on the request and takes every replica out of rotation. For HAProxy, set `timeout check` above 2 seconds, because HAProxy uses the `inter` interval as the check timeout when `timeout check` is unset.
- The Helm chart's readiness probe now sets `timeoutSeconds: 3`, from the new value `readinessProbe.timeoutSeconds`. In 0.7.0 the probe used the Kubernetes default of 1 second.
- A load balancer that should take a replica out of rotation when that replica alone loses the object store matches the response body, for example on `"mode":"degraded"`, because the status stays `200`.
- `podium status` prints a `readiness:` line, and the MCP `health` tool reports `degraded` with the registry's `degraded` list.

The change stores nothing and adds no rollback step.

### Storage usage in the quota read

From 0.8.0, `GET /v1/quota` and `podium quota` report the tenant's storage usage only to a tenant admin whose token carries no read scope. Every other caller, an anonymous caller and a read-scoped token included, receives the bytes of the artifacts it can see. In 0.7.0 every caller received the tenant-wide figure, which moved whenever content was stored in a layer the caller cannot see.

- The response carries a new `usage.scope` member, `tenant` or `visible`, that names which figure `usage.storage_bytes` holds.
- A dashboard or script that reads `usage.storage_bytes` to track tenant storage runs as a tenant admin with an unscoped token after the upgrade, or reads `scope` and treats `visible` as a partial figure.
- A quota read that cannot read the stored usage answers `503 registry.unavailable` with a fixed message. 0.7.0 answered `404 registry.not_found` and returned the store's error text.

### Audit-volume count shared across replicas

From 0.8.0, the daily audit-volume count of each tenant is kept in the metadata store, in a new `audit_volume_daily` table, and every replica enforces the cap against it. In 0.7.0 each replica counted only its own events in memory, so a deployment of N replicas admitted up to N times the cap and every restart refilled a spent cap.

- The schema setup creates the table at the first 0.8.0 start, with no separate step. The 0.7.0 in-memory counts are not carried, so each tenant's count for the upgrade day starts at zero.
- Every audit event a request emits now counts against the tenant the request resolves to, including the events of layer writes, admin grants, and reingests. An operator's tenant-management request on a multi-tenant registry resolves to no tenant, so its events count against none, while the re-evaluation that a trust floor change runs counts against the tenant whose floor changed. 0.7.0 counted only the events of meta-tool reads such as searches and loads, so a tenant with a cap reaches it sooner after the upgrade. Review `audit_volume_per_day` and `PODIUM_QUOTA_AUDIT_VOLUME_PER_DAY` against the tenant's write activity.
- Each replica adds the events it buffered to the shared count every `PODIUM_AUDIT_VOLUME_FLUSH_INTERVAL`, `10s` by default, and once at a graceful shutdown. A value below `1s` or one that does not parse refuses the start with `config.invalid`.
- A reingest whose replica cannot read the shared count is refused with `503 registry.unavailable`.
- The search QPS and materialization rate limits stay per replica: a deployment of N replicas admits up to N times each rate. [Quotas across replicas](../modes/clustered#quotas-across-replicas) describes how to set them.

### Search hits of the web UI

From 0.8.0, the web UI sends `purpose=preview` in the `X-Podium-Client` header of each search it runs before the reader submits a query, of each "show more" read of a submitted search, and of each check of a spelling suggestion, and the registry counts no search hit for such a search. In 0.7.0 every search the web UI ran counted, so one query typed into the top-bar search panel counted one search hit per typing pause, and each "show more" read counted the submitted search again. The `web` client's search hits in the usage report therefore fall after the upgrade, and the days 0.7.0 recorded keep their counts.

- The registry keeps `preview` in `caller.client.purpose`, where 0.7.0 dropped every purpose other than `sync`.
- An audit query that counts search hits from `artifacts.searched` records leaves out the records whose `caller.client.purpose` is `preview`, as the examples in [Seeing how the catalog is used](../../managing/usage) do.

### Attestation bundles that name another layer's versions

From 0.8.0, `GET /v1/attestations/{digest}` withholds a bundle whose statement lists an artifact subject that matches, by ID and package digest, a served version in a layer the caller cannot see, unless a version the caller sees carries the same ID and package digest. The endpoint and attestation bundles are new in 0.8.0, and the rule keeps a bundle from disclosing a hidden version's ID and digest. A link admits a bundle only through the version of its own layer, ID, and version.

- A bundle that covers artifacts of two layers with different visibility, such as one statement signed over two repositories, is withheld from a caller who sees only one of them, and that caller's attestation check reports the bundle as missing. Sign each layer's artifacts in a bundle of their own.
- An ingest cycle that finds the same bytes at the same `(id, version)` stored by another layer stores its own layer's copy of that version and links its bundles to that copy alone.
- The `attestations` member of a load lists the links of the served copy's own layer. `podium admin migrate-to-standard` copies each copy's links with that copy.

### Resolution cache of podium-mcp per identity

From 0.8.0, `podium-mcp` records each resolution under the registry URL, the `PODIUM_TENANT_ID` value, and the identity of the credential the registry call sent: a digest of a JWT's claims other than those that change on refresh, or of any other token. In 0.7.0 a resolution was keyed by artifact ID and version alone. A `podium-mcp` that ran as another identity, or against another registry, over the same `PODIUM_CACHE_DIR` served the cached artifact without asking the registry in `offline-first` and `offline-only`, and through the fallback when the registry was unreachable, including an artifact the registry withholds from that identity.

- Resolutions that 0.7.0 recorded are not found after the upgrade, so the first load of each artifact goes to the registry. A `podium-mcp` in `offline-only` answers those loads with the cache-miss error until a run in another mode loads them again. After the upgrade, run such a consumer once in `always-revalidate` or `offline-first` over the artifacts it needs, then return it to `offline-only`.
- The content cache is unchanged and is not re-downloaded when the registry confirms the content hash.
- An identity provider that adds a claim which changes on every refresh, other than the ones `podium-mcp` leaves out, makes each refreshed token a new identity, so each refresh starts with empty resolutions.
- In `offline-first` and `offline-only`, and when the registry is unreachable, an identity keeps receiving its own earlier resolutions after it loses access to an artifact, until the cache entry is removed.
- The resolution entry also keeps the members of the answer that depend on the identity's view: the entity tag, `overrides`, the `layer` member of a version 2 answer, and the deprecation members. 0.7.0 kept the entity tag and the deprecation members beside the cached record, which every identity shares, so a load served from the cache could carry another identity's deprecation warning or revalidate with another identity's entity tag. 0.8.0 reads none of these members from the content cache.
- A rollback to 0.7.0 reads none of the resolutions 0.8.0 recorded, and the first load of each artifact goes to the registry.

### Background passes across replicas

From 0.8.0, the replicas that share one store run one store retention sweep per `PODIUM_STORE_RETENTION_INTERVAL_SECONDS` between them, and they record one `vector.outbox_lagging` for each entry of the vector outbox into the lagging state. 0.7.0 ran the sweep on every replica at its start and at each of its ticks, and each replica recorded its own `vector.outbox_lagging` for one backlog, and again whenever it restarted while the backlog lasted.

- The schema setup creates the `background_passes` and `deployment_flags` tables when they are absent. They need no migration step. A rollback to 0.7.0 restores the backup that the upgrade takes, as [Rollback to 0.7.0](#rollback-to-070) describes, which holds neither table.
- Each replica tries to claim the sweep at its start and every tenth of the interval, and sweeps only when its claim succeeds. A start sweeps at once only when no sweep started within the last interval, so after a restart the next sweep can come up to one interval later. With one replica, the sweep still runs once per interval.
- The replica that claims a sweep records one `layer.purge_deferred` for each deferral, and `podium_layer_purge_deferred_total` counts on that replica only, so sum the counter across replicas. Both are new in 0.8.0.
- A replica that starts while the outbox lags records no `vector.outbox_lagging`. The outbox leaves the lagging state when a drain pass finds the depth and the age both below their thresholds, and the next entry records one event.
- The claim takes its time from the metadata store's clock: the database server's clock on Postgres, and the host's clock on SQLite. The replicas' own clocks play no part in it. When the store's clock moves back, a start recorded before the move holds the sweep back for at most one interval.
- The claim records the replica's name: `PODIUM_REPLICA_NAME` when it is set, and otherwise the host name and an identifier the process generates at its start. The name is stored in the metadata store and written to the log at each claim, so set `PODIUM_REPLICA_NAME` where host names carry personal or internal names.
- Give every replica the same `PODIUM_VECTOR_OUTBOX_LAG_DEPTH` and `PODIUM_VECTOR_OUTBOX_LAG_AGE_SECONDS`. Replicas whose thresholds differ change the shared lagging state at their passes and record a `vector.outbox_lagging` at each change to lagging, which also happens during a rolling change of the thresholds.

### Session pins per tenant and caller

From 0.8.0, the registry records the first `latest` lookup of a `session_id` under the request's tenant and the caller's subject, in addition to the `session_id` and the artifact ID. 0.7.0 recorded it under the `session_id` and the artifact ID alone. A caller in another tenant, another user, or an unauthenticated caller that sent the same `session_id` was served the version the first caller's session resolved whenever that version was visible to it, and the answer told it which version the other session had pinned.

- A host that sends one `session_id` for several callers, such as an agent runtime that forwards requests for several users under one session, gets one session per caller after the upgrade. Each caller's first `latest` lookup resolves the current `latest`.
- Every unauthenticated request counts as one caller, so unauthenticated requests that send the same `session_id` still share its pins.
- The registry keeps session pins in memory, so restarting the registry for the upgrade starts every session afresh.
- The registry now keeps at most `PODIUM_SESSION_PIN_LIMIT` pins per tenant in each registry process, 100000 by default, and drops a pin no load has used for `PODIUM_SESSION_PIN_IDLE_TIMEOUT`, 24 hours by default. 0.7.0 kept every pin until the registry restarted, so any caller could grow its memory by sending a new `session_id` on each load. A pin is one caller, `session_id`, and artifact. A session whose pin was evicted or dropped resolves `latest` again on its next load and can see a newer version than its earlier loads did. A deployment whose sessions last longer than a day, or that keeps more pins (sessions times the artifacts each one loads) than the limit allows, raises the values. A value that is not valid refuses the start with `config.invalid`.
- `search_artifacts`, `load_artifact`, and the bulk load refuse a `session_id` longer than 256 bytes with `400 registry.invalid_argument`. `podium-mcp` forwards the `session_id` the host passes, so a host that passes one longer than 256 bytes is refused; when the host passes none, `podium-mcp` sends a UUID of its own.
- Each replica keeps its own pins. A session keeps one snapshot only while its loads reach one replica, as in 0.7.0; route by `session_id` at the load balancer to keep a session on one replica.

### Change events across replicas

From 0.8.0, the registry records each change event in its metadata store and delivers the [events stream](../../reference/http-api#events-stream) from that record, so every replica that shares the store delivers the events of every replica. In 0.7.0 each replica delivered only the events it published itself, so a `podium sync --watch` or an SDK subscriber behind a load balancer missed the changes that other replicas ingested.

- Each event line carries an `id`. A stream opened with `after` set to an `id` resumes after that event on any replica, and `podium sync --watch` resumes this way after a reconnect. A `podium sync --watch` of 0.7.0 reconnects without the parameter and receives only the events recorded after it reconnects, as before.
- The registry keeps each event for `PODIUM_CHANGE_EVENT_RETENTION`, 24 hours by default, measured on the metadata store's clock, and a replica reads the events of other replicas every `PODIUM_CHANGE_EVENT_POLL_INTERVAL`, one second by default. A stream that resumes after an event the registry no longer keeps starts with a `_resync` line. [Change events](../../reference/configuration#change-events) describes both settings.
- A stream that reads more slowly than events arrive now receives every event. 0.7.0 dropped the events that did not fit in the stream's buffer.
- A stopping registry ends its open streams when its drain delay begins and refuses new ones with `503 registry.unavailable`, so a subscriber resumes on another replica. In 0.7.0 an open stream held the stop until the fixed 15-second shutdown deadline and then failed.
- The upgrade adds the `change_events` and `change_event_floor` tables when it opens the store. No migration step runs, and the tables start empty, so an `after` from before the upgrade opens with `_resync`.
- The record holds the actor of each event, including the email and groups of the caller whose change published it. `podium admin erase` replaces the user's identity in the events the registry keeps for the tenant and removes their groups. It matches the user ID and the identities the audit records pair with it, so an erasure by subject also reaches the events that carry the user's email. The offline erasure form does not reach the record, which deletes each event after the retention.
- The SDKs take the cursor as `after=` in Python and `opts.after` in TypeScript. They do not reconnect.
- A rollback to 0.7.0 restores the backup, which holds no events, and each replica again delivers only its own events.

### Drain before shutdown and chart disruption controls

From 0.8.0, a registry that receives its first SIGTERM or SIGINT keeps serving for `PODIUM_SHUTDOWN_DRAIN_DELAY` before its shutdown begins. During the delay `/readyz` answers `503` with `mode: not_ready` and every response carries `Connection: close`, so a load balancer that checks `/readyz` takes the replica out of rotation before it stops accepting connections. 0.7.0 closed its listener at the signal, so a load balancer that had not yet noticed the stop sent connections that were refused.

- The default delay is 5 seconds, and 0 seconds on a standalone registry on the SQLite store. A registry on Postgres therefore takes 5 seconds longer to stop. A process supervisor's stop timeout now covers the drain delay as well: `docker stop` waits 10 seconds by default before it kills the process, which leaves 5 seconds for the shutdown after the default delay. Raise the supervisor's timeout, or set `PODIUM_SHUTDOWN_DRAIN_DELAY=0s` on a registry that no load balancer fronts. A graceful stop lasts at most the drain delay, plus three times `PODIUM_SHUTDOWN_TIMEOUT`, plus 35 seconds.
- `PODIUM_SHUTDOWN_TIMEOUT`, 15 seconds by default, sets how long a stopping registry drains its requests and waits for its background work, which 0.7.0 fixed at 15 seconds. A stopping registry now also waits, within that deadline, for the work it runs in the background that writes its stores, such as the store retention sweep, the vector outbox drain and the vector re-key drain it runs, the semantic overlap startup pass and sweep, the usage flush and retention pass, the retry of the unserved-row pass, the change-event retention sweep, and the webhook delivery attempts it claimed, together with the change-event feed's read of the record of events, before it closes the metadata store, and logs what was still running when the deadline ends the wait. A request drain that the deadline ends logs the method and path of each request still in flight, which 0.7.0 did not name. After its shutdown begins, the registry expands no further webhook event, claims no further delivery, and forms no batch. Another replica, or this registry after it starts again, delivers the events recorded during the shutdown and closes the open debounce windows at their close times. A delivery attempt still unfinished at the deadline is cancelled, logged, and not counted as a failure of its receiver. Its record stays stored, and once the claim lapses another replica, or this registry after it starts again, attempts it with the same `X-Podium-Delivery-Id`. After a rollback to 0.7.0, the registry ignores `PODIUM_SHUTDOWN_TIMEOUT`, drains its requests for up to 15 seconds, and closes the metadata store without waiting for its background work.
- A load balancer whose check interval times its failure threshold is longer than the drain delay still routes to a stopping replica after it stops accepting connections. Shorten the check or raise `PODIUM_SHUTDOWN_DRAIN_DELAY` ([Stopping a replica behind a load balancer](../modes/clustered#stopping-a-replica-behind-a-load-balancer)).
- A second SIGTERM or SIGINT during the delay or the shutdown ends the process at once with exit status 128 plus the signal number, 143 for SIGTERM and 130 for SIGINT. In 0.7.0 a second signal ended the process by the signal's default action, and a registry that inherited SIGINT as ignored, as a background job of a non-interactive shell does, ignored a second SIGINT and kept waiting.
- The trace exporter's flush at the stop now ends after 5 seconds. 0.7.0 waited for an exporter endpoint that did not answer.

The Helm chart changes its defaults with this release ([Stopping and rolling out](../modes/helm-chart#stopping-and-rolling-out)):

- The rolling update's `maxUnavailable` default is `0`, where it was `25%`. A rollout starts a new pod and waits for it to pass its readiness probe before it stops an old one, so a cluster needs room during a rollout for the surge pods that `maxSurge` allows, 25% of `replicaCount` rounded up by default, which is one extra pod up to four replicas. A values file that sets `strategy.rollingUpdate.maxUnavailable` keeps its value, and a render that sets it and `maxSurge` both to zero fails.
- With `replicaCount` of 2 or more, the chart renders a PodDisruptionBudget with `maxUnavailable: 1`. A `kubectl drain` of a node that holds registry pods evicts them one at a time and waits for each replacement to become ready, so a drain of a cluster with no room for a replacement waits until it has room. Set `podDisruptionBudget.enabled=false` to render none.
- A `replicaCount` of 0 or 1 renders no PodDisruptionBudget, so the scale to zero of the [upgrade procedure](#upgrade-procedure) stops rendering it. An Argo CD Application whose automated sync does not set `spec.syncPolicy.automated.prune: true`, or whose manual syncs run without pruning, keeps the budget in the cluster and stays `OutOfSync` until a sync with pruning runs. Enable pruning, or run that sync with pruning.
- With `replicaCount: 1` and a ReadWriteOnce `objects` claim, set `strategy.type` to `Recreate`. The rolling update starts the new pod before it stops the old one, and a new pod scheduled on another node waits for the volume the old pod still holds.
- The chart renders no port and no NetworkPolicy for a `PODIUM_METRICS_ADDR` listener. On Helm, set `PODIUM_METRICS_TOKEN` in the secret that `existingSecret` names and send it as a bearer token from the scrape job, or add the Service port and the NetworkPolicy of a separate metrics listener outside the chart ([Protected metrics endpoint](#protected-metrics-endpoint)).
- The registry pods carry a topology spread constraint over `kubernetes.io/hostname` with `ScheduleAnyway`, which counts only the current ReplicaSet's pods. It is a scheduling preference: the scheduler favors different nodes and can still place two replicas on one node.
- The pods' `terminationGracePeriodSeconds` is 90 seconds, where Kubernetes' 30-second default applied before. It follows `shutdown.drainDelaySeconds` and `shutdown.timeoutSeconds`, which render `PODIUM_SHUTDOWN_DRAIN_DELAY` and `PODIUM_SHUTDOWN_TIMEOUT` and win over the same variables in the secret. A deployment that sets either variable in the secret moves the value to these chart values. A render whose `extraEnv` names either variable fails.
- The readiness probe runs every 5 seconds with a 3-second timeout and marks a pod unready after 2 failures, where Kubernetes' defaults of 10 seconds, 1 second, and 3 failures applied before.

Every renderer of the chart produces the same manifests from the same values, so a GitOps controller applies these changes as an ordinary sync. An Argo CD Application with label resource tracking names itself the same as the Helm release ([Rendering and GitOps](../modes/helm-chart#rendering-and-gitops)).

### Revision marks of podium-mcp per identity

From 0.8.0, `podium-mcp` keeps the revision marks and the session references of its stale `latest` check per account, together with the registry URL and the `PODIUM_TENANT_ID` value. The account of a JWT is its claims without `exp`, `iat`, `nbf`, `jti`, `auth_time`, `nonce`, `at_hash`, `c_hash`, `uti`, `rh`, `aio`, `sid`, `session_state`, `acr`, `amr`, `event_id`, `origin_jti`, `signin_state`, `ipaddr`, and `authmethod`, which describe one token, one sign-in, or one request rather than the user. A refreshed token or a token from a new login keeps the user's marks when only these claims change, and every other claim, including the one the registry reads as the subject, keeps two users apart. The account of any other credential is the credential itself. In 0.7.0 a mark was kept per registry URL and artifact ID. After one user's load was accepted at a newer revision, another user's own `latest` was refused with `materialize.stale_resolution` until the marks were reset, and its `reference_revision` named the other user's revision. This happened after the token file or the keychain entry changed to another user in one `podium-mcp`, and when two `podium-mcp` processes ran as different users over one `PODIUM_CACHE_DIR`.

- The marks 0.7.0 stored carry no identity, and 0.8.0 does not read them. The first `latest` load of each artifact after the upgrade is therefore accepted without comparison, as under a cache directory with no marks, and it sets the mark for that identity.
- `podium cache reset-revisions` deletes the old marks along with the new ones. Running it is optional, because the old marks have no effect.
- A `podium-mcp` that sends an opaque token starts an account with no marks at every token rotation, and so does a JWT whose groups, read scope, or other lasting claims change. In 0.7.0 the marks survived such a change, so after the upgrade a party between `podium-mcp` and the registry can serve an older, validly signed record for the first `latest` load of each artifact after it. A JWT refresh or a new login keeps the marks when it changes only the claims listed above; an identity provider that stamps another claim with a new value at each sign-in gives each such token a new account.
- `podium-mcp` keeps at most 64 marks per registry and artifact ID. When a new account needs room, it deletes the least recently used mark of an opaque token, and a JWT account's mark only when no opaque token's mark remains. An accepted `latest` load under the account, from a full response or from a cached record after a revalidation, counts as a use, and `podium-mcp` records a use at most once a minute, so the recorded use can lag the real one by up to a minute. A burst of 64 new accounts loading one artifact within that minute can therefore evict the mark of a user who is still loading it.
- Separate cache directories for identities in different organizations that use one registry URL are no longer needed for the stale `latest` check.
- A rollback to 0.7.0 does not read the marks 0.8.0 stored and reads the 0.7.0 marks again, which can refuse a `latest` load that another identity's earlier answer outranks. Run `podium cache reset-revisions` after the rollback if a load is refused.

### Attestation check in podium-mcp

From 0.8.0, `podium-mcp` checks that every record it loads answers the request, and, under an [attestation policy](../../signing-and-attestation/consumers/attestation-policy), that a trusted author signed it.

- The request binding and the well-formed rule run with no policy. A registry that follows the spec answers no request with a record of another ID or another pinned version, so these refusals (`materialize.request_mismatch`) appear only for a misbehaving registry or for a requested ID such as `GIT~1` that is not well formed. A load that names a layer, and every load while `PODIUM_REQUIRE_LAYER_VERIFICATION` is true, also refuses the version 2 record that a registry before 0.8.0 serves, with the constraint `delivery_record`.
- `podium-mcp` reads `~/.podium/sync.yaml` from the home directory that the account database records for the user, and no longer from `HOME`. A deployment that pointed `HOME` at another directory to give `podium-mcp` a `defaults.registry` moves that file to the account home, or sets `PODIUM_REGISTRY`. A container that runs under a user ID with no entry in `/etc/passwd` reads no user file, and each load result carries `config.attestation_policy_unavailable (constraint user_home)` in `attestation_warning`.
- `podium-mcp` reads `/etc/podium/sync.yaml`, or `podium\sync.yaml` under `ProgramData` on Windows, when root or an administrator owns it and no other user can write it. A file that fails that check is reported in every load result.
- A `~/.podium/sync.yaml` that does not parse now refuses the start of `podium-mcp` with `config.attestation_policy_unavailable`, also for a configuration that sets no attestation key, because the policy it may hold is unknown. So does a `.podium/sync.yaml` or `sync.local.yaml` in the working directory of `podium-mcp` that the user owns and that does not parse, or whose `defaults.attestation` block or policy file does not load. 0.7.0 ignored such files. A workspace file of an ancestor directory, a linked file, or one another user owns that fails these checks is ignored and reported as `config.attestation_policy_unavailable (constraint workspace_file)` in each load result. Repair or remove the file before the upgrade.
- `~/.podium/sync.yaml` and the machine file refuse a top-level key other than `defaults`, `listing_budgets`, `profiles`, and `targets`, and an unknown key under `defaults`, so a misspelled or misplaced `attestation` block is not dropped. Remove keys the schema does not name before the upgrade.
- The bundle fetch has a deadline of 30 seconds, which `PODIUM_ATTESTATION_FETCH_TIMEOUT` changes. `PODIUM_SIGSTORE_ROOT_REFRESH` of `podium-mcp` is at least `1m` and at least `PODIUM_SIGSTORE_ROOT_REFRESH_TIMEOUT`.
- On Linux, `podium-mcp` takes the account home from `/etc/passwd` (the release binaries are built with the `osusergo` tag). An account that exists only in LDAP, SSSD, or another directory service gets the `user_home` notice in each load result, and `podium-mcp` reads none of its `~/.podium/sync.yaml`, including `defaults.registry`. It does not fall back to `HOME`. On such a host, move the protective policy to the machine file `/etc/podium/sync.yaml`, and set `PODIUM_REGISTRY` or `--registry` in the harness's server entry before the upgrade.
- `podium-mcp` keeps attestation bundles per registry, `PODIUM_TENANT_ID` value, and credential identity, as it keeps resolutions. Several identities that share a `PODIUM_CACHE_DIR` each fetch a bundle once, and under `offline-only` an identity verifies only from bundles it fetched itself.
- 0.8.0 reads no record that 0.7.0 cached, under every policy, so the first load of each is a cache miss and is fetched again; under `offline-only` it is refused until it is loaded online.
- A `podium-mcp` rolled back to 0.7.0 runs only against a 0.7.0 registry, because a 0.8.0 registry refuses it under the built-in `mcp` minimum ([Client version floor](#client-version-floor)). It ignores `defaults.attestation`, the bundle cache under `${PODIUM_CACHE_DIR}/attestations/`, and the root copy under `~/.podium/sigstore/public-good/`.

### Attestation check in the TypeScript SDK

From 0.8.0, the TypeScript client checks that every registry-served record answers its request, and, under an attestation policy, that a trusted author signed it.

- The request binding and the well-formed rule run with no policy. `loadArtifact` rejects a requested ID such as `GIT~1` before it sends the request, and a record whose ID, pinned version, or content hash does not answer the request, with `materialize.request_mismatch`. `loadArtifacts` turns an entry that answers no requested ID, or repeats one, into an error result.
- A workspace overlay package whose ID or resource path holds a name that is not portable, such as `CON.txt` or `GIT~2`, is skipped with a warning, and the ID is served from the registry.
- A policy above `none` needs `@sigstore/verify`, `@sigstore/bundle`, and `@sigstore/protobuf-specs` at the versions the package names as optional peer dependencies. Without them the first registry request fails with `config.attestation_policy_unavailable`.
- The client verifies the `public-good` instance under the root the release embeds unless `PODIUM_ATTESTATION_TRUSTED_ROOT_FILE` or the `trusted_root_file` of `~/.podium/sync.yaml` names one, and makes no TUF request. The embedded root expires after `PODIUM_SIGSTORE_ROOT_MAX_AGE` (default `2160h`) from the package's release date, after which checks under it fail with `materialize.attestation_root_stale` until the SDK is upgraded; a package installed from a checkout has no release date and needs a root file or `PODIUM_SIGSTORE_ROOT_MAX_AGE=0`.
- The client reads `sync.yaml` without a YAML library and refuses, with `config.attestation_policy_unavailable`, a file that holds an anchor, an alias, a tag, a block scalar, a multi-line value, or a key given twice, and, in `~/.podium/sync.yaml`, an unknown top-level or `defaults` key. Rewrite such a file in plain block or flow form before the upgrade.
- Under a policy above `none`, the Sigstore peer dependencies must be installed at exactly the releases the package names, `@sigstore/core` 4.0.2 included. A client under no policy needs none of them.
- The constructor fails with `config.invalid` on a `PODIUM_LOCK_STALE_AFTER` that is not a duration of at least `10s` or a `PODIUM_ATTESTATION_MAX_BYTES` that is not a number of bytes, and with `config.attestation_policy_unavailable` on an invalid `PODIUM_ATTESTATION_FETCH_TIMEOUT` or `PODIUM_SIGSTORE_ROOT_MAX_AGE` or an `attestationPolicy` option other than `none`, `warn`, or `require`, also under no policy.
- A rollback needs no step. An earlier client ignores `.podium/outputs.json` and the attestation settings.

### Node.js releases of the TypeScript SDK

From 0.8.0, the `engines` field of `@lennylabs/podium-sdk` names Node.js 22.22.2 or later in the 22 line, 24.15.0 or later in the 24 line, or 26 or later, the releases that its pinned `@sigstore` peer dependencies support. The 0.7.0 package admitted Node.js 20, which is no longer supported.

- Move an application that runs the TypeScript SDK on Node.js 20, or on a Node.js 22 release before 22.22.2 or a 24 release before 24.15.0, to a supported release before the upgrade. `npm` prints an `EBADENGINE` warning when it installs the package under another release, and fails the install when `engine-strict` is set. Yarn v1 rejects an engines mismatch by default, so the install fails there.
- A rollback to 0.7.0 needs no step.

### Attestation check in podium-py

From 0.8.0, the Python SDK checks that every record it loads answers the request, and, under an attestation policy, that a trusted author signed it ([Author attestation in the Python SDK](../../signing-and-attestation/consumers/sdks#the-python-sdk)).

- The request binding and the well-formed rule run with no policy. A record whose `id` differs from the requested ID, including a record with no `id`, which 0.7.0 returned with an empty `id`, now raises `materialize.request_mismatch`, and so does a requested ID such as `GIT~1` or `a/../b`, before any request.
- The client skips a workspace overlay package whose ID or resource path holds a segment that is not a portable name, such as `CON` or `GIT~2`, with a `RuntimeWarning`, and the registry serves that ID.
- The package now depends on PyYAML (6.0.1 or later 6.x). A workspace `sync.yaml` that does not load and lies in an ancestor of the working directory, is linked, or belongs to another user is ignored with a `RuntimeWarning`.
- `materialize()` refuses a path that a symbolic link under `to` carries outside it, and a written file that is a symbolic link, where 0.7.0 wrote through the link.
- A `~/.podium/sync.yaml` or workspace `sync.yaml` whose `defaults.attestation` block does not load, and an invalid `PODIUM_ATTESTATION_MAX_BYTES`, `PODIUM_ATTESTATION_FETCH_TIMEOUT`, or `PODIUM_LOCK_STALE_AFTER`, now make the `Client` constructor raise. Repair the value before the upgrade.
- `materialize()` reads the output record `.podium/outputs.json` that `podium sync` or `podium-mcp` keeps in its `to` directory, and refuses output that would touch a recorded unit. Install `podium-sdk[attest]` for a policy with certificate signers.
- A rollback to 0.7.0 needs no step. 0.7.0 ignores the policy settings and the output record.

### Git snapshot deadline

From 0.8.0, every ingest of a `git` layer clones under the deadline that `PODIUM_GIT_FETCH_TIMEOUT` or the `registry.yaml` key `git_fetch_timeout` sets, 10 minutes by default. 0.7.0 set no deadline.

- A clone that takes longer than the deadline fails that ingest with `ingest.source_unreachable`, and the message names the setting. The layer keeps serving the artifacts of its last completed ingest.
- The deadline covers the clone and every deeper fetch of one snapshot (*Bounded Git fetch* below), and applies again to each lineage query. The longest ingest of a layer is one that fetches the complete history: after a force push, or when the last ingested commit lies far behind the tip. Before the upgrade, compare the full clone time of the largest `git` layer with the default, and set `PODIUM_GIT_FETCH_TIMEOUT` above it where it is longer.
- A value that is not a duration above zero, such as `0s` or `600`, refuses startup with `config.invalid`.

### Signing and attestation in the registry

From 0.8.0, a layer carries a trust policy, and every ingest of a layer whose mode resolves to `warn` or `require` verifies the layer's author attestations against it. A tenant carries a trust floor. [Signing and attestation](../../signing-and-attestation/) describes the features. A layer stored by 0.7.0 has an empty policy, which resolves to `PODIUM_LAYER_TRUST_DEFAULT`, `none` by default, so its ingest is unchanged until an operator sets a policy. The items below are the ones that affect a 0.7.0 deployment.

- The SQLite and Postgres stores add the trust policy, attestation record, `trust_require_types`, `visibility_source`, and `visibility_pending` columns of `layer_configs`, the trust floor columns of the tenants table (on Postgres, `public.tenants`), the `attestations`, `artifact_attestations`, and `attestation_roots` tables (on Postgres, `attestation_roots` in the `public` schema), and the `attestation_outcome`, `attestation_failure`, and `attestation_evaluated_at` columns of `manifests` at the first start. No step is needed. Every existing layer reads with an empty policy, every existing tenant with no floor, and every stored version as `not_evaluated`, which `load_artifact` reports by omitting `attestation_outcome`.
- A start refuses with `config.invalid_layer_trust` when `PODIUM_LAYER_TRUST_DEFAULT` holds a value other than `none`, `warn`, or `require`, when a layer declared in `registry.yaml` carries a trust policy that breaks a [policy rule](../../signing-and-attestation/registry/trust-policy#policy-rules), including a key whose name begins with `trust` and that is no trust key, and when `PODIUM_LAYER_TRUST_FLOOR_FILE` or the `registry.yaml` key `trust_floor` holds a value the registry cannot use or is set on a multi-tenant registry. 0.7.0 read none of them and ignored the `trust_mode`, `trust_requirements`, and `trust_layer_root` keys of a declaration.
- A start refuses with `config.invalid` when `PODIUM_ATTESTATION_TRUSTED_ROOT_FILE`, `PODIUM_SIGSTORE_ROOT_REFRESH`, `PODIUM_SIGSTORE_ROOT_REFRESH_TIMEOUT`, `PODIUM_SIGSTORE_ROOT_MAX_AGE`, `PODIUM_ATTESTATION_MAX_BYTES`, `PODIUM_ATTESTATION_MAX_BUNDLES`, `PODIUM_ATTESTATION_SIGNED_TIME_ALLOWANCE`, or a `sigstore.instances` entry of `registry.yaml` holds a value the registry cannot use, such as a trusted root file that cannot be read or a refresh interval below `1m`. Before the upgrade, check that any of them a deployment already sets holds a valid value. [Configuration → Author attestation](../../reference/configuration#author-attestation) gives each range. `PODIUM_SIGSTORE_TRUSTED_ROOT_FILE` keeps its meaning for `podium sign` and `podium verify`, and the registry does not read it for attestations.
- Each start re-evaluates the attestation links of every stored layer of every tenant before it serves. A start that cannot complete this, such as one whose store cannot be read or one that cannot list the tenants of a multi-tenant registry, fails with an error that names the step.
- A layer under `none` whose snapshot holds `.podium/attestations/` now gets `unverified` links to the bundles that verify under a configured instance, and those bundles count toward the tenant's storage quota.
- An ingest whose package walk fails, such as one that meets an unreadable directory of a `local` layer, now writes no `DOMAIN.md` record before it fails. 0.7.0 wrote the domain records first.
- A read that cannot read the layer rows now uses the rows of the tenant's last successful read, and a tenant with no successful read sees no layer. 0.7.0 used the layers of the start for every tenant.
- `podium layer reorder` and a `podium layer update` without a visibility flag no longer write the visibility of every layer they touch; they keep the stored one.
- `podium admin migrate-to-standard` copies the outcome of each migrated version, its links, and the bundles they reference. It copies no root record, because each target process writes the record of the trusted roots it uses.
- A rollback to 0.7.0 restores the backup taken before the upgrade, which holds no trust policy, tenant floor, or attestation record. [Return to 0.8.0 after a rollback](#return-to-080-after-a-rollback) sets each policy again with its mark in one update.

### Bounded Git fetch

From 0.8.0, each ingest of a `git` layer clones the tracked ref alone, with no tags, at the depth that `PODIUM_GIT_FETCH_DEPTH` or the `registry.yaml` key `git_fetch_depth` sets, 16 commits by default, and fetches again at four times the depth while the force-push check cannot decide from the history it holds. 0.7.0 cloned the complete history once a layer had a last ingested commit.

- A remote that cannot serve the history the check needs fails the ingest with `ingest.source_unreachable`. Such a remote is a shallow mirror whose history does not reach the layer's last ingested commit. 0.7.0 reported such an ingest as a rewritten history, which emitted `layer.history_rewritten` and, under `force_push_policy: strict`, refused the ingest. Before the upgrade, point each layer that tracks a shallow mirror at a repository with the full history, or deepen the mirror so that it holds the last ingested commit.
- A value of `PODIUM_GIT_FETCH_DEPTH` or `git_fetch_depth` that is not an integer from 1 to 2147483646 refuses startup with `config.invalid`.
- An ingest that reaches `PODIUM_GIT_FETCH_TIMEOUT` reports `details.constraint: "fetch_deadline"` in the reingest response, with the depth of the fetch that was running.

### Workspace `.podium` that is a symbolic link

From 0.8.0, `podium sync` reads and writes its lock and `sync.yaml` only when the target's `.podium` is a directory rather than a symbolic link. A target whose `.podium` is a symbolic link, such as one that shares `sync.yaml` across Git worktrees, or whose `.podium` is not a directory, fails these commands before they write anything: `podium sync`, `podium sync override`, `podium sync save-as`, `podium profile edit`, and `podium init` in that workspace. The error names `.podium`, states that it is a symbolic link or not a directory, and says to replace it with a directory that holds the files. 0.7.0 read and wrote through the link.

- Before the upgrade, find each target whose `.podium` is a symbolic link, replace the link with a directory, and copy `sync.yaml`, `sync.local.yaml`, and `sync.lock` into it.
- A `kind: marketplace` target whose repository commits `.podium` as a symbolic link fails its render the same way. Remove the link from the repository.
- A harness configuration file that sync merges entries into or injects into, such as `.mcp.json`, `AGENTS.md`, or `CLAUDE.md`, and that is a symbolic link resolving outside the target, into `.git`, or into `.podium/`, fails the write, and a render fails its target. A link to a file inside the target, such as `GEMINI.md` linked to `AGENTS.md`, is updated through the link and kept, where 0.7.0 replaced the link with a regular file. Before the upgrade, replace each such file that links outside the target, such as one linked into a dotfiles repository, with a regular file.
- The stale-file cleanup removes only a regular file inside the target and never removes a directory recursively. It names each lock entry whose path is not a safe relative path inside the target on standard error, leaves it out of the new lock, and continues.
- A rollback to 0.7.0 needs no step. 0.7.0 reads the files from the directory.

### YAML anchors and aliases in `sync.yaml`

From 0.8.0, every reader of `sync.yaml` refuses a file that holds a YAML anchor (`&name`) or an alias (`*name`) anywhere, including a merge key whose value is an alias (`<<: *name`) and a later document of the file. The rule covers `~/.podium/sync.yaml`, the workspace `.podium/sync.yaml` and `.podium/sync.local.yaml`, the machine file, and a file that `podium sync --config` names, and it covers every block of the file: `defaults`, `profiles`, `targets`, `listing_budgets`, and keys the schema does not name. 0.7.0 expanded such aliases, so a committed file of a few kilobytes made every command that reads the configuration run for minutes, and made `podium sync save-as` and `podium sync` write files of hundreds of megabytes.

- A 0.7.0 `sync.yaml` that uses anchors stops loading after the upgrade. The error names the file and the line of the first anchor, as in `<workspace>/.podium/sync.yaml: line 3: anchor &base: YAML anchors and aliases are not accepted; write each value out in full`, where the CLI prints the absolute path of the file. `podium sync save-as`, `podium profile edit`, and `podium config show` exit 1. `podium sync`, `podium verify`, and a `podium sync override` that re-materializes exit 2 with `config.attestation_policy_unavailable`. `podium-mcp` refuses to start, and the SDKs refuse construction with the same code. `podium status`, `podium login`, `podium logout`, and the `podium layer` commands take no value from any `sync.yaml` while one holds an anchor, so pass `--registry` or set `PODIUM_REGISTRY` for them.
- Rewrite each such file without anchors before the upgrade. Replace each alias with the value its anchor names and remove the anchor. Replace a merge key whose value is an alias with the keys it merged, or with an inline mapping such as `<<: {max_chars: 12000}`. A `&` or a `*` inside a comment or a quoted string is text and needs no change.
- A `.podium/sync.lock` that holds an anchor or an alias cannot be read. `podium sync` and `podium sync override` name it on standard error and run as if no prior lock existed, so the stale-file cleanup removes none of the files that lock records, and an override records its toggles in a new lock. Podium writes no anchor into a lock, so only a lock edited by hand holds one.
- A rollback to 0.7.0 needs no step. 0.7.0 reads a file without anchors as before.

### File hashes in the sync lock

From 0.8.0, `podium sync` records a `file_hash` for each file it writes whole in `<target>/.podium/sync.lock`, and the stale-file cleanup deletes an out-of-scope file only when its current bytes match that hash. A lock written by 0.7.0 records no `file_hash`, so the first sync after the upgrade deletes none of the out-of-scope files that lock records. The sync leaves each one in place, names it on standard error in a line that starts with `sync: stale-file cleanup: skipping` and states that the lock entry records no `file_hash`, and writes a lock without its entry, so later syncs do not name that file again. Every file the sync writes gets a `file_hash` in the new lock. The exception is an entry that a sync carries over unchanged: the previous output of an artifact whose manifest does not parse, which sync keeps under `on_unparseable: keep`. Such an entry keeps the 0.7.0 form without a `file_hash` until the artifact is written again, and sync names the file at the sync where the artifact leaves the scope, which can be later than the first sync after the upgrade.

- To have the cleanup remove the files of a planned scope change, run that sync with 0.7.0 before the upgrade.
- After the first sync with 0.8.0, delete by hand each file that the standard error output names and that the target no longer needs. A file that a later 0.8.0 sync writes again records a `file_hash`, and later cleanups remove it as usual.
- A `kind: marketplace` render fails instead of keeping such a file. The first render after the upgrade that would remove a file the committed 0.7.0 lock records exits non-zero before it writes or removes anything, pushes nothing, and names each file with the reason that the lock entry records no `file_hash`. Remove the named files from the marketplace repository by hand, or remove their entries from `.podium/sync.lock` for a file the render did not write, and commit the change. The failed render left the checkout as it was, so the next run renders the whole catalog change and publishes it. Each successful render writes a `file_hash` for every file it renders into the lock in the checkout. That lock reaches the repository with the next commit the publish phase makes, because the lock alone does not count as a change. Until then, a render that starts from a fresh checkout of the repository, such as one a CI job clones, still reads the committed 0.7.0 lock, and a render in it that would remove a file fails in the same way. A render that reuses a checkout reads the lock the previous render wrote there.
- A shared config file that sync merges entries into, such as `.mcp.json` or `AGENTS.md`, records no `file_hash`. The cleanup strips Podium's entries from it as before and never deletes it.
- A rollback to 0.7.0 needs no step. 0.7.0 ignores the `file_hash` key and removes out-of-scope files without checking them.

### Author attestation in `podium sync`, marketplace renders, and `podium verify`

From 0.8.0, `podium sync` and `podium verify` check author attestations under a consumer trust policy that they read from `PODIUM_ATTESTATION_POLICY`, `PODIUM_ATTESTATION_POLICY_FILE`, and the `defaults.attestation` block of `~/.podium/sync.yaml` and the workspace `sync.yaml` files ([Author attestation in `podium sync`](../../signing-and-attestation/consumers/podium-sync)). A run that sets no policy checks no attestation, and the checks below that run under every mode refuse no record of a registry that follows the spec.

- A server-source sync refuses a record whose ID differs from the ID it requested, and it no longer requests a sync-manifest ID that breaks the well-formed rule. Every sync refuses an ID or a resource path with a segment that is not a portable name, such as `CON`, `a.`, or `CLOSE-~1`, under every mode. A resource name with a backslash now refuses its whole package, where 0.7.0 skipped that one file and wrote the rest. Rename such an artifact or resource; `lint.non_portable_name` names it at ingest.
- A workspace sync that refuses a record writes the other records, keeps the refused record's earlier files and lock entries, and exits 1, where a failed load failed the target before. A `--config` run counts such a target as failed.
- A policy that does not load, including a `defaults.attestation` block with an unknown key or a value of another type, exits with status 2 and `config.attestation_policy_unavailable` before any request.
- `podium sync` exits with status 2 and `config.attestation_policy_unavailable`, where 0.7.0 exited 1, for a `sync.yaml` scope or a `--config` file that exists and cannot be read, is not valid YAML, holds a value the schema does not accept, or holds a YAML anchor or alias, in every mode, `--check` and `--config` included. A `listing_budgets` value of the wrong YAML type still exits 1. A CI job or script that treats exit status 1 as a configuration failure also treats status 2 as one.
- A `kind: marketplace` render fails its target, before it writes and before `publish`, on a record that a check refuses. Plugin names that are not portable, such as `con`, and names that two plugins share without regard to case or Unicode composition, now refuse the configuration with `config.invalid`; rename such a plugin before the upgrade, which also renames its subtree in the published repository.
- The sync lock records version 2. An entry of an artifact whose check accepted a bundle records `package_digest` and `attestations`. A 0.8.0 sync reads a lock of version 1 and writes version 2. A rollback to 0.7.0 reads a version 2 lock and ignores the two members. A lock whose version is above 2 is named on standard error and read as no prior lock.
- Two IDs under different consumer trust policy rules that write one file, add one named entry such as `mcpServers.db`, or write into one owned directory such as `.claude/skills/pay/`, compared without regard to letter case, Unicode composition, and trailing dots and spaces, contest the output: the ID under `require` keeps it and the other is skipped with `materialize.output_conflict`, where 0.7.0 let the later record replace the earlier one. A contest whose stricter mode is `warn` is a warning, and both it and a contest of two `none` rules are written as IDs under one rule, which [Artifacts that write one output](#artifacts-that-write-one-output) describes. Every marketplace render in which two IDs contest a unit fails its target, whatever the modes, which includes two skills with one last segment in one plugin. Rename one artifact or narrow the scope of the target. A record whose output would lie under `.podium/` outside `.podium/resources/<id>/` or under `.git` is skipped with the constraint `reserved_path`.
- Under a consumer trust policy above `none`, `podium sync` and `podium-mcp` keep the output record `.podium/outputs.json` at each destination, which lists the output each ID wrote, and lock it through `.podium/outputs.json.lock`. An ID under `require` whose output a sync removes keeps its paths reserved, so another ID cannot take them in a later run; `podium output release <id> --target <dir>` ends the hold. `podium init` adds the lock to `.gitignore`; add `.podium/outputs.json.lock` to the `.gitignore` of an existing workspace. A record that does not parse stops a sync under a `require` policy until it is repaired or deleted. A consumer with no policy refuses to write over output that the record lists.
- `PODIUM_LOCK_STALE_AFTER`, default `10s`, sets when a lock left by a killed process is taken over. A destination that several hosts write over NFS or SMB sets it to at least the attribute-cache lifetime of the clients plus `5s`. A value below `10s` stops `podium sync`, `podium output release`, and `podium-mcp` at their start with `config.invalid`. A rollback to 0.7.0 ignores the record and the lock.
- `podium verify <artifact>` prints the request binding and the attestation result on standard output and exits 1 on a refusal under `require`. A script that parses its standard output reads the new lines.
- `podium verify <artifact>` also recomputes the delivery hash from the served record and refuses a record that does not reproduce it with `materialize.content_hash_mismatch`, and a delivery signature that does not verify with `materialize.signature_invalid`. The `--signature` form now verifies the delivery signature as well, and exits 1 when the response carries none. Standard error reads `verify ok` only when the command exits 0, so a script that checks the outcome reads the exit status. [`podium verify`](../../reference/cli#podium-verify) describes the forms.

### Artifacts that write one output

From 0.8.0, `podium sync` writes IDs that resolve to one consumer trust policy rule, which includes every ID of a run with no policy, or to different rules none of which is `require`, in ascending byte order of the ID when they write one output, such as `dev/plain` and `ops/plain` writing `.claude/agents/plain.md`. The output of the ID that sorts last replaces the others, and each such output is a `materialize.output_conflict` warning on standard error that leaves the exit status unchanged ([Artifacts that write one output](../../reference/cli#artifacts-that-write-one-output)).

- Two `mcp-server` artifacts with one entry name, such as `dev/db` and `ops/db` with no `name`, now leave the entry of the ID that sorts last alone. 0.7.0 merged the two entries of `.mcp.json`, `.cursor/mcp.json`, `.gemini/settings.json`, and `opencode.json` into one entry that joined both argument or command lists, and wrote two `[mcp_servers.<name>]` tables into `.codex/config.toml`, which Codex cannot parse. The first sync after the upgrade rewrites the entry.
- A skill directory holds only the files of the ID that sorts last, where 0.7.0 also left the bundled files of the other ID in it. The files that 0.7.0 wrote there for a replaced ID stay after the first 0.8.0 sync: the 0.7.0 lock records no `file_hash` for them, so that sync leaves each one in place and names it on standard error, as [File hashes in the sync lock](#file-hashes-in-the-sync-lock) describes. Delete those files by hand.
- The lock file no longer records the replaced output under the replaced ID. A replaced ID that loses every output keeps one entry with no `materialized_path` that records its version, layer, and attestation members, so `pin_signers` still compares its signers. 0.7.0 reads such an entry and removes nothing for it.
- To keep both artifacts, rename one of them or give the `mcp-server` a distinct `name` before the upgrade. To keep the other artifact, exclude the ID that sorts last from the scope of the target.
- A rollback to 0.7.0 merges the entries again.

### Names that a filesystem resolves to `.git` or `.podium`

From 0.8.0, Podium refuses a `.git` path segment, and a segment that a filesystem resolves to `.git` or `.podium` although its bytes differ, on every platform. The refused forms follow Git's `core.protectHFS` and `core.protectNTFS` checks: a different letter case, a code point that HFS+ ignores, such as `.git` preceded by U+200C ZERO WIDTH NON-JOINER, the trailing spaces and periods that NTFS strips, an NTFS alternate data stream such as `.git::$INDEX_ALLOCATION`, and the NTFS short names. 0.7.0 refused none of these forms at write or at ingest.

- A layer that holds a package below a directory with such a name fails its ingest, and the reingest answers `ingest.lint_failed`. A filesystem-source `podium sync` and a workspace overlay with such a package fail the same way, and `podium import` refuses such a `--source` subdirectory. Before the upgrade, search each layer for directory names that name `.git` or `.podium` and rename them. Such a name is `GIT~1`, or `PODIUM~1` through `PODIUM~4`, in any letter case; an eight-character name of `PO`, up to four hexadecimal digits, `~`, and digits, such as `PO1A2B~1`; or `.git` or `.podium` with one of the ignored code points. Each form also matches when trailing spaces, periods, or a `:` and a stream name follow it. Package discovery already skipped a directory whose name begins with a dot.
- A directory or file named exactly `.git` inside a package, such as the repository of a skill directory that is a Git clone, is left out of the package, and its files enter no content hash. A package that bundles a file under another name that resolves to `.git`, such as `.GIT` or `GIT~1`, fails ingest with `lint.resource_path_reserved`. Before the upgrade, run `podium lint --registry <path>` from a 0.8.0 `podium` binary on each filesystem layer, and on a checkout of each `git` layer, and rename or remove such directories. A 0.7.0 `podium lint` does not report them.
- A version that 0.7.0 stored with resources under `.git/` cannot be written by the MCP server's `load_artifact` or by the SDKs' `materialize()`, which refuse the path, and `podium sync` leaves those files out with a warning. Reingest the layer to store the package without `.git`. The content hash changes, so an artifact that declares its version needs a new version: at the stored version, ingest rejects the new bytes with `ingest.immutable_violation`. A skill that declares no version receives a new registry-assigned version.
- `podium sync` and a `kind: marketplace` render do not write an output path with such a segment, and they skip a lock entry that names one, with a warning on standard error that names the path.
- The Python and TypeScript SDKs skip a workspace overlay that holds such a package, with a warning, and `materialize()` raises `MaterializeError` for a canonical ID or a resource path with a segment that names `.git`.
- A consumer or `podium lint` rolled back to 0.7.0 needs no step.

### Entity tags and layer-qualified loads

From 0.8.0, the entity tag of a `load_artifact` response names the served copy: it is `"<content_hash>+<fingerprint>"` on every response, where the fingerprint covers the delivery record version, the serving layer, the time the registry stored the version, `overrides`, and the attestation members. 0.7.0 sent `"<content_hash>"`.

- A tag that 0.7.0 sent matches no 0.8.0 response. A client that sends back the tag it received, such as a 0.8.0 `podium-mcp`, gets the full response at its first revalidation of each cached record after the upgrade, and `304` from then on.
- A 0.7.0 `podium-mcp` is refused by the built-in `mcp` minimum of 0.8.0 ([Client version floor](#client-version-floor)), so it does not reach the new tag.
- A `GET /v1/load_artifact` whose `id` holds `@` is answered with `400 registry.invalid_argument`. 0.7.0 answered `404 registry.not_found`. A script that sends a pinned reference such as `finance/ap/pay-invoice@1.2.0` in `id` sends the version in `version` instead.
- `load_artifact` takes a `layer` parameter and `artifacts:batchLoad` a `layer_pins` member, which load one layer's copy of an ID. A request selects a version 3 delivery record, which frames the serving layer, with the `X-Podium-Delivery-Record: 3` header or the `delivery_record: 3` body member. A 0.7.0 registry ignores both and serves version 2. The [HTTP API reference](../../reference/http-api#layer-qualified-loads) describes them.
- `artifacts:batchLoad` answers a request whose `version_pins` or `layer_pins` holds a key that `ids` does not list with `400 registry.invalid_argument`, and the message names the member and the key. 0.7.0 ignored such a `version_pins` key. The 0.7.0 SDKs and `podium` CLI send no such key, so only a script that calls the HTTP API directly is affected; it lists each pinned ID in `ids` or drops the pin.
- `search_artifacts` results, `load_domain` notable entries, and batch items carry `layer`, and a `HEAD` of `load_artifact` carries `X-Podium-Layer` and `X-Podium-Artifact-Revision`. A client that rejects unknown members or headers accepts them.

### Resolution of copies in several layers

From 0.8.0, a load that names no layer serves the copy of the caller's serving layer when several layers hold one artifact ID. 0.7.0 resolved the version over the versions of every visible layer that held the ID, so the newest version of any of them was served. The order, highest first, is the caller's own user-defined layers, the admin-defined layers, every other user-defined layer the caller sees, and the rows an earlier release stored with no layer. [Copies of one ID in several layers](../content/layers#copies-of-one-id-in-several-layers) describes it.

This applies to every ID that two or more layers hold. From 0.8.0, ingest stores a copy of an ID in each layer that publishes it, as [Copies of one ID at ingest](#copies-of-one-id-at-ingest) describes. Copies also exist in a store that 0.7.0 wrote: after a layer is restored while another layer published the ID in the meantime, after concurrent first ingests of two layers, and for IDs that a release before 0.6.0 admitted. For each such ID:

- The owner of a personal layer that holds a copy is served that copy. Every other caller who sees an admin-defined layer that holds the ID is served the copy of the highest-precedence such layer, whatever version another layer holds.
- Two admin-defined layers that hold one ID serve the copy of the layer with the higher order, or with the greater layer ID when both store one order.
- A version resolves within the serving layer. A `latest` load serves that layer's newest version rather than the newest version of every visible layer, and a pinned version, range, or content hash that only another layer holds is answered with `registry.not_found`. A consumer that pins a version another layer holds names the layer: the `layer` parameter, a `layer_pins` entry, or a reference that ends in `@layer:<layer-ref>`.
- A `latest` load warns about a deprecated newest version of the serving layer alone.
- A session records the serving layer with the version. A session that started before the upgrade starts afresh, because the registry keeps session records in memory.
- A tenant admin who loads with `as_admin` is served the admin copy ahead of another user's personal copy, and the admin's own personal copy ahead of both.
- A registry that does not enforce visibility, which is one with no identity provider, one with `PODIUM_IDENTITY_PROVIDER=external`, or one in public mode, resolves every caller as anonymous, so no caller owns a layer, and ranks every user-defined layer below the admin-defined layers.
- The `load_artifact` response, each batch item, and each sync-manifest entry carry `overrides`, the layers below the serving layer that the caller sees and that hold the ID. The entity tag covers `overrides`, so a cached response of such an ID is answered in full at its first revalidation after the upgrade, and again whenever a lower layer gains or loses the ID.
- Search, `load_domain`, the catalog, the sync manifest, `dependents_of`, the dependency ranking signal, the scope preview, the visible storage figure, and the usage, overlap, and coverage reports read the serving copy. `dependents_of` and the ranking signal count an edge only when the layer that recorded it serves the declaring artifact, so the edges of an overridden copy no longer count. The coverage report counts an artifact served from the rows with no layer in `totals` and in no `layers` entry.
- `podium sync` against a target whose lock names another layer for such an ID writes `<id>: served from <layer> (was <layer>)` on standard error and loads the new copy, and `podium-mcp` writes a similar line when the serving layer of a `latest` load changes.

A rollback to 0.7.0 restores the backup the upgrade took, as [Rollback to 0.7.0](#rollback-to-070) describes, and with it the 0.7.0 resolution.

### Consumers of copies in several layers

From 0.8.0, `podium-mcp`, `podium sync`, `podium verify`, `podium artifact show`, and the language SDKs handle an artifact ID that several layers hold. Every load asks the registry for a version 3 delivery record, which frames the serving layer, and a load that names a layer is bound to a record of that layer. [Copies in several layers](../../consuming/browsing-the-catalog#copies-in-several-layers) describes the behavior.

- **`podium sync` against a registry before 0.8.0.** A server-source `podium sync`, its override, and a marketplace render name each sync-manifest entry's layer in its load. That layer comes from the registry, so under the default layer verification setting the load accepts the version 2 record that a registry before 0.8.0 serves and records the entry's layer in the lock, which the record does not attest. A version 2 response whose `layer` member names another layer than the entry is refused with the constraint `layer`. A qualified include, a qualified `override --add`, and the toggle it records name their layer explicitly and refuse a version 2 record with `materialize.request_mismatch` and the constraint `delivery_record`.
- **Record version floor.** Once a target writes an artifact from a version 3 record, its lock records the top-level `delivery_record: 3`, and every later run of that target refuses every version 2 record and fails before it writes. A run also fails when one of its loads receives version 2 and another receives version 3. A 0.7.0 `podium sync` ignores the member and drops it when it rewrites the lock, so after a 0.7.0 binary syncs a target, such as a teammate's checkout or a CI job that runs the older release, the target refuses version 2 records only again once a 0.8.0 run writes an artifact from a version 3 record. Upgrade every binary that syncs a target before you rely on the floor, and check that a committed lock still records `delivery_record: 3`. A 0.8.0 `podium sync` refuses a target whose lock records a `delivery_record` above 3, which a later release can write, with `materialize.record_version_unsupported` before any request, and leaves the lock as it is, so a 0.8.0 binary that shares a target with a later one does not lower its floor. A later release writes such a floor in a lock of version 2, which a 0.8.0 binary reads. See [Record version floor](../../reference/cli#record-version-floor).
- **Rollback of the registry.** After a rollback of the registry to 0.7.0 by restoring the backup, every `podium sync` target and marketplace render whose lock records `delivery_record: 3` refuses the version 2 records of the restored registry. Remove the `delivery_record: 3` line from the top level of each such `.podium/sync.lock`, including the lock committed in each marketplace repository; leave the artifact entries as they are. The next run accepts the version 2 records. Do the same when a target moves from a 0.8.0 registry to an earlier one.
- **The MCP server, `podium verify`, and the SDKs keep working against an earlier registry.** A load that names no layer accepts a version 2 record under the default layer verification setting. A load that names a layer, through the `layer` argument, `layer_pins`, `--layer`, or a `podium://artifact/<id>@layer:<layer-ref>` resource, refuses a version 2 record.
- **Layer verification setting.** `PODIUM_REQUIRE_LAYER_VERIFICATION` and `defaults.require_layer_verification`, `false` by default, make every load refuse a version 2 record. Turn the setting on once every registry a consumer reaches runs 0.8.0 or later, so a party that removes the request header cannot hide which copy was served. Such a party also downgrades the delivery hash: a version 2 record carries the SHA-256 delivery hash alone and no SHA-384 digest, and `podium-mcp`, `podium verify`, and the SDKs accept it on a load that names no layer while the setting is `false`. An invalid value refuses the `podium-mcp` start, makes `podium sync` and `podium verify` exit 2, and fails SDK client resolution. 0.9.0 removes the setting and refuses every version 2 record, as [Built-in client minimums and the end of delivery record version 2](#built-in-client-minimums-and-the-end-of-delivery-record-version-2) describes.
- **Qualified includes and toggles.** A `sync.yaml` include and `podium sync override --add` accept `<id>@layer:<layer-ref>`, and the lock records `layer` on such a toggle. A 0.7.0 binary that shares the `sync.yaml` or the target reads a qualified include as a glob that matches nothing, so it drops the include, and reads a qualified toggle as a bare ID.
- **`podium-mcp` cache.** The resolution cache, the delivery directories of the content cache, and the revision marks are kept per layer. Entries, directories, and marks that an earlier release wrote are not read, so the first load of each artifact after the upgrade fetches it from the registry and its first `latest` load sets a new mark. A `podium-mcp` in `offline-only` answers those loads with the cache-miss error until a run in another mode loads them again. In `always-revalidate`, a bare `latest` and a bare pinned version expire after the resolution TTL, because the serving layer can change: an expired entry is resolved again with a conditional `GET` that carries the stored entity tag rather than with a `HEAD`, and an unchanged copy is still answered with `304`. Before 0.8.0 the TTL was never applied. The offline modes keep serving a present entry whatever its age.
- **Revision marks per layer.** A move to an older copy in a lower layer is accepted. A version 2 answer is compared with the greatest mark of every layer. Marks that `podium-mcp` took from a registry before 0.8.0 come from version 2 answers, which name no layer, so they stop constraining the version 3 answers that the registry serves after its upgrade, and the first `latest` load of each layer's copy after the upgrade is accepted as that layer's new mark. A 0.7.0 `podium-mcp` kept one mark per ID, so against a registry that serves several copies of an ID it refused a legitimate move to an older copy with `materialize.stale_resolution`, which is one reason a 0.8.0 registry refuses `podium-mcp` releases before 0.8.0 ([Client version floor](#client-version-floor)). `podium cache reset-revisions` deletes the marks of every layer.
- **Layer-change lines.** `podium sync` writes `<id>: served from <layer> (was <layer>)` on standard error when an ID's layer differs from the one the target's lock records, and `podium-mcp` writes a similar line when the serving layer of a `latest` load changes.
- **Workspace overlay label in `podium sync`.** `podium sync` lists an artifact that the workspace overlay serves under the layer `overlay` and records `layer: overlay` in its lock entries, whatever the overlay directory is called. 0.7.0 used the name of the overlay directory, so an overlay at `.podium/overlay/` already recorded `overlay`. A target that 0.7.0 synced with an overlay directory of another name, such as `team`, recorded that name, and the first 0.8.0 sync with the same overlay writes `<id>: served from overlay (was team)` for each overlay artifact and rewrites the lock entries.

### SHA-384 digests in delivery record version 3

From 0.8.0, a version 3 delivery record also frames SHA-384 digests: the content digest of the stored artifact and a content digest for each bundled resource. Its `delivery_hash` is a SHA-384 digest written `sha384:` followed by 96 lowercase hexadecimal digits. A version 2 record is unchanged, and its `delivery_hash` stays a `sha256:` value.

- A response or batch item that carries a version 3 record carries `content_digest` at the top level, in each `large_resources` and `manifest_body_url` link object, and in each batch reference. A response that carries a version 2 record carries no `content_digest`. The [HTTP API reference](../../reference/http-api#verifying-a-response) gives the framing.
- `podium-mcp`, `podium sync`, `podium verify`, and both SDKs check each fetched resource body and manifest document against both digests, and refuse a body that matches its `content_hash` and not its `content_digest` with `materialize.content_hash_mismatch`. A version 3 record whose `delivery_hash` is a `sha256:` value, and a version 2 record whose `delivery_hash` is a `sha384:` value, are refused with the same code.
- A client that reads the HTTP API directly and verifies version 3 records itself frames the digests and hashes the record with SHA-384. A client that asks for no version 3 record keeps receiving version 2.
- The registry-managed signer and verifier accept exactly `sha256:` followed by 64 lowercase hexadecimal digits and `sha384:` followed by 96. Under the default `registry-managed` provider, `podium sign --content-hash` refuses any other value with `sign failed:`, signs nothing, and exits 1, and `podium verify --content-hash` refuses it, printing `verify failed: signature_invalid:` followed by the reason, and exits 1. A script that passed a value with uppercase digits or another tag passes the lowercase `sha256:` value instead. The other providers keep their behavior: `--provider noop` signs any value and `podium verify --provider noop` refuses every envelope, and `--provider sigstore-keyless` refuses every tag other than `sha256:`, as before.
- The registry computes the digests per response from the bytes its stored-row admission check reads, so the upgrade adds no store migration and no stored column.
- A `podium-mcp` content cache entry whose delivery directory holds no content digest file, whatever its record version, and one whose version 3 record holds an empty content digest, are cache misses. Only development builds made before the 0.8.0 release wrote such entries, and a load in a mode other than `offline-only` fetches each one again.
- A `podium` CLI or SDK rolled back to 0.7.0 asks for no version 3 record, and a 0.8.0 registry serves it version 2. A `podium-mcp` rolled back to 0.7.0 is refused by a 0.8.0 registry under the built-in `mcp` minimum, as [Client version floor](#client-version-floor) describes.

### Private cache headers on registry responses

From 0.8.0, every registry response under `/v1/`, under `/scim/v2/`, and on the filesystem backend's `/objects/` route carries the `private` cache directive. The `/objects/` route sent `Cache-Control: public, max-age=31536000, immutable` in 0.7.0, so a CDN or a caching proxy in front of the registry could serve resource bytes to a caller the registry refuses, and the JSON responses carried no `Cache-Control` header.

- Every such response sends `private, no-cache`, an error response included. The event stream sends `private, no-cache` where 0.7.0 sent `no-cache`.
- The `/objects/` route and the attestation bundle read also send an `ETag` and answer a matching `If-None-Match` with `304` after the visibility check, where 0.7.0 let a cache keep the bytes for a year. A client that fetches the same object again pays one round trip and no body.
- Web UI sign-out sends `Clear-Site-Data: "cache"`, so the browser discards what it cached for the registry.
- A CDN or a caching proxy in front of the registry stops storing these responses. A cache rule that overrides the origin's `Cache-Control` for `/objects/` or `/v1/` serves one caller's response to another; remove such a rule before the upgrade.
- Objects fetched through presigned S3 URLs keep `public, max-age=31536000, immutable`, so a CDN in front of the bucket is unaffected.

### `mcp-server` artifacts through the MCP server

From 0.8.0, `mcp-server` artifacts are left out of the MCP server's results, as the specification states. The registry applies the filter to every request whose `X-Podium-Client` name is `mcp`, and the MCP server applies it again to workspace-overlay artifacts, to records its content cache serves, and to a registry that does not filter. `search_artifacts` and the `load_domain` notable list leave them out, and `load_artifact` refuses one with `registry.not_found` and writes nothing. 0.7.0 listed them and wrote each loaded server's entry into the harness configuration, such as `.mcp.json` or `.codex/config.toml`.

- A host or script that loads `mcp-server` artifacts through the MCP server receives `registry.not_found` after the upgrade. Deliver them with `podium sync`, which writes them into the harness configuration for the next session, or load them through an SDK.
- The registry records the refusal as it records a load of an ID that does not exist: an `artifact.loaded` audit event of result size 0 and no load count in the usage report. The MCP server records no local `artifact.loaded` event for it. A search from the MCP server ranks only the other artifacts, so its `total_matched`, its `artifacts.searched` `context.results`, and its usage-report search hits name no `mcp-server` artifact.
- The registry judges an artifact by the version a request resolves to. An artifact whose latest version is an `mcp-server` is left out of the MCP server's search and domain map even when an earlier version has another type, and a `load_artifact` pinned to that earlier version still loads it.
- `search_artifacts`, `load_domain`, and `load_artifact` responses carry `Vary: X-Podium-Client`. A caching proxy in front of the registry keys its entries on that header.
- The filter keys on the self-reported client name and is not access control. A program that sends `X-Podium-Client: name=mcp` loses `mcp-server` artifacts from its own results; send another name, such as `sdk`, to receive them.
- An entry that an earlier `load_artifact` wrote stays in the harness configuration file. A `podium sync` that writes into the same file rewrites Podium's entries there and keeps the entry only when the synced selection includes that artifact. Otherwise, delete the entry by hand.
- After a rollback to 0.7.0, the registry serves `mcp-server` artifacts to the MCP server again. A 0.8.0 MCP server still leaves them out, because it applies the filter to a registry that does not filter. A 0.7.0 MCP server lists them and writes the entry of each one it loads into the harness configuration.

### MCP server names and encoded harness configuration

From 0.8.0, the declared `name` of an `mcp-server` artifact is 1 to 64 ASCII letters, digits, `_`, or `-`. The name is the key of the server's entry in `.mcp.json`, `.codex/config.toml`, and the other harness configuration files. 0.7.0 accepted any string and wrote it into the `[mcp_servers.<name>]` header of `.codex/config.toml` unescaped.

- Before the upgrade, search each layer for `mcp-server` artifacts whose `name` holds another character, such as a dot or a space, and rename them. An `mcp-server` that declares no `name` takes the last segment of its ID and is unaffected.
- Ingest refuses such an artifact with `ingest.invalid_artifact` and `details.constraint: "mcp_server_name"`, and `podium layer reingest` names it. A filesystem-source `podium sync` drops it and exits 1, and `podium lint` lists it in `rejected`.
- A version that 0.7.0 stored keeps being served. `podium sync` and `load_artifact` refuse to materialize it for every harness other than `none` with `materialize.untranslatable`, which fails the sync target, and a marketplace render fails its target. Ingest a renamed version to restore the sync. A workspace-overlay artifact with such a name is refused the same way.
- The adapters now write a TOML key that is not a bare key as a quoted key, escape every control character in TOML and YAML strings, and write the `paths:` globs of a `claude-code` rule and the `name` and `description` of the `SKILL.md` a marketplace emitter writes for a rule as double-quoted scalars. A first sync or render after the upgrade rewrites those files; their decoded values are unchanged.
- A canonical ID that holds a control character, such as a directory name with a line feed or a tab, is refused at ingest with `ingest.invalid_artifact` and `details.constraint: "id_control_character"`, dropped by a filesystem-source `podium sync` and by `podium lint`, and refused by `podium sync`, `load_artifact`, and a marketplace render with `materialize.untranslatable` when a version that 0.7.0 stored is served. Rename such a directory before the upgrade.
- 0.7.0 wrote such an ID into the marker comments of `AGENTS.md`, `GEMINI.md`, `CLAUDE.md`, and `.codex/config.toml` as it was. A line feed split the marker across lines, so the text of the ID after the line feed stood in the file as content, and in `.codex/config.toml` it could add a key or a table. The first successful 0.8.0 `podium sync` of a workspace target removes each such block that the target's `.podium/sync.lock` records for an ID with a line feed, from the begin marker through the text of the ID after the end marker, when the file holds it byte for byte. A sync fails while the registry still serves the artifact under that ID, because the ID is refused, so the removal happens at the first sync after the artifact is renamed or removed; the lock of a failed sync stays in place until then. It does not remove text that an earlier 0.7.0 sync already left behind outside a block, text in a file whose line endings a checkout converted, or a block that `load_artifact` wrote, because no lock records its ID. If a workspace ever synced or loaded such an ID, inspect `.codex/config.toml`, `AGENTS.md`, `GEMINI.md`, and `CLAUDE.md` for lines directly after a `podium:end:` marker and for keys under the operator's own tables that Podium did not write, and delete them.
- An mcp-server whose name equals a server the operator configured, such as `github` in the operator's own `.mcp.json` `mcpServers`, or `[mcp_servers.github]` in `.codex/config.toml`, is now refused with `materialize.untranslatable` and `details.constraint: "operator_entry"`, and the operator's entry is left unchanged. 0.7.0 merged Podium's command into the operator's entry, where it ran with the operator's `env`, and removing the artifact removed the operator's entry; in `.codex/config.toml` the duplicate table made the file unreadable. Rename the artifact's `name`, or remove the operator's entry. If an entry that 0.7.0 merged is still in the file, the first 0.8.0 sync removes it with Podium's index, so restore the operator's entry by hand afterwards.
- A line of a rule body that reads as an inject marker, such as `<!-- podium:end:<id> -->`, is written with a backslash before the colon that follows `podium`. 0.7.0 ended the block at such a line and left the rest of the body in the file as operator content, which a later sync and the artifact's removal kept. Delete such text by hand.
- A trust region that the `claude-code` adapter writes escapes its `source` attribute, and a `</untrusted-data` closing tag inside the prose of a region is written as `&lt;/untrusted-data`, so the prose cannot end the region early.
- A rollback to 0.7.0 needs no step for the quoted TOML keys and the double-quoted scalars, which 0.7.0 reads. 0.7.0 reads an escaped marker line of a body as content.

### `DOMAIN.md` records of unregistered layers

From 0.8.0, a stored `DOMAIN.md` follows the lifecycle of its layer's artifacts. In 0.7.0, a `DOMAIN.md` record was never removed: one deleted from the source, and every one of an unregistered or purged layer, stayed served.

- The first start of 0.8.0 adds a `deleted_at` column to the `domains` table of the SQLite and Postgres stores.
- Each start and each store retention sweep soft-delete the `DOMAIN.md` records 0.7.0 kept behind an unregister. A record of a layer that is unregistered takes the layer's unregister time, so a restore of the layer serves it again and a registration under its ID does not. A record of a layer the store no longer holds, because the purge removed the layer, takes the time of the pass, and the purge deletes it at the end of the recovery window. A pass that changes a record logs the counts in a line that begins `unserved domains:`.
- A registration under the ID of an unregistered layer, or of a layer the store does not hold, soft-deletes every `DOMAIN.md` record still served under that ID before it registers the layer.
- An ingest that cannot read a `DOMAIN.md` of its source, or cannot walk a directory of it, fails before it stores or removes anything, as one that cannot read a package does. In 0.7.0 it skipped the file.
- A `DOMAIN.md` that was deleted from the source before the upgrade is removed by the first completed ingest of its layer on 0.8.0. Reingest the layers whose `DOMAIN.md` files changed.

### Writes on declared layers

From 0.8.0, the layer endpoints refuse the writes that the next start would undo on a layer declared in `registry.yaml`. In 0.7.0 they were answered with success and reverted at the next start.

- An update or a registration that would change a declared layer's visibility, `repo` or its credential, `ref`, `root`, `local_path`, `git_provider`, `force_push_policy`, or owner is refused with `400 registry.invalid_argument`. Change the entry in `registry.yaml` and restart the registry instead. Automation that changes a declared layer through the API stops working and moves to the file.
- A reorder that names a declared layer and would write it another order is refused with `400 registry.invalid_argument`, and writes no order. Change the order of the entries in `registry.yaml`. A reorder that names no declared layer is never refused for this reason.
- The first start of 0.8.0 multiplies the order of every stored layer, live or unregistered, by ten once, logs a line that begins `layer order scale:`, and records that it ran. The record and the multiplication are one store transaction, so a start that fails during the pass changes no order, and of several replicas that start together only one multiplies. The start then writes the declared layers 10, 20, 30, and so on by their place in `registry.yaml`, and the `--layer-path` layers on the same scale, which is the scale a reorder writes. The precedence of the stored layers among themselves is unchanged. A `layer list` reports the larger order values.
- `podium admin migrate-to-standard` copies the source's record of the multiplication to the target, so the target's first start multiplies the copied orders only when the source's start would have.
- An unregister of a declared layer is refused with `400 registry.invalid_argument`. Delete the entry from `registry.yaml`, restart the registry, and then unregister the layer, which stays registered with its stored visibility until then.
- The first start of 0.8.0 adds a `declared` column to the layer table of the SQLite and Postgres stores and sets it on each declared layer. From then on, each start logs a warning for a registered layer whose entry was removed from `registry.yaml`, until it is unregistered or registered again under its ID after its entry was removed. A layer whose entry was removed before the upgrade carries no marker and draws no warning.

### Ingests that an unregister overtakes

From 0.8.0, an ingest checks its claim on the layer in the store write of each artifact version, and an unregister clears that claim. In 0.7.0, an ingest that was running when its layer was unregistered could store versions after the unregister, and those versions stayed served.

- An ingest whose layer is unregistered while it runs stops at its next version and reports `superseded: true`. `podium layer reingest` prints the superseded line and exits as before.
- No read serves a version of an unregistered layer, also on a registry in public mode or with no identity provider.
- Each start and each store retention sweep soft-delete the versions and dependency edges that 0.7.0 left live behind an unregister. A row of a layer that is unregistered takes the layer's unregister time, so a restore of the layer serves it again. A row of a layer the store no longer holds, because the purge removed the layer, takes the time of the pass, and the purge deletes it at the end of the recovery window. A pass that changes a row logs the counts in a line that begins `unserved manifests:` or `unserved dependencies:`. The sweeps run every `PODIUM_STORE_RETENTION_INTERVAL_SECONDS`; with the sweeps turned off, only a start applies the rules. A start whose pass fails retries it with jittered backoff for up to five minutes before it serves, logging each failure in a line that begins `warning:`. If the pass still fails, the start serves, logs a line that begins `error:`, and retries the pass every minute until it succeeds. Until then, the rows 0.7.0 left on an unregistered or purged layer stay served, also to public callers; the `error:` line marks that window.
- A registration under an ID whose layer is unregistered, or that the store does not hold, soft-deletes every version still served under that ID before it registers the layer, so a layer registered again serves none of the earlier registration's versions.
- The dependency edges an ingest records name their layer and follow it: an unregister hides them from `dependents_of` and the dependency ranking, a restore brings them back, and the purge deletes them. Removing an artifact from its source hides the edges it recorded. `dependents_of` returns an edge only when the layer that recorded it serves the depending artifact to the caller.
- An edge that 0.7.0 recorded names no layer and no version. In a tenant that holds such an edge, each start and each sweep delete those edges and record the edges of every stored version again from its stored `ARTIFACT.md`, each under the version's layer and with its soft-delete. The pass logs a line that begins `unserved dependencies: tenant`. Until it runs, `dependents_of` does not return an edge that names no layer. An edge of an artifact whose stored version names no layer stays as it is.
- On Postgres, the registry creates a tenant's schema and its tables in one transaction, and the pass and the purge skip a schema that another process has created without its tables yet.
- The purge at the end of the recovery window deletes every version stored under the layer's ID, a live one included.
- The first start adds a `layer` and a `deleted_at` column to the `dependencies` table of the SQLite and Postgres stores.

### Writes on an unregistered layer

From 0.8.0, a layer update and a layer reorder write a layer only while it is registered. In 0.7.0, an update or a reorder that read a layer before an unregister of it landed wrote the layer back as registered, and the next ingest of the layer served the artifacts the unregister removed.

- An update whose layer is unregistered after the update read it stores nothing and is answered `404 registry.not_found`.
- A reorder that names such a layer writes the order of every other layer it names and is answered `404 registry.not_found` with a message naming the unregistered layer. A client that treated every reorder response other than `200` as a failure of the whole reorder reads the list again before it retries.
- An update or a reorder whose layer is unregistered and registered again under the same ID after it read the layer is answered `404 registry.not_found` as well, and writes nothing over the new registration. The registry tells the two registrations apart by `created_at`.
- A start that bootstraps a `--layer-path` layer keeps the layer's `created_at` when the layer is registered, where 0.7.0 set it to the start time. When the layer is unregistered while the start runs, the start registers it again.
- A layer that 0.7.0 resurrected this way stays registered. Unregister it again if it should not be served.
- A restore, a registration under the layer's ID, and a registry start that seeds the layer from `registry.yaml` or `--layer-path` register an unregistered layer again, as in 0.7.0.

### Visibility entries that are empty or hold a control character

From 0.8.0, a layer's `users` and `groups` entries are non-empty strings that contain no control character, such as a line feed, a carriage return, or a tab. 0.7.0 accepted any string, and the SQLite and Postgres stores read an entry containing a line feed back as several entries.

- Before the upgrade, check the `visibility:` block of each layer in `registry.yaml` and each `.layer-config` that a registry reads through `--layer-path` for an empty entry and for an entry with a control character. In `registry.yaml`, a `${NAME}` reference whose variable is unset or empty refuses the start ([`${NAME}` references in `registry.yaml`](#name-references-in-registryyaml-backward-incompatible)), and only `${NAME:-}` leaves an entry empty. A `.layer-config` file is not interpolated. A start that finds such an entry exits with `config.invalid`, and the message names the layer and the entry's position.
- A layer registration or update that carries such an entry, or an `owner` with a control character, is refused with `400 registry.invalid_argument`. A registration is refused the same way when the caller's subject, which the registry stores as the owner and `users` entry of a user-defined layer, contains a control character.
- A layer that 0.7.0 stored keeps its entries. Where its stored `users` or `groups` holds an empty entry, an update that sends that list back unchanged, as a client that returns the layer object it read does, is refused; send the list without the empty entry, or omit the member. The web UI's Edit dialog sends both lists on every update of an admin-defined layer, so such a layer cannot have its ref changed or its webhook secret rotated there until the empty entry is removed. The dialog shows the entry as a token labelled `(empty entry)`; remove that token, then save.
- White space around an entry is kept and matched as written, as in 0.7.0.
- A `users` or `groups` entry admits only an authenticated caller, through a non-empty subject, email, or group equal to the entry, so an empty entry that a layer already stores matches no caller. In 0.7.0 a layer whose `users` held an empty entry, or whose `groups` filter the SCIM directory resolved to an empty member name, was visible to every request that carried no credential, and the empty member name also admitted every authenticated caller whose token carried no email claim. Before the upgrade, find the layers whose stored `users` or `groups` hold an empty entry, with `podium layer list`, and give each layer that anonymous callers must keep reading `public: true`, or give it the subjects and groups it is meant for.

### SCIM resource ids and name uniqueness

From 0.8.0, the SCIM receiver assigns each new user and group a random id, such as `u-3f2b9c1e-7a4d-4c55-9e1a-0b6f2d8c4e7a`. 0.7.0 derived the id from the clock, so two creations within one clock tick received the same id and the second replaced the first, and it stored an id that a `POST` body carried. In both cases a group that listed the first user listed the second one instead.

- Users and groups that 0.7.0 created keep their ids, and a group's `members` that name them keep resolving.
- A `userName` is compared without regard to letter case, both for uniqueness and in a `userName` list filter. A `POST /scim/v2/Users` whose `userName` differs from a stored one only in case returns HTTP 409 with the SCIM error type `uniqueness`.
- A `PUT /scim/v2/Users/{id}` that gives a user the `userName` of another user, and a `PUT /scim/v2/Groups/{id}` that gives a group the `displayName` of another group, now return HTTP 409 with the SCIM error type `uniqueness`. A directory that 0.7.0 left holding two users whose `userName` values differ at most in letter case, or two groups with one `displayName`, refuses the next `PUT` that keeps the shared name on either resource. List the directory with `GET /scim/v2/Users` and `GET /scim/v2/Groups` before the upgrade, and delete the duplicate the identity provider no longer manages.
- If the directory ever held two users under one id, a group that named the first user resolved to the second. Re-push the groups from the identity provider after the upgrade so their `members` name the intended users.

### SCIM directories per tenant

From 0.8.0, the registry keeps one SCIM directory for each tenant, and each SCIM token acts on one tenant's directory. 0.7.0 kept one directory for the whole registry, so on a multi-tenant registry any listed token read and changed every tenant's users and groups, and a group that one tenant's identity provider pushed decided another tenant's `groups:` filters.

- From 0.8.0, the registry keeps the SCIM directory in its metadata store, so every replica on one store serves the same directory. 0.7.0 kept it in each process's memory or in the file `PODIUM_SCIM_STORE_PATH` named, so replicas did not share it. `PODIUM_SCIM_STORE_PATH` now names only a 0.7.0 file to import.
- A single-tenant registry needs no configuration step. Its tokens keep working. The first 0.8.0 start that finds a file at `PODIUM_SCIM_STORE_PATH` imports it into the `default` org, which is empty at the upgrade, and renames it to `<path>.imported.<time>`. Users whose `userName` values differ only in letter case become one user, and the start log names every such merge and every record it did not import. [Directory files of earlier releases](../identity/groups#directory-files-of-earlier-releases) gives the rule. After that import the identity provider is the source of truth: a replica whose file has the same content sets it aside as imported, and a replica whose file differs finds the directory populated, imports nothing, renames its file to `<path>.unimported.<time>`, and logs a warning. To add such a file's records, run `podium admin scim import --org default --merge <file>`; the merge only adds records and memberships, and it neither removes a membership nor deactivates a user. After every replica has started, run a full provisioning cycle from the identity provider so the directory matches the provider's current state, and remove the variable.
- On a multi-tenant registry, rewrite `PODIUM_SCIM_TOKENS` so that each entry binds a token to one organization, as in `acme=<token>,globex=<token>`. Give each tenant's identity provider its own token of at least 16 characters. A start with an entry that binds no tenant, an entry whose token is shorter, or a token that two entries bind to different organizations fails with `config.invalid_scim_tokens`.
- A start refuses with `config.scim_store_unavailable` when `PODIUM_SCIM_STORE_PATH` names something other than a regular file, a file that cannot be read or does not parse, or, on a single-tenant registry, a file whose users share one `id` with different `userName` values or whose groups share one `displayName`, and when it cannot rename the file. The rename needs write access to the file's directory, so a file mounted from a Secret or a ConfigMap, or on a read-only root filesystem such as the Helm chart's, refuses every start. Before the upgrade, copy the file to a writable directory and point the variable at it, and remove the duplicate users and groups. [`config.scim_store_unavailable` causes](../../reference/error-codes#configscim_store_unavailable-causes) lists the causes.
- On a multi-tenant registry, the start renames a 0.7.0 file at `PODIUM_SCIM_STORE_PATH` to `<path>.unimported.<time>` and imports nothing. The 0.7.0 file holds the records of every tenant and carries no tenant field, so importing it into one tenant gives that tenant every user and group of the file. Run a full provisioning cycle from each tenant's identity provider instead, which repopulates that tenant's directory. `podium admin scim import --org <org> --all-records-into-this-tenant <file>` imports every record of the file into one tenant, for a registry whose records all belong to that tenant.
- A rollback to 0.7.0 restores the backup taken before the upgrade; step 2 of [Rollback to 0.7.0](#rollback-to-070) renames the set-aside file back and sets the 0.7.0 form of `PODIUM_SCIM_TOKENS`, with bare tokens.
- The store that a rollback restores is a 0.7.0 store, so a return to 0.8.0 is a new upgrade: its first single-tenant start imports the file that 0.7.0 kept, as above. Run a full provisioning cycle from each identity provider after it.

### SCIM deactivation and PATCH

From 0.8.0, a SCIM user whose `active` is `false` grants nothing through a group, and the SCIM receiver applies `PATCH` requests to `/scim/v2/Users/{id}` and `/scim/v2/Groups/{id}`. 0.7.0 granted a deactivated user every group it belonged to and answered `PATCH` with HTTP 405, so the membership removals and deactivations that Okta and Entra ID send as `PATCH` never reached the directory.

- A user stored with `active` set to `false` loses its group grants at the upgrade. 0.7.0 stored `false` for a user created or replaced without an `active` attribute. 0.8.0 stores `true` for a creation without one, and a replacement without one keeps the stored value. Before the upgrade, list the directory with `GET /scim/v2/Users`, or read the store file that `PODIUM_SCIM_STORE_PATH` names, and note each user whose `active` is `false`. After the upgrade, reactivate each such user that should keep its grants, from the identity provider or with a `PUT` that sets `active` to `true`.
- The directory holds the memberships that 0.7.0 accepted. A membership the identity provider removed with a `PATCH` that 0.7.0 refused is still stored. After the upgrade, run a full provisioning cycle from the identity provider, such as **Restart provisioning** in Entra ID, or pushing each group again from the **Push Groups** tab in Okta, so the directory matches the identity provider.
- A `PATCH` path for an attribute the directory does not hold, such as Entra ID's `phoneNumbers[type eq "work"].value`, is ignored, so the rest of the request applies.
- A SCIM request body over 1 MiB returns HTTP 413. Raise `PODIUM_SCIM_MAX_BODY_BYTES` if an identity provider pushes larger groups in one request.
- A SCIM write that the metadata store does not commit changes nothing and returns HTTP 500. 0.7.0 kept a write that it could not save to its file in memory until the next restart and returned 400.

### Copies of one ID at ingest

From 0.8.0, an ingest stores an artifact whose ID or version another layer holds as the ingesting layer's own copy. 0.7.0 rejected an artifact whose ID another layer served with `ingest.collision`, and a version that a removed or retired row of another layer held with `ingest.immutable_violation`, which carried that row's content hash. Each caller is served the copy of the caller's serving layer, as [Resolution of copies in several layers](#resolution-of-copies-in-several-layers) describes. The first start of 0.8.0 admits copies once the key migration `layer-copies-1` has run, as [Rollback floor for per-layer keys](#rollback-floor-for-per-layer-keys) describes.

- `ingest.collision` no longer exists. An ID or a version that another layer holds, served, removed, or retired, neither refuses nor confirms an artifact, and the ingest answer reveals nothing about a layer the caller cannot see. A client or script that matches `ingest.collision` in the `rejected` list of a reingest response, or in a `podium layer reingest` line, no longer finds it.
- Version immutability applies per layer. Two layers can hold one `(artifact_id, version)` with different bytes, and `ingest.immutable_violation` describes a row of the ingesting layer alone, with that row's `old_hash` and `removed`.
- A skill with no declared version receives `0.0.0-auto.<N>` with `N` derived from the ingesting layer's rows alone. 0.7.0 derived it from the highest `N` any layer had assigned, so after the upgrade a layer's next new skill can receive a lower `N` than 0.7.0 would have given it. The duplicate-content check reads only the ingesting layer's rows.
- `artifact.deprecated` fires when a new version is deprecated and the ingesting layer held an earlier version of the ID that was not deprecated. 0.7.0 decided it against the versions of every layer.
- A layer whose source holds an artifact that 0.7.0 rejected stores it at its next ingest, which reports it as accepted. Rename or remove the artifact in the source when the layer is not meant to hold a copy.
- `podium sync` against a local catalog keeps the copy of the highest-precedence layer that holds an ID, records that layer in the lock file, names each overridden copy on standard error with an `overridden:` line, and exits 0 on its account. 0.7.0 dropped the higher-precedence copy with an `ingest.collision` line and exited 1, so a target whose lock records the lower layer's copy receives the higher layer's copy at its next run. The same applies to `podium sync --dry-run`, `podium sync override`, `--config` targets, and marketplace renders.
- `podium lint` no longer fails on two layers that hold one ID. It reports the warning `lint.shadowed_artifact` for each overridden copy, so a CI check run with `--fail-on warning` fails on it. It also runs the catalog advisories over each overridden copy, so an overridden copy with a thin description draws its own `lint.thin_description` warning.

### `DOMAIN.md` files that do not parse

From 0.8.0, the registry treats a `DOMAIN.md` whose frontmatter does not parse as one that sets `unlisted: true`. 0.7.0 ignored such a file, so a folder whose `DOMAIN.md` set `unlisted: "true"` in quotes, or carried a YAML error in another field, was listed in `load_domain` and `search_domains`.

- `unlisted` now parses only as a plain `true` or `false`. A value of `yes`, `no`, `on`, or an empty `unlisted:` key no longer parses, and the folder is hidden. `podium-mcp` applies the same rule to the workspace overlay and logs a warning for each such file.
- A `DOMAIN.md` with no frontmatter block does not parse either, so a folder that held a `DOMAIN.md` with prose only is hidden from enumeration after the upgrade. Add a frontmatter block, such as one that sets `description`, to list it again.
- Each reingest reports such a file as the warning `lint.domain_unparseable`, and `podium lint` reports it. Before the upgrade, run `podium lint --registry <path>` from a 0.8.0 `podium` binary on each filesystem layer and on a checkout of each `git` layer to find the files. A 0.7.0 `podium lint` does not report them.
- Each reingest and `podium lint` also report a key that `DOMAIN.md` does not define, such as a misspelled `Unlisted`, as the warning `lint.domain_unknown_field`. Such a key sets nothing, so a folder whose only `unlisted` key is misspelled stays listed.

### Malformed `podium:` scopes

From 0.8.0, a token scope that begins with `podium:`, in any letter case, narrows the caller's view even when it does not have the form `podium:<action>:<resource>[@<version>]`, and such a scope grants nothing. 0.7.0 ignored a malformed scope, so a token whose only `podium:` scopes were malformed, such as `podium:Load:finance/*` or `podium:read`, reached every artifact its caller's layer visibility allowed.

- A client whose token carries only malformed `podium:` scopes reaches no artifact after the upgrade. Correct the scope values the identity provider issues: the action is `read`, `load`, or `write` in lower case, and a resource follows it.
- `podium:read:/*` no longer names the whole catalog, and a grant with an empty version pin, such as `podium:load:finance/*@`, no longer covers every version. Both are malformed and grant nothing. Write `podium:read:*` for the whole catalog, and write the pin or drop the `@`.
- The registry splits each element of an array `scope` or `scp` claim on white space, as it splits a string claim. A `podium:` scope inside an element such as `"openid podium:load:finance/*"` now narrows the caller; 0.7.0 ignored it.
- A scope whose version part begins with `layer:`, in any letter case, or contains a second `@`, such as `podium:read:finance/*@layer:team-finance` or `podium:load:finance/*@1.x@2`, is malformed and grants nothing. 0.7.0 read the text after the first `@` as a version pin that discovery ignored, so such a `read` grant listed its resource in every layer the caller could see. Scopes have no layer qualifier. Issue the grant without the qualifier, and confine the caller to a layer through the layer's visibility.

### Strict group mapping

0.8.0 adds `PODIUM_IDP_GROUP_MAPPING_STRICT`. When it is true, the group-mapping table drops a group claim value that has no entry instead of passing it through. The default is `false`, which keeps the 0.7.0 pass-through behavior.

- A registry whose IdP lets a user or an application choose a value that the group claim carries passes that value through and matches it against layer `groups:` filters. Set `PODIUM_IDP_GROUP_MAPPING_STRICT=true` on such a registry, and give the table an entry for each group name layer visibility uses, mapped from an identifier the IdP controls and a user cannot set, such as the group object ID.
- An entry that maps a name to itself, such as `engineering=engineering`, admits every token whose claim carries that name, including a value a user set, so strict mode gives that name no protection. Configure the IdP to emit group object IDs where it offers them, and replace self-mappings with entries from those IDs.
- The setting accepts `true`, `1`, `yes`, or `on` and `false`, `0`, `no`, or `off`, in any letter case. Any other value, and a true value with no `PODIUM_IDP_GROUP_MAPPING` table, fails startup with `config.invalid_idp_group_mapping`. `podium config show --server` prints the refusal as a warning.

### Users entry of a user-defined layer and the `users` default visibility

From 0.8.0, `PODIUM_DEFAULT_LAYER_VISIBILITY`, and the `registry.yaml` key `default_layer_visibility`, accept `public`, `organization`, or `private`, and any other non-empty value fails startup with `config.invalid`. 0.7.0 also accepted `users`, which stamped the registering admin's subject as the `users` entry of an admin-defined layer registered without a `visibility:` block, and read any other value as `private`. Before the upgrade, set the variable to one of the accepted values. `podium config show --server` prints the refusal as a warning, so the command finds a stale value before a restart does. A layer that 0.7.0 stamped keeps its `users` entry, and a tenant admin can change it with `podium layer update`.

From 0.8.0, the registry matches the implicit `users` entry of a user-defined layer against a caller's subject only. The entry holds the registrant's verified subject. 0.7.0 also matched it against the caller's email, so a caller whose email claim equaled the registrant's subject saw the registrant's layer in search, in `load_artifact`, on the layer list, and on the change-event stream.

- On a registry with an identity provider, the registrant keeps access to its own layers, because the registry stored its subject as the entry.
- A registry with no identity provider verifies no caller and stores the `owner` the registration request names, which can be an email address. Such a registry applies no layer visibility, so nothing changes while it runs without a provider. Once an identity provider is configured, a stored owner that is not the owner's subject under that provider, such as an email address where the provider issues opaque subjects, admits no caller, the owner included. Before or after enabling the provider, list the user-defined layers with `podium layer list` and compare each owner with the subject the provider issues for that user. For each layer whose owner differs, a tenant admin either re-registers the layer's ID as an admin-defined layer whose `users` names the owner, or unregisters it so that the owner registers it again while signed in.
- A `users` entry of an admin-defined layer still matches a caller's subject or verified email. Review each admin-defined layer's `users` entries when the identity provider lets an account choose its subject or set its email, because an entry that equals one account's subject and another account's email admits both.

### Skills whose `SKILL.md` is missing or does not parse

From 0.8.0, an artifact whose `ARTIFACT.md` declares `type: skill` and whose directory holds no `SKILL.md` is refused on its own under the unparseable-manifest rule, as an artifact whose `SKILL.md` does not parse already was. 0.7.0 failed the whole layer instead.

- Ingest stores the other artifacts of the layer and lists the skill in `rejected` with `ingest.invalid_artifact` and `details.constraint: "manifest_unparseable"`. The reason names `<id>/SKILL.md` and states that the file is missing. A script that watched for the layer's failed reingest reads `rejected` instead.
- `podium lint` lists the skill among its refused artifacts and exits 1. A filesystem-source `podium sync` drops it, names it on standard error, writes the other artifacts, and exits 1, and by default keeps the output an earlier run wrote for it, as for any artifact whose manifest does not parse.

Stored-row admission no longer serves a skill row from its `ARTIFACT.md` alone when the row's `SKILL.md` does not parse. 0.7.0 served such a row's sensitivity, deprecation flag, and replacement from the manifest. 0.8.0 serves the values the row stores, as it does for a row whose manifest does not parse. For such a row, the served type, sensitivity, deprecation flag, replacement, and `audit_redact` key set come from stored columns that no content hash or signature covers. A skill's fields resolve from both documents, so a row whose `SKILL.md` does not parse has no resolved value to serve from its bytes. Ingest refuses such a skill, so only a row that an earlier release stored is affected.

- To find an affected skill, reingest each layer. A skill whose `SKILL.md` does not parse is listed in `rejected` with a reason that names its `SKILL.md`, and the registry keeps serving the version it stored.
- To serve resolved values again, correct the `SKILL.md` and publish the skill at a new version.
- A consumer or `podium lint` rolled back to 0.7.0 needs no step.

### Frontmatter that does not decode as YAML data

From 0.8.0, ingest refuses an artifact whose `ARTIFACT.md` frontmatter parses for the fields Podium reads but does not decode as a whole into YAML data, under the unparseable-manifest rule. 0.7.0 decoded only the fields it reads and accepted such frontmatter. A materialization hook receives the whole frontmatter as the manifest, so a key that no field defines must decode too. Such frontmatter holds, for example, a mapping with a sequence or a mapping as a key, such as `x: {? [k]: v}`, a key given twice, two keys that decode to one key, such as `x: {0.0: a, -0.0: b}`, a null key in a mapping that decodes with string keys, such as at the top level, which the decode would drop, a merge of a value that is not a mapping, a tag the decoder cannot apply, such as `x: !!int abc`, an anchor whose value holds an alias to itself, such as `x: &a [*a]`, or aliases that expand beyond the decoder's limit.

- Ingest stores the other artifacts of the layer and lists the artifact in `rejected` with `ingest.invalid_artifact` and `details.constraint: "manifest_unparseable"`. The reason names `<id>/ARTIFACT.md` and the decode error. The registry keeps serving the version it stored.
- `podium lint` lists the artifact among its refused artifacts and exits 1. A filesystem-source `podium sync` drops it, names it on standard error, writes the other artifacts, and exits 1, and by default keeps the output an earlier run wrote for it. Before the upgrade, run `podium lint --registry <path>` from a 0.8.0 `podium` binary on each filesystem layer and on a checkout of each `git` layer, and correct the frontmatter it reports. A 0.7.0 `podium lint` accepts such frontmatter.
- The package digest of such an artifact is unchanged, so an author attestation that lists it still matches.
- With hooks configured, `podium-mcp` fails the load of a record whose frontmatter does not decode with `materialize.hook_failed` before any hook runs, and writes nothing. This covers a workspace overlay artifact and a version stored before the upgrade. For a skill, a hook now receives the resolved values of the fields that `SKILL.md` metadata can set, such as `sensitivity` and `tags`.
- A consumer or `podium lint` rolled back to 0.7.0 needs no step.

### Files of an unparseable package that cannot be read

From 0.8.0, ingest, `podium lint`, and a filesystem-source `podium sync` read every file of a package whose manifest does not parse, because the package digest of every package in a layer covers its files. 0.7.0 refused such a package without reading its other files. A file of such a package that cannot be read, such as a symbolic link that leaves a `local` layer's directory, a dangling symbolic link, or a file without read permission, now fails the ingest of the whole layer, as an unreadable file of a package whose manifest parses already did in 0.7.0. 0.7.0 refused the unparseable artifact alone and ingested the rest of the layer. A symbolic link that leaves the directory fails with `ingest.source_unreachable`.

- Before the upgrade, run `podium lint --registry <path>` from a 0.8.0 `podium` binary on each filesystem layer and on a checkout of each `git` layer, and fix or remove each package it refuses as `manifest_unparseable`, or remove the unreadable files from it. A 0.7.0 `podium lint` does not read the other files of such a package.
- A consumer or `podium lint` rolled back to 0.7.0 needs no step.

### `ARTIFACT.md` below a dot-prefixed directory of a package

From 0.8.0, a directory that carries an `ARTIFACT.md` below a dot-prefixed directory of a package, such as `.claude/ARTIFACT.md` or `.cache/tool/ARTIFACT.md`, belongs to the enclosing package, and its files are bundled resources. 0.7.0 left such a directory out of the enclosing package, and package discovery skipped it, so its files belonged to no artifact.

- The content hash of an affected package changes at its next ingest. A package that declares its version is refused with `ingest.immutable_violation` at the version 0.7.0 stored, so publish it at a new version. A skill that declares no version receives a new registry-assigned version.
- To keep such files out of the package, delete them before ingest. Podium reads no ignore file.

### Filesystem layer paths that are symbolic links

From 0.8.0, a filesystem-source `podium sync`, `podium lint`, and the podium-mcp workspace overlay resolve a layer or overlay path that is a symbolic link to a directory and walk the directory it names, for its artifacts and its `DOMAIN.md` files. 0.7.0 found no artifact and no domain under such a path, while registry ingest of the same path read it.

- A workspace whose overlay path is a symbolic link starts serving the overlay's artifacts and domains after the upgrade. Remove the link to keep the overlay empty.
- A rollback to 0.7.0 needs no step.

### Cached JWKS during an issuer outage

From 0.8.0, a registry under `oidc-jwt` stops trusting its cached JWKS once the set is older than `jwks_cache_ttl_seconds` plus `jwks_stale_grace_seconds` (default 300 seconds) and every refresh has failed. Requests that carry a token are then anonymous and see public visibility only, until a refresh succeeds. 0.7.0 kept verifying against the cached set for as long as the issuer stayed unreachable, so a key the IdP had withdrawn kept verifying tokens.

- With the defaults, authenticated callers become anonymous at most 10 minutes after the registry's last successful JWKS fetch while the IdP stays unreachable, and they are authenticated again on the first successful refresh. A deployment that needs a longer window sets `PODIUM_OAUTH_JWKS_STALE_GRACE_SECONDS` or `identity_provider.jwks_stale_grace_seconds`. A longer window also keeps a withdrawn key trusted for longer.
- The setting takes an integer number of seconds from 0 to 86400. Any other value, such as `60s`, refuses startup with `config.invalid`.
- The registry refreshes the JWKS in the background, so a request no longer waits for a refresh during an IdP outage. A request past the grace is anonymous at once. With a grace of 0, every token-bearing request is anonymous from each `jwks_cache_ttl_seconds` expiry until the refresh that the first such request starts completes; set a grace of at least a few seconds to avoid it.
- An IdP that replaces key material under an unchanged `kid` has its new tokens rejected with `auth.untrusted_token` until the cached set reaches the TTL and the following refresh completes. 0.7.0 refreshed on the first request after the TTL before it verified the token.
- After a failed JWKS fetch, the registry waits 2 to 4 seconds before it fetches again.

### Email matching requires `email_verified`

From 0.8.0, under `oidc-jwt` and `injected-session-token`, the registry records a token's `email` claim only when the token's `email_verified` claim is `true` (the JSON boolean or the string `"true"`). A `users:` entry and a SCIM `userName` that hold an email address match only that verified email. 0.7.0 matched the `email` claim whatever `email_verified` held, so a caller whose identity provider let them set an unverified address could claim another user's layer. `trusted-headers` is unchanged: the registry treats `X-Podium-User-Email` as verified.

- Before the upgrade, check whether the tokens your identity provider issues carry `email_verified: true`. A caller whose layer access depends on an email-address `users:` entry or SCIM `userName`, and whose token carries no `email_verified: true`, loses that access after the upgrade unless the registry sets `PODIUM_ACCEPT_UNVERIFIED_EMAIL`.
- Microsoft Entra ID access tokens carry no `email_verified` claim. Change such `users:` entries and SCIM `userName` values to subjects.
- A runtime that mints injected session tokens adds `email_verified: true` to a token whose `email` it has verified.
- `PODIUM_ACCEPT_UNVERIFIED_EMAIL=true`, or `identity_provider.accept_unverified_email: true`, restores the 0.7.0 matching. Set it only when the identity provider issues no unverified address.
- The audit record and the `GET /v1/ui/session` response carry the verified email only, so they carry no email for a token without `email_verified: true`, unless the registry sets `PODIUM_ACCEPT_UNVERIFIED_EMAIL`.

### Organization visibility on a single-tenant registry

0.8.0 adds `PODIUM_EXPECTED_ORGANIZATION` (`identity_provider.expected_organization`). A single-tenant registry admits through `organization: true` every caller its identity provider authenticates, whatever organization the caller's token or gateway header names, in 0.7.0 and in 0.8.0 alike. A registry whose identity provider also authenticates users of other organizations sets the variable to its own organization value, and callers of other organizations then see public layers only.

- The setting is unset by default, so the upgrade changes no visibility.
- Before setting it, confirm that the tokens or gateway identities of operators, administrators, and service accounts carry the expected organization value. A caller without it is anonymous and loses its admin and instance-operator roles.
- A multi-tenant registry with the setting refuses to start with `config.invalid`.

### Identity provider values the registry does not recognize

From 0.8.0, the registry starts only with a `PODIUM_IDENTITY_PROVIDER` or `identity_provider.type` of `oidc-jwt`, `trusted-headers`, `injected-session-token`, `external`, or `none`, or with the value unset. Any other value, such as a free-form label like `oidc` or a mistyped `oidc-jwy`, refuses startup with `config.identity_provider_unverified`, and the message names the value. 0.7.0 started with such a value, verified no caller, showed every layer to every caller, and skipped the loopback-bind refusal.

- Before the upgrade, check the value each registry sets. A registry that set a free-form label because a reverse proxy or gateway in front of it authenticates callers sets `PODIUM_IDENTITY_PROVIDER=external` instead. `external` behaves as the free-form label did in 0.7.0, apart from the bind rule below. [External authentication](../identity/#external-authentication) describes it.
- A registry with `external` refuses a non-loopback bind with `config.public_bind_refused` unless `PODIUM_ALLOW_PUBLIC_BIND=true` or `--allow-public-bind` is set. A registry behind a proxy that binds `0.0.0.0` sets the variable.
- A registry that set a mistyped provider name served with visibility unenforced. Correct the name; the registry then applies layer visibility, so a caller that saw every layer under 0.7.0 sees only the layers its identity admits.
- A multi-tenant registry with an unrecognized value now fails with `config.identity_provider_unverified` rather than `config.multitenant_no_verifier`.

### Start without the identity provider a registry ran with

From 0.8.0, each start under `oidc-jwt`, `trusted-headers`, or `injected-session-token` records in the metadata store that the registry runs with verified identity. A later start with no identity provider, with `PODIUM_IDENTITY_PROVIDER=external`, or in public mode exits with `config.identity_provider_removed` while the store holds the record. 0.7.0 started such a registry and showed every layer to every caller.

- The first 0.8.0 start under a verified provider writes the record. A registry that has never started under one, such as a standalone registry or a `--layer-path` bootstrap without a provider, or the Docker Compose evaluation stack, holds no record and starts as before.
- A deployment that intentionally drops its identity provider sets `PODIUM_ALLOW_IDENTITY_PROVIDER_REMOVAL=true`, or passes `--allow-identity-provider-removal` to `podium serve`, for one start. That start deletes the record and logs a warning that names the removal. Remove the setting after that start, because while it stays set every later start without a verifier proceeds without the refusal. A Helm install sets the variable through `extraEnv`, and a later start on which the entry has no effect logs a warning to remove it.
- The refused start writes nothing to the metadata store, so during a rolling update the pods that still run with the identity provider keep serving with their layer visibility unchanged.
- `podium admin migrate-to-standard` copies the record from its source to its target.
- A start that exits with the code after an upgrade, where no removal was intended, has lost an identity-provider setting. Restore it, as [Removing an identity provider](../identity/#removing-an-identity-provider) describes.

### Package digest of stored versions

From 0.8.0, the registry stores the package digest of each version it ingests and serves it in the `package_digest` member of a `load_artifact` response. The digest covers the path and SHA-256 digest of every file of the package and the `type`, `sensitivity`, `deprecated`, and `replaced_by` values its documents declare. `podium artifact show` prints it on standard error as `package_digest: <digest>` in its default output and carries it in its `--json` object. A batch item does not carry it, and no consumer check reads it. 0.7.0 stored and served no such value.

- The first 0.8.0 start whose listener binds computes the digest of every stored version, soft-deleted versions included, from the stored `ARTIFACT.md`, `SKILL.md`, and resource content hashes, and records completion in the metadata store, so later starts skip the computation. It reads no object from object storage. The start logs one summary line that begins with `package digest fill:`.
- The computed digest reflects the files that the earlier release stored for the version. For a package that the changes in this release to dot-prefixed directories inside a package and to symbolic-link layer paths affect, it can differ from the digest of the current tree, which `podium attest` computes. Ingesting such a package at a new version stores the digest of the current tree.
- A stored skill whose `SKILL.md` does not parse receives the digest of an unresolved package, which matches the stored values the registry serves for it, as [Skills whose `SKILL.md` is missing or does not parse](#skills-whose-skillmd-is-missing-or-does-not-parse) describes.
- A version whose stored files do not form a package, such as one with two resources under one path, receives no digest, and the start logs its ID. Ingest stores no such version.
- A version that has no digest, such as one the fill could not compute, carries no `package_digest` member. A 0.8.0 ingest that finds the version unchanged stores its digest, so `podium layer reingest <id>` on the layer fills it.
- When the write of one version's digest fails, the start logs it and continues, and the next start computes the digests again. A version whose content hash another replica rewrites during the computation is read again and computed from its current bytes. When its hash changes a second time, the next start computes the digests again.
- `podium admin migrate-to-standard` copies each version's digest and removes the target's completion record, so the target's next start computes the digest of each version that the source stored without one.

### Sigstore keyless signatures as Sigstore bundles

From 0.8.0, `podium sign --provider sigstore-keyless` prints a Sigstore bundle of version 0.3, and `podium verify --provider sigstore-keyless` verifies the bundle with `sigstore-go`. 0.7.0 printed a keyless envelope with `cert`, `signature`, `tlog`, and `timestamp` members. 0.8.0 refuses such an envelope with `materialize.signature_invalid`, and the message states that a keyless envelope from 0.7.0 or earlier is not accepted. 0.8.0 converts no envelope.

- The registry stores no keyless signature. It signs at ingest under its registry-managed key, `podium admin sign-stored-rows` re-signs stored rows under that key, and every delivery signature is registry-managed, so stored rows, delivery signatures, `podium-mcp`, server-source `podium sync`, and the language SDKs need no step.
- Sign again, with `podium sign --provider sigstore-keyless` under 0.8.0, each content hash whose 0.7.0 keyless envelope is kept outside Podium, and replace the envelope with the bundle.
- `podium verify` reads `PODIUM_SIGSTORE_TRUSTED_ROOT_FILE` with `sigstore-go`. When the file lists a certificate transparency log, the certificate must carry a signed certificate timestamp, which certificates from the public-good and staging Fulcio instances carry. A file whose `tlogs` entry has no `validFor.start`, or whose `tlogs` or `ctlogs` entry carries a key type the library does not read, no longer loads. The `trusted_root.json` that the Sigstore TUF repository publishes loads.
- The certificate checks are narrower. The subject alternative name holds exactly one email address or URI, which `PODIUM_SIGSTORE_CERT_IDENTITY` lists; the issuer comes from the Issuer (V2) extension alone; and the key is an ECDSA P-256 key. The certificates Fulcio issues to `podium sign` meet these rules.
- A rollback to 0.7.0 needs a step for each bundle that 0.8.0 printed and 0.7.0 must verify: 0.7.0 refuses the bundle, so sign the content hash again under 0.7.0.

### Domain embeddings per layer

From 0.8.0, the vector index holds one `DOMAIN.md` embedding per layer and path, and `search_domains` ranks a domain only by the embeddings of the layers the caller can see. 0.7.0 held one embedding per path, written by the layer that ingested last, so a `DOMAIN.md` in a layer the caller could not see could rank a domain the caller could see.

- 0.8.0 does not read the domain embeddings that 0.7.0 wrote. Until each layer is ingested again or a full re-embed runs, `search_domains` ranks domains by their text alone. Run `podium admin reembed` with no flags in each tenant after the upgrade to rebuild the domain embeddings. On pgvector and sqlite-vec the key migration `vector-keys-1` deletes the domain embeddings that 0.7.0 wrote. On Pinecone, Weaviate Cloud, and Qdrant Cloud they stay in the vector index and are not read.

### Vector search restricted to visible layers

From 0.8.0, every vector records the layer of the artifact or `DOMAIN.md` it embeds, and the vector backend restricts each search to the layers the caller can see before it selects the nearest vectors. 0.7.0 fetched the nearest vectors of the whole tenant and removed the hidden ones afterwards, so vectors of a layer the caller could not see could push the caller's own matches out of `search_artifacts` and `search_domains` results.

- Every vector is keyed by its tenant, its layer, its artifact ID, and its version. pgvector and sqlite-vec hold the layer in the key of `vec_artifacts` and `vec_index`, and the outbox table `vector_pending` gains a `layer` column. Pinecone keys a vector by `<tenant>/<layer>/<artifact>@<version>`. Weaviate Cloud and Qdrant Cloud key an object or a point by a UUID derived from that string with SHA-256, in place of the FNV-64 derivation of `<tenant>/<artifact>@<version>` that 0.7.0 used. Each backend also stores the layer in the metadata, property, or payload that a search filters on. [Vector keys](../services/vector-backends#vector-keys) lists the keys.
- The key migration `vector-keys-1` moves the vectors 0.7.0 wrote, as [Rollback floor for per-layer keys](#rollback-floor-for-per-layer-keys) describes. On pgvector and sqlite-vec it runs before the registry serves: it gives each vector the layer of the stored version that holds its artifact ID and version, deletes a vector that no stored version holds, keeps a per-layer `DOMAIN.md` vector whose record exists, and deletes the other `DOMAIN.md` vectors, among them every `DOMAIN.md` vector 0.7.0 wrote.
- `vector-keys-1` writes, before the registry serves and whatever the vector backend, a re-key work list in the metadata store with one entry per stored version and its content hash. After the registry serves, while Pinecone, Weaviate Cloud, or Qdrant Cloud is configured, each pass of the vector outbox drain first takes up to `PODIUM_VECTOR_OUTBOX_BATCH` entries. For each entry it checks that the version still exists with that content hash, keeps a vector that the per-layer ID already holds, or otherwise reads the vector under the 0.7.0 ID and writes it under the per-layer ID, and then deletes the 0.7.0 ID before the transaction that removes the entry. A version that no longer exists has its 0.7.0 vector deleted and gets no new one. A version whose 0.7.0 vector is missing and whose per-layer ID holds none is queued for an embedding. Each pass continues after the entries the previous pass took, and each entry runs under `PODIUM_VECTOR_REKEY_TIMEOUT_SECONDS`. An entry whose step fails stays for a later pass, and the log names it on a line that starts with `vector re-key:`. While an entry is pending, vector search can leave its version out; no search reads a vector of a layer the caller cannot see.
- Every write of a version's vector under its per-layer ID, by the outbox drain or by `podium admin reembed`, marks the version's work-list entry before the write, and after the write deletes the entry and, on Pinecone, Weaviate Cloud, and Qdrant Cloud, the 0.7.0 vector. The transaction that removes an entry queues the version for an embedding when a write marked or removed the entry, or when the version was stored again with other content, and an outbox row queued again while a drain attempt runs stays queued after that attempt completes, so the pass never leaves the 0.7.0 vector in place of a newer one. On pgvector and sqlite-vec the entries wait for a later switch to one of those backends.
- The work list holds no `DOMAIN.md` entry. Run `podium admin reembed` with no flags in each tenant after the upgrade, as [Domain embeddings per layer](#domain-embeddings-per-layer) states, to write the per-layer `DOMAIN.md` embeddings.
- `podium admin reembed --only-missing` treats a vector without a layer, or one under another layer, as missing and writes it again.
- At startup the registry creates a missing Weaviate Cloud collection, and adds a missing `tenantId` or `layer` property to an existing one, with `field` tokenization, which matches a filter on the whole value. A collection that 0.7.0 created through auto-schema holds `tenantId` with `word` tokenization, and Weaviate cannot change the tokenization of an existing property. The startup log names each such property. Re-create the collection, either by deleting it and letting the registry create it at the next start or by creating it with the properties that [Weaviate Cloud](../services/vector-backends#weaviate-cloud) lists, and then run `podium admin reembed` with no flags in every tenant. Until then a filter on a layer whose identifier shares a word with another layer's identifier also reads that layer's vectors, which the registry still removes from the results.
- On Qdrant Cloud the registry creates the keyword payload indexes on `tenant_id` and `layer` at startup.
- An ingest does not rewrite the vector of an unchanged version. An outbox row that 0.7.0 queued takes the layer of its stored version through `layer-keys-1`.

### Layer purge deletes the layer's vectors

From 0.8.0, the store retention sweep deletes an unregistered layer's search vectors, those of its artifacts and of its `DOMAIN.md` files, and the layer's rows of the vector outbox, when it purges the layer at the end of the recovery window. 0.7.0 purged the layer's records and left its vectors in the vector backend.

- The sweep purges each expired layer on its own: it deletes the layer's vectors, and purges the layer only after the vector backend confirms the deletion. A layer whose deletion fails stays unregistered and is retried at the next run, and the other layers purge in the same run. Each deferral writes a log line that starts with `store retention: purge of layer`, increments `podium_layer_purge_deferred_total`, and records a `layer.purge_deferred` audit event in the tenant's audit stream that names the tenant, the layer, and the reason. The reason and the log line carry the backend's error with URL credentials, query strings, connection-string passwords, and configured secret values removed. Alert on the counter: a layer that `podium admin erase` unregistered is not erased while its purge is deferred.
- The purge of deprecated versions at the end of their retention window deletes each version's vector before it removes the version, as the purge of removed versions does, and defers the tenant's deprecated versions when the vector backend does not confirm a deletion, with a log line that starts with `store retention: purge of the deprecated versions` and a `layer.purge_deferred` event whose `purge` field is `deprecated_versions`. 0.7.0 left those vectors in the vector backend.
- When the configured vector backend did not open at startup, the sweep defers every expired layer until a start that opens it.
- The purge of a layer deletes every version, `DOMAIN.md` record, and dependency edge the layer contributed, soft-deleted or not. A version or a `DOMAIN.md` record soft-deleted while its layer stays registered, by a removal from the source, a registration over the layer's ID, or the pass over rows an earlier release left served, keeps its vector or its domain embedding until the sweep purges it at the end of its window; no search reads that vector in the meantime. The sweep deletes those vectors before it purges the versions, tenant by tenant. A version or a `DOMAIN.md` record that an ingest stores again while the sweep runs keeps its row, and the sweep writes its vector or domain embedding again after the purge, also when the tenant's purge is deferred, fails, or is stopped by a shutdown. From the deletion to that write the version is served without a vector, and vector search does not rank it; on Pinecone, Weaviate Cloud, and Qdrant Cloud that interval can last as long as the tenant's deletions. When that write fails, the sweep logs a line that starts with `store retention: write the vector of`, and the version is served without a vector until `podium admin reembed` writes it. When the vector backend does not confirm a deletion in a tenant, or did not open, the sweep purges none of that tenant's versions, retries them at the next run, and reports the deferral as it reports a deferred layer purge: it increments `podium_layer_purge_deferred_total` and records a `layer.purge_deferred` event in the tenant's audit stream whose `purge` field is `removed_versions`, with a log line that starts with `store retention: purge of the removed versions of tenant`. The other tenants purge in the same run.
- A registration under a new ID or an unregistered one writes the layer row only while the store does not hold it live, and then deletes every vector the vector backend holds for the layer ID, before the layer's first ingest, so a layer registered again starts with no vector of an earlier registration. A restore that commits first keeps the layer's vectors, and the registration then writes over the restored row. When the backend does not confirm the deletion, the registration proceeds, the deferral is counted in `podium_layer_purge_deferred_total` and recorded as a `layer.purge_deferred` event whose `purge` field is `registration`, and the earlier registration's soft-deleted rows lose their vectors at their own purge. No search reads those vectors in the meantime: search reads only the vectors of served versions, and a `DOMAIN.md` the new registration stores again at the same path has its embedding marked as pending deletion, as the next item describes.
- On Pinecone, Weaviate Cloud, and Qdrant Cloud an ingest embeds no `DOMAIN.md`. Before it stores a `DOMAIN.md` that the layer did not serve or whose source changed, including one an earlier registration of the layer's ID left, it marks the layer's embedding for the path as pending deletion; it then deletes the embedding and clears the mark. `search_domains` reads no embedding marked as pending deletion. When the backend is down, the mark stays, the ingest reports the path among its embedding failures, and each later ingest of the layer and each store retention sweep retries the deletion until it succeeds. The path ranks by text alone for that layer until `podium admin reembed` writes the embedding again, which also clears a mark.
- On SQLite the vector outbox reads its due rows through a new index, `idx_vector_pending_due`, which the start creates, and the start drops the index `idx_vector_pending_next_retry`, which no query reads.
- On Pinecone the registry writes vector IDs that carry the tenant and the layer as a prefix, so the sweep lists a layer's IDs and deletes them by ID, which a serverless index accepts. A pod-based index that does not list by prefix is purged with a delete by metadata filter. A vector that 0.7.0 wrote keeps its `<artifact>@<version>` ID until the re-key pass that the previous section describes moves it, or until a write of its version under the per-layer ID deletes it. A re-embed whose embedding fails therefore leaves the vector that 0.7.0 wrote in place.
- On Weaviate Cloud the sweep deletes by layer only from a collection whose `layer` property has `field` tokenization. A collection that 0.7.0 created has no `layer` property, and the registry adds it with `field` tokenization at startup, so such a collection purges. On a collection whose `layer` property has another tokenization, every layer purge is deferred until you re-create the collection as [Vector search restricted to visible layers](#vector-search-restricted-to-visible-layers) describes.
- On Pinecone, Weaviate Cloud, and Qdrant Cloud the purge of a layer also deletes the 0.7.0 vector of each of the layer's pending re-key entries, and the purge of a removed version deletes the 0.7.0 vector of that version's entry. Each purge removes the entries of the rows it removes, on every backend. No purge deletes a vector by tenant, artifact ID, and version alone, so the vector of another layer's copy of a version stays. On pgvector and sqlite-vec the key migration already deleted the vectors no stored version holds.
- The outbox drain writes a row with the layer of its artifact, and drops, without writing, a row whose layer has no record, purged or never registered, and a row whose version is no longer served, such as a version a registration over the layer's ID soft-deleted. A row whose layer is unregistered stays queued until the layer is restored, when the drain writes its vector, or purged, when the purge deletes the row. While it waits, it is left out of `podium_vector_outbox_depth` and of the depth and age that raise `vector.outbox_lagging`. The `vector_pending` table gains a `held` column through the additive schema migration.
- `podium layer restore` and `podium layer list --deleted` stop at the recovery window. A restore of a layer unregistered more than `PODIUM_LAYER_RECOVERY_DAYS` days ago fails with `registry.not_found`, because the sweep can already have deleted its vectors.

### `${NAME}` references in `registry.yaml` (backward-incompatible)

From 0.8.0, a `${NAME}` reference in `registry.yaml` whose variable is unset, empty, or white space alone refuses startup with `config.invalid`, naming the file, the line, and the variable, in every key of the file. 0.7.0 substituted the empty string, so `identity_provider.type: "${IDP_TYPE}"` with `IDP_TYPE` unset started the registry with no identity provider, and a reference written as optional, such as `endpoint: ${PODIUM_S3_ENDPOINT}`, now refuses the start when the variable is unset.

- Write a reference whose variable may be unset with a default: `${NAME:-default}` substitutes `default`, and `${NAME:-}` substitutes nothing, which leaves the key empty as 0.7.0 did.
- A default cannot hold `${` or `}`, so a nested reference such as `${A:-${B}}` refuses the start. 0.7.0 kept such text partly as written.
- `${NAME-default}`, `${NAME:=default}`, `${ NAME }`, `${}`, a `${` with no `}`, and a `}` outside a reference in a value that holds one, such as `${NAME:-a}b}`, refuse the start with `config.invalid` naming the line.
- Write `$${` for a literal `${`: `$${NAME}` reads as `${NAME}`. A `$${NAME}` already in the file changes meaning without a refusal: 0.7.0 read it as `$` followed by the value of `NAME`, and 0.8.0 reads it as the literal text `${NAME}`. Search the file for `$${` and rewrite each one that should keep the 0.7.0 reading as `${D:-$}${NAME}`, where `D` is a variable left unset.
- Before the upgrade, list every `${` in each replica's `registry.yaml`. Set each referenced variable in the replica's environment, or rewrite the reference with a default, and escape each literal `${` as `$${`.

### Environment values over `registry.yaml`

From 0.8.0, an environment variable that holds a value wins over its `registry.yaml` key whatever the value. 0.7.0 let the file key replace a variable whose value left the setting at its zero value. It also applied the file's `vector_backend.type` and `embedding_provider.type` over `PODIUM_VECTOR_BACKEND` and `PODIUM_EMBEDDING_PROVIDER` set to the empty string, although without a file key the empty value already selected no backend and no provider.

- `PODIUM_EMBEDDING_PROVIDER=` (the empty string) now disables embeddings even when `registry.yaml` names an `embedding_provider.type`. Under 0.7.0 the file's provider was used, so manifest and query text reached that provider although the variable disabled it. `PODIUM_VECTOR_BACKEND=` likewise selects no vector backend over `vector_backend.type`. A value of white space alone counts as the empty string for both.
- A variable set to `0` now wins over the file, as `PODIUM_OAUTH_JWKS_CACHE_TTL_SECONDS=0` (the 300-second default) does over `jwks_cache_ttl_seconds: 600`, and `PODIUM_READONLY_PROBE_INTERVAL=0` (the 5-second default) over `read_only.probe_interval_seconds: 10`.
- Every integer and duration variable now refuses a value that does not parse or lies outside its range, with `config.invalid` naming the variable. 0.7.0 read such a value as unset, as 0, or as the default, without a warning. This covers, among others, `PODIUM_MAX_USER_LAYERS` and the `PODIUM_QUOTA_*` variables, whose negative values 0.7.0 treated as 0, `PODIUM_AUDIT_ANCHOR_INTERVAL_SECONDS`, the audit and store retention settings, the vector outbox settings, `PODIUM_NOTIFICATION_SMTP_PORT`, and `PODIUM_WEBHOOK_RETRY_BACKOFF`. The `PODIUM_LINT_*` thresholds still keep their default with a warning.
- `PODIUM_VECTOR_SEARCH_MAX_ROWS` set to `0` now refuses the start. 0.7.0 used the default.
- A security setting set to white space alone, such as `PODIUM_IDENTITY_PROVIDER`, `PODIUM_METRICS_TOKEN`, `PODIUM_OPERATOR_TOKEN`, or `PODIUM_TRUSTED_PROXY_SECRET`, refuses startup with `config.invalid` naming the variable. [Precedence](../../reference/configuration#precedence) lists the security settings.
- `PODIUM_CONFIG_FILE`, `PODIUM_AUDIT_LOG_PATH`, and `PODIUM_AUDIT_HEADERS_FILE` set to white space alone also refuse the start, and so do `PODIUM_OPENAI_BASE_URL`, `PODIUM_PINECONE_CONTROL_PLANE`, `PODIUM_PINECONE_HOST`, and `PODIUM_S3_ENDPOINT`, whose unset default is a public service: OpenAI, the Pinecone control plane, or AWS S3, and `PODIUM_OLLAMA_URL`, whose unset default is whatever listens on `localhost:11434`. Such a blank value would send the credential and the content to that service rather than to the gateway or private endpoint the operator meant.
- Any other variable set to white space alone now counts as unset, with or without a file key, apart from `PODIUM_VECTOR_BACKEND` and `PODIUM_EMBEDDING_PROVIDER`. Under 0.7.0 white space was kept as the value for most settings, so `PODIUM_BIND=" "` was used as the listen address and the start failed to bind, and `PODIUM_PUBLIC_MODE=" "` read as `false`. From 0.8.0 `PODIUM_PUBLIC_MODE=" "` and `PODIUM_ACCEPT_UNVERIFIED_EMAIL=" "`, both security settings, refuse the start.
- Before the upgrade, check the environment of each replica for `PODIUM_VECTOR_BACKEND` and `PODIUM_EMBEDDING_PROVIDER` set to the empty string, for variables set to `0` or to white space alongside a `registry.yaml` value, for security settings set to white space, and for integer and duration variables set to a value that does not parse or is negative. Check each `registry.yaml` for `${` references as [`${NAME}` references in `registry.yaml`](#name-references-in-registryyaml-backward-incompatible) describes. Unset a variable whose file value should apply. `podium config show --server` names the source of each value and prints a warning for each refusal this section describes. It does not report every startup refusal, such as an unrecognized `PODIUM_IDENTITY_PROVIDER` or a `PODIUM_METRICS_TOKEN` shorter than 32 characters.

### Sources in `podium config show --server`

From 0.8.0, the source column of `podium config show --server` names the file key of a value that `registry.yaml` sets, as in `registry.yaml:store.type`, and reads `default` for every value that neither the environment nor the file sets. 0.7.0 printed `default` for some values the file set, among them `bind`, `store.type`, `object_store.type`, and `layers.default_visibility`. It printed `registry.yaml` for some values the file did not set, and an empty source for an unset setting that only the environment sets, such as `operator_token`. A setting whose zero or empty value selects a default now shows the value in effect, such as 300 for `identity_provider.jwks_cache_ttl_seconds` and 3 for `layers.max_user_layers`, where 0.7.0 showed 0.

- Change a script that matches the source `registry.yaml` exactly to match the prefix `registry.yaml:`.
- The registry reads its configuration as before. Only the printed source and the printed value of those settings change.

### Outbound webhook receivers in the metadata store

From 0.8.0, the registry keeps outbound webhook receivers, their pending deliveries, and their debounce windows in its metadata store, so every replica lists and delivers to the same receivers and a restart keeps them. 0.7.0 kept receivers in each process's memory, or in the file `PODIUM_WEBHOOK_STORE_PATH` named. 0.8.0 does not read that variable or the file, and a start where the variable is set logs a warning that the file's receivers are not registered.

Register each receiver of a 0.7.0 file again after the upgrade. The file holds each receiver's URL, secret, event filter, disabled flag, and debounce window (in nanoseconds), so the receivers keep their secrets and the receiver endpoints need no change. With `jq`, an admin token in `$TOKEN`, and the registry URL in `$PODIUM_REGISTRY`, this loop registers each receiver of the file at `$FILE` that belongs to the tenant whose ID is in `$TENANT`. On a single-tenant registry, `jq -r '[.[].TenantID | select(. != "" and . != "default")] | unique[]' "$FILE"` prints that tenant's ID. On a multi-tenant registry, `podium admin tenant list --json | jq -r '.tenants[] | select(.active) | .id'`, run as an identity that holds the instance-operator role ([Tenants and admins](../identity/tenants)), prints the IDs of the active tenants, and the loop runs once per tenant with that tenant's admin token. The filter skips each other row: a release before 0.5.0 wrote each receiver under `default`, which matches no tenant ID, and 0.7.0 neither listed nor delivered to such a row, as [Layers and webhooks registered before 0.5.0](#layers-and-webhooks-registered-before-050) describes.

```bash
jq -c --arg tenant "${TENANT:?set TENANT to the tenant ID}" '.[] | select(.TenantID == $tenant) | {url: .URL, secret: .Secret, event_filter: .EventFilter, disabled: .Disabled}
  + (if (.Debounce // 0) > 0 then {debounce: "\(.Debounce / 1000000000)s"} else {} end)' "$FILE" |
while read -r receiver; do
  curl -fsS -X POST "$PODIUM_REGISTRY/v1/webhooks" \
    -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
    -d "$receiver"
done
```

The registered receivers get new IDs and start with no failure count. Unset `PODIUM_WEBHOOK_STORE_PATH` once the receivers are registered. A deployment that kept receivers in memory registers them again from its own records, as it did after each 0.7.0 restart.

Delivery changes with the move:

- Every delivery request carries `X-Podium-Delivery-Id`, and every attempt of one delivery repeats it. Delivery is at least once, so a receiver that must act once per delivery deduplicates on that header.
- A crash no longer loses a stored delivery or an open debounce window. Another replica, or the next start, delivers it.
- A stopping registry no longer sends its open debounce windows early. A window closes at its time, on whichever replica is running then.
- `layer.history_rewritten` is sent when the cycle that detected the force-push records its new reference, beside `layer.ingested`, rather than at the detection. A cycle that a later cycle supersedes sends no `layer.ingested`.
- The debounce key of `artifact.published` and `artifact.deprecated` includes the layer, so a batch keeps the events of two layers' copies of one ID apart.
- `PODIUM_WEBHOOK_ATTEMPT_TIMEOUT` (30 seconds) bounds each attempt and `PODIUM_WEBHOOK_POLL_INTERVAL` (1 second) sets how often each replica looks for due work. A value that is not a duration above zero refuses startup with `config.invalid`.

After a rollback to 0.7.0, receivers are read from the 0.7.0 file again, or held in memory, and the receivers, deliveries, and windows that 0.8.0 stored are dropped with the restore.

### Builds and plugins

- Building from source requires Go 1.27.4 or later, because the release's `go.mod` names 1.27.4. The module depends on `sigstore-go`, which requires Go 1.27, and 1.27.4 fixes standard-library vulnerabilities of earlier 1.27 releases. Upgrade the Go toolchain of each host and CI job that builds Podium from source, including a source build that imports custom plugins. Release binaries and the container image are unaffected.
- A custom `RegistrySearchProvider` plugin implements the changed vector SPI and is rebuilt against 0.8.0. `Put`, `PutModel`, and `PutText` take the layer after the tenant, `Query`, `QueryModel`, and `QueryText` take a `vector.Filter` that the backend applies before it selects the nearest rows, and each `Match` reports its row's layer. The zero `vector.Filter` matches no row. `Delete` and `StoredVector` address a row by its layer, and the new `DeleteLayer` method removes every row of a layer. A backend whose rows or vector IDs an earlier release wrote without the layer takes part in `vector-keys-1` by implementing `KeyMigrator`, for a collocated backend, or `OldIDs`, for a managed backend. [Building an SPI plugin](../services/extending#building-an-spi-plugin) describes the build.
- A custom Git provider plugin receives the delivery signature from `X-Hub-Signature-256` alone, as [Layer write and webhook refusals](#layer-write-and-webhook-refusals) describes.

## 0.7.0

### Rollback floor for the layer credential columns

From 0.7.0, the SQLite and Postgres metadata stores write a `git` layer's URL credential apart from the rest of its remote. The lowest version that runs against a database 0.7.0 has written to is 0.6.0, both for a rollback and for mixed-version replicas.

#### How 0.7.0 stores the credential

- For a `repo` that is a URL with a scheme and userinfo, and that a layer read does not report as `[redacted]`, `layer_configs.repo_userinfo` receives the userinfo and `layer_configs.repo` receives the rest of the URL.
- Every other `repo` is held whole in `repo`. This covers an scp-like remote, a filesystem path, and a value reported as `[redacted]`.
- `repo_userinfo` holds the credential unencrypted. A SQL export of `layer_configs` needs both columns to reproduce a layer's remote, and it carries a secret when it includes `repo_userinfo`.

Before it serves, each 0.7.0 start whose listener binds rewrites every row that holds such a URL whole in `repo` into that form, a soft-deleted layer's row included. It logs how many rows it rewrote.

- The same start sets to NULL a `repo_userinfo` that sits beside a `repo` held whole, such as an scp-like remote or a path, because the registry ignores that column when it reads such a row. The logged count includes those rows.
- The start changes no other column, and the layer is reported and cloned as before.
- A row that another process writes while the start runs is left as that process wrote it.
- The rewrite moves the credential between two columns of one row. It does not remove the credential from a backup, a replica, or storage the database has not yet reused.

The rewrite changes the stored form of a value that 0.6.0 already reads in both forms. It records no completion and needs no `sign-stored-rows` run. [Releases that migrate stored values](upgrading#releases-that-migrate-stored-values) does not apply: the canary phase runs as usual, and the store needs no backup restore to roll back.

#### Mixed 0.6.0 and 0.7.0 replicas

Replicas on 0.6.0 and on 0.7.0 that share a Postgres store read and clone identically. A 0.6.0 replica writes the whole URL to `repo` on every layer write it makes, so a row can change form in either direction during the roll. A row that a 0.6.0 replica writes after the last 0.7.0 replica started holds the whole URL until its next 0.7.0 write or the next 0.7.0 start. Restart a 0.7.0 replica after the last 0.6.0 replica has stopped to rewrite those rows at once.

A request that a 0.6.0 replica serves during the roll is answered as 0.6.0 answers it:

- 0.6.0 accepts a `repo` that carries the credential in its URL, which 0.7.0 refuses.
- 0.6.0 ignores the `repo_username`, `repo_token`, and `clear_repo_credential` members. A registration that carries those members therefore stores the remote with no credential. An update that carries them reports success and leaves the stored credential as it was.
- A registration that sends back the remote `podium layer list` reports for a layer that holds a credential is refused with `details.constraint: "redacted_repo"`.

Make every request that sets, rotates, or removes a credential, or that re-registers a layer holding one, after the last 0.6.0 replica has stopped. Repeat at that point any such request made during the roll.

#### Declared layers

0.6.0 and earlier ignore the `source.git.username` and `source.git.token` keys of a declared layer. 0.7.0 reads a credential either in the userinfo of `source.git.repo` or in the two keys.

- Keep a declared private layer's credential in `source.git.repo` through the rollout, and for as long as a 0.6.0 process may start on the configuration. Then move it to the two keys.
- A 0.6.0 process that starts on a configuration that uses the keys, on a rollback or as a replica that restarts during the roll, writes the declared layer with no credential. Its private remote then fails with `ingest.source_unreachable` on every replica that shares the store until a 0.7.0 process starts.
- Before rolling back to 0.6.0, move each declared credential back into the percent-encoded userinfo of `source.git.repo` and remove both keys.

#### Upgrading directly from 0.5.2 or earlier

An upgrade from 0.5.2 or earlier directly to 0.7.0 stops every replica before the first 0.7.0 replica starts, and its rollback target is 0.6.0. On a Helm chart deployment, such an upgrade passes neither `--rollback-on-failure` nor `--atomic`, because an automatic rollback reinstalls a binary below the floor. An upgrade through 0.6.0 has neither restriction.

#### Running 0.5.2 against a database 0.7.0 has written to

This combination is unsupported. A 0.5.2 process does not read `repo_userinfo`, with the following effects:

- **Layers registered through the API or the CLI.** After the first 0.7.0 start, every such layer whose `repo` is a URL with a scheme and userinfo holds its credential apart. 0.5.2 clones such a layer without the credential, so a private remote fails with `ingest.source_unreachable`. A registration that carries the layer's listed remote is not refused.
- **Layers declared with the credential in `source.git.repo`.** The layer is written from the configured URL at each start and clones as before.
- **Layers declared with `source.git.username` and `source.git.token`.** The layer is written with no credential, because 0.5.2 ignores both keys.

On SQLite, a 0.5.2 write of the layer clears `repo_userinfo`. Such a write is an update, a reorder, a re-registration, a start for a declared layer, or a completed ingest. The layer then needs its credential set again:

- On 0.6.0, by a registration with the full URL.
- On 0.7.0, for an `http` or `https` remote, with `podium layer update --repo-username <name> --repo-token-file <path>`. `--repo-username` names the username the provider expects, because the cleared row holds none.
- On 0.7.0, for an `ssh://` remote, by a registration with the full `ssh://` URL, login name included, because `podium layer update` takes no credential member on such a layer.

On Postgres, a 0.5.2 write leaves the column as it is. If a re-registration under 0.5.2 replaced the layer's `repo` with a different URL that carries no userinfo, the column still holds the earlier credential, and 0.6.0 or later joins it to the new remote when it reads the row. Before that layer is ingested on 0.6.0 or later, remove or replace the stale credential:

- **On 0.6.0.** Re-register the layer with the full URL of the new remote, or with the userinfo-free URL and `--force-repo-overwrite` (`force_repo_overwrite: true`). A re-registration with the userinfo-free URL and no override is refused with `details.constraint: "redacted_repo"`. The 0.6.0 CLI has neither update flag, and a 0.6.0 registry answers an update that carries either member with success and changes nothing.
- **On 0.7.0, for an `http` or `https` remote.** Remove the credential with `podium layer update --clear-repo-credential`, or replace it with `podium layer update --repo-username <name> --repo-token-file <path>`. The replacement names the username because an update that omits it keeps the stale one. A re-registration with the userinfo-free URL alone is the re-registration with the listed remote that [Private repositories](../content/layer-sources#private-repositories) describes, and it keeps the stored credential, here the stale one. One that also passes `--clear-repo-credential`, or `--repo-username` with `--repo-token-file`, stores only what it carries.
- **On 0.7.0, for an `ssh://` remote.** Re-register the layer with that URL as wanted, without userinfo or with its login name, which stores no stale credential, because `podium layer update` takes no credential member on such a layer.

An update does not change `repo`, so a layer that was only updated under 0.5.2 needs no re-registration. A layer declared in the registry configuration needs none either, because each start writes both columns from the declaration. 0.6.0 reads the declaration from `source.git.repo` alone, and 0.7.0 reads it from `source.git.repo` or from `source.git.username` and `source.git.token`.

### Credentials stored by an earlier release

0.7.0 sets a `git` layer's credential through separate username and token members, and it refuses a new `http` or `https` `repo` that carries URL userinfo. Credentials that 0.6.0 or earlier stored behave as follows:

- A layer whose stored remote carries its credential in the URL keeps cloning with it. `podium layer update --repo-token-file` or `--clear-repo-credential` replaces or removes that credential.
- A stored username that contains `:`, `/`, `"`, a space, or a control character cannot be kept. A rotation of such a layer passes `--repo-username` with `--repo-token-file`.
- A layer stored in the URL-token form `https://<token>@host` holds no username. A rotation of it passes `--repo-username` where the provider expects one.
- A declaration that sets neither `username` nor `token` is written as declared. A credential in the userinfo of `source.git.repo`, which is the form 0.6.0 and earlier read, keeps working. Each start logs a line that names the layer and asks for the credential to move to the two keys.

[Private repositories](../content/layer-sources#private-repositories) describes how to set, rotate, and remove a credential.

### Skill metadata fields in stored rows

0.7.0 reads `when_to_use`, `tags`, `sensitivity`, `search_visibility`, `deprecated`, `replaced_by`, and `release_notes` from a skill's `SKILL.md` `metadata`, which earlier releases ignored. [Podium fields in SKILL.md metadata](../../authoring/frontmatter-reference#podium-fields-in-skillmd-metadata) gives the encodings and the precedence of `ARTIFACT.md`. The notes below cover a skill row stored before the upgrade whose `SKILL.md` `metadata` already holds one of these keys.

#### What a load serves

A load from 0.7.0 resolves the fields from the row's stored bytes. Such a row changes its served sensitivity, deprecation, replacement, and delivery_hash at its first load from 0.7.0. Its content hash and signature do not change.

#### What search reads

0.7.0 does not recompute stored rows. Such a row keeps the tags, sensitivity, search visibility, and deprecation flag that the earlier release stored, so search and load can disagree for it:

- A tag filter on a `metadata` tag misses the row.
- Search results report the stored `tags` and `sensitivity`.
- A `direct-only` value does not hide the row from search.
- A `metadata` deprecation neither removes the row from default search nor stops `latest` from resolving to it, while its load carries the `deprecation_warning`.
- The stored deprecation flag stays unset when only `metadata` deprecates the row, so the 90-day retention window for deprecated versions does not start for that version.
- Semantic search ranks the row by the vector that the earlier release built from the stored tags.

Lexical search reads the row's `name` and `when_to_use` from its stored bytes, so it matches a `metadata.when_to_use` in such a row.

A `podium sync` or a `podium-mcp` load for Claude Code after the upgrade writes a skill's `when_to_use` from `metadata` or `ARTIFACT.md` as a top-level `when_to_use` line in the materialized `SKILL.md` when the authored `SKILL.md` has none, so the first sync after the upgrade rewrites those files and a workflow that publishes on changes sees them as changed. The Claude marketplace output gains the same line.

When a later version of such a skill sets `deprecated`, the registry emits `artifact.deprecated` for it, even when the earlier version's `metadata` already carried `deprecated: "true"`, because the earlier row's stored flag is unset.

#### Publishing an affected skill at a new version

Re-ingesting the same bytes does not change the row, and `podium admin reembed` writes no column. Publish each affected skill at a new version, which stores the resolved values. The field to raise depends on the file layout:

- For a skill whose `ARTIFACT.md` declares `version`, raise that `version`. When `SKILL.md` also carries a `major.minor.patch` `metadata.version`, set it to the same value, because the `ARTIFACT.md` value is the version and lint refuses a mismatch.
- For a skill whose `ARTIFACT.md` declares no `version` and whose `metadata.version` is a `major.minor.patch` value, raise `metadata.version`.
- For a skill that declares no usable version, change its content, and the registry assigns the next version.

#### Emptying the `podium-mcp` content cache

A `podium-mcp` that cached such a skill before the upgrade keeps reporting the cached sensitivity and delivery record until its cache is emptied, because a revalidation confirms the unchanged content hash. After every registry replica runs 0.7.0, and again after a rollback, stop each `podium-mcp` and run `podium cache prune --days 0` on its cache directory before restarting it:

```bash
podium cache prune --dir ~/.podium/cache --days 0
```

#### Public mode

A public-mode registry refuses a new ingest that carries `metadata.sensitivity` at or above its floor and keeps serving rows that are already stored. A load from 0.7.0 serves a row at its `metadata.sensitivity`, even when that value is `medium` or `high`, when 0.6.0 stored the row while public mode was enabled or when a 0.6.0 replica stores it during the roll or after a rollback.

#### Rolling upgrade and rollback

The rolling upgrade from 0.6.0 and the rollback to 0.6.0 follow [Rollback floor for the layer credential columns](#rollback-floor-for-the-layer-credential-columns), and the store needs no backup restore for this change.

- A row that a 0.6.0 replica stores during the roll is treated as any row an earlier release stored.
- A load that a 0.6.0 replica serves during the roll ignores `metadata`. Until the last 0.6.0 replica stops, the sensitivity, deprecation, and replacement that a load serves for such a skill depend on the replica that answers.
- During the roll and after a rollback to 0.6.0, a row that 0.7.0 stored keeps the tags, sensitivity, search visibility, and deprecation flag that 0.7.0 resolved from `metadata`. 0.6.0 search reports and filters on those values, while a 0.6.0 load ignores `metadata`, so 0.6.0 search can report a sensitivity or a deprecation that a 0.6.0 load of the same row does not serve.

### Catalog lint advisories and listing budgets

0.7.0 adds catalog advisories to `podium lint` and a listing-budget check to `podium sync`. Neither changes what ingest accepts or what sync writes. The notes below cover the output and exit statuses an existing catalog and workspace can see after the upgrade.

#### `podium lint`

- `podium lint` now reports the catalog advisories `lint.thin_description`, `lint.colliding_descriptions`, and `lint.near_duplicate_content`, which registry ingest also runs over the layer it ingests. Each is a warning, so a catalog that linted clean can print new warnings and still exits 0 under the default `--fail-on error`.
- `lint.colliding_descriptions` now reports two descriptions whose normalized word sets have a similarity of 0.7 or higher, so descriptions that follow one template draw it.
- `lint.near_duplicate_content` compares prose bodies and prose resources, which are bundled `.md`, `.markdown`, `.txt`, and `.rst` files. It does not compare license files, scripts, or data files. A prose resource of 50 words or more that several artifacts bundle, such as a shared reference document, draws the warning in every artifact that bundles it.
- A CI pipeline that must stay green does not pass `--fail-on warning` until the catalog is clean. Clear the warnings by rewriting the descriptions, by raising a threshold through the `PODIUM_LINT_*` variables, or through `lint_suppress`, as [Skill lint checks](../../authoring/frontmatter-reference#skill-lint-checks) describes.

#### `podium sync`

- `podium sync` estimates the skill listing of each `kind: workspace` target and, by default, writes a warning on standard error when the estimate exceeds 8,000 characters for an adapter that writes skills. The warning leaves the exit status unchanged. Set `check: off` for the adapter under `listing_budgets` in `sync.yaml` to turn the check off, or raise `max_chars`, as [Listing budget](../../consuming/configure-your-harness#listing-budget) describes. A workspace whose Claude Code model has a 1,000,000-token context window sets `max_chars: 40000` for `claude-code`.
- For `claude-code`, `max_entry_chars` defaults to 1536, the length at which Claude Code shortens a skill's listing text, so the check also reports each skill whose description is longer than 1536 code points. Under `check: error`, such a description fails the sync. Shorten the description, or set `max_entry_chars` higher for `claude-code`.
- `listing_budgets` is a new top-level `sync.yaml` key. A 0.6.0 `podium sync` ignores it, and a 0.6.0 `podium sync save-as` drops it from the `sync.yaml` it rewrites.

### Per-artifact manifest refusal and skill lint severities

0.7.0 refuses an artifact whose manifest does not parse without stopping the rest of its layer, and it lowers the severity of several skill lint checks. A layer or a skill that 0.6.0 refused as a whole can ingest after the upgrade.

#### Unparseable manifests

In 0.6.0, one artifact whose `ARTIFACT.md` or `SKILL.md` frontmatter did not parse stopped its whole layer. Ingest stored no row from the cycle and answered `422 ingest.lint_failed`, `podium lint` reported the parse error without linting the other artifacts, and `podium sync` wrote nothing.

- Ingest refuses that artifact alone with `ingest.invalid_artifact` and `details.constraint: "manifest_unparseable"`, and it stores the other artifacts of the layer. The `POST /v1/layers/reingest` response lists the artifact in `rejected`, and `podium layer reingest` names it on standard error and exits non-zero. A script that watched for `422 ingest.lint_failed` on such a layer reads `rejected` instead.
- `podium lint` lists the artifact in `rejected`, lints the other artifacts, and exits 1.
- A filesystem-source `podium sync` drops the artifact, names it on standard error, writes the other artifacts and the lock file, and exits 1. By default it keeps the files and lock entry an earlier run wrote for the artifact, when the earlier run used the same harness, the artifact passes the run's scope and toggles, and no other artifact of the run takes them over by writing a file the kept output holds whole or a configuration-merge entry under the same key, such as an `mcpServers` server of the same name. Another artifact's entry in a shared file such as `.mcp.json` does not end the keep. `--on-unparseable remove`, `PODIUM_SYNC_ON_UNPARSEABLE=remove`, or `defaults.on_unparseable: remove` in `sync.yaml` removes them.
- Lock entries now record the artifact's `type`, which the keep rule reads for the scope type filter. An entry a 0.6.0 sync wrote has no `type` and fails any non-empty type filter, so under a type filter the output of an artifact whose manifest stops parsing is removed until a 0.7.0 sync has rewritten the entry.
- A manifest at a layer root has no canonical ID and still fails the whole layer.

[Unparseable manifests](../content/layers#unparseable-manifests) describes the rule.

#### Nested `SKILL.md` metadata

In 0.6.0, a sequence or a mapping under a `SKILL.md` `metadata` key made the frontmatter unparseable, and the skill was refused. Published skills nest values under keys of their own, such as `requires` and `openclaw`, so 0.6.0 refused them.

- A sequence or a mapping under a key Podium does not read parses. Podium keeps the bytes unchanged in every materialized and published copy, except where an adapter adds the user-only control to a frontmatter written as a flow mapping or opening with an explicit key, and re-encodes it with every value kept. Podium does not read the value, and lint reports the `lint.skill_metadata_nonstring` warning.
- A sequence or a mapping under a key Podium reads, such as `tags: [a, b]`, is ignored with the `lint.skill_metadata_field_ignored` warning. Under `version`, it is ignored, and the skill receives a registry-assigned version.
- A `name` or a `description` that is a mapping still makes the frontmatter unparseable.

A skill that 0.6.0 refused for nested metadata ingests at the next reingest of its layer. Neither warning fails `podium lint` under the default `--fail-on error`.

#### Skill lint severities

- A top-level `version` in `SKILL.md` is a `lint.skill_podium_only_field` warning, where 0.6.0 reported an error. Podium ignores the value and takes the version from `metadata.version` or `ARTIFACT.md`. Every other top-level Podium-only field stays an error.
- `lint.skill_version_assigned` is an info diagnostic, where 0.6.0 reported a warning. It fails `podium lint` under neither `--fail-on` value.
- A relative prose link that leaves the package, such as `../other-skill/SKILL.md`, is a warning, where 0.6.0 reported an error. The diagnostic recommends naming the other artifact by its canonical ID. A link to a bundled file the package does not contain stays an error.
- Lint reads inline links and images as CommonMark parses the body. It does not check link syntax inside a code span or a fenced or indented code block, including one nested in a list item or a block quote, an escaped bracket, a reference-style link, or a target with a scheme other than http or https, such as `mailto:`. It resolves a link with a fragment, such as `references/api.md#errors`, to the bundled file.
- Lint does not check a root-relative link, such as `[analytics](/features/analytics)`, which 0.6.0 reported as a missing bundled file.
- A link to a directory of the package, such as `[templates](assets/templates/)`, resolves when at least one bundled file lies below it, where 0.6.0 reported a missing bundled file.

### Semantic overlap check

0.7.0 adds the `lint.semantic_overlap` check, the catalog overlap report, and `podium admin rebuild-overlap`. [Finding overlapping artifacts](../../managing/overlap) describes the check and the report.

- Each 0.7.0 start creates the `semantic_overlap_records` and `semantic_overlap_computations` tables in the SQLite database and in each Postgres org schema if it is absent. The change is additive, and no existing table changes. A 0.6.0 process does not read the tables, so a rollback leaves them in place unused.
- The check is off by default, and a registry that leaves `PODIUM_LINT_SEMANTIC_OVERLAP` unset writes no records and runs no sweep.
- `GET /v1/overlap` and `podium overlap` are available whether or not the check is on. With the check off, they report `lint.thin_description` and `lint.colliding_descriptions` alone.

To turn the check on for an existing catalog:

1. Confirm that the registry has an embedding source. A registry with `PODIUM_LINT_SEMANTIC_OVERLAP=on`, no embedding provider, and a backend that does not embed text itself refuses to start with `config.invalid`.
2. On Pinecone, Weaviate Cloud, or Qdrant Cloud, confirm that the index or collection uses the cosine metric, as [Vector backends](../services/vector-backends#semantic-overlap) describes.
3. Set `PODIUM_LINT_SEMANTIC_OVERLAP=on` on every registry replica and restart them.
4. Wait for the startup pass, which each replica runs in the background as soon as its startup ingest completes and which computes every served artifact that has no computation entry. The periodic sweep does not need to run first. On a managed backend, artifacts whose vectors the outbox has not written are computed at the outbox write. `podium admin rebuild-overlap --registry <url>`, run in each tenant as an identity that holds the `admin` role, recomputes every artifact at once.
5. Read the result with `podium overlap --registry <url>`. The command warns while `computed` is below `total`. The default threshold follows the embedding model, 0.80 for `text-embedding-3-small`, so tune `PODIUM_LINT_SEMANTIC_SIMILARITY` against the catalog only when the reported pairs call for it.

### Usage report

0.7.0 counts loads, syncs, and search hits per artifact and serves them through `GET /v1/usage` and `podium usage`. [Seeing how the catalog is used](../../managing/usage#built-in-usage-report) describes the report.

- Each 0.7.0 start creates the `usage_daily` table in the SQLite database if it is absent. A Postgres org schema that an earlier release created gets the table when 0.7.0 first serves a request for that org, and the startup retention pass skips an org schema that does not have it yet. The change is additive, and no existing table changes.
- A 0.6.0 process neither reads nor writes `usage_daily`. A rollback to 0.6.0 leaves the stored counts in place, and a later 0.7.0 start adds to them.
- When a 0.6.0 process purges a soft-deleted layer at the end of its recovery window, after a rollback or during a rolling upgrade, the layer's rows stay in `usage_daily`. No 0.7.0 purge reaches them afterwards, and the daily retention pass removes them only as their days pass `PODIUM_USAGE_RETENTION_DAYS`. Until then, a layer registered later under the same identifier reports them as its own counts. Before registering a layer under such an identifier, delete its rows with SQL:
  - In the SQLite database, which holds the rows of every tenant, run `DELETE FROM usage_daily WHERE tenant_id = '<tenant-id>' AND layer = '<layer-id>'`. `podium admin tenant list` prints each tenant's ID, and `SELECT DISTINCT tenant_id FROM usage_daily WHERE layer = '<layer-id>'` lists the tenants that hold rows under the identifier.
  - On Postgres, run `DELETE FROM usage_daily WHERE layer = '<layer-id>'` in the tenant's org schema, which holds that tenant's rows alone.
- A 0.6.0 replica counts nothing. During a rolling upgrade from 0.6.0 and after a rollback, the report omits the requests that 0.6.0 replicas served, so the counts for those days are lower than the traffic.
- A 0.6.0 replica answers `GET /v1/usage` with 404, so `podium usage` against a registry with a 0.6.0 replica behind its load balancer can fail until every replica runs 0.7.0.
- `artifacts.searched` audit records that a 0.6.0 replica writes carry no `context.results` member.
- 0.6.0 clients send no `X-Podium-Client` header. A 0.7.0 registry counts the requests of a 0.6.0 `podium-mcp`, `podium` CLI, or SDK under client `unknown` and harness `unknown`, and records no `caller.client` for them. A 0.6.0 `podium sync` sends no `purpose=sync`, so a 0.7.0 registry counts its loads as loads rather than syncs. Upgrade the clients to 0.7.0 to have their requests counted under `mcp`, `cli`, and `sdk`, and syncs counted as syncs.
- A 0.7.0 client against a 0.6.0 registry sends the header, and the 0.6.0 registry ignores it.

The store needs no backup restore to roll back.

### Audit destinations and delivery

0.7.0 writes each audit record to a list of destinations and changes how an HTTP destination receives records. [Audit events](../../reference/audit-events) documents the destinations, delivery, and loss accounting.

- **Helm audit default.** The chart's `config.auditLogPath` defaults to `stdout`, where 0.6.0 left it empty, and the chart renders it as an `env:` entry. An `env:` entry overrides the same variable from `envFrom`, so a `PODIUM_AUDIT_LOG_PATH` set in the `existingSecret` stops applying on upgrade and the registry writes its audit records to the container log. Before upgrading, move that value to `config.auditLogPath`.
- **HTTP destination format.** An `http(s)` destination receives NDJSON batches (`application/x-ndjson`) with retry and backoff, where 0.6.0 sent one unretried `POST` per event. Update a receiver that parses each request body as one JSON object to split the body on newlines and parse each line as one record, and to deduplicate on `hash`. A receiver that accepts both forms keeps working through a rollback to 0.6.0.
- **Destination lists.** A comma in `PODIUM_AUDIT_LOG_PATH` or `PODIUM_AUDIT_SINK` separates destinations, so a file path that contains a comma cannot be named. 0.6.0 reads the value as one destination, so reduce it to one before rolling back.
- **New startup refusals.** An audit destination URL that carries userinfo refuses startup with `config.audit_sink_unavailable`; move the credential into an `Authorization` line of the `PODIUM_AUDIT_HEADERS_FILE` file. A file destination that cannot be opened for appending refuses startup whatever the anchoring setting, and so does an audit URL that does not parse, where 0.6.0 disabled audit. 0.6.0 ignores `PODIUM_AUDIT_HEADERS_FILE`, so restore the userinfo before rolling back if the receiver requires it.
- **MCP server local events.** `podium-mcp` local audit events no longer carry `context.source`, and `caller.client.name` is `mcp` on them instead. Change a consumer that filters on `context.source` to filter on `caller.client.name`. After a rollback, 0.6.0 writes `context.source` again.
- **Record schema.** Every record carries `schema_version: 1`. A consumer that rejects unknown members accepts it once it reads the published v1 JSON Schema.

### Audit chain verification after a rollback

0.7.0 writes a `schema_version` member on every audit record and a `caller.client` member when the request names its client, and it includes both in the record's hash. A 0.6.0 process reads neither member, so it cannot recompute the hash of a record that 0.7.0 wrote.

- After a rollback to 0.6.0, the scheduled integrity pass reports a chain break at the first record 0.7.0 wrote. The pass runs on `PODIUM_AUDIT_VERIFY_INTERVAL_SECONDS` when `PODIUM_AUDIT_LOG_PATH` includes a file. It logs `audit integrity ALERT: hash-chain gap detected: audit: chain broken at index <n>: Hash mismatch`, appends an `audit.gap_detected` record, and repeats both on every pass until 0.7.0 starts again or a 0.6.0 rewrite of the file removes the break.
- The chain itself is intact. Each record 0.6.0 appends links to the record before it, and the next 0.7.0 start verifies the whole file, including the records 0.6.0 wrote and its `audit.gap_detected` records.
- While 0.6.0 runs, its pass stops at the break, so no record written after the first 0.7.0 record is verified until 0.7.0 starts again.
- 0.6.0 rewrites the whole audit file when its retention pass drops a record or ages the query text of a search record, and when it erases a user's records. The retention pass runs at startup and on every `PODIUM_AUDIT_RETENTION_INTERVAL_SECONDS` tick, and the query text of a search record ages at 7 and at 30 days, so steady search traffic makes a rewrite likely within days of the rollback. 0.6.0 reads each record without `schema_version` and `caller.client`, so the rewrite removes both members from every record 0.7.0 wrote and chains the file again over what remains. From then on the integrity pass reports no break and the alert stops, and the `grep` below finds no record that 0.7.0 wrote before the rollback. The removal is permanent, and a later 0.7.0 start verifies the rewritten file without restoring the members.
- The copies that an HTTP, OTLP, or `stdout` destination received before such a rewrite keep both members, and their `hash` values no longer match the records in the file. To keep `caller.client` for the period 0.7.0 ran, copy the audit file before the rollback, or keep the records a shipped destination received.
- To confirm that a reported break is this boundary, compare its index with the first record that carries `schema_version`. `grep -n -m1 '"schema_version"' <audit log file>` prints that record's line number, which is the index plus one in a file with no blank lines. The rollback does not explain a break at any other index. Treat such a break as an audit chain gap, as [Troubleshooting](troubleshooting) describes.
- A receiver that checks the `prev_hash` links of a shipped stream is unaffected, because the links do not depend on the members a record carries.

### Operator token in public mode

A 0.7.0 registry in public mode refuses the following with `403 auth.forbidden` unless the request carries `PODIUM_OPERATOR_TOKEN`: `podium admin reembed`, `podium admin rebuild-overlap`, `podium admin erase`, and every layer write (`podium layer register`, `unregister`, `update`, `restore`, `reorder`, `reingest`, and `watch`). A 0.6.0 registry in public mode admitted all of them from any caller.

- Before the upgrade, generate a secret of at least 32 characters, for example with `openssl rand -hex 32`, and set it as `PODIUM_OPERATOR_TOKEN` on the registry. A shorter value, or one that contains whitespace or a control character such as the trailing newline of a secret file, refuses startup with `config.invalid`.
- Set the same value in the environment of whoever runs those commands. The CLI sends it when it is set.
- A public-mode registry with no token keeps serving every read, including the layer list, and serves the layers its startup configuration declares. It refuses every layer change over the API. The overlap recomputation the registry runs on its own does not go through these endpoints and is unaffected. A re-embed after a model change runs only through `POST /v1/admin/reembed`, which `podium admin reembed` calls, so it needs the token.
- The web UI sends no token, so in public mode it no longer offers layer controls.
- An inbound webhook delivery cannot carry the token, so in public mode a webhook-triggered reingest of a layer that names a filesystem path on the registry host is refused. A webhook for a `git` layer is unaffected.
- A registry with no identity provider and not in public mode does not read the variable.

### Non-loopback bind without an identity provider

A 0.7.0 registry with no identity provider, and not in public mode, refuses a non-loopback bind at startup with `config.public_bind_refused`, naming the address. Such a registry admits every caller as an admin, including layer writes, registrations that read a path on the registry host, and erasure. A 0.6.0 registry started on any address.

- When something other than the registry limits who can reach the address, such as a container whose port is published on the host's loopback interface or an authenticated reverse proxy, set `PODIUM_ALLOW_PUBLIC_BIND=true` or pass `--allow-public-bind`.
- Otherwise configure an identity provider, or bind `127.0.0.1`.
- The Docker Compose evaluation stack in the repository sets `PODIUM_ALLOW_PUBLIC_BIND: "true"`. A Helm install that empties `config.identityProvider.type` needs `config.allowPublicBind=true`.
- A rollback to 0.6.0 removes the refusal. The setting is harmless on 0.6.0, which reads it only in public mode and under `trusted-headers`.

### Unparseable registry.yaml

A 0.7.0 registry refuses to start with `config.invalid` when its `registry.yaml` exists but cannot be read or does not parse, and the message names the file and the line. A 0.6.0 registry logged `warning: ignored registry.yaml` and started on the defaults, without the identity provider, layers, and store settings the file declares. Before the upgrade, run `podium config show --server` with 0.7.0 against the file: a file that would be refused prints the same message as a warning.

### Artifacts removed from a layer's source

A 0.6.0 registry kept serving an artifact after its folder was deleted from the layer's source. A 0.7.0 registry soft-deletes such an artifact at the next completed ingest of its layer, and `podium layer reingest` prints `removed: <id>` for it. [Remove an artifact](../../managing/lifecycle#remove-an-artifact) describes the behavior.

- The first ingest of each layer after the upgrade removes every artifact whose folder was deleted while 0.6.0 served it. Review the `removed:` lines of that ingest, or the startup log's `removed=` count for a layer ingested at startup.
- Restore an artifact removed by mistake by putting its folder back and reingesting within `PODIUM_LAYER_RECOVERY_DAYS`, 30 days by default.
- A rollback to 0.6.0 keeps the soft-deleted versions hidden, because 0.6.0 also hides a soft-deleted row, and a 0.6.0 ingest does not restore them. Restore them with 0.7.0 before the window ends.
- A 0.7.0 process adds the `ingest_claim` column to `layer_configs` in the SQLite database and in each Postgres org schema if it is absent, and each ingest writes its claim on the layer there. The change is additive. A 0.6.0 process ignores the column and removes nothing, so a rollback, or a 0.6.0 replica during a rolling upgrade, leaves it unused.

### `command` and `context` removal

0.7.0 removes the `command` and `context` artifact types. Ingest rejects an `ARTIFACT.md` whose `type` is either of them with `ingest.invalid_artifact` and `details.constraint: "type_removed"`, and `podium artifact scaffold` refuses both types. A command becomes a skill whose `invocation` is `user`, and reference material moves into a skill or a `DOMAIN.md` body. [Artifact types](../../authoring/artifact-types#removed-types) describes the replacements. The notes below cover converting a package and the stored rows and caches that an earlier release wrote.

#### Retired command and context rows

The registry retires every stored row of either type, under the mechanism that retires a row whose `ARTIFACT.md` declares `extends:`:

- No read path serves a retired row. `latest` resolves to the newest other served version of the ID.
- An ID whose every row is retired answers `registry.not_found`.
- A retired row still counts toward quota and still holds its `(id, version)`, so other bytes at that version are rejected with `ingest.immutable_violation`.

#### Converting a package by hand

Podium ships no conversion command. Convert each package whose `ARTIFACT.md` declares `type: command` or `type: context` with these steps:

1. Write a `SKILL.md` in the package directory. Its `name` is the directory name, its `description` and `license` are the `ARTIFACT.md` values, and its body is the `ARTIFACT.md` body, unchanged. A directory name that fails the [name constraints](../../authoring/frontmatter-reference#name-constraints) needs a rename, which changes the artifact ID.
2. Set `metadata.version` to the next minor version after the `ARTIFACT.md` `version`, so `1.2.3` becomes `1.3.0`. The retired row keeps its `(id, version)`, so ingest rejects other bytes at that version with `ingest.immutable_violation`.
3. For a former command, set `metadata.invocation: "user"`.
4. Move each of `when_to_use`, `tags`, `sensitivity`, `search_visibility`, `deprecated`, `replaced_by`, and `release_notes` into `metadata`, in the encoding that [Podium fields in SKILL.md metadata](../../authoring/frontmatter-reference#podium-fields-in-skillmd-metadata) states. A value that the encoding cannot carry, such as a tag that contains a comma, stays in `ARTIFACT.md`.
5. Rewrite `ARTIFACT.md` as a skill overlay. Set `type: skill`, and delete `name`, `version`, `description`, `license`, the moved fields, and `expose_as_mcp_prompt`, which no Podium reader reads. Replace the body with the pointer comment `<!-- Skill body lives in SKILL.md. -->`. Every other field stays.
6. Delete `ARTIFACT.md` when it holds no field other than `type`, unless a directory between the package and the layer root is itself a package. In that case, keep `ARTIFACT.md` with `type: skill` and the pointer comment. Below another package, a directory that holds a `SKILL.md` and no `ARTIFACT.md` is a bundled resource of that package, so deleting the file removes the skill from the catalog and adds its files to the enclosing artifact. The enclosing artifact's content hash then changes, so re-ingesting it at an unchanged declared version fails with `ingest.immutable_violation`.
7. Leave the bundled resources at their paths. Run `podium lint` on the layer, and commit and re-ingest once lint exits 0.

#### Consumer upgrade order

Upgrade every `podium-mcp` and every `podium sync` consumer to 0.7.0 before ingesting converted user-invoked skills. The adapters run in the consumer, and a 0.6.0 consumer materializes such a skill without the user-only control. The registry version does not affect the control, because a 0.6.0 registry accepts the converted `SKILL.md` and serves its bytes unchanged.

#### Rolling back to 0.6.0

A 0.6.0 registry serves the retired command and context rows again. A 0.7.0 consumer still applies each converted skill's user-only control, because the adapter reads `invocation` from the served bytes. It materializes a served command or context row as an extension type: the `none` adapter writes the canonical layout, the `claude-code` adapter writes it under `.claude/podium/<artifact-id>/`, and the other adapters write nothing. A consumer rolled back to 0.6.0 materializes converted user-invoked skills as model-invocable skills.

#### Clients that loaded a retired command or context

Retiring an artifact's newest rows lowers the version `latest` resolves to. A `podium-mcp` that loaded a retired version as `latest` refuses the older one with `materialize.stale_resolution`.

1. Stop every MCP server that uses the cache directory.
2. Run `podium cache reset-revisions <id>` for each ID whose `latest` fell back to an older served row and was not re-ingested at a newer version.
3. For a `podium-mcp` in `offline-first` or `offline-only`, also run `podium cache prune --days 0`, because those modes keep serving the cached command or context body. That command leaves the revision marks in place.

#### Claude Cowork

The `claude-cowork` adapter writes nothing for any type. A `podium sync` or `load_artifact` that targets `claude-cowork` fails with `materialize.untranslatable` for every artifact, including a former `context` artifact, which 0.6.0 materialized to `.podium/context/<artifact-id>/`. A Cowork user obtains the artifacts by importing the published Claude marketplace.

## 0.6.0: `extends:` removal

0.6.0 removes `extends:`. Ingest rejects an `ARTIFACT.md` whose frontmatter carries a top-level `extends` key, and every same-ID collision between registry-side layers is rejected with `ingest.collision`. The sections below apply to a store that holds rows an earlier release ingested from an `ARTIFACT.md` that declares `extends:`. This note calls such a row a retired row.

### What readers see

- No read path serves a retired row. `latest` resolves to the artifact's most recent other version.
- An ID whose retired row overlaid a lower layer's artifact serves the lower layer's copy when no other layer holds a served row of the ID.
- An artifact with no other version answers `registry.not_found`.
- A retired version's `delegates_to` and `mcpServers` references stay in impact analysis while another version of the artifact is served.

### Ingesting the ID again

A retired row is not a collision:

- When only one layer holds a served row of the ID, that layer ingests new versions of the artifact ID without `ingest.collision`.
- Any layer can ingest an ID with no served row without `ingest.collision`.
- The retired row still holds its `(id, version)`, so other bytes at that version are rejected with `ingest.immutable_violation`.

### Copies admitted from several layers

An earlier release also admitted a plain copy of the ID from a further layer while an overlay row was stored. When served rows of the ID remain in two or more layers, `latest` serves the most recently ingested of them. Every later ingest of the ID from those layers is rejected with `ingest.collision`, including a re-ingest of unchanged bytes.

To recover, keep one of those layers:

1. Remove the declaration of each layer to drop from the registry configuration. A declared layer is re-seeded at each start.
2. Unregister all but one of those layers with `podium layer unregister`. Unregistering soft-deletes every row of each unregistered layer, so its other artifacts stop serving too.
3. Wait until the recovery window ends and the purge removes the soft-deleted rows.
4. Register a removed source again, without the artifact, and declare it again if it was declared.

Before the purge, the soft-deleted rows still hold their artifacts' versions. A registration under any layer ID then serves none of the source's artifacts at an unchanged version, even when the ingest reports them accepted, and it rejects a skill with no declared version as `auto_version_duplicate_content`.

### Clients that loaded a retired version

Retiring an artifact's newest rows lowers the version `latest` resolves to. A `podium-mcp` that loaded a retired version as `latest` refuses the older one with `materialize.stale_resolution`.

1. Stop every MCP server that uses the cache directory.
2. Run `podium cache reset-revisions <id>`.
3. For a `podium-mcp` in `offline-first` or `offline-only` that cached a merged artifact, also run `podium cache prune --days 0`. That command leaves the revision marks in place.

## 0.5.0: rewrite of stored content hashes

0.5.0 changes how the content hash is computed, so the stored content hash of every row changes. Every registry process on 0.4.0 stops before the first process on 0.5.0 starts, and the store is backed up after the stop. Restoring that backup is the only route back to 0.4.0.

Where the rewrite runs depends on the store:

- **The SQLite store in the key file's directory,** which is the default single-node layout under `~/.podium/standalone/`, is rewritten by the first start of 0.5.0. Stop the registry, back up the directory, replace the binary, and start it.
- **Every other store** is rewritten by `sign-stored-rows` before the first start, in either signing mode, as [Releases that migrate stored values](upgrading#releases-that-migrate-stored-values) describes. 0.4.0 stored every row unsigned by default, so with signing on, the dry run and the run pass `--include-unsigned` to attest the unsigned rows the dry run lists.
- **A Helm chart deployment** runs `sign-stored-rows` through the chart's migrate Job, as [Upgrading the chart from v0.4.0](#upgrading-the-chart-from-v040) describes. On 0.8.0 or later, the same procedure also runs the Job's `layer-keys` mode.
- **A Docker Compose evaluation stack** follows [Upgrade a Docker Compose evaluation stack](#upgrade-a-docker-compose-evaluation-stack).

[Stores that need `sign-stored-rows` before a start](../../signing-and-attestation/registry/delivery-keys#content-hash-rewrite) states which stores a start refuses and what a refused start leaves behind. The 0.5.0 entry of `CHANGELOG.md` also states the order in which consumers roll.

### Upgrading the chart from v0.4.0

This procedure applies to a clustered deployment whose store a v0.4.0 registry wrote. It moves the store onto this release through a migrate Job that runs before any pod of this release serves. A deployment already past this migration follows [Later upgrades](#later-upgrades).

#### How the upgrade works

A registry pod over a store that a v0.4.0 registry wrote, with no record that the rewrite of stored content hashes has completed, exits at start in either signing mode. On 0.8.0 or later, the pod first checks the per-layer key migration of the 0.8.0 [rollback floor](#rollback-floor-for-per-layer-keys): it exits with `config.layer_keys_migration_required`, and its log names `podium-server layer-keys migrate`. Once the key migration has run, a pod over a store without the rewrite's record exits and names `sign-stored-rows` in its log. [Stores that need `sign-stored-rows` before a start](../../signing-and-attestation/registry/delivery-keys#content-hash-rewrite) states what such a start leaves behind. A serving render over an unmigrated store therefore starts no pod that serves or rewrites, and its rollout does not progress. A store that holds no manifest row records the rewrite at its first start.

The rewrite requires every registry process on the previous release to be stopped first. The chart runs it as a Kubernetes Job while the Deployment is held at zero replicas, so no probe restarts the pass and no v0.4.0 pod writes beside it. The procedure runs the Job before any pod of this release starts, with signing on and with signing off. The Job runs `podium-server sign-stored-rows`, which performs the whole rewrite when the store holds no record of it, and records its completion. Registry pods that start afterwards find the record and skip the pass. On 0.8.0 or later, step 4 runs the Job a second time in the `layer-keys` mode, which runs `podium-server layer-keys migrate`, as a separate step after the rewrite.

Each migrate Job opens the store, and opening the store applies its additive schema, which adds each table, column, and index that the store lacks, such as the `data_migrations` table and the `idx_deps_from` index of the dependency edges. A dry run over a store that lacks one of them therefore adds it, while it writes no row and no completion record.

The chart renders the Job as a Helm `post-install` and `post-upgrade` hook when `migration.mode` is `dry-run`, `run`, or `layer-keys`. Render-time checks, which read values only, refuse each step that would break the procedure:

- A `dry-run`, `run`, or `layer-keys` render requires `replicaCount=0` and `migration.previousImage`.
- Each of them refuses an image equal to `migration.previousImage`. The v0.4.0 `podium-server` ignores its arguments, and the 0.7.0 `podium-server` treats only `sign-stored-rows` as a command, so a Job on the previous image would start a full registry of that release that never exits.
- With `signing.mode=none`, a `dry-run` or `run` render requires `migration.includeUnsigned=false`.
- A `run` render requires `migration.planDigest`, the value on the reviewed dry run's last line.

The chart reads nothing from the cluster, so the binding between the reviewed dry run and the run lives in the command. Given the plan digest, the run refuses with exit status 3 and writes nothing when any value the digest covers differs from the dry run's. The digest covers the completion-record mode, the `--include-unsigned` setting, the signing and verification `key_id`s, and each covered row's tenant, layer, ID, version, stored hash, outcome, target, sign decision, and signature state. It covers every row except a row the dry run reports as `class=migrated`: one whose stored bytes reproduce its stored hash, whose signature is absent or verifies under the signing key (with signing off, whose signature is not checked), and that the run neither writes nor signs. The digest does not detect a store, DSN, bucket, or Secret change that leaves those values identical.

Nothing checks that registry processes are stopped, so step 2 waits for them. A registry process on the same store under another release name, in another namespace, or outside Kubernetes is outside that wait, so stop every such process before step 3. A process that writes a row the digest covers between the dry run and the run changes the plan, and the run refuses. A process that writes after the run builds its plan leaves its rows at the previous content hash, and admission refuses them with `materialize.content_hash_mismatch`.

Every step below passes the same values file with `-f` and sets its per-step values with `--set`. No step passes `--reuse-values`, so no per-step value carries into the next command. No step passes `--rollback-on-failure` (Helm v4) or `--atomic` (Helm v3), because a rollback reinstalls the v0.4.0 binary over a rewritten store. The only route back to v0.4.0 is the backup restore that [Rollback](#rollback) describes. Helm waits on a hook Job only up to `--timeout`, whose default is 5 minutes. Every step that runs the Job therefore passes a `--timeout` larger than the time the pass takes, and larger than `migration.activeDeadlineSeconds` when that value is set.

The commands assume the release `podium` in the current namespace, the signing Secret `podium-signing-key`, and the values file `podium-values.yaml`.

#### Upgrade with signing on

**Step 1.** Prepare the values file and the signing Secret.

```bash
helm get values podium -o yaml > podium-values.yaml
```

`helm get values` returns the v0.4.0 image. Edit `podium-values.yaml` as follows:

- Set `migration.previousImage` to that image, such as `ghcr.io/lennylabs/podium-server:v0.4.0`. A migration render refuses to run the Job on the image `migration.previousImage` names.
- Set `image.repository` and `image.tag` to this release's published image.
- Add `signing.secretName: podium-signing-key`.

Create the signing Secret as [Deploy the registry](../modes/clustered#2-deploy-the-registry) shows. With the chart's `stdout` default for `config.auditLogPath`, the `artifact.signed` audit events the run appends for every row it signs reach the Job's container log beside its `plan:`, `dry-run:`, and `rehash:` lines, and each audit line begins with `{`. An `http(s)` or `otlp+http(s)` value ships those events to a receiver instead.

Note the current revision, which is the v0.4.0 revision that [Rollback](#rollback) returns to, and lift Helm's revision history limit for the rest of the procedure:

```bash
helm history podium --max 1
export HELM_MAX_HISTORY=0
```

Helm keeps 10 revisions per release by default and prunes the oldest on each upgrade. Each step that renders records a revision, and so does a failed dry run or run, so a procedure with retries can prune the v0.4.0 revision before a rollback needs it. `HELM_MAX_HISTORY=0` sets the default of `--history-max` to no limit for every `helm upgrade` in the shell.

**Step 2.** Stop every registry process, then back up the store.

```bash
helm upgrade podium ./deploy/helm/podium -f podium-values.yaml --set replicaCount=0
kubectl wait --for=delete pod --timeout=10m \
  -l app.kubernetes.io/name=podium,app.kubernetes.io/instance=podium \
  --field-selector=status.phase!=Succeeded,status.phase!=Failed
```

A scaled-down Deployment stops counting a pod while the pod is still in its termination grace period and can still write to the store, so the `kubectl wait --for=delete` line waits for the pods themselves. The field selector skips pods in a terminal phase, such as evicted pods, which a scale-down never deletes. Back up Postgres and the object store (the bucket or the objects volume) once the wait returns. That backup holds every write the v0.4.0 binary made.

**Step 3.** Run the dry run, capture its log, and review it.

```bash
kubectl delete job podium-podium-migrate --ignore-not-found --wait=true
helm upgrade podium ./deploy/helm/podium -f podium-values.yaml --set replicaCount=0 \
  --set migration.mode=dry-run --timeout 2h &
helm_pid=$!
until kubectl get job podium-podium-migrate >/dev/null 2>&1 || ! kill -0 "$helm_pid" 2>/dev/null; do
  sleep 2
done
if kubectl get job podium-podium-migrate >/dev/null 2>&1; then
  kubectl logs -f job/podium-podium-migrate --pod-running-timeout=10m > dry-run.log
fi
wait "$helm_pid"
```

The first line removes a Job a previous attempt left, so the capture reads the new Job's log. The loop also ends when `helm` exits, because a render check that refuses the step exits before any Job exists. The last line returns the exit status of `helm upgrade`. A non-zero status with a render check's refusal on the terminal means the step did not run. The log is streamed to a local file while the Job runs, because the kubelet rotates container logs (at 10 MiB by default), and a `kubectl logs` after the Job ends returns only the current file. Check that the capture is complete:

```bash
grep -cE '^dry-run: .* class=' dry-run.log
grep -E '^dry-run: [0-9]+ row\(s\) planned' dry-run.log
grep -E '^dry-run: .* class=' dry-run.log | grep -vc ' class=migrated '
grep -E '^dry-run: plan digest ' dry-run.log
```

A complete capture meets these conditions:

- It holds one row line per planned row, so the first count equals `N` in the `dry-run: N row(s) planned` line.
- It ends with the `dry-run: plan digest <digest> over <K> row(s)` line.
- The third count, which leaves out the `class=migrated` rows the digest does not cover, equals `K`.

When a count differs or the digest line is absent, rerun this step. Each row line reads `<tenant>/<artifact>@<version> class=<class> target=<hash> write=<bool> sign=<bool> signed_by=<state> stored=<hash>`, and the rows are listed in ascending order of tenant, artifact ID, and version. The `dry-run: plan mode=... include_unsigned=... signing_key=... verify_keys=...` line after them is the plan header the digest also covers. Then review `dry-run.log`:

- Each row with `sign=true` and `signed_by=unsigned` is an unsigned row that step 4 attests under `--include-unsigned`. Confirm that each such row is one the deployment stored. A row the operator cannot account for stops the upgrade.
- No row reports `class=body_unavailable`. Such a row means an object-store read failed, and the run would leave the completion record unset.
- No row reports `class=signature_unverified` or `signed_by=unverified`. Such a row means that the signing Secret does not hold the key that signed the stored rows, neither as its key nor as a `verify:` key. The run would leave every such row at its previous content hash, record completion, and exit 0, and the registries would then refuse those rows. Fix the Secret and rerun this step.
- No row reports `class=unreproducible` or `class=body_missing`. The run leaves such a row at its previous content hash and still records completion, so account for each one before step 4.
- The `would be signed` count in the summary line matches the rows reviewed.

Keep `dry-run.log` as the record of the reviewed plan. The `sha256:` value on its last line is the plan digest that step 4 passes as `migration.planDigest`.

`migration.includeUnsigned` is true by default, so the dry run and the run both pass `--include-unsigned`. A deployment that does not attest its unsigned rows sets `migration.includeUnsigned=false` for both steps. Those rows then stay unsigned and are refused with `materialize.signature_missing` until they are signed or republished. The run repeats the dry run's setting, because the plan digest covers it.

**Step 4.** Run the reviewed plan, and capture its log.

```bash
kubectl delete job podium-podium-migrate --ignore-not-found --wait=true
helm upgrade podium ./deploy/helm/podium -f podium-values.yaml --set replicaCount=0 \
  --set migration.mode=run --set migration.planDigest=<digest> --timeout 6h &
helm_pid=$!
until kubectl get job podium-podium-migrate >/dev/null 2>&1 || ! kill -0 "$helm_pid" 2>/dev/null; do
  sleep 2
done
if kubectl get job podium-podium-migrate >/dev/null 2>&1; then
  kubectl logs -f job/podium-podium-migrate --pod-running-timeout=10m > run.log
fi
wait "$helm_pid"
```

Replace `<digest>` with the `sha256:` value from the last line of `dry-run.log`. The Job runs `sign-stored-rows --plan-digest=<digest>`, with `--include-unsigned` when `migration.includeUnsigned` is true. The log carries the `rehash:` summary line and, with `migration.includeUnsigned` true, a `rehash: 0 unsigned left` line. The command exits 0 only when the rewrite is complete and its completion is recorded.

When the plan the run builds has a digest other than `<digest>`, the command exits with status 3 before any write, and `helm upgrade` exits non-zero. It writes no row, no audit event, and no completion record. It prints its own plan as `plan:` lines in the dry-run format, one per planned row, followed by its header and a `plan: plan digest <digest> over <K> row(s)` line. The log is streamed to `run.log` while the Job runs for the same reason as step 3's. Check that `run.log` holds the `plan: plan digest` line, then compare the two plans:

```bash
grep -E '^plan: plan digest ' run.log
grep -E '^(dry-run|plan): plan mode=' dry-run.log run.log
diff <(sed -n 's/^dry-run: \(.* class=.*\)/\1/p' dry-run.log) <(sed -n 's/^plan: \(.* class=.*\)/\1/p' run.log)
```

The second command prints both plan headers, and the `diff` lists the rows that changed since the dry run. The two digest lines differ by construction, because the refusal fires only when they do. Account for each change, then rerun step 3 and run this step with the new digest. When the command exits with status 1, read [Recovering from a failed run](#recovering-from-a-failed-run).

On 0.8.0 or later, run the per-layer key migration once the run has exited 0, and capture its log:

```bash
kubectl delete job podium-podium-migrate --ignore-not-found --wait=true
helm upgrade podium ./deploy/helm/podium -f podium-values.yaml --set replicaCount=0 \
  --set migration.mode=layer-keys --timeout 2h &
helm_pid=$!
until kubectl get job podium-podium-migrate >/dev/null 2>&1 || ! kill -0 "$helm_pid" 2>/dev/null; do
  sleep 2
done
if kubectl get job podium-podium-migrate >/dev/null 2>&1; then
  kubectl logs -f job/podium-podium-migrate --pod-running-timeout=10m > layer-keys.log
fi
wait "$helm_pid"
```

The Job runs `podium-server layer-keys migrate`, which prints one line per part it commits and exits 0. A rerun skips the committed parts and prints that it committed no part. Pass a `--timeout` larger than the migration takes, as step 3 of the 0.8.0 [upgrade procedure](#upgrade-procedure) describes.

**Step 5.** Serve.

```bash
helm upgrade podium ./deploy/helm/podium -f podium-values.yaml
```

The Deployment scales to `replicaCount`. The pods find the completion record and skip the pass, so the chart's startup budget covers their start. A pod over a store without the record exits at start and names `sign-stored-rows` in its log. In that case, return the release to zero replicas as step 2 shows, and rerun steps 3 and 4. A pod over a store without the key migration exits at start with `config.layer_keys_migration_required`. In that case, return the release to zero replicas as step 2 shows, and run the key migration of step 4.

#### Upgrade with signing off

A deployment with `signing.mode=none` follows [Upgrade with signing on](#upgrade-with-signing-on), with `signing.mode: none` and `migration.includeUnsigned: false` in the values file in place of the signing Secret. The chart renders `PODIUM_SIGN=none` into the migrate Job, so the command rewrites without signing. The command refuses `--include-unsigned` with signing off, which is why the value is false.

The dry run reports every row with `sign=false`, a signed row with `signed_by=unchecked`, and a header with `signing_key=-`. A dry run that exits 1 naming `PODIUM_SIGN=none` means a signed row needs its hash rewritten. The deployment then supplies the key that signed it, by turning signing on with the signing Secret. As with signing on, a serving render that skips the migrate Job starts pods that exit at start, with `config.layer_keys_migration_required` on 0.8.0 or later, and otherwise naming `sign-stored-rows`.

#### Install over an existing v0.4.0 store

A new release name, a new namespace, or a reinstall after `helm uninstall` over a store v0.4.0 wrote is an upgrade from the store's point of view. The objects volume carries `helm.sh/resource-policy: keep`, and the bundled Postgres keeps its volume claim, so both survive `helm uninstall`.

Stop every v0.4.0 process that uses the store. Write `podium-values.yaml` and create the signing Secret as step 1 of [Upgrade with signing on](#upgrade-with-signing-on) describes, with two differences. Skip `helm get values`, because no release exists to read the values from, and set `migration.previousImage` to the image the v0.4.0 registry ran. With signing off, the file carries `signing.mode: none` and `migration.includeUnsigned: false` in place of the signing Secret. Install at zero replicas on this release's image:

```bash
helm install podium ./deploy/helm/podium -f podium-values.yaml --set replicaCount=0
```

Then follow [Upgrade with signing on](#upgrade-with-signing-on) from step 2, with either signing mode. An install at zero replicas starts no registry pod. Adding `--set migration.mode=dry-run` to the install, in place of the separate step, runs step 3's dry run as a `post-install` hook. Take the backup before such an install, and capture its log as step 3 does, with `helm install` in place of `helm upgrade`.

#### Recovering from a failed run

A run Job that fails leaves the completion record unset and the Deployment at zero replicas, and `helm upgrade` exits non-zero. Until a later run succeeds, a serving render starts pods that exit at start.

| Symptom | Cause | Fix |
|:--|:--|:--|
| The run exits with status 3, and its log carries `plan:` lines with `class=body_unavailable` rows and no `rehash:` summary or unsigned-left line. | An object-store outage began after a clean step-3 dry run and changed the plan. | Fix the cause and rerun steps 3 and 4. |
| A rerun of step 3 still lists `class=body_unavailable` rows while the object store's own status reports it healthy. | Object-store reads that do not finish within the migration read timeout, or an object-store fault its status does not report. | Raise `config.migrationObjectReadTimeout`, which sets `PODIUM_MIGRATION_OBJECT_READ_TIMEOUT` (default `30s`) on the Job pod, in `podium-values.yaml`. Otherwise restore the object store or correct its values or Secret. |
| A run whose digest matched exits with status 1. | The run held a row back or failed a write. | With signing on, follow the log's `rehash: N unsigned left; run sign-stored-rows --include-unsigned --dry-run, review it, and pass its plan digest to sign them` line, which names steps 3 and 4. When rows point at the wrong object-store root, correct the object-store values or Secret. |
| The Job runs out of memory or reaches `migration.activeDeadlineSeconds`. | The pass needs more memory or time. | Raise `migration.resources.limits.memory` or the deadline, and rerun steps 3 and 4. |
| Helm stops waiting at `--timeout` while the Job still runs. | The pass takes longer than `--timeout`. | Wait for the Job, as described below. |
| Registry pods exit at their next start after a backup restore that followed step 5. | The restored store lacks the completion record, or on 0.8.0 or later the key migration records. | Hold the release at zero replicas, wait for its pods to be deleted as step 2 of [Upgrade with signing on](#upgrade-with-signing-on) shows, and rerun steps 3 to 5. A restore that keeps the v0.4.0 release instead follows [Rollback](#rollback). |

The command reads object storage only while it builds its plan. It logs the per-row `left at its stored content hash` lines, the `rehash:` summary line, and the unsigned-left line only while it writes. Neither the refused run's log nor the dry run's carries the per-row read error, so neither shows whether a read timed out. Each unavailable read still spends the object-store client's retry budget, so an outage lengthens the refused run by that budget for every object-held row. Each write is a compare-and-swap on the stored hash and signature, and a rerun plans every row again.

When Helm stops waiting while the Job still runs, the Job keeps running. Wait for it with `kubectl wait job/podium-podium-migrate --for=condition=Complete --timeout=6h`. When that wait times out, read `kubectl get job podium-podium-migrate -o jsonpath='{.status.failed}'`: a value of `1` or more means the run failed, and the rows above apply. Run step 5 only after the wait returns `condition met`.

#### Service mesh sidecars

On a service mesh that injects a sidecar into the Job pod, a sidecar that keeps running after the command exits holds the Job open until Helm times out. Native sidecars, on Kubernetes 1.28 or later with the mesh's native-sidecar mode, stop with the main container and need no change.

Otherwise, set the mesh's opt-out in `migration.podAnnotations`, such as `sidecar.istio.io/inject: "false"` or `linkerd.io/inject: disabled`, when the store is reachable without the mesh. Istio reads the `sidecar.istio.io/inject` pod label ahead of the annotation of the same name. When `podLabels` enables injection through that label, set the opt-out label in `migration.podLabels` instead. The Job pod takes `podLabels` and `podAnnotations`, and `migration.podLabels` and `migration.podAnnotations` win over them per key. The chart sets no opt-out by default, because a mesh that enforces mTLS to Postgres or to the object store would then block the Job.

#### Rollback

`helm rollback` after step 4 reinstalls the v0.4.0 binary over rows it cannot read, and the chart cannot block it. Roll back only through the step 2 backup:

1. Stop the registry.
2. Restore Postgres and the object store from that backup.
3. Run `helm rollback podium <revision>` with the v0.4.0 revision noted in step 1.
4. Delete the migrate Job:

```bash
kubectl delete job -l app.kubernetes.io/instance=podium,app.kubernetes.io/component=migrate
```

The hook Job is outside the release manifest, so it also remains after `helm uninstall`, and the same command removes it.

#### GitOps controllers

The chart reads nothing from the cluster, so a controller that renders it with `helm template`, such as Argo CD, renders the manifests `helm upgrade` renders from the same values. Argo CD runs the migrate Job, a Helm `post-install` and `post-upgrade` hook, as a PostSync hook, and applies `before-hook-creation` to it, so each sync that renders the Job replaces the previous one. Run the upgrade as the following value commits, and let each sync finish before the next commit:

1. Commit `replicaCount: 0` with this release's image, the signing Secret, or `signing.mode: none` with `migration.includeUnsigned: false`, and `migration.previousImage`. After the sync, run the `kubectl wait` of step 2 and take the backup.
2. Commit `migration.mode: dry-run`, and capture the Job's log to `dry-run.log` as step 3 does once the Job appears. Review it as step 3 states.
3. Commit `migration.mode: run` and `migration.planDigest: <digest>`, and stream the Job's log to `run.log`.
4. On 0.8.0 or later, commit `migration.mode: layer-keys` without `migration.planDigest`, and stream the Job's log to `layer-keys.log`.
5. Commit the serving values, without `migration.mode` or `migration.planDigest`.

For the dry-run, run, and `layer-keys` commits, run the first line below before pushing the commit, so the capture reads the new Job rather than the previous one. Run the other two lines after pushing it. The run commit writes the log to `run.log`, and the `layer-keys` commit to `layer-keys.log`, in place of `dry-run.log`:

```bash
kubectl delete job podium-podium-migrate --ignore-not-found --wait=true
until kubectl get job podium-podium-migrate >/dev/null 2>&1; do sleep 2; done
kubectl logs -f job/podium-podium-migrate --pod-running-timeout=10m > dry-run.log
```

A sync that repeats a hook reruns the committed step. A repeated dry run writes nothing, and a repeated run after a successful one exits with status 3 and writes nothing, because the recorded completion changes its plan.

An upgrade from 0.7.0 to 0.8.0 runs the `layer-keys` mode of the Job as the value commits of the 0.8.0 [upgrade procedure](#upgrade-procedure) list. An upgrade from v0.4.0 to 0.8.0 or later runs it as commit 4 above.

#### Later upgrades

A later upgrade runs `helm upgrade podium ./deploy/helm/podium -f podium-values.yaml` with the new image tag. No Job renders, and the default rolling update applies, except across a rollback floor of the per-layer keys: an upgrade from 0.7.0 to 0.8.0 scales to zero and runs the migrate Job in the `layer-keys` mode, as [Rollback floor for per-layer keys](#rollback-floor-for-per-layer-keys) describes.

- A release whose changelog names a new stored-value migration follows this procedure again.
- A release whose changelog names a rollback floor rolls with the default rolling update from a version at or above the floor. From a version below the floor, scale the Deployment to zero replicas before the upgrade, and pass neither `--rollback-on-failure` nor `--atomic`. [Rollback floor for the layer credential columns](#rollback-floor-for-the-layer-credential-columns) states the floor for 0.7.0, and [Rollback floor for per-layer keys](#rollback-floor-for-per-layer-keys) the floor for 0.8.0, whose rollback restores the upgrade's backup.

Key rotation runs `sign-stored-rows` on a serving pod with `kubectl exec`, as [Rotating the signing key across replicas](../../signing-and-attestation/registry/delivery-keys#rotate-the-key-across-helm-chart-replicas) shows. A rerun of the migration command after step 5 takes the same route, with a dry run first and its plan digest passed to the run:

```bash
kubectl exec deployment/podium-podium -- /usr/local/bin/podium-server sign-stored-rows --include-unsigned --dry-run
kubectl exec deployment/podium-podium -- /usr/local/bin/podium-server sign-stored-rows --include-unsigned --plan-digest=<digest>
```

Over the migrated store, the rerun rewrites no content hash. `--include-unsigned` attests every unsigned row the reviewed dry run lists, such as a row a failed run held back. Review each row the dry run lists with `signed_by=unsigned` and `sign=true`, and pass the `sha256:` value from its last line as `<digest>`. The run refuses with exit status 3, writing nothing, when its plan differs from the reviewed one. A deployment that set `migration.includeUnsigned=false`, including every deployment with `signing.mode=none`, drops `--include-unsigned` from both commands, and its run then takes `--plan-digest` optionally.

### Upgrade a Docker Compose evaluation stack

Signing off does not exempt the [Docker Compose evaluation stack](../modes/docker-compose#evaluating-with-docker-compose) from the stored-row migration of 0.5.0. Its store is Postgres, which a start does not rewrite, so a stack whose `postgres_data` volume holds rows a v0.4.0 registry wrote is refused at the upgraded registry's first start, as [Stores that need `sign-stored-rows` before a start](../../signing-and-attestation/registry/delivery-keys#content-hash-rewrite) describes.

Upgrade such a stack by stopping the registry, rebuilding its image, running `sign-stored-rows` once through the registry service, and then starting the stack:

```bash
docker compose stop registry
docker compose build registry
docker compose run --rm registry sign-stored-rows --dry-run
docker compose run --rm registry sign-stored-rows --plan-digest=<digest>
docker compose up -d
```

Review the dry run's report before the run, and pass the `sha256:` value from its last line, `dry-run: plan digest <digest> over <K> row(s)`, as `<digest>`. The service environment carries `PODIUM_SIGN: "none"`, so the command rewrites without signing and needs no other setting. A stack started on a new volume holds no manifest row at its first start and records the migration then.

An upgrade of the stack from 0.7.0 to 0.8.0 also runs `docker compose run --rm registry layer-keys migrate` before `docker compose up -d`, and its rollback restores the stack's database, as the 0.8.0 [upgrade procedure](#upgrade-procedure) describes.

### Layers and webhooks registered before 0.5.0

From 0.5.0, each layer request on a multi-tenant registry acts in the tenant the caller's organization selects. Layers and webhooks registered before 0.5.0 need the following changes:

- **Layers.** On a multi-tenant registry, layers that a caller registered before 0.5.0 remain in the default tenant, because the registry previously stored every layer there. The owner registers the layer again from the owning tenant. An admin of the default tenant, such as a bootstrap admin whose organization is `default`, removes the stale row with `podium layer unregister`, because the owner's own requests no longer reach the default tenant.
- **Git webhooks.** On a multi-tenant registry, Git layers registered before 0.5.0 need their webhook re-registered on the source repository with the URL `/v1/ingest/webhook/<tenant-id>/<layer-id>`. This includes the default tenant's layers, whose segment is the default tenant's ID rather than the name `default`. Single-tenant registries keep `/v1/ingest/webhook/<layer-id>`.
- **Outbound webhook receivers.** A `PODIUM_WEBHOOK_STORE_PATH` file written before 0.5.0 keys every receiver under a key that matches no tenant, so after the upgrade those receivers are neither listed nor delivered to. Before upgrading, record each receiver's `url`, `event_filter`, and `debounce` from `GET /v1/webhooks`, and its secret from the store file, because the API returns the secret masked. After upgrading, register each receiver again with `POST /v1/webhooks`, passing the recorded `secret`. A deployment without `PODIUM_WEBHOOK_STORE_PATH` keeps receivers in memory and re-registers them after every restart in any case.
