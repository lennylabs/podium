// The §4.7.11 consumer trust policy: policy files, their patterns and
// signers, the combination of policy sources, and the resolution of a
// requested ID with step 1 of the attestation check. Mirrors
// pkg/attest/policy.go and pkg/attest/policy_sources.go.

import { C, CODE_ATTESTATION_UNTRUSTED, CODE_POLICY_UNAVAILABLE, fail, type AttestationFailure } from "./failure.js";
import { decodeUtf8, isObject, JsonNumber, JsonSyntaxError, parseJson, type JsonValue } from "./json.js";
import { segmentViolation } from "./request.js";
import { parsePublicKey, type AttestationPublicKey } from "./keys.js";
import type { TrustedRoot } from "./roots.js";

export type Mode = "" | "none" | "warn" | "require";

export const PUBLIC_GOOD = "public-good";
export const GITHUB = "github";

const RANK: Record<Mode, number> = { "": 0, none: 1, warn: 2, require: 3 };

export function parseMode(s: string): Mode | undefined {
  return s === "" || s === "none" || s === "warn" || s === "require" ? s : undefined;
}

export function stricter(a: Mode, b: Mode): Mode {
  return RANK[b] > RANK[a] ? b : a;
}

export function aboveNone(m: Mode): boolean {
  return RANK[m] > RANK.none;
}

function orNone(m: Mode): Mode {
  return m === "" ? "none" : m;
}

// Signer is a signer of a requirement. A certificate signer names an issuer
// and an identity, with its bindings, and the instance it verifies under,
// public-good when the file names none; a key-based signer names a public
// key and no instance.
export interface Signer {
  issuer: string;
  identity: string;
  sourceRepository: string;
  sourceRepositoryOwner: string;
  sourceRepositoryId: string;
  sourceRepositoryOwnerId: string;
  sourceRepositoryRef: string;
  anySource: boolean;
  anyRef: boolean;
  publicKey?: AttestationPublicKey;
  instance: string;
}

export interface Requirement {
  signers: Signer[];
  predicateType: string;
}

export interface Rule {
  ids: string[];
  mode: Mode;
  requirements: Requirement[];
}

export interface InstanceDef {
  name: string;
  trustedRootFile: string;
  transparencyLog: boolean;
  certificateTransparency: boolean;
  // timestampRequired is the instance's timestamp option set to required.
  timestampRequired: boolean;
}

export interface PolicyDocument {
  instances: InstanceDef[];
  rules: Rule[];
  // publicGoodTimestampRequired is public_good.timestamp set to required,
  // which raises the option of public-good for every rule of every file.
  publicGoodTimestampRequired: boolean;
}

// Instance is a Sigstore instance a signer verifies under: a trusted root
// and the logs the instance requires.
export interface Instance {
  name: string;
  root: TrustedRoot;
  transparencyLog: boolean;
  certificateTransparency: boolean;
  // timestampRequired refuses a signed entry timestamp as a verified time
  // (§4.7.11 Timestamp option).
  timestampRequired?: boolean;
  // stale reports whether the root is past its maximum age. Only the
  // embedded public-good root has one; a root read from a file has none.
  stale?: () => boolean;
}

// PublicGoodRoot is the public-good root a file's rules verify under, with
// its staleness when it has a maximum age.
export interface PublicGoodRoot {
  root: TrustedRoot;
  stale?: () => boolean;
}

function unavailable(detail: string): AttestationFailure {
  return fail(CODE_POLICY_UNAVAILABLE, "", detail);
}

// ---------------------------------------------------------------------------
// Patterns.
// ---------------------------------------------------------------------------

// checkPattern applies the pattern rule: non-empty segments, a segment that
// holds * is * or ** alone, and a literal segment that a well-formed
// requested ID can hold.
export function checkPattern(p: string): void {
  if (p === "") throw new Error("the pattern is empty");
  for (const seg of p.split("/")) {
    if (seg === "") throw new Error(`pattern ${JSON.stringify(p)} holds an empty segment`);
    if (seg === "*" || seg === "**") continue;
    if (seg.includes("*")) throw new Error(`pattern ${JSON.stringify(p)} holds the segment ${JSON.stringify(seg)}; * stands alone in a segment`);
    const why = segmentViolation(seg, true);
    if (why) throw new Error(`pattern ${JSON.stringify(p)}: the segment ${JSON.stringify(seg)} cannot occur in a well-formed requested ID, because such an ID ${why}`);
  }
}

