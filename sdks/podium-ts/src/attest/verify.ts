// Verification of §4.7.11 author attestation bundles with the Sigstore
// project's JavaScript libraries, @sigstore/verify, @sigstore/bundle, and
// @sigstore/protobuf-specs, which the client loads on first use. The
// libraries verify the chain, the times, the logs, and the signature. Podium
// code compares the media type, the envelope, and the statement before the
// library runs, and afterwards checks the log entry form, the log key window
// of each verified time, the code-signing usage of the leaf, and the issuer,
// identity, and binding members on the raw extensions of the leaf that the
// library verified. No identity policy is passed to the library, because
// @sigstore/verify 4.1.4 matches an identity as a regular expression without
// anchors. Mirrors pkg/sign/attestation*.go and pkg/sign/tlog_entry.go.

import type { AttestationPublicKey } from "./keys.js";
import { isObject, parseJsonBytes, stringMember, type JsonValue } from "./json.js";
import type { Instance, Signer } from "./policy.js";
import { validSubjectName } from "./record.js";
import type { TrustedRoot } from "./roots.js";

// The §4.7.11 refusal reasons, in the order the spec lists them.
export const REASONS = [
  "parse", "media_type", "payload", "reserved_subject", "timestamp_condition", "time", "chain",
  "certificate_timestamp", "log_entry", "signature", "issuer", "identity", "source_binding",
  "ref_binding", "predicate_type", "crypto_profile",
] as const;
export type Reason = (typeof REASONS)[number];

// laterReason returns whichever reason comes later in the §4.7.11 list.
export function laterReason(a: Reason | "", b: Reason): Reason {
  return a === "" || REASONS.indexOf(b) > REASONS.indexOf(a) ? b : a;
}

// AttestationRefusal is the refusal of one bundle, with its reason. Its
// message holds Podium's own text and no text from the bundle.
export class AttestationRefusal extends Error {
  constructor(readonly reason: Reason, detail: string) {
    super(`attestation bundle refused: ${reason}: ${detail}`);
    this.name = "AttestationRefusal";
  }
}

const refuse = (reason: Reason, detail: string) => new AttestationRefusal(reason, detail);

const MEDIA_TYPES = ["application/vnd.dev.sigstore.bundle.v0.3+json", "application/vnd.dev.sigstore.bundle+json;version=0.3"];
const IN_TOTO_PAYLOAD = "application/vnd.in-toto+json";
const STATEMENT_V1 = "https://in-toto.io/Statement/v1";
const SIGNED_AT = ".podium/signed-at/";

// ---------------------------------------------------------------------------
// The libraries.
// ---------------------------------------------------------------------------

/* eslint-disable @typescript-eslint/no-explicit-any */
export interface SigstoreLibrary {
  Verifier: any;
  toTrustMaterial: any;
  toSignedEntity: any;
  bundleFromJSON: any;
  TrustedRoot: any;
}
/* eslint-enable @typescript-eslint/no-explicit-any */

let library: Promise<SigstoreLibrary> | undefined;

function exported<T>(mod: Record<string, unknown>, name: string): T {
  const v = (mod[name] ?? (mod.default as Record<string, unknown> | undefined)?.[name]) as T | undefined;
  if (v === undefined) throw new Error(`the module exports no ${name}`);
  return v;
}

// LIBRARY_VERSIONS are the exact releases of the Sigstore libraries whose
// behaviour §4.7.11 and the design rely on: the identity matching, the
// timestamp handling, and the authority limits. @sigstore/core is the one
// that @sigstore/verify resolves. The design measured @sigstore/verify 4.1.3
// and @sigstore/core 4.0.1. A comparison of their dist trees with 4.1.4 and
// 4.0.2 found those behaviours unchanged. The later releases add stricter
// Ed25519 point checks, verify an Ed25519 message signature over the whole
// artifact where 4.1.3 refused every such signature, pass SHA-256 explicitly
// when an ECDSA or RSA key is verified with no digest named, and convert an
// ArrayBuffer to a Uint8Array before hashing it. Podium refuses a bundle that
// is not a DSSE envelope before the library runs, so the message-signature
// change does not reach it. A new release moves here only after the same
// comparison, together with the package.json pins and the documents that name
// the versions.
export const LIBRARY_VERSIONS: Record<string, string> = {
  "@sigstore/verify": "4.1.4",
  "@sigstore/bundle": "5.0.1",
  "@sigstore/protobuf-specs": "0.5.2",
  "@sigstore/core": "4.0.2",
};

