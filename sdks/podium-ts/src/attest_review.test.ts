// Review round 1 of #274: each finding as a test of the fixed behaviour.
//
// Spec: §4.7.11, §6.6, §6.6.2, §7.5.2, §7.6.3

import { createHash } from "node:crypto";
import { mkdir, mkdtemp, readdir, readFile, rm, symlink, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import { BundleNotFound, Checker, type Delivery } from "./attest/check.js";
import { foldName } from "./attest/fold.js";
import { parsePublicKey } from "./attest/keys.js";
import { packageDigestCandidates, type CheckedRecord } from "./attest/record.js";
import { resolveAttestation } from "./attest/sources.js";
import { keySignedBundle, newTestKey, statementOf } from "./attest/test_bundles.js";
import { AttestationRefusal, checkLibraryVersions, verifyKeySignedBundle } from "./attest/verify.js";
import { Client, LoadedArtifact, MaterializeError, RegistryError } from "./index.js";
import { isolateVerification, served, stubRegistry } from "./test_support.js";

const REGISTRY = "http://registry.test";
const iso = isolateVerification();
const enc = (s: string) => new TextEncoder().encode(s);
const sha = (b: Uint8Array | string) => createHash("sha256").update(b).digest("hex");

function ruleBody(id: string): Record<string, unknown> {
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
  };
}

async function codeOf(p: Promise<unknown>): Promise<string> {
  try {
    await p;
    return "accepted";
  } catch (e) {
    if (e instanceof RegistryError) return e.code;
    if (e instanceof MaterializeError) return "MaterializeError";
    throw e;
  }
}

describe("F1: the sync.yaml reader fails closed", () => {
  const cases: Record<string, string> = {
    // Go reads require from each of the first three.
    flow: "defaults:\n  attestation: {policy: require}\n",
    quotedKey: 'defaults:\n  attestation:\n    "policy": require\n',
    flowDefaults: "defaults: {attestation: {policy: require}}\n",
    // Go refuses each of these.
    repeatedKey: "defaults:\n  attestation:\n    policy: require\n    policy: none\n",
    repeatedMerge: "defaults:\n  <<: {attestation: {policy: none}}\n  <<: {attestation: {policy: require}}\n",
    unknownTopLevel: "attestation:\n  policy: require\n",
    // Go reads these; the SDK refuses them rather than skip them.
    anchor: "defaults:\n  attestation: &a\n    policy: require\n",
    tag: "defaults:\n  attestation:\n    policy: !!str require\n",
  };
  for (const [name, text] of Object.entries(cases)) {
    it(`never returns an unattested record for ${name}`, async () => {
      await mkdir(join(iso.home, ".podium"), { recursive: true });
      await writeFile(join(iso.home, ".podium", "sync.yaml"), text);
      const stub = stubRegistry({ "/v1/load_artifact": await served(ruleBody("team/rule")) });
      const code = await codeOf(new Client({ registry: REGISTRY, fetcher: stub.fetcher }).loadArtifact("team/rule"));
      expect(["materialize.attestation_untrusted", "config.attestation_policy_unavailable"]).toContain(code);
    });
  }
});

