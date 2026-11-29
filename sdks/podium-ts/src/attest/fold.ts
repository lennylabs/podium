// The folded form of spec §6.6 Output ownership: the form in which a
// consumer compares the paths and the entry names of output units. The fold
// approximates the name matching of a file system that ignores case or
// normalization, so two names that APFS, HFS+, or NTFS resolve to one file
// fold to one value on every platform. It uses the tables of fold_tables.ts,
// generated from the Go tables at the pinned Unicode version, and never the
// Unicode data of the runtime, so String.prototype.normalize and
// toLowerCase play no part. test/vectors/fold.json pins the result. Mirrors
// pkg/materialize/fold.go.

import { FOLD_CASE, FOLD_CCC, FOLD_COMPOSE, FOLD_DECOMP } from "./fold_tables.js";
import { hfsIgnored } from "./request.js";

const H_S_BASE = 0xac00;
const H_L_BASE = 0x1100;
const H_V_BASE = 0x1161;
const H_T_BASE = 0x11a7;
const H_L_COUNT = 19;
const H_V_COUNT = 21;
const H_T_COUNT = 28;
const H_N_COUNT = H_V_COUNT * H_T_COUNT;
const H_S_COUNT = H_L_COUNT * H_N_COUNT;

const toCodePoints = (s: string): number[] => Array.from(s, (c) => c.codePointAt(0) as number);

const CASE = new Map<number, number[]>(FOLD_CASE.map(([cp, s]) => [cp, toCodePoints(s)]));
const DECOMP = new Map<number, number[]>(FOLD_DECOMP.map(([cp, s]) => [cp, toCodePoints(s)]));
const CCC = new Map<number, number>(FOLD_CCC);
const COMPOSE = new Map<string, number>(FOLD_COMPOSE.map(([a, b, p]) => [`${a},${b}`, p]));

const ccc = (cp: number): number => CCC.get(cp) ?? 0;

// reorder sorts each run of code points with a non-zero combining class by
// that class, keeping the order of equal classes.
function reorder(cps: number[]): void {
  for (let i = 0; i < cps.length; ) {
    if (ccc(cps[i]) === 0) {
      i++;
      continue;
    }
    let j = i;
    while (j < cps.length && ccc(cps[j]) !== 0) j++;
    const run = cps.slice(i, j).map((cp, k) => ({ cp, k }));
    run.sort((a, b) => ccc(a.cp) - ccc(b.cp) || a.k - b.k);
    run.forEach((r, k) => (cps[i + k] = r.cp));
    i = j;
  }
}

function decompose(cps: number[]): number[] {
  const out: number[] = [];
  for (const cp of cps) {
    if (cp >= H_S_BASE && cp < H_S_BASE + H_S_COUNT) {
      const idx = cp - H_S_BASE;
      out.push(H_L_BASE + Math.floor(idx / H_N_COUNT), H_V_BASE + Math.floor((idx % H_N_COUNT) / H_T_COUNT));
      const t = idx % H_T_COUNT;
      if (t !== 0) out.push(H_T_BASE + t);
      continue;
    }
    const d = DECOMP.get(cp);
    if (d) out.push(...d);
    else out.push(cp);
  }
  reorder(out);
  return out;
}

function composePair(a: number, b: number): number | undefined {
  if (a >= H_L_BASE && a < H_L_BASE + H_L_COUNT && b >= H_V_BASE && b < H_V_BASE + H_V_COUNT) {
    return H_S_BASE + ((a - H_L_BASE) * H_V_COUNT + (b - H_V_BASE)) * H_T_COUNT;
  }
  if (
    a >= H_S_BASE &&
    a < H_S_BASE + H_S_COUNT &&
    (a - H_S_BASE) % H_T_COUNT === 0 &&
    b > H_T_BASE &&
    b < H_T_BASE + H_T_COUNT
  ) {
    return a + (b - H_T_BASE);
  }
  return COMPOSE.get(`${a},${b}`);
}

// compose applies the canonical composition algorithm to a decomposed,
// canonically ordered sequence.
function compose(cps: number[]): string {
  const out: number[] = [];
  let starter = -1;
  let lastCCC = 0;
  for (const cp of cps) {
    const c = ccc(cp);
    if (starter >= 0 && (lastCCC < c || (lastCCC === 0 && out.length - 1 === starter))) {
      const p = composePair(out[starter], cp);
      if (p !== undefined) {
        out[starter] = p;
        continue;
      }
    }
    if (c === 0) starter = out.length;
    lastCCC = c;
    out.push(cp);
  }
  return String.fromCodePoint(...out);
}

// foldName returns the folded form of one name: the code points HFS+ ignores
// and the trailing dots and spaces that Windows strips removed, then
// NFC(casefold(NFD(x))) with the full case folding. A code point that is
// unassigned in the pinned version folds to itself.
//
// Spec: §6.6 (Output ownership)
export function foldName(s: string): string {
  const kept = toCodePoints(s).filter((cp) => !hfsIgnored(cp));
  const trimmed = String.fromCodePoint(...kept).replace(/[. ]+$/, "");
  if (/^[\x00-\x40\x5b-\x7f]*$/.test(trimmed)) return trimmed;
  const folded: number[] = [];
  for (const cp of decompose(toCodePoints(trimmed))) {
    const f = cp === DOTLESS_I ? [LATIN_I] : CASE.get(cp);
    if (f) folded.push(...f);
    else folded.push(cp);
  }
  return compose(decompose(withoutDotAboveI(folded)));
}

// The NTFS upcase table resolves U+0130 (capital I with dot above) and
// U+0131 (dotless i) to the name of I, so names that differ by them name one
// file there. The fold maps U+0131 to i, and, after the decomposition and
// the case folding, an i followed by U+0307 to i, which covers U+0130 and its
// decomposed spellings I U+0307 and i U+0307. The mapping only joins names,
// which fails closed.
const DOTLESS_I = 0x131;
const LATIN_I = 0x69;
const COMBINING_DOT_ABOVE = 0x307;

// withoutDotAboveI removes each U+0307 that follows an i with no character
// of combining class 0 or 230 between them, the After_I condition of
// SpecialCasing.txt, so the canonical reordering of other marks between the
// i and the dot does not keep the dot.
function withoutDotAboveI(cps: number[]): number[] {
  const out: number[] = [];
  let afterI = false;
  for (const cp of cps) {
    const c = ccc(cp);
    if (cp === COMBINING_DOT_ABOVE && afterI) continue;
    if (c === 0 || c === 230) afterI = cp === LATIN_I;
    out.push(cp);
  }
  return out;
}

// foldPath returns the folded form of a slash-separated path, each segment
// folded by foldName.
//
// Spec: §6.6 (Output ownership)
export function foldPath(p: string): string {
  return p.split("/").map(foldName).join("/");
}
