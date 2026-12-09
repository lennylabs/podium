---
title: HTTP API
nav_order: 2
description: "Reference for the Podium registry's HTTP/JSON API: authentication, discovery, materialization, layer management, webhooks, administration, and health."
---

# HTTP API

This page is the reference for the registry's HTTP/JSON API. Every consumer speaks this API: the MCP server, the language SDKs, `podium sync` against a server, and the read CLI. The registry accepts no direct MCP connections. The MCP server is a consumer that translates HTTP responses into MCP messages.

Each endpoint entry gives the method and path, the authorization it requires, its parameters, the response, the endpoint-specific errors, and notes. Every error uses the envelope described in [Error codes](error-codes), which also catalogs every code.

---

## Authentication

Every call carries an OAuth-attested identity. The registry validates the JWT signature, reads claims (`sub`, `groups`, and `email` when the token's `email_verified` claim is `true`, or whenever `PODIUM_ACCEPT_UNVERIFIED_EMAIL` is set), and composes the caller's effective view. [Verified email](../deployment/content/access-control#verified-email) describes the email rule.

| Header | Value |
|:--|:--|
| `Authorization` | `Bearer <jwt>` |

The registry resolves the caller through the provider named by its `PODIUM_IDENTITY_PROVIDER`. The registry-process values are below.

| Provider | How the registry resolves the caller |
|:--|:--|
| `injected-session-token` | The caller presents a runtime-issued signed JWT. The deployment configures the registry at startup to trust the runtime's signing key through `PODIUM_RUNTIME_KEYS_PATH`, which names a file written with `podium admin runtime register --keys-file`. The registry verifies the signature on every call. |
| `oidc-jwt` | The caller presents an IdP-signed token that the registry verifies itself. The registry checks the signature, `iss`, and `aud` against the issuer's JWKS. |
| `trusted-headers` | An authenticating reverse proxy asserts the identity in `X-Podium-User-Sub`, `X-Podium-User-Email`, `X-Podium-User-Groups`, and `X-Podium-User-Org`, optionally authenticated with `X-Podium-Proxy-Secret`. |

On a single-tenant registry with `PODIUM_EXPECTED_ORGANIZATION` set, a caller whose organization value (the `org_id` claim, or `X-Podium-User-Org` under `trusted-headers`) is absent or differs is anonymous on every route, so it holds no admin role and sees public visibility only. [Organization visibility](../deployment/content/access-control#organization-visibility) describes the setting.

Under `oidc-jwt`, the token reaches the registry in one of two locations:

- **The configured token header.** A gateway forwards the token there, or a CLI, an SDK, or another API client presents a token it acquired through the device-code flow.
- **The `__Host-podium_session` cookie.** The registry obtained the token for a browser through the sign-in routes in [Browser session](#browser-session).

The registry reads the configured token header first. It reads the cookie only where that header carries no `Bearer` credential and the browser flow is enabled on that registry. A request that carries a bearer credential in neither location is anonymous rather than rejected, and it sees public visibility only.

`oauth-device-code` is the consumer-side provider. The MCP server and the CLI run the interactive device-code flow on first use, cache the token in the OS keychain, and refresh it transparently. An SDK runs the flow only when the calling code invokes it, holds the token in memory, and neither persists nor refreshes it. The registry ships no request-time verifier for `oauth-device-code`, so setting it on the registry process aborts startup with `config.identity_provider_unverified`.

In public-mode deployments, the OAuth flow is skipped and the registry serves anonymously. The audit log records `caller.identity = "system:public"`.

### Browser session

Where the registry serves the web UI and the browser flow is enabled (`--web-ui-auth` / `PODIUM_WEB_UI_AUTH`), the registry signs the browser in itself. It redirects the browser to the identity provider, performs the authorization-code exchange server-side, and returns the resulting IdP-signed token to the browser in a cookie.

That token is the same credential `oidc-jwt` accepts in the configured token header. The browser flow adds no credential kind, and the registry keeps no session record.

The flow sets the two cookies below and no others. Both carry the `__Host-` prefix, `HttpOnly`, `Secure`, `Path=/`, and `SameSite=Lax`, so neither is readable from the page.

| Cookie | Carries | Lifetime |
|:--|:--|:--|
| `__Host-podium_session` | the access token the callback obtained | the token's own `exp`, so the cookie carries no `Max-Age` |
| `__Host-podium_auth` | the single-use pre-authorization transaction: the `state` and the PKCE `code_verifier` the sign-in route minted | the configured transaction TTL (`PODIUM_WEB_UI_AUTH_TRANSACTION_TTL`, 10 minutes by default) |

The registry registers the three routes below only where the browser flow is enabled. A registry that boots with the flow disabled serves none of them. It answers a request for one of those paths as it answers any path it does not register on that deployment.

```
GET  /v1/ui/auth/sign-in     mint the transaction and redirect to the identity provider
GET  /v1/ui/auth/callback    exchange the authorization code and set the session cookie
POST /v1/ui/auth/sign-out    clear both cookies
```

#### `GET /v1/ui/auth/sign-in`

Mints the `state` and the PKCE `code_verifier` for one transaction, returns both in `__Host-podium_auth`, and redirects the browser to the configured authorization endpoint.

#### `GET /v1/ui/auth/callback`

Completes the sign-in. The callback compares the returned `state` against `__Host-podium_auth` before it inspects anything else in the query. It then proceeds as follows:

| Outcome | Response |
|:--|:--|
| The cookie is absent, expired, or carries a different `state`. | `403 auth.csrf_invalid` |
| The query carries the identity provider's `error` parameter. | No exchange runs. The browser returns to `/app/` without a session being established or replaced, and no error code applies. |
| The identity provider cannot be reached, or its token endpoint answers with a `5xx`. | `500 registry.unavailable` |
| The identity provider answers the exchange and refuses it. | `502 auth.exchange_failed` |
| The exchange succeeds. | The access token is returned in `__Host-podium_session`. |

Every response the callback emits clears `__Host-podium_auth`, which makes the transaction single-use.

#### `POST /v1/ui/auth/sign-out`

Clears both cookies on every request it serves. The response carries `Clear-Site-Data: "cache"`, so the browser discards the responses it cached for the registry and the next person to use the browser reads none of them.

#### Browser-origin gate

The registry refuses a state-changing request that carries cross-site browser-origin evidence with `403 auth.csrf_invalid`. The refusal happens before the handler runs, whatever credential authenticated the request.

| Term | Definition |
|:--|:--|
| State-changing request | A request whose method is other than `GET`, `HEAD`, or `OPTIONS`. |
| Cross-site browser-origin evidence | A `Sec-Fetch-Site` header whose value is other than `same-origin` or `none`, or an `Origin` header whose host and port differ from the host and port the request's own `Host` header names. |

Notes:

- The scheme is not compared. An HTTP `Host` header carries none, and a registry behind a TLS-terminating gateway cannot observe the browser-facing one.
- A state-changing request carrying neither header carries no browser-origin evidence and is admitted. A CLI, an SDK, or any other non-browser client sends such requests.
- The sign-in and callback routes sit outside the gate. Each answers on `GET`, and a browser that already holds `__Host-podium_session` sends it on both, so a gate covering them would refuse every re-sign-in.
- The gate reads the request rather than the deployment. It runs on a registry that enables no browser flow and on one that serves no web UI.

### Session posture

Reports the deployment's identity posture, the caller's own resolved subject, and what that caller may do on the layer operations in [Layer management](#layer-management).

```
GET /v1/ui/session
```

**Authorization.** None required. The endpoint refuses no request for lack of a credential. A credential the request carries is verified so the response can report `subject` and `email` and evaluate `layer_capabilities`, and for no other purpose. A request that resolves no subject is answered `200` with `subject` absent.

**Availability.** The registry registers this path wherever it serves the web UI, whether or not the browser flow is enabled. A registry started without the web UI never registers it and answers a request for it as it answers any path it does not register.

**Response.**

```json
{
  "identity_provider_configured": true,
  "public_mode": false,
  "browser_auth": {
    "enabled": true,
    "sign_in_path": "/v1/ui/auth/sign-in",
    "sign_out_path": "/v1/ui/auth/sign-out"
  },
  "subject": "alice@acme.com",
  "email": "alice@acme.com",
  "layer_capabilities": {
    "manage_any_layer": false
  }
}
```

| Field | Description |
|:--|:--|
| `identity_provider_configured` | Whether an identity provider is configured. It never names which one. |
| `public_mode` | Whether public mode is engaged. |
| `browser_auth.enabled` | Whether the browser flow is enabled on this deployment. |
| `browser_auth.sign_in_path`, `browser_auth.sign_out_path` | Present only when the browser flow is enabled, because the flow's routes are registered only then. |
| `subject` | The verified subject of the request that asked. Present only when one resolves. |
| `email` | The requesting caller's own email as the configured identity provider recorded it, which under `oidc-jwt` and `injected-session-token` is the token's email only when its `email_verified` claim is `true`, unless `PODIUM_ACCEPT_UNVERIFIED_EMAIL` is set. Present only where one resolves and is non-empty. It belongs to the caller that asked and to no other caller. |
| `layer_capabilities.manage_any_layer` | Whether this deployment's layer endpoints admit this caller on the `admin` arm, which is also whether the [trust floor read](#read-the-trust-floor) admits this caller. See the notes below. |

The response carries no other field. In particular, it carries no issuer, client identifier, endpoint, filesystem path, or other configuration value. It carries no subject, email, or authorization belonging to any caller other than the one that asked.

Notes on `layer_capabilities`:

- The `admin` arm decides a write on a layer the caller does not own, every operation the [local-source authorization rule](#local-source-authorization) governs, and the [trust floor read](#read-the-trust-floor).
- On a registry started with no identity provider configured, the layer endpoints admit every caller on that arm. The member is true there, including on a request that resolves no subject.
- On a registry started in public mode, the member is true only for a request that carries the [operator token](#operator-token-in-public-mode). A browser sends no such header, so the member is false for the web UI, and the web UI offers no layer control.
- On a multi-tenant registry, the member is evaluated in the tenant the caller's organization selects. It is false for a request that resolves to no tenant, which every layer write and the trust floor read refuse.
- A caller that the layer endpoints reject with `401 auth.tenant_unknown` is answered `200` with the member false.
- The object and its member are always present. Where the deployment determines no capability for the request, the member is false.
- The object predicts a server decision rather than reporting a grant. It is a snapshot taken when the read was answered, and an operation a client offers on the strength of it can still be refused. The envelope the operation's own endpoint returns remains the authority.

---

## Client identification

A request to a `/v1/` control-plane route can name its client software in the `X-Podium-Client` header. The value is `application/x-www-form-urlencoded`.

```http
GET /v1/search_artifacts?query=x HTTP/1.1
X-Podium-Client: name=acme-evals&version=1.2.0&harness=cursor
```

| Member | Description |
|:--|:--|
| `name` | The client software. Podium's own clients send `mcp`, `cli`, and `sdk`, and any other caller sends a name of its own choosing. |
| `version` | The client software's release. |
| `host` | The `clientInfo.name` of the MCP `initialize` request. Only the MCP server sends it. |
| `host_version` | The `clientInfo.version` of the MCP `initialize` request. Only the MCP server sends it. |
| `harness` | The harness adapter value of the sending process. |
| `purpose` | `sync` on a request that installs artifacts into a harness's configuration rather than using them. `preview` on a `search_artifacts` request that a client runs before the reader submits the query, which the [usage report](#usage-report) counts no search hit for. |

The registry parses and sanitizes the value as follows:

- It ignores a value longer than 1024 bytes and a value that does not parse.
- When a member repeats, it uses the first occurrence. It ignores unknown members.
- In each member, it replaces every byte other than an ASCII letter, a digit, a space, `.`, `_`, `-`, `+`, `/`, `(`, or `)` with `_`, and then truncates the member to 64 bytes.
- A value that leaves no non-empty member after sanitization is treated as absent and records no `caller.client`.
- It drops a `purpose` other than `sync` and `preview`.
- A member the value does not carry, and every member of an absent or ignored value, is not provided. The [usage report](#usage-report) counts a client or harness that is not provided under `unknown`.

An absent or ignored value never causes a request to fail. The value is never an input to authentication, authorization, visibility, quotas, audit sampling, or tenant selection. The name and version also feed the [client version floor](#client-version-floor), a compatibility check that refuses an old release of a Podium client and decides nothing about who the caller is or what the caller may see. The client name `mcp` makes `search_artifacts`, `load_domain`, and `load_artifact` leave out `mcp-server` artifacts, because the MCP server's hosts cannot connect to a server discovered mid-session. That filter is not access control: a caller that sends `mcp` only narrows its own results. Those three endpoints send `Vary: X-Podium-Client`.

The first-party clients send the header on every control-plane request. They omit it on presigned links, on `/objects` links, and on `/healthz` and `/readyz`.

The value appears in audit records as `caller.client`, as described in [Client software](audit-events#client-software) on the audit events page. The MCP server sends `name=mcp`, every `podium` CLI command sends `name=cli`, and `podium sync` sends `name=cli` with `purpose=sync`. The SDKs send `name=sdk`, or the client name and harness the program configures.

### Client version floor

A registry can refuse a request from a release of the `podium` CLI, the MCP server, or an SDK that is older than a minimum version. The refusal is an upgrade notice for the user of the old client. It reads the self-reported `X-Podium-Client` value, so it does not control access.

The registry keeps a minimum version for each of the client names `cli`, `mcp`, and `sdk`. Each registry release carries a built-in minimum, which can be absent, and an operator can raise it with `PODIUM_CLIENT_MIN_VERSIONS` (see [Client versions](configuration#client-versions)). The registry applies the higher of the two.

The registry refuses a request when each of the following holds:

- The `X-Podium-Client` value is not ignored or treated as absent under the rules above.
- The sanitized `name` is `cli`, `mcp`, or `sdk`, and that name has a minimum.
- The sanitized `version`, read without one leading `v` or `V`, is a Semantic Versioning 2.0.0 version. A release binary reports the name of its tag, such as `v0.7.0`, which the registry reads as `0.7.0`.
- That version is lower than the minimum by Semantic Versioning precedence. A pre-release is lower than its release, so `0.8.0-rc.1` is lower than `0.8.0`.

Every other request is admitted, including one with no header, another client name, no `version`, or a version that does not parse. `/healthz`, `/readyz`, `/metrics`, the web UI under `/app/`, the redirect from `/`, and the routes under `/v1/ui/` are admitted whatever the header carries.

The registry checks the floor before it authenticates the request, so a client whose token has expired receives the refusal rather than an authentication error. A refused request records no audit event, counts against no quota, and adds nothing to the usage report. The registry writes one log line per refusal with the client name, the reported version, and the minimum.

The refusal is answered with `400` and the `registry.client_version_unsupported` envelope:

```json
{
  "code": "registry.client_version_unsupported",
  "message": "Your current version (0.7.0) is no longer supported. Please update podium. More info: https://wiki.acme.com/podium",
  "details": { "client": "cli", "version": "0.7.0", "minimum": "0.8.0" },
  "retryable": false,
  "suggested_action": "Update the client to version 0.8.0 or later."
}
```

The `message` is the operator message set by `PODIUM_CLIENT_UPGRADE_MESSAGE`, with `{version}` and `{minimum}` replaced by the reported version and the minimum. Without an operator message it is `Podium client version {version} is no longer supported by this registry; update to version {minimum} or later.` with the same replacements.

Podium's clients identify the refusal by its code in the answer to a request that carried `X-Podium-Client`, so a response from object storage or an identity provider never counts as a refusal. They remove every control character from the message, replace invalid UTF-8, and keep the first 1024 code points before they show it. The `podium` CLI writes the message alone on standard error and exits 1, the MCP server returns it as the text of the tool error, and the SDKs raise `ClientVersionUnsupported`.

## Request body limit

The registry reads at most `PODIUM_REQUEST_MAX_BODY_BYTES` of a request body, 4194304 bytes (4 MiB) by default, as [Request bodies](configuration#request-bodies) describes. The limit applies to every route whose request body the registry reads, including the [bulk load](#load_artifacts-bulk), `POST /v1/usage`, the layer and administration routes, and the [ingest webhook](#ingest-webhook). The SCIM receiver under `/scim/v2/` is outside it, and `PODIUM_SCIM_MAX_BODY_BYTES` bounds its bodies.

A request whose body is larger than the limit is refused with `413` and the `registry.request_too_large` envelope. The registry refuses a request whose `Content-Length` declares a larger size before it reads the body, and it refuses a body sent without a `Content-Length` when the body exceeds the limit as it is read. Bytes after the JSON value of the body count toward its size. The refused request has no effect: it loads, counts, records, and writes nothing.

```json
{
  "code": "registry.request_too_large",
  "message": "The request body is larger than the registry's limit of 4194304 bytes.",
  "details": { "limit_bytes": 4194304 },
  "retryable": false,
  "suggested_action": "Send a smaller request, such as a batch that names fewer IDs, or ask the registry operator to raise PODIUM_REQUEST_MAX_BODY_BYTES."
}
```

A request that the registry refuses for another reason before it reads the body receives that refusal, whatever the size of the body. A failed authentication, a read-only refusal, and a missing operator token are such refusals.

## Trace ID header

The registry takes the `trace_id` of a request's audit records from a valid W3C `traceparent` header, otherwise from a valid `X-Podium-Trace-Id` header, and otherwise generates one. A valid `X-Podium-Trace-Id` value is 32 hexadecimal characters that are not all zeros, and the registry records it in lowercase.

```http
GET /v1/search_artifacts?query=x HTTP/1.1
X-Podium-Trace-Id: 4bf92f3577b34da6a3ce929d0e0e4736
```

The header names an audit trace ID and carries no trace context. It neither starts nor parents a span, and it has no effect on the registry's sampling decision. `podium-mcp` sends it on the registry requests of a meta-tool call when its trace export is off, so its local audit records and the registry's share the ID.

The error envelope of a failure inside the registry carries the request's trace ID in `trace_id`, and the registry log records the underlying error on a line with the same value. [Failures inside the registry](error-codes#failures-inside-the-registry) describes the envelope.

## Response caching

Every response under `/v1/`, under `/scim/v2/`, and on the [`/objects/{key}` route](#object-bytes) depends on the caller's identity, because the registry filters it by the caller's visibility. Each such response, an error response included, carries the `private` cache directive, so a CDN or a proxy in front of the registry does not store it and serve it to another caller.

| Response | `Cache-Control` |
|:--|:--|
| Every response under `/v1/`, under `/scim/v2/`, and on `/objects/` | `private, no-cache` |
| `/healthz`, `/readyz`, `/metrics`, and the web UI assets under `/app/` | None from this rule |

Under `no-cache`, a cache that belongs to the caller keeps a response only to revalidate it, and the registry evaluates the caller's visibility again before it answers `304`. A browser that kept a response therefore receives it again only while the caller is still entitled to it.

`GET` and `HEAD` on `/objects/{key}` and a served [attestation bundle](#get-an-attestation) also carry an `ETag` that names their content: `"sha256:<key>"` for an object, and `"<digest>"` for a bundle. A request whose `If-None-Match` matches the tag is answered with `304` and no body after the visibility check, and with the route's not-found response when the caller fails it. A `load_artifact` response carries an entity tag that names the served copy, which [Revalidation](#revalidation) describes.

[Sign-out](#post-v1uiauthsign-out) answers with `Clear-Site-Data: "cache"`, so the browser discards the responses it cached for the registry.

An object fetched through a presigned S3 URL comes from the bucket and carries `public, max-age=31536000, immutable`, because any holder of the URL can fetch it until it expires.

---

## SLO targets (server source)

| Endpoint | p99 |
|:--|:--|
| `load_domain` | < 200 ms |
| `search_domains` | < 200 ms |
| `search_artifacts` | < 200 ms |
| `load_artifact` (manifest only) | < 500 ms |
| `load_artifact` (manifest + ≤10 MB resources, cache miss) | < 2 s |

---

## Discovery

The discovery endpoints answer from the caller's effective view.

### `load_domain`

Returns the map for a domain path.

```
GET /v1/load_domain?path={path}&depth={n}
```

**Parameters.**

| Parameter | Description |
|:--|:--|
| `path` | The domain path. An empty `path` returns the registry root. |
| `depth` | The rendering depth. It is bounded by the resolved `max_depth` ceiling. |

**Response.**

```json
{
  "path": "finance",
  "description": "...",
  "keywords": ["...", "..."],
  "subdomains": [
    { "path": "finance/ap", "name": "ap", "description": "..." }
  ],
  "notable": [
    {
      "id": "finance/ap/pay-invoice",
      "type": "skill",
      "layer": "team-finance",
      "summary": "...",
      "source": "featured",
      "folded_from": "<canonical subpath; omitted when not folded>",
      "attestation_outcome": {"outcome": "verified", "evaluated_at": "2026-11-20T09:14:05Z"}
    }
  ],
  "note": "Notable list reduced from 10 to 4 to fit the response budget."
}
```

`note` is omitted when no reduction occurred. Each notable entry carries `layer`, the layer whose copy of the artifact the caller is served. An entry for a row that a release before layers were recorded stored carries no `layer`. Each notable entry also carries the [attestation outcome](#attestation-outcome-of-a-listed-artifact) of the version it names in that copy, and omits it when the registry has not evaluated that version.

**Errors.**

| Code | When |
|:--|:--|
| `404 domain.not_found` | The path resolves to no visible domain. A path exists when the caller sees an artifact whose home lies at or below it, outside every unlisted folder, or a `DOMAIN.md` at or below it that is not unlisted. The response budget and the `mcp` client filter do not decide it, so a domain whose rendered response is empty still answers. |

**Notes.**

- The discovery rules govern output rendering: depth, folding, notable count, and response budget. See [Authoring → Domains](../authoring/domains).
- A folded subdomain contributes the artifacts of its subtree set, as the [domain listing](#domain-listing) defines it, so folding surfaces no artifact under an unlisted folder that no listed domain imports and none that the subdomain's own `exclude:` removes.
- The notable list is capped and carries no cursor. The [domain listing](#domain-listing) lists every artifact of a domain.

### `search_domains`

Runs hybrid retrieval over each domain's projection: the frontmatter `description`, the `keywords`, and the truncated body.

```
GET /v1/search_domains?query={q}&scope={path}&top_k={n}
```

**Parameters.**

| Parameter | Description |
|:--|:--|
| `query` | The search text. |
| `scope` | A domain path that restricts the search to a subtree. |
| `top_k` | The number of results. Defaults to 10. The maximum is 50. |

**Response.** Ranked domains are returned under the `domains` key.

```json
{
  "query": "vendor payments",
  "total_matched": 8,
  "domains": [
    {
      "path": "finance/ap",
      "name": "ap",
      "description": "...",
      "keywords": ["...", "..."],
      "score": 0.87
    }
  ]
}
```

**Errors.**

| Code | When |
|:--|:--|
| `400 registry.invalid_argument` | `top_k` is above 50. |
| `429 quota.search_qps_exceeded` | The tenant's search QPS budget is exhausted. |

### `search_artifacts`

Runs hybrid retrieval over artifact frontmatter.

```
GET /v1/search_artifacts?query={q}&type={type}&tags={tag1},{tag2}&scope={path}&top_k={n}&session_id={uuid}&as_admin={bool}&attestation_outcome={outcome}
```

**Authorization.** Any caller. `as_admin` requires the admin role.

**Parameters.** Every parameter is optional.

| Parameter | Description |
|:--|:--|
| `query` | The search text. When `query` is omitted, the endpoint returns artifacts matching the filters in default order. This is the browse call. |
| `type` | Filters by artifact type. |
| `tags` | A comma-separated tag filter. |
| `scope` | A domain path that restricts the search to a subtree. |
| `top_k` | The number of results. Defaults to 10. The maximum is 50. |
| `session_id` | The session identifier, at most 256 bytes. A longer one is refused with `400 registry.invalid_argument`. |
| `as_admin` | `1` or `true` requests the admin diagnostic visibility override, which searches across every layer regardless of the caller's visibility. |
| `attestation_outcome` | `verified`, `failed`, or `not_evaluated`. The search matches only artifacts whose latest version the registry serves with that outcome. The filter applies before ranking and before `top_k` cuts the page, so `total_matched` counts only the matching artifacts. |

**Response.**

```json
{
  "query": "variance analysis",
  "total_matched": 47,
  "results": [
    {
      "id": "finance/close-reporting/run-variance-analysis",
      "type": "skill",
      "version": "1.2.0",
      "layer": "team-finance",
      "score": 0.83,
      "frontmatter": "name: run-variance-analysis\ntype: skill\nversion: 1.2.0\n...",
      "attestation_outcome": {"outcome": "verified", "evaluated_at": "2026-11-20T09:14:05Z"}
    }
  ]
}
```

Each result's `frontmatter` is the frontmatter block of the artifact's served `ARTIFACT.md` document, as a string. For a skill with no `ARTIFACT.md`, it is the frontmatter block of the synthesized document that `load_artifact` serves for it, `---\ntype: skill\nversion: <version>\n---\n`, where `<version>` is the result's `version`. When the block cannot be read, the result carries no `frontmatter` key and is still returned. Each result carries `layer`, the layer whose copy of the artifact the caller is served, and a result for a row that a release before layers were recorded stored carries no `layer`.

#### Attestation outcome of a listed artifact

Each `search_artifacts` result and each `load_domain` notable entry carries `attestation_outcome` for the version it names in the copy of the layer its `layer` member names, which is the artifact's latest version. An entry without `layer` carries the outcome of the row that an earlier release stored with no layer. The member has the format of the [`load_artifact` member](#load_artifact): `outcome` is `verified` or `failed`, `failure` carries the code, the scope, the constraint, and the requirement of a failed outcome, and `evaluated_at` is the time of the evaluation. The member is absent for a version the registry has not evaluated. While a layer's trust policy is invalid, a `verified` version of the layer is listed as `failed` with `ingest.attestation_policy_invalid`, as a load serves it. A listed entry carries no `attestations` member: load the artifact to read its links.

The registry asserts the outcome, which states the check the registry made at ingest. A consumer that has to rely on it verifies the attestations under its own [consumer attestation policy](../signing-and-attestation/consumers/attestation-policy).

The MCP server removes the member from the `search_artifacts` and `load_domain` meta-tool results, and the `search_artifacts` meta-tool declares no `attestation_outcome` argument.

**Errors.**

| Code | When |
|:--|:--|
| `403 auth.forbidden` | `as_admin` was requested by a caller without the admin role. |
| `400 registry.invalid_argument` | `top_k` is above 50, or `attestation_outcome` is not `verified`, `failed`, or `not_evaluated`. |
| `429 quota.search_qps_exceeded` | The tenant's search QPS budget is exhausted. |

---

## Materialization

### `load_artifact`

Returns one artifact: its manifest, its bundled resources, and the integrity fields a consumer verifies.

```
GET /v1/load_artifact?id={id}&layer={layer}&version={v}&session_id={uuid}&as_admin={bool}
```

**Authorization.** Any caller who can see the artifact. `as_admin` requires the admin role.

**Parameters.**

| Parameter | Required | Description |
|:--|:--|:--|
| `id` | Yes | The artifact ID, as a bare canonical ID. An `id` that holds `@` is refused with `400 registry.invalid_argument`, so a layer-qualified reference such as `finance/ap/pay-invoice@layer:team-finance@1.2.0` is sent as its parts: `id`, `layer`, and `version`. |
| `layer` | No | The ID of the layer whose copy to load, such as `team-finance`. A [layer ID](../deployment/content/layers#layer-ids) holds only characters that query encoding writes as themselves, and a value that breaks the layer ID rule is answered as a layer that does not exist. The version resolves over that layer's versions alone. An empty value is treated as absent, and an absent `layer` loads the copy of the caller's serving layer. [Layer-qualified loads](#layer-qualified-loads) describes the answer. |
| `version` | No | The version to load. Defaults to `latest`. The version resolves within one layer's copy: the named `layer`, or the caller's serving layer. [Copies in several layers](#copies-in-several-layers) describes the serving layer. A value that is no version form is refused with `400 registry.invalid_argument` before the registry reads any layer, so the answer is the same whether the ID exists, is hidden, or is held by the named layer. A content pin is `sha256:` followed by 64 hexadecimal digits, which selects by `content_hash`, or `sha384:` followed by 96, which selects by `content_digest`, in either letter case. |
| `session_id` | No | The session identifier, at most 256 bytes; a longer one is refused with `400 registry.invalid_argument`. The first `latest` lookup within a session records the serving layer and the version, and subsequent same-id lookups in the session reuse that copy, so the host sees a consistent snapshot. A load that names a `layer` neither reuses nor records the session's lookup. The registry records the lookup under the caller's tenant, the caller's subject (or one anonymous caller for every unauthenticated request), and the `session_id`, so another caller that sends the same `session_id` does not reuse it. A recorded copy is served only while its layer is visible to the caller and its version is still served, including after another layer of the caller's view gains the ID. The registry keeps a bounded number of these records per tenant and drops one no load has used for a while, as `PODIUM_SESSION_PIN_LIMIT` and `PODIUM_SESSION_PIN_IDLE_TIMEOUT` set; a session whose record was dropped resolves `latest` again on its next load. |
| `as_admin` | No | `1` or `true` requests the admin diagnostic visibility override. |

**Request headers.**

| Header | Description |
|:--|:--|
| `X-Podium-Delivery-Record` | The highest delivery record version the client implements, as a decimal integer with no sign and no leading zero. At a registry whose signing key is Ed25519, or that runs without a signing key, a value from `3` to `2147483647` selects a version 3 delivery record, which names the serving layer and carries SHA-384 digests, and every other value, and an absent header, selects version 2. A registry whose signing key is ML-DSA-87 serves version 4 whatever the header holds. [Delivery record version](#delivery-record-version) describes the versions. |
| `If-None-Match` | The entity tag of a cached response, for [revalidation](#revalidation). |

#### Copies in several layers

Several layers can hold an artifact with the same ID. A load that names no `layer` serves the copy of the caller's serving layer: the first layer that holds the ID in the order of the caller's own user-defined layers, then the admin-defined layers, then every other user-defined layer the caller sees, then the rows an earlier release stored with no layer. Within each group a higher stored layer order ranks higher, and two layers of one order rank by layer ID, the greater ID higher. A caller sees another user's layer, and the rows with no layer, only under `as_admin` or on a registry that does not enforce visibility, and on such a registry no caller owns a layer. [Copies of one ID in several layers](../deployment/content/layers#copies-of-one-id-in-several-layers) gives examples.

The version resolves within the serving layer's copy. A pin that the serving layer's versions cannot meet, an exact version, a range, or a content hash, is answered with `404 registry.not_found`, even when another layer the caller sees holds a matching version. The registry stores no content digest, so it resolves a `sha384:` pin by running the stored-row admission check on each candidate version, newest first, and comparing the content digest of the admitted bytes. A candidate that fails admission is skipped and logged. When no candidate matches and one or more candidates failed admission, the registry answers with the admission error of the newest candidate that failed, such as `materialize.content_hash_mismatch`, rather than `404`. A registry of 0.8.0 or earlier answers a `sha384:` pin as a value that is no version form. The response names the serving layer in `layer` and the visible layers below it that hold the ID in `overrides`.

#### Layer-qualified loads

Several layers can hold an artifact with the same ID. A load that names a `layer` reads that layer's copy and resolves the version over that layer's versions alone. A pin that the layer's versions cannot meet is answered with `404 registry.not_found`, even when another layer the caller can see holds a matching version. The body is the body of a load of a layer that does not exist, and its message names the artifact rather than the pin. Under `as_admin`, every layer of the tenant can be named, so an admin reaches another user's personal copy.

A load that names a layer that does not exist, that the caller cannot see, or that was unregistered gets the answer of an artifact that does not exist: the same `404 registry.not_found` body, the same audit events, and no usage count. A caller therefore learns nothing about a layer it cannot see by naming it. A layer of another tenant reads as a layer that does not exist.

Layer IDs are not secret. Layer registration answers differently for a taken ID, so keep confidential names out of layer IDs.

#### Delivery record version

The [delivery record](#verifying-a-response) exists in three versions. Version 3 also frames the serving layer, so a client that verifies a version 3 record knows which copy it received. Version 3 also frames SHA-384 digests: the content digest of the stored artifact and a content digest for each bundled resource, and its `delivery_hash` is a SHA-384 digest written `sha384:` followed by 96 lowercase hexadecimal digits. Version 2 frames no layer and no SHA-384 digest, and its `delivery_hash` is a SHA-256 digest written `sha256:` followed by 64 lowercase hexadecimal digits. Version 4 frames the fields of version 3 under the tag `podium/delivery-record/4`, and its delivery signature is an ML-DSA-87 signature where version 3 carries an Ed25519 signature.

The registry's signing key decides between version 3 and version 4. A registry whose signing key is ML-DSA-87 serves version 4 to every request, whatever version the request names and in whatever form, a request that names none included. Every other registry, including one that runs with `PODIUM_SIGN=none`, serves the version the request selects by naming the highest record version its client implements:

| Request | Record version |
|:--|:--|
| `load_artifact` whose `X-Podium-Delivery-Record` holds an integer from `3` to `2147483647`, such as `3` or `4` | 3 |
| `load_artifacts` whose body carries `"delivery_record"` with an integer value from 3 to 2147483647, such as `3` or `4.0` | 3, for every item |
| Every other request, including another header value or body value | 2 |

The header holds the integer alone, with optional spaces or tabs around it, so a list of versions, a value with a parameter, a value with other white space, and a header sent on more than one field line select version 2. The body member is matched by its exact name, so `DELIVERY_RECORD` names no version. A client that names version N implements every record version from 3 to N. A client of a later release that implements a later record version names that version, and a registry whose signing key is Ed25519 answers it with version 3. A client that names no version, such as the 0.7.0 `podium` CLI and SDKs, receives version 2 from such a registry and version 4 from a registry whose signing key is ML-DSA-87.

A response, and each `ok` batch item, that carries a version 3 or version 4 record carries `"delivery_record"` with that version and the `content_digest` members. A response or item that carries a version 2 record carries no `delivery_record` member and no `content_digest` member, at the top level, in a link object, or in a batch reference. A party on the network path that removes the request header makes a registry whose signing key is Ed25519 serve version 2, which leaves the serving layer unattested. A registry whose signing key is ML-DSA-87 serves version 4 whatever the request names, so rewriting the request selects no other version from it. A version 2 record carries the SHA-256 delivery hash alone and no SHA-384 digest, and `podium-mcp`, `podium verify`, and the SDKs accept it on a load that names no layer while the [layer verification setting](configuration#layer-verification-setting) is `false`. A party that rewrites the header to name an older version has the same effect, so a consumer refuses an older version only through a setting or a lock floor.

The consumers of this release, `podium-mcp`, `podium sync`, `podium verify`, and the language SDKs, send `X-Podium-Delivery-Record: 4` on every load, and the SDKs send `"delivery_record": 4` on every bulk load. They verify a version 4 delivery signature only under the ML-DSA-87 keys of their verification key set and a version 3 signature only under its Ed25519 keys, so a consumer that holds no Ed25519 key refuses every version 3 record with `materialize.signature_invalid`. They accept a version 2 record from a registry before 0.8.0, except on a load that names a layer explicitly, under the [layer verification setting](configuration#layer-verification-setting) set to `true`, and in a `podium sync` target whose lock records the [record version floor](cli#record-version-floor), each of which refuses it.

#### Later record versions

A record version fixes its serialization, the digest algorithm and tag of each value it carries, its members, and its signature format. A change to any of them is a new record version, so a registry of a later release keeps serving a client the version it names, or refuses the client with an upgrade notice. The consumers of this release refuse a record whose `delivery_record` holds an integer from 5 to 2147483647 with `materialize.record_version_unsupported`, before they read any other member, under every signature policy. A consumer of 0.8.0, which implements version 3, refuses a version 4 record from a registry whose signing key is ML-DSA-87 the same way:

```json
{
  "code": "materialize.record_version_unsupported",
  "message": "The registry served delivery record version 4, which this release of the Podium client does not implement; update the client.",
  "details": { "served": 4, "implemented": 3 },
  "retryable": false,
  "suggested_action": "Update the client to a release that implements delivery record version 4."
}
```

The consumer caches, returns, and writes nothing from such a record. Update the client to a release that implements the served version. A release of the registry that stops serving a record version raises its built-in [client version floor](#client-version-floor) for the clients that receive that version, including the clients that name no version and receive version 2, so their users read the floor's upgrade notice before any record. A client release that refuses the version served in its place with the upgrade notice above needs no raised minimum, so the built-in minimums do not follow the registry's signing key: a 0.8.0 client of a registry whose signing key is ML-DSA-87 reads the upgrade notice of `materialize.record_version_unsupported` on every load.

The registry can change how it computes `content_hash` and the content digest without a new record version, because a record carries both as strings and no consumer recomputes either from a response. Such a change rewrites the stored `content_hash` values at the registry's first start and changes the content digest, which the registry computes per response and does not store, and a `sha256:` pin that names a value from before the change then matches no version.

#### Revalidation

A `HEAD` request revalidates the consumer's resolution cache. It carries no body and these headers:

| Header | Value |
|:--|:--|
| `ETag` | The entity tag the `GET` of the same request carries, for the record version the registry serves that request. |
| `X-Podium-Content-Hash` | The content hash of the served version. |
| `X-Podium-Version` | The served version. |
| `X-Podium-Layer` | The serving layer's ID, as it is. Absent for a row that a release before layers were recorded stored. |
| `X-Podium-Artifact-Revision` | The time the registry stored the served version, in the form of `artifact_revision`. |

A `GET` that carries a matching `If-None-Match` is answered `304 Not Modified`. The entity tag is `"<content_hash>+<fingerprint>"`, where the fingerprint covers the record version, the serving layer, `artifact_revision`, `overrides`, and the attestation members. It is the same on a full response, a `HEAD`, and a `304`. The fingerprint is opaque: send back the entity tag the registry returned rather than computing one.

The tag changes, and a revalidation is answered with the full response, when any of these change:

- The serving layer. Two layers whose copies of an ID share a content hash, such as a verbatim fork, never share a tag.
- `overrides`, for example when a lower layer the caller sees publishes the ID or leaves the caller's view. A load that names the serving layer carries no `overrides`, so its tag differs from the tag of the same copy served to a load that names no layer while another layer is overridden.
- The time the registry stored the served version.
- The record version: a record cached as version 2 and revalidated by a request for version 3 is answered with the full response, and so is the reverse. A record cached as version 3 and revalidated after the registry's key was rotated to ML-DSA-87, which serves version 4, is answered with the full response too.
- A link or the served outcome of the [attestation members](#load_artifact).

A tag of the form `"<content_hash>"`, which earlier releases published, matches no response, so a cache that holds one receives the full response once.

A load that returns a deprecation warning is the exception: its `HEAD` also carries the warning in the `X-Podium-Deprecation-Warning` header, and its `GET` is answered with the full response even when `If-None-Match` matches. The warning can change while the content hash stays the same, when a newer version is deprecated, so a cached copy cannot carry it.

**Response.**

```json
{
  "id": "...",
  "type": "skill",
  "version": "1.2.0",
  "layer": "team-finance",
  "overrides": ["org-defaults"],
  "content_hash": "sha256:...",
  "content_digest": "sha384:...",
  "frontmatter": "---\ntype: skill\nversion: 1.2.0\n---\n<!-- Skill body lives in SKILL.md. -->\n",
  "manifest_body": "...",
  "resources": {
    "scripts/variance.py": "...inline bytes..."
  },
  "large_resources": {
    "assets/model.bin": { "presigned_url": "...", "content_hash": "sha256:...", "content_digest": "sha384:...", "size": 5242880 }
  },
  "delivery_record": 3,
  "delivery_hash": "sha384:...",
  "delivery_signature": "...",
  "artifact_revision": "2025-01-01T00:00:00.000000Z",
  "package_digest": "sha256:...",
  "attestations": [
    {
      "digest": "sha256:5d1f...",
      "predicate_type": "https://slsa.dev/provenance/v1",
      "verdict": "verified",
      "signer": {"instance": "public-good", "issuer": "https://token.actions.githubusercontent.com", "identity": "https://github.com/acme/skills/.github/workflows/podium-attest.yml@refs/heads/main"},
      "attested_at": "2026-11-20T09:14:02Z"
    }
  ],
  "attestation_outcome": {"outcome": "verified", "evaluated_at": "2026-11-20T09:14:05Z"}
}
```

The example answers a request that sent `X-Podium-Delivery-Record: 3`. The response carries these integrity and reference fields:

- `frontmatter` is the served `ARTIFACT.md` document. For a skill with no `ARTIFACT.md`, it is a document the registry synthesizes with exactly these bytes, where `<version>` is the response's `version` and each line ends with a single line feed:

  ```
  ---
  type: skill
  version: <version>
  ---
  <!-- Synthesized by Podium: this skill has no ARTIFACT.md. -->
  ```

  The registry does not store this document. `delivery_hash` covers it, and `content_hash` does not. A batch entry carries the same bytes. Read the version from the `version` member, because an authored `ARTIFACT.md` overlay may omit `version`.
- `layer` names the serving layer: the layer the request named, or the caller's serving layer. It is absent for a row that a release before layers were recorded stored. A version 3 record frames it, and a version 2 record does not.
- `overrides` lists the layers below the serving layer that the caller sees and that hold the ID, highest precedence first, as in `"overrides": ["team-finance", "org-defaults"]`. It is absent when no layer is overridden and on every response to a request that names a `layer`, and it never names the rows an earlier release stored with no layer. Within a session, a load served from the session's recorded copy lists the layers below that copy's layer. No record version covers it, and the entity tag does.
- `delivery_record` is `3` or `4` when the response carries a version 3 or version 4 record and absent for version 2.
- `content_hash` names the stored artifact. It is the resolution-cache key, the `sync.lock` value, and the target of an `@sha256:` pin.
- `content_digest` is present only on a response that carries a version 3 or version 4 record, and it is the target of an `@sha384:` pin; a consumer that sent a `sha384:` pin refuses a record whose `content_digest` differs, or a version 2 record, with `materialize.request_mismatch` and the constraint `content_digest`. It is `sha384:` followed by the lowercase hexadecimal SHA-384 digest of the same canonical serialization of the stored artifact that `content_hash` digests with SHA-256. The registry computes it per response from the bytes its stored-row admission check read, and stores it nowhere. Each link object of such a response, in `large_resources` and in `manifest_body_url`, also carries `content_digest`, the SHA-384 digest of the linked bytes in the same form.
- `delivery_hash` is a digest over the record this response delivers: a SHA-256 digest written `sha256:<hex>` for a version 2 record, and a SHA-384 digest written `sha384:<hex>` for a version 3 or version 4 record. The record covers the identity, version, type, content hash, sensitivity, ingest time, served `ARTIFACT.md` document, manifest body, `SKILL.md`, and each bundled resource's path and content hash. A version 3 or version 4 record also covers the serving layer, the content digest, and each bundled resource's content digest. It is present on every response, for every artifact. The record is framed under the tag `podium/delivery-record/2`, `podium/delivery-record/3`, or `podium/delivery-record/4`, so a verifying consumer must frame the record version the response carries, or the load fails with `materialize.content_hash_mismatch`.
- `delivery_signature` is the registry's signature over `delivery_hash`, minted per response with the registry-managed key: an Ed25519 signature on a version 2 or version 3 record, and an ML-DSA-87 signature under the context `podium/delivery/v1` on a version 4 record. It is absent when the registry runs without a signing key. It is a registry-managed envelope whatever key model signed the artifact at ingest, so a consumer verifies it with the registry-managed verifier under its verification key set.
- `artifact_revision` is the time the registry stored the served version, an RFC 3339 UTC timestamp with six fractional digits, such as `2025-01-01T00:00:00.000000Z`. `delivery_hash` covers it. It is present on every response and on every `ok` batch item, and the entity tag covers it.
- `package_digest` is the package digest that the registry stored for the served version, written `sha256:` followed by 64 lowercase hexadecimal digits. The registry stores the SHA-256 form alone; the SHA-384 form that author attestations also list is computed by each verifier. It covers the path and SHA-256 digest of every file of the package and the `type`, `sensitivity`, `deprecated`, and `replaced_by` values that the package's documents declare. Ingest stores it, and a registry start fills it once for each version stored before the registry computed it. It is absent for a version the registry holds no digest for, such as one a 0.7.0 process stored after that fill, until an ingest finds that version unchanged and stores its digest. `delivery_hash` does not cover it, and no consumer check reads it. A batch item does not carry it.

**Attestation members.** The response carries the author attestation provenance of the served version in two members that `delivery_hash` does not cover. The registry asserts both, and no consumer check reads them.

- `attestations` lists one object for each attestation the registry linked to the served version, verified links first, and is absent when the version has none. Each object carries `digest`, the attestation digest, `predicate_type`, and `verdict`, which is `verified` when a requirement of the layer's trust policy accepted the bundle when the registry linked or last re-evaluated it and `unverified` otherwise. `attestation_outcome` is authoritative for the version, so a link can read `verified` beside an outcome `failed`. A `verified` object also carries `signer`, with the Sigstore `instance` under which the bundle verified and the certificate's `issuer` and `identity`, and `attested_at`, the attested time. The `signer` of a bundle signed with a [key](../signing-and-attestation/registry/trust-policy#key-based-signers) holds an empty `instance` and `issuer` and the key's identifier, `sha256:<hex>`, as `identity`, and its `attested_at` is the signed time of its statement, absent when the statement lists none. Fetch a bundle with [`GET /v1/attestations/{digest}`](#get-an-attestation).
- `attestation_outcome` states whether the served version met the layer's trust policy as a whole when the registry last evaluated it: `outcome` is `verified` or `failed`, `failure` carries `code`, `scope` (`layer` or `artifact`), `constraint` where the code has one, and `requirement` for the scope `artifact`, and `evaluated_at` is the time of that evaluation. The member is absent for a version the registry has not evaluated, which is every version of a layer whose trust mode is `none` and every version stored before the registry kept outcomes. While the layer's trust policy is invalid, for example because it names an instance the registry no longer configures, a `verified` version is served as `failed` with `ingest.attestation_policy_invalid` and the scope `layer`. The [layer documentation](../signing-and-attestation/registry/ingest#served-attestations) states when the registry writes and changes both members.

The entity tag covers both members, so a revalidation after a link changed or the served outcome changed, including the `failed` outcome of an invalid policy, is answered with the full response rather than `304`.

**Deprecation members.** The response carries the artifact's lifecycle signal in three members that `delivery_hash` does not cover:

| Member | Meaning |
|:--|:--|
| `deprecated` | `true` when the served version is deprecated. Absent otherwise. |
| `replaced_by` | The upgrade target: the served version's `replaced_by`, or, when a `latest` load serves an older version because the newest is deprecated and the served version names none, the newest version's. Absent when none applies. |
| `deprecation_warning` | A human-readable warning. Absent when none applies. |

A load of a deprecated version warns, for example `artifact is deprecated; replaced_by finance/ap/pay-invoice`. A `latest` load also warns when the newest version of the serving layer is deprecated and the load serves an older one, for example `version 2.0.0 of finance/ap/pay-vendor is deprecated; replaced_by finance/ap/pay-invoice; this load serves version 1.4.0`. A load pinned to a version, a range, or a content hash warns only when the version it serves is deprecated. Each `ok` item of [`load_artifacts`](#load_artifacts-bulk) carries the same members.

The response carries no `raw_frontmatter` or `signature` field. A registry configured with a signer verifies the signature it stored at ingest before it serves a row, and no registry serves that stored signature.

**Resource delivery.**

| Resource | Where it arrives |
|:--|:--|
| At or below the inline cutoff (256 KB) | `resources`, a map of package-relative path to inline bytes. |
| Above the inline cutoff | `large_resources`, a map of path to a presigned URL into object storage. The consumer fetches the URL directly, and the registry does not proxy the bytes. |
| Held inline on the manifest record, at any size | `resources`. This includes every resource of a row ingested while no object store was configured. |
| A canonical manifest above the cutoff | `manifest_body_url`, with the inline `manifest_body` cleared. |

When any inline resource is binary, the whole `resources` map is base64-encoded and `resources_base64` is `true`. The [`load_artifacts` batch endpoint](#load_artifacts-bulk) returns each artifact's resources as an array of objects rather than these maps.

**Errors.**

| Code | When |
|:--|:--|
| `400 registry.invalid_argument` | `id` is missing, or it holds `@`. |
| `403 auth.forbidden` | `as_admin` was requested by a caller without the admin role. |
| `404 registry.not_found` | The artifact does not exist, or the caller cannot see it. For a load that names a `layer`, also when the layer does not exist, the caller cannot see it, it was unregistered, or it holds no version of the artifact that meets `version`. |
| `405 registry.method_not_allowed` | The method is other than `GET` or `HEAD`. |
| `429 quota.materialize_rate_exceeded` | The tenant's materialization rate is exhausted. |
| `500 materialize.signature_invalid`, `500 materialize.signature_missing`, `500 materialize.content_hash_mismatch` | The registry's stored-row admission check refused the row. See [Stored-row admission refusals](error-codes#stored-row-admission-refusals). |

**Notes.**

- `podium-mcp` recomputes `delivery_hash` from the bytes it received on every load. It fails the load with `materialize.content_hash_mismatch` when the values differ, before it applies its signature policy to `delivery_signature`. Server-source `podium sync` and the language SDKs run the same check. [Verifying a response](#verifying-a-response) states the procedure every consumer follows.
- The delivery record attests that the registry composed and served the bytes.
- The delivery record carries no nonce, so a record captured from an earlier response verifies when it is replayed. See [Replay detection](#replay-detection).

#### Replay detection

| Consumer or case | Behavior on a replayed record |
|:--|:--|
| `podium-mcp`, `latest` load | Refuses a record whose artifact revision is below one it already accepted for that registry and artifact, and fails the load with `materialize.stale_resolution`. |
| `podium-mcp`, pinned request | A replayed record is not detected. |
| Server-source `podium sync` and the language SDKs | They verify `artifact_revision` as part of the delivery hash and compare it with no earlier value, so a replayed `latest` record they receive is not detected. |
| A registry that stores no ingest time | It serves `1970-01-01T00:00:00.000000Z` for every version, and replays against it are not detected. |

#### Verifying a response

A client that reads the HTTP API directly verifies a `load_artifact` response body, and each `ok` item of a `load_artifacts` response body, by the steps below. `podium-mcp`, server-source `podium sync`, and both language SDKs follow the same steps. A refusal in steps 1 to 6 is `materialize.content_hash_mismatch`, apart from a record of a later version, which is `materialize.record_version_unsupported`.

1. **JSON rule.** The body is valid UTF-8 JSON with no byte order mark, nests arrays and objects no deeper than 64 levels, and has an object at the top level, or an array of objects for a batch body. The top-level array or object is level 1. `NaN` and `Infinity` are not JSON and fail the rule. A `\u` escape of a UTF-16 surrogate is valid only as a high surrogate escape followed directly by a low surrogate escape. The depth and surrogate conditions apply to the whole text, including a member that a later member of the same name replaces. Of two members with one name, the later is used. A batch body that fails this rule refuses the whole call.
2. **Members.** Read `delivery_record` before the other members this step names. Verify the body as a version 4 record when it holds the number 4, as a version 3 record when it holds the number 3, and as a version 2 record when it is absent. Refuse a body whose `delivery_record` holds an integer from 5 to 2147483647 with `materialize.record_version_unsupported`, with `served` holding that integer and `implemented` holding 4, and refuse a body whose `delivery_record` holds any other value. A version 4 record follows every rule this procedure states for a version 3 record. Then read the record members by exact name:
   - For a version 3 or version 4 record, `layer` and `content_digest` as strings.
   - `id`, `version`, `type`, `content_hash`, `sensitivity`, `artifact_revision`, `frontmatter`, `manifest_body`, `skill_raw`, `delivery_hash`, and `delivery_signature` as strings.
   - `resources` as an object of strings, with the boolean `resources_base64`.
   - `large_resources` as an object of link objects, and `manifest_body_url` as a link object. A link object carries the strings `presigned_url` and `content_hash`, and in a version 3 record also the string `content_digest`.
   - A batch item's `resources` as an array of reference objects with the strings `path`, `content_hash`, `presigned_url`, and `inline`, and the boolean `inline_base64`. A reference of a version 3 item also carries the string `content_digest`.

   Ignore every other member, including a member whose name differs only in letter case, `layer` and `content_digest` in a version 2 body and in its link objects and references, `overrides`, and a link's `size` and `content_type`. Treat `null` as absent, an absent string as empty, and an absent boolean as false. Refuse the body when a member has another JSON type, when a link's `presigned_url` is absent or empty, or when a batch reference has no `path`. A batch reference with a non-empty `presigned_url` is a link reference. Every other reference is an inline reference whose body is its `inline` value.
3. **Base64.** Accept a base64 value only in canonical form: decoding it with the standard RFC 4648 alphabet and re-encoding the bytes with `=` padding reproduces the value exactly. A line break, whitespace, a URL-safe character, missing padding, or a non-zero pad bit is refused. Every `resources` value is base64 when `resources_base64` is true. An inline reference's `inline` value is base64 when its `inline_base64` is true.
4. **Paths.** Compare resource paths as the bytes of their UTF-8 encoding, without normalization. Refuse a `load_artifact` body whose `resources` and `large_resources` name the same path. Refuse a batch item whose `resources` array names a path more than once.
5. **Record.** Build the record from the members of step 2.
   - The content hash of a `large_resources` path is its link's `content_hash`, including an empty one.
   - The content hash of an inline `resources` path is `sha256:` followed by the lowercase hexadecimal SHA-256 digest of its body.
   - A batch item takes each resource's content hash from its reference's `content_hash`.
   - A version 3 record takes each resource's content digest the same way: a `large_resources` path from its link's `content_digest`, including an empty one, an inline `resources` path as `sha384:` followed by the lowercase hexadecimal SHA-384 digest of its body, and a batch item's resource from its reference's `content_digest`.
   - When the body carries `manifest_body_url`, fetch the document and check it by step 6. Place its bytes in `skill_raw` for a skill, and in `frontmatter` for every other type. Batch items carry no `manifest_body_url`.
   - Derive the manifest body from the same bytes. The document opens with `---`, an optional CR, and an LF. The frontmatter closes at the earliest later CR-optional LF followed by `---`. The body is every byte after that closing `---`, with leading CR and LF characters removed. A document that does not open and close this way has an empty body.
6. **Bodies.** Check each body fetched through a link, and the decoded body of each inline batch reference, before returning or writing it. `sha256:` and the lowercase hexadecimal SHA-256 digest of the body must equal the `content_hash` as an exact string. In a version 3 record, `sha384:` and the lowercase hexadecimal SHA-384 digest of the body must also equal the `content_digest` as an exact string, so a body that matches its `content_hash` and not its `content_digest` is refused. A link or reference with an empty `content_hash` or `content_digest` is not checked against that value here. For a large resource or a batch reference, that empty value is the hash the record frames, so step 7 refuses it. A `manifest_body_url` document is framed into the record itself, so step 7 still covers its bytes.
7. **Compare and verify.** Serialize the record in the order and framing the specification fixes, under the tag `podium/delivery-record/2` for a version 2 record, and hash it with SHA-256. A version 3 record is framed under the tag `podium/delivery-record/3`, and a version 4 record under the tag `podium/delivery-record/4`, with the layer framed after the identity, an absent layer framed as a zero-length value, the content digest framed after the content hash, and each resource's content digest framed after its content hash, and it is hashed with SHA-384. Compare `sha256:` or `sha384:` and the lowercase hexadecimal digest with `delivery_hash` as exact strings. An absent or empty `delivery_hash`, or any difference including letter case, is refused with `materialize.content_hash_mismatch`. A version 2 record whose `delivery_hash` is a `sha384:` value, and a version 3 or version 4 record whose `delivery_hash` is a `sha256:` value, are refused with that code before any signature is decoded. Then apply the signature policy to `delivery_signature`. Decode the envelope by the envelope rule below only when the policy verifies a signature. The `never` policy decodes and checks nothing, including a signature the response carries.

##### The `delivery_signature` envelope

`delivery_signature` is a registry-managed envelope. The registry writes it as `{"key_id":"<key_id>","signature":"<base64>"}` with no whitespace.

| Member | Content |
|:--|:--|
| `signature` | The canonical base64 encoding of a 64-byte Ed25519 signature for a version 2 or version 3 record, or of a 4627-byte ML-DSA-87 signature for a version 4 record. |
| `key_id` | The lowercase hexadecimal encoding of the first 8 bytes of the SHA-256 digest of the signing public key. |

Under a policy that verifies a signature, a verifier proceeds as follows:

1. Parse the envelope under the step 1 JSON rule, and require an object at the top level.
2. Read `signature` and `key_id` by exact name, ignore every other member, and treat `null` as absent.
3. Refuse with `materialize.signature_invalid` an envelope that fails the JSON rule, whose top-level value is not an object, that has no `signature`, whose `signature` or `key_id` is present and not a string, or whose `signature` is not the canonical encoding of 64 or 4627 bytes.
4. Verify the signature over the digest that `delivery_hash` encodes, rather than over the text of `delivery_hash`: the 32 bytes of a `sha256:` value or the 48 bytes of a `sha384:` value. The verifier accepts exactly `sha256:` followed by 64 lowercase hexadecimal digits and `sha384:` followed by 96, and refuses any other value, such as an unknown tag, an uppercase digit, or a digit count that does not match the tag, with `materialize.signature_invalid` before it checks a signature.
5. Try the key of the verification key set that `key_id` names first, then every other key in the set of the algorithm the record version names: the Ed25519 keys for a version 2 or version 3 record, and the ML-DSA-87 keys, under the context `podium/delivery/v1`, for a version 4 record. Accept the envelope when any of those keys verifies it. [Verify a delivery signature with OpenSSL](../signing-and-attestation/registry/delivery-keys#verify-a-delivery-signature-with-openssl) gives the commands that check a version 4 signature outside Podium.

A signature that no key verifies is refused with `materialize.signature_invalid`. A missing signature under the `always` policy is refused with `materialize.signature_missing`. The verification key set comes from `PODIUM_SIGNATURE_VERIFY_KEY`, or otherwise from the `public:` and `verify:` lines of the key file at `PODIUM_SIGN_KEY_PATH`.

### `load_artifacts` (bulk)

Loads several artifacts in one request and returns a per-item result for each.

```
POST /v1/artifacts:batchLoad
```

**Authorization.** Any caller. Each item is visibility-filtered as `load_artifact` is.

**Body.**

```json
{
  "ids": [
    "finance/close-reporting/run-variance-analysis",
    "finance/close-reporting/policy-doc"
  ],
  "session_id": "...",
  "version_pins": { "finance/close-reporting/policy-doc": "1.0.0" },
  "layer_pins": { "finance/close-reporting/run-variance-analysis": "team-finance" },
  "delivery_record": 3
}
```

| Field | Description |
|:--|:--|
| `ids` | The artifact IDs to load. Hard cap: 50 IDs per batch. A batch that lists an ID longer than 1024 characters is refused as a whole with `400 registry.invalid_argument` and `details.constraint: "id_length"`, because ingest admits no such ID. The message gives the limit and holds no part of the ID. |
| `session_id` | The session identifier, at most 256 bytes. A longer one is refused with `400 registry.invalid_argument`. |
| `version_pins` | A map of artifact ID to the version to load. Each key is an ID that `ids` lists. |
| `layer_pins` | A map of artifact ID to the ID of the layer whose copy to load, as the `layer` parameter of [`load_artifact`](#layer-qualified-loads) names it. An ID the map does not name, or maps to an empty string, loads the copy of the caller's serving layer. Each key is an ID that `ids` lists. An ID appears once in `ids`, so one batch loads one copy of an ID. |
| `delivery_record` | The highest [delivery record](#delivery-record-version) version the client implements. At a registry whose signing key is Ed25519, a number whose value is an integer from 3 to 2147483647 selects version 3 for every item, and every other value, and an absent member, selects version 2 without refusing the request. A registry whose signing key is ML-DSA-87 serves version 4 for every item whatever the member holds. |

**Response.** An array of per-item envelopes. Each item has its own `status` (`ok` or `error`) and either the manifest payload or an error envelope.

```json
[
  {
    "id": "finance/close-reporting/run-variance-analysis",
    "status": "ok",
    "version": "1.2.0",
    "layer": "team-finance",
    "overrides": ["org-defaults"],
    "delivery_record": 3,
    "content_hash": "sha256:...",
    "content_digest": "sha384:...",
    "manifest_body": "...",
    "sensitivity": "low",
    "resources": [...],
    "delivery_hash": "sha384:...",
    "delivery_signature": "...",
    "artifact_revision": "2025-01-01T00:00:00.000000Z"
  },
  {
    "id": "finance/restricted/payroll-runner",
    "status": "error",
    "error": { "code": "visibility.denied", "message": "..." }
  }
]
```

Each entry of an item's `resources` array carries `path` and `content_hash`, and, in an item that carries a version 3 record, `content_digest`, the SHA-384 digest of the resource's body written `sha384:<hex>`. It also carries either `presigned_url` or, for a resource the registry holds inline, `inline`, with `inline_base64: true` when the bytes are not valid UTF-8. On a deployment with an object store, a resource at or below the inline cutoff arrives in `inline`. Only a resource the registry read from object storage carries a `presigned_url`.

Each `ok` item carries `delivery_hash`, `delivery_signature`, and `artifact_revision`, composed and signed by the same code as the `load_artifact` response, so both endpoints serve one delivery hash per artifact. Each `ok` item also carries `sensitivity`, absent when the artifact declares none, so a client rebuilds the item's delivery record from the item alone. Each `ok` item carries the `attestations` and `attestation_outcome` members of the `load_artifact` response, and no `package_digest`. Each `ok` item carries `layer`, the serving layer, whichever record version it carries, absent for a row that a release before layers were recorded stored, `overrides` as the `load_artifact` response carries it, absent for an item whose ID has a `layer_pins` entry, and `"delivery_record": 3` and `content_digest` when it carries a version 3 record.

**Errors.** The batch status stays `200` when individual items fail. Item-level codes:

| Item code | When |
|:--|:--|
| `visibility.denied` | The caller cannot see the artifact. The response does not reveal whether the artifact exists in some hidden layer. An item whose `layer_pins` entry names a layer that does not exist, that the caller cannot see, or that was unregistered gets the same item. |
| `quota.materialize_rate_exceeded` | The materialization rate refused the item. The item carries `retryable: true`. |
| `materialize.signature_invalid`, `materialize.signature_missing`, `materialize.content_hash_mismatch` | The registry's [stored-row admission check](error-codes#stored-row-admission-refusals) refused the row. The item carries `retryable: false`. |
| `registry.unavailable` | A dependency of the registry, such as the metadata store, failed while loading the item. The item carries `retryable: true`. |
| `registry.unknown` | The item failed for a reason that maps to no more specific code. |

An item that failed inside the registry, with `registry.unavailable`, `registry.unknown`, or an admission code, carries a fixed message and the `trace_id` of the batch request, under which the registry log records the cause.

A request rejected as a whole, such as one with more than 50 IDs, with an empty `ids`, or with a `layer_pins` or `version_pins` key that `ids` does not list, returns `400 registry.invalid_argument`. The message of a stray pin key names the member and the key, so a mistyped ID fails rather than loading another copy or version than the one the caller meant.

**Notes.**

- **Rate accounting.** Each item counts as one load against the materialization rate of the caller's tenant, the budget `load_artifact` also draws on. Items are charged in request order whatever their outcome, so an item that comes back with `visibility.denied` is charged. When the rate refuses an item, that item and every later item come back as `status: "error"` with `quota.materialize_rate_exceeded`. They are not loaded or charged, and the items before them are served as usual. A request rejected as a whole is not charged.
- **Session consistency.** With `session_id`, the first `latest` item of an ID that has no `layer_pins` entry records the resolved version for the rest of the batch and the session. An item whose ID has a `layer_pins` entry neither reuses nor records it.
- **SDK verification.** Both language SDKs verify each `ok` item by the [verification procedure](#verifying-a-response). They return an item that fails it with `status: "error"` and the failure's code, while the other items load.
- **MCP.** The MCP server does not call this endpoint and performs no startup cache warm-up. The endpoint is not exposed as an MCP meta-tool, because bulk loading is a programmatic-runtime concern.

---

### Get an attestation

Returns an author attestation bundle that the registry stores.

```
GET /v1/attestations/{digest}
```

`{digest}` is the attestation digest that the `attestations` member of a `load_artifact` response names, in the form `sha256:` followed by 64 lowercase hexadecimal digits.

**Authorization.** A caller who can see a version that links the bundle: a served version of the caller's tenant whose layer is visible to the caller under the caller's read scope. A link names the layer, the ID, and the version of the stored version it references, and the registry matches it to the caller's visible versions by all three, so a visible version with the same ID and version in another layer does not admit the link of a hidden layer's version. The visible versions include those of a copy that another layer overrides in a load without a `layer` parameter, because the caller can load that copy by naming its layer. A bundle's statement can list every artifact of a layer, so a caller whose token carries a narrowed read scope is served the bundle only when that scope admits the ID of every artifact subject the statement lists. The registry also withholds a bundle whose statement lists an artifact subject that matches, by ID and package digest, a served version in a layer the caller cannot see, unless a version the caller sees carries the same ID and package digest. A subject that matches no served version, such as an artifact removed after the bundle was signed, withholds nothing. A subject whose `sha256` digest is empty, absent, or not 64 lowercase hexadecimal digits matches no version, including a version stored without a package digest. A subject whose name holds a control character, a white space character, or a backslash, or is not valid UTF-8, matches no version either, as no attestation check accepts such a name. A withheld bundle is answered as a digest the registry does not store.

**Response.** `200` with the bundle bytes in canonical base64 (standard alphabet with padding):

```json
{"bundle": "eyJtZWRpYVR5cGUiOiJhcHBsaWNhdGlvbi92bmQuZGV2LnNpZ3N0b3JlLmJ1bmRsZS52MC4zK2pzb24iLC4uLn0="}
```

The response carries `Cache-Control: private, no-cache` and the `ETag` `"<digest>"`. A request whose `If-None-Match` matches the tag is answered with `304` only for a caller the authorization above admits, so a caller whose request would be answered `404` never receives `304`. Apply your own size limit to the response.

**Errors.** `404 registry.not_found` for a caller who sees no linked version, for a digest the registry does not store, and for a `{digest}` that is not in the form above, so a caller who sees no linked version cannot tell whether the bundle exists.

### Attestation coverage

Counts the artifacts the caller can see by the attestation outcome the registry serves for their latest version, for the catalog, for each layer, and for each type.

```
GET /v1/attestation_coverage
```

**Authorization.** Any caller that can search the registry. The request passes through the identity verification, tenant routing, and browser-session handling of `search_artifacts`. The report counts only the artifacts the caller can see, and when the caller's token carries read scopes, only the artifacts the scopes allow. A layer the caller cannot see is absent, so the report reveals nothing about it.

**Parameters.** None.

**Response.**

```json
{
  "totals": {
    "artifacts": 70, "verified": 50, "failed": 3, "not_evaluated": 17,
    "by_type": {
      "hook": {"artifacts": 4, "verified": 3, "failed": 1, "not_evaluated": 0},
      "skill": {"artifacts": 66, "verified": 47, "failed": 2, "not_evaluated": 17}
    }
  },
  "layers": [
    {
      "layer": "team-ops",
      "artifacts": 12, "verified": 9, "failed": 3, "not_evaluated": 0,
      "by_type": {
        "hook": {"artifacts": 4, "verified": 3, "failed": 1, "not_evaluated": 0},
        "skill": {"artifacts": 8, "verified": 6, "failed": 2, "not_evaluated": 0}
      },
      "failed_artifacts": [
        {
          "id": "ops/hooks/rotate-keys",
          "type": "hook",
          "version": "1.0.0",
          "failure": {"code": "ingest.attestation_missing", "scope": "artifact", "requirement": 0}
        },
        {
          "id": "ops/skills/drain-node",
          "type": "skill",
          "version": "2.1.0",
          "failure": {"code": "ingest.attestation_missing", "scope": "artifact", "requirement": 0}
        },
        {
          "id": "ops/skills/restart-pool",
          "type": "skill",
          "version": "1.4.2",
          "failure": {"code": "ingest.attestation_mismatch", "scope": "artifact", "constraint": "digest", "requirement": 0}
        }
      ]
    }
  ]
}
```

- Each artifact ID counts once, as the copy of the caller's serving layer at that copy's latest version, under the outcome a load of that version serves. A copy that another layer overrides counts nowhere. `verified`, `failed`, and `not_evaluated` sum to `artifacts`. A `verified` version of a layer whose trust policy is invalid counts as `failed`.
- An artifact served from the rows an earlier release stored with no layer counts in `totals` and in no `layers` entry, so the `layers` entries can sum to fewer artifacts than `totals`. Only a registry that does not enforce visibility serves such rows here.
- The report counts deprecated artifacts and artifacts whose `search_visibility` is `direct-only`, which `search_artifacts` leaves out by default, so its totals can exceed the `total_matched` of a search over the same artifacts, the `attestation_outcome` filter included.
- `by_type` holds one entry for each type a counted artifact has.
- `layers` holds one entry for each layer the caller can see, in the precedence order the [usage report](#usage-report) lists, including a layer with no artifacts. An entry counts the artifacts whose serving layer it is. `failed_artifacts` lists the layer's artifacts whose outcome is `failed`, in order of ID, with the failure in the format of the `load_artifact` member.
- The report carries no trust mode. Read a layer's mode from [the layer object](#the-layer-object).

**Errors.**

| Code | When |
|:--|:--|
| `405 registry.invalid_argument` | The method is not `GET`. |

## Catalog and sync

### `catalog`

Returns the caller's visible artifact catalog under a scope prefix, as a flat ID list plus a lean per-artifact descriptor.

```
GET /v1/catalog?scope={path}
```

**Authorization.** Any caller. The catalog is visibility-filtered server-side.

**Parameters.**

| Parameter | Description |
|:--|:--|
| `scope` | The domain path prefix. An artifact is listed when its ID is `scope` or begins with `scope` followed by `/`, so a `scope` that names one artifact lists that artifact, and a consumer resolves an include of one exact ID through it. An empty or absent `scope` lists the whole view. |

**Response.** `ids` holds the ID of each listed artifact in ascending byte order, and `artifacts` holds one descriptor for each, in the same order. Each descriptor carries `id`, `type`, a short `summary`, and `layer`, the caller's serving layer of the artifact. `layer` is absent for an artifact an earlier release stored with no layer. Each ID is listed once, as the copy the caller is served at its latest version, so a copy in an overridden layer is not listed. No manifest body is included.

```json
{
  "ids": ["finance/ap/pay-invoice", "..."],
  "artifacts": [
    { "id": "finance/ap/pay-invoice", "type": "skill", "summary": "...", "layer": "team-finance" }
  ]
}
```

**Errors.** A method other than `GET` returns `405 registry.invalid_argument`.

**Notes.**

- The client-side `load_domain` merge resolves a workspace-local `DOMAIN.md`'s globs over this set. A registry artifact that the merge brings into the notable list carries the `layer` of its descriptor.
- The read loads no artifact. It changes no usage count, records no audit event, and is charged to no quota.

### Domain listing

Lists every artifact of a domain that the caller can see, as the domain's direct set or its subtree set, filtered, ordered, and paged with a cursor. `load_domain` lists a capped selection of a domain's artifacts, and `search_artifacts` returns at most 50 results, so a client that shows a whole domain to a person, such as the web UI, reads this listing.

```
GET /v1/domain_artifacts?path={path}&include_subdomains={bool}&query={text}&sort={key}&order={dir}&limit={n}&cursor={cursor}
```

**Authorization.** Any caller that can search the registry. The request passes through the identity verification, tenant routing, and browser-session handling of `search_artifacts`. A read-only registry serves it. The listing loads no artifact: it counts nothing in the usage report, records no audit event, takes nothing from the search quota, and reads or records no session pin. The `mcp` client filter of `load_domain` does not apply.

**Parameters.**

| Parameter | Description |
|:--|:--|
| `path` | The domain path. An absent or empty value names the registry root. |
| `include_subdomains` | `true` lists the subtree set, and `false`, the default, lists the direct set. |
| `query` | At most 200 characters. Keeps the artifacts whose ID or `name` contains the text, or one of whose tags contains it, compared without regard to case. |
| `sort` | `id` (default), `domain`, `type`, `version`, `loads`, or `description`. |
| `order` | `asc` (default) or `desc`. |
| `limit` | The most artifacts one response holds, from 1 to 200. Default 50. |
| `cursor` | The `next_cursor` of an earlier response. |

The direct set of a domain holds its canonical children and the artifacts its merged `DOMAIN.md` `include:` brings in, less what its `exclude:` removes, together with the artifacts that folding collapses into it from a sparse subdomain. A folded subdomain contributes the artifacts of its own subtree set whose home lies under it, less what the parent's `exclude:` removes, so folding brings in no artifact under an unlisted folder that no listed domain of that subtree imports, and none that the subdomain's own `exclude:` removes. The subtree set of a domain is the union of the direct sets, taken without folding, of the domain and of every listed domain below it. An artifact under an unlisted folder is in a subtree set only where a listed domain of that subtree imports it. The direct set is contained in the subtree set, so the two are equal exactly when their counts are.

Each set holds each artifact ID once, as the copy of the caller's serving layer at that copy's latest version. A copy in an overridden layer and a copy in a layer the caller cannot see are listed nowhere, and when the caller's token carries read scopes, only the IDs the scopes allow are listed.

**Response.**

```json
{
  "path": "finance/ap",
  "include_subdomains": true,
  "direct_count": 3,
  "subtree_count": 22,
  "matched": 22,
  "artifacts": [
    {
      "id": "finance/ap/pay-invoice",
      "name": "pay-invoice",
      "type": "skill",
      "version": "1.2.0",
      "layer": "team-finance",
      "description": "Pay an approved vendor invoice from the AP queue.",
      "tags": ["invoice"],
      "domain": "finance/ap",
      "featured": true
    }
  ],
  "next_cursor": "eyJwIjoiZmluYW5jZS9hcCIsInMiOnRydWUsIm8iOiJpZCIsImlkIjoiZmluYW5jZS9hcC9wYXktaW52b2ljZSJ9"
}
```

- `direct_count` and `subtree_count` count the two sets, whatever `query`, `sort`, and the page hold. `matched` counts the artifacts of the listed set that match `query`, across every page.
- `name` is absent when the version declares none, `tags` is an empty array when it declares none, and `layer` is absent for a row that a release before layers were recorded stored.
- `domain` is the requested path in a listing of the direct set. In a listing of the subtree set it is the domain whose direct set holds the artifact: the domain of its home where that domain's direct set holds it, and otherwise the first such domain in byte-wise order of path, which is the domain that imports it.
- `featured` is `true` when the merged `discovery.featured` list of the element's `domain` names the artifact and the tenant does not set `discovery.allow_per_domain_overrides: false`, and it is absent otherwise.
- `folded_from` appears only in a listing of the direct set, on an artifact that folding collapsed into the domain, and holds the subpath `load_domain` gives it.
- `deprecated` is `true` when a load of the listed version carries `deprecated: true`, and it is absent otherwise.
- `attestation_outcome` is the [attestation outcome](#attestation-outcome-of-a-listed-artifact) of the listed version, absent when the registry has not evaluated it.
- `next_cursor` is `null` on the last page.

The list is ordered by `sort` in the `order` direction, and artifacts that tie on the key are in ascending byte-wise order of `id` in either direction. `version` compares by semver precedence. A version that is neither a `major.minor.patch` version nor a registry-assigned `0.0.0-auto.<N>` version, which only a row that an earlier release stored can carry, compares below every version that is one, with two such versions compared byte for byte. `loads` is the `loads` figure the [usage report](#usage-report) gives the artifact when the request names no window, no `layer`, and no `copy_layer`: the sum of its counts in every layer the caller can see over the report's default window. A cursor records `path`, `include_subdomains`, `query`, `sort`, and `order`. A count or an ingest that changes between two requests can move an artifact across the cursor, so it can appear on two pages or on none.

**Errors.**

| Code | When |
|:--|:--|
| `400 registry.invalid_argument` | `include_subdomains`, `sort`, or `order` holds another value, `limit` is not an integer from 1 to 200, `query` is longer than 200 characters, or `cursor` does not parse or was issued for other values of the parameters it records. The listing checks its parameters before it resolves the path, so a refused request is refused whatever the path names. |
| `404 domain.not_found` | The path resolves to no domain the caller can see. `load_domain` decides the same paths by the same rule, so a path that exists only under an unlisted folder answers as a typo does. |

### `sync/manifest`

Returns the caller's full effective view as a flat artifact list under the `artifacts` key.

```
GET /v1/sync/manifest
```

**Authorization.** Any caller. The list is visibility-filtered server-side.

**Notes.**

- `podium sync` in server-source mode walks this list to discover which artifacts to load, then materializes each one through `load_artifact`.
- Each entry is one artifact ID: the copy of the caller's serving layer at its latest version, with `id`, `type`, `version`, `layer`, `content_hash`, and `deprecated`, and with `overrides`, the overridden layers as the `load_artifact` response lists them, absent when the entry overrides no layer.
- The list carries no relevance ranking and no `top_k` cap, so a sync of more than 50 artifacts enumerates in one request.

### `dependents`

Returns the cross-artifact dependency edges that point at an artifact.

```
GET /v1/dependents?id={id}
```

**Authorization.** Any caller. Edges are filtered per caller.

**Parameters.**

| Parameter | Required | Description |
|:--|:--|:--|
| `id` | Yes | The artifact ID. |

**Response.** The edges are returned under the `edges` key. Each edge carries `from`, `to`, and `kind`. An edge's `kind` is `delegates_to` or `mcpServers`.

**Errors.**

| Code | When |
|:--|:--|
| `400 registry.invalid_argument` | `id` is missing. |

**Notes.**

- A stored edge of any other kind is never returned and never counts toward the search ranking signal.
- An edge is returned only when the caller can see both of its endpoints: the artifact that declared the relation and the artifact it names. The layer whose version recorded the edge must serve the declaring artifact to the caller, so an edge of a removed artifact, or of an unregistered layer, is not returned for another layer that publishes the same ID.
- A query against an artifact the caller cannot see answers `200 {"edges":[]}`. That is the same response as a query against an artifact that does not exist or that nothing depends on. The endpoint filters rather than refuses, so it returns no `visibility.denied` error.
- The search ranking signal applies the same filter: it counts an edge only when the layer that recorded it serves the depending artifact to the caller. A dependent in a layer the caller cannot see, or in a copy that another of the caller's layers overrides, does not raise the rank of the artifact it names.
- The layer that serves the declaring artifact is the caller's serving layer of its ID, as [Copies in several layers](#copies-in-several-layers) describes. When two layers the caller sees hold the declaring artifact, only the edges that the serving layer's copy recorded count.

### Version list

Lists the versions of one copy of an artifact, newest first, a page at a time. The web UI's version control reads it. It is no meta-tool, SDK call, or CLI command: an agent or a program pins a version it already knows.

```
GET /v1/artifact_versions?id={id}
```

**Authorization.** Any caller that can search the registry. The request passes through the identity verification, tenant routing, and browser-session handling of `search_artifacts`. The read scopes of the caller's token apply as they apply to a load. A read-only registry serves it.

**Parameters.**

| Parameter | Required | Description |
|:--|:--|:--|
| `id` | Yes | The canonical artifact ID. An ID that holds `@` is refused. |
| `layer` | No | The raw ID of the layer whose copy to list. Without it, or with an empty value, the read lists the copy of the caller's serving layer. |
| `query` | No | Up to 200 characters. Restricts the list to the versions whose version string contains it, compared byte for byte. |
| `limit` | No | The most versions one response holds, an integer from 1 to 200. Defaults to 50. |
| `cursor` | No | The `next_cursor` of an earlier response, which continues the list after the last version that response held. An empty value is treated as absent. |

**Response.**

```json
{
  "id": "finance/ap/pay-invoice",
  "layer": "team-finance",
  "latest": "1.2.0",
  "version_count": 4,
  "versions": [
    {"version": "2.0.0", "ingested_at": "2026-11-30T09:12:44.512000Z", "deprecated": true},
    {"version": "1.2.0", "ingested_at": "2026-11-29T16:03:10.004000Z", "attestation_outcome": {"outcome": "verified"}}
  ],
  "next_cursor": "eyJpZCI6ImZpbmFuY2UvYXAvcGF5LWludm9pY2UiLCJ0Ijoi..."
}
```

- The list holds every version of the copy that a load can serve, deprecated versions included. A soft-deleted version and a version of a removed type are absent.
- The versions are in descending order of ingest time, which is the order in which `latest` is chosen, and versions with one ingest time are in descending semver order.
- `layer` names the layer whose copy the response lists. It is absent for a copy that an earlier release stored with no layer.
- `latest` is the version that a load of the copy naming no version serves, whatever `query` and the page hold: the most recently ingested version that is not deprecated, or the most recently ingested version when every version is deprecated.
- `version_count` is the number of versions that match the request across every page.
- `ingested_at` is in the form of `artifact_revision`. `deprecated` is present and `true` when a load of the version carries `deprecated: true`. `attestation_outcome` is the member that a load of the version carries, and it is absent for a version that was not checked. No element carries `attestations`.
- `next_cursor` is `null` after the last page. The cursor records `id`, `layer`, and `query`. A version ingested after an earlier page was read appears on no later page. A request without `layer` lists the serving copy at the time of each request, so after the serving layer changes the next page continues the new serving copy's list.
- The read loads no artifact. It changes no usage count, records no audit event, is charged to no quota, and neither takes a `session_id` nor reuses or records a session pin.

**Errors.**

| Code | When |
|:--|:--|
| `400 registry.invalid_argument` | `id` is absent, empty, or holds `@`; `limit` is not an integer from 1 to 200; `query` is longer than 200 characters; or `cursor` does not parse, carries no position, or was issued for another `id`, `layer`, or `query`. The registry checks the parameters before it reads anything, so the refusal does not depend on what the caller can see. |
| `404 registry.not_found` | The caller sees no copy of the ID, or the read scopes exclude it. For a request that names a `layer`, also when the layer does not exist, the caller cannot see it, it was unregistered, or it holds no version of the ID. Every case gets the same body, so a caller learns nothing about a layer it cannot see. |

A `query` that matches no version of a copy the caller sees is answered with `200`, an empty `versions`, and a `version_count` of `0`.

### Catalog overlap report

Reports description overlap across every layer of the caller's tenant in one request. `podium overlap` calls it.

```
GET /v1/overlap?threshold={n}&artifact={id}&layer={id}
```

**Authorization.** Any caller that can search the registry. The request passes through the identity verification, tenant routing, and browser-session handling of `search_artifacts`, and the report covers only the artifacts the caller can see.

**Parameters.** Every parameter is optional.

| Parameter | Description |
|:--|:--|
| `threshold` | Semantic overlap threshold for this read, a number from 0.5 to 1.0. It replaces `PODIUM_LINT_SEMANTIC_SIMILARITY`. |
| `artifact` | A canonical artifact ID. The response keeps only the diagnostics whose `artifact_id` is that ID, and `counts` counts those diagnostics. |
| `layer` | A layer ID, accepted only together with `artifact`. The report describes that layer's copy of the artifact in place of the copy that serves the caller ([Overlap of one copy](#overlap-of-one-copy)). An empty value counts as absent. |

**Behavior.**

- The report reads the copy that serves each artifact ID to the caller. When several layers hold one ID, each layer's versions of it are a separate copy, and the report covers the copy of the layer that serves the ID to the caller.
- The registry runs `lint.thin_description` and `lint.colliding_descriptions` over the current served version of every such copy, across layers.
- When the registry runs with `PODIUM_LINT_SEMANTIC_OVERLAP=on`, it also reports `lint.semantic_overlap` from its stored overlap records. The registry computes the records per copy, so a copy is computed at its own layer's current version whatever another layer holds, and a copy is never compared with another copy of its own ID. A record is reported when both of its copies serve the caller, both of its versions are the current served versions, its embedding model is the configured model, and its similarity is at or above the read's threshold. When both copies own a reported record naming the other, the pair is reported once, with the similarity of the more recently computed record.
- A record with a copy that does not serve the caller, such as a copy in a layer the caller cannot see or a copy that another of the caller's layers overrides, is not reported and is not counted in an abbreviated peer list, so the report names only artifacts the caller can load. `computed` and `total` count the copies that serve the caller.
- The endpoint reads stored records and descriptions and issues no index query, so a request costs no embedding call.
- The report reads descriptions alone, so it omits `lint.near_duplicate_content`, which `podium lint` reports over a checkout of the layer sources.

**Response.**

```json
{
  "semantic_overlap": {
    "state": "on",
    "threshold": 0.8,
    "model": "text-embedding-3-small",
    "computed": 120,
    "total": 120
  },
  "diagnostics": [
    {
      "artifact_id": "finance/ap/pay-invoice",
      "description": "Pay an approved vendor invoice from the AP queue.",
      "type": "skill",
      "layer": "team-finance",
      "code": "lint.colliding_descriptions",
      "severity": "warning",
      "message": "description overlaps finance/ap/submit-invoice (80%); give each artifact a distinct summary so search and load_domain can tell them apart",
      "peers": [
        {
          "artifact_id": "finance/ap/submit-invoice",
          "description": "Submit a vendor invoice to the AP queue.",
          "type": "skill",
          "layer": "team-finance",
          "similarity": 0.8
        }
      ]
    },
    {
      "artifact_id": "finance/ap/pay-invoice",
      "description": "Pay an approved vendor invoice from the AP queue.",
      "type": "skill",
      "layer": "team-finance",
      "code": "lint.semantic_overlap",
      "severity": "warning",
      "message": "name, description, when_to_use, and tags are semantically similar to finance/payments/settle-bill (91%); make them distinct so search and load_domain can tell the artifacts apart",
      "peers": [
        {
          "artifact_id": "finance/payments/settle-bill",
          "description": "Settle a supplier bill through the payments rail.",
          "type": "skill",
          "layer": "org-payments",
          "similarity": 0.912,
          "computed_at": "2026-11-16T03:00:12Z"
        }
      ]
    }
  ],
  "counts": { "error": 0, "warning": 2, "info": 0 }
}
```

The example answers `GET /v1/overlap?artifact=finance/ap/pay-invoice`.

| Field | Content |
|:--|:--|
| `semantic_overlap.state` | `"on"` or `"off"`. |
| `semantic_overlap.threshold` | The threshold the read applied. `null` when the check is off. |
| `semantic_overlap.model` | The configured embedding model identifier. `null` when the check is off. |
| `semantic_overlap.computed` | The number of artifacts the caller can see whose last successful computation is for their current served version and the configured model. `null` when the check is off. |
| `semantic_overlap.total` | The number of artifacts the caller can see. `null` when the check is off. A `computed` below `total` means some artifacts are not computed yet or their last computation failed, so the report can miss their overlap. |
| `diagnostics` | One entry per diagnostic, ordered by artifact ID, then by code, then by message, as `podium lint` orders them. |
| `diagnostics[].description`, `type`, and `layer` | The artifact's description as the description checks read it, its artifact type, and the ID of the layer that serves its current version. Each peer carries the same fields. |
| `diagnostics[].peers` | Present on `lint.colliding_descriptions` and `lint.semantic_overlap`. It lists every peer the message names or abbreviates, in the message's order, as `{artifact_id, description, type, layer, similarity}` objects with `similarity` a number from 0 to 1. A `lint.semantic_overlap` peer also carries `computed_at`, the time its record was computed. The list is never abbreviated and holds only artifacts the caller can see. |
| `counts` | The diagnostics counted by severity. |

A `lint.colliding_descriptions` similarity is the word-set similarity of the two normalized descriptions. A `lint.semantic_overlap` similarity is the cosine similarity of the two embedding vectors, limited to the range 0 to 1. When the check is off, the response carries no `lint.semantic_overlap` diagnostic.

#### Overlap of one copy

`GET /v1/overlap?artifact=finance/ap/pay-invoice&layer=org-defaults` describes the copy of `finance/ap/pay-invoice` that `org-defaults` holds, whether or not `org-defaults` serves that ID to the caller.

- The registry runs `lint.thin_description` over the copy's current served version and `lint.colliding_descriptions` between the copy and the copies that serve the caller every other ID.
- `lint.semantic_overlap` comes from the stored records whose one side is the copy and whose other side is a copy that serves the caller another ID, under the same version, model, and threshold rules as the whole report.
- Each diagnostic's `layer` is the named layer. Each peer's `layer` is the layer that serves the peer to the caller, so the report still names only artifacts the caller can load.
- `semantic_overlap`, with `computed` and `total`, describes the copies that serve the caller, as it does without `layer`.
- When the named layer serves the ID to the caller, the response equals the response without `layer`.
- A layer that does not exist, that the caller cannot see, that was unregistered, or that holds no copy of the ID, and an ID the caller's read scopes exclude, all get the same answer: no diagnostic, `counts` of zero, and the `semantic_overlap` of the request without `layer`. The response is therefore the same whether a layer the caller cannot see exists or holds the ID.

**Errors.**

| Code | When |
|:--|:--|
| `400 registry.invalid_argument` | `threshold` is not a number from 0.5 to 1.0, or `layer` comes without `artifact`. |
| `500 registry.unavailable` | The registry cannot read its metadata store. |

**Notes.**

- The endpoint is a read endpoint, so a registry in read-only mode serves it.
- [Finding overlapping artifacts](../managing/overlap#check-the-live-catalog) describes how to read the report.

### Usage report

Reports how often artifacts were loaded, synced, and returned by searches, per artifact, per layer, and for the catalog. `podium usage` calls it.

```
GET  /v1/usage?from={date}&to={date}&days={n}&granularity={g}&layer={id}&artifact={id}&copy_layer={id}&type={type}&query={text}&sort={key}&order={dir}&limit={n}&cursor={cursor}
POST /v1/usage
```

**Authorization.** Any caller that can search the registry. The request passes through the identity verification, tenant routing, and browser-session handling of `search_artifacts`. Every total covers only the layers in the caller's effective view, so a caller learns nothing about the use of a layer it cannot see. When the caller's token carries read scopes, every total also covers only the artifacts the scopes allow.

**Parameters.** Every parameter is optional. `POST` takes the same parameters as a JSON body, `{"from", "to", "days", "granularity", "layers": [...], "artifacts": [...], "copy_layer", "types": [...], "query", "sort", "order", "limit", "cursor"}`, for a list of artifacts too long for a query string. A body larger than `PODIUM_REQUEST_MAX_BODY_BYTES` is refused with `413 registry.request_too_large`, as [Request body limit](#request-body-limit) describes.

| Parameter | Description |
|:--|:--|
| `from`, `to` | UTC dates as `YYYY-MM-DD`. The window is the days from `from` to `to`, both included. `to` defaults to today, and `from` defaults to the day that makes the window 30 days long, or to the first retained day when that is later. |
| `days` | The window is the last `days` UTC days, counting today. It cannot be combined with `from` or `to`. |
| `granularity` | `none` (the default), `day`, `week`, or `month`. With a value other than `none`, every total in the response carries a `series`. A window of more than 366 days serves `day` as `week`, and a window of more than 1,096 days serves `day` and `week` as `month`. |
| `layer` | A layer ID. The report covers only the named layers. Repeat it to name several. |
| `artifact` | A canonical artifact ID. The `artifacts` list holds only the named artifacts. Repeat it to name several. |
| `copy_layer` | A layer ID, accepted once, only together with exactly one `artifact`, and never together with `layer`. The report describes that layer's copy of the artifact in place of the copy that serves the caller ([Usage of one copy](#usage-of-one-copy)). An empty value counts as absent. |
| `type` | An artifact type, such as `skill` or `agent`. The `artifacts` list holds only artifacts of the named types. Repeat it to name several. A type no artifact has matches nothing. `totals` and `layers` do not follow it. |
| `query` | Text of at most 200 characters. The `artifacts` list holds only artifacts whose ID contains it, compared without regard to case. `totals` and `layers` do not follow it. |
| `sort` | `loads` (the default), `syncs`, `search_hits`, or `last_loaded`: the key that orders `artifacts`. Under `last_loaded`, an artifact with no load in the window sorts last. Ties keep the default order. |
| `order` | `desc` (the default) or `asc`. |
| `limit` | The most entries one response holds in `artifacts`, from 1 to 200. Defaults to 50. |
| `cursor` | The `next_cursor` of an earlier response. The `artifacts` list continues after the last entry that response held. |

With none of `from`, `to`, and `days`, the window is the last 30 days. The window must lie within the retained days, the last `PODIUM_USAGE_RETENTION_DAYS` UTC days counting today. A request names at most 100 layers, 500 artifacts, and 20 types.

**What is counted.** The registry counts per UTC day, per serving layer, per artifact, per client, and per harness:

- `loads`: resolved `load_artifact` calls, including each item of `artifacts:batchLoad`, a `HEAD`, and a `GET` answered `304`, from a request that does not carry `purpose=sync`. A revalidation followed by a refetch counts two loads.
- `syncs`: the same calls from a request that carries `purpose=sync`, which is how a server-source `podium sync` fetches every artifact on each run.
- `search_hits`: `search_artifacts` calls with a non-empty query that returned the artifact among their first 10 results. A call with a `top_k` below 10 counts each result it returns. A call whose `X-Podium-Client` header carries `purpose=preview` counts nothing.

The client is the `name` member of the `X-Podium-Client` header, and the harness is its `harness` member. A client or harness that the request does not provide counts under `unknown`, and a provided value counts as it is. A tenant records at most `PODIUM_USAGE_MAX_CLIENT_KEYS` distinct clients, and at most as many distinct harnesses, per UTC day, not counting `unknown` and `other`. A further client or harness counts under `other`, and replicas that flush at the same time can together exceed the limit. Each replica adds its counts to the metadata store every `PODIUM_USAGE_FLUSH_INTERVAL`, so the report trails live traffic by up to that interval.

**Response.**

```json
{
  "days": 7,
  "from": "2026-11-12",
  "to": "2026-11-18",
  "granularity": "week",
  "totals": {
    "loads": 42,
    "syncs": 120,
    "search_hits": 65,
    "by_client": {
      "mcp": {"loads": 40, "syncs": 0, "search_hits": 50},
      "cli": {"loads": 0, "syncs": 120, "search_hits": 0},
      "sdk": {"loads": 2, "syncs": 0, "search_hits": 15}
    },
    "by_harness": {
      "claude-code": {"loads": 30, "syncs": 80, "search_hits": 50},
      "cursor": {"loads": 10, "syncs": 40, "search_hits": 0},
      "unknown": {"loads": 2, "syncs": 0, "search_hits": 15}
    },
    "series": [
      {"start": "2026-11-12", "end": "2026-11-15", "loads": 18, "syncs": 60, "search_hits": 30},
      {"start": "2026-11-16", "end": "2026-11-18", "loads": 24, "syncs": 60, "search_hits": 35}
    ]
  },
  "layers": [
    {
      "layer": "team-finance",
      "loads": 42,
      "syncs": 120,
      "search_hits": 65,
      "by_client": {
        "mcp": {"loads": 40, "syncs": 0, "search_hits": 50},
        "cli": {"loads": 0, "syncs": 120, "search_hits": 0},
        "sdk": {"loads": 2, "syncs": 0, "search_hits": 15}
      },
      "by_harness": {
        "claude-code": {"loads": 30, "syncs": 80, "search_hits": 50},
        "cursor": {"loads": 10, "syncs": 40, "search_hits": 0},
        "unknown": {"loads": 2, "syncs": 0, "search_hits": 15}
      },
      "series": [
        {"start": "2026-11-12", "end": "2026-11-15", "loads": 18, "syncs": 60, "search_hits": 30},
        {"start": "2026-11-16", "end": "2026-11-18", "loads": 24, "syncs": 60, "search_hits": 35}
      ]
    }
  ],
  "artifacts": [
    {
      "artifact_id": "finance/ap/pay-invoice",
      "type": "skill",
      "layer": "team-finance",
      "loads": 30,
      "syncs": 60,
      "search_hits": 40,
      "by_client": {
        "mcp": {"loads": 30, "syncs": 0, "search_hits": 40},
        "cli": {"loads": 0, "syncs": 60, "search_hits": 0}
      },
      "by_harness": {"claude-code": {"loads": 30, "syncs": 60, "search_hits": 40}},
      "series": [
        {"start": "2026-11-12", "end": "2026-11-15", "loads": 12, "syncs": 30, "search_hits": 15},
        {"start": "2026-11-16", "end": "2026-11-18", "loads": 18, "syncs": 30, "search_hits": 25}
      ],
      "last_loaded": "2026-11-18",
      "last_synced": "2026-11-18"
    }
  ],
  "artifact_count": 1,
  "next_cursor": null
}
```

The example uses `granularity=week` and abbreviates the breakdowns and the layer and artifact series.

| Field | Description |
|:--|:--|
| `days`, `from`, `to` | The number of days in the window and its first and last UTC days. |
| `granularity` | The granularity the series use: the requested one, or the coarser one a long window serves in its place. |
| `totals` | `loads`, `syncs`, and `search_hits` summed over every row of the window in the covered layers, with `by_client` and `by_harness` breakdowns that map each client name or harness with a non-zero count to its three counts. |
| `layers` | One entry per covered layer, in the precedence order of the caller's effective view, lowest first, including a layer with no counts. On a registry that does not enforce visibility, the user-defined layers come first, because they rank below the admin-defined layers there ([Copies in several layers](#copies-in-several-layers)). A layer's counts include artifacts it no longer serves. |
| `artifacts` | One entry per artifact the caller can see in a covered layer, at its current served version, including an artifact with no counts, ordered by `sort` in `order`, by default `loads`, then `syncs`, then `search_hits`, each descending, then by `artifact_id`. A response holds one page of at most `limit` entries. `last_loaded` and `last_synced` are the latest days in the window with a load or a sync, or `null`. |
| `artifact_count` | The number of entries the `artifacts` list holds across every page. |
| `next_cursor` | An opaque string that reads the next page when entries remain, or `null` on the last page. Pass it as `cursor` with otherwise the same parameters; a cursor passed with another `sort` or `order` is refused. The cursor records the last entry's sort keys and ID, so an artifact whose counts change between requests can appear on two pages or on none. |
| `series` | Present on `totals`, each layer, and each artifact when `granularity` is not `none`. One `{start, end, loads, syncs, search_hits}` entry per day, ISO week (Monday to Sunday), or calendar month of the window, oldest first, including periods with no counts. The first and last periods are cut to the window, and a series sums to the totals beside it. |

A named layer or artifact the caller cannot see is left out of the response, exactly as one that does not exist. `totals` follows `layer` and does not follow `artifact`.

#### Usage of one copy

`GET /v1/usage?artifact=finance/ap/pay-invoice&copy_layer=org-defaults` reports the use of the copy of `finance/ap/pay-invoice` that `org-defaults` holds, whether or not `org-defaults` serves that ID to the caller.

- The report covers `org-defaults` alone, as `layer=org-defaults` does, so `layers` holds that layer and `totals` sums its rows.
- `artifacts` holds one entry when the layer holds the copy. The entry's `layer` is the named layer, its `type` is the type of the copy's current served version, and its counts sum only the rows recorded under that layer for the ID. Without `copy_layer`, an entry's counts sum the ID's rows in every covered layer.
- `type`, `query`, `sort`, `order`, `limit`, and `cursor` apply to that list of at most one entry as they apply to any list.
- A layer that does not exist, that the caller cannot see, or that was unregistered covers no layer: `layers` and `artifacts` are empty and every total is zero. A layer the caller sees that holds no copy of the ID, or an ID the caller's read scopes exclude, leaves `artifacts` empty. The response is therefore the same whether a layer the caller cannot see exists or holds the ID.

**Errors.**

| Code | When |
|:--|:--|
| `400 registry.invalid_argument` | `days` is combined with `from` or `to`, a date does not parse or lies outside the retained days, `from` is later than `to`, `days` is not an integer from 1 to `PODIUM_USAGE_RETENTION_DAYS`, `granularity` is not one of its four values, `query` is longer than 200 characters, `sort` or `order` is not one of its values, `limit` is not an integer from 1 to 200, `cursor` does not parse or was issued under another `sort` or `order`, `copy_layer` repeats, comes without exactly one `artifact`, or comes with `layer`, the request names more than 100 layers, 500 artifacts, or 20 types, or a `POST` body does not decode or carries an unknown member. Another method also returns it, with `405`. |
| `500 registry.unavailable` | The registry cannot read its metadata store. |

**Notes.**

- Both methods are reads, so a registry in read-only mode serves them.
- The `artifact.loaded` and `artifacts.searched` audit records carry everything the counts read, so the audit stream can reproduce them; [Seeing how the catalog is used](../managing/usage) compares the two sources.

### `domain/analyze`

Returns the per-subtree domain analysis report for a path, the same report `podium domain analyze` prints.

```
GET /v1/domain/analyze?path={path}
```

---

## Layer management

The layer endpoints register, list, update, reorder, reingest, unregister, and restore the layers a tenant composes. The rules below govern authorization and tenant selection for every endpoint in this section. The [layer object](#the-layer-object) is the representation each endpoint returns.

### Layer write authorization

These write operations are gated: `POST /v1/layers`, `DELETE /v1/layers`, `/v1/layers/update`, `/v1/layers/restore`, `/v1/layers/reorder`, and `/v1/layers/reingest`.

| Stored layer class | Authorized callers |
|:--|:--|
| User-defined | The layer's stored `owner`, or a caller holding the per-tenant `admin` role. |
| Admin-defined | A tenant admin alone, whatever the layer's stored `owner` field names. On an admin-defined layer, that field is supplied by the requesting caller and names no authorized subject. |

- A caller authorized by neither arm is refused with `403 auth.forbidden`, whether that caller resolves a different subject or resolves none at all, except for a layer the caller cannot see, as the next item states.
- `DELETE /v1/layers`, `/v1/layers/update`, `/v1/layers/restore`, `/v1/layers/reorder`, and `/v1/layers/reingest` answer a layer that [layer read visibility](#layer-read-visibility) withholds from the caller with `404 registry.not_found` and the same message as an ID that names no layer: `no such layer: <id>`, or `no recoverable layer: <id>` on restore. A tenant admin sees every layer, a caller who resolves no verified subject sees none, and any other caller sees the layers visible to it. `403 auth.forbidden` therefore names a layer the caller can list. A reorder checks the IDs it names in request order.
- A registration whose `id` names a stored layer is refused under the arms above whether or not the caller can see that layer, so a registration discloses that an ID is in use. Choose layer IDs that do not describe a layer's content when that matters.
- A refusal names no tenant identifier.
- On `POST /v1/layers`, the gate applies when the request's `id` names a layer that already exists in the tenant. The stored layer's class and stored owner decide the arm, and nothing in the request body does. A layer that is soft-deleted and still inside its recovery window exists for this rule.
- A registration whose `id` names no stored layer is authorized to a caller the admin arm admits, or to a caller who resolves a verified subject. Where that registration resolves to a user-defined layer and a subject resolves, the stored `owner` is that subject.
- A registration whose existence lookup fails is refused with `500 registry.unavailable` and writes nothing.
- On `POST /v1/layers/reorder`, a caller whose credential fails verification under the configured identity provider's rule is refused with `auth.token_expired`, `auth.untrusted_token`, or `auth.untrusted_runtime` before either arm is evaluated. On that operation, `auth.forbidden` therefore names a caller the registry verified and did not authorize. The other layer write operations resolve such a caller with no subject, so they answer a stored layer it names with `404 registry.not_found` and a registration under the arms above.
- A registry started with no identity provider configured authenticates no caller. No caller can hold the admin role or resolve as an owner there, so these endpoints admit the request.
- A registry started in public mode authenticates no caller either. The [operator token](#operator-token-in-public-mode) rule decides its admin arm.

### Concurrent layer writes

`POST /v1/layers`, `/v1/layers/update`, `/v1/layers/reorder`, and a registry start each write a layer from values read earlier, and each write applies only while no other of these writes has landed on the layer since the read. An ingest, the attestation mark reset, the migration copy, `DELETE /v1/layers`, and `/v1/layers/restore` do not count.

- When such a write landed in between, a registration, an update, or a reorder stores nothing, reads the layer again, and applies itself to the fresh values, every refusal included. A registration that read no stored layer applies only while the tenant still holds none under its ID, live or soft-deleted; otherwise it is evaluated as a registration of the stored layer, [layer write authorization](#layer-write-authorization) included.
- An update or a reorder whose layer was unregistered, or registered again, in between is answered with `404 registry.not_found`.
- A reorder writes the orders of an attempt in one store write. Where a layer it names changed in between, it writes no order in that attempt and evaluates its refusals again over every named layer.
- After five attempts in all, counting the attempts of an update's visibility condition, the request is answered with `503 registry.unavailable` and stores nothing. Send it again. Before that answer, an update reads the layer once more and answers with a refusal that applies to that read, such as `trust_requirements_changed` for an `expected_trust_requirements` the stored requirements no longer match.

### Operator token in public mode

A registry started in public mode admits a request on the admin arm only when `PODIUM_OPERATOR_TOKEN` is set on the registry and the request carries the same value in the `X-Podium-Operator-Token` header. The registry compares the values in constant time. The rule decides the admin arm of the layer write authorization, local-source authorization, and admin-only registration fields rules, the admin check of [Erase a user](#erase-a-user-gdpr), and the admission of the [trust floor read](#read-the-trust-floor).

- A request that carries the token is admitted on the admin arm as a tenant admin is.
- No request resolves a verified subject on such a registry, so a layer write or an erasure request without the token is refused with `403 auth.forbidden` with no `details.constraint`. Every such request is refused while the variable is unset.
- The refusal is evaluated after the read-only refusal and the no-data tenant refusal of [Tenant selection](#tenant-selection), and before the request body or any stored layer is read. It takes precedence over every other refusal of those operations, including `local_source`, `admin_only_fields`, `url_credential`, `404`, and a malformed body, and it discloses nothing about the stored layers.
- `GET /v1/layers` is unchanged and returns the whole layer list to every caller.
- `GET /v1/layers/trust_floor` admits only a request that carries the token.
- An inbound webhook delivery carries the per-layer secret and no operator token, so a webhook-triggered reingest of a layer that names a filesystem path is refused.
- The `podium layer` commands and `podium admin erase` send the variable's value when it is set in their environment.

### Local-source authorization

The operations below are authorized to a caller holding the per-tenant `admin` role:

- Registering a layer whose source type is `local`, or whose registration names a filesystem path on the registry host.
- Patching a stored layer's filesystem path.
- Restoring a stored layer that names a filesystem path.
- Reingesting a stored layer that names a filesystem path.
- Changing the trust policy of a stored layer that names a filesystem path, because the update requests an ingest cycle that re-reads the path. An update whose trust policy members restate the stored policy requests no cycle and is not refused for them.

Any other caller is refused with `403 auth.forbidden` carrying `details.constraint: "local_source"`, and the refusal names no filesystem path. A registry started with no identity provider configured authenticates no caller. No caller can hold the admin role there, so these operations are admitted, on the same reading the [layer write authorization](#layer-write-authorization) rule states for its own arms. On a registry started in public mode, the [operator token](#operator-token-in-public-mode) rule decides the admin arm.

Notes:

- The rule applies to a user-defined and to an admin-defined layer alike.
- The rule is evaluated on each of those operations rather than against the stored layer list. A layer stored before this rule was in force is refused at its next such operation rather than at startup.
- An inbound webhook delivery triggers a reingest and is governed by this rule on the same arm. The delivery carries the per-layer secret rather than a caller the registry can place on the admin arm. On a registry that authenticates its callers, and on one started in public mode, a webhook-triggered reingest of a layer that names a filesystem path is therefore refused.
- `DELETE /v1/layers` and `POST /v1/layers/reorder` name no filesystem path and re-read none, so the rule does not reach them.
- A `git` source whose `repo` names a network endpoint is fetched through a network transport and yields tree objects rather than host files, so the rule does not reach it.
- A `git` source is placed on this rule's arm by its `repo` string alone. A `local_path` stored beside a `git` source never places a restore, a reingest, or a webhook-triggered reingest on the arm.
- A `git` source whose `repo` resolves to the Git file transport names a repository path on the registry host and takes the same arm. A `repo` string the registry cannot place as a network endpoint is treated as naming a host path.

### Tenant selection

On a multi-tenant registry, each layer endpoint acts in the tenant the caller's organization selects. The admin check, the layer list, the user-defined layer cap, and the tenant whose change-event subscribers receive the operation's event all use that tenant.

- A request the registry rejects on its other endpoints with `401 auth.tenant_unknown`, because its verified organization names no provisioned tenant, receives the same rejection on every layer endpoint.
- Any other request that resolves to no tenant lists no layers, and every layer write and the trust floor read are refused with `403 auth.forbidden` before the floor or any layer is read. The refusal applies on a registry with no identity provider and in public mode as well.
- A credential that fails verification on `list`, `reorder`, or the trust floor read keeps its own error envelope.
- `POST /v1/admin/erase` follows the same tenant selection, as [Erase a user](#erase-a-user-gdpr) states.

### The layer object

Every endpoint in this section that returns a layer returns the same object, with lower snake_case field names:

| Field | Type | Notes |
|:--|:--|:--|
| `id` | string | The layer identifier, unique within the tenant. |
| `source_type` | string | `git` or `local`. |
| `repo` | string | The Git remote for a `git` source. A credential in the userinfo of the URL is not reported; see the notes below the table. |
| `ref` | string | The tracked ref for a `git` source. |
| `root` | string | An optional subpath within the source. |
| `local_path` | string | The filesystem path on the registry host for a `local` source. |
| `order` | number | Precedence within the tenant; a lower value composes first. |
| `user_defined` | boolean | True for a personal layer, false for an admin-defined one. |
| `owner` | string | The verified subject that owns a user-defined layer. |
| `public` | boolean | Visibility. |
| `organization` | boolean | Visibility. |
| `groups` | array | Visibility. `null` when the layer grants no group. |
| `users` | array | Visibility. `null` when the layer grants no user. |
| `git_provider` | string | The provider whose signature scheme verifies this layer's inbound deliveries. Empty resolves to `github`. |
| `force_push_policy` | string | `tolerant` or `strict`. Present on a layer that sets a policy and absent on one that does not. |
| `trust_mode` | string | Trust mode: `none`, `warn`, `require`, or empty, which takes the stricter of the tenant trust floor's mode and `PODIUM_LAYER_TRUST_DEFAULT`. See [Layer trust policy](../signing-and-attestation/registry/trust-policy). |
| `trust_requirements` | array | The trust requirements, each with `signers`, `predicate_type`, `covers_layer`, and `optional` where set, and with any source binding members the registry derived. `null` when the layer has none. |
| `trust_require_types` | array | The artifact types whose failure drops the artifact under `warn` as under `require`. `null` when the layer lists none. |
| `trust_layer_root` | string | For a `local` layer, the `root` under which its content was signed. |
| `attestation_mark`, `attested_commit`, `attestation_status`, `attestation_details`, `attestation_dropped`, `attestation_checked_at` | mixed | The layer's [attestation record](../signing-and-attestation/registry/ingest), read-only: the attested time of the last accepted layer subject, its signed commit, `ok` or the code of the last cycle's attestation failure, that failure's `details`, the number of artifacts the last cycle's artifact step dropped, and the time of the last record write. Each is absent until a cycle writes it, and a register or update body that carries one changes nothing. |
| `visibility_source`, `visibility_pending` | mixed | Read-only, on a layer that `--layer-path` loads: `declared` or `default`, and the `.layer-config` visibility (an object with `public`, `organization`, `groups`, and `users`) that the last start or cycle read and did not apply in full. Each is absent while it holds no value. See [Visibility of a `--layer-path` layer](../signing-and-attestation/registry/ingest#visibility-of-a---layer-path-layer). |
| `last_ingested_at` | string | RFC 3339 timestamp of the most recent completed ingest. Absent until the layer has ingested once. |
| `last_ingested_ref` | string | The commit SHA of the most recent completed ingest for a `git` source. An update that changes the layer's `ref`, and a start that writes a declared layer a different `ref` or `repo`, empty it until the next completed ingest. |
| `created_at` | string | RFC 3339 timestamp of the layer's registration. |
| `deleted_at` | string | The soft-delete tombstone, or `null` on a live layer. A reader computes the remaining recovery window from it. |
| `repo_credential` | boolean | Whether the stored `repo` carries a credential. Carried only on some `git` layers; see the notes below the table. |
| `invalid_id` | boolean | `true` on a layer that a release before 0.8.0 stored under an ID the [layer ID rule](../deployment/content/layers#layer-ids) refuses, and absent on every other layer. The registry serves nothing from such a layer, and `DELETE /v1/layers` is the one write that takes it. |

Timestamps are RFC 3339 in UTC. The object carries no tenant identifier, because these endpoints serve the one tenant the request's organization selects.

The object carries the layer's inbound webhook HMAC secret under no name. That credential is returned once, in the `webhook_secret` field of the registration response and of an update that requests a rotation.

How `repo` is reported:

| Stored `repo` | Reported value |
|:--|:--|
| Written as a URL with a scheme | The URL with its userinfo removed, for every caller. |
| Not written as a URL with a scheme, such as `git@github.com:acme/x.git` | As stored. |
| Written with a scheme that does not parse as a URL | `[redacted]` |
| An `http` or `https` value that carries `@` after its host | `[redacted]` |

The layer object carries neither part of the repository credential, because `repo_username` and `repo_token` are write-only.

When `repo_credential` is present:

- It is carried on a `git` layer whose stored `repo` is an `http` or `https` URL that a read does not report as `[redacted]`. These are the layers whose update takes `repo_token`, `repo_username`, and `clear_repo_credential`.
- It is omitted on every other layer. That includes a `local` layer whatever its `repo` holds, an `ssh://` or scp-like remote, and a `repo` reported as `[redacted]`.
- It is true while that `repo` carries a credential, including one stored inside `repo` by an earlier release, and false otherwise.
- It is true exactly when `clear_repo_credential` on an update would change the stored `repo`.

#### Unapplied-visibility warning

A registry with no request-time identity verifier, and a registry in public mode, verify no caller and apply no layer visibility. On such a registry, a successful registration, update, or restore whose layer sets no `public` grant carries a `warnings` array of strings beside its other members. Each string names the layer and its declared visibility, with each `groups` and `users` entry in double quotes, and states that every caller sees the layer. On a registry with no identity provider, where every caller passes the admin rule, the string also states that every caller can update or unregister the layer and that the declaration takes effect once an identity provider is configured. On a registry in public mode, it states that the registry runs in public mode and that the declaration takes effect once public mode is turned off and an identity provider is configured. A layer with no visibility filters is reported as private. The member is absent from every other response, so a client that does not read it is unaffected:

```json
{
  "layer": { "id": "alice-personal", "user_defined": true, "owner": "alice@acme.com", "users": ["alice@acme.com"] },
  "warnings": [
    "layer \"alice-personal\" declares visibility users: [\"alice@acme.com\"], but this registry verifies no caller and applies no layer visibility, so every caller sees the layer and can update or unregister it; the declaration takes effect once an identity provider is configured"
  ]
}
```

The example abbreviates the layer object. The warning changes neither the status nor what the request stores.

### Register a layer

Registers a layer in the caller's tenant, or replaces the stored record of an existing layer ID.

```
POST /v1/layers
```

**Authorization.** A registration that names an existing layer ID is a write against that layer under [layer write authorization](#layer-write-authorization). A caller neither arm authorizes is refused with `403 auth.forbidden` rather than overwriting it. A registration can also fall under [local-source authorization](#local-source-authorization) and the [admin-only fields rule](#admin-only-fields).

**Body.**

```json
{
  "id": "team-finance",
  "source_type": "git",
  "repo": "git@github.com:acme/podium-finance.git",
  "ref": "main",
  "root": "artifacts/",
  "git_provider": "github",
  "groups": ["acme-finance"]
}
```

| Field | Required | Description |
|:--|:--|:--|
| `id` | Yes | The layer identifier: 1 to 64 lowercase ASCII letters, digits, `-`, `_`, and `.`, beginning and ending with a letter or a digit, and not `overlay`. See [Layer IDs](../deployment/content/layers#layer-ids). |
| `source_type` | Yes | `git` or `local`. |
| `repo` | No | The Git remote. An `http` or `https` `repo` carries no userinfo. |
| `ref` | No | The tracked ref. |
| `root` | No | A subpath within the source. |
| `local_path` | No | The filesystem path on the registry host. |
| `git_provider` | No | The Git provider whose webhook signature scheme verifies this layer's inbound deliveries. It applies to a `git` source alone. Omitting it resolves the layer to `github`. |
| `force_push_policy` | No | `tolerant` or `strict`. |
| `trust_mode`, `trust_requirements`, `trust_require_types`, `trust_layer_root` | No | The [layer trust policy](../signing-and-attestation/registry/trust-policy). The registry derives the source binding of a signer of the layer's own repository before it stores the policy. |
| `public`, `organization`, `groups`, `users` | No | Visibility. Read on a tenant admin's registration alone. |
| `owner` | No | The layer owner. Read on a tenant admin's registration alone. |
| `repo_username`, `repo_token` | No | The write-only repository credential. See [Repository credential](#repository-credential). |
| `clear_repo_credential` | No | `true` stores no credential. |

**Response.** `201 Created` with the stored layer. For a `git` source, the response also carries the webhook URL and HMAC secret to register on the source repo:

```json
{
  "layer": {
    "id": "team-finance",
    "source_type": "git",
    "repo": "git@github.com:acme/podium-finance.git",
    "ref": "main",
    "root": "artifacts/",
    "local_path": "",
    "order": 10,
    "user_defined": false,
    "owner": "",
    "public": false,
    "organization": false,
    "groups": ["acme-finance"],
    "users": null,
    "git_provider": "github",
    "trust_mode": "",
    "trust_requirements": null,
    "trust_require_types": null,
    "trust_layer_root": "",
    "last_ingested_ref": "",
    "created_at": "2026-09-04T10:15:00Z",
    "deleted_at": null
  },
  "webhook_url": "https://registry.acme.com/v1/ingest/webhook/team-finance",
  "webhook_secret": "..."
}
```

On a multi-tenant registry, `webhook_url` carries the layer's tenant ID before the layer ID:

```json
"webhook_url": "https://registry.acme.com/v1/ingest/webhook/<tenant-id>/team-finance"
```

The registration in the example has not ingested yet, so `last_ingested_at` is absent. It sets no force-push policy, so `force_push_policy` is absent. A `local` registration, and an update that requests no secret rotation, return the layer alone without `webhook_url` and `webhook_secret`. On a registry that verifies no caller, a registration whose layer sets no `public` grant also carries the [unapplied-visibility warning](#unapplied-visibility-warning).

**Errors.**

| Code | When |
|:--|:--|
| `400 registry.invalid_argument` | `id` or `source_type` is missing; `force_push_policy` is not `tolerant` or `strict`; `git_provider` names no registered provider, or any `git_provider` is sent on a `local` source; a [repository credential](#repository-credential) refusal applies; or the trust policy breaks a [policy rule](../signing-and-attestation/registry/trust-policy#policy-rules). |
| `400 registry.invalid_argument` with `details.constraint: "url_credential"` | The `http` or `https` `repo` carries userinfo, or a read would report the `repo` as `[redacted]`. |
| `400 registry.invalid_argument` with `details.constraint: "layer_id"` | `id` breaks the [layer ID rule](../deployment/content/layers#layer-ids). The refusal is evaluated before the stored layer is read, so it applies to an ID that a release before 0.8.0 stored as well. |
| `403 auth.forbidden` | [Layer write authorization](#layer-write-authorization) refuses the write, or, on a registry in public mode, the request does not carry the [operator token](#operator-token-in-public-mode). No `details.constraint`. |
| `403 auth.forbidden` with `details.constraint: "local_source"` | [Local-source authorization](#local-source-authorization) refuses the registration. |
| `403 auth.forbidden` with `details.constraint: "admin_only_fields"` | The [admin-only fields rule](#admin-only-fields) refuses the registration. |
| `429 quota.layer_count_exceeded` | The caller has hit the per-identity user-defined-layer cap. |
| `500 registry.unavailable` | The existence lookup for `id` failed. Nothing is written. |
| `503 registry.unavailable` | Another write changed the layer, or registered the ID, on each of five attempts. Nothing is written; send the request again. See [Concurrent layer writes](#concurrent-layer-writes). |

**Evaluation order.** The registry evaluates the checks in this order. A registration that an earlier check refuses keeps that check's envelope.

1. The repository credential refusals and the `url_credential` refusal. These run before the registry reads the stored layer.
2. Layer write authorization. Its refusal carries a bare `403 auth.forbidden` with no `details.constraint`, including for a caller who resolves no subject.
3. Local-source authorization, with `details.constraint: "local_source"`.
4. The admin-only fields rule, with `details.constraint: "admin_only_fields"`.

On a registry in public mode, the [operator token](#operator-token-in-public-mode) refusal precedes all of these checks.

#### Local-source registrations

A registration falls under [local-source authorization](#local-source-authorization) when any of these holds:

- Its `source_type` is `local`.
- It carries a `local_path` and its `source_type` is not `git`.
- Its `repo` resolves to the Git file transport.

A `git` registration is placed by its `repo` string alone. A `local_path` sent beside a `git` `repo` naming a network endpoint does not place it on the arm. A registration the rule places on the arm, from a caller without the `admin` role, is refused with `403 auth.forbidden` carrying `details.constraint: "local_source"`.

#### Admin-only fields

`owner`, `public`, `organization`, `groups`, and `users` are read on a tenant admin's registration alone. A caller without the `admin` role that asserts any of them is refused with `403 auth.forbidden` carrying `details.constraint: "admin_only_fields"`. The refusal names the asserted fields in its message.

- A field is asserted by its value rather than by its presence. `public` or `organization` carrying false, an empty `groups` or `users`, an empty `owner`, and an `owner` naming the caller's own verified subject assert nothing.
- A registration that asserts none of these fields is resolved to a user-defined layer owned by the caller.
- A registry started with no identity provider configured authenticates no caller and admits every caller on the admin arm, so the rule refuses nothing there. A registry started in public mode refuses a registration without the [operator token](#operator-token-in-public-mode) before this rule is evaluated, and it refuses nothing under this rule from a request that carries the token.
- The `admin_only_fields` refusal is returned only where neither layer write authorization nor local-source authorization refuses.

#### Repository credential

A `git` layer on an `http` or `https` remote takes its credential in the write-only members `repo_username` and `repo_token`, and `repo` carries no userinfo:

```json
{
  "id": "team-private",
  "source_type": "git",
  "repo": "https://git.acme.com/acme/private.git",
  "ref": "main",
  "repo_username": "x-access-token",
  "repo_token": "<token>"
}
```

The registry joins the two into the URL it clones with. No response, log line, audit event, or error message carries either member.

| Member | Meaning |
|:--|:--|
| `repo_token` | The token, or the password where the provider issues one. |
| `repo_username` | The username. An omitted or empty `repo_username` is an empty username, and the registry supplies no default. |
| `clear_repo_credential` | `true` stores no credential. |

The members apply to a `git` source whose `repo` is an `http` or `https` URL that a read would not report as `[redacted]`. Each of these is refused with `400 registry.invalid_argument` and a message naming the member:

- A non-empty `repo_token`, a non-empty `repo_username`, or `clear_repo_credential: true` on any other source or `repo`.
- A `repo_username` containing `:`, `/`, `"`, a space, or a control character.
- A `repo_token` containing a control character.
- A non-empty `repo_username` without `repo_token`.
- `repo_token` together with `clear_repo_credential`.

An empty `repo_username`, an empty `repo_token`, or a false `clear_repo_credential` on any other source or `repo` has no effect and is not refused.

A registration of any source type is refused with `400 registry.invalid_argument` carrying `details.constraint: "url_credential"` when its `http` or `https` `repo` carries userinfo, an empty userinfo included, or when a read would report its `repo` as `[redacted]`. A `repo` whose reported value itself carries `@` after its host therefore cannot be sent back.

These refusals are evaluated before the registry reads the stored layer, so they precede layer write authorization.

#### Re-registering an existing layer

A registration that names an existing layer ID replaces the stored record. It keeps the stored credential when all of these hold:

- Its `source_type` is `git`, and the stored layer is a `git` layer whose `repo` is an `http` or `https` URL that carries a credential or is reported as `[redacted]`.
- Its `repo` equals the value a read reports for that stored `repo`.
- It resolves to the stored layer's class and, for a user-defined layer, to its owner.
- It carries neither `repo_token` nor `clear_repo_credential`.

A registration that names another source type, replaces a layer of another source type, resolves to another class or, on a user-defined layer, to another owner, or names a different remote, stores only the credential it carries.

A kept registration still resets the order, the registration time, and the ingest history, and it returns a new webhook secret.

Notes:

- A `repo` of `[redacted]` names a filesystem path to the registry. A re-registration that sends it back falls under local-source authorization, which refuses it with `403 auth.forbidden` and `details.constraint: "local_source"` from the owner of a user-defined layer who does not hold the tenant `admin` role.
- Layer write authorization refuses any other caller without that role first, with `403 auth.forbidden` and no `details.constraint`.
- A registry started with no identity provider configured authenticates no caller and admits every caller on the admin arm, so neither rule refuses that re-registration there. A registry started in public mode does the same for a request that carries the [operator token](#operator-token-in-public-mode), and it refuses a request without the token first.
- The body has no `force_repo_overwrite` member, and an unknown member is ignored, so a client that still sends it has the credential kept.

### List layers

Returns the layers the caller can read, as an array of the [layer object](#the-layer-object) under the `layers` key.

```
GET /v1/layers
```

**Authorization.** Any caller. The [layer read visibility](#layer-read-visibility) rule decides which layers the response includes.

**Response.**

```json
{
  "layers": [
    {
      "id": "org-defaults",
      "source_type": "git",
      "repo": "git@github.com:acme/podium-org-defaults.git",
      "ref": "main",
      "root": "",
      "local_path": "",
      "order": 10,
      "user_defined": false,
      "owner": "",
      "public": false,
      "organization": true,
      "groups": null,
      "users": null,
      "git_provider": "github",
      "force_push_policy": "strict",
      "last_ingested_at": "2026-09-04T09:00:00Z",
      "last_ingested_ref": "9f1c2b7d4e5a6081c3d2e4f5a6b7c8d9e0f1a2b3",
      "created_at": "2026-08-30T12:00:00Z",
      "deleted_at": null
    }
  ]
}
```

A caller who can read no layer receives `{"layers":[]}`.

**Errors.**

| Code | When |
|:--|:--|
| `auth.token_expired`, `auth.untrusted_token`, `auth.untrusted_runtime` | The caller's credential fails verification. This is the same refusal the registry answers on any other route that verifies the same credential. |
| `401 auth.tenant_unknown` | See [Tenant selection](#tenant-selection). |

#### Layer read visibility

| Caller | Layers returned |
|:--|:--|
| Holds the per-tenant `admin` role | The tenant's whole layer list. |
| Any other authenticated caller | The layers that caller can see under the visibility rules, which include the caller's own user-defined layers through their implicit `users: [<registrant>]` visibility. |
| Resolved as anonymous rather than as a verification failure | An empty list rather than a refusal. |
| Any caller on a registry started with no identity provider configured, or in public mode | The tenant's whole layer list, subject to [tenant selection](#tenant-selection). That registry authenticates no caller. |

- Whether presenting no credential is itself a verification failure is the configured identity provider's rule.
- A layer the rule withholds is absent from the `200` response rather than refused with an error code. The read discloses no identifier, source location, owner subject, or visibility declaration for it.
- A layer whose ID breaks the [layer ID rule](../deployment/content/layers#layer-ids) carries `invalid_id: true` and is returned only to a caller that reads the whole layer list and, for a user-defined layer, to its owner. A caller its visibility admits otherwise does not see it, and the write operations answer that caller with `404 registry.not_found`.
- `/v1/layers/update`, `/v1/layers/reorder`, `/v1/layers/reingest`, and `/v1/layers/restore` refuse such a layer with `400 registry.invalid_argument` and `details.constraint: "layer_id"`, after the `404` and `403` refusals. A reorder refuses on the first such layer it names. `DELETE /v1/layers` takes it by its stored ID, which the `id` query parameter carries in query encoding.

### Reingest

Forces a fresh snapshot of the layer regardless of the trigger model.

```
POST /v1/layers/reingest?id={id}
```

**Authorization.** [Layer write authorization](#layer-write-authorization): a tenant admin for an admin-defined layer, and the owner or a tenant admin for a user-defined layer. A caller authorized by neither arm is rejected with `auth.forbidden` before any Git fetch runs, and a layer the caller cannot see is answered with `404 registry.not_found` as an ID that names no layer. On a layer that names a filesystem path on the registry host, [local-source authorization](#local-source-authorization) additionally requires the `admin` role.

**Body.** Optional. It carries a break-glass override during a freeze window, and the [mark reset](../signing-and-attestation/registry/ingest) of a layer under a trust policy:

```json
{ "break_glass": true, "justification": "...", "approvers": ["...", "..."] }
{ "reset_attestation_mark": true, "to_commit": "<full commit name>" }
```

`reset_attestation_mark` clears the layer's attestation mark and recorded commit in the write that claims the layer for this cycle, and `to_commit` records that commit in place of none. A `to_commit` without `reset_attestation_mark`, on a layer whose source answers no lineage query such as a `local` layer, longer than 128 bytes, or that is not 40 or 64 hexadecimal digits is refused with `400 registry.invalid_argument` before the cycle runs.

**Response.** A `200` response reports the cycle's results:

| Field | Content |
|:--|:--|
| `rejected` | Each artifact the cycle dropped for a reason other than a lint failure or a same-version content conflict. Each entry carries `artifact_id`, `code`, and `reason`, and a `details` object when the rule that rejected it defines one. |
| `conflicts` | Same-version conflicts with a version the reingested layer itself holds. Each entry carries `artifact_id`, `version`, `new_hash`, and `code`, which is `ingest.immutable_violation`. It carries `old_hash`, the hash of the layer's row that holds the version, when the registry can read that row. A version that another layer holds, served, removed, or retired, is no conflict: the cycle stores the layer's own copy of it. An entry carries `removed: true` when the layer removed that version, which the layer serves again only with the same content until the purge, whatever the new content hash is. |
| `lint_failures` | The count of lint failures. Lint failures are reported only as this count. |
| `embedding_failures` | Each artifact or `DOMAIN.md` the cycle stored and could not embed, so search finds it by keyword only until `podium admin reembed` runs. Each entry carries `artifact_id`, `version`, and `reason`. |
| `trace_id` | Present when an entry of `rejected` or `embedding_failures` reports a failure inside the registry. Such an entry carries a fixed `reason` for the kind of failure, such as `the registry could not sign the artifact`, `the registry could not store the artifact's bundled resources`, or `the registry could not embed the artifact`, and the registry log records its underlying error under this value. A `reason` about the layer's own content is returned as it is. |
| `removed` | The identifiers of the artifacts the cycle soft-deleted because the snapshot no longer contains their package. An empty array when none. A removed artifact stays restorable within the recovery window: put its package back and reingest. |
| `superseded` | `true` when a store write of the cycle stopped it before it finished. A later ingest cycle of the layer claimed it, an unregister removed the layer, a registration under the layer's ID, an update that changes the `ref` of a `git` layer, or a start that writes a declared layer a different `ref` or `repo` cleared its claim, or another writer changed the layer's attestation record or trust policy. The writes that store, link, or remove content, write the attestation record, write the visibility of a layer that `--layer-path` bootstraps, or record the reference compare the claim. An attestation record write that advances the mark also compares the mark, the recorded commit, and the trust policy that the cycle read at its claim. The in-cycle re-evaluation write and the link write compare the trust policy, and the visibility write of a layer that `--layer-path` bootstraps compares the mark and the recorded commit that its record write stored. The link write runs even for a cycle with no link or outcome to change. The cycle stopped at that point and recorded no `last_ingested_ref`, and `removed` lists any artifact it removed before then; a later cycle ingests the source. `false` otherwise. [Remove an artifact](../managing/lifecycle#remove-an-artifact) describes the ordering, and [Changing the source of a `git` layer](../deployment/content/layers#changing-the-source-of-a-git-layer) describes the source changes. |
| `advisories` | The cycle's non-blocking advisories, such as the catalog advisories over the ingested layer and, on a collocated vector backend with the semantic check on, `lint.semantic_overlap`. Each entry carries `artifact_id`, `code`, `severity`, and `message`. An advisory does not stop the artifact from being ingested. |

An artifact whose `ARTIFACT.md` or `SKILL.md` frontmatter does not parse is rejected with `details: {"constraint": "manifest_unparseable"}`, and its `reason` names the file and the parse error. So is an artifact whose `ARTIFACT.md` declares `type: skill` and whose directory holds no `SKILL.md`, and its `reason` names the missing `SKILL.md`, and an artifact whose `ARTIFACT.md` frontmatter does not decode as a whole into YAML data, also under a key that no field defines, such as `x: {? [k]: v}`, as [Unparseable manifests](../deployment/content/layers#unparseable-manifests) describes. An `ARTIFACT.md` that declares `extends:` is rejected with `details: {"constraint": "extends_removed"}`. An `ARTIFACT.md` that declares the removed type `command` or `context` is rejected with `details: {"constraint": "type_removed"}`. The refusals run in that order, so an unparseable manifest reports `manifest_unparseable`, and an `ARTIFACT.md` that declares both `extends:` and a removed type reports `extends_removed`. All three refusals run before lint, so such an artifact appears in `rejected` and is never counted in `lint_failures`, whatever lint rule it also fails. The other artifacts of the layer are ingested.

**Errors.**

| Code | When |
|:--|:--|
| `403 auth.forbidden` | Layer write authorization refuses the caller, or, on a registry in public mode, the request does not carry the [operator token](#operator-token-in-public-mode). |
| `403 auth.forbidden` with `details.constraint: "local_source"` | Local-source authorization refuses the caller. |
| `404 registry.not_found` | The layer is not registered, including a layer unregistered while the reingest waited for an earlier ingest of it to finish, or the caller cannot see it. |
| `409 ingest.immutable_violation` | The cycle accepted no artifact, classified none unchanged, and has a same-version conflict. `details.conflicts` carries the entries the `conflicts` field describes. |
| `422 ingest.lint_failed` | The cycle accepted no artifact, classified none unchanged, and has a lint failure and no conflict. |
| `422 ingest.attestation_*` | The layer's [trust policy](../signing-and-attestation/registry/ingest) refused the cycle under `require`, or the policy is invalid. The envelope carries the refusal's `details`, and the cycle stored and removed nothing. The [error codes](error-codes#attestation-codes) list each code. |
| `429 quota.audit_volume_exceeded` | The layer's tenant spent its daily audit-volume cap across every replica. The cycle does not run until the UTC day changes. |
| `503 registry.unavailable` | The registry could not read the tenant's shared audit-volume count, so the cycle did not run. The envelope carries the `trace_id` under which the registry log records the store's error. |

Neither the `409` nor the `422` envelope carries a `rejected` array, so it reports none of the cycle's other drops and no `details`.

### Reorder layers

Re-sequences the named layers.

```
POST /v1/layers/reorder
```

**Authorization.** [Layer write authorization](#layer-write-authorization): a tenant admin for an admin-defined layer, and the owner or a tenant admin for a user-defined layer. The registry checks the named IDs in request order, and answers the first ID that names no layer, or a layer the caller cannot see, with `404 registry.not_found` before it writes anything.

**Body.** `{ "order": ["layer-a", "layer-b", "layer-c"] }`. The `order` array re-sequences the named layers.

**Response.** The same set of layers the list read reports for that caller.

**Errors.**

| Code | When |
|:--|:--|
| `auth.token_expired`, `auth.untrusted_token`, `auth.untrusted_runtime` | The caller's credential fails verification under the configured identity provider's rule. This is checked before either authorization arm is evaluated. |
| `auth.forbidden` | The registry verified the caller, the caller can see the layer, and neither arm authorizes it, or, on a registry in public mode, the request does not carry the [operator token](#operator-token-in-public-mode). |
| `400 registry.invalid_argument` | The request names a layer declared in `registry.yaml` at a position whose order differs from the one the layer stores. The message names that layer. No order is written. |
| `registry.not_found` | A named ID names no layer, or names a layer the caller cannot see. The message is `no such layer: <id>` in both cases. A layer unregistered, or unregistered and registered again under the same ID, after the reorder read it is answered the same way: it is left as it is and named in the message, and the reorder still writes the order of every other layer it names. |
| `503 registry.unavailable` | Another write changed a named layer on each of five attempts. No order is written; send the request again. See [Concurrent layer writes](#concurrent-layer-writes). |

### Update a layer

Patches a stored layer.

```
POST /v1/layers/update?id={id}
PUT  /v1/layers/update?id={id}
```

**Authorization.** [Layer write authorization](#layer-write-authorization). A layer the caller cannot see is answered with `404 registry.not_found` as an ID that names no layer. A patch carrying `local_path` also requires the `admin` role under [local-source authorization](#local-source-authorization).

**Body.** The identifying fields (`id`, `source_type`) are immutable. The patchable fields:

| Field | How it applies |
|:--|:--|
| `public`, `organization`, `groups`, `users` | By presence. See [Visibility members](#visibility-members). |
| `ref`, `root`, `local_path`, `owner`, `git_provider`, `force_push_policy` | By value. A non-zero field replaces the corresponding value, and a zero field leaves it unchanged. A `ref` that changes the stored `ref` of a `git` layer also empties `last_ingested_ref`, as the next section describes. |
| `trust_mode`, `trust_requirements`, `trust_require_types`, `trust_layer_root` | By presence, matched without regard to letter case. A member the body carries replaces the stored value, so `"trust_mode": ""` returns the layer to `PODIUM_LAYER_TRUST_DEFAULT`, `"trust_requirements": []` or `null` removes the requirements, and `"trust_require_types": []` or `null` removes the listed types; `null` for `trust_mode` or `trust_layer_root` is refused. An update that carries one of them checks the resulting policy; one that carries none leaves the stored policy unchecked. A trust member that changes the policy of a layer declared in `registry.yaml` is refused. |
| `repo_token`, `repo_username`, `clear_repo_credential` | See [Repository credential on update](#repository-credential-on-update). |
| `rotate_webhook_secret` | Requests a webhook-secret rotation. The response then carries the new secret in `webhook_secret`. |
| `expected_trust_requirements` | A precondition: the requirements, or `null` for none, that the client expects the layer to store. When the stored requirements differ, at the check or at the write, the update is refused with `400 registry.invalid_argument` and `details.constraint: "trust_requirements_changed"`, and nothing is written. |
| `reset_attestation_mark`, `to_commit` | The [mark reset](../signing-and-attestation/registry/ingest#recover-from-a-refusal). See [Mark reset on update](#mark-reset-on-update). |

**Ref change.** An update that changes the `ref` of a `git` layer empties the layer's `last_ingested_ref` in the write that stores the new `ref`, and keeps `last_ingested_at`. An ingest of the layer that is running when the update lands stops at its next check and answers with `superseded: true`, and the next ingest makes no force-push comparison, so a layer under `force_push_policy: strict` ingests a new ref whose history does not contain the earlier commit. The update leaves the attestation mark and recorded commit as they are. [Changing the source of a `git` layer](../deployment/content/layers#changing-the-source-of-a-git-layer) describes the effects.

**Response.** The layer. An update that requests no secret rotation returns the layer alone, without `webhook_url` and `webhook_secret`. On a registry that verifies no caller, the response carries the [unapplied-visibility warning](#unapplied-visibility-warning) when the layer sets no `public` grant.

**Errors.**

| Code | When |
|:--|:--|
| `400 registry.invalid_argument` | `git_provider` names no registered provider, or any `git_provider` is sent for a layer whose stored source type is not `git`; a repository credential refusal applies; or the patched trust policy breaks a [policy rule](../signing-and-attestation/registry/trust-policy#policy-rules). |
| `400 registry.invalid_argument` with `details.constraint: "immutable_visibility"` | The patch asserts `owner` or a visibility field against a stored user-defined layer. |
| `400 registry.invalid_argument` | `to_commit` is sent without `reset_attestation_mark`, for a layer whose source provider answers no lineage query such as a `local` layer, longer than 128 bytes, or not 40 or 64 hexadecimal digits. |
| `403 auth.forbidden` with `details.constraint: "local_source"` | The body carries `reset_attestation_mark` or `to_commit` for a layer whose source is a filesystem path on the registry host, and the caller does not hold the `admin` role. This refusal follows the syntax checks of the body's members and precedes the immutable visibility rule, the visibility entry rule, the trust policy check, and the `to_commit` refusals. |
| `403 auth.forbidden` | Layer write authorization refuses the caller, or, on a registry in public mode, the request does not carry the [operator token](#operator-token-in-public-mode). |
| `403 auth.forbidden` with `details.constraint: "local_source"` | The patch carries `local_path` and the caller does not hold the `admin` role. |
| `400 registry.invalid_argument` | The patch would change a member of a layer declared in `registry.yaml` that the next start rewrites: `repo` or its credential, `ref`, `root`, `local_path`, `owner`, `git_provider`, `force_push_policy`, or the visibility. The message names the members and says to change them in the declaration. |
| `404 registry.not_found` | The ID names no layer, or the caller cannot see the layer. The message is `no such layer: <id>` in both cases. A layer unregistered after the update read it is answered the same way: the update stores nothing, and the layer stays unregistered. A layer unregistered and registered again under the same ID after the update read it is answered the same way, and the new registration is left as it is. |
| `500 registry.unavailable` | The registry could not read the stored layer. |
| `503 registry.unavailable` | Another write, or an ingest that changed the visibility of a layer that `--layer-path` bootstraps, changed the layer on each of five attempts. Nothing is written; send the request again. See [Concurrent layer writes](#concurrent-layer-writes). |

**Evaluation order.**

1. Layer write authorization, after the check that the caller can see the layer.
2. Local-source authorization: of the `local_path` the patch carries, and, for a body that carries `reset_attestation_mark` or `to_commit`, of the layer's stored source.
3. The immutable visibility rule.
4. The repository credential refusals.
5. Field application and webhook-secret minting.

A patch that an earlier rule refuses keeps that rule's envelope. Each refusal rejects the whole request, so the stored configuration is unchanged and no other field the same patch carries is applied.

#### Mark reset on update

An update body may carry the boolean `reset_attestation_mark` and the string `to_commit` beside the trust policy members, as the [reingest body](#reingest) does. The registry stores the trust policy the body carries, the cleared attestation mark, and `to_commit` as the recorded commit, in lower case, or no recorded commit without one, in the update's one store write. The update takes no ingest claim, and it needs no ingest pipeline.

- The reset needs the [layer write authorization](#layer-write-authorization) that the update already applies, and on a layer whose source is a filesystem path on the registry host also the [local-source authorization](#local-source-authorization), as a reset on a reingest does. `to_commit` is refused as on a reingest, before anything is written: on a layer whose source provider answers no lineage query, such as a `local` layer, longer than 128 bytes, or not 40 or 64 hexadecimal digits.
- The attestation record lies outside the layer's configuration. An update whose only change is the reset records `layer.attestation_mark_reset` alone. An update that also changes the configuration, such as the trust policy, records the layer's lifecycle event as well, `layer.config_changed` on an admin-defined layer and `layer.user_registered` on a user-defined layer, and an update that changes the trust policy requests an ingest cycle of the layer, which reads the stored policy and reset.
- An ingest cycle that claimed the layer before the update cannot write its mark over the reset when the update changed the stored mark, the recorded commit, or the trust policy: its attestation record write, which advances the mark only while all three equal what the cycle read at its claim, reports the cycle superseded, and the content it wrote before that point stays. A reset that leaves the mark empty, the commit as stored, and the policy unchanged passes that comparison, and the cycle sets the mark of the snapshot it read; a reset on a reingest has no such case.
- A cycle whose record write came before the update keeps its content. It finishes when the update keeps the policy, and it stops as superseded at its link write when the update changed the policy before that write. A cycle of a layer that `--layer-path` bootstraps stops at its visibility write when the reset lands before that write.
- A freeze window does not block the update. The cycle the update requests is refused until the window ends.
- The response's layer object reports the cleared `attestation_mark` and the recorded `attested_commit`.

`podium layer update --restore-trust-from <file>` sends this body for the saved layer object of the layer: its four trust policy members, each cleared when the object omits it or holds `null`, `reset_attestation_mark`, and the object's `attested_commit` as `to_commit` unless its `source_type` is `local`.

#### Visibility members

A visibility member the body carries is applied, and a member it omits keeps the layer's stored value.

- `"public": false` withdraws the public axis, and `"organization": false` withdraws the organization axis.
- `"groups": []` and `"users": []` empty those lists.
- A member carrying JSON `null` is that member's empty value and withdraws on the same terms, because the layer object reports an empty list as `null`.
- Withdrawing every visibility member leaves the stored record setting no visibility field. The visibility evaluator reports such a layer as visible to no caller the registry resolves to a subject.

#### Immutable visibility on user-defined layers

On a stored user-defined layer, the `owner` and visibility fields are fixed at registration. A patch asserting `owner`, `public`, `organization`, `groups`, or `users` against such a layer is refused with `400 registry.invalid_argument` carrying `details.constraint: "immutable_visibility"`. The refusal names the asserted fields. No webhook secret is minted, and the stored configuration is unchanged.

A field is asserted by the value the patch would store rather than by its presence in the body. A value that differs from what the layer stores asserts the field:

| Field | Asserted when |
|:--|:--|
| `public`, `organization` | Set to true. |
| `groups` | Non-empty. |
| `users` | Different from the layer's stored `users`. |
| `owner` | Names a subject other than the layer's stored owner. |

Notes:

- A member whose applied value would equal the stored one asserts nothing, whether it is absent, false, empty, null, or a restatement. A client that reads a layer object and returns it unchanged is admitted.
- Emptying a stored `users` differs from the stored value, so it is asserted and refused. A stored user-defined layer holds `users: [<owner>]`, which is that class's implicit visibility.
- The comparison against a stored value is exact, element for element and byte for byte. A value differing from the stored one only in element order or in surrounding whitespace is an assertion and is refused.
- The rule reads the stored layer's class rather than the caller. It binds every caller the layer write rule authorizes, a tenant admin included. A registry started with no identity provider configured, and one started in public mode, refuse on the same terms.
- A tenant admin who needs the layer visible more widely re-registers its ID through `POST /v1/layers` as an admin-defined layer with the visibility they declare.

#### Repository credential on update

| Patch carries | Effect |
|:--|:--|
| `repo_token` | Replaces the stored credential and keeps the rest of the stored `repo` byte for byte. |
| `repo_username` with `repo_token` | Sets the username. The empty string and `null` count as carried values. |
| `repo_token` without `repo_username` | Keeps the username of the stored credential. |
| `clear_repo_credential: true` | Removes the stored credential. |
| Neither `repo_token` nor `clear_repo_credential` | Keeps the stored credential. |

Refusals, each `400 registry.invalid_argument`:

- A patch that carries `repo_token` and omits `repo_username`, when the stored username contains a character a `repo_username` may not carry. A credential an earlier release accepted inside `repo` can hold such a username. The message names `repo_username`. Send `repo_username` with the token to replace it.
- A non-empty `repo_username` without `repo_token`.
- `clear_repo_credential: true` together with `repo_token`.
- On a layer other than a `git` layer whose stored `repo` is an `http` or `https` URL that a read does not report as `[redacted]`: a non-empty `repo_token`, a non-empty `repo_username`, or `clear_repo_credential: true`.

On such other layers, an empty `repo_username`, an empty `repo_token`, or a false `clear_repo_credential` has no effect.

#### Local-source classification of a patch

A patch is classified by the fields it carries. A patch carrying `local_path` names a filesystem path on the registry host and falls under local-source authorization, whatever the stored layer's source type. A caller without the `admin` role is refused with `403 auth.forbidden` carrying `details.constraint: "local_source"`.

A patch carrying no `local_path` is not reached by that rule, because no member changes the remote:

- `source_type` is immutable.
- There is no patchable `repo` field.
- The credential members change only the stored credential of an `http` or `https` remote, so they place no patch on the local-source arm.

### Unregister

Soft-deletes the layer and the artifacts ingested from it. They are recoverable within the retention window.

An unregistered layer stays unregistered until a restore, a registration under its ID, or a registry start that seeds it from `registry.yaml` or `--layer-path`. An update or a reorder that read the layer before the unregister landed writes nothing to it and is answered `404 registry.not_found`.

```
DELETE /v1/layers?id={id}
```

**Authorization.** [Layer write authorization](#layer-write-authorization): a tenant admin for an admin-defined layer, and the owner or a tenant admin for a user-defined layer. A caller authorized by neither arm is rejected with `auth.forbidden`, and a layer the caller cannot see is answered with `404 registry.not_found` as an ID that names no layer.

An unregister of a layer declared in `registry.yaml` is refused with `400 registry.invalid_argument`, because the next start registers the layer again. Remove the entry from `registry.yaml` and restart the registry first.

### Read the trust floor

Reports the [tenant trust floor](../signing-and-attestation/registry/tenant-floor) of the request's tenant and the live layers of that tenant whose stored trust policy the floor makes invalid. The read changes neither: an operator sets the floor.

```
GET /v1/layers/trust_floor
```

**Authorization.** The read admits a caller on the admin arm of [layer write authorization](#layer-write-authorization):

- a tenant admin;
- every caller on a registry started with no identity provider configured;
- on a registry started in public mode, a request that carries the [operator token](#operator-token-in-public-mode).

Any other caller is refused with `403 auth.forbidden` before the floor or any layer is read. That covers the owner of a user-defined layer, a caller that resolves no verified subject, every caller on a registry whose identity provider is `external`, and an operator that holds no admin grant in the tenant. A credential that fails verification is refused first, with the envelope `GET /v1/layers` returns for the same failure. On a multi-tenant registry, a request whose verified organization names no provisioned tenant is refused with `401 auth.tenant_unknown`, and a request that resolves to no tenant is refused under [Tenant selection](#tenant-selection). The [session posture](#session-posture) member `layer_capabilities.manage_any_layer` is true exactly where this read admits the caller.

**Response.**

```json
{
  "source": "tenant",
  "trust_floor_mode": "warn",
  "trust_floor_require_types": ["hook"],
  "trust_floor_signers": [
    {
      "issuer": "https://token.actions.githubusercontent.com",
      "source_repository_owner": "https://github.com/acme",
      "source_repository_ref": "refs/heads/main"
    }
  ],
  "layers_invalid_under_floor": [
    {"id": "org-defaults", "declared": true, "reasons": [
      {"constraint": "below_floor", "trust_mode": "none"},
      {"constraint": "missing_required_type", "type": "hook"}
    ]},
    {"id": "alice-personal", "declared": false, "reasons": [
      {"constraint": "missing_required_type", "type": "hook"},
      {"constraint": "signer_outside_floor", "requirement": 0, "signer": 1}
    ]}
  ]
}
```

| Field | Meaning |
|:--|:--|
| `source` | `tenant` on a multi-tenant registry, whose floor is held in the [tenant object](#tenant-management), and `deployment` on a single-tenant registry, whose floor is the setting `PODIUM_LAYER_TRUST_FLOOR_FILE` or the `registry.yaml` key `trust_floor` of the running process. The response names no file path. |
| `trust_floor_mode`, `trust_floor_require_types`, `trust_floor_signers` | The floor in force at the time of the read, under the member names and reporting rules of the tenant object. An empty mode is `""` and an empty list is `null`. |
| `layers_invalid_under_floor` | Each live layer of the tenant whose stored policy the floor makes invalid, in the order `GET /v1/layers` returns the layers. An array, `[]` when no layer is listed. |
| `layers_invalid_under_floor[].declared` | `true` for a layer declared in `registry.yaml`, whose trust policy is changed in its declaration and applied at the next start, and `false` for every other layer. |
| `layers_invalid_under_floor[].reasons` | At least one object, one for each case in the table below, in the order an ingest cycle checks the cases. `constraint` is the `details.constraint` that a refused cycle carries for the case. |

The read evaluates the stored policy of each layer against the floor in force at the time of the read, as the served outcome does. It reads no attestation record, so it lists a layer that no ingest cycle has evaluated since the floor changed. For a layer that only the floor makes invalid, the first reason is the constraint with which a cycle of the layer is refused, and the constraint the tenant `PATCH`'s `invalid_layers` reports for it.

The floor raises a layer's mode when the layer's `trust_mode` is empty, the floor's mode is `warn` or `require`, and `PODIUM_LAYER_TRUST_DEFAULT` is `none`. The reasons, in order:

| `constraint` | Case | Other members |
|:--|:--|:--|
| `no_requirements` | The floor raises the layer's mode, and the layer has no requirement. | |
| `unknown_instance` | The floor raises the layer's mode, once for each certificate signer whose Sigstore instance the registry does not configure. | `requirement`, `signer` |
| `below_floor` | The layer's `trust_mode` is not empty and is below the floor's mode in the order `none`, `warn`, `require`. A stored mode the registry cannot read raises no `below_floor`. | `trust_mode` |
| `missing_required_type` | Once for each type the floor requires that `trust_require_types` does not list, in the floor's order. | `type` |
| `signer_outside_floor` | Once for each signer, a key-based signer included, that matches no entry of a non-empty floor signer list. | `requirement`, `signer` |
| `policy_rule` | The floor raises the layer's mode, and the policy breaks another policy rule. | |

`requirement` and `signer` are the positions of the signer in `trust_requirements` and in that requirement's `signers`, each counted from zero.

A layer whose policy is invalid only under another rule is absent. That covers a `trust_mode` the registry cannot read, a signer of a layer with an explicit mode that names an instance the registry does not configure, and a rule that applies above `none` on a layer whose empty mode `PODIUM_LAYER_TRUST_DEFAULT` raises. The layer's attestation record and its served outcome report those rules. Soft-deleted layers are absent.

The response is a snapshot: a write or a floor change after the read can move a layer onto or off the list. A read-only registry serves the read, and the read records no audit event.

**Errors.**

| Code | When |
|:--|:--|
| `403 auth.forbidden` | The caller is outside the admin arm, or a multi-tenant request resolves to no tenant. |
| `401 auth.tenant_unknown` | A multi-tenant request whose verified organization names no provisioned tenant. |
| `500 registry.unavailable` | The registry cannot read the floor, such as a stored floor whose mode it cannot read, or the layers could not be read. The response carries no floor and no layer. |

### List soft-deleted layers and restore

Lists soft-deleted layers, and restores one.

```
GET  /v1/layers?deleted=true
POST /v1/layers/restore?id={id}
```

`GET /v1/layers?deleted=true` lists the soft-deleted layers still inside the recovery window. It filters them on the terms of the [layer read visibility](#layer-read-visibility) rule.

`POST /v1/layers/restore?id={id}` clears the tombstone and recovers the layer and the artifacts the unregister soft-deleted. An artifact an ingest removed before the unregister stays soft-deleted. The response is `{"restored": "<id>"}`. On a registry that verifies no caller, it also carries the [unapplied-visibility warning](#unapplied-visibility-warning) when the restored layer sets no `public` grant.

**Authorization for restore.** [Layer write authorization](#layer-write-authorization): a tenant admin for an admin-defined layer, and the owner or a tenant admin for a user-defined layer. A caller authorized by neither arm is rejected with `auth.forbidden`, and a soft-deleted layer the caller cannot see is answered with `404 registry.not_found` and `no recoverable layer: <id>`, as an ID that names no recoverable layer. On a layer that names a filesystem path on the registry host, [local-source authorization](#local-source-authorization) additionally requires the `admin` role. Any other caller is refused with `403 auth.forbidden` carrying `details.constraint: "local_source"`.

---

## Ingest webhook

Receives Git provider webhooks for a layer and runs an ingest.

```
POST /v1/ingest/webhook/{layer-id}
POST /v1/ingest/webhook/{tenant-id}/{layer-id}
```

**Routes.** A single-tenant registry serves the first route. On a multi-tenant registry, the URL carries the layer's tenant ID.

**Authorization.** The HMAC signature of the delivery, validated against the layer's secret. [Local-source authorization](#local-source-authorization) governs a webhook-triggered reingest of a layer that names a filesystem path.

**Processing.** The registry validates the HMAC signature against the layer's secret, then:

1. Fetches the new commit.
2. Walks the diff.
3. Runs lint.
4. Validates the immutability invariant.
5. Hashes content.
6. Stores the manifest and bundled resources.
7. Indexes metadata.
8. Emits the corresponding outbound event.

The response summarizes the cycle. Its `lint.semantic_overlap` advisories name only peers in the ingested layer, because the git host records the response.

**Errors.**

| Code | When |
|:--|:--|
| `413 registry.request_too_large` | The delivery's body is larger than `PODIUM_REQUEST_MAX_BODY_BYTES`. The registry refuses it before it reads the layer the delivery names or computes a hash, so the refusal is the same for every layer and tenant. See [Request body limit](#request-body-limit). |
| `401 ingest.webhook_invalid` | The registry does not accept the delivery: the signature does not verify under the layer's provider and secret, the ID names no layer, the layer is not a `git` source, or, on a multi-tenant registry, the tenant is not provisioned and active. Every such delivery gets the same message, which names no layer, tenant, source type, or provider, and the registry computes the same number of body hashes for each one: two, counting the check of a built-in provider (`github`, `gitlab`, or `bitbucket`), which computes one HMAC-SHA256 over the body. A provider registered as a plugin receives its signature from `X-Hub-Signature-256` alone; a plugin that does not declare that its check computes exactly one HMAC-SHA256 over the body adds work of its own, so a refusal for such a layer can take longer than one for a missing ID. The delivery never reaches the content store. |

---

## Scope preview

Returns aggregated metadata for the calling identity's effective view, with no manifest bodies and no resource transfers.

```
GET /v1/scope/preview
```

**Authorization.** Any caller, when the tenant enables the endpoint.

**Response.**

```json
{
  "layers": ["admin-finance", "alice-personal", "workspace-overlay"],
  "artifact_count": 1234,
  "by_type": {
    "skill": 1030,
    "agent": 200,
    "rule": 4
  },
  "by_sensitivity": { "low": 1100, "medium": 100, "high": 34 }
}
```

**Errors.**

| Code | When |
|:--|:--|
| `403 config.scope_preview_disabled` | The tenant config gate `tenant.expose_scope_preview` is `false`. |

**Notes.**

- `layers` lists the layers of the caller's view, lowest precedence first. On a registry that does not enforce visibility, the user-defined layers come first, because they rank below the admin-defined layers there ([Copies in several layers](#copies-in-several-layers)).
- Aggregate counts can hint at the existence of restricted content even when no individual artifact is leaked. Operators decide whether to expose this endpoint per tenant.

---

## Quota

Returns the limits the registry enforces against the calling tenant and the current storage usage, counted over the tenant for a tenant admin and over the caller's own view for every other caller.

```
GET /v1/quota
```

**Authorization.** Any caller. The endpoint is read-only and not admin-gated, because quota visibility is informational. The storage usage depends on the caller: a tenant admin reads the tenant's usage, and every other caller, an anonymous caller included, reads the usage of the artifacts it can see. A tenant-wide figure would move whenever content is stored in a layer the caller cannot see.

**Response.**

```json
{
  "tenant_id": "acme",
  "limits": {
    "storage_bytes": 10737418240,
    "search_qps": 20,
    "materialize_rate": 60,
    "audit_volume_per_day": 1073741824,
    "max_user_layers": 3
  },
  "usage": { "storage_bytes": 1234567, "scope": "tenant" }
}
```

`limits` uses the field names `GET /v1/admin/tenants` uses.

| `usage` field | Value |
|:--|:--|
| `storage_bytes` | With the scope `tenant`, the bytes of every stored manifest and every stored author attestation bundle in the tenant. With the scope `visible`, the bytes of the stored manifests the caller can read under layer visibility and its read scope, with no attestation bundle. |
| `scope` | `tenant` for a tenant admin whose token carries no read scope, and `visible` for every other caller, a tenant admin with a read-scoped token included. An admin check the registry cannot evaluate reports `visible`. |

| Field | Reported value |
|:--|:--|
| `search_qps`, `materialize_rate`, `audit_volume_per_day` | The limit the registry enforces against the calling tenant. A zero tenant value is replaced by the deployment default (`PODIUM_QUOTA_SEARCH_QPS`, `PODIUM_QUOTA_MATERIALIZE_RATE`, or `PODIUM_QUOTA_AUDIT_VOLUME_PER_DAY`). A negative tenant value disables the budget for that tenant. A `0` in these fields means the budget is not enforced, so they can differ from the stored values that `GET /v1/admin/tenants` reports. |
| `storage_bytes` | The stored value. |
| `max_user_layers` | The stored value. A positive value is the enforced cap. A zero value selects the deployment default, which is `PODIUM_MAX_USER_LAYERS` when the deployment sets it and 3 otherwise. A negative value disables the cap. |

**Errors.**

| Code | When |
|:--|:--|
| `404 registry.not_found` | The request's tenant does not exist. |
| `503 registry.unavailable` | The registry could not read the tenant record or the stored usage. The message carries no detail of the failing store, and the envelope carries the `trace_id` under which the registry log records it. |

**Notes.**

- A change made through `PATCH /v1/admin/tenants/{id}` applies from the tenant's next request. A changed rate does not refill the tenant's unspent allowance.
- Each replica enforces `search_qps` and `materialize_rate` on the requests it serves, so a deployment of N replicas admits up to N times each rate. `audit_volume_per_day` is enforced against one count shared by every replica. [Quotas across replicas](../deployment/modes/clustered#quotas-across-replicas) describes both.
- Each item of a bulk load (`POST /v1/artifacts:batchLoad`) counts against the materialization rate. The [bulk-load section](#load_artifacts-bulk) describes how a refused item is reported.

---

## Events stream

Streams change events as NDJSON (`Content-Type: application/x-ndjson`).

```
GET /v1/events?type={event}&type={event}&after={id}
```

**Authorization.** Any caller. Each event is filtered by the caller's visibility, as described below.

**Parameters.**

| Parameter | Description |
|:--|:--|
| `type` | An event name to receive. Repeat it to filter by several names. Omit it to receive every event type. |
| `after` | The `id` of the last event the caller received. The stream resumes after that event, as [Resuming a stream](#resuming-a-stream) describes. Omit it to receive the events recorded after the stream opens. |

**Response.** The connection stays open until the client disconnects. Each event line carries the members of the [webhook payload](#outbound-webhooks) and an `id`, 32 lowercase hexadecimal characters that identify the event. The handler emits a `{"event":"_heartbeat"}` line every 30 seconds, so a proxy-buffered consumer sees the connection stay alive. The `_heartbeat` line reaches every caller and carries no `id`. This is the wire endpoint the SDK `client.subscribe(events)` helper wraps.

```json
{"event":"artifact.published","id":"3f9c2a7d0b8e4c1f9a6d5e2b7c4a1f08","trace_id":"...","timestamp":"2026-12-06T10:00:00.123456Z","actor":{},"data":{"id":"finance/run","version":"1.0.0","layer":"team-finance"}}
```

**Errors.**

| Status and code | Cause |
|:--|:--|
| `400 registry.invalid_argument` | `after` is not 32 lowercase hexadecimal characters. No stream opens. |
| `503 registry.unavailable` | The registry could not read its record of events to fix the stream's starting point, or the registry is stopping. No stream opens. |

**Replicas.** The registry records each event in its metadata store, and every replica delivers the stream from that record. A caller connected to any replica receives the events of every replica that shares the store, in the order the store recorded them, under the same `id` on every replica. A replica delivers the events it records itself at once, and the events of other replicas within `PODIUM_CHANGE_EVENT_POLL_INTERVAL` ([Configuration](configuration#change-events)). An event that the registry fails to record reaches no caller, and the registry logs the failure.

**Stopping registry.** A registry that receives a stop signal ends each open stream when its drain delay begins and refuses new streams with `503 registry.unavailable`. The caller reconnects, through a load balancer to another replica, and resumes with `after`.

**Slow callers.** A caller that reads more slowly than events arrive receives every event, later, because the replica reads the events the connection could not take from its record.

### Resuming a stream

A caller that reconnects, to any replica, passes the `id` of the last event it received as `after`. The stream then delivers the events recorded after that event, oldest first, followed by the events recorded later, and repeats none up to and including the named one.

The registry keeps each event for `PODIUM_CHANGE_EVENT_RETENTION`, 24 hours by default. When it no longer holds the named event, because the retention passed or the `id` is not an event of the caller's tenant, the stream's first line is `{"event":"_resync"}`, and the stream continues with the events recorded after it opened. A caller that receives `_resync` re-reads the state it follows, because events after its last `id` can be missing. The registry also sends `_resync` to an open stream whose unread events expired before it read them, for example because its replica could not read the record for longer than the retention.

**Visibility.**

- The registry delivers an event only when the caller's identity can see the layer the event names under the layer visibility rules.
- The caller's path-scoped OAuth scopes also narrow artifact and domain events.
- A `layer.config_changed` event also reaches a caller that could see the layer before the change.
- The event a reorder records names only the reordered layers the caller can see.
- An event of another tenant is withheld. So is an event the registry cannot evaluate, for example because the layer list cannot be read. A withheld event leaves no trace on the stream.

**Notes.**

- For each event, each replica reads the layer visibility once and each group's membership once, when a live delivery on that replica first needs them, and applies those reads to every caller the replica delivers the event to live. An event delivered to a resumed or slow stream from the registry's record is evaluated for that caller when it is delivered.
- The registry resolves the caller's identity when the stream opens. A credential that expires while the stream is open does not close it, and a group claim in that credential applies until the caller reconnects.
- The stream follows the caller's layer visibility rather than the [layer read visibility](#layer-read-visibility) rule. A caller with no verified subject on a registry that verifies callers receives the events of `public: true` layers, although `GET /v1/layers` lists it no layers.
- A registry started in public mode, or with no identity provider configured, admits every layer. A caller there receives every event its scopes permit.

---

## Object bytes

Serves object bytes for the filesystem object-store backend.

```
GET  /objects/{key}
HEAD /objects/{key}
```

**Authorization.** A caller who can see an artifact that owns the object. Visibility is re-checked on every fetch, so a caller who has lost access to the artifact can no longer follow a previously-issued URL. A URL that carries `as_admin=1` requires the admin role.

**Parameters.**

| Parameter | Description |
|:--|:--|
| `key` | A content hash. |
| `as_admin` | `1` or `true` applies the admin diagnostic visibility override, which checks the owner over every layer of the tenant. A URL that a `load_artifact` response with `as_admin` hands out carries `as_admin=1`. |

**Response.** `GET` streams the bytes. `HEAD` reports the size without streaming the body. Both carry `Cache-Control: private, no-cache` and `ETag: "sha256:<key>"`. A request whose `If-None-Match` matches the tag is answered with `304` and no body after the visibility check, so a cached copy is reused only while the caller can still read it (see [Response caching](#response-caching)).

**Notes.**

- The `presigned_url` a `load_artifact` response returns for the filesystem backend points here, in `large_resources` and in `manifest_body_url`.
- The route serves a bundled resource to a caller who can see an artifact that bundles it. That includes a copy that another of the caller's layers overrides in a load without a `layer` parameter, because a load that names the copy's layer hands the caller its URLs.
- It serves a manifest document to a caller who can see an artifact that serves that document through `manifest_body_url`: a skill's `SKILL.md`, or another type's stored `ARTIFACT.md`.
- A key the caller can see no owner of is answered as a key that does not exist.
- A URL with `as_admin=1` is refused with `403 auth.forbidden` for a caller without the admin role, as `load_artifact` refuses `as_admin`. For an admin, the fetch records the override in the audit log, as the load does, and any servable artifact of the tenant within the caller's read scope can own the key. A URL without the parameter is checked against the caller's own view, whatever role the caller holds.
- The S3 backend returns its own presigned URLs instead and does not use this route.

---

## Admin and operations

These routes require an authenticated admin caller, resolved through the admin-grant table. The tenant-management routes are the exception: they take the instance-operator role instead. In read-only mode, the mutating routes are rejected with `registry.read_only`, and the read routes continue to serve.

### Admin grants

Grants or revokes the admin role.

```
POST   /v1/admin/grants    body: { "user_id": "alice@acme.com" }
DELETE /v1/admin/grants?user_id={id}
```

**Response.** `POST` grants the admin role to the named user and returns `201 Created`. `DELETE` revokes it and returns `204 No Content`.

### Show effective visibility

Returns the per-layer visibility resolved for a named target identity, under the `layers` key.

```
GET /v1/admin/show-effective?user_id={id}&group={g}
```

**Authorization.** Admin. The endpoint is admin-only because the visibility configuration is itself sensitive.

**Parameters.**

| Parameter | Required | Description |
|:--|:--|:--|
| `user_id` | Yes | The target identity. |
| `group` | No | An additional group membership to evaluate the target with. Repeat it for several groups. |

**Errors.**

| Code | When |
|:--|:--|
| `403 auth.forbidden` | The caller is not an admin. |
| `400 registry.invalid_argument` | `user_id` is missing. |

### Reembed

Recomputes embeddings over the tenant.

```
POST /v1/admin/reembed?artifact={id}&version={v}&only_missing={bool}&since={rfc3339}
```

**Authorization.** Admin. A registry started with no identity provider configured authenticates no caller. No caller can hold the admin role there, so this endpoint admits the request. The layer write endpoints admit the request on such a registry for the same reason, which the [layer write authorization](#layer-write-authorization) rule states. A registry started in public mode authenticates no caller either, and it can be reachable beyond the local machine, so it admits the request only when `PODIUM_OPERATOR_TOKEN` is set and the request carries the same value in the `X-Podium-Operator-Token` header. It refuses every other request, and every request while the variable is unset.

**Parameters.** With no query parameters, the endpoint reembeds every artifact.

| Parameter | Description |
|:--|:--|
| `artifact` | Scopes the run to one artifact. Requires `version`. |
| `version` | The artifact version. Required with `artifact`. |
| `only_missing` | `true` limits the run to artifacts without a current embedding. |
| `since` | Limits the run to artifacts ingested at or after an RFC 3339 timestamp. |

**Response.** A run over every artifact returns `total`, `succeeded`, and `failed`, the artifacts whose embedding failed. Each `failed` entry carries `artifact_id`, `version`, and the fixed `reason` `the registry could not embed the artifact`. When `failed` is not empty, the response also carries `trace_id`, under which the registry log records each failure's underlying error.

**Errors.**

| Code | When |
|:--|:--|
| `400 registry.invalid_argument` | `artifact` is set without `version`. |
| `403 auth.forbidden` | The caller lacks the admin role, or, on a public-mode registry, the request does not carry the operator token or the registry has none configured. |
| `404 registry.reembed_unavailable` | No vector search is configured: no vector backend, or a vector backend with neither an embedding provider nor self-embedding. The registry re-embeds nothing, and the envelope carries `retryable: false`, because the request cannot succeed until the operator changes the configuration. |

**Notes.**

- When `PODIUM_LINT_SEMANTIC_OVERLAP` is `on`, a full pass also recomputes the semantic overlap records of every artifact it re-embeds.

### Rebuild overlap records

Recomputes the semantic overlap records of every served artifact of the caller's tenant. `podium admin rebuild-overlap` calls it.

```
POST /v1/admin/overlap/rebuild
```

**Authorization.** The same as [Reembed](#reembed): the admin role, except on a registry with no identity provider, which admits the request, and on a public-mode registry, which requires the operator token in the `X-Podium-Operator-Token` header and answers `403 auth.forbidden` without it.

**Response.** The number of artifacts computed and the number whose computation failed. A computation fails when its stored-vector read, its index query, or its scoring fails, or when the registry cannot store its records. A computation stores nothing and counts in neither number when its artifact gains a newer served version first, because the computation of the newer version is due.

```json
{ "computed": 42, "failed": 0 }
```

A computation replaces the records the artifact owns and leaves the records its peers own. A failed computation leaves the artifact's existing records in place, and the next sweep computes it again.

**Errors.**

| Code | When |
|:--|:--|
| `403 auth.forbidden` | The caller is not an admin. |
| `404 registry.overlap_rebuild_unavailable` | `PODIUM_LINT_SEMANTIC_OVERLAP` is off or no search index is configured. The registry computes nothing, and the envelope carries `retryable: false`, because the request cannot succeed until the operator changes the configuration. In that configuration neither the startup pass nor the sweep runs. |
| `503 registry.read_only` | The registry is in read-only mode. The endpoint is a write endpoint. |

**Notes.**

- The registry keeps the records current without this call: at ingest, through a background startup pass after the startup ingest, through the sweep every `PODIUM_LINT_SEMANTIC_REFRESH_INTERVAL`, and after a full re-embed.
- Unlike the startup pass and the sweep, the endpoint also attempts artifacts whose vector the outbox has not written yet.

### Erase a user (GDPR)

Performs the right-to-erasure operation for a named user.

```
POST /v1/admin/erase    body: { "user_id": "...", "salt": "..." }
```

**Authorization.** Admin, in the tenant the request acts in. A registry started with no identity provider configured admits every caller on the admin check. A registry started in public mode admits the request only when it carries the [operator token](#operator-token-in-public-mode). It refuses every other request before any layer is read and before any audit record is rewritten, and every request while `PODIUM_OPERATOR_TOKEN` is unset. `podium admin erase` sends the variable's value when it is set in its environment.

**Body.** Both `user_id` and `salt` are required.

**Effect.** The operation:

1. Unregisters and soft-deletes every user-defined layer the user owns.
2. Redacts the user identity in the audit records of the tenant the request acts in.
3. Appends a `user.erased` event naming the invoking admin.

**Response.** The response carries `erased`, `layers_purged`, and `audit_events_redacted`.

**Errors.**

| Code | When |
|:--|:--|
| `403 auth.forbidden` | On a multi-tenant registry, the request resolves to no tenant. This is checked before the admin check. On a registry in public mode, the request does not carry the operator token, or the registry has none configured. |
| `401 auth.tenant_unknown` | Under `oidc-jwt`, the organization names no provisioned tenant. |

**Tenant scope.**

| Registry | Records redacted |
|:--|:--|
| Started with `PODIUM_MULTI_TENANT=true` | The endpoint acts in the tenant the caller's organization selects. The admin check, the layer purge, and the redaction use that tenant, and alias discovery reads only that tenant's records. Records that carry no tenant are left unchanged. The response reports nothing about them or about other tenants' records, so it is the same whether or not the user appears there. |
| Single-tenant | The tenant's records and the records that carry no tenant. |

**Notes.**

- Records of other tenants keep their content. Their `hash` and `prev_hash` values change when they follow a redacted record.
- `user.erased` records the chain head the rewrite replaced as `context.superseded_head`. When local anchoring is enabled, the registry anchors the rewritten chain immediately.
- When the registry stream lists no file destination, the registry records `user.erased` and rewrites no record.
- No audit destination failure fails the request. A stdout failure and an HTTP or OTLP delivery failure are counted as dropped records. See the [audit events reference](audit-events#loss-accounting), and [Audit destinations](../deployment/operations/observability#audit-destinations) for destination setup.

### Tenant management

Creates, lists, updates, and deactivates tenants on a multi-tenant registry.

```
GET    /v1/admin/tenants
POST   /v1/admin/tenants        body: { "name": "...", "quota": {...}, "expose_scope_preview": true, "trust_floor_mode": "warn", ... }
PATCH  /v1/admin/tenants/{id}   body: { "quota": {...}, "expose_scope_preview": true, "active": false, "trust_floor_mode": "warn", ... }
DELETE /v1/admin/tenants/{id}
```

**Authorization.** The instance-operator role rather than the per-tenant admin-grant table.

**Availability.** These routes are available only on a multi-tenant registry. `GET` serves in read-only mode.

**Response.** `GET` returns the tenants under the `tenants` key. Every other method returns one tenant object:

```json
{
  "id": "acme",
  "name": "Acme Corp",
  "quota": {
    "storage_bytes": 0,
    "search_qps": 0,
    "materialize_rate": 0,
    "audit_volume_per_day": 0,
    "max_user_layers": 3
  },
  "expose_scope_preview": true,
  "active": true,
  "trust_floor_mode": "warn",
  "trust_floor_require_types": ["hook"],
  "trust_floor_signers": [
    {
      "issuer": "https://token.actions.githubusercontent.com",
      "source_repository_owner_id": "7890",
      "source_repository_ref": "refs/heads/main"
    }
  ]
}
```

`trust_floor_mode`, `trust_floor_require_types`, and `trust_floor_signers` hold the [tenant trust floor](../signing-and-attestation/registry/tenant-floor). An empty mode is reported as `""` and an empty list as `null`. A tenant admin reads the floor of its own tenant through [`GET /v1/layers/trust_floor`](#read-the-trust-floor), which reads no other tenant.

| Method | Behavior |
|:--|:--|
| `POST` | Requires `name` and derives the tenant ID from it. Creation is idempotent: a new tenant returns `201 Created`, and re-creating an already-provisioned name returns `200 OK` with the existing tenant unchanged, its floor included. |
| `PATCH` | Overlays only the keys present in the body, so an omitted key keeps its current value. The write applies only while the tenant still holds the record the request read, and a change by another write in between is read again and the body applied to it, so a concurrent `PATCH` never writes back a floor it did not carry. A present `expose_scope_preview: null` clears the gate. `active` reactivates (`true`) or deactivates (`false`) the tenant. A floor member replaces the stored value, and `null` empties a list member. A body that carries a floor member also returns `invalid_layers`: each live layer of the tenant whose trust policy the merged floor makes invalid, as `{"id", "constraint"}`, or an empty list. A change of the floor re-evaluates the links of every layer of the tenant. The name is fixed at creation and cannot be patched. |
| `DELETE` | Deactivates the tenant and returns `204 No Content`. The data persists while the tenant stops resolving. |

**Errors.**

| Code | When |
|:--|:--|
| `404 registry.tenant_management_unavailable` | The registry is single-tenant, started without `PODIUM_MULTI_TENANT`. This is checked before operator authorization. |
| `403 auth.forbidden` | The caller does not hold the operator role. |
| `404 registry.tenant_not_found` | A `PATCH` or `DELETE` names an unknown tenant. |
| `400 registry.invalid_argument` | A `POST` or `PATCH` carries a floor that breaks a [floor rule](../signing-and-attestation/registry/tenant-floor), such as an entry that names an instance the registry does not configure, a `null` `trust_floor_mode`, a floor member twice, under the same name or under different letter case, or a member whose name begins with `trust` and is none of the three. Nothing is stored. |
| `409 config.layer_keys_migration_required` | A `POST` would have to run a key-migration part that changes the store, which is the tenant's `vector-keys-1` part over an org schema that holds stored versions and has no tenant. No tenant is written, and `retryable` is `false`: the same request is refused until `podium-server layer-keys migrate` runs the part. See [Tenant creation on Postgres](../deployment/operations/upgrade-notes#rollback-floor-for-per-layer-keys). |
| `503 registry.read_only` | A `POST`, `PATCH`, or `DELETE` reached a registry in read-only mode. |
| `503 registry.unavailable` | A `PATCH` found the tenant changed by another write on each of five attempts. Nothing is stored; send the request again. |

---

## Outbound webhooks

The registry emits outbound webhooks for change events. Configure receivers per org (URL + HMAC secret). The registry signs webhook deliveries with the receiver's configured HMAC secret.

| Event | When |
|:--|:--|
| `artifact.published` | A new `(artifact_id, version)` was ingested. |
| `artifact.deprecated` | An ingested manifest set `deprecated: true`, or, for a skill, the `deprecated` value that its `SKILL.md` `metadata` and `ARTIFACT.md` resolve to is `true`, while the ingesting layer held an earlier version of the ID that was not deprecated. A version of another layer is no earlier version, so the event is decided for each layer's copy alone. |
| `domain.published` | A `DOMAIN.md` was added or changed. |
| `layer.ingested` | A layer completed an ingest cycle, which happens when the cycle records the layer's new reference. Fires once per cycle, so a CI job that runs `podium sync --config` against a `kind: marketplace` target subscribes to it (see [Publishing marketplace repositories](../deployment/content/publishing)). A cycle that a later cycle supersedes sends none. |
| `layer.history_rewritten` | An ingest cycle of a `git`-source layer detected a force-push. Sent when the cycle records its new reference, beside its `layer.ingested`; a cycle that fails or is superseded sends none, and the next cycle detects the force-push again. |

Single-event schema:

```json
{
  "event": "artifact.published",
  "trace_id": "...",
  "timestamp": "...",
  "actor": { "...": "..." },
  "data": { "...": "..." }
}
```

**Request headers.** Every delivery request carries:

| Header | Value |
|:--|:--|
| `X-Podium-Delivery-Id` | A random identifier of the delivery, 32 lowercase hex characters. Every attempt of one delivery repeats it with the same body bytes, whichever registry replica makes the attempt. |
| `X-Podium-Signature` | `sha256=` followed by the lowercase hex HMAC-SHA256 of the request body under the receiver's secret. The signature covers the body and no header. |

**Delivery guarantee.** Delivery is at least once for a receiver that answers with a 2xx response within the retry budget. A delivery can arrive more than once, with the same `X-Podium-Delivery-Id`, so a receiver that must act once per delivery deduplicates on that header. Deliveries are not ordered. The events `artifact.published`, `artifact.deprecated`, `domain.published`, `layer.ingested`, and `layer.history_rewritten` are recorded with the change they report, so a crash cannot lose them; `layer.config_changed` is recorded right after its change commits, and a process that ends in between loses it. [Outbound webhooks](../deployment/operations/outbound-webhooks#how-a-delivery-is-made) describes retries, claims, and shutdown.

**Tenant scope.**

- Each receiver belongs to the tenant whose admin registered it.
- The receiver CRUD routes read and write only the receivers of the tenant the request resolves to.
- The registry delivers an event only to the receivers of the event's tenant. An event with no tenant reaches no receiver.
- A layer or ingest event belongs to the tenant whose layer it names. On a multi-tenant registry, only that tenant's receivers receive it.
- Layer visibility does not narrow receiver delivery. A receiver receives every event of its tenant that its event filter matches, whatever layer the event names, and it carries no layer scope.

### Receiver CRUD

Manages the webhook receivers of the caller's tenant.

```
GET    /v1/webhooks            list receivers
POST   /v1/webhooks            create a receiver
GET    /v1/webhooks/{id}       read one receiver
PUT    /v1/webhooks/{id}       update one receiver
DELETE /v1/webhooks/{id}       remove one receiver
```

**Authorization.** Every method requires the per-tenant admin role, because a receiver is an org-level configuration. A standalone or no-auth deployment follows the same authorization path as the admin-grant endpoints: receiver registration requires an admin grant plus a token rather than remaining open.

**Body.** `POST` accepts `{ "url": "...", "secret": "...", "event_filter": ["..."], "debounce": "30s", "disabled": false }`. `PUT` accepts the same fields and writes only the ones present, so a delivery result that a registry replica records at the same time keeps its fields.

| Field | Required | Description |
|:--|:--|:--|
| `url` | Yes, on `POST` | The delivery target. It must satisfy the [receiver URL policy](#receiver-url-policy-ssrf). |
| `secret` | No | The HMAC secret. The registry generates a secret when the body omits one. |
| `event_filter` | No | The event names the receiver matches. |
| `debounce` | No | A trailing-window duration string. See [Debounce and batch delivery](#debounce-and-batch-delivery). |
| `disabled` | No | Suspends delivery. On `PUT`, re-enabling a receiver (`disabled: false`) clears its failure counter. |

**Response.**

| Method | Response |
|:--|:--|
| `POST` | `201 Created` with the receiver, including its secret, so the operator can record it. |
| `GET /v1/webhooks` | The receivers under the `receivers` key. |
| `GET /v1/webhooks/{id}`, `PUT` | The receiver. |
| `DELETE` | `204 No Content`. |

List, single-read, and `PUT` responses mask the secret as `***`. `GET` and `DELETE` of a single receiver address it by `id`.

**Errors.**

| Code | When |
|:--|:--|
| `403 auth.forbidden` | The caller does not hold the per-tenant admin role. On a multi-tenant registry, also a token without an `org_id`, and any request under `trusted-headers` whose organization resolves to no tenant. |
| `401 auth.tenant_unknown` | On a multi-tenant registry under `oidc-jwt`, a token whose `org_id` names no provisioned tenant. |
| `400 registry.invalid_argument` | `url` is missing, or the [receiver URL policy](#receiver-url-policy-ssrf) rejects it. |
| `404 registry.not_found` | A `GET` or `PUT` names an `id` that does not exist or that belongs to another tenant. |
| `503 registry.read_only` | A mutating method reached a registry in read-only mode. |

**Notes.**

- On a multi-tenant registry, a request routed to no provisioned tenant is refused before any receiver is read. A single-tenant registry does not route by the organization value and serves every request against its sole tenant. With `PODIUM_EXPECTED_ORGANIZATION` set, a caller of another organization or of none is anonymous and holds no admin role.
- A `DELETE` of another tenant's receiver `id` returns `204 No Content` and leaves the receiver in place.
- The registry wires the outbound webhook worker at startup, so these routes are mounted on every deployment.
- The registry keeps receivers in its metadata store, so every replica that shares the store lists and serves the same receivers, and a receiver survives a restart.

#### The receiver object

Every method that returns a receiver returns the same object, with lower snake_case field names:

| Field | Type | Notes |
|:--|:--|:--|
| `id` | string | The receiver identifier. |
| `url` | string | The delivery target. |
| `secret` | string | The HMAC secret on the creating response, and `***` on the list, the single read, and the update. |
| `event_filter` | array | The event names the receiver matches. `null` when the receiver matches every event. |
| `disabled` | boolean | Whether delivery is suspended. |
| `failure_count` | number | Consecutive failed deliveries, counted across every registry replica. A delivered event resets it. A delivery attempt that the registry's shutdown deadline cancels counts as neither a failure nor a success, changes none of `failure_count`, `last_delivery`, and `last_failure`, and is attempted again later. |
| `last_delivery` | string | RFC 3339 timestamp in UTC of the last successful delivery. |
| `last_failure` | string | RFC 3339 timestamp in UTC of the last failed delivery. |
| `created_at` | string | RFC 3339 timestamp in UTC of the receiver's registration. |
| `debounce` | string | The trailing window as a duration string, in the form the request body accepts, so a read feeds straight back into a `PUT`. Absent on a receiver that sets no window. |

```json
{
  "id": "rcv-4f2a",
  "url": "https://relay.acme.com/podium",
  "secret": "***",
  "event_filter": ["layer.ingested"],
  "disabled": false,
  "failure_count": 0,
  "last_delivery": "2026-09-04T09:00:12Z",
  "last_failure": "0001-01-01T00:00:00Z",
  "created_at": "2026-08-30T12:00:00Z",
  "debounce": "1m0s"
}
```

The object carries no tenant identifier, because these endpoints serve one tenant. A receiver that has never been delivered to, and one that has never failed, reports the zero timestamp for the corresponding field.

#### Receiver URL policy (SSRF)

The registry originates the delivery request, so it validates `url` at registration and re-checks it at delivery.

- By default, the registry requires the `https` scheme.
- It rejects a URL that resolves to a loopback, link-local, or private address, for example `127.0.0.0/8`, `::1`, `169.254.0.0/16`, and the RFC 1918 ranges.
- It does not follow a redirect to such a target.
- A rejected target returns `registry.invalid_argument` with a message naming the disallowed host.

A deployment whose receiver is legitimately internal, such as an in-cluster relay, lists the permitted hosts or CIDRs in the `PODIUM_WEBHOOK_ALLOWED_TARGETS` environment variable of the registry process. The validation consults that allowlist. [Allowing internal receivers](../deployment/operations/outbound-webhooks#allowing-internal-receivers) gives the entry format.

#### Debounce and batch delivery

The optional `debounce` field is a duration string, for example `"30s"`.

- A receiver with `debounce` unset receives one delivery per matched event.
- A receiver with `debounce` set holds the events it matches in a trailing window that opens on the first matched event. It deduplicates them by event type and key, and on window expiry delivers them as one batch.

| Event | Deduplication key |
|:--|:--|
| `artifact.published`, `artifact.deprecated` | The layer ID and the artifact ID, so the events of two layers' copies of one ID stay apart. |
| `layer.ingested`, `layer.history_rewritten` | The layer ID. |
| `domain.published` | The domain path. |

The window closes one `debounce` after the time its first event was recorded. The registry computes it from stored deliveries, so every replica sees the same window, and a registry stop or crash neither closes it early nor drops it: any replica running at the close time sends the batch. Within a pair of event type and key, the batch carries the body of the latest event in the position of the earliest. `window.start` is the time the first event was recorded, and `window.end` and `timestamp` are the time the batch was formed.

The registry delivers the batch directly to that one receiver and signs it with the receiver's HMAC secret. The batch has its own `X-Podium-Delivery-Id`, and its retries resend the same envelope, with the same retry, backoff, concurrency limit, and signing as a single-event delivery.

The batch delivery body is an envelope:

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

Each element of `events` is the complete single-event body, carrying the same `event`, `trace_id`, `timestamp`, `actor`, and `data` fields as the single-event schema above. The top-level `trace_id` identifies the batch delivery, and each element's `trace_id` identifies its coalesced event. The batch body is additive and scoped to receivers that set `debounce`. The single-event body is unchanged for a receiver without a debounce window.

#### Triggering GitHub CI from a receiver (repository_dispatch relay)

A receiver cannot call GitHub's `repository_dispatch` endpoint directly. The registry signs each delivery with the receiver's HMAC secret (the `secret` above), and that signed body differs from the body the GitHub dispatch endpoint accepts. A relay that verifies the HMAC and then calls the dispatch endpoint bridges the two. [Triggering CI from a webhook](../deployment/operations/outbound-webhooks#triggering-ci-from-a-webhook-repository_dispatch-relay) gives the relay steps, and [Publishing marketplace repositories](../deployment/content/publishing) gives the worked patterns.

Set the receiver's `debounce` field to coalesce a burst of `layer.ingested` events into one batch delivery and one CI dispatch.

---

## Subscriptions (SDK)

The SDKs expose `client.subscribe(events)` for in-process consumers that do not run their own webhook receiver. The wire endpoint is the `/v1/events` streaming endpoint. The iteration ends when the connection ends, and the SDKs do not reconnect: a consumer resumes by calling `subscribe` again with `after` set to the `id` of the last event it received, as [Resuming a stream](#resuming-a-stream) describes. The stream applies the caller's layer visibility, as the [Events stream](#events-stream) section describes.

Typical consumers are sync watchers, downstream rebuild triggers, and eval pipelines reacting to new artifact versions.

---

## SCIM provisioning

A SCIM 2.0 receiver that the configured identity provider pushes Users and Groups to.

```
/scim/v2/
```

**Availability.** The route is mounted only when `PODIUM_SCIM_TOKENS` lists a bearer token, as [Configuration](configuration#identity) states. [Groups](../deployment/identity/groups) describes the receiver.

**Notes.**

- Under the identity providers that verify the caller's credential, the visibility evaluator resolves `groups:` filters against the membership this endpoint records.
- Under `trusted-headers`, a `groups:` filter matches the `X-Podium-User-Groups` value alone. The receiver keeps recording what the identity provider pushes.

---

## Metrics

A Prometheus scrape endpoint.

```
GET /metrics
```

**Availability.** Mounted by default on a loopback bind with no declared fronting proxy (`trusted-headers`, `external`, or `PODIUM_TRUSTED_PROXY_SECRET`). `PODIUM_METRICS=false` removes the endpoint and the per-request recording. On a non-loopback bind the main listener serves it only when `PODIUM_METRICS_TOKEN` is set, and `PODIUM_METRICS_ADDR` moves it to a separate listener. See [Protect the metrics endpoint](../deployment/operations/observability#protect-the-metrics-endpoint) and [Metrics](../deployment/operations/observability#metrics) for what the registry records.

**Authorization.** When `PODIUM_METRICS_TOKEN` is set, `Authorization: Bearer <token>`.

**Errors.** `403 auth.forbidden` when a token is set and the request does not carry it.

---

## Health

### `/healthz`

A liveness signal.

```
GET /healthz
```

**Response.** `{ "mode": "ready" | "read_only" | "public" }`. A `200` status conveys liveness.

| `mode` | Meaning |
|:--|:--|
| `ready` | The default serving state. |
| `read_only` | The registry has fallen back to a read replica. |
| `public` | The registry runs in public mode. |

The body carries no readiness boolean and no `read_only` field. Read-only is signaled by the `X-Podium-Read-Only` response header.

### `/readyz`

Reports readiness for load-balancer rotation.

```
GET /readyz
```

**Response.** `{ "mode": "ready" | "read_only" | "degraded" | "not_ready", "replication_lag_seconds": <n>, "degraded": ["object_store"] }`.

Each request runs two probes concurrently: a read of the metadata store, and, when an object store is configured, a read of an object that need not exist. Each probe has its own deadline of 2 seconds. A probe that returns an error, or that has not answered when the deadline passes, has failed, so the endpoint answers within about 2 seconds whatever a dependency does. A probe runs at most once at a time: a request that arrives while a probe is still running waits for that run until its own deadline rather than starting another, so a dependency that never answers holds one connection however often the endpoint is checked. The first row of the table below that applies selects the mode.

| `mode` | Status | Condition | Meaning |
|:--|:--|:--|:--|
| `not_ready` | `503` | The registry is draining for a stop, or the metadata-store probe failed. | The registry is leaving rotation, or cannot answer catalog requests, and a load balancer takes it out of rotation. |
| `read_only` | `200` | The registry is in [read-only mode](#read-only-mode). | The registry stays in rotation to serve reads and refuses writes. |
| `degraded` | `200` | The object-store probe failed. | The registry stays in rotation. Searches, full loads of artifacts whose bundled resources are all inline and whose manifest document is within the 256 KiB inline cutoff, HEAD revalidations, and conditional GETs whose `If-None-Match` matches succeed. A load that needs object storage fails with `registry.unavailable`. |
| `ready` | `200` | Otherwise. | The registry stays in rotation. |

After its first stop signal, the registry answers `not_ready` with `503` for `PODIUM_SHUTDOWN_DRAIN_DELAY` ahead of every probe result. It runs no probe and no replication-lag read then, so the body carries `replication_lag_seconds: 0` and no `degraded` member. It keeps serving every other request and sends `Connection: close` on each response, so a load balancer takes it out of rotation before it stops accepting connections. `/healthz` answers as before during the delay. [Shutdown](configuration#shutdown) describes the stop.

`replication_lag_seconds` is the observed replication lag, `0` with no read replica. `degraded` names each failed dependency that the registry serves through. `object_store` is the only such dependency. The list appears in every mode, so a `read_only` or `not_ready` body names a failed object store as well, and the body carries no `degraded` member when the object-store probe succeeded or no object store is configured.

The endpoint probes no other dependency. A failure of the vector backend, the embedding provider, the identity provider, an audit destination, an outbound webhook receiver, or a Git provider leaves the mode unchanged.

A replica whose own path to the object store fails while other replicas reach it also reports `degraded` and stays in rotation, and it refuses the loads that need object storage. The registry cannot tell that case from an outage of the shared object store, which fails every replica at once. A load balancer that matches the response body can take a `degraded` replica out of rotation.

Give the health check of a load balancer or a Kubernetes readiness probe a timeout above 2 seconds. A failing object-store probe can take the whole deadline, because the S3 client retries a refused connection and an object store that stops answering never replies, so a shorter timeout gives up on the request and every replica leaves rotation together. The Helm chart's readiness probe allows 3 seconds.

---

## Cache modes

`PODIUM_CACHE_MODE` on the consumer side controls behavior when the registry is unreachable:

| Mode | Behavior |
|:--|:--|
| `always-revalidate` | Fresh calls return `{status: "offline", served_from_cache: true}` alongside cached results. With no cache, the call returns the structured error `network.registry_unreachable`. |
| `offline-first` | No error; serve cached results silently. |
| `offline-only` | Never contact the registry; structured error if cache miss. |

Hosts can surface the offline status to the agent so it can adjust behavior, for example by warning the user about staleness.

---

## Read-only mode

When the Postgres primary becomes unreachable but a read replica is up, the registry falls back to read-only mode. Read endpoints continue to serve from the replica. Write endpoints (ingest webhooks, layer admin operations, admin grants, and tenant management) are rejected with `registry.read_only`.

Read responses carry two headers:

- `X-Podium-Read-Only: true`
- `X-Podium-Read-Only-Lag-Seconds: <n>`: observed replication lag.

[Read-only mode](../deployment/operations/capacity#read-only-mode) describes the fallback, and [Configuration](configuration#read-only-mode) lists the probe settings.
