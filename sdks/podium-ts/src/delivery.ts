// The §4.7.10 delivery check and the §4.7.9 verifier for the TypeScript SDK.
//
// Spec: §4.7.9, §4.7.10, §7.6.3
//
// This module ports the Go decoding steps (pkg/version/served.go), the record
// framing (pkg/version.DeliveryHash), the manifest-body derivation
// (pkg/manifest.ManifestBodyOf), and the registry-managed envelope and key
// rules (pkg/sign). test/vectors/delivery-record.json pins every outcome
// against the Go libraries.
//
// JSON.parse is not the §4.7.10 JSON rule on its own: it keeps unpaired
// surrogate escapes and drops the earlier of two same-named members before any
// check on the parsed value can see it. decodeJsonText therefore scans the
// decoded text before parsing. Every path-keyed collection is a Map, because
// assigning a "__proto__" key on a plain object sets its prototype.
//
// The module uses only Web Crypto, TextEncoder, TextDecoder, atob, and btoa.
// It imports no Node module and reads no Node global, so a load that reaches
// no Node touchpoint today still runs where none exists (the CODE-8 runtime
// boundary of proposal 0041). A key is an Ed25519 key or an ML-DSA-87 key,
// told apart by its length (§4.7.9 Key formats). Web Crypto verifies
// ML-DSA-87 under a context string from Node 24.15.0 and in Node 26, and Node
// 22 has no ML-DSA-87, so a client whose key set holds an ML-DSA-87 key checks
// the runtime when it resolves its key set (§7.6.3). Node 24 marks the
// algorithm experimental and prints an ExperimentalWarning once per process
// on its first use.

import { configViolation, useViolation, type Settings as CryptoSettings } from "./crypto_profile.js";
import { C, CODE_REQUEST_MISMATCH, fail } from "./attest/failure.js";
import { RECORD_VERSION_IMPLEMENTED, RECORD_VERSION_MAX, RecordVersionUnsupported, RegistryError } from "./errors.js";
import type { LargeResourceLink } from "./index.js";

// The §6.10 codes the delivery check raises.
export const CODE_MISMATCH = "materialize.content_hash_mismatch";
export const CODE_SIGNATURE_INVALID = "materialize.signature_invalid";
export const CODE_SIGNATURE_MISSING = "materialize.signature_missing";
export const CODE_UNAVAILABLE = "config.signature_provider_unavailable";

// The §4.7.9 policy values.
export type VerifyPolicy = "never" | "always";
export const POLICIES: readonly VerifyPolicy[] = ["never", "always"];

// The framed leading value of the delivery stream of each record version, and
// the record's scalar fields in framing order. They mirror
// pkg/version.DeliveryHash, and each field name is the wire member §7.2
// "Record fields" maps it to. A version 3 stream frames the layer after the
// identity and the content digest after the content hash, frames a resource
// content digest after each resource content hash, and is hashed with
// SHA-384. A version 4 record holds the fields of version 3 under its own tag
// and carries an ML-DSA-87 delivery signature where version 3 carries an
// Ed25519 one. RECORD_V2 names the version a registry before 0.9.0 serves to
// some requests, which every client refuses; it appears only in the details
// of that refusal.
export const RECORD_TAG_V3 = "podium/delivery-record/3";
export const RECORD_TAG_V4 = "podium/delivery-record/4";
export const RECORD_V2 = 2;
export const RECORD_V3 = 3;
export const RECORD_V4 = 4;

export const RECORD_FIELDS = [
  "id",
  "version",
  "type",
  "content_hash",
  "sensitivity",
  "artifact_revision",
  "frontmatter",
  "manifest_body",
  "skill_raw",
] as const;

type RecordField = (typeof RECORD_FIELDS)[number];

// A record field is served text, framed as its UTF-8 encoding, or the bytes
// of a fetched manifest document, framed as is. record_version is the
// §4.7.10 record version, 4 or 3, and an absent value hashes as version 3;
// layer, content_digest, and resource_digests are the serving layer, the
// content digest, and each resource content digest the record frames.
export type DeliveryRecord = Record<RecordField, string | Uint8Array> & {
  resources: Map<string, string>;
  record_version?: number;
  layer?: string;
  content_digest?: string;
  resource_digests?: Map<string, string>;
};

// The §4.7.10 step 1 nesting limit; the top-level container is level 1.
const MAX_JSON_DEPTH = 64;

const SKILL_TYPE = "skill";
const STATUS_OK = "ok";

// The §4.7.9 key algorithms and the raw lengths a reader tells them apart by.
export const ALGORITHM_ED25519 = "Ed25519";
export const ALGORITHM_MLDSA87 = "ML-DSA-87";
export type KeyAlgorithm = typeof ALGORITHM_ED25519 | typeof ALGORITHM_MLDSA87;
const ED25519_PUBLIC_KEY_SIZE = 32;
const ED25519_PRIVATE_KEY_SIZE = 64;
const MLDSA87_PUBLIC_KEY_SIZE = 2592;
const MLDSA87_SEED_SIZE = 32;

// The FIPS 204 context strings of §4.7.9. An Ed25519 signature carries none.
export const CONTEXT_ARTIFACT = "podium/artifact/v1";
export const CONTEXT_DELIVERY = "podium/delivery/v1";
export const CONTEXT_AUDIT_ANCHOR = "podium/audit-anchor/v1";

const encoder = new TextEncoder();

function malformed(message: string): RegistryError {
  return new RegistryError(CODE_MISMATCH, message);
}

// ---------------------------------------------------------------------------
// Step 1: the JSON rule.
// ---------------------------------------------------------------------------

function isHexDigit(c: string): boolean {
  return /^[0-9A-Fa-f]$/.test(c);
}

