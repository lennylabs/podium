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

const pending: ListRead = { rows: [], latest: '', count: 0, cursor: null, loading: true, failed: false };

/** holdsEqual reports whether a read holds the row whose version equals the
 * typed text. */
function holdsEqual(read: ListRead | undefined, typed: string): boolean {
  return read !== undefined && read.rows.some((row) => row.version === typed);
}

/** useVersionReads holds the version list reads of one copy, one entry per
 * query text, so a reader who reopens the control or clears the filter is
 * shown what was read rather than waiting on the same read again. The viewer
 * mounts the control once per copy, so the entries never describe another
 * copy. `read` issues the first page of a query that has none, `more` reads
 * the page after the last one held, once at a time, and `search` runs the
 * chain of pages that decides the active row of typed text.
 *
 * The entries live in a ref that every read updates synchronously, and the
 * state is a copy of it that renders them, because the search chain and the
 * handlers act between renders: they must see a page the moment it arrives
 * rather than at the next render. */
function useVersionReads(id: string, layer: string) {
  const store = useRef<Record<string, ListRead>>({});
  const [reads, setReads] = useState(store.current);
  // The page in flight for each query, so two presses of an arrow key inside
  // one render, or a scroll during a search, never read the same page twice.
  const inflight = useRef(new Map<string, Promise<void>>());
  // The search chain of each query, at most one of which runs: a new text
  // aborts the chain of the old one.
  const chains = useRef(new Map<string, { controller: AbortController; done: Promise<boolean>; finished: boolean }>());
  const update = (query: string, next: (prev: ListRead) => ListRead) => {
    store.current = { ...store.current, [query]: next(store.current[query] ?? pending) };
    setReads(store.current);
  };
  const fetchPage = (query: string, cursor: string | undefined, signal?: AbortSignal): Promise<void> => {
    const running = inflight.current.get(query);
    if (running !== undefined) {
      return running;
    }
    update(query, (prev) => ({ ...prev, loading: true }));
    // A read of typed text asks for the largest page, so the search for the
    // row whose version equals the text takes as few reads as it can.
    const limit = query === '' ? undefined : filteredPage;
    const page = artifactVersions({ id, layer: layer === '' ? undefined : layer, query, cursor, limit, signal }).then(
      (answer: VersionList) => {
        inflight.current.delete(query);
        update(query, (prev) => ({
          rows: cursor === undefined ? answer.versions : [...prev.rows, ...answer.versions],
          latest: answer.latest,
          count: answer.version_count,
          cursor: answer.next_cursor,
          loading: false,
          failed: false,
        }));
      },
      () => {
        inflight.current.delete(query);
        // An aborted page is no failure: the text it was read for is gone.
        if (signal?.aborted === true) {
          update(query, (prev) => ({ ...prev, loading: false }));
          return;
        }
        // The read's answer changes nothing else the viewer draws, a
        // not-found answer included, so the failure is recorded as a fact
        // about the list alone and its code is not kept (§13.10).
        update(query, (prev) => ({ ...prev, loading: false, failed: true }));
      },
    );
    inflight.current.set(query, page);
    return page;
  };
  return {
    get: (query: string): ListRead | undefined => reads[query],
    /** now is the entry as the latest page left it, between renders. */
    now: (query: string): ListRead | undefined => store.current[query],
    // forgetFailed drops every read that failed, so the next opening of the
    // control reads again rather than repeating an outage that has passed.
    forgetFailed: () => {
      const failed = Object.keys(store.current).filter((query) => store.current[query].failed);
      if (failed.length === 0) {
        return;
      }
      for (const query of failed) {
        chains.current.delete(query);
      }
      store.current = Object.fromEntries(Object.entries(store.current).filter(([, held]) => !held.failed));
      setReads(store.current);
    },
    read: (query: string) => {
      if (store.current[query] === undefined) {
        void fetchPage(query, undefined);
      }
    },
    more: (query: string) => {
      const held = store.current[query];
      if (held !== undefined && !held.loading && !held.failed && held.cursor !== null) {
        void fetchPage(query, held.cursor);
      }
    },
    /** search reads the pages of typed text until one holds the row whose
     * version equals the text or the matches run out, and resolves then. The
     * matches are newest first, so the equal row can lie on the last page;
     * the spec bounds nothing, so neither does the chain. A chain for other
     * text is aborted, so only the current text's chain reads. It resolves
     * true when the chain finished and false when it was aborted.
     *
     * Spec: §13.10 (Artifact viewer) */
    search: (query: string): Promise<boolean> => {
      const held = chains.current.get(query);
      if (held !== undefined && !held.controller.signal.aborted) {
        return held.done;
      }
      for (const [other, chain] of chains.current) {
        if (other !== query) {
          chain.controller.abort();
          chains.current.delete(other);
        }
      }
      const controller = new AbortController();
      const entry = { controller, done: Promise.resolve(false), finished: false };
      entry.done = (async () => {
        for (;;) {
          if (controller.signal.aborted) {
            return false;
          }
          const read = store.current[query];
          if (read === undefined) {
            await fetchPage(query, undefined, controller.signal);
          } else if (read.loading) {
            await (inflight.current.get(query) ?? fetchPage(query, read.cursor ?? undefined, controller.signal));
          } else if (read.failed || read.cursor === null || holdsEqual(read, query)) {
            return !controller.signal.aborted;
          } else {
            await fetchPage(query, read.cursor, controller.signal);
          }
        }
      })().finally(() => {
        entry.finished = true;
      });
      chains.current.set(query, entry);
      return entry.done;
    },
    /** abortSearches stops every running search, which the control does when
     * the popover closes: nobody is left to read the result. */
    abortSearches: () => {
      for (const chain of chains.current.values()) {
        chain.controller.abort();
      }
      chains.current.clear();
    },
    /** searched reports whether the search of typed text has finished: its
     * chain ran to its end, or the rows held for the text already decide
     * the active row, because the matches ran out or the equal row is
     * among them. A failed read decides nothing, and is read again. */
    searched: (query: string): boolean => {
      const held = store.current[query];
      const decided = held !== undefined && !held.loading && !held.failed && (held.cursor === null || holdsEqual(held, query));
      return decided || chains.current.get(query)?.finished === true;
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
  // The unfiltered list is read at once, and the search of typed text waits
  // for the reader to pause. The pending timer is kept in a ref so Enter can
  // start the search at once rather than wait out the pause.
  const timer = useRef<ReturnType<typeof setTimeout> | null>(null);
  useEffect(() => {
    if (typed === '') {
      reads.read('');
      return undefined;
    }
    timer.current = setTimeout(() => {
      timer.current = null;
      void reads.search(typed);
    }, filterDelay);
    return () => {
      if (timer.current !== null) {
        clearTimeout(timer.current);
        timer.current = null;
      }
    };
    // reads is rebuilt on every render; the search is keyed by the text.
  }, [typed]);
  const { rows, read } = shownRows(reads, typed);
  const all = reads.get('');
  const failed = read?.failed === true || (typed === '' && all?.failed === true);
  // Typing makes the row whose version equals the typed text the active row,
  // or, where no row's version equals it, the first matching row (§13.10).
  const exact = typed === '' ? -1 : rows.findIndex((row) => row.version === typed);
  const at = rows.length === 0 ? -1 : Math.min(active ?? Math.max(exact, 0), rows.length - 1);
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
  //
  // Until the search of the typed text has finished, the rows on screen are
  // the held rows that contain it, which can lack the equal row while a newer
  // version contains the text. Enter then starts the search at once, waits
  // for it, and opens the equal row, the first match, or, where the read
  // failed or nothing matches, the typed text (§13.10). A held row that
  // equals the text, and a row the arrow keys chose, open at once.
  // pending is the text a waiting Enter was pressed on, null when no Enter
  // waits. A change of the text clears it, so the wait opens nothing for text
  // the reader has since changed. It is state as well as a ref, because the
  // footer states the wait.
  const pending = useRef<string | null>(null);
  const [waiting, setWaiting] = useState(false);
  const cancelPending = () => {
    pending.current = null;
    setWaiting(false);
  };
  // The text the field holds now, read by a wait that resolves after the
  // render that started it.
  const holds = useRef(typed);
  holds.current = typed;
  // A wait that outlives the popover, which Escape or a press outside closes,
  // opens nothing, and the search it waits on stops: the reader has left the
  // control.
  const alive = useRef(true);
  useEffect(
    () => () => {
      alive.current = false;
      reads.abortSearches();
    },
    // reads is rebuilt on every render; the cleanup runs once, on unmount.
    [],
  );
  const commit = () => {
    if (pending.current !== null) {
      return;
    }
    const settled = typed === '' || reads.searched(typed);
    if (settled || exact >= 0 || active !== null) {
      onView(at >= 0 ? rows[at].version : typed);
      return;
    }
    if (timer.current !== null) {
      clearTimeout(timer.current);
      timer.current = null;
    }
    const wanted = typed;
    pending.current = wanted;
    setWaiting(true);
    void reads.search(wanted).then((finished) => {
      // The wait opens a version only for the text it was pressed on: the
      // field still holds that text, no keystroke cancelled the wait, and the
      // search ran to its end rather than being aborted by newer text.
      if (!finished || !alive.current || pending.current !== wanted || holds.current !== wanted) {
        return;
      }
      pending.current = null;
      const read = reads.now(wanted);
      const held = read === undefined || read.failed ? [] : read.rows;
      const equal = held.find((row) => row.version === wanted);
      onView(equal?.version ?? held[0]?.version ?? wanted);
    });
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
          cancelPending();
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
        waiting={waiting}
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
  waiting,
}: {
  typed: string;
  total: number | null;
  matched: number | null;
  opens: string;
  /** waiting is set while Enter waits on the search, which decides what it
   * opens, so the hint names no row until then. */
  waiting: boolean;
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
      {waiting ? (
        <span className="quiet version-list-hint" data-testid="version-list-searching">
          Searching the versions…
        </span>
      ) : opens !== '' && (
        <span className="quiet version-list-hint">
          <span aria-hidden="true">↵</span> opens <bdi className="mono">{opens}</bdi>
        </span>
      )}
    </p>
  );
}
