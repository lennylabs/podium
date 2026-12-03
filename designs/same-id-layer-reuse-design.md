# Same-ID layer reuse: per-layer keys and per-caller resolution

| Field | Value |
|:--|:--|
| Status | Draft for sign-off, revision 16 |
| Date | 2026-12-02 |
| Branch | `design/same-id-layer-reuse` |
| Decision | Option B, chosen on 2026-11-30, for every pair of layers. Rollback by backup restore only, with no downgrade command, decided on 2026-12-01 ([OQ-7](#oq-7-rollback)). Every other question of [Decisions](#decisions) was decided on 2026-12-01; the admin signal and control of [OQ-17](#oq-17-admin-signal-and-control-over-personal-overrides) is dropped. Sync against a registry before 0.8.0 follows option B of 2026-12-02 ([OQ-11](#oq-11-the-delivery-record-version)). |
| Replaces | Proposal 0064 decision D-2, the takeover of PR #302, and the stopgaps of PR #308 |
| Extends | §4.6, §4.7, §4.7.3, §4.7.6, §4.7.10, §4.7.11, §6.3.1, §6.5, §7.2, §7.3.1, §7.3.5, §7.5, §7.6, §13.4, §13.10, §13.11.3 |
| Related | PR #301, PR #305, PR #314, PR #318, PR #325 (merged), PR #326 (merged), PR #336 (merged), PR #337 (merged), PR #339 (merged), `designs/author-attestation-design.md` (revision 10, branch `design/author-attestation-rev3`) |
| Review | Adversarial review of revision 1 (PR #327 comment 7303845795), of revision 2 (comment 7304126285), of revision 3 (comment 7304353536), of revision 4 (comment 7304492425), of revision 5 (comment 7315810564), of revision 6 (comment 7316234174), of revision 7 (comment 7316555059), of revision 8 (comment 7316725177), of revision 9 (comment 7316825595), of revision 10 (comment 7316919638), of revision 11 (comment 7316967287), and of revision 12 (comment 7329707554), whose fixes and those of its follow-up review (comment 7329751391) are part of revision 12 |

## Summary

An artifact ID may exist in several registry-side layers of one tenant at the same time. Each copy is stored under its own key, which adds the layer to every key that today holds only the tenant, the artifact ID, and the version. A caller that names a bare ID receives the copy from the highest-precedence layer that the caller can see and that holds a servable row of the ID. A user-defined layer that the caller owns ranks above the admin-defined layers, so a personal copy overrides the admin copy for its owner and for no other caller. A user-defined layer that the caller does not own ranks below the admin-defined layers, on every registry and for every caller, so an admin who reads with the §4.7.2 diagnostic override is served the admin copy of an ID rather than another user's personal copy.

Ingest stops reading the rows of other layers. The `ingest.collision` rejection, the admin takeover of PR #302 with its `artifact.taken` event, and the cross-layer version rules of PR #308 are removed, because no row of another layer can block, confirm, or take a row of the ingesting layer. The existence oracle that those rules confined, and the ID squatting that PR #302 answered, disappear at the source.

A client can still address one copy explicitly. Structured surfaces take a separate `layer` parameter, and surfaces that hold one string take the reference form `<id>@layer:<layer-ref>[@<pin>]`. Every response that serves or lists an artifact names the serving layer, a `load_artifact` response also lists the lower-precedence visible layers that the served copy overrides, and the HTTP validator covers the layer. A client that asks for it receives a delivery record that frames the layer, so it verifies which copy it received.

The key change makes 0.8.0 a rollback floor. The operator stops every 0.7.0 process, backs up the metadata store, any collocated vector store, and the configuration, runs the key migration, and starts 0.8.0. On Helm the Deployment is scaled to zero and the chart's migrate Job runs the migration, with neither `--atomic` nor `--rollback-on-failure`; outside the default single-node layout a start refuses an unmigrated store. A rollback to 0.7.0 closes every route, stops 0.8.0, restores that backup, starts one 0.7.0 replica, applies the access revocations, deactivations, erasures, credential rotations, and SCIM provisioning made since the backup again, and opens the routes only then. Every database write made after the upgrade is lost, and artifact content returns when each layer ingests its source again under 0.7.0. The design ships no downgrade command ([OQ-7](#oq-7-rollback)).

PR #302, PR #308, PR #314, and PR #318 are unreleased: `CHANGELOG.md` lists them under `[Unreleased]`, and `internal/buildinfo/buildinfo.go` holds `Version = "0.7.0"`. When this design lands in 0.8.0, the takeover, the stopgaps, and the PR #314 background vector repair never ship, and the upgrade path that matters is the one from 0.7.0.

Every question that earlier revisions left open was decided on 2026-12-01 and is recorded under [Decisions](#decisions). The design ships no admin control over personal copies: it has no layer key that blocks them, no admin shadow report, and no shadow audit event ([OQ-17](#oq-17-admin-signal-and-control-over-personal-overrides)).

## Changes in revision 16

Revision 16 records the user's decision of 2026-12-01 on the web UI, which accepted the web UI serving-layers design in full.

- **D6, the artifact viewer.** The viewer draws the line "Served from X. Overrides Y, Z." only where the response carries `overrides`. A copy banner and the line's links replace the layer picker: on a route that names a layer, a second read with no layer and no version names the serving layer, and the banner states both layers where they differ. The version picker and the latest check stay in the route's layer. A hidden layer and a missing layer give one "No such copy" message.
- **D6, rows.** Every search row and domain row carries a layer mark, the at-scale domain table included.
- **D3, the web UI route.** The layer part of `#/artifact/<id>[@layer:<l>][@<v>]` is the §4.2 `layer-ref`, and a malformed route goes to the catalog.
- **D15 and D16.** The §4.2 and §13.10 rows name the web UI address and the viewer sentences, and PR 11 drops the layer picker.
- **Per-copy figures (decision of 2026-12-02).** The viewer shows the usage of the copy on the page on every route, and the overlap of the copy on the page on a route that names a layer; a bare route shows the overlap of the served copy, which is the copy on that page. The §7.3.1 overlap report gains a `layer` parameter, accepted only with `artifact`, and the §8.7 usage report gains `copy_layer`, accepted only with exactly one `artifact` and without `layer`. Each answers a hidden layer as a missing one. PR 13 of [D16](#d16-implementation-plan) adds both, and [D10](#d10-existence-oracle-analysis) lists them.
- **Additions beyond the approved design.** The approved design of 2026-12-01 did not state these items, which the spec states and PR 11 builds:
  - the banner's failure branch, which names the route's layer when the second read fails, is refused, or names no layer, so a non-served copy is never shown without notice;
  - the stricter malformed routes: an empty version part, a layer part that is not in the canonical encoding, and an ID or version that does not decode;
  - the `layer-ref` encoding of the layer part, in place of `encodeURIComponent`, at the requester's instruction;
  - the held page, which survives a `registry.not_found` only when it shows the same layer's copy;
  - the per-copy overlap and usage figures, which the user approved on 2026-12-02.
- **The second read and §8.7.** The second read counts as a load of the served copy, as the viewer's latest-version read already does. A `HEAD` counts as a load as well (§8.7), so the spec accepts the count.

## Changes in revision 15

Revision 15 records the user's decision of 2026-12-02 (option B) on sync against a registry before 0.8.0, which spec PR #368 states. It supersedes the earlier answer to OQ-11 for the layer that sync takes from its manifest.

- **OQ-11, D6, and D4, implicit layer names.** A layer that comes from a registry response, the `layer` of a sync-manifest entry, is named implicitly. Server-source sync, its override, and a render accept a version 2 record for it while `require_layer_verification` is `false`, so a 0.8.0 consumer syncs from a 0.7.0 registry (D16 row 8). A layer from the caller or configuration, including a qualified include, a qualified `--add`, and the toggle it records, is named explicitly and refuses version 2.
- **D4, the checks on such a record.** Sync refuses a version 2 record whose `layer` member names another layer than the entry. The lock records the record version floor `delivery_record: 3` once the target has written an artifact from a version 3 record, and while it is set every version 2 record fails the target before it writes. Within one materialization of a target, a version 2 record is also refused when another load of that materialization received version 3.

## Changes in revision 14

Revision 14 corrects three errata that PR 6 and PR 7 recorded. The spec is authoritative.

- **D6 and OQ-11, the consumer rule.** A consumer requires delivery record version 3 on every response when its `require_layer_verification` setting is `true` (§4.7.10 *Layer verification setting*), rather than when its `min_server_version` is `0.8.0` or later. The setting is `false` by default and independent of `min_server_version`, and 0.9.0 requires version 3 on every response and removes the setting (issue #345).
- **D6, the framed value count.** Version 3 frames 11 fixed values and version 2 frames 10, each plus 2 per resource.
- **D10, neighbour crowding.** The table of pre-existing channels lists the overlap computation's top-N neighbours, which are chosen across the tenant before visibility applies.

## Changes in revision 13

Revision 13 brings the design in line with the spec on `feature/same-id-layer-reuse` after three spec PRs. The spec is authoritative, and the sections below describe it rather than restate it.

- **#349, mark reset edges.** PR 12 of [D16](#d16-implementation-plan) and the return to 0.8.0 of [D11](#d11-migration-and-rollback-floor) follow §4.7.11 and §7.3.1:
  - The restore sends no `to_commit` for a `local` layer, because a `local` layer relies on the mark alone. The return's check skips `attested_commit` for such a layer.
  - The command recognizes the saved file as a layer object by its `id` and `source_type`, and refuses a malformed file or an `attested_commit` that `to_commit` would refuse.
  - A record write that advances the mark also compares the trust policy, and the link write compares the claim and the policy even with an empty plan.
  - §4.7.11 states every break-glass order and the equal-reset case.
  - A reset-only update records `layer.attestation_mark_reset` alone.
  - The return's commands use `podium layer update --id <id>`.
- **D15.** The rows of §4.7, §4.7.11, §6.10, §7.3.1, §8.1, §13.4, and §13.12 name the changes of the three PRs, and a §8.4 row is added. The §4.7.11 row points to §4.7.11 for the break-glass orders instead of summarizing them. The §6.10 row also names the `delivery_record` constraint of `materialize.request_mismatch`, which the spec commits `803e31d2` and `770dbd2e` of #343 added and which the row had left out.
- **D16 PR 12.** The row points to §4.7.11 for the break-glass orders and the *Mark reset* and *Re-evaluation* sentences instead of restating them. It keeps the store method that the one-write update needs and the claim hand-back of the requested cycle, and it adds the custom-source-type case of §7.3.1.
- **D11 tables.** The `vector-keys-1` row of *Migrations and their records*, the *Up, per store* table, and the run-order paragraph state the capture on every store, the backfill of every collocated table found, and the backstop re-run and index drop.
- **Return to 0.8.0.** The return names the custom-source-type case, and its reason for PR 12 describes the reset before PR 12 in the past tense.
- **#351, the bind condition.** A start on the SQLite store in the directory of the signing key file runs a key migration part that changes the store only after it binds its listen address (§13.4). [D11](#d11-migration-and-rollback-floor) refers to the bind condition where it describes that start.
- **#355, vector re-key and the table rule.** [D7](#d7-vectors), [D11](#d11-migration-and-rollback-floor), and PR 5 of [D16](#d16-implementation-plan) follow §4.7, §8.4, §13.4, and §13.12:
  - A newer write marks the entry before its backend write.
  - The drain runs in five steps, and an outbox completion is conditional on the enqueue it read.
  - The work list is captured on every store, and purges, the deprecated-version purge included, delete the purged versions' vectors, the entries, and the old IDs.
  - `vector-keys-1` decides by the vector table it reaches. It refuses with `config.vector_store_unavailable` while a part lacks its record, and skips an unreachable database once every part is recorded.
  - A backstop re-runs every part over an old-form table, and once `layer-copies-1` is recorded the transitional index is dropped.
  - A first run's vector source is unambiguous. A re-run after `layer-copies-1` deletes an ambiguous artifact vector without a layer.

## Changes in revision 12

Revision 12 applies the decisions of 2026-12-01 on every open question. OQ-7 was decided earlier and is unchanged. The entry includes the fixes for the adversarial review of revision 12 (comment 7329707554) and for its follow-up review (comment 7329751391).

- **Decisions.** *Open questions* becomes [Decisions](#decisions). Each entry keeps its number and states its decision of 2026-12-01 in place of a recommendation. Every entry except OQ-2 keeps its anchor: OQ-2's heading becomes *User-defined layers the caller does not own*, which changes its anchor from `#oq-2-user-defined-layers-on-a-bypass-registry` to `#oq-2-user-defined-layers-the-caller-does-not-own`, and the one link inside the document follows it. OQ-1, OQ-3 to OQ-6, OQ-8 to OQ-16, and OQ-18 are decided as revision 11 recommended: option B for every pair of layers, no fall-through for a pin, a lint error for a qualified authored reference, the scope refusal, `overrides` listing visible layers only, the ranking signal, the filesystem and lint rule, the release in 0.8.0, per-request negotiation of the delivery record, refusal under a consumer `require` rule, qualified includes and `--add`, which OQ-13 now states as keeping them, per-layer revision marks, the proposal pipeline, the accepted layer-ID oracle, and the scope fix shipped now as its own PR.
- **OQ-2, one rule for layers the caller does not own.** [D1](#d1-resolution-rule) states one general rule with no deployment mode as its reason: a user-defined layer that the caller does not own (`U`) ranks below the admin-defined layers. The §4.7.2 admin diagnostic override, which every registry that verifies identity offers, justifies it. A bypass registry needs no rule of its own, because no caller of such a registry has a verified subject, so no caller owns a layer. The `config.identity_provider_removed` start refusal (§4.6, §13.2.3, §13.10) is context: it bounds where a bypass occurs. The *Admin diagnostic override* and *Bypass registries* paragraphs of D1 become one paragraph, *Layers the caller does not own*, and the D1 example gains a row for an admin who loads with `as_admin=true`. The `E` line of D1 and the *Canonical encoding* paragraph of [D3](#d3-client-visible-identifiers) name the admin diagnostic override beside the §4.6 bypass, because `adminVisibleManifests` on `main` admits rows with an empty layer. The OQ-2 heading is renamed after its decision.
- **OQ-17, dropped.** The admin-defined layer key `user_overrides: allow | deny`, the admin shadow report (`GET /v1/admin/shadows` and `podium admin shadows`) with its `admin.visibility_override` event, and the operator audit event `artifact.shadowing` are removed. D1 loses the set `D` and the insertion of `O` below a `deny` layer, so the order is `O`, then `A`, then `U`, then `E` for every ID, and its example loses the rows that set `user_overrides: deny`. The Non-goals gain the dropped control. The Goals, the Key terms (the term *Shadow*, and the *Owned layer* sentence, which names the admin override), the example's note on `user_overrides`, the shadow event of [D8](#d8-ingest-under-per-layer-keys), the shadow rows of [D10](#d10-existence-oracle-analysis), the `user_overrides` row of [D12](#d12-mid-session-changes-and-revision-marks), the §4.6, §7.3.1, and §8.1 rows of [D15](#d15-spec-sections-that-change), the scope and tests of PR 9, and the scope of PR 10 in [D16](#d16-implementation-plan) change with it. No PR of the plan becomes empty, so the numbering is unchanged.
- **Header and Summary.** The header Decision row names option B for every pair of layers and records the decisions and the drop of OQ-17. The Summary replaces the sentence on admin-defined layers that refuse personal copies with the rank of layers the caller does not own, and a new last paragraph points to [Decisions](#decisions) and states what OQ-17 dropped.
- **D15 and D16.** The §7.3.1 row of D15 states that layer IDs are not secret, which the decision on [OQ-16](#oq-16-layer-ids-as-a-registration-oracle) requires. D16 states that PR 1 ships now as its own PR ([OQ-18](#oq-18-fixes-that-can-ship-now)).

## Changes in revision 11

Revision 11 addresses the review of revision 10 and changes no behavior.

- **S1, break-glass during a freeze.** The PR 12 row and the §4.7.11 sentences state both orders of a running break-glass reingest against the reset. When the reset comes first, the cycle's record write fails the compare, the cycle ends there and stores nothing, and the layer waits for the window to end or for another break-glass run. When the record write came first, the cycle finishes under the old policy and keeps its content. The sentence that the update displaces no break-glass cycle is removed, and the test is split into the two orders.

## Changes in revision 10

Revision 10 addresses the review of revision 9. Revision 11 replaced R2's statement that a running break-glass reingest is not displaced with both orders of that reingest against the reset. The decision of 2026-12-01 stands, and the rollback keeps its 6 steps and the return its 3.

- **R1 and R2, the claim.** PR 12's update stores the policy, the cleared mark, and the recorded commit in one write and takes no ingest claim. The requested cycle claims the layer the ordinary way, so no claim is handed between the update and the cycle (R1), and a break-glass reingest that runs during a freeze window is not displaced (R2). The compare in `WriteLayerAttestation`, which advances the mark only while the stored mark and commit equal what the cycle read at its claim, keeps an earlier cycle from writing its mark over the restored commit. §4.7.11 states that the content such a cycle already wrote stays, and the return procedure still holds, because no cycle can be running during it. The in-progress-cycle test asserts that the restored commit survives through the compare, and a test covers a break-glass reingest during a freeze. A claim is not needed: it would add nothing to the mark that the compare does not already protect, and it is what opened R1 and R2.
- **Nit.** PR 12 states that `Ingest` checks a freeze window for every cycle before it claims, and that the reingest handler carries the break-glass override.

## Changes in revision 9

Revision 9 addresses the review of revision 8. Revision 10 replaced Q2's new ingest claim with a write that takes none. The decision of 2026-12-01 stands, and the rollback keeps its 6 steps and the return its 3.

- **Q1, unregistrations.** Rollback step 4 unregisters again, with `podium layer unregister <id>`, each layer that step 1 lists as unregistered after the backup, before the reingests, so a layer that 0.8.0 removed does not serve again when the routes open.
- **Q2, the claim.** PR 12 applies the policy, the cleared mark, the recorded commit, and a new ingest claim for the requested cycle in one store write, as `ClaimLayerIngestWithReset` does for a reingest. A cycle that claimed the layer earlier cannot write its mark over the reset. PR 12 tests that case.
- **Q3, freeze windows.** PR 12 matches `main`: a freeze window blocks no layer update, so an update that carries a reset is stored at once. The freeze test is removed, and the §4.7.11 change states the rule.
- **Nits.** The `layer_roots` description is corrected. The floor `PATCH` applies to a multi-tenant registry, and a single-tenant registry takes its floor from the restored configuration. The form-test wording states that the capture and the backfill read rows to find their work.

## Changes in revision 8

Revision 8 addresses the review of revision 7. The decision of 2026-12-01 stands, and the rollback keeps its 6 steps and the return its 3.

- **P1, the whole policy and the floor order.** Rollback step 1 saves each layer's whole object with `podium layer show <id>`, which works for a layer with no requirement and holds `trust_mode`, `trust_requirements`, `trust_require_types`, `trust_layer_root`, `attestation_mark`, and `attested_commit`; the requirements file is no longer used. Return step 2 sets the tenant floors first, because a floor update requests no cycle and a layer with no mode of its own resolves through the floor. It then restores each layer with `podium layer update <id> --restore-trust-from <id>.json`, and compares every policy member and the attested commit with the saved object. PR 12 carries every policy member with the mark reset and the recorded commit in its one store write.
- **P2, the form test.** A start runs any missing part whose checks find nothing to change, which writes only its record, and refuses with `config.layer_keys_migration_required` only a part that must change a key, an index, or rows, outside the default single-node layout. A fresh store migrates at any start, a failed first start included, and a 0.7.0 store is refused whatever rows it holds, so N6 stays closed. The check decides by table form and reads no `tenants` row, so its place relative to `bootstrapDefaultTenant` does not matter.
- **Nits.** The per-store row for managed backends no longer reads `domains`. The revision 6 history notes that revision 7 replaced its L5 item. Rollback step 3 deletes the completed `layer-keys` migrate Job.

## Changes in revision 7

Revision 7 addresses the review of revision 6 and shortens the rollback from 11 steps to 6 by keeping every route closed until every change is applied again. The decision of 2026-12-01 stands: no downgrade command, and no lease, fence, or live gate.

- **N1, routes.** *Closed routes* defines the closure once: every `helm upgrade` of the rollback and the return passes `ingress.enabled=false` and `service.type=ClusterIP`, Argo CD keeps the same values committed, and routes outside the release are removed. The rollback starts 0.7.0 with `helm upgrade` and the 0.7.0 chart, because `helm rollback` reapplies the earlier revision's Ingress and Service. The return runs its upgrade with the closed values and opens in its last step.
- **N2, SCIM.** 0.7.0 runs with one replica until the routes open, and the provisioning cycle runs through a route that admits only the identity provider and only `/scim/v2/`. A second replica starts with a copy of the first replica's SCIM file; the per-replica directories that 0.7.0 keeps afterwards are stated as a 0.7.0 limit.
- **N3, policy and mark.** PR 12 lets `podium layer update` carry `--reset-attestation-mark` and `--to-commit` with the policy flags and applies all of them in the update's one store write, so the cycle that the update requests reads the reset. The return applies each layer's policy and mark with that one command and checks the attested commit against the saved value before the routes open. A freeze window does not help, because §4.7.11 applies no reset to a reingest that a freeze blocks.
- **N4, receivers.** The rollback keeps the live webhook receiver file, whose format is unchanged since `v0.7.0`, so a receiver deleted under 0.8.0 stays deleted. The upgrade no longer backs the file up.
- **N5, DOMAIN.md on managed backends.** `vector_rekey` captures no DOMAIN.md record. The post-upgrade full `podium admin reembed`, which the upgrade notes already prescribe, rebuilds the DOMAIN.md embeddings, and each DOMAIN.md embedding write deletes the point under its old Qdrant or Weaviate ID.
- **N6, new stores.** A start migrates only the default single-node layout and a store with no row in `tenants`, `layer_configs`, or `manifests`. Revision 8 replaces the row test with a test of the table form.
- **N7, Docker Compose.** The stack runs `docker compose run --rm registry layer-keys migrate` between the build and `up`, and its rollback is stated. The upgrade-notes section joins the documentation table.
- **Nits.** The D15 §13.4 row states the claim order of D11. Tenant floors are read with `podium admin tenant list` and set with `PATCH /v1/admin/tenants/{id}`. The CLI runs with `PODIUM_SESSION_TOKEN` or `PODIUM_SESSION_TOKEN_FILE` through a port-forward. The refused start carries `config.layer_keys_migration_required`, added to §6.10. The schema setup that every open runs, `migrate-to-standard`'s source open included, stays additive on old-form tables.

## Changes in revision 6

Revision 6 addresses the review of revision 5. Revision 7 replaced L5's restore of the webhook receiver file with keeping the live file. Revision 6 keeps the decision of 2026-12-01: there is no downgrade command, a rollback restores the backup, and no lease, fence, or live gate returns.

- **M1, the chart.** `migration.mode` gains the value `layer-keys`, which renders the migrate Job with `podium-server layer-keys migrate`, no plan digest, and the existing `replicaCount: 0` and `previousImage` checks. The Helm and Argo CD sequences are stated. Outside the default single-node layout, a start with a missing part exits and names the command, as a start over a store that needs `sign-stored-rows` does, so no part runs under the startup probe of a serving pod ([D11](#d11-migration-and-rollback-floor)).
- **M2, vector parts.** `vector-keys-1` runs one part per tenant, each reading only that tenant's rows, and a final key part for pgvector and sqlite-vec. A killed run resumes, and the lock table does not grow with the number of tenants. PR 5 gains the scale and resume tests ([D7](#d7-vectors), [D16](#d16-implementation-plan)).
- **M3, rollback that fails closed.** The rollback records the security changes made after the backup, keeps 0.7.0 unreachable to clients and webhooks, applies revocations, deactivations, narrowed visibility, erasures, credential and secret rotations, and a full SCIM provisioning cycle again, and only then opens the routes. *Return to 0.8.0 after a rollback* sets the trust policies and floors again and resets each attestation mark with `--reset-attestation-mark --to-commit` before the routes open. It replaces the rollback bullet of *Signing and attestation in the registry* ([D11](#d11-migration-and-rollback-floor)).
- **L1.** Every build from PR 4 on refuses a store that holds a record of an unknown `layer-keys-`, `vector-keys-`, or `layer-copies-` migration, with `config.store_from_newer_release`. The guard is one read and one test.
- **L2.** The SQLite behavior under a concurrent run is stated: a 5-second busy timeout, then a failed run that a later run repairs. A part in a separate pgvector database takes `pg_advisory_xact_lock` first.
- **L3.** The collocated backfill tells artifact vectors from DOMAIN.md vectors by version, and deletes an artifact vector only when no manifest row holds it and an `@domain:<layer>` vector only when no `domains` row holds it. It keeps the per-layer DOMAIN.md vectors, and it deletes the 0.7.0 `@domain` vectors, which `main` already reads none of and which the post-upgrade `podium admin reembed` replaces. The suggested fix, queuing `domain_embeddings_pending`, does not apply: that table marks DOMAIN.md embeddings pending deletion (`SetDomainEmbeddingPending`, `persistDomains`), and no queue of DOMAIN.md embeddings to write exists.
- **L4.** Every write of a row's new ID deletes the row's `vector_rekey` entry and old ID, and a drain whose entry was removed meanwhile queues the row for an embedding.
- **L5.** The rollback inventory adds `attestation_roots`, `vector_rekey`, and the webhook receiver file, and treats `domain_embeddings_pending` as a table that 0.7.0 does not have. Both procedures back up and restore the receiver file.
- **L6.** Both procedures back up and restore `registry.yaml`, the environment, and the Helm values file.
- **L7.** `migrate-to-standard` runs the target's migrations, copies no `vector_rekey` entry, and accepts a 0.7.0 source. §13.10 joins D15 and the Extends list.
- **L8.** The list of statements on `main` that become false adds `upgrading.md` *How migrations run* and *Rolling back*, *Later upgrades*, *GitOps controllers*, and the first paragraph of spec §13.4.
- **Nits.** The rollback floor states both store states. The tenant paragraph no longer claims that no tenant is created during a run. The upgrade notes the Helm revision. The consumer sentence matches rollback step 11. `podium admin reembed` needs an admin credential per tenant. The revision 3 history notes that revision 4 replaced its single transaction.
- **Releases inside the plan.** A release cut inside the plan makes each later release that first carries `vector-keys-1` or `layer-copies-1` a full-stop upgrade and a rollback floor, which the L1 guard backs ([OQ-10](#oq-10-release)).

## Changes in revision 5

Revision 5 applies the decision of 2026-12-01, "(a). No downgrade command", and removes what existed only for the downgrade or for switching ingest rules on running replicas.

- **Downgrade removed.** A rollback to 0.7.0 is the restore of the backup taken before the upgrade. Revision 5 removes `layer-keys downgrade`, `layer-keys release-claim`, and `layer-keys upgrade`; the `layer-keys-downgrade` claim and the `layer-keys-downgraded` marker; the downgrade's checks, refusals, per-part restore, resume, and worked example; `registry_leases`, process leases, heartbeats on the database clock, and write fencing; the `manifests.admitted_copy` column, which only the downgrade read; and `idx_manifests_tenant_artifact`, which served only the `admitted_copy` probe and the downgrade checks. The tests that the plan listed for these are removed ([D11](#d11-migration-and-rollback-floor), [D16](#d16-implementation-plan)).
- **Copies gate removed.** Ingest no longer reads a `layer-copies-1` record per cycle and per write, and the drain no longer applies it. The code of PR 10 holds the per-layer rules only. The transitional unique indexes on `(tenant_id, artifact_id, version)` stay until PR 10, whose migration `layer-copies-1` drops them before the process serves. Revision 4's R1 and R2, and the `admitted_copy` part of R3, are withdrawn ([D8](#d8-ingest-under-per-layer-keys)).
- **The final copies step.** `layer-copies-1` requires `vector-keys-1` and does not wait for the managed-backend work list `vector_rekey` to drain. A release that carries PR 10 without PR 4 is a full-stop upgrade and a rollback floor of its own. [D11](#d11-migration-and-rollback-floor) states the choice and the reasons.
- **Migration bookkeeping.** The gate records are removed. Each migration runs as parts, one per Postgres org schema and one for `public`, and one for the whole store on SQLite, whose tables hold every tenant. Each part claims its record in its own transaction, and a start serves only after every part has committed. The per-part record stays, because it serializes concurrent starts and lets a killed start resume. A tenant creation rebuilds a schema that an earlier failed creation left in the old form ([D11](#d11-migration-and-rollback-floor)).
- **Rollback procedure.** The design states the backup, the restore, and what a rollback loses, verified against the tables of the metadata store on `main` ([D11](#d11-migration-and-rollback-floor)).
- **Vectors.** A purge deletes the old vector ID of each `vector_rekey` entry it removes and never deletes a vector by `(tenant, id, version)` alone, which replaces the layerless key deletion of PR #314. The design states the purge ordering that review finding S6 found ([D7](#d7-vectors)).
- **Current state at `50f2c911`.** PR #336 and PR #339 key and bound the session pins, PR #337 keys the podium-mcp revision marks by credential scope, PR #326 scopes the attestation cache, and PR #325 is merged. [C3](#c3-read-path), [C10](#c10-consumers), [C14](#c14-upgrade-and-deployment-facts), [D4](#d4-pins-sessions-and-lock-files), [D12](#d12-mid-session-changes-and-revision-marks), [D13](#d13-paths), [D16](#d16-implementation-plan), and [OQ-18](#oq-18-fixes-that-can-ship-now) are updated.
- **Review of revision 4.** S1 (fencing), S3 (the shared SQLite index under the gate), S4 and S5 (the drain as the gate trigger and the window it opened), and S7 (fencing scope) lapse with the removed machinery. S2 (the Helm `--timeout` and `helm rollback`) is answered in the procedure of [D11](#d11-migration-and-rollback-floor), and S6 in [D7](#d7-vectors).
- The Summary, the Goals, [D2](#d2-storage-keys), [D10](#d10-existence-oracle-analysis), [D15](#d15-spec-sections-that-change), [OQ-7](#oq-7-rollback), and [OQ-10](#oq-10-release) are updated to match.

## Changes in revision 4

Revision 4 addresses the review of revision 3. Revision 5 withdraws R1, R2, and the `admitted_copy` part of R3, and replaces the gate records of R4; the items stay as history.

- **R1, the copies gate.** Ingest reads its tenant's `layer-copies-1` record in the transaction that claims each cycle and in each manifest write, and keeps every cross-layer check while the record is absent. The record commits with the drop of the tenant's transitional index, so every replica switches rules at that commit and at no process start. The drain applies `layer-copies-1` in the transaction that removes the last `vector_rekey` entry, and a collocated store applies it before serving. The code that admits copies sets `admitted_copy` whether or not the record exists.
- **R2, leases.** Heartbeats and claim times come from the database clock and are compared in SQL. A process writes its lease before it reads the claim, every store write transaction checks the writer's own lease, so a lapsed process stops writing, and each refresh deletes expired leases. A claim whose holder's lease has expired is stale; `layer-keys release-claim`, a rerun of the downgrade, and `layer-keys upgrade` remove it.
- **R3, revival.** `admitted_copy` is set on every transition to servable that ingest performs, the revival of a tombstoned row in place included. A layer restore leaves it unchanged.
- **R4, transactions.** The up-migration and the downgrade run one transaction per tenant and finish with a gate record, so a run that stops partway resumes where it stopped. The Helm upgrade runs the migration as a hook Job with no probe.
- **R5.** PR 1 and PR 2 stay independent. PR 2, the session keys, is in progress as its own fix, because it fixes a defect of `main` today.
- **R6, drain race.** The drain checks the row again after the backend write and deletes the new point when the row is gone ([D7](#d7-vectors)).
- **R7, groups.** The shadow event and the shadow report evaluate the owner's view with the routed tenant's directory groups only, and the design states that limit ([OQ-17](#oq-17-admin-signal-and-control-over-personal-overrides)).
- **Nits.** [D1](#d1-resolution-rule) states that a low `deny` layer places every higher admin-defined layer above the owner's copies. Scope parsing refuses `layer:` in any letter case.

## Changes in revision 3

Revision 3 addresses every finding of the re-review of revision 2. Revision 4 replaced the single up-migration transaction of N2 with parts, and revision 5 removes the downgrade that N1 and N2 describe; the items stay as history.

- **N1, downgrade scope.** The downgrade refuses only on states 0.7.0 cannot represent: an `(artifact_id, version)` held by rows of two layers, and servable rows of one ID in two layers where at least one row was admitted as a second copy, which a new per-row marker records. Tombstones, restores, and rows that earlier releases admitted no longer trigger it. `--drop-removed` is removed, the command applies only the §8.4 purge of rows whose recovery window has ended, and it reports the window end of any row that blocks it.
- **N2, downgrade atomicity.** Every 0.8.0 process holds a lease row while it runs. The downgrade writes a claim that blocks new 0.8.0 starts, waits for every lease to expire, checks every tenant and every keyed table, `vector_pending` and the collocated vector tables included, and restores every key in one transaction. A vector database that is not the metadata database is handled in an order that makes a failure resumable. The up-migration also runs in one transaction, so a failed start leaves no tenant half-migrated.
- **N3, `user_overrides`.** The resolution order is restated formally per ID. A `deny` layer moves only the caller's owned layers below itself, and the admin-defined layers keep their configuration order ([D1](#d1-resolution-rule)).
- **N4, plan.** Each migrating PR has its own completion record. A transitional unique index keeps `(artifact_id, version)` unique across layers until the PR that admits copies, so the vector migration has a unique source on any store. [C16](#c16-second-copies-that-exist-today) states which second copies already exist and what callers see in each PR. The PR that changes which copy a caller gets lands after the consumers, and the former PR 4 is split ([D16](#d16-implementation-plan)).
- **N5, scopes.** `parseScope` refuses only a version part that begins with `layer:` or holds a second `@`, so `@1`, `@*`, and every scope form valid today keep working. The fix can ship on its own now ([OQ-5](#oq-5-layer-qualifiers-in-oauth-scopes), [OQ-18](#oq-18-fixes-that-can-ship-now)).
- **N6, validator.** The entity tag covers the delivery-record version and `overrides` as well, and a `HEAD` revalidation compares the full entity tag, which covers the attestation members ([D6](#d6-naming-the-serving-layer-and-revalidation)).
- **N7, shadow signals.** The shadow report is an audited admin override that emits `admin.visibility_override` and covers the routed tenant only. `artifact.shadowing` fires only when an admin-defined layer that the owner can see holds the ID, so its effect on the audit budget depends on nothing the owner cannot see ([D8](#d8-ingest-under-per-layer-keys), [OQ-17](#oq-17-admin-signal-and-control-over-personal-overrides)).
- **N8, re-key drain.** Each `vector_rekey` entry records the row's content hash. The drain moves a vector only while a row with that layer, ID, version, and hash exists, and the purges delete the entries of the rows they remove ([D7](#d7-vectors)).
- **N9, negotiation errors.** A version 2 answer to a layer-qualified request reports `details.constraint: "delivery_record"` with the served and required versions, and names an older registry. The upgrade notes name the revision-mark refusal that a 0.7.0 podium-mcp meets ([D6](#d6-naming-the-serving-layer-and-revalidation)).
- **N10, package digests.** [D9](#d9-attestation-storage-and-reads) states that rows without a stored package digest can remain after the fill, as §13.4 allows, and what the bundle read does for them.
- **N11.** The scope fix and the session-key fix are independent of the key change and can ship now.

## Changes in revision 2

Revision 2 addresses every finding of the adversarial review of revision 1. Revision 5 removes the downgrade that H1 describes; the item stays as history.

- **H1, downgrade.** The downgrade groups rows by ID. It refuses, writes nothing, and lists every ID that more than one layer holds, because no choice of one copy preserves what every caller could load. The example states what `alice`, `bob`, and `carol` see under each choice.
- **H2, full stop.** 0.8.0 is declared a rollback floor in the vocabulary the upgrade notes already use. The design states the Helm procedure, the replica behavior, the startup-probe budget, and the statements on `main` that become false, and the PR that changes the keys carries those documentation changes (PR 4 in the numbering of revision 3) ([D11](#d11-migration-and-rollback-floor), [D16](#d16-implementation-plan)).
- **H3, validator.** The entity tag covers the layer and the ingest time, and `HEAD` reports both, which podium-mcp compares before it keeps a cached record ([D6](#d6-naming-the-serving-layer-and-revalidation)).
- **H4, PR #314 repair.** The background repair is retired. Its work moves into the pre-serve key migration and a re-key work list captured before the manifest keys change, and `vector.RowKey` gains the layer ([D7](#d7-vectors)).
- **M1, overlap.** The overlap computation works per copy and reads only the cycle's own copies at ingest. The overlap report goes through the choke point ([D8](#d8-ingest-under-per-layer-keys)).
- **M2, scopes.** Revision 1 claimed that a layer-qualified scope grants nothing. That claim was false: `parseScope` stores the text after the first `@` unparsed, and `AllowsRead` ignores it. The design now refuses such a scope in `parseScope` and pins the reproduction in a test ([D3](#d3-client-visible-identifiers), [OQ-5](#oq-5-layer-qualifiers-in-oauth-scopes)).
- **M3, delivery record.** Version 3 is negotiated per request. A client that asks for it receives it, and every other client receives version 2 ([D6](#d6-naming-the-serving-layer-and-revalidation), [OQ-11](#oq-11-the-delivery-record-version)).
- **M4, sessions.** Session pins are keyed by tenant and caller, and D1, D4, and D9 state one session rule ([D4](#d4-pins-sessions-and-lock-files)).
- **M5, attestation reads.** `linksVisible` compares the layer, §7.3.5 and the attestation design change with it, and the attestation-link backfill applies to `main`-only data ([D9](#d9-attestation-storage-and-reads)).
- **M6, framing and in-memory keys.** The sign-stored-rows plan digest frames the layer under a new tag with a total order, `rereadRow` matches the layer, and every in-memory `(id, version)` key is listed ([C13](#c13-in-memory-id-version-keys-and-tenant-wide-reads), [D8](#d8-ingest-under-per-layer-keys)).
- **M7, PR order.** The plan is sequential, and main is shippable after each PR: the consumers update before ingest admits a second copy ([D16](#d16-implementation-plan)).
- **Lows.** Layer order ties break by byte order in Go on every store (L1). Qdrant and Weaviate move to SHA-256-derived IDs and copy stored vectors (L2). The migration has a claim, a transaction, and a completion rule per tenant, and `migrate-to-standard` records it (L3). The layer-ID registration answer is recorded as an accepted pre-existing oracle with its rationale (L4, [OQ-16](#oq-16-layer-ids-as-a-registration-oracle)). The canonical percent-encoding, the empty layer, the web route parser, and the control-character rule are stated (L5). The current-state claims are corrected (L6). Admins get a shadow report, an operator audit event, and a per-layer `user_overrides` key (L7, [OQ-17](#oq-17-admin-signal-and-control-over-personal-overrides)).

## Goals

- Store several copies of one artifact ID, one per layer, with no key shared between layers.
- Resolve a bare ID per caller to the highest-precedence visible copy, with the caller's own personal layers above the admin layers and every other personal layer below them.
- Fix the exact storage keys, wire identifiers, paths, and URLs before any code is written.
- Give pinned consumers a way to stay on one copy, so a pin never moves between layers without the consumer asking for it.
- Name the serving layer in every response, in the HTTP validator, and in the web UI.
- Remove every path by which a caller learns whether an ID, a version, or content exists in a layer that the caller cannot see, including ingest answers, errors, counts, search, overlap diagnostics, the deleted-layer listing, change events, and attestation reads.
- Migrate every store forward in place before the first 0.8.0 process serves, state the operator procedure, and state the rollback to 0.7.0, which restores the pre-upgrade backup, with what it loses.
- Keep main shippable after each implementation PR.

## Non-goals

- A downgrade of a store that 0.8.0 has written ([OQ-7](#oq-7-rollback)).
- The layer-ID registration answer ([OQ-16](#oq-16-layer-ids-as-a-registration-oracle)). It discloses that a layer ID is taken, and nothing about the artifacts of the layer.
- Quantity channels that predate this design: the tenant-wide storage figure that the storage quota check at ingest compares, and the timing of content-addressed object writes. [D10](#d10-existence-oracle-analysis) lists them.
- The workspace local overlay (§6.4). It stays the highest-precedence source in a consumer's view and keeps its own collision rule.
- An admin control that keeps personal copies from overriding an admin copy, and an admin report or audit event of such overrides ([OQ-17](#oq-17-admin-signal-and-control-over-personal-overrides)).
- Binding a delivery record to the identity it was served to. [D12](#d12-mid-session-changes-and-revision-marks) records the residual replay risk.

## Key terms

- **Copy.** The stored rows of one artifact ID that one layer contributes. A copy holds one or more versions.
- **Servable row.** A row that a read path may serve: not soft-deleted, and not retired under the §4.1 removed-type rule or the §4.6 no-inheritance rule. `servableRows` in `pkg/registry/core/servable.go` applies this filter today.
- **Owned layer.** A user-defined layer whose stored owner equals the caller's verified subject. Outside the bypasses of §4.6 and the §4.7.2 admin diagnostic override, a caller sees a user-defined layer only when it owns it.
- **Resolution order.** The order of the caller's visible layers that resolution walks, highest first. [D1](#d1-resolution-rule) defines it.
- **Serving layer.** The layer of the copy that a read serves to a caller for an ID.
- **Overridden layers.** The visible layers below the serving layer that hold a servable row of the same ID.
- **Layer-qualified reference.** A reference that names the layer of the copy it addresses.
- **Layer reference** (`layer-ref`). The canonical textual form of a layer ID inside a reference, defined in [D3](#d3-client-visible-identifiers).
- **Part.** One transaction of a migration: one Postgres org schema, Postgres `public`, a whole SQLite metadata store, or a vector database other than the metadata database ([D11](#d11-migration-and-rollback-floor)).

## Example used throughout

Tenant `acme` has these layers, lowest precedence first:

| Layer | Class | Visibility | Holds `finance/ap/pay-invoice` |
|:--|:--|:--|:--|
| `org-defaults` | admin-defined | `organization: true` | `1.0.0` |
| `team-finance` | admin-defined | `groups: [acme-finance]` | `1.0.0` (other bytes), `1.2.0` |
| `alice-personal` | user-defined, owner `alice` | `users: [alice]` | `1.3.0` |
| `bob-personal` | user-defined, owner `bob` | `users: [bob]` | none |

`alice` and `bob` are members of `acme-finance`. `carol` is a verified member of `acme` outside that group. `dave` sends no credential. `erin` is a tenant admin of `acme` (§4.7.2) with no personal layer and no group membership.

---

## Current state

Every statement in this section was read from the code on `origin/main` at `50f2c911`, or from the tag named. Statements that could not be verified are marked.

### C1. Manifest rows

| Store | Key | Where |
|:--|:--|:--|
| SQLite | `PRIMARY KEY (tenant_id, artifact_id, version)`; `layer TEXT NOT NULL DEFAULT ''` is a plain column | `pkg/store/sqlite.go`, `applySchema`, table `manifests` |
| Postgres | The same key, per org schema (`org_<id>`) | `pkg/store/postgres.go`, `orgTableStmts` |
| Memory | Map key `mkey(tenant, artifact, version)` = `<tenant>/<artifact>@<version>` | `pkg/store/memory.go`, `mkey` |

Indexes: `idx_manifests_tenant_type (tenant_id, type)` and `idx_manifests_tenant_layer (tenant_id, layer)`. SQLite keeps every tenant in one `manifests` table; Postgres keeps one per org schema.

Writes use `INSERT ... ON CONFLICT (tenant_id, artifact_id, version) DO NOTHING` and `DO UPDATE`, in `sqlite.go` and `postgres.go` on `main` and at `v0.7.0` alike, then `classifyExistingManifest` in `pkg/store/store.go`. That function reports `ErrImmutableViolation` when the stored row has another content hash or another layer, so a row of one layer blocks the same `(artifact_id, version)` for every other layer.

Every `Store` method that addresses one version takes `(tenantID, artifactID, version)` with no layer: `GetManifest`, `RehashManifest`, `SetPackageDigest`, and the outbox methods `MarkVectorPendingDone`, `MarkVectorPendingRetry`, and `MarkVectorPendingHeld`.

### C2. Ingest

`Ingest` in `pkg/registry/ingest/ingest.go` reads every row of the tenant once, soft-deleted rows included (`listManifestRows`, which calls `ListManifestsIncludingDeleted`), and groups it by artifact ID. Several rules then read rows of other layers:

- **Collision.** `crossLayerRows` and `otherLayerHold` (`autoversion.go`, `layer_class.go`) reject an artifact whose ID a servable row of another layer holds, and an authored version that any row of another layer holds, served, soft-deleted, or retired. `collisionRejection` builds `ingest.collision` with the fixed reason of `layer.Collision.Reason()` in `pkg/layer/collision.go`, which names no layer.
- **Takeover (PR #302).** For an admin-defined layer, `collisionExempt` exempts the rows of user-defined layers, and `manifestPlacer.commit` calls `Store.TakeArtifact` (`pkg/store/layer_takeover.go`). That transaction deletes every row of the ID that a user-defined layer holds, with its outbox entries, overlap records, edges, and attestation links, then stores the admin row. `recordTakeover` emits `artifact.taken` (`pkg/audit/audit.go`, `EventArtifactTaken`) and deletes the vectors through `Request.VectorDelete`, which has no other caller.
- **Versions another layer holds (PR #308).** `heldByOtherLayer`, `racedByUserRow`, and `commitConflict` answer a row of another layer as a collision, and a concurrent one as a conflict with `Concurrent: true`. The reingest response carries it as `"concurrent": true` (`pkg/registry/server/layers.go`), and `podium layer reingest` prints a dedicated line for it (`cmd/podium/layer.go`).
- **Registry-assigned versions.** `assignVersion` in `autoversion.go` reads the duplicate-content set from the ingesting layer alone, and derives `N` in `0.0.0-auto.<N>` from the highest `N` that any row of the ID carries in any layer.
- **Artifact-count quota.** `tenantHasArtifact` counts an ID once across the tenant. `Request.ArtifactCountQuota` is set by tests alone; no production caller sets it.
- **Deprecation flip.** `tenantHasNonDeprecatedVersion` decides whether a deprecated version "flipped" `deprecated: true` from the rows of every layer, and the answer decides whether `artifact.deprecated` reaches the §7.6 stream and §7.3.2 receivers.
- **Overlap diagnostic.** `IngestSemanticOverlap` (`pkg/registry/core/overlap_report.go`) calls `computeOverlapKeys`, which reads `servedArtifacts` (`semantic_overlap.go`): every servable row of the tenant collapsed to one row per ID. A stored key is computed only when the tenant-wide served version of its ID equals the key's version, and the diagnostics reach the reingest response.
- **Attestation re-evaluation.** `attestation_reeval.go` lists every row of the tenant (`ListManifestsIncludingDeleted`) and filters by layer in memory.
- **Lint references.** The prose-reference rule resolves `<id>[@pin]` against `artifactCatalog(records)` in `pkg/lint/body_rules.go`, which is the snapshot being linted. It reads no other layer.

### C3. Read path

- `visibleManifests` (`pkg/registry/core/core.go`) lists every manifest of the tenant (`ListManifests`), keeps the servable rows of the layers that `layer.EffectiveLayersWith` admits, applies `adminPrecedence`, and applies the read scopes.
- `adminPrecedence` (`pkg/registry/core/precedence.go`, PR #302) drops a user-defined row of an ID when a visible admin-defined layer holds a row of the ID. `v0.7.0` has no such rule: it resolves over every visible row of an ID.
- `LoadArtifact` collects every visible row of the ID into `candidates` and resolves the version over their union, keyed by version alone (`byVersion map[string]store.ManifestRecord`). A `sha256:` pin selects, through `contentPinMatch`, the most recently ingested candidate with that content hash, whichever visible layer holds it.
- Session pins (PR #336 and PR #339, `pkg/registry/core/session_pins.go`): `sessionKey{tenant, caller, id}` maps to a version, where `caller` is the SHA-256 digest of the authentication flag, the length-framed subject, and the `session_id` (`callerDigest`). Every unauthenticated caller is one anonymous caller. The pins are bounded per tenant by `PODIUM_SESSION_PIN_LIMIT` (default 100,000) with least-recently-used eviction, and a pin unused for longer than `PODIUM_SESSION_PIN_IDLE_TIMEOUT` (default 24 hours) is not reused. A `session_id` longer than 256 bytes is `registry.invalid_argument`. A pin is served only while `byVersion`, the caller's current view, holds it. §4.7.6 states the rule.
- `EffectiveView` (`effective_view.go`), `Catalog` (`domain_load.go`), and the listings of `load_domain`, search, usage, and overlap collapse rows to one per ID with `dedupeLatest`.
- `layerConfigs` composes admin-defined layers by `ord` below every user-defined layer, with `sort.SliceStable` on `ord` over the store's order. Postgres orders by `ord ASC, id ASC` under the database collation (`postgres.go`), and SQLite and Memory compare bytes. Two concurrent registrations can store one `ord`, because a registration writes the highest existing `ord` plus `LayerOrderStep` without a lock (`register` in `pkg/registry/server/layers.go`).
- In a bypass registry (public mode or no identity provider), `visibleManifests` passes every layer to `adminPrecedence`, so every caller sees every user-defined layer's rows unless an admin-defined layer holds the ID.

### C4. Dependency edges

Table `dependencies (tenant_id, from_artifact, to_artifact, kind, layer, deleted_at)` with no key and the index `idx_deps_to (tenant_id, to_artifact)`. `edgesFor` records `to_artifact` with the pin stripped by `version.StripPin`, so an edge names a bare ID. `DependentsOf` (`dependents.go`) returns an edge when the caller is served `from_artifact` by the edge's layer and can see both IDs. `dependencyRanking` counts in-degree across the tenant, which §4.7.3 states.

### C5. Attestation storage and reads

- `attestations`: `PRIMARY KEY (tenant_id, digest)`, with a `layer_id` column (`pkg/store/attestation_sql.go`).
- `artifact_attestations`: `PRIMARY KEY (tenant_id, artifact_id, version, predicate_type, instance, signer_issuer, signer_identity)`, no layer. Neither table exists at `v0.7.0`; both arrive with the unreleased attestation work.
- Memory: `links map[string]map[LinkKey]AttestationLink` keyed by `mkey(tenant, artifact, version)` (`attestation_memory.go`). `VersionAttestations` (`attestation_store.go`) addresses a version by `ArtifactID` and `Version`.
- `LoadAttestation` (`pkg/registry/core/attestation.go`) serves a bundle when `linksVisible` finds a link whose `(id, version)` the caller sees, and `namesHiddenVersion` withholds it when a servable row of the tenant matches a subject's `(id, package digest)` and the caller does not see that row's `(id, version)`. §7.3.5 *Serving bundles* states that "the check reads no layer from the link", and the attestation design (revision 10) states the same rule.

### C6. Vectors and the vector outbox

- Outbox `vector_pending`: `PRIMARY KEY (tenant_id, artifact_id, version)` with a `layer` column; in Postgres it lives in `public`. Memory keys it by `mkey`.
- The `vector.Provider` SPI takes the layer on `Put`, `Delete`, and `DeleteLayer` (`pkg/vector/vector.go`). `StoredVector` belongs to the optional `VectorReader` interface (`pkg/vector/stored.go`), which the managed backends implement (`managed_stored.go`). `vector.RowKey` holds `ArtifactID` and `Version` and no layer.
- PR #314 added a `layer` attribute to every vector row and applies the layer filter inside the backend query. PR #318 made the Pinecone ID per layer. PR #301 keyed DOMAIN.md vectors by layer through a reserved version.
- PR #314 also added a background repair of vectors with no layer (`internal/serverboot/vector_legacy_repair.go`, `pkg/vector/legacy.go`), with per-tenant marks in `vector_layer_marks` and `vector_layer_repairs`. It runs after the registry serves. `backfillVectorLayers` maps `RowKey{ArtifactID, Version}` to a layer, `SetLayers` rewrites `layer` from `''`, and `DeleteRows` deletes by `(tenant, id, version)` with no layer predicate. The layer purge (`deleteLayerVectors` in `internal/serverboot/store_retention.go`) calls `DeleteLayer` and then, through `LayerlessDeleter` (`legacy.go`), deletes the layerless rows keyed by each of the layer's versions (`deleteLayerlessKeys`). `legacy.go` does not exist at `v0.7.0`.
- A registration over a layer row that the store does not hold live deletes the layer ID's vectors after its write (`registrationVectorReset`, `internal/serverboot/layer_vector_reset.go`).

| Backend | Row key today | Where |
|:--|:--|:--|
| pgvector | `vec_artifacts PRIMARY KEY (tenant_id, artifact_id, version)`, `layer` column | `pkg/vector/pgvector.go`, `applySchema` |
| sqlite-vec | `vec_index PRIMARY KEY (tenant_id, artifact_id, version)`, `layer` column | `pkg/vector/sqlitevec.go` |
| Pinecone | `url.PathEscape(tenant) + "/" + url.PathEscape(layer) + "/" + id + "@" + version`; a row with no layer keeps `id + "@" + version` | `pkg/vector/pinecone_ids.go`, `pineconeID` |
| Qdrant | `fnv64(tenant + "/" + id + "@" + version)` | `pkg/vector/qdrant.go`, `pointID` |
| Weaviate | `weaviateUUID(tenant + "/" + id + "@" + version)`, FNV-64 based | `pkg/vector/weaviate.go`, `objectID` |
| Memory | tenant, then `memKey(id, version)` | `pkg/vector/memory.go` |

DOMAIN.md vectors use the domain path as the artifact ID and the version `@domain:<layer>` (`DomainVectorVersion` in `pkg/registry/core/domain_search.go`). Every backend except Pinecone therefore keys two layers' artifact rows of one `(id, version)` to one row today.

### C7. DOMAIN.md, overlap, usage, audit, and events

- `domains`: `PRIMARY KEY (tenant_id, layer, path)`; `domain_embeddings_pending`: `PRIMARY KEY (tenant_id, layer, path)`. Both are already per layer.
- `semantic_overlap_records`: `PRIMARY KEY (tenant_id, owner_id, peer_id)`; `semantic_overlap_computations`: `PRIMARY KEY (tenant_id, artifact_id)`. Neither carries a layer.
- `usage_daily`: `PRIMARY KEY (tenant_id, day, layer, artifact_id, client_kind, harness)`. A load counts under the serving layer.
- The read event `artifact.loaded` records `version`, `content_hash`, and `layer` in its context. Every not-found answer emits one `visibility.denied` event with no field that distinguishes the cases.
- `artifact.published` and `artifact.deprecated` carry `{id, version, content_hash, layer, tenant}` and `{id, version, layer}`. The §7.6 stream filters them by the subscriber's view of the event's layer. §7.3.2 receivers are tenant-wide and apply no visibility. The §7.3.2 debounce key of both events is the artifact ID.
- Audit events go to the configured sinks (`PODIUM_AUDIT_LOG_PATH`); no table of the metadata store holds them.

### C8. Object storage

Resource bodies and large manifest documents are keyed by the bare hexadecimal SHA-256 of their bytes (`persistResources` in `ingest.go`, `ManifestBodyKey` in `core.go`). The key carries no tenant, ID, or layer. `/objects/{hex}` re-checks visibility through `ResolveResourceOwner`, which accepts any visible row that holds the object. The object stores implement `Delete` (`pkg/objectstore`), and no production code calls it, so the registry deletes no object.

### C9. Wire identifiers and validators

- `GET|HEAD /v1/load_artifact?id=<id>&version=<pin>&session_id=<uuid>&as_admin=true`. The response carries `layer` (§7.2 *Other response members*), outside the delivery record.
- The entity tag is `"<content_hash>"`, extended with `+<fingerprint>` of the attestation members when the response carries them (`validatorFor`, `contentHashETag` in `pkg/registry/server/server.go`). `HEAD` reports `X-Podium-Content-Hash` and `X-Podium-Version`, and podium-mcp revalidates on the content hash (`cmd/podium-mcp/main.go`).
- `POST /v1/artifacts:batchLoad` with `{ids, session_id?, version_pins?}`. A batch entry carries no `layer` (§7.6.2 *Delivery record*).
- `GET /v1/sync/manifest` returns `{artifacts: [{id, type, version, layer, content_hash, deprecated}]}`.
- `search_artifacts` results and `load_domain` notable entries carry no layer (`ArtifactDescriptor` in `core.go`).
- MCP `load_artifact` takes `id`, `version`, `harness`, `session_id`, and `destination` (`cmd/podium-mcp/descriptions.go`). MCP resources use `podium://artifact/<id>` with the ID verbatim (`cmd/podium-mcp/resources.go`).
- References and pins (§4.7.6): `<id>`, `<id>@<semver>`, `<id>@0.0.0-auto.<N>`, `<id>@<semver>.x`, and `<id>@sha256:<64 hex>`, parsed by `version.ParsePin`. `version.StripPin` cuts at the first `@`. `filesystem.ValidateCanonicalID` refuses an empty segment, a segment holding `@`, and a segment that aliases `.git` or `.podium`. The §4.2 control-character rule refuses an ID holding a control character at ingest, with `details.constraint: "id_control_character"` (`pkg/layer/invalid.go`). No other character is reserved, so `:`, `;`, `?`, and `#` can occur in an ID segment.
- OAuth scopes (§6.3.1, `pkg/layer/scope.go`): `parseScope` cuts the resource at the first `@` and stores the rest as `Version` without parsing it. `AllowsRead` ignores `Version`, and `AllowsLoad` matches it against the resolved version through `ScopeMatchesVersion`, which accepts forms that `version.ParsePin` refuses, such as `@1` and `@*` (`pkg/layer/scope_test.go`).
- Layer IDs are free-form strings that may contain a space or a slash (comment on `webhookURL` in `pkg/registry/server/layers.go`). Whether a layer ID may hold a control character was not verified.
- The delivery record (`version.DeliveryRecord`, tag `podium/delivery-record/2`, unchanged since `v0.5.2`) frames ID, version, type, content hash, sensitivity, ingest time, the documents, and the resource hashes. It frames no layer. Every consumer recomputes it under that tag (`pkg/version/version.go`, `sdks/podium-py/podium/_delivery.py`, `sdks/podium-ts/src/delivery.ts`).
- §7.2.2: requests may carry `X-Podium-Client`, an advisory value that the registry never uses for authentication, authorization, visibility, quotas, or tenant selection.

### C10. Consumers

- **podium-mcp resolution index** (`cmd/podium-mcp/resolution_cache.go`, BoltDB at `<cache>/.resolutions/index.db`): `resolutionKey` writes `<scope>|<id>@latest` with `{resolved_version, fetched_at}` under a 30-second TTL, and `<scope>|<id>@<semver>` with `{content_hash}` as an immutable entry. The scope is a digest of the normalized registry URL, the `PODIUM_TENANT_ID` header, and the credential's identity (`scopeForCredential` in `resolution_scope.go`).
- **Revision marks** (PR #337; `internal/revmark/revmark.go`, `cmd/podium-mcp/resolution_scope.go`): `revmark.Key{Scope, Registry, ArtifactID}` is stored as `<registry>\x00<id>\x00<scope>`, where the scope is `o` or `a` followed by a digest of the registry, the tenant header, and the account of the credential (`markScopeForCredential`, `markAccount`). The account drops the claims that change at a refresh or a new sign-in. podium-mcp keeps at most 64 marks per registry and artifact ID across scopes (`MaxMarksPerArtifact`), evicts by recorded last use with opaque-credential marks first, and records a use at most once a minute. `ArtifactPrefix` is `<registry>\x00<id>\x00`, and `artifactIDOf` returns the component between the first and the second NUL. A mark in the 0.7.0 form `<registry>\x00<id>` is never read and does not count toward the cap; `podium cache reset-revisions [<id>...]` deletes it as well. Session references are kept in memory per mark scope, `session_id`, and artifact (§6.5).
- **Content cache**: `<cache>/<hex hash>/` with per-ID delivery files under `delivery/<hex sha256(id)>/` (`deliverySegment` in `cmd/podium-mcp/main.go`).
- **Attestation cache** (PR #326, `cmd/podium-mcp/attestation_cache.go`): `<cache>/attestations/<scope>/<hex digest>`, where the scope is the resolution-cache scope of the credential that fetched the bundle.
- **The `podium` CLI** keeps no artifact cache of its own; `cmd/podium/cache.go` prunes and resets the podium-mcp cache.
- **`sync.lock`** (`pkg/sync/lockfile.go`, `LockVersion = 2`): each artifact entry records `id`, `version`, `type`, `content_hash`, `layer`, `materialized_path`, `file_hash`, `merge`, `package_digest`, and `attestations`. Toggles record `id` and `version`. `ReadLock` refuses a lock whose version exceeds `LockVersion`. Lock version 2 and that refusal are unreleased: the `v0.7.0` `ReadLock` decodes with `yaml.Unmarshal` and checks no version.
- **Server-source sync** enumerates `/v1/sync/manifest`, then loads each ID with no version and no layer.
- **Materialized paths** come from the adapters and the ID. A view lists each ID once (§7.5), so two copies of one ID never reach one sync today.

### C11. Web UI

Hash routes in `web/ui/src/route.ts`: `#/artifact/<encodeURIComponent(id)>` and `#/artifact/<encodeURIComponent(id)>@<encodeURIComponent(version)>`, split at the last `@`.

### C12. Filesystem source and lint

`filesystem.Walk` (`pkg/registry/filesystem/walk.go`) applies a collision policy: `podium sync` uses `CollisionPolicyDrop`, which keeps the lower-precedence copy, drops the higher one with `ingest.collision`, and exits 1; `podium lint` uses `CollisionPolicyDefault`, which fails the walk; the workspace overlay uses `CollisionPolicyHighestWins`. A server started with `--layer-path` stores every layer as admin-defined, and §11's equivalence test pins the filesystem and server outcomes together.

### C13. In-memory `(id, version)` keys and tenant-wide reads

These sites key or match by `(id, version)` or read the whole tenant, and none fails to compile when the `Store` methods gain a layer. Each changes in the PR named in [D16](#d16-implementation-plan).

| Site | What it does today |
|:--|:--|
| `byVersion` in `LoadArtifact` (`core.go`) | Maps a version to one row across every visible layer |
| `linksVisible`, `namesHiddenVersion` (`attestation.go`) | Match links and subjects by `(id, version)` |
| `servedArtifacts`, `computeOverlapKeys` (`semantic_overlap.go`) | One row per ID across the tenant |
| `canonicalPlan`, `planDigest` (`internal/serverboot/plandigest.go`) | Sort by `(tenant, id, version)` with `slices.SortFunc`, which is not stable; frame no layer under `podium/sign-stored-rows-plan/1` |
| `rereadRow` (`internal/serverboot/packagedigest.go`) | Returns the first row that matches `(id, version)` |
| `backfillVectorLayers` (`vector_legacy_repair.go`), `deleteLayerlessKeys` (`store_retention.go`) | Map `RowKey{ArtifactID, Version}` to a layer; delete layerless vectors by `(id, version)` |
| `VersionAttestations` writes (`attestation_store.go`) | Address a version by ID and version |
| `attestation_reeval.go`, `rehash.go`, `packagedigest.go`, `unserved_rows.go`, `store_retention.go`, `reembed.go` | List every row of the tenant and act per row |
| `quota.go` (tenant scope), `adminVisibleManifests`, `namesHiddenVersion` | List every servable row of the tenant |

### C14. Upgrade and deployment facts

- `deploy/helm/podium/values.yaml` sets `replicaCount: 3` and `strategy.type: RollingUpdate`, with `maxSurge` and `maxUnavailable` at 25% when unset. The startup probe budget is `periodSeconds: 10` times `failureThreshold: 90`, which is 15 minutes.
- The chart runs the §13.4 stored-value migration, `podium-server sign-stored-rows`, as a Job while the Deployment is held at `replicaCount: 0` (`migration.*` values). The Job is a `post-install,post-upgrade` Helm hook with `backoffLimit` and an optional `activeDeadlineSeconds` from values (`templates/migrate-job.yaml`). *Upgrading the chart from v0.4.0* states that Helm waits on a hook Job only up to `--timeout`, 5 minutes by default, and its *Rollback* subsection is the existing example of a rollback whose only route is a backup restore: stop the registry, restore, `helm rollback` to the revision noted in step 1, and delete the migrate Job. The Job renders only when `migration.mode` is `dry-run` or `run`, and `values.yaml` defaults it to `disabled`. Its container runs `sign-stored-rows`, and `podium.validate` (`templates/_pod.tpl`) requires `replicaCount: 0`, `migration.previousImage` different from the release's image, and, for `run`, a `sha256:` plan digest. *GitOps controllers* gives the Argo CD commit sequence for that Job. *Later upgrades* states that "No Job renders, and the default rolling update applies."
- Outside the SQLite store in the directory of the signing key file, a start over a store that needs `sign-stored-rows` exits before it serves and names the command (§13.4, `internal/serverboot/rehash.go`). A start ingests each `local` layer that the configuration declares or `--layer-path` names (§4.7.11 *Startup ingest*); `git` layers ingest on a webhook or a reingest.
- The 0.7.0 `podium-server` treats only `sign-stored-rows` as a command (`v0.7.0:cmd/podium-server/main.go`); any other argument starts a registry.
- The 0.8.0 section of `docs/deployment/operations/upgrade-notes.md` holds 43 statements that a rollback to 0.7.0 "needs no step", beside other rollback statements for the registry and for the consumers. These sections describe 0.7.0 and 0.8.0 replicas or processes that run side by side: *Signing and attestation in the registry*, *`DOMAIN.md` records of unregistered layers*, *Writes on declared layers*, *Ingests that an unregister overtakes*, *Tenant creation during a rolling upgrade* (PR #325, merged), *SCIM directories per tenant*, *Start without the identity provider a registry ran with*, and *Package digest of stored versions*. *SCIM directories per tenant* gives the SCIM rollback step: rename the file that the 0.8.0 start set aside back to `PODIUM_SCIM_STORE_PATH`, because 0.7.0 reads its directory from that file.
- *Later upgrades* states that a release whose changelog names a rollback floor rolls with the default rolling update from a version at or above the floor, and that an upgrade from below the floor scales to zero and passes neither `--rollback-on-failure` nor `--atomic`. *Rollback floor for the layer credential columns* is the existing example of the vocabulary. `docs/deployment/operations/upgrading.md` *Rolling back* states that a release that migrates stored values is reverted by restoring the backup its upgrade procedure takes.
- `data_migrations` holds one row per name (`public.data_migrations` in Postgres, `data_migrations` in SQLite). `ScaleLayerOrders` claims its record and applies its change in one transaction (`pkg/store/layer_order_scale.go`). `podium admin migrate-to-standard` copies the layer-order-scale record to the target store (`cmd/podium/admin_migrate.go`).
- The layer registration endpoint answers `403 auth.forbidden` when the ID is taken by a layer the caller may not write, hidden or soft-deleted, and `201` for an unused ID (`register` in `pkg/registry/server/layers.go`). A registration generates the layer's webhook secret (`generateSecret`).
- The metadata store holds these tables on `main` (`pkg/store/sqlite.go`, `postgres.go`, `scim_sql.go`, `attestation_sql.go`): `tenants` (quotas, trust floor, activation), `manifests`, `domains`, `dependencies`, `admin_grants`, `operator_grants`, `layer_configs` (registrations, visibility, order, webhook secrets, Git credentials, trust settings, ingest claims), `vector_pending`, `domain_embeddings_pending`, `data_migrations`, `semantic_overlap_records`, `semantic_overlap_computations`, `usage_daily`, `scim_users`, `scim_groups`, `scim_group_members`, `attestations`, `artifact_attestations`, `attestation_roots` (`public.attestation_roots` on Postgres), `vector_layer_marks`, and `vector_layer_repairs`. At `v0.7.0` the SCIM tables, the attestation tables with `attestation_roots`, the vector-mark tables, and `domain_embeddings_pending` do not exist. Outside the store, the outbound webhook receivers live in the file at `PODIUM_WEBHOOK_STORE_PATH` (`webhook.LoadFileStore`, read in `serverboot.go` at `main` and at `v0.7.0`).
- The SQLite store opens with `_busy_timeout=5000` and `_txlock=immediate` (`OpenSQLite`), so every transaction begins with `BEGIN IMMEDIATE` and a second writer waits up to 5 seconds.
- `podium layer reingest <id> --reset-attestation-mark --to-commit <sha>` clears a layer's attestation mark and records the commit that the next accepted state must equal or descend from (`cmd/podium/layer.go`). At `v0.7.0`, `podium admin reembed` takes no tenant flag, and the CLI's `doJSON` sends no tenant header, so the tenant comes from the credential.

### C15. Where the single key crosses layers today

| Channel | What a caller learns about a layer it cannot see |
|:--|:--|
| `ingest.collision` on an ID | Some layer holds a servable row of the ID. |
| `ingest.collision` on a version | Some layer holds a row at that version, in any state. |
| Registry-assigned `N` | The highest `N` any layer assigned to the ID. |
| Artifact-count quota, when set | Whether the ID exists anywhere. |
| `artifact.deprecated` on the caller's own stream | Whether any layer holds a non-deprecated version of the ID. |
| Overlap diagnostic at ingest | Whether another layer's copy of the ID is the tenant-wide latest, once copies coexist. |
| Takeover | An admin-defined layer holds the ID, through the disappearance of the caller's own rows. |
| `linksVisible`, `namesHiddenVersion` | Whether a hidden layer links or serves an `(id, version)` or `(id, package digest)` that the caller can also hold, once copies coexist. |
| Dependency ranking | That hidden artifacts reference a visible ID (§4.7.3 states the exemption). |

### C16. Second copies that exist today

Servable rows of one ID in two layers exist on `main` and at `v0.7.0` without this design:

- **Restores.** A layer restore clears its tombstones without a collision check (`pkg/store/memory_layer_rows.go` and the SQL equivalents). When another layer published the ID at another version in the meantime, both layers serve the ID.
- **Rows that earlier releases admitted.** §4.6 *Manifests do not inherit* describes IDs that two layers held under 0.5.x.
- **Concurrent first ingests.** The collision check reads the rows before the write. Two cycles of two layers that store one ID at different versions at the same time both succeed, because the store key only refuses one `(artifact_id, version)`.
- **Takeover window (PR #302, `main` only).** A user-defined layer's row stored while an admin-defined layer's cycle takes the ID.

On `main`, a caller who sees such an ID is served by `adminPrecedence`, then by version resolution over the union of the remaining layers' rows, so `latest` is the most recently ingested of them. At `v0.7.0`, the union covers every visible layer. Tombstones of one ID in one layer beside servable rows in another arise whenever an artifact moves between layers, which §4.6 prescribes. No `(artifact_id, version)` is ever held by two layers, because the store key refuses it.

---

## Detailed design

### D1. Resolution rule

**Resolution order.** The order is defined per caller, and only `H` depends on the ID. For a caller `c` and an ID `x`:

- `V` is the set of layers `c` can see. `H` is the subset of `V` whose layers hold a servable row of `x`.
- `A` is the admin-defined layers of `V`, in configuration order: by `ord`, then by layer ID compared byte by byte.
- `O` is the user-defined layers of `V` that `c` owns, in `c`'s order, by `ord` and then layer ID.
- `U` is every other user-defined layer of `V`, by `ord` and then layer ID. A caller sees a user-defined layer that it does not own only through the §4.7.2 admin diagnostic override or a §4.6 bypass.
- `E` is the empty layer of rows that a release before the `layer` column stored, which only a §4.6 bypass view and the §4.7.2 admin diagnostic override admit.

The order, highest first, is `O`, then `A`, then `U`, then `E`. The serving layer of `x` is the first layer of that order that is in `H`.

The order is total, because a layer ID is unique within a tenant. The registry sorts in Go after it reads the layer rows, so Postgres collation plays no part and every store gives one order. The order is the same for every ID, and no layer key changes it ([OQ-17](#oq-17-admin-signal-and-control-over-personal-overrides)).

**Resolving an ID.** For a bare ID, the serving layer is the first layer in the resolution order that holds a servable row of the ID, except that a session can fix it ([D4](#d4-pins-sessions-and-lock-files)). The version pin and the read scope do not move it. Version resolution (§4.7.6) then runs over the servable rows of the serving layer only:

- `latest` is the most recently ingested non-deprecated version of the serving layer, with the existing fallbacks.
- `<semver>`, `<semver>.x`, and `0.0.0-auto.<N>` select among the serving layer's versions.
- `sha256:<hash>` selects the serving layer's most recently ingested version with that content hash.
- A pin that no version of the serving layer meets is `registry.not_found`, even when another visible layer holds a matching version ([OQ-3](#oq-3-pins-that-the-serving-layer-cannot-meet)).

A read scope (§6.3.1) narrows the rows before resolution, as today.

**Layer-qualified reads.** A read that names a layer resolves the version over the servable rows of that layer alone. It is `registry.not_found` when the layer does not exist, is not visible to the caller, is soft-deleted, or holds no servable row of the ID that meets the pin. These cases give one answer ([D10](#d10-existence-oracle-analysis)).

**Example.**

| Caller | Request | Serving layer | Served version | `overrides` |
|:--|:--|:--|:--|:--|
| `alice` | `finance/ap/pay-invoice` | `alice-personal` | `1.3.0` | `["team-finance", "org-defaults"]` |
| `alice` | `finance/ap/pay-invoice@1.2.0` | `alice-personal` | none: `registry.not_found` | |
| `alice` | `finance/ap/pay-invoice@layer:team-finance@1.2.0` | `team-finance` | `1.2.0` | |
| `bob` | `finance/ap/pay-invoice` | `team-finance` | `1.2.0` | `["org-defaults"]` |
| `bob` | `finance/ap/pay-invoice@layer:alice-personal` | none: `registry.not_found` | | |
| `carol` | `finance/ap/pay-invoice` | `org-defaults` | `1.0.0` | member omitted |
| `carol` | `finance/ap/pay-invoice@layer:team-finance` | none: `registry.not_found` | | |
| `dave` | `finance/ap/pay-invoice` | none: `registry.not_found` | | |
| `erin` | `finance/ap/pay-invoice` with `as_admin=true` | `team-finance` | `1.2.0` | `["org-defaults", "alice-personal"]` |

`bob` gets the same load answer for `@layer:alice-personal` as for `@layer:no-such-layer`. The registration endpoint answers differently for a taken layer ID, which [OQ-16](#oq-16-layer-ids-as-a-registration-oracle) records.

**Interaction with visibility, groups, and tenants.** The visible set is the one `layer.EffectiveLayersWith` computes today, with `groups:` expanded through the routed tenant's directory (`Registry.groupsFor`). Resolution reads the layers and rows of the tenant that the request routes to (§6.3.1), so a layer qualifier never names a layer of another tenant, and such a qualifier reads as a layer that does not exist. A change of group membership changes the visible set on the next request and can change the serving layer.

**Layers the caller does not own.** One rule places every user-defined layer that the caller does not own below the admin-defined layers, and it names no deployment mode as its reason. The case that fixes the rule is the §4.7.2 admin diagnostic override (`as_admin=true`), which every registry that verifies identity offers. The override reads every layer, so an admin who uses it sees every other user's personal layers and owns none of them. A bare load by that admin serves the admin copy of an ID ahead of every other user's personal copy, as the `erin` row of the example shows. The admin's own personal layer stays in `O`, above the admin-defined layers, and the admin reaches another user's personal copy with a layer qualifier. A §4.6 bypass also places user-defined layers in a view. A bypass registry installs no request-time identity verifier and resolves every caller as anonymous-public, so no caller has a verified subject and no caller owns a layer, and the same rule places every user-defined layer in `U`, below the admin-defined layers. The `config.identity_provider_removed` start refusal (§4.6, §13.2.3, §13.10) bounds where a bypass occurs, and the rule does not depend on it. The refusal applies to a start without a request-time identity verifier, public mode included, over a store that holds the record of a verified start, which every start with a verifier writes from 0.8.0 on, unless the operator acknowledges the removal with `--allow-identity-provider-removal`. An acknowledged start deletes the record. A store holds no record when no start with a verifier, of 0.8.0 or a later release, has opened it, unless `migrate-to-standard` copied the record from its source (§13.10; [OQ-2](#oq-2-user-defined-layers-the-caller-does-not-own)).

**Two admin-defined layers.** The rule applies to admin-defined layers as well: `team-finance` overrides `org-defaults` for every caller who sees both ([OQ-1](#oq-1-same-id-copies-in-two-admin-defined-layers)).

**Choke point.** One function, `resolvedManifests(ctx, caller, sel)`, replaces `adminPrecedence` and is the only producer of servable rows for every caller-facing read. `sel` selects either one ID with an optional layer qualifier, or every ID. It returns, per selected ID, the servable rows of the serving layer, or of the named layer for a qualified read. Its callers are `load_artifact` at every pin, `artifacts:batchLoad`, `search_artifacts`, `load_domain` and its counts, `Catalog`, `EffectiveView` and `/v1/sync/manifest`, `DependentsOf`, the usage and overlap reports, and the visible-scope quota read. `ResolveResourceOwner` and `LoadAttestation` read the caller's visible rows, overridden copies included, because the caller can load those copies by qualifier. The maintenance passes of [C13](#c13-in-memory-id-version-keys-and-tenant-wide-reads) keep reading every row and key each row by its layer.

**Store reads.** A selection of one ID reads, for each visible layer, the key range `(tenant_id, layer, artifact_id)` of the new primary key. A selection of every ID reads the visible layers' key ranges `(tenant_id, layer)`. Neither read touches the record of a row in a hidden layer.

### D2. Storage keys

Every key that addresses one version or one artifact gains the layer, placed after the tenant. A layer is stored by its ID, the value of `layer_configs.id`. Rows that an earlier release stored with an empty layer keep `''`.

| Store | Key today | Proposed key |
|:--|:--|:--|
| `manifests` (SQLite; Postgres per org schema) | `(tenant_id, artifact_id, version)` | `PRIMARY KEY (tenant_id, layer, artifact_id, version)` |
| Memory manifests | `"<tenant>/<id>@<version>"` | struct key `manifestKey{tenant, layer, id, version}` |
| `vector_pending` (SQLite; Postgres `public`) | `(tenant_id, artifact_id, version)` | `PRIMARY KEY (tenant_id, layer, artifact_id, version)` |
| Memory outbox | `mkey` | `manifestKey` |
| `artifact_attestations` | `(tenant_id, artifact_id, version, predicate_type, instance, signer_issuer, signer_identity)` | `PRIMARY KEY (tenant_id, layer_id, artifact_id, version, predicate_type, instance, signer_issuer, signer_identity)` |
| `attestations` (bundles) | `(tenant_id, digest)` | Unchanged. One bundle can link versions of several layers. `layer_id` keeps the first layer that stored it. |
| Memory links | `mkey` | `manifestKey` |
| `dependencies` | No key | Unchanged columns. The identity of an edge is `(tenant_id, layer, from_artifact, to_artifact, kind)`. New index `idx_deps_from (tenant_id, layer, from_artifact)`. |
| `semantic_overlap_records` | `(tenant_id, owner_id, peer_id)` | New columns `owner_layer`, `peer_layer`; `PRIMARY KEY (tenant_id, owner_layer, owner_id, peer_layer, peer_id)` |
| `semantic_overlap_computations` | `(tenant_id, artifact_id)` | New column `layer`; `PRIMARY KEY (tenant_id, layer, artifact_id)` |
| `usage_daily` | `(tenant_id, day, layer, artifact_id, client_kind, harness)` | Unchanged |
| `domains`, `domain_embeddings_pending` | `(tenant_id, layer, path)` | Unchanged |
| `vector_layer_marks`, `vector_layer_repairs` | Per tenant | Dropped with the PR #314 repair ([D7](#d7-vectors)) |
| New `vector_rekey` (SQLite; Postgres `public`) | | `PRIMARY KEY (tenant_id, layer, artifact_id, version)`, with `content_hash` and `captured_at`: the re-key work list of artifact rows, captured on every store that holds manifest rows and taken by a drain while a managed backend is configured ([D7](#d7-vectors)) |
| Vector backends | See [C6](#c6-vectors-and-the-vector-outbox) | See [D7](#d7-vectors) |
| Registry session pins | `sessionKey{tenant, caller, id}` → version, with `caller` the digest of the authentication flag, the subject, and the `session_id` (PR #336) | The same key → `{layer, version}` |
| Transitional unique indexes | | `UNIQUE (tenant_id, artifact_id, version)` on `manifests` and `vector_pending`, created by `layer-keys-1`, and on `vec_artifacts` and `vec_index`, created by `vector-keys-1`. `layer-copies-1`, the pre-serve migration of PR 10, drops all of them ([D11](#d11-migration-and-rollback-floor)). Until then the store keeps refusing one `(artifact_id, version)` in two layers. |

Store methods that address one version take the layer: `GetManifest(ctx, tenantID, layerID, artifactID, version)`, and likewise `RehashManifest`, `SetPackageDigest`, `MarkVectorPendingDone`, `MarkVectorPendingRetry`, and `MarkVectorPendingHeld`. `VectorPendingKey`, `VersionAttestations`, and `vector.RowKey` gain `Layer`. New reads: `ListLayerManifests(ctx, tenantID, layerID, includeDeleted bool)` for ingest, and `ListManifestsInLayers(ctx, tenantID, layerIDs []string, artifactID string)` for the choke point, where an empty `artifactID` selects every ID.

A manifest put that violates the transitional unique index, because a cycle of another layer stored the same `(artifact_id, version)` between this cycle's read and its write, fails with a unique-constraint error. From PR 4 to PR 9, the store maps that error to the conflict that `main` reports for a concurrent cross-layer version (`Concurrent: true`), so callers get the answer they get today.

**Version immutability** becomes per copy: a `(layer, artifact_id, version)` triple, once ingested, is bit-for-bit immutable while a stored row holds it. Two layers may hold one `(artifact_id, version)` with different bytes. **Content-hash uniqueness** stays per copy, as §4.7.6 already states for registry-assigned versions.

### D3. Client-visible identifiers

**Reference grammar.** Every surface that carries a reference as one string uses this grammar:

```
reference = artifact-id [ "@layer:" layer-ref ] [ "@" pin ]
layer-ref = 1*( ALPHA / DIGIT / "-" / "." / "_" / "~" / pct-encoded )
pin       = semver / semver-range / auto-version / "sha256:" 64HEXDIG
```

**Canonical encoding.** `layer-ref` is the UTF-8 bytes of the layer ID, each byte in the RFC 3986 unreserved set (`A-Z`, `a-z`, `0-9`, `-`, `.`, `_`, `~`) written as itself and every other byte written as `%` followed by two uppercase hexadecimal digits. A parser refuses any other form: a lowercase hexadecimal digit, a `%` that two hexadecimal digits do not follow, and an encoded unreserved byte such as `%2D` for `-`. Each consumer derives cache keys, revision marks, and delivery directories by encoding the raw layer ID it received, never from text a user typed, so one layer has one key everywhere. A layer whose ID is empty has no `layer-ref`; its rows are reachable by bare ID only, in a §4.6 bypass view or under the §4.7.2 admin diagnostic override (`E` in [D1](#d1-resolution-rule)).

The grammar is unambiguous: no ID segment contains `@`, no `layer-ref` contains `@`, and no pin begins with `layer:`. `version.StripPin` keeps returning the ID, because it cuts at the first `@`. A 0.7.0 parser that reads everything after the first `@` as a pin refuses a qualified reference as an invalid pin. The OAuth scope parser is the exception, and [OQ-5](#oq-5-layer-qualifiers-in-oauth-scopes) changes it.

| Reference | Meaning |
|:--|:--|
| `finance/ap/pay-invoice` | The caller's serving layer, `latest` |
| `finance/ap/pay-invoice@1.2.0` | The caller's serving layer, version `1.2.0` |
| `finance/ap/pay-invoice@layer:team-finance` | Layer `team-finance`, `latest` |
| `finance/ap/pay-invoice@layer:team-finance@1.2.0` | Layer `team-finance`, version `1.2.0` |
| `finance/ap/pay-invoice@layer:team%20finance@1.x` | Layer `team finance`, highest `1.x` |
| `finance/ap/pay-invoice@layer:acme%2Flegal@sha256:9f8e…` | Layer `acme/legal`, content hash `sha256:9f8e…` |

**Where each form is used.**

| Surface | Today | Proposed |
|:--|:--|:--|
| HTTP load | `GET /v1/load_artifact?id=<id>&version=<pin>` | Adds `&layer=<layer-id>`, the raw layer ID in ordinary query encoding. `id` stays a bare canonical ID; an `id` that holds `@` is `registry.invalid_argument`. |
| HTTP batch | `{ids, session_id?, version_pins?: {<id>: <pin>}}` | Adds `layer_pins?: {<id>: <layer-id>}` and `delivery_record?: 3`. An ID appears once in `ids`, so one batch loads one copy of an ID. |
| HTTP sync manifest | `{id, type, version, layer, content_hash, deprecated}` | Adds `overrides`. One entry per ID: the serving copy. |
| MCP `load_artifact` | `id`, `version`, `harness`, `session_id`, `destination` | Adds `layer` (string): "Layer ID to load from. Default: the highest-precedence layer you can see that holds the ID." |
| MCP resources | `podium://artifact/<id>` | Unchanged for the serving copy. `resources/read` also accepts `podium://artifact/<id>@layer:<layer-ref>`. `resources/list` lists only serving copies. |
| CLI | `podium artifact show <id> [--version <pin>]` | Adds `--layer <layer-id>`. |
| `podium sync override` | `--add <id>`, `--remove <id>` | `--add` accepts `<id>@layer:<layer-ref>`. `--remove` takes a bare ID, because a target holds one copy of an ID. |
| `sync.yaml` scope | `include`, `exclude` globs over IDs | An `include` entry may end in `@layer:<layer-ref>`. It selects the named layer's copy of each matching ID that the caller can see, in place of the serving copy. An `exclude` entry with a qualifier is `config.invalid`. Two qualified includes that select two layers for one ID make the run exit 2 and name the ID. |
| SDKs | `load_artifact(artifact_id, *, version, session_id)` (Python), `loadArtifact(id, version?, opts)` (TypeScript); batch `version_pins` / `versionPins` | Python adds `layer=""` and `layer_pins=`; TypeScript adds `opts.layer` and `opts.layerPins`. |
| Web UI | `#/artifact/<enc(id)>[@<enc(version)>]` | `#/artifact/<enc(id)>[@layer:<layer-ref>][@<enc(version)>]` (§13.10), with `enc` = `encodeURIComponent`, which escapes `@` and `:`, and the layer in the canonical encoding above. `encodeURIComponent` does not produce that encoding, because it leaves `!`, `'`, `(`, `)`, and `*` unescaped, so the UI encodes and decodes the layer part as `EncodeLayerRef` and `DecodeLayerRef` in `pkg/version/reference.go` do. The parser splits at every literal `@`: the first part is the ID, a part that begins with `layer:` is the layer, and any other part is the version, which must come last. A route with two layer parts, two version parts, a layer part after the version part, an empty version part, a layer part that is empty or not in the canonical encoding, or an ID or version that does not decode is corrected to the catalog route. |
| OAuth scopes | `podium:<action>:<resource>[@<version>]` | `parseScope` refuses a version part that begins with `layer:` in any ASCII letter case, such as `Layer:` or `LAYER:`, or that holds a second `@`, so such a scope is malformed, grants nothing, and narrows. Every version part it accepts today, `@1` and `@*` included, keeps its meaning. A reference outside scopes accepts only the lowercase `@layer:`; `@Layer:x` reads as a pin and fails as one ([OQ-5](#oq-5-layer-qualifiers-in-oauth-scopes)). |
| Authored references | `delegates_to:`, `mcpServers:` with optional pins | Unchanged. Lint refuses a qualified authored reference ([OQ-4](#oq-4-layer-qualifiers-in-authored-references)). |

**Request binding.** The §4.7.11 consumer binding gains one condition: when the request names a layer, the served layer equals it, and otherwise the record is refused with `materialize.request_mismatch` and `details.constraint: "layer"`. A consumer that names a layer requests delivery record version 3, which frames the layer, and refuses a response of version 2 with `details.constraint: "delivery_record"` ([D6](#d6-naming-the-serving-layer-and-revalidation)). A batch entry is matched to its request by `id` as today, and its `layer_pins` value is its requested layer.

### D4. Pins, sessions, and lock files

- **Pins.** A pin applies within one layer ([D1](#d1-resolution-rule)). A bare pin follows the caller's serving layer, so a pinned consumer can see `registry.not_found` when the serving layer changes. A consumer that must not move between layers qualifies the reference. A qualified pin never moves.
- **Sessions.** The single session rule: a `latest` load that carries a `session_id` serves the pair `{layer, version}` that the session recorded for the ID while that layer is in the caller's view and that row is servable. Otherwise it resolves as a load without a session and records the result. Loads at any other pin are not recorded, as today. The key is the one PR #336 shipped: the routed tenant, the digest of the authentication flag, the caller's verified subject, and the `session_id`, and the artifact ID, with every unauthenticated caller as one anonymous caller. The bounds of PR #339 apply unchanged: a pin that the per-tenant limit evicts or that the idle timeout drops resolves afresh and records the new pair, so such a session can move to another layer, as it can already move to a newer version. This design changes only the value, from a version to `{layer, version}`. In the example, a session of `alice` that loaded `team-finance`'s `1.2.0` before `alice-personal` gained the ID keeps serving `team-finance`'s `1.2.0` for the rest of that session, while its pin stays in memory.
- **Lock file.** Artifact entries keep their members, `layer` included. `toggles.add` entries gain an optional `layer`, written when `--add` named one. `scope.include` records qualified patterns verbatim. Lock version 2 is unreleased, so when this design lands in 0.8.0 the new member joins version 2. A 0.7.0 binary checks no lock version and ignores the unknown member, so it reads such a toggle as a bare ID ([OQ-13](#oq-13-qualified-includes-and-mixed-versions)). If version 2 ships before this design, the member needs lock version 3. Example:

```yaml
version: 2
profile: finance-team
scope:
  include: ["finance/**", "finance/ap/pay-invoice@layer:team-finance"]
artifacts:
  - id: finance/ap/pay-invoice
    version: 1.2.0
    content_hash: sha256:abc123…
    layer: team-finance
    type: agent
    materialized_path: agents/pay-invoice.md
    file_hash: sha256:0a1b2c…
toggles:
  add:
    - id: finance/experimental/new-thing
      layer: alice-personal
      version: 0.1.0
      added_at: 2026-11-30T14:35:00Z
```

- **Server-source sync.** Sync loads each entry of `/v1/sync/manifest` with the entry's `layer` as the request's layer, so the record it writes is the copy the manifest named, and the binding checks a version 3 record against it. That layer is named implicitly, so under `require_layer_verification: false` sync accepts the version 2 record of a 0.7.0 registry, refuses one whose `layer` member names another layer, and refuses every version 2 record on a target whose lock records the record version floor `delivery_record: 3` and within a materialization that also received version 3 (decision of 2026-12-02, [OQ-11](#oq-11-the-delivery-record-version)). A qualified include, a qualified `--add`, and its toggle name their layer explicitly and refuse version 2. When an entry's layer differs from the layer the previous lock recorded for that ID, sync prints `finance/ap/pay-invoice: served from alice-personal (was team-finance)` on standard error and continues. `--dry-run --json` entries carry `overrides`.
- **CI reproducibility (§14.11).** The lock records `(artifact_id, layer, version, content_hash)`. A pipeline that needs one copy qualifies its includes.

### D5. Dependency references

Authored references stay bare IDs with optional pins, because a layer ID is deployment configuration and differs between a filesystem source and a server. An edge records the bare target ID, the source ID, and the layer that recorded it.

- **Resolution.** A consumer resolves a reference target through its own resolution order. `alice` following `delegates_to: finance/ap/pay-invoice` gets `alice-personal`'s copy, and `bob` gets `team-finance`'s.
- **`DependentsOf`.** The registry returns an edge `(L, X) → Y` when `L` is the caller's serving layer for `X` and the caller can resolve `Y`. `/v1/dependents` takes no layer.
- **Ranking.** The in-degree signal counts only edges whose recording layer is the caller's serving layer for their source ([OQ-8](#oq-8-the-dependency-ranking-signal)).
- **Ingest.** `mcpServers:` edges keep resolving through the `server_identifier` index of the ingest set, which holds only the ingesting layer's artifacts. The lint catalog stays the snapshot being linted.

### D6. Naming the serving layer and revalidation

| Surface | Member | Value |
|:--|:--|:--|
| `load_artifact` response | `layer` (exists) | The serving layer. A field of delivery record version 3. |
| `load_artifact` response | `overrides` (new) | Array of the overridden layers' IDs in resolution order, highest first, omitted when empty. Outside the delivery record. |
| `load_artifact` response, batch `ok` entry | `delivery_record` (new) | `3` when the response carries a version 3 record, absent for version 2. |
| Batch `ok` entry | `layer` (new), `overrides` (new) | As above. |
| `HEAD load_artifact` | `X-Podium-Layer`, `X-Podium-Artifact-Revision` (new) | The serving layer and the served row's ingest time, beside `X-Podium-Content-Hash` and `X-Podium-Version`. |
| `search_artifacts` result, `podium search --json` | `layer` (new) | The serving layer of the result. |
| `load_domain` notable entry, `podium domain show --json` | `layer` (new) | The serving layer. |
| `/v1/sync/manifest`, `podium sync --dry-run --json` | `layer` (exists), `overrides` (new) | As above. |
| `podium artifact show` | Standard error line | `layer: alice-personal (overrides team-finance, org-defaults)` |
| MCP `load_artifact` result | `layer`, `overrides` | Passed through, so the model reads the override. |
| Web UI artifact viewer | Served-from line, copy banner, and "No such copy" | Where the response carries `overrides`, the line "Served from `alice-personal`. Overrides `team-finance`, `org-defaults`." under the title, each overridden layer a link to `#/artifact/<id>@layer:<layer-ref>`. A response without `overrides` draws no line, and the provenance rail names the layer. On a route that names a layer, a second read with no layer and no version names the serving layer, because a qualified response carries no `overrides`; where the two layers differ, a banner reads "Reading the copy in `team-finance`. You are served the copy in `alice-personal`. Go to your copy", and the link opens the bare route. Where that read fails, is refused, or names no layer, the banner names the route's layer, states that the served copy could not be determined, and keeps the link. The version picker and the latest check stay in the route's layer. A `registry.not_found` answer to a route that names a layer shows one "No such copy" message that depends on the route alone, so a hidden layer and a missing layer read the same ([D10](#d10-existence-oracle-analysis)). A page held from an earlier read survives that answer only when it shows the same layer's copy, and it then states that the registry did not serve the copy the route names. The overlap read carries `layer` on a route that names one and no `layer` on a bare route. The rail's usage figures read the usage report with `copy_layer` set to the route's layer or, on a bare route, to the `layer` of the response that serves the page, and with no `copy_layer` when that response carries no `layer`; on a bare route they read nothing until that response arrives. Search and domain rows sum the ID over the visible layers as §8.7 states. The second read counts as one §8.7 load of the served copy. The viewer has no layer picker. |
| `GET /v1/overlap` | `layer` (new) | With `artifact` only: the diagnostics of that layer's copy, with the named layer on each diagnostic and peers limited to the caller's serving copies. A hidden, missing, or soft-deleted layer, or one without a copy, answers as an artifact with no overlap. |
| `GET /v1/usage`, `POST /v1/usage` | `copy_layer` (new) | With exactly one `artifact` and without `layer`: the entry of that layer's copy, counting the rows recorded under that layer for the ID. A hidden or missing layer answers as an identifier that names nothing. |
| Web UI search and domain rows | Layer mark | "from `<layer>`" in quiet mono with no box, on every search row and domain row, the at-scale domain table included, read from the `layer` member of the result or notable entry. A descriptor without `layer` carries no mark. |

**Entity tag.** The tag of a `load_artifact` response becomes `"<content_hash>+<fingerprint>"` on every response. The fingerprint is the first 32 hexadecimal digits of the SHA-256 digest of the JSON object `{"delivery_record", "layer", "artifact_revision", "overrides", "attestations", "attestation_outcome"}`, in that member order, as the response serves those members, with `delivery_record` as the number 2 or 3. Two copies with one content hash, such as a verbatim fork or two `0.0.0-auto.N` copies of the same bytes, therefore never share a tag, and a move of the serving layer between them is answered in full. A record cached as version 2 and revalidated by a request for version 3 gets a different tag and is answered in full, so a 0.8.0 podium-mcp replaces the version 2 records that a 0.7.0 podium-mcp left in its cache. A lower layer that publishes the ID changes `overrides` and therefore the tag. The §7.2 *Response caching* text and the `validatorFor` comment change with it.

**HEAD revalidation.** A `HEAD` carries the full entity tag in `ETag`, computed for the record version that the request asked for, beside the `X-Podium-*` headers. podium-mcp keeps a cached record on a `HEAD` only when that tag equals the tag stored with the cached record, which covers the content hash, the layer, the ingest time, `overrides`, the record version, and the attestation members. Any difference is a miss and a full `GET`, so the layer-change log line of [D12](#d12-mid-session-changes-and-revision-marks) fires on the record that podium-mcp delivers.

**Delivery record version 3.** The record gains the layer under the tag `podium/delivery-record/3`. The serialization frames the tag, the ID, the layer, the version, and the remaining fields as version 2 frames them. A row with an empty layer frames a zero-length value. Version 3 frames 11 fixed values plus 2 per resource, against 10 plus 2 per resource in version 2, and the parity argument in the `DeliveryHash` comment is re-derived for that count.

**Negotiation.** A client requests version 3 with the request header `X-Podium-Delivery-Record: 3` on `load_artifact`, or the body member `delivery_record: 3` on `artifacts:batchLoad`. The registry serves version 3 to such a request and version 2 to every other request, and it marks a version 3 response with `delivery_record: 3`. Consumers apply three rules:

- A consumer that names a layer requests version 3 and refuses a version 2 response with `materialize.request_mismatch`, `details.constraint: "delivery_record"`, `details.served: 2`, and `details.required: 3`. The message says that the registry serves no layer-qualified load and runs a release before 0.8.0. `details.constraint: "layer"` is reserved for a version 3 record whose layer differs from the requested one.
- A consumer whose `require_layer_verification` setting is `true` (§4.7.10 *Layer verification setting*) requires version 3 on every response. The setting is `false` by default. The MCP server, `podium sync`, `podium verify <artifact>`, a §7.8 render, and the language SDKs resolve it from their own configuration, then `PODIUM_REQUIRE_LAYER_VERIFICATION`, then `defaults.require_layer_verification`. It is independent of `min_server_version` (§7.5.2), and 0.9.0 requires version 3 on every response and removes the setting (issue #345).
- Every other 0.8.0 consumer requests version 3 and accepts version 2, which a 0.7.0 registry sends because it ignores the header.

A 0.7.0 consumer sends no header and keeps receiving version 2. A party on the network path that strips the header downgrades the response to version 2, which leaves the layer unverified, as it is today. A consumer that names a layer explicitly or sets `require_layer_verification` to `true` is not exposed to that downgrade. Sync, which names each manifest entry's layer implicitly, accepts version 2 under `false` (decision of 2026-12-02); on a target whose lock records the record version floor, and within a materialization that also received version 3, it refuses version 2, so the downgrade reaches only a target that has not yet written a version 3 record ([OQ-11](#oq-11-the-delivery-record-version)). A 0.7.0 podium-mcp keeps one revision mark per ID, so against a registry that serves several copies of an ID it can refuse a legitimate move to a lower layer's older copy with `materialize.stale_resolution`; the upgrade notes name the remedy, `podium cache reset-revisions <id>` or an upgrade of podium-mcp.

### D7. Vectors

**Keys.**

| Backend | Proposed key |
|:--|:--|
| pgvector `vec_artifacts` | `PRIMARY KEY (tenant_id, layer, artifact_id, version)` |
| sqlite-vec `vec_index` | `PRIMARY KEY (tenant_id, layer, artifact_id, version)` |
| Pinecone | Unchanged: `<esc(tenant)>/<esc(layer)>/<id>@<version>` |
| Qdrant point ID | `uuid(<esc(tenant)>/<esc(layer)>/<id>@<version>)` |
| Weaviate object ID | `uuid(<esc(tenant)>/<esc(layer)>/<id>@<version>)` |
| Memory | tenant, then struct key `{layer, id, version}` |

`esc` is `url.PathEscape`, as `pineconeLayerPrefix` applies it. `uuid(s)` is the first 16 bytes of SHA-256 of `s`, with the version nibble set to 8 and the variant bits set as RFC 9562 defines, written in the 8-4-4-4-12 form. It replaces FNV-64, whose collisions an author who chooses layer and artifact IDs can construct. DOMAIN.md vectors keep the artifact ID `<path>` and the version `@domain:<layer>`, and their backend IDs follow the same rule.

**The PR #314 repair is retired.** Its background backfill keys by `(id, version)`, and under per-layer keys it can label one copy's vector with another copy's layer, collide on `SetLayers`, and delete fresh vectors through `DeleteRows`. Its layerless key deletion in the layer purge deletes by `(id, version)` as well, which would delete another layer's vector once copies exist. Its work moves into the vector migration.

The vector migration has its own records, `vector-keys-1/<tenant-id>` per tenant and `vector-keys-1/key` for the collocated key rebuild ([D11](#d11-migration-and-rollback-floor)), and runs on any store whose metadata migration (`layer-keys-1`) has completed, whichever build performed the metadata migration. It decides by the vector table it reaches rather than by its records or the vector settings of the run, and every start checks the collocated table's key form whatever the records say ([D11](#d11-migration-and-rollback-floor), §13.4 *The vector table of `vector-keys-1`*). Each tenant's part reads only that tenant's `manifests` and `domains`, so a run killed partway keeps the tenants it finished and the lock table does not grow with the number of tenants. Its source is the manifest table, where the transitional unique index keeps `(tenant, id, version)` unique across layers until the copies migration of [D11](#d11-migration-and-rollback-floor), which requires `vector-keys-1` before it runs. Per backend:

- **Collocated backends** (pgvector, sqlite-vec). Before the start serves, each tenant's part, whatever the vector settings of the run, touches artifact vectors and DOMAIN.md vectors differently, in one transaction of the vector database:
  - An artifact vector with an empty layer is assigned the layer of the one manifest row that holds its `(tenant, id, version)`. An artifact vector without a layer that no manifest row holds, or that more than one manifest row holds, is deleted; the second case arises only in a backstop re-run after `layer-copies-1` ([D11](#d11-migration-and-rollback-floor)).
  - A DOMAIN.md vector is recognized by its version: `@domain:<layer>`, which `IsDomainVectorVersion` matches, or the version `@domain` that 0.7.0 wrote (`v0.7.0:pkg/registry/core/domain_search.go`), which it does not match. A vector at `@domain:<layer>` is kept and, when its layer column is empty, receives the layer that its version names; one whose `domains` row is gone is deleted, because no record needs it. A vector at `@domain` is deleted: `main` already reads none of them, and *Domain embeddings per layer* tells operators to run `podium admin reembed` after the upgrade, which writes the per-layer embeddings in their place.

  After every tenant part, the key part rebuilds the vector key with the transitional unique index in one transaction, which locks one table and its indexes. When the vector tables live in the metadata database, as sqlite-vec's do, each record joins its part's transaction; otherwise each part commits in the vector database and then writes its record, as [D11](#d11-migration-and-rollback-floor) states.
- **Managed backends** (Pinecone, Qdrant, Weaviate). Before the start serves, one metadata transaction per tenant writes that tenant's part of the work list `vector_rekey` with its record `vector-keys-1/<tenant-id>`: one entry `(tenant_id, layer, artifact_id, version)` per manifest row with its content hash. The work list is captured on every store that holds manifest rows, whatever the vector settings of the run, so a later start with a managed backend moves the vectors that 0.7.0 wrote. DOMAIN.md records get no entry, as the next items state. After the registry serves, and only while a managed backend is configured, a background pass takes each entry in the five steps of §13.4: it drops an entry whose row is gone with its old ID; it moves the old vector to the new ID, or queues the row when the old vector cannot be read; it deletes the old ID; in one transaction it removes the entry and queues the row when the entry is marked or was removed meanwhile, or, when the row is gone, queues the row that now holds the entry's layer, ID, and version; and after that transaction, for a removed row, it deletes the moved vector and queues that row again, so a pass stopped between the last two steps leaves the row queued. The old ID of an entry is a function of the entry alone. On Pinecone the old ID is the layerless `<id>@<version>` form of 0.7.0, and a point that `main` already wrote in the prefixed form needs no move.
- **Newer writes of a new ID.** An outbox embedding, a `podium admin reembed`, or a model change can write a row's new ID while its entry is pending. Such a writer marks the row's entry before its backend write. After a backend write that succeeds it deletes the entry and, on a managed backend, the old ID; on pgvector or sqlite-vec no old ID exists and it deletes the entry alone. A backend write that fails leaves the entry marked, so the drain still moves the vector and queues the row. Marking an outbox row complete removes it only while it is still the enqueue that the attempt read, so a drain's queueing during an outbox attempt on another replica survives that attempt's completion (§4.7). Revision 12 had the writer delete the entry after its backend write; the review of #352 showed that a write landing before the drain's move and checking the entry after the drain finished left the older vector under the new ID, and the mark closes that order (#355).
- **DOMAIN.md vectors on managed backends.** The drain moves no DOMAIN.md vector, because on a store upgraded from 0.7.0 no point exists to move: 0.7.0 wrote one point per path at the version `@domain`, while the entry would name the per-layer `@domain:<layer>` form, and the outbox has no DOMAIN.md branch to fall back on (`internal/serverboot/vector_outbox.go`). The DOMAIN.md embeddings are rebuilt instead by the full `podium admin reembed` pass that *Domain embeddings per layer* already prescribes after the upgrade, which re-embeds every `domains` record (`Reembed` in `pkg/registry/core/reembed.go`); until it runs, `search_domains` ranks domains by their text, as that section states. On a store that a `main` build wrote, `@domain:<layer>` points exist under the old Qdrant and Weaviate IDs; each DOMAIN.md embedding write of PR 5's build deletes the point under the old ID of the same tenant, layer, and path after its backend write, so the reembed pass leaves no second point. Pinecone needs no such delete, because `main` already writes those points under the prefixed ID that the new key keeps.
- **Purges.** Every §8.4 purge, the per-layer purge, the purge of removed artifacts, and the purge of deprecated versions alike, deletes the `vector_rekey` entries of the rows it removes, on every store, and the old IDs of those entries where a managed backend is configured. Each also deletes the per-layer vector of every version it removes before it removes the rows; revision 12 did not cover the deprecated-version purge, which left an orphan that, under the transitional index, refused another layer's copy of the same version (#355, §8.4). No purge deletes a vector by `(tenant, id, version)` alone; this replaces `deleteLayerlessKeys` and `LayerlessDeleter`. A layer purge deletes the layer's backend vectors before its rows, so a drain re-check that runs between the two still sees the row and keeps the new point, which the row deletion then orphans (finding S6 of the revision 4 review). The orphan matches no search, because no servable row of its layer holds it, and a later registration under the layer ID deletes it, because such a registration deletes the layer ID's vectors after its write (`registrationVectorReset`, [C6](#c6-vectors-and-the-vector-outbox)). §8.4 lists the other ways a purged version's vector can stay.
- **Entries without a managed backend.** An entry names a row whose vector a managed backend may hold under an old ID. While no managed backend is configured, no pass takes the entries: a write of a row's vector deletes the row's entry, and every purge deletes the entries of the rows it removes.
- **Copies during the drain.** The capture is the only step that maps a vector to a manifest row by `(tenant, id, version)`, and it runs before the start serves, while the transitional index stands, so each old ID belongs to exactly one entry. After the capture no code writes an old ID, the drain finds an entry's row by its layer, ID, version, and hash, and a purge deletes only the old IDs of its own entries. A copy of the same `(id, version)` that another layer stores while entries are pending is embedded under its own new ID and changes no entry. The copies migration therefore needs `vector-keys-1` and does not wait for the work list to empty ([D11](#d11-migration-and-rollback-floor)).
- While an entry is pending, its old point carries no layer or the right one, and the PR #314 query filter excludes a point with no layer, so search degrades for that row and discloses nothing.
- `vector_layer_marks`, `vector_layer_repairs`, `LayerBackfiller`, `LayerlessDetector`, `LayerlessDeleter`, `SetLayers`, `DeleteRows`, `deleteLayerlessKeys`, and `PODIUM_VECTOR_LAYER_CHECK_INTERVAL_SECONDS` are removed. The upgrade notes of PR #314 (*Vector search restricted to visible layers*) are rewritten in the PR that retires them.

**Search.** The vector query keeps the PR #314 layer filter. A match is accepted only when its `(layer, artifact_id)` is the caller's serving copy, and the existing widening window absorbs matches of overridden copies.

### D8. Ingest under per-layer keys

**Rule switch.** The code of PR 10 holds the per-layer rules only. It serves only after its pre-serve migration `layer-copies-1` has dropped every transitional unique index, and every process of the previous build has stopped before the first process of PR 10's build starts ([D11](#d11-migration-and-rollback-floor)). No store therefore runs the per-layer rules while its transitional index stands, and no process that applies the cross-layer rules runs against a store that admits copies. Before PR 10, the builds of PR 4 to PR 9 apply the cross-layer rules of `main` with the transitional index as their backstop, and callers get the answers `main` gives, with the oracle properties that PR #308 gave them. A filesystem-source sync reads no store and applies the per-layer rule from PR 10's build, so the server and the filesystem source agree from PR 10's first start and §11's equivalence test needs no exception.

**Per-layer rules.**

- The cycle reads its own layer's rows through `ListLayerManifests`, soft-deleted rows included. It reads no row of another layer at any step that decides its answer.
- No cross-layer collision exists, so `crossLayerRows`, `otherLayerHold`, `collisionExempt`, `layerClasses`, `TakeArtifact`, `recordTakeover`, `heldByOtherLayer`, `racedByUserRow`, and the cross-layer arm of `commitConflict` are removed.
- `classifyExistingManifest` compares content hashes only, because the key already fixes the layer.
- Registry-assigned versions derive `N` from the ingesting layer's rows alone. Two layers can each hold `finance/ap/close-checklist@0.0.0-auto.3` with different bytes.
- The deprecation flip reads the ingesting layer's earlier rows of the ID.
- The artifact-count quota, if a later change wires it, counts distinct `(layer, artifact_id)` pairs.
- Attestation re-evaluation reads its own layer's rows through `ListLayerManifests`.
- **Overlap.** `servedArtifacts` returns the current version of each servable copy, keyed by `(layer, artifact_id)`, with no collapse across layers. A stored key is computed when its own copy's current version equals the key's version, which depends only on the copy's own layer. The ingest diagnostic names peers in the ingesting layer and in layers that set `public` or `organization`, as today, and never a peer that is another copy of the subject's own ID. The overlap report reads the caller's serving copies through the choke point, so a pair is reported only when both copies serve the caller.
- **Sign-stored-rows plan.** `canonicalPlan` sorts by `(tenant, layer, id, version)` in byte order, which the new key makes total. `planDigest` frames the layer after the tenant under the tag `podium/sign-stored-rows-plan/2`, and `TestPlanDigest_Golden` is regenerated.
- **Package digest fill.** `rereadRow` matches `(layer, id, version)`.
- Removed-artifact tombstones, restores, and the §8.4 purge already act per layer, and keep doing so on the new keys.

### D9. Attestation storage and reads

- Links are keyed by `layer_id` ([D2](#d2-storage-keys)), and a cycle writes links only for its own layer's rows.
- `linksVisible` matches a link to the caller's visible rows by `(layer, id, version)`. Without the layer, `bob` could hold `(X, 1.0.0)` in `bob-personal` and pass the link check for a bundle that only a hidden layer links.
- `namesHiddenVersion` treats a subject `(id, package digest)` as hidden only when a servable row of a hidden layer matches it and no row the caller sees matches it. The caller then already holds the name and the digest of every subject that the rule lets through.
- Rows without a stored package digest can remain after the 0.8.0 start: §13.4 has the fill store no digest for a row whose stored files give no entry list, and a start continues past a row whose write failed. A subject matches no such row, so for it the subject check withholds nothing and the bundle is served as for a stale link (§7.3.5). Whether the bundle is served then depends on no hidden row, so the case discloses nothing about a hidden layer, and the subjects it reveals are the ones the bundle linked to the caller's visible version already lists.
- §7.3.5 *Serving bundles* and `designs/author-attestation-design.md` revision 10 (line 958) change from "reads no layer from the link" to a check that reads the link's layer.

### D10. Existence-oracle analysis

The claim is that a caller learns nothing about IDs, versions, or content in a layer it cannot see. Each channel below is closed by this design or listed as a pre-existing channel.

| Channel | After this design |
|:--|:--|
| Ingest rejections | No rule that decides an answer reads another layer's rows. `ingest.collision` no longer exists. An ingest outcome is a function of the layer's snapshot, its own rows, and tenant-wide quotas. |
| Ingest conflicts | `ingest.immutable_violation` describes a row of the ingesting layer only. |
| Registry-assigned versions | `N` derives from the ingesting layer's rows. |
| Deprecation events | Decided per copy. |
| Overlap diagnostic | Computed per copy and names no other copy of the subject's ID ([D8](#d8-ingest-under-per-layer-keys)). |
| Takeover | Removed. |
| `load_artifact` errors | A missing ID, a hidden ID, an ID in a hidden layer, a qualifier naming a hidden, missing, or soft-deleted layer, and a pin the layer cannot meet all answer `registry.not_found` with the existing message, one `visibility.denied` event, and no usage count. |
| `load_artifact` timing that the caller controls | The read seeks the key ranges of visible layers only ([D1](#d1-resolution-rule)). An index page can hold keys of hidden rows, and page-level timing inside the database is not modeled. |
| Counts | `total_matched`, `load_domain` counts, `Catalog`, the visible-scope quota figure, the usage report, and the overlap report count the caller's resolved view. `overrides` lists visible layers only. |
| Search | Layer filter in the backend and acceptance of serving copies only ([D7](#d7-vectors)). |
| Dependency ranking | Edges of serving copies only ([OQ-8](#oq-8-the-dependency-ranking-signal)). |
| `GET /v1/layers?deleted=true` and restore | Unchanged listing rules. A restore cannot fail on another layer's rows. |
| §7.6 change events | Filtered by the subscriber's view of the event's layer, as today. |
| §7.3.2 receivers | Tenant-wide and admin-owned, as today. The debounce key of `artifact.published` and `artifact.deprecated` becomes the layer and the artifact ID. |
| `/v1/attestations/{digest}` | [D9](#d9-attestation-storage-and-reads). |
| `/objects/{hex}` | Any visible row, overridden copies included, authorizes the read. |
| OAuth scopes | A layer-qualified scope grants nothing ([D3](#d3-client-visible-identifiers)). |
| Per-copy overlap and usage reads | The overlap report's `layer` and the usage report's `copy_layer` answer a hidden layer as a missing one, and a layer without a copy as a copy without overlap, and with no `artifacts` entry. Peers stay limited to the caller's serving copies. |
| Web UI | The "No such copy" page depends on the route alone. The second read names no layer. The per-copy figures come from the two reads above. |
| Audit | `visibility.denied` stays indistinguishable across not-found cases. A qualified request adds `requested_layer` to the `artifact.loaded` context, which only operators read. |

Pre-existing channels that this design leaves unchanged:

- The storage quota check at ingest compares a tenant-wide total, so its outcome moves with content in hidden layers. It reveals an amount and names no ID.
- The filesystem object store returns early when a key exists (`Filesystem.Put` in `pkg/objectstore/filesystem.go`), so an upload of bytes that any tenant already stored takes less time. Guessing an object requires its exact bytes.
- Layer registration answers `403` for a taken layer ID and `201` for an unused one ([OQ-16](#oq-16-layer-ids-as-a-registration-oracle)).
- Overlap neighbour crowding. A §7.3.1 overlap computation takes the top `PODIUM_LINT_SEMANTIC_NEIGHBORS` semantic neighbours across the tenant before visibility applies, so with a small neighbour count a hidden artifact can take a neighbour slot and leave a visible pair unrecorded. The report never names or counts a hidden artifact. PR 7 extends the channel to hidden copies of a visible ID.
- From PR 4 to PR 9, the cross-layer ingest rules of `main` and their oracle properties stay in force ([D8](#d8-ingest-under-per-layer-keys)). PR 10 closes them.

### D11. Migration and rollback floor

**Rollback floor.** No 0.7.0 process may run on a store that 0.8.0 has written. The 0.7.0 binary writes manifests with `ON CONFLICT (tenant_id, artifact_id, version)` (`v0.7.0:pkg/store/sqlite.go`, `postgres.go`), and pgvector rows with the same target (`v0.7.0:pkg/vector/pgvector.go`). What those statements do depends on the store:

- Between `layer-keys-1` and `layer-copies-1`, the transitional unique index of [D2](#d2-storage-keys) matches that target, so a 0.7.0 process started on the store, as `helm rollback` without a restore starts one, writes manifests to it. Its overlap upserts already fail, because `layer-keys-1` changes the overlap keys.
- After `layer-copies-1`, which a 0.8.0 that carries PR 4 to PR 10 runs at once ([OQ-10](#oq-10-release)), no unique index matches the target, so those statements fail.

Whether every other 0.7.0 statement accepts the rebuilt tables was not verified. 0.8.0 is a rollback floor: the lowest version that runs against such a store is 0.8.0, for mixed-version replicas and for a rollback. The only route back to 0.7.0 is the restore of the backup taken before the upgrade, which also discards anything a mistakenly started 0.7.0 process wrote ([OQ-7](#oq-7-rollback)). The changelog names the floor, and the upgrade notes gain *Rollback floor for per-layer keys*, beside *Rollback floor for the layer credential columns*, with an upgrade and a rollback procedure modeled on *Upgrading the chart from v0.4.0*, whose only route back is also a backup restore.

**A store from a newer build.** 0.7.0 cannot be guarded, and every build from PR 4 on is. A start, `layer-keys migrate`, and `migrate-to-standard` on its target refuse with `config.store_from_newer_release` when `data_migrations` holds a record whose name begins with `layer-keys-`, `vector-keys-`, or `layer-copies-` and names a migration the build does not know. The refusal writes nothing, names the record, and names the restore procedure. It catches a build of PR 4 to PR 9 started on a store that `layer-copies-1` changed, through `helm rollback` without the restore, `--atomic`, or a replica left behind. The check is one read of `data_migrations` at start ([D16](#d16-implementation-plan)).

**Where the migration runs.** The rule depends on the form of the tables rather than on the rows they hold. Every open runs the schema setup first, which creates each absent table in its new form and leaves an existing table as it is ([Schema setup stays additive](#d11-migration-and-rollback-floor)). A start then checks each missing part:

- **A part with nothing to change.** When the part's checks find every key and index already in its new form and no row to write, the part writes only its record, and any start runs it. A fresh store is in this state at every start, including the second pod of a fresh `helm install` and a start after a first start that wrote the default tenant and failed, because its schema setup created the tables in the new form.
- **A part that must change something.** A part that must change a key or an index, or write rows other than its record, such as a tenant's `vector_rekey` capture over manifest rows, runs at a start only on the SQLite store in the directory of the signing key file, which is the default single-node layout and the store where §13.4 already lets a start run the content-hash rewrite. Such a start runs the part only after it binds its listen address, under the bind condition of the content-hash rewrite, and a start whose bind fails runs no such part (#351, §13.4). On every other store, the start exits before it serves or ingests, writes nothing, and fails with `config.layer_keys_migration_required`, whose message names `podium-server layer-keys migrate`, as a start over a store that needs `sign-stored-rows` names that command today.

A store that 0.7.0 wrote always holds `manifests` and the other keyed tables in the old form, whatever rows it holds, so a 0.8.0 pod over it refuses even when it holds tenants and layers and no manifest row, and no 0.8.0 pod migrates a store that 0.7.0 pods may still serve. The check decides by the form of each keyed table, and the parts that can write rows, the `vector_rekey` capture and the collocated backfill, also read rows to find whether they have work. Neither reads `tenants`, so the check's place in the boot order relative to `bootstrapDefaultTenant` (`internal/serverboot/serverboot.go`), which writes the default tenant row, does not change its answer. Every Helm deployment, every Postgres store, and every SQLite store outside the key directory therefore changes keys only through the command, and no such part runs under the startup probe of a serving pod. A single-node start has no probe.

**Schema setup stays additive.** Every open of a store runs the schema setup before any migration and before the check above, `migrate-to-standard`'s open of its source (`store.OpenSQLite` in `planMigration`) included. PR 4 keeps that setup additive on tables in the old form: it creates no index over a column that only the new form holds, such as `owner_layer`, and leaves those indexes to the migration. A 0.7.0 store therefore opens, and the migration or the command's copy then works on it.

**The vector table of `vector-keys-1`.** §13.4 has `vector-keys-1` decide by the vector table it reaches, as `layer-keys-1` decides by the form of each keyed table (#355). Revision 12 planned the vector parts from the configuration, so a start or a command with vectors disabled, or with a pgvector DSN that fell back to the metadata database while the vectors lived elsewhere, recorded every part without changing anything, and later starts served a 0.7.0-form table on which every vector write failed. The spec now states:

- **Where a run looks.** A start or a `layer-keys migrate` run looks for the collocated table whatever the vector settings: the sqlite-vec table in the store's SQLite file, and on Postgres the pgvector table in the metadata database and in the `PODIUM_PGVECTOR_DSN` database (§13.12; its fallback is `PODIUM_POSTGRES_DSN`, and neither reads `store.dsn`). A start whose configured collocated backend opened reaches the table through that backend. A part is recorded only after the run reached and checked its table.
- **An unreachable database.** While a `vector-keys-1` part lacks its record, a run that cannot open or read one of those databases records no part and refuses with `config.vector_store_unavailable` (§6.10). Once every part is recorded, a run skips a database that it cannot open or read and that its configured backend did not open, and checks every table it does reach. A start whose configured vector backend did not open serves with BM25 search, as §8.4 describes, so a vector outage does not become a registry outage.
- **The backstop.** Every start and command checks the key form of each collocated table it finds, whatever the records say. A table still in the old form needs every `vector-keys-1` part over it again: the key-directory SQLite start runs them under the bind condition, every other start refuses with `config.layer_keys_migration_required`, and the command re-runs them. A re-run claims each part by deleting and inserting its record in the part's transaction, or by the advisory lock on a separate pgvector database.
- **The transitional index.** Once `layer-copies-1` is recorded, every start and command checks each collocated table it finds for the transitional unique index, whatever its key form, after any re-run in the same run, and drops it, refusing a start off the key-directory SQLite store.
- **The managed work list** is captured whatever the vector settings ([D7](#d7-vectors)).

**Closed routes.** The rollback and the return run with the registry unreachable to clients and to Git webhooks, and the closure must survive every release operation of the procedure:

- **Helm.** Every `helm upgrade` of the procedure passes `--set ingress.enabled=false --set service.type=ClusterIP`, which the chart renders in place of the values file's routes. The procedure uses `helm upgrade` with the 0.7.0 chart from the `v0.7.0` tag rather than `helm rollback`, because `helm rollback` reapplies the Ingress and the Service of the earlier revision.
- **Argo CD.** The same two values are committed, and stay committed until the procedure opens the routes.
- **Outside the release.** Every route that the release does not render, such as a gateway route, an external load balancer, or a DNS name, is removed.
- **Operator access.** The operator reaches the registry with `kubectl port-forward` or from the registry host. The CLI keys its keychain tokens by the registry URL, and through the forward that URL is `localhost`, so the commands run with `PODIUM_SESSION_TOKEN` or `PODIUM_SESSION_TOKEN_FILE` set (`v0.7.0:cmd/podium/main.go`).
- **SCIM.** A provisioning cycle is pushed by the identity provider, so the step that needs one adds, outside the release, a route that admits only the identity provider and only `/scim/v2/`, and removes it when the cycle ends.

**Upgrade procedure.**

1. **Stop.** Stop every 0.7.0 process that uses the store. On Helm, run `helm upgrade` with this release's image, `replicaCount=0`, and `migration.previousImage` set to the 0.7.0 image, and wait until no registry pod remains. A standalone registry stops its process.
2. **Back up.** Back up the metadata store and, for pgvector or sqlite-vec, the vector store, with the registry signing key that signs the store, as *Backup and restore* (§13.3) describes; on a single node that is the snapshot of the standalone directory. Back up the configuration as well: `registry.yaml`, the registry's environment, and on Helm the values file. Because every 0.7.0 process has stopped, the backup holds every write 0.7.0 made. Object storage needs no backup for this rollback: objects are content-addressed, the registry deletes none ([C8](#c8-object-storage)), and the restored rows reference only objects that existed at the backup. A managed vector backend is not backed up, because the rollback rebuilds it. The webhook receiver file is not part of the rollback, which keeps the live file.
3. **Migrate.** On Helm, run `helm upgrade` again with `replicaCount=0` and `migration.mode=layer-keys`, which renders the migrate Job with `podium-server layer-keys migrate`, as the chart interface below states. Helm waits on a hook Job only up to `--timeout`, 5 minutes by default. Pass a `--timeout` larger than the migration takes, and larger than `migration.activeDeadlineSeconds` when that value is set. When Helm marks the release failed while the Job still runs, let the Job finish and run the step again; a rerun skips the committed parts. Never run `helm rollback` before the restore of step 2's backup. Pass neither `--rollback-on-failure` (Helm v4) nor `--atomic` (Helm v3), because either reinstalls 0.7.0 over the migrated store. A standalone registry runs `podium-server layer-keys migrate` or `podium admin layer-keys migrate`, except on the default single-node layout, whose first start runs the migration.
4. **Start.** On Helm, run `helm upgrade` with the serving values, without `migration.mode`, at the usual replica count (3 by default). Elsewhere, start 0.8.0.
5. **Later upgrades.** Upgrades from 0.8.0 roll as usual, unless a later release names a rollback floor of its own.

The default `RollingUpdate` keeps 0.7.0 pods serving beside the first 0.8.0 pod, and `strategy.type=Recreate` stops them first, but neither migrates a store that is not new: a 0.8.0 pod over such a store exits at start with `config.layer_keys_migration_required`, so a render that skips steps 1 to 3 starts no pod that serves 0.8.0, and its rollout does not progress.

**Docker Compose evaluation stack.** The stack's store is Postgres, so its first 0.8.0 start exits with `config.layer_keys_migration_required`, as it does for `sign-stored-rows` under *Upgrade a Docker Compose evaluation stack*. The upgrade stops the registry, backs up the stack's database (for example `docker compose exec postgres pg_dump`), rebuilds the image, runs the migration once through the registry service, and starts the stack:

```bash
docker compose stop registry
docker compose build registry
docker compose run --rm registry layer-keys migrate
docker compose up -d
```

The stack runs one registry, publishes it on `127.0.0.1:8080` only, and uses its bundled Dex as the identity provider (`docker-compose.yml`). Its rollback follows the procedure below with Compose commands: `docker compose stop registry`, a restore of the database from that backup, a checkout of the 0.7.0 tree, `docker compose build registry`, and `docker compose up -d`. The routes are closed by construction while the registry publishes on the loopback address only; a stack that publishes it further removes that mapping until the procedure opens the routes.

**Chart interface.** `migration.mode` gains the value `layer-keys`, beside `disabled`, `dry-run`, and `run`. PR 4 changes the chart as follows:

- `templates/migrate-job.yaml` renders the Job when `migration.mode` is `layer-keys`. Its container runs `podium-server layer-keys migrate` with no plan digest, as the same `post-install,post-upgrade` hook with `before-hook-creation`, `migration.backoffLimit`, and the optional `migration.activeDeadlineSeconds`.
- `podium.validate` applies its existing checks to `layer-keys`: `replicaCount` must be 0, `migration.previousImage` must be set and must differ from this release's image. The image check matters because the 0.7.0 `podium-server` treats only `sign-stored-rows` as a command (`v0.7.0:cmd/podium-server/main.go`), so a Job on the 0.7.0 image would start a registry that never exits. `migration.planDigest` and `migration.includeUnsigned` play no part in this mode.
- The `values.yaml` comment on `migration` names the mode and the upgrade procedure.
- A release whose upgrade also needs `sign-stored-rows` runs the two modes as separate steps; 0.8.0 needs only `layer-keys`.

**GitOps controllers.** Argo CD runs the hook as a PostSync hook, as the chart's existing sequence states. Run the upgrade as these value commits, and let each sync finish before the next commit:

1. Commit `replicaCount: 0` with this release's image and `migration.previousImage`. After the sync, wait until no registry pod remains, note the commit that held the 0.7.0 values, and take the backup of step 2.
2. Commit `migration.mode: layer-keys`, and capture the Job's log with the `kubectl` lines that *GitOps controllers* already gives for the dry run, with the log written to `layer-keys.log`.
3. Commit the serving values, without `migration.mode`.

A sync that repeats the hook reruns the migration, which skips every committed part and writes nothing more. A rollback under Argo CD follows the restore below, committing the 0.7.0 values with the closed values until its open step.

**Migrations and their records.** Each migration runs as parts. On Postgres, a part is one org schema or `public`. On SQLite, the metadata store is one part, because one set of tables holds every tenant. A vector database other than the metadata database is a part of its own. Each part runs in one transaction that first takes its claim, then checks the current form of each key and index, changes what is still in the old form, writes its record into `data_migrations`, and commits. In the metadata store the claim is the insert of the record at the start of the transaction.

| Migration (PR) | Records | What it changes | Runs after |
|:--|:--|:--|:--|
| `layer-keys-1` (PR 4) | `layer-keys-1/<tenant-id>` per org schema and `layer-keys-1/public` on Postgres; `layer-keys-1` on SQLite | The new primary keys, the transitional unique indexes on `manifests` and `vector_pending`, the rebuilt overlap tables, `idx_deps_from`, and `artifact_attestations.layer_id` | Nothing |
| `vector-keys-1` (PR 5) | `vector-keys-1/<tenant-id>` per tenant and `vector-keys-1/key` on Postgres metadata; `vector-keys-1` on SQLite | Per tenant: the backfill of that tenant's vectors in each collocated table the part finds, and that tenant's `vector_rekey` entries on every store that holds manifest rows, whatever the vector settings. Then, for each collocated table, the rebuild of the vector key with the transitional unique index ([D7](#d7-vectors), [The vector table of `vector-keys-1`](#d11-migration-and-rollback-floor)) | Every part of `layer-keys-1`; the key part after every tenant part |
| `layer-copies-1` (PR 10) | `layer-copies-1/<tenant-id>` and `layer-copies-1/public` on Postgres; `layer-copies-1` on SQLite; `layer-copies-1/vectors` for a vector database other than the metadata database | Drops every transitional unique index: each org schema's `manifests` index, the `vector_pending` index in `public`, and the `vec_artifacts` or `vec_index` index | Every part of `vector-keys-1` |

`layer-keys migrate`, and a start where a start may migrate, run in that order every part of every migration the build knows that lacks its record. They also run again every `vector-keys-1` part over a collocated table still in the old form although its records exist, and, once `layer-copies-1` is recorded, drop a transitional index on a collocated table, as *The vector table of `vector-keys-1`* above states. A start serves only after the last one commits. No process serves a store on which a part is missing, so no replica serves a half-migrated store, and a run killed partway leaves committed parts that the next run skips. On Postgres, one transaction per org schema, and per tenant for `vector-keys-1`, locks about a dozen relations with their indexes, so the number of tenants does not bear on the lock table.

The full stop removes the gate records of revision 4. Their purpose was to let running replicas and the drain learn that a migration had completed and switch rules at that moment. During a full stop no process of the new build serves before every part has committed, so no running process needs to learn it, and each run reads the records of every part itself. The per-part record stays for two reasons: its insert is the claim that serializes concurrent runs, and it lets a run that was killed resume without redoing committed parts.

**Concurrency.** On Postgres, a concurrent run, such as a second `layer-keys migrate`, blocks on the insert of a part's record until the first transaction ends. It then finds the record and moves to the next part, or, when the first transaction rolled back, claims the part itself. A part in a separate pgvector database first takes `pg_advisory_xact_lock` on a fixed key in that database, so a second run waits there, then finds the vector key in its new form and writes only the record in the metadata store. sqlite-vec lives in the metadata database and needs no separate claim. On SQLite, every connection opens transactions with `BEGIN IMMEDIATE` and a 5-second busy timeout (`_txlock=immediate`, `_busy_timeout=5000` in `OpenSQLite`), so a second process waits up to 5 seconds and then fails with the database locked. Its run or start fails without writing, and a later run finds the record and skips the part. Each step checks the current key or index before it changes it, so a part whose tables are already in their new form writes only its record.

**Tenants.** A tenant created after the migration gets its tables in the current form and writes its records in its creation transaction. Because tables are created with `CREATE TABLE IF NOT EXISTS`, a schema that an earlier failed creation left in the old form is not replaced by the creation itself; the creation therefore runs the tenant's part of each migration before it writes the records. A tenant created while a run is still working through other parts writes its own records, so the run finds them and skips that tenant.

**Up, per store.**

| Store | Step |
|:--|:--|
| SQLite metadata | One transaction for `layer-keys-1`: it rebuilds `manifests`, `vector_pending`, `semantic_overlap_records`, and `semantic_overlap_computations` with the new keys (create `<table>_new`, copy, drop, rename, recreate indexes), rebuilds `artifact_attestations` when the table exists, and writes the record. SQLite DDL is transactional, so a run that stops leaves the old tables and no record. |
| Postgres metadata | One transaction per org schema, then one for `public`. A tenant's part of `layer-keys-1` replaces the primary keys of `manifests` and `artifact_attestations` (the constraint name is read from `pg_constraint`; the default `<table>_pkey` was not verified for every existing schema), rebuilds the overlap tables, and writes the tenant's record. The `public` part does the same for `vector_pending`. |
| `artifact_attestations.layer_id` | The table does not exist at 0.7.0. A store upgraded from 0.7.0 creates it with the new key. A store that a `main` build wrote fills `layer_id` from the manifest row with the same `(tenant_id, artifact_id, version)`, which is unique while the transitional index stands; a link with no manifest row gets `''`. |
| Overlap tables | Emptied and rebuilt with the new columns. The §7.3.1 startup pass recomputes them. |
| pgvector, sqlite-vec | `vector-keys-1`: per tenant, the run backfills that tenant's rows in each collocated table it finds, whatever the vector settings, reading only that tenant's `manifests` and `domains`, and the tenant's metadata transaction writes its `vector_rekey` entries as every store does; the backfill shares that one transaction only when the vector table lives in the metadata database, and a table in a separate pgvector database commits in its own transaction; then one transaction rebuilds the vector key. The vector tables are one table per backend with a tenant column, so each transaction locks a fixed number of relations. On SQLite, the whole migration is one transaction. |
| Pinecone, Qdrant, Weaviate, and a store with no vector backend | `vector-keys-1`: one metadata transaction per tenant writes that tenant's `vector_rekey` entries, reading only that tenant's `manifests`, before serving, on every store that holds manifest rows whatever the vector settings; DOMAIN.md records get no entry ([D7](#d7-vectors)); the drain runs afterwards while a managed backend is configured. |
| Memory stores | No persisted state; the code of each PR starts in its own form. |

**The copies migration and the vector work list.** `layer-copies-1` requires `vector-keys-1` and does not wait for `vector_rekey` to empty. Three options were weighed:

- **Wait for an empty work list.** The code of PR 10 would then serve with the index standing until the drain finishes, and with its cross-layer checks gone it would admit copies of one ID at distinct versions while the index still refused one `(id, version)`. Keeping both rule sets for that window is the gate that revision 5 removed.
- **Finish the drain before serving.** The pre-serve step would run every remaining entry against the managed backend, which puts a network-bound pass of unbounded length in front of the first start and gains nothing, because the drain is unambiguous once the work list is captured.
- **Require only the capture.** The capture is the only step that maps a vector to a row by `(tenant, id, version)`, and `vector-keys-1` performs it while the index stands. After it, each entry names its layer and hash, and no copy that another layer stores can change which point an entry moves ([D7](#d7-vectors)). This option adds no machinery, and the design adopts it.

A vector source is therefore never ambiguous for a first run when copies are admitted. A backstop re-run of `vector-keys-1` after `layer-copies-1` can find two layers' rows for one `(id, version)`; §13.4 has the backfill delete such an artifact vector without a layer rather than choose a layer, and the next embedding of each row writes its vector (#355). No process that applies the cross-layer rules runs when copies are admitted, because PR 10's build serves only after a full stop.

**Releases cut inside the plan.** When PR 4, PR 5, and PR 10 ship in one release, the full stop of the upgrade from 0.7.0 covers all of them. When a release is cut inside the plan, each later release that first carries `vector-keys-1` or `layer-copies-1` is a full-stop upgrade, runs its migration through the chart's `layer-keys` mode with this procedure, and names a rollback floor of its own. A rolling update would run the builds of PR 4 to PR 9, which apply the cross-layer rules and, before PR 9, resolve versions over the union of layers by version alone, beside a store on which PR 10's build admits copies. The full stop excludes that, and the refusal of a store from a newer build turns a mistaken start of an older build into a named error.

**`podium admin migrate-to-standard`.** Before it copies the first row, the command runs every part of this build's migrations on the target, which on an empty target finds the tables in their new form and writes only the records, and it refuses a target from a newer build as a start does. It then copies every row with its layer. It copies no `vector_rekey` entry: embeddings are recomputed against the target vector backend on first ingest (§13.10), so entries that name points of the source's backend have nothing to drain on the target. The source may run 0.7.0 or 0.8.0, because the command reads rows and copies them with their layer into tables that are already in the new form. §13.10 states the change.

**podium-mcp.** Old resolution-index keys become misses and age out. Revision marks in the forms that 0.7.0 and earlier `main` builds wrote are never read and do not count toward the cap, as `main` treats the 0.7.0 form today ([C10](#c10-consumers)), and `podium cache reset-revisions` deletes them. The first `latest` answer per copy and scope after the upgrade is then accepted, which is the documented behavior for a cache with no mark.

**sync.lock.** A lock that 0.7.0 wrote, with no version or version 1, is read as before and written as version 2 on the next run.

**Rollback to 0.7.0.** The restore returns access control to the backup: grants revoked after the upgrade, tenants deactivated, visibility narrowed, users that SCIM deprovisioned, and credentials and webhook secrets that were rotated all return. The procedure keeps every route closed, as *Closed routes* states, until every change is applied again, and it opens the routes in its last registry step. It runs 0.7.0 with one replica until then, because 0.7.0 keeps the SCIM directory per process (upgrade notes *SCIM directories per tenant*).

1. **Record.** While 0.8.0 still runs:
   - List the security changes made after the backup from the audit sinks: the events `admin.granted` (which a revocation also emits, `pkg/registry/server/admin.go`), `layer.config_changed`, `layer.user_registered`, `tenant.managed`, `user.erased`, and `layer.attestation_mark_reset` with a time after the backup, and the operator's own change records for any change those events do not cover.
   - For the return to 0.8.0, save each layer's object with `podium layer show <id> > <id>.json`, which works whether or not the layer has a requirement and holds the whole policy (`trust_mode`, `trust_requirements`, `trust_require_types`, and `trust_layer_root`) with `attestation_mark` and `attested_commit`. Save each tenant's trust floor from `podium admin tenant list` (`trust_floor_mode`, `trust_floor_require_types`, and `trust_floor_signers`), and a copy of the 0.8.0 configuration. The requirements file that `podium layer show <id> --requirements` writes is not used: it fails for a layer with no requirement, and it carries `trust_requirements` alone. Its optional `layer_roots` member is kept as written, `MarshalRequirementsFile` writes no such member, and neither `podium attest check` nor an update reads it (`pkg/layer/requirements.go`).
2. **Stop, close, and restore.** Close the routes and stop every 0.8.0 process: on Helm, `helm upgrade` with `replicaCount=0` and the closed values. Restore the metadata store and, for pgvector or sqlite-vec, the vector store from the backup of upgrade step 2, with the signing key that the backup pairs with the store, and restore the 0.7.0 configuration from the same backup, because 0.8.0 reads `registry.yaml` references and empty environment values differently. Keep the live webhook receiver file: its format is unchanged since `v0.7.0` (`pkg/webhook/file_store.go` and the receiver fields are identical), so a receiver deleted under 0.8.0 stays deleted, and the registry has no record of receiver changes that a restored file would need. On Pinecone, Qdrant, or Weaviate, re-create the index or collection. On a registry whose SCIM file the 0.8.0 start set aside, rename it back to the path `PODIUM_SCIM_STORE_PATH` names and set `PODIUM_SCIM_TOKENS` to its 0.7.0 form.
3. **Start 0.7.0, closed, with one replica.** On Helm, `helm upgrade` with the 0.7.0 chart from the `v0.7.0` tag, the restored values file, `replicaCount=1`, and the closed values, and delete the completed `layer-keys` migrate Job, which a hook Job outside the release manifest leaves behind, with `kubectl delete job -l app.kubernetes.io/instance=podium,app.kubernetes.io/component=migrate`, as the v0.4.0 rollback does. Under Argo CD, commit the same. Elsewhere, start one 0.7.0 process with no published route. Outbound delivery to the live receivers starts here, and the receivers are the ones 0.8.0 last held.
4. **Apply the changes again.** Through the operator's access, from the list of step 1:
   - Revoke the grants (`podium admin revoke`), deactivate the tenants (`podium admin tenant deactivate`), narrow the visibility (`podium layer update`), unregister each layer that step 1 lists as unregistered after the backup (`podium layer unregister <id>`; an unregister emits `layer.config_changed`, or `layer.user_registered` for a user-defined layer), and repeat each §8.5 erasure (`podium admin erase`). These come before the reingests below, so no reingest serves a layer that 0.8.0 had removed.
   - Rotate again every Git credential and webhook secret rotated after the backup (`podium layer update --repo-token-file`, `--rotate-webhook-secret`), and give each Git provider its new secret.
   - Open the SCIM route of *Closed routes*, run a full provisioning cycle from each identity provider, which removes the users and memberships deprovisioned after the upgrade, and close the route again.
   - Reingest every layer with `podium layer reingest <id>`. On Pinecone, Qdrant, or Weaviate, run `podium admin reembed` once per tenant; at `v0.7.0` the command takes no tenant flag and sends no tenant header, so each run uses an admin credential of its tenant.

   Every command named here exists at `v0.7.0`.
5. **Open.** Before a second replica starts, give it a copy of the first replica's SCIM file at its `PODIUM_SCIM_STORE_PATH`, because a 0.7.0 replica starts from its own file; where that cannot be arranged, keep one replica. Then open the routes: on Helm, `helm upgrade` with the restored values file and no closed values; under Argo CD, commit the restored values; restore the routes outside the release.
6. **Consumers.** On each consumer whose podium-mcp accepted a `latest` answer after the upgrade, stop podium-mcp and run `podium cache reset-revisions`, because a registry restored from an earlier backup serves lower ingest times, which §6.5 names as a case for the reset.

After step 5, the replicas of a 0.7.0 registry again keep separate SCIM directories that each provisioning push updates only where it lands, as before the upgrade. That is a 0.7.0 limit that the rollback restores and cannot remove.

**What a rollback loses.** The restored store holds the state of the backup, and every write that 0.8.0 made to the metadata store after the upgrade is lost. The table lists the tables of the metadata store on `main` ([C14](#c14-upgrade-and-deployment-facts)) and what becomes of each.

| Data | Tables | After the rollback |
|:--|:--|:--|
| Artifact versions, `DOMAIN.md` records, and dependency edges ingested after the upgrade | `manifests`, `domains`, `dependencies` | Return when rollback step 4 ingests each layer's source again, in the form the source holds at that time. A version that the source no longer holds does not return. A copy that 0.8.0 admitted and that the 0.7.0 collision rule refuses does not return. A registry-assigned version is assigned again from the restored rows, so `0.0.0-auto.<N>` can name other bytes than 0.8.0 gave it; a `sha256:` pin names the same bytes or nothing. |
| Layer registrations, updates, reorders, unregistrations, and restores made through the API, user-defined layers included | `layer_configs` | Lost. Layers declared in `registry.yaml` are written again at each start. A lost layer is registered again, and the registration generates a new webhook secret, so the Git provider's webhook needs that secret. Rollback step 4 applies the revocations and rotations among these changes again. |
| Tenants created, quota and trust-floor changes, and tenant deactivations | `tenants` and the new org schemas | Lost. Rollback step 4 applies the deactivations again. |
| Admin and operator grants | `admin_grants`, `operator_grants` | Back to the backup. Rollback step 4 applies the revocations again. |
| The SCIM directory | `scim_users`, `scim_groups`, `scim_group_members` (0.8.0 only) | Dropped with the restore. 0.7.0 reads the file that rollback step 2 renames back, and step 4 provisions the current state. |
| Usage counts | `usage_daily` | Lost for the days after the upgrade. |
| Attestation records, links, and root records | `attestations`, `artifact_attestations`, `attestation_roots` (0.8.0 only) | Dropped with the restore. 0.7.0 reads none of them. The return to 0.8.0 sets the policies and marks again. |
| Overlap records, pending embeddings, and migration records | `semantic_overlap_*`, `vector_pending`, `data_migrations` | Back to the backup. 0.7.0 recomputes overlap records and embeddings from the rows it holds. |
| Tables that 0.7.0 does not have | `domain_embeddings_pending`, `vector_rekey`, `vector_layer_marks`, `vector_layer_repairs` | Dropped with the restore. |
| Removals and erasures made after the upgrade | Every table above | Undone. A row, a layer, or a user's layers that 0.8.0 removed after the backup return as of the backup, and the next ingest of each source applies the removed-artifact rule again. Rollback step 4 unregisters the layers again and repeats the §8.5 erasures. Their audit redaction stays, because audit events live in their sinks. |
| Vectors | pgvector, sqlite-vec, managed backends | Collocated vectors return with the backup. Rollback step 4 rebuilds managed backends. |
| Webhook receivers | The file at `PODIUM_WEBHOOK_STORE_PATH`, outside the store | Kept as 0.8.0 left it. A receiver of a tenant that the restore removes receives nothing, because that tenant emits no event. |

Audit events stay in their sinks and object storage keeps every object, because neither lives in the metadata store ([C7](#c7-domainmd-overlap-usage-audit-and-events), [C8](#c8-object-storage)). Consumer binaries and lock files roll back on their own, and podium-mcp caches need the reset of rollback step 6.

**What callers see after a rollback.** Every caller sees what the backup held, with the access changes of rollback step 4, then what 0.7.0's ingest of the current sources produces. In the example, if `org-defaults` held the ID before the upgrade and `team-finance` and `alice-personal` stored their copies under 0.8.0, the reingest of `team-finance` and of `alice-personal` under 0.7.0 is refused with `ingest.collision`, and `alice`, `bob`, and `carol` all get `org-defaults`' `1.0.0`.

**Return to 0.8.0 after a rollback.** The restored store is a 0.7.0 store, so the return is a new upgrade from 0.7.0. The trust policies, tenant floors, attestation marks, and attested commits that 0.8.0 stored through the API were dropped with the restore, so layers fall back to `PODIUM_LAYER_TRUST_DEFAULT`, `none` by default, and the first cycle of a layer with no mark accepts any signed state. A policy update requests a cycle (§4.7.11 *Re-evaluation*), and on 0.7.0 and before PR 12 a mark reset applied only in the claim of a reingest, so setting them in two commands leaves a cycle that runs under the policy with no mark, and setting them in the other order leaves a cycle under mode `none`. PR 12 of [D16](#d16-implementation-plan) therefore lets `podium layer update` carry `--reset-attestation-mark` and `--to-commit` with the policy flags, and applies the policy, the cleared mark, and the recorded commit in the one store write of the update, so the cycle that the update requests reads all three.

1. **Upgrade, closed.** Run the upgrade procedure with the closed values on every `helm upgrade` and with the 0.8.0 configuration that rollback step 1 saved. Its step 2 takes a new backup of the restored store. The startup ingest runs only for `local` layers (§4.7.11 *Startup ingest*) and takes their policy from that configuration; confirm the source directory of each such layer that carries a policy before the start, because its first cycle has no mark.
2. **Apply the floors, then the policies and marks.** In this order:
   - On a multi-tenant registry, set each saved tenant floor with `PATCH /v1/admin/tenants/{id}`, which `podium admin tenant update` does not cover on `main`. A single-tenant registry takes its floor from `PODIUM_LAYER_TRUST_FLOOR_FILE` or `trust_floor` in the configuration that step 1 restores, and the floor-change hook is installed only on a multi-tenant registry with a verifier (`internal/serverboot/serverboot.go`), so that registry skips this item. A floor update re-evaluates every live layer of the tenant and requests no cycle (§4.7.11 *Re-evaluation*), so it runs first: a layer whose own `trust_mode` is empty resolves its mode through the floor, and an update of such a layer before the floor would request a cycle under `PODIUM_LAYER_TRUST_DEFAULT`, `none` by default.
   - For each saved layer, run `podium layer update --id <id> --restore-trust-from <id>.json`. The command takes no positional argument (§7.3.1). PR 12 of [D16](#d16-implementation-plan) adds the flag. It reads the four policy members from the saved object, clears each member that the object omits, clears the attestation mark, records the saved `attested_commit` when the object holds one and the layer's `source_type` is not `local`, and applies all of them in the update's one store write. For a layer of a custom source type whose provider answers no lineage query, the update that carries the saved `attested_commit` as `to_commit` is refused with `registry.invalid_argument`, so the operator removes `attested_commit` from the saved file before the restore and leaves it out of the check below (§7.3.1). The write takes no ingest claim. The cycle that the update requests claims the layer the ordinary way and reads the whole policy and the recorded commit. No cycle can be running here, because the routes are closed, `main` has no Git polling, and the startup ingest has finished, so nothing is left for an earlier cycle to write. A layer whose saved object holds no `attested_commit` had never been attested, and its first cycle accepts a signed state as it did before the rollback.
   - Check each layer: the four policy members of `podium layer show <id>` equal those of the saved object, and so does `attested_commit` for every layer whose `source_type` is not `local` and whose saved file still holds it. A `local` layer relies on the mark alone, so the restore sends no `to_commit` for it and clears its recorded commit, which its next passing cycle records again (§4.7.11 *Mark reset*, §7.3.1). The restore refuses a saved object whose `attested_commit` it would send and that is not a full lowercase 40- or 64-digit hexadecimal name; the operator lowers or removes that value in the file. Compare them, for example, with `jq '{trust_mode, trust_requirements, trust_require_types, trust_layer_root, attested_commit}'` on both, leaving `attested_commit` out for a `local` layer. Check each tenant's floor in `podium admin tenant list` the same way.
   - On a single-tenant registry the start imports the SCIM file again, as *SCIM directories per tenant* states; open the SCIM route, run a full provisioning cycle from each identity provider, and close it.
3. **Open.** Open the routes with the serving values, and restore the routes outside the release.

This procedure replaces the rollback bullet of *Signing and attestation in the registry*, which describes 0.7.0 running on the migrated store.

**Documentation on `main` that becomes false.** PR 4 makes these changes, because PR 4 is where main stops being rollback-compatible with 0.7.0 ([D16](#d16-implementation-plan)):

| Statement | Change |
|:--|:--|
| The rollback statements of the 0.8.0 section that describe 0.7.0 starting on a store 0.8.0 wrote, including the 43 that say a rollback "needs no step" | A rollback paragraph at the top of the 0.8.0 section names the floor and links the restore procedure. Each registry-side rollback statement is removed. Statements about consumers (podium-mcp, `podium sync`, the SDKs, and the CLI) stay, because a consumer rolls back on its own. |
| *Signing and attestation in the registry*, the rollback bullet | Replaced by a link to *Return to 0.8.0 after a rollback*, which restores each policy with its mark in one `podium layer update`. |
| *Upgrade a Docker Compose evaluation stack* | Gains the `docker compose run --rm registry layer-keys migrate` step and the stack's rollback. |
| The mixed-replica clauses of the sections that [C14](#c14-upgrade-and-deployment-facts) lists | Clauses about a 0.7.0 replica or process running beside 0.8.0 are removed, because none can run. *Tenant creation during a rolling upgrade* (PR #325) is removed. |
| *SCIM directories per tenant*, the rollback bullets | The rename-back step becomes step 2 of the rollback. The bullet on returning to 0.8.0 after a rollback changes: the restored store is a 0.7.0 store, so a return is a new upgrade that imports the file again. |
| *Later upgrades*: "No Job renders, and the default rolling update applies" | States that an upgrade across a rollback floor of this design runs the `layer-keys` Job, and names 0.8.0 as a rollback floor beside the 0.7.0 floor. |
| *GitOps controllers* | Gains the `layer-keys` commit sequence above beside the `sign-stored-rows` sequence. |
| `upgrading.md` *How migrations run*: the schema "never drops or rewrites existing ones", "no separate migration step" | States that a release whose changelog names a key migration rebuilds tables before it serves and, outside the default single-node layout, runs a command first. |
| `upgrading.md` *Mixed-version replicas* | Names 0.8.0 as a release that permits no mixed-version replicas. |
| `upgrading.md` *Rolling back*, first paragraph: "Roll back by reverting the binary. The additive schema stays forward-compatible" | States the exception for a release whose rollback restores the pre-upgrade backup, and names 0.8.0. |
| `deploy/helm/podium/values.yaml`, `strategy` and `migration` comments | State that an upgrade across a rollback floor scales to zero and runs the `layer-keys` Job. |
| `CHANGELOG.md` | An entry that names the floor, the backup step, the Job, and the restore-only rollback, and links the procedure. |

Spec §13.4's first paragraph ("idempotent and additive ... without a separate migration step and without downtime") changes in the spec PR ([D15](#d15-spec-sections-that-change)).

**What becomes of the PR #302 records.** PR #302 is unreleased. A deployment that ran a `main` build between PR #302 and this change can hold `artifact.taken` audit events, which stay in their sinks as historical records, and user-defined rows that a takeover deleted, which the user-defined layer's next ingest stores again from its source. A takeover leaves no other residue.

### D12. Mid-session changes and revision marks

| Event | Effect on the next read |
|:--|:--|
| The owner registers a personal layer that holds the ID | Bare loads resolve to the personal copy. A session that recorded `{team-finance, 1.2.0}` keeps it for the session while its pin stays in memory ([D4](#d4-pins-sessions-and-lock-files)). |
| The serving layer is unregistered | Its rows are soft-deleted, so the next load resolves to the next layer. A session record on that layer is replaced. |
| The caller leaves a group | The layer leaves the view on the next request, with the same effect. A qualified load of it becomes `registry.not_found`. |
| The serving layer removes the ID | The removed-artifact rule tombstones the copy, and resolution falls to the next layer. |
| A layer is restored | Its rows are servable again and take their place in the resolution order. |

**Revision marks.** PR #337 keys a mark by registry, artifact ID, and credential scope ([C10](#c10-consumers)). This design adds the layer after the ID: `<registry>\x00<id>\x00<layer-ref>\x00<scope>`. With one mark per ID and scope, `alice` would record `alice-personal`'s ingest time and then refuse `team-finance`'s older copy after removing her personal layer. With one mark per layer, a party on the network path can serve a validly signed record of another layer's copy whose layer has no mark in the cache. The session reference is keyed by the same layer as well. The cap of 64 marks applies per registry and artifact ID across every scope and layer, with the eviction order of PR #337. podium-mcp logs a line when the serving layer of a `latest` answer differs from the layer of the previous `latest` answer for that ID under the same scope ([OQ-14](#oq-14-revision-marks-across-layers)).

### D13. Paths

- **Object storage.** Unchanged. Keys are content-addressed and shared by every copy, layer, and tenant that holds the bytes.
- **podium-mcp content cache.** Bucket `<cache>/<hex hash>/` is unchanged. The per-copy delivery directory becomes `delivery/<hex(sha256(layer-ref + "\x00" + id))>/`, because two copies can share a content hash and differ in their delivery record.
- **podium-mcp resolution index.** The scope prefix is the one `main` writes ([C10](#c10-consumers)).

| Key | Value | Lifetime |
|:--|:--|:--|
| `<scope>\|<id>@latest` | `{resolved_version, layer, fetched_at}` | 30-second TTL |
| `<scope>\|<id>@<pin>` | `{layer, content_hash, fetched_at}` | 30-second TTL, because the serving layer of a bare pin can change |
| `<scope>\|<id>@layer:<layer-ref>@latest` | `{resolved_version, fetched_at}` | 30-second TTL |
| `<scope>\|<id>@layer:<layer-ref>@<semver>` | `{content_hash}` | Immutable, as the bare form is today |

- **Revision marks.** [D12](#d12-mid-session-changes-and-revision-marks). `ArtifactPrefix` stays `<registry>\x00<id>\x00`, and `artifactIDOf` keeps returning the component between the first and the second NUL, so `podium cache reset-revisions <id>` deletes the marks of every scope and layer of that ID. A key with fewer than three NULs is in an earlier form and is never read.
- **Session references in podium-mcp** use the mark key, so they carry the layer.
- **Attestation cache.** Unchanged: `<cache>/attestations/<scope>/<hex digest>` (PR #326), keyed by scope and digest.
- **Materialized paths.** A sync target and an MCP destination receive at most one copy of an ID per run, so per-layer keys add no path collision. When the serving layer of an ID changes between runs, the new copy replaces the old one at the same paths under the existing stale-file rules.

### D14. Removals

| Removed | Where |
|:--|:--|
| The `ingest.collision` code at ingest and in filesystem sources | `pkg/layer/collision.go` (`CollisionCode`, `Collision`), `collisionRejection` in `ingest.go`, `CollisionPolicyDrop` and `CollisionPolicyError` in `walk.go`, and the tests that carry `// Matrix:` annotations for the code (`walk_test.go`, `sync_collision_test.go`, `test/integration/sync_equivalence_test.go`, among others) |
| The PR #302 takeover | `pkg/store/layer_takeover.go` and its tests, `Store.TakeArtifact`, `TakenRow`, `LayerClaim`, `storetest/layer_takeover*.go`, `layer_class.go`, `recordTakeover`, `Request.VectorDelete`, `adminPrecedence` |
| The `artifact.taken` audit event | `audit.EventArtifactTaken`, the §8.1 row, `docs/reference/audit-events.md` |
| The PR #308 stopgaps | `otherLayerHold`, `heldByOtherLayer`, `racedByUserRow`, the cross-layer branch of `commitConflict`, `ConflictReport.Concurrent`, the reingest member `concurrent`, the `podium layer reingest` line for it, and the §7.3.1 paragraph *A version another layer holds* |
| The PR #314 background vector repair and layerless key deletion | [D7](#d7-vectors) |
| Cross-layer reads in ingest | `layerClasses`, `crossLayerRows`, the tenant-wide branches of `tenantHasArtifact` and `tenantHasNonDeprecatedVersion` |
| The *Manifests do not inherit* paragraph on two-layer IDs | §4.6 |
| `podium lint` failure on a cross-layer duplicate | Replaced by the warning of [OQ-9](#oq-9-shadowed-copies-in-filesystem-sources-and-lint) |

PR #308 changes that stay: an `ingest.immutable_violation` conflict carries `old_hash` and `removed` for the ingesting layer's own rows, and the duplicate-content check for registry-assigned versions reads only the ingesting layer. `ConflictReport.Concurrent` stays from PR 4 to PR 9 as the answer to a put that violates the transitional index ([D2](#d2-storage-keys)), and PR 10 removes it.

### D15. Spec sections that change

| Section | Intended change |
|:--|:--|
| §2.2, §9.1 (`LayerComposer`, `RegistryStore`, `RegistrySearchProvider`) | The composer resolves each ID to the highest-precedence visible copy. Store and search rows are keyed by `(tenant, layer, artifact, version)`. |
| §4.2 | References may carry `@layer:<layer-ref>` before the pin, in the canonical encoding, on the surfaces [D3](#d3-client-visible-identifiers) lists. Authored references may not. The web UI's artifact address uses the same qualifier. |
| §4.6 *The layer list* | States the resolution order of [D1](#d1-resolution-rule) with the byte-order tie-break: the caller's owned user-defined layers, then the admin-defined layers, then every other user-defined layer, then the empty layer. |
| §4.6 *Collisions* | Replaced by *Same-ID copies*: several registry-side layers may hold one ID, each caller is served the copy of its serving layer, and no ingest answer depends on another layer's rows. |
| §4.6 *Manifests do not inherit* | Drops the paragraph on IDs that two layers held under 0.5.x. |
| §4.7 *Version immutability invariant* | Immutability and content-hash uniqueness apply per `(layer, artifact_id, version)`. The takeover exception is removed. |
| §4.7 *Embedding generation* | Vector rows are keyed by layer, the layerless repair is replaced by the migration, and a search accepts only serving copies. A newer write of a row's vector marks the row's re-key entry before its backend write, and the completion of an outbox row is conditional on the enqueue that the attempt read. *Vectors written before per-layer keys*: the migration decides by the vector table it finds rather than by the vector settings, the work list is captured on every store whatever those settings, and an artifact vector without a layer that more than one manifest row holds is deleted (#355). |
| §4.7.2 | The admin diagnostic override ranks non-owned user-defined layers below admin-defined layers and accepts a layer qualifier. |
| §4.7.3 | Edges are identified with their recording layer. `DependentsOf` and the ranking signal count edges of serving copies only. |
| §4.7.6 | Version resolution runs within the serving layer, and the session rule of [D4](#d4-pins-sessions-and-lock-files) applies. A session pin, keyed as PR #336 states, records the layer with the version. |
| §4.7.8 | Counts that depend on artifact identity count `(layer, artifact)` pairs. |
| §4.7.10 | Delivery record version 3 frames the layer; the request selects the version. |
| §4.7.11 | The request binding checks a requested layer and the record version. Links are keyed by layer. *Mark reset* and *Re-evaluation*: a policy update may carry the reset and the recorded commit, stored in the update's one write without an ingest claim, and a freeze window does not block such an update (PR 12). A record write that advances the mark compares the mark, the recorded commit, and the trust policy that the cycle read at its claim, and the link write compares the claim and the policy even with an empty plan, so a cycle that claimed the layer earlier cannot write its mark over the reset. §4.7.11 states the equal-reset case, every order of a break-glass reingest against such an update, and the path-bootstrapped visibility write; a reset clears a `local` layer's recorded commit, which no cycle reads (#349). |
| §5 | `load_artifact` takes `layer`; results name `layer` and `overrides`. |
| §6.3.1 | A scope whose version part begins with `layer:` or holds a second `@` is malformed. Every other version part keeps its meaning. |
| §6.5 | Resolution-index keys, delivery directories, revision marks and session references (the layer after the ID, the cap across scopes and layers), and `HEAD` revalidation carry the layer and the ingest time. |
| §6.10 | No ingest code is added. `materialize.request_mismatch` gains the constraint `layer`. The start refusals `config.store_from_newer_release`, `config.layer_keys_migration_required`, and `config.vector_store_unavailable` are added; the last refuses a run that cannot reach a vector database only while a `vector-keys-1` part lacks its record (#355). `materialize.request_mismatch` also gains `delivery_record`. |
| §7.2 | `layer` joins *Record fields* under version 3. `overrides`, `delivery_record`, `X-Podium-Layer`, and `X-Podium-Artifact-Revision` are added. *Response caching*: the entity tag covers the delivery-record version, `overrides`, the layer and the ingest time. `id` holding `@` is `registry.invalid_argument`. |
| §7.2.2 or §7.2 | The `X-Podium-Delivery-Record` request header. |
| §7.3.1 | The cross-layer rows of the ingest table, *A version another layer holds*, the cross-layer `N`, and the `concurrent` member are removed. The overlap diagnostic works per copy. Layer IDs are not secret, and operators keep confidential names out of them ([OQ-16](#oq-16-layer-ids-as-a-registration-oracle)). `podium layer update` carries the reset flags and `--restore-trust-from`, which recognizes a layer object by its `id` and `source_type`, refuses a malformed file with exit status 1, and sends no `to_commit` for a `local` layer. The lifecycle event follows the stored configuration, which excludes the attestation record, so a reset-only update records `layer.attestation_mark_reset` alone. One rule states which writes compare the claim and the §4.7.11 comparisons, and the reingest response carries `superseded: true` for each (#349). The overlap report takes `layer` with `artifact` and describes that layer's copy. |
| §7.3.2 | The debounce key of artifact events is the layer and the artifact ID. `artifact.deprecated` is decided per copy. |
| §7.3.5 *Serving bundles* | The link check reads the link's layer; the subject check compares visible rows by `(id, package digest)`. |
| §7.5.1, §7.5.2, §7.5.3, §7.5.5, §7.5.6 | Qualified includes and `--add`; `toggles.add[].layer`; sync loads each manifest entry from its layer and reports a layer change. |
| §7.6.1, §7.6.2 | `--layer`, `layer`, and `overrides` in the CLI JSON; `layer_pins` and `delivery_record` in the batch request; batch entries carry `layer`. |
| §8.1 | `artifact.taken` removed; `artifact.loaded` may carry `requested_layer`. `layer.purge_deferred` covers the deprecated-version purge (#355). |
| §8.4 | Every purge deletes the re-key entries of the rows it removes on every store, and their old vector IDs on managed backends. The deprecated-version purge deletes the purged versions' vectors before their rows, defers as the removed-version purge does, and reports `deprecated_versions`. A start whose vector backend does not open serves with BM25 search, except that while a `vector-keys-1` part lacks its record a start that cannot reach a collocated vector database refuses with `config.vector_store_unavailable` (#355). |
| §8.7 | The usage report takes `copy_layer` with exactly one `artifact` and without `layer`, and counts only the rows recorded under that layer for the ID. |
| §11 | The equivalence test covers a same-ID copy in two layers. The versioning tests cover per-layer pins, qualifiers, sessions, and the validator. The overlap and usage tests cover the per-copy parameters, with a hidden layer answered as a missing one. |
| §13.4 | The first paragraph's "idempotent and additive ... without a separate migration step and without downtime" gains the exception of a key migration. A release that changes a primary key rebuilds the tables before it serves. A start runs a missing part that finds nothing to change and writes only its record; outside the stores where a start may run the content-hash rewrite, a start with a part that must change a key, an index, or rows exits and names `layer-keys migrate`. A start, the command, and `migrate-to-standard` refuse a store that holds a record of a newer migration of this design with `config.store_from_newer_release`. Each migration runs as parts (one per Postgres org schema, one for `public`, one for a separate vector database, and one for a SQLite store), each in one transaction that first takes its claim, which in the metadata store is the insert of its record and in a separate pgvector database an advisory lock, and a start serves only after every part has committed. A tenant creation runs its tenant's part. On SQLite a concurrent run fails after the busy timeout and a later run resumes. That refusal carries `config.layer_keys_migration_required`. The schema setup that every open runs stays additive on tables in the old form. Such a release names a rollback floor, requires every process of the previous release to stop before its first start, and is rolled back only by restoring the backup taken before the upgrade. `layer-keys migrate` runs the migrations without serving. The sign-stored-rows plan digest frames the layer. A start on the SQLite store in the key directory runs a part that changes the store only after it binds its listen address (#351). `vector-keys-1` decides by the vector table it reaches, refuses with `config.vector_store_unavailable` while a part lacks its record, and skips an unreachable database once every part is recorded; a backstop re-runs every part over an old-form table, and once `layer-copies-1` is recorded the transitional index is dropped. The re-key work list is captured on every store, a newer write marks its entry, and the drain runs in five steps. The §8.4 purges delete the `vector_rekey` entries of the rows they remove and, on managed backends, those entries' old vector IDs (#355). |
| §13.10 | `migrate-to-standard` runs the target's migrations before it copies, refuses a target from a newer build, copies each row with its layer, copies no `vector_rekey` entry, and accepts a 0.7.0 or 0.8.0 source. The web UI's artifact address names a layer with `@layer:<layer-ref>`, search and domain rows carry a layer mark, and the viewer states the serving layer and `overrides`, shows the copy banner, keeps its version controls in the address's layer, answers a hidden and a missing layer with one message, and shows the usage of the copy on every page and the overlap of the copy on a page that names a layer ([D6](#d6-naming-the-serving-layer-and-revalidation)). |
| §13.11.3 | A filesystem-source sync keeps the highest-precedence copy and reports each overridden copy on standard error with exit 0. |
| §13.12 | `PODIUM_VECTOR_LAYER_CHECK_INTERVAL_SECONDS` is removed. `PODIUM_PGVECTOR_DSN` is defined, with its fallback to `PODIUM_POSTGRES_DSN` (#355). |

### D16. Implementation plan

One PR per step, in order. Each PR updates the documentation and the changelog for every observable change it makes, adds tests that fail on its base and pass with it, and gets an adversarial review of its head before merge. Main is releasable after each PR.

**What callers see along the plan.** Until PR 9, every caller is served the copy that `main` serves today: `adminPrecedence`, then version resolution over the union of the remaining visible layers. The only second copies are the ones of [C16](#c16-second-copies-that-exist-today), and the transitional unique indexes keep every `(artifact_id, version)` in one layer. PR 9 is the first PR that changes which copy a caller gets, and only for those second copies, after PR 8 has updated every consumer. PR 10 is the first PR that admits new second copies, from the first start of its build.

| PR | Scope | After merge | Tests |
|:--|:--|:--|:--|
| 1. Scope refusal | `parseScope` refuses a version part that begins with `layer:` or holds a second `@`; the §6.3.1 sentence. Independent of the rest; ships now as its own PR ([OQ-18](#oq-18-fixes-that-can-ship-now)). | A layer-qualified scope grants nothing. Every scope valid today keeps its meaning. | The review's reproduction as a test; the existing `@1`, `@*`, and pin cases in `scope_test.go` |
| 2. Session keys | Shipped as PR #336, which keys each pin by the tenant, the digest of the authentication flag, the subject, and the `session_id`, and the artifact ID, with the §4.7.6 text; PR #339 bounds the pins. No further work in this PR; PR 9 changes the pin value to `{layer, version}`. | Shipped. | Shipped with PR #336 and PR #339 |
| 3. Spec | The remaining edits of [D15](#d15-spec-sections-that-change). | No code change. | `make coverage-gate` |
| 4. Metadata keys and the rollback floor | `layer-keys-1` in parts: new keys, transitional unique indexes, overlap rebuild, `idx_deps_from`, `artifact_attestations.layer_id`; the transitional-index violation mapped to the concurrent conflict; layer parameters on the `Store` methods; `ListLayerManifests`, `ListManifestsInLayers`; `canonicalPlan`, `planDigest`, `rereadRow`, `VersionAttestations`; the tenant creation that runs its part; `migrate-to-standard` running the target's migrations; `podium-server layer-keys migrate` and `podium admin layer-keys migrate`; the start refusal `config.layer_keys_migration_required` for a part that must change a key, an index, or rows outside the default single-node layout, with its §6.10 entry; the form test that lets any start run a part with nothing to change; schema setup that stays additive on old-form tables; the refusal of a store from a newer build (`config.store_from_newer_release`, with its §6.10 entry); the chart's `migration.mode: layer-keys` and the `podium.validate` checks for it; the floor, closed-route, upgrade, rollback, return, GitOps, and Docker Compose documentation of [D11](#d11-migration-and-rollback-floor). | Served copies unchanged. 0.8.0 is a rollback floor; a rollback restores the pre-upgrade backup. | Conformance cases with one combined assertion each; migration from a 0.7.0 fixture and from a `main` fixture with attestation links; concurrent starts on one Postgres store; a start killed after some parts, which serves nothing and resumes; a store of several hundred tenants under the default `max_locks_per_transaction`; a tenant creation over an old-form schema; two layers racing one `(artifact_id, version)`, answered as the concurrent conflict; plan-digest golden; chart render tests for `layer-keys` (the Job's command, the refusal of serving replicas and of a missing or equal `previousImage`); an end-to-end start over a 0.7.0 Postgres store that exits with `config.layer_keys_migration_required`, including a store that holds tenants and layers and no manifest row; starts over a fresh Postgres store, including two concurrent pods and a start after a failed first start that wrote the default tenant, whose parts write only records; an open of a 0.7.0 SQLite fixture, as `migrate-to-standard` opens its source; the refusal of a store that holds an unknown `layer-copies-` record, with a `// Matrix:` annotation; a second SQLite run that fails after the busy timeout and a later run that resumes; `migrate-to-standard` from a 0.7.0 source |
| 5. Vector keys | `vector-keys-1` in parts per tenant with a final key part: per-layer keys on every backend, SHA-256 IDs on Qdrant and Weaviate, `RowKey.Layer`, the collocated backfill that keeps DOMAIN.md vectors, no DOMAIN.md entry in `vector_rekey` and the old-ID delete of each DOMAIN.md embedding write, `vector_rekey`, captured whatever the vector settings, and its five-step drain (§13.4); the mark of an entry by every newer write of its new ID before the backend write, and the conditional completion of an outbox row (§4.7); every purge, the deprecated-version purge included, deleting the purged versions' per-layer vectors, the entries on every store, and their old IDs on managed backends (§8.4); the table rule of `vector-keys-1` with `config.vector_store_unavailable` before the records and the BM25 skip after them, the backstop re-run of every part over an old-form table with its claim, the deletion of an ambiguous artifact vector without a layer, and the transitional-index drop after `layer-copies-1` ([D11](#d11-migration-and-rollback-floor)); `PODIUM_PGVECTOR_DSN` in §13.12; `config.vector_store_unavailable` with its §6.10 entry; the advisory lock of a separate pgvector part; removal of the PR #314 repair, its layerless key deletion, and its setting, with its upgrade notes rewritten. | Served copies unchanged; vectors keyed per layer. | `vectortest` cases; drain tests with a fake managed backend, including a purge and a re-registration during the drain; a purge that deletes its entries' old IDs and no other; a reembed during the drain, after which the row holds the new vector; a newer write that straddles the drain's move, a failed write after the mark, and an outbox attempt on another replica whose row the drain re-queues; a pass stopped between its last two steps; the deprecated-version purge on sqlite-vec and on a managed backend; a start with vectors disabled followed by one with vectors enabled, on SQLite and on pgvector; a command whose pgvector DSN falls back to the metadata database; two concurrent backstop re-runs; a re-run after `layer-copies-1` with copies stored, which ends without the transitional index; a restart with pgvector down after migration, which serves; a run that cannot reach a collocated vector database before the records exist, refused with `config.vector_store_unavailable`, with its §6.10 cell in `tools/matrix/matrices.go` and a `// Matrix: §6.10 (config.vector_store_unavailable)` envelope test; a backfill that keeps `@domain:<layer>` vectors; a full reembed on a `main`-written managed store that leaves one point per layer and path; several hundred tenants under the default `max_locks_per_transaction`; a run killed after some tenant parts, which resumes; two runs on one separate pgvector database; a store migrated by a PR 4 build receiving `vector-keys-1`; live tests in the release lane |
| 6. Wire additions | `layer` on HTTP load and `layer_pins` on batch; delivery record version 3 on request and `delivery_record`; the entity tag and `HEAD` headers; `layer` in search and `load_domain` results. Bare resolution is unchanged. | A qualified read serves the named layer. Clients that ask receive version 3. Every cached record revalidates once against the new tag. | HTTP integration tests for qualified reads, negotiation in both directions, and the tag over two copies with one content hash |
| 7. Per-copy read internals | `linksVisible` and `namesHiddenVersion` with the layer; overlap per copy and the overlap report through the choke point; the ranking change. | Served copies unchanged. | The read half of the oracle tests, run against [C16](#c16-second-copies-that-exist-today) copies |
| 8. Consumers | podium-mcp `layer` argument, resolution-index keys, delivery directories, revision marks and session references with the layer, full-tag `HEAD` comparison, version 3 rules and error details, and the layer-change log line; `podium sync` loads by manifest layer, `toggles.add[].layer`, qualified includes and `--add`, and the layer-change line; `podium artifact show --layer`; `podium verify`; the Python and TypeScript SDKs. | Consumers handle several copies and layer moves before resolution changes. | End-to-end tests on Linux with `GOCOVERDIR`; SDK suites; shared delivery-record vectors; a 0.7.0 consumer against this registry and this consumer against a 0.7.0 registry; the mark cap across scopes and layers |
| 9. Resolution | `resolvedManifests` and the resolution order of [D1](#d1-resolution-rule); per-layer version resolution; the session pin value `{layer, version}`; `overrides`. | For an ID with [C16](#c16-second-copies-that-exist-today) copies, each caller is served the first copy in its order, and an owner whose personal layer holds such a copy moves to it. | Resolution table tests, including bypass registries, the admin override with personal copies of several users and with the admin's own personal copy, which serves the admin from `O`, SCIM groups of the routed tenant, and sessions, an evicted pin included |
| 10. Copies | `layer-copies-1` in parts, before serving, after `vector-keys-1`; per-layer reads in ingest; removal of the collision, the takeover, `artifact.taken`, the PR #308 stopgaps, and `ConflictReport.Concurrent`; per-layer `N`, deprecation flip, and quota count; filesystem `Walk` keeps the highest copy; `lint.shadowed_artifact`. When a release is cut inside the plan, the floor and full-stop documentation for each release that first carries `vector-keys-1` or `layer-copies-1`. | Several copies of an ID become reachable from the first start of this build, after every transitional index is gone. | Ingest unit and integration tests; the ingest half of the oracle tests; the §11 equivalence test with a same-ID pair; a start killed during `layer-copies-1`, which serves nothing and resumes; `layer-copies-1` on a store with pending `vector_rekey` entries, after which a second copy of one `(id, version)` is stored and the drain moves each entry's own point; removal of the `// Matrix:` annotations for `ingest.collision` |
| 11. Web UI | After PR 6: the §13.10 artifact address with its layer part in the §4.2 canonical encoding and the catalog for a malformed route; the layer mark on every search and domain row; the version picker and the latest check within the route's layer; the single "No such copy" message, and the held page kept only when it shows the same layer's copy; the usage figures of the copy on every page and the overlap of the copy on a page that names a layer, read with the PR 13 parameters. After PR 9: the served-from line, drawn only where `overrides` is non-empty, and the copy banner with its second read and its failure arm. Bundle rebuild in each part. The layer picker of earlier revisions is dropped (decision of 2026-12-01). | Display only. | `route.test.tsx` with every row of the route grammar, a round trip of each address through the parser, including IDs and layer IDs that hold `@`, `:`, `/`, a space, and `!'()*`, and every malformed form; row rendering with and without `layer` on a listing row, a ranked row, and an at-scale table row; viewer rendering of the served-from line with and without `overrides` and its links, the banner where the layers differ, no banner where they match or while the second read is pending, the banner's failure arm, the version picker and the latest check keeping the layer, a not-found page identical for a hidden and a missing layer, a held page replaced by the message when the route names another layer and kept with the refusal when it names the same layer, and the overlap read carrying the route's layer on a page that names one and none on a bare page; the usage read carrying `copy_layer` from the route on a page that names a layer, from the served response's `layer` on a bare page, none when that response has no `layer`, and none on rows; the web-ui CI job |
| 12. Policy with mark reset | `podium layer update --id <id> --restore-trust-from <file>` and its request, `PUT /v1/layers/update?id=<id>` (`layerUpdate` in `cmd/podium/layer.go`), carry every member of the trust policy (`trust_mode`, `trust_requirements`, `trust_require_types`, and `trust_layer_root`, each cleared when the file omits it) with the mark reset and the recorded commit (`reset_attestation_mark`, `to_commit`). `--reset-attestation-mark` and `--to-commit` are also accepted beside the individual policy flags. The update applies the policy, the cleared mark, and the recorded commit in one store write and takes no ingest claim; `PutLayerConfig` keeps the stored attestation record whatever the caller passes (`pkg/store/layer_attestation.go`), so the store gains a method for that write. The cycle that the update requests claims the layer the ordinary way, so it hands its claim back on failure as any requested cycle does. The update records `layer.attestation_mark_reset`, with `layer.config_changed` or `layer.user_registered` only when the configuration also changes (§7.3.1). The file is a layer object that `podium layer show <id>` writes. The command recognizes it by a string `id` equal to `--id` and a non-empty `source_type`, and refuses, with exit status 1 before any request, a file that it cannot read, that is not one JSON object, that fails that test, that holds a member of the wrong type, or whose `attested_commit` it would send and that is not a full lowercase 40- or 64-digit hexadecimal name. For a `local` layer it sends no `to_commit`, because a `local` layer relies on the mark alone (#349). For a custom source type whose provider answers no lineage query, the update that carries the saved commit is refused, and the operator removes `attested_commit` from the file (§7.3.1). A cycle that claimed the layer before the update cannot write its mark over the reset: a record write that advances the mark applies only while the stored mark, the recorded commit, and the trust policy equal the values the cycle read at its claim, and the link write compares the claim and the policy even with an empty plan (#349). §4.7.11 *Mark reset* states every order of a break-glass reingest against such an update, the equal-reset case, and the path-bootstrapped visibility write, and §7.3.1 states which writes compare the claim and when the reingest response carries `superseded: true`. Freeze windows: no check applies to a layer update, so the policy and reset are stored at once and the requested cycle is refused until the window ends. Independent of the key change; it must ship in the release that carries PR 4, because the return to 0.8.0 after a rollback uses it. | A layer's whole policy can be restored with its mark in one write. | Integration tests: a restore from a saved object whose requested cycle refuses a signed state that does not descend from the saved commit; a saved object with no requirement and one with `trust_require_types` and `trust_layer_root`, each compared member by member after a restore; a saved `local` object with `attested_commit`, restored without the commit; the recognition and form refusals of the file, with their exit statuses; a reset-only update recording the reset event alone; a cycle that claimed the layer before the update, superseded at its record write; an equal reset with a policy change, superseded through the policy comparison; a policy change between the claim and the link write of an unchanged tree under `none` and under `warn`; the break-glass orders of §4.7.11, a path-bootstrapped layer included |
| 13. Per-copy report reads | The §7.3.1 overlap report's `layer` parameter, accepted only with `artifact`, which describes that layer's copy; the §8.7 usage report's `copy_layer`, accepted only with exactly one `artifact` and without `layer`, in `GET` and `POST`; the `registry.invalid_argument` refusals of each. Builds on the per-copy overlap records of PR 7 and the per-layer usage rows. | A client can read one copy's overlap and usage. Reads without the parameters are unchanged. | Integration tests for each parameter: a non-served copy's diagnostics and counts; the serving layer answered as without the parameter; byte-identical pairs for a hidden, missing, and soft-deleted layer and for a hidden layer with and without the ID; the refusals |

PR 1 is independent and ships now, before PR 3 ([OQ-18](#oq-18-fixes-that-can-ship-now)). PR 12 is independent and merges before the release that carries PR 4. PR 2 has shipped. PRs 4 to 10 are sequential. PR 13 follows PR 7, and the first part of PR 11 follows PR 13. PR 11 lands in two parts, after PR 6 and PR 13, and after PR 9.

**Oracle tests.** For every channel of [D10](#d10-existence-oracle-analysis), a pair of runs that differ only in whether a hidden layer holds the ID, version, or package, with an assertion that the caller-visible output is byte-identical: ingest results and reingest responses, overlap diagnostics, `load_artifact` errors and audit events, search results and `total_matched`, `load_domain`, the quota read, the usage report with and without `copy_layer`, the overlap report with and without `layer`, the web UI's "No such copy" page, the §7.6 stream, and `/v1/attestations/{digest}`.

---

## Decisions

Each entry states the question and its decision. OQ-7 was decided on 2026-12-01 before the others, and every other entry was decided on 2026-12-01 with revision 12. The entries keep the numbers that earlier revisions and review comments cite. Every entry except OQ-2 keeps its anchor. Revision 12 renamed OQ-2 from *User-defined layers on a bypass registry*, so a link to `#oq-2-user-defined-layers-on-a-bypass-registry` in an earlier review comment no longer resolves.

### OQ-1. Same-ID copies in two admin-defined layers

The alternative keeps 0064 D-2 for two admin-defined layers and applies option B to user-defined layers only. It keeps an ingest oracle between admin layers whose authors cannot see each other's layers, and keeps `ingest.collision`.

**Decision of 2026-12-01:** apply option B to every pair of layers, two admin-defined layers included, as [D1](#d1-resolution-rule) states.

### OQ-2. User-defined layers the caller does not own

The question was where a user-defined layer that the caller does not own ranks. Revision 11 placed such layers below the admin-defined layers and gave the bypass registries as the reason. A reason tied to a deployment mode is unnecessary. A bypass registry installs no request-time identity verifier, so no caller of it has a verified subject and no caller owns a layer, and a rule for layers the caller does not own covers such a registry without naming it. The `config.identity_provider_removed` start refusal (§4.6, §13.2.3, §13.10) bounds where a bypass occurs. It refuses a start without a request-time identity verifier, public mode included, over a store that holds the record of a verified start, which every start with a verifier writes from 0.8.0 on, unless the operator acknowledges the removal with `--allow-identity-provider-removal`. An acknowledged start deletes the record. A store holds no record when no start with a verifier, of 0.8.0 or a later release, has opened it, unless `migrate-to-standard` copied the record from its source (§13.10).

**Decision of 2026-12-01:** one general rule, which names no mode as its reason: a user-defined layer that the caller does not own (`U` in [D1](#d1-resolution-rule)) ranks below the admin-defined layers. The case that applies regardless of mode justifies it. The §4.7.2 admin diagnostic override (`as_admin=true`), which every registry that verifies identity offers, shows an admin every other user's personal layers, and a bare load by that admin serves the admin copy of an ID ahead of another user's personal copy. On a bypass registry no caller has a verified subject, so no caller owns a layer, and the same rule places those layers below the admin-defined layers. A single user on a standalone registry uses the workspace overlay for a local override.

### OQ-3. Pins that the serving layer cannot meet

Falling through to another layer that holds the pinned version makes a pin's layer depend on which versions each layer holds.

**Decision of 2026-12-01:** no fall-through. The load is `registry.not_found`, and the consumer qualifies the reference.

### OQ-4. Layer qualifiers in authored references

A qualified `delegates_to:` binds authored content to one deployment's layer IDs.

**Decision of 2026-12-01:** refuse a qualified authored reference with a lint error.

### OQ-5. Layer qualifiers in OAuth scopes

`parseScope` stores the version part unparsed, so `podium:read:finance/*@layer:team-finance` grants discovery of `finance/*` in every visible layer. Revision 2 proposed parsing the version part with `version.ParsePin`, which would break `@1` and `@*`, which `ScopeMatchesVersion` accepts and the tests pin.

**Decision of 2026-12-01:** `parseScope` refuses a version part that begins with `layer:` in any letter case or holds a second `@`, so such a scope is malformed, grants nothing, and narrows, and every scope valid today keeps its meaning. Scopes gain no layer form. The fix ships on its own as PR 1 ([OQ-18](#oq-18-fixes-that-can-ship-now)).

### OQ-6. The `overrides` member

**Decision of 2026-12-01:** add it, listing visible layers only, outside the delivery record.

### OQ-7. Rollback

**Decision of 2026-12-01:** "(a). No downgrade command". A rollback from 0.8.0 to 0.7.0 stops 0.8.0, restores the backup taken before the upgrade, and starts 0.7.0, as [D11](#d11-migration-and-rollback-floor) states with what the restore loses. 0.8.0 is a rollback floor, and the upgrade from 0.7.0 is a full stop.

The reasons:

- Podium is pre-1.0. `.claude/rules/code-best-practices.md` states that a backward-incompatible change lands in a MINOR bump and that the code adds no compatibility shims, dual code paths, legacy flags, or migration paths for external compatibility. A downgrade command is such a migration path.
- A downgrade cannot preserve copies that 0.7.0 cannot represent. Once two layers serve one ID to different callers, no single 0.7.0 state keeps what every caller could load, so a downgrade can only refuse or discard copies, and the operator resolves the refusal by removing copies at their sources or by restoring the backup anyway.
- The command needed process leases on the database clock, write fencing on every write transaction, a claim with staleness rules, two markers, a per-row marker, and a resumable per-part restore. Revisions 2 to 4 added that machinery, and most review findings of revisions 3 and 4 were in it. The copies gate of revision 4 existed so that the downgrade's marker and the ingest rules switched together on running replicas.

The decision is recorded and needs no further sign-off.

### OQ-8. The dependency ranking signal

Per-layer copies make it easy for `bob` to raise the rank of an ID in `alice`'s search with personal artifacts that reference it.

**Decision of 2026-12-01:** count only edges whose recording layer is the caller's serving layer for their source.

### OQ-9. Shadowed copies in filesystem sources and lint

**Decision of 2026-12-01:** `podium sync` keeps the highest-precedence copy, names each overridden copy on standard error, and exits 0. `podium lint` reports the warning `lint.shadowed_artifact`, naming the ID and both layers.

### OQ-10. Release

**Decision of 2026-12-01:** land this design in 0.8.0, so the takeover, `artifact.taken`, the `concurrent` member, and the PR #314 background repair never ship, the 0.8.0 changelog folds PR #302 and PR #308 into this entry, and the one full stop of the upgrade from 0.7.0 covers PR 4 to PR 10. If a release is cut inside the plan, each later release that first carries `vector-keys-1` or `layer-copies-1` is a full-stop upgrade through the chart's `layer-keys` Job and names a rollback floor of its own ([D11](#d11-migration-and-rollback-floor)).

### OQ-11. The delivery record version

A flag day on version 3 breaks old consumers against a new registry and new consumers against an old one.

**Decision of 2026-12-01:** negotiate per request ([D6](#d6-naming-the-serving-layer-and-revalidation)). A client receives version 3 when it asks for it; a consumer that names a layer, or whose `require_layer_verification` setting is `true`, requires it and reports a version 2 answer with `details.constraint: "delivery_record"`, which names an older registry; every other consumer accepts version 2. The setting is `false` by default and independent of `min_server_version`. 0.9.0 requires version 3 on every response and removes the setting (issue #345). The entity tag covers the version, so a cache that holds version 2 records refetches them.

**Decision of 2026-12-02 (option B), which supersedes the answer above for sync:** the decision of 2026-12-01 made server-source sync, which names each manifest entry's layer, refuse every record of a 0.7.0 registry, which contradicts D16 row 8. A layer is now named explicitly when it comes from the consumer's caller or configuration, and implicitly when the consumer takes it from a registry response, which is the `layer` of a sync-manifest entry. An explicit name requires version 3 as before. An implicit name accepts a version 2 record while `require_layer_verification` is `false`, under three checks of sync:

- A version 2 response whose `layer` member names another layer than the entry is refused with the constraint `layer`, which catches a registry whose rows changed between the manifest read and the load.
- The record version floor: a target whose lock records the top-level `delivery_record: 3`, which it gains once it writes an artifact from a version 3 record and keeps through manual syncs and removals, refuses every version 2 record. A rollback of the registry by restore is recovered by removing that one lock member.
- Within one materialization of a target (a one-shot sync, one `--config` target, one watch cycle, one override, or one render), a version 2 record is refused when another load of that materialization received version 3 from the same source, whichever arrived first.

The floor and the in-materialization rule fail the target before it writes, and each has its own §6.10 message. `true` still refuses every version 2 record. The layer that sync records from a version 2 record is the manifest's, which no record attests, and the choice of copy follows the unsigned manifest under either setting.

### OQ-12. A personal copy under a consumer `require` rule

**Decision of 2026-12-01:** refuse with the attestation code, as for any record. The consumer does not re-resolve, and `alice` qualifies the include or signs her copy.

### OQ-13. Qualified includes and mixed versions

A 0.7.0 `podium sync` reads `finance/ap/pay-invoice@layer:team-finance` as a glob that matches nothing.

**Decision of 2026-12-01:** keep qualified includes and qualified `--add`, and state in the upgrade notes that a 0.7.0 binary that shares the `sync.yaml` or the target drops a qualified include and reads a qualified toggle as a bare ID.

### OQ-14. Revision marks across layers

Per-layer marks fix the false refusal of [D12](#d12-mid-session-changes-and-revision-marks) and weaken the path-replay protection across layers.

**Decision of 2026-12-01:** per-layer marks with the log line of [D12](#d12-mid-session-changes-and-revision-marks), within the per-scope marks of PR #337. Binding a delivery record to its requester is a separate design.

### OQ-15. Proposal pipeline

**Decision of 2026-12-01:** a spec PR with an adversarial review, followed by the code PRs of [D16](#d16-implementation-plan).

### OQ-16. Layer IDs as a registration oracle

Registration answers `403` for a taken layer ID, hidden or soft-deleted, and `201` for an unused one, so any caller learns which layer IDs exist. Qualifiers put layer IDs into references, which makes the IDs more prominent without disclosing more: a layer ID says nothing about the artifacts of the layer, and every artifact read through a qualifier still answers a hidden layer like a missing one. Removing the oracle would need a namespace per owner for user-defined layer IDs, which changes every layer endpoint.

**Decision of 2026-12-01:** accept the oracle. §7.3.1 states that layer IDs are not secret and advises operators to keep confidential names out of layer IDs. A per-owner namespace is a separate design.

### OQ-17. Admin signal and control over personal overrides

Nothing an operator reads today records that a personal copy overrides an admin copy for its owner, and a tenant whose trust floor is `none` has no way to keep an ID admin-served. Revision 11 recommended these additions:

- An admin report, `GET /v1/admin/shadows` and `podium admin shadows`, listing each `(artifact_id, admin layer, user-defined layer)` of the routed tenant where the user-defined layer's servable copy is its owner's serving copy and the owner can see the admin layer. The report reads layers the admin may not see, so it is a §4.7.2 diagnostic override: it requires the admin role, emits `admin.visibility_override` before it answers, and narrows by the caller's read scope.
- The operator audit event `artifact.shadowing` when a user-defined layer stores the first servable version of a copy that becomes its owner's serving copy over a copy in an admin layer the owner can see, recorded by ingest. Its condition reads only the owner's visible layers, so its draw on the audit-volume budget discloses nothing. The event and the report evaluate the owner's view with the routed tenant's directory groups only, because neither has a token of the owner; a shadow that only a token-only group membership creates is missed, and nothing is disclosed.
- The admin-defined layer key `user_overrides: allow | deny`, default `allow`, in `registry.yaml` and the layer object. For an ID that a visible `deny` layer holds, the caller's owned layers rank immediately below the highest such layer, and the admin-defined layers keep their configuration order. The owner's ingest is unchanged, so the key discloses nothing, and the owner sees from `overrides` and the serving layer that the admin copy wins.

**Decision of 2026-12-01:** the design drops all of them, so it adds no `user_overrides` layer key, no admin shadow report, and no `artifact.shadowing` audit event. The reasons:

- A personal copy overrides an admin copy only for its owner. In the resolution order of every other caller who sees an admin copy of the ID, a §4.6 bypass view and the §4.7.2 override included, that admin copy ranks above the owner's personal copy. A caller who owns a personal copy of the same ID is served that copy.
- The owner can already override any artifact locally through the workspace overlay (§6.4), so a registry-side block would not stop the owner from using other content.
- An organization that needs approved content enforces it with consumer signature requirements. Under a `require` rule a consumer refuses an unsigned personal copy ([OQ-12](#oq-12-a-personal-copy-under-a-consumer-require-rule)).
- The serving layer, which every response that serves or lists an artifact names, and `overrides`, which `load_artifact`, batch, and sync manifest responses carry, make a forgotten personal copy visible to its owner ([D6](#d6-naming-the-serving-layer-and-revalidation)).

### OQ-18. Fixes that can ship now

The scope refusal fixes a defect of `main` that exists without this design. The session-key fix shipped as PR #336 on 2026-12-01, with the bound of PR #339: a session ID that two identities or two tenants reuse no longer shares its pins.

**Decision of 2026-12-01:** ship the scope refusal now, as PR 1 of [D16](#d16-implementation-plan), with its spec sentence, an adversarial review, and its tests, before the spec PR of the design.
