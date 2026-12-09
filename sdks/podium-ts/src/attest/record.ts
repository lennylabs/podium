// The record steps of the §4.7.11 attestation check, steps 2 to 7, and the
// §4.7.6 package digest and layer digest they compute. The steps read bytes
// and JSON and parse no YAML. Mirrors pkg/attest/record.go,
// pkg/attest/digest.go, pkg/attest/subject.go, and ReadReferences.

import { manifestBodyOf } from "../delivery.js";
import { synthesizedSkillDocument } from "../skill_document.js";
import { C, CODE_ATTESTATION_INVALID, CODE_ATTESTATION_MISMATCH, fail } from "./failure.js";
import { compareUtf8, isAutoVersion, isSemver } from "./request.js";

const encoder = new TextEncoder();

const PACKAGE_DIGEST_TAG = "podium/package-digest/1";
const LAYER_DIGEST_TAG = "podium/layer-digest/1";
// The /2 forms frame the same values under SHA-384 (§4.7.6 SHA-384 forms).
export const PACKAGE_DIGEST_TAG_2 = "podium/package-digest/2";
export const LAYER_DIGEST_TAG_2 = "podium/layer-digest/2";
const SKILL_TYPE = "skill";
const ARTIFACT_FILE = "ARTIFACT.md";
const SKILL_FILE = "SKILL.md";
const RESERVED_PREFIX = ".podium/";
const MAX_REFERENCES = 16;

// The record a check reads: the fields of a §4.7.10 delivery record, each
// served text or the bytes of a fetched manifest document, and the content
// hash of each resource path.
export interface CheckedRecord {
  id: string;
  version: string;
  type: string;
  content_hash: string;
  sensitivity: string | Uint8Array;
  frontmatter: string | Uint8Array;
  manifest_body: string | Uint8Array;
  skill_raw: string | Uint8Array;
  resources: Map<string, string>;
  // record_version is the §4.7.10 record version, absent read as 2, and
  // layer the layer a version 3 or version 4 record frames; the request binding reads
  // both. content_digest and resource_digests are the content digest and the
  // resource content digests such a record frames, which the request binding
  // of a sha384: pin and the /2 package digest read.
  record_version?: number;
  layer?: string;
  content_digest?: string;
  resource_digests?: Map<string, string>;
}

export function bytesOf(v: string | Uint8Array): Uint8Array {
  return typeof v === "string" ? encoder.encode(v) : v;
}

function hex(bytes: Uint8Array): string {
  return Array.from(bytes, (b) => b.toString(16).padStart(2, "0")).join("");
}

export async function sha256(bytes: Uint8Array): Promise<Uint8Array> {
  return new Uint8Array(await crypto.subtle.digest("SHA-256", bytes as BufferSource));
}

// fileDigest returns sha256: and the lowercase hex digest of the bytes.
export async function fileDigest(bytes: Uint8Array): Promise<string> {
  return "sha256:" + hex(await sha256(bytes));
}

// fileDigest2 returns sha384: and the lowercase hex SHA-384 digest of the
// bytes, the file digest the /2 forms frame.
export async function fileDigest2(bytes: Uint8Array): Promise<string> {
  return "sha384:" + hex(new Uint8Array(await crypto.subtle.digest("SHA-384", bytes as BufferSource)));
}

// frame returns the §4.7.6 framing of the parts: each part's length as an
// 8-byte big-endian number followed by its bytes.
function frame(parts: Uint8Array[]): Uint8Array {
  const out = new Uint8Array(parts.reduce((n, p) => n + 8 + p.length, 0));
  const view = new DataView(out.buffer);
  let off = 0;
  for (const p of parts) {
    view.setBigUint64(off, BigInt(p.length), false);
    out.set(p, off + 8);
    off += 8 + p.length;
  }
  return out;
}

function entryParts(entries: Map<string, string>): Uint8Array[] {
  const out: Uint8Array[] = [];
  for (const p of [...entries.keys()].sort(compareUtf8)) {
    out.push(encoder.encode(p), encoder.encode(entries.get(p) as string));
  }
  return out;
}

// ResolvedFields are the resolved fields a package digest frames.
export interface ResolvedFields {
  type: string | Uint8Array;
  sensitivity: string | Uint8Array;
  deprecated: boolean;
  replacedBy: string | Uint8Array;
}

