// Sigstore trusted roots of the §4.7.11 consumer policy: a trusted root file
// of a policy instance, the file that PODIUM_ATTESTATION_TRUSTED_ROOT_FILE
// names, and the public-good root this release embeds. A root is checked when
// it loads, with no optional dependency, and converted to the trust material
// of @sigstore/verify on first use. Mirrors the load rules of
// sign.ParseAttestationRoot.

import { fileDigest } from "./record.js";
import { isObject, JsonSyntaxError, parseJson, type JsonValue } from "./json.js";
import { PUBLIC_GOOD_TRUSTED_ROOT } from "./public_good_root.js";

const ROOT_MEDIA_TYPES = [
  "application/vnd.dev.sigstore.trustedroot+json;version=0.1",
  "application/vnd.dev.sigstore.trustedroot+json;version=0.2",
];

// LogWindow is one transparency log of a root with the validity window of
// its key. An absent bound leaves that side open.
export interface LogWindow {
  logId: string;
  baseUrl: string;
  start?: Date;
  end?: Date;
}

// TrustedRoot is one checked trusted_root.json document.
export class TrustedRoot {
  private materialMemo?: unknown;

  constructor(
    readonly document: Record<string, unknown>,
    readonly digest: string,
    // logs maps the base64 log ID to its window; a log ID listed twice keeps
    // its last listing, as sigstore-go's map does.
    readonly logs: Map<string, LogWindow>,
    readonly listsTransparencyLog: boolean,
    readonly listsCertificateTransparency: boolean,
  ) {}

  // material returns the trust material of the root, built once with the
  // loaded library.
  material<T>(build: (doc: Record<string, unknown>) => T): T {
    this.materialMemo ??= build(this.document);
    return this.materialMemo as T;
  }
}

export class TrustedRootError extends Error {
  constructor(message: string) {
    super(message);
    this.name = "TrustedRootError";
  }
}

function plain(v: JsonValue): unknown {
  if (v instanceof Map) return Object.fromEntries([...v].map(([k, x]) => [k, plain(x)]));
  if (Array.isArray(v)) return v.map(plain);
  if (v !== null && typeof v === "object") return Number(v.raw);
  return v;
}

function arrayOf(m: Map<string, JsonValue>, name: string): Map<string, JsonValue>[] {
  const v = m.get(name);
  if (v === undefined || v === null) return [];
  if (!Array.isArray(v) || !v.every(isObject)) throw new TrustedRootError(`${name} is not an array of objects`);
  return v as Map<string, JsonValue>[];
}

function child(m: Map<string, JsonValue> | undefined, name: string): Map<string, JsonValue> | undefined {
  const v = m?.get(name);
  return isObject(v) ? v : undefined;
}

function dateOf(v: JsonValue | undefined, where: string): Date | undefined {
  if (v === undefined || v === null) return undefined;
  const d = typeof v === "string" ? new Date(v) : undefined;
  if (!d || Number.isNaN(d.getTime())) throw new TrustedRootError(`${where} is not a time`);
  return d;
}

function base64Bytes(v: JsonValue | undefined, where: string): Uint8Array {
  if (typeof v !== "string") throw new TrustedRootError(`${where} is not base64 text`);
  return Uint8Array.from(Buffer.from(v, "base64"));
}

// checkTimestampAuthority refuses an authority entry whose first certificate
// is a CA certificate: sigstore-go would then take the signing certificate
// from the token, and the SDK libraries take it from the root alone, so the
// entry would verify differently across consumers.
async function checkTimestampAuthority(entry: Map<string, JsonValue>, i: number): Promise<void> {
  const certs = arrayOf(child(entry, "certChain") ?? new Map(), "certificates");
  if (certs.length === 0) throw new TrustedRootError(`timestamp authority ${i} lists no certificate`);
  const { X509Certificate } = await import("node:crypto");
  let ca: boolean;
  try {
    ca = new X509Certificate(base64Bytes(certs[0].get("rawBytes"), "rawBytes")).ca;
  } catch {
    throw new TrustedRootError(`timestamp authority ${i}: its first certificate does not parse`);
  }
  if (ca) {
    throw new TrustedRootError(`timestamp authority ${i}: its first certificate is a CA certificate, not the authority's own`);
  }
}

