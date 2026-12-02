---
title: Troubleshooting
nav_order: 7
description: "What each signing and attestation code means and what to do about it, indexed by where the code appears: podium layer show and podium layer reingest, a podium-mcp attestation_warning, a podium sync rejected line, a refused layer trust policy, a refused start, and a refused delivery signature."
---

# Troubleshooting

This page is for anyone who meets a signing or attestation refusal. It lists each code by the place where it appears, with its cause and the fix. The headings below name the outputs, and each table lists the codes and constraints of one output. Each code links its entry in [Error codes](../reference/error-codes), which carries the full list of constraints and `details` members. The page uses the terms of [How Podium uses them](in-podium).

---

## `podium layer show` and `podium layer reingest`

A layer's `attestation_status` and a refused `podium layer reingest` carry the code of the failed ingest check, with the constraint in `details.constraint`. `podium layer show` prints the next step for the code on standard error, and the trust detail of the web UI's layer panel shows the same next step and links the code to this section. Where the next step names a mark reset and the caller may reingest the layer, the trust detail also offers a "Reset the attestation mark" control beside the command, as [Reset the mark in the web UI](registry/ingest#reset-the-mark-in-the-web-ui) describes. [Ingest verification](registry/ingest) explains each check.

| Code | Constraint | Cause | Fix |
|:--|:--|:--|:--|
| [`ingest.attestation_missing`](../reference/error-codes#attestation-codes) | `no_bundle` | The layer's attestation directory holds no bundle. | For a `git` layer, check that the tracked ref is the signed ref, such as `podium/signed`, and that the last run of the signing workflow succeeded. For a `local` layer, check that `.podium/attestations/` holds the bundles of the last signing run. |
| [`ingest.attestation_missing`](../reference/error-codes#attestation-codes) | `no_accepted_bundle` | No signer of the covering requirement accepts a bundle. `details.bundles` lists the refused bundles with their reasons, such as `identity` or `ref_binding`. | Compare each certificate's identity, source repository, and source ref with the layer's signers. `podium attest check --requirements` prints the same reasons before a push. |
| [`ingest.attestation_missing`](../reference/error-codes#attestation-codes) | `no_layer_subject` | The accepted bundles carry no layer subject for this layer's root. | Check the `--root` the workflow passes to `podium attest`. For a `local` layer, check the layer's `trust_layer_root`. |
| [`ingest.attestation_missing`](../reference/error-codes#attestation-codes) | `incomplete` | The listed artifacts have no subject from the covering signer, so the directory is no state a signing run produced. | Compare the tip of the tracked ref with the signed ref, and run the signing workflow again. A recipe written by hand signs every file that `podium attest` writes. |
| [`ingest.attestation_mismatch`](../reference/error-codes#attestation-codes) | `layer_digest` | The tracked ref holds content that no bundle covers. With no listed subject, a `DOMAIN.md` or the `.layer-config` file differs from the signed state. For a layer that `--layer-path` loads, a changed `.layer-config` that admits fewer callers has taken effect, and one that admits more waits for a cycle that passes the layer step. | Check the last run of the signing workflow. When the `podium` version in CI differs from the registry's, compare the listed subjects with the output of `podium attest check` run with the registry's release. |
| [`ingest.attestation_stale`](../reference/error-codes#attestation-codes) | `mark` | The newest bundle on the tracked ref is older than the last accepted one. | Run the signing workflow on the current tip of the main branch. After a change of the layer's source, reset the mark with `podium layer reingest <id> --reset-attestation-mark`. |
| [`ingest.attestation_stale`](../reference/error-codes#attestation-codes) | `not_descendant` | The signed commit does not descend from the last accepted one, as after a re-run of an old workflow run. | Run the workflow on the current tip of the main branch. After a rewrite of the main branch, reset the mark with `podium layer reingest <id> --reset-attestation-mark --to-commit <sha>`, naming the new tip. |
| [`ingest.attestation_stale`](../reference/error-codes#attestation-codes) | `not_in_history` | The signed commit is not in the history of the tracked ref. | A recipe that publishes to a separate ref gives each published commit the signed commit as a parent. |
| [`ingest.attestation_stale`](../reference/error-codes#attestation-codes) | `signed_time_ahead` | A key-signed layer subject carries a signed time later than the registry's clock plus `PODIUM_ATTESTATION_SIGNED_TIME_ALLOWANCE`. | Check the clocks of the signing machine and the registry, and sign again. |
| [`ingest.attestation_invalid`](../reference/error-codes#attestation-codes) | `limits` | The attestation directory exceeds `PODIUM_ATTESTATION_MAX_BUNDLES` or `PODIUM_ATTESTATION_MAX_BYTES`. | Run the signing workflow by hand with `recover` set, which rebuilds the directory from that run's bundles. |
| [`ingest.attestation_invalid`](../reference/error-codes#attestation-codes) | `subject_name` | A package directory has a name with a control character, a white space character, or a backslash, which no subject can name. | Rename the listed directories. |
| [`ingest.attestation_invalid`](../reference/error-codes#attestation-codes) | `unreadable` | The attestation directory, or the `*.sigstore.json` entry that `details.file` names, is no directory of regular files. | Replace a directory, a dangling symbolic link, or a link to a directory with the bundle file, and run the signing workflow again. |
| [`ingest.attestation_policy_invalid`](../reference/error-codes#attestation-codes) | `no_requirements`, `unknown_instance`, `policy_rule` | The policy has no requirement under a mode above `none`, names an instance the registry no longer configures, or breaks another rule. | Update the policy with `podium layer update`, or for a declared layer, the declaration. |
| [`ingest.attestation_policy_invalid`](../reference/error-codes#attestation-codes) | `below_floor`, `missing_required_type`, `signer_outside_floor` | The policy does not meet the tenant trust floor. | Update the policy until it meets the floor, as [Tenant trust floor](registry/tenant-floor#layers-that-a-raised-floor-makes-invalid) describes. |
| [`ingest.attestation_root_stale`](../reference/error-codes#ingest) | | The registry's trusted root for the `public-good` instance is past `PODIUM_SIGSTORE_ROOT_MAX_AGE`. The code is retryable. | Check the registry's access to the Sigstore TUF repository, or set `PODIUM_ATTESTATION_TRUSTED_ROOT_FILE`. |
| [`ingest.source_unreachable`](../reference/error-codes#ingest) | `fetch_deadline` | The Git fetch reached `PODIUM_GIT_FETCH_TIMEOUT` before the history answered the lineage check, as after a rewritten history or a recreated signed ref. | Raise `PODIUM_GIT_FETCH_TIMEOUT` until a cycle reports the underlying result, or reset the mark when the cause is known. |
| [`registry.invalid_argument`](../reference/error-codes#registry) | | A reingest that resets the mark names a `to_commit` that is not a full hexadecimal commit name of 40 or 64 digits, names one for a layer whose source answers no lineage query, such as a `local` layer, or carries `to_commit` without the reset. A registry that runs no ingest pipeline for the endpoint refuses every reset. These refusals come before the registry claims the layer, so they apply no reset. The same code also answers a layer stored without a ref or a path, from the source after the claim, and that refusal leaves the reset applied. | Name the full commit of the new tip, or reset a `local` layer without a commit. For a layer without a ref or a path, register it again under its ID with `--ref` or `--local`, and read the record with `podium layer show` before resetting again. |
| [`ingest.frozen`](../reference/error-codes#ingest) | | A freeze window blocks the reingest. A window open when the request arrives refuses it before the registry claims the layer, so no reset applies. A window that opens while the cycle runs refuses it after the claim, and the reset stands. `podium layer show` and the web UI's reset confirmation report the record after the refusal. | Reset after the window closes, or override it with a justification and two distinct approvers: `--break-glass --justification <text> --approver <id> --approver <id>`, or the override that the web UI's reset confirmation offers. |
| [`ingest.attestation_missing`](../reference/error-codes#attestation-codes) | | `details.scope` is `artifact`. No accepted bundle of the requirement that `details.requirement` names, counted from zero, lists the artifact. The covering requirement's signers attest every artifact, so this is an additional requirement whose signer has not signed the artifact or lags behind the covering signer. Under `require`, and for a [required type](registry/trust-policy#required-types), the cycle drops the artifact and the reingest lists it. Under `warn`, the cycle stores the artifact with the outcome `failed`. | Run the signing workflow of that requirement's signer on the current state of the layer, so that its bundle lists the artifact. When that signer does not attest every artifact, mark the requirement `optional`. |
| [`ingest.attestation_mismatch`](../reference/error-codes#attestation-codes) | `digest` | An accepted bundle of the requirement that `details.requirement` names lists the artifact's subject name, its ID and version, with another package digest, so that signer signed other content under the same version. Under `require`, and for a [required type](registry/trust-policy#required-types), the cycle drops the artifact and the reingest lists it. Under `warn`, the cycle stores the artifact with the outcome `failed`. | Run that signer's workflow on the current state. When the `podium` version in CI differs from the registry's, compare the subject with the output of `podium attest check` run with the registry's release. |
| [`ingest.attestation_mismatch`](../reference/error-codes#attestation-codes) | `version` | An accepted bundle of the requirement that `details.requirement` names lists the artifact's ID under another version, as when that signer signed an earlier state of the layer. Under `require`, and for a [required type](registry/trust-policy#required-types), the cycle drops the artifact and the reingest lists it. Under `warn`, the cycle stores the artifact with the outcome `failed`. | Run that signer's workflow on the current state. |

A `podium layer show` line that reports dropped artifacts means the last cycle dropped artifacts that failed a requirement under `require`, or that belong to a [required type](registry/trust-policy#required-types). `podium layer reingest <id>` lists each with its code.

---

## A `podium artifact show` outcome

A served version's `attestation_outcome` is `failed` with the code of the ingest check it failed. A failure of the layer step carries `scope: "layer"`, and the layer rows of the table above apply to it. A failure of the artifact step carries `scope: "artifact"` and the requirement, and the table below lists it with the cases that appear only in an outcome. The Authorship section of the web UI's artifact viewer shows the same outcome as "Attestation failed", with the code under a sentence that states the failure, and links the code to this section.

| Code | Constraint | Cause | Fix |
|:--|:--|:--|:--|
| [`ingest.attestation_missing`](../reference/error-codes#attestation-codes) | | `details.scope` is `artifact`. No accepted bundle of the requirement that `details.requirement` names, counted from zero, lists the artifact. The covering requirement's signers attest every artifact, so this is an additional requirement whose signer has not signed the artifact or lags behind the covering signer. The version is served with the outcome `failed`. | Run the signing workflow of that requirement's signer on the current state of the layer, so that its bundle lists the artifact. When that signer does not attest every artifact, mark the requirement `optional`. |
| [`ingest.attestation_mismatch`](../reference/error-codes#attestation-codes) | `digest` | An accepted bundle of the requirement that `details.requirement` names lists the artifact's subject name, its ID and version, with another package digest, so that signer signed other content under the same version. The version is served with the outcome `failed`. | Run that signer's workflow on the current state. When the `podium` version in CI differs from the registry's, compare the subject with the output of `podium attest check` run with the registry's release. |
| [`ingest.attestation_mismatch`](../reference/error-codes#attestation-codes) | `version` | An accepted bundle of the requirement that `details.requirement` names lists the artifact's ID under another version, as when that signer signed an earlier state of the layer. The version is served with the outcome `failed`. | Run that signer's workflow on the current state. |
| [`ingest.attestation_missing`](../reference/error-codes#attestation-codes) | `link_downgraded` | A re-evaluation after a change of the layer's trust policy, of a trusted root, or of the tenant trust floor left a requirement with no verified link for the version. The version keeps serving. | The next cycle that passes the layer step links the version again. Run the signing workflow for a signer the current policy accepts, or restore the signer to the policy. |
| [`ingest.attestation_policy_invalid`](../reference/error-codes#attestation-codes) | | The layer's policy is invalid now, so its `verified` versions are served as `failed`. | Repair the policy, or lower the floor. The stored outcome is served again afterwards. |

---

## A `podium-mcp` `attestation_warning`

`podium-mcp` places a failed check in the `attestation_warning` member of the load result under `warn`, and refuses the load with the same code under `require`. Notices about the policy sources appear there under every mode. [Consumer attestation policy](consumers/attestation-policy) explains the policy.

| Code | Constraint | Cause | Fix |
|:--|:--|:--|:--|
| [`materialize.attestation_untrusted`](../reference/error-codes#materialize) | `signer` | No bundle comes from a signer the matching rule lists. | Compare the rule's signers with the signer `podium artifact show` prints for the version. |
| [`materialize.attestation_untrusted`](../reference/error-codes#materialize) | `no_rule`, `no_requirements`, `user_rule` | No rule matches the ID under a default above `none`, the rule holds no requirement, or a user mode of `require` has no rule of the user's own policy to meet. | Add a rule for the ID to the user's policy file. |
| [`materialize.attestation_untrusted`](../reference/error-codes#materialize) | `overlay` | A workspace overlay package for an ID that the user sources resolve to `require` was not applied. The registry's record was loaded under the check. | Set `defaults.attestation.overlay: allow` in `~/.podium/sync.yaml` when the overlay is trusted. |
| [`materialize.attestation_missing`](../reference/error-codes#materialize) | | The record carries no usable attestation reference, the registry holds none of the bundles, or a bundle is not cached under `offline-only`. | Check the layer's outcome with `podium artifact show`. Under `offline-only`, load the record once online. |
| [`materialize.attestation_mismatch`](../reference/error-codes#materialize) | `subject`, `predicate_type` | No accepted bundle lists the record's package digest, or a bundle carries another predicate type than the requirement names. | Compare the `package_digest` that `podium artifact show` prints with the subjects of the layer's bundles. |
| [`materialize.attestation_invalid`](../reference/error-codes#materialize) | `fetch`, `limits`, a refusal reason | A bundle fetch failed or returned other bytes, a bundle is too large, or a bundle failed verification. | Check the registry's reachability and `PODIUM_ATTESTATION_FETCH_TIMEOUT`. A refusal reason, such as `chain` or `time`, names the failed condition. |
| [`materialize.attestation_root_stale`](../reference/error-codes#materialize) | | The consumer's `public-good` root is past its maximum age. The code is retryable. | Let a refresh run, or name a current root with `trusted_root_file`. |
| [`config.attestation_policy_unavailable`](../reference/error-codes#config) | `user_home` | The account database has no home for the user of the process, so no user file was read. | Put the policy in the machine file, and name the registry with `PODIUM_REGISTRY` or `--registry`. |
| [`config.attestation_policy_unavailable`](../reference/error-codes#config) | `machine_file` | The machine file exists and fails its ownership check, so it was ignored. | Make the file and its directories owned by root or an administrator and writable by no other user. |
| [`config.attestation_policy_unavailable`](../reference/error-codes#config) | `workspace_file` | A workspace `sync.yaml` that failed to load lies in an ancestor directory, is a link, or belongs to another user, so it was ignored. | Remove or repair the file. |

---

## A `podium sync` `rejected:` line

A workspace sync writes nothing of a refused record, keeps its earlier output, and exits 1. The `rejected:` line names the ID, the code, and the constraint. [Attestation in `podium sync`](consumers/podium-sync) explains the run.

| Code | Constraint | Cause | Fix |
|:--|:--|:--|:--|
| [`materialize.attestation_untrusted`](../reference/error-codes#materialize) | `signer` | No bundle comes from a signer the matching rule lists. | Compare the rule's signers with the signer `podium verify <id>` prints. |
| [`materialize.attestation_untrusted`](../reference/error-codes#materialize) | `pinned_signer` | Under `pin_signers`, the record's signers differ from those its prior lock entries record. | To accept the new signer, remove the artifact's entries from the lock, or run one sync without `pin_signers`. |
| [`materialize.request_mismatch`](../reference/error-codes#materialize) | `id`, `version`, `content_hash`, `id_form`, `resource_path`, `duplicate_id` | The record does not answer the request, an ID or resource path is not well formed, or the sync manifest lists an ID twice. No mode reduces it to a warning. | Rename an artifact or resource whose name is not portable. A record of another ID comes from a misbehaving registry. |
| [`materialize.output_conflict`](../reference/error-codes#materialize) | `file`, `entry`, `directory`, `reserved_path` | Two IDs under different rules contest one output, or the output would lie under `.podium/` or `.git`. | Rename one artifact or narrow the target's scope. `podium output release <id> --target <dir>` ends a hold that a removed `require` ID keeps. |
| [`materialize.attestation_mismatch`](../reference/error-codes#materialize) | `layer_digest`, `layer_root_unlisted` | A filesystem-source sync found no bundle with the layer digest, or `layer_roots` lists no root for the artifact's layer. | Add the layer to `defaults.attestation.layer_roots` in `~/.podium/sync.yaml`, as [A filesystem registry](consumers/podium-sync#a-filesystem-registry) describes. |

A run that exits 2 with `config.attestation_policy_unavailable` loaded no policy: a policy file did not load, or a `defaults.attestation` block holds an unknown key or a value of another type. The message names the cause.

---

## A refused layer trust policy

`podium layer register`, `podium layer update`, and the Trust section of the web UI's register and edit dialogs send a layer's trust policy to the layer endpoints. The registry refuses a policy it cannot store with `registry.invalid_argument` and a message that names the member and the rule, and it stores nothing. The Trust section states the message under the requirements field, with the code linked to this section, and states the refusal of a rule that the policy decides alone before the dialog sends anything.

| Code | Constraint | Cause | Fix |
|:--|:--|:--|:--|
| [`registry.invalid_argument`](../reference/error-codes#registry) | | The policy breaks a [policy rule](registry/trust-policy#policy-rules), such as a `warn` or `require` mode with no requirement, several requirements with no covering one, a signer with a URI identity and no source binding, or an instance the registry does not configure. | Change the member the message names. A workflow outside the layer's own repository names its binding, as [Derived source binding](registry/trust-policy#derived-source-binding) describes. |
| [`registry.invalid_argument`](../reference/error-codes#registry) | | The policy does not meet the tenant trust floor, and the message names the floor rule. | Raise the mode, list the required types, or name a signer the floor admits, as [Tenant trust floor](registry/tenant-floor#layers-that-a-raised-floor-makes-invalid) describes. |
| [`registry.invalid_argument`](../reference/error-codes#registry) | | The layer is declared in `registry.yaml`, which sets its trust policy at each start. | Change the declaration and restart the registry. |
| [`registry.invalid_argument`](../reference/error-codes#registry) | `trust_requirements_changed` | Another writer changed the layer's requirements after `podium layer update` or the edit dialog read them. | Run `podium layer update` again, which reads the layer before it sends. The edit dialog reads the layer again on this refusal and shows the stored requirements with a statement that they changed: make the change again on them and save. |

---

## A refused start

| Code | Where | Cause | Fix |
|:--|:--|:--|:--|
| [`config.invalid_layer_trust`](../reference/error-codes#config) | Registry | A declared layer's trust policy, `PODIUM_LAYER_TRUST_DEFAULT`, or the trust floor setting breaks a rule, or `--layer-path` layers lack a requirements file under a default above `none`. | Repair the value the message names. [Policy rules](registry/trust-policy#policy-rules) lists the rules. |
| [`config.invalid`](../reference/error-codes#configinvalid-causes) | Registry | A trusted root file, a `sigstore.instances` entry, or an attestation setting such as `PODIUM_ATTESTATION_MAX_BYTES` holds a value the registry cannot use. | Repair the value the message names. [Configuration → Author attestation](../reference/configuration#author-attestation) lists the settings. |
| [`config.attestation_policy_unavailable`](../reference/error-codes#config) | `podium-mcp` | A policy file does not load, or a user `sync.yaml` does not parse or holds an unknown key. | [Start refusals of `podium-mcp`](consumers/attestation-policy#start-refusals-of-podium-mcp) lists each case. |
| [`config.signature_provider_unavailable`](../reference/error-codes#configsignature_provider_unavailable-causes) | `podium-mcp`, `podium sync`, an SDK | The signature policy is `always` and no usable verification key resolves. | Give the consumer the registry's public key, as [Verify deliveries](consumers/deliveries#set-up-the-key-set) describes. |

---

## A refused delivery signature

| Code | Cause | Fix |
|:--|:--|:--|
| [`materialize.signature_invalid`](../reference/error-codes#materializesignature_invalid-causes) | The delivery signature does not verify under the consumer's key set, as when the consumer lacks the key the registry signs under. | Add the registry's current key to the consumer's set. [Signing failures](registry/delivery-keys#signing-failures) covers the registry side. |
| [`materialize.signature_missing`](../reference/error-codes#materialize) | The record carries no signature under the policy `always`. | [Loads fail with `materialize.signature_missing`](registry/delivery-keys#loads-fail-with-materializesignature_missing) gives the fix. |
| [`materialize.content_hash_mismatch`](../reference/error-codes#materializecontent_hash_mismatch-causes) | The delivery hash recomputed from the received bytes differs from the served one, or a fetched body does not match its content hash. | The record changed between the registry and the consumer. Check proxies and caches on the path. |
| [`materialize.stale_resolution`](../reference/error-codes#materializestale_resolution-details) | `podium-mcp` received a `latest` version older than one it already accepted. | [Stale `latest` protection](consumers/deliveries#stale-latest-protection) states when to reset the marks. |
