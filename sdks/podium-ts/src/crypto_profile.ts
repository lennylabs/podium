// The §13.12 cryptography profile of an SDK client (§7.6.3).
//
// The client reads PODIUM_CRYPTO_PROFILE and PODIUM_CRYPTO_EXCEPTIONS from
// the process environment when it is constructed. It reads the entries of its
// own surfaces and ignores every other entry. Under cnsa2 it refuses each TLS
// connection on a surface without an entry, because Node cannot restrict the
// TLS of one fetch without a process-wide change; it sends its requests
// through node:http and node:https rather than the global fetch, whose
// dispatcher a dependency can replace; and it follows redirects itself, so
// that it checks each hop. Under default the global fetch and its redirect
// handling stay as they are.
//
// Spec: §7.6.3 (Cryptography profile in the SDKs), §13.12

import { RegistryError } from "./errors.js";
import type { Signer } from "./attest/policy.js";

export const ENV_PROFILE = "PODIUM_CRYPTO_PROFILE";
export const ENV_EXCEPTIONS = "PODIUM_CRYPTO_EXCEPTIONS";

export const CODE_INVALID = "config.invalid";
export const CODE_CONFIG_VIOLATION = "config.crypto_profile_violation";
export const CODE_USE_VIOLATION = "materialize.crypto_profile_violation";

export type Surface =
  | "registry-client"
  | "identity"
  | "objectstore"
  | "sigstore"
  | "signing"
  | "content-pin"
  | "attestation";

// SURFACES are the surfaces an SDK reads; every other entry is ignored.
export const SURFACES: readonly Surface[] = [
  "registry-client",
  "identity",
  "objectstore",
  "sigstore",
  "signing",
  "content-pin",
  "attestation",
];

// The TLS surfaces take no :cnsa1 entry in an SDK, which has no CNSA 1.0
// transport, and attestation is the one surface that takes it.
const TLS_SURFACES = new Set<Surface>(["registry-client", "identity", "objectstore", "sigstore"]);
const CNSA1_SURFACES = new Set<Surface>(["attestation"]);

export type Level = "bare" | "cnsa1";

// The classes an algorithm meets, from the weakest.
export const CLASS_OTHER = 0;
export const CLASS_CNSA1 = 1;
export const CLASS_CNSA2 = 2;

// MAX_REDIRECTS is the longest redirect chain a cnsa2 client follows.
export const MAX_REDIRECTS = 20;

type Env = Record<string, string | undefined>;

// useViolation builds the materialize.crypto_profile_violation refusal of a use.
export function useViolation(surface: Surface, detail: string): RegistryError {
  return new RegistryError(
    CODE_USE_VIOLATION,
    `${detail}; add the surface to PODIUM_CRYPTO_EXCEPTIONS`,
    false,
    { surface },
    "Bring the peer, the record, or the reference to CNSA 2.0, or add the surface to PODIUM_CRYPTO_EXCEPTIONS.",
  );
}

// configViolation builds the config.crypto_profile_violation refusal of a
// configuration.
export function configViolation(surface: Surface, detail: string): RegistryError {
  return new RegistryError(
    CODE_CONFIG_VIOLATION,
    `the cnsa2 profile refuses this configuration: ${surface}: ${detail}; change it to a CNSA 2.0 algorithm, or add ${surface} to PODIUM_CRYPTO_EXCEPTIONS`,
    false,
    { surfaces: [surface] },
  );
}

// isProfileRefusal reports whether err is a refusal of the profile, which a
// caller that maps a failed fetch to another code passes on unchanged.
export function isProfileRefusal(err: unknown): err is RegistryError {
  return err instanceof RegistryError && (err.code === CODE_USE_VIOLATION || err.code === CODE_CONFIG_VIOLATION);
}

// Settings is the profile and the exception entries of the SDK's surfaces.
export class Settings {
  constructor(
    readonly cnsa2: boolean = false,
    readonly levels: ReadonlyMap<Surface, Level> = new Map(),
  ) {}

  // strict reports whether the profile constrains surface: cnsa2 without a
  // bare entry.
  strict(surface: Surface): boolean {
    return this.cnsa2 && this.levels.get(surface) !== "bare";
  }

