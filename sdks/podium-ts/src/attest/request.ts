// The §4.7.11 well-formed rule, the §4.2 portable-name rule, and the request
// binding of a registry-served record, with the §4.7.6 pin parser they read a
// pin with. Every client runs them, under every attestation mode and with no
// policy file, so this module loads no optional dependency. Mirrors
// pkg/attest/request.go, pkg/attest/portable.go, and pkg/version.ParsePin.

import { C, CODE_REQUEST_MISMATCH, fail } from "./failure.js";

const WINDOWS_DEVICES = new Set([
  "CON", "PRN", "AUX", "NUL", "CONIN$", "CONOUT$",
  "COM0", "COM1", "COM2", "COM3", "COM4", "COM5", "COM6", "COM7", "COM8", "COM9",
  "LPT0", "LPT1", "LPT2", "LPT3", "LPT4", "LPT5", "LPT6", "LPT7", "LPT8", "LPT9",
]);
const SUPERSCRIPT_DIGITS = new Set(["¹", "²", "³"]);

// hfsIgnored reports whether HFS+ ignores the code point when it compares
// names.
export function hfsIgnored(cp: number): boolean {
  return (
    (cp >= 0x200c && cp <= 0x200f) || (cp >= 0x202a && cp <= 0x202e) || (cp >= 0x206a && cp <= 0x206f) || cp === 0xfeff
  );
}

// isControl reports whether the code point is a control character of the
// well-formed rule: U+0000 to U+001F and U+007F to U+009F.
export function isControl(cp: number): boolean {
  return cp <= 0x1f || (cp >= 0x7f && cp <= 0x9f);
}

function codePoints(s: string): number[] {
  return Array.from(s, (c) => c.codePointAt(0) as number);
}

// isWellFormedText reports whether s holds no unpaired surrogate, which is
// the form of a string that UTF-8 can encode.
export function isWellFormedText(s: string): boolean {
  return !/[\uD800-\uDBFF](?![\uDC00-\uDFFF])|(?<![\uD800-\uDBFF])[\uDC00-\uDFFF]/.test(s);
}

// trimTrailing returns s without the run of trailing characters that keep
// matches. It scans once from the end; an anchored-at-end regular
// expression such as / +$/ retries from every start and takes quadratic
// time on a long run that does not reach the end of s.
function trimTrailing(s: string, keep: (c: string) => boolean): string {
  let end = s.length;
  while (end > 0 && keep(s[end - 1])) end--;
  return s.slice(0, end);
}

// isWindowsDevice reports whether seg is a Windows device name in any letter
// case, alone or followed by zero or more spaces and then "." or ":" and any
// further text, which Windows opens as the device.
function isWindowsDevice(seg: string): boolean {
  let base = seg;
  const cut = seg.search(/[.:]/);
  if (cut >= 0) base = seg.slice(0, cut);
  base = trimTrailing(base, (c) => c === " ");
  const upper = base.toUpperCase();
  if (WINDOWS_DEVICES.has(upper)) return true;
  for (const prefix of ["COM", "LPT"]) {
    if (upper.startsWith(prefix) && SUPERSCRIPT_DIGITS.has(upper.slice(prefix.length))) return true;
  }
  return false;
}

// isShortName reports whether seg has the 8.3 short-name form: a part before
// the first "." of at most 8 code points that ends in "~" and one or more
// ASCII digits, and at most one "." with at most 3 code points after it.
function isShortName(seg: string): boolean {
  const dot = seg.indexOf(".");
  const base = dot >= 0 ? seg.slice(0, dot) : seg;
  if (dot >= 0) {
    const ext = seg.slice(dot + 1);
    if (ext.includes(".") || codePoints(ext).length > 3) return false;
  }
  if (codePoints(base).length > 8) return false;
  const digits = trimTrailing(base, (c) => c >= "0" && c <= "9");
  return digits.length < base.length && digits.endsWith("~");
}

