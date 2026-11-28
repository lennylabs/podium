// Test helpers that build key-signed §4.7.11 bundles with a local ECDSA
// P-256 key, the form `cosign attest-blob --key` writes. Tests only.

import { createHash, generateKeyPairSync, sign, type KeyObject } from "node:crypto";

export interface TestKey {
  privateKey: KeyObject;
  pem: string;
  id: string;
}

export function newTestKey(): TestKey {
  const { privateKey, publicKey } = generateKeyPairSync("ec", { namedCurve: "prime256v1" });
  const der = publicKey.export({ type: "spki", format: "der" });
  return {
    privateKey,
    pem: publicKey.export({ type: "spki", format: "pem" }) as string,
    id: "sha256:" + createHash("sha256").update(der).digest("hex"),
  };
}

export interface StatementSubject {
  name: string;
  digest: Record<string, string>;
}

export function statementOf(subjects: StatementSubject[], predicateType = "https://slsa.dev/provenance/v1"): string {
  return JSON.stringify({ _type: "https://in-toto.io/Statement/v1", subject: subjects, predicateType, predicate: {} });
}

export interface BundleOptions {
  payloadType?: string;
  hint?: string;
  signatures?: number;
  timestamps?: string[];
  tlogEntries?: unknown[];
  mediaType?: string;
}

// keySignedBundle signs the statement text with key and returns the bundle
// JSON as bytes.
export function keySignedBundle(key: TestKey, statement: string, opts: BundleOptions = {}): Uint8Array {
  const payloadType = opts.payloadType ?? "application/vnd.in-toto+json";
  const payload = Buffer.from(statement);
  const pae = Buffer.concat([
    Buffer.from(`DSSEv1 ${payloadType.length} ${payloadType} ${payload.length} `),
    payload,
  ]);
  const sig = sign("sha256", pae, key.privateKey).toString("base64");
  const vm: Record<string, unknown> = { publicKey: { hint: opts.hint ?? "test-key" }, tlogEntries: opts.tlogEntries ?? [] };
  if (opts.timestamps) {
    vm.timestampVerificationData = { rfc3161Timestamps: opts.timestamps.map((t) => ({ signedTimestamp: t })) };
  }
  const bundle = {
    mediaType: opts.mediaType ?? "application/vnd.dev.sigstore.bundle.v0.3+json",
    verificationMaterial: vm,
    dsseEnvelope: {
      payload: payload.toString("base64"),
      payloadType,
      signatures: Array.from({ length: opts.signatures ?? 1 }, () => ({ sig, keyid: "other-key" })),
    },
  };
  return new TextEncoder().encode(JSON.stringify(bundle));
}
