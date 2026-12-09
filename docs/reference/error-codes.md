---
title: Error codes
nav_order: 4
description: The structured error envelope that Podium returns on failure, and the catalog of error codes by namespace.
---

# Error codes

This page lists the error codes that the registry, the MCP server, `podium sync`, the CLI, and the language SDKs return. Use it to look up what a code means, where it comes from, and what to do about it. Codes are grouped by namespace. [Troubleshooting](../deployment/operations/troubleshooting) indexes the same failures by symptom.

---

## Error envelope

Every Podium error is a structured envelope:

```json
{
  "code": "auth.untrusted_runtime",
  "message": "Runtime 'managed-runtime-x' is not registered with the registry.",
  "details": { "runtime_iss": "managed-runtime-x" },
  "retryable": false,
  "suggested_action": "Add the runtime's signing key with 'podium admin runtime register --keys-file', then restart the registry."
}
```

| Field | Meaning |
|:--|:--|
| `code` | Namespaced identifier. See the catalog below. |
| `message` | Human-readable summary. |
| `details` | Per-code structured context (caller, layer, artifact, etc.). |
| `retryable` | Whether retrying the same call may succeed. |
| `suggested_action` | A concrete next step where one applies. |
| `trace_id` | Present on a failure inside the registry. The trace ID under which the registry log records the underlying error. |

### Failures inside the registry

A request that fails because a dependency of the registry failed, such as the metadata store, its database driver, the object store, the vector backend, the embedding provider, the signing provider, or the identity provider, is answered with a `5xx` status and a fixed message for its code. The message names no host, port, schema, table, or statement. The envelope carries `trace_id`, and the registry log records the underlying error on a line that carries the same value:

```json
{
  "code": "registry.unavailable",
  "message": "The registry could not complete the request because of an internal failure.",
  "retryable": true,
  "suggested_action": "Retry the request; if the condition persists, check the registry's health endpoint and logs.",
  "trace_id": "4bf92f3577b34da6a3ce929d0e0e4736"
}
```

```text
registry: GET "/v1/search_artifacts": registry.unavailable (trace_id=4bf92f3577b34da6a3ce929d0e0e4736): "<underlying error>"
```

The log line quotes the underlying error, so an error whose text holds a newline stays on one line.