// escapeCodeUnit returns the code unit of the \u escape whose backslash is at
// i, or -1 when the escape at i is not a \u escape.
function escapeCodeUnit(text: string, i: number): number {
  if (text[i + 1] !== "u") return -1;
  const hex = text.slice(i + 2, i + 6);
  if (hex.length !== 4 || ![...hex].every(isHexDigit)) return -1;
  return parseInt(hex, 16);
}

// scanJsonText is the port of the Go checkJSONText byte scan over decoded
// text. It counts each [ and { outside a string as one level deeper, refuses a
// 65th open level, and refuses each \u escape in D800 to DBFF that is not
// directly followed by a \u escape in DC00 to DFFF and each \u escape in DC00
// to DFFF that does not directly follow one. It runs before JSON.parse, so it
// covers a member that a later member of the same name replaces. Text the scan
// cannot tokenize is refused by the parse.
function scanJsonText(text: string): void {
  let depth = 0;
  let inString = false;
  // pendingHighEnd is the index just past an unpaired high-surrogate escape,
  // or -1 when none is pending.
  let pendingHighEnd = -1;
  for (let i = 0; i < text.length; i++) {
    const c = text[i];
    if (!inString) {
      if (c === '"') inString = true;
      else if (c === "[" || c === "{") {
        depth++;
        if (depth > MAX_JSON_DEPTH) throw malformed(`body nests deeper than ${MAX_JSON_DEPTH} levels`);
      } else if (c === "]" || c === "}") depth--;
      continue;
    }
    if (c === '"') {
      if (pendingHighEnd >= 0) throw malformed("unpaired surrogate escape");
      inString = false;
      continue;
    }
    if (c !== "\\") {
      if (pendingHighEnd >= 0) throw malformed("unpaired surrogate escape");
      continue;
    }
    const cu = escapeCodeUnit(text, i);
    if (pendingHighEnd >= 0) {
      if (i !== pendingHighEnd || cu < 0xdc00 || cu > 0xdfff) throw malformed("unpaired surrogate escape");
      pendingHighEnd = -1;
    } else if (cu >= 0xdc00 && cu <= 0xdfff) {
      throw malformed("unpaired surrogate escape");
    } else if (cu >= 0xd800 && cu <= 0xdbff) {
      pendingHighEnd = i + 6;
    }
    // Skip the escaped character, and the four hex digits of a \u escape.
    i += cu >= 0 ? 5 : 1;
  }
}

function isPlainObject(v: unknown): v is Record<string, unknown> {
  return typeof v === "object" && v !== null && !Array.isArray(v);
}

// toMapTree copies a parsed value with every object rebuilt as a Map. It walks
// the value with an explicit stack.
function toMapTree(root: unknown): unknown {
  const convert = (v: unknown): unknown =>
    Array.isArray(v) ? new Array<unknown>(v.length) : isPlainObject(v) ? new Map<string, unknown>() : v;
  const out = convert(root);
  const stack: Array<[unknown, unknown]> = [[root, out]];
  while (stack.length > 0) {
    const [src, dst] = stack.pop() as [unknown, unknown];
    const entries: Array<[string | number, unknown]> = Array.isArray(src)
      ? src.map((v, i) => [i, v])
      : Object.entries(src as Record<string, unknown>);
    for (const [k, v] of entries) {
      const c = convert(v);
      if (dst instanceof Map) dst.set(k as string, c);
      else (dst as unknown[])[k as number] = c;
      if (c !== v) stack.push([v, c]);
    }
  }
  return out;
}

// decodeJsonText applies the §4.7.10 step 1 JSON rule to bytes and returns the
// value with every object as a Map. When two members share a name the later
// one is kept. Every refusal is a RegistryError with
// materialize.content_hash_mismatch.
export function decodeJsonText(bytes: Uint8Array): unknown {
  let text: string;
  try {
    // ignoreBOM keeps a byte order mark in the text, where JSON.parse refuses it.
    text = new TextDecoder("utf-8", { fatal: true, ignoreBOM: true }).decode(bytes);
  } catch {
    throw malformed("body is not valid UTF-8");
  }
  scanJsonText(text);
  let value: unknown;
  try {
    value = JSON.parse(text);
  } catch (e) {
    throw malformed(`body is not a JSON text: ${(e as Error).message}`);
  }
  return toMapTree(value);
}

// plainJson copies a Map tree back to plain objects. Each object is built with
// Object.fromEntries, which defines every key as an own property, so a
// "__proto__" member stays a member.
export function plainJson(value: unknown): unknown {
  if (value instanceof Map) {
    return Object.fromEntries([...value].map(([k, v]) => [k, plainJson(v)]));
  }
  if (Array.isArray(value)) return value.map(plainJson);
  return value;
}

// ---------------------------------------------------------------------------
// Step 3: canonical base64.
// ---------------------------------------------------------------------------

// decodeBase64 decodes standard base64 accepted only in canonical form. atob
// accepts whitespace, missing padding, and a non-zero pad bit, so a value is
// accepted only when btoa of its decoded bytes reproduces it.
export function decodeBase64(s: string): Uint8Array {
  let bin: string;
  try {
    bin = atob(s);
  } catch (e) {
    throw malformed(`base64: ${(e as Error).message}`);
  }
  if (btoa(bin) !== s) throw malformed("base64 value is not in canonical form");
  const out = new Uint8Array(bin.length);
  for (let i = 0; i < bin.length; i++) out[i] = bin.charCodeAt(i);
  return out;
}

// ---------------------------------------------------------------------------
// Step 2: exact members with typed values.
// ---------------------------------------------------------------------------

type Members = Map<string, unknown>;

function optStr(m: Members, name: string, where = ""): string {
  const v = m.get(name);
  if (v === undefined || v === null) return "";
  if (typeof v !== "string") throw malformed(`${where}${name} is not a string`);
  return v;
}

function optBool(m: Members, name: string, where = ""): boolean {
  const v = m.get(name);
  if (v === undefined || v === null) return false;
  if (typeof v !== "boolean") throw malformed(`${where}${name} is not a boolean`);
  return v;
}

