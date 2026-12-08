// ML-DSA-87 verification keys and delivery record version 4.
//
// The Go-generated version 4 and ML-DSA-87 vectors run through the decoders,
// and the client verifies version 4 loads and batch entries through a stub
// registry. A test that makes or verifies an ML-DSA-87 signature is skipped,
// with the requirement in its name, on a runtime whose Web Crypto lacks
// ML-DSA-87 (Node 22); the refusal of such a runtime is tested on every
// runtime by simulating it, and on Node 22 also for real.
//
// Spec: §4.7.9 (Key formats), §4.7.10 (Record version 4, Delivery signature
// envelope, Record version changes), §7.6.3

import { mkdir, writeFile } from "node:fs/promises";
import { join } from "node:path";

import { describe, expect, it, vi } from "vitest";

import {
  CONTEXT_ARTIFACT,
  checkDelivery,
  parseBatchResponse,
  parseKeyFile,
  parseLoadResponse,
  parseVerifyKeyList,
  RECORD_V4,
  verifyEnvelope,
  type Served,
  type Verification,
} from "./delivery.js";
import { Client, RegistryError } from "./index.js";
import {
  b64,
  digest384,
  isolateVerification,
  MLDSA_RUNTIME,
  MLDSA_SKIP,
  MLDSA_VECTOR_PUBLIC_KEY,
  MLDSA_VECTOR_SEED,
  mldsaSignEnvelope,
  served,
  stubRegistry,
  unb64,
  VECTOR_KEY,
  VECTOR_PUBLIC_KEY,
  VECTORS,
} from "./test_support.js";

const iso = isolateVerification();

const OK = "ok";
const UNAVAILABLE = "config.signature_provider_unavailable";
const SIGNATURE_INVALID = "materialize.signature_invalid";
const REGISTRY = "http://registry.test";
const BOTH_KEYS = `${MLDSA_VECTOR_PUBLIC_KEY},${VECTOR_PUBLIC_KEY}`;
const NEVER: Verification = { policy: "never", keys: [] };
const SEED_LINE = `private: ${b64(MLDSA_VECTOR_SEED)}\n`;

// itMldsa runs a test only on a runtime that verifies ML-DSA-87, and names the
// requirement in the skipped test's title elsewhere.
const itMldsa = MLDSA_RUNTIME ? it : (name: string, fn: () => Promise<void>) => it.skip(`${name} [${MLDSA_SKIP}]`, fn);

interface Case {
  name: string;
  outcome: string;
  [k: string]: unknown;
}

function cases(section: string): Case[] {
  return VECTORS[section] as Case[];
}

async function expectCode(p: Promise<unknown> | (() => unknown), code: string): Promise<RegistryError> {
  const err = await (typeof p === "function" ? Promise.resolve().then(p) : p).then(
    () => undefined,
    (e: unknown) => e,
  );
  expect(err).toBeInstanceOf(RegistryError);
  expect((err as RegistryError).code).toBe(code);
  return err as RegistryError;
}

// simulateIncapableRuntime makes Web Crypto refuse ML-DSA-87 key generation as
// Node 22 does, so the runtime check reads the runtime as incapable.
function simulateIncapableRuntime(): void {
  const subtle = globalThis.crypto.subtle;
  const generateKey = subtle.generateKey.bind(subtle);
  vi.spyOn(subtle, "generateKey").mockImplementation(((alg: AlgorithmIdentifier, ...rest: unknown[]) => {
    const name = typeof alg === "string" ? alg : alg.name;
    if (name === "ML-DSA-87") return Promise.reject(new DOMException("Unrecognized algorithm name", "NotSupportedError"));
    return (generateKey as (...a: unknown[]) => unknown)(alg, ...rest);
  }) as typeof subtle.generateKey);
}

function expectRuntimeMessage(err: RegistryError): void {
  expect(err.message).toContain("Node 24.15.0");
  expect(err.message).toContain("Node 26");
  // Spec: §7.6.3 — the message offers no policy as a remedy.
  expect(err.message).not.toContain("never");
  expect(err.message).not.toContain("PODIUM_VERIFY_SIGNATURES");
}

