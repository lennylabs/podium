---
title: Consumer attestation policy
nav_order: 2
description: "Describes the policy file that podium-mcp, podium sync, podium verify, and the SDKs use to check author attestations, the sources each consumer reads, and how to set a policy that a cloned repository cannot lower."
---

# Consumer attestation policy

A consumer attestation policy assigns artifact IDs a mode and the signers whose bundles count before a consumer returns an artifact or writes it to disk, and the MCP server `podium-mcp`, `podium sync`, `podium verify`, and the SDKs read the same policy file format. The terms are defined in [Signing paths and terms](../in-podium), and the delivery signature, which a consumer checks before the policy, is described in [Verify deliveries](deliveries).

---

## Set a policy

A consumer fetches the bundles that the registry links to a record and verifies them under the signers that the policy names. A registry that serves other content, or that trusts other signers, therefore fails the check. The registry's own check at ingest is described in [Ingest verification](../registry/ingest). The steps below use the example layer `finance`, signed by the workflow of `acme/finance-skills`.

### 1. Write a policy file

A policy file is JSON. Each rule names the artifact IDs it covers, a mode, and the signers whose bundles count:

```json
{
  "version": 1,
  "rules": [
    {
      "ids": ["finance/**"],
      "mode": "require",
      "requirements": [
        {
          "signers": [
            {
              "issuer": "https://token.actions.githubusercontent.com",
              "identity": "https://github.com/acme/finance-skills/.github/workflows/podium-attest.yml@refs/heads/main",
              "source_repository_id": "123456",
              "source_repository_ref": "refs/heads/main"
            }
          ]
        }
      ]
    }
  ]
}
```

