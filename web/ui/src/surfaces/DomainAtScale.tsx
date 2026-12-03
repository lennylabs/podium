// The domain browser's subdomain tiles and the filter field the domain page
// closes its section rows with. Every domain page lists its subdomains as
// count tiles with their own filter, whatever their number, so a page reads
// the same at every level of the hierarchy (§13.10).

import { useState } from "react";

import type { DomainDescriptor } from "../api";
import { EmptyState, Magnifier } from "../components/primitives";
import {
  artifactCountLabel,
  artifactCounts,
  domainLabel,
  subdomainCountLabel,
} from "../domain";
import { domainHref } from "../route";

/** tileCap is how many tiles the grid shows before the reader asks for the
 * rest, which keeps a domain with dozens of children to one screen. */
const tileCap = 12;

/** subdomainViews pairs each view with the label its segment carries. The
 * state key is lowercase because it names a CSS class, and a segment label is
 * sentence-case prose the way every other segmented control in the build reads
 * (§13.10). */
const subdomainViews = [
  { view: "grid", label: "Grid" },
  { view: "list", label: "List" },
] as const;

/** FilterField is the narrow filter the subdomain tiles and the domain table
 * close their header row with. It is a row rather than a bare input, so the magnifier sits inside
 * the border the way it does in the top bar's search trigger and on the search
 * surface, which is what marks the control as a filter (§13.10). */
export function FilterField({
  label,
  value,
  onTyped,
}: {
  label: string;
  value: string;
  onTyped: (text: string) => void;
}) {
  return (
    <div className="filter-field">
      <Magnifier size={13} />
      <input
        className="filter-input"
        type="search"
        aria-label={label}
        placeholder={label}
        value={value}
        onChange={(event) => {
          onTyped(event.target.value);
        }}
      />
    </div>
  );
}

/** SubdomainTiles lists a domain's subdomains: the section label carrying the
 * child count, a filter over the names and a grid-or-list toggle on the same
 * row, and one tile per child.
 *
 * The tile states how many artifacts stand under the child, which is what puts
 * the reader on the busiest one first: the grid is ordered by that count, and
 * the caption under it says so. A load_domain descriptor
 * (`pkg/registry/server/server.go`, `DomainDescriptor`) carries the nested
 * subtree and no artifact count, so the count comes from the §4.5.2 catalog
 * read the browser issues for the page rather than from a scoped search behind
 * every tile.
 *
 * A catalog read that failed arrives as a null and leaves the grid in the order
 * the response returned, with the tile stating what that response reported
 * below the child, which is its subdomain count where it carries one. */
