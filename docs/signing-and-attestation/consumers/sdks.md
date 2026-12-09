---
title: Verification in the SDKs
nav_order: 4
description: "Describes how the Python and TypeScript SDKs verify the registry's delivery signature and, under a consumer attestation policy, author attestations, with the configuration and dependencies each check needs."
---

# Verification in the SDKs

This page describes the delivery check that the Python and TypeScript SDKs run on every response and the author attestation check that each SDK runs under a [consumer attestation policy](attestation-policy). It uses the terms defined in [Signing paths and terms](../in-podium), and [Building custom consumers with the SDK](../../consuming/custom-via-sdk) covers the rest of the SDKs.

---

## Verify deliveries

Both SDKs run the same delivery check that `podium-mcp` and server-source `podium sync` run. For every `load_artifact` response and every `ok` batch item, the SDK performs these steps:

1. It reads `delivery_record` before any other member. The SDKs implement delivery record versions 2, 3, and 4, and every load names version 4. A record whose `delivery_record` names a version above 4, which a registry of a later release serves, raises `RecordVersionUnsupported`, a subclass of `RegistryError` with the code `materialize.record_version_unsupported`. Its message tells the user to update the client, and its `details` carry `served` and `implemented`. A batch item that carries such a record is returned with `status: "error"` and the same error.
2. It recomputes `delivery_hash` from the bytes it received, under every signature policy including `never`, with SHA-384. It refuses a response whose recomputed hash differs, or that carries no `delivery_hash`, with `materialize.content_hash_mismatch`. Each body is checked against the SHA-256 `content_hash` of its link or reference and against the SHA-384 `content_digest`, and a body that does not match either value is refused with the same code. The SDK checks a `manifest_body_url` document during `load_artifact` (`loadArtifact` in TypeScript), before the delivery-hash comparison, and checks each inline batch body when it decodes the response. It checks each large-resource body and each presigned batch reference in `materialize`, after it fetches every such body and before it writes the first file of the artifact.
3. It applies its signature policy to `delivery_signature` with the registry-managed verifier. A version 4 record carries an ML-DSA-87 signature, which the SDK verifies only under the ML-DSA-87 keys of its key set, and a version 2 or version 3 record carries an Ed25519 signature, which it verifies only under the Ed25519 keys. A signature that no key of the record's algorithm verifies is refused with `materialize.signature_invalid`, so a key set that holds no Ed25519 key refuses every version 3 record.

