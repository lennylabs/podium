import MiniSearch from "minisearch";
import { describe, expect, it } from "vitest";

import { searchIndexFiles } from "../src/build/assets";
import {
  buildSearchIndex,
  documentsFor,
  splitSearchIndex,
  topLevelSection,
} from "../src/build/search";
import {
  SEARCH_FIELDS,
  SEARCH_OPTIONS,
  STORED_FIELDS,
  describeHit,
  type StoredFields,
} from "../src/client/search-fields";
import {
  mergeSearchIndex,
  type SearchIndexPart,
  type SearchManifest,
  type SerializedIndex,
} from "../src/client/search-index";
import { processTerm } from "../src/client/search-terms";
import type { PageModel } from "../src/build/types";
import { configFor } from "./support/corpus";
import { toHast } from "./support/hast";

/** A configuration whose docs tree is docs/, the directory page() writes source paths under. */
const CONFIG = configFor("/repo", "/repo/docs");

const sectionOf = (model: PageModel): string => topLevelSection(CONFIG, model);

const LOAD_OPTIONS = {
  fields: SEARCH_FIELDS,
  storeFields: STORED_FIELDS,
  processTerm,
  searchOptions: SEARCH_OPTIONS,
};

/**
 * Publishes a split index the way the build does and reads it back the way
 * the browser does: each file is serialized, parsed, and merged.
 */
function roundTrip(split: ReturnType<typeof splitSearchIndex>) {
  const files = searchIndexFiles(split);
  const manifest = JSON.parse(files.manifest.contents) as SearchManifest;
  const parts = files.sections.map(
    (file) => JSON.parse(file.contents) as SearchIndexPart,
  );
  expect(manifest.sections.map((entry) => entry.file)).toEqual(
    files.sections.map((file) => file.file),
  );
  return { merged: mergeSearchIndex(manifest, parts), manifest, parts };
}

type PageOverrides = Omit<Partial<PageModel>, "body"> & { route: string; body: string };

/** A page model whose body is written as markdown, which the helper parses. */
function page(overrides: PageOverrides): PageModel {
  const { body, ...rest } = overrides;
  return {
    sourcePath: `docs${overrides.route.replace(/\.html$/, ".md")}`,
    title: "Install",
    displayTitle: "Install",
    navTitle: null,
    description: "Install the fixture tool.",
    navOrder: null,
    hidden: false,
    sectionRoute: null,
    headings: [],
    actions: [],
    islands: [],
    editUrl: "",
    updatedAt: "",
    text: "",
    ...rest,
    body: toHast(body),
  };
}

describe("documentsFor", () => {
  it("emits one page entry and one entry per section", () => {
    const docs = documentsFor(
      page({
        route: "/guide/install.html",
        body: "Lead prose.\n\n## Requirements\n\nA machine.\n\n## Steps\n\nRun the command.\n",
      }),
      "Guide",
    );

    expect(docs.map((doc) => doc.id)).toEqual([
      "/guide/install.html",
      "/guide/install.html#requirements",
      "/guide/install.html#steps",
    ]);
    expect(docs.map((doc) => doc.heading)).toEqual(["", "Requirements", "Steps"]);
    expect(docs.every((doc) => doc.section === "Guide")).toBe(true);
  });

  it("keeps prose before the first heading on the page entry", () => {
    const [pageDoc] = documentsFor(
      page({ route: "/a.html", body: "Lead prose.\n\n## Requirements\n\nA machine.\n" }),
      "",
    );

    expect(pageDoc?.text).toBe("Install the fixture tool. Lead prose.");
  });

  it("carries only the description when the body opens with a heading", () => {
    const [pageDoc] = documentsFor(
      page({ route: "/a.html", body: "## Requirements\n\nA machine.\n" }),
      "",
    );

    expect(pageDoc?.text).toBe("Install the fixture tool.");
  });

  it("opens a hit at the heading that carries the answer", () => {
    const docs = documentsFor(
      page({ route: "/a.html", body: "## Requirements\n\nA machine running Linux.\n" }),
      "",
    );

    expect(docs[1]).toMatchObject({
      id: "/a.html#requirements",
      text: "A machine running Linux.",
    });
  });

  it("folds a deeper heading and its prose into the enclosing section", () => {
    const docs = documentsFor(
      page({
        route: "/a.html",
        body: "## Steps\n\nRun it.\n\n#### Exit codes\n\nZero on success.\n\n### Notes\n\nNone.\n",
      }),
      "",
    );

    expect(docs.map((doc) => doc.id)).toEqual(["/a.html", "/a.html#steps", "/a.html#notes"]);
    expect(docs[1]?.text).toBe("Run it. Exit codes Zero on success.");
  });

  it("excludes fenced code from a section entry", () => {
    const docs = documentsFor(
      page({ route: "/a.html", body: "## Steps\n\n```bash\npodium sync\n```\n" }),
      "",
    );

    expect(docs[1]?.text).toBe("");
  });

  it("starts no section for a heading with no id", () => {
    const model = page({ route: "/a.html", body: "## Requirements\n\nA machine.\n" });
    const heading = model.body.children.find(
      (node) => node.type === "element" && node.tagName === "h2",
    );
    if (heading?.type === "element") heading.properties = {};

    expect(documentsFor(model, "")).toHaveLength(1);
  });

  it("emits one page entry for a body with no headings", () => {
    const docs = documentsFor(page({ route: "/a.html", body: "Prose only.\n" }), "");

    expect(docs).toHaveLength(1);
    expect(docs[0]?.text).toBe("Install the fixture tool. Prose only.");
  });
});

