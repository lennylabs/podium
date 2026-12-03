// The layer panel after an update that requests an ingest cycle. The registry
// answers the update before the cycle ends, so the cases drive the panel
// through the edit dialog against a registry whose layer list moves the
// layer's times only after the follow has read it a set number of times, and
// assert that the row states the result of the cycle without a reload of the
// page, that the follow is bounded, and that it ends with the panel.
//
// The clock is fake from the save onwards, so every read the follow makes is
// fired by a step of the clock the case takes, and the reads the panel and the
// shell make around the save and the Done press happen between those steps.
// A step therefore adds exactly the follow's own read.
//
// Spec: §13.10 (Layer panel), §4.7.11 (Re-evaluation)

import { act, cleanup, fireEvent, render, screen, within } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { App } from './App';
import type { LayerRecord } from './api';
import { invalidateDomainReads } from './api';
import { cycleFollow } from './surfaces/cyclefollow';

import './index.css';

/** nextTask runs a callback on the real event loop's next task. Only the
 * timers are faked, and Node's setImmediate is not one of them, so a response
 * body read on the event loop still completes between two clock steps. */
const nextTask = (globalThis as unknown as { setImmediate: (task: (value: unknown) => void) => unknown }).setImmediate;

/** The times are fixed once for the file, so a record the stub builds twice
 * carries the same times twice and only a moved cycle changes them. */
const now = Date.now();
const threeHoursAgo = new Date(now - 3 * 3600000).toISOString();
const justNow = new Date(now - 1000).toISOString();

/** platform is an admin-defined local layer under warn, last ingested and
 * checked three hours ago unless the case says otherwise. */
function platform(overrides: Partial<LayerRecord> = {}): LayerRecord {
  return {
    id: 'acme-platform',
    source_type: 'local',
    local_path: '/srv/layers/acme-platform',
    order: 1,
    public: true,
    trust_mode: 'warn',
    trust_requirements: [{ signers: [{ issuer: 'https://accounts.acme.com', identity: 'release@acme.com' }] }],
    trust_require_types: [],
    last_ingested_at: threeHoursAgo,
    attestation_checked_at: threeHoursAgo,
    ...overrides,
  };
}

/** registry is the stubbed registry's state. `reads` counts every layer list
 * read, and the list answers the moved times once `reads` passes
 * `movesAfter`, which a case sets when the save has settled. */
const registry = { reads: 0, movesAfter: Infinity, updated: false };

function stubRegistry(): void {
  vi.stubGlobal(
    'fetch',
    vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      const method = init?.method ?? 'GET';
      const path = url.split('?')[0];
      let body: unknown = { code: 'registry.not_found', message: 'no stub' };
      let status = 404;
      if (path === '/v1/ui/session') {
        body = {
          identity_provider_configured: true,
          public_mode: false,
          browser_auth: { enabled: false },
          subject: 'alice@acme.com',
          layer_capabilities: { manage_any_layer: true },
        };
        status = 200;
      } else if (path === '/v1/layers/update' && method === 'PUT') {
        registry.updated = true;
        body = { layer: platform({ trust_mode: 'require' }) };
        status = 200;
      } else if (url === '/v1/layers' && method === 'GET') {
        registry.reads += 1;
        const moved = registry.reads > registry.movesAfter;
        body = {
          layers: [
            moved
              ? platform({ trust_mode: 'require', last_ingested_at: justNow, attestation_checked_at: justNow })
              : platform({ trust_mode: registry.updated ? 'require' : 'warn' }),
          ],
        };
        status = 200;
      } else if (url === '/v1/layers?deleted=true') {
        body = { layers: [] };
        status = 200;
      }
      return Promise.resolve(
        new Response(JSON.stringify(body), { status, headers: { 'content-type': 'application/json' } }),
      );
    }),
  );
}

/** settle lets every answered read commit. Only the timers are fake, so the
 * stub's responses are read on the real event loop. */
async function settle(): Promise<void> {
  await act(async () => {
    for (let i = 0; i < 30; i++) {
      await new Promise((resolve) => {
        nextTask(resolve);
      });
    }
  });
}

