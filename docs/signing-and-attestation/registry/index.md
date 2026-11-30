---
title: For registry operators
nav_order: 5
description: Pages for the operator of a Podium registry who manages the delivery signing key, sets the trust policy of each layer, reads the result of ingest verification, and sets a tenant trust floor.
---

# For registry operators

These pages are for the operator of a registry. They cover the registry's own signing key, which signs every delivery, and the trust policy that decides which author attestations a layer needs before its content is ingested. Read [Basic concepts](../concepts) and [How Podium uses them](../in-podium) first.

| Page | What it covers |
|:--|:--|
| [Delivery signing keys](delivery-keys) | Generating, distributing, backing up, and rotating the key that signs every delivery, and re-signing stored rows. |
| [Layer trust policy](trust-policy) | Requiring author attestations on a layer: signers, several requirements, required types, and key-based signers. |
| [Ingest verification](ingest) | What each ingest checks, the attestation record, recovering from a refusal, and the links and outcomes the registry serves. |
| [Tenant trust floor](tenant-floor) | A minimum that the trust policy of every layer of a tenant meets. |