// installedVersion returns the version of the package name as resolve finds
// it, read from the package.json above its entry point, because a package
// can withhold its package.json from its exports.
async function installedVersion(resolve: (id: string) => string, name: string): Promise<string> {
  const fs = await import("node:fs/promises");
  const path = await import("node:path");
  let dir = path.dirname(resolve(name));
  for (;;) {
    try {
      const pkg = JSON.parse(await fs.readFile(path.join(dir, "package.json"), "utf-8")) as { name?: string; version?: string };
      if (pkg.name === name) return pkg.version ?? "";
    } catch {
      // keep walking up
    }
    const parent = path.dirname(dir);
    if (parent === dir) return "";
    dir = parent;
  }
}

// checkLibraryVersions refuses Sigstore libraries of other releases than
// LIBRARY_VERSIONS names, @sigstore/core included, which the package cannot
// pin for its consumers through @sigstore/verify's own range.
export async function checkLibraryVersions(base: string = import.meta.url): Promise<void> {
  const { createRequire } = await import("node:module");
  const req = createRequire(base);
  const verifyReq = createRequire(req.resolve("@sigstore/verify"));
  for (const [name, want] of Object.entries(LIBRARY_VERSIONS)) {
    const resolve = name === "@sigstore/core" ? verifyReq.resolve : req.resolve;
    const got = await installedVersion(resolve, name);
    if (got !== want) throw new Error(`${name} is ${got || "not installed"}, and the SDK verifies with ${want}`);
  }
}

// loadSigstore loads the optional Sigstore libraries once. A failure is
// returned to every later call, so a client that cannot load them refuses
// each check alike.
//
// Spec: §7.6.3
export function loadSigstore(): Promise<SigstoreLibrary> {
  library ??= (async () => {
    await checkLibraryVersions();
    const specs = ["@sigstore/verify", "@sigstore/bundle", "@sigstore/protobuf-specs"];
    const [verify, bundle, protobuf] = (await Promise.all(specs.map((s) => import(s)))) as Record<string, unknown>[];
    return {
      Verifier: exported(verify, "Verifier"),
      toTrustMaterial: exported(verify, "toTrustMaterial"),
      toSignedEntity: exported(verify, "toSignedEntity"),
      bundleFromJSON: exported(bundle, "bundleFromJSON"),
      TrustedRoot: exported(protobuf, "TrustedRoot"),
    };
  })();
  return library;
}

// ---------------------------------------------------------------------------
// The statement.
// ---------------------------------------------------------------------------

export interface Subject {
  name?: string;
  digest: Map<string, string>;
}

export interface Statement {
  predicateType: string;
  subjects: Subject[];
}

// lists reports whether the statement lists a subject named name whose
// sha256 member equals hexDigest, 64 lowercase hex digits, and whose sha384
// member, when it carries one, equals hexDigest2, the /2 form. Every digest
// the verifier recognizes must match, so a sha384 member of another form or
// value matches nothing, and so does any sha384 member when hexDigest2 is
// empty. A name that breaks the subject name character rule matches nothing.
//
// Spec: §4.7.6, §4.7.11 (Subject digest)
export function lists(st: Statement, name: string, hexDigest: string, hexDigest2 = ""): boolean {
  if (!validSubjectName(name) || !/^[0-9a-f]{64}$/.test(hexDigest)) return false;
  return st.subjects.some((s) => {
    if (s.name !== name || s.digest.get("sha256") !== hexDigest) return false;
    const second = s.digest.get("sha384");
    return second === undefined || (hexDigest2 !== "" && /^[0-9a-f]{96}$/.test(second) && second === hexDigest2);
  });
}

function parseSubject(v: JsonValue): Subject | undefined {
  if (!isObject(v)) return undefined;
  const name = v.get("name");
  if (name !== undefined && name !== null && typeof name !== "string") return undefined;
  const digest = v.get("digest");
  if (!isObject(digest) || digest.size === 0) return undefined;
  const out = new Map<string, string>();
  for (const [alg, d] of digest) {
    if (typeof d !== "string") return undefined;
    out.set(alg, d);
  }
  return { name: typeof name === "string" ? name : undefined, digest: out };
}

