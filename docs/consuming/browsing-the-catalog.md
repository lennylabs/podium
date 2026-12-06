---
title: Browsing the catalog
nav_order: 3
description: Progressive discovery. How an agent traverses domains and finds artifacts at runtime via load_domain, search_domains, search_artifacts, and load_artifact, and what each call costs.
---

# Browsing the catalog

This page describes progressive discovery: how an agent finds and loads artifacts
from the registry during a session. It is for developers who connect a harness
through the Podium MCP server, and for authors who want their artifacts to be
found. [Set up the MCP server](configure-your-harness#set-up-the-mcp-server)
covers connecting a harness.

The Podium MCP server exposes a set of meta-tools to harnesses that speak MCP.
The agent calls them mid-session to traverse domains, find artifacts, and load
them one at a time. The session therefore starts with an empty context window
instead of the full catalog.

---

## How progressive discovery works

An artifact is a directory, and loading one materializes its bundled files along
with its manifest. Discovery is therefore lazy in both directions. The agent
pays for a domain map or a search before it pays for an artifact, and it pays for
an artifact's scripts and references only when it loads that artifact.

| Tool | Purpose |
|:--|:--|
| `load_domain(path?)` | Browse the catalog hierarchically. Returns a map of subdomains and notable artifacts. |
| `search_domains(query)` | Find candidate domain neighborhoods by query. |
| `search_artifacts(query?, scope?, type?, tags?)` | Find or browse artifacts by query and filters. |
| `load_artifact(id)` | Load a specific artifact's manifest and materialize bundled resources to disk. |

Discovery is staged. `load_domain` and the search tools are cheap, because they
return descriptors only. `load_artifact` is the expensive operation and the only
one that writes to the host filesystem.

![Discovery layers: each staged call returns less material than the one before. Layer 1 (map) lists domains and notable artifacts; layer 2 (search) returns ranked candidates; layer 3 (load) returns one artifact's manifest and materialized resources.](../assets/diagrams/disclosure-layers.svg)

<!--
ASCII fallback for the diagram above (discovery layers):

  layer 1 — map
    load_domain · search_domains
    Returns the catalog map: domains and notable artifacts.
    No artifact bodies, no resource bytes.
                  |
                  v  (host picks a domain)
  layer 2 — search
    search_artifacts
    Returns ranked (id, summary, score) within the chosen scope.
                  |
                  v  (host picks an artifact)
  layer 3 — load
    load_artifact
    Returns the manifest inline and materializes resources on the host.

  Visibility filtering bounds what each layer can reveal. The map
  and search layers are useful only when artifact descriptions and
  domain metadata are well written.
-->

The same operations are available to programmatic consumers through the SDK,
and SDK callers see the same wire format. This page covers the agent-mediated
MCP path. [Building custom consumers with the SDK](custom-via-sdk) covers the SDK.

The eager counterpart is `podium sync`, which declares a subset of the catalog up
front and writes it to disk before the session starts.
[Selective materialization](selective-materialization) covers that path.

---

## Discovery flow

A typical session begins empty and proceeds as follows:

1. **Cold start.** The agent calls `load_domain()` to get the top-level map, or
   `search_domains(query)` when it knows the topic but not the right
   neighborhood.
2. **Drill in.** From a domain, the agent drills further with
   `load_domain("<sub>")`, or jumps to
   `search_artifacts(query, scope="<domain>")` when the request is specific
   enough.
3. **Browse if unclear.** When the domain's description and notable list do not
   tell the agent enough, `search_artifacts(scope="<path>")` with no query lists
   everything in the domain.
4. **Load.** Once the agent has chosen an artifact, `load_artifact(id)`
   materializes it.

Only `load_artifact` writes to the host filesystem. The catalog lives at the
registry, and the working set lives on the host.

---

## `load_domain`

`load_domain` returns the map of one domain, or of the top level when called
with no path.

```
load_domain()                              → top-level domains
load_domain("finance")                     → finance's subdomains and notable artifacts
load_domain("finance/close-reporting")     → that subdomain's children
```

The response contains the following:

- The requested domain's resolved description. This is the long-form prose body
  when the domain has one, otherwise the frontmatter summary, otherwise a
  synthesized fallback.
- Author-supplied keywords for the domain.
- Notable artifacts: the author's `featured` list first, then the domain's
  other artifacts, ordered by how often agents loaded them in the last 30
  days and then by ID.
- Subdomains, each with its short description.

Configurable rules per domain and per tenant govern the output rendering: depth,
folding, notable count, and response budget. The agent can pass `depth` to
override the configured default for one call.

When the renderer reduces the response, through token-budget tightening or a
depth cap, the response includes a `note` field describing what was reduced. The
agent then has these options:

- Pass an explicit `depth` to push past the reduction.
- Drill into a specific subdomain.
- Fall back to `search_artifacts(scope=<path>)` for more notable artifacts than
  fit.

### The domain page in the web UI

The web UI's domain page shows the header, the description, and the keywords
that `load_domain` returns, the subdomains as tiles in the order `load_domain`
lists them, and one table of the domain's artifacts. A tile names its
subdomain and carries no artifact count. The header states the listing's two
counts, as in "3 here · 22 in all", or one count where the two are equal. The table reads the [domain listing](../reference/http-api#domain-listing)
with the reader's identity, 25 rows at a time. When the reader scrolls to
within one screen of the last row, the table reads the next page and adds its
rows, so it grows as the reader scrolls. It reads one page at a time, and a line
under the last row states that a page is loading. A next page that fails to
load is stated under the rows, which stay, with **Try again**. Pressed from the
keyboard or activated by an assistive tool, **Try again** moves focus to the
first row the page added, or back to itself when the page fails again. When a page adds
rows or the filter changes, a screen reader is told how many artifacts the
table shows and how many match, as in "Showing 0 of 0 artifacts." The page lists
artifacts nowhere else, so the capped notable list does not appear.

- A segmented control above the table chooses **This domain**, the artifacts of
  the domain's own direct set, or **Including subdomains**, every artifact of
  the listed domains below it. Each segment shows its count. The page address
  carries the choice as `?subdomains`, as in `#/domain/finance%2Fap?subdomains`,
  and an address without it opens on **This domain**. Where the two counts are
  equal, which holds on every domain without subdomains, the page draws no
  control and lists the domain's own artifacts.
- The table has Artifact, Type, Version, Loads, and Description columns, and
  under **Including subdomains** a Domain column that names each row's domain
  relative to the page and leaves the page's own domain blank. The Artifact
  cell carries the attestation outcome mark, `from <layer>`, a **Curated** mark
  where the row's domain features the artifact, and the subdomain a folded
  artifact came from.
- Each column header orders the table in either direction, and the filter above
  it matches the ID, the name, and the tags. A change of the choice, the order,
  or the filter reads the table from its first page, and the line under the
  table states how many of the matching artifacts it shows.
- Each row links to the artifact's address with no layer and no version, which
  opens the copy and the version the reader is served.
- A refused or failed listing read is stated in place of the table, with its
  error code, and the subdomain tiles stay on the page.

The [Domains page](../authoring/domains) covers the `DOMAIN.md` schema for
authors: descriptions, keywords, featured artifacts, and discovery rendering
settings.

---

## `search_domains`

`search_domains` finds domains by query. An agent uses it when it does not know
which domain to start in. The agent picks a result and calls `load_domain` on its
path to drill in.

```
search_domains("vendor payments")
search_domains("observability", scope="platform")
```

The tool runs hybrid retrieval (BM25 and embeddings, fused through reciprocal
rank) over each domain's projection. The projection is the frontmatter
`description`, the `keywords`, and the truncated body. The response holds ranked
domain descriptors only: `path`, `name`, short `description`, `keywords`, and
score.

| Option | Effect |
|:--|:--|
| `scope` | Constrains results to a path prefix, for example only under `platform/`. |
| `top_k` | Result count cap. Default 10, max 50. |

The response includes `total_matched`, so the caller knows when more results
exist.

The following cases keep a domain out of the results:

- A domain without a `DOMAIN.md` is not embedded and does not appear in
  `search_domains` results. It is reachable through `load_domain` enumeration
  only.
- Visibility filtering applies. A domain whose `DOMAIN.md` lives only in a layer
  the caller cannot see does not surface.

The registry embeds each layer's `DOMAIN.md` separately. A domain ranks only by
the `DOMAIN.md` files of the layers the caller can see, so a `DOMAIN.md` that a
hidden layer contributes at the same path does not change where the domain
ranks for that caller. When a layer's `DOMAIN.md` has no text to embed, or its embedding fails,
the registry deletes that layer's embedding for the domain.

---

## `search_artifacts`

`search_artifacts` finds or browses artifacts. It runs hybrid retrieval over
artifact frontmatter, and every argument is optional.

```
search_artifacts("variance analysis", type="skill")
search_artifacts(scope="finance/ap")                         # browse mode
search_artifacts(query="invoice approval", scope="finance/ap", type="skill")
```

![Hybrid retrieval: a query runs through BM25 and embedding similarity in parallel; results merge via reciprocal rank fusion; for search_artifacts, a learn-from-usage rerank by artifact loads produces the final ranking.](../assets/diagrams/hybrid-retrieval.svg)

<!--
ASCII fallback for the diagram above (hybrid retrieval):

  query (free text + filters)
       |
       +===> BM25 (lexical scoring over manifest text)        ===+
       |                                                         |==> RRF fusion ==> Rerank (optional) ==> ranked results
       +===> Embedding similarity (vector cosine over            +     (reciprocal       (learn-from-        (artifact_id,
              manifest projection)                                      rank across       usage loads;        summary,
                                                                        the two lists)    search_artifacts)   score) tuples

  The same retriever runs over manifest text (search_artifacts)
  or domain metadata (search_domains). Visibility filtering
  applies to the candidate set before retrieval; hidden layers
  contribute nothing to the ranking.
-->


| Arg | Use |
|:--|:--|
| `query` | Free-text search target. Matched lexically and by embedding similarity against the artifact's `name`, `description`, `when_to_use`, and `tags`, with the exceptions the note below states. |
| `type` | Filter by artifact type. A filter that names the removed `command` or `context` type matches nothing and returns no error. User-invoked skills match `type="skill"`. |
| `tags` | Filter by tag. |
| `scope` | Constrain to a domain path prefix. |
| `top_k` | Result count cap. Default 10, max 50. |
| `session_id` | Optional UUID for `latest`-resolution consistency, at most 256 bytes. A longer one is refused with `registry.invalid_argument`. |

With a `query`, results that rank close together are reordered by how often
agents loaded each artifact in the last 30 days, counted under the layer that
serves it. Loads by `podium sync` and appearances in search results do not
count. A load is reflected at once on the registry replica that served it, and on
another replica at that replica's first read of the stored counts after the
serving replica flushes the load. A replica flushes once per
`PODIUM_USAGE_FLUSH_INTERVAL`, one minute by default, and reads the stored counts
at most once per interval, on a search, so the delay on another replica is at
most two intervals while searches arrive.

Results that rank close together are also reordered by how many artifacts
depend on each one through `delegates_to:` or `mcpServers:`. A dependent counts
only when the layer that recorded the reference serves the depending artifact to
the caller, so a dependent in a layer the caller cannot see, or in a copy that
another of the caller's layers overrides, does not raise the rank.

When `query` is omitted, the tool returns artifacts matching the filters in
default order. This is how an agent lists everything in a domain, when the
domain's notable list and description do not tell it enough.

The response holds ranked descriptors only. To use a result, call
`load_artifact` with its id.

The response includes `total_matched`, so the caller knows when more results
exist than were returned. When more exist, the agent can narrow with filters,
drill into a subdomain, or run a more specific query.

The registry's HTTP response, which the SDKs and the web UI read, also carries
each result's attestation outcome, and the HTTP endpoint takes an
`attestation_outcome` filter that keeps only the artifacts with that outcome.
The meta-tool result carries neither. See
[Attestation outcome of a listed artifact](../reference/http-api#attestation-outcome-of-a-listed-artifact).

> [!NOTE]
> The registry computes an artifact's embedding at ingest from its `name`,
> `description`, `when_to_use`, and `tags`. The SQL metadata stores persist
> neither `name` nor `when_to_use`, so lexical matching sees neither field, and
> a later `podium admin reembed` recomputes the vector without them.

---

## `load_artifact`

`load_artifact` loads a specific artifact by ID. It is the expensive operation in
the discovery flow, and the agent calls it only when it has decided to use the
artifact.

```
load_artifact("finance/close-reporting/run-variance-analysis")
load_artifact("finance/ap/pay-invoice", version="1.2.0")
load_artifact("finance/ap/pay-invoice", layer="team-finance")
```

The tool result carries the manifest body inline and the paths of the
materialized files. Every [bundled resource](../authoring/bundled-resources) in
the artifact's directory is written atomically to the host's filesystem, under
the destination that
[Where `load_artifact` writes](configure-your-harness#where-load_artifact-writes)
describes. The agent reads a resource from its file rather than from the
response. Materialization runs through the configured harness adapter, so the
on-disk layout matches what the harness expects.

| Arg | Use |
|:--|:--|
| `id` | Required. The artifact ID. |
| `layer` | Optional. The tool describes it to the model as "Layer ID to load from. Default: the highest-precedence layer you can see that holds the ID." It names the layer whose copy to load, as the raw layer ID, and the version resolves within that layer's copy. A layer that holds no copy the caller can see answers `registry.not_found`. A load that names a layer neither reuses nor records the session's copy. |
| `version` | Optional. Default is `latest`, resolved to the most recently ingested non-deprecated version of the caller's serving layer. A pinned version resolves within the same layer, so a version that only another layer holds is not found. |
| `session_id` | Optional, at most 256 bytes; a longer one is refused with `registry.invalid_argument`. The first `latest` lookup within a session records the serving layer and the version, and later lookups of the same ID in the session reuse that copy while its layer stays visible to the caller, so the host sees a consistent snapshot across the session. A session belongs to one tenant and one caller, so another caller that sends the same `session_id` does not reuse the recorded copy. |
| `harness` | Optional. Per-call adapter override. Pass `none` to get the canonical layout regardless of the server's default `PODIUM_HARNESS`. |

The arguments carry no destination. The MCP server writes under its configured
`PODIUM_MATERIALIZE_ROOT`, so the model cannot direct a write to a path of its
choosing. When the root is `none`, the call returns the manifest body with an
empty `materialized_at` and writes no file to a destination. The MCP server
still writes its content cache, its resolution index, and its local audit
stream, as on any other load.

The result carries `layer`, the layer whose copy was served, and `overrides`, the
visible layers below it that hold a copy of the ID, highest precedence first.
`overrides` is absent when no layer is overridden and on a load that names a
layer. The MCP server asks the registry for a version 3 delivery record, which
frames the layer, and binds a load that names a layer to a record of that layer.
[Copies in several layers](#copies-in-several-layers) describes the rules.

Manifest fields beyond the prose body determine what the consumer does with the
artifact next. These fields include hints, the sandbox profile, runtime
requirements, MCP server registrations, and dependency edges.
[Handling artifact responses](handling-artifact-responses) covers the
consumer-side action for each field.

### Copies in several layers

An artifact ID can exist in several registry layers, and a load that names no
layer serves the copy of the caller's serving layer: the caller's own personal
layers come first, then the admin-defined layers. The version resolves within
that copy, so `load_artifact("finance/ap/pay-invoice", version="1.2.0")` is
answered with `registry.not_found` when the serving layer does not hold 1.2.0,
even when another layer the caller sees does.
[Copies of one ID in several layers](../deployment/content/layers#copies-of-one-id-in-several-layers)
gives the full order. The MCP server applies these rules to the copies it
receives:

- A load that names a layer explicitly refuses a version 2 delivery record, which a registry
  before 0.8.0 serves, with `materialize.request_mismatch`, the constraint
  `delivery_record`, `served: 2`, and `required: 3`. It refuses a version 3
  record of another layer with the constraint `layer`.
- A load that names no layer accepts a version 2 record, unless the
  [layer verification setting](../reference/configuration#layer-verification-setting)
  is `true`.
- The MCP server keeps its cache entries and revision marks per layer, so a move
  to an older copy in a lower layer, such as after the caller removes a personal
  copy, is served rather than refused. [Revision marks](../signing-and-attestation/consumers/deliveries)
  covers the comparison.
- When the serving layer of a `latest` answer differs from the layer of the
  previous one for the same artifact and credential since the MCP server
  process started, the MCP server writes a line
  such as `podium-mcp: finance/ap/pay-invoice: served from layer "team-finance" (was "alice-personal")`
  on standard error.

The read-only [resource mirror](#resource-mirror) reads one layer's copy
through a layer-qualified URI.

### Resource transport

The MCP server fetches each resource from the registry before it writes the
files, so the agent does not see how the bytes travelled.
[Resource transport](handling-artifact-responses#resource-transport) states which
resources arrive inline and which arrive through a URL into object storage.

### `mcp-server` artifacts

The MCP server keeps `mcp-server` artifacts out of its results. A harness that
consumes Podium through the MCP bridge fixes its MCP server list at startup, so
a registration discovered mid-session would only add planning noise.
`search_artifacts`, the `load_domain` notable list, and the read-only
`resources/list` mirror leave them out, and `load_artifact` refuses one with
`registry.not_found`. They reach a harness's own configuration through
`podium sync`, and the SDKs return them.

### Resource mirror

The MCP server also exposes artifact bodies through the MCP resource methods,
as a read-only mirror of `load_artifact`. `resources/list` lists
`podium://artifact/<id>` for the serving copy of each artifact in the caller's
view and lists no overridden copy. `resources/read` returns the file of one
copy, which is the `SKILL.md` of a skill and the `ARTIFACT.md` of every other
type:

- `podium://artifact/<id>` reads the serving copy. When the workspace overlay
  holds the ID, the overlay answers the read, as it answers a `load_artifact`
  call that names no layer.
- `podium://artifact/<id>@layer:<layer-ref>` reads one layer's copy, where
  `<layer-ref>` is the layer ID as
  [layer-qualified includes](../reference/cli#layer-qualified-includes)
  describe.

A request that fails is answered with a JSON-RPC error whose `data` is the
Podium error envelope, as [Error codes](../reference/error-codes#error-envelope)
describes. A layer-qualified read of a layer that does not exist, that the
caller cannot see, or that holds no copy of the ID receives the error of a
missing artifact, code `-32002` with `registry.not_found`. A URI in neither
form is refused with code `-32602` and `registry.invalid_argument`.

---

## Latency and cost

The discovery layers are cheap, and load is expensive. The SLO targets are the
following:

| Call | p99 target |
|:--|:--|
| `load_domain` | < 200 ms |
| `search_domains` | < 200 ms |
| `search_artifacts` | < 200 ms |
| `load_artifact` (manifest only) | < 500 ms |
| `load_artifact` (manifest + bundled resources up to 10 MB, on a cache miss) | < 2 s |

Every call emits an audit event: `domain.loaded`, `domains.searched`,
`artifacts.searched`, or `artifact.loaded`. Free-text queries are PII-scrubbed
before audit. [Audit and observability](../deployment/operations/observability#audit-log)
covers the audit log.

---

## Authoring affects discovery quality

What an agent finds depends largely on how authors describe their artifacts and
domains:

- **Artifact `description`** decides whether the harness reaches for the
  artifact at all. A specific description matches against actual user prompts,
  and a vague one gets ignored.
- **Artifact `when_to_use`** feeds the embedding the registry computes at
  ingest. Concrete situational triggers match better than abstract framings.
  On the SQL metadata stores, lexical matching does not see the field and
  `podium admin reembed` drops it, as the
  [note under `search_artifacts`](#search_artifacts) states.
- **Domain `description` and `keywords`** are the text `search_domains`
  retrieves over. Without keywords, a query that uses no words from the
  description can miss the domain.
- **`featured` lists** in `DOMAIN.md` give domain owners explicit control over
  which artifacts surface first in `load_domain`'s notable list.

For authoring guidance, see [Your first skill](../authoring/your-first-skill),
[Your first command](../authoring/your-first-command) for a user-invoked skill,
[Your first agent](../authoring/your-first-agent), and
[Domains](../authoring/domains).

Two artifacts with overlapping descriptions compete for the same prompts.
[Finding overlapping artifacts](../managing/overlap) covers the catalog overlap
report that lists them.
