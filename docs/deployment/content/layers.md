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

After the takeover, the owner of the user-defined layer sees the admin-defined layer's artifact when the owner can see that layer, and no artifact of that ID otherwise. When copies from both classes are stored at once, for example because the two ingests ran concurrently, a caller who can see the admin-defined layer is served only its copy.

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
- Apart from those members and the owner, a start removes the webhook secret of a live declared layer, empties its `visibility_source` and `visibility_pending`, and marks it as declared. The layer keeps its `created_at`, which is the time it was registered, and the `last_ingested_at` of its last completed ingest. While the entry's `repo` and `ref` stay as stored, the layer also keeps its `last_ingested_ref`, so the next ingest of a `git` layer checks its snapshot against the last ingested commit and `force_push_policy: strict` applies to it. A start that writes a different `repo` or `ref` empties `last_ingested_ref`, as [Changing the source of a `git` layer](#changing-the-source-of-a-git-layer) describes. A start registers a declared layer again only where the store holds it unregistered, and that registration starts with no ingest record.
- The ingest at startup of a declared `local` layer is a completed ingest, and it sets `last_ingested_at`. A startup ingest that the layer's trust policy refuses leaves `last_ingested_at` as the last completed ingest set it.
- An unregister of a declared layer is refused with `registry.invalid_argument`.
- An update or a reorder that read a declared layer before a start on another replica rewrote it does not put back the values it read. Its write stores nothing, and it reads the layer again and applies itself to what the start wrote, as [Concurrent layer writes](#concurrent-layer-writes) describes.
- A request that restates the stored values, such as a layer object a client read and sends back, is accepted. A webhook-secret rotation is accepted, and the next start removes the secret, as [Keeping layers current](layer-sources#keeping-layers-current) describes.
- To remove a declared layer, delete its entry from `registry.yaml` and restart the registry. The layer stays registered as an admin-defined layer with its stored visibility and source. Each start logs a warning that names it, until it is unregistered with `podium layer unregister <id>` or registered again under its ID with `podium layer register`. A registration under the ID while the entry is still in `registry.yaml` keeps the layer marked as declared.

### Concurrent layer writes

A registration, an update, a reorder, and a registry start each write a layer from values they read earlier. Each of these writes applies only while no other registration, update, reorder, or start has written the layer since the read. An ingest, an unregister, and a restore do not count as such a write.

- When another such write landed in between, a registration, an update, or a reorder stores nothing, reads the layer again, and applies itself to the fresh values, with every refusal evaluated against them. A registration under an ID that another caller registered in between is then evaluated as a registration of that layer, so a caller who may not write it is refused with `auth.forbidden`.
- An update or a reorder whose layer was unregistered, or registered again, in between is answered with `registry.not_found`. Every registration under the layer's ID registers it again, including one over a registered layer, and so does a start that registers an unregistered layer again.
- A reorder writes all its orders in one write. When a layer it names changed in between, it writes no order in that attempt and reads every named layer again.
- After five attempts in all, the request is answered with `503 registry.unavailable` and stores nothing. Send it again. An update first reads the layer once more and answers with a refusal that applies to it, such as a change of the trust requirements it expects. The attempts an update makes because an ingest changed the visibility of a layer that `--layer-path` bootstraps count toward the five.
- A start that meets such a write reads the layer again and writes it on the terms of what it reads. A start whose fifth attempt meets one fails with an error that names the layer, and the next start writes the layer again.

### Changing the source of a `git` layer

The next ingest of a `git` layer checks its snapshot against the layer's `last_ingested_ref` under the layer's `force_push_policy`. A write that changes the layer's source empties `last_ingested_ref` in the same write:

- An update that changes the layer's `ref` empties `last_ingested_ref` and keeps `last_ingested_at`. An update that restates the `ref`, or changes only other members such as `force_push_policy`, the visibility, or the repository credential, keeps `last_ingested_ref`.
- A start that writes a declared layer a different `ref` or `repo` empties `last_ingested_ref` and keeps `created_at` and `last_ingested_at`. The start compares a `repo` URL without the credential in its userinfo, so a start that changes only the credential, such as a token that the entry reads from an environment variable, keeps `last_ingested_ref`. A remote that is not such a URL, such as an scp-like `git@git.acme.com:acme/finance.git`, is compared as a whole.
- A registration under the layer's ID starts the layer with no ingest record.

An ingest of the layer that is running when one of these writes lands stops at its next check, stores nothing after that point, and records no `last_ingested_ref`. Its reingest response carries `superseded: true`, and `podium layer reingest` prints a `superseded:` line. No ingest therefore records a commit of the earlier source after the write.

The next ingest makes no force-push comparison, because no commit is recorded. A layer under `strict` whose `ref` moved to a branch with an unrelated history ingests that branch and records its commit, and the ingest after it compares against that commit, so a later force push of the branch is refused with `ingest.history_rewritten` again. A layer under `tolerant` records no `layer.history_rewritten` for the move.

The change leaves the layer's attestation mark and recorded commit as they are. A layer under `warn` or `require` whose new source does not continue from them needs a mark reset:

- Under `require`, an ingest whose signed state is older than the mark, or whose signed commit does not descend from the recorded commit, is refused with `ingest.attestation_stale`, and the versions the registry holds keep serving.
- Under `warn`, such an ingest stores the content, apart from the artifacts of the required types, and the attestation record reports `ingest.attestation_stale`.
- In both modes the mark and the recorded commit stay until an operator resets them with `podium layer reingest <id> --reset-attestation-mark`, adding `--to-commit <sha>` to name the commit of the new source that the next accepted signed state must equal or descend from. [Recover from a refusal](../../signing-and-attestation/registry/ingest#recover-from-a-refusal) describes the reset.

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
