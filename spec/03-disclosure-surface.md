# 3. Disclosure Surface

## 3.1 The Problem

Capability saturation: tool-call accuracy starts to degrade past ~50–100 tools in a single system prompt and falls off sharply past ~200 (figures vary by model and task). For larger catalogs, discovery has to be staged.

## 3.2 Three Disclosure Layers

The host sees only what it asks for, in stages. The disclosure layers map onto the meta-tools: Layer 1 (the map) is served by `load_domain` and `search_domains`; Layer 2 (search) by `search_artifacts`; Layer 3 (load) by `load_artifact`.

### Layer 1: Map and domain search (`load_domain`, `search_domains`)

The host calls `load_domain(path)` to get a map of what exists. With no path, the map describes top-level domains. With a path like `finance`, it describes that domain's subdomains and notable artifacts. The rendering of the map (depth, folding of sparse subdomains, ordering of notable entries, response-size budget) is governed by the discovery rules in §4.5.5, configured at tenant scope in `registry.yaml` and overridable per-subtree via `DOMAIN.md`. The directory layout defines the domain hierarchy (§4.2); a domain's children may be augmented or curated by an optional `DOMAIN.md` config that imports artifacts from elsewhere (§4.5). Multi-membership is allowed: one artifact can show up under more than one domain via imports.

When the host doesn't know which domain to start in, it calls `search_domains(query)` instead. Hybrid retrieval (BM25 + embeddings, fused via reciprocal rank) runs over each domain's projection (frontmatter `description` + `keywords` + truncated prose body, per §4.7 *Embedding generation*) and returns ranked domain descriptors. The host picks one and calls `load_domain` on its path to drill in.

### Layer 2: Search (`search_artifacts`)

When the host has the right neighborhood but doesn't know which artifact, it calls `search_artifacts(query?, scope?, type?, tags?)`. The registry runs a hybrid retriever (BM25 + embeddings, fused via reciprocal rank) over manifest text, returning a ranked list of `(artifact_id, description, score)` tuples (the exact descriptor schema is normative in §7.6.1). All args are optional. `search_artifacts(scope="<path>")` with no query is the canonical "browse all artifacts in a domain" move. Search returns descriptors only.

### Layer 3: Load (`load_artifact`)

When the host has chosen an artifact, it calls `load_artifact(artifact_id)`. The registry returns the manifest body inline; bundled resources are materialized lazily on the host's filesystem and large blobs are delivered via presigned URLs.

## 3.3 Three Enabling Concerns

The disclosure surface only works if three other things hold.

**Visibility filtering.** Every request to the registry carries the host's OAuth identity. The registry composes the caller's effective view from the configured layer list (§4.6), filtering by each layer's visibility declaration. This is gatekeeping rather than disclosure; it bounds what the disclosure surface can reveal.

**Description quality.** Layers 1 and 2 only work if manifests and domains describe themselves well. Each artifact's `description` field must answer "when should I use this?" in one or two sentences; each `DOMAIN.md` author should similarly invest in `description`, `keywords`, and (where useful) the prose body. Those are what `search_domains` retrieves over and what `load_domain` returns. Lint flags a thin description and each pair of artifacts whose descriptions overlap, at registry ingest and in `podium lint`. §7.3.1 defines both checks.

**Learn-from-usage reranking.** The registry reranks `search_artifacts` results and `load_domain` notable ordering by how often each artifact is loaded, so artifacts agents load rise above equally relevant ones they do not. The signal is the §8.7 `loads` count of the artifact under the layer that serves it, summed over the last 30 UTC days counting today, or over every retained day when `PODIUM_USAGE_RETENTION_DAYS` is smaller. Syncs and search hits do not count, because a server-source `podium sync` loads every artifact of the caller's view on each run and a search hit records retrieval rather than use. Each replica adds the loads it has buffered and not yet flushed (§8.7), and it keeps adding the loads a flush took from its buffer until it has read the stored counts again after that flush added them, so a load raises its artifact's rank on the replica that served it from that call on, with no interval in which the flush hides it. A replica reads the stored counts again at most once per `PODIUM_USAGE_FLUSH_INTERVAL` (§13.12) for each tenant, on the first search or `load_domain` call for that tenant that finds the last read older than the interval, so another replica ranks by a load from its first such read after the flush that adds the load. When a read fails, the replica keeps ranking by the last counts it read. A count recorded under a layer that does not serve the result, including a layer the caller cannot see, does not affect the result's rank. The rerank applies to a `search_artifacts` call with a non-empty query and reorders only the results that call already matched. Two further uses of the same signal are planned and not yet implemented: suggesting import candidates to domain owners, and flagging artifacts whose authored descriptions underperform retrieval expectations.

## 3.4 Discovery Flow

A typical host session begins empty. The host calls `load_domain()` to get the top-level map, or `search_domains(query)` when it knows the topic but not the right neighborhood. From a domain, it either drills further with `load_domain("<sub>")` or, if the request is specific enough, jumps to `search_artifacts(query, scope="<domain>")`. When it has an artifact ID, it calls `load_artifact`, which materializes the package on the host (§6.6).

Only `load_artifact` writes to the host filesystem. The catalog lives at the registry; the working set lives on the host.

## 3.5 Scope Preview (Pre-Session)

The disclosure layers above describe what an agent can see _during_ a session. Reviewers (security, compliance, the agent's user themself) sometimes need a summary of what's visible _before_ a session starts, both to set expectations and to satisfy audit asks of the form "what could this agent have loaded?"

`Client.preview_scope()` (and the corresponding `GET /v1/scope/preview` HTTP endpoint) returns aggregated metadata for the calling identity's effective view, with no manifest bodies and no resource transfers:

```python
preview = client.preview_scope()
# {
#   "layers": ["admin-finance", "alice-personal", "workspace-overlay"],
#   "artifact_count": 1234,
#   "by_type": {"skill": 1030, "agent": 200, "rule": 4},
#   "by_sensitivity": {"low": 1100, "medium": 100, "high": 34}
# }
```

The caller's OAuth identity determines layer composition exactly as for a real session; the preview is a read-only projection of that composition with counts only. Each artifact ID counts once, as the copy of the caller's serving layer (§4.6 *Same-ID copies*). The preview lists the layers of the effective view in the caller's resolution order read from its lowest-precedence layer upward.

**Tenant flag.** Aggregate counts can hint at the existence of restricted content even when no individual artifact is leaked. The endpoint is gated by tenant config:

```yaml
tenant:
  expose_scope_preview: true # default
```

When `false`, the endpoint returns `403 config.scope_preview_disabled`. When `true`, the endpoint always returns aggregate counts only, never identifiers, descriptions, or any per-artifact metadata.

**Honored by all consumer paths.** The MCP server, SDK, and `podium sync` all expose this preview. The `podium status` CLI surfaces the same data for human inspection.

The preview is a transparency surface; agents do not use it as a discovery surface. Agents do not call it during a session (they use the disclosure layers in §3.2), and it does not contribute to ranking, history, or any session-level state.
