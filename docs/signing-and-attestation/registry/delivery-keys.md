---
title: Delivery signing keys
nav_order: 1
description: "Describes the Ed25519 or ML-DSA-87 key with which the registry signs stored versions and deliveries, and how to generate, distribute, back up, rotate, and recover it, move it to ML-DSA-87, and re-sign stored rows."
---

# Delivery signing keys

The registry signs every version it stores and every record it serves with one key, an Ed25519 key or an ML-DSA-87 key, and this page covers generating, distributing, backing up, rotating, and recovering that key, and moving it from Ed25519 to ML-DSA-87. [Signing paths and terms](../in-podium#the-delivery-path) describes where the key sits on the delivery path, and [Verify deliveries](../consumers/deliveries) covers the consumer side.

---

## Registry signatures

Signing is on by default. `PODIUM_SIGN=none`, or `podium serve --sign none` for one process, turns it off, and the consumers of such a registry set `PODIUM_VERIFY_SIGNATURES=never`.

The registry uses the signing key at ingest and when it serves an artifact:

- At ingest, the registry signs each artifact version it stores. An Ed25519 key signs the version's SHA-256 content hash, and an ML-DSA-87 key signs its SHA-384 content digest. The signature envelope is stored with the row.
- Before it serves a stored row's content, the registry admits the row: it recomputes the content hash and the content digest from the stored bytes and verifies the stored signature under its verification key set, each key over the digest its algorithm signs. It refuses a row with no signature with `materialize.signature_missing`, and a row whose signature does not verify under any key of the set with `materialize.signature_invalid`. It then signs the delivery hash of the response. Consumers verify that delivery signature. The algorithm of the signing key decides the delivery record version the registry serves, as [Key algorithms](#key-algorithms) describes. [Tamper checks](../../deployment/operations/security-review#tamper-checks) lists what admission checks and which requests skip it.

Each envelope names its key in a `key_id` field: the lowercase hex of the first 8 bytes of the SHA-256 digest of the public key.

---

## Set up the key

A single-node registry needs no setup step: it writes its key on the first run, and its consumers on the same host and account read it. The steps below cover every other deployment.

### Key algorithms

A registry key is an Ed25519 key or an ML-DSA-87 key (FIPS 204). The key file and `PODIUM_SIGNATURE_VERIFY_KEY` carry each key as base64 with no algorithm name, and every reader tells the algorithm from the decoded length:

| Algorithm | Public key | Private value on the `private:` line | Signature |
|:--|:--|:--|:--|
| Ed25519 | 32 bytes (44 base64 characters) | the 64-byte private key | 64 bytes |
| ML-DSA-87 | 2592 bytes (3456 base64 characters) | the 32-byte seed from which the key pair derives | 4627 bytes |

The algorithm of the signing key decides three things:

- **The stored-row message.** An Ed25519 key signs a row's SHA-256 content hash, and an ML-DSA-87 key signs its SHA-384 content digest.
- **The delivery record version.** A registry whose signing key is ML-DSA-87 serves delivery record version 4 to every request, whatever version the request names. Version 4 carries an ML-DSA-87 delivery signature. A registry whose signing key is Ed25519 serves version 3 to every request. A consumer release that implements only version 3 refuses every version 4 record with `materialize.record_version_unsupported` and a message that tells the user to update the client.
- **The startup warning.** A registry that signs under an Ed25519 key logs a warning at start, as a line of its [posture table](../../reference/configuration#posture), that names the key's `key_id` and the rotation to ML-DSA-87. Under `PODIUM_CRYPTO_PROFILE=cnsa2` such a key refuses the start with `config.crypto_profile_violation` unless `PODIUM_CRYPTO_EXCEPTIONS` names `signing`. The rotation is optional, and [Rotate the key to ML-DSA-87](#rotate-the-key-to-ml-dsa-87) gives its steps.

An ML-DSA-87 signature carries a context string that names its purpose, so a signature made for one purpose verifies for no other: `podium/artifact/v1` for a stored-row signature and for the envelopes of `podium sign` and `podium verify`, and `podium/delivery/v1` for a delivery signature. An Ed25519 signature carries no context.

An ML-DSA-87 seed has the length of an Ed25519 public key. A seed pasted into `PODIUM_SIGNATURE_VERIFY_KEY` or onto a `verify:` line in place of the public key reads as an Ed25519 key and verifies no signature, so every load fails with `materialize.signature_invalid`. Give consumers the `public:` line, or the first line that `podium admin signing-key generate` or `rotate` prints.

The audit anchor key is a separate key file that also holds an Ed25519 key or an ML-DSA-87 key. An ML-DSA-87 anchor signature carries the context string `podium/audit-anchor/v1`. [Replace the anchor key](../../deployment/operations/observability#replace-the-anchor-key) and [Verify an anchor with OpenSSL](../../deployment/operations/observability#verify-an-anchor-with-openssl) cover it.

### The key file

The registry reads its signing material from the file at `PODIUM_SIGN_KEY_PATH`, which defaults to `~/.podium/standalone/registry-signing.key`. The file holds these lines:

- A `private:` line and a `public:` line carry the signing keypair. The `private:` line holds an Ed25519 private key or an ML-DSA-87 seed, and its key must derive the `public:` line.
- Zero or more `verify:` lines each carry a base64 public key, Ed25519 or ML-DSA-87, that is trusted for verification only.

The `public:` key and the `verify:` keys form the registry's verification key set. The registry signs every new envelope under the `private:` key and admits a stored row whose signature verifies under any key of the set. A rotation that keeps the retired public key on a `verify:` line therefore keeps every row the retired key signed loadable.

The registry loads the key file once, at start. A change to the file takes effect at the next restart.

A consumer accepts a delivery signature under any key of its own set. It reads the set from `PODIUM_SIGNATURE_VERIFY_KEY`, as one key or a comma-separated list, or, when that variable is unset, from the `public:` line and every `verify:` line of the key file at `PODIUM_SIGN_KEY_PATH`.

### Generate a key

A single-node registry writes `~/.podium/standalone/registry-signing.key` on its first run, unless signing is off. A key that a registry generates at start is an ML-DSA-87 key, so a new registry serves delivery record version 4 from its first start. A registry start generates a key at `PODIUM_SIGN_KEY_PATH` whenever no file exists there, except in the cases that [Signing failures](#signing-failures) lists, where a generated key would leave stored rows unverifiable.

To create a key file ahead of the first start, run `podium admin signing-key generate --key-file <path>`. The command writes only the file `--key-file` names, with mode `0600`, and refuses to replace an existing file. Its first line is the new verification key set. `--algorithm ed25519` or `--algorithm ml-dsa-87` selects the key's algorithm, and the default is `ml-dsa-87`.

An ML-DSA-87 key suits a registry whose every consumer runs a release that implements delivery record version 4, and whose SDK consumers run on a runtime that verifies ML-DSA-87, as [Rotate the key to ML-DSA-87](#rotate-the-key-to-ml-dsa-87) step 1 describes. A consumer of an earlier release refuses every version 4 record with `materialize.record_version_unsupported`, and an SDK on Node 22 or on `cryptography` earlier than 48 refuses the key with `config.signature_provider_unavailable`. An SDK on the registry's host reads the key file by default, so the requirement applies to a default single-node install as well. For a registry with such consumers, create an Ed25519 key file before the first start and rotate to ML-DSA-87 once the consumers move:

```bash
podium admin signing-key generate --key-file ~/.podium/standalone/registry-signing.key --algorithm ed25519
```

A Helm chart deployment mounts an operator-supplied key from a Secret, so every replica signs under the same key. [Deploy the registry](../../deployment/modes/clustered#2-deploy-the-registry) gives the commands that generate the key and create the Secret.

When signing is on and `PODIUM_SIGN_KEY_PATH` is unset, the registry refuses to start unless its store is the SQLite store beside the default key. [The registry refuses to start because the signing key would be generated under the process's home](#the-registry-refuses-to-start-because-the-signing-key-would-be-generated-under-the-processs-home) describes that refusal.

### Distribute the verification key set

Every consumer that verifies signatures needs the registry's verification key set:

- A consumer on the registry's host, under the same user account, reads the key file itself and needs no setting.
- Every other consumer sets `PODIUM_SIGNATURE_VERIFY_KEY` to the registry's public key, the base64 text after the `public:` prefix of the key file. [Deploy the registry](../../deployment/modes/clustered#2-deploy-the-registry) shows the command that extracts it.
- During a rotation, `PODIUM_SIGNATURE_VERIFY_KEY` holds a comma-separated list, as the rotation procedures below state.

A consumer of a registry that runs with `PODIUM_SIGN=none` sets `PODIUM_VERIFY_SIGNATURES=never`. [Carry the signing key](../../deployment/modes/migrating#carry-the-signing-key) describes how to take the key along when a registry moves to another deployment mode.

### Back up the key

Back up the key file together with the store it signs, and back up the rotated file after each rotation. Once the key is lost, the registry refuses every row the key signed, to every reader and under any consumer policy, until the key or its public half is restored. [Backup and restore](../../deployment/operations/backup-restore#what-to-back-up) lists the key with the rest of what a deployment backs up, and [Lost signing key](#lost-signing-key) gives the repair.

### Confirm the setup

Run `podium verify` for any artifact from a consumer machine with the consumer's settings. The command reads the registry from `--registry` or `PODIUM_REGISTRY`:

```bash
podium verify --registry https://podium.acme.com finance/close-books
```

The command writes `verify ok` on standard error when the served record reproduces its delivery hash, the delivery signature verifies under the consumer's key set, the request binding passes, and the consumer attestation policy does not refuse the record under `require`. A consumer that lacks the key the registry signs under fails with `materialize.signature_invalid`, and one with no key at all fails with `config.signature_provider_unavailable`. [Signing failures](#signing-failures) gives the fix for each.

---

## Rotate the signing key

A rotation replaces the signing keypair and keeps the previous public key on a `verify:` line, so the rows the previous key signed stay loadable while `sign-stored-rows` re-signs them. Each consumer must trust the new key before the registry signs under it, because a registry process signs under a rotated key from its first response after the restart.

### Rotate the key of a single registry process

1. Generate the new key: run `podium admin signing-key rotate --key-file <path>` against the key file the registry reads.
   - The command reads no environment variable and no default path, so `--key-file` is required.
   - It writes a new signing keypair and moves the previous public key, and every previous `verify:` key, onto `verify:` lines.
   - The new key has the algorithm of the key it replaces, unless `--algorithm ed25519` or `--algorithm ml-dsa-87` names another. The command writes a warning on standard error when the new key is an Ed25519 key. A rotation to ML-DSA-87 adds the steps of [Rotate the key to ML-DSA-87](#rotate-the-key-to-ml-dsa-87).
   - It prints the new verification key set on its first line as a comma-separated list, signing key first. One `key_id=<hex> role=signing` or `key_id=<hex> role=verify` line per key follows.
   - The running registry keeps signing under the previous key, because it loads the key file only at start.
2. Set every consumer's `PODIUM_SIGNATURE_VERIFY_KEY` to the printed list, so each consumer holds the new key before the registry signs under it. A consumer that reads the key file itself resolves its set only when it starts. Restart each such consumer after step 1 and before step 3, so it reads the new `public:` line and the retired key's `verify:` line before the registry signs under the new key.
3. Restart the registry. It signs under the new key from its first response and admits every row the previous key signed.
4. Re-sign the stored rows: run `sign-stored-rows` against the registry's configuration, as `podium admin sign-stored-rows` on a standalone host, or as `podium-server sign-stored-rows` where only the server binary is installed.
   - It re-signs under the new key every stored row that a `verify:` key verifies and whose stored bytes reproduce its stored hash.
   - It prints `rehash: verify key <key_id>: <n> row(s) still signed under it` for each verification-only key.
   - The run may take `--plan-digest=<digest>` from a preceding `sign-stored-rows --dry-run`, which binds it to the reviewed plan. The digest is optional here, because the run passes no `--include-unsigned`. [The `sign-stored-rows` command](#the-sign-stored-rows-command) describes the command.
5. For each consumer that runs with `PODIUM_CACHE_MODE=offline-only`, keep the retired key in its set, or clear its cache directory and refill the cache in `always-revalidate` or `offline-first`, before the retired key leaves that consumer's set. An `offline-only` consumer never calls the registry, so it refuses a cached delivery signature made under a key it no longer trusts with `materialize.signature_invalid`. A consumer in `always-revalidate` or `offline-first` treats such a record as a cache miss and refetches it, so its cache needs no clear. [Cached records after a key rotation](../consumers/deliveries#cached-records-after-a-key-rotation) describes the consumer side.
6. Remove the retired key only after a run of `sign-stored-rows` that exits 0 reports `0 row(s) still signed under it` for its `key_id`. A run that exits non-zero leaves that count incomplete, so repair what its log names and run it again. Then delete the retired key's `verify:` line from the key file, restart the registry, and remove the key from every consumer's set. A row still signed under a key that has left the registry's set is refused with `materialize.signature_invalid`.

### Rotate the key across several registry processes

A deployment that runs more than one registry process adds the new public key to every process's set before any process signs under it:

1. Run `podium admin signing-key rotate --key-file <path> --staged-out <staged>`. Besides the rotated file, the command writes a staged file: the previous key file plus a `verify:` line for the new key.
2. Deploy the staged file to every process and restart each.
3. Set every consumer's `PODIUM_SIGNATURE_VERIFY_KEY` to the list the rotate command prints, as step 2 of the single-process procedure states, before the rotated file reaches any process.
4. Deploy the rotated file and restart each process.
5. Follow steps 4 through 6 of the single-process procedure.

### Rotate the key across Helm chart replicas

On a Helm chart deployment, the procedure for several processes changes the chart's Secret twice. The commands assume the release `podium` and the Secret `podium-signing-key`.

1. Copy the current key file out of the Secret into a scratch directory, with `kubectl get secret podium-signing-key -o jsonpath='{.data.registry-signing\.key}' | base64 -d`, and write it with mode `0600`.
2. Run `podium admin signing-key rotate --key-file <copy> --staged-out <staged>`. The staged file is the previous key file plus a `verify:` line for the new key. The copy becomes the rotated file: the new signing key plus a `verify:` line for each previous key. Add the new key to every consumer's `PODIUM_SIGNATURE_VERIFY_KEY`, for example as the comma-separated list the command prints on its first line.
3. Replace the Secret's content with the staged file, with `kubectl create secret generic podium-signing-key --from-file=registry-signing.key=<staged> --dry-run=client -o yaml | kubectl apply -f -`. Restart the Deployment with `kubectl rollout restart deployment/podium-podium`, and wait for the restart to finish with `kubectl rollout status deployment/podium-podium`. Every replica still signs under the previous key and now trusts the new one. Start step 4 only after the rollout status command returns, because a pod from before the restart does not trust the new key and refuses the rows a pod signing under it ingests.
4. Replace the Secret's content with the rotated file, restart the Deployment again with `kubectl rollout restart deployment/podium-podium`, and wait with `kubectl rollout status deployment/podium-podium`. Every replica now signs under the new key and trusts the previous one. Start step 5 only after the rollout status command returns, because a pod from before this restart still signs under the previous key, and a row it signs after a step 5 run is not counted by that run.
5. Run `kubectl exec deployment/podium-podium -- /usr/local/bin/podium-server sign-stored-rows`, which re-signs the stored rows under the new key while the replicas serve. The command may take `--plan-digest=<digest>` from a preceding `sign-stored-rows --dry-run` run, which binds the run to the reviewed plan and refuses it with exit status 3, writing nothing, when the plan changed. The digest is optional here, because the run passes no `--include-unsigned`.
6. Prepare each consumer that runs with `PODIUM_CACHE_MODE=offline-only`, as step 5 of the single-process procedure states.
7. Remove the previous key only after a run of step 5 that exits 0 reports `0 row(s) still signed under it` for its `key_id`. Delete its `verify:` line from the key file, replace the Secret's content, restart the Deployment with `kubectl rollout restart deployment/podium-podium`, wait with `kubectl rollout status deployment/podium-podium`, and remove the key from every consumer's set.

Back up the rotated file, and delete the scratch copies once the Secret holds it.

### Rotate the key to ML-DSA-87

The rotation from an Ed25519 key to an ML-DSA-87 key follows the procedure above that matches the deployment, single process, several processes, or Helm chart replicas, with `--algorithm ml-dsa-87` on the rotate command. It also changes the delivery record version the registry serves, from version 3 to version 4, which adds these steps:

1. Upgrade every registry process and every consumer to a release that implements delivery record version 4, whatever its verification policy. Include CI jobs and administrators' CLIs, because a consumer that implements only version 3 refuses every version 4 record under every policy, `PODIUM_VERIFY_SIGNATURES=never` included. Run each consumer that verifies deliveries on a runtime that provides ML-DSA-87 verification: Node 24.15.0 or later for the TypeScript SDK, and `cryptography` 48 or later with OpenSSL 3.5 or later for the Python SDK.
2. Back up the key file and the store.
3. Run `podium admin signing-key rotate --key-file <path> --algorithm ml-dsa-87`, with `--staged-out <staged>` across several processes. The Ed25519 key moves to a `verify:` line, so stored-row admission keeps admitting the rows it signed. Give every consumer the printed key set.
4. Restart every registry process with the rotated file, in the rollouts the deployment's procedure states. Each process signs under the ML-DSA-87 key and serves version 4 from its first response after the restart.
5. Run `sign-stored-rows`. It re-signs every stored row under the ML-DSA-87 key, over the row's content digest.
6. Remove the Ed25519 key from each consumer's set once step 4 has completed on every process. This step does not wait for step 5, because consumers verify only delivery signatures. A consumer in `offline-only` mode first empties its content cache, or loads every cached artifact once, as step 5 of the single-process procedure states.
7. When `sign-stored-rows` reports `0 row(s) still signed under it` for the Ed25519 `key_id`, delete the Ed25519 `verify:` line from the key file and restart the registry.

A consumer verifies a version 4 delivery signature only under the ML-DSA-87 keys of its set and a version 3 delivery signature only under its Ed25519 keys. A consumer that holds no Ed25519 key therefore refuses every version 3 record, and removing the Ed25519 key in step 6 is what closes the downgrade: until then, a party that can forge Ed25519 signatures can present a version 3 record that the consumer accepts. Keep the steps between 3 and 7 short.

`PODIUM_CLIENT_MIN_VERSIONS` refuses clients older than a release on every request, including requests that carry no delivery record. To refuse the releases that implement only version 3 once the registry serves version 4, set it in the restart of step 4.

Each ML-DSA-87 signature adds about 6.2 KB to a response, a batch entry, or a stored row, so a batch of 100 entries grows by about 617 KB.

A rotation back to Ed25519 follows the same steps with `--algorithm ed25519`, and the registry serves version 3 again after its restart.

### Compromised keys

A `verify:` line trusts every envelope its key made, including an envelope made after the key was compromised. `sign-stored-rows` also re-signs a row such a key verifies under the current signing key. Remove a compromised key from every set at once, with no `verify:` line kept for it, and restore the rows it signed from a backup or re-ingest them at a new version.

---

## Lost signing key

The effect of a lost key file depends on whether the store records that the rewrite of stored content hashes for the current release has completed:

- Before the rewrite has completed, a start with the key file missing is refused when the store holds signed rows. The error says that `PODIUM_SIGN_KEY_PATH` names no file and asks for the key that signed the stored rows.
- After the rewrite has completed, a start with the key file missing generates a fresh keypair, an ML-DSA-87 key whatever the algorithm of the lost key, signs new ingests under it, serves delivery record version 4, and logs nothing about the retired key. A consumer that cannot read version 4 or verify ML-DSA-87 then fails every load, as [Generate a key](#generate-a-key) describes. The registry then refuses every row the retired key signed with `materialize.signature_invalid`, to every reader and under any consumer policy. Setting `PODIUM_VERIFY_SIGNATURES=never` on a consumer does not make those rows load.

To repair from a backup, stop the registry, restore the key file, and start the registry again. The restored file leaves every row that the fresh key signed in the meantime refused. To admit those rows too, list the fresh key's public half on a `verify:` line of the restored file and restart the registry.

When no backup exists but the lost key's public half survives, for example in a consumer's `PODIUM_SIGNATURE_VERIFY_KEY`, list it on a `verify:` line of the key file the registry now holds and restart the registry, which admits those rows. Then run `sign-stored-rows`, which re-signs them under the current key, so the `verify:` line can be removed as step 6 of [Rotate the key of a single registry process](#rotate-the-key-of-a-single-registry-process) states.

Where no copy of the public half survives, ingest a new version of each affected artifact.

When the store holds no record that the rewrite has completed, `sign-stored-rows` performs that rewrite, so it must run only while no registry process on the previous release serves the store. [Running beside a serving registry](#running-beside-a-serving-registry) states the condition.

---

## Signing failures

[Lost signing key](#lost-signing-key) covers a lost key file.

### `podium-mcp` refuses to start with `config.signature_provider_unavailable`

Under a policy above `never`, the bridge resolves its verification material once at start. It reads `PODIUM_SIGNATURE_VERIFY_KEY` or, when that variable is unset, the `public:` line and every `verify:` line of the registry key file at `PODIUM_SIGN_KEY_PATH` (default `~/.podium/standalone/registry-signing.key`).

- **Cause.** The usual cause is a missing key: a consumer runs on a machine other than the registry's and has no `PODIUM_SIGNATURE_VERIFY_KEY`. A `PODIUM_SIGNATURE_VERIFY_KEY` with an entry that is empty or does not decode, and `PODIUM_SIGNATURE_PROVIDER=noop`, refuse the start the same way.
- **Fix.** Supply the key set, or set `PODIUM_VERIFY_SIGNATURES=never` against a registry that does not sign.

A bridge whose set lacks the key the registry signs under starts, and it refuses each load with `materialize.signature_invalid`.

### Loads fail with `materialize.signature_missing`

- **Cause.** The served artifact carries no signature and the policy is `always`. Either the registry runs with `PODIUM_SIGN=none`, or it stored the row unsigned before signing was on, in which case the registry itself refuses the row.
- **Fix for an unsigned registry.** Set `PODIUM_VERIFY_SIGNATURES=never` on its consumers.
- **Fix for rows stored before signing.** Run `sign-stored-rows --include-unsigned --dry-run` and review the rows it lists. Then run `sign-stored-rows --include-unsigned --plan-digest=<digest>` with the digest on its last line, as [Signing unsigned rows](#signing-unsigned-rows) states. Alternatively, ingest a new version of the artifact.

A load the signature check refuses records no local `artifact.loaded` event. A load whose inline-resource decode or large-resource fetch fails records none either, so an object-storage outage leaves the local stream silent for every large-resource load. A load the sandbox or runtime gate refuses still records one.

### Mismatched key file

- **Cause.** The registry's key file holds a different key from the one that signed the stored rows.
- **Fix on the SQLite store in the key file's directory.** The start is not refused. The first start's rewrite of stored content hashes leaves every such row at its stored hash, with one log line per row classified `signature_unverified`. Restoring the right key alone does not repair a row still at the previous content hash. List the public half of the key that signed the rows on a `verify:` line of the key file, restart the registry, and run `sign-stored-rows`. It moves each such row to the new content hash and re-signs it under the current key.
- **Fix on any other store.** The start is refused as [Content hash rewrite](#content-hash-rewrite) describes, and the `sign-stored-rows` dry run classifies such rows `signature_unverified`. List the signing key's public half on a `verify:` line of the key file, run the dry run, and run `sign-stored-rows` with its `--plan-digest`, repeating the dry run's `--include-unsigned` setting.
- **Fix from a backup.** On the SQLite store in the key file's directory, restoring the backup the upgrade procedure takes and starting with the key that signed the rows also repairs them, at the cost of every write made since that backup. On any other store, the restored store holds no completion record, in either signing mode. Its start is then refused until a `sign-stored-rows` dry run and a run with its `--plan-digest`, under that key, record completion.

Ingest a new version of each affected artifact only where no copy of that key's public half survives.

### The registry refuses to start because the signing key would be generated under the process's home

- **Cause.** Signing is on, `PODIUM_SIGN_KEY_PATH` is unset, and the store is not the SQLite store beside the default key. The error names `PODIUM_SIGN_KEY_PATH` and `PODIUM_SIGN=none`, and says the key would be generated under the process's home, outside the directory that holds the store. It fires whether or not the store holds a signed row.
- **Fix.** Set `PODIUM_SIGN_KEY_PATH` to a file on the store's persistent storage, or set `PODIUM_SIGN=none`. With `PODIUM_SIGN=none`, a store that holds rows and no completion record is then refused as [Content hash rewrite](#content-hash-rewrite) describes, and its repair is `sign-stored-rows`.

The published container image run with its default store keeps the key and the store in the same directory, so it starts.

Two other refusals name `PODIUM_SIGN_KEY_PATH` and mean that the store holds signed rows. One says the rows need their content hash rewritten while no signer is configured. The other says `PODIUM_SIGN_KEY_PATH` names no file. The first comes from a start only over the SQLite store in the key file's directory, and otherwise from `sign-stored-rows` and its dry run. Each calls for the key that signed those rows.

### The registry refuses to start and names `sign-stored-rows`

- **Cause.** The store holds manifest rows and no record that the rewrite of stored content hashes has completed, and the store is one that a start does not rewrite. [Content hash rewrite](#content-hash-rewrite) states the rule and what the refused start leaves behind.
- **Precedence.** When the key-persistence refusal above, or the refusal for a signing key that did not exist before the start, also applies, the start reports that refusal first.

Repair the store as follows:

1. Stop every registry process on the previous release.
2. With signing on, when no file exists at the key location, create it with `podium admin signing-key generate --key-file <path>`. Neither the refused start nor `sign-stored-rows` generates a key.
3. Run `sign-stored-rows --dry-run` and review its report. With signing on, add `--include-unsigned` to attest the unsigned rows. With signing off, run it with `PODIUM_SIGN=none` in its environment, because `podium serve --sign none` sets the mode only for its own process.
4. Run `sign-stored-rows` with `--plan-digest` set to the digest on the report's last line, with the same `--include-unsigned` setting and environment.
5. Start the registry again.

On a Helm chart deployment, the migrate Job runs both commands, as [Upgrading the chart from v0.4.0](../../deployment/operations/upgrade-notes#upgrading-the-chart-from-v040) shows.

### The registry logs that its signing key is an Ed25519 key

- **Cause.** The registry signs under an Ed25519 key. The `posture: WARNING: signing:` line names the key's `key_id` and is a warning: the registry starts and serves delivery record version 3.
- **Fix.** None is needed to keep serving. To move to ML-DSA-87, follow [Rotate the key to ML-DSA-87](#rotate-the-key-to-ml-dsa-87).

### A process of an earlier release refuses the key file or the key set

An ML-DSA-87 key read by a 0.8.0 process is refused with a message that names byte lengths rather than an algorithm:

| Message | Where it appears |
|:--|:--|
| `public key is 2592 bytes, want 32` | an ML-DSA-87 public key on a `public:` or `verify:` line, or in `PODIUM_SIGNATURE_VERIFY_KEY` |
| `private key is 32 bytes, want 64` | an ML-DSA-87 seed on the `private:` line |

- **Cause.** The process runs a release that reads only Ed25519 keys.
- **Fix.** Upgrade the process to a release that reads ML-DSA-87 keys. Do not set `PODIUM_VERIFY_SIGNATURES=never` to get past the refusal: the same release also refuses every version 4 record that an ML-DSA-87 registry serves.

### Loads fail with `materialize.record_version_unsupported` after a rotation to ML-DSA-87

- **Cause.** The registry signs under an ML-DSA-87 key and serves delivery record version 4, and the consumer runs a release that implements only version 3. The message says `The registry served delivery record version 4, which this release of the Podium client does not implement; update the client.`
- **Fix.** Upgrade the consumer. No verification policy changes the refusal.

### Loads fail with `materialize.signature_invalid` after a rotation to ML-DSA-87

- **Cause.** The consumer's key set holds no ML-DSA-87 key, so it cannot verify the version 4 delivery signature, or it holds only the ML-DSA-87 key while a process still serves version 3 under the Ed25519 key. A consumer verifies a version 4 signature only under its ML-DSA-87 keys and a version 3 signature only under its Ed25519 keys. A consumer that holds an ML-DSA-87 seed in place of the public key fails the same way.
- **Fix.** Give the consumer the key set that `rotate` printed, and remove the Ed25519 key only after every process signs under the ML-DSA-87 key, as [Rotate the key to ML-DSA-87](#rotate-the-key-to-ml-dsa-87) step 6 states.

### The registry or `sign-stored-rows` refuses with `config.signature_provider_unavailable`, naming the key file

- **Cause.** The key file has no `private:` line or no `public:` line, one of its lines does not decode, or its `public:` line is not the public half of its `private:` line.
- **Fix.** Restore the file from the backup, or repair the line the message names.

---

## Reference

### The `sign-stored-rows` command

`sign-stored-rows` runs as `podium-server sign-stored-rows` or `podium admin sign-stored-rows`. It reads the configuration a registry start reads, opens the same store and object storage, rewrites and signs stored rows, binds no listen address, and exits. It never generates a key.

The command has these uses:

- It re-signs rows under the current key after a rotation or a key repair. An Ed25519 key signs each row's content hash, and an ML-DSA-87 key signs the content digest of the row's stored bytes, so the command reads every row's bodies before it signs under an ML-DSA-87 key.
- It performs a release's rewrite of stored content hashes for every store that a registry start does not rewrite itself, as [Content hash rewrite](#content-hash-rewrite) describes.

#### Content hash rewrite

A release that changes how the content hash is computed rewrites every stored row once and records in the store that the rewrite has completed. Later starts find the record and skip the rewrite.

Two kinds of store run the rewrite at their first start and record its completion there:

- The SQLite store in the directory of the signing key file, which is the default single-node layout. The key file is at `PODIUM_SIGN_KEY_PATH`, or at the default key location when that variable is unset. The key file need not exist for the store to sit in that directory. With signing off, a default key location that cannot be resolved places the store outside that directory.
- A store that holds no manifest row.

The registry refuses to start over any other store that holds manifest rows, a soft-deleted row included, until `sign-stored-rows` records the rewrite. The refusal applies whether signing is on or off. The refused start applies the additive schema and seeds the default tenant and the bootstrap grants. It rewrites no manifest row, signs no row, loads or generates no signing key, and records no completion, so the next start with the same configuration is refused the same way. Its error names the store, one stored row, the key location, and `sign-stored-rows`. [The registry refuses to start and names `sign-stored-rows`](#the-registry-refuses-to-start-and-names-sign-stored-rows) gives the repair, and a Helm chart deployment runs it through the migrate Job that [Upgrading the chart from v0.4.0](../../deployment/operations/upgrade-notes#upgrading-the-chart-from-v040) describes.

#### Refusals

- **Signing on.** The command refuses with `config.signature_provider_unavailable`, writing nothing, when the key file at `PODIUM_SIGN_KEY_PATH` is absent. A key file with no `private:` or `public:` line, a line that does not decode, or a `public:` line that is not the public half of the `private:` line refuses it with the same code.
- **Signing off (`PODIUM_SIGN=none`).** The command rewrites without signing and signs no row. It refuses `--include-unsigned` given with `--dry-run` or `--plan-digest` with `config.signature_provider_unavailable`, writing nothing. `--include-unsigned` given alone stays a usage error.
- **Unpersisted key.** The command is subject to the refusal for a signing key that is not persisted with the store, as a registry start is.

#### Running beside a serving registry

When the store records that the rewrite of stored content hashes has completed, the command may run while registry processes on the current release serve the store. Each write replaces a row only when the row's stored content hash and stored signature are still the ones the command read.

When that record is absent, the command performs the rewrite in place of the first start and records its completion. It must then run only while no registry process on the previous release serves the store. The command binds nothing and cannot detect such a process, so stop every one before it runs. In that case the command also signs each unsigned row the first start would sign, which it does only when the store is the SQLite store in the key file's directory.

#### Signing unsigned rows

Beyond the rows it signs in place of the first start, the command signs a row that carries no signature only under `--include-unsigned`. The flag is the operator's attestation for every unsigned row the reviewed dry run lists, because an unsigned row carries no record of who stored it.

| Flag | Effect |
|:--|:--|
| `--dry-run` | Lists every write the command would make, with each row's current signature state and stored content hash, and makes none. The output ends with a `dry-run: plan digest sha384:<hex> over <K> row(s)` line. The dry run shows the unsigned rows before `--include-unsigned` attests them. |
| `--include-unsigned` | Signs rows that carry no signature. Outside `--dry-run`, it requires `--plan-digest=<digest>` with the value from the dry run. |
| `--plan-digest=<digest>` | Binds the run to a reviewed dry run. The command computes the digest of the plan it builds before any write. When that digest differs, it writes no row, no audit event, and no completion record, prints its own plan as `plan:` lines in the dry-run format, and exits with status 3. |

The plan digest has these consequences:

- An unsigned row stored between the dry run and the run refuses the run.
- A row stored after the run builds its plan is left as it is, unsigned, until a later reviewed run.
- A change to the key file's `verify:` lines or signing key after the dry run also refuses the run.

The command never signs a row whose envelope fails under every key of the verification key set.

#### Output and exit status

After the rewrite's summary line, with signing on, the command prints `rehash: <n> unsigned left` and one `still signed under it` line per verification-only key. With signing off, it prints only the summary line.

| Exit status | Meaning |
|:--|:--|
| 0 | Success. |
| 1 | A row holds the completion record back, a write fails, or the command is refused. |
| 2 | A usage error. |
| 3 | The plan differs from the one `--plan-digest` names. |

### Verify a delivery signature with OpenSSL

An auditor can check a delivery signature outside Podium with OpenSSL 3.5 or later, which implements ML-DSA-87. The signed message is the 48 bytes that the `sha384:` value of `delivery_hash` encodes, and an ML-DSA-87 delivery signature carries the context string `podium/delivery/v1`. The commands below check the delivery signature of one `load_artifact` response saved as `response.json`, against the registry's ML-DSA-87 public key, the base64 text of the key file's `public:` line, saved as `public.b64`:

```bash
# The SubjectPublicKeyInfo of the raw 2592-byte ML-DSA-87 public key.
{ printf '30820a32300b060960864801650304031303820a2100' | xxd -r -p
  base64 -d < public.b64; } > public.der
openssl pkey -pubin -inform DER -in public.der -out public.pem

# The signed message and the signature.
jq -r .delivery_hash response.json | cut -d: -f2 | xxd -r -p > message.bin
jq -r .delivery_signature response.json | jq -r .signature | base64 -d > signature.bin

openssl pkeyutl -verify -pubin -inkey public.pem -rawin \
  -in message.bin -sigfile signature.bin \
  -pkeyopt context-string:podium/delivery/v1
```

The command prints `Signature Verified Successfully` for a valid signature. The same signature fails under any other context string, such as `podium/artifact/v1`. This check covers the signature over the delivery hash; a consumer also recomputes that hash from the record, as [Verify deliveries](../consumers/deliveries) describes.

The `private:` line of an ML-DSA-87 key file holds only the 32-byte seed. OpenSSL reads the seed-only form as a PKCS #8 private key, which an auditor can use to confirm that a key file's `private:` line derives its `public:` line:

```bash
{ printf '3034020100300b06096086480165030403130422' | xxd -r -p
  printf '\x80\x20'
  base64 -d < private.b64; } > private.der
openssl pkey -inform DER -in private.der -pubout -out derived.pem
cmp derived.pem public.pem
```

`private.b64` holds the base64 text of the `private:` line. Keep it, and the files derived from it, with the same care as the key file.
