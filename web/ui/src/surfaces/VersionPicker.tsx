// The artifact viewer's version control. The closed control is the version
// badge in the header, and it discloses a combobox over the versions of the
// copy on screen, which the §7.3.6 version list serves newest first a page at
// a time. The reader filters the list by typing, moves through it with the
// arrow keys, and opens a version with Enter, and a version the list does not
// hold can still be typed and opened (§13.10).

import { useEffect, useId, useLayoutEffect, useRef, useState, useSyncExternalStore } from 'react';

import type { KeyboardEvent, ReactNode, RefObject, UIEvent } from 'react';

import type { VersionEntry } from '../api';
import { artifactVersions } from '../api';
import { OptionOutcome, optionOutcomeName } from '../components/AttestationMarks';
import { usePopupDismiss } from '../components/focus';
import { formatVersion } from '../components/primitives';
import { since } from '../time';
import type { ListRead } from './versionreads';
import { VersionReads, heldRows } from './versionreads';

/** filterDelay is how long the control waits after a keystroke before it
 * reads the list for the typed text, so a version typed in one burst reads
 * once rather than once per character. */
export const filterDelay = 200;

/** viewportGutter is the page's side gutter at every width, which the popover
 * keeps clear of. */
const viewportGutter = 16;

/** useVersionReads holds the reads of one copy for the life of the control,
 * which the viewer mounts once per copy, and renders each change. */
function useVersionReads(id: string, layer: string): { reads: VersionReads; entries: Readonly<Record<string, ListRead>> } {
  const [reads] = useState(() => new VersionReads(id, layer, artifactVersions));
  const entries = useSyncExternalStore(
    (listener) => reads.subscribe(listener),
    () => reads.snapshot(),
  );
  return { reads, entries };
}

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
  const { reads, entries } = useVersionReads(id, layer);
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
  // A change of the page's address, a step back or forward or a link to
  // another version, leaves the copy the popover was opened over, so the
  // popover closes, which also stops its search. The control survives a
  // move to another version of the same copy, so without this the popover
  // stood open over the new page.
  useEffect(() => {
    if (!open) {
      return undefined;
    }
    const close = () => {
      setOpen(false);
    };
    window.addEventListener('hashchange', close);
    return () => {
      window.removeEventListener('hashchange', close);
    };
  }, [open]);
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
          entries={entries}
          onView={(version) => {
            setOpen(false);
            onView(version);
          }}
        />
      )}
    </span>
  );
}

/** shownRows is what the list draws for the typed text: the rows the read of
 * that text holds, nothing for a failed read, and until a first page arrives
 * the rows already held for the unfiltered list that contain the text, so a
 * keystroke narrows the list at once rather than emptying it while the read
 * is in flight. */
function shownRows(entries: Readonly<Record<string, ListRead>>, typed: string): VersionEntry[] {
  const read = entries[typed];
  if (read?.state === 'failed') {
    return [];
  }
  if (heldRows(read)) {
    return read.rows;
  }
  const all = heldRows(entries['']) ? entries[''].rows : [];
  return typed === '' ? all : all.filter((row) => row.version.includes(typed));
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
  entries,
  onView,
}: {
  field: RefObject<HTMLSpanElement | null>;
  fieldId: string;
  current: string;
  reads: VersionReads;
  entries: Readonly<Record<string, ListRead>>;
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
  const read = entries[typed];
  const all = entries[''];
  const rows = shownRows(entries, typed);
  const failed = read?.state === 'failed' || (typed === '' && all?.state === 'failed');
  // Typing makes the row whose version equals the typed text the active row,
  // or, where no row's version equals it, the first matching row (§13.10).
  const exact = typed === '' ? -1 : rows.findIndex((row) => row.version === typed);
  const at = rows.length === 0 ? -1 : Math.min(active ?? Math.max(exact, 0), rows.length - 1);
  // A read still in flight has no latest version yet, so the unfiltered
  // read's stands until it answers.
  const latest = read?.latest || all?.latest || '';
  const cursorRead = heldRows(read) ? typed : '';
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
  // The popover opens under the badge, and the badge can stand near the
  // viewport's right edge, where a 320px popover would run past it and pan
  // the page sideways at phone width. It is shifted left until it keeps the
  // page's 16px gutter, after every render, because the header row can
  // reflow under it, and whenever the viewport changes size.
  //
  // The popover is placed in page coordinates, and its text box takes the
  // focus only once it is placed, without scrolling: focusing a box that lies
  // past the right edge scrolls the page sideways, and a placement measured
  // in the scrolled page shifts the popover too little and leaves the page
  // panned. Should the opening have scrolled the page sideways anyway, it is
  // scrolled back to where it stood when the popover opened.
  const [openedAt] = useState(() => window.scrollX);
  const input = useRef<HTMLInputElement>(null);
  const focused = useRef(false);
  useLayoutEffect(() => {
    const place = () => {
      const popover = field.current;
      if (popover === null) {
        return;
      }
      popover.style.left = '0px';
      const box = popover.getBoundingClientRect();
      const left = box.left + window.scrollX;
      const right = box.right + window.scrollX;
      // The document's client width is the layout viewport. A phone browser
      // zooms out to fit content that overflows, which widens innerWidth to
      // the overflowing popover itself, so innerWidth cannot be the bound.
      const bound = document.documentElement.clientWidth - viewportGutter;
      const shift = Math.max(Math.min(0, bound - right), viewportGutter - left);
      popover.style.left = `${String(shift)}px`;
      if (focused.current) {
        return;
      }
      focused.current = true;
      input.current?.focus({ preventScroll: true });
      if (window.scrollX !== openedAt) {
        window.scrollTo({ left: openedAt, top: window.scrollY });
      }
    };
    place();
    window.addEventListener('resize', place);
    return () => {
      window.removeEventListener('resize', place);
    };
  });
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
      const answer = reads.get(wanted);
      const held = answer === undefined || answer.state === 'failed' ? [] : answer.rows;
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
        // A row chosen by hand replaces the choice a waiting Enter left to
        // the search, so the next Enter opens that row at once.
        cancelPending();
        setActive(next);
        return;
      }
      case 'ArrowUp':
        event.preventDefault();
        if (rows.length === 0) {
          return;
        }
        cancelPending();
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
    <span
      className="version-picker-field"
      id={fieldId}
      role="dialog"
      aria-label="Read another version"
      ref={field}
      // The state of the typed text's read, which the tests read to check that
      // no read stands as complete before every page was read.
      data-read-state={read?.state ?? 'unread'}
    >
      <label className="label" htmlFor={`${listId}-input`}>
        Version
      </label>
      <input
        id={`${listId}-input`}
        className="version-picker-input"
        type="text"
        value={text}
        placeholder="Filter or type a version"
        ref={input}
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
      ) : rows.length === 0 && (read === undefined || read.state === 'loading') ? (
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
        total={heldRows(all) ? all.count : null}
        matched={typed !== '' && heldRows(read) ? read.count : null}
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
