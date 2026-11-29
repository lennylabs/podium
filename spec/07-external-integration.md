# 7. External Integration

## 7.1 The Registry: Podium Server or Local Filesystem

The registry is the system of record for artifacts. It can be reached two ways:

- **Podium server.** The registry runs as a server (standalone or standard deployment, §13.10) and clients reach it over HTTP/JSON.
- **Local filesystem.** The registry is a directory of artifacts on disk (§13.11). The Podium CLI reads it directly via `podium sync` for eager materialization.

Both modes apply layer composition (§4.6). The dispatch between them is governed by the value of `defaults.registry` in the merged `sync.yaml` (§7.5.2): a URL routes to a Podium server, a filesystem path routes to local filesystem.

The MCP server (§6), the language SDKs (§7.6), and identity-based visibility filtering require a Podium server; filesystem source does not provide them. The full list of what each mode covers is in §13.11.

### Latency budgets (SLO targets, server source)

- `load_domain`: p99 < 200 ms
- `search_domains`: p99 < 200 ms
- `search_artifacts`: p99 < 200 ms
- `load_artifact` (manifest only): p99 < 500 ms
- `load_artifact` (manifest + ≤10 MB resources from cache miss): p99 < 2 s

Server deployments that miss these should investigate.

## 7.2 Control Plane / Data Plane Split

The registry exposes two surfaces:

**Control plane (HTTP API).** Returns metadata: manifest bodies, descriptors, search results, domain maps. Synchronous. Audited. Every call carries the host's OAuth identity and is visibility-filtered.

**Data plane (object storage).** Holds bundled resources. The control plane never streams bytes for a resource above the inline cutoff (256 KB) that the registry holds in object storage. Instead, `load_artifact` returns presigned URLs that the Podium MCP server fetches directly from object storage. A resource the registry holds inline on the manifest record, which includes every resource of a row ingested while no object store was configured, is returned inline whatever its size, because no object exists to presign.

At or below the inline cutoff, resources are returned inline. This avoids round-trips for small fixtures.

**Record fields.** The registry's HTTP `load_artifact` response carries each field of the §4.7.10 delivery record other than the resource content hashes in its own string member, and this list is the complete mapping a consumer reconstructs the record from: the identity in `id`, the version in `version`, the type in `type`, the content hash in `content_hash`, the sensitivity in `sensitivity` (absent when the artifact declares none), the ingest time in `artifact_revision`, the `ARTIFACT.md` document in `frontmatter`, the manifest body in `manifest_body`, and the `SKILL.md` in `skill_raw` (absent for every type other than a skill). `delivery_hash` and `delivery_signature` are strings. `resources` is an object that maps each inline resource path to its body as a string, and the boolean `resources_base64`, when true, marks every value in that object as base64. `large_resources` is an object that maps each other resource path to a link object. A link object carries the strings `presigned_url` and `content_hash`. When the manifest document exceeds the inline cutoff, `manifest_body_url` carries a link object, and the response carries no inline `manifest_body` and no inline copy of that document (`skill_raw` for a skill, `frontmatter` for every other type). The members this paragraph names are the members the §4.7.10 verification procedure reads. The §4.7.10 canonical serialization fixes the order in which the record frames these fields.

**Other response members.** The response also carries members the §4.7.10 verification procedure does not read, among them `layer`, a string naming the layer the served version comes from and absent when the registry records none, `package_digest`, a string holding the §4.7.6 package digest that the registry stores for the served version and absent when the registry stores none for it (§13.4), and a link object's `size`, an integer byte count, and `content_type`, a string absent when the registry records none. §7.6.2 states which members a batch entry carries. The registry asserts `package_digest`, and it is no field of the §4.7.10 delivery record, so a consumer that needs the package digest of a served version computes it rather than reading the member.

**Deprecation members.** A `load_artifact` response and each `status: ok` batch entry (§7.6.2) carry the §4.7.4 lifecycle signal in three members outside the delivery record, which the §4.7.10 procedure does not read: `deprecated`, a boolean that is true when the served version is deprecated and absent otherwise; `replaced_by`, a string naming the upgrade target §4.7.4 returns for the load, absent when none applies; and `deprecation_warning`, a human-readable string present when §4.7.4 returns a warning for the load and absent otherwise. A HEAD revalidation of a load for which §4.7.4 returns a warning carries the same text in the `X-Podium-Deprecation-Warning` response header, and the registry answers such a load with the full response rather than `304` even when its `If-None-Match` matches, so a consumer revalidating a cached record receives the warning. The warning depends on the versions the caller can see as well as on the served version, so the content hash, which a revalidation confirms, does not change when a newer version is deprecated.

**Integrity fields.** The registry's HTTP `load_artifact` response carries these fields beside the manifest and the resources:

- `delivery_hash`: the §4.7.10 digest over the record this response delivers. Present on every response.
- `delivery_signature`: the registry's §4.7.10 signature over `delivery_hash`. Absent when the registry runs without a signing key. A client verifies the pair by the §4.7.10 verification procedure.
- `artifact_revision`: the §4.7.10 ingest time of the served version, an RFC 3339 UTC timestamp in the form §4.7.10 fixes, covered by `delivery_hash`. Present on every response that carries `delivery_hash`, including every `status: ok` batch entry.

These are fields of the HTTP response. The §5 `load_artifact` meta-tool result does not carry them. The entity tag the registry publishes for a `load_artifact` of an `(id, version)` is the strong entity tag whose opaque value is the content hash (`"<content_hash>"`), on a full response, on a HEAD, and on a 304 alike. The artifact revision does not enter the entity tag.

### 7.2.1 Control-Plane JSON Conventions

Every control-plane request body and response body is JSON, and every field name in it is lower snake_case: `source_type`, `last_ingested_at`, `webhook_url`. A field name is part of the API contract and is chosen for the client, so it is independent of the name the registry uses for the same value internally, and where a request and a response carry the same value they name it identically.

A credential is returned once, by the operation that mints or rotates it, and no other response carries it (§7.3.1, §7.3.2). A record inside a response omits a field that restates the tenant the response is confined to, where that tenant is not the record's own subject. A field whose subject is the tenant itself is a different thing and is permitted: the §4.7.8 quota read reports the tenant whose limits it returns in a top-level `tenant_id`, and the §7.3.3 tenant object names the tenant each element describes in its `id`, on the one read that crosses orgs. A timestamp is RFC 3339 in UTC. A duration is written in the same string form the matching request field accepts, so a client returns a value it read without converting it.

The convention binds every control-plane endpoint. The §6.10 error envelope, the §5 meta-tool results, the §7.6.2 bulk-fetch envelopes, and the §7.3.2 outbound event bodies are already stated in these terms and are unchanged by it. A response body whose field names are fixed by a protocol outside this specification keeps that protocol's names; the SCIM 2.0 receiver (§6.3.1) is the one such surface, and it is outside this rule.

### 7.2.2 Client Identification

A request to the control-plane API can name the client software that sent it in the `X-Podium-Client` header. The value is an `application/x-www-form-urlencoded` string with the members `name`, `version`, `host`, `host_version`, `harness`, and `purpose`, and the order of the members carries no meaning. `name` and `version` identify the client software and its release. Podium's own clients send the names `mcp`, `cli`, and `sdk`, and any other caller sends a name of its own choosing. `purpose` is `sync` on a request that installs artifacts into a harness's configuration rather than using them, and the registry ignores any other `purpose` value. `host` and `host_version` are the `clientInfo.name` and `clientInfo.version` of the MCP `initialize` request, and only the MCP server sends them. `harness` is the harness adapter value of the sending process: the MCP server's `PODIUM_HARNESS` (§6.2), replaced on a `load_artifact` request by that call's `harness` argument (§6.7), or the harness of a `podium sync` run (§7.5). A member with no value is omitted.

The MCP server sends `name=mcp`, and it holds the host name and version it received at `initialize` for its process lifetime (§6.8). The `podium` CLI sends `name=cli`. `podium sync` sends `name=cli` and `purpose=sync`; a `podium sync` run that renders a `kind: marketplace` target (§7.8) omits `harness`, because it renders for a set of harnesses. The Python and TypeScript SDKs (§7.6) send `name=sdk`, or the client name the program configures, and the harness the program configures, if any. A caller that uses the HTTP API directly sends whichever members it chooses. Each Podium client sends the header on every control-plane request and on no request that follows a presigned link (§7.2, §13.12).

The registry reads the header as an advisory, self-reported value. It verifies nothing about the value. The value is never an input to authentication, authorization, visibility (§4.6), quotas (§4.7.8), audit sampling (§8.4), or tenant selection (§6.3.1). The client name `mcp` selects the §5 filter that leaves `mcp-server` artifacts out of the MCP server's results; the filter is not access control, and a caller that sends the name only narrows its own results. The registry ignores a value longer than 1024 bytes and a value that does not parse. When a member repeats, the registry uses the first occurrence, and it ignores unknown members. In each member, the registry replaces every byte other than an ASCII letter, a digit, a space, `.`, `_`, `-`, `+`, `/`, `(`, or `)` with `_`, and then truncates the member to 64 bytes. A value that leaves no non-empty member is treated as absent. A `purpose` other than `sync` is dropped. A member the value does not carry, and every member of an absent or ignored value, is not provided, and the §8.7 usage counts record a client or harness that is not provided as `unknown`. An absent or ignored value never causes the request to fail. §8.1 states what audit records from it.

## 7.3 Host Integration

Hosts and authors choose the integration that fits their context:

- **Programmatic runtimes** use `podium-py` or `podium-ts` to call the registry HTTP API directly. This is the most flexible path, preferred wherever a long-running process can host an HTTP client. Contract: the registry's HTTP API, with layer composition and visibility filtering applied server-side. See §7.6.
- **Hosts that can't run an SDK in-process** (Claude Desktop, Claude Code, Cursor, and similar) spawn the Podium MCP server alongside their own runtime tools. Contract: the meta-tools plus the materialization semantics described in §6.6.
- **Authors who prefer eager materialization** run `podium sync` (one-shot or watcher) and let the harness's native discovery take over from there, instead of mediating every load through MCP or the SDK at runtime. Contract: the registry's effective view written to a host-configured directory layout via the harness adapter. See §7.5.

Authoring uses Git as the source of truth (§4.6). The Podium CLI handles layer registration, manual reingests, cache management, and admin tasks; it does not push artifact content to the registry.

### 7.3.1 Authoring and Ingestion

Artifacts enter the registry by being merged into a tracked Git ref (or, for `local` source layers, by being written to the configured filesystem path). The registry mirrors what's in the source layer into its content-addressed store; once `(artifact_id, version)` is ingested, it is bit-for-bit immutable in the registry's store regardless of subsequent Git mutations.

**Author flow:**

1. Edit `SKILL.md` for a skill or `ARTIFACT.md` for any other type, plus any `ARTIFACT.md` overlay and bundled resources, in a checkout of the layer's Git repo. The CLI helper `podium artifact scaffold --type <type> <path>` writes lint-clean starting files for any §4.3 type; it is a pure filesystem operation and does not talk to the registry.
2. Open a PR against the tracked ref. CI runs `podium lint` as a required check.
3. Reviewers approve per the team's branch protection rules.
4. Merge.
5. The Git provider fires a webhook to the registry. The registry fetches the new commit, walks the diff, runs lint as defense in depth, validates immutability, hashes content, stores manifest + bundled resources, indexes metadata, and emits the corresponding outbound event.

`local` source layers skip the Git steps: the author edits files in place and runs `podium layer reingest <id>`.

**Catalog advisories.** Lint runs the catalog advisories below. Each is a warning, and none gates ingest. Registry ingest runs them over the artifacts of the layer it ingests and reports their diagnostics as non-blocking advisories (the ingest outcome below). `podium lint` runs them over every artifact of every layer it walks. An artifact's description is its `ARTIFACT.md` `description`, or its `SKILL.md` `description` when `ARTIFACT.md` states none. Normalizing a text lowercases it and replaces each run of characters that are not letters or digits with a single space, and the text's words are the space-separated parts of the result. The similarity of two sets is the size of their intersection divided by the size of their union.

- `lint.thin_description`: a non-empty description that, after surrounding white space is trimmed, has fewer than 15 Unicode code points or fewer than 3 white-space-separated words.
- `lint.colliding_descriptions`: two artifacts whose normalized descriptions have word sets with a similarity of 0.7 or higher.
- `lint.near_duplicate_content`: two units of different artifacts whose shingle sets have a similarity of 0.8 or higher. A unit is an artifact's prose body, which is the `SKILL.md` body for a skill and the `ARTIFACT.md` body for any other type, or one of its prose resources. A prose resource is a bundled resource whose file name ends in `.md`, `.markdown`, `.txt`, or `.rst`, compared without regard to case, that is valid UTF-8, contains no NUL byte, and is not a license file. A license file is a resource whose file name, lowercased and without its final extension and split into parts at its `-`, `_`, and `.` characters, with every part that consists only of digits removed, either consists of `license`, `licence`, `copying`, or `notice` alone or followed by one more part, such as `LICENSE.txt`, `LICENSE-MIT`, `NOTICE`, `LICENSE_1_0.txt`, and `LICENSE-APACHE-2.0.txt`, or has `ofl` as its first or last part, such as `OFL.txt` and `ArsenalSC-OFL.txt`. `notice-of-changes.md` and `privacy-notice.md` are prose resources. Scripts and data files are not compared, because a skill must carry its own copy of every file it runs, and a license file is not compared, because each package carries one. A unit's shingles are the sequences of five consecutive words of its normalized text. A unit of fewer than 50 words is not compared, and two units of one artifact are not compared.

Every pair at or above its threshold is reported, and the same input produces the same diagnostics on every run. Each threshold and each bound is configurable (§13.12). A diagnostic names the artifact and the artifacts it overlaps or duplicates, in order of descending similarity and then by identifier, and a near-duplicate diagnostic also names the units. A diagnostic can abbreviate a list of more than 10 peers to the first 10 and a count of the rest. An artifact whose `lint_suppress` (§4.3.4) lists a code raises no diagnostic of that code, and for `lint.colliding_descriptions` and `lint.near_duplicate_content` the other artifact of the pair still names it.

**Semantic overlap.** A registry can also report two artifacts whose embedding projections, which are the name, description, `when_to_use`, and tags (§4.7), say nearly the same thing in different words, which the word-set comparison above does not detect. The check is off by default and runs when `PODIUM_LINT_SEMANTIC_OVERLAP` is `on` (§13.12). It reads the §4.7 search index: each artifact's embedding projection and the configured vector backend, which is `pgvector`, `sqlite-vec`, `pinecone`, `weaviate-cloud`, or `qdrant-cloud` (§13.12). A deployment selects the backend and the embedding model through `PODIUM_VECTOR_BACKEND` and `PODIUM_EMBEDDING_PROVIDER`, or through a self-embedding backend's hosted model, and the check uses the selection search uses, so it adds no second index and no second embedding of the catalog. A registry started with the check on and no embedding source, which is `PODIUM_EMBEDDING_PROVIDER` set to the empty string or to `none` with a backend that does not self-embed, refuses to start with `config.invalid` and a message that names `PODIUM_LINT_SEMANTIC_OVERLAP`. `podium lint` reads no search index and does not run the check.

The registry stores overlap scores and applies the threshold when it reads them. Computing an artifact A finds A's nearest peers: the `PODIUM_LINT_SEMANTIC_NEIGHBORS` artifacts other than A whose current served versions (§4.7.6) have the rows nearest to A's projection, querying with A's stored vector on every backend that can return it, a self-embedding backend included, and with A's projection text only on a self-embedding backend that cannot return a stored vector. The index keeps a row for every ingested version, and rows of earlier versions, A's own included, often lie nearest to A, so the computation widens its query until it has found that many distinct artifacts or has read every row the index returns, up to 50 times one more than `PODIUM_LINT_SEMANTIC_NEIGHBORS` rows and no more rows than the backend accepts in one query. A failed query after the first one ends the widening, and the computation keeps the peers the earlier queries found. It stores one overlap record for each peer found, whatever the similarity. It stores nothing when A's version is no longer its current served version by the time it would store, because a later computation of the newer version is due, and two computations of one artifact at the same time store the records of one of them. A record holds its owner, which is the artifact whose computation stored it, the owner's version, the peer's identifier and version, the similarity, the embedding model identifier, and the time it was computed, and it is keyed by owner and peer. Computing A replaces every record A owns and leaves the records other artifacts own, so a pair one side finds and the other side does not keep is never lost. The registry also records, for each computed artifact, the version and the model of its last successful computation. The metadata store keeps the records in the tenant's store on SQLite and on Postgres alike (§13.4). The similarity is the cosine similarity of A's projection vector and the row's vector, limited to the range 0 to 1. A self-embedding backend queried with text instead reports a query-to-passage score, which is not symmetric and does not reach 1 for identical texts, so the registry queries such a backend with text only when it cannot return the stored vector. The collocated backends compute it from the stored vectors, whatever distance their nearest-neighbour index orders by. A managed backend reports a score in the metric its index or collection was created with, and the check takes one minus the reported distance as the similarity, which is the cosine similarity only when that metric is cosine; a deployment whose managed index uses another metric leaves the check off. A stored record is reported only when its owner's and its peer's versions are the current served versions of their artifacts, its model identifier is the currently configured model, and its similarity is at or above the read's threshold, which is `PODIUM_LINT_SEMANTIC_SIMILARITY` unless the request names one. Changing the threshold therefore needs no recomputation. The two artifacts of a reported record are peers of each other. When both artifacts own a reported record naming the other, the pair is reported once, with the similarity of the more recently computed record; cosine similarity is symmetric, so the two agree unless a vector changed between the computations. The diagnostic `lint.semantic_overlap` is a warning that names A and its peers in order of descending similarity and then by identifier, each with its similarity as a percentage, and it abbreviates a list of more than 10 peers as the catalog advisories do. An artifact whose `lint_suppress` lists `lint.semantic_overlap` raises no diagnostic of that code, and its peers still name it. Similarity values depend on the embedding model, so the default threshold depends on the configured model (§13.12), and a deployment tunes it against its own catalog. A computation stores records for at most `PODIUM_LINT_SEMANTIC_NEIGHBORS` peers, so a read with a lower threshold shows only peers among them; a deployment that reads at low thresholds raises the neighbour count.

**When overlap is computed.** No operator action is needed to keep the records current:

- *At ingest.* The registry computes each artifact the cycle stores as a new version, after the cycle's writes, except during the ingest it runs at startup, which computes no overlap so that startup does not wait on it; the startup pass below computes those artifacts. On a collocated backend it computes within the cycle. On a managed backend it computes when the §4.7 outbox writes the artifact's vector, so two artifacts of one cycle find each other once both vectors are written. That computation queries with the vector the outbox row carries when the row carries one, so it does not depend on reading the vector back. When it has to read the stored vector, as on a self-embedding backend, and the backend does not return it yet, which an eventually consistent backend such as Pinecone can do right after a write, the outbox retries the computation on each of its next five passes before leaving it to the sweep. The cycle reports `lint.semantic_overlap` among its non-blocking advisories (the ingest outcome below) for each artifact it computed within the cycle. An ingest diagnostic names a peer only when the peer is in the ingested layer or in a layer whose visibility (§4.6) includes `public` or `organization`, so a reingest response never names an artifact of a layer restricted to groups or users. A cycle that a source webhook triggers (§7.3.1) names only peers in the ingested layer, because the git host records the response.
- *By a startup pass.* Once its startup ingest completes, the registry runs one pass of the sweep below in the background, at once and whether or not the periodic sweep is on. The startup pass and every sweep pass skip an artifact whose vector the §4.7 outbox has not written yet, because the outbox write computes it; such an artifact counts as neither computed nor failed. After a restart the pass computes only artifacts whose computation is missing or stale.
- *By a periodic sweep.* Every `PODIUM_LINT_SEMANTIC_REFRESH_INTERVAL` (§13.12), the registry computes, in each tenant, every served artifact whose last successful computation is missing or was for another version or another model, and every served artifact that owns a record naming a version that is no longer served. It deletes the records and computation entries of artifacts that are no longer served. The sweep therefore picks up a new version, a model change, a computation that failed, and a peer that was removed, removes records about artifacts that are gone, and leaves current artifacts alone; an artifact whose computation found no peer is current and is not recomputed. Every registry replica runs the sweep, and because a computation replaces records by key, replicas that compute one artifact at the same time store the same result. Each replica delays its periodic passes by a random offset from zero up to a tenth of the interval, drawn once at startup, so replicas started together do not compute at the same time.
- *After a re-embed.* A `podium admin reembed` pass (§4.7) that is not scoped by `--since` or `--only-missing` computes every artifact it re-embeds.
- *On demand.* `POST /v1/admin/overlap/rebuild` computes every served artifact of the caller's tenant and answers `{computed, failed}` with the two counts. It is authorized as the re-embed endpoint is (§4.7), including the operator token a public-mode registry requires, and it is a write endpoint under §13.2.1. When the check is off or no search index is configured, it answers `registry.overlap_rebuild_unavailable` (§6.10) with HTTP `404` after the authorization and read-only checks, and computes nothing. In that configuration neither the startup pass nor the periodic sweep runs. `podium admin rebuild-overlap --registry <url>` calls it, prints the counts, and exits 1 when the response is an error envelope or `failed` is not zero.

A failed index query leaves A's existing records in place, produces no ingest diagnostic for A, and does not fail the cycle. The registry logs the failure with the artifact identifier, and the next sweep computes A again. A self-embedding backend is a managed backend, so its computations run at the outbox write and an ingest cycle on it reports no `lint.semantic_overlap` diagnostic; the catalog overlap report shows the result. `podium admin migrate-to-standard` (§13.10) copies no overlap records, and the target registry's sweep computes them.

**Catalog overlap report.** `GET /v1/overlap` reports overlap across every layer of the caller's tenant in one request, and any caller that can search the registry can call it. It runs `lint.thin_description` and `lint.colliding_descriptions` over the current served version of every artifact the caller can see (§4.6), across layers, and, when the check is on, reports `lint.semantic_overlap` from the stored records whose two artifacts the caller can both see. A record with an artifact the caller cannot see is not reported and is not counted in an abbreviated peer list, so the report names only artifacts the caller can load. The optional query parameter `threshold`, a number from 0.5 to 1.0, replaces `PODIUM_LINT_SEMANTIC_SIMILARITY` for that read; any other value is rejected with `registry.invalid_argument` (§6.10). The endpoint reads stored records and descriptions and issues no index query. It answers `{semantic_overlap: {state, threshold, model, computed, total}, diagnostics: [{artifact_id, description, type, layer, code, severity, message, peers}], counts: {error, warning, info}}`, where `state` is `"on"` or `"off"`, `threshold` is the threshold the read applied, `model` is the configured model identifier, `computed` is the number of artifacts the caller can see whose last successful computation is for their current served version and the configured model, and `total` is the number of artifacts the caller can see, and `diagnostics` is ordered as `podium lint` orders it. `peers` is present on a `lint.colliding_descriptions` or `lint.semantic_overlap` diagnostic and lists every peer the message names or abbreviates, as `{artifact_id, description, type, layer, similarity}` objects in the message's order, with `similarity` a number from 0 to 1; a `lint.semantic_overlap` peer also carries `computed_at`, the time its record was computed. On a diagnostic and on a peer, `description` is the artifact's description as §7.3.1 defines it for the catalog advisories, `type` is its artifact type, and `layer` is the identifier of the layer that serves its current version, so a client can show each artifact without loading it. The list is never abbreviated, and it holds only artifacts the caller can see. The optional query parameter `artifact`, a canonical artifact identifier, restricts the response to the diagnostics whose `artifact_id` it names, so a client can show one artifact's overlap; `counts` then counts those diagnostics. When the check is off, `threshold`, `model`, `computed`, and `total` are null and no semantic diagnostic is reported. A `computed` below `total` means some artifacts have not been computed yet, or their last computation failed, so the report can miss overlap they have. The report reads descriptions alone, so it omits `lint.near_duplicate_content`, which `podium lint` reports over a checkout of the layer sources. It is a read endpoint, so a read-only registry (§13.2.1) serves it. `podium overlap --registry <url> [--threshold <n>]` calls the endpoint, prints one line per diagnostic in the `podium lint` text format, prints a warning on standard error when `computed` is below `total` that names both numbers, counts that condition as a warning for `--fail-on warning`, writes the response object alone on standard output under `--json`, and takes `--fail-on` as `podium lint` does: it exits 0 when no diagnostic reaches the `--fail-on` severity, 1 when one does, and 2 on a usage error, including a `--threshold` outside 0.5 to 1.0. A response that carries a §6.10 error envelope is printed on standard error, and the command exits 1.

**`podium lint` output.** `podium lint --registry <path>` walks a filesystem registry (§13.11) and runs the artifact lint rules of §4 that registry ingest runs, the `DOMAIN.md` import checks (§4.5.2, §12), the `DOMAIN.md` body-size warning (§4.5.5), and the catalog advisories above. It does not run the §4.5.5 warning on `DOMAIN.md` `discovery:` blocks, because that warning depends on the registry's `discovery.allow_per_domain_overrides` setting, which `podium lint` does not read. It applies the §4.1 unparseable-manifest rule, then the §4.6 no-inheritance rule, and then the §4.1 removed-type rule, then the §4.1 MCP server name rule, and then the §4.2 control-character rule before every lint rule, and refuses each artifact whose `ARTIFACT.md` or `SKILL.md` frontmatter does not parse, each artifact whose `ARTIFACT.md` declares `extends:` or a removed `type`, each `mcp-server` whose declared `name` breaks the name rule, and each artifact whose canonical ID holds a control character. `--fail-on <severity>`, which is `error` by default and can be `warning`, sets the lowest severity that fails the run, and an `info` diagnostic never fails it. The command exits 0 when no diagnostic reaches that severity and no artifact was refused, exits 1 when a diagnostic reaches it or an artifact was refused, and exits 2 on a usage error, including a `--fail-on` value other than `error` or `warning`. When the registry cannot be opened or walked, including on a §4.6 collision, the command writes the error on standard error, writes no JSON object, and exits 1. When the command is interrupted before it finishes, it writes no JSON object and exits 1. Without `--json`, the command prints one line per diagnostic on standard output and names each refused artifact on standard error. With `--json`, standard output carries one JSON object and nothing else: `{registry, diagnostics: [{artifact_id, code, severity, message}], rejected: [{artifact_id, code, reason, details}], counts: {error, warning, info}}`. `registry` is the `--registry` value. `diagnostics` is ordered by artifact identifier, then by code, then by message. `rejected` lists the refused artifacts in identifier order, each with its §6.10 code, its reason, and a `details` object when the refusing rule defines one, as the `POST /v1/layers/reingest` response does. Under `--json` a refused artifact is not named on standard error. `counts` counts the diagnostics by severity.

