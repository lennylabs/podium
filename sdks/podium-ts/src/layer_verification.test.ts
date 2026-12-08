// Layer-qualified loads, delivery record version 3, and the layer
// verification setting of the TypeScript client (spec §4.7.10, §4.7.11,
// §7.2, §7.6.2, §7.6.3).

import { readFileSync } from "node:fs";
import * as fs from "node:fs/promises";
import { mkdir, writeFile } from "node:fs/promises";
import * as path from "node:path";
import { join } from "node:path";

import { describe, expect, it, vi } from "vitest";

import { readLayerVerification } from "./attest/syncyaml.js";
import { resolveLayerVerification } from "./config.js";
import { Client, RegistryError } from "./index.js";
import { isolateVerification, served } from "./test_support.js";

const iso = isolateVerification();

// The Go-generated layer_verification_yaml cases: the text of a workspace
// .podium/sync.yaml and how defaults.require_layer_verification resolves
// from it, true, false, unset, or error.
const YAML_CASES: Array<{ name: string; text: string; outcome: string }> = JSON.parse(
  readFileSync(new URL("../../../test/vectors/attestation-consumer.json", import.meta.url), "utf-8"),
).layer_verification_yaml;

describe("layer_verification_yaml vectors", () => {
  it("has cases", () => {
    expect(YAML_CASES.length).toBeGreaterThan(0);
  });
  for (const c of YAML_CASES) {
    // Spec: §4.7.10
    it(c.name, async () => {
      await writeSyncYAML(c.text);
      // No home file: the workspace file is the only scope.
      const resolved = resolveLayerVerification({}, {}, iso.cwd, undefined, { fs, path });
      if (c.outcome === "error") {
        await expect(resolved).rejects.toThrow(/the layer verification setting must be true \| false/);
        return;
      }
      const want = c.outcome === "unset" ? undefined : c.outcome === "true";
      expect(await resolveLayerVerificationValue(c.text)).toEqual(want);
      // An unset key resolves to the default.
      expect(await resolved).toBe(want ?? false);
    });
  }
});

// resolveLayerVerificationValue reads the key of one file text, undefined
// when the file leaves it unset.
async function resolveLayerVerificationValue(text: string): Promise<boolean | undefined> {
  const s = readLayerVerification(text, "sync.yaml");
  return s.set ? s.required : undefined;
}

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
    // A version 2 body names the serving layer outside the record.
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
  if (layer !== undefined) body.delivery_record = 3;
  return served(body);
}

// writeSyncYAML writes text as the workspace .podium/sync.yaml under the
// test's working directory.
async function writeSyncYAML(text: string): Promise<string> {
  const dir = join(iso.cwd, ".podium");
  await mkdir(dir, { recursive: true });
  const file = join(dir, "sync.yaml");
  await writeFile(file, text);
  return file;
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
    expect(c.requireLayerVerification).toBeUndefined();
    const err = await refusal(c.loadArtifact("finance/pay", undefined, { layer: "team-finance" }));
    expect(err.code).toBe("materialize.request_mismatch");
    expect(err.details).toEqual({ constraint: "delivery_record", served: 2, required: 3 });
    expect(err.message).toMatch(V2_MESSAGE);
    expect(c.requireLayerVerification).toBe(false);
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

  // Spec: §4.7.10 (Record version negotiation), §11 (Layer verification setting tests)
  it("accepts version 2 from a release before 0.8.0 under the default setting", async () => {
    // A 0.7.0 registry ignores the header and serves version 2.
    const reg = registry(() => record("finance/pay"));
    const c = new Client({ registry: "http://reg", fetcher: reg.fetcher });
    const art = await c.loadArtifact("finance/pay");
    expect(art.id).toBe("finance/pay");
    expect(reg.sent[0].recordHeader).toBe("4");
    expect(c.requireLayerVerification).toBe(false);
  });
});

