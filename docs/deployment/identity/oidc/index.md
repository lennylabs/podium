---
title: OIDC
nav_order: 1
description: "The oidc-jwt identity provider: configuration, settings, audiences, issuer and claim matching, and request outcomes, followed by the per-IdP cookbooks and common pitfalls."
---

# OIDC

Under the `oidc-jwt` identity provider, the registry verifies an IdP-signed JWT on every request. This page is the reference for `oidc-jwt`. The [cookbooks](#cookbooks) apply it to a specific identity provider (IdP), together with the device-code flow that developer machines use to acquire tokens. [Identity](../) compares `oidc-jwt` with the other providers.

## How OIDC identity works

- **Token acquisition.** A CLI, an SDK, or another API client acquires a token from the IdP through the `oauth-device-code` flow and caches it in the OS keychain. On a registry that enables the browser flow, the registry obtains a token for the browser through its own authorization-code exchange and returns it in the `__Host-podium_session` cookie. A gateway in front of the registry can also authenticate the caller and forward the caller's token.
- **Token verification.** The registry verifies each presented token against the issuer's JWKS, which it resolves from the discovery document at `<issuer>/.well-known/openid-configuration`. It selects the signing key by `kid`, accepts only asymmetric signing algorithms (RSA, ECDSA, EdDSA, and ML-DSA-87) under the [key minimum](#signing-key-minimum), and validates `iss`, `aud`, `exp`, and `nbf`.
- **Claims.** The registry records the caller's subject (`sub` unless [`subject_claim`](#subject-claim) names another claim) and, when the token's `email_verified` claim is `true` or the registry sets [`PODIUM_ACCEPT_UNVERIFIED_EMAIL`](#oidc-jwt-settings), its `email` (see [Verified email](../../content/access-control#verified-email)), and reads group membership from the `groups` claim unless `groups_claim` names another. On a multi-tenant registry it reads the tenant from the `org_id` claim, as [Tenants and admins](../tenants) describes.
- **Group resolution.** The registry resolves group membership from the token's group claim through the `IdpGroupMapping` adapter, and from a directory the IdP pushes over SCIM 2.0. [Groups and SCIM](../groups) describes both.

The registry checks the token rather than the network path, so the same verification serves a registry that clients reach directly and one behind a gateway.

## Configure oidc-jwt

1. Decide where the token arrives. A client that reaches the registry directly presents it as `Authorization: Bearer <token>`. A gateway forwards it as `Bearer <token>` in `Authorization`, or in a custom header such as `X-Forwarded-Access-Token` that `token_header` names. The gateway does not need to strip a client-supplied token, because a forged token fails verification.
2. Add the `identity_provider:` block to `registry.yaml`. Every server key nests under the top-level `registry:` mapping, as [File layout](../../../reference/configuration#file-layout) describes.

```yaml
# registry.yaml  (single-node or clustered server, fronted by a gateway)
registry:
  identity_provider:
    type: oidc-jwt
    issuer: https://acme.okta.com/oauth2/default   # must be https
    audience: https://podium.acme.com
    # audience:                                # or a list, when one registry answers to several values
    #   - https://podium.acme.com
    #   - 8e1f0c3a-podium-cli
    token_header: Authorization   # default; value parsed as "Bearer <token>" for any header name
    jwks_cache_ttl_seconds: 300   # default
    jwks_stale_grace_seconds: 300   # default; 0 stops trusting the cached keys at the TTL
    # subject_claim: idsub                       # AD FS; default: sub
    # groups_claim: http://schemas.microsoft.com/ws/2008/06/identity/claims/groups   # AD FS; default: groups
```

3. Set `issuer` and `audience` for the IdP. The [settings table](#oidc-jwt-settings) lists every key and its environment override.
4. Restart the registry.

The registry then accepts each request that carries a valid token from the configured issuer, and resolves the caller's identity and groups from its claims. [Request outcomes](#request-outcomes) lists what happens to a request that does not.

## oidc-jwt settings

| Setting | Environment override | Default | Notes |
| --- | --- | --- | --- |
| `identity_provider.issuer` | `PODIUM_OAUTH_ISSUER` | required | Must use `https`. The registry derives the JWKS from `<issuer>/.well-known/openid-configuration`. |
| `identity_provider.audience` | `PODIUM_OAUTH_AUDIENCE` | required | Audience values this registry answers to. A token is accepted when its `aud` claim carries at least one configured value. The config-file key takes a string or a list of strings, and the environment variable takes a comma-separated list. |
| `identity_provider.token_header` | `PODIUM_OAUTH_TOKEN_HEADER` | `Authorization` | Header carrying the token, parsed as `Bearer <token>` for any header name. |
| `identity_provider.jwks_cache_ttl_seconds` | `PODIUM_OAUTH_JWKS_CACHE_TTL_SECONDS` | `300` | A `kid` absent from the cached set forces an earlier refresh. |
| `identity_provider.jwks_stale_grace_seconds` | `PODIUM_OAUTH_JWKS_STALE_GRACE_SECONDS` | `300` | Seconds past the cache TTL during which the registry keeps verifying against the cached JWKS while every refresh fails. An integer from `0` to `86400`, where `0` allows no grace. Any other value refuses startup with `config.invalid`. [Issuer outages](#issuer-outages) describes the behavior. |
| `identity_provider.accept_unverified_email` | `PODIUM_ACCEPT_UNVERIFIED_EMAIL` | `false` | Record the `email` claim whatever `email_verified` holds. Without it, an email the token does not mark verified matches no `users:` entry and no SCIM member. [Verified email](../../content/access-control#verified-email) describes the risk. |
| `identity_provider.expected_organization` | `PODIUM_EXPECTED_ORGANIZATION` | (unset) | On a single-tenant registry, the `org_id` value every caller carries. A caller whose `org_id` is absent or differs is anonymous. [Organization visibility](../../content/access-control#organization-visibility) describes it. |
| `identity_provider.subject_claim` | `PODIUM_OAUTH_SUBJECT_CLAIM` | `(unset; sub)` | Claim read as the caller's subject. When it is set the registry reads that claim alone and rejects a token that does not carry it with `auth.untrusted_token`. AD FS access tokens carry `idsub` and no `sub`. |
| `identity_provider.groups_claim` | `PODIUM_OAUTH_GROUPS_CLAIM` | `(unset; groups)` | Claim read for group membership. AD FS issuance rules emit the full claim-type URI (`http://schemas.microsoft.com/ws/2008/06/identity/claims/groups`) unless authored with a short name. Single-value and multi-value forms are both accepted. |

## Multiple audiences

A deployment lists more than one audience value when the same registry is addressed by more than one audience from one trusted issuer.

- The OAuth device authorization grant is the case this covers. That request carries `client_id` and `scope` and cannot name a target resource. An IdP that stamps the client identifier on the resulting access token therefore issues a different `aud` than it issues for a token exchange that names the registry's API URI.
- Each listed value is a trust decision the operator makes at startup. The set never grows at runtime.
- The audience decides whether a token is verified at all, and it does not narrow what a caller may do. A caller admitted under any listed value has the same effective view, the same grants, and the same [audit](../../operations/observability#audit-log) identity. A deployment that needs two entrances to one catalog to differ in privilege runs two registries.
- A listed value that another resource server also accepts admits every token that the issuer mints for that server. A client identifier shared across applications has the same effect. List a client identifier only where it is assigned to a single application.
- A comma is legal in a URI and cannot be written in the environment form, which splits on commas. Write such a value in the config file, where a string is one audience verbatim.
- A client process that shares the registry's environment reads `PODIUM_OAUTH_AUDIENCE` as the one value it asks for, and it sends the comma-separated list verbatim. Give a co-located client its own `--audience` or its own environment.
- The registry asks the IdP for the first configured value when it initiates a flow itself, which is the browser sign-in redirect described under [Web UI](../#web-ui). A deployment that enables that flow lists the value its browser client is issued first. The order of the remaining entries does not affect verification.

## Issuer matching

The registry accepts a token's `iss` when it matches the configured issuer, or the `access_token_issuer` published by the discovery document that the issuer resolves. It trims a trailing slash from the configured issuer and from the token's `iss` before comparing them, so an issuer URL written either way is accepted.

AD FS needs the second form. It serves discovery under `https://<host>/adfs` and stamps the federation-service identifier `http://<host>/adfs/services/trust` on the access token, so no single configured value covers both roles. The signing keys still come from the `jwks_uri` in that same `https` document, so the set of trusted keys is unchanged. When the document publishes an `access_token_issuer` that differs from the configured issuer, the registry logs both accepted values at startup.

## Subject claim

A deployment that sets `identity_provider.subject_claim` lists values of the named claim in its `users:` entries, in `PODIUM_OPERATOR_ADMINS`, and in `PODIUM_BOOTSTRAP_ADMINS`. The instance-operator grant and the per-tenant admin grants match the recorded subject and have no email fallback. A `sub` value left in either variable grants nothing once the registry records another claim as the subject. The named claim must also identify one principal for the life of the deployment, because the recorded subject carries layer visibility, user-defined layer ownership, and admin and operator grants.

## Group membership under oidc-jwt

The registry reads group membership from the token's `groups` claim, or from the claim that `groups_claim` names, on every verified token. The `IdpGroupMapping` adapter rewrites the claim's values to registry-side group names, and it names no claim itself. A registry that also mounts the SCIM receiver matches SCIM-resolved membership in addition to the claim-derived groups. [Groups and SCIM](../groups) configures both.

## Request outcomes

| Request | Outcome |
| --- | --- |
| The token fails signature, `iss`, or `aud` validation | Rejected with `auth.untrusted_token`. |
| The token has expired | Rejected with `auth.token_expired`. |
| The configured token header carries no `Bearer` credential | Anonymous, and sees public visibility only. |
| The issuer's JWKS is unreachable and no key set was ever fetched, or the cached set is older than the TTL plus the stale grace | Verification fails closed, and the request is anonymous rather than rejected. |
| The issuer's JWKS is unreachable and the cached set is within the TTL plus the stale grace | The registry verifies against the cached set. |

On a registry that enables the browser flow (see [Web UI](../#web-ui)), a request without a `Bearer` credential is anonymous only when it also presents no valid `__Host-podium_session` cookie. The registry still reads the configured token header first. A registry with the browser flow disabled reads no cookie.

## Signing key minimum

The registry uses a key from the issuer's JWKS under these rules:

| Key type (`kty`) | Tokens it verifies | Requirement |
| --- | --- | --- |
| `RSA` | `RS256`, `RS384`, and `RS512` | A modulus of at least 2048 bits. |
| `EC` | The algorithm of its curve: `ES256` for P-256, `ES384` for P-384, and `ES512` for P-521 | A token whose `alg` names another curve's algorithm is rejected with `auth.untrusted_token`. |
| `OKP` | `EdDSA` | The Ed25519 curve. |
| `AKP` | `ML-DSA-87` | The `alg` member is `ML-DSA-87`, and `pub` holds a 2592-byte ML-DSA-87 public key. |

The registry skips a key that does not meet its requirement, as it skips a key of a type it does not use, and the other keys of the set keep verifying. For an RSA key below 2048 bits it also logs a line that names the key's `kid` and size, once per key ID while the process runs:

```text
oidc-jwt: skipping JWKS key kid="<kid>" of issuer <issuer>: identity: key below the identity key minimum: RSA key is 1024 bits, want at least 2048
```

A key set in which no key is usable counts as a failed fetch. At startup the registry refuses to start, as it does when the JWKS is unreachable. At run time the cached set keeps verifying within the stale grace, as [Issuer outages](#issuer-outages) describes. A registry whose IdP publishes only RSA keys below 2048 bits therefore refuses to start.

An ML-DSA-87 access token is larger than the 4096 bytes that browsers store for one cookie, because its signature alone is 4627 bytes before base64url encoding. The web UI's browser sign-in returns the token in the `__Host-podium_session` cookie, so a browser drops the cookie of an IdP that signs with ML-DSA-87, and the browser session stays anonymous. CLI, SDK, and gateway callers send the token in a header and are not affected.

## Issuer outages

The registry refreshes the cached JWKS in the background. The first request that finds the cached set older than `jwks_cache_ttl_seconds` starts a refresh and does not wait for it. Until the set's age reaches `jwks_cache_ttl_seconds` plus `jwks_stale_grace_seconds`, that request and the ones after it verify against the cached set. From that point, every request that carries a token is anonymous and sees public visibility only, until a refresh succeeds. Each such request also starts a refresh when none is running.

The grace bounds how long a key the IdP has withdrawn keeps verifying while the registry cannot reach the IdP. A shorter grace narrows that window, and it also makes authenticated callers anonymous sooner during an IdP outage. A grace of `0` stops trusting the cached set as soon as it is older than the TTL, so with a grace of `0` every token-bearing request is anonymous from each TTL expiry until the refresh that the first such request starts completes. On a busy registry that covers every request arriving during the fetch round trip.

Two requests wait for a fetch, each for at most the 10-second fetch timeout: a request made before any key set has been fetched, and a request whose token presents a `kid` absent from a cached set inside the grace. The second waits so that a signing key the IdP has just added verifies on its first use. The registry runs one discovery or JWKS fetch at a time, and a request that needs a fetch while one is in progress uses that fetch.

After a fetch fails, the registry starts no further fetch for a backoff of 2 to 4 seconds, drawn at random for each failure. During the backoff a request starts no fetch and waits for none, so a token whose `kid` is absent from the cached set is rejected with `auth.untrusted_token` at once. The first successful fetch ends the backoff.

A `kid` the cached set already publishes starts no refresh. An IdP that replaces the key material under an unchanged `kid` therefore has its newly signed tokens rejected with `auth.untrusted_token` until the cached set reaches `jwks_cache_ttl_seconds` and the refresh that follows completes. A burst of `auth.untrusted_token` right after such a rotation has this cause. Rotating to a new `kid`, as IdPs normally do, avoids it, because a token with an unknown `kid` waits for a refresh.

## Cookbooks

Each cookbook configures `oidc-jwt` on a registry already running at a known URL, for example `https://podium.acme.com`, and the device-code flow on developer machines.

| IdP | Cookbook | Notes |
| --- | --- | --- |
| Okta | [Okta](okta) | Native group claim support; SCIM available. |
| Microsoft Entra ID | [Microsoft Entra ID](entra-id) | Formerly Azure AD. The group claim emits group IDs instead of names, so `IdpGroupMapping` resolves them to names. |
| Google Workspace | [Google Workspace](google-workspace) | Google issues opaque access tokens, which `oidc-jwt` cannot verify. The cookbook recommends a gateway under `trusted-headers`. |
| Auth0 | [Auth0](auth0) | An Action adds the group claim under a namespaced path that `groups_claim` names. |
| Keycloak | [Keycloak](keycloak) | Self-hosted; a mapper adds the group claim. The Docker Compose evaluation stack uses Dex instead. |

## What each cookbook produces

Each cookbook ends with a `registry.yaml` `identity_provider:` block of this form:

```yaml
registry:
  identity_provider:
    type: oidc-jwt
    issuer: https://<idp-issuer-url>           # must be https
    audience: https://podium.acme.com          # or api://podium, per IdP convention
```

Each cookbook includes a `podium login` run from a developer machine. Where the flow completes, the command prints the identity it decodes from the ID token: the `sub`, the `email`, and the groups the token carries. An email the ID token does not mark verified is printed with `(unverified)`, because by default the registry does not match it against `users:` entries or SCIM members. A registry that sets `PODIUM_ACCEPT_UNVERIFIED_EMAIL` matches it.

Every cookbook except Google Workspace ends with a credential the registry accepts. For Google, `podium login` caches an opaque access token that the verifier cannot parse, so that cookbook routes callers through a gateway instead.

## Human callers and managed runtimes

The cookbooks configure `oidc-jwt` on the registry and the `oauth-device-code` flow for human callers on developer machines. The consumer acquires and caches the token, and the registry verifies the presented token on every call.

> [!WARNING]
> Do not set `oauth-device-code` as the registry's own provider. Startup stops with `config.identity_provider_unverified`, because the registry ships no request-time verifier for it.

Other callers use different paths:

| Caller | Provider | Where it is configured |
| --- | --- | --- |
| Managed runtime, such as Bedrock Agents or a custom orchestrator | `injected-session-token` | At the runtime and the registry, outside these cookbooks. The runtime issues a JWT signed by a key that the registry trusts at startup, and the registry verifies that signature on every call. See [Identity flow](../../modes/clustered#identity-flow). |
| Caller already authenticated by a gateway in front of the registry | `oidc-jwt` verifies the token the gateway forwards; `trusted-headers` reads the identity the gateway injects as headers | At the gateway and the registry. The Podium client sends no credential of its own, so the developer-machine steps in these cookbooks do not apply. See [Configure oidc-jwt](#configure-oidc-jwt) and [Gateway (trusted headers)](../trusted-headers). |

## Outside the scope of the cookbooks

- **TLS termination.** The load balancer or reverse proxy in front of the registry handles it.
- **Network reachability.** Developers must reach the IdP's verification endpoint from their browser to complete the device-code flow. The registry host must reach the issuer's discovery document and the JWKS it names, because the registry fetches both during startup and refuses to start when either fetch fails. The error begins `oidc-jwt: issuer "<issuer>" is unreachable at startup, refusing to start` and ends with the underlying fetch failure.
- **Registry HTTP-boundary enforcement.** `oidc-jwt` admits an anonymous request with public visibility. When the registry must restrict who can reach it at all, place it behind an upstream identity-aware proxy that authenticates the human caller. The cookbooks configure the IdP that the proxy and the device-code flow use.

## SAML identity providers

The `oidc-jwt` provider verifies OIDC tokens only. A deployment standardized on SAML reaches the registry in one of two ways:

- An upstream OIDC bridge translates SAML assertions into OIDC tokens, which the registry consumes like any other OIDC token.
- A gateway that authenticates the caller over SAML injects `X-Podium-User-Sub`, `X-Podium-User-Email`, `X-Podium-User-Groups`, and `X-Podium-User-Org`, which the registry reads under the `trusted-headers` provider. See [Gateway (trusted headers)](../trusted-headers).

## Common pitfalls

| Symptom | Cause | Fix |
| --- | --- | --- |
| Every token is rejected. | Audience mismatch. A token whose `aud` carries none of the values configured under `audience:` is rejected. | Configure the IdP to issue tokens whose `aud` carries one of the registry's `audience:` values. |
| The registry ignores the `identity_provider:` block and starts with no provider. | The block is not nested under `registry:`. A document that starts at `identity_provider:` parses to an empty config, and the registry reports no error. | Nest the block under `registry:`, as [File layout](../../../reference/configuration#file-layout) describes. |
| Layers scoped by `groups:` stay hidden. | Some IdPs emit groups as a JSON array of names; others emit IDs. | Map the raw group values to the names used in layer visibility with `IdpGroupMapping`. |
| The device-code flow does not complete. | Some corporate networks block the device-code verification URL. | Test with a developer on the corporate network before declaring success. |
| A caller on a multi-tenant registry sees an empty catalog and no error. | A registry started with `PODIUM_MULTI_TENANT=true` selects each request's tenant from the token's verified `org_id` claim. A token without that claim leaves the request on the registry's reserved no-data tenant. | Configure the IdP to emit `org_id` when the registry runs multi-tenant. |
| Requests are rejected with `auth.tenant_unknown`. | The token's `org_id` names no provisioned tenant. | Provision the tenant, or correct the `org_id` value the IdP emits. |

The [audit log](../../operations/observability#audit-log) records the caller identity the registry resolves for each call, which confirms what a token carried.
