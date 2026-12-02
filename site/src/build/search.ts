import { posix, relative, resolve, sep } from "node:path";

import type { Element, RootContent } from "hast";
import MiniSearch from "minisearch";

import {
  SEARCH_FIELDS,
  SEARCH_OPTIONS,
  STORED_FIELDS,
  type StoredFields,
} from "../client/search-fields";
import type {
  SearchIndexPart,
  SearchManifest,
  SerializedIndex,
} from "../client/search-index";
import { processTerm } from "../client/search-terms";
import { TOP_LEVEL_SECTION, type PageModel, type SiteConfig } from "./types";

export type SearchDocument = {
  /**
   * URL to open, including any heading fragment. MiniSearch keeps every
   * document ID in the serialized index, so the route is read back from the ID
   * rather than stored a second time as a field, which would add every route's
   * bytes to the index again.
   */
  id: string;
  /** Page title, shown as the result's context. */
  page: string;
  /** Heading text, empty for a whole-page entry. */
  heading: string;
  section: string;
  text: string;
};

/*
 * Only h2 and h3 start a search entry. A deeper heading folds into the entry of
 * the section above it, heading text included, so a hit still lands within one
 * screen of the answer. Every entry adds its terms' postings to the serialized
 * index, and reference pages carry many short h4 and h5 subsections, so an
 * entry per subsection grows the index with headings rather than with prose.
 */
const HEADING_TAGS = new Set(["h2", "h3"]);
const NON_PROSE = new Set(["pre", "script", "style"]);

function textOf(node: RootContent): string {
  if (node.type === "text") return node.value;
  if (node.type !== "element") return "";
  if (NON_PROSE.has(node.tagName)) return "";
  return node.children.map(textOf).join(" ");
}

function isHeading(node: RootContent): node is Element {
  return node.type === "element" && HEADING_TAGS.has(node.tagName);
}

/**
 * Splits a page into one document per section, so a hit can open at the heading
 * that carries the answer rather than at the top of a long page.
 */
export function documentsFor(page: PageModel, sectionTitle: string): SearchDocument[] {
  // The page-level entry carries the title and the summary only. Its prose is
  // covered by the section entries below, and indexing it twice roughly doubles
  // the index for no gain in what a reader can find.
  const docs: SearchDocument[] = [
    {
      id: page.route,
      page: page.title,
      heading: "",
      section: sectionTitle,
      text: page.description,
    },
  ];

  // Prose before the first heading has no section entry to fall into, so it is
  // kept on the page entry.
  const lead: string[] = [];
  for (const node of page.body.children) {
    if (isHeading(node)) break;
    lead.push(textOf(node));
  }
  const leadText = lead.join(" ").replace(/\s+/g, " ").trim();
  if (leadText !== "") docs[0]!.text = `${page.description} ${leadText}`.trim();

  let current: { id: string; heading: string; parts: string[] } | null = null;
  const flush = (): void => {
    if (current === null) return;
    const text = current.parts.join(" ").replace(/\s+/g, " ").trim();
    docs.push({
      id: `${page.route}#${current.id}`,
      page: page.title,
      heading: current.heading,
      section: sectionTitle,
      text,
    });
    current = null;
  };

  for (const node of page.body.children) {
    if (isHeading(node)) {
      flush();
      const id = typeof node.properties?.["id"] === "string" ? node.properties["id"] : "";
      if (id !== "") current = { id, heading: textOf(node).trim(), parts: [] };
      continue;
    }
    if (current !== null) current.parts.push(textOf(node));
  }
  flush();

  return docs;
}

/**
 * What the index receives. Every entry is searched by its page title, so a
 * section ranks with its page, but the title and the section name are stored
 * on the page entry alone (search-fields.ts).
 */
type IndexedDocument = { id: string; page: string; text: string } & StoredFields;

function toIndexed(doc: SearchDocument): IndexedDocument {
  const indexed: IndexedDocument = { id: doc.id, page: doc.page, text: doc.text };
  if (doc.id.includes("#")) {
    indexed.heading = doc.heading;
  } else {
    indexed.title = doc.page;
    if (doc.section !== "") indexed.section = doc.section;
  }
  return indexed;
}

/**
 * Names the top-level documentation section a page's source file sits in: the
 * first directory under the docs tree, or TOP_LEVEL_SECTION for a page at its
 * root. The source path decides rather than the route, because a permalink can
 * publish a page outside its section's directory.
 */
export function topLevelSection(config: SiteConfig, page: PageModel): string {
  const source = relative(config.docsDir, resolve(config.repoRoot, page.sourcePath))
    .split(sep)
    .join(posix.sep);
  const slash = source.indexOf("/");
  return slash === -1 ? TOP_LEVEL_SECTION : source.slice(0, slash);
}

