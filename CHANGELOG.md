# Changelog

All notable changes to this project will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

### Added

- **Version list read**: `GET /v1/artifact_versions` lists the versions of one copy of an artifact, the copy of a named `layer` or of the caller's serving layer, newest first by ingest time, with `latest`, `version_count`, each version's ingest time, deprecation, and attestation outcome, a byte-for-byte `query` filter, and cursor paging. Any caller that can search can call it, and a read-only registry serves it. It loads nothing, so it changes no usage count, records no audit event, and is charged to no quota, and a hidden, missing, unregistered, or empty layer gets one `registry.not_found` answer. See [Version list](docs/reference/http-api.md#version-list).
- **Version picker in the web UI**: the artifact viewer's version badge opens a combobox that lists the versions of the copy on screen, reads more as the reader scrolls, filters as the reader types, and opens the highlighted version on Enter or the typed text where no version matches. Each row states the version, the latest and deprecated tags, the version on screen, the attestation outcome, and the ingest time. On a page of an older version, the Similarity tab and the rail state that their figures describe the latest version and link to it. See [Versions and pinning](docs/managing/lifecycle.md#versions-and-pinning).
- **Domain listing**: `GET /v1/domain_artifacts` lists every artifact of a domain that the caller can see, as the domain's direct set or, with `include_subdomains=true`, its subtree set, each ID once as the latest version of the caller's serving copy. It takes `query`, which matches the ID, the name, and the tags, `sort` (`id`, `domain`, `type`, `version`, `loads`, or `description`), `order`, `limit` from 1 to 200, and a `cursor`, and it answers `direct_count`, `subtree_count`, `matched`, and each artifact with its `domain`, `featured`, `folded_from`, `deprecated`, and `attestation_outcome`. The `loads` key reads the usage report's figure over its default window, and the `version` key orders a version that is neither `major.minor.patch` nor `0.0.0-auto.<N>` below every version that is one. Any caller that can search can read it, a read-only registry serves it, and it counts no use, records no audit event, and takes no quota. A parameter outside its values is refused with `400 registry.invalid_argument`, and a path that resolves to no domain the caller can see gets the `404 domain.not_found` that `load_domain` gives it. See [Domain listing](docs/reference/http-api.md#domain-listing).
- **Serving layers in the web UI**: each search result and each row of the domain table ends its marks with `from <layer>`, the layer that serves the reader the artifact. The artifact viewer's address can name one layer's copy as `#/artifact/<id>@layer:<layer-ref>@<version>`, with the layer in the canonical encoding of a layer-qualified reference, and a malformed address opens the catalog. The open tab follows the layer and the version parts, as in `#/artifact/<id>@layer:<layer-ref>@<version>?tab=attestations`, and opening a tab or moving to another version keeps the layer and the tab. On an address that names no layer, where the response lists overridden layers, the viewer states "Served from X. Overrides Y, Z." under the title, and each overridden layer links to its copy. A page that names a layer reads the artifact a second time with no layer, which counts as a load in the usage report, and shows a banner where the reader is served another layer's copy, with a link to that copy. The version control and the older-version notice stay in the named layer, and a layer that does not exist, that the reader cannot see, or that holds no matching version gets one "No such copy" message. The viewer's Similarity tab and usage figures describe the copy on the page, and the usage section's **Open in Usage** link opens the Usage page on that copy, as `#/usage/<id>@layer:<layer-ref>`. See [Copies in the web UI](docs/deployment/content/layers.md#copies-in-the-web-ui).
- **Overlap and usage of one copy**: `GET /v1/overlap` takes a `layer` parameter beside `artifact`, and `GET|POST /v1/usage` a `copy_layer` parameter beside exactly one `artifact`, which describe that layer's copy of the ID whether or not the layer serves it to the caller. The overlap diagnostics name the layer, and their peers and `semantic_overlap` stay those of the caller's serving copies. The usage report covers that layer alone, and the copy's entry counts only the rows recorded under it. A layer that does not exist, that the caller cannot see, or that was unregistered gets one answer whether or not it holds the ID, so the response does not reveal a layer the caller cannot see. `layer` without `artifact`, and a repeated `copy_layer`, one without exactly one `artifact`, or one with `layer`, are refused with `registry.invalid_argument`. See [Overlap of one copy](docs/reference/http-api.md#overlap-of-one-copy) and [Usage of one copy](docs/reference/http-api.md#usage-of-one-copy).
- **Layer-qualified loads and delivery record version 3**: `GET|HEAD /v1/load_artifact` takes a `layer` parameter, and `POST /v1/artifacts:batchLoad` a `layer_pins` map, which load one layer's copy of an ID and resolve its version over that layer's versions alone. A layer that does not exist, that the caller cannot see, or that was unregistered, and a layer that holds no version meeting the pin, get the answer of a missing artifact with one message, and a qualified load neither reuses nor records a session's resolution. A batch whose `layer_pins` or `version_pins` holds a key that `ids` does not list is refused as a whole with `400 registry.invalid_argument` naming the key, and the Python and TypeScript SDKs refuse such a key before any request. A request selects a version 3 delivery record, which frames the serving layer, with the `X-Podium-Delivery-Record: 3` header or the `delivery_record: 3` body member, and a response that carries one says so in `delivery_record`. Every other request receives version 2. `search_artifacts` results, `load_domain` notable entries, batch items, and `podium search --json` name the serving layer in `layer`, and a `HEAD` reports it in `X-Podium-Layer` beside the ingest time in `X-Podium-Artifact-Revision`. See [Layer-qualified loads](docs/reference/http-api.md#layer-qualified-loads).
- **SHA-384 digests in delivery record version 3**: a version 3 delivery record also frames the content digest of the stored artifact, `sha384:` followed by the SHA-384 digest of its canonical serialization, and the SHA-384 content digest of each bundled resource, and its `delivery_hash` is a SHA-384 digest written `sha384:` followed by 96 lowercase hexadecimal digits. Version 2 records keep their `sha256:` delivery hash. A response or batch item that carries a version 3 record carries `content_digest` at the top level, in each link object, and in each batch reference, and a version 2 response carries none. The registry computes the digests per response from the bytes its stored-row admission check reads and stores neither. `podium-mcp`, `podium sync`, `podium verify`, and both SDKs check each fetched or inline body against both digests and refuse a `delivery_hash` whose algorithm does not match the record version with `materialize.content_hash_mismatch`, and `podium-mcp` keeps the content digest with each cached version 3 record. See [Verifying a response](docs/reference/http-api.md#verifying-a-response) and the [upgrade notes](docs/deployment/operations/upgrade-notes.md#sha-384-digests-in-delivery-record-version-3).
- **Consumers of copies in several layers**: `podium-mcp`, `podium sync`, `podium verify`, and the Python and TypeScript SDKs ask for a version 3 delivery record on every load and bind a load that names a layer to a version 3 record of that layer, refusing a version 2 record with `materialize.request_mismatch` (constraint `delivery_record`, with `served` and `required`) and a record of another layer with the constraint `layer`. The MCP `load_artifact` tool takes a `layer` argument and returns `layer` and `overrides`, and `resources/read` accepts `podium://artifact/<id>@layer:<layer-ref>`. `podium artifact show` takes `--layer` and prints `layer: <id> (overrides ...)` on standard error, or `layer` and `overrides` under `--json`. `podium verify` accepts `<id>@layer:<layer-ref>` with no pin, reads that layer's copy, and binds the record to that layer, and the web UI's Attestations tab shows that command on a page whose address names a layer. `podium sync` loads each manifest entry by its layer, accepts includes and `override --add` arguments that end in `@layer:<layer-ref>`, records the layer of such a toggle in the lock, refuses a qualified exclude and two qualified includes that select two layers for one ID with exit status 2, writes `<id>: served from <layer> (was <layer>)` when an ID's layer changes, and carries `overrides` in `--dry-run --json`. The SDKs take `layer` and `layer_pins` (`opts.layer` and `opts.layerPins` in TypeScript) and return the layer, the record version, and the overridden layers. `podium-mcp` keeps its resolution cache, delivery directories, and revision marks per layer, compares a version 2 answer with the greatest mark of every layer, applies its 64-mark cap across scopes and layers, keeps the entity tag, `overrides`, the layer of a version 2 answer, and the deprecation members in the resolution entry of each identity rather than beside the shared cached record, keeps a cached record on a `HEAD` only when the full entity tag matches, resolves a bare `latest` or bare pinned version again with a conditional `GET` once its entry is older than the resolution TTL in `always-revalidate`, and logs a move of the serving layer. Entries and marks of an earlier release are not read, so each artifact is fetched once after the upgrade. `podium sync`, its override, and a render name a manifest entry's layer implicitly, so against a registry before 0.8.0 they accept its version 2 records under the default setting and record the entry's layer, refusing a response whose `layer` member names another layer with the constraint `layer`; a qualified include, a qualified `override --add`, and its replayed toggle name the layer explicitly and refuse version 2. A target that has written an artifact from a version 3 record records the record version floor `delivery_record: 3` at the top of its lock and from then on fails before it writes when it receives a version 2 record, and a materialization that receives both versions fails the same way; after a deliberate move to a registry before 0.8.0, or a registry restore to one, remove that one line from the lock. `podium-mcp`, `podium verify`, and the SDKs keep accepting version 2 on loads that name no layer. The new layer verification setting, `PODIUM_REQUIRE_LAYER_VERIFICATION`, `defaults.require_layer_verification`, the `podium-mcp` flag `--require-layer-verification`, and the SDK arguments `require_layer_verification` and `requireLayerVerification`, `false` by default, refuses a version 2 record on every load, and a bare `--require-layer-verification` switch sets it; an invalid value refuses the start, exits 2, or fails SDK resolution. See [Layer verification setting](docs/reference/configuration.md#layer-verification-setting) and the [upgrade notes](docs/deployment/operations/upgrade-notes.md#consumers-of-copies-in-several-layers).
- **A layer update carries the attestation mark reset, and `podium layer update --restore-trust-from` restores a saved policy**: `POST|PUT /v1/layers/update` accepts `reset_attestation_mark` and `to_commit` beside the trust policy members, and `podium layer update` takes `--reset-attestation-mark` and `--to-commit` beside the trust policy flags. The registry stores the policy, the cleared mark, and the recorded commit in the update's one write and takes no ingest claim, so the ingest cycle that a policy change requests reads all of them. The reset needs the authorization of a reset on a reingest, the local-source rule included, `to_commit` is refused on a layer whose source provider answers no lineage query, a freeze window does not block the update, and the update records `layer.attestation_mark_reset`, with `layer.config_changed` or `layer.user_registered` only when it also changes the configuration. `--restore-trust-from <file>` reads the layer object of `--id` that `podium layer show <id>` wrote and sends its `trust_mode`, `trust_requirements`, `trust_require_types`, and `trust_layer_root`, clearing each that the object omits or holds as `null`, with the reset and, for a layer that is not `local`, the object's `attested_commit`. It exits 1 before any request for a file that holds no layer object of `--id`, such as the output of `podium layer list` or a requirements file, and for an `attested_commit` that is not 40 or 64 lowercase hexadecimal digits. An ingest cycle's attestation record write now sets the mark only while the layer stores the trust policy the cycle read at its claim, and its link write compares the policy even for an unchanged tree under every mode, so a cycle in flight across a policy change or a reset stops as superseded, and the `superseded:` line of `podium layer reingest` names a later cycle, an unregister, or a change of the attestation record or trust policy. See [Mark reset and policy restore](docs/reference/cli.md#mark-reset-and-policy-restore).
- **Client version floor**: an operator can make the registry refuse releases of the `podium` CLI, the MCP server, and the SDKs older than a minimum version, with `PODIUM_CLIENT_MIN_VERSIONS` or the `registry.yaml` key `client_min_versions` (for example `cli=0.8.0,mcp=0.8.0`), and set the message the user sees with `PODIUM_CLIENT_UPGRADE_MESSAGE` or `client_upgrade_message`, in which `{version}` and `{minimum}` are substituted. Each registry release also carries a built-in minimum per client, which an operator can raise and cannot lower. In 0.8.0 the built-in minimum of `mcp` is 0.8.0 and those of `cli` and `sdk` are absent, so a registry with neither setting refuses every `podium-mcp` before 0.8.0 and no other client: a 0.7.0 `podium-mcp` refuses every `latest` load of an ID with `materialize.stale_resolution` after its serving layer falls back to an older copy in a lower layer, until the user runs `podium cache reset-revisions`, and it passes an unadvertised `layer` argument through to the registry and caches a lower-precedence copy under the bare ID, which it keeps serving in `offline-first`. The 0.7.0 CLI and SDKs are unaffected. A refused request is answered with `400` and the new error code `registry.client_version_unsupported` before authentication, and it records no audit event and no usage count. The CLI, `podium sync` included, prints the message alone and exits 1, the MCP server returns it as the tool error, and the Python and TypeScript SDKs raise `ClientVersionUnsupported`, a subclass of `RegistryError`. Each client removes control characters from the message. An invalid setting, or an operator minimum below the built-in one, refuses startup with `config.invalid`, and `podium config show --server` shows both settings and marks a refused value invalid. See [Retiring an old client version](docs/deployment/operations/upgrading.md#retiring-an-old-client-version) and the [upgrade notes](docs/deployment/operations/upgrade-notes.md#client-version-floor).
- **Trust page in the web UI**: the navigation carries a **Trust** entry where the session posture reports `manage_any_layer` as `true`, and it opens a read-only page at `#/admin/trust` that reads `GET /v1/layers/trust_floor` as the reader. The page shows the floor's mode, its required types, and each signer entry, or states that the tenant sets no floor, and links to the documentation of how an operator changes the floor for its `source`. It lists each layer whose policy the floor makes invalid, with each reason as a sentence followed by its constraint. A layer that is not declared carries an **Update policy** control that opens the layer panel's edit dialog where the reader may update that layer, a declared layer carries the statement that its policy is changed in `registry.yaml`, and a layer that `--layer-path` bootstraps carries the statement that, where `PODIUM_LAYER_TRUST_REQUIREMENTS_FILE` is set, each start sets its requirements from that file again. A refused read is stated as a sentence followed by its code. See [In the web UI](docs/signing-and-attestation/registry/tenant-floor.md#in-the-web-ui).
- **Trust floor read**: `GET /v1/layers/trust_floor` reports the tenant trust floor of the request's tenant, with `source` `tenant` on a multi-tenant registry and `deployment` on a single-tenant one, and lists in `layers_invalid_under_floor` each live layer whose stored policy the floor makes invalid, with `declared` and every reason in the order an ingest cycle checks them: `no_requirements` and `unknown_instance` where the floor raises an empty mode while `PODIUM_LAYER_TRUST_DEFAULT` is `none`, then `below_floor`, `missing_required_type`, and `signer_outside_floor`, and then `policy_rule` where the floor raises the mode. It admits a tenant admin, every caller on a registry with no identity provider, and in public mode a request with the operator token, and refuses every other caller with `403 auth.forbidden`. The session posture's `manage_any_layer` reports whether the read admits the caller. Each start logs each layer whose policy the floor makes invalid, with every reason the read reports for it. See [Read the floor](docs/signing-and-attestation/registry/tenant-floor.md#read-the-floor).
- **Attestation outcomes across the web UI's catalog**: search results carry a mark after the version, and the rows of a domain page's table a mark in the Artifact cell, for the outcome of each artifact's latest version: a shield with a tick for a verified outcome, and a shield with a cross followed by "Failed" for a failed one, with no mark for a version the registry has not evaluated. Each mark is in the focus order and carries a tooltip, which opens on hover, on focus, and on a tap, closes on Escape, on a second tap, when another mark's tooltip opens, and when its mark scrolls out of view, and opens again on the next hover or focus after one of the last two, with the outcome as its accessible name and the tooltip's sentence as its description. The search page gains a "Verified only" switch that sends `attestation_outcome=verified`, so the match count counts only verified artifacts, and the page's address carries the switch. The layer panel links to a new Trust coverage page at `#/layers/coverage`, which reads `GET /v1/attestation_coverage` and lists each layer the reader can see with its mode, its artifact count, its verified share, and its failed artifacts with their types, with the layers that have a failed hook or MCP server first and then the lowest verified share. A reader the layer list answers with no layers sees the page without the modes. See [Across the catalog in the web UI](docs/signing-and-attestation/registry/ingest.md#across-the-catalog-in-the-web-ui).
- **Attestation outcome in search and domain listings, and a coverage report**: each `search_artifacts` result and each `load_domain` notable entry of the HTTP API carries `attestation_outcome`, the outcome the registry serves for the artifact's latest version in the format of the `load_artifact` member, absent for a version the registry has not evaluated. `search_artifacts` takes an `attestation_outcome` parameter, `verified`, `failed`, or `not_evaluated`, that keeps only the artifacts with that outcome before `top_k` cuts the page, so `total_matched` counts only them; another value is refused with `400 registry.invalid_argument`. The new `GET /v1/attestation_coverage` counts the artifacts the caller can see by outcome for the catalog, for each layer the caller can see, and for each type, and lists each layer's failed artifacts with their failure. Any caller that can search can read it, and each of these reads covers only the artifacts the caller can see. The Python and TypeScript SDKs carry the outcome on each search result, `podium domain show --json` carries it on each notable entry, and the MCP server leaves it out of the meta-tool results and does not forward an `attestation_outcome` argument. Coverage also counts deprecated and `direct-only` artifacts, which search leaves out by default. See [Attestation outcome of a listed artifact](docs/reference/http-api.md#attestation-outcome-of-a-listed-artifact) and [Attestation coverage](docs/reference/http-api.md#attestation-coverage).
- **Attestations in the web UI's artifact viewer**: the viewer gains an **Attestations** tab, present under every outcome, that shows the attestation outcome, links, and package digest the registry serves for the version, and the page's address names the open tab after the version (`?tab=attestations`), so a link opens the tab and a move to another version keeps it. A verified outcome reads "Verified by this registry at ingest" with the layer and the time of the check; a failed outcome leads with a sentence and shows its code, linked to the troubleshooting page, under it; a version without an outcome reads "Not checked" and shows nothing else. Each link names its predicate, its full predicate type, and its verdict, and downloads its bundle through `GET /v1/attestations/{digest}` as the reader. A verified link also names its signer: a key-based signer as a **signing key** row with its whole key identifier, and a certificate signer as `owner/repo · workflow-file @ ref` for a GitHub Actions identity on `github.com` or a GitLab CI identity on `gitlab.com` under that forge's issuer, with the host in front for another host under that issuer, and as the identity otherwise, with the instance, issuer, and identity in a disclosure. The tab ends with the package digest and the `podium verify <id>` command under **Client-side verification**. The rail beside the document carries a short Authorship section with the outcome, the first verified signer and "and N more" for other distinct signers, or the failure's sentence, and an **Authorship details** link to the tab. Every signer identity and predicate type is drawn with its control characters escaped and its length bounded. The digest, the command, and the signer values carry copy controls. The browser verifies nothing and shows no delivery hash or delivery signature. See [In the web UI](docs/signing-and-attestation/registry/ingest.md#in-the-web-ui).
- **Trust policy and attestation results in the web UI's layer panel**: the layer panel gains a Trust column that shows each layer's trust mode, `default` for an empty mode, and "Last check failed" with the code on its title when the layer's `attestation_status` is a failure. Pressing the cell opens a trust detail with the policy (the mode, the required types, and one entry per requirement, numbered from zero, with its role, predicate type, and signers, each signer numbered from zero within its requirement, a GitHub Actions identity on `github.com` or a GitLab CI identity on `gitlab.com` under that platform's issuer shown as `owner/repo · workflow-file @ ref` and any other workflow identity with its host), the last check (the failure as a sentence with its code linked to the troubleshooting page, the time of the check, the attested commit, the dropped count, and the next step `podium layer show` prints), and the visibility in force and the pending visibility of a `--layer-path` layer. Where the table is narrower than its columns, the row also shows the trust mode and a failed last check under the layer name. A reingest result lists the artifacts the cycle dropped with an attestation code, each with its cause and the requirement it failed, a reingest refused under `require` states the failure with its next step and that nothing was stored, and a reingest refused because a Git call reached `PODIUM_GIT_FETCH_TIMEOUT` states that no artifact was stored and the cause by `details.operation`, a snapshot clone or a lineage query, as the trust detail and `podium layer show` do. See [Ingest verification](docs/signing-and-attestation/registry/ingest.md#read-the-result-in-the-web-ui).
- **Trust policy in the web UI's layer dialogs**: the register and edit dialogs of the layer panel gain a Trust section, drawn where the caller may set the layer's policy: the trust mode as a choice of `none`, `warn`, and `require`, one checkbox for each first-class type, for `mcp-server`, and for each other type the stored policy lists, after an **All** checkbox that checks or clears every type, with a type that a type provider registers set through `podium layer update --trust-require-type`, and the requirements as a requirements file in the format `podium layer show <id> --requirements` writes, pasted or uploaded, with an information icon beside the field that opens the new [Requirements file](docs/signing-and-attestation/registry/trust-policy.md#requirements-file) section. The section refuses a text that is no requirements file and a policy that breaks a rule the policy decides alone before anything is sent, states the registry's refusal on save under the field with `registry.invalid_argument` linked to the new troubleshooting section, and keeps the save disabled while a refusal stands. The section refuses a file that names one member twice. An uploaded file is limited to 1 MiB. The edit dialog reads the layer when it opens and again after a `trust_requirements_changed` refusal. It sends only the trust members that changed after deriving the source binding, with `expected_trust_requirements` when it replaces the requirements. Its control reads "Save and reingest" when the policy changes, and the outcome states a requested cycle from the registry's answer. After such an update the layer panel reads its layers again until the layer's last check or last ingest changes, for at most four seconds, so the row shows the result of the cycle. The GitHub preset and `trust_layer_root` stay in the CLI. See [Set the policy in the web UI](docs/signing-and-attestation/registry/trust-policy.md#set-the-policy-in-the-web-ui).
- **Reset the attestation mark from the web UI's layer panel**: a layer that carries an attestation record gains a "Reset attestation mark" entry in its row menu beside Reingest, and a last check whose next step names the reset gains a "Reset the attestation mark" control beside the command. Both appear where the caller may reingest the layer. The confirmation states that the next ingest accepts a signed state older than the one already accepted and that the audit log records the reset under the caller's name, takes an optional commit for a `git` layer as 40 or 64 lowercase hexadecimal digits, and sends "Reset and reingest" only once the layer ID is typed. It sends a reingest with `reset_attestation_mark` and `to_commit`, states a refusal or a freeze window in place, with the freeze-window override and whether the reset took effect, which it reads from the layer record after the refusal, and closes into the reingest result, which states that the reset was applied. A refused reset that returns after the wait is closed is stated on the layer's row, which offers the confirmation again in place of a retry. See [Recover from a refusal](docs/signing-and-attestation/registry/ingest.md#recover-from-a-refusal).
- **`PODIUM_SHUTDOWN_TIMEOUT` sets the registry's shutdown deadline**: the longest a stopping registry drains its requests in flight and waits for its background work, 15 seconds by default, which was fixed before. A value that does not parse, or that is shorter than `1s`, refuses startup with `config.invalid`, and `podium config show --server` reports it as `shutdown.timeout`. See the [configuration reference](docs/reference/configuration.md#shutdown).
- **Attestation check and output ownership in `podium-py`**: the Python client applies the well-formed rule and the request binding to every registry-served record under every mode, so a requested ID such as `GIT~1` raises `materialize.request_mismatch` before any request and a record that does not answer its request raises it as well, and `load_artifacts` binds each entry to a requested ID. Under a consumer trust policy from the new `attestation_policy_file` and `attestation_policy` arguments, `PODIUM_ATTESTATION_POLICY_FILE`, `PODIUM_ATTESTATION_POLICY`, and the `defaults.attestation` block of `~/.podium/sync.yaml` and the workspace `sync.yaml`, it runs the attestation check, raising the `materialize.attestation_*` code under `require` and an `AttestationWarning` under `warn`. Fetched bundles are kept per token, so a bundle fetched before `finish_login()` replaced the token is not used for a later check. The client now depends on PyYAML (`>=6.0.1,<7`), which reads the `defaults.attestation` block of each `sync.yaml` by the `sync.yaml` precedence rules, and ignores, with a warning, a workspace `sync.yaml` that does not load and lies outside its working directory, is linked, or belongs to another user. Certificate signers need the new `podium-sdk[attest]` extra (`sigstore>=4.5.1,<4.6`); a cached `public-good` root older than `PODIUM_SIGSTORE_ROOT_MAX_AGE` fails the check with `materialize.attestation_root_stale`; a policy that names a certificate signer on an instance without a transparency log, such as `github`, is refused at construction with `config.attestation_policy_unavailable`. `materialize()` keeps the output record `.podium/outputs.json` under its lock and raises `materialize.output_conflict` for an artifact whose output would replace or join that of an artifact under a stricter rule. An invalid `PODIUM_LOCK_STALE_AFTER` now fails construction with `config.invalid`. See [Author attestation in the Python SDK](docs/signing-and-attestation/consumers/sdks.md#the-python-sdk).
- **Author attestation in `podium sync`, marketplace renders, and `podium verify`**: `podium sync` and `podium verify` check author attestations under a consumer trust policy from `PODIUM_ATTESTATION_POLICY`, `PODIUM_ATTESTATION_POLICY_FILE`, and the `defaults.attestation` block of the user's and the workspace's `sync.yaml` (keys `policy`, `policy_file`, `trusted_root_file`, `root_max_age`, `overlay`, `layer_roots`, and `pin_signers`), and from the machine file `/etc/podium/sync.yaml` after the ownership check that `podium-mcp` applies, as a user source whose rules verify under the machine file's own root settings. Every sync applies the well-formed rule and the request binding under every mode; a workspace sync skips a record a check refuses, keeps its earlier output and lock entries, and exits 1, and a policy that does not load exits 2 with `config.attestation_policy_unavailable`. A filesystem-source sync verifies each package from the files it reads, with the layer subject from a signer of the artifact's own rule and a bound on the attestation directory. A marketplace render fails its target before it writes and before `publish`, and plugin names must be portable and distinct. The sync lock becomes version 2 with `package_digest` and `attestations` that the consumer computed, and reports signer changes, which `pin_signers` refuses. `podium verify <artifact>` reports the binding and the attestation check apart from the delivery signature. See [Author attestation in `podium sync`](docs/signing-and-attestation/consumers/podium-sync.md) and the [upgrade notes](docs/deployment/operations/upgrade-notes.md#author-attestation-in-podium-sync-marketplace-renders-and-podium-verify).
- **Output ownership**: before `podium sync` writes, it compares the output units of its records, the files they write, the directories they own such as `.claude/skills/<name>/`, and the named entries they add to shared files such as `mcpServers.<name>`, in a folded form over the data of Unicode 17.0.0 that ignores letter case, Unicode composition, the code points HFS+ ignores, and trailing dots and spaces. When two IDs under different trust policy rules contest a unit, the ID under `require` keeps it and the other is skipped with `materialize.output_conflict`; a marketplace render fails on every contest. Each harness adapter states its owned directories and named entries. An inject block escapes a body line that would read as a Podium marker, so a record cannot forge the block of another ID. Plugin names are compared in the folded form. Under a policy above `none`, `podium sync` and `podium-mcp` keep the output record `.podium/outputs.json` of each destination under a lock (`.podium/outputs.json.lock`, staleness limit `PODIUM_LOCK_STALE_AFTER`, default `10s`), so an ID under `require` holds its output across runs and consumers and keeps it reserved when a registry withholds it; the new `podium output release <id> --target <dir>` ends a hold. See the [upgrade notes](docs/deployment/operations/upgrade-notes.md).
- **Attestation check in `podium-mcp`**: every `load_artifact` call, `resources/read`, and delivery from the content cache runs the request binding and the well-formed rule, under every policy, and the author attestation check under a consumer trust policy, refusing with `materialize.request_mismatch` and the `materialize.attestation_*` codes or reporting `attestation_warning` under `warn`. The policy comes from `--attestation-policy`, `--attestation-policy-file`, `PODIUM_ATTESTATION_POLICY`, `PODIUM_ATTESTATION_POLICY_FILE`, and the workspace `sync.yaml` as repository sources, and from the new `defaults.attestation` block of `~/.podium/sync.yaml` under the account home and of the machine file `/etc/podium/sync.yaml` (`ProgramData\podium\sync.yaml` on Windows), read only after an ownership check, as user sources that a repository cannot lower. Bundles are fetched under `PODIUM_ATTESTATION_FETCH_TIMEOUT` (default `30s`) and cached under `${PODIUM_CACHE_DIR}/attestations/` per registry, tenant, and identity, so a bundle the registry served one identity is not used for another identity's check, and the refreshed `public-good` root of user rules under `~/.podium/sigstore/public-good/`. A failed account lookup and a machine file that fails its check are reported in every load result. The workspace overlay is not applied for an ID the user's policy requires, unless `defaults.attestation.overlay: allow`. See [Attestation policy](docs/signing-and-attestation/consumers/attestation-policy.md) and the [upgrade notes](docs/deployment/operations/upgrade-notes.md#attestation-check-in-podium-mcp).
- **Attestation check and output ownership in `podium-ts`**: the TypeScript client refuses a requested ID that is not well formed before any request and a served record that does not answer its request, under every mode, and matches each `ok` entry of `loadArtifacts` to the request by its `id`. Under a policy from the `attestationPolicy` and `attestationPolicyFile` options, `PODIUM_ATTESTATION_POLICY`, `PODIUM_ATTESTATION_POLICY_FILE`, and the `defaults.attestation` keys of the `sync.yaml` scopes, it checks author attestations of registry-served records, certificate-signed and key-signed, with the optional peer dependencies `@sigstore/verify` 4.1.4, `@sigstore/bundle` 5.0.1, `@sigstore/protobuf-specs` 0.5.2, and `@sigstore/core` 4.0.2 at exactly those releases. The embedded public-good root expires `PODIUM_SIGSTORE_ROOT_MAX_AGE` (2160h) after the package's release date with `materialize.attestation_root_stale`, and a `sync.yaml` construct the SDK does not parse refuses with `config.attestation_policy_unavailable`. `warn` failures are emitted as `PodiumAttestationWarning` warnings. Fetched bundles are kept per token, so a bundle fetched before `finishLogin()` replaced the token is not used for a later check. `materialize()` keeps the output record `.podium/outputs.json` under its destination and rejects a skipped ID with `materialize.output_conflict`. The client validates `PODIUM_LOCK_STALE_AFTER`, `PODIUM_ATTESTATION_MAX_BYTES`, and `PODIUM_ATTESTATION_FETCH_TIMEOUT` at construction. See [Author attestation in the TypeScript SDK](docs/signing-and-attestation/consumers/sdks.md#the-typescript-sdk).
- **Key-based signers with a signed time**: a trust policy signer can name an ECDSA P-256 `public_key`, one PEM block as `cosign.pub` holds it, in place of an issuer and an identity, for a private repository whose host has no private Sigstore instance and for an air-gapped deployment. A key-signed bundle carries no certificate, no log entry, and no timestamp, and the registry verifies its signature under each key-based signer, whatever key hint or `keyid` it carries. Its attested time is the `.podium/signed-at/<seconds>` subject that the new `podium attest --signed-time` writes, and the layer step refuses one later than the registry's clock plus the new `PODIUM_ATTESTATION_SIGNED_TIME_ALLOWANCE` (default `5m`, `0s` to `24h`) with `ingest.attestation_stale` and `signed_time_ahead`. `podium layer register` and `update` take `--trust-public-key <file>`, `podium attest import` takes `--public-key <file>`, and `podium attest check --requirements` verifies key-based signers with no trusted root. `--trust-public-key` beside `--trust-preset github-actions` exits 2, because the preset resolves a keyless signer. A served link of a key-signed bundle names an empty instance and issuer and the key's `sha256:` identifier. A tenant trust floor entry matches no key-based signer. [Key-based signers](docs/signing-and-attestation/registry/trust-policy.md#key-based-signers) gives a `cosign attest-blob --key` recipe.
- **Tenant trust floor**: a tenant carries a trust floor that every layer trust policy of the tenant meets: a minimum mode, artifact types every layer lists in `trust_require_types`, and admissible signer entries matched on issuer, instance, owner or owner identifier, ref, and identity. An empty `trust_mode` resolves to the stricter of the floor's mode and `PODIUM_LAYER_TRUST_DEFAULT`. On a multi-tenant registry the operator sets it through the new tenant object members `trust_floor_mode`, `trust_floor_require_types`, and `trust_floor_signers`, and a floor update lists in `invalid_layers` each layer whose trust policy is invalid under the new floor, for any reason, and re-evaluates the tenant's layers. A single-tenant registry reads it from `PODIUM_LAYER_TRUST_FLOOR_FILE` or the `registry.yaml` key `trust_floor`, and a value it cannot use, or either setting on a multi-tenant registry, refuses the start with `config.invalid_layer_trust`. A registration, and an update that carries a trust member, below the floor is refused with `registry.invalid_argument`; a layer that already exists is refused per cycle with `ingest.attestation_policy_invalid` and, where only the floor makes its policy invalid, the constraint of the first reason the trust floor read reports for it, its verified versions are served as failed while the floor stands, and each start logs it. See the [upgrade notes](docs/deployment/operations/upgrade-notes.md#signing-and-attestation-in-the-registry).
- **Several and optional requirements, and `trust_require_types`**: a layer trust policy holds several requirements, such as a build attestation from the signing workflow and a scan attestation from a scanner. A policy of several marks one requirement `covers_layer: true`, whose signers attest the layer subject and every artifact, and the other requirements are decided for each artifact: under `require` an artifact that one does not cover is dropped and reported with `details.requirement`, and under `warn` it is stored with the outcome `failed` naming the requirement. A requirement with `optional: true` fails nothing, and the registry links and serves the bundles it accepts. The new `trust_require_types` member lists artifact types, such as `hook` and `mcp-server`, that a failure drops under `warn` as under `require`; a failed layer step under `warn` withholds every artifact of a listed type and removes no stored version of one. The layer endpoints, `registry.yaml` declarations, and `PODIUM_LAYER_TRUST_REQUIREMENTS_FILE` accept the new members, a policy of several requirements without exactly one covering requirement, an optional covering requirement, and an unknown or repeated listed type are refused, and the layer event records the listed types. `podium layer register` and `podium layer update` gain `--trust-requirements-file`, which sends the requirements of a file that `podium layer show --requirements` writes, and `--trust-require-type`, and update gains `--clear-trust-require-types`; an update with `--trust-signer` on a layer of several requirements exits 1, and the update carries the new `expected_trust_requirements` precondition, which the registry refuses with `400 registry.invalid_argument` and the constraint `trust_requirements_changed` when the stored requirements changed since the read, up to the update's own write. An artifact whose stored version is of a listed type stays under the type's rule when a snapshot declares another type, a response warns when the list is set under a mode that resolves to `none`, and a re-evaluation that cannot read a stored bundle fails without writing. `podium attest check --requirements` fails for each package that an additional requirement does not cover. `--trust-require-type` beside `podium layer register --trust-preset github-actions` sets `trust_require_types`, and `--trust-requirements-file` beside the preset exits 2. See [Several requirements](docs/signing-and-attestation/registry/trust-policy.md#several-requirements) and the [upgrade notes](docs/deployment/operations/upgrade-notes.md#signing-and-attestation-in-the-registry).
- **Attestation links, outcomes, and the attestation endpoint**: a cycle under `warn` or `require` stores each bundle it accepts once and links it to the versions whose subject it lists, one link per predicate type and signer and at most 16 per version, and an unchanged artifact keeps its link across signing runs; a layer under `none` links the bundles whose signature, chain, and time verify as `unverified`. Each version carries an attestation outcome (`verified`, `failed` with its code, scope, constraint, and requirement, or `not_evaluated`), and stored versions read as `not_evaluated`. A `load_artifact` response and each `ok` bulk-load item carry an `attestations` array and an `attestation_outcome` object outside the delivery record, and the entity tag of a version that carries them appends a fingerprint of both to the content hash, so a revalidation after either changes is answered in full; `podium artifact show` prints them, and the new `GET /v1/attestations/{digest}` serves a bundle in canonical base64 to a caller who can see a version that links it, answering every other request with `registry.not_found`. A change of a layer's trust policy, and each ingest cycle after a policy or trusted root change, re-evaluates the verified links by policy key against a per-instance root record that the processes sharing a store agree on: a link whose bundle no requirement accepts becomes `unverified`, its version's outcome becomes `failed` with `link_downgraded`, and `layer.attestation_links_downgraded` is recorded. While a layer's policy is invalid, its verified versions are served as `failed` with `ingest.attestation_policy_invalid`. Stored bundles count toward the storage quota, a purge deletes the links of the versions it removes and the bundles no version links, and `podium admin migrate-to-standard` copies outcomes, links, and bundles. See [Attestation links and outcomes](docs/signing-and-attestation/registry/ingest.md#links-and-outcomes) and the [upgrade notes](docs/deployment/operations/upgrade-notes.md#signing-and-attestation-in-the-registry).
- **Ingest verification of author attestations**: every ingest cycle of a layer whose trust mode resolves to `warn` or `require` now verifies the Sigstore bundles in the layer's `.podium/attestations/` directory against the signers of its requirement before it writes anything. The cycle checks that the accepted bundles list the layer subject with the snapshot's layer digest, that the layer subject is not older than the layer's attestation mark, that its signed commit is in the tracked ref's history and descends from the recorded commit (a `git` layer whose certificate records the commit, through a bounded lineage query), and that every artifact has a subject with its package digest, and it reads each file of the snapshot once, so it stores the bytes it verified. Under `require` a failed check refuses the cycle with one of the new codes `ingest.attestation_missing`, `ingest.attestation_mismatch`, `ingest.attestation_stale`, `ingest.attestation_invalid`, `ingest.attestation_policy_invalid`, or `ingest.attestation_root_stale`, answered with `422` and bounded `details`, and the stored versions keep serving; under `warn` the cycle stores the snapshot. Each cycle writes the layer's attestation record (`attestation_mark`, `attested_commit`, `attestation_status`, `attestation_details`, `attestation_dropped`, `attestation_checked_at`), which the layer object reports, `podium layer show` prints with a next step, and no layer write clears; `podium admin migrate-to-standard` copies the mark and commit. `podium layer reingest --reset-attestation-mark [--to-commit <sha>]` resets the mark in the write that claims the layer. A startup ingest that an attestation step refuses does not abort the start. The new `PODIUM_LAYER_TRUST_REQUIREMENTS_FILE` gives `--layer-path` layers their requirements, and the registry reads `PODIUM_ATTESTATION_MAX_BYTES` and `PODIUM_ATTESTATION_MAX_BUNDLES`. The audit log gains `layer.attestation_verified`, `layer.attestation_failed`, and `layer.attestation_mark_reset`. See [Ingest verification](docs/signing-and-attestation/registry/ingest.md) and the [upgrade notes](docs/deployment/operations/upgrade-notes.md#signing-and-attestation-in-the-registry).
- **`podium attest init` and `podium layer register --trust-preset github-actions`**: `podium attest init` reads the repository's `origin` and writes `.github/workflows/podium-attest.yml`, a GitHub Actions workflow that signs each layer root on each push to the default branch with `actions/attest-build-provenance` and publishes the signed state to the `podium/signed` branch as an append-only commit, and it prints the registration command for each `--root`. The workflow signs and publishes only the tip of the default branch (a re-run of the publish job of an older run publishes nothing), installs the `podium` release that wrote it (at least 0.8.0) after verifying its build provenance attestation, pins each action to a commit, restores other signers' bundles from `podium/signed`, retries a push that another writer beat, and takes a `recover` input that rebuilds the attestation directories. `--shared-workflow <owner>/<repo>` writes a workflow that calls an organization's shared workflow, which `--reusable` writes. `--trust-preset github-actions` requests the repository's record from `https://api.github.com` with the token in `GH_TOKEN` or `GITHUB_TOKEN` and registers the layer at `podium/signed` with mode `require` and a signer bound to the repository's URL, repository and owner identifiers, and default branch; `--trust`, `--ref`, and `--trust-signer` replace parts of it. It sends no request for a `--repo` outside `github.com`, and it registers nothing and prints the explicit trust flags for a failed request, a renamed repository, and a private or internal one. `PODIUM_GITHUB_API_TIMEOUT` (default `30s`) bounds the request. See [Signing with GitHub Actions](docs/signing-and-attestation/authors/github-actions.md).
- **Attested release binaries**: the release workflow attests each published binary with `actions/attest-build-provenance`; verify one with `gh attestation verify <file> --repo lennylabs/podium --cert-identity https://github.com/lennylabs/podium/.github/workflows/release.yml@refs/tags/vX.Y.Z --cert-oidc-issuer https://token.actions.githubusercontent.com --deny-self-hosted-runners`. See [`podium attest init`](docs/signing-and-attestation/authors/github-actions.md#podium-attest-init).
- **`podium attest import` and `podium attest check`**: `podium attest import` copies signed Sigstore bundles, one per file or several as JSON Lines, into a layer's attestation directory, `.podium/attestations/` at the layer root, each under `<hex>.sigstore.json` named by the SHA-256 of the bytes it writes. It removes the certificates that each RFC 3161 timestamp embeds, which the Python Sigstore library refuses out of DER order, and changes no other member. It refuses a bundle whose signature does not verify under its own leaf certificate's key, and a symbolic link at `.podium` or `.podium/attestations`. It then removes each bundle file that matches no current package or layer digest, that the imported bundles of its signer and predicate type supersede, that does not parse, or that exceeds `PODIUM_ATTESTATION_MAX_BYTES` (default 1 MiB, at most 1 GiB), and keeps other signers' bundles while they cover current content; `--no-prune` skips the removal. `podium attest check` compares the directory with the layer and exits 1 when a package or the layer subject has no matching subject, printing each such package's resolution state and resolved fields. With `--requirements` it verifies each bundle against a requirements file under the registry's acceptance conditions and bindings, with `--trusted-root <instance>=<file>` for an instance other than `public-good`, and with `--commit` it lists the packages whose working tree differs from the commit. `PODIUM_ATTESTATION_MAX_BUNDLES` (default 64, at most 4096) bounds the directory. `podium layer show <id> --requirements` writes the requirements file of a registered layer. See [`podium attest import`](docs/reference/cli.md#podium-attest-import) and [`podium attest check`](docs/reference/cli.md#podium-attest-check).
- **`podium attest` writes the subjects of an author attestation**: the command walks one layer and writes the layer subject with the layer digest and one subject per artifact with its package digest, in the format of the `sha256sum` tool (`--format checksums`, the default) or as in-toto statements (`--format statement`) for a signing tool. A statement carries the predicate type `https://lennylabs.github.io/podium/attestation/subjects/v1` with an empty predicate, and `--predicate-type` sets another type. `--commit <rev>` reads a `git` layer from the commit's tree with the walk registry ingest applies, so the digests match the registry's; a checkout with line-ending or Git LFS filters, symbolic links, or case-colliding paths digests differently, and the command warns when it reads a Git working tree without `--commit`. `--max-subjects` (default 1024) splits a large layer over several files, and runs for several layer roots can share one `--out`. The command refuses a layer that holds a package with no subject name, such as a directory name with a line feed, and writes no file. It does not sign. See [`podium attest`](docs/reference/cli.md#podium-attest).
- **The `lint.non_portable_name` warning**: lint warns on an artifact whose canonical ID or bundled resource path holds a segment that some file system resolves to another name: a trailing `.` or space, one of `< > : " | ? *`, a Windows device name such as `aux` or `CON .txt`, a code point that HFS+ ignores, or an 8.3 short name such as `GIT~1`. The artifact is stored. Registry ingest reports the warning among the advisories that `podium layer reingest` prints, and `podium lint` and `podium attest` report it as well.
- **A deadline on each `git` layer snapshot**: every ingest of a `git` layer, from a webhook, `podium layer reingest`, or `podium layer watch`, clones under `PODIUM_GIT_FETCH_TIMEOUT` (`registry.yaml` key `git_fetch_timeout`, default `10m`) over `http`, `https`, `ssh`, scp-like, and `git://` remotes, including an `ssh` remote's connection and handshake. A remote that hangs or trickles data no longer holds the ingest and the layer's ingest claim indefinitely: a snapshot that does not finish within the deadline fails the ingest with `ingest.source_unreachable` and a message that names the setting, hands the claim back, and leaves the served artifacts in place. A clone that takes longer than the default, such as the full-history clone of a large repository, previously succeeded and now fails with `ingest.source_unreachable`; raising `PODIUM_GIT_FETCH_TIMEOUT` above its clone time restores it, as the upgrade notes describe. A value that is not a duration above zero refuses startup with `config.invalid`. `podium config show --server` reports the resolved value as `git_fetch_timeout`.
- **Warnings for layer visibility a registry does not apply**: a registry with no request-time identity verifier, or in public mode, resolves every caller as anonymous-public, so every caller sees every layer whatever its `visibility`. On such a registry, a successful `POST /v1/layers`, `POST|PUT /v1/layers/update`, or `POST /v1/layers/restore` response whose layer sets no `public` grant now carries a `warnings` array that names the layer and its declared visibility and states that every caller sees it. Without an identity provider, the warning also states that every caller can update or unregister the layer and that the declaration takes effect once an identity provider is configured; in public mode, it states that the declaration takes effect once public mode is turned off and a provider is configured. A layer stored under `PODIUM_DEFAULT_LAYER_VISIBILITY=private`, as on the docker-compose stack, is warned as private. `podium layer register`, `podium layer update`, and `podium layer restore` write each warning to standard error with a `warning: ` prefix, and the web UI shows it beside the outcome of a registration, an update, or a restore. At startup, after the declared and `--layer-path` layers are seeded, such a registry logs one warning that counts the layers with no `public` grant in the tenant it serves and lists up to 20 of their IDs. The member is omitted from every other response, and nothing that worked before is refused. [Access control](docs/deployment/content/access-control.md#when-visibility-is-not-enforced) describes the condition.
- **The package digest of each stored version**: ingest now stores the package digest of each version, and a `load_artifact` response serves it in a new `package_digest` member outside the delivery record, which no consumer check reads. A batch item does not carry it. `podium artifact show` prints it on standard error in its default output and carries it in its `--json` object. The first start of this release fills the digest of every stored version from the stored documents and resource content hashes, with the resolution stored-row admission applies and without reading object storage, and records completion so later starts skip it. `podium admin migrate-to-standard` copies the digest and has the target fill any version stored without one. A version that has no digest is served without the member until a reingest finds it unchanged and stores its digest. See the [upgrade notes](docs/deployment/operations/upgrade-notes.md#package-digest-of-stored-versions).

- **Sigstore instances and trusted roots for author attestation**: the registry loads the Sigstore instances that author attestations will be verified against at its start. The `public-good` instance is built in. Its trusted root is refreshed in the background through the Sigstore TUF repository every `PODIUM_SIGSTORE_ROOT_REFRESH` (default `24h`, at least `1m`), under the deadline `PODIUM_SIGSTORE_ROOT_REFRESH_TIMEOUT` (default `30s`) with retry delays from 1 minute up to the interval, but only on a registry that verifies on that instance, so a registry whose policies name no `public-good` signer makes no TUF request and creates no directory. The last verified root is kept in `sigstore/public-good/` beside the SQLite store file and used when a refresh fails, and each binary embeds the root that was current at its release. The root in use is refused once it is older than `PODIUM_SIGSTORE_ROOT_MAX_AGE` (default `2160h`, `0` for no limit); a binary built from source counts its embedded root as older than any limit until a refresh succeeds. `PODIUM_ATTESTATION_TRUSTED_ROOT_FILE` names a static `public-good` root for an air-gapped registry, and the `registry.yaml` key `sigstore.instances` adds GitHub's instance (`github`) and operator-defined instances, each with a trusted root file. A trusted root file that cannot be read or parsed or that holds more than one root, a root with a timestamp authority entry that begins with a CA certificate, an invalid instance entry, and an invalid duration refuse startup with `config.invalid`. The start logs the digest and root time of each root and a warning for a timestamp authority with a SHA-1 chain, and `podium config show --server` lists the instances and settings. `PODIUM_SIGSTORE_TRUSTED_ROOT_FILE` keeps its meaning for `podium sign` and `podium verify` and is not read for attestations. See the [configuration reference](docs/reference/configuration.md#author-attestation) and the [upgrade notes](docs/deployment/operations/upgrade-notes.md#signing-and-attestation-in-the-registry).
- **Layer trust policy**: each layer carries a trust policy, `trust_mode` (`none`, `warn`, or `require`, where empty takes the new `PODIUM_LAYER_TRUST_DEFAULT`, default `none`), `trust_requirements` (requirements of signers with an optional `predicate_type`), and `trust_layer_root` for a `local` layer. A signer names an OIDC issuer and a certificate identity, a source binding or `any_source`, a ref binding or `any_ref`, and an optional Sigstore instance from `sigstore.instances`. For a workflow in a `git` layer's own `https` repository, the registry derives `source_repository` and `source_repository_ref` from the identity. The layer endpoints, `registry.yaml` layer declarations, and the new `podium layer register` and `podium layer update` flags `--trust`, `--trust-signer`, `--trust-source-repository`, `--trust-source-owner`, `--trust-source-repository-id`, `--trust-source-owner-id`, `--trust-source-repository-ref`, `--trust-any-source`, `--trust-any-ref`, `--trust-instance`, `--trust-layer-root`, and `--clear-trust-requirements` set it, and the new `podium layer show <id>` prints a layer with its policy. A policy that breaks a rule, a misspelled trust member, and a trust member for a layer declared in `registry.yaml` are refused with `registry.invalid_argument` at the endpoints; while `PODIUM_LAYER_TRUST_DEFAULT` is `warn` or `require`, so is a registration that sets no policy. A declaration whose policy breaks a rule refuses startup with the new `config.invalid_layer_trust`, as does an invalid `PODIUM_LAYER_TRUST_DEFAULT`. A policy change is recorded on the layer's audit event, and each start logs a layer that the default leaves with no requirement. See [Layer trust policy](docs/deployment/content/layers.md#layer-trust-policy) and the [upgrade notes](docs/deployment/operations/upgrade-notes.md#signing-and-attestation-in-the-registry).

### Changed

- **The registry-managed signer and verifier accept only `sha256:` and `sha384:` values**: they sign and verify the 32 or 48 bytes of a `sha256:` value with 64 lowercase hexadecimal digits or a `sha384:` value with 96, in Go, `podium sign`, `podium verify`, and both SDKs. The signer refuses any other value and signs nothing, and the verifier refuses it with `materialize.signature_invalid` before it checks a signature, so a value with an uppercase digit, an unknown tag such as `md5:` or `sha3-256:`, or a digit count that does not match the tag no longer signs or verifies; the Fixed entry on the tag of the signed value describes the 0.7.0 behavior this closes. Under the default `registry-managed` provider, a `podium sign --content-hash` or `podium verify --content-hash` value with uppercase digits now fails; pass it in lowercase. See the [upgrade notes](docs/deployment/operations/upgrade-notes.md#sha-384-digests-in-delivery-record-version-3).
- **One table on every domain page of the web UI**: a domain page shows its subdomains as tiles, in the order `load_domain` lists them and with no artifact count, above one table of its artifacts, and its header states the listing's two counts as "N here · M in all". The table reads the domain listing 25 rows at a time and reads the next page as the reader scrolls to within one screen of its last row, one page at a time, stating a page in flight and a failed one, with **Try again**, under the rows, and announcing the shown count to assistive technology when a page adds rows or the filter changes. A segmented control chooses **This domain** or **Including subdomains**, each with its count, the address carries the choice as `?subdomains`, and a domain whose two counts are equal shows no control. The table has Artifact, Type, Version, Loads, and Description columns, a Domain column under **Including subdomains**, headers that order the table, and a filter on the ID, the name, and the tags, and it states how many of the matching artifacts it shows. The Loads column reads the usage of each page of rows as that page arrives, so every row states the figure the usage report answered for it and the rows already shown keep theirs. The card list, the curated rows, the folded group, the compact table, and the trimmed-listing continuation are gone. See [The domain page in the web UI](docs/consuming/browsing-the-catalog.md#the-domain-page-in-the-web-ui).
- **Backward-incompatible: same-ID copies at ingest**: from the first start of 0.8.0, after `layer-copies-1`, an ingest stores an artifact whose ID or version another layer holds as the ingesting layer's own copy, and each caller is served the copy of its serving layer. `ingest.collision` is removed. Version immutability and content-hash uniqueness apply per layer, artifact, and version, so two layers can hold one version with different bytes; a registry-assigned `0.0.0-auto.<N>` derives `N` from the ingesting layer's rows alone; `artifact.deprecated` is decided against the ingesting layer's earlier versions; and the artifact-count quota counts each pair of a layer and an artifact ID. A source that holds an artifact 0.7.0 rejected stores it at its next ingest. Against a local catalog, `podium sync`, `--dry-run`, `podium sync override`, `--config` targets, and marketplace renders keep the copy of the highest-precedence layer, record that layer in the lock, write `overridden: <id> in layer "<layer>"; the copy of layer "<layer>" is kept` on standard error, and exit 0 on its account, where 0.7.0 dropped the higher-precedence copy and exited 1; `podium lint` reports the new warning `lint.shadowed_artifact` in place of failing the walk. `pkg/registry/filesystem` drops `CollisionPolicyError` and `CollisionPolicyDrop` and reports overridden copies through `WalkOptions.OnShadow`. See [Copies at ingest](docs/deployment/content/layers.md#copies-at-ingest) and the [upgrade notes](docs/deployment/operations/upgrade-notes.md#copies-of-one-id-at-ingest).
- **Each caller is served the copy of its serving layer**: when several layers hold one artifact ID, a load that names no layer serves the copy of the first layer that holds the ID in the caller's resolution order: the caller's own user-defined layers, then the admin-defined layers, then every other user-defined layer the caller sees, then the rows an earlier release stored with no layer. Within each group a higher stored order ranks higher, and equal orders rank by layer ID, the greater ID higher. A personal copy therefore overrides an admin copy for its owner and for no other caller; an admin who reads with `as_admin` is served the admin copy ahead of another user's personal copy, and the admin's own personal copy ahead of both; and a registry that does not enforce visibility ranks every personal layer below the admin-defined layers. The version resolves within the serving layer's copy, so `latest` is the serving layer's newest version and a pinned version, range, or content hash that only another layer holds is answered with `registry.not_found` where it was served before. A session records the serving layer with the version and keeps that copy while its layer stays in the caller's view. The `load_artifact` response, each batch item, and each sync-manifest entry carry `overrides`, the overridden layers the caller sees, highest first, so the entity tag of such a response changes once more. Search, `load_domain`, the catalog, the sync manifest, `dependents_of`, the dependency ranking signal, the scope preview, the visible storage figure, and the usage, overlap, and coverage reports read the same copy, and the coverage report counts an artifact served from the rows with no layer in `totals` and in no layer entry. The `layers` lists of the coverage report, the usage report, and the scope preview follow the caller's resolution order, lowest first, so on a registry that does not enforce visibility they list the user-defined layers before the admin-defined layers. This applies to the copies that each layer's ingest now stores and to the copies a store already held. See [Copies of one ID in several layers](docs/deployment/content/layers.md#copies-of-one-id-in-several-layers) and the [upgrade notes](docs/deployment/operations/upgrade-notes.md#resolution-of-copies-in-several-layers).
- **Semantic overlap per copy, and per-copy checks on attestation, object, and ranking reads**: when several layers hold one artifact ID, each layer's versions of it are a separate copy. The registry computes semantic overlap records and computation entries per copy, at the current version of the copy's own layer, and never compares a copy with another copy of its own ID, so whether a copy is computed no longer depends on the version another layer holds. `GET /v1/overlap` reads the copy that serves each ID to the caller, `computed` and `total` count those copies, and the report never names or counts a copy of a layer the caller cannot see. A computation takes its `PODIUM_LINT_SEMANTIC_NEIGHBORS` nearest peers across the tenant before visibility applies, so with a small neighbour count a hidden copy can take a peer slot, as a hidden artifact of another ID already could. `GET /v1/attestations/{digest}` matches a link to the caller's visible versions by layer, ID, and version, admits the links of a copy that another of the caller's layers overrides, and withholds a bundle for a subject in a hidden layer only when no version the caller sees carries the same ID and package digest. The filesystem backend's `/objects/{content_hash}` route also serves a resource of such an overridden copy, which a load that names the copy's layer hands out. The search ranking signal counts a dependent only when the layer that recorded its reference serves the dependent to the caller. [Finding overlapping artifacts](docs/managing/overlap.md#what-the-caller-sees) and [Get an attestation](docs/reference/http-api.md#get-an-attestation) give the rules.
- **The `load_artifact` entity tag names the served copy**: the tag is `"<content_hash>+<fingerprint>"` on every response, and the fingerprint covers the delivery record version, the serving layer, the ingest time, `overrides`, and the attestation members, so two layers whose copies share a content hash never share a tag. A client that sends back the tag it received gets the full response once for each record it cached under a 0.7.0 tag. A `load_artifact` whose `id` holds `@` is refused with `400 registry.invalid_argument` where 0.7.0 answered `404`. See the [upgrade notes](docs/deployment/operations/upgrade-notes.md#entity-tags-and-layer-qualified-loads).
- **Backward-incompatible: 0.8.0 is a rollback floor for per-layer keys**: the metadata store keys stored artifact versions, the vector outbox, attestation links, and semantic overlap records by layer, through the key migration `layer-keys-1`. Every 0.7.0 process stops before the first 0.8.0 process starts, and the operator backs up the metadata store, a collocated vector store, the registry signing key that signs the store, and the configuration first. The default single-node layout migrates at its first start; every other store runs `podium-server layer-keys migrate` or `podium admin layer-keys migrate`, which needs no embedding configuration, before it, and a start over an unmigrated store exits with `config.layer_keys_migration_required`. A Helm deployment runs the migration as the migrate Job's new `migration.mode: layer-keys`, with neither `--atomic` nor `--rollback-on-failure`. A start, the command, and `podium admin migrate-to-standard` on its target refuse a store that a newer release migrated with `config.store_from_newer_release`. A rollback to 0.7.0 restores the pre-upgrade backup, applies the access changes made since then again, and loses every write 0.8.0 made to the metadata store; 0.8.0 ships no downgrade command. The `sign-stored-rows` plan digest covers each row's layer under the tag `podium/sign-stored-rows-plan/2`, so a dry run and a run use one release. The key migration `vector-keys-1`, which runs after `layer-keys-1` under the same rules, keys the search vectors by layer: pgvector and sqlite-vec give each vector that records no layer the layer of its stored version, delete the vectors no stored version or `DOMAIN.md` record holds, and rebuild their key, and Pinecone, Weaviate Cloud, and Qdrant Cloud record a re-key work list that the outbox drain moves to the per-layer IDs after the registry serves. Weaviate Cloud and Qdrant Cloud IDs are derived from the tenant, the layer, the artifact ID, and the version with SHA-256. The migration looks for the pgvector or sqlite-vec table whatever the vector settings say, in the SQLite store's file or in the metadata database and the `PODIUM_PGVECTOR_DSN` database, and records a part only after it has checked the tables there; while a part has no record, a database that does not open refuses the start or the command with the new `config.vector_store_unavailable`, so the first start of a new install whose pgvector database is down refuses rather than serving BM25-only. A start or run that finds a table's key in the earlier form although the parts are recorded runs them again or refuses with `config.layer_keys_migration_required`. The work list is written on every store, a write of a version's vector marks its entry first, and an outbox completion removes a row only while the row is the enqueue the attempt read, so the pass never leaves the earlier vector in place of a newer one. Each re-key entry runs under the new `PODIUM_VECTOR_REKEY_TIMEOUT_SECONDS` (default 30), and the open of pgvector at startup, its connection included, under the new `PODIUM_PGVECTOR_SETUP_TIMEOUT_SECONDS` (default 60). The key migration `layer-copies-1` runs last and drops the transitional unique indexes over tenant, artifact ID, and version that `layer-keys-1` and `vector-keys-1` add, from the stored versions, the vector outbox, and the pgvector or sqlite-vec table, after which two layers can hold one artifact version; it records `layer-copies-1` on SQLite, and `layer-copies-1/<tenant-id>`, `layer-copies-1/public`, and `layer-copies-1/vectors` for a separate pgvector database on Postgres. The schema setup creates no transitional index, and every start and run looks for one whatever the records say, because a start of an earlier release creates one again before it refuses the store; a found index is dropped, or refuses a start that may not change the store with `config.layer_keys_migration_required`. A tenant creation runs the tenant's key-migration parts before it writes the tenant; on Postgres, a creation over an org schema that holds stored versions and has no tenant writes no tenant and is refused with `config.layer_keys_migration_required`, which `POST /v1/admin/tenants` answers with `409` and `retryable: false`. [Rollback floor for per-layer keys](docs/deployment/operations/upgrade-notes.md#rollback-floor-for-per-layer-keys) gives the upgrade, rollback, and return procedures.
- **Errors of MCP resource requests** (backward-incompatible for MCP clients that read the old envelope): `podium-mcp` answers a failed `resources/list` or `resources/read` with a JSON-RPC error rather than putting the error envelope in the JSON-RPC result. The error's code is `-32002` for `registry.not_found`, `-32602` for `registry.invalid_argument`, and `-32603` otherwise; its `message` is the envelope's message, with control characters removed and at most 1024 code points kept, and the upgrade message for a client version refusal; and its `data` is the envelope, with the attestation notices of a refused read in `data.attestation_warning`. A URI that is neither `podium://artifact/<id>` nor `podium://artifact/<id>@layer:<layer-ref>` is now refused with `registry.invalid_argument`, and a registry answer that names no artifact with `registry.not_found`, where they were `resources.invalid_argument` and `resources.not_found`. See the [upgrade notes](docs/deployment/operations/upgrade-notes.md#errors-of-mcp-resource-requests).
- **Copy controls of the web UI return to rest**: a copy control reports "Copied" for two seconds after a press and then returns to its resting state, and a second press starts the two seconds again. "Not copied", which asks the reader to copy the value by hand, stays until the next press or until the control loses focus. Each press is announced to assistive technology, a repeated outcome included. The report keeps its place, so nothing beside the control moves.
- **Backward-incompatible: an unset or blank `${NAME}` in `registry.yaml` refuses the start**: a `${NAME}` reference whose variable is unset, empty, or white space alone now fails startup with `config.invalid` naming the file, the line, and the variable, where 0.7.0 substituted the empty string. A reference that may be absent needs a default, `${NAME:-default}` or `${NAME:-}`. Unsupported forms such as `${NAME-default}` and nested defaults refuse the start too, and `$${` writes a literal `${`. A `$${NAME}` already in a file changes from `$` plus the value to the literal `${NAME}` without a refusal. [Upgrade notes](docs/deployment/operations/upgrade-notes.md#name-references-in-registryyaml-backward-incompatible) list what to change.
- **The vector backend SPI carries layers**: a custom `RegistrySearchProvider` plugin implements the new method signatures. `Put`, `PutModel`, and `PutText` take the layer of the row after the tenant, `Query`, `QueryModel`, and `QueryText` take a `vector.Filter` that the backend applies before it selects the nearest rows, and each `Match` reports the row's layer. The zero `vector.Filter` matches no row. A new `DeleteLayer` method removes every row of a layer. `Delete` and `StoredVector` address a row by its layer, `vector.RowKey` carries the layer, and a backend whose rows are keyed by layer implements the new `KeyMigrator` or `OldIDs` capability to take part in `vector-keys-1`.
- **`podium sync` exits 2 for a `sync.yaml` that cannot be read or does not parse**: a `sync.yaml` scope or a `--config` file that exists and cannot be read, such as a directory at its path, that is not valid YAML, that holds a value the schema does not accept, such as a `defaults.registry` list, or that holds a YAML anchor or alias, is a file that loads for no reader of its `defaults.attestation` block. `podium sync` now refuses it in every mode, `--check` and `--config` included, with `config.attestation_policy_unavailable` and exit status 2, as `podium verify` and `podium-mcp` already did. It exited 1 before. A `podium sync override` that re-materializes refuses such a file the same way before it records a toggle. A `listing_budgets` value of the wrong YAML type still exits 1. `podium sync override` over a `sync.lock` that cannot be read, such as one that does not parse, now names it and records its toggles in a new lock, as `podium sync` does, rather than failing.
- **Building from source requires Go 1.27.4**: the module now depends on `sigstore-go` 1.4.0 for author attestation bundle verification, which requires Go 1.27, and the module names the 1.27.4 patch release, which fixes standard-library vulnerabilities in earlier 1.27 releases. The container build uses a Go 1.27.4 builder image. Release binaries and the container image are unaffected.
- **A skill with no `SKILL.md` is refused on its own**: an artifact whose `ARTIFACT.md` declares `type: skill` and whose directory holds no `SKILL.md` failed the ingest of its whole layer, `podium lint`, and a filesystem-source `podium sync`. It is now refused per artifact under the unparseable-manifest rule with `ingest.invalid_artifact` and `details.constraint: "manifest_unparseable"`, with a reason that names the missing `SKILL.md`, and the other artifacts of the layer are ingested, linted, and synced. See the [upgrade notes](docs/deployment/operations/upgrade-notes.md#skills-whose-skillmd-is-missing-or-does-not-parse).
- **An unreadable file of a package whose manifest does not parse fails the layer**: ingest, `podium lint`, and a filesystem-source `podium sync` now read every file of such a package, because its package digest covers them. A file that cannot be read, such as a dangling symbolic link or one that leaves a `local` layer's directory, now fails the walk of the whole layer, as it already did for a package whose manifest parses; earlier releases refused the unparseable artifact alone without reading its files. See the [upgrade notes](docs/deployment/operations/upgrade-notes.md#files-of-an-unparseable-package-that-cannot-be-read).
- **An `ARTIFACT.md` below a dot-prefixed directory of a package belongs to that package**: a directory such as `.claude/` inside a package that carried an `ARTIFACT.md` was left out of the package, although discovery never found it as a package, so its files belonged to no artifact. Its files are now bundled resources of the enclosing package. The content hash of an affected package changes at its next ingest, so a package that declares its version needs a new version, and again after a rollback to 0.7.0. See the [upgrade notes](docs/deployment/operations/upgrade-notes.md#artifactmd-below-a-dot-prefixed-directory-of-a-package).
- **A filesystem layer whose path is a symbolic link is walked as the directory it names**: a filesystem-source `podium sync`, `podium lint`, and the podium-mcp workspace overlay found no package and no `DOMAIN.md` in a layer or overlay path that was a symbolic link to a directory, while registry ingest of the same path read it. The filesystem walk and the domain walk now resolve the path first. See the [upgrade notes](docs/deployment/operations/upgrade-notes.md#filesystem-layer-paths-that-are-symbolic-links).
- **Stored-row admission no longer resolves a skill from its `ARTIFACT.md` alone**: a stored skill row whose `SKILL.md` does not parse was served with the sensitivity, deprecation flag, and replacement of its manifest. It is now served with its stored values, as a row whose manifest does not parse is. Ingest refuses such a skill, so only a row an earlier release stored is affected.
- **An identity provider value the registry does not recognize refuses startup**: a `PODIUM_IDENTITY_PROVIDER` or `identity_provider.type` other than `oidc-jwt`, `trusted-headers`, `injected-session-token`, `external`, and `none` now stops the registry with `config.identity_provider_unverified`, naming the value, the providers the registry verifies, and `external`. Earlier releases started with such a value and verified no caller, so a mistyped provider name such as `oidc-jwy` showed every layer to every caller and skipped the loopback-bind refusal without an error. The new `external` value declares that authentication in front of the registry decides who reaches it and keeps the earlier behavior of a free-form label, except that a non-loopback bind now refuses startup with `config.public_bind_refused` unless `PODIUM_ALLOW_PUBLIC_BIND` is set. A registry that set a free-form label such as `oidc` sets `external` instead; see the [upgrade notes](docs/deployment/operations/upgrade-notes.md).
- **A registry restarted without its identity provider refuses to start**: each start under `oidc-jwt`, `trusted-headers`, or `injected-session-token` records verified identity in the metadata store, and a later start with no identity provider, with `PODIUM_IDENTITY_PROVIDER=external`, or in public mode exits with `config.identity_provider_removed` instead of showing every restricted layer to every caller. A deployment that drops its provider on purpose sets `PODIUM_ALLOW_IDENTITY_PROVIDER_REMOVAL=true` or passes `--allow-identity-provider-removal` for one start, which clears the record; leaving the setting in place disables the refusal, and a start on which it has no effect logs a warning. The refused start writes nothing to the store, so replicas still running with the provider keep their layer visibility, and `podium admin migrate-to-standard` copies the record to its target. A registry that never ran with a verified provider is unaffected. See the [upgrade notes](docs/deployment/operations/upgrade-notes.md#start-without-the-identity-provider-a-registry-ran-with).
- **Sigstore keyless signatures are Sigstore bundles verified by `sigstore-go`**: `podium sign --provider sigstore-keyless` prints a version 0.3 Sigstore bundle that carries the leaf certificate, the message signature over the content hash, the Rekor v2 entry with its inclusion proof and checkpoint, and the RFC 3161 timestamp, which `cosign` and the other Sigstore clients read. `podium verify --provider sigstore-keyless` verifies it with `sigstore-go`, and the hand-written verifier is removed. A keyless envelope that 0.7.0 printed is refused with `materialize.signature_invalid`; sign the content hash again. The registry stores no keyless signature, so stored rows and delivery signatures are unaffected. Verification keeps the code-signing usage rule, the validity windows, and the identity and issuer checks, and it changes in these ways: a trusted root that lists a certificate transparency log requires a signed certificate timestamp in the certificate; the leaf chains through the intermediates the trusted root lists; the certificate's subject alternative name holds exactly one email address or URI; the issuer comes from the Issuer (V2) extension alone; the key is an ECDSA P-256 key; the log entry's log ID selects the log whose key signs the checkpoint; and a trusted root whose log entry has no `validFor.start` or a key type the library does not read no longer loads. See the [upgrade notes](docs/deployment/operations/upgrade-notes.md#sigstore-keyless-signatures-as-sigstore-bundles).
- **A `git` layer clones a bounded depth of history**: each ingest of a `git` layer clones the tracked ref alone, with no tags, at a depth of `PODIUM_GIT_FETCH_DEPTH` commits (`registry.yaml` key `git_fetch_depth`, default `16`), where it cloned the complete history once a layer had a last ingested commit. The ingest fetches again at four times the depth while the force-push check cannot decide from the history it holds, up to the complete history, and a round that adds no commit ends it. A rewritten history is reported only when the complete history of the ref lacks the last ingested commit, and a remote that cannot serve the history the check needs, such as a shallow mirror, fails the ingest with `ingest.source_unreachable`. `PODIUM_GIT_FETCH_TIMEOUT` bounds the clone and every deeper fetch of one ingest together, and an ingest that reaches it carries `details` with `constraint: "fetch_deadline"`, `setting`, `operation`, and `depth` in the reingest response. A `PODIUM_GIT_FETCH_DEPTH` that is not an integer from 1 to 2147483646 refuses startup with `config.invalid`. The `LayerSourceProvider` SPI gains an optional lineage declaration and lineage query, which the `git` provider answers and the `local` provider does not; ingest verification sends it. See the [upgrade notes](docs/deployment/operations/upgrade-notes.md#bounded-git-fetch).
- **The visibility of a `--layer-path` layer under `warn` and `require` follows the direction of a change**: a `.layer-config` that admits fewer callers applies at the next start and in every ingest cycle, before the cycle stores an artifact, and one that admits more callers applies only after a cycle passes the layer step over a signed state that holds it, so a party who can write the directory cannot widen the layer without a signature. The layer object gains the read-only `visibility_source` and `visibility_pending`, which `podium layer show` prints beside the visibility in force. A file that a later cycle cannot parse, or that holds an entry the visibility rules refuse, makes the layer visible to no caller, a layer whose row a start creates is bounded by `PODIUM_DEFAULT_LAYER_VISIBILITY`, and each change records `layer.config_changed` with the cause `start` or `cycle`. A narrowing through `podium layer update` lasts until the next cycle that passes the layer step, and the update warns about it. `podium layer reorder` and an update without a visibility flag keep the stored visibility. A read that cannot read the layer rows uses the rows of its tenant's last successful read rather than the layers of the start. Under `none` each start applies the file, as before. See [Visibility of a `--layer-path` layer](docs/signing-and-attestation/registry/ingest.md#visibility-of-a---layer-path-layer) and the [upgrade notes](docs/deployment/operations/upgrade-notes.md#signing-and-attestation-in-the-registry).
- **A workspace `.podium` that is a symbolic link fails `podium sync`**: `podium sync`, `podium sync override`, `podium sync save-as`, `podium profile edit`, and `podium init` in a workspace now fail before writing anything when the target's `.podium` is a symbolic link or not a directory, with an error that names `.podium`. Earlier releases read and wrote the lock and `sync.yaml` through the link. Replace the link with a directory; see the [upgrade notes](docs/deployment/operations/upgrade-notes.md).
- **Command output and documentation pages name no specification sections**: flag help, command synopses, startup refusals, warnings, log lines, lint diagnostics, Prometheus metric help, and the MCP meta-tool parameter descriptions no longer cite specification section numbers, and neither do the documentation pages. `podium lint --help` describes `-offline` as skipping the URL HEAD check. The `podium admin --help` listing and the `sign-stored-rows` usage text describe the command as rewriting stored content hashes under the current release's rules or, once that rewrite is recorded, re-signing the rows a verification-only key verifies. A consumer trust policy file whose instance name breaks the naming rule is now refused with a message that states the rule: 1 to 64 characters from a-z, 0-9, `.`, `_`, and `-`, beginning with a letter or a digit. `podium`, `podium-mcp`, `podium-py`, and `podium-ts` refuse it with the same rule. A script that matched a section number in this output must match other text of the message.
- **A freeze window is checked once, when an ingest starts**: a cycle checked the freeze windows before it claimed the layer and again after it fetched its snapshot, so a window that opened during a long Git fetch refused the cycle with `ingest.frozen` after the fetch. The cycle now reuses the decision it made when it started. See [Freeze windows and break-glass](docs/managing/lifecycle.md#freeze-windows-and-break-glass).
- **A load reads the rows of one ID**: a `load_artifact` that names no layer, and each entry of a bulk load, read every stored version of the tenant to resolve one ID, so its time grew with the tenant's whole catalog. Such a load now reads only the loaded ID's versions in the layers the caller can see. On a SQLite store with 200 layers and 50,000 versions, a load took 1.4 ms in place of 170 ms. A load on a registry in public mode still reads the whole catalog.

### Fixed

- **Registry-managed signatures bind the tag of the signed value**: in 0.7.0, the registry-managed verifier in Go, `podium verify`, and both SDKs discarded the tag of the value a signature covered and checked only its hexadecimal digits, so a signature over a `sha256:` value also verified for a `sha3-256:`, `md5:`, or any other tagged value that carried the same digits, and for the same digits in uppercase, and the signer signed such values. The verifier now refuses every value other than `sha256:` with 64 lowercase hexadecimal digits and `sha384:` with 96, with `materialize.signature_invalid`, before it checks the signature, and the signer signs nothing for such a value. See the [upgrade notes](docs/deployment/operations/upgrade-notes.md#sha-384-digests-in-delivery-record-version-3).
- **`podium sync override` sends the caller credential**: the override read the effective view and re-materialized the target without the credential that `podium sync` sends, so against a registry that verifies session tokens the `--add` and `--remove` form, the interactive checklist, and `podium sync override --dry-run` with no flags failed with `auth.untrusted_runtime` even with `PODIUM_SESSION_TOKEN` set, and against a registry that admits anonymous callers they read and wrote the anonymous view. Every form now sends the credential that `podium sync` sends.
- **Large resources of an admin diagnostic load**: a `load_artifact` with `as_admin` hands out `/objects/` links that carry `as_admin=1`, and the object route serves them to the admin who loaded the artifact, where it answered `404` for a layer outside that admin's own view. The route refuses such a link with `403 auth.forbidden` to a caller without the admin role, records the override in the audit log, and checks a link without the parameter against the caller's own view whatever the caller's role. See [Object bytes](docs/reference/http-api.md#object-bytes).
- **`load_domain` folding**: a folded subdomain no longer surfaces an artifact under an unlisted folder that no listed domain of the subdomain imports, or an artifact that the subdomain's own `exclude:` removes. It surfaces the artifacts of its subtree set whose home lies under it, less those the parent's `exclude:` matches. The fold decision counts those artifacts, and a subdomain that imports an artifact from outside itself does not fold, so a subdomain whose artifacts all arrive through `include:` no longer disappears from the map. See [Discovery rendering](docs/authoring/domains.md#discovery-rendering).
- **`load_domain` existence**: a domain that exists no longer answers `domain.not_found` when the response budget empties its notable list, or when the `mcp` client filter removes every artifact it holds. A path answers `domain.not_found` only when it resolves to no domain the caller can see.
- **Bitbucket webhook deliveries verify**: a `git` layer with `git_provider: bitbucket` refused every delivery from Bitbucket Cloud, Server, and Data Center with `401 ingest.webhook_invalid`, because the registry compared the `X-Hub-Signature` value to a bare hex digest while Bitbucket sends `sha256=<hex>`. The registry now reads the `sha256=` form, compares the digest in constant time, and refuses a value with another method or with no method. A `bitbucket` layer reads `X-Hub-Signature` alone, and no longer falls back to `X-Hub-Signature-256`. A sender that signed with a bare hex digest adds the `sha256=` prefix. See [Webhooks](docs/deployment/content/layer-sources.md#webhooks) and the [upgrade notes](docs/deployment/operations/upgrade-notes.md#layer-write-and-webhook-refusals).
- **An empty subject digest reveals no hidden version**: `GET /v1/attestations/{digest}` matched a statement subject whose `sha256` digest was empty or absent against a served version stored without a package digest, such as a row stored before the package digest fill. A party that placed a bundle in a layer it controls, with a subject that names an ID of a hidden layer and carries no digest, could tell from the `404` whether a version of that ID exists. A subject whose `sha256` digest is not 64 lowercase hexadecimal digits now matches no version, so the request is answered as it is when no version of the ID exists. See [Get an attestation](docs/reference/http-api.md#get-an-attestation).
- **Web UI layout**: the sidebar column's ground runs the full height of a page taller than the window, the edit dialog's Visibility group draws no border, as the register dialog's does not, and on a phone the layer panel's "lower row wins" wraps under the precedence label rather than beside it. An unchecked checkbox draws a stronger edge in both themes, and in the light theme a checkbox the keyboard reaches draws a darker outline, so each reaches 3:1 against its ground.
- **`podium-mcp` delivers a verified artifact its cache cannot store**: a load whose response passed verification was refused with a `cache:` error when the content cache could not be written, such as on a full disk or an unwritable cache directory. The artifact is now delivered and the cache error is logged. A later load of the artifact misses the cache: it goes to the registry, or returns the cache-miss error in `offline-only`.
- **The purge of deprecated versions deletes their vectors**: the store retention sweep removed a deprecated version 90 days after its deprecation and left its vector in the vector backend, where on pgvector and sqlite-vec it refused the vector of another layer's later copy of the version. The sweep now deletes each purged version's vector first, and on Pinecone, Weaviate Cloud, and Qdrant Cloud the vector under its earlier ID, and defers a tenant whose deletion fails with a `layer.purge_deferred` event whose `purge` field is the new `deprecated_versions`. See the [upgrade notes](docs/deployment/operations/upgrade-notes.md#layer-purge-deletes-the-layers-vectors).
- **Registries that start together on a new Postgres store**: two registry processes that opened one new Postgres metadata store at once, such as the replicas of a new install, could race on the metadata store's setup of the `public` schema, and one start failed with `pq: duplicate key value violates unique constraint "pg_type_typname_nsp_index"` until it was restarted. The metadata store's setup of `public` now runs under an advisory lock, as the setup of each tenant schema already did. Two registry processes that opened one new pgvector database at once failed the same way, on `CREATE EXTENSION vector` or `vec_artifacts`; the pgvector setup now runs under an advisory lock of its own.
- **An environment variable beats `registry.yaml` whatever its value**: `PODIUM_EMBEDDING_PROVIDER` set to the empty string, which disables embeddings, was overridden by a `registry.yaml` `embedding_provider.type`, so manifest and query text reached the provider the file named. `PODIUM_VECTOR_BACKEND` set to the empty string was overridden the same way, and a variable set to `0`, such as `PODIUM_OAUTH_JWKS_CACHE_TTL_SECONDS` or `PODIUM_READONLY_PROBE_INTERVAL`, was replaced by the file's value. A variable that holds a value now wins over the file. An empty value counts as unset for every server setting, with or without a file key, except for those two variables, and so does a white-space value outside the security settings. A security setting set to white space alone, such as `PODIUM_IDENTITY_PROVIDER`, `PODIUM_METRICS_TOKEN`, `PODIUM_CONFIG_FILE`, or `PODIUM_AUDIT_LOG_PATH`, refuses the start with `config.invalid`, and so do the endpoints whose default is a public service or the local host, such as `PODIUM_OPENAI_BASE_URL`, `PODIUM_S3_ENDPOINT`, and `PODIUM_OLLAMA_URL`, and so does every integer or duration variable set to a value that does not parse or lies outside its range, including `PODIUM_MAX_USER_LAYERS` and the quotas, which treated a bad value as 0. `PODIUM_TRACING` set to white space alone leaves tracing off. [Upgrade notes](docs/deployment/operations/upgrade-notes.md#environment-values-over-registryyaml) list what to check.
- **`podium config show --server` names the `registry.yaml` key a value came from**: the source column printed `default` for values the file set, among them `bind`, `public_mode`, the store and object-store settings, `layers.default_visibility`, and the read-only probe settings. It printed `registry.yaml` for some values the file did not set, and an empty source for an unset setting that only the environment sets, such as `operator_token`. The source is now the environment variable, `registry.yaml:<key>` with the file key, or `default`. A setting whose zero or empty value selects a default now shows the value in effect: `identity_provider.jwks_cache_ttl_seconds` shows 300 and `layers.max_user_layers` shows 3 where they showed 0, and the claim names, the token header, and `embedding_model` show `sub`, `groups`, `Authorization`, and the selected provider's model where they were empty. On a vector backend that embeds itself, the provider row shows `none (vector backend embeds)` and the model row the backend's inference model. [Upgrade notes](docs/deployment/operations/upgrade-notes.md#sources-in-podium-config-show---server) cover scripts that read the column.
- **`podium-mcp` compares a `latest` load only with that identity's earlier loads**: the stale `latest` check kept its revision marks per registry URL and artifact ID and its session references per session as well, whatever credential made the load. After one user's load of an artifact was accepted at a newer revision, another user's own `latest` was refused with `materialize.stale_resolution`, and the error's `reference_revision` named the newer revision that user cannot see. This happened when the token file or the keychain entry changed to another user in one `podium-mcp`, and when two `podium-mcp` processes ran as different users over one cache directory. Both values are now kept per account under the registry and the `PODIUM_TENANT_ID` value: a JWT's claims without those that describe one token, one sign-in, or one request (the refresh claims, `sid`, `session_state`, `acr`, `amr`, `event_id`, `origin_jti`, `signin_state`, `ipaddr`, and `authmethod`), so a refresh or a new login that changes only these claims keeps the marks and two users the registry tells apart never share them, and the credential itself otherwise, so each new value of an opaque token starts with no marks. At most 64 marks are kept per registry and artifact ID, and the marks of opaque tokens are deleted first, least recently used first, where an accepted `latest` load counts as a use and a use is recorded at most once a minute. Marks stored by earlier releases are not read, and `podium cache reset-revisions` deletes them. See the [upgrade notes](docs/deployment/operations/upgrade-notes.md#revision-marks-of-podium-mcp-per-identity).
- **A stopping registry waits for all of its background store writers**: the vector outbox drain, the semantic overlap startup pass and sweep, the usage flush and retention pass, the retry of the unserved-row pass, and webhook deliveries kept running after the registry closed its stores, so work in flight failed against a closed store, logged `sql: database is closed` or `context canceled` after the registry stopped, or, for a webhook delivery, recorded a failure on its receiver up to two minutes later. The shutdown now waits for their work in flight, within `PODIUM_SHUTDOWN_TIMEOUT`, as it waits for the store retention sweep, and names any still running when the deadline ends the wait. It cancels the other background work when it begins; webhook deliveries run until the deadline, including those for events that requests drained during the shutdown publish, and the open debounce windows are delivered when the wait begins. A webhook delivery still unfinished at the deadline is cancelled, logged with its event, trace ID, and receiver, not retried, and counts as neither a failure nor a success of its receiver. See the [configuration reference](docs/reference/configuration.md#shutdown).
- **The registry bounds the `latest` versions it records per session**: the registry recorded the first `latest` lookup of every `session_id` and never dropped one. The host chooses the `session_id`, so any caller could grow the registry's memory without limit by sending a new value on each load. Each registry process now keeps at most `PODIUM_SESSION_PIN_LIMIT` records per tenant, 100000 by default, evicting the least recently used one, and drops a record no load has used for `PODIUM_SESSION_PIN_IDLE_TIMEOUT`, 24 hours by default. A record takes the same memory whatever the length of the `session_id`, and `search_artifacts`, `load_artifact`, and the bulk load refuse a `session_id` longer than 256 bytes with `registry.invalid_argument`. A session whose record was dropped resolves `latest` again on its next load. A value that is not valid refuses startup with `config.invalid`, and `podium config show --server` reports both as `session_pins.limit` and `session_pins.idle_timeout`. See the [configuration reference](docs/reference/configuration.md#session-pins).
- **Responses no longer carry the text of a metadata store, driver, or other dependency error**: a request that failed because the metadata store, its database driver, the object store, or another dependency of the registry failed returned that dependency's error, including to anonymous callers on `/v1/search_artifacts`, `/v1/load_domain`, `/v1/load_artifact`, and `/v1/layers`. The text named the database host and port, schemas that carry tenant IDs, and, on tenant creation, the full `CREATE TABLE` statement. Such a failure is now answered with the same status and code, a fixed message for the code, and a new `trace_id` member, and the registry log records the underlying error under the same `trace_id`. The rule covers each `artifacts:batchLoad` item, the stored-row admission refusals, the refusal of an operator or admin check the registry cannot evaluate, and the SCIM receiver's reads, and `podium-mcp` passes `trace_id` through. A successful reingest or re-embed response reports an artifact that the signing provider, the object store, the embedding provider, or the vector backend failed with a fixed `reason` and `trace_id`; these reasons carried the provider's internal URL and address or the object store's bucket and endpoint. The registry log quotes each logged error, so an error holding a newline cannot forge a log line. See [Failures inside the registry](docs/reference/error-codes.md#failures-inside-the-registry) and the [upgrade notes](docs/deployment/operations/upgrade-notes.md#messages-of-failures-inside-the-registry).
- **`podium login` prints the identity of a token whose `groups` claim is one string**: an ID token whose `groups` claim held a single string, which identity providers emit for a user in exactly one group, made `podium login` print no `Logged in as:` line, and so did a `groups` array with an element that is not a string. `podium login` now reads the claim as the registry reads it: one string is one group, and it leaves out an element that is not a string and a value the registry drops. A claim of an unexpected type leaves that field out of the line and keeps the others. The `sub`, the `email`, and each group name are printed in double quotes when the value is not valid UTF-8, begins with a combining mark, is a group name that holds a comma, or holds the ASCII space, the double quote, the backslash, a character outside the letter, mark, number, punctuation, and symbol categories, a character with the Unicode property `Other_Default_Ignorable_Code_Point` or `Variation_Selector`, or U+2800. Inside the quotes, the double quote and the backslash are escaped, each of those characters other than the space and a leading combining mark is written as a backslash escape, and the space, the comma, and a leading combining mark are written as they are. A token can no longer write a terminal escape sequence or a second `Logged in as:` line into the output, reorder the line, make part of a value read as another field or as a quoted value, or make one group print as two. Characters outside that list that render blank in some fonts, and look-alike letters of another script, print as they are. [`podium login`](docs/reference/cli.md#podium-login--podium-logout) describes the printed identity.
- **A session's `latest` pin belongs to one tenant and one caller**: the registry recorded the first `latest` lookup of a `session_id` under the `session_id` and the artifact ID alone. The host chooses the `session_id`, so a caller in another tenant, another user, or an unauthenticated caller that sent the same value was served the version the first caller's session resolved whenever that version was visible to it, and the answer told it which version the other session had pinned. The registry now records the pin under the request's tenant and the caller's subject as well, with every unauthenticated request counted as one caller, and serves a pinned version only while the caller can see it. See the [upgrade notes](docs/deployment/operations/upgrade-notes.md#session-pins-per-tenant-and-caller).
- **SQLite writes wait for another writer instead of failing with `database is locked`**: a SQLite store transaction that read a row before writing it, such as a layer registration, took the database's write lock only at its first write, and SQLite fails that upgrade at once, without the busy timeout, while another connection or process writes the file. The SQLite store and the sqlite-vec backend now start each transaction with the write lock and wait for the other writer under the busy timeout. A registry shutdown also waits, for up to the new `PODIUM_SHUTDOWN_TIMEOUT`, for the store retention sweep it started before it closes the store, so the sweep does not write the file after the process stops serving.
- **`DOMAIN.md` content is removed with its layer and its file**: the registry kept every `DOMAIN.md` it ingested. A `DOMAIN.md` deleted from its source, and every `DOMAIN.md` of an unregistered or purged layer, stayed stored and served: to the next holder of the layer ID, which could be another user, and to every caller on a registry in public mode or with no identity provider. A `DOMAIN.md` now follows the lifecycle of its layer's artifacts: an ingest removes the ones its source no longer holds, an unregister hides them, a restore serves them again, the purge deletes them, a registration under the ID hides any an earlier registration left, and each start and each store retention sweep hide the ones an earlier release kept behind an unregister. An ingest that cannot read a `DOMAIN.md` fails before it changes anything. The in-memory store also kept two layers' records apart only by a joined string, so a layer named `notes/x` could overwrite a `DOMAIN.md` of the layer `notes`. See [`DOMAIN.md` records of unregistered layers](docs/deployment/operations/upgrade-notes.md#domainmd-records-of-unregistered-layers).
- **Writes that the next start would undo on a layer declared in `registry.yaml` are refused**: an update or a registration that changed a declared layer's visibility, source, `ref`, `local_path`, git settings, or owner, a reorder that wrote it another order, and an unregister of it were answered with success, and the next start restored the declaration and registered the layer again. They are now refused with `registry.invalid_argument`, as a trust policy change on a declared layer already was. A declared layer removed from `registry.yaml` stays registered with its stored record after the next start, and each start logs a warning naming it until it is unregistered. A reorder is refused only for a declared layer it names, and a start writes declared orders as 10, 20, 30, the scale a reorder writes, rewriting the orders 1, 2, 3 an earlier release stored. See [Writes on declared layers](docs/deployment/operations/upgrade-notes.md#writes-on-declared-layers).
- **A full re-embed with a failure keeps the previous model's vectors for a rollback**: on pgvector and sqlite-vec, `podium admin reembed` with no flags purged the previous embedding model's vectors after every full pass, including those of the artifacts whose new embedding failed, so a rollback to the previous model found no vector for them. A full pass in which any embedding failed now purges nothing, and the next full pass that completes without a failure purges the previous model's vectors. A kept vector is not searched under the new model, so an artifact whose new embedding failed still matches no vector search until a re-embed writes it. See the vector backends page for clearing an artifact whose embedding keeps failing.
- **An ingest that an unregister overtakes no longer leaves its artifacts served**: an ingest that was running when its layer was unregistered could store or restore versions after the unregister soft-deleted the layer. Those versions stayed live, survived the purge at the end of the recovery window, and were served to anyone who later registered a layer under the same ID, and to every caller on a registry in public mode or with no identity provider. Each version an ingest stores now applies only while the ingest's claim on the layer stands, and an unregister clears it, so the ingest stops and reports `superseded: true`. The purge of a layer deletes every version stored under its ID, no read serves a version of an unregistered layer, a registration under an ID hides every version an earlier registration left served, and each start and each store retention sweep hide the versions an earlier release left behind an unregister. The dependency edges an ingest records follow their layer through unregister, restore, and purge, and the removal of their artifact from the source. `dependents_of` no longer returns the edge of a removed artifact, or one an earlier release recorded, for another layer that publishes the same ID. See [Ingests that an unregister overtakes](docs/deployment/operations/upgrade-notes.md#ingests-that-an-unregister-overtakes).
- **An update or a reorder no longer registers an unregistered layer again**: an update or a reorder that read a layer before an unregister of it landed put the layer back as registered, so the layer, and on its next ingest the artifacts the unregister removed, were served again, and an erasure that unregistered a user's layers could be undone by the user's own update. The registry now writes such a layer only while it is registered. The update is answered `404 registry.not_found`, and the reorder writes the other layers it names and is answered `404 registry.not_found` naming the unregistered one. An update or a reorder whose layer is unregistered and registered again under the same ID after it read the layer is answered `404 registry.not_found` the same way, and leaves the new registration as it is. The layer stays restorable for the recovery window, and an update read before the unregister applies after a restore. A registry start that bootstraps a `--layer-path` layer now keeps the layer's `created_at`, where it used to set it to the start time, and registers the layer again when an unregister lands while the start runs. See [Writes on an unregistered layer](docs/deployment/operations/upgrade-notes.md#writes-on-an-unregistered-layer).
- **The SDKs and the Go consumers agree on more `sync.yaml` files**: `podium-py` read some `sync.yaml` files that `podium sync` and `podium-mcp` refuse and refused some that they read, and `podium-ts` read some files that they refuse. `podium-py` now scans the file under the rules of `gopkg.in/yaml.v3` where PyYAML's differ, among them tabs as white space, a plain scalar that ends at a `:` only before white space, unknown directives, block scalar indentation, comment lines, simple keys, surrogate escapes, and a `!!binary` value read as its decoding. It still refuses a file nested deeper than 256 levels, which the Go consumers read. `podium-ts` now refuses, among others, a flow key that a line break parts from its `:`, a `#` that begins a token of a flow collection, an empty flow sequence entry, a tab after `-`, a key longer than 1024 characters, bytes that are no UTF-8, the integer forms `0X1` and `+_1`, and a nested field of the `sync.yaml` schema of another type. The Go consumers now refuse a file that begins with a second byte order mark, content after the first document with no `---`, such as `{}` followed by a `defaults:` key, and a mapping key that is an alias or tagged `!!binary`, each of which `podium sync` and `podium-mcp` read apart or dropped.
- **A Go duration whose terms sum beyond the range refuses**: `time.ParseDuration` wraps a sum of two terms of 2^63 nanoseconds to zero, so `root_max_age: 9223372036854775808ns9223372036854775808ns` read as no limit and a later term counted from zero. Every setting that takes a Go duration, such as `root_max_age`, `PODIUM_LOCK_STALE_AFTER`, `PODIUM_SIGSTORE_ROOT_MAX_AGE`, and a workflow command's `timeout`, now refuses such a value, as the SDKs refuse it.
- **A trust preset refusal prints the policy the registration requested**: when `podium layer register --trust-preset github-actions` refused a registration, as for a private repository or a failed GitHub API request, the explicit trust flags it printed always named `--trust require`, `--ref podium/signed`, and the preset's own signer, so a registration with them dropped the `--trust`, `--ref`, and `--trust-signer` the command was given and stored another policy. The printed flags now carry each of them in place of the preset's value, with every `--trust-signer` in the order given and each value shell-quoted, followed by the preset's binding flags and each `--trust-require-type`. For a `--repo` outside `github.com`, the flags name `--ref` only when one was given, and their placeholders are quoted so a paste does not read them as shell redirections. A `--trust-signer` whose issuer or identity is empty beside the preset now exits 2 before the GitHub API request, as the other usage errors do.
- **`podium layer register`, `update`, and `list` refuse a leftover argument**: an argument that was neither a flag nor a flag's value, such as the second half of an unquoted value that the shell split in two, stopped flag parsing, so the command silently dropped every flag after it and registered or updated the layer without them. The commands now exit 2 and send no request, naming the unexpected argument.
- **Successive `load_artifact` calls keep each other's shared-file contributions**: the MCP server reconciled every Podium-managed block and every Podium-owned entry in a shared file on each load, so loading a rule removed the `AGENTS.md` or `GEMINI.md` blocks of the rules loaded before it, and loading a hook removed the earlier hooks' entries from the harness settings file or, on `codex`, their blocks from `.codex/config.toml`. A load now replaces only the loaded artifact's block or entry, so loads of different artifacts accumulate, and a re-load at a new version still leaves one copy of the artifact's block or entry. A load removes no other artifact's block or entry, so one whose artifact was deleted or left the caller's view stays until `podium sync` rewrites the file or the operator deletes it. The operator's own content in those files is unchanged, and `podium sync` reconciles as before.
- **The MCP server no longer lists or loads `mcp-server` artifacts**: `search_artifacts` and the `load_domain` notable list returned `mcp-server` artifacts, and `load_artifact` materialized them, although a host that uses the MCP server fixes its MCP server list at startup. For a request whose `X-Podium-Client` name is `mcp`, the registry now leaves out each artifact whose latest version is an `mcp-server`. It does so in `search_artifacts` before it ranks and cuts the page, so `top_k`, `total_matched`, the `artifacts.searched` `context.results`, and the usage report's search hits cover only the results the MCP server receives, and in `load_domain`. It answers a `load_artifact` that resolves to an `mcp-server` version as it answers an ID that does not exist: `registry.not_found` with the same message, an `artifact.loaded` event of result size 0, and no load count in the usage report. A load pinned to a version of another type succeeds. The three endpoints send `Vary: X-Podium-Client`. The MCP server applies the same filter to workspace-overlay artifacts, to records its content cache serves, and to a registry that does not filter, and it writes nothing for a refused load. The filter is not access control: the client name is self-reported, and a caller that sends `mcp` only narrows its own results. `podium sync` and the SDKs still deliver `mcp-server` artifacts; see the [upgrade notes](docs/deployment/operations/upgrade-notes.md).
- **An `ssh` ingest closes its SSH agent connection**: each ingest of a `git` layer over an `ssh` or scp-like remote opened a connection to the SSH agent at `SSH_AUTH_SOCK` and never closed it, whether the clone succeeded, failed, or reached `PODIUM_GIT_FETCH_TIMEOUT`, so a long-running registry held one more Unix socket, or on Windows one more handle to the native OpenSSH agent pipe, and one more goroutine after every `ssh` ingest. The snapshot now closes the connection when it returns. Authentication, the login name taken from the URL, the `known_hosts` host key check, and the error reported when `SSH_AUTH_SOCK` is unset or the agent is unreachable are unchanged.
- **A `git` layer whose remote is a shallow clone no longer reports a false force push when the last ingested commit is the parent of the shallow boundary**: Podium clones the full history when a layer has a last ingested commit, so the case arises only when the remote repository is itself shallow, such as a mirror kept with `git fetch --depth N`. When the last ingested commit was the missing parent of the remote's shallow boundary commit, the ingest reported the history as rewritten, emitted `layer.history_rewritten`, and refused the ingest under `force_push_policy: strict`. The force-push check now treats a commit that names the last ingested commit as its parent as proof that the last ingested commit is in the history. A last ingested commit further beyond the shallow boundary fails the ingest with `ingest.source_unreachable`, because the remote holds no history that decides the check (the bounded Git fetch under Changed).
- **A refused sandbox profile leaves the MCP destination unchanged**: when a `load_artifact` destination's `.podium` was a symbolic link, or `.podium/seccomp-strict.json` was a directory, the MCP server wrote the artifact's files, then failed to write the baseline sandbox profile and reported an error, leaving the artifact without its profile. The server now refuses the load before it writes any file.
- **Errors about a `.podium` symbolic link state the refusal once**: materialization errors read `materialize: materialize: ...`, and the `podium sync` error for a `.podium` link named `.podium` and the refusal twice. Each message now carries one `materialize:` prefix, and the sync error names the `.podium` path once with the remedy.
- **`podium init` in a workspace whose `.podium` is a symbolic link states the remedy**: without `--force`, the command reported that `sync.yaml` already existed and suggested `--force`, which then failed because of the link. The command now fails with exit code 1 and the same error with and without `--force`, naming `.podium` and stating that it must be replaced with a directory. A `.podium/sync.yaml` that is a directory fails the same way, with an error that says to remove it.
- **Removing an inject block leaves the operator's bytes unchanged**: when a rule or another inject artifact left the sync scope, `podium sync` removed its Podium block from `AGENTS.md`, `GEMINI.md`, or `.codex/config.toml` together with every line feed before the block, so the operator's file lost its final newline, its trailing blank lines, or, in a file with CRLF line endings, the line feed of its last line. Removing the last of two blocks also dropped the final newline after the block that stayed. The removal now takes the block's lines and at most one line break Podium inserted beside the block: the blank line before it, or the line feed that ends the operator's last line when nothing follows the block. Adding a block and removing it returns the operator's file byte for byte, and operator lines directly above and below a block stay on separate lines. Appending a block to a file that does not end with a newline now inserts one line feed before the block rather than two, so the block follows the operator's last line without a blank line between them. A file whose block an earlier release appended without a final newline gains a final newline when that block is removed. A marker now counts only when it is the whole text of its line, apart from spaces or tabs around it and a UTF-8 byte order mark at the start of the file, and a begin marker pairs only with the end marker for the same key. On the next sync, a block whose marker is indented, carries trailing whitespace, or follows a byte order mark is removed and the new block is appended at the end of the file, and the byte order mark stays. Operator text that mentions a marker, and a begin marker with no matching end marker, no longer cause the removal to delete the operator's content up to a later marker. In `.codex/config.toml`, the marker for a key such as `ops/db` no longer matches the marker for a longer key such as `ops/db-admin`, which let a sync overwrite or remove the longer key's block, including a block the keep rule keeps. The keep rule also matches a block in a `.codex/config.toml` with CRLF line endings.
- **An anonymous caller sees public layers only, whatever a layer's `users` and `groups` hold**: a layer whose visibility held an empty `users` entry, or a `groups` filter the SCIM directory resolved to an empty member name, was visible to every request that carried no credential, because an anonymous caller has an empty subject. A `groups` filter the directory resolved to an empty member name was also visible to every authenticated caller whose token carried no email claim. The `groups` and `users` fields now admit authenticated callers only, as `organization` already did, and a `groups` or `users` member admits a caller only through a non-empty value equal to the caller's non-empty subject, email, or group. An empty entry a layer already stores matches no caller.
- **A `users` or `groups` entry holding a line feed no longer widens a layer**: the SQLite and Postgres stores hold a layer's `users` and `groups` entries joined on line feeds, so an entry such as `"alice@acme.com\nbob@acme.com"` read back as two entries and made the layer visible to bob. A layer registration or update that carries an empty entry, an entry containing a control character, or an `owner` containing a control character is now refused with `400 registry.invalid_argument`, and the message names the member and the entry's position. A registration whose owner or `users` entry is taken from a caller subject containing a control character is refused the same way. The web UI's Edit dialog labels a stored empty entry `(empty entry)` so it can be removed. A layer declared in `registry.yaml`, or a `.layer-config` read through `--layer-path`, that carries such an entry refuses startup with `config.invalid`; this includes an entry that an unset `${ENV_VAR}` leaves empty. White space around an entry is kept and matched as written. See the [upgrade notes](docs/deployment/operations/upgrade-notes.md#visibility-entries-that-are-empty-or-hold-a-control-character).
- **The SCIM receiver refuses an empty `userName` or `displayName` on replacement**: `PUT /scim/v2/Users/{id}` stored a user with an empty `userName`, which the group expansion then returned as an empty member name, and `PUT /scim/v2/Groups/{id}` stored a group with an empty `displayName`. Both now answer HTTP 400 with the SCIM error type `invalidValue` and change nothing, as creation already did.

- **A strict `git` layer moved to another ref ingests it**: an update that changed a `git` layer's `ref` kept the commit the layer last ingested from the earlier ref, so a layer under `force_push_policy: strict` whose new ref does not contain that commit refused every ingest with `ingest.history_rewritten`. An update that changes the `ref` now empties `last_ingested_ref` in the write that stores the new ref and keeps `last_ingested_at`, and the next ingest makes no force-push comparison and records the new ref's commit, which later ingests compare against. An ingest that is running when the update lands stops and reports `superseded: true`, so it cannot record a commit of the earlier ref, and so does an ingest running when a registration under the layer's ID lands. The `superseded:` line of `podium layer reingest` names this cause beside a later ingest cycle, an unregister, and a change of the attestation record or trust policy. The attestation mark and recorded commit stay, so a layer under `warn` or `require` whose new ref does not continue from them needs a mark reset. See [Changing the source of a `git` layer](docs/deployment/content/layers.md#changing-the-source-of-a-git-layer) and the [upgrade notes](docs/deployment/operations/upgrade-notes.md#source-changes-of-a-git-layer).
- **A registry start keeps the ingest record of a declared layer**: each start wrote a live declared layer's row as a new registration, which emptied its `last_ingested_ref` and `last_ingested_at` and set its `created_at` to the start time. The first ingest of a declared `git` layer after a restart then had no last ingested commit to compare with, so it skipped force-push detection, and `force_push_policy: strict` did not refuse a rewritten history in that ingest. A start now writes the declared fields of a live declared layer, with no owner and no webhook secret, and keeps its `created_at` and `last_ingested_at`, and its `last_ingested_ref` while the entry's `repo` and `ref` stay as stored, compared without the credential of a `repo` URL. A start that writes another `repo` or `ref` empties `last_ingested_ref`, so the next ingest makes no force-push comparison. The startup ingest of a declared `local` layer sets `last_ingested_at`, which it never set. A start that bootstraps a `--layer-path` layer, a reorder, and an update keep the stored ingest record as well, so a write that read the layer before an ingest completed no longer puts back the earlier record. See [Layers declared in `registry.yaml`](docs/deployment/content/layers.md#layers-declared-in-registryyaml).
- **A layer write no longer replaces a write that landed after its read**: a register, an update, and a reorder wrote whole layer rows built from an earlier read, so a reorder or an update that read a layer before another replica's start, update, or reorder put back the values it read, a declared layer's source and trust policy included; a register under an ID it read as unused replaced a layer another caller registered in between, without the authorization check of that layer. Each layer row now carries a revision that every register, update, reorder, and start increments, and each of these writes applies only to the revision it read. Otherwise the request reads the layer again and applies itself to the fresh values, every refusal included, so such a register is refused with `403 auth.forbidden` when the caller may not write the layer registered in between, and after five attempts in all it is answered `503 registry.unavailable` having stored nothing. A reorder writes the order alone, all its orders in one store write. A start reads the layer again on the same terms and fails with an error naming the layer after five attempts. See [Concurrent layer writes](docs/reference/http-api.md#concurrent-layer-writes).
- **A content pin in uppercase resolves**: a load at `sha256:<hash>` whose hexadecimal digits were uppercase answered `registry.not_found`, because the registry compared them with the lowercase stored hash. A `load_artifact` request, a `version_pins` entry of a bulk load, and a `podium-mcp` load now resolve the pin whatever the case of its digits, and `podium-mcp` answers both spellings of one pin from the same cached resolution. See [Versions and pinning](docs/managing/lifecycle.md#versions-and-pinning).
- **A malformed version pin gets one answer**: a `load_artifact` request whose `version` is no version form answered `400 registry.invalid_argument` only when the registry found a copy of the ID, and `404 registry.not_found` otherwise, so a layer-qualified load with a malformed pin told whether a visible layer held the ID. The registry now refuses such a pin with `400 registry.invalid_argument` before it reads any layer.
- **`podium config show --server` lists the usage settings**: the output omitted `PODIUM_USAGE_FLUSH_INTERVAL`, `PODIUM_USAGE_RETENTION_DAYS`, and `PODIUM_USAGE_MAX_CLIENT_KEYS`, so a value the registry refuses to start with went unreported. They appear as `usage.flush_interval`, `usage.retention_days`, and `usage.max_client_keys` with their sources, and an invalid value is shown marked `(invalid)` with the refusal as a warning. See [Usage report](docs/reference/configuration.md#usage-report).
- **`load_domain` lists a domain of imports alone**: a domain whose `DOMAIN.md` brings in all its artifacts through `include:`, with none under its own directory, was missing from its parent's subdomains, while the parent's subtree listing named it as the domain of the artifacts it imports. Such a domain is now listed and stops a pass-through chain, and a folder whose artifacts lie only under an unlisted folder is never listed, as `load_domain` answers `domain.not_found` for it. See [Imports](docs/authoring/domains.md#imports).
- **The catalog read names the serving layer**: `GET /v1/catalog` listed `{id, type, summary}` with no layer, so a registry artifact that a workspace overlay `DOMAIN.md` imports appeared in the `load_domain` notable list of `podium-mcp` without the `layer` every other notable entry carries. Each catalog descriptor now carries `layer`, and `podium-mcp` passes it to the notable entry. See [catalog](docs/reference/http-api.md#catalog).

### Security

- **`podium verify <artifact>` checks that the served record reproduces its delivery hash**: the command verified the delivery signature over the served `delivery_hash` without serializing and hashing the record it decoded, so a record whose manifest body, content hash, or `delivery_record` member a party on the network path altered verified as ok. It now refuses such a record with `materialize.content_hash_mismatch`, and a delivery signature that does not verify with `materialize.signature_invalid`, before it reports the request binding, as `podium-mcp`, `podium sync`, and the SDKs refuse them. The `--signature` form, which verified only the explicit envelope over the content hash and approved a record relabelled to another layer, now also verifies the delivery signature, and with no delivery signature it runs no binding and exits 1. Standard error reads `verify ok` only when the command exits 0. See [`podium verify`](docs/reference/cli.md#podium-verify).
- **Each tenant has its own SCIM directory, and each SCIM token acts on one tenant**: on a multi-tenant registry the SCIM directory belonged to the whole registry, any token in `PODIUM_SCIM_TOKENS` read and changed every tenant's users and groups, and a group that one tenant's identity provider pushed decided another tenant's `groups:` filters. The registry now keeps one directory per tenant, a layer's `groups:` filter expands against the directory of the tenant the request is routed to, and on a multi-tenant registry each `PODIUM_SCIM_TOKENS` entry takes the form `<org>=<token>`; an entry that binds no tenant fails startup with the new code `config.invalid_scim_tokens`. A single-tenant registry keeps its configuration. The directory now lives in the metadata store, so every replica of a registry serves the same directory, and `PODIUM_SCIM_STORE_PATH` names only a directory file of an earlier release to import: a single-tenant start imports it, in one transaction, only into an empty directory and folds users differing only in letter case, naming every merge; a start that finds the directory populated sets the file aside with a warning. `podium admin scim import --org <org> [--merge] <file>` imports a file into a tenant, refuses a file that conflicts with the directory unless `--merge` is given, and on a multi-tenant registry needs `--all-records-into-this-tenant`, because the file holds every tenant's records; `--merge` only adds records and memberships. A set-aside file is renamed with the start time, so no start replaces an earlier one. A start recomputes the case-folded `userName` keys when the Unicode version of the release changes; when two users of one tenant would then share a key, the start holds that tenant, logs the new code `config.scim_name_fold_collision` naming the users, and answers the tenant's SCIM user creations and `userName` changes with HTTP 503 until `podium admin scim users --org <org> --delete <id>` resolves it, while deactivations, deletions, and membership removals still apply. The receiver refuses a new or changed `userName` holding a code point the release's Unicode version does not assign. Concurrent SCIM writes to one user or group wait for each other rather than fail. `podium admin migrate-to-standard` copies the directory exactly and fails when the target already holds a conflicting record. The [upgrade notes](docs/deployment/operations/upgrade-notes.md#scim-directories-per-tenant) describe the steps.
- **A deactivated SCIM user loses its group grants, and the SCIM receiver applies PATCH**: the group expansion granted a user every group it belonged to whatever its `active` attribute, and the receiver answered `PATCH` with HTTP 405, so the membership removals and deactivations that Okta and Entra ID send as `PATCH` never reached the directory and the removed or deactivated user kept the group's layers. The expansion now skips a user whose `active` is `false`, a `POST` that omits `active` stores it as `true` and a `PUT` that omits it keeps the stored value, and `PATCH /scim/v2/Users/{id}` and `PATCH /scim/v2/Groups/{id}` apply member, name, and `active` changes, including the `members[value eq "<id>"]` path, and ignore paths for attributes the directory does not hold, such as Entra ID's `phoneNumbers[type eq "work"].value`. A SCIM body over `PODIUM_SCIM_MAX_BODY_BYTES` (1 MiB by default) returns 413, and a write that the metadata store does not commit changes nothing and returns 500. [Groups and SCIM](docs/deployment/identity/groups.md#patch-requests) lists the operations, and the [upgrade notes](docs/deployment/operations/upgrade-notes.md#scim-deactivation-and-patch) describe resynchronizing the directory.
- **SCIM ids are random, and a SCIM push cannot take over another user's group membership**: the SCIM receiver derived each user and group id from the clock and stored an id that a `POST` body carried, so a second user created within one clock tick, or created with the first user's id, replaced the first user, and a group that listed the first user granted its layers to the second. Ids are now random UUIDs, an id in a `POST` body is ignored, and a creation whose id is already taken is refused. A `PUT` that gives a user another user's `userName`, or a group another group's `displayName`, now returns HTTP 409 `uniqueness`, and `userName` uniqueness and the `userName` list filter ignore letter case. The [upgrade notes](docs/deployment/operations/upgrade-notes.md#scim-resource-ids-and-name-uniqueness) describe checking an existing directory for duplicates.
- **A single-tenant registry can admit one organization only**: a single-tenant registry admits through `organization: true` every caller its identity provider authenticates, whatever organization the caller's token or gateway header names. `PODIUM_EXPECTED_ORGANIZATION` (`identity_provider.expected_organization`, unset by default) names the organization a single-tenant registry admits, and a caller whose `org_id` claim or `X-Podium-User-Org` header is absent or differs is anonymous and sees public layers only. A multi-tenant registry with the setting refuses to start with `config.invalid`. [Organization visibility](docs/deployment/content/access-control.md#organization-visibility) describes it.
- **A cached JWKS stops verifying tokens after a bounded grace**: under `oidc-jwt`, a failed JWKS refresh left the cached key set in force for as long as the issuer stayed unreachable, so a token signed by a key the IdP had withdrawn kept verifying. The registry now keeps the cached set only while its age is below `jwks_cache_ttl_seconds` plus the new `jwks_stale_grace_seconds` (`PODIUM_OAUTH_JWKS_STALE_GRACE_SECONDS`, default 300), and after that a request that carries a token is anonymous until a refresh succeeds. The setting takes an integer from 0 to 86400, and any other value refuses startup with `config.invalid`. The registry now refreshes the key set in the background, one fetch at a time and with a 2 to 4 second backoff after a failed fetch, so a request does not wait for the IdP during an outage: inside the grace it verifies against the cached keys at once, and past the grace it is anonymous at once. A request waits for a fetch, for at most the 10-second fetch timeout, only before the first key set is fetched or when its token presents a key ID the cached set lacks. [Issuer outages](docs/deployment/identity/oidc/index.md#issuer-outages) and the [upgrade notes](docs/deployment/operations/upgrade-notes.md#cached-jwks-during-an-issuer-outage) describe the behavior.
- **An ingest answer reveals nothing about another layer**: an ingest of a version that another layer had removed or retired was answered as an `ingest.immutable_violation` conflict carrying that row's content hash and its removal state, so the owner of a personal layer could read the content hash of a version a layer they cannot see had removed, and an unversioned skill whose bytes another layer stored was rejected with `auto_version_duplicate_content`, which confirmed another layer's bytes. An ingest cycle now reads the rows of its own layer alone and stores an artifact whose ID or version another layer holds as its layer's own copy, so no ingest answer depends on another layer's rows. `ingest.immutable_violation` describes a row of the ingesting layer and keeps `old_hash` and `removed`. See the [upgrade notes](docs/deployment/operations/upgrade-notes.md#copies-of-one-id-at-ingest).
- **A user-defined layer no longer keeps an artifact ID from the tenant's layers**: any authenticated user can register a user-defined layer, and a user-defined layer that ingested an ID first made the ingest of every admin-defined layer reject that ID with `ingest.collision`, so one user could keep an artifact the tenant publishes from every caller. Each layer now stores its own copy of the ID, and a personal copy overrides an admin copy for its owner alone, so every other caller who sees an admin-defined layer that holds the ID is served its copy. See [Copies of one ID in several layers](docs/deployment/content/layers.md#copies-of-one-id-in-several-layers).
- **Layer write and webhook refusals disclose no hidden layer**: `DELETE /v1/layers`, `/v1/layers/update`, `/v1/layers/restore`, `/v1/layers/reorder`, and `/v1/layers/reingest` answered a layer the caller cannot list with `403 auth.forbidden` and a missing ID with `404`, and the inbound webhook route answered a missing layer `404`, a non-`git` layer `400` naming its source type, and a bad signature `401`, so any caller could enumerate layer IDs that the layer list withholds. A layer the caller cannot see now reads as a missing ID (`404 registry.not_found`), `403` remains for a layer the caller can list, and every refused webhook delivery gets `401 ingest.webhook_invalid` with one message after a signature check. The admin refusal no longer names the tenant identifier, both registry identity providers drop group values that hold a control character, and a `github` layer accepts only the `X-Hub-Signature-256` (`sha256=`) signature, so a sha1-only sender is refused. A layer of a custom Git provider plugin also reads its signature from `X-Hub-Signature-256` alone, and a plugin that declares `webhook.ConstantWork` must compute exactly one HMAC-SHA256 over the body. See [Layer write authorization](docs/reference/http-api.md#layer-write-authorization) and the [upgrade notes](docs/deployment/operations/upgrade-notes.md#layer-write-and-webhook-refusals).
- **The metrics endpoint is protected and carries no sign of hidden content**: the registry served `/metrics` to every caller, and `podium_visibility_denied_total` moved only for a load of an ID that exists in a layer hidden from the caller, so any caller could test whether a hidden ID exists. The counter now counts every `load_artifact` request and bulk-load item answered as not found. The new `PODIUM_METRICS_TOKEN` requires a bearer token on `/metrics`, and the new `PODIUM_METRICS_ADDR` serves it on a separate listener; with neither set, the main listener serves `/metrics` only on a loopback bind and logs at startup that it withholds the endpoint on any other bind. A loopback bind behind a declared proxy (`trusted-headers`, `external`, or `PODIUM_TRUSTED_PROXY_SECRET`) also withholds it without a token. An invalid token or address, and a non-loopback `PODIUM_METRICS_ADDR` without a token, refuse the start with `config.invalid`. The `visibility.denied` audit event is now recorded for every not-found load, a missing ID included, so the audit delivery metrics move alike for hidden and missing IDs. See [Protect the metrics endpoint](docs/deployment/operations/observability.md#protect-the-metrics-endpoint) and the [upgrade notes](docs/deployment/operations/upgrade-notes.md#protected-metrics-endpoint).
- **The quota read reports tenant-wide storage to admins only**: `GET /v1/quota` reported the tenant's storage usage to every caller, so a caller saw the figure grow by the size of content stored in a layer it cannot read, at the time it was stored. A tenant admin whose token carries no read scope still reads the tenant's usage; every other caller, anonymous and read-scoped tokens included, reads the bytes of the artifacts it can see, and the new `usage.scope` member reads `tenant` or `visible`. A failed usage read now answers `503 registry.unavailable` without the store's error text, where it answered `404 registry.not_found` with it. See [Quota](docs/reference/http-api.md#quota) and the [upgrade notes](docs/deployment/operations/upgrade-notes.md#storage-usage-in-the-quota-read).
- **Registry responses are private to the caller's cache**: the filesystem backend's `/objects/{key}` route checks the caller's visibility on every fetch but answered with `Cache-Control: public, max-age=31536000, immutable`, so a CDN or a caching proxy in front of the registry could serve resource bytes to a caller the registry refuses, and the visibility-filtered JSON responses carried no `Cache-Control` header. Every response under `/v1/`, under `/scim/v2/`, and on `/objects/` now carries `private, no-cache`, an error response included. `/objects/` and the attestation bundle read add an `ETag` and answer a matching `If-None-Match` with `304` only after the visibility check, so a browser does not keep serving the bytes after sign-out or after access ends, and web UI sign-out sends `Clear-Site-Data: "cache"`. Presigned S3 objects keep the public header. See [Response caching](docs/reference/http-api.md#response-caching) and the [upgrade notes](docs/deployment/operations/upgrade-notes.md#private-cache-headers-on-registry-responses).
- **An email matches `users:` entries and SCIM members only when the identity provider verified it**: under `oidc-jwt` and `injected-session-token`, the registry recorded a token's `email` claim whatever its `email_verified` claim held, and matched it against `users:` layer visibility and SCIM `userName` values, so a caller whose identity provider let them set an unverified address could claim another user's layer. The registry now records the `email` claim only when `email_verified` is `true`. `PODIUM_ACCEPT_UNVERIFIED_EMAIL` (`identity_provider.accept_unverified_email`, default `false`) restores the earlier matching for an identity provider that issues no unverified address. Microsoft Entra ID access tokens carry no `email_verified` claim, so email-address entries match no Entra caller unless the registry sets `PODIUM_ACCEPT_UNVERIFIED_EMAIL`; the Entra ID cookbook now sets `subject_claim: oid` and lists callers by object ID. `podium login` prints an email the ID token does not mark verified with `(unverified)`. [Verified email](docs/deployment/content/access-control.md#verified-email) and the [upgrade notes](docs/deployment/operations/upgrade-notes.md#email-matching-requires-email_verified) describe the change.
- **An attestation bundle no longer reaches readers of another layer**: an ingest cycle that found the same bytes at the same `(id, version)` stored by another layer counted that row as its own and linked its bundle to it, so a hidden layer's bundle, whose statement names that layer's artifacts, was served to every reader of the visible layer. Each layer now stores and links its own copy, the store's link write skips a version whose row another layer contributes, a load lists the links of the served copy's own layer, and `GET /v1/attestations/{digest}` withholds a bundle whose statement names a served version, by ID and package digest, in a layer the caller cannot see. See the [upgrade notes](docs/deployment/operations/upgrade-notes.md#attestation-bundles-that-name-another-layers-versions).
- **`podium-mcp` keeps resolutions per registry and identity**: the resolution cache keyed `(id, version)` alone, so a `podium-mcp` running as another identity, or against another registry, over the same cache directory served an artifact through the first identity's resolution, in `offline-first` and `offline-only` without asking the registry and in the unreachable-registry fallback, including an artifact the registry withholds from it. Each resolution is now recorded under the registry URL, the `PODIUM_TENANT_ID` value, and the identity of the credential the registry call sent, a digest of all JWT claims except those that change on refresh, so read scopes, email, and groups separate identities; a credential that cannot be read makes every lookup miss. Resolutions recorded by 0.7.0 are cache misses after the upgrade. See the [upgrade notes](docs/deployment/operations/upgrade-notes.md#resolution-cache-of-podium-mcp-per-identity).
- **A `DOMAIN.md` that does not parse hides its folder**: the registry ignored a `DOMAIN.md` whose frontmatter did not parse, so a folder meant to be hidden with `unlisted: "true"` in quotes, or with a YAML error in another field of its `DOMAIN.md`, was listed in `load_domain` and `search_domains` with no warning. The registry now reads such a file as one that sets `unlisted: true` and nothing else, `unlisted` parses only as `true` or `false`, and each reingest and `podium lint` report the file with the new warning `lint.domain_unparseable`. `podium-mcp` reads a workspace overlay `DOMAIN.md` that does not parse the same way and logs a warning. Ingest and `podium lint` also warn with `lint.domain_unknown_field` on a key `DOMAIN.md` does not define, such as a misspelled `Unlisted`, which sets nothing. See [A DOMAIN.md that does not parse](docs/authoring/domains.md#a-domainmd-that-does-not-parse) and the [upgrade notes](docs/deployment/operations/upgrade-notes.md#domainmd-files-that-do-not-parse).
- **A malformed `podium:` scope narrows instead of being ignored**: the registry dropped a token scope in the `podium:` namespace that did not parse, such as `podium:Load:finance/*` or `podium:read`, and a token whose only `podium:` scopes were dropped kept its caller's whole visible surface. Any scope that begins with `podium:`, in any letter case, now turns narrowing on, and a malformed one grants nothing. A grant's resource must be non-empty, so `podium:read:/*` and an empty version pin such as `podium:load:finance/*@` are malformed instead of granting the whole catalog or every version, and each element of an array `scope` or `scp` claim is split on white space as a string claim is.
- **A `podium:` scope with a layer qualifier grants nothing**: the registry read the text after a scope's first `@` as a version pin that discovery ignored, so a token scoped `podium:read:finance/*@layer:team-finance` looked limited to one layer but listed `finance/*` in every layer its caller could see. A version part that begins with `layer:`, in any letter case, or that contains a second `@` now makes the scope malformed: it grants nothing and still narrows. Scopes have no layer qualifier, and every other version pin, `@1` and `@*` included, keeps its meaning. See [access control](docs/deployment/content/access-control.md#oauth-scope-narrowing).
- **Strict group mapping**: a group claim value with no `PODIUM_IDP_GROUP_MAPPING` entry passes through unchanged and is matched against layer `groups:` filters as written, so on an IdP where a user or an application can set a value the group claim carries, a value equal to a mapped group name admitted the caller to that group's layers. The new `PODIUM_IDP_GROUP_MAPPING_STRICT=true` drops every value the table does not map. It defaults to `false`, and a value that is not a boolean, or a true value without a mapping table, refuses startup with `config.invalid_idp_group_mapping`. Strict mode protects a group name only through entries from identifiers a user cannot set, such as group object IDs; a self-mapping such as `engineering=engineering` admits that name as before.
- **A user-defined layer is visible to its registrant's subject only**: the registry matched the implicit `users` entry of a user-defined layer, which holds the registrant's verified subject, against a caller's email as well as the subject, so a caller whose email claim equaled another user's subject read that user's personal layer. The entry now matches the subject alone. A `users` entry of an admin-defined layer still matches the subject or the email; see the upgrade notes for the identity-provider condition that keeps those entries unambiguous, and for personal layers registered on a registry without an identity provider, whose stored owner admits the user only when it equals the subject a later provider issues. `PODIUM_DEFAULT_LAYER_VISIBILITY=users`, which stamped the registering admin's subject on an admin-defined layer, now refuses startup with `config.invalid`, as does any value other than `public`, `organization`, or `private`.
- **`sync.yaml` and `sync.lock` refuse YAML anchors and aliases**: Podium expanded the aliases of a `sync.yaml` when it read the file, and the YAML decoder's alias limit counts nodes rather than bytes, so a committed `.podium/sync.yaml` of a few kilobytes made `podium status`, `podium login`, `podium layer register`, and every other command that reads the configuration run for minutes, and made `podium sync save-as` write a `sync.yaml` and `podium sync` write a `sync.lock` of hundreds of megabytes. Every reader of a `sync.yaml` now refuses a file that holds an anchor (`&name`) or an alias (`*name`) anywhere, a merge key whose value is an alias (`<<: *name`) included, before it decodes a value, and the error names the file and the line of the first one. The rule covers `~/.podium/sync.yaml`, the workspace `sync.yaml` and `sync.local.yaml`, the machine file, and a file that `podium sync --config` names, and every block of the file. A refused file does not load: `podium sync save-as`, `podium profile edit`, and `podium config show` exit 1 and write nothing, `podium sync`, `podium verify`, and a `podium sync override` that re-materializes exit 2 with `config.attestation_policy_unavailable`, `podium-mcp` refuses to start, and `podium-py` refuses construction as `podium-ts` already did. A `sync.lock` that holds an anchor or an alias cannot be read, and `podium sync` names it and runs as if no prior lock existed. An anchor in a later document of the file refuses it too. A `&` or `*` inside a comment or a quoted string is text. The `defaults.registry` and `defaults.verify_signatures` lookups of `podium-py` skip a file that the Go readers do not load, and those of `podium-ts` skip a file that holds an anchor or an alias, as the Go readers of those keys skip it. A 0.7.0 `sync.yaml` that uses anchors stops loading; see the [upgrade notes](docs/deployment/operations/upgrade-notes.md#yaml-anchors-and-aliases-in-syncyaml).
- **A `MaterializationHook` always receives the artifact's manifest**: the MCP server decodes the `ARTIFACT.md` frontmatter as YAML data for the hooks, and when that decode failed it ran the hooks with no manifest, so a hook that decides policy from the frontmatter could not see it. Ingest decodes only the fields it defines, so it accepted frontmatter that fails the whole decode under another key, such as a mapping whose key is a sequence, a null key that the decode drops, a key given twice, two keys that decode to one key, a top-level key such as `1` or `true` that a merge source also gives, a tag the decoder cannot apply, or a merge of a value that is not a mapping. Ingest, `podium lint`, and a filesystem-source `podium sync` now refuse such an artifact on its own with `ingest.invalid_artifact` and the `manifest_unparseable` constraint, and its package digest is unchanged. With hooks configured, the MCP server fails a load whose manifest does not decode with `materialize.hook_failed` before any hook runs and writes nothing, which covers a workspace overlay artifact and a version stored before the upgrade. For a skill, the manifest now carries the resolved values of the fields `SKILL.md` metadata can set, such as `sensitivity` and `tags`, so a merge key in `ARTIFACT.md` or a plain skill no longer hands a hook a sensitivity the output does not carry. Run `podium lint` before the upgrade; see the upgrade notes.
- **A `SKILL.md` whose `metadata` keys alias one large value parses in linear time**: each `metadata` key whose value is a sequence or a mapping is named in a diagnostic by a flow rendering of the value, capped at 120 characters. The rendering copied and encoded the whole value before applying the cap, once for every key, so a 119 KB `SKILL.md` whose 8,000 `metadata` keys alias one 8,000-item sequence took about 40 seconds to parse. A layer author could make the registry spend that time on every ingest of the layer and on every load of the stored skill. A value that several keys share is now rendered once, and the rendering stops copying once it passes the cap, so the same document parses in about 0.1 seconds and the diagnostics are unchanged.
- **A YAML document that makes the decoder panic is refused instead of ending the process**: some valid YAML, such as a mapping used as a key beside a merge key (`<<`), made the `gopkg.in/yaml.v3` decoder panic with a runtime error that it does not recover. A layer author could stop a registry whose startup ingest read the artifact, and end `podium lint` and a filesystem-source `podium sync`, through the frontmatter of an `ARTIFACT.md`, `SKILL.md`, or `DOMAIN.md`, or through a `.layer-config` or `.registry-config`. A cloned repository could end `podium sync`, `podium verify`, and `podium-mcp` through its `.podium/sync.yaml`, `.podium/sync.local.yaml`, or `.podium/sync.lock`. Every YAML decode now returns an error for such a document, and each reader treats it as a document that does not parse: ingest refuses an `ARTIFACT.md` or `SKILL.md` alone with `ingest.invalid_artifact` and the `manifest_unparseable` constraint, a `sync.yaml` fails `podium sync` with an error that names the file and refuses the start of `podium-mcp` with `config.attestation_policy_unavailable`, a `.layer-config` refuses a start with `config.invalid` and reads in an ingest cycle as a visibility that admits no caller, and a `.registry-config` fails with `config.invalid`.
- **Names that a filesystem resolves to `.git` or `.podium` are refused at ingest and in the SDKs**: a filesystem resolves some names whose bytes differ from `.git` to the `.git` directory, such as `.git` preceded by U+200C ZERO WIDTH NON-JOINER on HFS+, and `GIT~1`, `.git.`, or `.git::$INDEX_ALLOCATION` on NTFS. 0.7.0 refused none of these names, and a package with one could write a `.git/config` whose `core.fsmonitor` command Git then runs. Podium applies Git's `core.protectHFS` and `core.protectNTFS` checks on every platform. A canonical ID with a segment that names `.git` or `.podium` fails the walk of its layer at ingest and in a filesystem-source `podium sync`, and `podium import` refuses such a source directory. A directory or file named exactly `.git` inside a package, such as the repository of a skill directory that is a Git clone, is version-control data: discovery, the SDK overlays, and `podium import` leave it out of the bundled set, and it enters no content hash. A bundled resource under another name that resolves to `.git` fails ingest with `lint.resource_path_reserved`, one error per artifact, and `podium import` refuses it. A workspace overlay that holds such a package fails `podium sync`, and the MCP server and the Python and TypeScript SDKs skip it with a warning. The SDK `materialize()` refuses a canonical ID or a resource path with a segment that names `.git`, before it writes anything. See [the upgrade notes](docs/deployment/operations/upgrade-notes.md).
- **The `podium sync` stale-file cleanup deletes only files that still hold the bytes sync wrote**: each `.podium/sync.lock` entry for a file sync writes whole now records `file_hash`, the `sha256:<hex>` digest of the file's bytes, and the cleanup deletes an out-of-scope file only when its current bytes match it. A forged entry in a committed lock could previously delete any regular file inside the target, such as `src/main.go`, and a materialized file the user had edited lost the edits when its artifact left the scope. An entry with no `file_hash`, a file whose bytes differ, and a file that cannot be read are left in place, named on standard error, and left out of the next lock. The same check applies to `podium sync --watch` and `podium sync override --remove`. A `kind: marketplace` render that would keep such a file fails the target before it writes or removes anything, names each file with its reason, and pushes nothing. Remove or restore each file in the repository by hand, or remove its entry from `.podium/sync.lock` when the render did not write it, as for a forged entry. A stale-file removal that fails during a render, such as in a read-only directory, also fails the target. Shared config files that sync merges entries into record no `file_hash` and are rewritten in place as before. A lock written by 0.7.0 records no `file_hash`, so the first sync after the upgrade leaves the out-of-scope files that lock records in place and names them, and the first marketplace render that would remove one fails; see the [upgrade notes](docs/deployment/operations/upgrade-notes.md).
- **The `podium sync` stale-file cleanup stays inside the target**: the cleanup removed and rewrote the paths the prior `.podium/sync.lock` recorded without checking them, so a lock committed to a marketplace repository or a shared workspace repository could delete or rewrite files outside the target, including through a committed symbolic link. A recorded path is now used only when it is a relative `/`-separated path with no empty, `.`, or `..` segment, no segment that names `.git`, no backslash, control character, or volume name, and no sync state under `.podium/`. A segment names `.git` when a filesystem resolves it there, following Git's `core.protectHFS` and `core.protectNTFS` checks on every platform: `.GIT`, `.git` preceded by U+200C ZERO WIDTH NON-JOINER, `.git.`, `.git::$INDEX_ALLOCATION`, and `GIT~1` all name `.git`, and a first segment that names `.podium` in the same way counts as `.podium`. Sync names each entry that fails the rule on standard error, leaves it out of the lock it writes, and continues. The same rule applies to what sync writes: an output path that fails it, such as a bundled resource whose name holds a backslash, is neither written nor recorded. The cleanup follows a directory symbolic link only when it resolves inside the target, as the writer does, removes or rewrites only a regular file, never removes a directory recursively, and prunes only empty parent directories below the last link. It no longer deletes a directory link the operator set up when the directory behind it empties. A marketplace render no longer fails when a compared path is unreadable; the path counts as changed.
- **Committed symbolic links cannot redirect writes or leak files**: a symbolic link committed to a marketplace repository at `.podium/sync.lock.tmp`, at a staging temporary such as `.claude-plugin/marketplace.json.tmp`, or at the change summary made the render overwrite a file outside the checkout, and a link at a merged file such as `.claude-plugin/marketplace.json` made the render fold an outside file into the tree the publish step committed. The writer and the sync state writes now create every temporary exclusively and refuse a temporary name that exists as anything but a regular file. A directory link that carries a written path into `.git` or into the sync state, such as a committed `skills` link to `.git/hooks`, fails the write before anything is written; earlier releases wrote the files into `.git`. A config-merge or inject target that is a link resolving outside the target, into `.git`, or into the sync state under `.podium/`, and a `.podium` directory that is a link, fail the write, and a lock link that resolves outside the target is not read; sync names a lock it cannot read on standard error and proceeds without it. When a write fails, the render fails and the target's publish phase does not run. A merge or inject target linked to a file inside the target, such as `GEMINI.md` linked to `AGENTS.md`, is now updated through the link, and the link stays; earlier releases replaced the link with a regular file. When the linked file does not exist yet, the write creates it. `podium sync save-as`, `podium profile edit`, and `podium init` write `sync.yaml` and `.gitignore` under the same rules, and the MCP server writes the baseline sandbox profile under `.podium/` under them as well; before, a committed `.podium/sync.yaml.tmp` link or a `.podium` link let these writes land outside the workspace. The materialization writer also refuses every path under `.git` or in the sync state under `.podium/`, with or without a link and under any name that a filesystem resolves to either, so a `MaterializationHook` cannot redirect an MCP server write there.
- **Harness configuration files encode the strings that manifests supply**: the adapters wrote manifest strings into harness files by concatenation. The Codex adapter wrote an `mcp-server` `name` into the `[mcp_servers.<name>]` header of `.codex/config.toml` unescaped, so a name holding line breaks could add a table such as `[mcp_servers.db.env]` with `NODE_OPTIONS` to another server's entry, and a quote or a dot addressed another table. The `claude-code` adapter wrote rule globs into the `paths:` frontmatter unquoted, and a marketplace emitter wrote a rule's description into the frontmatter of the `SKILL.md` it synthesizes unquoted, so a line break added keys such as `allowed-tools`. A TOML key that is not a bare key is now quoted, TOML and YAML strings escape every control character, and those globs, that description, and the skill name are double-quoted scalars. A declared `mcp-server` `name` is now 1 to 64 ASCII letters, digits, `_`, or `-`: ingest refuses another with `ingest.invalid_artifact` and `details.constraint: "mcp_server_name"`, a filesystem-source `podium sync` and `podium lint` drop it, and `podium sync`, `load_artifact`, and a marketplace render refuse a stored or workspace-overlay one with `materialize.untranslatable`. See the [upgrade notes](docs/deployment/operations/upgrade-notes.md#mcp-server-names-and-encoded-harness-configuration).
- **A canonical ID holding a control character is refused**: a directory name with a line feed was written into the inject marker comment as it was, so the rest of the name stood in `.codex/config.toml` as content and could add a key such as `NODE_OPTIONS` to the operator's table. Ingest refuses an ID that holds a C0 or C1 control, DEL, U+2028, or U+2029 with `ingest.invalid_artifact` and `details.constraint: "id_control_character"`, a filesystem-source `podium sync` and `podium lint` drop it, and `podium sync`, `load_artifact`, and a marketplace render refuse a stored or workspace-overlay one with `materialize.untranslatable`. The first sync of a workspace removes the split block that its lock records for such an ID, and the upgrade notes list what it does not remove.
- **An mcp-server no longer merges into the operator's own server entry**: an mcp-server whose `name` equaled a server the operator configured, such as `github`, was merged into that entry, so Podium's command ran with the operator's `env`, and removing the artifact removed the operator's entry; on Codex the duplicate `[mcp_servers.<name>]` table made `.codex/config.toml` unreadable. The write now refuses such an artifact with `materialize.untranslatable` and `details.constraint: "operator_entry"` and leaves the operator's entry unchanged.
- **A rule body cannot end its inject block early**: a body line reading as `<!-- podium:end:<id> -->` ended the block, and the rest of the body stayed in `AGENTS.md`, `GEMINI.md`, `CLAUDE.md`, or `.codex/config.toml` as operator content after the artifact's removal. Such a line is now written with a backslash before the colon that follows `podium`.
- **Trust regions cannot be closed from inside**: the `claude-code` adapter wrote the `source` attribute of an `<untrusted-data>` region unescaped and kept a `</untrusted-data>` that imported text held, which ended the region early. The attribute is escaped, and a closing tag inside the prose is written as `&lt;/untrusted-data`.
- **A hidden layer's `DOMAIN.md` no longer ranks domains in `search_domains`**: the vector index held one `DOMAIN.md` embedding per path, written by the layer that ingested last, so a `DOMAIN.md` in a layer the caller could not see replaced the embedding of a visible layer's `DOMAIN.md` at the same path and ranked that domain by the hidden text. The index now holds one embedding per layer and path, and `search_domains` ranks a domain only by the embeddings of the layers the caller can see. A layer whose `DOMAIN.md` loses its embeddable text, or whose embedding fails, has its embedding for that domain deleted. Run `podium admin reembed` after the upgrade to rebuild the domain embeddings; see the upgrade notes.
- **Vectors of hidden layers no longer push visible matches out of search results**: `search_artifacts` and `search_domains` fetched the nearest vectors of the whole tenant and removed the caller's hidden ones afterwards, so a layer the caller could not see changed which results that caller received. Every vector now records its layer, and pgvector, sqlite-vec, Pinecone, Weaviate Cloud, and Qdrant Cloud restrict each search to the caller's visible layers before they select the nearest vectors. The key migration `vector-keys-1` moves the vectors an earlier release wrote to their layers, and `podium admin reembed --only-missing` treats a vector without a layer, or under another layer, as missing and writes it again. A search reads at most `PODIUM_VECTOR_SEARCH_MAX_ROWS` vectors (default 1000). The registry creates the Weaviate Cloud `tenantId` and `layer` properties with `field` tokenization; an existing collection whose properties use another tokenization must be re-created. See the upgrade notes.
- **Purging an unregistered layer deletes its search vectors**: the purge at the end of the recovery window removed the layer's records and left the vectors of its artifacts and `DOMAIN.md` files in the vector backend. The sweep now deletes them, and the layer's outbox rows, before it purges each layer, and defers only a layer whose deletion fails, counting it in `podium_layer_purge_deferred_total` and recording `layer.purge_deferred`. A configured vector backend that did not open defers the purge. Restore stops at the recovery window. Pinecone vector IDs carry the tenant and the layer, so a serverless index can be purged by layer, and Weaviate Cloud refuses a delete by layer on a collection whose `layer` property is not `field` tokenized. On Pinecone, Weaviate Cloud, and Qdrant Cloud the purges also delete the earlier vectors of the re-key entries of the rows they remove, and no purge deletes a vector by tenant, artifact ID, and version alone. The purge of removed versions and `DOMAIN.md` records, and of those a registration over a layer's ID soft-deleted, deletes their vectors and domain embeddings first, and writes again the vector of a version or `DOMAIN.md` record that an ingest stored again while it ran, whatever the outcome of the tenant's purge. A registration over an unregistered layer ID deletes the ID's vectors first, and on the managed backends an ingest deletes the stale embedding of a `DOMAIN.md` it stores new, changed, or revived, retrying a failed deletion at later ingests and retention sweeps while `search_domains` ignores the stale embedding. An outbox row of an unregistered layer waits for a restore or the purge rather than being dropped, and it is left out of the outbox depth and age, so it does not raise `vector.outbox_lagging`. `layer.purge_deferred` belongs to the tenant's audit stream and its reason has credentials removed. See the upgrade notes.

### Documentation

- **Signing and attestation has its own documentation section**: `docs/signing-and-attestation/` covers both the registry's delivery signatures and author attestation. It opens with what each signature protects, a page of basic concepts, a page on how Podium uses them, and a tutorial from `podium attest init` to a consumer policy that `podium verify` applies, followed by pages for layer authors, registry operators, and consumers and a troubleshooting page indexed by where each code appears. The pages on signing with GitHub Actions, the consumer attestation policy, verifying deliveries, and signing keys, the trust policy sections of the layered composition page, and the verification sections of the SDK page moved into it, and the attestation subjects predicate keeps its address. The opening note of the GitHub Actions signing page, which said that no ingest step verifies attestations, is removed, because every ingest of a layer under `warn` or `require` now verifies its attestations.
- **Which proxies reach a loopback `/metrics`**: the specification described an undeclared reverse proxy "on the registry's host" as one that forwards a loopback `/metrics`, and the documentation named "the same host" without qualification. The processes that reach a loopback bind are those in the registry's network namespace: the host's processes for a registry that runs directly on the host, and the containers of its pod, such as a sidecar, for a registry in a pod with its own network namespace. A registry in a `hostNetwork: true` pod or a host-network container shares the host's network namespace, so every process in it reaches the bind. A process on the same host in another network namespace does not reach it. [Audit and observability](docs/deployment/operations/observability.md#protect-the-metrics-endpoint) and the 0.8.0 upgrade notes now say so.

## [0.7.0] - 2026-11-19

### Added

- **Built-in usage report**: the registry counts loads, syncs (loads whose request carries `purpose=sync`, which `podium sync` sends), and search hits (appearances in the first 10 results of a search with a query) per UTC day, layer, artifact, client, and harness, in a `usage_daily` table that SQL can query directly. `GET /v1/usage`, `POST /v1/usage`, and `podium usage` report totals for the catalog, each layer, and each artifact over the caller's effective view, with `by_client` and `by_harness` breakdowns, layer, artifact, type, and ID filters, a sort, an optional day, week, or month series, and a paged artifact list. A hidden layer or artifact reads as one that does not exist. A client or harness the request does not provide counts under `unknown`. Each replica adds its buffered counts every `PODIUM_USAGE_FLUSH_INTERVAL` (`1m`) and at a graceful shutdown, a daily pass drops days older than `PODIUM_USAGE_RETENTION_DAYS` (`365`), and a tenant records at most `PODIUM_USAGE_MAX_CLIENT_KEYS` (`32`) distinct clients and as many harnesses per day, counting further values under `other`. `artifacts.searched` audit records carry `context.results`. `docs/managing/usage.md` describes the report.
- **The web UI shows usage and overlap**: a Usage page states each window's on-demand loads and preloads (the report's syncs) with daily series, the split by client and by harness, each layer's share, and an artifact table that filters, sorts, and scrolls. The By layer list and the artifact table also state search hits. Search results, the domain browser, and the artifact viewer's rail show each artifact's last 30 days, and a failed usage read leaves those figures out without an error. A Similarity page, a Similarity tab in the artifact viewer, and a rail section show the catalog overlap report, with a threshold control when the semantic check is on.
- **Audit records name the client**: the MCP server, `podium sync`, the `podium` CLI, and the SDKs send an `X-Podium-Client` header naming themselves `mcp`, `cli`, and `sdk`, and `podium sync` adds `purpose=sync`. The web UI names itself `web`. An SDK program can report its own name and harness with the `client_name` (`clientName`) and `harness` options, and any other caller may send its own name. Every audit destination records the normalized value as `caller.client`. The value is self-reported and never used for authentication, authorization, visibility, quotas, sampling, or tenant selection. Existing audit logs verify unchanged.
- **Audit destination lists**: `PODIUM_AUDIT_LOG_PATH` and `PODIUM_AUDIT_SINK` each take a comma-separated list of destinations, and each process chains every event once and writes it to every destination. A list can name a file, `stdout` (registry only), an `http(s)` receiver, and an `otlp+http(s)` OTLP/HTTP logs endpoint, and it names each destination once, comparing URLs with the scheme and host lowercased, a default port removed, and an empty path read as `/`. `PODIUM_AUDIT_HEADERS_FILE`, `PODIUM_AUDIT_TLS_CA_FILE`, `PODIUM_AUDIT_TLS_CERT_FILE`, and `PODIUM_AUDIT_TLS_KEY_FILE` supply headers and TLS material from files, and `PODIUM_AUDIT_QUEUE_MAX_BYTES` (64 MiB) bounds each destination's queue. Every record carries `schema_version: 1`, the v1 JSON Schema is published at `pkg/audit/schema/audit-event.v1.schema.json`, and the registry and `podium-mcp` export `podium_audit_queue_depth` and `podium_audit_dropped_total`. The Helm chart gains `audit.transportSecret`. `docs/reference/audit-events.md` documents delivery, loss accounting, receiver checks, and the OTLP and ECS mappings.
- **Catalog lint for overlap and duplication**:
  - `podium lint` runs the catalog advisories over every layer it walks, and ingest runs them over the ingested layer as non-blocking advisories. `lint.colliding_descriptions` now uses word-set similarity (Jaccard 0.7 or higher), and the new `lint.near_duplicate_content` warning reports prose bodies and prose resources of different artifacts that are at least 80% similar.
  - The new `lint.semantic_overlap` warning compares embedding projections through the search index, and the registry stores the results in the new `semantic_overlap_records` and `semantic_overlap_computations` tables. It is off by default; `PODIUM_LINT_SEMANTIC_OVERLAP=on` turns it on, `PODIUM_LINT_SEMANTIC_SIMILARITY` sets the threshold (its default depends on the embedding model), `PODIUM_LINT_SEMANTIC_NEIGHBORS` (`10`) bounds the stored peers, and `PODIUM_LINT_SEMANTIC_REFRESH_INTERVAL` (`24h`) sets the sweep. A managed index must use the cosine metric. A registry started with the check on and no embedding source refuses to start with `config.invalid`.
  - `GET /v1/overlap` and `podium overlap` report the advisories across every layer the caller can see. `POST /v1/admin/overlap/rebuild` and `podium admin rebuild-overlap` recompute the semantic records, and answer `404 registry.overlap_rebuild_unavailable` when the check is off.
  - `podium lint --fail-on error|warning` sets the failing severity, `podium lint --json` writes one `{registry, diagnostics, rejected, counts}` object, and the `PODIUM_LINT_*` variables listed in `docs/reference/configuration.md` set the size and similarity thresholds.
- **`podium sync` checks the harness listing budget**: a `listing_budgets:` map in `sync.yaml`, keyed by adapter, sets `max_chars` (`8000`), `entry_overhead_chars` (`5`), `max_entry_chars` (`1536` for `claude-code`), `types` (`[skill]`), and `check` (`off`, `warning` by default, or `error`). Sync reports each excess on standard error and in the `--json` `listing` member, and `check: error` fails the run after the target is written. The check never changes what sync writes.
- **`podium sync` keeps the previous output of an artifact whose manifest stops parsing**: `--on-unparseable keep|remove`, `PODIUM_SYNC_ON_UNPARSEABLE`, or `defaults.on_unparseable` select the behavior, and `keep` is the default. Lock entries now record the artifact's `type`, and an entry written before this release fails any non-empty type filter.
- **Skills carry an `invocation` field**: `invocation: user` makes a skill user-invoked, and each adapter and marketplace emitter writes the harness's user-only control: `disable-model-invocation: true` for claude-code, cursor, and pi, `agents/openai.yaml` with `allow_implicit_invocation: false` for codex, and a command file for opencode and gemini. The Hermes tap omits such a skill. `podium artifact scaffold --type skill --invocation user` writes it.
- **Claude Code's `when_to_use`**: a top-level `when_to_use` in `SKILL.md` resolves the skill's `when_to_use` (below `ARTIFACT.md`, above `metadata`) and lints as a warning. The `claude-code` adapter and the Claude marketplace emitter write the resolved `when_to_use` at the top level of the materialized `SKILL.md`.

### Changed

- **A `git` layer's credential is held apart from its URL**. This is a backward-incompatible change.
  - Registration and update take `repo_username` and a write-only `repo_token`, which no response returns. `podium layer register` and `update` take `--repo-username`, `--repo-token-file`, and `--clear-repo-credential`, and the web UI's dialogs take Username and Token fields. The layer object reports `repo_credential`, whether a credential is stored. A registration whose `http` or `https` `repo` carries URL userinfo is refused with `400 registry.invalid_argument` and `details.constraint: "url_credential"`. `force_repo_overwrite`, `--force-repo-overwrite`, and the `redacted_repo` refusal are removed.
  - A `registry.yaml` layer takes its credential in `source.git.username` and `source.git.token` (`${ENV_VAR}`). One that keeps it in the userinfo of `source.git.repo` still starts, with a notice. A declared credential is re-applied at every start.
  - The SQL stores write the userinfo to `layer_configs.repo_userinfo`, and each start rewrites earlier rows into that form. **The lowest version that runs against a database 0.7.0 has written to is 0.6.0.** Roll back to 0.6.0 and no further, upgrade from 0.5.2 or earlier by stopping every replica first or through 0.6.0, and make credential changes only after the last 0.6.0 replica stops. The 0.7.0 section of `docs/deployment/operations/upgrade-notes.md` gives the mixed-version rules, the re-registration of an `ssh://` layer, and the rollback steps for declared credentials.
- **Public mode requires the operator token for administrative writes**: a registry in public mode admits every layer write (`register`, `unregister`, `update`, `restore`, `reorder`, and `reingest`), `POST /v1/admin/erase`, `POST /v1/admin/reembed`, and `POST /v1/admin/overlap/rebuild` only when the request carries `PODIUM_OPERATOR_TOKEN` in `X-Podium-Operator-Token`, and refuses them with `403 auth.forbidden` otherwise. In public mode, a token shorter than 32 characters, or one that contains whitespace or a control character, refuses startup with `config.invalid`; a registry outside public mode does not validate the token. The CLI sends the variable when it is set, the web UI offers no layer controls in public mode, and a webhook reingest of a layer that reads a host path is refused there. The registry requests of `podium admin`, `podium layer`, `podium quota`, `podium usage`, `podium overlap`, `podium impact`, `podium domain analyze`, `podium sign`, and `podium verify` fail on a redirect to another host, to another port, or from `https` to `http`, and follow an upgrade from `http` on port 80 to `https` on port 443 of the same host. Previously any anonymous caller could perform these operations.
- **A registry with no identity provider refuses a non-loopback bind** at startup with `config.public_bind_refused` unless `--allow-public-bind` or `PODIUM_ALLOW_PUBLIC_BIND` is set. The Docker Compose evaluation stack sets the variable. `PODIUM_IDENTITY_PROVIDER=none` is treated as unset by this refusal and by every other check for an identity provider, so a `none` registry now admits every caller on the admin arm, defaults a new layer to public, and reports no identity provider in the web UI session posture, as an unset one does, where it refused every administrative write.
- **A skill's `SKILL.md` `metadata` carries its Podium fields**: `metadata` can carry `when_to_use`, `tags`, `sensitivity`, `search_visibility`, `deprecated`, `replaced_by`, and `release_notes`, and ingest, search, the public-mode sensitivity floor, load, and the workspace overlays read them. An `ARTIFACT.md` value wins, and a differing `metadata` value fails lint with `lint.skill_artifact_field_mismatch`. `podium artifact scaffold --type skill` writes `--tags`, `--sensitivity`, and `--when-to-use` under `metadata`. A stored skill row whose `metadata` already held one of these keys changes its served sensitivity, deprecation, and `delivery_hash` at its first load, while search keeps its stored columns until the skill is published at a new version. Publish each affected skill at a new version, and prune each `podium-mcp` content cache after the upgrade, as the upgrade notes describe. This is a backward-incompatible change.
- **Published Agent Skills parse, and lint refuses fewer of them**:
  - An artifact whose manifest does not parse is refused on its own with `ingest.invalid_artifact` and `details.constraint: "manifest_unparseable"`, and the rest of the layer ingests. `podium lint` and a filesystem-source `podium sync` report it, process the other artifacts, and exit 1.
  - Nested values under `SKILL.md` `metadata` no longer make a skill unparseable; Podium keeps their bytes and warns with `lint.skill_metadata_nonstring`. The standard `allowed-tools` string is accepted.
  - A top-level `SKILL.md` `version` and a relative link that leaves the package are warnings, and `lint.skill_version_assigned` is info.
  - Prose-reference lint skips links in code, anchor-only links, root-relative links, and non-http schemes, and resolves directory links and links with fragments. A skill that links its own files through a harness path variable, as in `${CLAUDE_SKILL_DIR}/jobs/scan.md`, still fails lint with `lint.prose_reference` errors, and ingest refuses it with `ingest.lint_failed`.
- **Audit delivery changes with the destination lists**. This is a backward-incompatible change.
  - An `http(s)` destination receives NDJSON batches with retry and backoff instead of one unretried `POST` per event. A receiver splits the body on newlines and deduplicates on `hash`.
  - A comma in an audit value separates destinations.
  - A file destination that cannot be opened for appending, and an audit URL that does not parse or names no host, refuse startup.
  - Every retention rewrite closes with `audit.retention_enforced`.
  - `podium-mcp` flushes its local audit stream for up to 5 seconds on SIGINT and SIGTERM.
  - The Helm chart's `config.auditLogPath` defaults to `stdout` and overrides a `PODIUM_AUDIT_LOG_PATH` set in the `existingSecret`. Move such a value to `config.auditLogPath` on upgrade.
- **The MCP server's local audit events no longer carry `context.source`**. Filter on `caller.client.name`, which is `mcp`. This is a backward-incompatible change.
- **Deleting an artifact's folder removes the artifact**: a completed ingest soft-deletes an artifact whose package the source no longer contains, where 0.6.0 kept serving it. Restoring the folder into the same layer within `PODIUM_LAYER_RECOVERY_DAYS` restores it, a skill with no declared version included, and a removed version moved into another layer is refused with `ingest.immutable_violation` until the purge. Restoring an unregistered layer serves again what the unregister removed and keeps an artifact an earlier ingest removed out of service. `podium layer reingest` prints `removed: <id>`, also when the registry refuses the rest of the cycle, and `layer.ingested` carries a `removed` count. The ingests of one layer run one at a time in a registry process, and each claims the layer in the new `layer_configs.ingest_claim` column before it reads the source, so a later ingest on any replica supersedes an earlier one, which then stores and removes nothing more and records no `last_ingested_ref`. An ingest records only `last_ingested_ref` and `last_ingested_at`, so a layer update made during it stands. An ingest a freeze window refuses claims nothing, an ingest that fails after claiming and before its first write hands the claim back, the reingest response carries `superseded`, and `podium layer reingest` prints a `superseded:` line for a superseded ingest.
- **A `latest` load warns when the newest version is deprecated**: the response carries a `deprecation_warning` naming the deprecated version and its replacement, and a `HEAD` revalidation carries it in `X-Podium-Deprecation-Warning` and is answered in full rather than `304`. `podium-mcp` passes the warning to the agent, the Python SDK exposes it, and `podium artifact show` prints it.
- **Search ranks by stored usage**: `search_artifacts` and the `load_domain` notable order rank by the loads of the last 30 days under the serving layer, read from the metadata store. A load raises its artifact's rank on the replica that served it at once, including across the flush that stores it, and on another replica at that replica's first read of the stored counts after the flush, so replicas converge on one order. The order survives a restart, and syncs and search hits no longer count.
- **`podium lint` output and the Go library API change**: an existing catalog can print advisory warnings it did not print before and still exits 0 under the default `--fail-on error`. In the Go library, `lint.Linter` takes `Thresholds`, `(*lint.Linter).AdvisoryRules()` replaces `lint.DescriptionAdvisoryRules()`, `sync.Check` takes the adapter registry, `layer.Drop` gains `Details`, `store.Store` gains the overlap record methods, `SoftDeleteArtifacts`, `ClaimLayerIngest`, and `RecordLayerIngest`, and `store.VectorOutbox` gains `ListVectorPendingKeys`. This is a backward-incompatible change to the library API.
- **Ingest URL checks probe each URL once**, at most `PODIUM_LINT_URL_CONCURRENCY` (`8`, from 1 to 64) at a time.

### Removed

- **The `command` and `context` artifact types**: ingest refuses them with `ingest.invalid_artifact` and `details.constraint: "type_removed"`, stored rows of either type stop serving, and `podium artifact scaffold` refuses both. A command becomes a skill with `invocation: user`, and reference material moves into a skill or a `DOMAIN.md` body. The `claude-cowork` adapter writes nothing for any type. Upgrade every `podium-mcp` and `podium sync` consumer before ingesting converted user-invoked skills. The upgrade notes give the conversion procedure, the rollback behavior, and the cache resets. This is a backward-incompatible change.
- **Credentials in audit URL userinfo** refuse startup with `config.audit_sink_unavailable`. Supply them as an `Authorization` line in `PODIUM_AUDIT_HEADERS_FILE`.

### Fixed

- **The sqlite-vec backend runs one KNN scan per query**: a query over about 4,000 vectors took about 19 seconds and now takes milliseconds.
- **Search and re-embed read `name` and `when_to_use` on SQLite and Postgres**, as ingest does.
- **A re-embed on a registry with no vector search answers `404 registry.reembed_unavailable`** with `retryable: false`, where it answered a retryable `500 registry.unavailable`.
- **Credentials no longer reach vector outbox errors or trace spans**: outbox error text drops URL userinfo, query strings, connection-string passwords, and configured secrets, and exported spans drop URL query strings and fragments, so search text and presigned-URL signatures no longer reach the trace backend.
- **The SDK workspace overlays read `metadata.version` only as YAML decodes it**.
- **A `registry.yaml` that cannot be read or does not parse refuses startup** with `config.invalid`, naming the file and the line, where the registry logged a warning and started on the defaults without the file's identity provider, layers, and store settings. The message quotes no file content, so a substituted `${ENV_VAR}` secret does not reach the log.
- **`podium-mcp` local audit events carry a trace ID with tracing off**: each meta-tool call generates one, stamps it on its local events, and sends it to the registry in the new `X-Podium-Trace-Id` header, so the registry record of the call carries the same `trace_id`. The header carries no trace context and leaves the registry's sampling unchanged, and a valid `traceparent` takes precedence over it. Previously the local events carried none unless trace export was on.
- **`podium artifact scaffold` quotes `description` and `license`**: a `--description` or `--license` value that contains `: ` or `#` produces a manifest that parses and lints, where it produced one that lint refused. A value that is not valid UTF-8 exits 2 before any file is written.
- **The `ingest.lint_failed` message names the failing artifacts**, up to ten in identifier order with each one's lint codes, where it stated only the number of diagnostics, so `podium layer reingest` and the web UI now show which artifact to correct.
- **`${ENV_VAR}` interpolation in `registry.yaml` runs after the file is parsed**: the variable's value replaces the reference inside its scalar value, so a secret that contains `#`, `'`, `"`, `&`, `*`, `: `, or a line break is taken exactly as the variable holds it, quoted or not, where it could truncate the value, change the file's structure, or stop the file from parsing. A reference in a mapping key is no longer replaced, and a reference inside a flow collection such as `[${GROUP}]` needs quotes.

### Documentation

- **Managing the catalog**: a new `docs/managing/` section covers finding overlapping artifacts, reading usage, changing and retiring artifacts and layers, and keeping lint results and listing budgets in check.
- **The upgrade notes describe the audit destination changes and audit chain verification after a rollback to 0.6.0**.
- **Governance names the proposal process for spec changes**, and the unused `docs/rfc/` index is removed.

## [0.6.0] - 2026-11-10

### Added

- **A directory with a `SKILL.md` and no `ARTIFACT.md` is a skill artifact**. Discovery, ingest, `podium sync`, the MCP server, and the SDK workspace overlays recognize it. Its version is `SKILL.md` `metadata.version` in `major.minor.patch` form. When no usable version is declared, the registry assigns `0.0.0-auto.<N>`: a filesystem source reports `0.0.0-auto.0`, and the registry issues a new N for each content change. It rejects a change back to bytes it already stored under another assigned version with `ingest.invalid_artifact` and `details.constraint: "auto_version_duplicate_content"`; declare `metadata.version` to publish such a change. `<id>@0.0.0-auto.<N>` pins an assigned version exactly, and a `<semver>.x` range never selects one. The registry serves a synthesized `ARTIFACT.md` (`type: skill` and the resolved version) in `frontmatter`, which the delivery hash covers, and the `none` adapter and SDK `materialize()` write no `ARTIFACT.md` for such a skill. `podium lint` warns with `lint.skill_version_assigned` when a skill declares no usable version.

### Changed

- **A multi-tenant registry refuses to start without a request-time identity verifier**: a registry started with `PODIUM_MULTI_TENANT=true` exits at startup with the new `config.multitenant_no_verifier` when `PODIUM_IDENTITY_PROVIDER` is unset, when it names a value the registry does not recognize as a provider such as `oidc` or `none`, or when `PODIUM_PUBLIC_MODE=true` is set with no identity provider, unless another startup check refuses the configuration first. The message names `injected-session-token`, `oidc-jwt`, and `trusted-headers`. Such a registry used to start, bind every request to a tenant that holds no data, and answer `/v1/admin/tenants` with `registry.tenant_management_unavailable`. `podium-server sign-stored-rows` refuses the same configuration. A multi-tenant registry that names a recognized provider without a verifier, such as `oauth-device-code`, still fails with `config.identity_provider_unverified`, and that message now states that public mode requires an unset `PODIUM_IDENTITY_PROVIDER` and a registry started without `PODIUM_MULTI_TENANT`. In the `pkg/registry/server` library API, `WithMultiTenant` is removed, and `WithTenantRouter` marks multi-tenant mode. This is a backward-incompatible change and lands in a MINOR bump. No flag, environment variable, or configuration key restores the old behavior.
- **The metadata store gains the nullable column `layer_configs.repo_userinfo`**: this release adds the column and leaves it empty. The stored `repo` and every layer response are unchanged, and a 0.5.2 binary runs against the upgraded database.
- **`SKILL.md` `metadata.version` sets a skill's version**. When `ARTIFACT.md` also declares `version` and `metadata.version` is a `major.minor.patch` value, the two must be equal (`lint.skill_artifact_field_mismatch`), and a reserved `0.0.0-auto.<N>` value in either file is `lint.invalid_version`. A skill that ingests today with a disagreeing or reserved-form value fails ingest with `ingest.lint_failed` until it is corrected. Removing `ARTIFACT.md` from an ingested skill changes its content hash, so a reingest at an unchanged `metadata.version` fails with `ingest.immutable_violation`; bump `metadata.version` or remove it.
- **Discovery treats a directory holding `SKILL.md` as a package**. A `SKILL.md` without frontmatter in a directory outside any package now fails the walk of its layer, and a `SKILL.md` directly at the layer root is an error. A `SKILL.md` inside a package stays a bundled resource, and no existing package's content hash changes.
- **`podium artifact scaffold --type skill` writes `SKILL.md` alone**. The command sets `metadata.version` from `--version`, and it exits 2 when `--tags`, `--when-to-use`, or `--sensitivity` is passed, because those fields belong in a hand-written `ARTIFACT.md`.
- **`podium import` writes plain Agent Skills directories**. It writes `--version` into `SKILL.md` `metadata.version` and never writes `ARTIFACT.md`. It takes the body from each immediate subdirectory's root-level file and skips a subdirectory with none, so a `SKILL.md` nested deeper is no longer imported. It fails on a source `ARTIFACT.md`, on a `metadata.version` that differs from `--version`, on a source file without frontmatter, and on a root with several `.md` files and no `SKILL.md`.

- **The `podium-mcp` content cache stores each delivery's served version and type**: the MCP server reads them from the cache instead of parsing the cached `ARTIFACT.md`. A record cached by an earlier release lacks them and is a cache miss. `always-revalidate` and `offline-first` refetch it, and `offline-only` answers with its cache-miss error, so refill an `offline-only` cache online once after upgrading.
- **Every same-ID collision between registry-side layers is rejected**: a higher-precedence artifact can no longer overlay a lower one under the same canonical ID by declaring `extends:` on it. Ingest rejects the incoming copy with `ingest.collision`, and a filesystem-source `podium sync` drops the higher-precedence copy and exits 1. The reason now ends `rename this artifact or remove the other copy first`. The workspace overlay still replaces a registry-side artifact of the same ID and serves the overlay artifact as authored.
- **`pkg/registry/filesystem` reports walk drops through `WalkOptions.OnDrop func(layer.Drop)`**: it replaces `WalkOptions.OnCollision func(layer.Collision)` and reports both a cross-layer collision and an `ARTIFACT.md` that declares `extends:`. A walk under `CollisionPolicyDrop` without `OnDrop` fails. This is a backward-incompatible change to the library API and lands in a MINOR bump.

### Fixed

- **Search reports an artifact at the version `load_artifact` serves**: `search_artifacts` applied the deprecation, `search_visibility`, and tag filters to each stored version and then kept the highest semver, while `latest` resolves to the most recently ingested non-deprecated version. An artifact whose latest version is `direct-only` stayed in search at an older indexed version, a tag the latest version dropped still matched, and a lower-semver backport ingested after a newer line was listed at the newer version. Search now collapses each artifact to the version `latest` resolves to and filters that version. `load_domain`, the catalog, and the effective view `podium sync` walks use the same rule.
- **`podium admin migrate-to-standard` carries every tenant**: the metadata pump read the `default` org alone, so a source store holding other tenants left their records, manifests, layer configuration, and admin grants behind while it copied their content blobs and, with `--target-audit-log`, their audit events. The command now enumerates every tenant in the source store and carries each tenant's record, including its quotas, `expose_scope_preview` setting, and active state, with its manifests, layer configuration, and admin grants. A deactivated source tenant stays deactivated on the target. When the target already holds a tenant under the same ID, the source's record replaces the target's, so a target whose registry booted before the migration takes the source default org's quotas and `expose_scope_preview` setting. Instance-operator grants come from the target's `PODIUM_OPERATOR_ADMINS`.

### Removed

- **`podium import --type`**: import produces skills only, and passing the flag exits 2.
- **`extends:` is removed**: no artifact inherits frontmatter from another. Ingest rejects an `ARTIFACT.md` whose frontmatter carries a top-level `extends` key, whatever its value, with `ingest.invalid_artifact` and `details.constraint: "extends_removed"` before lint runs, a filesystem-source `podium sync` drops it and exits 1, and `podium lint` reports it as an error. A row an earlier release stored from such an `ARTIFACT.md` is served by no read path: `latest` resolves to the artifact's most recent other version, a same-ID overlay serves the lower layer's copy when no other layer holds a served row of the ID, and an artifact with no other version answers `registry.not_found`. Such a row is not a collision, so when only one layer holds a served row of the ID, that layer ingests new versions of it without `ingest.collision`, and the row still holds its `(id, version)`. An earlier release also admitted a plain copy of an ID from a further layer while an overlay row of the ID was stored. When served rows of such an ID remain in two or more layers, `latest` serves the most recently ingested of them, and every later ingest of the ID from those layers, including a re-ingest of unchanged bytes, is rejected with `ingest.collision`; unregister all but one of those layers, removing a declared layer from the registry configuration first, which also stops serving each unregistered layer's other artifacts, and register a removed source again without the artifact only after the recovery window ends and the purge removes its soft-deleted rows, because before the purge those rows still hold its artifacts' versions and a registration under any layer ID serves none of them at an unchanged version. The registry rewrites, deletes, and re-signs no stored row, and content hashes and signatures are unchanged. The `load_artifact` response no longer carries `extends_pin`, and its entity tag is the quoted content hash, so a validator cached from a response that carried a pin no longer matches. The field-merge table, the hidden-parent rules, the `executable_inheritance` and `sandbox_profile_conflict` constraints, the `lint.license_changed_across_layers` advisory, the `podium artifact scaffold --extends` flag (passing it exits 2), the `extends` dependency edge kind, and the web viewer's extends links are removed. In the Go library, `layer.ExtendsOverlays` and `filesystem.WalkOptions.ResolveExtends` are removed. Upgrade the registry before the consumers. A `podium-mcp` that loaded a now-retired version as `latest` refuses the older version the registry now serves with `materialize.stale_resolution`, whatever the roll order and in every cache mode: stop every MCP server that uses the cache directory and run `podium cache reset-revisions <id>`, or run it with no ID to clear every mark. A `podium-mcp` in `offline-first` or `offline-only` that cached a merged artifact from an earlier registry keeps serving it; also run `podium cache prune --days 0` against its cache directory, which leaves the revision marks in place, and refill an `offline-only` cache in `always-revalidate` or `offline-first` once. This is a backward-incompatible change and lands in a MINOR bump. No flag, environment variable, or configuration key restores the inheritance. Existing databases keep the `extends_pin` column, unused, and new databases do not create it. A 0.5.x binary rolled back onto the database reads an empty `extends_pin` for every row 0.6.0 wrote.

### Documentation

- The clustered deployment page now states that a break-glass reingest names both dual-signoff approvers with `--approver`, and that the caller who runs it does not count as one. The registry has always required two named approvers on the manual reingest route, and an unused code path that would have counted the caller is removed.
- **The status lines name the current release series.** The README and the implementation status page said 0.3.x through the 0.5 releases, and now say 0.6.x. The overview and the quickstart no longer state a version and link to the status page. A test fails when a status line names a series other than the release's.
- **The spec and docs no longer claim transparency-log anchoring of the audit chain**: no deployment submits the audit chain head to a public transparency log, and the specification still recommends that anchoring for high-assurance deployments. The local chain-head anchor runs on every registry server, standalone included, when `PODIUM_AUDIT_ANCHOR_INTERVAL_SECONDS` is above 0 (the default 0 disables it) and the audit sink is a file. It signs the chain head with the anchor key at `PODIUM_AUDIT_SIGNING_KEY_PATH`. The README, the deployment pages, and the landing page no longer list transparency-log anchoring as a clustered feature.
- **The specification's signing section states what the registry signs at ingest**: the registry signs each artifact version it ingests with its registry-managed key unless the signing mode is `none`, and `podium sign` signs outside the ingest flow. The previous text claimed author-key signing at commit time, which no code performs.
- **Multi-tenancy, freeze windows, SCIM, and outbound webhooks are documented as running on every registry server**: a standalone registry runs each of them when its configuration is present. Multi-tenant mode needs `PODIUM_MULTI_TENANT` and an identity provider that authenticates each caller, and the SCIM receiver mounts when `PODIUM_SCIM_TOKENS` lists a token. Schema-per-org isolation and row-level security remain properties of the Postgres backend, and the SQLite store scopes rows by tenant. A single-tenant registry is one started without `PODIUM_MULTI_TENANT` on either backend, and the `registry.tenant_management_unavailable` suggested action no longer says "on a standard backend". The README, the deployment pages, and the landing page describe the clustered tier as adding Postgres tenant isolation and high availability.
- **The product comparison in the specification and on the Why Podium page is current as of November 2026**: both use one set of categories and list the same products. They drop Continue Hub, which has shut down. They use the current names AWS Agent Registry, Cursor team marketplaces, Claude private plugin marketplaces, and agent-skills-platform, and list AWS Agent Registry among the registries. They add Google Cloud Agent Registry, JFrog AI Catalog, agentregistry, Codex workspace plugins, Copilot enterprise-managed plugins, the LiteLLM Skills Gateway, `gh skill`, and rulesync. The closing text of the specification's comparison now states that the skill manifest follows Agent Skills, which AAIF governs, and that `ARTIFACT.md` is specified in the Podium specification. The Why Podium page adds an open-specifications table that states what Podium implements of Agent Skills, `AGENTS.md`, Agent Plugins 1.0, the MCP Skills Extension (SEP-2640), and the Agent Skills discovery index. It also states that Podium has no GitHub Copilot adapter and does not scan artifacts.

## [0.5.2] - 2026-10-09

### Changed

- **Re-registering a layer with its reported `repo` is refused**:
  `POST /v1/layers` under an existing layer ID, with a `repo` equal to the
  value a read reports for a stored `repo` that carries a credential, returns
  `400 registry.invalid_argument` carrying
  `details.constraint: "redacted_repo"`. The `force_repo_overwrite` body field
  and `podium layer register --force-repo-overwrite` admit it.

### Fixed

- **A git layer's URL credential is no longer reported**: a `repo`
  such as `https://x-access-token:<token>@git.acme.com/acme/private.git` is
  still accepted, stored, and used to clone. The layer responses
  (`POST /v1/layers`, `POST|PUT /v1/layers/update`, `GET /v1/layers`, and
  `POST /v1/layers/reorder`), the `ingest.source_unreachable` message of a
  failed clone, the failed-ingest notification, and the boot log line for a
  declared layer no longer carry the credential. A `repo` that is reported as
  `[redacted]`, which is a value written with a scheme that does not parse as a
  URL or an `http` or `https` URL with `@` after its host, reports a failed
  clone with a fixed message that carries no upstream detail. Earlier versions
  returned the stored URL on a layer read that is not admin-gated. Rotate any
  token that was stored in a layer `repo` on an earlier version.

## [0.5.1] - 2026-10-06

### Fixed

- **The Helm chart's default image is the image a release publishes**: the
  chart defaulted to `ghcr.io/lennylabs/podium` at `appVersion` `0.0.0-dev`, an
  image no release publishes, so an install that did not override `image` sat
  in `ImagePullBackOff`. The chart now defaults to
  `ghcr.io/lennylabs/podium-server`, its `version` and `appVersion` track the
  release, and the release pipeline also tags the image with the bare version
  (`X.Y.Z`) that `appVersion` names, alongside `vX.Y.Z` and `latest`. An install
  that sets `image.repository` and `image.tag` explicitly is unaffected.

## [0.5.0] - 2026-10-06

### Added

- **Registry audit events record a `tenant` attribute**: each record
  names the org whose audit stream it belongs to. Events about the registry as
  a whole, operator `tenant.managed` events, events from requests that resolve
  to no provisioned tenant, and records written before this release carry no
  tenant. The attribute is part of the hash chain only when set, so existing
  logs still verify.
- **A verification key set for the registry signing key**: the key file at `PODIUM_SIGN_KEY_PATH` takes zero or more `verify:`
  lines, each a base64 Ed25519 public key trusted for verification only. The
  `public:` key and the `verify:` keys form the registry's verification key
  set. The registry signs every new envelope under the `private:` key and
  admits a stored row whose signature verifies under any key of the set, so a
  rotation that keeps the retired public key on a `verify:` line leaves every
  row the retired key signed loadable. A key file with no `private:` or
  `public:` line, a line that does not decode, or a `public:` line that is not
  the public half of the `private:` line refuses the registry start with
  `config.signature_provider_unavailable`, naming the file.
  `docs/deployment/operator-guide.md` gives the rotation procedure.
- **`sign-stored-rows`**: `podium-server sign-stored-rows` and
  `podium admin sign-stored-rows` re-sign under the signing key every stored
  row that a `verify:` key verifies and whose stored bytes reproduce its stored
  hash or the previous release's digest, and report how many rows remain
  signed under each verification-only key. When the store records that the
  first-start rewrite has completed, the command may run while registries on
  this release serve the store. When that record is absent, the command
  performs the rewrite in place of the first start and records its completion,
  so it runs only while no registry process on the previous release serves the
  store; it binds no listen address and cannot detect such a process. It signs
  each unsigned row that first start would sign, and beyond those it signs an
  unsigned row only under `--include-unsigned`, which attests every unsigned
  row the reviewed dry run lists. `--dry-run` lists every write and makes
  none, prints each row with its stored content hash in ascending order of
  tenant, artifact ID, and version, and ends with a plan digest,
  `sha256:<hex>`. `--plan-digest=<digest>` binds a run to that reviewed plan:
  a run whose own plan has a different digest writes no row, no audit event,
  and no completion record, prints its plan as `plan:` lines, and exits with
  status 3. Outside `--dry-run`, `--include-unsigned` requires `--plan-digest`,
  and `--plan-digest` with `--dry-run`, a malformed digest, and a bare
  `--include-unsigned` are usage errors. The command never generates a key:
  with signing on, an absent key file refuses it with
  `config.signature_provider_unavailable`. With signing off
  (`PODIUM_SIGN=none`), the command rewrites without signing and refuses
  `--include-unsigned` given with `--dry-run` or `--plan-digest` with the same
  code. While no completion is recorded, a registry start in either signing
  mode over a store that holds a manifest row, other than the SQLite store in
  the key file's directory, refuses, rewriting no manifest row, signing no
  row, and recording no completion, and names this command.
- **The Helm chart runs the stored-row migration as a Job**: with `migration.mode` set to `dry-run` or `run` and `replicaCount`
  0, `helm install` and `helm upgrade` render a `post-install` and
  `post-upgrade` hook Job, in both signing modes, that runs
  `podium-server sign-stored-rows` with the Deployment's image, environment,
  Secret references, and mounts, and with `--include-unsigned` when
  `migration.includeUnsigned` is true, its default. The `run` Job passes
  `migration.planDigest`, the digest on the reviewed dry run's last line, as
  `--plan-digest`. A render refuses a migration mode without `replicaCount=0`,
  without `migration.previousImage` or on the image it names, or with
  `signing.mode=none` and `migration.includeUnsigned=true`, and refuses a
  `run` without `migration.planDigest`. The chart reads nothing from the
  cluster, so `helm template`, `helm install`, and `helm upgrade` render one
  set of manifests from one set of values, and GitOps controllers such as
  Argo CD run the upgrade as value commits. In either signing mode, a registry
  pod over a store that holds manifest rows and no completion record exits at
  start, rewriting no manifest row, signing no row, and recording no
  completion, so a serving render over an unmigrated store starts no pod that
  serves. New values: the `migration` block (`mode`, `includeUnsigned`,
  `planDigest`, `previousImage`, `backoffLimit`, `activeDeadlineSeconds`,
  `resources`, `podAnnotations`, and `podLabels`),
  `config.migrationObjectReadTimeout` for `PODIUM_MIGRATION_OBJECT_READ_TIMEOUT`,
  and `config.auditLogPath` for `PODIUM_AUDIT_LOG_PATH`. The release notes of a
  zero-replica render print the stop step's wait command, and those of each
  migration step print the next command.
- **`podium admin signing-key generate|rotate`**: writes the registry
  key file named by the required `--key-file` flag, and reads no environment
  variable and no default path. `rotate` keeps the previous keys as `verify:`
  lines, and `--staged-out` also writes the intermediate file a multi-replica
  rotation deploys first. Both print the verification key set as the
  comma-separated list `PODIUM_SIGNATURE_VERIFY_KEY` takes, followed by one
  `key_id=<hex> role=signing|verify` line per key.
  `docs/deployment/clustered.md` generates the chart's signing key with
  `generate` in place of a standalone first start.
- **Non-blocking SDK login**: the Python SDK gains
  `Client.start_login()` and `Client.finish_login()`, and the TypeScript SDK
  gains `client.startLogin()` and `client.finishLogin()`. The start call
  returns a single-use `PendingLogin` handle with the verification URL, the
  user code, the code lifetime, and the poll interval, and it neither prints
  nor polls. The finish call polls with a timeout and a cancellation input
  (`threading.Event`, `AbortSignal`) and installs the token in memory.
  `DeviceCodeError` gains a `reason` (`denied`, `expired`, `timeout`,
  `cancelled`, `consumed`, or `failed`). `Client.login()` keeps its signature
  and output and now composes the pair; when the device code expires before
  the timeout, it raises reason `expired` where it previously reported
  `login timed out`.
- **`podium-mcp` refuses a stale `latest` load**: the registry
  serves `artifact_revision`, the time it stored the served version, and
  `podium-mcp` refuses a `load_artifact` that resolves `latest` when that
  revision is below one it already accepted for that registry and artifact ID.
  The refusal uses `materialize.stale_resolution` and writes nothing. Pinned
  versions are never compared. `podium cache reset-revisions` deletes the
  marks, and every MCP server that uses the cache directory must be stopped
  first.

### Fixed

- **Erasure is logged with an external audit endpoint, and the chain is
  re-anchored after an erasure**: a registry whose
  `PODIUM_AUDIT_LOG_PATH` names an endpoint now sends `user.erased`, and a
  registry with local anchoring enabled anchors the rewritten chain
  immediately. `user.erased` records the superseded head as
  `superseded_head`.
- **An admin check that cannot be evaluated no longer exposes store detail**: when the
  admin-grant lookup fails, the admin-gated endpoints still refuse with `403 auth.forbidden`, and the
  message is now `admin authorization could not be evaluated`. The registry logs the store error with
  the caller and tenant. Previously the message carried the store error, which on a multi-tenant
  registry named the internal schema ID of a request that resolves to no tenant.
- **Layer endpoints act in the caller's tenant on a multi-tenant registry**: on a registry started with
  `PODIUM_MULTI_TENANT=true`, the layer-management endpoints under `/v1/layers`
  read and write the layer list of the tenant the registry selects for the request,
  and they check the admin role, apply the user-defined layer cap, and
  scope the change events they publish to that tenant. The
  `layer_capabilities.manage_any_layer` member of `GET /v1/ui/session` reports
  the admin role in the same tenant. Previously these endpoints read and wrote
  the default tenant's layers for every caller and checked the admin role
  against the unrouted tenant, so on a registry with an identity provider
  configured and public mode off every admin layer operation was refused,
  including those of bootstrap admins, and an admin's registration was stored as
  a user-defined layer. Layer rows that routed callers registered on a
  multi-tenant registry before this release remain in the default tenant; to
  move one, register it again from the owning tenant and have an admin of the
  default tenant unregister the stale row, because the owner's requests no
  longer reach the default tenant.
- **A layer request that resolves to no tenant is refused on a multi-tenant
  registry**: a request the registry rejects on its other endpoints
  with `401 auth.tenant_unknown`, because its verified organization names no
  provisioned tenant, receives the same rejection on the layer endpoints. Any
  other request that resolves to no tenant lists no layers, is refused with
  `403 auth.forbidden` on every layer write, and reads `manage_any_layer` as
  false, including on a registry started in public mode or with no identity
  provider configured.
- **Webhook receivers are keyed per tenant**: receiver CRUD reads and
  writes only the receivers of the tenant the request resolves to, and the
  registry delivers each event only to the receivers of the event's tenant.
  Previously every tenant on a multi-tenant registry shared one receiver pool,
  so one tenant's admin could list, update, and delete another tenant's
  receivers, and every receiver received the events of every tenant. An event
  with no tenant now reaches no receiver, and a `PODIUM_WEBHOOK_STORE_PATH`
  store refuses to write a receiver with no URL, tenant, or ID.

- **The web UI command palette no longer flashes "Nothing matched"**: on the
  render where the typed query settled, the palette drew the no-match message
  for one frame before the search for that query was sent, and issued an
  unneeded catalog read. The shared request hook now reports that render as
  loading, so no surface treats the previous result as the answer to new
  inputs.
- **`podium layer watch <id>` accepts the layer ID as a positional**:
  the command accepted the layer only through `--id`, so the invocation the
  specification writes, `podium layer watch <id> [--interval <duration>]`,
  printed `error: --registry and --id are required` and exited 2. The
  positional now names the layer, and flags may follow it. `--id` still names
  the layer. A positional and an `--id` naming different layers are refused
  with `error: layer id "<positional>" conflicts with --id "<flag>"` and exit
  2, and a missing layer ID now reads `error: --registry and a layer id are
  required`.
- **The `podium cache prune --dry-run` summary**: a dry run deleted nothing,
  but its summary line read `cache: pruned N bucket(s) (<size> B), kept M`, which said
  the buckets were pruned. The summary under `--dry-run` now reads
  `cache: would prune N bucket(s) (<size> B), would keep M`. The summary of a run
  without `--dry-run` is unchanged.
- **`podium artifact show` prints the body once**: the human output
  of a non-skill artifact printed its body twice, because the `frontmatter`
  field of the `load_artifact` response carries the whole `ARTIFACT.md` and
  the command printed it in full before `manifest_body`. The command now
  prints only the fenced frontmatter block from that field, followed by the
  body. The `--json` output is unchanged.
- **A workspace-overlay skill load returns the `SKILL.md` body**: `load_artifact` on a skill in the `podium-mcp` workspace overlay
  (`PODIUM_OVERLAY_PATH`) returned the skill's `ARTIFACT.md` body, which is
  empty or a `<!-- Skill body lives in SKILL.md. -->` pointer, as
  `manifest_body`. It now returns the `SKILL.md` prose body, the value the
  registry returns for the same skill. The materialized files were already
  correct.
- **The docker-compose evaluation stack pulls MinIO again**: MinIO removed
  `minio/minio` and `minio/mc` from Docker Hub in September 2026, and
  `quay.io/minio` requires authentication, so `docker compose up` on a machine
  without a cached image failed to pull the object store. The stack now runs
  the `pgsty/minio` and `pgsty/mc` community builds of the same server and
  client, pinned by digest. `scripts/install-dev-deps.sh` pulls those images,
  and its native Linux path, which downloaded binaries from `dl.min.io`, now
  stops with a message, because `dl.min.io` no longer serves them.
- **Signature verification in `podium-mcp`**: a response that
  declared `sensitivity: low` skipped the signature check whatever signature it
  carried, and the `noop` provider accepted `noop:<content_hash>`, which any
  party could mint from the `content_hash` every `load_artifact` response
  serves. `podium-mcp` now verifies the response's `delivery_signature` under
  `always`, which is the only policy other than `never` (the `Removed` entry
  covers `medium-and-above`). `noop` refuses every signature it is asked to
  verify, and a `podium-mcp` configured with `noop` under `always` refuses to
  start with `config.signature_provider_unavailable`. A missing signature under
  `always` fails with
  `materialize.signature_missing`, where it was reported as
  `materialize.signature_invalid`. The verification runs before the local read
  event, the sandbox and runtime gates, and the harness adapter, so a refused
  load records no local `artifact.loaded` event, and the `resources/read`
  mirror runs the same verification before it returns an artifact's text.
- **The recorded content hash of an artifact that declares `extends:`**: a `podium sync` against a filesystem registry recorded a different `content_hash` for such an artifact than a `podium sync` against a registry recorded for the same artifact, because the filesystem consumer hashed the manifest it had merged with the parent while the registry hashed the manifest the author wrote. Both now record the content hash over the child's authored `ARTIFACT.md`. A filesystem-source lock entry for such a child therefore no longer moves when only its parent changed.

  A registry excluded a file named `SKILL.md` at any depth inside a skill package from the bundled-resource set, while a filesystem-source consumer excluded only the copy at the package root, so a skill carrying a file such as `references/SKILL.md` carried a different content hash in each mode. Both now exclude the package root's copy alone, and that file is an ordinary bundled resource. A stored row for such a package is republished under a new `version:`, because a registry refuses an ingest of an existing `(artifact_id, version)` whose content hash differs from the stored one.
- **The lock file's recorded content hash across sync modes**: a `podium sync` against a filesystem registry and a `podium sync` against `podium serve --standalone --layer-path` on the same directory now record the same `content_hash` for an artifact. The filesystem consumer hashed `SKILL.md` in place of the manifest for a skill, while the registry hashes the manifest, `SKILL.md`, and every bundled resource, so a frontmatter-only edit to `ARTIFACT.md` changed the materialized output while the recorded `content_hash` stood still, and the same artifact carried a different hash in each mode. Both consumers now derive the hash from the shared `version.CanonicalContentHash`. The content hash of every artifact moves in this release, and the `Changed` entry on the content-hash serialization states what moves and what an operator does about it.
- **The materialization order across sync modes**: both modes now materialize the resolved set in ascending canonical artifact ID order, so config-merge fragments and inject blocks compose identically in every deployment mode and the lock's `artifacts:` list follows. A merged target that previously composed in layer order is rewritten once with the same entries in a different order. Inside a shared target the order governs composition: fragments two artifacts contribute to one key of a JSON config-merge target are folded in that order and composed by value kind, and a marker-block target receives each artifact's own Podium-managed block in that order and merges no keys. In filesystem mode the composition inside a shared target can therefore differ from before, matching what server mode already did. Where two artifacts with distinct canonical IDs set the same scalar key of one JSON config-merge target, such as two `mcp-server` artifacts sharing a `name:`, the value comes from the artifact whose canonical ID sorts last, which can be the one from the lower-precedence layer where filesystem mode previously took the higher-precedence one. Re-read merged targets after the first sync on this version.
- **`$PODIUM_CHANGED` for a `kind: workspace` target reports a change to the files on disk**: a workspace target's `publish` phase now computes the variable as a marketplace target does, by comparing the bytes of every file the sync writes or removes before and after materialization. An edit to an artifact that changes the bytes Podium writes into a shared materialized path reads `true`, whichever artifact's lock entry survived before. A re-sync that rewrites files with a new adapter output format, restores Podium's entry order in a shared config file, or restores a hand-edited or deleted file also reads `true`, so a `skip_if_no_changes` command runs. A re-sync that leaves every file byte-identical reads `false`, including one without a prior `.podium/sync.lock`. The lock file is not compared.
- `podium sync --config` reads the `PODIUM_REGISTRY` environment variable when
  no `--registry` flag is set, ahead of `defaults.registry`, as the `sync.yaml`
  precedence requires. A CI job that supplies the registry only through
  `PODIUM_REGISTRY`, as the scheduled-publish example does, no longer
  fails with `config.no_registry`, and a `PODIUM_REGISTRY` exported alongside
  a config that sets `defaults.registry` now takes precedence over it.
- **The change-event stream applies layer visibility**: the
  registry delivers an event on `GET /v1/events`, and therefore through the SDK
  `subscribe` helpers and the `podium sync` watcher, only when the subscriber's
  identity can see the layer the event names. For each event, the registry
  reads the layer visibility once, when a subscriber's delivery first needs it,
  and applies that read to every subscriber of the event. Artifact and domain
  events are also narrowed by the subscriber's path scopes, and an event
  published for another tenant is withheld. A subscriber that loses visibility
  of a layer, or whose visible layer is unregistered, still receives the
  `layer.config_changed` that withdraws it. A reorder's event names only the
  reordered layers the subscriber can see. A holder of the admin role
  receives only the events its own visibility view admits. Previously every
  subscriber received every event, which disclosed artifact IDs, versions,
  domain paths, and layer names from layers the subscriber could not see.
  Under public mode and with no identity provider configured, the evaluator
  still admits every layer, so a subscriber in those modes receives every event
  of its tenant that its scopes permit.
- **Sigstore-keyless verification checks the signer**:
  `podium verify --provider sigstore-keyless` accepts an envelope only when its
  certificate's email or URI subject alternative name appears in
  `PODIUM_SIGSTORE_CERT_IDENTITY` and its OIDC issuer equals
  `PODIUM_SIGSTORE_CERT_OIDC_ISSUER`, when its timestamp verifies under a
  timestamp authority in the trusted root, when its inclusion proof leads to a
  checkpoint signed by a log key in the trusted root, and when the log entry
  records the content hash, the signature, and the certificate. The certificate
  is checked at the timestamp's time, so an envelope keeps verifying after its
  Fulcio certificate expires. Verification makes no network call. Both variables
  are new. `podium verify --provider sigstore-keyless` refuses every envelope
  with `materialize.signature_invalid` when `PODIUM_SIGSTORE_CERT_IDENTITY`
  yields no entry, when `PODIUM_SIGSTORE_CERT_OIDC_ISSUER` is unset, or when
  `PODIUM_SIGSTORE_TRUSTED_ROOT_FILE` is unset or unusable.
- **Search, materialization, and audit-volume quotas are charged per tenant**: on a multi-tenant registry, each `search_domains`,
  `search_artifacts`, and `load_artifact` request is charged to the tenant the
  request resolves to, under that tenant's own `search_qps` and
  `materialize_rate`, and each audit event counts against the daily budget of
  the tenant its request resolves to. Previously every tenant shared one search
  bucket and one materialization bucket at the `PODIUM_QUOTA_*` values, and the
  per-tenant values set through `/v1/admin/tenants` had no effect. When
  `PODIUM_QUOTA_AUDIT_VOLUME_PER_DAY` was set, every tenant also shared one
  daily audit budget, so one tenant's traffic could block every tenant's
  reingest. `GET /v1/quota` now reports the search QPS, materialization rate,
  and audit-volume limits the registry enforces.

- **The bulk load is charged against the materialization rate**: each item of `POST /v1/artifacts:batchLoad` (`Client.load_artifacts`,
  `loadArtifacts`) now counts as one load against the materialization rate of
  the request's tenant, the budget `load_artifact` draws on. When the rate
  refuses an item, that item and every later item in the request come back as
  per-item `quota.materialize_rate_exceeded` errors with `retryable: true`, and
  the batch status stays 200. Previously the bulk load charged nothing, so a
  caller that `load_artifact` refused could keep loading through it. A client
  that loads above its tenant's rate now receives these per-item errors; back
  off and retry the refused items, or raise the tenant's `materialize_rate`.
- **`podium sign --provider sigstore-keyless` no longer hangs on an
  unresponsive Sigstore endpoint**: each Fulcio,
  timestamp-authority, and Rekor request has its own deadline, 60 seconds by
  default and set by `PODIUM_SIGSTORE_REQUEST_TIMEOUT`. A request that misses
  it fails the command, and the message names the endpoint. An invalid value
  is refused with `config.invalid`. No request is retried.

### Changed

- **The inbound webhook URL carries the layer's tenant ID on a multi-tenant
  registry**: on a multi-tenant registry, `podium layer register`
  returns `/v1/ingest/webhook/{tenant-id}/{layer-id}`, and the
  `/v1/ingest/webhook/{layer-id}` route is not served. Re-register the webhook
  URL on the source repository for every Git layer on a multi-tenant registry,
  default-tenant layers included; the default tenant's segment is its tenant ID.
  Single-tenant registries keep `/v1/ingest/webhook/{layer-id}`.
- **`POST /v1/admin/erase` acts in the request's tenant on a multi-tenant
  registry**: on a registry started with
  `PODIUM_MULTI_TENANT=true`, erasure purges the user's layers and redacts the
  audit records of the tenant the caller's organization selects. A request
  that resolves to no tenant is refused with `403 auth.forbidden`, and under
  `oidc-jwt` an organization that names no provisioned tenant gets
  `401 auth.tenant_unknown`. Audit records that carry no tenant, which
  includes every record written before this release, are left unchanged, and
  the response reports nothing about them.
  `podium admin erase --local --audit-path <PODIUM_AUDIT_LOG_PATH>` redacts
  them while the registry is stopped.
- **Persisted webhook receivers must be registered again**: a
  `PODIUM_WEBHOOK_STORE_PATH` file written by an earlier release keys every
  receiver under `default`. That key matches no tenant ID, including the
  single-tenant `default` org, whose ID is a UUID, so after the upgrade those
  receivers are neither listed nor delivered to. Before upgrading, record each
  receiver's `url`, `event_filter`, and `debounce` from `GET /v1/webhooks`, and
  its secret from the store file, because the API returns the secret masked.
  After upgrading, register each receiver again with `POST /v1/webhooks`,
  passing the recorded `secret`. Removing the old file before the restart
  discards the stale rows. A deployment without `PODIUM_WEBHOOK_STORE_PATH`
  keeps receivers in memory and is unaffected beyond the usual re-registration
  after a restart. This is a backward-incompatible change and lands in a MINOR
  bump. No flag, environment variable, or configuration key restores the former
  keying.

- **SDK `materialize()` rejects a harness other than `none`**:
  `podium-py` and `podium-ts` write only the canonical layout, and
  `materialize()` on a loaded artifact or a batch item now raises an argument
  error (`ValueError` in Python, `Error` in TypeScript) before writing when
  `harness` is any value other than `none`. Previously the argument was
  accepted and ignored. Run `podium sync --harness <name>` for harness-native
  files.

- **The content hash length-frames its parts**: the canonical serialization now prefixes every part with its length
  before the SHA-256, so every content hash Podium computes moves. This reaches
  every stored manifest row, every `@sha256:` pin recorded against one, every
  signature envelope, every `content_hash` recorded in a committed
  `sync.lock`, and every `content_hash` a webhook subscriber recorded
  from an event payload. Podium is pre-1.0, so the change carries no algorithm
  identifier, no negotiation, no dual computation, and no compatibility path for
  the previous digest. This entry is the release's upgrade note.

  **Rules every upgrade follows.** Stop every registry process that uses the
  store before the first process on the new version starts. A registry still
  running the previous binary ingests under the previous digest, and no
  automatic start rewrites a row it writes after the new version's first start
  has examined its tenant. A `sign-stored-rows` run moves such a row to the new
  digest, signing it when a key of the registry's verification key set
  verifies its envelope, and, for an unsigned row the operator attests, under
  `--include-unsigned` with the reviewed dry run's `--plan-digest`. Back up the
  registry store after the stop, so that the backup holds every write the
  previous binary made. Restoring that backup is the only route back to the
  previous binary, and it is the only way to make the whole rewrite run again
  once it has completed; `sign-stored-rows` re-applies the rewrite's rules to
  the stored rows on demand.

  **The start rule.** While no completion of the rewrite is recorded, a
  registry start over a store that holds a manifest row, including a
  soft-deleted one, is refused in either signing mode, unless the store is the
  SQLite store in the directory of the key file at `PODIUM_SIGN_KEY_PATH`, or
  at the default key location `~/.podium/standalone/registry-signing.key` when
  that variable is unset. The refused start applies the additive schema and
  seeds the default tenant and the bootstrap grants, and it rewrites no
  manifest row, signs no row, and records no completion. A store that holds no
  manifest row records completion at its first start. Over every other store,
  a standard deployment included, the rewrite runs through `sign-stored-rows`
  while no registry process on the previous release serves the store: a
  `sign-stored-rows --dry-run`, a review of the rows it lists, and a
  `sign-stored-rows` run with `--plan-digest` set to the `sha256:` value on the
  dry run's last line. The run records completion, and the start that follows
  it proceeds. This entry calls that sequence the reviewed `sign-stored-rows`
  pass. Wherever this entry says that the rewrite runs again over such a store,
  it runs through that pass, and the start is refused until the pass records
  completion.

  **Upgrade a standalone registry.** These steps apply where the store is the
  SQLite store in the key file's directory, which is the zero-configuration
  standalone layout under `~/.podium/standalone/`.

  1. Stop the registry.
  2. Back up `~/.podium/standalone/`, which holds the SQLite database, the
     objects directory, and the signing key file `registry-signing.key`.
  3. Replace the binary.
  4. Start the registry. The first start rewrites every stored content hash
     before it ingests or serves anything, unless `sign-stored-rows` already
     did, re-signs each row it rewrites where signing is configured, which it
     is by default from this release, and attaches a first envelope to each
     stored row that carries none. Read the summary line it logs, as
     "Summary line and untouched rows" below describes.

  **Upgrade a registry on any other store.** These steps apply to a registry
  run as a binary or a container over Postgres or over a SQLite file outside
  the key file's directory.

  1. Set `PODIUM_SIGN_KEY_PATH` to a file on the store's persistent storage,
     or set `PODIUM_SIGN=none`. With signing on and `PODIUM_SIGN_KEY_PATH`
     unset, the start is refused unless the store is the SQLite store beside
     the default key. A deployment that starts more than one registry process
     with signing on provisions the one key file at `PODIUM_SIGN_KEY_PATH`
     before the start, because processes that each generate a key at one path
     overwrite each other's key.
  2. Stop every registry process that uses the store.
  3. Back up the store.
  4. Install the new binary or image.
  5. With signing on, where no file exists at `PODIUM_SIGN_KEY_PATH`, create
     it with `podium admin signing-key generate --key-file <path>` and keep it
     in the deployment's backup. The upgrade start is refused before it loads
     or generates a key, and `sign-stored-rows` never generates one. Where the
     store holds signed rows, point `PODIUM_SIGN_KEY_PATH` at the key that
     signed them instead.
  6. Run `podium-server sign-stored-rows --dry-run --include-unsigned`, review
     the rows it lists, and run
     `podium-server sign-stored-rows --include-unsigned --plan-digest=<digest>`
     with the `sha256:` value on the dry run's last line. v0.4.0 stored every
     row unsigned by default, and `--include-unsigned` attests the unsigned
     rows the reviewed dry run lists. With signing off, both commands drop
     `--include-unsigned`, which the command refuses with signing off, and run
     with `PODIUM_SIGN=none` in their environment.
     Both commands run with the registry's own configuration: the store DSN,
     the object store, and the key file at `PODIUM_SIGN_KEY_PATH`. For a
     container, run them in the new image, whose entrypoint is
     `podium-server`, as `<image> sign-stored-rows ...`. Run step 5's
     `podium admin signing-key generate` on the operator's machine, because
     the image ships only `podium-server`.
  7. Start the registry, and read the summary the run wrote to stdout.

  **Upgrade a Helm chart deployment.** The chart runs the rewrite as a migrate
  Job in either signing mode. The Job has no probe, and the registry pods start
  after the rewrite is recorded. The section "Upgrading the chart from v0.4.0"
  of `docs/deployment/clustered.md` gives the commands, the signing-off values,
  the GitOps commit order, and an install over an existing v0.4.0 store.

  1. Prepare the values file and the signing Secret: this release's image,
     `migration.previousImage` naming the v0.4.0 image, and
     `signing.secretName`, or `signing.mode=none` with
     `migration.includeUnsigned=false`, because the command signs no row with
     signing off.
  2. Run `helm upgrade` with `replicaCount=0`, wait for the registry pods to be
     deleted, and back up the store. The chart's default rolling update would
     otherwise start the new version beside the previous one.
  3. Run a `migration.mode=dry-run` upgrade with `replicaCount=0`, which
     lists the plan and its digest, and review the Job's log.
  4. Run a `migration.mode=run` upgrade with `replicaCount=0` and
     `migration.planDigest` set to that digest, which performs the rewrite and
     records it. The chart refuses to render a migration step without
     `replicaCount=0`. Pass a `--timeout` longer than the pass takes, because
     Helm waits 5 minutes for the hook by default.
  5. Run a final upgrade without the migration values, which serves.

  Do not pass `--rollback-on-failure` or `--atomic` to those upgrades, because
  a rollback reinstalls the previous binary over rewritten rows. A GitOps
  controller such as Argo CD runs the same steps as value commits.

  **Upgrade the docker-compose evaluation stack.** The stack's registry runs
  with `PODIUM_SIGN: "none"` over Postgres, so it takes the reviewed
  `sign-stored-rows` pass with signing off before the upgraded registry starts.
  The service environment carries `PODIUM_SIGN: "none"`, so the command needs
  no other setting.

  1. Stop the registry with `docker compose stop registry`, and back up the
     store.
  2. Update the checkout to this release, and rebuild the image with
     `docker compose build registry`. An image built from a v0.4.0 checkout
     ignores the `sign-stored-rows` argument and starts a v0.4.0 registry
     that never exits.
  3. Run `docker compose run --rm registry sign-stored-rows --dry-run`, and
     review its report.
  4. Run
     `docker compose run --rm registry sign-stored-rows --plan-digest=<digest>`
     with the `sha256:` value on the dry run's last line.
  5. Start the stack with `docker compose up -d`.

  **Roll the consumers.**

  1. Roll consumers to the new binary after the registry serves on it, inside
     the same maintenance window, because a consumer on the previous binary
     fails its loads against the upgraded registry.
  2. Clear each consumer's cache, as "Clearing each consumer's cache" below
     states.
  3. Set `PODIUM_SIGNATURE_VERIFY_KEY` to the registry's public key on every
     consumer that is not on the standalone registry's machine. Without it,
     `podium-mcp` refuses to start and server-source `podium sync` exits with
     status 2, as the entry "The registry signs at ingest by default, and
     `podium-mcp` verifies every load" below states, and a Python or
     TypeScript SDK client verifies no delivery signature. A
     consumer of a registry running with `PODIUM_SIGN=none` sets
     `PODIUM_VERIFY_SIGNATURES=never` instead.
  4. Remove `PODIUM_SIGNATURE_KEY_ID`, the `medium-and-above` value of
     `PODIUM_VERIFY_SIGNATURES` or `defaults.verify_signatures`, and
     `PODIUM_PREFETCH` with the `prefetch` configuration key, as the `Removed`
     entries state.
  5. On a machine where a v0.4.0 standalone registry ran, remove
     `defaults.verify_signatures: never` from `~/.podium/sync.yaml` unless the
     registry runs with `PODIUM_SIGN=none`. v0.4.0's bootstrap wrote that
     line, and no start of this release removes it, so such a consumer
     otherwise verifies no delivery signature.

  **Return to the previous binary.** Restore the backup the upgrade takes,
  revert the registry and every consumer together, and clear each reverted
  consumer's cache. Remove `PODIUM_SIGN=none` from the registry's
  configuration, because v0.4.0 refuses that value with
  `config.invalid_sign_mode`; signing is off by default in v0.4.0. On the
  docker-compose stack, revert the checkout together with the image. On a Helm chart deployment, the "Rollback" section of
  `docs/deployment/clustered.md` gives the procedure.

  **What the rewrite does.** Where the store is the SQLite store in the key
  file's directory, the first start performs the rewrite. For every other
  store, the reviewed `sign-stored-rows` pass performs it before the start; it
  re-signs each row it rewrites where signing is on, and it leaves an unsigned
  row unsigned unless the reviewed run attested it under `--include-unsigned`.
  The rewrite appends one `artifact.signed` event per signed row to the audit
  sink, with the manifest-declared redaction ingest applies. It leaves the
  tenant's dependency rows, layer configs, admin grants, and tenants untouched,
  and it re-ingests nothing. A `podium layer reingest` is neither required nor
  sufficient, because a reingest reaches only the version each artifact
  directory currently declares. A registry that turns signing on after the
  rewrite signs no row it already stores on any later start, and a signing
  registry refuses each row stored unsigned to every reader with
  `materialize.signature_missing` until a reviewed `sign-stored-rows` pass with
  `--include-unsigned` signs it or a new version of the artifact is ingested.

  **Start refusals.** A start can be refused in place of the rewrite. Three
  refusals name `PODIUM_SIGN_KEY_PATH` as the setting to fix, and the message
  says which it is.

  - The key-persistence refusal says that the registry signing key would be
    generated under the process's home, outside the directory that holds the
    store. It fires when signing is on, the store is Postgres or a SQLite file
    outside `~/.podium/standalone/`, and `PODIUM_SIGN_KEY_PATH` is unset,
    whether or not the store holds a signed row. Set `PODIUM_SIGN_KEY_PATH` to
    a file on the store's persistent storage, or set `PODIUM_SIGN=none`. With
    `PODIUM_SIGN=none`, a store other than the SQLite store beside the default
    key that holds rows and no completion record then meets the
    unmigrated-store refusal.
  - A refusal saying that stored rows carry a signature and need their content
    hash rewritten while no signer is configured means that the store holds
    signed rows. It comes from a start only over the SQLite store in the key
    file's directory, and otherwise from `sign-stored-rows` and its dry run.
    Remove `PODIUM_SIGN=none` and point `PODIUM_SIGN_KEY_PATH` at the key that
    signed them.
  - A refusal saying that `PODIUM_SIGN_KEY_PATH` names no file means that the
    store holds signed rows and the start would generate a key. Point the
    variable at the key that signed them. The Helm chart mounts the key from
    the Secret `signing.secretName` names, so on a chart deployment this
    refusal means the Secret does not hold that key under `signing.key`. Where
    no copy of the key survives, no start configuration clears the refusal
    against the deployment's own store. Write a persistent key file first with
    `podium admin signing-key generate --key-file <path>`. Where the store is
    the SQLite store in the key file's directory, start the deployment with
    `PODIUM_SIGN_KEY_PATH` naming that file. Over any other store, run the
    reviewed `sign-stored-rows` pass with `PODIUM_SIGN_KEY_PATH` naming that
    file before the start.

  The unmigrated-store refusal is the start rule above, and it names
  `sign-stored-rows`. When the key-persistence refusal, or the refusal for a
  signing key that did not exist before the start, also applies, the start
  reports that refusal first. The message names the store, one stored row, and
  the key location. Repair it with the reviewed `sign-stored-rows` pass, then
  start the registry. With signing on, the run repeats the dry run's
  `--include-unsigned` setting, and where no file exists at the key location,
  `podium admin signing-key generate --key-file <path>` creates it before the
  dry run, because neither the refused start nor `sign-stored-rows` generates a
  key. With signing off, both commands run with `PODIUM_SIGN=none` in their
  environment.

  A start over any store other than the SQLite store in the key file's
  directory, including an empty one, is also refused before it ingests
  anything when the rewrite leaves no completion record: its listener did not
  bind, a row held the record back, or the record write failed. The start
  stores no manifest row. Where the listener did not bind, the start reports
  the bind error (`serve: bind <addr>: <err>`); in the other two cases its
  message tells the operator to read the `rehash:` lines. Over an empty store, fix the cause and start again. Over a
  store with a held row, the next start meets the unmigrated-store refusal,
  and the reviewed `sign-stored-rows` pass records completion.

  **Summary line and untouched rows.** Where the store is the SQLite store in
  the key file's directory, the first start logs the rewrite's summary line;
  for any other store, the `sign-stored-rows` run writes it to stdout, which
  on a Helm chart deployment is the migrate Job's log. It carries the counts of rows
  rewritten, rows already migrated, and rows left untouched by class, and the
  rewrite logs one line per untouched row naming that row and its class.

  Rows the summary names as untouched keep their stored hash, and the
  registry's stored-row admission refuses each such row before any
  consumer check runs, to every reader, the SDKs and `podium sync` included,
  whatever the consumer's policy. The code and the repair depend on the row's
  class.

  - Every `unreproducible` row, and a `signature_unverified` row still at the
    previous release's digest, is refused with
    `materialize.content_hash_mismatch`.
  - An `unreproducible` row is repaired by publishing a new version of the
    artifact, because the record of the rewrite is set and no later rewrite
    examines it again.
  - A `signature_unverified` row at the framed digest is refused on a signing
    registry with `materialize.signature_invalid`. A `signature_unverified`
    row whose signing key is gone is repaired by listing that key's public
    half on a `verify:` line of the key file, restarting the registry, and
    running `sign-stored-rows`, which moves the row to the new digest and
    re-signs it. Where no copy of that public half survives, publish a new
    version of the artifact.
  - A `body_missing` row is refused with `materialize.content_hash_mismatch`
    and repaired by publishing a new version of the artifact.
  - A `body_unavailable` row is refused with `registry.unavailable` while an
    object read fails or times out. It is repaired by making the object
    readable and raising `PODIUM_MIGRATION_OBJECT_READ_TIMEOUT` where the read
    timed out. The rewrite left its record unset, so it runs again: at the next
    start where the store is the SQLite store in the key file's directory, and
    otherwise through the reviewed `sign-stored-rows` pass.
  - A row the wrong-root guard reclassified as `body_unavailable`, and every
    object-held row while the object store reports its body absent, are
    refused with `materialize.content_hash_mismatch`. Point the object store
    at the right root or bucket. That class holds the record of the rewrite
    back, so the rewrite runs again: at the next restart where the store is
    the SQLite store in the key file's directory, and otherwise through the
    reviewed `sign-stored-rows` pass.
  - A row stored unsigned is refused on a signing registry with
    `materialize.signature_missing`, which a reviewed `sign-stored-rows` pass
    with `--include-unsigned` repairs.

  Where a `rehash:` line reports that no object-storage read returned a body, or
  reports rows that hold the record of the rewrite back, that record stays
  unset and the rewrite runs over those rows again, as the start rule states.
  Where the summary reports every signed row as `signature_unverified` because
  the configured key is a different key from the one that signed those rows,
  restore the backup the upgrade takes and start again with the key that
  signed them, where the store is the SQLite store in the key file's
  directory. Over any other store, run the reviewed `sign-stored-rows` pass
  under that key against the restored store before its start.

  **Repairs on a Helm chart deployment.** The rewrite runs in the migrate Job
  rather than at a start, in either signing mode. Correct the values or the
  referenced Secrets and rerun the dry-run and run steps of
  `docs/deployment/clustered.md`. Raise `config.migrationObjectReadTimeout`
  when the object store reports itself healthy and a rerun dry run still lists
  `class=body_unavailable` rows. A run refused with exit status 3, such as one
  whose object-store reads failed after a clean dry run, wrote nothing and is
  repaired by rerunning the dry-run and run steps. After a backup restore,
  hold the Deployment at zero replicas and rerun steps 3 to 5.

  **Migrating with `podium admin migrate-to-standard`.** The command copies rows
  as the source stores them and clears the target store's record of the
  rewrite, so the rewrite runs again over the copied rows under the signing
  key that signed the source's rows: at the target's next start where the
  target is the SQLite store in the key file's directory, and otherwise
  through the reviewed `sign-stored-rows` pass against the target store, as
  the start rule states. No registry process runs on the target store while
  the command runs, so a target registry that is already running, such as one
  installed ahead of the migration, is stopped before the command's first run.
  The target registry is started, or restarted, only after a run of the
  command that exits 0. Recreate the target store empty before the command
  runs again when a run failed with the immutability error at a copied row, or
  when a registry started on the target store, or the source registry started
  on the new version, at any point after the command's first run against it
  began. On a Helm chart deployment, run the command before any chart release
  serves the target store, install or upgrade at zero replicas with
  `migration.previousImage`, and run the target's rewrite in the migrate Job,
  as the "Migration from single node" section of
  `docs/deployment/clustered.md` states.

  **Why the consumers roll with the registry.** The registry's stored-row
  admission refuses a row the rewrite has not rewritten to every
  reader, whatever binary the reader runs. For a registry-served load, an
  upgraded `podium-mcp` recomputes no content hash: it checks the delivery record the registry serves,
  and only a filesystem-source `podium sync` recomputes the content hash. A
  consumer still on the previous binary, against the upgraded registry,
  receives neither `signature` nor `raw_frontmatter`, so it fails every load
  of a rewritten row with `materialize.content_hash_mismatch`, or earlier with
  its signature refusal wherever its policy requires a signature. Loads fail
  for the consumers that have not yet rolled, between the registry's first
  start on the new binary and the last consumer rolling. A reverted consumer
  refuses each cached bucket the new binary wrote with
  `materialize.content_hash_mismatch`, or earlier with
  `materialize.signature_invalid` wherever its policy requires a signature,
  because the new binary's buckets carry no bucket-level `signature` side file
  and the previous binary checks the signature before the content hash.

  **Clearing each consumer's cache.** The caches do not repair themselves, and
  the clear applies on every binary change in either direction, on the upgrade
  and on a return to the previous binary. On an upgraded consumer a
  pre-upgrade bucket carries no per-ID delivery side files and is a cache
  miss, so no unverified record is served from it: `offline-first` and a
  reachable `always-revalidate` fetch the artifact live, `offline-only` returns
  its offline cache-miss error, and the degraded-network fallback
  surfaces `network.registry_unreachable`. The clear removes the pre-upgrade
  `raw_frontmatter` side files, which hold the IDs of parent artifacts, and the
  pre-upgrade `id@<semver>` resolution pins, which the resolution index
  keeps across a binary change and never expires. The cache directory is
  `$PODIUM_CACHE_DIR` when that variable is set and `~/.podium/cache` when it
  is not. Remove that directory wholesale, or run `podium cache prune --days 0`
  together with `rm -rf <cache dir>/.resolutions`, because prune resolves the
  same default but is age-based and skips the resolution index. Object storage
  is keyed per blob and is unaffected. A `podium sync` rewrites the
  `content_hash` of every entry in its lock file on its first run against the
  new registry. That run reports a target as changed only when the bytes of its
  materialized files change, so a `skip_if_no_changes` command is otherwise
  skipped.

  **Workspace overlays.** A workspace overlay now serves the canonical
  hash over its whole package, so an overlay skill's `content_hash` moves when
  its `SKILL.md` or one of its bundled resources changes.
- **The Helm chart's strategy rendering**: the Deployment renders
  `strategy.rollingUpdate.maxSurge` and `strategy.rollingUpdate.maxUnavailable`
  explicitly under `RollingUpdate`, 25% each by default, and omits
  `rollingUpdate` under `Recreate`, so a release installed with server-side
  apply can switch to `Recreate`. The registry pod's selector labels take
  precedence over a `podLabels` entry with the same key, which previously
  rendered a duplicate key.
- **`load_artifact` serves a delivery attestation, and the response fields
  change**: the `load_artifact` response and each
  `artifacts:batchLoad` item carry `delivery_hash`, a digest over the record the
  registry served, which for an artifact that declares `extends:` is the merged
  record, `delivery_signature`, the registry's signature over it, minted per
  response with the registry-managed key, and `artifact_revision`, the time the
  registry stored the served version. `delivery_hash` covers
  `artifact_revision`, and the entity tag does not include it. The
  `load_artifact` response also carries `extends_pin`, the parent pin the child
  resolved at ingest, present only when the caller can see the parent record.
  The response no longer carries `raw_frontmatter`, `manifest_merged`, or
  `signature`, and a merged manifest above the inline cutoff is served through
  `manifest_body_url` like any other.
  A client that read any of the removed fields reads the new ones:
  `podium-mcp`, server-source `podium sync`, and the Python and TypeScript
  SDKs recompute `delivery_hash` on every registry-served load, independent of
  `PODIUM_VERIFY_SIGNATURES` and of sensitivity, and fail a mismatch with
  `materialize.content_hash_mismatch` before they apply their signature policy
  to `delivery_signature`. Each `ok` `artifacts:batchLoad` item also carries
  `sensitivity`, absent when the artifact declares none, so a client rebuilds
  the item's delivery record from the item alone, and the SDKs return a batch
  item that fails the check with `status: "error"` while the other items load.
  `podium-mcp` now reports a fetched body that fails the fetched-body check,
  which it reported as `materialize.fetch_failed`, and a `resources_base64`
  value that is not canonical base64, which it reported as
  `materialize.invalid_base64`, as `materialize.content_hash_mismatch`.
  Server-source `podium sync` and the SDKs frame `artifact_revision` into the
  record they verify and do not compare it with an earlier value, so
  `materialize.stale_resolution` remains a `podium-mcp` refusal. The Python SDK
  reads a `large_resources` link's URL from its `presigned_url` key alone, so a
  caller-built `LoadedArtifact` link keyed `url`, or given as a bare string,
  raises `MaterializeError`. `podium verify <artifact>` verifies the delivery pair,
  and with `--signature` it verifies that envelope over the content hash. The
  `load_artifact` entity tag folds in the `extends_pin` value the caller is
  served. A captured record still verifies when it is replayed, and
  `podium-mcp` refuses a replayed record that answers a `latest` resolution
  when its artifact revision is below the mark.

  Operator actions: roll the registry and the consumers together, as the
  content-hash entry above states, because a consumer on the previous binary
  refuses every load from the upgraded registry. Configure each consumer that
  is not on a standalone registry's machine with the registry's public key in
  `PODIUM_SIGNATURE_VERIFY_KEY`, and leave `PODIUM_SIGNATURE_PROVIDER` at its
  `registry-managed` default, because the delivery signature is a
  registry-managed envelope whatever key model signed the artifact at ingest;
  `podium-mcp` refuses to start under `sigstore-keyless` with `config.invalid`.
  A registry running with `PODIUM_SIGN=none` serves each delivery record
  unsigned. A registry process signs under a rotated key from its next response
  onward; rotate the key as the "Rotating the signing key" procedure in
  `docs/deployment/operator-guide.md` states, which adds the new key to each
  consumer's set before the registry signs under it.
- **`PODIUM_SIGNATURE_VERIFY_KEY` takes a verification key set**: the variable takes one base64 Ed25519 public key or a comma-separated
  list of them, and `podium-mcp` and `podium verify` accept a delivery
  signature that verifies under any key of the set. When the variable is unset
  they read the key file's `public:` line and every `verify:` line. An entry
  that is empty or does not decode fails `podium verify`, and under a policy
  above `never` refuses the `podium-mcp` start, with
  `config.signature_provider_unavailable`, naming the variable.
- **Every registry-managed envelope carries a `key_id`**: the
  lowercase hex of the first 8 bytes of the SHA-256 digest of the signing
  public key, including an envelope `podium sign` mints. A verifier tries the
  named key first and then every other key of its set, and the `key_id` never
  on its own refuses an envelope a trusted key verifies.
- **`podium-mcp` recovers a cached delivery signature a rotation retired**: a cached record whose delivery signature fails under
  the consumer's current key set is a cache miss in `always-revalidate` and
  `offline-first`, on the revalidation match, the 304 response, the
  `offline-first` cache hit, and the degraded-network fallback. The bridge
  refetches the artifact and replaces the cached record, and when the registry
  is unreachable the load returns the cache-miss outcome for the mode and never
  delivers the failing record. An `offline-only` consumer refuses such a record
  with `materialize.signature_invalid`, so it keeps the retired key in its set,
  or clears and refills its cache in another mode, before the key leaves the
  set.
- **Hidden parents are withheld on more read surfaces**:
  `GET /v1/dependents` returns an edge only when the caller can see both of its
  endpoints, testing the parent record an `extends` edge pinned, and answers
  `200 {"edges":[]}` for a target the caller cannot see. A search result for a
  child carries no `frontmatter` block when that block still names an ancestor
  in the child's pinned chain or when the chain cannot be resolved. The
  cross-layer collision rejection names the artifact and the `extends:` remedy
  and no longer names the layer that already contributes the ID. The web UI
  draws the extends rail from the served `extends_pin`.
- **The registry signs at ingest by default, and `podium-mcp` verifies every
  load**: `PODIUM_SIGN` defaults to
  `registry-key`, and `PODIUM_SIGN=none` or `--sign none` turns ingest signing
  off. `PODIUM_SIGNATURE_PROVIDER` defaults to `registry-managed` and
  `PODIUM_VERIFY_SIGNATURES` to `always`. `podium-mcp` resolves its
  verification key set once at start, from `PODIUM_SIGNATURE_VERIFY_KEY`, one
  key or a comma-separated list, or, when that variable is unset, from the
  `public:` line and every `verify:` line of the registry key file at
  `PODIUM_SIGN_KEY_PATH` (default `~/.podium/standalone/registry-signing.key`),
  and refuses to start with `config.signature_provider_unavailable` when a
  policy above `never` resolves none. A standalone consumer on the registry's
  machine resolves the registry's own key file. A consumer of any other
  deployment sets `PODIUM_SIGNATURE_VERIFY_KEY` to the registry's public key,
  which `docs/deployment/clustered.md` shows how to extract, and a consumer of
  a registry with `PODIUM_SIGN=none` sets `PODIUM_VERIFY_SIGNATURES=never`.
  `podium verify` resolves the verification key set the same way, and
  `podium sign` takes the key file's `private:` line. Roll the registry before
  the consumers, in the window the upgrade note above states, because an
  upgraded consumer refuses every response that carries no `delivery_hash`,
  and a registry on the previous release serves none. On a signing registry,
  the stored-row admission refuses every row stored unsigned to every reader,
  so the rows are signed before the registry serves. The first start signs
  them for the SQLite store in the key file's directory. For every other store, the
  pre-start `podium-server sign-stored-rows --dry-run --include-unsigned`
  review, followed by a run with `--include-unsigned --plan-digest=<digest>`,
  signs them, as the upgrade note states, and a start over any such store that
  holds rows is refused in either signing mode until that run records
  completion. A registry with signing on and no `PODIUM_SIGN_KEY_PATH` refuses to start unless its
  store is the SQLite store beside the default key. The Helm chart requires
  `signing.secretName` naming a Secret that holds the key file, unless
  `signing.mode=none`, and `docker-compose.yml` pins `PODIUM_SIGN: "none"`.
  The standalone bootstrap no longer writes `defaults.verify_signatures: never`
  into `~/.podium/sync.yaml`, and no start removes that line from a machine an
  earlier release wrote it on. Such a machine keeps verifying no delivery
  signature, also when it is later pointed at another registry, until the line
  is removed;
  `podium-mcp` announces a `never` that a `sync.yaml` file supplied with a
  startup line naming the file. `defaults.verify_signatures` resolves across
  the `sync.yaml` scopes, and `podium config show` reports it.
  Server-source `podium sync` resolves its policy and verification key set by
  the `podium-mcp` rules and defaults and reads no `PODIUM_SIGNATURE_PROVIDER`,
  so a sync against a remote registry with no key material exits with status 2
  and `config.signature_provider_unavailable`, and a keyed sync against a
  registry that serves no `delivery_signature` fails with
  `materialize.signature_missing`. A standalone sync on the registry's machine
  resolves the registry's key file with no setup. The Python SDK takes the
  `verify_signatures` and `verify_keys` arguments, and the TypeScript SDK takes
  the `verifySignatures` and `verifyKeys` options. Each SDK defaults to
  `always` only when a verification key is configured, and otherwise to
  `never`. The Python SDK verifies signatures through the `podium-sdk[verify]`
  extra, which installs `cryptography`. Roll the registry before its SDK
  consumers, because a registry on the previous release serves no batch
  `sensitivity`, and a batch item for an artifact that declares one then fails
  with `materialize.content_hash_mismatch`.
- **The registry admits each stored row before it serves the row's content**: a full `load_artifact` and each `artifacts:batchLoad` item recompute
  the row's content hash, check each bundled resource's stored hash and size
  against its bytes, and, on a signing registry, verify the stored signature,
  for every row of the artifact's `extends:` chain. A row that fails is refused
  to every reader, `podium sync` and the SDKs included, with
  `materialize.content_hash_mismatch`, `materialize.signature_invalid`, or
  `materialize.signature_missing`, so on a signing registry a row altered in
  the store is refused whatever the consumer's policy. A refused
  `load_artifact` is returned as HTTP 500, and a refused `artifacts:batchLoad`
  item as an error envelope inside the 200 batch response. Each refusal is not
  retryable and carries a `suggested_action` naming the operator's repair.
  Turning signing on after the upgrade makes every row stored unsigned
  unloadable until a `sign-stored-rows --include-unsigned --dry-run` review
  and a `--include-unsigned --plan-digest=<digest>` run sign it, or a new
  version of it is ingested. During an object-storage outage a full load is
  refused with `registry.unavailable` when any row of the artifact's
  `extends:` chain, parents included, holds an object-held body, while a HEAD
  revalidation and a matching conditional GET still answer from the stored
  content hash.
- **`artifacts:batchLoad` returns small resources inline**: on a
  deployment with an object store, an item carries each bundled resource at or
  below the 256 KB inline cutoff in the reference's `inline` field,
  base64-encoded with `inline_base64` when it is binary, where it carried a
  `presigned_url`. A client that reads only `presigned_url` must read `inline`
  as well. The Python and TypeScript SDKs already do.
- **`replaced_by` on every load**: on a SQLite or Postgres store,
  `load_artifact` and each `artifacts:batchLoad` item return an artifact's
  declared `replaced_by` whether or not the artifact is deprecated, where they
  returned it only for a deprecated artifact, which matches the in-memory
  store.
- `podium layer reingest` reports the ingest outcome in its exit status. It
  exits 1 when the cycle dropped at least one artifact, which covers a
  same-version content conflict, a lint failure, and a rejection such as the
  public-mode sensitivity floor or a cross-layer collision, and it exits 0
  otherwise. On a cycle the registry answers 200, each conflicted and each
  rejected artifact is printed on standard error with its identifier, its error
  code, and its reason, including on a cycle that accepted nothing, where the
  command previously printed the response body to standard output and exited 0.
  A lint drop is reported as the number of diagnostics the cycle raised, and
  `podium lint` against the source names the artifacts behind them. A
  non-blocking advisory and a failed embedding call are reported without
  changing the exit status. A pipeline that gates on this command's exit status
  will now fail a reingest that lost work; pre-1.0, no flag restores the
  previous behavior.
- Under the `trusted-headers` identity provider, a layer's `groups:` filter is
  satisfied by the `X-Podium-User-Groups` value alone. The registry no longer
  expands a `groups:` filter against the directory pushed to the SCIM receiver
  under that provider. This is backward-incompatible and lands in a MINOR bump,
  which the pre-1.0 policy permits: a caller whose access rested on a
  SCIM-pushed membership loses it, and the operator provisions that membership
  at the gateway or moves the deployment to `oidc-jwt`.
- When the SCIM receiver is mounted, which `PODIUM_SCIM_TOKENS` controls, the
  registry reports the configuration at startup with the line
  `SCIM group expansion in layer visibility: <bool> (identity provider "<name>")`.
  A registry that mounts no receiver writes no such line.
- `GET /v1/admin/show-effective` reports
  `user matches layer.groups through the SCIM directory` for a layer admitted
  through the SCIM-pushed directory, which is distinct from
  `user matches layer.users or layer.groups` for one admitted on the caller's
  own group claim.
- The SCIM receiver keeps its mount on every identity provider. Setting
  `PODIUM_SCIM_TOKENS` mounts the endpoint, and the receiver accepts, persists,
  and serves pushes as before.
- A non-empty `PODIUM_IDP_GROUP_MAPPING` that does not resolve to a group
  mapping table fails startup with `config.invalid_idp_group_mapping`, under
  every identity provider. This covers a value carrying an entry without a `=`
  or with an empty name on either side, and a value of separators or whitespace
  alone. The registry previously logged the parse failure, dropped the whole
  table, and started, so every group claim value reached layer visibility
  unmapped. A deployment whose setting carries a typo now refuses to start where
  it previously started with no mapping, which is backward-incompatible and
  lands in a MINOR bump. An unset or empty value still configures no table and
  startup proceeds. Pre-1.0, no flag, environment variable, or configuration key
  restores the previous behavior.
- **Filesystem-source `podium sync` applies the collision rule**: when two registry layer directories contribute the same
  artifact ID and the higher-precedence copy declares no `extends:` on that ID,
  sync drops the higher-precedence copy and materializes the lower-precedence
  one. That is the copy `podium serve --standalone --layer-path` serves on the
  same directory. Sync prints `rejected: <id> (ingest.collision): <reason>` on
  standard error for each dropped artifact, materializes every other artifact,
  writes the lock file without the dropped artifact, and exits 1. `--dry-run`
  reports the drop and exits 1. A `--config` target that dropped an artifact
  counts as a failed target, including a `kind: workspace` target under
  `--check`. `podium sync --watch` exits 1 on interrupt when any cycle it
  reported dropped an artifact, and `podium sync override` reports the drops of
  its re-materialization and exits 1. A sync that previously kept the
  higher-precedence copy and exited 0 now keeps the lower-precedence copy and
  exits 1. To keep overriding the lower copy, declare `extends: <id>` on the
  higher copy. A server-source `podium sync` and the workspace overlay are
  unchanged. This is a backward-incompatible change and lands in a MINOR bump.
  No flag restores the previous behavior.
- **SCIM store refusal**: a non-empty `PODIUM_SCIM_STORE_PATH`
  that the registry cannot read for a reason other than the file's absence, a
  non-empty file that does not parse as the directory document, a parent
  directory the registry cannot create, and a parent directory in which it
  cannot create a file each refuse startup with `config.scim_store_unavailable`.
  The refusal applies under every identity provider and whether or not
  `PODIUM_SCIM_TOKENS` mounts the receiver. A missing file and an empty file
  still load as an empty directory. Previously a read or parse failure logged
  `warning: SCIM persistence disabled` and kept the directory in memory, and an
  unwritable directory surfaced only on the first push. In both cases pushed
  records were lost on restart.
- **Audit anchor key refusals**: with
  `PODIUM_AUDIT_ANCHOR_INTERVAL_SECONDS` above 0 and a file audit sink, an
  anchor key file that cannot be read, parsed, or generated refuses startup with
  `config.audit_anchor_key_unavailable`. Previously it logged a warning and the
  registry ran unanchored. While registry signing is on (`PODIUM_SIGN` or
  `podium serve --sign` resolves to `registry-key`), an anchor public key equal
  to the registry signing key or one of its `verify:` keys refuses startup with
  `config.audit_anchor_key_shared`, which names the `key_id`. Previously that
  configuration started with no warning. With the interval at 0, the registry
  does not read the anchor key.
- **Audit sink refusal while anchoring**: with
  `PODIUM_AUDIT_ANCHOR_INTERVAL_SECONDS` above 0, a file `PODIUM_AUDIT_LOG_PATH`
  that the registry cannot open refuses startup with
  `config.audit_sink_unavailable`. Previously the registry logged
  `warning: audit sink disabled` and ran with no audit sink and no anchoring. An
  `http(s)` value still disables anchoring with a warning, and with the interval
  at 0 an unopenable file sink is still logged and the registry starts. The
  warning text is now `warning: audit sink disabled: <cause>`. A deployment
  carrying one of the configurations this entry, the audit anchor key entry, or
  the SCIM store entry describes stops booting after the upgrade. This is a
  backward-incompatible change and lands in a MINOR bump. No flag, environment
  variable, or configuration key restores the in-memory SCIM fallback or the
  unanchored start.
- **Every harness adapter derives the skill `compatibility` field**: when a skill's `SKILL.md` omits `compatibility`, the Cursor,
  Codex, Gemini, OpenCode, and Pi adapters and the Claude, Codex, Cursor, Pi,
  and Hermes marketplace emitters now derive it from `runtime_requirements` and
  `sandbox_profile`, as the Claude Code adapter already did. An authored value
  is kept unchanged, and the `none` adapter still writes `SKILL.md` unchanged. A
  re-sync or re-publish rewrites the affected `SKILL.md` files. Lock-file
  `content_hash` values do not change, because they hash the authored artifact
  bytes rather than adapter output.
- `ingest.EventEmitter` and `Server.PublishEvent` take a `core.EventScope`
  that names the event's tenant, its layers, the artifact ID or domain path,
  and, on a `layer.config_changed`, the layer's visibility before the change.
  Every caller is updated, and no compatibility form remains.
- **The Sigstore-keyless envelope carries its log proof and a timestamp**: the top-level `log_index` is replaced by a `tlog` object with
  `log_index`, `body`, `hashes`, and `checkpoint`, and a `timestamp` field
  carries an RFC 3161 token. Envelopes from earlier releases are refused.
- **`podium sign --provider sigstore-keyless` uses Rekor v2 and a timestamp
  authority**: `PODIUM_SIGSTORE_FULCIO_URL`,
  `PODIUM_SIGSTORE_REKOR_URL`, and the new `PODIUM_SIGSTORE_TSA_URL` default to
  the Sigstore public-good instances, and a Rekor v1 URL fails the signing.
- **The Sigstore trust root is `trusted_root.json`**:
  `PODIUM_SIGSTORE_TRUSTED_ROOT_FILE` names Sigstore's `trusted_root.json`, and
  its certificate authorities, transparency-log keys, and timestamp authorities
  apply only within their validity windows.
- A tenant quota value of zero for `search_qps`, `materialize_rate`, or
  `audit_volume_per_day` selects the deployment default, where the
  v0.4.0 specification and the `podium admin tenant` flag help described zero
  as no limit. The deployment default comes from `PODIUM_QUOTA_SEARCH_QPS`,
  `PODIUM_QUOTA_MATERIALIZE_RATE`, or `PODIUM_QUOTA_AUDIT_VOLUME_PER_DAY`, so a
  tenant set to 0 is throttled whenever the matching variable is positive. Set
  the tenant value to a negative number to exempt that tenant. A single-tenant
  registry keeps its limits from these variables and does not read its tenant
  record's values for these budgets. On a multi-tenant registry, requests that
  resolve to no tenant share one budget at the deployment defaults.

- On a multi-tenant registry, a tenant's positive `max_user_layers` is now
  enforced ahead of `PODIUM_MAX_USER_LAYERS`, in the same order
  as the search QPS, materialization rate, and audit-volume budgets.
  `PODIUM_MAX_USER_LAYERS` applies to every tenant whose value is zero, and a
  negative tenant value disables the cap. A deployment that relied on the
  variable to override larger tenant values sets those tenants'
  `max_user_layers` to 0, or to the intended cap, with `podium admin tenant
  update`. A single-tenant registry still reads its stored tenant record for
  this cap, unlike the three rate budgets. When that record holds a non-zero
  `max_user_layers`, the record's value now applies ahead of
  `PODIUM_MAX_USER_LAYERS`. `/v1/admin/tenants` is unavailable on a
  single-tenant registry, so the operator cannot change that value there.

### Removed

- **`PODIUM_SIGNATURE_KEY_ID`**: `podium-mcp` and
  `podium verify` no longer read the variable, because the consumer's
  verification key set decides which envelopes it accepts. Remove it from a
  consumer's configuration; a value left in place is ignored.

- **`PODIUM_VERIFY_SIGNATURES=medium-and-above`**: the policy takes
  `never` or `always`, and no value reads an artifact's `sensitivity`. A
  consumer configured with `medium-and-above`, in the environment or in
  `defaults.verify_signatures` in `sync.yaml`, refuses to start with a message
  naming `never` and `always`. Pick `always`, or `never` against a registry
  running with `PODIUM_SIGN=none`, because on a signing registry the stored-row
  admission refuses every row stored unsigned to every reader whatever the
  consumer's policy.

- **The MCP server's startup cache warm-up**: `podium-mcp` no longer
  calls `/v1/artifacts:batchLoad` at startup, and it no longer reads
  `PODIUM_PREFETCH` or the `prefetch` configuration key. Remove both from a
  consumer's configuration; a value left in place is ignored.

- **`DeviceCodeRequired`** from the Python SDK. No code raised it.
  Catch `DeviceCodeError` instead.

- **The `harness` argument of `load_artifacts` and `loadArtifacts`, and the
  `harness` field of `POST /v1/artifacts:batchLoad`**: the registry
  never read the field and runs no harness adapter, so every `ok` item
  already carried the canonical manifest. Remove the argument from calls.
  Python raises `TypeError` when `harness=` is passed. TypeScript rejects
  `harness` in an options object literal at compile time, and `loadArtifacts`
  never sends the key. The registry decodes the request body as it decodes
  every other JSON body, so a `harness` key that an older SDK still sends is
  ignored.

- **`PODIUM_SIGSTORE_TRUST_ROOT_PEM_FILE`**. It is no longer read. Set
  `PODIUM_SIGSTORE_TRUSTED_ROOT_FILE` instead.

- **`podium-mcp` no longer accepts
  `PODIUM_SIGNATURE_PROVIDER=sigstore-keyless`**: the start refuses with
  `config.invalid`, naming `registry-managed`. Every delivery signature is
  registry-managed, so the provider verified no load, and it accepted
  a keyless envelope from any OIDC identity. `podium sign` and `podium verify`
  keep `sigstore-keyless`.
- **`server.WithTenant`**: the `pkg/registry/server` option is
  removed from the library API. The registry resolves the tenant per request
  and per event, so the option has no replacement.

### Documentation

- HTTP API reference: layer tenant selection, the tenant-qualified webhook
  route, tenant-scoped erasure on a multi-tenant registry, the per-tenant `manage_any_layer`
  posture member, and the change-event stream's delivery of public-layer events
  to a caller with no verified subject.
- Deployment pages: the per-tenant layer model, the tenant-qualified webhook
  URL, and the pre-release layer rows left in the default tenant.
- **Embedding-model switch on managed vector backends**: per-row model
  versioning, query-time model filtering, and the stale-row purge apply to the
  collocated stores, pgvector and sqlite-vec. The vector-backends page gives the
  fresh-index procedure for Pinecone, Weaviate, and Qdrant and describes query
  results during the re-embed, and the operator guide links to it.
- The specification's configuration reference gains a row for `PODIUM_IDP_GROUP_MAPPING`, giving its syntax, its
  absence from the config file, the pass-through of a claim value with no entry,
  and the startup failure. The specification's identity section names the variable as the source of the
  `IdpGroupMapping` table and names `config.invalid_idp_group_mapping`.
- The Codex rows of `docs/consuming/configure-your-harness.md` name the artifact
  ID as the key Podium reconciles a `.codex/config.toml` entry by. The hook row
  previously named the native event, which selects the TOML table the entry
  lands in rather than identifying the entry, so a reader could expect two hook
  artifacts on one event to merge into a single entry. Each artifact keeps its
  own marker block, and the `mcp-server` row states the matching consequence for
  a name already present in the file.
- The specification's configuration reference now states the `registry.yaml` lookup. The registry reads the file
  that `PODIUM_CONFIG_FILE` names, and reads `~/.podium/registry.yaml` when the
  variable is unset. `podium serve --config <path>` sets the variable for the
  process. The spec no longer names `/etc/podium/registry.yaml`, which no code
  reads. The CLI reference gains a `PODIUM_CONFIG_FILE` row.
- The specification's layer and versioning sections now state that an `extends:` child picks up a newer parent
  when it is published at a new `version:`, and that a re-ingest of a stored
  child version's unchanged bytes is idempotent and keeps the stored pin and
  folded fields. This corrects the spec text and changes no behavior.
- The specification's MCP server configuration, the CLI reference, and `docs/authoring/bundled-resources.md` list the
  runtime-gate variables `podium-mcp` reads: `PODIUM_HOST_PYTHON`,
  `PODIUM_HOST_NODE`, `PODIUM_HOST_PACKAGES`,
  `PODIUM_ENFORCE_RUNTIME_REQUIREMENTS`, and
  `PODIUM_IGNORE_RUNTIME_REQUIREMENTS`.
- The specification's configuration reference gains rows for `PODIUM_SCIM_TOKENS` and `PODIUM_SCIM_STORE_PATH` and an
  Audit anchoring table for `PODIUM_AUDIT_LOG_PATH`,
  `PODIUM_AUDIT_ANCHOR_INTERVAL_SECONDS`, and `PODIUM_AUDIT_SIGNING_KEY_PATH`.
  The specification states how the SCIM receiver is mounted and persisted, and
  specifies local chain-head anchoring and the key-separation rule.
  `docs/reference/cli.md` and `docs/reference/error-codes.md` list the variables
  and the new codes.
- The specification's `sync.yaml` section defines the variables Podium injects into a `kind: workspace` target's
  workflow: `$PODIUM_WORKDIR`, the absolute target directory;
  `$PODIUM_TARGET_ID`, the target entry's `id`; and `$PODIUM_REGISTRY`, the
  registry source. The `publish` phase also receives `$PODIUM_CHANGED`, and
  each `on_error` list receives the variables of its phase. A workspace
  workflow runs no command under `--dry-run` or `--check`. The specification's publishing section and
  `docs/consuming/publishing.md` describe `$PODIUM_REGISTRY` as a URL or a
  filesystem path. The variable names and phases are unchanged; the Fixed entry
  above records the registry-source precedence change.
- The specification names the flagless `podium admin reembed` as the full re-embed pass, in
  place of an `--all` flag the CLI never had.
- The specification states the change-event stream visibility rule, and its
  layer, layer API, and watch sections point to it. Its webhook section states that the receiver fan-out applies no layer
  visibility filter and that, within the event's tenant, a receiver's event
  filter is the only narrowing applied to it. `docs/consuming/configure-your-harness.md` no longer states
  that the stream applies no per-caller filtering, and
  `docs/reference/http-api.md` describes the filtered stream and the receiver
  delivery scope.
- The specification's quota section states which tenant each search, load, and audit event is charged to,
  how unrouted requests are charged, and how a tenant value relates to the
  deployment default. The specification's configuration reference documents `PODIUM_QUOTA_SEARCH_QPS`,
  `PODIUM_QUOTA_MATERIALIZE_RATE`, and `PODIUM_QUOTA_AUDIT_VOLUME_PER_DAY`.
  `docs/reference/http-api.md`, `docs/reference/cli.md` (the `podium quota`
  description, the `podium admin tenant` flag table, and the
  environment-variable table), `docs/reference/error-codes.md`, and
  `docs/deployment/clustered.md` follow, and the `podium admin tenant` flag help
  in `cmd/podium/admin_tenant.go` states the same zero and negative rule.

- The specification's bulk-load section states how each bulk-load item is charged and reported, its quota section names
  the bulk load as a materialization charge site and states the user-layer cap
  order, and its configuration reference documents `PODIUM_MAX_USER_LAYERS` and states in the
  `PODIUM_QUOTA_MATERIALIZE_RATE` row that an over-limit bulk-load item is
  reported inside the batch's 200 response. `docs/reference/http-api.md`,
  `docs/consuming/custom-via-sdk.md`, `docs/reference/error-codes.md`,
  `docs/reference/cli.md` (the `--max-user-layers` row, the
  `PODIUM_QUOTA_MATERIALIZE_RATE` environment row, and the new
  `PODIUM_MAX_USER_LAYERS` environment row), and `docs/deployment/clustered.md`
  follow, and the `podium admin tenant` flag help states the cap's zero and
  negative rule.
- The specification states the delivery verification procedure every consumer follows,
  from the JSON rule and the exact-name members through canonical base64, the
  byte-compared resource paths, the record framing, and the fetched-body check,
  and it states the registry-managed envelope format.
  `docs/reference/http-api.md` gains a "Verifying a response" section with the
  procedure and the envelope format, `docs/reference/cli.md` describes the
  delivery check in server-source `podium sync`, and
  `docs/consuming/custom-via-sdk.md` gains a "Delivery verification" section
  for the SDKs.

## [0.4.0] - 2026-09-05

This release tightens authorization on the layer surface and fixes the
control-plane JSON field names. Registering a layer that names a filesystem path
on the registry host now requires the tenant administrator role, ingest is
confined to the directory a layer's path resolves to, and `GET /v1/layers`
reports only what the calling identity may read. A patch that asserts an owner
or a visibility field is now applied or refused rather than silently discarded,
and an admin-defined layer's visibility can be narrowed as well as widened. The
control-plane records that reached the wire under their Go field names now carry
the snake_case names the specification fixes. The bundled web UI is replaced by
an application covering the domain browser, search, the artifact viewer, and the
layer panel, and the registry acts as the OAuth client for a browser sign-in
flow. Runtime signing keys are read from operator configuration rather than
registered over HTTP, which closes a path to identity forgery.

Several of these are backward-incompatible and land in this MINOR bump, which
the pre-1.0 policy permits. A client reading a layer, receiver, quota, or admin
response by its Go field name must be updated, a reverse-proxy rule or bookmark
naming the web UI's `/ui/` path must be changed to `/app/`, a deployment running
`injected-session-token` must write its runtime keys to
`PODIUM_RUNTIME_KEYS_PATH` before the registry will start, and a deployment
where a non-administrator registers `local` layers must grant those callers the
tenant administrator role or move the layers to a network Git source. A
`values.yaml` for the Helm chart must be updated for the renamed and removed
keys named below.

### Added

- **Web UI and browser sign-in**: a registry started with `--web-ui` serves an application covering the domain browser, search with the type, scope, and tag filters, the artifact viewer with the manifest body rendered as markdown and its merged frontmatter as a property table, and the layer panel with register, edit, reorder, reingest, unregister, and restore. It replaces the read-only page the flag mounted before, which covered the domain browser and a raw-text artifact view. The registry is the OAuth client for the browser: `GET /v1/ui/auth/sign-in` starts the authorization-code flow, `GET /v1/ui/auth/callback` performs the exchange server-side and returns the identity provider's token in an `HttpOnly` `__Host-podium_session` cookie, `GET /v1/ui/auth/sign-out` clears it, and `GET /v1/ui/session` reports the signed-in caller's posture. The cookie is a second accepted location for the `oidc-jwt` bearer credential, so the flow adds no credential kind and the registry stores no session state. A deployment that configures an identity provider registers its `/v1/ui/auth/callback` URL as a redirect URI with that provider. The error codes gain `auth.csrf_invalid` for a callback whose state does not match and `auth.exchange_failed` for a code exchange the provider refuses. Writes on `/v1/layers` require the caller to own the target layer or to hold the admin role, where any authenticated caller could previously patch, reingest, or unregister another caller's user-defined layer.
- **`git_provider` on a layer**: a layer names the git provider whose signature scheme verifies its inbound webhook deliveries. `POST /v1/layers` and `POST|PUT /v1/layers/update` accept `git_provider` in the request body, and a layer declared in the `registry.yaml` `layers:` block sets it under `source.git.git_provider`, beside the existing `force_push_policy`. The field was assigned nowhere before, so every inbound delivery was verified under GitHub's signature scheme and a GitLab or Bitbucket source could not be configured to deliver at all. A value that names no registered provider, and any value on a `local` source, are refused with `400 registry.invalid_argument` naming the field; an unregistered value in the declared block aborts the boot with an error naming the layer and the value. The declared key is authoritative for a declared layer, because the boot re-seeds every declared entry from the configuration, so a value set over HTTP on such a layer reverts at the next start. An empty value resolves to `github` at the point of use, so a layer stored before this change verifies as it did and no migration is required. No CLI flag sets the field.
- **`layer_capabilities` in the session posture read**: `GET /v1/ui/session` reports an object naming what the requesting caller may do on the layer operations on this deployment. It carries `manage_any_layer`, a boolean reporting whether the deployment's layer endpoints admit this caller on the admin arm, which is the arm that decides a write on a layer the caller does not own and every operation the local-source authorization rule governs. The object and its member are always present, and the member is `false` wherever the deployment determines no capability for the request. A registry started with no identity provider configured, or one started in public mode, admits every caller on that arm and reports the member as `true` there. The value is a snapshot taken when the read was answered, so an operation a client offers on the strength of it can still be refused, and the error envelope the operation's own endpoint returns remains the authority.
- **`email` in the session posture read**: `GET /v1/ui/session` reports the requesting caller's own email as the configured identity provider recorded it. The key is present only where an email resolves and is non-empty, and absent otherwise, and it belongs to the caller that asked and to no other caller. The web UI's account cluster renders that email as the signed-in reader's identity and falls back to the subject where the read carries none, so a deployment whose subject is an opaque provider identifier no longer draws a UUID there. The cluster still appears only where the read reports a subject.
- **Helm chart templates and values** (`deploy/helm/podium`): the chart renders an Ingress from `ingress.enabled` and `ingress.host`, a bundled Postgres StatefulSet and Service from `postgresql.enabled`, and a PersistentVolumeClaim for the filesystem object store from `objects.enabled`. `runtimeKeys.enabled` with `runtimeKeys.secretName` mounts the `PODIUM_RUNTIME_KEYS_PATH` key file for the `injected-session-token` identity provider. The deployment renders the S3 and filesystem object-store settings, `PODIUM_OAUTH_GROUPS_CLAIM`, `PODIUM_IDP_GROUP_MAPPING`, `PODIUM_BOOTSTRAP_ADMINS`, and `PODIUM_DEFAULT_LAYER_VISIBILITY` as environment variables, and accepts `nodeSelector`, `tolerations`, `affinity`, `podAnnotations`, `podLabels`, `extraEnv`, `service.annotations`, and a `RollingUpdate` strategy. `config.publicMode` and `config.allowPublicBind` travel together, because the chart renders a `0.0.0.0` bind for the kubelet probes and public mode refuses a non-loopback bind on its own.

### Changed

- **Runtime signing keys come from operator configuration**: `POST` and `GET /v1/admin/runtime` are removed and answer `404`. That endpoint registered a token-verification signing key under no authorization at all, and under `injected-session-token` the same key store backed the verifier, so an unauthenticated caller could install a key and then mint a token for any identity, a tenant administrator included. The registry reads its runtime public keys at startup from the file named by `PODIUM_RUNTIME_KEYS_PATH`. Under `injected-session-token` a path that is missing, unreadable, or carries no key aborts the boot with `config.runtime_keys_unavailable`. `podium admin runtime register` writes that file and requires `--keys-file`, and it calls no registry. `podium admin runtime list` is removed, because the target is a local JSON file. The evaluation stack in `docker-compose.yml` no longer selects `injected-session-token` and publishes its port on loopback. This is a backward-incompatible change and lands in a MINOR bump. No flag, environment variable, or configuration key restores the HTTP registration surface.
- **Re-embed authorization**: `POST /v1/admin/reembed` requires the per-tenant admin role and is refused on a read-only registry, which is what every sibling admin write already did. It previously checked the request method alone, so any authenticated caller could trigger a full-catalog re-embed, which bills the configured embedding provider and purges the tenant's vector rows that do not match the current model. A registry started with no identity provider configured, and one started in public mode, authenticate no caller and admit the call as before.
- **Visibility patches on an admin-defined layer**: `POST|PUT /v1/layers/update` applies each visibility member the request body carries and preserves each member the body omits, so `"public": false` withdraws that axis, `"organization": false` withdraws that one, and `"groups": []` and `"users": []` empty those lists. The endpoint previously granted on each axis and withdrew on none: a body carrying a false boolean or an empty array left the stored value in place and answered `200` with a record reporting the visibility the patch tried to replace, so an admin-defined layer's visibility could be widened and never narrowed. JSON `null` on a member is that member's empty value and withdraws on the same terms as `[]`, and an emptied list is stored as absent, so the layer object reports it as `null`. `owner` keeps its value reading: a non-empty value replaces the stored owner and an empty one leaves it. A stored record that sets no visibility field matches no visibility condition and reaches no composed view; it remains readable through `GET /v1/layers` by a caller holding the admin role, and a registry started with no identity provider configured, one started in public mode, and one started with no request-time identity verifier admit every caller as before. A layer declared in the `registry.yaml` `layers:` block is re-seeded from that block at every start, so a narrowing applied to a declared layer over HTTP reverts at the next start, on the same terms as `git_provider`. `podium layer update` builds its request body from the flags the operator set rather than from the flags holding a non-zero value, so `--public=false` and `--organization=false` express a withdrawal where the value was previously dropped; `--clear-groups` and `--clear-users` empty their member, which the repeatable `--group` and `--user` flags cannot express, and each is refused with exit 2 when combined with its repeatable flag. The web UI's Edit dialog offers a checkbox for each visibility axis and a removable token per stored group and user on an admin-defined layer, where it previously stated them as fixed. A patch that would store what the layer already holds writes no record, emits no audit event, and wakes no watcher, and it answers `200` with the unchanged layer object as before. `POST /v1/layers/reorder` compares the tenant's precedence sequence before and after the write, so a reorder naming layers in the order they already hold emits nothing; it previously emitted on any non-empty order. A webhook-secret rotation, a `force_push_policy` change, and a `git_provider` change record their `layer.config_changed` audit event and wake no `podium sync --watch` subscriber, because none of them can alter what a profile resolves. This is a backward-incompatible change and lands in a MINOR bump. No flag, environment variable, or configuration key restores the grant-only application or the unconditional emission.
- **Control-plane JSON field names**: the control-plane response records that reached the wire under their Go field names now carry the lower snake_case names the HTTP API specifies. The layer object, returned by `POST /v1/layers`, `POST|PUT /v1/layers/update`, `GET /v1/layers`, `GET /v1/layers?deleted=true`, and `POST /v1/layers/reorder`, renames `ID` to `id`, `SourceType` to `source_type`, `Repo` to `repo`, `Ref` to `ref`, `Root` to `root`, `LocalPath` to `local_path`, `Order` to `order`, `UserDefined` to `user_defined`, `Owner` to `owner`, `Public` to `public`, `Organization` to `organization`, `Groups` to `groups`, `Users` to `users`, `GitProvider` to `git_provider`, `LastIngestedRef` to `last_ingested_ref`, `CreatedAt` to `created_at`, and `DeletedAt` to `deleted_at`. `force_push_policy` and `last_ingested_at` already carried snake_case names and are unchanged. The receiver object, returned by `GET` and `POST /v1/webhooks` and by `GET` and `PUT /v1/webhooks/{id}`, renames `ID` to `id`, `URL` to `url`, `Secret` to `secret`, `EventFilter` to `event_filter`, `Disabled` to `disabled`, `FailureCount` to `failure_count`, `LastDelivery` to `last_delivery`, `LastFailure` to `last_failure`, `CreatedAt` to `created_at`, and `Debounce` to `debounce`. That rename is a projection over the stored receiver, so the operator's `PODIUM_WEBHOOK_STORE_PATH` file keeps its format and an existing file is read as it was. `GET /v1/quota` reports the limits under `limits` under the names `GET /v1/admin/tenants` already reported, renaming `StorageBytes` to `storage_bytes`, `SearchQPS` to `search_qps`, `MaterializeRate` to `materialize_rate`, `AuditVolumePerDay` to `audit_volume_per_day`, and `MaxUserLayers` to `max_user_layers`. Each element of `GET /v1/admin/show-effective`'s `layers` array renames `LayerID` to `layer_id`, `Visible` to `visible`, and `Reason` to `reason`. The bulk arm of `POST /v1/admin/reembed` renames `Total` to `total`, `Succeeded` to `succeeded`, and `Failed` to `failed`, and each failure entry renames `ArtifactID` to `artifact_id`, `Version` to `version`, and `Reason` to `reason`; the endpoint's single-artifact arm was already lowercase and is unchanged. The layer object no longer carries the tenant identifier, which was the registry's own stored tenant repeated on every record of a read that is not admin-gated, and the receiver object no longer carries its `TenantID` for the same reason. `GET /v1/quota`'s top-level `tenant_id` and the `id` of each element of `GET /v1/admin/tenants` name the tenant that is the record's own subject and are unchanged. The receiver object's `debounce` is now the duration string the request body accepts, so a receiver created with `"debounce": "60s"` reads back as `"1m0s"` and that value can be sent to `PUT /v1/webhooks/{id}` without conversion, where the member was a nanosecond integer no request accepts; it is omitted on a receiver that sets no window. A read is not replayed whole, because `secret` is reported masked as `***` and the update stores whatever secret the body names, so a replayed read would overwrite the receiver's secret with the mask. The receiver object's `created_at`, `last_delivery`, and `last_failure` are emitted in UTC, where a registry process running in a non-UTC zone emitted them with that zone's offset. The layer object's `created_at` is emitted in UTC on a Postgres deployment whose session time zone is not UTC, where the driver returned it in the session zone and the standard and standalone deployments reported the same field in two forms. This is a backward-incompatible change and lands in a MINOR bump. No flag, environment variable, configuration key, or content negotiation restores the Go-cased keys. A client reading any of these bodies by its Go field name must be updated to the name above.
- **Admin-only registration fields**: `POST /v1/layers` refuses a registration that asserts `owner`, `public`, `organization`, `groups`, or `users` from a caller the admin arm does not admit, with `403 auth.forbidden` carrying `details.constraint: "admin_only_fields"` and a message naming the asserted fields. Such a registration previously discarded the assertion, stored the layer as user-defined with the implicit `users: [<registrant>]` visibility, and answered `201`. A field is asserted by its value rather than by its presence: `public` or `organization` set to true, a non-empty `groups` or `users`, and an `owner` naming a subject other than the caller's own. A false boolean, an empty array, an empty string, and an `owner` naming the caller's own subject assert nothing, so a registration that asserts none of the fields is unaffected and still answers `201`. The rule keys on the caller's admin arm rather than on the resolved layer class, so it reaches a re-registration of a stored layer the caller owns on the same terms, and a registry started with no identity provider configured, or one started in public mode, admits every caller on that arm and refuses nothing. Where a registration is on both this rule's arm and the local-source authorization rule's arm, the local-source refusal is the one returned. Operators should note that automation registering a layer as a non-admin with `--public`, `--organization`, `--group`, `--user`, or `--user-defined --owner` naming another subject exited `0` on a registration that applied none of it and now fails with a non-zero exit and that envelope. The registration succeeds once the caller holds the tenant `admin` role, or once the flag is dropped. This is a backward-incompatible change and lands in a MINOR bump. No flag, configuration key, or environment variable restores the discard.
- **Local-source layer authorization**: registering a layer that names a filesystem path on the registry host, patching a stored layer's filesystem path, restoring such a layer, and reingesting one now require the tenant `admin` role. Any other caller is refused with `403 auth.forbidden` carrying `details.constraint: "local_source"`, and the refusal names no filesystem path. A `git` source whose repository string resolves to go-git's file transport names a repository path on the registry host, so it is on the same arm and a non-admin registering one is refused; a repository string naming a network endpoint is not. The classification fails closed: a repository string the registry cannot place as a network endpoint is treated as naming a host path and is on the same arm, so a stored `git` layer whose repository string go-git rejects is refused for a non-admin on register, restore, reingest, and every inbound webhook delivery until an admin takes it or its repository string is corrected to a network endpoint. A `git` source is classified on its repository string alone, so a filesystem path stored beside one places nothing on the arm. `unregister` and `reorder` name no path and are unaffected. An inbound webhook delivery triggers a reingest and takes the same arm, so on a registry that authenticates its callers a delivery to a `git` layer whose repository string names a path on the registry host is refused. A delivery to a `local` layer is rejected earlier, with `400 registry.invalid_argument`, because the webhook path accepts a `git` source alone. A registry started with no identity provider configured, or one started in public mode, authenticates no caller, so no caller holds the admin role and every operation the rule governs is admitted there as before. The default is closed: a deployment where a non-admin registers `local` layers today must grant those callers the tenant `admin` role (`PODIUM_BOOTSTRAP_ADMINS` or a per-tenant grant), or move those layers to a `git` source over a network transport, or have an admin register and reingest them. This is a backward-incompatible change and lands in a MINOR bump. No flag, configuration key, or environment variable restores the prior behavior.
- **Layer panel controls**: the web UI renders a control that would take a layer write only where the caller's reported capabilities and the target layer's own fields admit it. A control the prediction refuses is absent rather than disabled, and a control it admits is still disabled by the read-only marker as before. The reordering affordance is the exception: a move names every layer in the moved row's class block and the registry refuses the request whole, so the handles stay present and disabled and the label names the reason, `Precedence — reordering these layers requires the administrator role`. The registry remains the authority, so a refusal the panel could not predict is still reported as the endpoint's error envelope.
- **A set of accepted audiences**: `PODIUM_OAUTH_AUDIENCE` and the config-file key `identity_provider.audience` configure a set of audience values the registry answers to rather than a single value. The environment variable takes a comma-separated list, and the config-file key takes a string or a list of strings; a string is one audience verbatim and is not split on any separator. Entries are trimmed, blank entries are dropped, and repeated entries are collapsed keeping the first occurrence. A token is accepted when its `aud` claim carries at least one configured value, under `oidc-jwt` and under `injected-session-token` alike, and a caller admitted under any configured value has the same effective view, the same grants, and the same audit identity. A token carrying no `aud`, an empty `aud` list, or an `aud` that is the empty string is still rejected, and a setting that resolves to no entry still fails startup with `config.oidc_jwt_audience_unset` or `config.injected_token_audience_unset`. The first configured value is canonical and is the audience the browser sign-in redirect asks the identity provider for, so a deployment enabling that flow lists the value its browser client is issued first. The `oidc-jwt` startup log now names the accepted audiences beside the accepted issuers. `podium config show --server` reports the set joined with commas under `oauth_audience` and attributes the row to `PODIUM_OAUTH_AUDIENCE` when the environment variable set it and to `registry.yaml` otherwise, where it previously reported `default`. A registry configured with one audience behaves as it did.
- **`--local` usage strings**: the `--local` flag help on `podium layer register` and `podium layer update` names the administrator role the registry now requires for a filesystem path.
- **Helm chart defaults** (`deploy/helm/podium`): three defaults each stopped a `helm install` on their own. `config.identityProvider.type` defaulted to `oauth-device-code`, which the registry refuses at startup with `config.identity_provider_unverified`, and is now `oidc-jwt`. `config.embeddingProvider.type` defaulted to `openai`, which exits without `OPENAI_API_KEY`, and is now `none` with hybrid search as an opt-in. `config.bind` was declared and rendered by no template, so the registry kept its loopback bind and the kubelet probes could not reach the pod; it is rendered as `PODIUM_BIND`. `config.identityProvider.authorizationEndpoint` is renamed to `config.identityProvider.issuer`, which is the key `oidc-jwt` reads, and `config.identityProvider.audience` defaults to empty so a value supplied through `existingSecret` is not overridden by a placeholder. The `config.discovery.*` values were reachable by no route, because discovery is config-file-only and this chart renders no ConfigMap, and the inert `ingress:` and `serviceMonitor:` value blocks are removed. `envFrom` renders only when `existingSecret` names a secret, where an empty value previously produced a manifest the API server rejects. A `values.yaml` naming the removed or renamed keys must be updated.
- **Web UI path**: the bundled web UI is served at `/app/` instead of `/ui/`, and a registry started with `--web-ui` redirects `GET /` to it. `/ui/` is no longer served and no alias replaces it, so a reverse-proxy rule or a bookmark naming the old path must be updated. The browser-flow routes are unchanged: `/v1/ui/auth/sign-in`, `/v1/ui/auth/callback`, `/v1/ui/auth/sign-out`, and `/v1/ui/session` keep their paths, so no identity-provider client configuration and no registered redirect URI changes. A registry started without `--web-ui` answers `GET /` exactly as before.

### Fixed

- **Owner and visibility patches on a user-defined layer**: `POST|PUT /v1/layers/update` refuses a patch that asserts `owner`, `public`, `organization`, `groups`, or `users` against a stored user-defined layer, with `400 registry.invalid_argument` carrying `details.constraint: "immutable_visibility"` and a message naming the asserted fields. Such a patch previously discarded the assertion, left the stored record's owner and visibility unchanged, and answered `200`, so a caller was told a widening applied that never did. A field is asserted by the value the patch would store rather than by its presence: `public` or `organization` set to true, a non-empty `groups`, a `users` differing from the layer's stored `users`, and an `owner` naming a subject other than the layer's stored owner each assert the field. A member asserts when the value the patch would store differs from the stored one, so an absent member, a false boolean, an empty `groups`, an empty string, and a restatement assert nothing while emptying a stored `users` asserts and is refused, and a client that reads a layer object and sends it back verbatim is still admitted; the layer object carries `owner` and `users` on every layer, and a stored user-defined layer holds `users: [<owner>]`. The comparison against a stored value is exact, element for element and byte for byte, so a value differing only in element order or in surrounding whitespace asserts the field. The rule reads the stored layer's class rather than the requesting caller, so it binds every caller the layer write rule authorizes, a tenant admin included, and a registry started with no identity provider configured and one started in public mode refuse on the same terms. The refusal rejects the whole request: a `rotate_webhook_secret` carried in the same body mints no secret, no other field the same body carries is applied, no record is written, and no audit event is emitted. A patch the layer write rule or the local-source rule refuses keeps its own `auth.forbidden` envelope, because this rule is evaluated after both. An administrator who needs the layer visible more widely re-registers its ID through `POST /v1/layers` as an admin-defined layer carrying the visibility they declare; that re-registration replaces the stored record, so the registration time becomes the time of the re-registration, the order is recomputed at the tail of the layer list, `last_ingested_ref` and `last_ingested_at` are emptied, a `git` source is issued a new inbound webhook secret that must be registered at the Git host, and the former owner regains a slot against the per-identity user-defined layer cap. A request that received `200` before receives `400` after, which reaches `podium layer update --owner`, `--group`, and `--user`, and `--public` and `--organization` where the flag is set true, against a user-defined layer, and an operator on a deployment with no identity provider who corrected an `--owner` typo that way now reads the refusal and re-registers instead. This is a backward-incompatible change and lands in a MINOR bump. No flag, environment variable, or configuration key restores the discard.
- **Unconfined local layer path**: no authorization governed the filesystem path a layer named, so an authenticated non-admin could register a layer pointing at any directory readable by the registry process and have its contents ingested and served back. The local-source authorization rule above closes that path, and the ingest confinement below bounds what a layer that is admitted may read.
- **Ingest reads through a symbolic link leaving the layer root**: an ingest that reads a layer's configured filesystem path as a directory now reads only within the directory that path resolves to, whichever caller declared the layer and in every deployment mode, including a layer the operator declares in the registry's own configuration. The confinement is not configurable. A relative symbolic link that resolves within the directory is read. A symbolic link whose target is written as an absolute path is refused whatever it resolves to, including a target inside the same layer, and such a link is repaired by rewriting it with a relative target. A read the ingest requires and cannot satisfy fails that layer's whole ingest, which reports `ingest.source_unreachable`, so no artifact and no bundled resource from that snapshot is accepted while the artifacts served before the refusal stay in place until the layer is restructured. A `DOMAIN.md` the refused cycle read before the failing read is still committed, and it emits its `domain.published` event only where that file was added or changed since the previous ingest, so a cycle the confinement refuses repeatedly over an unchanged domain emits no further event.
- **Layer list visibility**: `GET /v1/layers` reports what the calling identity may read, on both the live and the `?deleted=true` arm, and the reorder response reports the same set. A caller holding the tenant `admin` role still receives the tenant's whole layer list. Any other authenticated caller receives the layers visible to that identity. A caller the registry resolves as anonymous receives an empty list, and a caller whose credential fails verification is refused with the same `auth.token_expired`, `auth.untrusted_token`, or `auth.untrusted_runtime` envelope the registry's other routes already answer for that credential. A layer outside that set is absent from the response rather than refused, and no error code reports the narrowing. A registry started with no identity provider configured, and one started in public mode, return the whole layer list to every caller as before. On upgrade, a signed-in non-admin sees fewer rows in `podium layer list` and in the web UI layer panel, and an unauthenticated caller against a registry that configures an identity provider sees none. A caller presenting a stale or forged token to `GET /v1/layers` now receives that refusal where it previously received the full list, and the same caller receives it from `POST /v1/layers/reorder` in place of the `403 auth.forbidden` the write gate answered before, because the registry now reports that it could not verify the credential before it evaluates whether that caller may write.
- **Search over an `extends:` child**: an artifact that inherited `description`, `tags`, `sensitivity`, or `search_visibility` from its parent was indexed and filtered under its own authored values, so `search_artifacts` could not find it by the description `load_artifact` served for it. Ingest now folds the pinned parent into those four indexed columns, and a search result carries the resolved sensitivity.
- **Parent disclosure in a search result**: the `frontmatter` block of a `search_artifacts` result carried the child's `extends:` line, which names a parent the caller may not be able to see. The key is now removed before the block is returned, and the block is empty when the stored frontmatter cannot be decoded.
- **Public-mode sensitivity floor over an inherited value**: a registry in public mode evaluated the floor against the sensitivity an artifact declared itself. An artifact declaring `extends:` and no `sensitivity:` was admitted and then stored at the parent's level, which is the level the floor refuses. The floor is now evaluated again on the inherited value, and such an artifact is rejected with `ingest.public_mode_rejects_sensitive`.
- **`podium sync --watch` against an authenticating registry**: the watcher built its `/v1/events` subscription with no `Authorization` header while the one-shot fetch attached the caller's token, and `/v1/events` is not exempt from identity verification, so a registry configuring an identity provider answered `401` and the watcher reconnected every 500ms without ever triggering a run. The non-2xx response returned silently into the reconnect loop, which made a rejected subscription indistinguishable from an idle one. The subscription carries the caller's bearer token, and a non-2xx subscription response logs its status.
- **`layer.config_changed` reached no subscriber**: `podium sync --watch` subscribes to `artifact.published`, `artifact.deprecated`, and `layer.config_changed`, and nothing published the third. The layer endpoint recorded the audit event on register, unregister, and reorder and stopped there, so an administrative layer change left every watcher serving a stale profile until an unrelated artifact event happened to wake it. Those operations publish the event, which reaches the `/v1/events` stream a watcher holds and any outbound webhook receiver whose filter matches. A personal layer emits `layer.user_registered` and is excluded, because waking every watcher in the tenant for one caller's own composition resolves nothing.
- **Startup guard recommendation**: the guard that refuses a registry whose identity provider has no request-time verifier told the operator that only `injected-session-token` is verified server-side. `oidc-jwt` and `trusted-headers` have request-time verifiers, and the message pointed at the one provider that requires a runtime signing key before it verifies anything, so an operator fronting the registry with a gateway was sent to build a runtime-key onboarding flow instead of setting `trusted-headers`. The message is built from the boot path's own list of verified providers.
- **Hook subtype events materialized without a tool matcher**: an artifact declaring a tool-category hook event such as `pre_shell_execution` materialized on a harness that emits only the generic tool event as a bare generic entry with no tool-name matcher, so its action ran ahead of every tool call rather than the category the author named. A formatter declared for file edits ran on shell and MCP calls, and the action succeeded each time, so nothing reported the misfire. The Claude Code, Codex, and Gemini adapters write the harness's own tool-name matcher beside the generic native event: `^Bash$` for shell, `^mcp__` or `^mcp_` for MCP, and on Claude Code `^Read$`, `^(Edit|Write|NotebookEdit)$`, and `^Task$` for the read, edit, and subagent categories. A generic event, a permission-category event, and `post_tool_use_failure` name no tool category and stay unnarrowed. Cursor emits the subtypes natively and is unchanged. Materialized output for an affected hook changes at the next `podium sync`.
- **Signature and body on an `extends:` child**: the merged record an `extends:` child was served carried the child's content hash beside the root parent's signature envelope, so verification compared a signature over one hash against a different hash and could never succeed. Materialization refuses a signed artifact whose signature fails, which made signing and `extends:` mutually exclusive with no way to author around it. The child's own signature is carried. The body was carried only where the child authored a non-empty one, so a child with no prose was served the root parent's, which reaches a requester who may hold no access to the parent's layer; the body is carried unconditionally, matching `manifest.MergeExtends` and the filesystem resolver.
- **Undeclared frontmatter keys through an `extends:` merge**: both extends resolvers serialized the merged manifest by marshalling a closed struct, which dropped every key it does not declare, including the extension-type fields that the specification names among the keys a child inherits. Serialization runs through one implementation that the server and filesystem resolvers both call, so the two deployment modes serve the same bytes for the same artifact. Restored keys are authored text, so a child whose `extends` reference arrives through a YAML merge key presents an operative `extends` value in the reassembled block and is refused with `registry.invalid_argument`, where the closed round-trip previously dropped that mapping and served a clean block. Comments on restored nodes are cleared before the block is served, because a comment on a parent's key can name the parent to a requester who cannot see the parent's layer.
- **Inherited `audit_redact` on the read event**: the audit emitter derived its redaction key set from the stored leaf record, so a child that inherits its parent's `audit_redact` directive carried no keys of its own and the directive named nothing. The emitter reads the record the caller was served, with the folded directive and the value source it names.
- **An `extends:` pin onto a deprecated parent**: a range or unpinned `extends:` reference filters deprecated versions out of the candidate set, so a re-ingest re-pins onto the live version rather than onto a parent deprecated after the child was first ingested. An exact or content-hash pin naming a deprecated version is refused with `ingest.invalid_artifact`, because the author named that version. A reference whose every stored candidate version is deprecated is refused with a message naming deprecation, so the report does not state that the parent was never published. A child that inherited `deprecated: true` was reported deprecated by `load_artifact` and reported live by `search_artifacts`, `podium sync`, and impact analysis, and closing the ingest path removes the state those readers disagreed on. The same change corrects `latest` in the resolver to the most recently ingested non-deprecated version, which is the definition the specification fixes and which the read path already used, where the resolver previously selected the highest semantic version and read no deprecation flag. An existing child is not repaired, because `(tenant, artifact_id, version)` is immutable, and republishing the child at a new version takes the corrected resolution.
- **Artifact description on the Frontmatter tab**: the artifact viewer's header dropped its description paragraph when the Frontmatter tab was open and the manifest declared the field, so switching tabs made the sentence vanish and the page reflow around it. The header stands on every tab. The top bar's appearance control is drawn as its icon alone and carries an accessible name in place of the visible label.
- **Embedding projection drift**: ingest and `podium admin reembed` composed the embedding text differently for a record holding an empty `when_to_use` or `tags` entry. Both now use one implementation, which drops the empty entry.

Operators upgrading should note that a version already ingested keeps its unfolded `description`, `tags`, `sensitivity`, and `search_visibility`. Re-ingesting unchanged bytes is counted idempotent and skipped before the write, and `podium admin reembed` reads the stored columns, so neither repairs an existing row. The repair is publishing a new version of the child, which is ingested as a new row and takes the fold. A child of a `direct-only` parent stops being indexed once republished, which brings search into agreement with what layer resolution and `load_artifact` already report for that artifact.

### Documentation

- Corrected the specification, the HTTP API reference, and the operator runbook where they offered `oauth-device-code` as a registry-process identity provider. It is client-side acquisition, the registry ships no request-time verifier for it, and a registry configured with it refuses startup with `config.identity_provider_unverified`. The `registry.yaml` example in the specification selects `oidc-jwt` and names `issuer` rather than `authorization_endpoint`, the read-only write set in the specification drops the claim that the registry issues tokens against a local session table, and the web-UI paragraph stops presenting the device-code flow as an authentication mode of a standard deployment.

[Unreleased]: https://github.com/lennylabs/podium/compare/v0.7.0...HEAD
[0.7.0]: https://github.com/lennylabs/podium/releases/tag/v0.7.0
[0.6.0]: https://github.com/lennylabs/podium/releases/tag/v0.6.0
[0.5.2]: https://github.com/lennylabs/podium/releases/tag/v0.5.2
[0.5.1]: https://github.com/lennylabs/podium/releases/tag/v0.5.1
[0.5.0]: https://github.com/lennylabs/podium/releases/tag/v0.5.0
[0.4.0]: https://github.com/lennylabs/podium/releases/tag/v0.4.0

## [0.3.1] - 2026-08-18

The documentation site is now built by a generator in this repository rather
than by Jekyll, and the documentation it publishes was corrected against the
code and the specification.

### Changed

- **Documentation site**: the published site is generated from the markdown under `docs/` by the package in `site/`, replacing the Jekyll and Just-the-Docs build. Frontmatter is a closed key set, and the build gate rejects an unresolvable link, a link to a missing anchor, an unknown code-fence language, an image with no alt text, a heading outline that skips a level, and a text token that misses the WCAG AA contrast ratio on the surface it renders on. Every page is complete HTML, and the browser bundle adds client navigation over it.
- **Changelog page**: the site publishes this file directly, through an `include:` key in the page's frontmatter, so the page follows the file the release process edits.

### Fixed

- **Evaluation stack startup**: `docker-compose.yml` selected the Postgres store and left the embedding configuration unset. A Postgres-backed registry defaults its embedding provider to `openai`, which then requires `OPENAI_API_KEY`, so the registry exited at boot with `missing required configuration for the selected backend(s): OPENAI_API_KEY`. The stack now sets `PODIUM_NO_EMBEDDINGS` and comes up with `docker compose up -d` alone, serving keyword search. Remove that variable and supply a provider with its key to exercise hybrid search.

### Documentation

- Corrected the documentation against the code across two audits, each finding independently confirmed before it was applied. Among them: the default `SignatureProvider` is `noop` rather than Sigstore-keyless; no notification provider is wired unless the operator names one; `registry.yaml` is read from `PODIUM_CONFIG_FILE` or `$HOME/.podium/`, never from `/etc/podium/`; model-versioned vector rows and the stale-row purge are a capability only the collocated backends implement; a resource exactly at the inline cutoff travels inline; and an `extends` pin takes `major.minor.patch` or `major.minor.x`, so the `@1.2` examples could not resolve.
- Resolved contradictions between pages in different sections: SCIM push, freeze windows, and the hash-chained audit log are available on a single node; `podium login` is a no-op only for a filesystem registry or a loopback default; `podium sync` performs no signature or content-hash verification; `mcp-server` is the built-in extension type rather than a first-class type; and public mode enforces a sensitivity floor at ingest.
- Redrew the `podium sync --watch` diagrams. Both described a per-event incremental pipeline that does not exist: the watcher reads only the event type from a newline-delimited JSON stream, holds one debounce timer, and reruns the whole sync.
- Added the mobile layout for the site, at the breakpoints the design defines.

[0.3.1]: https://github.com/lennylabs/podium/releases/tag/v0.3.1

## [0.3.0] - 2026-08-15

AD FS compatibility for the `oidc-jwt` identity provider: the registry accepts the discovery document's `access_token_issuer` as a second token issuer, reads the subject and group claims under operator-named claim names, and reads a group claim emitted as a single string.

### Added

- **Second accepted token issuer under `oidc-jwt`**: the registry accepts a forwarded token whose `iss` matches the configured `identity_provider.issuer` or the `access_token_issuer` the same discovery document publishes. The second value is read once, when that document resolves, and it is compared as a string and never dereferenced, so the signing keys still come from the `jwks_uri` in the configured issuer's `https` document. A document that publishes no `access_token_issuer` leaves the configured issuer as the sole accepted value. When the two values differ, the startup log names both. AD FS is the deployment this rule covers: it serves discovery under `https://<host>/adfs` and stamps the federation-service identifier `http://<host>/adfs/services/trust` on the access token.
- **`PODIUM_OAUTH_SUBJECT_CLAIM` and `PODIUM_OAUTH_GROUPS_CLAIM`**: the config-file keys `identity_provider.subject_claim` and `identity_provider.groups_claim` name the claim the registry reads as the caller's subject and the claim it reads for group membership. When `subject_claim` is set the registry reads that claim alone and rejects a token that does not carry it with `auth.untrusted_token`, with no fallback to `sub`. Both settings are unset by default and are read only under `oidc-jwt`. The recorded subject keys `users:` layer visibility, user-defined layer ownership, per-tenant admin grants, and the instance-operator grant, so a deployment that sets `subject_claim` lists values of the named claim in `PODIUM_OPERATOR_ADMINS` and `PODIUM_BOOTSTRAP_ADMINS`.

### Changed

- **Group-claim encoding**: the `oidc-jwt` and `injected-session-token` verifiers both read a group claim in the multi-value form and in the single-string form an IdP emits for a caller in exactly one group. The single-string form yields one group whose name is the whole claim value, and it is not split on any separator. A deployment whose IdP emits that form previously resolved to an empty group list without an authentication error, so group-scoped layers that were invisible to such a caller become visible on upgrade.

### Fixed

- **Keychain entries larger than the backend limit**: the macOS keychain backend rejects a payload over roughly 3000 bytes, and an AD FS refresh token runs to about 4.7 KB, so `podium login` failed at the save step. The credential store now splits a token larger than 2500 bytes across numbered entries and records the chunk count in a marker under the bare label, reassembles the chunks on load, and clears the previous save's entries before a re-save so a later `podium logout` removes the whole token.
- **`owner` in the Claude and Cursor marketplace manifests**: the root `marketplace.json` carried only `name` and `plugins`, and the Claude schema requires `owner.name`, so Claude Desktop refused to import a Podium-published marketplace repository. The Claude and Cursor manifests now emit `owner.name` set to the marketplace name. The Codex manifest, whose format documents no `owner`, is byte-identical to the released output.

[0.3.0]: https://github.com/lennylabs/podium/releases/tag/v0.3.0

## [0.2.1] - 2026-06-30

Webhook hardening: the outbound webhook receiver endpoints are admin-gated, receiver URLs are validated against an SSRF policy, and a receiver can coalesce a burst of events into one batched delivery.

### Added

- **Receiver SSRF policy**: the registry validates a webhook receiver URL at registration and re-checks it at delivery. By default it requires the `https` scheme and rejects a URL that resolves to a loopback, link-local, or private address, and it does not follow a redirect to such a target. `PODIUM_WEBHOOK_ALLOWED_TARGETS` allowlists hosts or CIDRs for a legitimately-internal receiver and overrides the address rejection, not the `https` requirement. A rejected target returns `registry.invalid_argument` naming the disallowed host.
- **Per-receiver debounce window**: a receiver with `debounce` set coalesces the events it matches in a trailing window into one batch delivery, deduplicated by event type and key, sent with the same retry, backoff, concurrency limit, and HMAC signing as a single-event delivery. The batch envelope is additive; the single-event body is unchanged for a receiver without a window.

### Changed

- **Receiver authorization**: the `/v1/webhooks` receiver CRUD endpoints (`GET`, `POST`, `PUT`, and `DELETE`) require the per-tenant admin role and return `auth.forbidden` for a non-admin caller, alongside the existing read-only rejection for the mutating methods. This closes the gap where any authenticated caller, or an unauthenticated standalone bind, could register a receiver and point the registry at an internal endpoint.

[0.2.1]: https://github.com/lennylabs/podium/releases/tag/v0.2.1

## [0.2.0] - 2026-06-29

Marketplace publishing: a `podium sync` target of `kind: marketplace` renders the catalog into a harness-native git-repo marketplace and runs an operator-configured workflow to push it to a remote.

### Added

- **Marketplace publishing**: a `podium sync` target of `kind: marketplace` renders the effective view into a harness-native git-repo distribution and runs an operator-configured `workflow` of shell commands to clone, commit, and push it to a git remote. One repository carries the Claude (Code, Desktop, Cowork), Codex, and Cursor plugin-marketplace manifests at their fixed locations, while Gemini (extension), Pi (package), and Hermes (tap) take their own repository. The `plugins:` list groups artifacts by scope filter, and the publishing `identity:` governs the visibility-filtered effective view that reaches the marketplace. Podium renders to a folder and never holds a git push credential. `podium sync --config` runs the prepare, render, and publish pipeline per target, and `--check` and `--dry-run` write nothing.
- The `HarnessAdapter` `Source` carries a plugin descriptor, so an adapter can render an artifact into a named plugin.

### Changed

- **`claude-cowork` is publish-only**: the cowork adapter no longer materializes the plugin-layout artifact types (skill, agent, command, rule, hook, and mcp-server) through `podium sync`; they reach Claude Cowork through a `kind: marketplace` marketplace instead. A `type: context` artifact still materializes to `.podium/context/` under `podium sync`. The capability matrix cells for `claude-cowork` are regraded to unsupported for the affected rows.
- `podium sync` enforces the untranslatable rule: a target whose harness cannot represent a selected artifact fails rather than silently skipping it, matching `load_artifact`.

### Documentation

- Added a marketplace-publishing guide and a publish-flow diagram, and reframed the harness, CLI, and error-code references onto the `kind: marketplace` sync target.

[0.2.0]: https://github.com/lennylabs/podium/releases/tag/v0.2.0

## [0.1.6] - 2026-06-17

The `podium-mcp` stdio server returns a spec-compliant MCP `CallToolResult`, so hosts that render `result.content` show meta-tool output instead of an empty result.

### Fixed

- **MCP `tools/call` result format**: `podium-mcp` returns each meta-tool result as an MCP `CallToolResult`. The domain object is carried in `structuredContent` and mirrored as a `content[]` text block, and an error envelope sets `isError`. Hosts that render `result.content` (Claude Code, Claude Desktop, Cursor, and VS Code) previously received no content and showed an empty result for `search_artifacts`; they now display the output. The meta-tool fields move from the result top level to `structuredContent`.

### Documentation

- Documented the `tools/call` result format in the specification, and corrected the `load_artifact` meta-tool description so it states materialization writes the adapted body as a harness-native file in addition to any bundled resources.

[0.1.6]: https://github.com/lennylabs/podium/releases/tag/v0.1.6

## [0.1.5] - 2026-06-10

A standalone server pointed at a filesystem registry now honors per-layer `.layer-config` visibility at boot, instead of stamping one deployment default on every layer.

### Fixed

- **Standalone bootstrap**: a `PODIUM_LAYER_PATH` filesystem registry served by a standalone server applies each layer's declared `.layer-config` visibility. A layer that declares a non-empty visibility boots with it; a layer with no `.layer-config`, or one whose `visibility:` block is empty, falls back to the deployment default (`PODIUM_DEFAULT_LAYER_VISIBILITY`), matching how a declarative `layers:` entry resolves an empty block.

### Documentation

- Documented the optional per-layer `.layer-config` file and its `visibility:` schema in the filesystem-registry directory layout and the solo/filesystem deployment guide.

[0.1.5]: https://github.com/lennylabs/podium/releases/tag/v0.1.5

## [0.1.4] - 2026-06-08

Multi-tenancy and gateway-delegated authentication. Two design proposals land: server-side request authentication for a registry behind an identity-aware gateway (proposal 0001), and runtime tenant provisioning through an operator-authorized API and CLI (proposal 0002). The boot-time `PODIUM_TENANTS` environment variable is replaced by the runtime provisioning path.

### Added

- **Server-side request authentication** (proposal 0001): the `oidc-jwt` and `trusted-headers` identity providers authenticate each caller from a gateway-forwarded token or trusted request headers, selected by `PODIUM_IDENTITY_PROVIDER`. The caller's organization comes from the verified `org_id` claim or the `X-Podium-User-Org` header.
- **Per-request multi-tenant routing**: a registry started with `PODIUM_MULTI_TENANT` resolves each request to the tenant its organization names, and rejects an organization that names no provisioned tenant with `auth.tenant_unknown`. A single-tenant registry binds every request to its sole tenant and does not consult the organization value.
- **Runtime tenant provisioning** (proposal 0002): the operator-authorized `/v1/admin/tenants` API and the `podium admin tenant` CLI create, list, update, and deactivate tenants on a live multi-tenant registry. The instance-operator role is seeded with `PODIUM_OPERATOR_ADMINS` and is distinct from the per-tenant `admin` role. Per-tenant quotas and the scope-preview gate are set at create or update, and create is idempotent. Deactivation is soft: a deactivated tenant stops resolving while its data persists, and reactivation restores it.

### Changed

- `podium domain analyze` takes the path as a positional argument (`podium domain analyze <path>`), matching `podium domain show` and `podium domain search`.

### Removed

- The boot-time `PODIUM_TENANTS` environment variable and the boot-time tenant-provisioning path. A multi-tenant deployment seeds its first operator with `PODIUM_OPERATOR_ADMINS` and provisions tenants at runtime through the API or CLI.
- The `lint.hook_generic_and_subtype` lint rule, which rejected a hook that declared both a generic tool-call event and a subtype event. The rule could not be enforced across independently authored layers, and declaring both events is a legitimate pattern.

### Fixed

- **SDKs**: `load_artifact` content above the 256 KB inline cutoff on a single load is fetched from the presigned manifest-body URL instead of failing (`podium-py`, `podium-ts`).
- **Store**: `Memory.CreateTenant` is idempotent, matching the SQLite and Postgres backends, so re-creating an existing tenant leaves the stored row unchanged.
- **Registry**: graceful shutdown runs through a single server lifecycle context.

### Documentation

- Clarified what `load_artifact` returns inline versus what materializes to disk, for the MCP server and the SDKs.
- Corrected the CLI, HTTP API, error-code, and authoring references against the implementation.

[0.1.4]: https://github.com/lennylabs/podium/releases/tag/v0.1.4

## [0.1.3] - 2026-06-04

Spec-conformance and reliability release. The bulk of the work reconciles the implementation with the specification across the registry, CLI, MCP bridge, and SDKs, and builds out the test infrastructure that verifies it (live integration lanes for Postgres, S3, and the managed vector backends; spec, doc, and matrix coverage gates; and a hand- and agent-runnable end-to-end validation suite). The user-facing changes are grouped below by area; the internal test and CI work is omitted.

### Added

- **Managed vector backends**: Pinecone, Weaviate Cloud, and Qdrant Cloud, alongside the existing `sqlite-vec` and `pgvector`, with both externally-computed embeddings and backend-side integrated inference.
- **Observability**: an opt-in Prometheus `/metrics` endpoint on the registry and the MCP bridge, and OpenTelemetry trace export with W3C context propagation.
- **Per-tenant daily audit-volume quota** and **reverse-dependency in-degree ranking** in search.
- **Transactional vector outbox** with a drain worker, and **per-row embedding-model versioning** with a mixed-model query restriction.
- **Consumer-side `verify_signatures` default** read from `sync.yaml` for standalone deployments, and **config-merge / managed-marker materialization ops**.

### Changed

- `podium status` and `podium config show` resolve the registry and harness from the merged `sync.yaml` (the flag, then the environment, then the config), not only from environment variables; `config show` hints when no configuration is in scope and surfaces effective server settings under `--server`.
- The MCP bridge negotiates down to an older MCP protocol version, rejects a filesystem-source registry, and refuses an incompatible client version.

### Fixed

- **Artifact model, ingest, and lint**: the type system and sizing lint, canonical IDs and the resource boundary, manifest schema parsing, skill and hook ingest lint, prose artifact-reference resolution, document-source provenance, URL status checks, the seccomp baseline, DOMAIN.md body-size lint, and configurable bundled-resource caps; binary inline resources are base64-encoded and served without an object store.
- **Domains**: `DOMAIN.md` composition is ingested and applied at `load_domain`, with discovery rendering, tenant config, and imports.
- **Layers, visibility, and versioning**: extends-merge / collision / visibility composition, the per-identity user-defined layer cap, runtime layer resolution, embedding projection and version resolution, `replaced_by` recovery on load for the SQL backends, and extends-pinned-parent protection from deprecated-version purge. A same-ID `extends` overlay from a lower-precedence layer is no longer rejected as a self-extends cycle.
- **Meta-tools and MCP bridge**: verbatim tool descriptions and input schemas, the materialization pipeline (content-hash verification, hook script path, rule fidelity), the resolution cache (TTL, HEAD revalidation, prune safety), the workspace overlay (watch / re-index, fused `total_matched`), per-harness materialization targets (codex hooks into `config.toml`, cowork buckets, config-merge ownership so gemini accepts `mcpServers`), the server config env vars, and the structured error envelope. The content cache now persists `skill_raw` and the sensitivity/signature envelope, fixing a `content_hash_mismatch` and a skipped signature check on cache hits. `search_artifacts` `total_matched` counts vector-only hits, and the hybrid BM25 half indexes only the searchable projection (name, description, when_to_use, tags) with stopword filtering, so a paraphrased query ranks by vector similarity.
- **External integration and sync**: bundled-resource delivery and the presigned manifest-body channel above the inline cutoff, inbound webhook and reingest pipeline (`last_ingested_at`, `force_push_policy`, break-glass, webhook-secret rotation and redaction), degraded-network cache-mode fallback across the bridge / sync / SDKs, sync honoring `PODIUM_HARNESS` with profile / scope and lock provenance, read CLI and SDK `--json` schemas and caller-credential propagation, and onboarding (`init` walk-up / wizard / hints, login resolution). `cache prune --days 0` is accepted as the "older than now" boundary.
- **Identity and scope preview**: injected-session-token verification, device-code, scope and group mapping, `aud` enforcement, and token watch; scope-preview endpoint correctness and the tenant gate, surfaced in `status` / `sync` / MCP.
- **Audit and observability**: registry audit events under dotted `caller.*` keys, PII redaction, sampling / retention / re-anchor, right-to-be-forgotten erasure (purge, redaction, tombstone, salt guard), gap-detection scheduling, immutable `Cache-Control` on content-addressed reads, health and readiness probes, and offline status / ETag revalidation / learn-from-usage rerank.
- **Deployment and config**: the evaluation compose stack (registry, Dex, bootstrap-admin seeding), read-only write rejection / public-mode bind guard / sensitivity ceiling / read-only probe and recovery, `migrate-to-standard` short-form flags and standalone-tenant resolution, standalone zero-flag and first-run `~/.podium/sync.yaml` auto-bootstrap, fsnotify watch and filesystem `extends`, and enterprise-layer register-class inference and `layer watch --interval`.
- **Retrieval and SPIs**: hybrid domain search with vector-only fusion, description-quality advisories with MCP session correlation, the operational notification on ingest failure, context-first SPI signatures, and a structured SPI error envelope.

### Security

- The `/objects/{content_hash}` data-plane route was exempt from identity verification and served restricted bytes to any caller. Visibility is now enforced on that route, and S3 presigned URLs no longer embed credentials.

[0.1.3]: https://github.com/lennylabs/podium/releases/tag/v0.1.3

## [0.1.2] - 2026-05-11

Distribution-channel additions. No changes to the CLI surface; the binaries themselves are bit-identical to v0.1.1 (modulo the embedded version string).

### Added

- **Per-platform archives** alongside the individual binaries on each GitHub Release: `podium-<os>-<arch>.tar.gz` (Linux + macOS) and `podium-windows-amd64.zip`, each containing `podium`, `podium-server`, and `podium-mcp` with their canonical un-suffixed names. The individual binaries are still attached; the archives are additive for package-manager consumers.
- **Homebrew tap and Scoop bucket update job** in `release.yml`. On each tag push, the workflow patches `Formula/podium.rb` in `lennylabs/homebrew-tap` and `bucket/podium.json` in `lennylabs/scoop-bucket` so `brew install podium` / `scoop install podium` track the latest release. Both auxiliary repos are org-wide — one repo per package manager, one file per Lenny Labs project.
- **`TAP_BUCKET_TOKEN`** repo secret requirement, documented in OPERATIONS.md.

[0.1.2]: https://github.com/lennylabs/podium/releases/tag/v0.1.2

## [0.1.1] - 2026-05-11

Release-pipeline fixes. The v0.1.0 tag was created but never produced
published artifacts (PyPI, npm, GHCR) because of a sequence of CI
configuration failures; v0.1.1 is the first version where the release
workflow runs end-to-end. The behavior of the code itself is unchanged
from what v0.1.0 was supposed to ship — see the [0.1.0] section below
for the feature list.

### Release-pipeline fixes since v0.1.0

- Container builder switched from alpine/musl to debian/glibc;
  sqlite-vec.c uses BSD type names that musl doesn't provide.
- Cross-compile matrix now uses CGO_ENABLED=1 with per-target
  toolchains (gcc on linux/amd64, gcc-aarch64-linux-gnu on
  linux/arm64, mingw on windows/amd64, native clang on darwin/arm64).
- Windows binary build moved to a windows-latest runner with a
  workflow step that fetches sqlite3.h from the SQLite amalgamation.
- npm package gains `repository` / `homepage` / `bugs` / `keywords`
  fields so npm provenance verification accepts the publish.
- Postgres schema gained the `signature` column that the store
  queries already referenced.
- MinIO service swapped from the now-vanished bitnami tag to the
  official `minio/minio` image, with bucket creation via `mc mb` in
  a workflow step.
- A flaky scheduler test that raced with `t.TempDir` cleanup now
  waits for the goroutine to finish on cancel.

[0.1.1]: https://github.com/lennylabs/podium/releases/tag/v0.1.1

## [0.1.0] - 2026-05-11

Initial release. Covers the full v1 surface described in the project specification, across three binaries (`podium`, `podium-server`, `podium-mcp`) and two SDKs (`podium-sdk` on PyPI, `@lennylabs/podium-sdk` on npm).

### What's included

- **Filesystem mode**: `podium sync` materializes an effective view from a local artifact directory through the configured `HarnessAdapter`. Built-in adapters: `none`, `claude-code`, `claude-desktop`, `claude-cowork`, `cursor`, `codex`, `gemini`, `opencode`, `pi`, `hermes`.
- **Server mode**: `podium serve` runs the registry HTTP API. Standalone bootstrap uses embedded SQLite + `sqlite-vec`; standard deployment wires Postgres + `pgvector` + S3-compatible object storage + an OIDC identity provider.
- **`LayerComposer`** with visibility filtering across `public` / `organization` / OIDC `groups` / explicit `users`.
- **Domain composition**: `DOMAIN.md` parsing, glob resolution, cross-layer merge, `extends:` resolution, discovery rendering.
- **Versioning and immutability**: semver, content-hash cache keys, `latest` resolution with `session_id` consistency, tolerant force-push handling.
- **Workspace overlay** with local BM25 search alongside the registry's hybrid retrieval.
- **MCP server**: `podium-mcp` exposes `search_artifacts`, `load_artifact`, `search_domains`, `load_domain` with materialization through the configured adapter.
- **Identity**: OAuth device-code flow with OS keychain storage; injected-session-token flow for service runtimes.
- **SCIM 2.0** + OIDC group claim mapping.
- **Audit log** with hash-chain integrity, retention policies, and GDPR right-to-be-forgotten.
- **Signing**: Sigstore keyless by default; pluggable `SignatureProvider`.
- **Dependency graph**: cross-type reverse index + impact analysis CLI.
- **SDKs**: `podium-sdk` (Python) and `@lennylabs/podium-sdk` (TypeScript) as thin HTTP clients.
- **Plugin surface**: every SPI documented in `docs/deployment/extending.md`, including `LayerSourceProvider`, `GitProvider`, `IdentityProvider`, `HarnessAdapter`, `MaterializationHook`, `SignatureProvider`, `NotificationProvider`, plus search and embedding providers.

[0.1.0]: https://github.com/lennylabs/podium/releases/tag/v0.1.0