  // admits reports whether the settings admit an algorithm of class cls on
  // surface.
  //
  // Spec: §13.12 (Exception levels)
  admits(surface: Surface, cls: number): boolean {
    if (!this.cnsa2 || cls === CLASS_CNSA2) return true;
    const level = this.levels.get(surface);
    if (cls === CLASS_CNSA1) return level !== undefined;
    return level === "bare";
  }

  // checkURL refuses a request whose URL uses https on a surface without an
  // entry, and a request that would go through an https:// proxy on such a
  // surface. A plain-HTTP URL needs no entry.
  //
  // Spec: §7.6.3 (Cryptography profile in the SDKs)
  checkURL(surface: Surface, url: string, env: Env = processEnv(), execArgv: readonly string[] = processArgv()): void {
    if (!this.strict(surface)) return;
    const u = new URL(url);
    if (u.protocol === "https:") {
      throw useViolation(surface, `the cnsa2 profile refuses the TLS connection to ${u.origin} on the ${surface} surface`);
    }
    const proxy = proxyFor(u, env, execArgv);
    if (proxy.toLowerCase().startsWith("https://")) {
      throw useViolation(surface, `the cnsa2 profile refuses the request through the https:// proxy ${proxy} on the ${surface} surface`);
    }
  }

  // checkFetcher refuses a caller-supplied fetch function unless every
  // surface it serves has an entry, because it can follow redirects the
  // client does not see.
  //
  // Spec: §7.6.3 (Caller-supplied fetch functions)
  checkFetcher(surfaces: readonly Surface[], what: string): void {
    for (const s of surfaces) {
      if (this.strict(s)) throw configViolation(s, `${what} can follow redirects the client does not see`);
    }
  }
}

function processEnv(): Env {
  return globalThis.process?.env ?? {};
}

function processArgv(): readonly string[] {
  return globalThis.process?.execArgv ?? [];
}

// fromEnv reads the settings. A PODIUM_CRYPTO_PROFILE other than default and
// cnsa2, the empty string included, and an entry of an SDK surface whose
// level is not :cnsa1, that takes :cnsa1 where the surface takes none, or
// that names a surface a second time, throw config.invalid. An entry that
// names another surface or no known surface is ignored.
//
// Spec: §7.6.3 (Cryptography profile in the SDKs), §13.12
export function fromEnv(env: Env): Settings {
  const profile = env[ENV_PROFILE];
  if (profile !== undefined && profile !== "default" && profile !== "cnsa2") {
    throw new RegistryError(CODE_INVALID, `${ENV_PROFILE}="${profile}" is not default or cnsa2`);
  }
  const levels = new Map<Surface, Level>();
  for (const raw of (env[ENV_EXCEPTIONS] ?? "").split(",")) {
    // §13.12 trims these ASCII characters alone, as Go and the Python SDK
    // do; String.prototype.trim would also trim characters such as a BOM and
    // U+00A0, which Go reads as part of the entry.
    const entry = raw.replace(/^[ \t\n\v\f\r]+|[ \t\n\v\f\r]+$/g, "");
    if (!entry) continue;
    const colon = entry.indexOf(":");
    const name = (colon < 0 ? entry : entry.slice(0, colon)) as Surface;
    const level = colon < 0 ? undefined : entry.slice(colon + 1);
    if (!SURFACES.includes(name)) continue;
    if (level !== undefined && level !== "cnsa1") {
      throw new RegistryError(CODE_INVALID, `${ENV_EXCEPTIONS} entry "${entry}" has the level "${level}"; the only level is cnsa1`);
    }
    if (level !== undefined && !CNSA1_SURFACES.has(name)) {
      const why = TLS_SURFACES.has(name) ? "an SDK has no CNSA 1.0 transport" : "the surface takes no cnsa1 level";
      throw new RegistryError(CODE_INVALID, `${ENV_EXCEPTIONS} entry "${entry}" is refused: ${why}`);
    }
    if (levels.has(name)) throw new RegistryError(CODE_INVALID, `${ENV_EXCEPTIONS} names the surface "${name}" twice`);
    levels.set(name, level === undefined ? "bare" : "cnsa1");
  }
  return new Settings(profile === "cnsa2", levels);
}