function rule(name = "acme/rule", record = RECORD_V4, layer = "team-finance"): Promise<Record<string, unknown>> {
  return digest384(`stored ${name}`).then((contentDigest) => ({
    id: name,
    type: "rule",
    version: "1.0.0",
    content_hash: "sha256:" + "ab".repeat(32),
    content_digest: contentDigest,
    sensitivity: "internal",
    artifact_revision: "2025-06-01T12:34:56.789012Z",
    frontmatter: `---\nname: ${name}\n---\nBody.\n`,
    manifest_body: "Body.\n",
    delivery_record: record,
    layer,
  }));
}

function client(reply: unknown, opts: Record<string, unknown> = {}): { c: Client; stub: ReturnType<typeof stubRegistry> } {
  const stub = stubRegistry({ "/v1/load_artifact": reply, "/v1/artifacts:batchLoad": reply });
  return { c: new Client({ registry: REGISTRY, fetcher: stub.fetcher, ...opts }), stub };
}

async function writeKeyFile(text: string): Promise<string> {
  const dir = join(iso.home, ".podium", "standalone");
  await mkdir(dir, { recursive: true });
  const path = join(dir, "registry-signing.key");
  await writeFile(path, text);
  return path;
}

// ---------------------------------------------------------------------------
// Vectors.
// ---------------------------------------------------------------------------

describe("version 4 and ML-DSA-87 vectors", () => {
  for (const c of cases("responses_v4")) {
    // Spec: §4.7.10 — a version 4 record is the version 3 serialization under
    // the version 4 tag, so a body that claims one version under the other's
    // hash, or whose layer or content digest changed after hashing, is refused.
    it(`response_v4: ${c.name}`, async () => {
      const call = parseLoadResponse(unb64(c.body_base64 as string)).then(async (p) => {
        await checkDelivery(p.served, NEVER);
        return p.served;
      });
      if (c.outcome !== OK) {
        await expectCode(call, c.outcome);
        return;
      }
      const s = await call;
      expect(s.hash).toBe(c.served_hash);
      expect(s.record.record_version).toBe(RECORD_V4);
      expect(s.record.layer).toBe(c.layer ?? "");
      if (!MLDSA_RUNTIME) return;
      // Spec: §4.7.10 (Delivery signature envelope) — the signature verifies
      // under the ML-DSA-87 key and under no Ed25519 key of the set.
      await checkDelivery(s, { policy: "always", keys: parseVerifyKeyList(BOTH_KEYS) });
      await expectCode(checkDelivery(s, { policy: "always", keys: parseVerifyKeyList(VECTOR_PUBLIC_KEY) }), SIGNATURE_INVALID);
    });
  }

  for (const c of cases("batch_v4")) {
    // Spec: §4.7.10, §7.6.2
    it(`batch_v4: ${c.name}`, async () => {
      const entries = await parseBatchResponse(unb64(c.body_base64 as string));
      const want = c.entries as Case[];
      expect(entries).toHaveLength(want.length);
      for (const [i, entry] of entries.entries()) {
        const s = entry.served as Served;
        if (want[i].outcome !== OK) {
          await expectCode(checkDelivery(s, NEVER), want[i].outcome);
          continue;
        }
        await checkDelivery(s, NEVER);
        expect(s.hash).toBe(want[i].served_hash);
        expect(s.record.record_version).toBe(RECORD_V4);
        expect(s.record.layer).toBe(want[i].layer ?? "");
        if (MLDSA_RUNTIME) await checkDelivery(s, { policy: "always", keys: parseVerifyKeyList(MLDSA_VECTOR_PUBLIC_KEY) });
      }
    });
  }

  for (const c of cases("envelope_mldsa")) {
    const keys = (c.keys as string[]).map(unb64);
    const needsRuntime = keys.some((k) => k.length === 2592);
    // Spec: §4.7.9 — an ML-DSA-87 envelope verifies under its purpose's
    // context only, and under no Ed25519 key.
    (needsRuntime ? itMldsa : it)(`envelope_mldsa: ${c.name}`, async () => {
      const call = verifyEnvelope(c.envelope as string, c.signed_hash as string, keys, c.context as string);
      if (c.outcome !== OK) {
        await expectCode(call, c.outcome);
        return;
      }
      expect(await call).toBe(c.key_id);
    });
  }

  for (const c of cases("verify_key_list_mldsa")) {
    // Spec: §4.7.9 (Key formats) — a key list holds keys of either algorithm,
    // told apart by length, and a seed in place of a public key reads as an
    // Ed25519 key.
    it(`verify_key_list_mldsa: ${c.name}`, async () => {
      if (c.outcome !== OK) {
        await expectCode(() => parseVerifyKeyList(c.input as string), c.outcome);
        return;
      }
      expect(parseVerifyKeyList(c.input as string).map((k) => b64(k))).toEqual(c.keys);
    });
  }

  for (const c of cases("key_file_mldsa")) {
    // Spec: §4.7.9 (Key formats) — an ML-DSA-87 seed on the private: line must
    // derive the public: key.
    ((c.input as string).startsWith(SEED_LINE) ? itMldsa : it)(`key_file_mldsa: ${c.name}`, async () => {
      if (c.outcome !== OK) {
        await expectCode(parseKeyFile(c.input as string), c.outcome);
        return;
      }
      expect((await parseKeyFile(c.input as string)).map((k) => b64(k))).toEqual(c.keys);
    });
  }
});