**Ingestion triggers.** Built-in source types use the paths below; custom `LayerSourceProvider` plugins (§9.1) declare their own trigger model (push notification, polling at a configured interval, etc.).

| Trigger              | Source                                                                                                                                       |
| -------------------- | -------------------------------------------------------------------------------------------------------------------------------------------- |
| Git provider webhook | Built-in `git` source. Configured at layer-creation time. The registry validates the webhook signature, fetches the new commit, ingests.     |
| Polling watcher      | Built-in `local` and `git` sources. `podium layer watch <id>` polls the source at a configurable interval, suitable for local filesystems and for Git refs without a configured webhook.  |
| Plugin-declared      | Custom `LayerSourceProvider` implementations. Webhook, polling, or push notification depending on the source; declared by the plugin.        |
| Manual reingest      | `podium layer reingest <id>` (a tenant admin, or the layer's owner on a user-defined layer). Works for every source type: forces a fresh snapshot regardless of the trigger model.   |

`last_ingested_at` is exposed per layer for staleness monitoring.

**Ingest cases:**

| Case                                 | Behavior                                                                                                                                                                                                                    |
| ------------------------------------ | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| New `(artifact_id, version)`         | Accepted; content hashed and stored.                                                                                                                                                                                        |
| Same version, identical content_hash | No-op. Handles webhook retries idempotently.                                                                                                                                                                                |
| Same version, different content_hash | Rejected as `ingest.immutable_violation`. The author bumps the version.                                                                                                                                                     |
| Skill with no declared version       | Assigned `0.0.0-auto.<N>` (§4.7.6). When the most recently ingested non-deleted row this layer contributed for the artifact, at any version, other than a row the §4.6 no-inheritance rule or the §4.1 removed-type rule retires, carries an equal content hash, its version is reused and the ingest is a no-op. Otherwise, when this layer serves no version of the artifact and a soft-deleted row this layer contributed, other than a retired row, carries an equal content hash, that row's version is reused and the row is restored as served, as **Removed artifacts** below describes. Otherwise, when any stored or soft-deleted row of the artifact, from any layer, carries an equal content hash, the artifact is rejected as `ingest.invalid_artifact` with `details.constraint: "auto_version_duplicate_content"`, and the reason tells the author to declare `metadata.version` (§4.3.4) or change the content. Otherwise N is one more than the highest N that any stored or soft-deleted row of the artifact carries, or 0 when there is none. |
| Lint failure                         | Rejected as `ingest.lint_failed`. The artifact remains at its previous version (if any).                                                                                                                                    |
| Freeze-window in effect              | Rejected as `ingest.frozen` unless `--break-glass` passed via the manual reingest path.                                                                                                                                     |
| Force-push detected                  | Tolerant by default; previously-ingested commits' bytes are preserved in the content store, and a `layer.history_rewritten` event is emitted. Strict mode is configurable per layer (`force_push_policy: strict` rejects).  |
| Source unreachable                   | Ingest fails; existing served artifacts are unaffected. A `git` source snapshot runs under the `PODIUM_GIT_FETCH_TIMEOUT` deadline (§13.12), and a snapshot that does not finish within it, or whose force-push answer the history the remote serves cannot decide, is a source-unreachable failure, reported as `ingest.source_unreachable` (*Git fetch* below). |
| Configured signer fails              | Rejected as `ingest.sign_failed`. The rejection covers that one artifact; the rest of the batch is accepted.                                                                                                                |
| Artifact removed from the source     | Soft-deleted (§8.4). See **Removed artifacts** below. |

**Git fetch.** The `git` source clones into memory. One call of the source is one snapshot or one lineage query (§9.1 *Lineage query*), with every round it makes. Each call clones the tracked ref alone into a new in-memory repository at a depth of `PODIUM_GIT_FETCH_DEPTH` commits (§13.12), and it requests no tags on the clone or on any later fetch of the call, because each tag brings in commits that the tip does not reach. The source follows these rules:

- **Walk.** The source reads history by walking parent edges from a starting commit over the commits the repository holds. The walk reaches the starting commit and each parent that a commit it reads names. A commit is in the walk only when the walk reaches it, whether or not the repository holds its object, and the source does not test whether a commit is in a history by looking an object up.
- **Truncation.** A walk is truncated when it reaches a commit that the repository lacks, the starting commit included, and it is complete otherwise. The source reads this from the commits the walk reads rather than from the clone's record of its shallow boundary, which is stale after a deepening fetch.
- **Ancestry answer.** The question whether a commit X is a commit Y or an ancestor of Y has the answer yes when the walk from Y reaches X, the answer no when that walk is complete and did not reach X, and the answer undecided when that walk is truncated and did not reach X.
- **Deepening.** While an answer that a call needs is undecided, the source fetches again into the same repository at four times the depth and evaluates again. The depth does not grow past 2147483647, which Git reads as a request for the complete history. When four times the depth would exceed that value, the next round requests that value, and that round is the last of the call. An undecided answer leads to another round or to the failure of the call, and the source never reports it as a rewritten history, as an answer of a lineage query, or as a pass.
- **Starting commit.** Each call has one starting commit, and every answer of the call is read from walks inside the history of that commit. The first fetch of a snapshot fixes the snapshot commit, which is the starting commit of that call, and the tree is read from it. Later rounds walk from the same commit, even when the ref has moved on the remote since. The starting commit of a lineage query is the `reference` of its request. Its first fetch brings in the tip of the ref at that moment, and the walk from that tip must reach `reference`: the source deepens while that walk is truncated and has not reached it, and fails the call as `ingest.source_unreachable` when that walk is complete without it.
- **Termination.** No setting limits the number of rounds. The progress of a call is measured on the walk from its starting commit, and for a lineage query on the walk from the fetched tip until that walk has reached `reference`. A round after which that walk is still truncated and has reached no commit that it had not reached before fails the call as `ingest.source_unreachable`, and so does a call whose walk is still truncated after the round that requests the complete history. A call therefore makes at most 17 rounds from a starting depth of 1 and at most 15 from the default of 16, whatever the remote returns, and the deadline below bounds the time those rounds take. A remote that serves no deeper history fails the call at the first round that adds no commit. A ref that advances between two rounds by more commits than the added depth covers can fail a call the same way, and the next cycle starts from the new tip.
- **Snapshot.** A snapshot needs one answer: whether the layer's last ingested reference is the snapshot commit or an ancestor of it. Yes reports no rewrite, and no reports the rewritten history of the *Force-push detected* case above. A layer with no last ingested reference needs no answer, and its snapshot makes one fetch. A last ingested reference that is not a full hexadecimal commit name is not in the history, with no deepening.
- **Lineage query.** For each commit of the request, the source asks whether the commit is `reference` or an ancestor of it, and a no is `not_in_history`. With no `base`, a yes is `in_lineage`. With a `base`, a commit that equals it is `in_lineage`. For any other commit the source asks whether `base` is an ancestor of the commit, and a yes is `in_lineage` and a no is `not_descendant`. While that answer is undecided and the walk from `reference` has reached `base`, the source also asks whether the commit is an ancestor of `base`. A yes there is `not_descendant`, because a commit graph has no cycle, so an ancestor of `base` cannot descend from it. A commit of the request that is not a full hexadecimal object name is `not_in_history` with no fetch, and a request whose commits are all such names makes no fetch.
- **Direction of the descent walk.** The source answers the question whether a commit descends from `base` by the walk from that commit, and in the case above by the walk from `base`. It does not answer it by walking from `reference` and stopping at `base`. That walk reaches older commits of the history through first parents, so it would place inside the lineage a commit that is an ancestor of `reference` and does not descend from `base`.
- **Deadline.** Each call runs under a deadline of `PODIUM_GIT_FETCH_TIMEOUT` (§13.12), or under the deadline of the calling context when that one is earlier, and the deadline covers every round of the call. A call that reaches the deadline of the setting fails as `ingest.source_unreachable` with a message that names the setting and with these `details`: `constraint` is `fetch_deadline`, `setting` is `PODIUM_GIT_FETCH_TIMEOUT`, `operation` is `snapshot` or `lineage_query`, and `depth` is the depth of the round that was running. The error envelope of the reingest response carries those `details`. A call that ends because the calling context ended earlier carries no such `details`.

A snapshot whose last ingested reference lies within the starting depth of the tip makes one fetch, and its memory and transfer depend on the content of those commits rather than on the length of the history. A last ingested reference further behind the tip, after a pause in ingest or a burst of commits, costs a deepening to that distance. A rewritten history is decided only by the complete history of the tracked ref, which arrives over several rounds. A depth greater than the length of the history returns the complete history, which holds every past version of the content in memory.

**Registry-assigned versions.** The table's rules apply to a skill whose version the registry assigns (§4.3.4):

- A revert to earlier bytes, including a revert across an interval in which the skill declared a version, is rejected under the table's rule, and `latest` (§4.7.6) keeps serving the newer row. A soft-deleted row counts, because it can be served again: restoring its layer (§8.4) serves again each row the layer's unregister soft-deleted and leaves soft-deleted each row **Removed artifacts** below soft-deleted before the unregister, while a returned package restores a row that rule soft-deleted. A layer registered again under its ID serves no version of its earlier skills, so until the purge removes the earlier rows, a cycle that ingests a version-less skill's unchanged bytes reuses the version of the soft-deleted row the layer contributed and restores that row as served, under the table's rule and **Removed artifacts** below.
- Two ingests never commit one registry-assigned version with different bytes. The ingest that finds the version taken, whether before or at commit, reads the stored rows again and applies the table's rule to them, so it reuses its layer's matching row, rejects the skill as duplicate content, or assigns a fresh N. An ingest that keeps finding a freshly assigned version taken reports `ingest.immutable_violation` for that artifact, and a later ingest assigns it.
- A purge (§8.4) that removes the row holding the highest N lets a later ingest assign that N again, and a purge that removes every row carrying rejected bytes lets a later ingest accept them. The accepted bytes carry a registry-assigned version other than the purged row's under the same content hash, and an MCP server content cache that holds the purged row's record reports the purged version for them (§6.5).
- Removing `ARTIFACT.md` from a skill that keeps its version in `metadata.version` changes the content hash (§4.7.6) and is rejected as `ingest.immutable_violation`. The author changes the version or drops the declaration.

**Layer CLI.**

```
podium layer register --id <id> --repo <git-url> --ref <ref> [--root <subpath>] [<trust flags>]
podium layer register --id <id> --local <path> [<trust flags>]
podium layer register --id <id> --repo <git-url> [--ref <ref>] [--root <subpath>] --trust-preset github-actions [--trust <mode>] [--trust-signer <issuer>=<identity>]...
podium layer update --id <id> [<trust flags>] [--clear-trust-requirements]
podium layer list
podium layer show <id> [--requirements]
podium layer reorder <id> [<id> ...]            # admin-defined layers (admin auth) or your own user-defined layers
podium layer unregister <id>
podium layer reingest <id> [--break-glass --justification <text>] [--reset-attestation-mark [--to-commit <sha>]]
podium layer watch <id> [--interval <duration>]
```

The trust flags set the §4.7.11 trust policy of the layer. `--trust <mode>` sets `trust_mode`, and `--trust-layer-root <root>` sets `trust_layer_root`. `--trust-signer <issuer>=<identity>`, which is repeatable and splits at its first `=`, names the signers of the requirement. `--trust-source-repository`, `--trust-source-owner`, `--trust-source-repository-id`, `--trust-source-owner-id`, `--trust-source-repository-ref`, `--trust-any-source`, `--trust-any-ref`, and `--trust-instance` set the matching member, `source_repository`, `source_repository_owner`, `source_repository_id`, `source_repository_owner_id`, `source_repository_ref`, `any_source`, `any_ref`, or `instance`, on every signer that `--trust-signer` names, and the command refuses them with exit code 2 when no `--trust-signer` is given. The command sends the requirement as the one entry of `trust_requirements`. On `podium layer update`, a requirement built from the flags replaces the stored requirement, and `--clear-trust-requirements` sends an empty `trust_requirements`, which the command refuses beside `--trust-signer`. A requirement with a `predicate_type` is written through the layer endpoints or a `registry.yaml` declaration.

**Trust preset.** `--trust-preset github-actions` on `podium layer register` resolves the policy that the workflow of `podium attest init` (§7.3.5) satisfies from the repository's record on GitHub, and sends it as an explicit `ref`, `trust_mode`, and `trust_requirements`, so the registry stores and reports the same members as for a policy written with the trust flags.

- *Repository.* The preset covers a `--repo` on the host `github.com`: `https://github.com/<owner>/<repo>`, optionally followed by `.git` or `/`, with no user information, port, query, fragment, or percent-escape, and the SSH forms `git@github.com:<owner>/<repo>` and `ssh://git@github.com/<owner>/<repo>`, each optionally followed by `.git`. The host compares without regard to letter case, and the owner and repository names hold only ASCII letters, digits, `.`, `_`, and `-`. For any other `--repo` the command sends no request, registers nothing, writes the explicit trust flags with a placeholder for each value, and exits 1, so the token below reaches no other host.
- *Request.* The command sends one `GET` request to `https://api.github.com/repos/<owner>/<repo>` and does not retry it. It sends the token in `GH_TOKEN`, or in `GITHUB_TOKEN` when `GH_TOKEN` is empty, as a bearer token when one is set. The request runs under the deadline `PODIUM_GITHUB_API_TIMEOUT` (§13.12). The command follows a redirect only to the scheme and host of the API, which is how the API answers a renamed repository's old name, and at most 5 of them. The record supplies the repository's numeric `id`, its owner's numeric `id`, `default_branch`, `visibility`, and `full_name`. A record that lacks an identifier, whose `full_name` is not `<owner>/<repo>` in the name form above, or whose `default_branch` is not one or more segments separated by `/`, each of ASCII letters, digits, `.`, `_`, and `-`, or that begins with `-` or holds `..`, counts as a failed request, with a message that names the member. The rule keeps every value the record supplies free of a character that a shell or YAML gives a meaning.
- *Resolved policy.* The mode is `require` and the ref is `podium/signed`. The requirement has one signer with the issuer `https://token.actions.githubusercontent.com` and the identity `https://github.com/<full_name>/.github/workflows/podium-attest.yml@refs/heads/<default_branch>`. Its source binding names `source_repository` as `https://github.com/<full_name>`, `source_repository_id` and `source_repository_owner_id` as the decimal identifiers from the record, and its ref binding names `source_repository_ref` as `refs/heads/<default_branch>`. A certificate matches all of them.
- *Explicit flags.* An explicit `--trust` replaces the mode, and `--ref` replaces the ref. Each `--trust-signer` replaces the issuer and the identity and keeps the preset's binding, which is the form for a shared workflow, so a certificate issued to another caller of the shared workflow, or to another branch of the layer's repository, is refused. `--trust-layer-root`, the binding flags, and `--trust-instance` beside the preset are a usage error, as are a preset other than `github-actions`, the preset without `--repo`, and a value of `PODIUM_GITHUB_API_TIMEOUT` that §13.12 does not admit. A usage error exits 2 and sends no request.
- *Refusals.* The command registers nothing, writes on standard error the reason and the explicit trust flags that state the preset's policy, with each value that holds a character outside ASCII letters, digits, and `@%+=:,./_-` written in single quotes under POSIX quoting, and exits 1 when the request fails or reaches its deadline, when the API answers with a status other than 200, when the record's `full_name` differs byte for byte from the `<owner>/<repo>` of `--repo`, which covers a renamed repository and a name in another letter case, and when the record's `visibility` is not `public`. For a renamed repository the message names the current name. For a private or internal repository the explicit flags carry `--trust-instance github`, because GitHub signs for such a repository with its own Sigstore instance, whose issuer and certificate source fields the preset does not assume.
- *Output.* Before it sends the registration, the command writes the resolved `ref`, `trust_mode`, and `trust_requirements` on standard error as a JSON object.

The preset resolves the identifiers once, from the repository name, when the layer is registered. After a rename, the operator registers the layer again under its ID with `--repo` naming the new name and the preset, which keeps the identifier members and rebuilds the identity and the name member.

`podium layer show <id>` reads `GET /v1/layers` and prints the layer object with that ID as indented JSON on standard output, including its trust policy with the members the registry derived. It exits 1 when the response holds no layer with that ID, which covers a layer the caller cannot read, and when the read fails. With `--requirements`, the command writes the layer's `trust_requirements` on standard output as a requirements file (§4.7.11) in place of the layer object, with the members the registry derived, so that `podium attest check --requirements` (§7.3.5) applies the bindings the registry applies. It exits 1 when the layer has no requirement. Without `--requirements`, the command writes on standard error, beside the layer object, the next step for a layer whose `attestation_status` is neither empty nor `ok`, keyed by the status and the `constraint` of `attestation_details` (§4.7.11), the number of artifacts the last cycle dropped when `attestation_dropped` is above zero, and, for a layer whose `trust_mode` is `none` and that holds a record, that no cycle updates the record in that mode. `podium layer show` and `podium layer list` write each character of the categories Cc, Cf, Zl, and Zp in the layer objects they print as a `\u` escape.

`podium layer reingest <id> --reset-attestation-mark` applies the §4.7.11 mark reset in the write that claims the layer for the reingest, and `--to-commit <sha>` names the commit the reset records. The request body of `POST /v1/layers/reingest` carries them as the boolean `reset_attestation_mark` and the string `to_commit`. A `to_commit` without `reset_attestation_mark`, a `to_commit` for a layer whose source provider answers no lineage query, one longer than 128 bytes, and one that is not a full hexadecimal commit name of 40 or 64 digits are refused with `registry.invalid_argument` before the cycle claims the layer. The reset needs the layer write authorization of a reingest. A registry that runs no ingest pipeline for the endpoint, which records a reingest as queued, refuses a reset request with `registry.invalid_argument` rather than record a reset it cannot apply.

`podium attest` (§7.3.5) writes the subjects that an author attestation of a layer signs. `podium attest import` copies signed bundles into the layer's attestation directory, and `podium attest check` compares that directory with the layer. `podium attest init` writes a GitHub Actions workflow that runs them and signs the layer.

`podium layer register` returns the webhook URL and HMAC secret to register on the source repo. On a multi-tenant registry, the URL carries the layer's tenant ID, because a delivery carries no caller organization from which §6.3.1 could select the tenant. A delivery naming a tenant that is not provisioned and active is refused as naming no layer. Registering a Git source without configuring the webhook leaves the layer at its initial commit until the first manual reingest.

**The layer object.** The layer-management endpoints that return a layer return it as the object `{id, source_type, repo, ref, root, local_path, order, user_defined, owner, public, organization, groups, users, git_provider, force_push_policy, trust_mode, trust_requirements, trust_layer_root, attestation_mark, attested_commit, attestation_status, attestation_details, attestation_dropped, attestation_checked_at, last_ingested_at, last_ingested_ref, created_at, deleted_at, repo_credential}`, under §7.2.1. `force_push_policy` is carried by a layer that sets one and is omitted by a layer that does not, `last_ingested_at` is carried once the layer has completed an ingest and is omitted before that, and `repo_credential` is carried by a layer to which the repository credential members apply on an update and is omitted by every other layer, under the rule on setting, replacing, and removing a repository credential below. Every other member is carried on every layer. `trust_mode`, `trust_requirements`, and `trust_layer_root` are the §4.7.11 trust policy, and `trust_requirements` is `null` on a layer with no requirement. `attestation_mark`, `attested_commit`, `attestation_status`, `attestation_details`, `attestation_dropped`, and `attestation_checked_at` are the read-only §4.7.11 attestation record, each omitted while it holds no value. A register or update body that carries one of them changes nothing, because only an ingest cycle, the mark reset, and the §13.4 migration copy set the record. `POST /v1/layers` and `POST|PUT /v1/layers/update` return it under `layer`; a `git` registration and an update that requests a secret rotation carry `webhook_url` and `webhook_secret` beside it, and a `local` registration and an update that requests no rotation carry neither. `GET /v1/layers` and `POST /v1/layers/reorder` return an array of it under `layers`. `created_at` is the layer's registration time. `deleted_at` reports the §8.4 soft-delete tombstone and is null on a layer that carries none, so a reader computes the remaining recovery window from it.

The layer object never carries the layer's inbound webhook HMAC secret under any name. That credential is returned once, in the `webhook_secret` field of the registration response and of an update that requests a rotation; the layer read is not admin-gated, and the visibility rule narrows which layers it returns rather than which fields each layer carries. The layer object also carries no tenant identifier, under §7.2.1: the layer-management endpoints serve the one tenant §6.3.1 selects for the request, so the value would be constant across every record of a response and would republish the registry's stored tenant identifier on a read that is not admin-gated.

**Unapplied-visibility warning.** A registry started in public mode (§13.10), and one started with no request-time identity verifier (§4.6, No-identity bypass), applies no layer visibility, because it verifies no caller. On such a registry, a successful `register` or `update` response whose layer sets no `public` grant, and a successful `restore` response whose restored layer sets none, carries a `warnings` member beside its other members: an array of strings, each a message for the operator. The message names the layer and its declared visibility, writing each `groups` and `users` entry as a double-quoted string, and states that the registry applies no layer visibility, so every caller sees the layer. On a registry with no request-time verifier that is not in public mode, the message states that the registry verifies no caller, that every caller can also update or unregister the layer, because every caller that reaches a successful write there passes the admin arm of the layer write authorization rule below, and that the declaration takes effect once an identity provider is configured. On a registry in public mode, which refuses an identity provider (`config.public_mode_with_idp`) and admits a write only with the operator token below, the message states that the registry runs in public mode and that the declaration takes effect once public mode is turned off and an identity provider is configured. For a layer that sets no visibility field, which a registration stores under a `private` default (§13.12), the message names the layer as private and states that the private declaration applies on those same terms. A user-defined layer's implicit `users: [<owner>]` is a declaration under this rule, so its registration carries the warning on such a registry. The member is omitted from every other response, including every response of a registry that wires a request-time verifier and every response whose layer sets `public: true`. The warning changes neither what the request stores nor the status that answers it. `podium layer register`, `podium layer update`, and `podium layer restore` write each warning to standard error on its own line prefixed `warning: `, and keep the response body on standard output. The web UI shows each warning in the outcome of the registration, the update, and the restore that returned it.

**Repository credentials.** A `git` layer whose `repo` is a URL with the scheme `http` or `https` takes its repository credential, a username and a token, through the `repo_username` and `repo_token` members of the registration and update bodies, apart from `repo`, under the rule on setting, replacing, and removing a repository credential below. The registered value of a `git` layer is the `repo` its registration carries, with the credential that registration carries held as the URL userinfo of that value, `<username>:<token>` percent-encoded and followed by `@` after the first `://`, so that the remote receives the username and the token exactly as sent. Where the re-registration rule below applies, the registered value is the stored one. A `repo` with another scheme may carry userinfo of its own, such as the login name in `ssh://git@git.acme.com/acme/x.git`, and that userinfo is part of the registered value. A layer registered while a registration accepted a credential inside `repo` holds that credential as the URL userinfo of its registered value, and the rule below replaces and removes it on the same terms as one set through the members. The ingest clones with the registered value. Where the registered value parses as a URL with a non-empty scheme and with userinfo, an empty userinfo included, and is not a value this paragraph reports as `[redacted]`, the SQLite and Postgres metadata stores write the userinfo apart from the remainder of the value, and the registry joins the two, byte for byte, to obtain the registered value. Those stores write every other `repo` whole, and a `repo` a store holds whole is read as held. In this section the stored `repo` is the registered value, in whichever form the store holds it. Every response that carries the layer object reports a `repo` that is written as a URL with a scheme with its userinfo removed, for every caller, the layer's owner and a tenant admin included. A `repo` that is not written as a URL with a scheme, which covers the scp-like form `git@github.com:acme/x.git` and a filesystem path, is reported as stored. A `repo` written with a scheme that does not parse as a URL, and an `http` or `https` `repo` that carries `@` after its host, is reported as the fixed string `[redacted]`, because the registry cannot tell which part of such a value is a credential. The message the built-in `git` source reports for a failed clone carries no URL userinfo, so the `ingest.source_unreachable` response (§6.10) and the failed-ingest notification (§9.1) for that failure carry none. For a `repo` that is reported as `[redacted]`, that message is a fixed text that carries no part of the underlying error, because the underlying error can quote the `repo` in a form from which a credential cannot be removed. An update does not change the remote: it changes the stored credential alone, under the rule below. A registration replaces the stored `repo` with its registered value, subject to the re-registration rule below.

**Setting, replacing, and removing a repository credential.** The registration and update bodies carry the string members `repo_username` and `repo_token` and the boolean member `clear_repo_credential`. A request carries `repo_token` when that member is a non-empty string, carries `clear_repo_credential` when that member is true, and carries `repo_username` when that member is present, and a `repo_username` carrying JSON `null` is the empty string. `repo_token` holds the token, or the password where the remote issues a password, and `repo_username` holds the username. The registry takes both exactly as sent, with no trimming, defaulting, or case folding, and it supplies no default username. The members apply to a `git` source whose `repo` is a URL with the scheme `http` or `https` that the paragraph above does not report as `[redacted]`: on a registration, the source type and the `repo` the registration carries, and on an update, the stored source type and the stored `repo`. A request that carries `repo_token`, a non-empty `repo_username`, or `clear_repo_credential` against any other source or `repo` is refused with `400 registry.invalid_argument` (§6.10), with a message naming the member. A request is refused on the same code, with a message naming the member, when its `repo_username` contains `:`, `/`, `"`, a space, or a control character, when its `repo_token` contains a control character, when it carries a non-empty `repo_username` and no `repo_token`, and when it carries both `repo_token` and `clear_repo_credential`. A registration whose `repo` is a URL with the scheme `http` or `https` that carries userinfo, an empty userinfo included, or is a value the paragraph above reports as `[redacted]`, is refused, whatever its source type, with `400 registry.invalid_argument` carrying `details.constraint: "url_credential"`, with a message that carries no part of the `repo`. Where the `repo` has the scheme `http` or `https`, the message names `repo_username` and `repo_token`. Otherwise it states that the `repo` does not parse as a URL. The message of every refusal under this rule carries no part of the username, the token, or the `repo`.

A registration that carries `repo_token` stores the credential it carries, and an omitted or empty `repo_username` on it is an empty username. A registration that carries `clear_repo_credential`, and a registration that carries neither member and is not kept under the re-registration rule below, stores no credential. An update that carries `repo_token` sets the stored credential to the one it carries, replacing any credential stored before. Its new registered value is the stored registered value with its userinfo and the `@` that ends it removed, byte for byte, and the new credential held as the paragraph above states. On such an update a `repo_username` the request carries, the empty string included, sets the username, and an omitted `repo_username` keeps the username of the stored credential where that credential is written as `<username>:<token>` and is an empty username otherwise. Such an update that omits `repo_username` is refused with `400 registry.invalid_argument`, with a message naming `repo_username`, when the username it would keep contains a character this rule refuses in `repo_username`, which a credential an earlier release accepted inside `repo` can hold. An update that carries `clear_repo_credential` stores the stored registered value with its userinfo and that `@` removed, and an update that carries neither member keeps the stored credential. Neither member is returned in any response, recorded in any §8.1 event, or written to any log line, and the layer object carries no member that holds either. The layer object carries the boolean member `repo_credential` on a layer to which the members apply on an update, as this rule states, and omits it on every other layer. Where it is carried, it reports whether a repository credential is stored and carries no part of it: it is true when the stored `repo` carries userinfo, an empty userinfo included, and false otherwise. It is read from the stored `repo` in whichever form the store holds it, so a credential an earlier release accepted inside `repo` is reported on the same terms as one set through the members. It is true exactly when an update that carries `clear_repo_credential` would change the stored `repo`. On a registration, the refusals of this rule are evaluated with the checks on the request's own `force_push_policy` and `git_provider`, before the stored layer is read and before the layer write authorization rule of this section, so a registration this rule refuses reads no stored layer. On an update, they are evaluated after the layer write authorization rule, the local-source authorization rule, and the immutable visibility rule of this section, and before any field of the patch is applied or a webhook-secret rotation is performed. A request this rule refuses writes nothing, mints no webhook secret, and records no §8.1 event. A layer declared in the registry configuration takes its credential from its declaration, under "Declared repository credentials" below.

**Re-registration with a reported `repo`.** A `register` request is kept to the stored remote when each of the following holds. Its ID names a layer that exists in the tenant, and a layer that is soft-deleted and still inside its §8.4 recovery window is a layer that exists for this rule. That layer's stored source type is `git`, and so is the request's. The stored `repo` is a URL with the scheme `http` or `https` that carries userinfo, an empty userinfo included, or is a value the repository credentials rule above reports as `[redacted]`. The request's `repo` equals the value a read reports for the stored `repo`; the comparison is exact, byte for byte, and a reported `[redacted]` is compared on the same terms. The registration resolves, under the class resolution of this section, to the stored layer's class and, where that class is user-defined, to its stored owner. The request carries neither `repo_token` nor `clear_repo_credential`. A kept registration stores the stored registered value, its credential included, in place of the reported value it carries. A registration that carries the reported value and no `repo_token` and resolves to another class, or, where that class is user-defined, to another owner, stores the `repo` it carries with no credential, so a stored credential is never carried to a layer of another class or to a user-defined layer of another owner. A registration whose `repo` differs from the reported value, which covers a different remote, stores the `repo` it carries with the credential it carries and no other, so a stored credential is never presented to another remote. A kept registration is otherwise a full replacement: it applies every other field it carries, resets the layer's order, its registration time, and its ingest history, and mints a new inbound webhook secret. The rule is evaluated after the layer write authorization rule, the local-source authorization rule, the admin-only registration fields rule, and the class and owner resolution of this section, and before the user-defined layer cap is counted and before a webhook secret is minted. A registration whose `repo` the rule on setting, replacing, and removing a repository credential refuses is refused before this rule is evaluated, which covers a reported value that itself carries `@` after its host. The rule applies to the `register` operation alone. The write the registry makes at each start for a layer declared in the registry configuration is outside the rule.

**User-defined layers.** Authenticated users register their own layers via `podium layer register`. Each user-defined layer has implicit visibility `users: [<registrant>]`. Default cap: 3 user-defined layers per identity, configurable per tenant. Use `podium layer reorder` to change order.

**Layer write authorization.** The layer write operations `register`, `unregister`, `update`, `restore`, `reorder`, and `reingest` are gated. On a stored layer that is user-defined, the operation is authorized to that layer's stored owner or to a tenant admin holding the §4.7.2 admin role. On a stored layer that is admin-defined, the operation is authorized to a tenant admin alone, whatever that layer's stored owner field names, because an admin-defined layer's owner is supplied by the requesting caller and names no authorized subject. On `register` the gate applies when the request's ID names a layer that already exists in the tenant, and the arm taken is decided by the stored layer's class and stored owner rather than by anything in the request body; a layer that is soft-deleted and still inside its §8.4 recovery window is a layer that exists for this rule. A `register` whose ID names no stored layer is authorized to a caller the admin arm admits or to a caller who resolves a verified subject, and where that registration resolves to a user-defined layer and a subject resolves, the stored owner is that subject. A caller authorized by neither arm is refused with `403 auth.forbidden` (§6.10), whether that caller resolves a different subject or resolves none at all. On `reorder`, a caller whose credential fails verification under the configured identity provider's rule (§6.3.2, §6.3.3) is refused with that failure's own §6.10 envelope before the arms are evaluated, so on that operation `auth.forbidden` reports a caller the registry verified and did not authorize. The remaining write operations raise no authentication error of their own and refuse such a caller with `403 auth.forbidden` on the arms above. The comparison runs against the verified subject rather than against a client-supplied field, and a tenant admin remains able to act on any layer in the tenant. A registry started with no identity provider configured authenticates no caller, so no caller can hold the admin role or resolve as an owner and the layer write endpoints admit the request there. A registry started in public mode (§13.10) authenticates no caller either, and the operator token rule below decides its admin arm. Configuring an identity provider makes the gate live, whether or not the registry verifies callers itself.

**Operator token in public mode.** A registry started in public mode (§13.10) authenticates no caller, and it can be reachable beyond the local machine, so its admin arm admits a request only when `PODIUM_OPERATOR_TOKEN` (§13.12) is set and the request carries the same value in the `X-Podium-Operator-Token` header, compared in constant time. The rule decides the admin arm of the layer write authorization rule, the local-source authorization rule, and the admin-only registration fields rule of this section, and the admin check of erasure (§8.5). A request that carries the token is admitted on that arm as a tenant admin is. No request resolves a verified subject on such a registry, so a layer write operation or an erasure request without the token is authorized on no arm and is refused with `403 auth.forbidden` (§6.10) with no `details.constraint`, and every such request is refused while the variable is unset. The refusal is evaluated after the read-only refusal (§13.2.1) and the no-data tenant refusal of Tenant selection below, and before the request body is read and before any stored layer is read, so it takes precedence over every other refusal of those operations and discloses nothing about the stored layers. The rule leaves `list` unchanged: Layer read visibility below returns the whole list to every caller on such a registry. An inbound webhook delivery carries the per-layer secret and no operator token, so on such a registry a webhook-triggered reingest of a layer that names a filesystem path is refused under the local-source authorization rule, as on a registry that authenticates its callers.

**Layer read visibility.** The layer read operation `list` returns, on both its live and its soft-deleted arm, the tenant's whole layer list to a caller holding the §4.7.2 admin role, and to every caller on a registry started with no identity provider configured or one started in public mode (§13.10), which authenticates no caller, subject to the Tenant selection rule on a multi-tenant registry. To any other authenticated caller it returns the layers that caller can see under §4.6, which includes that caller's own user-defined layers through their implicit `users: [<registrant>]` visibility. A caller whose credential fails verification under the configured identity provider's rule (§6.3.2, §6.3.3) is refused before any layer is read, with the §6.10 envelope that verification failure carries on every other route that verifies the same credential: `auth.token_expired`, `auth.untrusted_token`, or `auth.untrusted_runtime`. A request the provider resolves as anonymous rather than as a failure is not refused on this ground, which under `oidc-jwt` includes a request carrying no credential and one arriving while the issuer JWKS is unreachable; such a caller resolves no verified subject and the read returns it no layers. A `reorder` response reports the same set the list read would report for that caller. A layer the rule withholds is absent from the response rather than refused, so the read discloses no layer identifier, source location, owner subject, or visibility declaration for it, on the same footing as §4.5.5's rule that a path reachable only under `unlisted: true` is not detectable through enumeration probing. A narrowed listing is reported through no §6.10 error code.

**Tenant selection.** On a multi-tenant registry, each layer-management operation acts in the tenant §6.3.1 selects for the request. The §4.7.2 admin check, the layer list it reads and writes, the user-defined layer cap, and the tenant §7.6 records for the change event the operation publishes all use that tenant. A request that §6.3.1 resolves to no tenant acts in the no-data tenant (§13.12), which holds no layers. `list` returns it no layers, and a write operation is refused with `403 auth.forbidden` before any layer is read. This refusal takes precedence over the whole-list rule of Layer read visibility, over the admin bypass on a registry started with no identity provider configured, and over the operator token rule on a registry started in public mode. The credential-failure refusals this section states for `list` and `reorder` take precedence over this refusal.

**Patch semantics on the update body.** `POST|PUT /v1/layers/update` applies a partial patch. On the visibility members `public`, `organization`, `groups`, and `users`, a member the body carries is applied and a member it omits keeps the layer's stored value, so `"public": false` withdraws the public axis, `"organization": false` withdraws the organization axis, and `"groups": []` and `"users": []` empty those lists. A member carrying JSON `null` is the empty value for that member and withdraws on the same terms, because the layer object reports an empty list as `null` and a client returning a layer object it read carries that value. This is what makes a visibility grant reversible: a grant applied through this endpoint or through a registration is withdrawn through this endpoint, without unregistering the layer and losing its order, its registration time, its ingest history, and its inbound webhook secret. Withdrawing every member leaves the layer's stored record setting no visibility field, and §4.6 states what that record means to the visibility evaluator and where a bypass overrides it. On the remaining members the patch semantics are unchanged: a non-empty `ref`, `root`, `local_path`, `owner`, `git_provider`, or `force_push_policy` replaces the stored value and an empty one leaves it, and `id` and `source_type` are immutable. `repo_token`, `repo_username`, and `clear_repo_credential` apply as the rule on setting, replacing, and removing a repository credential states. On the trust policy members `trust_mode`, `trust_requirements`, and `trust_layer_root`, a member the body carries is applied and a member it omits keeps the stored value, so `"trust_mode": ""` returns the layer to `PODIUM_LAYER_TRUST_DEFAULT`, and `"trust_requirements": []` or `null` removes the requirement. `trust_mode` and `trust_layer_root` carrying JSON `null` are refused with `400 registry.invalid_argument`, because the layer object reports both as strings and a null is no value either member holds. A layer declared in the registry configuration is re-seeded from that declaration at each start, visibility included, so a withdrawal applied to a declared layer over this endpoint reverts at the registry's next start; the declaration is the place to withdraw it durably.

**The layer lifecycle event follows what the write changed.** A `register`, `unregister`, `update`, or `restore` that changes the layer's stored record records its §8.1 event, and one that stores nothing records none, so an operation whose every field restates what the layer already holds is answered with the operation's own success status and writes no audit record. On those per-layer operations the event type resolves from the layer's class: an admin-defined layer records `layer.config_changed` and a user-defined layer records `layer.user_registered`, which is what §8.1 distinguishes. A `reorder` records one `layer.config_changed` naming the reordered identifiers, whatever the class of the layers it names, because the precedence sequence it changes is a property of the tenant's layer list rather than of any one layer. A `reorder` writes a fresh order value for every layer it names whatever the result, so the stored integers are not what its event follows; it records that event where the resulting precedence sequence differs from the one the tenant held, and records none where the two sequences are the same. A `layer.config_changed` reaches the §7.6 change-event stream where the change can alter what a profile resolves, which is a change to the layer's visibility, its order, or its source location, on the delivery terms §7.6 states, which include a subscriber that could see the layer before the change. A webhook-secret rotation, a change to the stored repository credential that leaves the reported `repo` unchanged, a `force_push_policy` change, a `git_provider` change, and a trust policy change record their audit event and reach no watcher, because a watcher's re-resolve reads none of those fields and a wake on them re-materializes every watched tree in the tenant for a change no tree can observe.

**Local-source authorization.** Registering a layer whose source type is `local` or whose registration names a filesystem path on the registry host, patching a stored layer's filesystem path, restoring a stored layer that names one, and reingesting one are authorized to a tenant admin holding the §4.7.2 admin role. A registry started with no identity provider configured authenticates no caller, so no caller can hold the admin role and these operations are admitted there, on the same reading the layer write authorization rule above states for its own arms. On a registry started in public mode (§13.10), the operator token rule above decides the admin arm. Any other caller is refused with `403 auth.forbidden` (§6.10) carrying `details.constraint: "local_source"`, and the refusal names no filesystem path. The rule applies to a user-defined and to an admin-defined layer alike, and it is evaluated on each of those operations rather than against the stored layer list, so a layer stored before this rule was in force is refused at its next such operation rather than at startup. An inbound webhook delivery triggers a reingest and is governed by this rule on the same arm. The delivery carries the per-layer secret rather than a caller the registry can place on the admin arm, so on a registry that authenticates its callers, and on one started in public mode, a webhook-triggered reingest of a layer that names a filesystem path is refused; on a registry started with no identity provider configured, the layer endpoints admit the request there as above. The operations `unregister` and `reorder` name no filesystem path and re-read none, so the rule does not reach them. A `git` source whose repository string names a network endpoint is fetched through a network transport and yields tree objects rather than host files, so the rule does not reach it. A `git` source is placed on this rule's arm by its repository string alone: the Git transport reads the repository string, the ref, and the root, so a filesystem path stored beside a `git` source is never read and does not place a restore, a reingest, or a webhook-triggered reingest on the arm. A patch is classified on the fields it carries, so a patch naming a filesystem path is on the arm whatever the stored layer's source type. A `git` source whose repository string resolves to the Git file transport names a repository path on the registry host and is governed by this rule on the same arm, and a repository string the registry cannot place as a network endpoint is treated as naming a host path.

**Local-source ingest confinement.** Whichever caller declared it, an ingest that reads a layer's configured filesystem path as a directory reads only within the directory that path resolves to. A path that leaves that directory, including one reached through a symbolic link stored inside it, is not read. A read the ingest requires and cannot satisfy fails that layer's ingest, which reports the layer as unreachable (`ingest.source_unreachable`, §6.10). No artifact and no bundled resource from that cycle is accepted, so the artifacts served before the refusal stay in place until the layer is restructured. A `DOMAIN.md` the refused cycle read before the failing read is persisted, because the domain composition is committed ahead of the artifact walk, and it emits its §8.1 `domain.published` event only where that `DOMAIN.md` was added or changed since the previous ingest, so a cycle the confinement refuses repeatedly over an unchanged domain emits no further event. A relative symbolic link that resolves within the directory is read. A symbolic link whose target is an absolute path is not read, whatever that target names, because an absolute target names a location from outside the directory the confinement bounds. The confinement binds every deployment mode (§13.11), including a layer the operator declares in the registry's own configuration, and it is not configurable. A `git` source whose repository string resolves to the Git file transport is fetched through that transport rather than read as a directory, so this confinement is not engaged on that arm and the local-source authorization rule above is the control that governs it.

**Admin-only registration fields.** A `register` request carries fields that only a tenant admin's registration is read for: `owner`, `public`, `organization`, `groups`, and `users`. A caller the §4.7.2 admin arm does not admit registers a user-defined layer whose owner is that caller's verified subject and whose visibility is the implicit `users: [<registrant>]`, so a request from such a caller that asserts any of those fields is refused with `403 auth.forbidden` (§6.10) carrying `details.constraint: "admin_only_fields"`, rather than having the assertion discarded and answered `201`. The refusal names the asserted fields in its message. A field is asserted by its value rather than by its presence: `public` or `organization` set to true, a non-empty `groups` or `users`, and an `owner` that names a subject other than the caller's own. A field carrying a false boolean, an empty array, or an empty string asserts nothing, and an `owner` naming the caller's own subject asserts nothing, because it names what the rule above already stores. A registration that asserts none of them is unaffected, which is the invocation §7.3.1 and §14.9 document, and the class resolution above continues to resolve it, including a request that names the registration class explicitly. The rule is evaluated on the same arm as the layer write authorization rule above, so it reaches a re-registration of a stored layer the caller owns on the same terms, and a registry started with no identity provider configured authenticates no caller and admits every caller on the admin arm, so the rule refuses nothing there. On a registry started in public mode (§13.10), a registration without the operator token is refused under the operator token rule above before this rule is evaluated. Where a registration is on both this rule's arm and the local-source authorization rule's arm, the local-source refusal is the one returned.

**Immutable visibility on a user-defined layer.** §4.6 fixes a user-defined layer's owner and its implicit `users: [<owner>]` visibility at registration, so an `update` request against a stored layer of that class asserting `owner`, `public`, `organization`, `groups`, or `users` is refused with `400 registry.invalid_argument` (§6.10) carrying `details.constraint: "immutable_visibility"`, rather than having the assertion discarded and answered `200`. The refusal names the asserted fields in its message. A field is asserted by the value the patch would store rather than by its presence in the body, and a value that differs from what the layer stores is what asserts it: `public` or `organization` set to true, a non-empty `groups`, a `users` differing from the layer's stored `users`, and an `owner` naming a subject other than the layer's stored owner. A member whose applied value would equal the stored one asserts nothing, whether it is absent, false, empty, null, or a restatement, so a client that reads the layer object and returns it unchanged is admitted. Emptying a stored `users` differs from the stored value and is therefore asserted and refused, because that list is the class's implicit visibility and emptying it would leave the layer's stored record setting no visibility field, which §4.6 states reaches no caller's composed view including its own owner's, and which §4.6 fixes against on the same footing as widening it. The comparison against a stored value is exact, element for element and byte for byte, so a value differing from the stored one only in element order or in surrounding whitespace is an assertion and is refused. The rule reads the stored layer's class rather than the requesting caller, so it binds every caller the layer write authorization rule admits, a tenant admin included, and a registry started with no identity provider configured and one started in public mode (§13.10) refuse on the same terms; this is what distinguishes it from the layer write, local-source, and admin-only registration fields rules, each of which admits every caller there. The §4.7.2 admin role overrides visibility on the read side for diagnostics and writes no layer's stored declaration. The rule is evaluated before any field of the patch is applied, before a requested webhook-secret rotation is performed, and before the layer is written, so a refused request leaves the stored configuration unchanged, mints no credential, applies no other field the same patch carries, and emits no §8.1 event. A tenant admin who needs a user's layer visible more widely re-registers its ID through `register` as an admin-defined layer, which the layer write authorization rule authorizes to an admin on a stored user-defined layer and which replaces the stored record with one of a class whose visibility an admin declares; that re-registration resets the layer's order, its registration time, and its ingest history, and mints a new inbound webhook secret for a `git` source. On a stored layer that is admin-defined these fields remain patchable and the rule does not reach it. The rule is evaluated after the layer write authorization rule and after the local-source authorization rule above, so a request either of those refuses keeps its own envelope.

**Visibility entries.** A `register` or `update` request that carries a `groups` or `users` entry §4.6 does not admit, which is an empty string or one that contains a control character, is refused with `400 registry.invalid_argument` (§6.10), with a message that names the member and the entry's position. A request whose `owner` is non-empty and contains a control character is refused on the same terms, because a user-defined layer stores its owner as its `users` entry. A member carrying JSON `null` or an empty array carries no entry. A registration whose owner or `users` entry the registry resolves from the caller's identity, which is a user-defined layer's owner and its implicit `users: [<registrant>]` and the `users` entry `PODIUM_DEFAULT_LAYER_VISIBILITY=users` (§13.12) stores, is refused on the same terms when that value contains a control character, after the class resolution and the user-defined layer cap and before the layer is written, with a message stating that the registrant's identity cannot be stored as a visibility entry. On a registration the refusal of a `groups` or `users` entry or an `owner` the request carries is evaluated after the rule on setting, replacing, and removing a repository credential, before the stored layer is read, and before the layer write authorization rule. On an update that refusal is evaluated after the immutable visibility rule and before the rule on setting, replacing, and removing a repository credential. A request this rule refuses writes nothing, mints no webhook secret, and records no §8.1 event.

**Layer trust policy.** A `register` or `update` request whose trust policy breaks a §4.7.11 policy rule is refused with `400 registry.invalid_argument` (§6.10), with a message that names the member and the rule.

The trust policy members of a `register` or `update` body are matched by name without regard to letter case, on both operations, so `Trust_Mode` is `trust_mode`. A body that carries one member under two spellings is refused, and so is a body member that is none of the three and whose name, with letters folded to lower case and each `-` read as `_`, begins with `trust`, such as `trust_mod` or `trust-mode`. The refusal is `400 registry.invalid_argument` with a message that names the member, so a misspelled policy member is never dropped without an error. Every other member a body does not define is ignored, as before, so a client that returns a layer object it read is admitted.

The trust policy of a layer declared in the registry config is set in the declaration. A `register` or `update` request for the ID of a declared layer whose trust policy members would change the stored policy is refused with `400 registry.invalid_argument`, with a message stating that the layer's trust policy is set in `registry.yaml`, because the next start would replace the requested policy with the declared one. The comparison is the one the layer lifecycle event reads, in which a signer that names `public-good` equals one that names no instance, and it reads the policy after the source binding is derived, so a request that restates the stored policy, such as a layer object the client read, is admitted. A registration under a declared ID that carries no trust member keeps the declared policy, which is checked against the registration's `source_type` under the §4.7.11 policy rules. Such a registration that changes the layer's `source_type` or `repo` while the declared policy holds a requirement is refused with `400 registry.invalid_argument`, because a source binding the registry derived from the declared repository cannot be told apart from one the declaration names. On a registration the policy is the one the request carries, read against the request's `source_type` and `repo`. For a layer that is not declared it is evaluated with the checks on the request's own fields, after the visibility entry rule and before the stored layer is read; for a declared layer, whose stored policy the rule above reads, it is evaluated after the layer write authorization rule and before the layer is written. On an update that carries one of the trust policy members, the policy is the one the patch produces from the stored layer, read against the stored `source_type` and `repo`, and it is evaluated after the visibility entry rule and before the rule on setting, replacing, and removing a repository credential. The registry derives the §4.7.11 source binding before it evaluates the rules, from the `repo` the request carries on a registration and from the stored `repo` on an update, and it derives it only for the signers the request carries. An update that carries none of the trust policy members does not evaluate the stored policy, so a policy that a later configuration makes invalid, such as one whose signer names an instance removed from `registry.yaml`, does not refuse an update of another member. A request this rule refuses writes nothing, mints no webhook secret, and records no §8.1 event. A `reorder`, a `restore`, and an update that carries no trust policy member keep the trust policy the layer stores, and `podium admin migrate-to-standard` copies it. A registration under the ID of a stored layer replaces the policy with the one the request carries, as it replaces the layer's other members. A start re-seeds a declared layer's policy from its declaration and keeps the policy that a `--layer-path` layer stores. A layer's trust policy is set by the operations on its class under the layer write authorization rule above, so the policy of an admin-defined layer is changed by a tenant admin, and the policy of a user-defined layer by its owner or a tenant admin.

A layer declared in the registry config names its trust policy in the declaration's `trust_mode`, `trust_requirements`, and `trust_layer_root` keys. The registry re-applies the declaration at each start, and a declared policy that breaks a §4.7.11 policy rule aborts the start with `config.invalid_layer_trust`, in an error that names the layer and the rule. A declared requirement or signer that holds a key of another name aborts the start in the same way, whether the requirement or signer is written in place or reached through a YAML alias, and so does a key of a layer entry that is none of the three and whose name, with letters folded to lower case and each `-` read as `_`, begins with `trust`, including a key that the entry takes through a YAML merge key (`<<`). A layer entry whose merge keys nest more than 16 deep aborts the start in the same way. A declared policy that only `PODIUM_LAYER_TRUST_DEFAULT` leaves with no requirement aborts nothing, and the start logs it (§4.7.11).

**Git provider selection.** A `git` layer names the §9.1 `GitProvider` whose signature scheme verifies its inbound webhook deliveries, through the `git_provider` field of the registration and update bodies. The value is one the registry has registered; a value it does not carry is refused with `400 registry.invalid_argument` naming the field. A registration that omits it, and a layer stored before this field existed, resolve to `github`, which is the default the registry applied to every layer before the field was accepted. The field applies to a `git` source alone, and a registration that sets it on a `local` source is refused on the same code.

A layer declared in the registry config, which §4.6 defines as the admin-defined layer list, names its provider in the declaration's git source block instead, because the registry re-applies every declared entry at each start and the declaration is authoritative for the fields it carries. A declared provider the registry has not registered aborts startup with an error naming the layer and the value, on the same terms as an invalid declared force-push policy.

**Declared repository credentials.** A declared `git` layer names its repository credential in the `username` and `token` keys of its git source block. The keys follow the rules this section states for `repo_username` and `repo_token`, and they take the username and the token as the provider issues them, without percent-encoding. A secret value uses `${ENV_VAR}` interpolation (§13.12). A declaration sets a key when its `username` is non-empty or its `token` key is present. A declaration that sets neither key is written with its `repo` exactly as declared, whatever that `repo` holds, so a credential in the userinfo of a declared `repo` is presented to the remote and held under the repository credentials rule above. Where the credential members would apply to such a `repo` on a `git` layer and it carries userinfo, an empty userinfo included, each start logs a line that names the layer and the `username` and `token` keys and carries no part of the `repo` or the credential. Startup aborts, with an error that names the layer and the offending key and carries no part of the `repo` or the credential, for a declaration that sets a key on a `repo` to which the credential members do not apply, that sets a key on a `repo` that carries userinfo of its own, an empty userinfo included, that sets `username` without a non-empty `token`, whose `token` key is present with an empty or null value, which is what an unset interpolated variable yields, or whose `username` or `token` holds a character the rule on setting, replacing, and removing a repository credential refuses. Each start writes the credential the declaration carries, in its keys or in the userinfo of its `repo`, or no credential where it carries none, so a credential set or removed over the update endpoint for a declared layer reverts at the registry's next start, and the declaration is the place to set, rotate, or remove it.

**Errors.** Lint failures (`ingest.lint_failed`), webhook signature failures (`ingest.webhook_invalid`), same-version content conflicts (`ingest.immutable_violation`), cross-layer collisions (`ingest.collision`, §4.6), freeze-window blocks (`ingest.frozen`), quota exhaustion (`quota.*`, including the user-defined-layer cap), source unreachable (`ingest.source_unreachable`), signing failures of a configured signer (`ingest.sign_failed`), the §4.7.11 attestation refusals of a cycle under `require` and of a cycle whose trust policy is invalid (`ingest.attestation_missing`, `ingest.attestation_mismatch`, `ingest.attestation_stale`, `ingest.attestation_invalid`, `ingest.attestation_root_stale`, and `ingest.attestation_policy_invalid`, each answered with `422` and the refusal's `details`), admin-only operations attempted by a non-admin, and layer writes attempted by a caller whom the layer write authorization rule above authorizes on neither arm (`auth.forbidden`), which on a registry in public mode covers every layer write that does not carry the operator token (`auth.forbidden`, with no `details.constraint`), and a registration, a filesystem-path patch, a restore, or a reingest of a layer that names a filesystem path on the registry host attempted by a caller the local-source authorization rule above does not authorize (`auth.forbidden`, carrying `details.constraint: "local_source"`), and a registration asserting an admin-only registration field attempted by a caller the admin-only registration fields rule above does not admit (`auth.forbidden`, carrying `details.constraint: "admin_only_fields"`), and an update asserting an owner or a visibility field against a stored user-defined layer, which the immutable visibility rule above refuses (`registry.invalid_argument`, carrying `details.constraint: "immutable_visibility"`), and a registration whose `repo` is a URL with the scheme `http` or `https` that carries userinfo, an empty userinfo included, or is a value reported as `[redacted]`, which the rule on setting, replacing, and removing a repository credential refuses (`registry.invalid_argument`, carrying `details.constraint: "url_credential"`).

**Removed artifacts.** A completed ingest cycle soft-deletes each artifact the layer serves whose package its snapshot no longer contains: it tombstones every stored version of that artifact the layer contributed, and from then on no read path serves, searches, lists, or counts the artifact. A cycle is completed when it has read the whole snapshot; a cycle that ends before that, such as one whose source the registry cannot read or one a freeze window refuses, removes nothing. The cycles of one layer that one registry process runs do not overlap: a cycle starts after the previous cycle of that layer in the process has ended. Before it reads its snapshot, and after the refusals that do not depend on the snapshot, such as an active freeze window (§4.7.2), a cycle claims the layer in the store, and a later claim of the layer supersedes an earlier one, across replicas that share the store as within one process; the ingest at startup of a `local` layer the configuration declares or `--layer-path` names claims the layer the same way. A cycle checks that its claim is the latest before it stores anything, again in the store transaction that tombstones the removed artifacts, and again when it records its reference. A cycle superseded by then stops at the check it fails: it stores and removes nothing after that point, and it records neither its `last_ingested_ref` nor its `last_ingested_at`. A cycle records those two values only while its claim is the latest, and apart from them it changes no layer setting other than the §4.7.11 attestation record. The attestation record write of a cycle under `warn` or `require` is a check of the claim and a store write: it precedes the cycle's other writes, and a cycle whose record write a later claim refuses stops there. A cycle that fails after it claimed the layer and before its first store write, such as one whose source the registry cannot read, one whose lineage query fails, or one the strict force-push policy refuses, hands the claim back: when its own claim is still the latest, the layer holds the claim it displaced again, and the displaced cycle continues. A cycle that fails after a store write, such as one that removed artifacts and then fails lint, keeps the claim, so the cycle it displaced stays superseded and cannot undo the failing cycle's writes. A cycle whose only store write is its attestation record keeps its claim as well, which covers a cycle that the layer step or an invalid policy refuses and a cycle that recorded a Git fetch deadline. A reingest that carries a §4.7.11 mark reset applies the reset in the write that claims the layer, so it keeps its claim whatever the failure of its cycle. A displaced cycle that already stopped at a check stays stopped, and the layer's next cycle ingests the source. The reingest response of a cycle that a later claim superseded before it finished, at its check before the writes, at its removal check, or when it would record its reference, carries `superseded: true`; such a cycle records no `last_ingested_ref`, and its response lists any artifact it removed before the later claim. `podium layer reingest` prints a line on standard error saying a later cycle of the layer superseded it; supersession does not change the command's exit status. A cycle whose layer is unregistered when it would claim the layer runs no ingest, and the reingest is answered with `registry.not_found`, as a reingest of a layer that is not registered is. A cycle that another cycle supersedes after its first check can still store an artifact of its own snapshot, or restore a version that the superseding cycle removed, before its second check; the layer's next completed cycle removes such an artifact when its source no longer holds it. An artifact whose package the snapshot contains is not removed, whether the cycle stores it, keeps it unchanged, or drops it, and a snapshot that contains no package removes every artifact the layer serves. A tombstoned version stays recoverable for the §8.4 recovery window: when its package returns to the source and a later cycle of the same layer ingests the same version with the same content hash, that version is restored as served. Restoring the layer after an unregister (§8.4) serves again the versions the unregister soft-deleted and leaves soft-deleted each version this rule tombstoned before the unregister. A cycle of another layer restores no version this rule tombstoned: it rejects that version as `ingest.immutable_violation`, whatever its content hash, until the window ends and the registry purges the tombstoned version. The same version with a different content hash is rejected as `ingest.immutable_violation` until the window ends and the registry purges the tombstoned version. The reingest response reports each artifact the cycle removed, including a response that refuses the cycle after it read the whole snapshot, such as an `ingest.lint_failed` or `ingest.immutable_violation` error, whose `details.removed` lists them. `podium layer reingest <id>` prints each one on standard output as `removed: <id>` without changing its exit status.

**Ingest outcome.** A completed ingest cycle classifies each artifact in the snapshot as accepted, unchanged, or dropped. An artifact is dropped when the cycle rejects it rather than storing it. The rejections include a same-version content change and a lint failure (the ingest cases above), a quota (the errors rule above), the public-mode sensitivity floor and an unenforceable sandbox profile (§13.10), a cross-layer collision (`ingest.collision`, §4.6), an `ARTIFACT.md` or `SKILL.md` whose frontmatter does not parse (`ingest.invalid_artifact`, §4.1), an `ARTIFACT.md` that declares `extends:` (`ingest.invalid_artifact`, §4.6), an `ARTIFACT.md` that declares a removed type (`ingest.invalid_artifact`, §4.1), an `mcp-server` whose declared `name` breaks the MCP server name rule (`ingest.invalid_artifact`, §4.1), an artifact whose canonical ID holds a control character (`ingest.invalid_artifact`, §4.2), an artifact that the §4.7.11 artifact step drops under `require` (`ingest.attestation_missing` or `ingest.attestation_mismatch`, with the scope `artifact`), a skill whose registry-assigned version would give stored content a second version (`ingest.invalid_artifact`, the ingest cases above), a manifest record the cycle cannot build, a signing failure, and a resource-store failure. A non-blocking advisory (§3.3) and an artifact whose embedding call failed (§4.7) are not drops: the artifact is stored and served. When the registry answers a completed cycle without a §6.10 error envelope, the `POST /v1/layers/reingest` response reports each artifact the cycle rejected for a reason other than a lint failure or a same-version content change with its identifier, its §6.10 code, and its reason, and with a `details` object when the rule that rejected it defines one, as the §4.1 unparseable-manifest rule, the §4.6 no-inheritance rule, the §4.1 removed-type rule, the §4.1 MCP server name rule, the §4.2 control-character rule, and the registry-assigned-version rule do. The §4.1 unparseable-manifest rule, the §4.6 no-inheritance rule, the §4.1 removed-type rule, the §4.1 MCP server name rule, and the §4.2 control-character rule are applied before lint, in that order, so the response reports an artifact any of them refuses among the cycle's rejections, with its code, reason, and `details`, and never counts it as a lint failure. An artifact any of them refuses is withheld from the cycle's lint, so the §4.4 prose-reference check does not resolve a reference to it from another artifact of the same cycle. A cycle that classifies no artifact as accepted or unchanged is answered with the `ingest.immutable_violation` envelope when it has a same-version content change, and with the `ingest.lint_failed` envelope when it has a lint failure and no such change. The `ingest.lint_failed` message states the number of lint diagnostics and names the artifacts they came from in identifier order, each with the lint codes of its diagnostics; it names at most ten artifacts and states how many more there are. Neither envelope reports the cycle's other rejections or their `details`. `podium layer reingest <id>` exits non-zero when the cycle dropped at least one artifact. On a completed cycle it names each conflicted and each rejected artifact on standard error with that artifact's identifier, its §6.10 code, and its reason, and it reports a lint drop as the number of lint diagnostics the cycle raised; `podium lint` against the source names the artifacts those diagnostics came from. A cycle the registry answers with a §6.10 error reports that error envelope instead and exits non-zero. `podium layer watch <id>` runs until it is interrupted and carries no exit status of its own.

### 7.3.2 Outbound Webhooks

The registry emits outbound webhooks for:

- `artifact.published`: a new `(artifact_id, version)` was ingested.
- `artifact.deprecated`: a manifest update flipped `deprecated: true`. A skill's `deprecated` is the value §4.3.4 resolves, so a new version whose `SKILL.md` `metadata` carries `deprecated: "true"` flips it as an `ARTIFACT.md` `deprecated: true` does.
- `domain.published`: a `DOMAIN.md` was added or changed.
- `layer.ingested`: a layer completed an ingest cycle (with summary counts, including the number of artifacts the cycle removed under **Removed artifacts** above).
- `layer.history_rewritten`: force-push detected in a `git` layer.

Schema:

```json
{
  "event": "artifact.published",
  "trace_id": "...",
  "timestamp": "...",
  "actor": {...},
  "data": {...}
}
```

Receivers are configured per org (URL + HMAC secret). Each receiver belongs to the tenant (§4.7.1) whose admin registered it. The receiver CRUD endpoints read and write only the receivers of the tenant the request resolves to (§6.3.1), so a request routed to one tenant neither lists nor addresses a receiver of another tenant, and an `id` that names another tenant's receiver is answered as an unknown `id`. The registry delivers an event only to the receivers of the tenant the event belongs to. An event published with no tenant reaches no receiver. The tenant-wide receiver fan-out does not apply the §4.6 layer visibility evaluator or the §7.6 change-event stream visibility rule: a receiver carries no caller identity, and within the event's tenant its event filter is the only narrowing applied to the events it receives.

**The receiver object.** The receiver CRUD endpoints return a receiver as the object `{id, url, secret, event_filter, disabled, failure_count, last_delivery, last_failure, created_at, debounce}`, under §7.2.1. `debounce` is the trailing window written in the same duration string the request body accepts, so a client returns a receiver it read without converting the value, and it is omitted on a receiver that sets none. `secret` carries the receiver's HMAC secret on the creating response alone, so the operator records it once; the list, the single read, and the update return it masked. The object carries no tenant identifier, under §7.2.1.

`layer.ingested` fires once per completed layer ingest cycle. A CI marketplace-publish job subscribes a receiver to `layer.ingested` (§7.8), so one source commit triggers one publish across the artifacts it changed. `artifact.published` is not used for this purpose, because it fires once per ingested `(artifact_id, version)` and would trigger one publish per changed artifact rather than one per source commit.

**Receiver authorization.** The receiver CRUD endpoints (`GET`, `POST`, `PUT`, and `DELETE /v1/webhooks`) require the per-tenant admin role and return `auth.forbidden` (§6.10) for a non-admin caller, alongside the existing read-only rejection for the mutating methods. Receivers are an org-level configuration, so receiver management follows the same authorization posture as the other admin endpoints, including the standalone and no-auth deployments.

**SSRF policy.** The registry validates `Receiver.URL` at registration and re-checks it at delivery, because the registry originates the request. By default the registry requires the `https` scheme and rejects a URL that resolves to a loopback, link-local, or private address (for example `127.0.0.0/8`, `::1`, `169.254.0.0/16`, and the RFC 1918 ranges), and it does not follow a redirect to such a target. A deployment whose receiver is legitimately internal, such as an in-cluster relay, sets an allowlist of permitted hosts or CIDRs through registry config (`PODIUM_WEBHOOK_ALLOWED_TARGETS`, §13.12), which the validation consults. A rejected target returns `registry.invalid_argument` (§6.10) with a message naming the disallowed host.

**Per-receiver debounce window.** A receiver carries an optional `debounce` window in its configuration. The default is unset, which preserves per-event delivery. A receiver with `debounce` set holds the events it matches in a trailing window that opens on the first matched event, deduplicates them by event type and key, and on window expiry delivers them as one batch. The key is defined per event type: the artifact ID for `artifact.published` and `artifact.deprecated`, the layer ID for `layer.ingested` and `layer.history_rewritten`, and the domain path for `domain.published`. The window applies to every event type the receiver matches through its event filter.

The registry delivers the batch directly to the one buffered receiver, outside the tenant-wide receiver fan-out and its event-type filter. The batch delivery inherits the existing retry, backoff, concurrency limit, and HMAC signing, so it carries the same delivery semantics as a single-event delivery. The debounce buffer is in-process, and a registry restart mid-window may drop a buffered batch, consistent with the at-least-once, best-effort delivery the subsystem provides through retries.

For a debounced receiver, the delivery body is a batch envelope:

```json
{
  "event": "batch",
  "trace_id": "...",
  "timestamp": "...",
  "window": { "start": "...", "end": "..." },
  "count": 12,
  "events": [
    { "event": "layer.ingested", "trace_id": "...", "timestamp": "...", "actor": {}, "data": { "layer": "team-shared" } }
  ]
}
```

Each element of `events` is the complete single-event body, carrying the same `event`, `trace_id`, `timestamp`, `actor`, and `data` fields as the single-event schema above. The envelope's top-level `trace_id` identifies the batch delivery, while each element's `trace_id` identifies its coalesced event. The batch body is additive and scoped to debounced receivers; the single-event body is unchanged for a receiver without a debounce window.

### 7.3.3 Tenant Management

These are operator-level HTTP endpoints, parallel to the §7.3.1 layer-management endpoints (`GET /v1/layers`, `POST /v1/layers/reingest`, `DELETE /v1/layers`). Operator authorization is distinct from the per-tenant `admin` role defined in §4.7.2; the operator role is established per §4.7.1 (Operator role). The four endpoints are operator-only and audited (§8.1). The mutating endpoints (`POST`, `PATCH`, and `DELETE`) are write endpoints under §13.2.1, so a read-only registry rejects them with `registry.read_only`, consistent with the layer-admin and admin-grant endpoints; `GET /v1/admin/tenants` is a read and stays available in read-only mode. The registry checks this after operator authorization, mirroring the admin-grant handler.

- `POST /v1/admin/tenants` creates a tenant from `{name, quota?, expose_scope_preview?}`, deriving the org ID from the name, reusing the idempotent `CreateTenant`, and returning `201` with the tenant object `{id, name, quota, expose_scope_preview, active}` (or `200` with the same object when the name already names a provisioned tenant, so a re-create surfaces the existing tenant's `active` state).
- `GET /v1/admin/tenants` returns `{tenants: [...]}`, each element the tenant object `{id, name, quota, expose_scope_preview, active}`, the only cross-org read, operator-only. On the Postgres backend, the tenants registry is under `FORCE ROW LEVEL SECURITY`, so the registry re-scopes the policy through an operator sentinel rather than by setting a per-org `org_id`: its FORCE'd policy admits the sentinel value `*operator-list*`, and the read runs on the registry's existing `PODIUM_POSTGRES_DSN` table-owner connection with `podium.org_id` set to that sentinel, returning every row. Every per-org tenant read keeps `podium.org_id` set to a real org ID and stays confined to its own org. The sentinel policy is created from the binary, because creating and altering a policy and forcing row-level security require only table ownership, which the owner connection holds; the schema setup adds no superuser step and the read holds no `BYPASSRLS` attribute, so the list works on managed Postgres (§13.1).
- `PATCH /v1/admin/tenants/{id}` is a partial update. The registry reads the current tenant and merges the supplied fields. At the top level it applies only `quota`, `expose_scope_preview`, or `active` when present. Within `quota`, the merge is per sub-field: it overwrites only the quota sub-fields present in the body (`storage_bytes`, `search_qps`, `materialize_rate`, `audit_volume_per_day`, `max_user_layers`) and preserves every omitted sub-field at its current value. Because a zero quota value is itself meaningful (§4.7.8), each quota sub-field is nullable in the request body: a present sub-field set to `0` is applied as zero, and an absent sub-field is preserved. Omitting `quota` entirely preserves the whole existing quota; omitting `expose_scope_preview` preserves the existing tri-state gate; omitting `active` leaves the active state unchanged. The registry writes the merged record via `UpdateTenant` and returns the merged tenant object `{id, name, quota, expose_scope_preview, active}`. The endpoint does not change the name, which is fixed at create. An unknown ID returns `404 registry.tenant_not_found`.
- `DELETE /v1/admin/tenants/{id}` deactivates the tenant (soft); an unknown ID returns `404 registry.tenant_not_found`.

The org ID and the org-name alias (§4.7.1) are both fixed at create. The org ID is the UUIDv5 derivation of the name (§6.3.1 resolves a request's org-name alias to its org ID through this derivation), so `PATCH` cannot change `name`: changing the stored name without re-keying the org would leave the tenant resolvable only under its creation-time name and unreachable under the new one. Rename is therefore out of scope; a tenant that needs a different name is provisioned anew under that name.

The tenant-management endpoints are available only on a multi-tenant registry (§6.3.1, started with `PODIUM_MULTI_TENANT`), on a standalone (§13.10) or a standard (§13.1) backend. A single-tenant registry, with its sole `default` org, rejects every `/v1/admin/tenants` request with `registry.tenant_management_unavailable` (§6.10), because its routing binds every request to that org and does not consult tenants created through the API.

### 7.3.4 Browser Authentication Routes

Where the browser acquisition flow (§6.3.4) is enabled, the registry serves the sign-in, callback, and sign-out routes. The registry serves the web UI's posture read wherever it serves the web UI. The routes complete the §6.3.4 authorization-code exchange server-side and deliver the resulting token to the browser in a cookie. They add no credential to §6.3.3, and the registry keeps no session record for them.

`GET /v1/ui/auth/sign-in` mints the `state` and the PKCE `code_verifier` for one transaction, returns both in the `__Host-podium_auth` cookie, and redirects the browser to `PODIUM_WEB_UI_OAUTH_AUTHORIZATION_ENDPOINT` carrying the §6.3.4 authorization-request parameters and no others. `__Host-podium_auth` carries the `__Host-` prefix, `HttpOnly`, `Secure`, `Path=/`, and `SameSite=Lax`, and its `Max-Age` is the configured transaction TTL (`PODIUM_WEB_UI_AUTH_TRANSACTION_TTL`, 10 minutes by default), which bounds the sign-in window.

`GET /v1/ui/auth/callback` reads `__Host-podium_auth` and compares the returned `state` against it before inspecting anything else in the query, so a callback whose `state` is absent or unequal is refused whatever else that query carries. A callback whose `__Host-podium_auth` cookie is absent, expired, or carries a `state` other than the returned one is refused with `403 auth.csrf_invalid` (§6.10). The callback then branches on the identity provider's `error` parameter. A query carrying that parameter runs no exchange, returns the browser to the web UI root at `/app/` without establishing or replacing a session, and takes no error code. A query carrying no `error` parameter is exchanged server-side at `PODIUM_WEB_UI_OAUTH_TOKEN_ENDPOINT` with the §6.3.4 token-request fields and no others. An identity provider the registry cannot reach for the exchange, and one whose token endpoint answers with a `5xx`, are each refused with `500 registry.unavailable`; an exchange the identity provider answers and refuses at the OAuth protocol level is refused with `502 auth.exchange_failed` (§6.10). On success the callback returns the access token in the `__Host-podium_session` cookie, which carries the `__Host-` prefix, `HttpOnly`, `Secure`, `Path=/`, and `SameSite=Lax`, and no `Max-Age`, because the token's own `exp` bounds the session server-side. Every response the callback emits, including each refusal and the declined-consent redirect, carries an explicit clearing `Set-Cookie` for `__Host-podium_auth`, which is what makes the transaction single-use, and it does so on a request that delivered no such cookie. On every outcome other than success the callback emits no `Set-Cookie` for `__Host-podium_session`, so a session cookie the browser already holds is neither replaced nor cleared.

`POST /v1/ui/auth/sign-out` clears `__Host-podium_session` and `__Host-podium_auth` on every request it serves, so a sign-out mid-transaction leaves no cookie behind. A sign-out the §6.3.4 browser-origin gate refuses is refused before the handler runs and clears nothing, so a forged cross-origin sign-out cannot sign an operator out.

Sign-in and the callback sit outside the §6.3.4 browser-origin gate, for the reason §6.3.4 gives. Two consequences are visible at these routes: a callback presenting a session cookie from an earlier sign-in completes and replaces that cookie rather than being refused, and a sign-in presenting one starts a fresh transaction rather than being refused.

The authentication routes are registered only where the browser flow is enabled, which the §13.10 startup guard states in full, including what enablement implies about the rest of the configuration. A registry that boots with the flow disabled serves none of them, and a request for one of those paths is answered as any path the registry does not register is answered on that deployment.

`GET /v1/ui/session` reports the deployment's identity posture, the caller's own resolved subject, and what that caller may do on the §7.3.1 layer operations. It requires no credential and refuses no request for lack of one; a request that carries one has it verified so the response can report `subject` and `email` and evaluate `layer_capabilities`, and for no other purpose, and a request that resolves no subject is answered `200` with `subject` absent. The body carries:

- `identity_provider_configured`: a boolean reporting whether an identity provider is configured. It never names which one.
- `public_mode`: a boolean reporting whether public mode is engaged.
- `browser_auth`: an object carrying `enabled`, which reports whether the browser flow is enabled on this deployment, and, when `enabled` is true, `sign_in_path` and `sign_out_path`, which are the paths the registry registers for those routes. When `enabled` is false both path fields are absent, because the flow's routes are not registered on that deployment.
- `subject`: the verified subject of the request that asked, present only when one resolves and absent otherwise.
- `email`: the requesting caller's own email as the configured identity provider recorded it (§6.3.3), present only where one resolves and is non-empty, and absent otherwise. It belongs to the caller that asked and to no other caller.
- `layer_capabilities`: an object reporting what the requesting caller may do on the §7.3.1 layer operations on this deployment. It carries `manage_any_layer`, a boolean reporting whether this deployment's layer endpoints admit this caller on the §4.7.2 admin arm, which is the arm that decides a write on a layer the caller does not own and every operation the §7.3.1 local-source authorization rule governs. On a registry started with no identity provider configured, those endpoints admit every caller on that arm, so the member is true there, including on a request that resolves no subject. On a registry started in public mode (§13.10), the member is true for a request that carries the operator token under the §7.3.1 operator token rule and false for every other request, which covers a browser that sends no such header. On a multi-tenant registry the member is evaluated in the tenant §6.3.1 selects for the request, under the §7.3.1 Tenant selection rule, and it is false for a request §6.3.1 resolves to no tenant, which that rule refuses on every write. The posture read applies no §6.3.1 refusal, so a request whose verified organization names no provisioned tenant is answered `200` with the member false. The object and its member are always present. Where the deployment determines no capability for the request, the member is false, which is the closed default a reporting surface takes. The object reports a snapshot taken when the read was answered: an operation a client offers on the strength of it can still be refused, and the §6.10 envelope the operation's own endpoint returns remains the authority.

The response carries no other field, and in particular no issuer, client identifier, endpoint, filesystem path, or other configuration value, and no subject, email, or authorization belonging to any caller other than the one that asked. The read discloses the deployment's identity configuration and the requesting caller's own subject and email, and it discloses no artifact, layer, tenant, or other caller's data. It is registered wherever the registry serves the web UI, whether or not the browser flow is enabled, so a registry started without the web UI never registers it and answers a request for that path as it answers any path it does not register.

Sign-in, the callback, sign-out, and the posture read mutate no registry state, so none of them is a write endpoint under §13.2.1, a read-only registry serves each of them exactly as it serves it otherwise, and none of them returns `registry.read_only`.

### 7.3.5 Attestation Subjects and Bundles

`podium attest` writes the subjects that an author attestation of one layer signs: the layer subject with the layer digest, and one subject per artifact with its package digest (§4.7.6). The command does not sign and sends no request to a registry. A signing tool that the CI platform or the author runs signs the files it writes.

```
podium attest [<dir>] [--root <subpath>] [--commit <rev>] [--out <dir>] [--max-subjects <n>] [--format checksums|statement] [--predicate-type <uri>]
```

**Layer root.** The layer root is `<dir>`, which defaults to the current directory, joined with `--root`. `--root` takes the layer's registered `root` (§4.6). The command removes the leading and trailing `/` characters of `--root`, and it refuses a value that then holds an empty segment, a `.` segment, a `..` segment, or a character that the §4.7.6 subject name rule excludes. The layer subject name is built from the value after that removal (§4.7.6).

Each segment of `--root` names a directory below `<dir>`. Where a command reads the layer root on disk, it refuses, with exit status 1 and an error that names the path, a segment that is a symbolic link or an entry other than a directory, because the tree of a `git` layer holds such a link as a link entry and not as the directory it names, so the command would read or write a layer other than the one the root names. `<dir>` itself and its ancestors are not checked. `podium attest` without `--commit` and `podium attest check` read the layer root on disk, and `podium attest import` and `podium attest check` read and write the attestation directory below it on disk with or without `--commit`. With `--commit`, a root segment that is a link entry in the commit's tree names no directory of the tree, and the command refuses it as a commit whose tree holds no directory at the layer's path.

**Commit and working tree.** With `--commit <rev>`, the command reads the layer from the tree of the commit that `<rev>` names in the Git object database of the repository at `<dir>`. `<rev>` is a revision that Git resolves, such as `HEAD`, a branch name, or a commit hash. `<dir>` is the top of a working tree or a bare repository, and the layer's path in the commit's tree is `--root`. The command refuses a `<dir>` below the top of a working tree, because a `git` layer's `root` is its path from the top of the repository, and the layer subject name built from `--root` would then name another path than the one the command reads. The command reads the tree with the walk that registry ingest applies to a `git` snapshot, so for a `git` layer at that commit its digests are the ones the registry computes: the blob bytes and tree paths, with no line-ending conversion and no Git LFS smudge, and with a symbolic-link entry read as its link text.

Without `--commit`, the command reads the directory with the walk of a `local` layer and a filesystem source, and its digests are the ones the registry computes for a `local` layer at that directory. A checkout of a `git` layer gives the registry's digests only when it holds the commit's bytes and paths. A checkout that applies a line-ending or Git LFS filter, that writes a symbolic link as a link, or that lies on a case-insensitive file system where two paths collide gives other digests (§4.7.6). When `<dir>` lies inside a Git working tree and `--commit` is absent, the command writes a warning on standard error that names `--commit`.

**Output.** `--format checksums`, the default, writes files in the format of the `sha256sum` tool. Each line holds the 64 lowercase hexadecimal digits of a digest, two spaces, and a subject name, and ends with a line feed. `--format statement` writes in-toto Statement v1 documents for a tool that signs a prepared statement. Each document is one JSON object followed by a line feed. Its members are `_type`, whose value is `https://in-toto.io/Statement/v1`, `subject`, `predicateType`, and `predicate`, whose value is an empty object. Each element of `subject` is `{name, digest: {sha256}}`, where `sha256` holds the 64 lowercase hexadecimal digits of the digest.

`predicateType` defaults to `https://lennylabs.github.io/podium/attestation/subjects/v1`, which Podium defines here and publishes at that URI on its documentation site: a statement of that type states that its signer attests the listed subjects, and its predicate is the empty object. Podium reads `predicateType` and does not read `predicate`, so the type adds no meaning beyond the subjects. `--predicate-type <uri>` sets another type, so that a statement signed through this format carries the type of another recipe, such as the `https://slsa.dev/provenance/v1` type that GitHub's attestation action signs. The predicate stays the empty object whatever the type, and a type whose schema requires members, as SLSA provenance does, then gives a statement that tools which check the predicate refuse. The value is an absolute URI with a scheme, and it holds no white space or control character. `--predicate-type` applies to the statement format alone, because the tool that signs a checksums file chooses the type of that statement.

In both formats each file begins with the layer subject and continues with one subject per artifact in ascending byte-wise order of its canonical ID. `--max-subjects <n>` bounds the subjects of one file, the layer subject included. It defaults to 1024, which is the most subjects that GitHub's attestation action accepts in one statement. A layer with more artifacts is written over several files, and each file begins with the layer subject. The files are named `podium-subjects-<n>.sha256` for checksums and `podium-statement-<n>.json` for statements, where `<n>` is a decimal number. The command writes them to `--out`, which defaults to the current directory and is created when it is absent.

Before it writes, the command removes each regular file in `--out` whose name has either form and whose first subject is this run's layer subject, so that the directory holds one run's files for that layer. It reads at most the first 64 KiB of such a file: the first line of a checksums file, and the first element of `subject` of a statement file. The following entries stay:

- A file whose first subject is another layer subject, such as the files of another layer root that a run for each root writes to one `--out`.
- A file the command cannot read, or whose first subject it cannot read within that bound.
- An entry that is not a regular file, such as a symbolic link, a directory, a named pipe, or a device. The command neither reads nor follows it.

The command then creates each of its files under the lowest number from 1 upward whose name no entry of `--out` holds. It creates a file only when no entry of that name exists, and it takes the next number when another run created one first, so two runs never write one file. A file number therefore does not identify a layer root. The command prints the path of each file it writes on standard output, one per line, and a signing recipe signs the files at the paths the command printed.

**Warnings.** For each package whose canonical ID or bundled resource path holds a segment that is not a portable name (§4.2), the command writes the `lint.non_portable_name` warning on standard error, prefixed `warning: `. The warning changes no exit status. The command writes the warnings before it checks the subject names, so a run that refuses the layer writes them as well.

**Exit status.** The command exits 0 when it wrote the files.

It exits 1, and writes and removes no file, in each of these cases:

- The layer root does not exist or is not a directory.
- `--commit` names no commit, `<dir>` lies below the top of its working tree, or the commit's tree holds no directory at the layer's path.
- The walk of the layer fails (§4.2, §4.7.6).
- A package of the layer has no subject name (§4.7.6), such as a package whose directory name holds a line feed. The message names the package's path relative to the layer root with each character that the subject name rule excludes written as an escape, so no line of the output holds such a character.

It also exits 1 when it cannot remove or write a file, and the files it wrote before the failure stay.

It exits 2 on a usage error, which is one of these:

- A `--format` other than `checksums` or `statement`.
- A `--max-subjects` that is not an integer of at least 2.
- A `--root` that the rule above refuses.
- A `--predicate-type` that is not an absolute URI, or one given with the checksums format.
- More than one `<dir>`.

#### Writing the signing workflow

`podium attest init` writes a GitHub Actions workflow that signs the layers of one repository and publishes each signed state to the `podium/signed` branch, and it prints the command that registers each layer. It makes no change to a registry. The workflow is a recipe that an author can also write by hand.

```
podium attest init [<dir>] [--root <subpath>]... [--shared-workflow <owner>/<repo>] [--reusable] [--force]
```

- *Repository.* `<dir>`, which defaults to the current directory, is the top of a Git working tree. The command reads the first URL of its `origin` remote. It exits 1 and writes no file when `<dir>` is no working tree or lies below the top of one, when the repository has no `origin` remote, and when the remote is not on `github.com` in the forms that the §7.3.1 *Trust preset* accepts. In the last case the message names the path for other CI systems, which signs the statements of `podium attest --format statement` with a keyless signing tool.
- *Record.* Except with `--reusable`, the command requests the repository's record from the GitHub API with the request, the token, the deadline, and the redirect rule of the §7.3.1 *Trust preset*. When the request fails, the command still writes the workflow and states that it could not read the repository's visibility.
- *Default branch.* The workflow triggers on and signs the repository's default branch: the record's `default_branch` when the request succeeded, and otherwise the branch that `refs/remotes/origin/HEAD` names. When the two differ, the command writes a warning and uses the record's. When neither is available, it exits 1, writes no file, and names `git remote set-head origin --auto`.
- *Roots.* Each `--root` adds one layer root, under the rules of **Layer root** above, and each of its segments holds only ASCII letters, digits, `.`, `_`, and `-`, because the value is written into the workflow's YAML and shell. A root named twice is a usage error. Without `--root`, the top of the repository is the one layer root.
- *File.* The command writes `.github/workflows/podium-attest.yml` below `<dir>` and creates `.github` and `.github/workflows` when they are absent. It refuses a symbolic link or an entry other than a directory at either, and an existing entry at the file's path unless `--force` is given, which replaces a regular file and refuses any other entry. It checks the file's path before the request, so a refused run sends none.

The workflow has these parts:

- *Triggers.* A push to the default branch, with a path filter that ignores `<root>/.podium/attestations/**` for each root, and a manual run with a boolean `recover` input. The concurrency group `podium-attest-<ref>`, where `<ref>` is the ref of the run, sets no `cancel-in-progress`: two runs of one ref never run at once, a run of that ref that is queued while another is pending replaces the pending one, and a run of another ref cannot replace a pending run of the default branch. A re-run of an older run of the default branch joins the group and replaces a pending run of the current tip, and the guard then stops it, so the tip stays unsigned until a later push starts a run or a manual run of the workflow on the default branch signs it.
- *Guard.* The first job stops without signing unless the run is on the default branch and its commit is the current tip of that branch on the remote. The guard reads the tip from the line of `git ls-remote` whose ref name equals `refs/heads/<branch>` exactly, so another ref whose name ends in that text changes nothing. A stopped run ends successfully with a notice in its log and its summary. A guard that cannot read the tip fails the run.
- *Subjects.* The job installs the `podium` release whose version wrote the file, or the earliest release whose binaries carry a build provenance attestation when the version that wrote the file is older, and verifies the downloaded binary before it runs it with `gh attestation verify --repo lennylabs/podium`, the exact certificate identity `https://github.com/lennylabs/podium/.github/workflows/release.yml@refs/tags/<version>`, the issuer `https://token.actions.githubusercontent.com`, and `--deny-self-hosted-runners`. The identity names the release tag, so an attestation that a run of the release workflow on another ref signed, such as a branch or a pull request, does not verify. A binary that does not verify fails the job. The release workflow attests each binary it publishes with `actions/attest-build-provenance`. The job then runs `podium attest --commit HEAD --root <root>` for each root, each into a directory of its own.
- *Signing.* A job per subjects file runs `actions/attest-build-provenance` with `subject-checksums` set to that file and keeps the bundle it writes. Only this job holds the `id-token: write` and `attestations: write` permissions.
- *Publishing.* The last job, which alone holds `contents: write`, reads the tip of `podium/signed` from the line of `git ls-remote` whose ref name equals `refs/heads/podium/signed` exactly, fetches that tip when the branch exists, and restores each root's attestation directory from it, unless the run sets `recover`. It runs `podium attest import --root <root> --commit <commit>` with the bundles of that root, and creates one commit whose tree is the signed commit's tree with every attestation directory and whose parents are the fetched tip and the signed commit, or the signed commit alone when the branch does not exist. Before each push it reads the tip of the default branch again, as the guard does, and when the signed commit is no longer that tip it publishes nothing and ends successfully with a notice that names the current tip and states that a later run, or a manual run of the workflow on the default branch, signs it. A tip that starts no run, such as a commit that only the path filter's directories change or one that skips workflows with `[skip ci]`, stays unsigned until then. Without the check, a re-run of the publish job alone of an older run, which reuses the guard's earlier result, would push a fast-forward that moves `podium/signed` back to an older state of the branch. It pushes the commit to `podium/signed` without force. When the push is refused, it repeats the fetch, the restore, the import, and the commit, up to 5 attempts with a growing random delay, and then fails the run.
- *Pins.* Each action is pinned to a commit hash, with its release tag in a comment. The workflow sets no permission at its top level.

With `--shared-workflow <owner>/<repo>`, the command writes a caller workflow with the same triggers and concurrency group, which calls `.github/workflows/podium-attest.yml` of that repository at `main` with the roots and the `recover` input, and grants it the three permissions above. With `--reusable`, the command writes that shared workflow: it runs on `workflow_call` with the inputs `roots`, a list of roots separated by spaces where `/` names the top, and `recover`, and its guard reads the default branch from the calling repository's record in the event, which a caller's inputs cannot set. `--reusable` sends no request, and beside `--root` or `--shared-workflow` it is a usage error.

On standard output, the command prints `Wrote <path>` and the step that follows: commit the file and push it to the default branch, and register each layer with `podium layer register --id <id> --repo https://github.com/<full_name> [--root <root>] --trust-preset github-actions`, one command per root. With `--shared-workflow`, each command adds `--trust-signer` with the issuer of §7.3.1 *Trust preset* and the identity `https://github.com/<owner>/<repo>/.github/workflows/podium-attest.yml@refs/heads/main`. When the record names the repository by another name than the remote, the commands use the record's name. When the record reports a private or internal repository, the command states that signing such a repository needs GitHub Enterprise Cloud, prints the `gh attestation trusted-root` step that gives the registry's `github` instance its trusted root (§4.7.11), and prints the commands with the explicit trust flags and `--trust-instance github` in place of the preset. Each value the printed commands interpolate is quoted as the §7.3.1 *Trust preset* refusals quote it. With `--reusable`, it prints the `podium attest init --shared-workflow` command that each layer repository runs.

The command exits 0 when it wrote the file, and 1 on a refusal above or when it cannot create a directory or write the file. It exits 2 on a usage error: more than one `<dir>`, a `--root` that the rules above refuse or that is named twice, a `--shared-workflow` that is not `<owner>/<repo>`, `--reusable` beside `--root` or `--shared-workflow`, or a value of `PODIUM_GITHUB_API_TIMEOUT` that §13.12 does not admit.

#### Importing bundles

`podium attest import` copies signed bundles into the attestation directory of one layer (§4.7.11) and removes the bundles there that no longer cover the layer.

```
podium attest import <bundle-file>... [--dir <dir>] [--root <subpath>] [--commit <rev>] [--no-prune]
```

The layer root is `--dir`, which defaults to the current directory, joined with `--root`, under the rules of **Layer root** above. The attestation directory is `.podium/attestations/` at the layer root, and the command creates `.podium` and `.podium/attestations` when they are absent, without following a symbolic link. It refuses a symbolic link or an entry other than a directory at either path (§4.7.11), so it never writes, reads, or removes a file outside the layer root. `--commit <rev>` reads the layer's packages from the commit's tree, as `podium attest --commit` does. The command writes and removes files in the directory on disk in either case.

- *Input.* Each `<bundle-file>` holds one bundle, or several bundles in the JSON Lines format, one bundle on each line, which is what GitHub's attestation action writes. The command reads a file as a sequence of JSON values and takes each value as one bundle. It refuses a bundle that is not a bundle of the §4.7.11 *Bundle format*, a bundle without a leaf certificate, a bundle whose DSSE signature does not verify under the public key of its own leaf certificate, and a bundle that holds more than `PODIUM_ATTESTATION_MAX_BYTES` bytes once the change below is made. It reads and checks every input before it writes a file, so a refused input leaves the directory as it was.
- *Timestamp certificates.* The command removes the certificates that each RFC 3161 timestamp of a bundle embeds, which are the `certificates` member of the timestamp's CMS signed data. It changes no other member, so the DSSE envelope, its signature, the certificate, and the log entry are the ones the signing tool wrote. A bundle whose timestamps embed no certificate keeps its bytes. A bundle that the command changed differs in bytes from the bundle the signing tool wrote, and its attestation digest differs from the digest of a copy that the tool stored elsewhere, such as GitHub's attestation store. The command refuses a bundle whose timestamp does not parse as a DER TimeStampResp.
- *File names.* The command writes each bundle to `<hex>.sigstore.json`, where `<hex>` is the 64 lowercase hexadecimal digits of the attestation digest of the bytes it writes. White space around a bundle's JSON value is not part of those bytes. A file of that name that holds the same bytes is left as it is.
- *Pruning.* After it writes, the command removes each regular file of the directory whose name ends in `.sigstore.json`, that this run did not write, and that one of the following describes. A current subject is the layer subject of the layer root with the layer digest, or the subject of a package of the layer with its package digest (§4.7.6), and a subject of a bundle matches a current subject when it has the same name and its `sha256` member equals the digest's hexadecimal digits.
  - The file holds more than `PODIUM_ATTESTATION_MAX_BYTES` bytes, or it does not parse as a bundle of the §4.7.11 *Bundle format*.
  - None of its subjects matches a current subject.
  - The bundles that this run wrote with the same predicate type and with the same certificate issuer and identity together list every one of its subjects that matches a current subject. The rule compares against the bundles of the run together, because adding one artifact changes how the subjects of a large layer divide across statements.

  The command reads the issuer and the identity of a bundle from its leaf certificate, as §4.7.11 *Certificate fields* names them. It verifies the signature of an imported bundle under that certificate's key and verifies neither certificate against a trusted root, so a bundle whose signature a forged certificate carries can still remove a bundle of the signer that the certificate names. It cannot read the Sigstore instance of a bundle that way, so it treats bundles of two instances whose certificates carry one issuer and identity as bundles of one signer, and an import of one of them can remove a bundle of the other. A bundle of another signer or of another predicate type stays while one of its subjects matches a current subject. An entry that is not a regular file stays, and the command writes a warning that names it. `--no-prune` skips the pruning, and the command then does not read the layer.
- *Limits.* When the directory holds more than `PODIUM_ATTESTATION_MAX_BUNDLES` bundle files after the run, the command writes a warning on standard error. It also writes a warning for each bundle it writes that lists no current subject.

The command reads the packages with the walk of `podium attest`, and it refuses a layer that holds a package with no subject name (§4.7.6), as `podium attest` does. On standard output it prints `wrote <path>` for each file it writes, `unchanged <path>` for each bundle whose file already holds its bytes, and `removed <path>` with the reason for each file it removes.

The command exits 0 when it has written the bundles and pruned the directory. It exits 1, and writes and removes no file, when an input cannot be read, holds no bundle, or holds a bundle that the rules above refuse, when `.podium` or `.podium/attestations` is a symbolic link or no directory, or when the layer cannot be read or holds a package with no subject name. It also exits 1 when it cannot create the directory or write or remove a file, and the files it wrote before the failure stay. It exits 2 on a usage error: no `<bundle-file>`, a `--root` that **Layer root** refuses, or a `PODIUM_ATTESTATION_MAX_BYTES` or `PODIUM_ATTESTATION_MAX_BUNDLES` value that §13.12 does not admit.

#### Checking bundles

`podium attest check` compares the bundles in the attestation directory of one layer with the layer's packages, so a workflow step or a pull-request check finds a package or a layer state that ingest would find no subject for.

```
podium attest check [<dir>] [--root <subpath>] [--commit <rev>] [--requirements <file>] [--trusted-root <instance>=<file>]...
```

The layer root is `<dir>`, which defaults to the current directory, joined with `--root`, under the rules of **Layer root** above. The command reads the layer's packages with the walk of `podium attest`: from the commit's tree with `--commit`, and from the directory otherwise. It reads the bundle files from the attestation directory on disk in either case, because a signing workflow imports its bundles before it commits them. It refuses a symbolic link or an entry other than a directory at `.podium` or `.podium/attestations` (§4.7.11), and a layer root without `.podium` holds no bundle.

- *Limits.* The command reports each bundle file that holds more than `PODIUM_ATTESTATION_MAX_BYTES` bytes, and a directory that holds more than `PODIUM_ATTESTATION_MAX_BUNDLES` bundle files, and either fails the check. A bundle file that does not parse as a bundle of the §4.7.11 *Bundle format* is reported in a warning and counts as no bundle.
- *Counted bundles.* Without `--requirements`, every bundle that parses counts, and the command verifies no signature, which its output states. With `--requirements <file>`, the command reads a requirements file (§4.7.11) and verifies each bundle against each signer of its requirement under the §4.7.11 acceptance conditions, the identity comparison, and the source and ref bindings. A bundle that a signer accepts, and whose predicate type equals the requirement's `predicate_type` when the requirement names one, counts. For each other bundle the command prints its file and the reason, which is the reason that comes last in the §4.7.11 list where the signers refuse it for different reasons.
- *Conditions.* The check passes when a counted bundle lists the layer subject of the layer root with the layer digest, and each package of the layer has a subject with its name and its package digest in a counted bundle. For each package without one, the command prints the subject name, the package digest, the resolution state, and, for a resolved package, the resolved fields that the digest frames (§4.7.6), so a reviewer reads the values a signature would attest. It also prints each digest under which a counted bundle lists that name.
- *Commit and working tree.* With `--commit`, the command also lists each package whose digest in the directory on disk differs from its digest in the commit, with the paths of the files that differ, each package that only one of the two holds, and each layer file that differs. The list changes no exit status.
- *Warnings.* The command writes the `lint.non_portable_name` warning for each package as `podium attest` does, and the warning changes no exit status.

The requirements file holds at most one requirement, and the §4.7.11 *Policy rules* that read a requirement or a signer apply to it. A signer's instance needs a trusted root:

- `public-good` takes the file that `PODIUM_ATTESTATION_TRUSTED_ROOT_FILE` names. When the variable is unset, the command refreshes the root once through the Sigstore TUF repository under `PODIUM_SIGSTORE_ROOT_REFRESH_TIMEOUT`, keeps the TUF metadata and the verified copy in `.podium/sigstore/public-good/` under the user's home directory, and uses that copy, or the embedded copy when no copy verified, under `PODIUM_SIGSTORE_ROOT_MAX_AGE` (§13.12). A failed refresh is reported in a warning. The command refreshes only when a signer names `public-good`.
- `--trusted-root <instance>=<file>` reads the trusted root of an instance from a file, under the §4.7.11 *Trusted root files* rules. For `public-good` the file replaces the refresh, and the root lists a transparency log and a certificate transparency log. The `github` instance requires neither log. Another instance requires a transparency log when its root lists one, and a signed certificate timestamp when its root lists a certificate transparency log, because the command reads no `registry.yaml`. The flag is repeatable, and an instance named twice is a usage error.
- A signer whose instance has no trusted root fails the check.

The command exits 0 when the check passes. It exits 1 when a condition fails, when a bundle file or the directory exceeds a limit, when `.podium` or `.podium/attestations` is a symbolic link or no directory, when a package has no subject name, or when the layer, the requirements file, or a trusted root cannot be read or is refused, which includes a `public-good` root past its maximum age. It exits 2 on a usage error: more than one `<dir>`, a `--root` that **Layer root** refuses, a `--trusted-root` value that is not `<instance>=<file>` or that names an instance twice, or a value of a setting it reads that §13.12 does not admit.

## 7.4 Degraded Network

When the registry is unreachable, the MCP server falls back to its content cache. Behavior depends on `PODIUM_CACHE_MODE`:

- `always-revalidate`: fresh calls return `{status: "offline", served_from_cache: true}` alongside cached results; if no cache, structured error `network.registry_unreachable`.
- `offline-first`: no error; serve cached results silently.
- `offline-only`: never contact the registry; structured error if cache miss.

Hosts can surface the offline status to the agent so it can adjust behavior (e.g., warn the user about staleness).

`podium sync` and the SDKs apply the same cache modes.

## 7.5 `podium sync` (Filesystem Delivery)

`podium sync` is the consumer for authors who want to materialize the user's effective view onto disk and let the harness's native discovery take over from there, instead of mediating every load through the MCP server or an SDK at runtime. It works for any harness with a filesystem-readable layout, including ones that also speak MCP. The choice is about authoring preference; it does not depend on whether the harness can talk to Podium.

The **target directory defaults to the current working directory.** Every workspace (target) holds its own state; multiple `podium sync` invocations from different folders run independently and don't interfere.

```bash
# One-shot: write the caller's effective view to the current directory
cd ~/.claude/ && podium sync --harness claude-code

# Explicit target
podium sync --harness claude-code --target ~/.claude/

# Watcher: re-sync on registry change events (long-running)
cd ~/.codex/ && podium sync --harness codex --watch

# Path-scoped: sync only artifacts under certain domain paths
podium sync --harness claude-code \
  --include "finance/invoicing/**" --include "shared/policies/*" \
  --exclude "finance/invoicing/legacy/**"

# Type-scoped: sync only artifacts of certain types (useful for split deployments)
podium sync --harness none --type skill,agent

# Profile-driven: load named scope from .podium/sync.yaml
podium sync --profile finance-team

# Dry run: print what would be synced without writing anything
podium sync --dry-run

# Multi-target: write to all configured destinations from sync.yaml
podium sync --config .podium/sync.yaml
```

The sync command reads the caller's effective view (the composed layer list after visibility filtering), applies the requested scope filters, and writes each artifact through the configured `HarnessAdapter` to the target directory. The resolved set is materialized in ascending canonical artifact ID order, whatever the registry source and whatever the layer order that composed it, so two artifacts writing into one §6.7 config-merge or inject target compose in the same sequence in every deployment mode. Ordering is applied after layer composition (§4.6) and after the workspace overlay (§6.4), so it selects no artifact and overrides no precedence, and a lower-precedence artifact's fragment can therefore land later inside a shared target than a higher-precedence one. Where two artifacts contribute to one key of a JSON config-merge target (`.claude/settings.json`, `.mcp.json`, `.cursor/hooks.json`, `.cursor/mcp.json`, `.gemini/settings.json`, and root `opencode.json`), their fragments are folded in that order and composed by value: entries a shared array key receives are concatenated in fold order, an object key is merged member by member, and a scalar value both artifacts set is supplied by the artifact whose canonical ID sorts last. A marker-block target composes whole Podium-managed blocks in that same order and merges no keys, so on `.codex/config.toml`, `AGENTS.md`, and `GEMINI.md` two artifacts naming one destination each contribute their own block and the contents of those blocks do not compose. The ordering therefore governs composition within a shared target and does not change which artifact a canonical-ID collision resolves to.

`podium sync` works against either kind of registry source: a server (URL) or a local filesystem (path); see §7.5.2 for dispatch and §13.11 for filesystem-specific behavior. Against a server source, sync uses the same identity providers as the MCP server, the same content cache, and the same harness adapters.

Against a server source, sync runs the §4.7.10 delivery check on every record it loads, under the policy and verification key set that §4.7.9 resolves for it. It verifies with the registry-managed verifier, as the §6.2 `PODIUM_SIGNATURE_PROVIDER` row states. An invocation resolves the policy and the verification key set at most once, immediately before its first request to a server source for the caller's effective view, whether or not that view lists any artifact. An invocation that sends no such request resolves nothing and reads no signing variable. `podium sync --preview` is one such invocation: it requests the §3.5 scope preview, which returns aggregate counts and no artifact of the view. Where §4.7.9 refuses to resolve the policy or the verification key set, sync sends no request to the registry and exits with status 2. What the invocation completed before that point stands. A `--config` run stops at the target whose load resolved, after the earlier targets have run and after any operator `prepare` phase that target runs before its load. A `podium sync override` keeps the toggle change it recorded in the lock. A `--watch` run exits without subscribing to change events. A record that fails the check fails that target's materialization: sync writes no file and no lock for the target. `podium sync override` (§7.5.5) records its toggle change in the lock before it materializes, so a refused record leaves that toggle change in the lock and writes no artifact file and no other lock change. A one-shot sync then exits with status 1. A `--config` run counts the target as failed and continues with the remaining targets. A `--watch` run reports the failed cycle and keeps watching, and exits with status 1 on interrupt. A filesystem-source sync runs no delivery check and needs no key material.

The sync model is type-agnostic: skills, agents, rules, hooks, and `mcp-server` registrations all sync through the same path; the harness adapter decides where each type lands.

**`--dry-run`** resolves the artifact set against the current scope and prints it without writing. Default output is human-readable; `--json` produces a structured envelope (`{profile, target, harness, scope, artifacts: [{id, version, content_hash, type, layer}, ...]}`) for piping into `jq`. The envelope also carries `listing`, the §7.5.8 listing report of the run, which is `null` when the run computes none. The per-artifact `content_hash` lets a pre-flight check verify the full §14.11 `(artifact_id, version, content_hash)` triple before the lock file is committed.

### 7.5.1 Scope Filters

Three filters narrow the materialized set:

| Flag                  | Repeated? | Effect                                                                                                                                                                                                                                     |
| --------------------- | --------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------ |
| `--include <pattern>` | Yes       | Glob matched against canonical artifact IDs (the directory path under each layer's root, e.g., `finance/invoicing/run-variance-analysis`). When any `--include` is given, only artifacts matching at least one include pattern are synced. |
| `--exclude <pattern>` | Yes       | Glob matched against canonical artifact IDs. Applied after the include set; a matching pattern removes the artifact.                                                                                                                       |
| `--type <type>[,...]` | No        | Restricts to a comma-separated list of artifact types.                                                                                                                                                                                     |

Patterns use the same glob syntax as `DOMAIN.md include:` (§4.5.2): `*` matches a single path segment, `**` matches recursively, and brace expansion `{a,b}` works. A bare ID (`finance/invoicing/run-variance-analysis`) matches that artifact exactly.

Visibility is enforced before scope filtering. An artifact that the caller cannot see is not eligible to match an include pattern; this is symmetric with how `search_artifacts` behaves and prevents include patterns from leaking the existence of artifacts in invisible layers.

When neither `--include` nor `--profile` is given, the full effective view is the implicit scope (current behavior).

Path-scoped sync is the recommended way to keep a harness's working set small enough to avoid context rot. Two patterns that work well in practice:

- **Per-team profile.** Each team defines a profile that includes its domain plus shared utilities. Developers run `podium sync --profile <team>`.
- **Programmatic curation.** A script uses the SDK to pick artifacts based on context (the current task, semantic search, etc.), then invokes `podium sync --include <id> [--include <id> ...]` to materialize the chosen set. See §9.4.

### 7.5.2 Configuration (`sync.yaml`)

`sync.yaml` configures the registry source, profiles, defaults, and multi-target lists. The same schema is read from up to three file scopes; precedence resolves which value wins per key.

**File scopes.**

| Scope          | Path                                  | Typical content                                                                    |
| -------------- | ------------------------------------- | ---------------------------------------------------------------------------------- |
| User-global    | `~/.podium/sync.yaml`                 | per-developer defaults that follow them across projects (typical: harness, target) |
| Project-shared | `<workspace>/.podium/sync.yaml`       | per-project settings committed to git (typical: registry, profile)                 |
| Project-local  | `<workspace>/.podium/sync.local.yaml` | per-developer overrides on top of the project file; gitignored                     |

The schema is identical at every scope: every field that's valid at user-global is valid at project-shared and project-local. Placement is convention rather than enforcement: a project that wants to pin harness and target across teammates does so by putting those fields in the project-shared file.

**Workspace discovery.** Project-shared and project-local files are discovered by walking up from CWD until a `.podium/` directory is found, mirroring how `git` finds `.git`. The discovered `.podium/` directory is also the home for `overlay/` (workspace local overlay, §6.4) and `sync.lock` (§7.5.3).

**Precedence.** Resolved per-key, highest precedence first:

1. CLI flags
2. `PODIUM_*` env vars
3. `<workspace>/.podium/sync.local.yaml`
4. `<workspace>/.podium/sync.yaml`
5. `~/.podium/sync.yaml`
6. Built-in defaults

**Profile merge.** Profiles are additive across files (union by profile name). On name collision, the higher-precedence file's definition wins entirely (whole-profile overwrite, no field-level merge inside a profile). A stderr warning fires only when invoking a profile that has a collision (`podium sync --profile X` with multi-defined `X`); a sync against a non-colliding profile stays quiet. `podium config show` (§7.7) always surfaces collisions for debugging.

**Schema:**

```yaml
defaults:
  registry: https://podium.acme.com # see "Registry source" below — accepts URL or filesystem path
  harness: claude-code
  target: ~/.claude/
  profile: project-default # default profile when --profile is not passed
  verify_signatures: always # never | always — see §4.7.9
  on_unparseable: keep # keep | remove — see §13.11.3

# Harness listing budgets (§7.5.8), keyed by adapter value.
listing_budgets:
  claude-code:
    max_chars: 12000
    max_entry_chars: 1024
    check: error # off | warning | error

profiles:
  project-default:
    include:
      - "finance/**"
      - "shared/policies/*"
    exclude:
      - "finance/**/legacy/**"
    type: [skill, agent]
  oncall:
    include: ["platform/oncall/**", "shared/runbooks/*"]
    target: ~/.claude-oncall/ # overrides the default target

# Multi-target list selected via --config (without --profile).
# Each entry runs as a separate sync with its own scope and target.
targets:
  - id: claude-code
    kind: workspace # the default; materializes the project-files layout
    harness: claude-code
    target: ~/.claude/
    profile: project-default
  - id: codex-runbooks
    harness: codex
    target: ~/.codex/
    include: ["shared/runbooks/**"]

  - id: acme-agents
    kind: marketplace # renders the marketplace emitters (§7.8)
    harnesses: [claude-code, codex, cursor]
    target: ./build/acme-agents # the working directory the checkout lands in
    git:
      remote: git@github.com:acme/agent-marketplace.git
      branch: main
    commit_message: "Sync Podium catalog ({{.ChangedCount}}) {{.Timestamp}}"
    identity: publisher@acme.com # or inherited from defaults.identity
    plugins:
      - name: finance-pack
        include: ["finance/**"]
    workflow:
      prepare:
        - run: ["git", "clone", "$PODIUM_GIT_REMOTE", "$PODIUM_WORKDIR"]
      publish:
        - run: ["git", "-C", "$PODIUM_WORKDIR", "add", "-A"]
        - run: ["git", "-C", "$PODIUM_WORKDIR", "commit", "-m", "$PODIUM_COMMIT_MESSAGE"]
          skip_if_no_changes: true
        - run: ["git", "-C", "$PODIUM_WORKDIR", "push", "origin", "$PODIUM_GIT_BRANCH"]
```

`defaults.verify_signatures` sets the §4.7.9 signature policy that the MCP server, server-source `podium sync`, and the language SDKs apply when no higher-precedence source sets it (§4.7.9 gives the order, and that order includes the MCP server's own configuration and an SDK constructor argument). Each consumer resolves the key across the three file scopes by the precedence above, discovering the workspace by the same walk up from CWD, so a project-local `sync.local.yaml` value overrides a project-shared one. A `podium sync --config <path>` run starts the walk at the directory that contains the configuration file's `.podium/` directory, the workspace its multi-target planning uses, so the policy does not depend on the directory the run starts in. When no source sets a policy, the default is the one §4.7.9 states for that consumer. It is the only signing-related key in this block: verification key material is resolved from the environment and from the registry's key file, in the order §4.7.9 states, and is never written to or read from `sync.yaml`.

`listing_budgets` configures the §7.5.8 listing check per adapter value. Entries merge by adapter value across the three file scopes, and within an entry each key resolves by the precedence above. A key that no scope sets takes the §7.5.8 default. An entry is invalid when it names an adapter this binary does not register or names `none`, sets `max_chars`, `entry_overhead_chars`, or `max_entry_chars` to an integer below 1, sets an empty `types` list, or sets `check` to a string other than `off`, `warning`, or `error`, including the empty string `""`. A value whose YAML type does not match its key is not an invalid entry. The YAML type is the value's resolved tag: `max_chars`, `entry_overhead_chars`, and `max_entry_chars` take an integer, so `1.5` and `abc` do not match; `check` takes a string, so `1` and `true` do not match; and `types` takes a list of strings. A null value leaves its key unset. A value of the wrong type makes the file that holds it fail to load in the commands that read the merged configuration, which are `podium sync`, `podium status`, `podium login`, `podium logout`, and the `podium layer register`, `podium layer reingest`, and `podium layer watch` commands. A one-shot, `--dry-run`, `--watch`, or `--config` sync that reads the file then exits 1, and `podium sync --check` reports the load error and exits 1. `podium sync override` ignores a file that does not load and uses the §7.5.8 defaults. `podium status`, `podium login`, `podium logout`, and those `podium layer` commands treat the file as they treat any `sync.yaml` that does not load, and take no value from the merged configuration. The MCP server, the in-process bridge, the §4.7.9 signature-policy resolution, and `podium config show` (§7.7) do not decode `listing_budgets`, so a value of the wrong type leaves the registry, the version pin, and the signature policy they read from the file unchanged, and `podium config show` displays the file's other keys as before. `podium sync save-as` (§7.5.6) writes the `listing_budgets` block back with the keys and values it read, and writes each alias in the block as a copy of the value the alias names, so the written block refers to no anchor outside it. A block that holds an alias to a node enclosing that alias makes `podium sync save-as` fail without writing. A sync whose harness has an invalid entry exits 2 before it resolves the view, including `podium sync --preview` (§3.5), which computes no listing, and the message names the adapter and, when a key holds an invalid value, the key. A sync that sets no harness runs the `none` adapter (§6.2), so an entry for `none` is invalid for it. A `podium sync override` that re-materializes (§7.5.5) exits 2 on an invalid entry for its harness before it records a toggle. An override that does not re-materialize validates no entry. An invalid entry for another harness does not affect the run. A `podium sync --config <path>` run resolves `listing_budgets` from the three file scopes, discovering the workspace from the configuration file's `.podium/` directory as `defaults.verify_signatures` does, and an invalid entry for the harness of any `kind: workspace` target exits 2 before the first target runs, with or without `--check`.

**Registry source.** `defaults.registry` accepts either a URL or a filesystem path; the client adapts:

- **URL** (`http://` / `https://`): the client speaks HTTP to that registry server. All consumer paths (MCP server, SDKs, `podium sync`, read CLI) work.
- **Filesystem path** (relative or absolute): `podium sync` reads the directory directly, applies layer composition (§4.6), and materializes through the configured harness adapter. The path is interpreted as either a filesystem-registry root (each subdirectory is a `local`-source layer; ordering follows §13.11.1) or a single-layer directory (one `local`-source layer rooted at the path); the choice is governed by `<registry-path>/.registry-config` (`multi_layer: true` opts into filesystem-registry mode). The same `multi_layer:` flag tells the standalone server's `--layer-path` (§13.10) to treat the directory as a filesystem-registry root rather than a single layer, so `podium sync` and the standalone server reach matching interpretations of the same path. **`podium sync` is the only consumer that works against a filesystem registry.** The MCP server and the SDKs require a server source. See §13.11 for the full filesystem-registry description.
- **Unset across all scopes**: `config.no_registry` error. The client points the user at `podium init` to configure one. There is no implicit workspace fallback; `podium sync` will not auto-detect `.podium/registry/` without explicit config.

Override an inherited URL with a filesystem path by setting `defaults.registry` explicitly at a higher-precedence scope (typically the project-shared file). Normal precedence applies; no magic-value semantics.

**Resolution rules.**

- **Profile lookup.** `--profile <name>` selects an entry under `profiles:`. The profile's fields are merged on top of `defaults:`.
- **CLI override.** Explicit CLI flags override the resolved profile (and defaults) for the same field. `--include` and `--exclude` on the CLI replace the profile's lists rather than appending; if you need additive composition, define a new profile.
- **Multi-target mode.** `podium sync --config <path>` (without `--profile`) iterates `targets:` and runs one sync per entry. Each entry can name a `profile:` (resolved as above) or specify `include`/`exclude`/`type` inline. Each target writes its own `<target>/.podium/sync.lock`; the multi-target invocation does not introduce shared state across targets.
- **Profile composition.** Profiles do not reference other profiles; nesting is intentionally absent. A team that wants an "extended" profile defines a new entry with the combined include/exclude lists.
- **Validation.** `podium sync --check` validates the merged config against the schema and reports unresolved profile references, malformed globs, target collisions, profile-name collisions across scopes, and every invalid `listing_budgets` entry (warning, not error).

A `targets:` entry carries a `kind:` field that selects its output format. `kind: workspace` is the default and materializes the project-files layout into the target directory, the layout the harness reads directly. `kind: marketplace` renders the harness's git-repo distribution layout (§7.8) into the target directory as a working checkout. A `kind: workspace` entry carries the harness, the target directory, and the scope fields (`profile`, `include`, `exclude`, and `type`). A `kind: marketplace` entry carries a harness set (`harnesses`), a git remote and branch, a commit message, a plugin list, and a publishing identity. Both kinds may carry a `workflow:` of `prepare` and `publish` command lists. The marketplace fields are rejected on a `kind: workspace` entry, and the workspace scope fields, the watch mode (§7.5.4), and the ephemeral overrides (§7.5.5) are rejected on a `kind: marketplace` entry. The publishing identity is the §4.6 effective-view principal whose visibility defines what reaches the marketplace, and a marketplace target inherits it from an optional `defaults.identity` when it sets none of its own. A configuration that declares only `kind: workspace` targets, or omits `kind` entirely, behaves exactly as before, because `kind` defaults to `workspace`.

A `kind: workspace` target's `prepare` and `publish` commands, and each phase's on_error cleanup list, receive these injected variables: `$PODIUM_WORKDIR`, the target directory made absolute against the working directory of the `podium sync` process; `$PODIUM_TARGET_ID`, the target entry's `id`, which is the workspace counterpart of the marketplace `$PODIUM_OUTPUT_ID` (§7.8); and `$PODIUM_REGISTRY`, the registry source the run resolves under the precedence above: the `--registry` flag, then the `PODIUM_REGISTRY` environment variable, then `defaults.registry`. A relative filesystem path from any of these sources resolves against the workspace as §13.11.2 describes, and a URL passes through unchanged, so the value is a URL or a filesystem path. The `publish` phase and its on_error list also receive `$PODIUM_CHANGED`, defined below; the `prepare` phase and its on_error list do not. Podium injects no other variable into a workspace workflow. The commands inherit the ambient environment as §7.8 describes for the marketplace pipeline. A workspace target's workflow runs only on a materializing run, and `--dry-run` and `--check` neither run nor print its commands.

A workflow's `publish` phase receives `$PODIUM_CHANGED` for both target kinds, with one meaning. The variable is `true` when materialization altered at least one compared path in the target directory, and `false` otherwise. The compared paths are the paths the run materializes and the `materialized_path` entries of the target's prior lock file that pass the §7.5.3 rule for recorded paths. The comparison reads the compared paths in a starting state, taken when materialization starts after the `prepare` phase, and in a final state, taken after materialization and the stale-file cleanup that follows it. A file the `prepare` phase clones, pulls, or rewrites is therefore part of the starting state. A compared path is altered when its bytes on disk differ between the two states, when it is absent from the starting state and present in the final state, or when it is present in the starting state and absent from the final state. A compared path whose bytes cannot be read in the starting state, or a compared path from the prior lock file that the run does not materialize and whose bytes cannot be read in the final state, counts as altered. For a config-merge or inject file (§6.7), the comparison covers the whole merged file. The lock file is not a compared path. A command that sets `skip_if_no_changes` is skipped when `$PODIUM_CHANGED` is `false`. The `prepare` phase runs before materialization and does not receive the variable, and the `prepare` commands that `--dry-run` prints for a `kind: marketplace` target (§7.8) do not substitute it. For a `kind: marketplace` target, the target directory is the working checkout (§7.8).

A `workflow:` runs only when `podium sync` materializes a target. The MCP server and the in-process bridge read `sync.yaml` for the registry, the profiles, and the version pin, and they never execute a target's `workflow`. A `workflow` command therefore runs with the privileges of the `podium sync` process and never inside the registry server.

### 7.5.3 Lock File (`.podium/sync.lock`)

Every target directory holds its own state in `<target>/.podium/sync.lock`. The lock file is per-target. Multiple `podium sync` invocations against different targets run independently and don't share state. The cache (`~/.podium/cache/`) stays shared across targets (content-addressed); only sync state is per-target.

`.podium/sync.lock` is git-ignored by default. Teams that want a deterministic shared materialization commit it explicitly.

Schema:

```yaml
# <target>/.podium/sync.lock
version: 1
profile: finance-team # null when no profile was used
scope:
  include: ["finance/**", "shared/policies/*"]
  exclude: ["finance/**/legacy/**"]
  type: [skill, agent]
harness: claude-code
target: /Users/alice/.claude/
last_synced_at: 2026-05-05T14:30:00Z
last_synced_by: full # full | watch | override

# Currently materialized artifacts.
artifacts:
  - id: finance/ap/pay-invoice
    version: 1.2.0
    content_hash: sha256:abc123…
    layer: team-finance
    type: agent
    materialized_path: agents/pay-invoice.md
    file_hash: sha256:0a1b2c…
  - id: finance/close/run-variance
    version: 1.0.0
    content_hash: sha256:def456…
    layer: team-finance
    type: agent
    materialized_path: agents/run-variance.md
    file_hash: sha256:3d4e5f…

# Ephemeral overrides applied since the last full sync.
toggles:
  add:
    - id: finance/experimental/new-thing
      version: 0.1.0
      added_at: 2026-05-05T14:35:00Z
  remove:
    - id: finance/ap/legacy-vendor
      removed_at: 2026-05-05T14:36:00Z
```

The lock file is written atomically (`.tmp` + rename) on every sync, watch event, and override invocation. An artifact that materializes more than one file contributes one `artifacts:` entry per file. Each entry records the artifact's `id`, `version`, `content_hash`, `layer`, and `type`, the `materialized_path`, and, for a path the §6.7 config merge shares with the operator, `merge` (`json` for a JSON config merge, `inject` for a marker-based inject). An entry for a file sync writes whole records `file_hash`, the SHA-256 digest of the bytes at `materialized_path` after the run, written as `sha256:` followed by the lowercase hexadecimal digest. A config-merge entry records no `file_hash`, because the cleanup rewrites a config-merge path in place and never removes it. The §7.8 render writes its lock under the same format, with `materialized_path`, `merge`, and `file_hash` per entry. A §13.11.3 sync reads the recorded `type` to apply the scope type filter to an artifact whose manifest no longer parses, and an entry written before `type` was recorded fails any non-empty type filter. The list is ordered by `id`, and the entries an artifact contributes are ordered among themselves by `materialized_path`. The `profile:` field is the **active profile** for that target. `override`, `save-as`, and `profile edit` use it as the default when no `--profile` flag is given. Concurrent writers against the same target's lock file (e.g., two `podium sync --watch` processes pointed at one directory) are undefined; operators are expected to keep a single sync owner per target.

The stale-file cleanup reads each `materialized_path` from the prior lock, and a committed lock is written by whoever can push to its repository, so sync treats a recorded path as untrusted. One rule governs the paths sync records and the paths it reads back: a recorded path is a non-empty relative path separated by `/` with no empty, `.`, or `..` segment, no segment that names `.git` under the aliasing rule below, no backslash, no control character, and no volume name, and it names no sync state under `.podium/`, where a first segment that names `.podium` under the aliasing rule counts as `.podium`; the only `.podium/` subtree that holds materialized files is `.podium/resources/`. Sync neither writes nor records an output path that fails the rule, and names it on standard error. Sync names each prior-lock entry that fails the rule on standard error, leaves it out of the comparison, the cleanup, and the lock it writes, and continues. The cleanup resolves the directories of a recorded path through the symbolic links the §6.6 writer accepts, which are the links that resolve inside the target directory; the target directory may itself be reached through a symbolic link. It removes a recorded path only when the path resolves to a regular file inside the target, the resolved path passes the rule, no directory on the way is a `.podium` directory that is a symbolic link, the path itself is not a symbolic link, and the file's current bytes hash to the entry's `file_hash`. An entry that records no `file_hash`, such as one an earlier release wrote, a file whose bytes hash to another value, including a file whose line endings Git converted on checkout, and a file that cannot be read are left in place and named on standard error with the reason. A workspace sync continues, and the lock it writes omits the entry, so a later sync neither removes the file nor names it again. A §7.8 render fails instead, as §7.8 describes, and a lock entry that names a file the render did not write, such as a forged entry, therefore fails every render until the entry or the file is removed; the render accepts that failure in preference to deleting a file it cannot attribute to itself. A materialized file the operator edited after sync wrote it therefore survives the cleanup when its artifact leaves the scope. A path that no longer exists has nothing to compare, and its empty parent directories are removed as described next. It never removes a directory recursively, and it removes a parent directory only while that directory is empty, stopping at the directory the last symbolic link names or at the target directory. A config-merge path is rewritten under the same conditions, except that a symbolic link at the path itself is followed when it resolves to a regular file inside the target whose path passes the rule, as the §6.6 writer follows it; the file the link names is rewritten and the link stays. A recorded path that fails these conditions is left in place and named on standard error. A prior-lock path that names, through a symbolic link inside the target, the same file as a path the run writes or keeps is not stale, and the cleanup neither removes nor rewrites it. The §7.5.2 comparison reads a compared path under the conditions of the config-merge rewrite, so a path that fails them cannot be read and counts as altered. Because the cleanup removes a file only when the entry carries the hash of the file's current bytes, a hostile committed lock can direct the cleanup only at a regular file inside the target whose bytes its author can predict. Such a file is an unmodified file committed to the same repository, which a push to that repository can remove as well, or a file with predictable content, such as an empty file, a `.gitkeep`, or a standard license text, whether or not it is tracked. A file whose bytes the lock's author cannot predict, such as a file with local edits, stays in place.

**Aliasing rule for `.git` and `.podium`.** A filesystem can resolve a name whose bytes differ from `.git` to the `.git` directory, and a workspace written on one platform can be committed and checked out on another, so Podium compares names under this rule on every platform. The rule follows the checks Git applies under `core.protectHFS` and `core.protectNTFS`. A path segment names `.git` when either of the following holds:

- The segment, read as UTF-8 up to its end or up to the first U+0000 or byte sequence that Git does not accept as UTF-8 (a malformed, overlong, or surrogate encoding, a code point above U+10FFFF, U+FFFE, or U+FFFF), and with the code points U+200C through U+200F, U+202A through U+202E, U+206A through U+206F, and U+FEFF removed, is `.git` with its ASCII letters in either case. A segment such as `.git` followed by the byte `0xFF` therefore names `.git`. HFS+ ignores those code points when it compares names, and a case-insensitive filesystem folds case, so `.GIT` and `.git` preceded by U+200C both resolve to `.git`.
- The segment begins with `.git` or `git~1`, with its ASCII letters in either case, and the rest of the segment is empty, holds only spaces and periods, or holds spaces and periods followed by `:` or `\` and any further characters. NTFS strips trailing spaces and periods, `GIT~1` is the 8.3 short name of `.git`, and a `:` opens an alternate data stream, so `.git.`, `GIT~1`, and `.git::$INDEX_ALLOCATION` all resolve to `.git`.

`GIT~2` and later short names do not name `.git`, because Git creates `.git` first in its directory, where it takes the short name `GIT~1`. A segment names `.podium` under the same conditions with `podium` in place of `git` and with `podium~1` through `podium~4` in place of `git~1`, because `.podium` holds no fixed place in its directory. A segment also names `.podium` when its first eight characters are a fallback short name, which is `po` in either case, zero to four hexadecimal digits, `~`, and decimal digits of which the first is not `0`, and the rest of the segment satisfies the second condition. Names such as `.gitignore`, `.github`, `.gitkeep`, `git`, and `.podiums` name neither. The rule governs recorded paths, so the §6.6 writer applies it to every path it writes and the stale-file cleanup applies it to every path it reads back. It also governs canonical artifact IDs (§4.2), bundled resource paths at ingest (§4.4), and the paths the SDK `materialize()` writes (§7.6).

Sync writes its own state under `.podium/` (the lock, `sync.yaml` and `sync.local.yaml`, and the §7.8 change summary), and reads its lock, only when `.podium` is a directory and not a symbolic link. When `.podium` is a symbolic link or not a directory, `podium sync`, `podium sync override`, `podium sync save-as`, `podium profile edit`, and `podium init` in a workspace fail with an error that names `.podium` and states that it must be a directory, before they write anything, and a §7.8 render fails the same way. Sync writes each state file through a temporary it creates exclusively, so a temporary name that exists as a symbolic link is never written through; a leftover regular temporary is removed first, and any other file at the temporary name fails the write. The rename replaces a symbolic link at the file itself. A lock that is a symbolic link is read only when it resolves to another regular file inside `.podium/`, or to a regular file inside the target whose path passes the rule for recorded paths. A lock that cannot be read, such as a lock link that resolves elsewhere or a lock that does not parse, is named on standard error, and the run proceeds as if no prior lock existed. `podium profile edit` and `podium sync save-as` read `sync.yaml` under the same condition before they rewrite the file, and fail when it cannot be read.

The target directory is created if it doesn't exist. The same is true for `<target>/.podium/`. `podium sync` errors only when the target path exists but is not writable.

### 7.5.4 Watch Mode and Toggle Persistence

Manual `podium sync` and `podium sync --watch` treat the lock file's `toggles:` section differently:

- **Manual sync** (`podium sync`, no `--watch`): re-resolves the profile, rewrites the target, **clears `toggles` in the lock file**. A manual sync is the operator's "reset to baseline" gesture.
- **Watch mode** (`podium sync --watch`): long-running. On startup it materializes `profile + toggles from the lock file`, so any overrides from a previous session survive. On every registry change event (`artifact.published`, `artifact.deprecated`, `layer.config_changed`), the watcher re-resolves the profile, applies toggles on top, and updates the lock file. Toggles persist across events and across watcher restarts. The registry delivers a watcher only the events the §7.6 change-event stream visibility rule admits for its caller.
- **Watch scope.** Watchers honor the active scope filters; events for artifacts outside the scope are ignored.

Each watcher is workspace-local. Two `podium sync --watch` processes in two different folders run independently, each against its own lock file.

### 7.5.5 Ephemeral Override (`podium sync override`)

`podium sync override` is for on-the-fly toggling without touching `sync.yaml`. Toggles live in the target's `.podium/sync.lock` (`toggles.add` / `toggles.remove`) and are reset by the next manual `podium sync`. They survive watcher events.

Two modes on a single command:

```bash
# TUI: launches a checklist over the resolved set + everything else the caller can see
podium sync override

# Batch: --add and --remove are repeatable, exact IDs only
podium sync override --add finance/experimental/new-thing
podium sync override --remove finance/ap/legacy-vendor
podium sync override --add finance/foo --add finance/bar --remove finance/baz

# Preview without writing
podium sync override --add finance/foo --dry-run

# Clear all toggles in the current target
podium sync override --reset
```

**TUI mode** (no flags). Renders the caller's effective view as an expandable tree (domains as nodes, artifacts as leaf checkboxes). Each entry is annotated with its current state (already materialized, excluded by the profile's `exclude`, etc.) and the layer it comes from. The user toggles items; on quit, the TUI applies the diff to the target directory and updates the lock file.

**Batch mode** (with flags). `--add <id>` fetches and writes the artifact through the active harness adapter, just like a full sync would; the entry lands in `toggles.add`. `--remove <id>` deletes the artifact's materialized files from the target; the entry lands in `toggles.remove` (and is removed from `toggles.add` if it was there). Repeatable. The pair is idempotent: running `--add` on something already materialized is a no-op with a warning.

**Scope.** Override operates on any artifact the caller's identity can see, regardless of the active profile's include/exclude. Visibility filtering still applies; the caller can't `--add` something they can't see. This is the point of override: bring in (or drop) artifacts the profile didn't think of.

**`--reset`** clears `toggles` in the lock file and re-applies the profile's resolved set, dropping artifacts that were `add`ed and re-materializing artifacts that were `remove`d. Equivalent to running a manual `podium sync`.

### 7.5.6 Saving Toggles as a Profile (`podium sync save-as`)

After working with overrides for a while, an operator can capture the current materialized set as a YAML profile:

```bash
# Save the current materialized set as a new profile in .podium/sync.yaml
podium sync save-as --profile finance-team-v2

# Update an existing profile in place
podium sync save-as --profile finance-team --update

# Print the proposed YAML diff without writing
podium sync save-as --profile finance-team --update --dry-run
```

`save-as` reads the current lock file (`scope` + `toggles`), renders an equivalent `include` / `exclude` / `type` block, and writes it to `sync.yaml`. The mapping:

- Existing scope `include` and `exclude` carry over verbatim.
- Each `toggles.add` entry becomes an `include:` entry pinned to the exact ID.
- Each `toggles.remove` entry becomes an `exclude:` entry pinned to the exact ID.
- Type filter carries over.

After `save-as` succeeds, the target's lock file `toggles:` is cleared (the toggles are now part of the profile's scope). If `.podium/sync.yaml` doesn't exist yet, `save-as` creates it with the new profile and an empty `defaults:` block.

### 7.5.7 Editing Profiles Permanently (`podium profile edit`)

A separate command for permanent edits to entries in `sync.yaml`. Distinct from `podium sync override`, which is ephemeral.

```bash
# TUI for the active or named profile
podium profile edit
podium profile edit finance-team

# Batch: add/remove patterns to/from include or exclude
podium profile edit finance-team --add-include "finance/new-thing/**"
podium profile edit finance-team --remove-exclude "finance/old-deprecated/**"

# Print proposed YAML diff without writing
podium profile edit finance-team --add-include "finance/foo" --dry-run
```

`podium profile edit` modifies `sync.yaml` in place, preserving formatting and comments around the edited keys (round-trip via a comment-preserving YAML parser). It does not touch the target directory or any lock file. To apply the change to a workspace, run `podium sync` afterwards. If `.podium/sync.yaml` doesn't exist, `podium profile edit <name>` creates it with the named profile and an empty `defaults:` block; `podium profile edit` (no name) errors and asks the user to specify a name.

The flag names are distinct from `podium sync --include` / `--exclude` (ephemeral scope flags applied at sync time) and from `podium sync override --add` / `--remove` (ephemeral toggles on exact IDs). `podium profile edit` writes patterns into the profile YAML; the other two never touch `sync.yaml`.

### 7.5.8 Harness Listing Budget

Some harnesses place the name and description of each installed skill in a listing in the model's context and limit the listing's size. The harness's documentation (§6.7) defines whether a limit exists, how it is derived, and what the harness does above it. A harness can shorten descriptions or omit entries without reporting an error.

`podium sync` estimates the listing that each `kind: workspace` target contributes and compares it with the budget that `listing_budgets` (§7.5.2) configures for the target's adapter. The estimate runs on a one-shot sync, on `--dry-run`, on each `--watch` cycle, on each `kind: workspace` target of a `--config` run including under `--check`, and on the re-materialization of `podium sync override` (§7.5.5). It covers the artifact set the run materializes, after the scope filters (§7.5.1), the toggles, the workspace overlay (§6.4), and the `target_harnesses` exclusion (§4.3). The listing a harness builds can also hold skills from sources outside the target, such as user-level directories and plugins, so the estimate covers the entries the target contributes and is a lower bound on the harness's listing.

The entries are the artifacts of that set whose type is in `types` and counts for the target's adapter, other than a skill whose `invocation` is `user` (§4.3.4), which is never an entry. The `opencode` and `gemini` adapters write such a skill as the harness's command file and write no `SKILL.md` for it, and the other adapters that write it add the harness's user-only skill control (§6.7), so leaving it out keeps the estimate a lower bound whether or not a harness lists a skill that carries that control. A type counts for an adapter unless the §6.7.1 matrix marks the adapter ✗ for it, reading a `rule` from the `rule_mode: always` row, a `hook` from the `hook_event` row, and every other type from its type row. A type the matrix does not grade, such as an extension type (§9), counts for every adapter. An entry's name is the last segment of its canonical identifier, which for a skill equals its `SKILL.md` `name` (§4.3.4). Its description is the `SKILL.md` `description` for a skill and the `ARTIFACT.md` `description` for any other type. The listing cost is the sum over the entries of the Unicode code points in the name, the code points in the description, and `entry_overhead_chars`. The run reports an excess when the cost exceeds `max_chars`. When `max_entry_chars` is set, the run also reports each entry whose description has more code points than `max_entry_chars`. The report compares Podium's estimate with the configured budget. It does not predict which entries a harness shortens or omits, because that depends on the harness version and on per-user state that Podium cannot observe.

| Key | Meaning | Default |
| --- | --- | --- |
| `max_chars` | Listing budget, in code points | `8000` |
| `entry_overhead_chars` | Code points counted per entry for the harness's separators and formatting | `5` |
| `max_entry_chars` | Description length, in code points, above which an entry is reported | `1536` for `claude-code`; unset (no per-entry report) for every other adapter |
| `types` | Artifact types that count as entries | `[skill]` |
| `check` | `off`, `warning`, or `error` | `warning` |

The defaults are the same for every adapter except `max_entry_chars`. The `max_chars` default corresponds to a listing of 1% of a 200,000-token context window at about four characters per token, which is how Claude Code sizes its skill listing for a model with that window. A target whose model has a larger window, such as 1,000,000 tokens, sets `max_chars` proportionally higher, and the budgets of the other harnesses are estimates that a deployment sets from the harness's documentation. The `claude-code` default for `max_entry_chars` is the length at which Claude Code shortens an entry's text in its listing. The run computes no listing under `check: off`, for the `none` adapter, which feeds no harness listing, for an adapter for which no type in `types` counts, and for a §7.4 offline-first run that leaves the existing output in place. For `types: [skill]`, the adapters for which no type counts are `claude-desktop`, `claude-cowork`, and `hermes`. The `--json` envelope (§7.5) then carries `listing: null`. Otherwise it carries `listing` as `{harness, budget_chars, cost_chars, entries, over, check, oversized: [{id, chars}]}`. `over` reports whether the cost exceeds `max_chars`, and `oversized` lists the entries above `max_entry_chars` in identifier order and is empty when `max_entry_chars` is unset. The run writes each excess and each oversized entry on standard error, with or without `--json`.

The check never changes what sync writes, and a run writes the same files under every `check` value. Under `check: warning`, a report leaves the exit status unchanged. Under `check: error`, a run that reports an excess or an oversized entry fails after it writes the target, or after it prints the resolved set under `--dry-run`. It fails as §13.11.3 states for a drop: a one-shot sync, `--dry-run`, and `podium sync override` exit 1, and a `--config` run counts the target as failed, including a `kind: workspace` target under `--check`. A `--watch` run reports the cycle and keeps watching, and the cycle counts toward exit status 1 on interrupt (§13.11.4). `podium sync override --dry-run`, and `podium sync override` with no registry configured, run no re-materialization, compute no listing, and validate no `listing_budgets` entry.

The check reads only the artifact set the run resolves. A filesystem-source sync and a server-source sync of the same directory therefore report the same listing when the caller's view admits every artifact (§4.6) and the registry serves the directory's current bytes (§13.11.3).

The estimate covers neither a `kind: marketplace` target (§7.8), whose consumers install a subset of its plugins, nor the skills that `load_artifact` materializes one at a time into a directory the host chooses (§6.6). No sync of a target resolves either.

## 7.6 Language SDKs

Two thin language SDKs are provided, both backed by the registry's HTTP API:

- **`podium-py`** (PyPI): for Python orchestrators. Used by LangChain consumers, OpenAI Assistants integrations, custom build/eval pipelines, and notebook environments.
- **`podium-ts`** (npm): for TypeScript / Node orchestrators. Used by Bedrock Agents, custom Node-based agent runtimes, and Edge runtime integrations.

**Require a server-source registry.** Both SDKs speak HTTP and do not work against a filesystem-source registry (§13.11).

Surface area:

```python
from podium import Client

# from_env reads PODIUM_REGISTRY, PODIUM_IDENTITY_PROVIDER,
# PODIUM_OVERLAY_PATH, etc. Constructor params override env values.
client = Client.from_env()

# Or pass explicitly:
client = Client(
    registry="https://podium.acme.com",
    identity_provider="oauth-device-code",
    overlay_path="./.podium/overlay/",   # workspace local overlay (§6.4)
)

# Discovery
domains = client.load_domain("finance/close-reporting")
candidates = client.search_domains("vendor payments", top_k=5)
results = client.search_artifacts("variance analysis", type="skill")

# Full filter surface: type, tags, scope, top_k, session_id
results = client.search_artifacts(
    "variance analysis",
    type="skill",
    tags=["finance", "close"],
    scope="finance/close-reporting",
    top_k=10,
    session_id=session_id,
)

# Type-specific lookups
agents = client.search_artifacts("payment workflow", type="agent")
skills = client.search_artifacts("style guide", type="skill")
mcp_servers = client.search_artifacts(type="mcp-server")

# Browse: no query, scope only — list artifacts in a domain
browse = client.search_artifacts(scope="finance/ap", top_k=50)
print(f"showing {len(browse.results)} of {browse.total_matched} artifacts in finance/ap")

# Load (in-memory or to disk)
artifact = client.load_artifact("finance/close-reporting/run-variance-analysis")
print(artifact.manifest_body)
artifact.materialize(to="./artifacts/")  # canonical layout: ARTIFACT.md unless it equals the §4.3.4 synthesized document, SKILL.md for a skill, and bundled resources

# Streaming change events for sync use cases
for event in client.subscribe(["artifact.published", "artifact.deprecated"]):
    ...

# Cross-type dependency walks (for impact analysis in custom tooling)
deps = client.dependents_of("finance/ap/pay-invoice")
```

`materialize()` writes the artifact under `<to>/<id>/` in the canonical layout, which is the output of the `none` harness adapter. A segment of the canonical ID or of a resource path that names `.git` under the §7.5.3 aliasing rule, `.git` itself included, raises a materialize error before any resource is fetched or any file is written. `<to>` itself is not checked. The SDKs do not embed the harness adapters (§2.2). A consumer that needs harness-native files runs `podium sync --harness <name>` (§7.5) or loads through the MCP server (§6.7). The `harness` argument of `materialize()` accepts only `none`, and omitting it is equivalent to `none`. Any other value raises an argument error before any resource is fetched or any file is written. On a §7.6.2 bulk-load item the argument is checked before the item's status, so an `error` item called with an invalid `harness` raises the argument error rather than the item's registry error.

Identity providers, the cache, visibility filtering, layer composition, and audit are all the same as in the MCP path; the SDK is just a different transport. Identity provider plug-points are exposed; custom providers register through the same interface as the MCP server's. The SDK runs the §4.7.10 delivery check the MCP server runs, with the signature-policy default and the verifier §7.6.3 states.

**Change-event stream visibility.** `client.subscribe(...)` reads the registry's change-event stream, which the §7.5.4 watcher also reads. The registry resolves the subscriber's identity and tenant once, when the stream opens. It evaluates each event no earlier than the event's first delivery to a subscriber, against the stored layer visibility and the group membership it reads once for that event and applies to every subscriber of the event, so a visibility change made before that first evaluation governs the event's delivery to every subscriber. The registry records, with each event it places on the stream, the tenant and the layer or layers the event concerns; these are not necessarily fields of the event's `data`. The registry delivers an event to a subscriber only where the event's recorded tenant is the subscriber's tenant and the §4.6 evaluator reports a layer recorded for the event visible to the subscriber. On `artifact.published` and `artifact.deprecated`, the subscriber's §6.3.1 path scopes must also permit discovering the artifact the event names, and on `domain.published` they must permit the domain path it names. A `layer.config_changed` recorded for a `register`, `update`, `restore`, or `unregister` is also delivered to a subscriber that could see the layer under the visibility the layer held before the change, so a subscriber that loses sight of a layer, or whose visible layer is unregistered, receives the event that withdraws it. A `layer.config_changed` recorded for a `reorder` is delivered to a subscriber that can see at least one reordered layer, and the `layer` value delivered to that subscriber names, in reorder sequence, only the reordered layers that subscriber can see. An event the registry cannot evaluate is withheld; this covers an event whose tenant's layer list cannot be read, an event published with no layer, and an event published with no tenant. A withheld event leaves no trace on the stream and is reported through no §6.10 error code, on the same footing as §4.5.5, and the keepalive line reaches every subscriber. The §4.6 public-mode and no-identity bypasses apply on the same terms: the evaluator reports every layer visible, so a subscriber there receives every event of its tenant that its scopes permit. Outbound webhook receivers are governed by §7.3.2. A holder of the §4.7.2 admin role receives what its own §4.6 view admits. This differs from the §7.3.1 layer read visibility rule, because the stream wakes re-resolution of the subscriber's own §4.6 view and the §4.7.2 override is a per-use, audited diagnostic; a reorder event's `layer` value can therefore name fewer layers than the admin's own reorder response reports.

The SDKs deliberately do not implement the MCP meta-tool semantics (the agent-driven lazy materialization). Programmatic consumers know what they want; they don't need an LLM-mediated browse interface. If a programmatic consumer wants lazy semantics, it can call `load_artifact` lazily in its own code.

### 7.6.1 Read CLI

For shell pipelines and language-agnostic scripts that don't want to take a Python or Node dependency just to read the catalog, the same read operations are exposed as `podium` subcommands. Each maps 1:1 to the corresponding SDK call and uses the same identity, cache, layer composition, and visibility filtering server-side.

| Command                       | Maps to                                    | Behavior                                                                                                                                                                         |
| ----------------------------- | ------------------------------------------ | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `podium search <query>`       | `Client.search_artifacts(...)`             | Hybrid search over artifacts. Flags `--type`, `--tags`, `--scope`, `--top-k` mirror the SDK args. Returns ranked descriptors.                                                    |
| `podium domain search <query>`| `Client.search_domains(...)`               | Hybrid search over domains. Flags `--scope`, `--top-k` mirror the SDK args. Returns ranked domain descriptors.                                                                   |
| `podium domain show [<path>]` | `Client.load_domain(path)`                 | Domain map for `<path>` (or root when no path is given).                                                                                                                         |
| `podium artifact show <id>`   | `Client.load_artifact(id)` (manifest only) | Prints the manifest body and frontmatter to stdout, and the §4.7.4 deprecation warning to stderr when the registry returns one. In the default output it also prints the §7.2 `package_digest` member to stderr when the registry returns it, and under `--json` the envelope carries the member instead. Runs no §4.7.10 delivery check. **Does not materialize bundled resources**; for that, use `podium sync --include <id>`. Flags: `--version`, `--session-id`.  |

Output formats:

- **Default**: human-readable rendering. Search results are a ranked table prefixed with `Showing N of M results` so the user can tell when more matched than were rendered; domain trees are nested bullets; manifests are printed as the markdown body with frontmatter at the top.
- **`--json`**: structured envelope with stable keys, designed to be piped into `jq`. Schemas:

  ```json
  // podium search ... --json
  { "query": "...",
    "total_matched": 47,
    "results": [ { "id": "...", "type": "...", "version": "...",
                   "score": 0.83, "frontmatter": { ... } }, ... ] }

  // podium domain search <query> --json
  { "query": "...",
    "total_matched": 8,
    "results": [ { "path": "...", "name": "...",
                   "description": "...", "keywords": ["...", "..."],
                   "score": 0.87 }, ... ] }

  // podium domain show <path> --json
  { "path": "...",
    "description": "...",
    "keywords": ["...", "..."],
    "subdomains": [ { "path": "...", "name": "...", "description": "..." }, ... ],
    "notable": [ { "id": "...", "type": "...", "summary": "...",
                   "source": "featured|signal",
                   "folded_from": "<canonical subpath; omitted when not folded>" }, ... ],
    "note": "Notable list reduced from 10 to 4 to fit the response budget." }

  // podium artifact show <id> --json
  { "id": "...", "version": "...", "content_hash": "...",
    "frontmatter": { ... }, "body": "...",
    "deprecated": true, "replaced_by": "...", "deprecation_warning": "...",
    "package_digest": "sha256:..." }
  // deprecated, replaced_by, and deprecation_warning are the §7.2
  // deprecation members, and package_digest is the §7.2 member of that
  // name, each omitted when the registry omits it.
  ```

The CLI and SDK are intentionally interchangeable for these read operations. Pick whichever fits the surrounding code. Both defer to the same `RegistrySearchProvider`, `LayerComposer`, and cache paths server-side; output drift between them is treated as a bug. The exception is the §4.7.10 delivery check, which the SDK runs and the read CLI does not, so an SDK call can refuse with a §6.10 code a record that the read CLI prints.

Example: fully scripted curation without an SDK install.

```bash
podium search "month-end close OR variance" --type skill --top-k 15 --json \
  | jq -r '.results[] | select(.score > 0.5) | .id' \
  | xargs -I{} podium sync --harness claude-code --target ~/.claude/ --include {}
```

### 7.6.2 Bulk Fetch

`load_artifact` works one ID at a time. Programmatic consumers (eval harnesses, batch workflows, custom orchestrators) that need a known set of artifacts up front pay the per-request round-trip N times when iterating. `Client.load_artifacts` is the bulk variant: one HTTP request, one auth check, one visibility composition pass, one transactional snapshot.

```python
artifacts = client.load_artifacts(
    ids=[
        "finance/close-reporting/run-variance-analysis",
        "finance/close-reporting/policy-doc",
        "finance/ap/pay-invoice",
    ],
    session_id=session_id,        # honors the same `latest`-resolution semantics as load_artifact
)

for result in artifacts:
    if result.status == "ok":
        result.materialize(to="./artifacts/")
    else:
        log.warning("skip %s: %s", result.id, result.error.code)
```

**Wire format.** `POST /v1/artifacts:batchLoad` with body `{ids: [...], session_id?, version_pins?: {<id>: <semver>}}`. The request selects no harness, and each `ok` item carries the canonical manifest and resources (§7.6). Response is an array of per-item envelopes:

```json
[
  {
    "id": "finance/close-reporting/run-variance-analysis",
    "status": "ok",
    "type": "skill",
    "version": "1.2.0",
    "content_hash": "sha256:...",
    "sensitivity": "internal",
    "delivery_hash": "sha256:...",
    "delivery_signature": "...",
    "artifact_revision": "2025-01-01T00:00:00.000000Z",
    "frontmatter": "...",
    "manifest_body": "...",
    "skill_raw": "...",
    "resources": [
      { "path": "...", "presigned_url": "...", "content_hash": "..." },
      { "path": "...", "inline": "...", "content_hash": "..." }
    ]
  },
  {
    "id": "finance/restricted/payroll-runner",
    "status": "error",
    "error": { "code": "visibility.denied", "message": "..." }
  }
]
```

The example is illustrative. The **Delivery record** bullet below states the presence and JSON type of each member of an `ok` entry.

**Semantics.**

- **Hard cap:** 50 IDs per batch. The SDK splits larger sets transparently.
- **Visibility:** identical to `load_artifact`. Items the caller cannot see come back as `status: "error"` with `visibility.denied`; no leak about whether the artifact exists in some hidden layer.
- **Session consistency:** with `session_id`, the first occurrence of each `(id, "latest")` in the batch freezes the resolved version for the rest of the batch and session.
- **Partial failure** does not fail the batch. Each item carries its own status.
- **Delivery record:** this bullet is the only statement of the presence and JSON type of each batch-entry member the §4.7.10 procedure reads. An `ok` entry carries the strings `id`, `delivery_hash`, and `artifact_revision`. It carries each other member to which §7.2 "Record fields" maps a delivery-record field as a string under the same name, absent when its value is empty. It carries `delivery_signature` as a string, absent when the registry runs without a signing key. The §4.7.10 procedure reads an absent string as the empty value (step 2). The other members that paragraph names do not describe a batch entry. The entry carries no `manifest_body_url`, `resources_base64`, or `large_resources`, and none of the members §7.2 "Other response members" names. Its `resources` member is an array of reference objects. Each reference carries the strings `path` and `content_hash`. A reference to a resource the registry does not hold inline on the manifest record also carries the string `presigned_url`. Every other reference, including one whose resource also has a copy in object storage, carries its body in the string `inline`, absent when the body is empty, and the boolean `inline_base64`, absent when false. A consumer classifies each reference by §4.7.10 step 2. A consumer verifies the entry by the §4.7.10 procedure (§7.6.3). An entry that fails verification is returned with `status: "error"` and the failure's code.
- **Materialization rate:** each item counts as one load against the §4.7.8 materialization rate of the tenant the request resolves to, as a `load_artifact` request does. Items are charged in request order whatever their outcome, so an item that comes back with `visibility.denied` is charged. When the rate refuses an item, that item and every later item come back as `status: "error"` with `quota.materialize_rate_exceeded`. They are neither loaded nor charged, and they resolve no `latest` version for the session. The items before the refused one are served as usual. A request rejected as a whole, such as one above the hard cap, charges nothing.
- **Bandwidth:** a bundled resource the registry does not hold inline on the manifest record travels via a presigned URL (§4.4) so the response body stays small, and the SDK fetches those resources concurrently after the response. A resource the registry holds inline on the manifest record travels in the reference's `inline` field in place of `presigned_url`, including when a copy of it also exists in object storage, base64-encoded with `inline_base64: true` when its bytes are not valid UTF-8. The registry holds inline every resource at or below the §4.1 inline cutoff, and every resource of a row ingested while no object store was configured (§7.2), so every link it serves names an object the §13.4 stored-row admission read.

**Not exposed as an MCP meta-tool** (§5). The MCP path is agent-mediated and load-on-demand; bulk loading is a programmatic-runtime concern that doesn't belong in the agent's tool list. The MCP server does not call this endpoint. It writes a §6.5 cache entry only from a `load_artifact` response whose §4.7.10 delivery record it has verified (§6.6), and it performs no startup warm-up.

### 7.6.3 Delivery Verification

Both SDKs run the §4.7.10 delivery check on every registry-served `load_artifact` response and every `ok` batch entry, and apply the §4.7.9 policy, its resolution order, and its SDK default to `delivery_signature` with the registry-managed verifier, as the §6.2 `PODIUM_SIGNATURE_PROVIDER` row states. The constructor argument that §4.7.9 names first is `verify_signatures` in Python and `verifySignatures` in TypeScript, and it takes `never` or `always`; any other value fails construction. A non-empty `PODIUM_VERIFY_SIGNATURES` or `defaults.verify_signatures` value other than `never` or `always` fails the client's resolution with an error naming the value and its source, and is never treated as unset. The key-list argument is `verify_keys` in Python and `verifyKeys` in TypeScript, and it takes the `PODIUM_SIGNATURE_VERIFY_KEY` syntax. The client exposes the resolved policy. The client resolves the policy and key set once, before its first registry request, and fails there with `config.signature_provider_unavailable` when the policy is `always` and no usable key resolves. The Python client also fails there with `config.signature_provider_unavailable`, naming the `podium-sdk[verify]` extra, when the policy is `always` and that extra, which provides its Ed25519 verifier, is not installed. The Python client resolves when it is constructed. The TypeScript client resolves in `fromEnv`, or, when constructed directly, before its first registry request, so constructing it reads no file. A single load that fails the check raises an error that carries the §6.10 code, and a failing batch entry follows §7.6.2. A batch response body that fails the §4.7.10 JSON rule makes `load_artifacts` raise, and `loadArtifacts` reject, with a `RegistryError` carrying `materialize.content_hash_mismatch`, and the call returns no entries, including none from a request it already completed for the same call. `materialize()` checks each large resource it fetches against its link's `content_hash` and writes no file of that artifact on a mismatch. An SDK frames a fetched `manifest_body_url` document and its derived body as the fetched bytes (§4.7.10), and returns them as text decoded as UTF-8 with each invalid sequence replaced by U+FFFD. `materialize()` writes that decoded text, so for a document that is not valid UTF-8 the SDK's materialized file differs from the fetched bytes that server-source `podium sync` writes (§4.7.10). The §6.4 overlay path runs no check.

## 7.7 Onboarding: `podium init`, `podium config show`, `podium login`

Three commands cover client-side lifecycle: `podium init` writes a `sync.yaml`; `podium config show` displays the merged result with provenance; `podium login` runs the OAuth flow when the resolved registry is a server. Server-side setup is handled separately by `podium serve` (§13.10), which auto-bootstraps standalone defaults on first run.

### `podium init`

Writes a `sync.yaml`. Default scope is workspace (`<ws>/.podium/sync.yaml`, committed to git); scope flags `--global` and `--local` target the user-global file or the gitignored project-local override file respectively. Idempotent. Refuses to overwrite an existing file without `--force`.

```bash
# Workspace (default) — writes <ws>/.podium/sync.yaml, committed
podium init                                              # interactive wizard
podium init --registry https://podium.acme.com           # set the project's registry
podium init --registry .podium/registry/                 # filesystem source — see §13.11
podium init --standalone                                  # shortcut for --registry http://127.0.0.1:8080
podium init --harness claude-code --target .claude/       # set per-project defaults at init time

# User-global — writes ~/.podium/sync.yaml
podium init --global                                      # interactive
podium init --global --registry https://podium.acme.com
podium init --global --standalone

# Workspace personal override — writes <ws>/.podium/sync.local.yaml (gitignored)
podium init --local
podium init --local --registry https://podium-staging.acme.com
```

Mental model: scope flags (`--global`, `--local`) decide _where the file goes_; value flags (`--registry`, `--standalone`, `--harness`, `--target`) decide _what's in it_. Default scope is workspace because that's the common case; making it implicit keeps the standard onboarding path short.

`--registry <url-or-path>` accepts either a URL (server source) or a filesystem path (filesystem source, §13.11). The flag's value type determines the registry source; there is no separate `--mode` flag.

`--standalone` is a shortcut for `--registry http://127.0.0.1:8080`. It is purely client-side (this command only writes `sync.yaml`); the server itself is started by `podium serve`. For the all-in-one server-and-client bootstrap, use `podium serve` zero-flag (§13.10), which writes both `registry.yaml` and `sync.yaml` and starts serving.

**Workspace mode behavior:**

1. Walks up from CWD to find an existing `.podium/` directory; if none, creates `.podium/` in CWD.
2. Writes `<workspace>/.podium/sync.yaml` with the chosen value flags as `defaults`.
3. Adds `.podium/sync.local.yaml` and `.podium/overlay/` entries to `.gitignore` (creating it if needed) if they aren't already present. A `.gitignore` that is a symbolic link is updated through the link only when it resolves to a regular file inside the workspace that passes the §7.5.3 rule for recorded paths. Any other `.gitignore` link, including one that names no file, is left as it is, and the command prints a warning and skips the step. The `sync.yaml` the command writes follows the §7.5.3 rules for sync's own state.
4. Prints next-step hints (commit `<ws>/.podium/sync.yaml`, run `podium sync` to materialize).

`--global` writes to `~/.podium/sync.yaml` regardless of CWD and does not touch `.gitignore`. `--local` writes to `<ws>/.podium/sync.local.yaml` and assumes the workspace is already initialized.

### `podium config show`

Prints the merged `sync.yaml` with per-key provenance:

```
$ podium config show
defaults.registry:   https://podium.acme.com         (from <ws>/.podium/sync.yaml)
defaults.harness:    claude-code                      (from ~/.podium/sync.yaml)
defaults.target:     .claude/                         (from <ws>/.podium/sync.yaml)
profiles.project-default:
  include:           ["finance/**", "shared/policies/*"]   (from <ws>/.podium/sync.yaml)
  exclude:           ["finance/**/legacy/**"]              (from <ws>/.podium/sync.yaml)
profiles.staging:                                      (defined in <ws>/.podium/sync.local.yaml)
  registry:          https://podium-staging.acme.com
…

Profile collisions: 1 (profiles.staging defined in both ~/.podium/sync.yaml and <ws>/.podium/sync.local.yaml; project-local wins)
```

`--explain <key>` prints just one key with its full resolution chain: which file each scope had, and which won. Useful when the merged output is large.

### `podium login`

Explicit OAuth device-code flow against the resolved registry. Useful when sync is being scripted (auth before the script runs), when re-authing after token expiry, or when the user wants to confirm their identity before doing anything destructive.

```bash
podium login                                    # uses the merged config to find the registry
podium login --registry https://podium.acme.com # override; useful for ad-hoc switches
podium login --no-browser                       # don't auto-open the verification URL
podium logout                                   # clears the cached token from the OS keychain
```

Behavior: resolves the registry from the merged config (or `--registry` flag), prints the verification URL and code to stderr, attempts to open the URL in the system browser, polls the IdP's token endpoint until the user completes the flow or a 10-minute timeout elapses, caches the access + refresh tokens in the OS keychain (per `oauth-device-code` in §6.3), and prints the resolved identity (`sub`, `email`, OIDC groups) on success. Exits non-zero on timeout or denial. The `--no-browser` flag and the `PODIUM_NO_BROWSER` environment variable (truthy: `1`, `true`, `yes`, or `on`) both suppress the browser auto-open for headless and CI environments.

**Multi-endpoint behavior.** Tokens cache in the OS keychain keyed by registry URL. A developer logged into both `https://podium.acme.com` and `https://podium-finance.acme.com` keeps both tokens simultaneously; switching projects (or running `podium login` in any context) authenticates against whichever registry the merged config resolves to. No `podium logout` between project switches required.

`podium login` is a no-op when the resolved registry is a filesystem path, and when the resolved registry URL is `http://127.0.0.1:8080` or `http://localhost:8080`, which the client treats as a no-auth registry whatever that registry configures. In each case it prints a notice and exits.

## 7.8 Marketplace Publishing

A `podium sync` target of `kind: marketplace` (§7.5.2) renders the catalog into a harness-native marketplace repository and runs an operator-configured workflow that pushes it to a git remote. It is a derived, served output downstream of the registry, consistent with the §1.3 direction in which the registry is the served source of truth. Publishing a repository does not make that repository an authoring source: the catalog continues to enter the registry through the §7.3.1 ingest path, and the published repository is a rendered consequence of the effective view. A `kind: workspace` target writes the effective view into a local workspace directory the harness reads; a `kind: marketplace` target renders the same effective view into the git-repo distribution layout the harness imports (the marketplace, extension, package, or tap layout in §6.7), then runs the target's `workflow` to take the rendered tree to the remote.

### Concepts

- **Marketplace output.** A `kind: marketplace` target declared in `sync.yaml` (§7.5.2): a git repository, a harness set, a plugin list, and a workflow.
- **Plugin.** A named bundle of selected artifacts, defined by a scope filter (`include`, `exclude`, `type`), reusing the §7.5.1 selection. A plugin is the cross-harness unit: it renders into each harness's plugin layout in that harness's subtree. Plugin membership is a packaging decision the operator controls. It is not authored or versioned in the catalog.
- **Harness set.** The harnesses an output publishes for. Each listed harness contributes its format's manifest and its content subtree to the output repository, and harnesses that share a format contribute one shared manifest.

### Publish targets

A publish target is a harness with a git-repo distribution: the marketplace, extension, package, and tap formats described in §6.7. The targets are Claude (Code, Desktop, and Cowork), Codex, Cursor, Gemini, Pi, and Hermes. A harness without a git-repo distribution is not a publish target: OpenCode distributes through npm packages, and `none` writes raw canonical output, so both are excluded. A marketplace output whose harness set names an excluded harness is rejected at config validation.

Claude Code, Claude Desktop, and Claude Cowork read the same `.claude-plugin/marketplace.json`, so one Claude marketplace emitter serves all three, and a harness set that names more than one of them yields one Claude marketplace rather than a collision. The Claude, Codex, and Cursor manifests sit at distinct fixed locations, so they coexist in one repository, each read only by its own harness. The Gemini extension occupies the whole repository, and the Hermes tap defaults to a root `skills/` directory, so those two formats resist sharing a repository and an operator may give each its own output.

### Marketplace target schema

The marketplace-output schema (the git remote and branch, the harness set, the commit message, the plugins, and the workflow) is part of the §7.5.2 `sync.yaml` schema, declared on a `kind: marketplace` target entry. The publishing identity is a marketplace target field inherited from `defaults.identity` when the target sets none of its own. Per target the operator sets the destination (`git.remote`, `git.branch`), the harness set, and the plugin list. The git commands live in the target's `workflow` and reference injected variables.

### Plugin composition

A plugin is a named scope filter. The publishing pipeline assigns each selected artifact to its plugin by evaluating the plugin scope filters in declaration order, then renders the artifact's component files into that plugin under the harness subtree. The per-plugin manifest entry is contributed once per plugin keyed by the plugin name rather than once per artifact, so a plugin that bundles several artifacts yields one plugin entry rather than one per artifact. For the tap and package formats (Hermes, Pi), where the install unit is the individual skill, the plugin groups skills into subtrees without changing the install unit.

### Repository layout

A marketplace output renders into one repository. Each format's manifest lives at its fixed location, and per-harness plugin content lives in per-harness subtrees the manifests reference. For the `acme-agents` output above, with the harness set `[claude-code, codex, cursor]`:

```
acme-agents/
  .claude-plugin/marketplace.json        # Claude Code, Desktop, Cowork; references ./claude/<plugin>
  .agents/plugins/marketplace.json       # Codex; references ./codex/<plugin>
  .cursor-plugin/marketplace.json        # Cursor; references ./cursor/<plugin>
  claude/finance-pack/.claude-plugin/plugin.json + skills/ agents/ hooks/ .mcp.json
  codex/finance-pack/.codex-plugin/plugin.json   + skills/ hooks/ .mcp.json
  cursor/finance-pack/.cursor-plugin/plugin.json + skills/ rules/ mcp.json
  claude/security-baseline/...  codex/security-baseline/...  cursor/security-baseline/...
```

Each vendor manifest lists the same plugin set and points its entries at that vendor's subtree through the relative-path or subdirectory plugin source the harness supports. The plugin content is per-harness because the per-plugin manifest filenames and the rule and MCP conventions differ across vendors. A Gemini output writes `gemini-extension.json`, `commands/`, and the context file at the repository root and collapses the plugin set into one extension, so it takes its own output. A Pi output writes a root `package.json` whose `pi.skills` array points at a skills subtree, and a Hermes output writes the skills under the tap's `skills/` directory; both render the `SKILL.md` the harnesses consume. OpenCode and `none` are not publish targets and continue to use `podium sync` for workspace files.

The harness set is the grouping lever: an operator who cannot or does not want to share one repository across two formats declares two outputs. Gemini (one extension per repository) and Hermes (root `skills/`) often take their own output, because each occupies a fixed repository-level location.

### Marketplace emitters

The publishing pipeline selects a marketplace emitter per harness rather than the project-files materialization:

- **Claude (Code, Desktop, Cowork).** One emitter writes `.claude-plugin/marketplace.json` at the repository root and `<subtree>/<plugin>/.claude-plugin/plugin.json` per plugin, with `skills/`, `agents/`, `hooks/`, and `.mcp.json` components. A skill whose `invocation` is `user` (§4.3.4) carries `disable-model-invocation: true` in its `SKILL.md`, and a skill whose authored `SKILL.md` has no top-level `when_to_use` key carries its resolved `when_to_use` there as a top-level string (§4.3.4). The three Claude surfaces consume the one emitted manifest.
- **Codex.** An emitter writes `.agents/plugins/marketplace.json` at the repository root and `<subtree>/<plugin>/.codex-plugin/plugin.json` per plugin, with `skills/`, `hooks/hooks.json`, and `.mcp.json` components. A skill whose `invocation` is `user` carries `skills/<name>/agents/openai.yaml` with `policy.allow_implicit_invocation: false`.
- **Cursor.** An emitter writes `.cursor-plugin/marketplace.json` at the repository root and `<subtree>/<plugin>/.cursor-plugin/plugin.json` per plugin, with `skills/`, `rules/*.mdc`, and `mcp.json` components. A skill whose `invocation` is `user` carries `disable-model-invocation: true` in its `SKILL.md`.
- **Gemini.** An emitter writes `gemini-extension.json` at the repository root, `commands/*.toml`, and the context file, treating the output's plugin set as one extension. Each skill whose `invocation` is `user` becomes `commands/<name>.toml`, and its bundled resources have no extension location and are omitted. A skill whose `invocation` is `any` has no extension component.
- **Pi.** An emitter writes a root `package.json` carrying the `pi-package` keyword and a `pi.skills` array pointing at a skills subtree, with `skills/<name>/SKILL.md` per skill. A skill whose `invocation` is `user` carries `disable-model-invocation: true` in its `SKILL.md`.
- **Hermes.** An emitter writes the tap layout: `skills/<name>/SKILL.md` per skill with its `references/`, `scripts/`, and `assets/`, and no root manifest, matching the tap discovery rule. A skill whose `invocation` is `user` is omitted, because the tap's skills are model-invocable.

Each emitter that carries a JSON manifest (Claude, Codex, Cursor) writes it through the Podium-owned merge so stale entries drop out on re-render, and contributes one marketplace entry per plugin keyed by the plugin name, contributed once per plugin rather than once per artifact. The Hermes tap and the Pi skills subtree carry no merged manifest and reconcile through the sync lock file.

### `podium sync` and the configurable workflow

The multi-target `podium sync --config <path>` run renders each `kind: marketplace` target through a fixed pipeline:

```
prepare (operator commands)  ->  render (Podium)  ->  publish (operator commands)
```

`prepare` is expected to place a checkout of the destination repository at the working directory. `render` materializes each harness's marketplace tree into that working directory through the marketplace emitters above. `publish` is expected to take the rendered tree to the remote. Podium owns config resolution, the effective view, plugin assignment, rendering, reconciliation, change detection, variable injection, command sequencing, logging, and dry-run. The operator's commands own getting the repository to the working directory and taking the result to the remote. The ordering is the reason the phases exist: the checkout must precede the render so the render reconciles against existing repository content, and the commit must follow it. By default Podium allocates the working directory and `prepare` clones into it; a `prepare` phase may instead configure git against an existing checkout, for example a CI checkout step, in which case it configures git or pulls rather than clones. `--dry-run` and `--check` retain their §7.5 meaning. The marketplace fields have no single-target CLI-flag analog, so a marketplace target is reached through the `--config` path (Open questions).

**Injected variables.** Podium passes context to the commands through environment variables rather than by interpreting git state:

- `$PODIUM_WORKDIR`: the per-output working and checkout directory.
- `$PODIUM_OUTPUT_ID`: the marketplace output identifier.
- `$PODIUM_GIT_REMOTE`, `$PODIUM_GIT_BRANCH`: from the output's `git:` block.
- `$PODIUM_COMMIT_MESSAGE`: rendered from `commit_message` with the change count and timestamp.
- `$PODIUM_CHANGED`: whether the render altered the bytes of the checkout, as §7.5.2 defines for both target kinds.
- `$PODIUM_CHANGE_SUMMARY`: a path to a JSON file describing the changed artifacts.
- `$PODIUM_REGISTRY`, `$PODIUM_IDENTITY`, `$PODIUM_HARNESSES`: the registry source (a URL or a filesystem path, as §7.5.2 defines), the publishing identity, and the comma-separated harness set.

**Execution semantics.** A command is an argv list under `run:`, executed directly without a shell, or a string under `sh:`, executed through `sh -c`. The pipeline inherits the ambient environment of the `podium sync` process and adds the injected variables, because git authentication relies on `SSH_AUTH_SOCK`, `GH_TOKEN`, and similar. The pipeline fails fast on the first non-zero exit, with per-command `continue_on_error`, `timeout`, and `skip_if_no_changes`, and an optional per-phase `on_error` cleanup list. `--dry-run` renders into a temporary directory and prints each command with variables substituted without running the `publish` phase. `--check` validates the config only.

**Trust boundary.** These commands run as subprocesses with the operator's privileges and ambient credentials. They are unrelated to the `MaterializationHook` SPI (§6.6), which is sandboxed to forbid subprocesses, network, and writes outside the destination, and they are unrelated to the `hook` artifact type. A `workflow` executes only on the `podium sync` CLI path and never inside the registry server or the MCP server (the §7.5.2 workflow-execution boundary). The commands live on `sync.yaml` target entries whose project-shared scope is committed to git (§7.5.2). Whether a project-shared `sync.yaml` workflow needs a trust gate is an open decision (Open question 1). A server-side publisher is out of scope.

### Rendering identity and effective view

The published marketplace reflects the publishing identity's effective view (§4.6) intersected with the plugin scope filters. A `kind: marketplace` target carries `identity` so the operator selects the principal whose visibility defines what reaches the marketplace. A principal that can see restricted layers would render them into the output, so the publishing identity is a security-relevant setting, and a public marketplace is published under an identity scoped to the artifacts intended for it.

### Reconciliation

Re-rendering an output is idempotent. The materialization writer and the sync lock file remove files for artifacts that left the view, and the JSON manifests merge with the Podium-owned tag so stale entries drop out. The lock is committed with the rendered tree, so the cleanup applies the §7.5.3 rule for recorded paths, and a lock pushed to the repository cannot direct a removal or a rewrite outside the checkout. Before it writes anything, the render applies the §7.5.3 checks to every stale standalone path of the committed lock. When the `file_hash` check does not admit a removal (the entry records no `file_hash`, the file's bytes do not match it, or the file cannot be read), the render fails the target before it writes the rendered tree, before it removes any file, before it rewrites the lock, and before the publish phase runs, so a reused checkout keeps its tree and its lock. A removal that passes the checks but fails during the cleanup, such as a removal from a read-only directory, also fails the target, before the lock is rewritten and before the publish phase, so the lock keeps the entry. The error names every such file with its reason and directs the publisher to remove the file from the repository by hand, to restore the bytes the render wrote, or, when the render did not write that file, as with a forged entry, to remove the entry from `.podium/sync.lock`, and then to commit the change. A lock entry that names a file the render did not write therefore fails every render until the entry is removed; the render accepts that failure in preference to deleting a file it cannot attribute to itself. A render that kept the file and published would leave an artifact that left the view in the repository: the lock is not a compared path (§7.5.2), so the publish phase could skip the commit, and every later render would read the same committed lock and keep the file again. Any file in the checkout, a symbolic link included, can come from the repository. The render writes through the §6.6 writer and writes its state under the §7.5.3 rules, so a committed symbolic link at a temporary name, at `.podium`, at a directory that resolves into `.git` or into the sync state, or at a config-merge or inject target that resolves outside the checkout, into `.git`, or into the sync state fails the render before the write rather than directing a write outside the checkout or folding an outside file into the rendered tree. The git diff after a render is the catalog delta, so `skip_if_no_changes` suppresses an empty commit when the delta is empty.

### Triggers

The trigger is the `layer.ingested` event (§7.3.2). The ingest orchestrator emits it once per completed layer cycle, so a single source commit that changes many artifacts yields one event rather than one `artifact.published` per artifact. A CI job subscribes a webhook receiver to `layer.ingested` and runs `podium sync --config <path>`, so one source commit triggers one publish across the artifacts it changed. No new event is required, and a marketplace target has no watch mode.

A `layer.ingested` event for a layer that contributes no artifacts to an output produces a render with no diff, which `skip_if_no_changes` suppresses, so an unrelated layer update does not produce an empty commit.

A burst of `layer.ingested` events is coalesced by the registry's per-receiver webhook debounce window (§7.3.2) rather than by a publishing config. Both publishing patterns below function without the debounce window: the scheduled pattern uses no receiver, and the event-driven pattern works on the existing per-event delivery, where the CI system's own concurrency control collapses redundant runs.

A server-side publisher inside the registry process is out of scope, because it would require storing per-repository push credentials and running operator-supplied commands inside a multi-tenant process.

### GitHub Actions example

A GitHub Actions deployment uses one of two patterns, because GitHub starts a workflow from an external system only through the authenticated REST API (`repository_dispatch` or `workflow_dispatch`), and a Podium webhook receiver posts an HMAC-signed event body that GitHub's dispatch endpoint does not accept.

**Pattern A, scheduled (no bridge).** A workflow in the marketplace repository runs `podium sync --config <path>` on a cron. `skip_if_no_changes` makes an empty run a no-op, so a 5-to-15-minute poll is inexpensive. No webhook receiver is involved, and the debounce window is not used. The job sets `PODIUM_SIGNATURE_VERIFY_KEY`, because a server-source sync verifies every record it loads under the `always` default (§7.5). Without verification key material, the run exits with status 2 and `config.signature_provider_unavailable` at the point and with the outcome §7.5 states. Against a registry with signing off, the job sets `PODIUM_VERIFY_SIGNATURES=never` instead.

```yaml
# .github/workflows/publish.yml in acme/agent-marketplace
on:
  schedule: [{ cron: "*/15 * * * *" }]
  workflow_dispatch: {}
permissions:
  contents: write                # GITHUB_TOKEN pushes to this repo; no deploy key needed
jobs:
  publish:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v4
      - run: curl -fsSL https://podium.acme.com/install.sh | sh
      - env:
          PODIUM_REGISTRY: ${{ secrets.PODIUM_REGISTRY }}
          PODIUM_TOKEN:    ${{ secrets.PODIUM_TOKEN }}   # the publishing identity's registry credential
          PODIUM_SIGNATURE_VERIFY_KEY: ${{ secrets.PODIUM_SIGNATURE_VERIFY_KEY }}   # the registry's verification key set (§4.7.9)
        run: podium sync --config .podium/sync.yaml
```

The marketplace target's `workflow` configures git against the existing checkout, because the checkout step already placed the repository and authenticated `origin`:

```yaml
# .podium/sync.yaml, acme-agents target
workflow:
  prepare:
    - run: ["git", "-C", "$PODIUM_WORKDIR", "config", "user.name",  "podium-bot"]
    - run: ["git", "-C", "$PODIUM_WORKDIR", "config", "user.email", "podium-bot@acme.com"]
  publish:
    - run: ["git", "-C", "$PODIUM_WORKDIR", "add", "-A"]
    - run: ["git", "-C", "$PODIUM_WORKDIR", "commit", "-m", "$PODIUM_COMMIT_MESSAGE"]
      skip_if_no_changes: true
    - run: ["git", "-C", "$PODIUM_WORKDIR", "push"]
```

**Pattern B, event-driven (relay).** A Podium webhook receiver filtered to `layer.ingested`, with an optional debounce window (§7.3.2), posts to a small relay. The relay verifies the HMAC and calls GitHub `repository_dispatch`, which the workflow listens for.

```bash
# register the receiver; the response carries the HMAC secret for the relay
curl -X POST https://podium.acme.com/v1/webhooks -H "Authorization: Bearer $PODIUM_TOKEN" \
  -d '{"url":"https://relay.acme.com/podium","event_filter":["layer.ingested"],"debounce":"60s"}'
```

```yaml
# add to the workflow triggers
on:
  repository_dispatch: { types: [podium-layer-ingested] }
  workflow_dispatch: {}
```

The relay calls `POST https://api.github.com/repos/acme/agent-marketplace/dispatches` with `Authorization: Bearer <token>` and `{"event_type":"podium-layer-ingested"}`. With the §7.3.2 debounce window a burst of `layer.ingested` collapses into one batch delivery, so the relay fires one dispatch; without it the relay fires per event and the workflow's concurrency control collapses the redundant runs. The relay is the accepted bridge for Pattern B. A Podium receiver cannot call `repository_dispatch` directly because the auth and body differ, and teaching the registry a native dispatch mode is out of scope, because it would place a GitHub credential and host-specific egress in the registry.

In both patterns the registry credential `PODIUM_TOKEN` carries the publishing identity, and the git push credential is GitHub's: `GITHUB_TOKEN` in Pattern A, or a deploy key the `prepare` clone uses when the workflow runs outside the marketplace repository. Podium never holds the git push credential.