// parseStatement reads a payload as an in-toto Statement v1 under the JSON
// rule, by exact member name, refusing an object that names one member twice.
//
// Spec: §4.7.11 (Bundle format)
export function parseStatement(payload: Uint8Array): Statement {
  let parsed;
  try {
    parsed = parseJsonBytes(payload);
  } catch {
    throw refuse("payload", "the payload fails the JSON rule");
  }
  if (parsed.duplicate) throw refuse("payload", "an object of the payload names one member twice");
  const top = parsed.value;
  if (!isObject(top) || top.get("_type") !== STATEMENT_V1) throw refuse("payload", "the payload is not an in-toto Statement v1");
  const predicateType = stringMember(top, "predicateType");
  if (!predicateType) throw refuse("payload", "the statement has no predicate type");
  const raw = top.get("subject");
  if (!Array.isArray(raw) || raw.length === 0) throw refuse("payload", "the statement has no subject array");
  const subjects = raw.map(parseSubject);
  if (subjects.some((s) => s === undefined)) throw refuse("payload", "a statement subject is malformed");
  return { predicateType, subjects: subjects as Subject[] };
}

// ---------------------------------------------------------------------------
// The bundle.
// ---------------------------------------------------------------------------

/* eslint-disable @typescript-eslint/no-explicit-any */
interface ParsedBundle {
  bundle: any;
  envelope: { payloadType: string; payload: Uint8Array; signatures: unknown[] };
}

// parseBundle applies the bundle conditions: the JSON rule, the version 0.3
// media type read by exact member name before the library runs, the
// library's parse, and a DSSE envelope of the in-toto type with exactly one
// signature.
function parseBundle(lib: SigstoreLibrary, raw: Uint8Array): ParsedBundle {
  let parsed;
  try {
    parsed = parseJsonBytes(raw);
  } catch {
    throw refuse("parse", "the bundle fails the JSON rule");
  }
  if (parsed.duplicate) throw refuse("parse", "an object of the bundle names one member twice");
  const top = parsed.value;
  const mt = isObject(top) ? top.get("mediaType") : undefined;
  if (typeof mt !== "string" || !MEDIA_TYPES.includes(mt)) {
    throw refuse("media_type", "the mediaType member names no accepted bundle version");
  }
  checkBundleMembers(top as JsonValue);
  // The envelope is read by exact member name before the library parses the
  // bundle, so its refusal names the envelope whatever the library checks.
  const env = (top as Map<string, JsonValue>).get("dsseEnvelope");
  if (!isObject(env)) throw refuse("payload", "the bundle carries no DSSE envelope");
  if (env.get("payloadType") !== IN_TOTO_PAYLOAD) throw refuse("payload", "the DSSE payload type is not the in-toto type");
  const sigs = env.get("signatures");
  if (!Array.isArray(sigs) || sigs.length !== 1) throw refuse("payload", "the DSSE envelope does not carry exactly one signature");
  let bundle: any;
  try {
    bundle = lib.bundleFromJSON(JSON.parse(new TextDecoder().decode(raw)));
  } catch {
    throw refuse("parse", "the bundle is not a valid version 0.3 bundle");
  }
  const envelope = bundle.content?.dsseEnvelope;
  if (bundle.content?.$case !== "dsseEnvelope" || envelope.signatures.length !== 1) {
    throw refuse("payload", "the bundle carries no DSSE envelope with one signature");
  }
  return { bundle, envelope };
}

// BUNDLE_SCHEMA lists the members of each message of a version 0.3 bundle
// by their JSON names, and the message each member holds. Go's protojson
// refuses an unknown member, a member given twice, and two members of one
// oneof, and the JavaScript decoder ignores them, so Podium code refuses
// them before the library reads the bundle (§4.7.11 Bundle format).
type Shape = { [member: string]: Shape | "scalar" | [Shape | "scalar"] };
const CHECKPOINT: Shape = { envelope: "scalar" };
const INCLUSION_PROOF: Shape = { logIndex: "scalar", rootHash: "scalar", treeSize: "scalar", hashes: ["scalar"], checkpoint: CHECKPOINT };
const TLOG_ENTRY: Shape = {
  logIndex: "scalar",
  logId: { keyId: "scalar" },
  kindVersion: { kind: "scalar", version: "scalar" },
  integratedTime: "scalar",
  inclusionPromise: { signedEntryTimestamp: "scalar" },
  inclusionProof: INCLUSION_PROOF,
  canonicalizedBody: "scalar",
};
const CERTIFICATE: Shape = { rawBytes: "scalar" };
const BUNDLE_SCHEMA: Shape = {
  mediaType: "scalar",
  verificationMaterial: {
    publicKey: { hint: "scalar" },
    x509CertificateChain: { certificates: [CERTIFICATE] },
    certificate: CERTIFICATE,
    tlogEntries: [TLOG_ENTRY],
    timestampVerificationData: { rfc3161Timestamps: [{ signedTimestamp: "scalar" }] },
  },
  dsseEnvelope: { payload: "scalar", payloadType: "scalar", signatures: [{ sig: "scalar", keyid: "scalar" }] },
  messageSignature: { messageDigest: { algorithm: "scalar", digest: "scalar" }, signature: "scalar" },
};
const ONEOFS: Array<[Shape, string[]]> = [
  [BUNDLE_SCHEMA, ["dsseEnvelope", "messageSignature"]],
  [BUNDLE_SCHEMA.verificationMaterial as Shape, ["publicKey", "x509CertificateChain", "certificate"]],
];

