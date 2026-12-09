# Decisions: 0072 Post-quantum cryptography: CNSA 2.0

## Open decisions

The first seven entries are design choices the agent applied while fixing review findings in plan revisions 18 to 30, without an explicit owner answer. The design in `change.md` follows each recommendation until the owner settles it.

1. Stop serving delivery record version 2 in 0.9.0 and set fixed built-in `cli` and `sdk` minimums of 0.8.0 (T2.5), because a 0.7.0 client reads no record version and would report a version 3 or 4 record as `materialize.content_hash_mismatch`.
   - Options: (a) adopt as designed; (b) keep serving version 2 to requests that name no version, and accept that 0.7.0 clients break against an ML-DSA-87 registry with a misleading error.
   - Recommendation: (a).
2. `podium-mcp` writes audit schema v1 unless `PODIUM_AUDIT_SCHEMA=2` or `cnsa2` is set, or it appends to a v2 file, because it has no store to hold the audit marker and its streams would otherwise switch at upgrade.
   - Options: (a) adopt, listed as a named exception to the CNSA 2.0 default; (b) write v2 for a new file, and accept that a new file on each CI run or log rotation switches receivers.
   - Recommendation: (a).
3. The client version floor admits a reported version whose release part is 0.0.0, so the TypeScript SDK run from a source tree (`0.0.0-dev`) is not refused by the new `sdk` minimum.
   - Options: (a) adopt; (b) refuse source-tree SDKs and set a release version in the end-to-end harness.
   - Recommendation: (a).
4. A 0.9.0 registry serves every request the version its signing key selects (3 for Ed25519, 4 for ML-DSA-87), whatever version the request names or however it names it.
   - Options: (a) adopt; (b) keep 0.8.0's per-request parsing and define each malformed, repeated, and out-of-range form separately.
   - Recommendation: (a).
5. `podium sign --content-hash sha384:` under an Ed25519 key is refused in the command's artifact-signature path, because such a signature cannot be told apart from a version 3 delivery signature; `podium verify` keeps checking the envelopes 0.8.0 made, with a warning. The `--content-hash` forms otherwise sign and verify the value they are given under either key type.
   - Options: (a) adopt, announced as backward-incompatible with a **Required:** item; (b) keep accepting it, and accept the ambiguity with delivery signatures.
   - Recommendation: (a).
6. Under `cnsa2` both SDKs refuse a request whose URL, including a discovered endpoint, a presigned URL, or a redirect target, uses TLS on a surface that is not excepted, or that goes through an `https://` proxy. They follow redirects themselves under `cnsa2` (credentials dropped on a change of origin or scheme, `https` to `http` refused, a cross-origin 307 or 308 with a body refused, at most 20 hops), refuse a caller-supplied fetch function unless its surfaces are excepted, and the TypeScript SDK refuses Node's environment-proxy mode when a proxy variable names an `https://` proxy.
   - Options: (a) adopt; (b) refuse at construction only, and accept that run-time URLs and redirects can reach TLS that no exception covers.
   - Recommendation: (a).
7. The audit chain version of a registry comes from an `audit-schema-2` marker in the data-migration table, which only rises. The marker is written in the transaction of the first rollback-floor record any command writes to a store that holds no manifest row and no data-migration record, and it is also recorded by `PODIUM_AUDIT_SCHEMA=2` (which takes no other value), by `cnsa2`, and by a registry raised to v2 by its file. A v1 record after a v2 record is reported once as `audit.version_regressed`, and verification continues past it.
   - Options: (a) adopt; (b) a setting that takes `1` or `2` with no marker, and accept that removing the setting returns a deployment to v1.
   - Recommendation: (a).
8. Whether ML-DSA-87 key-signed attestations use the Sigstore v0.3 bundle label now (T1.6), which cosign v3.1.6, sigstore-go, and `@sigstore/verify` verify today but the Sigstore plan rejects, or wait for the post-quantum bundle format (T3.5).
   - Options: (a) v0.3 now; (b) wait for the post-quantum bundle format; (c) RFC 9882 CMS signatures under a private ML-DSA-87 certificate authority.
   - Recommendation: (a), because Podium's verifiers carry the trust decision.
