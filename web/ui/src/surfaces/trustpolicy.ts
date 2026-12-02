// The trust policy the layer dialogs' Trust section sets (§13.10). The
// registry offers no call that validates a policy without writing it, so the
// section reads the requirements text the way the registry and the CLI read a
// requirements file, and applies the §4.7.11 policy rules whose outcome the
// policy settles alone, with the registry's own wording. A rule whose outcome
// reads the registry's state (the Sigstore instances it configures, the parse
// of a public_key, the derived source binding, PODIUM_LAYER_TRUST_DEFAULT, the
// tenant trust floor, and a declared layer's policy) is left to the registry,
// and its refusal is stated in the same place. Each rule here refuses exactly
// what the registry refuses on that rule, so the section never holds a policy
// the registry would store. The one rule stricter than the registry's file
// reader is the refusal of a member named twice (readObject), which keeps a
// repeated member from making the section send a weaker policy than a reader
// of the file takes it to state.
//
// The Go sources this mirrors are layer.ParseRequirementsFile and
// layer.CheckTrustPolicy (pkg/layer), store.TrustRequirement.UnmarshalJSON
// (pkg/store/layer_trust.go), and sign.AttestationSigner.Validate
// (pkg/sign/attestation_cert.go).
//
// Spec: §13.10, §4.7.11 (Requirements file, Policy rules)

import type { TrustRequirement, TrustSigner } from '../api';
import { ApiError } from '../api';
import { constraintOf } from '../attestation';

/** trustModes are the §4.7.11 modes the section offers, each with the line
 * that states what it does. */
export const trustModes: readonly { mode: string; help: string }[] = [
  { mode: 'none', help: 'nothing checked' },
  { mode: 'warn', help: 'serve, mark failures' },
  { mode: 'require', help: 'withhold failures' },
];

/** ParsedRequirements is the requirements text read as a requirements file:
 * its requirements, or the sentence that refuses it. */
export type ParsedRequirements = { ok: true; requirements: TrustRequirement[] } | { ok: false; message: string };

// The members of each object of a requirements file, with the JSON kind each
// one holds. A member of another name is refused at every level, so a
// misspelled member is an error rather than a requirement that binds less.
const fileMembers = { trust_requirements: 'array', layer_roots: 'any' } as const;

const requirementMembers = {
  signers: 'array',
  predicate_type: 'string',
  covers_layer: 'boolean',
  optional: 'boolean',
} as const;

const signerMembers = {
  issuer: 'string',
  identity: 'string',
  source_repository: 'string',
  source_repository_owner: 'string',
  source_repository_id: 'string',
  source_repository_owner_id: 'string',
  any_source: 'boolean',
  source_repository_ref: 'string',
  any_ref: 'boolean',
  instance: 'string',
  public_key: 'string',
} as const;

type MemberKind = 'array' | 'string' | 'boolean' | 'any';

/** foldKey folds an object key the way Go's encoding/json matches a key to a
 * struct field, which is how the registry and the CLI read the file: ASCII
 * letters without regard to case, and the two non-ASCII letters whose case
 * fold reaches an ASCII one, the long s and the Kelvin sign. Matching
 * byte for byte would refuse a file the registry reads, and String's own
 * toUpperCase would admit one it refuses, because it maps letters such as
 * the dotless i onto ASCII where Go's simple fold does not. */
function foldKey(key: string): string {
  return key.replace(/[a-zſK]/g, (c) => {
    if (c === 'ſ') {
      return 'S';
    }
    return c === 'K' ? 'K' : c.toUpperCase();
  });
}

/** memberOf returns the defined member a key names, or null. */
function memberOf<T extends Record<string, MemberKind>>(members: T, key: string): (keyof T & string) | null {
  const folded = foldKey(key);
  for (const name of Object.keys(members)) {
    if (foldKey(name) === folded) {
      return name as keyof T & string;
    }
  }
  return null;
}

/** JsonObject is an object of the file with its members in the order the
 * text writes them, a repeated name included. JSON.parse keeps one value per
 * name, the last, at the place of the first, so a reader of its result
 * cannot see a member the text repeats. */
class JsonObject {
  constructor(readonly entries: [string, JsonValue][]) {}
}

type JsonValue = null | boolean | number | string | JsonValue[] | JsonObject;

/** maxDepth is the deepest nesting Go's encoding/json reads; it refuses a
 * deeper text with "exceeded max depth". */