function checkShape(v: JsonValue, shape: Shape | "scalar" | [Shape | "scalar"], where: string): void {
  if (v === null) return;
  if (shape === "scalar") {
    if (isObject(v) || Array.isArray(v)) throw refuse("parse", `${where} is not a scalar`);
    return;
  }
  if (Array.isArray(shape)) {
    if (!Array.isArray(v)) throw refuse("parse", `${where} is not an array`);
    v.forEach((x, i) => checkShape(x, shape[0], `${where}[${i}]`));
    return;
  }
  if (!isObject(v)) throw refuse("parse", `${where} is not an object`);
  for (const [k, x] of v) {
    if (!Object.hasOwn(shape, k)) throw refuse("parse", `${where} holds the member ${JSON.stringify(k)}, which a bundle does not hold`);
    checkShape(x, shape[k], `${where}.${k}`);
  }
  for (const [s, members] of ONEOFS) {
    if (s === shape && members.filter((m) => v.has(m) && v.get(m) !== null).length > 1) {
      throw refuse("parse", `${where} holds more than one of ${members.join(", ")}`);
    }
  }
}

// checkBundleMembers applies BUNDLE_SCHEMA to a parsed bundle.
function checkBundleMembers(top: JsonValue): void {
  checkShape(top, BUNDLE_SCHEMA, "the bundle");
}

// libraryReason maps a VerificationError of @sigstore/verify to the reason
// of the condition it reports. The library checks its conditions in its own
// order, so the reason can differ from the Go verifier's, which §4.7.11
// admits for an SDK.
function libraryReason(e: any): Reason {
  const code = typeof e?.code === "string" ? e.code : "";
  const message = typeof e?.message === "string" ? e.message : "";
  if (code === "TIMESTAMP_ERROR") return "time";
  if (code === "CERTIFICATE_ERROR") return /SCT/.test(message) ? "certificate_timestamp" : "chain";
  if (code.startsWith("TLOG")) return "log_entry";
  return "signature";
}
/* eslint-enable @typescript-eslint/no-explicit-any */

// ---------------------------------------------------------------------------
// DER.
// ---------------------------------------------------------------------------

interface Tlv {
  tag: number;
  content: Uint8Array;
  end: number;
}

// readTlv reads one DER element of definite length at off.
function readTlv(b: Uint8Array, off: number): Tlv | undefined {
  if (off + 2 > b.length) return undefined;
  const tag = b[off];
  let len = b[off + 1];
  let p = off + 2;
  if (len & 0x80) {
    const n = len & 0x7f;
    if (n === 0 || n > 4 || p + n > b.length) return undefined;
    len = 0;
    for (let i = 0; i < n; i++) len = len * 256 + b[p + i];
    p += n;
  }
  if (p + len > b.length) return undefined;
  return { tag, content: b.subarray(p, p + len), end: p + len };
}

// utf8StringOf returns the content of a value that is exactly one DER
// UTF8String holding valid UTF-8, or undefined.
function utf8StringOf(value: Uint8Array): string | undefined {
  const t = readTlv(value, 0);
  if (!t || t.tag !== 0x0c || t.end !== value.length) return undefined;
  try {
    return new TextDecoder("utf-8", { fatal: true, ignoreBOM: true }).decode(t.content);
  } catch {
    return undefined;
  }
}

// oidText renders the content of a DER OBJECT IDENTIFIER in dotted form.
function oidText(content: Uint8Array): string {
  const out: number[] = [];
  let v = 0;
  for (const byte of content) {
    v = v * 128 + (byte & 0x7f);
    if (byte & 0x80) continue;
    if (out.length === 0) {
      const first = v < 80 ? Math.floor(v / 40) : 2;
      out.push(first, v - first * 40);
    } else {
      out.push(v);
    }
    v = 0;
  }
  return out.join(".");
}