// matchPattern reports whether a pattern matches id: * matches one ID
// segment, ** zero or more, and any other segment the equal segment. It runs
// in time proportional to the product of the segment counts, because a
// pattern can come from a file a repository commits.
//
// Spec: §4.7.11 (Consumer trust policy)
export function matchPattern(pattern: string, id: string): boolean {
  const p: string[] = [];
  for (const seg of pattern.split("/")) if (!(seg === "**" && p[p.length - 1] === "**")) p.push(seg);
  const ids = id.split("/");
  // m[j] holds whether p[i+1:] matches ids[j:]; cur is the row of p[i:].
  let next = new Array<boolean>(ids.length + 1).fill(false);
  next[ids.length] = true;
  for (let i = p.length - 1; i >= 0; i--) {
    const cur = new Array<boolean>(ids.length + 1).fill(false);
    for (let j = ids.length; j >= 0; j--) {
      if (p[i] === "**") cur[j] = next[j] || (j < ids.length && cur[j + 1]);
      else if (j < ids.length && (p[i] === "*" || p[i] === ids[j])) cur[j] = next[j + 1];
    }
    next = cur;
  }
  return next[0];
}

// ---------------------------------------------------------------------------
// The policy file.
// ---------------------------------------------------------------------------

type Obj = Map<string, JsonValue>;

function object(v: JsonValue | undefined, where: string, allowed: string[]): Obj {
  if (!isObject(v)) throw unavailable(`${where} is not a JSON object`);
  for (const k of v.keys()) {
    if (!allowed.includes(k)) throw unavailable(`${where} holds the member ${JSON.stringify(k)}, which it does not admit`);
  }
  return v;
}

function array(v: JsonValue | undefined, where: string): JsonValue[] {
  if (!Array.isArray(v)) throw unavailable(`${where} is not a JSON array`);
  return v;
}

function string(v: JsonValue | undefined, where: string): string {
  if (typeof v !== "string") throw unavailable(`${where} is not a JSON string`);
  return v;
}

function bool(v: JsonValue | undefined, where: string): boolean {
  if (typeof v !== "boolean") throw unavailable(`${where} is not a JSON boolean`);
  return v;
}

function requiredString(m: Obj, name: string, where: string): string {
  if (!m.has(name)) throw unavailable(`${where} has no ${name}`);
  const s = string(m.get(name), `${where}.${name}`);
  if (s.trim() === "") throw unavailable(`${where}.${name} is empty`);
  return s;
}

const INSTANCE_NAME = /^[a-z0-9][a-z0-9._-]{0,63}$/;

function logValue(m: Obj, name: string, where: string): boolean | undefined {
  if (!m.has(name)) return undefined;
  const s = string(m.get(name), `${where}.${name}`);
  if (s === "required") return true;
  if (s === "none") return false;
  throw unavailable(`${where}.${name} is ${JSON.stringify(s)}, not required or none`);
}

// timestampValue reads the §4.7.11 timestamp option, optional or required,
// with an absent member meaning optional, and reports whether it is required.
function timestampValue(m: Map<string, JsonValue>, where: string): boolean {
  if (!m.has("timestamp")) return false;
  const v = m.get("timestamp");
  if (v !== "optional" && v !== "required") throw unavailable(`${where}.timestamp is ${JSON.stringify(v)}, not optional or required`);
  return v === "required";
}

function parseInstance(v: JsonValue, where: string): InstanceDef {
  const m = object(v, where, ["name", "trusted_root_file", "transparency_log", "certificate_transparency", "timestamp"]);
  const name = requiredString(m, "name", where);
  if (name === PUBLIC_GOOD) throw unavailable(`${where}: the public-good instance is built in, and no file defines it`);
  if (!INSTANCE_NAME.test(name)) throw unavailable(`${where}: instance name ${JSON.stringify(name)} must be 1 to 64 characters from a-z, 0-9, '.', '_', and '-', beginning with a letter or a digit`);
  const trustedRootFile = requiredString(m, "trusted_root_file", where);
  const timestampRequired = timestampValue(m, where);
  const tlog = logValue(m, "transparency_log", where);
  const ct = logValue(m, "certificate_transparency", where);
  if (name === GITHUB) {
    if (tlog || ct) throw unavailable(`${where}: the github instance has no transparency log and no certificate transparency logs`);
    return { name, trustedRootFile, transparencyLog: false, certificateTransparency: false, timestampRequired };
  }
  if (tlog === undefined) throw unavailable(`${where}: instance ${JSON.stringify(name)} states no transparency_log`);
  return { name, trustedRootFile, transparencyLog: tlog, certificateTransparency: ct ?? false, timestampRequired };
}

