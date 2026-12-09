// Runs the Go-generated bundle vectors of §4.7.11 through @sigstore/verify
// and the Podium checks around it. test/vectors/attestation-bundles.json is
// written by test/vectors/attestation_bundles_test.go from the
// sigstoreharness fixture instance and two real bundles. accepted is
// normative for every implementation; reason is the Go verifier's, and an
// SDK whose library refuses at another step reports its own reason, which
// LIBRARY_REASONS records with the cause.
//
// Spec: §4.7.11 (Acceptance conditions, Log entries, Identity comparison)

import { readFileSync } from "node:fs";
import { describe, expect, it } from "vitest";

import type { Instance, Signer } from "./policy.js";
import { parseTrustedRoot } from "./roots.js";
import { acceptsSigner, AttestationRefusal, lists, verifyCertificateBundle } from "./verify.js";

const VECTORS = JSON.parse(readFileSync(new URL("../../../../test/vectors/attestation-bundles.json", import.meta.url), "utf-8"));

// LIBRARY_REASONS lists each refused case for which podium-ts reports a
// reason other than the Go verifier's, with the cause. Every such case is
// still refused.
export const LIBRARY_REASONS: Record<string, { reason: string; cause: string }> = {
  "extension that occurs twice": {
    reason: "source_binding",
    cause:
      "crypto/x509 refuses a repeated extension when it parses the leaf, which Go reports as parse; " +
      "@sigstore/core parses such a leaf, and the Podium field reader refuses the repeated binding extension",
  },
  "log entry with a promise under an expired log key": {
    reason: "log_entry",
    cause:
      "@sigstore/verify refuses a signed entry timestamp outside the log key window as an inclusion promise " +
      "error before Podium code compares the verified times with the window",
  },
};

export function signerOf(s: Record<string, string | boolean>): Signer {
  const str = (k: string) => (typeof s[k] === "string" ? (s[k] as string) : "");
  return {
    issuer: str("issuer"),
    identity: str("identity"),
    sourceRepository: str("source_repository"),
    sourceRepositoryOwner: str("source_repository_owner"),
    sourceRepositoryId: str("source_repository_id"),
    sourceRepositoryOwnerId: str("source_repository_owner_id"),
    sourceRepositoryRef: str("source_repository_ref"),
    anySource: s.any_source === true,
    anyRef: s.any_ref === true,
    instance: str("instance") || "public-good",
  };
}

export async function vectorInstance(name: string): Promise<Instance> {
  const def = VECTORS.instances[name];
  return {
    name,
    root: await parseTrustedRoot(new TextEncoder().encode(JSON.stringify(VECTORS.roots[def.root]))),
    transparencyLog: def.transparency_log,
    certificateTransparency: def.certificate_transparency,
  };
}

describe("bundle vectors (§4.7.11)", () => {
  for (const c of VECTORS.cases) {
    it(`${c.category}: ${c.name}`, async () => {
      let reason = "";
      let verified;
      try {
        verified = await verifyCertificateBundle(new TextEncoder().encode(c.bundle), await vectorInstance(c.instance));
        acceptsSigner(verified, signerOf(c.signer));
      } catch (e) {
        if (!(e instanceof AttestationRefusal)) throw e;
        reason = e.reason;
      }
      expect(reason === "").toBe(c.accepted);
      if (c.accepted) {
        expect(verified?.attestedTime?.toISOString().replace(".000Z", "Z")).toBe(c.attested_time);
        for (const s of c.subjects ?? []) expect(lists(verified!.statement, s.name, s.sha256, s.sha384 ?? "")).toBe(s.listed);
        return;
      }
      expect(reason).toBe(LIBRARY_REASONS[c.name]?.reason ?? c.reason);
    });
  }
});
