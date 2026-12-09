// The §4.7.11 key-based signer algorithms and the timestamp option in
// podium-ts. test/vectors/attestation-signers.json is written by
// test/vectors/attestation_signers_test.go, which fails when Go reaches
// another outcome, so a case that fails here is a divergence from Go.
//
// Spec: §4.7.11 (Key-based signers, Timestamp option), §7.6.3

import { generateKeyPairSync } from "node:crypto";
import { readFileSync } from "node:fs";
import { describe, expect, it } from "vitest";

import { mldsaAvailable } from "../delivery.js";
import { parsePublicKey } from "./keys.js";
import { parsePolicyDocument, Policy, type PolicyFile, newPolicyFile } from "./policy.js";
import { parseTrustedRoot } from "./roots.js";
import { checkMldsaSigners } from "./sources.js";
import { acceptsSigner, AttestationRefusal, laterReason, REASONS, verifyCertificateBundle, verifyKeySignedBundle } from "./verify.js";
import type { Signer } from "./policy.js";

const SIGNERS = JSON.parse(readFileSync(new URL("../../../../test/vectors/attestation-signers.json", import.meta.url), "utf-8"));
const MLDSA = await mldsaAvailable();
const encoder = new TextEncoder();

// signerOf is a certificate signer of the vector's issuer and identity, or
// the empty signer.
function signerOf(s: { issuer?: string; identity?: string }): Signer {
  return {
    issuer: s.issuer ?? "", identity: s.identity ?? "", sourceRepository: "", sourceRepositoryOwner: "",
    sourceRepositoryId: "", sourceRepositoryOwnerId: "", sourceRepositoryRef: "", anySource: false, anyRef: false,
    instance: "public-good",
  };
}

async function outcome(run: () => Promise<void>): Promise<string> {
  try {
    await run();
    return "accepted";
  } catch (e) {
    if (e instanceof AttestationRefusal) return e.reason;
    throw e;
  }
}

describe("key-based signer vectors", () => {
  for (const c of SIGNERS.cases.filter((x: { category: string }) => x.category === "key")) {
    const skip = c.algorithm === "ML-DSA-87" && !MLDSA;
    it.skipIf(skip)(c.name, async () => {
      const key = await parsePublicKey(c.signer.public_key);
      let attested: Date | undefined;
      const got = await outcome(async () => {
        const v = await verifyKeySignedBundle(encoder.encode(c.bundle), key);
        acceptsSigner(v, { ...signerOf({}), instance: "", publicKey: key });
        attested = v.attestedTime;
      });
      expect(got).toBe(c.accepted ? "accepted" : c.reason);
      if (c.accepted) expect(attested?.toISOString().replace(".000Z", "Z")).toBe(c.attested_time);
    });
  }
});

describe("timestamp option vectors", () => {
  for (const c of SIGNERS.cases.filter((x: { category: string }) => x.category === "timestamp")) {
    it(c.name, async () => {
      const def = SIGNERS.instances[c.instance];
      const inst = {
        name: c.instance,
        root: await parseTrustedRoot(encoder.encode(JSON.stringify(SIGNERS.roots[def.root]))),
        transparencyLog: def.transparency_log,
        certificateTransparency: def.certificate_transparency,
        timestampRequired: def.timestamp === "required",
      };
      const got = await outcome(async () => {
        acceptsSigner(await verifyCertificateBundle(encoder.encode(c.bundle), inst), signerOf(c.signer));
      });
      expect(got).toBe(c.accepted ? "accepted" : c.reason);
    });
  }
});