// envProxyOn reports whether Node's environment-proxy mode counts as on:
// when NODE_USE_ENV_PROXY holds a value other than empty and 0, or the text
// --use-env-proxy appears anywhere in an element of process.execArgv or in
// NODE_OPTIONS after each _ is replaced with -, so a form with a value, with
// quotes, or with underscores, such as --use-env-proxy=true,
// "--use-env-proxy", or --use_env_proxy, counts, because Node treats _ and -
// in option names alike. The rule can count the
// mode as on when Node leaves it off, which refuses construction rather than
// admit a proxy whose TLS the SDK cannot restrict.
//
// Spec: §7.6.3 (Node's environment proxy)
export function envProxyOn(env: Env, execArgv: readonly string[]): boolean {
  const flag = "--use-env-proxy";
  const value = env.NODE_USE_ENV_PROXY;
  if (value !== undefined && value !== "" && value !== "0") return true;
  const names = (text: string) => text.replaceAll("_", "-");
  if (execArgv.some((arg) => names(arg).includes(flag))) return true;
  return names(env.NODE_OPTIONS ?? "").includes(flag);
}

const PROXY_VARIABLES = ["https_proxy", "HTTPS_PROXY", "http_proxy", "HTTP_PROXY"];

// checkEnvProxy refuses construction under cnsa2 while the environment-proxy
// mode is on and a proxy variable names an https:// proxy, because a request
// of either scheme then reaches the proxy over TLS that the SDK cannot
// restrict.
//
// Spec: §7.6.3 (Node's environment proxy)
export function checkEnvProxy(settings: Settings, env: Env, execArgv: readonly string[]): void {
  if (!settings.cnsa2 || !envProxyOn(env, execArgv)) return;
  for (const name of PROXY_VARIABLES) {
    if ((env[name] ?? "").toLowerCase().startsWith("https://")) {
      throw configViolation("registry-client", `${name} names an https:// proxy while Node's environment-proxy mode is on`);
    }
  }
}

// proxyFor returns the proxy Node uses for u under the environment-proxy
// mode, the lowercase variable first, or "" for none.
function proxyFor(u: URL, env: Env, execArgv: readonly string[]): string {
  if (!envProxyOn(env, execArgv)) return "";
  if (u.protocol === "https:") return env.https_proxy || env.HTTPS_PROXY || "";
  return env.http_proxy || env.HTTP_PROXY || "";
}

// checkPin refuses a sha256: content pin under cnsa2 unless content-pin has
// an entry. A sha384: pin needs none.
//
// Spec: §4.7.6, §7.6.3
export function checkPin(settings: Settings, pin: string): void {
  if (!settings.strict("content-pin") || !/^sha256:[0-9a-f]{64}$/.test(pin)) return;
  throw useViolation("content-pin", `the cnsa2 profile refuses the sha256: content pin ${pin}; pin the version with its sha384: content digest`);
}

// ---------------------------------------------------------------------------
// The client's own transport under cnsa2.
// ---------------------------------------------------------------------------

export interface NodeModules {
  http: typeof import("node:http");
  https: typeof import("node:https");
  stream: typeof import("node:stream");
}

let nodeModules: NodeModules | undefined | null;

// loadNodeModules returns node:http, node:https, and node:stream, or
// undefined on a runtime without them.
export function loadNodeModules(): NodeModules | undefined {
  if (nodeModules === undefined) {
    const get = (globalThis.process as { getBuiltinModule?: (id: string) => unknown } | undefined)?.getBuiltinModule;
    const http = get?.("node:http") as NodeModules["http"] | undefined;
    const https = get?.("node:https") as NodeModules["https"] | undefined;
    const stream = get?.("node:stream") as NodeModules["stream"] | undefined;
    nodeModules = http && https && stream ? { http, https, stream } : null;
  }
  return nodeModules ?? undefined;
}

interface Hop {
  method: string;
  headers: Headers;
  body?: Uint8Array;
  signal?: AbortSignal;
}

function bodyBytes(body: unknown): Uint8Array | undefined {
  if (body === undefined || body === null) return undefined;
  if (typeof body === "string") return new TextEncoder().encode(body);
  if (body instanceof URLSearchParams) return new TextEncoder().encode(body.toString());
  if (body instanceof Uint8Array) return body;
  if (body instanceof ArrayBuffer) return new Uint8Array(body);
  throw new TypeError("the cnsa2 transport sends a string, URLSearchParams, or byte body");
}

