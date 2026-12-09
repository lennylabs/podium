// The §4.7.11 consumer procedure and the §6.6 output ownership rule through
// the TypeScript client: policy sources, the request binding on load and
// batch calls, the attestation check against a stub registry that serves
// key-signed bundles, the workspace overlay, and materialize() with the
// output record.
//
// Spec: §4.7.11, §6.6, §6.6.2, §7.6.3

import { createHash } from "node:crypto";
import { mkdir, mkdtemp, readFile, rm, stat, symlink, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import { AttestationFailure, Client, ClientVersionUnsupported, RegistryError } from "./index.js";
import { fileDigest2, packageDigest2, packageDigestCandidates, type CheckedRecord } from "./attest/record.js";
import { keySignedBundle, newTestKey, statementOf, type TestKey } from "./attest/test_bundles.js";
import { isolateVerification, served, stubRegistry } from "./test_support.js";

const REGISTRY = "http://registry.test";
const iso = isolateVerification();

function ruleBody(id: string, extra: Record<string, unknown> = {}): Record<string, unknown> {
  return {
    id,
    type: "rule",
    version: "1.0.0",
    content_hash: "sha256:" + "1".repeat(64),
    sensitivity: "internal",
    artifact_revision: "2025-06-01T12:34:56.789012Z",
    frontmatter: "---\ntype: rule\nversion: 1.0.0\n---\nBody.\n",
    manifest_body: "Body.\n",
    resources: { "notes.txt": "hello\n" },
    ...extra,
  };
}

async function digestOfBody(body: Record<string, unknown>): Promise<string> {
  const resources = new Map<string, string>();
  for (const [p, v] of Object.entries((body.resources ?? {}) as Record<string, string>)) {
    const h = new Uint8Array(await crypto.subtle.digest("SHA-256", new TextEncoder().encode(v)));
    resources.set(p, "sha256:" + Array.from(h, (b) => b.toString(16).padStart(2, "0")).join(""));
  }
  const rec: CheckedRecord = {
    id: body.id as string,
    version: body.version as string,
    type: body.type as string,
    content_hash: "",
    sensitivity: body.sensitivity as string,
    frontmatter: body.frontmatter as string,
    manifest_body: body.manifest_body as string,
    skill_raw: "",
    resources,
  };
  const [d] = await packageDigestCandidates(rec, { deprecated: false, replacedBy: "" });
  return d;
}

function sha256Hex(b: Uint8Array): string {
  return createHash("sha256").update(b).digest("hex");
}

// attestedRoutes serves body with an attestations member that names a bundle
// signed by key, and the bundle endpoint that serves it. subjectName
// replaces the subject name the statement lists.
async function attestedRoutes(key: TestKey, body: Record<string, unknown>, subjectName?: string) {
  const digest = await digestOfBody(body);
  const name = subjectName ?? `${body.id}@${body.version}`;
  const bundle = keySignedBundle(key, statementOf([{ name, digest: { sha256: digest.slice(7) } }]));
  const hex = sha256Hex(bundle);
  return {
    [`/v1/attestations/sha256%3A${hex}`]: { bundle: Buffer.from(bundle).toString("base64") },
    response: await served({ ...body, attestations: [{ digest: `sha256:${hex}` }] }),
  };
}

async function policyFile(key: TestKey, mode: string, ids = ["**"]): Promise<string> {
  const file = join(iso.home, `policy-${mode}-${Math.random()}.json`);
  await writeFile(file, JSON.stringify({ version: 1, rules: [{ ids, mode, requirements: [{ signers: [{ public_key: key.pem }] }] }] }));
  return file;
}

async function codeOf(p: Promise<unknown>): Promise<[string, unknown]> {
  try {
    await p;
    return ["", undefined];
  } catch (e) {
    if (!(e instanceof RegistryError)) throw e;
    return [e.code, e.details.constraint];
  }
}

describe("client construction (§6.6.2, §7.6.3)", () => {
  it("refuses a PODIUM_LOCK_STALE_AFTER below 10 seconds or not a duration with config.invalid, under every policy", () => {
    for (const bad of ["5s", "ten", "-20s"]) {
      vi.stubEnv("PODIUM_LOCK_STALE_AFTER", bad);
      expect(() => new Client({ registry: REGISTRY })).toThrow(/config.invalid/);
    }
    for (const good of ["", "  ", "10s", "1m30s", "15.5s"]) {
      vi.stubEnv("PODIUM_LOCK_STALE_AFTER", good);
      expect(() => new Client({ registry: REGISTRY })).not.toThrow();
    }
  });

  it("refuses an attestation mode that is not none, warn, or require, and a bad PODIUM_ATTESTATION_MAX_BYTES", () => {
    expect(() => new Client({ registry: REGISTRY, attestationPolicy: "strict" as "warn" })).toThrow(/config.attestation_policy_unavailable/);
    vi.stubEnv("PODIUM_ATTESTATION_MAX_BYTES", "1k");
    expect(() => new Client({ registry: REGISTRY })).toThrow(/config.invalid/);
  });

  it("refuses at the first registry request a policy file that cannot be loaded, whatever the modes", async () => {
    const missing = join(iso.home, "absent.json");
    const stub = stubRegistry({ "/v1/load_artifact": await served(ruleBody("team/rule")) });
    const c = new Client({ registry: REGISTRY, fetcher: stub.fetcher, attestationPolicyFile: missing });
    expect((await codeOf(c.loadArtifact("team/rule")))[0]).toBe("config.attestation_policy_unavailable");
    expect(stub.requests).toEqual([]);
    vi.stubEnv("PODIUM_ATTESTATION_POLICY", "loose");
    const env = new Client({ registry: REGISTRY, fetcher: stub.fetcher });
    expect((await codeOf(env.loadArtifact("team/rule")))[0]).toBe("config.attestation_policy_unavailable");
  });
});

describe("request binding in every client (§4.7.11)", () => {
  it("refuses a requested ID that breaks the well-formed rule before any request", async () => {
    const stub = stubRegistry({});
    const c = new Client({ registry: REGISTRY, fetcher: stub.fetcher });
    expect(await codeOf(c.loadArtifact("GIT~1"))).toEqual(["materialize.request_mismatch", "id_form"]);
    expect(await codeOf(c.loadArtifacts(["ok/id", "a/../b"]))).toEqual(["materialize.request_mismatch", "id_form"]);
    expect(stub.requests).toEqual([]);
  });

  it("refuses a served ID that differs from the requested one under no policy", async () => {
    const stub = stubRegistry({ "/v1/load_artifact": await served(ruleBody("personal/x")) });
    const c = new Client({ registry: REGISTRY, fetcher: stub.fetcher });
    expect(await codeOf(c.loadArtifact("finance/close-books"))).toEqual(["materialize.request_mismatch", "id"]);
  });

  it("binds each ok batch entry to the request by its id and pin", async () => {
    const reply = [
      await served({ ...ruleBody("a"), status: "ok", resources: [] }),
      await served({ ...ruleBody("x"), status: "ok", resources: [] }),
      await served({ ...ruleBody("b", { version: "3.0.0", frontmatter: "---\ntype: rule\nversion: 3.0.0\n---\nBody.\n" }), status: "ok", resources: [] }),
    ];
    const stub = stubRegistry({ "/v1/artifacts:batchLoad": reply });
    const c = new Client({ registry: REGISTRY, fetcher: stub.fetcher });
    const results = await c.loadArtifacts(["a", "b"], { versionPins: { b: "2.x" } });
    expect(results.map((r) => [r.status, r.error?.code ?? "", (r.error as RegistryError | undefined)?.details?.constraint])).toEqual([
      ["ok", "", undefined],
      ["error", "materialize.request_mismatch", "batch_entry"],
      ["error", "materialize.request_mismatch", "version"],
    ]);
  });
});

describe("attestation check through the client (§4.7.11)", () => {
  const key = newTestKey();

  it("returns a record that a key-based require rule accepts", async () => {
    const body = ruleBody("team/rule");
    const { response, ...bundles } = await attestedRoutes(key, body);
    const stub = stubRegistry({ "/v1/load_artifact": response, ...bundles });
    const c = new Client({ registry: REGISTRY, fetcher: stub.fetcher, attestationPolicyFile: await policyFile(key, "require") });
    const art = await c.loadArtifact("team/rule");
    expect(art.id).toBe("team/rule");
    // The bundle is fetched once per digest.
    await c.loadArtifact("team/rule");
    expect(stub.requests.filter((u) => u.includes("/v1/attestations/"))).toHaveLength(1);
  });

  // spec: §7.2.3 — a bundle fetch the client version floor refuses raises
  // ClientVersionUnsupported under warn and under require, rather than an
  // attestation code or a warning.
  it("raises ClientVersionUnsupported for a refused bundle fetch", async () => {
    const body = ruleBody("team/rule");
    const { response, ...bundles } = await attestedRoutes(key, body);
    const refusal = new Response(
      JSON.stringify({
        code: "registry.client_version_unsupported",
        message: "Update the SDK.",
        details: { client: "sdk", version: "0.0.0-dev", minimum: "0.8.0" },
      }),
      { status: 400 },
    );
    const refused = Object.fromEntries(Object.keys(bundles).map((k) => [k, () => refusal.clone()]));
    const stub = stubRegistry({ "/v1/load_artifact": response, ...refused });
    for (const mode of ["warn", "require"]) {
      const c = new Client({ registry: REGISTRY, fetcher: stub.fetcher, attestationPolicyFile: await policyFile(key, mode) });
      const err = await c.loadArtifact("team/rule").then(
        () => undefined,
        (e: unknown) => e,
      );
      expect(err, mode).toBeInstanceOf(ClientVersionUnsupported);
      expect((err as Error).message).toBe("Update the SDK.");
    }
  });

  it("refuses under require, and warns and delivers under warn, a record its bundle does not list", async () => {
    const body = ruleBody("team/rule");
    const { response, ...bundles } = await attestedRoutes(key, body, "team/rule@9.9.9");
    const stub = stubRegistry({ "/v1/load_artifact": response, ...bundles });
    const strict = new Client({ registry: REGISTRY, fetcher: stub.fetcher, attestationPolicyFile: await policyFile(key, "require") });
    expect(await codeOf(strict.loadArtifact("team/rule"))).toEqual(["materialize.attestation_mismatch", "subject"]);
    const warnings: string[] = [];
    const spy = vi.spyOn(process, "emitWarning").mockImplementation((w) => void warnings.push(String(w)));
    const loose = new Client({ registry: REGISTRY, fetcher: stub.fetcher, attestationPolicyFile: await policyFile(key, "warn") });
    expect((await loose.loadArtifact("team/rule")).id).toBe("team/rule");
    spy.mockRestore();
    expect(warnings).toEqual(["team/rule: materialize.attestation_mismatch (constraint subject)"]);
  });

  it("reads the default mode from the environment and the policy file from a user sync.yaml", async () => {
    await mkdir(join(iso.home, ".podium"), { recursive: true });
    const file = await policyFile(key, "require", ["team/**"]);
    await writeFile(join(iso.home, ".podium", "sync.yaml"), `defaults:\n  registry: ${REGISTRY}\n  attestation:\n    policy_file: ${file}\n`);
    vi.stubEnv("PODIUM_ATTESTATION_POLICY", "require");
    const stub = stubRegistry({ "/v1/load_artifact": await served(ruleBody("other/rule")) });
    const c = new Client({ registry: REGISTRY, fetcher: stub.fetcher });
    // other/rule matches no rule of the user's file under a user default of
    // require.
    expect(await codeOf(c.loadArtifact("other/rule"))).toEqual(["materialize.attestation_untrusted", "user_rule"]);
  });

  it("fetches bundles under the size limit and refuses a larger response", async () => {
    const body = ruleBody("team/rule");
    const { response, ...bundles } = await attestedRoutes(key, body);
    vi.stubEnv("PODIUM_ATTESTATION_MAX_BYTES", "64");
    const stub = stubRegistry({ "/v1/load_artifact": response, ...bundles });
    const c = new Client({ registry: REGISTRY, fetcher: stub.fetcher, attestationPolicyFile: await policyFile(key, "require") });
    expect(await codeOf(c.loadArtifact("team/rule"))).toEqual(["materialize.attestation_invalid", "limits"]);
  });

  it("classifies the answers of the bundle endpoint", async () => {
    const body = ruleBody("team/rule");
    const { response, ...bundles } = await attestedRoutes(key, body);
    const route = Object.keys(bundles)[0];
    const run = async (reply: unknown) => {
      const stub = stubRegistry({ "/v1/load_artifact": response, [route]: () => reply });
      const c = new Client({ registry: REGISTRY, fetcher: stub.fetcher, attestationPolicyFile: await policyFile(key, "require") });
      return codeOf(c.loadArtifact("team/rule"));
    };
    expect(await run(new Response("{}", { status: 404 }))).toEqual(["materialize.attestation_missing", undefined]);
    expect(await run(new Response("{}", { status: 503 }))).toEqual(["materialize.attestation_missing", undefined]);
    expect(await run(new Response("{}", { status: 403 }))).toEqual(["materialize.attestation_invalid", "fetch"]);
    expect(await run({ bundle: "not base64!" })).toEqual(["materialize.attestation_invalid", "fetch"]);
    expect(await run({ bundle: Buffer.from("other bytes").toString("base64") })).toEqual(["materialize.attestation_invalid", "fetch"]);
    const unreachable = stubRegistry({ "/v1/load_artifact": response });
    const fetcher: typeof fetch = async (input, init) => {
      if (String(input).includes("/v1/attestations/")) throw new TypeError("fetch failed");
      return unreachable.fetcher(input, init);
    };
    const c = new Client({ registry: REGISTRY, fetcher, attestationPolicyFile: await policyFile(key, "require") });
    expect((await codeOf(c.loadArtifact("team/rule")))[0]).toBe("network.registry_unreachable");
  });

  it("checks each ok batch entry and turns a refusal into an error result", async () => {
    const body = ruleBody("team/rule");
    const { response, ...bundles } = await attestedRoutes(key, body);
    const plain = await served({ ...ruleBody("team/other"), status: "ok", resources: [] });
    const entry = { ...(response as Record<string, unknown>), status: "ok", resources: [{ path: "notes.txt", inline: "hello\n" }] };
    const stub = stubRegistry({ "/v1/artifacts:batchLoad": [await served(entry), plain], ...bundles });
    const c = new Client({ registry: REGISTRY, fetcher: stub.fetcher, attestationPolicyFile: await policyFile(key, "require") });
    const results = await c.loadArtifacts(["team/rule", "team/other"]);
    expect(results.map((r) => [r.status, r.error?.code ?? ""])).toEqual([
      ["ok", ""],
      ["error", "materialize.attestation_missing"],
    ]);
  });

  it("refuses at the first request a policy above none when the Sigstore libraries cannot load", async () => {
    vi.resetModules();
    vi.doMock("@sigstore/verify", () => {
      throw new Error("not installed");
    });
    try {
      const fresh = await import("./index.js");
      const stub = stubRegistry({});
      const c = new fresh.Client({ registry: REGISTRY, fetcher: stub.fetcher, attestationPolicy: "warn" });
      // The module was loaded again, so its error classes are new ones.
      await expect(c.loadArtifact("team/rule")).rejects.toMatchObject({ code: "config.attestation_policy_unavailable" });
      expect(stub.requests).toEqual([]);
    } finally {
      vi.doUnmock("@sigstore/verify");
      vi.resetModules();
    }
  });
});

describe("workspace overlay under the policy (§4.7.11 Workspace overlay)", () => {
  let overlay: string;
  beforeEach(async () => {
    overlay = await mkdtemp(join(tmpdir(), "podium-ov-"));
    await mkdir(join(overlay, "team", "draft"), { recursive: true });
    await writeFile(join(overlay, "team", "draft", "ARTIFACT.md"), "---\ntype: rule\nversion: 1.0.0\n---\nDraft.\n");
  });
  afterEach(async () => rm(overlay, { recursive: true, force: true }));

  it("applies an overlay artifact under none, and serves the ID from the registry under a user require", async () => {
    const stub = stubRegistry({ "/v1/load_artifact": await served(ruleBody("team/draft")) });
    const open = new Client({ registry: REGISTRY, fetcher: stub.fetcher, overlayPath: overlay });
    expect((await open.loadArtifact("team/draft")).manifest_body).toBe("Draft.\n");
    const key = newTestKey();
    const warnings: string[] = [];
    vi.spyOn(process, "emitWarning").mockImplementation((w) => void warnings.push(String(w)));
    const strict = new Client({ registry: REGISTRY, fetcher: stub.fetcher, overlayPath: overlay, attestationPolicyFile: await policyFile(key, "require") });
    vi.stubEnv("PODIUM_ATTESTATION_POLICY", "require");
    const loaded = await codeOf(strict.loadArtifact("team/draft"));
    expect(loaded[0]).toBe("materialize.attestation_missing");
    expect(warnings).toContain("team/draft: materialize.attestation_untrusted (constraint overlay)");
  });

  it("applies the overlay for every ID when ~/.podium/sync.yaml allows it, and none when it denies it", async () => {
    await mkdir(join(iso.home, ".podium"), { recursive: true });
    const stub = stubRegistry({ "/v1/load_artifact": await served(ruleBody("team/draft")) });
    vi.stubEnv("PODIUM_ATTESTATION_POLICY", "require");
    const key = newTestKey();
    const file = await policyFile(key, "require");
    await writeFile(join(iso.home, ".podium", "sync.yaml"), `defaults:\n  attestation:\n    overlay: allow\n    policy_file: ${file}\n`);
    const allow = new Client({ registry: REGISTRY, fetcher: stub.fetcher, overlayPath: overlay });
    expect((await allow.loadArtifact("team/draft")).manifest_body).toBe("Draft.\n");
    await writeFile(join(iso.home, ".podium", "sync.yaml"), "defaults:\n  attestation:\n    overlay: deny\n");
    vi.stubEnv("PODIUM_ATTESTATION_POLICY", "");
    vi.spyOn(process, "emitWarning").mockImplementation(() => undefined);
    const deny = new Client({ registry: REGISTRY, fetcher: stub.fetcher, overlayPath: overlay });
    expect((await deny.loadArtifact("team/draft")).manifest_body).toBe("Body.\n");
  });

  it("skips an overlay package with a resource path that is not portable, under every mode", async () => {
    await writeFile(join(overlay, "team", "draft", "CON.txt"), "x");
    vi.spyOn(process, "emitWarning").mockImplementation(() => undefined);
    const stub = stubRegistry({ "/v1/load_artifact": await served(ruleBody("team/draft")) });
    const c = new Client({ registry: REGISTRY, fetcher: stub.fetcher, overlayPath: overlay });
    expect((await c.loadArtifact("team/draft")).manifest_body).toBe("Body.\n");
  });
});

describe("materialize() and output ownership (§6.6, §6.6.2)", () => {
  const key = newTestKey();
  let dest: string;
  beforeEach(async () => {
    dest = await mkdtemp(join(tmpdir(), "podium-dest-"));
  });
  afterEach(async () => rm(dest, { recursive: true, force: true }));

  async function client(id: string, mode: string, ids = ["finance/**"]) {
    const body = ruleBody(id);
    const { response, ...bundles } = await attestedRoutes(key, body);
    const stub = stubRegistry({ "/v1/load_artifact": response, ...bundles });
    return new Client({ registry: REGISTRY, fetcher: stub.fetcher, attestationPolicyFile: await policyFile(key, mode, ids) });
  }

  async function recordOf(): Promise<Array<Record<string, unknown>>> {
    return JSON.parse(await readFile(join(dest, ".podium", "outputs.json"), "utf8")).units;
  }

  it("keeps the output record and lock under a policy above none", async () => {
    const c = await client("finance/pay", "require");
    await (await c.loadArtifact("finance/pay")).materialize(dest);
    expect(await recordOf()).toEqual([
      { kind: "directory", path: "finance/pay", id: "finance/pay", reserved: false },
      { kind: "file", path: "finance/pay/ARTIFACT.md", id: "finance/pay", reserved: false },
      { kind: "file", path: "finance/pay/notes.txt", id: "finance/pay", reserved: false },
    ]);
    await expect(stat(join(dest, ".podium", "outputs.json.lock"))).rejects.toBeDefined();
  });

  it("skips an ID under none whose output folds onto a protected ID's directory, and writes nothing", async () => {
    const protectedClient = await client("finance/pay", "require", ["finance/pay"]);
    await (await protectedClient.loadArtifact("finance/pay")).materialize(dest);
    const other = await client("Finance/pay", "require", ["finance/pay"]);
    const art = await other.loadArtifact("Finance/pay");
    expect(await codeOf(art.materialize(dest))).toEqual(["materialize.output_conflict", "directory"]);
    expect((await recordOf()).every((u) => u.id === "finance/pay")).toBe(true);
  });

  it("removes the recorded output of an ID under none that an ID under require takes", async () => {
    const noneClient = await client("Finance/pay", "require", ["finance/pay"]);
    await (await noneClient.loadArtifact("Finance/pay")).materialize(dest);
    expect((await recordOf()).map((u) => u.id)).toContain("Finance/pay");
    const protectedClient = await client("finance/pay", "require", ["finance/pay"]);
    await (await protectedClient.loadArtifact("finance/pay")).materialize(dest);
    expect((await recordOf()).every((u) => u.id === "finance/pay")).toBe(true);
  });

  it("skips output that touches a recorded unit in a client with no policy, and writes as before elsewhere", async () => {
    const c = await client("finance/pay", "require");
    await (await c.loadArtifact("finance/pay")).materialize(dest);
    const stub = stubRegistry({ "/v1/load_artifact": await served(ruleBody("finance/pay")) });
    const open = new Client({ registry: REGISTRY, fetcher: stub.fetcher });
    expect(await codeOf((await open.loadArtifact("finance/pay")).materialize(dest))).toEqual(["materialize.output_conflict", "file"]);
    const elsewhere = stubRegistry({ "/v1/load_artifact": await served(ruleBody("team/rule")) });
    const free = new Client({ registry: REGISTRY, fetcher: elsewhere.fetcher });
    await (await free.loadArtifact("team/rule")).materialize(dest);
    expect(await readFile(join(dest, "team", "rule", "notes.txt"), "utf8")).toBe("hello\n");
  });

  it("refuses to write under require at a destination whose record does not parse", async () => {
    await mkdir(join(dest, ".podium"), { recursive: true });
    await writeFile(join(dest, ".podium", "outputs.json"), "{not json");
    const c = await client("finance/pay", "require");
    expect(await codeOf((await c.loadArtifact("finance/pay")).materialize(dest))).toEqual(["materialize.output_conflict", "record"]);
    const warnings: string[] = [];
    vi.spyOn(process, "emitWarning").mockImplementation((w) => void warnings.push(String(w)));
    const stub = stubRegistry({ "/v1/load_artifact": await served(ruleBody("team/rule")) });
    await (await new Client({ registry: REGISTRY, fetcher: stub.fetcher }).loadArtifact("team/rule")).materialize(dest);
    expect(warnings).toEqual(["team/rule: materialize.output_conflict (constraint record)"]);
  });

  it("leaves an unreadable record as it is under a warn-only policy, and writes the output", async () => {
    await mkdir(join(dest, ".podium"), { recursive: true });
    await writeFile(join(dest, ".podium", "outputs.json"), "{not json");
    vi.spyOn(process, "emitWarning").mockImplementation(() => undefined);
    const c = await client("finance/pay", "warn");
    await (await c.loadArtifact("finance/pay")).materialize(dest);
    expect(await readFile(join(dest, ".podium", "outputs.json"), "utf8")).toBe("{not json");
    expect(await readFile(join(dest, "finance", "pay", "notes.txt"), "utf8")).toBe("hello\n");
  });

  it("writes a record of an ID under none when the policy holds a rule above none", async () => {
    const stub = stubRegistry({ "/v1/load_artifact": await served(ruleBody("team/rule")) });
    const c = new Client({ registry: REGISTRY, fetcher: stub.fetcher, attestationPolicyFile: await policyFile(key, "require") });
    await (await c.loadArtifact("team/rule").catch(() => undefined));
    const none = new Client({
      registry: REGISTRY,
      fetcher: stub.fetcher,
      attestationPolicyFile: await policyFile(key, "require", ["finance/**"]),
    });
    await (await none.loadArtifact("team/rule")).materialize(dest);
    expect((await recordOf()).map((u) => u.id)).toEqual(["team/rule", "team/rule", "team/rule"]);
  });

  it("refuses a .podium that is a symbolic link", async () => {
    const elsewhere = await mkdtemp(join(tmpdir(), "podium-link-"));
    try {
      await symlink(elsewhere, join(dest, ".podium"));
      const c = await client("finance/pay", "require");
      expect((await codeOf((await c.loadArtifact("finance/pay")).materialize(dest)))[0]).toBe("materialize.output_conflict");
    } finally {
      await rm(elsewhere, { recursive: true, force: true });
    }
  });

  it("is exported as AttestationFailure", () => {
    expect(new AttestationFailure("materialize.output_conflict", "file", "x")).toBeInstanceOf(RegistryError);
  });
});

describe("subject digest rule through the client (§4.7.11 Subject digest)", () => {
  const key = newTestKey();

  // digest2OfBody is the /2 form of the package digest of a version 3 body,
  // as the signer's podium computes it from the files.
  async function digest2OfBody(body: Record<string, unknown>): Promise<string> {
    const entries = new Map<string, string>();
    for (const [p, v] of Object.entries((body.resources ?? {}) as Record<string, string>)) {
      entries.set(p, await fileDigest2(new TextEncoder().encode(v)));
    }
    entries.set("ARTIFACT.md", await fileDigest2(new TextEncoder().encode(body.frontmatter as string)));
    return packageDigest2({ type: body.type as string, sensitivity: body.sensitivity as string, deprecated: false, replacedBy: "" }, entries);
  }

  async function routes(body: Record<string, unknown>, sha384: string) {
    const digest = await digestOfBody(body);
    const sub: Record<string, string> = { sha256: digest.slice(7) };
    if (sha384) sub.sha384 = sha384;
    const bundle = keySignedBundle(key, statementOf([{ name: `${body.id}@${body.version}`, digest: sub }]));
    const hex = sha256Hex(bundle);
    return {
      [`/v1/attestations/sha256%3A${hex}`]: { bundle: Buffer.from(bundle).toString("base64") },
      "/v1/load_artifact": await served({ ...body, attestations: [{ digest: `sha256:${hex}` }] }),
    };
  }

  // Spec: §4.7.11 (Subject digest, Attestation check steps 5 and 10) — a
  // subject that carries the /2 form of a version 3 record's package digest
  // passes; one whose sha384 member names another value, and any sha384
  // member against a version 2 record, fail with attestation_mismatch
  // (subject).
  it("compares a sha384 member with the /2 form of the record", async () => {
    const v3 = ruleBody("team/rule", { delivery_record: 3, layer: "team", content_digest: "sha384:" + "2".repeat(96) });
    const d2 = (await digest2OfBody(v3)).slice("sha384:".length);
    const load = async (body: Record<string, unknown>, sha384: string) => {
      const stub = stubRegistry(await routes(body, sha384));
      const c = new Client({ registry: REGISTRY, fetcher: stub.fetcher, attestationPolicyFile: await policyFile(key, "require") });
      return codeOf(c.loadArtifact("team/rule"));
    };
    expect(await load(v3, d2)).toEqual(["", undefined]);
    expect(await load(v3, "")).toEqual(["", undefined]);
    expect(await load(v3, "e".repeat(96))).toEqual(["materialize.attestation_mismatch", "subject"]);
    expect(await load(ruleBody("team/rule"), d2)).toEqual(["materialize.attestation_mismatch", "subject"]);
  });
});