The signer has the form of a [layer trust policy](../registry/trust-policy#the-policy) signer, and `podium layer show finance` prints the signer the registry uses. A consumer derives no source binding, so a signer whose identity is a URI names its binding explicitly. Save the file as `~/.podium/acme-policy.json`.

### 2. Name the policy file in the user's `sync.yaml`

```yaml
# ~/.podium/sync.yaml
defaults:
  attestation:
    policy_file: acme-policy.json
```

A relative `policy_file` resolves against the directory of the `sync.yaml` that names it, here `~/.podium/`. The file in the account home is a user source, which a repository the user clones cannot lower, as [Policy sources](#policy-sources) describes.

### 3. Confirm the setup

Run `podium verify`, which reads the registry from `--registry` or `PODIUM_REGISTRY`:

```bash
podium verify --registry https://podium.acme.com finance/close-books
```

The command loads the policy that `podium sync` loads and reports the attestation check on standard output:

```text
request binding: ok
attestation: mode require
attestation: ok
package_digest: sha256:9f8e…
requirement 1: bundle sha256:5a6b… signer instance="public-good" issuer="https://token.actions.githubusercontent.com" identity="…" attested_time=2026-11-20T10:00:00Z
```

A refused record prints `attestation: refused:` with the code and exits 1. `podium-mcp` reads the same file at its next start. Under `warn` it delivers a record that fails and places the failure in the `attestation_warning` member of the result, for example `finance/close-books: materialize.attestation_untrusted (constraint signer)`.

---

## Checks run by `podium-mcp`

On every `load_artifact` call, every `resources/read`, and every delivery from its content cache, `podium-mcp` runs these checks after the delivery check:

- The requested ID must meet the well-formed rule: it is a sequence of
  portable names separated by `/`, with no `.` or `..` segment, no segment
  that begins with `.`, and no name that Windows or macOS resolves to another
  one, such as `GIT~1`. The server refuses a malformed ID before it sends the
  request.
- The record that the registry returned must meet the request binding: it has
  the requested ID and meets the requested version. The server trims
  surrounding white space from the `id` and `version` arguments before it
  sends them.
- When the policy resolves the requested ID to `warn` or `require`, the server
  runs the attestation check. It fetches the bundles that the record
  references from `GET /v1/attestations/{digest}`, verifies them under the
  signers of the matching rules, and checks that a bundle lists the record's
  package digest.

The well-formed rule and the request binding apply under every policy, including no policy. A failure of the attestation check refuses the load under `require`, and under `warn` it becomes the `attestation_warning` of the result.

The server keeps each fetched bundle under `${PODIUM_CACHE_DIR}/attestations/`, and it checks a cached record again on each delivery. It keeps a bundle under the registry, the `PODIUM_TENANT_ID` value, and the identity of the credential that fetched it, as it keeps resolutions, and it reads a bundle only for the same registry, tenant, and identity. The registry withholds a bundle from a caller who cannot see a version the bundle names, so a `podium-mcp` that runs as another identity over the same cache directory fetches the bundle under its own credential and does not verify from the first identity's copy. When `podium-mcp` cannot read its credential, as when the keychain refuses the read, it reads no cached bundle. Under `PODIUM_CACHE_MODE=offline-only`, a record whose bundles are not cached is refused with `materialize.attestation_missing`. Each bundle fetch has a deadline of 30 seconds, which `PODIUM_ATTESTATION_FETCH_TIMEOUT` changes.

[Attestation in `podium sync`](podium-sync) covers what `podium sync` and a marketplace render check, and [Verification in the SDKs](sdks) covers the SDKs.

---

## Policy file format

Rules are matched in file order against the requested ID, and the first rule whose pattern matches applies. In a pattern, `*` matches one ID segment and `**` matches zero or more. A file can list instances besides the built-in `public-good`, each with its trusted root file, for signers of GitHub's instance for private repositories or of a self-hosted instance:

```json
{
  "version": 1,
  "instances": [
    {
      "name": "github",
      "trusted_root_file": "github-trusted-root.json",
      "transparency_log": "none",
      "certificate_transparency": "none"
    }
  ],
  "rules": [
    {"ids": ["personal/**"], "mode": "none"},
    {
      "ids": ["**"],
      "mode": "require",
      "requirements": [
        {
          "signers": [
            {
              "issuer": "https://token.actions.githubusercontent.com",
              "identity": "https://github.com/acme/.github/.github/workflows/podium-attest.yml@refs/heads/main",
              "source_repository_owner": "https://github.com/acme",
              "source_repository_ref": "refs/heads/main",
              "instance": "github"
            }
          ]
        }
      ]
    }
  ]
}
```

A relative `trusted_root_file` resolves against the directory of the policy file. The `public-good` instance is built in, and no file defines it. A requirement can name a `predicate_type`, and a consumer reads the `signers` and the `predicate_type` of a requirement and ignores `covers_layer` and `optional`.

A signer can name a `public_key` in place of an issuer and an identity: an ECDSA P-256, ECDSA P-384, or ML-DSA-87 key, as [Key-based signers](../registry/trust-policy#key-based-signers) describes. An SDK on a runtime without ML-DSA-87 refuses a policy whose rule above `none` names an ML-DSA-87 key, with `config.signature_provider_unavailable`; [The SDKs](sdks) lists the runtime requirement.

### Timestamp option

An instance object takes `timestamp`, and the top-level member `public_good` takes `timestamp` for the built-in `public-good` instance. Each is `optional`, the default, or `required`:

```json
{
  "version": 1,
  "public_good": {"timestamp": "required"},
  "instances": [
    {
      "name": "acme-sigstore",
      "trusted_root_file": "acme-trusted-root.json",
      "transparency_log": "required",
      "timestamp": "required"
    }
  ],
  "rules": []
}
```

Under `required` a consumer does not accept the integrated time of a Rekor v1 signed entry timestamp as the time of a certificate-signed bundle, so the bundle needs an RFC 3161 timestamp, and one without is refused with `materialize.attestation_invalid` and the reason `time`. [Configuration → Timestamp option](../../reference/configuration#timestamp-option) explains why and what the option refuses today, such as GitHub Actions provenance for public repositories.

- `public_good.timestamp: required` in any policy file that a consumer loads applies to every rule that names `public-good`, a file that a repository source names included, so the strictest file wins.
- The `timestamp` of an instance object applies to the rules of the file that lists the instance.
- A `podium sync` or SDK release before 0.9.0 refuses a policy file that holds either member, because a policy file refuses unknown members. A team adds the option once every member runs 0.9.0 or later.

### Cryptography profile

Under `PODIUM_CRYPTO_PROFILE=cnsa2`, a consumer accepts a bundle for a certificate signer or an ECDSA P-256 key-based signer only when `PODIUM_CRYPTO_EXCEPTIONS` names `attestation`, and for an ECDSA P-384 key-based signer only with `attestation` or `attestation:cnsa1`. An ML-DSA-87 key-based signer needs no entry. Unless the entries name `attestation`, a bundle of an ML-DSA-87 or P-384 signer counts only when every subject of its statement carries a `sha384` digest, which `podium attest` writes.

- A signer that a policy file names and the profile refuses refuses the start of `podium-mcp`, and a `podium sync` or `podium verify` invocation, with `config.crypto_profile_violation`.
- When the profile keeps a bundle from meeting a requirement, the check fails with `materialize.crypto_profile_violation` and `details.surface` `attestation`. Under `warn` the failure is a warning, as every failure of the check is.

[Refusals at use](../../reference/configuration#refusals-at-use) lists every refusal of the profile.

---

## Policy sources

A consumer combines every source that sets a policy, and none replaces another. Each source is a **user source**, which the user of the machine or its administrator sets, or a **repository source**, which a repository the user works in can set. The strictest default mode among the sources applies to an ID that no rule matches.

A repository source can make the policy stricter. It cannot lower the mode that the user sources give an ID, and it cannot meet a user's `require` rule with signers of its own. To set a policy that a cloned repository cannot lower, name the policy file in `~/.podium/sync.yaml` or in the machine file, as [Set a policy](#set-a-policy) does.

### `podium-mcp`

| Source | Who can set it | Settings |
|:--|:--|:--|
| `~/.podium/sync.yaml` under the account home | The user | `defaults.attestation.policy`, `policy_file`, `trusted_root_file`, `root_max_age`, and `overlay` |
| The machine file | An administrator | The same keys |
| Flags and the configuration file of `podium-mcp` | A repository | `--attestation-policy` and `--attestation-policy-file` |
| The environment of `podium-mcp` | A repository | `PODIUM_ATTESTATION_POLICY` and `PODIUM_ATTESTATION_POLICY_FILE` |
| The workspace `.podium/sync.yaml` and `sync.local.yaml` | A repository | `defaults.attestation.policy` and `policy_file` |

Harnesses read the flags and the environment of `podium-mcp` from project files that a repository commits, such as a project-level `.mcp.json`, so every setting of the server itself counts as a repository source. In a workspace `sync.yaml`, the server ignores `trusted_root_file`, `root_max_age`, `overlay`, and `layer_roots` and names them on standard error.

### `podium sync` and `podium verify`

| Source | Kind | Settings |
|:--|:--|:--|
| The environment of the process | User source | `PODIUM_ATTESTATION_POLICY` (a default mode) and `PODIUM_ATTESTATION_POLICY_FILE` (a policy file, relative to the working directory) |
| `~/.podium/sync.yaml` | User source | The `defaults.attestation` block |
| The machine file, `/etc/podium/sync.yaml` on Linux and macOS and `podium\sync.yaml` under `ProgramData` on Windows | User source | The `defaults.attestation` block, read only when the file passes its [ownership check](#the-machine-file) |
| The workspace `.podium/sync.yaml` and `.podium/sync.local.yaml` | Repository source | The `defaults.attestation` block |

The environment of a `podium sync` run is a user source, because the user or the CI job that starts the run sets it. A default mode that a user source sets is a floor on every rule of a file that a workspace file names, so a committed `sync.yaml` adds requirements and lowers no mode. The full `defaults.attestation` block reads as follows:

```yaml
# ~/.podium/sync.yaml
defaults:
  attestation:
    policy: require              # none | warn | require
    policy_file: acme-policy.json # relative to this file's directory
    trusted_root_file: github-root.json
    root_max_age: 2160h
    overlay: deny                # allow | deny
    layer_roots:
      team-agents: agents        # filesystem-source layer ID: signed root
    pin_signers: true
```

[Attestation in `podium sync`](podium-sync) describes `layer_roots`, which a filesystem-source sync reads, and `pin_signers`, which pins the signers the lock records. [`podium sync` and `podium verify` settings](#podium-sync-and-podium-verify-settings) states the rules of each key.

### The SDKs

The Python and TypeScript SDKs read policy files of the same format from constructor arguments, the environment, `~/.podium/sync.yaml`, and the workspace `sync.yaml` files. [Verification in the SDKs](sdks) lists their sources and how they take the `public-good` trusted root.

---

## Other setups

### The machine file

The machine file is `/etc/podium/sync.yaml` on Linux and macOS, and
`podium\sync.yaml` under the `ProgramData` folder on Windows. It holds the same
`defaults.attestation` keys and lets a container image or a managed machine
carry a policy for every user. `podium-mcp` and `podium sync` read it, and the SDKs
do not. A consumer reads it only when no other user can change it:

- On Linux and macOS, root owns the file, each directory of its resolved path,
  and each symbolic link on the way, and no other user can write any of them.
  A group write bit is accepted only for gid 0. Keep the file and its
  directories free of POSIX ACLs that grant write access, because the check
  does not read ACLs.
- On Windows, `SYSTEM` or `Administrators` owns the `podium` folder and the
  file, their DACLs grant write rights only to `SYSTEM`, `Administrators`, and
  `TrustedInstaller`, and the folder's DACL is protected from inheritance. An
  inherit-only entry that grants a write right to another SID also fails the
  check, although it grants nothing on the file itself; remove such entries.

A machine file that exists and fails the check is ignored, named on standard
error, and reported as `config.attestation_policy_unavailable (constraint
machine_file)`: by `podium-mcp` in every load result, and by `podium sync` on standard error. An absent file is not reported.

### The account home of `podium-mcp`

`podium-mcp` reads `~/.podium/sync.yaml`, including `defaults.registry`, from
the home directory that the account database records for the user of the
process. It does not read `HOME`, `USERPROFILE`, or an `XDG_*` variable, which
a project `.mcp.json` can set.

On Linux, the release binaries take the account home from `/etc/passwd`.
An account that exists only in LDAP, SSSD, or another directory service has
no account home for `podium-mcp`: each load result carries the `user_home`
notice, and the server reads none of that user's `~/.podium/sync.yaml`,
including `defaults.registry`. The server does not fall back to `HOME`,
because the environment of an MCP server can come from workspace
configuration. On such a host, put the protective policy in the machine file
`/etc/podium/sync.yaml`, and name the registry with `PODIUM_REGISTRY` or
`--registry` in the harness's server entry. When the account database has no entry for the
user, as in a container that runs under an unlisted user ID, the server reads
no user file, names the failure on standard error, and adds
`config.attestation_policy_unavailable (constraint user_home)` to the
`attestation_warning` member of every load result.

### The workspace overlay

A repository can commit `.podium/overlay/`. A consumer does not apply an
overlay package whose ID the user sources resolve to `require`: it loads that ID from the registry under the attestation check, and `podium-mcp`
reports `materialize.attestation_untrusted (constraint overlay)` in the
result. `overlay: allow` in `~/.podium/sync.yaml` or the machine file applies
the overlay for every ID, and `overlay: deny` applies it for none. When both
files set the key, `deny` wins. `podium-mcp` skips an overlay package whose ID or
resource path is not well formed, under every policy.

---

## Trusted roots

A signer of the `public-good` instance verifies, in `podium-mcp` and `podium sync`, under the root that the consumer refreshes through the Sigstore TUF repository into `~/.podium/sigstore/public-good/` under the account home, with the maximum age that `root_max_age` sets (90 days by default), or under a root file that a user source names. A repository source cannot name a certificate authority it holds for a rule the user wrote.

For `podium-mcp`:

- A rule of a user-source file verifies the `public-good` instance against the root that its own `sync.yaml` names in `trusted_root_file`, or against the refreshed root.
- `PODIUM_ATTESTATION_TRUSTED_ROOT_FILE`, `PODIUM_SIGSTORE_ROOT_MAX_AGE`, `PODIUM_SIGSTORE_ROOT_REFRESH`, and `PODIUM_SIGSTORE_ROOT_REFRESH_TIMEOUT` apply only to the rules of repository-source files, because the environment of `podium-mcp` is a repository source.
- With no account home, the server keeps the refreshed root in memory and writes nothing. The copy on disk is used only when the TUF metadata cached beside it verifies it.

For `podium sync` and `podium verify`, whose environment is a user source:

- The `public-good` root settings of the environment (`PODIUM_ATTESTATION_TRUSTED_ROOT_FILE`, `PODIUM_SIGSTORE_ROOT_MAX_AGE`, and `PODIUM_SIGSTORE_ROOT_REFRESH_TIMEOUT`) apply to every rule.
- Without them, a rule that names `public-good` verifies under the root the run refreshes through TUF into `~/.podium/sigstore/public-good/`, and the rules of the policy file of `~/.podium/sync.yaml` use its `trusted_root_file` and `root_max_age` when it sets them.
- The rules of the policy file of the machine file verify under the `trusted_root_file` and `root_max_age` of the machine file alone, and the environment does not change them.

A signer of another instance verifies under the `trusted_root_file` that the policy file lists for that instance. [Configuration → Author attestation](../../reference/configuration#author-attestation) lists the root settings.

---

## Reference

### The `sync.yaml` schema of user files

The user's file and the machine file accept only the keys of the `sync.yaml`
schema: `defaults`, `listing_budgets`, `profiles`, and `targets` at the top
level, and the documented keys under `defaults`. An unknown top-level key, or
an unknown key under `defaults`, refuses the start of `podium-mcp` and the run
of `podium sync`, and the error names the key. A block written as a top-level
`attestation:` or as `defaults.attestations:` therefore fails with an error
and is not dropped.

### `podium sync` and `podium verify` settings

- `trusted_root_file`, `root_max_age`, `overlay`, and `layer_roots` take
  effect from `~/.podium/sync.yaml` and the machine file alone. A workspace
  file that sets one of them is named on standard error, and the key is
  ignored. A repository that could map a layer to another root would make the
  signed content of that root meet a user's `require`.
- Where both user files set `overlay`, `deny` applies. The `layer_roots` of
  both files apply together, and a layer that the two files map to different
  roots refuses the run with `config.attestation_policy_unavailable`.
- A machine file that passes its ownership check and does not parse refuses the run.
- `pin_signers` takes effect when any file sets it to `true`.
- A workspace at the home directory is read once, as the user's file, and its
  `sync.local.yaml` is not read.
- A block that is not a mapping, a key of another name, a value of another
  type, and a policy file that does not load each refuse the run with
  `config.attestation_policy_unavailable` and exit status 2, and
  `podium sync --check` loads the policy as well. An empty value is a value of
  another type: `policy: ""`, `policy_file: ""`, `trusted_root_file: ""`, and
  `root_max_age: ""` each refuse the run, and no surrounding whitespace is
  removed from a value.

### Start refusals of `podium-mcp`

`podium-mcp` refuses to start with `config.attestation_policy_unavailable`
in each of these cases:

- A policy file that a source names cannot be read or is invalid.
- `~/.podium/sync.yaml` cannot be read, does not parse, holds a YAML anchor
  or alias, or holds an unknown key.
- A workspace `sync.yaml` or `sync.local.yaml` cannot be read, does not
  parse, or holds a YAML anchor or alias. This applies only to the user's own
  file in the working directory.
- A `sync.yaml` holds a `defaults.attestation` block with an unknown key or a
  value of the wrong type, an empty string included. For a workspace file, this
  applies only to the user's own file in the working directory.
- The machine file passes its check and does not parse or holds a YAML
  anchor or alias.
- Under a policy above `none`, `PODIUM_ATTESTATION_TRUSTED_ROOT_FILE` cannot be
  loaded or a root setting is not a valid duration.

A workspace file that fails any of these checks, but lies in an ancestor
directory, is a symbolic link or under a linked `.podium`, or is owned by
another user, is ignored and reported as
`config.attestation_policy_unavailable (constraint workspace_file)` in each
load result, because another local user can place such a file, as in
`/tmp/.podium/`. [Error codes](../../reference/error-codes#materialize) lists
the refusals of a load.