function optObject(m: Members, name: string): Members {
  const v = m.get(name);
  if (v === undefined || v === null) return new Map();
  if (!(v instanceof Map)) throw malformed(`${name} is not an object`);
  return v;
}

function optArray(m: Members, name: string): unknown[] {
  const v = m.get(name);
  if (v === undefined || v === null) return [];
  if (!Array.isArray(v)) throw malformed(`${name} is not an array`);
  return v;
}

function bodyOf(value: string, b64: boolean): Uint8Array {
  return b64 ? decodeBase64(value) : encoder.encode(value);
}

// typed copies a member outside the record only when it has the declared JSON
// type, and otherwise leaves it undefined without a refusal.
function typed<T>(m: Members, name: string, type: "string" | "number" | "boolean"): T | undefined {
  const v = m.get(name);
  return typeof v === type ? (v as T) : undefined;
}

// ---------------------------------------------------------------------------
// Steps 5 to 7: the record, the body checks, and the hash.
// ---------------------------------------------------------------------------

function hex(bytes: Uint8Array): string {
  return Array.from(bytes, (b) => b.toString(16).padStart(2, "0")).join("");
}

async function sha256(bytes: Uint8Array): Promise<Uint8Array> {
  return new Uint8Array(await crypto.subtle.digest("SHA-256", bytes as BufferSource));
}

async function sha384(bytes: Uint8Array): Promise<Uint8Array> {
  return new Uint8Array(await crypto.subtle.digest("SHA-384", bytes as BufferSource));
}

// resourceDigest returns "sha256:" and the lowercase hex SHA-256 digest of body.
export async function resourceDigest(body: Uint8Array): Promise<string> {
  return "sha256:" + hex(await sha256(body));
}

// resourceContentDigest returns "sha384:" and the lowercase hex SHA-384 digest
// of body, the §4.7.10 resource content digest a version 3 record frames.
export async function resourceContentDigest(body: Uint8Array): Promise<string> {
  return "sha384:" + hex(await sha384(body));
}

// checkLinked applies the §4.7.10 step 6 check to one fetched or decoded body:
// want is the link's or reference's content_hash and wantDigest its
// content_digest, which only a version 3 response carries. An empty value is
// not checked on its own, because the record frames the empty value and the
// delivery-hash comparison refuses it.
export async function checkLinked(body: Uint8Array, want: string, what: string, wantDigest = ""): Promise<void> {
  if (want) {
    const got = await resourceDigest(body);
    if (got !== want) throw malformed(`${what}: content hash ${got} does not match ${want}`);
  }
  if (wantDigest) {
    const got = await resourceContentDigest(body);
    if (got !== wantDigest) throw malformed(`${what}: content digest ${got} does not match ${wantDigest}`);
  }
}

function compareBytes(a: Uint8Array, b: Uint8Array): number {
  const n = Math.min(a.length, b.length);
  for (let i = 0; i < n; i++) {
    if (a[i] !== b[i]) return a[i] - b[i];
  }
  return a.length - b.length;
}

function asBytes(value: string | Uint8Array): Uint8Array {
  return typeof value === "string" ? encoder.encode(value) : value;
}

// deliveryHash returns the §4.7.10 delivery hash of record, sha384:<hex>. The
// stream frames the tag of version 4 for a version 4 record and of version 3
// otherwise, the layer after the identity, the content digest after the
// content hash, and each path's resource content digest after its content
// hash. A path that
// only one of the two resource maps names frames an empty value for the
// other. Paths are sorted by their UTF-8 encodings, because the default string
// sort orders UTF-16 code units and places a path in U+E000 to U+FFFF after a
// non-BMP path.
export async function deliveryHash(record: DeliveryRecord): Promise<string> {
  const digests = record.resource_digests ?? new Map<string, string>();
  const tag = record.record_version === RECORD_V4 ? RECORD_TAG_V4 : RECORD_TAG_V3;
  const parts: Uint8Array[] = [encoder.encode(tag)];
  for (const name of RECORD_FIELDS) {
    parts.push(asBytes(record[name] ?? ""));
    if (name === "id") parts.push(encoder.encode(record.layer ?? ""));
    if (name === "content_hash") parts.push(encoder.encode(record.content_digest ?? ""));
  }
  const paths = [...new Set([...record.resources.keys(), ...digests.keys()])]
    .map((p) => ({ p, b: encoder.encode(p) }))
    .sort((x, y) => compareBytes(x.b, y.b));
  for (const { p, b } of paths) {
    parts.push(b, encoder.encode(record.resources.get(p) ?? ""), encoder.encode(digests.get(p) ?? ""));
  }
  const size = parts.reduce((n, part) => n + 8 + part.length, 0);
  const stream = new Uint8Array(size);
  const view = new DataView(stream.buffer);
  let off = 0;
  for (const part of parts) {
    view.setBigUint64(off, BigInt(part.length), false);
    stream.set(part, off + 8);
    off += 8 + part.length;
  }
  return "sha384:" + hex(await sha384(stream));
}

// Lifecycle holds the §4.7.4 members each load and batch entry carries, each
// copied only when it has its declared JSON type.
export interface Lifecycle {
  deprecated?: boolean;
  replaced_by?: string;
  deprecation_warning?: string;
}

function lifecycleOf(m: Members): Lifecycle {
  return {
    deprecated: typed<boolean>(m, "deprecated", "boolean"),
    replaced_by: typed<string>(m, "replaced_by", "string"),
    deprecation_warning: typed<string>(m, "deprecation_warning", "string"),
  };
}

// Served is one decoded load_artifact body or ok batch entry. For a body that
// carries manifest_body_url, the caller fetches, checks, and places the
// document with placeManifestDocument before it recomputes the hash.
export interface Served {
  record: DeliveryRecord;
  hash: string;
  signature: string;
}