describe("requireLayerVerification", () => {
  // Spec: §4.7.10 (Layer verification setting), §11 (Layer verification setting tests)
  // Matrix: §6.10 (materialize.request_mismatch)
  it("refuses version 2 and accepts version 3 when true", async () => {
    let reply = await record("finance/pay");
    const reg = registry(() => reply);
    const c = new Client({ registry: "http://reg", fetcher: reg.fetcher, requireLayerVerification: true });
    const err = await refusal(c.loadArtifact("finance/pay"));
    expect(err.details).toEqual({ constraint: "delivery_record", served: 2, required: 3 });
    expect(c.requireLayerVerification).toBe(true);
    reply = await record("finance/pay", "org-defaults");
    expect((await c.loadArtifact("finance/pay")).id).toBe("finance/pay");
  });

  // Spec: §7.6.3
  it("fails construction on a value that is not a boolean", () => {
    expect(
      () => new Client({ registry: "http://reg", requireLayerVerification: "true" as unknown as boolean }),
    ).toThrow(/requireLayerVerification must be a boolean/);
  });

  // Spec: §4.7.10 (Layer verification setting), §11 (Layer verification setting tests)
  it("takes the option over the variable and the variable over sync.yaml", async () => {
    await writeSyncYAML("defaults:\n  require_layer_verification: false\n");
    vi.stubEnv("PODIUM_REQUIRE_LAYER_VERIFICATION", "true");
    const reg = registry(() => record("finance/pay"));
    const optionFalse = new Client({ registry: "http://reg", fetcher: reg.fetcher, requireLayerVerification: false });
    await optionFalse.loadArtifact("finance/pay");
    expect(optionFalse.requireLayerVerification).toBe(false);
    const fromEnv = new Client({ registry: "http://reg", fetcher: reg.fetcher });
    await refusal(fromEnv.loadArtifact("finance/pay"));
    expect(fromEnv.requireLayerVerification).toBe(true);
  });

  // Spec: §4.7.10 (Layer verification setting), §7.5.2
  it("reads defaults.require_layer_verification when the variable is empty", async () => {
    await writeSyncYAML("defaults:\n  require_layer_verification: true\n");
    vi.stubEnv("PODIUM_REQUIRE_LAYER_VERIFICATION", "");
    const reg = registry(() => record("finance/pay"));
    const c = new Client({ registry: "http://reg", fetcher: reg.fetcher });
    await refusal(c.loadArtifact("finance/pay"));
    expect(c.requireLayerVerification).toBe(true);
  });

  // Spec: §4.7.10 (Layer verification setting), §7.5.2
  it("reads the setting through fromEnv", async () => {
    await writeSyncYAML("defaults:\n  registry: http://reg\n  require_layer_verification: \"true\"\n");
    const c = await Client.fromEnv();
    expect(c.requireLayerVerification).toBe(true);
  });

  // Spec: §4.7.10 (Layer verification setting), §11 (Layer verification setting tests)
  it("fails resolution on an invalid variable before any request", async () => {
    vi.stubEnv("PODIUM_REQUIRE_LAYER_VERIFICATION", "yes");
    const reg = registry(() => record("finance/pay"));
    const c = new Client({ registry: "http://reg", fetcher: reg.fetcher });
    await expect(c.loadArtifact("finance/pay")).rejects.toThrow(/"yes" from PODIUM_REQUIRE_LAYER_VERIFICATION/);
    expect(reg.sent).toHaveLength(0);
    vi.stubEnv("PODIUM_REGISTRY", "http://reg");
    await expect(Client.fromEnv()).rejects.toThrow(/PODIUM_REQUIRE_LAYER_VERIFICATION/);
  });

  // Spec: §4.7.10 (Layer verification setting), §11 (Layer verification setting tests)
  it("fails resolution on an invalid sync.yaml value, naming the file", async () => {
    const file = await writeSyncYAML("defaults:\n  require_layer_verification: \"TRUE\"\n");
    const reg = registry(() => record("finance/pay"));
    const c = new Client({ registry: "http://reg", fetcher: reg.fetcher });
    const err = await c.loadArtifact("finance/pay").then(
      () => undefined,
      (e: Error) => e,
    );
    expect(err?.message).toContain(`"TRUE" from defaults.require_layer_verification in ${file}`);
    expect(reg.sent).toHaveLength(0);
  });
});