const SIGNER_STRINGS: Record<string, keyof Signer | "public_key" | "instance"> = {
  issuer: "issuer",
  identity: "identity",
  source_repository: "sourceRepository",
  source_repository_owner: "sourceRepositoryOwner",
  source_repository_id: "sourceRepositoryId",
  source_repository_owner_id: "sourceRepositoryOwnerId",
  source_repository_ref: "sourceRepositoryRef",
  public_key: "public_key",
  instance: "instance",
};

// isURIIdentity reports whether a policy identity opens with an RFC 3986
// scheme; an email address carries none.
function isURIIdentity(identity: string): boolean {
  return /^[A-Za-z][A-Za-z0-9+.-]*:/.test(identity);
}

function bound(s: Signer): boolean {
  return s.sourceRepository !== "" || s.sourceRepositoryOwner !== "" || s.sourceRepositoryId !== "" || s.sourceRepositoryOwnerId !== "";
}

async function parseSigner(v: JsonValue, where: string, instances: Set<string>): Promise<Signer> {
  const m = object(v, where, [...Object.keys(SIGNER_STRINGS), "any_source", "any_ref"]);
  const s: Signer = {
    issuer: "", identity: "", sourceRepository: "", sourceRepositoryOwner: "", sourceRepositoryId: "",
    sourceRepositoryOwnerId: "", sourceRepositoryRef: "", anySource: false, anyRef: false, instance: "",
  };
  let pem = "";
  for (const [member, field] of Object.entries(SIGNER_STRINGS)) {
    if (!m.has(member)) continue;
    const value = string(m.get(member), `${where}.${member}`);
    if (field === "public_key") pem = value;
    else (s as unknown as Record<string, string>)[field] = value;
  }
  if (m.has("any_source")) s.anySource = bool(m.get("any_source"), `${where}.any_source`);
  if (m.has("any_ref")) s.anyRef = bool(m.get("any_ref"), `${where}.any_ref`);
  const refuse = (why: string): never => {
    throw unavailable(`${where}: ${why}`);
  };
  if (pem !== "") {
    if (s.issuer || s.identity || bound(s) || s.anySource || s.sourceRepositoryRef || s.anyRef) {
      refuse("a signer that names public_key names no issuer, identity, source binding member, any_source, source_repository_ref, or any_ref");
    }
    if (s.instance) refuse("a key-based signer names no instance");
    try {
      s.publicKey = await parsePublicKey(pem);
    } catch (e) {
      refuse((e as Error).message);
    }
    return s;
  }
  if (s.issuer === "") refuse("the signer names no issuer");
  if (s.identity === "") refuse("the signer names no identity");
  if (isURIIdentity(s.identity) && !bound(s) && !s.anySource) refuse("a signer with a URI identity names no source binding and no any_source");
  if (bound(s) && s.sourceRepositoryRef === "" && !s.anyRef) refuse("a signer with a source binding names no source_repository_ref and no any_ref");
  if (s.anySource && bound(s)) refuse("a signer that sets any_source names no source binding member");
  if (s.anyRef && s.sourceRepositoryRef !== "") refuse("a signer that sets any_ref names no source_repository_ref");
  if (s.instance !== "" && s.instance !== PUBLIC_GOOD && !instances.has(s.instance)) {
    refuse(`instance ${JSON.stringify(s.instance)} is neither an instance of the file nor public-good`);
  }
  if (s.instance === "") s.instance = PUBLIC_GOOD;
  return s;
}

async function parseRequirement(v: JsonValue, where: string, instances: Set<string>): Promise<Requirement> {
  const m = object(v, where, ["signers", "predicate_type", "covers_layer", "optional"]);
  for (const name of ["covers_layer", "optional"]) if (m.has(name)) bool(m.get(name), `${where}.${name}`);
  const predicateType = m.has("predicate_type") ? string(m.get("predicate_type"), `${where}.predicate_type`) : "";
  if (!m.has("signers")) throw unavailable(`${where} has no signers`);
  const raw = array(m.get("signers"), `${where}.signers`);
  if (raw.length === 0) throw unavailable(`${where} has no signer`);
  const signers: Signer[] = [];
  for (let i = 0; i < raw.length; i++) signers.push(await parseSigner(raw[i], `${where}.signers[${i}]`, instances));
  return { signers, predicateType };
}