// ManifestLink is the manifest_body_url link, read by exact name.
export interface ManifestLink {
  presigned_url: string;
  content_hash: string;
  content_digest: string;
}

// ParsedLoad is a decoded load_artifact body: the record and the exposed
// members as plain values.
export interface ParsedLoad {
  served: Served;
  resources: Record<string, string>;
  resourcesBase64: boolean;
  largeResources: Record<string, LargeResourceLink>;
  manifestLink?: ManifestLink;
  lifecycle: Lifecycle;
  // members holds every member of the body by exact name, which the §4.7.11
  // attestation check reads (deprecated, replaced_by, and attestations).
  members: Members;
}

// VERSION2_MESSAGE is the §6.10 message of a refused version 2 record, which
// names both causes: a registry before 0.8.0, and a party on the network path
// that removed the request header from a request to a 0.8.0 registry.
export const VERSION2_MESSAGE =
  "the registry served a version 2 delivery record, which attests no layer and which this client refuses; a registry serves no version 3 record when it runs a release before 0.8.0 or when a party on the network path removed the request header from a request to a 0.8.0 registry";

// version2Refusal returns the refusal of a version 2 record: the
// materialize.request_mismatch failure with the constraint delivery_record,
// details.served 2, and details.required 3.
//
// Spec: §4.7.10 (Verification procedure step 2), §6.10
export function version2Refusal(): RegistryError {
  return fail(CODE_REQUEST_MISMATCH, C.deliveryRecord, VERSION2_MESSAGE, { served: RECORD_V2, required: RECORD_V3 });
}

// readRecordVersion reads the delivery_record member that §4.7.10 step 2 reads
// first, the port of pkg/version readRecordVersion: an absent or null member
// is a version 2 record, which throws the materialize.request_mismatch
// refusal of version2Refusal, the number 3 or 4 is a record of that version, an
// integer above 4 and at most 2147483647 is a record version this release
// does not implement and throws RecordVersionUnsupported, the upgrade notice,
// and any other value, the string "4" and a boolean included, is refused as
// malformed. JSON.parse reads 4.0 and 4e0 as the number 4, as Go compares the
// number by value.
//
// Spec: §4.7.10 (Record version negotiation, Verification procedure step 2)
function readRecordVersion(m: Members): number {
  const v = m.get("delivery_record");
  if (v === undefined || v === null) throw version2Refusal();
  if (v === RECORD_V3 || v === RECORD_V4) return v;
  if (typeof v === "number" && Number.isInteger(v) && v > RECORD_VERSION_IMPLEMENTED && v <= RECORD_VERSION_MAX) {
    throw new RecordVersionUnsupported(v);
  }
  throw malformed("delivery_record holds a value other than the number 3 or 4");
}

function readRecordMembers(m: Members): Served {
  // Spec: §4.7.10 step 2 — delivery_record is read before every other
  // member, so a record of a later version throws the upgrade notice
  // whatever its other members hold.
  const recordVersion = readRecordVersion(m);
  const record = Object.fromEntries(RECORD_FIELDS.map((name) => [name, optStr(m, name)])) as unknown as DeliveryRecord;
  record.resources = new Map();
  record.record_version = recordVersion;
  record.layer = optStr(m, "layer");
  record.content_digest = optStr(m, "content_digest");
  record.resource_digests = new Map();
  return { record, hash: optStr(m, "delivery_hash"), signature: optStr(m, "delivery_signature") };
}

// parseLink decodes one link object, type-checking its content_digest.
function parseLink(raw: unknown, where: string): Members {
  if (!(raw instanceof Map)) throw malformed(`${where} is not an object`);
  const url = optStr(raw, "presigned_url", where + ".");
  optStr(raw, "content_hash", where + ".");
  optStr(raw, "content_digest", where + ".");
  if (!url) throw malformed(`${where} has no presigned_url`);
  return raw;
}

function publicLink(link: Members): LargeResourceLink {
  const out: LargeResourceLink = {
    url: optStr(link, "presigned_url"),
    content_hash: typed<string>(link, "content_hash", "string"),
    size: typed<number>(link, "size", "number"),
    content_type: typed<string>(link, "content_type", "string"),
  };
  out.content_digest = optStr(link, "content_digest");
  return out;
}

// parseLoadResponse applies §4.7.10 steps 1 to 5 to a load_artifact body, the
// port of version.ParseLoadResponse. A body that carries manifest_body_url
// returns with manifestLink set and the document unplaced. A version 2 record
// throws the materialize.request_mismatch refusal of version2Refusal, a
// record of a later version RecordVersionUnsupported, and every other refusal
// is a RegistryError with materialize.content_hash_mismatch.
export async function parseLoadResponse(bytes: Uint8Array): Promise<ParsedLoad> {
  const m = decodeJsonText(bytes);
  if (!(m instanceof Map)) throw malformed("top-level value is not an object");
  const served = readRecordMembers(m);
  const b64 = optBool(m, "resources_base64");
  const hashes = served.record.resources;
  const digests = served.record.resource_digests as Map<string, string>;
  const resources: Array<[string, string]> = [];
  for (const [path, value] of optObject(m, "resources")) {
    if (value === null) continue;
    if (typeof value !== "string") throw malformed(`resources[${JSON.stringify(path)}] is not a string`);
    resources.push([path, value]);
    const body = bodyOf(value, b64);
    hashes.set(path, await resourceDigest(body));
    digests.set(path, await resourceContentDigest(body));
  }
  const large: Array<[string, LargeResourceLink]> = [];
  for (const [path, raw] of optObject(m, "large_resources")) {
    if (raw === null) continue;
    const link = parseLink(raw, `large_resources[${JSON.stringify(path)}]`);
    if (hashes.has(path)) {
      throw malformed(`resource ${JSON.stringify(path)} is in both resources and large_resources`);
    }
    large.push([path, publicLink(link)]);
    hashes.set(path, optStr(link, "content_hash"));
    digests.set(path, optStr(link, "content_digest"));
  }
  const out: ParsedLoad = {
    served,
    resources: Object.fromEntries(resources),
    resourcesBase64: b64,
    largeResources: Object.fromEntries(large),
    lifecycle: lifecycleOf(m),
    members: m,
  };
  const mbu = m.get("manifest_body_url");
  if (mbu !== undefined && mbu !== null) {
    const link = parseLink(mbu, "manifest_body_url");
    out.manifestLink = {
      presigned_url: optStr(link, "presigned_url"),
      content_hash: optStr(link, "content_hash"),
      content_digest: optStr(link, "content_digest"),
    };
  }
  return out;
}

