# 6. MCP Server

## 6.1 The Bridge

The Podium MCP server is a thin in-process bridge. It exposes the meta-tools to the host's runtime over MCP and forwards calls to the registry. Its only per-session state is the §6.5 session reference, held in memory per `session_id` and artifact. Its other local state is a content-addressed disk cache, the §6.5 index DB with its revision marks (held in memory when the index DB cannot be opened), OS-keychain-stored credentials (in `oauth-device-code` mode), an in-memory local-overlay index, and the materialized working set on disk. MCP server processes share no in-memory state. Processes that use one `PODIUM_CACHE_DIR` share its content cache and, one process at a time, its index DB and the revision marks it holds (§6.5).

A single Go binary serves every deployment context. The host configures it via env vars, command-line flags, or a config file.

**Requires a server-source registry.** The MCP server speaks HTTP and does not work against a filesystem-source registry (§13.11).

### 6.1.1 Tool Result Format

A `tools/call` response is an MCP `CallToolResult`. The bridge carries the meta-tool's result in two fields. `structuredContent` holds the typed domain object, the fields documented in §5 (such as `results` and `total_matched` for `search_artifacts`, or `id`, `manifest_body`, and `materialized_at` for `load_artifact`). `content` holds the same object serialized as a single JSON text block, so a host that renders `result.content` (Claude Code, Claude Desktop, Cursor, VS Code) displays the output to the model. A `CallToolResult` with no `content` block renders as empty, and the model receives no tool output.

`isError` is set to `true` when the domain object is a §6.10 error envelope, so the host marks the call as failed. A tool-level failure is reported as a `CallToolResult` with `isError: true`. A JSON-RPC `error` is reserved for protocol faults such as an unknown method or malformed parameters.

A `load_artifact` result and a `resources/read` result carry the member `attestation_warning`, a string, when a §4.7.11 warning applies to them: each failure of the attestation check under `warn`, the overlay package of the requested ID that the policy did not apply, and the notices of a failed account lookup and of a machine file that fails its check, which every load result carries, including an error result. Several warning texts are joined by `; `. A warning text carries the requested ID, the code, and the `details.constraint` value, and no string taken from a bundle or from a registry-asserted member, because the member reaches the model's context. A notice carries the code and the constraint alone.

The meta-tool fields are reachable under `structuredContent`. The result top level carries the MCP envelope keys (`content`, `structuredContent`, and `isError`), so a consumer reads `result.structuredContent.<field>` for the meta-tool output.

## 6.2 Configuration

Top-level configuration parameters (env-var form shown; `--flag` and config-file equivalents are accepted):

