// Shared fixtures for the TypeScript SDK suite. Test-only: no SDK module
// imports this file.
//
// served() completes a stub load_artifact response or batch entry with the
// delivery hash the registry would compute (§4.7.10) and, on request, a
// registry-managed envelope (§4.7.9). stubRegistry() and objectStore() are
// request-recording fetchers, and isolateVerification() keeps the developer's
// key file, sync.yaml, and signing variables out of every test.

import { createPrivateKey, generateKeyPairSync, sign } from "node:crypto";
import { readFileSync } from "node:fs";
import { mkdtemp, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";

import { afterEach, beforeEach, vi } from "vitest";

import {
  CONTEXT_DELIVERY,
  deliveryHash,
  keyIdOf,
  manifestBodyOf,
  mldsaAvailable,
  RECORD_FIELDS,
  type DeliveryRecord,
} from "./delivery.js";

// The Go-generated cross-language vectors (TEST-1).
export const VECTORS = JSON.parse(
  readFileSync(new URL("../../../test/vectors/delivery-record.json", import.meta.url), "utf-8"),
);

export function b64(bytes: Uint8Array | string): string {
  return Buffer.from(typeof bytes === "string" ? new TextEncoder().encode(bytes) : bytes).toString("base64");
}

export function unb64(s: string): Uint8Array {
  return new Uint8Array(Buffer.from(s, "base64"));
}

function b64url(bytes: Uint8Array): string {
  return Buffer.from(bytes).toString("base64url");
}

// An Ed25519 signing key as the JWK members d (the seed) and x (the public key).
export interface SigningKey {
  d: string;
  x: string;
}

// VECTOR_KEY is the vector seed every vector signature is made with, and
// VECTOR_PUBLIC_KEY its public key in the PODIUM_SIGNATURE_VERIFY_KEY syntax.
export const VECTOR_PUBLIC_KEY: string = VECTORS.public_key;
export const VECTOR_KEY: SigningKey = {
  d: b64url(Buffer.from(VECTORS.signing_seed_hex, "hex")),
  x: b64url(unb64(VECTOR_PUBLIC_KEY)),
};

// unrelatedKey returns a fresh Ed25519 key that no test configures.
export function unrelatedKey(): SigningKey {
  const jwk = generateKeyPairSync("ed25519").privateKey.export({ format: "jwk" }) as { d?: string; x?: string };
  return { d: jwk.d as string, x: jwk.x as string };
}

// publicKeyOf returns the base64 public key of key in the key-list syntax.
export function publicKeyOf(key: SigningKey): string {
  return Buffer.from(key.x, "base64url").toString("base64");
}

// keyFileOf returns the registry-managed key file text for key.
export function keyFileOf(key: SigningKey): string {
  const seed = Buffer.from(key.d, "base64url");
  const pub = Buffer.from(key.x, "base64url");
  return `private: ${Buffer.concat([seed, pub]).toString("base64")}\npublic: ${pub.toString("base64")}\n`;
}

// signEnvelope returns the registry-managed envelope key makes over a hash.
export async function signEnvelope(key: SigningKey, hash: string): Promise<string> {
  const priv = createPrivateKey({ key: { kty: "OKP", crv: "Ed25519", d: key.d, x: key.x }, format: "jwk" });
  const digest = Buffer.from(hash.split(":", 2)[1], "hex");
  const sig = sign(null, digest, priv).toString("base64");
  const keyId = await keyIdOf(new Uint8Array(Buffer.from(key.x, "base64url")));
  return JSON.stringify({ key_id: keyId, signature: sig });
}

// MLDSA_VECTOR_SEED is the ML-DSA-87 seed of the version 4 vectors, and
// MLDSA_VECTOR_PUBLIC_KEY its public key in the key-list syntax.
export const MLDSA_VECTOR_SEED = new Uint8Array(Buffer.from(VECTORS.mldsa_signing_seed_hex, "hex"));
export const MLDSA_VECTOR_PUBLIC_KEY: string = VECTORS.mldsa_public_key;

// MLDSA_RUNTIME reports whether this runtime verifies ML-DSA-87 under a
// context string (Node 24.15.0 or later, or Node 26); MLDSA_SKIP names the
// requirement and the running Node for a test that needs it, so a lane that
// skips such tests says why.
export const MLDSA_RUNTIME = await mldsaAvailable();
export const MLDSA_SKIP = `ML-DSA-87 needs Node 24.15.0 or later, or Node 26; this runtime is Node ${process.versions.node}`;

// mldsaPublicKeyOf returns the base64 ML-DSA-87 public key of seed.
export async function mldsaPublicKeyOf(seed: Uint8Array): Promise<string> {
  const subtle = globalThis.crypto.subtle;
  const key = await subtle.importKey("raw-seed" as "raw", seed as BufferSource, { name: "ML-DSA-87" }, true, ["sign"]);
  const jwk = (await subtle.exportKey("jwk", key)) as JsonWebKey & { pub?: string };
  return Buffer.from(jwk.pub as string, "base64url").toString("base64");
}

// mldsaSignEnvelope returns the registry-managed envelope an ML-DSA-87 seed
// makes over a hash under context.
export async function mldsaSignEnvelope(seed: Uint8Array, hash: string, context = CONTEXT_DELIVERY): Promise<string> {
  const subtle = globalThis.crypto.subtle;
  const key = await subtle.importKey("raw-seed" as "raw", seed as BufferSource, { name: "ML-DSA-87" }, false, ["sign"]);
  const digest = Buffer.from(hash.split(":", 2)[1], "hex");
  const params = { name: "ML-DSA-87", context: new TextEncoder().encode(context) } as Algorithm;
  const sig = Buffer.from(await subtle.sign(params, key, digest)).toString("base64");
  const keyId = await keyIdOf(unb64(await mldsaPublicKeyOf(seed)));
  return JSON.stringify({ key_id: keyId, signature: sig });
}

async function digest(body: Uint8Array): Promise<string> {
  const { createHash } = await import("node:crypto");
  return "sha256:" + createHash("sha256").update(body).digest("hex");
}

// digest384 is the §4.7.10 resource content digest of body.
export async function digest384(body: Uint8Array | string): Promise<string> {
  const { createHash } = await import("node:crypto");
  return "sha384:" + createHash("sha384").update(body).digest("hex");
}

type Body = Record<string, unknown>;

function recordOf(body: Body): DeliveryRecord {
  const rec = Object.fromEntries(
    RECORD_FIELDS.map((name) => [name, typeof body[name] === "string" ? body[name] : ""]),
  ) as unknown as DeliveryRecord;
  rec.resources = new Map();
  rec.resource_digests = new Map();
  // A body that carries delivery_record 3 or 4 is a record of that version,
  // which frames its layer member after the identity and its content_digest
  // after the content hash.
  if (body.delivery_record === 3 || body.delivery_record === 4) {
    rec.record_version = body.delivery_record;
    rec.layer = typeof body.layer === "string" ? body.layer : "";
    rec.content_digest = typeof body.content_digest === "string" ? body.content_digest : "";
  }
  return rec;
}

// isV3 reports whether a stub record is of version 3 or version 4, whose
// links and references carry a content digest.
function isV3(recordVersion: number | undefined): boolean {
  return recordVersion === 3 || recordVersion === 4;
}

// fillLink gives a link without a content_hash, and a version 3 link without a
// content_digest, the digest of the bytes its URL serves.
async function fillLink(link: Body, fetched: Record<string, Uint8Array>, v3 = false): Promise<string> {
  if (!("content_hash" in link)) link.content_hash = await digest(fetched[link.presigned_url as string]);
  if (v3 && !("content_digest" in link)) link.content_digest = await digest384(fetched[link.presigned_url as string]);
  return link.content_hash as string;
}

async function loadRecord(out: Body, fetched: Record<string, Uint8Array>): Promise<DeliveryRecord> {
  const rec = recordOf(out);
  const v3 = isV3(rec.record_version);
  const digests = rec.resource_digests as Map<string, string>;
  for (const [path, value] of Object.entries((out.resources ?? {}) as Record<string, string>)) {
    const body = out.resources_base64 ? unb64(value) : new TextEncoder().encode(value);
    rec.resources.set(path, await digest(body));
    if (v3) digests.set(path, await digest384(body));
  }
  for (const [path, link] of Object.entries((out.large_resources ?? {}) as Record<string, Body>)) {
    rec.resources.set(path, await fillLink(link, fetched, v3));
    if (v3) digests.set(path, (link.content_digest ?? "") as string);
  }
  const mbu = out.manifest_body_url as Body | undefined;
  if (mbu) {
    const doc = fetched[mbu.presigned_url as string];
    await fillLink(mbu, fetched, v3);
    rec[rec.type === "skill" ? "skill_raw" : "frontmatter"] = doc;
    rec.manifest_body = manifestBodyOf(doc);
  }
  return rec;
}

async function entryRecord(out: Body, fetched: Record<string, Uint8Array>): Promise<DeliveryRecord> {
  const rec = recordOf(out);
  const v3 = isV3(rec.record_version);
  const digests = rec.resource_digests as Map<string, string>;
  for (const ref of (out.resources ?? []) as Body[]) {
    const body = (): Uint8Array => {
      if (ref.presigned_url) return fetched[ref.presigned_url as string];
      const inline = (ref.inline ?? "") as string;
      return ref.inline_base64 ? unb64(inline) : new TextEncoder().encode(inline);
    };
    if (!("content_hash" in ref)) ref.content_hash = await digest(body());
    if (v3 && !("content_digest" in ref)) ref.content_digest = await digest384(body());
    rec.resources.set(ref.path as string, ref.content_hash as string);
    if (v3) digests.set(ref.path as string, (ref.content_digest ?? "") as string);
  }
  return rec;
}

// served completes a stub response with its delivery hash and link hashes.
// body is a load_artifact response, or a batch entry when it carries status. A
// link or reference without a content_hash gets the digest of its body: the
// bytes fetched serves at its URL, or its inline value; in a version 3 body,
// one without a content_digest gets the SHA-384 digest of the same bytes. A
// body that names no delivery_record is a version 3 body, the version a
// registry of this release serves under an Ed25519 key, and one whose
// delivery_record is null is served as a version 2 body with no
// delivery_record member, which a registry before 0.9.0 serves and every
// client refuses. A manifest_body_url
// document is taken from fetched and framed as §4.7.10 frames it. signWith
// signs the delivery hash with that Ed25519 key, and signWithMldsa with that
// ML-DSA-87 seed under the delivery context.
export async function served(
  body: Body,
  opts: { fetched?: Record<string, Uint8Array>; signWith?: SigningKey; signWithMldsa?: Uint8Array } = {},
): Promise<Body> {
  const out = structuredClone(body);
  const fetched = opts.fetched ?? {};
  if (!("delivery_record" in out)) out.delivery_record = 3;
  else if (out.delivery_record === null) delete out.delivery_record;
  const rec = "status" in out ? await entryRecord(out, fetched) : await loadRecord(out, fetched);
  out.delivery_hash = await deliveryHash(rec);
  if (opts.signWith) out.delivery_signature = await signEnvelope(opts.signWith, out.delivery_hash as string);
  if (opts.signWithMldsa) {
    out.delivery_signature = await mldsaSignEnvelope(opts.signWithMldsa, out.delivery_hash as string);
  }
  return out;
}

// A stub reply: a Uint8Array is sent as is, a Response is returned as is, and
// any other value is sent as JSON with status 200.
type Reply = unknown;

export interface Stub {
  fetcher: typeof fetch;
  // Every request URL, in order.
  requests: string[];
  // Every request body, in order.
  bodies: string[];
}

function respond(reply: Reply): Response {
  if (reply instanceof Response) return reply;
  if (reply instanceof Uint8Array) return new Response(reply as BodyInit, { status: 200 });
  return new Response(JSON.stringify(reply), { status: 200 });
}

// stubRegistry returns a fetcher that answers each request from routes, keyed
// by URL path without the query. A route value that is a function is called
// per request; a path no route names answers 404.
export function stubRegistry(routes: Record<string, Reply | (() => Reply)>): Stub {
  const stub: Stub = {
    requests: [],
    bodies: [],
    fetcher: async (input, init) => {
      const url = String(input);
      stub.requests.push(url);
      stub.bodies.push(String(init?.body ?? ""));
      const route = routes[new URL(url).pathname];
      if (route === undefined) return new Response(JSON.stringify({ code: "registry.not_found" }), { status: 404 });
      return respond(typeof route === "function" ? (route as () => Reply)() : route);
    },
  };
  return stub;
}

// objectStore returns a fetcher serving bytes by URL and recording requests.
export function objectStore(objects: Record<string, Uint8Array | string>): Stub {
  return stubRegistry(
    Object.fromEntries(
      Object.entries(objects).map(([url, body]) => [
        new URL(url).pathname,
        typeof body === "string" ? new TextEncoder().encode(body) : body,
      ]),
    ),
  );
}

// The variables that select the §4.7.9 policy and key set.
// The §4.7.11 attestation variables a client reads are unset with them, so a
// developer's policy never applies in a test.
export const VERIFY_VARIABLES = [
  "PODIUM_SIGNATURE_VERIFY_KEY",
  "PODIUM_SIGN_KEY_PATH",
  "PODIUM_VERIFY_SIGNATURES",
  "PODIUM_ATTESTATION_POLICY",
  "PODIUM_ATTESTATION_POLICY_FILE",
  "PODIUM_ATTESTATION_TRUSTED_ROOT_FILE",
  "PODIUM_ATTESTATION_MAX_BYTES",
  "PODIUM_ATTESTATION_FETCH_TIMEOUT",
  "PODIUM_LOCK_STALE_AFTER",
  "PODIUM_CRYPTO_PROFILE",
  "PODIUM_CRYPTO_EXCEPTIONS",
];

// Isolation holds the current test's HOME and working directory.
export interface Isolation {
  home: string;
  cwd: string;
}

// isolateVerification registers a suite-wide beforeEach that unsets the
// signing variables, points HOME at an empty temporary directory, and reports
// a working directory outside any workspace, so a developer's
// ~/.podium/standalone key file, a sync.yaml the workspace walk reaches, or an
// exported PODIUM_SIGNATURE_VERIFY_KEY never selects the policy in a test. The
// working directory matters because the walk from the SDK checkout can reach
// a home directory whose .podium/ makes it a workspace.
export function isolateVerification(): Isolation {
  const iso: Isolation = { home: "", cwd: "" };
  beforeEach(async () => {
    iso.home = await mkdtemp(join(tmpdir(), "podium-home-"));
    iso.cwd = await mkdtemp(join(tmpdir(), "podium-cwd-"));
    for (const name of VERIFY_VARIABLES) vi.stubEnv(name, undefined);
    vi.stubEnv("HOME", iso.home);
    vi.spyOn(process, "cwd").mockReturnValue(iso.cwd);
  });
  afterEach(async () => {
    vi.unstubAllEnvs();
    vi.restoreAllMocks();
    await rm(iso.home, { recursive: true, force: true });
    await rm(iso.cwd, { recursive: true, force: true });
  });
  return iso;
}