// placeManifestDocument completes the record with a fetched manifest document
// and its body, the port of Served.PlaceManifestDocument: the document goes to
// skill_raw for a skill and to frontmatter otherwise, framed as the fetched
// bytes. No other code in the SDK builds or completes a record.
export function placeManifestDocument(served: Served, doc: Uint8Array, body: Uint8Array): void {
  const name = served.record.type === SKILL_TYPE ? "skill_raw" : "frontmatter";
  served.record[name] = doc;
  served.record.manifest_body = body;
}

// BatchReference is a batch reference holding only the members step 2 reads
// for its class, content_digest included.
export type BatchReference =
  | { path: string; presigned_url: string; content_hash: string; content_digest: string }
  | { path: string; content_hash: string; inline: string; inline_base64: boolean; content_digest: string };

// BatchEntry is one element of a §7.6.2 batch body. served is set for an ok
// entry that decoded; error is the step 2 to 6 refusal of an ok entry.
export interface BatchEntry {
  status: string;
  id: string;
  members: Members;
  served?: Served;
  references: BatchReference[];
  lifecycle: Lifecycle;
  error?: RegistryError;
}

// readReference decodes one batch reference into the record's resource maps:
// seen takes its content hash and digests its content digest.
async function readReference(
  ref: unknown,
  i: number,
  seen: Map<string, string>,
  digests: Map<string, string>,
): Promise<BatchReference> {
  const where = `resources[${i}].`;
  if (!(ref instanceof Map)) throw malformed(`resources[${i}] is not an object`);
  const rawPath = ref.get("path");
  if (rawPath === undefined || rawPath === null) throw malformed(`resources[${i}] has no path`);
  const path = optStr(ref, "path", where);
  if (seen.has(path)) throw malformed(`resource ${JSON.stringify(path)} is named more than once`);
  const contentHash = optStr(ref, "content_hash", where);
  const url = optStr(ref, "presigned_url", where);
  const inline = optStr(ref, "inline", where);
  const b64 = optBool(ref, "inline_base64", where);
  const digest = optStr(ref, "content_digest", where);
  seen.set(path, contentHash);
  digests.set(path, digest);
  if (url) return { path, presigned_url: url, content_hash: contentHash, content_digest: digest };
  await checkLinked(bodyOf(inline, b64), contentHash, `resource ${JSON.stringify(path)}`, digest);
  return { path, content_hash: contentHash, inline, inline_base64: b64, content_digest: digest };
}

async function parseBatchEntry(m: Members): Promise<BatchEntry> {
  const id = m.get("id");
  const entry: BatchEntry = {
    status: "",
    id: typeof id === "string" ? id : "",
    members: m,
    references: [],
    lifecycle: lifecycleOf(m),
  };
  try {
    entry.status = optStr(m, "status");
    if (entry.status !== STATUS_OK) return entry;
    const served = readRecordMembers(m);
    const digests = served.record.resource_digests as Map<string, string>;
    const refs = optArray(m, "resources");
    for (let i = 0; i < refs.length; i++) {
      entry.references.push(await readReference(refs[i], i, served.record.resources, digests));
    }
    entry.served = served;
  } catch (e) {
    // Steps 2 to 6 refuse only with RegistryError; anything else is a defect
    // that must surface rather than become an entry refusal.
    if (!(e instanceof RegistryError)) throw e;
    entry.error = e;
    entry.references = [];
  }
  return entry;
}

// parseBatchResponse applies step 1 to a whole batch body and steps 2 to 6 to
// each ok entry, the port of version.ParseBatchResponse. A body that fails
// step 1, or whose top-level value is not an array of objects, is refused as a
// whole; an ok entry that fails a later step carries its refusal in
// BatchEntry.error.
export async function parseBatchResponse(bytes: Uint8Array): Promise<BatchEntry[]> {
  const v = decodeJsonText(bytes);
  if (!Array.isArray(v)) throw malformed("batch body is not an array");
  v.forEach((m, i) => {
    if (!(m instanceof Map)) throw malformed(`batch entry ${i} is not an object`);
  });
  const out: BatchEntry[] = [];
  for (const m of v as Members[]) out.push(await parseBatchEntry(m));
  return out;
}

// ---------------------------------------------------------------------------
// Manifest-body derivation.
// ---------------------------------------------------------------------------

// The port of pkg/manifest's frontmatter delimiter rule. It runs over a binary
// string holding one character per byte, so the match offsets are byte
// offsets; the delimiters are ASCII.
const FRONTMATTER_RE = /^---\r?\n[\s\S]*?\r?\n---\r?\n?([\s\S]*)$/;

function binaryString(bytes: Uint8Array): string {
  let s = "";
  const chunk = 0x8000;
  for (let i = 0; i < bytes.length; i += chunk) {
    s += String.fromCharCode(...bytes.subarray(i, i + chunk));
  }
  return s;
}

