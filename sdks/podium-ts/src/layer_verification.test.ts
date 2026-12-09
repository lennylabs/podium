// Layer-qualified loads, delivery record version 3, and the refusal of
// version 2 by the TypeScript client (spec §4.7.10, §4.7.11, §7.2, §7.6.2,
// §7.6.3).

import { mkdir, writeFile } from "node:fs/promises";
import { join } from "node:path";

import { describe, expect, it, vi } from "vitest";

import { readAttestationBlock } from "./attest/syncyaml.js";
import { Client, RegistryError } from "./index.js";
import { isolateVerification, served } from "./test_support.js";

const iso = isolateVerification();

// §6.10 — the message names both causes of a version 2 record.
const V2_MESSAGE = /registry served a version 2 delivery record.*release before 0\.8\.0 or when a party on the network path removed the request header/;

// A captured request: its URL, the X-Podium-Delivery-Record header, and its
// body.
interface Sent {
  url: URL;
  recordHeader: string | null;
  body: string;
}

// registry answers every request with reply and records what it was sent.
function registry(reply: () => unknown): { fetcher: typeof fetch; sent: Sent[] } {
  const sent: Sent[] = [];
  const fetcher: typeof fetch = async (input, init) => {
    sent.push({
      url: new URL(String(input)),
      recordHeader: new Headers(init?.headers).get("X-Podium-Delivery-Record"),
      body: String(init?.body ?? ""),
    });
    return new Response(JSON.stringify(await reply()), { status: 200 });
  };
  return { fetcher, sent };
}

// record returns a served load_artifact body for id; layer, when given, makes
// it a version 3 record that frames that layer.
async function record(id: string, layer?: string): Promise<Record<string, unknown>> {
  const body: Record<string, unknown> = {
    id,
    type: "rule",
    version: "1.0.0",
    content_hash: "sha256:abc",
    frontmatter: "---\ntype: rule\n---\n",
    manifest_body: "Body.\n",
    artifact_revision: "2025-06-01T12:34:56.789012Z",
  };
  if (layer !== undefined) {
    body.delivery_record = 3;
    if (layer) body.layer = layer;
  } else {
    // A version 2 body carries no delivery_record and names the serving layer
    // outside the record.
    body.delivery_record = null;
    body.layer = "team-finance";
  }
  return served(body);
}

// entry returns a served ok batch entry, of version 3 when layer is given.
async function entry(id: string, layer?: string): Promise<Record<string, unknown>> {
  const body: Record<string, unknown> = {
    id,
    status: "ok",
    type: "rule",
    version: "1.0.0",
    content_hash: "sha256:abc",
    artifact_revision: "2025-06-01T12:34:56.789012Z",
    layer: layer ?? "team-finance",
  };
  body.delivery_record = layer !== undefined ? 3 : null;
  return served(body);
}

async function refusal(p: Promise<unknown>): Promise<RegistryError> {
  const err = await p.then(
    () => undefined,
    (e: unknown) => e,
  );
  expect(err).toBeInstanceOf(RegistryError);
  return err as RegistryError;
}

