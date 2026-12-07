---
title: Consumers
nav_order: 6
description: Lists the pages that configure podium-mcp, podium sync, and the SDKs to check the registry's delivery signature and the authors' attestations.
---

# Consumers

These pages configure the consumers of a registry, which are the MCP server `podium-mcp`, `podium sync`, and the language SDKs. Read [Concepts](../concepts) and [Signing paths and terms](../in-podium) first.

`podium-mcp` and `podium sync` against a server check the registry's delivery signature by default, and an SDK checks it when it holds a verification key. Each consumer checks author attestations under a policy of its own.

| Page | What it covers |
|:--|:--|
| [Verify deliveries](deliveries) | The delivery signature, the verification key set, and the stale `latest` protection of the MCP server. |
| [Consumer attestation policy](attestation-policy) | The policy file that every consumer reads, its sources, and the trusted roots. |
| [Attestation in `podium sync`](podium-sync) | What `podium sync` and a marketplace render refuse, what the lock records, and `podium verify`. |
| [Verification in the SDKs](sdks) | Signature and attestation checks in the Python and TypeScript SDKs. |