describe("F2: materialize() stays inside its destination", () => {
  let dest: string;
  let outside: string;
  beforeEach(async () => {
    dest = await mkdtemp(join(tmpdir(), "podium-dest-"));
    outside = await mkdtemp(join(tmpdir(), "podium-outside-"));
  });
  afterEach(async () => {
    await rm(dest, { recursive: true, force: true });
    await rm(outside, { recursive: true, force: true });
  });

  const art = () =>
    new LoadedArtifact({
      id: "team/rule",
      type: "rule",
      version: "1.0.0",
      frontmatter: "---\ntype: rule\n---\n",
      manifest_body: "",
      resources: { "x.sh": "echo pwned\n" },
      large_resources: {},
    });

  it("refuses a directory link that leaves the destination, with no policy", async () => {
    await mkdir(join(dest, "team"), { recursive: true });
    await symlink(outside, join(dest, "team", "rule"));
    expect(await codeOf(art().materialize(dest))).toBe("MaterializeError");
    await expect(readFile(join(outside, "x.sh"))).rejects.toBeDefined();
  });

  it("refuses the same link under a warn policy, and writes no record", async () => {
    const overlay = join(iso.cwd, "ov");
    await mkdir(join(overlay, "team", "rule"), { recursive: true });
    await writeFile(join(overlay, "team", "rule", "ARTIFACT.md"), "---\ntype: rule\nversion: 1.0.0\n---\nBody.\n");
    await writeFile(join(overlay, "team", "rule", "x.sh"), "echo pwned\n");
    await mkdir(join(dest, "team"), { recursive: true });
    await symlink(outside, join(dest, "team", "rule"));
    const c = new Client({ registry: REGISTRY, overlayPath: overlay, attestationPolicy: "warn", fetcher: async () => new Response("{}") });
    expect(await codeOf((await c.loadArtifact("team/rule")).materialize(dest))).toBe("MaterializeError");
    await expect(readFile(join(outside, "x.sh"))).rejects.toBeDefined();
  });

  it("refuses a link at the file path itself, even one that resolves inside", async () => {
    await mkdir(join(dest, "team", "rule"), { recursive: true });
    await writeFile(join(dest, "victim.txt"), "keep");
    await symlink(join(dest, "victim.txt"), join(dest, "team", "rule", "x.sh"));
    expect(await codeOf(art().materialize(dest))).toBe("MaterializeError");
    expect(await readFile(join(dest, "victim.txt"), "utf8")).toBe("keep");
  });

  it("compares the resolved paths, so a link inside the destination cannot carry output into another ID's directory", async () => {
    const key = newTestKey();
    const file = join(iso.home, "p.json");
    await writeFile(file, JSON.stringify({ version: 1, rules: [{ ids: ["finance/**"], mode: "warn", requirements: [{ signers: [{ public_key: key.pem }] }] }] }));
    // finance/pay is recorded at the destination under its rule.
    await mkdir(join(dest, ".podium"), { recursive: true });
    await mkdir(join(dest, "finance", "pay"), { recursive: true });
    await writeFile(
      join(dest, ".podium", "outputs.json"),
      JSON.stringify({ version: 1, units: [{ kind: "directory", path: "finance/pay", id: "finance/pay", reserved: false }] }),
    );
    await mkdir(join(dest, "team"), { recursive: true });
    await symlink(join(dest, "finance", "pay"), join(dest, "team", "rule"));
    const stub = stubRegistry({ "/v1/load_artifact": await served(ruleBody("team/rule")) });
    // A client with no policy refuses output that touches the recorded unit.
    const open = new Client({ registry: REGISTRY, fetcher: stub.fetcher });
    expect(await codeOf((await open.loadArtifact("team/rule")).materialize(dest))).toBe("materialize.output_conflict");
    // A client under the policy sees team/rule's output inside finance/pay.
    const warnings: string[] = [];
    vi.spyOn(process, "emitWarning").mockImplementation((w) => void warnings.push(String(w)));
    const policed = new Client({ registry: REGISTRY, fetcher: stub.fetcher, attestationPolicyFile: file });
    await (await policed.loadArtifact("team/rule")).materialize(dest);
    expect(warnings.some((w) => w.includes("materialize.output_conflict (constraint directory)"))).toBe(true);
  });
});

