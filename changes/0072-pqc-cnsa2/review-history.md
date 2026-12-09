# Review history: 0072 Post-quantum cryptography: CNSA 2.0

The design was written as `designs/pqc-cnsa2-plan.md` with the companion `designs/pqc-cnsa2-upgrade-and-config.md` on the branch `design/pqc-cnsa2-plan`, from 2026-12-03 to 2026-12-08, through 31 revisions. Revisions 1 to 17 each received independent adversarial reviews, recorded in the Git history of those files. The entries below are the revision notes of revisions 18 to 31, oldest first, as they stood in the plan.

## 2026-12-07, plan revision 18

Revision 18 applies three reviews made after the 0.8.0 release: a threat-model review after the December 2026 curve reports, a security and simplification review, and a backward-compatibility review. It also applies the open decisions of the review of revision 17.

- **Record version 4.** 0.8.0 shipped the rule that a record version fixes its signature envelope, and the 0.8.0 SDKs refuse a delivery signature that is not 64 bytes. ML-DSA-87 delivery signatures therefore use version 4, served by a registry whose signing key is ML-DSA-87, so 0.8.0 consumers receive the upgrade notice instead of `signature_invalid` or a start refusal that suggests `never`. The lock floor stays 3.
- **Rotation.** Consumers remove the Ed25519 key once every replica signs under the new key, without waiting for `sign-stored-rows`. Older consumers do not receive the key set. The statement that an Ed25519 forgery needs a quantum computer is removed. Rotation is offered, never forced under `default`, with a startup warning.
- **Curve report.** ML-DSA-87 becomes the default for new keys in release N (T2.1). Author signers accept P-384 and ML-DSA-87 in release N, and the author procedure deletes the P-256 signer (T1.6). An instance option refuses a signed entry timestamp as a verified time (T1.18). The posture is logged under every profile with warnings for each use of a 256-bit curve (T1.17). Release signing adds a P-384 signature (T1.10). P-384 is not added as an interim algorithm for registry keys (D2).
- **Stored rows.** Stored-row signatures follow the key, so no release rewrites stored values for SHA-384, `stored-rows` and the `podium verify` fallback are removed, and N+1 is no longer a migrating release. `sha384:` pins resolve through an index filled on demand and ship in release N.
- **Audit.** SHA-384 links appear only under `cnsa2`, in `audit-event.v2` records, and a rewrite keeps each record's algorithm. The default audit switch (former T2.3) is removed.
- **Profile.** Protocol-fixed hashes are reported *by protocol* from a closed list that names the Postgres password methods; `git-objects`, `webhook-receiver`, and `stored-rows` are removed. The `:cnsa1` level stays for TLS surfaces and `attestation`, with a definition that excludes TLS 1.2, SHA-256, and RSA leaves. The SSH CNSA 1.0 lists, `PS*`, and P-384 Sigstore instances (former T1.7) are removed. The registration-time check is removed. The posture has one state per surface, including *no cryptography* for unsigned producers. The SDKs refuse any TLS surface that is not excepted, and the TypeScript per-surface agents move to T3.4.
- **Outbound policy.** Third-party transports are replaced only under `cnsa2`. One transport serves one surface. Postgres resolves through `pq.NewConfig`, including the service file. The static check covers more constructors.
- **Shipped and stale.** T1.3, T1.13, the record negotiation, the lock floor refusal, the rollback floors, and both listed defects shipped in 0.8.0. T1.12 is already implemented. Release N is 0.9.0 with issue #345, so the `/2` rules are removed and registries upgrade first. The extension of `config.store_from_newer_release` is unnecessary.
- **Smaller.** The context strings need no SPI change. `podium verify --self-test`, `<stem>.sha384`, and `--signature-format` are removed. The plan digest moves to SHA-384. The FIPS build moves to Tier 3. The SSH rows record x/crypto's ML-DSA keys. The rollback table gains the client minimum, the layer-verification setting, and cached records.

## 2026-12-07, plan revision 19

