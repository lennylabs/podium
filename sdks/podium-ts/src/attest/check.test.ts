// The §4.7.11 attestation check of the TypeScript SDK: the Go-generated step
// 8 and step 10 vectors, and the check over key-signed bundles built here
// and over the certificate-signed bundles of the vector file.
//
// Spec: §4.7.11 (Attestation check, Key-based signers)

import { createHash } from "node:crypto";
import { readFileSync } from "node:fs";
import { describe, expect, it } from "vitest";

import { BundleNotFound, BundleUnavailable, Checker, requirementFailure, type BundleSource, type Delivery } from "./check.js";
import { AttestationFailure, CODE_ATTESTATION_INVALID, CODE_ATTESTATION_MISSING, CODE_REGISTRY_UNREACHABLE } from "./failure.js";
import { newPolicyFile, parsePolicyDocument, Policy, PolicyFile, type Instance, type Mode, type SourceClass } from "./policy.js";
import { packageDigestCandidates, type CheckedRecord } from "./record.js";
import { parseTrustedRoot } from "./roots.js";
import { keySignedBundle, newTestKey, statementOf, type TestKey } from "./test_bundles.js";

const vectors = (name: string) => JSON.parse(readFileSync(new URL(`../../../../test/vectors/${name}`, import.meta.url), "utf-8"));
const CONSUMER = vectors("attestation-consumer.json");
const BUNDLES = vectors("attestation-bundles.json");

const enc = (s: string) => new TextEncoder().encode(s);
const digestOf = (b: Uint8Array) => "sha256:" + createHash("sha256").update(b).digest("hex");

function ruleRecord(id = "team/apply"): CheckedRecord {
  return {
    id,
    version: "1.0.0",
    type: "rule",
    content_hash: "",
    sensitivity: "",
    frontmatter: "---\ntype: rule\nversion: 1.0.0\n---\n\nApply.\n",
    manifest_body: "Apply.\n",
    skill_raw: "",
    resources: new Map(),
  };
}

function members(obj: Record<string, unknown>): Map<string, unknown> {
  const m = new Map<string, unknown>();
  for (const [k, v] of Object.entries(obj)) {
    m.set(k, Array.isArray(v) ? v.map((x) => new Map(Object.entries(x as object))) : v);
  }
  return m;
}

async function policyOf(text: string, opts: { class?: SourceClass; defaultMode?: Mode; root?: string } = {}): Promise<Policy> {
  const doc = await parsePolicyDocument(enc(text));
  const file = await newPolicyFile(
    "test-policy.json",
    doc,
    async () => parseTrustedRoot(enc(opts.root ?? "")),
    async () => parseTrustedRoot(enc(opts.root ?? "")),
  );
  return new Policy([{ class: opts.class ?? "user", name: "test", defaultMode: opts.defaultMode ?? "", files: [file] }]);
}

function keyPolicy(key: TestKey, mode: Mode, predicateType = ""): string {
  const req: Record<string, unknown> = { signers: [{ public_key: key.pem }] };
  if (predicateType) req.predicate_type = predicateType;
  return JSON.stringify({ version: 1, rules: [{ ids: ["**"], mode, requirements: [req] }] });
}

class MapSource implements BundleSource {
  constructor(private readonly results: Map<string, () => Uint8Array>) {}
  async bundle(digest: string): Promise<Uint8Array> {
    const r = this.results.get(digest);
    if (!r) throw new BundleNotFound(digest);
    return r();
  }
}

function sourceOf(...bundles: Uint8Array[]): { source: BundleSource; refs: Array<{ digest: string }> } {
  const results = new Map<string, () => Uint8Array>();
  for (const b of bundles) results.set(digestOf(b), () => b);
  return { source: new MapSource(results), refs: bundles.map((b) => ({ digest: digestOf(b) })) };
}

async function failureOf(p: Promise<unknown>): Promise<[string, string]> {
  try {
    await p;
    return ["", ""];
  } catch (e) {
    if (!(e instanceof AttestationFailure)) throw e;
    return [e.code, e.constraint];
  }
}

describe("requirement code vectors (step 10)", () => {
  for (const c of CONSUMER.requirement_codes) {
    it(c.name, () => {
      const f = requirementFailure(
        c.observations.map((o: Record<string, unknown>) => ({ ...o, predicateType: o.predicate_type, reason: o.reason || undefined })),
      );
      expect([f?.code ?? "", f?.constraint ?? ""]).toEqual([c.code, c.constraint]);
    });
  }
});