describe("readLayerVerification", () => {
  const read = (body: string) => readLayerVerification(`defaults:\n  require_layer_verification: ${body}\n`, "f.yaml");

  // Spec: §4.7.10 (Layer verification setting), §7.5.2
  it("reads booleans, the two strings, and the unset forms", () => {
    expect(read("true")).toEqual({ required: true, set: true });
    expect(read("True")).toEqual({ required: true, set: true });
    expect(read("FALSE")).toEqual({ required: false, set: true });
    expect(read('"false"')).toEqual({ required: false, set: true });
    expect(read('""')).toEqual({ required: false, set: false });
    expect(read("null")).toEqual({ required: false, set: false });
    expect(read("~")).toEqual({ required: false, set: false });
    expect(readLayerVerification("defaults:\n  registry: x\n", "f.yaml")).toEqual({ required: false, set: false });
    // A file the reader does not read contributes nothing.
    expect(readLayerVerification("defaults: &a\n  require_layer_verification: true\n", "f.yaml").set).toBe(false);
    // A merge key supplies the key as YAML reads it.
    expect(readLayerVerification("defaults:\n  <<: {require_layer_verification: true}\n", "f.yaml")).toEqual({
      required: true,
      set: true,
    });
  });

  // Spec: §4.7.10 (Layer verification setting)
  it("reads a file that the tag reader does not admit as one that does not load", () => {
    expect(read("!!bool !!bool true").set).toBe(false);
    expect(read("!!bool[true]").set).toBe(false);
    expect(
      readLayerVerification("defaults:\n  require_layer_verification: !!seq\n    - true\n", "f.yaml").set,
    ).toBe(false);
    // A tag with no scalar after it tags the empty scalar, which no tag
    // admits.
    expect(() => read("!!bool # a comment")).toThrow(/got "" from/);
    expect(() => read("!!bool [true]")).toThrow(/a YAML sequence/);
    expect(() => read('!<tag:example.com,2026:x> "true"')).toThrow(/"true"/);
  });

  // Spec: §4.7.10 (Layer verification setting)
  it("refuses every other value", () => {
    expect(() => read("yes")).toThrow(/"yes" from defaults.require_layer_verification in f.yaml/);
    expect(() => read("1")).toThrow(/"1"/);
    expect(() => read("[true]")).toThrow(/a YAML sequence/);
    expect(() => readLayerVerification("defaults:\n  require_layer_verification:\n    a: b\n", "f.yaml")).toThrow(
      /a YAML mapping/,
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
  it("binds each entry to its layer pin and the setting", async () => {
    const replies = [await entry("a"), await entry("b"), await entry("c", "alice-personal"), await entry("d", "team-finance")];
    const fetcher: typeof fetch = async () => new Response(JSON.stringify(replies), { status: 200 });
    const c = new Client({ registry: "http://reg", fetcher });
    const out = await c.loadArtifacts(["a", "b", "c", "d"], {
      layerPins: { b: "team-finance", c: "team-finance", d: "team-finance" },
    });
    expect(out.map((r) => r.status)).toEqual(["ok", "error", "error", "ok"]);
    expect(out[1].error).toMatchObject({ code: "materialize.request_mismatch", details: { constraint: "delivery_record", served: 2, required: 3 } });
    expect(out[2].error).toMatchObject({ details: { constraint: "layer" } });

    const strict = new Client({ registry: "http://reg", fetcher, requireLayerVerification: true });
    const strictOut = await strict.loadArtifacts(["a", "b", "c", "d"]);
    expect(strictOut.map((r) => r.status)).toEqual(["error", "error", "ok", "ok"]);
    expect(strictOut[0].error).toMatchObject({ details: { constraint: "delivery_record" } });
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

    // A version 2 response names its layer member, unattested, and a
    // mistyped overrides member reads as absent.
    reply = { ...(await record("finance/pay")), overrides: [1] };
    const v2 = await c.loadArtifact("finance/pay");
    expect([v2.layer, v2.deliveryRecord, v2.overrides]).toEqual(["team-finance", 2, undefined]);

    // A version 3 record of a row with no layer frames the empty layer.
    reply = await record("finance/pay", "");
    const empty = await c.loadArtifact("finance/pay");
    expect([empty.layer, empty.deliveryRecord, empty.overrides]).toEqual(["", 3, undefined]);
  });

  // Spec: §4.6 (Same-ID copies), §7.6.2 (Delivery record)
  it("names the layer, the record version, and overrides on loadArtifacts", async () => {
    const a = { ...(await entry("a", "alice-personal")), overrides: ["team-finance"] };
    const b = await entry("b");
    const reg = registry(() => [a, b]);
    const c = new Client({ registry: "http://reg", fetcher: reg.fetcher });
    const [ra, rb] = await c.loadArtifacts(["a", "b"]);
    expect([ra.layer, ra.deliveryRecord, ra.overrides]).toEqual(["alice-personal", 3, ["team-finance"]]);
    expect([rb.layer, rb.deliveryRecord, rb.overrides]).toEqual(["team-finance", 2, undefined]);
  });
});