- **CNSA 2.0 by default for what Podium controls.** The audit chain moves to `audit-event.v2` for every deployment (T2.4, former T1.14), the lock `package_digest` moves to `/2` in release N (T2.3), and the erasure tombstone follows the record's schema version. Release N+1 is removed, because nothing remains for it.
- **TLS groups.** Podium's own clients keep `SecP384r1MLKEM1024` in Go's default list under every profile, a test pins it, and the reference front end offers it. The SDKs' runtime group lists are recorded in T3.4.
- **Sigstore.** The ecosystem row records the 2026-10-02 post-quantum announcement and cosign's ML-DSA-44 first step, and T3.5 accepts Sigstore post-quantum bundles under `cnsa2` only with ML-DSA-87.

## 2026-12-07, plan revision 20

Revision 20 applies a convergence review of revisions 18 and 19. The security and simplification reviews found nothing important, and record version 4 held against the released code.

- **Audit.** A new audit file is v2 and an existing file stays v1 until its operator starts a new one, because the registry and `podium-mcp` share `~/.podium/audit.log` across releases, a 0.8.0 writer appends v1 after v2, and a 0.8.0 retention pass rewrites v2 records with SHA-256. The rollback repoints the destination in the same change that starts 0.8.0. Tombstones are SHA-384 everywhere from release N, including the change-event log.
- **Rotation.** Every consumer upgrades before the rotation, whatever its verification policy. While the signing key is ML-DSA-87, the built-in client minimum is release N, which keeps the 0.8.0 promise about retired record versions. Every version 3 rule applies to version 4, and the entity tag covers the served version.
- **TLS groups.** Go sends key shares for `X25519MLKEM768` and `X25519`, so a server selects `SecP384r1MLKEM1024` only when it ranks the group in a tier of its own; the documentation gives that configuration. Node 22.22 bundles OpenSSL 3.5.4, so the TypeScript SDK's TLS work moves to Tier 1 (T1.21) and only Python stays in Tier 3.
- **Digests.** The lock records `/2` where the accepted subject lists it. The `content_digest` column becomes an in-process cache. The plan digest uses the tag `/3`. `sha384:` pins and the lock change move to Tier 1 (T1.19, T1.20).
- **Attestation.** `timestamp: required` joins the policy key, is implemented in both SDKs, acts as a floor across sources, and has a rollback row.
- **Removed.** The webhook secret length check, the P-256 CA posture row and its open question, T3.3, the exit-status change of T1.5, raw ECDSA normalization in T1.6, and the Rekor row of the *by protocol* list.
- **Smaller.** The CNSA 2.0 claim names its exceptions. Entra cannot reach `identity:cnsa1`. The `known_hosts` hash is HMAC-SHA1. Rollback rows for `sha384:` pins, `timestamp: required`, SMTP `required`, and ML-DSA-87 signatures read by 0.8.0. The #345 items state what the issue holds.

## 2026-12-07, plan revision 21

Revision 21 applies a full review of revision 20 from the security, backward-compatibility, and simplification angles.

- **Client minimum dropped.** A built-in minimum that follows the signing key would refuse startup wherever an operator minimum is below it, could not be computed before the key loads, and would refuse source builds. Record version 4 alone gives 0.8.0 clients the upgrade notice, and the 0.8.0 promise about retired record versions is reworded on `main`. A registry with signing off serves version 3 unsigned.
- **Audit chain per deployment.** The chart's default `stdout` destination has no file, so the file-based rule of revision 20 would have switched every chart install at upgrade. `PODIUM_AUDIT_SCHEMA` now sets the version, defaulting to `2` for a new deployment and `1` for an existing one through a marker in the store; `cnsa2` requires `2`. A later release makes v2 the default for every deployment. A verifier reports a version going backwards, and a rewrite's gap and closing records take the file's highest version.
- **TLS.** A surface excepted at `:cnsa1` also offers P-384. The TypeScript SDK keeps the global `fetch` under `default`; under `cnsa2` its check runs on `secureConnect` and a caller's `fetcher` is refused unless excepted. The Entra statement depends on its leaf key type.
- **Attestation.** `timestamp` joins the policy key only when `required`, the `public-good` setting is named, and a committed policy file with it breaks 0.8.0 teammates.
- **Digests.** A `sha384:` pin resolves among versions the caller can see, a candidate that fails admission is refused with its error, and the cache leaves the spec. The re-sign planner reads bodies before checking an ML-DSA-87 envelope. The plan digest frames a fixed number of values per row.
- **Process.** Spec-only commits and reviewed implementation pull requests replace the change-proposal pipeline. `RollbackFloor` stays 0.8.0. Issue #345 is cited for what it states, and whether 0.9.0 stops serving version 2 is an open question.
- **Smaller.** D6 has three rows. The SDK surface names add `signing` and `content-pin`. JWKS warnings and the signed-entry-timestamp line move to the log. Client certificate keys join the curve warnings. An unanchored audit chain has its own posture label.