describe("F3: the bundle cache keeps only a checked bundle", () => {
  it("fetches again after a bad answer, and accepts the right bundle", async () => {
    const key = newTestKey();
    const body = ruleBody("team/rule");
    const rec: CheckedRecord = {
      id: "team/rule", version: "1.0.0", type: "rule", content_hash: "", sensitivity: "internal",
      frontmatter: body.frontmatter as string, manifest_body: body.manifest_body as string, skill_raw: "",
      resources: new Map([["notes.txt", "sha256:" + sha("hello\n")]]),
    };
    const [digest] = await packageDigestCandidates(rec, { deprecated: false, replacedBy: "" });
    const bundle = keySignedBundle(key, statementOf([{ name: "team/rule@1.0.0", digest: { sha256: digest.slice(7) } }]));
    const hex = sha(bundle);
    const file = join(iso.home, "p.json");
    await writeFile(file, JSON.stringify({ version: 1, rules: [{ ids: ["**"], mode: "require", requirements: [{ signers: [{ public_key: key.pem }] }] }] }));
    let n = 0;
    const stub = stubRegistry({
      "/v1/load_artifact": await served({ ...body, attestations: [{ digest: `sha256:${hex}` }] }),
      [`/v1/attestations/sha256%3A${hex}`]: () => ({ bundle: Buffer.from(n++ === 0 ? new Uint8Array([1, 2, 3]) : bundle).toString("base64") }),
    });
    const c = new Client({ registry: REGISTRY, fetcher: stub.fetcher, attestationPolicyFile: file });
    expect(await codeOf(c.loadArtifact("team/rule"))).toBe("materialize.attestation_invalid");
    expect(await codeOf(c.loadArtifact("team/rule"))).toBe("accepted");
    expect(n).toBe(2);
    await c.loadArtifact("team/rule");
    expect(n).toBe(2);
  });

  it("bounds the cache by its total bytes", async () => {
    const c = new Client({ registry: REGISTRY });
    const internals = c as unknown as { keepBundle(cred: string, d: string, b: Uint8Array): Promise<void>; bundleCache: Map<string, Uint8Array> };
    for (let i = 0; i < 65; i++) {
      const b = new Uint8Array(1 << 20);
      b[0] = i;
      await internals.keepBundle("", `sha256:${sha(b)}`, b);
    }
    expect(internals.bundleCache.size).toBe(1);
  });

  it("applies PODIUM_ATTESTATION_FETCH_TIMEOUT to the whole fetch, the body included", async () => {
    vi.stubEnv("PODIUM_ATTESTATION_FETCH_TIMEOUT", "200ms");
    const key = newTestKey();
    const file = join(iso.home, "p.json");
    await writeFile(file, JSON.stringify({ version: 1, rules: [{ ids: ["**"], mode: "require", requirements: [{ signers: [{ public_key: key.pem }] }] }] }));
    const d = "sha256:" + "a".repeat(64);
    const stub = stubRegistry({ "/v1/load_artifact": await served({ ...ruleBody("team/rule"), attestations: [{ digest: d }] }) });
    const fetcher: typeof fetch = async (input, init) => {
      if (!String(input).includes("/v1/attestations/")) return stub.fetcher(input, init);
      // Headers arrive at once; the body never ends.
      return new Response(new ReadableStream({ start: (ctl) => ctl.enqueue(enc('{"bundle":"')) }), { status: 200 });
    };
    const started = Date.now();
    const c = new Client({ registry: REGISTRY, fetcher, attestationPolicyFile: file });
    expect(await codeOf(c.loadArtifact("team/rule"))).toBe("network.registry_unreachable");
    expect(Date.now() - started).toBeLessThan(3_000);
  });

  // Spec: §4.7.11 (Attestation check, step 8) — the status of a 4xx answer
  // other than 404 decides the outcome. A 400 whose body stalls past the
  // fetch deadline, or whose body ends early, carries no readable refusal and
  // is materialize.attestation_invalid, as in the Go and Python consumers.
  it("reads a 400 whose body stalls or ends early as invalid", async () => {
    vi.stubEnv("PODIUM_ATTESTATION_FETCH_TIMEOUT", "200ms");
    const key = newTestKey();
    const file = join(iso.home, "p.json");
    await writeFile(file, JSON.stringify({ version: 1, rules: [{ ids: ["**"], mode: "require", requirements: [{ signers: [{ public_key: key.pem }] }] }] }));
    const d = "sha256:" + "a".repeat(64);
    const stub = stubRegistry({ "/v1/load_artifact": await served({ ...ruleBody("team/rule"), attestations: [{ digest: d }] }) });
    const bodies: Record<string, () => ReadableStream<Uint8Array>> = {
      stalled: () => new ReadableStream({ start: (ctl) => ctl.enqueue(enc('{"code":')) }),
      truncated: () =>
        new ReadableStream({
          start: (ctl) => {
            ctl.enqueue(enc('{"code":'));
            ctl.error(new TypeError("terminated"));
          },
        }),
    };
    for (const [name, body] of Object.entries(bodies)) {
      const fetcher: typeof fetch = async (input, init) => {
        if (!String(input).includes("/v1/attestations/")) return stub.fetcher(input, init);
        return new Response(body(), { status: 400 });
      };
      const c = new Client({ registry: REGISTRY, fetcher, attestationPolicyFile: file });
      const err = await c.loadArtifact("team/rule").then(
        () => undefined,
        (e: unknown) => e,
      );
      expect((err as RegistryError).code, name).toBe("materialize.attestation_invalid");
      expect((err as RegistryError).details?.constraint, name).toBe("fetch");
    }
  });
});

