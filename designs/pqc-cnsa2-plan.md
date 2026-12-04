# Post-quantum cryptography: CNSA 2.0 plan

| Field | Value |
|:--|:--|
| Status | Draft, revision 1 |
| Date | 2026-12-03 |
| Branch | `design/pqc-cnsa2-plan` |
| Base | `origin/main` at `e0f9934b`, Go 1.27.4 |
| Scope | Every signature, key exchange, digest, MAC, and TLS connection that Podium creates, verifies, or depends on, in the Go module and in the Python and TypeScript SDKs |
| Review | Pending |

## Summary

Podium uses classical public-key cryptography on every surface. The registry-managed key, the delivery signature, and the audit anchor use Ed25519. Sigstore keyless signing and key-based author attestation use ECDSA P-256. Identity tokens are verified under RSA, ECDSA, or Ed25519. Every digest is SHA-256. Outbound TLS uses the Go defaults, which negotiate the `X25519MLKEM768` hybrid group. None of these meets CNSA 2.0.

The plan moves every signature that Podium both creates and verifies to ML-DSA-87, moves every digest that Podium defines to SHA-384, and routes every outbound connection through one TLS policy. It adds an opt-in `cnsa2` crypto profile that sets the CNSA 2.0 defaults on every surface, lets an operator name exceptions per surface, and reports the resulting posture at startup. External parties that cannot produce or verify CNSA 2.0 algorithms today, such as SaaS identity providers, GitHub, and the Sigstore public-good instance, become documented exceptions rather than reasons to delay the surfaces Podium controls.

Changes are ranked on two axes only: backward compatibility and ecosystem compatibility. Whether a surface is already built or already specified does not affect its rank.

## Requirement

The NSA Commercial National Security Algorithm Suite 2.0 sets these algorithms:

| Function | CNSA 2.0 | CNSA 1.0 interim |
|:--|:--|:--|
| Key establishment | ML-KEM-1024 (FIPS 203) | ECDH P-384, or RSA or DH of at least 3072 bits |
| Signatures | ML-DSA-87 (FIPS 204) | ECDSA P-384, or RSA of at least 3072 bits |
| Software and firmware signing | LMS or XMSS (SP 800-208) preferred, ML-DSA-87 allowed | as above |
| Hashing | SHA-384 or SHA-512 | SHA-384 |
| Symmetric encryption | AES-256 | AES-256 |

Ed25519, X25519, ECDSA P-256, ML-KEM-768, ML-DSA-44, ML-DSA-65, SHA-256, and AES-128 do not qualify. For hybrid TLS key exchange, only `SecP384r1MLKEM1024` combines components that both meet CNSA strength. The NSA does not require hybrid constructions, permits them during the transition, and expects products to accept only CNSA 2.0 algorithms as they mature.

The NSA advisory "Immediate Actions to Push Toward Post-Quantum" (PP-26-4956, 2026-12-02) asks owners, operators, and vendors of National Security Systems to inventory their cryptography, move TLS to version 1.3 with post-quantum settings, stand up post-quantum certificate authorities, re-sign software with approved algorithms, and build algorithm agility into new designs. It keeps the existing dates: new acquisitions support CNSA 2.0 from 2027-01-01, equipment that cannot is phased out by the end of 2030, and CNSA 2.0 is in exclusive use by the end of 2031. The FAQ v2.0 table placed software signing on the shortest schedule, with exclusive use by 2030.

CNSA 2.0 binds National Security Systems and the vendors that supply them. Federal systems outside that scope follow NIST IR 8547, which deprecates quantum-vulnerable algorithms in 2030 and disallows them in 2035. The advisory details in this section come from secondary coverage, because the primary documents on nsa.gov and media.defense.gov refused automated retrieval.

The reading of "supports CNSA 2.0" that this plan targets is that Podium can be configured to use only the approved profile, and that it reports every surface where a dependency prevents that.

## Classification

Each change carries two ratings.

**Backward compatibility** describes what an existing deployment experiences when the change ships with its proposed default.

| Rating | Meaning |
|:--|:--|
| none | Additive. No configuration, data, or peer changes. A change that refuses only a misconfiguration or a key that is already unsafe is also rated `none`. |
| config | An operator regenerates a key or changes a setting. No stored data is rewritten. |
| migration | Stored data is rewritten or re-signed by a Podium tool. |
| wire | A consumer or peer older than the change refuses the new format. The rating notes whether old and new coexist during a transition. |

