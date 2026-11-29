// The defaults.attestation block of a sync.yaml, read as podium sync and the
// MCP server read it (spec §7.5.2, §4.7.11 Known keys), with no YAML
// dependency: the SDK carries no YAML parser (§7.6.3), so this module parses
// the subset of YAML that a sync.yaml is written in and refuses, with
// config.attestation_policy_unavailable, every construct outside it rather
// than skipping it.
//
// The subset holds block mappings and sequences, flow mappings and
// sequences, plain, single-quoted, and double-quoted scalars, quoted keys,
// comments, and merge keys (<<). Anchors, aliases, tags, block scalars,
// complex keys, multi-line scalars, directives, and a second document are
// refused. Within the subset the reader follows the Go reader
// (pkg/sync.ReadAttestationBlock, CheckRepeatedKeys, CheckKnownKeys): a key
// given twice in any mapping, a merge key included, refuses the file; a merge
// key supplies defaults and defaults.attestation when the mapping does not
// give them, the earlier source first; a plain scalar takes the tag that
// gopkg.in/yaml.v3 resolves; and the user's own file holds only the known
// keys at its top level and under defaults. A file that Go reads with an
// anchor or a tag is refused here, which fails closed.

import { CODE_POLICY_UNAVAILABLE, fail, type AttestationFailure } from "./failure.js";
import { excludedSubjectCodePoint } from "./record.js";
import { parseGoDuration } from "./record_lock.js";

export type Node =
  | { kind: "map"; entries: Array<{ key: Scalar; value: Node }> }
  | { kind: "seq"; items: Node[] }
  | Scalar;

export interface Scalar {
  kind: "scalar";
  value: string;
  quoted: boolean;
}

class Unsupported extends Error {}

// MAX_NESTING bounds the depth of collections the reader descends into, so
// a deeply nested file is refused with a code rather than overflowing the
// stack. A sync.yaml nests a few levels; yaml.v3 allows 10,000, and a file
// between the two bounds is refused here, which fails closed.
const MAX_NESTING = 256;

const scalar = (value: string, quoted: boolean): Scalar => ({ kind: "scalar", value, quoted });
const NULL = scalar("", false);

// unquote reads a quoted scalar at the start of s and returns its value and
// the rest of s.
function unquote(s: string): { value: string; rest: string } {
  const q = s[0];
  let i = 1;
  let out = "";
  for (;;) {
    if (i >= s.length) throw new Unsupported("a quoted scalar that spans lines");
    const c = s[i];
    if (q === "'" && c === "'") {
      if (s[i + 1] === "'") {
        out += "'";
        i += 2;
        continue;
      }
      return { value: out, rest: s.slice(i + 1) };
    }
    if (q === '"' && c === '"') return { value: out, rest: s.slice(i + 1) };
    if (q === '"' && c === "\\") {
      const { text, length } = yamlEscape(s, i);
      out += text;
      i += length;
      continue;
    }
    out += c;
    i++;
  }
}

// YAML_ESCAPES are the one-character escapes of a double-quoted scalar
// that gopkg.in/yaml.v3 decodes (scannerc.go); every other escape
// character is "unknown escape character" there, \/ included, which JSON
// admits.
const YAML_ESCAPES: Record<string, string> = {
  "0": "\0", a: "\x07", b: "\b", t: "\t", "\t": "\t", n: "\n", v: "\v", f: "\f", r: "\r", e: "\x1b",
  " ": " ", '"': '"', "'": "'", "\\": "\\", N: "\x85", _: "\xa0", L: "\u2028", P: "\u2029",
};
const HEX_LENGTHS: Record<string, number> = { x: 2, u: 4, U: 8 };

