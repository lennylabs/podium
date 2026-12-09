---
title: Sign in other environments
nav_order: 2
description: Describes signing a layer outside the podium attest init workflow, with keyless signing in another CI system or with an ECDSA P-256, ECDSA P-384, or ML-DSA-87 key, checking the bundles before ingest, retiring a P-256 key, and adding a second signer.
---

# Sign in other environments

A layer whose repository is not on GitHub or is private outside GitHub Enterprise Cloud, or whose deployment has no access to a public Sigstore instance, is signed with another signing tool: the tool signs the statements that `podium attest` writes, and the bundles are imported into the layer and checked before the registry ingests them. The page assumes the terms of [Concepts](../concepts) and [Signing paths and terms](../in-podium), and on GitHub, [Sign on GitHub Actions](github-actions) sets up signing with one command.

---

## Keyless signing in another CI system

A CI system whose jobs receive OIDC tokens that a Sigstore instance accepts signs keyless, as GitHub Actions does. The examples use the layer `finance` with its artifacts under `skills/`.

### 1. Register the layer with the signer

The registry operator registers the layer with the issuer and the identity that the CI system's tokens put into the certificate, and the source repository and branch the certificate records:

```bash
podium layer register --id finance --repo https://git.acme.com/acme/finance-skills --ref podium/signed --root skills \
  --trust require \
  --trust-signer '<issuer>=<identity>' \
  --trust-source-repository https://git.acme.com/acme/finance-skills \
  --trust-source-repository-ref refs/heads/main
```

A signer whose identity is a URI names a source binding and a ref binding, because a CI identity can be issued to more than one repository or branch. [Layer trust policy](../registry/trust-policy) describes each member. After the registration, the operator writes the layer's requirements file and hands it to the signing job, for example by committing it to the repository:

```bash
podium layer show finance --requirements > requirements.json
```

Run the steps below in the signing job, on the commit the job checked out.

### 2. Write the statements

```bash
podium attest --root skills --commit HEAD --format statement --out out > statements.txt
```

The command writes one in-toto statement per file into `out/`, with the layer subject first and one subject per artifact, and prints each path, which `statements.txt` keeps. `--commit HEAD` reads the layer from the commit, so the digests match the ones the registry computes from the same commit whatever a checkout changes.

### 3. Sign each statement

Sign each file that `statements.txt` lists with a keyless signing tool, such as cosign:

```bash
while read -r f; do
  cosign attest-blob --statement "$f" --bundle "$f.sigstore.json" --yes < /dev/null
done < statements.txt
```

The loop reads the paths that `podium attest` printed, so a second run in the same directory does not sign the `.sigstore.json` bundles of the first, whose names also end in `.json`. For an instance other than `public-good`, pass the instance's signing configuration with `--signing-config` and its trusted root with `--trusted-root`.

A transparency log on Rekor v2, such as the Rekor v2 log of a private Sigstore instance or of the Sigstore staging instance, accepts only `hashedrekord` entries. cosign 3.1.0 and later submit a DSSE envelope to such a log as a `hashedrekord` entry. Earlier releases, cosign 3.0.6 among them, submit it as a `dsse` entry, which the log refuses with `invalid type, must be hashedrekord`, so the signing fails. sigstore-python 4.6.0 and later also sign a prepared statement against a Rekor v2 log, through its Python API (`SigningContext` and `Signer.sign_dsse`). On an instance that requires a transparency log, the registry, `podium attest check`, `podium sync`, `podium verify`, `podium-mcp`, and the SDKs refuse a bundle with a Rekor v2 entry of another kind, and report the reason `log_entry`.

### 4. Import the bundles

```bash
podium attest import out/*.sigstore.json --root skills --commit HEAD
```

The command writes each bundle into `skills/.podium/attestations/` under the name of its digest, and removes the bundles there that the new ones replace. It prints one `wrote`, `unchanged`, or `removed` line per file.

### 5. Check the bundles against the policy

