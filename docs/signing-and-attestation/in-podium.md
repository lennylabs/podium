---
title: Signing paths and terms
nav_order: 2
description: "Describes the delivery path and the author path that Podium signatures follow, the party that signs or checks at each step, and the Podium terms the other pages use."
---

# Signing paths and terms

Podium signatures follow the delivery path and the author path, and the Podium terms that the other pages of the section use are defined at the end of this page. Read [Concepts](concepts) first.

---

## The signing paths

![The delivery path and the author path. On the delivery path the registry signs each record it serves with its key, and podium-mcp, podium sync, and an SDK that holds a key check the signature with the registry's public key. On the author path the layer's CI signs the digests of the layer with a signing tool, pushes the bundles to the signed branch, the registry verifies them at ingest against the layer trust policy, and the consumer verifies them again against its own policy.](../assets/diagrams/signing-paths.svg)

<!--
ASCII fallback for the diagram above (signing-paths):

Signing paths
The author path runs once per signed state. The delivery path runs on every load.

AUTHOR PATH
  LAYER REPOSITORY                   SIGNED BRANCH                  REGISTRY
  +---------------------------+      +-----------------------+      +-------------------------------+
  | Signing workflow          | push | podium/signed         |ingest| At ingest                     |
  | podium attest             | ===> | the content and its   | ===> | verifies the bundles against  |
  | a signing tool signs them |      | bundles in            |      | the layer trust policy        |
  | podium attest import      |      | .podium/attestations/ |      | stores links and outcomes     |
  +---------------------------+      +-----------------------+      | . . . . . . . . . . . . . . . |
                                                                    | On each load                  |
                                                                    | signs the served record       |
                                                                    | with the registry key         |
                                                                    +-------------------------------+
DELIVERY PATH                                                                       |
The registry key signs every record.              record, delivery signature, links |
podium-mcp and podium sync check it,                                                v
and so does an SDK that holds a key.                                CONSUMER
                                                                    +----------------------------------+
                                                                    | podium-mcp, podium sync, SDK     |
                                                                    | 1. checks the delivery signature |
                                                                    | 2. verifies the bundles against  |
                                                                    |    its own attestation policy    |
                                                                    +----------------------------------+

The consumer's attestation check runs on its own machine with its own trusted signers and roots.
-->

### The delivery path

The delivery path is on by default and requires no setup from authors.

1. At ingest, the registry signs each artifact version it stores with its registry-managed key, an Ed25519 key or an ML-DSA-87 key. An Ed25519 key signs the version's SHA-256 content hash, and an ML-DSA-87 key its SHA-384 content digest. Before it serves a stored version, it checks that stored signature, so a row changed in the store is refused.
2. For each record it serves, the registry computes a digest of the served record, called the delivery hash, and signs it with the same key. The response carries the delivery hash and the delivery signature. A registry whose key is ML-DSA-87 serves delivery record version 4, which carries an ML-DSA-87 signature, and one whose key is Ed25519 serves version 3.
3. The MCP server, `podium sync` against a server, and the SDKs recompute the delivery hash from the bytes they received, before they write or return anything. The MCP server and `podium sync` also verify the signature with the registry's public key by default, and an SDK verifies it when it holds a verification key.

The registry's operator generates the key, distributes its public key to every consumer, and rotates it. [Delivery signing keys](registry/delivery-keys) covers those tasks, and [Verify deliveries](consumers/deliveries) covers the consumer side.

### The author path

The author path is set up per layer, and its steps run in the layer repository's CI, in the registry, and in the consumer.

1. On each push to the layer repository's main branch, a CI workflow runs `podium attest` on the commit. The command computes a digest of each artifact and of the whole layer and writes them as statement subjects. A signing tool signs the statements with Sigstore keyless signing, and `podium attest import` writes the resulting bundles into the layer's attestation directory. The workflow pushes the content with its bundles to a separate branch, `podium/signed`.
2. The registry tracks `podium/signed`. Each time it ingests the layer, it verifies the bundles against the layer's trust policy. It checks that a trusted signer signed the layer as it is now, that the signed state is not older than the last one it accepted, and that every artifact is listed. Under `require`, a failed check refuses the whole ingest, and the registry keeps serving the versions it already holds. Under `warn`, it records the failure and stores the content, apart from an artifact of a type that `trust_require_types` lists, which it withholds. A trust policy that is invalid refuses the ingest in both modes.
3. The registry stores each bundle it accepted, links it to the versions it covers, and records an outcome for each version. It serves the links and the outcome with each artifact.
4. A consumer with its own attestation policy fetches the linked bundles and verifies them under its own signers and trusted roots. It checks that a bundle lists the digest of the record it received. The consumer's check is independent of the registry's check, so the consumer refuses the content when the registry serves other content or accepted a signer that the consumer does not trust.

