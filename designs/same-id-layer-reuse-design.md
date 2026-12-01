# Same-ID layer reuse: per-layer keys and per-caller resolution

| Field | Value |
|:--|:--|
| Status | Draft for sign-off, revision 1 |
| Date | 2026-11-30 |
| Branch | `design/same-id-layer-reuse` |
| Decision | Option B, chosen on 2026-11-30 |
| Replaces | Proposal 0064 decision D-2, the takeover of PR #302, and the stopgaps of PR #308 |
| Extends | §4.6, §4.7, §4.7.3, §4.7.6, §4.7.10, §4.7.11, §6.5, §7.2, §7.3.1, §7.5, §7.6, §13.4, §13.11.3 |
| Related | PR #301, PR #305, PR #314, PR #318, `designs/author-attestation-design.md` (revision 10, branch `design/author-attestation-rev3`) |

## Summary

An artifact ID may exist in several registry-side layers of one tenant at the same time. Each copy is stored under its own key, which adds the layer to every key that today holds only the tenant, the artifact ID, and the version. A caller that names a bare ID receives the copy from the highest-precedence layer that the caller can see and that holds a servable row of the ID. A user-defined layer that the caller owns ranks above every admin-defined layer, so a personal copy overrides the admin copy for its owner and for no other caller.

Ingest stops reading the rows of other layers. The `ingest.collision` rejection, the admin takeover of PR #302 with its `artifact.taken` event, and the cross-layer version rules of PR #308 are removed, because no row of another layer can block, confirm, or take a row of the ingesting layer. The existence oracle that those rules confined, and the ID squatting that PR #302 answered, disappear at the source.

A client can still address one copy explicitly. Structured surfaces take a separate `layer` parameter, and surfaces that hold one string take the reference form `<id>@layer:<layer-ref>[@<pin>]`. Every response that serves or lists an artifact names the serving layer, and a `load_artifact` response also lists the lower-precedence visible layers that the served copy overrides, so an override is never silent. The §4.7.10 delivery record frames the layer, so a consumer verifies which copy it received.

The migration rebuilds the primary keys of the manifest, outbox, attestation-link, overlap, and vector tables at the first start of the new release. The previous release cannot write to the rebuilt tables, so the release ships a downgrade command that collapses each `(artifact_id, version)` held by several layers to one row and restores the previous keys.

PR #302, PR #308, PR #314, and PR #318 are unreleased: `CHANGELOG.md` lists them under `[Unreleased]`, and `internal/buildinfo/buildinfo.go` holds `Version = "0.7.0"`. When this design lands in 0.8.0, the takeover and the stopgaps never ship, and the upgrade path that matters is the one from 0.7.0.

## Goals

- Store several copies of one artifact ID, one per layer, with no key shared between layers.
- Resolve a bare ID per caller to the highest-precedence visible copy, with personal layers above admin layers for their owner.
- Fix the exact storage keys, wire identifiers, paths, and URLs before any code is written.
- Give pinned consumers a way to stay on one copy, so a pin never moves between layers without the consumer asking for it.
- Name the serving layer in every response and in the web UI.
- Remove every path by which a caller learns whether an ID, a version, or content exists in a layer that the caller cannot see, including ingest answers, errors, counts, search, the deleted-layer listing, change events, and attestation reads.
- Migrate every store forward in place and define a rollback to 0.7.0.

## Non-goals

