# Post-quantum cryptography: CNSA 2.0 plan

| Field | Value |
|:--|:--|
| Status | Draft, revision 19 |
| Date | 2026-12-07 |
| Branch | `design/pqc-cnsa2-plan` |
| Base | `origin/main` after the `v0.8.0` tag, Go 1.27.4 |
| Depends on | 0.8.0 (released), which shipped option B, delivery record version 3 with SHA-384 digests, record version negotiation, the digest tag rule, and the §13.4 rollback floors. Issue #345, planned for 0.9.0, removes record version 2. Release N is 0.9.0. |
| Scope | Every signature, key exchange, digest, MAC, and TLS connection that Podium creates, verifies, or depends on, in the Go module, the Python and TypeScript SDKs, the release pipeline, and the Helm chart |
| Review | Revisions 1 to 17 received independent adversarial reviews (see [Review history](#review-history)). Revision 18 applied three reviews made after the 0.8.0 release and after the December 2026 reports about 256-bit elliptic curves: a threat-model review, a security and simplification review, and a backward-compatibility review. Revision 19 makes every value that Podium controls CNSA 2.0 by default in 0.9.0. The upgrade path and the configuration space are described in `designs/pqc-cnsa2-upgrade-and-config.md`. |

## Summary

Podium uses classical public-key cryptography on most surfaces. The registry-managed key, the delivery signature, and the audit anchor use Ed25519. Sigstore keyless signing and key-based author attestation use ECDSA P-256. Identity tokens are verified under RSA, ECDSA, or Ed25519. Outbound TLS uses the Go defaults, which negotiate `X25519MLKEM768` where the peer supports it. Delivery record version 3, released in 0.8.0, carries SHA-384 digests; stored values and the other integrity digests use SHA-256. Only the record 3 digests meet CNSA 2.0.

Release N (0.9.0) makes ML-DSA-87 the algorithm of newly generated registry and anchor keys and lets operators rotate existing keys to it. A registry whose signing key is ML-DSA-87 serves delivery record version 4, which carries an ML-DSA-87 signature, so a consumer that cannot verify it receives the upgrade notice that 0.8.0 consumers already implement. Stored-row signatures follow the key: an ML-DSA-87 key signs the SHA-384 content digest and an Ed25519 key keeps signing the SHA-256 content hash. The audit chain, the lock `package_digest`, the erasure tombstone, and the `sign-stored-rows` plan digest move to SHA-384 for every deployment, so every value that Podium generates and controls uses a CNSA 2.0 algorithm by default, except an existing Ed25519 key that its operator has not rotated and the SHA-256 webhook header kept for external receivers. Podium's own TLS clients offer the CNSA hybrid group `SecP384r1MLKEM1024` under every profile. Author attestations accept ECDSA P-384 and ML-DSA-87 keys. The posture table, logged under every profile, names each use of a 256-bit elliptic curve. An opt-in `cnsa2` profile refuses non-CNSA cryptography on every surface that the operator has not named as an exception, and reports the hashes that a peer's protocol fixes. The profile constrains algorithms only. Whether a connection uses TLS, whether a consumer verifies signatures, and which addresses Podium binds stay with the existing settings.

External parties that cannot produce or verify CNSA 2.0 algorithms today become documented exceptions. They include SaaS identity providers, GitHub, AWS, the Sigstore public-good instance, and every public TLS endpoint tested. Changes are ranked on two axes: backward compatibility and ecosystem compatibility. The plan also records which changes the December 2026 curve reports move earlier.

## Requirement

The NSA Commercial National Security Algorithm Suite 2.0 sets these algorithms:

| Function | CNSA 2.0 | CNSA 1.0, accepted during the transition |
|:--|:--|:--|
| Key establishment | ML-KEM-1024 (FIPS 203) | ECDH P-384, or RSA or DH of at least 3072 bits |
| Signatures | ML-DSA-87 (FIPS 204) | ECDSA P-384, or RSA of at least 3072 bits |
| Software and firmware signing | LMS or XMSS (SP 800-208) preferred, ML-DSA-87 allowed | as above |
| Hashing | SHA-384 or SHA-512 | SHA-384 |
| Symmetric encryption | AES-256 | AES-256 |

ECDSA P-384 is a CNSA 1.0 algorithm. CNSA 2.0 accepts it during the transition and excludes it once CNSA 2.0 is in exclusive use. Ed25519, X25519, ECDSA P-256, ML-KEM-768, ML-DSA-44, ML-DSA-65, SHA-256, and AES-128 meet neither suite. For hybrid TLS key exchange, only `SecP384r1MLKEM1024` combines components that both meet CNSA strength. The NSA does not require hybrid constructions, permits them during the transition, and expects products to accept only CNSA 2.0 algorithms as they mature.

The NSA advisory "Immediate Actions to Push Toward Post-Quantum" (PP-26-4956, 2026-12-02) asks owners, operators, and vendors of National Security Systems to inventory their cryptography, move TLS to version 1.3 with post-quantum settings, stand up post-quantum certificate authorities, re-sign software with approved algorithms, update products, and triage systems that cannot be upgraded. Its inventory step flags elliptic curves other than P-384 and P-521. It names ML-DSA-87 for signatures, LMS and XMSS for firmware and software signing, and RSA-3072 or P-384 as the classical baseline for roots. It keeps the existing dates: new acquisitions support CNSA 2.0 from 2027-01-01, equipment that cannot is phased out by the end of 2030, and CNSA 2.0 is in exclusive use by the end of 2031.

CNSA 2.0 binds National Security Systems and the vendors that supply them. Federal systems outside that scope follow NIST IR 8547, which deprecates quantum-vulnerable algorithms in 2030 and disallows them in 2035. The advisory details in this section come from secondary coverage, because the primary documents refused automated retrieval.

The plan targets this reading of "supports CNSA 2.0": an operator can configure Podium to use only the approved algorithms, and Podium reports every surface where a dependency prevents that.

### Threat information from December 2026

On 2026-12-02 the NSA, CISA, and the Office of the National Cyber Director stated that US frontier AI companies had privately disclosed discoveries that affect some cryptography in use, and assessed them as no immediate and widespread threat. No algorithm has been named. The most cited informed reading is a classical attack that weakens 256-bit elliptic curves (P-256 and Curve25519, and so Ed25519 and X25519), possibly to about 2^85 operations per key. Chrome and Edge stop trusting certificate chains that contain an ECDSA P-256 certificate-authority key on 2027-03-15. RSA-2048, P-384, P-521, SHA-256, AES, ML-KEM, and ML-DSA are reported as unaffected. A separate paper on structured lattices affects only parameters far larger than the standardized ones and needs large-scale quantum computation, and NIST, NCSC, ANSSI, and CSA assess it as no threat to ML-KEM or ML-DSA. Nothing about the curves is published.

The plan treats the curve report as plausible and unconfirmed. A per-key cost near 2^85 makes long-lived, public, widely trusted keys the targets, so the plan ranks Podium's exposures by key lifetime and reach. The changes that the report moves into release N are marked *(curve report)*. The rest of the plan holds on the quantum timeline alone, because Ed25519, X25519, and P-256 meet neither CNSA suite.

## Classification

Each change carries two ratings.

**Backward compatibility** describes what an existing deployment experiences when the change ships with its proposed default.

| Rating | Meaning |
|:--|:--|
| none | Additive. No configuration, data, or peer changes. A change that refuses only a misconfiguration or a key that is already unsafe is also rated `none`. |
| config | An operator regenerates a key or changes a setting. No stored data is rewritten. |
| migration | A Podium tool rewrites or re-signs stored data. |
| wire | A consumer or peer older than the change refuses the new format. The rating notes whether old and new coexist, whether the peer is Podium or an external party, and whether the refusal names its cause. |

**Ecosystem compatibility** describes whether the external parties that the surface depends on can produce or verify the algorithm today: `available`, `partial` (experimental, version-gated, or available for self-hosted peers only), or `blocked`.

| Tier | Backward compatibility | Ecosystem |
|:--|:--|:--|
| 1 | none | available |
| 2 | config, migration, or wire with an ordered rollout that Podium documents | available |
| 3 | any | partial |
| 4 | any | blocked; documented as an exception |

A tier classifies a change; the release that ships it is in [Release sequencing](#release-sequencing). T2.1 is the one change placed in a release before its tier would allow: its ecosystem rating is `partial` until Node 22 reaches its end of life in April 2027, and the curve report moves it into release N with a dated note.

## Shipped in 0.8.0

These items of earlier revisions shipped in 0.8.0 and are part of the base:

- **Delivery record version 3 with SHA-384 (former T1.13).** Version 3 frames `content_digest`, the SHA-384 digest of the §4.7.6 serialization, and a SHA-384 digest of each resource beside its SHA-256 content hash. Its `delivery_hash` is `sha384:` with 96 lower-case hexadecimal digits. The registry computes the values from the bytes admission read and serves them on version 3 responses.
- **Record version negotiation.** A request names the highest record version its client implements. A value from 3 to 2147483647 selects version 3 on 0.8.0. A consumer that receives a version above the one it implements refuses it with `materialize.record_version_unsupported` before it reads any other member. A record version fixes its serialization, its digests, its members, and the envelope of its delivery signature, so a change to any of them is a new record version (§4.7.10).
- **The digest tag rule (former T1.3).** The registry-managed signer and verifier accept exactly `sha256:` with 64 and `sha384:` with 96 lower-case hexadecimal digits.
- **The lock record floor.** A lock floor above the client's implemented version refuses the sync or render before any write, and a lock write drops a `delivery_record` value below 3.
- **Rollback floors (§13.4).** A release that rewrites stored values records its floor, and an older build refuses the store with `config.store_from_newer_release`.
- **The client version floor.** The built-in minimum for `mcp` is 0.8.0, and `PODIUM_CLIENT_MIN_VERSIONS` raises the minimum per client name.

The two defects found during the assessment are fixed on `main`: Bitbucket webhook verification splits the `sha256=` prefix, and the hidden-version filter ignores subjects without a well-formed `sha256` digest.

## Cross-cutting decisions

### D1. The algorithm comes from the key

- Key carriers keep their current form: the key file lines, `PODIUM_SIGNATURE_VERIFY_KEY`, the SDK key lists, and the anchor key file. A reader identifies the algorithm from the line type and the decoded length. An Ed25519 public key is 32 bytes and its private value is 64 bytes. An ML-DSA-87 public key is 2592 bytes and its private value is the 32-byte seed. Every reader accepts only a 64-byte value as an Ed25519 private value, so a 32-byte `private:` value is an ML-DSA-87 seed. An algorithm tag becomes necessary only when Podium accepts an algorithm whose lengths collide with an accepted one. A P-256 private scalar is 32 bytes and would collide with the seed, so P-256 never enters these carriers.
- A seed has the length of an Ed25519 public key. A seed pasted into `PODIUM_SIGNATURE_VERIFY_KEY` or onto a `verify:` line is accepted as an Ed25519 key and fails closed at the first verification with `materialize.signature_invalid`. The documentation names this mistake, and `cnsa2` refuses the key at startup as an Ed25519 key.
- The stored-row and anchor envelopes keep their form, `{"key_id","signature"}`, and carry a signature of the key's algorithm. They are not negotiated, so the key determines their algorithm. The delivery envelope belongs to a record version and follows D3.
- A verifier tries each key of its set under that key's own algorithm. `key_id` stays an unauthenticated ordering hint and keeps its definition (the first 8 bytes of SHA-256 of the raw public key). A colliding `key_id` changes only the order in which keys are tried.
- A key file reader checks that an ML-DSA-87 seed derives the public key on the `public:` line, as it checks an Ed25519 private key today. Go, pyca/cryptography 48, and Node 24.7.0 and later derive the public key from a seed.
- Podium-defined ML-DSA signatures carry a per-purpose context string: `podium/artifact/v1`, `podium/delivery/v1`, and `podium/audit-anchor/v1`. The context strings remove the residual risk that §8.6 accepts today, where a verifier outside the registry that trusts one key for both purposes accepts an anchor signature as an artifact signature. Formats defined elsewhere use the empty context: JWS (RFC 9964 requires it), DSSE in Sigstore bundles (the Sigstore libraries refuse a non-empty context), and release signatures that users check with stock tools.
- The `SignatureProvider` interface of §9.1 is unchanged. The registry builds one provider per purpose from its key, and the provider applies its purpose's context. `podium sign --content-hash` and `podium verify --content-hash` use the artifact context. Auditors verify anchors and delivery signatures with OpenSSL 3.5 or later, and the documentation gives the commands.
- The signed message stays the raw digest. The digest tag rule and the different digest lengths keep a SHA-256 signature and a SHA-384 signature distinct. An Ed25519 key never signs a 48-byte content digest (D4), so the separation between a content digest and a 48-byte delivery hash rests on the ML-DSA context strings.

### D2. ML-DSA-87 for every online signer

The registry signs at ingest, at the §13.4 rewrite, and on every response, and every replica that serves one store holds the same key file. LMS and XMSS keep per-signature state that must never repeat. A shared key file and the documented repair path of restoring the key file from backup both reuse one-time keys. ML-DSA-87 is stateless, and Go 1.27 provides it in `crypto/mldsa` with no new dependency. LMS or XMSS is considered only for Podium's own release signing with an HSM that tracks state (T3.6).

ECDSA P-384 is not added to the registry-managed carriers as an interim algorithm. It would add a third algorithm to five verifiers, carry no context string, need one fixed signature encoding across Go, pyca, and WebCrypto, and make operators rotate twice. The only consumers that cannot verify ML-DSA-87 are the TypeScript SDK on Node 22 and the Python SDK on cryptography earlier than 48, and both can upgrade. P-384 is used where stock tooling signs it: author attestation keys (T1.6) and a second signature on the release checksums (T1.10). The condition under which P-384 would be reconsidered for registry keys is a confirmed, cheap attack on Ed25519 before April 2027 that operators must answer before their SDK consumers can leave Node 22.

Measured on an Apple M3 Pro with Go 1.27.4, ML-DSA-87 signs in about 0.41 ms and verifies in about 0.15 ms. A base64 envelope grows from about 120 bytes to about 6.2 KB. A §7.6.2 batch of 100 entries grows by about 617 KB and costs about 47 ms of signing. The §6.5 cache grows by the same amount per record.

### D3. Delivery record version 4 and the key rotation

**Record version 4.** Version 4 uses the serialization and framing of version 3 under the tag `podium/delivery-record/4`, and its delivery envelope carries an ML-DSA-87 signature, with the context `podium/delivery/v1`, over the 48-byte `delivery_hash`. Version 3 keeps its 64-byte Ed25519 envelope, as 0.8.0 fixed it.

- **Serving rule.** A registry whose signing key is Ed25519 serves version 3 to every request that names 3 or higher, as 0.8.0 does. A registry whose signing key is ML-DSA-87 serves version 4 to every request. A request that names 3 receives version 4, and its 0.8.0 client refuses the response with `materialize.record_version_unsupported` and the message that tells the user to update the client. Release-N consumers implement versions 3 and 4 and name 4.
- **Verification.** A consumer verifies a version 4 envelope only with the ML-DSA-87 keys of its set and a version 3 envelope only with the Ed25519 keys.
- **Lock floor.** The lock floor stays 3. A run that writes an artifact from a version 4 record records `delivery_record: 3`, so a committed lock stays usable by teammates on 0.8.0. A floor of 4 would refuse every 0.8.0 `podium sync` that reads the lock.
- **Downgrade.** After the rotation the registry holds no Ed25519 signing key, so a party that rewrites the request to name 3 still receives version 4. A consumer that still trusts the Ed25519 key accepts a version 3 record that an attacker who can forge Ed25519 produced. Each consumer therefore removes the Ed25519 key as soon as every replica signs under the new key (step 6 below). Under `default` a consumer logs a warning while its key set holds both an Ed25519 and an ML-DSA-87 key, and `cnsa2` refuses the Ed25519 key unless `signing` is excepted.
- **Entity tag.** The entity tag covers `delivery_record`, so a cached version 3 record does not revalidate with `304` against a registry that serves version 4.

**Rotation.** The switch from Ed25519 to ML-DSA-87 uses the rotation of §4.7.9 and the procedure in `docs/signing-and-attestation/registry/delivery-keys.md`, including its two rollouts across replicas.

1. Every registry replica upgrades to release N. Every consumer that verifies deliveries upgrades to release N, on a runtime that passes the ML-DSA known-answer test: Node 24.8.0 or later for the TypeScript SDK, and cryptography 48 or later with OpenSSL 3.5 or later for the Python SDK. The SDKs' `selfTest()` runs the test without changing configuration. A consumer older than release N receives the upgrade notice at step 4. An operator who wants older Podium clients refused on every request, before step 4, sets `PODIUM_CLIENT_MIN_VERSIONS` to release N for `cli`, `mcp`, and `sdk`.
2. The operator backs up the key file and the store.
3. The operator runs `podium admin signing-key rotate --algorithm ml-dsa-87`, with `--staged-out` across replicas. The Ed25519 key moves to a `verify:` line, so stored-row admission keeps admitting rows it signed. Every consumer that already runs release N adds the printed key set. A consumer older than release N does not receive it, because a 0.8.0 consumer refuses to start on a 2592-byte key with a message that suggests turning verification off.
4. Every replica restarts with the rotated file and signs under the ML-DSA-87 key, and serves version 4.
5. `sign-stored-rows` re-signs every stored row under the ML-DSA-87 key, over the row's `content_digest` (D4).
6. Each consumer removes the Ed25519 key once step 4 has completed on every replica. This does not wait for step 5, because consumers verify only delivery signatures. A cached version 3 record that no longer verifies is a cache miss and is refetched. A consumer in `offline-only` mode first empties its content cache or loads every cached artifact once.
7. Once `sign-stored-rows` reports no row signed under the Ed25519 `key_id`, the operator deletes the Ed25519 `verify:` line from the registry key file and restarts the registry.

An attacker who can forge signatures under the retired Ed25519 key can present them to any consumer that still trusts it, and to stored-row admission while the `verify:` line remains. That holds whether the forgery comes from a quantum computer or from a classical key recovery, and a recovered key forges records for any time. The steps between 3 and 7 are kept short. Rotation is offered and never forced at a `default` start: a release cannot both load the staged key file of a multi-replica rotation and refuse Ed25519 signing, and a Helm install holds its key file in a read-only Secret. Under `default` the registry logs a startup warning that names an Ed25519 signing key and links the procedure *(curve report)*.

From step 3, which rewrites the registry key file and gives consumers the new key, a rollback below release N needs the reverse rotation or the backup of step 2 (see [Rolling back](#rolling-back)).

### D4. Digests

- **Integrity digests move to SHA-384.** An integrity digest is one that a verifier compares against bytes it received, or that a signature or pin covers. These are the delivery hash and the resource digests of the delivery record (shipped in 0.8.0), the content digest, the package and layer digests that attestation subjects name, the lock `package_digest`, the audit chain, and the `sign-stored-rows` plan digest. From release N every one of them uses SHA-384 by default. The erasure tombstone, a one-way pseudonym, also moves to SHA-384.
- **Stored-row signatures follow the key.** The message of a stored-row signature, and of a registry-managed `podium sign` signature, is `content_digest` when the key is ML-DSA-87 and `content_hash` when the key is Ed25519. Admission recomputes `content_hash` and `content_digest` from one serialization pass, as 0.8.0 does, and verifies each trusted key over the digest its algorithm names. No signature is accepted over a weaker digest than its key implies. `podium verify <artifact> --signature` applies the same rule. ML-DSA-87 stored rows therefore arrive at rotation step 5 in release N, and no release rewrites stored values for SHA-384. The keyless mode of `podium sign` keeps `content_hash`, because a Sigstore keyless bundle signs with SHA-256.
- **The content digest index.** A `sha384:` content pin selects a version by `content_digest`. Content pins always name an artifact ID, so resolution searches one ID's versions. The registry keeps `content_digest` in a column that it fills when it admits a row and, for rows written before release N, when a `sha384:` pin for that ID first arrives. The column is an index and never a trust input: admission recomputes the digest from the bytes and refuses a stored value that differs. An older release ignores the column, so it raises no rollback floor. The first `sha384:` lookup of an ID whose rows predate release N reads those rows' bodies once. A `sha256:` content pin keeps selecting by `content_hash`, and `cnsa2` refuses it unless `content-pin` is excepted.
- **The plan digest.** The `--plan-digest` of `sign-stored-rows` pins the reviewed plan that decides which rows the registry key signs. From release N the dry run prints `sha384:` under the tag `podium/sign-stored-rows-plan/2`, and the run accepts only that form. A plan digest is produced and consumed by the same binary, so no older value needs to remain valid.
- **Identifiers stay SHA-256.** `content_hash` outside its pin role, object-store keys, `key_id`, the key-based signer identifier, attestation bundle file names, cache and revision-mark scopes, ETags and attestation fingerprints, the lock `file_hash`, the `known_hosts` hash that go-git's host-key check computes, option B's SHA-256-derived vector IDs, and option B's truncated entity-tag fingerprint serve to name, deduplicate, or detect local edits. The lock is writable by the party it protects against, and its `file_hash` only guards stale-file cleanup. Keeping `content_hash` at SHA-256 keeps `@sha256:` pins resolving and leaves object storage untouched.
- **The lock `package_digest`.** Sync records the package digest that an accepted subject lists. From release N it records the `/2` digest, computed from the SHA-384 resource digests, with no setting, so a filesystem-source sync and a server-source sync of the same release write the same lock and the §11 equivalence holds (T2.3). `LockVersion` stays 2, because the tag distinguishes `/1` from `/2`. A committed lock changes digests when team members on 0.8.0 and release N sync it, so a team upgrades its CLI together. The value is recorded and not compared on read; the T2.3 pull request confirms that a 0.8.0 sync keeps and rewrites a `/2` value rather than refusing it.
- **The erasure tombstone** follows the schema version of the record it is written into: `redacted-<sha256(user_id + salt)>` in an `audit-event.v1` record and `redacted-<sha384(user_id + salt)>` in an `audit-event.v2` record. A tombstone is written and never looked up, so the change needs no migration.
- **Verification rule.** A verifier accepts `sha256:` and `sha384:` on read for values the registry cannot rewrite: committed attestation bundles, committed lock files, audit history, and anchors. When a value lists several digests, as an in-toto subject does, every digest the verifier recognizes must match. A subject without a well-formed `sha256` member matches no artifact, as on `main`, which keeps the §7.3.5 hidden-version filter exact. Under `cnsa2`, every subject of a bundle accepted under an ML-DSA-87 signer, or a P-384 signer at `attestation:cnsa1`, must also carry `sha384`. A bundle accepted under a keyless, certificate, or P-256 key-based signer is admitted only when `attestation` is excepted, and may carry `sha256` alone, because its ECDSA P-256 signature over SHA-256 adds nothing that a `sha384` subject would strengthen. `podium attest --format checksums` stays SHA-256 for that reason. Checking an extra digest never admits more.
- **Audit links** follow the schema version of their record (T2.4): `audit-event.v1` records carry 64-digit SHA-256 links and `audit-event.v2` records carry 96-digit SHA-384 links. From release N every writer appends v2 records. A verifier checks each link under its record's version.
- SHA-256 is not practically broken by quantum computers or by any reported classical attack. Grover's algorithm reduces preimage resistance to about 2^128, and the theoretical quantum collision bound of about 2^85 is impractical. The digest changes are a compliance and margin requirement, and they rank below the signature changes.

### D5. One outbound policy package, enforced at the connection under `cnsa2`

A single policy package builds Podium's own outbound HTTP clients, `tls.Config` values, dialers, SMTP clients, and SSH client configurations. Under `cnsa2` it also supplies the transports of third-party libraries.

- **Under `default`.** The package returns the client each surface uses today, and third-party libraries keep their own clients: minio-go, the AWS IAM credentials client, `otlptracehttp`, go-git, lib/pq, and the Sigstore and TUF fetchers are constructed as they are today. No `default` behavior changes, so no reproduction of library settings is needed.
- **Under `cnsa2`.** The package starts from each library's own transport where the library exports one (`minio.DefaultTransport`) and sets its TLS configuration. It passes the client to minio-go through `Options.Transport`, to the IAM credentials client, to `otlptracehttp` through `WithHTTPClient`, reading `OTEL_EXPORTER_OTLP[_TRACES]_CERTIFICATE`, `_CLIENT_CERTIFICATE`, `_CLIENT_KEY`, and `_TIMEOUT` into that client because a passed client makes the exporter ignore them, to the `otelhttp` wrapper, to go-git through `client.InstallProtocol` for `http` and `https` in every binary that links `pkg/layer/source`, to lib/pq through a registered configuration for the metadata store and pgvector, and to the Sigstore and TUF fetchers.
- **One transport per surface.** The package returns one transport, with its own idle pool and TLS session cache, per surface and exception level, fixed at construction. No transport serves two surfaces, because `VerifyConnection` runs once per handshake and a reused connection carries the decision of the surface that opened it. A link whose origin equals the configured registry origin belongs to `registry-client`. A runtime test excepts one surface, leaves a second surface on the same host unexcepted, and asserts the refusal after the first has connected.
- **Static check.** A test fails when a non-test file outside the policy package constructs an `http.Client`, an `http.Transport`, a `tls.Config`, an `ssh.ClientConfig`, or a `net.Dialer`; uses `http.DefaultClient`, `http.DefaultTransport`, or the package-level `http.Get`, `http.Post`, `http.Head`, and `http.PostForm`; or calls `tls.Dial`, `tls.DialWithDialer`, `tls.Client`, `net.Dial`, `net.DialTimeout`, `ssh.Dial`, `ssh.NewClientConn`, `smtp.SendMail`, `smtp.Dial`, `smtp.NewClient`, `sql.Open` with the `postgres` driver, or `pq.NewConnector`.
- **Runtime check.** A `cnsa2` integration test drives each outbound surface against a TLS 1.2-only server and an X25519-only server, and asserts each refusal. A static test cannot see inside libraries, so this test is what shows the policy holds.
- **TLS under `cnsa2`.** The policy offers TLS 1.3 with `SecP384r1MLKEM1024` and `MLKEM1024`. Its `VerifyConnection` callback checks the negotiated version, group, and cipher suite, the leaf key algorithm whenever the peer presents a certificate, and the chain signature algorithms when the connection verifies the chain. The checks run in `VerifyConnection` because a library that clones the configuration can overwrite `MinVersion` and `MaxVersion`, as lib/pq does.
- **Postgres under `cnsa2`.** The policy resolves the connection with `pq.NewConfig`, which applies the DSN, the environment, and the service file (`service=`, `PGSERVICE`, and `PGSERVICEFILE`), sets the resolved configuration's `SSLMode` to the registered name, and opens with `pq.NewConnectorConfig`. It reproduces `require`, `verify-ca`, or `verify-full`, because lib/pq performs no verification of its own for a registered configuration. A verifying mode with `sslsni=0` is refused, because the clone then carries no host name to check. lib/pq's fallback modes (`prefer` and `allow`) cannot carry the CNSA configuration, so they need bare `postgres`. `sslmode=disable` uses no TLS. A regression test supplies the password through `PGSERVICEFILE`.
- **Leaf keys.** `VerifyConnection` cannot see the TLS 1.3 handshake signature scheme. TLS 1.3 binds the scheme to an ML-DSA-87 or ECDSA P-384 key, but an RSA key may sign the handshake with SHA-256. Under `cnsa2` the policy accepts ML-DSA-87 leaf keys, accepts P-384 leaf keys at the `:cnsa1` level, and accepts RSA leaf keys only when the surface is fully excepted.
- **SSH.** No library or forge offers an ML-KEM-1024 key exchange, so Git over SSH needs bare `git-transport` under `cnsa2`. The policy keeps the `golang.org/x/crypto/ssh` defaults under both profiles. Key exchange with the public forges is the hybrid `mlkem768x25519-sha256`, so the exposed part under the curve report is host-key authentication: x/crypto prefers an `ecdsa-sha2-nistp256` host key when `known_hosts` lists several. The documentation recommends pinning `known_hosts` to a forge's RSA host key, or a P-384 key on a self-hosted server.
- **Connections without TLS.** The profile constrains the cryptography that a connection uses. It does not require a connection to use TLS: a plain-HTTP URL, a `git://` remote, `sslmode=disable`, and an SMTP server that offers no STARTTLS work as configured under both profiles, and the posture reports them as *no cryptography*. Where a connection uses TLS, the CNSA checks apply.
- **Inbound.** Podium terminates no inbound TLS, so it cannot observe the front end that does. The profile leaves binds, the §13.10 bind guards, and the `/metrics` rules unchanged, and the posture reports the inbound path as outside Podium, with T1.11 as the reference front-end configuration. The commands that the §7.8 workflow runner executes through `sh -c` are reported outside Podium in the same way.
- **Client certificates.** Under `cnsa2` startup refuses a TLS client certificate whose key is not ML-DSA-87, or P-384 at the `:cnsa1` level, unless its surface is excepted. This covers `PODIUM_AUDIT_TLS_CERT_FILE`, the effective Postgres client certificate from `pq.NewConfig`, and the OTLP client certificate.
- **Transport construction.** The policy's `TLSClientConfig` carries the same `VerifyConnection` for direct TLS and for TLS tunnelled through a proxy, and the transport keeps its handshake timeout and HTTP/2 negotiation.
- **Groups under `default`.** Podium's own Go clients keep Go's default group list, which offers `X25519MLKEM768`, `SecP256r1MLKEM768`, `SecP384r1MLKEM1024`, `X25519`, P-256, P-384, and P-521 in that order and sends a key share for the first. A server that prefers `SecP384r1MLKEM1024` selects it with one HelloRetryRequest, so Podium supports the CNSA hybrid group against every peer that offers it, without enlarging the handshake for peers that do not. The policy package never removes `SecP384r1MLKEM1024` from the list, and a test asserts that a `default` client negotiates it against a server that accepts only that group. Under `cnsa2` the policy offers only `SecP384r1MLKEM1024` and `MLKEM1024`. The SDKs use their runtime's group list (T3.4).
- **Cipher suites.** Go cannot restrict TLS 1.3 cipher suites, and a Go client always offers AES-128-GCM first. A peer configured to select only AES-256-GCM (for example OpenSSL 3.5 or later with `-ciphersuites TLS_AES_256_GCM_SHA384`) negotiates AES-256-GCM with a Go client. A Go-based TLS 1.3 server selects AES-128-GCM whenever it is offered, so MinIO, the OpenTelemetry Collector, Caddy, Traefik, and a native Podium listener cannot serve a CNSA session. These peers need an OpenSSL front end or a named exception.
- `smtp.SendMail` accepts no `tls.Config`, so notifications move to `smtp.NewClient` with `StartTLS`, which stays opportunistic by default under both profiles and uses the CNSA configuration under `cnsa2` when the server offers STARTTLS. `PODIUM_NOTIFICATION_SMTP_TLS=required` (T1.16) refuses to send when the server does not offer STARTTLS.

### D6. Exception to the pre-1.0 compatibility rule

`.claude/rules/code-best-practices.md` forbids compatibility shims and dual code paths before 1.0. These paths need a written exception, because they cover data or peers that Podium cannot rewrite or upgrade. The proposal records the exception, and the rule file gains a link to it.

| Dual path | Removal condition |
|:--|:--|
| Verifiers accept `sha256:` and `sha384:` integrity digests | Podium drops SHA-256 integrity digests (open question 4), announced in the changelog |
| Delivery record versions 3 and 4, chosen by the registry's signing key | Podium retires Ed25519 delivery keys (open question 4) |
| Delivery records frame both the SHA-256 and the SHA-384 resource digests | The SHA-256 drop |
| `podium attest` writes `/1` and `/2` subject digests, and verifiers compute both | The SHA-256 drop |
| `sha256:` and `sha384:` content pins | The SHA-256 drop |
| Webhook and notification deliveries carry both signature headers | The SHA-256 drop |
| Audit verifiers accept `audit-event.v1` and `audit-event.v2` records | Audit retention has expired every v1 record |

The verification of Ed25519 and ML-DSA-87 keys side by side, the stored-row digest chosen by the key, and `--algorithm ed25519` are permanent agility and need no exception.

### D7. Sigstore formats and time sources

The Sigstore project builds its post-quantum support as a separate stack with Bundle v2, whose paths accept only ML-DSA. Its cosign plan rejects ML-DSA in the current bundle format. Released tools behave differently today: cosign v3.1.6, sigstore-go v1.4.1, and `@sigstore/verify` 4.1.4 verify an ML-DSA-87 signature in a key-signed v0.3 bundle with the empty context. Podium accepts ML-DSA-87 key-signed v0.3 bundles and helps authors assemble them from a signature made outside Podium (T1.6), because Podium's own verifiers carry the trust decision, and adds Bundle v2 when sigstore-go releases its managed-key verifier with ML-DSA-87 (T3.5).

The verified time of a certificate signer's bundle decides whether its short-lived P-256 leaf was valid. On the GitHub instance and in §4.7.9 keyless `podium sign`, the time comes from an RFC 3161 timestamp under a P-384 timestamp authority, so a recovered P-256 leaf key gains an attacker nothing after the leaf expires. On the public-good instance, §4.7.11 also accepts the integrated time of a Rekor v1 signed entry timestamp, which the Rekor v1 P-256 key alone vouches for, with no end to its validity. If that one key were recovered, every past public-good leaf would become reusable. T1.18 adds an instance option that refuses a signed entry timestamp as a verified time.

## Profile model

### Enforced for every deployment

- A verifier selects the signature algorithm from the trusted key (D1), and a delivery record's version selects its envelope (D3).
- Identity-provider and runtime keys meet a minimum: RSA keys of at least 2048 bits, and ECDSA keys whose curve matches the JWS algorithm. golang-jwt checks only the signature length, so an `ES384` token signed with a P-256 key passes without this check. A JWKS key below the minimum is skipped and logged, as unsupported keys are today. An entry below the minimum in the runtime keys file refuses startup with `config.runtime_keys_unavailable` and a message that names the entry and the remedy.
- Podium's own outbound clients are built by the policy package (D5).
- Inbound webhook signatures stay HMAC-SHA256 with no SHA-1 form, as today.
- Every process logs the posture table at startup (T1.17).

### The posture table

The posture table lists each surface with one state and the effective setting as text, for example `postgres: excepted, sslmode=require`. Under `default` every surface that uses cryptography is reported by its algorithms. Under `cnsa2` the states are:

- *cnsa2*: CNSA 2.0 cryptography.
- *excepted:cnsa1*: CNSA 1.0 cryptography under a `:cnsa1` exception.
- *excepted*: other cryptography under a bare exception.
- *by protocol*: a hash that the peer's protocol fixes, from the closed list below.
- *no cryptography*: no TLS by the deployer's configuration, a registry with signing off (`PODIUM_SIGN=none`), an outbound receiver with no secret, an audit file with no anchor signer, or a consumer verification policy of `never`.

Under both profiles, a row names each use of a 256-bit elliptic curve: an Ed25519 registry or anchor key, a consumer key set that still holds an Ed25519 key beside an ML-DSA-87 key, a P-256 key-based signer in a trust policy, an `ES256` or `EdDSA` runtime key or JWKS key, a certificate signer whose bundles relied on a signed entry timestamp, and a P-256 certificate-authority key seen in a verified chain. Under `default` these rows are warnings and refuse nothing. A startup-decided exception that covers no violation is marked in its row. The table reflects configuration at startup and is logged again when configuration changes. Run-time refusals go to the log.

### The `cnsa2` profile

The profile has two settings, each with a §13.12 entry.

- `PODIUM_CRYPTO_PROFILE` takes `default` or `cnsa2`, with `default` as the default. Under `cnsa2` a key that the registry generates on first start is ML-DSA-87, as it is under `default` from release N. The variable joins the §13.12 class of variables that a white-space value would relax. Every process, including the MCP server and both SDKs, refuses to start or construct on an empty or white-space value instead of treating it as unset, which is an explicit exception to the consumer convention of §4.7.9.
- `PODIUM_CRYPTO_EXCEPTIONS` takes a comma-separated list of entries, each a surface name from the posture table, bare or with `:cnsa1` where the surface allows it. An unknown name refuses startup with a message that lists the valid names, and a name that a later release retires produces a warning in the release that retires it.

| Surface | Covers | Decided | Levels |
|:--|:--|:--|:--|
| `signing` | Registry, delivery, and anchor keys that are not ML-DSA-87 | startup | bare |
| `content-pin` | `sha256:` content pins in requests and artifact references | per request | bare |
| `identity` | Token signatures from OIDC providers and runtime issuers, and the TLS of discovery, JWKS, the device flow, and the web UI code exchange | startup (runtime keys file) and per connection | bare or `:cnsa1` |
| `objectstore` | The TLS of the registry's object store, its IAM credentials client, and consumers' presigned fetches | per connection | bare or `:cnsa1` |
| `postgres` | The TLS of the metadata store and pgvector, the client certificate, and the fallback modes `prefer` and `allow` | startup (`sslmode`, client certificate) and per connection (server TLS) | bare or `:cnsa1`; bare only for `prefer` and `allow` |
| `git-transport` | Git over HTTPS and SSH | per connection | bare or `:cnsa1`; bare only for SSH |
| `attestation` | Keyless, certificate, and P-256 key-based attestation signers; `:cnsa1` admits P-384 key-based signers | startup (configured signers) and per bundle | bare or `:cnsa1` |
| `sigstore` | TLS to the Sigstore and TUF endpoints and attestation fetch from GitHub | per connection | bare or `:cnsa1` |
| `webhooks` | Outbound webhook and notification webhook deliveries, including the SHA-256 header | per connection | bare or `:cnsa1` |
| `smtp` | Notification email | per connection | bare or `:cnsa1` |
| `audit-export` | HTTP and OTLP audit destinations | per connection | bare or `:cnsa1` |
| `tracing` | OTLP trace export | per connection | bare or `:cnsa1` |
| `embedding` | The embedding provider | per connection | bare or `:cnsa1` |
| `vector` | The external vector store | per connection | bare or `:cnsa1` |
| `registry-client` | A consumer's connection to the registry | per connection | bare or `:cnsa1` |
| `url-probes` | The §4.4 HEAD probes of link targets at ingest and in `podium lint`, which reach whatever URLs authors write; `PODIUM_INGEST_OFFLINE=true` or `podium lint --offline` turns them off | per connection | bare or `:cnsa1` |

A bare entry admits the `default` policy on that surface. A `:cnsa1` entry admits, on a TLS surface, TLS 1.3 with AES-256-GCM, a P-384-based or ML-KEM-1024-based group, and a P-384 or ML-DSA-87 leaf key, and RSA of at least 3072 bits for JWS and certificate-chain signatures only. On `attestation` it admits P-384 key-based signers. It never admits SHA-256, MD5, HMAC-SHA256, TLS 1.2, or a 256-bit curve. The list has no effect under `default`. The SDKs use the names of their surfaces (`registry-client`, `identity`, `sigstore`, `objectstore`, and `attestation`) and ignore entries for surfaces they do not use.

**Hashes fixed by a protocol.** These primitives have no CNSA form, the peer's protocol fixes them, and the posture reports them as *by protocol* under their surface with no exception entry. The list is closed and fixed in the spec; adding to it is a spec change.

| Primitive | Surface | Why it stays |
|:--|:--|:--|
| SigV4 request signing (HMAC-SHA256) | `objectstore` | Every S3-compatible request and presigned URL is signed with it |
| Postgres password authentication as the server selects it: SCRAM-SHA-256, MD5, or cleartext | `postgres` | lib/pq answers the method the server requests and has no option to refuse one. The documentation tells `cnsa2` operators to set `password_encryption = scram-sha-256` with `scram-sha-256` lines in `pg_hba.conf`, or to authenticate with a client certificate. |
| PKCE `S256` | `identity` | RFC 7636 fixes it |
| Rekor SHA-256 Merkle paths and checkpoints | `attestation` | The Rekor log format fixes them |
| Git SHA-1 object IDs | `git-transport` | Repositories use SHA-1 and go-git v5 reads SHA-1 only. go-git links collision detection (`sha1cd`), and attestation layer and package digests carry content integrity where a policy requires attestation. |
| Inbound forge webhook HMAC-SHA256 | the webhook receiver | GitHub and Bitbucket sign with it. GitLab sends a shared token, which involves no hash. |

**Evaluation.** Under `cnsa2` the profile is evaluated at two points:

- **At startup**, for the process's own configuration: the profile settings, the signing, verification, and anchor key files, the runtime keys file, the configured attestation signers, layers declared in `registry.yaml`, the Postgres `sslmode` and client certificate, and the other client certificates. A violation that is not excepted refuses startup with a new §6.10 code, `config.crypto_profile_violation`, which lists every violation at once. Startup lists stored registrations that will be refused at use, such as a layer whose trust policy names a P-256 key-based signer, and does not refuse on them, as the tenant trust floor reports invalid layers today.
- **At use**, for peer-dependent and request-dependent surfaces: the TLS checks of D5, a consumer's checks of the delivery record and signing key, content pins, and attestation bundles. A per-response refusal uses a new code, `materialize.crypto_profile_violation`, whose `details.surface` names the surface. A bundle refusal under `cnsa2` uses the attestation failure type, so the MCP server treats a cached record it refuses as a cache miss, as it treats signature and attestation failures today.

To enable `cnsa2`, an operator starts with the exceptions that the startup refusal lists plus the per-connection surfaces whose peers lack CNSA support, and then removes the startup-decided exceptions that the posture marks as not needed. A per-connection exception is removed only after the peer is known to support CNSA 2.0, because its run-time refusal is the first signal of a mistake. `podium verify` and `podium attest check` print the algorithm of every key, leaf, and trust root they used.

Under `cnsa2`:

- A consumer's §4.7.9 verification policy is unchanged. When it verifies, it accepts only ML-DSA-87 keys and version 4 records. A policy of `never` is reported as *no cryptography*.
- The profile refuses non-ML-DSA-87 signing, verification, and anchor keys; the outbound TLS checks of D5; Postgres `sslmode=prefer` and `allow`; JWS algorithms other than `ML-DSA-87`, with `ES384`, `RS384`, and `RS512` over RSA of at least 3072 bits admitted at `identity:cnsa1`; `sha256:` content pins; and subjects without `sha384` in bundles accepted under an ML-DSA-87 or P-384 signer.
- Outbound webhooks and notifications send only the SHA-384 signature header (T1.9), unless `webhooks` is excepted, which keeps the SHA-256 header while receivers move. The operator moves every receiver to the SHA-384 header before removing that exception.
- An operator-supplied webhook secret shorter than 32 bytes refuses startup, because the HMAC-SHA-384 header is reported as CNSA. Generated secrets are 32 bytes.
- Each process reads its own profile. The registry never pushes a profile to consumers, because consumer-side verification exists to protect consumers from the registry.
- The SDKs read `PODIUM_CRYPTO_PROFILE` for signature and digest checks. In release N both SDKs refuse construction, and the per-call fetch, for any TLS surface that is not excepted, and report an excepted surface as *excepted*. A plain-HTTP URL needs no exception. A CNSA TLS path per surface in the SDKs is T3.4. The SDKs change no process-wide TLS default.
- The Helm chart exposes the profile and omits the variable rather than rendering it empty. It refuses nothing on behalf of the profile. The bundled Postgres connects with a password over `sslmode=disable`, so it is reported as *no cryptography* with password authentication *by protocol*; the chart's plaintext service port is outside the profile.

## Ecosystem status on 2026-12-07

Rows marked *tested* come from experiments run for this plan.

| Party | Status |
|:--|:--|
| Go 1.27.4 | `crypto/mldsa` (32-byte seeds, context strings), ML-DSA in `crypto/x509` and `crypto/tls`, and the `SecP384r1MLKEM1024` and `MLKEM1024` groups. The default curve list is `X25519MLKEM768`, `SecP256r1MLKEM768`, `SecP384r1MLKEM1024`, `X25519`, P-256, P-384, and P-521, with a key share for the first; it omits `MLKEM1024`. TLS 1.3 cipher suites are not configurable, and `ConnectionState` does not expose the handshake signature scheme. *Tested:* `crypto/mldsa` fails under FIPS module v1.0.0 and works under v1.26.0. The CMVP-certified iteration of v1.26.0 ships from Go 1.27.5, which is unreleased. |
| Python | *Tested:* pyca/cryptography 48.0.0 and later provide ML-DSA-87 with context strings; earlier releases do not. Every supported release verifies ECDSA P-384. Python 3.14.5 cannot restrict TLS 1.3 groups or cipher suites per context; an `OPENSSL_CONF` `system_default` section restricts them for the whole process. Per-context controls in Python 3.15 are unverified. |
| Node.js | The TypeScript SDK declares `^22.22.2 || ^24.15.0 || >=26.0.0`. *Tested:* WebCrypto ML-DSA-87 from 24.7.0, with the `context` parameter from 24.8.0. Node 22.22.0 has no WebCrypto ML-DSA and cannot generate ML-DSA keys; its `node:crypto` verifies an empty-context ML-DSA-87 signature through an imported SPKI key and ignores the context parameter, an undocumented path. Every supported release verifies ECDSA P-384 through WebCrypto. On Node 24.8.0, an `https.Agent` restricted to TLS 1.3, the CNSA groups, and AES-256-GCM reaches `SecP384r1MLKEM1024` and `MLKEM1024` servers and refuses others. |
| Signing services | AWS KMS offers `ML_DSA_87` and `ECC_NIST_P384` keys in FIPS 140-3 Level 3 HSMs, signing ML-DSA messages up to 4 KB in `RAW` mode and larger messages through an external μ value. Google Cloud KMS offers ML-DSA signatures. *Tested:* OpenSSL 3.6 signs ML-DSA-87 raw messages and RFC 9882 CMS signatures. |
| Interop | *Tested:* Go, cryptography 48 and later, Node 24.8.0 and later, and OpenSSL 3.6 sign and verify each other's ML-DSA-87 signatures with context strings, using a 32-byte seed or seed-only PKCS#8 and a raw or SPKI public key. OpenSSL's default private-key file holds the seed and the expanded key; `-provparam ml-dsa.output_formats=seed-only` produces the form Go and cryptography accept. |
| Sigstore tools | *Tested:* cosign v3.1.6 verifies ML-DSA-44, 65, and 87 blob signatures and key-signed v0.3 bundles. No cosign version generates, imports, or signs with ML-DSA. cosign imports and signs with a P-384 key. sigstore-go v1.4.1 verifies ML-DSA-87 and P-384 key-signed bundles with the empty context. `@sigstore/verify` 4.1.4 verifies ML-DSA-87 and refuses P-384 with SHA-384. sigstore-python 4.6.0 has no key-signed verification. |
| Sigstore services | The Sigstore post of 2026-10-02 announces a separate post-quantum stack with a new bundle format, a keyless mode in which the transparency log's proof replaces the Fulcio certificate and timestamp, a new ML-DSA-signed TUF repository, and a production public instance targeted for mid-2027; the classical instance is planned to turn down in 2029 or 2030, and Rekor v2's rollout is paused, so Rekor v1 stays the default. cosign issue #5269 (opened 2026-11-30, cosign v4.0.0) adds experimental `--experimental-pqc` signing with ML-DSA-44 first; ML-DSA-65 and ML-DSA-87 are future work. The Sigstore algorithm registry marks ML-DSA as experimental and deprecates neither P-256 nor Ed25519. No Sigstore statement after 2026-12-02 changes the timeline. *Tested:* the public-good trusted root holds P-384 Fulcio and timestamp-authority certificates, a P-256 Rekor v1 key valid from 2021 with no end, an Ed25519 Rekor v2 key, and P-256 CT log keys. The public-good TUF root (version 16, expiring 2027-04-22) signs its root and targets roles with 3 of 5 P-256 keys. GitHub's instance holds P-384 CA and timestamp-authority certificates and no log. A GitHub Actions build-provenance bundle for a public repository, sampled on 2026-11-25, carries a Rekor v1 signed entry timestamp and no RFC 3161 timestamp. |
| TLS peers | *Tested:* no public endpoint accepts `SecP384r1MLKEM1024`, including GitHub, GitLab, Bitbucket, S3, Google, Entra, Okta, Auth0, the Sigstore services, OpenAI, PyPI, npm, and Cloudflare. Google endpoints accept `MLKEM1024`. GitHub and Bitbucket refuse P-384 and every post-quantum group. Entra negotiates P-384 with AES-256-GCM. Every peer tested accepts AES-256-GCM when it is the only suite offered. npm and Okta tenant domains serve TLS 1.2 only. Chrome and Edge distrust chains with a P-256 CA key from 2027-03-15. |
| Identity providers | *Tested:* Google, Entra, Okta, Auth0, GitHub Actions, and Sigstore publish only RSA-2048 keys, and GitLab adds one RSA-4096 key. RFC 9964 registers ML-DSA-87 for JWS with the empty context and the `AKP` key type. A custom golang-jwt method needs about 40 lines, and an ML-DSA-87 token is about 6.4 KB. |
| SSH | `golang.org/x/crypto` v0.59.0 implements `ssh-mldsa-44`, `ssh-mldsa-65`, and `ssh-mldsa-87` host and user keys under Go 1.27 and offers ML-KEM-768 as its strongest key exchange. *Tested:* GitHub, GitLab, and Bitbucket negotiate `mlkem768x25519-sha256` and offer no P-384 or ML-DSA host key. No library or forge offers ML-KEM-1024. |

## Tier 1

Every change in this tier is additive or refuses only an unsafe input, and every party it depends on can do it today.

| ID | Change | Spec |
|:--|:--|:--|
| T1.1 | **Outbound policy package** (D5), with one transport per surface, the static check, the third-party constructor list under `cnsa2`, `pq.NewConfig` resolution, and the `cnsa2` integration test. Under `default` it returns each surface's current client. Route Podium's own outbound clients through it: the audit destinations, the embedding providers, the vector stores (Pinecone, Qdrant, Weaviate), outbound webhooks, SMTP notifications, OIDC discovery and JWKS, the web UI code exchange, attestation bundle fetch and the GitHub API, URL probes at ingest, server-source sync, and the MCP server's and CLI's registry and presigned-URL clients. | §13.12 |
| T1.2 | **Identity keys.** Enforce the RSA minimum and the curve binding, and accept `ML-DSA-87` JWS for runtime keys and OIDC tokens: an `AKP` JWK with a required `alg`, a key whose parameter set is checked to be ML-DSA-87, and the empty context. The documentation and the help of `podium admin runtime register` recommend `ES384`, `RS256` with RSA of at least 2048 bits, or `ML-DSA-87` for runtime issuer keys *(curve report)*. | §6.3.2, §6.3.3 |
| T1.4 | **ML-DSA-87 verification and record version 4** (D1, D3). Every verifier (registry admission, MCP server, CLI, Python SDK, and TypeScript SDK) accepts ML-DSA-87 keys in the existing carriers, verifies version 4 delivery records, and verifies stored rows and anchors under the key's algorithm. The registry serves version 3 or 4 by its signing key. `podium admin signing-key generate` and `rotate` take `--algorithm`. `rotate` defaults to the algorithm of the key it replaces and warns when it writes an Ed25519 key. Anchors sign the 48 decoded bytes of a 96-digit chain head, or the 32 bytes of a 64-digit head, with the anchor context for an ML-DSA-87 key. The anchor key is replaced with `generate --algorithm ml-dsa-87` at a new path. The anchor shared-key refusal compares keys of any algorithm. When a configured delivery key or an attestation-policy signer is ML-DSA-87, an SDK runs a known-answer test at construction through the API it uses (WebCrypto in TypeScript): a fixed ML-DSA-87 vector signed under a Podium context must verify under that context and fail under the empty context. A runtime that fails the test refuses construction with `config.signature_provider_unavailable` and a message that names the runtime requirement (Node 24.8.0, or cryptography 48 with OpenSSL 3.5) and does not suggest `never`. `selfTest()` runs the test on demand. The documentation maps the 0.8.0 messages "public key is 2592 bytes, want 32" and "private key is 32 bytes, want 64" to "upgrade this process", and states how auditors verify anchors and delivery signatures with OpenSSL 3.5 or later, including the context string and the seed-only key form. Add ML-DSA-87 and version 4 vectors to `test/vectors` and to the test harnesses. | §4.7.9, §4.7.10, §6.2, §6.5, §6.6, §7.2, §7.6.2, §7.6.3, §8.6, §13.12 |
| T1.5 | **SHA-384 acceptance.** Every verifier accepts `sha384:` wherever it accepts `sha256:` and applies the D4 verification rule. Stored-row and registry-managed `podium sign` signatures follow the key (D4). A served digest with an unknown tag or a malformed value is refused with `materialize.content_hash_mismatch`. A CLI argument with one exits 2, where 0.8.0 exits 1. The package and layer digest serializations `/2` are defined and computed, and `podium attest` writes the `/1` and `/2` digests into each in-toto subject. The `sign-stored-rows` plan digest moves to SHA-384 (D4). | §4.7.6, §4.7.9, §4.7.10, §4.7.11, §7.2, §7.3.5, §7.6.2, §8.6, §13.4 |
| T1.6 | **Key-based author signers.** Go, Python, and TypeScript verifiers accept ECDSA P-384 with SHA-384 and ML-DSA-87 with the empty context. The TypeScript SDK verifies key-signed DSSE in Podium code, because `@sigstore/verify` refuses P-384 with SHA-384. The documentation recommends P-384 through cosign as the immediate path for authors *(curve report)*. No Sigstore tool signs ML-DSA-87, so authors sign outside Podium: `podium attest --format statement --public-key <file>` writes, for each statement, the statement (always with its signed-time subject, and with `sha256` and `sha384` subject digests), the DSSE pre-authentication encoding in `<stem>.pae`, and for an ML-DSA-87 key the external μ in `<stem>.mu`, SHAKE256(SHAKE256(pk, 64) ‖ 0x00 ‖ 0x00 ‖ PAE, 64), where `<stem>` is the §7.3.5 statement file name `podium-statement-<n>`. The author signs `<stem>.pae` with the empty context using OpenSSL 3.5 or later, or `<stem>.mu` with a KMS in its external-μ mode. `podium attest import --statement <file> --signature <file> --public-key <file>`, with the pair repeatable and bundle operands allowed in the same run, reads the layer at `--root` and `--commit`, recomputes the PAE, re-derives the statement's subjects from the layer (the signed-time subject excepted) and refuses a mismatch, normalizes a raw ECDSA signature to DER, builds the key-signed v0.3 bundle (D7), and applies the existing `--public-key` acceptance check. Podium never reads an author's private key. The μ path is blind signing, so the documentation tells authors to run the statement step in the signing environment. The author procedure ends by deleting the P-256 signer from each trust policy once every registry and consumer that loads the policy runs release N, and announces each signer change to consumers whose `podium sync` targets set `pin_signers`. | §4.7.11, §7.3.5 |
| T1.8 | **The `cnsa2` profile**: `PODIUM_CRYPTO_PROFILE`, `PODIUM_CRYPTO_EXCEPTIONS` with its levels, the closed *by protocol* list, the evaluation at startup and at use, `config.crypto_profile_violation`, `materialize.crypto_profile_violation`, the exception-name rules, algorithm reporting in `podium verify` and `podium attest check`, the client-certificate check, the webhook secret length check, the SDK refusal rule, and the Helm chart value. The profile covers the surfaces that exist in each release and grows as later items land. | §4.7.9, §6.10, §7.3.1, §7.6.3, §13.12, new §13.12 subsection |
| T1.9 | **SHA-384 webhook signatures.** Every outbound webhook and notification delivery adds a second header that carries `sha384=<hex>` under the same secret, beside the existing `X-Podium-Signature: sha256=<hex>`. Receivers that ignore it are unaffected. Under `cnsa2` the delivery omits the SHA-256 header unless `webhooks` is excepted. | §7.3.2, §8.2 |
| T1.10 | **Release signing.** Publish a `SHA384SUMS` file that covers the binaries, archives, and container image digests, with two detached signatures from KMS-held keys that the release workflow reaches through OIDC federation, so the tag-triggered workflow stays automatic: ML-DSA-87 with the empty context, and ECDSA P-384 for users with OpenSSL earlier than 3.5. The generated install workflow verifies the P-384 signature beside `gh attestation verify`. A container image stays addressed by its SHA-256 manifest digest. Publish both public keys in the repository and on the documentation site. | none |
| T1.11 | **Deployment documentation.** Document that Podium's own clients offer `SecP384r1MLKEM1024` under every profile, and an OpenSSL 3.5 or later proxy restricted to `TLS_AES_256_GCM_SHA384`, `SecP384r1MLKEM1024`, and `MLKEM1024`, with an ML-DSA-87 or P-384 certificate, placed beside the registry so the plaintext hop stays inside the host or pod, and how to keep the bind guards in force when a proxy forwards remote traffic to a loopback bind. State that a Go-based proxy cannot meet CNSA 2.0, that a front end for `default` deployments offers `X25519MLKEM768` and `SecP384r1MLKEM1024` with a P-384 or RSA certificate, how `OPENSSL_CONF` restricts a Python process, how to pin `known_hosts` to a forge's RSA host key, and that short-lived credentials (GitHub App installation tokens) limit what a recorded classical TLS session to GitHub exposes *(curve report)*. | none |
| T1.16 | **Required STARTTLS for notification email.** `PODIUM_NOTIFICATION_SMTP_TLS` takes `opportunistic` (the default, today's behavior) or `required`, independent of the profile. With `required`, a notification is not sent when the server does not offer STARTTLS, and the failure is logged and counted as a delivery error. The variable joins the §13.12 white-space class. | §8.2, §13.12 |
| T1.17 | **Posture under every profile** *(curve report)*. Every process logs the posture table at startup, with the 256-bit elliptic-curve rows of the profile model. Under `default` the rows are warnings: the registry warns about an Ed25519 signing or anchor key and links the rotation procedure, a consumer warns while its key set holds both an Ed25519 and an ML-DSA-87 key, the registry warns about a trust policy that lists a P-256 key-based signer and about `ES256` or `EdDSA` runtime and JWKS keys, and a refresh of a Sigstore trusted root that changes its set of CA, timestamp-authority, or log keys logs a notice. Nothing is refused. | §6.3.2, §7.3.1, §13.12 |
| T1.18 | **Sigstore time sources** (D7). An instance entry in `sigstore.instances` and in the consumer policy file takes `timestamp: required`, which refuses a signed entry timestamp as a verified time and requires an RFC 3161 timestamp, as §4.7.9 already does for keyless `podium sign`. A setting applies the same option to the built-in `public-good` instance in the registry configuration and the consumer policy file. The default stays `optional`. The documentation names `PODIUM_ATTESTATION_TRUSTED_ROOT_FILE` as the operator's measure against a compromise of the TUF root keys, with the cost of manual root updates, and `RELEASING.md` tells the reviewer of a `sigstoreroot` pull request to compare new keys with Sigstore's announcements. | §4.7.11, §13.12 |

## Tier 2

Every change in this tier needs an ordered rollout that Podium documents, and Podium controls both ends unless the row says otherwise.

| ID | Change | Backward compatibility | Spec |
|:--|:--|:--|:--|
| T2.1 | **New keys default to ML-DSA-87** *(curve report)*. The release default of `generate` and of first-start generation becomes `ml-dsa-87` for the registry key and the anchor key. Existing key files keep their algorithm, and `rotate` keeps the algorithm of the key it replaces. A new registry whose consumers run a release older than N, or whose SDK consumers run Node 22 or cryptography earlier than 48, runs `podium admin signing-key generate --algorithm ed25519` for its registry key and anchor key before the first start. An SDK on the registry's host reads the registry key file by default, so the SDK READMEs and the quickstart state the runtime requirement of a default install. Ships in release N. Its ecosystem rating is `partial` until Node 22 reaches its end of life in April 2027. | wire for a new registry with older consumers or runtimes; each refusal names its cause | §4.7.9, §8.6, §13.10, §13.12 |
| T2.2 | **`sha384:` content pins** (D4). The registry resolves `sha384:` pins through the content digest index, which it fills at admission and, for older rows, at the first such pin for an ID. Consumers apply the request binding to `sha384:` pins. Authors write `sha384:` pins only after every consumer that loads the reference runs release N. Ships in release N. | none for the registry; wire for consumers older than N, ordered | §4.7.6, §4.7.10, §7.2, §7.5.3 |
| T2.3 | **Lock `package_digest` under `/2`** (D4). Sync records the `/2` package digest, computed from the SHA-384 resource digests. The §11 equivalence test runs under the `/2` lock digest. Ships in release N. | wire for teams whose members sync one committed lock on 0.8.0 and release N, ordered | §7.5.3, §11 |
| T2.4 | **Audit schema version 2 by default** (former T1.14). Every audit writer appends records with `schema_version` 2 under a new `audit-event.v2.schema.json`, whose `hash` and `prev_hash` are 96-digit SHA-384 values and whose tombstones are SHA-384. A writer never appends a v1 record after a v2 record. A retention or erasure rewrite hashes each record under the algorithm of its own schema version, so v1 records stay valid v1. Every Podium verifier accepts files that mix v1 and v2 records. The changelog announces the v2 schema to external chain verifiers, SIEM rules that recompute `prev_hash`, and receivers that validate against the published v1 schema. The way back from v2 is a new audit file. Ships in release N. | wire for external audit receivers and chain verifiers, announced; 0.8.0 reports a false gap on a file with v2 records | §8.1, §8.4, §8.5, §8.6 |

## Tier 3

Every change in this tier depends on a party that supports the algorithm only partially. The `cnsa2` profile already enforces these surfaces (T1.8). The rows record what the operator can reach without an exception.

| ID | Surface | Constraint |
|:--|:--|:--|
| T3.1 | Outbound TLS under `cnsa2` | Self-hosted peers behind OpenSSL 3.5 or later comply. No public endpoint tested accepts `SecP384r1MLKEM1024`, and only Google accepts `MLKEM1024`. Go-based servers select AES-128-GCM. Entra reaches a CNSA 1.0 posture at `identity:cnsa1`. |
| T3.2 | JWS under `cnsa2` | Self-hosted identity providers and runtime issuers that sign with ML-DSA-87 comply. Those that sign with ES384 or RSA of at least 3072 bits reach a CNSA 1.0 posture with `identity:cnsa1`. |
| T3.3 | Git over SSH under `cnsa2` | x/crypto implements ML-DSA host and user keys under Go 1.27, but no library or forge offers an ML-KEM-1024 key exchange, so SSH needs bare `git-transport`. Git over HTTPS to a self-hosted server behind OpenSSL 3.5 complies. |
| T3.4 | SDK TLS | The SDKs use their runtime's TLS group list. Node 22 (OpenSSL 3.0) offers no post-quantum group; whether the default group list of Node 24 and Python on OpenSSL 3.5 includes `SecP384r1MLKEM1024` is unverified, and the TypeScript SDK sets the group list on its HTTP dispatcher if it does not. Python restricts TLS 1.3 groups and suites only process-wide through `OPENSSL_CONF` (per-context controls in Python 3.15 are unverified). The TypeScript per-surface CNSA agent needs a check that holds under `NODE_TLS_REJECT_UNAUTHORIZED=0`. Until both land, a `cnsa2` SDK excepts its TLS surfaces. |
| T3.5 | Sigstore post-quantum bundles (D7) | Podium verifies Sigstore's new bundle format when sigstore-go releases its verifier. `cnsa2` accepts such a bundle only with ML-DSA-87, because cosign's first post-quantum mode signs with ML-DSA-44. The post-quantum public-good instance is targeted for mid-2027. |
| T3.6 | LMS release signing | Needs an HSM that tracks state, and user-side LMS verification tooling is sparse. ML-DSA-87 (T1.10) is allowed for software signing. |
| T3.7 | FIPS build variant | A build with `GOFIPS140=v1.26.0` runs `crypto/mldsa` under the in-process module. The CMVP-certified iteration ships from Go 1.27.5, which is unreleased. |

## Tier 4: documented exceptions

These surfaces depend on parties that cannot produce or verify CNSA 2.0 algorithms. A `cnsa2` deployment that uses one names its surface in `PODIUM_CRYPTO_EXCEPTIONS`, except for the hashes on the closed *by protocol* list, which the posture reports without an entry. Release provenance and browser-facing TLS are outside the runtime posture.

| Surface | Constraint |
|:--|:--|
| Sigstore keyless signing and certificate-signer attestations on public-good and GitHub | P-256 leaves, P-256 CT log keys, a P-256 Rekor v1 key, an Ed25519 Rekor v2 key, and P-256 TUF metadata keys, until the post-quantum public-good instance exists. GitHub Actions public-repository provenance, as sampled, relies on a signed entry timestamp, so `timestamp: required` (T1.18) refuses it until the action adds an RFC 3161 timestamp. |
| Release provenance | GitHub artifact attestations, npm provenance, and PyPI attestations use Sigstore with classical keys. Homebrew and Scoop pin SHA-256. Container images are addressed by SHA-256 manifest and layer digests. Build inputs are pinned by `go.sum` SHA-256 hashes and the npm and PyPI lockfile digests. |
| SaaS identity-provider tokens | Every major provider signs RS256 with RSA-2048 keys. An ML-DSA-87 token also exceeds the 4 KB browser cookie limit. |
| Browser-facing TLS and Go-based TLS servers | Go selects AES-128-GCM when offered, and browsers do not offer `SecP384r1MLKEM1024` |
| SSH key exchange | No library or forge offers ML-KEM-1024. Key exchange with the forges is hybrid; host-key authentication is the exposed part. |
| Hashes fixed by a protocol | SigV4, Postgres password authentication, PKCE `S256`, Rekor Merkle hashing, Git SHA-1 object IDs, and inbound forge HMAC-SHA256, reported as *by protocol* |

## Reviewed with no change

- Bearer secrets (SCIM tokens, the operator token, the metrics token, the trusted-proxy secret, and GitLab webhook tokens) are random values compared in constant time, and involve no hash or signature.
- The web UI session cookie carries the identity provider's access token, so its posture is the identity provider's (Tier 4) plus browser TLS (Tier 4). The pre-authorization cookie holds the state and the PKCE verifier and needs no MAC.
- Podium encrypts no data at rest itself. Secrets are 32 random bytes from `crypto/rand`.
- Keyless `podium sign` and GitHub-instance attestations take their verified time from a P-384 timestamp authority, so the curve report gives no path through them.
- Test harnesses (`internal/testharness`, `tools/minttoken`) gain ML-DSA-87 and P-384 fixtures with T1.4 and T1.6 and need no profile handling.

## Release sequencing

0. 0.8.0 shipped delivery record version 3 with SHA-384, record version negotiation, the digest tag rule, and the rollback floors.
1. A proposal pipeline run stages the spec changes for D1, D3, D4, D5, the profile, Tier 1, and Tier 2.
2. Release N is 0.9.0, which also carries issue #345: consumers require version 3 or later, the registry stops serving version 2, `PODIUM_REQUIRE_LAYER_VERIFICATION` is removed, and the built-in `cli` and `sdk` minimums rise to 0.8.0. Release N ships Tier 1 and Tier 2, so every value that Podium generates is CNSA 2.0 by default.
   - Registries upgrade to 0.8.0 or later before any consumer moves to release N, under both profiles.
   - A new registry generates ML-DSA-87 keys and serves version 4 (T2.1).
   - Every audit writer appends `audit-event.v2` records (T2.4), and sync records `/2` lock digests (T2.3).
   - Operators of existing registries may rotate to ML-DSA-87 (D3) once their verifying consumers run release N on a runtime that passes the known-answer test. The registry warns while its signing key is Ed25519.
   - A consumer downgraded below release N keeps working with cached version 3 records until its registry rotates.
   - Authors may register P-384 or ML-DSA-87 signers once every registry and consumer that loads the trust policy runs release N, and then delete the P-256 signer.
3. Tier 3 and Tier 4 rows move as their constraints clear.

If the curve report is confirmed before release N, for example at the US House hearing on 2026-12-10 or by a publication, the T1.6 acceptance of P-384 author signers and T1.18 can ship in a 0.8.x patch release, and the release notes recommend rotating registry keys as soon as release N is available (open question 9).

The steps after which a plain binary revert no longer works are D3 step 3 (an ML-DSA-87 key in a registry key file or a consumer key list), the generation of ML-DSA-87 keys by a new release-N registry, and the first `audit-event.v2` record in an audit file, which every release-N process that writes an audit file appends at its first event.

## Rolling back

**From release N to 0.8.0 before a rotation.** A binary revert works for a registry that still signs under Ed25519, with the remedies below that apply. Every release-N process that writes an audit file has appended v2 records, so the audit row applies to every such deployment.

**From release N to 0.8.0 after a rotation, or with other release-N data.** Each item below fails closed on 0.8.0. The operator applies the remedies on release N, in order, before reverting the binaries:

| Data or setting on release N | Behavior on 0.8.0 | Remedy on release N |
|:--|:--|:--|
| An ML-DSA-87 registry key, and stored rows re-signed under it | The registry and `podium-mcp` refuse a key file or key list with an ML-DSA-87 value (`private key is 32 bytes, want 64`, `public key is 2592 bytes, want 32`), and every re-signed row fails stored-row admission | Rotate back by the existing procedure with `--algorithm ed25519`: give every consumer the printed key set, restart every replica (two rollouts across replicas), run `sign-stored-rows` until it reports no row under the ML-DSA-87 `key_id`, delete that `verify:` line, restart, and remove the ML-DSA-87 key from every consumer's set. The alternative is the key file and store backed up at D3 step 2, restored together. |
| Records cached by consumers after the rotation | A 0.8.0 MCP server refuses a cached version 4 directory, which the version 4 pull request confirms is a cache miss; an `offline-only` consumer cannot refetch | Finish the reverse rotation before reverting consumers, and empty the cache of each `offline-only` consumer |
| An ML-DSA-87 anchor key | The registry refuses to start with `config.audit_anchor_key_unavailable` | Generate or restore an Ed25519 anchor key, and keep the ML-DSA-87 public key for auditors |
| ML-DSA-87 entries in the runtime keys file | The registry refuses to start | Remove the entries |
| P-384 or ML-DSA-87 key-based signers in a trust policy | The policy, or the registry start, is refused | Remove them, keeping a P-256 signer |
| `audit-event.v2` records in an audit file | Verification reports a false gap on every pass | Point the audit destination at a new file before reverting, and keep the old file for release-N verifiers |
| `/2` lock `package_digest` values | A 0.8.0 sync keeps the recorded value and rewrites it at its next sync, which the T2.3 pull request confirms | None |
| `PODIUM_CLIENT_MIN_VERSIONS` raised to release N | A reverted registry refuses every reverted 0.8.0 client with `registry.client_version_unsupported` | Lower the minimums to 0.8.0, or unset them |
| #345 removed `PODIUM_REQUIRE_LAYER_VERIFICATION` | A reverted consumer reads the setting again with the default `false` | Set `PODIUM_REQUIRE_LAYER_VERIFICATION=true` on each consumer before reverting it |
| `PODIUM_CRYPTO_PROFILE=cnsa2` | 0.8.0 ignores it and runs `default` without a warning | Treat the deployment as not under `cnsa2` until it runs release N again |
| Webhook receivers that verify only the SHA-384 header | 0.8.0 sends only `X-Podium-Signature: sha256=` | Re-enable SHA-256 verification on each receiver |

**Below 0.8.0.** 0.8.0 is a rollback floor: a restore of the backup taken before the 0.8.0 upgrade, by the procedure in the 0.8.0 upgrade notes.

## Open questions

1. Whether ML-DSA-87 key-signed attestations use the v0.3 bundle label now (T1.6), which cosign v3.1.6, sigstore-go, and `@sigstore/verify` verify today but the Sigstore plan rejects, or wait for Bundle v2 (T3.5). The plan recommends v0.3 now, because Podium's verifiers carry the trust decision.
2. Whether the surface names need further splitting before the proposal, for example separate surfaces for presigned fetches and the registry's object store.
3. Whether the registry exposes its posture through an endpoint in addition to the startup log.
4. When Podium drops SHA-256 integrity digests and Ed25519 delivery keys, and so the D6 read paths and record version 3. Dropping the `sha256` subject requirement needs a stored `/2` package digest for every row and a hidden-version filter that matches on it.
5. The name of the SHA-384 webhook signature header (T1.9).
6. Whether the Helm chart later renders an in-pod OpenSSL front end, so that a chart install's inbound path is CNSA 2.0.
7. Whether `cnsa2` refuses verified chains that contain a P-256 CA key from 2027-03-15, when Chrome and Edge stop trusting them. The date would be an operator-tunable default.
8. Whether the registry confirms, at ingest, a Rekor v1 entry that supplies a bundle's only verified time against the live log by its log index. It adds a network dependency at ingest, needs a §13.12 setting and a failure mode, and depends on the Rekor v1 read API staying available after the Rekor v1 freeze.
9. Whether to ship the T1.6 P-384 acceptance and T1.18 in a 0.8.x patch release if the curve report is confirmed.

## Decisions

- 2026-12-04: delivery record version 3 takes the SHA-384 values in 0.8.0 (shipped).
- 2026-12-04: add `PODIUM_NOTIFICATION_SMTP_TLS` (T1.16).
- 2026-12-07: ML-DSA-87 delivery signatures use record version 4, chosen by the registry's single signing key (D3).
- 2026-12-07: ML-DSA-87 is the default for new keys in release N (T2.1); P-384 is not an interim algorithm for registry keys (D2).
- 2026-12-07: the attestation hardening (T1.6, T1.18) ships in release N, and the posture is logged under every profile with 256-bit elliptic-curve warnings (T1.17).
- 2026-12-07: protocol-fixed hashes are reported *by protocol* from a closed list; stored-row signatures follow the key; SHA-384 audit links in `audit-event.v2` records (made the default for every deployment later the same day); the `:cnsa1` level stays for TLS surfaces, `identity`, and `attestation`; no registration-time check; third-party transports are replaced only under `cnsa2`.
- 2026-12-07: the 0.8.0 rollback floors replace the proposed extension of `config.store_from_newer_release`.
- 2026-12-07: every value that Podium generates and controls is CNSA 2.0 by default in 0.9.0: the audit chain (`audit-event.v2`), the lock `package_digest`, the erasure tombstone, and the plan digest move to SHA-384 for every deployment. Existing Ed25519 keys are rotated by their operators, with a startup warning. Outbound webhooks keep the SHA-256 header beside the SHA-384 header for external receivers. Podium's own TLS clients offer `SecP384r1MLKEM1024` under every profile without making it the first key share.

## Release obligations

- Every new startup refusal, changed default, and noticeable behavior change gets an upgrade note and a changelog entry, as `documentation-updates.md` and `release-process.md` require. `designs/pqc-cnsa2-upgrade-and-config.md` lists them in the structure of the shipped upgrade notes.
- Release N's pull requests that change `pkg/sign` (T1.4, T1.5, and T1.6) run the Sigstore live smoke before the tag.
- `pkg/sign` exports Ed25519-typed members (`KeyFile.Private`, `KeyFile.Public`, `KeyFile.Verify`, `KeyIDFor`, `PublicKeysFromList`, and `RegistryManagedKey`) that T1.4 changes. The changelog gets a `Changed` entry for importers.
- T1.10 changes the release workflow, so `release-process.md` and `RELEASING.md` change with it.
- `config.crypto_profile_violation`, `materialize.crypto_profile_violation`, the new causes of `config.signature_provider_unavailable` and `config.runtime_keys_unavailable`, the empty-value and unknown-surface refusals, and `materialize.content_hash_mismatch` for malformed tags get §6.10 entries and `// Matrix:` tests.
- `audit-event.v2.schema.json` and `docs/reference/audit-events.md` ship with T2.4, and the changelog announces the v2 schema to external audit receivers.
- RFC 9964 (ML-DSA for JOSE and COSE) and RFC 9882 (ML-DSA in CMS) were confirmed against the IANA JOSE registry and the RFC Editor.
- The chart's new values get `docs/deployment/modes/helm-chart.md` entries and chart tests.

## Spec sections affected

§4.7.6, §4.7.9, §4.7.10, §4.7.11, §6.2, §6.3.2, §6.3.3, §6.5, §6.6, §6.10, §7.2, §7.3.1, §7.3.2, §7.3.5, §7.5.3, §7.6.2, §7.6.3, §8.1, §8.2, §8.4, §8.5, §8.6, §11, §13.4, §13.10, and §13.12. The change to §4.7.9 includes the exception to the empty-value convention for `PODIUM_CRYPTO_PROFILE`.

## Review history

Revisions 1 to 17 each received independent adversarial reviews; their findings and dispositions are in the Git history of this file. These decisions from earlier revisions still constrain the design:

- **No single switch.** A profile with no exceptions refuses every SaaS identity provider, GitHub, AWS S3, the Sigstore public-good instance, and every public TLS endpoint tested.
- **No setting per surface.** A value carried over from an old configuration would silently weaken a deployment that believes it complies.
- **No dual signing of one record.** Dual signatures keep old consumers trusting Ed25519 and add a list to every envelope. Record version 4 gives each record one signature under the registry's key.
- **No in-pod TLS sidecar in the chart.** It disabled the bind guards (open question 6).
- **The profile constrains algorithms only.** It does not force signature verification, TLS, or binds.

## Changes in revision 19

- **CNSA 2.0 by default for what Podium controls.** The audit chain moves to `audit-event.v2` for every deployment (T2.4, former T1.14), the lock `package_digest` moves to `/2` in release N (T2.3), and the erasure tombstone follows the record's schema version. Release N+1 is removed, because nothing remains for it.
- **TLS groups.** Podium's own clients keep `SecP384r1MLKEM1024` in Go's default list under every profile, a test pins it, and the reference front end offers it. The SDKs' runtime group lists are recorded in T3.4.
- **Sigstore.** The ecosystem row records the 2026-10-02 post-quantum announcement and cosign's ML-DSA-44 first step, and T3.5 accepts Sigstore post-quantum bundles under `cnsa2` only with ML-DSA-87.

## Changes in revision 18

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