| Parameter                    | Description                                                                                                                      | Default                                                                                       |
| ---------------------------- | -------------------------------------------------------------------------------------------------------------------------------- | --------------------------------------------------------------------------------------------- |
| `PODIUM_REGISTRY`            | Registry source: URL (HTTP) or filesystem path. See §7.5.2 for dispatch.                                                         | (read from `sync.yaml`'s `defaults.registry` per §7.5.2 if unset; required if neither is set) |
| `PODIUM_IDENTITY_PROVIDER`   | Selected identity provider implementation                                                                                        | `oauth-device-code`                                                                           |
| `PODIUM_HARNESS`             | Selected harness adapter                                                                                                         | `none` (write canonical layout as-is)                                                         |
| `PODIUM_OVERLAY_PATH`        | Workspace path for the `local` overlay                                                                                           | (unset → layer disabled)                                                                      |
| `PODIUM_CACHE_DIR`           | Content-addressed cache directory                                                                                                | `~/.podium/cache/`                                                                            |
| `PODIUM_CACHE_MODE`          | `always-revalidate` / `offline-first` / `offline-only`                                                                           | `always-revalidate`                                                                           |
| `PODIUM_AUDIT_SINK`          | Local audit stream's §8.3 destination list: file paths, `http://` and `https://` URLs, `otlp+http://` and `otlp+https://` URLs, and the token `default`, which names the file destination `~/.podium/audit.log`. When set without a value, the list is the single file destination `~/.podium/audit.log`. `stdout` refuses startup with `config.audit_sink_unavailable`, because standard output carries the MCP protocol. A list that §8.3 does not admit, a transport setting that §13.12 refuses, and a file destination that cannot be opened also refuse startup with `config.audit_sink_unavailable`. The `--audit-sink` flag and the `audit-sink` config-file key take the same list. | (unset → registry audit only)                                                                 |
| `PODIUM_AUDIT_HEADERS_FILE`, `PODIUM_AUDIT_TLS_CA_FILE`, `PODIUM_AUDIT_TLS_CERT_FILE`, `PODIUM_AUDIT_TLS_KEY_FILE`, `PODIUM_AUDIT_QUEUE_MAX_BYTES` | Transport and queue settings for the HTTP and OTLP destinations of the local audit stream, with the meanings and refusals §13.12 gives them. The MCP server reads and checks them only when `PODIUM_AUDIT_SINK` is set. Environment only; no flag or config-file key. | See §13.12 |
| `PODIUM_MATERIALIZE_ROOT`    | Default destination root for `load_artifact`                                                                                     | (host specifies per call)                                                                     |
| `PODIUM_PRESIGN_TTL_SECONDS` | Override for presigned URL TTL                                                                                                   | 3600                                                                                          |
| `PODIUM_VERIFY_SIGNATURES` | Signature policy on materialization: `never` or `always` (§4.7.9). Any other value, including `medium-and-above`, refuses startup | `always` (other consumers: §4.7.9) |
| `PODIUM_SIGNATURE_PROVIDER` | Selected `SignatureProvider` (§9.1): `registry-managed` or `noop`. Every delivery signature the MCP server verifies is registry-managed (§4.7.10), so it accepts no `sigstore-keyless` provider. Any other value, `sigstore-keyless` included, refuses startup with `config.invalid` under every verification policy, with a message naming the value and `registry-managed`. `podium sign` and `podium verify` read this variable as their `--provider` default and also accept `sigstore-keyless` (§4.7.9). Server-source `podium sync` (§7.5) and the language SDKs (§7.6.3) do not read it: they verify every delivery signature with the registry-managed verifier (§4.7.10) | `registry-managed` |
| `PODIUM_SIGNATURE_VERIFY_KEY` | The registry's §4.7.9 verification key set for `registry-managed` verification: one or more base64 Ed25519 public keys separated by commas, supplied out of band. The variable is authoritative. Set to the empty string, it counts as unset. Under a policy above `never`, a non-empty value with an entry that is empty or does not decode to an Ed25519 public key refuses the start with `config.signature_provider_unavailable`, naming the variable (§4.7.9, §6.9). Environment only; no flag or config-file key | (unset → the `public:` line and every `verify:` line of the key file at `PODIUM_SIGN_KEY_PATH`, §4.7.9) |
| `PODIUM_SIGN_KEY_PATH` | Registry-managed key file. A consumer process reads it and never writes it: the `public:` line and every `verify:` line supply the verification key set when `PODIUM_SIGNATURE_VERIFY_KEY` is unset, and `podium sign` takes the `private:` line from the same file (§4.7.9). Those lines are consulted for verification only under the `registry-managed` provider, and only when `PODIUM_SIGNATURE_VERIFY_KEY` is unset; `podium sign` reads the `private:` line whatever that variable holds, because it carries public keys alone. A policy above `never` under which `PODIUM_SIGNATURE_VERIFY_KEY` is set to a non-empty value and an entry is empty or does not decode to an Ed25519 public key, or is unset and the key file yields no usable key, refuses the start with `config.signature_provider_unavailable` (§4.7.9, §6.9). Under `sigstore-keyless` the file is not consulted for verification. Environment only; no flag or config-file key | `~/.podium/standalone/registry-signing.key` |
| `PODIUM_SIGSTORE_TRUSTED_ROOT_FILE` | Path to the Sigstore trusted-root document (`trusted_root.json`, in the format Sigstore distributes through its TUF repository) that `sigstore-keyless` verification uses (§4.7.9). `sigstore-go` reads the document, and it loads by the §4.7.11 load rules: it parses as a trusted root of media type `application/vnd.dev.sigstore.trustedroot+json;version=0.1`, and no `timestampAuthorities` entry begins with a CA certificate. Each `certificateAuthorities` entry supplies the DER certificates of `certChain.certificates`, ordered leaf to root, whose last certificate is a chain anchor and whose others are intermediates; a leaf certificate must chain to one of them, and the bundle supplies no intermediate. Each `tlogs` entry supplies a transparency-log key, the DER SubjectPublicKeyInfo in `publicKey.rawBytes`, under the log ID in `logId.keyId` and the base URL in `baseUrl`; a log entry names its log by that log ID, and its checkpoint must verify under that key with the host of that base URL as its origin. Each `timestampAuthorities` entry supplies the certificate chain a timestamp must chain to. Each `ctlogs` entry supplies a certificate transparency log key, and when the document lists one, the leaf must carry a signed certificate timestamp that verifies under one of them. A `tlogs` or `ctlogs` entry whose `publicKey.keyDetails` names a key type `sigstore-go` does not read, whose key does not parse, or that has no `validFor.start`, and a certificate that does not parse, make the document fail to load. A certificate authority or timestamp authority is used only when its `validFor` window contains the verified time. A window includes both ends, and an absent `start` or `end` leaves that side unbounded. A log verifies an entry only when its key's window contains each verified time, by the §4.7.11 rule for log key windows, under which the later of two `tlogs` entries that carry one log ID is the one used. Podium neither fetches the document nor verifies TUF metadata. The MCP server does not read it, because it accepts no `sigstore-keyless` provider (`PODIUM_SIGNATURE_PROVIDER`). `podium sign` and `podium verify` read the file under `--provider sigstore-keyless` whatever the policy and do not refuse to start on an unset or unreadable value. `podium verify` refuses each bundle as `materialize.signature_invalid`, naming the cause, in each of these cases: the file is unset or unreadable; it does not load; `PODIUM_SIGSTORE_CERT_IDENTITY` yields no entry; or `PODIUM_SIGSTORE_CERT_OIDC_ISSUER` is unset. A document that lists no certificate authority, no transparency log, or no timestamp authority loads and verifies no bundle. Environment only; no flag or config-file key | (unset) |
| `PODIUM_SIGSTORE_CERT_IDENTITY` | The signer identities `podium verify` accepts under `--provider sigstore-keyless` (§4.7.9): one or more subject alternative names, each an email address or a URI, separated by commas. Surrounding whitespace is removed from each entry and empty entries are dropped. A keyless bundle verifies only when the subject alternative name extension of its leaf certificate holds exactly one name, an email address or a URI, whose content equals an entry byte for byte. The refusal for an unset value is stated under `PODIUM_SIGSTORE_TRUSTED_ROOT_FILE`. Environment only; no flag or config-file key | (unset) |
| `PODIUM_SIGSTORE_CERT_OIDC_ISSUER` | The OIDC issuer URL `podium verify` accepts under `--provider sigstore-keyless` (§4.7.9). A keyless bundle verifies only when the issuer its leaf certificate's Fulcio Issuer (V2) extension carries equals this value byte for byte; the older Issuer extension is not read. Surrounding whitespace is removed from the value, and a value that is empty after the removal counts as unset. The refusal for an unset value is stated under `PODIUM_SIGSTORE_TRUSTED_ROOT_FILE`. Environment only; no flag or config-file key | (unset) |
| `PODIUM_SIGSTORE_FULCIO_URL` | Fulcio endpoint from which `podium sign --provider sigstore-keyless` requests the short-lived signing certificate (§4.7.9). An unset or empty value takes the default. No verifier reads it. Environment only; no flag or config-file key | `https://fulcio.sigstore.dev` |
| `PODIUM_SIGSTORE_REKOR_URL` | Base URL of the Rekor v2 transparency log in which `podium sign --provider sigstore-keyless` records the entry through `POST /api/v2/log/entries`, receiving the log entry, with its inclusion proof and checkpoint, that the bundle carries (§4.7.9). A log that serves no `/api/v2` path fails the signing. An unset or empty value takes the default. No verifier reads it. Environment only; no flag or config-file key | `https://log2025-1.rekor.sigstore.dev` |
| `PODIUM_SIGSTORE_TSA_URL` | RFC 3161 endpoint from which `podium sign --provider sigstore-keyless` requests the timestamp over the signature, whose response the bundle carries (§4.7.9). An unset or empty value takes the default. No verifier reads it. Environment only; no flag or config-file key | `https://timestamp.sigstore.dev/api/v1/timestamp` |
| `PODIUM_SIGSTORE_REQUEST_TIMEOUT` | Deadline, as a duration, on each request `podium sign --provider sigstore-keyless` makes to Fulcio, the timestamp authority, and Rekor (§4.7.9). Each request has its own deadline, which covers sending the request and reading the whole response. Surrounding whitespace is removed from the value, and an unset value or one that is empty after the removal takes the default. A value that does not parse as a positive duration makes `podium sign --provider sigstore-keyless` exit non-zero with `config.invalid`, naming the variable, before it contacts any Sigstore endpoint. No verifier reads it. Environment only; no flag or config-file key | `60s` |
| `PODIUM_ATTESTATION_POLICY` | Default mode of the §4.7.11 consumer trust policy: `none`, `warn`, or `require`. The `--attestation-policy` flag and the `attestation-policy` config-file key set the same value as a separate source, which takes the flag over the config-file key. Every source contributes, and the strictest default applies (§4.7.11 *Policy sources*). Each is a repository source, so it cannot lower the user mode that `~/.podium/sync.yaml` and the machine file give an ID (§4.7.11 *User sources of the MCP server*). Any other value refuses startup with `config.attestation_policy_unavailable` | (unset → `none`) |
| `PODIUM_ATTESTATION_POLICY_FILE` | A §4.7.11 policy file. The `--attestation-policy-file` flag and the `attestation-policy-file` config-file key name a file of a separate source. Every file that a source names applies, and a file that cannot be loaded refuses startup with `config.attestation_policy_unavailable`. A relative path resolves against the working directory. Each is a repository source | (unset) |
| `PODIUM_ATTESTATION_TRUSTED_ROOT_FILE`, `PODIUM_SIGSTORE_ROOT_MAX_AGE`, `PODIUM_SIGSTORE_ROOT_REFRESH`, `PODIUM_SIGSTORE_ROOT_REFRESH_TIMEOUT` | The §13.12 `public-good` root settings, applied by the MCP server only to the rules of repository-source policy files (§4.7.11 *User sources of the MCP server*). Environment only; no flag or config-file key | See §13.12 |
| `PODIUM_ATTESTATION_FETCH_TIMEOUT` | Deadline of one bundle fetch of the §4.7.11 attestation check (step 8), as a Go duration above zero. The MCP server's registry requests carry no deadline of their own, so the fetch is bounded by this value. Surrounding white space is removed, and an empty value takes the default. Any other value refuses startup with `config.attestation_policy_unavailable`. Environment only; operator-tunable | `30s` |
| `PODIUM_ATTESTATION_MAX_BYTES` | The MCP server's own bound on one bundle it fetches for the attestation check (§4.7.11 step 8), with the §13.12 syntax. A value outside it refuses startup with `config.attestation_policy_unavailable`. Environment only | 1048576 |
| `PODIUM_HOST_PYTHON` | Python version the host advertises to the §4.4.1 runtime gate, for example `3.11.4`. Any non-empty value activates the gate. While the gate is active, the host value and `runtime_requirements.python` are compared after leading and trailing spaces and tabs are removed from both. A requirement of the form `>=X` is satisfied when the host version is at least X by numeric dot-part comparison. Any other requirement string must equal the host value. While the gate is active, an unset value fails any Python requirement. A value that is only spaces and tabs activates the gate and fails any Python requirement. Environment only; no flag or config-file key | (unset → no Python advertised) |
| `PODIUM_HOST_NODE` | Node version the host advertises to the §4.4.1 runtime gate, for example `20.11.1`. Any non-empty value activates the gate. While the gate is active, the host value and `runtime_requirements.node` are compared after leading and trailing spaces and tabs are removed from both. A requirement of the form `>=X` is satisfied when the host version is at least X by numeric dot-part comparison. Any other requirement string must equal the host value. While the gate is active, an unset value fails any Node requirement. A value that is only spaces and tabs activates the gate and fails any Node requirement. Environment only; no flag or config-file key | (unset → no Node advertised) |
| `PODIUM_HOST_PACKAGES` | Comma-separated system packages the host advertises to the §4.4.1 runtime gate, for example `jq,curl`. Surrounding whitespace is removed from each entry and empty entries are dropped. A value that yields at least one entry activates the gate. Each name in `runtime_requirements.system_packages` must equal an advertised entry exactly, including case. Environment only; no flag or config-file key | (unset → no packages advertised) |
| `PODIUM_ENFORCE_RUNTIME_REQUIREMENTS` | Opts the host into the §4.4.1 runtime gate without advertising a capability. The gate is active when this variable is `true` or when `PODIUM_HOST_PYTHON`, `PODIUM_HOST_NODE`, or `PODIUM_HOST_PACKAGES` advertises a capability. While the gate is active, a runtime the host does not advertise fails any requirement for it, and an unsatisfied requirement refuses the `load_artifact` with `materialize.runtime_unavailable` (§6.9). Only the value `true` takes effect; any other value, including `TRUE` and `1`, leaves the option off. Environment only; no flag or config-file key | (unset → off) |
| `PODIUM_IGNORE_RUNTIME_REQUIREMENTS` | Explicit host override for the §4.4.1 runtime gate. While the gate is active, the MCP server admits an artifact whose `runtime_requirements` the advertised capabilities do not satisfy, and writes a warning to standard error that names the artifact and the advertised capabilities. The override takes precedence over `PODIUM_ENFORCE_RUNTIME_REQUIREMENTS`. While the gate is inactive the variable has no effect. Only the value `true` takes effect; any other value leaves the override off. Environment only; no flag or config-file key | (unset → off) |

Provider-specific options are passed as additional env vars (e.g., `PODIUM_OAUTH_AUDIENCE`, `PODIUM_SESSION_TOKEN_ENV`).

## 6.3 Identity Providers

Identity providers attach the caller's OAuth-attested identity to every registry call. `oauth-device-code` is the client-side acquisition provider: the consumer obtains and caches the token through the device-code flow. `injected-session-token` is the provider the registry verifies server-side, by checking the runtime's signature on each call (§6.3.2). §6.3.4 specifies the browser acquisition flow, in which a registry serving the web UI (§13.10) obtains the `oidc-jwt` credential for a browser through a server-side authorization-code exchange.

`PODIUM_OAUTH_AUDIENCE` is read differently by the two process kinds. A registry process reads it as the set of audience values that name this registry and verifies an inbound token's `aud` claim against that set (§6.3.2, §6.3.3). A client process reads it as the single audience it asks the IdP to stamp on the token it acquires, because one acquisition produces one audience, and the client-side providers send it verbatim.

- **`oauth-device-code`** _(default)_. Interactive device-code flow. The MCP server and the CLI run it on first use, cache tokens in the OS keychain (macOS Keychain, Windows Credential Manager, libsecret on Linux), and refresh them transparently. The SDK runs the flow only when the calling code invokes it and holds its token in memory, as the SDK entry below states. Defaults: access-token TTL 15 min, refresh-token TTL 7 days, revocation propagation ≤60s. Options: `PODIUM_OAUTH_AUDIENCE`, `PODIUM_OAUTH_AUTHORIZATION_ENDPOINT`, `PODIUM_TOKEN_KEYCHAIN_NAME`.

  How the verification URL surfaces depends on the consumer:
  - **MCP server** uses MCP elicitation; the host displays the URL and code in the agent UI.
  - **`podium sync`, `podium login`, and other CLI commands** print the URL and code to stderr, attempt to open the URL in the system browser (via `open` on macOS, `xdg-open` on Linux, `start` on Windows), and poll the IdP's token endpoint until the user completes the flow or a 10-minute timeout elapses. `--no-browser` skips the auto-open. Output is suppressed under `--json`; the prompt is replaced with a structured `auth.device_code_pending` event emitted on stderr.
  - **SDK** exposes the flow as a pair of calls. `start_login()` (Python) and `startLogin()` (TypeScript) perform the device-authorization request and return a pending-login handle that carries the verification URI, the complete verification URI when the IdP supplies one, the user code, the code's lifetime, and the initial poll interval. The start call prints nothing, opens no browser, and does not poll; calling code is responsible for surfacing the URL and code to the user. `finish_login(handle)` (Python) and `finishLogin(handle)` (TypeScript) poll the token endpoint until the user completes the flow, the IdP denies it, the code expires, the caller cancels, or the timeout elapses. The timeout defaults to 10 minutes and runs from the finish call. The code's lifetime runs from the start call, and a finish call on a handle whose code has expired fails without contacting the IdP. Python cancels a finish call through a `threading.Event`, and TypeScript through an `AbortSignal`. A handle is single-use: the first finish call consumes it whatever its outcome, and a later finish call on the same handle fails without contacting the IdP. Every failure surfaces as a `DeviceCodeError`, raised in Python and as the rejection of the returned Promise in TypeScript, whose `reason` is `denied`, `expired`, `timeout`, `cancelled`, `consumed`, or `failed`. The `failed` reason covers discovery, device-authorization, transport, and unrecognized IdP errors. These reasons are local to the SDK and are not §6.10 error codes. On success the finish call installs the access token on the client it was called on and returns the tokens. The SDK holds the token in memory for the life of the client and neither persists nor refreshes it; a client with no token sends anonymous requests (§6.3.3). `Client.login()` composes the two calls: it prints the URL and code to stderr, opens the complete verification URI in the system browser only when the Python caller passes `open_browser=True`, and blocks until the flow completes, is denied, expires, or times out.

- **`injected-session-token`**. The MCP server reads a signed JWT from an env var or file path configured by the runtime. The runtime is responsible for token issuance and refresh. Options: `PODIUM_SESSION_TOKEN_ENV`, `PODIUM_SESSION_TOKEN_FILE`.
- **(Extensible.)** Additional implementations register through the `IdentityProvider` interface (§9).

The registry process reads its own `PODIUM_IDENTITY_PROVIDER` (§13.12). It starts with `injected-session-token` (§6.3.2), `oidc-jwt` or `trusted-headers` (§6.3.3), `external`, `none`, or an unset or empty value. An unset value, an empty value, and `none` configure no identity provider (§13.10). `external` declares that authentication in front of the registry, such as an authenticating reverse proxy, decides who reaches it. The registry wires no request-time verifier for `external`, so it resolves every caller as anonymous-public (§4.6) and binds a loopback address unless `--allow-public-bind` is set (§13.10). Every other value fails startup with `config.identity_provider_unverified`, which names the value and the providers the registry verifies. That covers `oauth-device-code`, a provider registered through the `IdentityProvider` interface for which the registry wires no request-time verifier, and a value that names no provider at all, so a mistyped provider name stops the registry instead of starting one that verifies no caller.

### 6.3.1 Claim Derivation

The IdP returns a JWT with claims `{sub, org_id, email, exp, iss, aud, groups?}`. Group membership is resolved registry-side via SCIM 2.0 push from the IdP; the registry maintains a directory of `(user_id → groups)`.

Under `oidc-jwt` the claim read as the caller's subject and the claim read for group membership are named by configuration (§6.3.3), so a deployment whose IdP emits neither `sub` nor `groups` names the claims it does emit. A group claim is read in the multi-value form and in the single-string form an IdP emits for a caller in exactly one group. The single-string form yields one group whose name is the claim value; it is not split on any separator.

For IdPs without SCIM, the `IdpGroupMapping` adapter reads OIDC group claims from the token and maps them to group names per a registry-side configuration. The adapter maps group values. The claim that carries them is named by `PODIUM_OAUTH_GROUPS_CLAIM` under `oidc-jwt` (§6.3.3) and is `groups` under `injected-session-token` (§6.3.2). `PODIUM_IDP_GROUP_MAPPING` (§13.12) carries the table, and a non-empty setting for it that does not resolve to a table fails startup with `config.invalid_idp_group_mapping`.

Tested IdPs: Okta, Entra ID, Auth0, Google Workspace, Keycloak. SAML supported via OIDC bridge.

Fine-grained narrowing via OAuth scope claims (e.g., `podium:read:finance/*`, `podium:load:finance/ap/pay-invoice@1.x`); narrow scopes intersect with the caller's layer visibility, and the smaller surface wins.

**Per-request tenant selection.** On a multi-tenant registry, the registry selects each request's tenant (§4.7.1) from the organization value carried by the authenticated identity: the verified `org_id` claim under `oidc-jwt` (§6.3.3), or the `X-Podium-User-Org` header under `trusted-headers`. The value is an org ID or an org-name alias (§4.7.1); the registry resolves an alias to its org ID and selects that org's layer list (§4.6) and audit stream for the request. Under `oidc-jwt`, a value that resolves to no provisioned tenant is rejected with `auth.tenant_unknown` (§6.10); under `trusted-headers`, the request is treated as anonymous and sees public visibility only. A single-tenant registry, which is a standalone (§13.10) or standard (§13.1) registry started without `PODIUM_MULTI_TENANT`, resolves every authenticated request against its sole tenant and does not consult the organization value; provisioning additional tenants on such a registry does not enable per-request routing. A multi-tenant registry selects each request's tenant from the authenticated identity, so it requires a request-time identity verifier (§6.3.2, §6.3.3). A registry started with `PODIUM_MULTI_TENANT` fails to start with `config.multitenant_no_verifier` when it configures no identity provider, when it sets `PODIUM_IDENTITY_PROVIDER` to `external` (§4.6, §13.10), or when it is started in public mode (§13.10). The error names the identity providers the registry verifies at request time. A configuration that another §13.10 configuration check refuses fails with that check's error. The value `none` configures no identity provider, so public mode with `PODIUM_IDENTITY_PROVIDER` unset, empty, or `none` passes the identity-provider exclusion and fails with `config.multitenant_no_verifier`.

**Where the directory expansion applies.** The registry expands a layer's `groups:` filter against the SCIM directory under the identity providers whose caller identity comes from a credential the registry verifies, which are `oidc-jwt` (§6.3.3) and `injected-session-token` (§6.3.2). It does not expand it under `trusted-headers`, where the gateway is the source of group membership and §6.3.3 states that SCIM and the `IdpGroupMapping` adapter are not consulted. The rule binds every §4.6 visibility evaluation the registry performs for a caller, which is the composed view the meta-tools serve and the §7.3.1 layer read, so under `trusted-headers` a layer's `groups:` filter is satisfied by a group `X-Podium-User-Groups` carries and by no other membership record. A registry that mounts the SCIM receiver under `trusted-headers` still accepts the identity provider's pushes and still serves the directory, and no read of a layer's visibility consults it. A deployment whose provider this specification does not name expands no `groups:` filter against the directory until that provider's own rule states one, because a directory that can only widen a caller's view is a grant the operator did not make.

**Receiver and persistence.** The registry mounts the SCIM 2.0 receiver at `/scim/v2/` when `PODIUM_SCIM_TOKENS` (§13.12) lists at least one bearer token, and it rejects a request that does not present one of the listed tokens as a bearer token with HTTP 401. `PODIUM_SCIM_STORE_PATH` (§13.12) persists the directory across restarts. Without it, the directory is held in memory and is lost on restart. When the variable is set to a store the registry cannot read, parse, or write, startup fails with `config.scim_store_unavailable`. RFC 7643 requires a user's `userName` and a group's `displayName`, and the directory expansion returns each member's `userName`. The receiver therefore refuses a user whose `userName` is empty, on creation (`POST /scim/v2/Users`) and on replacement (`PUT /scim/v2/Users/{id}`), with HTTP 400 and the SCIM error type `invalidValue` (RFC 7644 §3.12), and it refuses a group whose `displayName` is empty on creation and on replacement on the same terms. A refused request changes no stored resource.

### 6.3.2 Runtime Trust Model (`injected-session-token`)

The injected token is a JWT signed by a runtime-specific signing key that the deployment configures the registry to trust at runtime onboarding. The registry verifies the signature on every call. Required claims:

- `iss`: runtime identifier (must match a registered runtime).
- `aud`: a registry endpoint. The registry verifies it against the audience set configured for the deployment (§6.3.3), and a token whose `aud` carries no member of that set is rejected with `auth.untrusted_runtime`. A deployment that configures no audience fails startup with `config.injected_token_audience_unset`, so the claim is always verified.
- `sub`: user id the runtime is acting on behalf of.
- `act`: actor (the runtime itself).
- `exp`: expiry.

Without a registered signing key, the registry rejects with `auth.untrusted_runtime`.

**Establishing the trusted key set.** A runtime signing key is a trust anchor for the whole registry. A token signed with it carries its own `sub` and `org_id`, so the key mints an identity for any subject in any organization, including one holding a per-tenant admin grant (§4.7.2) or the instance-operator grant (§4.7.1); an already-trusted runtime can therefore present itself as any administrator. The registry takes its trusted key set from operator-supplied configuration read at startup and exposes no request-time registration API. `PODIUM_RUNTIME_KEYS_PATH` (§13.12) names the file that carries the set. Each record in that file names the runtime's issuer, its JWS algorithm, and its public key as a PKIX PEM block, and `podium admin runtime register` writes a record into it. The registry names the trusted issuers in its startup log. Under `injected-session-token` a registry whose configuration supplies no usable key refuses to start with `config.runtime_keys_unavailable` (§13.12), because such a registry rejects every call with `auth.untrusted_runtime` and can accept no first key.

Every replica of a deployment (§13.1) is configured with the same trusted key set, and a key added or rotated there takes effect at each replica's next start.

#### 6.3.2.1 Token Rotation Contract

- Env-var change is observed at next registry call (no signal needed; the MCP server reads fresh on every call).
- SIGHUP triggers a forced re-read.
- `PODIUM_SESSION_TOKEN_FILE` is watched via fsnotify and re-read on change.

Token rotation is the runtime's responsibility; the MCP server's only obligation is to read fresh on every call. Recommended TTLs: ≤15 min. Prefer `PODIUM_SESSION_TOKEN_FILE` over env var when the runtime can write to a file with restrictive permissions.

### 6.3.3 Server-Side Request Authentication

`oidc-jwt` and `trusted-headers` are registry-process identity providers. `oidc-jwt` serves a deployment where the registry verifies the caller's token itself, whether a gateway forwarded that token or the registry obtained it through the §6.3.4 exchange. `trusted-headers` serves a deployment that runs the registry behind a gateway that has already authenticated the caller (an OIDC ingress, an OAuth2 proxy, an identity-verifying sidecar, or a non-OIDC corporate SSO). Both are selected by the registry's `PODIUM_IDENTITY_PROVIDER`. They are not client-side providers: the MCP server's `PODIUM_IDENTITY_PROVIDER` admits only `oauth-device-code` and `injected-session-token`, and rejects these two values at startup. A Podium client behind a gateway that has already authenticated the caller, under either provider, sends no credential of its own, because identity is supplied by the gateway. Both apply on a standalone (§13.10) or a standard (§13.1) backend, and both are mutually exclusive with public mode: setting either alongside `PODIUM_PUBLIC_MODE` fails at startup with `config.public_mode_with_idp` (§13.10).

Both record the caller's subject and `email` and match them against `users:` layer visibility (§4.6). They derive the caller's organization (the §4.7.1 tenant) from the authenticated identity rather than a client-supplied value: `oidc-jwt` from the verified `org_id` claim, and `trusted-headers` from the `X-Podium-User-Org` header. On a single-tenant registry, which is a standalone (§13.10) or standard (§13.1) registry started without `PODIUM_MULTI_TENANT`, the registry resolves every authenticated caller to its sole tenant and does not consult the organization value; provisioning additional tenants on such a registry does not enable per-request routing. On a multi-tenant registry, the organization value selects the tenant per §6.3.1. Each value resolves groups differently, as described below.

**`oidc-jwt` (verified).** The gateway forwards the caller's IdP-signed JWT in the header named by `token_header` (default `Authorization`). The registry parses the named header's value as the standard HTTP Bearer credential regardless of the header name: the value must be `Bearer <token>`, the prefix is matched case-insensitively, and surrounding whitespace is trimmed from the token. A header value without the prefix carries no bearer credential, as do an omitted header and a `Bearer ` value that trims to empty.

The credential is accepted in a second location. Where the browser flow (§6.3.4) is enabled, a token the registry itself obtained through the §6.3.4 exchange may arrive in the `__Host-podium_session` cookie instead of the configured token header, and the registry verifies it identically against the issuer JWKS for the same `aud`. Because it is the same credential, the second location adds no verification rule and no refusal. The registry reads the configured token header first, and a bearer credential found there decides the request's identity; it reads `__Host-podium_session` only when the configured token header carries no bearer credential and the browser flow is enabled on that registry. A registry with the browser flow disabled reads no cookie at all, and a stale `__Host-podium_session` sent to it carries nothing. The two locations are never merged, and no request draws part of its identity from each: a gateway that authenticated the request is the authority in that deployment, and a registry-set cookie does not displace a gateway-forwarded identity.

A request whose configured token header carries no bearer credential is anonymous and sees public visibility only (§4.6). Where the browser flow is enabled, such a request is anonymous only when it also presents no valid `__Host-podium_session` cookie, meaning a cookie whose token verifies against the issuer JWKS for the same `aud`; the configured token header is still read first. Where the flow is disabled the rule applies to the configured token header alone.

The registry verifies the token on every request. It selects the signing key by `kid` from the issuer's JWKS, resolved from the OIDC discovery document at `<issuer>/.well-known/openid-configuration` and refreshed when the cached key set is older than `jwks_cache_ttl_seconds` (default 300) or when a token presents a `kid` absent from the cached set. It checks the signature against an asymmetric algorithm (RSA, ECDSA, or EdDSA; symmetric algorithms are rejected, so a public key cannot be replayed as an HMAC secret), and validates `iss` against the accepted issuers, `aud` against the configured audiences, and the `exp`/`nbf` window. On success it records the caller's subject and `email`, derives the organization from the verified `org_id` claim, and resolves groups through SCIM or the `IdpGroupMapping` adapter (§6.3.1) applied to the token's group claim. A token that fails signature, `iss`, or `aud` validation is rejected with `auth.untrusted_token`, and an expired token with `auth.token_expired`. While the issuer JWKS is unreachable at runtime, verification fails closed and the request is anonymous rather than rejected.

`PODIUM_OAUTH_AUDIENCE` configures a set of accepted audiences rather than a single value. A token satisfies the `aud` check when its `aud` claim carries at least one member of the configured set. A token whose `aud` carries no member is rejected, and so is a token that carries no `aud` claim, an `aud` that is an empty list, and an `aud` that is the empty string. Blank entries are discarded before the set is formed, so no configuration admits a token on an empty audience value. The set is fixed at startup, it never grows at runtime, and no member is derived from a token or from any document the registry fetches. A registry configured with one audience behaves exactly as it did when the setting held a single value.

The first configured value is the registry's canonical audience. It is the value the registry sends whenever it initiates a flow itself, which is the §6.3.4 browser sign-in authorization request. Order is significant for that reason alone; verification is membership in the set, so the order of the remaining values has no observable effect.

Each configured value is an operator statement that this registry answers to that audience. The registry compares strings and cannot tell a resource identifier from a client identifier, cannot tell whether an identifier is assigned to one application, and cannot tell whether another resource server accepts the same value. An operator who lists a value that an OAuth client rather than this registry names accepts every token that client obtains from the trusted issuer, so a listed client identifier is one assigned to a single application. The set of tokens the registry accepts is the same set one registry process per configured audience would accept between them.

A caller admitted under one accepted audience has the same effective view, the same grants, and the same audit identity as a caller admitted under any other. The audience decides whether a token is verified at all and carries no authorization meaning, so a deployment that needs two entrances to one catalog to differ in privilege runs two registries rather than configuring two audiences on one.

A deployment configures more than one audience when the same registry is addressed by more than one audience value from one trusted issuer. The OAuth device authorization grant is the case this covers: that request carries `client_id` and `scope` and cannot name a target resource, so an IdP that stamps the client identifier on the resulting access token issues a different `aud` than the same IdP issues for a token exchange that names the registry's API URI. Both tokens come from the same issuer and attest the same IdP-verified user.

The accepted issuers are the configured `issuer` and the `access_token_issuer` the same discovery document publishes. The registry reads `access_token_issuer` once, when it resolves that document, and compares it to a token's `iss` as a string. It never fetches the second value and never resolves keys from it: the signing keys come from the `jwks_uri` in the configured issuer's `https` document in either case, so the set of trusted signing keys is the same under both accepted values. A discovery document that publishes no `access_token_issuer` leaves the configured `issuer` as the sole accepted value. When the document publishes an `access_token_issuer` that differs from the configured `issuer`, the registry names both accepted values in its startup log. AD FS is the deployment this rule covers: it serves discovery under `https://<host>/adfs` and stamps the federation-service identifier `http://<host>/adfs/services/trust` on the access token, so no single configured value can serve as the discovery base and the expected `iss` at once.

`PODIUM_OAUTH_SUBJECT_CLAIM` names the claim the registry reads as the caller's subject, and `PODIUM_OAUTH_GROUPS_CLAIM` names the claim it reads for group membership. When `PODIUM_OAUTH_SUBJECT_CLAIM` is set, the registry reads that claim alone and rejects a token that does not carry it with `auth.untrusted_token`. When it is unset, the subject is `sub`. When `PODIUM_OAUTH_GROUPS_CLAIM` is set, the registry reads group membership from the named claim; when it is unset, it reads `groups`. Both settings are read only under `oidc-jwt`, and the §6.3.2 injected-session-token verifier reads `sub` and `groups`. An AD FS deployment sets both, because its access tokens carry a pairwise subject under a claim other than `sub` and its issuance rules emit group membership under a full claim-type URI unless the rule is authored with a short name.

The claim named by `PODIUM_OAUTH_SUBJECT_CLAIM` must identify one principal for the life of the deployment, and the IdP must not reassign one principal's value to another. The registry matches the recorded subject against `users:` layer visibility (§4.6), stores it as the owner of a user-defined layer (§7.3.1), matches it against per-tenant admin grants (§4.7.2) and the instance-operator grant (§4.7.1), and records it as the audit caller identity (§8.1). A reassigned value therefore transfers layer visibility, layer ownership, and any admin or operator grant with it. A deployment that sets `PODIUM_OAUTH_SUBJECT_CLAIM` lists values of the named claim in `PODIUM_OPERATOR_ADMINS` and `PODIUM_BOOTSTRAP_ADMINS`, because operator and admin authorization match the recorded subject and have no email fallback, while `users:` visibility matches the subject or the email.

The `issuer` must use the `https` scheme: the registry fetches the discovery document and JWKS over it, and an `http` endpoint would let a man-in-the-middle substitute a signing key. The registry rejects a non-`https` issuer at startup with `config.invalid_issuer_scheme`. `PODIUM_OAUTH_AUDIENCE` is required under `oidc-jwt` and must resolve to at least one audience value, so the required `aud` claim is always verified and a token issued for a relying party the operator did not list cannot be accepted; a setting that is unset, empty, or blank after each entry is trimmed fails startup with `config.oidc_jwt_audience_unset`. The registry names the accepted audiences in its startup log. If the discovery document or JWKS is unreachable at startup, the registry fails to start. This mode trusts the issuer's signing key alone and no element of the network path, so the registry may be directly reachable without an authentication bypass.

**`trusted-headers` (delegated).** The gateway authenticates the caller by any means and injects the resolved identity as request headers: `X-Podium-User-Sub`, `X-Podium-User-Email`, `X-Podium-User-Groups` (comma-separated), and `X-Podium-User-Org`. The registry records `sub` and `email` from these headers and performs no verification of their contents. Groups come from `X-Podium-User-Groups` directly; SCIM and the `IdpGroupMapping` adapter are not consulted, because there is no token to read and the gateway is the source of truth. A request without identity headers is anonymous and sees public visibility only. `trusted-headers` raises no authentication error: a missing or distrusted identity yields anonymous, public-only visibility rather than a rejection.

This mode rests on the operational assumption, which the registry cannot verify, that every request arrived through the gateway and that the gateway removed any client-supplied `X-Podium-User-*` headers before setting its own. When `PODIUM_TRUSTED_PROXY_SECRET` is set, the registry honors the identity headers only on a request whose `X-Podium-Proxy-Secret` header matches the configured value under a constant-time comparison, and treats any other request as anonymous; when the secret is unset, the secret header is ignored and the identity headers are honored on every request.

Because `trusted-headers` reads identity from headers it cannot verify, the identity it trusts is exactly the set of clients that can reach the bind address, so the provider constrains the bind at startup. (`oidc-jwt`, which verifies every token regardless of the network path, carries no bind restriction.) On a single-tenant registry, a loopback bind (`127.0.0.0/8`, `::1`) is always allowed; a non-loopback bind fails to start with `config.trusted_headers_public_bind` unless `PODIUM_TRUSTED_PROXY_SECRET` or `--allow-public-bind` is set. On a multi-tenant registry, where `X-Podium-User-Org` selects among tenants and a co-resident process can reach a loopback bind, co-residency does not authenticate the gateway, so the proxy secret is required regardless of bind address, including loopback; an unset secret fails to start with `config.trusted_headers_multitenant_no_secret`. The proxy secret is the registry's only request-level control over header trust, because the registry serves HTTP and TLS terminates upstream. The `--allow-public-bind` flag records the operator's assumption that an upstream control the registry cannot verify, such as mutual TLS, a firewall, or a network policy, keeps the registry reachable only through the gateway.

The `X-Podium-User-*` and `X-Podium-Proxy-Secret` headers are request inputs read only in `trusted-headers` mode. They are unrelated to the §13.2.1 read-only response headers, and `trusted-headers` does not consult the `X-Forwarded-User` audit annotation (§8.1) as an authorization input.

### 6.3.4 Browser Acquisition Flow (`oidc-jwt`)

Where a registry serving the web UI (§13.10) enables the browser flow, a browser acquires the `oidc-jwt` credential through the registry rather than holding one of its own. The registry runs the OAuth 2.0 authorization-code flow with PKCE against the identity provider: the sign-in route redirects the browser to the provider's authorization endpoint, and the callback route exchanges the returned authorization code for an access token server-side and returns that token to the browser in the `__Host-podium_session` cookie. §7.3.4 specifies the routes, the single-use pre-authorization transaction they carry, and what each outcome sets and clears.

The token the cookie carries is the same IdP-signed access token a device-code consumer presents, and it carries the registry's canonical audience because the authorization request asks the IdP for that audience the way the device-code flow does. The canonical audience is the first value of the configured audience set (§6.3.3). The flow therefore adds no credential to §6.3.3: the registry verifies the token in the cookie exactly as it verifies one in the configured token header, against the issuer JWKS for the same `aud`. The registry keeps no session record, mints no session identifier, and holds no session key. A deployment whose IdP issues opaque access tokens cannot use the browser flow, on the same terms the `oidc-jwt` path already imposes on a forwarded token, and so cannot a deployment whose IdP neither honors the audience parameter nor is configured to mint an audience the registry accepts for this client (§6.3.3).

Options: `PODIUM_WEB_UI_OAUTH_CLIENT_ID`, `PODIUM_WEB_UI_OAUTH_CLIENT_SECRET`, `PODIUM_WEB_UI_REDIRECT_URI`, `PODIUM_WEB_UI_OAUTH_AUTHORIZATION_ENDPOINT`, `PODIUM_WEB_UI_OAUTH_TOKEN_ENDPOINT`, `PODIUM_OAUTH_AUDIENCE`. The client identifier, the client credential, the redirect URI, the authorization endpoint, and the token endpoint are the acquisition values. They are required in addition to the issuer and audience `oidc-jwt` already requires (§6.3.3), and a registry that enables the browser flow with any of them empty fails startup with `config.web_ui_auth_unconfigured` (§13.10). `PODIUM_OAUTH_AUDIENCE` carries the registry's audience set, whose first value the authorization request sends; it is the audience `oidc-jwt` already requires, and the browser flow adds no key of its own for it. An operator whose IdP mints a different audience for this client orders the setting so that value comes first. The keys that enable and tune the flow in the registry process are documented in §13.10.

`PODIUM_OAUTH_AUTHORIZATION_ENDPOINT` is the device-authorization endpoint of the §6.3 `oauth-device-code` flow, and the browser flow does not read it. The authorization endpoint the sign-in route redirects to is `PODIUM_WEB_UI_OAUTH_AUTHORIZATION_ENDPOINT`, and it is the only key the flow reads for that purpose. The startup guard does not accept the device-code key in place of it: a configuration that sets `PODIUM_OAUTH_AUTHORIZATION_ENDPOINT` and leaves `PODIUM_WEB_UI_OAUTH_AUTHORIZATION_ENDPOINT` empty fails the authorization-endpoint conjunct and fails startup with `config.web_ui_auth_unconfigured` naming the key the flow needs, so an operator who sets only the device-code key gets a startup refusal rather than a redirect to nowhere.

**The authorization request.** The sign-in route mints the `state` and the PKCE `code_verifier`, returns both in the `__Host-podium_auth` cookie, and redirects the browser to `PODIUM_WEB_UI_OAUTH_AUTHORIZATION_ENDPOINT` carrying the query parameters in the table below and no others. The enumeration is closed.

| Parameter | Value | Where it comes from |
|:--|:--|:--|
| `response_type` | the literal `code` | fixed |
| `client_id` | `PODIUM_WEB_UI_OAUTH_CLIENT_ID` | configuration |
| `redirect_uri` | `PODIUM_WEB_UI_REDIRECT_URI`, sent byte-identically here and on the token request | configuration |
| `scope` | `PODIUM_WEB_UI_OAUTH_SCOPES`, space-delimited, defaulting to `openid profile email groups` | configuration |
| `audience` | the registry's canonical audience | configuration |
| `state` | minted per transaction: 32 random bytes, base64url-encoded without padding | minted |
| `code_challenge` | the base64url encoding, without padding, of the SHA-256 digest of the verifier, where the verifier is 32 random bytes in the same encoding, which is 43 characters and satisfies RFC 7636 §4.1 | derived |
| `code_challenge_method` | the literal `S256`, always sent | fixed |

`code_challenge_method` is always sent because RFC 7636 §4.3 makes `plain` the default when the parameter is absent, and under `plain` the challenge is the verifier itself, travelling through the browser's address bar and the IdP's redirect chain, which removes the property PKCE is here for.

The scope set defaults to `openid profile email groups` rather than to `openid` alone, because the §6.3.1 `IdpGroupMapping` adapter reads a group claim out of the token and a token issued without the scope that carries the group claim carries none, so every group-scoped visibility decision would narrow silently for a browser caller while the same subject sees more from the CLI. The value is configured rather than fixed because the scope that puts a group claim on the access token is IdP-specific, and an IdP that defines no such scope refuses the authorization request outright.

**The token request.** The callback exchanges the authorization code at `PODIUM_WEB_UI_OAUTH_TOKEN_ENDPOINT` with the form fields in the table below and no others.

| Field | Value |
|:--|:--|
| `grant_type` | the literal `authorization_code` |
| `code` | the `code` the callback query carries |
| `redirect_uri` | `PODIUM_WEB_UI_REDIRECT_URI`, byte-identical to the value the authorization request sent, which RFC 6749 §4.1.3 requires of a request whose authorization leg carried one |
| `client_id` | `PODIUM_WEB_UI_OAUTH_CLIENT_ID` |
| `client_secret` | `PODIUM_WEB_UI_OAUTH_CLIENT_SECRET`, always sent as a form field |
| `code_verifier` | the verifier `__Host-podium_auth` holds, per RFC 7636 §4.5 |

The request is a POST carrying `Content-Type: application/x-www-form-urlencoded` and `Accept: application/json`, and its non-`200` body is decoded as the RFC 6749 §5.2 error envelope. The client credential is sent as a form field rather than as an HTTP Basic credential, and it is always sent, because a registry that enables the browser flow with an empty client credential fails startup (§13.10) and no running registry reaches an omitted field. §6.10 states which code each exchange failure returns.

The exchange consumes the ID token for nothing. `__Host-podium_session` carries the access token, and every resolved subject comes from verifying that access token under §6.3.3, so the registry reads no ID-token claim. The authorization request therefore sends no `nonce` and the callback compares none: `state` binds the callback to the browser that started the transaction and `code_verifier` binds the exchange to the client that started it, and there is no third token for a third value to bind.

**The browser-origin gate.** A credential a browser attaches by itself authenticates any request the browser can be induced to make, so every write the registry exposes to a browser is otherwise forgeable across origins. The registry refuses a state-changing request that carries cross-site browser-origin evidence.

The gate is scoped by the evidence the request carries rather than by which credential authenticated it. The session cookie is not the only credential a browser attaches by itself: where a gateway fronts the registry under `oidc-jwt` or `trusted-headers`, §13.10 serves the UI from the same registry process behind the same gateway, and there the browser's credential is the gateway's own ambient session, which the gateway converts into the configured token header on every request the browser can be induced to make, including a cross-origin form POST. A gate scoped to the session cookie would leave those writes forgeable, so the predicate below reads the request.

- **What counts as state-changing.** A request is state-changing for this gate when its HTTP method is other than `GET`, `HEAD`, or `OPTIONS`. The predicate is the method rather than the handler's effect, because the gate runs before the handler and has nothing else to read, and because the safe methods are the ones a browser issues as an ordinary navigation or subresource load.
- **The refusal.** Every state-changing request, other than the sign-in and callback routes, that carries cross-site browser-origin evidence is refused before the handler runs with `403` `auth.csrf_invalid` (§6.10), whatever credential authenticated it.
- **What counts as cross-site evidence.** Browser-origin evidence is cross-site when the request carries a `Sec-Fetch-Site` header whose value is other than `same-origin` or `none`, or an `Origin` header whose host and port differ from the host and port the request's own `Host` header names. The scheme is not compared. An HTTP `Host` header carries no scheme, and a registry behind a TLS-terminating gateway cannot observe the browser-facing one, since the registry serves HTTP and TLS terminates upstream (§6.3.3). A predicate that compared the scheme would refuse every panel write on the deployment §13.10 describes and on the §13.1 topology, where a browser on `https://registry.acme.com/app/` sends `Origin: https://registry.acme.com` to a registry whose own request scheme is `http`. Omitting the scheme term admits a downgrade origin such as `http://<host>` as same-origin, which costs this gate nothing, because §13.10 requires the flow's redirect URI to be an `https` URL or a loopback `http` URL and a browser therefore holds no session credential to present on such an origin.
- **A deployment the comparison does not serve.** Comparing against `Host` is what keeps the gate free of a configuration key for the registry's public origin. One deployment that comparison does not serve is a gateway that rewrites `Host` to an upstream service name: there a legitimate same-origin write from the UI carries an `Origin` whose host differs from `Host`, so every write from the UI is refused with `403` `auth.csrf_invalid` while every CLI and SDK write keeps succeeding. The remedy is to pass the browser-facing `Host` through unrewritten.
- **What is admitted.** A state-changing request carrying neither header carries no browser-origin evidence and is admitted, which is what a CLI, an SDK, or any other non-browser client sends. The gate is triggered by evidence and never requires a proof of same origin, so a request that proves nothing is admitted rather than refused; a gate that swept those requests in would break every non-browser writer on a registry that enables the browser flow. That admitted case is the gate's residual: a browser that sent neither header would be indistinguishable from a non-browser client. Every browser that can reach a web UI deployment sends `Sec-Fetch-Site` on a cross-site request and `Origin` on a cross-origin form POST.
- **The gate is not conditional on the browser flow.** It reads the request rather than the deployment, so it runs on every state-changing request the registry serves, including on a registry that enables no browser flow and on one that serves no web UI. A second enablement axis would leave the gateway-fronted `trusted-headers` deployment, where the browser flow cannot be enabled at all, outside a control its own forgery case needs, and it would cost a non-browser client nothing either way. The gate is stated in this section because the browser flow is what makes a browser-borne credential reachable in the first place; the predicate itself names no deployment.
- **Sign-out is inside the gate.** Sign-out answers on `POST`, so the method predicate covers it. A forged sign-out is a denial of service against a signed-in operator, so a sign-out the gate refuses returns `403` `auth.csrf_invalid` before the handler runs and clears no cookie.
- **Sign-in and the callback are outside the gate.** Both answer on `GET`, so the method predicate leaves them outside it, and the exclusion is stated by name as well, so that an implementation that widens the method predicate does not pull them in. Each is a top-level navigation, and a browser that already holds `__Host-podium_session` from an earlier sign-in sends that cookie on both, so under an unqualified predicate every re-sign-in would be refused, no session would ever be established for that browser, and no recovery would remain, since re-running sign-in is the only recovery an expired session has. What binds both routes is the single-use pre-authorization transaction carrying `state` and the PKCE verifier in `__Host-podium_auth` (§7.3.4), which refuses exactly the forged and replayed callbacks a same-origin check would. A forced cross-origin sign-in can do no more than replace the victim's own `__Host-podium_auth` cookie with a transaction the registry mints for that same browser, which the victim's own IdP session then completes.
- **Cookies.** The gate sets no cookie and reads none. `SameSite` is a defense in depth on the cookies this flow sets rather than the control the gate rests on, which is why the evidence check does not consult it.

The gate carries no request-side value. It is the browser-origin evidence check above and nothing else: it sets no cookie, requires no header, and mints no server-stored token, so it reads and writes no state. A double-submit cookie and its matching request header are deliberately absent. Keyed to authentication by `__Host-podium_session`, such a value would attach to no forged request, because that cookie is `SameSite=Lax` and a `SameSite=Lax` cookie reaches a cross-site request only on a top-level navigation with a safe method, and the same-site cross-origin forgery it would otherwise reach is already refused twice by the evidence check, once on `Sec-Fetch-Site: same-site` and once on the `Origin` host comparison. On a browser old enough to send neither header it is not a control at all, because a stateless double submit carries nothing a server-side comparison could distinguish from a value the registry issued, and its only control is the `__Host-` prefix that such a browser does not enforce. Against no incremental refusal it would cost a page-readable value on an origin that renders author-controlled markup, and a failure mode in which a browser holding a live session and no such cookie is refused on every write with no recovery.

## 6.4 Workspace Local Overlay

The workspace local overlay is a per-developer set of artifact packages (an `ARTIFACT.md`, a `SKILL.md`, or both, per the §4.2 discovery rule) and `DOMAIN.md` files that merge as the **highest-precedence layer in the caller's effective view** (§4.6). It's the path most teams use for in-progress work that isn't ready to share.

**Path resolution.** Every consumer (MCP server, `podium sync`, language SDKs) honors the same lookup:

1. `PODIUM_OVERLAY_PATH` if set (`Client(overlay_path=...)` on the SDK takes precedence over the env var).
2. The MCP server falls back to MCP roots when available: the `roots/list` response identifies the workspace, and the overlay defaults to `<workspace>/.podium/overlay/` if that directory exists.
3. `podium sync` and the SDK fall back to `<CWD>/.podium/overlay/` if that directory exists.
4. Otherwise: layer disabled.

The MCP server watches the resolved path via fsnotify and re-indexes on change. `podium sync` reads it once per invocation and again on each watcher event when `--watch` is set. The SDK reads it on each `Client.search_artifacts` and `Client.load_artifact` call (cached for the duration of a `session_id`).

Format: the same package layout (§4.2) and frontmatter as the registry. The §4.2 canonical-ID rules apply to an overlay package, so an overlay that holds a package whose canonical ID has a segment that names `.git` or `.podium` under the §7.5.3 aliasing rule fails to load: `podium sync` exits with an error, and the MCP server and the SDKs skip the overlay with a warning that names its path, as the MCP server does for a missing overlay path (§6.9), and serve none of its packages.

**Collisions with registry-side artifacts.** The workspace local overlay is an exception to the §4.6 collision rule. An overlay artifact whose canonical ID matches an artifact in the caller's composed registry-side view replaces that artifact in the consumer's view on every consumer (the MCP server, `podium sync`, and the SDKs). The consumer applies no ingest rule to an overlay artifact and serves it as authored. The collision is neither rejected nor reported. The overlay is per-developer, is never ingested or shared, and exists for the local iteration loop, so a replacement affects only the developer who wrote it. Promoting the artifact to a shared layer subjects it to the §4.6 rules, and `podium lint` reports an `ARTIFACT.md` that the §4.6 no-inheritance rule or the §4.1 removed-type rule refuses. The MCP server applies no overlay package whose ID the user sources of its §4.7.11 consumer trust policy resolve to `require`, unless the user's `sync.yaml` or the machine file sets `defaults.attestation.overlay: allow`, and it skips every overlay package that breaks the §4.7.11 well-formed rule (§4.7.11 *User sources of the MCP server*).

The workspace local overlay is **orthogonal to the registry-side `local` source type** (§4.6): the workspace overlay is merged in by the consumer (MCP server, sync, or SDK) and is visible only to the developer running it, while a registry-side `local`-source layer is read by the registry process and surfaced to whichever identities the layer's visibility declaration allows.

To promote a workspace artifact to a shared layer, copy it into the appropriate Git repo (or registry-side `local` path), commit, and merge.

### 6.4.1 Local Search Index

When `LocalOverlayProvider` is configured, the MCP server maintains a local BM25 index over local-overlay manifest text. `search_artifacts` calls fan out to both the registry and the local index; the MCP server fuses results via reciprocal rank fusion before returning.

The default is BM25-only. Local artifacts have lower recall on semantic queries than registry artifacts, which is acceptable for the developer iteration loop where the goal is "find my draft," not "outrank everything else." Authors who want better local recall can configure the MCP server with an external embedding provider and a vector store via the `LocalSearchProvider` SPI (§9.1). Backends include `sqlite-vec` (embedded, single-file; matching the standalone registry's default in §13.10), a local pgvector instance, or a managed service (Pinecone, Weaviate Cloud, Qdrant Cloud). Cost and identity for any external service are the operator's to manage.

## 6.5 Cache

Disk cache at `${PODIUM_CACHE_DIR}/<sha256>/`. Two cache layers:

- **Resolution cache.** Maps `(id, "latest")` to `semver`. TTL 30s by default. Revalidated via HEAD on hit when `PODIUM_CACHE_MODE=always-revalidate`. A HEAD response that carries the §7.2 `X-Podium-Deprecation-Warning` header does not confirm the cached record: the MCP server fetches the artifact, and the deprecation members of that response reach the `load_artifact` result (§5). In `offline-first` and `offline-only`, a cached record carries the deprecation members of the response it was cached from.
- **Content cache.** Maps `content_hash` to manifest bytes + bundled resources. Forever (immutable by definition). A skill whose version the registry assigns is the exception for its version and its served `ARTIFACT.md`: after a purge lets the registry accept content it had rejected under a new registry-assigned version (§7.3.1), a cached record of that content reports the purged version and, for a skill with no `ARTIFACT.md`, the synthesized document that names it (§4.3.4). A HEAD revalidation and a `304` confirm the content hash only, so the record keeps reporting that version until the cache no longer holds it. A skill whose `SKILL.md` `metadata` carries a field that §4.3.4 lists under **Podium fields in `metadata`** is a second exception, for its sensitivity and its §4.7.10 delivery record: a record of it cached while the registry ran a release that resolved those fields differently from the release now serving it keeps reporting the cached sensitivity and delivery record until the cache no longer holds it, because a HEAD revalidation and a `304` confirm the content hash only. The changelog of a release that changes that resolution names the step that empties the cache. Its body and bundled resources are the bytes the registry serves.

Cache modes (set at server startup via `PODIUM_CACHE_MODE`):

- `always-revalidate` (default): HEAD-revalidate the resolution cache on every call.
- `offline-first`: use cached resolution and content if present; only call the registry on miss.
- `offline-only`: never call the registry; cache only.

A cached record is delivered only after it passes the §6.6 step-2 checks. When a cached record fails the §4.7.9 policy with `materialize.signature_invalid` in `always-revalidate` or `offline-first`, the MCP server treats it as a cache miss: it fetches the artifact from the registry without a validator, verifies that response, delivers it, and replaces the cached record with it. When that fetch cannot reach the registry, the load returns the §7.4 outcome for a cache miss in that mode: `network.registry_unreachable` in `always-revalidate`, and in `offline-first` the offline status with no artifact. The §7.4 degraded-network fallback runs the same checks on a cached record before it serves it, and a record that fails with `materialize.signature_invalid` is a cache miss there as well. A cached record that fails these checks is never delivered. In `offline-only` the MCP server does not treat such a record as a cache miss, which §7.4 answers with a structured cache-miss error; it refuses the load with `materialize.signature_invalid`. A delivery signature cached before a key rotation reaches this rule once the retired key leaves the consumer's verification key set (§4.7.10).

**Attestation cache.** The MCP server keeps each bundle it fetches for the §4.7.11 attestation check under `${PODIUM_CACHE_DIR}/attestations/<hex>`, named by the hexadecimal digits of its attestation digest, written through a temporary file and a rename, and in memory when the content cache is disabled. A cached bundle is used only when its attestation digest equals its name. The content cache keeps the `attestations` member of each cached response beside the record. A record delivered from the content cache, in every cache mode, on a revalidation match, on a `304`, and by the §7.4 degraded-network fallback, runs the request binding and the attestation check again on each delivery, with the request of the call it answers. A cached record that fails either is a cache miss under the rule above, in `always-revalidate` and `offline-first` and in the degraded-network fallback; in `offline-only` the load is refused with the failure's code, and a referenced bundle that is not cached is `materialize.attestation_missing`. A record cached before the content cache kept the `attestations` member carries none, so under a policy above `none` it is a cache miss.

Index DB: BoltDB or SQLite. `podium cache prune` removes content-cache entries and leaves the index DB unchanged.

**Revision marks.** The MCP server keeps a revision mark in its index DB for each registry and artifact ID: the greatest §4.7.10 ingest time it has accepted for a `latest` resolution of that artifact. The registry is identified by its `PODIUM_REGISTRY` URL with the scheme and host lowercased, a default port removed, and a trailing slash removed. The key names no tenant, so identities in different organizations that use one registry URL and one cache directory share a mark for an artifact ID. A `load_artifact` request whose `version` is empty and whose ID the §6.4 workspace overlay does not serve is a `latest` resolution. When the registry answers one with a full response body, the MCP server compares the served ingest time with a reference value and refuses the load with `materialize.stale_resolution` when the served value is lower. An equal value is accepted. The reference is the session reference for that artifact under the request's `session_id`, when one exists, and otherwise the mark. The session reference is the ingest time of the first `latest` answer for that artifact under that `session_id` that the MCP server accepted during its lifetime, where an accepted answer is a full response body that passed this check and was delivered, a cached record delivered on a revalidation match or a `304`, or a §5.0 resources-mirror answer that passed this check, which records the reference for the MCP server's own session because a resources read carries no `session_id`. The response to a `latest` request that carries `X-Podium-Read-Only` (§13.2.1) is compared the same way. A `latest` answer whose ingest time is absent or is not written as §4.7.10 states is refused the same way. A request that names a version, a range, or a content hash is never compared with the mark. A record served from the content cache, whether in `offline-first` or `offline-only`, on a revalidation match, on a `304`, or by the §7.4 degraded-network fallback, is neither compared nor advances the mark, because the index records a `latest` only after a fresh response passes this check. The resolution index is not keyed by registry, so after `PODIUM_REGISTRY` changes over one cache directory, a cache-served `latest` is not checked against the new key's mark. The check runs before the §4.4.1 gates, and the mark advances only in the index transaction that records the `latest` resolution, to the greater of the mark and the served value, so a load a later gate refuses leaves the mark and the session reference unchanged. A `latest` answer below the mark that the session comparison accepts is delivered and leaves both the mark and the index's `latest` entry unchanged. The §5.0 resources mirror runs the same comparison, records the session reference for the MCP server's own session when none exists, and never advances the mark. When the index DB cannot be opened, the MCP server holds its marks in memory for its lifetime. A stored mark that cannot be read is discarded and treated as absent.

`podium cache reset-revisions` deletes the marks persisted under a cache directory, optionally filtered by artifact ID, across every registry. It changes only the marks persisted in the index DB, and it fails while any MCP server holds that DB. Every MCP server that uses the cache directory must be stopped first, because a process that could not open the index DB keeps its marks in memory until it exits, and every process keeps its session references in memory until it exits. An operator runs it after a registry is restored from an earlier backup, after a purge or erasure removes the newest versions of an artifact, after an upgrade retires them under the §4.6 no-inheritance rule or the §4.1 removed-type rule, after the caller's view loses them, after a read replica that lagged the primary is promoted to primary, and after an identity in another organization loads an artifact ID that collides under the shared key, because each of these lowers the ingest time an honest registry serves for `latest`. Two honest decreases need no reset, and both clear with a new session. A session whose §4.7.6 pin the registry recorded on a lookup this MCP server process did not accept, such as a lookup made before the MCP server restarted, a lookup whose response did not arrive, a load a §4.4.1 gate refused, or a lookup the MCP server refused, keeps that pin. Its pinned answer is compared with the session reference when one exists and with the mark otherwise, and it is refused while it stays below that value. While the registry serves from a lagging replica in read-only mode (§13.2.1), a `latest` below the reference is refused, and the registry records the replica's answer as the session's pin. That pin outlives read-only mode, so the session stays refused for that artifact after the registry serves from the primary again; a session that made no `latest` lookup of the artifact while the replica lagged loads the current `latest` once read-only mode ends. A new session's first answer is the current `latest`. The host starts one by passing a new `session_id`, and a load that passes no `session_id` gets one when the MCP server restarts, because the MCP server's own session lasts for its process.

The mark protects against a party between the registry and the MCP server, such as a network attacker, a replaying proxy, or an intermediary HTTP cache, that serves an older, validly signed record for a `latest` resolution. It gives no protection against a party that can write `PODIUM_CACHE_DIR`, which can also roll back the cache or delete the mark, including in `offline-first` and `offline-only`, where the cache is the source of truth. The first `latest` answer for an artifact under a cache directory with no mark is accepted. Under `PODIUM_VERIFY_SIGNATURES=never`, a party on the path can rewrite the ingest time together with the delivery hash, so the check then refuses only a replay of an unmodified record. Only the MCP server keeps marks and session references, and only it compares ingest times (§4.7.10).

In contexts where the home directory is ephemeral, the host points `PODIUM_CACHE_DIR` at an ephemeral or shared volume.

## 6.6 Materialization

On `load_artifact(<id>)`, the registry returns the canonical manifest body inline (or via presigned URL if above the inline cutoff) and presigned URLs for bundled resources. Materialization on the MCP server runs in five steps:

1. **Fetch.** The MCP server downloads each resource (or reads it from the cache) into a temporary staging area. On 403/expired during fetch, retries with a fresh URL set (max 3 attempts, exponential backoff). A fetched body that fails the §4.7.10 step 6 check fails the load with `materialize.content_hash_mismatch` before anything is cached or written.
2. **Verify.** The MCP server recomputes the §4.7.10 delivery hash over the reconstituted record and compares it to the served `delivery_hash`. The comparison runs on every load the registry serves, for every artifact type, independent of `PODIUM_VERIFY_SIGNATURES` and of the artifact's sensitivity. A §6.4 workspace overlay load is served from the consumer's own filesystem, carries no delivery record, and is outside the comparison. A response with no `delivery_hash`, or one whose recomputed value differs, fails the load with `materialize.content_hash_mismatch` before any policy input is read out of the record, before the MCP server writes the load's event to its local audit sink (§8.3, with the §8.2 manifest-declared redaction applied), and before anything is cached, including the §6.5 resolution-cache entry for the requested `(id, version)`, or written. Each resource step 1 fetched was checked against the content hash its link carries, and that content hash is framed into the record, so the comparison covers every fetched byte. The MCP server then applies the §4.7.9 verification policy to `(delivery_hash, delivery_signature)`. Server-source `podium sync` (§7.5) and the language SDKs (§7.6.3) run the same delivery-hash comparison by the §4.7.10 procedure and apply their own §4.7.9 policy. For a `latest` resolution delivered from a registry response body, the §6.5 revision-mark check runs after the delivery-hash comparison and the §4.7.9 policy and before the MCP server writes the load's event to its local audit sink, before any §4.4.1 gate, and before anything is cached or written. A server-source consumer does not recompute the §4.7.6 content hash, which names the stored pre-merge artifact rather than the served record. After the §4.7.9 policy, the MCP server runs the §4.7.11 request binding, the well-formed rule, and the attestation check, with the requested ID and pin of the call as it sent them: the trimmed `id` and `version` arguments of `load_artifact`, and the ID of the resource URI with no pin for a §5.0 resources read. A requested ID that breaks the well-formed rule is refused before the request is sent. A failure refuses the load with its §6.10 code and `details.constraint`, before the audit event, any gate, the cache, the resolution-cache entry of the requested `(id, version)`, or any write; a failure of the attestation check under `warn` is delivered with its warning text in `attestation_warning` (§6.1.1). A record served from the §6.5 content cache runs the same checks, and a cached record that fails the signature check, the request binding, or the attestation check is handled by the §6.5 cache-miss rule. Bundle contents (scripts, configs, SBOMs) are not introspected; vulnerability scanning is a CI/CD concern per §1.1.
3. **Adapt.** The configured `HarnessAdapter` (§6.7) translates the canonical artifact into the harness's native layout (file names, frontmatter conventions, directory structure) without changing the underlying bytes of bundled resources unless the adapter declares it needs to.
4. **Hook.** Configured `MaterializationHook` plugins (§9.1) run in declared order over the adapter's output, with read+rewrite access to per-file bytes plus the manifest for context. Each hook can rewrite a file, drop it, or emit warnings; the next hook receives the previous hook's output. No-op when no hooks are configured. Hooks share the adapter sandbox contract (§6.7): no network, no subprocess, no writes outside the materialization destination.
5. **Write.** The MCP server writes the adapted output atomically to a host-configured destination path (`.tmp` + rename), ensuring the destination either contains a complete copy or nothing. A directory on the way to a written path may be a symbolic link only when it resolves inside the destination, and a written path that fails the §7.5.3 rule for recorded paths as named or once its directory links resolve, such as a path under `.git` or one a directory link carries into the sync state under `.podium/`, fails the write before anything is written. Each temporary is created exclusively, so an existing name at a temporary path, a symbolic link included, is never written through; a leftover regular temporary is removed first, and any other file there fails the write. A config-merge or inject target that is a symbolic link is followed when it resolves to a regular file inside the destination whose path passes the §7.5.3 rule for recorded paths: the merge reads and rewrites that file and leaves the link in place, so a workspace that links `GEMINI.md` to `AGENTS.md` keeps the link. A target link that names an absent file is followed when the directory of that file exists inside the destination and the file's path passes the same rule; the write creates the file and leaves the link in place. A target link that resolves outside the destination, into `.git`, or into the sync state under `.podium/`, or that names an absent file in a directory that is absent or outside the destination, fails the write. A path under a `.podium` directory that is a symbolic link fails the write, and so does the baseline §4.4.1 sandbox profile the MCP server writes under `.podium/`. `podium sync` writes through the same writer (§7.5.3, §7.8).

**Shared files.** A `load_artifact` writes the output of one artifact, so the write reconciles only that artifact's contribution to a shared inject or config-merge file (§6.7). In each shared file the write touches, it replaces the loaded artifact's earlier Podium-managed block or Podium-owned entry and leaves the blocks and entries of every other artifact in place, so successive loads of different artifacts accumulate in the file and a re-load of an artifact at a new version leaves one copy of its block or entry. `podium sync` writes its whole selection in one batch and reconciles every Podium-owned block and entry in the files it writes (§7.5). The MCP server removes no block or entry other than the loaded artifact's own, so a block or entry an earlier load wrote stays in the file until the same artifact is loaded into that file again, a `podium sync` rewrites the file, or the operator deletes it. This holds when the artifact was later removed, left the caller's view, or no longer writes to that file.

The destination path comes from the host, either via `PODIUM_MATERIALIZE_ROOT` or per-call in the `load_artifact` arguments.

When `PODIUM_HARNESS=none` (the default), step 3 is a no-op: the canonical layout is written directly. Hosts that want raw artifacts (build pipelines, evaluation harnesses, custom scripts) leave the adapter unset. The hook step (4) runs whether or not an adapter is configured.

### 6.6.1 Output Ownership

A consumer writes the output of a record where its adapter places it, and the built-in adapters build that place from the last segment of the artifact ID: `finance/close-books` and `personal/close-books` both adapt to `.claude/skills/close-books/` under the `claude-code` adapter. The output ownership rule keeps an ID under one §4.7.11 consumer trust policy rule from replacing or joining the output that an ID under another rule of the same or a stricter mode holds. It applies to every write of adapted output: `podium sync` for each `kind: workspace` target (§7.5), the render of a `kind: marketplace` target (§7.8), the MCP server write of §6.6 step 5, and the materialize calls of the SDKs (§7.6.3). The comparison runs before anything is written.

**Output units.** An *output unit* of a record is a file path that its adapter output writes whole, a named entry that it adds to a shared file, or a directory that it owns. Paths are relative to the destination root and are taken after any materialization hook has run.

- A *named entry* is an entry that a record adds to a shared file under a name: a key path that a JSON merge fragment records in its `x-podium` index, such as `mcpServers.<name>` in `.mcp.json` and `mcp.<name>` in `opencode.json`, and a table that an inject block of a TOML file opens below a top-level table, such as `[mcp_servers.<name>]` in `.codex/config.toml`. Entry names are compared as the format reads them, the parsed TOML key and the parsed JSON member name, so a quoted TOML key `"db"` is the key `db`. An inject block itself is keyed by the artifact ID, and an array of tables and a hook handler tagged with the artifact ID are the artifact's own; none of them is a named entry. A file that a §6.7 config merge or inject shares between artifacts by design is not a unit; its named entries are.
- An *owned directory* is a directory that an adapter writes for one artifact alone: the skill directory of a skill, such as `.claude/skills/<name>/`, a per-artifact tree that carries the full ID, `.claude/podium/<id>/` and `.podium/resources/<id>/`, and `<id>/` in the `none` adapter. A file belongs to the innermost owned directory that contains it, so a nested artifact (§4.2) owns a directory inside the directory of the artifact that contains it.
- The adapter states the named entries and the owned directories of its output (§6.7). An adapter that states none protects each file it writes and nothing beside them.

**Folded form.** Paths and entry names are compared in a folded form. Each path segment loses the code points that HFS+ ignores in a name (§4.2) and its trailing `.` and space characters, and is then folded to NFC(casefold(NFD(x))) with the full case folding of `CaseFolding.txt` (status C and F), the canonical caseless match of Unicode chapter 3 (D145) with a final composition. Case folding after the decomposition gives one value for names that differ only in the order of their combining marks, such as U+1F80 and U+03B1 U+0345 U+0313, which APFS treats as one name. The fold approximates the name matching of a file system that ignores case or normalization, so two IDs that differ in letter case or in Unicode composition conflict on every platform. Every implementation computes it over the data of one pinned Unicode version, 17.0.0, from a table generated from that version, and checks itself against the vector file `test/vectors/fold.json`. A code point unassigned in the pinned version folds to itself.

**Contested units.** Two IDs *contest* a unit when they resolve to different policy rules (§4.7.11) and both write one file path, both add one named entry to one file, both own one directory, one writes a file that belongs to a directory the other owns, or one writes a file at a path that the output of the other uses as a directory. The comparison covers the records of the run. Only a delivered record claims a unit: one that passed the request binding and, under a rule above `none`, the attestation check, or one that the consumer delivers with a warning under `warn`. A record that passed the §4.7.10 delivery check, the request binding, and the well-formed rule, and that the attestation check refused under a `require` rule, *blocks* each unit that its adapter output would write: the comparison treats a blocked unit as a unit that the refused ID claims without holding it, and the refused ID writes nothing, takes no unit, and removes no output. The modes are ordered `require`, `warn`, `none`, and the order of the rules in a policy file plays no part. An ID *holds* a unit when the output of an earlier write at the destination recorded the unit under that ID. The outcome follows the modes of the two rules:

- *One mode is `require` and the other `warn` or `none`.* The ID under `require` keeps the unit, or takes it where the other ID holds it. The other ID is skipped.
- *Both modes are `require`.* The ID that holds the unit keeps it and the other is skipped. Where neither holds it, both are skipped and nothing is written at the unit.
- *The stricter mode is `warn`.* The consumer writes as it does without the rule and reports the contest as a warning.
- *Both modes are `none`.* The consumer writes as it does without the rule.

Two IDs that resolve to one rule contest nothing outside a §7.8 render, and the later record of a sync replaces the earlier one. A skipped ID gets none of its output written, and the consumer reports `materialize.output_conflict` with `details.constraint` `file`, `entry`, or `directory`. Its earlier output stays where it is, and a sync keeps its lock entries as it keeps those of a refused record (§7.5). An operator resolves a skip by renaming one artifact or by excluding one ID from the scope of the target (§7.5.1).

**Reserved paths.** No output unit lies under `.podium/` at the destination root in folded form, apart from a unit inside `.podium/resources/<id>/`, the per-artifact tree of its own ID, no unit uses `.podium` as a file name, and no unit has a `.git` segment in folded form. The reservation covers the output record, its lock, the sync lock, `sync.yaml`, `sync.local.yaml`, the workspace overlay of §6.4, and the change summary of §7.8. It is the §7.5.3 rule for recorded paths applied to the units before any write and in folded form. Every consumer other than a §7.8 render skips a record whose output would break it, with `materialize.output_conflict` and `details.constraint: "reserved_path"`, so none of the files of that record is written.

## 6.7 Harness Adapters

The `HarnessAdapter` translates a canonical artifact into the format a specific harness expects. It runs at materialization time on the MCP server, between fetch and write. Beside the files of its output, an adapter states the owned directories and the named entries of that output, as lists of strings, which the §6.6.1 output ownership rule compares. The built-in adapters state the skill directory of a skill, the per-artifact trees `.claude/podium/<id>/` and `.podium/resources/<id>/` that hold a file of the output, `<id>/` for the `none` adapter, and the entries they merge or inject, including the tables of the Codex inject block.

**Supported harnesses.** The harnesses below ship with a built-in adapter. Each adapter value is selected via `PODIUM_HARNESS` (or via the per-call `harness:` argument). For per-harness specifics about skills, hooks, plugins, and other harness-native concepts, refer to the harness's own documentation; the harness's documentation is the source of truth.

| Adapter value    | Harness | Documentation |
| ---------------- | --- | --- |
| `none`           | Generic / raw output. No harness-specific translation. | n/a |
| `claude-code`    | Anthropic Claude Code (CLI). | [code.claude.com/docs](https://code.claude.com/docs/) |
| `claude-desktop` | Anthropic Claude Desktop (desktop chat app). | [claude.com/download](https://claude.com/download), [Skills in Claude](https://support.claude.com/en/articles/12512180-use-skills-in-claude) |
| `claude-cowork`  | Anthropic Claude Cowork (web product for organizations, claude.ai). | [claude.com/plugins](https://claude.com/plugins), [Manage Cowork plugins](https://support.claude.com/en/articles/13837433-manage-claude-cowork-plugins-for-your-organization) |
| `cursor`         | Cursor IDE. | [cursor.com/docs](https://cursor.com/docs) |
| `codex`          | OpenAI Codex (CLI and IDE). | [developers.openai.com/codex](https://developers.openai.com/codex) |
| `gemini`         | Google Gemini CLI. | [geminicli.com/docs](https://geminicli.com/docs) |
| `opencode`       | OpenCode. | [opencode.ai/docs](https://opencode.ai/docs) |
| `pi`             | Pi (pi-mono coding agent). | [github.com/badlogic/pi-mono](https://github.com/badlogic/pi-mono/tree/main/packages/coding-agent) |
| `hermes`         | Hermes Agent (Nous Research). | [hermes-agent.nousresearch.com/docs](https://hermes-agent.nousresearch.com/docs/) |

The adapter set grows as new harnesses appear. Custom adapters register through the `HarnessAdapter` SPI (§9.1).

**Adapter outputs.** Each adapter writes an artifact into the target harness's native location for that type, using one of these mechanisms:

- **Standalone file.** The artifact becomes a discrete file, or a skill folder, that the harness discovers natively. This covers most cells in the matrix below.
- **Bundled resources.** A skill's `scripts/`, `references/`, and `assets/` subfolders ship verbatim inside the skill's native folder. Reference material that belongs to a skill travels this way as part of the skill package (§4.4); it is not a separate artifact.
- **Inject.** The artifact body is merged into a shared always-loaded instruction file (`AGENTS.md` or `GEMINI.md`) between Podium-managed markers, so a later sync reconciles only Podium's section and leaves the rest of the file intact. A `load_artifact` reconciles only the loaded artifact's block and leaves the blocks of other artifacts in place (§6.6). A line of the body that would read as a begin or an end marker in the comment style of the file is written with a backslash before the colon that follows `podium`, so a body cannot close its own block early or open a block under the key of another ID (§6.6.1).
- **Config-merge.** A `hook` or `mcp-server` artifact is merged into the harness's shared configuration file as a Podium-owned entry keyed by the artifact ID. The adapter emits a structured fragment and the materialization layer performs the read-merge-write, so the operator's other entries are preserved and removing the artifact removes its entry. A `load_artifact` reconciles only the loaded artifact's entries and leaves the entries of other artifacts in place (§6.6).

**Adapter modes.** An adapter has a project-files mode and, for a harness with a git-repo distribution, a marketplace mode. The project-files mode runs when `podium sync` renders a `kind: workspace` target, writing the harness's native project-level files into a workspace, and the MCP server consumes it through `load_artifact`. The target-path table below grades the project-files mode. A harness with a git-repo distribution also has a marketplace, extension, package, or tap mode selected when `podium sync` renders a `kind: marketplace` target (§7.8), which renders the catalog into a repository the harness imports. The `claude-cowork` project-files materialization no longer emits the plugin and marketplace layout; that layout moves to publishing (§7.8), and `claude-cowork` consumes the published Claude marketplace.

A `✗` cell means the harness has no native concept for that type, or the only native location is outside the materialization target. Materialization writes project-level files only, so a surface that exists solely at user or operating-system scope is `✗` here. The §6.7.1 capability matrix grades each `✗` cell. When an artifact declares `target_harnesses:`, ingest lint errors against a `✗` cell for a named harness and warns against a `⚠` cell. When `target_harnesses:` is absent, ingest stays permissive and the `✗` cell is enforced at materialization (§6.9) against the harness the artifact loads onto. An author scopes a non-portable artifact to the harnesses it supports with `target_harnesses:`.

A skill whose `invocation` is `user` (§4.3.4) materializes as the row `skill` (`invocation: user`) below states. The `claude-code`, `cursor`, and `pi` adapters write the skill's `SKILL.md` with the top-level key `disable-model-invocation: true`. The `codex` adapter writes the skill's `SKILL.md` and, beside it, an `agents/openai.yaml` whose `policy.allow_implicit_invocation` is the YAML boolean `false`. An authored control that agrees is kept, and one that contradicts `invocation: user` is overridden. The `codex` adapter keeps every other key of an authored `agents/openai.yaml`, replaces a `policy` value that is not a mapping with a mapping that holds only `allow_implicit_invocation: false`, and replaces an authored file that does not parse as YAML, including a file that repeats a mapping key, or that is not a mapping with a file that holds only that policy, so a malformed file fails no materialization and the materialized file holds exactly one `allow_implicit_invocation`. A skill whose `invocation` is `any` materializes as the `skill` row states, with any harness control its author wrote kept unchanged. A harness's documentation is the source of truth for how it honors the control. The `opencode` and `gemini` adapters write no user-only skill control. They write the native command file in the `skill` (`invocation: user`) row below instead, and the skill's bundled resources go to `.podium/resources/<artifact-id>/`. The `opencode` command file is the skill's `SKILL.md` with `compatibility` derived as §4.3.4 states for every adapter that writes a skill's `SKILL.md`, and the `gemini` command file carries the skill's description and body in Gemini's TOML command format.

The `claude-code` adapter writes a skill's resolved `when_to_use` (§4.3.4) as a top-level `when_to_use` string in the skill's `SKILL.md` when the authored `SKILL.md` carries no top-level `when_to_use` key, and keeps an authored key unchanged. Claude Code reads the key as additional context for when to invoke the skill. The other adapters write no top-level `when_to_use`.

The target for each type, by adapter (paths are project-relative; `<n>` is the artifact's leaf name):

| Type         | claude-code               | claude-desktop | claude-cowork        | cursor                     | codex                  | opencode                    | gemini                     | pi                  | hermes                |
| ------------ | ------------------------- | -------------- | -------------------- | -------------------------- | ---------------------- | --------------------------- | -------------------------- | ------------------- | --------------------- |
| `skill`      | `.claude/skills/<n>/SKILL.md` | ✗          | ✗ | `.cursor/skills/<n>/SKILL.md` | `.agents/skills/<n>/SKILL.md` | `.opencode/skills/<n>/SKILL.md` | `.gemini/skills/<n>/SKILL.md` | `.pi/skills/<n>/SKILL.md` | ✗                |
| `skill` (`invocation: user`) | `.claude/skills/<n>/SKILL.md` | ✗ | ✗ | `.cursor/skills/<n>/SKILL.md` | `.agents/skills/<n>/SKILL.md` and `.agents/skills/<n>/agents/openai.yaml` | `.opencode/commands/<n>.md` | `.gemini/commands/<n>.toml` | `.pi/skills/<n>/SKILL.md` | ✗ |
| `agent`      | `.claude/agents/<n>.md`   | ✗              | ✗      | `.cursor/agents/<n>.md`    | `.codex/agents/<n>.toml` | `.opencode/agents/<n>.md` | `.gemini/agents/<n>.md`    | ✗                   | ✗                     |
| `rule`       | `.claude/rules/<n>.md`    | ✗              | ✗ | `.cursor/rules/<n>.mdc`    | `AGENTS.md` (inject)   | `AGENTS.md` (inject)        | `GEMINI.md` (inject)       | `AGENTS.md` (inject) | `.cursor/rules/<n>.mdc` |
| `hook`       | `settings.json` (cfg)     | ✗              | ✗   | `.cursor/hooks.json` (cfg) | `config.toml` (cfg)    | ✗                       | `settings.json` (cfg)      | ✗                   | ✗                     |
| `mcp-server` | `.mcp.json` (cfg)         | ✗              | ✗          | `.cursor/mcp.json` (cfg)   | `config.toml` (cfg)    | `opencode.json` (cfg)       | `settings.json` (cfg)      | ✗                   | ✗                     |

`none` writes the canonical layout (`ARTIFACT.md`, `SKILL.md`, and bundled resources) without translation. It omits the served `ARTIFACT.md` when its bytes equal the synthesized document of §4.3.4 for the version that document names, which covers a skill with no `ARTIFACT.md` and an authored `ARTIFACT.md` identical to that document. The config-merge targets resolve to the harness's project-scope config file: `.claude/settings.json`, `.cursor/hooks.json` and `.cursor/mcp.json`, `.codex/config.toml`, `.gemini/settings.json`, and root `opencode.json`.

Notes on partial and migrating surfaces:

- Codex custom prompts are user-scope (`~/.codex/prompts/`) and are being folded into skills. Codex has no project-scope command file, so a user-invoked skill reaches Codex as a skill with its `agents/openai.yaml`.
- Hermes reads project-level `.cursor/rules/*.mdc`, `AGENTS.md`, and `.cursorrules`, so its `rule` output reuses the Cursor `.mdc` format. Its skill, hook, and MCP surfaces live under user-scope `~/.hermes/`, so they are `✗` for project-level materialization.
- Claude Desktop configures MCP servers at user or operating-system scope (`claude_desktop_config.json`, or a `.mcpb` bundle) and exposes no project-level surface, so project materialization produces no Claude Desktop output. Configure it out of band.
- OpenCode hooks are JavaScript or TypeScript plugin modules and Pi hooks are extension code, so `hook` is `✗` for both.

**Harness distribution formats.** A harness with a git-repo distribution is a publish target for marketplace publishing (§7.8). The table records each harness's distribution and the fixed location of its repository manifest. It records the distribution location per harness and is not graded, so it is separate from the §6.7.1 capability matrix.

| Harness | Git-repo distribution | Manifest (fixed location) | Components | Publish target |
| --- | --- | --- | --- | --- |
| `claude-code`, `claude-desktop`, `claude-cowork` | marketplace, shared format | `.claude-plugin/marketplace.json` (root) | `skills/`, `agents/`, `hooks/`, and `.mcp.json` | yes (one Claude marketplace) |
| `codex` | marketplace | `.agents/plugins/marketplace.json` (root) | `skills/`, `hooks/hooks.json`, `.app.json`, and `.mcp.json` | yes |
| `cursor` | team marketplace | `.cursor-plugin/marketplace.json` (root) | `skills/`, `rules/*.mdc`, and `mcp.json` | yes |
| `gemini` | extension | `gemini-extension.json` (root); one extension per repository | `commands/*.toml`, the context file, and `mcpServers` | yes |
| `pi` | git package | root `package.json` with a `pi.skills` array and a `pi-package` keyword | `skills/<name>/SKILL.md` | yes |
| `hermes` | skills tap | no root manifest; skills discovered under `skills/` | `skills/<name>/SKILL.md` with `references/`, `scripts/`, and `assets/` | yes |
| `opencode` | none (npm packages only) | n/a | n/a | no |
| `none` | none (raw canonical output) | n/a | n/a | no |

Claude Code, Claude Desktop, and Claude Cowork read the same `.claude-plugin/marketplace.json`, so one Claude marketplace serves all three. The Claude, Codex, and Cursor manifests sit at distinct fixed locations, so they do not collide and can coexist in one repository, each read only by its own harness. OpenCode distributes through npm packages and `none` writes raw canonical output, so neither is a publish target.

`claude-cowork` is a publish consumer of the Claude marketplace and has no project-scope materialization output. A `skill`, `agent`, `rule`, `hook`, or `mcp-server` artifact on `claude-cowork` is a `✗` cell, which both `podium sync` and `load_artifact` fail per §6.9. A cowork user obtains those artifacts by importing the published Claude marketplace.

**What an adapter does.** Mechanical translation:

- Frontmatter mapping (canonical fields → harness equivalents)
- Prose body composition (canonical body → harness's system-prompt section)
- Resource layout (bundled resources → paths the harness expects)
- Type-specific behavior (`type: skill` → skill; `type: agent` → agent definition)

**What an adapter does not do.** Adapters do not invent semantics. Fields the harness has no equivalent for are left out (or carried in an `x-podium-*` extension namespace if the harness tolerates one).

**Plugin descriptor.** The adapter input carries a plugin descriptor: the plugin name, an optional description, and the harness subtree prefix. A marketplace emitter (§7.8) uses it to render an artifact into a named plugin under the harness subtree and to contribute the per-plugin manifest entry keyed by the plugin name. The project-files mode leaves the descriptor unset.

**Configuration per call.** Hosts can override the harness for a single `load_artifact` call by passing `harness: <value>` in the call arguments.

**Adapter sandbox contract.** Adapters MUST be no-network, MUST NOT write outside the materialization destination, MUST NOT spawn subprocesses. Enforced where Go runtime restrictions allow; documented as the contract for community adapters; conformance suite includes negative tests.

**Cache behavior.** The cache stores canonical artifact bytes (§6.5). Adapter output is regenerated on each materialization by default. An optional in-memory memo cache keyed on `(content_hash, harness)` with 5-minute TTL is enabled for sessions that load the same artifact repeatedly.

**Conformance test suite.** Every built-in adapter is covered by the §11 materialization suite: a canonical artifact set is materialized through each adapter, the exact harness-native output is pinned (paths and file contents) against golden files, each produced file is checked to parse and satisfy the target harness's config schema (JSON config keys, TOML tables, `SKILL.md` and `.mdc` frontmatter), and re-materialization into the same tree is asserted idempotent. Driving a real harness binary against the materialized output to spawn an agent end-to-end is an opt-in integration check that runs only where the harness binary is available.

**Versioning.** Adapter behavior is versioned alongside the MCP server binary. Profile and harness combinations that need a newer adapter behavior pin a minimum MCP server version; older binaries refuse to start.

### 6.7.1 The Author's Burden

Adapters can only translate features the target harness supports. Authors who use harness-specific features will get degraded materializations elsewhere.

Two mitigations:

1. **Core feature set.** A documented subset of canonical fields and patterns that the project-scope adapters support natively. Authors writing to the core feature set get author-once, load-anywhere materialization across the harnesses with a project-level surface. A harness configured out of band (claude-desktop has no project-scope surface) sits outside this subset, so an artifact that targets it relies on `target_harnesses:` rather than the core set.
2. **Capability matrix.** A compatibility table maintained alongside the adapters. Ingest-time lint surfaces capability mismatches: "field `X` is used but adapter `cursor` cannot translate it."

Authors who must use a non-portable feature can declare `target_harnesses:` in frontmatter to opt out of cross-harness materialization for that artifact.

**Capability matrix (maintained in sync with adapter implementations).** Legend: ✓ supported natively, ⚠ supported via fallback (ingest lint warns when a declared `target_harnesses:` names the harness, and materialization emits the degraded fallback), ✗ not supported (ingest lint errors when a declared `target_harnesses:` names the harness, and materialization onto that harness otherwise fails per §6.9). When `target_harnesses:` is absent, ingest applies no capability diagnostic and the per-harness grade is enforced at materialization. The matrix grades type-level materialization, frontmatter-field fidelity, and the `rule_mode`, `hook_event`, and `invocation: user` rows. `rule` and `hook` are graded by their dedicated rows rather than a type row.

Type materialization (can the harness materialize an artifact of this type at project scope):

| Type         | claude-code | claude-desktop | claude-cowork | cursor | codex | opencode | gemini | pi  | hermes |
| ------------ | ----------- | -------------- | ------------- | ------ | ----- | -------- | ------ | --- | ------ |
| `skill`      | ✓           | ✗              | ✗             | ✓      | ✓     | ✓        | ✓      | ✓   | ✗      |
| `agent`      | ✓           | ✗              | ✗             | ✓      | ✓     | ✓        | ✓      | ✗   | ✗      |
| `mcp-server` | ✓           | ✗              | ✗             | ✓      | ✓     | ✓        | ✓      | ✗   | ✗      |

Frontmatter-field fidelity, measured on a `type: agent` carrier (does the field survive the harness's agent output):

| Field              | claude-code | claude-desktop | claude-cowork | cursor | codex | opencode | gemini | pi  | hermes |
| ------------------ | ----------- | -------------- | ------------- | ------ | ----- | -------- | ------ | --- | ------ |
| `description`      | ✓           | ✗              | ✗             | ✓      | ✓     | ✓        | ✓      | ✗   | ✗      |
| `mcpServers`       | ✓           | ✗              | ✗             | ✓      | ✗     | ✓        | ✓      | ✗   | ✗      |
| `delegates_to`     | ✓           | ✗              | ✗             | ✓      | ✗     | ✓        | ✓      | ✗   | ✗      |
| `requiresApproval` | ✓           | ✗              | ✗             | ✓      | ✗     | ✓        | ✓      | ✗   | ✗      |
| `sandbox_profile`  | ✓           | ✗              | ✗             | ✓      | ✗     | ✓        | ✓      | ✗   | ✗      |

A field row records whether the value survives the harness's agent materialization. The pass-through `.md` agents (claude-code, cursor, opencode, gemini) preserve every field; the Codex TOML agent keeps `name` and `description` and drops the rest; a harness with no project-level agent surface (claude-desktop, claude-cowork, pi, hermes) drops the row.

Rule modes (`type: rule`), hook events (`type: hook`), and skill invocation (`type: skill`):

| Capability            | claude-code | claude-desktop | claude-cowork | cursor | codex | opencode | gemini | pi  | hermes |
| --------------------- | ----------- | -------------- | ------------- | ------ | ----- | -------- | ------ | --- | ------ |
| `rule_mode: always`   | ✓           | ✗              | ✗             | ✓      | ✓     | ✓        | ✓      | ✓   | ✓      |
| `rule_mode: glob`     | ✓           | ✗              | ✗             | ✓      | ⚠     | ⚠        | ⚠      | ⚠   | ✓      |
| `rule_mode: auto`     | ⚠           | ✗              | ✗             | ✓      | ⚠     | ⚠        | ⚠      | ⚠   | ✓      |
| `rule_mode: explicit` | ⚠           | ✗              | ✗             | ✓      | ⚠     | ⚠        | ⚠      | ⚠   | ✓      |
| `hook_event` (any)    | ✓           | ✗              | ✗             | ⚠      | ✓     | ✗        | ✓      | ✗   | ✗      |
| `invocation: user`    | ✓           | ✗              | ✗             | ✓      | ✓     | ⚠        | ⚠      | ✓   | ✗      |

A rule mode is ✓ where the adapter produces native per-file or per-mode scoping, and ⚠ where the rule degrades to an always-loaded block. Cursor and Hermes write `.cursor/rules/*.mdc`, which carry every mode natively. Claude Code writes `.claude/rules/` files: `always` loads at launch (native), `glob` uses the native `paths:` list (native), and `auto` and `explicit` fall back to a load-always file because Claude Code has no description-attach or mention-only rule mode. The `AGENTS.md` and `GEMINI.md` inject harnesses (codex, opencode, gemini, pi) honor `always` natively and degrade the scoped modes to the always-loaded block.

The `invocation: user` row is ✓ where the adapter writes the harness's user-only skill control, ⚠ where it writes the harness's native command file instead, and ✗ where the harness has no project-scope skill surface. It grades adapter output, and the harness determines runtime behavior.

The `hook_event` row summarizes hook support at the field level. Per-event coverage (which canonical events from §4.3.5 each adapter translates) is tracked in the adapter implementation rather than in this spec; the row marks ✓ when the adapter config-merges the common events (`session_start`, `session_end`, `pre_tool_use`, `post_tool_use`, `stop`, `pre_compact`) and ⚠ when only a subset translates. Cursor is ⚠ because it exposes per-category subtype events (`beforeShellExecution` and the like) rather than the generic tool events. For the harness's own current event surface, refer to the harness's documentation.

## 6.8 Process Model

The MCP server is a stdio subprocess spawned by its host. The host is responsible for lifecycle: it spawns the server, and it ends the server by closing the server's standard input or by sending SIGINT or SIGTERM. Once the server has finished starting, which it does before it reads its first request, it ends when its standard input reaches end-of-file and when it receives SIGINT or SIGTERM. A SIGINT or SIGTERM that arrives while the server is starting ends it by the signal's default action, before it has dispatched any request or written any audit record. On either signal after startup it dispatches no further request and does not wait for a tool call in progress. In each case it then flushes its local audit stream as §8.3 states, when `PODIUM_AUDIT_SINK` (§6.2) enables one, and exits with status 0. §8.3 states which audit events a tool call still in progress records. A SIGINT or SIGTERM that arrives during the flush does not shorten it. SIGKILL and other forced terminations end the server without the flush, which §8.3 defines as an abnormal exit.

- **Developer hosts.** One subprocess per workspace, spawned when the workspace opens and torn down when the workspace closes.
- **Managed agent runtimes.** One subprocess per session, spawned by the runtime's bootstrap glue alongside the agent.

## 6.9 Failure Modes

| Failure                                       | Behavior                                                                                                                                                    |
| --------------------------------------------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Registry offline                              | Serve from cache a record that passes the §6.6 step-2 checks (§6.5); return explicit "offline" status on fresh `load_domain` / `search_domains` / `search_artifacts`.                                                             |
| Workspace overlay path missing                | Skip the workspace local overlay; warn once.                                                                                                                |
| Auth token expired (`oauth-device-code`)      | Trigger refresh; if interactive refresh required, surface in tool response with reauth instructions via MCP elicitation.                                    |
| Auth token expired (`injected-session-token`, `oidc-jwt`) | Reject with `auth.token_expired`. The host's runtime is responsible for refresh; under `oidc-jwt` a gateway-forwarded token is replaced by the gateway, and a browser session is renewed by signing in again (§6.3.4). |
| Untrusted runtime (`injected-session-token`)  | Reject with `auth.untrusted_runtime`. The deployment adds the runtime's signing key to the registry's trusted key set (§6.3.2) and restarts the registry. |
| Untrusted token (`oidc-jwt`)                  | Reject with `auth.untrusted_token`. The token failed signature, `iss`, or `aud` validation against the accepted issuers and the configured audiences (§6.3.3), in either accepted credential location.                       |
| Verified token names no tenant (`oidc-jwt`)   | Reject with `auth.tenant_unknown`. The token verified, but its `org_id` names no provisioned tenant on a multi-tenant registry.                              |
| Cross-site browser-origin evidence on a state-changing request, or a browser sign-in callback whose pre-authorization transaction does not validate | Reject with `403` `auth.csrf_invalid`. §6.3.4 states each predicate. |
| Browser sign-in code exchange refused by the IdP | Reject with `502` `auth.exchange_failed`. The IdP answered the exchange and refused it; the operator checks the configured client credential and the registered redirect URI (§6.3.4). |
| Visibility denial on a call                   | Return a structured error naming the unreachable resource (without leaking the layer's existence); log to the registry audit stream as `visibility.denied`. |
| Materialization destination unwritable        | Fail the `load_artifact` call with a structured error; nothing partial is left on disk.                                                                     |
| Signature verification failure | Fail with `materialize.signature_invalid`; do not write to disk. The check runs before any gate reads the manifest (§6.6 step 2). A record served from the §6.5 content cache that fails this check is handled by the §6.5 cache-miss rule. |
| Required signature absent | Fail with `materialize.signature_missing`; do not write to disk. Required on every registry-served artifact under `always` |
| A policy above `never` and no verification material | Refuse to start with `config.signature_provider_unavailable`, naming each source tried. Applies to `noop` under any such policy, and to `registry-managed` when `PODIUM_SIGNATURE_VERIFY_KEY` is unset and the key file does not resolve, or `PODIUM_SIGNATURE_VERIFY_KEY` is set to a non-empty value and an entry is empty or does not decode to an Ed25519 public key (§6.2). The consumer supplies material or sets `PODIUM_VERIFY_SIGNATURES=never` |
| Delivery-hash mismatch at the §6.6 step-2 check, a fetched body that fails the §4.7.10 step 6 check at step 1, or a response that fails §4.7.10 steps 1 to 4 | Fail with `materialize.content_hash_mismatch`; do not cache and do not write to disk. |
| Latest resolution older than the revision mark | Fail with `materialize.stale_resolution`; do not cache, index, or write to disk. The envelope names the artifact, the served version, the served artifact revision, and the reference revision the answer was compared with, which is the session reference or the mark (§6.5). A pinned request is never compared with the mark. |
| Unknown `PODIUM_HARNESS` value                | Refuse to start; CLI lists the available adapter values.                                                                                                    |
| Adapter cannot translate an artifact          | Fail with structured error naming the missing translation; suggest `harness: none` for raw output.                                                          |
| Binary version mismatch with host caller      | Refuse to start; host's CLI prompts an update.                                                                                                              |
| MCP protocol version mismatch                 | Negotiate down to host's max supported MCP version; if no compatible version, fail with `mcp.unsupported_version`.                                          |
| Quota exhausted                               | Structured error (`quota.storage_exceeded` etc.); operation rejected.                                                                                       |
| Runtime requirement unsatisfiable             | When the host advertises runtime capabilities or opts into enforcement (§4.4.1), fail with `materialize.runtime_unavailable`; lists the unsatisfied requirement. |

Server-source `podium sync` and the language SDKs surface the signature, delivery-hash, and verification-material failures above with the same codes, as §7.5 and §7.6.3 state.

## 6.10 Error Model

All errors use a structured envelope:

```json
{
  "code": "auth.untrusted_runtime",
  "message": "Runtime 'managed-runtime-x' is not registered with the registry.",
  "details": { "runtime_iss": "managed-runtime-x" },
  "retryable": false,
  "suggested_action": "Add the runtime's signing key with 'podium admin runtime register --keys-file', then restart the registry."
}
```

The registry-process providers (§6.3.3) add `auth.*` codes. `auth.token_expired` reports an expired `injected-session-token` token, or an expired `oidc-jwt` token in either accepted credential location; it carries no `details`, because the expiry is reported without an issuer field:

```json
{
  "code": "auth.token_expired",
  "message": "The authenticated token has expired.",
  "retryable": false,
  "suggested_action": "Refresh the token. For 'injected-session-token' the runtime reissues it; for 'oidc-jwt' a gateway forwards a new token, and a browser session is renewed by signing in again."
}
```

`auth.untrusted_token` reports an `oidc-jwt` token that failed signature, `iss`, or `aud` verification, in either accepted credential location. `details.token_iss` carries the rejected token's issuer, distinct from the runtime code's `details.runtime_iss`:

```json
{
  "code": "auth.untrusted_token",
  "message": "Token from issuer 'https://acme.okta.com/oauth2/default' failed verification.",
  "details": { "token_iss": "https://acme.okta.com/oauth2/default" },
  "retryable": false,
  "suggested_action": "Verify the token reaching the registry comes from the issuer and audience configured for 'oidc-jwt' (PODIUM_OAUTH_ISSUER, PODIUM_OAUTH_AUDIENCE). A gateway-forwarded token is corrected at the gateway; a browser session is re-established by signing in again."
}
```

`auth.tenant_unknown` reports a verified `oidc-jwt` token whose `org_id` names no provisioned tenant on a multi-tenant registry. The token verified, so the failure is tenancy rather than authentication: `details.token_org_id` carries the unresolved organization value:

```json
{
  "code": "auth.tenant_unknown",
  "message": "Verified token names organization 'globex' which is not a provisioned tenant.",
  "details": { "token_org_id": "globex" },
  "retryable": false,
  "suggested_action": "Provision the organization as a tenant, or forward a token whose org_id claim names an existing tenant."
}
```

The browser acquisition flow (§6.3.4) adds `auth.*` codes. `auth.csrf_invalid` is answered with `403` and covers two refusals on one axis: a state-changing request the §6.3.4 browser-origin gate refuses, which the registry answers before the handler runs and whatever credential authenticated the request, and a browser sign-in callback the single-use pre-authorization transaction refuses. §6.3.4 states each predicate. The two refusals are disjoint by route, because the sign-in and callback routes are outside the gate:

```json
{
  "code": "auth.csrf_invalid",
  "message": "The request was refused because it did not pass the browser-origin check.",
  "retryable": false,
  "suggested_action": "Reload the web UI and retry the operation from it; if the registry is behind a gateway, pass the browser-facing Host header through unrewritten."
}
```

`auth.exchange_failed` is answered with `502` and reports a browser sign-in callback whose code exchange the IdP answered and refused, such as an `invalid_grant` response or a refusal caused by a wrong client credential. It is a permanent failure for that request, so its envelope carries `retryable: false`. An IdP the registry could not reach for the exchange, and one whose token endpoint answered with a `5xx`, are transient failures against a dependency the registry called and are reported with `registry.unavailable` instead:

```json
{
  "code": "auth.exchange_failed",
  "message": "The identity provider refused the authorization code exchange.",
  "retryable": false,
  "suggested_action": "Check the configured OAuth client credential and that the redirect URI the registry sends is registered with the identity provider for this client."
}
```

The tenant-management endpoints (§7.3.3) reuse existing codes for authorization and lookup and add one code in the `registry.*` namespace. A request without operator authorization is rejected with `auth.forbidden`, the code the per-tenant admin endpoints already return. A `PATCH` or `DELETE` naming an unknown tenant is rejected with `registry.tenant_not_found`, the code `GetTenant` already surfaces. A `POST`, `PATCH`, or `DELETE /v1/admin/tenants` request on a read-only registry (§13.2.1) is rejected with `registry.read_only`, the code every other write endpoint returns; the registry checks this after operator authorization and before mutating the store. `registry.tenant_management_unavailable` reports a `/v1/admin/tenants` request on a single-tenant registry (§6.3.1), one started without `PODIUM_MULTI_TENANT`; it joins the existing `registry.*` namespace and introduces no new namespace:

```json
{
  "code": "registry.tenant_management_unavailable",
  "message": "Tenant management requires a multi-tenant registry started with PODIUM_MULTI_TENANT.",
  "retryable": false,
  "suggested_action": "Start the registry in multi-tenant mode (PODIUM_MULTI_TENANT) to manage tenants."
}
```

Two admin endpoints depend on configuration the operator may leave off, and each reports that configuration with its own code in the `registry.*` namespace. `registry.overlap_rebuild_unavailable` reports a `POST /v1/admin/overlap/rebuild` request on a registry where the semantic overlap check is off or no search index is configured (§7.3.1). `registry.reembed_unavailable` reports a `POST /v1/admin/reembed` request on a registry with no vector search configured (§4.7). Both are answered with `404` after the endpoint's authorization and read-only checks. Both carry `retryable: false`, because the same request fails until the operator changes the configuration and restarts the registry, and each `suggested_action` names the settings to change:

```json
{
  "code": "registry.overlap_rebuild_unavailable",
  "message": "semantic overlap cannot be computed: PODIUM_LINT_SEMANTIC_OVERLAP is off",
  "retryable": false,
  "suggested_action": "Set PODIUM_LINT_SEMANTIC_OVERLAP=on and configure a search index (PODIUM_VECTOR_BACKEND with PODIUM_EMBEDDING_PROVIDER, or a self-embedding vector backend), then restart the registry."
}
```

A `config.*` code that refuses a registry start is reported on the process's standard error before the registry serves any request, rather than in a response envelope. `config.identity_provider_removed` is one: a start that installs no request-time identity verifier over a metadata store that records an earlier start with one is refused, and the message names the remedies, restoring the identity provider or acknowledging the removal with `--allow-identity-provider-removal` (`PODIUM_ALLOW_IDENTITY_PROVIDER_REMOVAL`). §13.10 states the condition. `config.invalid_layer_trust` is another: a layer declared in `registry.yaml` whose trust policy breaks a §4.7.11 policy rule, a `PODIUM_LAYER_TRUST_DEFAULT` other than `none`, `warn`, or `require`, a `PODIUM_LAYER_TRUST_FLOOR_FILE` or `trust_floor` value that cannot be read or parsed or that breaks a §4.7.11 floor rule, and either floor setting on a multi-tenant registry refuse the start, and the message names the layer and the rule or the setting (§4.7.11, §7.3.1, §13.12).

Author attestation verification (§4.7.11) adds `ingest.*` codes, which the layer step, the artifact step, and the policy check of an ingest cycle raise. A cycle under `require`, and a cycle whose trust policy is invalid, is refused with one of them, and `POST /v1/layers/reingest` answers the refusal with `422` and the refusal's `details`. Each also appears as the `attestation_status` of the layer's attestation record (§7.3.1), with its `details` as `attestation_details`.

- `ingest.attestation_missing`: no accepted bundle lists the layer subject (`no_bundle`, `no_accepted_bundle`, `no_layer_subject`), the accepted bundles of the covering requirement list no subject for an artifact of the layer (`incomplete`), or no accepted bundle of an additional requirement that is not optional lists an artifact (`details.scope: "artifact"`, with `details.requirement`). In a served attestation outcome (§7.2), the constraint `link_downgraded` marks a requirement whose link a re-evaluation changed to `unverified`.
- `ingest.attestation_mismatch`: no accepted bundle carries the snapshot's layer digest (`layer_digest`), or an artifact's version or package digest differs from its subject (`version`, `digest`).
- `ingest.attestation_stale`: the layer subject's attested time is earlier than the attestation mark (`mark`), its attested commit is outside the history of the tracked ref (`not_in_history`), that commit does not descend from the recorded one (`not_descendant`), or the signed time of a key-signed layer subject is later than the registry's clock plus `PODIUM_ATTESTATION_SIGNED_TIME_ALLOWANCE` (`signed_time_ahead`, with the signed time, the registry's time, and the allowance in `details`).
- `ingest.attestation_invalid`: the attestation directory exceeds the limits (`limits`), its path or a bundle entry cannot be read (`unreadable`), or a package ID of the snapshot breaks the subject name rule (`subject_name`).
- `ingest.attestation_policy_invalid`: the layer's resolved trust policy has no requirement (`no_requirements`), names an instance that is not configured (`unknown_instance`), does not meet the tenant trust floor (`below_floor`, `missing_required_type`, `signer_outside_floor`), or breaks another policy rule (`policy_rule`). While the policy of a layer is invalid, the registry serves each version of the layer whose stored outcome is `verified` with the outcome `failed` and this code.
- `ingest.attestation_root_stale`: the policy names the `public-good` instance, and that instance's trusted root is past its maximum age. Its envelope carries `retryable: true`, because the condition clears once a refresh of the root succeeds.

```json
{
  "code": "ingest.attestation_stale",
  "message": "ingest.attestation_stale: the newest layer subject is older than the layer's attestation mark",
  "details": { "constraint": "mark", "attested_at": "2026-11-20T09:14:02Z", "attestation_mark": "2026-11-21T08:00:00Z", "digest": "sha256:5d1f..." },
  "retryable": false,
  "suggested_action": "Run the signing workflow on the current tip of the main branch; after a rewrite or a change of the layer's source, reset the mark with `podium layer reingest <id> --reset-attestation-mark`."
}
```

Consumer verification (§4.7.11) adds `materialize.*` codes and one `config.*` code. A consumer raises them on a record it loads, and the MCP server reports a refusal as a meta-tool error envelope. Under the attestation mode `warn`, a failure of the attestation check is a warning rather than a refusal, and its warning text carries the requested ID, the code, and the constraint.

- `materialize.request_mismatch`: the served record does not answer the request. The served ID differs from the requested one (`id`), the served version does not meet the pin (`version`), the served content hash differs from a content pin (`content_hash`), or a batch entry answers no requested ID or repeats one (`batch_entry`). In `podium sync`, a sync manifest lists one ID more than once (`duplicate_id`, §7.5). A served `mcp-server` record declares a `name` that the §4.1 MCP server name rule refuses (`mcp_server_name`). The requested ID (`id_form`) or a served resource path (`resource_path`) breaks the well-formed rule. Every consumer raises it under every attestation mode, `none` included, and no mode reduces it to a warning.
- `materialize.attestation_missing`: the record carries no usable attestation reference, or no referenced bundle can be read: the registry does not hold it or answers with a `5xx` status, or, under `offline-only`, it is not cached.
- `materialize.attestation_invalid`: too many references or an `attestations` member that is no array (`references`), a bundle over the consumer's size limit (`limits`), a fetched bundle whose digest differs from its reference or whose response cannot be read (`fetch`), an attestation directory of a filesystem source that cannot be listed or that holds an entry that cannot be read (`unreadable`, §13.11.3), or a bundle that fails verification, with the §4.7.11 refusal reason as the constraint.
- `materialize.attestation_untrusted`: the ID matched no rule under a default above `none` (`no_rule`), its rules of that mode hold no requirement (`no_requirements`), a user mode of `require` has no rule of a user-source file to meet (`user_rule`), or no bundle is accepted for a signer that a requirement lists while a bundle verifies under its instance (`signer`). In `podium sync`, the signers of an artifact differ from those that its prior lock entries record while `pin_signers` is set (`pinned_signer`, §7.5.3), and, as a warning, an overlay artifact for an ID that the user sources resolve to `require` is not applied (`overlay`, §7.5).
- `materialize.attestation_mismatch`: no accepted bundle lists a subject with the expected name and a candidate package digest (`subject`), which includes a served `type`, `sensitivity`, `deprecated`, or `replaced_by` that differs from the value the signer resolved; an accepted bundle carries another predicate type (`predicate_type`); a document is in the wrong slot of the record (`document_slot`); a manifest body differs from its derivation, or `deprecated` or `replaced_by` has another JSON type (`derived_field`); a registry-assigned version is served on a type other than `skill` (`assigned_version`); the served version has no subject name form (`version`); or, in filesystem-source `podium sync`, no bundle that a signer of the artifact's rule accepts lists the layer subject with the layer's digest (`layer_digest`, §13.11.3), or the user's `layer_roots` lists no root for the layer of an artifact that the user sources resolve to `require` (`layer_root_unlisted`, §13.11.3).
- `materialize.output_conflict`: two IDs that resolve to different consumer trust policy rules contest an output unit at one destination (§6.6.1): a file path (`file`), a named entry of a shared file (`entry`), or an owned directory, a file inside one, or a file at a directory's path (`directory`), compared in the folded form. An ID under `require` keeps or takes the unit from an ID under a less strict mode, which is skipped; between two `require` rules the ID that holds the unit keeps it, and both are skipped where neither holds it. A unit that a record refused under `require` would write is blocked. Where the stricter mode is `warn` the contest is a warning, and it is not raised where both resolve to `none`. A skipped ID keeps its earlier output. The code also reports output at a reserved path (`reserved_path`). In a §7.8 render every contest fails the target whatever the modes, two IDs of one rule included, and so does a unit at a reserved path or at a manifest path of the output.
- `materialize.attestation_root_stale`: a rule the record meets names the `public-good` instance, and the `public-good` root of that rule is past its maximum age. It clears once a refresh of the root succeeds.
- `config.attestation_policy_unavailable`: a consumer cannot load a policy file that a source names, the file breaks a §4.7.11 policy rule, or the trusted root of an instance it lists cannot be read or is refused. The consumer refuses to start. The MCP server also refuses to start for a user `sync.yaml` that does not parse, a workspace `sync.yaml` in its working directory and owned by its user that does not parse, a `sync.yaml` whose `defaults.attestation` block does not decode, a key the user's `sync.yaml` or the machine file does not know, a machine file that passes its check and does not parse, and, under a policy above `none`, a `PODIUM_ATTESTATION_TRUSTED_ROOT_FILE` that cannot be loaded or a root setting that is no valid duration. As warning text in the `attestation_warning` member of each MCP server load result, it reports an account lookup that failed (`user_home`), a machine file that exists and fails its ownership check (`machine_file`), and a workspace `sync.yaml` that does not parse and that the start does not refuse for (`workspace_file`) (§4.7.11 *User sources of the MCP server*).
- `materialize.attestation_untrusted` with the constraint `overlay` is a warning only: an overlay package of the requested ID that the MCP server did not apply under the user mode `require`.

Codes are namespaced (`auth.*`, `config.*`, `ingest.*`, `materialize.*`, `quota.*`, `mcp.*`, `network.*`, `registry.*`, `domain.*`). Mapped to MCP error payloads per the MCP spec. A meta-tool error envelope is returned from `tools/call` as the `CallToolResult` carrying `isError: true`, with the envelope under `structuredContent` (§6.1.1).

## 6.11 Host Configuration Recipes

The Podium MCP server is a stdio binary the host spawns alongside its other MCP servers. Each host has its own MCP config format; the snippets below show what to add for the common harnesses. All three reuse the same env-var contract from §6.2. A consumer of a standard deployment supplies the registry's §4.7.9 verification key set out of band in `PODIUM_SIGNATURE_VERIFY_KEY`, as one key or, during a key rotation, as a comma-separated list. A standalone consumer, running under the same user account as its registry, resolves the key from the registry's own key file and needs neither `PODIUM_SIGNATURE_PROVIDER` nor `PODIUM_SIGNATURE_VERIFY_KEY` (§4.7.9).

**Claude Desktop** (`~/Library/Application Support/Claude/claude_desktop_config.json` on macOS; equivalents on Windows/Linux):

```json
{
  "mcpServers": {
    "podium": {
      "command": "podium-mcp",
      "env": {
        "PODIUM_REGISTRY": "https://podium.acme.com",
        "PODIUM_HARNESS": "claude-desktop",
        "PODIUM_SIGNATURE_PROVIDER": "registry-managed",
        "PODIUM_SIGNATURE_VERIFY_KEY": "<base64 Ed25519 public key>"
      }
    }
  }
}
```

**Claude Code** (project-level `.claude/mcp.json` or user-level `~/.claude/mcp.json`):

```json
{
  "mcpServers": {
    "podium": {
      "command": "podium-mcp",
      "env": {
        "PODIUM_REGISTRY": "https://podium.acme.com",
        "PODIUM_HARNESS": "claude-code",
        "PODIUM_OVERLAY_PATH": "${WORKSPACE}/.podium/overlay/",
        "PODIUM_SIGNATURE_PROVIDER": "registry-managed",
        "PODIUM_SIGNATURE_VERIFY_KEY": "<base64 Ed25519 public key>"
      }
    }
  }
}
```

**Cursor** (Settings → MCP, or `~/.cursor/mcp.json`):

```json
{
  "mcpServers": {
    "podium": {
      "command": "podium-mcp",
      "env": {
        "PODIUM_REGISTRY": "https://podium.acme.com",
        "PODIUM_HARNESS": "cursor",
        "PODIUM_SIGNATURE_PROVIDER": "registry-managed",
        "PODIUM_SIGNATURE_VERIFY_KEY": "<base64 Ed25519 public key>"
      }
    }
  }
}
```

**OpenCode** (`opencode.json` at the project root or `~/.config/opencode/opencode.json`):

```json
{
  "mcpServers": {
    "podium": {
      "command": "podium-mcp",
      "env": {
        "PODIUM_REGISTRY": "https://podium.acme.com",
        "PODIUM_HARNESS": "opencode",
        "PODIUM_SIGNATURE_PROVIDER": "registry-managed",
        "PODIUM_SIGNATURE_VERIFY_KEY": "<base64 Ed25519 public key>"
      }
    }
  }
}
```

**Pi** (`~/.pi/mcp.json` or project-local `.pi/mcp.json`):

```json
{
  "mcpServers": {
    "podium": {
      "command": "podium-mcp",
      "env": {
        "PODIUM_REGISTRY": "https://podium.acme.com",
        "PODIUM_HARNESS": "pi",
        "PODIUM_SIGNATURE_PROVIDER": "registry-managed",
        "PODIUM_SIGNATURE_VERIFY_KEY": "<base64 Ed25519 public key>"
      }
    }
  }
}
```

**Hermes** (`~/.config/hermes/mcp.json` or project-local `.hermes/mcp.json`):

```json
{
  "mcpServers": {
    "podium": {
      "command": "podium-mcp",
      "env": {
        "PODIUM_REGISTRY": "https://podium.acme.com",
        "PODIUM_HARNESS": "hermes",
        "PODIUM_SIGNATURE_PROVIDER": "registry-managed",
        "PODIUM_SIGNATURE_VERIFY_KEY": "<base64 Ed25519 public key>"
      }
    }
  }
}
```

**Standalone (no env override).** When `podium serve` has auto-bootstrapped `~/.podium/sync.yaml` with `defaults.registry: http://127.0.0.1:8080` (§13.10), or `podium init --global --standalone` has written it explicitly (§7.7), the MCP server resolves the registry from there and the env var can be omitted.

For other MCP-speaking hosts (custom runtimes, non-major harnesses), the same snippet pattern applies; `PODIUM_HARNESS=none` writes the canonical layout when no harness-specific adapter is configured.
