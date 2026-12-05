// The domain table: the one table of a domain's artifacts on every domain
// page. It reads the §7.3.6 domain listing with the reader's identity 25 rows
// at a time, as the domain's direct set or its subtree set, and every order,
// filter, and count it states is what the registry answered (§13.10).

import { useEffect, useRef, useState } from 'react';

import type { DomainListing, DomainListingEntry, DomainListingQuery, DomainListingSort } from '../api';
import { ApiError, domainListing } from '../api';
import { LayerMark } from '../components/ArtifactRow';
import { RowOutcome } from '../components/AttestationMarks';
import { CuratedBadge, EmptyState, FoldedFromBadge, TypeBadge, formatVersion } from '../components/primitives';
import { artifactHref, domainHref, openTab, pathUnder } from '../route';
import type { UsageCell } from '../usage';
import { formatCount, usageHints, useArtifactUsage } from '../usage';
import { useAsync, useDebounced } from '../useAsync';
import { FilterField } from './DomainAtScale';
import { TableRegion } from '../components/TableRegion';

/** tablePage is how many rows one read of the listing asks for (§13.10). */
export const tablePage = 25;

/** reachMargin is how far below the viewport the sentinel under the last row
 * starts the next read: one screen, so the rows are on the page before the
 * reader reaches them (§13.10). A percentage of the root is a percentage of
 * the viewport, so the margin follows the window's height. */
export const reachMargin = '0px 0px 100% 0px';

/** Column is one column of the table: its label, the listing's sort key its
 * header orders by, and the direction a first press of the header sorts in.
 * A count reads most usefully from its largest value, so the Loads column
 * opens descending and every other column ascending. */
interface Column {
  key: DomainListingSort;
  label: string;
  first: 'asc' | 'desc';
  num?: boolean;
  hint?: string;
}

const artifactColumn: Column = { key: 'id', label: 'Artifact', first: 'asc' };
const domainColumn: Column = { key: 'domain', label: 'Domain', first: 'asc' };
const restColumns: Column[] = [
  { key: 'type', label: 'Type', first: 'asc' },
  { key: 'version', label: 'Version', first: 'asc' },
  { key: 'loads', label: 'Loads', first: 'desc', num: true, hint: usageHints.loads },
  { key: 'description', label: 'Description', first: 'asc' },
];

/** DomainTable lists the artifacts of the domain at `path`. `subtree` is the
 * address's choice: "Including subdomains" where it is set, and "This domain"
 * otherwise.
 *
 * Where the listing reports the two sets equal, which holds on every domain
 * without subdomains, both choices list the same artifacts: the table draws no
 * segmented control and lists the direct set without a Domain column, reading
 * the listing again as the direct set where the address carries "Including
 * subdomains". The parent keys the table on the path, so a move to another
 * domain starts it over.
 *
 * Spec: §13.10 (Domain browser), §7.3.6 (Domain listing) */
