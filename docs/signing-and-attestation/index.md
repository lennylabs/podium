---
title: Signing and attestation
nav_order: 6
description: "Describes the registry's delivery signature and the author attestations of a layer, the threats each one protects against, and the pages that each reader role starts from."
actions:
  - label: Concepts
    href: concepts
  - label: Sign a layer and require it
    href: tutorial
---

# Signing and attestation

This section covers the signatures that protect what an agent receives from a Podium registry. The registry's **delivery signature** shows that a record came from the registry unchanged, and an **author attestation** shows that a signer the deployment trusts, such as a layer repository's CI workflow, signed the exact content.

---

## Threat coverage

The registry signs every record it serves with its own key, an Ed25519 key or an ML-DSA-87 key, and signing is on by default. A consumer that verifies the signature confirms that the record came from a registry that holds the key, and that nothing between the registry and the consumer, such as a proxy, a cache, or a network path, changed it. The delivery signature does not identify who wrote the content. A party that can push to a layer's tracked Git ref, write a local layer's directory, or change the registry's store can change what the registry serves, and the registry signs the changed record.

A layer that uses author attestation is signed in its repository's CI, which computes a digest of each artifact and of the whole layer and signs those digests. Each time the registry ingests the layer, it verifies the signatures against the layer's trust policy, and it can refuse content that no trusted signer signed, including an older signed state that a party replays. A consumer can verify the same signatures again locally under its own policy, so its check of the signer does not depend on the registry.

| Threat | Delivery signature | Author attestation |
|:--|:--|:--|
| A proxy, cache, or other party between the registry and the consumer changes a record | Refused by a consumer that verifies the signature | Refused by a consumer that checks attestations |
| A party who can push to the branch the registry tracks, or write a local layer's directory, changes content without the signing workflow | Signed and served | Refused at ingest under `require` |
| A party replays an older signed state of the layer | Signed and served | Refused at ingest under `require` |
| A party who controls the registry serves content of its own | Signed and served | Refused by a consumer that checks attestations |

A signature identifies who signed the digests. It does not assess the content, and a trusted signer can sign content that is wrong or unsafe. A deployment that requires a review or a scan before content is accepted adds a second signer, such as a scanner that signs only a passing result, as [Several requirements](registry/trust-policy#several-requirements) describes.

---

## Pages by role

Read [Concepts](concepts) and [Signing paths and terms](in-podium) first, because the other pages of the section use the terms they define. Then read the pages listed for the role.

| Role | Pages |
|:--|:--|
| First-time adopter | [Sign a layer and require it](tutorial), a walkthrough from a new signing workflow to a consumer that checks the signatures |
| Layer author | [Sign on GitHub Actions](authors/github-actions) and [Sign in other environments](authors/other-environments) |
| Registry operator | [Delivery signing keys](registry/delivery-keys), [Layer trust policy](registry/trust-policy), and [Ingest verification](registry/ingest) |
| Instance operator of a multi-tenant registry, or the operator of a single-tenant one | [Tenant trust floor](registry/tenant-floor) |
| Developer or platform engineer | [Verify deliveries](consumers/deliveries), [Consumer attestation policy](consumers/attestation-policy), [Attestation in `podium sync`](consumers/podium-sync), and [Verification in the SDKs](consumers/sdks) |
| Anyone with a refusal | [Troubleshooting](troubleshooting) |

The [CLI](../reference/cli), [HTTP API](../reference/http-api), [configuration](../reference/configuration), [error code](../reference/error-codes), and [audit event](../reference/audit-events) references list every flag, member, setting, code, and event that these pages mention. [Attestation subjects predicate](subjects/v1) defines the predicate type that `podium attest` writes, for authors of signing tools.