// manifestBodyOf derives the manifest body of a manifest document by the
// §4.7.10 rule: every byte after the closing --- with leading CR and LF bytes
// removed. A document with no frontmatter block has an empty body.
export function manifestBodyOf(doc: Uint8Array): Uint8Array {
  const m = FRONTMATTER_RE.exec(binaryString(doc));
  if (!m) return new Uint8Array(0);
  let start = doc.length - m[1].length;
  while (start < doc.length && (doc[start] === 0x0d || doc[start] === 0x0a)) start++;
  return doc.slice(start);
}

// ---------------------------------------------------------------------------
// §4.7.9 keys and envelope.
// ---------------------------------------------------------------------------

function unavailable(message: string): RegistryError {
  return new RegistryError(CODE_UNAVAILABLE, message);
}

// MLDSA_REQUIREMENT is the §7.6.3 runtime requirement of ML-DSA-87
// verification. It names the requirement and no policy, because the remedy is
// a runtime that verifies.
export const MLDSA_REQUIREMENT = "ML-DSA-87 verification needs Node 24.15.0 or a later Node 24 release, or Node 26 or later";

// MldsaRuntimeUnavailable is the refusal of a key set that holds an ML-DSA-87
// key on a runtime whose Web Crypto does not verify ML-DSA-87 under a context
// string (§7.6.3). Key resolution names its source and, unlike every other key
// failure, does not suggest turning verification off.
export class MldsaRuntimeUnavailable extends RegistryError {
  constructor() {
    super(
      CODE_UNAVAILABLE,
      `the verification key set holds an ML-DSA-87 key, and this runtime's Web Crypto does not verify ML-DSA-87 signatures under a context string; ${MLDSA_REQUIREMENT}`,
    );
    this.name = "MldsaRuntimeUnavailable";
  }
}

const MLDSA = { name: ALGORITHM_MLDSA87 };
const PROBE = encoder.encode("podium runtime check");

// mldsaAvailable reports whether Web Crypto verifies ML-DSA-87 under a context
// string: a signature made under one context verifies under it and not under
// another. It exercises the primitive rather than a version number, so a
// runtime that lacks the algorithm (Node 22) or ignores the context reads as
// unavailable.
//
// Spec: §7.6.3
export async function mldsaAvailable(): Promise<boolean> {
  try {
    const subtle = globalThis.crypto.subtle;
    const pair = (await subtle.generateKey(MLDSA, false, ["sign", "verify"])) as CryptoKeyPair;
    const sig = await subtle.sign(mldsaParams(CONTEXT_DELIVERY), pair.privateKey, PROBE as BufferSource);
    const same = await subtle.verify(mldsaParams(CONTEXT_DELIVERY), pair.publicKey, sig, PROBE as BufferSource);
    const other = await subtle.verify(mldsaParams(CONTEXT_ARTIFACT), pair.publicKey, sig, PROBE as BufferSource);
    return same && !other;
  } catch {
    return false;
  }
}

// requireMldsa throws MldsaRuntimeUnavailable when the runtime does not verify
// ML-DSA-87 under a context string.
export async function requireMldsa(): Promise<void> {
  if (!(await mldsaAvailable())) throw new MldsaRuntimeUnavailable();
}

// mldsaParams returns the Web Crypto parameters of an ML-DSA-87 operation
// under a FIPS 204 context string. The context member is outside the
// TypeScript DOM library's Algorithm type, hence the cast.
function mldsaParams(context: string): Algorithm {
  return { name: ALGORITHM_MLDSA87, context: encoder.encode(context) } as Algorithm;
}

// keyAlgorithm returns the §4.7.9 algorithm of a raw public key, told by its
// length.
export function keyAlgorithm(key: Uint8Array): KeyAlgorithm {
  return key.length === MLDSA87_PUBLIC_KEY_SIZE ? ALGORITHM_MLDSA87 : ALGORITHM_ED25519;
}

// decodeBytes decodes configured key material as pkg/sign does, with
// base64.StdEncoding, which skips CR and LF. The canonical rule applies only
// to served values.
function decodeBytes(text: string, kind: string): Uint8Array {
  const cleaned = text.trim().replace(/[\r\n]/g, "");
  if (cleaned.length % 4 !== 0 || !/^[A-Za-z0-9+/]*={0,2}$/.test(cleaned)) {
    throw unavailable(`decode ${kind} key: not standard base64`);
  }
  return Uint8Array.from(atob(cleaned), (c) => c.charCodeAt(0));
}

// decodePublicKey decodes a public key of either algorithm, the port of
// pkg/sign.ParsePublicKey.
function decodePublicKey(text: string, kind: string): Uint8Array {
  const raw = decodeBytes(text, kind);
  if (raw.length !== ED25519_PUBLIC_KEY_SIZE && raw.length !== MLDSA87_PUBLIC_KEY_SIZE) {
    throw unavailable(
      `${kind} key is ${raw.length} bytes, want ${ED25519_PUBLIC_KEY_SIZE} (Ed25519) or ${MLDSA87_PUBLIC_KEY_SIZE} (ML-DSA-87)`,
    );
  }
  return raw;
}

// parseVerifyKeyList decodes a PODIUM_SIGNATURE_VERIFY_KEY list of public
// keys, each an Ed25519 key of 32 bytes or an ML-DSA-87 key of 2592 bytes. An
// empty entry, a trailing comma included, and an entry that does not decode to
// either refuse the whole list with config.signature_provider_unavailable.
//
// Spec: §4.7.9 (Key formats)
export function parseVerifyKeyList(value: string): Uint8Array[] {
  return value.split(",").map((entry, i) => {
    if (!entry.trim()) throw unavailable(`entry ${i + 1} is empty`);
    return decodePublicKey(entry, "public");
  });
}

function bytesEqual(a: Uint8Array, b: Uint8Array): boolean {
  return compareBytes(a, b) === 0;
}