// ---------------------------------------------------------------------------
// The runtime check.
// ---------------------------------------------------------------------------

describe("the ML-DSA-87 runtime check", () => {
  // Spec: §7.6.3 — a key list that holds an ML-DSA-87 key on a runtime without
  // ML-DSA-87 verification fails before the first registry request with
  // config.signature_provider_unavailable naming the runtime requirement.
  // Matrix: §6.10 (config.signature_provider_unavailable)
  for (const [label, keys] of [
    ["alone", MLDSA_VECTOR_PUBLIC_KEY],
    ["with an Ed25519 key", BOTH_KEYS],
  ]) {
    it(`refuses an ML-DSA-87 key ${label} on an incapable runtime`, async () => {
      simulateIncapableRuntime();
      const { c, stub } = client(await served(await rule()), { verifyKeys: keys });
      const err = await expectCode(c.loadArtifact("acme/rule"), UNAVAILABLE);
      expect(err.message).toContain("verifyKeys: the verification key set holds an ML-DSA-87 key");
      expectRuntimeMessage(err);
      expect(stub.requests).toEqual([]);
    });
  }

  // Spec: §7.6.3 — fromEnv resolves the variable before the client exists.
  it("refuses the variable's ML-DSA-87 key in fromEnv on an incapable runtime", async () => {
    simulateIncapableRuntime();
    vi.stubEnv("PODIUM_REGISTRY", REGISTRY);
    vi.stubEnv("PODIUM_SIGNATURE_VERIFY_KEY", MLDSA_VECTOR_PUBLIC_KEY);
    const err = await expectCode(Client.fromEnv(), UNAVAILABLE);
    expect(err.message).toContain("PODIUM_SIGNATURE_VERIFY_KEY: the verification key set holds an ML-DSA-87 key");
    expectRuntimeMessage(err);
  });

  // Spec: §4.7.9 (Key formats), §7.6.3 — the key file reaches the same check,
  // and a seed on its private: line needs the runtime to be checked against
  // the public: line.
  for (const [label, text] of [
    ["public line", `public: ${MLDSA_VECTOR_PUBLIC_KEY}\nverify: ${VECTOR_PUBLIC_KEY}\n`],
    ["seed", `${SEED_LINE}public: ${MLDSA_VECTOR_PUBLIC_KEY}\n`],
  ]) {
    it(`refuses a key file with an ML-DSA-87 ${label} on an incapable runtime`, async () => {
      simulateIncapableRuntime();
      const path = await writeKeyFile(text);
      const { c } = client(await served(await rule()));
      const err = await expectCode(c.loadArtifact("acme/rule"), UNAVAILABLE);
      expect(err.message).toContain(path);
      expectRuntimeMessage(err);
    });
  }

  // Spec: §7.6.3 — an Ed25519 key set needs no ML-DSA-87 runtime, and the
  // never policy resolves no key.
  it("accepts an Ed25519 key set and never on an incapable runtime", async () => {
    simulateIncapableRuntime();
    const body = await served(await rule("acme/rule", 3), { signWith: VECTOR_KEY });
    expect((await client(body, { verifyKeys: VECTOR_PUBLIC_KEY }).c.loadArtifact("acme/rule")).deliveryRecord).toBe(3);
    const art = await client(body, { verifyKeys: MLDSA_VECTOR_PUBLIC_KEY, verifySignatures: "never" }).c.loadArtifact("acme/rule");
    expect(art.deliveryRecord).toBe(3);
  });

  // Spec: §7.6.3 — on a runtime without ML-DSA-87 (Node 22) the real check
  // refuses.
  (MLDSA_RUNTIME ? it.skip : it)("refuses an ML-DSA-87 key on this runtime", async () => {
    const { c } = client({}, { verifyKeys: MLDSA_VECTOR_PUBLIC_KEY });
    expectRuntimeMessage(await expectCode(c.loadArtifact("acme/rule"), UNAVAILABLE));
  });
});