describe("buildSearchIndex", () => {
  const pages = [
    page({
      route: "/guide/index.html",
      title: "Guide",
      body: "The guide covers installation.\n",
    }),
    page({
      route: "/guide/install.html",
      title: "Install",
      sectionRoute: "/guide/index.html",
      body: "## Requirements\n\nA machine running Linux.\n",
    }),
    page({
      route: "/guide/secret.html",
      title: "Secret",
      hidden: true,
      body: "## Hidden\n\nNever indexed.\n",
    }),
  ];

  const sectionTitles = new Map([["/guide/index.html", "Guide"]]);

  it("indexes every visible page and excludes hidden ones", () => {
    const index = buildSearchIndex(pages, sectionTitles, sectionOf);

    expect(index.documentCount).toBe(3);
    expect(index.serialized).not.toContain("Secret");
  });

  it("serializes to JSON the browser can load", () => {
    const parsed = JSON.parse(buildSearchIndex(pages, sectionTitles, sectionOf).serialized) as {
      documentCount: number;
    };

    expect(parsed.documentCount).toBe(3);
  });

  function load(): MiniSearch<StoredFields> {
    return MiniSearch.loadJSON<StoredFields>(buildSearchIndex(pages, sectionTitles, sectionOf).serialized, {
      fields: SEARCH_FIELDS,
      storeFields: STORED_FIELDS,
      processTerm,
    });
  }

  it("returns the route as the hit ID and stores it in no field", () => {
    const [hit] = load().search("Linux");

    expect(hit).toMatchObject({ id: "/guide/install.html#requirements", heading: "Requirements" });
    expect(hit).not.toHaveProperty("route");
  });

  it("stores the page title and the section name on the page entry alone", () => {
    const loaded = load();

    expect(loaded.getStoredFields("/guide/install.html")).toEqual({
      title: "Install",
      section: "Guide",
    });
    expect(loaded.getStoredFields("/guide/install.html#requirements")).toEqual({
      heading: "Requirements",
    });
    expect(loaded.getStoredFields("/guide/index.html")).toEqual({ title: "Guide" });
  });

  it("still ranks a section by its page title", () => {
    const ids = load()
      .search("Install")
      .map((hit) => hit.id);

    expect(ids).toContain("/guide/install.html#requirements");
  });

  it("labels a section hit from its page entry", () => {
    const loaded = load();
    const [hit] = loaded.search("Linux");
    const lookup = (route: string) => loaded.getStoredFields(route) as StoredFields | undefined;

    expect(describeHit(hit as StoredFields & { id: string }, lookup)).toEqual({
      label: "Requirements",
      context: "Guide · Install",
    });
  });

  it("leaves function words out of the index and still matches a query that carries them", () => {
    const serialized = buildSearchIndex(pages, sectionTitles, sectionOf).serialized;
    const parsed = JSON.parse(serialized) as { index: [string, unknown][] };
    const terms = parsed.index.map(([term]) => term);
    const loaded = MiniSearch.loadJSON(serialized, {
      fields: SEARCH_FIELDS,
      storeFields: STORED_FIELDS,
      processTerm,
    });

    expect(terms).not.toContain("a");
    expect(terms).toContain("linux");
    expect(loaded.search("a machine running Linux")[0]?.id).toBe(
      "/guide/install.html#requirements",
    );
  });

  it("names the section each entry belongs to", () => {
    const serialized = buildSearchIndex(pages, sectionTitles, sectionOf).serialized;

    expect(serialized).toContain("Guide");
  });

  it("leaves the section empty for a page whose section title is unknown", () => {
    const orphan = page({
      route: "/loose.html",
      sectionRoute: "/missing/index.html",
      body: "Prose.\n",
    });

    expect(documentsFor(orphan, "")[0]?.section).toBe("");
    expect(buildSearchIndex([orphan], sectionTitles, sectionOf).documentCount).toBe(1);
  });

  it("indexes nothing for an empty corpus", () => {
    expect(buildSearchIndex([], sectionTitles, sectionOf).documentCount).toBe(0);
  });
});

