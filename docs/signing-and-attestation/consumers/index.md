---
title: For consumers
nav_order: 6
description: Pages for the developers and platform engineers who configure podium-mcp, podium sync, and the SDKs to check the registry's delivery signature and the authors' attestations.
---

# For consumers

These pages are for the developers and platform engineers who configure the consumers of a registry: the MCP server `podium-mcp`, `podium sync`, and the language SDKs. `podium-mcp` and `podium sync` check the registry's delivery signature by default, and an SDK checks it when it holds a verification key. Each consumer checks author attestations under a policy of its own. Read [Basic concepts](../concepts) and [How Podium uses them](../in-podium) first.

| Page | What it covers |
|:--|:--|
| [Verify deliveries](deliveries) | The delivery signature, the verification key set, and the stale `latest` protection of the MCP server. |
| [Consumer attestation policy](attestation-policy) | The policy file that every consumer reads, its sources, and the trusted roots. |
| [Attestation in `podium sync`](podium-sync) | What `podium sync` and a marketplace render refuse, what the lock records, and `podium verify`. |
| [Verification in the SDKs](sdks) | How the Python and TypeScript SDKs check signatures and attestations. |
