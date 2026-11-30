---
title: Sign a layer and require it
nav_order: 3
description: "A walkthrough from an unsigned layer to a consumer that checks its authors: write the signing workflow with podium attest init, register the layer under warn with the github-actions preset, check the attestation record, switch to require, and set a consumer policy that podium verify applies."
---

# Sign a layer and require it

This tutorial is for a team adopting author attestation for the first time. It takes one layer from unsigned content to a registry that refuses unsigned changes and a workstation that checks the authors itself. Each step names its command and what a passing result prints. When it is finished, the layer `finance` from the public repository `acme/finance-skills` is signed on every push, the registry refuses unsigned changes to it, and the workstation verifies its signatures under the team's own policy. Read [Basic concepts](concepts) and [How Podium uses them](in-podium) first.

The tutorial uses `warn` before `require`, so no step refuses content while signing is being set up.

---

## Prerequisites

- The repository is public and on `github.com`, and its artifacts sit under `skills/`. An artifact's ID is its path below that root, so the artifact `finance/close-books` lives in `skills/finance/close-books/`.
- `podium` 0.8.0 or later is installed, and `PODIUM_REGISTRY` names the registry.
- The person who follows the tutorial can register layers on the registry, or works with the registry operator for steps 3 and 5.
- The workstation verifies the registry's delivery signatures, as [Verify deliveries](consumers/deliveries#set-up-the-key-set) describes.

---

## 1. Write the signing workflow

At the top of a working tree of the repository, run:

```bash
podium attest init --root skills
```

The command writes the workflow and prints the registration command:

```text
Wrote .github/workflows/podium-attest.yml
Commit the file and push it to main. Then register the layer:
  podium layer register --id <id> --repo https://github.com/acme/finance-skills --root skills --trust-preset github-actions
```

[Sign on GitHub Actions](authors/github-actions#how-the-workflow-runs) explains each job of the workflow.

## 2. Push the workflow

```bash
git add .github/workflows/podium-attest.yml
git commit -m "Sign the Podium layer"
git push origin main
```

The push starts the first run. When it finishes, its summary ends with `podium-attest signed <commit> and pushed <commit> to podium/signed`, and the repository has a `podium/signed` branch that holds the content and its bundles under `skills/.podium/attestations/`.

## 3. Register the layer under `warn`

```bash
podium layer register --id finance --repo https://github.com/acme/finance-skills --root skills \
  --trust-preset github-actions --trust warn
```

The command prints the policy it resolved on standard error before it registers:

```text
trust preset github-actions resolved for acme/finance-skills:
{
  "ref": "podium/signed",
  "trust_mode": "warn",
  "trust_requirements": [
    {
      "signers": [
        {
          "issuer": "https://token.actions.githubusercontent.com",
          "identity": "https://github.com/acme/finance-skills/.github/workflows/podium-attest.yml@refs/heads/main",
          "source_repository": "https://github.com/acme/finance-skills",
          "source_repository_id": "123456",
          "source_repository_owner_id": "7890",
          "source_repository_ref": "refs/heads/main"
        }
      ]
    }
  ]
}
```

Configure the webhook the registration prints on the repository, as [Keeping layers current](../deployment/content/layer-sources#keeping-layers-current) describes, so each push to `podium/signed` starts an ingest. A layer that is already registered gets the same policy from `podium layer update`, which takes no `--trust-preset`: pass `--ref podium/signed`, `--trust warn`, a `--trust-signer` with the issuer and the identity above, and `--trust-source-repository https://github.com/acme/finance-skills`, `--trust-source-repository-id`, `--trust-source-owner-id`, and `--trust-source-repository-ref` with the values above, so the stored policy equals the one the preset stores, as [Trust policy flags](../reference/cli#trust-policy-flags) describes.

## 4. Check the result of the ingest

```bash
podium layer reingest finance
podium layer show finance
```

The layer object that `podium layer show` prints carries the policy and the attestation record, which holds the result of the last ingest:

```text
  "trust_mode": "warn",
  "attestation_status": "ok",
```

`"attestation_status": "ok"` means the bundles met the policy. Under `warn` any other status is recorded while the content is still ingested, and `podium layer show` prints the next step on standard error. [Troubleshooting](troubleshooting#podium-layer-show-and-podium-layer-reingest) lists each code. Fix every status before the next step.

## 5. Switch to `require`

```bash
podium layer update --id finance --trust require
```

The update keeps the requirement and changes the mode. From now on, an ingest whose bundles do not meet the policy is refused, and the registry keeps serving the versions it already holds. Run `podium layer show finance` again to see `"trust_mode": "require"`.

## 6. Check a served artifact

```bash
podium artifact show finance/close-books
```

The command prints the registry's verdict and the bundles linked to the version on standard error:

```text
attestation_outcome: "verified" evaluated_at="2026-11-20T10:05:00Z"
attestation: "sha256:5a6b…" "verified" predicate_type="https://slsa.dev/provenance/v1" instance="public-good" issuer="https://token.actions.githubusercontent.com" identity="https://github.com/acme/finance-skills/.github/workflows/podium-attest.yml@refs/heads/main" attested_at="2026-11-20T10:00:00Z"
```

This is the registry's own check. The next steps add a check on the workstation that does not depend on it.

## 7. Set a consumer policy

Write `~/.podium/acme-policy.json`, with the signer the registry printed in step 3:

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

Name it in `~/.podium/sync.yaml`, which a cloned repository cannot override:

```yaml
defaults:
  attestation:
    policy_file: acme-policy.json
```

## 8. Check with `podium verify`

```bash
podium verify finance/close-books
```

`podium verify` loads the policy, fetches the linked bundles from the registry, and verifies them on the workstation:

```text
request binding: ok
attestation: mode require
attestation: ok
package_digest: sha256:9f8e…
requirement 1: bundle sha256:5a6b… signer instance="public-good" issuer="https://token.actions.githubusercontent.com" identity="https://github.com/acme/finance-skills/.github/workflows/podium-attest.yml@refs/heads/main" attested_time=2026-11-20T10:00:00Z
```

`podium-mcp`, `podium sync`, and the SDKs read the same file, so every consumer on the workstation now refuses a `finance` artifact that the workflow did not sign.

---

## Next steps

- [Sign on GitHub Actions](authors/github-actions) covers a second signer, an organization-wide workflow, and private repositories.
- [Layer trust policy](registry/trust-policy) covers several requirements and the `trust_require_types` that enforce chosen types under `warn`.
- [Consumer attestation policy](consumers/attestation-policy) covers the policy sources, the machine file, and the trusted roots.