describe("fetch outcome vectors (steps 8 to 10)", () => {
  const key = newTestKey();
  for (const c of CONSUMER.fetch_outcome) {
    it(c.name, async () => {
      const results = new Map<string, () => Uint8Array>();
      const refs: Array<{ digest: string }> = [];
      (c.fetches as string[]).forEach((kind, j) => {
        let body = enc(`no bundle ${kind}${String.fromCharCode(97 + j)}`);
        if (kind === "too_large") body = enc("x".repeat(65));
        const d = digestOf(body);
        refs.push({ digest: d });
        results.set(d, () => {
          switch (kind) {
            case "not_found":
              throw new BundleNotFound(d);
            case "unavailable":
              throw new BundleUnavailable(d);
            case "unreachable":
              throw new TypeError("fetch failed");
            case "uncached":
              throw new AttestationFailure(CODE_ATTESTATION_MISSING, "", "not cached");
            case "invalid_response":
              throw new AttestationFailure(CODE_ATTESTATION_INVALID, "fetch", "invalid");
            case "digest_mismatch":
              return new Uint8Array([...enc("other "), ...body]);
          }
          return body;
        });
      });
      const checker = new Checker(await policyOf(keyPolicy(key, "require")), new MapSource(results), c.max_bytes || undefined);
      const d: Delivery = { request: { id: "team/apply", pin: "" }, record: ruleRecord(), members: members({ attestations: refs }) };
      expect(await failureOf(checker.verify(d))).toEqual([c.code, c.constraint]);
    });
  }
});

