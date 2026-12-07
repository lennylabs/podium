---
title: Ingest verification
nav_order: 3
description: "Describes the checks the registry runs on each ingest of a layer under warn or require, the attestation record it writes, recovery from a refused ingest, and the outcomes it serves."
---

# Ingest verification

This page describes the checks the registry runs when it ingests a layer that has a [trust policy](trust-policy), the record it writes, the recovery from a refusal, and the attestation data it serves to consumers. It assumes the terms of [Signing paths and terms](../in-podium) and uses the example layer `finance`.

---

## Ingest checks

Every ingest cycle of a layer whose mode resolves to `warn` or `require` reads the bundles in the layer's attestation directory and verifies them against the policy before it writes anything. The cycle passes the layer step when the first three of the following conditions hold, and each artifact passes the artifact step when the fourth holds:

1. A signer of the covering requirement signed the layer subject with the layer digest of the content being ingested.
2. That signed state is not older than the layer's attestation mark, and for a `git` layer its signed commit lies in the history of the tracked ref and descends from the last accepted one.
3. Every artifact of the content has a subject with its package digest in those bundles.
4. Each artifact meets every additional requirement that is not optional.

Under `require`, a cycle that fails a check of the layer step stores nothing and removes nothing, and the versions the registry already holds keep serving. An artifact that fails the artifact step under `require` is dropped, and the cycle stores the other artifacts. Under `warn`, the cycle records the failure and stores the content, apart from the artifacts of the [required types](trust-policy#required-types).

---

## Read the attestation record

Each such cycle writes the layer's attestation record, which `podium layer show` prints:

```bash
podium layer show finance
```

The layer object carries the record in these members:

| Member | Meaning |
|:--|:--|
| `attestation_status` | `ok`, or the code of the failed check, such as `ingest.attestation_missing` |
| `attestation_details` | The `details` of the failure, such as the constraint and the refused bundles |
| `attestation_mark` | The attestation mark |
| `attested_commit` | The signed commit of the last accepted state, for a layer whose signing certificate records one, `local` layers included. Only a `git` layer checks descent from it. |
| `attestation_dropped` | The number of artifacts the last cycle dropped |
| `attestation_checked_at` | The time of the last cycle that wrote the record |

When the status is not `ok`, `podium layer show` writes the next step for the code on standard error. A reingest under `require` that the layer step refuses exits 1 and prints the code and its `details`:

```bash
podium layer reingest finance
```

[Troubleshooting](../troubleshooting#podium-layer-show-and-podium-layer-reingest) gives the cause and the fix for each code.

### Read the record in the web UI

The layer panel of the web UI shows the same record. Its Trust column shows each layer's trust mode as `none`, `warn`, or `require`, and as `default` for a layer whose `trust_mode` is empty, because the mode an empty value resolves to depends on the tenant trust floor and `PODIUM_LAYER_TRUST_DEFAULT`. When the last check failed, the cell also reads "Last check failed", with the code on its title. Where the table is narrower than its columns, such as on a phone, the Trust column scrolls out of view, so each row also shows the mode and "Last check failed" under the layer name.

Pressing the cell opens the layer's trust detail, which has these parts:

- **Trust policy.** The mode, the required types, and one entry per requirement, numbered by its position in `trust_requirements` counted from zero, as the registry numbers it in `details.requirement`. Each entry states whether the requirement covers the layer, is required, or is optional, its predicate type, and its signers. Each signer is numbered by its position in the requirement's `signers`, counted from zero, as the Trust page and `podium layer show` number it, so a floor reason such as "Signer 2 of requirement 0" names one entry. The issuer determines how an identity is labeled. A GitHub Actions workflow identity under the issuer `https://token.actions.githubusercontent.com` reads as `acme/finance-skills · podium-attest.yml @ main`, and a GitLab CI identity under the issuer `https://gitlab.com` reads the same way. Where the host is not `github.com` or `gitlab.com`, the label keeps the host in front, such as `github.acme.example/acme/finance-skills · podium-attest.yml @ main`. Any other identity is shown whole, including one under a GitHub Enterprise issuer. A workflow label longer than 96 characters is cut inside a one-segment repository name. A workflow label whose repository path has several segments, or whose owner, workflow, and ref leave the repository name fewer than 8 characters, shows the whole identity uncut. Any other identity longer than 96 characters is cut in its middle. Pressing a signer expands it to every member it names, whole, and the full issuer and identity are also on its title. A policy that lists required types under the mode `none` states that the types have no effect in that mode.
- **Last check.** A failure leads with a sentence that names its cause, followed by its code, which links to [Troubleshooting](../troubleshooting#podium-layer-show-and-podium-layer-reingest), its constraint, and the time of the check. The detail also shows the attested commit, linked to the commit page on GitHub, GitLab, or Bitbucket, the number of artifacts the last cycle dropped, and the next step that `podium layer show` prints for the code. Where the next step names a mark reset and the caller may reingest the layer, a "Reset the attestation mark" control follows the command and opens the confirmation that [Recover from a refusal](#recover-from-a-refusal) describes. A caller who may not reingest the layer sees the command alone.
- **Visibility.** For a layer that `--layer-path` loads, the visibility in force with its `visibility_source`, and a `visibility_pending` value that waits for a signed state, as [Visibility of a `--layer-path` layer](#visibility-of-a---layer-path-layer) describes.

The result of a reingest from the panel states how many artifacts the cycle stored and dropped, and lists each artifact dropped with an attestation code, with the sentence for its cause, its code, and the requirement it failed. A reingest that the registry refuses under `require` states the failure in the same form, with the next step that the trust detail gives and the statement that the cycle stored nothing. A reingest that the registry refuses because a Git call reached `PODIUM_GIT_FETCH_TIMEOUT` states that the cycle stored no artifact, and its cause follows `details.operation`. A lineage query that reached the deadline is stated the same way as an attestation refusal. A snapshot clone that reached it is stated as the clone reaching the deadline, with raising the setting as the next step and no mark reset, because the clone runs under every trust mode. A deadline that names no known operation is stated in the registry's message. The panel does not state that the layer is unchanged, because under `warn` or `require` the cycle writes that failure into the layer's attestation record. The response carries no outcome for the versions a cycle stored, so under `warn` the result names the drops alone, and the trust detail's last check states whether the layer step passed. The web UI verifies no attestation and shows what the registry recorded.

---

## Recover from a refusal

The party that clears a refusal depends on its cause. [Troubleshooting](../troubleshooting#podium-layer-show-and-podium-layer-reingest) gives the fix for each code, and `podium layer show` prints it as the next step.

- The author clears `no_bundle`, `incomplete`, `layer_digest`, and the stale states `mark` and `not_descendant` by running the signing workflow again on the current tip of the main branch. For `signed_time_ahead`, the workflow runs again on the current tip after the signing machine's clock is corrected, and for `limits`, it runs again on the current tip with `recover` set.
- The author clears other codes by changing the content or the recipe. `subject_name` needs a package directory renamed, `no_layer_subject` needs the `--root` that the workflow passes to `podium attest` to match the layer's root, `not_in_history` needs each published commit to have the signed commit as a parent, and `unreadable` needs the bundle file in place of the entry the details name.
- The operator clears the remaining codes. `no_accepted_bundle` needs the layer's signers compared with the certificates, and a policy change when they differ. `ingest.attestation_policy_invalid` needs a policy update, `ingest.attestation_root_stale` the registry's access to the Sigstore TUF repository or a root file, and `fetch_deadline` a longer `PODIUM_GIT_FETCH_TIMEOUT`. A mark reset, described below, is needed only after a change of the layer's source or a rewrite of the signed branch.

The mark moves only forward, so the registry refuses a replay of an older signed state with `ingest.attestation_stale`. A rollback is made as a new commit that the signing workflow attests. To accept an older signed state, or after a rewrite of the signed branch, reset the mark with the reingest that applies it:

```bash
podium layer reingest finance --reset-attestation-mark
podium layer reingest finance --reset-attestation-mark --to-commit <sha>
```

`--to-commit` names the commit the next accepted layer subject must equal or descend from, and applies to a `git` layer. The reset needs the same authority as the reingest. The registry applies the reset in the write that claims the layer for the reingest. A refusal of the request itself comes before that write and applies no reset: an invalid `--to-commit`, a refused caller, a freeze window open when the request arrives, and `registry.invalid_argument` for a layer stored without a ref, without a path, or with a source type the registry has no provider for. A window that opens while the cycle runs does not refuse it. A cycle that fails after that write, such as one whose source cannot be reached, leaves the reset applied. `podium layer show` reports the record after a refusal. The audit log records `layer.attestation_mark_reset` with the caller. The [error codes](../../reference/error-codes#attestation-codes) list each code and constraint.

### Reset the mark in the web UI

The layer panel offers the same reset to a caller who may reingest the layer, on a layer that carries an attestation record. The row menu beside the Reingest button holds "Reset attestation mark", and the trust detail holds "Reset the attestation mark" beside a next step that names the reset. A read-only registry shows both controls disabled.

Each control opens a confirmation:

- It states that the next ingest accepts a signed state older than the one already accepted, and that the audit log records the reset under the caller's name.
- For a `git` layer, the "Accept from commit" field takes the full commit name as 40 or 64 lowercase hexadecimal digits, the value of `--to-commit`. An empty field resets without a commit. The field refuses a shorter or uppercase value before anything is sent. A `local` layer has no commit history the registry can query, so the confirmation shows no field and states that the next ingest accepts any signed state.
- "Reset and reingest" stays disabled until the layer ID is typed in the confirmation field.

The confirmation sends a reingest with `reset_attestation_mark` and `to_commit`, and shows the wait while the cycle runs. It states a refusal in place, as a sentence with the code linked to [Troubleshooting](../troubleshooting#podium-layer-show-and-podium-layer-reingest). The refusal code does not show whether the reset took effect, so the panel reads the layer again and compares its `attestation_mark` and `attested_commit` with the values before the request. A line under the refusal states that the registry applied the reset, that the record reads as before and the reset did not take effect, or that the record does not show which, as when it already held the values a reset writes. A freeze window shows its override in place: a justification and two distinct approvers. When the reader closes the wait with "Stop waiting", the layer's row states a refusal the same way and offers "Open the reset confirmation" in place of a retry, so the reset is not sent again until the layer ID is typed again. When the response arrives, the reingest result replaces the confirmation. The result states that the reset was applied, with the commit it recorded, beside the counts and the attestation part, and the panel reads the layer again so the trust detail shows the new record.

A layer update carries the same reset beside the trust policy flags. The registry stores the policy, the cleared mark, and the recorded commit in the update's one write, so the ingest cycle that a policy change requests reads all of them. `--restore-trust-from` sends the whole trust policy and the attested commit of a layer object that `podium layer show` saved, with the reset. For a `local` layer it sends no commit, because a `local` layer relies on the mark alone, and the next cycle that passes the layer step records the commit again:

```bash
podium layer update --id finance --trust require --reset-attestation-mark --to-commit <sha>
podium layer show finance > finance.json
podium layer update --id finance --restore-trust-from finance.json
```

The update takes no ingest claim. A cycle's attestation record write sets the mark only while the stored mark, the recorded commit, and the trust policy equal what the cycle read when it claimed the layer. A freeze window does not block the update. The cycle it requests is refused until the window ends, and the next cycle, such as a break-glass reingest, reads the stored reset. A cycle that is running when the update lands, such as a break-glass reingest, follows one of these orderings:

- The cycle passed its layer step, and the update lands before its record write and changes the mark, the commit, or the policy. The record write is refused, and the cycle stops as superseded and stores no artifact.
- The update lands before the record write and changes none of them, because the mark was already empty, the commit equals the one the reset names, and the policy is kept. The cycle sets the mark of the snapshot it read and finishes. When that snapshot is newer than the state the reset targets, the next cycle is refused with `ingest.attestation_stale` under `require` and stores the older versions as `failed` under `warn`, until the reset runs again. A reset on `podium layer reingest` has no such case, because its claim supersedes the running cycle.
- The cycle's layer step failed. Under `require` it ends at its record write and stores nothing. Under `warn` its record write sets no mark and applies, it stores its versions as `failed`, and it stops as superseded at its link write when the update changed the policy.
- The record write came before the update. The cycle keeps its content. It finishes when the update keeps the policy, and stops as superseded at its link write when the update changed the policy before that write.
- The update changed the policy after the cycle's link write. The cycle finishes under the earlier policy, and the cycle the update requests evaluates the versions under the new policy.
- A layer that `--layer-path` bootstraps makes a visibility write after its removals, which compares the mark its record write stored. A reset that lands after the record write and before the visibility write stops the cycle there as superseded, and it records no reference.

[`podium layer update`](../../reference/cli#mark-reset-and-policy-restore) lists the flags and their refusals.

---

## Served attestations

A cycle that verifies a layer stores each accepted bundle once and links it to the versions whose subject it lists. Each version also carries an attestation outcome. `load_artifact`, each `ok` item of a bulk load, and `podium artifact show` report the links and the outcome:

```bash
podium artifact show finance/close-books
```

The default output writes one `attestation_outcome:` line and one `attestation:` line per link on standard error, for example:

```text
attestation_outcome: "verified" evaluated_at="2026-11-20T10:05:00Z"
attestation: "sha256:5a6b…" "verified" predicate_type="https://slsa.dev/provenance/v1" instance="public-good" issuer="https://token.actions.githubusercontent.com" identity="https://github.com/acme/finance-skills/.github/workflows/podium-attest.yml@refs/heads/main" attested_at="2026-11-20T10:00:00Z"
```

The [HTTP API](../../reference/http-api#load_artifact) describes the members, and `GET /v1/attestations/{digest}` serves a linked bundle to a caller who can see a version that links it. A consumer with its own policy fetches the bundles from there, as [Consumer attestation policy](../consumers/attestation-policy) describes.

Catalog reads carry the outcome as well. Each `search_artifacts` result and each `load_domain` notable entry of the HTTP API carries the outcome of the artifact's latest version, and `search_artifacts` takes an `attestation_outcome` filter, such as `attestation_outcome=verified`. [`GET /v1/attestation_coverage`](../../reference/http-api#attestation-coverage) counts, for each layer and each type, how many artifacts are verified, failed, and not evaluated, and lists the failed ones. Each of these reads covers only the artifacts the caller can see. The SDKs carry the outcome on each search result, and the MCP server leaves it out of the meta-tool results.

### Attestations tab in the web UI

The artifact viewer of the web UI shows the same members in its **Attestations** tab, beside the Rendered, Frontmatter, and Similarity tabs. The tab is present under every outcome. The page's address names the open tab after the version, such as `#/artifact/finance%2Fap%2Fpay-invoice@1.1.0?tab=attestations`, so a copied link opens the tab, and a move to another version keeps it open. Opening a tab replaces the address of the page instead of adding a history entry, so Back leaves the page in one step. An address that names a tab the page does not show opens the Rendered tab, and the address is rewritten to it. The browser verifies no bundle and no signature, so the tab reports what the registry asserts:

- A `verified` outcome reads "Verified by this registry at ingest", followed by the layer whose trust policy the registry checked the version against and the time of the check.
- A `failed` outcome reads "Attestation failed". A sentence states the failure, and the code, the constraint, and the requirement position follow it in smaller type. The code links to [Troubleshooting](../troubleshooting#a-podium-artifact-show-outcome).
- A version without an outcome reads "Not checked", and the tab shows nothing else.

Under a `verified` or `failed` outcome, the tab lists each linked attestation with its predicate type, its verdict, the time it was signed, and a "Download bundle" control. The SLSA provenance types read "Build provenance", the subjects type that `podium attest` writes by default reads "Podium subjects v1", and any other type keeps its URI. The full predicate type stands under the name. A `verified` link also names its signer:

- A key-based signer, whose issuer is empty, is a **signing key** row with its whole key identifier and a copy control.
- A certificate signer reads `owner/repo · workflow-file @ ref` when the certificate's issuer is the GitHub Actions or the GitLab.com issuer and its identity is a workflow identity of that forge, with the host in front when it is not `github.com` or `gitlab.com`. Any other certificate signer is named by its identity. Pressing the line opens the instance, the issuer, and the identity, each whole, with a copy control on the issuer and the identity, and the line's tooltip carries the full issuer and identity.

Each signer identity and predicate type is drawn with its control characters escaped and its length bounded to 96 characters; the copy controls take the whole value. "Download bundle" reads `GET /v1/attestations/{digest}` as the reader, signed in or anonymous, so the download follows the reader's read rule and a reader who cannot see a version that links the bundle cannot download it. The tab then shows the package digest whole with a copy control, and under **Client-side verification** the `podium verify <id>` command in a box with a copy control at its top right. On a page whose address names a layer, the command names that layer's copy, as in `podium verify finance/close-books@layer:team-finance`. The command checks the claim under the reader's [consumer attestation policy](../consumers/attestation-policy). It takes no version, so the tab states which version it checks: the latest version of the copy on the page. The tab does not show the delivery hash or the delivery signature.

The rail beside the document carries a short **Authorship** section that links to the tab:

- Under a `verified` outcome it reads "Verified at ingest", names the signer of the first verified attestation as the tab names it, with a key identifier shortened to its opening and closing characters, adds "and N more" when other distinct signers verified, compared by instance, issuer, and identity, and states when the registry checked. A response that lists no verified attestation names no signer.
- Under a `failed` outcome it reads "Attestation failed" and states the failure's sentence.
- Both carry an **Authorship details** link to the tab. A version without an outcome reads "Not checked" and carries no link.

### Catalog outcome marks in the web UI

Search results carry a mark after the version for the outcome of each artifact's latest version, and the rows of the domain browser's table carry it beside the identifier. A `verified` outcome shows a shield holding a tick in the ok tone, and a `failed` outcome shows a shield holding a cross followed by the word "Failed" in the danger tone. An artifact the registry has not evaluated carries no mark. Each mark is in the keyboard focus order. Its tooltip opens on hover, on keyboard focus, and on a tap. The tooltip closes on Escape, on a second tap, when another mark's tooltip opens, when its mark scrolls out of view, under the page's top bar or past the bottom of the viewport, and when the pointer is over neither the mark nor the tooltip and the mark does not hold the focus. One tooltip is open at a time, and an open tooltip never covers the top bar. A tooltip closed because another opened or its mark left the view opens again on the next hover or focus of its mark. The tooltip of a verified mark reads "Verified at ingest" with a sentence that the registry checked the version against its layer's trust policy, and the tooltip of a failed mark states the sentence and the code that the Attestations tab states. A screen reader announces the outcome as the mark's name and the tooltip's sentence, and for a failure its code, as the mark's description.

The search page has a **Verified only** switch beside the query field. The switch sends `attestation_outcome=verified` with the search, so the registry ranks and counts only the verified artifacts, and the "Showing N of M matches" line counts them. The page's address carries the switch, so a copied link opens the same search.

The layer panel links to the **Trust coverage** page, which reads `GET /v1/attestation_coverage` as the reader. The link stays on the panel while the layer list loads and when the list read fails, because the page does not depend on that read. The page states the share of the artifacts the reader can see that the registry verified, how many failed and how many of those are hooks or MCP servers, and how many layers have the mode `none`. Its table lists each layer with its mode, its artifact count, a bar and a count of its verified artifacts, and its failed artifacts with their types, each linked to the artifact viewer. The layers with a failed hook or MCP server come first, followed by the layers with the lowest share of verified artifacts. The mode comes from the layer list, so a reader that the layer list answers with no layers, such as a reader who is not signed in on a registry with an identity provider, sees the page without the Mode column and without the count of layers with mode `none`.

---

## Other setups

### Layers loaded with `--layer-path`

A layer that `--layer-path` bootstraps carries no signers of its own. Under a `PODIUM_LAYER_TRUST_DEFAULT` of `warn` or `require`, set [`PODIUM_LAYER_TRUST_REQUIREMENTS_FILE`](../../reference/configuration#layers) to a requirements file, such as the output of `podium layer show <id> --requirements`. The file's optional `layer_roots` object, which that command does not write, maps a layer ID to its `trust_layer_root`. Such a layer also takes its visibility from a file in its directory, as [Visibility of a `--layer-path` layer](#visibility-of-a---layer-path-layer) describes.

### Refused ingest at start

A start whose ingest of a declared `local` or `--layer-path` layer is refused keeps running, and the start log names the layer and the code. The layer's attestation record holds the refusal.

### Bundles on a layer under `none`

A layer under `none` runs no attestation step. When its snapshot holds `.podium/attestations/`, the registry links each bundle whose signature, certificate chain, and time verify under a configured instance as `unverified`, so a consumer can verify the bundles under its own policy.

---

## Reference

### Layer and artifact checks

A cycle of a layer whose mode resolves to `warn` or `require` reads the bundle files of `.podium/attestations/` in its snapshot and verifies each one against the signers of each requirement. It then checks that the accepted bundles of the covering requirement list the layer subject with the layer digest of the snapshot, that the layer subject is not older than the layer's attestation mark, that its attested commit lies in the history of the tracked ref and descends from the commit recorded with the mark (a `git` layer whose signing certificate records the commit), and that every artifact of the snapshot has a subject with its package digest in those bundles. These checks run before the cycle writes anything. Each artifact is then checked against the additional requirements, as [Several requirements](trust-policy#several-requirements) describes.

- Under `require`, a failed layer check refuses the cycle: nothing is stored or removed, the versions the registry already holds keep serving, and `podium layer reingest` exits 1 with the code, such as `ingest.attestation_missing`, and its `details`. An artifact that fails an additional requirement is dropped and reported among the cycle's rejections, and the cycle stores the other artifacts.
- Under `warn`, a failed check is recorded and the cycle stores the snapshot, apart from the artifacts of the [required types](trust-policy#required-types).
- A layer whose policy has no requirement under a mode above `none`, names an instance the registry no longer configures, or does not meet the [tenant trust floor](tenant-floor), is refused with `ingest.attestation_policy_invalid` on every cycle until the policy is updated. The floor applies in every mode, so a layer whose explicit `trust_mode` is `none` below a floor of `warn` is refused as well.

### Links and outcomes

A link is kept per predicate type and signer, where the signer is the Sigstore instance under which the bundle verified and the certificate's issuer and identity. A version holds at most 16 links. An unchanged artifact keeps its link across signing runs, so a consumer fetches no new bundle for it after each merge.

An outcome is `verified` when the cycle that evaluated the version found every requirement that is not optional met, `failed` with the code, the scope, the constraint, and the requirement when it did not, and `not_evaluated` for a version of a layer under `none` and for a version stored before the registry kept outcomes.

Stored bundles count toward the tenant's storage quota. A purge of a version deletes its links, and a bundle that no version links is deleted with it.

### Re-evaluation after a policy change

A link records the policy under which the registry verified it. The registry re-evaluates the links that were verified under another policy at these points:

- when the trust policy of a layer changes through `podium layer update` or a re-registration;
- at each registry start, which covers a changed `registry.yaml` declaration, `PODIUM_LAYER_TRUST_DEFAULT`, or trusted root;
- at the start of each ingest cycle;
- for every layer of a tenant, when the tenant's floor changes.

A re-evaluation keeps the link of each bundle that a requirement still accepts. A link whose bundle no requirement accepts becomes `unverified`, its version's outcome becomes `failed` with `ingest.attestation_missing` and the constraint `link_downgraded` when a requirement that is not optional is left with no verified link, and the registry records `layer.attestation_links_downgraded`. A change to `none` changes every verified link to `unverified` and every outcome to `not_evaluated`.

- A policy change through the layer endpoints also starts an ingest cycle of the layer. A cycle under `warn` or `require` that was already running under the earlier policy and passed its layer step stops as superseded at its attestation record write when the change lands before that write, and stores nothing. Any other running cycle keeps the content it stored and stops at its link write, which runs even for an unchanged tree under every mode, so it writes no link, no outcome, and no removal, and records no reference.
- A re-evaluation changes an outcome only when it downgrades a link, so a change that adds a requirement, or that moves the only accepting signer to another signer of the requirement, leaves a stored version `verified` until a cycle evaluates it again. A version no longer in the tree keeps its last outcome.
- A change of policy refuses no stored version: a version with a downgraded link keeps serving, and the next cycle that passes the layer step links the versions still in the tree under the new policy.
- While a layer's policy is invalid, such as one that names an instance the registry no longer configures or one that the tenant trust floor does not admit, its `verified` versions are served as `failed` with `ingest.attestation_policy_invalid`, and the stored outcome is served again once the policy is repaired or the floor is lowered.

### Visibility of a `--layer-path` layer

A layer that `podium serve --layer-path` or `PODIUM_LAYER_PATH` loads takes its visibility from the `.layer-config` file of its directory, or from `PODIUM_DEFAULT_LAYER_VISIBILITY` when the file is absent or its `visibility:` block is empty. Under the trust mode `none`, each start applies the file and an ingest cycle applies nothing. Under `warn` and `require`, the registry treats the two directions of a change differently, so a party who can write the directory cannot widen the layer's visibility without a signature:

- A file that admits fewer callers applies at once: at the next start, and in every cycle, before the cycle stores an artifact. The registry applies the meet of the stored visibility and the file, which admits only callers both admit. A file that replaces one group with another therefore admits no caller until a signed state applies it.
- A file that admits more callers waits for a cycle that passes the layer step, which applies the signed file after it has stored its artifacts and applied its removals. Until then the layer object carries the file's visibility in `visibility_pending`, and `podium layer show` prints it beside the visibility in force.
- A file that does not parse, or that holds an empty or control-character `groups` or `users` entry, refuses a start with `config.invalid`. A later cycle reads such a file as a visibility that admits no caller.
- A layer whose row a start creates, such as on a first start or after the directory is renamed, is visible to no caller that the deployment default does not admit. A deployment that restricts layers through `.layer-config` alone keeps `PODIUM_DEFAULT_LAYER_VISIBILITY` at `private`.
- `visibility_source` records whether the visibility was last set from a declaration or from the deployment default. A change of the default applies at the next start, in either direction, to a layer whose source is `default`.
- `podium layer update` with a visibility flag sets the visibility and the source `declared`, and the next start or cycle narrows the update back to the file. To widen a layer whose cycles do not pass the layer step yet, such as one under `warn` before its signing is set up, edit `.layer-config` to the wider visibility and then run the update with the same value.
- A narrowing made through `podium layer update` lasts until the next cycle that passes the layer step, which applies the signed `.layer-config` again. That cycle can be the startup ingest of a restart over the same signed state, and the update prints a warning that says so. A lasting narrowing is made in `.layer-config`: an unsigned file that admits fewer callers applies at once and every later cycle keeps it, until a signed state replaces it.
- A layer whose source is `default` takes the deployment default as its baseline, because the last signed state declared no visibility. An unsigned file that narrows it applies, and removing that file returns the layer to the default without a signature. No unsigned file takes the layer beyond the default.
- `podium layer reorder`, and a `podium layer update` that sets no visibility flag, keep the stored visibility, so a narrowing a cycle writes while either runs stays in force. A start changes the visibility only while it holds the values the start read, so a narrowing that a cycle of another replica writes during the start is read again and kept.

Each change records `layer.config_changed` with the cause `start` or `cycle` and the earlier and new values. A registry in public mode, or one with no identity provider, shows every layer to every caller, so these rules change nothing a caller observes there.