The registry operator sets what the layer requires, the layer author sets up the signing workflow, and the developer or platform engineer sets what each consumer requires. [Sign on GitHub Actions](authors/github-actions), [Layer trust policy](registry/trust-policy), and [Consumer attestation policy](consumers/attestation-policy) cover those parts.

---

## Podium terms

The other pages of the section use these terms as defined here.

**Package digest.** The package digest is the digest of one artifact package. It covers the path and SHA-256 digest of every file of the package, and the `type`, `sensitivity`, `deprecated`, and `replaced_by` values its documents declare. The registry stores it with each version and serves it as `package_digest`, and `podium attest` lists it as the artifact's subject digest. The package digest and the layer digest each have a SHA-384 form over the same values, written `sha384:` followed by 96 hexadecimal digits. A statement that `podium attest` writes lists both forms, in the subject's `sha256` and `sha384` members, and a verifier compares each member a subject carries, so a subject with a `sha256` member alone still matches. The subject name is the artifact ID and its authored version, such as `finance/close-books@1.4.0`.

**Layer digest and layer subject.** The layer digest covers the list of every artifact in the layer with its package digest, every `DOMAIN.md` file, and the layer's `.layer-config` file. The layer subject is the statement subject that carries it, named `.podium/layer` for a layer at the top of its repository and `.podium/layer/<root>` for a layer under a subdirectory, such as `.podium/layer/skills`. A signed layer subject states the complete set of artifacts, so content that a party adds, removes, or changes no longer matches it.

**Attestation directory.** The attestation directory is `.podium/attestations/` at the layer root. It holds one bundle per file, and every file whose name ends in `.sigstore.json` is a bundle.

**Signer.** A signer is an entry of a policy that names whose signatures count. A certificate signer names an OIDC issuer, a certificate identity, the source repository and branch the certificate must record, and the Sigstore instance that verifies it. A key-based signer names a public key in place of all of those.

**Layer trust policy and consumer trust policy.** The layer trust policy belongs to one layer and is set by the registry operator. The registry applies it at ingest. The consumer trust policy belongs to a consumer and is set by its user or administrator. The consumer applies it to each artifact it loads, choosing a rule by the artifact's ID. The two use the same signer format and the same modes.

**Requirement and covering requirement.** A requirement lists signers and, optionally, the predicate type their statements carry. An artifact meets a requirement when a bundle from one of its signers lists the artifact's package digest. A layer trust policy can hold several requirements, such as a build signer and a scanner. The covering requirement is the one whose signers sign the layer subject. A policy with one requirement uses it as the covering requirement. A requirement can be optional: the registry verifies and links its bundles, and an artifact that it does not cover does not fail.

**Attestation mark.** The attestation mark is the time of the newest signed layer state that the registry has accepted for a layer. Ingest only moves the mark forward, so a replay of an older signed state is refused until an operator resets the mark.

**Layer step and artifact step.** The layer step and the artifact step are the parts of the check that the registry runs at each ingest. The layer step checks the layer as a whole: a signer of the covering requirement signed the layer subject with the current layer digest, the signed state is not older than the attestation mark, and every artifact is listed. The artifact step then checks each artifact against the other requirements. A cycle passes the layer step when every check of the layer step holds.

**Attestation record.** The attestation record is the set of layer members that report the last ingest check: `attestation_status`, `attestation_details`, `attestation_mark`, `attested_commit`, `attestation_dropped`, and `attestation_checked_at`. `podium layer show` prints them.

**Link.** A link is the registry's record that a stored bundle covers a version, kept per predicate type and signer. A link is `verified` when the bundle met the layer trust policy, and `unverified` when it is stored for consumers without meeting it.

**Outcome.** The outcome is the registry's result for one version: `verified` when the version met every requirement that is not optional, `failed` with the reason when it did not, and `not_evaluated` when no check ran, as for a layer under `none`.