const maxDepth = 10000;

/** skipString returns the position after the string that opens at i. */
function skipString(text: string, i: number): number {
  let at = i + 1;
  while (text[at] !== '"') {
    at += text[at] === '\\' ? 2 : 1;
  }
  return at + 1;
}

/** nestingDepth returns the deepest nesting of a valid JSON text. */
function nestingDepth(text: string): number {
  let depth = 0;
  let deepest = 0;
  for (let i = 0; i < text.length; i++) {
    const c = text[i];
    if (c === '"') {
      i = skipString(text, i) - 1;
    } else if (c === '{' || c === '[') {
      depth++;
      deepest = Math.max(deepest, depth);
    } else if (c === '}' || c === ']') {
      depth--;
    }
  }
  return deepest;
}

/** Frame is an object or an array the reader is inside of. An object frame
 * holds the name of the member whose value comes next, and whether the next
 * token is a name. */
type Frame =
  | { kind: 'object'; entries: [string, JsonValue][]; name: string; expectName: boolean }
  | { kind: 'array'; items: JsonValue[] };

/** readJSON reads a text that JSON.parse has admitted, keeping every member
 * of every object. The text is valid, so the reader only tells the tokens
 * apart; a string goes back through JSON.parse for its escapes, and a number
 * through Number.
 *
 * The reader keeps the objects and arrays it is inside of on a stack of its
 * own rather than on the call stack. A file nests as deep as Go reads it,
 * 10,000 levels, and a reader that called itself once per level ran out of
 * call stack near 3,000, throwing during the dialog's render and taking the
 * page down with it. */
function readJSON(text: string): JsonValue {
  let i = 0;
  const stack: Frame[] = [];
  let result: JsonValue = null;
  const space = () => {
    while (i < text.length && ' \t\n\r'.includes(text[i])) {
      i++;
    }
  };
  const string = (): string => {
    const start = i;
    i = skipString(text, i);
    return JSON.parse(text.slice(start, i)) as string;
  };
  const scalar = (): JsonValue => {
    if (text[i] === '"') {
      return string();
    }
    for (const [word, literal] of [
      ['true', true],
      ['false', false],
      ['null', null],
    ] as const) {
      if (text.startsWith(word, i)) {
        i += word.length;
        return literal;
      }
    }
    const start = i;
    while (i < text.length && /[-+0-9.eE]/.test(text[i])) {
      i++;
    }
    return Number(text.slice(start, i));
  };
  // put places a finished value in the container it belongs to, and reports
  // whether it was the whole text.
  const put = (value: JsonValue): boolean => {
    const top = stack.at(-1);
    if (top === undefined) {
      result = value;
      return true;
    }
    if (top.kind === 'array') {
      top.items.push(value);
    } else {
      top.entries.push([top.name, value]);
      top.expectName = true;
    }
    return false;
  };
  for (;;) {
    space();
    const top = stack.at(-1);
    if (top !== undefined) {
      if (text[i] === ',') {
        i++;
        continue;
      }
      if (text[i] === (top.kind === 'object' ? '}' : ']')) {
        i++;
        stack.pop();
        if (put(top.kind === 'object' ? new JsonObject(top.entries) : top.items)) {
          return result;
        }
        continue;
      }
      if (top.kind === 'object' && top.expectName) {
        top.name = string();
        space();
        // The colon after the name.
        i++;
        top.expectName = false;
        continue;
      }
    }
    const c = text[i];
    if (c === '{') {
      i++;
      stack.push({ kind: 'object', entries: [], name: '', expectName: true });
    } else if (c === '[') {
      i++;
      stack.push({ kind: 'array', items: [] });
    } else if (put(scalar())) {
      return result;
    }
  }
}

/** kindOf names the JSON kind of a value. */
function kindOf(value: JsonValue): string {
  if (value === null) {
    return 'null';
  }
  if (Array.isArray(value)) {
    return 'an array';
  }
  if (value instanceof JsonObject) {
    return 'an object';
  }
  switch (typeof value) {
    case 'string':
      return 'a string';
    case 'number':
      return 'a number';
    default:
      return 'a boolean';
  }
}

/** FileRefusal carries the sentence of a requirements text the file rules
 * refuse out of the recursive read. */
class FileRefusal extends Error {}