describe("layer-qualified loadArtifact", () => {
  // Spec: §7.2 (Load request, Delivery record version), §7.6
  it("sends the layer and asks for version 4, the highest version it implements", async () => {
    const reg = registry(() => record("finance/pay", "acme.legal_2"));
    const c = new Client({ registry: "http://reg", fetcher: reg.fetcher });
    await c.loadArtifact("finance/pay", undefined, { layer: "acme.legal_2" });
    expect(reg.sent[0].url.searchParams.get("layer")).toBe("acme.legal_2");
    expect(reg.sent[0].recordHeader).toBe("4");
  });

  // Spec: §7.2 (Load request), §4.7.10 (Record version negotiation)
  it("sends no layer for a bare load and still asks for version 4", async () => {
    const reg = registry(() => record("finance/pay", "org-defaults"));
    const c = new Client({ registry: "http://reg", fetcher: reg.fetcher });
    await c.loadArtifact("finance/pay", "1.0.0", { layer: "" });
    expect(reg.sent[0].url.searchParams.has("layer")).toBe(false);
    expect(reg.sent[0].recordHeader).toBe("4");
  });

  // Spec: §4.7.10 (Record version negotiation), §4.7.11 (Request binding)
  // Matrix: §6.10 (materialize.request_mismatch)
  it("refuses a version 2 record on a request that names a layer", async () => {
    const reg = registry(() => record("finance/pay"));
    const c = new Client({ registry: "http://reg", fetcher: reg.fetcher });
    const err = await refusal(c.loadArtifact("finance/pay", undefined, { layer: "team-finance" }));
    expect(err.code).toBe("materialize.request_mismatch");
    expect(err.details).toEqual({ constraint: "delivery_record", served: 2, required: 3 });
    expect(err.message).toMatch(V2_MESSAGE);
  });

  // Spec: §6.4 (Collisions with registry-side artifacts), §7.6
  it("answers a load that names a layer with that layer's copy, not the overlay", async () => {
    const overlayPath = join(iso.cwd, "overlay");
    await mkdir(join(overlayPath, "finance", "pay"), { recursive: true });
    await writeFile(
      join(overlayPath, "finance", "pay", "ARTIFACT.md"),
      "---\ntype: rule\nversion: 9.0.0\nrule_mode: always\n---\n\nOverlay.\n",
    );
    const reg = registry(() => record("finance/pay", "team-finance"));
    const c = new Client({ registry: "http://reg", fetcher: reg.fetcher, overlayPath });
    const bare = await c.loadArtifact("finance/pay");
    expect(bare.version).toBe("9.0.0");
    expect(reg.sent).toHaveLength(0);
    const named = await c.loadArtifact("finance/pay", undefined, { layer: "team-finance" });
    expect(named.layer).toBe("team-finance");
    expect(named.version).toBe("1.0.0");
    expect(reg.sent[0].url.searchParams.get("layer")).toBe("team-finance");
  });

  // Spec: §6.4 (Overlay layer label) — an overlay-served load carries the
  // layer `overlay` whatever the overlay directory is called, so a directory
  // named like a registry layer lends that name to nothing.
  it("labels an overlay-served load overlay", async () => {
    const overlayPath = join(iso.cwd, "team-finance");
    await mkdir(join(overlayPath, "finance", "pay"), { recursive: true });
    await writeFile(
      join(overlayPath, "finance", "pay", "ARTIFACT.md"),
      "---\ntype: rule\nversion: 9.0.0\nrule_mode: always\n---\n\nOverlay.\n",
    );
    const reg = registry(() => record("finance/pay", "team-finance"));
    const c = new Client({ registry: "http://reg", fetcher: reg.fetcher, overlayPath });
    const art = await c.loadArtifact("finance/pay");
    expect(art.version).toBe("9.0.0");
    expect(reg.sent).toHaveLength(0);
    expect(art.layer).toBe("overlay");
    expect(art.deliveryRecord).toBeUndefined();
    expect(art.overrides).toBeUndefined();
  });

  // Spec: §4.7.11 (Request binding)
  // Matrix: §6.10 (materialize.request_mismatch)
  it("refuses a version 3 record of another layer", async () => {
    const reg = registry(() => record("finance/pay", "alice-personal"));
    const c = new Client({ registry: "http://reg", fetcher: reg.fetcher });
    const err = await refusal(c.loadArtifact("finance/pay", undefined, { layer: "team-finance" }));
    expect(err.code).toBe("materialize.request_mismatch");
    expect(err.details).toEqual({ constraint: "layer" });
  });

  // Spec: §4.7.10 (Record version negotiation, Verification procedure step
  // 2) — a release before 0.8.0 ignores the header and serves version 2,
  // which a bare load refuses whatever PODIUM_REQUIRE_LAYER_VERIFICATION
  // holds, a variable the client no longer reads.
  // Matrix: §6.10 (materialize.request_mismatch)
  it("refuses version 2 from a release before 0.8.0 on a bare load", async () => {
    vi.stubEnv("PODIUM_REQUIRE_LAYER_VERIFICATION", "false");
    const reg = registry(() => record("finance/pay"));
    const c = new Client({ registry: "http://reg", fetcher: reg.fetcher });
    const err = await refusal(c.loadArtifact("finance/pay"));
    expect(err.code).toBe("materialize.request_mismatch");
    expect(err.details).toEqual({ constraint: "delivery_record", served: 2, required: 3 });
    expect(reg.sent[0].recordHeader).toBe("4");
  });
});

describe("the removed layer verification key", () => {
  // Spec: §4.7.11 (Known keys), §7.5.2 — defaults.require_layer_verification,
  // which an earlier release read, is an unknown key of the user's own file,
  // and the refusal tells the user to delete it.
  it("refuses the key in the user's own sync.yaml", async () => {
    expect(() => readAttestationBlock("defaults:\n  require_layer_verification: true\n", "sync.yaml", true)).toThrow(
      /defaults\.require_layer_verification.*delete the key/,
    );
  });
});

