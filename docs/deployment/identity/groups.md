---
title: Groups and SCIM
nav_order: 4
description: "Where the registry gets a caller's group membership for layer visibility: OIDC group claims mapped by IdpGroupMapping, and a directory the identity provider pushes over SCIM 2.0."
---

# Groups and SCIM

A layer's `groups:` visibility filter admits a caller who belongs to one of the listed groups. This page describes where the registry gets a caller's group membership and how to configure each source. [Access control](../content/access-control) describes the visibility fields themselves.

## Group resolution paths

The registry resolves group membership from the group claim in the caller's token and from a directory that the identity provider (IdP) pushes over SCIM 2.0. A caller satisfies a `groups:` filter when either source places the caller in a listed group. Which sources apply depends on the registry's identity provider.

| Registry provider | Token group claim | SCIM directory |
| --- | --- | --- |
| `oidc-jwt` | The `groups` claim, or the claim that `groups_claim` names, rewritten by `IdpGroupMapping`. | Consulted when the receiver is mounted. |
| `injected-session-token` | The `groups` claim, rewritten by `IdpGroupMapping`. | Consulted when the receiver is mounted. |
| `trusted-headers` | The gateway's `X-Podium-User-Groups` header replaces the claim, and `IdpGroupMapping` is not applied. | Not consulted. |

A registry with no identity provider, or in public mode, admits every caller to every layer and evaluates no `groups:` filter. Each [OIDC cookbook](oidc/) names the paths its IdP covers.

## OIDC group claims with IdpGroupMapping

Under `oidc-jwt`, the registry reads group membership from the token's `groups` claim, or from the claim that `PODIUM_OAUTH_GROUPS_CLAIM` (`identity_provider.groups_claim`) names. Under `injected-session-token` it reads the `groups` claim. Under every provider, the registry drops a group value that holds a control character, because no `groups:` visibility entry can name one.

- The claim value is a JSON array of strings, or a single string when the IdP emits one group. A single string yields one group whose name is the whole value, and the registry does not split it on any separator.
- Membership reflects the token as the IdP issued it. A membership change applies once the caller presents a newly issued token, after the next login or token refresh.

The `IdpGroupMapping` adapter rewrites claim values to the group names that layer visibility uses. Set `PODIUM_IDP_GROUP_MAPPING` to a comma-separated list of `<claim-value>=<group-name>` pairs:

```text
PODIUM_IDP_GROUP_MAPPING=7c52a1d4-1111-2222-3333-444455556666=engineering,9ab3f0c2-7777-8888-9999-aaaabbbbcccc=platform
```

- A claim value with no entry passes through unchanged, so an IdP that already emits the layer group names needs no mapping. Set `PODIUM_IDP_GROUP_MAPPING_STRICT=true` to drop such a value instead, as described below.
- Whitespace around each name is trimmed, and a blank entry is dropped.
- A non-empty value that carries an entry without `=`, or with an empty name on either side, or that resolves to no entry at all, fails startup with `config.invalid_idp_group_mapping`. The registry refuses the whole setting instead of starting with a partial table, so one malformed entry discards the well-formed entries beside it.
- The mapping is environment-only and has no `registry.yaml` key.

A claim value that passes through is matched against layer `groups:` filters as written. When the IdP lets a user or an application choose a value that the group claim carries, such as a group display name, an application role, or a self-service group, that value can equal a mapped group name and admit the caller to that group's layers. Set `PODIUM_IDP_GROUP_MAPPING_STRICT=true` on such a deployment so that only a table entry yields a group name, and map from identifiers the IdP controls and a user cannot set, such as group object IDs, to the group names layer visibility uses:

```text
PODIUM_IDP_GROUP_MAPPING=7c52a1d4-1111-2222-3333-444455556666=engineering
PODIUM_IDP_GROUP_MAPPING_STRICT=true
```