/** step moves the clock by one follow interval and lets the read it fired
 * answer, and returns how many layer list reads the step added. */
async function step(): Promise<number> {
  const before = registry.reads;
  await act(async () => {
    vi.advanceTimersByTime(cycleFollow.intervalMs);
  });
  await settle();
  return registry.reads - before;
}

/** row is the table row of the layer. */
function row(): HTMLElement {
  return screen.getByText('acme-platform', { selector: '.layer-name' }).closest('tr') as HTMLElement;
}

/** lastIngest is the text of the row's Last ingest cell. */
function lastIngest(): string {
  return row().querySelectorAll(':scope > td')[5]?.textContent ?? '';
}

/** saveRequire opens the edit dialog, sets the mode require, saves, and
 * closes the outcome with Done. The clock is fake from before the save, so
 * the follow the save starts fires no read until a case steps the clock. */
async function saveRequire(): Promise<void> {
  render(<App />);
  await screen.findByText('acme-platform', { selector: '.layer-name' });
  fireEvent.click(screen.getByRole('button', { name: 'More actions for acme-platform' }));
  fireEvent.click(screen.getByRole('menuitem', { name: 'Edit' }));
  const section = await screen.findByTestId('trust-section');
  vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout'] });
  fireEvent.click(within(section).getByRole('radio', { name: 'require' }));
  fireEvent.click(screen.getByRole('button', { name: 'Save and reingest' }));
  await settle();
  expect(
    screen.getByText('Layer acme-platform is updated. An ingest cycle under the new trust policy is requested.'),
  ).toBeTruthy();
  fireEvent.click(screen.getByRole('button', { name: 'Done' }));
  await settle();
}

beforeEach(() => {
  invalidateDomainReads();
  Element.prototype.scrollIntoView = () => undefined;
  window.location.hash = '#/layers';
  registry.reads = 0;
  registry.movesAfter = Infinity;
  registry.updated = false;
  stubRegistry();
});

afterEach(() => {
  cleanup();
  vi.useRealTimers();
  vi.unstubAllGlobals();
  window.location.hash = '#/';
});

describe('the layer panel after Save and reingest', () => {
  // The cycle records on the follow's third read, so the row reaches it only
  // by polling: one delayed re-read sees the times of the cycle before.
  it('states the result of the requested cycle once the registry records it, polling for it', async () => {
    await saveRequire();
    registry.movesAfter = registry.reads + 2;
    expect(lastIngest()).toContain('3h ago');
    expect(await step()).toBe(1);
    expect(lastIngest()).toContain('3h ago');
    expect(await step()).toBe(1);
    expect(lastIngest()).toContain('3h ago');
    // The third read sees the moved times, and the re-read that ends the
    // follow draws them, without a reload of the page.
    expect(await step()).toBeGreaterThanOrEqual(1);
    expect(lastIngest()).toContain('0m ago');
    // The follow ended there.
    for (let i = 0; i < 20; i++) {
      expect(await step()).toBe(0);
    }
  });

  it('reads the list exactly eight times for a cycle that never records, and no more', async () => {
    await saveRequire();
    const added: number[] = [];
    for (let i = 0; i < cycleFollow.reads + 12; i++) {
      added.push(await step());
    }
    // Each of the first seven steps adds the follow's read alone. The eighth
    // adds the follow's last read and the re-read that ends it, and no step
    // after it reads anything.
    expect(added.slice(0, cycleFollow.reads - 1)).toEqual(Array(cycleFollow.reads - 1).fill(1));
    expect(added[cycleFollow.reads - 1]).toBeGreaterThanOrEqual(1);
    expect(added.slice(cycleFollow.reads)).toEqual(Array(12).fill(0));
    expect(lastIngest()).toContain('3h ago');
  });

  it('ends the follow with the panel', async () => {
    await saveRequire();
    // The follow is running: a step of the clock reads the list.
    expect(await step()).toBe(1);
    cleanup();
    for (let i = 0; i < 20; i++) {
      expect(await step()).toBe(0);
    }
  });
});