## 2026-12-07, plan revision 22

Revision 22 applies a full review of revision 21.

- **0.7.0 clients.** An ML-DSA-87 registry serves version 4 to every request, and a 0.7.0 client reads no record version, so it reported tampering. Release N stops serving version 2 and sets the built-in `cli` and `sdk` minimums to 0.8.0 as fixed release values, which closes open question 8. The 0.8.0 promise is reworded in the spec-only commit, where it also appears in §4.7.10, §7.2.3, and the HTTP reference.
- **Audit.** The marker `audit-schema-2` lives in the deployment-marker table, is recorded before the first ingest on a store with no manifest row, only rises, is recorded by `PODIUM_AUDIT_SCHEMA=2` and `cnsa2`, and is copied by `migrate-to-standard`. `podium-mcp` writes v1 unless configured, so it no longer switches at upgrade. A writer raises its version to the record it chains from, the verifier compares each record with the one its `prev_hash` names, and a rewrite re-chains under the file's highest version. A shared file such as `~/.podium/audit.log` verifies when writers of different versions interleave.
- **TypeScript SDK.** The agent honors proxies through `proxyEnv`; the check runs when the socket is assigned if the handshake is complete, which covers proxy tunnels where `secureConnect` never fires. Per-call fetchers are refused under `cnsa2` unless excepted. The agent is imported dynamically. One `OPENSSL_CONF` file gives both SDKs the CNSA group under `default`.
- **SDK rules.** SDKs refuse `:cnsa1` on their TLS surfaces and ignore unknown names. The known-answer test and the self-test API are replaced by a capability check.
- **Smaller.** `timestamp: required` is turned on after every replica runs release N. A failing candidate no longer blocks a `sha384:` pin that another version matches. Only the registry and `podium-mcp` log the posture table; JWKS warnings fire once per key ID; SSH agent keys warn at first use; *unanchored* is a listed state. The rollback-floor exception and the minimums exception are recorded for the release prep. The CNSA claim names the protocol-fixed MACs.

## 2026-12-07, plan revision 23

Revision 23 applies a full review of revision 22. No finding was important.

- **Client floor.** A request that names no version receives the version the signing key selects, and T2.5 classifies the minimums and the end of version 2. The floor admits a release part of 0.0.0, so source-tree SDKs keep working. A 0.7.0 SDK with a program-set client name passes the floor and reports `content_hash_mismatch`, which the upgrade notes state. An operator minimum below 0.8.0 for `cli` or `sdk` is a **Required:** item. The spec-only commit rewords the spec and the T1.4 pull request the documentation.
- **Audit.** The marker is decided when the store opens, before the audit stream, with an empty-store test that also requires no `rollback-floor/` record; a registry raised by its file records it; `migrate-to-standard` sets or clears it; rollback and restore behavior are stated. The v2 schema admits a 64-digit `prev_hash` that names a v1 record, and per-version schema checks replace the separate regression rule. `schema_version` is hashed, so a relabeling rewrite records a superseded head. `podium-mcp`'s v1 default is a named exception and logs no warning.
- **`sha384:` pins** use the same candidate set as `sha256:` pins.
- **TypeScript SDK.** The check allowlists key and signature-algorithm OIDs read from the certificate bytes, because Node 22.22 exposes no ML-DSA key type; it tests for a peer certificate to decide its timing; the agent uses a proxy only when the global `fetch` would; the SDK refuses `cnsa2` when `node:https` cannot load; each fetcher's surfaces are named.
- **Smaller.** ML-DSA-87 author signers need the SDK runtime requirement. Only `podium-mcp` warns about a key set with both algorithms; `podium version` reports the profile. D6 drops a duplicate sentence and a duplicated row clause. The revision 22 decisions are recorded, superseded entries are marked, and open question 8 is closed.
- **Not applied.** A single `timestamp` setting per side (T1.18) is declined, because a deployment can keep an operator-defined instance relaxed while `public-good` is strict. The Levels column of the exception table stays, because the exceptions to the general rule would otherwise need listing anyway.