// derives reports whether a private value derives pub. An Ed25519 private key
// is the seed followed by its public half. An ML-DSA-87 seed derives its key
// pair by FIPS 204 key generation, which needs the ML-DSA-87 runtime; Web
// Crypto imports the seed and exports the public key in the JWK pub member.
async function derives(priv: Uint8Array, pub: Uint8Array): Promise<boolean> {
  if (priv.length === ED25519_PRIVATE_KEY_SIZE) return bytesEqual(priv.subarray(32), pub);
  await requireMldsa();
  const subtle = globalThis.crypto.subtle;
  const key = await subtle.importKey("raw-seed" as "raw", priv as BufferSource, MLDSA, true, ["sign"]);
  const jwk = (await subtle.exportKey("jwk", key)) as JsonWebKey & { pub?: string };
  const derived = Uint8Array.from(atob((jwk.pub ?? "").replace(/-/g, "+").replace(/_/g, "/")), (c) => c.charCodeAt(0));
  return bytesEqual(derived, pub);
}

// parseKeyFile parses the registry-managed key file and returns its
// verification key set: the public: key followed by each verify: key, each of
// either algorithm. A missing or repeated public: line, a repeated private:
// line, a private: value that is neither a 64-byte Ed25519 private key nor a
// 32-byte ML-DSA-87 seed, and a private: value that does not derive the
// public: key are refused; unknown prefixes are ignored, as
// pkg/sign.ParseKeyFile does.
//
// Spec: §4.7.9 (Key formats)
export async function parseKeyFile(text: string): Promise<Uint8Array[]> {
  let priv: Uint8Array | undefined;
  let pub: Uint8Array | undefined;
  const verify: Uint8Array[] = [];
  for (const raw of text.split("\n")) {
    const line = raw.trim();
    if (line.startsWith("private:")) {
      if (priv) throw unavailable('key file carries more than one "private:" line');
      priv = decodeBytes(line.slice("private:".length), "private");
      if (priv.length !== ED25519_PRIVATE_KEY_SIZE && priv.length !== MLDSA87_SEED_SIZE) {
        throw unavailable(
          `private key is ${priv.length} bytes, want ${ED25519_PRIVATE_KEY_SIZE} (Ed25519) or ${MLDSA87_SEED_SIZE} (ML-DSA-87 seed)`,
        );
      }
    } else if (line.startsWith("public:")) {
      if (pub) throw unavailable('key file carries more than one "public:" line');
      pub = decodePublicKey(line.slice("public:".length), "public");
    } else if (line.startsWith("verify:")) {
      verify.push(decodePublicKey(line.slice("verify:".length), "verify"));
    }
  }
  if (!pub) throw unavailable('key file carries no "public:" line');
  if (priv && !(await derives(priv, pub))) {
    throw unavailable('the "public:" line is not the public key of the "private:" line');
  }
  return [pub, ...verify];
}

// keyIdOf returns the §4.7.9 key_id of a raw public key of either algorithm.
export async function keyIdOf(publicKey: Uint8Array): Promise<string> {
  return hex((await sha256(publicKey)).subarray(0, 8));
}

function signatureInvalid(message: string): RegistryError {
  return new RegistryError(CODE_SIGNATURE_INVALID, message);
}

// envelopeMembers applies the §4.7.9 envelope rule and returns the key_id and
// the signature. It reads both members with Map.get by exact name, so a
// case-variant name is an ignored unknown member, and a null member is absent.
// No length check runs here: each algorithm's verification fails for a
// signature that is not its length (64 bytes for Ed25519, 4627 for
// ML-DSA-87), as pkg/sign decodes the envelope.
function envelopeMembers(envelope: string): { keyId: string; sig: Uint8Array } {
  try {
    const m = decodeJsonText(encoder.encode(envelope));
    if (!(m instanceof Map)) throw malformed("envelope is not an object");
    const s = m.get("signature");
    if (s === undefined || s === null) throw malformed("envelope has no signature");
    const sigText = optStr(m, "signature", "envelope member ");
    const keyId = optStr(m, "key_id", "envelope member ");
    return { keyId, sig: decodeBase64(sigText) };
  } catch (e) {
    throw signatureInvalid(`envelope: ${(e as Error).message}`);
  }
}

// SIGNED_DIGEST_DIGITS maps each tag the registry-managed verifier accepts to
// the digit count of its digest.
const SIGNED_DIGEST_DIGITS: ReadonlyArray<[string, number]> = [
  ["sha256:", 64],
  ["sha384:", 96],
];

// hashBytes returns the message a registry-managed signature covers for
// signedHash, the port of pkg/sign registryManagedMessage: exactly sha256:
// with 64 lowercase hexadecimal digits or sha384: with 96, decoded to 32 or
// 48 bytes. Every other value, an unknown tag, an uppercase digit, and a digit
// count that does not match the tag included, is refused with
// materialize.signature_invalid, so a signature over a value of one tag never
// verifies for the same digits under another.
function hashBytes(signedHash: string): Uint8Array {
  for (const [tag, digits] of SIGNED_DIGEST_DIGITS) {
    if (!signedHash.startsWith(tag)) continue;
    const h = signedHash.slice(tag.length);
    if (h.length !== digits || !/^[0-9a-f]*$/.test(h)) {
      throw signatureInvalid(
        `signed hash ${JSON.stringify(signedHash)} is not ${tag} followed by ${digits} lowercase hexadecimal digits`,
      );
    }
    return Uint8Array.from(h.match(/../g) as string[], (b) => parseInt(b, 16));
  }
  throw signatureInvalid(`signed hash ${JSON.stringify(signedHash)} does not start with sha256: or sha384:`);
}

