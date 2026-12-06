---
title: Troubleshooting
nav_order: 9
description: "Find the fix for a registry problem by symptom or by error code, and the operational issues, startup refusals, and escalation cases that no other page covers."
---

# Troubleshooting

This page indexes registry problems by symptom and by error code, and links each one to the page that owns the fix. The sections after the index cover operational issues, startup refusals, and public-mode misconfiguration that no other page owns, and say when to escalate.

## By symptom

| Symptom | Where to look |
|:--|:--|
| The registry refuses to start and names `sign-stored-rows`. | [Delivery signing keys](../../signing-and-attestation/registry/delivery-keys#the-registry-refuses-to-start-and-names-sign-stored-rows) |
| The registry refuses to start because the signing key would be generated under the process's home. | [Delivery signing keys](../../signing-and-attestation/registry/delivery-keys#the-registry-refuses-to-start-because-the-signing-key-would-be-generated-under-the-processs-home) |
| Every row signed before a restart is refused after the key file went missing. | [Losing the signing key](../../signing-and-attestation/registry/delivery-keys#losing-the-signing-key) |
| Rows are refused because the key file holds a different key from the one that signed them. | [Delivery signing keys](../../signing-and-attestation/registry/delivery-keys#the-key-file-is-present-but-is-not-the-key-that-signed-the-stored-rows) |
| A Helm migrate Job fails, times out, or exits with status 3. | [Recovering from a failed run](upgrade-notes#recovering-from-a-failed-run) |
| A Helm migrate Job never completes on a service mesh. | [Service mesh sidecars](upgrade-notes#service-mesh-sidecars) |
| A private Git layer stops cloning after an upgrade or a rollback. | [Upgrade notes for 0.7.0](upgrade-notes#rollback-floor-for-the-layer-credential-columns) |
| Writes fail with `registry.read_only`, and responses carry `X-Podium-Read-Only: true`. | [Read-only mode](capacity#read-only-mode) |
| Ingests are missing after a read-only window. | [Operational issues](#operational-issues) |
| `/readyz` reports `mode: degraded` with `object_store`, and loads of artifacts with large resources fail with `registry.unavailable`. | [`/readyz`](../../reference/http-api#readyz) |
| Every pod leaves the Service during an object-store outage. | [`/readyz`](../../reference/http-api#readyz) on the health-check timeout |
| Every OIDC token is rejected, or a caller on a multi-tenant registry sees an empty catalog. | [OIDC common pitfalls](../identity/oidc/#common-pitfalls) |
| A group membership change has not taken effect. | [Operational issues](#operational-issues) and [Groups](../identity/groups) |
| The audit queue keeps growing, or the integrity pass reports a gap. | [Audit and observability](observability#troubleshooting) |
| A receiver registration is refused, or a receiver gets no deliveries. | [Outbound webhooks](outbound-webhooks#receiver-url-policy) |
| `/healthz` reports `mode: public` on a deployment that should authenticate callers. | [Public-mode misconfiguration](#public-mode-misconfiguration) |
| `podium-mcp` refuses to start with `config.invalid` and names `PODIUM_MATERIALIZE_ROOT`. | [Required materialization root of podium-mcp](upgrade-notes#required-materialization-root-of-podium-mcp) |

## By error code

[Error codes](../../reference/error-codes) lists every code with its meaning. The table below names the page that holds the operator's fix for the codes an operator meets most often.

| Code | Where to look |
|:--|:--|
| `config.signature_provider_unavailable` | [`podium-mcp` refuses to start](../../signing-and-attestation/registry/delivery-keys#podium-mcp-refuses-to-start-with-configsignature_provider_unavailable), or [the registry or `sign-stored-rows` refuses](../../signing-and-attestation/registry/delivery-keys#the-registry-or-sign-stored-rows-refuses-with-configsignature_provider_unavailable-naming-the-key-file) |
| `config.audit_sink_unavailable` | [Audit and observability](observability#the-process-refuses-to-start-with-configaudit_sink_unavailable) |
| `config.audit_anchor_key_unavailable` | [Audit and observability](observability#the-registry-refuses-to-start-with-configaudit_anchor_key_unavailable) |
| `config.audit_anchor_key_shared` | [Audit and observability](observability#the-registry-refuses-to-start-with-configaudit_anchor_key_shared) |
| `config.scim_store_unavailable` | [Startup refusals](#the-registry-refuses-to-start-with-configscim_store_unavailable) |
| `config.scim_name_fold_collision` | [SCIM user creations answer 503](#scim-user-creations-in-one-tenant-answer-503-with-configscim_name_fold_collision) |
| `config.multitenant_no_verifier` | [Multi-tenant startup refusals](../modes/helm-chart#multi-tenant-startup-refusals) |
| `config.identity_provider_removed` | [Removing an identity provider](../identity/#removing-an-identity-provider) |
| `config.public_bind_refused` | [Running without a provider](../identity/#running-without-a-provider) for a registry with no identity provider, [External authentication](../identity/#external-authentication) for a registry with `PODIUM_IDENTITY_PROVIDER=external`, and [Public mode](../modes/single-node#public-mode) for a registry in public mode |
| `config.identity_provider_unverified` | [Identity providers](../identity/#identity-providers) lists the values the registry starts with |
| `materialize.signature_missing` | [Delivery signing keys](../../signing-and-attestation/registry/delivery-keys#loads-fail-with-materializesignature_missing) |
| `materialize.signature_invalid` | [Delivery signing keys](../../signing-and-attestation/registry/delivery-keys#signing-failures), then [When to escalate](#when-to-escalate) |
| `materialize.content_hash_mismatch` | [When to escalate](#when-to-escalate) |
| `materialize.record_version_unsupported` | [Later record versions](../../reference/http-api#later-record-versions): update the client |
| `materialize.stale_resolution` | [Stale `latest` protection](../../signing-and-attestation/consumers/deliveries#stale-latest-protection) |
| `registry.read_only` | [Read-only mode](capacity#read-only-mode) |
| `auth.token_expired` | [Operational issues](#operational-issues) and [Error codes](../../reference/error-codes#authtoken_expired-recovery) |
| `ingest.webhook_invalid` | [Connecting layer sources](../content/layer-sources#webhooks) |
| `ingest.source_unreachable` | [Private repositories](../content/layer-sources#private-repositories) |

## Operational issues

| Symptom | Cause | Fix |
|:--|:--|:--|
| Embedding requests are rate-limited during a bulk reingest. | OpenAI and Voyage rate-limit aggressively under bulk reingest. | Stagger `podium layer reingest` across layers, or switch to `ollama` pointed at a local model server for inference during reingest storms. |
| The pgvector index bloats. | Many embeddings have churned. | `REINDEX` the vector index quarterly, or set up `auto_vacuum` aggressively. |
| Stored embeddings come from a different provider or model than the one configured. | `PODIUM_EMBEDDING_PROVIDER`, the embedding model, or a self-embedding backend's hosted model changed. | Run `podium admin reembed` with no scoping flag in every tenant. On Pinecone, Weaviate, or Qdrant, first point the registry at a fresh index or collection, because those backends record no model per row and every tenant shares the index. [Switching backends on a running deployment](../services/vector-backends#switching-backends-on-a-running-deployment) gives the procedure. |
| Materialization latency on developer machines sits well above the SLO. | `PODIUM_CACHE_DIR` points at a cache on a network filesystem or a slow disk. | Keep the cache at the default `~/.podium/cache/` on local disk. |
| Ingests are missing after a read-only window. | The registry refuses webhook deliveries while it is read-only, and the Git host does not deliver them again on its own. GitHub, for example, does not automatically redeliver a failed delivery. | Trigger a manual `podium layer reingest` after recovery. |
| Ingest is rejected after a force-push to a Git source layer. | `force_push_policy: strict` is configured. The default policy is tolerant: it emits a `layer.history_rewritten` event and preserves prior commits in the content store. | Coordinate force-pushes with authors. To move the layer to another branch, change its `ref` with `podium layer update --ref` or in `registry.yaml`, which empties `last_ingested_ref`, so the next ingest makes no force-push comparison. To accept the rewritten history of the tracked branch, run `podium layer update --id <id> --ref podium-recover-<id>` and then `podium layer update --id <id> --ref <ref>`. The intermediate ref must not exist in the repository, because an ingest that runs between the two updates, such as one a webhook delivery starts, ingests the intermediate ref with no force-push comparison, and an ingest of a ref that does not exist fails before it writes anything. |
| Intermittent `auth.token_expired` errors for tokens near expiry. | NTP drift on a registry node. The registry validates a token's expiry against its own clock with no configured leeway. | Keep registry hosts on NTP and monitor clock skew. |
| An OIDC group membership change has not taken effect. | Membership changes propagate through SCIM push from the identity provider to `/scim/v2/`. The registry has no pull side and no sync command, so an identity provider that does not push leaves group membership to update on the user's next login. | Trigger a push from the identity provider's provisioning console when a membership change has to land immediately. |

## Startup refusals

Startup refusals that belong to signing, the audit configuration, and the Helm chart are covered on those pages and indexed under [By error code](#by-error-code). The refusal below has no other owner.

### The registry refuses to start with `config.scim_store_unavailable`

- **Cause.** `PODIUM_SCIM_STORE_PATH` names a SCIM directory file that an earlier release wrote, and the start cannot import it or set it aside. The error names the path and the cause: a path that holds something other than a regular file, a file that cannot be read or does not parse, a file that holds two users with one `id` and different `userName` values or two groups with one `displayName`, or a file the registry cannot rename.
- **Fix.** Fix the permissions so the registry can read the file and rename it in its directory. For a conflict inside the file, the error names each conflicting record; remove one of them from the file. For a corrupt file, move it aside and unset `PODIUM_SCIM_STORE_PATH`, then trigger a full push from the identity provider's provisioning console to repopulate users and groups, as the SCIM entry under [Operational issues](#operational-issues) describes.

The directory lives in the metadata store, so a SCIM write that the store does not commit changes nothing and returns HTTP 500, and the identity provider retries it. The registry log names the cause.

### SCIM user creations in one tenant answer 503 with `config.scim_name_fold_collision`

- **Cause.** The store keeps each SCIM `userName` in a case-folded form for the uniqueness check. The running release folds names under a newer Unicode version than the one the store recorded, and under it two users of one tenant fold to one form. The start held that tenant: it left the tenant's stored forms as they were and logged `config.scim_name_fold_collision` with the tenant and the `id` and `userName` of each user. The tenant refuses user creations and `userName` changes with HTTP 503 and applies every other write, so deactivations, deletions, and membership removals still revoke access. Reads and group checks of the tenant keep working, and other tenants are unaffected.
- **Fix.** Delete one of the named users with `podium admin scim users --org <org> --delete <id>`, run where the registry's store credentials are. The command deletes the user, recomputes the tenant's folded forms, and releases the hold in one transaction when no collision remains, and the running registry accepts the tenant's user creations again. If a run fails, run it again: a failed run changes nothing, and a run whose user is already gone still releases the hold. The identity provider recreates the user on its next push.

## Public-mode misconfiguration

A misconfigured public-mode deployment is the most common security-relevant operational anomaly, because the registry serves correctly, to everyone.

**Detection:**

- `/healthz` returns `mode: public`.
- Audit events for read calls show `caller.identity: "system:public"` and the flag `caller.public_mode: true`.
- The startup banner shows the public-mode warning.
- `podium status` surfaces the flag.

**Mitigation:**

1. Confirm whether public mode was the intended deployment posture. If it was, no action is needed, because the audit log already records the intent.
2. If public mode was not intended, such as through a misconfigured environment variable, a copy-pasted CLI flag, or an accidental container image tag, stop the registry. Remove `--public-mode` or unset `PODIUM_PUBLIC_MODE`, and restart. The registry refuses mid-run flips, so a restart is mandatory.
3. If public mode was running on an internet-exposed registry, which the safety check prevents unless `--allow-public-bind` was set, treat it as a security incident. Rotate any signing keys that were in scope, audit the access log for unfamiliar IPs, and follow the incident-response procedure in force.

**Prevention.** Set `PODIUM_NO_AUTOSTANDALONE=1` in container-image and Helm-chart deployments, and use `--strict` to refuse anything but explicitly configured deployments. Make production CI templates fail fast when `PODIUM_PUBLIC_MODE` appears in an environment list.

The [operator runbook](https://github.com/lennylabs/podium/blob/main/deploy/runbook.md#public-mode-intentional-or-accidental) carries the same entry.

## When to escalate

Escalate to support, or open an issue, in the following cases:

- **Audit chain gap.** The scheduled integrity pass records an `audit.gap_detected` event. Treat it as a security incident, and capture evidence before any cleanup.
- **Repeated signature or content-hash refusals.** Check each for an upgrade or key cause first, as the list below describes.
- **Unexplained latency.** Sustained latency degradation that does not track CPU, memory, or database load often indicates a query-plan regression after a Postgres major upgrade.
- **Out-of-band ingest events.** Artifacts that appear in the registry without a corresponding `artifact.published` outbound webhook indicate a webhook configuration or processing failure.

Check signature and content-hash refusals as follows before escalating:

- **A refusal the registry logs.** The registry logs the tenant, artifact ID, version, and reason of a `materialize.content_hash_mismatch`, `materialize.signature_invalid`, or `materialize.signature_missing` refusal. Compare the artifact ID and version against the per-row `rehash:` lines that the rewrite of stored content hashes logged. On the SQLite store in the key file's directory, those lines are in the log of the first start after the upgrade. On any other store, they are in the log of the `sign-stored-rows` run, or of the migrate Job on a chart deployment. A row those lines name is upgrade residue: repair it as the release's [upgrade note](upgrade-notes) states, and do not escalate it. Compare the registry's key file with the backed-up key as well, because the registry refuses every row signed under a key outside its verification key set. Repair a key mismatch as the [signature verification failure storm](https://github.com/lennylabs/podium/blob/main/deploy/runbook.md#signature-verification-failure-storm) entry of the operator runbook states.
- **A registry refusal for a row those lines do not name.** Under the key that signed the store, such a refusal means the row's stored bytes were altered, in the metadata store or in object storage, or an object-held body is missing. Read the refusal's logged reason, check the object store for the row's bodies, and then escalate.
- **A consumer-returned `materialize.content_hash_mismatch`.** This code means a response, or a manifest-body or large-resource body fetched through a presigned link, was altered after the registry admitted the row. A body refused against its link names `content hash` or `content digest` in the message. Escalate it.
- **A consumer-returned `materialize.signature_invalid` or `materialize.signature_missing`.** First confirm that the consumer's `PODIUM_SIGNATURE_PROVIDER` is `registry-managed`, that the key set it resolves contains the key the registry signs under, and that the registry does not run with `PODIUM_SIGN=none` under an `always` policy. With that configuration correct, escalate it as a forged or stripped signature.

For each case, capture the relevant log lines with their trace IDs, the affected tenant ID, the affected artifact IDs, and a brief timeline.