/** readObject reads one object of the file into the defined members. A JSON
 * null leaves a member at its zero value, as it does in Go, and a value of
 * another kind is refused with the path of the member.
 *
 * A member named twice, in any letter case, is refused. Go's decoder applies
 * the members in order, so the last value wins except that a null leaves the
 * value before it in place, while JSON.parse keeps the last value whatever it
 * is. The two readings differ, and either can drop a predicate type, a
 * binding, or an instance that the other keeps, so a file that repeats a
 * member states no one policy. The registry refuses a request body that
 * carries one trust policy member under two spellings on the same ground
 * (§7.3.1). This is stricter than ParseRequirementsFile, which reads such a
 * file. The value of layer_roots is never read, so its names are not
 * checked. */
function readObject<T extends Record<string, MemberKind>>(
  value: JsonValue,
  members: T,
  path: string,
): Partial<Record<keyof T, JsonValue>> {
  if (value === null) {
    return {};
  }
  if (!(value instanceof JsonObject)) {
    throw new FileRefusal(`${path} is ${kindOf(value)}, and it holds an object.`);
  }
  const out: Partial<Record<keyof T, JsonValue>> = {};
  const seen = new Set<string>();
  for (const [key, member] of value.entries) {
    const name = memberOf(members, key);
    if (name === null) {
      const names = Object.keys(members);
      throw new FileRefusal(
        `${path} holds the member "${key}", which it does not define. Its members are ${names.slice(0, -1).join(', ')}, and ${names[names.length - 1]}.`,
      );
    }
    if (seen.has(name)) {
      throw new FileRefusal(`${path} holds the member ${name} more than once, so the file states no one value for it.`);
    }
    seen.add(name);
    const kind = members[name];
    if (member === null || kind === 'any') {
      out[name] = member === null ? undefined : member;
      continue;
    }
    if ((kind === 'array' && !Array.isArray(member)) || (kind !== 'array' && typeof member !== kind)) {
      throw new FileRefusal(
        `${path}.${name} is ${kindOf(member)}, and it holds ${kind === 'array' ? 'an array' : `a ${kind}`}.`,
      );
    }
    out[name] = member;
  }
  return out;
}

function readSigner(value: JsonValue, path: string): TrustSigner {
  const read = readObject(value, signerMembers, path);
  const signer: TrustSigner = {};
  for (const name of Object.keys(signerMembers) as (keyof typeof signerMembers)[]) {
    if (read[name] !== undefined) {
      (signer as Record<string, unknown>)[name] = read[name];
    }
  }
  return signer;
}

function readRequirement(value: JsonValue, path: string): TrustRequirement {
  const read = readObject(value, requirementMembers, path);
  const signers = (read.signers as JsonValue[] | undefined) ?? [];
  const requirement: TrustRequirement = {
    signers: signers.map((signer, j) => readSigner(signer, `${path}.signers[${j}]`)),
  };
  if (typeof read.predicate_type === 'string') {
    requirement.predicate_type = read.predicate_type;
  }
  if (read.covers_layer === true) {
    requirement.covers_layer = true;
  }
  if (read.optional === true) {
    requirement.optional = true;
  }
  return requirement;
}

/** parseRequirements reads the requirements text. An empty text holds no
 * requirement, which is how the section removes the stored ones. Only JSON's
 * own white space counts as empty, so a text of other spaces is read as a
 * file and refused, as the CLI refuses it. Any other text is a requirements
 * file: one JSON object with a trust_requirements array and an optional
 * layer_roots, which is not read, and no member of another name, or named
 * twice, at any level.
 *
 * Spec: §4.7.11 (Requirements file), §13.10 */
export function parseRequirements(text: string): ParsedRequirements {
  if (/^[ \t\n\r]*$/.test(text)) {
    return { ok: true, requirements: [] };
  }
  try {
    JSON.parse(text);
  } catch {
    return { ok: false, message: 'The requirements file is not valid JSON.' };
  }
  if (nestingDepth(text) > maxDepth) {
    return { ok: false, message: `The requirements file nests deeper than ${maxDepth} levels.` };
  }
  try {
    const value = readJSON(text);
    if (value !== null && !(value instanceof JsonObject)) {
      throw new FileRefusal(`The requirements file is ${kindOf(value)}, and it is a JSON object.`);
    }
    const file = readObject(value, fileMembers, 'The requirements file');
    if (!Array.isArray(file.trust_requirements)) {
      throw new FileRefusal('The requirements file holds no trust_requirements array.');
    }
    return {
      ok: true,
      requirements: file.trust_requirements.map((req, i) => readRequirement(req, `trust_requirements[${i}]`)),
    };
  } catch (err) {
    if (err instanceof FileRefusal) {
      return { ok: false, message: err.message };
    }
    // The reader runs during the dialog's render, so an exception it did not
    // expect would unmount the page. It refuses the text instead, which fails
    // closed: nothing is sent, and the reader is told why.
    return { ok: false, message: `This page cannot read the requirements file (${unexpected(err)}), so it is not sent.` };
  }
}

