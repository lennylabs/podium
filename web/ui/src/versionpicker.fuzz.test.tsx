// Randomized sequences against the version combobox. Each sequence types,
// erases, presses Enter, the arrow keys, and Escape, reopens the control, and
// settles, fails, or delays the version list reads of a fake registry whose
// version set is large enough to page, and checks after every step:
//
// - A navigation happens only on an Enter that no later edit or close
//   withdrew, and it opens the version equal to the Enter's text when the full
//   set holds one, otherwise the first match in the full set, otherwise the
//   typed text, or the typed text after a failed read. An Enter after the
//   arrow keys chose a row opens exactly that row, at once, and an arrow key
//   withdraws a waiting Enter.
// - At the end of a sequence, once every read has answered, the last Enter no
//   edit, arrow key, or close withdrew has navigated.
// - At most one search chain is live: the requests in flight that a search
//   issued, which carry an abort signal, are for one text at most.
// - No read stands as complete unless every page was read: a complete read
//   of the typed text draws every match of the full set, in order.
//
// A failure names the seed and the actions, so the sequence can be replayed.
//
// Spec: §13.10 (Artifact viewer), §7.3.6 (Version list)

import { act, cleanup, fireEvent, render, screen } from '@testing-library/react';
import { useRef } from 'react';
import { afterEach, describe, expect, it, vi } from 'vitest';

import { filterDelay, VersionPicker } from './surfaces/VersionPicker';

/** mulberry32 is a small seeded PRNG, so a sequence replays from its seed. */
function mulberry32(seed: number): () => number {
  let a = seed >>> 0;
  return () => {
    a = (a + 0x6d2b79f5) >>> 0;
    let t = a;
    t = Math.imul(t ^ (t >>> 15), t | 1);
    t ^= t + Math.imul(t ^ (t >>> 7), t | 61);
    return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
  };
}

// The full version set, newest first: registry-assigned versions, so many
// versions contain a shorter one, and a few releases.
const full: string[] = [
  '12.1.0',
  ...Array.from({ length: 130 }, (_, i) => `0.0.0-auto.${String(129 - i)}`),
  '2.1.0',
  '1.2.0',
];

function matches(text: string): string[] {
  return full.filter((v) => v.includes(text));
}

// Page sizes the fake registry serves, smaller than the client asks for so a
// filtered read pages too.
const basePage = 25;
const filteredPage = 30;

interface Pending {
  query: string;
  cursor: number;
  signal: AbortSignal | undefined;
  resolve: (r: Response) => void;
  reject: (e: unknown) => void;
}

let live: Pending[] = [];

function installRegistry(): void {
  live = [];
  vi.stubGlobal(
    'fetch',
    vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
      const url = new URL(String(input), 'http://registry');
      const signal = init?.signal ?? undefined;
      return new Promise<Response>((resolve, reject) => {
        const p: Pending = {
          query: url.searchParams.get('query') ?? '',
          cursor: Number(url.searchParams.get('cursor') ?? '0'),
          signal,
          resolve,
          reject,
        };
        live.push(p);
        signal?.addEventListener('abort', () => {
          live = live.filter((q) => q !== p);
          reject(new DOMException('aborted', 'AbortError'));
        });
      });
    }),
  );
}

function answer(p: Pending): Response {
  const all = matches(p.query);
  const size = p.query === '' ? basePage : filteredPage;
  const end = Math.min(p.cursor + size, all.length);
  return new Response(
    JSON.stringify({
      id: 'tools/auto-notes',
      layer: 'org',
      latest: full[0],
      version_count: all.length,
      versions: all.slice(p.cursor, end).map((version) => ({ version, ingested_at: '2026-12-01T00:00:00.000000Z' })),
      next_cursor: end < all.length ? String(end) : null,
    }),
    { status: 200, headers: { 'content-type': 'application/json' } },
  );
}

function Harness({ onView }: { onView: (v: string) => void }) {
  const trigger = useRef<HTMLButtonElement>(null);
  return <VersionPicker trigger={trigger} id="tools/auto-notes" layer="" current={full[0]} onView={onView} />;
}

async function flush(): Promise<void> {
  for (let i = 0; i < 6; i++) {
    await act(async () => {
      await Promise.resolve();
    });
  }
}

interface EnterRecord {
  text: string;
  /** chosen is the active row's version when the arrow keys chose it before
   * this Enter, which the Enter must open exactly, and null otherwise. */
  chosen: string | null;
}

/** allowed is what an Enter on text may open. */
function allowed(e: EnterRecord, failed: boolean): string[] {
  if (e.chosen !== null) {
    return [e.chosen];
  }
  if (e.text === '') {
    return ['', full[0]];
  }
  const out = full.includes(e.text) ? [e.text] : matches(e.text).length > 0 ? [matches(e.text)[0]] : [e.text];
  if (failed) {
    out.push(e.text);
  }
  return out;
}