// packageDigestSerialization returns the §4.7.6 serialization of a package:
// the tag, the resolution state, the resolved fields of a resolved package,
// and each entry path with its file digest, in ascending UTF-8 path order.
// entries maps a path to its sha256:<hex> file digest, or for the /2 form,
// with tag PACKAGE_DIGEST_TAG_2, to its sha384:<hex> file digest.
//
// Spec: §4.7.6
export function packageDigestSerialization(
  fields: ResolvedFields | undefined,
  entries: Map<string, string>,
  tag: string = PACKAGE_DIGEST_TAG,
): Uint8Array {
  const parts: Uint8Array[] = [encoder.encode(tag)];
  if (fields) {
    parts.push(
      encoder.encode("resolved"),
      bytesOf(fields.type),
      bytesOf(fields.sensitivity),
      encoder.encode(String(fields.deprecated)),
      bytesOf(fields.replacedBy),
    );
  } else {
    parts.push(encoder.encode("unresolved"));
  }
  return frame([...parts, ...entryParts(entries)]);
}

// packageDigest returns the §4.7.6 package digest, sha256:<hex>.
export async function packageDigest(fields: ResolvedFields | undefined, entries: Map<string, string>): Promise<string> {
  return fileDigest(packageDigestSerialization(fields, entries));
}

// packageDigest2 returns the /2 form of the §4.7.6 package digest,
// sha384:<hex>, of a package whose entries map each path to its sha384:<hex>
// file digest.
//
// Spec: §4.7.6 (SHA-384 forms)
export async function packageDigest2(fields: ResolvedFields | undefined, entries384: Map<string, string>): Promise<string> {
  return fileDigest2(packageDigestSerialization(fields, entries384, PACKAGE_DIGEST_TAG_2));
}

// layerDigestSerialization returns the §4.7.6 serialization of a layer: the
// tag, the decimal number of subjects, each subject's name and package
// digest in ascending UTF-8 name order, and each layer file's path and
// digest in ascending UTF-8 path order.
//
// With tag LAYER_DIGEST_TAG_2, each digest is the /2 form.
//
// Spec: §4.7.6
export function layerDigestSerialization(
  subjects: Array<{ name: string; digest: string }>,
  files: Map<string, string>,
  tag: string = LAYER_DIGEST_TAG,
): Uint8Array {
  const sorted = [...subjects].sort((a, b) => compareUtf8(a.name, b.name));
  const parts: Uint8Array[] = [encoder.encode(tag), encoder.encode(String(sorted.length))];
  for (const s of sorted) parts.push(encoder.encode(s.name), encoder.encode(s.digest));
  return frame([...parts, ...entryParts(files)]);
}

// ---------------------------------------------------------------------------
// Subject names.
// ---------------------------------------------------------------------------

// excludedSubjectCodePoint reports whether a code point is excluded from a
// subject name: a control character, a white space character that an
// ECMAScript reader splits or trims on, or a backslash.
export function excludedSubjectCodePoint(cp: number): boolean {
  if (cp <= 0x20 || (cp >= 0x7f && cp <= 0xa0) || (cp >= 0x2000 && cp <= 0x200a)) return true;
  return [0x5c, 0x1680, 0x2028, 0x2029, 0x202f, 0x205f, 0x3000, 0xfeff].includes(cp);
}

// validSubjectName applies the §4.7.6 subject name character rule.
export function validSubjectName(name: string): boolean {
  if (name === "" || /[\uD800-\uDFFF]/.test(name.replace(/[\uD800-\uDBFF][\uDC00-\uDFFF]/g, ""))) return false;
  return !Array.from(name, (c) => c.codePointAt(0) as number).some(excludedSubjectCodePoint);
}

// subjectName returns the subject name of an ID at an authored version, or
// undefined for an ID that has no subject name: one that breaks the
// character rule, lies under .podium/, or holds an @.
//
// Spec: §4.7.6
export function subjectName(id: string, authoredVersion: string): string | undefined {
  if (id === "" || !validSubjectName(id) || id.startsWith(RESERVED_PREFIX) || id.includes("@")) return undefined;
  return isSemver(authoredVersion) ? `${id}@${authoredVersion}` : id;
}

// ---------------------------------------------------------------------------
// Steps 2 to 7.
// ---------------------------------------------------------------------------

// Lifecycle is the pair of §4.7.4 members a check frames.
export interface Lifecycle {
  deprecated: boolean;
  replacedBy: string;
}

// readLifecycle reads deprecated and replaced_by from the exact-name members
// of a served response under the §4.7.10 step 2 member rules. A deprecated
// that is not a boolean or a replaced_by that is not a string is
// derived_field.
//
// Spec: §4.7.11 (Attestation check, step 3)
export function readLifecycle(members: Map<string, unknown>): Lifecycle {
  const d = members.get("deprecated");
  const r = members.get("replaced_by");
  if (d !== undefined && d !== null && typeof d !== "boolean") {
    throw fail(CODE_ATTESTATION_MISMATCH, C.derivedField, "the deprecated member is not a boolean");
  }
  if (r !== undefined && r !== null && typeof r !== "string") {
    throw fail(CODE_ATTESTATION_MISMATCH, C.derivedField, "the replaced_by member is not a string");
  }
  return { deprecated: d === true, replacedBy: typeof r === "string" ? r : "" };
}

