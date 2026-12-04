# Post-quantum cryptography: CNSA 2.0 plan

| Field | Value |
|:--|:--|
| Status | Draft, revision 17 |
| Date | 2026-12-03 |
| Branch | `design/pqc-cnsa2-plan` |
| Base | `origin/main` at `e0f9934b`, Go 1.27.4 |
| Depends on | Option B (`designs/same-id-layer-reuse-design.md`), whose delivery record `/3` gains the SHA-384 additions of D4 in 0.8.0 through a separate pull request after option B (decided 2026-12-04, T1.13). Release N is the first release after 0.8.0. |
| Scope | Every signature, key exchange, digest, MAC, and TLS connection that Podium creates, verifies, or depends on, in the Go module, the Python and TypeScript SDKs, the release pipeline, and the Helm chart |
| Review | Revision 1 received two independent adversarial reviews (simplification and tier promotion; security and completeness) and an empirical test run. Revisions 2 to 7 each received a further independent review, and the review of revision 7 found the plan converged. Revision 10 received a full review and a backward-compatibility review, and revisions 11 and 12 further reviews. Revision 14 narrows the profile to cryptographic algorithms. The findings and their dispositions are in [Changes in revision 17](#changes-in-revision-17) and the earlier *Changes* sections. The upgrade path and the configuration space are described in `designs/pqc-cnsa2-upgrade-and-config.md`. |

## Summary

Podium uses classical public-key cryptography on every surface. The registry-managed key, the delivery signature, and the audit anchor use Ed25519. Sigstore keyless signing and key-based author attestation use ECDSA P-256. Identity tokens are verified under RSA, ECDSA, or Ed25519. Integrity digests are SHA-256. Outbound TLS uses the Go defaults, which negotiate `X25519MLKEM768` where the peer supports it. None of these meets CNSA 2.0.

The plan takes the signature algorithm from the trusted key, so ML-DSA-87 fits into the existing envelope, key files, and key rotation without a new format. Operators opt in to ML-DSA-87 for the registry key and the anchor key in the first release, and the default for new keys changes one release later. Option B's delivery record `/3`, which ships in 0.8.0, carries SHA-384 integrity digests, and the stored values follow in release N+1. SHA-256 values that serve only as identifiers stay as they are. Every outbound connection goes through one policy package whose checks run in `VerifyConnection`. An opt-in `cnsa2` profile refuses every use of non-CNSA cryptography that the operator has not named as an exception, and it logs the resulting posture. The profile constrains algorithms only. Whether a connection uses TLS, whether a consumer verifies signatures, and which addresses Podium binds stay with the existing settings, and the posture reports every surface that uses no cryptography.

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
- Key carriers keep their current form: the key file lines, `PODIUM_SIGNATURE_VERIFY_KEY`, the SDK key lists, and the anchor key file. A reader identifies the algorithm from the line type and the decoded length. An Ed25519 public key is 32 bytes and its private value is 64 bytes. An ML-DSA-87 public key is 2592 bytes and its private value is the 32-byte seed. Every reader accepts only a 64-byte value as an Ed25519 private value, so a 32-byte `private:` value is an ML-DSA-87 seed. An algorithm tag becomes necessary only when Podium accepts an algorithm whose lengths collide with an accepted one.
- A seed has the length of an Ed25519 public key. A seed pasted into `PODIUM_SIGNATURE_VERIFY_KEY` or onto a `verify:` line is accepted as an Ed25519 key and fails closed at the first verification with `materialize.signature_invalid`. The documentation names this mistake, and `cnsa2` refuses the key at startup as an Ed25519 key.
- A verifier tries each key of its set under that key's own algorithm. `key_id` stays an unauthenticated ordering hint and keeps its definition (the first 8 bytes of SHA-256 of the raw public key). A colliding `key_id` changes only the order in which keys are tried.
- A key file reader checks that an ML-DSA-87 seed derives the public key on the `public:` line, as it checks an Ed25519 private key today. Go, pyca/cryptography 48, and Node 24.7.0 and later derive the public key from a seed.
- Podium-defined ML-DSA signatures carry a per-purpose context string: `podium/artifact/v1`, `podium/delivery/v1`, and `podium/audit-anchor/v1`. The context strings remove the residual risk that §8.6 accepts today, where a verifier outside the registry that trusts one key for both purposes accepts an anchor signature as an artifact signature. Formats defined elsewhere use the empty context: JWS (RFC 9964 requires it), DSSE in Sigstore bundles (the Sigstore libraries refuse a non-empty context), and release signatures that users check with stock tools.
- The signed message stays the raw digest. The tag check of T1.3 and the different digest lengths keep a SHA-256 signature and a SHA-384 signature distinct. Adding a digest whose length equals an accepted one requires a new context-string version for ML-DSA and either a framed message or the removal of Ed25519, because Ed25519 has no context.

### D2. ML-DSA-87 for every online signer

The registry signs at ingest, at the §13.4 rewrite, and on every response, and every replica that serves one store holds the same key file. LMS and XMSS keep per-signature state that must never repeat. A shared key file and the documented repair path of restoring the key file from backup both reuse one-time keys. ML-DSA-87 is stateless, and Go 1.27 provides it in `crypto/mldsa` with no new dependency. LMS or XMSS is considered only for Podium's own release signing with an HSM that tracks state (T3.6).

Measured on an Apple M3 Pro with Go 1.27.4, ML-DSA-87 signs in about 0.41 ms and verifies in about 0.15 ms. A base64 envelope grows from about 120 bytes to about 6.2 KB. A §7.6.2 batch of 100 entries grows by about 617 KB and costs about 47 ms of signing. The §6.5 cache grows by the same amount per record.

### D3. Transition by key rotation

The switch from Ed25519 to ML-DSA-87 uses the rotation that §4.7.9 already specifies.

The steps follow the existing procedure (`docs/signing-and-attestation/registry/delivery-keys.md`). From step 3 for the registry, which rewrites its key file in place, and step 4 for consumers, a rollback below release N needs the reverse rotation or the backup of step 2 (see [Rolling back](#rolling-back)).

1. Every registry replica and every consumer upgrades to a release that verifies ML-DSA-87 (T1.4), on a runtime that passes the ML-DSA known-answer test: Node 24.8.0 or later for the TypeScript SDK, and cryptography 48 or later with OpenSSL 3.5 or later for the Python SDK. `podium verify --self-test` and the SDKs' `selfTest()` run the test without changing configuration. A replica on an older release refuses a key file that holds an ML-DSA-87 line, and a consumer on a failing runtime refuses construction as soon as step 4 gives it the key.
2. The operator backs up the key file and the store.
3. The operator runs `podium admin signing-key rotate --algorithm ml-dsa-87`, with `--staged-out` across replicas. The Ed25519 key moves to a `verify:` line, so stored-row admission keeps admitting rows it signed.
4. Every consumer adds the printed key set, which holds the ML-DSA-87 key beside the Ed25519 key.
5. The registry restarts, and signs under the ML-DSA-87 key from then on.
6. `sign-stored-rows` re-signs every stored row under the ML-DSA-87 key.
7. Each consumer removes the Ed25519 key while it runs in `always-revalidate` or `offline-first` mode. The §6.5 cache-miss rule refetches a cached record whose Ed25519 signature no longer verifies on its next load. A consumer that returns to `offline-only` first empties its content cache or loads every cached artifact once.
8. Once `sign-stored-rows` reports no row signed under the Ed25519 `key_id`, the operator deletes the Ed25519 `verify:` line from the registry key file and restarts the registry.

During the window between steps 4 and 7, an attacker who can forge Ed25519 can present an Ed25519-signed envelope to a consumer that still trusts the Ed25519 key. This is the risk that §4.7.9 accepts for every rotation. An Ed25519 forgery needs a cryptographically relevant quantum computer at the time of the attack, because signatures are not exposed to harvest-now-decrypt-later collection. A process under the `cnsa2` profile refuses an Ed25519 key unless the `signing` surface is excepted, so a `cnsa2` deployment names that exception while any Ed25519 key remains in its configuration and removes it after step 8.

### D4. Digests

- **Integrity digests move to SHA-384.** An integrity digest is one that a verifier compares against bytes it received, or that a signature or pin covers. These are the delivery hash, the resource content hashes that the delivery record frames and that batch references carry, the package and layer digests that attestation subjects name, the content digest defined below, and the audit chain.
- **The content digest and delivery record `/3`.** Option B defines `podium/delivery-record/3`, which frames the serving layer, and negotiates it per request with `X-Podium-Delivery-Record: 3` or the batch member `delivery_record: 3`. Decided on 2026-12-04: before 0.8.0 ships, a pull request separate from option B adds the SHA-384 values to `/3` (T1.13), so `/3` is the only new record version and no further negotiation exists. `content_digest` is the SHA-384 digest of the §4.7.6 content serialization. Admission already serializes every admitted artifact to recompute `content_hash` and reads every resource body, so the registry computes `content_digest` and the SHA-384 hash of every resource per response with no extra I/O. Record `/3` frames `content_digest` and, for each resource, both the stored SHA-256 content hash and the SHA-384 hash, and its `delivery_hash` is SHA-384. A consumer checks each body against every digest it recognizes and computes `/1` package-digest candidates from the SHA-256 values; from release N it also computes `/2` candidates from the SHA-384 values, and so verifies attestations signed before and after the change. The served `package_digest` member stays the stored `/1` value; it is informational, because consumers compute the package digest from the record. T2.2 stores `content_digest` per row so a `sha384:` content pin can select by it, and moves the stored-row signature and the registry-managed mode of `podium sign` to it. `podium verify <artifact> --signature` tries `content_digest` and then `content_hash` and prints which one matched, so signatures that users keep outside Podium still verify; under `cnsa2` the `content_hash` fallback is refused. A signature that N+1 `podium sign` makes over `content_digest` does not verify on release N or in a tool that rebuilds `content_hash`. Admission then recomputes both `content_hash` and `content_digest` from one serialization pass and refuses either mismatch, so the `content_hash` that a `sha256:` pin compares stays bound to the bytes. A `sha256:` content pin keeps selecting by `content_hash` under `default`, and `cnsa2` refuses it unless the `content-pin` surface is excepted, because the binding from such a pin to bytes rests on SHA-256. The keyless mode of `podium sign` keeps `content_hash`, because a Sigstore keyless bundle signs with SHA-256, and it falls under the Sigstore exception of Tier 4.
- **Identifiers stay SHA-256.** `content_hash` (outside its pin role), object-store keys, `key_id`, the key-based signer identifier, attestation bundle file names, cache and revision-mark scopes, the `--plan-digest`, ETags and attestation fingerprints, the erasure tombstone, the lock `file_hash`, option B's SHA-256-derived vector IDs, and option B's truncated entity-tag fingerprint serve to name, deduplicate, or detect local edits. The lock is writable by the party it protects against, and its `file_hash` only guards stale-file cleanup, so a SHA-256 collision gains nothing there. From T2.2, a SHA-256 collision at an object-store address makes admission refuse the body, because the recomputed `content_digest` no longer matches the stored, signed value. On release N admission binds the bytes through SHA-256 only, which the `stored-rows` surface records. The posture lists these values as non-security identifiers. Keeping `content_hash` at SHA-256 keeps `@sha256:` pins resolving and leaves object storage untouched.
- **Release-bound values.** The lock `package_digest`, which sync computes from the delivery record, switches from `/1` to `/2` with a release and has no setting, so a filesystem-source sync and a server-source sync of the same release write the same lock and the §11 equivalence holds. Because `/3` frames both resource digests, a server-source sync on release N still computes `/1`. The lock records the record floor 3 and no record digest, and the audit chain is not in the lock, so both move earlier. `LockVersion` stays 2, because the tag distinguishes `/1` from `/2`; a committed lock changes digests when team members on N and N+1 sync it, so a team upgrades its CLI together. A consumer-computed value follows the tag of the value it is compared with.
- **Verification rule.** A verifier accepts `sha256:` and `sha384:` on read for values the registry cannot rewrite: committed attestation bundles, committed lock files, audit history, and anchors. When a value lists several digests, as an in-toto subject does, every digest the verifier recognizes must match. While Podium accepts SHA-256, every artifact subject (a named subject outside `.podium/`) of an attestation must carry a well-formed `sha256` member (64 lower-case hexadecimal digits). Under `cnsa2`, every subject of a bundle accepted under an ML-DSA-87 signer, or a P-384 signer at `attestation:cnsa1`, must also carry `sha384`. A bundle accepted under a keyless, certificate, or P-256 key-based signer is admitted only when the `attestation` surface is excepted, and may carry `sha256` alone, because its ECDSA P-256 signature over SHA-256 adds nothing that a `sha384` subject would strengthen. `podium attest --format checksums` stays SHA-256 for that reason. Checking an extra digest never admits more, so `cnsa2` does not ignore `sha256`. Requiring `sha256` keeps the §7.3.5 hidden-version filter, which matches a subject by artifact ID and the stored `/1` package digest, exact and unchanged. A man in the middle can choose a SHA-256 value only where SHA-256 is still accepted, and gaining anything from that choice needs a SHA-256 second preimage.
- **Untagged values** (the audit `hash` and `prev_hash`) are distinguished by length: 64 hexadecimal digits for SHA-256 and 96 for SHA-384. A verifier accepts each link under the algorithm its length names under both profiles, and the posture reports remaining 64-digit links as a residual. Lock digests follow the release-bound rule above.
- SHA-256 is not practically broken by quantum computers. Grover's algorithm reduces preimage resistance to about 2^128, and the theoretical quantum collision bound of about 2^85 is impractical. The digest change is a compliance and margin requirement, and it ranks below the signature changes. Until it lands, an ML-DSA-87 delivery signature covers a SHA-256 digest, and the posture reports the delivery surface as not compliant.

### D5. One outbound policy package, enforced at the connection

A single policy package builds every outbound HTTP client and transport, `tls.Config`, dialer, SMTP client, and SSH client configuration.

- **Static check.** A test fails when a non-test file outside the policy package constructs an `http.Client`, an `http.Transport`, a `tls.Config`, an `ssh.ClientConfig`, or a `net.Dialer`, or uses `http.DefaultClient`, `http.DefaultTransport`, the package-level `http.Get`, `http.Post`, `http.Head`, and `http.PostForm`, `tls.Dial`, or `smtp.SendMail`.
- **Third-party constructors.** These receive the policy client or configuration explicitly: minio-go through `Options.Transport`, the AWS IAM credentials client, `otlptracehttp` through `WithHTTPClient`, with the policy package reading `OTEL_EXPORTER_OTLP[_TRACES]_CERTIFICATE`, `_CLIENT_CERTIFICATE`, `_CLIENT_KEY`, and `_TIMEOUT` into the client it passes, because a passed client makes the exporter ignore those variables, the `otelhttp` transport wrapper, go-git through `client.InstallProtocol` for both `http` and `https` at the startup of every binary that links `pkg/layer/source` (`podium` and `podium-server`; go-git otherwise uses `http.DefaultTransport`), with a client that consults the profile at dial time and keeps a `*http.Transport` because go-git clones it, lib/pq through a registered configuration for both the metadata store and pgvector under `cnsa2` only (under `default` the DSN and lib/pq's own TLS handling stay untouched, because a registered configuration replaces the DSN's `sslmode` and would break `disable` and `require`), and the sigstore and TUF fetchers.
- **Runtime check.** A `cnsa2` integration test drives each outbound surface against a TLS 1.2-only server and an X25519-only server, and asserts each refusal. A static test cannot see inside libraries, so this test is what shows the policy holds.
- **Under `default`** the policy reproduces each surface's current behavior: minio-go's transport settings (`DisableCompression`, `ResponseHeaderTimeout`, `MaxIdleConnsPerHost`, and `SSL_CERT_FILE` in the root pool on every platform), opportunistic STARTTLS for SMTP, each surface's current timeout, and the `golang.org/x/crypto/ssh` default algorithm lists. A `default` regression test covers each `sslmode` value, a private-CA OTLP collector, and a private-CA S3-compatible store.
- **Under `cnsa2`** the SSH configuration names CNSA 1.0 lists (`ecdh-sha2-nistp384` key exchange, `aes256-gcm`, `ecdsa-sha2-nistp384` host keys, and only P-384 agent signers) and refuses other remotes unless `git-transport` is excepted; a server that negotiates only these CNSA 1.0 algorithms needs `git-transport:cnsa1`, and the policy offers TLS 1.3 with `SecP384r1MLKEM1024` and `MLKEM1024`. Its `VerifyConnection` callback checks the negotiated version, group, and cipher suite, and the leaf key algorithm whenever the peer presents a certificate, plus the chain signature algorithms when the connection verifies the chain. The checks run in `VerifyConnection` because a library that clones the configuration can overwrite `MinVersion` and `CurvePreferences`. lib/pq does this, and its registered configuration replaces the DSN's `sslmode`, so the policy resolves the effective mode as lib/pq does (the DSN, `PGSSLMODE`, the `require` default, `sslrootcert=system`, and `~/.postgresql/root.crt`) and reproduces `require`, `verify-ca`, or `verify-full` itself. lib/pq's fallback modes (`prefer` and `allow`) cannot carry the CNSA configuration, so under `cnsa2` they need bare `postgres`. `sslmode=disable` uses no TLS.
- **Leaf keys.** `VerifyConnection` cannot see the TLS 1.3 handshake signature scheme. TLS 1.3 binds the scheme to an ML-DSA-87 or ECDSA P-384 key, but an RSA key may sign the handshake with SHA-256. Under `cnsa2` the policy accepts ML-DSA-87 leaf keys, accepts P-384 leaf keys when the surface is excepted at the `:cnsa1` level, and accepts RSA leaf keys only when the surface is fully excepted.
- **Connections without TLS.** The profile constrains the cryptography that a connection uses. It does not require a connection to use TLS: a plain-HTTP URL, a `git://` remote, `sslmode=disable`, and an SMTP server that offers no STARTTLS work as configured under both profiles. Cryptography that a connection runs without TLS still falls under the profile: a configured Postgres password (in the DSN, `PGPASSWORD`, or a passfile) runs SCRAM-SHA-256 or MD5 and needs `postgres` whatever `sslmode` says, and every S3 request is signed with SigV4 (HMAC-SHA256) and needs `objectstore`. Both are decided at startup. Where a connection uses TLS, the CNSA checks apply. The policy client logs, and the posture counts, a hop that a peer downgrades to plaintext on a surface configured for TLS, such as an `https` redirect to `http`, a discovery document whose `jwks_uri` is `http`, or a presigned `http` URL.
- **Inbound.** Podium terminates no inbound TLS, so it cannot observe the front end that does. The profile leaves binds, the §13.10 bind guards, and the `/metrics` rules unchanged, and the posture reports the inbound path as outside Podium, with T1.11 as the reference front-end configuration.
- **Client certificates.** Under `cnsa2` startup refuses a TLS client certificate whose key is not ML-DSA-87, or P-384 at the `:cnsa1` level, unless its surface is excepted. This covers `PODIUM_AUDIT_TLS_CERT_FILE`, the effective Postgres client certificate (the DSN `sslcert`, `PGSSLCERT`, or `~/.postgresql/postgresql.crt`), and the OTLP client certificate, whose key signs the TLS 1.3 `CertificateVerify`.
- **Transport construction.** The policy's `TLSClientConfig` carries the same `VerifyConnection` for direct TLS and for TLS tunnelled through a proxy, and the transport keeps its handshake timeout and HTTP/2 negotiation.
- **Cipher suites.** Go cannot restrict TLS 1.3 cipher suites, and a Go client always offers AES-128-GCM first. A peer configured to select only AES-256-GCM (for example OpenSSL 3.5 or later with `-ciphersuites TLS_AES_256_GCM_SHA384`) negotiates AES-256-GCM with a default Go client. A Go-based TLS 1.3 server selects AES-128-GCM whenever it is offered, so MinIO, the OpenTelemetry Collector, Caddy, Traefik, and a native Podium listener cannot serve a CNSA session. These peers need an OpenSSL front end or a named exception.
- `smtp.SendMail` accepts no `tls.Config`, so notifications move to `smtp.NewClient` with `StartTLS`, which stays opportunistic by default under both profiles and uses the CNSA configuration under `cnsa2` when the server offers STARTTLS. `PODIUM_NOTIFICATION_SMTP_TLS=required` (T1.16) refuses to send when the server does not offer STARTTLS.

### D6. Exception to the pre-1.0 compatibility rule

`.claude/rules/code-best-practices.md` forbids compatibility shims and dual code paths before 1.0. These paths need a written exception, because they cover data or peers that Podium cannot rewrite or upgrade. The proposal records the exception, and the rule file gains a link to it.

| Dual path | Removal condition |
|:--|:--|
| Verifiers accept `sha256:` and `sha384:` integrity digests | Podium drops SHA-256 integrity digests (open question 4), announced in the changelog |
| The registry serves `/2` and `/3` per request, and consumers accept both | `/2`: option B's 0.9.0, which requires `/3` (issue #345) |
| `/3` frames both the SHA-256 and the SHA-384 resource hashes | The SHA-256 drop |
| `podium attest` writes `/1` and `/2` subject digests, and verifiers compute both | The SHA-256 drop |
| `sha256:` and `sha384:` content pins | The SHA-256 drop |
| `podium verify <artifact>` falls back from `content_digest` to `content_hash` | The SHA-256 drop |
| Webhook and notification deliveries carry both signature headers | The SHA-256 drop |
| Audit verifiers accept 64-digit and 96-digit links | Audit retention has expired every SHA-256 record |

The verification of Ed25519 and ML-DSA-87 keys side by side, and `--algorithm ed25519` after T2.1, are permanent agility and need no exception.

### D7. Sigstore formats

The Sigstore project builds its post-quantum support as a separate stack with Bundle v2, whose paths accept only ML-DSA. Its cosign plan rejects ML-DSA in the current bundle format. Released tools behave differently today: cosign v3.1.6, sigstore-go v1.4.1, and `@sigstore/verify` 4.1.4 verify an ML-DSA-87 signature in a key-signed v0.3 bundle with the empty context. Podium accepts ML-DSA-87 key-signed v0.3 bundles now and helps authors assemble them from a signature made outside Podium (T1.6), because Podium's own verifiers carry the trust decision, and adds Bundle v2 when sigstore-go releases its managed-key verifier with ML-DSA-87 (T3.5).

## Profile model

### Enforced for every deployment

- A verifier selects the signature algorithm from the trusted key (D1).
- A signer or verifier refuses a digest whose tag it does not recognize, whose hex is not lower case, or whose length does not match the tag (T1.3).
- Identity-provider and runtime keys meet a minimum: RSA keys of at least 2048 bits, and ECDSA keys whose curve matches the JWS algorithm. golang-jwt checks only the signature length, so an `ES384` token signed with a P-256 key passes without this check. A JWKS key below the minimum is skipped and logged, as unsupported keys are today. An entry below the minimum in the runtime keys file refuses startup with a message that names the entry and the remedy.
- Every outbound connection is built from the policy package (D5).
- Inbound webhook signatures stay HMAC-SHA256 with no SHA-1 form, as today.

### The `cnsa2` profile

The profile has two settings, each with a §13.12 entry.

- `PODIUM_CRYPTO_PROFILE` takes `default` or `cnsa2`, with `default` as the default. Under `cnsa2` a key that the registry generates on first start is ML-DSA-87. It joins the §13.12 class of variables that a white-space value would relax. Every process, including the MCP server and both SDKs, refuses to start or construct on an empty or white-space value instead of treating it as unset, which is an explicit exception to the consumer convention of §4.7.9.
- `PODIUM_CRYPTO_EXCEPTIONS` takes a comma-separated list of entries, each a surface name from the posture table. An unknown name refuses startup with a message that lists the valid names, and a name that a later release retires produces a warning. The surfaces are `signing`, `stored-rows`, `content-pin`, `identity` (token signatures and the TLS of discovery, JWKS, the device flow, and the web UI code exchange), `objectstore` (the registry's object store, its IAM credentials client, and consumers' presigned fetches), `postgres` (the metadata store and pgvector, including SCRAM-SHA-256 authentication and the `prefer` and `allow` modes), `git-transport`, `git-objects`, `attestation` (keyless, certificate, and P-256 attestation signers; `:cnsa1` admits P-384 signers, key-based or certificate with P-384 leaf, log, and timestamp keys), `sigstore` (TLS to the Sigstore and TUF endpoints and attestation fetch from GitHub), `webhooks` (outbound webhook and notification webhook deliveries), `webhook-receiver` (inbound webhook HMAC-SHA256 from Git forges), `smtp`, `audit-export` (HTTP and OTLP audit destinations), `tracing`, `embedding`, `vector`, `registry-client` (a consumer's connection to the registry), `url-probes` (the §4.4 HEAD probes of link targets at ingest, which reach whatever URLs authors write and so apply whenever ingest runs online; `PODIUM_INGEST_OFFLINE=true` turns the probes off). The SDKs use the same names for their transport surfaces: `registry-client`, `identity`, `sigstore`, and `objectstore`. `attestation` is a signer surface, so the SDKs accept `attestation:cnsa1`. A bare name (`identity`) admits the `default` policy on that surface. A name with `:cnsa1` (`identity:cnsa1`) admits the CNSA 1.0 algorithms (ECDSA P-384, RSA of at least 3072 bits, ECDH P-384) on that surface and nothing weaker. The list has no effect under `default`. Git transport and Git object IDs are separate surfaces (`git-transport` and `git-objects`), so the transport checks keep their effect when SHA-1 object IDs are excepted.

Under `cnsa2` the profile is evaluated at three points:

- **At startup**, for every configured surface and every stored registration of every tenant, such as the layers registered before the operator selected `cnsa2`. A surface that does not meet CNSA 2.0 and is not excepted refuses startup with a new §6.10 code, `config.crypto_profile_violation`. The refusal lists every violation that configuration shows at once. Startup decides `signing`, the `sslmode`, password, and client certificate of `postgres`, `objectstore` (SigV4), `git-objects`, and the configured signers of `attestation`, and an exception on one of them that covers no violation produces a warning; the warning for `postgres` considers only its startup-decided parts. Startup cannot see the peers of per-connection surfaces (`identity`, `git-transport`, `sigstore`, `webhooks`, `smtp`, `audit-export`, `tracing`, `embedding`, `vector`, `registry-client`, `url-probes`, and the server TLS of `postgres`), the content pins that requests and references carry (`content-pin`), or inbound webhook deliveries (`webhook-receiver`, evaluated when a delivery arrives, so a deployment that receives no push webhooks needs no entry); their violations appear as refusals at run time, and the posture reports their exceptions as excepted, evaluated per connection or per request. `stored-rows` is reported automatically as excepted by release on every signing registry on release N, is not a valid entry in `PODIUM_CRYPTO_EXCEPTIONS` (naming it produces a warning), and disappears at the first N+1 start.
- **At registration**, for surfaces created at run time, such as a layer registered with `podium layer register`. A registration that would create a non-compliant surface that is not excepted is refused with `registry.invalid_argument`, `details.constraint` set to `crypto_profile`, and `details.surface` naming the surface, as other registration constraints are refused today.
- **Per connection and per response**, for peer-dependent surfaces: the TLS checks of D5, and a consumer's checks of the delivery digest algorithm and signing key.

The process logs the posture table at startup and re-evaluates it when a surface is created. Each surface carries one or more of these flags: *CNSA* (CNSA 2.0 cryptography), *excepted* (non-CNSA cryptography under a named exception), *no TLS* (the connection runs without TLS, by the deployer's configuration or a counted peer downgrade), *opportunistic* (TLS that can fall back to plaintext), *unauthenticated* (TLS that does not verify the peer, such as Postgres `require`), *unverified* (a consumer verification policy of `never`), and *identifier* (a SHA-256 value with no security role). A plaintext Postgres connection with a password, for example, is *excepted* and *no TLS*. The startup table reflects configuration, and per-connection flags accumulate at run time. Only an unexcepted non-CNSA use refuses.

A per-response refusal under `cnsa2` (a `/2` record, an Ed25519 delivery key, a `sha256:` pin, or a subject without `sha384` in a bundle accepted under an ML-DSA-87 or P-384 signer) uses a new code, `materialize.crypto_profile_violation`, whose `details.surface` names the surface.

To enable `cnsa2`, an operator starts with the exceptions that the startup report lists plus the per-connection surfaces whose peers lack CNSA support, fixes the stored registrations the report names through the running registry, and then removes the startup-decided exceptions that the warning names. A per-connection exception is removed only after the peer is known to support CNSA 2.0, because its run-time refusal is the first signal of a mistake. `podium verify` and `podium attest check` print the algorithm of every key, leaf, and trust root they used.

Under `cnsa2`:

- A consumer's §4.7.9 verification policy is unchanged. When it verifies, it accepts only ML-DSA-87 keys and SHA-384 records. A policy of `never` is flagged *unverified*.
- The profile refuses non-ML-DSA-87 signing, verification, and anchor keys; the outbound TLS checks of D5; Postgres `sslmode=prefer` and `allow`; JWS algorithms other than `ML-DSA-87`, with `ES384`, `RS384`, `RS512`, `PS384`, and `PS512` over RSA of at least 3072 bits admitted at the `:cnsa1` level; delivery records `/2` and `sha256:` content pins; and subjects without `sha384` in bundles accepted under an ML-DSA-87 or P-384 signer. Lock digests follow the release-bound rule of D4, so a `cnsa2` sync on release N still writes a `/1` lock digest.
- A `cnsa2` audit writer appends SHA-384 links (T1.14).
- Outbound webhooks and notifications send only the SHA-384 signature header (T1.9), unless the `webhooks` surface is excepted, which keeps the SHA-256 header while receivers move.
- A key-based signer at P-256 in a trust policy needs the `attestation` exception, and a P-384 signer needs `attestation:cnsa1`.
- CNSA 1.0 algorithms need a `:cnsa1` exception, so a CNSA 1.0 posture is always visible.
- Each process reads its own profile. The registry never pushes a profile to consumers, because consumer-side verification exists to protect consumers from the registry.
- The SDKs read `PODIUM_CRYPTO_PROFILE` for signature and digest checks.
- Under `cnsa2` the TypeScript SDK sends its registry, identity-provider, attestation, and presigned requests through one agent per surface, wrapped as a `fetch`-compatible function: `node:http` for a plain-HTTP URL, reported as no TLS, and `node:https` otherwise. A non-excepted TLS surface uses an agent restricted to TLS 1.3, `SecP384r1MLKEM1024` and `MLKEM1024`, and `TLS_AES_256_GCM_SHA384`, whose `checkServerIdentity` callback first returns any error from `tls.checkServerIdentity`, then refuses a leaf key other than ML-DSA-87, and then walks `issuerCertificate` to the self-issued root and refuses any issuer key other than ML-DSA-87, during the handshake. A fully excepted surface uses a default agent. Presigned URLs arrive in responses, so the SDK checks them per connection. The SDK refuses construction only when a configured, non-excepted TLS surface needs a runtime below Node 24.8.0 or without `node:https`, or when an ML-DSA-87 key meets a runtime that fails the known-answer test. It changes no process-wide TLS default, and it refuses a caller-supplied `fetcher`, at the client level or per call, unless every surface the fetcher serves is excepted.
- Under `cnsa2` the Python SDK refuses construction only when one of its surfaces would negotiate TLS without an exception, because Python restricts TLS 1.3 groups and suites only process-wide, through `OPENSSL_CONF`, and cannot honor per-surface exceptions. A plain-HTTP URL needs no exception and is reported as no TLS. Its signature and digest checks still apply. Both SDKs accept only bare entries for their own transport surfaces, refuse a `:cnsa1` entry on those surfaces, and ignore entries for surfaces they do not use. T1.11 documents `OPENSSL_CONF` as an operator-side measure for a Python process whose peers are all CNSA-capable.
- The Helm chart exposes the profile and omits the variable rather than rendering it empty. It refuses nothing on behalf of the profile. The bundled Postgres connects with a password over `sslmode=disable`, so it needs `postgres` and is flagged *excepted* and *no TLS*; the chart's plaintext service port is outside the profile.

A single switch with no exceptions was rejected, because against current peers it refuses every SaaS identity provider, GitHub, AWS S3, the Sigstore public-good instance, and every public TLS endpoint tested. A setting per surface was rejected, because a value carried over from an old configuration would silently weaken a deployment that believes it complies.

## Ecosystem status on 2026-12-03

Rows marked *tested* come from experiments run for this plan.

| Party | Status |
|:--|:--|
| Go 1.27.4 | `crypto/mldsa` (32-byte seeds, context strings), ML-DSA in `crypto/x509` and `crypto/tls`, and the `SecP384r1MLKEM1024` and `MLKEM1024` groups. The default curve list prefers `X25519MLKEM768` and includes `SecP384r1MLKEM1024`; it omits `MLKEM1024`. TLS 1.3 cipher suites are not configurable, and `ConnectionState` does not expose the handshake signature scheme. *Tested:* `crypto/mldsa` fails under FIPS module v1.0.0, which the `certified` alias selects, and works under v1.26.0 in every FIPS mode. go.dev states that the CMVP-certified iteration of v1.26.0 (certificate #5581) ships from Go 1.27.5, which is unreleased. |
| Python | *Tested:* pyca/cryptography 48.0.0 and later provide ML-DSA-87 with context strings. 47.0.0 has the API and raises `UnsupportedAlgorithm` on the macOS wheel. Python 3.14.5 cannot restrict TLS 1.3 groups or cipher suites per context. An `OPENSSL_CONF` `system_default` section restricts them for the whole process. |
| Node.js | *Tested:* WebCrypto ML-DSA-87 from 24.7.0, with the `context` parameter from 24.8.0 (24.7.0 refuses a non-empty context). `node:crypto` has ML-DSA-87 from 24.6.0 and ignores the context in 24.6.0 and 24.7.0, so an empty-context signature verifies under any context there. Node 22.20.0 and later verify ML-DSA through an imported SPKI key without a context. No 22.x release has WebCrypto ML-DSA. On Node 24.8.0, a `node:https` request through an `https.Agent` restricted to TLS 1.3, the CNSA groups, and AES-256-GCM reaches `SecP384r1MLKEM1024` and `MLKEM1024` servers and refuses X25519, X25519MLKEM768, and AES-128-only servers, with no change to process-wide defaults. A `checkServerIdentity` callback refuses a P-256 leaf during the handshake. A callback that omits `tls.checkServerIdentity` disables hostname verification. |
| Signing services | AWS KMS offers `ML_DSA_87` keys in FIPS 140-3 Level 3 HSMs, signing up to 4 KB in `RAW` mode and larger messages through an external μ value. Google Cloud KMS announced general availability of ML-DSA signatures. *Tested:* OpenSSL 3.6 signs ML-DSA-87 raw messages and RFC 9882 CMS signatures. |
| Interop | *Tested:* Go, cryptography 48 and later, Node 24.8.0 and later, and OpenSSL 3.6 sign and verify each other's ML-DSA-87 signatures with context strings, using a 32-byte seed or seed-only PKCS#8 and a raw or SPKI public key. OpenSSL's default private-key file holds the seed and the expanded key, which Go and cryptography refuse; `-provparam ml-dsa.output_formats=seed-only` produces the accepted form. |
| Sigstore tools | *Tested:* cosign v3.1.6 verifies ML-DSA-44, 65, and 87 blob signatures and key-signed v0.3 bundles; cosign v3.0.6 cannot load the keys. No cosign version generates, imports, or signs with ML-DSA. cosign imports and signs with a P-384 key. sigstore-go v1.4.1 verifies ML-DSA-87 and P-384 key-signed bundles with the empty context, and its new `KeyVerifier` returns not implemented. `@sigstore/verify` 4.1.4 verifies ML-DSA-87 and refuses P-384 with SHA-384 in the DSSE, checkpoint, and signed-entry-timestamp checks, because `@sigstore/core` 4.0.2 defaults EC keys to SHA-256. sigstore-python 4.6.0 has no key-signed verification. |
| Sigstore services | The post-quantum stack is a separate deployment with Bundle v2. A production post-quantum public-good instance is targeted for mid-2027, and the classical instance is planned to turn down in 2029 or 2030. *Tested:* the public-good root holds P-384 Fulcio and TSA intermediates, a P-256 Rekor v1 key, an Ed25519 Rekor v2 key, and P-256 CT log keys. GitHub's instance holds P-384 CA and TSA certificates. Neither holds an ML-DSA key. |
| TLS peers | *Tested:* no public endpoint accepts `SecP384r1MLKEM1024`, including GitHub, GitLab, Bitbucket, S3, Google, Entra, Okta, Auth0, the Sigstore services, OpenAI, PyPI, npm, and Cloudflare. Google endpoints accept `MLKEM1024`. GitHub and Bitbucket refuse P-384 and every post-quantum group. Entra negotiates P-384 with AES-256-GCM. Every peer tested accepts AES-256-GCM when it is the only suite offered. npm and Okta tenant domains serve TLS 1.2 only. |
| Identity providers | *Tested:* Google, Entra, Okta, Auth0, GitHub Actions, and Sigstore publish only RSA-2048 keys, and GitLab adds one RSA-4096 key. RFC 9964 registers ML-DSA-87 for JWS with the empty context and the `AKP` key type. *Tested:* a custom golang-jwt method needs about 40 lines, and an ML-DSA-87 token is about 6.4 KB. |
| SSH | *Tested:* `golang.org/x/crypto` v0.59.0 (the repository version and the latest) offers ML-KEM-768 as its strongest key exchange. GitHub, GitLab, and Bitbucket negotiate `mlkem768x25519-sha256` and offer no P-384 host key. No library or forge offers ML-KEM-1024. |
| Bitbucket | *Tested:* Bitbucket Cloud sends `X-Hub-Signature: sha256=<hex>`. |

## Tier 1

Every change in this tier is additive or refuses only an unsafe input, and every party it depends on can do it today.

| ID | Change | Spec |
|:--|:--|:--|
| T1.1 | **Outbound policy package** (D5), with the static check, the third-party constructor list, the `default` regression tests, and the `cnsa2` integration test. Route every outbound connection through it: the audit destinations, object storage and its IAM client, Postgres, the embedding providers, the vector stores (Pinecone, Qdrant, Weaviate), outbound webhooks, SMTP notifications, OIDC discovery and JWKS, the web UI code exchange, Sigstore and TUF, attestation bundle fetch and the GitHub API, URL probes at ingest, Git over HTTPS and SSH, OTLP tracing, server-source sync, and the MCP server's and CLI's registry and presigned-URL clients. | §13.12 |
| T1.2 | **Identity keys.** Enforce the RSA minimum and the curve binding, add `PS256`, `PS384`, and `PS512`, and accept `ML-DSA-87` JWS for runtime keys and OIDC tokens: an `AKP` JWK with a required `alg`, a key whose parameter set is checked to be ML-DSA-87, and the empty context. | §6.3.2, §6.3.3 |
| T1.3 | **Digest tag hardening.** The registry-managed signer and verifier, and both SDKs, accept exactly `sha256` with 32 bytes and `sha384` with 48 bytes, in lower-case hex. This ships in 0.8.0 with T1.13. Today `decodeContentHash` discards the tag, so `md5:` is signed as a 16-byte message and a signature over `sha256:X` verifies for `sha3-256:X`. No verifier is exploitable today, because every verifier recomputes the digest. | §4.7.9 |
| T1.4 | **ML-DSA-87 for Podium signatures, opt-in** (D1, D3). Every verifier (registry admission, MCP server, CLI, Python SDK, and TypeScript SDK) accepts ML-DSA-87 keys in the existing carriers and ML-DSA-87 signatures in the existing `signature` member. `podium admin signing-key generate` and `rotate` take `--algorithm`. `generate` uses the release default (`ed25519` on release N) and reads no environment variable, as today. First-start generation uses the release default, or ML-DSA-87 under `cnsa2`. `rotate` defaults to the algorithm of the key it replaces. An operator who wants another algorithm for the registry key or the anchor key runs `generate --algorithm` before the first start. Anchors sign the chain head under the tag that its length names (`sha384:` for 96 digits), and the anchor message format is announced to external auditors. The anchor shared-key refusal compares keys of any algorithm. A test signs an anchor over a file that mixes 64-digit and 96-digit links. The anchor key is replaced with `generate --algorithm ml-dsa-87` at a new path, or with `rotate` followed by deleting the `verify:` line. The anchor loader and `cnsa2` ignore `verify:` lines in the anchor file. When a configured delivery key or an attestation-policy signer is ML-DSA-87, an SDK runs a known-answer test at construction through the API it uses (WebCrypto in TypeScript): a fixed ML-DSA-87 vector signed under a Podium context must verify under that context and fail under the empty context. A runtime that fails the test refuses construction with `config.signature_provider_unavailable`, which covers Node 24.6.0 and 24.7.0, cryptography earlier than 48, and runtimes linked against OpenSSL earlier than 3.5. A client with Ed25519 keys only runs as today. The documentation states how auditors verify anchors and delivery signatures with OpenSSL 3.5 or later, including the context string and the seed-only key form. `podium verify --self-test` and the SDKs' `selfTest()` run the known-answer test on demand. Add ML-DSA-87 vectors to `test/vectors` and to the test harnesses. | §4.7.9, §4.7.10, §6.2, §7.6.3, §8.6, §13.12 |
| T1.5 | **SHA-384 acceptance.** Every verifier accepts `sha384:` wherever it accepts `sha256:`, applies the D4 verification rule, and accepts 96-digit audit links. Every consumer applies the request binding to `sha384:` content pins, which match the `content_digest` that record `/3` frames (T1.13). Pin syntax stays case-insensitive; the lower-case rule of T1.3 applies to stored and signed digests only. A release-N registry has no stored `content_digest`, so it refuses a `sha384:` pin with `registry.invalid_argument` and `details.constraint` set to `pin_algorithm`. A consumer whose served `content_digest` does not match a `sha384:` pin refuses with `materialize.request_mismatch` and `details.constraint` set to `content_digest`. A served digest with an unknown tag or a malformed value is refused with `materialize.content_hash_mismatch`, and a CLI argument with one exits 2. The package and layer digest serializations `/2` are defined and computed, and `podium attest` writes the `/1` and `/2` digests into each in-toto subject. Ingest ignores and reports a bundle whose artifact subject lacks a well-formed `sha256` member (D4), without failing the ingest step, so the §7.3.5 hidden-version filter (`namesHiddenVersion`), which matches subjects on `sha256` and the stored `/1` package digest, needs no change. This affects only third-party bundles: a bundle that mixes such a subject with `sha256` subjects links through the others today and is ignored whole from release N, which the changelog states. Podium's own writer always emits `sha256`. The `/2` digest serializations are fixed in the release N spec change. | §4.7.6, §4.7.10, §4.7.11, §7.2, §7.3.5, §7.6.2, §8.6 |
| T1.6 | **Key-based author signers.** Go, Python, and TypeScript verifiers accept ECDSA P-384 with SHA-384 and ML-DSA-87 with the empty context. The TypeScript SDK verifies key-signed DSSE in Podium code, because `@sigstore/verify` refuses P-384 with SHA-384. No Sigstore tool signs ML-DSA-87, so authors sign outside Podium through two existing commands. `podium attest --format statement --public-key <file>` writes, for each statement, the statement (always with its signed-time subject, and with `sha256` and `sha384` subject digests), the DSSE pre-authentication encoding (PAE) to sign, and, for a signer with a raw-message limit, the value to sign instead: the ML-DSA external μ, SHAKE256(SHAKE256(pk, 64) ‖ 0x00 ‖ 0x00 ‖ PAE, 64), or SHA-384(PAE) for P-384. The author signs with the empty context using OpenSSL 3.5 or later (`openssl pkeyutl -sign -rawin`), AWS KMS or Google Cloud KMS, or an HSM. The statement step writes `<stem>.pae`, `<stem>.mu` for an ML-DSA-87 key, and `<stem>.sha384` for a P-384 key, per statement, where `<stem>` is the §7.3.5 statement file name `podium-statement-<n>`. An ML-DSA-87 signer signs `<stem>.pae` (pure, empty context) or `<stem>.mu` (external μ). A P-384 signer signs `<stem>.pae` with SHA-384 (`openssl pkeyutl -sign -rawin -digest sha384`) or signs the prehash in `<stem>.sha384`. `podium attest import --statement <file> --signature <file> --public-key <file>`, with the pair repeatable for a layer that produces several statements and `--signature-format raw` (default) or `base64`, may be combined with bundle operands in one run, with pruning over every bundle that the run writes, always reads the layer at `--root` and `--commit`, recomputes the PAE from the statement, re-derives the statement's subjects from the layer at `--commit` (the signed-time subject excepted) and refuses a mismatch, normalizes a raw ECDSA signature to DER, builds the key-signed v0.3 bundle (D7), and applies the existing `--public-key` acceptance check. Podium never reads an author's private key. The μ path is blind signing, so the documentation tells authors to run the statement step in the signing environment. Authors who use cosign can still sign with an imported P-384 key. Authors keep their P-256 bundle beside the new one, and register the new key in a trust policy only after every registry and consumer that loads that policy runs release N. | §4.7.11, §7.3.5 |
| T1.7 | **Operator-defined Sigstore instances** accept P-384 leaves, log keys, and TSA keys as a CNSA 1.0 option, admitted at `attestation:cnsa1`, in Go, where sigstore-go v1.4.1 verifies P-384, and in Python. The TypeScript SDK refuses a P-384 instance with a named error (T3.7). | §4.7.9, §4.7.11 |
| T1.8 | **The `cnsa2` profile**: `PODIUM_CRYPTO_PROFILE`, `PODIUM_CRYPTO_EXCEPTIONS` with its two levels, the posture table, the evaluation at startup, at registration, and per connection or response, `config.crypto_profile_violation` at startup and `registry.invalid_argument` at registration, `materialize.crypto_profile_violation`, the posture classes, the profile report in each process, the exception-name rules, algorithm reporting in `podium verify` and `podium attest check`, the client-certificate check, the TypeScript SDK's per-surface agents and leaf check, the Python SDK refusal, and the Helm chart value. The profile covers the surfaces that exist in each release and grows as later items land. | §4.7.9, §6.10, §7.3.1, §7.6.3, §13.12, new §13.12 subsection |
| T1.9 | **SHA-384 webhook signatures.** Every outbound webhook and notification delivery adds a second header that carries `sha384=<hex>` under the same secret, beside the existing `X-Podium-Signature: sha256=<hex>`. Receivers that ignore it are unaffected, and the change needs no setting and no API change. Under `cnsa2` the delivery omits the SHA-256 header unless the `webhooks` surface is excepted. | §7.3.2, §8.2 |
| T1.10 | **Release signing.** Publish a `SHA384SUMS` file that covers the binaries, archives, and container image digests, with a detached ML-DSA-87 signature (empty context) from an offline or HSM-held key. A container image stays addressed by its SHA-256 manifest digest, which the release-provenance row of Tier 4 records. Publish the public key in the repository and on the documentation site, and document verification with OpenSSL 3.5 or later. | none |
| T1.11 | **Deployment documentation and FIPS build.** Document an OpenSSL 3.5 or later proxy restricted to `TLS_AES_256_GCM_SHA384`, `SecP384r1MLKEM1024`, and `MLKEM1024`, with an ML-DSA-87 or P-384 certificate, placed beside the registry so the plaintext hop stays inside the host or pod, and how to keep the existing bind guards in force when a proxy forwards remote traffic to a loopback bind (declare the front end, or set `PODIUM_METRICS_TOKEN`). State that a Go-based proxy cannot meet CNSA 2.0, and how `OPENSSL_CONF` restricts a Python process. Ship a FIPS build variant with `GOFIPS140=v1.26.0`, labelled as the in-process module until Go 1.27.5 ships the certified iteration. | none |
| T1.12 | **Cache-miss rule.** In `always-revalidate` and `offline-first`, the MCP server treats every §6.6 step-2 refusal of a cached record as a cache miss, as it treats `materialize.signature_invalid` today, and logs each miss. Option B's entity tag covers the record version, so an `always-revalidate` consumer already replaces cached `/2` records at the first revalidation after it starts asking for `/3`; T1.12 covers `offline-first`, which does not revalidate a present record, and the end of SHA-256 acceptance. | §6.5, §6.6 |
| T1.13 | **SHA-384 in delivery record `/3`, in 0.8.0** (D4). Decided on 2026-12-04. A pull request separate from option B, merged after it and before 0.8.0 is tagged, changes option B's unreleased `/3`: the serialization frames `content_digest` after the content hash and, for each resource, the SHA-256 and the SHA-384 hash after the path; the `delivery_hash` of `/3` is SHA-384, served as `sha384:<96 hex>`; `/2` is unchanged. The registry computes the SHA-384 values per response from the bytes admission already read, and serves `content_digest` and each resource's SHA-384 hash as new members of the `load_artifact` body, batch entries, and resource references. Every consumer (MCP server, `podium sync`, `podium verify`, and both SDKs) reconstructs `/3` with the new values, checks each body against both resource hashes, refuses a `/3` whose `delivery_hash` is not `sha384:` and a `/2` whose `delivery_hash` is not `sha256:`, and verifies the delivery signature over the 48-byte digest. The registry-managed signer and verifier accept exactly `sha256` with 32 bytes and `sha384` with 48 bytes (T1.3, which ships with this item). §4.7.11 step 5 keeps computing `/1` package digests from the SHA-256 resource hashes, and §6.6 step 2 gains the tag check. Option B's negotiation, entity tag, lock floor, and consumer rules are unchanged. The cross-language vectors gain `/3` cases. | §4.7.9, §4.7.10, §4.7.11, §6.6, §7.2, §7.6.2 |
| T1.14 | **SHA-384 audit links under `cnsa2`.** A `cnsa2` audit writer appends 96-digit links from release N, and any release-N writer that opens a file holding any 96-digit link continues with SHA-384, so a process started without the profile does not append SHA-256 links to a `cnsa2` file. The rule takes effect when a writer opens the file, so operators restart the other writers of a file after enabling `cnsa2`. A retention or erasure rewrite hashes under SHA-384 when the profile is `cnsa2` or when the file already holds a 96-digit link, so a rewrite by a process started without the profile never shortens a link. Every Podium verifier accepts mixed-length files (T1.5), and an external chain verifier must accept SHA-384, which the operator who selects `cnsa2` controls. | §8.4, §8.5, §8.6 |
| T1.16 | **Required STARTTLS for notification email.** `PODIUM_NOTIFICATION_SMTP_TLS` takes `opportunistic` (the default, today's behavior) or `required`, independent of the profile. With `required`, a notification is not sent when the server does not offer STARTTLS, and the failure is logged and counted as a delivery error. The variable joins the §13.12 white-space class, because an empty value would select the weaker default. Postgres needs no such setting, because the DSN's `sslmode` already closes its fallback. | §8.2, §13.12 |

## Tier 2

Every change in this tier needs an ordered rollout that Podium documents, and Podium controls both ends unless the row says otherwise.

| ID | Change | Backward compatibility | Spec |
|:--|:--|:--|:--|
| T2.1 | **New keys default to ML-DSA-87.** The release default of `generate` and of first-start generation becomes `ml-dsa-87`. Existing key files keep their algorithm, and `rotate` keeps the algorithm of the key it replaces. A new registry whose consumers run a release older than N, or run on a runtime below Node 24.8.0, cryptography 48, or OpenSSL 3.5, runs `podium admin signing-key generate --algorithm ed25519` for its registry key and anchor key before the first start. The SDKs keep their declared floors and rely on the known-answer test, so SDK users who never configure an ML-DSA-87 key are unaffected. The default changes no earlier than the end of Node 22 LTS (April 2027). | wire for a new registry with older consumers or older runtimes | §4.7.9, §8.6, §13.10, §13.12 |
| T2.2 | **Stored SHA-384 values** (D4): `content_digest` stored per row and indexed for `sha384:` content pins, stored-row signatures and registry-managed `podium sign` over `content_digest`, and the lock `package_digest` under `/2`. `content_hash` and object-store keys stay SHA-256. N+1 is a release that migrates stored values and follows the existing procedure: every release-N process stops, the operator takes a backup, and outside the default SQLite layout the operator runs `sign-stored-rows --dry-run` and `sign-stored-rows --plan-digest=<digest>` before the first start, which `refuseUnmigratedStore` enforces under a new completion marker. On Helm the migrate Job runs it, without `--atomic`. The rewrite gates each row on its stored `content_hash` and the signature over it, as today, writes `content_digest`, and signs it. Later rewrites, `sign-stored-rows`, and the `--plan-digest` inputs key on `content_digest`. Admission recomputes both `content_hash` and `content_digest` and refuses either mismatch, and it verifies the signature over `content_digest` alone. A rollback to N is a backup restore, as for every release that migrates stored values. The registry runs N+1 before authors write `sha384:` pins. The §11 equivalence test runs under both lock algorithms. | migration (rollback by backup restore); wire for `sha384:` pins against older consumers and older registries, and for `podium sign` signatures verified on older releases | §4.7.6, §4.7.9, §7.5.3, §11, §13.4 |
| T2.3 | **Audit chain under SHA-384 by default**, distinguished by length. A retention or erasure rewrite re-hashes the whole file under the current algorithm and records the superseded head, which the existing `superseded_head` reconciliation covers. A verifier accepts each link under the algorithm its length names, so a file that processes of two releases append to during a staggered upgrade still verifies. External chain verifiers and anchor auditors update, so the changelog announces the change. | wire for external chain verifiers and auditors, announced | §8.4, §8.5, §8.6 |

## Tier 3

Every change in this tier depends on a party that supports the algorithm only partially. The `cnsa2` profile already enforces these surfaces (T1.8). The rows record what the operator can reach without an exception.

| ID | Surface | Constraint |
|:--|:--|:--|
| T3.1 | Outbound TLS under `cnsa2` | Self-hosted peers behind OpenSSL 3.5 or later comply. No public endpoint tested accepts `SecP384r1MLKEM1024`, and only Google accepts `MLKEM1024`. Go-based servers select AES-128-GCM. |
| T3.2 | JWS under `cnsa2` | Self-hosted identity providers and runtime issuers that sign with ML-DSA-87 comply. Those that sign with ES384 or RSA of at least 3072 bits reach a CNSA 1.0 posture with `identity:cnsa1`. |
| T3.3 | Git over SSH under `cnsa2` | A CNSA 1.0 configuration (`ecdh-sha2-nistp384`, `aes256-gcm`, a P-384 host key, and a P-384 user key) reaches a CNSA 1.0 posture with `git-transport:cnsa1` against a self-hosted server. The public forges offer no P-384 host key. No CNSA 2.0 SSH key exchange or user key exists. |
| T3.4 | Python SDK TLS | Python restricts TLS 1.3 groups and suites only process-wide through `OPENSSL_CONF`, so a `cnsa2` Python client excepts its transport surfaces. A per-surface restriction needs a runtime change. |
| T3.5 | Sigstore Bundle v2 (D7) | sigstore-go's managed-key and PKI verifiers are unimplemented, ML-DSA-87 is pending in sigstore-go signing, and the post-quantum public-good instance is targeted for mid-2027. |
| T3.6 | LMS release signing | Needs an HSM that tracks state. User-side LMS verification tooling is sparse. |
| T3.7 | P-384 Sigstore instances in the TypeScript SDK | `@sigstore/core` 4.0.2 hashes EC keys with SHA-256 in the DSSE, checkpoint, and signed-entry-timestamp checks, and whether `@sigstore/verify` exposes those checks separately is unverified. The SDK refuses such an instance with a named error until an upstream fix lands. |

## Tier 4: documented exceptions

These surfaces depend on parties that cannot produce or verify CNSA 2.0 algorithms. A `cnsa2` deployment that uses one names its surface in `PODIUM_CRYPTO_EXCEPTIONS`: keyless and certificate signers fall under `attestation`, Rekor hashing and the Sigstore endpoints under `sigstore`, SaaS tokens and PKCE under `identity`, inbound HMAC under `webhook-receiver` (evaluated per delivery), presigned SigV4 under `objectstore`, SCRAM under `postgres`, Git object IDs under `git-objects`, and SSH under `git-transport`. Release provenance and browser-facing TLS are outside the runtime posture.

| Surface | Constraint |
|:--|:--|
| Sigstore keyless signing and certificate-signer attestations on public-good and GitHub | P-256 leaves on public-good, P-256 CT log keys, P-256 Rekor v1 and Ed25519 Rekor v2 log keys, and TUF metadata keys, until the post-quantum public-good instance exists |
| Release provenance | GitHub artifact attestations, npm provenance, and PyPI attestations use Sigstore with classical keys. Homebrew and Scoop pin SHA-256. Container images are addressed by SHA-256 manifest and layer digests. |
| Postgres authentication | lib/pq authenticates with SCRAM-SHA-256 inside the TLS session, and Postgres offers no SHA-384 variant |
| SaaS identity-provider tokens | Every major provider signs RS256 with RSA-2048 keys. An ML-DSA-87 token also exceeds the 4 KB browser cookie limit. |
| Inbound webhook HMAC | GitHub, GitLab, and Bitbucket sign with HMAC-SHA256 |
| Presigned object-store URLs | AWS SigV4 uses HMAC-SHA256 |
| PKCE | RFC 7636 fixes `S256` |
| Git object IDs | Repositories use SHA-1, and go-git v5 reads SHA-1 only. Attestation digests carry content integrity. |
| Browser-facing TLS and Go-based TLS servers | Go selects AES-128-GCM when offered, and browsers do not offer `SecP384r1MLKEM1024` |
| SSH key exchange and keys | No library or forge offers ML-KEM-1024 or an ML-DSA-87 key type |
| Rekor log hashing | The Rekor Merkle tree uses SHA-256 |

## Reviewed with no change

- Bearer secrets (SCIM tokens, the operator token, the metrics token, and the trusted-proxy secret) are random values compared in constant time, and involve no hash or signature.
- The web UI session cookie carries the identity provider's access token, so its posture is the identity provider's (Tier 4) plus browser TLS (Tier 4). The pre-authorization cookie holds the state and the PKCE verifier and needs no MAC.
- Podium encrypts no data at rest itself. Secrets are 32 random bytes from `crypto/rand`.
- Test harnesses (`internal/testharness`, `tools/minttoken`) gain ML-DSA-87 and P-384 fixtures with T1.4 and T1.6 and need no profile handling.

## Release sequencing

Release N is the first release after option B's 0.8.0. Skipping release N (upgrading from N-1 directly to N+1) is not supported, because it combines the stored-value migration and the audit link change with the key and digest changes of release N in one step.

0. 0.8.0 ships option B and, in a separate pull request after it, the SHA-384 additions to record `/3` and the digest tag rule (T1.13 and T1.3). Delivery digests are SHA-384 once registry and consumer run 0.8.0.
1. A proposal pipeline run stages the spec changes for D1, D3, D4, D5, the profile, and the rest of Tier 1.
2. Release N ships Tier 1. Defaults are unchanged.
   - Operators may rotate to ML-DSA-87 (D3) once every registry replica and every consumer runs release N on a runtime that passes the known-answer test.
   - A consumer downgraded below release N keeps working with cached `/3` records, because 0.8.0 reads them.
   - A `cnsa2` registry on release N writes SHA-384 audit links. Its posture reports `stored-rows` as excepted by release until T2.2. It names `content-pin` where content pins are used until T2.2 adds `sha384:` pins, and `signing` while any Ed25519 key remains in its configuration. The operator restarts every other writer of a shared audit file after enabling `cnsa2`.
   - A `cnsa2` consumer refuses `/2` records, so its registry runs 0.8.0 or later. An `offline-only` `cnsa2` consumer empties its content cache or loads every cached artifact once after the switch.
   - Authors who move a key-signed bundle to ML-DSA-87 or P-384 keep the P-256 bundle beside it until every consumer runs release N.
3. Release N+1 ships T2.1 and T2.2.
   - N+1 follows the procedure for releases that migrate stored values: every release N registry process stops, the operator takes a backup, and outside the default SQLite layout runs `sign-stored-rows --dry-run` and `--plan-digest` from the N+1 binary before the first start. On Helm the migrate Job runs, without `--atomic`.
   - The registry runs N+1 before authors write `sha384:` pins, and consumers that use them run N or later.
4. T2.3 ships in N+1 or N+2 with a changelog notice for external chain verifiers and anchor auditors that read deployments under `default`.
5. Tier 3 and Tier 4 rows move as their constraints clear.

The steps after which a plain binary revert no longer works are D3 step 3 for the registry and step 4 for consumers (an ML-DSA-87 key in a key file or key list), the first N+1 start (rollback by backup restore), and a retention or erasure rewrite under SHA-384, after which no SHA-256 link remains for an older verifier.

## Rolling back

**From release N to N-1.** Each item below fails closed on N-1. The operator applies the remedies on release N, in order, before reverting the binaries:

| Data written on release N | Behavior on N-1 | Remedy on release N |
|:--|:--|:--|
| An ML-DSA-87 registry key, and stored rows re-signed under it | The registry, `podium-mcp`, and the SDKs refuse a key file or key list with a 2592-byte value, and every re-signed row fails stored-row admission | Rotate back by the existing rotation procedure (`docs/signing-and-attestation/registry/delivery-keys.md`) with `--algorithm ed25519`: give every consumer the printed key set before the restart (with `--staged-out` across replicas), restart, run `sign-stored-rows` until it reports no row under the ML-DSA-87 `key_id`, delete that `verify:` line, restart, and remove the ML-DSA-87 key from every consumer's set. The alternative is the key file and store backed up at D3 step 2, restored together, with the ML-DSA-87 key removed from every consumer's set. |
| An ML-DSA-87 anchor key | The registry refuses to start | Generate or restore an Ed25519 anchor key, and keep the ML-DSA-87 public key for auditors |
| ML-DSA-87 or `PS*` entries in the runtime keys file | The registry refuses to start | Remove the entries |
| P-384 or ML-DSA-87 key-based signers in a trust policy | The policy, or the registry start, is refused | Remove them, keeping a P-256 signer |
| 96-digit links in an audit file | Verification reports a false gap on every pass | Start a new audit file |
| `PODIUM_CRYPTO_PROFILE=cnsa2` | N-1 ignores it and runs `default` without a warning | Treat the deployment as not under `cnsa2` until it runs release N again |
| Webhook receivers that verify only the SHA-384 header | N-1 sends only `X-Podium-Signature: sha256=` | Re-enable SHA-256 verification on each receiver |

**From release N+1 to N.** Restore the backup taken before the first N+1 start, as for every release that migrates stored values, and revert the registry and its consumers together. Writes made on N+1 are lost: versions ingested on N+1 disappear from the registry while offline caches may keep them, and `sha384:` content pins written after the upgrade no longer resolve. Consumers need no cache clear for the record format, because N+1 serves the same `/3` as N. Restoring the store also removes the N+1 completion marker, so the next N+1 upgrade runs the rewrite again.

**Below option B's 0.8.0.** Option B's rollback floor applies: a backup restore, which discards every write made after the upgrade.

## Open questions

1. Whether ML-DSA-87 key-signed attestations use the v0.3 bundle label now (T1.6), which cosign v3.1.6, sigstore-go, and `@sigstore/verify` verify today but the Sigstore plan rejects, or wait for Bundle v2 (T3.5). The plan recommends v0.3 now, because Podium's verifiers carry the trust decision. RFC 9882 CMS signatures under a private ML-DSA-87 certificate authority are the alternative if X.509 identities are wanted, at the cost of a second attestation format and a CMS parser in every verifier.
2. Whether the surface names fixed in the profile model need further splitting before the proposal, for example separate surfaces for presigned fetches and the registry's object store.
3. Whether the registry exposes its posture through an endpoint in addition to the startup log.
4. When Podium drops SHA-256 integrity digests and the D6 read paths. Dropping the `sha256` subject requirement needs a stored `/2` package digest for every row, written by a §13.4 fill that reads object storage, and a hidden-version filter that matches on it.
5. The name of the SHA-384 webhook signature header (T1.9).
6. Whether the Helm chart later renders an in-pod OpenSSL front end, so that a chart install's inbound path is CNSA 2.0. Revision 4 proposed it, and revision 5 removed it (see Changes in revision 5).
7. Whether release N coincides with option B's 0.9.0, which ends `/2` acceptance (issue #345).
8. Decided on 2026-12-04: option B's `/3` takes the SHA-384 additions in 0.8.0, through a separate pull request after option B (T1.13).
9. Decided on 2026-12-04: add `PODIUM_NOTIFICATION_SMTP_TLS` (T1.16).

## Release obligations

- Every new startup refusal, changed default, migration, and noticeable behavior change gets an upgrade note and a changelog entry, as `documentation-updates.md` and `release-process.md` require. `designs/pqc-cnsa2-upgrade-and-config.md` lists them.
- A release whose diff touches `pkg/sign` (T1.3, T1.4, and T1.6) runs the Sigstore live smoke before tagging.
- T1.10 changes the release workflow, so `release-process.md` and `RELEASING.md` change with it.
- `config.crypto_profile_violation`, `materialize.crypto_profile_violation`, the new causes of `config.signature_provider_unavailable`, `registry.invalid_argument` (`crypto_profile`, `pin_algorithm`), `materialize.request_mismatch` (`content_digest`), and `materialize.content_hash_mismatch` get §6.10 entries and `// Matrix:` tests.
- RFC 9964 (ML-DSA for JOSE and COSE) and RFC 9882 (ML-DSA in CMS) were confirmed against the IANA JOSE registry and the RFC Editor.
- The chart's new values get `docs/deployment/modes/helm-chart.md` entries and chart tests.

## Defects found during the assessment

- **Bitbucket webhook verification refuses every Bitbucket Cloud delivery.** Bitbucket sends `X-Hub-Signature: sha256=<hex>`, and `Bitbucket.Verify` (`pkg/layer/webhook/webhook.go:137`) compares the whole value as hex. The unit tests pin the prefix-less form. Atlassian's documented test vector is refused. This is a functional bug outside the PQC work and ships as its own fix.
- **The registry-managed signer discards the digest tag** (T1.3). This is hardening; no verifier is exploitable today.
- **The hidden-version filter decides on the artifact ID alone for a row with an empty package digest.** `namesHiddenVersion` (`pkg/registry/core/attestation.go:289`) keys a subject without a `sha256` member, or with an empty one, under an empty digest, which matches a stored row whose `PackageDigest` is empty. A probe subject then yields `404` when such a hidden row exists and `200` when it does not, which is the existence probe that §7.3.5 forbids. This exists on `main` today and ships as its own fix: refuse or ignore subjects without a well-formed `sha256`, and never match an empty digest. The D4 requirement closes it for the PQC work.

## Spec sections affected

§4.7.6, §4.7.9, §4.7.10, §4.7.11, §6.2, §6.3.2, §6.3.3, §6.5, §6.6, §6.9, §6.10, §7.2, §7.3.1, §7.3.2, §7.3.5, §7.5.3, §7.6.2, §7.6.3, §8.2, §8.4, §8.5, §8.6, §11, §13.4, §13.10, and §13.12, plus option B's `/3` definition in §4.7.10, §7.2, and §7.6.2 for 0.8.0 (T1.13). The change to §4.7.9 includes the exception to the empty-value convention for `PODIUM_CRYPTO_PROFILE`.

## Changes in revision 17

Revision 17 applies the findings of an independent review of revision 16, cited as *J*. The review confirmed that SHA-384 in option B's `/3` works with option B's negotiation, marker, lock floor, entity tag, and `require_layer_verification`, that admission needs no extra I/O, and that the SDK verifiers accept a 48-byte digest.

- A leftover in the per-response refusal list named `/3` as refused under `cnsa2`; only `/2` is refused (J1).
- `webhook-receiver` is evaluated when a delivery arrives, so a deployment without push webhooks needs no entry (J2, and the reviewer's simplification).
- The `postgres` warning considers only its startup-decided parts, and its server TLS is per connection (J3).
- The registry's binary-revert boundary is rotation step 3, which rewrites the key file in place (J4).
- T1.3's digest tag rule ships in 0.8.0 with T1.13, and T1.13 lists §4.7.11 and §6.6 (J5, J6).
- Stale wording is fixed: the *unverified* flag, the bundled Postgres needing `postgres`, the SSH `:cnsa1` level, presigned URLs checked per connection in the SDKs, and `stored-rows` not being a valid entry (J7 to J10).

## Changes in revision 16

Revision 16 records the decision on open question 8 and applies the findings of an independent review of revisions 13 and 14, cited as *I*.

- **Record `/3` carries SHA-384 in 0.8.0** (open question 8, decided 2026-12-04). A pull request separate from option B adds `content_digest`, the SHA-384 resource hashes, and a SHA-384 `delivery_hash` to option B's unreleased `/3` before 0.8.0 is tagged (T1.13). Record `/4`, the digest signal, marker value 4, the version-3-or-later rule, the `cnsa2` refusal of `/3`, and the related skew and rollback rows are removed.
- **Cryptography without TLS** (I1). A configured Postgres password runs SCRAM or MD5 and needs `postgres` whatever `sslmode` says, and every S3 request runs SigV4 and needs `objectstore`; both are decided at startup.
- **Evaluation points** (I2). `content-pin` is evaluated per request, the password part of `postgres` at startup, and `stored-rows` is reported automatically as excepted by release, with no operator entry.
- **Forward rotation** (I3). D3 follows the existing procedure: back up, rotate, distribute the printed set, restart, re-sign, remove the old key, and delete its line. The binary-revert boundary moves to step 4 for consumers and step 5 for the registry.
- **lib/pq** (I4). The leaf key is checked whenever the peer presents a certificate, the effective `sslmode` is resolved as lib/pq resolves it, and `prefer` and `allow` need bare `postgres`.
- **Posture flags** (I5). Surfaces carry per-property flags, including *unauthenticated* and *unverified*, and the policy client counts peer-chosen downgrades to plaintext.
- **Surface mapping** (I6). `webhook-receiver` covers inbound HMAC, and the Tier 4 rows map to surfaces. SSH under `:cnsa1` restricts host keys and agent signers (I7). The T1.4 key-generation sentence is corrected (I8). The SDKs use `node:http` for plain URLs and refuse construction only for an unexcepted TLS surface or a failing ML-DSA runtime (I9).

## Changes in revision 15

Revision 15 records the decision on open question 9 (2026-12-04): T1.16 adds `PODIUM_NOTIFICATION_SMTP_TLS` (`opportunistic` or `required`), independent of the profile, which closes the only TLS fallback a deployer could not close.

## Changes in revision 14

Revision 14 narrows the `cnsa2` profile to cryptographic algorithms, at the user's direction. CNSA 2.0 specifies which algorithms to use when cryptography is used; it does not specify whether a connection must be encrypted or whether a consumer must verify signatures.

- The profile no longer forces the consumer verification policy to `always`, no longer requires `sslmode=verify-full`, no longer refuses plain-HTTP URLs or `git://` remotes, and no longer refuses non-loopback binds or changes the bind guards. The `listener` and `verify-policy` surfaces, the fronted-loopback rule, the plaintext dialer checks, and the chart's refusals are removed.
- Where a connection uses TLS, the CNSA checks still apply. Postgres `prefer` and `allow` cannot carry the CNSA configuration, so they need the `postgres` exception, and `require`, `verify-ca`, and `verify-full` get the policy configuration under their own semantics.
- The posture table gains two classes, unprotected (no cryptography by configuration) and opportunistic (TLS that can fall back to plaintext), so an auditor sees every surface that the profile does not cover.
- Open question 9 records a setting that would require STARTTLS for notification email, which is the only fallback a deployer cannot close today.

## Changes in revision 13

Revision 13 applies the findings of an independent review of revision 12 and of the write-up, cited as *H*. The review confirmed that the backup-restore rollback of N+1 and its procedure match the repository's existing rules, and that restoring the store reruns the rewrite on the next upgrade.

- **Rolling back to N-1** (H1). The remedy follows the existing rotation procedure, which distributes the new Ed25519 key to consumers before the restart and re-signs after it. The backup alternative restores the key file and store from before D3 step 3, and the point after which a plain binary revert stops working is D3 step 2 for consumers and step 3 for the registry.
- **URL probes** (H2). `url-probes` applies whenever ingest runs online, because the probes reach whatever URLs authors write, and `PODIUM_INGEST_OFFLINE=true` is the alternative.
- **Startup scope** (H3). The startup report covers what configuration shows. The unused-exception warning applies only to surfaces that startup decides, and the enablement procedure keeps per-connection exceptions until the peer is known to support CNSA 2.0.
- **Surfaces** (H4). `sigstore` carries the TLS to the Sigstore, TUF, and GitHub endpoints, and `attestation` carries signers only, so the SDKs accept `attestation:cnsa1`. P-384 Sigstore instances are admitted at `attestation:cnsa1`, and the remaining "key-based" wording follows D4.
- **`PODIUM_SIGN_KEY_ALGORITHM` is removed** (H5, H10). `generate` and first-start generation use the release default, or ML-DSA-87 under `cnsa2`, and an operator who wants another algorithm runs `generate --algorithm` before the first start.
- **Anchor key** (H6). It is replaced at a new path or rotated with the `verify:` line deleted, and `cnsa2` ignores `verify:` lines in the anchor file.
- **Webhook rollback row** (H7), and the N+1 details: `sign-stored-rows` runs from the N+1 binary, and the N+1 rollback reverts consumers together (H8).
- **External signing** (H9). `<stem>` is the statement file name, each algorithm's signing input is stated, and bundle operands combine with statement pairs in one run.
- Open question 8 is to be settled with option B before the proposal (H10).

## Changes in revision 12

Revision 12 applies the findings of an independent review of revision 11 and of the upgrade write-up, cited as *G*. The review confirmed that option B ignores the digest signal and serves `/3`, that marker-based selection opens no downgrade, that the entity tag and `Vary` handling hold, that the lib/pq change is correct, and that the external-signing flow fits the existing commands.

**Simplification**

- **N+1 rolls back by backup restore** (G2, G3, G6). Revision 11 made the N+1 to N revert a binary revert through dual stored-row verification on release N. The review showed that the dual rule also had to reach the §13.4 planner and `sign-stored-rows`, and that a second upgrade to N+1 would refuse rows written during the revert window. N+1 now follows the repository's existing procedure for releases that migrate stored values, including `sign-stored-rows --dry-run` and `--plan-digest` outside the default SQLite layout (G5), and its rollback is a backup restore. The dual rule and its D6 row are removed.

**Corrections**

- **Rolling back to N-1** (G1). Rotating back leaves the ML-DSA-87 key on a `verify:` line that N-1 refuses, so the remedy now re-signs, deletes the line, restarts, and removes the key from consumers before the revert. The table adds the `cnsa2` row (G14).
- **Surface names** (G4, G10). The profile model fixes the full list of surfaces, including `attestation`, `webhooks`, `smtp`, `audit-export`, `tracing`, `embedding`, `vector`, `registry-client`, `url-probes`, and `verify-policy`, states the TLS scope of `identity`, and gives the SDKs the same names.
- **Signing key setting** (G7). It is renamed `PODIUM_SIGN_KEY_ALGORITHM`, joins the white-space class, does not change the algorithm of `rotate`, and `cnsa2` generates ML-DSA-87 keys.
- **D3 step 6** deletes the Ed25519 `verify:` line, and an exception that covers no violation produces a warning (G8, G15).
- **Attestation scope** (G9). The `sha384` subject requirement applies to ML-DSA-87 and P-384 signers, and P-256 key-based signers need the `attestation` exception.
- **`/3` from option B** (G11). A consumer treats `sha384` subjects as unrecognized when the record carries no SHA-384 resource hashes.
- **`podium verify --signature`** (G12). The fallback is refused under `cnsa2`, and T2.2's rating names the reverse direction.
- **External signing CLI** (G13). Output file names, repeatable statement pairs, the signature encoding, and the layer read are stated, and trust-policy registration waits for release N everywhere.
- **Dropped items** (G15). The RFC numbers are confirmed, the error codes for tag refusals and `sha384:` pin mismatches are named, the known-answer test covers attestation-policy signers, and an anchor over a mixed-length file is tested.
- **SDK floors** (G16). T2.1 no longer raises `engines.node`; the known-answer test carries the requirement.
- **Version 3 checks** (G17). Every option B check of version 3 reads version 3 or later.
- **Open question 8** records the option of putting the SHA-384 additions into option B's unreleased `/3` (G18).

## Changes in revision 11

Revision 11 applies the findings of a full review of revision 10, cited as *F*, and of a backward-compatibility review, cited as *B*. The full review confirmed that the external μ construction is correct for pure ML-DSA with the empty context.

**Design corrections**

- **Record negotiation** (F1, B1). Option B serves `/3` only for the exact value `3`, so a consumer that asked for `4` would have received `/2` from an option B registry and lost layer verification. A release-N consumer now keeps sending `3` and adds a separate digest signal that option B ignores, and the consumer selects the version by the `delivery_record` marker. The lock floor stays 3 (B2).
- **Keyless bundles under `cnsa2`** (F2). The `sha384` subject requirement applies only to bundles accepted under a key-based signer, so the Sigstore exception keeps the generated GitHub workflow usable.
- **Rollback from N+1** (B3). Release N admission accepts a stored-row signature over `content_hash` or `content_digest`, so T2.2 is reversible by binary revert. The Helm migrate Job is stated.
- **Rollback from N** (B4). A new *Rolling back* section lists the data that N-1 refuses and the remedy for each.
- **Runtime floors** (B5, F7). D3 step 1 requires runtimes that pass the known-answer test, `podium verify --self-test` and `selfTest()` check them, and T2.1 waits for the end of Node 22 LTS and raises the SDK floors in the same change.
- **lib/pq under `default`** (B6). The registered configuration applies under `cnsa2` only, and `default` keeps the DSN's `sslmode`.
- **Anchor tag** (B7). Anchors sign the chain head under the tag its length names, and the format change is announced.
- **Auto-generated keys** (B8). `PODIUM_SIGNING_KEY_ALGORITHM` sets the algorithm of first-start keys.
- **`podium verify`** (B9). It falls back from `content_digest` to `content_hash`.

**Simplifications**

- **External signing uses existing commands** (F4). `podium attest --format statement --public-key` writes the bytes to sign and the μ or SHA-384 value, and `podium attest import --statement --signature --public-key` builds and checks the bundle. The flow recomputes the PAE, re-derives subjects from the layer, writes the signed-time subject, handles several statements, and normalizes raw ECDSA signatures (F3).
- **TypeScript P-384 Sigstore instances** move to Tier 3 with a named refusal (F8).

**Smaller corrections**

- D4's object-store argument holds from T2.2 (F5). The `304` statement follows option B's entity tag, and T1.12's rationale narrows to `offline-first` (F6, B17).
- D5 reproduces each surface's current behavior under `default`, keeps the SSH defaults, keeps STARTTLS opportunistic, and extends the static check (B10, F9).
- D6 lists every dual path with a removal condition (B11).
- Release sequencing names release N, forbids skipping it, orders the registry before `sha384:` pins, and lists the irreversible steps (B12, B19).
- A `webhooks` surface keeps the SHA-256 header under `cnsa2` (B13). Each process reports its profile, and the documentation states that older releases ignore it (B14). Unknown exception names refuse, and the enablement order is stated (B15).
- `LockVersion` stays 2 (B16). Weak JWKS keys are skipped and logged, a weak runtime key refuses startup, and third-party bundles without `sha256` are ignored and reported (B18). Pin syntax stays case-insensitive (B19).
- A *Release obligations* section lists the upgrade notes, the Sigstore live smoke, the error codes, and the chart documentation (B20).
- Tier 4 adds Postgres SCRAM-SHA-256 and OCI digests, and D4 lists option B's SHA-256 identifiers (F9). Open questions are renumbered and gain the relation of release N to option B's 0.9.0 (F10).

## Changes in revision 10

Revision 10 replaces the proposed `podium attest sign --key` with external signing. `podium attest prepare` writes the bytes to sign (and the external μ value for a KMS with a raw-message limit), the author signs with OpenSSL, a KMS, or an HSM, and `podium attest assemble --signature` verifies the signature and writes the bundle. Podium never reads an author's private key, the signing step uses tools that support ML-DSA-87 today, and the bundle format and tier are unchanged. The ecosystem table adds the KMS signing services, and open question 1 names RFC 9882 CMS as the alternative container.

## Changes in revision 9

Revision 9 renumbers the plan's delivery record from `/3` to `/4`. The option B design on `feature/same-id-layer-reuse` already defines `podium/delivery-record/3`, which frames the serving layer and is negotiated per request. Record `/4` extends option B's `/3` and reuses its negotiation for T1.13, and the header names the dependency. Earlier *Changes* sections keep the old number.

## Changes in revision 8

Revision 8 applies the minor findings of the review of revision 7, which found the plan converged.

- The `sha256` subject requirement checks a well-formed member, because a presence check admits `"sha256": ""`. The plan states its compatibility effect on third-party bundles.
- Under `cnsa2` every subject, artifact or layer, carries `sha384`.
- T1.5 lists §7.3.5 again, which defines the `podium attest` output.
- The transport construction sets `NextProtos` for HTTP/2 with a custom TLS dialer and keeps `TLSHandshakeTimeout` for tunnelled TLS.
- The audit append rule looks for any 96-digit link in the file at open, which does not depend on the order in which writers restart.
- The defects list adds a pre-existing hidden-version existence probe on `main`, which ships as its own fix.

## Changes in revision 7

Revision 7 applies the findings of an independent adversarial review of revision 6, cited as *Z*. The review confirmed the TypeScript chain walk on Node 24.8.0, including a forged ML-DSA issuer in the sent chain, and the OTLP and digest-rule changes, and found no wrong tier.

- **No existence oracle** (Z1). The revision 6 fallback withheld a bundle by artifact ID alone when a row had no stored `/2` digest, which let a layer author probe for hidden versions through `404` and `200` answers, the probe that §7.3.5's digest match exists to prevent. Revision 7 instead requires `sha256` in every artifact subject while SHA-256 is accepted, leaves the hidden-version filter unchanged, and removes the stored `/2` column and the fallback. The stored `/2` value moves to open question 4. This is a simplification.
- **Subject matching** (Z2). The "either digest" wording is removed with the fallback, so D4's every-recognized-digest rule applies everywhere.
- **Audit appends** (Z3). The append rule takes effect when a writer opens the file, and operators restart the other writers after enabling `cnsa2`.
- **Transport construction** (Z4). D5 states the handshake timeout, `ForceAttemptHTTP2`, and the `TLSClientConfig` check for tunnelled TLS.
- **Profile wording** (Z5). The profile refuses SHA-256 delivery records, `sha256:` pins, and subjects without `sha384`, and lock digests follow the release-bound rule.

## Changes in revision 6

Revision 6 applies the findings of an independent adversarial review of revision 5, cited as *Y*. The review confirmed that consumer-requested `/3` is backward compatible with older registries and cannot loop through the cache, that a stripped request gains nothing, that treating a `cnsa2` loopback bind as fronted restores every bind guard and the `/metrics` rule, that removing the link-local admission breaks nothing, and that no tier promotion was missed.

**Corrections**

- **Hidden-version filter** (Y1). After T1.5 a bundle with `sha384`-only subjects would have bypassed the §7.3.5 hidden-version filter, which keys subjects on `sha256` alone. Ingest now stores the `/2` package digest of every new row from release N, every subject match accepts either digest, and a subject without `sha256` that names a row with no stored `/2` value fails closed.
- **TypeScript chain check** (Y2). The leaf check accepted an ML-DSA-87 leaf under an RSA-2048 CA. The callback now walks `issuerCertificate` and refuses any issuer key other than ML-DSA-87.
- **OTLP environment** (Y3). The policy client carries the `OTEL_EXPORTER_OTLP_*` certificate, client certificate, key, and timeout settings that a passed client would otherwise drop.
- **Plaintext mechanism** (Y4). The check is split between the `Proxy` function or a wrapping `RoundTripper`, `DialTLSContext`, and the plain `DialContext`, because a dial hook sees only an address.
- **Audit and lock rules** (Y5, Y6). The `cnsa2` presence requirement applies to attestation subjects only, audit links verify by length under both profiles, and a release-N writer continues SHA-384 after a 96-digit link.
- **Client certificates** (Y7). Git is removed, because Podium configures no Git client certificate. The Postgres check covers `PGSSLCERT` and the home default, and the OTLP client certificate joins.
- **MCP metrics** (Y8). The token rule applies to the registry listeners, and the MCP server's non-loopback refusal under `cnsa2` is fatal.
- **Rollback and caches** (Y9). Release sequencing qualifies SHA-384 delivery to fresh fetches and adds the cache rule for a consumer downgrade.
- **SDK `:cnsa1`** (Y10). Both SDKs refuse `:cnsa1` only on their own transport surfaces and ignore entries for surfaces they do not use.

**Simplifications**

- `cnsa2` no longer ignores `sha256` (Y11). Every recognized digest must match under both profiles, and `cnsa2` adds a presence requirement.
- The per-response `/2` `package_digest` is removed (Y12). The served member stays the stored value.
- D5 documents that a co-located-only `cnsa2` registry sets `--allow-public-bind` (Y13).

## Changes in revision 5

Revision 5 applies the findings of an independent adversarial review of revision 4, cited as *X*. The review confirmed admission recomputing both digests, the tag-based `/2` and `/3` selection, the batch, ETag, and §6.5 behavior of per-response `/3`, the SHA-384 audit appends, and go-git's refusal of HTTPS-to-HTTP redirects.

**Simplifications and promotions**

- **Consumers ask for `/3`** (X4). A release-N registry serves `/3` when the request asks for it, and every release-N consumer asks, so delivery digests become SHA-384 by default in release N with no dependency on the registry's profile. The `delivery` exception is removed, together with its attestation path, which did not work, and the break for consumers older than release N that a `cnsa2` registry serving `/3` unconditionally would have caused. T2.2 keeps only the stored values.
- **The Kubernetes sidecar topology is removed** (X1, X2, X15). Binding the registry to loopback behind a sidecar turned off the §13.10 bind guards and the `/metrics` token rule, a chart Ingress terminated client TLS outside Podium's view, and the sidecar added a third-party image and probe gaps. Instead, a loopback bind under `cnsa2` counts as fronted, so the guards and the token rule apply in full, and the chart requires the `listener` exception under `cnsa2`. The posture reports the front end as not observable. Open question 6 records the removed option.
- **The link-local plaintext admission is removed** (X5). It admitted plaintext on every surface to cover one client that the AWS `objectstore` exception already covers, and it missed the IPv6 metadata address.
- **The served `/2` `package_digest` is computed per response** (X12), which removes the §13.4 package-digest fill.

**Corrections**

- **`/3` frames both resource digests** (X3), so consumers compute `/1` candidates for attestations signed before the change and the release-N lock stays equivalent.
- The TypeScript leaf check calls `tls.checkServerIdentity` first, which keeps hostname verification (X6). The TypeScript SDK refuses `:cnsa1` entries (X7), routes identity-provider requests through its agents, applies the `fetcher` refusal per call, and refuses runtimes without `node:https` (X8).
- A `cnsa2` Python client refuses construction unless its transport surfaces are excepted, and T3.4 states that `OPENSSL_CONF` restricts TLS process-wide (X9).
- The plaintext rule refuses plain-HTTP requests to non-loopback targets, direct or proxied, admits `CONNECT` tunnels, and checks the dialed address (X10).
- An audit rewrite never shortens a link (X11).
- D4 states that the lock `package_digest` is computed from the delivery record (X13).
- The profile checks Podium's own TLS client certificates (X14).
- The go-git protocol install runs in every binary that links `pkg/layer/source` (X16).

## Changes in revision 4

Revision 4 applies the findings of an independent adversarial review of revision 3, cited as *W*. The review confirmed that the T1.12 cache-miss rule has no loop or abuse path, that dropping the audit monotonic rule is sound, that the second webhook header is sound, and that the third-party constructor entries are correct.

**Corrections**

- **Admission keeps the `content_hash` recompute** (W1). Revision 3 had admission key on `content_digest` instead of `content_hash`, which would have left `content_hash`, and the `sha256:` pins that compare it, unbound to the bytes under `default`. Admission now recomputes both values, the first §13.4 rewrite gates on the stored `content_hash` and its signature, and later rewrites key on `content_digest`.
- **Release N consumers read `/3`** (W2). T1.5 now reconstructs delivery records `/2` and `/3`, selects by the tag of `delivery_hash`, reads `content_digest`, and binds `sha384:` pins. The `/3` format is fixed in the release N spec change.
- **Kubernetes** (W3). The chart binds `0.0.0.0` for kubelet probes, so it could not start under `cnsa2`. T1.15 adds a loopback-bound registry with an OpenSSL sidecar and an `exec` probe through a new `podium-server healthcheck` subcommand. The bind rule covers every listener, including both metrics listeners.
- **TypeScript TLS** (W4). Process-wide TLS defaults could not honor per-surface exceptions and were bypassed by a caller-supplied `fetcher`. The SDK now uses one `node:https` agent per surface with a handshake-time leaf check, refuses `cnsa2` below Node 24.8.0, and refuses a custom `fetcher` under `cnsa2` unless its surfaces are excepted.
- **Two exception levels** (W7). `PODIUM_CRYPTO_EXCEPTIONS` entries take a bare name for the `default` policy or `:cnsa1` for the CNSA 1.0 algorithms. Git transport and Git object IDs become separate surfaces.
- **Git and plaintext mechanics** (W8, W9). go-git gets the policy client for `http` and `https`, `git://` remotes are refused under `cnsa2`, the plaintext check moves from the dialer to the transport's per-request scheme and address check, link-local metadata endpoints are admitted with loopback, and the runtime test gains a plaintext case. pgvector's own Postgres connection is listed.

**Promotions and simplifications**

- **Delivery record `/3` under `cnsa2` is Tier 1** (W5). Admission already reads every body, so the registry computes `content_digest` and the SHA-384 resource hashes per response. The stored per-resource SHA-384 values of revision 3 are removed. A `stored-rows` surface covers the stored-row signature until T2.2.
- **SHA-384 audit links under `cnsa2` are Tier 1** (W6).
- **P-384 Sigstore instances in TypeScript move to Tier 1** inside T1.7, with the implementation cost stated (W15). T3.7 is removed.
- **The TypeScript peer-certificate check moves to Tier 1** inside T1.8 (W4). T3.4 covers Python only.
- **Lock `file_hash` stays a SHA-256 identifier** (W11), which removes its D6 read path and its release switch.
- **Registration refusals reuse `registry.invalid_argument`** with `details.constraint` set to `crypto_profile` (W13).

**Smaller corrections**

- The package and layer digest serializations `/2` are defined in T1.5, because `podium attest` writes SHA-384 subjects in release N (W10).
- D3 step 5 relies on the existing §6.5 rule, states that the refetch happens on the next load, and requires an `offline-only` consumer to empty its cache or load every cached artifact first. The `signing` exception covers the whole time an Ed25519 key remains (W12).
- Startup evaluates every stored registration of every tenant (W13).
- The keyless mode of `podium sign` keeps `content_hash` under the Sigstore exception (W14).
- Every process refuses an empty `PODIUM_CRYPTO_PROFILE`, and only that variable joins the §13.12 white-space class (W16).

## Changes in revision 3

Revision 3 applies the findings of an independent adversarial review of revision 2, cited as *V*. The review confirmed that removing dual signing and the downgrade rule, keeping `key_id`, removing the digest framing, identifying keys by length, and the D4 object-store argument are sound.

**Corrections to designs that did not work**

- **Content pins and `podium sign`** (V1). After T2.2 a `sha256:` content pin and `podium sign` would still bind bytes through SHA-256 while the posture called `content_hash` an identifier. T2.2 now stores `content_digest`, the SHA-384 digest of the content serialization that the stored-row signature already needed (V8). The delivery record frames it, `podium sign` uses it, and `sha384:` pins select by it. `cnsa2` refuses `sha256:` pins unless excepted.
- **Cache transitions** (V2). The ETag is the content hash and a `304` keeps the cached signature, and the cache-miss rule fired only on `signature_invalid`. T1.12 extends the rule to every step-2 refusal, and D3 step 5 removes the key while the consumer revalidates.
- **Runtime surfaces** (V3). The profile is now evaluated at startup, at registration with `config.crypto_profile_violation`, and per connection or response.
- **Plaintext** (V4). The policy's dialer refuses connections without TLS to non-loopback addresses under `cnsa2`, SMTP requires STARTTLS, and the registry refuses a non-loopback bind unless `listener` is excepted. The per-surface list of three is removed.
- **Library default clients** (V5). The static check covers `http.DefaultTransport` and the package-level request functions. D5 lists the third-party constructors that receive the policy client, and a `cnsa2` integration test asserts each refusal.
- **Audit chain** (V6). The rule that refused a SHA-256 link after the first SHA-384 link is removed, because several processes of different releases append to one file during an upgrade. This is a simplification.
- **TypeScript Sigstore** (V7). P-384 instances in the TypeScript SDK move to T3.7, because `@sigstore/verify` defaults EC keys to SHA-256 in three checks.

**Smaller corrections**

- D5 states that `VerifyConnection` cannot see the handshake signature scheme and limits RSA leaves to excepted surfaces (V9).
- T1.4 specifies a known-answer test for ML-DSA support, which catches Node 24.6.0 and 24.7.0 (V10).
- T1.9 replaces the per-receiver setting with a second SHA-384 header on every webhook and notification delivery, which restores notifications (V11).
- The TypeScript SDK's TLS defaults check moves to Tier 1 inside T1.8 (V12).
- Lock `file_hash` migrates with T2.2. Algorithm reporting in `podium verify` and `podium attest check` returns in T1.8. SSH user keys join T3.3. §6.6, §6.9, §7.3.1, §7.3.5, and §8.2 join the spec list. The profile variables join the §13.12 white-space class, and the chart omits an empty value (V13).
- T1.6 states that it adds `podium attest sign --key` and specifies its key format (V14).
- D1 names the seed-paste mistake and the Ed25519 caveat for equal-length digests (V15).
- D3 and Release sequencing state the replica upgrade, the `cnsa2` exceptions on release N and during rotation, the `cnsa2` consumer order at N+1, and the §13.4 stop for T2.2 (V16).
- The D4 verification rule no longer contradicts accepting SHA-256 under `default` (V17).

## Changes in revision 2

Revision 2 applied the findings of two independent adversarial reviews of revision 1 and of an empirical test run, cited as *S* (security and completeness), *R* (simplification and tier promotion), and *Q* (test run).

**Simplifications**

- Dual signing, the `signatures` list, the `alg` hint, and the downgrade rule were removed (R1, R3, R4, R5, S2, S3, S23). Dual signing needed two signing keys in one key file, which every reader refuses (`pkg/sign/keyfile.go:80-86`). The downgrade rule refused stored rows during re-signing, refused old anchors and offline caches, and could be bypassed under a literal reading. D3 states the security argument for rotation.
- Key algorithm tags, the `key_id` redefinition, and the digest framing in the signed message were removed (R7, R8, R9).
- `PODIUM_SIGNATURE_VERIFY_KEY_FILE` was removed, because consumers read a public-only key file through `PODIUM_SIGN_KEY_PATH` (R6).
- The profile was reduced to two settings, and `PODIUM_TLS_MIN_VERSION`, `PODIUM_DIGEST_ALGORITHM`, and `podium admin crypto check` were removed (R11).
- The SHA-384 migration was narrowed: `content_hash` and object-store keys stay SHA-256 identifiers, object storage is not re-keyed, and the switch is release-bound (R17, R18, S8, S9).

**Promotions**

- Opt-in ML-DSA-87 for the registry and anchor keys, the `cnsa2` profile with the `verify-full` and plaintext refusals, ML-DSA-87 release signing covering container image digests, and ML-DSA-87 key-signed attestations moved to Tier 1 (R12 to R15, R26, S15, Q1).
- The TypeScript SDK needs no Node floor bump, because ML-DSA support is detected when an ML-DSA-87 key is configured (R16, S13, Q2).

**Corrections**

- Rotating the registry key affects every consumer, because the same key signs every delivery envelope (`internal/serverboot/serverboot.go:1651-1655`) (R2, S1).
- TLS checks moved into `VerifyConnection`, `MLKEM1024` joined the groups, and the native TLS listener was removed (R20, S4, S5, S6, Q4).
- The profile refuses an unnamed deviation, forces the verification policy to `always`, and covers peer certificate algorithms (S6, S7).
- T1.1 listed the omitted outbound clients and added a construction test, and SMTP moved to `StartTLS` (R21, S10).
- Context strings apply to Podium envelopes only (S12, Q1, Q9). T1.2 binds ECDSA curves (S21). In-toto subjects require every recognized digest to match (R19, S20). T1.11 labels the FIPS module as in-process (R23, Q6). D2 states the batch cost (R24). Tier 4 and D4 were completed (R25, S14, S15, S16). T1.3 is hardening (R27, S17). The Bitbucket defect was confirmed (S18, Q8).

**Not adopted**

- Splitting the registry key into a stored-row key and a delivery key (S1), a per-entry cap on the removed `signatures` list (S23), and a running-registry check command (S7).