**Ecosystem compatibility** describes whether the external parties that the surface depends on can produce or verify the algorithm today: `available`, `partial` (experimental, version-gated, or available for self-hosted peers only), or `blocked`.

The tiers combine the two ratings.

| Tier | Backward compatibility | Ecosystem |
|:--|:--|:--|
| 1 | none | available |
| 2 | config, migration, or wire with coexistence, on surfaces where Podium controls both ends | available |
| 3 | any | partial |
| 4 | any | blocked; documented as an exception |

## Profile model

### Enforced for every deployment

These rules apply regardless of configuration, because they reject only keys and inputs that are unsafe today.

- A verifier selects the signature algorithm from the type of the trusted key. It never selects the algorithm from a hint in the signature envelope, the bundle, or the token header beyond checking that the hint agrees with the key.
- A consumer whose verification key set holds an ML-DSA-87 key requires an ML-DSA-87 signature. This rule stops an attacker who can forge a classical signature from stripping the post-quantum one.
- Each ML-DSA signature carries a context string that names its purpose, so a signature made for one purpose never verifies for another.
- A signer or verifier refuses a digest whose algorithm tag it does not recognize or whose length does not match the tag.
- Identity-provider and runtime keys meet a minimum size: RSA keys of at least 2048 bits, and ECDSA keys whose curve matches the algorithm (`ES256` with P-256, `ES384` with P-384, `ES512` with P-521).
- Every outbound connection is built from one TLS policy, so no client bypasses the configured profile.

### Configurable, with the current behavior as the default

Each surface gets one setting, with a §13.12 entry and a default that leaves existing deployments unchanged. Examples are the algorithm of a newly generated signing key, the digest algorithm of new writes, the minimum outbound TLS version, the accepted JWS algorithms, and the HMAC algorithm of each outbound webhook receiver.

### The `cnsa2` profile

`PODIUM_CRYPTO_PROFILE` takes `default` or `cnsa2`, with `default` as the default.

- The profile sets the default of every per-surface setting. An explicit per-surface setting overrides the profile for that surface only and is recorded as a named exception.
- At startup the process logs a posture table that lists each surface as compliant or as an exception, with the setting or the external dependency that caused the exception. `podium config show` prints the same table.
- A `cnsa2` process that cannot reach a required peer under the profile fails at startup with an error that names the exception setting, as the existing startup checks do.
- `podium admin crypto check` lists every key, stored row, attestation policy, trust root, and configured peer that the profile would refuse, so an operator can review the effect before enabling it.
- Each process reads its own profile. The registry never pushes a profile to consumers, because consumer-side verification exists to protect consumers from the registry.

A single all-or-nothing switch was rejected. Against current peers it refuses every SaaS identity provider, GitHub, AWS S3, managed Postgres, SaaS embedding providers, the Sigstore public-good instance, and every browser, so an operator who enables it cannot run and turns it off. Per-surface settings without a profile were also rejected, because they produce a mixed posture with no single statement of which surfaces comply.

## Cross-cutting decisions

### D1. One algorithm-agility mechanism for Podium signatures

Every Podium-defined signature format follows the same rules.

- Every key value names its algorithm. Key files, `PODIUM_SIGNATURE_VERIFY_KEY`, SDK key lists, and the anchor key file carry an algorithm tag such as `ml-dsa-87:<base64>`. Attestation public keys are already self-describing SPKI values.
- Every envelope carries a `signatures` list whose entries hold `alg`, `key_id`, and `signature`. The `alg` and `key_id` members are unauthenticated hints.
- The verifier takes the algorithm from the trusted key, applies the accepted-algorithm policy of its profile, and applies the downgrade rule from the enforced list.
- ML-DSA signatures use per-purpose context strings: `podium/artifact/v1`, `podium/delivery/v1`, and `podium/audit-anchor/v1`. The context strings remove the residual risk that §8.6 accepts today, where an anchor signature and an artifact signature over the same bytes verify interchangeably.
- The signed message frames the digest algorithm with the digest, for example `frame("sha384") || frame(digest)`, so a change of digest algorithm never reinterprets an existing signature.
- `key_id` is computed over an encoding that includes the algorithm, so identifiers of keys of different algorithms cannot collide.

### D2. ML-DSA-87 for every online signer