const OID = {
  issuerV2: "1.3.6.1.4.1.57264.1.8",
  sourceRepository: "1.3.6.1.4.1.57264.1.12",
  sourceRepositoryDigest: "1.3.6.1.4.1.57264.1.13",
  sourceRepositoryRef: "1.3.6.1.4.1.57264.1.14",
  sourceRepositoryId: "1.3.6.1.4.1.57264.1.15",
  sourceRepositoryOwner: "1.3.6.1.4.1.57264.1.16",
  sourceRepositoryOwnerId: "1.3.6.1.4.1.57264.1.17",
  subjectAltName: "2.5.29.17",
  extKeyUsage: "2.5.29.37",
  codeSigning: "1.3.6.1.5.5.7.3.3",
};

// CertificateFields are the §4.7.11 values of a verified leaf, read from the
// raw extension values. A field the leaf does not carry is undefined.
export interface CertificateFields {
  issuer: string;
  identity: string;
  identityIsURI: boolean;
  sourceRepository?: string;
  sourceRepositoryDigest?: string;
  sourceRepositoryRef?: string;
  sourceRepositoryId?: string;
  sourceRepositoryOwner?: string;
  sourceRepositoryOwnerId?: string;
}

type Extensions = Map<string, Uint8Array[]>;

function extensionsOf(oids: Array<{ oid: { id: number[] }; value: Uint8Array }>): Extensions {
  const out: Extensions = new Map();
  for (const o of oids) {
    const k = o.oid.id.join(".");
    out.set(k, [...(out.get(k) ?? []), new Uint8Array(o.value)]);
  }
  return out;
}

// checkCodeSigning requires the leaf's extended key usage to list code
// signing itself; a leaf with no such extension, or with the any-purpose
// usage alone, lists none. @sigstore/verify does not read the extension.
function checkCodeSigning(ext: Extensions): void {
  const values = ext.get(OID.extKeyUsage) ?? [];
  if (values.length !== 1) throw refuse("chain", "the leaf's extended key usage does not list code signing");
  const seq = readTlv(values[0], 0);
  const usages: string[] = [];
  if (seq && seq.tag === 0x30) {
    for (let off = 0; off < seq.content.length; ) {
      const t = readTlv(seq.content, off);
      if (!t) break;
      if (t.tag === 0x06) usages.push(oidText(t.content));
      off = t.end;
    }
  }
  if (!usages.includes(OID.codeSigning)) throw refuse("chain", "the leaf's extended key usage does not list code signing");
}

// sanIdentity returns the one email or URI name of the subject alternative
// name extension.
function sanIdentity(values: Uint8Array[] | undefined): { identity: string; isURI: boolean } {
  if (!values || values.length !== 1) throw refuse("identity", "the subject alternative name is absent or occurs twice");
  const seq = readTlv(values[0], 0);
  if (!seq || seq.tag !== 0x30 || seq.end !== values[0].length) throw refuse("identity", "the subject alternative name does not parse");
  const name = readTlv(seq.content, 0);
  if (!name) throw refuse("identity", "the subject alternative name holds no name");
  if (name.end !== seq.content.length) throw refuse("identity", "the subject alternative name holds more than one name");
  if (name.tag !== 0x81 && name.tag !== 0x86) {
    throw refuse("identity", "the subject alternative name is neither an email address nor a URI");
  }
  return { identity: new TextDecoder().decode(name.content), isURI: name.tag === 0x86 };
}

// readCertificateFields reads the §4.7.11 fields from the raw extensions the
// library returned for the leaf it verified. A leaf with no Issuer (V2)
// extension, a subject alternative name that is not exactly one email or URI
// name, or a field extension that occurs twice or holds no single DER
// UTF8String is refused whatever the signer.
//
// Spec: §4.7.11 (Identity comparison, Certificate fields)
function readCertificateFields(ext: Extensions): CertificateFields {
  const one = (oid: string, reason: Reason): string | undefined => {
    const values = ext.get(oid);
    if (!values) return undefined;
    const s = values.length === 1 ? utf8StringOf(values[0]) : undefined;
    if (s === undefined) throw refuse(reason, "a certificate field is malformed or occurs twice");
    return s;
  };
  const issuer = one(OID.issuerV2, "issuer");
  if (issuer === undefined) throw refuse("issuer", "the certificate carries no Issuer (V2) extension");
  const { identity, isURI } = sanIdentity(ext.get(OID.subjectAltName));
  return {
    issuer,
    identity,
    identityIsURI: isURI,
    sourceRepository: one(OID.sourceRepository, "source_binding"),
    sourceRepositoryDigest: one(OID.sourceRepositoryDigest, "source_binding"),
    sourceRepositoryId: one(OID.sourceRepositoryId, "source_binding"),
    sourceRepositoryOwner: one(OID.sourceRepositoryOwner, "source_binding"),
    sourceRepositoryOwnerId: one(OID.sourceRepositoryOwnerId, "source_binding"),
    sourceRepositoryRef: one(OID.sourceRepositoryRef, "ref_binding"),
  };
}