// ---------------------------------------------------------------------------
// Record version 4 through the client.
// ---------------------------------------------------------------------------

describe("record version 4", () => {
  // Spec: §4.7.10 (Record version 4, Delivery signature envelope) — a version
  // 4 record verifies under the ML-DSA-87 key, the client names version 4, and
  // the layer the record frames is attested.
  itMldsa("verifies a version 4 load under the ML-DSA-87 key", async () => {
    const stub = stubRegistry({
      "/v1/load_artifact": await served(await rule(), { signWithMldsa: MLDSA_VECTOR_SEED }),
    });
    let header = "";
    const fetcher: typeof fetch = async (input, init) => {
      header = new Headers(init?.headers).get("X-Podium-Delivery-Record") ?? "";
      return stub.fetcher(input, init);
    };
    const c = new Client({ registry: REGISTRY, fetcher, verifyKeys: BOTH_KEYS });
    const art = await c.loadArtifact("acme/rule", undefined, { layer: "team-finance" });
    expect(header).toBe("4");
    expect(art.deliveryRecord).toBe(4);
    expect(art.layer).toBe("team-finance");
  });

  // Spec: §4.7.10 (Record version changes), §4.7.11 (Request binding) — every
  // version 3 rule applies to version 4: a version 4 record of a layer other
  // than the one the request names is refused with the constraint layer.
  // Matrix: §6.10 (materialize.request_mismatch)
  it("refuses a version 4 record of a substituted layer", async () => {
    const { c } = client(await served(await rule("acme/rule", RECORD_V4, "alice-personal")));
    const err = await expectCode(c.loadArtifact("acme/rule", undefined, { layer: "team-finance" }), "materialize.request_mismatch");
    expect(err.details).toEqual({ constraint: "layer" });
  });

  // Spec: §4.7.10 (Layer verification setting) — a version 4 record frames a
  // layer, so the setting accepts it as it accepts version 3.
  it("accepts a version 4 record under layer verification", async () => {
    const art = await client(await served(await rule()), { requireLayerVerification: true }).c.loadArtifact("acme/rule");
    expect(art.deliveryRecord).toBe(4);
    expect(art.layer).toBe("team-finance");
  });

  // Spec: §4.7.10 step 7 — a layer member rewritten after hashing no longer
  // reproduces the delivery hash.
  it("refuses a version 4 layer rewritten after hashing", async () => {
    const body = { ...(await served(await rule())), layer: "alice-personal" };
    await expectCode(client(body).c.loadArtifact("acme/rule"), "materialize.content_hash_mismatch");
  });

  // Spec: §4.7.10 (Delivery signature envelope) — an envelope whose algorithm
  // is not the record version's is refused, even under a key set that holds
  // a key that would verify it.
  itMldsa("refuses a version 4 record with an Ed25519 signature", async () => {
    const body = await served(await rule(), { signWith: VECTOR_KEY });
    await expectCode(client(body, { verifyKeys: BOTH_KEYS }).c.loadArtifact("acme/rule"), SIGNATURE_INVALID);
  });

  itMldsa("refuses a version 3 record with an ML-DSA-87 signature", async () => {
    const body = await served(await rule("acme/rule", 3), { signWithMldsa: MLDSA_VECTOR_SEED });
    await expectCode(client(body, { verifyKeys: BOTH_KEYS }).c.loadArtifact("acme/rule"), SIGNATURE_INVALID);
  });

  // Spec: §4.7.10 (Record version changes) — the key set is the version 4
  // floor: a set without an Ed25519 key refuses version 3, and a set without
  // an ML-DSA-87 key refuses version 4.
  itMldsa("refuses version 3 under a key set without an Ed25519 key", async () => {
    const body = await served(await rule("acme/rule", 3), { signWith: VECTOR_KEY });
    const err = await expectCode(client(body, { verifyKeys: MLDSA_VECTOR_PUBLIC_KEY }).c.loadArtifact("acme/rule"), SIGNATURE_INVALID);
    expect(err.message).toContain("holds no Ed25519 key");
  });

  it("refuses version 4 under a key set without an ML-DSA-87 key", async () => {
    // The client refuses before it decodes the envelope, so any value serves.
    const body = { ...(await served(await rule())), delivery_signature: "{}" };
    const err = await expectCode(client(body, { verifyKeys: VECTOR_PUBLIC_KEY }).c.loadArtifact("acme/rule"), SIGNATURE_INVALID);
    expect(err.message).toContain("holds no ML-DSA-87 key");
  });

  // Spec: §4.7.9 — an ML-DSA-87 envelope made under another purpose's context
  // does not verify as a delivery signature.
  itMldsa("refuses a version 4 signature made under the artifact context", async () => {
    const body = await served(await rule());
    body.delivery_signature = await mldsaSignEnvelope(MLDSA_VECTOR_SEED, body.delivery_hash as string, CONTEXT_ARTIFACT);
    await expectCode(client(body, { verifyKeys: MLDSA_VECTOR_PUBLIC_KEY }).c.loadArtifact("acme/rule"), SIGNATURE_INVALID);
  });

  // Spec: §4.7.10, §7.6.2 — version 4 batch entries verify per entry, and the
  // batch body names version 4.
  itMldsa("verifies version 4 batch entries per entry", async () => {
    const other = new Uint8Array(32).map((_, i) => i + 32);
    const reply = [
      await served({ ...(await rule("a")), status: "ok" }, { signWithMldsa: MLDSA_VECTOR_SEED }),
      await served({ ...(await rule("b")), status: "ok" }, { signWithMldsa: other }),
    ];
    const { c, stub } = client(reply, { verifyKeys: MLDSA_VECTOR_PUBLIC_KEY });
    const out = await c.loadArtifacts(["a", "b"]);
    expect(out.map((r) => r.status)).toEqual(["ok", "error"]);
    expect(out[1].error?.code).toBe(SIGNATURE_INVALID);
    expect(JSON.parse(stub.bodies[0]).delivery_record).toBe(4);
  });

  // Spec: §4.7.9 (Key formats) — a key file whose ML-DSA-87 seed derives its
  // public: line resolves, and its keys verify a version 4 record.
  itMldsa("verifies a version 4 record under an ML-DSA-87 key file", async () => {
    await writeKeyFile(`${SEED_LINE}public: ${MLDSA_VECTOR_PUBLIC_KEY}\nverify: ${VECTOR_PUBLIC_KEY}\n`);
    const body = await served(await rule(), { signWithMldsa: MLDSA_VECTOR_SEED });
    expect((await client(body).c.loadArtifact("acme/rule")).deliveryRecord).toBe(4);
  });
});