describe("topLevelSection", () => {
  it("names the first directory under the docs tree", () => {
    expect(sectionOf(page({ route: "/guide/install.html", body: "" }))).toBe("guide");
    expect(sectionOf(page({ route: "/guide/deep/step.html", body: "" }))).toBe("guide");
  });

  it("puts a page at the root of the docs tree in the top-level section", () => {
    expect(sectionOf(page({ route: "/overview.html", body: "" }))).toBe("_top");
  });

  it("follows the source file for a page published under a permalink", () => {
    const moved = page({
      route: "/elsewhere/v1.html",
      sourcePath: "docs/guide/subjects/v1.md",
      body: "",
    });

    expect(sectionOf(moved)).toBe("guide");
  });
});

describe("the per-section search index", () => {
  const sectionTitles = new Map([
    ["/guide/index.html", "Guide"],
    ["/reference/index.html", "Reference"],
  ]);
  const corpus = [
    page({ route: "/overview.html", title: "Overview", body: "Podium signs artifacts.\n" }),
    page({
      route: "/guide/index.html",
      title: "Guide",
      body: "The guide covers signing and syncing.\n",
    }),
    page({
      route: "/guide/install.html",
      title: "Install",
      sectionRoute: "/guide/index.html",
      body: "## Requirements\n\nA machine running Linux.\n\n## Signing\n\nSign the podium binary.\n",
    }),
    page({
      route: "/reference/cli.html",
      title: "CLI",
      sectionRoute: "/reference/index.html",
      body: "## podium sync\n\nSyncs signed artifacts.\n\n## podium sign\n\nSigns an artifact.\n",
    }),
    page({
      route: "/reference/hidden.html",
      title: "Hidden",
      hidden: true,
      body: "Never indexed.\n",
    }),
  ];

  const built = () => buildSearchIndex(corpus, sectionTitles, sectionOf);

  it("writes one part per section, each holding only its own documents", () => {
    const { split } = built();
    const routes = (name: string): string[] =>
      Object.values(split.parts.find((entry) => entry.name === name)?.part.documentIds ?? {});

    expect(split.parts.map((entry) => entry.name)).toEqual(["_top", "guide", "reference"]);
    expect(routes("_top")).toEqual(["/overview.html"]);
    expect(routes("guide")).toEqual([
      "/guide/index.html",
      "/guide/install.html",
      "/guide/install.html#requirements",
      "/guide/install.html#signing",
    ]);
    expect(routes("reference")).toEqual([
      "/reference/cli.html",
      "/reference/cli.html#podium-sync",
      "/reference/cli.html#podium-sign",
    ]);
  });

  it("writes a term shared by several sections into each of their parts", () => {
    const { split } = built();
    const holders = split.parts
      .filter(({ part }) => part.index.some(([term]) => term === "podium"))
      .map(({ name }) => name);

    expect(holders).toEqual(["_top", "guide", "reference"]);
  });

  it("keeps the collection-wide statistics in the manifest", () => {
    const { serialized, split } = built();
    const single = JSON.parse(serialized) as SerializedIndex;

    expect(split.manifest.termCount).toBe(single.index.length);
    expect(split.manifest.stats).toEqual({
      documentCount: single.documentCount,
      nextId: single.nextId,
      fieldIds: single.fieldIds,
      averageFieldLength: single.averageFieldLength,
      dirtCount: single.dirtCount,
      serializationVersion: single.serializationVersion,
    });
  });

  it("reassembles into the single index, term order included", () => {
    const { serialized, split } = built();
    const single = JSON.parse(serialized) as SerializedIndex;
    const { merged } = roundTrip(split);

    expect(merged).toEqual(single);
    expect(merged.index.map(([term]) => term)).toEqual(single.index.map(([term]) => term));
  });

  it("ranks every query exactly as the single index does", () => {
    const { serialized, split } = built();
    const { merged } = roundTrip(split);
    const before = MiniSearch.loadJSON<StoredFields>(serialized, LOAD_OPTIONS);
    const after = MiniSearch.loadJS<StoredFields>(merged, LOAD_OPTIONS);

    for (const query of ["podium", "sign", "sig", "signing linux", "artifcts", "sync", "x"]) {
      expect(after.search(query)).toEqual(before.search(query));
    }
    expect(after.search("sign").length).toBeGreaterThan(2);
    expect(after.getStoredFields("/guide/install.html")).toEqual(
      before.getStoredFields("/guide/install.html"),
    );
  });

  it("refuses an index whose postings name a document it does not hold", () => {
    const single = JSON.parse(built().serialized) as SerializedIndex;
    single.index[0]![1][0] = { 999: 1 };

    expect(() => splitSearchIndex(single, () => "guide")).toThrow(
      /a posting names unknown document 999/,
    );
  });

  it("reassembles an empty index", () => {
    const { serialized, split } = buildSearchIndex([], sectionTitles, sectionOf);
    const { merged } = roundTrip(split);

    expect(split.parts).toEqual([]);
    expect(merged).toEqual(JSON.parse(serialized));
  });
});