// verifies verifies sig over digest under key with the key's own algorithm: an
// ML-DSA-87 key under context, an Ed25519 key with no context. A key the
// runtime cannot import or verify under verifies nothing.
async function verifies(key: Uint8Array, sig: Uint8Array, digest: Uint8Array, context: string): Promise<boolean> {
  const subtle = globalThis.crypto.subtle;
  try {
    if (keyAlgorithm(key) === ALGORITHM_MLDSA87) {
      const k = await subtle.importKey("raw-public" as "raw", key as BufferSource, MLDSA, false, ["verify"]);
      return await subtle.verify(mldsaParams(context), k, sig as BufferSource, digest as BufferSource);
    }
    const k = await subtle.importKey("raw", key as BufferSource, { name: ALGORITHM_ED25519 }, false, ["verify"]);
    return await subtle.verify({ name: ALGORITHM_ED25519 }, k, sig as BufferSource, digest as BufferSource);
  } catch {
    return false;
  }
}

// verifyEnvelope verifies a registry-managed envelope over signedHash
// (sha256:<hex> or sha384:<hex>) and returns the key_id of the key that
// verified it. The signed message is the 32-byte or 48-byte digest. Each key
// is tried under its own algorithm, an ML-DSA-87 key under the FIPS 204
// context of the signature's purpose. The key the envelope's key_id names is
// tried first and then every other key, because the key_id is
// unauthenticated. Every refusal is a RegistryError with
// materialize.signature_invalid; an empty key set is
// config.signature_provider_unavailable.
//
// Spec: §4.7.9
export async function verifyEnvelope(
  envelope: string,
  signedHash: string,
  keys: Uint8Array[],
  context = "",
): Promise<string> {
  if (keys.length === 0) throw unavailable("registry-managed key not configured");
  const { keyId, sig } = envelopeMembers(envelope);
  const digest = hashBytes(signedHash);
  const ids = await Promise.all(keys.map(keyIdOf));
  const order = keys.map((_, i) => i).sort((a, b) => Number(ids[a] !== keyId) - Number(ids[b] !== keyId));
  for (const i of order) {
    if (await verifies(keys[i], sig, digest, context)) return ids[i];
  }
  throw signatureInvalid("signature does not verify under any trusted key");
}

// deliveryAlgorithm returns the algorithm of the delivery signature a record
// version carries: ML-DSA-87 for version 4, and Ed25519 for version 3.
//
// Spec: §4.7.10 (Delivery signature envelope)
export function deliveryAlgorithm(recordVersion: number | undefined): KeyAlgorithm {
  return recordVersion === RECORD_V4 ? ALGORITHM_MLDSA87 : ALGORITHM_ED25519;
}

// verifyDeliverySignature verifies the delivery signature of a served record
// under the keys of its algorithm: a version 4 envelope only under the
// ML-DSA-87 keys of the set, under the delivery context, and a version 3
// envelope only under its Ed25519 keys, so a signature that a key of the other
// algorithm would verify is refused. A set that holds keys but none of the
// record's algorithm refuses with materialize.signature_invalid; this is the
// version 4 floor, under which a set with no Ed25519 key refuses version 3.
//
// Spec: §4.7.10 (Delivery signature envelope, Record version changes)
export async function verifyDeliverySignature(served: Served, keys: Uint8Array[]): Promise<string> {
  const version = served.record.record_version ?? RECORD_V3;
  const alg = deliveryAlgorithm(version);
  const narrowed = keys.filter((k) => keyAlgorithm(k) === alg);
  if (keys.length > 0 && narrowed.length === 0) {
    throw signatureInvalid(
      `a delivery record of version ${version} carries an ${alg} signature, and the verification key set holds no ${alg} key`,
    );
  }
  return verifyEnvelope(served.signature, served.hash, narrowed, alg === ALGORITHM_MLDSA87 ? CONTEXT_DELIVERY : "");
}

// Verification is a client's resolved §4.7.9 policy and verification key set,
// each key the raw public key (32 bytes for Ed25519, 2592 for ML-DSA-87).
export interface Verification {
  policy: VerifyPolicy;
  keys: Uint8Array[];
  // requireV4 refuses a record below version 4, whose signature is Ed25519:
  // the cnsa2 profile without a signing entry (§4.7.9).
  requireV4?: boolean;
}

// applyProfile is the cnsa2 rule of a resolved verification: under a policy
// above never without a signing entry, an Ed25519 key of the set is refused
// with config.crypto_profile_violation and the check requires version 4.
//
// Spec: §4.7.9, §7.6.3
export async function applyProfile(v: Verification, crypto: CryptoSettings): Promise<Verification> {
  if (v.policy === "never" || !crypto.strict("signing")) return v;
  for (const k of v.keys) {
    if (keyAlgorithm(k) === ALGORITHM_ED25519) {
      throw configViolation("signing", `the verification key set holds the Ed25519 key ${await keyIdOf(k)}`);
    }
  }
  return { ...v, requireV4: true };
}

// checkDelivery runs the §4.7.10 step 7 comparison and applies the §4.7.9
// policy. The comparison runs first and under every policy, so a record whose
// bytes were altered reports materialize.content_hash_mismatch whatever its
// signature.
export async function checkDelivery(served: Served, verification: Verification): Promise<void> {
  if (!served.hash) throw malformed("the response carries no delivery_hash");
  const got = await deliveryHash(served.record);
  if (got !== served.hash) throw malformed(`recomputed delivery hash ${got} does not match served ${served.hash}`);
  if (verification.policy === "never") return;
  // Spec: §4.7.9, §7.6.3 — under cnsa2 a client that verifies accepts only
  // version 4 records, refused before the signature check.
  if (verification.requireV4 && served.record.record_version !== RECORD_V4) {
    throw useViolation(
      "signing",
      `the cnsa2 profile refuses delivery record version ${served.record.record_version}, whose signature is Ed25519; the registry serves version 4 once its signing key is ML-DSA-87`,
    );
  }
  if (!served.signature) {
    throw new RegistryError(CODE_SIGNATURE_MISSING, `policy "${verification.policy}" requires a signature`);
  }
  await verifyDeliverySignature(served, verification.keys);
}