// parseTrustedRoot checks one trusted_root.json document: one JSON value with
// a known media type, and timestamp authority entries that begin with the
// authority's own certificate. A document of one root per line, which
// `gh attestation trusted-root` writes, is refused: choosing a line would
// choose the root a bundle verifies under.
//
// Spec: §4.7.11 (Trusted root files, Timestamp authorities)
export async function parseTrustedRoot(raw: Uint8Array): Promise<TrustedRoot> {
  const text = new TextDecoder().decode(raw);
  let top: JsonValue;
  try {
    top = parseJson(text).value;
  } catch (e) {
    const lines = text.split("\n").filter((l) => l.trim() !== "");
    if (lines.length > 1 && lines.every((l) => { try { parseJson(l); return true; } catch { return false; } })) {
      throw new TrustedRootError(`the document holds ${lines.length} trusted roots, one per line; keep only the line of the instance`);
    }
    throw new TrustedRootError(`the document is not one JSON object: ${(e as JsonSyntaxError).message}`);
  }
  if (!isObject(top)) throw new TrustedRootError("the document is not a JSON object");
  const mt = top.get("mediaType");
  if (typeof mt !== "string" || !ROOT_MEDIA_TYPES.includes(mt)) {
    throw new TrustedRootError("the document names no trusted root media type");
  }
  const tsas = arrayOf(top, "timestampAuthorities");
  for (let i = 0; i < tsas.length; i++) await checkTimestampAuthority(tsas[i], i);
  arrayOf(top, "certificateAuthorities");
  const logs = new Map<string, LogWindow>();
  for (const log of arrayOf(top, "tlogs")) {
    const id = child(log, "logId")?.get("keyId");
    if (typeof id !== "string") throw new TrustedRootError("a transparency log has no log ID");
    const validFor = child(child(log, "publicKey"), "validFor");
    const baseUrl = log.get("baseUrl");
    logs.set(id, {
      logId: id,
      baseUrl: typeof baseUrl === "string" ? baseUrl : "",
      start: dateOf(validFor?.get("start"), "validFor.start"),
      end: dateOf(validFor?.get("end"), "validFor.end"),
    });
  }
  const ctlogs = arrayOf(top, "ctlogs");
  return new TrustedRoot(plain(top) as Record<string, unknown>, await fileDigest(raw), logs, logs.size > 0, ctlogs.length > 0);
}

// loadTrustedRootFile reads and checks the trusted root at path.
export async function loadTrustedRootFile(path: string): Promise<TrustedRoot> {
  const fs = await import("node:fs/promises");
  let raw: Uint8Array;
  try {
    raw = await fs.readFile(path);
  } catch (e) {
    throw new TrustedRootError(`read trusted root ${path}: ${(e as Error).message}`);
  }
  try {
    return await parseTrustedRoot(raw);
  } catch (e) {
    throw new TrustedRootError(`trusted root ${path}: ${(e as Error).message}`);
  }
}

let embedded: Promise<TrustedRoot> | undefined;

// embeddedPublicGoodRoot returns the public-good root of this release. The
// SDK makes no TUF request: @sigstore/verify carries no TUF client, so a
// client verifies public-good under this root or under the file that
// PODIUM_ATTESTATION_TRUSTED_ROOT_FILE names, and a bundle logged in a log
// shard newer than the release fails closed.
//
// Spec: §4.7.11 (Trusted roots of a consumer), §7.6.3
export function embeddedPublicGoodRoot(): Promise<TrustedRoot> {
  embedded ??= parseTrustedRoot(new TextEncoder().encode(PUBLIC_GOOD_TRUSTED_ROOT));
  return embedded;
}