To find the cause of a reported failure, search the registry log for its `trace_id`. The value is the request's trace ID, which the registry takes from the request's `traceparent` or `X-Podium-Trace-Id` header when one is valid, as described in [Trace ID header](http-api#trace-id-header), and generates otherwise. A caller that sends the same header on several requests gets the same `trace_id` for each, so a `trace_id` is not unique to one request, and a search of the log can return lines of several requests. The same rule applies to each `error` item of an `artifacts:batchLoad` response, whose `trace_id` is the trace ID of the batch request. A `4xx` envelope describes the request it refuses and carries no `trace_id`.

The rule covers successful responses as well. An entry of a layer reingest's `rejected` or `embedding_failures`, and an entry of a re-embed's `failed`, that reports a failure inside the registry carries a fixed `reason` for the kind of failure, and the response carries the `trace_id` under which the registry log records the underlying errors. [Reingest](http-api#reingest) and [Reembed](http-api#reembed) list the fields. A `reason` about the layer's own content, such as a lint, validation, or attestation refusal, is returned as it is.

The envelope reaches each consumer as follows:

- A harness that consumes Podium through the MCP server receives the code as an MCP error payload, mapped per the MCP specification. The payload carries the registry's `trace_id` when the registry set one.
- An SDK client raises a typed exception whose message and details mirror the envelope.

For `registry.client_version_unsupported`, the MCP server's tool error carries the upgrade message alone as its text, so the host shows the notice, and the payload keeps the envelope.

A failed `resources/list` or `resources/read` request to the MCP server is answered with a JSON-RPC error in place of a result, because an MCP resource result has no member that marks a failure. The error carries:

- `code`: `-32002` (resource not found) for `registry.not_found`, `-32602` (invalid parameters) for `registry.invalid_argument`, which the MCP server also returns for parameters that do not decode and for a URI that is neither `podium://artifact/<id>` nor `podium://artifact/<id>@layer:<layer-ref>`, and `-32603` (internal error) for every other code.
- `message`: the envelope's `message`, with control characters removed, invalid UTF-8 replaced, and at most 1024 code points kept, or the code when nothing is left. For `registry.client_version_unsupported` this is the upgrade message.
- `data`: the envelope, with `code`, `message`, `details`, `retryable`, `suggested_action`, and `trace_id` when the registry set one. A refused `resources/read` also carries the attestation notices in `data.attestation_warning`.

A failure with no Podium code, such as a registry response the MCP server cannot decode or an HTTP error page in place of an envelope, is answered with `-32603`, its text rendered the same way as `message`, and no `data`. A refused `resources/read` of that kind still carries `data`, holding only `attestation_warning`, when the attestation notices apply.

A resource request or a meta-tool call whose device-code credential the identity provider refuses to issue, because it refuses the device authorization or the refresh or the device code expires before the user approves the sign-in, is answered with `auth.token_expired`, because the remedy is to sign in again; the registry is not contacted. The refusal is not a degraded network, so `load_artifact` does not fall back to its cache, and `load_domain`, `search_domains`, and `search_artifacts` return the error rather than an offline result. A refusal is an OAuth error answer whose code refuses the request, such as `access_denied`, `invalid_grant`, or `invalid_client`. An identity provider that the MCP server cannot reach, that does not answer before the deadline, or that answers without refusing, with a `5xx`, `408`, or `429` status, a `temporarily_unavailable` or `server_error` code, or a page that holds no OAuth error such as a proxy's, is treated as an unreachable registry: `load_artifact` falls back to its cache, the discovery tools return the offline result, and a resource request fails with `network.registry_unreachable`.

---

## Namespaces

| Namespace | What it covers |
|:--|:--|
| `auth.*` | Identity provider, token validation, runtime trust. |
| `config.*` | Config-file resolution and validation at process startup. |
| `domain.*` | Domain lookup and discovery. |
| `ingest.*` | Webhook receipt, lint, immutability, freeze windows. |
| `materialize.*` | Signature verification, runtime requirements, sandbox profile. |
| `mcp.*` | MCP protocol-level mismatches. |
| `network.*` | Registry reachability from the consumer side. |
| `quota.*` | Per-tenant limits (storage, QPS, materialization rate, audit volume, layer count, artifact count). |
| `registry.*` | Registry-wide operational states. |
| `visibility.*` | Caller visibility and scope enforcement on a load. |

---

## Catalog

### auth.*

| Code | When |
|:--|:--|
| `auth.untrusted_runtime` | An `injected-session-token` JWT was signed by a runtime whose signing key is absent from the registry's trusted key set. The deployment adds the key to the file named by `PODIUM_RUNTIME_KEYS_PATH` and restarts the registry. |
| `auth.untrusted_token` | An `oidc-jwt` token failed signature, `iss`, or `aud` validation against the accepted issuers and the issuer JWKS, in either accepted credential location. `details.token_iss` carries the rejected token's issuer. Correct a gateway-forwarded token at the gateway. Re-establish a browser session by signing in again. |
| `auth.tenant_unknown` | A verified `oidc-jwt` token's `org_id` names no provisioned tenant on a multi-tenant registry. `details.token_org_id` carries the unresolved organization. |
| `auth.token_expired` | The OAuth access token, or the injected or forwarded JWT, has passed its `exp`. The MCP server also returns it for a meta-tool call, a `resources/list`, or a `resources/read` whose device-code credential the identity provider refuses to issue, for example because it refuses the sign-in. The recovery depends on the provider; see [auth.token_expired recovery](#authtoken_expired-recovery). |
| `auth.forbidden` | The caller is not authorized for the operation. The code covers several authorization rules, listed in [auth.forbidden arms](#authforbidden-arms). |
| `auth.csrf_invalid` | Refused with `403`. Either a state-changing request carried cross-site browser-origin evidence, or a browser sign-in callback's single-use pre-authorization transaction is absent, expired, or carries a different `state`. The first case is refused before the handler runs, whatever credential authenticated the request. The [browser-origin gate](http-api#browser-origin-gate) states each predicate. |
| `auth.exchange_failed` | Refused with `502`. A browser sign-in callback's authorization-code exchange was answered and refused by the identity provider, for example with an `invalid_grant` response or because of a wrong client credential. The failure is permanent for that request, so the envelope carries `retryable: false`. An identity provider the registry could not reach, or whose token endpoint answered with a `5xx`, returns `registry.unavailable` instead. |

#### auth.token_expired recovery

| Provider | Recovery |
|:--|:--|
| `oauth-device-code` (MCP server) | The MCP server triggers a token refresh. |
| `oauth-device-code` (SDK client) | The SDK client runs its login again, because the SDK does not refresh tokens. |
| `injected-session-token` | The runtime refreshes the token. |
| `oidc-jwt` | A gateway forwards a new token. A browser session is renewed by signing in again. |

#### auth.forbidden arms

| Arm | Trigger | `details.constraint` |
|:--|:--|:--|
| Admin-only operation | A caller without the admin role attempts an admin-only operation. This includes a receiver CRUD call (`/v1/webhooks`) by a caller without the per-tenant admin role. | none |
| Operator token | A re-embed, overlap rebuild, layer write, or erasure request to a public-mode registry that does not carry `PODIUM_OPERATOR_TOKEN` in the `X-Podium-Operator-Token` header, or any such request while the registry has no token configured. The [operator token rule](http-api#operator-token-in-public-mode) governs the layer writes and erasure. | none |
| Layer write | A layer write that the [layer write authorization rule](http-api#layer-write-authorization) authorizes on neither arm. That is an admin-defined layer written by a caller without the per-tenant admin role, or a user-defined layer written by a caller who is neither its stored owner nor a tenant admin. A caller who resolves no subject is included. | none |
| Local source | A registration, a filesystem-path patch, a restore, or a reingest of a layer that names a filesystem path on the registry host, by a caller without the per-tenant admin role. The [local-source authorization rule](http-api#local-source-authorization) governs it. | `"local_source"` |
| Admin-only fields | A registration that asserts `owner`, `public`, `organization`, `groups`, or `users`, by a caller without the per-tenant admin role. These fields are read on a tenant admin's registration alone. | `"admin_only_fields"` |
| Metrics token | A `/metrics` request that does not carry `PODIUM_METRICS_TOKEN` as an `Authorization: Bearer` credential, on a registry that sets the token. [Protect the metrics endpoint](../deployment/operations/observability#protect-the-metrics-endpoint) gives the rule. | none |

Notes on the layer arms:

- **Deployments without authentication.** The layer write, local-source, and admin-only-fields arms apply on a registry that configures an identity provider. A registry started with no identity provider configured authenticates no caller. It admits every caller on the admin arm, so these arms refuse nothing there. A registry started in public mode authenticates no caller either, and it refuses a layer write without the operator token on the operator token arm before it reads the request body or any stored layer. That refusal precedes the local-source, admin-only-fields, `url_credential`, not-found, and malformed-body refusals. A layer write that carries the token is admitted as a tenant admin's is.
- **Local-source triggers.** A request reaches the local-source arm in three ways: a `local` `source_type`, a `local_path` carried outside a `git` source, or a `repo` string that resolves to the Git file transport. The refusal names no filesystem path.
- **Local source and `ingest.source_unreachable`.** `ingest.source_unreachable` reports a source the registry tried to read and could not. The local-source arm reports a read the registry refused to attempt for that caller.
- **Admin-only field assertion.** A field is asserted by its value rather than by its presence. `public` or `organization` carrying false, an empty `groups` or `users`, an empty `owner`, and an `owner` naming the caller's own verified subject assert nothing. The refusal names the asserted fields in its message.
- **Registration class.** The registration class field is resolved rather than refused. A registration that asserts none of the admin-only fields is stored as a user-defined layer owned by the caller.
- **Evaluation order.** The registry evaluates the layer write arm first, then the local-source arm, then the admin-only-fields arm. A registration the layer write rule refuses carries a bare `auth.forbidden` with no `details.constraint`. A registration also on the local-source arm carries `details.constraint: "local_source"`. `admin_only_fields` is returned only where neither earlier rule refuses.

### config.*

A refusal whose cause is the identity provider or public mode names the setting that holds the value, in the form `podium config show --server` prints a source: `PODIUM_IDENTITY_PROVIDER` or `PODIUM_PUBLIC_MODE`, or `registry.yaml:identity_provider.type` or `registry.yaml:public_mode` when the file set it. The rows below name the variables, and each applies to the `registry.yaml` key the same way. This covers `config.identity_provider_unverified`, `config.multitenant_no_verifier`, `config.public_bind_refused` for `external`, `config.web_ui_auth_unconfigured`, `config.invalid_issuer_scheme`, `config.oidc_jwt_audience_unset`, `config.injected_token_audience_unset`, `config.runtime_keys_unavailable`, and the cause that `config.identity_provider_removed` states. `config.invalid_issuer_scheme` also names `registry.yaml:identity_provider.issuer` in place of `PODIUM_OAUTH_ISSUER` when the file set the issuer, and the audience refusals name both `PODIUM_OAUTH_AUDIENCE` and `registry.yaml:identity_provider.audience` as the settings that supply an audience.

| Code | When |
|:--|:--|
| `config.no_registry` | `defaults.registry` is unset across every config scope, and no `--registry` flag or `PODIUM_REGISTRY` env var is set. |
| `config.public_mode_with_idp` | Both `--public-mode` (or `PODIUM_PUBLIC_MODE`) and `PODIUM_IDENTITY_PROVIDER` are set. The two are mutually exclusive. |
| `config.public_bind_refused` | A registry that authenticates no caller, because it runs in public mode, configures no identity provider, or sets `PODIUM_IDENTITY_PROVIDER=external`, was given a non-loopback bind address without `--allow-public-bind` (`PODIUM_ALLOW_PUBLIC_BIND`). The message names the address. Such a registry binds `127.0.0.1` unless the operator opts into a non-loopback bind. |
| `config.web_ui_public_bind_refused` | The web UI was enabled on a non-loopback bind, and either `--web-ui-allow-public-bind` or a configured identity provider is missing. Under a provider the registry verifies, a UI reachable beyond the loopback interface resolves each caller's identity and filters what it serves by that identity. `external` counts as a configured provider for this check although it resolves no caller, because the registry already refuses it on a non-loopback bind with `config.public_bind_refused` unless `--allow-public-bind` is set. |
| `config.web_ui_auth_unconfigured` | The browser flow (`--web-ui-auth` / `PODIUM_WEB_UI_AUTH`) was enabled on a configuration that fails one of its requirements. The message names the failed requirement. See [config.web_ui_auth_unconfigured requirements](#configweb_ui_auth_unconfigured-requirements). |
| `config.invalid_issuer_scheme` | `PODIUM_IDENTITY_PROVIDER=oidc-jwt` was given a non-`https` `PODIUM_OAUTH_ISSUER`. The registry fetches the discovery document and JWKS over this URL, so it must be `https`. |
| `config.oidc_jwt_audience_unset` | `PODIUM_IDENTITY_PROVIDER=oidc-jwt` with `PODIUM_OAUTH_AUDIENCE` resolving to no audience, because it is unset, empty, or blank after each entry is trimmed. The required `aud` claim cannot be verified. |
| `config.injected_token_audience_unset` | `PODIUM_IDENTITY_PROVIDER=injected-session-token` with `PODIUM_OAUTH_AUDIENCE` resolving to no audience, because it is unset, empty, or blank after each entry is trimmed. The variable must name at least one audience this registry answers to, so the required `aud` claim is verified on every token. |
| `config.runtime_keys_unavailable` | `PODIUM_IDENTITY_PROVIDER=injected-session-token` with no trusted runtime signing key: `PODIUM_RUNTIME_KEYS_PATH` is unset or names a file with no key. Also raised under any provider when the named file cannot be read or parsed, and when a record names an algorithm outside `RS256`, `RS384`, `RS512`, `ES256`, `ES384`, `ES512`, `EdDSA`, and `ML-DSA-87` or holds a key below the minimum for its algorithm, such as an RSA key under 2048 bits or an ECDSA key on another curve than its algorithm names. The message names the record's issuer and the remedy. |
| `config.unknown_harness` | `PODIUM_HARNESS` (or `--harness`) names a harness with no registered adapter. |
| `config.attestation_policy_unavailable` | A consumer cannot load its consumer trust policy: a policy file that a source names cannot be read or is invalid, a `sync.yaml` that cannot be read, does not parse, or holds a YAML anchor or alias, a `sync.yaml` whose `defaults.attestation` block does not decode, a trusted root that the policy names cannot be loaded, or `PODIUM_ATTESTATION_POLICY` names no mode. The consumer refuses to start, `podium sync`, `podium verify`, and a `podium sync override` that re-materializes exit with status 2 before any request, and the Python client's constructor raises it, also for a certificate signer on an instance without a transparency log or without the `podium-sdk[attest]` extra. In each `podium-mcp` load result it is also the warning text of a failed account lookup (`user_home`), of a machine file that fails its ownership check (`machine_file`), and of an ancestor's or another user's workspace `sync.yaml` that does not parse (`workspace_file`). See [Consumer attestation policy](../signing-and-attestation/consumers/attestation-policy#start-refusals-of-podium-mcp). |
| `config.crypto_profile_violation` | Under `PODIUM_CRYPTO_PROFILE=cnsa2`, the process's own configuration uses cryptography that the profile refuses on a surface that `PODIUM_CRYPTO_EXCEPTIONS` does not name, such as an Ed25519 signing, `verify:`, or anchor key, a runtime key outside the profile, a configured trust policy signer, a declared layer fetched over SSH, `sslmode=prefer` or `allow`, a client certificate key, an Ed25519 key in the verification key set of `podium-mcp`, or a signer of a consumer's attestation policy files. The registry and `podium-mcp` refuse to start, `podium sync`, `podium verify`, and `podium sign` exit 2, and the message lists every violation with its surface, the setting or file that holds it, and the entry that admits it. Change each use to a CNSA 2.0 algorithm, or add the named entries. See [Cryptography profile](configuration#cryptography-profile). |
| `config.invalid` | A `sync.yaml` marketplace or workspace target is malformed, `podium-mcp` was started without `PODIUM_MATERIALIZE_ROOT` or with an unsupported signature provider, or the registry was started with `PODIUM_LINT_SEMANTIC_OVERLAP=on` and no embedding source, with a stale JWKS grace that is not an integer from 0 to 86400, with `PODIUM_EXPECTED_ORGANIZATION` set on a multi-tenant registry, with `PODIUM_SCIM_MAX_BODY_BYTES` or `PODIUM_REQUEST_MAX_BODY_BYTES` set to a value that is not a positive integer, with `PODIUM_SHUTDOWN_TIMEOUT` set to a value that is not a duration of at least `1s`, with an invalid client version setting, or with a layer ID that breaks the layer ID rule. See [config.invalid causes](#configinvalid-causes). |
| `config.trusted_headers_public_bind` | `trusted-headers` on a single-tenant registry bound to a non-loopback address without `PODIUM_TRUSTED_PROXY_SECRET` or `--allow-public-bind`. |
| `config.trusted_headers_multitenant_no_secret` | `trusted-headers` on a multi-tenant registry without `PODIUM_TRUSTED_PROXY_SECRET`, which is required on every request regardless of bind. |
| `config.invalid_scim_tokens` | A multi-tenant registry's `PODIUM_SCIM_TOKENS` carries an entry without an organization, an entry whose token is shorter than 16 characters, or one token listed for two organizations. Each entry takes the form `<org>=<token>`. The message names the entry by its position and does not repeat the token. See [Tokens on a multi-tenant registry](../deployment/identity/groups#tokens-on-a-multi-tenant-registry). |
| `config.multitenant_no_verifier` | A registry started with `PODIUM_MULTI_TENANT` has no request-time identity verifier to select each request's tenant. This happens when it configures no identity provider, sets `PODIUM_IDENTITY_PROVIDER` or `identity_provider.type` to `external`, or runs in public mode with no identity provider. The message names the setting that holds the provider value (`PODIUM_IDENTITY_PROVIDER`, or `registry.yaml:identity_provider.type` when the file set it) and the providers the registry verifies: `injected-session-token`, `oidc-jwt`, and `trusted-headers`. A configuration that `config.public_mode_with_idp`, `config.public_bind_refused`, `config.web_ui_public_bind_refused`, or `config.web_ui_auth_unconfigured` also refuses fails with that code instead. |
| `config.identity_provider_removed` | A registry whose metadata store records that an earlier start ran with a request-time identity verifier was started without one: with no identity provider, with `PODIUM_IDENTITY_PROVIDER=external`, or in public mode. Such a start would show every restricted layer to every caller. Restore the identity provider, or acknowledge the removal for one start with `--allow-identity-provider-removal` (`PODIUM_ALLOW_IDENTITY_PROVIDER_REMOVAL=true`). [Removing an identity provider](../deployment/identity/#removing-an-identity-provider) describes the record. |
| `config.layer_keys_migration_required` | A start found a part of the per-layer key migrations that must change a key, an index, vectors, or rows, including a pgvector or sqlite-vec table that still holds its earlier key although the `vector-keys-1` records exist, on a store other than the SQLite store in the directory of the signing key file. The start exits before it serves or ingests and writes nothing. Its message names `podium-server layer-keys migrate`, which [Rollback floor for per-layer keys](../deployment/operations/upgrade-notes#rollback-floor-for-per-layer-keys) runs before the start. The same code refuses a tenant creation on Postgres that would have to run the tenant's `vector-keys-1` part over an org schema that holds stored versions; the creation writes no tenant. `POST /v1/admin/tenants` answers it with `409` and `retryable: false`, and `podium admin migrate-to-standard` prints it on standard error and exits non-zero. Each message names `podium-server layer-keys migrate`, after which the creation succeeds. |
| `config.vector_store_unavailable` | A start or `layer-keys migrate` could not open or read a database where the key migration `vector-keys-1` looks for a pgvector or sqlite-vec table, while a part of `vector-keys-1` has no record. The run writes nothing, and the message names the database, the variable that locates it, and the table. Make the database reachable, or correct or unset the variable, such as `PODIUM_PGVECTOR_DSN`, when the deployment keeps no vector table there. Once every part is recorded, a run skips such a database and the start serves with BM25 search. |
| `config.store_from_newer_release` | An open of the metadata store, by a start or by a command such as `layer-keys migrate`, `sign-stored-rows`, or `podium admin migrate-to-standard`, found a rollback floor record above the build's floor level, or one whose version does not parse, before it applied the schema. A start, `layer-keys migrate`, or `podium admin migrate-to-standard` on its target also found that the store records a key migration this build does not know. Either way a newer release has written the store. The refusal writes nothing, and its message names the floor or the record and the restore of the backup taken before that upgrade. |
| `config.identity_provider_unverified` | `PODIUM_IDENTITY_PROVIDER` or `identity_provider.type` names a provider the registry does not verify at request time, which would resolve every caller as anonymous-public. This covers `oauth-device-code`, a registered provider with no request-time verifier, and a value that names no provider at all, such as a mistyped `oidc-jwy`. The message names the value, the setting that holds it (`PODIUM_IDENTITY_PROVIDER`, or `registry.yaml:identity_provider.type` when the file set it), and the providers the registry verifies, and it offers `external` for a registry that authentication in front of it protects. For a value that names no provider, the registry reports this code ahead of the other identity and bind checks. |
| `config.scope_preview_disabled` | `GET /v1/scope/preview` reached a tenant whose `expose_scope_preview` gate is `false`. Returned as `403`. |
| `config.not_found` | The named `sync.yaml` was not found at the given path. |
| `config.invalid_layer_trust` | A layer declared in `registry.yaml` carries a trust policy that breaks a [policy rule](../signing-and-attestation/registry/trust-policy#policy-rules), or a requirement or signer key the policy does not define, or `PODIUM_LAYER_TRUST_DEFAULT` holds a value other than `none`, `warn`, or `require`, or the [tenant trust floor](../signing-and-attestation/registry/tenant-floor) setting `PODIUM_LAYER_TRUST_FLOOR_FILE` or `trust_floor` cannot be read or parsed or breaks a floor rule, or either floor setting is set on a multi-tenant registry. The registry refuses to start, and the message names the layer and the rule or the setting. |
| `config.invalid_sign_mode` | `PODIUM_SIGN` (or `--sign`) carried a value other than `registry-key` or `none`. An unset variable means `registry-key`. |
| `config.layer_path_ambiguous` | A `--layer-path` root sets `multi_layer: true` in `.registry-config` while manifest files are also present at the top level, so the mode cannot be resolved. |
| `config.server_version_too_old` | The merged defaults or the active profile pin a `min_server_version` above the running binary. Upgrade Podium to run that profile. |
| `config.invalid_min_version` | A `min_server_version` pin (or the binary version) is not a comparable semver. |
| `config.signature_provider_unavailable` | The selected signature provider has no verification or signing material. The message names each source tried. Supply the material, or set `PODIUM_VERIFY_SIGNATURES=never` against a registry that does not sign. See [config.signature_provider_unavailable causes](#configsignature_provider_unavailable-causes). |
| `config.scim_store_unavailable` | `PODIUM_SCIM_STORE_PATH` names a SCIM directory file of an earlier release that the start cannot import. The message names the path and the cause. Fix the file or its permissions, or move it aside and unset the variable. See [config.scim_store_unavailable causes](#configscim_store_unavailable-causes). |
| `config.scim_name_fold_collision` | Not a start refusal. The start recomputed the case-folded SCIM `userName` forms under the running release's Unicode version, which differs from the one the store recorded, and two users of one tenant fold to one form. The start logs the code with the tenant and each user, keeps that tenant's stored forms, and serves. Each SCIM user creation and `userName` change in that tenant answers HTTP 503 with this code at the start of its `detail`; every other write applies. Delete one of the users with `podium admin scim users --org <org> --delete <id>`, which releases the hold without a restart. |
| `config.audit_sink_unavailable` | The registry, `sign-stored-rows`, or `podium-mcp` cannot use its audit configuration, whatever the `PODIUM_AUDIT_ANCHOR_INTERVAL_SECONDS` setting. Fix the variable the message names. See [config.audit_sink_unavailable causes](#configaudit_sink_unavailable-causes). |
| `config.audit_anchor_key_unavailable` | Audit anchoring is on and the anchor key file at `PODIUM_AUDIT_SIGNING_KEY_PATH` is unusable. The message names the key file. Restore the file, or move it aside so the registry generates a new keypair. See [config.audit_anchor_key_unavailable causes](#configaudit_anchor_key_unavailable-causes). |
| `config.audit_anchor_key_shared` | Under the same anchoring conditions as `config.audit_anchor_key_unavailable`, and while registry signing is on (`PODIUM_SIGN` or `podium serve --sign` resolves to `registry-key`), the anchor public key equals the `public:` key or a `verify:` key of the `PODIUM_SIGN_KEY_PATH` file, for keys of either algorithm. The message names the shared `key_id` and both key paths. When `PODIUM_AUDIT_SIGNING_KEY_PATH` and `PODIUM_SIGN_KEY_PATH` name the same file, directly or through a symbolic link, the registry refuses before it reads or generates either key, and the message names both paths in place of a `key_id`. Generate a separate keypair for `PODIUM_AUDIT_SIGNING_KEY_PATH`. |
| `config.filesystem_registry_unsupported` | `PODIUM_REGISTRY` names a filesystem path while the MCP server requires an `http://` or `https://` source. Use `podium sync` to consume a filesystem registry. |

#### config.web_ui_auth_unconfigured requirements

The browser flow requires every condition below:

- The web UI is enabled.
- `PODIUM_IDENTITY_PROVIDER` is `oidc-jwt`.
- Public mode is off.
- `PODIUM_WEB_UI_OAUTH_CLIENT_ID`, `PODIUM_WEB_UI_OAUTH_CLIENT_SECRET`, `PODIUM_WEB_UI_REDIRECT_URI`, `PODIUM_WEB_UI_OAUTH_AUTHORIZATION_ENDPOINT`, and `PODIUM_WEB_UI_OAUTH_TOKEN_ENDPOINT` are each non-empty.
- `PODIUM_WEB_UI_REDIRECT_URI` is an `https` URL, or an `http` URL whose host is a loopback address.

#### config.invalid causes

`podium sync --config` rejects these `sync.yaml` problems at config validation:

- A `kind: marketplace` target's harness set names a non-publish-target harness. `opencode` and `none` have no git-repo distribution.
- A `kind: marketplace` target has a malformed plugin glob.
- A `kind: marketplace` target has a workflow command that declares neither `run:` nor `sh:`, or declares both.
- A `kind: workspace` target carries a marketplace field.
- A `kind: marketplace` target carries a workspace scope field.
- A `kind: marketplace` target is combined with `--watch`.

The registry refuses to start with `config.invalid` when a `registry.yaml` layer's `id` breaks the [layer ID rule](../deployment/content/layers#layer-ids), and when a `--layer-path` directory, or a layer directory of a filesystem registry, derives no layer ID, derives the reserved ID `overlay`, or derives the same ID as another layer directory. A filesystem-source `podium sync` exits with status 2 and `config.invalid` on the same directories.

`podium-mcp` refuses to start with `config.invalid` when `PODIUM_MATERIALIZE_ROOT`, the `--materialize-root` flag, and the `materialize-root` config-file key are all unset or empty, before it opens its cache or its audit sink. An empty flag or key counts as unset. The message says the variable is required, gives the project directory and `none` as the two forms with an example of each, and links the [upgrade note](../deployment/operations/upgrade-notes#required-materialization-root-of-podium-mcp). Set the variable, the `--materialize-root` flag, or the `materialize-root` config-file key to the project directory, or to `none` for content-only loads. A value with leading or trailing whitespace, and a value that equals `none` when case is ignored but is not `none`, such as `NONE`, also refuse the start with `config.invalid`, and the message quotes the value and names the setting that supplied it: the variable, the flag, or the config-file key with the file's path.

The registry, `podium-mcp`, and every `podium` command but `podium version` return `config.invalid` at their start when `PODIUM_CRYPTO_PROFILE` is set to a value other than `default` or `cnsa2`, the empty string and white space included, and when a `PODIUM_CRYPTO_EXCEPTIONS` entry names no surface, has a level other than `:cnsa1`, puts `:cnsa1` on `signing` or `content-pin`, or names a surface that another entry names. The message names the variable or the entry and lists the surface names. A `podium` command exits with status 2.

`podium-mcp` also returns `config.invalid` at startup when `PODIUM_SIGNATURE_PROVIDER` names a value other than `registry-managed` or `noop`. This includes `sigstore-keyless`, which only `podium sign` and `podium verify` accept.

`podium sync`, `podium output release`, and `podium-mcp` return `config.invalid` at their start when `PODIUM_LOCK_STALE_AFTER` is set and is not a duration of at least `10s`, whatever the trust policy.

The registry refuses to start with `config.invalid` when `PODIUM_LINT_SEMANTIC_OVERLAP` is `on` and it has no embedding source: `PODIUM_EMBEDDING_PROVIDER` is the empty string or `none`, which `PODIUM_NO_EMBEDDINGS` also selects, and the vector backend does not embed text with its own hosted model. The message names `PODIUM_LINT_SEMANTIC_OVERLAP` and the configured `PODIUM_EMBEDDING_PROVIDER` value, such as `PODIUM_EMBEDDING_PROVIDER is "none"`. Set `PODIUM_EMBEDDING_PROVIDER`, select a self-embedding backend, or set `PODIUM_LINT_SEMANTIC_OVERLAP=off`.

The registry refuses to start with `config.invalid` when `PODIUM_OAUTH_JWKS_STALE_GRACE_SECONDS`, or the `registry.yaml` key `identity_provider.jwks_stale_grace_seconds`, is set to a value that is not an integer number of seconds from 0 to 86400, such as `60s`, `-1`, or `86401`. The refusal applies under every identity provider, and the message names the variable or the key and the value. `podium config show --server` reports the value marked `(invalid)` and prints the refusal as a warning. Set an integer, or unset the value to take the 300-second default ([Issuer outages](../deployment/identity/oidc/#issuer-outages)).

The registry refuses to start with `config.invalid` when `PODIUM_EXPECTED_ORGANIZATION`, or the `registry.yaml` key `identity_provider.expected_organization`, is set on a multi-tenant registry (`PODIUM_MULTI_TENANT`). A multi-tenant registry selects each request's tenant from the caller's organization, so one expected value has no meaning there. The message names the setting. Unset it, or unset `PODIUM_MULTI_TENANT` ([Organization visibility](../deployment/content/access-control#organization-visibility)).

The registry refuses to start with `config.invalid` when an integer or duration variable is set to a value that does not parse or lies outside its range, such as `abc` or `-1` for `PODIUM_MAX_USER_LAYERS`, and when a security setting such as `PODIUM_IDENTITY_PROVIDER` or `PODIUM_METRICS_TOKEN` is set to white space alone. The message names the variable, and `podium config show --server` prints the refusal as a warning. [Precedence](configuration#precedence) lists the security settings.

The registry refuses to start with `config.invalid` when `PODIUM_SCIM_MAX_BODY_BYTES` is set to a value that is not a positive integer, such as `0`, `-1`, or `1MiB`. The message names the variable and the value, and `podium config show --server` reports the value as invalid ([Configuration](configuration)).

The registry refuses to start with `config.invalid` when `PODIUM_REQUEST_MAX_BODY_BYTES` is set to a value that is not a positive integer, such as `0`, `-1`, or `4MiB`. The message names the variable and the value, and `podium config show --server` prints the value marked `(invalid)` with the same message as a warning ([Request bodies](configuration#request-bodies)).

The registry refuses to start with `config.invalid` when `PODIUM_SHUTDOWN_TIMEOUT` is set to a value that is not a duration of at least `1s`, such as `500ms` or `soon`, and when `PODIUM_SHUTDOWN_DRAIN_DELAY` is set to a value that is not a duration of `0s` or more, such as `-1s` or `soon`. The message names the variable and the value, and `podium config show --server` prints the value marked `(invalid)` with the same message as a warning.

The registry refuses to start with `config.invalid` on the client version settings, with a message that names the variable or the key ([Client versions](configuration#client-versions)): a `PODIUM_CLIENT_MIN_VERSIONS` entry without `=` or with an empty side, a client name other than `cli`, `mcp`, and `sdk`, a name listed twice, a version that is not a Semantic Versioning 2.0.0 version, a `client_min_versions` value that is not a string, an operator minimum lower than the registry's built-in minimum for that client (the message names both versions), and an upgrade message longer than 512 code points, not valid UTF-8, or holding a control character. The refusal does not quote the message.

The registry also refuses to start with `config.invalid` on the author attestation settings, with a message that names the instance and the file or the variable ([Configuration](configuration#author-attestation)):

- A trusted root file of a `sigstore.instances` entry, or the file `PODIUM_ATTESTATION_TRUSTED_ROOT_FILE` names, cannot be read or parsed, or holds more than one trusted root, as the output of `gh attestation trusted-root` does.
- A trusted root has a timestamp authority entry that begins with a CA certificate.
- The `PODIUM_ATTESTATION_TRUSTED_ROOT_FILE` root lists no transparency log or no certificate transparency log.
- A `sigstore.instances` entry has no name, an invalid or repeated name, the name `public-good`, or no `trusted_root`, a `github` entry sets `transparency_log` or `certificate_transparency` to `true`, an operator-defined entry omits `transparency_log` or sets either key to `true` while its trusted root lists no log of that kind, or an entry's `timestamp` is neither `optional` nor `required`.
- `sigstore.public_good` is not a mapping, holds a key other than `timestamp`, or sets `timestamp` to a value other than `optional` or `required`.
- `PODIUM_SIGSTORE_ROOT_REFRESH_TIMEOUT` is not a duration above zero, `PODIUM_SIGSTORE_ROOT_REFRESH` is not a duration of at least `1m` and at least the refresh deadline, or `PODIUM_SIGSTORE_ROOT_MAX_AGE` is not a duration of zero or more.

#### config.signature_provider_unavailable causes

| Process | When it refuses |
|:--|:--|
| `podium-mcp` | It refuses to start under a policy above `never` when the selected provider resolves no material. `noop` verifies nothing, so it always resolves none. `registry-managed` resolves none when `PODIUM_SIGNATURE_VERIFY_KEY` is unset and the key file at `PODIUM_SIGN_KEY_PATH` yields no usable public key, including a missing key path or file. It also resolves none when `PODIUM_SIGNATURE_VERIFY_KEY` is set to a non-empty value with an entry that is empty or does not decode. |
| Server-source `podium sync` | It resolves its key set by the same rules and refuses under `always` when none resolves. It exits 2 before any registry request. |
| Language SDKs | They resolve their key set by the same rules and refuse under `always` when none resolves. An SDK client fails at its one resolution before its first registry request. The Python SDK also refuses with this code, naming the `podium-sdk[verify]` extra, when the policy is `always` and the extra is not installed. Both SDKs also refuse with this code when a rule above `none` of their attestation policy names an ML-DSA-87 key-based signer and the runtime does not verify ML-DSA-87: the Python client at construction, and the TypeScript client when it loads the policy before its first registry request. The message names the runtime requirement, Node 24.15.0 or a later Node 24 release or Node 26 or later, or `cryptography` 48 or later built against OpenSSL 3.5 or later. |
| `podium sign` and `podium verify` | Under the `registry-managed` provider, they exit non-zero when the key their command needs does not resolve. |
| Registry start and `sign-stored-rows` | They refuse, naming the key file, when the file at `PODIUM_SIGN_KEY_PATH` has no `private:` or `public:` line, carries a line that does not decode, or has a `public:` line that is not the public half of its `private:` line. |
| `sign-stored-rows` only | It also refuses when the key file is absent with signing on, or when `--include-unsigned` is given with `--dry-run` or `--plan-digest` while signing is off. |

#### config.scim_store_unavailable causes

The registry raises this code under every identity provider, and whether or not `PODIUM_SCIM_TOKENS` mounts the receiver, when `PODIUM_SCIM_STORE_PATH` names a file and any of these holds:

- The path holds something other than a regular file, such as a directory.
- The file cannot be read, or it is non-empty and does not parse as the directory document.
- On a single-tenant registry, the file holds two users with one `id` and different `userName` values, or two groups with one `displayName`, so the import conflicts.
- The registry cannot rename the file to `<path>.imported.<time>`, or on a multi-tenant registry to `<path>.unimported.<time>`.

#### config.audit_sink_unavailable causes

Destination list and file causes:

- An empty element in the destination list.
- An element whose `scheme://` prefix is not `http`, `https`, `otlp+http`, or `otlp+https`.
- An element with one of those prefixes that does not parse as a URL, or whose URL names no host, as in `http://`.
- Two file destinations, or an element named twice.
- Userinfo in a destination URL.
- `stdout` in the list while `PODIUM_TRACING=stdout` also writes to standard output.
- A file destination that cannot be opened, or that can be opened but cannot be opened for appending. A file destination cannot be opened when the path is unset and the home directory cannot be resolved, when the file's parent directory cannot be created, or when an existing file at the path cannot be read. Either file cause refuses startup even when the file is the only destination.

Transport and queue causes:

- A `PODIUM_AUDIT_HEADERS_FILE`, `PODIUM_AUDIT_TLS_CA_FILE`, `PODIUM_AUDIT_TLS_CERT_FILE`, or `PODIUM_AUDIT_TLS_KEY_FILE` setting that the [Configuration](configuration#audit) rows refuse.
- A non-empty `PODIUM_AUDIT_QUEUE_MAX_BYTES` that is not a positive base-10 integer.

`podium-mcp` also refuses `stdout` in `PODIUM_AUDIT_SINK`, because its standard output carries the MCP protocol. It reads the transport and queue variables only when `PODIUM_AUDIT_SINK` is set.

The message names the cause and the variable that holds the unusable setting. That variable is `PODIUM_AUDIT_LOG_PATH` or `PODIUM_AUDIT_SINK` for a list or file cause, and the transport or queue variable otherwise. The message names a destination by its scheme, host, and path, and never includes a header value or URL userinfo.

#### config.audit_anchor_key_unavailable causes

The code applies when `PODIUM_AUDIT_ANCHOR_INTERVAL_SECONDS` is above 0 and the registry stream lists a file destination that opens. The anchor key file at `PODIUM_AUDIT_SIGNING_KEY_PATH` is then unusable when any of these holds:

- The file cannot be read.
- The file carries no `private:` line or no `public:` line, or repeats either line.
- A line does not decode, or the `public:` line is not the public half of the `private:` line.
- The keypair cannot be generated.

### domain.*

| Code | When |
|:--|:--|
| `domain.not_found` | A `load_domain` path doesn't resolve to any visible domain. Paths that exist only under `unlisted: true` return the same error to avoid leaking the existence of unlisted folders. |

### ingest.*

| Code | When |
|:--|:--|
| `ingest.lint_failed` | Manifest lint rejected the artifact at ingest. |
| `ingest.history_rewritten` | A layer with `force_push_policy: strict` detected that the new ref no longer reaches the previously ingested ref. |
| `ingest.webhook_invalid` | The registry does not accept an inbound webhook delivery: its signature does not verify against the layer's secret, or the delivery names no `git` layer the registry holds. Every such delivery gets the same message. |
| `ingest.immutable_violation` | Same `version:` ingested with different content into the layer that holds that version. The author bumps the version. The conflict describes a row of the ingesting layer. A version that another layer holds is no conflict: the ingesting layer stores its own copy. |
| `ingest.frozen` | A freeze window blocks ingest. Use `--break-glass` (with dual-signoff and justification) to override. |
| `ingest.source_unreachable` | The layer's source (Git repo, S3 prefix, etc.) couldn't be reached at ingest time, a Git remote could not serve enough history to decide the force-push check, or a Git snapshot did not finish within [`PODIUM_GIT_FETCH_TIMEOUT`](configuration#ingest), in which case `details.constraint` is `fetch_deadline` and `details.depth` names the depth of the fetch that was running. Under the `cnsa2` cryptography profile without a bare `git-transport` entry, a Git fetch over SSH fails with this code before it connects. Existing served artifacts are unaffected. |
| `ingest.public_mode_rejects_sensitive` | Public-mode deployments reject ingest of `sensitivity: medium` and `sensitivity: high` artifacts. |
| `ingest.sandbox_profile_unenforceable` | With `PODIUM_ENFORCE_SANDBOX_PROFILE=true`, the registry rejects an artifact whose `sandbox_profile` the local host cannot honor. The host advertises its enforceable set via `PODIUM_HOST_SANDBOXES`. |
| `ingest.invalid_artifact` | The artifact is rejected and the rest of the ingest continues. See [ingest.invalid_artifact causes](#ingestinvalid_artifact-causes). |
| `ingest.sign_failed` | The configured signer rejected the artifact's content hash at ingest. The rejection covers that one artifact, and the rest of the batch is accepted. |
| `ingest.resource_store_failed` | A bundled resource could not be persisted to the object store, so the manifest was not committed. |
| `ingest.attestation_missing` | Under a layer trust policy, no accepted bundle lists the layer subject or an artifact. See [attestation codes](#attestation-codes). |
| `ingest.attestation_mismatch` | Under a layer trust policy, no accepted bundle carries the snapshot's layer digest, or an artifact's subject differs. See [attestation codes](#attestation-codes). |
| `ingest.attestation_stale` | Under a layer trust policy, the layer subject is older than the attestation mark or its commit is outside the layer's lineage. See [attestation codes](#attestation-codes). |
| `ingest.attestation_invalid` | Under a layer trust policy, the attestation directory exceeds its limits or a package ID cannot be named by a subject. See [attestation codes](#attestation-codes). |
| `ingest.attestation_policy_invalid` | The layer's trust policy cannot be applied: it holds a `trust_mode` the registry cannot read, resolves to `warn` or `require` with no requirement (`no_requirements`), names a Sigstore instance the registry does not configure (`unknown_instance`), breaks another policy rule (`policy_rule`), does not meet the [tenant trust floor](../signing-and-attestation/registry/tenant-floor) (`below_floor`, `missing_required_type`, or `signer_outside_floor`), or names a signer that the registry's `cnsa2` profile refuses (`crypto_profile`). Update it with `podium layer update`. See [attestation codes](#attestation-codes). |
| `ingest.attestation_root_stale` | The policy names the `public-good` instance, and its trusted root is older than `PODIUM_SIGSTORE_ROOT_MAX_AGE`. The envelope is retryable: a later refresh clears it. |

#### Attestation codes

A cycle of a layer under `require` is refused with one of these codes, answered with `422`, and a cycle under `warn` records it. The code and its `details` are also the layer's `attestation_status` and `attestation_details`, and `podium layer show <id>` prints the next step for each.

| Code | `details.constraint` | Cause |
|:--|:--|:--|
| `ingest.attestation_missing` | `no_bundle` | The attestation directory holds no bundle. |
| `ingest.attestation_missing` | `no_accepted_bundle` | No bundle is accepted by a signer of the requirement. `details.bundles` lists up to 5 with their refusal reasons. |
| `ingest.attestation_missing` | `no_layer_subject` | The accepted bundles list no layer subject for this layer's root. |
| `ingest.attestation_missing` | `incomplete` | Accepted bundles list the layer subject, and the listed artifacts have no subject. |
| `ingest.attestation_missing` | `link_downgraded` | Appears only in the `attestation_outcome` of a served version: a re-evaluation changed a link of the version to `unverified`, and `requirement` names the first requirement that is not optional and that accepts the bundle of none of its remaining verified links. |
| `ingest.attestation_missing` | none, with `details.scope: "artifact"` | The artifact step, which drops the artifact under `require` or for a required type and otherwise stores it as `failed`, rather than refusing the cycle: no accepted bundle of the additional requirement that `details.requirement` names, counted from zero, lists the artifact. |
| `ingest.attestation_mismatch` | `digest`, `version` | The artifact step, which drops the artifact under `require` or for a required type and otherwise stores it as `failed`, rather than refusing the cycle: an accepted bundle of the requirement that `details.requirement` names lists the artifact's subject name with another package digest, or its ID under another version. |
| `ingest.attestation_mismatch` | `layer_digest` | No accepted bundle carries the snapshot's layer digest. `details` lists the differing subjects, and `subjects_agree: true` places the difference in a `DOMAIN.md` or `.layer-config`. |
| `ingest.attestation_stale` | `mark` | The newest layer subject is older than the attestation mark. |
| `ingest.attestation_stale` | `not_in_history`, `not_descendant` | The signed commit is outside the history of the tracked ref, or does not descend from the recorded commit. |
| `ingest.attestation_stale` | `signed_time_ahead` | The signed time of a key-signed layer subject is later than the registry's clock plus `PODIUM_ATTESTATION_SIGNED_TIME_ALLOWANCE`. `details` holds `signed_at`, `registry_time`, and `allowance`. Check the clocks of the signing machine and the registry, and sign again. |
| `ingest.attestation_invalid` | `limits`, `subject_name`, `unreadable` | The directory exceeds `PODIUM_ATTESTATION_MAX_BUNDLES` or `PODIUM_ATTESTATION_MAX_BYTES`, a package ID holds a character no subject name allows, or the directory or a `*.sigstore.json` entry, such as a dangling symbolic link or a link to a directory, cannot be read; `details.file` names it. |
| `ingest.attestation_policy_invalid` | `no_requirements`, `unknown_instance`, `below_floor`, `missing_required_type`, `signer_outside_floor`, `policy_rule`, `crypto_profile` | The layer's trust policy cannot be applied, which includes a stored `trust_mode` other than `none`, `warn`, `require`, and empty, such as `REQUIRE`, a policy that does not meet the [tenant trust floor](../signing-and-attestation/registry/tenant-floor): an explicit mode below the floor's mode, a `trust_require_types` that omits a type the floor requires, or a signer that matches no entry of the floor, and, under the registry's `cnsa2` profile, a policy whose mode is above `none` and that names a signer the profile refuses (`crypto_profile`). While the policy is invalid, each `verified` version of the layer is served with the `attestation_outcome` `failed`, this code, and the scope `layer`. |

A `details` object stays below 32 KiB. When its lists would make it longer, the registry drops entries from the end of the longest list and sets `details.truncated` to `true`.

#### ingest.invalid_artifact causes

| Cause | `details.constraint` |
|:--|:--|
| The manifest could not be decoded into an artifact record. | none |
| The artifact's `ARTIFACT.md` or `SKILL.md` frontmatter does not parse: the file has no frontmatter, the frontmatter is not valid YAML, its root is not a mapping, or a field holds a value of a kind its definition does not allow, such as a `SKILL.md` `name` or `description` that is a mapping. A sequence or a mapping under a `SKILL.md` `metadata` key does not make the frontmatter unparseable. An `ARTIFACT.md` whose frontmatter does not decode as a whole into YAML data, also under a key that no field defines, is refused the same way; such frontmatter holds, for example, a mapping with a sequence or a mapping as a key, such as `x: {? [k]: v}`, a key given twice, two keys that decode to one key, such as `x: {0.0: a, -0.0: b}`, a null key in a mapping that decodes with string keys, such as at the top level, which the decode would drop, a merge of a value that is not a mapping, a tag the decoder cannot apply, such as `x: !!int abc`, an anchor whose value holds an alias to itself, such as `x: &a [*a]`, or aliases that expand beyond the decoder's limit. The registry refuses it before every other per-artifact rule, including the `extends` and removed-type checks, and the reason names the file and the parse error. The other artifacts of the layer are ingested. | `"manifest_unparseable"` |
| An `ARTIFACT.md` declares the removed `extends` key. The registry refuses it before lint and after the frontmatter parse. | `"extends_removed"` |
| An `ARTIFACT.md` declares the removed type `command` or `context`. The registry refuses it before lint and after the `extends` check, so an `ARTIFACT.md` that declares both reports `extends_removed`. | `"type_removed"` |
| The canonical ID holds a control character: a C0 or C1 control, DEL, U+2028, or U+2029, such as a directory name with a line feed. The registry refuses it before lint and after the `mcp-server` name check, and a filesystem-source `podium sync` drops it with the same code. | `"id_control_character"` |
| The canonical ID is longer than 1024 characters, counted as Unicode code points, with a byte that is not part of a valid UTF-8 sequence counted as one character. The registry refuses it before lint and after the control-character check, the reason gives the limit, and a filesystem-source `podium sync` drops it with the same code. | `"id_length"` |
| An `mcp-server` declares a `name` that is not 1 to 64 ASCII letters, digits, `_`, or `-`. The name is the key of the server's entry in harness configuration files. The registry refuses it before lint and after the removed-type check, and a filesystem-source `podium sync` drops it with the same code. | `"mcp_server_name"` |
| A skill with no declared version has content that a stored or soft-deleted row of the artifact in the same layer already holds under another version. Set `metadata.version` in `SKILL.md`, or change the content, to publish such a skill. | `"auto_version_duplicate_content"` |

A filesystem-source `podium sync` reports the same code for an artifact whose `ARTIFACT.md` or `SKILL.md` frontmatter does not parse and for an `ARTIFACT.md` that declares `extends:` or a removed type. It drops that artifact before it chooses among the copies of an ID, materializes the rest, and exits 1. `podium lint` lists such an artifact in `rejected`, lints the other artifacts, and exits 1.

### materialize.*

| Code | When |
|:--|:--|
| `materialize.signature_invalid` | Signature verification failed. See [materialize.signature_invalid causes](#materializesignature_invalid-causes). |
| `materialize.signature_missing` | The artifact carries no signature and one is required. `podium-mcp` and server-source `podium sync` return it under `PODIUM_VERIFY_SIGNATURES=always`, the default, for every artifact the response carries unsigned. A language SDK returns it when its resolved policy is `always`. A keyed `podium sync` against a registry that runs without a signing key fails with it. The registry also returns it from its [stored-row admission check](#stored-row-admission-refusals). |
| `materialize.runtime_unavailable` | The host can't satisfy the artifact's `runtime_requirements:` (Python version, Node version, system package). |
| `materialize.content_hash_mismatch` | The delivery check failed, or a fetched body does not match its content hash. See [materialize.content_hash_mismatch causes](#materializecontent_hash_mismatch-causes). |
| `materialize.stale_resolution` | `podium-mcp` received a validly signed record for a `latest` load whose artifact revision is below one it already accepted, or is absent or malformed. See [materialize.stale_resolution details](#materializestale_resolution-details). |
| `materialize.crypto_profile_violation` | Under `PODIUM_CRYPTO_PROFILE=cnsa2`, a consumer refused something on a surface that `PODIUM_CRYPTO_EXCEPTIONS` does not name: a TLS session that failed a check, such as on the registry connection (`registry-client`) or a presigned fetch (`objectstore`), where the check is a version other than TLS 1.3, another group than `SecP384r1MLKEM1024` or `MLKEM1024`, another cipher suite than `TLS_AES_256_GCM_SHA384`, a leaf key that is not ML-DSA-87, or a certificate authority the profile does not admit; a version 3 delivery record (`signing`); a `sha256:` content pin or a `sha256:` value given to `podium sign` or `podium verify` (`content-pin`); or an attestation bundle that the profile kept from meeting a requirement (`attestation`). The registry answers a request or a batch item that carries a `sha256:` content pin under its own `cnsa2` profile with `400` and this code. `details.surface` names the surface and the message names the reason. It carries `retryable: false`. Bring the peer, the record, or the reference to CNSA 2.0, or add the surface to the exceptions. See [Refusals at use](configuration#refusals-at-use) and [Outbound TLS](configuration#outbound-tls). |
| `materialize.request_mismatch` | The served record does not answer the request: another ID (`id`), a version outside the pin (`version`), another content hash than a `sha256:` pin names (`content_hash`), another content digest than a `sha384:` pin names (`content_digest`), a record of another layer than the request names (`layer`), or a batch entry for no requested ID (`batch_entry`). It is also raised for every version 2 delivery record, whose body carries no `delivery_record` member (`delivery_record`), with `details.served: 2` and `details.required: 3`; the message says the registry served no version 3 record, which a registry does when it runs a release before 0.8.0 or when a party on the network path removed the request header from a request to a 0.8.0 registry. `podium sync`, its override, and a marketplace render raise the same constraint for a record below the [record version floor](cli#record-version-floor), with `details.served` holding the record's version and `details.required` the floor, and the message says the target's lock records a record floor of that version and names the lock member to remove after a deliberate change. In `podium sync`, also a sync manifest that lists one ID more than once (`duplicate_id`). Also a requested ID (`id_form`) or a served resource path (`resource_path`) that is not well formed. Every consumer raises it under every attestation mode, and no mode reduces it to a warning. `podium sync` skips the record and exits 1, and a marketplace render fails its target. See [Consumer attestation policy](../signing-and-attestation/consumers/attestation-policy#checks-run-by-podium-mcp). |
| `materialize.record_version_unsupported` | The registry served a delivery record whose `delivery_record` names a version above the highest version this client release implements, which is 4. A 0.8.0 client, which implements 3, raises it for every version 4 record that a registry whose signing key is ML-DSA-87 serves. `podium-mcp`, server-source `podium sync`, `podium verify`, and the language SDKs raise it before they read any other member of the record, under every signature policy, and cache, return, and write nothing from it. `details` carry `served`, the served version, and `implemented`, the highest version the client implements. The message is the upgrade notice. Not retryable: update the client to a release that implements the served version. See [Later record versions](http-api#later-record-versions). `podium sync`, `podium sync override`, a `--watch` cycle, and a marketplace render also raise it, before any request, for a target whose lock records a `delivery_record` above 4, a floor that a later release recorded; `served` then holds the lock's value. See [Record version floor](cli#record-version-floor). |
| `materialize.attestation_missing` | Under a consumer trust policy above `none`, the record carries no usable attestation reference, the registry holds none of the referenced bundles or no referenced bundle can be fetched, a bundle is not cached under `offline-only`, a filesystem-source layer holds no bundle, or a package has no subject name. |
| `materialize.attestation_invalid` | Too many references, malformed references, or an `attestations` member that is no array (`references`), a bundle over `PODIUM_ATTESTATION_MAX_BYTES` or a filesystem-source attestation directory that holds more files than `PODIUM_ATTESTATION_MAX_BUNDLES` (`limits`), a fetch that fails or returns the wrong bytes (`fetch`), a directory or bundle file that cannot be read (`unreadable`), or a bundle that fails verification, with the refusal reason as the constraint. |
| `materialize.attestation_untrusted` | No rule matches the ID under a default above `none` (`no_rule`), the rules of its mode hold no requirement (`no_requirements`), a user mode of `require` has no rule of the user's own policy to meet (`user_rule`), no bundle comes from a signer the requirement lists (`signer`), or, in `podium sync`, the signers differ from those that the prior lock entries record under `pin_signers` (`pinned_signer`). As a warning, an overlay package that a consumer did not apply (`overlay`), which `podium-mcp` reports in `attestation_warning`. |
| `materialize.attestation_mismatch` | No accepted bundle lists the record's package digest (`subject`), which includes a subject whose `sha384` member differs from the SHA-384 form of the digest a bundle carries another predicate type (`predicate_type`), a document is in the wrong slot (`document_slot`), the manifest body or a lifecycle member differs from the documents (`derived_field`), a registry-assigned version is on a type other than a skill (`assigned_version`), the served version has no subject name form (`version`), or, in filesystem-source `podium sync`, no bundle of a signer of the rule lists the layer subject with the layer digest (`layer_digest`), or the user's `layer_roots` lists no root for the layer of an artifact that the user sources resolve to `require` (`layer_root_unlisted`). |
| `materialize.output_conflict` | Two IDs under different consumer trust policy rules contest an output unit at one destination: a file (`file`), a named entry of a shared file such as `mcpServers.<name>` (`entry`), or an owned directory such as a skill directory (`directory`), compared in a folded form that ignores letter case and Unicode composition. The ID under `require` keeps the unit and the other is skipped; between two `require` rules the ID that holds the unit keeps it. Under `warn` it is a warning. IDs under one rule, which includes every ID of a run with no policy, contest nothing, and a contest whose stricter mode is `warn` or `none` is written the same way: `podium sync` writes the output of the ID that sorts last byte for byte and reports each unit whose output it replaced as a warning that names the unit and the replaced IDs. Also output that would lie at a reserved path under `.podium/` or `.git` (`reserved_path`), an output record `.podium/outputs.json` that cannot be read or locked or whose lock a writer lost (`record`), and, as a warning, a unit of the record whose path breaks the [rule for recorded paths](../consuming/selective-materialization#removal-of-out-of-scope-files) (`recorded_path`). A marketplace render fails its target on every contest. [What a run checks](../signing-and-attestation/consumers/podium-sync#checks-on-each-run) describes output ownership. |
| `materialize.attestation_root_stale` | A rule the record meets names the `public-good` instance, and its trusted root is past its maximum age. Retryable: it clears once a refresh succeeds. |
| `materialize.hook_failed` | A materialization hook returned an error, or, with hooks configured, the artifact's `ARTIFACT.md` frontmatter does not decode as the manifest the hooks receive, so no hook runs. In either case the artifact is not written. A workspace overlay artifact, or a version stored before ingest refused such frontmatter, can carry a manifest that does not decode. |
| `materialize.sandbox_violation` | A hook attempted an action its sandbox profile does not permit. |
| `materialize.untranslatable` | The selected harness adapter cannot translate the artifact's type, mode, or one or more of its fields onto that harness (a ✗ grade, as in the [rule mode table](../authoring/rule-modes#how-each-harness-honors-them) and the [hook coverage table](../authoring/hooks#coverage-varies-by-harness)). Use `harness: none` for raw output, or `target_harnesses:` to opt the artifact out of that harness. For example, every type on `claude-cowork` fails on both `podium sync` and `load_artifact`. Cowork has no project-scope surface, so the artifact ships through the published Claude marketplace instead. An `mcp-server` whose declared `name` breaks the name rule, such as a version stored before the rule or a workspace-overlay artifact, fails the same way on every harness other than `none`, with `details.constraint: "mcp_server_name"`, and a marketplace render fails its target on it. A record whose canonical ID holds a control character fails on every harness, `none` included, with `details.constraint: "id_control_character"`. A write that would put an `mcp-server` entry under a name the operator's own configuration already holds, such as `mcpServers.github` in `.mcp.json` or `[mcp_servers.github]` in `.codex/config.toml`, fails with `details.constraint: "operator_entry"` and leaves the operator's entry unchanged; rename the artifact's `name` or remove the operator's entry. |

#### materialize.signature_invalid causes

- The content was tampered with, or the signer is unknown.
- A Sigstore-keyless bundle does not verify or match: its certificate identity, OIDC issuer, timestamp, inclusion proof, checkpoint signature, or log entry fails, or its certificate was not valid at the timestamp's time. A keyless envelope in the format of 0.7.0 and earlier is refused as well.
- `podium-mcp`, server-source `podium sync`, or a language SDK, under any policy above `never`, received a signature that does not verify under the key set it resolved.
- The same consumers, under any policy above `never`, received a malformed `delivery_signature` envelope. An envelope is malformed when it is not a JSON object, has no string `signature`, has a non-string `key_id`, or has a `signature` that is not the canonical base64 encoding of 64 bytes.
- The registry-managed verifier was asked to verify a signature over a value other than `sha256:` followed by 64 lowercase hexadecimal digits or `sha384:` followed by 96, such as a `podium verify --content-hash` value with an uppercase digit or another tag. The verifier refuses it before it checks the signature.
- The registry's [stored-row admission check](#stored-row-admission-refusals) refused the row.

Under `never`, a consumer does not decode the envelope and returns neither refusal.

#### materialize.content_hash_mismatch causes

The delivery check runs in `podium-mcp`, server-source `podium sync`, and the language SDKs. The consumer stops before anything is cached, returned, or written. The code applies when any of these holds:

- The received record does not reproduce the `delivery_hash` the registry served.
- The response carries no `delivery_hash`.
- A `load_artifact` response or batch item fails steps 1 to 4 of [Verifying a response](http-api#verifying-a-response): the JSON rule, the typed members, canonical base64, or distinct resource paths. A `delivery_record` that names a later record version is `materialize.record_version_unsupported` instead.
- A fetched manifest document, large-resource body, or inline batch body fails step 6 of [Verifying a response](http-api#verifying-a-response) against its `content_hash` or its `content_digest`.
- The `delivery_hash` is a `sha256:` value, which no record version of this release carries. A `delivery_hash` with an unknown tag, uppercase digits, or a digit count other than the tag's is refused the same way.
- `podium-mcp` received a `resources_base64` value that is not canonical base64.
- The registry's [stored-row admission check](#stored-row-admission-refusals) refused the row.

A language SDK returns a batch item that fails the check with `status: "error"` and this code. [Verifying a response](http-api#verifying-a-response) states each step.

#### materialize.stale_resolution details

The load stops before anything is cached or written.

- **Reference value.** The `reference_revision` detail is the value the answer was compared with: the first revision accepted in the same session, or the revision mark. The comparison is per artifact and per account: the registry, the `PODIUM_TENANT_ID` value, and the account of the load's credential, which is a JWT's claims without those that change at a refresh or a new login, and the credential itself otherwise.
- **Scope.** A request that names a version, a range, or a content hash is never compared with the revision mark.
- **Retry.** The error is not retryable, and a retry in the same session repeats it.
- **Lagging replica or pinned session.** When the refusal came from a lagging replica while the registry was in read-only mode, or from a session pinned to an older version, start a new session. It loads the current `latest` once the registry is out of read-only mode. Pass a new `session_id`, or restart `podium-mcp` when the load passes none.
- **Revision rollback.** Reset the revision marks after any of these events: the registry is restored from an earlier backup, a lagging replica is promoted, or the newest version is purged, erased, retired under the [no-inheritance rule](../deployment/content/layers#inheritance) or the [removed-type rule](../deployment/content/layers#removed-types), or leaves the caller's view. Stop every MCP server that uses the cache directory, then run `podium cache reset-revisions <id>`.

#### Stored-row admission refusals

The registry runs a stored-row admission check before it serves a row. When the check refuses a row, the registry returns one of the codes below:

- On `load_artifact`, with HTTP 500.
- On each `artifacts:batchLoad` item, as the item's error envelope (`status: "error"`, `retryable: false`) inside the batch's 200 response.

The refusal is not retryable on either path. Its message is fixed for the code, and the envelope carries a `trace_id` under which the registry log records the row's detail, such as the resource path or object key that failed the check.

| Code | Row the check refuses |
|:--|:--|
| `materialize.signature_invalid` | On a signing registry, a row whose stored signature does not verify under the registry's key. |
| `materialize.signature_missing` | On a signing registry, a row stored without a signature. |
| `materialize.content_hash_mismatch` | A row whose stored bytes do not reproduce its stored content hash, or whose bundled-resource body is missing or does not match its stored hash and size. |

### mcp.*

| Code | When |
|:--|:--|
| `mcp.unsupported_version` | Host and MCP server can't agree on a compatible MCP protocol version. |
| `mcp.client_too_old` | The host caller's reported version is below the minimum the MCP binary serves. Update the host. |

### network.*

| Code | When |
|:--|:--|
| `network.registry_unreachable` | The MCP server or an SDK cannot reach the registry. The MCP server holds a content cache, so its `always-revalidate` mode returns this on a fresh-call miss, while `offline-first` serves cached results without raising. The SDKs hold no cache, so both modes raise. |
| `network.offline_cache_miss` | `offline-only` cache mode was asked for something the local cache does not hold, and the mode forbids contacting the registry. |

### quota.*

For `quota.search_qps_exceeded`, `quota.materialize_rate_exceeded`, and `quota.audit_volume_exceeded`, the limit is the tenant's own value. A zero tenant value takes the deployment default, and a negative tenant value disables the limit. Each replica enforces the search QPS and materialization rate limits on the requests it serves, and every replica enforces the audit volume limit against one daily count shared through the metadata store. [Quotas across replicas](../deployment/modes/clustered#quotas-across-replicas) gives the arithmetic.

| Code | When |
|:--|:--|
| `quota.storage_exceeded` | Per-tenant storage limit hit. |
| `quota.search_qps_exceeded` | Per-tenant search QPS limit hit. |
| `quota.materialize_rate_exceeded` | Per-tenant materialization rate limit hit. The registry answers `load_artifact` with HTTP 429. On each `artifacts:batchLoad` item the rate refuses, it returns the code as the item's error envelope (`status: "error"`, `retryable: true`) inside the batch's 200 response. |
| `quota.audit_volume_exceeded` | Per-tenant audit volume limit hit: the tenant's audit events for the current UTC day, across every replica, reached the cap. The registry refuses a reingest with HTTP 429 until the UTC day changes. |
| `quota.layer_count_exceeded` | A user has hit the per-identity user-defined-layer cap. The rejected layer is not created. |
| `quota.artifact_count_exceeded` | Ingest would push the tenant past its artifact-count quota. The artifact is rejected. |

### registry.*

| Code | When |
|:--|:--|
| `registry.client_version_unsupported` | The request came from a release of the `podium` CLI, the MCP server, or an SDK that is older than the registry's minimum version for that client. Returned as `400` with `retryable: false`, before the registry authenticates the request. The message is the operator's upgrade message or the default sentence, and `details` carries `client`, `version`, and `minimum`. The CLI prints the message alone and exits 1, the MCP server returns it as the tool error, and the SDKs raise `ClientVersionUnsupported`. Update the client to the minimum or later. See [Client version floor](http-api#client-version-floor). |
| `registry.request_too_large` | The request body is larger than `PODIUM_REQUEST_MAX_BODY_BYTES`, either as its `Content-Length` declares or as the registry reads it. Returned as `413` with `retryable: false`, because the registry refuses the same body until the operator raises the limit, and `details` carries `limit_bytes`, the limit. The refused request has no effect. Every request body the registry reads is bounded, including the bulk load, `POST /v1/usage`, and inbound webhook deliveries; the SCIM receiver has its own limit. Send a smaller request, such as a batch that names fewer IDs, or raise the limit. See [Request body limit](http-api#request-body-limit). |
| `registry.read_only` | The Postgres primary is unreachable, and the registry has fallen back to read-only mode. Write endpoints (ingest, layer admin, admin grants, tenant management) are rejected. Read endpoints continue to serve from the replica. |
| `registry.tenant_management_unavailable` | A `/v1/admin/tenants` request (or a `podium admin tenant` command) reached a registry that serves no tenant management. That is a single-tenant registry started without `PODIUM_MULTI_TENANT`. To manage tenants, start the registry in multi-tenant mode with `PODIUM_MULTI_TENANT` and an identity provider the registry verifies. |
| `registry.overlap_rebuild_unavailable` | A `POST /v1/admin/overlap/rebuild` request (or a `podium admin rebuild-overlap` command) reached a registry with `PODIUM_LINT_SEMANTIC_OVERLAP` off or no search index configured. Returned as `404` with `retryable: false`. Turn the check on, configure a vector backend with an embedding source, and restart the registry. |
| `registry.reembed_unavailable` | A `POST /v1/admin/reembed` request (or a `podium admin reembed` command) reached a registry with no vector search configured. Returned as `404` with `retryable: false`. Configure a vector backend with an embedding provider, or a self-embedding backend, and restart the registry. |
| `registry.invalid_argument` | A request argument failed validation. Examples are `top_k > 50`, or an outbound webhook receiver URL that is non-`https` or resolves to a loopback, link-local, or private target outside `PODIUM_WEBHOOK_ALLOWED_TARGETS`. Both the SDK (client-side) and the registry (server-side) enforce validation. `load_artifact` returns it for an `id` that holds `@`, because a layer-qualified reference is sent as the separate `id`, `layer`, and `version` parameters. The MCP server's `load_artifact` tool returns it, before any request, for a `layer` argument that is not a string, such as `5` or `["team-finance"]`. The [version list](http-api#version-list) returns it for an `id` that is absent, empty, or holds `@`, a `limit` outside 1 to 200, a `query` over 200 characters, and a `cursor` that does not parse, that carries no position, or that was issued for another `id`, `layer`, or `query`, whatever the caller can see. The layer endpoints return it for a trust policy that breaks a [policy rule](../signing-and-attestation/registry/trust-policy#policy-rules). A registration whose `id` breaks the [layer ID rule](../deployment/content/layers#layer-ids), and an update, reorder, reingest, or restore of a stored layer whose ID breaks it, carry `details.constraint: "layer_id"`. The bulk load returns it, with `details.constraint: "id_length"`, for a batch that lists an ID longer than 1024 characters, and refuses the whole batch. Most endpoints also return it for an unsupported HTTP method. |
| `registry.method_not_allowed` | `load_artifact` was called with a method other than `GET` or `HEAD`. |
| `registry.not_found` | The named artifact, layer, webhook receiver, object, or tenant quota record does not exist, or the caller cannot see it. Returned as `404`. A `load_artifact` that names a `layer` also returns it when the layer does not exist, the caller cannot see it, it was unregistered, or it holds no version of the artifact that meets the requested version, with the body of a missing artifact in every case. The [version list](http-api#version-list) returns it, with one body, when the caller sees no copy of the ID, when the read scopes exclude it, and, on a request that names a `layer`, when that layer does not exist, the caller cannot see it, it was unregistered, or it holds no version of the ID. |
| `registry.tenant_not_found` | A tenant lookup or write named an ID that is not provisioned. Returned as `404` by `PATCH` and `DELETE /v1/admin/tenants/{id}`. |
| `registry.unavailable` | The registry could not complete the request against its metadata store, object store, or another dependency. The message is fixed, and the envelope carries the `trace_id` under which the registry log records the cause (see [Failures inside the registry](#failures-inside-the-registry)). Returned as `500`, and as `503` by the quota read and by a layer update whose conditional write kept losing to another writer. |
| `registry.unknown` | A batch-load item failed for a reason that maps to no more specific code. Carried in that item's error envelope. The batch itself stays `200`. |

### visibility.*

| Code | When |
|:--|:--|
| `visibility.denied` | The caller lacks visibility for the artifact, or a load grant does not cover the resolved record. The response mirrors a not-found result so it does not leak that a hidden artifact exists. A `load_artifacts` batch item carries this code, including an item whose `layer_pins` entry names a layer that does not exist or that the caller cannot see. A single `load_artifact` call answers `404 registry.not_found`. |

---

## Adding namespaces

Custom plugins (extension types, source providers, harness adapters) can register their own error namespaces through the SPI. Plugin-registered codes follow the same envelope structure and are documented alongside the plugin.