A response loaded from the [workspace overlay](../../deployment/content/layers#workspace-local-overlay) comes from the local filesystem, and the SDK runs no check on it. [Verifying a response](../../reference/http-api#verifying-a-response) states the full procedure.

The SDKs keep no revision marks, so the stale `latest` protection that [Verify deliveries](deliveries#stale-latest-protection) describes applies to `podium-mcp` only.

### Configure the verification key

A verification key is configured when any of the following holds:

- The client is given a key list.
- `PODIUM_SIGNATURE_VERIFY_KEY` is set.
- `PODIUM_SIGN_KEY_PATH` is set.
- A file is present at the default key path, `~/.podium/standalone/registry-signing.key`.

The key-list argument is `verify_keys` in Python and `verifyKeys` in TypeScript. It takes the `PODIUM_SIGNATURE_VERIFY_KEY` syntax: one or more base64 public keys separated by commas, each an Ed25519 key (32 bytes) or an ML-DSA-87 key (2592 bytes), which the SDK tells apart by length. A key list replaces the variable. Without either, the SDK reads the `public:` and `verify:` lines of the key file at `PODIUM_SIGN_KEY_PATH` or at the default path, and checks that a 32-byte ML-DSA-87 seed on its `private:` line derives the `public:` key. A key set that holds an ML-DSA-87 key needs a runtime that verifies ML-DSA-87, as [Verification dependencies](#verification-dependencies) states. During a rotation from Ed25519 to ML-DSA-87, the key list holds both keys, and [Delivery keys](../registry/delivery-keys) gives the procedure.

```python
client = Client(
    registry="https://podium.acme.com",
    verify_signatures="always",
    verify_keys="MCowBQYDK2VwAyEA...",
)
```

### Confirm the setup

The client exposes the resolved policy. A client that holds a key resolves `always`:

```python
print(client.verify_signatures)  # always
```

A load under `always` that fails the check raises a `RegistryError` with the code, as [Verification failures](#verification-failures) lists.

---

## Check author attestations

Both SDKs read policy files in the format of [Consumer attestation policy](attestation-policy), from constructor arguments, the environment, `~/.podium/sync.yaml`, and the workspace `sync.yaml` files. Pass a policy file to the constructor:

```python
client = Client(
    registry="https://podium.acme.com",
    verify_keys="MCowBQYDK2VwAyEA...",
    attestation_policy_file="/home/alice/.podium/acme-policy.json",
)
```

In TypeScript the arguments are `attestationPolicyFile` and `attestationPolicy`. A record that the check refuses under `require` raises its `materialize.attestation_*` code, and under `warn` the client returns the record and emits a warning.

### The Python SDK

The Python client checks author attestations under the consumer trust policy. These checks run on every registry-served record, under every mode, and also when no policy is set:

- Under the well-formed rule, a requested ID with a `..`, `.`, or empty segment, a segment that begins with `.`, a backslash, a control character, an `@`, or a segment that is not a portable name, such as `CON` or `GIT~1`, raises `materialize.request_mismatch` with the constraint `id_form` before any request is sent. A served resource path that breaks the same rule raises the constraint `resource_path`.
- Under the request binding, a record whose `id` differs from the requested ID, or whose version or content hash does not meet the `version` pin as the registry reads it, raises `materialize.request_mismatch`. In `load_artifacts`, an entry that answers no requested ID, or that repeats one, becomes an error item with the constraint `batch_entry`.

When the requested ID resolves to `warn` or `require`, the client also runs the attestation check: it computes the package digest from the record, fetches each referenced bundle from `GET /v1/attestations/{digest}` with its registry credential, and looks for a bundle from a signer of the policy that lists the artifact under that digest. The client keeps each bundle in memory under the token that fetched it and reads it only while it holds that token, because the registry decides per caller whether it serves a bundle. After `finish_login()` or an assignment to `token` installs another token, the client fetches each bundle again under the new token. Under `require` a failure raises the `materialize.attestation_*` code, or becomes an error item in `load_artifacts`. Under `warn` the client returns the record and raises an `AttestationWarning` whose text names the requested ID, the code, and the constraint. A checked record carries the matched digest in `package_digest`.

The client reads its policy from these sources, once, in its constructor:

| Source | Kind | Settings |
|:--|:--|:--|
| Constructor arguments | User | `attestation_policy_file`, a path or a list of paths, and `attestation_policy`, a default mode |
| Environment | User | `PODIUM_ATTESTATION_POLICY_FILE`, `PODIUM_ATTESTATION_POLICY`, and `PODIUM_ATTESTATION_TRUSTED_ROOT_FILE` |
| `~/.podium/sync.yaml` | User | The `defaults.attestation` keys `policy`, `policy_file`, `trusted_root_file`, `root_max_age`, and `overlay` |
| Workspace `.podium/sync.yaml` and `.podium/sync.local.yaml` | Repository | The `defaults.attestation` keys `policy` and `policy_file` |

The client parses the first document of each `sync.yaml` with PyYAML, a dependency of the package, under the scanner rules of the YAML library that `podium sync` uses, and by the rules `podium sync` applies: a key given twice in any mapping of the file refuses it, a YAML anchor (`&name`) or alias (`*name`) anywhere in the file refuses it with the line of the first one, merge keys (`<<`) of inline mappings are followed, plain values resolve as in YAML 1.2 (so `yes` is a string and `0b11` a number), and `~/.podium/sync.yaml` may hold only the keys the `sync.yaml` schema names at the top level and under `defaults`. A file loads for the client when it loads for `podium sync`, except that the client refuses a file nested deeper than 256 levels. A workspace file that does not load stops the constructor only when it lies in the working directory, is no symbolic link, and belongs to the user of the process; the client ignores any other such file, such as one in an ancestor directory, with a `RuntimeWarning` that names it.

A policy file that does not load, a `sync.yaml` whose `defaults.attestation` block does not load, and an invalid `PODIUM_ATTESTATION_MAX_BYTES`, `PODIUM_ATTESTATION_FETCH_TIMEOUT`, or `PODIUM_SIGSTORE_ROOT_MAX_AGE` make the constructor raise `config.attestation_policy_unavailable`. An invalid `PODIUM_LOCK_STALE_AFTER` makes it raise `config.invalid`. The client reads no machine file. `PODIUM_ATTESTATION_FETCH_TIMEOUT` (default 30 seconds) bounds each whole bundle fetch.

Certificate signers need the `podium-sdk[attest]` extra, which installs the Sigstore project's `sigstore` library. The constructor raises `config.attestation_policy_unavailable` when a policy above `none` names a certificate signer and the extra is missing, and when such a signer names an instance without a transparency log, such as `github`, because the library verifies only bundles that carry a log entry. A key-based signer needs only `cryptography`, which verifies ECDSA P-256, ECDSA P-384, and ML-DSA-87 keys; an ML-DSA-87 key needs `cryptography` 48 or later built against OpenSSL 3.5 or later, and on an earlier release the constructor raises `config.signature_provider_unavailable` when a rule above `none` names one. Under the [timestamp option](attestation-policy#timestamp-option) `required`, the client refuses a certificate-signed bundle whose only time is a signed entry timestamp. The library keeps its own copy of the `public-good` trusted root, which it refreshes through TUF, unless `PODIUM_ATTESTATION_TRUSTED_ROOT_FILE` or `trusted_root_file` names one. The client records when TUF last verified the root. When a refresh fails, the client verifies under the cached copy while it is younger than `PODIUM_SIGSTORE_ROOT_MAX_AGE`, or, while that variable is unset, than the `root_max_age` of `~/.podium/sync.yaml` for the rules of the policy file that file names (default `2160h`, and `0` removes the limit), counted from that time, or from the library's release date for the copy the library embeds. An older copy, or one of unknown age, fails the check with `materialize.attestation_root_stale`.

The workspace overlay skips a package whose ID or resource path breaks the well-formed rule, and a package whose ID the user sources resolve to `require`, with a warning, so the registry serves that ID under the check. `overlay: allow` in `~/.podium/sync.yaml` applies every overlay package, and `overlay: deny` applies none.

`materialize()` applies output ownership to its `to` directory, by the rule of [Output ownership](podium-sync#output-ownership). A client whose policy holds a rule above `none` keeps the output record `.podium/outputs.json` under its lock `.podium/outputs.json.lock`, and a client with no policy reads a record that the directory holds. An artifact whose output would replace or join the output that an artifact under another rule of the same or a stricter mode holds raises `materialize.output_conflict` and writes nothing. Each path that `materialize()` writes must stay inside `to` once the symbolic links of its directories resolve, and must not be a symbolic link itself; otherwise it raises `MaterializeError` and writes nothing. Add `.podium/outputs.json.lock` to the `.gitignore` of a directory that a repository tracks.

### The TypeScript SDK

The TypeScript client checks author attestations under the same consumer trust policy that `podium sync` reads, which [Consumer attestation policy](attestation-policy) describes. The client runs these checks on every registry-served record, after the delivery check:

- It refuses a requested ID that is not well formed before it sends the request, and it refuses a record whose ID, version, content hash, or resource paths do not answer the request. These checks run under every mode, with no policy file, and fail with `materialize.request_mismatch`.
- `loadArtifacts` matches each `ok` entry to the request by its `id`. An entry that answers no requested ID, or that repeats one, becomes an error result with the constraint `batch_entry`.
- For an ID whose mode is `warn` or `require`, it computes the package digest from the record, fetches each referenced bundle from `GET /v1/attestations/{digest}` once for each token the client holds, and verifies it. The client keeps each bundle in memory under the token that fetched it, so after `finishLogin()` installs another token it fetches each bundle again under the new token. Under `require` a failure rejects the call with its `materialize.attestation_*` code. Under `warn` the client returns the record and emits the failure through `process.emitWarning` with the type `PodiumAttestationWarning`.

The client reads the policy from every source that sets one:

| Source | Kind | Settings |
|:--|:--|:--|
| Constructor arguments | User | `attestationPolicy` (`none`, `warn`, or `require`) and `attestationPolicyFile` (one path or a list) |
| Environment | User | `PODIUM_ATTESTATION_POLICY` and `PODIUM_ATTESTATION_POLICY_FILE` |
| `~/.podium/sync.yaml` | User | `defaults.attestation.policy`, `policy_file`, `trusted_root_file`, `root_max_age`, and `overlay` |
| Workspace `sync.yaml` and `sync.local.yaml` | Repository | `defaults.attestation.policy` and `policy_file` |

The client loads every policy file before its first registry request. A file that cannot be loaded fails the request with `config.attestation_policy_unavailable`. A policy that holds a rule or a default above `none` needs the optional peer dependencies of the package, `@sigstore/verify` 4.1.4, `@sigstore/bundle` 5.0.1, `@sigstore/protobuf-specs` 0.5.2, and `@sigstore/core` 4.0.2, installed beside it at exactly those releases; the client refuses other releases. A client that leaves every mode at `none` does not load them.

The client verifies the `public-good` instance under the root that `PODIUM_ATTESTATION_TRUSTED_ROOT_FILE` names, then the `trusted_root_file` of `~/.podium/sync.yaml` for the rules of the file it names, or else under the root that the release embeds. It makes no TUF request, so an attestation that a newer log shard holds fails with `materialize.attestation_invalid` until the SDK is upgraded or a variable names a current root. The embedded root expires: once it is older than `PODIUM_SIGSTORE_ROOT_MAX_AGE` (default `2160h`, counted from the release date of the package; `0` removes the limit), or the `root_max_age` of `~/.podium/sync.yaml` for its rules, each check under it fails with `materialize.attestation_root_stale`. A package installed from a checkout rather than from npm carries no release date, so its embedded root counts as expired. A key-based signer, which names a `public_key`, needs no trusted root. The client verifies a key-signed bundle in its own code, ECDSA P-256 and P-384 keys through `node:crypto` and ML-DSA-87 keys through Web Crypto, because `@sigstore/verify` refuses a P-384 key with SHA-384. When a rule above `none` names an ML-DSA-87 key and the runtime is Node 22, the client fails before its first registry request with `config.signature_provider_unavailable`, naming Node 24.15.0 or a later Node 24 release, or Node 26 or later. Under the [timestamp option](attestation-policy#timestamp-option) `required`, the client refuses a certificate-signed bundle whose only time is a signed entry timestamp.

The client reads `sync.yaml` without a YAML library. It reads block and flow forms, quoted keys and values, and merge keys, and refuses a file that holds an anchor, an alias, a tag, a block scalar, or a value that spans lines, or that gives one key twice, with `config.attestation_policy_unavailable`. In `~/.podium/sync.yaml` it also refuses a top-level key other than `defaults`, `listing_budgets`, `profiles`, and `targets`, and an unknown key under `defaults`. A workspace file that fails to load is ignored with a warning unless the workspace is the working directory and the file is the user's own and no symbolic link.

`materialize()` applies output ownership to its destination. Under a policy that holds a rule or a default above `none`, it keeps `.podium/outputs.json` under the destination with the lock `.podium/outputs.json.lock`, and a call whose output another ID under a rule of the same or a stricter mode holds rejects with `materialize.output_conflict` and writes no file. `PODIUM_LOCK_STALE_AFTER` raises the staleness limit of the lock, and the constructor refuses a value that is not a duration of at least `10s` with `config.invalid`.

---

## Reference

### Signature policy

The policy takes `never` or `always`. The SDK resolves it from the first of these sources that is set:

1. The `verify_signatures` argument in Python, or `verifySignatures` in TypeScript.
2. `PODIUM_VERIFY_SIGNATURES`.
3. `defaults.verify_signatures` in `sync.yaml`.
4. The SDK default.

The SDK default is `always` when a verification key is configured, and `never` otherwise. The resolved policy is exposed as `client.verify_signatures` in Python and `client.verifySignatures` in TypeScript.

### Version 2 records

Every single load and every bulk-load item refuses a version 2 delivery record, which a registry before 0.8.0 serves, with `materialize.request_mismatch`, the constraint `delivery_record`, `served: 2`, and `required: 3`, before the SDK reads any other member. A version 3 or version 4 record, which frames the layer, is verified. The SDK has no setting that accepts version 2.

### Verification dependencies

The Python SDK verifies Ed25519 and ML-DSA-87 signatures through the `cryptography` package, which the `podium-sdk[verify]` extra installs. Hash recomputation needs no extra. A client on the standalone registry's machine resolves `always` from the default key file, so it needs the extra. Install the SDK with `pip install 'podium-sdk[verify]'`. The extra admits `cryptography` 42 and later, which verifies Ed25519. An ML-DSA-87 key needs `cryptography` 48 or later built against OpenSSL 3.5 or later; the published wheels of those releases carry such an OpenSSL. Install it with `pip install 'cryptography>=48'`.

The TypeScript SDK computes SHA-256 and SHA-384 and verifies Ed25519 and ML-DSA-87 through the Web Crypto API (`globalThis.crypto.subtle`). It adds no dependency on the Node.js releases its `engines` field names, which are 22.22.2 or later in the 22 line, 24.15.0 or later in the 24 line, or 26 or later. An ML-DSA-87 key needs Node 24.15.0 or a later Node 24 release, or Node 26 or later, because Node 22 has no ML-DSA-87 in Web Crypto. Node 24 marks the algorithm experimental and prints an `ExperimentalWarning` once per process, the first time a client with an ML-DSA-87 key resolves its key set.

When the resolved key set holds an ML-DSA-87 key, the client checks that its runtime verifies ML-DSA-87 signatures under a context string. It exercises the algorithm rather than reading a version number. A runtime that fails the check makes the client fail with `config.signature_provider_unavailable`, and the message names the runtime requirement. A key set of Ed25519 keys alone needs no ML-DSA-87 support, so an Ed25519 deployment keeps working on Node 22 and on `cryptography` releases before 48.

A registry generates an ML-DSA-87 key when no key file exists at its first start, and a client on the registry's machine reads that key file by default. A default single-node install therefore needs the ML-DSA-87 runtime above: Node 24.15.0 or later, or `cryptography` 48 or later. To run the client on Node 22 or on an earlier `cryptography`, create an Ed25519 key file with `podium admin signing-key generate --algorithm ed25519` before the registry's first start, as [Generate a key](../registry/delivery-keys#generate-a-key) describes.

### Cryptography profile

Under `PODIUM_CRYPTO_PROFILE=cnsa2`, a client whose policy is above `never` refuses an Ed25519 key in its key set with `config.crypto_profile_violation` when it resolves the set, and a version 3 delivery record with `materialize.crypto_profile_violation` and the surface `signing`, before it checks the signature, unless `PODIUM_CRYPTO_EXCEPTIONS` names `signing`. A registry serves version 4 once its signing key is ML-DSA-87. A policy file that names a signer the profile refuses fails the client where it loads its policy, and a bundle that the profile keeps from meeting a requirement fails the check with `materialize.crypto_profile_violation` and the surface `attestation`, a warning under `warn`. [Cryptography profile](../../consuming/custom-via-sdk#cryptography-profile) lists every rule the SDKs apply under the profile.

### Policy resolution

The SDK resolves the policy and the key set once, before its first registry request:

- The Python client resolves in its constructor, including `Client.from_env()`.
- The TypeScript client resolves in `Client.fromEnv()`. A directly constructed client resolves before the first method call that sends a registry request, so `new Client(...)` reads no file.

When the policy is `always` and no usable key resolves, the client fails with `config.signature_provider_unavailable` before any request. The Python constructor raises, and in TypeScript `fromEnv()` or the first registry call rejects. The Python client fails the same way when the policy is `always` and the `podium-sdk[verify]` extra is not installed, and the error names the extra. Either client also fails the same way when its key set holds an ML-DSA-87 key and its runtime does not verify ML-DSA-87, and the error names the runtime requirement.

### Verification failures

| Operation | Result of a failed check |
|:--|:--|
| `load_artifact` | Raises a `RegistryError` that carries the error code. |
| `load_artifacts` item | The item is returned with `status: "error"` and the code. The other items load. |
| `materialize()` | Fetches every large resource and checks each against its link's `content_hash` and, for a version 3 or version 4 record, its `content_digest`. When any check fails with `materialize.content_hash_mismatch`, it writes no file of the artifact. |