function isEmpty(v: string | Uint8Array): boolean {
  return v.length === 0;
}

function bytesEqual(a: Uint8Array, b: Uint8Array): boolean {
  return a.length === b.length && a.every((x, i) => x === b[i]);
}

// checkDocumentSlots applies step 2: no resource at ARTIFACT.md, no resource
// at SKILL.md in a skill, and no served SKILL.md that is not empty in a
// record of another type.
//
// Spec: §4.7.11 (Attestation check, step 2)
export function checkDocumentSlots(rec: CheckedRecord): void {
  const slot = (detail: string) => fail(CODE_ATTESTATION_MISMATCH, C.documentSlot, detail);
  if (rec.resources.has(ARTIFACT_FILE)) throw slot("the record carries a resource at the path ARTIFACT.md");
  if (rec.type === SKILL_TYPE) {
    if (rec.resources.has(SKILL_FILE)) throw slot("the skill carries a resource at the path SKILL.md");
    return;
  }
  if (!isEmpty(rec.skill_raw)) throw slot("a record of a type other than skill carries a SKILL.md document");
}

// checkManifestBody applies the body rule of step 3: the served body is the
// §4.7.10 derivation of the served SKILL.md for a skill and of the served
// ARTIFACT.md otherwise; for a skill whose served SKILL.md is empty the body
// is empty or the derivation of the ARTIFACT.md document.
//
// Spec: §4.7.11 (Attestation check, step 3)
export function checkManifestBody(rec: CheckedRecord): void {
  const skillWithDoc = rec.type === SKILL_TYPE && !isEmpty(rec.skill_raw);
  const doc = bytesOf(skillWithDoc ? rec.skill_raw : rec.frontmatter);
  const body = bytesOf(rec.manifest_body);
  const emptySkill = rec.type === SKILL_TYPE && isEmpty(rec.skill_raw) && body.length === 0;
  if (!bytesEqual(body, manifestBodyOf(doc)) && !emptySkill) {
    throw fail(CODE_ATTESTATION_MISMATCH, C.derivedField, "the manifest body differs from its derivation");
  }
}

// isSynthesizedDocument applies step 4: whether the served ARTIFACT.md of a
// skill equals the §4.3.4 synthesized document for the served version.
//
// Spec: §4.7.11 (Attestation check, step 4), §4.3.4
export function isSynthesizedDocument(rec: CheckedRecord): boolean {
  if (rec.type !== SKILL_TYPE) return false;
  try {
    return bytesEqual(encoder.encode(synthesizedSkillDocument(rec.version)), bytesOf(rec.frontmatter));
  } catch {
    return false;
  }
}

const RESOURCE_HASH = /^sha256:[0-9a-f]{64}$/;
const RESOURCE_DIGEST = /^sha384:[0-9a-f]{96}$/;

// Candidate is one package digest candidate of step 5 in both forms: the /1
// form and the /2 form, empty when the record yields none.
export interface Candidate {
  digest: string;
  digest2: string;
}

// packageDigestCandidates applies step 5: the package digests the record can
// carry, in ascending order, at most four. Candidates that omit ARTIFACT.md
// are added when step 4 found the synthesized document, and candidates with
// an empty replaced_by when the served one is not empty.
//
// Spec: §4.7.11 (Attestation check, step 5), §4.7.6
export async function packageDigestCandidates(rec: CheckedRecord, life: Lifecycle): Promise<string[]> {
  return (await packageDigestPairs(rec, life)).map((c) => c.digest);
}

// recordEntries384 returns the sha384: digest of each file a record frames:
// each resource path's resource content digest, a non-empty SKILL.md, and the
// served ARTIFACT.md document. It returns undefined for a version 2 record,
// which frames no resource content digest, and for a record with a path whose
// resource content digest is absent or not sha384: and 96 lowercase
// hexadecimal digits, so no /2 form is computed for it.
//
// Spec: §4.7.11 (Attestation check, step 5)
async function recordEntries384(rec: CheckedRecord): Promise<{ entries: Map<string, string>; doc: string } | undefined> {
  if (rec.record_version !== 3 && rec.record_version !== 4) return undefined;
  const entries = new Map<string, string>();
  for (const p of rec.resources.keys()) {
    const d = rec.resource_digests?.get(p) ?? "";
    if (!RESOURCE_DIGEST.test(d)) return undefined;
    entries.set(p, d);
  }
  if (!isEmpty(rec.skill_raw)) entries.set(SKILL_FILE, await fileDigest2(bytesOf(rec.skill_raw)));
  return { entries, doc: await fileDigest2(bytesOf(rec.frontmatter)) };
}