// ---------------------------------------------------------------------------
// Log entries.
// ---------------------------------------------------------------------------

function base64Of(b: Uint8Array): string {
  return Buffer.from(b).toString("base64");
}

// checkLogEntry binds a log entry to the bundle by its form: the kind and
// version read from the signed body equal the kindVersion label, a Rekor v1
// body leads to a checkpoint whose origin is "<host> - <tree ID>", and a
// Rekor v2 body is hashedrekord 0.0.2 under a checkpoint whose origin is the
// host of the log's baseUrl. Each verified time lies inside the validity
// window of the log's key.
//
// Spec: §4.7.11 (Log entries)
/* eslint-disable @typescript-eslint/no-explicit-any */
function checkLogEntry(entry: any, root: TrustedRoot, times: Date[]): void {
  let body: JsonValue;
  try {
    body = parseJsonBytes(new Uint8Array(entry.canonicalizedBody)).value;
  } catch {
    throw refuse("log_entry", "the log entry body does not parse");
  }
  const kind = isObject(body) ? stringMember(body, "kind") : undefined;
  const apiVersion = isObject(body) ? stringMember(body, "apiVersion") : undefined;
  if (kind === undefined || apiVersion === undefined) throw refuse("log_entry", "the log entry body names no kind or apiVersion");
  if (entry.kindVersion?.kind !== kind || entry.kindVersion?.version !== apiVersion) {
    throw refuse("log_entry", "the kindVersion label differs from the signed body");
  }
  const envelope: string = entry.inclusionProof?.checkpoint?.envelope ?? "";
  if (envelope === "") throw refuse("log_entry", "the entry carries no checkpoint");
  const origin = envelope.split("\n")[0];
  const log = root.logs.get(base64Of(new Uint8Array(entry.logId?.keyId ?? [])));
  if (!log) throw refuse("log_entry", "the entry names no log of the trusted root");
  const v2 = apiVersion === "0.0.2" && (kind === "hashedrekord" || kind === "dsse");
  if (!v2 && !/^\S+ - [0-9]+$/.test(origin)) throw refuse("log_entry", "a Rekor v1 body under a checkpoint of another form");
  if (v2) {
    if (kind !== "hashedrekord") throw refuse("log_entry", "a Rekor v2 body other than hashedrekord 0.0.2");
    let host = "";
    try {
      host = new URL(log.baseUrl).hostname;
    } catch {
      host = "";
    }
    if (host === "" || origin !== host) throw refuse("log_entry", "a Rekor v2 body under a checkpoint whose origin is not the log's host");
  }
  for (const t of times) {
    if ((log.start && t < log.start) || (log.end && t > log.end)) {
      throw refuse("time", "a verified time falls outside the log key's validity window");
    }
  }
}

// ---------------------------------------------------------------------------
// Verification.
// ---------------------------------------------------------------------------

// Verified is a bundle that met every acceptance condition that does not
// depend on a signer.
export interface Verified {
  statement: Statement;
  // instance is the instance a certificate-signed bundle verified under,
  // empty for a key-signed bundle.
  instance: string;
  // key is the identifier of the key a key-signed bundle verified under.
  key: string;
  fields?: CertificateFields;
  // attestedTime is the earliest verified time, or the signed time of a
  // key-signed bundle that lists one.
  attestedTime?: Date;
}

function trustMaterialOf(lib: SigstoreLibrary, root: TrustedRoot): unknown {
  return root.material((doc) => lib.toTrustMaterial(lib.TrustedRoot.fromJSON(doc)));
}

// verifiedTimes returns the times the library verified: the signing time of
// each RFC 3161 timestamp and, when integratedTime holds (an instance with a
// transparency log whose timestamp option is optional), the integrated time
// of an entry that carries a signed entry timestamp.
function verifiedTimes(entity: any, integratedTime: boolean): Date[] {
  const out: Date[] = [];
  for (const t of entity.timestamps) {
    if (t.$case === "timestamp-authority") out.push(t.timestamp.signingTime);
    else if (integratedTime && t.tlogEntry.inclusionPromise) out.push(new Date(Number(t.tlogEntry.integratedTime) * 1000));
  }
  return out.sort((a, b) => a.getTime() - b.getTime());
}

// verifyCertificateBundle applies the acceptance conditions that do not
// depend on a signer to a certificate-signed bundle under an instance.
//
// Spec: §4.7.11 (Acceptance conditions)
export async function verifyCertificateBundle(raw: Uint8Array, inst: Instance): Promise<Verified> {
  const lib = await loadSigstore();
  return refusingMalformed(() => verifyCertificateWith(lib, raw, inst));
}

