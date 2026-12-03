---
title: Layered composition
nav_order: 2
description: How a registry composes one catalog from several independent layers, in an explicit precedence order, and how to read the composed result.
---

# Layered composition

A catalog usually draws on several sources. An organization keeps shared defaults in one repository, a team keeps its own artifacts in another, and an individual keeps work in progress on their own machine. Layered composition merges those sources into one view per caller, in an order the deployment states explicitly.

This page explains how layers combine: precedence, collisions, the workspace overlay, and the no-inheritance rule. [Concepts → Layer](../../getting-started/concepts#layer) defines the model. [Connecting layer sources](layer-sources) covers connecting Git repositories and local paths as layers and keeping them current.

---

## Precedence

Layers form an ordered list. From lowest precedence to highest, the list holds:

1. **Admin-defined layers**, in the order the deployment's layer list gives them.
2. **User-defined layers**, which are personal layers an authenticated user registers for themselves. The default cap is 3 per identity, and it is configurable per tenant.
3. **The workspace local overlay** at `<workspace>/.podium/overlay/`, which is always highest.

Layer order is declared and never inferred. There is no fixed `org / team / user` hierarchy, and the ordering is whatever the layer list says. The same layer list and the same identity always produce the same view.

Every deployment mode applies the same rules. The deployment modes differ in where the ordered list lives and whether visibility filters it.

| Deployment mode | Where the layer list lives | Visibility filtering |
|:--|:--|:--|
| [Local](../modes/local) | `layer_order:` in `<registry-path>/.registry-config`, defaulting to alphabetical order by subdirectory name | None. Every layer composes. |
| [Single node](../modes/single-node) | `registry.layers:` in `~/.podium/registry.yaml`, plus layers registered at runtime | Applied when an identity provider is configured |
| [Clustered](../modes/clustered) | The tenant's layer config | Always applied |

### Copies of one ID in several layers

Several registry layers can hold a copy of the same artifact ID. A load that names no layer serves the copy of the caller's serving layer, the first layer of the caller's resolution order that holds the ID. The order, highest first, is:

1. The user-defined layers the caller owns. A caller owns a user-defined layer when its verified subject equals the layer's stored owner.
2. The admin-defined layers.
3. Every other user-defined layer the caller sees. A caller sees another user's personal layer only through the admin diagnostic override (`as_admin`) or on a registry that does not enforce visibility.
4. The rows that an earlier release stored with no layer. Only the admin diagnostic override and a registry that does not enforce visibility read them.

Within each group, a layer with a higher stored order ranks higher, and two layers that store the same order rank by layer ID, compared byte by byte, the greater ID higher.

- A personal copy overrides an admin copy for its owner and for no other caller. Every other caller who sees an admin copy of the ID is served the admin copy.
- An admin who loads with `as_admin` is served the admin copy ahead of another user's personal copy, and reaches that personal copy by naming its layer. The admin's own personal layers still rank above the admin-defined layers.
- A registry that does not enforce visibility resolves every caller as anonymous, so no caller owns a layer, and every personal layer ranks below the admin-defined layers.
- The version resolves within the serving layer's copy. A pinned version that the serving layer does not hold is answered with `registry.not_found`, even when another layer the caller sees holds it. Name the layer, as in `load_artifact(id, layer="team-finance", version="1.2.0")`, to load another layer's copy.
- The response names the serving layer in `layer` and the visible layers below it that hold the ID in `overrides`, highest first.

#### Copies in the web UI

The web UI reads every page with the reader's identity, so it shows the copies the reader's resolution order reaches.

- Each search result and each artifact row of the domain browser, the compact table included, ends its marks with `from <layer>`, the layer that serves the reader the artifact. The row's link opens that copy. A row that an earlier release stored with no layer carries no mark.
- The artifact viewer's address can name one layer's copy: `#/artifact/<id>@layer:<layer-ref>@<version>`, where the ID and the version are percent-encoded and `<layer-ref>` is the layer ID in the canonical encoding of [layer-qualified includes](../../reference/cli#layer-qualified-includes). `#/artifact/finance%2Fap%2Fpay-invoice@layer:team-finance@1.2.0` opens version `1.2.0` of the copy that `team-finance` holds, and leaving out either part reads the serving layer's copy or the latest version. An address with two layer parts, two version parts, a layer part after the version part, an empty part, a layer that is not in the canonical encoding, or an ID or a version that does not decode opens the catalog.
- On an address that names no layer, where the response lists overridden layers, the viewer states the serving layer and those layers under the title, as in "Served from alice-personal. Overrides team-finance, org-defaults.", and each overridden layer links to the address of its copy. An artifact that one visible layer holds shows no such line, and the provenance rail names its layer.
- A page whose address names a layer reads the artifact a second time with no layer and no version, which tells the viewer the reader's serving layer. Where the two layers differ, a banner reads "Reading the copy in team-finance. You are served the copy in alice-personal." and links to the reader's copy. Where the second read fails or returns no layer, the banner states that the viewer could not determine which copy the reader is served, and it keeps the link. The usage report counts the second read as a load of the reader's copy.
- On such a page, the version control opens the chosen version in the same layer, and the notice of an older version compares it with the latest version of that layer.
- The registry answers a read of a layer that does not exist, one the reader cannot see, one that was unregistered, and one without a version that meets the pin with `registry.not_found`. The viewer shows one "No such copy" message for each of these, which states that the registry holds no copy of the ID in that layer that the reader can read and links to the reader's copy, so the page does not tell a hidden layer from a missing one. A page that already shows that layer's copy keeps it and states that the registry did not serve the copy the address names. A page held this way under an address that names no version still marks an older version as such, and its notice offers **Load the latest version**, which reads the address on screen again, because that address is already the latest version's address.
- The viewer's Similarity tab and usage figures describe the copy on the page, as [overlap](../../managing/overlap#reading-the-report-in-the-web-ui) and [usage](../../managing/usage#reading-the-report-in-the-web-ui) describe.

Ingest still refuses most second copies, as [Collisions](#collisions) describes. A second copy exists when a layer is restored after another layer published the ID, when two layers stored the ID in concurrent first ingests, and when a release before 0.6.0 admitted it.

---

## Collisions

Two registry-side layers that hold the same artifact ID collide. The outcome depends on whether each layer is admin-defined or user-defined.

Between two admin-defined layers, or between two user-defined layers, Podium rejects the collision rather than resolving it silently.

- A server rejects the second contribution at ingest with `ingest.collision`. The rejection names the artifact and directs the author to rename it or to remove the other copy.
- `podium lint` reports the same collision on a local catalog.
- `podium sync` against a local catalog drops the higher-precedence copy, names it on standard error, materializes the rest, and exits 1. It therefore materializes the copy that a server started on the same directory serves. A local catalog has no user-defined layers.

Replacing an artifact that another layer of the same class contributes takes two explicit steps. First remove the lower-precedence copy or rename the higher-precedence one, and then ingest the replacement.

### Admin-defined and user-defined layers

Any authenticated user can register a user-defined layer, so an admin-defined layer takes an ID from a user-defined layer that holds it. A user who publishes an ID first cannot keep the tenant's own layers from publishing it.

- An ingest of a user-defined layer rejects an artifact whose ID an admin-defined layer already holds with `ingest.collision`.
- An ingest of an admin-defined layer stores its artifact even when a user-defined layer holds the ID. In the store transaction that stores the artifact, it deletes every version of the ID that user-defined layers hold, including versions of an unregistered layer and a version a concurrent ingest of a user-defined layer just stored. With those versions go the dependency edges they recorded, their pending embeddings, their overlap records, and their attestation links, and after the transaction their vectors are deleted from the search index. When the registry refuses the admin-defined layer's artifact, for example at a same-version conflict, or the admin-defined layer was unregistered during the ingest, the transaction changes nothing and the user-defined versions stay. The admin-defined layer's own dependency edges for the ID stay as well.
- The deletion is permanent, and restoring the user-defined layer does not bring those versions back. Each takeover records an [`artifact.taken`](../../reference/audit-events) audit event that names the artifact, both layers, and the deleted versions.
- The user-defined layer's source still holds the package, so the layer's next ingest reports it with `ingest.collision`. Rename the artifact in the personal layer to keep it.

After the takeover, the owner of the user-defined layer sees the admin-defined layer's artifact when the owner can see that layer, and no artifact of that ID otherwise. When copies from both classes are stored at once, for example because the two ingests ran concurrently, the owner is served the personal copy and every other caller who sees the admin-defined layer is served its copy, as [Copies of one ID in several layers](#copies-of-one-id-in-several-layers) describes.

The `ingest.collision` rejection is the same whichever layer holds the other copy and whether or not the caller can see that layer. It names no layer, version, or content hash of the other copy. Artifact IDs and versions are unique across the tenant, so a rejection still tells the owner of a personal layer that some layer of the tenant holds the ID.

The workspace local overlay is the exception. It is merged on the client and replaces a registry-side artifact that carries the same ID, as the next section describes.

---

## Workspace local overlay

The workspace local overlay (`<workspace>/.podium/overlay/`) holds a developer's own artifacts on top of the registry's layers. An overlay artifact replaces the registry-side artifact with the same ID in `podium-mcp`, in `podium sync`, and in the SDKs, and no consumer reports the replacement.

- The consumer applies no ingest rule to an overlay artifact and serves it as authored.
- The overlay is per-developer and is never ingested or shared, so a replacement affects only the developer who wrote it.
- Copying an overlay artifact into a shared layer subjects it to the collision rule and to the [no-inheritance rule](#inheritance).

[Edge cases](#edge-cases) covers an overlay artifact that carries an `extends` key or a removed type and what `podium lint` reports for the overlay.

---

## Inheritance

No artifact inherits frontmatter, prose, or resources from another artifact.

Ingest rejects an `ARTIFACT.md` whose frontmatter carries a top-level `extends` key, whatever its value:

- The refusal is `ingest.invalid_artifact` with `details.constraint: "extends_removed"`.
- The refusal runs before lint, so it reports the artifact whatever lint rule the artifact also fails.
- A filesystem-source `podium sync` drops such an artifact and exits 1, and `podium lint` reports it as an error.
- An `extends` key in a skill's `SKILL.md` is an ordinary key and is not refused.

A refused artifact is not stored, which has two consequences:

- Another artifact of the same reingest whose prose links to the refused artifact fails `lint.prose_reference`.
- A refused artifact collides with no other artifact. The other copy of its ID is materialized or ingested, and no `ingest.collision` line is printed for it.

Release 0.6.0 removed `extends:`. A store that an earlier release wrote can still hold rows ingested from an `ARTIFACT.md` that declared it, and the registry no longer serves those rows. [Upgrade notes](../operations/upgrade-notes#what-readers-see) describes what a reader sees and how to recover.

---

## Removed types

`command` and `context` are removed artifact types. Ingest rejects an `ARTIFACT.md` whose `type` is either of them:

- The refusal is `ingest.invalid_artifact` with `details.constraint: "type_removed"`.
- The refusal runs before lint and after the no-inheritance check, so an `ARTIFACT.md` that declares both `extends:` and a removed type reports `extends_removed`.
- A filesystem-source `podium sync` drops such an artifact and exits 1, and `podium lint` reports it as an error.

A refused artifact is not stored, with the same consequences as an artifact the no-inheritance rule refuses.

Release 0.7.0 removed both types. A store that an earlier release wrote can still hold rows of either type, and the registry no longer serves those rows. `latest` resolves to the newest other served version of the ID, and an ID with no other served row answers `registry.not_found`. [Artifact types](../../authoring/artifact-types#removed-types) names the replacements, and [Upgrade notes](../operations/upgrade-notes#command-and-context-removal) describes the conversion and the recovery steps.

---

## Unparseable manifests

Ingest refuses an artifact whose `ARTIFACT.md` or `SKILL.md` frontmatter does not parse. Frontmatter does not parse when the file has none, when it is not valid YAML, when its root is not a mapping, or when a field holds a value of a kind its definition does not allow, such as a `SKILL.md` `name` or `description` that is a mapping. A sequence or a mapping under a `SKILL.md` `metadata` key does not make the frontmatter unparseable, as [Values Podium ignores or keeps](../../authoring/frontmatter-reference#values-podium-ignores-or-keeps) describes. An artifact whose `ARTIFACT.md` declares `type: skill` and whose directory holds no `SKILL.md` is refused under the same rule, and its reason names the missing `SKILL.md`. So is an artifact whose `ARTIFACT.md` frontmatter does not decode as a whole into YAML data, the data a materialization hook receives as the manifest, also under a key that no field defines. Such frontmatter holds, for example, a mapping with a sequence or a mapping as a key, such as `x: {? [k]: v}`, a key given twice, two keys that decode to one key, such as `x: {0.0: a, -0.0: b}`, a null key in a mapping that decodes with string keys, such as at the top level, which the decode would drop, a merge of a value that is not a mapping, a tag the decoder cannot apply, such as `x: !!int abc`, an anchor whose value holds an alias to itself, such as `x: &a [*a]`, or aliases that expand beyond the decoder's limit. The refusal leaves the package digest of the artifact unchanged.

- The refusal is `ingest.invalid_artifact` with `details.constraint: "manifest_unparseable"`. Its reason names the file and the parse error.
- The refusal runs before every other per-artifact rule, including the no-inheritance and removed-type checks, because neither can be evaluated without the parsed frontmatter.
- The refusal covers that artifact alone. Ingest stores the other artifacts of the layer, `podium lint` lints them, and a filesystem-source `podium sync` writes them.
- A filesystem-source `podium sync` drops such an artifact before the collision rule, names it on standard error, and exits 1. `podium lint` lists it among its refused artifacts and exits 1.
- By default, a filesystem-source `podium sync` keeps the files and lock entry an earlier run wrote for the refused artifact and notes that on its standard-error line, which matches a server that keeps serving the earlier version. It keeps them only when the earlier run used the same harness, the artifact passes the run's scope and toggles, and no other artifact of the run takes them over, and otherwise removes them. An artifact takes them over when it writes a file the kept output holds whole, or a configuration-merge entry under the same key, such as an `mcpServers` server of the same name. Another artifact's entry in a shared file such as `.mcp.json` does not end the keep. `--on-unparseable remove`, `PODIUM_SYNC_ON_UNPARSEABLE`, or `defaults.on_unparseable` in `sync.yaml` removes them instead, as [Previous output of an unparseable artifact](../../reference/cli#previous-output-of-an-unparseable-artifact) describes.
- A row already stored is not parsed again under this rule.

A refused artifact is not stored, with the same consequences as an artifact the no-inheritance rule refuses.

A directory that cannot hold an artifact at all still fails the whole layer. A manifest at the layer root has no canonical ID, so a layer whose root directory holds an `ARTIFACT.md` or a `SKILL.md` fails to ingest, and `podium lint` and `podium sync` fail on it.

---

## Composing from a directory

On the Local deployment mode, each subdirectory of the registry path is a `local`-source layer, and the layer ID defaults to the subdirectory name. `.registry-config` states the order:

```yaml
# ~/podium-artifacts/.registry-config
multi_layer: true        # required; opts the directory into filesystem-registry mode
layer_order:             # optional; lowest-precedence first
  - team-shared
  - personal
```

[Local → Directory layout](../modes/local#directory-layout) covers the full directory layout.

The same directory serves a single-node deployment unchanged. `podium serve --standalone --layer-path ~/podium-artifacts/` ingests each subdirectory as a layer and keeps the same order.

---

## Registering layers against a server

A server-backed deployment registers each layer with its own source. Declare layers in `registry.yaml`, or register them at runtime with `podium layer register`. [Connecting layer sources](layer-sources) covers each task:

- [Git repositories](layer-sources#git-repositories), declared or registered at runtime.
- [Private repositories](layer-sources#private-repositories) and their credentials.
- [Keeping layers current](layer-sources#keeping-layers-current) with webhooks, polling, or a manual reingest.
- [Local paths](layer-sources#local-paths) on the registry host.
- [Agent Skills repositories](layer-sources#agent-skills-repositories) registered without an `ARTIFACT.md` in any skill.

Authoring rights stay with the source. Whoever can merge to a layer's tracked Git ref, or write to a `local` layer's path, publishes there. [Registration rights](layer-sources#registration-rights) states who may register a layer and who may name a host path.

### Layers declared in `registry.yaml`

The registry applies the `registry.layers` list at every start. The start rewrites each declared layer's source (`repo` and its credential, `ref`, `root`, or `local_path`), its `git_provider` and `force_push_policy`, its visibility, its trust policy, and its position in the list, and it writes the layer with no owner. `registry.yaml` is therefore where those change:

- An update that would change one of those members, and a registration under the layer's ID that would change one, are refused with `registry.invalid_argument`. The message names the members. Edit the entry in `registry.yaml` and restart the registry.
- A start writes a declared layer the order 10, 20, 30, and so on, by its place in the list, the scale on which a reorder writes orders. A reorder that names a declared layer and would write it another order is refused with `registry.invalid_argument`, and the message names that layer. Change the order of the entries in `registry.yaml`. A reorder that names no declared layer is never refused for this reason. Such a reorder leaves each declared layer's order as it is, but it can write another layer the same order as a declared layer, and the two layers then tie. A start does not change such a tie. `podium layer list` shows the stored orders.
- An unregister of a declared layer is refused with `registry.invalid_argument`.
- A request that restates the stored values, such as a layer object a client read and sends back, is accepted. A webhook-secret rotation is accepted, and the next start removes the secret, as [Keeping layers current](layer-sources#keeping-layers-current) describes.
- To remove a declared layer, delete its entry from `registry.yaml` and restart the registry. The layer stays registered as an admin-defined layer with its stored visibility and source. Each start logs a warning that names it, until it is unregistered with `podium layer unregister <id>` or registered again under its ID with `podium layer register`. A registration under the ID while the entry is still in `registry.yaml` keeps the layer marked as declared.

---

## Layer trust policy

Each layer carries a trust policy that states which signers' author attestations its content needs, and every ingest of a layer under `warn` or `require` verifies the layer's signatures against it, as [Layer trust policy](../../signing-and-attestation/registry/trust-policy) describes. The web UI's layer panel shows each layer's trust mode in its Trust column, and the policy and the last check in the layer's trust detail. Its register and edit dialogs set the policy in a Trust section, as [Set the policy in the web UI](../../signing-and-attestation/registry/trust-policy#set-the-policy-in-the-web-ui) describes.

The [tenant trust floor](../../signing-and-attestation/registry/tenant-floor) sets a minimum every layer's policy meets. A tenant admin reads the floor, and the layers whose policy it makes invalid with the reasons, through [`GET /v1/layers/trust_floor`](../../reference/http-api#read-the-trust-floor), as [Read the floor](../../signing-and-attestation/registry/tenant-floor#read-the-floor) describes.

---

## Changing the order

`podium layer reorder <id> [<id> ...]` re-sequences the named layers. The argument order is precedence, lowest to highest:

```bash
podium layer reorder alice-scratch alice-personal
```

- A caller reorders their own user-defined layers without special rights.
- An argument list that names an admin-defined layer requires the tenant `admin` role, and the registry answers `auth.forbidden` otherwise.
- A deployment with no identity provider has no authenticated callers, so the local operator reorders any layer.
- A deployment in public mode reorders a layer only for a request that carries `PODIUM_OPERATOR_TOKEN`, as [Public mode](../modes/single-node#public-mode) describes.

A layer declared in the `registry.layers` list of `registry.yaml` takes its position from that file at every start, so a reorder that names it and would write it another order is refused with `registry.invalid_argument`. Change its position in `registry.yaml`.

---

## Reading the composed result

`podium sync --dry-run` prints the artifact set the current identity would materialize, without writing anything. `podium sync --preview` prints the aggregate counts instead.

On a server-backed deployment, `podium admin show-effective [--group <g>]... <user-id>` reports the per-layer result for any identity. It answers why a given artifact did or did not appear. See [Access control → Debugging an effective view](access-control#debugging-an-effective-view).

---

## Edge cases

- **Overlay artifact with `extends`.** An overlay `ARTIFACT.md` that carries an `extends` key is served as authored, and the key has no effect.
- **Overlay artifact of a removed type.** An overlay `ARTIFACT.md` whose `type` is `command` or `context` is served as authored. The `none` adapter writes the canonical layout, the `claude-code` adapter writes it and its bundled resources under `.claude/podium/<artifact-id>/`, and every other adapter writes nothing for it.
- **Lint and the overlay.** `podium lint` reports an artifact that the unparseable-manifest rule, the no-inheritance rule, or the removed-type rule refuses. `podium lint` contacts no registry, so it does not report a collision with an artifact that only a registry holds.
- **Reorder by a caller whose credential fails verification.** Such a caller is refused with `auth.token_expired`, `auth.untrusted_token`, or `auth.untrusted_runtime` before either authorization arm is evaluated. On this operation, `auth.forbidden` therefore names a caller the registry verified and did not authorize. The other layer write operations answer such a caller `auth.forbidden`.

---