9. Whether the surface names need further splitting before the spec change, for example separate surfaces for presigned fetches and the registry's object store.
   - Options: (a) keep the current surfaces; (b) split `objectstore`.
   - Recommendation: (a).
10. Whether the registry exposes its posture through an endpoint in addition to the startup log.
    - Options: (a) startup log only; (b) also an operator endpoint.
    - Recommendation: (a) in 0.9.0, with an endpoint as a later change.
11. When Podium drops SHA-256 integrity digests and Ed25519 delivery keys, and with them record version 3 and the D6 read paths. Dropping the `sha256` subject requirement needs a stored `/2` package digest for every row and a hidden-version filter that matches on it.
    - Options: (a) a later change after the post-quantum Sigstore instance exists; (b) a date fixed now.
    - Recommendation: (a).
12. The name of the SHA-384 webhook signature header (T1.9).
    - Options: (a) `X-Podium-Signature-384: sha384=<hex>`; (b) a second `X-Podium-Signature` value.
    - Recommendation: (a), because a receiver that reads one header value keeps working.
13. Whether the Helm chart later renders an in-pod OpenSSL front end, so that a chart install's inbound path is CNSA 2.0.
    - Options: (a) not in this change; (b) in this change.
    - Recommendation: (a), because the earlier sidecar disabled the bind guards.
14. Whether the registry confirms, at ingest, a Rekor v1 entry that supplies a bundle's only verified time against the live log by its log index. It adds a network dependency at ingest, needs a §13.12 setting and a failure mode, and depends on the Rekor v1 read API staying available after the Rekor v1 freeze.
    - Options: (a) not in this change, with `timestamp: required` (T1.18) as the measure; (b) in this change.
    - Recommendation: (a).
15. When the later release that makes audit schema v2 the default for every deployment ships.
    - Options: (a) the release after 0.9.0, announced in the 0.9.0 notes; (b) a release chosen later.
    - Recommendation: (b), decided when the 0.9.0 upgrade feedback is in.
17. How a release that implements record version 4 reads a lock whose `delivery_record` holds 4, which no release writes (raised while building 0072.S2).
    - Options: (a) a floor N from 3 to the highest implemented version refuses every record below N, and a value above it is refused as unsupported; (b) a value from 3 to the implemented version reads as the version 3 floor; (c) keep the 0.8.0 rule that refuses every value above 3, which contradicts the 0.8.0 text naming the implemented version once a client implements 4.
    - Recommendation: (a), applied on the branch.

Entries 18 to 31 arose while building the steps on `change/0072-pqc-cnsa2`. The branch follows each recommendation until the owner settles it.

18. The key management service that holds the release signing keys of T1.10 (0072.S13).
    - Options: (a) AWS KMS, whose `ML_DSA_87` and `ECC_NIST_P384` key specs and `EXTERNAL_MU` signing mode cover both signatures, reached through the AWS CLI with GitHub OIDC federation and named in repository variables; (b) another provider with ML-DSA-87 keys.
    - Recommendation: (a).
19. What the release workflow does when the KMS keys are not configured (0072.S13).
    - Options: (a) fail closed: a preflight job compares the KMS public keys with the committed public keys and stops the release on a difference or a missing key; (b) publish without the signatures and warn.
    - Recommendation: (a).
20. Which release public keys the branch commits before the owner creates the KMS keys and the IAM role (0072.S13).
    - Options: (a) placeholder keys, which the preflight of entry 19 refuses, replaced with the real keys before the merge; (b) hold 0072.S13 until the keys exist.
    - Recommendation: (a).
21. How an empty `PODIUM_NOTIFICATION_SMTP_TLS` reads (0072.S12).
    - Options: (a) as unset, under the §13.12 white-space class rule, with a white-space value refusing startup; (b) an empty value refuses startup, as an exception to the class rule.
    - Recommendation: (a), applied on the branch; the operator table in `change.md` now says so.
22. The version of a retention or erasure rewrite, and how a verifier reads a `schema_version` above 2 (0072.S8).
    - Options: (a) the rewrite uses the higher of the file's highest version and the process's version, and a `schema_version` above 2 is a broken link; (b) the rewrite keeps each record's version.
    - Recommendation: (a), applied on the branch.