The registry signs at ingest, at the §13.4 rewrite, and on every response, and every replica that serves one store holds the same key file. LMS and XMSS keep per-signature state that must never repeat. A shared key file and the documented repair path of restoring the key file from backup both reuse one-time keys. ML-DSA-87 is stateless, and Go 1.27 provides it in `crypto/mldsa` with no new dependency. LMS or XMSS is considered only for Podium's own release signing with an HSM that tracks state (T3.5).

Measured on an Apple M3 Pro with Go 1.27.4, ML-DSA-87 signs in about 0.41 ms and verifies in about 0.15 ms. A base64 envelope grows from about 120 bytes to about 6.2 KB.

### D3. Parallel signatures during the transition

Podium does not adopt composite signatures. The NSA does not require them, Go has no composite implementation, and the composite that OpenSSH ships is based on ML-DSA-44, which is below CNSA strength. During a transition an envelope carries independent signatures in the `signatures` list. A consumer that holds only a classical key verifies the classical signature and gets no post-quantum protection, which is stated in the documentation. A consumer that holds an ML-DSA-87 key requires the ML-DSA-87 signature.

### D4. One digest-agility mechanism

- Every digest that Podium defines carries an algorithm tag. Untagged values (the audit `hash` and `prev_hash`, object-store keys, and bundle file names) are distinguished by length: 64 hexadecimal digits for SHA-256 and 96 for SHA-384.
- SHA-384 is the target. SHA-512 offers no CNSA advantage and produces longer identifiers.
- The content hash, the resource content hashes and object-store keys, the package and layer digests, and the delivery record switch together. A SHA-384 delivery hash over a record that frames SHA-256 resource hashes still binds the resource bodies with SHA-256, and the package digest reuses the resource content hashes as file digests.
- Values inside the registry are rewritten once by the §13.4 first-start rewrite. Values outside the registry, such as committed attestation bundles, `@sha256:` pins in authored manifests, committed lock files, audit history, and anchors, are accepted under both algorithms on read until the `cnsa2` profile refuses SHA-256.
- SHA-256 is not practically broken by quantum computers. Grover's algorithm reduces preimage resistance to about 2^128, and the theoretical quantum collision bound of about 2^85 is impractical. The digest change is a compliance and margin requirement, and it ranks below the signature changes.

### D5. One outbound TLS policy

Every outbound client is built from one TLS policy: `http.DefaultTransport` users, minio, lib/pq through `RegisterTLSConfig`, the OTLP exporters, the audit destinations, SMTP, go-git over HTTPS, and the SSH client configuration. Under `default` the policy reproduces the Go 1.27 defaults. Under `cnsa2` it sets TLS 1.3, the `SecP384r1MLKEM1024` group, and a post-handshake check that refuses a cipher suite other than AES-256-GCM, because Go does not let a TLS 1.3 configuration restrict cipher suites.

### D6. Exception to the pre-1.0 compatibility rule

`.claude/rules/code-best-practices.md` forbids compatibility shims and dual code paths before 1.0. Two parts of this plan need a written exception, limited in scope and removable:

- Verifiers accept both digest algorithms on read for values that the registry cannot rewrite (D4).
- The delivery envelope keeps its top-level `key_id` and `signature` members while consumers upgrade (T2.2).

The `signatures` list and the algorithm tags are the permanent agility mechanism rather than shims.

### D7. Separation from the Sigstore post-quantum stack

The Sigstore project builds its post-quantum support as a separate stack with a new bundle format whose signing paths accept only ML-DSA, and it refuses to mix classical and post-quantum algorithms in one format. Podium follows the same separation for Sigstore-format attestations. It verifies classical v0.3 bundles as today, and it adds the new bundle format as a separate verification path when the Sigstore libraries ship it with ML-DSA-87.

## Ecosystem status on 2026-12-03

