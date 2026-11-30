// Policy load in the TypeScript SDK: the policy file rules, the public_key of
// a key-based signer, trusted root files, and the policy sources.
//
// Spec: §4.7.11 (Consumer trust policy, Key-based signers, Trusted root files,
// Policy sources, Policy load), §7.6.3

import { generateKeyPairSync } from "node:crypto";
import { readFileSync } from "node:fs";
import { mkdir, mkdtemp, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import { parsePublicKey } from "./keys.js";
import { newPolicyFile, parsePolicyDocument } from "./policy.js";
import { embeddedPublicGoodRoot, loadTrustedRootFile, parseTrustedRoot } from "./roots.js";
import { readFetchTimeout, readMaxBundleBytes, readRootMaxAge, resolveAttestation } from "./sources.js";
import { readAttestationBlock } from "./syncyaml.js";
import { newTestKey } from "./test_bundles.js";
// @ts-expect-error -- the generator is a plain ES module with no declarations.
import { generate as generateRoot } from "../../scripts/gen-public-good-root.mjs";

const enc = (s: string) => new TextEncoder().encode(s);
const VECTORS = JSON.parse(readFileSync(new URL("../../../../test/vectors/attestation-bundles.json", import.meta.url), "utf-8"));
const GITHUB_ROOT = JSON.stringify(VECTORS.roots.github);
const PUBLIC_GOOD_ROOT = JSON.stringify(VECTORS.roots["public-good"]);

describe("public_key of a key-based signer", () => {
  const key = newTestKey();

  it("reads one PEM block of an ECDSA P-256 key and names it by the digest of its encoding", async () => {
    expect((await parsePublicKey(`\n  ${key.pem}\n`)).id).toBe(key.id);
  });

  it("refuses text beside the block, a second block, another type, a header, another algorithm or curve, and a body that does not decode", async () => {
    const body = key.pem.trim().split("\n").slice(1, -1).join("\n");
    const rsa = generateKeyPairSync("rsa", { modulusLength: 2048 }).publicKey.export({ type: "spki", format: "pem" }) as string;
    const p384 = generateKeyPairSync("ec", { namedCurve: "secp384r1" }).publicKey.export({ type: "spki", format: "pem" }) as string;
    const cases = [
      "x" + key.pem,
      key.pem + "trailing",
      key.pem + key.pem,
      `-----BEGIN EC PUBLIC KEY-----\n${body}\n-----END EC PUBLIC KEY-----\n`,
      `-----BEGIN PUBLIC KEY-----\nProc-Type: 4\n${body}\n-----END PUBLIC KEY-----\n`,
      `-----BEGIN PUBLIC KEY-----\n!!!!\n-----END PUBLIC KEY-----\n`,
      `-----BEGIN PUBLIC KEY-----\nAAAA\n-----END PUBLIC KEY-----\n`,
      rsa,
      p384,
    ];
    for (const c of cases) await expect(parsePublicKey(c)).rejects.toThrow();
  });
});

describe("trusted root files", () => {
  it("loads a root and lists its logs, and refuses one root per line, another media type, and an authority that begins with a CA", async () => {
    const root = await parseTrustedRoot(enc(PUBLIC_GOOD_ROOT));
    expect([root.listsTransparencyLog, root.listsCertificateTransparency]).toEqual([true, true]);
    const github = await parseTrustedRoot(enc(GITHUB_ROOT));
    expect(github.listsTransparencyLog).toBe(false);
    await expect(parseTrustedRoot(enc(`${GITHUB_ROOT}\n${PUBLIC_GOOD_ROOT}\n`))).rejects.toThrow(/one per line/);
    await expect(parseTrustedRoot(enc("{"))).rejects.toThrow(/not one JSON object/);
    await expect(parseTrustedRoot(enc("[]"))).rejects.toThrow(/not a JSON object/);
    await expect(parseTrustedRoot(enc(JSON.stringify({ ...VECTORS.roots.github, mediaType: "x" })))).rejects.toThrow(/media type/);
    const ca = VECTORS.roots.github.certificateAuthorities[0].certChain.certificates;
    const caFirst = { ...VECTORS.roots.github, timestampAuthorities: [{ certChain: { certificates: [ca[ca.length - 1]] } }] };
    await expect(parseTrustedRoot(enc(JSON.stringify(caFirst)))).rejects.toThrow(/CA certificate/);
    const empty = { ...VECTORS.roots.github, timestampAuthorities: [{ certChain: { certificates: [] } }] };
    await expect(parseTrustedRoot(enc(JSON.stringify(empty)))).rejects.toThrow(/no certificate/);
    const garbled = { ...VECTORS.roots.github, timestampAuthorities: [{ certChain: { certificates: [{ rawBytes: "AAAA" }] } }] };
    await expect(parseTrustedRoot(enc(JSON.stringify(garbled)))).rejects.toThrow(/does not parse/);
    await expect(parseTrustedRoot(enc(JSON.stringify({ ...VECTORS.roots.github, tlogs: [{}] })))).rejects.toThrow(/log ID/);
    const badTime = { ...VECTORS.roots["public-good"] };
    badTime.tlogs = [{ ...badTime.tlogs[0], publicKey: { ...badTime.tlogs[0].publicKey, validFor: { start: "soon" } } }];
    await expect(parseTrustedRoot(enc(JSON.stringify(badTime)))).rejects.toThrow(/not a time/);
    await expect(loadTrustedRootFile("/nonexistent/root.json")).rejects.toThrow(/read trusted root/);
  });

  it("embeds the public-good root of pkg/sign/embedded, byte for byte", async () => {
    const goRoot = readFileSync(new URL("../../../../pkg/sign/embedded/public-good.trusted_root.json", import.meta.url), "utf-8");
    const committed = readFileSync(new URL("./public_good_root.ts", import.meta.url), "utf-8");
    expect(generateRoot(goRoot)).toBe(committed);
    expect((await embeddedPublicGoodRoot()).listsTransparencyLog).toBe(true);
  });
});

describe("policy file rules", () => {
  const key = newTestKey();
  const sig = { issuer: "https://accounts.acme.com", identity: "alice@acme.com" };
  const doc = (rules: unknown[], extra: Record<string, unknown> = {}) => enc(JSON.stringify({ version: 1, rules, ...extra }));
  const rule = (signer: Record<string, unknown>, mode = "require") => [{ ids: ["**"], mode, requirements: [{ signers: [signer] }] }];

  it("refuses each malformed file with config.attestation_policy_unavailable", async () => {
    const bad: Uint8Array[] = [
      new Uint8Array([0xff]),
      enc("\uFEFF{}"),
      enc("{"),
      enc('{"version":1,"version":1,"rules":[]}'),
      enc('{"version":1.0,"rules":[]}'),
      enc('{"version":1}'),
      enc('{"version":1,"rules":{}}'),
      enc('{"version":1,"rules":[],"x":1}'),
      doc([{ mode: "none" }]),
      doc([{ ids: [] }]),
      doc([{ ids: [1] }]),
      doc([{ ids: ["a/b*"] }]),
      doc([{ ids: ["a//b"] }]),
      doc([{ ids: ["a/.hidden"] }]),
      doc([{ ids: [""] }]),
      doc([{ ids: ["**"], mode: "strict" }]),
      doc([{ ids: ["**"], mode: "require" }]),
      doc([{ ids: ["**"], mode: "require", requirements: [{}] }]),
      doc([{ ids: ["**"], mode: "require", requirements: [{ signers: [] }] }]),
      doc([{ ids: ["**"], mode: "require", requirements: [{ signers: [sig], optional: "yes" }] }]),
      doc(rule({ issuer: "x" })),
      doc(rule({ identity: "y" })),
      doc(rule({ ...sig, identity: "https://github.com/acme/w.yml@refs/heads/main" })),
      doc(rule({ ...sig, source_repository_id: "1" })),
      doc(rule({ ...sig, any_source: true, source_repository_id: "1", source_repository_ref: "r" })),
      doc(rule({ ...sig, any_ref: true, source_repository_ref: "r" })),
      doc(rule({ ...sig, instance: "absent" })),
      doc(rule({ ...sig, any_source: "yes" })),
      doc(rule({ public_key: key.pem, issuer: "x" })),
      doc(rule({ public_key: key.pem, instance: "github" })),
      doc(rule({ public_key: "not a key" })),
      doc([], { instances: [{ name: "public-good", trusted_root_file: "r.json" }] }),
      doc([], { instances: [{ name: "Bad Name", trusted_root_file: "r.json" }] }),
      doc([], { instances: [{ name: "github", trusted_root_file: "r.json", transparency_log: "required" }] }),
      doc([], { instances: [{ name: "private", trusted_root_file: "r.json" }] }),
      doc([], { instances: [{ name: "private", trusted_root_file: "r.json", transparency_log: "maybe" }] }),
      doc([], { instances: [{ name: "private", trusted_root_file: " " , transparency_log: "none" }] }),
      doc([], { instances: [{ name: "private", trusted_root_file: "r", transparency_log: "none" }, { name: "private", trusted_root_file: "r", transparency_log: "none" }] }),
    ];
    for (const text of bad) {
      await expect(parsePolicyDocument(text)).rejects.toMatchObject({ code: "config.attestation_policy_unavailable" });
    }
  });

  it("refuses an instance that requires a log its root does not list, and a public-good root that does not load", async () => {
    const parsed = await parsePolicyDocument(
      doc(rule({ ...sig, instance: "private" }), { instances: [{ name: "private", trusted_root_file: "r.json", transparency_log: "required" }] }),
    );
    const github = async () => parseTrustedRoot(enc(GITHUB_ROOT));
    await expect(newPolicyFile("p", parsed, github, github)).rejects.toThrow(/requires a transparency log/);
    const ct = await parsePolicyDocument(
      doc(rule({ ...sig, instance: "private" }), {
        instances: [{ name: "private", trusted_root_file: "r.json", transparency_log: "none", certificate_transparency: "required" }],
      }),
    );
    await expect(newPolicyFile("p", ct, github, github)).rejects.toThrow(/certificate transparency/);
    const pg = await parsePolicyDocument(doc(rule(sig)));
    await expect(newPolicyFile("p", pg, github, async () => Promise.reject(new Error("offline")))).rejects.toThrow(/public-good root/);
    const failing = await parsePolicyDocument(doc([], { instances: [{ name: "github", trusted_root_file: "r.json" }] }));
    await expect(newPolicyFile("p", failing, async () => Promise.reject(new Error("gone")), github)).rejects.toThrow(/gone/);
  });
});

describe("policy sources of the SDK", () => {
  let home: string;
  let work: string;
  beforeEach(async () => {
    home = await mkdtemp(join(tmpdir(), "podium-h-"));
    work = await mkdtemp(join(tmpdir(), "podium-w-"));
    await mkdir(join(home, ".podium"));
    await mkdir(join(work, ".podium"));
  });
  afterEach(async () => {
    vi.restoreAllMocks();
    await rm(home, { recursive: true, force: true });
    await rm(work, { recursive: true, force: true });
  });

  it("reads the defaults.attestation block of the block form and skips the rest of the file", () => {
    const text = [
      "# comment",
      "---",
      "defaults:",
      "  registry: http://r",
      "  attestation:",
      "    policy: require  # strict",
      '    policy_file: "p.json"',
      "    layer_roots:",
      "      team: sub",
      "  harness: none",
      "profiles:",
      "  p:",
      "    include: [\"finance/**\", a]",
      "    exclude:",
      "      - b",
      "targets:",
      "  - id: t",
      "    harness: none",
    ].join("\n");
    expect(readAttestationBlock(text, "u", true)).toEqual({ policy: "require", policy_file: "p.json", layer_roots: { team: "sub" } });
    expect(readAttestationBlock("", "u", true)).toBeUndefined();
    expect(readAttestationBlock("defaults:\n  registry: x\n", "u", true)).toBeUndefined();
    expect(readAttestationBlock("defaults:\n  attestation:\n", "u", true)).toBeUndefined();
  });
  it("combines the user file, the workspace files, the environment, and the arguments", async () => {
    const key = newTestKey();
    const policy = JSON.stringify({ version: 1, rules: [{ ids: ["team/**"], mode: "warn", requirements: [{ signers: [{ public_key: key.pem }] }] }] });
    await writeFile(join(home, "user.json"), policy);
    await writeFile(join(work, ".podium", "repo.json"), policy);
    await writeFile(join(home, ".podium", "sync.yaml"), "defaults:\n  attestation:\n    policy_file: ../user.json\n    trusted_root_file: root.json\n    overlay: allow\n");
    await writeFile(join(work, ".podium", "sync.yaml"), "defaults:\n  attestation:\n    policy: warn\n    policy_file: repo.json\n    overlay: allow\n");
    const warnings: string[] = [];
    vi.spyOn(process, "emitWarning").mockImplementation((w) => void warnings.push(String(w)));
    const s = await resolveAttestation({ attestationPolicy: "none" }, { PODIUM_ATTESTATION_POLICY: "none" }, work, home);
    expect(s.overlay).toBe("allow");
    expect(warnings.some((w) => w.includes("defaults.attestation.overlay"))).toBe(true);
    const r = s.policy.resolve("team/x");
    expect([r.mode, r.userMode, r.matches.map((m) => m.class)]).toEqual(["warn", "warn", ["repository", "user"]]);
  });

  // Spec: §4.7.11 (Keys), §7.5 (Author attestation), §13.12 — an empty value
  // of the block is never unset, in the user's file and in a workspace file of
  // the working directory alike, while an empty or blank
  // PODIUM_ATTESTATION_POLICY and PODIUM_ATTESTATION_POLICY_FILE count as unset.
  it("refuses an empty block value and reads an empty or blank environment value as unset", async () => {
    for (const key of ["policy", "policy_file", "trusted_root_file", "root_max_age", "overlay"]) {
      const text = `defaults:\n  attestation:\n    ${key}: ""\n`;
      for (const file of [join(home, ".podium", "sync.yaml"), join(work, ".podium", "sync.yaml")]) {
        await writeFile(file, text);
        await expect(resolveAttestation({}, {}, work, home), `${key} in ${file}`).rejects.toMatchObject({
          code: "config.attestation_policy_unavailable",
        });
        await rm(file);
      }
    }
    for (const blank of ["", "  "]) {
      const s = await resolveAttestation({}, { PODIUM_ATTESTATION_POLICY: blank, PODIUM_ATTESTATION_POLICY_FILE: blank }, work, home);
      expect(s.policy.resolve("x").mode).toBe("none");
    }
  });

  // Spec: §4.7.11 (Keys), §13.12 — a root_max_age, or PODIUM_SIGSTORE_ROOT_MAX_AGE,
  // outside the range of a Go duration is no Go duration.
  it("refuses a root maximum age beyond the range of a Go duration", async () => {
    await writeFile(join(home, ".podium", "sync.yaml"), "defaults:\n  attestation:\n    root_max_age: 3000000h\n");
    await expect(resolveAttestation({}, {}, work, home)).rejects.toMatchObject({ code: "config.attestation_policy_unavailable" });
    await rm(join(home, ".podium", "sync.yaml"));
    await expect(resolveAttestation({}, { PODIUM_SIGSTORE_ROOT_MAX_AGE: "3000000h" }, work, home)).rejects.toMatchObject({
      code: "config.attestation_policy_unavailable",
    });
  });

  it("refuses a bad mode or overlay value, and a named file in a runtime with no filesystem", async () => {
    await expect(resolveAttestation({}, { PODIUM_ATTESTATION_POLICY: "strict" }, work, home)).rejects.toMatchObject({
      code: "config.attestation_policy_unavailable",
    });
    await writeFile(join(home, ".podium", "sync.yaml"), "defaults:\n  attestation:\n    overlay: maybe\n");
    await expect(resolveAttestation({}, {}, work, home)).rejects.toThrow(/allow or deny/);
    vi.doMock("node:fs/promises", () => {
      throw new Error("no filesystem");
    });
    try {
      const s = await resolveAttestation({ attestationPolicy: "warn" }, { PODIUM_ATTESTATION_POLICY: "require" }, work, home);
      expect(s.policy.resolve("a").mode).toBe("require");
      await expect(resolveAttestation({ attestationPolicyFile: "p.json" }, {}, work, home)).rejects.toThrow(/no filesystem/);
    } finally {
      vi.doUnmock("node:fs/promises");
    }
  });

  it("verifies public-good under PODIUM_ATTESTATION_TRUSTED_ROOT_FILE, then the user's trusted_root_file", async () => {
    const pg = JSON.stringify({ version: 1, rules: [{ ids: ["**"], mode: "warn", requirements: [{ signers: [{ issuer: "i", identity: "a@b.c" }] }] }] });
    await writeFile(join(home, "pg.json"), pg);
    await writeFile(join(home, "root.json"), PUBLIC_GOOD_ROOT);
    await writeFile(join(home, ".podium", "sync.yaml"), "defaults:\n  attestation:\n    policy_file: ../pg.json\n    trusted_root_file: ../absent.json\n");
    await expect(resolveAttestation({}, {}, work, home)).rejects.toThrow(/public-good root/);
    const s = await resolveAttestation({}, { PODIUM_ATTESTATION_TRUSTED_ROOT_FILE: join(home, "root.json") }, work, home);
    expect(s.policy.aboveNone()).toBe(true);
  });

  it("reads PODIUM_ATTESTATION_FETCH_TIMEOUT as a duration above zero", () => {
    expect(readFetchTimeout({})).toBe(30_000);
    expect(readFetchTimeout({ PODIUM_ATTESTATION_FETCH_TIMEOUT: " 5s " })).toBe(5_000);
    for (const bad of ["0", "-1s", "soon"]) {
      expect(() => readFetchTimeout({ PODIUM_ATTESTATION_FETCH_TIMEOUT: bad })).toThrow(/config.attestation_policy_unavailable/);
    }
  });

  it("reads PODIUM_ATTESTATION_MAX_BYTES as decimal digits from 1 to 1 GiB", () => {
    expect(readMaxBundleBytes({})).toBe(1 << 20);
    expect(readMaxBundleBytes({ PODIUM_ATTESTATION_MAX_BYTES: " 2048 " })).toBe(2048);
    for (const bad of ["0", "-1", "1e3", String(2 ** 31)]) {
      expect(() => readMaxBundleBytes({ PODIUM_ATTESTATION_MAX_BYTES: bad })).toThrow(/config.invalid/);
    }
  });
});

describe("deep nesting in a policy file", () => {
  for (const depth of [20_000, 100_000]) {
    it(`refuses ${depth} levels with config.attestation_policy_unavailable`, async () => {
      await expect(parsePolicyDocument(enc(`{"version":1,"rules":${"[".repeat(depth)}${"]".repeat(depth)}}`))).rejects.toMatchObject({
        code: "config.attestation_policy_unavailable",
      });
    });
  }

  it("ignores an ancestor workspace whose sync.yaml or policy file nests too deep, and refuses the working directory's own", async () => {
    const ws = await mkdtemp(join(tmpdir(), "podium-deep-"));
    try {
      await mkdir(join(ws, ".podium"), { recursive: true });
      await mkdir(join(ws, "sub"), { recursive: true });
      vi.spyOn(process, "emitWarning").mockImplementation(() => undefined);
      await writeFile(join(ws, ".podium", "sync.yaml"), `defaults:\n  attestation: ${"[".repeat(20_000)}\n`);
      expect((await resolveAttestation({}, {}, join(ws, "sub"), undefined)).policy.aboveNone()).toBe(false);
      await expect(resolveAttestation({}, {}, ws, undefined)).rejects.toMatchObject({ code: "config.attestation_policy_unavailable" });
      await writeFile(join(ws, ".podium", "deep.json"), `{"version":1,"rules":${"[".repeat(100_000)}}`);
      await writeFile(join(ws, ".podium", "sync.yaml"), "defaults:\n  attestation:\n    policy_file: deep.json\n");
      expect((await resolveAttestation({}, {}, join(ws, "sub"), undefined)).policy.aboveNone()).toBe(false);
      await expect(resolveAttestation({}, {}, ws, undefined)).rejects.toMatchObject({ code: "config.attestation_policy_unavailable" });
    } finally {
      await rm(ws, { recursive: true, force: true });
    }
  });
});