/** unexpected names an exception the reader did not expect. */
function unexpected(err: unknown): string {
  return err instanceof Error ? `${err.name}: ${err.message}` : String(err);
}

/** PolicyDraft is the policy a dialog would leave the layer with: the mode,
 * the requirements, and the required types, after the patch applies. */
export interface PolicyDraft {
  mode: string;
  requirements: TrustRequirement[];
  types: string[];
}

/** coveringRequirement mirrors layer.CoveringRequirement: the only
 * requirement of a policy of one, the first that sets covers_layer in a
 * policy of several, and -1 otherwise. */
function coveringRequirement(reqs: TrustRequirement[]): number {
  if (reqs.length === 1) {
    return 0;
  }
  return reqs.findIndex((r) => r.covers_layer === true);
}

function bound(s: TrustSigner): boolean {
  return (
    (s.source_repository ?? '') !== '' ||
    (s.source_repository_owner ?? '') !== '' ||
    (s.source_repository_id ?? '') !== '' ||
    (s.source_repository_owner_id ?? '') !== ''
  );
}

/** signerRefusal applies the signer rules that read the signer alone, in the
 * registry's order. Three rules are the registry's: a key's PEM block parses
 * as an ECDSA P-256 key, a signer with a URI identity names a source binding
 * or any_source after the registry derives the binding from the layer's
 * repository, and a certificate signer's instance is one the registry
 * configures. A signer that names a source binding is never derived, so the
 * ref binding rule on such a signer is settled here. */
function signerRefusal(name: string, s: TrustSigner): string | null {
  const ref = s.source_repository_ref ?? '';
  if ((s.public_key ?? '') !== '') {
    if ((s.issuer ?? '') !== '' || (s.identity ?? '') !== '' || bound(s) || s.any_source === true || ref !== '' || s.any_ref === true) {
      return `${name}: a signer that names public_key names no issuer, identity, source binding member, any_source, source_repository_ref, or any_ref`;
    }
    if ((s.instance ?? '') !== '') {
      return `${name} names public_key and the Sigstore instance "${s.instance ?? ''}"; a key-based signer names no instance`;
    }
    return null;
  }
  if ((s.issuer ?? '') === '') {
    return `${name}: the signer names no issuer`;
  }
  if ((s.identity ?? '') === '') {
    return `${name}: the signer names no identity`;
  }
  if (bound(s) && ref === '' && s.any_ref !== true) {
    return `${name}: a signer with a source binding names no source_repository_ref and no any_ref`;
  }
  if (s.any_source === true && bound(s)) {
    return `${name} sets any_source and names a source binding member`;
  }
  if (s.any_ref === true && ref !== '') {
    return `${name} sets any_ref and names source_repository_ref`;
  }
  return null;
}

/** policyRefusal applies the §4.7.11 policy rules whose outcome the draft
 * settles alone, in the order layer.CheckTrustPolicy applies them, and
 * returns the registry's message for the first one the draft breaks, or
 * null. An empty mode resolves through PODIUM_LAYER_TRUST_DEFAULT, which no
 * read reports, so the no-requirement rule is applied to an explicit mode
 * alone. Every type the section offers is one the registry knows, and a
 * checkbox lists a type once, so neither type rule needs a check here.
 *
 * Spec: §4.7.11 (Policy rules) */
