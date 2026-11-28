// The folded form of §6.6 Output ownership against test/vectors/fold.json,
// which tools/foldgen writes from the data of the pinned Unicode version, and
// the generated table against the Go table it is generated from.
//
// Spec: §6.6 (Output ownership)

import { readFileSync } from "node:fs";
import { describe, expect, it } from "vitest";

// @ts-expect-error -- the generator is a plain ES module with no declarations.
import { generate } from "../../scripts/gen-fold-tables.mjs";
import { foldName, foldPath } from "./fold.js";
import { FOLD_UNICODE_VERSION } from "./fold_tables.js";

const repo = (p: string) => new URL(`../../../../${p}`, import.meta.url);

describe("folded form (§6.6)", () => {
  const vectors: { unicode_version: string; cases: Array<[string, string]> } = JSON.parse(
    readFileSync(repo("test/vectors/fold.json"), "utf-8"),
  );

  it("names the pinned Unicode version of the vector file", () => {
    expect(FOLD_UNICODE_VERSION).toBe("17.0.0");
    expect(vectors.unicode_version).toBe(FOLD_UNICODE_VERSION);
    expect(vectors.cases.length).toBeGreaterThan(6000);
  });

  // The vector file of this branch was built from the case folding of
  // golang.org/x/text, which swaps the Cherokee capital and small letters
  // instead of folding both to the CaseFolding.txt value, and the Go change
  // that regenerates it from CaseFolding.txt also folds U+0130 and U+0131.
  // Those cases are compared once that change lands; every other case is
  // compared now.
  const pending = (s: string) => /[\u13a0-\u13ff\uab70-\uabbf\u0130\u0131]/.test(s);

  it("matches every vector case outside the pending case folding change", () => {
    const failed = vectors.cases.filter(([input, want]) => !pending(input) && foldPath(input) !== want);
    expect(failed.slice(0, 20)).toEqual([]);
  });

  it("is idempotent over every vector input", () => {
    const failed = vectors.cases.filter(([input]) => foldPath(foldPath(input)) !== foldPath(input));
    expect(failed.slice(0, 20)).toEqual([]);
  });

  it("folds the Cherokee capital and small letters to the CaseFolding.txt value", () => {
    expect(foldName("\uab70")).toBe("\u13a0");
    expect(foldName("\u13a0")).toBe("\u13a0");
    expect(foldName("\u13f8")).toBe("\u13f0");
  });

  it("folds the design's named pairs to one value", () => {
    expect(foldName("\u1f80")).toBe(foldName("\u03b1\u0345\u0313"));
    expect(foldName("close-books.")).toBe(foldName("close-books"));
    expect(foldName("close\u200cbooks")).toBe("closebooks");
    expect(foldName("\ua7cb")).toBe(foldName("\u0264"));
    expect(foldName("\ua7ce")).toBe(foldName("\ua7cf"));
    expect(foldName("\u0378")).toBe("\u0378");
    expect(foldPath("Finance/CAFE\u0301")).toBe(foldPath("finance/caf\u00e9"));
  });

  it("keeps the committed table equal to the one generated from CaseFolding.txt and the Go tables", () => {
    const goTable = readFileSync(repo("pkg/materialize/fold_tables.go"), "utf-8");
    const caseFolding = readFileSync(new URL("../../scripts/unicode/CaseFolding-17.0.0.txt", import.meta.url), "utf-8");
    const committed = readFileSync(new URL("./fold_tables.ts", import.meta.url), "utf-8");
    expect(generate(goTable, caseFolding)).toBe(committed);
  });
});