export function DomainTable({
  path,
  subtree,
  onCounts,
}: {
  path: string;
  subtree: boolean;
  /** onCounts receives the listing's two counts from each first page that
   * answers, so the page header states the figures the table lists. */
  onCounts?: (direct: number, subtree: number) => void;
}) {
  const [filter, setFilter] = useState('');
  const [sort, setSort] = useState<DomainListingSort>('id');
  const [order, setOrder] = useState<'asc' | 'desc'>('asc');
  // equal records that a response reported the two sets equal. The counts do
  // not depend on the query, the order, or the page, so one answer settles it
  // for the domain.
  const [equal, setEqual] = useState(false);
  const typed = useDebounced(filter.trim());
  const listsSubtree = subtree && !equal;
  // The Domain column is drawn under "Including subdomains" alone, so its
  // order stands down with it.
  const sortBy: DomainListingSort = sort === 'domain' && !listsSubtree ? 'id' : sort;
  const params: DomainListingQuery = {
    path,
    include_subdomains: listsSubtree,
    query: typed === '' ? undefined : typed,
    sort: sortBy,
    order,
    limit: tablePage,
  };
  const key = JSON.stringify(params);
  const list = useAsync(() => domainListing(params), [key]);
  const first = list.loading ? null : list.value;
  useEffect(() => {
    if (first === null) {
      return;
    }
    if (first.direct_count === first.subtree_count) {
      setEqual(true);
    }
    onCounts?.(first.direct_count, first.subtree_count);
    // onCounts is the parent's state setter for this path, so the answer is
    // what the effect keys on.
  }, [first]);

  const paged = usePages(key, first, params);
  const rows = paged.rows;
  const usage = useArtifactUsage(rows.map((row) => row.id));
  const sentinel = useReach(paged);
  const retry = useRetryFocus(paged);
  // The counts stay on screen while a new first page is read, so the control
  // does not blink out on every change of the order or the filter.
  const [counts, setCounts] = useState<DomainListing | null>(null);
  if (first !== null && first !== counts) {
    setCounts(first);
  }
  const showControl = counts !== null && counts.direct_count !== counts.subtree_count;
  const columns = [artifactColumn, ...(listsSubtree && showControl ? [domainColumn] : []), ...restColumns];

  const press = (column: Column) => {
    if (column.key === sortBy) {
      setOrder(order === 'asc' ? 'desc' : 'asc');
    } else {
      setSort(column.key);
      setOrder(column.first);
    }
  };
  const choose = (choice: boolean) => {
    openTab(domainHref(path, choice));
  };

  return (
    <div className="domain-table" data-testid="domain-table">
      <div className="section-head">
        <h2 className="label">Artifacts</h2>
        {showControl && (
          <div className="segmented" role="group" aria-label="Artifacts listed">
            {[
              { choice: false, label: 'This domain', count: counts.direct_count },
              { choice: true, label: 'Including subdomains', count: counts.subtree_count },
            ].map((segment) => (
              <button
                key={segment.label}
                type="button"
                className={segment.choice === listsSubtree ? 'segment segment-on' : 'segment'}
                aria-pressed={segment.choice === listsSubtree}
                onClick={() => {
                  choose(segment.choice);
                }}
              >
                {segment.label} <span className="mono segment-count">{formatCount(segment.count)}</span>
              </button>
            ))}
          </div>
        )}
        <FilterField label="Filter by ID, name, or tag" value={filter} onTyped={setFilter} />
      </div>
      {list.error !== null ? (
        <ListingFailure error={list.error} />
      ) : (
        <>
          <TableRegion label="Artifacts of this domain">
            <table className="data-table artifact-rows" aria-label="Artifacts" ref={retry.table}>
              <thead>
                <tr>
                  {columns.map((column) => (
                    <th
                      key={column.key}
                      className={column.num === true ? 'column-label num' : 'column-label'}
                      aria-sort={column.key === sortBy ? (order === 'asc' ? 'ascending' : 'descending') : 'none'}
                    >
                      <button
                        type="button"
                        className={column.key === sortBy ? 'table-sort table-sort-on' : 'table-sort'}
                        title={column.hint}
                        onClick={() => {
                          press(column);
                        }}
                      >
                        {column.label}
                        {column.key === sortBy ? (order === 'asc' ? ' ↑' : ' ↓') : ''}
                      </button>
                    </th>
                  ))}
                </tr>
              </thead>
              <tbody aria-busy={list.loading}>
                {first !== null && rows.length === 0 && (
                  <tr>
                    <td className="table-empty" colSpan={columns.length}>
                      {typed !== '' ? (
                        <EmptyState title="Nothing matched">Clear the filter to see every artifact.</EmptyState>
                      ) : (
                        <EmptyState title="No artifacts here">
                          {listsSubtree
                            ? 'No artifact the registry lets you see is under this domain.'
                            : 'No artifact the registry lets you see is in this domain.'}
                        </EmptyState>
                      )}
                    </td>
                  </tr>
                )}
                {rows.map((row) => (
                  <Row
                    key={row.id}
                    row={row}
                    page={path}
                    withDomain={columns.includes(domainColumn)}
                    usage={usage(row.id)}
                  />
                ))}
              </tbody>
            </table>
          </TableRegion>
          {/* The sentinel sits under the last row. Coming within a screen of
              the viewport, it reads the next page (useReach). */}
          {first !== null && paged.next !== null && (
            <div ref={sentinel} className="table-sentinel" data-testid="domain-table-sentinel" aria-hidden="true" />
          )}
          {first !== null && (
            <div className="table-foot">
              <span className="table-count" data-testid="domain-table-count">
                Showing <strong>{formatCount(rows.length)}</strong> of{' '}
                <strong>{formatCount(Math.max(paged.matched, rows.length))}</strong>
              </span>
              {paged.loadingMore && (
                <span className="usage-more-status" role="status" data-testid="domain-table-loading">
                  Loading more artifacts…
                </span>
              )}
              {paged.moreFailed && (
                <>
                  <span className="usage-more-status" role="alert">
                    The next artifacts did not load.
                  </span>
                  <button
                    type="button"
                    className="button"
                    ref={retry.button}
                    onPointerDown={retry.pointerDown}
                    onKeyDown={retry.keyDown}
                    onBlur={retry.blur}
                    onClick={retry.press}
                  >
                    Try again
                  </button>
                </>
              )}
            </div>
          )}
          {/* A page that adds rows, or a filter that changes the rows, changes
              the count in the line above, which a reader who cannot see the
              table is not told about. The region is mounted with the table and
              empty until then, so the first announcement lands on a region
              already in the tree. */}
          <p className="assistive-only" role="status" aria-live="polite" data-testid="domain-table-announcement">
            {paged.announcement}
          </p>
        </>
      )}
    </div>
  );
}

