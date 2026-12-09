# Post-quantum cryptography: CNSA 2.0

Status: `In progress`, revision 1, 2026-12-08.

## Problem

Podium uses classical public-key cryptography on most surfaces. The registry-managed key, the delivery signature, and the audit anchor use Ed25519. Sigstore keyless signing and key-based author attestation use ECDSA P-256. Identity tokens are verified under RSA, ECDSA, or Ed25519. Outbound TLS uses the Go defaults, which negotiate `X25519MLKEM768` where the peer supports it. Delivery record version 3, released in 0.8.0, carries SHA-384 digests; stored values and the other integrity digests use SHA-256. Only the record 3 digests meet CNSA 2.0.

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

The change targets this reading of "supports CNSA 2.0": an operator can configure Podium to use only the approved algorithms, and Podium reports every surface where a dependency prevents that.

### Threat information from December 2026

On 2026-12-02 the NSA, CISA, and the Office of the National Cyber Director stated that US frontier AI companies had privately disclosed discoveries that affect some cryptography in use, and assessed them as no immediate and widespread threat. No algorithm has been named. The most cited informed reading is a classical attack that weakens 256-bit elliptic curves (P-256 and Curve25519, and so Ed25519 and X25519), possibly to about 2^85 operations per key. Chrome and Edge stop trusting certificate chains that contain an ECDSA P-256 certificate-authority key on 2027-03-15. RSA-2048, P-384, P-521, SHA-256, AES, ML-KEM, and ML-DSA are reported as unaffected. A separate paper on structured lattices affects only parameters far larger than the standardized ones and needs large-scale quantum computation, and NIST, NCSC, ANSSI, and CSA assess it as no threat to ML-KEM or ML-DSA. Nothing about the curves is published.

The change treats the curve report as plausible and unconfirmed. A per-key cost near 2^85 makes long-lived, public, widely trusted keys the targets, so the change ranks Podium's exposures by key lifetime and reach. The changes that the report moves into release N are marked *(curve report)*. The rest of the plan holds on the quantum timeline alone, because Ed25519, X25519, and P-256 meet neither CNSA suite.

## Scope

The change covers every signature, key exchange, digest, MAC, and TLS connection that Podium creates, verifies, or depends on, in the Go module, the Python and TypeScript SDKs, the release pipeline, and the Helm chart. It ships in 0.9.0, which also carries issue #345. It leaves out what external parties cannot yet produce or verify: those surfaces become documented exceptions (Tier 3 and Tier 4 under [Work items](#work-items)), and a later release switches the audit chain of every deployment to SHA-384.

External parties that cannot produce or verify CNSA 2.0 algorithms today become documented exceptions. They include SaaS identity providers, GitHub, AWS, the Sigstore public-good instance, and every public TLS endpoint tested. Changes are ranked on two axes: backward compatibility and ecosystem compatibility. The change also records which changes the December 2026 curve reports move earlier.

### Classification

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