## 2026-12-07, plan revision 24

Revision 24 applies a full review of revision 23. The backward-compatibility and simplification angles were clean; the security angle had two moderate findings.

- **TypeScript check.** It reads `getPeerCertificate(true)` only, because `getPeerX509Certificate()` can be read once per socket and returns no issuer chain; it runs on a reused keep-alive socket; the P-384 branch is gone; the proxy follows `https.globalAgent`; the SDK refuses `cnsa2` on runtimes other than Node.
- **Shared audit files.** A 0.8.0 `podium-mcp` appending v1 after a new registry's v2 records is reported as a version regression, distinct from a broken link, and verification continues past it; upgrading such a `podium-mcp` with the registry is a **Required:** item. A `podium-mcp` set to v2 on a shared file moves the registry to v2, which is stated.
- **Marker timing.** The marker is recorded with the first `rollback-floor/` record any command writes, so a refused start records none and a pre-start `sign-stored-rows` or `layer-keys migrate` does not make a new store look upgraded.
- **Serving rule.** A release-N registry serves every request the version its key selects, whatever the request names, which covers reserved forms, repeated header lines, and out-of-range values; spec §11's record-version tests change with it, and scripts that read version 2 are a T2.5 compatibility note.
- **Smaller.** The 0.0.0 rule applies to every minimum and needs only the TypeScript case. The lock value's prefix distinguishes `/1` from `/2`. T2.1's tier exception is stated. The tombstone change and the scripts that read version 2 get upgrade-note and changelog items, and the ML-DSA author runtime requirement joins the author procedure.

## 2026-12-07, plan revision 25

Revision 25 applies a full review of revision 24. The simplification angle had no important or moderate finding; the security and backward-compatibility angles had moderate findings only in the TypeScript SDK's `cnsa2` TLS check.

- **TypeScript SDK TLS.** Each of the last three reviews found a new hole in the per-connection check: a certificate API that can be read once, session resumption that hides the certificate, an issuer chain that Node assembles by name rather than by the signatures it verified, and a proxy setting that Node 22 does not expose consistently. Node's TLS API does not expose the verified chain, so the TypeScript SDK now refuses non-excepted TLS surfaces under `cnsa2`, as the Python SDK does, and per-connection CNSA TLS in the SDKs moves to Tier 3 (T3.4). T1.21 is removed. The user chose this on 2026-12-07.
- **Audit.** The marker is written in the same transaction as the first `rollback-floor/` record, which on a fresh store is the `MigrateKeys` transaction; the empty-store test looks for any data-migration record, so an empty 0.7.0 store that upgrades directly stays v1; `sign-stored-rows` opens the store first. A version regression records one `audit.version_regressed` event, keeps checking the record, and lets a broken link take precedence. Sharing `~/.podium/audit.log` needs `PODIUM_AUDIT_SINK=default`, and 0.8.0 `podium admin retention` and `erase --local` are named. The audit mechanism moves from T2.4 into D4.
- **Smaller.** Revision 24's decisions are recorded. A failing `sha384:` candidate's error is chosen deterministically. The serving rule, tombstone, and 0.0.0 rule reach the write-up and the changelog lists.

## 2026-12-08, plan revision 26

Revision 26 applies a full review of revision 25. The security and simplification angles were clean; the backward-compatibility angle had one moderate finding.

- **Ed25519 over `sha384:`.** 0.8.0 lets `podium sign --content-hash sha384:` sign under an Ed25519 key, and release N refuses it, so the refusal is announced as a backward-incompatible change with a **Required:** item, and `podium verify` keeps verifying the envelopes 0.8.0 made, with a warning.
- **SDK refusal.** T1.8 owns the refusal for both SDKs, with a test each; the refusal covers URLs learned at run time and redirects, which the SDKs follow themselves.
- **Audit.** The marker joins whichever command writes the first floor record, `sign-stored-rows` included; a version regression is recognized after a restart by its event; pre-0.5.0 empty stores are named.
- **Smaller.** The consumer recipe and shared-file guidance in the write-up match the SDK rule and every form of `PODIUM_AUDIT_SINK` that names the default file; **Required:** markers follow the definition; open question 9 cites D4.
- **Not applied.** Carried count and wording nits from earlier rounds that change no rule are left for the editing pass of the spec-only commit.