| Party | Status |
|:--|:--|
| Go 1.27 | `crypto/mldsa` (ML-DSA-44, 65, and 87), ML-DSA in `crypto/x509` and `crypto/tls`, and the `SecP384r1MLKEM1024` and `MLKEM1024` groups. The default curve list prefers `X25519MLKEM768`. `crypto/mldsa` returns errors under the FIPS 140-3 Go Cryptographic Module v1.0.0 and works under v1.26.0 or later. No LMS or XMSS. |
| Python | pyca/cryptography 48 or later provides ML-DSA and ML-KEM. |
| Node.js | ML-KEM in v24.7.0. ML-DSA-44, 65, and 87 appear in the WebCrypto documentation behind OpenSSL 3.5. The first release with ML-DSA is unconfirmed. Node 22 has no ML-DSA in WebCrypto (tested locally on v22.22.0). |
| Sigstore | The design separates a post-quantum stack with a new bundle format that accepts only ML-DSA. sigstore-go v1.4.1 includes `BundleV2` and an ML-DSA keypair. Transparent signing and verification are merged and unreleased. The managed-key and PKI verifiers are not implemented. cosign plans ML-DSA-44 first, and ML-DSA-65 and ML-DSA-87 are pending in sigstore-go. A production post-quantum public-good instance is targeted for mid-2027, and the classical instance is planned to turn down in 2029 or 2030. The public-good instance issues ECDSA P-256 certificates today. |
| GitHub | Artifact attestations show no ML-DSA support. Webhooks sign with HMAC-SHA256. |
| Identity providers | Entra, Okta, Auth0, and Google publish no ML-DSA token signing. RFC 9964 registers ML-DSA-87 for JWS. |
| OpenSSH | 10.6 enables `ssh-mldsa44-ed25519` signatures and defaults to `mlkem768x25519-sha256` key exchange. Neither meets CNSA strength. `golang.org/x/crypto/ssh` offers ML-KEM-768 only. |
| Cloud endpoints | AWS, Cloudflare, and Google offer `X25519MLKEM768`. `SecP384r1MLKEM1024` support is unverified. |

## Tier 1

Every change in this tier is additive or rejects only an unsafe input, and every party it depends on can do it today.

| ID | Change | Surfaces | Spec |
|:--|:--|:--|:--|
| T1.1 | Build every outbound client from one TLS policy (D5) that reproduces the Go defaults under `default`. | `pkg/audit/transport.go`, `pkg/objectstore`, `pkg/store` (Postgres), `pkg/embedding`, `pkg/webhook`, `pkg/notification`, `pkg/identity`, `pkg/layer/source`, tracing | none |
| T1.2 | Enforce the RSA minimum and the curve binding for identity-provider and runtime keys, and add `PS256`, `PS384`, and `PS512`. | `pkg/identity/oidc_jwt.go`, `pkg/identity/runtime.go` | §6.3.2, §6.3.3 |
| T1.3 | Remove `diffie-hellman-group14-sha1` from the SSH key-exchange list. | `pkg/layer/source/git_ssh_auth.go` | none |
| T1.4 | Make the registry-managed signer and verifier refuse an unknown digest tag or a length that does not match the tag. Today `decodeContentHash` accepts any `alg:hex`, so an `md5:` value is signed as a 16-byte message. | `pkg/sign/rekor.go`, `pkg/sign/registry_managed.go`, both SDKs | §4.7.9 |
| T1.5 | Report the algorithm of every key, leaf, and trust root in the startup log, the attestation record, `podium verify`, and `podium attest check`. | `pkg/sign`, `pkg/attest`, `cmd/podium` | §4.7.11, §8.1 |
| T1.6 | Make every verifier (registry, MCP server, CLI, Python SDK, and TypeScript SDK) accept algorithm-tagged keys, the `signatures` list, ML-DSA-87 signatures with context strings, and the downgrade rule (D1). A bare base64 key keeps meaning Ed25519. | `pkg/sign`, `cmd/podium-mcp`, `sdks/podium-py`, `sdks/podium-ts`, `test/vectors` | §4.7.9, §4.7.10, §6.2, §7.6.3 |
| T1.7 | Make every verifier accept `sha384:` digests alongside `sha256:`, and make `podium attest` write both digests into each in-toto subject. | `pkg/attest`, `pkg/registry`, `cmd/podium-mcp`, both SDKs | §4.7.6, §4.7.10, §4.7.11 |
| T1.8 | Accept ECDSA P-384 with SHA-384 and ML-DSA-87 public keys for key-based author signers on the verification side. | `pkg/sign/attestation_key.go`, `sdks/podium-py/podium/_attest_bundle.py`, `sdks/podium-ts/src/attest/keys.ts` | §4.7.11 |
| T1.9 | Accept ML-DSA-87 JWS (RFC 9964) for runtime keys and OIDC tokens through a custom golang-jwt signing method. | `pkg/identity` | §6.3.2, §6.3.3 |
| T1.10 | Add `PODIUM_TLS_MIN_VERSION` for outbound connections (default `1.2`) and a per-receiver `signature_algorithm` for outbound webhooks and notifications (default `sha256`). | `pkg/webhook`, `pkg/notification`, T1.1 policy | §7.3.2, §13.12 |
| T1.11 | Document a CNSA-compliant TLS proxy configuration in front of the registry, including the AES-128 limitation of Go-based proxies, and ship a FIPS build variant built with `GOFIPS140=v1.26.0` or later. | `docs/deployment`, `Dockerfile`, `.github/workflows/release.yml` | none |

