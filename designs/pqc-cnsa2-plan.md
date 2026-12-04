# Post-quantum cryptography: CNSA 2.0 plan

| Field | Value |
|:--|:--|
| Status | Draft, revision 2 |
| Date | 2026-12-03 |
| Branch | `design/pqc-cnsa2-plan` |
| Base | `origin/main` at `e0f9934b`, Go 1.27.4 |
| Scope | Every signature, key exchange, digest, MAC, and TLS connection that Podium creates, verifies, or depends on, in the Go module, the Python and TypeScript SDKs, the release pipeline, and the Helm chart |
| Review | Revision 1 received two independent adversarial reviews (simplification and tier promotion; security and completeness) and an empirical test run. Their findings and dispositions are in [Changes in revision 2](#changes-in-revision-2). |

## Summary

Podium uses classical public-key cryptography on every surface. The registry-managed key, the delivery signature, and the audit anchor use Ed25519. Sigstore keyless signing and key-based author attestation use ECDSA P-256. Identity tokens are verified under RSA, ECDSA, or Ed25519. Integrity digests are SHA-256. Outbound TLS uses the Go defaults, which negotiate `X25519MLKEM768` where the peer supports it. None of these meets CNSA 2.0.

The plan takes the signature algorithm from the trusted key, so ML-DSA-87 fits into the existing envelope, key files, and key rotation without a new format. Operators opt in to ML-DSA-87 for the registry key and the anchor key in the first release, and the default for new keys changes one release later. Integrity digests that a verifier compares against delivered bytes move to SHA-384 in one release-bound switch, while SHA-256 values that serve only as identifiers stay as they are. Every outbound connection goes through one TLS policy whose checks run in `VerifyConnection`. An opt-in `cnsa2` profile refuses every non-CNSA configuration that the operator has not named as an exception, and it logs the resulting posture at startup.

External parties that cannot produce or verify CNSA 2.0 algorithms today become documented exceptions. They include SaaS identity providers, GitHub, AWS, the Sigstore public-good instance, and every public TLS endpoint tested. Changes are ranked on two axes only: backward compatibility and ecosystem compatibility.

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

The plan targets this reading of "supports CNSA 2.0": an operator can configure Podium to use only the approved profile, and Podium reports every surface where a dependency prevents that.

## Classification

Each change carries two ratings.

**Backward compatibility** describes what an existing deployment experiences when the change ships with its proposed default.

| Rating | Meaning |
|:--|:--|
| none | Additive. No configuration, data, or peer changes. A change that refuses only a misconfiguration or a key that is already unsafe is also rated `none`. |
| config | An operator regenerates a key or changes a setting. No stored data is rewritten. |
| migration | A Podium tool rewrites or re-signs stored data. |
| wire | A consumer or peer older than the change refuses the new format. The rating notes whether old and new coexist and whether the peer is Podium or an external party. |

**Ecosystem compatibility** describes whether the external parties that the surface depends on can produce or verify the algorithm today: `available`, `partial` (experimental, version-gated, or available for self-hosted peers only), or `blocked`.

| Tier | Backward compatibility | Ecosystem |
|:--|:--|:--|
| 1 | none | available |
| 2 | config, migration, or wire with an ordered rollout that Podium documents | available |
| 3 | any | partial |
| 4 | any | blocked; documented as an exception |

## Cross-cutting decisions

### D1. The algorithm comes from the key

- The delivery, stored-row, and anchor envelopes keep their current form, `{"key_id","signature"}`. They gain no algorithm member and no list of signatures.
- Key carriers keep their current form: the key file lines, `PODIUM_SIGNATURE_VERIFY_KEY`, the SDK key lists, and the anchor key file. A reader identifies the algorithm from the decoded length. An Ed25519 public key is 32 bytes and its private value is 64 bytes. An ML-DSA-87 public key is 2592 bytes and its private value is the 32-byte seed. An algorithm tag becomes necessary only when Podium accepts an algorithm whose lengths collide with an accepted one.
- A verifier tries each key of its set under that key's own algorithm. `key_id` stays an unauthenticated ordering hint and keeps its definition (the first 8 bytes of SHA-256 of the raw public key). A colliding `key_id` changes only the order in which keys are tried.
- A key file reader checks that an ML-DSA-87 seed derives the public key on the `public:` line, as it checks an Ed25519 private key today.
- Podium-defined ML-DSA signatures carry a per-purpose context string: `podium/artifact/v1`, `podium/delivery/v1`, and `podium/audit-anchor/v1`. The context strings remove the residual risk that §8.6 accepts today, where a verifier outside the registry that trusts one key for both purposes accepts an anchor signature as an artifact signature. Formats defined elsewhere use the empty context: JWS (RFC 9964 requires it), DSSE in Sigstore bundles (the Sigstore libraries refuse a non-empty context), and release signatures that users check with stock tools.
- The signed message stays the raw digest. The tag check of T1.3 and the different digest lengths keep a SHA-256 signature and a SHA-384 signature distinct. A future digest whose length equals an accepted one gets a new context-string version.

### D2. ML-DSA-87 for every online signer

The registry signs at ingest, at the §13.4 rewrite, and on every response, and every replica that serves one store holds the same key file. LMS and XMSS keep per-signature state that must never repeat. A shared key file and the documented repair path of restoring the key file from backup both reuse one-time keys. ML-DSA-87 is stateless, and Go 1.27 provides it in `crypto/mldsa` with no new dependency. LMS or XMSS is considered only for Podium's own release signing with an HSM that tracks state (T3.6).

Measured on an Apple M3 Pro with Go 1.27.4, ML-DSA-87 signs in about 0.41 ms and verifies in about 0.15 ms. A base64 envelope grows from about 120 bytes to about 6.2 KB. A §7.6.2 batch of 100 entries grows by about 617 KB and costs about 47 ms of signing. The §6.5 cache grows by the same amount per record.

### D3. Transition by key rotation

The switch from Ed25519 to ML-DSA-87 uses the rotation that §4.7.9 already specifies.

1. Consumers upgrade to a release that verifies ML-DSA-87 (T1.4).
2. Each consumer adds the registry's ML-DSA-87 public key beside the Ed25519 key.
3. The registry runs `podium admin signing-key rotate --algorithm ml-dsa-87`, staged across replicas as today. The Ed25519 key moves to a `verify:` line, so stored-row admission keeps admitting rows it signed.
4. `sign-stored-rows` re-signs every stored row under the ML-DSA-87 key.
5. Consumers remove the Ed25519 key. A consumer in `offline-only` mode refreshes its §6.5 cache online before removing the key, because a cached record whose signature no longer verifies is refused in that mode.

During the window between steps 2 and 5, an attacker who can forge Ed25519 can present an Ed25519-signed envelope to a consumer that still trusts the Ed25519 key. This is the risk that §4.7.9 accepts for every rotation. An Ed25519 forgery needs a cryptographically relevant quantum computer at the time of the attack, because signatures are not exposed to harvest-now-decrypt-later collection. A consumer under the `cnsa2` profile refuses an Ed25519 key at startup, which gives a compliance-bound consumer the same protection that a runtime downgrade rule would.

Revision 1 dual-signed the delivery envelope and added a downgrade rule. The reviews showed that it needed a second signing key in the key file, broke stored-row admission and offline caches, reversed the §4.7.9 rotation order, and admitted a stripping attack under a literal reading. It bought protection only for consumers that upgrade early, against an attacker who does not exist today. Revision 2 removes it.

### D4. Digests

- **Integrity digests move to SHA-384.** An integrity digest is one that a verifier compares against bytes it received or signs over. These are the delivery hash, the resource content hashes that the delivery record frames and that batch references carry, the package and layer digests that attestation subjects name, the audit chain, and the digest that the stored-row signature covers.
- **Identifiers stay SHA-256.** `content_hash`, object-store keys, `key_id`, the key-based signer identifier, attestation bundle file names, cache and revision-mark scopes, the `--plan-digest`, ETags and attestation fingerprints, and the erasure tombstone serve to name or deduplicate. A SHA-256 collision at an object-store address makes a consumer refuse the body against the SHA-384 resource hash in the signed record, so the worst outcome is a refusal. The posture lists these values as non-security identifiers. Keeping `content_hash` at SHA-256 also keeps `@sha256:` pins resolving and leaves object storage untouched.
- **The switch is release-bound.** It has no setting. The §13.4 first-start rewrite computes and stores a SHA-384 for every resource from the bytes it already reads, and re-signs stored rows over the SHA-384 digest of the content serialization. A filesystem-source sync and a server-source sync of the same release use the same algorithm, so the §7.5.3 and §11 lock equivalence holds. A consumer-computed value follows the tag of the value it is compared with.
- **Verification rule.** A verifier accepts `sha256:` and `sha384:` on read for values the registry cannot rewrite: committed attestation bundles, committed lock files, audit history, and anchors. When a value lists several digests, as an in-toto subject does, every digest the verifier recognizes must match, and the strongest one is required. Under `cnsa2` a verifier ignores `sha256` and requires `sha384`. A man in the middle can choose a SHA-256 value only where SHA-256 is still accepted, and gaining anything from that choice needs a SHA-256 second preimage.
- **Untagged values** (the audit `hash` and `prev_hash`) are distinguished by length: 64 hexadecimal digits for SHA-256 and 96 for SHA-384.
- SHA-256 is not practically broken by quantum computers. Grover's algorithm reduces preimage resistance to about 2^128, and the theoretical quantum collision bound of about 2^85 is impractical. The digest change is a compliance and margin requirement, and it ranks below the signature changes. Until it lands, an ML-DSA-87 delivery signature covers a SHA-256 digest, and the posture reports the delivery surface as not compliant.

### D5. One outbound TLS policy, enforced in `VerifyConnection`

A single policy package builds every outbound HTTP client, `tls.Config`, SMTP client, and SSH client configuration. A test fails when a non-test file outside that package constructs an `http.Client`, an `http.Transport`, or a `tls.Config`, or uses `http.DefaultClient`.

- Under `default` the policy reproduces the Go 1.27 defaults, except that the SSH configuration names its key-exchange, cipher, and MAC lists explicitly and omits `diffie-hellman-group14-sha1`.
- Under `cnsa2` the policy offers TLS 1.3 with `SecP384r1MLKEM1024` and `MLKEM1024`. Its `VerifyConnection` callback checks the negotiated version, group, and cipher suite, and the signature algorithms of the verified peer chain. The checks run in `VerifyConnection` because a library that clones the configuration can overwrite `MinVersion` and `CurvePreferences`. lib/pq does this, and it also replaces the DSN's `sslmode`, so the policy reproduces `verify-full` itself.
- Go cannot restrict TLS 1.3 cipher suites, and a Go client always offers AES-128-GCM first. A peer configured to select only AES-256-GCM (for example OpenSSL 3.5 or later with `-ciphersuites TLS_AES_256_GCM_SHA384`) negotiates AES-256-GCM with a default Go client. A Go-based TLS 1.3 server selects AES-128-GCM whenever it is offered, so MinIO, the OpenTelemetry Collector, Caddy, Traefik, and a native Podium listener cannot serve a CNSA session. These peers need an OpenSSL front end or a named exception.
- `smtp.SendMail` accepts no `tls.Config`, so notifications move to `smtp.NewClient` with `StartTLS`.

### D6. Exception to the pre-1.0 compatibility rule

`.claude/rules/code-best-practices.md` forbids compatibility shims and dual code paths before 1.0. These read-side paths need a written exception, because they cover data that the registry cannot rewrite:

| Dual path | Removal condition |
|:--|:--|
| Verifiers accept `sha256:` and `sha384:` integrity digests | Podium drops SHA-256 integrity digests, announced in the changelog |
| Consumers accept delivery records `/2` and `/3` | The same release |
| Verifiers compute package and layer digests `/1` and `/2` for committed bundles | The same release |
| Audit verifiers accept 64-digit and 96-digit links | Audit retention has expired every SHA-256 record |

The verification of Ed25519 and ML-DSA-87 keys side by side is permanent agility and needs no exception.

### D7. Sigstore formats

The Sigstore project builds its post-quantum support as a separate stack with Bundle v2, whose paths accept only ML-DSA. Its cosign plan rejects ML-DSA in the current bundle format. Released tools behave differently today: cosign v3.1.6, sigstore-go v1.4.1, and `@sigstore/verify` 4.1.4 verify an ML-DSA-87 signature in a key-signed v0.3 bundle with the empty context. Podium produces and accepts ML-DSA-87 key-signed v0.3 bundles now (T1.6), because Podium's own verifiers carry the trust decision, and adds Bundle v2 when sigstore-go releases its managed-key verifier with ML-DSA-87 (T3.5).

## Profile model

### Enforced for every deployment

- A verifier selects the signature algorithm from the trusted key (D1).
- A signer or verifier refuses a digest whose tag it does not recognize, whose hex is not lower case, or whose length does not match the tag (T1.3).
- Identity-provider and runtime keys meet a minimum: RSA keys of at least 2048 bits, and ECDSA keys whose curve matches the JWS algorithm. golang-jwt checks only the signature length, so an `ES384` token signed with a P-256 key passes without this check.
- Every outbound connection is built from the policy package (D5).
- Inbound webhook signatures stay HMAC-SHA256 with no SHA-1 form, as today.

### The `cnsa2` profile

The profile has two settings, each with a §13.12 entry.

- `PODIUM_CRYPTO_PROFILE` takes `default` or `cnsa2`, with `default` as the default.
- `PODIUM_CRYPTO_EXCEPTIONS` takes a comma-separated list of surface names from the posture table, for example `identity,git,objectstore`. It has no effect under `default`.

Under `cnsa2`:

- The process computes the posture of every surface from its effective configuration. A surface that does not meet CNSA 2.0 and is not named in `PODIUM_CRYPTO_EXCEPTIONS` refuses startup. The refusal lists every violation at once, so the startup error serves as the pre-flight report.
- The process logs the posture table at startup, with each surface marked compliant, excepted, or a non-security identifier.
- A consumer's §4.7.9 verification policy becomes `always`. A policy of `never` must be named as an exception.
- The profile refuses non-ML-DSA-87 signing, verification, and anchor keys; the outbound TLS checks of D5; a Postgres DSN whose `sslmode` is weaker than `verify-full`; plaintext URLs to non-loopback hosts for object storage, audit export, and OTLP; JWS algorithms outside `ML-DSA-87`, `ES384`, `RS384`, `RS512`, `PS384`, and `PS512` with RSA of at least 3072 bits; SHA-256 integrity digests once T2.2 has shipped; and SHA-256-only attestation subjects.
- CNSA 1.0 algorithms (P-384, RSA of at least 3072 bits) need a named exception, so a CNSA 1.0 posture is always visible.
- Each process reads its own profile. The registry never pushes a profile to consumers, because consumer-side verification exists to protect consumers from the registry. The SDKs read `PODIUM_CRYPTO_PROFILE` for signature and digest checks, and apply TLS checks where their runtime allows (T3.4).
- The Helm chart exposes the profile and refuses `cnsa2` with the bundled Postgres, which runs with `sslmode=disable`, unless `postgres` is excepted.

A single switch with no exceptions was rejected, because against current peers it refuses every SaaS identity provider, GitHub, AWS S3, the Sigstore public-good instance, and every public TLS endpoint tested. A setting per surface was rejected, because a value carried over from an old configuration would silently weaken a deployment that believes it complies.

## Ecosystem status on 2026-12-03

Rows marked *tested* come from experiments run for this plan.

| Party | Status |
|:--|:--|
| Go 1.27.4 | `crypto/mldsa` (32-byte seeds, context strings), ML-DSA in `crypto/x509` and `crypto/tls`, and the `SecP384r1MLKEM1024` and `MLKEM1024` groups. The default curve list prefers `X25519MLKEM768` and includes `SecP384r1MLKEM1024`; it omits `MLKEM1024`. TLS 1.3 cipher suites are not configurable. *Tested:* `crypto/mldsa` fails under FIPS module v1.0.0, which the `certified` alias selects, and works under v1.26.0 in every FIPS mode. go.dev states that the CMVP-certified iteration of v1.26.0 (certificate #5581) ships from Go 1.27.5, which is unreleased. |
| Python | *Tested:* pyca/cryptography 48.0.0 and later provide ML-DSA-87 with context strings. 47.0.0 has the API and raises `UnsupportedAlgorithm` on the macOS wheel. Python 3.14.5 cannot restrict TLS 1.3 groups or cipher suites. |
| Node.js | *Tested:* WebCrypto ML-DSA-87 from 24.7.0, with the `context` parameter from 24.8.0 (24.7.0 refuses a non-empty context). `node:crypto` has ML-DSA-87 from 24.6.0 and ignores the context in 24.6.0 and 24.7.0. Node 22.20.0 and later verify ML-DSA through an imported SPKI key without a context. No 22.x release has WebCrypto ML-DSA. |
| Interop | *Tested:* Go, cryptography 48 and later, Node 24.8.0 and later, and OpenSSL 3.6 sign and verify each other's ML-DSA-87 signatures with context strings, using a 32-byte seed or seed-only PKCS#8 and a raw or SPKI public key. OpenSSL's default private-key file holds the seed and the expanded key, which Go and cryptography refuse; `-provparam ml-dsa.output_formats=seed-only` produces the accepted form. |
| Sigstore tools | *Tested:* cosign v3.1.6 verifies ML-DSA-44, 65, and 87 blob signatures and key-signed v0.3 bundles; cosign v3.0.6 cannot load the keys. No cosign version generates, imports, or signs with ML-DSA. cosign imports and signs with a P-384 key. sigstore-go v1.4.1 verifies ML-DSA-87 and P-384 key-signed bundles with the empty context, and its new `KeyVerifier` returns not implemented. `@sigstore/verify` 4.1.4 verifies ML-DSA-87 and refuses P-384 with SHA-384, because `@sigstore/core` 4.0.2 defaults EC keys to SHA-256. sigstore-python 4.6.0 has no key-signed verification. |
| Sigstore services | The post-quantum stack is a separate deployment with Bundle v2. A production post-quantum public-good instance is targeted for mid-2027, and the classical instance is planned to turn down in 2029 or 2030. *Tested:* the public-good root holds P-384 Fulcio and TSA intermediates, a P-256 Rekor v1 key, an Ed25519 Rekor v2 key, and P-256 CT log keys. GitHub's instance holds P-384 CA and TSA certificates. Neither holds an ML-DSA key. |
| TLS peers | *Tested:* no public endpoint accepts `SecP384r1MLKEM1024`, including GitHub, GitLab, Bitbucket, S3, Google, Entra, Okta, Auth0, the Sigstore services, OpenAI, PyPI, npm, and Cloudflare. Google endpoints accept `MLKEM1024`. GitHub and Bitbucket refuse P-384 and every post-quantum group. Entra negotiates P-384 with AES-256-GCM. Every peer tested accepts AES-256-GCM when it is the only suite offered. npm and Okta tenant domains serve TLS 1.2 only. |
| Identity providers | *Tested:* Google, Entra, Okta, Auth0, GitHub Actions, and Sigstore publish only RSA-2048 keys, and GitLab adds one RSA-4096 key. RFC 9964 registers ML-DSA-87 for JWS with the empty context and the `AKP` key type. *Tested:* a custom golang-jwt method needs about 40 lines, and an ML-DSA-87 token is about 6.4 KB. |
| SSH | *Tested:* `golang.org/x/crypto` v0.59.0 (the repository version and the latest) offers ML-KEM-768 as its strongest key exchange. GitHub, GitLab, and Bitbucket negotiate `mlkem768x25519-sha256` and offer no P-384 host key. No library or forge offers ML-KEM-1024. |
| Bitbucket | *Tested:* Bitbucket Cloud sends `X-Hub-Signature: sha256=<hex>`. |

## Tier 1

Every change in this tier is additive or refuses only an unsafe input, and every party it depends on can do it today.

| ID | Change | Spec |
|:--|:--|:--|
| T1.1 | **Outbound TLS policy package** (D5). Route every outbound connection through it: the audit destinations, object storage and its IAM client, Postgres, the embedding providers, the vector stores (Pinecone, Qdrant, Weaviate), outbound webhooks, SMTP notifications, OIDC discovery and JWKS, the web UI code exchange, Sigstore and TUF, attestation bundle fetch and the GitHub API, URL probes at ingest, Git over HTTPS and SSH, OTLP tracing, server-source sync, and the MCP server's and CLI's registry and presigned-URL clients. Add the construction test. | §13.12 |
| T1.2 | **Identity keys.** Enforce the RSA minimum and the curve binding, add `PS256`, `PS384`, and `PS512`, and accept `ML-DSA-87` JWS for runtime keys and OIDC tokens: an `AKP` JWK with a required `alg`, a key whose parameter set is checked to be ML-DSA-87, and the empty context. | §6.3.2, §6.3.3 |
| T1.3 | **Digest tag hardening.** The registry-managed signer and verifier, and both SDKs, accept exactly `sha256` with 32 bytes, and `sha384` with 48 bytes once T1.5 lands, in lower-case hex. Today `decodeContentHash` discards the tag, so `md5:` is signed as a 16-byte message and a signature over `sha256:X` verifies for `sha3-256:X`. No verifier is exploitable today, because every verifier recomputes the digest. | §4.7.9 |
| T1.4 | **ML-DSA-87 for Podium signatures, opt-in** (D1, D3). Every verifier (registry admission, MCP server, CLI, Python SDK, and TypeScript SDK) accepts ML-DSA-87 keys in the existing carriers and ML-DSA-87 signatures in the existing `signature` member. `podium admin signing-key generate` and `rotate`, and the anchor key generator, take `--algorithm ml-dsa-87`. The anchor shared-key refusal compares keys of any algorithm. The SDKs detect ML-DSA support when a configured key is ML-DSA-87 and fail construction with `config.signature_provider_unavailable` when the runtime lacks it (Node earlier than 24.8.0, cryptography earlier than 48, or a runtime linked against OpenSSL earlier than 3.5). A client with Ed25519 keys only runs as today. The documentation states how auditors verify anchors and delivery signatures with OpenSSL 3.5 or later, including the context string and the seed-only key form. Add ML-DSA-87 vectors to `test/vectors` and to the test harnesses. | §4.7.9, §4.7.10, §6.2, §7.6.3, §8.6, §13.12 |
| T1.5 | **SHA-384 acceptance.** Every verifier accepts `sha384:` wherever it accepts `sha256:`, applies the D4 verification rule, and accepts 96-digit audit links. `podium attest` writes both digests into each in-toto subject. | §4.7.6, §4.7.10, §4.7.11, §8.6 |
| T1.6 | **Key-based author signers.** Go, Python, and TypeScript verifiers accept ECDSA P-384 with SHA-384 and ML-DSA-87 with the empty context. The TypeScript SDK verifies key-signed DSSE in Podium code, because `@sigstore/verify` refuses P-384 with SHA-384. `podium attest sign --key` produces ML-DSA-87 and P-384 key-signed v0.3 bundles (D7). Authors who use cosign can sign with an imported P-384 key. | §4.7.11 |
| T1.7 | **Operator-defined Sigstore instances** accept P-384 leaves, log keys, and TSA keys as a CNSA 1.0 option. sigstore-go v1.4.1 verifies P-384. | §4.7.9, §4.7.11 |
| T1.8 | **The `cnsa2` profile**: `PODIUM_CRYPTO_PROFILE`, `PODIUM_CRYPTO_EXCEPTIONS`, the posture table, the startup refusals, the forced verification policy, and the Helm chart value. The profile covers the surfaces that exist in each release and grows as later items land. | §4.7.9, §13.12, new §13.12 subsection, §6.10 |
| T1.9 | **Outbound webhook `signature_algorithm`** per receiver, `sha256` by default or `sha384`. | §7.3.2 |
| T1.10 | **Release signing.** Publish a `SHA384SUMS` file that covers the binaries, archives, and container image digests, with a detached ML-DSA-87 signature (empty context) from an offline or HSM-held key. Publish the public key in the repository and on the documentation site, and document verification with OpenSSL 3.5 or later. | none |
| T1.11 | **Deployment documentation and FIPS build.** Document an OpenSSL 3.5 or later proxy restricted to `TLS_AES_256_GCM_SHA384`, `SecP384r1MLKEM1024`, and `MLKEM1024`, with an ML-DSA-87 or P-384 certificate, placed on the loopback interface beside the registry so the plaintext hop stays inside the pod. State that a Go-based proxy cannot meet CNSA 2.0. Ship a FIPS build variant with `GOFIPS140=v1.26.0`, labelled as the in-process module until Go 1.27.5 ships the certified iteration. | none |

## Tier 2

Every change in this tier needs an ordered rollout that Podium documents, and Podium controls both ends unless the row says otherwise.

| ID | Change | Backward compatibility | Spec |
|:--|:--|:--|:--|
| T2.1 | **New registry and anchor keys default to ML-DSA-87.** Existing key files keep their algorithm. A new registry whose consumers run a release older than T1.4 must generate an Ed25519 key with `--algorithm ed25519`. | wire for a new registry with older consumers | §4.7.9, §8.6, §13.10, §13.12 |
| T2.2 | **SHA-384 integrity digests** (D4): delivery record `/3`, stored per-resource SHA-384 values written by the §13.4 rewrite, package and layer digests `/2`, and stored-row signatures over the SHA-384 digest of the content serialization. `content_hash` and object-store keys stay SHA-256. Consumers upgrade to a release with T1.5 first. The §11 equivalence test runs under both algorithms. | migration and wire, ordered | §4.7.6, §4.7.10, §7.2, §7.5.3, §11, §13.4 |
| T2.3 | **Audit chain under SHA-384**, distinguished by length. A retention or erasure rewrite re-hashes the whole file under the current algorithm and records the superseded head, which the existing `superseded_head` reconciliation covers. After the first SHA-384 record, a verifier refuses a SHA-256 link. External chain verifiers update, so the changelog announces the change. | wire for external chain verifiers, announced | §8.4, §8.5, §8.6 |

## Tier 3

Every change in this tier depends on a party that supports the algorithm only partially. The `cnsa2` profile already enforces these surfaces (T1.8). The rows record what the operator can reach without an exception.

| ID | Surface | Constraint |
|:--|:--|:--|
| T3.1 | Outbound TLS under `cnsa2` | Self-hosted peers behind OpenSSL 3.5 or later comply. No public endpoint tested accepts `SecP384r1MLKEM1024`, and only Google accepts `MLKEM1024`. Go-based servers select AES-128-GCM. |
| T3.2 | JWS under `cnsa2` | Self-hosted identity providers and runtime issuers that sign with ML-DSA-87, ES384, or RSA of at least 3072 bits comply. |
| T3.3 | Git over SSH under `cnsa2` | A CNSA 1.0 configuration (`ecdh-sha2-nistp384`, `aes256-gcm`, P-384 host key) works against a self-hosted server. The public forges offer no P-384 host key. |
| T3.4 | SDK TLS | Node exposes group and cipher-suite options through OpenSSL 3.5. Python cannot restrict TLS 1.3 groups or cipher suites, so it can only check the negotiated suite after the handshake. |
| T3.5 | Sigstore Bundle v2 (D7) | sigstore-go's managed-key and PKI verifiers are unimplemented, ML-DSA-87 is pending in sigstore-go signing, and the post-quantum public-good instance is targeted for mid-2027. |
| T3.6 | LMS release signing | Needs an HSM that tracks state. User-side LMS verification tooling is sparse. |

## Tier 4: documented exceptions

These surfaces depend on parties that cannot produce or verify CNSA 2.0 algorithms. Each has a surface name in the posture table, and a `cnsa2` deployment that uses one names it in `PODIUM_CRYPTO_EXCEPTIONS`.

| Surface | Constraint |
|:--|:--|
| Sigstore keyless signing and certificate-signer attestations on public-good and GitHub | P-256 leaves on public-good, P-256 CT log keys, P-256 Rekor v1 and Ed25519 Rekor v2 log keys, and TUF metadata keys, until the post-quantum public-good instance exists |
| Release provenance | GitHub artifact attestations, npm provenance, and PyPI attestations use Sigstore with classical keys. Homebrew and Scoop pin SHA-256. |
| SaaS identity-provider tokens | Every major provider signs RS256 with RSA-2048 keys. An ML-DSA-87 token also exceeds the 4 KB browser cookie limit. |
| Inbound webhook HMAC | GitHub, GitLab, and Bitbucket sign with HMAC-SHA256 |
| Presigned object-store URLs | AWS SigV4 uses HMAC-SHA256 |
| PKCE | RFC 7636 fixes `S256` |
| Git object IDs | Repositories use SHA-1, and go-git v5 reads SHA-1 only. Attestation digests carry content integrity. |
| Browser-facing TLS and Go-based TLS servers | Go selects AES-128-GCM when offered, and browsers do not offer `SecP384r1MLKEM1024` |
| SSH key exchange | No library or forge offers ML-KEM-1024 |
| Rekor log hashing | The Rekor Merkle tree uses SHA-256 |

## Reviewed with no change

- Bearer secrets (SCIM tokens, the operator token, the metrics token, and the trusted-proxy secret) are random values compared in constant time, and involve no hash or signature.
- The web UI session cookie carries the identity provider's access token, so its posture is the identity provider's (Tier 4) plus browser TLS (Tier 4). The pre-authorization cookie holds the state and the PKCE verifier and needs no MAC.
- Podium encrypts no data at rest itself. Secrets are 32 random bytes from `crypto/rand`.
- Test harnesses (`internal/testharness`, `tools/minttoken`) gain ML-DSA-87 and P-384 fixtures with T1.4 and T1.6 and need no profile handling.

## Release sequencing

1. A proposal pipeline run stages the spec changes for D1, D3, D4, D5, the profile, and Tier 1.
2. Release N ships Tier 1. Defaults are unchanged. Operators may rotate to ML-DSA-87 after their consumers run release N.
3. Release N+1 ships T2.1 and T2.2. Consumers upgrade to release N or later before the registry upgrades to N+1.
4. T2.3 ships in N+1 or N+2 with a changelog notice for external chain verifiers.
5. Tier 3 and Tier 4 rows move as their constraints clear.

## Open questions

1. Whether ML-DSA-87 key-signed attestations use the v0.3 bundle label now (T1.6), which cosign v3.1.6, sigstore-go, and `@sigstore/verify` verify today but the Sigstore plan rejects, or wait for Bundle v2 (T3.5). The plan recommends v0.3 now, because Podium's verifiers carry the trust decision.
2. The names and granularity of the posture-table surfaces used by `PODIUM_CRYPTO_EXCEPTIONS`.
3. Whether the registry exposes its posture through an endpoint in addition to the startup log.
4. When Podium drops SHA-256 integrity digests and the D6 read paths.

## Defects found during the assessment

- **Bitbucket webhook verification refuses every Bitbucket Cloud delivery.** Bitbucket sends `X-Hub-Signature: sha256=<hex>`, and `Bitbucket.Verify` (`pkg/layer/webhook/webhook.go:137`) compares the whole value as hex. The unit tests pin the prefix-less form. Atlassian's documented test vector is refused. This is a functional bug outside the PQC work and ships as its own fix.
- **The registry-managed signer discards the digest tag** (T1.3). This is hardening; no verifier is exploitable today.

## Spec sections affected

§4.7.6, §4.7.9, §4.7.10, §4.7.11, §6.2, §6.3.2, §6.3.3, §6.5, §6.10, §7.2, §7.3.2, §7.5.3, §7.6.2, §7.6.3, §8.4, §8.5, §8.6, §11, §13.4, §13.10, and §13.12.

## Changes in revision 2

Revision 2 applies the findings of two independent adversarial reviews of revision 1 and of an empirical test run. Findings are cited as *S* (security and completeness review), *R* (simplification and tier-promotion review), and *Q* (test run).

**Simplifications**

- **Dual signing, the `signatures` list, the `alg` hint, and the downgrade rule are removed** (R1, R3, R4, R5, S2, S3, S23). The algorithm comes from the key, and the switch uses the existing rotation (D3). The reviews showed that dual signing needed two signing keys in one key file, which every reader refuses (`pkg/sign/keyfile.go:80-86`). They also showed that the downgrade rule refused stored rows during re-signing, refused old anchors and offline caches, and could be bypassed under a literal reading. D3 states the security argument.
- **Key algorithm tags, the `key_id` redefinition, and the digest framing in the signed message are removed** (R7, R8, R9). Decoded lengths identify the algorithm, `key_id` only orders verification, and digest lengths keep signatures distinct.
- **`PODIUM_SIGNATURE_VERIFY_KEY_FILE` is removed** (R6). Consumers already read a public-only key file through `PODIUM_SIGN_KEY_PATH`.
- **The profile has two settings** (R11). `PODIUM_TLS_MIN_VERSION`, `PODIUM_DIGEST_ALGORITHM`, and `podium admin crypto check` are removed. The `cnsa2` startup error lists every violation at once.
- **The SHA-384 migration is narrower** (R17, R18, S8, S9). `content_hash` and object-store keys stay SHA-256 identifiers, so object storage is not re-keyed, the §13.4 sentence stays valid, `@sha256:` pins keep resolving, and ingest needs no wait. The switch is release-bound, which keeps the filesystem and server lock equivalence.

**Promotions**

- Opt-in ML-DSA-87 for the registry and anchor keys moves to Tier 1 as T1.4 (R12, R26). Only the default for new keys stays in Tier 2.
- The `cnsa2` profile moves to Tier 1 as T1.8, because revision 1 rated it `none` (R13). The `verify-full` and plaintext refusals join it (R15).
- ML-DSA-87 release signing moves to Tier 1 as T1.10 and covers container image digests (R14, S15).
- ML-DSA-87 key-signed attestations, signing and verification, move to Tier 1 as T1.6, because cosign v3.1.6, sigstore-go, and `@sigstore/verify` verify them today (Q1).
- The TypeScript SDK needs no Node floor bump. ML-DSA support is detected when an ML-DSA-87 key is configured, and the same lazy import applies in Python (R16, S13, Q2).

**Corrections**

- Revision 1 said rotating the registry key affected no consumer. The same key signs every delivery envelope (`internal/serverboot/serverboot.go:1651-1655`) (R2, S1). D3 orders the rotation accordingly.
- The AES-256 check moves into `VerifyConnection` with the version, group, and peer-certificate checks, and D5 states which peers it refuses (R20, S4, S5, S6, Q4). The native TLS listener (revision 1 T3.6) is removed, because a Go server selects AES-128-GCM and a Podium Go client always offers it. `MLKEM1024` joins the `cnsa2` groups.
- The `cnsa2` profile refuses an unnamed deviation instead of recording it silently, forces the consumer verification policy to `always`, and covers peer and client certificate algorithms (S6, S7). The posture is not shown by `podium config show`, which renders client configuration (R11, S7).
- T1.1 lists the outbound clients that revision 1 omitted and adds a construction test. SMTP moves to `StartTLS` with the policy (R21, S10).
- T2.3 states how retention and erasure rewrites re-hash the audit chain (S11).
- Context strings apply to Podium envelopes only. JWS, Sigstore bundles, and release signatures use the empty context (S12, Q1, Q9).
- T1.2 binds ECDSA curves because golang-jwt does not, and the ML-DSA-87 JWS method checks the parameter set (S21).
- In-toto subjects require every recognized digest to match (R19, S20).
- T1.6 covers the TypeScript P-384 gap in `@sigstore/core` 4.0.2 (R22, Q1).
- T1.11 labels the FIPS v1.26.0 module as in-process until Go 1.27.5 (R23, Q6).
- D2 states the batch cost (R24).
- Tier 4 adds release provenance, Homebrew and Scoop pins, presigned URLs, and the Sigstore TSA, CT, and TUF keys. D4 lists the SHA-256 identifiers (R25, S14, S15, S16).
- T1.3 is described as hardening (R27, S17). The SSH change sets an explicit list because Podium sets none today (R28, S19).
- The Bitbucket defect is confirmed (S18, Q8). The ecosystem table is replaced with tested results (Q1 to Q9). D6 lists every dual path, and the affected spec sections add §6.10, §7.6.2, §8.4, §11, and §13.10 (S22).

**Not adopted**

- Splitting the registry key into a stored-row key and a delivery key (S1). Rotation covers both roles with one key.
- A per-entry cap on the `signatures` list (S23). The list is removed.
- A running-registry check command (S7). The startup refusal lists every violation. An endpoint is open question 3.