export function policyRefusal(draft: PolicyDraft): string | null {
  const reqs = draft.requirements;
  const marked = reqs.filter((r) => r.covers_layer === true).length;
  if (reqs.length > 1 && marked !== 1) {
    return `trust_requirements holds ${reqs.length} requirements and ${marked} of them set covers_layer; a policy with several requirements marks exactly one covering requirement`;
  }
  const covering = coveringRequirement(reqs);
  if (covering >= 0 && reqs[covering].optional === true) {
    return `trust_requirements[${covering}] is the covering requirement and sets optional; the covering requirement cannot be optional`;
  }
  if ((draft.mode === 'warn' || draft.mode === 'require') && reqs.length === 0) {
    return `trust_mode ${draft.mode} needs a requirement in trust_requirements`;
  }
  for (const [i, req] of reqs.entries()) {
    const signers = req.signers ?? [];
    if (signers.length === 0) {
      return `trust_requirements[${i}] names no signer`;
    }
    for (const [j, signer] of signers.entries()) {
      const refusal = signerRefusal(`trust_requirements[${i}].signers[${j}]`, signer);
      if (refusal !== null) {
        return refusal;
      }
    }
  }
  if (draft.types.length > 0 && reqs.length === 0) {
    return 'trust_require_types needs a requirement in trust_requirements';
  }
  if (draft.types.length > 0 && draft.mode === 'none') {
    return 'trust_require_types applies to a layer whose trust_mode is warn or require, and trust_mode is none';
  }
  return null;
}

/** canonicalRequirement writes a requirement with every member at its value,
 * an empty instance of a certificate signer as public-good, so two
 * requirements the registry compares as equal write the same text. */
function canonicalRequirement(r: TrustRequirement): unknown {
  return {
    signers: (r.signers ?? []).map((s) => ({
      issuer: s.issuer ?? '',
      identity: s.identity ?? '',
      source_repository: s.source_repository ?? '',
      source_repository_owner: s.source_repository_owner ?? '',
      source_repository_id: s.source_repository_id ?? '',
      source_repository_owner_id: s.source_repository_owner_id ?? '',
      any_source: s.any_source === true,
      source_repository_ref: s.source_repository_ref ?? '',
      any_ref: s.any_ref === true,
      instance: (s.instance ?? '') === '' ? 'public-good' : s.instance,
      public_key: s.public_key ?? '',
    })),
    predicate_type: r.predicate_type ?? '',
    covers_layer: r.covers_layer === true,
    optional: r.optional === true,
  };
}

/** requirementsEqual compares two requirement lists as the registry compares
 * a policy for its lifecycle event (layer.TrustPolicyEqual): member by
 * member, in order, with an empty instance equal to public-good. The registry
 * compares after it derives the source binding, so a caller compares the
 * list deriveSourceBinding returns. */
export function requirementsEqual(a: readonly TrustRequirement[], b: readonly TrustRequirement[]): boolean {
  return JSON.stringify(a.map(canonicalRequirement)) === JSON.stringify(b.map(canonicalRequirement));
}

/** ComparablePolicy is a trust policy as a layer object reports it. */
export interface ComparablePolicy {
  mode: string;
  requirements: readonly TrustRequirement[];
  types: readonly string[];
  layerRoot?: string;
}

/** policyEqual compares two policies as layer.TrustPolicyEqual does: the
 * mode, the layer root, the type list in order, and the requirements. */
export function policyEqual(a: ComparablePolicy, b: ComparablePolicy): boolean {
  return (
    a.mode === b.mode &&
    (a.layerRoot ?? '') === (b.layerRoot ?? '') &&
    a.types.length === b.types.length &&
    a.types.every((t, i) => b.types[i] === t) &&
    requirementsEqual(a.requirements, b.requirements)
  );
}

// The parts of a repository URL that layer.DeriveSourceBinding derives a
// binding from: a host of dot-separated labels of letters, digits, and inner
// hyphens, and an owner and a repository of letters, digits, `.`, `_`, and
// `-`, neither of them `.` or `..`.
const hostLabel = /^[A-Za-z0-9](?:[A-Za-z0-9-]*[A-Za-z0-9])?$/;
const segmentChars = /^[A-Za-z0-9._-]+$/;

/** derivableRepository mirrors layer.derivableRepository: the
 * source_repository a git layer's repository URL derives, which is
 * `https://<host>/<owner>/<repo>` without a trailing `.git` or `/`, or null
 * for a URL of any other form, which derives nothing. Go reads the URL
 * through net/url, and every form net/url reads differently from this split
 * (user information, a port, a query, a fragment, a percent-escape, or a
 * character outside the classes above) is one the rule refuses either way.
 *
 * Spec: §4.7.11 (Derived source binding) */