T1.6 raises the SDK dependency floors: `cryptography>=48` for the Python `verify` and `attest` extras, and a Node.js `engines` floor at the first release whose WebCrypto provides ML-DSA-87. A higher Node floor is acceptable. T1.6 is in Tier 1 only once that release is confirmed.

## Tier 2

Every change in this tier needs configuration, a migration, or an ordered rollout, and Podium controls both ends.

| ID | Change | Backward compatibility | Spec |
|:--|:--|:--|:--|
| T2.1 | Generate new registry-managed keys as ML-DSA-87 by default. Existing deployments rotate with `podium admin signing-key rotate`, which keeps the Ed25519 key on a `verify:` line, and re-sign stored rows with `sign-stored-rows`. Only the registry verifies stored signatures, so no consumer is affected. | migration, internal | §4.7.9, §13.4, §13.12 |
| T2.2 | Dual-sign delivery envelopes with Ed25519 and ML-DSA-87. Consumers add the ML-DSA-87 key and, by the downgrade rule, require it. The registry drops the Ed25519 signature and the top-level envelope members after consumers have upgraded. This reverses the existing §4.7.9 rotation order, in which consumers add a key before any process signs with it, and the spec states the order for an algorithm change. | wire, coexisting | §4.7.9, §4.7.10, §7.6.3 |
| T2.3 | Generate new audit anchor keys as ML-DSA-87. Auditors keep the retired Ed25519 public key to verify earlier anchors. The shared-key refusal compares keys across algorithms. | config | §8.6, §13.12 |
| T2.4 | Add `PODIUM_SIGNATURE_VERIFY_KEY_FILE` and an SDK file-path argument, because an ML-DSA-87 public key is 3456 base64 characters and two keys during a rotation exceed environment limits on some platforms. | none | §6.2, §7.6.3, §13.12 |
| T2.5 | Switch the content hash, resource hashes, object-store keys, package and layer digests (`/2`), and the delivery record (`/3`) to SHA-384 together under `PODIUM_DIGEST_ALGORITHM`, with the §13.4 rewrite. Ingest waits until the rewrite completes, because the immutable-version check compares stored content hashes as strings. Requires T1.7 in consumers first. | migration and wire, ordered | §4.7.6, §4.7.10, §7.2, §13.4, §13.12 |
| T2.6 | Start a new audit chain epoch under SHA-384 with a per-event algorithm tag. History is not rewritten. | none for new writes; external chain verifiers update | §8.5, §8.6 |
| T2.7 | Add `PODIUM_CRYPTO_PROFILE`, the posture table, and `podium admin crypto check`. Under `cnsa2` the profile refuses non-ML-DSA-87 signing, verification, and anchor keys, SHA-256 digests in new writes and in served values, non-CNSA key-based signers, and the outbound groups and JWS algorithms listed in Tier 3. | none by default | new §13.12 subsection |

## Tier 3

Every change in this tier depends on a party that supports the algorithm only partially.

| ID | Change | Ecosystem constraint |
|:--|:--|:--|
| T3.1 | Ship `podium attest sign --key` to produce ML-DSA-87 key-signed attestation bundles. | cosign cannot sign ML-DSA, and no standard Sigstore tool verifies an ML-DSA-87 signature in a v0.3 bundle, so these bundles need Podium to verify them. This weakens the §4.7.11 statement that standard Sigstore tools sign and verify the format. |
| T3.2 | Under `cnsa2`, restrict outbound TLS to `SecP384r1MLKEM1024` with the AES-256 check. | Works for self-hosted peers behind OpenSSL 3.5 or later. SaaS peers are unverified or do not offer the group. |
| T3.3 | Under `cnsa2`, restrict JWS to `ML-DSA-87`, `ES384`, `RS384`, `RS512`, `PS384`, and `PS512`, with RSA of at least 3072 bits. | Self-hosted identity providers and runtime issuers only. |
| T3.4 | Under `cnsa2`, require `sslmode=verify-full` for Postgres and refuse plaintext URLs to non-loopback hosts for object storage, audit, and OTLP. | Managed Postgres group support is unverified. |
| T3.5 | Publish a `SHA384SUMS` file with a detached ML-DSA-87 signature from an offline or HSM key alongside the Sigstore provenance. LMS from an HSM is an option if a customer requires it. | Users verify ML-DSA-87 with OpenSSL 3.5 or later. LMS verification tooling is sparse. |
| T3.6 | Offer an optional native TLS listener for the hop from the proxy to the registry. | A Go listener selects AES-128-GCM when a client offers it, so CNSA compliance needs a post-handshake refusal. |
| T3.7 | Verify Sigstore post-quantum bundles (D7) once sigstore-go releases transparent and managed-key verification with ML-DSA-87. | Unreleased. ML-DSA-87 is pending. |
| T3.8 | Under `cnsa2`, refuse SSH Git remotes, or apply a CNSA 1.0 SSH algorithm profile. | `golang.org/x/crypto/ssh` offers no ML-KEM-1024. |