describe("the bundle cache is kept per credential", () => {
  // Spec: §4.7.11 (Attestation check, step 8), §7.3.5 — the registry serves a
  // bundle only to a caller it admits, so a bundle fetched under one token
  // does not answer a check after finishLogin() installs another. The client
  // fetches the bundle again under the new token, the registry withholds it,
  // and the load is refused as a fresh client under that token is.
  it("does not verify a load under a new token from the previous token's bundle", async () => {
    const key = newTestKey();
    const body = ruleBody("team/rule");
    const rec: CheckedRecord = {
      id: "team/rule", version: "1.0.0", type: "rule", content_hash: "", sensitivity: "internal",
      frontmatter: body.frontmatter as string, manifest_body: body.manifest_body as string, skill_raw: "",
      resources: new Map([["notes.txt", "sha256:" + sha("hello\n")]]),
    };
    const [digest] = await packageDigestCandidates(rec, { deprecated: false, replacedBy: "" });
    const bundle = keySignedBundle(key, statementOf([{ name: "team/rule@1.0.0", digest: { sha256: digest.slice(7) } }]));
    const hex = sha(bundle);
    const file = join(iso.home, "p.json");
    await writeFile(file, JSON.stringify({ version: 1, rules: [{ ids: ["**"], mode: "require", requirements: [{ signers: [{ public_key: key.pem }] }] }] }));
    const stub = stubRegistry({ "/v1/load_artifact": await served({ ...body, attestations: [{ digest: `sha256:${hex}` }] }) });
    const bundleAuth: string[] = [];
    const fetcher: typeof fetch = async (input, init) => {
      const url = String(input);
      const auth = (init?.headers as Record<string, string> | undefined)?.Authorization ?? "";
      if (url.endsWith("/.well-known/oauth-authorization-server")) {
        return new Response(JSON.stringify({ device_authorization_endpoint: "http://idp/device", token_endpoint: "http://idp/token" }));
      }
      if (url === "http://idp/device") {
        return new Response(JSON.stringify({ device_code: "dev-1", user_code: "WXYZ-1234", verification_uri: "http://idp/activate", interval: 0, expires_in: 600 }));
      }
      if (url === "http://idp/token") return new Response(JSON.stringify({ access_token: "token-B", token_type: "Bearer" }));
      if (url.includes("/v1/attestations/")) {
        bundleAuth.push(auth);
        if (auth !== "Bearer token-A") return new Response(JSON.stringify({ code: "registry.not_found" }), { status: 404 });
        return new Response(JSON.stringify({ bundle: Buffer.from(bundle).toString("base64") }));
      }
      return stub.fetcher(input, init);
    };

    const c = new Client({ registry: REGISTRY, fetcher, token: "token-A", attestationPolicyFile: file });
    expect(await codeOf(c.loadArtifact("team/rule"))).toBe("accepted");
    expect(bundleAuth).toEqual(["Bearer token-A"]);

    const pending = await c.startLogin();
    await c.finishLogin(pending, { timeoutMs: 10_000 });
    expect(await codeOf(c.loadArtifact("team/rule"))).toBe("materialize.attestation_missing");
    expect(bundleAuth).toEqual(["Bearer token-A", "Bearer token-B"]);

    const fresh = new Client({ registry: REGISTRY, fetcher, token: "token-B", attestationPolicyFile: file });
    expect(await codeOf(fresh.loadArtifact("team/rule"))).toBe("materialize.attestation_missing");

    // The first token's bundle is still kept under it.
    const back = c as unknown as { token: string };
    back.token = "token-A";
    const fetches = bundleAuth.length;
    expect(await codeOf(c.loadArtifact("team/rule"))).toBe("accepted");
    expect(bundleAuth.length).toBe(fetches);
  });

  // Spec: §4.7.11 (Attestation check, step 8) — a bundle is kept under the
  // exact Authorization value the fetch sent, hashed, and read under the
  // value the client would send. The token "X" and the token "Bearer X" send
  // different values and do not share a bundle, and no cache key holds a
  // token.
  it("keys a kept bundle by the hashed exact Authorization value", async () => {
    type Internals = {
      keepBundle(cred: string, d: string, b: Uint8Array): Promise<void>;
      bundleSource(): { bundle(d: string): Promise<Uint8Array> };
      bundleCache: Map<string, Uint8Array>;
    };
    const withheld = async () => new Response("{}", { status: 404 });
    const b = enc("bundle bytes");
    const d = `sha256:${sha(b)}`;

    const x = new Client({ registry: REGISTRY, token: "X", fetcher: withheld }) as unknown as Internals;
    await x.keepBundle("Bearer X", d, b);
    expect(await x.bundleSource().bundle(d)).toEqual(b);
    for (const k of x.bundleCache.keys()) {
      expect(k).not.toContain("X");
      expect(k).toBe(`sha256:${sha("Bearer X")} ${d}`);
    }

    const bearerX = new Client({ registry: REGISTRY, token: "Bearer X", fetcher: withheld }) as unknown as Internals;
    await bearerX.keepBundle("Bearer X", d, b);
    await expect(bearerX.bundleSource().bundle(d)).rejects.toBeInstanceOf(BundleNotFound);
    await bearerX.keepBundle("Bearer Bearer X", d, b);
    expect(await bearerX.bundleSource().bundle(d)).toEqual(b);

    const anon = new Client({ registry: REGISTRY, fetcher: withheld }) as unknown as Internals;
    await anon.keepBundle("Bearer X", d, b);
    await expect(anon.bundleSource().bundle(d)).rejects.toBeInstanceOf(BundleNotFound);
    await anon.keepBundle("", d, b);
    expect(await anon.bundleSource().bundle(d)).toEqual(b);
  });
});