async function parseRule(v: JsonValue, where: string, instances: Set<string>): Promise<Rule> {
  const m = object(v, where, ["ids", "mode", "requirements"]);
  if (!m.has("ids")) throw unavailable(`${where} has no ids`);
  const rawIDs = array(m.get("ids"), `${where}.ids`);
  if (rawIDs.length === 0) throw unavailable(`${where}.ids is empty`);
  const ids = rawIDs.map((r, i) => {
    const p = string(r, `${where}.ids[${i}]`);
    try {
      checkPattern(p);
    } catch (e) {
      throw unavailable(`${where}.ids[${i}]: ${(e as Error).message}`);
    }
    return p;
  });
  let mode: Mode = "";
  if (m.has("mode")) {
    const s = string(m.get("mode"), `${where}.mode`);
    const parsed = parseMode(s);
    if (!parsed) throw unavailable(`${where}.mode ${JSON.stringify(s)} is not none, warn, or require`);
    mode = parsed;
  }
  const requirements: Requirement[] = [];
  if (m.has("requirements")) {
    const raw = array(m.get("requirements"), `${where}.requirements`);
    for (let i = 0; i < raw.length; i++) requirements.push(await parseRequirement(raw[i], `${where}.requirements[${i}]`, instances));
  }
  if (aboveNone(mode) && requirements.length === 0) throw unavailable(`${where} has mode ${mode} and no requirement`);
  return { ids, mode, requirements };
}

// parsePolicyDocument parses and checks a policy file with no file access:
// valid UTF-8 with no byte order mark, version 1, an optional instances array
// and a rules array, objects that hold only their own members and none twice,
// patterns of the §4.7.11 form, a mode of none, warn, or require, a
// requirement in each rule above none, a signer in each requirement, and
// signers that meet the load rules. A refusal is
// config.attestation_policy_unavailable.
//
// Spec: §4.7.11 (Consumer trust policy)
export async function parsePolicyDocument(raw: Uint8Array): Promise<PolicyDocument> {
  let text: string;
  try {
    text = decodeUtf8(raw);
  } catch {
    throw unavailable("the policy file is not valid UTF-8");
  }
  if (text.startsWith("\uFEFF")) throw unavailable("the policy file begins with a byte order mark");
  let parsed;
  try {
    parsed = parseJson(text);
  } catch (e) {
    throw unavailable(`the policy file does not parse: ${(e as JsonSyntaxError).message}`);
  }
  if (parsed.duplicate) throw unavailable("an object of the policy file names one member twice");
  const top = object(parsed.value, "the policy file", ["version", "instances", "rules", "public_good"]);
  const version = top.get("version");
  if (!(version instanceof JsonNumber) || version.raw !== "1") throw unavailable("the policy file's version is not 1");
  const publicGoodTimestampRequired = top.has("public_good") ? timestampValue(object(top.get("public_good"), "public_good", ["timestamp"]), "public_good") : false;
  const instances: InstanceDef[] = [];
  const names = new Set<string>();
  if (top.has("instances")) {
    array(top.get("instances"), "instances").forEach((v, i) => {
      const inst = parseInstance(v, `instances[${i}]`);
      if (names.has(inst.name)) throw unavailable(`instances[${i}]: instance ${JSON.stringify(inst.name)} is defined twice`);
      names.add(inst.name);
      instances.push(inst);
    });
  }
  if (!top.has("rules")) throw unavailable("the policy file has no rules member");
  const rawRules = array(top.get("rules"), "rules");
  const rules: Rule[] = [];
  for (let i = 0; i < rawRules.length; i++) rules.push(await parseRule(rawRules[i], `rules[${i}]`, names));
  return { instances, rules, publicGoodTimestampRequired };
}

// namesPublicGood reports whether a signer of the document names public-good.
export function namesPublicGood(doc: PolicyDocument): boolean {
  return doc.rules.some((r) => r.requirements.some((q) => q.signers.some((s) => s.instance === PUBLIC_GOOD)));
}

// PolicyFile is a loaded policy file: its document and the instances its
// signers verify under, the public-good instance included when a signer
// names it.
export class PolicyFile {
  constructor(
    readonly path: string,
    readonly document: PolicyDocument,
    private readonly instances: Map<string, Instance>,
  ) {}

  instance(name: string): Instance | undefined {
    return this.instances.get(name);
  }

  // requirePublicGoodTimestamp sets the timestamp option of the file's
  // public-good instance to required.
  requirePublicGoodTimestamp(): void {
    const pg = this.instances.get(PUBLIC_GOOD);
    if (pg) this.instances.set(PUBLIC_GOOD, { ...pg, timestampRequired: true });
  }
}

