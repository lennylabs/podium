---
title: Changing and retiring artifacts
nav_order: 3
description: Change an artifact without breaking its dependents, deprecate one with a replacement, work within freeze windows, reingest, reorder, unregister, and restore layers, and check domain health.
---

# Changing and retiring artifacts

An artifact changes by publishing a new version through its layer's source. This page covers how versions resolve, how to find what depends on an artifact before changing it, how to deprecate an artifact, how freeze windows and break-glass work, how to manage the layers that hold artifacts, and how to check the health of a domain.

## Who can do this

| Task | Access |
|:--|:--|
| Publish a new version or deprecate an artifact | An author with write access to the layer's source repository. The next ingest of the layer publishes the change. |
| List an artifact's dependents with `podium impact` | Any caller. The result holds only edges whose artifacts the caller can see. |
| Run `podium domain analyze` | Any caller. The report covers the artifacts the caller can see. |
| Reingest, reorder, unregister, or restore a layer | A tenant admin for an admin-defined layer, and the owner or a tenant admin for a user-defined layer. A layer whose source is a filesystem path on the registry host needs the tenant `admin` role to reingest or restore. On a public-mode registry, the operator who holds `PODIUM_OPERATOR_TOKEN`. |
| Declare freeze windows | Operator, in `registry.yaml`. |
| Reingest during a freeze window with break-glass | A caller with reingest rights on the layer, naming two distinct approvers. |

