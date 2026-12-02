import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import { isDeepStrictEqual } from "node:util";

import MiniSearch from "minisearch";
import { afterAll, beforeAll, describe, expect, it } from "vitest";

import { searchIndexFiles } from "../src/build/assets";
import { REPO_ROOT, SITE_DIR, loadConfig } from "../src/build/config";
import { disposeHighlighter } from "../src/build/content/highlight";
import { buildCorpus, type BuiltCorpus } from "../src/build/content/pipeline";
import { buildNav, flattenNav } from "../src/build/nav";
import { runChecks, searchIndexSizes } from "../src/build/check";
import { buildSearchIndex, topLevelSection, type BuiltSearchIndex } from "../src/build/search";
import {
  SEARCH_FIELDS,
  SEARCH_OPTIONS,
  STORED_FIELDS,
  type StoredFields,
} from "../src/client/search-fields";
import {
  mergeSearchIndex,
  type SearchIndexPart,
  type SearchManifest,
  type SerializedIndex,
} from "../src/client/search-index";
import { processTerm } from "../src/client/search-terms";
import { validateRegistry } from "../src/components/islands/props";
import { registry } from "../src/components/islands/registry";
import type { NavNode, SiteConfig } from "../src/build/types";

/**
 * Every route the corpus publishes. Regenerate with
 * test/fixtures/capture-routes.mjs after a deliberate rename, so an
 * unintended one fails here instead of shipping.
 */
const PUBLISHED: string[] = JSON.parse(
  readFileSync(resolve(SITE_DIR, "test/fixtures/published-routes.json"), "utf8"),
) as string[];

describe("the repository documentation tree", () => {
  let config: SiteConfig;
  let corpus: BuiltCorpus;
  let nav: NavNode[];

  beforeAll(async () => {
    config = loadConfig({
      repoRoot: REPO_ROOT,
      // The published site lives under this prefix, and the README links the
      // check reads are written against it.
      basePath: "/podium",
      version: "0.0.0-test",
    });
    corpus = await buildCorpus(config, registry);
    nav = buildNav(corpus.pages);
  }, 60_000);

  let built: BuiltSearchIndex | null = null;
  /** The corpus's search index, built once on first use. */
  const search = (): BuiltSearchIndex => {
    built ??= buildSearchIndex(
      corpus.pages,
      new Map(corpus.pages.map((page) => [page.route, page.title])),
      (page) => topLevelSection(config, page),
    );
    return built;
  };

  afterAll(() => {
    disposeHighlighter();
  });

  it("builds with no diagnostics", () => {
    expect(corpus.diagnostics).toEqual([]);
  });

  it("passes the registry validation the build runs first", () => {
    expect(validateRegistry(registry)).toEqual([]);
  });

  it("passes every corpus-level check", () => {
    expect(
      runChecks({
        config,
        pages: corpus.pages,
        nav,
        index: corpus.index,
        searchIndexSizes: searchIndexSizes(searchIndexFiles(search().split)),
      }),
    ).toEqual([]);
  });

  it("still emits every route the previous build published", () => {
    const missing = PUBLISHED.filter((route) => !corpus.index.routes.has(route));

    expect(missing).toEqual([]);
  });

  it("emits the landing page and the new overview page", () => {
    expect(corpus.index.routes.has("/index.html")).toBe(true);
    expect(corpus.index.routes.has("/overview.html")).toBe(true);
  });

  it("reaches every published page from the navigation tree", () => {
    const reachable = new Set(flattenNav(nav).map((entry) => entry.route));
    const unreachable = corpus.pages
      .filter((page) => !page.hidden && !reachable.has(page.route))
      .map((page) => page.route);

    expect(unreachable).toEqual([]);
  });

  it("keeps each gzipped search index file inside its declared limit", () => {
    const sizes = searchIndexSizes(searchIndexFiles(search().split));

    expect(sizes.manifest).toBeLessThanOrEqual(config.searchManifestLimitGzipBytes);
    for (const { name, gzipBytes } of sizes.sections) {
      expect(gzipBytes, name).toBeLessThanOrEqual(
        config.searchSectionLimitsGzipBytes[name] ?? Number.NaN,
      );
    }
  });

  // A budget for a section that no longer exists would leave a renamed
  // section's file without the limit it was given.
  it("declares a search index limit for exactly the sections the documentation has", () => {
    const names = search().split.parts.map((entry) => entry.name).sort();

    expect(Object.keys(config.searchSectionLimitsGzipBytes).sort()).toEqual(names);
  });

  // The browser downloads the section files and reassembles them before it
  // searches (client/search-index.ts). Searching the reassembled index must
  // return what the single index returns, in the same order and with the same
  // scores, across the whole site.
  it("searches the reassembled section files exactly as the single index", () => {
    const built = search();
    const files = searchIndexFiles(built.split);
    const manifest = JSON.parse(files.manifest.contents) as SearchManifest;
    const parts = files.sections.map((file) => JSON.parse(file.contents) as SearchIndexPart);
    const merged = mergeSearchIndex(manifest, parts);

    // "Before" is the single index loaded the way the browser loaded it while
    // the site published one file. Each result is compared whole: the ID,
    // the score, the matched terms, and the stored fields, in result order.
    const before = MiniSearch.loadJSON<StoredFields>(built.serialized, LOAD_OPTIONS);
    const after = MiniSearch.loadJS<StoredFields>(merged, LOAD_OPTIONS);
    const queries = equivalenceQueries(merged);
    const differing: string[] = [];
    let ranked = 0;
    for (const query of queries) {
      const expected = before.search(query);
      if (!isDeepStrictEqual(after.search(query), expected)) differing.push(query);
      if (expected.length > 1) ranked += 1;
    }

    expect(differing).toEqual([]);
    // The set exercises ranking rather than empty result lists.
    expect(ranked).toBeGreaterThan(queries.length / 2);
    // The reassembled index is the single index, member for member. A boolean
    // keeps a failure readable, since the index runs to a megabyte.
    expect(isDeepStrictEqual(merged, JSON.parse(built.serialized))).toBe(true);
  });
});

const LOAD_OPTIONS = {
  fields: SEARCH_FIELDS,
  storeFields: STORED_FIELDS,
  processTerm,
  searchOptions: SEARCH_OPTIONS,
};

/**
 * Queries a reader types, and queries derived from the index's own terms. The
 * derived set takes every twentieth term whole and as a short prefix, which
 * exercises prefix expansion over terms shared by several sections, and pairs
 * terms into two-word queries. A two-letter prefix matches hundreds of terms,
 * so the scores it sums depend on the order the terms were loaded in.
 */
function equivalenceQueries(index: SerializedIndex): string[] {
  const typed = [
    "install",
    "quickstart",
    "sign",
    "signing key",
    "attestation",
    "podium sync",
    "registry.yaml",
    "PODIUM_",
    "layer",
    "visibility",
    "oidc",
    "webhook",
    "mcp server",
    "harness",
    "claude code",
    "postgres",
    "helm",
    "error code",
    "materialize",
    "sigstore",
    "artifcat",
    "skil",
    "de",
    "co",
  ];
  const terms = index.index.map(([term]) => term);
  const derived: string[] = [];
  for (let position = 0; position < terms.length; position += 20) {
    const term = terms[position]!;
    derived.push(term, term.slice(0, 3));
    const partner = terms[(position * 7 + 13) % terms.length]!;
    derived.push(`${term} ${partner}`);
  }
  return [...new Set([...typed, ...derived])];
}