/** Row draws one artifact. The Artifact cell names the artifact relative to
 * the domain the row belongs to, and carries the outcome mark, the serving
 * layer, the featured mark, and the subdomain a folded artifact came from.
 * The link addresses the artifact with no layer and no version, so it opens
 * the copy and the version the reader is served. */
function Row({
  row,
  page,
  withDomain,
  usage,
}: {
  row: DomainListingEntry;
  page: string;
  withDomain: boolean;
  usage: UsageCell | undefined;
}) {
  return (
    <tr>
      <td className="mono artifact-cell">
        {/* The name and its marks are one wrapping line whose gaps fall only
            between items, so a mark that wraps starts at the name's edge. */}
        <div className="artifact-line">
          <a className="artifact-name" href={artifactHref(row.id)} title={row.id} data-row-id={row.id}>
            {pathUnder(row.id, row.domain)}
          </a>
          <RowOutcome outcome={row.attestation_outcome} />
          <LayerMark layer={row.layer} />
          {row.featured === true && <CuratedBadge />}
          <FoldedFromBadge foldedFrom={row.folded_from} />
        </div>
      </td>
      {withDomain && (
        <td className="mono quiet" data-testid="row-domain">
          {row.domain === page ? '' : pathUnder(row.domain, page)}
        </td>
      )}
      <td>
        <TypeBadge type={row.type} />
      </td>
      <td className="mono quiet">{row.version === '' ? 'unversioned' : formatVersion(row.version)}</td>
      <LoadsCell cell={usage} />
      <td className="quiet description-cell">
        <span className={`clipped${row.description === '' ? ' absent-description' : ''}`}>
          {row.description === '' ? 'No description.' : row.description}
        </span>
      </td>
    </tr>
  );
}

/** LoadsCell is a row's loads over the last 30 days: a placeholder while the
 * usage read is in flight, the count once it answered, and nothing where it
 * failed, which leaves the figure out without an error (§13.10). */
function LoadsCell({ cell }: { cell: UsageCell | undefined }) {
  if (cell === undefined) {
    return <td className="mono num" />;
  }
  if (cell.state === 'loading') {
    return (
      <td className="num" aria-busy="true">
        <span className="usage-placeholder" aria-hidden="true" style={{ width: 28 }} />
      </td>
    );
  }
  return <td className="mono num">{formatCount(cell.counts.loads)}</td>;
}

/** ListingFailure states a refusal or a failure of the listing read in place
 * of the table: a sentence, then the §6.10 code where the response carried an
 * envelope. */
function ListingFailure({ error }: { error: unknown }) {
  const refused = error instanceof ApiError && error.status >= 400 && error.status < 500;
  const code = error instanceof ApiError ? error.code : '';
  return (
    <p className="table-failure" role="alert" data-testid="domain-table-failure">
      {refused ? 'The registry refused to list the artifacts of this domain.' : 'The artifacts of this domain did not load.'}
      {code !== '' && (
        <>
          {' '}
          <code className="mono">{code}</code>
        </>
      )}
    </p>
  );
}

/** Pages is the list the table draws: the first page and the pages added as
 * the reader scrolled, the cursor of the next one, the state of a read of it,
 * and what the live region last announced. */
interface Pages {
  rows: DomainListingEntry[];
  matched: number;
  next: string | null;
  loadingMore: boolean;
  moreFailed: boolean;
  announcement: string;
  /** showMore reads the next page. onSettled, when given, receives the rows
   * the page added, or null when the read failed; a read dropped because the
   * list started over settles nothing. */
  showMore: (onSettled?: (added: DomainListingEntry[] | null) => void) => void;
}