// refusingMalformed turns an error that a malformed member of a bundle
// raises inside the library, which is no VerificationError, into a refusal
// of that bundle, so it never escapes the check of one bundle.
async function refusingMalformed(fn: () => Promise<Verified>): Promise<Verified> {
  try {
    return await fn();
  } catch (err) {
    if (err instanceof AttestationRefusal) throw err;
    throw refuse("parse", "a member of the bundle is malformed");
  }
}

async function verifyCertificateWith(lib: SigstoreLibrary, raw: Uint8Array, inst: Instance): Promise<Verified> {
  const { bundle, envelope } = parseBundle(lib, raw);
  const statement = parseStatement(new Uint8Array(envelope.payload));
  if (statement.subjects.some((s) => s.name?.startsWith(SIGNED_AT))) {
    throw refuse("reserved_subject", "the statement lists a subject under .podium/signed-at/");
  }
  if (bundle.verificationMaterial?.content?.$case === "publicKey") {
    throw refuse("issuer", "the bundle is key-signed, and the signer names an issuer and an identity");
  }
  let entity: any;
  try {
    entity = lib.toSignedEntity(bundle);
  } catch {
    throw refuse("parse", "the leaf certificate or a timestamp does not parse");
  }
  const verifier = new lib.Verifier(trustMaterialOf(lib, inst.root), {
    tlogThreshold: inst.transparencyLog ? 1 : 0,
    ctlogThreshold: inst.certificateTransparency || inst.root.listsCertificateTransparency ? 1 : 0,
    timestampThreshold: 1,
  });
  let signer: any;
  try {
    signer = verifier.verify(entity);
  } catch (e) {
    throw refuse(libraryReason(e), "the library refused the bundle");
  }
  // Spec: §4.7.11 (Timestamp option) — under required the integrated time
  // of a signed entry timestamp is no verified time.
  const times = verifiedTimes(entity, inst.transparencyLog && !inst.timestampRequired);
  if (times.length === 0) throw refuse("time", "the bundle carries no verified time");
  for (const entry of bundle.verificationMaterial.tlogEntries) checkLogEntry(entry, inst.root, times);
  const ext = extensionsOf(signer.identity?.oids ?? []);
  checkCodeSigning(ext);
  return { statement, instance: inst.name, key: "", fields: readCertificateFields(ext), attestedTime: times[0] };
}

// keySignedTime applies the signed-time rule to a key-signed statement: at
// most one subject under .podium/signed-at/, of the form
// .podium/signed-at/<seconds>, and one whenever the statement lists a layer
// subject. It returns the signed time.
//
// Spec: §4.7.11 (Key-based signers)
function keySignedTime(st: Statement): Date | undefined {
  const names = st.subjects.map((s) => s.name ?? "").filter((n) => n.startsWith(SIGNED_AT));
  const layer = st.subjects.some((s) => s.name === ".podium/layer" || (s.name ?? "").startsWith(".podium/layer/"));
  if (names.length > 1) throw refuse("reserved_subject", "the key-signed statement lists more than one signed-time subject");
  if (names.length === 1) {
    const digits = names[0].slice(SIGNED_AT.length);
    if (!/^[1-9][0-9]{0,10}$/.test(digits)) throw refuse("reserved_subject", "the signed-time subject is not of the signed-time form");
    return new Date(Number(digits) * 1000);
  }
  if (layer) throw refuse("reserved_subject", "the key-signed statement lists a layer subject and no signed-time subject");
  return undefined;
}

// verifyKeySignedBundle applies the conditions of a key-based signer: the
// bundle, envelope, and statement conditions, the signed-time rule, a public
// key hint and no certificate, no log entry, and a DSSE signature that
// verifies under the signer's key. The library parses the bundle, and Podium
// code verifies the signature, so a timestamp the bundle carries, which lies
// outside the signed bytes, is never read, and the key is the signer's
// whatever the hint names.
//
// Spec: §4.7.11 (Key-based signers)
export async function verifyKeySignedBundle(raw: Uint8Array, key: AttestationPublicKey): Promise<Verified> {
  const lib = await loadSigstore();
  return refusingMalformed(() => verifyKeyWith(lib, raw, key));
}

