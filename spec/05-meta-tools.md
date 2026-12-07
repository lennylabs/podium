# 5. Meta-Tools

Podium exposes the meta-tools through the Podium MCP server. These are the tools Podium contributes; hosts add their own runtime tools alongside.

| Tool               | Description                                                                                                                                                                                                                                                                                                                               |
| ------------------ | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `load_domain`      | Returns the map for a path: `load_domain()` (root), `load_domain("finance")` (domain), `load_domain("finance/close-reporting")` (subdomain). For the requested domain: resolved description (long-form prose body when present, else frontmatter summary), author-supplied keywords, and notable artifacts (`featured` + learn-from-usage signal; empty when neither applies), each of which carries `layer`, the serving layer of the artifact for the caller (§4.6 *Same-ID copies*). For each subdomain listed: short description only. Output rendering governed by §4.5.5; optional `depth` arg overrides the configured default. Optional `session_id` arg.   |
| `search_domains`   | Hybrid retrieval (BM25 + embeddings, RRF) over each domain's projection (frontmatter `description` + `keywords` + truncated body). Filters by `scope` (a path prefix to constrain). `top_k` defaults to 10, max 50. Returns ranked domain descriptors only: `path`, `name`, short `description`, `keywords`, score; no body, no subdomain list, no notable. Response includes `total_matched` so the caller knows when more results exist. To drill into a result, call `load_domain` with its path. Optional `session_id`.    |
| `search_artifacts` | Hybrid retrieval (BM25 + embeddings, RRF) over artifact frontmatter. All args optional: `query` (free text), `type`, `tags`, `scope` (path prefix), `top_k` (default 10, max 50). When `query` is omitted, returns artifacts matching the filters in default order; useful for browsing all artifacts within a `scope`. Each result carries `layer`, the serving layer of the artifact for the caller (§4.6 *Same-ID copies*). Response includes `total_matched` so the caller knows when more results exist. Bodies stay at the registry until `load_artifact`. Optional `session_id`.       |
| `load_artifact`    | Loads a specific artifact by ID and version. Returns the manifest content as the tool result and **materializes** the artifact into the harness's native layout on the filesystem (§6.6, §6.7): the adapted body as a harness-native file, together with any bundled resources (atomic write via `.tmp` + rename; presigned URLs for large blobs). Materialization writes nothing when the target harness has no native location for the type (a §6.7.1 `✗` cell). Args: `id`, optional `layer`, optional `version`, optional `session_id`, optional `harness:` override. The arguments carry no destination: the MCP server writes under its configured `PODIUM_MATERIALIZE_ROOT` (§6.2), and under `none` the call returns the manifest content and writes no file. |

**Layer in `load_artifact`.** The optional `layer` argument is a string described to the model as "Layer ID to load from. Default: the highest-precedence layer you can see that holds the ID." It names the layer of the copy to load, as a layer-qualified read (§4.6 *Same-ID copies*), and the version resolves within that layer's copy. Without it, the load serves the copy of the caller's serving layer (§4.6). The `load_artifact` result carries the §7.2 members `layer`, the layer that served the copy, and `overrides`, the visible layers below it that hold a copy of the ID, so the model reads which copy it received and which copies it overrides.

**Deprecation in the `load_artifact` result.** The `load_artifact` result carries the §7.2 deprecation members, `deprecated`, `replaced_by`, and `deprecation_warning`, whenever the registry returns them for the served load, so the model reads the §4.7.4 warning and the upgrade target in the tool output. A result the MCP server serves from its cache carries the deprecation members that the §6.5 resolution-cache entry of the load's reference recorded, under the revalidation rule of §6.5.

`load_domain`, `search_domains`, and `search_artifacts` round-trip through the registry on every call (no snapshot caching at session startup). Only `load_artifact` writes to the host filesystem, and only for the specific artifact requested. Programmatic consumers (SDK) can also call a non-MCP bulk variant of `load_artifact`; see §7.6.2.

The MCP server declares its capabilities in the MCP `initialize` response: `{tools: {}, resources: {}, sessionCorrelation: true}`. The `tools` and `resources` values are MCP capability objects, where `{}` denotes capability presence with no optional sub-features (such as `listChanged` or `subscribe`); `sessionCorrelation` is a Podium extension carried as a literal boolean. The `resources` capability backs the read-only artifact-body mirror described in §5.0.

**`mcp-server` artifacts are filtered out of the MCP bridge's results.** Hosts that consume Podium through the MCP bridge cannot connect to a discovered MCP server mid-session. Claude Desktop, Claude Code, the Grok Build (formerly Cursor) desktop app, and similar harnesses fix their MCP server list at startup. Surfacing `mcp-server` registrations through `search_artifacts` or `load_artifact` from the bridge would only add planning noise. They remain visible through the SDK (which owns its MCP client and can connect dynamically) and through `podium sync` (which materializes them into the harness's on-disk config for the next launch).

