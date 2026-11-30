---
title: How Podium uses them
nav_order: 2
description: "Who signs what, who checks it, and when: the delivery path from the registry's key to each consumer, the author path from a layer's CI through registry ingest to a consumer's own check, and the Podium terms the rest of the section uses."
---

# How Podium uses them

This page maps the ideas of [Basic concepts](concepts) onto Podium. It follows the paths a signature takes, the delivery path and the author path, and states who signs, who checks, and at which step. It closes with the Podium terms that the other pages use, each defined once. The page is for every reader of the section and assumes the terms of *Basic concepts*.

---

## The signing paths

![The delivery path and the author path. On the delivery path the registry signs each record it serves with its key, and podium-mcp, podium sync, and an SDK that holds a key check the signature with the registry's public key. On the author path the layer's CI signs the digests of the layer with a signing tool, pushes the bundles to the signed branch, the registry verifies them at ingest against the layer trust policy, and the consumer verifies them again against its own policy.](../assets/diagrams/signing-paths.svg)

<!--
ASCII fallback for the diagram above (signing-paths):

Signing paths
The author path runs once per signed state. The delivery path runs on every load.

AUTHOR PATH
  LAYER REPOSITORY             SIGNED BRANCH                 REGISTRY
  +----------------------+     +------------------------+    +-------------------------------+
  | Signing workflow     |push | podium/signed          |    | At ingest                     |
  | podium attest        | ==> | the content and its    | => | verifies the bundles against  |
  | a signing tool signs |     | bundles in             |    | the layer trust policy        |
  |   them               |     | .podium/attestations/  |ingest stores links and outcomes   |
  | podium attest import |     |                        |    |...............................|
  +----------------------+     +------------------------+    | On each load                  |
                                                             | signs the served record       |
                                                             | with the registry key         |
                                                             +-------------------------------+
DELIVERY PATH                                                                |
The registry key signs every record.        record, delivery signature, links|
podium-mcp and podium sync check it,                                         v
and so does an SDK that holds a key.                         CONSUMER
                                                             +-------------------------------+
                                                             | podium-mcp, podium sync, SDK  |
                                                             | 1. checks the delivery        |
                                                             |    signature                  |
                                                             | 2. verifies the bundles       |
                                                             |    against its own            |
                                                             |    attestation policy         |
                                                             +-------------------------------+

The consumer's attestation check runs on its own machine with its own trusted signers and roots.
-->

### The delivery path

The delivery path is on by default and needs no work from authors.

1. **The registry signs.** At ingest, the registry signs the content hash of each artifact version it stores with its registry-managed Ed25519 key. Before it serves a stored version, it checks that stored signature, so a row changed in the store is refused.
2. **The registry signs each response.** For each record it serves, the registry computes a digest of the served record, the delivery hash, and signs it with the same key. The response carries both.
3. **The consumer checks.** The MCP server, `podium sync` against a server, and the SDKs recompute the delivery hash from the bytes they received, before they write or return anything. The MCP server and `podium sync` also verify the signature with the registry's public key by default, and an SDK verifies it when it holds a verification key.

The registry's operator generates the key, gives its public half to every consumer, and rotates it. [Delivery signing keys](registry/delivery-keys) covers those tasks, and [Verify deliveries](consumers/deliveries) covers the consumer side.

### The author path

The author path is set up per layer, and each step belongs to a different party.

1. **The author's CI signs.** On each push to the layer repository's main branch, a CI workflow runs `podium attest` on the commit. The command computes a digest of each artifact and of the whole layer and writes them as statement subjects. A signing tool signs the statements with Sigstore keyless signing, and `podium attest import` writes the resulting bundles into the layer's attestation directory. The workflow pushes the content with its bundles to a separate branch, `podium/signed`.
2. **The registry verifies at ingest.** The registry tracks `podium/signed`. Each time it ingests the layer, it verifies the bundles against the layer's trust policy. It checks that a trusted signer signed the layer as it is now, that the signed state is not older than the last one it accepted, and that every artifact is listed. Under `require`, a failed check refuses the whole ingest, and the registry keeps serving the versions it already holds. Under `warn`, it records the failure and stores the content.
3. **The registry serves the evidence.** The registry stores each bundle it accepted, links it to the versions it covers, and records an outcome for each version. It serves the links and the outcome with each artifact.
4. **The consumer verifies again.** A consumer with its own attestation policy fetches the linked bundles and verifies them under its own signers and trusted roots. It checks that a bundle lists the digest of the record it received. The consumer's check does not depend on the registry's, so a registry that serves other content, or that accepted a signer the consumer does not trust, is refused on the consumer's machine.