/** useRetryFocus keeps a keyboard reader's place across "Try again". The
 * control is drawn only while a next page has failed, so pressing it removes
 * it and focus would fall to the document body. Pressed from the keyboard, the
 * retry moves focus to the link of the first row the page added, so the next
 * Tab continues in the table, and back to the control when the retry fails
 * again. A page that adds no row moves focus to the table's scroll region. A
 * pointer press leaves focus where the pointer put it.
 *
 * The press is a pointer press only when a pointer went down on the control
 * before the click. The click's `detail` does not tell the two apart: a
 * keyboard activation carries 0, but an assistive tool that activates the
 * control sends a full click with a detail of 1 and no pointer before it, and
 * read from `detail` that reader lost their place as a pointer would. A key
 * that activates the control clears a pointer that went down earlier without
 * pressing it.
 *
 * Spec: §13.10 (Domain browser) */
function useRetryFocus(paged: Pages) {
  const button = useRef<HTMLButtonElement | null>(null);
  const table = useRef<HTMLTableElement | null>(null);
  const [target, setTarget] = useState<{ row: string } | 'retry' | 'region' | null>(null);
  useEffect(() => {
    if (target === null) {
      return;
    }
    if (target === 'retry') {
      button.current?.focus();
    } else if (target === 'region') {
      table.current?.closest<HTMLElement>('.table-scroll')?.focus();
    } else {
      const links = table.current?.querySelectorAll<HTMLAnchorElement>('a.artifact-name') ?? [];
      [...links].find((link) => link.dataset.rowId === target.row)?.focus();
    }
    setTarget(null);
  }, [target, paged.moreFailed, paged.rows.length]);
  const pointer = useRef(false);
  const pointerDown = () => {
    pointer.current = true;
  };
  const keyDown = (event: React.KeyboardEvent<HTMLButtonElement>) => {
    if (event.key === 'Enter' || event.key === ' ') {
      pointer.current = false;
    }
  };
  // A pointer that went down on the control and was released elsewhere
  // pressed nothing, and it leaves the control holding focus. Focus leaving
  // the control ends that pointer's claim on the next press.
  const blur = () => {
    pointer.current = false;
  };
  const press = () => {
    const keyboard = !pointer.current;
    pointer.current = false;
    paged.showMore(
      keyboard
        ? (added) => {
            setTarget(added === null ? 'retry' : added.length > 0 ? { row: added[0].id } : 'region');
          }
        : undefined,
    );
  };
  return { button, table, press, pointerDown, keyDown, blur };
}

/** useReach reads the next page when the sentinel under the last row comes
 * within a screen of the viewport, and returns the ref the sentinel takes.
 *
 * The observer is built again after every page, every failure, and every
 * retry, and an observer reports the sentinel's state on its first callback.
 * So a page too short to push the sentinel out of reach reads the one after
 * it, and the table keeps filling until the sentinel leaves the margin or the
 * list ends. It is not built while a read is in flight or after a failure:
 * a rebuilt observer would see the sentinel still in reach and read the
 * failed page again in a loop, so the reader's "Try again" retries it. The
 * read itself refuses to start while another is in flight, and a cursor equal
 * to the one just read ends the list (usePages), so no callback can start a
 * second read or loop on one page.
 *
 * Spec: §13.10 (Domain browser) */
function useReach(paged: Pages) {
  const sentinel = useRef<HTMLDivElement | null>(null);
  const showMore = useRef(paged.showMore);
  showMore.current = paged.showMore;
  useEffect(() => {
    const target = sentinel.current;
    if (target === null || paged.next === null) {
      return;
    }
    if (paged.loadingMore || paged.moreFailed) {
      return;
    }
    if (typeof IntersectionObserver === 'undefined') {
      return watchScroll(target, () => {
        showMore.current();
      });
    }
    const observer = new IntersectionObserver(
      (entries) => {
        if (entries.some((entry) => entry.isIntersecting)) {
          showMore.current();
        }
      },
      { rootMargin: reachMargin },
    );
    observer.observe(target);
    return () => {
      observer.disconnect();
    };
  }, [paged.next, paged.loadingMore, paged.moreFailed, paged.rows.length]);
  return sentinel;
}

/** watchScroll is the reach check for a browser without IntersectionObserver:
 * passive scroll and resize listeners run the same test the observer's root
 * margin makes, whether the sentinel's top lies within one screen below the
 * viewport, and the check runs once at once, as an observer's first callback
 * does, so a short first page still fills. It returns the cleanup that removes
 * the listeners; the caller removes them while a read is in flight, as it
 * disconnects the observer.
 *
 * Spec: §13.10 (Domain browser) */
