# 2. Architecture

## 2.1 High-Level Component Map

The registry is the system of record for artifacts. It can be reached two ways: as an external Podium server (§13.10) or as a local filesystem path (§13.11). The diagram below shows the server deployment. See §7.1 for the dispatch and what each mode covers.

The consumers read from the registry over HTTP: the Podium MCP server (in-process bridge for MCP-speaking hosts), `podium sync` (filesystem delivery for harnesses that load artifacts directly from disk), and the language SDKs (programmatic access for non-MCP runtimes). All speak the same registry HTTP API, share identity providers, and apply the same layer composition and visibility filtering. `podium sync` renders a target either as a workspace tree the harness reads directly or, for a `kind: marketplace` target, as the git-repo distribution layout a harness imports, then runs the target's workflow to push it to a git remote (§7.5, §7.8).

`podium sync` is also the only consumer that works against a filesystem-source registry (eager materialization, no HTTP).

```
                          ┌───────────────────────────┐
                          │ PODIUM REGISTRY (service) │
                          │  control plane (HTTP/JSON)│
                          │  data plane (object store)│
                          │  Postgres + pgvector      │
                          │  layer composition +      │
                          │    visibility filtering   │
                          │  dependency graph         │
                          │  (centralized,            │
                          │   multi-tenant)           │
                          └───────────▲───────────────┘
                                      │
                       OAuth-attested │ identity (every call)
                                      │
              ┌───────────────────────┼───────────────────────────┐
              │                       │                           │
   ┌──────────┴──────────┐ ┌──────────┴──────────┐ ┌──────────────┴──────────┐
   │ Podium MCP server   │ │ podium sync         │ │ Language SDKs           │
   │   load_domain ·     │ │  one-shot or watch; │ │  podium-py, podium-ts   │
   │   search_domains ·  │ │  writes effective   │ │  thin client over the   │
   │   search_artifacts ·│ │  view to disk in    │ │  registry HTTP API      │
   │   load_artifact     │ │  harness-native     │ │ + IdentityProvider      │
   │ + IdentityProvider  │ │  layout             │ │                         │
   │ + LocalOverlayProv. │ │ + HarnessAdapter    │ │                         │
   │ + HarnessAdapter    │ │ + cache             │ │                         │
   │ + cache + materlz.  │ │                     │ │                         │
   └──────────▲──────────┘ └──────────▲──────────┘ └──────────▲──────────────┘
              │                       │                       │
              │ MCP (stdio)           │ filesystem            │ HTTP
              │                       │                       │
   ┌──────────┴──────────┐ ┌──────────┴──────────┐ ┌──────────┴──────────────┐
   │ MCP-speaking host   │ │ File-based harness  │ │ Non-MCP runtime         │
   │ (any agent runtime) │ │ or runtime          │ │ (LangChain, Bedrock,    │
   │                     │ │                     │ │  custom orchestrators,  │
   │                     │ │                     │ │  eval/build pipelines)  │
   └─────────────────────┘ └─────────────────────┘ └─────────────────────────┘
```

The diagram shows the runtime consumers. `podium sync` renders both workspace targets and marketplace targets; the marketplace target kind and its git-repo output are defined in §7.8.

Sequence for `load_artifact` (MCP path):

![load_artifact request sequence: host calls load_artifact on the MCP server, which sends a GET to the registry; the registry composes the view and returns the manifest with presigned URLs; the MCP server fetches resource bytes from object storage, verifies and adapts them, then returns to the host.](../docs/assets/diagrams/load-artifact-sequence.svg)

<!--
ASCII fallback for the diagram above (load_artifact request sequence):

  host           MCP server                   registry          object storage
   |  load_artifact(id) |                         |                    |
   |===================>|                         |                    |
   |                    | GET /v1/load_artifact   |                    |
   |                    | ?id=<id>, identity      |                    |
   |                    |========================>|                    |
   |                    |                         | visibility +       |
   |                    |                         | layer compose      |
   |                    | {manifest,              |                    |
   |                    | presigned URLs}         |                    |
   |                    |<========================|                    |
   |                    | GET (presigned)                              |
   |                    |=============================================>|
   |                    | resource bytes                               |
   |                    |<=============================================|
   |                    | verify + adapt +        |                    |
   |                    | atomic write to host    |                    |
   | {manifest,         |                         |                    |
   | materialized}      |                         |                    |
   |<===================|                         |                    |
-->


Two deployment scenarios share the same MCP server binary:

- **Managed agent runtime.** The runtime spawns the MCP server as a co-located process. Identity is supplied via an injected session token (signed JWT); the registry endpoint is configured the same way. The workspace local overlay is unset.
- **Developer's host.** The host spawns one MCP server per workspace as a stdio subprocess. The MCP server uses an OAuth device-code flow on first use (surfaced via MCP elicitation) to obtain a registry token, stored in the OS keychain. The workspace local overlay reads from `${WORKSPACE}/.podium/overlay/`.

## 2.2 Component Responsibilities

