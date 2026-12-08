---
title: Tenant trust floor
nav_order: 4
description: "Describes the tenant trust floor, a minimum for the trust policy of every layer of a tenant, where the registry keeps it, its effect on existing layers, and how a tenant admin reads it."
---

# Tenant trust floor

A tenant trust floor is a minimum that the trust policy of every layer of a tenant meets, including the layers that tenant members register for themselves, and the instance operator of a multi-tenant registry or the operator of a single-tenant deployment sets it. The page assumes the terms of [Signing paths and terms](../in-podium) and the policy members of [Layer trust policy](trust-policy).

---

## Parts of a floor

A floor has these parts:

| Part | Meaning |
|:--|:--|
| mode | `none`, `warn`, `require`, or empty. A layer's resolved mode is not below it, and an empty `trust_mode` resolves to at least it. |
| required types | Artifact types every layer lists in its `trust_require_types`. A floor that lists a type sets the mode `warn` or `require`, because a layer under `none` verifies nothing and its list enforces nothing. |
| signers | Admissible signer entries. When the list is not empty, every signer of every requirement of a layer matches an entry. |

A floor with the mode `warn` or `require` and the required type `hook` keeps a tenant member from registering a layer that serves unsigned hooks, and a signer list keeps the member from choosing the signer of those hooks.

---

## Set the floor

### On a single-tenant registry