```bash
podium attest check --root skills --requirements requirements.json
```

The check passes when a bundle from a signer of the policy lists the layer subject with the current layer digest and every artifact with its package digest. It prints a `missing:` line for each artifact that no accepted bundle lists, and a `refused:` line with the reason for each bundle that no signer accepts, such as `identity` or `ref_binding`. A job that fails here publishes nothing.

### 6. Publish the signed state

Commit the attestation directory with the signed content to the ref the layer tracks, here `podium/signed`. A recipe that publishes to a separate branch, as the GitHub workflow does, gives each published commit the signed commit as a parent. The registry's next ingest verifies the bundles, and `podium layer show finance` reports `"attestation_status": "ok"` once they meet the policy.

---

## Sign with a key

A key-based signer names a public key in place of an issuer and an identity. Use one for a private repository whose host offers no private Sigstore instance, such as a private GitHub repository outside GitHub Enterprise Cloud, and for an air-gapped deployment. Signing with a key contacts no outside service: the bundle carries a hint naming the key in place of a certificate, and no log entry and no timestamp. The registry operator distributes the key and rotates it.

A key-based signer takes these key types:

| Key | Signature | Signing tool |
|:--|:--|:--|
| ECDSA P-384 | ECDSA over the SHA-384 digest | cosign, with a key it imports |
| ML-DSA-87 | ML-DSA-87 with the empty context | OpenSSL 3.5 or later, or a signing service, through the external signing flow below |
| ECDSA P-256 | ECDSA over the SHA-256 digest | cosign |

