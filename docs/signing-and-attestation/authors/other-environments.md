---
title: Sign in other environments
nav_order: 2
description: Sign a layer outside the GitHub Actions workflow of podium attest init, with keyless signing in another CI system or with a cosign key pair, check the bundles with podium attest check before they reach the registry, and add a second signer.
---

# Sign in other environments

This page is for a layer author whose repository is not on GitHub, whose repository is private outside GitHub Enterprise Cloud, or whose deployment has no access to a public Sigstore instance. It shows how to sign the statements that `podium attest` writes with another signing tool, import the bundles into the layer, and check them before the registry ingests them. When it is finished, the layer's tracked ref carries bundles that the layer's trust policy accepts. The page assumes the terms of [Basic concepts](../concepts) and [How Podium uses them](../in-podium), and the example layer `finance` with its artifacts under `skills/`. On GitHub, [Sign on GitHub Actions](github-actions) sets all of this up with one command.

---

## Sign with keyless signing in another CI system

A CI system whose jobs receive OIDC tokens that a Sigstore instance accepts signs keyless, as GitHub Actions does.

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

The recipe signs with [cosign](https://github.com/sigstore/cosign). It was tested with cosign 3.0.6. Pin the release that the CI job installs, and verify the download against the checksum the release publishes, because the signing tool handles the key.

### 1. Create the key pair and register it

Create the key pair once, keep `cosign.key` and its password in the CI secret store, and register the layer with the public key:

```bash
cosign generate-key-pair
podium layer register --id finance --repo https://github.com/acme/finance-skills --ref podium/signed --root skills \
  --trust require --trust-public-key cosign.pub
```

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

### Details of key signing

- A cosign release with a different signing configuration can upload to a transparency log by default, and the registry refuses a key-signed bundle that carries a log entry. cosign 3.0.6 reports `--tlog-upload` as deprecated in favour of a signing configuration file that names no transparency log, and a later release can require that file in its place.
- `podium attest import` accepts a key-signed bundle only with `--public-key`, and only when its signature verifies under that key, because the bundle names its key in no signed byte.
- `--signed-time` adds the subject `.podium/signed-at/<seconds>` after the layer subject of each file: the time at which the command ran, in seconds since the Unix epoch. That value is the attested time of the bundle, because a key signature carries no trusted time of its own. A key-signed statement that lists the layer subject and no signed-time subject is refused.
- The registry accepts a key-signed layer subject only while its signed time is not later than the registry's clock plus `PODIUM_ATTESTATION_SIGNED_TIME_ALLOWANCE`, which defaults to `5m`. Keep the clock of the signing machine synchronized, because a signing clock that runs ahead fails closed with `ingest.attestation_stale` and the constraint `signed_time_ahead`.
- A key holder who signs an older layer state again gives it a newer signed time, and only the attestation mark limits that.

[Key-based signers](../registry/trust-policy#key-based-signers) states the policy rules for the key and how a rotation lists both keys.

---

## Several signers

A layer can require a second signer, such as a scanner that signs only a passing result, beside the build signer. Each signer writes and signs its own statements over the same subjects and imports its own bundles. `podium attest import` removes the bundles that no longer match the layer and the bundles that the new ones supersede, which are bundles of the same predicate type and the same certificate issuer and identity, or, for key-signed bundles, of the same key. A bundle of the other signer stays while one of its subjects matches the layer.

- The second signer's statements use a predicate type of their own when both signers receive the same certificate identity, as two jobs of one GitHub workflow do. `podium attest --predicate-type <uri>` sets the type of the statements it writes.
- The second signer publishes after the first, on the same ref, and keeps the first signer's bundles in the directory.
- The layer's trust policy lists each signer in a requirement of its own, as [Several requirements](../registry/trust-policy#several-requirements) describes, and `podium attest check --requirements` then fails for each artifact that a required second signer does not cover.

---

## Details

### Conditions on a recipe written by hand

A signing recipe written by hand meets these conditions, or the registry refuses the signed state:

- The signed commit is the commit the registry tracks or an ancestor of it. A recipe that publishes to a separate branch gives each published commit the signed commit as a parent.
- The statements of the covering signer together list every artifact of the layer. A recipe that signs every file `podium attest` writes meets it.

### The commands

- [`podium attest`](../../reference/cli#podium-attest) writes the subject files: a checksums file for a tool that reads the `sha256sum` format, or a statement for one that signs a prepared statement. It describes the subject names, the digests, `--max-subjects`, and the warnings.
- [`podium attest import`](../../reference/cli#podium-attest-import) states which bundles it refuses, which it prunes, and why it removes the certificates that each timestamp embeds.
- [`podium attest check`](../../reference/cli#podium-attest-check) states what passes, what it prints for each artifact without a subject, and where it takes each trusted root.
- [Attestation subjects predicate](../subjects/v1) defines the predicate type that `podium attest --format statement` writes by default.
