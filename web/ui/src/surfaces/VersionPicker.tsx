// The artifact viewer's version control. The closed control is the version
// badge in the header, and it discloses a combobox over the versions of the
// copy on screen, which the §7.3.6 version list serves newest first a page at
// a time. The reader filters the list by typing, moves through it with the
// arrow keys, and opens a version with Enter, and a version the list does not
// hold can still be typed and opened (§13.10).

import { useEffect, useId, useRef, useState } from 'react';

import type { KeyboardEvent, ReactNode, RefObject, UIEvent } from 'react';

import type { VersionEntry, VersionList } from '../api';
import { artifactVersions } from '../api';
import { OptionOutcome, optionOutcomeName } from '../components/AttestationMarks';
import { usePopupDismiss } from '../components/focus';
import { formatVersion } from '../components/primitives';
import { since } from '../time';

/** ListRead is the state of the version list read for one query: the rows
 * read so far, in the order of the read, the response's latest version and
 * count, the cursor of the next page, and whether a page is in flight or the
 * read failed. */
interface ListRead {
  rows: VersionEntry[];
  latest: string;
  count: number;
  cursor: string | null;
  loading: boolean;
  failed: boolean;
}

 /** filteredPage is the page size of a read of typed text, the largest the
 * version list serves. */
const filteredPage = 200;

/** filterDelay is how long the control waits after a keystroke before it
 * reads the list for the typed text, so a version typed in one burst reads
 * once rather than once per character. */
export const filterDelay = 200;

/** exactSearchRows bounds how many rows of a read of typed text the control
 * pages through looking for the row whose version equals the text. */
const exactSearchRows = 1000;

const pending: ListRead = { rows: [], latest: '', count: 0, cursor: null, loading: true, failed: false };

/** useVersionReads holds the version list reads of one copy, one entry per
 * query text, so a reader who reopens the control or clears the filter is
 * shown what was read rather than waiting on the same read again. The viewer
 * mounts the control once per copy, so the entries never describe another
 * copy. `read` issues the first page of a query that has none, and `more`
 * reads the page after the last one held, once at a time. */
function useVersionReads(id: string, layer: string) {
  const [reads, setReads] = useState<Record<string, ListRead>>({});
  // The entries are also kept in a ref, and the queries with a page in
  // flight in a set, because `read` and `more` run from event handlers and
  // effects that would otherwise act on the state of the render that created
  // them, and two presses of an arrow key inside one render would read the
  // same page twice.
  const current = useRef(reads);
  current.current = reads;
  const inflight = useRef(new Set<string>());
  const update = (query: string, next: (prev: ListRead) => ListRead) => {
    setReads((all) => {
      const merged = { ...all, [query]: next(all[query] ?? pending) };
      current.current = merged;
      return merged;
    });
  };
  const fetchPage = (query: string, cursor: string | undefined) => {
    if (inflight.current.has(query)) {
      return;
    }
    inflight.current.add(query);
    update(query, (prev) => ({ ...prev, loading: true }));
    const settle = () => {
      inflight.current.delete(query);
    };
    // A read of typed text asks for the largest page, so the row whose
    // version equals the text is among the rows it holds even where many
    // newer versions contain that text.
    const limit = query === '' ? undefined : filteredPage;
    artifactVersions({ id, layer: layer === '' ? undefined : layer, query, cursor, limit }).then(
      (page: VersionList) => {
        settle();
        update(query, (prev) => ({
          rows: cursor === undefined ? page.versions : [...prev.rows, ...page.versions],
          latest: page.latest,
          count: page.version_count,
          cursor: page.next_cursor,
          loading: false,
          failed: false,
        }));
      },
      () => {
        settle();
        // The read's answer changes nothing else the viewer draws, a
        // not-found answer included, so the failure is recorded as a fact
        // about the list alone and its code is not kept (§13.10).
        update(query, (prev) => ({ ...prev, loading: false, failed: true }));
      },
    );
  };
  return {
    get: (query: string): ListRead | undefined => reads[query],
    // forgetFailed drops every read that failed, so the next opening of the
    // control reads again rather than repeating an outage that has passed.
    forgetFailed: () => {
      const kept = Object.fromEntries(Object.entries(current.current).filter(([, held]) => !held.failed));
      if (Object.keys(kept).length !== Object.keys(current.current).length) {
        current.current = kept;
        setReads(kept);
      }
    },
    read: (query: string) => {
      if (current.current[query] === undefined) {
        fetchPage(query, undefined);
      }
    },
    more: (query: string) => {
      const held = current.current[query];
      if (held !== undefined && !held.loading && !held.failed && held.cursor !== null) {
        fetchPage(query, held.cursor);
      }
    },
  };
}