23. The details of SHA-384 digests and content pins (0072.S7): the request-binding constraint is named `content_digest`, the lock records the `/2` package digest when an accepted subject carries a `sha384` member, and the plan digest frames each row's content digest when the signing key is ML-DSA-87.
    - Options: (a) adopt; (b) revisit any of them.
    - Recommendation: (a), applied on the branch.
24. The details of the identity key rules (0072.S10): the runtime algorithm list is exact, so an unknown or lowercase algorithm refuses startup; `podium admin runtime register` refuses a key below the minimum; the JWK `alg` member binds only an `AKP` key; and only a skipped RSA key below 2048 bits is logged.
    - Options: (a) adopt; (b) revisit any of them.
    - Recommendation: (a), applied on the branch.
25. The removal of `require_layer_verification` with the end of record version 2 (0072.S6): the environment variable, the SDK argument, the `sync.yaml` key, and the MCP flag are removed, and a user or machine `sync.yaml` that still sets the key refuses to start, with a **Required:** upgrade-notes item.
    - Options: (a) adopt; (b) keep the key as an ignored setting for one release.
    - Recommendation: (a), applied on the branch.
26. The details of the key-based author signers (0072.S11): `podium attest check` treats every Sigstore instance as `optional`, so it can pass a layer that a registry with `timestamp: required` refuses; an imported signature is read as raw bytes; and an SDK checks for ML-DSA-87 only when a rule above `none` names an ML-DSA-87 signer.
    - Options: (a) adopt; (b) make `podium attest check` read the instance options.
    - Recommendation: (a), applied on the branch.
27. The details of the `cnsa2` profile (0072.S9): a malformed setting is `config.invalid`; exceptions are validated under `default`; `podium version` never fails; the registry refuses a `sha256:` pin with `400 materialize.crypto_profile_violation` and a batch error entry; `podium sign` and `podium verify` exit 2 for a key violation and 1 for a `sha256:` value; the outbound policy is one process-wide value set at start.
    - Options: (a) adopt; (b) revisit any of them.
    - Recommendation: (a), applied on the branch.
28. How the registry reports a bundle that the `cnsa2` profile refuses for a missing `sha384` subject digest, since the §4.7.11 refusal-reason list was closed (0072.S9).
    - Options: (a) reuse `signature`; (b) a new reason `crypto_profile`, last in the list; (c) refuse it without a reason.
    - Recommendation: (b), applied on the branch.
29. What the web UI sign-in does with an ML-DSA-87 access token, which is larger than a browser cookie holds (raised while building 0072.S10). Today the browser drops the cookie and the session stays anonymous.
    - Options: (a) refuse the sign-in with a clear message in §6.3.4, in a later change; (b) store the token server-side in this change.
    - Recommendation: (a); the branch documents the limit.
30. How the spec treats peers whose certificate chains are all ML-DSA-87 (raised while building 0072.S9). Go 1.27.4 lists ML-DSA in `signature_algorithms` and leaves it out of `signature_algorithms_cert`, so an OpenSSL 3.6 server with an ML-DSA-87 CA refuses the handshake, and in practice a peer needs a P-384 CA and the `:cnsa1` exception.
    - Options: (a) state the limit in the documentation and in T3.1, and lift it when Go advertises ML-DSA for certificates; (b) add a spec note in §13.12 now.
    - Recommendation: (a); the branch documents the limit and its tests pin it.
31. Which agent the TypeScript SDK's `cnsa2` requests use (raised by the review of 0072.S9). Today they use Node's `https.globalAgent`, which a dependency can replace. Under `NODE_USE_ENV_PROXY=1` the global agent carries Node's environment proxy and a new `https.Agent` does not, so an explicit agent changes whether requests go through the proxy, which the spec does not settle.
    - Options: (a) keep the global agent; (b) an explicit agent without the proxy; (c) an explicit agent that carries the environment proxy exactly when Node's global agent does, with a test-only certificate injection.
    - Recommendation: (c), in a follow-up; the branch keeps (a).

## Decisions