describe("mergeSearchIndex", () => {
  function pieces(): { manifest: SearchManifest; parts: SearchIndexPart[] } {
    const { serialized, split } = buildSearchIndex(
      [
        page({ route: "/a/one.html", title: "One", body: "Shared alpha.\n" }),
        page({ route: "/b/two.html", title: "Two", body: "Shared beta.\n" }),
      ],
      new Map(),
      sectionOf,
    );
    const { manifest, parts } = roundTrip(split);
    return { manifest, parts };
  }

  it("refuses a manifest written for another serialization version", () => {
    const { manifest, parts } = pieces();
    manifest.stats.serializationVersion = 1;

    expect(() => mergeSearchIndex(manifest, parts)).toThrow(/serialization version 1 is not 2/);
  });

  it("refuses to return an index with a section missing", () => {
    const { manifest, parts } = pieces();

    expect(() => mergeSearchIndex(manifest, parts.slice(1))).toThrow(
      /no section file holds term/,
    );
  });

  it("refuses a part that places a term outside the index", () => {
    const { manifest, parts } = pieces();
    parts[0]!.gaps[0] = manifest.termCount + 1;

    expect(() => mergeSearchIndex(manifest, parts)).toThrow(/outside the index/);
  });

  it("refuses a part with fewer positions than terms", () => {
    const { manifest, parts } = pieces();
    parts[0]!.gaps.pop();

    expect(() => mergeSearchIndex(manifest, parts)).toThrow(/outside the index/);
  });

  it("refuses parts that disagree on the term at a position", () => {
    const { manifest, parts } = pieces();
    const shared = parts[1]!.index.findIndex(([term]) => term === "shared");
    parts[1]!.index[shared]![0] = "other";

    expect(() => mergeSearchIndex(manifest, parts)).toThrow(/disagree on term/);
  });
});

describe("describeHit", () => {
  const pages: Record<string, StoredFields> = {
    "/a.html": { title: "Alpha", section: "Guides" },
    "/top.html": { title: "Top" },
  };
  const lookup = (route: string) => pages[route];

  it("labels a page hit with its own title and section", () => {
    expect(describeHit({ id: "/a.html", title: "Alpha", section: "Guides" }, lookup)).toEqual({
      label: "Alpha",
      context: "Guides · Alpha",
    });
  });

  it("leaves the section out of the context of a top-level page", () => {
    expect(describeHit({ id: "/top.html#x", heading: "X" }, lookup)).toEqual({
      label: "X",
      context: "Top",
    });
  });

  it("falls back to empty strings when the page entry is missing", () => {
    expect(describeHit({ id: "/gone.html#x", heading: "X" }, lookup)).toEqual({
      label: "X",
      context: "",
    });
  });
});