describe("layer-qualified loadArtifacts", () => {
  // Spec: §7.6.2 (Wire format), §7.2 (Delivery record version)
  it("sends layer_pins of the chunk and delivery_record 4", async () => {
    const replies = [await entry("a", "org-defaults"), await entry("b", "team-finance")];
    const reg = registry(() => replies);
    const c = new Client({ registry: "http://reg", fetcher: reg.fetcher });
    const out = await c.loadArtifacts(["a", "b"], { layerPins: { b: "team-finance", a: "" } });
    expect(JSON.parse(reg.sent[0].body)).toEqual({ ids: ["a", "b"], delivery_record: 4, layer_pins: { b: "team-finance" } });
    expect(out.map((r) => r.status)).toEqual(["ok", "ok"]);
  });

  // Spec: §7.6.2 (Wire format) — a layerPins or versionPins key that the call
  // does not request is refused with registry.invalid_argument naming the
  // member and the key before any request, layer_pins first, including on a
  // call with no IDs; a key whose ID falls in another chunk of the call is
  // valid.
  // Matrix: §6.10 (registry.invalid_argument)
  it("refuses a pin key that names no requested ID", async () => {
    const reg = registry(() => []);
    const c = new Client({ registry: "http://reg", fetcher: reg.fetcher });
    const cases: Array<[Parameters<Client["loadArtifacts"]>[1], string]> = [
      [{ layerPins: { a: "team-finance", zz: "unused" } }, 'layer_pins key "zz"'],
      [{ versionPins: { b: "1.0.0" } }, 'version_pins key "b"'],
      [{ layerPins: { y: "L", x: "L" }, versionPins: { v: "1.0.0" } }, 'layer_pins key "x"'],
    ];
    for (const [opts, want] of cases) {
      const err = await c.loadArtifacts(["a"], opts).then(
        () => undefined,
        (e: unknown) => e,
      );
      expect(err).toBeInstanceOf(RegistryError);
      expect(err).toMatchObject({ code: "registry.invalid_argument" });
      expect((err as Error).message).toContain(want);
      expect((err as Error).message).toContain("names no ID that ids lists");
    }
    for (const opts of [{ layerPins: { x: "L" } }, { versionPins: { x: "1.0.0" } }]) {
      await expect(c.loadArtifacts([], opts)).rejects.toMatchObject({ code: "registry.invalid_argument" });
    }
    expect(await c.loadArtifacts([], { layerPins: {} })).toEqual([]);
    expect(reg.sent).toEqual([]);

    const ids = Array.from({ length: 51 }, (_, i) => `team/a${i}`);
    await c.loadArtifacts(ids, { layerPins: { "team/a50": "team-finance" } });
    expect(reg.sent.map((r) => JSON.parse(r.body).layer_pins)).toEqual([undefined, { "team/a50": "team-finance" }]);
  });

  // Spec: §4.7.11 (Batch entries, Request binding)
  // Matrix: §6.10 (materialize.request_mismatch)
  it("binds each entry to its layer pin", async () => {
    const replies = [await entry("a"), await entry("b"), await entry("c", "alice-personal"), await entry("d", "team-finance")];
    const fetcher: typeof fetch = async () => new Response(JSON.stringify(replies), { status: 200 });
    const c = new Client({ registry: "http://reg", fetcher });
    const out = await c.loadArtifacts(["a", "b", "c", "d"], {
      layerPins: { b: "team-finance", c: "team-finance", d: "team-finance" },
    });
    expect(out.map((r) => r.status)).toEqual(["error", "error", "error", "ok"]);
    expect(out[1].error).toMatchObject({ code: "materialize.request_mismatch", details: { constraint: "delivery_record", served: 2, required: 3 } });
    expect(out[2].error).toMatchObject({ details: { constraint: "layer" } });
  });
});

describe("served copy members", () => {
  // Spec: §4.6 (Same-ID copies), §4.7.10, §7.2 (Other response members)
  it("names the layer, the record version, and overrides on loadArtifact", async () => {
    let reply: Record<string, unknown> = {
      ...(await record("finance/pay", "alice-personal")),
      overrides: ["team-finance", "org-defaults"],
    };
    const reg = registry(() => reply);
    const c = new Client({ registry: "http://reg", fetcher: reg.fetcher });
    const v3 = await c.loadArtifact("finance/pay");
    expect([v3.layer, v3.deliveryRecord, v3.overrides]).toEqual(["alice-personal", 3, ["team-finance", "org-defaults"]]);

    // A mistyped overrides member reads as absent.
    reply = { ...(await record("finance/pay", "alice-personal")), overrides: [1] };
    const mistyped = await c.loadArtifact("finance/pay");
    expect([mistyped.layer, mistyped.deliveryRecord, mistyped.overrides]).toEqual(["alice-personal", 3, undefined]);

    // A version 3 record of a row with no layer frames the empty layer.
    reply = await record("finance/pay", "");
    const empty = await c.loadArtifact("finance/pay");
    expect([empty.layer, empty.deliveryRecord, empty.overrides]).toEqual(["", 3, undefined]);
  });

  // Spec: §4.6 (Same-ID copies), §7.6.2 (Delivery record)
  it("names the layer, the record version, and overrides on loadArtifacts", async () => {
    const a = { ...(await entry("a", "alice-personal")), overrides: ["team-finance"] };
    const b = await entry("b", "");
    const reg = registry(() => [a, b]);
    const c = new Client({ registry: "http://reg", fetcher: reg.fetcher });
    const [ra, rb] = await c.loadArtifacts(["a", "b"]);
    expect([ra.layer, ra.deliveryRecord, ra.overrides]).toEqual(["alice-personal", 3, ["team-finance"]]);
    expect([rb.layer, rb.deliveryRecord, rb.overrides]).toEqual(["", 3, undefined]);
  });
});