The floor of a single-tenant registry is a deployment setting: the `registry.yaml` key `trust_floor`, or the JSON file that [`PODIUM_LAYER_TRUST_FLOOR_FILE`](../../reference/configuration#layers) names, each an object with the members `mode`, `require_types`, and `signers`. The variable takes precedence, and the registry reads the setting at each start:

```yaml
registry:
  trust_floor:
    mode: warn
    require_types: [hook, mcp-server]
    signers:
      - issuer: https://token.actions.githubusercontent.com
        source_repository_owner: https://github.com/acme
        source_repository_ref: refs/heads/main
```

### On a multi-tenant registry

On a multi-tenant registry the floor is part of the tenant object, in the members `trust_floor_mode`, `trust_floor_require_types`, and `trust_floor_signers`, which only the instance operator sets through [`PATCH /v1/admin/tenants/{id}`](../../reference/http-api#tenant-management). The per-tenant `admin` role cannot change it:

```json
{
  "trust_floor_mode": "require",
  "trust_floor_require_types": ["hook"],
  "trust_floor_signers": [
    {
      "issuer": "https://token.actions.githubusercontent.com",
      "source_repository_owner_id": "7890",
      "source_repository_ref": "refs/heads/main"
    }
  ]
}
```

A multi-tenant registry refuses to start when `trust_floor` or `PODIUM_LAYER_TRUST_FLOOR_FILE` is set.

### Confirm the setup

The response of the tenant update lists in `invalid_layers` each layer of the tenant whose trust policy is invalid under the new floor, with the rule it breaks, including a layer whose policy is invalid for a reason other than the floor. Each start logs each layer whose policy the floor makes invalid, with every reason. [Read the floor](#read-the-floor) lists, at any time, the layers whose policy the floor makes invalid, and it leaves out a layer that is invalid only under another rule. `podium layer show <id>` of such a layer shows the status `ingest.attestation_policy_invalid` after its next cycle, with a next step that names the floor condition the policy breaks, and a refused `podium layer reingest` suggests updating the policy until it meets the floor.

---

## Layers invalidated by a raised floor

A layer that already exists when the floor is raised keeps its policy, and nothing is refused at once:

- Each of its ingest cycles is refused with `ingest.attestation_policy_invalid` and the constraint `below_floor`, `missing_required_type`, or `signer_outside_floor`.
- Its `verified` versions are served as `failed` with that code until the policy meets the floor.
- Each start logs it. A declared layer whose policy breaks no policy rule and that the floor makes invalid does not refuse the start.

A floor also raises the mode of a layer whose `trust_mode` is empty, when the floor's mode is `warn` or `require` and `PODIUM_LAYER_TRUST_DEFAULT` is `none`. Such a layer is then checked by the rules of a mode above `none`, and the floor makes its policy invalid when it has no requirement (`no_requirements`), when a certificate signer names a Sigstore instance the registry does not configure (`unknown_instance`), or when it breaks another policy rule (`policy_rule`).

Update each such layer's policy with `podium layer update` until it meets the floor. A registration, and an update that carries a trust member, whose policy does not meet the floor is refused with `registry.invalid_argument`, and the message names the floor condition. A layer declared in `registry.yaml` takes its policy from its declaration, so change the declaration and restart the registry.

---

## Read the floor

A tenant admin reads the floor of the tenant, and the layers whose policy it makes invalid, with [`GET /v1/layers/trust_floor`](../../reference/http-api#read-the-trust-floor). The read changes nothing, and only the operator sets the floor. On a registry with no identity provider configured every caller reads it, and on a registry in public mode a request that carries `X-Podium-Operator-Token` reads it. Every other caller, including the owner of a user-defined layer, is refused with `403 auth.forbidden`. A credential that fails verification is refused with its own error code, and a verified organization that names no provisioned tenant is refused with `auth.tenant_unknown`.

```json
{
  "source": "deployment",
  "trust_floor_mode": "warn",
  "trust_floor_require_types": ["hook"],
  "trust_floor_signers": null,
  "layers_invalid_under_floor": [
    {"id": "org-defaults", "declared": true, "reasons": [
      {"constraint": "below_floor", "trust_mode": "none"},
      {"constraint": "missing_required_type", "type": "hook"}
    ]},
    {"id": "team-tools", "declared": false, "reasons": [
      {"constraint": "no_requirements"},
      {"constraint": "missing_required_type", "type": "hook"}
    ]}
  ]
}
```

- `source` is `deployment` on a single-tenant registry, whose floor is changed in the file `PODIUM_LAYER_TRUST_FLOOR_FILE` names or in the `trust_floor` key, and `tenant` on a multi-tenant registry, whose floor the operator changes with `PATCH /v1/admin/tenants/{id}`.
- The floor members use the names and reporting rules of the tenant object: a tenant with no floor reads as the mode `""` and both lists `null`, with `layers_invalid_under_floor` as `[]`.
- Each listed layer carries every case its policy breaks, in the order an ingest cycle checks them, so for a layer that only the floor makes invalid the first reason is the constraint its next cycle is refused with. `declared` is `true` for a layer whose policy is set in `registry.yaml`.
- The read evaluates the stored policies against the floor in force now, so it lists a layer before any cycle of it runs. It does not list a layer whose policy is invalid only under another rule, such as a `trust_mode` the registry cannot read; the layer's attestation record reports those.

### In the web UI

The web UI's navigation carries a **Trust** entry for a reader that the read admits, which is the reader whose session posture reports `layer_capabilities.manage_any_layer` as `true`. The entry opens the page titled **Trust** at `#/admin/trust`, which makes the same read with the reader's identity. Every other reader sees no entry, and a reader that opens the address directly sees the refusal.

The page is read-only:

- It shows the floor's mode, its required types, and each signer entry with the members it names. A floor with an empty mode and empty lists reads "The tenant sets no floor.", and an empty mode beside a list that is not empty reads "The floor sets no minimum mode."
- It links to the documentation of how an operator changes the floor for the `source` the read reports: [On a multi-tenant registry](#on-a-multi-tenant-registry) for `tenant`, and [On a single-tenant registry](#on-a-single-tenant-registry) for `deployment`. It offers no control that changes the floor.
- It lists each layer of `layers_invalid_under_floor` in the order of the response. Each reason is a sentence followed by its constraint, such as "Mode none is below the floor's warn." followed by `below_floor`. Requirement and signer positions count from zero, as `podium layer show` counts them.
- A layer whose `declared` is `false` carries an **Update policy** control where the reader may change that layer's trust policy, by the rule of the edit dialog's Trust section. The control opens the layer panel's edit dialog over the page, and the page reads the floor again after the update.
- A layer whose `declared` is `true` carries no control. The page states that its policy is changed in its declaration in `registry.yaml`, which the registry applies at its next start.
- For a layer that `--layer-path` or `PODIUM_LAYER_PATH` bootstraps, the page also states that each start gives the layer the requirements of `PODIUM_LAYER_TRUST_REQUIREMENTS_FILE` again where that variable is set, so a durable change of its requirements is made in that file.
- A refused or failed read is stated as a sentence followed by its code where the response carries an error envelope, and the page then shows no floor and no layer.

---

## Reference

### Signer matching

An entry has an `issuer` and optionally an `instance`, a `source_repository_owner` or a `source_repository_owner_id`, a `source_repository_ref`, and an `identity`. A layer's signer matches an entry when all of the following hold:

- The issuers are equal.
- The instances are equal. An entry with no `instance` admits only signers of `public-good`.
- The signer names each member the entry names: the owner, or a `source_repository` directly under the owner, so `https://github.com/acme-tools/x` does not match the owner `https://github.com/acme`; the same owner identifier; the same ref; and the same identity.

A signer with `any_source` matches no entry that names an owner, an owner identifier, or an identity, and one with `any_ref` matches no entry that names a ref. A [derived source binding](trust-policy#derived-source-binding) names the repository and no owner identifier, so it matches an entry that names the owner and not one that names the owner identifier; such a signer names `--trust-source-owner-id`. An entry names an issuer, so it matches no [key-based signer](trust-policy#key-based-signers), and a layer under a floor with a signer list cannot name one.

An entry with an owner and no ref admits any branch of any repository of that owner. An entry with no owner and no owner identifier admits the repositories of every owner: an entry that names only the identity of a public reusable signing workflow admits a signer bound to any repository that calls that workflow. Name the owner or the owner identifier and the ref in each entry, and the identity of a shared signing workflow where the tenant has one.

### Refused floors

A floor that does not parse, holds a member of another name, names a mode other than `none`, `warn`, or `require`, an unknown or repeated type, required types under a mode below `warn`, an entry with no issuer or with both owner members, or an instance that `sigstore.instances` does not configure, refuses the start with `config.invalid_layer_trust`, and through the tenant endpoint it is refused with `registry.invalid_argument`.

A stored floor that breaks one of these rules, such as a tenant row edited by hand or a floor that names an instance removed from `sigstore.instances` after the floor was set, counts as a floor the registry cannot read. Until the floor is repaired, the cycles of the tenant's layers fail, and loads of their verified versions, layer registrations, trust updates, and the [floor read](#read-the-floor) answer `registry.unavailable`.

A registry start re-evaluates every stored layer of every tenant, so a start stops with an error that names the tenant and the rule when a tenant that holds such a floor has a stored layer, whatever the layer's trust mode. A start with `--layer-path` also stops when the `default` tenant holds such a floor. A tenant with such a floor and no stored layer stops no start, and the start logs a warning that names it. To recover from a removed instance, add the instance back to `sigstore.instances`, start the registry, repair the floor with `PATCH /v1/admin/tenants/{id}`, and then remove the instance.

A change of a tenant's floor re-evaluates the links of every layer of the tenant, as [Re-evaluation after a policy change](ingest#re-evaluation-after-a-policy-change) describes.