type VersionReads = ReturnType<typeof useVersionReads>;

/** VersionPicker is the version control in the artifact header: the version
 * badge, and the combobox it discloses. Its list holds the versions of the
 * copy on screen, read with the address's layer where the address names one
 * and without a layer otherwise, so on an address that names no layer it
 * lists the versions of the reader's serving copy. The list is read when the
 * control is first opened rather than with the page, because most readers
 * never open it.
 *
 * Spec: §13.10 (Artifact viewer), §7.3.6 (Version list)
 */
export function VersionPicker({
  trigger,
  id,
  layer,
  current,
  onView,
}: {
  trigger: RefObject<HTMLButtonElement | null>;
  id: string;
  /** layer is the raw ID of the layer the page's address names, and the
   * empty string where it names none. */
  layer: string;
  /** current is the version on screen, which the list marks. */
  current: string;
  onView: (version: string) => void;
}) {
  const [open, setOpen] = useState(false);
  const reads = useVersionReads(id, layer);
  // The badge points aria-controls at the popover it discloses and names its
  // kind. The popover holds the combobox and its own list, takes focus on
  // opening, returns it on Escape, and closes on a press outside it, so it is
  // a non-modal dialog and says so on both ends.
  const fieldId = useId();
  const field = usePopupDismiss<HTMLSpanElement>(
    open,
    () => {
      setOpen(false);
    },
    trigger,
  );
  const label = formatVersion(current);
  return (
    <span className="version-picker">
      <button
        type="button"
        ref={trigger}
        className="badge version-picker-open"
        aria-expanded={open}
        aria-haspopup="dialog"
        aria-controls={fieldId}
        aria-label={`Version ${label === '' ? 'unstated' : label}. Read another version.`}
        onClick={() => {
          if (!open) {
            reads.forgetFailed();
            reads.read('');
          }
          setOpen(!open);
        }}
      >
        {label === '' ? 'version' : label}
        <span aria-hidden="true" className="version-picker-caret">
          ▾
        </span>
      </button>
      {open && (
        <VersionField
          field={field}
          fieldId={fieldId}
          current={current}
          reads={reads}
          onView={(version) => {
            setOpen(false);
            onView(version);
          }}
        />
      )}
    </span>
  );
}

/** shownRows is what the list draws for the typed text: the rows of the read
 * of that text once it has rows or has settled, and until then the rows
 * already held for the unfiltered list that contain the text, so a keystroke
 * narrows the list at once rather than emptying it while the read is in
 * flight. */
function shownRows(reads: VersionReads, typed: string): { rows: VersionEntry[]; read: ListRead | undefined } {
  const read = reads.get(typed);
  if (read !== undefined && (read.rows.length > 0 || !read.loading)) {
    return { rows: read.rows, read };
  }
  const all = reads.get('')?.rows ?? [];
  return { rows: typed === '' ? all : all.filter((row) => row.version.includes(typed)), read };
}

/** VersionField is one opening of the combobox. It is mounted only while the
 * popover is open, so the text the reader typed and the active row are
 * discarded with it.
 *
 * Spec: §13.10 (Artifact viewer)
 */