async function verifyKeyWith(lib: SigstoreLibrary, raw: Uint8Array, key: AttestationPublicKey): Promise<Verified> {
  const { bundle, envelope } = parseBundle(lib, raw);
  const vm = bundle.verificationMaterial;
  if (vm?.content?.$case !== "publicKey") {
    throw refuse("signature", "the bundle is signed under a certificate, and a key-based signer accepts a key-signed bundle alone");
  }
  const statement = parseStatement(new Uint8Array(envelope.payload));
  const signedAt = keySignedTime(statement);
  if ((vm.tlogEntries ?? []).length > 0) throw refuse("log_entry", "the key-signed bundle carries a log entry");
  const payload = new Uint8Array(envelope.payload);
  const pae = Buffer.concat([Buffer.from(`DSSEv1 ${IN_TOTO_PAYLOAD.length} ${IN_TOTO_PAYLOAD} ${payload.length} `), payload]);
  if (!(await verifyKeySignature(key, new Uint8Array(envelope.signatures[0].sig), pae))) {
    throw refuse("signature", "the signature does not verify under the signer's public key");
  }
  return { statement, instance: "", key: key.id, attestedTime: signedAt };
}

// verifyKeySignature verifies a DSSE signature over the pre-authentication
// encoding under the algorithm of the signer's key, in Podium code: ECDSA
// over the SHA-256 digest under a P-256 key and over the SHA-384 digest under
// a P-384 key, through node:crypto, and pure ML-DSA-87 with the empty context
// through Web Crypto. @sigstore/verify refuses a P-384 key with SHA-384, so
// no key-signed bundle goes through it. The bundle names no algorithm, so a
// signature of another digest or another context verifies under no key; a
// key the runtime cannot import verifies nothing.
//
// Spec: §4.7.11 (Key-based signers)
async function verifyKeySignature(key: AttestationPublicKey, sig: Uint8Array, pae: Uint8Array): Promise<boolean> {
  try {
    if (key.algorithm === "ML-DSA-87") {
      const subtle = globalThis.crypto.subtle;
      const k = await subtle.importKey("spki", key.der as BufferSource, { name: "ML-DSA-87" }, false, ["verify"]);
      return await subtle.verify({ name: "ML-DSA-87" }, k, sig as BufferSource, pae as BufferSource);
    }
    const { createPublicKey, verify } = await import("node:crypto");
    const publicKey = createPublicKey({ key: Buffer.from(key.der), format: "der", type: "spki" });
    const hash = key.algorithm === "ECDSA P-384" ? "sha384" : "sha256";
    return verify(hash, pae, { key: publicKey, dsaEncoding: "der" }, sig);
  } catch {
    return false;
  }
}
/* eslint-enable @typescript-eslint/no-explicit-any */

// acceptsSigner applies the identity comparison and the source and ref
// bindings of a signer to a verified bundle, byte for byte. A key-based
// signer accepts only a bundle that verified under its key, and a
// certificate signer accepts no key-signed bundle.
//
// Spec: §4.7.11 (Identity comparison, Source binding, Ref binding)
export function acceptsSigner(v: Verified, s: Signer): void {
  if (s.publicKey) {
    if (v.key !== s.publicKey.id) throw refuse("signature", "the bundle did not verify under the signer's public key");
    return;
  }
  const f = v.fields;
  if (v.key !== "" || !f) throw refuse("issuer", "the bundle is key-signed, and the signer names an issuer and an identity");
  if (s.issuer === "" || f.issuer !== s.issuer) throw refuse("issuer", "the certificate issuer differs from the signer's");
  if (s.identity === "" || f.identity !== s.identity) throw refuse("identity", "the certificate identity differs from the signer's");
  const bound = s.sourceRepository || s.sourceRepositoryOwner || s.sourceRepositoryId || s.sourceRepositoryOwnerId;
  if (f.identityIsURI && !bound && !s.anySource) throw refuse("source_binding", "the signer has a URI identity and names no source binding");
  const pairs: Array<[string, string | undefined]> = [
    [s.sourceRepository, f.sourceRepository],
    [s.sourceRepositoryOwner, f.sourceRepositoryOwner],
    [s.sourceRepositoryId, f.sourceRepositoryId],
    [s.sourceRepositoryOwnerId, f.sourceRepositoryOwnerId],
  ];
  for (const [want, got] of pairs) {
    if (want !== "" && got !== want) throw refuse("source_binding", "a source binding member is absent or differs");
  }
  if (s.sourceRepositoryRef !== "") {
    if (f.sourceRepositoryRef !== s.sourceRepositoryRef) throw refuse("ref_binding", "the source repository ref is absent or differs");
  } else if (bound && !s.anyRef) {
    throw refuse("ref_binding", "the signer has a source binding and names no ref binding");
  }
}