- Under strict mode, a claim value with no table entry is dropped, so every group that layer visibility names needs an entry that maps an IdP-controlled identifier to it.
- Strict mode protects a group name only through the values its entries map. An entry that maps a name to itself, such as `engineering=engineering`, admits every token whose group claim carries `engineering`, including a value a user or an application set, so it keeps whatever risk that raw name carries. Configure the IdP to emit the group object ID, or another identifier a user cannot choose, and map that identifier instead of self-mapping a name.
- `PODIUM_IDP_GROUP_MAPPING_STRICT` accepts `true`, `1`, `yes`, or `on` and `false`, `0`, `no`, or `off`, in any letter case. Any other value fails startup with `config.invalid_idp_group_mapping`.
- `PODIUM_IDP_GROUP_MAPPING_STRICT=true` with no `PODIUM_IDP_GROUP_MAPPING` table fails startup with `config.invalid_idp_group_mapping`.
- `podium config show --server` prints a refusal of either setting as a warning.
- Strict mode changes only the group claim of a token. Memberships the SCIM directory holds are unaffected.
- The setting is environment-only and has no `registry.yaml` key.

## SCIM 2.0 push

The IdP pushes user and group records to the registry's SCIM 2.0 receiver, and the registry keeps a directory of users and their groups for each tenant. A membership change applies as soon as the IdP pushes it, without waiting for the user's next login.

### Enable the receiver

1. Set `PODIUM_SCIM_TOKENS` on the registry to a comma-separated list of the bearer tokens the receiver accepts. Each entry is trimmed, and blank entries are dropped. On a single-tenant registry each entry is a token, and every token acts on the `default` org's directory. On a multi-tenant registry each entry takes the form `<org>=<token>`, as [Tokens on a multi-tenant registry](#tokens-on-a-multi-tenant-registry) describes. The registry mounts the receiver at `/scim/v2/` only when at least one token is listed. With none, every SCIM request returns 404.
2. Restart the registry.
3. In the IdP's provisioning settings, set the SCIM base URL to the registry's receiver, for example `https://podium.acme.com/scim/v2`, and authenticate with one of the listed tokens as an HTTP bearer token.

`PODIUM_SCIM_TOKENS` has no `registry.yaml` key. The registry keeps the directory in its metadata store, so no further setting persists it, and a backup of the metadata store includes it.

### Tokens on a multi-tenant registry

Each tenant has its own directory, and each token acts on the directory of one tenant. On a registry started with `PODIUM_MULTI_TENANT=true`, give each tenant's identity provider its own token and bind it to the tenant's org ID or org name:

```text
PODIUM_SCIM_TOKENS=acme=3d1f0c9e-acme-scim-token,globex=9b2e7a41-globex-scim-token
```

- The registry splits each entry at its first `=`, so a token may contain `=`. The organization is an org ID or an org-name alias.
- An entry without an organization, an entry whose token is shorter than 16 characters, and one token listed for two organizations fail startup with `config.invalid_scim_tokens`. The message names the entry by its position and does not repeat the token. The length floor also refuses a bare token from a single-tenant configuration, such as a base64 value ending in `==`, which the split at the first `=` would otherwise read as an organization and the token `=`.
- The registry resolves a token's organization when a request presents the token, so a tenant provisioned after the start is served without a restart. A request whose token's organization names no active tenant returns HTTP 401, and the registry logs the organization. At startup, the registry logs a warning for each organization that names no active tenant yet.
- A push for one tenant is a transaction on that tenant's rows of the metadata store, and SCIM reads and group checks read committed rows without waiting for it, so a large push for one tenant does not delay another tenant's group checks. On a single-node registry, SQLite writes one transaction at a time, so pushes of all tenants are written one at a time.
- A request lists, reads, and changes only its tenant's users and groups. An `id` of another tenant's resource returns HTTP 404. A `userName` or `displayName` is unique within one tenant, so two tenants can each hold a `finance` group.
- A layer's `groups:` filter expands against the directory of the tenant the caller's request is routed to, so a group in one tenant's directory grants no layer of another tenant.

### Matching users and groups