describe("key-signed bundles (§4.7.11 Key-based signers)", () => {
  const key = newTestKey();
  const other = newTestKey();

  async function signedFor(rec: CheckedRecord, opts: { name?: string; extra?: Array<{ name: string; digest: Record<string, string> }>; predicateType?: string } = {}) {
    const [digest] = await packageDigestCandidates(rec, { deprecated: false, replacedBy: "" });
    return statementOf(
      [{ name: opts.name ?? `${rec.id}@${rec.version}`, digest: { sha256: digest.slice(7) } }, ...(opts.extra ?? [])],
      opts.predicateType,
    );
  }

  async function run(bundle: Uint8Array, policyText: string, rec = ruleRecord()) {
    const { source, refs } = sourceOf(bundle);
    const checker = new Checker(await policyOf(policyText), source);
    return checker.verify({ request: { id: rec.id, pin: "" }, record: rec, members: members({ attestations: refs }) });
  }

  const twoKeys = (...keys: TestKey[]) =>
    JSON.stringify({ version: 1, rules: [{ ids: ["**"], mode: "require", requirements: [{ signers: keys.map((k) => ({ public_key: k.pem })) }] }] });

  // Spec: §4.7.11 (Attestation check, step 10), §7.5.3 (Attestation members).
  // Every bundle that meets a requirement is returned once, sorted by digest,
  // whatever order the references come in, as the Go consumer returns them.
  it("returns every bundle that meets a requirement, sorted by digest, in either reference order", async () => {
    const statement = await signedFor(ruleRecord());
    const bundles = [keySignedBundle(key, statement), keySignedBundle(other, statement)];
    const want = bundles.map(digestOf).sort();
    for (const order of [bundles, [...bundles].reverse()]) {
      const { source, refs } = sourceOf(...order);
      const checker = new Checker(await policyOf(twoKeys(key, other)), source);
      const rec = ruleRecord();
      const res = await checker.verify({ request: { id: rec.id, pin: "" }, record: rec, members: members({ attestations: refs }) });
      expect(res.accepted.map((a) => a.digest)).toEqual(want);
      expect(new Set(res.accepted.map((a) => a.identity))).toEqual(new Set([key.id, other.id]));
    }
  });

  // Spec: §4.7.11 (Attestation check, step 10). A signer whose root cannot be
  // used does not fail a requirement that another signer's bundle meets, in
  // either order of the signers or the bundles, and fails it when no bundle
  // meets it.
  it("does not fail a met requirement for a signer whose root cannot be used", async () => {
    const broken = { name: "broken", transparencyLog: false, certificateTransparency: false } as Instance;
    Object.defineProperty(broken, "root", {
      get() {
        throw new Error("test: the root cannot be loaded");
      },
    });
    const brokenSigner = { issuer: "https://accounts.google.com", identity: "alice@acme.com", instance: "broken" };
    const def = { name: "broken", trusted_root_file: "broken.json", transparency_log: "none", certificate_transparency: "none" };
    const policyWith = async (signers: unknown[]) => {
      const text = JSON.stringify({ version: 1, instances: [def], rules: [{ ids: ["**"], mode: "require", requirements: [{ signers }] }] });
      const file = new PolicyFile("test-policy.json", await parsePolicyDocument(enc(text)), new Map([["broken", broken]]));
      return new Policy([{ class: "user", name: "test", defaultMode: "", files: [file] }]);
    };
    const statement = await signedFor(ruleRecord());
    const good = keySignedBundle(key, statement);
    const bundles = [keySignedBundle(other, statement), good];
    const rec = ruleRecord();
    for (const signers of [[brokenSigner, { public_key: key.pem }], [{ public_key: key.pem }, brokenSigner]]) {
      for (const order of [bundles, [...bundles].reverse()]) {
        const { source, refs } = sourceOf(...order);
        const res = await new Checker(await policyWith(signers), source).verify({
          request: { id: rec.id, pin: "" },
          record: rec,
          members: members({ attestations: refs }),
        });
        expect(res.accepted.map((a) => a.digest)).toEqual([digestOf(good)]);
      }
    }
    const { source, refs } = sourceOf(...bundles);
    const alone = new Checker(await policyWith([brokenSigner]), source).verify({ request: { id: rec.id, pin: "" }, record: rec, members: members({ attestations: refs }) });
    expect(await failureOf(alone)).toEqual([CODE_ATTESTATION_INVALID, ""]);
  });

  // Spec: §4.7.11 (Attestation check, steps 5 and 10), §7.5.3 (Attestation
  // members). The package digest is the first candidate, in candidate order,
  // that a bundle meeting the first requirement lists. The bundle with the
  // lower digest lists the second candidate, so taking the first bundle's
  // candidate would give the wrong one.
  it("takes the package digest as the first candidate a meeting bundle lists, in either reference order", async () => {
    const rec = ruleRecord();
    const replacedBy = "team/apply-next";
    const candidates = await packageDigestCandidates(rec, { deprecated: false, replacedBy });
    expect(candidates).toHaveLength(2);
    const subject = (d: string) => statementOf([{ name: `${rec.id}@${rec.version}`, digest: { sha256: d.slice(7) } }]);
    let listsSecond = keySignedBundle(key, subject(candidates[1]));
    let listsFirst = keySignedBundle(other, subject(candidates[0]));
    for (let i = 0; i < 64 && digestOf(listsSecond) > digestOf(listsFirst); i++) {
      listsSecond = keySignedBundle(key, subject(candidates[1]));
      listsFirst = keySignedBundle(other, subject(candidates[0]));
    }
    expect(digestOf(listsSecond) < digestOf(listsFirst)).toBe(true);
    for (const order of [
      [listsSecond, listsFirst],
      [listsFirst, listsSecond],
    ]) {
      const { source, refs } = sourceOf(...order);
      const res = await new Checker(await policyOf(twoKeys(key, other)), source).verify({
        request: { id: rec.id, pin: "" },
        record: rec,
        members: members({ attestations: refs, replaced_by: replacedBy }),
      });
      expect(res.candidates).toEqual(candidates);
      expect(res.packageDigest).toBe(candidates[0]);
      expect(res.accepted.map((a) => a.digest)).toEqual([digestOf(listsSecond), digestOf(listsFirst)]);
    }
  });

  it("accepts a bundle that lists the record under the signer's key, whatever its keyid and hint", async () => {
    const res = await run(keySignedBundle(key, await signedFor(ruleRecord()), { hint: "another" }), keyPolicy(key, "require"));
    expect(res.checked).toBe(true);
    expect(res.accepted).toEqual([expect.objectContaining({ instance: "", issuer: "", identity: key.id })]);
    expect(res.packageDigest).toBe(res.candidates[0]);
  });

  it("reads no timestamp of a key-signed bundle, so a timestamp that does not verify changes nothing", async () => {
    const bundle = keySignedBundle(key, await signedFor(ruleRecord()), { timestamps: [Buffer.from("not a token").toString("base64")] });
    expect((await run(bundle, keyPolicy(key, "require"))).accepted).toHaveLength(1);
  });

  it("refuses a bundle of another key as untrusted, and one with no matching subject as a mismatch", async () => {
    const statement = await signedFor(ruleRecord());
    expect(await failureOf(run(keySignedBundle(other, statement), keyPolicy(key, "require")))).toEqual([
      "materialize.attestation_invalid",
      "signature",
    ]);
    const wrong = await signedFor(ruleRecord(), { name: "team/apply@2.0.0" });
    expect(await failureOf(run(keySignedBundle(key, wrong), keyPolicy(key, "require")))).toEqual([
      "materialize.attestation_mismatch",
      "subject",
    ]);
  });

  it("refuses a bundle of another predicate type", async () => {
    const statement = await signedFor(ruleRecord(), { predicateType: "https://example.com/review/v1" });
    expect(await failureOf(run(keySignedBundle(key, statement), keyPolicy(key, "require", "https://slsa.dev/provenance/v1")))).toEqual([
      "materialize.attestation_mismatch",
      "predicate_type",
    ]);
  });

  it("applies the signed-time rule and refuses a log entry", async () => {
    const rec = ruleRecord();
    const twoTimes = await signedFor(rec, {
      extra: [
        { name: ".podium/signed-at/1700000000", digest: { sha256: "a".repeat(64) } },
        { name: ".podium/signed-at/1700000001", digest: { sha256: "a".repeat(64) } },
      ],
    });
    expect(await failureOf(run(keySignedBundle(key, twoTimes), keyPolicy(key, "require")))).toEqual([CODE_ATTESTATION_INVALID, "reserved_subject"]);
    const layerOnly = await signedFor(rec, { extra: [{ name: ".podium/layer", digest: { sha256: "a".repeat(64) } }] });
    expect(await failureOf(run(keySignedBundle(key, layerOnly), keyPolicy(key, "require")))).toEqual([CODE_ATTESTATION_INVALID, "reserved_subject"]);
    const badForm = await signedFor(rec, { extra: [{ name: ".podium/signed-at/017", digest: { sha256: "a".repeat(64) } }] });
    expect(await failureOf(run(keySignedBundle(key, badForm), keyPolicy(key, "require")))).toEqual([CODE_ATTESTATION_INVALID, "reserved_subject"]);
    const timed = await signedFor(rec, {
      extra: [
        { name: ".podium/layer", digest: { sha256: "a".repeat(64) } },
        { name: ".podium/signed-at/1700000000", digest: { sha256: "a".repeat(64) } },
      ],
    });
    expect((await run(keySignedBundle(key, timed), keyPolicy(key, "require"))).accepted).toHaveLength(1);
    const logged = keySignedBundle(key, await signedFor(rec), { tlogEntries: [{}] });
    expect((await failureOf(run(logged, keyPolicy(key, "require"))))[0]).toBe(CODE_ATTESTATION_INVALID);
  });

  it("refuses a bundle that breaks the bundle and envelope conditions", async () => {
    const statement = await signedFor(ruleRecord());
    const cases: Array<[Uint8Array, string]> = [
      [keySignedBundle(key, statement, { mediaType: "application/vnd.dev.sigstore.bundle+json;version=0.1" }), "media_type"],
      [keySignedBundle(key, statement, { payloadType: "text/plain" }), "payload"],
      [keySignedBundle(key, statement, { signatures: 2 }), "payload"],
      [keySignedBundle(key, '{"_type":"https://in-toto.io/Statement/v1","_type":"x","subject":[],"predicateType":"p"}'), "payload"],
      [enc("{not json"), "parse"],
    ];
    for (const [bundle, reason] of cases) {
      expect(await failureOf(run(bundle, keyPolicy(key, "require")))).toEqual([CODE_ATTESTATION_INVALID, reason]);
    }
  });

  it("warns under warn, delivers the record, and runs no check under none", async () => {
    const wrong = keySignedBundle(key, await signedFor(ruleRecord(), { name: "team/apply@9.9.9" }));
    const res = await run(wrong, keyPolicy(key, "warn"));
    expect(res.warnings.map((w) => w.warningText("team/apply"))).toEqual([
      "team/apply: materialize.attestation_mismatch (constraint subject)",
    ]);
    const none = await run(wrong, JSON.stringify({ version: 1, rules: [{ ids: ["**"], mode: "none" }] }));
    expect([none.checked, none.warnings]).toEqual([false, []]);
  });

  it("binds the request under every mode, none included", async () => {
    const checker = new Checker(undefined, undefined);
    const d: Delivery = { request: { id: "personal/x", pin: "" }, record: ruleRecord("finance/pay"), members: new Map() };
    expect(await failureOf(checker.verify(d))).toEqual(["materialize.request_mismatch", "id"]);
    const bad: Delivery = { request: { id: "GIT~1", pin: "" }, record: ruleRecord("GIT~1"), members: new Map() };
    expect(await failureOf(checker.verify(bad))).toEqual(["materialize.request_mismatch", "id_form"]);
    const rec = ruleRecord();
    rec.resources.set("a/../b", "sha256:" + "0".repeat(64));
    expect(await failureOf(checker.verify({ request: { id: rec.id, pin: "" }, record: rec, members: new Map() }))).toEqual([
      "materialize.request_mismatch",
      "resource_path",
    ]);
  });

  it("reports an unreachable registry when no bundle could be fetched", async () => {
    const source: BundleSource = { bundle: async () => Promise.reject(new AttestationFailure(CODE_REGISTRY_UNREACHABLE, "", "down")) };
    const checker = new Checker(await policyOf(keyPolicy(key, "require")), source);
    const d: Delivery = {
      request: { id: "team/apply", pin: "" },
      record: ruleRecord(),
      members: members({ attestations: [{ digest: "sha256:" + "b".repeat(64) }] }),
    };
    expect((await failureOf(checker.verify(d)))[0]).toBe(CODE_REGISTRY_UNREACHABLE);
    expect(await failureOf(new Checker(await policyOf(keyPolicy(key, "require")), undefined).verify(d))).toEqual([CODE_ATTESTATION_MISSING, ""]);
  });

  it("refuses an ID that no rule matches under a default of require, and a user require met by no user rule", async () => {
    const policyText = JSON.stringify({ version: 1, rules: [{ ids: ["finance/**"], mode: "require", requirements: [{ signers: [{ public_key: key.pem }] }] }] });
    const checker = new Checker(await policyOf(policyText, { defaultMode: "require" }), undefined);
    const d: Delivery = { request: { id: "team/apply", pin: "" }, record: ruleRecord(), members: new Map() };
    expect(await failureOf(checker.verify(d))).toEqual(["materialize.attestation_untrusted", "user_rule"]);
    const repo = new Checker(await policyOf(policyText, { class: "repository", defaultMode: "require" }), undefined);
    expect(await failureOf(repo.verify(d))).toEqual(["materialize.attestation_untrusted", "no_rule"]);
  });
});