[Who can change a layer](../deployment/content/access-control#who-can-change-a-layer) gives the full layer write rules.

---

## Versions and pinning

Each artifact version is semver. The author sets it in the manifest's `version` field, or for a skill in `SKILL.md` `metadata.version`, and a skill that declares no usable version receives `0.0.0-auto.<N>` from the registry. Once `(artifact_id, version)` is ingested, it is bit-for-bit immutable, and an ingest that changes its content at the same version is rejected with `ingest.immutable_violation`. Bump the version with every content change.

A reference in `delegates_to:` or `mcpServers:` names its target in one of these forms:

| Form | Resolves to |
|:--|:--|
| `<id>` | `latest`. |
| `<id>@1.2.3` | That exact version. |
| `<id>@1.2.x` or `<id>@1.x` | The highest version in the range. A range never selects a registry-assigned version. |
| `<id>@sha256:<hash>` | The version with that content hash. The hexadecimal digits match in either case. |
| `<id>@sha384:<hash>` | The version with that SHA-384 content digest, 96 hexadecimal digits in either case. A consumer of 0.8.0 or earlier refuses this form, so write it in an authored reference only after every consumer that loads the reference runs 0.9.0 or later. |
| `<id>@0.0.0-auto.<N>` | That registry-assigned version. |

The `version` argument of `load_artifact` and `podium artifact show --version` take the same forms after the `@`, and `latest` applies when the argument is absent.

`latest` is the most recently ingested non-deprecated version of the caller's serving layer at resolution time, the highest-precedence layer the caller sees that holds the ID. It orders by ingest time, so a backported fix ingested after a newer release line becomes `latest`. A pinned version resolves within the same layer, so a version that only another layer holds is not found. [Copies of one ID in several layers](../deployment/content/layers#copies-of-one-id-in-several-layers) describes the serving layer. A host that passes a `session_id` gets the same layer and version for an ID on every load within the session. The session belongs to the tenant and the caller that started it, so another caller that sends the same `session_id` resolves `latest` on its own. [Versioning](../getting-started/how-it-works#versioning) summarizes the model, and [Skill versions](../authoring/frontmatter-reference#skill-versions) covers registry-assigned versions.

In the web UI, the version badge in the artifact viewer's header opens a list of the copy's versions, newest first, which the [version list](../reference/http-api#version-list) read serves. Each row states the version, a "latest" tag on the version a plain load serves, a "deprecated" tag, a check on the version on screen, the attestation outcome, and the ingest time, and the list reads more versions as the reader scrolls to its end. Typing filters the list to the versions that contain the text and highlights the version that equals it, or the newest match where none does. The arrow keys move through the list, and Enter opens the highlighted version, or the typed text where no version matches. Enter pressed before the list for the typed text has arrived waits for it, so it opens the version that equals the text whenever one exists. A list that could not be read is read again when the badge is opened again. On an address that names a layer, the list holds that layer's versions, and the chosen version opens in the same layer with the same tab open.

## Check dependents before a change

Before changing or retiring an artifact, list the artifacts that reference it:

- `podium impact <artifact-id> --registry <url>` prints the artifacts that depend on it.
- `GET /v1/dependents?id=<artifact-id>` returns the same edges under `edges`, each with `from`, `to`, and `kind`. An edge's `kind` is `delegates_to` or `mcpServers`.
- The SDKs expose the query as `dependents_of()` in Python and `dependentsOf()` in TypeScript.

Query by the canonical ID without an `@version` suffix, because a query that carries one matches no edge. An edge appears only when the caller can see both of its artifacts and the layer that recorded the edge serves the artifact that declares it, and a query against an artifact the caller cannot see answers with an empty list. Removing an artifact from its source removes the edges it recorded. An empty result therefore does not prove that nothing depends on the artifact. Run the check as an identity whose view covers every layer that could reference it. [`dependents`](../reference/http-api#dependents) gives the response and its rules.

A dependent that pins an exact version or a content hash keeps that version after a change. A dependent that names `<id>` or a range follows the new version once it is ingested.

## Deprecate an artifact

Deprecation marks a version. Versions are immutable, so deprecate an artifact by publishing a new version that sets the flag:

1. Bump the version.
2. Set `deprecated: true`, and set `replaced_by` to the canonical ID of the artifact that supersedes it. A skill without an `ARTIFACT.md` sets them as `metadata.deprecated: "true"` and `metadata.replaced_by` in `SKILL.md`, in the encoding that [Podium fields in SKILL.md metadata](../authoring/frontmatter-reference#podium-fields-in-skillmd-metadata) defines.
3. Merge the change, and let the next ingest publish it or run `podium layer reingest`.

```yaml
# Changed fields in the ARTIFACT.md frontmatter of the new version
version: 2.1.0
deprecated: true
replaced_by: finance/ap/pay-invoice
```

A consumer sees the deprecation as follows:

- A `load_artifact` response for a deprecated version carries `deprecated: true`, `replaced_by`, and `deprecation_warning`, such as `artifact is deprecated; replaced_by finance/ap/pay-invoice`. Every load of an artifact whose manifest sets `replaced_by` returns it, whether or not the version is deprecated.
- A `latest` load whose newest version is deprecated serves the newest earlier version that is not, and carries a `deprecation_warning` that names the deprecated version and its `replaced_by`, such as `version 2.0.0 of finance/ap/pay-vendor is deprecated; replaced_by finance/ap/pay-invoice; this load serves version 1.4.0`. It returns that `replaced_by` when the served version names none.
- `podium-mcp` passes the three members to the agent in the `load_artifact` tool result, `podium artifact show` prints the warning on standard error, and both SDKs expose the members on the loaded artifact.
- Default `search_artifacts` results leave out an artifact whose resolved version is deprecated.
- The registry records `artifact.deprecated` in the audit log, emits it on the change-event stream, and delivers it to webhook receivers that subscribe to it. `podium sync --watch` re-syncs on it.
- A consumer decides what to do with the warning. [Handling artifact responses](../consuming/handling-artifact-responses) describes the recommended handling.

> [!WARNING]
> `latest` skips deprecated versions. When an artifact has earlier versions that are not deprecated, a load of `latest` and a search resolve to the newest of those earlier versions. The load carries the warning about the deprecated newest version, and the search result carries none. Only when every version of the artifact is deprecated does `latest` resolve to the newest version. After the ingest, check which version `latest` serves with `podium artifact show <id> --json`, whose `version` member names it and whose `deprecation_warning` member names the deprecated version.

A store retention sweep purges a deprecated version `PODIUM_DEPRECATED_RETENTION_DAYS` days after it was deprecated, 90 by default. [Store retention](../reference/configuration#store-retention) lists the setting.

## Remove an artifact

To remove an artifact, delete its folder from the layer's source. The next completed ingest of the layer soft-deletes every version of the artifact that the layer stored:

- No read path serves the artifact afterward. `load_artifact`, search, `load_domain`, `podium sync`, and the web UI all leave it out, and a load pinned to one of its versions answers `registry.not_found`.
- `podium layer reingest` prints `removed: <id>` on standard output for each removed artifact and exits 0. It prints the same lines when the registry refuses the rest of the ingest, for example with `ingest.lint_failed`, because the removal has already happened. The `layer.ingested` webhook event carries the number of removed artifacts.
- An ingest that cannot read the whole snapshot, such as one whose source is unreachable, removes nothing.
- The ingests of one layer that one registry process runs, such as a manual reingest and a webhook delivery, run one after the other. Each ingest claims the layer before it reads the source, and a later claim, from any replica, supersedes an earlier one. A superseded ingest stops at its next check: before it stores anything, at the store of each artifact version, in the removal step, or when it would record its reference. Unregistering the layer, registering it again under its ID, an update that changes the `ref` of a `git` layer, and a start that writes a declared layer a different `ref` or `repo` each supersede an ingest that is running, in the same way. A change of the layer's trust policy, or a reset of its attestation record, also stops a running ingest at its attestation record write or at its link write, which runs under every trust mode and even for an unchanged tree ([Ingest verification](../signing-and-attestation/registry/ingest#recover-from-a-refusal)). A superseded ingest removes nothing after the point where it stopped, and it leaves `last_ingested_ref` and `last_ingested_at` as they are; the reingest output lists any artifact it removed before then. An ingest refused before it reads the source, such as one an active freeze window blocks, claims nothing, and an ingest that fails after claiming and before it writes anything hands the claim back, so the ingest it displaced continues. An ingest that fails after a write, such as one that removed artifacts and then failed lint, keeps the claim. `podium layer reingest` prints a `superseded:` line for a superseded ingest. An ingest of a layer unregistered while it waited runs nothing and answers `registry.not_found`.
- An ingest superseded after it started storing keeps the versions it stored before then and stores no other. The next ingest of the layer removes such an artifact when the source no longer holds it. When the layer was unregistered, the unregister soft-deletes those versions with the rest of the layer.
- Purging an unregistered layer at the end of the recovery window deletes every version stored under its ID, so a layer registered later under the same ID serves none of them. Registering a layer under the ID of an unregistered layer hides the earlier registration's versions at once.
- An artifact whose folder is still in the source is not removed, even when the ingest rejects it.

Restore a removed artifact by putting its folder back and reingesting the layer within the recovery window, `PODIUM_LAYER_RECOVERY_DAYS` days, 30 by default. A version restored with the same content is served again, including a skill with no declared version, which is restored at the version the registry assigned it. A version restored with different content at the same version number is rejected with `ingest.immutable_violation` until the window ends, so bump the version instead. A removed version is restored only in the layer it was removed from. Moving the folder into another layer stores that layer's own copy of the version, and the removed version stays removed in its layer. A store retention sweep purges the removed versions after the window. A version restored while that sweep runs stays served, and the sweep writes its search vector again.

A `DOMAIN.md` follows the same rules. Deleting it from the source and reingesting the layer stops `load_domain` and `search_domains` from serving its description, body, and keywords, and putting the file back and reingesting serves it again. Unregistering the layer hides its `DOMAIN.md` files with its artifacts, a restore serves them again, and the purge at the end of the recovery window deletes them. An ingest that cannot read a `DOMAIN.md` fails before it changes anything, so an unreadable file is never removed as though it were deleted.

> [!WARNING]
> An ingest whose snapshot contains no artifact removes every artifact the layer serves. A `git` layer whose `ref` or `root` points at the wrong place produces such a snapshot. Correct the layer with `podium layer update` and reingest within the recovery window to restore the artifacts.

## Freeze windows and break-glass

A freeze window blocks ingest during a period such as a release cut or a year-end close. The operator declares each window under `registry.freeze_windows` in `registry.yaml`, with a `name`, a `start`, and an `end` as RFC 3339 timestamps. The registry reads the list at startup, so a new window takes effect after a restart, and every window applies to every layer of every tenant.

While a window is active, the registry refuses a manual `podium layer reingest`, each tick of `podium layer watch`, and each Git webhook delivery with `ingest.frozen`. The registry checks the windows when the ingest starts, so a window that opens while an ingest fetches its source does not stop that ingest. A webhook delivery cannot carry an override, so a webhook-driven layer catches up with a manual reingest after the window ends or with a break-glass reingest during it.

A break-glass override runs one manual reingest during an active window. Run `podium layer reingest <layer-id> --break-glass --justification <text> --approver <id> --approver <id>` with a non-empty justification and two distinct approver identities. The caller who runs the command does not count as an approver. The registry records a `freeze.break_glass` audit event that names the window, the caller, the approvers, and the justification. Review those events after each window.

[Configuring freeze windows](../deployment/progressive-adoption#configuring-freeze-windows) and [Overriding a freeze](../deployment/progressive-adoption#overriding-a-freeze) give the keys and the override rules.

## Manage layers

A layer is the unit the registry ingests, orders, and removes. These commands take `--registry <url>`:

| Command | Effect |
|:--|:--|
| `podium layer reingest <id>` | Pulls a fresh snapshot of the layer's source and ingests it. Standard error lists each conflicted or rejected artifact with its error code, and the command exits 1 when the cycle dropped an artifact. Standard output lists each artifact the cycle [removed](#remove-an-artifact). |
| `podium layer reorder <id> [<id> ...]` | Sets precedence, lowest to highest. A layer declared in `registry.yaml` takes its position from the file, so a reorder that names it and would write it another order is refused with `registry.invalid_argument`; change its position in the file. |
| `podium layer unregister <id>` | Soft-deletes the layer and the artifacts ingested from it. An update or a reorder sent at the same time does not register the layer again: it is answered `registry.not_found` for that layer. A layer declared in `registry.yaml` is refused with `registry.invalid_argument`; remove its entry from the file and restart the registry first. |
| `podium layer list --deleted` | Lists the unregistered layers that are still restorable. |
| `podium layer restore <id>` | Restores an unregistered layer, and the artifacts the unregister removed, within the recovery window, `PODIUM_LAYER_RECOVERY_DAYS` days, 30 by default. An artifact an ingest removed before the unregister stays removed. A layer unregistered longer than the window cannot be restored. A sweep purges the layer after the window, with the search vectors of its artifacts and `DOMAIN.md` files. When the vector backend cannot delete those vectors, the sweep defers that layer, records `layer.purge_deferred`, and retries on its next run. |

The reingest response reports lint diagnostics only as a count. Run `podium lint` against the source to read them. Each change to an admin-defined layer or to the layer order records `layer.config_changed`, and each change to a personal layer records `layer.user_registered`.

[Layer management](../reference/cli#layer-management) in the CLI reference gives every flag, [Keeping layers current](../deployment/content/layer-sources#keeping-layers-current) covers webhooks and polling, and [Changing the order](../deployment/content/layers#changing-the-order) covers precedence.

## Check domain health

`podium domain analyze [<path>] --registry <url>` reports on a domain subtree: the sparsity of each node, pass-through chains, and candidates for a split (many artifacts with a high spread of tags) or a fold (few artifacts). An empty path analyzes the root. The report covers the artifacts the caller can see, and it needs a registry server.

Act on the report in the layer's source. A split moves artifacts into subdomains, which changes their canonical IDs, so check their dependents first. A fold merges a sparse subdomain into its parent. `DOMAIN.md` descriptions, `keywords`, and `featured` lists change how `load_domain` presents a domain without moving artifacts. [Domains](../authoring/domains) covers the `DOMAIN.md` fields and the discovery settings.
