---
title: Concepts
nav_order: 1
description: "Defines the general terms of signing and attestation that the other pages use, from digests and keyless signing to Sigstore, bundles, and policy modes, without Podium settings."
---

# Concepts

The terms below are general to signing and attestation and name no Podium setting, and each one lists what it proves and what it does not prove. [Signing paths and terms](in-podium) applies them to the registry and its consumers.

---

## Digest

A digest is a short fixed-length value computed from some bytes by a hash function. Podium writes most digests with SHA-256, as `sha256:` followed by 64 hexadecimal digits, and writes the content digests and the delivery hash of a version 3 delivery record with SHA-384, as `sha384:` followed by 96 hexadecimal digits. The package and layer digests that attestations list have both forms, and a statement that `podium attest` writes carries both:

```text
sha256:9f2c4b0e…e1
```

- **Proves:** two byte sequences with the same digest are, for any practical purpose, the same bytes. A digest of a list of file names and file digests stands for every one of those files.
- **Does not prove:** who produced the bytes. Anyone can compute a digest of anything, so a digest alone shows only that the bytes did not change since someone computed it.

## Signature

A signature is a value that a private key computes over some bytes, usually over their digest. Anyone who holds the matching public key can check that the private key signed exactly those bytes.

- **Proves:** a holder of the private key signed these bytes, and the bytes have not changed since.
- **Does not prove:** who holds the key, whether the key was stolen, or whether the signed content is correct. The verifier learns which public key to trust from a source other than the signature.

## Key pairs and keyless signing

With a **key pair**, the signer keeps a long-lived private key and distributes the public key to every verifier ahead of time. The signer protects the private key, rotates it, and tells verifiers when a key is retired. A verifier trusts whatever the key signs for as long as it lists the key.

With **keyless signing**, the signer holds no long-lived key. For each signing run it creates a key pair, proves its identity to a certificate authority, and receives a short-lived certificate that binds the public key to that identity. It signs, and then discards the private key. A verifier trusts the identity that the certificate names, where with a key pair it trusts the key.

- **Proves:** with a key pair, that the key holder signed. With keyless signing, that a party who could prove the identity in the certificate signed, at a time when the certificate was valid.
- **Does not prove:** with a key pair, when the signature was made, because a key carries no clock. With keyless signing, anything about the identity provider's own security.

## Identity

The identity in a keyless certificate comes from an OpenID Connect (OIDC) token that the signer presents to the certificate authority. A certificate records it as the **issuer**, the URL of the identity provider that issued the token, and the **identity**, which the certificate authority derives from the token's claims. For a CI job, the identity names the workflow file and its ref. For a GitHub Actions workflow, the issuer and the identity read as follows:

```text
issuer:   https://token.actions.githubusercontent.com
identity: https://github.com/acme/finance-skills/.github/workflows/podium-attest.yml@refs/heads/main
```

A certificate issued to a CI job also records facts about the run, such as the source repository, its numeric identifier, the owner, the branch or tag that started the run, and the commit.

- **Proves:** the identity provider issued a token for this workflow, and the run's facts are the ones the provider reported.
- **Does not prove:** that the run built the content from the repository its name suggests, unless the verifier checks the recorded repository and branch. A reusable workflow, which other repositories call, has one identity for every repository that calls it, so the repository and branch fields determine whose content a signature covers.

## Sigstore

Sigstore is a public service and a set of tools for keyless signing. A Sigstore **instance** has a certificate authority that issues the short-lived certificates, and usually a **transparency log**, an append-only public record of every signature it accepts. The log entry, or a signed timestamp from a timestamp authority of the instance, shows that the signature existed while the certificate was valid. The public instance that the Sigstore project runs is called *public-good*. GitHub runs a second instance for private repositories, which publishes no transparency log.

- **Proves:** the certificate authority vouched for the identity, and the signature existed at the recorded time. A public log lets anyone see every signature made for an identity.
- **Does not prove:** anything the identity provider got wrong. The assurance of an instance depends on its certificate authority and on the identity providers it accepts.

## Trusted root

