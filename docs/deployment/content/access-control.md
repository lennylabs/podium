---
title: Access control
nav_order: 3
description: "Declare who can read each layer and who can change it, configure the deployment defaults, and debug a caller's effective view."
---

# Access control

This page covers how a server-backed registry decides which layers a caller can read and which layer operations a caller can perform. It is for operators who register layers and configure identity. [Concepts → Visibility](../../getting-started/concepts#visibility) defines the underlying model.

---

## Visibility model

Access control in Podium is declared per layer. Each layer states who can see it. The registry evaluates that declaration against the caller's identity on every call, and it composes the caller's effective view from the layers that matched.

### Visibility fields

A layer's `visibility:` block takes one or more of these fields.

| Field | Who matches |
|:--|:--|
| `public: true` | Anyone, including unauthenticated callers. |
| `organization: true` | Any authenticated caller in the layer's tenant. On a single-tenant registry, any caller the identity provider authenticates, as [Organization visibility](#organization-visibility) describes. |
| `groups: [<oidc-group>, ...]` | Members of the listed OIDC groups. |
| `users: [<user-id>, ...]` | The listed identifiers, matched by OIDC subject or [verified email](#verified-email). A user-defined layer matches its owner's subject only. |

Multiple fields combine as a union. A layer with `groups: [acme-finance]` and `users: [security-lead@acme.com]` is visible to every member of `acme-finance` and to that one additional identity.

A `users` entry of an admin-defined layer matches a caller whose subject or whose verified email equals it. The identity provider issues subjects and emails from separate namespaces, so an entry admits two accounts when one account's subject equals the other's email. Declare `users` entries only on an identity provider whose subjects cannot take the value of another account's email, such as one that issues opaque subject identifiers.

Each `groups` and `users` entry is a non-empty string with no control character, such as a line feed or a tab. The registry matches an entry exactly as written, including any surrounding white space. A layer registration or update that carries any other entry is refused with `registry.invalid_argument`, and so is a registration whose owner or implicit `users` entry, taken from the caller's identity, contains a control character. A `registry.yaml` declaration or a `.layer-config` file that carries any other entry stops the registry at startup with `config.invalid`.

### Organization visibility

A multi-tenant registry routes each caller to the tenant its organization value names, so `organization: true` admits the authenticated callers of the layer's tenant. A single-tenant registry does not use the organization value to route, so `organization: true` admits every caller the identity provider authenticates, whatever `org_id` claim or `X-Podium-User-Org` header the caller carries. An identity provider that authenticates the users of several organizations, such as an IdP application open to other tenants, admits all of them.

Set `PODIUM_EXPECTED_ORGANIZATION` (`identity_provider.expected_organization`) on a single-tenant registry to admit one organization only. The registry compares the caller's organization value with the setting as an exact string: the `org_id` claim under `oidc-jwt` and `injected-session-token`, and the `X-Podium-User-Org` header under `trusted-headers`. A caller whose value is absent or differs is anonymous. It sees the `public: true` layers only, matches no `groups:` or `users:` entry, and holds neither a tenant admin role nor the instance-operator role. The rule has no exception for those roles, so the tokens or gateway identities of operators, administrators, and service accounts carry the expected organization value as well. A multi-tenant registry with the setting refuses to start with `config.invalid`.

### Verified email

A `users:` entry that holds an email address matches the caller's verified email. Under `oidc-jwt` and `injected-session-token`, the verified email is the token's `email` claim when the token's `email_verified` claim is `true` (the JSON boolean or the string `"true"`). A token whose `email_verified` claim is absent, false, or any other value carries no verified email, so its `email` claim matches no `users:` entry and no SCIM group member. Under `trusted-headers`, the verified email is the `X-Podium-User-Email` header, because the gateway is the authority for the caller's identity.

An identity provider that emits no `email_verified` claim, such as Microsoft Entra ID for access tokens, produces no verified email. List such callers by subject, or set `PODIUM_ACCEPT_UNVERIFIED_EMAIL=true` (`identity_provider.accept_unverified_email: true`) when the identity provider issues only addresses it has verified. With that setting, a caller whose identity provider lets them set an arbitrary address can claim another user's `users:` entry and SCIM group membership.

### Enforcement

The registry enforces visibility on every call. A call that visibility rejects returns the `visibility.denied` outcome, which mirrors a not-found result, so the rejection does not reveal that a hidden artifact exists. The [audit log](../operations/observability#audit-log) records each denial as a `visibility.denied` event. It records a load of an ID that does not exist the same way, and the `podium_visibility_denied_total` metric counts every load answered as not found, so neither separates denials from missing IDs. A tenant admin tells them apart by loading the ID with `as_admin=1`.

> [!IMPORTANT]
> A registry with no identity provider, a registry with `PODIUM_IDENTITY_PROVIDER=external`, a catalog read from a filesystem source, and a registry in public mode do not enforce visibility, so every caller sees every layer whatever its declaration. [When visibility is not enforced](#when-visibility-is-not-enforced) lists each case.

### OAuth scope narrowing

A token can carry scopes in the `podium:` namespace that narrow the caller's view below its layer visibility. The registry reads them from the token's `scope` and `scp` claims, and splits a string claim, and each element of an array claim, on white space. A grant has the form `podium:<action>:<resource>[@<version>]`, where the action is `read`, `load`, or `write`. The resource is an artifact ID or domain path, a path followed by `/*` that covers the path and everything beneath it, or `*` for the whole catalog, as in `podium:read:finance/*` or `podium:load:finance/ap/pay-invoice@1.x`. A version pin after `@` limits a `load` grant to the versions it matches. Scopes have no layer qualifier, so a scope cannot confine a grant to one layer: a grant covers its resource in every layer the caller can see.

The caller discovers an artifact, in search results and domain listings, when its layer visibility admits the artifact and a `read` or `load` grant names it. The caller loads an artifact when its layer visibility admits the artifact and a `load` grant names it, with a pin that matches the version when the grant carries one. A `read` grant alone does not let the caller load the artifact.

Any scope that begins with `podium:`, in any letter case, turns narrowing on. A scope in that namespace that does not have the grant form grants nothing. Such scopes include `podium:read` with no resource, `podium:Load:finance/*` with a capitalized action, `podium:read:/*` with an empty path before `/*`, `podium:load:finance/*@` with an empty version pin, `podium:read:finance/*@layer:team-finance` with a version part that begins with `layer:` in any letter case, and `podium:load:finance/*@1.x@2` with a second `@`. A token whose only `podium:` scopes are malformed therefore reaches no artifact. Scopes outside the namespace, such as `openid` and `groups`, leave the view unchanged.

### Where group membership comes from

Layer visibility references group names. Group membership reaches the registry through the OIDC `groups` claim of the caller's token, or through a SCIM 2.0 push from the IdP. An IdP that emits group identifiers instead of names needs `PODIUM_IDP_GROUP_MAPPING` to translate them. Under `trusted-headers`, the registry does not expand `groups:` filters against a SCIM directory, as [Gateway (trusted headers)](../identity/trusted-headers) describes. [Groups and SCIM](../identity/groups) covers both paths and their settings.

SCIM is recommended once group-based visibility gates artifacts that matter, because a claim reflects membership at login time and a push applies a change at once.

### Deployment defaults

`PODIUM_DEFAULT_LAYER_VISIBILITY` sets the visibility an admin-defined layer takes when it registers without a `visibility:` block. It accepts `public`, `organization`, or `private`, and any other value stops the registry at startup with `config.invalid`. Without an explicit setting, the value follows whether identity is configured:

| Registry state | Default for an admin-defined layer with no declaration |
|:--|:--|
| No identity provider | `public` |
| An identity provider is configured, including `external` | `private`, meaning no visibility filters, so only an explicit grant reaches it |

The default changes when identity is turned on so that admin-defined layers do not stay open by accident.

A user-defined layer is a separate case. Its visibility is implicitly `users: [<registrant>]`, where the entry is the registrant's verified subject, and it cannot be widened. The registry matches that entry against a caller's subject only, so a caller whose email equals the registrant's subject does not see the layer. A registry with no identity provider verifies no caller and stores the `owner` the registration request names instead; once an identity provider is configured, such an owner admits the user only when it equals the subject the provider issues. The deployment default does not apply to it.

---

## Declaring visibility

Declare visibility in `registry.yaml` for layers that the configuration file defines, or with the CLI for layers registered at runtime.

### In registry.yaml

Each layer in `registry.yaml` carries its own `visibility:` block. Every server-side key nests under the top-level `registry:` mapping. A document that starts at `layers:` parses to an empty config, and the registry ignores it without reporting an error.

```yaml
registry:
  layers:
    - id: org-defaults
      source:
        git: { repo: git@github.com:acme/podium-org-defaults.git, ref: main }
      visibility:
        organization: true

    - id: team-finance
      source:
        git: { repo: git@github.com:acme/podium-finance.git, ref: main }
      visibility:
        groups: [acme-finance, acme-finance-leads]

    - id: public-marketing
      source:
        git: { repo: git@github.com:acme/podium-public.git, ref: main }
      visibility:
        public: true
```

[Connecting layer sources](layer-sources#git-repositories) covers the `source:` block for Git repositories.

### With the CLI

At runtime, the same declarations are flags on `podium layer register` and `podium layer update`:

```bash
podium layer register --id team-finance \
  --repo git@github.com:acme/podium-finance.git --ref main \
  --group acme-finance --group acme-finance-leads

podium layer update --id team-finance --user security-lead@acme.com
```

`--group` and `--user` are repeatable. `podium layer update` patches only the fields supplied, and every other field keeps its prior value. The [CLI reference](../../reference/cli#layer-management) lists the full flag set.

### On a local deployment

On the [local](../modes/local) deployment mode, a layer directory declares its visibility in an optional `.layer-config` file. `podium sync` ignores the file. The declaration takes effect once a server serves the same directory. Under a trust mode of `warn` or `require`, a file that admits more callers takes effect only once its signed state is ingested; [Visibility of a `--layer-path` layer](../../signing-and-attestation/registry/ingest#visibility-of-a---layer-path-layer) describes the rules.

---

## Debugging an effective view

`podium admin show-effective` reports the per-layer decision for any identity. It answers the question of why a given caller cannot see a given artifact.

```bash
podium admin show-effective \
  --group acme-engineering \
  --registry https://podium.acme.com \
  alice@acme.com
```

`--group` is repeatable and supplies the group claims to evaluate against.

When a caller reports a missing artifact, work through these checks in order:

1. Confirm the artifact's layer is registered and current with `podium layer list`.
2. Confirm the layer's visibility matches the caller's identity with `podium admin show-effective`.
3. Confirm the caller's token carries the expected `groups` claim. A claim that arrives as an opaque identifier needs `PODIUM_IDP_GROUP_MAPPING`.
4. Check the [audit log](../operations/observability#audit-log) for `visibility.denied` entries against that identity. Each entry is a load answered as not found, which covers an ID that does not exist as well as one the identity cannot see.

An artifact can also be present in the view yet absent from search results. `search_visibility: direct-only` in the artifact's frontmatter keeps it out of `search_artifacts`, while `load_artifact` still returns it to an entitled caller. That setting is an authoring choice rather than an access-control decision, and the [frontmatter reference](../../authoring/frontmatter-reference) documents it.

---

## Who can change a layer

Visibility decides who reads a layer. Layer write authorization decides who changes one. The layer write operations are `register`, `unregister`, `update`, `restore`, `reorder`, and `reingest`. The registry authorizes each one against the stored layer:

| Stored layer | Callers authorized to write it |
|:--|:--|
| Admin-defined | A caller holding the tenant `admin` role. |
| User-defined | The layer's stored owner, or a tenant admin. |

A caller authorized on neither rule is refused with `auth.forbidden`.

These rules govern a write against a layer that already exists, including a `register` request whose `id` names a stored layer. A registration whose `id` names no stored layer is authorized to a caller the admin rule admits, or to a caller who resolves a verified subject. In the second case, the registry stores the layer as a user-defined layer owned by that subject.

### Local-source rule

A second rule covers layers whose source is a filesystem path on the registry host. Only a tenant admin can perform these operations, whether the layer is admin-defined or user-defined:

- Register a layer whose source names a host path.
- Patch that path.
- Restore such a layer.
- Reingest such a layer.
- Change the trust policy of such a layer, because the change requests a reingest. An update that restates the stored policy is not refused for it.

Any other caller is refused with `auth.forbidden` carrying `details.constraint: "local_source"`, and the refusal names no path. A `git` source whose repository string resolves to the Git file transport names a host path and falls under the same rule. A `git` source that names a network endpoint does not. The rule exists because the registry process reads the path with its own rights rather than with the registrant's, so the path is an admin decision even when the layer belongs to the registrant.

### Operations without the admin role

| Operation | Without the `admin` role |
|:--|:--|
| Register a `git` layer on a network repository | Permitted for a caller who resolves a verified subject, when the registration asserts none of `owner`, `public`, `organization`, `groups`, and `users`. The registry resolves it to a user-defined layer owned by that subject. A caller who resolves no subject is refused with `auth.forbidden`. |
| Register a layer asserting an owner, `public`, `organization`, `groups`, or `users` | Refused with `auth.forbidden`, `details.constraint: "admin_only_fields"`. |
| Register a layer naming a host path, by `--local` or by a repository string on the Git file transport | Refused with `auth.forbidden`, `details.constraint: "local_source"`. |
| List layers | Permitted, narrowed to the layers that caller's identity admits. |
| Update, unregister, restore, reorder, or reingest a layer the caller owns | Permitted, except as the next row states. |
| Patch a layer's filesystem path, restore or reingest a layer that names one, or change the trust policy of such a layer | Refused with `auth.forbidden`, `details.constraint: "local_source"`, including on the caller's own layer. |
| Any write on an admin-defined layer, or on another caller's user-defined layer | Refused with `auth.forbidden`. |

[Edge cases](#edge-cases) describes which refusal a registration receives when it breaks more than one rule.

---

## Adjacent controls

Layer visibility decides who can read. The related concerns below are decided elsewhere.

| Concern | Where it lives |
|:--|:--|
| Who can publish to a layer | The layer's source. Branch protection and required reviewers on the Git ref, or filesystem permissions on a `local` path. Podium does not duplicate them. |
| Who can administer the registry | The tenant `admin` role, managed with `podium admin grant` and `podium admin revoke`. Instance-operator rights for tenant management are separate and seeded through `PODIUM_OPERATOR_ADMINS`. |
| How sensitive an artifact is | The `sensitivity:` frontmatter field. `search_artifacts` and `load_artifact` responses expose it, and [public mode](#when-visibility-is-not-enforced) refuses ingest of `medium` and `high`. It grants or withholds no visibility, and signature verification does not read it. Reviewer requirements based on it belong in the Git host's branch protection. |
| Whether a load requires a valid signature | `PODIUM_VERIFY_SIGNATURES` on each `podium-mcp` consumer, `always` by default, where every artifact the bridge loads requires a valid signature. A signing registry also verifies each stored signature before it serves the row. [Progressive adoption](../progressive-adoption) covers rolling it out. |

---

## When visibility is not enforced

The registry skips visibility enforcement in these cases:

| Case | Behavior |
|:--|:--|
| No identity provider | A registry that boots without `PODIUM_IDENTITY_PROVIDER` verifies no caller. It treats every caller as anonymous, and the evaluator admits every layer for every caller. Configure an identity provider to make visibility meaningful. See [Identity](../identity/). |
| `PODIUM_IDENTITY_PROVIDER=external` | The registry verifies no caller and leaves authentication to a proxy or gateway in front of it, so every caller is anonymous and the evaluator admits every layer for every caller. See [External authentication](../identity/#external-authentication). |
| Filesystem-source catalog | `podium sync` reading a directory has no registry process to enforce anything, so the evaluator returns `true` for every layer. The declarations stay in layer config, so the same catalog is portable to a server-backed deployment mode. |
| Public mode | [Public mode](../modes/single-node#public-mode) bypasses both authentication and the visibility model. It refuses ingest of `sensitivity: medium` and `sensitivity: high` artifacts. It records `caller.identity = "system:public"` in the [audit log](../operations/observability#audit-log), so the audit trail shows that anonymous access was intended. |

### Restricted layers on a registry that verifies no caller

A registry without a request-time identity verifier, and a registry in public mode, store every `visibility:` declaration and apply none of them. A layer that declares `organization`, `groups`, or `users`, a user-defined layer with its implicit `users: [<owner>]`, and a layer with no visibility filters are each visible to every caller that can reach the registry. Such a layer is hidden from other callers only once an identity provider is configured and the registry restarts with it. The stored declarations then take effect without being registered again.

The registry reports this in two places:

- A `podium layer register`, `podium layer update`, or `podium layer restore` that stores a layer with no `public` grant succeeds, and its response carries a `warnings` array. The warning names the layer and its declared visibility, with each `groups` and `users` entry in double quotes. The CLI writes each warning to standard error with a `warning: ` prefix and keeps the response body on standard output, and the web UI shows it beside the outcome of the registration, the update, or the restore. A layer with no visibility filters, which `PODIUM_DEFAULT_LAYER_VISIBILITY=private` stores, is reported as private.
- At startup, after it seeds the layers declared in `registry.yaml` and the `--layer-path` layers, the registry logs one warning line. The line counts the layers with no `public` grant in the tenant the registry serves and lists up to 20 of their IDs, followed by `and N more` when there are more. A registry in public mode logs the line in addition to its public-mode banner.

The wording depends on why the registry applies no visibility:

- On a registry with no identity provider, every caller also passes the admin rule, so the response warning states that every caller can update or unregister the layer. The declaration takes effect once an identity provider is configured.
- A registry with `PODIUM_IDENTITY_PROVIDER=external` refuses every layer write with `auth.forbidden`, so it reports such layers through the startup line alone. Its declarations take effect once a verifying identity provider replaces `external`.
- On a registry in public mode, the warnings state that the registry runs in public mode. Public mode refuses an identity provider, so the declaration takes effect once public mode is turned off and an identity provider is configured.

```text
warning: layer "alice-personal" declares visibility users: ["alice@acme.com"], but this registry verifies no caller and applies no layer visibility, so every caller sees the layer and can update or unregister it; the declaration takes effect once an identity provider is configured
warning: 1 stored layer(s) declare visibility other than public, but this registry verifies no caller and applies no layer visibility, so every caller sees them; their declarations take effect once an identity provider is configured: alice-personal
```

---

## Edge cases

### Layer writes without an identity provider

A registry with no identity provider, and a registry in public mode, authenticate no caller. No caller can hold the `admin` role on such a registry.

- A registry with no identity provider admits every caller on the admin rule. The layer write rule, the local-source rule, and the admin-only-fields rule therefore admit every request. The registry refuses to start on a non-loopback address unless `--allow-public-bind` is set, as [Identity](../identity/#running-without-a-provider) describes.
- A registry in public mode admits a layer write, and an erasure request, only when it carries the value of `PODIUM_OPERATOR_TOKEN` in the `X-Podium-Operator-Token` header. It refuses every other such request with `auth.forbidden`, and every such request while the variable is unset. A request that carries the token is admitted as a tenant admin is. [Public mode](../modes/single-node#public-mode) describes the setting.

### Refusal precedence for registrations

The registry evaluates the admin-only-fields rule after the other layer authorization rules. A registration that breaks more than one rule receives the refusal of the rule evaluated first:

- A registration whose `id` names another caller's user-defined layer is refused with `auth.forbidden` carrying no `details.constraint`.
- A registration that also falls under the local-source rule is refused with `details.constraint: "local_source"`.
- On a registry in public mode, a registration without the operator token is refused with `auth.forbidden` carrying no `details.constraint` before the registry reads the request body or any stored layer.

### Web UI layer controls

The web UI reads the caller's own capabilities from the session posture read, `GET /v1/ui/session`. The response reports `layer_capabilities.manage_any_layer` and `email` for the requesting caller alone. The [HTTP API reference](../../reference/http-api#session-posture) documents the body.

- `manage_any_layer` covers a write on a layer the caller does not own, every operation the local-source rule governs, and the [trust floor read](../../reference/http-api#read-the-trust-floor), which admits exactly the callers for whom the member is true.
- The web UI renders a layer write control only where `manage_any_layer`, together with the target layer's class, stored owner, source type, and stored filesystem path, settles that the layer rules admit this caller on that operation.
- On a multi-tenant registry, the value reports the admin role in the tenant that the caller's organization selects. It is false for a caller whose organization selects no tenant.
- Such a caller's layer requests are refused with `401 auth.tenant_unknown` when the registry rejects that caller with that code on its other endpoints. Any other such caller lists no layers.
- The web UI still offers an authenticated caller of either kind the registration control, because the session posture reports its subject. The registry refuses that registration.
- On a registry in public mode, the value is true only for a request that carries `PODIUM_OPERATOR_TOKEN`. A browser sends no such header, so the web UI renders no layer control there.

The value predicts a server decision and grants nothing. The layer endpoint's own refusal remains the authority.
