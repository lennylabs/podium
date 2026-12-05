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
// keys at its top level and under defaults. A file that Go reads with a tag
// is refused here, which fails closed. Go refuses an anchor or an alias as
// this reader does (§7.5.2 YAML anchors and aliases).

import { LAYER_ID_RULE, validLayerID } from "../layerid.js";
import { CODE_POLICY_UNAVAILABLE, fail, type AttestationFailure } from "./failure.js";
import { excludedSubjectCodePoint } from "./record.js";
import { parseGoDuration, parseGoDurationNs } from "./record_lock.js";

export type Node =
  | { kind: "map"; entries: Array<{ key: Scalar; value: Node }> }
  | { kind: "seq"; items: Node[] }
  | Scalar;

export interface Scalar {
  kind: "scalar";
  value: string;
  quoted: boolean;
  // tag is the explicit tag of the scalar in short form ("!!bool",
  // "!custom"), set only by a parse that admits tags (parseSyncYAML with
  // tags) and only when the text carries one.
  tag?: string;
}

class Unsupported extends Error {}

// AnchorConstruct is the Unsupported refusal of an anchor or an alias, which
// Go refuses too (§7.5.2 YAML anchors and aliases), so a reader of a single
// key can skip the file as Go's readers skip it (holdsAnchor).
class AnchorConstruct extends Unsupported {}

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
    if (i >= s.length || s[i] === "\n") throw new Unsupported("a quoted scalar that spans lines");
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
  if (/^[&*]/.test(s)) throw new AnchorConstruct(`the construct ${JSON.stringify(s[0])}`);
  if (/^[!|>%@`?]/.test(s)) throw new Unsupported(`the construct ${JSON.stringify(s[0])}`);
}

// YAML_CORE_PREFIX is the prefix of the tags of the YAML core schema, which
// a verbatim tag spells out and the "!!" shorthand abbreviates.
const YAML_CORE_PREFIX = "tag:yaml.org,2002:";

// takeTag splits an explicit tag from the start of s, a node's text: "!!x",
// a local "!x", or a verbatim "!<...>". It returns the tag in short form, as
// yaml.v3's Node.ShortTag writes it, so a verbatim core tag reads as its
// "!!" form, and the text after the tag and its blanks. A tag that a blank
// or the end does not follow is no tag, and the reader refuses it.
function takeTag(s: string): { tag: string; rest: string } {
  const m = /^!(<[^>]*>|[^ \t,[\]{}]*)/.exec(s) as RegExpExecArray;
  const after = s.slice(m[0].length);
  if (after !== "" && !isBlank(after[0])) throw new Unsupported("a tag that no blank follows");
  let tag = m[0];
  if (tag.startsWith("!<")) {
    const verbatim = tag.slice(2, -1);
    tag = verbatim.startsWith(YAML_CORE_PREFIX) ? "!!" + verbatim.slice(YAML_CORE_PREFIX.length) : tag;
  }
  return { tag, rest: trimBlankStart(after) };
}

// MAX_SIMPLE_KEY is the most characters that gopkg.in/yaml.v3 (and PyYAML)
// let lie between the start of a key that has no "?" and its ":"
// (yaml_simple_key_is_valid); a longer key is no key there, and the file
// does not parse.
const MAX_SIMPLE_KEY = 1024;

// refuseLongKey refuses a key whose text from its first character to its
// ":" is longer than MAX_SIMPLE_KEY characters, counted as code points, as
// yaml.v3 counts them.
function refuseLongKey(text: string): void {
  let n = 0;
  for (const _ of text) if (++n > MAX_SIMPLE_KEY) throw new Unsupported("a key longer than 1024 characters");
}

// refuseBlockIndicator refuses a block key or value that begins with a token
// gopkg.in/yaml.v3 reads as structure rather than as a plain scalar: a ",",
// "]", or "}", and a "-" or ":" followed by a blank or the end, which is a
// sequence entry or a value that the context does not admit ("key: -").
function refuseBlockIndicator(s: string): void {
  if (",]}".includes(s[0]) || ("-:".includes(s[0]) && (s.length === 1 || isBlank(s[1])))) {
    throw new Unsupported(`the construct ${JSON.stringify(s[0])}`);
  }
}

// isFlowSpace reports whether c separates tokens in a flow collection: a
// blank, or the line feed that joins the lines of a collection that spans
// lines (Block.flowText).
const isFlowSpace = (c: string | undefined) => isBlank(c) || c === "\n";

// flowPlainEnd returns the length of the plain scalar at the start of s in a
// flow collection, as gopkg.in/yaml.v3 ends one (scannerc.go,
// yaml_parser_scan_plain_scalar): before the white space that precedes a
// ",", "?", "[", "]", "{", or "}", or a ":" followed by white space or the
// end. A ":" followed by a flow indicator does not end it, so "{overlay:}"
// holds the key "overlay:". It scans once, where a lazy regular expression
// with a look-ahead over the blanks takes quadratic time on a long run of
// them.
function flowPlainEnd(s: string): number {
  for (let i = 0; ; ) {
    let j = i;
    while (j < s.length && isFlowSpace(s[j])) j++;
    const c = s[j];
    if (j === s.length || ",?[]{}".includes(c)) return i;
    if (c === ":" && (j + 1 === s.length || isFlowSpace(s[j + 1]))) return i;
    i = j + 1;
  }
}

// Flow collections.
class Flow {
  i = 0;
  private depth = 0;
  constructor(private readonly s: string) {}

  // ws skips white space and reports whether it crossed a line break. A
  // "#" where a token begins starts a comment in yaml.v3, also with no blank
  // before it, as in "{a: b,#: c}", so the reader refuses it.
  ws(): boolean {
    const start = this.i;
    while (this.i < this.s.length && isFlowSpace(this.s[this.i])) this.i++;
    if (this.s[this.i] === "#") throw new Unsupported("a comment inside a flow collection");
    return this.s.slice(start, this.i).includes("\n");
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
    // In a flow collection a ":" is always a value indicator, and a "-"
    // before white space a sequence entry, so neither begins a scalar.
    if (rest[0] === ":" || (rest[0] === "-" && (rest.length === 1 || isFlowSpace(rest[1])))) {
      throw new Unsupported(`the construct ${JSON.stringify(rest[0])}`);
    }
    if (rest[0] === '"' || rest[0] === "'") {
      const { value, rest: after } = unquote(rest);
      this.i = this.s.length - after.length;
      return scalar(value, true);
    }
    const end = inFlow ? flowPlainEnd(rest) : rest.length;
    const text = trimBlank(rest.slice(0, end));
    // yaml.v3 folds a plain scalar that spans lines and keeps U+2028 and
    // U+2029 in it, which the joined lines no longer tell apart, and it
    // refuses such a scalar as a key, so the reader refuses it.
    if (text.includes("\n")) throw new Unsupported("a scalar that spans lines");
    // A plain scalar that yaml.v3 ends at "?", "[", or "{" is followed by a
    // token that no flow entry continues with.
    let next = end;
    while (next < rest.length && isFlowSpace(rest[next])) next++;
    if (inFlow && text !== "" && next < rest.length && "?[{".includes(rest[next])) {
      throw new Unsupported(`the construct ${JSON.stringify(rest[next])} after a plain scalar`);
    }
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
      if (this.s[this.i] === ":") throw new Unsupported("a flow mapping entry with no key");
      const keyStart = this.i;
      const key = this.scalar(true);
      // A flow key is a simple key, which yaml.v3 refuses across a line
      // break, every kind of break included (Block.flowText joins them).
      if (this.ws()) throw new Unsupported("a flow key followed by a line break");
      if (this.s[this.i] !== ":") throw new Unsupported("a flow mapping entry with no value");
      refuseLongKey(this.s.slice(keyStart, this.i));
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
      // yaml.v3 refuses an entry with no node, as in "[,a]" or "[a,,b]"
      // ("did not find expected node content").
      if (this.s[this.i] === ",") throw new Unsupported("an empty flow sequence entry");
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
  // tags admits an explicit tag before a block mapping value.
  constructor(
    private readonly lines: Line[],
    private readonly tags = false,
  ) {}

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
    let text = blank.startsWith("#") ? "" : blank;
    if (this.tags && text[0] === "!") {
      // A tagged value: the tag applies to the scalar after it on the line,
      // and an empty one when nothing but a comment follows.
      const { tag, rest: body } = takeTag(text);
      text = body.startsWith("#") ? "" : body;
      if (text[0] === "!") throw new Unsupported("a second tag");
      if (text === "" || (text[0] !== "{" && text[0] !== "[")) {
        const n = text === "" ? (this.pos++, scalar("", false)) : this.value(text, parentIndent, seqAllowedAtParent);
        if (text === "") {
          const next = this.peek();
          if (next && next.indent > parentIndent) throw new Unsupported("a tagged collection");
        }
        if (n.kind !== "scalar") throw new Unsupported("a tagged collection");
        return { ...n, tag };
      }
    }
    if (text !== "") {
      this.pos++;
      const next = this.peek();
      if (text[0] === "{" || text[0] === "[") {
        const joined = this.flowText(text);
        return flowNode(joined);
      }
      if (next && next.indent > parentIndent) throw new Unsupported("a scalar that spans lines");
      refuseIndicator(text);
      refuseBlockIndicator(text);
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
        else if (c === "#" && (i === 0 || isFlowSpace(s[i - 1]))) return { depth, end: i };
      }
      return { depth, end: s.length };
    };
    let b = balanced(text);
    while (b.depth > 0) {
      const next = this.peek();
      if (!next) throw new Unsupported("an unterminated flow collection");
      // A line feed joins the lines, so Flow can refuse a key and its ":"
      // on two lines and a scalar that spans lines; every kind of line
      // break was split on, so the joined text tells none apart.
      text = text.slice(0, b.end) + "\n" + next.text;
      this.pos++;
      b = balanced(text);
    }
    return trimBlankEnd(text.slice(0, b.end));
  }

  key(text: string): { key: Scalar; rest: string } {
    refuseIndicator(text);
    refuseBlockIndicator(text);
    if (text[0] === "{" || text[0] === "[") throw new Unsupported("a complex key");
    if (text[0] === '"' || text[0] === "'") {
      const { value, rest } = unquote(text);
      if (!/^[ \t]*:([ \t]|$)/.test(rest)) throw new Unsupported("a quoted key with no value");
      refuseLongKey(text.slice(0, text.length - trimBlankStart(rest).length));
      return { key: scalar(value, true), rest: rest.replace(/^[ \t]*:/, "") };
    }
    // The key ends at the first ":" followed by a blank or the end of the
    // line, without the blanks before it.
    let k = 0;
    while (k < text.length && !(text[k] === ":" && (k + 1 === text.length || isBlank(text[k + 1])))) k++;
    const name = trimBlankEnd(text.slice(0, k));
    if (k === text.length || name === "") throw new Unsupported("a line that is no mapping entry");
    refuseLongKey(text.slice(0, k));
    // yaml.v3 ends the key at a comment, and the scalar then runs on to the
    // next line, so "defaults #x:" is no key there.
    if (/[ \t]#/.test(name)) throw new Unsupported("a comment inside a key");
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

// refuseEntryTab refuses a tab in the blanks after a "-" that begins an
// entry of a block sequence, on the raw line, before the blanks at its end
// are trimmed: yaml.v3 reads no tab there ("found character that cannot
// start any token"), because a simple key may follow, so "- \tx", "-\t",
// and "- \t" with nothing after it do not parse.
function refuseEntryTab(raw: string): void {
  let rest = trimBlankStart(raw);
  while (rest[0] === "-" && (rest.length === 1 || isBlank(rest[1]))) {
    const after = rest.slice(1);
    const item = trimBlankStart(after);
    if (after.slice(0, after.length - item.length).includes("\t")) throw new Unsupported("a tab after a sequence entry");
    rest = item;
  }
}

// holdsAnchor reports whether the reader stops at a YAML anchor or alias in
// text, a file that Go refuses (§7.5.2 YAML anchors and aliases). The reader
// stops at the first construct outside its subset, so an anchor after
// another such construct, or in a second document, is not reported.
export function holdsAnchor(text: string): boolean {
  try {
    parseSyncYAML(text);
  } catch (e) {
    return e instanceof AnchorConstruct;
  }
  return false;
}

// parseSyncYAML parses a sync.yaml in the subset, or throws Unsupported.
// tags admits an explicit tag on a block mapping value, which the reader of
// defaults.require_layer_verification decodes; every other reader refuses
// a tag.
export function parseSyncYAML(text: string, tags = false): Node | undefined {
  if (NOT_PRINTABLE.test(text)) throw new Unsupported("a character that YAML does not allow in a stream");
  const lines: Line[] = [];
  let started = false;
  let marked = false;
  // A byte order mark is skipped at the start of the stream; elsewhere
  // yaml.v3 reads it as text, as this reader does. yaml.v3 also skips a
  // second mark at the start, and then misreads the columns of what follows
  // it ("\uFEFF\uFEFFa: 1\nb: 2" does not parse, and a later top-level key
  // loses its first character), so the Go reader refuses a second mark
  // (checkLeadingMarks), and so does this one.
  const body = text.replace(/^\uFEFF/, "");
  if (body.startsWith("\uFEFF")) throw new Unsupported("a second byte order mark at the start of the stream");
  for (const raw of body.split(LINE_BREAK)) {
    const trimmed = trimBlank(raw);
    // yaml.v3 refuses a tab in the blanks that begin a line, also on a line
    // that holds nothing else or only a comment ("found character that
    // cannot start any token"), so a blank line with a tab is refused too.
    if (/^[ ]*\t/.test(raw)) throw new Unsupported("a tab in indentation");
    refuseEntryTab(raw);
    if (trimmed === "" || trimmed.startsWith("#")) continue;
    if (raw.startsWith("%")) throw new Unsupported("a directive");
    if (/^(---|\.\.\.)([ \t]|$)/.test(raw)) {
      if (raw.startsWith("...") || started || trimBlank(stripComment(raw.slice(3))) !== "") {
        throw new Unsupported("a document marker after content");
      }
      // A second "---" ends the first document, which Go reads alone, so
      // "---\n---\ndefaults: ..." holds no block for Go.
      if (marked) throw new Unsupported("a second document");
      marked = true;
      continue;
    }
    started = true;
    lines.push({ indent: raw.length - trimBlankStart(raw).length, text: trimmed });
  }
  if (lines.length === 0) return undefined;
  const b = new Block(lines, tags);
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

type Tag = "null" | "bool" | "int" | "float" | "timestamp" | "merge" | "str";

// RESOLVED are the plain scalars that yaml.v3 resolves by name (resolve.go).
const RESOLVED: Record<string, Tag> = {
  "": "null", "~": "null", null: "null", Null: "null", NULL: "null",
  true: "bool", True: "bool", TRUE: "bool", false: "bool", False: "bool", FALSE: "bool",
  ".nan": "float", ".NaN": "float", ".NAN": "float", ".inf": "float", ".Inf": "float", ".INF": "float",
  "+.inf": "float", "+.Inf": "float", "+.INF": "float", "-.inf": "float", "-.Inf": "float", "-.INF": "float",
  "<<": "merge",
};
const DECIMAL = /^[-+]?(\.[0-9]+|[0-9]+(\.[0-9]*)?)([eE][-+]?[0-9]+)?$/;
const INT64_MIN = -(2n ** 63n);
const INT64_MAX = 2n ** 63n - 1n;
const UINT64_MAX = 2n ** 64n - 1n;
const PREFIXES: Record<string, number> = { "0x": 16, "0b": 2, "0o": 8 };
const LITERALS: Record<number, string> = { 2: "0b", 8: "0o", 10: "", 16: "0x" };

// goInt reports whether Go's strconv.ParseInt (or ParseUint, when signed is
// false) takes s in the base given, or in the base its prefix names when
// base is 0.
function goInt(s: string, base = 0, signed = true): boolean {
  let neg = false;
  if (s[0] === "+" || s[0] === "-") {
    if (!signed) return false;
    neg = s[0] === "-";
    s = s.slice(1);
  }
  if (base === 0) {
    const named = PREFIXES[s.slice(0, 2).toLowerCase()];
    if (named !== undefined) {
      base = named;
      s = s.slice(2);
    } else if (s.startsWith("0") && s.length > 1) {
      base = 8;
      s = s.slice(1);
    } else {
      base = 10;
    }
  }
  const digits = "0123456789abcdefABCDEF".slice(0, base <= 10 ? base : 10 + 2 * (base - 10));
  if (s === "" || [...s].some((c) => !digits.includes(c))) return false;
  const n = BigInt(LITERALS[base] + s) * (neg ? -1n : 1n);
  return n >= (signed ? INT64_MIN : 0n) && n <= (signed ? INT64_MAX : UINT64_MAX);
}

// goFloat reports whether Go's strconv.ParseFloat takes s, a decimal form,
// within the range of a float64.
const goFloat = (s: string) => DECIMAL.test(s) && Number.isFinite(Number(s));

// underscoreOK ports strconv's underscoreOK for a scalar with no sign or
// base prefix: each "_" lies between two digits.
function underscoreOK(s: string): boolean {
  let saw = "^";
  for (const c of s) {
    if (c >= "0" && c <= "9") saw = "0";
    else if (c === "_") {
      if (saw !== "0") return false;
      saw = "_";
    } else if (saw === "_") return false;
    else saw = "!";
  }
  return saw !== "_";
}

// goFloatDot reports whether strconv.ParseFloat takes s, a scalar that
// begins with ".", which yaml.v3 parses as it is: ParseFloat reads an
// underscore between two digits, so ".1_0" is a float.
const goFloatDot = (s: string) => underscoreOK(s) && goFloat(s.replaceAll("_", ""));

const TIMESTAMPS = [
  /^([0-9]{4})-([0-9]{1,2})-([0-9]{1,2})[Tt]([0-9]{1,2}):([0-9]{1,2}):([0-9]{1,2})(\.[0-9]+)?(Z|[-+][0-9]{2}:[0-9]{2})$/,
  /^([0-9]{4})-([0-9]{1,2})-([0-9]{1,2}) ([0-9]{1,2}):([0-9]{1,2}):([0-9]{1,2})(\.[0-9]+)?$/,
  /^([0-9]{4})-([0-9]{1,2})-([0-9]{1,2})$/,
];

// validDate reports whether a year, month, and day name a day of the
// proleptic Gregorian calendar, year 0 included, as Go's time.Parse checks.
function validDate(y: number, m: number, d: number): boolean {
  const leap = y % 4 === 0 && (y % 100 !== 0 || y % 400 === 0);
  const days = [31, leap ? 29 : 28, 31, 30, 31, 30, 31, 31, 30, 31, 30, 31];
  return m >= 1 && m <= 12 && d >= 1 && d <= days[m - 1];
}

// timestamp reports whether s takes one of the timestamp formats that
// yaml.v3 tries (allowedTimestampFormats) and names a valid time.
function timestamp(s: string): boolean {
  return TIMESTAMPS.some((re) => {
    const m = re.exec(s);
    if (!m) return false;
    const [y, mo, d, h = 0, mi = 0, se = 0] = m.slice(1, 7).map(Number);
    return validDate(y, mo, d) && h < 24 && mi < 60 && se < 60;
  });
}

// tagOf resolves the tag of a scalar as gopkg.in/yaml.v3 does for a plain
// scalar (resolve.go, resolve), and a quoted scalar is a string. It follows
// go_tag of podium-py: the first character selects the forms tried, an
// integer is what strconv.ParseInt or ParseUint takes once the underscores
// are removed, so 0X1, 0B1, 0O7, and +_1 are integers, and a number outside
// the range of a float64 is a string.
export function tagOf(s: Scalar): Tag {
  if (s.quoted) return "str";
  const v = s.value;
  if (Object.hasOwn(RESOLVED, v)) return RESOLVED[v];
  const c = v[0];
  if (c === ".") return goFloatDot(v) ? "float" : "str";
  if (!"+-0123456789".includes(c)) return "str";
  if (timestamp(v)) return "timestamp";
  const plain = v.replaceAll("_", "");
  if (goInt(plain) || goInt(plain, 0, false)) return "int";
  if (goFloat(plain)) return "float";
  for (const [prefix, base] of [["0b", 2], ["-0b", 2], ["0o", 8], ["-0o", 8]] as const) {
    if (plain.startsWith(prefix)) {
      const rest = (prefix[0] === "-" ? "-" : "") + plain.slice(prefix.length);
      return goInt(rest, base) || goInt(rest, base, false) ? "int" : "str";
    }
  }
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
// any scalar, a list of strings a sequence of scalars, a bool field a
// boolean or a YAML 1.1 boolean word, a duration field (Command.Timeout) a
// scalar that is a Go duration, a struct or a map a mapping whose fields
// have their kinds, and null leaves any field unset. A merge key (<<) of a
// decoded mapping takes a mapping or a sequence of mappings, whose fields
// have the kinds of the mapping they merge into. Every consumer runs that
// decode first, so a file it refuses, such as "defaults: 3", a top-level
// sequence, or a workflow command with "timeout: 30", loads for no consumer.
type Kind =
  | "scalar"
  | "strings"
  | "bool"
  | "duration"
  | "any"
  | { struct: Record<string, Kind> }
  | { list: Kind }
  | { mapOf: Kind };

const COMMAND_SCHEMA: Kind = {
  struct: { run: "strings", sh: "scalar", skip_if_no_changes: "bool", continue_on_error: "bool", timeout: "duration" },
};
const TARGET_SCHEMA: Kind = {
  struct: {
    id: "scalar", kind: "scalar", harness: "scalar", target: "scalar", profile: "scalar", include: "strings", exclude: "strings",
    type: "strings", harnesses: "strings", commit_message: "scalar", identity: "scalar",
    git: { struct: { remote: "scalar", branch: "scalar" } },
    plugins: { list: { struct: { name: "scalar", description: "scalar", include: "strings", exclude: "strings", type: "strings" } } },
    workflow: {
      struct: {
        prepare: { list: COMMAND_SCHEMA }, publish: { list: COMMAND_SCHEMA },
        prepare_on_error: { list: COMMAND_SCHEMA }, publish_on_error: { list: COMMAND_SCHEMA },
      },
    },
  },
};
const SYNC_CONFIG_SCHEMA: Kind = {
  struct: {
    defaults: {
      struct: {
        registry: "scalar", harness: "scalar", target: "scalar", profile: "scalar", identity: "scalar",
        verify_signatures: "scalar", on_unparseable: "scalar", min_server_version: "scalar", attestation: "any",
        // Go holds the key as an undecoded node, so its type never fails the
        // decode of the file; readLayerVerification decodes it.
        require_layer_verification: "any",
      },
    },
    listing_budgets: "any",
    profiles: {
      mapOf: {
        struct: {
          include: "strings", exclude: "strings", type: "strings", target: "scalar", harness: "scalar", min_server_version: "scalar",
        },
      },
    },
    targets: { list: TARGET_SCHEMA },
  },
};

// YAML11_BOOLS are the words that yaml.v3 decodes into a bool field besides
// the YAML 1.2 booleans, for compatibility with YAML 1.1.
const YAML11_BOOLS = ["y", "Y", "yes", "Yes", "YES", "on", "On", "ON", "n", "N", "no", "No", "NO", "off", "Off", "OFF"];

function isNullNode(n: Node): boolean {
  return n.kind === "scalar" && tagOf(n) === "null";
}

// kindOk reports whether the schema decode admits n for a field of kind k.
// A key of a struct outside its fields is ignored, as the decode ignores it.
function kindOk(n: Node, k: Kind): boolean {
  if (k === "any" || isNullNode(n)) return true;
  if (n.kind === "scalar") {
    if (k === "scalar") return true;
    if (k === "bool") return tagOf(n) === "bool" || (tagOf(n) === "str" && YAML11_BOOLS.includes(n.value));
    return k === "duration" && parseGoDurationNs(n.value) !== undefined;
  }
  if (typeof k === "string") return k === "strings" && n.kind === "seq" && n.items.every((i) => i.kind === "scalar");
  if ("list" in k) return n.kind === "seq" && n.items.every((i) => kindOk(i, k.list));
  if (n.kind !== "map") return false;
  return n.entries.every((e) => {
    if (isMergeKey(e.key)) {
      const sources = e.value.kind === "seq" ? e.value.items : [e.value];
      return sources.every((src) => src.kind === "map" && kindOk(src, k));
    }
    if ("mapOf" in k) return kindOk(e.value, k.mapOf);
    return !Object.hasOwn(k.struct, e.key.value) || kindOk(e.value, k.struct[e.key.value]);
  });
}

const TOP_KEYS = ["defaults", "listing_budgets", "profiles", "targets"];
const DEFAULTS_KEYS = [
  "registry", "harness", "target", "profile", "identity", "verify_signatures", "require_layer_verification", "on_unparseable", "min_server_version",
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
        // A key that breaks the §4.6 layer ID rule names no layer, so the
        // policy does not load.
        if (!validLayerID(e.key.value)) refuse(`defaults.attestation.layer_roots: layer ${JSON.stringify(e.key.value)}: ${LAYER_ID_RULE}`);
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

// decodeSyncYAML decodes the bytes of a sync.yaml as UTF-8 and throws on a
// byte sequence that is no UTF-8, an overlong form or an encoded surrogate
// included, which yaml.v3 refuses ("invalid leading UTF-8 octet"); a
// decoder that replaces them with U+FFFD would read the rest of the file.
// A byte order mark is kept for parseSyncYAML, which strips one.
export function decodeSyncYAML(bytes: Uint8Array): string {
  return new TextDecoder("utf-8", { fatal: true, ignoreBOM: true }).decode(bytes);
}

// readAttestationBlock reads the defaults.attestation block of a sync.yaml
// text. user marks the user's own file, which the Known keys rule governs.
// Every refusal is config.attestation_policy_unavailable naming the file.
//
// Spec: §7.5.2 (defaults.attestation), §4.7.11 (Known keys)
export function readAttestationBlock(content: string | Uint8Array, file: string, user: boolean): AttestationKeys | undefined {
  const refuse = (detail: string): AttestationFailure => fail(CODE_POLICY_UNAVAILABLE, "", `${file}: ${detail}`);
  let text: string;
  try {
    text = typeof content === "string" ? content : decodeSyncYAML(content);
  } catch {
    throw refuse("the file is not UTF-8 text");
  }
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
  if (!kindOk(root, SYNC_CONFIG_SCHEMA)) throw refuse("the sync.yaml schema refuses the document");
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

// LayerVerificationSetting is the decoded defaults.require_layer_verification
// of one sync.yaml: set is false when the file leaves the key unset.
export interface LayerVerificationSetting {
  required: boolean;
  set: boolean;
}

// readLayerVerification reads defaults.require_layer_verification from the
// text of one sync.yaml, the port of pkg/sync layerVerificationNode. A file
// the reader or the schema refuses contributes nothing, as Go's
// ReadConfigFile skips it, and so does a key that is absent, null, or the
// empty string. A YAML boolean is its value, and a string must be exactly
// true or false. Any other scalar, a sequence, or a mapping throws an Error
// that names the value and the file, so the client's resolution fails rather
// than reading the value as either setting.
//
// Spec: §4.7.10 (Layer verification setting), §7.5.2
export function readLayerVerification(text: string, file: string): LayerVerificationSetting {
  const unset = { required: false, set: false };
  let root: Node | undefined;
  try {
    root = parseSyncYAML(text, true);
  } catch {
    return unset;
  }
  if (!root || !kindOk(root, SYNC_CONFIG_SCHEMA) || root.kind !== "map") return unset;
  const defaults = lookupMerged(root, "defaults");
  if (!defaults || defaults.kind !== "map") return unset;
  const n = lookupMerged(defaults, "require_layer_verification");
  const source = `defaults.require_layer_verification in ${file}`;
  if (!n) return unset;
  if (n.kind !== "scalar") {
    throw new Error(`the layer verification setting must be true | false, got a YAML ${n.kind === "map" ? "mapping" : "sequence"} from ${source}`);
  }
  const invalid = () => new Error(`the layer verification setting must be true | false, got ${JSON.stringify(n.value)} from ${source}`);
  // An explicitly tagged value is accepted only as a !!bool with a core
  // spelling, whatever its style, so a tag never reads as unset or as a
  // string.
  if (n.tag !== undefined) {
    if (n.tag === "!!bool" && CORE_BOOLEANS.has(n.value)) return { required: CORE_BOOLEANS.get(n.value) as boolean, set: true };
    throw invalid();
  }
  const tag = tagOf(n);
  if (tag === "null") return unset;
  if (tag === "bool") return { required: CORE_BOOLEANS.get(n.value) as boolean, set: true };
  if (tag === "str") return parseLayerVerification(n.value, source);
  throw invalid();
}

// CORE_BOOLEANS are the YAML core schema spellings of a boolean, the only
// ones the layer verification setting reads.
const CORE_BOOLEANS = new Map<string, boolean>([
  ["true", true], ["True", true], ["TRUE", true],
  ["false", false], ["False", false], ["FALSE", false],
]);

// parseLayerVerification reads one source of the §4.7.10 layer verification
// setting, the port of pkg/sync ParseLayerVerification: true and false are
// the values, the empty string is unset, and every other value throws an
// Error naming the value and its source.
//
// Spec: §4.7.10 (Layer verification setting)
export function parseLayerVerification(value: string, source: string): LayerVerificationSetting {
  if (value === "") return { required: false, set: false };
  if (value === "true") return { required: true, set: true };
  if (value === "false") return { required: false, set: true };
  throw new Error(`the layer verification setting must be true | false, got ${JSON.stringify(value)} from ${source}`);
}
