---
title: Signing and attestation
nav_order: 6
description: "What the registry's delivery signatures and a layer's author attestations each protect, and which page each reader starts from: layer authors, registry operators, and the developers and platform engineers who configure consumers."
actions:
  - label: Basic concepts
    href: concepts
  - label: Sign a layer and require it
    href: tutorial
---

# Signing and attestation

This section covers the kinds of signature that protect what an agent receives from a Podium registry. The registry's **delivery signature** shows that a record came from the registry unchanged. An **author attestation** shows that a signer the deployment trusts, such as a layer repository's CI workflow, signed the exact content. The section is for layer authors, registry operators, and the developers and platform engineers who configure the MCP server, `podium sync`, and the SDKs. It explains what each signature protects, how to set each one up, and what each refusal means.

---

## What each signature protects

The registry signs every record it serves with its own Ed25519 key, and signing is on by default. A consumer that verifies the signature knows that the record came from a registry that holds the key, and that nothing between the registry and the consumer changed it: no proxy, cache, or network path. The delivery signature says nothing about who wrote the content. A party that can push to a layer's tracked Git ref, write a local layer's directory, or change the registry's store can change what the registry serves, and the registry signs the changed record like any other.

An author attestation closes that gap for the layers that use one. The layer repository's CI computes a digest of each artifact and of the whole layer, and signs those digests. The registry verifies the signatures each time it ingests the layer, against the layer's trust policy, and can refuse content that no trusted signer signed, including an older signed state that a party replays. A consumer can verify the same signatures again under its own policy on its own machine, so it does not depend on the registry for the question of who signed the content.

| Threat | Delivery signature | Author attestation |
|:--|:--|:--|
| A proxy, cache, or other party between the registry and the consumer changes a record | Refused by a consumer that verifies the signature | Refused by a consumer that checks attestations |
| A party who can push to the branch the registry tracks, or write a local layer's directory, changes content without the signing workflow | Signed and served | Refused at ingest under `require` |
| A party replays an older signed state of the layer | Signed and served | Refused at ingest under `require` |
| A party who controls the registry serves content of its own | Signed and served | Refused by a consumer that checks attestations |

Neither signature judges the content. A signature states who signed the digests, and a trusted signer can sign content that is wrong or unsafe. A deployment that wants a review or a scan before content counts adds a second signer, such as a scanner that signs only a passing result, as [Several requirements](registry/trust-policy#several-requirements) describes.

---

## Where to start

Read [Basic concepts](concepts) and [How Podium uses them](in-podium) first. They define the terms that every other page of the section uses. Then read the pages for the reader's role.

| Role | Pages |
|:--|:--|
| First-time adopter | [Sign a layer and require it](tutorial), a walkthrough from a new signing workflow to a consumer that checks the signatures |
| Layer author | [Sign on GitHub Actions](authors/github-actions) and [Sign in other environments](authors/other-environments) |
| Registry operator | [Delivery signing keys](registry/delivery-keys), [Layer trust policy](registry/trust-policy), and [Ingest verification](registry/ingest) |
| Instance operator of a multi-tenant registry, or the operator of a single-tenant one | [Tenant trust floor](registry/tenant-floor) |
| Developer or platform engineer | [Verify deliveries](consumers/deliveries), [Consumer attestation policy](consumers/attestation-policy), [Attestation in `podium sync`](consumers/podium-sync), and [Verification in the SDKs](consumers/sdks) |
| Anyone with a refusal | [Troubleshooting](troubleshooting) |

The [CLI](../reference/cli), [HTTP API](../reference/http-api), [configuration](../reference/configuration), [error code](../reference/error-codes), and [audit event](../reference/audit-events) references list every flag, member, setting, code, and event that these pages mention. [Attestation subjects predicate](subjects/v1) defines the predicate type that `podium attest` writes, for authors of signing tools.
