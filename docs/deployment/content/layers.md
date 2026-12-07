---
title: Layered composition
nav_order: 2
description: How a registry composes one catalog from several independent layers, in an explicit precedence order, and how to read the composed result.
---

# Layered composition

A catalog usually draws on several sources. An organization keeps shared defaults in one repository, a team keeps its own artifacts in another, and an individual keeps work in progress on their own machine. Layered composition merges those sources into one view per caller, in an order the deployment states explicitly.

This page explains how layers combine: precedence, copies of one ID in several layers, the workspace overlay, and the no-inheritance rule. [Concepts → Layer](../../getting-started/concepts#layer) defines the model. [Connecting layer sources](layer-sources) covers connecting Git repositories and local paths as layers and keeping them current.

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

Each layer's ingest stores its own copy of an ID, as [Copies at ingest](#copies-at-ingest) describes.

#### Copies in the web UI

The web UI reads every page with the reader's identity, so it shows the copies the reader's resolution order reaches.

- Each search result ends its marks with `from <layer>`, the layer that serves the reader the artifact, and each row of the domain browser's table carries the same mark in its Artifact cell. The row's link opens that copy. A row that an earlier release stored with no layer carries no mark.
- The artifact viewer's address can name one layer's copy: `#/artifact/<id>@layer:<layer-ref>@<version>`, where the ID and the version are percent-encoded and `<layer-ref>` is the layer ID as [layer-qualified includes](../../reference/cli#layer-qualified-includes) describe. `#/artifact/finance%2Fap%2Fpay-invoice@layer:team-finance@1.2.0` opens version `1.2.0` of the copy that `team-finance` holds, and leaving out either part reads the serving layer's copy or the latest version. An address with two layer parts, two version parts, a layer part after the version part, an empty part, a layer part that breaks the [layer ID rule](#layer-ids), or an ID or a version that does not decode opens the catalog.
- On an address that names no layer, where the response lists overridden layers, the viewer states the serving layer and those layers under the title, as in "Served from alice-personal. Overrides team-finance, org-defaults.", and each overridden layer links to the address of its copy. An artifact that one visible layer holds shows no such line, and the provenance rail names its layer.
- A page whose address names a layer reads the artifact a second time with no layer and no version, which tells the viewer the reader's serving layer. Where the two layers differ, a banner reads "Reading the copy in team-finance. You are served the copy in alice-personal." and links to the reader's copy. Where the second read fails or returns no layer, the banner states that the viewer could not determine which copy the reader is served, and it keeps the link. The usage report counts the second read as a load of the reader's copy.
- On such a page, the version control lists the versions of that layer's copy and opens the chosen version in the same layer, and the notice of an older version compares it with the latest version of that layer. On an address that names no layer, the version control lists the versions of the copy that serves the reader.
- The open tab follows the layer and the version parts, as in `#/artifact/finance%2Fap%2Fpay-invoice@layer:team-finance@1.2.0?tab=attestations`, which opens the [Attestations tab](../../signing-and-attestation/registry/ingest#attestations-tab-in-the-web-ui) of that copy. Opening another tab keeps the layer and the version, and the version control and the notice of an older version keep the layer and the open tab. The rail's Authorship link opens the Attestations tab of the copy on the page.
- The registry answers a read of a layer that does not exist, one the reader cannot see, one that was unregistered, and one without a version that meets the pin with `registry.not_found`. The viewer shows one "No such copy" message for each of these, which states that the registry holds no copy of the ID in that layer that the reader can read and links to the reader's copy, so the page does not tell a hidden layer from a missing one. A page that already shows that layer's copy keeps it and states that the registry did not serve the copy the address names. A page held this way under an address that names no version still marks an older version as such, and its notice offers **Load the latest version**, which reads the address on screen again, because that address is already the latest version's address. A read that fails for any other reason, such as `registry.unavailable`, leaves the page in place under a banner stating that the registry did not serve that version, and the banner offers **Try again**, which reads the address on screen again and then returns focus to the version control. A failure the registry marks as not retryable shows "Retrying does not clear this condition." in place of **Try again**. Where the notice of an older version already offers **Load the latest version**, the banner does not repeat it.
- The viewer's Similarity tab and usage figures describe the copy on the page, as [overlap](../../managing/overlap#reading-the-report-in-the-web-ui) and [usage](../../managing/usage#reading-the-report-in-the-web-ui) describe. The usage section's link opens the Usage page on the same copy, at `#/usage/<id>@layer:<layer-ref>`.

---

## Copies at ingest

Two registry-side layers that hold the same artifact ID hold two copies of it. Each caller is served the copy of the caller's serving layer, as [Copies of one ID in several layers](#copies-of-one-id-in-several-layers) describes.

An ingest cycle reads the rows of its own layer alone, and no step that decides its answer reads a row of another layer:

- An artifact whose ID or version another layer holds is stored as the ingesting layer's copy. The other layer's row can be served, removed, or retired, and it neither refuses nor confirms the artifact.
- Two layers can hold one artifact version with different bytes. A version is immutable within its layer: a change of a layer's bytes at a version it holds is rejected with `ingest.immutable_violation`, which reports that layer's own stored content hash.
- A registry-assigned version `0.0.0-auto.<N>` derives N from the ingesting layer's rows alone, so two layers can each hold `0.0.0-auto.3` of one skill with different bytes. Bytes that another layer holds are no duplicate.
- `artifact.deprecated` fires when a new version of a copy is deprecated and the ingesting layer holds an earlier version of the ID that is not deprecated. A version of another layer is no earlier version.
- The artifact-count quota counts copies: each pair of a layer and an artifact ID counts once.

An ingest answer therefore reveals nothing about a layer the caller cannot see.

A local catalog holds admin-defined layers only, and the commands that read it keep the copy that a server started on the same directory serves:

- `podium sync` against a local catalog keeps the copy of the highest-precedence layer that holds the ID, records that layer in the lock file, and names each overridden copy on standard error with a line `overridden: <id> in layer "<overridden layer>"; the copy of layer "<kept layer>" is kept`. An overridden copy does not change the exit status. `podium sync --dry-run`, `podium sync override`, a `--config` target, and a marketplace render report it the same way. A [layer-qualified include](../../reference/cli#layer-qualified-includes) of the overridden layer selects that layer's copy, as it does against a server.
- `podium lint` reports each overridden copy with the warning `lint.shadowed_artifact`, which names the ID and both layers. It runs the catalog advisories over each overridden copy as well, and it never reports two copies of one ID as overlapping or duplicate artifacts.

The workspace local overlay is the exception. It is merged on the client and replaces a registry-side artifact that carries the same ID, as the next section describes.

---

## Workspace local overlay

The workspace local overlay (`<workspace>/.podium/overlay/`) holds a developer's own artifacts on top of the registry's layers. An overlay artifact replaces the registry-side artifact with the same ID in `podium-mcp`, in `podium sync`, and in the SDKs. No consumer rejects the replacement, and only the [layer-change line](../../reference/cli#copies-in-several-layers) of `podium sync` reports it.

- Every consumer names the overlay with the layer `overlay`, whatever the overlay directory is called. `podium-mcp` and the SDKs return `overlay` as the layer of an artifact the overlay serves, in a load result, a `search_artifacts` result, and a `load_domain` notable entry, and `podium sync` lists such an artifact under `overlay` and records `layer: overlay` in its lock entries. An overlay directory named like a registry layer, such as `team`, therefore never lends that layer's ID to the overlay's artifacts.

- A load that names a registry layer is answered by that layer's copy, and the overlay does not answer it. Such a load is a `load_artifact` call with the `layer` argument on `podium-mcp` or an SDK, the `podium://artifact/<id>@layer:<layer-ref>` resource, an entry that a [layer-qualified include](../../reference/cli#layer-qualified-includes) of `podium sync` selects, and an entry that a `toggles.add` entry recording a layer selects, which a `--watch` cycle and a later override replay.

- The consumer applies no ingest rule to an overlay artifact and serves it as authored.
- The overlay is per-developer and is never ingested or shared, so a replacement affects only the developer who wrote it.
- Copying an overlay artifact into a shared layer makes it a copy of that layer and subjects it to the [no-inheritance rule](#inheritance).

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
- A refused artifact overrides no other copy. The other copy of its ID is materialized or ingested, and no `overridden:` line is printed for it.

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
- A filesystem-source `podium sync` drops such an artifact before it chooses among the copies of an ID, names it on standard error, and exits 1. `podium lint` lists it among its refused artifacts and exits 1.
- By default, a filesystem-source `podium sync` keeps the files and lock entry an earlier run wrote for the refused artifact and notes that on its standard-error line, which matches a server that keeps serving the earlier version. It keeps them only when the earlier run used the same harness, the artifact passes the run's scope and toggles, and no other artifact of the run takes them over, and otherwise removes them. An artifact takes them over when it writes a file the kept output holds whole, or a configuration-merge entry under the same key, such as an `mcpServers` server of the same name. Another artifact's entry in a shared file such as `.mcp.json` does not end the keep. `--on-unparseable remove`, `PODIUM_SYNC_ON_UNPARSEABLE`, or `defaults.on_unparseable` in `sync.yaml` removes them instead, as [Previous output of an unparseable artifact](../../reference/cli#previous-output-of-an-unparseable-artifact) describes.
- A row already stored is not parsed again under this rule.

A refused artifact is not stored, with the same consequences as an artifact the no-inheritance rule refuses.

A directory that cannot hold an artifact at all still fails the whole layer. A manifest at the layer root has no canonical ID, so a layer whose root directory holds an `ARTIFACT.md` or a `SKILL.md` fails to ingest, and `podium lint` and `podium sync` fail on it.

---

## Layer IDs

A layer ID is 1 to 64 characters. Each character is a lowercase ASCII letter, an ASCII digit, `-`, `_`, or `.`, and the first and the last character are each a letter or a digit. The ID `overlay` is reserved, because every consumer names the workspace overlay `overlay`: `podium-mcp` and the SDKs in a load result, and `podium sync` in its listing and its lock. `team-finance`, `alice-personal`, `acme.legal`, and `2026_q4` are layer IDs, and `Team-Finance`, `team finance`, `acme/legal`, `.hidden`, and `café` are not.

A layer ID appears in layer-qualified references, URLs, the `X-Podium-Layer` response header, configuration keys, lock files, audit events, log lines, and command output. Each character the rule admits is written as itself on every one of these surfaces, so no surface encodes a layer ID.

- A registration whose ID breaks the rule is refused with `registry.invalid_argument` and `details.constraint: "layer_id"`. The web UI's registration form holds the write and states the rule.
- A `registry.yaml` layer whose `id` breaks the rule refuses the start with `config.invalid`, and the message names the entry's position in the list.
- A layer whose ID comes from a directory name, which is the single layer of a `--layer-path` directory and each layer of a [filesystem registry](../modes/local#layers-and-their-order), takes the ID derived from that name. The derivation lowercases each ASCII letter, replaces each run of other characters that the rule does not admit with one `-`, removes the leading and trailing characters that are not letters or digits, and cuts the result to 64 characters. `My Skills` derives `my-skills`, `.agents` derives `agents`, and `Team_Finance` derives `team_finance`. A directory name that derives no ID, such as `日本`, one that derives `overlay`, and two layer directories that derive the same ID, such as `team a` and `team-a`, refuse the start with `config.invalid`, and a filesystem-source `podium sync` exits with status 2 and `config.invalid`.
- A [layer-qualified reference](../../reference/cli#layer-qualified-includes) whose layer breaks the rule is refused as malformed. A `layer` parameter or a `layer_pins` value that breaks the rule is answered as a layer that does not exist.
- `podium lint` refuses no directory name. A layer whose directory name derives no ID, derives `overlay`, or derives the ID of another layer directory keeps its directory name in lint's report, so lint runs on the workspace overlay.
- A `layer_roots` key that breaks the rule refuses the start that reads the requirements file, and in `sync.yaml` it makes the consumer trust policy fail to load with `config.attestation_policy_unavailable`.

### Layers stored before the rule

A registry before 0.8.0 accepted any non-empty layer ID, so a store can hold a layer whose ID breaks the rule. The registry keeps such a layer stored and serves nothing from it:

- No read, search, domain listing, sync manifest, overlap report, or change event carries its content, the admin diagnostic override included. A read that names the layer is answered as a read that names a layer that does not exist.
- No ingest runs for it. A webhook delivery that names it is refused, and a reingest is refused.
- `GET /v1/layers` and `podium layer list` return it with `invalid_id: true` to a tenant admin and to the owner of a user-defined layer, and to no other caller. The web UI's layer panel marks the row and offers Unregister as its one action.
- An update, a reorder, a reingest, and a restore of the layer are refused with `registry.invalid_argument` and `details.constraint: "layer_id"`. `podium layer unregister <id>` removes it by its stored ID.
- Each start logs one warning per such layer, with the ID quoted and each control character escaped, and the `podium layer unregister` command that removes it, until the layer is unregistered. The trust and visibility warnings of the start name no such layer.
- A restore of such a layer is refused, and the web UI's Recently unregistered list offers none.

The registry renames no layer. To keep the content, register a layer with the same source under an ID that meets the rule, which ingests the content again, and update each reference, `include` entry, and `layer_roots` key that named the old ID. [Upgrade notes](../operations/upgrade-notes) list the steps.

---

## Composing from a directory

On the Local deployment mode, each subdirectory of the registry path is a `local`-source layer, and the layer ID is derived from the subdirectory name, as [Layer IDs](#layer-ids) describes. `.registry-config` states the order:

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
- In both modes the mark and the recorded commit stay until an operator resets them with `podium layer reingest <id> --reset-attestation-mark`, or with `--reset-attestation-mark` on the `podium layer update` that changes the `ref`, adding `--to-commit <sha>` to name the commit of the new source that the next accepted signed state must equal or descend from. [Recover from a refusal](../../signing-and-attestation/registry/ingest#recover-from-a-refusal) describes the reset.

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

The web UI's layer panel lists the layers in precedence order and labels each row `order <n>`, where `<n>` is the row's place in that list counted from the top, the top row having the lowest precedence, rather than the stored order value that `podium layer list` shows. A stored order sets precedence within one class of layer, so the stored values of admin-defined and user-defined layers cannot be compared with each other.

---

## Reading the composed result

`podium sync --dry-run` prints the artifact set the current identity would materialize, without writing anything. `podium sync --preview` prints the aggregate counts instead.

On a server-backed deployment, `podium admin show-effective [--group <g>]... <user-id>` reports the per-layer result for any identity. It answers why a given artifact did or did not appear. See [Access control → Debugging an effective view](access-control#debugging-an-effective-view).

---

## Edge cases

- **Overlay artifact with `extends`.** An overlay `ARTIFACT.md` that carries an `extends` key is served as authored, and the key has no effect.
- **Overlay artifact of a removed type.** An overlay `ARTIFACT.md` whose `type` is `command` or `context` is served as authored. The `none` adapter writes the canonical layout, the `claude-code` adapter writes it and its bundled resources under `.claude/podium/<artifact-id>/`, and every other adapter writes nothing for it.
- **Lint and the overlay.** `podium lint` reports an artifact that the unparseable-manifest rule, the no-inheritance rule, or the removed-type rule refuses. `podium lint` contacts no registry, so it does not report an overlay artifact that replaces an artifact only a registry holds.
- **Reorder by a caller whose credential fails verification.** Such a caller is refused with `auth.token_expired`, `auth.untrusted_token`, or `auth.untrusted_runtime` before either authorization arm is evaluated. On this operation, `auth.forbidden` therefore names a caller the registry verified and did not authorize. The other layer write operations answer such a caller `auth.forbidden`.

---