- Layer-level oracles. A layer registration whose ID equals a hidden layer's ID is answered by the layer endpoints today, and this design does not change that answer. It is noted under [D10](#d10-existence-oracle-analysis) as out of scope.
- Quantity channels that predate this design: the tenant-wide storage figure that the storage quota check at ingest compares, and the timing of content-addressed object writes. [D10](#d10-existence-oracle-analysis) lists them.
- The workspace local overlay (§6.4). It stays the highest-precedence source in a consumer's view and keeps its own collision rule.
- Binding a delivery record to the identity it was served to. [D9](#d9-mid-session-changes-and-revision-marks) records the residual replay risk.

## Key terms

- **Copy.** The stored rows of one artifact ID that one layer contributes. A copy holds one or more versions.
- **Servable row.** A row that a read path may serve: not soft-deleted, and not retired under the §4.1 removed-type rule or the §4.6 no-inheritance rule. `servableRows` in `pkg/registry/core/servable.go` applies this filter today.
- **Owned layer.** A user-defined layer whose stored owner equals the caller's verified subject. Outside the bypasses of §4.6, a caller sees a user-defined layer only when it owns it.
- **Resolution order.** The order of the caller's visible layers that resolution walks, highest first. [D1](#d1-resolution-rule) defines it.
- **Serving layer.** The layer of the copy that a read serves to a caller for an ID.
- **Overridden layers.** The visible layers below the serving layer that hold a servable row of the same ID.
- **Layer-qualified reference.** A reference that names the layer of the copy it addresses.
- **Layer reference** (`layer-ref`). The textual form of a layer ID inside a reference, defined in [D3](#d3-client-visible-identifiers).

## Example used throughout

Tenant `acme` has these layers, lowest precedence first:

| Layer | Class | Visibility | Holds `finance/ap/pay-invoice` |
|:--|:--|:--|:--|
| `org-defaults` | admin-defined | `organization: true` | `1.0.0` |
| `team-finance` | admin-defined | `groups: [acme-finance]` | `1.0.0` (other bytes), `1.2.0` |
| `alice-personal` | user-defined, owner `alice` | `users: [alice]` | `1.3.0` |
| `bob-personal` | user-defined, owner `bob` | `users: [bob]` | none |

`alice` and `bob` are members of `acme-finance`. `carol` is a verified member of `acme` outside that group. `dave` sends no credential.

---

## Current state

Every statement in this section was read from the code on `origin/main` at `e160f909`. Statements that could not be verified are marked.

### C1. Manifest rows

| Store | Key | Where |
|:--|:--|:--|
| SQLite | `PRIMARY KEY (tenant_id, artifact_id, version)`; `layer TEXT NOT NULL DEFAULT ''` is a plain column | `pkg/store/sqlite.go`, `applySchema`, table `manifests` |
| Postgres | The same key, per org schema (`org_<id>`) | `pkg/store/postgres.go`, `orgTableStmts` |
| Memory | Map key `mkey(tenant, artifact, version)` = `<tenant>/<artifact>@<version>` | `pkg/store/memory.go`, `mkey` |

Indexes: `idx_manifests_tenant_type (tenant_id, type)` and `idx_manifests_tenant_layer (tenant_id, layer)`. No index starts with `(tenant_id, artifact_id)` apart from the key.

Writes use `INSERT ... ON CONFLICT (tenant_id, artifact_id, version) DO NOTHING` and `DO UPDATE` (`sqlite.go` around the manifest put, `postgres.go` likewise), then `classifyExistingManifest` in `pkg/store/store.go`. That function reports `ErrImmutableViolation` when the stored row has another content hash or another layer, so a row of one layer blocks the same `(artifact_id, version)` for every other layer.

Every `Store` method that addresses one version takes `(tenantID, artifactID, version)` with no layer: `GetManifest`, `RehashManifest`, `SetPackageDigest`, and the outbox methods `MarkVectorPendingDone`, `MarkVectorPendingRetry`, and `MarkVectorPendingHeld`.

### C2. Ingest

`Ingest` in `pkg/registry/ingest/ingest.go` reads every row of the tenant once, soft-deleted rows included (`listManifestRows`, which calls `ListManifestsIncludingDeleted`), and groups it by artifact ID. Several rules then read rows of other layers:

- **Collision.** `crossLayerRows` and `otherLayerHold` (`autoversion.go`, `layer_class.go`) reject an artifact whose ID a servable row of another layer holds, and an authored version that any row of another layer holds, served, soft-deleted, or retired. `collisionRejection` builds `ingest.collision` with the fixed reason of `layer.Collision.Reason()` in `pkg/layer/collision.go`, which names no layer.
- **Takeover (PR #302).** For an admin-defined layer, `collisionExempt` exempts the rows of user-defined layers, and `manifestPlacer.commit` calls `Store.TakeArtifact` (`pkg/store/layer_takeover.go`). That transaction deletes every row of the ID that a user-defined layer holds, with its outbox entries, overlap records, edges, and attestation links, then stores the admin row. `recordTakeover` emits `artifact.taken` (`pkg/audit/audit.go`, `EventArtifactTaken`) and deletes the vectors through `Request.VectorDelete`, which has no other caller.
- **Versions another layer holds (PR #308).** `heldByOtherLayer`, `racedByUserRow`, and `commitConflict` answer a row of another layer as a collision, and a concurrent one as a conflict with `Concurrent: true`. The reingest response carries it as `"concurrent": true` (`pkg/registry/server/layers.go`), and `podium layer reingest` prints a dedicated line for it (`cmd/podium/layer.go`).
- **Registry-assigned versions.** `assignVersion` in `autoversion.go` reads the duplicate-content set from the ingesting layer alone, and derives `N` in `0.0.0-auto.<N>` from the highest `N` that any row of the ID carries in any layer. The assigned number therefore reflects other layers' rows.
- **Artifact-count quota.** `tenantHasArtifact` counts an ID once across the tenant. `Request.ArtifactCountQuota` is set by tests alone (`quota_test.go`, `holder_order_test.go`); no production caller sets it.
- **Deprecation flip.** `tenantHasNonDeprecatedVersion` decides whether a deprecated version "flipped" `deprecated: true` from the rows of every layer, and the answer decides whether `artifact.deprecated` reaches the §7.6 stream and §7.3.2 receivers.
- **Lint references.** The prose-reference rule resolves `<id>[@pin]` against `artifactCatalog(records)` in `pkg/lint/body_rules.go`, which is the snapshot being linted. It reads no other layer.

### C3. Read path

- `visibleManifests` (`pkg/registry/core/core.go`) lists every manifest of the tenant (`ListManifests`), keeps the servable rows of the layers that `layer.EffectiveLayersWith` admits, applies `adminPrecedence`, and applies the read scopes.
- `adminPrecedence` (`pkg/registry/core/precedence.go`, PR #302) drops a user-defined row of an ID when a visible admin-defined layer holds a row of the ID. Rows of one class are left to version resolution.
- `LoadArtifact` collects every visible row of the ID into `candidates` and resolves the version over their union, keyed by version alone (`byVersion map[string]store.ManifestRecord`). Two layers holding one version would overwrite each other in that map; the store key prevents it today.
- A `sha256:` pin selects, through `contentPinMatch`, the most recently ingested candidate with that content hash, whichever visible layer holds it.
- Session pins: `Registry.sessions map[sessionKey]string`, with `sessionKey{session, id}` mapped to a version.
- `EffectiveView` (`effective_view.go`) and the listings of `load_domain`, search, usage, and overlap collapse rows to one per ID with `dedupeLatest` (`domain_load.go`).
- `layerConfigs` composes admin-defined layers by `ord` below every user-defined layer, and `ListLayerConfigs` orders by `ord ASC, id ASC` (`postgres.go` and `sqlite.go` use the same `ORDER BY ord ASC, id ASC`).
- In a bypass registry (public mode or no identity provider), `visibleManifests` passes every layer to `adminPrecedence`, so every caller sees every user-defined layer's rows unless an admin-defined layer holds the ID.

### C4. Dependency edges

Table `dependencies (tenant_id, from_artifact, to_artifact, kind, layer, deleted_at)` with no key and the index `idx_deps_to (tenant_id, to_artifact)`. `edgesFor` records `to_artifact` with the pin stripped by `version.StripPin`, so an edge names a bare ID. `DependentsOf` (`dependents.go`) returns an edge when the caller is served `from_artifact` by the edge's layer and can see both IDs. `dependencyRanking` counts in-degree across the tenant, which §4.7.3 states.

### C5. Attestation storage

- `attestations`: `PRIMARY KEY (tenant_id, digest)`, with a `layer_id` column (`pkg/store/attestation_sql.go`).
- `artifact_attestations`: `PRIMARY KEY (tenant_id, artifact_id, version, predicate_type, instance, signer_issuer, signer_identity)`, no layer.
- Memory: `links map[string]map[LinkKey]AttestationLink` keyed by `mkey(tenant, artifact, version)` (`attestation_memory.go`).
- `LoadAttestation` (`pkg/registry/core/attestation.go`) serves a bundle to a caller who sees a linked version. `namesHiddenVersion` withholds it when any servable row of the tenant matches a subject's `(id, package digest)` and the caller does not see `(id, version)` of that row.

### C6. Vectors and the vector outbox

- Outbox `vector_pending`: `PRIMARY KEY (tenant_id, artifact_id, version)` with a `layer` column; in Postgres it lives in `public`. Memory keys it by `mkey`.
- The `vector.Provider` SPI already takes the layer on `Put`, `Delete`, `StoredVector`, and `DeleteLayer` (`pkg/vector/vector.go`).
- PR #314 added a `layer` attribute to every vector row and applies the layer filter inside the backend query. PR #318 made the Pinecone ID per layer. PR #301 keyed DOMAIN.md vectors by layer through a reserved version.

| Backend | Row key today | Where |
|:--|:--|:--|
| pgvector | `vec_artifacts PRIMARY KEY (tenant_id, artifact_id, version)`, `layer` column | `pkg/vector/pgvector.go`, `applySchema` |
| sqlite-vec | `vec_index PRIMARY KEY (tenant_id, artifact_id, version)`, `layer` column | `pkg/vector/sqlitevec.go` |
| Pinecone | `url.PathEscape(tenant) + "/" + url.PathEscape(layer) + "/" + id + "@" + version`; a row with no layer keeps `id + "@" + version` | `pkg/vector/pinecone_ids.go`, `pineconeID` |
| Qdrant | `fnv64(tenant + "/" + id + "@" + version)` | `pkg/vector/qdrant.go`, `pointID` |
| Weaviate | `weaviateUUID(tenant + "/" + id + "@" + version)` | `pkg/vector/weaviate.go`, `objectID` |
| Memory | tenant, then `memKey(id, version)` | `pkg/vector/memory.go` |

DOMAIN.md vectors use the domain path as the artifact ID and the version `@domain:<layer>` (`DomainVectorVersion` in `pkg/registry/core/domain_search.go`). Every backend except Pinecone therefore keys two layers' artifact rows of one `(id, version)` to one row today.

### C7. DOMAIN.md, overlap, usage, audit, and events

- `domains`: `PRIMARY KEY (tenant_id, layer, path)`; `domain_embeddings_pending`: `PRIMARY KEY (tenant_id, layer, path)`. Both are already per layer.
- `semantic_overlap_records`: `PRIMARY KEY (tenant_id, owner_id, peer_id)`; `semantic_overlap_computations`: `PRIMARY KEY (tenant_id, artifact_id)`. Neither carries a layer.
- `usage_daily`: `PRIMARY KEY (tenant_id, day, layer, artifact_id, client_kind, harness)`. A load counts under the serving layer (`recordLoad(ctx, tenant, res.Layer, res.ID)`).
- The read event `artifact.loaded` records `version`, `content_hash`, and `layer` in its context. Every not-found answer emits one `visibility.denied` event with no field that distinguishes the cases.
- `artifact.published` and `artifact.deprecated` carry `{id, version, content_hash, layer, tenant}` and `{id, version, layer}`. The §7.6 stream filters them by the subscriber's view of the event's layer. §7.3.2 receivers are tenant-wide and apply no visibility. The §7.3.2 debounce key of both events is the artifact ID.

### C8. Object storage

Resource bodies and large manifest documents are keyed by the bare hexadecimal SHA-256 of their bytes (`persistResources` in `ingest.go`, `ManifestBodyKey` in `core.go`). The key carries no tenant, ID, or layer. `/objects/{hex}` re-checks visibility through `ResolveResourceOwner`, which accepts any visible row that holds the object.

### C9. Wire identifiers

- `GET|HEAD /v1/load_artifact?id=<id>&version=<pin>&session_id=<uuid>&as_admin=true`. The response carries `layer` already (§7.2 *Other response members*), outside the delivery record.
- `POST /v1/artifacts:batchLoad` with `{ids, session_id?, version_pins?}`. A batch entry carries no `layer` (§7.6.2 *Delivery record*).
- `GET /v1/sync/manifest` returns `{artifacts: [{id, type, version, layer, content_hash, deprecated}]}`.
- `search_artifacts` results and `load_domain` notable entries carry no layer (`ArtifactDescriptor` in `core.go`).
- MCP `load_artifact` takes `id`, `version`, `harness`, `session_id`, and `destination` (`cmd/podium-mcp/descriptions.go`). MCP resources use `podium://artifact/<id>` with the ID verbatim (`cmd/podium-mcp/resources.go`).
- References and pins (§4.7.6): `<id>`, `<id>@<semver>`, `<id>@0.0.0-auto.<N>`, `<id>@<semver>.x`, and `<id>@sha256:<64 hex>`, parsed by `version.ParsePin`. `version.StripPin` cuts at the first `@`, which `filesystem.ValidateCanonicalID` reserves: no ID segment contains `@`. No other character outside control characters and `/` is reserved in an ID, so `:`, `;`, `?`, and `#` can occur in an ID segment.
- OAuth scopes: `podium:<action>:<resource>[@<version>]` (§6.3.1, `pkg/layer/scope.go`).
- Layer IDs are free-form strings that may contain a space or a slash (comment on `webhookURL` in `pkg/registry/server/layers.go`). Whether a layer ID may hold a control character was not verified.
- The delivery record (`version.DeliveryRecord`, tag `podium/delivery-record/2`) frames ID, version, type, content hash, sensitivity, ingest time, the documents, and the resource hashes. It frames no layer.

### C10. Consumers

- **podium-mcp resolution index** (`cmd/podium-mcp/resolution_cache.go`, BoltDB at `<cache>/.resolutions/index.db`): `resolutionKey` writes `<scope>|<id>@latest` with `{resolved_version, fetched_at}` under a 30-second TTL, and `<scope>|<id>@<semver>` with `{content_hash}` as an immutable entry.
- **Revision marks** (`internal/revmark/revmark.go`): key `<registry>\x00<id>`, shared by every identity that uses the cache directory. `podium cache reset-revisions [<id>...]` deletes them.
- **Content cache**: `<cache>/<hex hash>/` with per-ID delivery files under `delivery/<hex sha256(id)>/` (`deliverySegment` in `cmd/podium-mcp/main.go`).
- **Attestation cache**: `<cache>/attestations/<hex digest>`.
- **The `podium` CLI** keeps no artifact cache of its own; `cmd/podium/cache.go` prunes and resets the podium-mcp cache.
- **`sync.lock`** (`pkg/sync/lockfile.go`, `LockVersion = 2`): each artifact entry records `id`, `version`, `type`, `content_hash`, `layer`, `materialized_path`, `file_hash`, `merge`, `package_digest`, and `attestations`. Toggles record `id` and `version`. `ReadLock` refuses a lock whose version exceeds `LockVersion`. Lock version 2 and that refusal are unreleased: the 0.7.0 `ReadLock` decodes the file with `yaml.Unmarshal` and checks no version.
- **Server-source sync** enumerates `/v1/sync/manifest`, then loads each ID with no version and no layer.
- **Materialized paths** come from the adapters and the ID. A view lists each ID once (§7.5), so two copies of one ID never reach one sync today.

### C11. Web UI

Hash routes in `web/ui/src/route.ts`: `#/artifact/<encodeURIComponent(id)>` and `#/artifact/<encodeURIComponent(id)>@<encodeURIComponent(version)>`, split at the last `@`.

### C12. Filesystem source and lint

`filesystem.Walk` (`pkg/registry/filesystem/walk.go`) applies a collision policy: `podium sync` uses `CollisionPolicyDrop`, which keeps the lower-precedence copy, drops the higher one with `ingest.collision`, and exits 1; `podium lint` uses `CollisionPolicyDefault`, which fails the walk; the workspace overlay uses `CollisionPolicyHighestWins`. A server started with `--layer-path` stores every layer as admin-defined, and §11's equivalence test pins the filesystem and server outcomes together.

### C13. Where the single key crosses layers today

| Channel | What a caller learns about a layer it cannot see |
|:--|:--|
| `ingest.collision` on an ID | Some layer holds a servable row of the ID. |
| `ingest.collision` on a version | Some layer holds a row at that version, in any state. |
| Registry-assigned `N` | The highest `N` any layer assigned to the ID. |
| Artifact-count quota, when set | Whether the ID exists anywhere. |
| `artifact.deprecated` on the caller's own stream | Whether any layer holds a non-deprecated version of the ID. |
| Takeover | An admin-defined layer holds the ID, through the disappearance of the caller's own rows. |
| `namesHiddenVersion` | Whether a hidden layer serves a package with a given `(id, package digest)`, once a caller can hold the same pair, which per-layer keys make possible. |
| Dependency ranking | That hidden artifacts reference a visible ID (§4.7.3 states the exemption). |

---

## Detailed design

### D1. Resolution rule

**Resolution order.** For a caller, the registry orders the layers that the caller can see, highest precedence first:

1. The user-defined layers the caller owns, in the caller's order (`ord`, then layer ID in byte order), highest first.
2. The admin-defined layers, in configuration order (`ord`, then layer ID), highest first.
3. Every other user-defined layer in the caller's view, in `ord` and then layer ID order, highest first. Only a bypass places such a layer in a view: public mode, a registry with no request-time identity verifier, and the §4.7.2 admin diagnostic override.

The order is total, because `(class rank, ord, layer ID)` is unique within a tenant. No tie exists.

**Resolving an ID.** For a bare ID, the serving layer is the first layer in the resolution order that holds a servable row of the ID. The choice depends on the ID alone. The version pin, the session, and the read scope do not move it to another layer. Version resolution (§4.7.6) then runs over the servable rows of the serving layer only:

- `latest` is the most recently ingested non-deprecated version of the serving layer, with the existing fallbacks.
- `<semver>`, `<semver>.x`, and `0.0.0-auto.<N>` select among the serving layer's versions.
- `sha256:<hash>` selects the serving layer's most recently ingested version with that content hash.
- A pin that no version of the serving layer meets is `registry.not_found`, even when another visible layer holds a matching version. [OQ-3](#oq-3-pins-that-the-serving-layer-cannot-meet) records the alternative.

A read scope (§6.3.1) narrows the rows before resolution, as today. A `podium:load:<id>@<pin>` scope that the serving layer's resolved version does not meet makes the load `registry.not_found`, as today.

**Layer-qualified reads.** A read that names a layer resolves the version over the servable rows of that layer alone. It is `registry.not_found` when the layer does not exist, is not visible to the caller, is soft-deleted, or holds no servable row of the ID that meets the pin. These cases give one answer ([D10](#d10-existence-oracle-analysis)).

**Example.** With the layers above:

| Caller | Request | Serving layer | Served version | `overrides` |
|:--|:--|:--|:--|:--|
| `alice` | `finance/ap/pay-invoice` | `alice-personal` | `1.3.0` | `["team-finance", "org-defaults"]` |
| `alice` | `finance/ap/pay-invoice@1.2.0` | `alice-personal` | none: `registry.not_found` | |
| `alice` | `finance/ap/pay-invoice@layer:team-finance@1.2.0` | `team-finance` | `1.2.0` | |
| `bob` | `finance/ap/pay-invoice` | `team-finance` | `1.2.0` | `["org-defaults"]` |
| `bob` | `finance/ap/pay-invoice@layer:alice-personal` | none: `registry.not_found` | | |
| `carol` | `finance/ap/pay-invoice` | `org-defaults` | `1.0.0` | `[]` (member omitted) |
| `carol` | `finance/ap/pay-invoice@layer:team-finance` | none: `registry.not_found` | | |
| `dave` | `finance/ap/pay-invoice` | none: `registry.not_found` | | |

`bob` gets the same answer for `@layer:alice-personal` as for `@layer:no-such-layer`.

**Interaction with visibility, groups, and tenants.** The visible set is the one `layer.EffectiveLayersWith` computes today, with `groups:` expanded through the routed tenant's directory (`Registry.groupsFor`). Resolution reads the layers and rows of the tenant that the request routes to (§6.3.1), so a layer qualifier never names a layer of another tenant, and such a qualifier reads as a layer that does not exist. A change of group membership changes the visible set on the next request and can change the serving layer.

**Admin diagnostic override.** `as_admin=true` reads every layer. The admin owns no other user's layer, so those layers fall in group 3 and rank below every admin-defined layer. The admin reaches a personal copy with a layer qualifier. Replacing `adminPrecedence` this way keeps the PR #302 outcome for the override.

**Bypass registries.** On a registry in public mode or with no request-time identity verifier, no caller owns a layer, so every user-defined layer falls in group 3. Every caller then sees the admin copy of an ID that an admin-defined layer holds, which is the outcome §4.6 states today for such registries after a takeover. [OQ-2](#oq-2-user-defined-layers-on-a-bypass-registry) records the alternative.

**Two admin-defined layers.** The rule applies to admin-defined layers as well: `team-finance` overrides `org-defaults` for every caller who sees both. This replaces the rejection of 0064 D-2 for every pair of registry-side layers. [OQ-1](#oq-1-same-id-copies-in-two-admin-defined-layers) records the alternative.

**Choke point.** One function, `resolvedManifests(ctx, id, qualifier)`, replaces `adminPrecedence` and is the only producer of servable rows for every read path: `load_artifact` at every pin, `artifacts:batchLoad`, `search_artifacts`, `load_domain` and its counts, `EffectiveView` and `/v1/sync/manifest`, `DependentsOf`, the usage and overlap reports, the visible-scope quota read, and `ResolveResourceOwner`. It returns the rows of each ID's serving layer, and, for a qualified read, the rows of the named layer. `ResolveResourceOwner` and `LoadAttestation` also accept rows of overridden layers, because the caller can load those copies by qualifier and reading their objects discloses nothing new.

### D2. Storage keys

Every key that addresses one version or one artifact gains the layer, placed after the tenant. A layer is stored by its ID, the value of `layer_configs.id`. Rows that an earlier release stored with an empty layer keep `''` as their layer.

| Store | Key today | Proposed key |
|:--|:--|:--|
| `manifests` (SQLite; Postgres per org schema) | `(tenant_id, artifact_id, version)` | `PRIMARY KEY (tenant_id, layer, artifact_id, version)`, plus `idx_manifests_tenant_artifact (tenant_id, artifact_id)` for reads by ID |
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
| pgvector `vec_artifacts` | `(tenant_id, artifact_id, version)` | `PRIMARY KEY (tenant_id, layer, artifact_id, version)` |
| sqlite-vec `vec_index` | `(tenant_id, artifact_id, version)` | `PRIMARY KEY (tenant_id, layer, artifact_id, version)` |
| Memory vectors | tenant, then `"<id>@<version>"` | tenant, then struct key `{layer, id, version}` |
| Pinecone ID | `<esc(tenant)>/<esc(layer)>/<id>@<version>` | Unchanged |
| Qdrant point ID | `fnv64("<tenant>/<id>@<version>")` | `fnv64("<esc(tenant)>/<esc(layer)>/<id>@<version>")`, the Pinecone string |
| Weaviate object ID | `weaviateUUID("<tenant>/<id>@<version>")` | `weaviateUUID("<esc(tenant)>/<esc(layer)>/<id>@<version>")` |
| Registry session pins | `sessionKey{session, id}` → version | `sessionKey{session, id}` → `{layer, version}` |

`esc` is `url.PathEscape`, as `pineconeLayerPrefix` applies it, so a `/` in a tenant or layer ID cannot shift the boundary between parts. DOMAIN.md vectors keep the artifact ID `<path>` and the version `@domain:<layer>`, and their backend IDs follow the same rule with the layer of the row.

Store methods that address one version take the layer: `GetManifest(ctx, tenantID, layerID, artifactID, version)`, and likewise `RehashManifest`, `SetPackageDigest`, `MarkVectorPendingDone`, `MarkVectorPendingRetry`, and `MarkVectorPendingHeld`. `VectorPendingKey` gains `Layer`. A new `ListLayerManifests(ctx, tenantID, layerID, includeDeleted bool)` gives ingest the rows of its own layer, and a new `ListManifestsByID(ctx, tenantID, artifactID, layerIDs []string)` gives `load_artifact` the rows of one ID in the caller's visible layers through `idx_manifests_tenant_artifact`.

**Version immutability** becomes per copy: an `(layer, artifact_id, version)` triple, once ingested, is bit-for-bit immutable while a stored row holds it. Two layers may hold one `(artifact_id, version)` with different bytes. **Content-hash uniqueness** stays per copy, as §4.7.6 already states for registry-assigned versions.

### D3. Client-visible identifiers

**Reference grammar.** Every surface that carries a reference as one string uses this grammar:

```
reference = artifact-id [ "@layer:" layer-ref ] [ "@" pin ]
layer-ref = 1*( ALPHA / DIGIT / "-" / "." / "_" / "~" / pct-encoded )
pin       = semver / semver-range / auto-version / "sha256:" 64HEXDIG
```

`layer-ref` is the layer ID with every byte outside the RFC 3986 unreserved set written as `%` and two uppercase hexadecimal digits. The grammar is unambiguous because no ID segment contains `@`, no `layer-ref` contains `@`, and no pin begins with `layer:`. `version.StripPin` keeps returning the ID, because it cuts at the first `@`. A parser that reads everything after the first `@` as a pin, such as a 0.7.0 consumer, refuses a qualified reference as an invalid pin and so fails closed.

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
| HTTP batch | `{ids, session_id?, version_pins?: {<id>: <pin>}}` | Adds `layer_pins?: {<id>: <layer-id>}`. An ID appears once in `ids`, so one batch loads one copy of an ID. |
| HTTP sync manifest | `{id, type, version, layer, content_hash, deprecated}` | Adds `overrides` (see [D6](#d6-naming-the-serving-layer)). One entry per ID: the serving copy. |
| MCP `load_artifact` | `id`, `version`, `harness`, `session_id`, `destination` | Adds `layer` (string): "Layer ID to load from. Default: the highest-precedence layer you can see that holds the ID." |
| MCP resources | `podium://artifact/<id>` | Unchanged for the serving copy. `resources/read` also accepts `podium://artifact/<id>@layer:<layer-ref>`. `resources/list` lists only serving copies. |
| CLI | `podium artifact show <id> [--version <pin>]` | Adds `--layer <layer-id>`. |
| `podium sync override` | `--add <id>`, `--remove <id>` | `--add` accepts `<id>@layer:<layer-ref>`. `--remove` takes a bare ID, because a target holds one copy of an ID. |
| `sync.yaml` scope | `include`, `exclude` globs over IDs | An `include` entry may end in `@layer:<layer-ref>`. It then selects the named layer's copy of each matching ID that the caller can see, in place of the serving copy. An `exclude` entry with a qualifier is `config.invalid`. Two qualified includes that select two layers for one ID make the run exit 2 and name the ID. |
| SDKs | `load_artifact(artifact_id, *, version, session_id)` (Python), `loadArtifact(id, version?, opts)` (TypeScript); batch `version_pins` / `versionPins` | Python adds `layer=""` and `layer_pins=`; TypeScript adds `opts.layer` and `opts.layerPins`. |
| Web UI | `#/artifact/<enc(id)>[@<enc(version)>]` | `#/artifact/<enc(id)>[@layer:<enc(layer)>][@<enc(version)>]`, with `enc` = `encodeURIComponent`, which escapes `@` and `:` |
| OAuth scopes | `podium:<action>:<resource>[@<version>]` | Unchanged. A scope that carries `@layer:` reads as an invalid version pin, so it grants nothing and still narrows. [OQ-5](#oq-5-layer-qualifiers-in-oauth-scopes). |
| Authored references | `delegates_to:`, `mcpServers:` with optional pins | Unchanged. A qualified authored reference is refused by lint. [OQ-4](#oq-4-layer-qualifiers-in-authored-references). |

**Request binding.** The §4.7.11 consumer binding gains one condition: when the request names a layer, the served layer equals it, and otherwise the record is refused with `materialize.request_mismatch` and `details.constraint: "layer"`. A batch entry is matched to its request by `id` as today, and its `layer_pins` value is its requested layer.

### D4. Pins, sessions, and lock files

- **Pins.** A pin applies within one layer ([D1](#d1-resolution-rule)). A bare pin follows the caller's serving layer, so a pinned consumer can see `registry.not_found` when the serving layer changes. A consumer that must not move between layers qualifies the reference. A qualified pin never moves.
- **Sessions.** The registry records `{layer, version}` for `(session_id, id)` on the first `latest` resolution. A later `latest` load of the ID in the session serves that pair while the layer is visible to the caller and the row is servable. Otherwise the registry resolves again, records the new pair, and serves it. The podium-mcp session references follow the same key ([D9](#d9-mid-session-changes-and-revision-marks)).
- **Lock file.** Artifact entries keep their members, `layer` included. `toggles.add` entries gain an optional `layer`, written when `--add` named one. `scope.include` records qualified patterns verbatim. Lock version 2 is unreleased, so when this design lands in 0.8.0 the new member joins version 2 and no further version is needed. A 0.7.0 binary checks no lock version and ignores the unknown member, so it reads such a toggle as a bare ID ([OQ-13](#oq-13-qualified-includes-and-mixed-versions)). If version 2 ships before this design, the member needs lock version 3, which the version-2 refusal in `ReadLock` then rejects in older binaries. Example:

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

- **Server-source sync.** Sync loads each entry of `/v1/sync/manifest` with the entry's `layer` as the request's layer, so the record it writes is the copy the manifest named, and the binding of [D3](#d3-client-visible-identifiers) checks it. When an entry's layer differs from the layer the previous lock recorded for that ID, sync prints `finance/ap/pay-invoice: served from alice-personal (was team-finance)` on standard error and continues. `--dry-run --json` entries carry `overrides`.
- **CI reproducibility (§14.11).** The lock records `(artifact_id, layer, version, content_hash)`. A pipeline that needs one copy qualifies its includes.

### D5. Dependency references

Authored references stay bare IDs with optional pins, because a layer ID is deployment configuration and differs between a filesystem source and a server. An edge records the bare target ID, the source ID, and the layer that recorded it.

- **Resolution.** A consumer resolves a reference target as it resolves any bare ID: through its own resolution order. `alice` following `delegates_to: finance/ap/pay-invoice` gets `alice-personal`'s copy, and `bob` gets `team-finance`'s.
- **`DependentsOf`.** The registry returns an edge `(L, X) → Y` when `L` is the caller's serving layer for `X` and the caller can resolve `Y`. An edge from an overridden copy of `X` is not returned, because the caller is not served that copy. `/v1/dependents` takes no layer.
- **Ranking.** The in-degree signal counts only edges whose recording layer is the caller's serving layer for their source ([OQ-8](#oq-8-the-dependency-ranking-signal)).
- **Ingest.** `mcpServers:` edges keep resolving through the `server_identifier` index of the ingest set, which holds only the ingesting layer's artifacts. The lint catalog stays the snapshot being linted ([C2](#c2-ingest)).

### D6. Naming the serving layer

| Surface | Member | Value |
|:--|:--|:--|
| `load_artifact` response | `layer` (exists) | The serving layer. It becomes a field of the delivery record. |
| `load_artifact` response | `overrides` (new) | Array of the overridden layers' IDs in resolution order, highest first, omitted when empty. Outside the delivery record; the registry asserts it. |
| Batch `ok` entry | `layer` (new), `overrides` (new) | As above; `layer` is a delivery-record string. |
| HEAD `load_artifact` | `X-Podium-Layer` (new) | The serving layer, beside `X-Podium-Content-Hash` and `X-Podium-Version`. |
| `search_artifacts` result, `podium search --json` | `layer` (new) | The serving layer of the result. |
| `load_domain` notable entry, `podium domain show --json` | `layer` (new) | The serving layer. |
| `/v1/sync/manifest`, `podium sync --dry-run --json` | `layer` (exists), `overrides` (new) | As above. |
| `podium artifact show` | Standard error line | `layer: alice-personal (overrides team-finance, org-defaults)` |
| MCP `load_artifact` result | `layer`, `overrides` | Passed through, so the model reads the override. |
| Web UI artifact viewer | Header line and a layer picker | "Served from `alice-personal`. Overrides `team-finance`, `org-defaults`." Each overridden layer links to `#/artifact/<id>@layer:<layer>`. Search rows and domain rows show the serving layer. |

**Delivery record.** The record gains the layer and a new tag, `podium/delivery-record/3`. The serialization frames the tag, then the ID, the layer, the version, and the rest as version 2 frames them. A row with an empty layer frames a zero-length value. §7.2 *Record fields* maps the field to the existing `layer` member. Every consumer that runs the delivery check verifies the new tag in the same release: podium-mcp, `podium sync` and its override and §7.8 render paths, `podium verify` (`pkg/sync/verify.go`), and both SDKs (`sdks/podium-py/podium/_delivery.py`, `sdks/podium-ts/src/delivery.ts`).

### D7. Paths

- **Object storage.** Unchanged. Keys are content-addressed and shared by every copy, layer, and tenant that holds the bytes.
- **podium-mcp content cache.** Bucket `<cache>/<hex hash>/` is unchanged. The per-copy delivery directory becomes `delivery/<hex(sha256(layer-ref + "\x00" + id))>/`, with `layer-ref` as [D3](#d3-client-visible-identifiers) defines it, because two copies can share a content hash and differ in their delivery record (layer, ingest time).
- **podium-mcp resolution index.**

| Key | Value | Lifetime |
|:--|:--|:--|
| `<scope>\|<id>@latest` | `{resolved_version, layer, fetched_at}` | 30-second TTL |
| `<scope>\|<id>@<pin>` | `{layer, content_hash, fetched_at}` | 30-second TTL, because the serving layer of a bare pin can change |
| `<scope>\|<id>@layer:<layer-ref>@latest` | `{resolved_version, fetched_at}` | 30-second TTL |
| `<scope>\|<id>@layer:<layer-ref>@<semver>` | `{content_hash}` | Immutable, as the bare form is today |

- **Revision marks.** Key `<registry>\x00<layer-ref>\x00<id>`. `artifactIDOf` keeps cutting at the last NUL. `podium cache reset-revisions <id>` deletes the marks of every layer of that ID.
- **Attestation cache.** Unchanged; it is keyed by digest.
- **Materialized paths.** A sync target and an MCP destination receive at most one copy of an ID per run, so per-layer keys add no path collision. The §6.6 output ownership rule keeps applying between IDs. When the serving layer of an ID changes between runs, the new copy replaces the old one at the same paths under the existing stale-file rules.

### D8. Ingest under per-layer keys

- The cycle reads its own layer's rows through `ListLayerManifests`, soft-deleted rows included. It reads no row of another layer at any step.
- No cross-layer collision exists, so `crossLayerRows`, `otherLayerHold`, `collisionExempt`, `layerClasses`, `TakeArtifact`, `recordTakeover`, `heldByOtherLayer`, `racedByUserRow`, and the cross-layer arm of `commitConflict` are removed.
- `classifyExistingManifest` compares content hashes only, because the key already fixes the layer.
- Registry-assigned versions derive `N` from the ingesting layer's rows alone. Two layers can each hold `finance/ap/close-checklist@0.0.0-auto.3` with different bytes.
- The deprecation flip reads the ingesting layer's earlier rows of the ID.
- The artifact-count quota, if a later change wires it, counts distinct `(layer, artifact_id)` pairs.
- Removed-artifact tombstones, restores, and the §8.4 purge already act per layer, and keep doing so on the new keys.
- The `ingest.immutable_violation` conflict names only the ingesting layer's row, as PR #308 already arranged.

### D9. Mid-session changes and revision marks

| Event | Effect on the next read |
|:--|:--|
| The owner registers a personal layer that holds the ID | Bare loads resolve to the personal copy. A session that already pinned `{team-finance, 1.2.0}` keeps it for the session. |
| The serving layer is unregistered | Its rows are soft-deleted, so the next load resolves to the next layer. A session pin on that layer is dropped and replaced. |
| The caller leaves a group | The layer leaves the view on the next request, with the same effect. A qualified load of it becomes `registry.not_found`. |
| The serving layer removes the ID | The removed-artifact rule tombstones the copy, and resolution falls to the next layer. |
| A layer is restored | Its rows are servable again and take their place in the resolution order. |

**Revision marks.** Keying marks by layer stops a legitimate return to a lower layer from being refused as stale. With one mark per ID, `alice` would record `alice-personal`'s ingest time and then refuse `team-finance`'s older copy after removing her personal layer, until she ran `podium cache reset-revisions`. With one mark per layer, a party on the network path can serve a validly signed record of another layer's copy whose layer has no mark in the cache, which a mark per ID would have refused when that record is older. The delivery record names the layer, so podium-mcp logs a line when the serving layer of a `latest` answer differs from the layer of the previous `latest` answer for that ID. [OQ-14](#oq-14-revision-marks-across-layers) records the trade-off.

### D10. Existence-oracle analysis

The claim is that a caller learns nothing about IDs, versions, or content in a layer it cannot see. Each channel below is either closed by this design or listed as a pre-existing quantity channel.

| Channel | After this design |
|:--|:--|
| Ingest rejections | No rule reads another layer's rows. `ingest.collision` no longer exists. An ingest outcome is a function of the layer's snapshot, its own rows, and tenant-wide quotas. |
| Ingest conflicts | `ingest.immutable_violation` describes a row of the ingesting layer only. |
| Registry-assigned versions | `N` derives from the ingesting layer's rows. |
| Deprecation events | The flip is decided per copy, so `artifact.deprecated` on the owner's stream reflects only the owner's rows. |
| Takeover | Removed. No row of a caller's layer disappears because of another layer. |
| `load_artifact` errors | A missing ID, a hidden ID, an ID in a hidden layer, a qualifier naming a hidden or missing or soft-deleted layer, and a pin the layer cannot meet all answer `registry.not_found` with the existing message, one `visibility.denied` event, and no usage count. |
| `load_artifact` timing that the caller controls | `ListManifestsByID` reads only rows whose layer is in the caller's visible list through `idx_manifests_tenant_artifact`, so the query reads no hidden row. Today the read lists every manifest of the tenant. Index depth and cache effects inside the database are not modeled. |
| Counts | `total_matched`, `load_domain` counts, the visible-scope quota figure, the usage report, and the overlap report count the caller's resolved view only. `overrides` lists visible layers only. |
| Search | The vector query keeps the PR #314 layer filter, and a match is accepted only when its `(layer, artifact_id)` is the caller's serving copy, so a hidden copy neither appears nor takes a slot. BM25 ranks the resolved view. |
| Dependency ranking | Counts only edges whose source the caller is served from the recording layer ([OQ-8](#oq-8-the-dependency-ranking-signal)). |
| `GET /v1/layers?deleted=true` and restore | Unchanged listing rules. A restore cannot fail on another layer's rows, because none can conflict with it. |
| §7.6 change events | Filtered by the subscriber's view of the event's layer, as today. Events carry `layer`. |
| §7.3.2 receivers | Tenant-wide and admin-owned, as today. The debounce key of `artifact.published` and `artifact.deprecated` becomes the pair of layer and artifact ID, so two layers' events are not merged. |
| `/v1/attestations/{digest}` | `namesHiddenVersion` treats a subject `(id, package digest)` as hidden only when a servable row of a hidden layer matches it and no row the caller sees matches it. Without that change, `bob` could copy a signed public package and its bundle into `bob-personal` and learn from a 404 whether a hidden layer serves the same package. |
| `/objects/{hex}` | Any visible row, overridden copies included, authorizes the read. The caller can load those copies, so the read discloses nothing new. |
| Audit | `visibility.denied` stays indistinguishable across not-found cases. A qualified request adds `requested_layer` to the `artifact.loaded` context, which only operators read. |

Pre-existing channels that this design leaves unchanged:

- The storage quota check at ingest compares a tenant-wide total, so its outcome moves with content in hidden layers. PR #305 scoped the quota read; the check itself still reads the total. It reveals an amount and names no ID.
- The filesystem object store returns early when a key exists (`Filesystem.Put` in `pkg/objectstore/filesystem.go`), so an upload of bytes that any tenant already stored takes less time. Guessing an object requires its exact bytes.
- A layer registration whose ID equals a hidden layer's ID. The answer of the register endpoint in that case was not verified for this design.

### D11. Migration

The release changes primary keys. The §13.4 additive rule creates tables and columns but changes no key, and the 0.7.0 binary writes manifests with `ON CONFLICT (tenant_id, artifact_id, version)` (SQLite and Postgres manifest puts), which fails against the new key. Every registry process on 0.7.0 is therefore stopped before the first process on the new release starts, as for the §13.4 value rewrites.

**Up.** At the first start whose listener binds, before it ingests or serves, the registry runs the key migration in each tenant and records completion in `data_migrations` under `layer-keys-1`.

| Store | Step |
|:--|:--|
| SQLite metadata | In one transaction per table: create `<table>_new` with the new key, `INSERT INTO <table>_new SELECT ...`, drop the old table, rename, recreate the indexes. Tables: `manifests`, `vector_pending`, `artifact_attestations`, `semantic_overlap_records`, `semantic_overlap_computations`. |
| Postgres metadata | Per org schema: drop the primary key constraint and add the new one on `manifests` and `artifact_attestations`; the same on `public.vector_pending`. The constraint name is read from `pg_constraint`; the default `<table>_pkey` was not verified for every existing schema. |
| `artifact_attestations.layer_id` | Backfilled from the manifest row with the same `(tenant_id, artifact_id, version)`, which is unique before the migration. A link with no manifest row gets `''`. |
| Overlap tables | Emptied and rebuilt with the new columns. The §7.3.1 startup pass recomputes them; they hold derived data only. |
| `dependencies` | Index `idx_deps_from` created. No row changes. |
| pgvector, sqlite-vec | Key rebuilt as for the metadata tables. Rows with an empty layer keep it. |
| Qdrant, Weaviate | A re-key pass queues each stored manifest row and DOMAIN.md record into the vector outbox with its recomposed text. The drain writes the point under the new ID, then deletes the point under the old ID, which it computes from `(tenant, id, version)`. Completion is recorded under `vector-layer-keys-1`. The pass also clears the PR #314 layerless mark on those backends, because every old-ID point is deleted. |
| Pinecone | No change. |
| Memory stores | No persisted state. |

The upgrade from 0.7.0 also runs the PR #314 layer backfill on collocated backends. Both rewrites run in one start.

**podium-mcp.** Old resolution-index keys become misses and age out. Old revision marks, keyed `<registry>\x00<id>`, are deleted at the first open of the index, and the count is logged. The first `latest` answer per copy after the upgrade is then accepted, which is the documented behavior for a cache with no mark.

**sync.lock.** A lock that 0.7.0 wrote, with no version or version 1, is read as before and written as version 2 on the next run.

**What becomes of the PR #302 records.** PR #302 is unreleased. A deployment that ran a `main` build between PR #302 and this change can hold:

- `artifact.taken` audit events in its sinks. They stay as historical records. The event type leaves the documented set, and an allow-list that names it can drop it.
- User-defined rows that a takeover deleted. They are gone. The user-defined layer's source still holds the package, so that layer's next ingest under this release stores it again as its own copy.
- No other residue. A takeover leaves no marker row or table.

**Down.** The release ships `podium-server layer-keys downgrade [--dry-run]`, also reachable as `podium admin layer-keys downgrade`, which runs with no registry process serving the store:

1. In each tenant, find every `(artifact_id, version)` that more than one layer holds, soft-deleted rows included.
2. Keep one row per group: the row of the highest-precedence admin-defined layer, or, when only user-defined layers hold the pair, the earliest-ingested row, with ties broken by layer ID. Delete the other rows with their outbox entries, attestation links, overlap entries, and vectors. Delete the edges of a layer for an ID that keeps no row in that layer.
3. Restore the 0.7.0 keys on every table above and delete the points under the new Qdrant and Weaviate IDs. The operator then runs `podium admin reembed` under 0.7.0 on those backends.
4. Delete the `layer-keys-1` and `vector-layer-keys-1` completion records, so a later upgrade migrates again.
5. Print one line per deleted row with its tenant, layer, ID, and version.

After the downgrade, 0.7.0 applies its first-come collision rule: the next ingest of a layer whose row was deleted rejects that artifact with `ingest.collision`. `--dry-run` prints the groups and the rows it would delete and writes nothing. [OQ-7](#oq-7-rollback) records the alternative of a backup restore.

### D12. Removals

| Removed | Where |
|:--|:--|
| The `ingest.collision` code at ingest and in filesystem sources | `pkg/layer/collision.go` (`CollisionCode`, `Collision`), `collisionRejection` in `ingest.go`, `CollisionPolicyDrop` and `CollisionPolicyError` in `walk.go`, the tests that carry `// Matrix:` annotations for the code (`walk_test.go`, `sync_collision_test.go`, `test/integration/sync_equivalence_test.go`, among others) |
| The PR #302 takeover | `pkg/store/layer_takeover.go` and its tests, `Store.TakeArtifact`, `TakenRow`, `LayerClaim` (used only by `TakeArtifact`), `storetest/layer_takeover*.go`, `layer_class.go`, `recordTakeover`, `Request.VectorDelete`, `adminPrecedence` |
| The `artifact.taken` audit event | `audit.EventArtifactTaken`, §8.1 row, `docs/reference/audit-events.md` |
| The PR #308 stopgaps | `otherLayerHold`, `heldByOtherLayer`, `racedByUserRow`, the cross-layer branch of `commitConflict`, `ConflictReport.Concurrent`, the reingest member `concurrent`, the `podium layer reingest` line for it, and the §7.3.1 paragraph *A version another layer holds* |
| Cross-layer reads in ingest | `layerClasses`, `crossLayerRows`, the tenant-wide branches of `tenantHasArtifact` and `tenantHasNonDeprecatedVersion` |
| The `Manifests do not inherit` paragraph on two-layer IDs | §4.6; rows from several layers are now the normal case |
| `podium lint` failure on a cross-layer duplicate | Replaced by the warning of [OQ-9](#oq-9-shadowed-copies-in-filesystem-sources-and-lint) |

PR #308 changes that stay: an `ingest.immutable_violation` conflict carries `old_hash` and `removed` for the ingesting layer's own rows, and the duplicate-content check for registry-assigned versions reads only the ingesting layer.

### D13. Spec sections that change

| Section | Intended change |
|:--|:--|
| §2.2, §9.1 (`LayerComposer`, `RegistryStore`, `RegistrySearchProvider`) | The composer resolves each ID to the highest-precedence visible copy. Store and search rows are keyed by `(tenant, layer, artifact, version)`. |
| §4.2 | References may carry `@layer:<layer-ref>` before the pin on the surfaces [D3](#d3-client-visible-identifiers) lists. Authored references may not. |
| §4.6 *The layer list* | States the resolution order, including the rank of owned user-defined layers and the group-3 rank of every other user-defined layer in a bypass view. |
| §4.6 *Collisions* | Replaced by *Same-ID copies*: several registry-side layers may hold one ID, each caller is served the copy of its serving layer, and no ingest reads another layer's rows. The takeover, rejection, read-time precedence, and disclosure paragraphs are removed. |
| §4.6 *Manifests do not inherit* | Drops the paragraph on IDs that two layers held under 0.5.x. |
| §4.7 *Version immutability invariant* | Immutability and content-hash uniqueness apply per `(layer, artifact_id, version)`. The takeover exception is removed. |
| §4.7 *Embedding generation* | Vector rows are keyed by layer, and a search accepts only the caller's serving copies. |
| §4.7.2 | The admin diagnostic override ranks non-owned user-defined layers below admin-defined layers and accepts a layer qualifier. |
| §4.7.3 | Edges are identified with their recording layer. `DependentsOf` and the ranking signal count edges of the caller's serving copies only. |
| §4.7.6 | Version resolution runs within the serving layer. `latest`, ranges, exact pins, and `sha256:` pins never cross layers. Session consistency records the layer. |
| §4.7.8 | Counts that depend on artifact identity count `(layer, artifact)` pairs. |
| §4.7.10 | The delivery record frames the layer under `podium/delivery-record/3`. |
| §4.7.11 | The request binding checks a requested layer. Links are keyed by layer. The rule for serving a bundle compares subjects against the caller's visible rows by `(id, package digest)`. A consumer policy rule still selects by requested ID, and a personal copy under a `require` rule is refused, with no fallback to another copy. |
| §5 | `load_artifact` takes `layer`; results name `layer` and `overrides`. |
| §6.5 | Resolution-index keys, delivery directories, and revision marks carry the layer. |
| §6.10 | No ingest code is added. `materialize.request_mismatch` gains the constraint `layer`. |
| §7.2 | `layer` moves into *Record fields*. `overrides` and `X-Podium-Layer` are added. `id` holding `@` is `registry.invalid_argument`. |
| §7.3.1 | The cross-layer rows of the ingest table, *A version another layer holds*, the registry-assigned version rule's cross-layer `N`, and the `concurrent` member are removed. |
| §7.3.2 | The debounce key of artifact events is the layer and the artifact ID. `artifact.deprecated` is decided per copy. |
| §7.5.1, §7.5.2, §7.5.3, §7.5.5, §7.5.6 | Qualified includes and `--add`; `toggles.add[].layer` in the lock; sync loads each manifest entry from its layer and reports a layer change. |
| §7.6.1, §7.6.2 | `--layer`, `layer`, and `overrides` in the CLI JSON; `layer_pins` in the batch request; batch entries carry `layer`. |
| §8.1 | `artifact.taken` removed; `artifact.loaded` may carry `requested_layer`. |
| §11 | The equivalence test covers a same-ID copy in two layers. The versioning tests cover per-layer pins, qualifiers, and session pins. |
| §13.4 | A release that changes a primary key rebuilds the table at the first start before it serves, records completion, and requires every process on the previous version to stop first. The downgrade command is stated here. |
| §13.11.3 | A filesystem-source sync keeps the highest-precedence copy and reports each overridden copy on standard error with exit 0. |
| §13.12 | No new setting. |

### D14. Testing strategy

Each PR adds tests that fail on the base and pass with the change, carries `// Spec:` citations, and is measured with the cross-package profile and the `GOCOVERDIR` end-to-end profile.

- **Store conformance** (`pkg/store/storetest`): two layers store one `(id, version)` with different bytes; each `Get`, rehash, digest fill, outbox mark, link write, purge, tombstone, and restore touches only its own layer's row; the migration from a 0.7.0 schema preserves every row and backfills `layer_id`; the downgrade keeps the documented row and restores the 0.7.0 keys, checked by running the 0.7.0 put statements against the result. Each conformance case uses one combined assertion, because conformance assertion branches count against `codecov/patch`.
- **Vector backends** (`pkg/vector/vectortest`): one `(id, version)` in two layers gives two rows on every backend; `Delete` and `DeleteLayer` touch one layer; the Qdrant and Weaviate re-key deletes the old ID. Live backend tests run in the release-only lane.
- **Resolution** (`pkg/registry/core`): the example table of [D1](#d1-resolution-rule) as a table test, including bypass registries, the admin override, groups resolved through the routed tenant's SCIM directory, and a session whose layer is unregistered mid-session.
- **Oracle tests** (integration, `test/integration`): for every channel of [D10](#d10-existence-oracle-analysis), a pair of runs that differ only in whether a hidden layer holds the ID, version, or package, and an assertion that the caller-visible output is byte-identical: ingest results, reingest responses, `load_artifact` errors and audit events, search results and `total_matched`, `load_domain`, the quota read, the usage report, the §7.6 stream, and `/v1/attestations/{digest}`.
- **End-to-end** (`test/e2e`): a registry binary with `alice-personal` overriding `team-finance`; `podium sync` reports the layer change, records `toggles.add[].layer`, and honors a qualified include; `podium artifact show --layer`; podium-mcp `load_artifact` with and without `layer`, and the revision mark staying correct when the personal layer is removed. Checked on Linux, because parts of `test/e2e` skip on macOS.
- **Equivalence** (§11): filesystem and server sources with one ID in two layers materialize identical output.
- **SDKs**: pytest and the Node test runner for `layer`, `layer_pins`, delivery record version 3, and the `layer` binding constraint.
- **Web UI**: route parse and format tests in `route.test.tsx`, and a rendering test for the viewer's layer line. The committed bundle is rebuilt.

---

## Open questions

### OQ-1. Same-ID copies in two admin-defined layers

The decision reads as a rule for every registry-side layer. The alternative keeps 0064 D-2 for two admin-defined layers and applies option B to user-defined layers only. That alternative keeps an ingest oracle between admin layers whose authors cannot see each other's layers, and keeps `ingest.collision`.

**Recommendation:** apply option B to every pair, with the highest-precedence copy serving, as [D1](#d1-resolution-rule) states.

### OQ-2. User-defined layers on a bypass registry

On a registry with no identity verifier or in public mode, every caller sees every user-defined layer and no caller owns one. Ranking them above admin layers would let any registrant replace an admin copy for every caller.

**Recommendation:** rank them below every admin-defined layer (group 3), which matches what §4.6 states for such registries today. A single user on a standalone registry uses the workspace overlay for a local override.

### OQ-3. Pins that the serving layer cannot meet

A bare `@1.2.0` that `alice-personal` cannot meet could fall through to `team-finance`, which holds `1.2.0`. Falling through makes a pin's layer depend on which versions each layer holds, which is the silent switch the decision rules out.

**Recommendation:** no fall-through. The load is `registry.not_found`, and the consumer qualifies the reference.

### OQ-4. Layer qualifiers in authored references

`delegates_to: finance/ap/pay-invoice@layer:team-finance` would bind authored content to one deployment's layer IDs, which a filesystem source and a server name differently.

**Recommendation:** refuse a qualified authored reference with a lint error. References stay portable and resolve per consumer.

### OQ-5. Layer qualifiers in OAuth scopes

Scopes narrow by ID path, and layer visibility already gates layers.

**Recommendation:** no layer form in scopes. A scope that carries `@layer:` keeps reading as an invalid version pin, which grants nothing and narrows.

### OQ-6. The `overrides` member

The decision asks that an override never be silent. `layer` alone names the serving copy but not what it replaces.

**Recommendation:** add `overrides`, listing visible layers only, outside the delivery record.

### OQ-7. Rollback

The alternative to the downgrade command is a restore of the pre-upgrade backup (§13.3), which loses every ingest since the upgrade.

**Recommendation:** ship the downgrade command with `--dry-run`, and name the backup restore as the fallback in the upgrade notes.

### OQ-8. The dependency ranking signal

§4.7.3 exempts the ranking signal from visibility, so it counts edges from hidden layers. Per-layer copies make it easy for `bob` to raise the rank of an ID in `alice`'s search with personal artifacts that reference it.

**Recommendation:** count only edges whose recording layer is the caller's serving layer for their source.

### OQ-9. Shadowed copies in filesystem sources and lint

A filesystem-source sync and a server with `--layer-path` must agree. With option B both serve the highest-precedence copy.

**Recommendation:** `podium sync` keeps the highest-precedence copy, names each overridden copy on standard error, and exits 0. `podium lint` reports a new warning, `lint.shadowed_artifact`, naming the ID and both layers; the author holds every layer of a filesystem registry, so naming them discloses nothing.

### OQ-10. Release

PR #302, PR #308, PR #314, and PR #318 are unreleased.

**Recommendation:** land this design in 0.8.0, so the takeover, `artifact.taken`, and the `concurrent` member never ship, and the Qdrant and Weaviate re-key and the PR #314 repair run in one upgrade from 0.7.0. The 0.8.0 changelog then folds PR #302 and PR #308 into this entry.

### OQ-11. The delivery record version

Framing the layer changes the delivery hash of every record, so every consumer must ship the new tag in the same release as the registry.

**Recommendation:** frame the layer under `podium/delivery-record/3`, and release the registry, podium-mcp, `podium`, and both SDKs together. 0.5.2, 0.6.0, and 0.7.0 all frame `podium/delivery-record/2`, so every consumer of those releases fails the delivery check against the new registry, and the upgrade notes say so.

### OQ-12. A personal copy under a consumer `require` rule

When `alice`'s policy requires a signer for `finance/**` and her personal copy carries no attestation, the consumer could fall back to `team-finance`'s copy or refuse.

**Recommendation:** refuse with the attestation code, as for any record. The consumer does not re-resolve, and `alice` qualifies the include or signs her copy.

### OQ-13. Qualified includes and mixed versions

A 0.7.0 `podium sync` reads `finance/ap/pay-invoice@layer:team-finance` as a glob that matches nothing and drops the artifact without an error.

**Recommendation:** accept qualified includes and qualified `--add`, and state in the upgrade notes that a 0.7.0 binary that shares the `sync.yaml` or the target drops a qualified include and reads a qualified toggle as a bare ID. The binaries from 0.8.0 on refuse a lock of a later version, so later lock changes fail closed.

### OQ-14. Revision marks across layers

Per-layer marks fix the false refusal of [D9](#d9-mid-session-changes-and-revision-marks) and weaken the path-replay protection across layers. A mark per ID with the layer recorded in it would accept a different layer's record with a warning and replace the mark, which gives the same protection within a layer and no memory across layers.

**Recommendation:** per-layer marks with the log line of [D9](#d9-mid-session-changes-and-revision-marks). Binding a delivery record to its requester is a separate design.

### OQ-15. Proposal pipeline

The spec edits of [D13](#d13-spec-sections-that-change) can go through `change-proposal` and `implement-proposal`, or land as a reviewed spec PR, as the attestation work did.

**Recommendation:** a spec PR with an adversarial review, followed by the code PRs below.

---

## Implementation plan

One PR per step, in order. Each PR updates the documentation of every observable change it makes, adds tests that pin the behavior it fixes or adds, and gets an adversarial review of its head before merge.

| PR | Scope | Tests |
|:--|:--|:--|
| 1. Spec | The edits of [D13](#d13-spec-sections-that-change), with `// Spec:` targets for the later PRs. No code. | `make coverage-gate` for `speccov-drift` and `matrix-audit` |
| 2. Store keys | The schema migration of [D11](#d11-migration) for SQLite, Postgres, and Memory; layer parameters on the `Store` methods; `ListLayerManifests` and `ListManifestsByID`; `idx_manifests_tenant_artifact`, `idx_deps_from`; the downgrade command. Ingest still refuses cross-layer collisions in this PR, so no observable behavior changes except the downgrade command. | Conformance cases; migration from a 0.7.0 fixture database; downgrade round trip against the 0.7.0 put statements; Postgres in the live lane |
| 3. Vector keys | Per-layer keys in pgvector, sqlite-vec, Memory, Qdrant, and Weaviate; the re-key pass and its completion record; outbox keys. | `vectortest` cases; re-key pass unit tests with a fake managed backend; live tests in the release lane |
| 4. Read path | `resolvedManifests`; the resolution order; per-layer version resolution; session pins with layers; `layer` on HTTP load and `layer_pins` on batch; `overrides`, `X-Podium-Layer`, and `layer` in search, `load_domain`, and the sync manifest; `namesHiddenVersion`; the ranking change. | Resolution table tests; HTTP integration tests; the read half of the oracle tests |
| 5. Ingest and filesystem sources | Per-layer reads in ingest; removal of the collision, the takeover, `artifact.taken`, and the PR #308 stopgaps; per-layer `N`, deprecation flip, and quota count; filesystem `Walk` keeps the highest copy; `lint.shadowed_artifact`. This PR makes multi-layer copies reachable, so it lands after PR 4. | Ingest unit and integration tests; the ingest half of the oracle tests; the §11 equivalence test with a same-ID pair; removal of the `// Matrix:` annotations for `ingest.collision` |
| 6. Delivery record and consumers | `podium/delivery-record/3`; podium-mcp `layer` argument, resolution-index keys, delivery directories, revision marks, and the layer-change log line; `podium sync` loads by manifest layer, `toggles.add[].layer`, qualified includes, `--add` qualifiers, and the layer-change line; `podium artifact show --layer`; `podium verify`; the Python and TypeScript SDKs. | End-to-end tests on Linux with `GOCOVERDIR`; SDK suites; delivery-record vectors shared by Go, Python, and TypeScript |
| 7. Web UI | Routes, the viewer's layer line and picker, serving layer on search and domain rows; bundle rebuild. | `route.test.tsx`, viewer rendering tests, the web-ui CI job |
| 8. Release notes | The 0.8.0 changelog and upgrade notes: stop-all upgrade, the downgrade command, the podium-mcp mark reset, the qualified lock toggles, and the removal of the PR #302 and PR #308 entries. | `TestStatusPages_NameTheCurrentReleaseSeries`, doc coverage |

PR 2 and PR 3 can proceed in parallel. PR 4 depends on both, and PR 5 depends on PR 4. PR 6 depends on PR 4 for the response members. PR 4, PR 5, and PR 6 ship in one release, because PR 5 makes several copies of an ID reachable and PR 6 changes the delivery record for every consumer at once.
