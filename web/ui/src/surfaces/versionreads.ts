// The version combobox's reads of the §7.3.6 version list: one entry per text
// the reader typed, each in an explicit state, and the search chain that pages
// through a text's matches until they decide the active row. The state lives
// here rather than in React state, because the search chain and the key
// handlers act between renders and must see a page the moment it arrives; the
// control subscribes and renders a snapshot.

import type { VersionEntry, VersionList, VersionListQuery } from '../api';

/** ReadState is the state of one text's read.
 *
 * - `loading`: a page is in flight. `prior` is the entry as it stood before
 *   that page started, which an aborted page restores.
 * - `partial`: some pages are held and `cursor` names the next one.
 * - `complete`: every page is held.
 * - `failed`: a page failed or was refused.
 *
 * A text with no entry is unread. */
export type ReadState = 'loading' | 'partial' | 'complete' | 'failed';

/** ListRead is one text's entry: the rows held so far in the order of the
 * read, the response's latest version and count, and the next page's cursor. */
export interface ListRead {
  state: ReadState;
  rows: VersionEntry[];
  latest: string;
  count: number;
  cursor: string | null;
  /** prior is the entry before the page in flight started, undefined for a
   * first page; it is set only in the loading state. */
  prior?: ListRead;
}

/** Fetcher reads one page of the version list. */
export type Fetcher = (params: VersionListQuery) => Promise<VersionList>;

/** filteredPage is the page size of a read of typed text, the largest the
 * version list serves, so a search for the equal row takes as few reads as it
 * can. */
export const filteredPage = 200;

/** holdsEqual reports whether an entry holds the row whose version equals the
 * text. */
export function holdsEqual(read: ListRead | undefined, text: string): boolean {
  return read !== undefined && read.rows.some((row) => row.version === text);
}

/** heldRows reports whether an entry's rows are an answer the list can draw:
 * held pages, whether or not a later page is in flight. A first page in
 * flight holds nothing yet, and a failed read draws its failure instead. */
export function heldRows(read: ListRead | undefined): read is ListRead {
  if (read === undefined) {
    return false;
  }
  if (read.state === 'loading') {
    return read.prior !== undefined && read.prior.state !== 'failed';
  }
  return read.state === 'partial' || read.state === 'complete';
}

interface Chain {
  controller: AbortController;
  done: Promise<boolean>;
}

/** VersionReads holds the reads of one copy of an artifact.
 *
 * Spec: §13.10 (Artifact viewer), §7.3.6 (Version list) */
export class VersionReads {
  private entries: Record<string, ListRead> = {};
  // The page in flight for each text, so two presses of an arrow key, or a
  // scroll during a search, never read the same page twice.
  private readonly inflight = new Map<string, Promise<void>>();
  // The live search chain, keyed by its text. At most one is live: a search
  // for other text aborts it.
  private chain: { text: string; run: Chain } | null = null;
  private readonly listeners = new Set<() => void>();
  private notifying = false;

  constructor(
    private readonly id: string,
    private readonly layer: string,
    private readonly fetcher: Fetcher,
  ) {}

  /** subscribe calls listener after every change of an entry. */
  subscribe(listener: () => void): () => void {
    this.listeners.add(listener);
    return () => {
      this.listeners.delete(listener);
    };
  }

  /** snapshot is the entries as they stand, a new object after each change. */
  snapshot(): Readonly<Record<string, ListRead>> {
    return this.entries;
  }

  /** get is one text's entry, undefined while the text is unread. */
  get(text: string): ListRead | undefined {
    return this.entries[text];
  }

  /** liveChains is the number of search chains running, which is never more
   * than one. */
  liveChains(): number {
    return this.chain === null ? 0 : 1;
  }

  private set(text: string, entry: ListRead | undefined): void {
    const next = { ...this.entries };
    if (entry === undefined) {
      delete next[text];
    } else {
      next[text] = entry;
    }
    this.entries = next;
    // The listeners hear of the changes once per microtask: a page sets the
    // loading state and its answer in quick succession, and the control
    // renders the list, which can hold a thousand rows, once for both. The
    // chain and the handlers read the entries directly, so they never wait
    // for the notice.
    if (!this.notifying) {
      this.notifying = true;
      queueMicrotask(() => {
        this.notifying = false;
        for (const listener of this.listeners) {
          listener();
        }
      });
    }
  }