// packageDigestPairs applies step 5 as packageDigestCandidates does and also
// computes the /2 form of each candidate from the same members, with the
// SHA-384 digest of the served documents and the resource content digests a
// version 3 or version 4 record frames. A record that yields no /2 form gives
// each candidate an empty digest2, and the subject digest rule then matches
// no subject that carries a sha384 member to it.
//
// Spec: §4.7.11 (Attestation check, step 5), §4.7.6 (SHA-384 forms)
export async function packageDigestPairs(rec: CheckedRecord, life: Lifecycle): Promise<Candidate[]> {
  const entries = new Map<string, string>();
  for (const [p, h] of rec.resources) {
    if (!RESOURCE_HASH.test(h)) {
      throw fail(CODE_ATTESTATION_MISMATCH, C.subject, "a resource content hash is not sha256: and 64 lowercase hexadecimal digits");
    }
    entries.set(p, h);
  }
  if (!isEmpty(rec.skill_raw)) entries.set(SKILL_FILE, await fileDigest(bytesOf(rec.skill_raw)));
  const second = await recordEntries384(rec);
  const withDoc = new Map(entries);
  withDoc.set(ARTIFACT_FILE, await fileDigest(bytesOf(rec.frontmatter)));
  const sets: Array<[Map<string, string>, Map<string, string> | undefined]> = [[withDoc, undefined]];
  if (second) {
    const doc384 = new Map(second.entries);
    doc384.set(ARTIFACT_FILE, second.doc);
    sets[0][1] = doc384;
  }
  if (isSynthesizedDocument(rec)) sets.push([entries, second?.entries]);
  const replacements = life.replacedBy ? [life.replacedBy, ""] : [""];
  const out = new Map<string, string>();
  for (const [es, es384] of sets) {
    for (const rb of replacements) {
      const fields = { type: rec.type, sensitivity: rec.sensitivity, deprecated: life.deprecated, replacedBy: rb };
      const d = await packageDigest(fields, es);
      if (!out.has(d)) out.set(d, es384 ? await packageDigest2(fields, es384) : "");
    }
  }
  return [...out.keys()].sort().map((digest) => ({ digest, digest2: out.get(digest) as string }));
}

// expectedSubjectName applies step 6: <id>@<version> for a served version of
// the major.minor.patch form, and the bare ID for a skill served under a
// registry-assigned version.
//
// Spec: §4.7.11 (Attestation check, step 6), §4.7.6
export function expectedSubjectName(requestedID: string, rec: CheckedRecord): string {
  let v: string;
  if (isSemver(rec.version)) {
    v = rec.version;
  } else if (isAutoVersion(rec.version) && rec.type === SKILL_TYPE) {
    v = "";
  } else if (isAutoVersion(rec.version)) {
    throw fail(CODE_ATTESTATION_MISMATCH, C.assignedVersion, "a registry-assigned version is served on a type other than skill");
  } else {
    throw fail(CODE_ATTESTATION_MISMATCH, C.version, "the served version has no subject name form");
  }
  const name = subjectName(requestedID, v);
  if (name === undefined) throw fail(CODE_ATTESTATION_MISMATCH, C.subject, "the requested ID has no subject name");
  return name;
}

const ATTESTATION_DIGEST = /^sha256:[0-9a-f]{64}$/;

// isAttestationDigest reports whether d is sha256: and 64 lowercase hex.
export function isAttestationDigest(d: string): boolean {
  return ATTESTATION_DIGEST.test(d);
}

// readReferences applies step 7 to the exact-name members of a served
// response: the digest of each usable reference, in order and without
// repeats. An absent or null member holds none; a member that is no array,
// or an array of more than 16 elements, is references.
//
// Spec: §4.7.11 (Attestation check, step 7)
export function readReferences(members: Map<string, unknown>): string[] {
  const raw = members.get("attestations");
  if (raw === undefined || raw === null) return [];
  if (!Array.isArray(raw)) {
    throw fail(CODE_ATTESTATION_INVALID, C.references, "the attestations member is not an array");
  }
  if (raw.length > MAX_REFERENCES) {
    throw fail(CODE_ATTESTATION_INVALID, C.references, `the record carries more than ${MAX_REFERENCES} attestation references`);
  }
  const out: string[] = [];
  for (const e of raw) {
    if (!(e instanceof Map)) continue;
    const d = e.get("digest");
    if (typeof d === "string" && isAttestationDigest(d) && !out.includes(d)) out.push(d);
  }
  return out;
}
