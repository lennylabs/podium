// Runs the Go-generated cross-language vectors of the §4.7.6 digests and the
// §4.7.11 request binding and record checks through the TypeScript port.
// test/vectors/attestation.json and test/vectors/attestation-consumer.json
// are written by test/vectors/attestation_test.go and
// attestation_consumer_test.go, so a case that fails here is an SDK
// divergence from Go.
//
// Spec: §4.7.6, §4.7.11

import { readFileSync } from "node:fs";
import { describe, expect, it } from "vitest";

import { decodeJsonText } from "../delivery.js";
import { AttestationFailure } from "./failure.js";
import {
  checkDocumentSlots,
  checkManifestBody,
  expectedSubjectName,
  isSynthesizedDocument,
  LAYER_DIGEST_TAG_2,
  layerDigestSerialization,
  packageDigest,
  packageDigest2,
  PACKAGE_DIGEST_TAG_2,
  packageDigestCandidates,
  packageDigestSerialization,
  readLifecycle,
  readReferences,
  type CheckedRecord,
} from "./record.js";
import { bindBatch, bindRequest, checkRequestedID, checkResourcePath } from "./request.js";

const vectors = (name: string) =>
  JSON.parse(readFileSync(new URL(`../../../../test/vectors/${name}`, import.meta.url), "utf-8"));

const DIGESTS = vectors("attestation.json");
const CONSUMER = vectors("attestation-consumer.json");

function b64(bytes: Uint8Array): string {
  return Buffer.from(bytes).toString("base64");
}

// failureOf runs fn and returns the code and constraint of its failure, empty
// strings when it does not throw.
async function failureOf(fn: () => unknown): Promise<[string, string]> {
  try {
    await fn();
    return ["", ""];
  } catch (e) {
    if (!(e instanceof AttestationFailure)) throw e;
    return [e.code, e.constraint];
  }
}

describe("package digest vectors (§4.7.6)", () => {
  for (const c of DIGESTS.package_digest) {
    it(c.name, async () => {
      const entries = new Map<string, string>(c.entries.map((e: { path: string; digest: string }) => [e.path, e.digest]));
      const r = c.resolution;
      const fields =
        r.state === "resolved"
          ? { type: r.type, sensitivity: r.sensitivity, deprecated: r.deprecated, replacedBy: r.replaced_by }
          : undefined;
      expect(b64(packageDigestSerialization(fields, entries))).toBe(c.serialization_base64);
      expect(await packageDigest(fields, entries)).toBe(c.package_digest);
      // Spec: §4.7.6 (SHA-384 forms) — the /2 form frames the same values.
      const entries2 = new Map<string, string>(c.entries_2.map((e: { path: string; digest: string }) => [e.path, e.digest]));
      expect(b64(packageDigestSerialization(fields, entries2, PACKAGE_DIGEST_TAG_2))).toBe(c.serialization_2_base64);
      expect(await packageDigest2(fields, entries2)).toBe(c.package_digest_2);
    });
  }
});

describe("layer digest vectors (§4.7.6)", () => {
  for (const c of DIGESTS.layer_digest) {
    it(c.name, () => {
      const files = new Map<string, string>(c.layer_files.map((f: { path: string; digest: string }) => [f.path, f.digest]));
      const subjects = c.subjects.map((s: { name: string; package_digest: string }) => ({ name: s.name, digest: s.package_digest }));
      expect(b64(layerDigestSerialization(subjects, files))).toBe(c.serialization_base64);
      const files2 = new Map<string, string>(c.layer_files.map((f: { path: string; digest_2: string }) => [f.path, f.digest_2]));
      const subjects2 = c.subjects.map((s: { name: string; package_digest_2: string }) => ({ name: s.name, digest: s.package_digest_2 }));
      expect(b64(layerDigestSerialization(subjects2, files2, LAYER_DIGEST_TAG_2))).toBe(c.serialization_2_base64);
    });
  }
});