describe("root freshness: the embedded public-good root", () => {
  const signer = { issuer: "https://accounts.acme.com", identity: "alice@acme.com" };
  async function checkUnder(env: Record<string, string>, clock: { releasedAt?: string; now?: () => number }, sync?: string) {
    const file = join(iso.home, "pg.json");
    await writeFile(file, JSON.stringify({ version: 1, rules: [{ ids: ["**"], mode: "require", requirements: [{ signers: [signer] }] }] }));
    if (sync) {
      await mkdir(join(iso.home, ".podium"), { recursive: true });
      await writeFile(join(iso.home, ".podium", "sync.yaml"), sync);
    }
    // A file the user's sync.yaml names is read from there alone.
    const s = await resolveAttestation(sync ? {} : { attestationPolicyFile: file }, env, iso.cwd, iso.home, clock);
    const garbage = enc("not a bundle");
    const checker = new Checker(s.policy, { bundle: async (d) => (d === "sha256:" + sha(garbage) ? garbage : Promise.reject(new BundleNotFound(d))) });
    const rec: CheckedRecord = {
      id: "team/rule", version: "1.0.0", type: "rule", content_hash: "", sensitivity: "",
      frontmatter: "---\ntype: rule\n---\nB\n", manifest_body: "B\n", skill_raw: "", resources: new Map(),
    };
    const members = new Map<string, unknown>([["attestations", [new Map([["digest", "sha256:" + sha(garbage)]])]]]);
    const d: Delivery = { request: { id: "team/rule", pin: "" }, record: rec, members };
    try {
      await checker.verify(d);
      return "accepted";
    } catch (e) {
      return (e as RegistryError).code;
    }
  }
  const now = () => Date.parse("2027-06-01T00:00:00Z");

  it("refuses verification under a root past PODIUM_SIGSTORE_ROOT_MAX_AGE, and under a root of unknown age", async () => {
    expect(await checkUnder({}, { releasedAt: "2027-01-01T00:00:00Z", now })).toBe("materialize.attestation_root_stale");
    expect(await checkUnder({}, { releasedAt: "", now })).toBe("materialize.attestation_root_stale");
    expect(await checkUnder({ PODIUM_SIGSTORE_ROOT_MAX_AGE: "4400h" }, { releasedAt: "2027-01-01T00:00:00Z", now })).toBe(
      "materialize.attestation_invalid",
    );
    expect(await checkUnder({}, { releasedAt: "2027-05-01T00:00:00Z", now })).toBe("materialize.attestation_invalid");
  });

  it("removes the limit with 0, takes root_max_age from the user's file, and lets a root file bypass the age", async () => {
    expect(await checkUnder({ PODIUM_SIGSTORE_ROOT_MAX_AGE: "0" }, { releasedAt: "", now })).toBe("materialize.attestation_invalid");
    const pg = join(iso.home, "pg.json");
    expect(await checkUnder({}, { releasedAt: "", now }, `defaults:\n  attestation:\n    root_max_age: "0s"\n    policy_file: ${pg}\n`)).toBe(
      "materialize.attestation_invalid",
    );
    const vectors = JSON.parse(await readFile(new URL("../../../test/vectors/attestation-bundles.json", import.meta.url), "utf-8"));
    const root = join(iso.home, "root.json");
    await writeFile(root, JSON.stringify(vectors.roots["public-good"]));
    expect(await checkUnder({ PODIUM_ATTESTATION_TRUSTED_ROOT_FILE: root }, { releasedAt: "", now })).toBe("materialize.attestation_invalid");
    await expect(resolveAttestation({}, { PODIUM_SIGSTORE_ROOT_MAX_AGE: "soon" }, iso.cwd, iso.home)).rejects.toMatchObject({
      code: "config.attestation_policy_unavailable",
    });
    expect(() => new Client({ registry: REGISTRY, ...{} })).not.toThrow();
    vi.stubEnv("PODIUM_SIGSTORE_ROOT_MAX_AGE", "-1h");
    expect(() => new Client({ registry: REGISTRY })).toThrow(/config.attestation_policy_unavailable/);
  });
});

