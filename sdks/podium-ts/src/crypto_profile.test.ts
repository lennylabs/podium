// The §13.12 cryptography profile in the TypeScript SDK (§7.6.3): the
// settings, the construction refusals, the client's own transport and its
// redirect rules, the environment-proxy rule, and the signature, pin, and
// attestation rules.
//
// Spec: §7.6.3 (Cryptography profile in the SDKs), §13.12

import { createHash, generateKeyPairSync, sign } from "node:crypto";
import { createServer as createHttpServer, type IncomingMessage, type Server, type ServerResponse } from "node:http";
import http from "node:http";
import https from "node:https";
import { mkdtempSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import type { AddressInfo } from "node:net";
import { afterAll, afterEach, beforeAll, describe, expect, it, vi } from "vitest";

import { Checker, type BundleSource } from "./attest/check.js";
import { BundleNotFound } from "./attest/check.js";
import { newPolicyFile, parsePolicyDocument, Policy } from "./attest/policy.js";
import { packageDigestCandidates, type CheckedRecord } from "./attest/record.js";
import { parseTrustedRoot } from "./attest/roots.js";
import { keySignedBundle, newTestKey, statementOf } from "./attest/test_bundles.js";
import { checkEnvProxy, checkPin, envProxyOn, fromEnv, profileFetch, Settings } from "./crypto_profile.js";
import { applyProfile, checkDelivery, parseLoadResponse } from "./delivery.js";
import { Client, RegistryError } from "./index.js";
import { isolateVerification, served, VECTOR_KEY, VECTOR_PUBLIC_KEY } from "./test_support.js";

const iso = isolateVerification();

// A test-only certificate and key for 127.0.0.1, ECDSA P-384, valid until
// 2126, which the suite trusts through the global agent of node:https.
const CERT = `-----BEGIN CERTIFICATE-----
MIIBzTCCAVOgAwIBAgIUVzxEEwI/bo2EOHxM2iI/keYxreAwCgYIKoZIzj0EAwMw
FDESMBAGA1UEAwwJMTI3LjAuMC4xMCAXDTI2MTIwOTA2Mjk1N1oYDzIxMjYxMTE1
MDYyOTU3WjAUMRIwEAYDVQQDDAkxMjcuMC4wLjEwdjAQBgcqhkjOPQIBBgUrgQQA
IgNiAATp2iFvfquAYbkJI0q4DE9n2s23IHlMpxtkckxCCy0Ms70wQtMaNF89CQJ0
2MWOb/naK2hKpim6zizujpAxkHhwUxyUU1R/Q8sJ1hrrAtwMRGlaBDW2uzO92F7C
AoYqlxujZDBiMB0GA1UdDgQWBBRcWWU9gP1dWAvKAHNUPUwol08QrTAfBgNVHSME
GDAWgBRcWWU9gP1dWAvKAHNUPUwol08QrTAPBgNVHRMBAf8EBTADAQH/MA8GA1Ud
EQQIMAaHBH8AAAEwCgYIKoZIzj0EAwMDaAAwZQIxALBj3VSpc+neg2/HblNBbnFX
5W8bxSlNc8Fm0LOyLKO3kH8se7HyzuYzY7tR3Q6XfQIwAt8ZcuGeUC4jpkw+VFcC
MtlTOiZ5aqbwzLxjMuXewr+gUxUSA+YSvKdKNVh8iRwk
-----END CERTIFICATE-----`;
const KEY = `-----BEGIN PRIVATE KEY-----
MIG2AgEAMBAGByqGSM49AgEGBSuBBAAiBIGeMIGbAgEBBDDi6YgaI6aFuAqdC2lx
BY1O8mbU2S4vJSYcz/kISeP2s6ktaeHMZmlRIEQkaGvTX3ehZANiAATp2iFvfquA
YbkJI0q4DE9n2s23IHlMpxtkckxCCy0Ms70wQtMaNF89CQJ02MWOb/naK2hKpim6
zizujpAxkHhwUxyUU1R/Q8sJ1hrrAtwMRGlaBDW2uzO92F7CAoYqlxs=
-----END PRIVATE KEY-----`;

const CNSA2 = { PODIUM_CRYPTO_PROFILE: "cnsa2" };

function profile(entries = ""): void {
  process.env.PODIUM_CRYPTO_PROFILE = "cnsa2";
  process.env.PODIUM_CRYPTO_EXCEPTIONS = entries;
}

afterEach(() => {
  delete process.env.PODIUM_CRYPTO_PROFILE;
  delete process.env.PODIUM_CRYPTO_EXCEPTIONS;
});

function settings(entries = ""): Settings {
  return fromEnv({ ...CNSA2, PODIUM_CRYPTO_EXCEPTIONS: entries });
}

async function refusal(p: Promise<unknown> | (() => unknown)): Promise<[string, Record<string, unknown>, string]> {
  try {
    await (typeof p === "function" ? p() : p);
  } catch (e) {
    if (e instanceof RegistryError) return [e.code, e.details, e.message];
    throw e;
  }
  return ["", {}, ""];
}

// ---------------------------------------------------------------------------
// Local servers.
// ---------------------------------------------------------------------------

interface Seen {
  method: string;
  path: string;
  headers: IncomingMessage["headers"];
  body: string;
}

interface Hop {
  server: Server;
  base: string;
  routes: Map<string, [number, Record<string, string>]>;
  seen: Seen[];
}

const servers: Server[] = [];

function handler(hop: Omit<Hop, "server" | "base">) {
  return (req: IncomingMessage, res: ServerResponse) => {
    let body = "";
    req.on("data", (c) => (body += c));
    req.on("end", () => {
      hop.seen.push({ method: req.method ?? "", path: req.url ?? "", headers: req.headers, body });
      const [status, headers] = hop.routes.get(req.url ?? "") ?? [200, {}];
      res.writeHead(status, { ...headers, "content-type": "application/json" });
      res.end(JSON.stringify({ ok: true }));
    });
  };
}

async function serve(tls = false): Promise<Hop> {
  const state = { routes: new Map<string, [number, Record<string, string>]>(), seen: [] as Seen[] };
  const server = tls ? https.createServer({ cert: CERT, key: KEY }, handler(state)) : createHttpServer(handler(state));
  await new Promise<void>((r) => server.listen(0, "127.0.0.1", r));
  servers.push(server);
  const port = (server.address() as AddressInfo).port;
  return { server, base: `${tls ? "https" : "http"}://127.0.0.1:${port}`, ...state };
}

beforeAll(() => {
  (https.globalAgent.options as { ca?: string }).ca = CERT;
});

afterAll(async () => {
  await Promise.all(servers.map((s) => new Promise((r) => s.close(r))));
});

// ---------------------------------------------------------------------------
// Settings and construction.
// ---------------------------------------------------------------------------

describe("settings (§7.6.3, §13.12)", () => {
  // Spec: §7.6.3, §13.12 — an empty, white-space, or unknown profile is
  // refused with config.invalid; the SDK ignores an unknown name and a name
  // outside its surfaces, refuses registry-client:cnsa1, and accepts
  // attestation:cnsa1.
  it("reads the profile and the entries of its surfaces", async () => {
    for (const value of ["", " ", "CNSA2"]) {
      const [code, , message] = await refusal(() => fromEnv({ PODIUM_CRYPTO_PROFILE: value }));
      expect([code, message.includes("PODIUM_CRYPTO_PROFILE")]).toEqual(["config.invalid", true]);
    }
    expect(fromEnv({}).cnsa2).toBe(false);
    const s = settings(" webhooks, , bogus:cnsa1, attestation:cnsa1 ,identity");
    expect([...s.levels]).toEqual([
      ["attestation", "cnsa1"],
      ["identity", "bare"],
    ]);
    expect([s.strict("registry-client"), s.strict("identity"), s.strict("attestation")]).toEqual([true, false, true]);
    for (const [entry, want] of [
      ["registry-client:cnsa1", "no CNSA 1.0 transport"],
      ["sigstore:cnsa1", "no CNSA 1.0 transport"],
      ["content-pin:cnsa1", "takes no cnsa1 level"],
      ["attestation:cnsa2", "the only level is cnsa1"],
      ["signing,signing", "twice"],
    ]) {
      const [code, , message] = await refusal(() => settings(entry));
      expect([code, message.includes(want)], entry).toEqual(["config.invalid", true]);
    }
    expect(s.admits("attestation", 1)).toBe(true);
    expect(s.admits("attestation", 0)).toBe(false);
    expect(fromEnv({ PODIUM_CRYPTO_EXCEPTIONS: "signing" }).admits("attestation", 0)).toBe(true);
  });

  // Spec: §13.12 — space, tab, line feed, vertical tab, form feed, and
  // carriage return around an entry are trimmed and no other character is,
  // so an entry with U+001F, a BOM, or U+00A0 around it names no surface,
  // which the SDK ignores.
  it("trims the ASCII white space of an entry alone", () => {
    expect([...settings(" \t\n\vsigning\f\r, identity ").levels]).toEqual([
      ["signing", "bare"],
      ["identity", "bare"],
    ]);
    for (const entry of ["\x1fsigning", "\ufeffsigning", "signing\u00a0", "\u0085signing"]) {
      expect([...settings(entry).levels], JSON.stringify(entry)).toEqual([]);
    }
  });

  // Spec: §7.6.3 (TLS, Caller-supplied fetch functions) — construction with
  // an https registry URL is refused without registry-client and succeeds
  // with it and with an http URL; a fetcher is refused unless every surface
  // it serves has an entry.
  it("refuses an https registry and a caller-supplied fetcher", async () => {
    profile();
    expect((await refusal(() => new Client({ registry: "https://podium.acme.com" }))).slice(0, 2)).toEqual([
      "config.crypto_profile_violation",
      { surfaces: ["registry-client"] },
    ]);
    new Client({ registry: "http://127.0.0.1:1" });
    expect((await refusal(() => new Client({ registry: "http://127.0.0.1:1", fetcher: fetch })))[1]).toEqual({ surfaces: ["registry-client"] });
    profile("registry-client,identity");
    expect((await refusal(() => new Client({ registry: "https://podium.acme.com", fetcher: fetch })))[1]).toEqual({ surfaces: ["objectstore"] });
    profile("registry-client,identity,objectstore");
    new Client({ registry: "https://podium.acme.com", fetcher: fetch });
    process.env.PODIUM_CRYPTO_PROFILE = "";
    expect((await refusal(() => new Client({ registry: "http://127.0.0.1:1" })))[0]).toBe("config.invalid");
  });

  // Spec: §7.6.3 (Node's environment proxy) — the mode counts as on when
  // NODE_USE_ENV_PROXY holds a value other than empty and 0, or the text
  // --use-env-proxy appears anywhere in an element of process.execArgv or in
  // NODE_OPTIONS after each _ is replaced with -, with a value, with quotes, or
  // with underscores included, and while it is on
  // construction is refused when a proxy variable names an https:// proxy.
  it("detects the environment-proxy mode and refuses an https:// proxy", async () => {
    for (const value of ["1", "true", "yes", " "]) expect(envProxyOn({ NODE_USE_ENV_PROXY: value }, []), value).toBe(true);
    for (const value of ["", "0", undefined]) expect(envProxyOn({ NODE_USE_ENV_PROXY: value }, []), String(value)).toBe(false);
    expect(envProxyOn({}, [])).toBe(false);
    expect(envProxyOn({}, ["--use-env-proxy"])).toBe(true);
    expect(envProxyOn({}, ["--use-env-proxy=true"])).toBe(true);
    expect(envProxyOn({}, ["--max-old-space-size=64"])).toBe(false);
    expect(envProxyOn({ NODE_OPTIONS: "--max-old-space-size=64 --use-env-proxy" }, [])).toBe(true);
    expect(envProxyOn({ NODE_OPTIONS: "--use-env-proxy=true" }, [])).toBe(true);
    // Node treats _ and - in option names alike.
    expect(envProxyOn({ NODE_OPTIONS: "--use_env_proxy" }, [])).toBe(true);
    expect(envProxyOn({ NODE_OPTIONS: "--use-env_proxy=1" }, [])).toBe(true);
    expect(envProxyOn({}, ["--use_env_proxy"])).toBe(true);
    expect(envProxyOn({}, ["--use_env_proxy=true"])).toBe(true);
    expect(envProxyOn({ NODE_OPTIONS: '"--use-env-proxy"' }, [])).toBe(true);
    expect(envProxyOn({ NODE_OPTIONS: "--max-old-space-size=64" }, [])).toBe(false);
    for (const name of ["https_proxy", "HTTPS_PROXY", "http_proxy", "HTTP_PROXY"]) {
      const env = { NODE_USE_ENV_PROXY: "1", [name]: "HTTPS://proxy.acme.com:3128" };
      expect((await refusal(() => checkEnvProxy(settings(), env, [])))[0], name).toBe("config.crypto_profile_violation");
      checkEnvProxy(settings(), { [name]: "https://proxy.acme.com:3128" }, []);
      checkEnvProxy(fromEnv({}), env, []);
    }
    checkEnvProxy(settings(), { NODE_USE_ENV_PROXY: "1", HTTPS_PROXY: "http://proxy.acme.com:3128" }, []);
    profile();
    process.env.NODE_USE_ENV_PROXY = "1";
    process.env.https_proxy = "https://proxy.acme.com:3128";
    try {
      expect((await refusal(() => new Client({ registry: "http://127.0.0.1:1" })))[0]).toBe("config.crypto_profile_violation");
    } finally {
      delete process.env.NODE_USE_ENV_PROXY;
      delete process.env.https_proxy;
    }
  });
});

// ---------------------------------------------------------------------------
// The client's own transport.
// ---------------------------------------------------------------------------

describe("transport and redirects (§7.6.3)", () => {
  const go = (s: Settings, url: string, init?: RequestInit) => profileFetch(s, "registry-client")(url, init);

  // Spec: §7.6.3 (Redirects) — the 303 rewrite, the 301 and 302 rewrites of a
  // POST, and the method and body of a 307 and a 308 on the same origin.
  it("rewrites methods as the Fetch standard does", async () => {
    const a = await serve();
    for (const c of [301, 302, 303, 307, 308]) a.routes.set(`/${c}`, [c, { location: "/to" }]);
    for (const [c, method, body] of [
      [303, "GET", ""],
      [301, "GET", ""],
      [302, "GET", ""],
      [307, "POST", "body"],
      [308, "POST", "body"],
    ] as const) {
      const resp = await go(settings(), `${a.base}/${c}`, { method: "POST", body: "body", headers: { "content-type": "text/plain" } });
      expect(resp.status).toBe(200);
      const last = a.seen.at(-1)!;
      expect([last.path, last.method, last.body, "content-type" in last.headers], String(c)).toEqual(["/to", method, body, body !== ""]);
    }
    await go(settings(), `${a.base}/303`, { method: "PUT", body: "x" });
    expect(a.seen.at(-1)!.method).toBe("GET");
    await go(settings(), `${a.base}/301`, { method: "PUT", body: "x" });
    expect(a.seen.at(-1)!.method).toBe("PUT");
    expect(await (await go(settings(), `${a.base}/plain`)).json()).toEqual({ ok: true });
  });

  // Spec: §7.6.3 (Redirects) — credentials and cookies are dropped on a
  // change of origin and kept on the same origin; a cross-origin 307 or 308
  // of a request with a body is refused; the chain stops after 20 redirects.
  it("applies the origin rules and the chain bound", async () => {
    const a = await serve();
    const b = await serve();
    a.routes.set("/same", [302, { location: "/to" }]);
    a.routes.set("/away", [302, { location: `${b.base}/to` }]);
    const creds = { authorization: "Bearer t", cookie: "c=1" };
    await go(settings(), `${a.base}/same`, { headers: creds });
    expect([a.seen.at(-1)!.headers.authorization, a.seen.at(-1)!.headers.cookie]).toEqual(["Bearer t", "c=1"]);
    await go(settings(), `${a.base}/away`, { headers: creds });
    expect([b.seen.at(-1)!.headers.authorization, b.seen.at(-1)!.headers.cookie]).toEqual([undefined, undefined]);
    for (const c of [307, 308]) {
      a.routes.set(`/body${c}`, [c, { location: `${b.base}/to` }]);
      expect((await refusal(go(settings(), `${a.base}/body${c}`, { method: "POST", body: "device_code=x" }))).slice(0, 2)).toEqual([
        "materialize.crypto_profile_violation",
        { surface: "registry-client" },
      ]);
    }
    a.routes.set("/get307", [307, { location: `${b.base}/to` }]);
    expect((await go(settings(), `${a.base}/get307`)).status).toBe(200);
    for (let i = 0; i < 25; i++) a.routes.set(`/loop${i}`, [302, { location: `/loop${i + 1}` }]);
    a.routes.set("/loop21", [200, {}]);
    const [code, , message] = await refusal(go(settings(), `${a.base}/loop0`));
    expect([code, message.includes("20 redirects")]).toEqual(["materialize.crypto_profile_violation", true]);
    a.routes.set("/loop20", [200, {}]);
    expect((await go(settings(), `${a.base}/loop0`)).status).toBe(200);
  });

  // Spec: §7.6.3 (Redirects, TLS) — an https redirect target of an http
  // request is refused without an entry; with registry-client it is followed
  // and credentials are dropped on the change of scheme; a redirect from
  // https to http is refused.
  it("applies the scheme rules", async () => {
    const plain = await serve();
    const secure = await serve(true);
    plain.routes.set("/up", [302, { location: `${secure.base}/to` }]);
    expect((await refusal(go(settings(), `${plain.base}/up`)))[1]).toEqual({ surface: "registry-client" });
    await go(settings("registry-client"), `${plain.base}/up`, { headers: { authorization: "Bearer t" } });
    expect([secure.seen.at(-1)!.path, secure.seen.at(-1)!.headers.authorization]).toEqual(["/to", undefined]);
    secure.routes.set("/down", [302, { location: `${plain.base}/to` }]);
    const [code, , message] = await refusal(go(settings("registry-client"), `${secure.base}/down`));
    expect([code, message.includes("redirect from https")]).toEqual(["materialize.crypto_profile_violation", true]);
  });

  // Spec: §7.6.3 (TLS) — an https URL, and a request through an https://
  // proxy under the environment-proxy mode, are refused before the request.
  it("refuses an https URL and an https:// proxy", async () => {
    expect((await refusal(go(settings(), "https://podium.acme.com/x")))[1]).toEqual({ surface: "registry-client" });
    const env = { NODE_USE_ENV_PROXY: "1", http_proxy: "https://proxy.acme.com:3128" };
    const [code, , message] = await refusal(() => settings().checkURL("registry-client", "http://podium.acme.com/x", env, []));
    expect([code, message.includes("https:// proxy")]).toEqual(["materialize.crypto_profile_violation", true]);
    settings().checkURL("registry-client", "http://podium.acme.com/x", { http_proxy: "https://proxy.acme.com:3128" }, []);
    settings("registry-client").checkURL("registry-client", "https://podium.acme.com/x", env, []);
  });

  // Spec: §7.6.3 (Node's global agents) — a request on a surface without a
  // bare entry is refused before it is sent when the global agent of
  // node:http is not Node's own: an agent of another constructor, and Node's
  // agent with an own createConnection or addRequest. A bare entry skips the
  // check, and Node's own agent passes it.
  it("refuses a replaced global agent", async () => {
    const a = await serve();
    const original = http.globalAgent;
    class ProxyAgent extends http.Agent {}
    const patched = (name: string) => Object.assign(new http.Agent(), { [name]: () => undefined });
    try {
      for (const [name, agent] of [
        ["another constructor", new ProxyAgent()],
        ["own createConnection", patched("createConnection")],
        ["own addRequest", patched("addRequest")],
      ] as const) {
        http.globalAgent = agent;
        const before = a.seen.length;
        const [code, details, message] = await refusal(go(settings(), `${a.base}/agent`));
        expect([code, details, message.includes("global agent of node:http"), a.seen.length], name).toEqual([
          "materialize.crypto_profile_violation",
          { surface: "registry-client" },
          true,
          before,
        ]);
      }
      http.globalAgent = new ProxyAgent();
      expect((await go(settings("registry-client"), `${a.base}/agent`)).status).toBe(200);
    } finally {
      http.globalAgent = original;
    }
    expect((await go(settings(), `${a.base}/agent`)).status).toBe(200);
  });

  // Spec: §7.6.3 (Redirects) — under default the client keeps the global
  // fetch and its redirect handling, and under cnsa2 it does not call it.
  it("keeps the global fetch under default", async () => {
    const a = await serve();
    a.routes.set("/v1/load_domain", [200, {}]);
    const spy = vi.fn(fetch);
    vi.stubGlobal("fetch", spy);
    try {
      await new Client({ registry: a.base, cacheMode: "offline-first" }).loadDomain().catch(() => undefined);
      expect(spy).toHaveBeenCalled();
      spy.mockClear();
      profile();
      await new Client({ registry: a.base, cacheMode: "offline-first" }).loadDomain().catch(() => undefined);
      expect(spy).not.toHaveBeenCalled();
      expect(a.seen.some((s) => s.path.startsWith("/v1/load_domain"))).toBe(true);
    } finally {
      vi.unstubAllGlobals();
    }
  });

  // Spec: §13.12 (Surfaces), §7.6.3 — a manifest_body_url or presigned fetch
  // to the registry's origin is the registry-client surface and a fetch to
  // any other origin the objectstore surface, so a registry-client entry
  // admits a document the registry serves itself while objectstore stays
  // refused.
  it("routes a manifest_body_url fetch by origin", async () => {
    const a = await serve(true);
    const doc = new TextEncoder().encode("---\nname: big\n---\nBig body.\n");
    const reply = async (url: string) => served(
      { id: "team/x", type: "rule", version: "1.0.0", frontmatter: "", manifest_body: "", manifest_body_url: { presigned_url: url } },
      { fetched: { [url]: doc } },
    );
    let body = await reply(`${a.base}/objects/doc.md`);
    a.server.removeAllListeners("request");
    a.server.on("request", (req: IncomingMessage, res: ServerResponse) => {
      a.seen.push({ method: req.method ?? "", path: req.url ?? "", headers: req.headers, body: "" });
      if ((req.url ?? "").startsWith("/objects/")) {
        res.writeHead(200);
        res.end(Buffer.from(doc));
        return;
      }
      res.writeHead(200, { "content-type": "application/json" });
      res.end(JSON.stringify(body));
    });
    profile("registry-client");
    const art = await new Client({ registry: a.base }).loadArtifact("team/x");
    expect(art.manifest_body).toBe("Big body.\n");
    expect(a.seen.map((s) => s.path)).toContain("/objects/doc.md");
    const other = `https://localhost:${new URL(a.base).port}/objects/doc.md`;
    body = await reply(other);
    expect((await refusal(new Client({ registry: a.base }).loadArtifact("team/x"))).slice(0, 2)).toEqual([
      "materialize.crypto_profile_violation",
      { surface: "objectstore" },
    ]);
  });

  // Spec: §7.6.3 (TLS), §13.12 (Surfaces) — materialize() fetches a large
  // resource through the client's ownership, which carries the registry, so
  // a presigned URL on the registry's own origin goes to registry-client and
  // one on another origin to objectstore.
  it("routes a materialized large resource by origin", async () => {
    const a = await serve(true);
    const blob = new TextEncoder().encode("BIGDATA");
    const reply = async (url: string) => served(
      { id: "team/x", type: "rule", version: "1.0.0", frontmatter: "---\ntype: rule\nversion: 1.0.0\n---\n", manifest_body: "Body.\n",
        large_resources: { "data/big.bin": { presigned_url: url } } },
      { fetched: { [url]: blob } },
    );
    let body = await reply(`${a.base}/objects/big.bin`);
    a.server.removeAllListeners("request");
    a.server.on("request", (req: IncomingMessage, res: ServerResponse) => {
      a.seen.push({ method: req.method ?? "", path: req.url ?? "", headers: req.headers, body: "" });
      if ((req.url ?? "").startsWith("/objects/")) {
        res.writeHead(200);
        res.end(Buffer.from(blob));
        return;
      }
      res.writeHead(200, { "content-type": "application/json" });
      res.end(JSON.stringify(body));
    });
    profile("registry-client");
    const to = mkdtempSync(join(tmpdir(), "podium-route-"));
    const written = await (await new Client({ registry: a.base }).loadArtifact("team/x")).materialize(to);
    expect(written.some((p) => p.endsWith(join("data", "big.bin")))).toBe(true);
    expect(a.seen.map((s) => s.path)).toContain("/objects/big.bin");
    body = await reply(`https://localhost:${new URL(a.base).port}/objects/big.bin`);
    const art = await new Client({ registry: a.base }).loadArtifact("team/x");
    expect((await refusal(art.materialize(mkdtempSync(join(tmpdir(), "podium-route-"))))).slice(0, 2)).toEqual([
      "materialize.crypto_profile_violation",
      { surface: "objectstore" },
    ]);
  });

  // Spec: §7.6.3 (TLS) — a discovered https identity endpoint is refused with
  // the identity surface before the request.
  it("refuses a discovered https identity endpoint", async () => {
    const a = await serve();
    a.server.removeAllListeners("request");
    a.server.on("request", (_req: IncomingMessage, res: ServerResponse) => {
      res.writeHead(200, { "content-type": "application/json" });
      res.end(JSON.stringify({ device_authorization_endpoint: "https://idp.acme.com/device", token_endpoint: "https://idp.acme.com/token" }));
    });
    profile();
    expect((await refusal(new Client({ registry: a.base }).startLogin())).slice(0, 2)).toEqual([
      "materialize.crypto_profile_violation",
      { surface: "identity" },
    ]);
  });
});

// ---------------------------------------------------------------------------
// Signatures, pins, and attestation.
// ---------------------------------------------------------------------------

describe("signatures, pins, and attestation (§7.6.3)", () => {
  // Spec: §4.7.9, §7.6.3 — a client whose policy is above never refuses an
  // Ed25519 key of its set, and with signing it refuses nothing; a version 3
  // record is refused before the signature check.
  it("refuses an Ed25519 key set and a version 3 record", async () => {
    const v = { policy: "always" as const, keys: [Buffer.from(VECTOR_PUBLIC_KEY, "base64")] };
    expect((await refusal(applyProfile(v, settings()))).slice(0, 2)).toEqual(["config.crypto_profile_violation", { surfaces: ["signing"] }]);
    expect((await applyProfile(v, settings("signing"))).requireV4).toBeUndefined();
    expect(await applyProfile({ policy: "never", keys: [] }, settings())).toEqual({ policy: "never", keys: [] });
    const body = await served({ id: "team/x", type: "agent", version: "1.0.0", manifest_body: "b\n", frontmatter: "---\ntype: agent\n---\n" }, { signWith: VECTOR_KEY });
    const parsed = await parseLoadResponse(new TextEncoder().encode(JSON.stringify(body)));
    expect((await refusal(checkDelivery(parsed.served, { policy: "always", keys: [], requireV4: true }))).slice(0, 2)).toEqual([
      "materialize.crypto_profile_violation",
      { surface: "signing" },
    ]);
    profile();
    const a = await serve();
    expect((await refusal(new Client({ registry: a.base, verifySignatures: "always", verifyKeys: VECTOR_PUBLIC_KEY }).loadArtifact("team/x")))[0]).toBe(
      "config.crypto_profile_violation",
    );
    expect(a.seen).toEqual([]);
  });

  // Spec: §4.7.6, §7.6.3 — a sha256: content pin is refused before the
  // request unless content-pin has an entry, and a sha384: pin is sent.
  it("refuses a sha256: content pin", async () => {
    profile();
    const a = await serve();
    const pin = "sha256:" + "a".repeat(64);
    const client = new Client({ registry: a.base });
    expect((await refusal(client.loadArtifact("team/x", pin)))[1]).toEqual({ surface: "content-pin" });
    expect((await refusal(client.loadArtifacts(["team/x"], { versionPins: { "team/x": pin } })))[1]).toEqual({ surface: "content-pin" });
    expect(a.seen).toEqual([]);
    await client.loadArtifact("team/x", "sha384:" + "b".repeat(96)).catch(() => undefined);
    expect(a.seen.length).toBeGreaterThan(0);
    checkPin(settings("content-pin"), pin);
    checkPin(settings(), "sha256:zz");
  });

  // Spec: §4.7.11 (Cryptography profile), §7.6.3 — a policy source that names
  // a signer the profile refuses fails the client where it loads its policy.
  it("refuses a policy signer", async () => {
    const key = newTestKey();
    const path = join(iso.cwd, "policy.json");
    writeFileSync(path, JSON.stringify({ version: 1, rules: [{ ids: ["**"], mode: "require", requirements: [{ signers: [{ public_key: key.pem }] }] }] }));
    profile();
    const a = await serve();
    const [code, details, message] = await refusal(new Client({ registry: a.base, attestationPolicyFile: path }).loadArtifact("team/x"));
    expect([code, details, message.includes("ECDSA P-256 key-based signer")]).toEqual(["config.crypto_profile_violation", { surfaces: ["attestation"] }, true]);
    expect(a.seen).toEqual([]);
  });

  // Spec: §4.7.11 (Cryptography profile) — the check does not count a bundle
  // of a signer the profile refuses, or of a P-384 signer whose subject lacks
  // sha384, and fails with materialize.crypto_profile_violation
  // (attestation); a bare entry admits both.
  it("applies the attestation rule", async () => {
    const rec: CheckedRecord = {
      id: "team/apply", version: "1.0.0", type: "rule", content_hash: "", sensitivity: "",
      frontmatter: "---\ntype: rule\nversion: 1.0.0\n---\n\nApply.\n", manifest_body: "Apply.\n", skill_raw: "", resources: new Map(),
    };
    const [digest] = await packageDigestCandidates(rec, { deprecated: false, replacedBy: "" });
    const stmt = statementOf([{ name: "team/apply@1.0.0", digest: { sha256: digest.slice(7) } }]);
    const p256 = newTestKey();
    const p384 = generateKeyPairSync("ec", { namedCurve: "secp384r1" });
    const p384Pem = p384.publicKey.export({ type: "spki", format: "pem" }) as string;
    const p384Bundle = (() => {
      const payloadType = "application/vnd.in-toto+json";
      const payload = Buffer.from(stmt);
      const pae = Buffer.concat([Buffer.from(`DSSEv1 ${payloadType.length} ${payloadType} ${payload.length} `), payload]);
      const sig = sign("sha384", pae, p384.privateKey).toString("base64");
      return new TextEncoder().encode(JSON.stringify({
        mediaType: "application/vnd.dev.sigstore.bundle.v0.3+json",
        verificationMaterial: { publicKey: { hint: "k" }, tlogEntries: [] },
        dsseEnvelope: { payload: payload.toString("base64"), payloadType, signatures: [{ sig, keyid: "" }] },
      }));
    })();
    for (const [pem, bundle, entries, want] of [
      [p256.pem, keySignedBundle(p256, stmt), "", "refuses the ECDSA P-256"],
      [p256.pem, keySignedBundle(p256, stmt), "attestation", ""],
      [p384Pem, p384Bundle, "attestation:cnsa1", "without a sha384 digest"],
      [p384Pem, p384Bundle, "attestation", ""],
    ] as const) {
      const text = JSON.stringify({ version: 1, rules: [{ ids: ["**"], mode: "require", requirements: [{ signers: [{ public_key: pem }] }] }] });
      const file = await newPolicyFile("p.json", await parsePolicyDocument(new TextEncoder().encode(text)), async () => parseTrustedRoot(new TextEncoder().encode("")), async () => parseTrustedRoot(new TextEncoder().encode("")));
      const d = "sha256:" + createHash("sha256").update(bundle).digest("hex");
      const source: BundleSource = { bundle: async (x: string) => { if (x !== d) throw new BundleNotFound(x); return bundle; } };
      const checker = new Checker(new Policy([{ class: "user", name: "t", defaultMode: "", files: [file] }]), source, undefined, settings(entries));
      const run = checker.verify({ request: { id: "team/apply", pin: "" }, record: rec, members: new Map([["attestations", [new Map([["digest", d]])]]]) });
      if (!want) {
        await run;
        continue;
      }
      const [code, details, message] = await refusal(run);
      expect([code, details, message.includes(want)], entries).toEqual(["materialize.crypto_profile_violation", { surface: "attestation" }, true]);
    }
  });
});