// newPolicyFile builds a PolicyFile, loading each instance's trusted root
// through loadRoot and the public-good root through publicGood when a signer
// names that instance. An instance that requires a log of a kind its root
// does not list is refused, because it would accept no bundle.
//
// Spec: §4.7.11 (Consumer trust policy, Trusted roots of a consumer)
export async function newPolicyFile(
  path: string,
  doc: PolicyDocument,
  loadRoot: (file: string) => Promise<TrustedRoot>,
  publicGood: () => Promise<TrustedRoot | PublicGoodRoot>,
): Promise<PolicyFile> {
  const instances = new Map<string, Instance>();
  if (namesPublicGood(doc)) {
    let pg: TrustedRoot | PublicGoodRoot;
    try {
      pg = await publicGood();
    } catch (e) {
      throw unavailable(`the public-good root: ${(e as Error).message}`);
    }
    const { root, stale } = "root" in pg ? pg : { root: pg, stale: undefined };
    instances.set(PUBLIC_GOOD, {
      name: PUBLIC_GOOD, root, transparencyLog: true, certificateTransparency: true, stale,
      timestampRequired: doc.publicGoodTimestampRequired,
    });
  }
  for (const def of doc.instances) {
    let root: TrustedRoot;
    try {
      root = await loadRoot(def.trustedRootFile);
    } catch (e) {
      throw unavailable(`instance ${JSON.stringify(def.name)}: trusted root ${def.trustedRootFile}: ${(e as Error).message}`);
    }
    if (def.transparencyLog && !root.listsTransparencyLog) {
      throw unavailable(`instance ${JSON.stringify(def.name)} requires a transparency log, and its trusted root lists none`);
    }
    if (def.certificateTransparency && !root.listsCertificateTransparency) {
      throw unavailable(`instance ${JSON.stringify(def.name)} requires certificate transparency, and its trusted root lists no log`);
    }
    instances.set(def.name, {
      name: def.name, root, transparencyLog: def.transparencyLog, certificateTransparency: def.certificateTransparency,
      timestampRequired: def.timestampRequired,
    });
  }
  return new PolicyFile(path, doc, instances);
}

// ---------------------------------------------------------------------------
// Sources and resolution.
// ---------------------------------------------------------------------------

export type SourceClass = "user" | "repository";

export interface Source {
  class: SourceClass;
  name: string;
  defaultMode: Mode;
  files: PolicyFile[];
}

export interface RuleMatch {
  file: PolicyFile;
  fileIndex: number;
  index: number;
  class: SourceClass;
  // mode is the rule's mode for the ID: its own or the default mode, raised
  // to the user default mode for a repository-source file.
  mode: Mode;
  // userMode is the rule's mode in the user mode of the ID, set for a
  // user-source file only.
  userMode: Mode;
}

export function ruleOf(m: RuleMatch): Rule {
  return m.file.document.rules[m.index];
}

export interface Resolution {
  id: string;
  mode: Mode;
  userMode: Mode;
  matches: RuleMatch[];
  // ruleKey identifies the set of matched rules: two IDs resolve to one rule
  // exactly when their keys are equal, and the IDs that match no rule share
  // the key of the default.
  ruleKey: string;
}

export interface CheckPlan {
  enforced: RuleMatch[];
  reported: RuleMatch[];
  warnings: AttestationFailure[];
}

// Policy is the combined consumer trust policy of every source. Every source
// contributes and none replaces another.
//
// Spec: §4.7.11 (Policy sources)
export class Policy {
  private readonly files: Array<{ file: PolicyFile; class: SourceClass }> = [];
  private readonly defaultMode: Mode = "";
  private readonly userDefault: Mode = "";

  constructor(sources: Source[]) {
    for (const s of sources) {
      this.defaultMode = stricter(this.defaultMode, s.defaultMode);
      if (s.class === "user") this.userDefault = stricter(this.userDefault, s.defaultMode);
      for (const f of s.files) this.files.push({ file: f, class: s.class });
    }
    // Spec: §4.7.11 (Policy sources) — required for public-good in any file
    // applies to the rules of every file.
    if (this.files.some((f) => f.file.document.publicGoodTimestampRequired)) {
      for (const f of this.files) f.file.requirePublicGoodTimestamp();
    }
  }