function VersionField({
  field,
  fieldId,
  current,
  reads,
  onView,
}: {
  field: RefObject<HTMLSpanElement | null>;
  fieldId: string;
  current: string;
  reads: VersionReads;
  onView: (version: string) => void;
}) {
  const [text, setText] = useState('');
  // active is the row the arrow keys moved to, and null until they move,
  // which leaves the active row to the typed text (see `at`).
  const [active, setActive] = useState<number | null>(null);
  const listId = useId();
  const optionId = (at: number) => `${listId}-option-${String(at)}`;
  // A version holds no white space, so the edges of the typed text are
  // dropped before it filters the list or names a version to open.
  const typed = text.trim();
  // The unfiltered list is read at once, and a read of typed text waits for
  // the reader to pause, so the keys and Enter act on the list as it stands
  // in the meantime.
  useEffect(() => {
    if (typed === '') {
      reads.read('');
      return undefined;
    }
    const timer = setTimeout(() => {
      reads.read(typed);
    }, filterDelay);
    return () => {
      clearTimeout(timer);
    };
    // reads is rebuilt on every render; the read is keyed by the text.
  }, [typed]);
  const { rows, read } = shownRows(reads, typed);
  const all = reads.get('');
  const failed = read?.failed === true || (typed === '' && all?.failed === true);
  // Typing makes the row whose version equals the typed text the active row,
  // or, where no row's version equals it, the first matching row (§13.10).
  const exact = typed === '' ? -1 : rows.findIndex((row) => row.version === typed);
  const at = rows.length === 0 ? -1 : Math.min(active ?? Math.max(exact, 0), rows.length - 1);
  // A read of typed text holds the newest matches first, so the version that
  // equals the text can lie on a later page; the control reads on, within a
  // bound, until it holds that row or the matches run out.
  const searching =
    typed !== '' &&
    exact < 0 &&
    read !== undefined &&
    !read.loading &&
    !read.failed &&
    read.cursor !== null &&
    read.rows.length < exactSearchRows;
  useEffect(() => {
    if (searching) {
      reads.more(typed);
    }
  }, [searching, typed, read?.rows.length]);
  // A read still in flight has no latest version yet, so the unfiltered
  // read's stands until it answers.
  const latest = read?.latest || all?.latest || '';
  const cursorRead = read !== undefined && read.rows.length > 0 ? typed : '';
  useEffect(() => {
    if (at >= 0) {
      document.getElementById(optionId(at))?.scrollIntoView?.({ block: 'nearest' });
    }
  }, [at]);
  // Enter opens the active row's version, and where no row is drawn it opens
  // the typed text as a version, which the viewer answers as it answers any
  // version the registry does not serve. That also holds where the read
  // failed, so a reader who knows the version is never stopped by the list.
  const commit = () => {
    onView(at >= 0 ? rows[at].version : typed);
  };
  const onKeyDown = (event: KeyboardEvent<HTMLInputElement>) => {
    switch (event.key) {
      case 'ArrowDown': {
        event.preventDefault();
        if (rows.length === 0) {
          return;
        }
        const next = Math.min(at + 1, rows.length - 1);
        // The last row held is the end of the list the reader can reach, so
        // reaching it reads the next page, as scrolling to the end does.
        if (next === rows.length - 1) {
          reads.more(cursorRead);
        }
        setActive(next);
        return;
      }
      case 'ArrowUp':
        event.preventDefault();
        setActive(Math.max(at - 1, 0));
        return;
      case 'Enter':
        // The commit closes the popover and hands focus back to the badge
        // while the press is still being processed, so the key's default
        // action is refused: the browser would otherwise carry the Enter on
        // to the badge and open the popover again.
        event.preventDefault();
        commit();
        return;
      default:
    }
  };
  const onScroll = (event: UIEvent<HTMLUListElement>) => {
    const list = event.currentTarget;
    if (list.scrollTop + list.clientHeight >= list.scrollHeight - 24) {
      reads.more(cursorRead);
    }
  };
  const now = Date.now();
  return (
    <span className="version-picker-field" id={fieldId} role="dialog" aria-label="Read another version" ref={field}>
      <label className="label" htmlFor={`${listId}-input`}>
        Version
      </label>
      <input
        id={`${listId}-input`}
        className="version-picker-input"
        type="text"
        value={text}
        placeholder="Filter or type a version"
        autoFocus
        autoComplete="off"
        spellCheck={false}
        role="combobox"
        // The visible label is set in capitals by the stylesheet, and a
        // browser can carry that transform into the computed name, which a
        // screen reader then spells letter by letter.
        aria-label="Version"
        aria-autocomplete="list"
        aria-controls={listId}
        aria-expanded={rows.length > 0}
        aria-activedescendant={at < 0 ? undefined : optionId(at)}
        onChange={(event) => {
          setText(event.target.value);
          setActive(null);
        }}
        onKeyDown={onKeyDown}
      />
      {failed ? (
        <p className="version-list-state" data-testid="version-list-failed">
          The versions could not be read. Type a version and press Enter to open it.
        </p>
      ) : rows.length === 0 && (read === undefined || read.loading) ? (
        <p className="version-list-state quiet">Reading the versions.</p>
      ) : rows.length === 0 ? (
        <p className="version-list-state" data-testid="version-list-empty">
          No version matches. Press Enter to open <bdi className="mono">{typed}</bdi> anyway.
        </p>
      ) : null}
      {/* The list stays in the document while it is empty, so the combobox
          always controls an element that exists. */}
      <ul
        className="version-list"
        id={listId}
        role="listbox"
        aria-label="Versions"
        hidden={rows.length === 0}
        onScroll={onScroll}
      >
        {rows.map((row, i) => (
          <VersionOption
            key={row.version}
            id={optionId(i)}
            row={row}
            typed={typed}
            active={i === at}
            current={row.version === current}
            latest={row.version === latest}
            now={now}
            onHover={() => {
              setActive(i);
            }}
            onPick={() => {
              onView(row.version);
            }}
          />
        ))}
      </ul>
      <VersionListFoot
        typed={typed}
        total={all !== undefined && !all.loading && !all.failed ? all.count : null}
        matched={typed !== '' && read !== undefined && !read.loading && !read.failed ? read.count : null}
        opens={at >= 0 ? formatVersion(rows[at].version) : typed}
      />
    </span>
  );
}