**Podium Registry** _(centralized service)_. The system of record for artifacts. Composes the caller's effective view from the configured layer list per OAuth identity, applies per-layer visibility, resolves each artifact ID to the copy of the highest-precedence visible layer that holds it (§4.6), indexes manifests, runs hybrid search, signs URLs for resource bytes, maintains the cross-type dependency graph, emits change events. Backed by Postgres + pgvector for metadata, object storage for resource bytes, and an HTTP/JSON API for callers.

The registry's wire protocol is **HTTP/JSON**. Every consumer speaks the same HTTP API. Direct MCP access to the registry is not supported; MCP is a consumer surface that translates HTTP responses into a runtime-appropriate format.

**Podium MCP server** _(in-process bridge for MCP-speaking hosts)_. Single binary. Exposes the meta-tools. Its only per-session state is the §6.5 session reference, held in memory per credential scope, `session_id`, artifact, and layer. Its other local state is a content-addressed disk cache, the §6.5 index DB with its revision marks (held in memory when the index DB cannot be opened), OS-keychain-stored credentials (in `oauth-device-code` mode), an in-memory local-overlay index, and the materialized working set on disk. MCP server processes share no in-memory state. Processes that use one `PODIUM_CACHE_DIR` share its content cache and, one process at a time, its index DB and the revision marks it holds (§6.5).

**`podium sync`** _(filesystem delivery for harnesses that read artifacts directly from disk)_. CLI command (and library) that reads the user's effective view from the registry and writes it to a host-configured layout via the configured `HarnessAdapter`. One-shot or `--watch` mode (subscribes to registry change events). It renders a target as a workspace tree the harness reads directly or, for a `kind: marketplace` target, as a git-repo distribution that a harness imports, running the target's operator-configured workflow to commit and push the rendered tree to a git remote. Reuses the same identity providers, content cache, and harness adapters across both kinds. See §7.5 and §7.8.

**Language SDKs (`podium-py`, `podium-ts`)** _(programmatic access for non-MCP runtimes)_. Thin clients over the registry HTTP API. Used by LangChain, Bedrock, OpenAI Assistants, custom orchestrators, eval harnesses, build pipelines, notebooks. See §7.6.

Pluggable interfaces shared across the consumers:

- **IdentityProvider**: supplies the OAuth-attested identity attached to every registry call. Client-side built-ins: `oauth-device-code` and `injected-session-token`. Registry-process built-ins: `oidc-jwt`, for a deployment where the registry verifies the caller's token itself, whether a gateway forwarded it or the registry obtained it through the §6.3.4 exchange, and `trusted-headers`, for a deployment that runs the registry behind a gateway that has already authenticated the caller (§6.3.3). Additional implementations register through the interface.
- **LocalOverlayProvider**: optional. When configured, reads artifact packages (an `ARTIFACT.md`, a `SKILL.md`, or both, per the §4.2 discovery rule) from a workspace filesystem path and merges them as the workspace local overlay (§6.4). Available across every consumer.
- **HarnessAdapter**: translates canonical artifacts into harness-native format at delivery time (MCP materialization or `podium sync` write). Built-ins cover Claude Code, Claude Desktop, Claude Cowork, Grok Build (formerly Cursor), Codex, Gemini CLI, OpenCode, Pi, Hermes; `none` (default) writes the canonical layout as-is. See §6.7 for the full roster with documentation links. The language SDKs run no harness adapter. Their `materialize()` writes the canonical layout that the `none` adapter produces, and harness-native layouts come from `podium sync` (§7.5) or the MCP server (§6.7). §7.6 defines the SDK `harness` argument.

**Shared library code (Go).** All the spec-defined logic that operates on artifacts and domains lives in a single Go module that every Go-built component imports. This includes manifest parsers (`ARTIFACT.md`, `SKILL.md`, `DOMAIN.md`), the glob resolver, `LayerComposer`, the visibility evaluator, the `HarnessAdapter` interface and its built-in adapters, materialization (atomic write), and lint rules. The registry binary embeds the module behind the HTTP API. The MCP server and `podium sync` in server-source mode are thin HTTP clients that call the registry, then invoke the same module's materialization writer locally. `podium sync` in filesystem-source mode (§13.11) calls the module's parser, composer, and writer functions directly, skipping HTTP. There is a single canonical implementation per concern: the same composer, parsers, merge logic, and harness output run in every deployment mode. This is the structural reason migrations between deployment modes (e.g., §13.11.6: filesystem source → standalone server pointed at the same directory) preserve behavior with no separate validation surface. The language SDKs (`podium-py`, `podium-ts`) are independent HTTP clients in their own languages and do not share this module; they only work against a Podium server (§7.6).

Configuration: env vars, command-line flags, or a config file the host/user supplies. See §6.

**Hosts** _(not Podium components)_. Any system that consumes the catalog: MCP-speaking agent runtimes, file-based harnesses, programmatic runtimes. Hosts choose the consumer that fits their architecture.