// isPortableName reports whether seg, one segment of a canonical ID or of a
// resource path, is a §4.2 portable name, which every file system a consumer
// can write to stores and opens as itself.
//
// Spec: §4.2
export function isPortableName(seg: string): boolean {
  if (seg.endsWith(".") || seg.endsWith(" ")) return false;
  if (/[<>:"|?*]/.test(seg)) return false;
  if (codePoints(seg).some(hfsIgnored)) return false;
  return !isWindowsDevice(seg) && !isShortName(seg);
}

// nonPortableSegment returns the first segment of p that is not a portable
// name, or undefined.
export function nonPortableSegment(p: string): string | undefined {
  return p.split("/").find((seg) => !isPortableName(seg));
}

function onWindows(): boolean {
  return globalThis.process?.platform === "win32";
}

// segmentViolation returns why one segment of a requested ID (isID) or of a
// resource path breaks the well-formed rule, or "" when it meets it. An ID
// also refuses a segment that begins with "." and an "@", which no canonical
// ID holds and which would let a requested ID spell the versioned subject
// name of another artifact.
export function segmentViolation(seg: string, isID: boolean): string {
  if (seg === "") return "holds an empty segment";
  if (!isWellFormedText(seg)) return "is not valid UTF-8";
  if (seg.includes("\\")) return "holds a backslash";
  if (codePoints(seg).some(isControl)) return "holds a control character";
  if (seg === "." || seg === "..") return `holds the segment ${JSON.stringify(seg)}`;
  if (isID && seg.startsWith(".")) return "holds a segment that begins with .";
  if (isID && seg.includes("@")) return "holds @";
  if (!isPortableName(seg)) return `holds the segment ${JSON.stringify(seg)}, which is not a portable name`;
  return "";
}

function pathFormViolation(p: string, isID: boolean): string {
  if (p === "") return "is empty";
  if (p.startsWith("/")) return "begins with /";
  if (!isID && onWindows() && /^[A-Za-z]:/.test(p)) return "begins with a volume name";
  for (const seg of p.split("/")) {
    const why = segmentViolation(seg, isID);
    if (why) return why;
  }
  return "";
}

// checkRequestedID applies the well-formed rule to a requested ID. A client
// calls it before it sends the request, under every mode.
//
// Spec: §4.7.11 (Well-formed requests and records)
export function checkRequestedID(id: string): void {
  const why = pathFormViolation(id, true);
  if (why) throw fail(CODE_REQUEST_MISMATCH, C.idForm, `the requested ID ${why}`);
}

// checkResourcePath applies the well-formed rule to one resource path of a
// served record.
//
// Spec: §4.7.11 (Well-formed requests and records)
export function checkResourcePath(p: string): void {
  const why = pathFormViolation(p, false);
  if (why) throw fail(CODE_REQUEST_MISMATCH, C.resourcePath, `a resource path ${why}`);
}

// compareUtf8 orders two strings by their UTF-8 bytes, which is Go's string
// order; a default JavaScript sort compares UTF-16 code units.
export function compareUtf8(a: string, b: string): number {
  const ea = new TextEncoder().encode(a);
  const eb = new TextEncoder().encode(b);
  const n = Math.min(ea.length, eb.length);
  for (let i = 0; i < n; i++) if (ea[i] !== eb[i]) return ea[i] - eb[i];
  return ea.length - eb.length;
}

// checkRecordPaths applies checkResourcePath to every resource path in
// ascending order, so a refusal names the same path on every run.
export function checkRecordPaths(paths: Iterable<string>): void {
  for (const p of [...paths].sort(compareUtf8)) checkResourcePath(p);
}

// ---------------------------------------------------------------------------
// §4.7.6 pins.
// ---------------------------------------------------------------------------

export type Pin =
  | { kind: "latest" }
  | { kind: "content"; hash: string }
  | { kind: "digest"; hash: string }
  | { kind: "auto"; value: string }
  | { kind: "exact" | "minor" | "major"; numbers: bigint[] };

const INT64_MIN = -9223372036854775808n;
const INT64_MAX = 9223372036854775807n;

// atoi is Go's strconv.Atoi on a 64-bit target: an optional sign and ASCII
// digits whose value fits an int64.
function atoi(s: string): bigint | undefined {
  if (!/^[+-]?[0-9]+$/.test(s)) return undefined;
  const v = BigInt(s);
  return v < INT64_MIN || v > INT64_MAX ? undefined : v;
}

// isAutoVersion reports whether v is a registry-assigned 0.0.0-auto.<N>
// version with an N that fits an int64.
export function isAutoVersion(v: string): boolean {
  const m = /^0\.0\.0-auto\.(0|[1-9][0-9]*)$/.exec(v);
  return m !== null && BigInt(m[1]) <= INT64_MAX;
}

// isSemver reports whether v has the major.minor.patch form.
export function isSemver(v: string): boolean {
  return /^[0-9]+\.[0-9]+\.[0-9]+$/.test(v);
}

// parsePin reads a pin as the registry's pin parser reads it, and returns
// undefined for a pin that names no version a registry can serve. A sha256:
// pin is a content pin and a sha384: pin a content-digest pin.
//
// Spec: §4.2, §4.7.6
export function parsePin(s: string): Pin | undefined {
  if (s === "") return { kind: "latest" };
  if (isAutoVersion(s)) return { kind: "auto", value: s };
  if (s.startsWith("sha256:")) {
    const hash = s.slice("sha256:".length);
    return /^[0-9a-fA-F]{64}$/.test(hash) ? { kind: "content", hash } : undefined;
  }
  if (s.startsWith("sha384:")) {
    const hash = s.slice("sha384:".length);
    return /^[0-9a-fA-F]{96}$/.test(hash) ? { kind: "digest", hash } : undefined;
  }
  const parts = s.split(".");
  if (parts.length === 2) {
    const major = atoi(parts[0]);
    return parts[1] === "x" && major !== undefined ? { kind: "major", numbers: [major] } : undefined;
  }
  if (parts.length !== 3) return undefined;
  const major = atoi(parts[0]);
  const minor = atoi(parts[1]);
  if (major === undefined || minor === undefined) return undefined;
  if (parts[2] === "x") return { kind: "minor", numbers: [major, minor] };
  const patch = atoi(parts[2]);
  return patch === undefined ? undefined : { kind: "exact", numbers: [major, minor, patch] };
}

// ---------------------------------------------------------------------------
// The request binding.
// ---------------------------------------------------------------------------

// Request is what a client asked a registry for: the requested ID as it sent
// it, the pin as it sent it, empty for latest, and the raw layer ID it named,
// empty or absent when it named none. requireLayerVerification is the
// client's §4.7.10 layer verification setting.
export interface Request {
  id: string;
  pin: string;
  layer?: string;
  requireLayerVerification?: boolean;
}

// ServedIdentity is what the binding reads from a served record. recordVersion
// is the §4.7.10 record version, 4, 3, or 2, absent read as 2; layer is the
// layer a version 3 or version 4 record frames.
export interface ServedIdentity {
  id: string;
  version: string;
  contentHash: string;
  contentDigest?: string;
  recordVersion?: number;
  layer?: string;
}

// The §4.7.10 delivery record versions. Version 3 and version 4 frame the
// serving layer, and every rule that names a version 3 record applies to
// version 4.
export const RECORD_V2 = 2;
export const RECORD_V3 = 3;
export const RECORD_V4 = 4;

// requiresRecordV3 reports whether the binding refuses a version 2 record for
// req: the request names a layer, or the client requires layer verification.
//
// Spec: §4.7.10 (Record version negotiation), §4.7.11 (Request binding)
export function requiresRecordV3(req: Request): boolean {
  return !!req.layer || !!req.requireLayerVerification;
}

// bindLayer applies the two layer conditions of the binding. A version 2
// record attests no layer, so a request that needs one refuses it, and the
// message names the cause: a registry before 0.8.0, which serves no version
// 3 record.
//
// Spec: §4.7.10 (Record version negotiation, Layer verification setting),
// §4.7.11 (Request binding)
function bindLayer(req: Request, served: ServedIdentity): void {
  if (requiresRecordV3(req) && served.recordVersion !== RECORD_V3 && served.recordVersion !== RECORD_V4) {
    throw fail(
      CODE_REQUEST_MISMATCH,
      C.deliveryRecord,
      "the registry served a version 2 delivery record, which attests no layer; a registry serves no version 3 record when it runs a release before 0.8.0 or when a party on the network path removed the request header",
      { served: RECORD_V2, required: RECORD_V3 },
    );
  }
  if (req.layer && (served.layer ?? "") !== req.layer) {
    throw fail(CODE_REQUEST_MISMATCH, C.layer, "the served layer differs from the requested layer");
  }
}

function refuseVersion(detail: string): never {
  throw fail(CODE_REQUEST_MISMATCH, C.version, detail);
}

// bindNumbers requires served to have the major.minor.patch form and its
// first numbers to equal the pin's by value.
function bindNumbers(served: string, want: bigint[]): void {
  if (want.some((v) => v < 0n)) refuseVersion("the pin holds a negative number and names no version");
  if (!isSemver(served)) refuseVersion("the served version does not have the major.minor.patch form");
  const got = served.split(".").map((p) => BigInt(p));
  want.forEach((v, i) => {
    if (got[i] !== v) refuseVersion("the served version does not meet the pin");
  });
}

// bindRequest applies the request binding to a record the §4.7.10 procedure
// verified: the served ID equals the requested ID byte for byte, the served
// version or content hash meets the pin as the registry's own pin rule reads
// it, the record is of version 3 where the request names a layer or the
// client requires layer verification, and a version 3 record frames the layer
// the request names. No mode reduces a failure to a warning.
//
// Spec: §4.7.11 (Request binding)
export function bindRequest(req: Request, served: ServedIdentity): void {
  if (served.id !== req.id) {
    throw fail(CODE_REQUEST_MISMATCH, C.id, "the served ID differs from the requested ID");
  }
  bindPin(req, served);
  bindLayer(req, served);
}

// bindPin compares the served version or content hash with the request's pin.
function bindPin(req: Request, served: ServedIdentity): void {
  const pin = parsePin(req.pin);
  if (!pin) refuseVersion("the pin names no version a registry can serve");
  switch (pin.kind) {
    case "latest":
      return;
    case "content":
      if (served.contentHash !== "sha256:" + pin.hash.toLowerCase()) {
        throw fail(CODE_REQUEST_MISMATCH, C.contentHash, "the served content hash differs from the content pin");
      }
      return;
    case "digest":
      // Spec: §4.7.11 (Request binding) — a version 2 record carries no
      // content digest, so it answers no sha384: pin.
      if (served.recordVersion !== RECORD_V3 && served.recordVersion !== RECORD_V4) {
        throw fail(
          CODE_REQUEST_MISMATCH,
          C.contentDigest,
          "a sha384: content pin needs a delivery record of version 3 or later, and the registry served a version 2 record, which carries no content digest",
        );
      }
      if (served.contentDigest !== "sha384:" + pin.hash.toLowerCase()) {
        throw fail(CODE_REQUEST_MISMATCH, C.contentDigest, "the served content digest differs from the content pin");
      }
      return;
    case "auto":
      if (served.version !== pin.value) refuseVersion("the served version differs from the registry-assigned pin");
      return;
    default:
      bindNumbers(served.version, pin.numbers);
  }
}

// BatchOptions are the per-ID layer_pins of a §7.6.2 batch request and the
// client's §4.7.10 layer verification setting.
export interface BatchOptions {
  layerPins?: Record<string, string>;
  requireLayerVerification?: boolean;
}

// bindBatch applies the rule for batch entries to the ok entries of a §7.6.2
// response. requested lists the IDs of the request, an ID once for each time
// the request lists it, and pins maps an ID to its version_pins value; an
// entry's requested layer is its layerPins value. It returns one error for
// each entry, undefined for an entry that answers the request. An entry whose
// id the request does not list, and each entry whose id occurs in more
// entries than the request lists it, fail with the constraint batch_entry.
//
// Spec: §4.7.11 (Batch entries), §7.6.2
export function bindBatch(
  requested: string[],
  pins: Record<string, string>,
  entries: ServedIdentity[],
  opts: BatchOptions = {},
): Array<Error | undefined> {
  const layerPins = opts.layerPins ?? {};
  const want = new Map<string, number>();
  for (const id of requested) want.set(id, (want.get(id) ?? 0) + 1);
  const got = new Map<string, number>();
  for (const e of entries) got.set(e.id, (got.get(e.id) ?? 0) + 1);
  return entries.map((e) => {
    const w = want.get(e.id) ?? 0;
    if (w === 0 || (got.get(e.id) ?? 0) > w) {
      return fail(CODE_REQUEST_MISMATCH, C.batchEntry, "the entry answers no requested ID, or repeats one");
    }
    try {
      bindRequest(
        {
          id: e.id,
          pin: Object.hasOwn(pins, e.id) ? pins[e.id] : "",
          layer: Object.hasOwn(layerPins, e.id) ? layerPins[e.id] : "",
          requireLayerVerification: opts.requireLayerVerification,
        },
        e,
      );
      return undefined;
    } catch (err) {
      return err as Error;
    }
  });
}