The key alone selects the algorithm, and the bundle names none. A P-384 key is the path for a new signer today: cosign signs with it, and every Podium release from 0.9.0 verifies it. ML-DSA-87 is the post-quantum algorithm, and no Sigstore tool signs with it, so the signature is made outside Podium and imported. A P-256 key meets neither CNSA suite, and reports of a classical attack on 256-bit elliptic curves make a long-lived P-256 signing key the first key to replace; [Retire a P-256 key](#retire-a-p-256-key) gives the procedure.

The recipes sign with [cosign](https://github.com/sigstore/cosign). They were tested with cosign 3.0.6. Pin the release that the CI job installs, and verify the download against the checksum the release publishes, because the signing tool handles the key.

### 1. Create the key pair and register it

Create a P-384 key pair once with OpenSSL, import it into cosign's key format, keep `cosign.key` and its password in the CI secret store, and register the layer with the public key:

```bash
openssl ecparam -name secp384r1 -genkey -noout | openssl pkcs8 -topk8 -nocrypt -out p384.pem
cosign import-key-pair --key p384.pem --output-key-prefix cosign
podium layer register --id finance --repo https://github.com/acme/finance-skills --ref podium/signed --root skills \
  --trust require --trust-public-key cosign.pub
```

`cosign generate-key-pair` writes a P-256 key pair, which the same steps take in place of the imported key.

### 2. Sign on each run

Each signing run writes the statements of the commit with a signed time, signs each one with the key without a transparency log, imports the bundles, and checks them:

```bash
podium attest --root skills --commit HEAD --format statement --signed-time --out out > statements.txt
while read -r f; do
  cosign attest-blob --key cosign.key --statement "$f" --bundle "$f.sigstore.json" \
    --use-signing-config=false --tlog-upload=false --yes < /dev/null
done < statements.txt
podium attest import out/*.sigstore.json --root skills --commit HEAD --public-key cosign.pub
podium attest check --root skills --requirements requirements.json
```

`requirements.json` is the file that the registry operator writes with `podium layer show finance --requirements` after the registration. The workflow then commits the attestation directory with the signed content to the ref the layer tracks.

### Key signing reference

- A cosign release with a different signing configuration can upload to a transparency log by default, and the registry refuses a key-signed bundle that carries a log entry. cosign 3.0.6 reports `--tlog-upload` as deprecated in favour of a signing configuration file that names no transparency log, and a later release can require that file in its place.
- `podium attest import` accepts a key-signed bundle only with `--public-key`, and only when its signature verifies under that key, because no signed byte of the bundle names its key.
- `--signed-time` adds the subject `.podium/signed-at/<seconds>` after the layer subject of each file: the time at which the command ran, in seconds since the Unix epoch. That value is the attested time of the bundle, because a key signature carries no trusted time of its own. A key-signed statement that lists the layer subject and no signed-time subject is refused.
- The registry accepts a key-signed layer subject only while its signed time is not later than the registry's clock plus `PODIUM_ATTESTATION_SIGNED_TIME_ALLOWANCE`, which defaults to `5m`. Keep the clock of the signing machine synchronized, because a signing clock that runs ahead fails closed with `ingest.attestation_stale` and the constraint `signed_time_ahead`.
- A key holder who signs an older layer state again gives it a newer signed time, and only the attestation mark limits that.
- cosign signs with SHA-384 under a P-384 key, and Podium verifies a P-384 signature over SHA-384 alone. A P-384 signature over SHA-256, made by a tool that hashes with SHA-256 whatever the curve, is refused with the reason `signature`.

[Key-based signers](../registry/trust-policy#key-based-signers) states the policy rules for the key and how a rotation lists both keys.

---

## Sign with an ML-DSA-87 key

No Sigstore tool signs with ML-DSA-87, so the signer signs outside Podium, and `podium attest import` builds the bundle from the signature. Podium never reads the private key.

### 1. Create the key pair and register it

```bash
openssl genpkey -algorithm ML-DSA-87 -out mldsa.pem
openssl pkey -in mldsa.pem -pubout -out mldsa.pub
podium layer register --id finance --repo https://github.com/acme/finance-skills --ref podium/signed --root skills \
  --trust require --trust-public-key mldsa.pub
```

OpenSSL writes an ML-DSA private key with its seed and its expanded key. A tool that reads seed-only keys takes the form `openssl pkey -in mldsa.pem -provparam ml-dsa.output_formats=seed-only -out mldsa-seed.pem` writes. A signing service such as AWS KMS or Google Cloud KMS holds the key itself and exports the public key in the same form.

Register an ML-DSA-87 key only after every SDK consumer of the policy runs on a runtime that verifies ML-DSA-87: Node 24.15.0 or a later Node 24 release, or Node 26 or later, for the TypeScript SDK, and `cryptography` 48 or later built against OpenSSL 3.5 or later for the Python SDK. An SDK on an older runtime refuses a policy whose rule above `none` names such a key, with `config.signature_provider_unavailable`. The Go consumers, `podium sync`, `podium verify`, and `podium-mcp`, verify ML-DSA-87 on every platform.

### 2. Write the statements and the bytes to sign

```bash
podium attest --root skills --commit HEAD --format statement --public-key mldsa.pub --out out
```

`--public-key` adds the signed-time subject to each statement, as `--signed-time` does, and writes these files beside each statement `out/podium-statement-<n>.json`:

- `podium-statement-<n>.pae`: the DSSE pre-authentication encoding of the statement, which is the message the signature covers.
- `podium-statement-<n>.mu`: for an ML-DSA-87 key, the 64-byte external μ of that message under the key, for a signing service with a limit on the size of the message it signs.

The command prints the path of every file it writes. A later run in the same directory removes the `.pae` and `.mu` files with the statement file they belong to.

### 3. Sign

Sign each `.pae` file with the empty context:

```bash
for f in out/podium-statement-*.pae; do
  openssl pkeyutl -sign -rawin -inkey mldsa.pem -in "$f" -out "${f%.pae}.sig"
done
```

A signing service in its external-μ mode signs the `.mu` file in place of the `.pae` file and gives the same signature, for example with `openssl pkeyutl -sign -inkey mldsa.pem -in "$f" -pkeyopt mu:1` or with the external-μ mode of AWS KMS. A service that signs the `.mu` file cannot see the statement it covers, so run the statement step in the signing environment. The signature file holds the raw signature bytes; decode a signature that a service returns in base64 before the import.

### 4. Import and check

```bash
podium attest import --root skills --commit HEAD --public-key mldsa.pub \
  --statement out/podium-statement-1.json --signature out/podium-statement-1.sig
podium attest check --root skills --requirements requirements.json
```

Repeat the `--statement` and `--signature` pair for each statement, in the same order; bundle files can be given in the same run. For each pair, the command reads the layer, refuses a statement whose subjects are not the layer's current subjects in the form `podium attest` writes them, builds a key-signed bundle of version 0.3, and verifies its signature under `--public-key`. A statement from another commit, or a signature that does not verify, is refused, and the attestation directory stays as it was. The workflow then commits the attestation directory with the signed content to the ref the layer tracks.

---

## Retire a P-256 key

Move a layer from a P-256 key to a P-384 or an ML-DSA-87 key in these steps:

1. Create the new key pair, as above, and sign each run with both keys, so the attestation directory holds a bundle of each key. `podium attest import` keeps the bundles of the other key while one of their subjects matches the layer.
2. Add the new public key to each trust policy that lists the P-256 key, beside it, only after every registry and consumer that loads the policy runs 0.9.0 or later. A release before 0.9.0 refuses a policy that names a P-384 or an ML-DSA-87 key. For an ML-DSA-87 key, also wait until every SDK consumer runs on a runtime that verifies ML-DSA-87.
3. Announce the change to the consumers whose `podium sync` targets set `pin_signers`, because each change of a layer's signer set refuses their sync until they acknowledge it.
4. Once every consumer verifies the new key, remove the P-256 key from each trust policy, stop signing with it, and announce that change too.

[Key-based signers](../registry/trust-policy#key-based-signers) states how a policy lists two keys during the change.

---

## Several signers

A layer can require a second signer, such as a scanner that signs only a passing result, beside the build signer. Each signer writes and signs its own statements over the same subjects and imports its own bundles. `podium attest import` removes the bundles that no longer match the layer and the bundles that the new ones supersede. A bundle is superseded when the new bundles of its predicate type and its certificate issuer and identity, or, for a key-signed bundle, of its key, together list every one of its subjects that matches the layer. A bundle of the other signer stays while one of its subjects matches the layer.

- The second signer's statements use a predicate type of their own when both signers receive the same certificate identity, as two jobs of one GitHub workflow do. `podium attest --predicate-type <uri>` sets the type of the statements it writes.
- The second signer publishes after the first, on the same ref, and keeps the first signer's bundles in the directory.
- The layer's trust policy lists each signer in a requirement of its own, as [Several requirements](../registry/trust-policy#several-requirements) describes, and `podium attest check --requirements` then fails for each artifact that a required second signer does not cover.

---

## Reference

### Conditions on a hand-written recipe

The registry refuses the signed state of a hand-written signing recipe that does not meet these conditions:

- The signed commit is the commit the registry tracks or an ancestor of it. A recipe that publishes to a separate branch gives each published commit the signed commit as a parent.
- The statements of the covering signer together list every artifact of the layer. A recipe that signs every file `podium attest` writes meets this condition.

### The commands

- The [`podium attest`](../../reference/cli#podium-attest) entry describes the subject files the command writes: a checksums file for a tool that reads the `sha256sum` format, or a statement for one that signs a prepared statement. It also describes the subject names, the digests, `--max-subjects`, and the warnings.
- The [`podium attest import`](../../reference/cli#podium-attest-import) entry states which bundles the command refuses, which it prunes, and why it removes the certificates that each timestamp embeds.
- The [`podium attest check`](../../reference/cli#podium-attest-check) entry states what passes, what the command prints for each artifact without a subject, and where it takes each trusted root.
- [Attestation subjects predicate](../subjects/v1) defines the predicate type that `podium attest --format statement` writes by default.
