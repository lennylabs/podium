---
title: Attestation in podium sync
nav_order: 3
description: "Describes the author attestation checks that podium sync and a marketplace render run under a consumer attestation policy, the handling of refused records, the lock file, signer pinning, and podium verify."
---

# Attestation in `podium sync`

This page describes how `podium sync` checks author attestations under a [consumer attestation policy](attestation-policy), what a workspace sync does with a refused record, what the lock file records about accepted signatures, and how `podium verify` reports one artifact. It uses the terms defined in [Signing paths and terms](../in-podium).

---

## Run a sync under a policy

When a policy is set, as [Set a policy](attestation-policy#set-a-policy) describes, `podium sync` checks the attestations of each record it writes.

```bash
podium sync
```

A run whose records all pass writes them and exits 0. For an artifact whose check accepted a bundle, the lock file records the package digest and the bundles that met a requirement, as [The lock file](#the-lock-file) describes.

### Refused records

A workspace sync writes nothing of a refused record, keeps the files and the
lock entries that an earlier run wrote for its ID, writes every other record,
and exits with status 1. The record is reported on standard error:

```text
rejected: finance/close-books (materialize.attestation_untrusted): materialize.attestation_untrusted (signer): no bundle is accepted for a signer of the requirement; the previous sync output was kept
```

Under `warn`, the sync writes the record and prints the failure as a warning on
standard error. A failure of the delivery check keeps its earlier outcome and
fails the target before it writes. [Troubleshooting](../troubleshooting#a-podium-sync-rejected-line) lists the codes a `rejected:` line carries.

### Check one artifact with `podium verify`

`podium verify <artifact>` reports the request binding and the attestation
check on standard output, and the delivery signature result on standard error.

```bash
podium verify --registry https://podium.acme.com finance/close-books
```

```text
request binding: ok
attestation: mode require
attestation: ok
package_digest: sha256:9f8e…
requirement 1: bundle sha256:5a6b… signer instance="public-good" issuer="https://token.actions.githubusercontent.com" identity="https://github.com/acme/finance-skills/.github/workflows/podium-attest.yml@refs/heads/main" attested_time=2026-11-20T10:00:00Z
```

Each bundle that met a requirement prints its own `requirement` line, numbered
by the requirement it met. A requirement that the bundles of two signers meet
therefore prints two lines with the same number.

An argument of the form `<id>@layer:<layer-ref>` checks that layer's copy and requires a version 3 record of that layer; [`podium verify`](../../reference/cli#podium-verify) lists the refusals. The Attestations tab of the web UI's artifact viewer shows this command with a copy control. On a page whose address names a layer, the tab's command carries that layer. [In the web UI](../registry/ingest#attestations-tab-in-the-web-ui) describes the tab.

The command loads the policy that `podium sync` loads before it does anything
else, and it exits with status 2 when the policy does not load. It exits with
status 1 when the response does not decode or carries a delivery record of a
later version than the command reads, the record does not reproduce its
delivery hash, the response carries no delivery signature, the signature
provider or the key set does not load, the binding or a signature fails, or the
check refuses the record under `require`. Standard error carries `verify ok` only
when the command exits with status 0.

A record that does not reproduce its delivery hash fails with
`materialize.content_hash_mismatch`, and a delivery signature that does not
verify fails with `materialize.signature_invalid`. Both failures occur before
the binding runs, and standard output reports that the binding did not run.
With `--signature`, a response that carries no delivery signature leaves the
record unauthenticated, so the command runs neither the binding nor the
attestation check and exits with status 1. Under `none`, after a binding that
passed, the command reports that the attestation check did not run.

---

## Checks on each run

The registry verifies a layer's attestations at ingest. `podium sync` verifies
them again under the signers that the consumer's policy names, with the
consumer's own trusted roots. A run applies these checks:

- For every record, the ID of each sync-manifest entry and each resource path
  of the record must meet the [well-formed rule](attestation-policy#checks-run-by-podium-mcp), and a server-source record must answer the
  ID that the sync requested, which is the [request binding](attestation-policy#checks-run-by-podium-mcp). A failure is `materialize.request_mismatch` under every
  mode. A sync manifest that lists one ID more than once has every record of
  that ID refused with the constraint `duplicate_id`.
- Before it writes, the sync compares the output units of every selected
  record, as [Output ownership](#output-ownership) describes.
- Under `warn` or `require`, the attestation check runs on each record that
  the run's scope selects. Against a server registry, the sync fetches the
  referenced bundles from `GET /v1/attestations/{digest}`. The sync does not
  write a record that the run's scope does not select, and it reports no
  refusal for that record.
- Against a filesystem registry, the sync computes each package digest from
  the files it reads and checks the layer's own attestation directory, as [A filesystem registry](#a-filesystem-registry) describes.

The workspace overlay is not checked. An overlay artifact for an ID that the
user sources resolve to `require` is not applied, and the sync writes the
registry's record of that ID under the check, unless `~/.podium/sync.yaml`
sets `overlay: allow`.

---

## The lock file

The lock file records version 2. For an artifact whose check accepted a
bundle, each lock entry records the package digest that the sync computed and
the bundles that met a requirement, with the signer that the sync verified.
The package digest is the SHA-384 form, `sha384:` and 96 hexadecimal digits,
when a subject that met a requirement carries a `sha384` member, as the
statements of `podium attest --format statement` do, and the SHA-256 form
otherwise, as for a bundle that the generated GitHub workflow signs over a
checksums file. A filesystem-source sync and a server-source sync of one
directory record the same value. Sync does not compare the value when it reads
the lock, so a committed lock changes forms when team members on 0.8.0 and
0.9.0 sync it.
When the bundles of several signers meet one requirement, the entry records
each of them, whatever order the registry serves them in. The sync copies
nothing from the attestation members of a registry response.

```yaml
artifacts:
  - id: finance/close-books
    materialized_path: finance/close-books/ARTIFACT.md
    package_digest: sha256:9f8e…
    attestations:
      - digest: sha256:5a6b…
        predicate_type: https://slsa.dev/provenance/v1
        signer:
          instance: public-good
          issuer: https://token.actions.githubusercontent.com
          identity: https://github.com/acme/finance-skills/.github/workflows/podium-attest.yml@refs/heads/main
```

### Pin the signers

Each run, including a `--dry-run` run, names on standard error each artifact
whose signers differ from those of its prior lock entries, with the signers
added and removed. A signer whose bundle now meets a requirement beside a recorded
signer whose bundle still meets it is named as added, and the recorded signer
is not named as removed:

```text
signer change: finance/close-books: signers added [key sha256:3c1d…], removed []
```

With `pin_signers: true` in the `defaults.attestation` block, such a change
refuses the record with `materialize.attestation_untrusted` and the constraint
`pinned_signer`. To accept a new signer, remove the artifact's entries from the
lock, or run one sync without `pin_signers`. An artifact whose every output
another artifact replaced keeps a lock entry with no `materialized_path`
that records its signers, so the comparison covers it as well.

The comparison reads the bundles that the run fetched. A bundle that the
registry answers with a `5xx` status or with not found, or that the run cannot
fetch because the registry is unreachable, is unusable for that run. Its signer
is then named as removed even when the bundle still meets the requirement,
unless another fetched bundle of that signer meets it. With `pin_signers:
true`, the record is then refused and its earlier output is kept until a run
fetches the bundle again.

The lock file lies in the target, which a workspace can commit, so every party
who can push to the repository can edit it. Pinning therefore constrains a change
among the signers that the policy already accepts. A signer that the policy
does not accept is refused by the attestation check whatever the lock records.

---

## Other setups

### A filesystem registry

A sync against a filesystem registry has no registry that serves bundles, so
it reads the bundles from the layer:

- The sync computes each package digest from the files it reads, reads the
  layer's `.podium/attestations/` directory once under
  `PODIUM_ATTESTATION_MAX_BYTES` and `PODIUM_ATTESTATION_MAX_BUNDLES`, and
  requires a bundle from a signer of the artifact's own rule that lists the
  layer subject with the layer digest.
- A layer signed under a root, as `podium attest --root` signs it, needs a
  `layer_roots` entry in `~/.podium/sync.yaml` or the machine file, and
  otherwise each artifact is refused with `materialize.attestation_mismatch`
  and the constraint `layer_digest`.
- Once `~/.podium/sync.yaml` or the machine file sets `layer_roots`, every
  layer that holds an artifact that the user sources resolve to `require` must
  be listed, because the repository chooses the layer's directory name. An
  unlisted layer refuses such an artifact with the constraint
  `layer_root_unlisted`.
- Each `layer_roots` key is the layer ID that sync derives from the layer's
  directory name, as [Layer IDs](../../deployment/content/layers#layer-ids)
  describes. A key that breaks the layer ID rule makes the policy fail to load
  with `config.attestation_policy_unavailable`.

```yaml
# ~/.podium/sync.yaml
defaults:
  attestation:
    policy: require
    layer_roots:
      team-agents: agents        # filesystem-source layer ID: signed root
```

### A marketplace render

A `kind: marketplace` target, which [Publishing marketplace repositories](../../deployment/content/publishing) describes, checks author attestations under the consumer trust policy of the `podium sync` process, as a workspace sync does. A render differs from a workspace sync in these respects:

- Every record the render loads meets the well-formed rule and the request
  binding, and every record that a plugin selects meets the attestation check
  of its policy rule. A record that no plugin selects is not checked.
- A refused record fails the target before the render writes a file. The
  `publish` commands do not run, the remote keeps the tree of the last run that
  passed, and `podium sync` names the record and its code on standard error and
  exits 1. A render cannot skip a record as a workspace sync does, because the
  record would lose its published files at reconciliation.
- Under `warn` the render writes the failure on standard error and renders the
  record. The harnesses that import the repository do not see the warning.
- Two distinct IDs that render one component file, or add one named entry
  such as `mcpServers.db` to a plugin's MCP configuration, fail the target with
  `materialize.output_conflict`, whatever their modes. An emitter names a
  skill directory by the last segment of the ID, so `team/pay` and
  `finance/pay` collide in `skills/pay/`; rename one artifact or exclude one ID
  from the plugin's scope.
- The rendered tree carries no bundle or provenance file, and the render's lock
  records no attestation member.

Name the policy in the job's environment, with `PODIUM_ATTESTATION_POLICY_FILE`
and `PODIUM_ATTESTATION_POLICY=require`, from a CI secret or a file outside the
repository. The environment is a user source, so a `sync.yaml` committed to the
marketplace repository can add requirements and cannot lower the mode. Do not
set a `none` rule for the IDs that the plugins select, because under a `none`
rule a registry can place any artifact in the published tree.

---

## Reference

### Output ownership

Before it writes, the sync compares the output units of every selected record:
the files it writes whole, the directories it owns, such as the skill directory
`.claude/skills/<name>/`, and the named entries it adds to shared files, such
as `mcpServers.db` in `.mcp.json` or `[mcp_servers.db]` in `.codex/config.toml`.
Paths and names are compared in a folded form that ignores letter case, Unicode
composition, the code points HFS+ ignores, and trailing dots and spaces.

- When two IDs under different policy rules contest a unit, the ID under
  `require` keeps it and the other is skipped with `materialize.output_conflict`.
- Between two `require` rules the ID that holds the unit keeps it, and both are
  skipped when neither does.
- A contest whose stricter mode is `warn`, and a contest whose modes are both
  `none`, are written in the way the next item states for IDs under one rule.
  A `warn` contest also prints its contest warning, so such a unit carries
  both warnings. A contest of two `none` rules prints the replacement warning
  alone.
- IDs under one rule, which includes every ID of a run with no policy, contest
  nothing. The sync writes them in ascending byte order of the ID, so the ID
  that sorts last holds the unit alone: its file, its directory, or its named
  entry, which replaces the other entry whole. The sync writes one
  `materialize.output_conflict` warning per such unit that names the unit and
  the replaced IDs, the exit status does not change, and the output record
  lists the unit under the ID that sorts last alone. A replaced ID keeps the
  attestation members of its lock entries, in an entry with no
  `materialized_path` when it loses every output, so
  [pinning its signers](#pin-the-signers) still applies to it.
  [Artifacts that write one output](../../reference/cli#artifacts-that-write-one-output)
  shows the warning.
- A record that the attestation check refused still blocks its units.
- A record whose output would lie under `.podium/` or `.git` is skipped with the
  constraint `reserved_path`.

Under a consumer trust policy above `none`, `podium sync` and `podium-mcp` keep the output record `.podium/outputs.json` at each destination, which lists the output each ID wrote, and lock it through `.podium/outputs.json.lock`. An ID under `require` whose output a sync removes keeps its paths reserved, so another ID cannot take them in a later run, and `podium output release <id> --target <dir>` ends the hold. `podium init` adds the lock to `.gitignore`. In an existing workspace, add `.podium/outputs.json.lock` to `.gitignore` by hand. An output record that does not parse stops a sync under a `require` policy until it is repaired or deleted. A consumer with no policy refuses to write over output that the record lists. `PODIUM_LOCK_STALE_AFTER` sets when a lock left by a killed process is taken over, as [Configuration → Author attestation](../../reference/configuration#author-attestation) describes.

### Exit statuses

| Status | Cause |
|:--|:--|
| `0` | Every selected record passed, or failed under `warn` alone. |
| `1` | A workspace sync refused a record, or a marketplace render failed its target. |
| `2` | The policy did not load, including a `defaults.attestation` block with an unknown key or a value of another type, and a `sync.yaml` that cannot be read, does not parse, or holds a YAML anchor or alias, before any request. |

[`podium sync`](../../reference/cli#podium-sync) in the CLI reference lists the other exit statuses of a run.
