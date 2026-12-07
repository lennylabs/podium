---
title: Registry operators
nav_order: 5
description: Lists the pages for managing the delivery signing key, setting the trust policy of each layer, reading the result of ingest verification, and setting a tenant trust floor.
---

# Registry operators

These pages cover the registry's own signing key, which signs every delivery, and the trust policy that sets which author attestations a layer needs before its content is ingested. Read [Signing concepts](../concepts) and [Signing paths and terms](../in-podium) first.

| Page | What it covers |
|:--|:--|
| [Delivery signing keys](delivery-keys) | Generating, distributing, backing up, and rotating the key that signs every delivery, and re-signing stored rows. |
| [Layer trust policy](trust-policy) | Requiring author attestations on a layer: signers, several requirements, required types, and key-based signers. |
| [Ingest verification](ingest) | What each ingest checks, the attestation record, recovering from a refusal, and the links and outcomes the registry serves. |
| [Tenant trust floor](tenant-floor) | A minimum that the trust policy of every layer of a tenant meets. |
