// A JSON reader for the documents the attestation path reads by exact
// member name: a policy file, a bundle, an in-toto statement, a log entry
// body, and an output record. JSON.parse keeps the later of two members of
// one name and gives no way to see the earlier, and §4.7.11 refuses a
// statement or a policy file that names one member twice, so this reader
// records a repeated member. It applies the §4.7.10 JSON rule: valid UTF-8,
// at most 64 nested levels, and no string that holds an unpaired surrogate.
// Numbers keep their text, so a policy's version is compared as written.

export class JsonNumber {
  constructor(readonly raw: string) {}
}

export type JsonValue = null | boolean | string | JsonNumber | JsonValue[] | Map<string, JsonValue>;

export class JsonSyntaxError extends Error {
  constructor(message: string) {
    super(message);
    this.name = "JsonSyntaxError";
  }
}

export interface ParsedJson {
  value: JsonValue;
  // duplicate is true when an object of the text names one member twice,
  // compared after the escapes of the names are decoded. The later member
  // is the one value holds.
  duplicate: boolean;
}

const MAX_DEPTH = 64;
const NUMBER_RE = /-?(?:0|[1-9][0-9]*)(?:\.[0-9]+)?(?:[eE][+-]?[0-9]+)?/y;
const LONE_SURROGATE = /[\uD800-\uDBFF](?![\uDC00-\uDFFF])|(?<![\uD800-\uDBFF])[\uDC00-\uDFFF]/;

// decodeUtf8 decodes bytes as UTF-8 and throws on an invalid sequence. A
// byte order mark stays in the text, where the parser refuses it.
export function decodeUtf8(bytes: Uint8Array): string {
  try {
    return new TextDecoder("utf-8", { fatal: true, ignoreBOM: true }).decode(bytes);
  } catch {
    throw new JsonSyntaxError("the text is not valid UTF-8");
  }
}

// parseJson parses text as one JSON value under the §4.7.10 JSON rule.
export function parseJson(text: string): ParsedJson {
  let i = 0;
  let duplicate = false;
  const err = (what: string) => new JsonSyntaxError(`${what} at offset ${i}`);
  const ws = () => {
    while (i < text.length) {
      const c = text.charCodeAt(i);
      if (c !== 0x20 && c !== 0x09 && c !== 0x0a && c !== 0x0d) break;
      i++;
    }
  };
  const str = (): string => {
    const start = i;
    i++;
    for (;;) {
      if (i >= text.length) throw err("an unterminated string");
      const c = text.charCodeAt(i);
      if (c === 0x22) break;
      if (c === 0x5c) {
        i += 2;
        continue;
      }
      if (c < 0x20) throw err("a control character in a string");
      i++;
    }
    i++;
    let s: string;
    try {
      s = JSON.parse(text.slice(start, i)) as string;
    } catch {
      throw err("an invalid string escape");
    }
    if (LONE_SURROGATE.test(s)) throw err("an unpaired surrogate");
    return s;
  };
  const literal = (word: string, v: JsonValue): JsonValue => {
    if (!text.startsWith(word, i)) throw err("an unexpected character");
    i += word.length;
    return v;
  };
  const value = (depth: number): JsonValue => {
    ws();
    const c = text[i];
    if (c === "{" || c === "[") {
      if (depth + 1 > MAX_DEPTH) throw err(`nesting deeper than ${MAX_DEPTH} levels`);
      i++;
      ws();
      if (c === "{") {
        const m = new Map<string, JsonValue>();
        if (text[i] === "}") {
          i++;
          return m;
        }
        for (;;) {
          ws();
          if (text[i] !== '"') throw err("a member name is expected");
          const k = str();
          ws();
          if (text[i] !== ":") throw err("':' is expected");
          i++;
          const v = value(depth + 1);
          if (m.has(k)) duplicate = true;
          m.set(k, v);
          ws();
          if (text[i] === ",") {
            i++;
            continue;
          }
          if (text[i] === "}") {
            i++;
            return m;
          }
          throw err("',' or '}' is expected");
        }
      }
      const a: JsonValue[] = [];
      if (text[i] === "]") {
        i++;
        return a;
      }
      for (;;) {
        a.push(value(depth + 1));
        ws();
        if (text[i] === ",") {
          i++;
          continue;
        }
        if (text[i] === "]") {
          i++;
          return a;
        }
        throw err("',' or ']' is expected");
      }
    }
    if (c === '"') return str();
    if (c === "t") return literal("true", true);
    if (c === "f") return literal("false", false);
    if (c === "n") return literal("null", null);
    NUMBER_RE.lastIndex = i;
    const m = NUMBER_RE.exec(text);
    if (!m) throw err("an unexpected character");
    i += m[0].length;
    return new JsonNumber(m[0]);
  };
  const v = value(0);
  ws();
  if (i !== text.length) throw err("text after the value");
  return { value: v, duplicate };
}

// parseJsonBytes decodes bytes as UTF-8 and parses them.
export function parseJsonBytes(bytes: Uint8Array): ParsedJson {
  return parseJson(decodeUtf8(bytes));
}

export function isObject(v: JsonValue | undefined): v is Map<string, JsonValue> {
  return v instanceof Map;
}

// stringMember returns the string value of a member, or undefined when the
// member is absent, null, or of another type.
export function stringMember(m: Map<string, JsonValue>, name: string): string | undefined {
  const v = m.get(name);
  return typeof v === "string" ? v : undefined;
}
