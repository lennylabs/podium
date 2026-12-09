---
title: Configuration
nav_order: 3
description: "The registry.yaml file layout, every server configuration key, and the environment variable that sets each one."
---

# Configuration

This page lists the configuration a registry process reads: the keys of `registry.yaml`, the `PODIUM_*` environment variables, and the `podium serve` flags that set some of them. It applies to `podium serve` and `podium-server` on the single-node and clustered deployment modes. Each table names the page that explains when to use the setting.

Client processes (`podium sync`, `podium-mcp`, and the SDKs) read `sync.yaml` and their own variables, which the [CLI reference](cli#environment-variables) lists. A client never reads `registry.yaml`, and the registry never reads `sync.yaml`.

## File layout

### Where the registry reads the file

The registry reads the file that `PODIUM_CONFIG_FILE` names. When the variable is unset, it reads `~/.podium/registry.yaml` in the home directory of the registry process, and it reads no other path.

- `podium serve --config <path>` sets `PODIUM_CONFIG_FILE` for the process, so the flag overrides a value inherited from the environment. `podium-server` has no `--config` option.
- When `PODIUM_CONFIG_FILE` names a file that does not exist, the registry refuses to start with `config file "<path>" does not exist`.
- When the default file does not exist, the registry starts from the environment variables and the defaults. A registry on the SQLite store then writes `~/.podium/registry.yaml` with its bind address and storage paths, unless `PODIUM_CONFIG_FILE` or `PODIUM_NO_AUTOSTANDALONE` is set. [`podium serve`](cli#podium-serve) describes the standalone fallback.
- When the file exists but cannot be read, or does not decode as the `registry:` document, the registry refuses to start with `config.invalid`. The message names the file and, when the parser reports one, the line, as in `config.invalid: registry configuration <path> does not parse at line 9`. It quotes no other part of the file or of the parser error, because the parser can quote a value, and a value can be a secret written in the file or substituted by `${ENV_VAR}` interpolation. `podium config show --server` prints the same message as a warning.

### The registry: mapping

Every server key nests under the top-level `registry:` mapping:

```yaml
# ~/.podium/registry.yaml, or the file PODIUM_CONFIG_FILE names
registry:
  endpoint: https://podium.acme.com
  bind: 0.0.0.0:8080

  store:
    type: postgres
    dsn: ${PODIUM_POSTGRES_DSN}

  object_store:
    type: s3
    bucket: acme-podium
    region: us-east-1

  identity_provider:
    type: oidc-jwt
    issuer: https://acme.okta.com/oauth2/default
    audience: https://podium.acme.com
```

The registry ignores every top-level key other than `registry:`, and it ignores unknown keys inside the mapping. A document that starts at `endpoint:`, `identity_provider:`, `layers:`, or any other server key therefore parses to an empty configuration. The registry reports no error for it and starts from the environment variables and the defaults.

### Environment interpolation

The registry parses the file first and then replaces each `${NAME}` inside a value with the value of the environment variable `NAME`. A reference in a key is left as written. Only the brace form is replaced, so a bare `$` in a password survives, and a substituted value is not searched for further references. A reference whose variable is unset, empty, or white space alone refuses startup with `config.invalid`, naming the file, the line, and the variable, whatever the key. To let a value be absent, give the reference a default: `${NAME:-default}` substitutes the text after `:-` when the variable holds no value, and `${NAME:-}` substitutes nothing. A default cannot hold `${` or `}`. Write `$${` for a literal `${`, so `$${NAME}` reads as `${NAME}`. The grammar has two limits. A `$` directly before a reference cannot be written as `$${NAME}`, which is the escape; write `${D:-$}${NAME}`, where `D` is a variable left unset, so its default supplies the `$`. A literal `}` cannot appear in a value that also holds a reference; keep such a value out of interpolation, or set the whole value through one variable. Any other `${` form, such as `${NAME-default}`, `${NAME:=default}`, `${ NAME }`, or a `${` with no `}`, and a `}` outside a reference in a value that holds one, refuse startup with `config.invalid` naming the line. Write secrets as `${NAME}` references rather than as literal values in the file.

A substituted value cannot change the structure of the file, so a secret needs no quoting or escaping for YAML: `#`, `'`, `"`, `&`, `*`, `: `, and a line break in the variable stay part of the value. A value written in quotes stays a string. An unquoted value takes the type its substituted text reads as, so `notable_count: ${NOTABLE}` sets an integer, except that a non-empty value such as `~` or `null` stays a string. An unquoted value that is empty after the substitution, as `${NAME:-}` makes it, is null. A reference inside a flow collection such as `[${GROUP}]` needs quotes, as in `["${GROUP}"]`, because YAML ends an unquoted scalar at `{` there.

### Precedence

A setting resolves in this order, highest first:

1. A `podium serve` flag. Each flag sets its environment variable for the process.
2. The environment variable.
3. The `registry.yaml` key.
4. The default.

A variable that holds a value wins over its key whatever the value, including `0` for a setting where `0` selects the default. A variable set to the empty string counts as unset, so the key or the default applies. A variable set to white space alone counts as unset too, unless it is a security setting. `PODIUM_VECTOR_BACKEND` and `PODIUM_EMBEDDING_PROVIDER` are exceptions: set to the empty string or to white space, each selects no backend or provider, and the file's `vector_backend.type` or `embedding_provider.type` does not apply.

The registry refuses to start, with `config.invalid` naming the variable, in two more cases:

- A security setting set to white space alone. The security settings are the identity-provider and token-verification variables (`PODIUM_IDENTITY_PROVIDER`, the `PODIUM_OAUTH_*` variables apart from `PODIUM_OAUTH_AUTHORIZATION_ENDPOINT`, `PODIUM_EXPECTED_ORGANIZATION`, `PODIUM_ACCEPT_UNVERIFIED_EMAIL`, `PODIUM_IDP_GROUP_MAPPING_STRICT`, `PODIUM_RUNTIME_KEYS_PATH`, `PODIUM_TRUSTED_PROXY_SECRET`, and `PODIUM_MULTI_TENANT`), the route tokens (`PODIUM_SCIM_TOKENS`, `PODIUM_OPERATOR_TOKEN`, and `PODIUM_METRICS_TOKEN`), `PODIUM_METRICS` and `PODIUM_METRICS_ADDR`, the public-mode, public-bind, and web UI sign-in variables, `PODIUM_ALLOW_IDENTITY_PROVIDER_REMOVAL`, `PODIUM_DEFAULT_LAYER_VISIBILITY`, `PODIUM_EXPOSE_SCOPE_PREVIEW`, `PODIUM_PII_REDACTION`, the sandbox-profile variables, the signing, layer trust, attestation, and Sigstore root variables, `PODIUM_NOTIFICATION_WEBHOOK_SECRET`, `PODIUM_NOTIFICATION_SMTP_TLS`, `PODIUM_WEBHOOK_ALLOWED_TARGETS`, the audit destination, headers, signing-key, TLS, and schema variables (`PODIUM_AUDIT_LOG_PATH`, `PODIUM_AUDIT_HEADERS_FILE`, `PODIUM_AUDIT_SIGNING_KEY_PATH`, `PODIUM_AUDIT_TLS_*`, and `PODIUM_AUDIT_SCHEMA`), `PODIUM_CRYPTO_PROFILE`, `PODIUM_CONFIG_FILE`, and the endpoints whose unset default is a public service: `PODIUM_OPENAI_BASE_URL`, `PODIUM_PINECONE_CONTROL_PLANE`, `PODIUM_PINECONE_HOST`, and `PODIUM_S3_ENDPOINT`, and `PODIUM_OLLAMA_URL`, whose default is whatever listens on `localhost:11434`. Every other variable is outside the list because leaving it unset selects a local default, no provider, no notification, the loopback bind, or a backend endpoint that validation requires. `PODIUM_IDP_GROUP_MAPPING` refuses white space with `config.invalid_idp_group_mapping`.
- An integer or duration variable set to a value that does not parse or lies outside its range, such as `abc` or `-1` for an integer that takes 0 or more. The `PODIUM_LINT_*` thresholds instead keep their default and log a warning, because `podium lint` reads the same variables.

`podium config show --server` marks such a value invalid and prints each refusal as a warning.

A key with no environment variable is set in the file alone, and a variable with no key is set in the environment alone. The tables below mark both cases. `podium config show --server` prints each resolved value with its source and redacts API keys and DSNs. The source is the environment variable that set the value, `registry.yaml:` followed by the file key when the file set it, or `default` when neither did. `PODIUM_NO_EMBEDDINGS` is the source of the vector backend and the embedding provider when it sets them to `none`. A setting whose zero or empty value selects a default shows the value in effect, such as `300` for `identity_provider.jwks_cache_ttl_seconds`, `sub` for `identity_provider.subject_claim`, and the selected provider's model for `embedding_model`. On a vector backend that embeds itself with no explicit embedding provider, `embedding_provider` shows `none (vector backend embeds)` and `embedding_model` shows the backend's inference model. The names it prints are display names, and some differ from the file keys, such as `store.postgres_dsn` for `store.dsn`, whose source reads `registry.yaml:store.dsn`.

### Order of startup refusals

A startup refusal that the configuration alone decides comes before the registry binds its listener, writes the standalone default files `~/.podium/sync.yaml` and `~/.podium/registry.yaml`, opens the metadata store, or loads or generates a signing key, so a start it refuses writes nothing. These refusals cover each refusal of a setting's value and of a combination of settings. They include `--strict` with no configuration, the identity provider refusals such as `config.invalid_issuer_scheme`, `config.oidc_jwt_audience_unset`, and `config.injected_token_audience_unset`, a `PODIUM_RUNTIME_KEYS_PATH` file the registry cannot read or that holds no key, a store outside `~/.podium/standalone/` with signing on and `PODIUM_SIGN_KEY_PATH` unset, an audit destination list or transport setting the registry cannot use, `config.audit_anchor_key_shared` when `PODIUM_AUDIT_SIGNING_KEY_PATH` and `PODIUM_SIGN_KEY_PATH` name the same file, directly or through a symbolic link, an invalid `pii_redaction` pattern, an invalid `layers:` entry, a `--layer-path` that does not exist or is a regular file, a declared `source.local.path` that does not exist, an invalid `PODIUM_SCIM_TOKENS` or `PODIUM_WEBHOOK_ALLOWED_TARGETS` entry, and an unknown `PODIUM_TRACING` value. The registry reads the files these settings name during the checks and writes none. The registry reads no key for the `config.audit_anchor_key_shared` refusal, so it names the shared file rather than a `key_id`, whether the file exists or not.

A refusal that depends on the stored data, on a network call, on the content of a layer, or on writing a file comes after those steps. The store refusals such as `config.identity_provider_removed` and `config.store_from_newer_release`, a signing or audit anchor key file that cannot be read or generated, `config.audit_anchor_key_shared` for two different key files that hold the same key, or for two absent key paths that a case-insensitive file system resolves to one file, an audit file destination that cannot be opened for appending, a layer path that exists and fails its startup ingest, and an `oidc-jwt` issuer that does not answer at startup are reported there.

### Process configuration and tenant configuration

`registry.yaml` configures one registry process. Every replica of a clustered deployment reads its own copy, so give every replica the same file.

The layer list in `layers:` is copied into the metadata store at every start, as layer configuration of the default tenant. A layer registered at runtime with `podium layer register` or `POST /v1/layers` is stored in the metadata store under the caller's tenant and never appears in the file. On a multi-tenant registry, every provisioned tenant's layers are registered that way. Tenant settings such as quotas and the scope-preview gate are stored per tenant and changed with `podium admin tenant`, as [Tenants](../deployment/identity/tenants) describes. `podium admin migrate-to-standard` copies each tenant's stored layer configuration into the new store, as [Moving between modes](../deployment/modes/migrating) describes.

## Server

| Key | Variable | Type | Default | Description |
|:--|:--|:--|:--|:--|
| `endpoint` | `PODIUM_PUBLIC_URL` | string | `http://<bind>` | Public base URL of the registry. The registry builds the URLs it returns from it, such as the object URLs of the filesystem object store. |
| `bind` | `PODIUM_BIND` | string | `127.0.0.1:8080` | Listen address. Flag `--bind`. |
| `public_mode` | `PODIUM_PUBLIC_MODE` | boolean | `false` | Bypass authentication and the visibility model. It cannot be combined with an identity provider. Flag `--public-mode`. [Single node](../deployment/modes/single-node#public-mode) describes it. |
| (none) | `PODIUM_ALLOW_PUBLIC_BIND` | boolean | `false` | Allow a non-loopback bind on a registry that authenticates no caller, which is one in public mode, one with no identity provider configured, or one with `PODIUM_IDENTITY_PROVIDER=external`, and under `trusted-headers`. Without it, a registry in public mode, with no identity provider, or with `external` refuses a non-loopback bind at startup with `config.public_bind_refused`. Flag `--allow-public-bind`. |
| (none) | `PODIUM_OPERATOR_TOKEN` | string | (unset) | Shared secret that admits, on a registry in public mode, a re-embed or overlap rebuild request, a layer write, and an erasure request, sent in the `X-Podium-Operator-Token` header. While it is unset, a public-mode registry refuses all of them with `403 auth.forbidden`. On a registry in public mode, a value shorter than 32 characters, counted as Unicode characters rather than bytes, or one that contains whitespace or a control character, refuses startup with `config.invalid`. It has no effect outside public mode, and a registry outside public mode does not validate it. `podium admin reembed`, `podium admin rebuild-overlap`, `podium admin erase`, and the `podium layer` commands send it when it is set in their environment, and `podium config show` redacts it. The registry requests of `podium admin`, `podium layer`, `podium quota`, `podium usage`, `podium overlap`, `podium impact`, `podium domain analyze`, `podium sign`, and `podium verify` follow a redirect only to the same host and port, or from `http` on port 80 to `https` on port 443 of the same host, and fail on any other redirect. A URL that names no port uses port 80 for `http` and port 443 for `https`. |
| (none) | `PODIUM_STANDALONE` | boolean | `false` | Set by `--standalone`. It counts as explicit configuration, so `--strict` does not refuse the start and no first-run notice is printed. |
| (none) | `PODIUM_NO_AUTOSTANDALONE` | boolean | `false` | Refuse to start when no configuration is found, instead of entering the standalone configuration. Flag `--strict`. |

A boolean environment variable reads `true`, `1`, `yes`, and `on` as true, ignoring case, unless its row says otherwise.

## Metadata store

[Backing services](../deployment/services/#metadata-store) describes the choice between the stores.

| Key | Variable | Type | Default | Description |
|:--|:--|:--|:--|:--|
| `store.type` | `PODIUM_REGISTRY_STORE` | string | `sqlite` | `sqlite` or `postgres`. |
| `store.sqlite_path` | `PODIUM_SQLITE_PATH` | string | `~/.podium/standalone/podium.db` | SQLite database file. |
| `store.dsn` | `PODIUM_POSTGRES_DSN` | string | (none) | Postgres connection string. Required when the store is `postgres`. |

## Object storage

[Backing services](../deployment/services/#object-storage) describes the backends.

| Key | Variable | Type | Default | Description |
|:--|:--|:--|:--|:--|
| `object_store.type` | `PODIUM_OBJECT_STORE` | string | `filesystem` | `filesystem` or `s3`. |
| `object_store.filesystem_root` | `PODIUM_FILESYSTEM_ROOT` | string | `~/.podium/standalone/objects` | Root directory of the filesystem backend. |
| `object_store.bucket` | `PODIUM_S3_BUCKET` | string | (none) | Bucket name. Required for `s3`. |
| `object_store.region` | `PODIUM_S3_REGION` | string | (none) | Bucket region. Required for `s3`. |
| `object_store.endpoint` | `PODIUM_S3_ENDPOINT` | string | AWS S3 | URL of an S3-compatible service such as MinIO, R2, or GCS. An `http` URL turns TLS off, and an `https` URL or a bare host keeps it on. |
| `object_store.force_path_style` | `PODIUM_S3_FORCE_PATH_STYLE` | boolean | `false` | Path-style addressing, for MinIO and similar services. |
| `object_store.access_key_id` | `PODIUM_S3_ACCESS_KEY_ID` | string | (none) | Static access key. With neither static key set, the registry reads the `AWS_*` environment variables, then the AWS credentials file, then the instance's IAM role. |
| `object_store.secret_access_key` | `PODIUM_S3_SECRET_ACCESS_KEY` | string | (none) | Static secret key, set together with the access key. |
| `object_store.presign_ttl_seconds` | `PODIUM_PRESIGN_TTL_SECONDS` | integer | `3600` | Lifetime of an S3 presigned URL, in seconds. Flag `--presign-ttl-seconds`. |
| (none) | `PODIUM_MIGRATION_OBJECT_READ_TIMEOUT` | duration | `30s` | Deadline on each object-storage read made by the first-start rewrite of stored content hashes, by `sign-stored-rows`, and by the registry when it admits a stored row before serving it. An unset value takes the default. A value that does not parse, or is not above zero, refuses the start with `config.invalid`, so no configuration removes the bound. |

## Identity

[Identity providers](../deployment/identity/) describes the providers. [OIDC identity](../deployment/identity/oidc/) covers the `oidc-jwt` settings, and [Trusted headers](../deployment/identity/trusted-headers) covers the gateway settings.

| Key | Variable | Type | Default | Description |
|:--|:--|:--|:--|:--|
| `identity_provider.type` | `PODIUM_IDENTITY_PROVIDER` | string | (none) | `oidc-jwt`, `trusted-headers`, `injected-session-token`, or `external`. Unset, every caller is anonymous. `none` is the same as unset. `external` declares that authentication in front of the registry decides who reaches it; the registry verifies no caller, so every caller is anonymous, as [External authentication](../deployment/identity/#external-authentication) describes. `oauth-device-code` is a client value, and the registry refuses it with `config.identity_provider_unverified`. The registry also refuses any other value with `config.identity_provider_unverified`, naming the value. |
| `identity_provider.audience` | `PODIUM_OAUTH_AUDIENCE` | string or list | (none) | Audiences the registry accepts in a token's `aud` claim. Required under `oidc-jwt` and `injected-session-token`. The variable is a comma-separated list. The key takes a list, or a string that names one audience and is never split. The first value is the one the browser sign-in redirect sends. |
| `identity_provider.issuer` | `PODIUM_OAUTH_ISSUER` | string | (none) | OIDC issuer URL under `oidc-jwt`. It must use `https`. |
| `identity_provider.token_header` | `PODIUM_OAUTH_TOKEN_HEADER` | string | `Authorization` | Header that carries the forwarded JWT under `oidc-jwt`. |
| `identity_provider.subject_claim` | `PODIUM_OAUTH_SUBJECT_CLAIM` | string | `sub` | Claim read as the caller's subject under `oidc-jwt`. |
| `identity_provider.groups_claim` | `PODIUM_OAUTH_GROUPS_CLAIM` | string | `groups` | Claim read for group membership under `oidc-jwt`. |
| `identity_provider.jwks_cache_ttl_seconds` | `PODIUM_OAUTH_JWKS_CACHE_TTL_SECONDS` | integer | `300` | Maximum age of the cached issuer JWKS under `oidc-jwt`. |
| `identity_provider.jwks_stale_grace_seconds` | `PODIUM_OAUTH_JWKS_STALE_GRACE_SECONDS` | integer | `300` | Seconds past `jwks_cache_ttl_seconds` during which `oidc-jwt` keeps verifying against the cached JWKS while every refresh fails. After that, requests that carry a token are anonymous until a refresh succeeds. An integer from `0` to `86400`, where `0` allows no grace. Any other value refuses startup with `config.invalid`. |
| `identity_provider.authorization_endpoint` | `PODIUM_OAUTH_AUTHORIZATION_ENDPOINT` | string | (none) | Device-authorization endpoint of the device-code flow. The browser flow reads `PODIUM_WEB_UI_OAUTH_AUTHORIZATION_ENDPOINT` instead. |
| `identity_provider.accept_unverified_email` | `PODIUM_ACCEPT_UNVERIFIED_EMAIL` | boolean | `false` | Record a token's `email` claim as the caller's verified email whatever its `email_verified` claim holds, under `oidc-jwt` and `injected-session-token`. Enable it only for an identity provider that issues no unverified address. [Verified email](../deployment/content/access-control#verified-email) describes the risk. |
| `identity_provider.expected_organization` | `PODIUM_EXPECTED_ORGANIZATION` | string | (none) | The organization value every caller of a single-tenant registry carries. A caller whose `org_id` claim or `X-Podium-User-Org` header is absent or differs is anonymous. A multi-tenant registry with the setting refuses to start with `config.invalid`. [Organization visibility](../deployment/content/access-control#organization-visibility) describes it. |
| (none) | `PODIUM_TRUSTED_PROXY_SECRET` | string | (none) | Shared secret the gateway sends in `X-Podium-Proxy-Secret` under `trusted-headers`. |
| (none) | `PODIUM_ALLOW_IDENTITY_PROVIDER_REMOVAL` | boolean | `false` | Acknowledge, for one start, that a registry which ran with a request-time identity verifier now starts without one. Without it, such a start exits with `config.identity_provider_removed`. The start deletes the record of verified identity, so remove the setting afterwards: while it stays set, every later start without a verifier proceeds without the refusal. It changes nothing on a registry that never ran with a verifier or on a start that installs one, and such a start logs a warning to remove it. Flag `--allow-identity-provider-removal`. [Removing an identity provider](../deployment/identity/#removing-an-identity-provider) describes it. |
| (none) | `PODIUM_IDP_GROUP_MAPPING` | string | (none) | Comma-separated `<claim-value>=<group-name>` pairs that rewrite group claim values before visibility evaluation. A non-empty value that resolves to no pair refuses startup with `config.invalid_idp_group_mapping`. [Groups](../deployment/identity/groups) describes it. |
| (none) | `PODIUM_IDP_GROUP_MAPPING_STRICT` | boolean | `false` | Drop a group claim value that has no `PODIUM_IDP_GROUP_MAPPING` entry instead of passing it through. A value other than `true`, `1`, `yes`, `on`, `false`, `0`, `no`, or `off`, and a true value without a mapping table, refuse startup with `config.invalid_idp_group_mapping`. A value of white space alone refuses startup with `config.invalid`. [Groups](../deployment/identity/groups) describes it. |
| (none) | `PODIUM_RUNTIME_KEYS_PATH` | string | (none) | JSON file of trusted runtime signing keys, written with `podium admin runtime register --keys-file`. See the notes below the table. |
| (none) | `PODIUM_SCIM_TOKENS` | string | (none) | Comma-separated bearer tokens the SCIM 2.0 receiver at `/scim/v2/` accepts. Each entry is trimmed, and blank entries are dropped. Each token acts on one tenant's directory. On a single-tenant registry an entry is a token for the `default` org. On a multi-tenant registry an entry is `<org>=<token>` with a token of at least 16 characters, and an entry that binds no tenant or carries a shorter token fails startup with `config.invalid_scim_tokens`. With no token listed, the registry mounts no receiver. Whether the pushed directory feeds layer `groups:` filters depends on the identity provider, as [Groups](../deployment/identity/groups) states. |
| (none) | `PODIUM_SCIM_MAX_BODY_BYTES` | integer | 1048576 | Largest request body, in bytes, that the SCIM receiver reads. A larger `POST`, `PUT`, or `PATCH` body returns HTTP 413. A value that is not a positive integer refuses startup with `config.invalid`. |
| (none) | `PODIUM_SCIM_STORE_PATH` | string | (none) | SCIM directory file of a release before 0.8.0, read only to import it into the metadata store. See the notes below the table. |

`PODIUM_RUNTIME_KEYS_PATH` notes:

- The registry reads the file before it binds a listener and never writes it. A key added to the file takes effect at the next process start.
- A file the registry cannot read or parse aborts startup with `config.runtime_keys_unavailable` under every identity provider.
- A record whose algorithm or key does not meet the runtime key rule aborts startup with the same code under every identity provider, and the message names the record's issuer. [Runtime key algorithms](../deployment/modes/clustered#runtime-key-algorithms) states the rule.
- Under `injected-session-token`, an unset path, or a path naming a file that carries no key, aborts startup with the same code.

`PODIUM_SCIM_STORE_PATH` notes:

- The registry keeps the SCIM directory in its metadata store. It reads this file only to import it.
- A single-tenant start imports the file into the `default` org when that org's directory is empty, once per file content, in one transaction, and renames it to `<path>.imported.<time>`. A single-tenant start whose directory already holds records, and every multi-tenant start, rename it to `<path>.unimported.<time>`, import nothing, and log a warning. `podium admin scim import --org <org> [--merge] <file>` imports it into a tenant, and on a multi-tenant registry only with `--all-records-into-this-tenant`. A start never replaces a file an earlier start set aside.
- A path that holds something other than a regular file, and a file the registry cannot read, parse, import, or rename, abort startup with `config.scim_store_unavailable`. An unset variable, or a path that holds nothing, imports nothing.

## Web UI

These settings are environment variables only. [Identity providers](../deployment/identity/) describes how the web UI resolves its caller, and [config.web_ui_auth_unconfigured requirements](error-codes#configweb_ui_auth_unconfigured-requirements) lists what the browser flow requires.

| Variable | Type | Default | Description |
|:--|:--|:--|:--|
| `PODIUM_WEB_UI` | boolean | `false` | Mount the web UI at `/app/` and redirect `GET /` to it. Flag `--web-ui`. |
| `PODIUM_WEB_UI_ALLOW_PUBLIC_BIND` | boolean | `false` | Allow the web UI on a non-loopback bind when an identity provider is configured. Under `PODIUM_IDENTITY_PROVIDER=external`, the UI on a non-loopback bind also needs `PODIUM_ALLOW_PUBLIC_BIND`. Flag `--web-ui-allow-public-bind`. |
| `PODIUM_WEB_UI_AUTH` | boolean | `false` | Sign the browser in through the registry with the OAuth authorization-code flow. Flag `--web-ui-auth`. |
| `PODIUM_WEB_UI_AUTH_TRANSACTION_TTL` | duration | `10m` | Sign-in window, which is the `Max-Age` of the pre-authorization cookie. Flag `--web-ui-auth-transaction-ttl`. |
| `PODIUM_WEB_UI_OAUTH_CLIENT_ID`, `PODIUM_WEB_UI_OAUTH_CLIENT_SECRET` | string | (none) | OAuth client identifier and credential the registry presents to the IdP. Required under `PODIUM_WEB_UI_AUTH`. |
| `PODIUM_WEB_UI_REDIRECT_URI` | string | (none) | Callback URL the IdP returns the browser to. It must be an `https` URL or an `http` URL whose host is a loopback address. Required under `PODIUM_WEB_UI_AUTH`. |
| `PODIUM_WEB_UI_OAUTH_AUTHORIZATION_ENDPOINT`, `PODIUM_WEB_UI_OAUTH_TOKEN_ENDPOINT` | string | (none) | IdP endpoints the sign-in route redirects to and the callback exchanges the code at. Required under `PODIUM_WEB_UI_AUTH`. |
| `PODIUM_WEB_UI_OAUTH_SCOPES` | string | `openid profile email groups` | Space-delimited scope set the sign-in redirect sends. A token issued without the scope that carries the group claim narrows every group-scoped visibility decision for that caller. |
| `PODIUM_WEB_UI_OAUTH_EXCHANGE_TIMEOUT` | duration | `10s` | Deadline on the callback's token-endpoint request. An unset value takes the default. A value that does not parse, or is not above zero, refuses the start with `config.invalid`, so no configuration removes the bound. |

A configuration that sets `PODIUM_OAUTH_AUTHORIZATION_ENDPOINT` and leaves `PODIUM_WEB_UI_OAUTH_AUTHORIZATION_ENDPOINT` empty aborts startup with `config.web_ui_auth_unconfigured` when the browser flow is on.

## Tenancy and administrators

[Tenants](../deployment/identity/tenants) describes the single-tenant and multi-tenant modes and the operator and tenant admin roles.

| Key | Variable | Type | Default | Description |
|:--|:--|:--|:--|:--|
| (none) | `PODIUM_MULTI_TENANT` | boolean | `false` | Route each request to the tenant its verified organization names. See the notes below the table. |
| (none) | `PODIUM_OPERATOR_ADMINS` | string | (none) | Comma-separated identities granted the instance-operator role at boot. The operator role authorizes the `podium admin tenant` commands and the `/v1/admin/tenants` endpoints, and it confers no per-tenant `admin` rights. |
| (none) | `PODIUM_BOOTSTRAP_ADMINS` | string | (none) | Identities granted the tenant `admin` role on the default tenant at every start, separated by commas, spaces, or both. A repeated grant is a no-op. |
| `tenant.expose_scope_preview` | `PODIUM_EXPOSE_SCOPE_PREVIEW` | boolean | `true` | Scope-preview gate of the default tenant. The registry writes it when it first creates the default tenant in a store, and a later change has no effect on an existing store. With the gate off, `GET /v1/scope/preview` returns `config.scope_preview_disabled`. |

`PODIUM_MULTI_TENANT` notes:

- When `true` and the registry runs an identity provider it verifies, the registry routes each request to the tenant its organization names. The `podium admin tenant` commands and the `/v1/admin/tenants` endpoints are then available.
- When `true` with no provider, with `external`, or in public mode with no provider, the registry fails to start with `config.multitenant_no_verifier`, unless another startup check refuses the configuration first. The providers the registry verifies are `injected-session-token`, `oidc-jwt`, and `trusted-headers`.
- When unset, every request binds to the single `default` org, and tenant management is rejected.

## Layers

[Connecting layer sources](../deployment/content/layer-sources) describes declaring layers, and [Access control](../deployment/content/access-control) describes visibility.

| Key | Variable | Type | Default | Description |
|:--|:--|:--|:--|:--|
| `layers` | (none) | list | (none) | Admin-defined layers, lowest precedence first. The registry writes each entry into the metadata store at every start and ingests a `local` source at startup. A `git` source is ingested on its first webhook or reingest. |
| `layer_path` | `PODIUM_LAYER_PATH` | string | (none) | Filesystem registry root that the registry ingests at startup. Flag `--layer-path`. [`podium serve`](cli#podium-serve) describes how the path resolves into layers. |
| `default_layer_visibility` | `PODIUM_DEFAULT_LAYER_VISIBILITY` | string | `public` without an identity provider, `private` with one | Visibility of a layer registered or declared without a `visibility:` block: `public`, `organization`, or `private`. Any other value refuses startup with `config.invalid`. For a `--layer-path` layer under the trust mode `warn` or `require`, it also bounds a layer whose row a start creates, and a change applies at the next start under the rules of [Visibility of a `--layer-path` layer](../signing-and-attestation/registry/ingest#visibility-of-a---layer-path-layer). |
| (none) | `PODIUM_LAYER_TRUST_DEFAULT` | string | `none` | Trust mode of a layer whose `trust_mode` is empty: `none`, `warn`, or `require`. Where the tenant trust floor sets a stricter mode, an empty `trust_mode` takes the floor's mode. Any other value refuses startup with `config.invalid_layer_trust`. Each start logs a warning for a layer that this default resolves to `warn` or `require` and that has no trust requirement. `podium config show --server` reports it as `layers.trust_default`. [Layer trust policy](../signing-and-attestation/registry/trust-policy) describes the policy. |
| (none) | `PODIUM_LAYER_TRUST_REQUIREMENTS_FILE` | string | (unset) | A requirements file, as `podium layer show <id> --requirements` writes it, whose `trust_requirements` every layer that `PODIUM_LAYER_PATH` or `--layer-path` bootstraps carries. Its optional `layer_roots` object maps a bootstrap layer's ID to its `trust_layer_root`. A file that cannot be read, that is not valid JSON in that form, or whose requirements or roots break a policy rule refuses startup with `config.invalid_layer_trust`. Without it, a bootstrap layer keeps its stored policy, and one that resolves to `warn` or `require` with no requirement refuses startup. `podium config show --server` reports it as `layers.trust_requirements_file`. |
| `trust_floor` | `PODIUM_LAYER_TRUST_FLOOR_FILE` | object | (unset) | The [tenant trust floor](../signing-and-attestation/registry/tenant-floor) of a single-tenant registry: an object with `mode`, `require_types`, and `signers`. The variable names a JSON file that holds the object, and it takes precedence over the key. A value that cannot be read or parsed, holds a member of another name, or breaks a floor rule refuses startup with `config.invalid_layer_trust`, and so does either setting on a multi-tenant registry, whose tenants carry their floors in the tenant object. Each start logs a warning for a layer whose policy the floor makes invalid. No endpoint changes the setting, and [`GET /v1/layers/trust_floor`](http-api#read-the-trust-floor) reports the floor in force with the source `deployment`. `podium config show --server` reports the setting in use as `layers.trust_floor`. |

Each entry of `layers` takes these keys:

| Key | Type | Description |
|:--|:--|:--|
| `id` | string | Layer identifier. Required. 1 to 64 lowercase ASCII letters, digits, `-`, `_`, and `.`, beginning and ending with a letter or a digit, and not `overlay`. An `id` that breaks this [layer ID rule](../deployment/content/layers#layer-ids) refuses the start with `config.invalid`. |
| `source.git.repo` | string | Repository URL. A `git` entry requires it. |
| `source.git.ref` | string | Tracked branch or tag. |
| `source.git.root` | string | Subdirectory of the repository that holds the layer. |
| `source.git.force_push_policy` | string | `tolerant` (the default) or `strict`. |
| `source.git.git_provider` | string | Provider whose signature scheme verifies the layer's inbound webhooks. Unset resolves to `github`. |
| `source.git.username`, `source.git.token` | string | Repository credential. Write the token as a `${NAME}` reference. [Declaring a credential in registry.yaml](../deployment/content/layer-sources#declaring-a-credential-in-registryyaml) gives the rules. |
| `source.local.path` | string | Directory the registry process reads. A `local` entry requires it. |
| `visibility.public`, `visibility.organization` | boolean | Visibility to everyone, or to every authenticated caller of the tenant. |
| `visibility.groups`, `visibility.users` | list of strings | Visibility to the named groups or users. |
| `trust_mode` | string | Trust mode of the layer: `none`, `warn`, or `require`. Unset takes the stricter of the tenant trust floor's mode and `PODIUM_LAYER_TRUST_DEFAULT`. |
| `trust_requirements` | list | Requirements, each with `signers` and the optional keys `predicate_type`, `covers_layer`, and `optional`. A list of several sets `covers_layer: true` on one requirement. [Layer trust policy](../signing-and-attestation/registry/trust-policy) lists the signer keys. |
| `trust_require_types` | list of strings | Artifact types, such as `hook`, whose failure drops the artifact under `warn` as under `require`. |
| `trust_layer_root` | string | For a `local` entry, the `root` under which the layer's content was signed. |

An entry that sets both sources or neither, or that omits a required key, refuses startup. An entry whose trust policy breaks a [policy rule](../signing-and-attestation/registry/trust-policy#policy-rules), including a requirement or signer key the policy does not define, written in place or through a YAML alias, and an entry key such as `trust-mode` that reads as a trust key and is none, refuses startup with `config.invalid_layer_trust`, in an error that names the layer and the rule.

### Discovery

The `discovery:` block sets the registry-wide defaults for rendering the domain tree. It has no environment variables. [Domains](../authoring/domains#discovery-rendering) describes each setting and the per-domain overrides in `DOMAIN.md`.

| Key | Type | Default |
|:--|:--|:--|
| `discovery.max_depth` | integer | `3` |
| `discovery.notable_count` | integer | `10` |
| `discovery.fold_below_artifacts` | integer | `0` |
| `discovery.fold_passthrough_chains` | boolean | `true` |
| `discovery.target_response_tokens` | integer | `4000` |
| `discovery.allow_per_domain_overrides` | boolean | `true` |

A value of `0` in an integer key leaves the default in force.

## Ingest

| Key | Variable | Type | Default | Description |
|:--|:--|:--|:--|:--|
| `freeze_windows` | (none) | list | (none) | Windows during which ingest is refused with `ingest.frozen`. See the table below. |
| `git_fetch_depth` | `PODIUM_GIT_FETCH_DEPTH` | integer | `16` | Depth, in commits, of the clone each ingest of a `git` layer starts with. The ingest deepens the clone by a factor of four while the force-push check cannot decide from the history it holds. A value that is not an integer from 1 to 2147483646, such as `0`, refuses startup with `config.invalid`. A depth greater than the length of the history clones the complete history, which holds every past version of the content in memory. [Keeping layers current](../deployment/content/layer-sources#keeping-layers-current) describes it. |
| `git_fetch_timeout` | `PODIUM_GIT_FETCH_TIMEOUT` | duration | `10m` | Deadline of one `git` layer snapshot: the clone, every deepening fetch, and the read of the tree at the layer's ref. A snapshot that does not finish within it fails that ingest with `ingest.source_unreachable`, a message that names the variable, and `details.constraint: "fetch_deadline"`, and the artifacts served before it stay in place. A value that is not a duration above zero, such as `0s` or `600`, refuses startup with `config.invalid`. [Keeping layers current](../deployment/content/layer-sources#keeping-layers-current) describes it. |
| (none) | `PODIUM_INGEST_OFFLINE` | boolean | `false` | `true` skips the HEAD request that checks each URL in artifact prose at ingest. |
| (none) | `PODIUM_ENFORCE_SANDBOX_PROFILE` | boolean | `false` | `true` rejects at ingest an artifact whose `sandbox_profile` the host cannot honor, with `ingest.sandbox_profile_unenforceable`. |
| (none) | `PODIUM_HOST_SANDBOXES` | string | `unrestricted` | Comma-separated sandbox profiles the host can enforce. |

Each entry of `freeze_windows` takes these keys:

| Key | Type | Description |
|:--|:--|:--|
| `name` | string | Window name. |
| `start`, `end` | RFC 3339 timestamp | The window covers `start` up to, and excluding, `end`. |
| `blocks` | list of strings | Operations the window blocks. Unset, it blocks `ingest`. The registry enforces `ingest`, which covers webhook-driven and manual reingests. |
| `break_glass_role` | string | Accepted and not read in this release. |

[Progressive adoption](../deployment/progressive-adoption) describes rolling out freeze windows.

## Lint

These variables set the lint thresholds. Registry ingest and `podium lint` both read the size and word-similarity variables, so a CI run and the registry apply the same threshold when both environments set it. The `PODIUM_LINT_SEMANTIC_*` variables are read by the registry alone, as the note after the table describes. None of the variables has a `registry.yaml` key, because `podium lint` does not read `registry.yaml`.

An unset or empty variable keeps the default. A value that does not parse, or that falls outside its range, keeps the default, and the process logs a warning that names the variable on standard error. The registry reads the size and word-similarity variables for every ingest, so it logs the warning on each ingest. Integer values are positive, and the similarity thresholds range from 0.5 to 1.0. A token count is the estimate of the byte length divided by four, rounded up.

| Variable | Type | Default | Description |
|:--|:--|:--|:--|
| `PODIUM_LINT_PER_FILE_SOFT_CAP_BYTES` | integer | `1048576` | Per-file soft cap on a bundled resource, in bytes. Lint warns above it. [Bundled resources](../authoring/bundled-resources#size-thresholds) describes the caps. |
| `PODIUM_LINT_PER_PACKAGE_SOFT_CAP_BYTES` | integer | `10485760` | Per-package cap on bundled resources, in bytes. Lint errors above it. |
| `PODIUM_LINT_SKILL_BODY_WARN_TOKENS` | integer | `5000` | `SKILL.md` body size, in estimated tokens, above which lint warns. |
| `PODIUM_LINT_SKILL_BODY_WARN_LINES` | integer | `500` | `SKILL.md` body length, in lines, above which lint warns. |
| `PODIUM_LINT_MANIFEST_ERROR_TOKENS` | integer | `20000` | Manifest content size, in estimated tokens, above which lint errors. [Manifest size lint](../authoring/bundled-resources#manifest-size-lint) describes the thresholds. |
| `PODIUM_LINT_DOMAIN_BODY_WARN_TOKENS` | integer | `2000` | `DOMAIN.md` body size, in estimated tokens, above which lint warns. Only `podium lint` applies it, because registry ingest does not apply the `DOMAIN.md` body-size warning. |
| `PODIUM_LINT_MIN_DESCRIPTION_CHARS` | integer | `15` | `lint.thin_description` flags a description with fewer code points. |
| `PODIUM_LINT_MIN_DESCRIPTION_WORDS` | integer | `3` | `lint.thin_description` flags a description with fewer words. |
| `PODIUM_LINT_DESCRIPTION_SIMILARITY` | number | `0.7` | `lint.colliding_descriptions` reports two descriptions whose word sets have at least this similarity. |
| `PODIUM_LINT_CONTENT_SIMILARITY` | number | `0.8` | `lint.near_duplicate_content` reports two units of different artifacts whose five-word shingle sets have at least this similarity. A unit is a prose body or a prose resource, which is a bundled `.md`, `.markdown`, `.txt`, or `.rst` file other than a license file. [Near-duplicate content](../authoring/bundled-resources#near-duplicate-content) describes the units. |
| `PODIUM_LINT_URL_CONCURRENCY` | integer | `8` | The most URL HEAD probes one lint run holds in flight at once, from 1 to 64. The registry reads it for ingest, and `podium lint` reads it too. Each distinct URL is probed once per run. |
| `PODIUM_LINT_SEMANTIC_OVERLAP` | `on` or `off` | `off` | Turns on the `lint.semantic_overlap` check, which stores overlap records computed from the search index and reports them at ingest and in the catalog overlap report. Read by the registry only. |
| `PODIUM_LINT_SEMANTIC_SIMILARITY` | number | by model | Threshold applied to stored overlap records when they are read, as a cosine similarity from 0.5 to 1.0. Changing it needs no recomputation. When unset, the default follows the embedding model: `0.80` for `text-embedding-3-small`, `0.86` for `nomic-embed-text`, `0.90` for `multilingual-e5-large`, and `0.85` for any other model. Read by the registry only. |
| `PODIUM_LINT_SEMANTIC_NEIGHBORS` | integer | `10` | Number of nearest peer artifacts one computation finds and stores records for, from 1 to 100. A read with a lower threshold shows only peers among them. Read by the registry only. |
| `PODIUM_LINT_SEMANTIC_REFRESH_INTERVAL` | duration | `24h` | Interval of the periodic sweep that computes artifacts with missing or stale overlap records, at least `1m`. Each replica offsets its periodic passes by a random delay of up to a tenth of the interval. `0` turns the periodic sweep off. The startup pass runs either way. Neither runs when the check is off or no search index is configured. Read by the registry only. |

`podium lint` reads no search index, so the `PODIUM_LINT_SEMANTIC_*` variables take effect in the registry only, which reads them at startup. With `PODIUM_LINT_SEMANTIC_OVERLAP=on`, a registry whose embedding provider is empty or `none` and whose vector backend does not embed text itself refuses to start with `config.invalid`, and the message names the configured value, such as `"none"`.

[Skill lint checks](../authoring/frontmatter-reference#skill-lint-checks) describes the catalog advisories, and [Finding overlapping artifacts](../managing/overlap#turn-on-the-semantic-check) describes the semantic check.

## Vector index and embeddings

[Backing services](../deployment/services/#vector-index) describes the defaults, and [Vector backends](../deployment/services/vector-backends) covers each managed backend and switching between backends.

| Key | Variable | Type | Default | Description |
|:--|:--|:--|:--|:--|
| `vector_backend.type` | `PODIUM_VECTOR_BACKEND` | string | `sqlite-vec` on SQLite, `pgvector` on Postgres | `sqlite-vec`, `pgvector`, `pinecone`, `weaviate-cloud`, `qdrant-cloud`, or `none`. The empty string in the variable also selects no backend, over the file key. |
| (none) | `PODIUM_PGVECTOR_DSN` | string | `PODIUM_POSTGRES_DSN` | Connection string of `pgvector`. It falls back to the `PODIUM_POSTGRES_DSN` variable and does not read `store.dsn`, so a deployment that sets the DSN in the file alone sets one of the variables as well. The key migration `vector-keys-1` looks for `vec_artifacts` in this database and in the metadata database whatever the vector backend, and a start that has a part of it to record, as the first start of a new install does, refuses with `config.vector_store_unavailable` when either does not open. |
| (none) | `PODIUM_PGVECTOR_SETUP_TIMEOUT_SECONDS` | integer | `60` | Time the open of `pgvector` may take at startup: the TCP connection, the handshake, and the schema setup, including the wait for another process that sets up the same database. A `connect_timeout` that the connection string sets replaces this bound for the handshake alone, and a `connect_timeout` of `0` counts as unset. The key migration opens the metadata database and the `PODIUM_PGVECTOR_DSN` database under the same bound, so a database that does not answer is reported after this time rather than at the TCP timeout. A value below 1 refuses the start. |
| `vector_backend.api_key` | `PODIUM_PINECONE_API_KEY`, `PODIUM_WEAVIATE_API_KEY`, `PODIUM_QDRANT_API_KEY` | string | (none) | API key of the selected managed backend. Required. |
| `vector_backend.index` | `PODIUM_PINECONE_INDEX` | string | (none) | Pinecone index. Required unless the host is set. |
| `vector_backend.host` | `PODIUM_PINECONE_HOST` | string | resolved from the index | Pinecone index host. |
| `vector_backend.namespace` | `PODIUM_PINECONE_NAMESPACE` | string | `default` | Pinecone namespace prefix. |
| `vector_backend.url` | `PODIUM_WEAVIATE_URL`, `PODIUM_QDRANT_URL` | string | (none) | Cluster URL of Weaviate Cloud or Qdrant Cloud. Required. |
| `vector_backend.collection` | `PODIUM_WEAVIATE_COLLECTION`, `PODIUM_QDRANT_COLLECTION` | string | (none) | Collection of Weaviate Cloud or Qdrant Cloud. Required. |
| `vector_backend.inference_model` | `PODIUM_PINECONE_INFERENCE_MODEL`, `PODIUM_WEAVIATE_VECTORIZER`, `PODIUM_QDRANT_INFERENCE_MODEL` | string | (none) | Hosted model that makes a managed backend embed the submitted text itself. Unset, the backend stores vectors the embedding provider computes. |
| `embedding_provider.type` | `PODIUM_EMBEDDING_PROVIDER` | string | `ollama` on SQLite, `openai` on Postgres | `openai`, `voyage`, `cohere`, `ollama`, or `none`. The empty string in the variable also disables embeddings, over the file key. |
| `embedding_provider.model` | `PODIUM_EMBEDDING_MODEL` | string | per provider | Model for any provider. A per-provider variable takes precedence: `PODIUM_OPENAI_MODEL` (default `text-embedding-3-small`), `PODIUM_VOYAGE_MODEL` (`voyage-3`), `PODIUM_COHERE_MODEL` (`embed-v4`), or `PODIUM_OLLAMA_MODEL` (`nomic-embed-text`). |
| `embedding_provider.api_key` | `OPENAI_API_KEY`, `VOYAGE_API_KEY`, `COHERE_API_KEY` | string | (none) | API key of the selected provider. Required for `openai`, `voyage`, and `cohere`. |
| `embedding_provider.base_url` | `PODIUM_OPENAI_BASE_URL` | string | `https://api.openai.com/v1` | OpenAI API base URL, for Azure OpenAI or a proxy. |
| `embedding_provider.org` | `PODIUM_OPENAI_ORG` | string | (none) | OpenAI organization ID. |
| `embedding_provider.url` | `PODIUM_OLLAMA_URL` | string | `http://localhost:11434` | Ollama endpoint. |
| (none) | `PODIUM_NO_EMBEDDINGS` | boolean | `false` | Set the vector backend and the embedding provider to `none`, so search runs BM25 alone. Flag `--no-embeddings`. |

The `vector_backend` keys `api_key`, `url`, and `collection` apply to whichever managed backend `type` selects. A selected backend or provider whose required values are missing refuses startup with `missing required configuration for the selected backend(s)`, naming the variables.

These variables tune the outbox through which a managed backend receives vectors. They are environment variables only.

| Variable | Type | Default | Description |
|:--|:--|:--|:--|
| `PODIUM_VECTOR_OUTBOX_INTERVAL_SECONDS` | integer | `5` | Interval between drain passes. On Pinecone, Weaviate Cloud, and Qdrant Cloud each pass first takes entries of the re-key work list of the key migration `vector-keys-1`. |
| `PODIUM_VECTOR_OUTBOX_BATCH` | integer | `50` | Rows drained per pass, and entries of the re-key work list taken per pass. |
| `PODIUM_VECTOR_OUTBOX_LAG_DEPTH` | integer | `100` | Outbox depth at which the outbox enters the lagging state and the registry records `vector.outbox_lagging`, once per entry for the deployment however many replicas drain the outbox. `0` turns the depth threshold off. Rows held for an unregistered layer are not counted. Set the same value on every replica: replicas with different thresholds change the shared lagging state at their passes and record an event at each change to lagging. |
| `PODIUM_VECTOR_OUTBOX_LAG_AGE_SECONDS` | integer | `300` | Age of the oldest row at which the outbox enters the lagging state and the registry records `vector.outbox_lagging`, under the same rule as the depth. `0` turns the age threshold off. Rows held for an unregistered layer are not counted. Set the same value on every replica. |
| `PODIUM_VECTOR_REKEY_TIMEOUT_SECONDS` | integer | `30` | Time one entry of the re-key work list may take. An entry that runs out of time stays for a later pass. A value below 1 refuses the start. |

This variable bounds the vector backend reads of one search, on every vector backend. It is an environment variable only.

| Variable | Type | Default | Description |
|:--|:--|:--|:--|
| `PODIUM_VECTOR_SEARCH_MAX_ROWS` | integer | `1000` | The most vector rows one `search_artifacts` or `search_domains` call reads, across the requests it makes while it widens its window. A value that is not a positive integer, `0` included, refuses the start with `config.invalid`. |

## Signing

These settings are environment variables only. [Delivery signing keys](../signing-and-attestation/registry/delivery-keys) covers generating, distributing, and rotating the key.

| Variable | Type | Default | Description |
|:--|:--|:--|:--|
| `PODIUM_SIGN` | string | `registry-key` | Ingest signing mode: `registry-key` or `none`. Any other value refuses startup with `config.invalid_sign_mode`. Flag `--sign`. |
| `PODIUM_SIGN_KEY_PATH` | string | `~/.podium/standalone/registry-signing.key` | Registry signing key file. Its `private:` line holds a 64-byte Ed25519 private key or a 32-byte ML-DSA-87 seed, and its `public:` and `verify:` lines hold 32-byte Ed25519 or 2592-byte ML-DSA-87 public keys. The registry generates it, with an ML-DSA-87 key, on first run. A registry whose signing key is Ed25519 logs a warning in its posture table that names the rotation to ML-DSA-87, and one whose signing key is ML-DSA-87 serves delivery record version 4; see [Delivery signing keys](../signing-and-attestation/registry/delivery-keys#key-algorithms). A registry on Postgres, or on a SQLite file outside `~/.podium/standalone/`, refuses to start with signing on and this variable unset. Client processes read the same file, as the [CLI reference](cli#signing-and-verification) lists. |

## Author attestation

These settings name the Sigstore instances and the trusted roots that author attestations are verified against. The registry reads them at its start and reports the digest and root time of each root in its log. Every ingest cycle of a layer whose trust mode resolves to `warn` or `require` verifies the layer's bundles under them ([Ingest verification](../signing-and-attestation/registry/ingest)).

| Key | Variable | Type | Default | Description |
|:--|:--|:--|:--|:--|
| `sigstore.instances` | (none) | list | `public-good` only | Sigstore instances besides `public-good`. See the table below. |
| `sigstore.public_good` | (none) | mapping | `timestamp: optional` | Options of the built-in `public-good` instance. Its one key is `timestamp`, the [timestamp option](#timestamp-option): `optional` or `required`. Any other key or value refuses the registry start with `config.invalid`. |
| (none) | `PODIUM_ATTESTATION_TRUSTED_ROOT_FILE` | string | (unset) | Trusted root of the `public-good` instance for an air-gapped registry. When it is set, the registry makes no refresh and the root has no age limit. The file holds one trusted root that lists a transparency log and a certificate transparency log. The setting also protects a registry against a compromise of the keys of the Sigstore TUF repository, because the registry then trusts no root that a refresh would bring; the cost is that the operator replaces the file by hand whenever Sigstore rotates a key. |
| (none) | `PODIUM_SIGSTORE_ROOT_REFRESH` | duration | `24h` | Interval between refreshes of the `public-good` trusted root through the Sigstore TUF repository, at least `1m` and at least `PODIUM_SIGSTORE_ROOT_REFRESH_TIMEOUT`. Each interval after a successful refresh is multiplied by a random factor between 0.9 and 1.1. |
| (none) | `PODIUM_SIGSTORE_ROOT_REFRESH_TIMEOUT` | duration | `30s` | Deadline of one refresh, covering all of its requests. A failed refresh is retried after 1 minute, then after 2, 4, and so on up to the refresh interval, each delay multiplied by a random factor between 0.5 and 1.5. |
| (none) | `PODIUM_SIGSTORE_ROOT_MAX_AGE` | duration | `2160h` (90 days) | Age past which the `public-good` root in use is refused. `0` removes the limit. |
| (none) | `PODIUM_ATTESTATION_MAX_BYTES` | integer | `1048576` (1 MiB) | Most bytes of one bundle file of a layer's attestation directory, from 1 to `1073741824` (1 GiB), written in digits with no sign or leading zero. An ingest cycle under `warn` or `require` fails its layer step with `ingest.attestation_invalid` on a larger file. `podium attest import` refuses a larger bundle and removes a larger file, and `podium attest check` fails on one. A value outside that form or range refuses the registry start with `config.invalid`. |
| (none) | `PODIUM_ATTESTATION_MAX_BUNDLES` | integer | `64` | Most bundle files of a layer's attestation directory, from 1 to `4096`, written in digits with no sign or leading zero. An ingest cycle under `warn` or `require` fails its layer step with `ingest.attestation_invalid` above it. `podium attest import` warns above it, and `podium attest check` fails above it. A value outside that form or range refuses the registry start with `config.invalid`. |
| (none) | `PODIUM_ATTESTATION_SIGNED_TIME_ALLOWANCE` | duration | `5m` | How far the signed time of a [key-signed](../signing-and-attestation/registry/trust-policy#key-based-signers) layer subject can lie ahead of the registry's clock, from `0s` to `24h`. A later signed time fails the layer step with `ingest.attestation_stale` and `signed_time_ahead`. A value that is not a duration in that range refuses the registry start with `config.invalid`. |
| (none) | `PODIUM_GITHUB_API_TIMEOUT` | duration | `30s` | Deadline of the one GitHub API request of `podium layer register --trust-preset github-actions` and `podium attest init`, above zero. An invalid value is a usage error of those commands. |

Each entry of `sigstore.instances` takes these keys:

| Key | Type | Description |
|:--|:--|:--|
| `name` | string | Instance name, 1 to 64 characters from `a` to `z`, `0` to `9`, `.`, `_`, and `-`, beginning with a letter or a digit. `github` is GitHub's instance for private repositories. `public-good` is built in and cannot be listed. |
| `trusted_root` | string | Path to the instance's trusted root, a `trusted_root.json` document. A relative path resolves against the directory of `registry.yaml`. |
| `transparency_log` | boolean | Whether the instance requires a transparency log entry. Required for an operator-defined instance, and `true` requires a root that lists a transparency log. The `github` instance has none, so the key is omitted or `false`. |
| `certificate_transparency` | boolean | Whether the instance requires a signed certificate timestamp. Defaults to `false`, and `true` requires a root that lists a certificate transparency log. A root that lists certificate transparency logs requires a timestamp whatever the key states. |
| `timestamp` | string | The instance's [timestamp option](#timestamp-option): `optional`, the default, or `required`. Any other value refuses the registry start with `config.invalid`. |

```yaml
registry:
  sigstore:
    public_good:
      timestamp: required
    instances:
      - name: github
        trusted_root: /etc/podium/github-trusted-root.json
```

### Timestamp option

A certificate-signed bundle needs a time that the Sigstore instance vouches for, at which the short-lived signing certificate was valid. On an instance with a transparency log, such as `public-good`, that time can be an RFC 3161 timestamp from a timestamp authority or the integrated time of a Rekor v1 log entry with a signed entry timestamp. The signed entry timestamp is vouched for by the log's key alone, and that key's validity on `public-good` has no end. A party that recovered the log's key and a signing certificate's private key could give the certificate a valid time long after it expired.

`timestamp: required` refuses a signed entry timestamp as a verified time, so a bundle of a certificate signer on that instance needs an RFC 3161 timestamp, as keyless `podium sign` already requires. A bundle whose only time is a signed entry timestamp is refused with the reason `time`. The option changes nothing on an instance with no transparency log, such as `github`, and nothing for key-signed bundles, which carry no verified time.

- **What it refuses today.** GitHub Actions build provenance for a public repository, as sampled in November 2026, carries only a signed entry timestamp, so `timestamp: required` on `public-good` refuses it until the action adds an RFC 3161 timestamp. Keyless `podium sign` and bundles of GitHub's own instance carry RFC 3161 timestamps.
- **Every replica alike.** The option is part of the key under which the registry records each verified attestation link, and only when it is `required`, so an upgrade with the option unset changes nothing. Set it the same way on every registry process that serves one store, and only after every replica runs 0.9.0 or later, because processes that disagree re-evaluate each other's links.
- **Turning it on.** The next start re-evaluates the stored links of every layer whose policy names a certificate signer of the instance, and an artifact whose only verified bundle relied on a signed entry timestamp is then served with the outcome `failed`.

Consumers set the same option in their policy files, through the `public_good` member and the `timestamp` member of an instance object ([Consumer attestation policy](../signing-and-attestation/consumers/attestation-policy#timestamp-option)). `podium attest check` reads no `registry.yaml` and verifies every instance with the option `optional`.

`gh attestation trusted-root` writes one trusted root per line, one for the Sigstore public-good instance and one for GitHub's instance. The registry refuses a file that holds more than one root, so keep only the line for GitHub's instance in the file of the `github` instance. That line lists `fulcio.githubapp.com` among its certificate authorities and no transparency logs.

> [!CAUTION]
> Removing an instance from `sigstore.instances` while a [tenant trust floor](../signing-and-attestation/registry/tenant-floor#refused-floors) names it stops each later start of a multi-tenant registry when that tenant has a stored layer, until the floor is repaired. Remove the instance from every tenant floor with `PATCH /v1/admin/tenants/{id}` before removing it here. A registry that already stops recovers when the instance is added back, the registry is started, the floor is repaired, and the instance is removed again. On a single-tenant registry, a floor setting that names the removed instance refuses the start with `config.invalid_layer_trust`.

The registry refreshes the `public-good` root through the Sigstore TUF repository only when it can verify on the `public-good` instance, which is when a trust default, a tenant floor, or a layer trust policy above `none` names a signer of that instance. Ingest verification starts the refresh at a start whose stored layers verify on that instance, and otherwise at the first cycle that does, and runs it every `PODIUM_SIGSTORE_ROOT_REFRESH` in the background, so a start does not wait for the network. A registry whose policies name no `public-good` signer makes no request and creates no directory. The refresh keeps the TUF metadata and the last verified copy in `sigstore/public-good/` beside the SQLite store file, by default `~/.podium/standalone/sigstore/public-good/`, creates the directory on its first run, and uses the copy when a refresh fails. Each binary embeds the `public-good` root that was current when it was built. Until a refresh completes, the registry uses the copy on disk or the embedded root, whichever has the later root time. A release binary counts the age of its embedded root from its build date. A binary built from source records no build date, so its embedded root counts as older than any limit, and verification on `public-good` waits for a refresh unless `PODIUM_SIGSTORE_ROOT_MAX_AGE` is `0`.

`podium attest check --requirements` reads `PODIUM_ATTESTATION_TRUSTED_ROOT_FILE`, `PODIUM_SIGSTORE_ROOT_REFRESH_TIMEOUT`, and `PODIUM_SIGSTORE_ROOT_MAX_AGE` for the `public-good` root it verifies against, and keeps its refreshed copy in `~/.podium/sigstore/public-good/`. It takes the root of another instance from `--trusted-root` and reads no `registry.yaml` ([`podium attest check`](cli#podium-attest-check)). A value of `PODIUM_ATTESTATION_MAX_BYTES` or `PODIUM_ATTESTATION_MAX_BUNDLES` that is not written in plain digits with no sign and no leading zero, or that lies outside its range, is a usage error of `podium attest import` and `podium attest check`.

`podium sync` and `podium verify` check author attestations under a consumer trust policy that they read from `PODIUM_ATTESTATION_POLICY`, a default mode of `none`, `warn`, or `require`, from `PODIUM_ATTESTATION_POLICY_FILE`, a policy file, and from the `defaults.attestation` block of `~/.podium/sync.yaml` and the workspace `sync.yaml` files. They read `PODIUM_ATTESTATION_TRUSTED_ROOT_FILE`, `PODIUM_SIGSTORE_ROOT_REFRESH_TIMEOUT`, `PODIUM_SIGSTORE_ROOT_MAX_AGE`, and `PODIUM_ATTESTATION_MAX_BYTES` under the rules above, and filesystem-source `podium sync` reads `PODIUM_ATTESTATION_MAX_BUNDLES` as well. A value that the rules refuse exits with status 2 and `config.attestation_policy_unavailable`. [Author attestation in `podium sync`](../signing-and-attestation/consumers/podium-sync) describes the sources and the keys.

`PODIUM_LOCK_STALE_AFTER` sets the staleness limit of the lock of the output record `.podium/outputs.json` that `podium sync`, `podium output release`, `podium-mcp`, and the SDKs keep at a destination, as a duration of at least `10s`, the default. A value below `10s` or that is not a duration fails each of them at its start with `config.invalid`. A destination that several hosts write over NFS or SMB sets it to at least the attribute-cache lifetime of the clients plus `5s`, such as `15s` under the Windows SMB default and `65s` under the Linux NFS default.

`PODIUM_SIGSTORE_TRUSTED_ROOT_FILE` is a separate setting of `podium sign` and `podium verify` for the signature envelope, and author attestation verification does not read it.

The Helm chart runs the registry with a read-only root filesystem, so the home directory and the default `sigstore/public-good/` path cannot be written, and a refresh then keeps the copy in memory and refetches it after each restart. To keep the copy across restarts, mount a writable volume, such as an `emptyDir` or a persistent volume claim, and set `PODIUM_SQLITE_PATH` through `extraEnv` to a file path on it; the chart has no value that mounts such a volume today.

A start refuses with `config.invalid` when a trusted root file cannot be read or parsed, holds several roots, or has a timestamp authority entry that begins with a CA certificate, when the `PODIUM_ATTESTATION_TRUSTED_ROOT_FILE` root lists no transparency log or no certificate transparency log, when a `sigstore.instances` entry breaks a rule above, and when one of the three durations is not a Go duration in its range. `podium config show --server` lists the instances and these settings and prints each refusal as a warning.

## Audit

These settings are environment variables only. [Audit and observability](../deployment/operations/observability#audit-destinations) covers destination setup, and [Audit events](audit-events) is the format reference. `PODIUM_AUDIT_LOG_PATH` configures the registry stream. `podium-mcp` writes a separate local stream that `PODIUM_AUDIT_SINK` configures, as the [CLI reference](cli#local-audit-stream) describes.

| Variable | Type | Default | Description |
|:--|:--|:--|:--|
| `PODIUM_AUDIT_LOG_PATH` | string | `~/.podium/audit.log` | The registry stream's destination list: a comma-separated list of file paths, `http://` and `https://` URLs, `otlp+http://` and `otlp+https://` URLs, and the token `stdout`. A list names at most one file destination and names no destination twice, comparing URLs after normalizing their case, default port, and empty path, and a file path that contains a comma cannot be listed. Unset or empty, the registry writes the single file destination `~/.podium/audit.log`. Two conditions refuse startup with `config.audit_sink_unavailable`, whatever the anchoring setting: a list that [Audit events](audit-events#destinations) does not admit, and a file destination the registry cannot open or cannot open for appending, even when the file is the only destination. The [error code catalog](error-codes#configaudit_sink_unavailable-causes) lists the causes. |
| `PODIUM_AUDIT_HEADERS_FILE` | string | (none) | File of request headers that every HTTP and OTLP audit destination of the process sends. Each line is one `Name: value` header, and blank lines and lines that begin with `#` are ignored. HTTP Basic authentication is supplied as an `Authorization: Basic` line. A file that cannot be read, a line without a colon, an empty name, and the names `Host`, `Content-Length`, and `Content-Type` refuse startup with `config.audit_sink_unavailable`. The error names the file and the line number and never a value. |
| `PODIUM_AUDIT_TLS_CA_FILE` | string | system trust store | PEM bundle of CA certificates that replaces the system trust store for the HTTP and OTLP audit destinations. A file that cannot be read or holds no certificate refuses startup with `config.audit_sink_unavailable`. |
| `PODIUM_AUDIT_TLS_CERT_FILE` | string | (none) | PEM client certificate the HTTP and OTLP audit destinations present for mutual TLS. It is set together with `PODIUM_AUDIT_TLS_KEY_FILE`. Only one of the two set, or a pair that cannot be loaded, refuses startup with `config.audit_sink_unavailable`. |
| `PODIUM_AUDIT_TLS_KEY_FILE` | string | (none) | PEM private key of `PODIUM_AUDIT_TLS_CERT_FILE`, under the same rules. |
| `PODIUM_AUDIT_QUEUE_MAX_BYTES` | integer | `67108864` (64 MiB) | Upper bound, in bytes of serialized records, on the queue of each HTTP and OTLP audit destination. A record that does not fit is dropped for that destination with reason `queue_full`, as [Audit events](audit-events#loss-accounting) states. An empty value takes the default. Any other value that is not a positive base-10 integer refuses startup with `config.audit_sink_unavailable`. |
| `PODIUM_AUDIT_SCHEMA` | string | (unset; the audit marker decides) | Audit schema version of the registry stream. The only accepted value is `2`, which makes the registry write version 2 records with SHA-384 hashes and record the audit marker in the metadata store, so the deployment stays on version 2 when the variable is later removed. Unset or empty, a deployment first started on 0.9.0 or later writes version 2 and an upgraded deployment writes version 1. Any other value, `1` and white space included, refuses startup with `config.invalid` naming the variable. `sign-stored-rows` reads it as a start does, and the offline `podium admin erase --local` and `podium admin retention` read it for the version of their rewrite. [Schema versions](audit-events#schema-versions) describes the rules. |
| `PODIUM_AUDIT_ANCHOR_INTERVAL_SECONDS` | integer | `0` | Interval between local chain-head anchors. `0` disables anchoring, and a negative or non-integer value refuses the start. See the notes below the table. |
| `PODIUM_AUDIT_VERIFY_INTERVAL_SECONDS` | integer | `3600` | Interval between verifications of the registry stream's file destination. `0` disables verification. A negative or non-integer value refuses the start. Verification runs only when `PODIUM_AUDIT_LOG_PATH` lists a file destination. |
| `PODIUM_AUDIT_SIGNING_KEY_PATH` | string | `~/.podium/standalone/audit.key` | Anchor key file, in the format of the registry signing key file, holding an Ed25519 key or an ML-DSA-87 key. When anchoring runs and the file is absent, the registry generates an ML-DSA-87 key file. Read only when anchoring runs. A file that cannot be read, parsed, or generated aborts startup with `config.audit_anchor_key_unavailable`. While registry signing is on, an anchor key that the `PODIUM_SIGN_KEY_PATH` file also carries as its `public:` key or a `verify:` key, whatever its algorithm, aborts startup with `config.audit_anchor_key_shared`, and so does a value that names the `PODIUM_SIGN_KEY_PATH` file itself, directly or through a symbolic link, before either key is read. |
| `PODIUM_AUDIT_RETENTION_INTERVAL_SECONDS` | integer | `86400` | Interval between scheduled retention passes over the file destination. `0` disables the scheduled pass. |
| `PODIUM_AUDIT_RETENTION_MAX_AGE_DAYS` | integer | `365` | Age beyond which a retention pass drops an event. `0` disables the scheduled pass. |
| `PODIUM_AUDIT_SAMPLE_RATES` | string | (none) | Comma-separated `<event-type>=<rate>` pairs, each rate between `0` and `1`. An entry that does not parse is ignored. |
| `PODIUM_PII_REDACTION` | boolean | `true` | Scrub common PII patterns from query text before it is recorded. Also set by the `pii_redaction.enabled` key. |

`podium-mcp` also reads the transport and queue variables (`PODIUM_AUDIT_HEADERS_FILE`, `PODIUM_AUDIT_TLS_CA_FILE`, `PODIUM_AUDIT_TLS_CERT_FILE`, `PODIUM_AUDIT_TLS_KEY_FILE`, and `PODIUM_AUDIT_QUEUE_MAX_BYTES`) and `PODIUM_AUDIT_SCHEMA` when `PODIUM_AUDIT_SINK` is set. [Retention and erasure](../deployment/operations/observability#retention-and-erasure) and [Redaction and sampling](../deployment/operations/observability#redaction-and-sampling) describe the last group of rows.

Anchoring notes:

- Anchoring runs only when the registry stream named by `PODIUM_AUDIT_LOG_PATH` lists a file destination. A list without one logs that anchoring is disabled, and the registry starts.
- A file destination the registry cannot open, or cannot open for appending, refuses startup with `config.audit_sink_unavailable` whatever the anchoring setting, alone or beside another destination.
- The registry checks the destinations before it reads the anchor key, so a refused start reads and generates no anchor key.
- `PODIUM_AUDIT_SINK` does not affect anchoring.

The `pii_redaction:` block is the one audit setting with file keys:

| Key | Type | Default | Description |
|:--|:--|:--|:--|
| `pii_redaction.enabled` | boolean | `true` | Turn the query-text scrub on or off. `PODIUM_PII_REDACTION` takes precedence. |
| `pii_redaction.patterns` | list | (none) | Extra scrub rules appended to the built-in patterns. Each entry carries `regex` (required), `name` (default `custom`), and `replacement` (default `[redacted]`). A regular expression that does not compile refuses startup. |

## Usage report

The registry counts loads, syncs, and search hits for the [usage report](../managing/usage#built-in-usage-report). These settings are environment variables only, and a value outside its range refuses startup with `config.invalid` and a message that names the variable. `podium config show --server` reports them as `usage.flush_interval`, `usage.retention_days`, and `usage.max_client_keys`, and an invalid value as set, marked `(invalid)`, with the refusal as a warning.

| Variable | Type | Default | Description |
|:--|:--|:--|:--|
| `PODIUM_USAGE_FLUSH_INTERVAL` | duration | `1m` | Interval at which each registry replica adds its buffered usage counts to the metadata store, at least `1s`. A replica also flushes once at a graceful shutdown. A replica that stops without one loses the counts since its last flush. Read by the registry only. |
| `PODIUM_USAGE_RETENTION_DAYS` | integer | `365` | Number of UTC days of usage counts the registry keeps, counting today, as a positive integer. A pass at startup and every 24 hours deletes older days. It is also the longest window the usage report accepts. Read by the registry only. |
| `PODIUM_USAGE_MAX_CLIENT_KEYS` | integer | `32` | Most distinct clients, and most distinct harnesses, that one tenant records per UTC day, not counting `unknown` and `other`, as an integer from 1 to 1000. A call whose client or harness would add a value beyond it is counted under `other` for that value. It also bounds the distinct values each replica holds in memory between flushes. Replicas that flush at the same time can together record more distinct values. Read by the registry only. |

## Change events

The registry records each change event in its metadata store, and every replica delivers the [events stream](http-api#events-stream) from that record, so a subscriber receives the events of every replica that shares the store. These settings are environment variables only. A value that does not parse, or that is below its minimum, refuses startup with `config.invalid` and a message that names the variable. `podium config show --server` reports them as `change_events.poll_interval` and `change_events.retention`, and an invalid value as set, marked `(invalid)`, with the refusal as a warning.

| Variable | Type | Default | Description |
|:--|:--|:--|:--|
| `PODIUM_CHANGE_EVENT_POLL_INTERVAL` | duration | `1s` | Interval at which each registry replica reads the events that other replicas recorded, at least `100ms`. A replica delivers the events it records itself without waiting for the next read. Read by the registry only. |
| `PODIUM_CHANGE_EVENT_RETENTION` | duration | `24h` | How long the registry keeps a recorded event, at least `1m`. A stream resumes after an event only while the registry keeps it. Every replica deletes older events at startup and every minute. The record time and the deletion cutoff come from the metadata store's clock, the database clock on Postgres and the registry host's clock on SQLite, so a replica whose own clock is off deletes no event early. Read by the registry only. |

## Client versions

These settings raise the minimum version of Podium's own clients that the registry serves. A request from an older release of the `podium` CLI (client name `cli`), the MCP server (`mcp`), or an SDK (`sdk`) is refused with `400 registry.client_version_unsupported` and the upgrade message, as [Client version floor](http-api#client-version-floor) describes. Each registry release also carries a built-in minimum for each client name, which the [upgrade notes](../deployment/operations/upgrade-notes) of the release state. An operator minimum can raise the built-in minimum and cannot lower it, and the registry applies the higher of the two. The built-in minimum of `cli`, `mcp`, and `sdk` is 0.8.0, because the registry serves no delivery record version 2, which a client before 0.8.0 reads and the later versions replace without an upgrade notice. With both settings unset, the registry therefore refuses every release of these clients before 0.8.0. A client that reports a version whose major, minor, and patch numbers are all zero, such as the `0.0.0-dev` of a TypeScript SDK run from a source tree, is admitted under every minimum.

| Variable | `registry.yaml` key | Default | Description |
|:--|:--|:--|:--|
| `PODIUM_CLIENT_MIN_VERSIONS` | `client_min_versions` | none | The operator minimum of each client name. The variable is a comma-separated list of `<client>=<version>` entries, such as `cli=0.9.0,mcp=0.9.0`. The key is a mapping, such as `client_min_versions: {cli: 0.9.0, mcp: 0.9.0}`. Each version is a Semantic Versioning 2.0.0 version with no leading `v`, so `0.9.0-rc.1` is a valid minimum and is lower than `0.9.0`. A client name that the setting does not list keeps its built-in minimum. When the variable holds a value it replaces the whole key, and the two are not merged. |
| `PODIUM_CLIENT_UPGRADE_MESSAGE` | `client_upgrade_message` | the default sentence | The message of every refusal, whichever minimum caused it. The registry replaces `{version}` with the version the client reported and `{minimum}` with the minimum. It is at most 512 code points and holds no control character, so it is one line. Unset, the message is `Podium client version {version} is no longer supported by this registry; update to version {minimum} or later.` |

The registry refuses to start with `config.invalid`, naming the variable or the key, for an entry without `=` or with an empty side, a client name other than `cli`, `mcp`, and `sdk`, a client name listed twice, a version that is not a Semantic Versioning 2.0.0 version, a key value that is not a string, an operator minimum lower than the built-in minimum of its client name, and a message that breaks its rules. The refusal for an operator minimum below the built-in one names both versions. Neither variable is a security setting, so a value of white space alone counts as unset.

`podium config show --server` reports the settings as `client_min_versions`, which shows the minimum in effect for each client name with the built-in minimums included, or `none`, and `client_upgrade_message`, which shows the default sentence when no message is set. A minimums value the registry would refuse is shown in double quotes, with any control character escaped, and marked `(invalid)`, and the refusal is printed as a warning. An invalid message is shown as `(invalid)` without its text.

```yaml
registry:
  client_min_versions:
    cli: 0.9.0
    mcp: 0.9.0
  client_upgrade_message: "Your current version ({version}) is no longer supported. Please update podium. More info: https://wiki.acme.com/podium"
```

The registry checks the minimum before it authenticates a request, so a caller with no credential can read each minimum and the message by sending an old version. Do not put internal information in the message.

## Store retention

These settings are environment variables only.

| Variable | Type | Default | Description |
|:--|:--|:--|:--|
| `PODIUM_STORE_RETENTION_INTERVAL_SECONDS` | integer | `86400` | Interval between store retention sweeps. The deployment runs one sweep per interval however many replicas share the store: each replica tries to claim the sweep in the store at its start and every tenth of the interval, and sweeps only when its claim succeeds. `0` disables the sweeps on the replica that reads it. |
| `PODIUM_REPLICA_NAME` | string | (host name and a generated identifier) | Name the replica records in the store as the holder of the store retention sweep it claims, and writes to its log at each claim. Surrounding whitespace is removed, and an empty value counts as unset. A value longer than 128 bytes, that is not valid UTF-8, or that holds a control character or a Unicode format character, such as a right-to-left override, refuses startup with `config.invalid`. Set it where host names carry personal or internal names. |
| `PODIUM_DEPRECATED_RETENTION_DAYS` | integer | `90` | Days after an artifact version is deprecated before a sweep purges it. |
| `PODIUM_LAYER_RECOVERY_DAYS` | integer | `30` | Days an unregistered layer stays restorable with `podium layer restore`, and an artifact removed from its layer's source stays restorable by putting its folder back and reingesting, before a sweep purges it. |

## Session pins

These settings are environment variables only. They bound the `latest` versions the registry records per `session_id` so that a session sees one version of each artifact. A limit that is not a positive integer, and an idle timeout that does not parse or is shorter than `1s`, refuse startup with `config.invalid`. `podium config show --server` reports them as `session_pins.limit` and `session_pins.idle_timeout`, and an invalid value as set, marked `(invalid)`, with the refusal as a warning.

| Variable | Type | Default | Description |
|:--|:--|:--|:--|
| `PODIUM_SESSION_PIN_LIMIT` | integer | `100000` | Most session pins one registry process keeps for one tenant. A pin is one caller, `session_id`, and artifact, so a session that loads 50 artifacts holds 50 pins. Recording one more evicts the tenant's least recently used pin. |
| `PODIUM_SESSION_PIN_IDLE_TIMEOUT` | duration | `24h` | How long a registry process reuses a session pin that no load uses. An idle pin is never reused, and each load in any tenant drops up to 1024 idle pins, least recently used first. |

A session whose pin was evicted or dropped resolves `latest` again on its next load and keeps that answer, so it can see a newer version than its earlier loads did. The pins live in the memory of each registry process, and a restart drops them. Each replica keeps its own pins and applies the limit to them, so a deployment of three replicas holds up to three times the limit per tenant. A session keeps one snapshot only while its loads reach one replica; route requests by the `session_id` query parameter or body member at the load balancer to keep a session on one replica.

A `session_id` is at most 256 bytes. A longer one is refused with `400 registry.invalid_argument` by `search_artifacts`, `load_artifact`, and the bulk load.

The callers of a tenant share the limit. A caller that records pins up to the limit can evict other callers' pins, and it can tell from its own evicted pin that other callers loaded artifacts in the meantime. It learns a count of loads and nothing about which artifacts or versions they were.

## Request bodies

This setting is an environment variable only. A value that is not a positive integer refuses startup with `config.invalid`, and the message names the variable and the value. `podium config show --server` reports it as `request.max_body_bytes` with its source, and an invalid value as set, marked `(invalid)`, with the refusal as a warning.

| Variable | Type | Default | Description |
|:--|:--|:--|:--|
| `PODIUM_REQUEST_MAX_BODY_BYTES` | integer | `4194304` (4 MiB) | Largest request body, in bytes, that the registry reads. It covers every request body other than a request to the SCIM receiver, which `PODIUM_SCIM_MAX_BODY_BYTES` bounds. A request with a larger body is refused with `413 registry.request_too_large` and has no effect. A body at the default holds a bulk load of 50 IDs of the maximum length of 1024 characters, each also named in `version_pins` and `layer_pins`. [Request body limit](http-api#request-body-limit) describes the refusal. |

## Shutdown

These settings are environment variables only. A drain delay that does not parse or is negative, and a deadline that does not parse or is shorter than `1s`, refuse startup with `config.invalid`. `podium config show --server` reports them as `shutdown.drain_delay` and `shutdown.timeout`, and an invalid value as set, marked `(invalid)`, with the refusal as a warning.

A stop has two phases. The first SIGINT or SIGTERM starts the drain delay, during which the registry leaves the load balancer's rotation while it keeps serving. The shutdown that `PODIUM_SHUTDOWN_TIMEOUT` bounds begins when the delay ends: the registry stops accepting connections, closes idle connections, drains the requests in flight, and then waits for its background work. A second SIGINT or SIGTERM, during the delay or the shutdown, ends the process at once with exit status 128 plus the signal number, 130 for SIGINT and 143 for SIGTERM, with no drain, wait, or flush. It does so also for a process that inherited SIGINT as ignored, as a background job of a non-interactive shell does. A graceful stop lasts at most the drain delay, plus three times `PODIUM_SHUTDOWN_TIMEOUT`, plus 35 seconds for the usage, audit-volume, audit, and trace-exporter flushes, which is 85 seconds with the defaults. A supervisor that kills the process sooner can cut the usage flush or the audit-volume flush, and a webhook delivery attempt, which another replica or the next start attempts again. The [Helm chart](../deployment/modes/helm-chart#stopping-and-rolling-out) sets a grace period that covers the stop.

| Variable | Type | Default | Description |
|:--|:--|:--|:--|
| `PODIUM_SHUTDOWN_DRAIN_DELAY` | duration | `5s`; `0s` on a standalone registry | How long a registry that receives a stop signal keeps serving before its shutdown begins. During the delay `/readyz` answers `503` with `mode: not_ready` whatever its dependencies report, `/healthz` answers as before, every response carries `Connection: close` so the client opens a new connection for its next request, and the registry accepts connections, serves requests, and runs its background work as before. When the delay begins, the registry ends each open [event stream](http-api#events-stream) and refuses new ones with `503 registry.unavailable`, so subscribers resume on another replica. The registry logs `podium-server draining for <delay> before it stops accepting connections (PODIUM_SHUTDOWN_DRAIN_DELAY)` when the delay begins. `0s` begins the shutdown at the signal, and so does a signal that arrives before the registry logs `podium-server listening on`. The default is `0s` on a standalone registry, one on the SQLite store, which serves no load balancer, so Ctrl-C stops a standalone `podium serve` at once. An operator who places several standalone registries behind one load balancer sets the variable explicitly, because each of them takes the `0s` default. A load balancer that probes `/readyz` stops routing to the replica during the delay when its check interval times its failure threshold is shorter than the delay. |
| `PODIUM_SHUTDOWN_TIMEOUT` | duration | `15s` | Longest a stopping registry drains the requests in flight, waits for the ingest cycles that trust policy changes requested, and waits for the work it runs in the background that writes its stores, each in turn, such as the store retention sweep, the vector outbox drain and the vector re-key drain it runs, the semantic overlap startup pass and sweep, the usage flush and retention pass, the retry of the unserved-row pass, the change-event retention sweep, and webhook delivery attempts. The wait also covers the change-event feed's read of the record of events, which the registry cancels when the drain delay begins, and a read still running at the deadline is named among the work the registry logs. A registry whose shutdown has begun claims no further webhook delivery and closes no debounce window; an attempt already running is not cancelled when the shutdown begins and runs until the deadline, and one still unfinished then is cancelled, logged, and attempted again later by another replica or the next start. The wait for the background work ends one deadline after the earlier of the start of that wait and the first work the retention sweep does after the shutdown stopped it, and that work ends by the same time. When the drain of the requests in flight ends at the deadline, the registry logs a line that starts with `shutdown: stopped waiting` and names the method and path of each request still running, such as `POST /v1/artifacts:batchLoad` for a bulk load whose body has not arrived, without its query string, and the process exits with status 1. When the wait for the background work ends at the deadline with work still running, the registry logs a line that starts with `shutdown: stopped waiting` and names it. A call that work still makes fails once the registry closes its stores on SQLite, Postgres, sqlite-vec, and pgvector; on Pinecone, Weaviate Cloud, and Qdrant Cloud it continues until its own deadline or until the process exits. |

## Quotas

These settings are environment variables only. `podium admin tenant` sets the per-tenant values.

| Variable | Type | Default | Description |
|:--|:--|:--|:--|
| `PODIUM_QUOTA_SEARCH_QPS` | integer | `0` | Deployment default for the search QPS limit. It applies to every tenant whose own `search_qps` is zero, and on a multi-tenant registry to requests that resolve to no tenant. A request over the limit is refused with `quota.search_qps_exceeded`. Each replica applies the limit to the requests it serves, so a deployment of N replicas admits up to N times the rate. `0` sets no deployment default, and a negative or non-integer value refuses the start. On a single-tenant registry it is the search QPS limit. |
| `PODIUM_QUOTA_MATERIALIZE_RATE` | integer | `0` | Deployment default for the materialization rate limit, in requests per second. It applies to every tenant whose own `materialize_rate` is zero, and on a multi-tenant registry to requests that resolve to no tenant. A `load_artifact` request over the limit is refused with `quota.materialize_rate_exceeded`. A bulk-load item over the limit is reported with that code inside the batch's 200 response. Each replica applies the limit to the requests it serves, so a deployment of N replicas admits up to N times the rate. `0` sets no deployment default, and a negative or non-integer value refuses the start. On a single-tenant registry it is the materialization rate limit. |
| `PODIUM_QUOTA_AUDIT_VOLUME_PER_DAY` | integer | `0` | Deployment default for the daily audit-event cap. It applies to every tenant whose own `audit_volume_per_day` is zero. Once a tenant's count for the current UTC day reaches the limit, new ingest writes to that tenant's layers are refused with `quota.audit_volume_exceeded`, and reads continue to serve. The count is kept in the metadata store, shared by every replica, and survives a restart. `0` sets no deployment default, and a negative or non-integer value refuses the start. On a single-tenant registry it is the audit volume limit. |
| `PODIUM_AUDIT_VOLUME_FLUSH_INTERVAL` | duration | `10s` | Interval at which each registry replica adds the audit events it buffered to the shared daily audit-volume count, at least `1s`. A replica also flushes once at a graceful shutdown. The interval bounds how far the count trails the events other replicas emitted, as [Quotas across replicas](../deployment/modes/clustered#quotas-across-replicas) describes. A value below `1s` or one that does not parse refuses the start with `config.invalid`. |
| `PODIUM_MAX_USER_LAYERS` | integer | `0` | Deployment default for the per-identity user-defined-layer cap. It applies to every tenant whose own `max_user_layers` is zero. `0` selects 3. A negative or non-integer value refuses the start, so the variable cannot disable the cap. A single-tenant registry reads its tenant's stored `max_user_layers`, so a non-zero stored value applies there ahead of this variable. |

## Read-only mode

[Capacity](../deployment/operations/capacity#read-only-mode) describes the fallback to read-only mode when the metadata store primary is unreachable.

| Key | Variable | Type | Default | Description |
|:--|:--|:--|:--|:--|
| `read_only.probe_failures` | `PODIUM_READONLY_PROBE_FAILURES` | integer | `3` | Consecutive failed probes before the registry enters read-only mode. `0` disables the probe. Only the variable can set `0`, because the key ignores a value below `1`. |
| `read_only.probe_interval_seconds` | `PODIUM_READONLY_PROBE_INTERVAL` | integer | `5` | Interval between probes, in seconds. |

## Metrics, tracing, and logs

These settings are environment variables only. [Audit and observability](../deployment/operations/observability) describes the metric set and the spans.

| Variable | Type | Default | Description |
|:--|:--|:--|:--|
| `PODIUM_METRICS` | boolean | `true` | Serve the Prometheus endpoint at `/metrics` and record request metrics. `false` removes both. |
| `PODIUM_METRICS_TOKEN` | string | (none) | Bearer token that `/metrics` requires, at least 32 characters with no whitespace. Without it, and without `PODIUM_METRICS_ADDR`, the main listener serves `/metrics` only on a loopback bind with no declared fronting proxy. See [Protect the metrics endpoint](../deployment/operations/observability#protect-the-metrics-endpoint). |
| `PODIUM_METRICS_ADDR` | string | (none) | `host:port` of a separate listener that serves `/metrics` alone. When set, the main listener serves no `/metrics`. An address that is not a loopback address requires `PODIUM_METRICS_TOKEN`. |
| `PODIUM_TRACING` | string | (none) | `otlp` exports spans over OTLP/HTTP, and `stdout` writes them to standard output. `off`, `none`, and `false` disable export. Any other value refuses startup. Unset, a set `OTEL_EXPORTER_OTLP_ENDPOINT` or `OTEL_EXPORTER_OTLP_TRACES_ENDPOINT` turns OTLP export on. The exporter reads the standard `OTEL_EXPORTER_OTLP_*` variables. |
| `PODIUM_ACCESS_LOG` | boolean | `true` | Write one log line per served request with its operation, status, and elapsed time. `false` silences it. |

## Notifications

These settings are environment variables only. [Notifications](../deployment/operations/observability#notifications) describes each provider and its settings.

| Variable | Type | Default | Description |
|:--|:--|:--|:--|
| `PODIUM_NOTIFICATION_PROVIDER` | string | (none) | `noop`, `log`, `webhook`, `email` (or `smtp`), or `multi`. |
| `PODIUM_NOTIFICATION_WEBHOOK_URL`, `PODIUM_NOTIFICATION_WEBHOOK_SECRET` | string | (none) | Receiver URL and HMAC key of the `webhook` provider. |
| `PODIUM_NOTIFICATION_SMTP_HOST`, `PODIUM_NOTIFICATION_SMTP_PORT`, `PODIUM_NOTIFICATION_SMTP_FROM`, `PODIUM_NOTIFICATION_SMTP_TO`, `PODIUM_NOTIFICATION_SMTP_USERNAME`, `PODIUM_NOTIFICATION_SMTP_PASSWORD` | string | (none) | Relay, sender, recipients, and credentials of the `email` provider. |
| `PODIUM_NOTIFICATION_SMTP_TLS` | string | `opportunistic` | STARTTLS requirement of the `email` provider. `opportunistic` uses STARTTLS when the relay offers it and sends without it otherwise. `required` sends no notification when the relay does not offer STARTTLS. Any other value refuses startup with `config.invalid`, whichever provider is selected. |

## Outbound webhooks

These settings are environment variables only. [Outbound webhooks](../deployment/operations/outbound-webhooks) describes the receivers and the URL policy.

| Variable | Type | Default | Description |
|:--|:--|:--|:--|
| `PODIUM_WEBHOOK_ALLOWED_TARGETS` | string | (none) | Comma-separated hosts or CIDRs that the receiver URL policy permits in addition to public addresses. A malformed entry refuses startup. |
| `PODIUM_WEBHOOK_ATTEMPT_TIMEOUT` | duration | `30s` | Longest time one delivery attempt takes, from the URL check to the end of the receiver's response. An attempt still running then counts as a retryable failure. A replica's claim on a delivery lasts twice this value. A value that does not parse or is not above zero refuses startup with `config.invalid`. |
| `PODIUM_WEBHOOK_POLL_INTERVAL` | duration | `1s` | How often each replica checks the metadata store for events to expand and for deliveries and debounce windows that are due. A replica also checks right after it records events of its own. A value that does not parse or is not above zero refuses startup with `config.invalid`. |
| `PODIUM_WEBHOOK_MAX_FAILURES` | integer | `32` | The receiver's failure count at which it is disabled. The count is consecutive failed deliveries across every replica, and a delivered event resets it. `0` selects the default. |
| `PODIUM_WEBHOOK_RETRY_BACKOFF` | string | `1s,2s,4s,8s,16s,30s,60s` | Comma-separated durations between the attempts of one delivery. After the n-th retryable failure the delivery is due again once the n-th entry has passed; a retryable failure with no n-th entry fails the delivery. An entry that is not a duration of zero or more refuses startup with `config.invalid`. |

The registry keeps receivers in its metadata store and reads no receiver file. A release before 0.8.0 read receivers from the file that `PODIUM_WEBHOOK_STORE_PATH` named. A start where that variable is set logs a warning that the file's receivers are not registered. [Upgrade notes](../deployment/operations/upgrade-notes#outbound-webhook-receivers-in-the-metadata-store) give the steps that register them again.

## Cryptography profile

The cryptography profile decides which algorithms a process accepts where it uses cryptography. Under `default`, every surface behaves as the rest of this page describes. Under `cnsa2`, a process accepts only the algorithms of the NSA Commercial National Security Algorithm Suite 2.0 (ML-KEM-1024, ML-DSA-87, SHA-384 or SHA-512, and AES-256) on every surface that `PODIUM_CRYPTO_EXCEPTIONS` does not name. The profile constrains algorithms alone: whether a connection uses TLS, whether a consumer verifies signatures, and which address a process binds stay with their own settings. Each process reads its own profile from its own environment, and the registry never sends its profile to a consumer. These settings are environment variables only. [CNSA 2.0 profile](../deployment/operations/cnsa-2) gives the preparation, configuration recipes for common deployments, and the TLS settings of the servers around Podium.

| Variable | Type | Default | Description |
|:--|:--|:--|:--|
| `PODIUM_CRYPTO_PROFILE` | string | `default` | `default` or `cnsa2`, compared exactly. The registry and `podium-mcp` read it at start, `sign-stored-rows` reads it as a start does, every other `podium` command reads it when it starts, and the language SDKs read it at construction. Any other value, the empty string and white space included, refuses the start with `config.invalid` naming the variable. The empty string is refused rather than read as unset, because it would otherwise run as `default` a process meant to run under `cnsa2`. |
| `PODIUM_CRYPTO_EXCEPTIONS` | string | (empty) | Comma-separated exception entries, each a surface name from the table below, alone or followed by `:cnsa1` where the surface allows it. Space, tab, line feed, vertical tab, form feed, and carriage return around an entry are trimmed, no other character is trimmed, and a blank entry is dropped. The registry, `podium-mcp`, and every `podium` command check the list under both profiles, and refuse to start with `config.invalid` for an unknown surface, a level other than `:cnsa1`, `:cnsa1` on `signing` or `content-pin`, and a surface named twice; the message lists the surface names. The list has no other effect under `default`. |

`podium version` reports the profile and the entries, and reports a value it cannot use as invalid without failing. Every other `podium` command refuses such a value with exit status 2 before it reads another setting.

### Surfaces

A surface is the unit of an exception.

| Surface | Covers | Levels |
|:--|:--|:--|
| `signing` | The registry signing key and its `verify:` keys, the audit anchor key, a consumer's verification key set and the delivery record version it accepts, and the key of `podium sign` and `podium verify` | bare |
| `content-pin` | `sha256:` content pins in requests, and `sha256:` values given to `podium sign --content-hash` and `podium verify --content-hash` | bare |
| `identity` | OIDC and runtime token signatures, and the TLS of OIDC discovery, the JWKS, the device flow, and the web UI code exchange | bare or `:cnsa1` |
| `objectstore` | The TLS of the S3 object store and its IAM credentials client, and of a consumer's presigned and `manifest_body_url` fetches to an origin other than the registry's | bare or `:cnsa1` |
| `postgres` | The TLS of the metadata store and pgvector, their client certificate, and `sslmode=prefer` and `allow` | bare or `:cnsa1`; `prefer` and `allow` need a bare entry |
| `git-transport` | Git over HTTPS and over SSH for `git` layer sources | bare or `:cnsa1`; SSH needs a bare entry |
| `attestation` | Certificate signers and key-based signers whose key is not ML-DSA-87, and the bundles they accept | bare or `:cnsa1` |
| `sigstore` | The TLS of the Sigstore and TUF endpoints, and of the GitHub API requests of `podium layer register --trust-preset github-actions` and `podium attest init` | bare or `:cnsa1` |
| `webhooks` | The TLS of outbound webhook and notification webhook requests, and their `X-Podium-Signature` header | bare or `:cnsa1`; the header needs a bare entry |
| `smtp` | The STARTTLS session of notification email | bare or `:cnsa1` |
| `audit-export` | The TLS of the HTTP and OTLP audit destinations and their client certificate | bare or `:cnsa1` |
| `tracing` | The TLS of OTLP trace export and its client certificate | bare or `:cnsa1` |
| `embedding` | The TLS of the embedding provider | bare or `:cnsa1` |
| `vector` | The TLS of an external vector backend | bare or `:cnsa1` |
| `registry-client` | A consumer's connection to the registry, a presigned or `manifest_body_url` fetch from the registry's own origin included | bare or `:cnsa1` |
| `url-probes` | The URL probes of ingest and `podium lint` | bare or `:cnsa1` |

A bare entry admits what the surface does under `default`. A `:cnsa1` entry admits CNSA 1.0 cryptography on its surface: on a TLS surface, TLS 1.3 with `TLS_AES_256_GCM_SHA384`, a group based on P-384 or ML-KEM-1024, a P-384 or ML-DSA-87 leaf key, and certificate-authority keys and signatures under P-384, RSA of at least 3072 bits, or ML-DSA-87; on `identity`, `ES384` tokens and `RS384` and `RS512` tokens under RSA keys of at least 3072 bits; and on `attestation`, key-based signers with a P-384 key. A `:cnsa1` entry never admits SHA-256 or MD5 as a signature or MAC digest, HMAC-SHA256, TLS 1.2, or a 256-bit elliptic curve.

The posture reports these hashes as *by protocol*, with no entry, because the peer's protocol fixes them: SigV4 request signing on `objectstore`, Postgres password authentication on `postgres`, PKCE `S256` on `identity`, Git SHA-1 object IDs on `git-transport`, and the HMAC-SHA256 of inbound forge webhooks.

### Startup refusal

Under `cnsa2`, the registry refuses to start with `config.crypto_profile_violation` when its own configuration uses cryptography that the profile refuses on a surface without an entry. The one refusal lists every violation, each with its surface, the setting or file that holds it, and the entry that admits it. The registry evaluates:

- its signing key, its `verify:` keys, and its audit anchor key, each a violation unless it is an ML-DSA-87 key;
- the records of `PODIUM_RUNTIME_KEYS_PATH`, where an `ML-DSA-87` record needs no entry, an `ES384` record, or an `RS384` or `RS512` record over RSA of at least 3072 bits, needs `identity:cnsa1`, and every other record needs `identity`;
- the signers of the trust floor, of `PODIUM_LAYER_TRUST_REQUIREMENTS_FILE`, and of the layers declared in `registry.yaml`;
- a declared `git` layer whose source uses SSH;
- the `sslmode` of `PODIUM_POSTGRES_DSN` and of the pgvector DSN, resolved with the `PG*` variables and the service file: `prefer` and `allow` need a bare `postgres` entry, and `verify-ca` or `verify-full` with `sslsni=0` is refused;
- the client certificate of each Postgres connection, `PODIUM_AUDIT_TLS_CERT_FILE`, and the OTLP client certificate, each a violation unless its key is ML-DSA-87, or P-384 under a `:cnsa1` entry.

The refusal comes before the registry binds its listener or writes anything. A key file that does not exist yet passes, because the registry generates it as an ML-DSA-87 key. A layer registered at run time whose stored trust policy names a signer the profile refuses, or whose Git source uses SSH, is named in the start log and refused at ingest rather than at the start.

`podium-mcp` refuses to start with the same code when its policy is above `never` and its verification key set holds an Ed25519 key, when a signer of its attestation policy files is one the profile refuses, and when the client certificate of its local audit stream holds a key the profile refuses. `podium sync` and `podium verify` refuse a signer of their policy files, and an Ed25519 key in their verification key set while their policy is above `never`, the same way and exit 2. A certificate signer and an ECDSA P-256 key-based signer need a bare `attestation` entry, an ECDSA P-384 key-based signer needs `attestation:cnsa1`, and an ML-DSA-87 key-based signer needs none.

### Refusals at use

Under `cnsa2`, a process also refuses cryptography that it meets while it runs. A consumer reports such a refusal with `materialize.crypto_profile_violation` and names the surface in `details.surface`:

- A consumer whose verification policy is above `never` refuses a version 3 delivery record, whose signature is Ed25519, on the `signing` surface. A registry whose signing key is ML-DSA-87 serves version 4. `podium-mcp` treats a cached version 3 record as a cache miss.
- `podium-mcp` refuses a `load_artifact` call whose version is a `sha256:` content pin, and `podium artifact show` refuses such a `--version`, before either sends a request (`content-pin`). The registry answers a `load_artifact` request or a batch item that carries a `sha256:` pin with `400` and the same code. A `sha384:` pin passes everywhere.
- `podium sign --content-hash` and `podium verify --content-hash` refuse a `sha256:` value with exit status 1 (`content-pin`). Both refuse an Ed25519 registry-managed key, and the `sigstore-keyless` provider without a bare `attestation` entry, with `config.crypto_profile_violation` and exit status 2.
- A consumer's attestation check does not count a bundle of a signer the profile refuses, and does not count a bundle of an ML-DSA-87 or ECDSA P-384 key-based signer that lists a subject without a `sha384` digest, unless `attestation` has a bare entry. When that leaves a requirement unmet, the failure carries `materialize.crypto_profile_violation` with the surface `attestation`, and it is a warning under `warn`. Sign with `podium attest`, which writes both digests.

The registry applies the same rules on its own side. Each ingest cycle of a layer whose stored trust policy names a signer the profile refuses, and whose resolved mode is above `none`, fails with `ingest.attestation_policy_invalid` and the constraint `crypto_profile`. A bundle that meets every other condition and lists a subject without a `sha384` digest under an ML-DSA-87 or ECDSA P-384 key-based signer is refused with the reason `crypto_profile` in `details.bundles`, and `podium attest check --requirements` under `cnsa2` reports the same reason. The registry skips a JWKS key that the profile refuses on `identity`: every key other than an `AKP` key for `ML-DSA-87`, with `identity:cnsa1` also admitting an `EC` key on P-384 for `ES384` and an `RSA` key of at least 3072 bits for `RS384` and `RS512`. A token under a skipped key, or under an admitted key with an algorithm the profile refuses, such as `RS256`, fails with `auth.untrusted_token`, and a key set with no usable key left is a failed fetch whose message names the profile. Without a bare `git-transport` entry, each Git fetch over SSH, of any layer however it was registered, fails before it connects as a fetch from an unreachable remote fails, with `ingest.source_unreachable`, and the registry logs the host and the surface. Outbound webhook deliveries and notification webhook requests carry `X-Podium-Signature-384` alone unless `webhooks` has a bare entry, so move every receiver to that header before removing the entry.

A registry and a `podium-mcp` local audit stream under `cnsa2` write `audit-event.v2` records, and the registry records the audit marker, which keeps it on version 2 after the profile is removed. An offline `podium admin erase` or `podium admin retention` run under `cnsa2` re-chains under version 2, so run the offline forms with the registry's own settings.

### Posture

The registry and `podium-mcp` log a posture table when they start, under both profiles. Each line names a surface, and under `cnsa2` its state, with the effective setting:

```text
posture: cryptography profile cnsa2, exceptions signing
posture: signing: excepted, signing key Ed25519 3f6a1c0b9d2e4f57
posture: postgres: cnsa2, PODIUM_POSTGRES_DSN sslmode=verify-full
posture: inbound: outside Podium
posture: WARNING: signing: registry signing key 3f6a1c0b9d2e4f57 is an Ed25519 key; rotate it to ML-DSA-87 ...
```

The states are `cnsa2`, `excepted:cnsa1`, `excepted`, `by protocol`, `no cryptography` (no TLS by configuration, signing off, or a verification policy of `never`), and `unanchored` (an audit chain with no anchor key). A line for an excepted surface whose startup checks found no violation ends with `(the entry covers no startup violation)`.

Under both profiles the table warns about each configured use of a 256-bit elliptic curve: an Ed25519 registry or anchor key, a `podium-mcp` key set that holds an Ed25519 key beside an ML-DSA-87 key, an ECDSA P-256 key-based signer in a trust policy, an `ES256` or `EdDSA` runtime key, and a P-256 or Ed25519 client certificate key. It also warns while a registry's audit chain is version 1. Under `default` these warnings refuse nothing. The registry reports its posture through its log alone.

The log also records what a process observes after the start: a JWKS key that is an `EC` key on P-256 or an `OKP` key on Ed25519 logs a warning the first time its key ID is fetched, an Ed25519 or ECDSA P-256 key that the SSH agent offers for a Git fetch logs a warning at its first use, an accepted attestation bundle whose only verified time is the signed entry timestamp of its log entry logs a line once per signer and instance, and a refresh of the `public-good` trusted root that changes its set of certificate-authority, timestamp-authority, or log keys logs a notice.

### Outbound TLS

Under `default`, Podium's own TLS clients keep the Go defaults, which offer the hybrid group `SecP384r1MLKEM1024` beside `X25519MLKEM768` and send key shares for `X25519MLKEM768` and `X25519`. A server selects `SecP384r1MLKEM1024` from a Podium client when it ranks that group in a preference tier of its own above the others, at the cost of one HelloRetryRequest. The object store, Postgres, Git over HTTPS, Sigstore, and trace export clients are the ones their libraries build.

Under `cnsa2`, every outbound surface without a bare entry uses a transport of its own, which offers TLS 1.3 alone and the groups `SecP384r1MLKEM1024` and `MLKEM1024`, plus P-384 at `:cnsa1`. After each handshake, the process refuses the connection unless the session negotiated TLS 1.3, one of those groups, and `TLS_AES_256_GCM_SHA384`, the server's leaf certificate holds an ML-DSA-87 key (or P-384 at `:cnsa1`), and every certificate authority of the verified chain holds an ML-DSA-87 key and signs with ML-DSA-87 (or, at `:cnsa1`, P-384 or RSA of at least 3072 bits with SHA-384 or SHA-512). The same checks apply through an `https://` proxy. A Go TLS client always offers AES-128-GCM first, so a server passes only when it is configured to select `TLS_AES_256_GCM_SHA384`, and a Go-based server such as MinIO, the OpenTelemetry Collector, Caddy, or Traefik is refused. The Go 1.27 client offers no ML-DSA scheme for certificate signatures, and OpenSSL 3.6 then refuses to send a certificate that an ML-DSA-87 key signed, so an OpenSSL peer that presents an ML-DSA-87 leaf under a certificate authority that signs with ECDSA P-384 and SHA-384 connects at `:cnsa1`, and a surface with no entry refuses it.

A refused connection carries no request. The registry takes the surface's own failure path, such as a failed JWKS fetch, a failed webhook delivery attempt, or a failed URL probe, and logs `cnsa2: refused the TLS session with <host> on the <surface> surface: <check>`. A consumer reports `materialize.crypto_profile_violation` with `details.surface`, and never reports a refused connection as an unreachable registry: `podium-mcp` reports the refusal under `offline-first` rather than serving from its cache, and `podium sync` reports it and exits 1 under `offline-first` and `always-revalidate` alike, rather than leaving its output in place as an offline run or reporting `network.registry_unreachable`. `podium sync` names the surface in its error message.

Under `cnsa2` the Postgres connections of the metadata store and pgvector are resolved from the DSN, the `PG*` variables, and the service file. `require` checks the session, and also the chain when `sslrootcert` or `~/.postgresql/root.crt` names a root; `verify-ca` verifies the chain against the root; and `verify-full` also checks the name of the host that each connection dials. A host given as an IP address sends no server name, so a multi-host DSN under `verify-full` refuses a session to such a host; give each host by name. The OTLP exporter's TLS and timeout come from `OTEL_EXPORTER_OTLP_CERTIFICATE`, `OTEL_EXPORTER_OTLP_CLIENT_CERTIFICATE`, `OTEL_EXPORTER_OTLP_CLIENT_KEY`, `OTEL_EXPORTER_OTLP_TIMEOUT`, and their `OTEL_EXPORTER_OTLP_TRACES_` forms under both profiles. Git over SSH keeps the defaults of `golang.org/x/crypto/ssh` and needs a bare `git-transport` entry under `cnsa2`.

## Settings in the Helm chart

The Helm chart configures the registry through environment variables and mounts no `registry.yaml`. A setting reaches a chart-deployed pod in one of these ways:

- **A chart value.** The chart renders some `config.*` values as `env:` entries, such as `config.bind` as `PODIUM_BIND` and `config.identityProvider.issuer` as `PODIUM_OAUTH_ISSUER`. [How values reach the pod](../deployment/modes/helm-chart#how-values-reach-the-pod) lists them.
- **The Secret.** The pod loads every key of the Secret that `existingSecret` names as an environment variable through `envFrom:`. Put DSNs, API keys, and other secrets there under the variable names on this page.
- **`extraEnv`.** Entries of `extraEnv` are appended to the container's `env:` list.

To set a `registry.yaml` key on the chart, set the variable in the same row of this page. An `env:` entry takes precedence over the same name arriving through `envFrom:`, so a value the chart renders overrides the Secret.

A key that has no variable, such as `layers`, `discovery`, `freeze_windows`, and `pii_redaction.patterns`, takes effect only from a file. The chart offers no value that mounts one, so such a key requires a `registry.yaml` mounted into the pod outside the chart and `PODIUM_CONFIG_FILE` set through `extraEnv`. [Helm chart reference](../deployment/modes/helm-chart) covers the chart values.