A tier classifies a change; the release that ships it is in [Release sequencing](#release-sequencing). T2.1 is the one exception to the tier table: its ecosystem rating is `partial` until Node 22 reaches its end of life in April 2027, which would place it in Tier 3, and the curve report places it in Tier 2 and in release N with this dated note, because the partial party is a consumer runtime that its operator chooses and the refusal names its cause.

## Terms

| Term | Meaning |
| :-- | :-- |
| CNSA 2.0 | The NSA Commercial National Security Algorithm Suite 2.0: ML-KEM-1024, ML-DSA-87, LMS and XMSS for software signing, SHA-384 or SHA-512, and AES-256 |
| CNSA 1.0 | The earlier suite, accepted during the transition: ECDH and ECDSA P-384, RSA of at least 3072 bits, SHA-384, and AES-256 |
| ML-DSA-87 | The FIPS 204 lattice signature at its highest parameter set, the CNSA 2.0 signature algorithm |
| `SecP384r1MLKEM1024` | The TLS hybrid key-exchange group that combines P-384 with ML-KEM-1024, the one hybrid group whose components both meet CNSA strength |
| Delivery record version | The framing version of the signed delivery record (§4.7.10). Version 3 shipped in 0.8.0 with SHA-384 digests and a 64-byte Ed25519 signature; version 4 is defined here with an ML-DSA-87 signature |
| `content_hash`, `content_digest` | The SHA-256 and SHA-384 digests of an artifact's §4.7.6 content serialization. `content_digest` shipped in 0.8.0 |
| Context string | The per-purpose value an ML-DSA signature binds (`podium/artifact/v1`, `podium/delivery/v1`, `podium/audit-anchor/v1`), which keeps signatures of one purpose from verifying as another |
| Profile | The `PODIUM_CRYPTO_PROFILE` setting: `default`, or `cnsa2`, which refuses non-CNSA cryptography on every surface not named as an exception |
| Surface | A named place where Podium uses cryptography (for example `identity`, `objectstore`, `signing`), the unit of an exception |
| Exception | An entry of `PODIUM_CRYPTO_EXCEPTIONS`, bare or at the `:cnsa1` level, that admits non-CNSA cryptography on one surface |
| By protocol | The posture state of a hash that a peer's protocol fixes (SigV4, Postgres password authentication, PKCE, Git object IDs, inbound forge HMAC), reported without an exception entry |
| Posture table | The startup report of each surface's state and settings, with warnings for each use of a 256-bit elliptic curve |
| `audit-event.v2` | The audit record schema with 96-digit SHA-384 `hash` and `prev_hash` values, beside the published `audit-event.v1` |
| Audit marker | The `audit-schema-2` record in the store's data-migration table that sets a deployment's audit chain to v2 |
| Curve report | The December 2026 reports that a classical attack may weaken 256-bit elliptic curves (see [Threat information](#threat-information-from-december-2026)) |
| Release N | 0.9.0, the release that carries this change |

## High-level design

Release N (0.9.0) makes ML-DSA-87 the algorithm of newly generated registry and anchor keys and lets operators rotate existing keys to it. A registry whose signing key is ML-DSA-87 serves delivery record version 4, which carries an ML-DSA-87 signature, so a consumer that cannot verify it receives the upgrade notice that 0.8.0 consumers already implement. Stored-row signatures follow the key: an ML-DSA-87 key signs the SHA-384 content digest and an Ed25519 key keeps signing the SHA-256 content hash. The audit chain of a new deployment, the lock `package_digest` where the accepted subject lists the SHA-384 form, the erasure tombstone, and the `sign-stored-rows` plan digest use SHA-384. Every signature key, integrity digest, and keyed MAC that Podium generates for a new deployment therefore uses a CNSA 2.0 algorithm by default. The exceptions are named: existing state that its operator moves (an unrotated Ed25519 key and the SHA-256 audit chain of an existing deployment, each with a startup warning); the audit chain of `podium-mcp`, which has no store and writes v2 only when configured or when it appends to a v2 file; the SHA-256 webhook header kept for external receivers, keyless `podium sign`, `podium attest --format checksums`, the generated GitHub attestation workflow, the `sha256` attestation subjects and `/1` lock digests that Sigstore and the hidden-version filter need, SHA-256 identifiers, the MACs and hashes that a peer's protocol fixes (SigV4, PKCE, Postgres password authentication, Git object IDs, and inbound forge HMAC), and TLS sessions, whose groups and cipher suites the peer chooses. A later release switches the audit chain of every deployment and every `podium-mcp` to SHA-384. Podium's own TLS clients offer the CNSA hybrid group `SecP384r1MLKEM1024` under every profile. Author attestations accept ECDSA P-384 and ML-DSA-87 keys. The posture table, logged under every profile, names each use of a 256-bit elliptic curve. An opt-in `cnsa2` profile refuses non-CNSA cryptography on every surface that the operator has not named as an exception, and reports the hashes that a peer's protocol fixes. The profile constrains algorithms only. Whether a connection uses TLS, whether a consumer verifies signatures, and which addresses Podium binds stay with the existing settings.

## Current state

These items of earlier revisions shipped in 0.8.0 and are part of the base:

- **Delivery record version 3 with SHA-384 (former T1.13).** Version 3 frames `content_digest`, the SHA-384 digest of the §4.7.6 serialization, and a SHA-384 digest of each resource beside its SHA-256 content hash. Its `delivery_hash` is `sha384:` with 96 lower-case hexadecimal digits. The registry computes the values from the bytes admission read and serves them on version 3 responses.
- **Record version negotiation.** A request names the highest record version its client implements. A value from 3 to 2147483647 selects version 3 on 0.8.0. A consumer that receives a version above the one it implements refuses it with `materialize.record_version_unsupported` before it reads any other member. A record version fixes its serialization, its digests, its members, and the envelope of its delivery signature, so a change to any of them is a new record version (§4.7.10).
- **The digest tag rule (former T1.3).** The registry-managed signer and verifier accept exactly `sha256:` with 64 and `sha384:` with 96 lower-case hexadecimal digits.
- **The lock record floor.** A lock floor above the client's implemented version refuses the sync or render before any write, and a lock write drops a `delivery_record` value below 3.
- **Rollback floors (§13.4).** A release that rewrites stored values records its floor, and an older build refuses the store with `config.store_from_newer_release`.
- **The client version floor.** The built-in minimum for `mcp` is 0.8.0, and `PODIUM_CLIENT_MIN_VERSIONS` raises the minimum per client name.

The two defects found during the assessment are fixed on `main`: Bitbucket webhook verification splits the `sha256=` prefix, and the hidden-version filter ignores subjects without a well-formed `sha256` digest.

- Bearer secrets (SCIM tokens, the operator token, the metrics token, the trusted-proxy secret, and GitLab webhook tokens) are random values compared in constant time, and involve no hash or signature.
- The web UI session cookie carries the identity provider's access token, so its posture is the identity provider's (Tier 4) plus browser TLS (Tier 4). The pre-authorization cookie holds the state and the PKCE verifier and needs no MAC.
- Podium encrypts no data at rest itself. Secrets are 32 random bytes from `crypto/rand`.
- Keyless `podium sign` and GitHub-instance attestations take their verified time from a P-384 timestamp authority, so the curve report gives no path through them.
- Test harnesses (`internal/testharness`, `tools/minttoken`) gain ML-DSA-87 and P-384 fixtures with T1.4 and T1.6 and need no profile handling.

The ecosystem facts this change rests on, with the experiments behind them, are in [`evidence/README.md`](evidence/README.md).

## Detailed design

### D1. The algorithm comes from the key

- Key carriers keep their current form: the key file lines, `PODIUM_SIGNATURE_VERIFY_KEY`, the SDK key lists, and the anchor key file. A reader identifies the algorithm from the line type and the decoded length. An Ed25519 public key is 32 bytes and its private value is 64 bytes. An ML-DSA-87 public key is 2592 bytes and its private value is the 32-byte seed. Every reader accepts only a 64-byte value as an Ed25519 private value, so a 32-byte `private:` value is an ML-DSA-87 seed. An algorithm tag becomes necessary only when Podium accepts an algorithm whose lengths collide with an accepted one. A P-256 private scalar is 32 bytes and would collide with the seed, so P-256 never enters these carriers.
- A seed has the length of an Ed25519 public key. A seed pasted into `PODIUM_SIGNATURE_VERIFY_KEY` or onto a `verify:` line is accepted as an Ed25519 key and fails closed at the first verification with `materialize.signature_invalid`. The documentation names this mistake, and `cnsa2` refuses the key at startup as an Ed25519 key.
- The stored-row and anchor envelopes keep their form, `{"key_id","signature"}`, and carry a signature of the key's algorithm. They are not negotiated, so the key determines their algorithm. The delivery envelope belongs to a record version and follows D3.
- A verifier tries each key of its set under that key's own algorithm. `key_id` stays an unauthenticated ordering hint and keeps its definition (the first 8 bytes of SHA-256 of the raw public key). A colliding `key_id` changes only the order in which keys are tried.
- A key file reader checks that an ML-DSA-87 seed derives the public key on the `public:` line, as it checks an Ed25519 private key today. Go, pyca/cryptography 48, and Node 24.7.0 and later derive the public key from a seed.
- Podium-defined ML-DSA signatures carry a per-purpose context string: `podium/artifact/v1`, `podium/delivery/v1`, and `podium/audit-anchor/v1`. The context strings remove the residual risk that §8.6 accepts today, where a verifier outside the registry that trusts one key for both purposes accepts an anchor signature as an artifact signature. Formats defined elsewhere use the empty context: JWS (RFC 9964 requires it), DSSE in Sigstore bundles (the Sigstore libraries refuse a non-empty context), and release signatures that users check with stock tools.
- The `SignatureProvider` interface of §9.1 is unchanged. The registry builds one provider per purpose from its key, and the provider applies its purpose's context. `podium sign --content-hash` and `podium verify --content-hash` use the artifact context. Auditors verify anchors and delivery signatures with OpenSSL 3.5 or later, and the documentation gives the commands.
- The signed message stays the raw digest. The digest tag rule and the different digest lengths keep a SHA-256 signature and a SHA-384 signature distinct. An Ed25519 key never signs a 48-byte content digest (D4), because an Ed25519 signature over 48 bytes cannot be told apart from a version 3 delivery signature over the same bytes. Release N therefore refuses `podium sign --content-hash sha384:...` under an Ed25519 key, which 0.8.0 accepts; the refusal sits in the command's artifact-signature path, because the registry key also signs 48-byte delivery hashes for version 3 (T1.5). The `--content-hash` form signs the value it is given: under an ML-DSA-87 key it signs a `sha256:` or a `sha384:` value under the artifact context, which separates it from a delivery signature, so the documented `sha256:` form keeps working after a rotation; the refusal names the remedy (a `sha256:` value, which needs `content-pin` under `cnsa2`, or an ML-DSA-87 key after a rotation), and the upgrade notes and changelog announce it as a backward-incompatible change. `podium verify --content-hash sha384:... --signature` still verifies an Ed25519 envelope that 0.8.0 made and prints a warning that such a signature cannot be told apart from a delivery signature. A 0.8.0 `sha384:` envelope signed by the registry key is a valid version 3 delivery signature over the same bytes, so an operator whose 0.8.0 registry signed `sha384:` values supplied by another party rotates the registry key. The separation between a content digest and a 48-byte delivery hash otherwise rests on the ML-DSA context strings.

### D2. ML-DSA-87 for every online signer

The registry signs at ingest, at the §13.4 rewrite, and on every response, and every replica that serves one store holds the same key file. LMS and XMSS keep per-signature state that must never repeat. A shared key file and the documented repair path of restoring the key file from backup both reuse one-time keys. ML-DSA-87 is stateless, and Go 1.27 provides it in `crypto/mldsa` with no new dependency. LMS or XMSS is considered only for Podium's own release signing with an HSM that tracks state (T3.6).

ECDSA P-384 is not added to the registry-managed carriers as an interim algorithm. It would add a third algorithm to five verifiers, carry no context string, need one fixed signature encoding across Go, pyca, and WebCrypto, and make operators rotate twice. The consumers that cannot verify ML-DSA-87 are the TypeScript SDK on Node 22 and the Python SDK on cryptography earlier than 48, and both can upgrade. P-384 is used where stock tooling signs it: author attestation keys (T1.6) and a second signature on the release checksums (T1.10). The condition under which P-384 would be reconsidered for registry keys is a confirmed, cheap attack on Ed25519 before April 2027 that operators must answer before their SDK consumers can leave Node 22.

Measured on an Apple M3 Pro with Go 1.27.4, ML-DSA-87 signs in about 0.41 ms and verifies in about 0.15 ms. A base64 envelope grows from about 120 bytes to about 6.2 KB. A §7.6.2 batch of 100 entries grows by about 617 KB and costs about 47 ms of signing. The §6.5 cache grows by the same amount per record.

### D3. Delivery record version 4 and the key rotation

**Record version 4.** Version 4 uses the serialization and framing of version 3 under the tag `podium/delivery-record/4`, and its delivery envelope carries an ML-DSA-87 signature, with the context `podium/delivery/v1`, over the 48-byte `delivery_hash`. Version 3 keeps its 64-byte Ed25519 envelope, as 0.8.0 fixed it.

- **Serving rule.** A release-N registry serves every request the version its signing key selects, whatever version the request names or however it names it: version 3 for an Ed25519 key, as 0.8.0 serves to a request that names 3, and version 4 for an ML-DSA-87 key. Release N serves no version 2 (T2.5). Release-N consumers implement versions 3 and 4 and name 4.
- **Upgrade notice.** A 0.8.0 client that receives version 4 refuses it with `materialize.record_version_unsupported` and a message that tells the user to update the client, under every verification policy, before it reads any other member. The built-in client minimums do not change with the signing key. An operator who wants 0.8.0 clients refused on every request, including requests that carry no record, sets `PODIUM_CLIENT_MIN_VERSIONS` in the restart of rotation step 4.
- **0.7.0 clients.** A 0.7.0 CLI or SDK reads no record version and would report a version 3 or 4 record as `materialize.content_hash_mismatch`, so release N sets the built-in `cli` and `sdk` minimums to 0.8.0 as fixed release values and stops serving version 2 (T2.5). The floor identifies a client by its name and version, so a 0.7.0 SDK that sends a program-set client name, or no version, passes it and reports `materialize.content_hash_mismatch`; the upgrade notes say so. The floor admits a reported version whose release part is 0.0.0, under every built-in and operator minimum, because only a source tree reports one (`0.0.0-dev` from the TypeScript `package.json`; a Python tree without version metadata sends no version, which the floor already admits) and the floor already admits a version that does not parse. A 0.7.0 SDK run from a source tree passes the floor in the same way and reports `materialize.content_hash_mismatch`. The 0.8.0 promise that a release which stops serving a record version raises the built-in minimum of each client that receives it, and the statements and record-version tests that send some requests to version 2, appear in spec §4.7.10, §7.2, §7.2.3, and §11; the spec-only commit rewords them, and the T1.4 pull request rewords `docs/reference/http-api.md` and the 0.8.0 upgrade notes, to cover the other answer a registry gives: a later version that the client refuses with the upgrade notice.
- **Signing off.** A registry with `PODIUM_SIGN=none` serves version 3 with no delivery signature, as 0.8.0 does.
- **Version 3 rules.** Every rule that 0.8.0 states for version 3 applies to version 4: the layer binding, the request binding, the attestation members, and the lock floor. The code tests version 3 by equality in many places, and two of them (`pkg/attest/request.go:184` and the TypeScript SDK's record-version read) would skip the layer binding for version 4. Tests in Go, Python, and TypeScript refuse a version 4 record with a substituted layer.
- **Verification.** A consumer verifies a version 4 envelope only with the ML-DSA-87 keys of its set and a version 3 envelope only with the Ed25519 keys.
- **Lock floor.** The lock floor stays 3. A run that writes an artifact from a version 4 record records `delivery_record: 3`, so a committed lock stays usable by teammates on 0.8.0. A floor of 4 would refuse every 0.8.0 `podium sync` that reads the lock.
- **Downgrade.** After the rotation the registry holds no Ed25519 signing key, so a party that rewrites the request to name 3 still receives version 4. A consumer that still trusts the Ed25519 key accepts a version 3 record that an attacker who can forge Ed25519 produced. Each consumer therefore removes the Ed25519 key as soon as every replica signs under the new key (step 6 below). Under `default` `podium-mcp` warns in its posture table while its key set holds both an Ed25519 and an ML-DSA-87 key, and `cnsa2` refuses the Ed25519 key unless `signing` is excepted. The consumer key set is the §4.7.10 consumer-side floor for version 4: a consumer without the Ed25519 key refuses version 3, and the spec-only commit states this in place of a floor setting.
- **Entity tag.** The entity tag covers the served record version, which 0.8.0 takes from the requested version (`pkg/registry/server/server.go:1247`), so a cached version 3 record does not revalidate with `304` against a registry that serves version 4.

**Rotation.** The switch from Ed25519 to ML-DSA-87 uses the rotation of §4.7.9 and the procedure in `docs/signing-and-attestation/registry/delivery-keys.md`, including its two rollouts across replicas.

1. Every registry replica and every consumer upgrades to release N, whatever its verification policy and including CI jobs and administrators' CLIs, because a 0.8.0 consumer refuses version 4 under every policy. A consumer that verifies deliveries runs on a runtime that provides ML-DSA-87: Node 24.15.0 or later for the TypeScript SDK, and cryptography 48 or later with OpenSSL 3.5 or later for the Python SDK. A consumer older than release N receives the upgrade notice from step 4 on.
2. The operator backs up the key file and the store.
3. The operator runs `podium admin signing-key rotate --algorithm ml-dsa-87`, with `--staged-out` across replicas. The Ed25519 key moves to a `verify:` line, so stored-row admission keeps admitting rows it signed. Every consumer adds the printed key set.
4. Every replica restarts with the rotated file and signs under the ML-DSA-87 key, and serves version 4.
5. `sign-stored-rows` re-signs every stored row under the ML-DSA-87 key, over the row's `content_digest` (D4).
6. Each consumer removes the Ed25519 key once step 4 has completed on every replica. This does not wait for step 5, because consumers verify only delivery signatures. A cached version 3 record that no longer verifies is a cache miss and is refetched. A consumer in `offline-only` mode first empties its content cache or loads every cached artifact once.
7. Once `sign-stored-rows` reports no row signed under the Ed25519 `key_id`, the operator deletes the Ed25519 `verify:` line from the registry key file and restarts the registry.

An attacker who can forge signatures under the retired Ed25519 key can present them to any consumer that still trusts it, and to stored-row admission while the `verify:` line remains. That holds whether the forgery comes from a quantum computer or from a classical key recovery, and a recovered key forges records for any time. The steps between 3 and 7 are kept short. Rotation is offered and never forced at a `default` start: a release cannot both load the staged key file of a multi-replica rotation and refuse Ed25519 signing, and a Helm install holds its key file in a read-only Secret. Under `default` the registry logs a startup warning that names an Ed25519 signing key and links the procedure *(curve report)*.

From step 3, which rewrites the registry key file and gives consumers the new key, a rollback below release N needs the reverse rotation or the backup of step 2 (see [Rolling back](#rolling-back)).

### D4. Digests

- **Integrity digests move to SHA-384.** An integrity digest is one that a verifier compares against bytes it received, or that a signature or pin covers. These are the delivery hash and the resource digests of the delivery record (shipped in 0.8.0), the content digest, the package and layer digests that attestation subjects name, the lock `package_digest`, the audit chain, and the `sign-stored-rows` plan digest. From release N each uses SHA-384 by default, except where an existing deployment's audit chain or an external format holds SHA-256 (the rules below). The erasure tombstone, a one-way pseudonym, also moves to SHA-384.
- **Stored-row signatures follow the key.** The message of a stored-row signature, and of a registry-managed `podium sign <artifact>` signature, is `content_digest` when the key is ML-DSA-87 and `content_hash` when the key is Ed25519. Admission recomputes `content_hash` and `content_digest` from one serialization pass, as 0.8.0 does, and verifies each trusted key over the digest its algorithm names. No signature is accepted over a weaker digest than its key implies. `podium verify <artifact> --signature` applies the same rule. The `--content-hash` forms of `podium sign` and `podium verify` sign and verify the value they are given under the artifact context, for either key type, apart from the Ed25519 `sha384:` refusal of D1; no Podium path stores an envelope that these commands make, so admission never sees one. Under `cnsa2` a `sha256:` value given to either command needs the `content-pin` exception. The `sign-stored-rows` planner, which today verifies a stored envelope before it reads the row's bodies (`internal/serverboot/rehash.go:299`), reads the bodies first for a row whose envelope names an ML-DSA-87 key, because that signature covers `content_digest`. ML-DSA-87 stored rows therefore arrive at rotation step 5 in release N, and no release rewrites stored values for SHA-384. The keyless mode of `podium sign` keeps `content_hash`, because a Sigstore keyless bundle signs with SHA-256.
- **`sha384:` content pins.** A `sha384:` content pin selects, among the same candidate versions as a `sha256:` pin (the versions of the named ID in the serving layer, or in the layer a qualified read names, §4.7.6), the version whose `content_digest`, computed from bytes that passed admission, matches. A candidate that fails admission during the search is skipped and logged. When no candidate matches and one or more candidates failed admission, the pin is refused with the admission error of the most recently ingested failing candidate rather than reported as not found, so a tampered version stays visible without one bad version blocking a good match. The registry may keep a bounded in-process cache from `content_hash` to `content_digest`, which is an implementation choice outside the spec; the mapping cannot go stale, because both values are digests of the same bytes, and no schema change is needed. The consumer checks the pin against the `content_digest` it receives, so no registry-side value is a trust input. A `sha256:` content pin keeps selecting by `content_hash`, and `cnsa2` refuses it unless `content-pin` is excepted.
- **The plan digest.** The `--plan-digest` of `sign-stored-rows` pins the reviewed plan that decides which rows the registry key signs. From release N the dry run prints `sha384:` under the tag `podium/sign-stored-rows-plan/3` (0.8.0 uses `/2` for the SHA-256 form), framing each row's `content_digest` where the key is ML-DSA-87 and an empty value otherwise, so every row frames the same number of values, and the run accepts only that form. A plan digest from a 0.8.0 dry run is refused with a message that says to run the dry run again, and the chart's `planDigest` value text and its test name the new form.
- **Identifiers stay SHA-256.** `content_hash` outside its pin role, object-store keys, `key_id`, the key-based signer identifier, attestation bundle file names, cache and revision-mark scopes, ETags and attestation fingerprints, the lock `file_hash`, the attestation policy key, the trusted root digest, the MCP server's record and cache names, session pins, option B's SHA-256-derived vector IDs, and option B's truncated entity-tag fingerprint serve to name, deduplicate, or detect local edits. The hashed `known_hosts` entries that go-git's host-key check reads use HMAC-SHA1 in the OpenSSH format and are identifiers of the same kind. The lock is writable by the party it protects against, and its `file_hash` only guards stale-file cleanup. Keeping `content_hash` at SHA-256 keeps `@sha256:` pins resolving and leaves object storage untouched.
- **The lock `package_digest`.** §7.5.3 defines the lock `package_digest` as a digest that an accepted subject lists. From release N sync records the `/2` digest, computed from the SHA-384 resource digests, when the accepted subject lists it, and the `/1` digest otherwise, as for bundles from the generated GitHub workflow and from keyless and P-256 signers, which list only `/1`. A filesystem-source sync and a server-source sync of the same release apply the same rule, so the §11 equivalence holds (T1.20). `LockVersion` stays 2, because the value's prefix (`sha256:` or `sha384:`) distinguishes `/1` from `/2`. The value is recorded and not compared on read: a 0.8.0 sync keeps a `/2` value for an entry it does not re-check and writes `/1` for one it does, so a committed lock changes digests when team members on 0.8.0 and release N sync it.
- **The erasure tombstone.** Every tombstone written from release N is `redacted-<sha384(user_id + salt)>`, in audit records of either schema version and in the change-event log, so one erasure gives a user one value that SIEM consumers can correlate. The v1 schema does not constrain the tombstone's form. Tombstones written before release N keep their SHA-256 form.
- **Verification rule.** A verifier accepts `sha256:` and `sha384:` on read for values the registry cannot rewrite: committed attestation bundles, committed lock files, audit history, and anchors. When a value lists several digests, as an in-toto subject does, every digest the verifier recognizes must match. A subject without a well-formed `sha256` member matches no artifact, as on `main`, which keeps the §7.3.5 hidden-version filter exact. Under `cnsa2`, every subject of a bundle accepted under an ML-DSA-87 signer, or a P-384 signer at `attestation:cnsa1`, must also carry `sha384`. A bundle accepted under a keyless, certificate, or P-256 key-based signer is admitted only when `attestation` is excepted, and may carry `sha256` alone, because its ECDSA P-256 signature over SHA-256 adds nothing that a `sha384` subject would strengthen. `podium attest --format checksums` stays SHA-256 for that reason. Checking an extra digest never admits more.
- **Audit links** follow the schema version of their record (T2.4): `audit-event.v1` records carry 64-digit SHA-256 links and `audit-event.v2` records carry 96-digit SHA-384 links. A verifier checks each link under its record's version, treating a record without `schema_version` as v1, and checks the length of its `prev_hash` against that version: 64 digits for v1, and 96, or 64 when it names a v1 record, for v2. A v1 record whose `prev_hash` has 96 digits, which a 0.8.0 writer appends after a v2 record in a shared file, is reported as a version regression, distinct from a broken link: the record's own hash and link are still checked, verification continues past it so later tampering is still detected, and a broken link elsewhere in the file takes precedence in the result. The registry records one `audit.version_regressed` event per regressing record, keyed by that record's hash, and the periodic verification (`PODIUM_AUDIT_VERIFY_INTERVAL_SECONDS`) skips a regression whose event the file already holds, so a restart does not re-append it; the event takes the retention class of the other audit-integrity events; the remedy is to point the destination at a new file. A file whose only finding is a version regression verifies with a warning: the periodic verification appends no `audit.gap_detected` event for it. A test pins each of these, and another runs `sign-stored-rows` on a fresh store, starts the registry, and expects v2. A shared file that interleaves several writers' chains verifies. A registry's version is set per deployment and only rises, so an existing deployment keeps v1 until its operator moves it, as with existing keys, and a later release makes v2 the default for every deployment (T2.4).
- **Audit schema version** (T2.4). A registry's audit version comes from a marker, `audit-schema-2`, in the deployment-marker table that holds `identity-verified`, whose name 0.8.0 ignores: the marker present means 2, absent means 1. Every command that opens the store decides the version before it writes anything and before the audit stream opens: a store with no manifest row and no record in its data-migration table (0.5.0 to 0.7.0 record `content-hash-framing` even on an empty store, and 0.8.0 and later record a `rollback-floor/` record at every start; an empty store from before 0.5.0 is treated as new) is new. The marker is written in the same transaction as the first `rollback-floor/` record that any command writes, whether that record comes from the `MigrateKeys` transaction of a start or `layer-keys migrate`, or from the floor write of a `sign-stored-rows` run, so a `sign-stored-rows` or `layer-keys migrate` run before the first start does not make a new store look upgraded. A new deployment is therefore v2 and an upgraded one, even with no artifacts, stays v1. Replicas that start together on an empty store each decide v2 and record the same marker, and one that opens after the first floor record sees the marker. A store that does not persist across restarts counts as new at every start. `PODIUM_AUDIT_SCHEMA=2`, which joins the §13.12 white-space class and takes no other value, and the `cnsa2` profile also record the marker, so removing the setting later keeps v2. A 0.9.0 `podium admin retention` or `podium admin erase` run with `PODIUM_AUDIT_SCHEMA=2` or `cnsa2` rewrites the file it names as v2, which raises a registry that writes that file in the same way; the documentation tells operators to run these commands with the registry's own settings. A registry raised to v2 by its file records the marker when it next appends; a `podium-mcp` set to v2 on a file it shares with a registry, such as `~/.podium/audit.log`, therefore moves that registry, its streams included, to v2 permanently, which the documentation states. The marker is not removed by a rollback; a restore of a store backup taken before it was recorded returns the registry to v1, and its files stay v2 through the raise rule. `podium admin migrate-to-standard` sets or clears the target's marker to match the source, as it does for the layer-order record, and `sign-stored-rows`, which opens the audit stream before the store, opens the store first in release N so it applies the same decision. `podium-mcp` has no store: it writes v2 when `PODIUM_AUDIT_SCHEMA=2` or `cnsa2` is set, or when its first record chains from a v2 record in its file, and v1 otherwise, so its streams and new files keep v1 at upgrade, and a `podium-mcp` whose destinations name no file returns to v1 when its setting is removed; it reports its v1 chain in its posture row without a warning. A writer appending to a file raises its version to that of the record it chains from. A retention or erasure rewrite re-chains every kept record under the file's highest version, or v2 when `cnsa2` or `PODIUM_AUDIT_SCHEMA=2` is set, and sets the records' `schema_version` to it; `schema_version` is part of the hashed body, so the rewrite changes those records and records the superseded head as every rewrite does. Records written under v2 use `audit-event.v2.schema.json`; its `hash` is a 96-digit SHA-384 value, and its `prev_hash` has 96 digits, or 64 when it names a v1 record or a record without `schema_version`. A 0.8.0 process that writes a v2 file appends v1 records after v2 records, and a 0.8.0 `podium admin retention` or `podium admin erase`, with `--local` or with `--audit-path` naming the file, rewrites v2 records with SHA-256; this arises on a machine where a 0.8.0 `podium-mcp` with `PODIUM_AUDIT_SINK=default`, or a 0.8.0 `podium` CLI, writes the `~/.podium/audit.log` of a new registry, and the upgrade notes tell such machines to upgrade every Podium binary together. The anchor key signs the 48-byte head of a v2 chain, so an unrotated Ed25519 anchor key signs 48-byte heads. The changelog announces the v2 schema to external chain verifiers, SIEM rules that recompute `prev_hash`, and receivers that validate against the published schema. **A later release makes v2 the default for every deployment and every `podium-mcp`** (an open decision in [`decisions.md`](decisions.md)), announced one release ahead with a **Required:** upgrade-notes item for receivers; until then a registry's posture warns while it writes v1.
- SHA-256 is not practically broken by quantum computers or by any reported classical attack. Grover's algorithm reduces preimage resistance to about 2^128, and the theoretical quantum collision bound of about 2^85 is impractical. The digest changes are a compliance and margin requirement, and they rank below the signature changes.

### D5. One outbound policy package, enforced at the connection under `cnsa2`

A single policy package builds Podium's own outbound HTTP clients, `tls.Config` values, dialers, SMTP clients, and SSH client configurations. Under `cnsa2` it also supplies the transports of third-party libraries.

- **Under `default`.** The package returns the client each surface uses today, and third-party libraries keep their own clients: minio-go, the AWS IAM credentials client, `otlptracehttp`, go-git, lib/pq, and the Sigstore and TUF fetchers are constructed as they are today. No `default` behavior changes, so no reproduction of library settings is needed.
- **Under `cnsa2`.** The package starts from each library's own transport where the library exports one (`minio.DefaultTransport`) and sets its TLS configuration. It passes the client to minio-go through `Options.Transport`, to the IAM credentials client, to `otlptracehttp` through `WithHTTPClient`, reading `OTEL_EXPORTER_OTLP[_TRACES]_CERTIFICATE`, `_CLIENT_CERTIFICATE`, `_CLIENT_KEY`, and `_TIMEOUT` into that client because a passed client makes the exporter ignore them, to the `otelhttp` wrapper, to go-git through `client.InstallProtocol` for `http` and `https` in every binary that links `pkg/layer/source`, to lib/pq through a registered configuration for the metadata store and pgvector, and to the Sigstore and TUF fetchers.
- **One transport per surface.** The package returns one transport, with its own idle pool and TLS session cache, per surface and exception level, fixed at construction. No transport serves two surfaces, because `VerifyConnection` runs once per handshake and a reused connection carries the decision of the surface that opened it. A link whose origin equals the configured registry origin belongs to `registry-client`. A runtime test excepts one surface, leaves a second surface on the same host unexcepted, and asserts the refusal after the first has connected.
- **Static check.** A test fails when a non-test file outside the policy package constructs an `http.Client`, an `http.Transport`, a `tls.Config`, an `ssh.ClientConfig`, or a `net.Dialer`; uses `http.DefaultClient`, `http.DefaultTransport`, or the package-level `http.Get`, `http.Post`, `http.Head`, and `http.PostForm`; or calls `tls.Dial`, `tls.DialWithDialer`, `tls.Client`, `net.Dial`, `net.DialTimeout`, `ssh.Dial`, `ssh.NewClientConn`, `smtp.SendMail`, `smtp.Dial`, `smtp.NewClient`, `sql.Open` with the `postgres` driver, or `pq.NewConnector`.
- **Runtime check.** A `cnsa2` integration test drives each outbound surface against a TLS 1.2-only server and an X25519-only server, and asserts each refusal. A static test cannot see inside libraries, so this test is what shows the policy holds.
- **TLS under `cnsa2`.** The policy offers TLS 1.3 with `SecP384r1MLKEM1024` and `MLKEM1024`. Its `VerifyConnection` callback checks the negotiated version, group, and cipher suite, the leaf key algorithm whenever the peer presents a certificate, and, when the connection verifies the chain, the key algorithm and the signature algorithm of every certificate authority in it, so a P-256 certificate authority that signs with SHA-384 is refused at `:cnsa1`. The checks run in `VerifyConnection` because a library that clones the configuration can overwrite `MinVersion` and `MaxVersion`, as lib/pq does.
- **Postgres under `cnsa2`.** The policy resolves the connection with `pq.NewConfig`, which applies the DSN, the environment, and the service file (`service=`, `PGSERVICE`, and `PGSERVICEFILE`), sets the resolved configuration's `SSLMode` to the registered name, and opens with `pq.NewConnectorConfig`. It reproduces `require`, `verify-ca`, or `verify-full`, because lib/pq performs no verification of its own for a registered configuration. A verifying mode with `sslsni=0` is refused, because the clone then carries no host name to check. lib/pq's fallback modes (`prefer` and `allow`) cannot carry the CNSA configuration, so they need bare `postgres`. `sslmode=disable` uses no TLS. A regression test supplies the password through `PGSERVICEFILE`.
- **Leaf keys.** `VerifyConnection` cannot see the TLS 1.3 handshake signature scheme. TLS 1.3 binds the scheme to an ML-DSA-87 or ECDSA P-384 key, but an RSA key may sign the handshake with SHA-256. Under `cnsa2` the policy accepts ML-DSA-87 leaf keys, accepts P-384 leaf keys at the `:cnsa1` level, and accepts RSA leaf keys only when the surface is fully excepted.
- **SSH.** No library or forge offers an ML-KEM-1024 key exchange, so Git over SSH needs bare `git-transport` under `cnsa2`. The policy keeps the `golang.org/x/crypto/ssh` defaults under both profiles. Key exchange with the public forges is the hybrid `mlkem768x25519-sha256`, so the exposed part under the curve report is host-key authentication: x/crypto prefers an `ecdsa-sha2-nistp256` host key when `known_hosts` lists several. The documentation recommends pinning `known_hosts` to a forge's RSA host key, or a P-384 key on a self-hosted server.
- **Connections without TLS.** The profile constrains the cryptography that a connection uses. It does not require a connection to use TLS: a plain-HTTP URL, a `git://` remote, `sslmode=disable`, and an SMTP server that offers no STARTTLS work as configured under both profiles, and the posture reports them as *no cryptography*. Where a connection uses TLS, the CNSA checks apply.
- **Inbound.** Podium terminates no inbound TLS, so it cannot observe the front end that does. The profile leaves binds, the §13.10 bind guards, and the `/metrics` rules unchanged, and the posture reports the inbound path as outside Podium, with T1.11 as the reference front-end configuration. The commands that the §7.8 workflow runner executes through `sh -c` are reported outside Podium in the same way.
- **Client certificates.** Under `cnsa2` startup refuses a TLS client certificate whose key is not ML-DSA-87, or P-384 at the `:cnsa1` level, unless its surface is excepted. This covers `PODIUM_AUDIT_TLS_CERT_FILE`, the effective Postgres client certificate from `pq.NewConfig`, and the OTLP client certificate.
- **Transport construction.** The policy's `TLSClientConfig` carries the same `VerifyConnection` for direct TLS and for TLS tunnelled through a proxy, and the transport keeps its handshake timeout and HTTP/2 negotiation.
- **Groups under `default`.** Podium's own Go clients keep Go's default group list, which advertises `X25519MLKEM768`, `SecP256r1MLKEM768`, `SecP384r1MLKEM1024`, `X25519`, P-256, P-384, and P-521 and sends key shares for `X25519MLKEM768` and `X25519`. A server selects the CNSA hybrid group `SecP384r1MLKEM1024` from a Podium client when it ranks that group in a tier of its own, above the groups the client sent shares for (in OpenSSL 3.5 or later, `-groups SecP384r1MLKEM1024/X25519MLKEM768:X25519`), at the cost of one HelloRetryRequest; a server that lists the group first within one tier picks a group the client already sent a share for. It selects AES-256-GCM when it also sets server cipher preference. The policy package never removes `SecP384r1MLKEM1024` from the list, and a test asserts that a `default` client negotiates it against a server that accepts only that group. T1.11 documents the server configuration. Under `cnsa2` the policy offers only `SecP384r1MLKEM1024` and `MLKEM1024`, and on a surface excepted at `:cnsa1` it also offers P-384, so a peer that negotiates only P-384 connects. The SDKs use their runtime's group list: Node 22.22, 24.15, and 26 and Python on OpenSSL 3.5 or later offer `X25519MLKEM768` by default, and the documentation gives one `OPENSSL_CONF` file, with `nodejs_conf` and `openssl_conf` sections setting `Groups = DEFAULT:SecP384r1MLKEM1024`, that makes Node and Python processes offer `SecP384r1MLKEM1024` (tested on Node 22.22.0 and Python 3.14.5; T1.11).
- **Cipher suites.** Go cannot restrict TLS 1.3 cipher suites, and a Go client always offers AES-128-GCM first. A peer configured to select only AES-256-GCM (for example OpenSSL 3.5 or later with `-ciphersuites TLS_AES_256_GCM_SHA384`) negotiates AES-256-GCM with a Go client. A Go-based TLS 1.3 server selects AES-128-GCM whenever it is offered, so MinIO, the OpenTelemetry Collector, Caddy, Traefik, and a native Podium listener cannot serve a CNSA session. These peers need an OpenSSL front end or a named exception.
- `smtp.SendMail` accepts no `tls.Config`, so notifications move to `smtp.NewClient` with `StartTLS`, which stays opportunistic by default under both profiles and uses the CNSA configuration under `cnsa2` when the server offers STARTTLS. `PODIUM_NOTIFICATION_SMTP_TLS=required` (T1.16) refuses to send when the server does not offer STARTTLS.

### D6. Exception to the pre-1.0 compatibility rule

`.claude/rules/code-best-practices.md` forbids compatibility shims and dual code paths before 1.0. These paths need a written exception, because they cover data or peers that Podium cannot rewrite or upgrade. The spec change records the exception, and the rule file gains a link to it.

| Dual path | Removal condition |
|:--|:--|
| SHA-256 and SHA-384 forms side by side: verifiers accept both digest tags, `podium attest` writes `/1` and `/2` subject digests, content pins take both tags, and webhook deliveries carry both signature headers | Podium drops SHA-256 integrity digests (an open decision in [`decisions.md`](decisions.md)), announced in the changelog |
| Delivery record versions 3 and 4, chosen by the registry's signing key | Podium retires Ed25519 delivery keys (an open decision in [`decisions.md`](decisions.md)) |
| Audit schema versions 1 and 2, chosen per deployment | The later release that makes v2 the default for every deployment; v1 verification stays while a file holds v1 records |

The stored-row digest chosen by the key is permanent agility and needs no exception.

### D7. Sigstore formats and time sources

The Sigstore project builds its post-quantum support as a separate stack with Bundle v2, whose paths accept only ML-DSA. Its cosign plan rejects ML-DSA in the current bundle format. Released tools behave differently today: cosign v3.1.6, sigstore-go v1.4.1, and `@sigstore/verify` 4.1.4 verify an ML-DSA-87 signature in a key-signed v0.3 bundle with the empty context. Podium accepts ML-DSA-87 key-signed v0.3 bundles and helps authors assemble them from a signature made outside Podium (T1.6), because Podium's own verifiers carry the trust decision, and adds Bundle v2 when sigstore-go releases its managed-key verifier with ML-DSA-87 (T3.5).

The verified time of a certificate signer's bundle decides whether its short-lived P-256 leaf was valid. On the GitHub instance and in §4.7.9 keyless `podium sign`, the time comes from an RFC 3161 timestamp under a P-384 timestamp authority, so a recovered P-256 leaf key gains an attacker nothing after the leaf expires. On the public-good instance, §4.7.11 also accepts the integrated time of a Rekor v1 signed entry timestamp, which the Rekor v1 P-256 key alone vouches for, with no end to its validity. If that one key were recovered, every past public-good leaf would become reusable. T1.18 adds an instance option that refuses a signed entry timestamp as a verified time.

### Profile model

#### Enforced for every deployment

- A verifier selects the signature algorithm from the trusted key (D1), and a delivery record's version selects its envelope (D3).
- Identity-provider and runtime keys meet a minimum: RSA keys of at least 2048 bits, and ECDSA keys whose curve matches the JWS algorithm. golang-jwt checks only the signature length, so an `ES384` token signed with a P-256 key passes without this check. A JWKS key below the minimum is skipped and logged, as unsupported keys are today. An entry below the minimum in the runtime keys file refuses startup with `config.runtime_keys_unavailable` and a message that names the entry and the remedy.
- Podium's own outbound clients are built by the policy package (D5).
- Inbound webhook signatures stay HMAC-SHA256 with no SHA-1 form, as today.
- The registry and `podium-mcp` log the posture table at startup (T1.17).

#### The posture table

The posture table lists each surface with one state and the effective setting as text, for example `postgres: excepted, sslmode=require`. Under `default` every surface that uses cryptography is reported by its algorithms. Under `cnsa2` the states are:

- *cnsa2*: CNSA 2.0 cryptography.
- *excepted:cnsa1*: CNSA 1.0 cryptography under a `:cnsa1` exception.
- *excepted*: other cryptography under a bare exception.
- *by protocol*: a hash that the peer's protocol fixes, from the closed list below.
- *no cryptography*: no TLS by the deployer's configuration, a registry with signing off (`PODIUM_SIGN=none`), an outbound receiver with no secret, or a consumer verification policy of `never`.
- *unanchored*: an audit chain with no anchor signer, reported with its link algorithm.

Under both profiles, a row names each configured use of a 256-bit elliptic curve: an Ed25519 registry or anchor key, a consumer key set that still holds an Ed25519 key beside an ML-DSA-87 key, a P-256 key-based signer in a registry or consumer trust policy, an `ES256` or `EdDSA` runtime key, and a P-256 or Ed25519 TLS client certificate key. The registry and `podium-mcp` log the table at startup; CLI commands and the SDKs log no table. A row also names an audit chain that is still v1. Under `default` these rows are warnings and refuse nothing, except that `podium-mcp` reports its own v1 chain without a warning. A startup-decided exception that covers no violation is marked in its row. The table reflects configuration at startup. Run-time observations go to the log: a JWKS key that is `ES256` or `EdDSA` logs a warning the first time its key ID is fetched, an SSH user key from an agent that is Ed25519 or P-256 logs a warning at its first use, a bundle whose only verified time is a signed entry timestamp logs a line once per signer and instance, a refresh of a Sigstore trusted root that changes its set of CA, timestamp-authority, or log keys logs a notice, and run-time refusals are logged as today.

#### The `cnsa2` profile

The profile has two settings, each with a §13.12 entry.

- `PODIUM_CRYPTO_PROFILE` takes `default` or `cnsa2`, with `default` as the default. Under `cnsa2` a key that the registry generates on first start is ML-DSA-87, as it is under `default` from release N. The variable joins the §13.12 class of variables that a white-space value would relax. Every process, including the MCP server and both SDKs, refuses to start or construct on an empty or white-space value instead of treating it as unset, which is an explicit exception to the consumer convention of §4.7.9.
- `PODIUM_CRYPTO_EXCEPTIONS` takes a comma-separated list of entries, each a surface name from the posture table, bare or with `:cnsa1` where the surface allows it. An unknown name refuses the start of a Go process with a message that lists the valid names, and a name that a later release retires produces a warning in the release that retires it.

| Surface | Covers | Decided | Levels |
|:--|:--|:--|:--|
| `signing` | Registry, delivery, and anchor keys that are not ML-DSA-87 | startup | bare |
| `content-pin` | `sha256:` content pins in requests and artifact references, and `sha256:` values given to registry-managed `podium sign` and `podium verify --content-hash` (keyless signing falls under `attestation`) | per request | bare |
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

A bare entry admits the `default` policy on that surface. A `:cnsa1` entry admits, on a TLS surface, TLS 1.3 with AES-256-GCM, a P-384-based or ML-KEM-1024-based group, and a P-384 or ML-DSA-87 leaf key, and RSA of at least 3072 bits for JWS and certificate-chain signatures only. On `attestation` it admits P-384 key-based signers. It never admits SHA-256, MD5, HMAC-SHA256, TLS 1.2, or a 256-bit curve. The list has no effect under `default`. The SDKs use the names of their surfaces (`registry-client`, `identity`, `sigstore`, `objectstore`, `attestation`, `signing`, and `content-pin`) and ignore entries they do not use, including names they do not know. An SDK accepts only bare entries for its TLS surfaces and refuses a `:cnsa1` entry on one with a named error, because it has no CNSA 1.0 transport; `attestation:cnsa1` is accepted. On `webhooks`, only a bare entry keeps the SHA-256 header.

**Hashes fixed by a protocol.** These primitives have no CNSA form, the peer's protocol fixes them, and the posture reports them as *by protocol* under their surface with no exception entry. The list is closed and fixed in the spec; adding to it is a spec change.

| Primitive | Surface | Why it stays |
|:--|:--|:--|
| SigV4 request signing (HMAC-SHA256) | `objectstore` | Every S3-compatible request and presigned URL is signed with it |
| Postgres password authentication as the server selects it: SCRAM-SHA-256, MD5, or cleartext | `postgres` | lib/pq answers the method the server requests and has no option to refuse one. The documentation tells `cnsa2` operators to set `password_encryption = scram-sha-256` with `scram-sha-256` lines in `pg_hba.conf`, or to authenticate with a client certificate. |
| PKCE `S256` | `identity` | RFC 7636 fixes it |
| Git SHA-1 object IDs | `git-transport` | Repositories use SHA-1 and go-git v5 reads SHA-1 only. go-git links collision detection (`sha1cd`), and attestation layer and package digests carry content integrity where a policy requires attestation. |
| Inbound forge webhook HMAC-SHA256 | the webhook receiver | GitHub and Bitbucket sign with it. GitLab sends a shared token, which involves no hash. |

**Evaluation.** Under `cnsa2` the profile is evaluated at two points:

- **At startup**, for the process's own configuration: the profile settings, the signing, verification, and anchor key files, the runtime keys file, the configured attestation signers, layers declared in `registry.yaml`, the Postgres `sslmode` and client certificate, and the other client certificates. A violation that is not excepted refuses startup with a new §6.10 code, `config.crypto_profile_violation`, which lists every violation at once. Startup lists stored registrations that will be refused at use, such as a layer whose trust policy names a P-256 key-based signer, and does not refuse on them, as the tenant trust floor reports invalid layers today.
- **At use**, for peer-dependent and request-dependent surfaces: the TLS checks of D5, a consumer's checks of the delivery record and signing key, content pins, and attestation bundles. A per-response refusal uses a new code, `materialize.crypto_profile_violation`, whose `details.surface` names the surface. A bundle refusal under `cnsa2` uses the attestation failure type, so the MCP server treats a cached record it refuses as a cache miss, as it treats signature and attestation failures today.

To enable `cnsa2`, an operator starts with the exceptions that the startup refusal lists plus the per-connection surfaces whose peers lack CNSA support, and then removes the startup-decided exceptions that the posture marks as not needed. A per-connection exception is removed only after the peer is known to support CNSA 2.0, because its run-time refusal is the first signal of a mistake. `podium verify` and `podium attest check` print the algorithm of every key, leaf, and trust root they used.

Under `cnsa2`:

- A consumer's §4.7.9 verification policy is unchanged. When it verifies, it accepts only ML-DSA-87 keys and version 4 records. A policy of `never` is reported as *no cryptography*.
- The profile refuses non-ML-DSA-87 signing, verification, and anchor keys; the outbound TLS checks of D5; Postgres `sslmode=prefer` and `allow`; JWS algorithms other than `ML-DSA-87`, with `ES384`, `RS384`, and `RS512` over RSA of at least 3072 bits admitted at `identity:cnsa1`; `sha256:` content pins and `sha256:` values given to registry-managed `podium sign` or `podium verify --content-hash`, unless `content-pin` is excepted; and subjects without `sha384` in bundles accepted under an ML-DSA-87 or P-384 signer.
- The audit chain is v2: a `cnsa2` registry writes v2 and records the deployment's marker, which keeps it v2 after the profile is removed, and a `cnsa2` `podium-mcp` writes v2 (T2.4).
- Outbound webhooks and notifications send only the SHA-384 signature header (T1.9), unless `webhooks` has a bare exception, which keeps the SHA-256 header while receivers move. The operator moves every receiver to the SHA-384 header before removing that entry.
- Each process reads its own profile. The registry never pushes a profile to consumers, because consumer-side verification exists to protect consumers from the registry.
- The SDKs read `PODIUM_CRYPTO_PROFILE` for signature and digest checks. Both SDKs refuse construction for any configured TLS surface that is not excepted, and refuse each request whose URL, including a discovered identity endpoint, a presigned URL, and the target of a redirect, uses TLS on a surface that is not excepted, or that goes through an `https://` proxy on such a surface (T1.8). Under `cnsa2` the SDKs follow redirects themselves so they can check each hop: a redirect target keeps the surface of the request that received it, credentials and cookies are dropped on any change of origin or scheme, the method rules of the Fetch standard apply (a 303, and a 301 or 302 on POST, become GET; a 307 or 308 keeps the method and body), except that a redirect from `https` to `http` is refused and a cross-origin 307 or 308 for a request with a body is refused, so a body such as a device-flow `device_code` never leaves its origin; and a chain stops after 20 hops; a test pins each rule. Under `default` the SDKs keep their library's redirect handling. A caller-supplied fetch function (the TypeScript `fetcher`, the Python `opener`) can follow redirects without the SDK seeing each hop, so under `cnsa2` it is refused unless every surface it serves is excepted. Under `cnsa2` the Python SDK sends every request that has no caller-supplied `opener` through its own opener, so an opener installed with `urllib.request.install_opener` does not apply. The TypeScript SDK treats Node's environment-proxy mode as on when `NODE_USE_ENV_PROXY=1` is set or `--use-env-proxy` appears in `process.execArgv` or `NODE_OPTIONS`, and, while it is on, refuses `cnsa2` construction when any of `https_proxy`, `HTTPS_PROXY`, `http_proxy`, or `HTTP_PROXY` names an `https://` proxy, because a request of either scheme can then reach the proxy over TLS that the SDK cannot restrict. A global undici dispatcher cannot be told apart from one that a dependency installs, so the documentation states that a `cnsa2` process installs no global dispatcher that changes TLS or proxies, and the SDK does not check it. A plain-HTTP URL needs no exception. Per-connection CNSA TLS in the SDKs is T3.4. The SDKs change no process-wide TLS default.
- The Helm chart exposes the profile and omits the variable rather than rendering it empty. It refuses nothing on behalf of the profile. The bundled Postgres connects with a password over `sslmode=disable`, so it is reported as *no cryptography* with password authentication *by protocol*; the chart's plaintext service port is outside the profile.

### Work items

The work items carry the identifiers that [`steps.md`](steps.md) builds and that the rest of this file cites. A tier classifies an item by the [Classification](#classification); the step that builds it is in `steps.md`.

#### Tier 1

Every change in this tier is additive or refuses only an unsafe input, and every party it depends on can do it today.

| ID | Change | Spec |
|:--|:--|:--|
| T1.1 | **Outbound policy package** (D5), with one transport per surface, the static check, the third-party constructor list under `cnsa2`, `pq.NewConfig` resolution, and the `cnsa2` integration test. Under `default` it returns each surface's current client. Route Podium's own outbound clients through it: the audit destinations, the embedding providers, the vector stores (Pinecone, Qdrant, Weaviate), outbound webhooks, SMTP notifications, OIDC discovery and JWKS, the web UI code exchange, attestation bundle fetch and the GitHub API, URL probes at ingest, server-source sync, and the MCP server's and CLI's registry and presigned-URL clients. | §13.12 |
| T1.2 | **Identity keys.** Enforce the RSA minimum and the curve binding, and accept `ML-DSA-87` JWS for runtime keys and OIDC tokens: an `AKP` JWK with a required `alg`, a key whose parameter set is checked to be ML-DSA-87, and the empty context. The documentation and the help of `podium admin runtime register` recommend `ES384`, `RS256` with RSA of at least 2048 bits, or `ML-DSA-87` for runtime issuer keys *(curve report)*. | §6.3.2, §6.3.3 |
| T1.4 | **ML-DSA-87 verification and record version 4** (D1, D3). Every verifier (registry admission, MCP server, CLI, Python SDK, and TypeScript SDK) accepts ML-DSA-87 keys in the existing carriers, verifies version 4 delivery records, and verifies stored rows and anchors under the key's algorithm. The registry serves version 3 or 4 by its signing key. `podium admin signing-key generate` and `rotate` take `--algorithm`. `rotate` defaults to the algorithm of the key it replaces and warns when it writes an Ed25519 key. Anchors sign the 48 decoded bytes of a 96-digit chain head, or the 32 bytes of a 64-digit head, with the anchor context for an ML-DSA-87 key. The anchor key is replaced with `generate --algorithm ml-dsa-87` at a new path. The anchor shared-key refusal compares keys of any algorithm. When a configured delivery key or an attestation-policy signer is ML-DSA-87, an SDK checks at construction that its runtime provides ML-DSA-87 verification with context strings through the API it uses (WebCrypto in TypeScript). A runtime without it refuses construction with `config.signature_provider_unavailable` and a message that names the runtime requirement (Node 24.15.0 or 26, or cryptography 48 with OpenSSL 3.5) and does not suggest `never`. Every version 3 rule applies to version 4 (D3). The documentation maps the 0.8.0 messages "public key is 2592 bytes, want 32" and "private key is 32 bytes, want 64" to "upgrade this process", and states how auditors verify anchors and delivery signatures with OpenSSL 3.5 or later, including the context string and the seed-only key form. Add ML-DSA-87 and version 4 vectors to `test/vectors` and to the test harnesses. | §4.7.9, §4.7.10, §6.2, §6.5, §6.6, §7.2, §7.6.2, §7.6.3, §8.6, §13.12 |
| T1.5 | **SHA-384 acceptance.** Every verifier accepts `sha384:` wherever it accepts `sha256:` and applies the D4 verification rule. `podium sign --content-hash sha384:` refuses an Ed25519 key (D1), the `--content-hash` forms otherwise sign and verify the given value under either key type (D4), which `TestStandaloneCLI_SignAndVerifyWithTheGeneratedKey` keeps pinning under a generated ML-DSA-87 key, and `podium verify --content-hash` warns on a 0.8.0 Ed25519 envelope over a `sha384:` value; the refusal is a backward-incompatible change for a documented 0.8.0 invocation, announced with a **Required:** item. Stored-row and `podium sign <artifact>` signatures follow the key (D4). A served digest with an unknown tag or a malformed value is refused with `materialize.content_hash_mismatch`. The package and layer digest serializations `/2` are defined and computed, and `podium attest` writes the `/1` and `/2` digests into each in-toto subject. The `sign-stored-rows` plan digest moves to SHA-384 (D4). | §4.7.6, §4.7.9, §4.7.10, §4.7.11, §7.2, §7.3.5, §7.6.2, §8.6, §13.4 |
| T1.6 | **Key-based author signers.** Go, Python, and TypeScript verifiers accept ECDSA P-384 with SHA-384 and ML-DSA-87 with the empty context. The TypeScript SDK verifies key-signed DSSE in Podium code, because `@sigstore/verify` refuses P-384 with SHA-384. The documentation recommends P-384 through cosign as the immediate path for authors *(curve report)*. No Sigstore tool signs ML-DSA-87, so authors sign outside Podium: `podium attest --format statement --public-key <file>` writes, for each statement, the statement (always with its signed-time subject, and with `sha256` and `sha384` subject digests), the DSSE pre-authentication encoding in `<stem>.pae`, and for an ML-DSA-87 key the external μ in `<stem>.mu`, SHAKE256(SHAKE256(pk, 64) ‖ 0x00 ‖ 0x00 ‖ PAE, 64), where `<stem>` is the §7.3.5 statement file name `podium-statement-<n>`. The author signs `<stem>.pae` with the empty context using OpenSSL 3.5 or later, or `<stem>.mu` with a KMS in its external-μ mode. `podium attest import --statement <file> --signature <file> --public-key <file>`, with the pair repeatable and bundle operands allowed in the same run, reads the layer at `--root` and `--commit`, recomputes the PAE, re-derives the statement's subjects from the layer (the signed-time subject excepted) and refuses a mismatch, builds the key-signed v0.3 bundle (D7), and applies the existing `--public-key` acceptance check. Podium never reads an author's private key. The μ path is blind signing, so the documentation tells authors to run the statement step in the signing environment. An ML-DSA-87 signer in a trust policy makes an SDK on Node 22 or cryptography earlier than 48 refuse construction, so the procedure registers one only after every SDK consumer of the policy runs on a runtime that provides ML-DSA-87. The author procedure ends by deleting the P-256 signer from each trust policy once every registry and consumer that loads the policy runs release N, and announces each signer change to consumers whose `podium sync` targets set `pin_signers`. | §4.7.11, §7.3.5 |
| T1.8 | **The `cnsa2` profile**: `PODIUM_CRYPTO_PROFILE`, `PODIUM_CRYPTO_EXCEPTIONS` with its levels, the closed *by protocol* list, the evaluation at startup and at use, `config.crypto_profile_violation`, `materialize.crypto_profile_violation`, the exception-name rules, algorithm reporting in `podium verify` and `podium attest check`, the profile in `podium version`, the client-certificate check, the SDK refusal rule for both SDKs, with its redirect, proxy, caller-supplied fetch function, and process-wide transport rules, and a test per SDK that a non-excepted TLS URL learned at run time or reached by redirect is refused, and the Helm chart value. The profile covers the surfaces that exist in each release and grows as later items land. | §4.7.9, §6.10, §7.3.1, §7.6.3, §13.12, new §13.12 subsection |
| T1.9 | **SHA-384 webhook signatures.** Every outbound webhook and notification delivery adds a second header that carries `sha384=<hex>` under the same secret, beside the existing `X-Podium-Signature: sha256=<hex>`. Receivers that ignore it are unaffected. Under `cnsa2` the delivery omits the SHA-256 header unless `webhooks` has a bare exception. | §7.3.2, §13.12 |
| T1.10 | **Release signing.** Expected to be removed once GitHub offers a post-quantum alternative to its build provenance (decision 16 in [`decisions.md`](decisions.md)). Publish a `SHA384SUMS` file that covers the binaries, archives, and container image digests, with two detached signatures from KMS-held keys that the release workflow reaches through OIDC federation, so the tag-triggered workflow stays automatic: ML-DSA-87 with the empty context, and ECDSA P-384 for users with OpenSSL earlier than 3.5. The generated install workflow verifies the P-384 signature beside `gh attestation verify`. A container image stays addressed by its SHA-256 manifest digest. Publish both public keys in the repository and on the documentation site. | none |
| T1.11 | **Deployment documentation.** Document the `OPENSSL_CONF` file that makes Node and Python processes offer `SecP384r1MLKEM1024`, that Podium's own clients offer `SecP384r1MLKEM1024` under every profile and the server configuration that selects it and AES-256-GCM (the group in a tier of its own, and server cipher preference), and an OpenSSL 3.5 or later proxy restricted to `TLS_AES_256_GCM_SHA384`, `SecP384r1MLKEM1024`, and `MLKEM1024`, with an ML-DSA-87 or P-384 certificate, placed beside the registry so the plaintext hop stays inside the host or pod, and how to keep the bind guards in force when a proxy forwards remote traffic to a loopback bind. State that a Go-based proxy cannot meet CNSA 2.0, that a front end for `default` deployments offers `X25519MLKEM768` and `SecP384r1MLKEM1024` with a P-384 or RSA certificate, how `OPENSSL_CONF` restricts a Python process, how to pin `known_hosts` to a forge's RSA host key, and that short-lived credentials (GitHub App installation tokens) limit what a recorded classical TLS session to GitHub exposes *(curve report)*. | none |
| T1.16 | **Required STARTTLS for notification email.** `PODIUM_NOTIFICATION_SMTP_TLS` takes `opportunistic` (the default, today's behavior) or `required`, independent of the profile. With `required`, a notification is not sent when the server does not offer STARTTLS, and the failure is logged and counted as a delivery error. The variable joins the §13.12 white-space class. | §13.12 |
| T1.17 | **Posture under every profile** *(curve report)*. The registry and `podium-mcp` log the posture table of the profile model at startup, with its 256-bit elliptic-curve rows and its run-time log lines, under every profile. Under `default` nothing is refused. The registry's Ed25519 key warning links the rotation procedure. | §6.3.2, §7.3.1, §13.12 |
| T1.18 | **Sigstore time sources** (D7). An instance entry in `sigstore.instances` and in the consumer policy file takes `timestamp: required`, which refuses a signed entry timestamp as a verified time and requires an RFC 3161 timestamp, as §4.7.9 already does for keyless `podium sign`. The registry key `sigstore.public_good.timestamp` and the consumer policy member `public_good.timestamp` apply the same option to the built-in `public-good` instance, and act as a floor across policy sources, as the default mode does: a stricter source wins. An operator turns the option on only after every registry replica runs release N, because a 0.8.0 replica computes a different policy key and the two would re-evaluate each other's links. The default stays `optional`. The option joins the §4.7.11 policy key (`attestation_reeval.go`) only when it is `required`, so the upgrade changes no key, and turning it on re-evaluates stored links and stops serving those that relied on a signed entry timestamp alone. A consumer policy file committed with the option breaks the sync of teammates on 0.8.0, which refuse unknown members. Both SDKs implement it, because the policy file refuses unknown members and an SDK without the option would refuse the whole file. The documentation names `PODIUM_ATTESTATION_TRUSTED_ROOT_FILE` as the operator's measure against a compromise of the TUF root keys, with the cost of manual root updates, and `RELEASING.md` tells the reviewer of a `sigstoreroot` pull request to compare new keys with Sigstore's announcements. | §4.7.11, §13.12 |
| T1.19 | **`sha384:` content pins** (former T2.2, D4). The registry resolves `sha384:` pins by the rule of D4. Consumers apply the request binding to `sha384:` pins. Nothing changes until an author writes such a pin; an author writes one only after every consumer that loads the reference runs release N. | §4.7.6, §4.7.10, §7.2, §7.5.3 |
| T1.20 | **Lock `package_digest` under `/2` where the subject lists it** (revision 19's T2.3, D4). A 0.8.0 sync keeps or rewrites the value and refuses nothing. The §11 equivalence test runs under both forms. | §7.5.3, §11 |

#### Tier 2

Every change in this tier needs an ordered rollout that Podium documents, and Podium controls both ends unless the row says otherwise.

| ID | Change | Backward compatibility | Spec |
|:--|:--|:--|:--|
| T2.1 | **New keys default to ML-DSA-87** *(curve report)*. The release default of `generate` and of first-start generation becomes `ml-dsa-87` for the registry key and the anchor key. Existing key files keep their algorithm, and `rotate` keeps the algorithm of the key it replaces. A new registry whose consumers run a release older than N, or whose SDK consumers run Node 22 or cryptography earlier than 48, runs `podium admin signing-key generate --algorithm ed25519` for its registry key and anchor key before the first start. An SDK on the registry's host reads the registry key file by default, so the SDK READMEs and the quickstart state the runtime requirement of a default install. Ships in release N. Its ecosystem rating is `partial` until Node 22 reaches its end of life in April 2027. | wire for a new registry with older consumers or runtimes; each refusal names its cause | §4.7.9, §8.6, §13.10, §13.12 |
| T2.4 | **Audit schema version 2 for new deployments** (former T1.14). A new deployment's registry writes `audit-event.v2` records; an existing deployment and `podium-mcp` keep v1 until their operator sets `PODIUM_AUDIT_SCHEMA=2` or enables `cnsa2`. The mechanism is in D4. Ships in release N. | none for existing deployments; wire for external receivers of a new deployment or of an operator's switch, announced | §8.1, §8.4, §8.5, §8.6, §13.4, §13.12 |
| T2.5 | **Built-in `cli` and `sdk` minimums 0.8.0, and the end of record version 2** (D3). A release-N registry refuses a 0.7.0 `podium` CLI or SDK with `registry.client_version_unsupported` and an upgrade message, and serves every request the version its signing key selects (D3). Scripts and external verifiers that send no record header and read version 2 move to version 3 or 4. 0.7.0 clients move to 0.8.0 before their registry moves. The floor admits a reported version whose release part is 0.0.0 (D3). An operator minimum for `cli` or `sdk` below 0.8.0, in `PODIUM_CLIENT_MIN_VERSIONS` or the `client_min_versions` key of `registry.yaml`, refuses the start, as an operator minimum below a built-in one does today. The release test pins the new minimums, and the record-version tests, vectors, and end-to-end fixtures that expect version 2 change with this item. Ships in release N. | wire for 0.7.0 CLIs and SDKs, ordered, and for scripts and external verifiers that read version 2, announced; the refusal names its cause except for a 0.7.0 SDK with a program-set client name, no version, or a source tree | §4.7.10, §7.2, §7.2.3, §11 |

#### Tier 3

Every change in this tier depends on a party that supports the algorithm only partially. The `cnsa2` profile already enforces these surfaces (T1.8). The rows record what the operator can reach without an exception.

| ID | Surface | Constraint |
|:--|:--|:--|
| T3.1 | Outbound TLS under `cnsa2` | Self-hosted peers behind OpenSSL 3.5 or later comply. No public endpoint tested accepts `SecP384r1MLKEM1024`, and only Google accepts `MLKEM1024`. Go-based servers select AES-128-GCM. Entra negotiates P-384 with AES-256-GCM, so its TLS can meet `identity:cnsa1` if its leaf key is P-384 (unverified), but its RSA-2048 token keys cannot, so a deployment that uses Entra needs bare `identity`. |
| T3.2 | JWS under `cnsa2` | Self-hosted identity providers and runtime issuers that sign with ML-DSA-87 comply. Those that sign with ES384 or RSA of at least 3072 bits reach a CNSA 1.0 posture with `identity:cnsa1`. |
| T3.4 | SDK TLS per connection (former T1.21 for TypeScript) | Python restricts TLS 1.3 groups and suites only process-wide through `OPENSSL_CONF`, and per-context controls in Python 3.15 are unverified. Node restricts them per agent, but its TLS API does not expose the verified chain, and a check rebuilt from `getPeerCertificate()` fails under session resumption, under an issuer chain assembled by name, and through proxy tunnels (tested on Node 22.22). Until a runtime exposes the verified chain, a `cnsa2` SDK excepts its TLS surfaces. |
| T3.5 | Sigstore post-quantum bundles (D7) | Podium verifies Sigstore's new bundle format when sigstore-go releases its verifier. `cnsa2` accepts such a bundle only with ML-DSA-87, because cosign's first post-quantum mode signs with ML-DSA-44. The post-quantum public-good instance is targeted for mid-2027. |
| T3.6 | LMS release signing | Needs an HSM that tracks state, and user-side LMS verification tooling is sparse. ML-DSA-87 (T1.10) is allowed for software signing. |
| T3.7 | FIPS build variant | A build with `GOFIPS140=v1.26.0` runs `crypto/mldsa` under the in-process module. The CMVP-certified iteration ships from Go 1.27.5, which is unreleased. |

#### Tier 4: documented exceptions

These surfaces depend on parties that cannot produce or verify CNSA 2.0 algorithms. A `cnsa2` deployment that uses one names its surface in `PODIUM_CRYPTO_EXCEPTIONS`, except for the hashes on the closed *by protocol* list, which the posture reports without an entry. Release provenance and browser-facing TLS are outside the runtime posture.

| Surface | Constraint |
|:--|:--|
| Sigstore keyless signing and certificate-signer attestations on public-good and GitHub | P-256 leaves, P-256 CT log keys, a P-256 Rekor v1 key, an Ed25519 Rekor v2 key, and P-256 TUF metadata keys, until the post-quantum public-good instance exists. GitHub Actions public-repository provenance, as sampled, relies on a signed entry timestamp, so `timestamp: required` (T1.18) refuses it until the action adds an RFC 3161 timestamp. |
| Release provenance | GitHub artifact attestations, npm provenance, and PyPI attestations use Sigstore with classical keys. Homebrew and Scoop pin SHA-256. Container images are addressed by SHA-256 manifest and layer digests. Build inputs are pinned by `go.sum` SHA-256 hashes and the npm and PyPI lockfile digests. |
| SaaS identity-provider tokens | Every major provider signs RS256 with RSA-2048 keys. An ML-DSA-87 token also exceeds the 4 KB browser cookie limit. |
| Browser-facing TLS and Go-based TLS servers | Go selects AES-128-GCM when offered, and browsers do not offer `SecP384r1MLKEM1024` |
| SSH key exchange | No library or forge offers ML-KEM-1024. Key exchange with the forges is hybrid; host-key authentication is the exposed part. |
| Hashes fixed by a protocol | SigV4, Postgres password authentication, PKCE `S256`, Git SHA-1 object IDs, and inbound forge HMAC-SHA256, reported as *by protocol*. Rekor Merkle hashing is part of the excepted `attestation` surface. |

### Release sequencing

0. 0.8.0 shipped delivery record version 3 with SHA-384, record version negotiation, the digest tag rule, and the rollback floors.
1. The spec changes for D1, D3, D4, D5, the profile, Tier 1, and Tier 2 land as spec-only commits, and the implementation follows in pull requests against the committed spec, each with an adversarial review recorded in the pull request and a merge commit, as `.claude/rules/spec-driven-development.md` and `.claude/rules/merging-pull-requests.md` require. The change-proposal pipeline is not used.
2. Release N is 0.9.0, which also carries issue #345: consumers require record version 3 or later and `require_layer_verification` is removed. Release N stops serving version 2 and sets the built-in `cli` and `sdk` minimums to 0.8.0 (D3, T2.5), so 0.7.0 CLIs and SDKs move to 0.8.0 before their registry moves to 0.9.0. Release N ships Tier 1 and Tier 2.
   - Registries upgrade to 0.8.0 or later before any consumer moves to release N, under both profiles.
   - A new registry generates ML-DSA-87 keys and serves version 4 (T2.1).
   - A new deployment's registry writes `audit-event.v2` records (T2.4); `podium-mcp` and an existing deployment write v1 until their operator sets `PODIUM_AUDIT_SCHEMA=2` or enables `cnsa2`, and a later release switches every deployment. Sync records `/2` lock digests where the accepted subject lists them (T1.20).
   - Operators of existing registries may rotate to ML-DSA-87 (D3) once every consumer runs release N and every verifying consumer runs on a runtime that provides ML-DSA-87. The registry warns while its signing key is Ed25519.
   - A consumer downgraded below release N keeps working with cached version 3 records until its registry rotates.
   - Authors may register P-384 or ML-DSA-87 signers once every registry and consumer that loads the trust policy runs release N, and, for an ML-DSA-87 signer, every SDK consumer runs on a runtime that provides ML-DSA-87; they then delete the P-256 signer.
3. Tier 3 and Tier 4 rows move as their constraints clear.

If the curve report is confirmed before release N, for example at the US House hearing on 2026-12-10 or by a publication, the T1.6 acceptance of P-384 author signers and T1.18 ship in a 0.8.x patch release, and the release notes recommend rotating registry keys as soon as release N is available. Both change nothing for an operator or a consumer that does not use them; a backward-incompatible change, such as the refusal of Ed25519 signatures over `sha384:` values, stays in release N (decision 14 in [`decisions.md`](decisions.md)).

The steps after which a plain binary revert no longer works are D3 step 3 (an ML-DSA-87 key in a registry key file or a consumer key list), the generation of ML-DSA-87 keys by a new release-N registry, and the first `audit-event.v2` record in an audit file, which a new deployment writes from its first event and an existing deployment writes after `PODIUM_AUDIT_SCHEMA=2` or `cnsa2`.

### Operator configuration

#### Profile settings

| Setting | Values | Default | Read by |
|:--|:--|:--|:--|
| `PODIUM_CRYPTO_PROFILE` | `default`, `cnsa2` | `default` | The registry (`podium-server` and `podium serve`) at startup, `podium-mcp` at startup, `podium` commands per invocation, and the Python and TypeScript SDK clients at construction |
| `PODIUM_CRYPTO_EXCEPTIONS` | Comma-separated entries, each `<surface>` or `<surface>:cnsa1` where the surface allows it | empty | The same processes. It has no effect under `default`. |

Rules for both settings:

- **Empty values.** An empty or white-space value of `PODIUM_CRYPTO_PROFILE` refuses startup or construction in every process. An unset variable means `default`.
- **Exception levels.** A bare entry admits the `default` behavior on that surface. A `:cnsa1` entry admits, on a TLS surface, TLS 1.3 with AES-256-GCM, a P-384-based or ML-KEM-1024-based group, and a P-384 or ML-DSA-87 leaf key, with RSA of at least 3072 bits for JWS and certificate-chain signatures only. On `attestation` it admits P-384 key-based signers. It never admits SHA-256, MD5, HMAC-SHA256, TLS 1.2, or a 256-bit curve.
- **Name checks.** An unknown surface name refuses the start of a Go process with a message that lists the valid names. A name that a later release retires produces a warning in that release.
- **SDK entries.** The SDKs use the names of their own surfaces (`registry-client`, `identity`, `sigstore`, `objectstore`, `attestation`, `signing`, and `content-pin`) and ignore names they do not use or do not know. They accept only bare entries for their TLS surfaces and refuse a `:cnsa1` entry on one with a named error; `attestation:cnsa1` is accepted.
- **No profile push.** Each process reads its own profile. The registry never sends its profile to consumers.
- **Older releases.** A release older than 0.9.0 ignores both variables and runs `default` without a warning. The registry and `podium-mcp` report the profile in their posture log, and `podium version` reports it.
- **Shared environment.** An SDK reads `PODIUM_CRYPTO_PROFILE` and `PODIUM_CRYPTO_EXCEPTIONS` from the process environment. A shell that exports them for `podium-mcp` also applies them to an SDK application started from that shell.

The exception surfaces and the hashes fixed by a protocol are in [The `cnsa2` profile](#the-cnsa2-profile).

#### Posture

The registry and `podium-mcp` log a posture table at startup; CLI commands and the SDKs log none. Each row names a surface, its state, and the effective setting as text, for example `postgres: excepted, sslmode=require`. Under `cnsa2` the states are *cnsa2*, *excepted:cnsa1*, *excepted*, *by protocol*, *no cryptography*, and *unanchored*. *No cryptography* covers a connection without TLS, a registry with `PODIUM_SIGN=none`, an outbound receiver with no secret, and a consumer whose verification policy is `never`. *Unanchored* is an audit chain with no anchor signer, reported with its link algorithm. A startup-decided exception that covers no violation is marked in its row.

Under both profiles, the table warns about each use of a 256-bit elliptic curve:

- an Ed25519 registry or anchor key;
- a consumer key set that holds an Ed25519 key beside an ML-DSA-87 key;
- a P-256 key-based signer in a registry or consumer trust policy;
- an `ES256` or `EdDSA` runtime key;
- a P-256 or Ed25519 TLS client certificate key.

It also warns about a registry's audit chain that is still `audit-event.v1`; `podium-mcp` reports its own v1 chain without a warning. Under `default` these rows refuse nothing. A JWKS key that is `ES256` or `EdDSA` logs a warning the first time its key ID is fetched, and an Ed25519 or P-256 SSH user key from an agent logs a warning at its first use. A bundle whose only verified time is a Rekor v1 signed entry timestamp logs a line once per signer and instance. A refresh of a Sigstore trusted root that changes its set of CA, timestamp-authority, or log keys logs a notice.

#### Signing keys

| Setting | Values | Default | Notes |
|:--|:--|:--|:--|
| `podium admin signing-key generate --algorithm` and `rotate --algorithm` (new flag) | `ed25519`, `ml-dsa-87` | `generate`: `ml-dsa-87`. `rotate`: the algorithm of the key it replaces. | The command reads no environment variable, as today. `rotate` keeps the previous public key on a `verify:` line and warns when it writes an Ed25519 key. |
| First-start key generation | none | `ml-dsa-87` | Applies to the registry key and the anchor key when no key file exists. A new registry whose consumers run a release older than 0.9.0, or whose SDK consumers run Node 22 or cryptography earlier than 48, runs `generate --algorithm ed25519` for both keys before the first start. |
| `PODIUM_SIGN_KEY_PATH` (contents) | Lines may hold ML-DSA-87 values | unchanged | A `private:` line holds a 32-byte seed for ML-DSA-87 and a 64-byte value for Ed25519. A `public:` or `verify:` line holds 2592 bytes for ML-DSA-87 and 32 bytes for Ed25519. The reader identifies the algorithm from the length. |
| `PODIUM_SIGNATURE_VERIFY_KEY` and the SDK key lists (contents) | May list ML-DSA-87 public keys of about 3456 base64 characters | unchanged | A 32-byte seed pasted here reads as an Ed25519 public key and fails at the first verification with `materialize.signature_invalid`. A 0.8.0 consumer refuses an ML-DSA-87 key at startup; give the key only to consumers that run 0.9.0. |
| `PODIUM_AUDIT_SIGNING_KEY_PATH` (contents) | May hold an ML-DSA-87 key | unchanged | The registry still refuses an anchor key equal to a registry key, for keys of any algorithm. Replace an Ed25519 anchor key with `generate --algorithm ml-dsa-87` at a new path. |
| `PODIUM_RUNTIME_KEYS_PATH` (contents) | May hold `ML-DSA-87` entries | unchanged | An entry below the key minimum refuses startup and names the entry. `ES384`, `RS256` with RSA of at least 2048 bits, and `ML-DSA-87` are the recommended runtime algorithms. |

#### Delivery records

- **Version 3** (0.8.0) frames the SHA-384 `content_digest` and the SHA-384 digest of each resource beside its SHA-256 content hash. Its `delivery_hash` is `sha384:<96 hex>` and its signature is a 64-byte Ed25519 signature.
- **Version 4** (0.9.0) uses the same serialization under the tag `podium/delivery-record/4` and carries an ML-DSA-87 signature with the context `podium/delivery/v1`.
- **Which version a registry serves.** A 0.9.0 registry serves every request the version its signing key selects, whatever version the request names: version 3 for an Ed25519 key and version 4 for an ML-DSA-87 key. A 0.9.0 consumer names 4 and implements both. A 0.8.0 consumer that receives version 4 refuses it with `materialize.record_version_unsupported` and a message that tells the user to update the client.
- **Upgrade notice.** The built-in client minimums do not change with the signing key. A 0.8.0 client receives the upgrade notice from the version 4 refusal on every load. A 0.7.0 client reads no record version, so 0.9.0 sets the built-in `cli` and `sdk` minimums to 0.8.0 and refuses 0.7.0 clients with `registry.client_version_unsupported` and an upgrade message. The floor identifies a client by its name and version, so a 0.7.0 SDK that sends a program-set client name, or no version, passes it and reports `materialize.content_hash_mismatch`. The floor admits a version whose release part is 0.0.0, which SDKs run from a source tree report. An operator who wants 0.8.0 clients refused on every request sets `PODIUM_CLIENT_MIN_VERSIONS`.
- **Signing off.** A registry with `PODIUM_SIGN=none` serves version 3 with no delivery signature, as 0.8.0 does.
- **Locks.** The lock records `delivery_record: 3` whichever version the registry served, so a committed lock stays usable by teammates on 0.8.0.
- **Version 2.** Issue #345 makes 0.9.0 consumers require version 3 or later, and a 0.9.0 registry no longer serves version 2: every request receives the version the registry's signing key selects, whatever version it names. Scripts and external verifiers that read version 2 move to version 3 or 4.

#### Settings whose meaning changes under `cnsa2`

| Setting | Under `default` | Under `cnsa2` |
|:--|:--|:--|
| `PODIUM_VERIFY_SIGNATURES` | unchanged | Unchanged. When the consumer verifies, it accepts only ML-DSA-87 keys and version 4 records. A value of `never` is reported as *no cryptography*. |
| `PODIUM_POSTGRES_DSN` and the pgvector DSN | unchanged, including every `sslmode` value | The connection is resolved as lib/pq resolves it, from the DSN, the environment, and the service file. `require`, `verify-ca`, and `verify-full` negotiate CNSA TLS and check the server's leaf key, and the verifying modes also check its chain. A verifying mode with `sslsni=0` is refused. `prefer` and `allow` need bare `postgres`. `disable` is reported as *no cryptography*. Password authentication is *by protocol*. A configured client certificate must hold an ML-DSA-87 key, or a P-384 key at `postgres:cnsa1`. |
| `PODIUM_AUDIT_TLS_CERT_FILE` and the OTLP client certificate | unchanged | The key must be ML-DSA-87, or P-384 at the `:cnsa1` level of its surface. |
| `OTEL_EXPORTER_OTLP[_TRACES]_CERTIFICATE`, `_CLIENT_CERTIFICATE`, `_CLIENT_KEY`, and `_TIMEOUT` | Read by the exporter, as today | Read by Podium's policy package into the client it passes to the exporter, plus the client certificate check |
| `PODIUM_REGISTRY`, webhook receiver URLs, and every other outbound URL | unchanged | An `https` URL negotiates CNSA TLS. A plain-HTTP URL or a `git://` remote works as configured and is reported as *no cryptography*. |
| `PODIUM_NOTIFICATION_SMTP_TLS` (new, independent of the profile) | `opportunistic` (default): STARTTLS when the server offers it, as today. `required`: a notification is not sent without STARTTLS. The variable is in the §13.12 white-space class, so an empty value counts as unset and a white-space value refuses startup. | Same values. STARTTLS uses the CNSA configuration. |
| `PODIUM_AUDIT_SCHEMA` (new) | `2` switches the process to `audit-event.v2`; on a registry it records a marker that keeps the deployment there. Any other value, or an empty one, refuses startup. Unset: a registry first started on 0.9.0 on an empty store writes v2, an upgraded registry writes v1, and `podium-mcp` writes v1 unless it appends to a file whose last record is v2. | v2 in every case; a registry records the marker |
| Git over SSH | `golang.org/x/crypto/ssh` defaults | Needs bare `git-transport`, because no library or forge offers an ML-KEM-1024 key exchange |

#### Sigstore time sources

An instance entry in `sigstore.instances` and in the consumer policy file takes `timestamp: required`, which refuses a Rekor v1 signed entry timestamp as a verified time and requires an RFC 3161 timestamp. The registry key `sigstore.public_good.timestamp` and the consumer policy member `public_good.timestamp` apply the same option to the built-in `public-good` instance, and the stricter source wins where several apply, as for the default mode. Turn the option on only after every registry replica runs 0.9.0. The default stays `optional`. Turning the option on re-evaluates stored attestation links, so versions whose only verified time was a signed entry timestamp stop being served as verified. Both SDKs implement the option. A consumer policy file committed with the option breaks the sync of teammates on 0.8.0, which refuse unknown members, so a team upgrades together before adding it.

- **What it protects.** The Rekor v1 key of the public-good instance is P-256 and has no end date. If it were recovered, every past public-good certificate could be reused for its identity. An RFC 3161 timestamp comes from a P-384 timestamp authority.
- **What it refuses today.** GitHub Actions build provenance for public repositories, as sampled on 2026-11-25, carries only a signed entry timestamp, so `timestamp: required` on `public-good` refuses it until the action adds an RFC 3161 timestamp. Keyless `podium sign` and the GitHub instance already use RFC 3161 timestamps.
- **The TUF root.** The public-good TUF root signs its root and targets roles with 3 of 5 P-256 keys. `PODIUM_ATTESTATION_TRUSTED_ROOT_FILE` pins a trusted root and turns off the refresh, at the cost of manual root updates.

#### Audit records

A deployment writes `audit-event.v1` or `audit-event.v2` records, and its version only rises. A store that holds no manifest row and no data-migration record is new: the first rollback-floor record any command writes to it is written in the same transaction as the marker `audit-schema-2`, so a deployment first started on 0.9.0 writes v2 records and an upgraded one, even with no artifacts, stays v1. A v2 record's `hash` is a 96-digit SHA-384 value, and its `prev_hash` has 96 digits, or 64 when it names a v1 record or a record without `schema_version`. An upgraded deployment keeps writing v1 records to every destination, including `stdout`, HTTP, and OTLP streams, until its operator sets `PODIUM_AUDIT_SCHEMA=2` or enables `cnsa2`, either of which records the marker; removing the setting later keeps v2, and so does a rollback, because the marker stays. `podium admin migrate-to-standard` sets or clears the target's marker to match the source. `podium-mcp` writes a local audit stream only when `PODIUM_AUDIT_SINK` is set; it then writes v2 when `PODIUM_AUDIT_SCHEMA=2` or `cnsa2` is set, or when it appends to a file whose last record is v2, and v1 otherwise. A writer appending to a file raises its version to that of the record it chains from, and a retention or erasure rewrite re-chains every kept record under the file's highest version, or v2 under `cnsa2` or `PODIUM_AUDIT_SCHEMA=2`. Every erasure tombstone written from 0.9.0, in either schema version and in the change-event log, is `redacted-<sha384(user_id + salt)>`.

- **Switching an existing deployment to v2.** Tell external receivers first: chain verifiers and SIEM rules that recompute `prev_hash` accept 96-digit values, and receivers that validate against the published schema validate by `schema_version`. Upgrade every Podium binary that writes each audit file to 0.9.0, because a 0.8.0 writer appends v1 records after v2 records and a 0.8.0 `podium admin retention` or `podium admin erase`, with `--local` or with `--audit-path` naming the file, rewrites v2 records with SHA-256. The registry and `podium-mcp` share `~/.podium/audit.log` when `podium-mcp` runs with `PODIUM_AUDIT_SINK` naming the default file (`default`, an empty value, or the path itself), and the `podium` CLI's local audit commands act on the same file. Then set `PODIUM_AUDIT_SCHEMA=2` on the registry and on every `podium-mcp` that writes the same file, and restart them. A v1 record that chains from a v2 record is reported once as a version regression (`audit.version_regressed`), and verification continues past it; the remedy is a new file. A `podium-mcp` set to v2 on a file it shares with a registry, or a 0.9.0 `podium admin retention` or `erase` run with `PODIUM_AUDIT_SCHEMA=2` or `cnsa2` against the registry's file, moves that registry, its streams included, to v2 permanently; run those commands with the registry's own settings.
- **A later release** makes v2 the default for every deployment. It is announced one release ahead with a **Required:** item for receivers.
- **Auditors** verify an anchor over the 48 decoded bytes of a 96-digit chain head. An unrotated Ed25519 anchor key signs such heads too.

#### Webhook signatures

Every outbound webhook and notification delivery carries a second header with `sha384=<hex>` under the receiver's secret, beside `X-Podium-Signature: sha256=<hex>`. The header's name is open. Under `cnsa2` the SHA-256 header is omitted unless `webhooks` has a bare exception.

#### SDK runtime requirements

| SDK | Declared floor (unchanged) | With an ML-DSA-87 key | Under `cnsa2` |
|:--|:--|:--|:--|
| TypeScript | `^22.22.2 || ^24.15.0 || >=26.0.0` | Node 24.15.0 or later, or 26. Node 22 has no WebCrypto ML-DSA. | Construction is refused for a configured TLS surface that is not excepted, and each request is refused whose URL (a configured, discovered, or presigned URL, or a redirect target) uses TLS on such a surface, or that would go through an `https://` proxy on such a surface. The SDK follows redirects itself: it drops credentials on any change of origin or scheme, refuses an `https` to `http` redirect, and refuses a cross-origin 307 or 308 for a request with a body. A caller-supplied `fetcher` is refused unless every surface it serves is excepted, and construction is refused while Node's environment-proxy mode is on and any proxy variable names an `https://` proxy. A `cnsa2` process installs no global undici dispatcher that changes TLS or proxies, which the SDK cannot detect. A plain-HTTP URL needs no exception. |
| Python | cryptography 42 or later for the `verify` extra | cryptography 48 or later, with OpenSSL 3.5 or later | As TypeScript, with a caller-supplied `opener` in place of the `fetcher`; an opener installed with `urllib.request.install_opener` does not apply, because the SDK uses its own for every request that has no caller-supplied `opener` |

When a configured delivery key, or a signer in its attestation policy, is ML-DSA-87, an SDK checks at construction that its runtime provides ML-DSA-87 with context strings, and refuses with `config.signature_provider_unavailable` and a message that names the runtime requirement if it does not. Under `default` both SDKs use their runtime's TLS groups, which offer `X25519MLKEM768` on Node 22.22, 24.15, and 26 and on Python with OpenSSL 3.5 or later. To also offer `SecP384r1MLKEM1024`, point `OPENSSL_CONF` at one file with `nodejs_conf` and `openssl_conf` sections that set `Groups = DEFAULT:SecP384r1MLKEM1024`; the same file serves Node and Python processes. An SDK on the registry's host reads the registry key file by default, so on a new 0.9.0 single-node install it receives the ML-DSA-87 key without any configuration.

#### Helm chart values

The chart gains values for `PODIUM_CRYPTO_PROFILE` and `PODIUM_CRYPTO_EXCEPTIONS`, and omits both variables when the values are unset. It refuses nothing on behalf of the profile.

- **Keys.** The chart's key Secret comes from `podium admin signing-key generate`, which produces ML-DSA-87 keys from 0.9.0. The registry cannot rotate a key held in the read-only Secret, so a rotation replaces the Secret by the multi-replica procedure.
- **Bundled Postgres.** It connects with a password over `sslmode=disable`, so it is reported as *no cryptography* with password authentication *by protocol*, and needs no entry.
- **Inbound path.** The chart's service port is plaintext, and an Ingress that terminates client TLS is outside Podium's view.

#### Behavior with no setting

These rules apply to every deployment on 0.9.0:

- A verifier takes the signature algorithm from the trusted key, and a delivery record's version selects its envelope.
- Stored-row and `podium sign <artifact>` signatures cover `content_digest` under an ML-DSA-87 key and `content_hash` under an Ed25519 key. The `--content-hash` forms sign and verify the value they are given under either key type, except that `podium sign` refuses a `sha384:` value under an Ed25519 key; `podium verify` checks such an envelope made by 0.8.0, with a warning.
- Identity-provider and runtime keys need RSA of at least 2048 bits, and ECDSA keys need the curve that matches their algorithm. A JWKS key below the minimum is skipped and logged.
- Podium's own outbound clients go through the policy package, which returns today's client under `default`. Third-party libraries keep their own clients under `default`.
- A new deployment's registry writes `audit-event.v2` records; `podium-mcp` and an existing deployment write v1 until `PODIUM_AUDIT_SCHEMA=2` or `cnsa2`. Erasure tombstones are SHA-384.
- Sync records the `/2` lock `package_digest` where the accepted subject lists it.
- Podium's own TLS clients advertise `SecP384r1MLKEM1024`. A server selects it when it ranks the group in a tier of its own, which T1.11 documents for OpenSSL front ends.
- The posture table is logged at startup, with warnings for 256-bit elliptic-curve keys.

### Configuration recipes

The startup refusal under `cnsa2` lists every violation that configuration shows, at once. It cannot see whether a peer of a per-connection surface supports CNSA 2.0, and such a peer shows up as a refusal at run time. Before relying on a list, add an exception for every per-connection surface whose peer lacks CNSA support.

#### Default deployment

Change nothing. Upgrade to 0.9.0 following [the upgrade path](#upgrade-path). A new install's registry gets ML-DSA-87 keys and a v2 audit chain; `podium-mcp` writes a local audit stream only when `PODIUM_AUDIT_SINK` is set, and then v1 unless configured. An existing registry logs warnings about its Ed25519 key and its v1 audit chain until its operator rotates the key and sets `PODIUM_AUDIT_SCHEMA=2`.

#### `cnsa2` on Kubernetes with SaaS dependencies

This recipe is for a chart install on 0.9.0 that uses:

- a SaaS identity provider;
- S3;
- a managed Postgres over TLS;
- GitHub layers with push webhooks;
- the generated GitHub attestation workflow.

It sets:

```text
PODIUM_CRYPTO_PROFILE=cnsa2
PODIUM_CRYPTO_EXCEPTIONS=identity,objectstore,postgres,git-transport,attestation,sigstore,url-probes
```

Adjust the list:

- Drop `postgres` when the bundled Postgres is used, because it runs without TLS.
- Add `signing` while the registry still holds an Ed25519 key, and remove it after the rotation.
- Add `content-pin` when requests or artifact references use `sha256:` content pins, or when scripts run `podium sign` or `podium verify --content-hash` with `sha256:` values.
- Add `webhooks`, `smtp`, `audit-export`, `tracing`, `embedding`, or `vector` for each of those surfaces it configures against a peer without CNSA key exchange.
- Set `PODIUM_INGEST_OFFLINE=true` in place of `url-probes`.

#### `cnsa2` with self-hosted dependencies

A deployment reaches the shortest exception list when all of these hold:

- Its identity provider signs ML-DSA-87 tokens.
- Its Postgres server selects AES-256-GCM and the CNSA groups, presents an ML-DSA-87 certificate, and authenticates Podium by an ML-DSA-87 client certificate.
- Its object store, its Git server, and every other peer sit behind an OpenSSL 3.5 or later front end.
- Its registry and anchor keys are ML-DSA-87.
- Its authors sign attestations with ML-DSA-87 keys.

Such a deployment still needs `url-probes`, or `PODIUM_INGEST_OFFLINE=true`, whenever artifacts link public URLs, and `content-pin` if it uses `sha256:` content pins or signs `sha256:` values with `podium sign --content-hash`. SigV4, Git SHA-1 object IDs, and inbound webhook HMAC are reported *by protocol*.

A dependency that runs a Go TLS server (MinIO, the OpenTelemetry Collector, Caddy, or Traefik) selects AES-128-GCM, so it needs an OpenSSL front end or an exception. The inbound path is outside the profile. T1.11 describes an OpenSSL front end for it.

#### Single machine

A workstation registry started on 0.9.0 generates ML-DSA-87 keys under either profile. Under `cnsa2` it names these exceptions as they apply:

- `url-probes`, or it sets `PODIUM_INGEST_OFFLINE=true`;
- `content-pin` if it uses `sha256:` content pins or runs `podium sign` or `podium verify --content-hash` with `sha256:` values;
- `objectstore` if it uses an S3-compatible store without CNSA TLS;
- `git-transport` for a Git host without CNSA TLS.

Its bind and the bind guards behave as they do without the profile. A registry started before 0.9.0 names `signing` until it rotates.

#### `cnsa2` consumer

A `podium-mcp` or `podium sync` consumer under `cnsa2` names these exceptions as they apply:

- `registry-client` when its registry sits behind a front end without CNSA support, which today includes every chart Ingress;
- `objectstore` for presigned fetches from a cloud store;
- `signing` while its registry serves version 3 and it holds the Ed25519 key;
- `content-pin` when it loads `sha256:` pinned references;
- `identity` when it signs in against a SaaS identity provider;
- `attestation` and `sigstore` when its attestation policy accepts keyless or certificate signers.

A Python or TypeScript SDK consumer under `cnsa2` names a bare entry for every TLS surface it uses, regardless of the peer's algorithms (`registry-client`, and `objectstore`, `identity`, and, for the Python SDK's trusted-root refresh, `sigstore` where it uses them), because the SDKs refuse every TLS surface that is not excepted. It names `signing`, `content-pin`, and `attestation` as above.

### Upgrade path

#### 0.9.0 (release N)

0.9.0 is not a rollback floor for this change's items. A binary revert to 0.8.0 works for a registry that has not rotated, has not generated ML-DSA-87 keys, and still writes v1 audit records. Its rollback floor stays 0.8.0. Issue #345 makes 0.9.0 consumers require record version 3 or later and removes `require_layer_verification`; it states no client minimums. 0.9.0 stops serving version 2 and sets the built-in `cli` and `sdk` minimums to 0.8.0, because a 0.7.0 client cannot read the version 3 or 4 records that a 0.9.0 registry serves. The `mcp` minimum stays 0.8.0.

##### Upgrade checklist

An item that starts with **Required:** names a change that refuses a start, a render, or a command, or breaks a client, until the item is handled.

**Before the upgrade**

- **Required:** Upgrade every registry to 0.8.0 or later before any consumer moves to 0.9.0, because a 0.9.0 consumer requires record version 3 or later.
- **Required:** Remove or replace each runtime keys file entry below the key minimum (RSA under 2048 bits, or an ECDSA key whose curve does not match its algorithm), because it refuses the start.
- **Required:** Check each identity provider's JWKS for keys below the minimum. A JWKS that holds only such keys fails every login.
- **Required:** Upgrade 0.7.0 `podium` CLIs and SDKs to 0.8.0 or later before the registry moves to 0.9.0, because a 0.9.0 registry refuses them with `registry.client_version_unsupported`. A 0.7.0 SDK that sets its own client name is not identified by the floor and fails its loads with `materialize.content_hash_mismatch`.
- **Required:** Move scripts that run `podium sign --content-hash sha384:...` under an Ed25519 key to a `sha256:` value before any CLI moves to 0.9.0, because a 0.9.0 CLI refuses that signature. A `sha256:` value works on 0.8.0 and on 0.9.0 under either key type.
- **Required:** Raise any operator minimum for `cli` or `sdk` below 0.8.0, in `PODIUM_CLIENT_MIN_VERSIONS` or the `client_min_versions` key of `registry.yaml`, because an operator minimum below the built-in minimum refuses the start.
- On a machine where a new 0.9.0 registry writes `~/.podium/audit.log`, upgrade every Podium binary that writes that file with the registry: a 0.8.0 `podium-mcp` run with `PODIUM_AUDIT_SINK` naming the default file (`default`, an empty value, or the path itself) appends v1 records, which verification reports as a version regression, and a 0.8.0 `podium admin retention` or `podium admin erase`, with `--local` or with `--audit-path` naming any v2 file, rewrites v2 records with SHA-256, after which the file no longer verifies.
- **Required:** Move scripts and external verifiers that send no record header and read version 2 to version 3 or 4, because a 0.9.0 registry serves no version 2 and such a script fails on the version 3 or 4 record.
- Erasure tombstones written from 0.9.0 are `redacted-<sha384(user_id + salt)>`; update SIEM rules that match the SHA-256 form.
- **Required:** Remove `require_layer_verification` from Python and TypeScript SDK constructors, where #345 removes the option and a Python constructor that still passes it raises `TypeError`, and remove `PODIUM_REQUIRE_LAYER_VERIFICATION` from consumer configurations.
- Upgrade the CLI of every member of a team that commits a lock file together, because a 0.9.0 sync records `/2` package digests where the attestation lists them and a 0.8.0 sync of the same lock writes `/1` digests back.
- **Required:** Remove any empty or white-space `PODIUM_CRYPTO_PROFILE` value, because it refuses the start in every process.
- **Required:** On a new registry whose consumers stay on 0.8.0 for a while, or whose SDK consumers run Node 22 or cryptography earlier than 48, run `podium admin signing-key generate --algorithm ed25519` for the registry key and the anchor key before the first start.

**The upgrade**

- New registries generate ML-DSA-87 keys, serve record version 4, and write v2 audit records. Existing registries keep their keys, serve version 3, and keep writing v1 audit records. A registry that regenerates a lost key on its first 0.9.0 start gets an ML-DSA-87 key and serves version 4.

**After the upgrade**

- Optionally, after rotating the registry key to ML-DSA-87, move scripts back to `podium sign --content-hash sha384:...`, which an ML-DSA-87 key signs. `podium verify` still checks the Ed25519 `sha384:` envelopes 0.8.0 made, with a warning.
- If a 0.8.0 registry key signed `sha384:` values supplied by another party, rotate the registry key, because such an envelope is also a valid version 3 delivery signature over the same bytes. A rotation to a new Ed25519 key works while 0.8.0 consumers remain; the hazard ends when every consumer has removed the old key from its key set.
- Read the posture log. It warns about an Ed25519 signing or anchor key, a P-256 key-based signer in a trust policy, `ES256` or `EdDSA` runtime keys, P-256 or Ed25519 client certificate keys, and a v1 audit chain. The log also records `ES256` or `EdDSA` JWKS keys when fetched, and each signer whose bundles rely on a signed entry timestamp.
- Decide on the rotation to ML-DSA-87 ([Rotate the registry key](#optional-rotate-the-registry-key-to-ml-dsa-87)).
- Decide when to switch the audit chain to v2 with `PODIUM_AUDIT_SCHEMA=2`, and tell external audit receivers before doing so ([Audit records](#audit-records)). A later release switches every deployment.
- Decide on `timestamp: required` for each Sigstore instance ([Sigstore time sources](#sigstore-time-sources)).
- Move webhook receivers to the SHA-384 header when convenient. The SHA-256 header stays under `default`.

**Helm chart and GitOps**

- Set the profile values only when adopting `cnsa2`. A rotation replaces the key Secret by the two-rollout procedure, because the registry cannot rotate a read-only Secret.
- A key file generated by a 0.9.0 `podium admin signing-key generate` holds ML-DSA-87 keys, which a 0.8.x registry refuses. Generate with `--algorithm ed25519` for a chart pinned to 0.8.x.
- **Required:** Set the chart's `planDigest` value to the `sha384:` form that a 0.9.0 dry run prints, because 0.9.0 refuses a `sha256:` plan digest.

**Consumers**

- **Required:** Before a registry rotates to ML-DSA-87, upgrade every consumer to 0.9.0, whatever its verification policy, including CI jobs and administrators' CLIs, because a 0.8.0 consumer refuses record version 4 under every policy.
- **Required:** Give an ML-DSA-87 verification key only to consumers that run 0.9.0, on Node 24.15.0 or later or 26 for the TypeScript SDK, and cryptography 48 or later with OpenSSL 3.5 or later for the Python SDK. A 0.8.0 consumer refuses the key at startup with "public key is 2592 bytes, want 32"; the remedy is to upgrade it, never to set `PODIUM_VERIFY_SIGNATURES=never`.
- A 0.8.0 consumer of a registry that serves version 4 fails every load with `materialize.record_version_unsupported` and an upgrade message.
- Remove the Ed25519 key from each consumer once its registry serves version 4. `podium-mcp` warns while its key set holds both keys.

**Builds and plugins**

- `pkg/sign` changes its Ed25519-typed exports (`KeyFile`, `KeyIDFor`, `PublicKeysFromList`, and `RegistryManagedKey`), and `pkg/audit` gains the v2 record schema, for programs that import them.

##### Optional: rotate the registry key to ML-DSA-87

This follows the existing rotation procedure in `docs/signing-and-attestation/registry/delivery-keys.md`, including its two rollouts across replicas.

1. Upgrade every registry replica and every consumer to 0.9.0, whatever its verification policy. Include CI jobs and administrators' CLIs. Run each verifying consumer on a runtime that provides ML-DSA-87. To refuse 0.8.0 clients on every request once the registry serves version 4, set `PODIUM_CLIENT_MIN_VERSIONS` to 0.9.0 for `cli`, `mcp`, and `sdk` in the restart of step 4; this also refuses release candidates that report an earlier version.
2. Back up the key file and the store.
3. Run `podium admin signing-key rotate --algorithm ml-dsa-87`, with `--staged-out` across replicas. Give the printed key set to every consumer.
4. Restart every replica with the rotated file. The registry signs under the ML-DSA-87 key and serves version 4.
5. Run `sign-stored-rows`. It re-signs every stored row over its `content_digest`.
6. Remove the Ed25519 key from each consumer once step 4 has completed on every replica. A consumer in `offline-only` mode first empties its content cache, or loads every cached artifact once.
7. When `sign-stored-rows` reports no row under the Ed25519 `key_id`, delete the Ed25519 `verify:` line from the registry key file and restart the registry.

An attacker who can forge signatures under the retired Ed25519 key can present them to any consumer that still trusts it, so keep the steps between 3 and 7 short. From step 3, a rollback to 0.8.0 needs the reverse procedure in [Rolling back](#rolling-back), or the backup from step 2.

Each ML-DSA-87 signature adds about 6.2 KB to a response or a stored row, and a 100-entry batch grows by about 617 KB.

The anchor key is not part of the verification key set. Replace it with `podium admin signing-key generate --algorithm ml-dsa-87` at a new path, and restart. Give auditors the new public key. The first ML-DSA-87 anchor covers the whole chain before it, so auditors verify history up to that anchor under the new key. They verify anchors with OpenSSL 3.5 or later under the context `podium/audit-anchor/v1`; the signed message is the 48 decoded bytes of a 96-digit chain head, or the 32 bytes of a 64-digit head.

##### Optional: enable `cnsa2`

1. Upgrade every process that should honor the profile to 0.9.0, and confirm that each one reports the profile.
2. Start with the exceptions that the startup refusal lists, plus every per-connection surface whose peer lacks CNSA support.
3. Remove each startup-decided exception that the posture marks as not needed. Remove a per-connection exception only after its peer is known to support CNSA 2.0, because a run-time refusal is the first sign of a mistake.
4. Move every webhook receiver to the SHA-384 header before removing a `webhooks` exception.
5. Empty the content cache of each `offline-only` `cnsa2` consumer, or load every cached artifact once.

To disable `cnsa2`, unset the variable. The SHA-256 webhook header returns, and the refusals stop.

##### Optional: move author attestation keys off P-256

The immediate path uses cosign with a P-384 key:

1. Generate a P-384 key pair and sign with cosign, as for a P-256 key.
2. Keep the existing P-256 bundle beside the new one.
3. Register the new public key in each trust policy only after every registry and consumer that loads the policy runs 0.9.0, and, for an ML-DSA-87 key, after every SDK consumer runs on Node 24.15.0 or later or 26, or cryptography 48 or later with OpenSSL 3.5 or later, and announce the signer change to consumers whose `podium sync` targets set `pin_signers`, because each change of a layer's signer set refuses their sync until they acknowledge it.
4. Once every consumer verifies the new signer, delete the P-256 signer from each trust policy and announce that change too.

An ML-DSA-87 key needs the external signing flow, because no Sigstore tool signs ML-DSA-87:

1. Run `podium attest --format statement --root <root> --commit <commit> --public-key <file>`. For each statement `podium-statement-<n>.json` it writes `podium-statement-<n>.pae`, the bytes to sign, and `podium-statement-<n>.mu`, the 64-byte value that a KMS with a raw-message limit signs instead. Run the command in the signing environment, because a KMS that signs the `.mu` file cannot see the statement it covers.
2. Sign the `.pae` file with the empty context (`openssl pkeyutl -sign -rawin`), or the `.mu` file with a KMS in its external-μ mode. AWS KMS, Google Cloud KMS, and HSMs work the same way.
3. Run `podium attest import --root <root> --commit <commit> --public-key <file> --statement <file> --signature <file>`, repeating the `--statement` and `--signature` pair for each statement. The command recomputes the bytes, checks the subjects against the layer, builds the bundle, and verifies it.
4. Follow steps 2 to 4 of the P-384 path, including the SDK runtime requirement of step 3 for an ML-DSA-87 key.

OpenSSL writes ML-DSA private keys with the seed and the expanded key by default. Convert them with `openssl pkey -provparam ml-dsa.output_formats=seed-only` for tools that read seed-only keys.

##### Optional: verify release signatures

0.9.0 publishes `SHA384SUMS` with two detached signatures: ML-DSA-87, which OpenSSL 3.5 or later verifies, and ECDSA P-384, which any OpenSSL verifies. The public keys are in the repository and on the documentation site.

#### Version skew

| Registry (signing key) | Consumer | Result |
|:--|:--|:--|
| 0.7.0 | 0.9.0 | Refused under every profile, because 0.9.0 requires record version 3 or later |
| 0.8.0 | 0.9.0 | Works, with version 3. A 0.8.0 registry reads the requested value 4 as 3. |
| 0.8.0 | 0.9.0 under `cnsa2`, verifying | Refused unless `signing` is excepted |
| 0.9.0 (either key) | 0.7.0 CLI or SDK | Refused with `registry.client_version_unsupported` under the built-in minimum of 0.8.0. A 0.7.0 SDK that sends a program-set client name, or no version, is not identified by the floor and reports `materialize.content_hash_mismatch`. |
| 0.9.0 (either key) | TypeScript SDK run from a source tree (`0.0.0-dev`), or Python SDK from a tree without version metadata (no version sent) | Admitted by the floor |
| 0.9.0 (either key) | Script or external verifier that sends no record header and reads version 2 | Receives version 3 or 4 |
| New 0.9.0 registry writing `~/.podium/audit.log` | 0.8.0 `podium-mcp` with `PODIUM_AUDIT_SINK` naming the default file (`default`, an empty value, or the path itself), or a 0.8.0 `podium admin retention` or `erase` with `--local` or `--audit-path` | `podium-mcp`'s v1 records are reported as version regressions; a 0.8.0 rewrite leaves the file unverifiable. Upgrade every Podium binary that writes the file. |
| 0.8.0 registry writing an audit file | 0.9.0 `podium admin retention`, or `erase` with `--local` or `--audit-path`, run with `PODIUM_AUDIT_SCHEMA=2` or `cnsa2` against that file | The file becomes v2 and the 0.8.0 registry reports a false gap; run the command with the registry's own settings |
| 0.9.0 with an ML-DSA-87 signer in a trust policy | 0.9.0 SDK on Node 22 or cryptography earlier than 48 | Refuses construction with `config.signature_provider_unavailable`; authors register such a signer only after SDK consumers move |
| 0.9.0 (Ed25519) | 0.8.0 | Works, with version 3 |
| 0.9.0 (ML-DSA-87) | 0.8.0, under any verification policy | Every load fails with `materialize.record_version_unsupported`; every request is refused with `registry.client_version_unsupported` only if the operator raised `PODIUM_CLIENT_MIN_VERSIONS` |
| 0.9.0 (ML-DSA-87) | 0.8.0 given the ML-DSA-87 key | Refuses to start with "public key is 2592 bytes, want 32". Upgrade the consumer. |
| 0.9.0 (ML-DSA-87) | 0.9.0 Go consumer, Node 24.15.0 or later or 26, or cryptography 48 with OpenSSL 3.5 | Works, with version 4 |
| 0.9.0 (ML-DSA-87) | 0.9.0 TypeScript SDK on Node 22, or Python SDK on cryptography earlier than 48, configured with the ML-DSA-87 key | Refuses construction with `config.signature_provider_unavailable`, naming the runtime requirement |
| 0.9.0 (ML-DSA-87) | External verifier with a pinned Ed25519 key | Fails in its own code. The changelog announces version 4. |
| Any | Older than 0.9.0 with `PODIUM_CRYPTO_PROFILE=cnsa2` | Runs `default` without a warning |

| State | Reader | Result |
|:--|:--|:--|
| Lock written by a 0.9.0 sync | 0.8.0 `podium sync` | Works, with floor 3. It keeps a `/2` package digest it does not re-check and writes `/1` for one it does. |
| `podium-mcp` cache written by 0.9.0 after a rotation | 0.8.0 `podium-mcp` | Version 4 entries are cache misses; an `offline-only` consumer cannot refetch |
| Registry key file with an ML-DSA-87 line | 0.8.0 replica | Refuses to start with "private key is 32 bytes, want 64" |
| Audit file with `audit-event.v2` records | 0.8.0 | Reports a false gap on every pass, and a 0.8.0 retention or erasure pass rewrites the v2 records with SHA-256 |
| Existing deployment's v1 audit chain | 0.8.0 and 0.9.0 | Works; 0.9.0 continues v1 until `PODIUM_AUDIT_SCHEMA=2` |
| Consumer policy file with `timestamp` | 0.8.0 `podium sync` | Refuses the unknown member |

#### Rolling back

**From 0.9.0 to 0.8.0 before a rotation.** Revert the binaries, after applying the rows below that apply. A deployment that still writes v1 audit records needs no audit remedy.

**From 0.9.0 to 0.8.0 after a rotation, or with other 0.9.0 data.** Every item below fails closed on 0.8.0. Apply the remedies on 0.9.0, in order, before reverting the binaries.

| Data or setting on 0.9.0 | Behavior on 0.8.0 | Remedy on 0.9.0 |
|:--|:--|:--|
| An ML-DSA-87 registry key, and stored rows re-signed under it | The registry and `podium-mcp` refuse the key file or key list, and every re-signed row fails stored-row admission | Rotate back with the existing procedure, using `--algorithm ed25519`: give every consumer the printed key set, restart every replica in two rollouts, run `sign-stored-rows` until it reports no row under the ML-DSA-87 `key_id`, delete that `verify:` line, restart, and remove the ML-DSA-87 key from every consumer's set. The alternative is to restore the key file and store from the backup of rotation step 2, together. |
| A new registry's generated ML-DSA-87 keys | The registry refuses to start | Generate Ed25519 keys and rotate to them before reverting, as above |
| Records cached by consumers after the rotation | A 0.8.0 MCP server treats a cached version 4 entry as a cache miss; an `offline-only` consumer cannot refetch | Finish the reverse rotation before reverting consumers, and empty the cache of each `offline-only` consumer |
| An ML-DSA-87 anchor key | The registry refuses to start with `config.audit_anchor_key_unavailable` | Generate or restore an Ed25519 anchor key, and keep the ML-DSA-87 public key for auditors |
| ML-DSA-87 runtime keys | The registry refuses to start | Remove the entries |
| P-384 or ML-DSA-87 signers in a trust policy | The policy, or the registry start, is refused | Remove them, keeping a P-256 signer |
| Audit streams with no file destination, written as v2 | A reverted registry writes v1 records again, which receivers see as a version change; the marker stays, so a re-upgrade resumes v2 | Tell receivers before reverting |
| SHA-384 erasure tombstones | 0.8.0 writes SHA-256 tombstones again, so one user can carry two tombstone forms | None; SIEM rules match both forms |
| An `audit-event.v2` file | 0.8.0 reports a false gap on every pass, and a 0.8.0 retention or erasure pass rewrites its v2 records with SHA-256, after which 0.9.0 reports the file broken | Point the audit destination at a new file in the same change that starts the 0.8.0 binaries; on Helm, use `helm upgrade` with the new path, because `helm rollback` restores the old one. Keep the v2 file for 0.9.0 verifiers, and run retention and erasure on it only with a 0.9.0 binary; erasures made on 0.8.0 do not reach it. |
| `/2` lock `package_digest` values | A 0.8.0 sync keeps a value it does not re-check and writes `/1` for one it does | None |
| `sha384:` content pins in artifact references | A 0.8.0 consumer refuses the pin syntax | Replace them with `sha256:` pins before reverting consumers |
| `timestamp: required` on a Sigstore instance | 0.8.0 ignores the key in `registry.yaml` without a warning and accepts a signed entry timestamp again; a 0.8.0 consumer refuses the policy file's unknown member | Remove the option from consumer policy files, and treat the registry as accepting signed entry timestamps |
| `PODIUM_NOTIFICATION_SMTP_TLS=required` | 0.8.0 ignores it and sends over opportunistic STARTTLS | Treat notification email as opportunistic until 0.9.0 runs again |
| Signatures made with an ML-DSA-87 key | A 0.8.0 `podium verify --signature` or `--content-hash` refuses them, because it reads only Ed25519 keys | Verify them with a 0.9.0 binary or OpenSSL 3.5 or later |
| `PODIUM_CLIENT_MIN_VERSIONS` raised to 0.9.0 | A reverted registry refuses every reverted 0.8.0 client | Lower the minimums to 0.8.0, or unset them |
| #345 removed `PODIUM_REQUIRE_LAYER_VERIFICATION` | A reverted consumer reads the setting again with the default `false` | Set `PODIUM_REQUIRE_LAYER_VERIFICATION=true` on each consumer before reverting it |
| `PODIUM_CRYPTO_PROFILE=cnsa2` | 0.8.0 ignores it and runs `default` without a warning | Treat the deployment as not under `cnsa2` until it runs 0.9.0 again |
| Webhook receivers that verify only the SHA-384 header | 0.8.0 sends only `X-Podium-Signature: sha256=` | Re-enable SHA-256 verification on each receiver |

The 0.8.0 refusal messages name byte lengths rather than algorithms. The troubleshooting page maps "public key is 2592 bytes, want 32" and "private key is 32 bytes, want 64" to an ML-DSA-87 key read by a 0.8.0 process.

**Below 0.8.0.** 0.8.0 is a rollback floor: restore the backup taken before the 0.8.0 upgrade, by the procedure in the 0.8.0 upgrade notes.

#### Steps that a binary revert does not undo

- Rotating the registry key file to ML-DSA-87 (rotation step 3), or giving consumers an ML-DSA-87 key.
- The first start of a new 0.9.0 registry, which generates ML-DSA-87 keys.
- The first `audit-event.v2` record in an audit file, written by a new deployment or after `PODIUM_AUDIT_SCHEMA=2` or `cnsa2`.
- Any rollback below 0.8.0.

### Release obligations

- Every new startup refusal, changed default, and noticeable behavior change gets an upgrade note and a changelog entry, as `documentation-updates.md` and `release-process.md` require. [Upgrade path](#upgrade-path) lists them in the structure of the shipped upgrade notes.
- Release N's pull requests that change `pkg/sign` (T1.4, T1.5, and T1.6) run the Sigstore live smoke before the tag.
- `pkg/sign` exports Ed25519-typed members (`KeyFile.Private`, `KeyFile.Public`, `KeyFile.Verify`, `KeyIDFor`, `PublicKeysFromList`, and `RegistryManagedKey`) that T1.4 changes. The changelog gets a `Changed` entry for importers.
- T1.10 changes the release workflow, so `release-process.md` and `RELEASING.md` change with it.
- The 0.9.0 upgrade notes state the built-in client minimums (`cli`, `mcp`, and `sdk` 0.8.0; `cli` and `sdk` are raised from absent), and the raised `cli` and `sdk` minimums and the end of record version 2 each get their own `CHANGELOG.md` entry, as `release-process.md` requires. The release prep records that the built-in minimums stay 0.8.0 although record version 4 is a delivery-record change that 0.8.0 clients do not handle, because their refusal of version 4 is the upgrade notice; this is an exception to step 3 of `release-process.md`. The 0.8.0 sentence about retired record versions is reworded in the spec-only commit and the T1.4 pull request (D3).
- `RollbackFloor` and `FloorLevel` stay 0.8.0 in release N, because release N rewrites no stored value and adds only an audit-schema marker that 0.8.0 ignores. The stored forms 0.8.0 cannot read appear only after operator actions (ML-DSA-87 stored-row envelopes after a rotation, and P-384 or ML-DSA-87 signers in stored trust policies), and the rollback table gives their remedies; the release prep records this as an exception to the floor rule.
- The end-to-end suite drives the source-tree TypeScript SDK, which reports `0.0.0-dev` and passes the floor by the 0.0.0 rule of D3. The release test pins the `cli` and `sdk` minimums of 0.8.0. The floor's 0.0.0 rule, the `audit.version_regressed` event, and the refusal of Ed25519 signatures over `sha384:` values each get a changelog entry.
- Tests that generate keys for an older binary, such as the kind upgrade test, pass `--algorithm ed25519`. A registry that regenerates a lost key on first start now gets an ML-DSA-87 key and serves version 4, which the upgrade notes state.
- `config.crypto_profile_violation`, `materialize.crypto_profile_violation`, the new causes of `config.signature_provider_unavailable` and `config.runtime_keys_unavailable`, the empty-value and unknown-surface refusals, and `materialize.content_hash_mismatch` for malformed tags get §6.10 entries and `// Matrix:` tests.
- `audit-event.v2.schema.json` and `docs/reference/audit-events.md` ship with T2.4, and the changelog announces the v2 schema to external audit receivers. The SHA-384 erasure tombstone, which every deployment writes from release N, gets a changelog entry and an upgrade note, and spec §8.5 and the CLI reference change with it.
- RFC 9964 (ML-DSA for JOSE and COSE) and RFC 9882 (ML-DSA in CMS) were confirmed against the IANA JOSE registry and the RFC Editor.
- The chart's new values get `docs/deployment/modes/helm-chart.md` entries and chart tests.

- The 0.9.0 notes open with the floor statement above (rollback floor 0.8.0) and the built-in client minimums (`cli`, `mcp`, and `sdk` 0.8.0; `cli` and `sdk` are raised from absent), and group the checklist as above. The spec-only commit rewords the spec's sentence about retired record versions, and the T1.4 pull request rewords the HTTP reference and the 0.8.0 upgrade notes, to include a registry that serves a later version the client refuses with an upgrade notice.
- The release that later makes audit schema v2 the default for every deployment is announced in the 0.9.0 notes and again, with a **Required:** receiver item, one release before it ships.
- The 0.9.0 changelog announces record version 4 for external verifiers, the raised `cli` and `sdk` minimums, the end of record version 2, and the refusal of Ed25519 signatures over `sha384:` values, each as its own backward-incompatible entry, the `audit-event.v2` schema for every external audit receiver, the `/2` lock digests, the SHA-384 erasure tombstone, the floor's admission of source-tree versions (release part 0.0.0), the `audit.version_regressed` event, the plan digest's `sha384:` form, and the `Changed` entries for `pkg/sign` and `pkg/audit` importers.
- Each release whose diff touches `pkg/sign` runs the Sigstore live smoke before its tag.
- 0.9.0 is a MINOR release, so its prep pull request re-checks the product comparison and updates the status lines, as `release-process.md` requires.

## Worked example

An existing single-replica registry on 0.8.0 signs with an Ed25519 key, writes `~/.podium/audit.log` as `audit-event.v1`, and serves two `podium-mcp` consumers that verify deliveries.

1. The operator upgrades the registry to 0.9.0 with no setting changed. The registry finds rollback-floor records in its store, so it records no audit marker and keeps writing v1 records. It serves version 3, because its signing key is Ed25519. Its posture table warns about the Ed25519 signing key and the v1 audit chain, and links the rotation procedure. Both 0.8.0 consumers keep working.
2. The operator upgrades both consumers to 0.9.0. They name record version 4 in each request and still receive version 3.
3. The operator rotates (D3): `podium admin signing-key rotate --algorithm ml-dsa-87` writes the ML-DSA-87 seed and moves the Ed25519 key to a `verify:` line; each consumer adds the printed key set; the registry restarts. From then on the registry serves version 4 to every request, signed with ML-DSA-87 under the context `podium/delivery/v1` over the 48-byte `delivery_hash`.
4. The operator runs `sign-stored-rows`, which re-signs each stored row over its `content_digest`. Each consumer removes the Ed25519 key, and the operator deletes the `verify:` line.
5. A third consumer still on 0.8.0 loads an artifact. It receives version 4 and refuses it with `materialize.record_version_unsupported` and a message that tells the user to update the client.
6. The operator sets `PODIUM_AUDIT_SCHEMA=2` after telling the SIEM that receives the audit stream. The registry records the audit marker and appends v2 records after the existing v1 records; the first v2 record's `prev_hash` names the last v1 record with 64 digits, and every later link has 96.

## Limits, and alternatives rejected

The surfaces that external parties do not yet support are the Tier 3 and Tier 4 rows under [Work items](#work-items). The change gives no CNSA 2.0 guarantee for them: a `cnsa2` deployment names each as an exception or, for a protocol-fixed hash, sees it reported *by protocol*. The audit chain of an existing deployment and of `podium-mcp` stays SHA-256 until its operator moves it or a later release switches it.

These alternatives were considered and rejected:

- **No single switch.** A profile with no exceptions refuses every SaaS identity provider, GitHub, AWS S3, the Sigstore public-good instance, and every public TLS endpoint tested.
- **No setting per surface.** A value carried over from an old configuration would silently weaken a deployment that believes it complies.
- **No dual signing of one record.** Dual signatures keep old consumers trusting Ed25519 and add a list to every envelope. Record version 4 gives each record one signature under the registry's key.
- **No in-pod TLS sidecar in the chart.** It disabled the bind guards (an open decision in [`decisions.md`](decisions.md)).
- **The profile constrains algorithms only.** It does not force signature verification, TLS, or binds.
- **ECDSA P-384 as an interim algorithm for registry keys.** It would add a third algorithm to five verifiers and make operators rotate twice (D2).
- **A built-in client minimum that follows the signing key.** An operator minimum below it refuses startup, it cannot be resolved before the key loads, and source builds report older versions; record version 4 gives old clients the upgrade notice instead.
- **Per-connection CNSA TLS in the TypeScript SDK.** Node does not expose the chain it verified, and every rebuilt check had a hole (a single-read certificate API, session resumption, an issuer chain assembled by name, and inconsistent proxy settings), so the SDK refuses non-excepted TLS surfaces under `cnsa2` instead (T3.4).
- **Audit v2 for every deployment at upgrade.** Shared audit files written by several releases, and 0.8.0 retention passes that rewrite v2 records with SHA-256, would break existing chains; existing deployments move by an operator action.

## Specification changes

§4.7.6, §4.7.9, §4.7.10, §4.7.11, §6.2, §6.3.2, §6.3.3, §6.5, §6.6, §6.10, §7.2, §7.2.3, §7.3.1, §7.3.2, §7.3.5, §7.5.3, §7.6.2, §7.6.3, §8.1, §8.2, §8.4, §8.5, §8.6, §11, §13.4, §13.10, and §13.12. The change to §4.7.9 includes the exception to the empty-value convention for `PODIUM_CRYPTO_PROFILE`.

Mirrored surfaces of `.claude/rules/spec-driven-development.md` that the change touches: the §6.10 error codes (`config.crypto_profile_violation`, `materialize.crypto_profile_violation`, and the new causes of existing codes listed under [Release obligations](#release-obligations)), each with a `// Matrix:` test. Each step edits the sections it builds.

## Documentation

| Page or file | Reader | What changes |
| :-- | :-- | :-- |
| `docs/signing-and-attestation/registry/delivery-keys.md` | operator | ML-DSA-87 keys, `--algorithm`, the rotation to ML-DSA-87, record version 4, and the 0.8.0 key-length messages mapped to "upgrade this process" |
| `docs/signing-and-attestation/consumers/deliveries.md`, `consumers/sdks.md` | user | record version 4, the runtime requirement for an ML-DSA-87 key, and the `cnsa2` SDK refusal rules |
| `docs/signing-and-attestation/authors/` | author | P-384 and ML-DSA-87 author keys, the external signing flow, and retiring a P-256 signer |
| `docs/reference/audit-events.md` and `pkg/audit/schema/audit-event.v2.schema.json` | operator | the v2 schema, the audit marker, `PODIUM_AUDIT_SCHEMA`, and the version-regression event |
| `docs/reference/http-api.md`, `docs/reference/cli.md`, `docs/reference/error-codes.md` | user, operator | record version 4, the serving rule, the new codes, and the `podium sign` and `podium verify` behavior |
| `docs/deployment/configuration.md`, `docs/deployment/modes/helm-chart.md` | operator | `PODIUM_CRYPTO_PROFILE`, `PODIUM_CRYPTO_EXCEPTIONS`, `PODIUM_AUDIT_SCHEMA`, `PODIUM_NOTIFICATION_SMTP_TLS`, and the chart values |
| A new deployment page for the CNSA 2.0 profile (T1.11) | operator | the posture table, the recipes, the OpenSSL front end, `OPENSSL_CONF` for the SDKs, and the server configuration that selects `SecP384r1MLKEM1024` |
| `docs/deployment/operations/upgrade-notes.md`, `CHANGELOG.md` | operator | the 0.9.0 notes in the structure of [Upgrade path](#upgrade-path) and the entries under [Release obligations](#release-obligations) |
| `RELEASING.md`, `.claude/rules/release-process.md` | contributor | release signing (T1.10) and the rollback-floor and client-minimum exceptions |

## Tests

Each step adds the tests its items name, at the levels `.claude/rules/test-coverage.md` assigns, each citing the spec section it verifies:

- **Unit:** ML-DSA-87 and record version 4 vectors in `test/vectors` and the SDK vector suites (§4.7.9, §4.7.10); key-file parsing by length (§4.7.9); the stored-row digest rule (§13.4); the audit link and version-regression rules (§8.4); the client floor's 0.0.0 rule (§7.2.3); the posture states (§13.12).
- **Integration:** the registry serving version 3 or 4 by its signing key, the entity tag, and a version 4 record with a substituted layer refused in Go, Python, and TypeScript (§4.7.10); the outbound policy package with one transport per surface, against TLS 1.2-only, X25519-only, and `SecP384r1MLKEM1024`-only servers (§13.12); `sha384:` pin resolution (§4.7.6); the audit marker on a fresh store, after `sign-stored-rows`, and after `migrate-to-standard` (§8.4).
- **End-to-end:** key generation and rotation through the CLI, including `TestStandaloneCLI_SignAndVerifyWithTheGeneratedKey` under a generated ML-DSA-87 key; startup refusals under `cnsa2` with `config.crypto_profile_violation`; a 0.8.0 consumer refused with `materialize.record_version_unsupported`; the release test pinning the built-in minimums.
- **SDK suites:** the capability check, the `cnsa2` refusal of non-excepted TLS URLs learned at run time or reached by redirect, and the redirect rules.
- **Manual validation:** scenarios for the rotation to ML-DSA-87, enabling `cnsa2`, and switching an existing deployment's audit chain to v2, under `.claude/rules/manual-validation.md`.