describe("public keys", () => {
  it("takes P-384 and refuses P-521", async () => {
    const p384 = generateKeyPairSync("ec", { namedCurve: "secp384r1" }).publicKey.export({ type: "spki", format: "pem" }) as string;
    expect((await parsePublicKey(p384)).algorithm).toBe("ECDSA P-384");
    const p521 = generateKeyPairSync("ec", { namedCurve: "secp521r1" }).publicKey.export({ type: "spki", format: "pem" }) as string;
    await expect(parsePublicKey(p521)).rejects.toThrow(/secp521r1.*ECDSA P-256, ECDSA P-384, or ML-DSA-87/);
  });

  it("reads an ML-DSA-87 key in Podium code and refuses a malformed one", async () => {
    const mldsaCase = SIGNERS.cases.find((x: { name: string }) => x.name === "ML-DSA-87 key under the empty context");
    const key = await parsePublicKey(mldsaCase.signer.public_key);
    expect(key.algorithm).toBe("ML-DSA-87");
    expect(key.der.length).toBe(2614);
    const der = Buffer.from(key.der);
    for (const broken of [der.subarray(0, der.length - 1), Buffer.concat([der, Buffer.from([0])])]) {
      const pem = `-----BEGIN PUBLIC KEY-----\n${broken.toString("base64").replace(/(.{64})/g, "$1\n")}\n-----END PUBLIC KEY-----\n`;
      await expect(parsePublicKey(pem)).rejects.toThrow();
    }
  });

  // Spec: §4.7.11 (Key-based signers: Identifier)
  it("refuses an ML-DSA-87 key whose OID is not minimally encoded", async () => {
    const mldsaCase = SIGNERS.cases.find((x: { name: string }) => x.name === "ML-DSA-87 key under the empty context");
    const key = Buffer.from((await parsePublicKey(mldsaCase.signer.public_key)).der);
    // The last subidentifier of 2.16.840.1.101.3.4.3.19 written as 0x80 0x13.
    const padded = Buffer.concat([Buffer.from("30820a33300c060a608648016503040380" + "13", "hex"), key.subarray(17)]);
    await expect(parsePublicKey(pemOf(padded))).rejects.toThrow(/DER encoding of an ML-DSA-87 key/);
  });

  // Spec: §4.7.11 (Key-based signers: Identifier)
  it("refuses an ECDSA key whose point is compressed", async () => {
    const { ECDH } = await import("node:crypto");
    const pub = generateKeyPairSync("ec", { namedCurve: "secp384r1" }).publicKey;
    const raw = Buffer.from(pub.export({ type: "spki", format: "der" })).subarray(-97);
    const compressed = ECDH.convertKey(raw, "secp384r1", undefined, undefined, "compressed") as Buffer;
    const spki = Buffer.concat([Buffer.from("3046301006072a8648ce3d020106052b81040022033200", "hex"), compressed]);
    await expect(parsePublicKey(pemOf(spki))).rejects.toThrow(/uncompressed point/);
  });

  it.skipIf(!MLDSA)("refuses ML-DSA-44 and ML-DSA-65 keys", async () => {
    for (const name of ["ML-DSA-44", "ML-DSA-65"]) {
      const pair = (await globalThis.crypto.subtle.generateKey({ name }, true, ["sign", "verify"])) as CryptoKeyPair;
      const der = Buffer.from(await globalThis.crypto.subtle.exportKey("spki", pair.publicKey));
      const pem = `-----BEGIN PUBLIC KEY-----\n${der.toString("base64").replace(/(.{64})/g, "$1\n")}\n-----END PUBLIC KEY-----\n`;
      await expect(parsePublicKey(pem)).rejects.toThrow(new RegExp(name));
    }
  });
});

async function policyOf(mode: string, pem: string): Promise<Policy> {
  const doc = await parsePolicyDocument(encoder.encode(JSON.stringify({ version: 1, rules: [{ ids: ["**"], mode, requirements: [{ signers: [{ public_key: pem }] }] }] })));
  const file = await newPolicyFile("mem.json", doc, async () => { throw new Error("no roots"); }, async () => { throw new Error("no roots"); });
  return new Policy([{ class: "user", name: "test", defaultMode: "", files: [file] }]);
}

