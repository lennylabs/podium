// The SHA-384 digests a version 3 delivery record frames: the record hash,
// the step 6 checks, and the registry-managed envelope rule, through the
// decoders and through the client against a stub registry and object store.

import { mkdtemp, readdir, readFile, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";

import { describe, expect, it } from "vitest";

import { checkLinked, deliveryHash, resourceContentDigest, verifyEnvelope, type DeliveryRecord } from "./delivery.js";
import { Client, RegistryError } from "./index.js";
import { digest384, isolateVerification, objectStore, served, signEnvelope, stubRegistry, unb64, VECTOR_KEY, VECTOR_PUBLIC_KEY } from "./test_support.js";

isolateVerification();

const MISMATCH = "materialize.content_hash_mismatch";
const SIGNATURE_INVALID = "materialize.signature_invalid";
const REGISTRY = "http://registry.test";
const enc = (s: string): Uint8Array => new TextEncoder().encode(s);

async function sha256(s: string | Uint8Array): Promise<string> {
  const { createHash } = await import("node:crypto");
  return "sha256:" + createHash("sha256").update(s).digest("hex");
}

async function v3(name: string, extra: Record<string, unknown> = {}): Promise<Record<string, unknown>> {
  return {
    id: name,
    type: "rule",
    version: "1.0.0",
    content_hash: await sha256("stored " + name),
    content_digest: await digest384("stored " + name),
    sensitivity: "internal",
    artifact_revision: "2025-06-01T12:34:56.789012Z",
    frontmatter: `---\nname: ${name}\n---\nBody.\n`,
    manifest_body: "Body.\n",
    delivery_record: 3,
    layer: "team-finance",
    ...extra,
  };
}

function client(reply: unknown, path = "/v1/load_artifact"): Client {
  return new Client({ registry: REGISTRY, fetcher: stubRegistry({ [path]: reply }).fetcher });
}

async function expectCode(p: Promise<unknown>, code: string): Promise<RegistryError> {
  const err = await p.then(
    () => undefined,
    (e: unknown) => e,
  );
  expect(err).toBeInstanceOf(RegistryError);
  expect((err as RegistryError).code).toBe(code);
  return err as RegistryError;
}

async function withTempDir<T>(fn: (dir: string) => Promise<T>): Promise<T> {
  const dir = await mkdtemp(join(tmpdir(), "podium-digest-"));
  try {
    return await fn(dir);
  } finally {
    await rm(dir, { recursive: true, force: true });
  }
}

describe("version 3 digests", () => {
  // Spec: §4.7.10 — the fixed record pkg/version pins hashes to the recorded
  // sha384: digest as version 3 and the recorded sha256: digest as version 2.
  it("reproduces the pinned delivery hashes", async () => {
    const record = {
      record_version: 3,
      id: "team/review",
      layer: "team-finance",
      version: "1.2.0",
      type: "skill",
      content_hash: "sha256:abc",
      content_digest: "sha384:abc",
      sensitivity: "internal",
      artifact_revision: "2025-01-01T00:00:00.000000Z",
      frontmatter: "---\nname: review\n---\n",
      manifest_body: "body\n",
      skill_raw: "---\nname: review\n---\nskill\n",
      resources: new Map([
        ["ref.md", "sha256:rrr"],
        ["a.md", "sha256:aaa"],
      ]),
      resource_digests: new Map([
        ["ref.md", "sha384:rrr"],
        ["a.md", "sha384:aaa"],
      ]),
    } as DeliveryRecord;
    expect(await deliveryHash(record)).toBe(
      "sha384:e51eae57f0df7fc72f31e40ae52a7a63de81c705cbaf96d43885a15aab596b7bfaf34e2d647274da54a9061b7bcefab6",
    );
    record.record_version = 2;
    expect(await deliveryHash(record)).toBe("sha256:15123656698d8ee1362a0e09ba521eb37bf4bb5dc7fcde3deb887e8c24c5c26f");
  });

  // Spec: §4.7.10 step 6 — both digests are compared and an empty one is
  // skipped.
  it("checks the content digest beside the content hash", async () => {
    const body = enc("payload");
    await checkLinked(body, await sha256(body), "x", await resourceContentDigest(body));
    await checkLinked(body, "", "x", "");
    await expectCode(checkLinked(body, await sha256(body), "x", await digest384("other")), MISMATCH);
    expect(await resourceContentDigest(new Uint8Array(0))).toBe(await digest384(""));
  });

  // Spec: §4.7.10, §7.2 — a version 3 load with a large link verifies, its
  // hash is a sha384: value, and materialize writes the checked body.
  it("loads and materializes a version 3 record with a large link", async () => {
    const url = "http://store/big.bin";
    const body = await served(await v3("acme/v3", { large_resources: { "big.bin": { presigned_url: url } } }), {
      fetched: { [url]: enc("BIG") },
      signWith: VECTOR_KEY,
    });
    expect(String(body.delivery_hash)).toMatch(/^sha384:[0-9a-f]{96}$/);
    const c = new Client({
      registry: REGISTRY,
      fetcher: stubRegistry({ "/v1/load_artifact": body }).fetcher,
      verifyKeys: VECTOR_PUBLIC_KEY,
    });
    const art = await c.loadArtifact("acme/v3");
    expect(art.delivery_hash).toBe(body.delivery_hash);
    await withTempDir(async (dir) => {
      await art.materialize(dir, { fetcher: objectStore({ [url]: "BIG" }).fetcher });
      expect(new TextDecoder().decode(await readFile(join(dir, "acme", "v3", "big.bin")))).toBe("BIG");
    });
  });

  // Spec: §4.7.10 step 6 — a fetched body that matches its content_hash and
  // differs from its content_digest is refused before any write.
  it("refuses a large body that fails its content digest", async () => {
    const url = "http://store/big.bin";
    const link = { presigned_url: url, content_hash: await sha256("BIG"), content_digest: await digest384("other") };
    const body = await served(await v3("acme/v3", { large_resources: { "big.bin": link } }), { fetched: { [url]: enc("BIG") } });
    const art = await client(body).loadArtifact("acme/v3");
    await withTempDir(async (dir) => {
      const err = await expectCode(art.materialize(dir, { fetcher: objectStore({ [url]: "BIG" }).fetcher }), MISMATCH);
      expect(err.message).toContain("content digest");
      expect(await readdir(dir)).toEqual([]);
    });
  });

  // Spec: §4.7.10 step 7 — the registry framed the true digest and the link
  // serves none.
  it("refuses a link whose content digest is emptied after hashing", async () => {
    const url = "http://store/big.bin";
    const body = await served(await v3("acme/v3", { large_resources: { "big.bin": { presigned_url: url } } }), {
      fetched: { [url]: enc("BIG") },
    });
    delete (body.large_resources as Record<string, Record<string, unknown>>)["big.bin"].content_digest;
    const err = await expectCode(client(body).loadArtifact("acme/v3"), MISMATCH);
    expect(err.message).toContain("recomputed delivery hash");
  });

  // Spec: §4.7.10 step 7 — a version 3 record under a sha256: delivery hash is
  // refused.
  it("refuses a version 3 record under a sha256 hash", async () => {
    const body = await served(await v3("acme/v3"));
    body.delivery_hash = "sha256:" + "0".repeat(64);
    await expectCode(client(body).loadArtifact("acme/v3"), MISMATCH);
  });

  // Spec: §4.7.10, §7.6.2 — a version 3 batch entry frames each reference's
  // content_digest: an inline body that fails it is an error entry, and a
  // link reference keeps its digest for materialize.
  it("checks the reference digests of a version 3 batch", async () => {
    const good = await served(await v3("acme/a", { status: "ok", resources: [{ path: "big.bin", presigned_url: "http://store/big" }] }), {
      fetched: { "http://store/big": enc("BIG") },
    });
    const bad = await served(
      await v3("acme/b", { status: "ok", resources: [{ path: "a.md", inline: "A", content_digest: await digest384("x") }] }),
    );
    const out = await client([good, bad], "/v1/artifacts:batchLoad").loadArtifacts(["acme/a", "acme/b"]);
    expect(out[0].status).toBe("ok");
    expect(out[1].error?.code).toBe(MISMATCH);
    expect(out[0].resources?.[0].content_digest).toBe(await digest384("BIG"));
    // The reference's content_hash is set to the forged body's digest, so
    // only the content_digest check can refuse the forged body.
    const ref = out[0].resources?.[0] as { content_hash?: string };
    ref.content_hash = await sha256("forged");
    await withTempDir(async (dir) => {
      await expectCode(out[0].materialize(dir, { fetcher: objectStore({ "http://store/big": "forged" }).fetcher }), MISMATCH);
      expect(await readdir(dir)).toEqual([]);
    });
  });

  // Spec: §4.7.10 step 2 — a version 2 body ignores content_digest members, a
  // mistyped one included.
  it("ignores content_digest members of a version 2 body", async () => {
    const body = await v3("acme/v2");
    delete body.delivery_record;
    delete body.layer;
    const sealed = await served(body);
    sealed.content_digest = 5;
    expect(String(sealed.delivery_hash)).toMatch(/^sha256:/);
    expect((await client(sealed).loadArtifact("acme/v2")).delivery_hash).toBe(sealed.delivery_hash);
  });
});

describe("manifest_body_url documents", () => {
  const url = "http://store/objects/doc.md";
  const doc = "---\nname: big\n---\nBig body.\n";

  async function manifestBody(record: Record<string, unknown>, link: Record<string, unknown>): Promise<Record<string, unknown>> {
    return served(
      { ...record, frontmatter: "", manifest_body: "", manifest_body_url: { presigned_url: url, ...link } },
      { fetched: { [url]: enc(doc) } },
    );
  }

  // Spec: §4.7.10 step 6 — loadArtifact checks a version 3 manifest_body_url
  // document against the link's content_digest: a document that matches the
  // link's content_hash and not its content_digest is refused.
  it("refuses a version 3 document that fails its content digest", async () => {
    const body = await manifestBody(await v3("acme/v3"), {
      content_hash: await sha256(doc),
      content_digest: await digest384("other"),
    });
    const err = await expectCode(
      client(body).loadArtifact("acme/v3", undefined, { fetcher: objectStore({ [url]: doc }).fetcher }),
      MISMATCH,
    );
    expect(err.message).toContain("manifest_body_url document: content digest");
  });

  // Spec: §4.7.10 step 2 — a version 2 link's content_digest lies outside the
  // record, so a bogus one is ignored and the load verifies.
  it("ignores a bogus content digest on a version 2 link", async () => {
    const record = await v3("acme/v2");
    delete record.delivery_record;
    delete record.layer;
    delete record.content_digest;
    const body = await manifestBody(record, { content_hash: await sha256(doc), content_digest: await digest384("other") });
    const art = await client(body).loadArtifact("acme/v2", undefined, { fetcher: objectStore({ [url]: doc }).fetcher });
    expect(art.frontmatter).toBe(doc);
    expect(art.manifest_body).toBe("Big body.\n");
  });
});

describe("registry-managed envelope values", () => {
  const keys = [unb64(VECTOR_PUBLIC_KEY)];

  // Spec: §4.7.9 — the verifier accepts a sha384: value signed over its 48
  // bytes.
  it("verifies a sha384 value", async () => {
    const value = "sha384:" + "ab".repeat(48);
    expect(await verifyEnvelope(await signEnvelope(VECTOR_KEY, value), value, keys)).toMatch(/^[0-9a-f]{16}$/);
  });

  // Spec: §4.7.9 — every other value is refused with
  // materialize.signature_invalid before a signature is checked, even when
  // the envelope signs the bytes its digits decode to.
  for (const value of [
    "md5:" + "ab".repeat(16),
    "sha3-256:" + "ab".repeat(32),
    "sha256:" + "AB".repeat(32),
    "sha256:" + "ab".repeat(48),
    "sha384:" + "ab".repeat(32),
  ]) {
    it(`refuses ${value.slice(0, 12)}... of ${value.length} characters`, async () => {
      const envelope = await signEnvelope(VECTOR_KEY, value);
      await expectCode(verifyEnvelope(envelope, value, keys), SIGNATURE_INVALID);
    });
  }
});

describe("sha384: content pins (§4.7.11 Request binding)", () => {
  // Spec: §4.7.11 (Request binding) — a single load and a batch entry at a
  // sha384: pin are bound to the served content digest of a version 3
  // record, in either case of the pin's digits; another digest and a
  // version 2 record are refused with the constraint content_digest.
  it("binds the served content digest", async () => {
    const body = await v3("pinned");
    const digest = body.content_digest as string;
    const upper = "sha384:" + digest.slice("sha384:".length).toUpperCase();
    expect((await client(await served(body)).loadArtifact("pinned", upper)).version).toBe("1.0.0");

    const other = "sha384:" + "e".repeat(96);
    const err = await expectCode(client(await served(body)).loadArtifact("pinned", other), "materialize.request_mismatch");
    expect(err.details?.constraint).toBe("content_digest");

    const v2 = { ...body };
    delete v2.delivery_record;
    delete v2.layer;
    delete v2.content_digest;
    const old = await expectCode(client(await served(v2)).loadArtifact("pinned", digest), "materialize.request_mismatch");
    expect(old.details?.constraint).toBe("content_digest");

    const entry = await served({ ...body, status: "ok", resources: [] });
    const batch = client([entry], "/v1/artifacts:batchLoad");
    const results = await batch.loadArtifacts(["pinned"], { versionPins: { pinned: other } });
    expect(results.map((r) => [r.status, (r.error as RegistryError | undefined)?.details?.constraint])).toEqual([["error", "content_digest"]]);
    const ok = await client([entry], "/v1/artifacts:batchLoad").loadArtifacts(["pinned"], { versionPins: { pinned: upper } });
    expect(ok.map((r) => r.status)).toEqual(["ok"]);
  });
});