function derivableRepository(repo: string): string | null {
  if (!repo.startsWith('https://') || /[%#?]/.test(repo)) {
    return null;
  }
  const rest = repo.slice('https://'.length);
  const slash = rest.indexOf('/');
  const host = slash < 0 ? rest : rest.slice(0, slash);
  let path = slash < 0 ? '' : rest.slice(slash);
  if (host === '' || !host.split('.').every((label) => hostLabel.test(label))) {
    return null;
  }
  if (path.endsWith('.git')) {
    path = path.slice(0, -'.git'.length);
  } else if (path.endsWith('/')) {
    path = path.slice(0, -1);
  }
  if (path.toLowerCase().endsWith('.git')) {
    return null;
  }
  const segs = path.slice(1).split('/');
  const valid = (seg: string) => seg !== '.' && seg !== '..' && segmentChars.test(seg);
  if (!path.startsWith('/') || segs.length !== 2 || !segs.every(valid)) {
    return null;
  }
  return `https://${host}${path}`;
}

/** deriveSourceBinding mirrors layer.DeriveSourceBinding: a signer of a git
 * layer with a URI identity under the layer's repository's workflows, with no
 * source binding and no any_source, takes the repository as its
 * source_repository and, with no ref binding, the part of the identity after
 * its last `@` as its source_repository_ref. It returns null where the layer
 * object carries no repository to derive from, because the registry derives
 * from the stored one.
 *
 * Spec: §4.7.11 (Derived source binding) */
export function deriveSourceBinding(
  sourceType: string,
  repo: string | undefined,
  reqs: readonly TrustRequirement[],
): TrustRequirement[] | null {
  const copied = reqs.map((r) => ({ ...r, signers: (r.signers ?? []).map((s) => ({ ...s })) }));
  if (sourceType !== 'git') {
    return copied;
  }
  if (repo === undefined) {
    return null;
  }
  const base = derivableRepository(repo);
  if (base === null) {
    return copied;
  }
  for (const req of copied) {
    for (const s of req.signers) {
      if (bound(s) || s.any_source === true || !(s.identity ?? '').startsWith(`${base}/.github/workflows/`)) {
        continue;
      }
      s.source_repository = base;
      if ((s.source_repository_ref ?? '') !== '' || s.any_ref === true) {
        continue;
      }
      const identity = s.identity ?? '';
      const at = identity.lastIndexOf('@');
      if (at >= 0 && at + 1 < identity.length) {
        s.source_repository_ref = identity.slice(at + 1);
      }
    }
  }
  return copied;
}

/** requirementsFileText writes requirements as the requirements file
 * `podium layer show <id> --requirements` writes: the object with the
 * trust_requirements member, indented by two spaces, with a closing line
 * feed. No requirement writes the empty text. */
export function requirementsFileText(reqs: readonly TrustRequirement[] | null | undefined): string {
  if (reqs === null || reqs === undefined || reqs.length === 0) {
    return '';
  }
  return `${JSON.stringify({ trust_requirements: reqs }, null, 2)}\n`;
}

/** signerCount counts the signers of every requirement. */
export function signerCount(reqs: readonly TrustRequirement[]): number {
  return reqs.reduce((n, r) => n + (r.signers ?? []).length, 0);
}

/** sameTypes reports whether two type lists name the same types. */
export function sameTypes(a: readonly string[], b: readonly string[]): boolean {
  return a.length === b.length && a.every((t) => b.includes(t));
}

/** policyPrefix is the prefix of every message of layer.ErrTrustPolicy. */
const policyPrefix = 'layer trust policy: ';

/** refusalSentence states a policy refusal as the sentence the section
 * draws: the registry's message without the prefix every policy refusal
 * carries, ending with a full stop. */
export function refusalSentence(message: string): string {
  const text = message.startsWith(policyPrefix) ? message.slice(policyPrefix.length) : message;
  return /[.!?]$/.test(text) ? text : `${text}.`;
}

/** isTrustRefusal reports whether a refused write was refused for its trust
 * policy, which the section states under the requirements text. The
 * registry answers every such refusal with 400 registry.invalid_argument, and
 * only the changed-requirements refusal carries a constraint, so the rest are
 * told apart by their message, which names a trust member or the trust
 * policy (§7.3.1). A refusal this does not recognize is still presented,
 * where the dialog presents its other refusals. */
export function isTrustRefusal(err: unknown): err is ApiError {
  return (
    err instanceof ApiError &&
    err.code === 'registry.invalid_argument' &&
    (constraintOf(err.details) === 'trust_requirements_changed' || /\btrust[_ ]/i.test(err.message))
  );
}