The registry operator decides what the layer requires, the layer author sets up the signing workflow, and the developer or platform engineer decides what each consumer requires. [Sign on GitHub Actions](authors/github-actions), [Layer trust policy](registry/trust-policy), and [Consumer attestation policy](consumers/attestation-policy) cover those parts.

---

## Podium terms

The other pages of the section use these terms as defined here.

**Package digest.** The digest of one artifact package. It covers the path and SHA-256 digest of every file of the package, and the `type`, `sensitivity`, `deprecated`, and `replaced_by` values its documents declare. The registry stores it with each version and serves it as `package_digest`, and `podium attest` lists it as the artifact's subject digest. The subject name is the artifact ID and its authored version, such as `finance/close-books@1.4.0`.

**Layer digest and layer subject.** The layer digest covers the list of every artifact in the layer with its package digest, every `DOMAIN.md` file, and the layer's `.layer-config` file. The layer subject is the statement subject that carries it, named `.podium/layer` for a layer at the top of its repository and `.podium/layer/<root>` for a layer under a subdirectory, such as `.podium/layer/skills`. A signed layer subject states the complete set of artifacts, so content that a party adds, removes, or changes no longer matches it.

**Attestation directory.** The directory `.podium/attestations/` at the layer root. It holds one bundle per file, and every file whose name ends in `.sigstore.json` is a bundle.

**Signer.** An entry of a policy that names whose signatures count. A certificate signer names an OIDC issuer, a certificate identity, the source repository and branch the certificate must record, and the Sigstore instance that verifies it. A key-based signer names a public key in place of all of those.

**Layer trust policy and consumer trust policy.** The layer trust policy belongs to one layer and is set by the registry operator. The registry applies it at ingest. The consumer trust policy belongs to a consumer and is set by its user or administrator. The consumer applies it to each artifact it loads, choosing a rule by the artifact's ID. The two use the same signer format and the same modes.

**Requirement and covering requirement.** A requirement lists signers and, optionally, the predicate type their statements carry. An artifact meets a requirement when a bundle from one of its signers lists the artifact's package digest. A layer trust policy can hold several requirements, such as a build signer and a scanner. The covering requirement is the one whose signers sign the layer subject. A policy with one requirement uses it as the covering requirement. A requirement can be optional: the registry verifies and links its bundles, and an artifact it does not cover fails nothing.

**Attestation mark.** The time of the newest signed layer state the registry has accepted for a layer. The mark only moves forward, so a replay of an older signed state is refused.

**Layer step and artifact step.** The parts of the check the registry runs at each ingest. The layer step checks the layer as a whole: a signer of the covering requirement signed the layer subject with the current layer digest, the signed state is not older than the attestation mark, and every artifact is listed. The artifact step then checks each artifact against the other requirements. A cycle passes the layer step when every check of the layer step holds.

**Attestation record.** The members of a layer that report the last ingest check: `attestation_status`, `attestation_details`, `attestation_mark`, `attested_commit`, `attestation_dropped`, and `attestation_checked_at`. `podium layer show` prints them.

**Link.** The registry's record that a stored bundle covers a version, kept per predicate type and signer. A link is `verified` when the bundle met the layer trust policy, and `unverified` when it is stored for consumers without meeting it.

**Outcome.** The registry's verdict on one version: `verified` when the version met every requirement that is not optional, `failed` with the reason when it did not, and `not_evaluated` when no check ran, as for a layer under `none`.
