---
title: Verify deliveries
nav_order: 1
description: "Configures podium-mcp, podium sync, and the SDKs to verify the registry's delivery signature, and describes the checks each runs on a load and the stale latest protection of podium-mcp."
---

# Verify deliveries

This page covers the delivery signature check, which `podium-mcp` and `podium sync` against a server run by default and an SDK runs when it holds a verification key, and the verification key set the check needs. It assumes the terms of [Signing paths and terms](../in-podium), and [Configure your harness](../../consuming/configure-your-harness#set-up-the-mcp-server) covers the rest of the MCP server setup.

---

## Set up the key set

A consumer verifies the delivery signature under the registry's verification key set: the registry's public key, and during a rotation the retired key as well. The variables to set depend on the consumer:

| Consumer | Variables to set |
|:--|:--|
| A consumer of a standard deployment | `PODIUM_SIGNATURE_PROVIDER` and `PODIUM_SIGNATURE_VERIFY_KEY`, as each recipe in the [harness reference](../../consuming/configure-your-harness#harness-reference) shows. |
| A standalone consumer running under the same user account as its registry | Neither. The set resolves from the registry's own key file. |
| A standalone consumer whose registry runs with a non-default `PODIUM_SIGN_KEY_PATH` | `PODIUM_SIGN_KEY_PATH`, set to the same path. |

Under `always`, the MCP server resolves its verification key set once, at start.
It refuses to start with `config.signature_provider_unavailable` when it
resolves no usable key. A change to the key set therefore takes effect when the
harness restarts `podium-mcp`.

[Distribute the verification key set](../registry/delivery-keys#distribute-the-verification-key-set)
shows where the operator obtains the public key.

During a registry key rotation, add the new key to `PODIUM_SIGNATURE_VERIFY_KEY`
as a comma-separated list, and restart the MCP server, before the registry signs
under the new key.
[Rotating the signing key](../registry/delivery-keys#rotate-the-signing-key)
gives the full sequence.

### Confirm the setup

`podium verify` reads the registry from `--registry` or `PODIUM_REGISTRY`:

```bash
podium verify --registry https://podium.acme.com finance/close-books
```

`podium verify` resolves the key set as `podium sync` does and writes `verify ok` on standard error when the served record reproduces its delivery hash, the delivery signature verifies, the request binding passes, and the consumer attestation policy does not refuse the record under `require`. For `podium-mcp`, a load that passes returns the artifact, and a start that resolves no usable key refuses with `config.signature_provider_unavailable`.

---

## Checks on each load

For each artifact the registry serves, `podium-mcp` runs the following checks in
order. A failed check stops the load before anything is cached, written to disk,
or returned to the agent.

1. The record version check reads `delivery_record` before any other member. A
   record whose `delivery_record` names a version above 4, which a registry of a
   later release serves, fails with `materialize.record_version_unsupported`,
   whose message tells the user to update the client. A version 4 record, which
   a registry whose signing key is ML-DSA-87 serves, passes this check and every
   later one as a version 3 record does.
   [Later record versions](../../reference/http-api#later-record-versions)
   describes the rule.
2. The delivery hash check recomputes `delivery_hash` from the bytes the MCP
   server received and compares it with the value the registry served. A
   response with no `delivery_hash`, or with a value that differs, fails with
   `materialize.content_hash_mismatch`. Before that comparison, each resource
   body and manifest document fetched from a URL is checked against the SHA-256
   content hash its link carries and, in a version 3 or version 4 record, against
   the SHA-384 content digest the link also carries. A body that does not match
   either value fails the load with the same code. A version 3 or version 4
   record is hashed with SHA-384 and a version 2 record with SHA-256, so a `delivery_hash` whose
   algorithm does not match the record version fails with the same code too.
   This check runs under every signature policy and for every artifact type.
3. The signature check applies the MCP server's
   [signature policy](#signature-policy) to `delivery_signature`. Under
   `always`, a response with no signature fails with
   `materialize.signature_missing`, and a signature that does not verify under
   the [key set](#set-up-the-key-set) fails with `materialize.signature_invalid`.
4. The stale `latest` check applies to a `latest` load the registry answered:
   the MCP server refuses an older version than one it already accepted, with
   `materialize.stale_resolution`. [Stale `latest` protection](#stale-latest-protection)
   describes the check.
5. The runtime and sandbox gates check the artifact's `runtime_requirements` and
   `sandbox_profile` against what the host advertises.
   [Handling artifact responses](../../consuming/handling-artifact-responses)
   covers both fields.

A record served from the MCP server's cache runs the delivery-hash and
signature checks again, as
[Cached records after a key rotation](#cached-records-after-a-key-rotation)
describes. A load served from the
[workspace overlay](../../deployment/content/layers#workspace-local-overlay) comes
from the local filesystem and carries no delivery record, so it skips the
delivery-hash, signature, and stale `latest` checks.

[Verifying a response](../../reference/http-api#verifying-a-response) states the
procedure every consumer follows, and
[Replay detection](../../reference/http-api#replay-detection) describes what the
signature does not cover.

After the delivery check, a consumer checks that the record answers the request
and, under an attestation policy, that a trusted author signed it.
[Consumer attestation policy](attestation-policy) covers those checks.

### Checks in `podium sync` and the SDKs

Against a server registry, `podium sync` runs the delivery-hash and signature
checks on every record it loads, including the check of each fetched manifest
document and resource body. It resolves the policy from
`PODIUM_VERIFY_SIGNATURES`, then `defaults.verify_signatures`, then `always`,
and the key set from `PODIUM_SIGNATURE_VERIFY_KEY`, then the key file at
`PODIUM_SIGN_KEY_PATH`. It verifies with the registry-managed verifier and does
not read `PODIUM_SIGNATURE_PROVIDER`.

- Under `always` with no usable key, the sync refuses with
  `config.signature_provider_unavailable`, sends no request, and exits with
  status 2.
- A record that fails a check fails its target with the check's code, and the
  sync writes no file and no lock for that target.
- A sync against a filesystem registry runs no delivery check and needs no key
  material.

[Delivery verification](../../reference/cli#delivery-verification) in the CLI
reference gives the exit status for each run mode and the routes that resolve
the key set. The language SDKs run the same checks and resolve their policy as
[Signature policy](sdks#signature-policy) in the SDK page describes. Neither
`podium sync` nor the SDKs keep the revision marks of the stale `latest`
protection, which only the MCP server runs.

---

## Other setups

### Signature policy

`PODIUM_VERIFY_SIGNATURES`, the `--verify-signatures` flag of `podium-mcp`, and
the `verify-signatures` configuration-file key take `always` or `never`, with
the flag over the key and the key over the variable. When none of them is set,
the MCP server reads `defaults.verify_signatures` from the merged
`sync.yaml` files, and when that is unset too, the policy is `always`. Any other
value refuses the start.

- **`always`.** Every artifact the MCP server loads must carry a signature that
  verifies under the key set.
- **`never`.** The MCP server checks no signature, and the delivery-hash check
  still runs. This policy fits only a registry that runs with `PODIUM_SIGN=none`
  and therefore signs nothing.

When `defaults.verify_signatures: never` in a `sync.yaml` file turns
verification off, the MCP server writes a `WARN:` line to standard error that
names the file.

### Cached records after a key rotation

The MCP server delivers a record from its cache only after the record passes the
same signature check as a live response. A cached delivery signature fails that
check when a key the consumer no longer trusts made it, such as a record cached
before a rotation whose retired key has since left the set.

| `PODIUM_CACHE_MODE` | Outcome for a cached record that fails the check |
|:--|:--|
| `always-revalidate` (default) | Cache miss. The MCP server refetches the artifact, verifies the response, and replaces the cached record. When the registry is unreachable, the load returns `network.registry_unreachable`. |
| `offline-first` | Cache miss, handled as above. When the registry is unreachable, the load returns the offline status with no artifact. |
| `offline-only` | Refused with `materialize.signature_invalid`. |

The MCP server never delivers the failing record. Before a retired key leaves the
set, an `offline-only` consumer either keeps the retired key in its set, or
clears its cache directory and refills it in `always-revalidate` or
`offline-first`.

---

## Stale `latest` protection

The MCP server refuses a `latest` load that resolves to an older version than one
it already accepted. The check stops a proxy, a cache, or another party between
the MCP server and the registry from serving an older version that still carries
a valid signature.

### Revision marks

- Each response carries `artifact_revision`, the time the registry stored the
  served version.
- The MCP server keeps a mark per account, artifact ID, and layer: the highest
  `artifact_revision` of a `latest` load it accepted for that account from that
  layer's copy. The layer of a load is the layer its version 3 delivery record
  frames. A version 2 record, which a registry before 0.8.0 serves, frames no
  layer, so its mark is kept under a reserved key that no layer ID produces. The
  account is named by the registry, the `PODIUM_TENANT_ID` value, and the
  credential the registry call sent. For a JWT, the credential part is the
  token's claims without the following claims, which describe one token, one sign-in, or one
  request instead of the user: `exp`, `iat`, `nbf`, `jti`, `auth_time`, `nonce`, `at_hash`, `c_hash`, `uti`, `rh`, `aio`, `sid`, `session_state`, `acr`, `amr`, `event_id`, `origin_jti`, `signin_state`, `ipaddr`, and `authmethod`. A
  token the identity provider refreshes or issues at a new login keeps the
  user's marks when only these claims change; an identity provider that stamps
  another claim with a new value at each sign-in or request gives each such
  token a new account. Every other claim counts, including whichever claim the
  registry reads as the subject, so two users the registry tells apart never
  share marks. For any other credential it is the credential itself. The registry is
  identified by its `PODIUM_REGISTRY` URL, with the scheme and host lowercased
  and a default port and a trailing slash removed. The marks live in the index
  database under `PODIUM_CACHE_DIR`.
- A load is compared only with marks and session references of the account
  whose credential the load sent. A token that rotates to another user, and
  another MCP server that shares the cache directory as another user, keep
  marks of their own, so one user's newer `latest` never refuses another user's
  load or appears in its error.
- A later `latest` load whose `artifact_revision` is lower than the reference
  fails with `materialize.stale_resolution`. An equal value is accepted.
- A version 3 load is compared with the reference of its own layer, so a move to
  an older copy in a lower layer, such as after the caller removes a personal
  copy of the artifact, is accepted. A version 2 load names no layer, so it is
  compared with the greatest reference of every layer, the reserved key
  included.
- When the serving layer of an accepted version 3 `latest` load that names no
  layer differs from the layer of the previous such load for the same artifact
  and account, the MCP server
  writes a line such as
  `podium-mcp: finance/ap/pay-invoice: served from layer "team-finance" (was "alice-personal")`
  on standard error. The comparison covers the loads since the MCP server
  process started, so the first load after a restart writes no line.
- Within one session, the reference is the first `latest` load of the artifact
  that the MCP server accepted in that session, including one served from the
  cache after the registry confirmed it. When the session has no reference for
  the artifact yet, the reference is the mark. A session pinned to an older
  version therefore still loads it.
- An answer read through `resources/read` records the reference for the MCP
  server's own session only, and it never advances the mark.
- Only `latest` loads the registry answered with a full response are compared.
  A load that names a version, a range, or a content hash is never compared, and
  neither is a load served from the cache.
- A backport ingested after a newer version, and a new deprecated version, leave
  every honest `latest` load at or above the mark.
- The first `latest` load of an artifact under an account with no mark is
  accepted. A load that a later gate refuses leaves the mark unchanged.

### Cache entries per copy

An artifact ID can exist in several layers, and two copies can share a content
hash while their delivery records differ. The MCP server keeps each copy apart:

- The resolution cache records the layer each bare reference resolved to. A
  bare `latest` and a bare pinned version expire after the resolution TTL, 30
  seconds by default, because the serving layer of a bare reference can change.
  A load that names a layer and an exact version, or a content hash, maps to a
  content hash that does not expire, and a named `latest` or range expires after
  the TTL. In `always-revalidate`, a live entry is revalidated with a `HEAD`,
  and an expired one is resolved again with a conditional `GET` that carries
  the stored entity tag, so an unchanged copy is answered with `304` and no
  body. The `offline-first` and `offline-only` modes and the degraded-network
  fallback serve a present entry whatever its age, because they cannot refresh
  it.
- Each copy keeps its delivery record in its own delivery directory of the
  content-cache entry, keyed by its layer and its ID. A version 2 record is kept
  under the reserved key. The MCP server writes each record into a temporary
  directory and publishes it with one rename, so MCP servers that share a cache
  directory never leave or read a record that mixes two writes. A record that
  lacks any of its files, such as one being removed, is a cache miss. When the
  cache cannot store a record, the MCP server delivers the verified answer and
  logs the cache error.
- A `HEAD` revalidation keeps a cached record only when the full entity tag of
  the `HEAD` equals the tag that the resolution entry of the reference stores
  under the identity of the load. The tag covers the content hash, the serving
  layer, the ingest time, the overridden layers, the record version, and the
  attestation members, so a move between two copies with one content hash is
  answered with a full fetch.
- Cache entries, delivery directories, and marks that a release before 0.8.0
  wrote are not read, so the first load of each artifact after the upgrade
  fetches it again and starts its marks afresh.

### Limits

- When the MCP server cannot open the index database, for example because
  another MCP server holds it, it keeps its marks in memory for the life of the
  process and logs a warning.
- A stored mark that cannot be read is deleted with a warning.
- An opaque token names no user the MCP server can read, so each new value
  starts an account with no marks, and so does a JWT whose other claims change,
  such as its groups or read scope. After such a change, a party between the
  MCP server and the registry can serve an older, validly signed record for the
  first `latest` load of each artifact. Use a JWT where this matters.
- A `latest` load that names no layer is not bound to a layer, so a party
  between the MCP server and the registry can answer it with an older, validly
  signed version 3 record of another layer's copy that has no mark under the
  account. A load that names a layer is bound to it. Behind an intermediary that
  removes the record-version request header, every answer is version 2, so the
  account keeps one mark per artifact and an intended move to an older copy in
  a lower layer is refused until `podium cache reset-revisions`. The
  [layer verification setting](../../reference/configuration#layer-verification-setting)
  refuses such answers instead.
- The MCP server keeps at most 64 marks per registry and artifact ID across
  every account and layer. Recording a mark for a new account or layer beyond
  that deletes the least recently used mark of
  an opaque token first, and a JWT account's mark only when no opaque token's
  mark remains. A mark is used when the MCP server accepts a `latest` load
  under its account, from a full response or from a cached record after a
  revalidation, and it records a use at most once a minute, so the recorded
  use can lag the actual use by up to a minute. An account that keeps loading
  the artifact keeps its mark unless every other mark of the artifact was
  written or used within the minute before its recorded use: a burst of 64
  new accounts loading the artifact within that minute evicts the mark of a
  user who is still loading it. An account whose mark was deleted has its next first `latest`
  load of the artifact accepted without comparison.
- The marks give no protection against a party that can write
  `PODIUM_CACHE_DIR`, because such a party can also roll back the cache or
  delete a mark.
- Under `PODIUM_VERIFY_SIGNATURES=never`, a party between the MCP server and
  the registry can rewrite `artifact_revision` together with the delivery hash,
  so the check refuses only an unmodified replay.

### Reset the marks

An honest registry can serve an older `latest` after the following events. Reset
the marks after any of them:

- The registry is restored from a backup.
- A lagging read replica is promoted to primary.
- The newest version is purged, erased, retired under the
  [no-inheritance rule](../../deployment/content/layers#inheritance) or the
  [removed-type rule](../../deployment/content/layers#removed-types), or leaves the
  caller's view.

To reset, stop every MCP server that uses the cache directory, then run
`podium cache reset-revisions`, optionally followed by the artifact IDs to
reset. The command deletes the marks of every account and layer of each
artifact, and the marks of an earlier release. The command fails while any MCP server holds the index database.
[`podium cache reset-revisions`](../../reference/cli#podium-cache-reset-revisions)
lists its options and exit codes.

### Refusals cleared by a new session

The following refusals need no reset, because a new session clears them.

- While the registry is in read-only mode, a replica that lags the primary can
  serve an older `latest`. The MCP server refuses it, and the registry pins that
  session to the older version. The session stays refused for that artifact
  after the registry leaves read-only mode. A session that did not load the
  artifact during the lag loads the current `latest` once read-only mode ends.
- The MCP server keeps session state in memory. After it restarts, a host that
  reuses a `session_id` whose pinned version is older than a version another
  session has since loaded is refused for that artifact.

A new session loads the current `latest`. The host starts one by passing a new
`session_id`, and a load that passes none gets a new session when `podium-mcp`
restarts. [`materialize.stale_resolution` details](../../reference/error-codes#materializestale_resolution-details)
lists the error's fields.

---

## Reference

### Stored-row admission

Before the registry serves an artifact's manifest, `SKILL.md`, or bundled
resources, it admits the stored row the response is built from:

1. It recomputes the artifact's content hash from the stored manifest,
   `SKILL.md`, and bundled-resource bytes, including bodies held in object
   storage, and checks each resource's stored hash and size. A row that fails
   is refused with `materialize.content_hash_mismatch`.
2. On a registry with signing on, it verifies the row's stored signature under
   its own verification key set. A row with no signature is refused with
   `materialize.signature_missing`, and a signature that does not verify with
   `materialize.signature_invalid`.

A refused `load_artifact` returns HTTP 500 with the code, and a refused batch
item carries the code in its error envelope. The refusal is not retryable.
[Stored-row admission refusals](../../reference/error-codes#stored-row-admission-refusals)
lists the codes.

The registry then builds the delivery record, computes `delivery_hash` over it,
and, with signing on, signs that hash per response with its registry-managed key
as `delivery_signature`: an Ed25519 signature on a version 2 or version 3
record, and an ML-DSA-87 signature on a version 4 record. The consumer checks
that record. For a version 3 or version 4 record, the registry computes the SHA-384 content digest of the artifact and of
each bundled resource from the bytes the first check read, so composing the
record reads nothing more from object storage, and it stores neither digest.

### Signature settings

`PODIUM_SIGNATURE_VERIFY_KEY` and `PODIUM_SIGN_KEY_PATH` are read from the environment only. The `--signature-provider` flag and the `signature-provider` configuration-file key of `podium-mcp` take precedence over `PODIUM_SIGNATURE_PROVIDER`, with the flag over the key.

- **`PODIUM_SIGNATURE_PROVIDER`.** The verifier: `registry-managed` (default) or
  `noop`. Under `always`, `noop` refuses the start with
  `config.signature_provider_unavailable`, because it verifies nothing. Any
  other value, including `sigstore-keyless`, refuses the start with
  `config.invalid` under either policy. The registry signs every delivery
  record with its registry-managed key, and `sigstore-keyless` applies to
  `podium sign` and `podium verify` only.
- **`PODIUM_SIGNATURE_VERIFY_KEY`.** The verification key set: one base64
  public key, Ed25519 or ML-DSA-87, or a comma-separated list of them. A
  delivery signature of a version 4 record is accepted when an ML-DSA-87 key of
  the set verifies it, and one of a version 2 or version 3 record when an
  Ed25519 key of the set verifies it. A set with no Ed25519 key therefore
  refuses every version 3 record with `materialize.signature_invalid`, which
  [Rotate the key to ML-DSA-87](../registry/delivery-keys#rotate-the-key-to-ml-dsa-87)
  relies on once every registry process signs under the ML-DSA-87 key. Set to
  the empty string, the variable counts as unset. A non-empty value is
  authoritative, and the key file is then not read. Under `always`, if any entry
  is empty, is not valid base64, or does not decode to a 32-byte Ed25519 or
  2592-byte ML-DSA-87 public key, `podium-mcp` refuses to start with
  `config.signature_provider_unavailable` and names the variable. An ML-DSA-87
  seed given in place of the public key reads as an Ed25519 key and fails every
  load with `materialize.signature_invalid`.
- **`PODIUM_SIGN_KEY_PATH`.** The registry key file, by default
  `~/.podium/standalone/registry-signing.key`. When
  `PODIUM_SIGNATURE_VERIFY_KEY` is unset, the `public:` line and every `verify:`
  line of this file supply the verification key set. The MCP server reads the
  file and never writes it.