export function SubdomainTiles({
  subdomains,
  parent,
  catalog,
}: {
  subdomains: DomainDescriptor[];
  parent: string;
  catalog: string[] | null;
}) {
  const [filter, setFilter] = useState("");
  const [view, setView] = useState<"grid" | "list">("grid");
  const [all, setAll] = useState(false);

  const counts =
    catalog === null
      ? null
      : artifactCounts(
          catalog,
          subdomains.map((child) => child.path),
          parent,
        );
  // The busiest child leads, and children that hold the same number keep the
  // path order the response returned them in.
  const ordered =
    counts === null
      ? subdomains
      : [...subdomains].sort(
          (a, b) => (counts.get(b.path) ?? 0) - (counts.get(a.path) ?? 0),
        );

  const needle = filter.trim().toLowerCase();
  // The filter runs over the label the tile carries, so a reader who types
  // what is on screen matches the tile they can see.
  const matched =
    needle === ""
      ? ordered
      : ordered.filter((child) =>
          domainLabel(child.path, parent).toLowerCase().includes(needle),
        );
  const shown = all ? matched : matched.slice(0, tileCap);

  return (
    <div className="subdomain-tiles">
      <div className="section-head">
        <h2 className="label">Subdomains</h2>
        {/* The count states the listing under it rather than the domain's
            own total, so a filter that narrows the grid narrows the figure
            with it. The header badge beside the domain name is where the
            unfiltered total is read. */}
        <span className="mono quiet section-count">{matched.length}</span>
        <FilterField label="Filter subdomains" value={filter} onTyped={setFilter} />
        <div className="segmented" role="group" aria-label="Subdomain view">
          {subdomainViews.map((choice) => (
            <button
              key={choice.view}
              type="button"
              className={
                view === choice.view ? "segment segment-on" : "segment"
              }
              aria-pressed={view === choice.view}
              onClick={() => {
                setView(choice.view);
              }}
            >
              {choice.label}
            </button>
          ))}
        </div>
      </div>
      {/* A filter that matches nothing states the outcome. Dropping the grid
          and leaving the controls over blank space reads as a listing that
          failed to load (§13.10). */}
      {matched.length === 0 ? (
        <EmptyState title="Nothing matched">
          Clear the filter to see every subdomain.
        </EmptyState>
      ) : (
        <ul
          className={view === "grid" ? "tile-grid" : "tile-list"}
          aria-label="Subdomains"
        >
          {shown.map((child) => {
            const count =
              counts === null
                ? subdomainCountLabel((child.subdomains ?? []).length)
                : artifactCountLabel(counts.get(child.path) ?? 0);
            return (
              <li
                key={child.path}
                className={view === "grid" ? "tile" : "tile tile-row"}
              >
                {/* The tile is one target, on both arms. The name carries the
                  overlay that makes the whole tile follow the link
                  (`index.css`, `.stretched-link`), so the row's description
                  and its count are aimable too. */}
                <a
                  className="tile-name mono stretched-link"
                  href={domainHref(child.path)}
                >
                  {domainLabel(child.path, parent)}
                </a>
                {/* The row has the width for what the tile has no room to
                  carry, so the list arm states the child's description on the
                  same line. The grid arm leaves it out: a six-column tile
                  clips it to a few characters. */}
                {view === "list" && (
                  <span
                    className={`quiet clipped tile-description${
                      child.description === undefined ||
                      child.description === ""
                        ? " absent-description"
                        : ""
                    }`}
                  >
                    {child.description === undefined || child.description === ""
                      ? "No description."
                      : child.description}
                  </span>
                )}
                {count !== null && (
                  <span className="mono quiet tile-count">{count}</span>
                )}
              </li>
            );
          })}
        </ul>
      )}
      {/* The filter rewrites the grid and the count in the heading above it,
          and neither is a change a reader who cannot see the page is told
          about. The region is rendered on every state of the section, empty
          until a filter is typed: a region mounted at the moment its text
          arrives is not in the accessibility tree when the change happens,
          and the announcement is dropped (§13.10). */}
      <p
        className="assistive-only"
        role="status"
        aria-live="polite"
        data-testid="subdomain-filter-announcement"
      >
        {filterAnnouncement(
          needle !== "",
          matched.length,
          ordered.length,
          "subdomain",
        )}
      </p>
      <div className="tile-foot">
        {!all && matched.length > shown.length && (
          <button
            type="button"
            className="tile-more"
            data-testid="show-all-subdomains"
            onClick={() => {
              setAll(true);
            }}
          >
            Show all {matched.length} subdomains
          </button>
        )}
        {counts !== null && matched.length > 0 && (
          <span className="quiet tile-order">Sorted by artifact count.</span>
        )}
      </div>
    </div>
  );
}

/** filterAnnouncement is what the tile filter says to a reader who cannot see
 * the grid it rewrote. It is empty while no filter is applied, so the grid is
 * announced when the reader narrows it rather than on the first paint, and it
 * counts against the tiles the response returned. */
function filterAnnouncement(
  filtering: boolean,
  matched: number,
  total: number,
  noun: string,
): string {
  if (!filtering) {
    return "";
  }
  if (matched === 0) {
    return `No ${noun} matched.`;
  }
  return `${String(matched)} of ${String(total)} ${total === 1 ? noun : `${noun}s`} matched.`;
}
