---
title: Tenant trust floor
nav_order: 4
description: "Set a minimum that the trust policy of every layer of a tenant meets: the floor's mode, required types, and admissible signers, where a single-tenant and a multi-tenant registry keep it, how a signer matches an entry, and what happens to layers that a raised floor makes invalid."
---

# Tenant trust floor

This page is for the operator who sets the minimum that every layer of a tenant meets, including the layers that tenant members register for themselves. On a multi-tenant registry that is the instance operator, and on a single-tenant registry it is the operator of the deployment. When it is finished, no layer of the tenant can serve unsigned hooks, or choose its own signer, below the floor. The page assumes the terms of [How Podium uses them](../in-podium) and the policy members of [Layer trust policy](trust-policy).

---

## What a floor sets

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

### Check that it worked

The response of the tenant update lists in `invalid_layers` each layer of the tenant that the new floor makes invalid, with the rule it breaks. On a single-tenant registry, each start logs such a layer. `podium layer show <id>` of such a layer shows the status `ingest.attestation_policy_invalid` after its next cycle.

---

## Layers that a raised floor makes invalid

A layer that already exists when the floor is raised keeps its policy, and nothing is refused at once:

- Each of its ingest cycles is refused with `ingest.attestation_policy_invalid` and the constraint `below_floor`, `missing_required_type`, or `signer_outside_floor`.
- Its `verified` versions are served as `failed` with that code until the policy meets the floor.
- Each start logs it. A declared layer that only the floor makes invalid does not refuse the start.

Update each such layer's policy with `podium layer update` until it meets the floor. A registration, and an update that carries a trust member, whose policy does not meet the floor is refused with `registry.invalid_argument`, and the message names the rule.

---

## Details

### How a signer matches an entry

An entry has an `issuer` and optionally an `instance`, a `source_repository_owner` or a `source_repository_owner_id`, a `source_repository_ref`, and an `identity`. A layer's signer matches an entry when all of the following hold:

- The issuers are equal.
- The instances are equal. An entry with no `instance` admits only signers of `public-good`.
- The signer names each member the entry names: the owner, or a `source_repository` directly under the owner, so `https://github.com/acme-tools/x` does not match the owner `https://github.com/acme`; the same owner identifier; the same ref; and the same identity.

A signer with `any_source` matches no entry that names an owner, an owner identifier, or an identity, and one with `any_ref` matches no entry that names a ref. A [derived source binding](trust-policy#derived-source-binding) names the repository and no owner identifier, so it matches an entry that names the owner and not one that names the owner identifier; such a signer names `--trust-source-owner-id`. An entry names an issuer, so it matches no [key-based signer](trust-policy#key-based-signers), and a layer under a floor with a signer list cannot name one.

An entry with an owner and no ref admits any branch of any repository of that owner. An entry with no owner and no owner identifier admits the repositories of every owner: an entry that names only the identity of a public reusable signing workflow admits a signer bound to any repository that calls that workflow. Name the owner or the owner identifier and the ref in each entry, and the identity of a shared signing workflow where the tenant has one.

### Floors the registry refuses

A floor that does not parse, holds a member of another name, names a mode other than `none`, `warn`, or `require`, an unknown or repeated type, required types under a mode below `warn`, an entry with no issuer or with both owner members, or an instance that `sigstore.instances` does not configure, refuses the start with `config.invalid_layer_trust`, and through the tenant endpoint it is refused with `registry.invalid_argument`.

A stored floor that breaks one of these rules, such as a tenant row edited by hand, counts as a floor the registry cannot read: the cycles of the tenant's layers fail, and loads of their verified versions answer `registry.unavailable`, until the floor is repaired.

A change of a tenant's floor re-evaluates the links of every layer of the tenant, as [Re-evaluation after a policy change](ingest#re-evaluation-after-a-policy-change) describes.