  // signers lists every signer the policy's files name, with the file, in
  // file, rule, and requirement order, whatever the mode of the rule.
  signers(): Array<{ path: string; signer: Signer }> {
    return this.files.flatMap((ref) =>
      ref.file.document.rules.flatMap((r) => r.requirements.flatMap((req) => req.signers.map((signer) => ({ path: ref.file.path, signer })))),
    );
  }

  // ruleModes returns each rule with its mode: its own or the default mode,
  // raised to the user default mode for a repository-source file.
  //
  // Spec: §4.7.11 (Policy sources)
  ruleModes(): Array<{ file: PolicyFile; rule: Rule; mode: Mode }> {
    return this.files.flatMap((ref) =>
      ref.file.document.rules.map((rule) => {
        let mode: Mode = rule.mode || this.defaultMode || "none";
        if (ref.class === "repository") mode = stricter(mode, this.userDefault);
        return { file: ref.file, rule, mode };
      }),
    );
  }

  // aboveNone reports whether the policy holds a rule or a default above none.
  aboveNone(): boolean {
    return aboveNone(this.defaultMode) || this.files.some((f) => f.file.document.rules.some((r) => aboveNone(r.mode)));
  }

  // holdsRequire reports whether the default mode or any rule is require.
  //
  // Spec: §6.6.2 (Unreadable record)
  holdsRequire(): boolean {
    return this.defaultMode === "require" || this.files.some((f) => f.file.document.rules.some((r) => r.mode === "require"));
  }

  // resolve resolves a requested ID: the rule each file resolves it to, its
  // mode, and its user mode.
  //
  // Spec: §4.7.11 (Consumer trust policy, Policy sources)
  resolve(id: string): Resolution {
    const res: Resolution = { id, mode: "", userMode: "", matches: [], ruleKey: "" };
    const keys: string[] = [];
    let userMatched = false;
    this.files.forEach((ref, fileIndex) => {
      const idx = ref.file.document.rules.findIndex((r) => r.ids.some((p) => matchPattern(p, id)));
      if (idx < 0) {
        keys.push("-");
        return;
      }
      keys.push(String(idx));
      const own = ref.file.document.rules[idx].mode;
      const m: RuleMatch = { file: ref.file, fileIndex, index: idx, class: ref.class, mode: own || orNone(this.defaultMode), userMode: "" };
      if (ref.class === "repository") {
        m.mode = stricter(m.mode, this.userDefault);
      } else {
        userMatched = true;
        m.userMode = own || orNone(this.userDefault);
        res.userMode = stricter(res.userMode, m.userMode);
      }
      res.mode = stricter(res.mode, m.mode);
      res.matches.push(m);
    });
    if (res.matches.length === 0) {
      res.mode = orNone(this.defaultMode);
      res.ruleKey = "default";
    } else {
      res.ruleKey = keys.join(",");
    }
    if (!userMatched) res.userMode = orNone(this.userDefault);
    return res;
  }
}

function rulesOfMode(r: Resolution, mode: Mode): RuleMatch[] {
  return r.matches.filter((m) => m.mode === mode && ruleOf(m).requirements.length > 0);
}

// plan applies step 1 of the attestation check to the resolution of an ID
// whose mode is above none: the rules the record meets, the rules whose
// failures are reported, and the failure when the ID has no trusted signer
// (user_rule, no_rule, or no_requirements), which refuses under require and
// warns under warn.
//
// Spec: §4.7.11 (Policy sources, Attestation check, step 1)
export function plan(r: Resolution): { plan: CheckPlan; failure?: AttestationFailure } {
  const out: CheckPlan = { enforced: [], reported: [], warnings: [] };
  if (aboveNone(r.userMode)) {
    const met = r.matches.some((m) => m.class === "user" && m.userMode === r.userMode && ruleOf(m).requirements.length > 0);
    if (!met) {
      const f = fail(CODE_ATTESTATION_UNTRUSTED, C.userRule, "no rule of a user-source file with a requirement matches the ID");
      if (r.userMode === "require") return { plan: out, failure: f };
      out.warnings.push(f);
    }
  }
  if (r.matches.length === 0) {
    return { plan: out, failure: fail(CODE_ATTESTATION_UNTRUSTED, C.noRule, "no rule matches the ID, and the default mode is above none") };
  }
  if (r.mode === "require") out.enforced = rulesOfMode(r, "require");
  out.reported = rulesOfMode(r, "warn");
  if (rulesOfMode(r, r.mode).length === 0) {
    return { plan: out, failure: fail(CODE_ATTESTATION_UNTRUSTED, C.noRequirements, "the rules of the ID's mode hold no requirement") };
  }
  return { plan: out };
}