The registry applies the filter to a request whose §7.2.2 client name is `mcp`, the name the MCP server sends. An artifact counts as an `mcp-server` artifact by the type of the version the request resolves to. For `search_artifacts` and `load_domain`, that is the latest version (§4.7.6), so an artifact whose latest version is an `mcp-server` is left out even when an earlier version has another type. The registry leaves these artifacts out of that caller's `search_artifacts` before it ranks and cuts the page, so `top_k` fills from the other matches, `total_matched` counts only those, and the §8.1 `context.results` and the §8.7 `search_hits` name only the results the caller receives. It leaves them out of that caller's `load_domain`, including the notable list. A `load_artifact` from that caller that resolves to an `mcp-server` version fails as a load of an ID that does not exist: `registry.not_found` with the same message, an `artifact.loaded` read event of result size 0, a `visibility.denied` event, no §8.7 `loads` count, and no §4.7.6 session pin. A load pinned to a version of another type succeeds. Because the answer depends on the client name, the registry sends `Vary: X-Podium-Client` on its `search_artifacts`, `load_domain`, and `load_artifact` responses. The MCP server applies the same filter to the workspace overlay (§6.4), to a record its content cache serves (§6.5), and to the answer of a registry that does not apply it, and it refuses such a load with the same `registry.not_found` error. The filter removes planning noise and is not access control. The client name is self-reported, and a caller that sends `mcp` only loses `mcp-server` artifacts from its own results; each one stays reachable to the same identity under any other client name.

## 5.0 Why Tools, Not Resources

MCP resources fit static lists and host-driven enumeration. Podium's catalog needs parameterized navigation (`load_domain` takes a path; `search_domains` and `search_artifacts` take queries and filters) and lazy materialization with side effects. Tools fit better.

Artifact bodies are also exposed as MCP resources for hosts that prefer that pattern (read-only mirror of `load_artifact`); the canonical interface remains the meta-tools. A resource URI is `podium://artifact/<id>` for the copy of the caller's serving layer (§4.6). `resources/read` also accepts `podium://artifact/<id>@layer:<layer-ref>`, with the §4.2 layer reference, for the copy of the named layer. `resources/list` lists the serving copy of each ID and no overridden copy. The text of a `resources/read` result is the file of the copy once: the `SKILL.md` of a skill and the `ARTIFACT.md` of every other type, which are the documents that the §7.2 members `skill_raw` and `frontmatter` carry, and a skill whose response carries no `SKILL.md` is read as its `ARTIFACT.md`. A resource request that fails is answered with a JSON-RPC error that carries the §6.10 envelope (§6.1.1 *Resource requests*).

## 5.1 Meta-Tool Descriptions and Prompting Guidance

The strings below are the canonical tool descriptions exposed to the LLM via MCP. Hosts SHOULD use them verbatim unless customizing for a specific runtime.

### `load_domain`

> Browse the artifact catalog hierarchically. Call with no path to see top-level domains. Call with a path (e.g., "finance") to see that domain's subdomains and notable artifacts. Use this when you don't know what's available and need to explore. Returns a map; doesn't load any artifact's content. Optional `depth` arg requests a deeper map than the configured default. If the response had to be tightened to fit a token budget, it includes a short `note` describing what was reduced. Pass an explicit `depth` to override, or call `search_artifacts(scope=<path>)` for more notable artifacts than what fit. To use an artifact you find here, call `load_artifact`.

### `search_domains`

> Search the catalog for relevant domains by query. Use this when you don't know the right domain path and want to find candidate neighborhoods to drill into, e.g., "vendor payments," "observability," "release management." Filters: `scope` (a domain path to constrain the search). Returns ranked domain descriptors only: `path`, `name`, short `description`, `keywords`, score. To explore one of the results, call `load_domain` with its path. Use `search_artifacts` instead when you're already in the right neighborhood and want a specific artifact.

### `search_artifacts`

> Search or browse the artifact catalog. Pass a `query` for relevance ranking when you know the topic but not the exact ID. Omit `query` and pass `scope` alone to browse all artifacts in a domain; useful when a domain's notable list and description don't tell you enough and you want to list everything. Filters: `type` (skill, agent, rule, hook), `tags`, `scope` (a domain path). Optional `top_k` (default 10, max 50). The response includes `total_matched`; when more results exist than were returned, narrow with filters, drill into a subdomain, or run a more specific query. Returns ranked descriptors only; no manifest bodies. To use a result, call `load_artifact` with its id.

### `load_artifact`

> Load a specific artifact by ID. Returns the manifest body and materializes any bundled resources (scripts, templates, schemas, etc.) onto the local filesystem at a configured path. Use this only when you've decided to actually use the artifact; loading is the expensive operation. The returned `materialized_at` paths are absolute and ready to use.

### Example system-prompt fragment

```
You have access to a catalog of authored skills and agents through the Podium meta-tools:
  - load_domain: explore the catalog hierarchically (browse).
  - search_domains: find candidate domain neighborhoods by query.
  - search_artifacts: find an artifact by query.
  - load_artifact: actually load and materialize an artifact for use.

Sessions start empty. Use search_domains when you don't know the right
neighborhood; load_domain to navigate within one; search_artifacts when you
know the neighborhood but not the exact artifact. Call load_artifact only when
you're ready to use the artifact; it's the operation that puts content in
your context.
```

## 5.2 User-Invoked Skills

A skill whose `invocation` is `user` (§4.3.4) is meant to be started by a human, typically as a slash command. Podium does not project it through MCP as a prompt. `podium sync` and `load_artifact` materialize it into the target harness's native skill location with the harness's user-only control, or, on a harness whose skills have no such control, into the harness's native command location. They write nothing on a harness whose §6.7.1 `invocation: user` cell is `✗` (§6.7). The control governs whether the harness invokes the skill by itself. The meta-tools still list the skill in `search_artifacts` and return its body from `load_artifact`, as they do for every other artifact (§5.1). The harness applies its native argument convention to the body, which Podium writes unchanged. Podium adds no argument layer of its own, so a placeholder expands only on the harnesses whose convention it follows.

The MCP tools declared in a loaded artifact's manifest (`mcpServers:`) are stored by Podium but registered by the host's runtime. Podium stores the declarations and exposes them via `load_artifact`; hosts decide whether and how to wire them up.