describe("well-formed vectors (§4.7.11)", () => {
  for (const c of CONSUMER.well_formed) {
    it(`${c.kind} ${c.name}`, async () => {
      const check = c.kind === "id" ? checkRequestedID : checkResourcePath;
      const [code, constraint] = await failureOf(() => check(c.value));
      expect(constraint).toBe(c.constraint);
      expect(code).toBe(c.constraint ? "materialize.request_mismatch" : "");
    });
  }
});

describe("request binding vectors (§4.7.11)", () => {
  for (const c of CONSUMER.request_binding) {
    it(c.name, async () => {
      const [, constraint] = await failureOf(() =>
        bindRequest(
          { id: c.requested_id, pin: c.pin, layer: c.layer, requireLayerVerification: c.require_layer_verification },
          {
            id: c.served_id,
            version: c.served_version,
            contentHash: c.served_content_hash,
            contentDigest: c.served_content_digest,
            recordVersion: c.served_record_version,
            layer: c.served_layer,
          },
        ),
      );
      expect(constraint).toBe(c.constraint);
    });
  }
});

describe("batch binding vectors (§4.7.11)", () => {
  for (const c of CONSUMER.batch_binding) {
    it(c.name, () => {
      const got = bindBatch(
        c.requested,
        c.version_pins,
        c.entries.map((e: { id: string; version: string; record_version: number; layer: string }) => ({
          id: e.id,
          version: e.version,
          contentHash: "",
          recordVersion: e.record_version,
          layer: e.layer,
        })),
        { layerPins: c.layer_pins, requireLayerVerification: c.require_layer_verification },
      );
      expect(got.map((e) => (e instanceof AttestationFailure ? e.constraint : ""))).toEqual(c.constraints);
    });
  }
});

function recordOf(r: Record<string, unknown>): CheckedRecord {
  return {
    id: r.id as string,
    version: r.version as string,
    type: r.type as string,
    content_hash: "",
    sensitivity: r.sensitivity as string,
    frontmatter: r.frontmatter as string,
    manifest_body: r.manifest_body as string,
    skill_raw: r.skill_raw as string,
    resources: new Map(Object.entries(r.resources as Record<string, string>)),
  };
}

// membersOf builds the exact-name member map of a response from the raw
// JSON members of a case, absent where the case omits one.
function membersOf(c: Record<string, unknown>): Map<string, unknown> {
  const obj: Record<string, unknown> = {};
  for (const name of ["deprecated", "replaced_by"]) if (name in c) obj[name] = c[name];
  return decodeJsonText(new TextEncoder().encode(JSON.stringify(obj))) as Map<string, unknown>;
}

describe("record check vectors (§4.7.11 steps 2 to 6)", () => {
  for (const c of CONSUMER.record_checks) {
    it(c.name, async () => {
      const rec = recordOf(c.record);
      let candidates: string[] = [];
      let name = "";
      const [code, constraint] = await failureOf(async () => {
        checkDocumentSlots(rec);
        checkManifestBody(rec);
        const life = readLifecycle(membersOf(c));
        candidates = await packageDigestCandidates(rec, life);
        name = expectedSubjectName(c.requested_id, rec);
      });
      expect([code, constraint]).toEqual([c.code, c.constraint]);
      // A refused record carries no step 4 verdict in the vectors, so an
      // implementation compares the failure alone.
      if (c.code === "") {
        expect(isSynthesizedDocument(rec)).toBe(c.synthesized);
        expect(candidates).toEqual(c.candidates);
        expect(name).toBe(c.subject_name);
        expect(candidates.includes(c.signed_digest)).toBe(c.matches_signed);
      }
    });
  }
});

describe("reference vectors (§4.7.11 step 7)", () => {
  for (const c of CONSUMER.references) {
    it(c.name, async () => {
      const members = decodeJsonText(new TextEncoder().encode(JSON.stringify({ attestations: c.attestations }))) as Map<
        string,
        unknown
      >;
      let digests: string[] = [];
      const [code, constraint] = await failureOf(() => {
        digests = readReferences(members);
      });
      expect([code, constraint]).toEqual([c.code, c.constraint]);
      expect(digests).toEqual(c.digests);
    });
  }
});
