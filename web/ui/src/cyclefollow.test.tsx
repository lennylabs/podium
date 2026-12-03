// The follow of an ingest cycle an update requested. The cases drive the hook
// alone under fake timers, against a layer list where every read is one the
// follow made, so each case counts the follow's own reads exactly: the bound
// of eight, the end on a moved cycle, the end with the surface, and the
// replacement of an earlier follow of the same layer.
//
// Spec: §13.10 (Layer panel), §4.7.11 (Re-evaluation)

import { act, cleanup, render } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import type { CycleWatch } from './surfaces/cyclefollow';
import { cycleFollow, useCycleFollow } from './surfaces/cyclefollow';

/** nextTask runs a callback on the real event loop's next task. Only the
 * timers are faked, and Node's setImmediate is not one of them, so a response
 * body read on the event loop still completes between two clock steps. */
const nextTask = (globalThis as unknown as { setImmediate: (task: (value: unknown) => void) => unknown }).setImmediate;

/** The times are fixed once, so a read the stub answers twice answers the
 * same times twice. */
const before = '2026-12-01T09:00:00Z';
const after = '2026-12-01T09:00:05Z';

let reads = 0;
let movesOnRead = Infinity;

function stubList(): void {
  vi.stubGlobal(
    'fetch',
    vi.fn((input: RequestInfo | URL) => {
      if (String(input) !== '/v1/layers') {
        return Promise.resolve(new Response('{}', { status: 404 }));
      }
      reads += 1;
      const at = reads >= movesOnRead ? after : before;
      const body = { layers: [{ id: 'acme-platform', order: 1, last_ingested_at: at, attestation_checked_at: at }] };
      return Promise.resolve(
        new Response(JSON.stringify(body), { status: 200, headers: { 'content-type': 'application/json' } }),
      );
    }),
  );
}

const watch: CycleWatch = { id: 'acme-platform', checkedAt: before, ingestedAt: before };

/** mount renders a surface that holds the hook and hands back its start. */
function mount(settle: () => void): { start: (w: CycleWatch) => void; unmount: () => void } {
  const held: { start: (w: CycleWatch) => void } = { start: () => undefined };
  function Probe() {
    held.start = useCycleFollow(settle);
    return null;
  }
  const { unmount } = render(<Probe />);
  return { start: (w) => held.start(w), unmount };
}

/** tick moves the clock by one interval and lets the read it fired answer.
 * Only the timers are fake, so the response body is read on the real event
 * loop between the clock move and the check. */
async function tick(ms = cycleFollow.intervalMs): Promise<void> {
  await act(async () => {
    vi.advanceTimersByTime(ms);
    for (let i = 0; i < 20; i++) {
      await new Promise((resolve) => {
        nextTask(resolve);
      });
    }
  });
}

/** ticks moves the clock through `n` intervals, one at a time, so a read the
 * follow chains after an answer is fired by the next interval. */
async function ticks(n: number): Promise<void> {
  for (let i = 0; i < n; i++) {
    await tick();
  }
}

beforeEach(() => {
  reads = 0;
  movesOnRead = Infinity;
  vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout'] });
  stubList();
});

afterEach(() => {
  cleanup();
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

describe('the cycle follow', () => {
  it('reads the list exactly eight times when the cycle never moves, and then settles once', async () => {
    const settle = vi.fn();
    const { start } = mount(settle);
    act(() => {
      start(watch);
    });
    expect(reads).toBe(0);
    for (let read = 1; read <= cycleFollow.reads; read++) {
      await tick();
      expect(reads).toBe(read);
    }
    expect(cycleFollow.reads).toBe(8);
    expect(settle).toHaveBeenCalledTimes(1);
    // No read follows the eighth, however far the clock moves.
    await ticks(20);
    expect(reads).toBe(cycleFollow.reads);
    expect(settle).toHaveBeenCalledTimes(1);
  });

  it('ends on the first read that sees the times move', async () => {
    movesOnRead = 3;
    const settle = vi.fn();
    const { start } = mount(settle);
    act(() => {
      start(watch);
    });
    await tick();
    await tick();
    expect(settle).not.toHaveBeenCalled();
    await tick();
    expect(reads).toBe(3);
    expect(settle).toHaveBeenCalledTimes(1);
    await ticks(20);
    expect(reads).toBe(3);
  });

  it('ends with the surface, and settles nothing after it', async () => {
    const settle = vi.fn();
    const { start, unmount } = mount(settle);
    act(() => {
      start(watch);
    });
    await tick();
    expect(reads).toBe(1);
    unmount();
    await ticks(20);
    expect(reads).toBe(1);
    expect(settle).not.toHaveBeenCalled();
  });

  // A second update of the same layer replaces the follow of the first, so
  // the list is read once per interval rather than once per update.
  it('replaces an earlier follow of the same layer', async () => {
    const settle = vi.fn();
    const { start } = mount(settle);
    act(() => {
      start(watch);
    });
    await tick();
    expect(reads).toBe(1);
    act(() => {
      start(watch);
    });
    await tick();
    expect(reads).toBe(2);
    await tick();
    expect(reads).toBe(3);
    await ticks(20);
    // One read for the first follow before it was replaced, and the second
    // follow's own bound.
    expect(reads).toBe(1 + cycleFollow.reads);
    expect(settle).toHaveBeenCalledTimes(1);
  });

  it('runs the follows of two layers side by side', async () => {
    const settle = vi.fn();
    const { start } = mount(settle);
    act(() => {
      start(watch);
      start({ ...watch, id: 'acme-shared' });
    });
    await tick();
    expect(reads).toBe(2);
  });
});
