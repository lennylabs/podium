# Steps: 0072 Post-quantum cryptography: CNSA 2.0

## Validation owed

- The Node 24 and Node 26 behavior of the TypeScript SDK's environment-proxy detection, which was checked on Node 22.22.0 only; 0072.S9 waits on it.
- Whether the Rekor v1 read API stays available after the Rekor v1 freeze; it bears only on open decision 14.

## Steps

### 0072.S1 ML-DSA-87 verification in the Go module
- status: Building
- lanes: [specification, code]
- depends-on: []
- closes: []
- ruled-ready: 2026-12-08, owner: "start implementing in this branch" (this session, https://claude.ai/code/session_013fHJ7MPNbQ3Tx7hXAhBZHG); no open decision touches the step

The verifier half of T1.4 in Go, which is additive: key carriers read ML-DSA-87 public keys by their length (D1), a verifier tries each trusted key under its own algorithm with the D1 context strings, stored-row admission and `sign-stored-rows` verify an ML-DSA-87 envelope over the row's `content_digest` and an Ed25519 envelope over `content_hash` (D4), and `podium verify <artifact> --signature` applies the same rule. No Podium binary signs with ML-DSA-87 in this step: a registry signing key or anchor key that is ML-DSA-87 is refused at start until 0072.S2 and 0072.S4 define what it signs. Specification: §4.7.9 (key carriers, the algorithm from the key, the context strings) and §13.4 (the stored-row digest by key).

### 0072.S2 ML-DSA-87 signing and delivery record version 4
- status: Building
- lanes: [specification, code, documentation]
- depends-on: [0072.S1]
- closes: []
- ruled-ready: 2026-12-08, owner: "keep going. Use whatever branch makes sense. I want the entire change (all steps) in a feature branch, and then we can merge the whole thing to main at the end" (this session, https://claude.ai/code/session_013fHJ7MPNbQ3Tx7hXAhBZHG); built on change/0072-pqc-cnsa2 following each open decision's recommendation

The rest of T1.4 in Go: `podium admin signing-key generate` and `rotate` take `--algorithm`, an ML-DSA-87 registry key signs stored rows over `content_digest` and serves delivery record version 4 (D3), the entity tag covers the served version, the lock floor stays 3, and every version 3 rule applies to version 4. Touched by open decision 4.

### 0072.S3 SDK verification of ML-DSA-87 and record version 4
- status: Building
- lanes: [code, documentation]
- depends-on: [0072.S2]
- closes: []
- ruled-ready: 2026-12-08, owner: "keep going. Use whatever branch makes sense. I want the entire change (all steps) in a feature branch, and then we can merge the whole thing to main at the end" (this session, https://claude.ai/code/session_013fHJ7MPNbQ3Tx7hXAhBZHG); built on change/0072-pqc-cnsa2 following each open decision's recommendation

The Python and TypeScript halves of T1.4: ML-DSA-87 keys in the key lists, version 4 records, the version 3 rules applied to version 4 with a substituted-layer test, and the construction-time capability check with its runtime message.

### 0072.S4 ML-DSA-87 audit anchors
- status: Building
- lanes: [specification, code, documentation]
- depends-on: [0072.S1]
- closes: []
- ruled-ready: 2026-12-08, owner: "keep going. Use whatever branch makes sense. I want the entire change (all steps) in a feature branch, and then we can merge the whole thing to main at the end" (this session, https://claude.ai/code/session_013fHJ7MPNbQ3Tx7hXAhBZHG); built on change/0072-pqc-cnsa2 following each open decision's recommendation

The anchor part of T1.4: an ML-DSA-87 anchor key signs the decoded chain head under `podium/audit-anchor/v1`, the shared-key refusal compares keys of any algorithm, and the documentation states how auditors verify with OpenSSL 3.5 or later.

### 0072.S5 New keys default to ML-DSA-87
- status: Building
- lanes: [specification, code, documentation]
- depends-on: [0072.S2, 0072.S3, 0072.S4]
- closes: []
- ruled-ready: 2026-12-08, owner: "keep going. Use whatever branch makes sense. I want the entire change (all steps) in a feature branch, and then we can merge the whole thing to main at the end" (this session, https://claude.ai/code/session_013fHJ7MPNbQ3Tx7hXAhBZHG); built on change/0072-pqc-cnsa2 following each open decision's recommendation

T2.1: the release default of `generate` and of first-start generation becomes `ml-dsa-87`, `rotate` warns when it writes an Ed25519 key, and tests that generate keys for older binaries pass `--algorithm ed25519`.

### 0072.S6 Built-in client minimums and the end of record version 2
- status: Building
- lanes: [specification, code, documentation]
- depends-on: [0072.S2]
- closes: []
- ruled-ready: 2026-12-08, owner: "keep going. Use whatever branch makes sense. I want the entire change (all steps) in a feature branch, and then we can merge the whole thing to main at the end" (this session, https://claude.ai/code/session_013fHJ7MPNbQ3Tx7hXAhBZHG); built on change/0072-pqc-cnsa2 following each open decision's recommendation

T2.5, together with issue #345: the built-in `cli` and `sdk` minimums become 0.8.0, the floor admits a release part of 0.0.0, and a 0.9.0 registry serves every request the version its key selects. Touched by open decisions 1, 3, and 4.

### 0072.S7 SHA-384 acceptance, content pins, lock digests, and the plan digest
- status: Building
- lanes: [specification, code, documentation]
- depends-on: [0072.S1]
- closes: []
- ruled-ready: 2026-12-08, owner: "keep going. Use whatever branch makes sense. I want the entire change (all steps) in a feature branch, and then we can merge the whole thing to main at the end" (this session, https://claude.ai/code/session_013fHJ7MPNbQ3Tx7hXAhBZHG); built on change/0072-pqc-cnsa2 following each open decision's recommendation

T1.5, T1.19, and T1.20: `sha384:` accepted wherever `sha256:` is, the `/2` package and layer digests in attestation subjects, `sha384:` content pins resolved among the `sha256:` candidates, the lock `package_digest` under `/2` where the subject lists it, the plan digest under `podium/sign-stored-rows-plan/3`, and the `--content-hash` behavior of D1 and D4. Touched by open decision 5.

### 0072.S8 Audit schema version 2
- status: Building
- lanes: [specification, code, documentation]
- depends-on: []
- closes: []
- ruled-ready: 2026-12-08, owner: "keep going. Use whatever branch makes sense. I want the entire change (all steps) in a feature branch, and then we can merge the whole thing to main at the end" (this session, https://claude.ai/code/session_013fHJ7MPNbQ3Tx7hXAhBZHG); built on change/0072-pqc-cnsa2 following each open decision's recommendation

T2.4 and the audit rules of D4: `audit-event.v2.schema.json`, the audit marker, `PODIUM_AUDIT_SCHEMA`, the link-length and version-regression rules, the rewrite rule, SHA-384 tombstones, and the `migrate-to-standard` and `sign-stored-rows` handling. Touched by open decisions 2 and 7.

### 0072.S9 Outbound policy package and the `cnsa2` profile
- status: Building
- lanes: [specification, code, documentation]
- depends-on: [0072.S1, 0072.S8]
- closes: []
- ruled-ready: 2026-12-08, owner: "keep going. Use whatever branch makes sense. I want the entire change (all steps) in a feature branch, and then we can merge the whole thing to main at the end" (this session, https://claude.ai/code/session_013fHJ7MPNbQ3Tx7hXAhBZHG); built on change/0072-pqc-cnsa2 following each open decision's recommendation

T1.1, T1.8, and T1.17: the policy package with one transport per surface, the profile settings, the exception surfaces and the *by protocol* list, startup and use-time evaluation with the new §6.10 codes, the posture table under every profile, and the SDK refusal rules. Touched by open decisions 6, 9, and 10.

### 0072.S10 Identity keys
- status: Building
- lanes: [specification, code, documentation]
- depends-on: []
- closes: []
- ruled-ready: 2026-12-08, owner: "keep going. Use whatever branch makes sense. I want the entire change (all steps) in a feature branch, and then we can merge the whole thing to main at the end" (this session, https://claude.ai/code/session_013fHJ7MPNbQ3Tx7hXAhBZHG); built on change/0072-pqc-cnsa2 following each open decision's recommendation

T1.2: the RSA minimum and the curve binding for identity-provider and runtime keys, and `ML-DSA-87` JWS for runtime keys and OIDC tokens.

### 0072.S11 Author signers and Sigstore time sources
- status: Building
- lanes: [specification, code, documentation]
- depends-on: [0072.S7]
- closes: []
- ruled-ready: 2026-12-08, owner: "keep going. Use whatever branch makes sense. I want the entire change (all steps) in a feature branch, and then we can merge the whole thing to main at the end" (this session, https://claude.ai/code/session_013fHJ7MPNbQ3Tx7hXAhBZHG); built on change/0072-pqc-cnsa2 following each open decision's recommendation

T1.6 and T1.18: P-384 and ML-DSA-87 key-based author signers in Go, Python, and TypeScript, the external signing flow, the P-256 signer retirement procedure, and `timestamp: required` with its policy-key rule. Touched by open decisions 8 and 14.

### 0072.S12 Webhook and notification transport
- status: Building
- lanes: [specification, code, documentation]
- depends-on: []
- closes: []
- ruled-ready: 2026-12-08, owner: "keep going. Use whatever branch makes sense. I want the entire change (all steps) in a feature branch, and then we can merge the whole thing to main at the end" (this session, https://claude.ai/code/session_013fHJ7MPNbQ3Tx7hXAhBZHG); built on change/0072-pqc-cnsa2 following each open decision's recommendation

T1.9 and T1.16: the SHA-384 webhook signature header beside the SHA-256 header, and `PODIUM_NOTIFICATION_SMTP_TLS`. Touched by open decision 12.

### 0072.S13 Release signing and deployment documentation
- status: Planned
- lanes: [code, documentation]
- depends-on: []
- closes: []
- ruled-ready: 2026-12-08, owner: "keep going. Use whatever branch makes sense. I want the entire change (all steps) in a feature branch, and then we can merge the whole thing to main at the end" (this session, https://claude.ai/code/session_013fHJ7MPNbQ3Tx7hXAhBZHG); built on change/0072-pqc-cnsa2 following each open decision's recommendation

T1.10 and T1.11: `SHA384SUMS` with ML-DSA-87 and ECDSA P-384 signatures from KMS-held keys, and the deployment page for the CNSA 2.0 profile.