// send makes one request through node:http or node:https and resolves with
// its response, without following a redirect.
// checkAgent refuses a request on a surface without a bare entry when the
// global agent that send would use for its scheme is not Node's own: an
// agent of another constructor, or Node's agent with its own
// createConnection or addRequest. A proxy library installs such an agent,
// and it can send the request through a proxy or a connection that
// checkURL did not see. The check runs before each request because a
// dependency can replace the agent after construction. A dependency that
// wraps the request functions, or changes the options of Node's own agent,
// passes it.
//
// Spec: §7.6.3 (Node's global agents)
export function checkAgent(settings: Settings, surface: Surface, mods: NodeModules, url: URL): void {
  if (!settings.strict(surface)) return;
  const mod = url.protocol === "https:" ? mods.https : mods.http;
  const agent = mod.globalAgent as object;
  const own = (name: string) => Object.prototype.hasOwnProperty.call(agent, name);
  if (agent.constructor === mod.Agent && !own("createConnection") && !own("addRequest")) return;
  const name = url.protocol === "https:" ? "node:https" : "node:http";
  throw useViolation(
    surface,
    `the cnsa2 profile refuses the request to ${url.origin}: the global agent of ${name} is not Node's own, so the request could go through a proxy or a connection the client did not check`,
  );
}

function send(mods: NodeModules, url: URL, hop: Hop): Promise<Response> {
  const mod = url.protocol === "https:" ? mods.https : mods.http;
  const headers: Record<string, string> = {};
  hop.headers.forEach((v, k) => {
    headers[k] = v;
  });
  if (hop.body) headers["content-length"] = String(hop.body.byteLength);
  return new Promise((resolve, reject) => {
    const req = mod.request(url, { method: hop.method, headers, signal: hop.signal }, (res) => {
      const status = res.statusCode ?? 0;
      const out = new Headers();
      for (const [k, v] of Object.entries(res.headers)) {
        if (v === undefined) continue;
        for (const x of Array.isArray(v) ? v : [v]) out.append(k, x);
      }
      const empty = hop.method === "HEAD" || status === 204 || status === 205 || status === 304;
      if (empty) res.resume();
      const body = empty ? null : (mods.stream.Readable.toWeb(res) as unknown as ReadableStream<Uint8Array>);
      resolve(new Response(body, { status, statusText: res.statusMessage, headers: out }));
    });
    req.on("error", reject);
    req.end(hop.body ? Buffer.from(hop.body) : undefined);
  });
}

function sameOrigin(a: URL, b: URL): boolean {
  return a.origin === b.origin;
}

const REDIRECTS = new Set([301, 302, 303, 307, 308]);
const CREDENTIAL_HEADERS = ["authorization", "cookie", "proxy-authorization"];

// profileFetch returns the fetch of surface under cnsa2: node:http or
// node:https with the redirect rules of §7.6.3. The URL and its proxy are
// checked before each request. A redirect target keeps the surface;
// credentials and cookies are dropped on a change of origin or scheme; a
// 303, and a 301 or 302 to a POST, become a GET without a body; a 307 or 308
// keeps the method and the body; a redirect from https to http, a
// cross-origin 307 or 308 of a request with a body, and a chain past 20
// redirects are refused.
//
// Spec: §7.6.3 (TLS, Redirects)
export function profileFetch(settings: Settings, surface: Surface): typeof fetch {
  const run = async (input: string | URL | Request, init: RequestInit = {}): Promise<Response> => {
    const mods = loadNodeModules();
    if (!mods) throw configViolation(surface, "node:http and node:https cannot be loaded");
    let url = new URL(input instanceof Request ? input.url : input.toString());
    let hop: Hop = {
      method: (init.method ?? "GET").toUpperCase(),
      headers: new Headers(init.headers),
      body: bodyBytes(init.body),
      signal: init.signal ?? undefined,
    };
    for (let redirects = 0; ; redirects++) {
      settings.checkURL(surface, url.toString());
      checkAgent(settings, surface, mods, url);
      const resp = await send(mods, url, hop);
      const location = resp.headers.get("location");
      if (!REDIRECTS.has(resp.status) || location === null) return resp;
      await resp.body?.cancel();
      if (redirects >= MAX_REDIRECTS) throw useViolation(surface, `the redirect chain passes ${MAX_REDIRECTS} redirects`);
      const next = new URL(location, url);
      if (url.protocol === "https:" && next.protocol === "http:") {
        throw useViolation(surface, `the cnsa2 profile refuses the redirect from ${url.origin} to ${next.origin}`);
      }
      const same = sameOrigin(url, next);
      if ((resp.status === 307 || resp.status === 308) && hop.body !== undefined && !same) {
        throw useViolation(surface, `the cnsa2 profile refuses the ${resp.status} redirect of a request with a body to ${next.origin}`);
      }
      const headers = new Headers(hop.headers);
      let { method, body } = hop;
      if ((resp.status === 303 && method !== "GET" && method !== "HEAD") || ((resp.status === 301 || resp.status === 302) && method === "POST")) {
        method = "GET";
        body = undefined;
      }
      if (body === undefined) {
        headers.delete("content-type");
        headers.delete("content-length");
      }
      if (!same) for (const h of CREDENTIAL_HEADERS) headers.delete(h);
      hop = { method, headers, body, signal: hop.signal };
      url = next;
    }
  };
  return run as typeof fetch;
}