describe("ML-DSA-87 capability check", () => {
  const pem = SIGNERS.cases.find((x: { name: string }) => x.name === "ML-DSA-87 key under the empty context").signer.public_key;

  it("refuses a rule above none on a runtime without ML-DSA-87", async () => {
    await expect(checkMldsaSigners(await policyOf("require", pem), async () => false)).rejects.toMatchObject({
      code: "config.signature_provider_unavailable",
      message: expect.stringMatching(/Node 24\.15\.0/),
    });
    await expect(checkMldsaSigners(await policyOf("require", pem), async () => false)).rejects.not.toMatchObject({ message: expect.stringMatching(/never/) });
  });

  it("loads a rule under none, and a runtime with ML-DSA-87", async () => {
    await checkMldsaSigners(await policyOf("none", pem), async () => false);
    await checkMldsaSigners(await policyOf("require", pem), async () => true);
  });
});

describe("policy timestamp option", () => {
  const inst = { name: "acme", trusted_root_file: "r.json", transparency_log: "required", timestamp: "required" };

  it("reads public_good and the instance member", async () => {
    const doc = await parsePolicyDocument(encoder.encode(JSON.stringify({ version: 1, public_good: { timestamp: "required" }, instances: [inst], rules: [] })));
    expect(doc.publicGoodTimestampRequired).toBe(true);
    expect(doc.instances[0].timestampRequired).toBe(true);
    const empty = await parsePolicyDocument(encoder.encode(JSON.stringify({ version: 1, public_good: {}, rules: [] })));
    expect(empty.publicGoodTimestampRequired).toBe(false);
  });

  it("refuses other values and members", async () => {
    for (const bad of [
      { version: 1, public_good: { timestamp: "always" }, rules: [] },
      { version: 1, public_good: { timestamps: "required" }, rules: [] },
      { version: 1, public_good: "required", rules: [] },
      { version: 1, instances: [{ ...inst, timestamp: "Required" }], rules: [] },
    ]) {
      await expect(parsePolicyDocument(encoder.encode(JSON.stringify(bad)))).rejects.toMatchObject({ code: "config.attestation_policy_unavailable" });
    }
  });

  it("raises public-good across files and keeps a file instance's option to its file", async () => {
    const root = await parseTrustedRoot(encoder.encode(JSON.stringify(SIGNERS.roots.tlog)));
    const pgRule = { ids: ["**"], mode: "require", requirements: [{ signers: [{ issuer: "i", identity: "a@acme.com" }] }] };
    const load = async (doc: object): Promise<PolicyFile> =>
      newPolicyFile("f.json", await parsePolicyDocument(encoder.encode(JSON.stringify(doc))), async () => root, async () => root);
    const user = await load({ version: 1, instances: [{ ...inst, certificate_transparency: "required" }], rules: [pgRule] });
    const repo = await load({ version: 1, public_good: { timestamp: "required" }, rules: [pgRule] });
    expect(user.instance("public-good")?.timestampRequired).toBe(false);
    new Policy([{ class: "user", name: "u", defaultMode: "", files: [user] }, { class: "repository", name: "r", defaultMode: "", files: [repo] }]);
    expect(user.instance("public-good")?.timestampRequired).toBe(true);
    expect(user.instance("acme")?.timestampRequired).toBe(true);
    expect(repo.instance("acme")).toBeUndefined();
  });
});

function pemOf(der: Buffer): string {
  return `-----BEGIN PUBLIC KEY-----\n${der.toString("base64").replace(/(.{64})/g, "$1\n")}\n-----END PUBLIC KEY-----\n`;
}

// Spec: §4.7.11 (Refusal reasons)
describe("refusal reasons", () => {
  it("end with crypto_profile", () => {
    expect(REASONS.slice(-2)).toEqual(["predicate_type", "crypto_profile"]);
    expect(laterReason("predicate_type", "crypto_profile")).toBe("crypto_profile");
  });
});