describe("library versions", () => {
  it("accepts the pinned releases and refuses another", async () => {
    await checkLibraryVersions();
    const dir = await mkdtemp(join(tmpdir(), "podium-libs-"));
    try {
      const pkg = join(dir, "node_modules", "@sigstore", "verify");
      await mkdir(pkg, { recursive: true });
      await writeFile(join(pkg, "package.json"), JSON.stringify({ name: "@sigstore/verify", version: "9.9.9", main: "index.js" }));
      await writeFile(join(pkg, "index.js"), "module.exports = {};");
      await expect(checkLibraryVersions(join(dir, "entry.js"))).rejects.toThrow(/9\.9\.9/);
    } finally {
      await rm(dir, { recursive: true, force: true });
    }
  });
});

describe("bundle members (§4.7.11 Bundle format)", () => {
  const key = newTestKey();
  const statement = statementOf([{ name: "a@1.0.0", digest: { sha256: "a".repeat(64) } }]);
  async function reasonOf(mutate: (b: Record<string, unknown>) => string | Record<string, unknown>): Promise<string> {
    const b = JSON.parse(new TextDecoder().decode(keySignedBundle(key, statement)));
    const out = mutate(b);
    try {
      await verifyKeySignedBundle(enc(typeof out === "string" ? out : JSON.stringify(out)), await parsePublicKey(key.pem));
      return "accepted";
    } catch (e) {
      if (!(e instanceof AttestationRefusal)) throw e;
      return e.reason;
    }
  }

  it("refuses unknown members, members given twice, two keys of one oneof, and a snake_case media_type", async () => {
    expect(await reasonOf((b) => b)).toBe("accepted");
    expect(await reasonOf((b) => ({ ...b, extra: 1 }))).toBe("parse");
    expect(await reasonOf((b) => ({ ...b, media_type: b.mediaType }))).toBe("parse");
    expect(await reasonOf((b) => ({ ...b, verificationMaterial: { ...(b.verificationMaterial as object), x509CertificateChain: { certificates: [] } } }))).toBe("parse");
    expect(await reasonOf((b) => JSON.stringify(b).replace('"payloadType":', '"payloadType":"x","payloadType":'))).toBe("parse");
    expect(await reasonOf((b) => ({ ...b, dsseEnvelope: { ...(b.dsseEnvelope as object), unknown: true } }))).toBe("parse");
    expect(await reasonOf((b) => ({ ...b, messageSignature: { signature: "" } }))).toBe("parse");
  });

  it("refuses a malformed log entry member of one bundle without throwing past it", async () => {
    const entry = { logIndex: "x", logId: { keyId: "!!!" }, kindVersion: { kind: "dsse", version: "0.0.1" }, canonicalizedBody: "!!!" };
    const reason = await reasonOf((b) => ({ ...b, verificationMaterial: { ...(b.verificationMaterial as object), tlogEntries: [entry] } }));
    expect(["log_entry", "parse"]).toContain(reason);
  });
});