// yamlEscape decodes the escape that begins at s[i], a backslash, as
// gopkg.in/yaml.v3 does: a one-character escape of YAML_ESCAPES, or \x,
// \u, or \U with exactly 2, 4, or 8 hexadecimal digits naming a code point
// that is no surrogate and at most U+10FFFF. Any other escape is refused.
function yamlEscape(s: string, i: number): { text: string; length: number } {
  const c = s[i + 1];
  if (c === undefined) throw new Unsupported("a quoted scalar that spans lines");
  if (Object.hasOwn(YAML_ESCAPES, c)) return { text: YAML_ESCAPES[c], length: 2 };
  const n = HEX_LENGTHS[c];
  if (n === undefined) throw new Unsupported("an escape that YAML does not define");
  const digits = s.slice(i + 2, i + 2 + n);
  if (digits.length !== n || !/^[0-9A-Fa-f]+$/.test(digits)) throw new Unsupported("an escape without its hexadecimal digits");
  const cp = Number.parseInt(digits, 16);
  if ((cp >= 0xd800 && cp <= 0xdfff) || cp > 0x10ffff) throw new Unsupported("an escape of no Unicode character");
  return { text: String.fromCodePoint(cp), length: 2 + n };
}

// YAML_PRINTABLE is the character set a YAML stream may hold, as
// gopkg.in/yaml.v3 checks it on input: tab, line feed, carriage return,
// U+0020 to U+007E, U+0085, U+00A0 to U+D7FF, U+E000 to U+FFFD, and
// U+10000 and above.
const NOT_PRINTABLE = /[^\t\n\r\x20-\x7e\x85\xa0-\ud7ff\ue000-\ufffd\u{10000}-\u{10ffff}]/u;

// isBlank reports whether c is white space as gopkg.in/yaml.v3 reads it: a
// space or a tab. Every other space character, such as U+00A0, U+2003,
// U+3000, or U+FEFF, is text there, so the reader never uses String.trim or
// \s, which remove or match them.
const isBlank = (c: string | undefined) => c === " " || c === "\t";

// trimBlankStart, trimBlankEnd, and trimBlank remove leading and trailing
// spaces and tabs. Each scans once, where an end-anchored run such as
// /[ \t]+$/ retries from every start and takes quadratic time.
function trimBlankStart(s: string): string {
  let i = 0;
  while (i < s.length && isBlank(s[i])) i++;
  return s.slice(i);
}
function trimBlankEnd(s: string): string {
  let end = s.length;
  while (end > 0 && isBlank(s[end - 1])) end--;
  return s.slice(0, end);
}
const trimBlank = (s: string) => trimBlankEnd(trimBlankStart(s));

// LINE_BREAK matches a line break as gopkg.in/yaml.v3 reads one: CR LF, a
// lone CR or LF, U+0085, U+2028, or U+2029. A file split on line feeds
// alone would read "\u0085defaults:" or a file of CR line ends as no block,
// where Go reads the block.
const LINE_BREAK = /\r\n|[\r\n\u0085\u2028\u2029]/;

// stripComment removes a trailing comment and white space from plain text,
// where a comment begins at a # after white space.
function stripComment(s: string): string {
  const m = /(^|[ \t])#/.exec(s);
  return trimBlankEnd(m ? s.slice(0, m.index) : s);
}