  /** fetchPage reads the page after the rows held for text, or the first
   * page of an unread text. An aborted page restores the entry it found, so
   * an aborted first page leaves the text unread rather than empty. */
  private fetchPage(text: string, signal?: AbortSignal): Promise<void> {
    const running = this.inflight.get(text);
    if (running !== undefined) {
      return running;
    }
    const prior = this.entries[text];
    const cursor = prior?.cursor ?? undefined;
    this.set(text, {
      state: 'loading',
      rows: prior?.rows ?? [],
      latest: prior?.latest ?? '',
      count: prior?.count ?? 0,
      cursor: prior?.cursor ?? null,
      prior,
    });
    const page = this.fetcher({
      id: this.id,
      layer: this.layer === '' ? undefined : this.layer,
      query: text,
      cursor,
      limit: text === '' ? undefined : filteredPage,
      signal,
    }).then(
      (answer) => {
        this.inflight.delete(text);
        if (signal?.aborted === true) {
          this.set(text, prior);
          return;
        }
        const rows = cursor === undefined ? answer.versions : [...(prior?.rows ?? []), ...answer.versions];
        this.set(text, {
          state: answer.next_cursor === null ? 'complete' : 'partial',
          rows,
          latest: answer.latest,
          count: answer.version_count,
          cursor: answer.next_cursor,
        });
      },
      () => {
        this.inflight.delete(text);
        if (signal?.aborted === true) {
          this.set(text, prior);
          return;
        }
        // The read's answer changes nothing else the viewer draws, a
        // not-found answer included, so the failure is recorded as a fact
        // about the list alone and its code is not kept (§13.10).
        this.set(text, { state: 'failed', rows: [], latest: '', count: 0, cursor: null });
      },
    );
    this.inflight.set(text, page);
    return page;
  }

  /** read issues the first page of an unread text. */
  read(text: string): void {
    if (this.entries[text] === undefined) {
      void this.fetchPage(text);
    }
  }

  /** more reads the next page of a partial text. */
  more(text: string): void {
    if (this.entries[text]?.state === 'partial') {
      void this.fetchPage(text);
    }
  }

  /** forgetFailed drops every failed entry, so the next opening of the
   * control reads again rather than repeating an outage that has passed. */
  forgetFailed(): void {
    for (const [text, entry] of Object.entries(this.entries)) {
      if (entry.state === 'failed') {
        this.set(text, undefined);
      }
    }
  }

  /** abortSearches stops the live search, which the control does when the
   * popover closes: nobody is left to read the result. */
  abortSearches(): void {
    this.chain?.run.controller.abort();
    this.chain = null;
  }

  /** searched reports whether text's entry decides the active row: every
   * page is held, or the held rows hold the equal row. */
  searched(text: string): boolean {
    const entry = this.entries[text];
    return entry !== undefined && (entry.state === 'complete' || (entry.state === 'partial' && holdsEqual(entry, text)));
  }

  /** search reads the pages of typed text until they hold the row whose
   * version equals it, every page is held, or a page fails, and resolves
   * true then. The matches are newest first, so the equal row can lie on the
   * last page; the spec bounds nothing, so neither does the chain. It
   * resolves false when the chain was aborted, by a search for other text or
   * by abortSearches.
   *
   * Spec: §13.10 (Artifact viewer) */
  search(text: string): Promise<boolean> {
    if (this.chain !== null && this.chain.text === text) {
      return this.chain.run.done;
    }
    this.abortSearches();
    const controller = new AbortController();
    const run: Chain = { controller, done: Promise.resolve(false) };
    run.done = (async () => {
      for (;;) {
        if (controller.signal.aborted) {
          return false;
        }
        const entry = this.entries[text];
        if (entry?.state === 'loading') {
          await this.inflight.get(text);
          continue;
        }
        if (entry?.state === 'failed' || this.searched(text)) {
          return true;
        }
        await this.fetchPage(text, controller.signal);
      }
    })().finally(() => {
      if (this.chain?.run === run) {
        this.chain = null;
      }
    });
    this.chain = { text, run };
    return run.done;
  }
}
