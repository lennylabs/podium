import type { AsPlainObject } from "minisearch";

/*
 * The search index is published as one file per top-level documentation
 * section plus a manifest, and the browser reassembles the files into the one
 * index the build produced before it searches. The build and the browser both
 * import the layout from here.
 *
 * The files are slices of a single index rather than independent indexes,
 * because MiniSearch ranks with BM25, whose inputs are collection-wide: the
 * document count, the average length of each field, and the number of
 * documents that contain each term. An index built over one section computes
 * all three over that section alone, so its scores do not compare with
 * another section's, and MiniSearch offers no way to merge two indexes or to
 * search several as one. The build therefore indexes the whole corpus once,
 * and each section file carries that index's postings for the section's
 * documents. The manifest carries the collection-wide statistics.
 *
 * The order of the terms matters as well. MiniSearch stores the terms in a
 * radix tree whose children keep their insertion order, and a prefix or fuzzy
 * query sums a document's score over the matching terms in that order, so
 * loading the same terms in another order can change the floating-point sums
 * and the order of tied results. Each section file therefore records where
 * each of its terms sits in the single index, and the merge restores that
 * order exactly.
 */

/** The serialized index, as MiniSearch writes it with toJSON. */
export type SerializedIndex = AsPlainObject;

/** The members of the serialized index that each section file divides. */
type PerDocument = "documentIds" | "fieldLength" | "storedFields" | "index";

/** The members that describe the whole collection. */
export type CollectionStats = Omit<SerializedIndex, PerDocument>;

/** The file the page names, which lists the section files. */
export type SearchManifest = {
  stats: CollectionStats;
  /** Number of distinct terms in the whole index. */
  termCount: number;
  /**
   * One entry per top-level documentation section. `file` is relative to the
   * manifest, so the manifest does not depend on the path prefix the site is
   * served under.
   */
  sections: Array<{ name: string; file: string }>;
};

/** One section's share of the index. */
export type SearchIndexPart = Pick<SerializedIndex, PerDocument> & {
  /**
   * The position of each term of `index` in the single index, written as the
   * difference from the previous entry's position, the first entry's position
   * written as the difference from -1. Small numbers compress well, and the
   * entries are in ascending position order, so every difference is positive.
   */
  gaps: number[];
};

/** The serialization version the merge reads and writes. */
export const SERIALIZATION_VERSION = 2;

/**
 * Reassembles the section files into the index the build serialized. The
 * result is the same object, member for member and in the same term order,
 * so MiniSearch loads an index that searches and ranks identically.
 *
 * A part that is missing, or a manifest written for another MiniSearch
 * serialization version, throws rather than returning an index that would
 * rank differently.
 */
export function mergeSearchIndex(
  manifest: SearchManifest,
  parts: SearchIndexPart[],
): SerializedIndex {
  if (manifest.stats.serializationVersion !== SERIALIZATION_VERSION) {
    throw new Error(
      `search index: serialization version ${manifest.stats.serializationVersion} is not ${SERIALIZATION_VERSION}`,
    );
  }

  const merged: SerializedIndex = {
    ...manifest.stats,
    documentIds: {},
    fieldLength: {},
    storedFields: {},
    index: new Array<SerializedIndex["index"][number]>(manifest.termCount),
  };

  for (const part of parts) {
    Object.assign(merged.documentIds, part.documentIds);
    Object.assign(merged.fieldLength, part.fieldLength);
    Object.assign(merged.storedFields, part.storedFields);
    placeTerms(merged.index, part);
  }

  for (let position = 0; position < merged.index.length; position++) {
    if (merged.index[position] === undefined) {
      throw new Error(`search index: no section file holds term ${position}`);
    }
  }
  return merged;
}

/**
 * Writes a part's terms at their positions in the single index. A term that
 * occurs in several sections arrives once per section, and its postings are
 * combined: each section contributes postings for its own documents only, so
 * no posting is overwritten.
 */
function placeTerms(index: SerializedIndex["index"], part: SearchIndexPart): void {
  let position = -1;
  for (let entry = 0; entry < part.index.length; entry++) {
    position += part.gaps[entry] ?? Number.NaN;
    if (!(position >= 0 && position < index.length)) {
      throw new Error(`search index: a section file places a term outside the index`);
    }
    const [term, fields] = part.index[entry]!;
    const existing = index[position];
    if (existing === undefined) {
      index[position] = [term, fields];
      continue;
    }
    if (existing[0] !== term) {
      throw new Error(`search index: section files disagree on term ${position}`);
    }
    for (const [fieldId, postings] of Object.entries(fields)) {
      existing[1][fieldId] = { ...existing[1][fieldId], ...postings };
    }
  }
}