async function runSequence(seed: number, steps: number): Promise<number> {
  const rand = mulberry32(seed);
  const pick = <T,>(xs: T[]): T => xs[Math.floor(rand() * xs.length)];
  const views: string[] = [];
  installRegistry();
  render(<Harness onView={(v) => views.push(v)} />);
  const actions: string[] = [];
  const badge = () => screen.getByRole('button', { name: /^Version / });
  const input = () => screen.queryByRole('combobox');
  let text = '';
  let target = pick(full);
  let arrows = false;
  let enters: EnterRecord[] = [];
  // failed holds the texts whose last read failed; reopening forgets them,
  // as the control does.
  let failed = new Set<string>();
  let seen = 0;
  const fail = (msg: string): Error => new Error(`seed ${String(seed)}: ${msg}\nactions: ${actions.join(' | ')}`);
  const open = async () => {
    fireEvent.click(badge());
    failed = new Set();
    text = '';
    arrows = false;
    enters = [];
    await flush();
  };
  const check = () => {
    // A navigation answers the latest Enter no edit or close withdrew.
    if (views.length > seen) {
      if (views.length > seen + 1) {
        throw fail(`one step opened ${String(views.length - seen)} versions`);
      }
      const opened = views[seen];
      seen = views.length;
      const e = enters.at(-1);
      if (e === undefined) {
        throw fail(`opened "${opened}" with no live Enter`);
      }
      const ok = allowed(e, failed.has(e.text));
      if (!ok.includes(opened)) {
        throw fail(`Enter on "${e.text}" opened "${opened}", want one of ${JSON.stringify(ok.slice(0, 4))}`);
      }
      enters = [];
      if (input() !== null) {
        throw fail('the popover stayed open after a navigation');
      }
    }
    // At most one search chain is live.
    const chained = new Set(live.filter((p) => p.signal !== undefined && p.query !== '').map((p) => p.query));
    if (chained.size > 1) {
      throw fail(`search chains live for ${JSON.stringify([...chained])}`);
    }
    // A complete read draws every match, in order.
    const dialog = document.querySelector('[data-read-state]');
    if (dialog?.getAttribute('data-read-state') === 'complete') {
      const drawn = [...document.querySelectorAll('[role="option"]')].map((o) =>
        (o.querySelector('.version-option-version')?.textContent ?? '').replace(/^v/, ''),
      );
      const want = matches(text);
      if (drawn.join(',') !== want.join(',')) {
        throw fail(`"${text}" reads as complete with ${String(drawn.length)} rows, the full set has ${String(want.length)}`);
      }
    }
  };
  await open();
  for (let step = 0; step < steps; step++) {
    const field = input();
    const r = rand();
    let action: string;
    if (field === null) {
      action = r < 0.7 ? 'reopen' : pick(['resolve', 'reject', 'delay']);
    } else if (r < 0.32) {
      action = 'type';
    } else if (r < 0.4) {
      action = 'backspace';
    } else if (r < 0.5) {
      action = 'enter';
    } else if (r < 0.55) {
      action = 'escape';
    } else if (r < 0.62) {
      action = pick(['down', 'up']);
    } else if (r < 0.82) {
      action = 'resolve';
    } else if (r < 0.88) {
      action = 'reject';
    } else {
      action = 'delay';
    }
    switch (action) {
      case 'reopen':
        await open();
        break;
      case 'type': {
        const next = text.length < target.length && target.startsWith(text) && rand() < 0.85 ? target[text.length] : pick(['0', '1', '9', '.', '-']);
        text += next;
        if (text === target || !target.startsWith(text)) {
          target = pick(full);
        }
        fireEvent.change(field as HTMLElement, { target: { value: text } });
        enters = [];
        arrows = false;
        break;
      }
      case 'backspace':
        text = text.slice(0, -1);
        fireEvent.change(field as HTMLElement, { target: { value: text } });
        enters = [];
        arrows = false;
        break;
      case 'enter': {
        const active = document.querySelector('[role="option"][aria-selected="true"]');
        const chosen = arrows && active !== null ? (active.querySelector('.version-option-version')?.textContent ?? '').replace(/^v/, '') : null;
        enters.push({ text, chosen });
        fireEvent.keyDown(field as HTMLElement, { key: 'Enter' });
        break;
      }
      case 'escape':
        fireEvent.keyDown(field as HTMLElement, { key: 'Escape' });
        enters = [];
        break;
      case 'down':
      case 'up':
        // An arrow key over a drawn row chooses that row by hand, which
        // withdraws a waiting Enter; over an empty list it does nothing.
        if (document.querySelectorAll('[role="option"]').length > 0) {
          arrows = true;
          enters = [];
        }
        fireEvent.keyDown(field as HTMLElement, { key: action === 'down' ? 'ArrowDown' : 'ArrowUp' });
        break;
      case 'resolve':
      case 'reject': {
        if (live.length === 0) {
          break;
        }
        const p = pick(live);
        live = live.filter((q) => q !== p);
        if (action === 'resolve') {
          failed.delete(p.query);
          p.resolve(answer(p));
        } else {
          failed.add(p.query);
          p.reject(new TypeError('Failed to fetch'));
        }
        break;
      }
      default:
        act(() => {
          vi.advanceTimersByTime(filterDelay + 50);
        });
    }
    actions.push(action === 'type' || action === 'backspace' ? `${action}→"${text}"` : action);
    await flush();

    check();
  }
  // Liveness: every read answers and every timer fires, and then the last
  // Enter nobody withdrew has navigated.
  for (let round = 0; round < 40 && (live.length > 0 || round < 2); round++) {
    for (const p of live.splice(0)) {
      failed.delete(p.query);
      p.resolve(answer(p));
    }
    act(() => {
      vi.advanceTimersByTime(filterDelay + 50);
    });
    await flush();
    check();
  }
  if (enters.length > 0) {
    throw fail(`the Enter on "${enters[enters.length - 1].text}" never navigated after every read answered`);
  }
  cleanup();
  return seen;
}

afterEach(() => {
  cleanup();
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

describe('the version combobox under random sequences', () => {
  it('keeps its invariants over seeded sequences', async () => {
    vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout'] });
    Element.prototype.scrollIntoView = () => undefined;
    const sequences = 300;
    let navigations = 0;
    for (let seed = 1; seed <= sequences; seed++) {
      navigations += await runSequence(seed, 30);
    }
    // The sequences reach the navigation check often enough to mean something.
    expect(navigations).toBeGreaterThan(sequences / 3);
  }, 240_000);
});