1. Changes are classified by backward compatibility and ecosystem compatibility only. Owner, 2026-12-03, this session (https://claude.ai/code/session_013fHJ7MPNbQ3Tx7hXAhBZHG): "It doesn't matter if something has been built or if it's in the spec, the only considerations for prioritizing and classifying the changes should be: 1. Backwards compatibility 2. Ecosystem compatibility."
2. A runtime floor such as a newer Node release is acceptable. Owner, 2026-12-03, this session: "Ok if we need node >= 20 or any other version."
3. Authors may sign attestations outside Podium (the external signing flow of T1.6). Owner, 2026-12-03, this session: "yes"
4. The `cnsa2` profile constrains cryptographic algorithms only and does not force TLS, signature verification, or binds. Owner, 2026-12-04, this session: "ok, let's make these changes. Would it make sense to have another setting to optionally refuse fallback-capable modes?"
5. `PODIUM_NOTIFICATION_SMTP_TLS` is added (T1.16). Owner, 2026-12-04, this session: "1. yes"
6. Delivery record version 3 takes the SHA-384 values in 0.8.0, as a pull request separate from option B (shipped in 0.8.0). Owner, 2026-12-04, this session: "let's fold it into 0.8.0, but as a separate PR from option B, which is almost done."
7. ML-DSA-87 delivery signatures use record version 4, chosen by the registry's single signing key; ML-DSA-87 is the default for new keys in 0.9.0; the attestation hardening (T1.6, T1.18) ships in 0.9.0; the posture is logged under every profile with 256-bit elliptic-curve warnings and no refusals under `default`; ECDSA P-384 is not an interim algorithm for registry keys; protocol-fixed hashes are reported *by protocol* from a closed list; stored-row signatures follow the key; the 0.8.0 rollback floors replace an extension of `config.store_from_newer_release`; the `:cnsa1` level stays for TLS surfaces, `identity`, and `attestation`; there is no registration-time check; third-party transports are replaced only under `cnsa2`. Owner, 2026-12-07, this session: "go with your recommendations."
8. 0.9.0 is CNSA 2.0 by default for everything Podium controls. Owner, 2026-12-07, this session: "ok, then 0.9.0 should with cnsa2 for everything Podium controls."
9. The lock `package_digest`, the erasure tombstone, and the plan digest move to SHA-384 in 0.9.0; existing Ed25519 keys are rotated by their operators, with a startup warning; outbound webhooks keep the SHA-256 header beside the SHA-384 header; Podium's own TLS clients keep `SecP384r1MLKEM1024` in their group list without making it the first key share. Owner, 2026-12-07, this session: "go with your recommendations. W.r.t. the TLS group preference: does that mean no CNSA hybrid group at all, or just not as the first offering? I think we probably need to support it"
10. The TLS client keeps Go's key shares, and the documentation gives the server configuration that selects `SecP384r1MLKEM1024` and AES-256-GCM. Owner, 2026-12-07, this session: "1-3: go with your recommendations"
11. The change-proposal pipeline is not used for this work. Owner, 2026-12-07, this session: "We will not use the change-proposal pipeline"
12. The built-in client minimum that follows the signing key is dropped; the audit chain version is set per deployment, with a note to switch every deployment in a later release; the TypeScript SDK keeps the global `fetch` under `default`, with `node:https` only under `cnsa2`. Owner, 2026-12-07, this session: "1. drop it 2. ok but we should make a note to switch at a later version 3. ok"
13. Under `cnsa2` the TypeScript SDK refuses non-excepted TLS surfaces, as the Python SDK does, and per-connection CNSA TLS in the SDKs is Tier 3 (T3.4). Owner, 2026-12-07, this session: "(a)"
14. If the curve report is confirmed, a 0.8.x patch release ships the T1.6 acceptance of P-384 author signers and T1.18, which change nothing for an operator or a consumer that does not use them. The refusal of Ed25519 signatures over `sha384:` values stays in 0.9.0, because it breaks `podium sign` invocations that 0.8.x accepts. Owner, 2026-12-09, this session (https://claude.ai/code/session_013fHJ7MPNbQ3Tx7hXAhBZHG), answering open decision 16: "ok as long as it doesn't break anything in 0.8.x"