## 2026-12-08, plan revision 27

Revision 27 applies the minor findings of a full review of revision 26, in which all three angles reported no important or moderate finding.

- **Redirects.** The SDKs drop credentials on any change of origin or scheme, apply the Fetch method rules, stop after 20 hops, and keep the original surface, under `cnsa2` only; caller-supplied fetch functions are refused there unless their surfaces are excepted; an `https://` proxy counts as TLS.
- **Signing.** The Ed25519 `sha384:` refusal sits in the artifact-signature path, T1.5 owns it, and an operator whose 0.8.0 registry signed `sha384:` values supplied by another party rotates the key.
- **Audit.** An offline rewrite with the v2 setting raises a registry that writes the file; a regression-only file verifies with a warning and appends no gap event; a test covers `sign-stored-rows` on a fresh store.
- **Write-up.** The SDK table and recipe carry the redirect rule and `sigstore`; `--audit-path` reaches every shared-file passage; the Ed25519 checklist item moves to after the upgrade.

## 2026-12-08, plan revision 28

Revision 28 applies a verification pass over revision 27.

- **`sha256:` under ML-DSA-87.** Revision 27 refused `podium sign --content-hash sha256:` under an ML-DSA-87 key, which would break the documented form on every new registry and after every rotation, and contradict an existing end-to-end test. The refusal is removed: the `--content-hash` form signs the value it is given, and the ML-DSA-87 artifact context separates it from a delivery signature. Only the Ed25519 `sha384:` refusal remains.
- **Redirects.** Under `cnsa2` an `https` to `http` redirect is refused, and so is a cross-origin 307 or 308 for a request with a body. Process-wide transports (a global undici dispatcher, Node's environment-proxy mode with an `https://` proxy, and a Python opener installed process-wide) make the SDKs refuse `cnsa2`.
- **Smaller.** The regression-only rule drops a command that does not exist. The Ed25519 checklist item splits into a `sha256:` move before the upgrade and an optional ML-DSA-87 move after it. T1.8 lists the SDK transport rules. A skew row covers a 0.8.0 registry whose file a 0.9.0 offline rewrite raised.

## 2026-12-08, plan revision 29

Revision 29 applies a verification pass over revision 28.

- **`--content-hash` round trip.** D4's stored-row rule now covers stored rows and the `<artifact>` form only; the `--content-hash` forms sign and verify the value they are given under either key type, so a `sha256:` signature made under an ML-DSA-87 key verifies. Under `cnsa2` a `sha256:` value there needs `content-pin`.
- **Process-wide transports.** The undetectable checks are replaced: the Python SDK uses its own opener under `cnsa2`, the TypeScript SDK refuses Node's environment-proxy mode with an `https://` proxy, and the documentation states that a `cnsa2` process installs no global dispatcher that changes TLS or proxies.
- **Smaller.** The key-rotation instruction for 0.8.0 `sha384:` envelopes is its own checklist item; the offline-rewrite skew row names `--local` and `--audit-path`.

## 2026-12-08, plan revision 30

Revision 30 applies the minor findings of a verification pass over revision 29, which found nothing important or moderate.

- **Corrections.** The write-up no longer says `podium verify` refuses an Ed25519 `sha384:` envelope; only `podium sign` refuses one. D4's admission sentence is replaced by the fact that no Podium path stores a `--content-hash` envelope.
- **TypeScript env-proxy rule.** It defines how the mode is detected, falls back to `HTTP_PROXY` as Node does, and refuses per non-excepted TLS surface like the other SDK rules.
- **Smaller.** The key-rotation item is advisory, covers a rotation to a new Ed25519 key while 0.8.0 consumers remain, and says the hazard ends when each consumer drops the old key; `content-pin` is named where `--content-hash sha256:` scripts meet `cnsa2`.

## 2026-12-08, plan revision 31

Revision 31 applies the minor findings of a verification pass over revision 30, which found nothing important or moderate.

- **TypeScript env-proxy rule.** While Node's environment-proxy mode is on, the SDK refuses `cnsa2` when any of the four proxy variables names an `https://` proxy, which covers plain-HTTP requests and the lowercase variables that Node reads first.
- **Smaller.** The `content-pin` scope excludes keyless `podium sign`, which has no SHA-384 form; the remaining `content-pin` mentions and the Python opener row are aligned.

## 2026-12-08, revision 1 of this change

Created from plan revision 31 when the change process replaced the proposal pipeline (#465, #466). The plan's sections moved into the template: the summary became the problem and the high-level design, the cross-cutting decisions, profile model, work items, release sequencing, and the operator configuration and upgrade path of the companion write-up became the detailed design, the ecosystem status moved to `evidence/README.md`, the open questions and the owner's decisions moved to `decisions.md`, and the revision notes moved here. The duplicated exception-surface and protocol-hash tables of the write-up, and the plan's copy of the rollback table, were dropped in favor of one copy each. Design choices that the agent applied during revisions 22 to 30 without an explicit owner answer are listed as open decisions with their recommendations.

## 2026-12-09, adversarial review of the built branch

After every step was built on `change/0072-pqc-cnsa2`, four independent reviewers read the branch against the spec and the rules, by area, and reproduced each finding in an exported copy: signing and delivery records (S1, S2, S4, S5, S6), digests and attestation (S7, S11), audit, identity keys, notifications, and release signing (S8, S10, S12, S13), and the `cnsa2` profile with the SDKs (S3, S9).

- **Confirmed and fixed.** The important findings were: Go accepted a raw r‖s ECDSA signature in a key-signed bundle, which the spec forbids and the SDKs refused; a Git fetch over SSH was not refused at use under `cnsa2`; server-source `podium sync` reported a refused connection as an unreachable registry and answered offline; a Python `cnsa2` redirect carried the first hop's `Host`; the TypeScript environment-proxy rule missed forms that Node honours; the SDKs routed registry-origin fetches to `objectstore`; Postgres `verify-full` checked the first host's name on every host; §11 required an ML-DSA-87 anchor key to refuse the start; and no test pinned the refusal of a version 4 record with an Ed25519 envelope. The smaller findings covered docs, a floor write outside one transaction, a runtime-key remedy that could not work, the release job order, and missing tests.
- **Spec edits.** `ccdc1668`, `40f07c4b`, and `e110c21a` state the SSH refusal at use, the consumer rule for a refused connection, the exception trim set, the environment-proxy rule, and the anchor tests.
- **Re-review.** A fifth reviewer reran each reproduction against the fixes and checked that each regression test fails without its fix. It found five follow-ups, fixed in a second round that the coordinator reviewed.
- **Not fixed.** The TypeScript SDK's agent under `cnsa2` is open decision 31.

## 2026-12-09, owner answer on the 0.8.x patch release

The owner settled open decision 16 (now decision 14): if the curve report is confirmed, a 0.8.x patch ships the P-384 author-signer acceptance and `timestamp: required`, which are additive, and keeps every backward-incompatible change, including the refusal of Ed25519 signatures over `sha384:` values, in 0.9.0. The release sequencing paragraph of `change.md` now says so.

## 2026-12-09, owner answers on the chart front end, release signing, and the TypeScript agent

The owner settled three more open decisions:

- **13 (now 15).** No in-pod OpenSSL front end in the chart in this change.
- **18 to 20 (now 16).** Release signing proceeds as built, with AWS KMS, a fail-closed preflight, and placeholder keys, and is expected to be removed once GitHub offers a post-quantum alternative. T1.10 in `change.md` records that expectation.
- **31 (now 17).** The TypeScript SDK refuses a `cnsa2` request when a dependency replaced or patched Node's global agent. The spec edit `3ffdd749` adds §7.6.3 *Node's global agents*, and the SDK, its tests, and the SDK documentation implement it. This closes review finding D9.

The first Linux CI run of the branch (pull request #467) found two defects that macOS runs skip: the Python SDK raised `ImportError` for an ML-DSA-87 key file on cryptography before 47 (`db5518e9`), and an end-to-end test compared a record that an erasure re-chains under audit schema v2 byte for byte (`92d8b506`).