- A layer's `groups:` entry names a SCIM group by its `displayName`. The `IdpGroupMapping` table does not apply to SCIM group names.
- The registry grants visibility when that group holds an active member whose SCIM `userName` equals the caller's subject or [verified email](../content/access-control#verified-email). A token's `email` claim is the verified email only when its `email_verified` claim is `true`, or whatever `email_verified` holds when the registry sets `PODIUM_ACCEPT_UNVERIFIED_EMAIL`. A user whose `active` is `false` grants nothing through any group and keeps its memberships, so reactivating the user restores them. A `POST` that omits `active` stores it as `true`, and a `PUT` that omits `active` keeps the stored value, so it never reactivates a deactivated user.
- Provision each user under a `userName` that the caller's token also carries. A `userName` that matches neither the subject nor the verified email resolves to no group visibility and reports no error. The SCIM user's `emails` value is stored but never compared.
- The receiver refuses a user with an empty `userName`, and a group with an empty `displayName`, with HTTP 400 and the SCIM error type `invalidValue`. The refusal applies on creation (`POST`) and on replacement (`PUT`), and a refused request changes no stored resource.
- The receiver assigns each user's and group's `id` as a random UUID with a `u-` or `g-` prefix, and it ignores an `id` in a `POST` body. A group's `members` names users by this `id`.
- A `userName` is unique among users and a `displayName` is unique among groups. A `POST`, or a `PUT` of another resource, that would repeat one returns HTTP 409 with the SCIM error type `uniqueness` and changes no stored resource.
- The `userName` comparison ignores letter case, so `Alice@acme.com` and `alice@acme.com` name one user, and a list filter on `userName` matches in any case. A `displayName` comparison is exact. The match against the caller's subject or verified email uses the stored `userName` as written.

### Endpoints

The receiver accepts the following requests. A request without one of the listed bearer tokens returns HTTP 401.

| Path | Methods |
| --- | --- |
| `/scim/v2/Users` | `GET` (list, with an optional filter) and `POST` |
| `/scim/v2/Users/{id}` | `GET`, `PUT`, `PATCH`, and `DELETE` |
| `/scim/v2/Groups` | `GET` (list, with an optional filter) and `POST` |
| `/scim/v2/Groups/{id}` | `GET`, `PUT`, `PATCH`, and `DELETE` |

- A list filter takes the form `<attribute> <operator> "<value>"` with the `eq`, `sw`, `co`, or `pr` operator.
- Any other method on these paths returns HTTP 405.
- `/scim/v2/ServiceProviderConfig` returns HTTP 501, and any other path returns HTTP 404.

### PATCH requests

The receiver applies the SCIM `PatchOp` requests that Okta and Entra ID send for membership changes and deactivations. Each operation carries an `op` of `add`, `remove`, or `replace`, in any letter case.

| Resource | Path | Effect |
| --- | --- | --- |
| Group | `members` | `add` adds the listed members, `replace` sets the member list, `remove` with a value removes the listed members, and `remove` without a value removes every member. |
| Group | `members[value eq "<id>"]` | `remove` removes that member. |
| Group | `displayName` | `add` and `replace` rename the group. |
| User | `active` | `add` and `replace` set it from `true`, `false`, `"True"`, or `"False"`. `remove` sets it to `false`. |
| User | `userName`, `externalId`, and `emails` | `add` and `replace` set the attribute. `remove` clears `externalId` and `emails`. An `emails` path with a filter or a `.value` suffix, such as `emails[type eq "work"].value`, sets the stored email. |
| Either | none | The operation applies the attributes in the table above that its value object carries, such as `{"op":"replace","value":{"active":false}}`. |