// ---------------------------------------------------------------------------
// Attestation signers.
// ---------------------------------------------------------------------------

// signerClass is the class of a §4.7.11 signer: a certificate signer, whose
// Sigstore certificates are ECDSA P-256, and a P-256 key-based signer meet
// neither suite, a P-384 key-based signer meets CNSA 1.0, and an ML-DSA-87
// key-based signer meets CNSA 2.0.
//
// Spec: §4.7.11 (Cryptography profile)
export function signerClass(s: Signer): number {
  switch (s.publicKey?.algorithm) {
    case "ML-DSA-87":
      return CLASS_CNSA2;
    case "ECDSA P-384":
      return CLASS_CNSA1;
  }
  return CLASS_OTHER;
}

// signerName names a signer in a profile message.
export function signerName(s: Signer): string {
  if (!s.publicKey) return `the certificate signer "${s.identity}" of issuer "${s.issuer}"`;
  return `the ${s.publicKey.algorithm} key-based signer ${s.publicKey.id}`;
}

// profileRefusal returns why the settings keep a bundle accepted for s from
// meeting a requirement, or "": the signer's class needs an entry the
// settings lack, or the signer is an ML-DSA-87 or P-384 key-based signer,
// attestation has no bare entry, and a subject carries no sha384 member.
//
// Spec: §4.7.11 (Cryptography profile)
export function profileRefusal(settings: Settings, s: Signer, subjects: ReadonlyArray<{ digest: Map<string, string> }>): string {
  if (!settings.cnsa2) return "";
  const cls = signerClass(s);
  if (!settings.admits("attestation", cls)) return `the cnsa2 profile refuses ${signerName(s)}`;
  if (cls === CLASS_OTHER || settings.levels.get("attestation") === "bare") return "";
  if (subjects.some((sub) => !sub.digest.get("sha384"))) {
    return `the cnsa2 profile refuses a bundle of ${signerName(s)} whose statement lists a subject without a sha384 digest`;
  }
  return "";
}

// checkPolicySigners refuses a policy whose files name a signer the profile
// refuses.
//
// Spec: §4.7.11 (Cryptography profile), §7.6.3
export function checkPolicySigners(settings: Settings, signers: ReadonlyArray<{ path: string; signer: Signer }>): void {
  if (!settings.cnsa2) return;
  for (const { path, signer } of signers) {
    if (!settings.admits("attestation", signerClass(signer))) {
      throw configViolation("attestation", `the policy file ${path} names ${signerName(signer)}`);
    }
  }
}

// originRoutedFetch returns the cnsa2 transport that sends a request to the
// registry's origin on registry-client and any other request on other. An
// empty registry sends every request on other.
//
// Spec: §13.12 (Surfaces), §7.6.3
export function originRoutedFetch(crypto: Settings, registry: string, other: Surface): typeof fetch {
  const rest = profileFetch(crypto, other);
  if (!registry) return rest;
  const origin = new URL(registry).origin;
  const reg = profileFetch(crypto, "registry-client");
  return ((input: string | URL | Request, init?: RequestInit) => {
    const url = new URL(input instanceof Request ? input.url : input.toString());
    return (url.origin === origin ? reg : rest)(input, init);
  }) as typeof fetch;
}