## Tier 4: documented exceptions

These surfaces depend on parties that cannot produce or verify CNSA 2.0 algorithms. The posture table lists each one with its reason.

| Surface | Constraint |
|:--|:--|
| Sigstore keyless signing and certificate-signer attestations on public-good and GitHub | P-256 leaves, P-256 log keys, and P-256 TUF roots until the post-quantum public-good instance exists |
| Inbound webhook HMAC | GitHub, GitLab, and Bitbucket sign with HMAC-SHA256 |
| PKCE | RFC 7636 fixes `S256` |
| Git object IDs | Repositories use SHA-1, and go-git v5 reads SHA-1 only. Attestation digests carry content integrity. |
| SaaS identity-provider tokens | No major provider signs with ML-DSA or publishes P-384 keys by default |
| Browser-facing TLS served by Go | Go selects AES-128-GCM when offered, and browsers do not offer `SecP384r1MLKEM1024` |
| Rekor log hashing | The Rekor Merkle tree uses SHA-256 |

## Release sequencing

1. A proposal pipeline run stages the spec changes for D1, D4, the profile, and the Tier 1 items.
2. Release N ships Tier 1. Writes stay Ed25519 and SHA-256, and every verifier accepts the new formats.
3. Release N+1 ships T2.1 through T2.4 and T2.7. Operators upgrade consumers before switching registry keys.
4. Release N+1 or N+2 ships T2.5 and T2.6 after consumers accept SHA-384.
5. Tier 3 items ship as their constraints clear. Removing the Ed25519 delivery signature follows the fleet upgrade.

## Defects found during the assessment

- The registry-managed signer signs a digest of any algorithm and length (T1.4). Confirmed at `pkg/sign/registry_managed.go:100` and `pkg/sign/rekor.go:119`.
- `Bitbucket.Verify` in `pkg/layer/webhook/webhook.go` does not strip a `sha256=` prefix. If Bitbucket Cloud sends the prefix, every Bitbucket delivery is refused. The sender's header format needs confirmation.

## Open questions

1. Whether a bare base64 key keeps meaning Ed25519 (no break) or the algorithm tag becomes mandatory in the same release (a `config` break for every deployment).
2. Which label a Podium-native ML-DSA-87 attestation bundle carries, given that Sigstore reserves ML-DSA for its new bundle format.
3. The Node.js release floor for the TypeScript SDK, and whether browser and edge runtimes stay supported by the delivery verifier.
4. Whether new keys default to ML-DSA-87 in the release that adds support or one release later.
5. The wording of the D6 exception to the pre-1.0 compatibility rule.

## Items to verify before the proposal

- The first Node.js release with WebCrypto ML-DSA-87.
- The groups that GitHub, AWS S3, Entra, Okta, Auth0, Google, and the Sigstore endpoints accept, probed with a Go client restricted to `SecP384r1MLKEM1024`.
- The RSA key sizes in those identity providers' JWKS documents.
- The CMVP status of the Go Cryptographic Module v1.26.0.
- Whether `ConnectionState.CipherSuite` is populated when a TLS 1.3 client runs `VerifyConnection`.
- The key types of GitHub's attestation instance.
- The Bitbucket Cloud signature header format.

## Spec sections affected

§4.7.6, §4.7.9, §4.7.10, §4.7.11, §6.2, §6.3.2, §6.3.3, §6.5, §7.2, §7.3.2, §7.3.5, §7.5.3, §7.6.3, §8.1, §8.5, §8.6, §9.1, §13.4, and §13.12.