- A path whose attribute the directory does not hold changes nothing and does not fail the request, with or without a filter. Examples are `name.givenName`, `title`, `phoneNumbers[type eq "work"].value`, and `addresses[type eq "work"].formatted`, which Entra ID's default attribute mappings send in the same request as a deactivation. A key of a value object that names such an attribute is ignored the same way.
- A path may carry the core schema prefix, as in `urn:ietf:params:scim:schemas:core:2.0:User:userName`. A path qualified by an extension schema, such as the enterprise user's `department`, names an attribute the directory does not hold.
- Removing a member that the group does not hold changes nothing.
- A request that does not parse, carries no operation, or names an unknown `op` returns HTTP 400 with the SCIM error type `invalidSyntax`. So does a value object two of whose keys name one attribute the directory holds, such as `active` and `ACTIVE`, or `emails` and `emails[type eq "work"].value`. Keys that name attributes the directory does not hold are ignored together, so `name.givenName` with `name.familyName` does not fail the request.
- A `remove` without a path returns `noTarget`.
- A malformed path, such as one whose brackets do not pair, returns `invalidPath`. So does a filter or a sub-attribute on `members` other than the member filter with `remove`, an `add` or `replace` on the member filter, and a filter or a sub-attribute on `active`, `userName`, `externalId`, or `displayName`.
- A `remove` of `userName` or `displayName`, and a value of the wrong type, return `invalidValue`. A result with an empty or duplicate name is refused as a `PUT` is.
- The operations of one request apply together. A refused request changes nothing, and a successful one returns HTTP 200 with the resource.

### Request limits and storage failures

- The receiver reads at most `PODIUM_SCIM_MAX_BODY_BYTES` of a request body, 1 MiB by default. A `POST`, `PUT`, or `PATCH` with a larger body returns HTTP 413 and changes nothing. A value that is not a positive integer refuses startup with `config.invalid`, and `podium config show --server` reports it.
- A write that the metadata store does not commit changes nothing and returns HTTP 500 with no SCIM error type, so the identity provider retries the request. The registry log names the cause.
- A read of a user, a group, or a list of either that the metadata store fails returns HTTP 500 with no SCIM error type and the detail `scim: the directory could not be read`. The registry log names the cause.
- Concurrent `PUT` and `PATCH` requests on one user or group wait for each other. A replica queues the requests it receives for one resource, and the write reads the resource under a lock in the metadata store (a row lock on Postgres, the database write lock on SQLite), so requests on different replicas queue as well. A write still applies only to the version it read: when another writer changed the resource first, the receiver reads it again and reapplies the request, up to 8 attempts in all, and then returns HTTP 503 with a `Retry-After` header and no SCIM error type, and changes nothing.