describe("certificate-signed bundles through the check", () => {
  it("accepts the vector bundle for its signer and reports a mismatch for a record it does not list", async () => {
    const c = BUNDLES.cases.find((x: { name: string }) => x.name === "valid on a timestamp-only instance");
    const bundle = enc(c.bundle);
    const root = JSON.stringify(BUNDLES.roots.github);
    const policyText = JSON.stringify({
      version: 1,
      instances: [{ name: "github", trusted_root_file: "github.json" }],
      rules: [{ ids: ["**"], mode: "require", requirements: [{ signers: [{ ...c.signer, instance: "github" }] }] }],
    });
    const { source, refs } = sourceOf(bundle);
    const checker = new Checker(await policyOf(policyText, { root }), source);
    const d: Delivery = { request: { id: "team/apply", pin: "" }, record: ruleRecord(), members: members({ attestations: refs }) };
    expect(await failureOf(checker.verify(d))).toEqual(["materialize.attestation_mismatch", "subject"]);
    // A second verification of the same bundle is served from the memo.
    expect(await failureOf(checker.verify(d))).toEqual(["materialize.attestation_mismatch", "subject"]);
    const otherSigner = JSON.stringify({
      version: 1,
      instances: [{ name: "github", trusted_root_file: "github.json" }],
      rules: [{ ids: ["**"], mode: "require", requirements: [{ signers: [{ issuer: "https://accounts.acme.com", identity: "bob@acme.com", instance: "github" }] }] }],
    });
    const untrusted = new Checker(await policyOf(otherSigner, { root }), source);
    expect(await failureOf(untrusted.verify(d))).toEqual(["materialize.attestation_untrusted", "signer"]);
  });
});