function refuseIndicator(s: string): void {
  if (/^[&*!|>%@`?]/.test(s)) throw new Unsupported(`the construct ${JSON.stringify(s[0])}`);
}

// flowPlainEnd returns the length of the plain scalar at the start of s in a
// flow collection: it ends before the blanks that precede a ",", "]", or "}",
// a ":" followed by a blank, one of those, or the end, or the end of s. A
// "[" or "{" before that point leaves no scalar. It scans once, where a lazy
// regular expression with a look-ahead over the blanks takes quadratic time
// on a long run of them.
function flowPlainEnd(s: string): number {
  for (let i = 0; ; ) {
    let j = i;
    while (j < s.length && isBlank(s[j])) j++;
    const c = s[j];
    const after = s[j + 1];
    if (j === s.length || c === "," || c === "]" || c === "}") return i;
    if (c === ":" && (after === undefined || isBlank(after) || after === "," || after === "]" || after === "}")) return i;
    if (c === "[" || c === "{") return 0;
    i = j + 1;
  }
}

// Flow collections.
class Flow {
  i = 0;
  private depth = 0;
  constructor(private readonly s: string) {}

  ws(): void {
    while (this.i < this.s.length && /[ \t]/.test(this.s[this.i])) this.i++;
    if (this.s[this.i] === "#" && (this.i === 0 || /[ \t]/.test(this.s[this.i - 1]))) {
      throw new Unsupported("a comment inside a flow collection");
    }
  }

  node(): Node {
    this.ws();
    const c = this.s[this.i];
    if (c !== "{" && c !== "[") return this.scalar(true);
    if (++this.depth > MAX_NESTING) throw new Unsupported(`nesting deeper than ${MAX_NESTING} levels`);
    try {
      return c === "{" ? this.map() : this.seq();
    } finally {
      this.depth--;
    }
  }

  scalar(inFlow: boolean): Scalar {
    this.ws();
    const rest = this.s.slice(this.i);
    refuseIndicator(rest);
    if (rest[0] === '"' || rest[0] === "'") {
      const { value, rest: after } = unquote(rest);
      this.i = this.s.length - after.length;
      return scalar(value, true);
    }
    const end = inFlow ? flowPlainEnd(rest) : rest.length;
    const text = trimBlank(rest.slice(0, end));
    if (text === "" && inFlow) return NULL;
    this.i += end;
    return scalar(text, false);
  }

  map(): Node {
    this.i++;
    const entries: Array<{ key: Scalar; value: Node }> = [];
    for (;;) {
      this.ws();
      if (this.s[this.i] === "}") {
        this.i++;
        return { kind: "map", entries };
      }
      if (this.s[this.i] === "{" || this.s[this.i] === "[") throw new Unsupported("a complex key");
      const key = this.scalar(true);
      this.ws();
      if (this.s[this.i] !== ":") throw new Unsupported("a flow mapping entry with no value");
      this.i++;
      this.ws();
      const value = this.s[this.i] === "," || this.s[this.i] === "}" ? NULL : this.node();
      entries.push({ key, value });
      this.ws();
      if (this.s[this.i] === ",") this.i++;
      else if (this.s[this.i] !== "}") throw new Unsupported("a malformed flow mapping");
    }
  }

  seq(): Node {
    this.i++;
    const items: Node[] = [];
    for (;;) {
      this.ws();
      if (this.s[this.i] === "]") {
        this.i++;
        return { kind: "seq", items };
      }
      const item = this.node();
      this.ws();
      if (this.s[this.i] === ":") throw new Unsupported("a single-pair mapping in a flow sequence");
      items.push(item);
      if (this.s[this.i] === ",") this.i++;
      else if (this.s[this.i] !== "]") throw new Unsupported("a malformed flow sequence");
    }
  }
}

// flowNode parses one flow collection that occupies the whole of text.
function flowNode(text: string): Node {
  const f = new Flow(text);
  const n = f.node();
  f.ws();
  if (f.i !== text.length) throw new Unsupported("text after a flow collection");
  return n;
}

interface Line {
  indent: number;
  text: string;
}

// Block structure.
class Block {
  pos = 0;
  private depth = 0;
  constructor(private readonly lines: Line[]) {}

  peek(): Line | undefined {
    return this.lines[this.pos];
  }

  // node parses the block node whose lines begin at indent.
  node(indent: number): Node {
    const line = this.peek() as Line;
    if (++this.depth > MAX_NESTING) throw new Unsupported(`nesting deeper than ${MAX_NESTING} levels`);
    try {
      if (line.text.startsWith("- ") || line.text === "-") return this.seq(line.indent);
      return this.map(indent);
    } finally {
      this.depth--;
    }
  }

  // value parses what follows "key:" or "- " on a line: rest of the line, or
  // the more indented lines below it.
  value(rest: string, parentIndent: number, seqAllowedAtParent: boolean): Node {
    // A comment after "key:" or "- " leaves the value to the lines below,
    // as in "defaults: # shared" above an indented block. The # follows a
    // blank here, because a key ends at a ":" followed by a blank.
    const blank = trimBlank(rest);
    const text = blank.startsWith("#") ? "" : blank;
    if (text !== "") {
      this.pos++;
      const next = this.peek();
      if (text[0] === "{" || text[0] === "[") {
        const joined = this.flowText(text);
        return flowNode(joined);
      }
      if (next && next.indent > parentIndent) throw new Unsupported("a scalar that spans lines");
      refuseIndicator(text);
      if (text[0] === '"' || text[0] === "'") {
        const { value, rest: after } = unquote(text);
        if (stripComment(after) !== "") throw new Unsupported("text after a quoted scalar");
        return scalar(value, true);
      }
      const plain = stripComment(text);
      if (/:([ \t]|$)/.test(plain)) throw new Unsupported("a mapping inside a plain scalar");
      return scalar(plain, false);
    }
    this.pos++;
    const next = this.peek();
    if (!next) return NULL;
    if (next.indent > parentIndent) return this.node(next.indent);
    if (seqAllowedAtParent && next.indent === parentIndent && (next.text.startsWith("- ") || next.text === "-")) {
      return this.seq(parentIndent);
    }
    return NULL;
  }

  // flowText joins the lines of a flow collection that spans lines.
  flowText(first: string): string {
    let text = first;
    const balanced = (s: string) => {
      let depth = 0;
      let q = "";
      for (let i = 0; i < s.length; i++) {
        const c = s[i];
        if (q) {
          if (c === "\\" && q === '"') i++;
          else if (c === q) q = "";
        } else if (c === '"' || c === "'") q = c;
        else if (c === "{" || c === "[") depth++;
        else if (c === "}" || c === "]") depth--;
        else if (c === "#" && (i === 0 || isBlank(s[i - 1]))) return { depth, end: i };
      }
      return { depth, end: s.length };
    };
    let b = balanced(text);
    while (b.depth > 0) {
      const next = this.peek();
      if (!next) throw new Unsupported("an unterminated flow collection");
      text = text.slice(0, b.end) + " " + next.text;
      this.pos++;
      b = balanced(text);
    }
    return trimBlankEnd(text.slice(0, b.end));
  }

  key(text: string): { key: Scalar; rest: string } {
    refuseIndicator(text);
    if (text[0] === "{" || text[0] === "[") throw new Unsupported("a complex key");
    if (text[0] === '"' || text[0] === "'") {
      const { value, rest } = unquote(text);
      if (!/^[ \t]*:([ \t]|$)/.test(rest)) throw new Unsupported("a quoted key with no value");
      return { key: scalar(value, true), rest: rest.replace(/^[ \t]*:/, "") };
    }
    // The key ends at the first ":" followed by a blank or the end of the
    // line, without the blanks before it.
    let k = 0;
    while (k < text.length && !(text[k] === ":" && (k + 1 === text.length || isBlank(text[k + 1])))) k++;
    const name = trimBlankEnd(text.slice(0, k));
    if (k === text.length || name === "") throw new Unsupported("a line that is no mapping entry");
    return { key: scalar(name, false), rest: text.slice(k + 2) };
  }

  map(indent: number): Node {
    const entries: Array<{ key: Scalar; value: Node }> = [];
    for (;;) {
      const line = this.peek();
      if (!line || line.indent < indent) break;
      if (line.indent > indent) throw new Unsupported("an indentation that starts no block");
      if (line.text.startsWith("- ") || line.text === "-") break;
      const { key, rest } = this.key(line.text);
      entries.push({ key, value: this.value(rest, indent, true) });
    }
    return { kind: "map", entries };
  }

  seq(indent: number): Node {
    const items: Node[] = [];
    for (;;) {
      const line = this.peek();
      if (!line || line.indent !== indent || !(line.text.startsWith("- ") || line.text === "-")) break;
      const body = line.text === "-" ? "" : line.text.slice(2);
      const inner = body.replace(/^ +/, "");
      const col = indent + 2 + (body.length - inner.length);
      if (inner === "" || inner.startsWith("{") || inner.startsWith("[") || /^["']/.test(inner) || !/^[^#]*?:([ \t]|$)/.test(inner)) {
        items.push(this.value(inner, indent, false));
        continue;
      }
      // An item that opens a mapping: the mapping continues at the column
      // of its first key.
      this.lines[this.pos] = { indent: col, text: inner };
      items.push(this.map(col));
    }
    return { kind: "seq", items };
  }
}

// parseSyncYAML parses a sync.yaml in the subset, or throws Unsupported.
export function parseSyncYAML(text: string): Node | undefined {
  if (NOT_PRINTABLE.test(text)) throw new Unsupported("a character that YAML does not allow in a stream");
  const lines: Line[] = [];
  let started = false;
  // A byte order mark is skipped at the start of the stream; elsewhere
  // yaml.v3 reads it as text, as this reader does. yaml.v3 also skips a
  // second mark at the start, and then misreads the columns of what follows
  // it ("\uFEFF\uFEFFa: 1\nb: 2" does not parse, and a later top-level key
  // loses its first character), so a second mark is refused.
  const body = text.replace(/^\uFEFF/, "");
  if (body.startsWith("\uFEFF")) throw new Unsupported("a second byte order mark at the start of the stream");
  for (const raw of body.split(LINE_BREAK)) {
    const trimmed = trimBlank(raw);
    // yaml.v3 refuses a tab in the blanks that begin a line, also on a line
    // that holds nothing else or only a comment ("found character that
    // cannot start any token"), so a blank line with a tab is refused too.
    if (/^[ ]*\t/.test(raw)) throw new Unsupported("a tab in indentation");
    if (trimmed === "" || trimmed.startsWith("#")) continue;
    if (raw.startsWith("%")) throw new Unsupported("a directive");
    if (/^(---|\.\.\.)([ \t]|$)/.test(raw)) {
      if (raw.startsWith("...") || started || trimBlank(stripComment(raw.slice(3))) !== "") {
        throw new Unsupported("a document marker after content");
      }
      continue;
    }
    started = true;
    lines.push({ indent: raw.length - trimBlankStart(raw).length, text: trimmed });
  }
  if (lines.length === 0) return undefined;
  const b = new Block(lines);
  const first = lines[0];
  let root: Node;
  if (first.text[0] === "{" || first.text[0] === "[") {
    root = flowNode(b.flowText(first.text));
    b.pos++;
  } else if (!/:([ \t]|$)/.test(first.text) && !first.text.startsWith("-") && !/^["']/.test(first.text)) {
    root = b.value(first.text, -1, false);
  } else {
    root = b.node(first.indent);
  }
  if (b.pos < lines.length) throw new Unsupported("content after the document");
  return root;
}

// tagOf resolves the tag of a scalar as gopkg.in/yaml.v3 does for a plain
// scalar; a quoted scalar is a string.
export function tagOf(s: Scalar): "null" | "bool" | "int" | "float" | "timestamp" | "str" {
  if (s.quoted) return "str";
  const v = s.value;
  if (["", "~", "null", "Null", "NULL"].includes(v)) return "null";
  if (["true", "True", "TRUE", "false", "False", "FALSE"].includes(v)) return "bool";
  if (/^[-+]?(0b[01_]+|0o[0-7_]+|0x[0-9a-fA-F_]+|[0-9][0-9_]*)$/.test(v)) return "int";
  if (/^[-+]?(\.[0-9]+|[0-9][0-9_]*(\.[0-9_]*)?)([eE][-+]?[0-9]+)?$/.test(v) || /^[-+]?\.(inf|Inf|INF)$|^\.(nan|NaN|NAN)$/.test(v)) {
    return "float";
  }
  if (/^[0-9]{4}-[0-9]{1,2}-[0-9]{1,2}([Tt ]|$)/.test(v)) return "timestamp";
  return "str";
}

const isMergeKey = (k: Scalar) => !k.quoted && k.value === "<<";

// repeatedKey returns a key that one mapping of the document gives twice,
// a merge key included.
function repeatedKey(n: Node): string | undefined {
  if (n.kind === "map") {
    const seen = new Set<string>();
    for (const { key } of n.entries) {
      if (seen.has(key.value)) return key.value;
      seen.add(key.value);
    }
    for (const { value } of n.entries) {
      const k = repeatedKey(value);
      if (k !== undefined) return k;
    }
  }
  if (n.kind === "seq") {
    for (const item of n.items) {
      const k = repeatedKey(item);
      if (k !== undefined) return k;
    }
  }
  return undefined;
}

// lookupMerged returns the value of key in m as YAML reads it: a key of m
// itself, or else a merge key supplies it, the earlier source first.
function lookupMerged(m: Node, key: string): Node | undefined {
  if (m.kind !== "map") return undefined;
  const own = m.entries.find((e) => !isMergeKey(e.key) && e.key.value === key);
  if (own) return own.value;
  for (const e of m.entries) {
    if (!isMergeKey(e.key)) continue;
    const sources = e.value.kind === "seq" ? e.value.items : [e.value];
    for (const src of sources) {
      const n = lookupMerged(src, key);
      if (n) return n;
    }
  }
  return undefined;
}

// The kinds that Go's decode of the sync.yaml schema (yaml.Unmarshal into
// pkg/sync.SyncConfig) admits for each field it types: a string field takes
// any scalar, a list of strings a sequence of scalars, a struct or a map a
// mapping, and null leaves any field unset. Every consumer runs that decode
// first, so a file it refuses, such as "defaults: 3" or a top-level
// sequence, loads for no consumer.
type Kind = "scalar" | "strings" | "map" | "seq" | "any";
const DEFAULTS_SCHEMA: Record<string, Kind> = {
  registry: "scalar", harness: "scalar", target: "scalar", profile: "scalar", identity: "scalar",
  verify_signatures: "scalar", on_unparseable: "scalar", min_server_version: "scalar", attestation: "any",
};
const PROFILE_SCHEMA: Record<string, Kind> = {
  include: "strings", exclude: "strings", type: "strings", target: "scalar", harness: "scalar", min_server_version: "scalar",
};
const TARGET_SCHEMA: Record<string, Kind> = {
  id: "scalar", kind: "scalar", harness: "scalar", target: "scalar", profile: "scalar", include: "strings", exclude: "strings",
  type: "strings", harnesses: "strings", git: "map", commit_message: "scalar", identity: "scalar", plugins: "seq", workflow: "map",
};

function isNullNode(n: Node): boolean {
  return n.kind === "scalar" && tagOf(n) === "null";
}

function kindOk(n: Node, k: Kind): boolean {
  if (k === "any" || isNullNode(n)) return true;
  if (k === "scalar") return n.kind === "scalar";
  if (k === "map") return n.kind === "map";
  if (k === "seq") return n.kind === "seq";
  return n.kind === "seq" && n.items.every((i) => i.kind === "scalar");
}

// fieldsOk checks the typed fields of a mapping; a key outside the schema is
// ignored, as the decode ignores it.
function fieldsOk(m: Node, schema: Record<string, Kind>): boolean {
  if (isNullNode(m)) return true;
  if (m.kind !== "map") return false;
  return m.entries.every((e) => !Object.hasOwn(schema, e.key.value) || isMergeKey(e.key) || kindOk(e.value, schema[e.key.value]));
}

// schemaViolation returns the field of the document that the schema decode
// refuses, or undefined.
function schemaViolation(root: Node): string | undefined {
  if (isNullNode(root)) return undefined;
  if (root.kind !== "map") return "the document is not a mapping";
  for (const { key, value } of root.entries) {
    if (isMergeKey(key)) continue;
    if (key.value === "defaults" && !fieldsOk(value, DEFAULTS_SCHEMA)) return "defaults";
    if (key.value === "profiles") {
      if (isNullNode(value)) continue;
      if (value.kind !== "map" || !value.entries.every((e) => fieldsOk(e.value, PROFILE_SCHEMA))) return "profiles";
    }
    if (key.value === "targets") {
      if (isNullNode(value)) continue;
      if (value.kind !== "seq" || !value.items.every((t) => fieldsOk(t, TARGET_SCHEMA))) return "targets";
    }
  }
  return undefined;
}

const TOP_KEYS = ["defaults", "listing_budgets", "profiles", "targets"];
const DEFAULTS_KEYS = [
  "registry", "harness", "target", "profile", "identity", "verify_signatures", "on_unparseable", "min_server_version",
  "attestation",
];
const BLOCK_KEYS = ["policy", "policy_file", "trusted_root_file", "root_max_age", "overlay", "layer_roots", "pin_signers"];

// checkKnownKeys applies the Known keys rule of §4.7.11 to the user's own
// sync.yaml: a top-level key other than defaults, listing_budgets, profiles,
// and targets, and a key under defaults that §7.5.2 does not name, refuse it.
function checkKnownKeys(root: Node): string | undefined {
  if (root.kind !== "map") return undefined;
  for (const { key } of root.entries) if (!TOP_KEYS.includes(key.value) || isMergeKey(key)) return key.value;
  for (const { key, value } of root.entries) {
    if (key.value !== "defaults" || value.kind !== "map") continue;
    for (const e of value.entries) if (!DEFAULTS_KEYS.includes(e.key.value) || isMergeKey(e.key)) return `defaults.${e.key.value}`;
  }
  return undefined;
}

// AttestationKeys are the decoded keys of a defaults.attestation block; a
// key the block leaves unset or null is absent.
export interface AttestationKeys {
  policy?: string;
  policy_file?: string;
  trusted_root_file?: string;
  root_max_age?: string;
  overlay?: string;
  layer_roots?: Record<string, string>;
  pin_signers?: boolean;
}

function checkLayerRoot(root: string): boolean {
  // Leading and trailing slashes are removed by a scan, where /\/+$/ takes
  // quadratic time on a long run of slashes inside the root.
  let start = 0;
  let end = root.length;
  while (start < end && root[start] === "/") start++;
  while (end > start && root[end - 1] === "/") end--;
  const trimmed = root.slice(start, end);
  if (trimmed === "") return true;
  if (trimmed.split("/").some((s) => s === "" || s === "." || s === "..")) return false;
  return !Array.from(trimmed, (c) => c.codePointAt(0) as number).some(excludedSubjectCodePoint);
}

function decodeBlock(node: Node, where: string): AttestationKeys {
  const refuse = (detail: string): never => {
    throw fail(CODE_POLICY_UNAVAILABLE, "", `${where}: ${detail}`);
  };
  if (node.kind !== "map") refuse("defaults.attestation is not a mapping");
  const out: AttestationKeys = {};
  const seen = new Set<string>();
  for (const { key, value } of (node as Extract<Node, { kind: "map" }>).entries) {
    if (!BLOCK_KEYS.includes(key.value) || seen.has(key.value) || isMergeKey(key)) {
      refuse(`defaults.attestation: key ${JSON.stringify(key.value)} is unknown or given twice`);
    }
    seen.add(key.value);
    if (value.kind === "scalar" && tagOf(value) === "null") continue;
    if (key.value === "layer_roots") {
      if (value.kind !== "map") refuse("defaults.attestation.layer_roots: want a mapping of layer IDs to roots");
      const roots: Record<string, string> = {};
      for (const e of (value as Extract<Node, { kind: "map" }>).entries) {
        // A layer ID is a string, so a key that YAML reads as another type,
        // such as 123, true, or ~, is a value of another type (§7.5).
        if (tagOf(e.key) !== "str") refuse("defaults.attestation.layer_roots: want layer ID strings");
        if (e.value.kind !== "scalar" || tagOf(e.value) !== "str") refuse("defaults.attestation.layer_roots: want root strings");
        if (Object.hasOwn(roots, e.key.value)) refuse(`defaults.attestation.layer_roots: layer ${JSON.stringify(e.key.value)} is given twice`);
        if (!checkLayerRoot((e.value as Scalar).value)) refuse(`defaults.attestation.layer_roots: layer ${JSON.stringify(e.key.value)} has an invalid root`);
        roots[e.key.value] = (e.value as Scalar).value;
      }
      out.layer_roots = roots;
      continue;
    }
    if (key.value === "pin_signers") {
      if (value.kind !== "scalar" || tagOf(value) !== "bool") refuse("defaults.attestation.pin_signers: want a boolean");
      out.pin_signers = /^(true|True|TRUE)$/.test((value as Scalar).value);
      continue;
    }
    if (value.kind !== "scalar" || tagOf(value) !== "str") refuse(`defaults.attestation.${key.value}: want a string`);
    const v = (value as Scalar).value;
    if (key.value === "policy" && !["none", "warn", "require"].includes(v)) {
      refuse(`defaults.attestation.policy: want none, warn, or require, got ${JSON.stringify(v)}`);
    }
    // An empty defaults.attestation value is never unset, so an empty path
    // refuses rather than reading as no file (§4.7.11 Keys).
    if ((key.value === "policy_file" || key.value === "trusted_root_file") && v === "") {
      refuse(`defaults.attestation.${key.value}: want a path, got an empty string`);
    }
    if (key.value === "overlay" && v !== "allow" && v !== "deny") {
      refuse(`defaults.attestation.overlay: want allow or deny, got ${JSON.stringify(v)}`);
    }
    if (key.value === "root_max_age" && !((parseGoDuration(v) ?? -1) >= 0)) {
      refuse(`defaults.attestation.root_max_age: want a duration of zero or more, got ${JSON.stringify(v)}`);
    }
    (out as Record<string, unknown>)[key.value] = v;
  }
  return out;
}

// readAttestationBlock reads the defaults.attestation block of a sync.yaml
// text. user marks the user's own file, which the Known keys rule governs.
// Every refusal is config.attestation_policy_unavailable naming the file.
//
// Spec: §7.5.2 (defaults.attestation), §4.7.11 (Known keys)
export function readAttestationBlock(text: string, file: string, user: boolean): AttestationKeys | undefined {
  const refuse = (detail: string): AttestationFailure => fail(CODE_POLICY_UNAVAILABLE, "", `${file}: ${detail}`);
  let root: Node | undefined;
  try {
    root = parseSyncYAML(text);
  } catch (e) {
    // Any other failure of the reader, such as a stack overflow that the
    // depth bound should prevent, is a refusal with a code too, so the
    // workspace_file rule still decides an ancestor's file.
    const what = e instanceof Unsupported ? e.message : "a document the reader cannot read";
    throw refuse(`the SDK reads sync.yaml without a YAML library and does not read ${what}; write the file in block form`);
  }
  if (!root) return undefined;
  const wrong = schemaViolation(root);
  if (wrong !== undefined) throw refuse(`the sync.yaml schema refuses ${wrong}`);
  const dup = repeatedKey(root);
  if (dup !== undefined) throw refuse(`key ${JSON.stringify(dup)} is given twice in one mapping`);
  if (user) {
    const unknown = checkKnownKeys(root);
    if (unknown !== undefined) throw refuse(`unknown key ${JSON.stringify(unknown)}`);
  }
  if (root.kind !== "map") return undefined;
  const defaults = lookupMerged(root, "defaults");
  if (!defaults || defaults.kind !== "map") return undefined;
  const block = lookupMerged(defaults, "attestation");
  if (!block || (block.kind === "scalar" && tagOf(block) === "null")) return undefined;
  return decodeBlock(block, file);
}