describe("the dotted-i rule after a dropped dot", () => {
  it("drops each dot above that follows i, and stays idempotent", () => {
    for (const s of ["i\u0307\u0307", "\u0130\u0307", "I\u0307\u0307", "\u0130\u0323\u0307"]) {
      expect(foldName(s)).toBe(foldName(foldName(s)));
    }
    expect(foldName("i\u0307\u0307")).toBe("i");
    expect(foldName("\u0130\u0307")).toBe("i");
  });
});

describe("PEM blocks as Go reads them", () => {
  const key = newTestKey();
  const [begin, ...rest] = key.pem.trim().split("\n");
  const end = rest.pop() as string;
  it("skips spaces and tabs inside the base64 and after the BEGIN line, and reads CRLF", async () => {
    const spaced = [begin + " \t", ...rest.map((l) => ` ${l.slice(0, 10)} \t${l.slice(10)} `), end].join("\n");
    expect((await parsePublicKey(spaced)).id).toBe(key.id);
    expect((await parsePublicKey([begin, ...rest, end].join("\r\n"))).id).toBe(key.id);
  });
  it("refuses text before the BEGIN line, a type that differs at the END line, and text after it", async () => {
    await expect(parsePublicKey(`x ${key.pem}`)).rejects.toThrow();
    await expect(parsePublicKey([begin, ...rest, "-----END EC PUBLIC KEY-----"].join("\n"))).rejects.toThrow();
    await expect(parsePublicKey([begin, ...rest, end + " x"].join("\n"))).rejects.toThrow();
  });
});

describe("workspace files of another directory or user (§4.7.11 workspace_file)", () => {
  it("ignores, with a warning, a workspace file in an ancestor that does not load, and refuses the working directory's own", async () => {
    const ws = await mkdtemp(join(tmpdir(), "podium-ws-"));
    try {
      await mkdir(join(ws, ".podium"), { recursive: true });
      await mkdir(join(ws, "sub"), { recursive: true });
      await writeFile(join(ws, ".podium", "sync.yaml"), "defaults:\n  attestation:\n    policy: strict\n");
      const warnings: string[] = [];
      vi.spyOn(process, "emitWarning").mockImplementation((w) => void warnings.push(String(w)));
      const s = await resolveAttestation({}, {}, join(ws, "sub"), iso.home);
      expect(s.policy.aboveNone()).toBe(false);
      expect(warnings.some((w) => w.includes("ignoring the workspace file"))).toBe(true);
      await expect(resolveAttestation({}, {}, ws, iso.home)).rejects.toMatchObject({ code: "config.attestation_policy_unavailable" });
      // A file that is a symbolic link is no user's own file.
      await writeFile(join(ws, "real.yaml"), "defaults:\n  attestation:\n    policy: strict\n");
      await rm(join(ws, ".podium", "sync.yaml"));
      await symlink(join(ws, "real.yaml"), join(ws, ".podium", "sync.yaml"));
      expect((await resolveAttestation({}, {}, ws, iso.home)).policy.aboveNone()).toBe(false);
    } finally {
      await rm(ws, { recursive: true, force: true });
    }
  });
});

describe("the release date of the embedded root", () => {
  it("is empty in a checkout, in the line the release workflow stamps", async () => {
    const src = await readFile(new URL("./attest/root_date.ts", import.meta.url), "utf-8");
    expect(src).toMatch(/^export const EMBEDDED_ROOT_DATE = "";$/m);
  });
});

// Review round 2 of #274: a dangling directory link at <id> that names a
// path outside the destination writes nothing there.
describe("a dangling directory link", () => {
  it("writes nothing outside the destination", async () => {
    const dest = await mkdtemp(join(tmpdir(), "podium-dest-"));
    const outside = await mkdtemp(join(tmpdir(), "podium-outside-"));
    try {
      await mkdir(join(dest, "team"), { recursive: true });
      await symlink(join(outside, "newdir"), join(dest, "team", "rule"));
      const art = new LoadedArtifact({
        id: "team/rule", type: "rule", version: "1.0.0", frontmatter: "---\ntype: rule\n---\n", manifest_body: "",
        resources: { "x.sh": "x\n" }, large_resources: {},
      });
      await expect(art.materialize(dest)).rejects.toThrow();
      expect(await readdir(outside)).toEqual([]);
    } finally {
      await rm(dest, { recursive: true, force: true });
      await rm(outside, { recursive: true, force: true });
    }
  });
});
