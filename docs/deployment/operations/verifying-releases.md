---
title: Verifying a release
nav_order: 11
description: "Check a downloaded Podium release against its signed SHA384SUMS file: the files each release publishes, the release public keys, and the OpenSSL commands that verify the ML-DSA-87 and ECDSA P-384 signatures."
---

# Verifying a release

Each Podium release from 0.9.0 on publishes a `SHA384SUMS` file with two detached signatures beside its binaries. This page lists the files, the public keys that verify them, and the commands that check a downloaded binary, archive, or container image against them. The build provenance attestation that each binary also carries is checked with `gh attestation verify`, as [Sign with GitHub Actions](../../signing-and-attestation/authors/github-actions#how-the-workflow-runs) describes.

## Files of a release

| File | Content |
|:--|:--|
| `SHA384SUMS` | One line per release asset, sorted by name: the lowercase hex SHA-384 digest of the file, two spaces, and the file name, in the format that `sha384sum` reads. It lists every binary, every `.tar.gz` and `.zip` archive, and `podium-server-image.txt`. |
| `SHA384SUMS.ml-dsa-87.sig` | An ML-DSA-87 signature over the bytes of `SHA384SUMS`, with the empty context. |
| `SHA384SUMS.p384.sig` | A DER-encoded ECDSA P-384 signature over the SHA-384 digest of `SHA384SUMS`. |
| `podium-server-image.txt` | The container image of the release by its manifest digest, `ghcr.io/lennylabs/podium-server@sha256:<digest>`. |

Both signatures cover the same file. The ML-DSA-87 signature is the CNSA 2.0 signature, and OpenSSL 3.5 or later verifies it. The ECDSA P-384 signature is a CNSA 1.0 signature, and OpenSSL releases earlier than 3.5 verify it as well. AWS KMS holds both private keys, and the release workflow reaches them through GitHub OIDC federation; no person holds a copy.

## Release public keys

| Key | Repository path | Documentation site |
|:--|:--|:--|
| ML-DSA-87 | `docs/assets/release-keys/podium-release-ml-dsa-87.pem` | [podium-release-ml-dsa-87.pem](../../assets/release-keys/podium-release-ml-dsa-87.pem) |
| ECDSA P-384 | `docs/assets/release-keys/podium-release-p384.pem` | [podium-release-p384.pem](../../assets/release-keys/podium-release-p384.pem) |

Each file holds one PEM block of type `PUBLIC KEY`. Obtain the keys from the repository or the documentation site rather than from a release, because a key that comes with a release proves nothing about that release.

## Verify a download

Download the release files into one directory. This example uses `gh`; a browser download from the release page works the same way.

```bash
gh release download v0.9.0 --repo lennylabs/podium \
  --pattern 'podium-linux-amd64' --pattern 'SHA384SUMS*' --pattern podium-server-image.txt
```

Verify the signatures with the public keys, then check each downloaded file against the digest that `SHA384SUMS` lists for it. Run the first command with OpenSSL 3.5 or later, and the second with any OpenSSL release. Either signature alone authenticates the file; check both when the OpenSSL release allows it.

```bash
openssl pkeyutl -verify -pubin -inkey podium-release-ml-dsa-87.pem -rawin -in SHA384SUMS -sigfile SHA384SUMS.ml-dsa-87.sig
openssl dgst -sha384 -verify podium-release-p384.pem -signature SHA384SUMS.p384.sig SHA384SUMS
sha384sum --check --ignore-missing SHA384SUMS
```

The commands print `Signature Verified Successfully`, `Verified OK`, and one `OK` line for each downloaded file. On macOS, `shasum -a 384 --check --ignore-missing SHA384SUMS` replaces the last command. A file that is not the published one fails the last command with `FAILED`.

## Verify the container image

`podium-server-image.txt` names the image by its manifest digest, and `SHA384SUMS` lists the file, so once the checks above pass, a pull by that name fetches the published image:

```bash
docker pull "$(cat podium-server-image.txt)"
```

The GitHub container registry addresses the image by its SHA-256 manifest digest, which the signed `SHA384SUMS` covers through the file. The tags `vX.Y.Z`, `X.Y.Z`, and `latest` can move, and the digest cannot.

## Checks in the signing workflow

The workflow that `podium attest init` writes carries the ECDSA P-384 release key. Before it runs the `podium` binary it downloads, it verifies the P-384 signature over the release's `SHA384SUMS`, compares the binary with the one line that names it, and checks the binary's build provenance attestation. A release without the file, the signature, or exactly one line for the binary fails the job. [Sign with GitHub Actions](../../signing-and-attestation/authors/github-actions#how-the-workflow-runs) describes the workflow.