/** The single index divided into the files the site publishes. */
export type SplitSearchIndex = {
  manifest: Omit<SearchManifest, "sections">;
  /** One part per section, in the order the sections first occur in the index. */
  parts: Array<{ name: string; part: SearchIndexPart }>;
};

export type BuiltSearchIndex = {
  /**
   * The single index over every section. It is not published: the browser
   * reassembles it from the split, and the tests compare the two.
   */
  serialized: string;
  documentCount: number;
  split: SplitSearchIndex;
};

/**
 * Builds the index the browser loads on the reader's first search, and divides
 * it per top-level section. client/search-index.ts explains why the index is
 * built whole and then divided.
 *
 * Hidden pages are published but excluded here, which is what `hidden: true`
 * means.
 */
export function buildSearchIndex(
  pages: PageModel[],
  sectionTitles: Map<string, string>,
  sectionOf: (page: PageModel) => string,
): BuiltSearchIndex {
  const visible = pages.filter((page) => !page.hidden);
  const documents = visible.flatMap((page) =>
    documentsFor(
      page,
      page.sectionRoute === null ? "" : (sectionTitles.get(page.sectionRoute) ?? ""),
    ),
  );

  const index = new MiniSearch<IndexedDocument>({
    fields: SEARCH_FIELDS,
    storeFields: STORED_FIELDS,
    processTerm,
    searchOptions: SEARCH_OPTIONS,
  });

  index.addAll(documents.map(toIndexed));

  const sectionByRoute = new Map(visible.map((page) => [page.route, sectionOf(page)]));
  const serialized = index.toJSON();

  return {
    serialized: JSON.stringify(serialized),
    documentCount: documents.length,
    split: splitSearchIndex(serialized, (id) => sectionByRoute.get(routeOf(id)) ?? TOP_LEVEL_SECTION),
  };
}

/** The page route of a document ID, which carries a heading fragment for a section entry. */
function routeOf(id: string): string {
  const hash = id.indexOf("#");
  return hash === -1 ? id : id.slice(0, hash);
}

/**
 * Divides a serialized index into one part per section. Each document's
 * identifier, field lengths, stored fields, and postings go to the part of the
 * section that holds it. Each part keeps its terms in the order of the single
 * index and records their positions in it, so mergeSearchIndex rebuilds the
 * single index exactly.
 */
export function splitSearchIndex(
  serialized: SerializedIndex,
  sectionOf: (id: string) => string,
): SplitSearchIndex {
  const { documentIds, fieldLength, storedFields, index, ...stats } = serialized;
  const parts = new Map<string, SearchIndexPart>();
  const sectionOfShortId = new Map<string, string>();

  for (const [shortId, id] of Object.entries(documentIds) as Array<[string, string]>) {
    const name = sectionOf(id);
    sectionOfShortId.set(shortId, name);
    let part = parts.get(name);
    if (part === undefined) {
      part = { documentIds: {}, fieldLength: {}, storedFields: {}, index: [], gaps: [] };
      parts.set(name, part);
    }
    part.documentIds[shortId] = id;
    if (shortId in fieldLength) part.fieldLength[shortId] = fieldLength[shortId]!;
    if (shortId in storedFields) part.storedFields[shortId] = storedFields[shortId];
  }

  const lastPosition = new Map<string, number>();
  index.forEach(([term, fields], position) => {
    for (const [name, sectionFields] of postingsBySection(fields, sectionOfShortId)) {
      const part = parts.get(name)!;
      part.index.push([term, sectionFields]);
      part.gaps.push(position - (lastPosition.get(name) ?? -1));
      lastPosition.set(name, position);
    }
  });

  return {
    manifest: { stats, termCount: index.length },
    parts: [...parts].map(([name, part]) => ({ name, part })),
  };
}

type TermFields = SerializedIndex["index"][number][1];

/** Groups one term's postings by the section of the document each names. */
function postingsBySection(
  fields: TermFields,
  sectionOfShortId: Map<string, string>,
): Map<string, TermFields> {
  const bySection = new Map<string, TermFields>();
  for (const [fieldId, postings] of Object.entries(fields)) {
    for (const [shortId, frequency] of Object.entries(postings)) {
      const name = sectionOfShortId.get(shortId);
      // Every posting names a document the index holds; a miss means the
      // serialized index is not one MiniSearch wrote.
      if (name === undefined) {
        throw new Error(`search index: a posting names unknown document ${shortId}`);
      }
      let sectionFields = bySection.get(name);
      if (sectionFields === undefined) {
        sectionFields = {};
        bySection.set(name, sectionFields);
      }
      (sectionFields[fieldId] ??= {})[shortId] = frequency;
    }
  }
  return bySection;
}