/** VersionOption is one row of the list: the version with the typed text
 * emphasized, a "latest" tag on the version a load naming no version serves,
 * a "deprecated" tag, the outcome mark, and the ingest time. The version on
 * screen carries a leading check, which is a different mark from the tint and
 * the bar of the active row, so the reader tells where they are from where
 * the arrow keys stand. The row's accessible name states each of those, and
 * the outcome mark takes no place in the focus order, because the combobox
 * keeps the focus in its text box. */
function VersionOption({
  id,
  row,
  typed,
  active,
  current,
  latest,
  now,
  onHover,
  onPick,
}: {
  id: string;
  row: VersionEntry;
  typed: string;
  active: boolean;
  current: boolean;
  latest: boolean;
  now: number;
  onHover: () => void;
  onPick: () => void;
}) {
  const age = since(row.ingested_at, now);
  const outcome = optionOutcomeName(row.attestation_outcome);
  const name = [
    formatVersion(row.version),
    latest ? 'latest' : '',
    row.deprecated === true ? 'deprecated' : '',
    current ? 'shown on this page' : '',
    outcome,
    `ingested ${age}`,
  ]
    .filter((part) => part !== '')
    .join(', ');
  const classes = ['version-option'];
  if (active) {
    classes.push('version-option-active');
  }
  if (current) {
    classes.push('version-option-current');
  }
  return (
    <li
      id={id}
      role="option"
      aria-selected={active}
      aria-label={name}
      className={classes.join(' ')}
      data-testid="version-option"
      onMouseMove={onHover}
      // The press is taken on pointer down so the text box keeps the focus,
      // which the combobox needs to go on taking keys.
      onMouseDown={(event) => {
        event.preventDefault();
      }}
      onClick={onPick}
    >
      <span className="version-option-mark" aria-hidden="true">
        {current ? '✓' : ''}
      </span>
      <span className="mono version-option-version">{emphasize(formatVersion(row.version), typed)}</span>
      {latest && <span className="version-option-tag version-option-latest">latest</span>}
      {row.deprecated === true && <span className="version-option-tag version-option-deprecated">deprecated</span>}
      <OptionOutcome outcome={row.attestation_outcome} />
      <span className="mono quiet version-option-age" title={row.ingested_at}>
        {age}
      </span>
    </li>
  );
}

/** emphasize sets each occurrence of the typed text in the version in bold.
 * The drawn version carries the `v` prefix, so the occurrences are found in
 * the version itself and the prefix is left as it is. */
function emphasize(drawn: string, typed: string): ReactNode {
  if (typed === '') {
    return drawn;
  }
  const prefix = drawn.length > 0 && drawn.startsWith('v') ? 'v' : '';
  const parts = drawn.slice(prefix.length).split(typed);
  const out: ReactNode[] = [prefix];
  parts.forEach((part, i) => {
    if (i > 0) {
      out.push(
        <strong key={i} className="version-option-match">
          {typed}
        </strong>,
      );
    }
    out.push(part);
  });
  return out;
}

/** VersionListFoot states the number of versions from the count of the read
 * without typed text and, while the control holds typed text, the number
 * that match it from the count of that read, beside what Enter opens. The
 * count is a live region, so a reader who cannot see the list hears how many
 * versions match as the read settles. */
function VersionListFoot({
  typed,
  total,
  matched,
  opens,
}: {
  typed: string;
  total: number | null;
  matched: number | null;
  opens: string;
}) {
  let count = '';
  if (typed === '') {
    count = total === null ? '' : `${String(total)} ${total === 1 ? 'version' : 'versions'}`;
  } else if (matched !== null) {
    count =
      total === null
        ? `${String(matched)} ${matched === 1 ? 'version matches' : 'versions match'}`
        : `${String(matched)} of ${String(total)} ${total === 1 ? 'version' : 'versions'} ${matched === 1 ? 'matches' : 'match'}`;
  }
  return (
    <p className="version-list-foot">
      <span role="status" aria-live="polite" data-testid="version-count">
        {count}
      </span>
      {opens !== '' && (
        <span className="quiet version-list-hint">
          <span aria-hidden="true">↵</span> opens <bdi className="mono">{opens}</bdi>
        </span>
      )}
    </p>
  );
}
