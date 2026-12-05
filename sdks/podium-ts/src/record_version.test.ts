// A delivery record of a version this release does not implement (spec
// §4.7.10 Record version changes and Verification procedure step 2, §6.10,
// §7.6 Unsupported record version, §7.6.2).

import { createHash } from "node:crypto";

import { describe, expect, it } from "vitest";

import { Client, RecordVersionUnsupported, RegistryError } from "./index.js";
import { isolateVerification, served, VECTOR_KEY, VECTOR_PUBLIC_KEY } from "./test_support.js";

isolateVerification();

const NOTICE =
  "The registry served delivery record version 4, which this release of the Podium client does not implement; update the client.";

// otherSerialization returns a content_hash and a content digest of a
// serialization other than the one the SDK computes.
function otherSerialization(id: string): [string, string] {
  const joined = `podium/other-serialization\0${id}`;
  return [
    "sha256:" + createHash("sha256").update(joined).digest("hex"),
    "sha384:" + createHash("sha384").update(joined).digest("hex"),
  ];
}

// v3Body returns an unsealed version 3 body of id from team-finance, whose
// content_hash and content digest another serialization produced.
function v3Body(id: string, extra: Record<string, unknown> = {}): Record<string, unknown> {
  const [contentHash, contentDigest] = otherSerialization(id);
  return {
    id,
    type: "rule",
    version: "1.0.0",
    content_hash: contentHash,
    content_digest: contentDigest,
    artifact_revision: "2025-06-01T12:34:56.789012Z",
    frontmatter: "---\nname: x\n---\nbody\n",
    manifest_body: "body\n",
    delivery_record: 3,
    layer: "team-finance",
    ...extra,
  };
}

// later rewrites a sealed body as a registry of a later release serves it.
function later(body: Record<string, unknown>): Record<string, unknown> {
  return {
    ...body,
    delivery_record: 4,
    delivery_hash: "sha512:" + "ab".repeat(64),
    record_extensions: { signature_algorithm: "ml-dsa-87" },
  };
}

function answering(reply: () => unknown): typeof fetch {
  return async () => new Response(JSON.stringify(await reply()), { status: 200 });
}

function expectNotice(err: unknown): void {
  expect(err).toBeInstanceOf(RecordVersionUnsupported);
  expect(err).toBeInstanceOf(RegistryError);
  const e = err as RecordVersionUnsupported;
  expect(e.code).toBe("materialize.record_version_unsupported");
  expect(e.details).toEqual({ served: 4, implemented: 3 });
  expect(e.retryable).toBe(false);
  expect(e.message).toBe(NOTICE);
  expect(e.suggestedAction).toContain("delivery record version 4");
}

describe("a later delivery record version", () => {
  for (const policy of ["never", "always"] as const) {
    for (const strict of [false, true]) {
      // Spec: §4.7.10 step 2, §6.10, §7.6 — a single load of a version 4
      // record throws RecordVersionUnsupported, a RegistryError, under every
      // signature policy and either layer verification setting, for a bare
      // and a layer-qualified load.
      // Matrix: §6.10 (materialize.record_version_unsupported)
      it(`throws the upgrade notice under ${policy}, layer verification ${strict}`, async () => {
        const body = later(await served(v3Body("team/x"), { signWith: VECTOR_KEY }));
        const c = new Client({
          registry: "http://reg",
          fetcher: answering(() => body),
          verifySignatures: policy,
          verifyKeys: policy === "always" ? VECTOR_PUBLIC_KEY : undefined,
          requireLayerVerification: strict,
        });
        for (const layer of ["", "team-finance"]) {
          const err = await c.loadArtifact("team/x", undefined, { layer }).then(
            () => undefined,
            (e: unknown) => e,
          );
          expectNotice(err);
        }
      });
    }
  }

  // Spec: §7.6.2, §7.6 — a batch entry of a version 4 record becomes an
  // error result carrying the refusal, and the other entries are verified as
  // before.
  it("makes a batch entry an error result", async () => {
    const replies = [
      later(await served({ ...v3Body("a"), status: "ok" })),
      await served({ ...v3Body("b"), status: "ok" }),
    ];
    const c = new Client({ registry: "http://reg", fetcher: answering(() => replies) });
    const out = await c.loadArtifacts(["a", "b"]);
    expect(out.map((r) => r.status)).toEqual(["error", "ok"]);
    expectNotice(out[0].error);
  });

  // Spec: §4.7.10 (Record version changes) — a version 3 record whose
  // content_hash and content digest another serialization produced is
  // accepted, because the SDK recomputes neither value from a response.
  it("accepts a content hash of another serialization", async () => {
    const body = await served(v3Body("team/x"));
    const c = new Client({ registry: "http://reg", fetcher: answering(() => body) });
    const art = await c.loadArtifact("team/x", undefined, { layer: "team-finance" });
    expect(art.manifest_body).toBe("body\n");
    expect(art.layer).toBe("team-finance");
  });
});