A trusted root is the document that tells a verifier which certificate authorities, transparency logs, and timestamp authorities of an instance to accept, with their public keys and validity periods. The Sigstore project publishes the root of its public instance through a TUF repository, a signed distribution channel built on The Update Framework, which lets a verifier fetch updates and detect tampering. A verifier that cannot reach the network uses a root file it was given.

- **Proves:** the verifier checks certificates and log entries against the keys the instance publishes, as long as the root itself is current and authentic.
- **Does not prove:** anything after the root is stale. A root that is too old may miss a key rotation of the instance, so a verifier sets a maximum age for the root it uses.

## Attestation

An attestation is a signed statement about some digests. The statement format Podium reads is the in-toto Statement: a list of **subjects**, each a name and a digest, and a **predicate type**, a URI that says what kind of claim the statement makes. A build provenance statement, for example, uses the type `https://slsa.dev/provenance/v1`.

```json
{
  "_type": "https://in-toto.io/Statement/v1",
  "subject": [
    {"name": "finance/close-books@1.4.0", "digest": {"sha256": "9f2c…e1"}}
  ],
  "predicateType": "https://slsa.dev/provenance/v1",
  "predicate": {}
}
```

- **Proves:** the signer made the claim of the predicate type about exactly these subjects.
- **Does not prove:** anything about bytes that are not listed, or any claim of another type. A signature over a build statement does not show that a review or a scan took place.

## Bundle

A bundle is one file that carries an attestation together with everything a verifier needs to check it offline: the signed statement in a DSSE envelope (a small JSON wrapper that carries the statement's bytes, their type, and the signature over them), the signer's certificate or a hint naming its key, and the transparency log entry or the timestamps. Sigstore tools write bundles as JSON, and the files usually end in `.sigstore.json`.

![What an attestation signs: the files of each artifact are hashed into digests, the digests become the subjects of a statement with a predicate type, the statement is signed inside a DSSE envelope, and a bundle carries the envelope with the certificate and the log entry or timestamp that a verifier checks against a trusted root.](../assets/diagrams/attestation-bundle.svg)

<!--
ASCII fallback for the diagram above (attestation-bundle):

What an attestation signs
Digests of the files become the subjects of a signed statement, and a bundle carries it.

  FILES                            STATEMENT                              BUNDLE
  +-------------------------+      +-------------------------------+      +------------------------------+
  | One artifact package    | hash | Subjects and a predicate type | sign | *.sigstore.json              |
  | ARTIFACT.md             | ===> | name + sha256 digest          | ===> | DSSE envelope: statement     |
  | SKILL.md                |      | name + sha256 digest          |      |   and its signature          |
  | resources               |      | ...                           |      | certificate: signer identity |
  | and every other package |      | predicateType: <uri>          |      | log entry or timestamp       |
  +-------------------------+      +-------------------------------+      +------------------------------+
                                                                                          |
                                                                                          v
                                                                          VERIFIER
  A signature covers the listed digests alone.                            +------------------------------+
  Content the statement does not list is not covered.                     | checks the bundle offline    |
                                                                          | against a trusted root       |
                                                                          +------------------------------+
-->

- **Proves:** together with a trusted root, everything the signature, the identity, and the timestamp prove, without a call to any service at verification time.
- **Does not prove:** anything about content the statement does not list. Copying a bundle next to other content does not make the bundle cover it.

## Policy and modes

A policy tells a verifier whose signatures count for which content: a list of trusted signers, each an issuer and an identity with the repository and branch fields it must carry, or a public key. A policy also has a mode, which sets what happens when the check fails:

| Mode | Effect of a failed check |
|:--|:--|
| `none` | No check runs. |
| `warn` | The check runs, and a failure is reported while the content is still delivered. |
| `require` | The check runs, and a failure refuses the content. |

The `warn` mode is intended for adoption. A deployment runs `warn` while it sets up signing and reads the reports, and moves to `require` once every report is clean.

- **Proves:** under `require`, delivered content passed the check against the signers the policy names.
- **Does not prove:** anything under `warn` or `none`. The strictness of a policy also depends on its signer list. A signer entry that admits any repository admits the signatures of any repository.