The [HTTP API reference](../../reference/http-api#scim-provisioning) lists the route with the other registry endpoints.

### Where the directory is held

The registry keeps every tenant's directory in its metadata store, the SQLite database of a single-node registry or the Postgres database of a clustered one, in rows that carry the tenant. This has these consequences:

- Every replica that shares the metadata store serves the same directory. A push that the load balancer routes to one replica reaches the group checks of every replica.
- The metadata store enforces the `userName` and `displayName` uniqueness rules within each tenant, so two replicas cannot both accept one name.
- A backup of the metadata store includes the directory, and `podium admin migrate-to-standard` copies it to the target store. The migration fails, and copies no SCIM record of the tenant, when the target already holds a user or group with the same `id`, `userName`, or `displayName`, which includes a second run against a target an earlier run filled.
- The store keeps each `userName` in a case-folded form for the uniqueness check, computed under the Unicode version of the running binary. The receiver refuses, with HTTP 400 `invalidValue`, a `userName` that a request creates or changes and that holds a code point that Unicode version does not assign, because a later version can give that code point a case folding that makes two stored names fold alike. A write that keeps a stored `userName`, such as a deactivation, is not refused for such a code point.
- A start whose Unicode version differs from the one the store recorded recomputes the folded forms of each tenant. When two users of one tenant then fold to one form, the start holds that tenant and keeps serving: it leaves the tenant's stored forms as they were and logs `config.scim_name_fold_collision` with the tenant and the `id` and `userName` of each user. While the tenant is held, the receiver refuses the writes that could add a folded form, the creation of a user and a change to a `userName`, with HTTP 503 whose `detail` begins with `config.scim_name_fold_collision`. Every other write applies, so the identity provider can still revoke access: it can deactivate a user, delete a user, remove a member, change or delete a group, and change a user's other attributes. Reads and group checks keep working. Other tenants are recomputed and served as usual, and the start log names the tenants it recomputed and the tenants it held.
- To release a hold, delete one of the named users with `podium admin scim users --org <org> --delete <id>`. In one transaction, the command deletes the user, recomputes the tenant's folded forms, and releases the hold when no collision remains, and the running registry then accepts every SCIM write to the tenant without a restart. A failed run changes nothing, and a run repeated after the user is gone still recomputes the forms and releases the hold. The identity provider recreates the deleted user under a name of its choosing on its next push. `podium admin scim import` into a held tenant is refused and writes nothing.

### Directory files of earlier releases

A release before 0.8.0 kept the directory in the JSON file that `PODIUM_SCIM_STORE_PATH` named. The registry now reads that variable only to import such a file.

- A set-aside file is renamed to `<path>.imported.<time>` or `<path>.unimported.<time>`, where `<time>` is the UTC start time, such as `20261130T120000Z`. When that name is taken, the registry appends `-2`, `-3`, and so on, so a start never replaces a file an earlier start set aside.
- On a single-tenant registry, a start imports the file into the `default` org only when that org's directory holds no user and no group. The import records the SHA-256 digest of the file's content and sets the file aside as imported. After the first import, the identity provider is the source of truth, and a start merges nothing into a directory that holds records.
- A start whose file has the same content as a file an earlier start imported, such as a second replica holding an identical copy, imports nothing, sets the file aside as imported, and logs that a file with the same content was imported earlier.
- A start that finds the directory already populated, for example by another replica's different file or by the identity provider, imports nothing, sets its file aside as unimported, and logs a warning that names the file and the `podium admin scim import --merge` command. Replicas that start together end with one import between them, and no start is refused.
- On a multi-tenant registry, a 0.7.0 file holds the records of every tenant and carries no tenant field, so importing it into one tenant gives that tenant every record of the file, other tenants' users and groups included. The start checks that the file parses, sets it aside as unimported, imports nothing, and logs a warning that recommends a full provisioning cycle from each tenant's identity provider. Run that cycle for each tenant to repopulate its directory. `podium admin scim import` imports the file into one tenant only with `--all-records-into-this-tenant`.
- An import keeps each record's `id`, names, `externalId`, email, `active` state, and members. Users of one file whose `userName` values differ only in letter case are one user: the import keeps the active one, then the most recently modified one, then the one with the smaller `id`, and points every membership at the kept user. A record with an empty name or a control character in its name is not imported, and neither is a member that names no imported user. The log or the command output names each one.
- Each import is one transaction of the metadata store, recorded together with its digest, and imports into one tenant run one at a time. An import applies whole or not at all: when another writer changed the directory in a way that conflicts with the import, the import writes nothing.
- `podium admin scim import --merge` maps file records onto the records the directory already holds: a file user whose `userName` matches a stored user's, ignoring letter case as the running release folds it, is that stored user, which keeps its stored attributes, and a file group whose `displayName` names a stored group adds its members to that group. The merge only adds. It removes no member from a group and deactivates no user, so a membership or a deactivation that the identity provider applied after the file was written stays as the provider left it. A file record whose `id` a stored record carries under another name is a conflict, and a conflict refuses the whole import.
- A path that holds something other than a regular file, a file the registry cannot read or parse, and a file the registry cannot rename refuse the start with `config.scim_store_unavailable` on every registry, and the file stays in place. [Troubleshooting](../operations/troubleshooting) describes the recovery.

### SCIM under trusted-headers

Under `trusted-headers`, the registry still mounts the receiver when `PODIUM_SCIM_TOKENS` is set, and it keeps accepting and serving pushes, but no visibility decision consults the directory. A `groups:` filter matches the `X-Podium-User-Groups` value alone, and a directory entry naming the caller's `X-Podium-User-Sub` or `X-Podium-User-Email` value grants nothing. The registry logs the withheld expansion at startup:

```text
SCIM group expansion in layer visibility: false (identity provider "trusted-headers")
```

To let directory membership grant visibility, provision the membership at the gateway, or run `oidc-jwt`, where the registry resolves groups from a credential it verifies.
