---
title: Layer trust policy
nav_order: 2
description: "Describes the layer trust policy that names the author attestations a layer's content needs before ingest, how to adopt it under warn and enforce it under require, and its rules."
---

# Layer trust policy

A layer's trust policy names the signatures its content needs before the registry ingests it, and every ingest of the layer verifies the layer's bundles against the policy, as [Ingest verification](ingest) describes. The page assumes the terms of [Signing paths and terms](../in-podium) and uses the example layer `finance` from `acme/finance-skills`.

---

## Require attestations on a layer

### 1. Register the layer with its signers

For a public repository on GitHub whose author ran `podium attest init`, the preset resolves the whole policy from the repository's record. Start under `warn`:

```bash
podium layer register --id finance --repo https://github.com/acme/finance-skills --root skills \
  --trust-preset github-actions --trust warn
```

[Sign on GitHub Actions](../authors/github-actions#the-registration-preset) lists the policy the preset resolves. For any other signer, name it with the [trust policy flags](../../reference/cli#trust-policy-flags). A signer is an OIDC issuer and a certificate identity, split at the first `=`, with the source repository and the branch the certificate must record:

```bash
podium layer register --id finance --repo https://github.com/acme/finance-skills --ref podium/signed --root skills \
  --trust warn \
  --trust-signer 'https://token.actions.githubusercontent.com=https://github.com/acme/.github/.github/workflows/podium-attest.yml@refs/heads/main' \
  --trust-source-repository-id 123456 --trust-source-owner-id 7890 \
  --trust-source-repository-ref refs/heads/main
```

`podium layer update` takes the same trust flags apart from `--trust-preset`, so an update sets the policy of a layer that is already registered.

### 2. Check the stored policy

```bash
podium layer show finance
```

The printed layer object carries `trust_mode`, `trust_requirements`, `trust_require_types`, and `trust_layer_root`, with the binding members the registry derived. After the next ingest it also carries the attestation record, with `"attestation_status": "ok"` once the bundles meet the policy. [Ingest verification](ingest) describes the record. The web UI's layer panel shows the mode in its Trust column and the policy and the record in the layer's trust detail, as [Read the result in the web UI](ingest#read-the-record-in-the-web-ui) describes.

### 3. Enforce the policy

Once the status stays `ok`, switch the mode. The update keeps the stored requirements:

```bash
podium layer update --id finance --trust require
```

Under `require`, an ingest whose bundles fail the policy is refused, and the registry keeps serving the versions it already holds.

### Set the policy in the web UI

The register dialog that **Register layer** opens and the edit dialog that a row's **Edit** opens, in the web UI's layer panel, carry a Trust section that sets the same members as the trust flags. The section appears where the caller may set the layer's policy: for a tenant admin on every layer, and for a user on a layer of their own whose source is a network Git repository. A policy change requests an ingest that re-reads the layer's source, so on a layer whose source is a folder on the registry host, a `local` layer or a `git` layer on the Git file transport, only a tenant admin sees the section. A caller who cannot edit a layer sees no Trust section for it. The **Update policy** control of the web UI's [Trust page](tenant-floor#in-the-web-ui) opens the same edit dialog for a layer whose policy the tenant trust floor makes invalid.

- **Trust mode.** A choice of `none`, `warn`, and `require`, each with a line that states what it does. A layer whose mode is empty has no choice selected, and the section states that the mode resolves to the stricter of the tenant trust floor and the registry default.
- **Required types.** One checkbox for each first-class type, `skill`, `agent`, `rule`, and `hook`, and for the built-in extension type `mcp-server`, and one for each other type the stored policy lists. An **All** checkbox before them checks every type, or clears every type when all are checked, and it is shown as partly checked when some types are checked. The registry also accepts an extension type that a type provider registers. The dialog cannot list those types, so set a type of that kind with `podium layer update --trust-require-type`. Once the layer stores it, the dialog shows it as a checkbox.
- **Requirements.** The text of a [requirements file](#requirements-file), in the format `podium layer show <id> --requirements` writes. The information icon beside the field's label opens that section in a new tab. Paste the file into the field, or choose **Upload a file** to read a file of at most 1 MiB from disk. The edit dialog reads the layer when it opens and shows the stored requirements written as that file. An empty field removes the requirements.

The section checks the text before anything is sent. A text that is no requirements file is refused with a sentence that names the member, and so is an object that names one member twice in any letter case. `podium layer update --trust-requirements-file` reads such an object member by member, so a later value replaces an earlier one, except that a later `null` keeps the value before it, and the dialog refuses such an object instead of choosing one reading. A bare array and a requirement with a member of another name are examples of text that is no requirements file. A policy that breaks a [policy rule](#policy-rules) that the policy decides alone, such as `warn` with no requirement or several requirements with no covering one, is refused with the registry's wording and the code `registry.invalid_argument`, linked to [Troubleshooting](../troubleshooting#a-refused-layer-trust-policy). A valid text states the number of requirements and signers. The rules that read the registry's configuration are checked by the registry when the dialog is saved: the Sigstore instances it configures, the parse of a `public_key`, the derived source binding, `PODIUM_LAYER_TRUST_DEFAULT`, the tenant trust floor, and the policy of a layer declared in `registry.yaml`. The section states the registry's refusal under the field in the same form. The save stays disabled while the section states a refusal, until the policy is changed.

The edit dialog sends only the trust members that were changed, so an edit of another field is not checked against the tenant trust floor. It compares the requirements after deriving the source binding as the registry does, so a hand-written file that derives to the stored requirements is no change. When it replaces the requirements, it also sends the requirements it read as `expected_trust_requirements`, so the save is refused, and does not overwrite the stored requirements, when another writer changed them in the meantime. On that refusal the dialog reads the layer again, shows the stored requirements with a statement that they changed, and sends them as the expectation of the next save. When the policy changes, the save control reads **Save and reingest**, because a policy change requests an ingest cycle of the layer under the new policy. The registry answers before the cycle ends, so after such an update the layer panel reads its layers again until the layer's last check or last ingest changes, for at most four seconds, and the row then shows the result of the cycle. Where the layer object reports no repository, the dialog cannot derive the binding, and a changed requirements list reads **Save**. The outcome states that a cycle was requested only when the layer the registry returns holds a changed policy. A registration runs no ingest, so the register dialog keeps its **Register** control.

The section offers no `trust_layer_root` and no counterpart of `--trust-preset`, which reads the repository's record from the GitHub API with the operator's credentials. Register such a layer with `podium layer register`.

---

## The policy

A layer's trust policy has these members, which the layer object reports and `podium layer show <id>` prints:

| Member | Meaning |
|:--|:--|
| `trust_mode` | `none`, `warn`, or `require`. An empty value takes the stricter of the [tenant trust floor](tenant-floor)'s mode and `PODIUM_LAYER_TRUST_DEFAULT`, which defaults to `none`. |
| `trust_requirements` | A list of requirements. A requirement has `signers`, an optional `predicate_type`, an optional `covers_layer`, and an optional `optional`. An artifact is verified when it meets every requirement that is not optional. |
| `trust_require_types` | A list of artifact types, such as `hook` and `mcp-server`, whose failure drops the artifact under `warn` as under `require`. |
| `trust_layer_root` | For a `local` layer, the `root` under which its content was signed. A `git` layer takes it from its `root`. |

A signer has an OIDC `issuer` and a certificate `identity`, which are compared byte for byte with the signing certificate. It also has source binding members (`source_repository`, `source_repository_owner`, `source_repository_id`, and `source_repository_owner_id`, or `any_source: true`), a ref binding (`source_repository_ref`, or `any_ref: true`), and an optional `instance`, which names a Sigstore instance of `sigstore.instances` and defaults to `public-good`.

- A signer whose identity is a URI, such as a workflow identity, names a source binding or `any_source`. A shared workflow's identity is issued to every repository that calls it, and the binding names the repository whose content counts.
- A signer with a source binding also names `source_repository_ref` or `any_ref`. A caller on another branch of the bound repository obtains the same workflow identity, and the ref binding refuses it.
- The identifier members hold the host's numeric identifiers. A repository or owner name can be registered again by another party after a rename or a deletion, and an identifier is not assigned twice, so the identifier members are the stronger binding.

A layer registered at runtime takes the policy from the [trust policy flags](../../reference/cli#trust-policy-flags) of `podium layer register` and `podium layer update`, or from the `trust_mode`, `trust_requirements`, `trust_require_types`, and `trust_layer_root` members of the [layer endpoints](../../reference/http-api#layer-management).

### Requirements file

A requirements file holds a policy's requirements apart from any layer. It is a JSON object with these members:

| Member | Meaning |
|:--|:--|
| `trust_requirements` | Required. An array of requirements, each with the members `signers`, `predicate_type`, `covers_layer`, and `optional` that the table above describes. |
| `layer_roots` | Optional. An object that maps a layer ID to its `trust_layer_root`. |

A member of another name, at any level, refuses the file, so a misspelled member cannot produce a requirement that binds less. The [policy rules](#policy-rules) that read a requirement or a signer apply to the file's requirements.

```json
{
  "trust_requirements": [
    {
      "signers": [
        {
          "issuer": "https://token.actions.githubusercontent.com",
          "identity": "https://github.com/acme/.github/.github/workflows/podium-attest.yml@refs/heads/main",
          "source_repository_id": "123456",
          "source_repository_owner_id": "7890",
          "source_repository_ref": "refs/heads/main"
        }
      ]
    }
  ]
}
```

`podium layer show <id> --requirements` writes the file for a registered layer, with the members the registry derived. `podium layer update --trust-requirements-file` and `podium attest check --requirements` read it and ignore `layer_roots`. The registry reads the file that `PODIUM_LAYER_TRUST_REQUIREMENTS_FILE` names for the layers that `--layer-path` bootstraps, and reads `layer_roots` there. The Requirements field of the web UI's Trust section takes the text of the same file.

---

## Other setups

### A layer declared in `registry.yaml`

A layer declared in `registry.yaml` carries the policy in the keys of the same names. The registry applies the declaration at each start, and the layer endpoints refuse a trust change for it, so the declaration is the place to change it:

```yaml
registry:
  layers:
    - id: finance
      source:
        git:
          repo: https://github.com/acme/finance-skills
          ref: podium/signed
          root: skills
      trust_mode: require
      trust_requirements:
        - signers:
            - issuer: https://token.actions.githubusercontent.com
              identity: https://github.com/acme/.github/.github/workflows/podium-attest.yml@refs/heads/main
              source_repository_id: "123456"
              source_repository_owner_id: "7890"
              source_repository_ref: refs/heads/main
```

### Several requirements

A layer requires attestations from more than one signer by listing several requirements, such as a build attestation from the signing workflow and a scan attestation from a scanner with an identity of its own. Exactly one requirement sets `covers_layer: true`. Its signers attest the layer subject, and its statements list every artifact of the layer, so a state that no run of that signer produced is refused as a whole. Each other requirement is decided for each artifact, because a second signer can lag behind the first or decline an artifact:

- Under `require`, an artifact that an additional requirement does not cover is dropped and reported with its code and the position of the requirement. An unchanged artifact keeps serving its stored version.
- Under `warn`, such an artifact is stored with the outcome `failed`, which names the requirement.
- A requirement with `optional: true` fails nothing. The registry verifies and links its bundles, so a consumer whose own policy trusts that signer finds them, and an artifact it does not cover is neither dropped nor reported. The covering requirement cannot be optional.

```yaml
      trust_mode: warn
      trust_require_types: [hook, mcp-server]
      trust_requirements:
        - covers_layer: true
          predicate_type: https://slsa.dev/provenance/v1
          signers:
            - issuer: https://token.actions.githubusercontent.com
              identity: https://github.com/acme/.github/.github/workflows/podium-attest.yml@refs/heads/main
              source_repository_id: "123456"
              source_repository_ref: refs/heads/main
        - predicate_type: https://acme.com/scan/v1
          signers:
            - issuer: https://accounts.acme.com
              identity: scanner@acme.com
        - optional: true
          predicate_type: https://acme.com/review/v1
          signers:
            - issuer: https://accounts.acme.com
              identity: review-bot@acme.com
```

A layer registered at runtime takes such a policy from a requirements file. `podium layer show <id> --requirements` writes the current requirements in that format, and `podium layer update --trust-requirements-file` sends the edited file:

```bash
podium layer show finance --requirements > requirements.json
podium layer update --id finance --trust-requirements-file requirements.json --trust-require-type hook
```

A requirement states that one of its signers signed a statement of its predicate type over the artifact's bytes, and nothing about what the statement records. A scanner or a review signer that a requirement lists therefore signs only on a passing result.

A party who serves the tracked ref can remove a second signer's bundle from a signed state. The changed artifacts that need it are then dropped, the unchanged ones keep their versions, and the removals of the signed state apply, which is also the state a lagging second signer produces. `attestation_dropped` and the output of `podium layer reingest` report the dropped artifacts. A layer that must apply a signed state whole or not at all uses the covering requirement alone.

### Required types

With `trust_require_types`, a layer runs under `warn` while the types it lists are enforced. An artifact of a listed type that fails a requirement is dropped under `warn` as under `require`. When the layer step fails under `warn`, every artifact of a listed type is withheld: the cycle stores no version of it, reports it with the layer step's code, counts it in `attestation_dropped`, and removes no stored version of a listed type, so an unsigned or replayed state can neither change nor remove a hook. Each entry is a type the registry knows. A policy that lists a type needs a requirement and a `trust_mode` other than `none`. An artifact counts as a listed type when its manifest declares one or when the version the registry serves for its ID is of one, so a snapshot that declares a stored hook an `agent` is held to the hook's rule.

> [!WARNING]
> `trust_require_types` enforces nothing while the layer's mode resolves to `none`, which runs no attestation step. A layer with an empty `trust_mode` takes the stricter of the [tenant trust floor](tenant-floor)'s mode and `PODIUM_LAYER_TRUST_DEFAULT`, so its list applies only while one of them is `warn` or `require`. A registration or an update that leaves a layer in that state answers with a warning.

### Key-based signers

A signer can name a public key in place of an issuer and an identity. A key-based signer is for a private repository whose host offers no private Sigstore instance, such as a private GitHub repository outside GitHub Enterprise Cloud, and an air-gapped deployment. [Sign in other environments](../authors/other-environments#sign-with-a-key) gives the signing recipe.

A key-based signer has the member `public_key` alone, a string that holds one PEM block of type `PUBLIC KEY`, as `cosign generate-key-pair` writes it to `cosign.pub` and `openssl pkey -pubout` writes it. The key is an ECDSA P-256 key, an ECDSA P-384 key, or an ML-DSA-87 key, and the key alone selects how a signature verifies: ECDSA over the SHA-256 digest under a P-256 key, ECDSA over the SHA-384 digest under a P-384 key, and ML-DSA-87 with the empty context. A key of another algorithm, curve, or parameter set, such as an RSA, Ed25519, P-521, ML-DSA-44, or ML-DSA-65 key, a second block, and other text around the block are refused. In JSON the line breaks of the block are written as `\n`, and in `registry.yaml` the value is a block scalar:

```yaml
      trust_mode: require
      trust_requirements:
        - signers:
            - public_key: |
                -----BEGIN PUBLIC KEY-----
                MFkwEwYHKoZIzj0CAQYIKoZIzj0DAQcDQgAE...
                -----END PUBLIC KEY-----
```

`podium layer register --trust-public-key cosign.pub` and `podium layer update --trust-public-key cosign.pub` read the block from the file. The flag is repeatable and can stand beside `--trust-signer` in one requirement.

A key-signed bundle carries its time inside the signed statement, in the signed-time subject that `podium attest --signed-time` adds. The registry reads no timestamp of a key-signed bundle, because any holder of the bundle can replace a timestamp, which lies outside the signed bytes. The layer step accepts a key-signed layer subject only while its signed time is not later than the registry's clock plus `PODIUM_ATTESTATION_SIGNED_TIME_ALLOWANCE`, which defaults to `5m`. A later one is refused with `ingest.attestation_stale` and the constraint `signed_time_ahead`, so a signing machine whose clock runs ahead of the registry's by more than the allowance fails closed.

The bundle's public key hint and the `keyid` of its signature lie outside the signed bytes, and the registry reads neither: it verifies each bundle under the key of each key-based signer of the policy. The served `signer` of a key-signed link holds an empty `instance` and `issuer` and the key's identifier as `identity`, which is `sha256:` and the SHA-256 digest of the key's DER encoding.

- Two keys that sign one predicate type have separate links, so a rotation lists the old and the new key until every artifact is signed with the new one.
- A key carries no proof of the time at which it signed, so a policy trusts a key for as long as it lists the key, and the signatures of a removed key stop counting at once.
- A [tenant trust floor](tenant-floor) entry names an issuer, so it matches no key-based signer, and a layer under a floor with a signer list cannot name one.
- A cycle under `none` links no key-signed bundle.
- A release before 0.9.0 accepts only P-256 keys, so a registry or consumer of an earlier release refuses a policy that names a P-384 or an ML-DSA-87 key. Add such a key once every registry and consumer that loads the policy runs 0.9.0 or later.
- An SDK on a runtime without ML-DSA-87 refuses a policy whose rule above `none` names an ML-DSA-87 key, with `config.signature_provider_unavailable`. [Retire a P-256 key](../authors/other-environments#retire-a-p-256-key) gives the order of the steps.

### Check bundles against the policy

`podium layer show <id> --requirements` writes a registered layer's requirements, with the binding members the registry derived, as a requirements file. `podium attest check --requirements` reads the file and verifies each bundle in the layer's attestation directory against those signers, so a signing workflow or a pull-request check finds a bundle the policy would refuse before the content reaches the registry. The check reads the layer subject and the packages from the covering requirement's bundles, and it also fails for each package that an additional requirement that is not optional does not cover:

```bash
podium layer show finance --requirements > requirements.json
podium attest check --root skills --requirements requirements.json
```

[`podium attest check`](../../reference/cli#podium-attest-check) describes the check.

---

## Reference

### Derived source binding

A workflow in the layer's own repository needs no explicit binding. When a signer of a `git` layer has a URI identity that begins with the layer's repository URL followed by `/.github/workflows/`, and names no source binding and no `any_source`, the registry sets `source_repository` to the repository URL. When the signer also names no ref binding, the registry sets `source_repository_ref` to the part of the identity after its last `@`. The stored policy holds the derived members, and `podium layer show` prints them.

The registry derives the binding only from a repository URL of the form `https://<host>/<owner>/<repo>`, optionally followed by `.git` or `/` but not both, with no user information, port or empty port, query, fragment, or percent-escape, and with a host that does not end with a dot. The host is a sequence of dot-separated labels, each of ASCII letters, digits, and `-` that neither begins nor ends with `-`. The owner and repository names hold only ASCII letters, digits, `.`, `_`, and `-`, and neither is `.` or `..`. The `.git` suffix is matched in lower case alone, so a URL ending in `.GIT` derives nothing. An SSH URL or an scp-like address derives nothing, so a signer of such a layer names its binding. A URL whose letter case differs from the repository's name on the host derives a binding that matches no certificate.

### Policy rules

A registration or an update whose policy breaks one of these rules is refused with `registry.invalid_argument`, and a declared layer whose policy breaks one refuses the registry start with `config.invalid_layer_trust`:

- A `trust_mode` of `warn` or `require` needs a requirement, and a requirement needs at least one signer. At the layer endpoints an empty `trust_mode` counts as the stricter of the tenant trust floor's mode and `PODIUM_LAYER_TRUST_DEFAULT`, so while either is `warn` or `require`, a registration or an update that leaves a layer with no mode and no requirement is refused. A declared layer in that state starts, and the start log names it.
- A policy with several requirements sets `covers_layer: true` on exactly one of them, and that requirement does not set `optional: true`.
- Each entry of `trust_require_types` names an artifact type the registry knows, no entry is listed twice, and a policy that lists a type has a requirement and a `trust_mode` other than `none`.
- A signer names an `issuer` and an `identity`, and the binding rules above hold after the derivation. A [key-based signer](#key-based-signers) names a `public_key` that holds one PEM block of an ECDSA P-256, ECDSA P-384, or ML-DSA-87 key and no other member, an `instance` included.
- A signer that sets `any_source` names no source binding member, and one that sets `any_ref` names no `source_repository_ref`.
- A certificate signer's `instance` is one the registry configures.
- A `git` layer sets no `trust_layer_root`. A `trust_layer_root` neither begins nor ends with `/` and holds no empty, `.`, or `..` segment, and is valid UTF-8 with no white space, control character, or backslash.
- A requirement or a signer holds no member of another name, including one reached through a YAML alias.
- A request body or a `registry.yaml` layer entry holds no member that reads as a trust member and is none, such as `trust_mod` or `trust-mode`: a member whose name, with letters folded to lower case and each `-` read as `_`, begins with `trust`. In a layer entry this includes a key taken through a YAML merge key (`<<`), and an entry whose merge keys nest more than 16 deep is refused. A request body matches `trust_mode`, `trust_requirements`, `trust_require_types`, and `trust_layer_root` without regard to letter case and refuses one carried twice, and `trust_mode` and `trust_layer_root` refuse `null`.
- The layer endpoints refuse a trust change for a layer declared in `registry.yaml`, whose declaration sets its policy at each start. A request that restates the stored policy, such as a layer object returned as read, is admitted. A registration under a declared ID without trust members keeps the declared policy, is checked against its source type, and is refused when it changes the layer's source while the declaration holds a requirement.

An update that changes no trust member does not re-check the stored policy, so a policy whose instance was later removed from `registry.yaml` does not block an unrelated update. A layer whose empty mode `PODIUM_LAYER_TRUST_DEFAULT` resolves to `warn` or `require` and that has no requirement is logged as a warning at each start.

A policy refused because it does not meet the [tenant trust floor](tenant-floor) is refused with a message that names the floor condition. A tenant admin reads the floor, and every layer whose policy it makes invalid with its reasons, through the [trust floor read](tenant-floor#read-the-floor).

### Policy change permissions

Changing the policy of an admin-defined layer requires the tenant `admin` role, and the owner of a user-defined layer changes that layer's policy. A change is recorded on the layer's audit event with the previous and the new policy. [Trust policy updates](../../reference/cli#trust-policy-updates) in the CLI reference states how `podium layer update` replaces or keeps each member.

### Save and restore a policy

The layer object that `podium layer show <id>` prints holds the whole policy and the attested commit. `podium layer update --id <id> --restore-trust-from <file>` sends the policy of such a saved object with a [mark reset](ingest#recover-from-a-refusal) that records its attested commit, and the registry stores them in one write. A member that the saved object omits or holds as `null` is cleared. For a `local` layer the reset records no commit, because such a layer relies on the mark alone.

The command reads only the layer object of the layer that `--id` names: its `id` equals `--id` and its `source_type` is set. It exits 1 before any request for another file, such as the output of `podium layer list`, a requirements file, or the object of another layer, and for an `attested_commit` that is not 40 or 64 lowercase hexadecimal digits. [Mark reset and policy restore](../../reference/cli#mark-reset-and-policy-restore) in the CLI reference lists the flags and their refusals.