function watchScroll(target: HTMLElement, read: () => void): () => void {
  const check = () => {
    if (target.getBoundingClientRect().top <= window.innerHeight * 2) {
      read();
    }
  };
  const options: AddEventListenerOptions = { passive: true, capture: true };
  window.addEventListener('scroll', check, options);
  window.addEventListener('resize', check, { passive: true });
  check();
  return () => {
    window.removeEventListener('scroll', check, options);
    window.removeEventListener('resize', check);
  };
}

/** usePages follows the listing's cursor from the first page the table read.
 * Each first page that answers starts the list over, because a cursor belongs
 * to the set, the query, and the order it was issued for (§7.3.6). A page
 * asked for before the list started over is dropped on its return rather than
 * appended under the new order. */
function usePages(key: string, first: DomainListing | null, params: DomainListingQuery): Pages {
  const [more, setMore] = useState<DomainListingEntry[]>([]);
  const [next, setNext] = useState<string | null>(null);
  const [matched, setMatched] = useState(0);
  const [generation, setGeneration] = useState(0);
  const [loadingMore, setLoadingMore] = useState(false);
  const [moreFailed, setMoreFailed] = useState(false);
  const [announcement, setAnnouncement] = useState('');
  // inFlight is set from the moment a read starts until it settles or the
  // list starts over, so two observer callbacks in one frame start one read.
  const inFlight = useRef(false);
  // listedFor records the list the rows belong to, and `query` the filter of
  // the last first page that answered, which is null until one has.
  const query = params.query ?? '';
  const [listedFor, setListedFor] = useState<{ key: string; first: DomainListing | null; query: string | null }>({
    key,
    first,
    query: first === null ? null : query,
  });
  if (listedFor.key !== key || listedFor.first !== first) {
    setListedFor({ key, first, query: first === null ? listedFor.query : query });
    setMore([]);
    setNext(first?.next_cursor ?? null);
    setMatched(first?.matched ?? 0);
    setGeneration((g) => g + 1);
    setLoadingMore(false);
    setMoreFailed(false);
    // A change of the filter changes the count the table states, "Showing 0
    // of 0" included, so its first page is announced as an added page is. A
    // change of the order or of the set announces nothing.
    const refiltered = first !== null && listedFor.query !== null && listedFor.query !== query;
    setAnnouncement(refiltered ? showingLine(first.artifacts.length, first.matched) : '');
    inFlight.current = false;
  }
  const generationRef = useRef(generation);
  generationRef.current = generation;
  const rows = first === null ? [] : [...first.artifacts, ...more];
  const showMore = (onSettled?: (added: DomainListingEntry[] | null) => void) => {
    if (next === null || inFlight.current || first === null) {
      return;
    }
    inFlight.current = true;
    const askedIn = generation;
    const readWith = next;
    const listed = new Set(rows.map((row) => row.id));
    setLoadingMore(true);
    setMoreFailed(false);
    domainListing({ ...params, cursor: readWith }).then(
      (page) => {
        // A page read for a list that started over since, under another
        // choice, order, or filter, is dropped rather than appended.
        if (generationRef.current !== askedIn) {
          return;
        }
        inFlight.current = false;
        // A count or an ingest that changed between reads can move an
        // artifact across the cursor (§7.3.6), so a row already listed is
        // kept where it first appeared. A cursor equal to the one just read
        // would read the same page again, so it ends the list.
        const added = page.artifacts.filter((row) => !listed.has(row.id));
        setMore((prior) => [...prior, ...added]);
        setNext(page.next_cursor === readWith ? null : page.next_cursor);
        setMatched(page.matched);
        setLoadingMore(false);
        if (added.length > 0) {
          setAnnouncement(showingLine(listed.size + added.length, page.matched));
        }
        onSettled?.(added);
      },
      () => {
        if (generationRef.current !== askedIn) {
          return;
        }
        inFlight.current = false;
        setLoadingMore(false);
        setMoreFailed(true);
        onSettled?.(null);
      },
    );
  };
  return { rows, matched, next, loadingMore, moreFailed, announcement, showMore };
}

/** showingLine is what the live region announces: the rows the table shows
 * and the artifacts the listing matched, the larger of the two where a count
 * changed between reads. */
function showingLine(shown: number, matched: number): string {
  return `Showing ${formatCount(shown)} of ${formatCount(Math.max(matched, shown))} artifacts.`;
}
