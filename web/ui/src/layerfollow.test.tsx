// The layer panel after an update that requests an ingest cycle. The registry
// answers the update before the cycle ends, so the cases drive the panel
// through the edit dialog against a registry whose layer list moves the
// layer's times only some reads after the update, and assert that the row
// states the result of the cycle without a reload of the page, that the
// follow is bounded, and that it ends with the panel.
//
// Spec: §13.10 (Layer panel), §4.7.11 (Re-evaluation)

import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { App } from './App';
import type { LayerRecord } from './api';
import { invalidateDomainReads } from './api';
import { cycleFollow } from './surfaces/cyclefollow';

import './index.css';

const hoursAgo = (hours: number) => new Date(Date.now() - hours * 3600000).toISOString();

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
    last_ingested_at: hoursAgo(3),
    attestation_checked_at: hoursAgo(3),
    ...overrides,
  };
}

interface Registry {
  /** listReads counts the layer list reads made after the update. */
  listReads: () => number;
}

/** stubRegistry answers the posture read as an admin's, the layer list with
 * the layer before the cycle until `movesAfter` list reads have followed the
 * update, and with the layer after the cycle from then on. A `movesAfter`
 * of Infinity is a cycle that never ends. */
function stubRegistry(movesAfter: number): Registry {
  let updated = false;
  let readsSinceUpdate = 0;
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
        updated = true;
        body = { layer: platform({ trust_mode: 'require' }) };
        status = 200;
      } else if (url === '/v1/layers' && method === 'GET') {
        if (updated) {
          readsSinceUpdate += 1;
        }
        const moved = updated && readsSinceUpdate > movesAfter;
        body = {
          layers: [
            moved
              ? platform({ trust_mode: 'require', last_ingested_at: hoursAgo(0), attestation_checked_at: hoursAgo(0) })
              : platform({ trust_mode: updated ? 'require' : 'warn' }),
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
  return { listReads: () => readsSinceUpdate };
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
 * closes the outcome with Done. */
async function saveRequire(): Promise<void> {
  render(<App />);
  await screen.findByText('acme-platform', { selector: '.layer-name' });
  fireEvent.click(screen.getByRole('button', { name: 'More actions for acme-platform' }));
  fireEvent.click(screen.getByRole('menuitem', { name: 'Edit' }));
  const section = await screen.findByTestId('trust-section');
  fireEvent.click(within(section).getByRole('radio', { name: 'require' }));
  fireEvent.click(screen.getByRole('button', { name: 'Save and reingest' }));
  await screen.findByText('Layer acme-platform is updated. An ingest cycle under the new trust policy is requested.');
  fireEvent.click(screen.getByRole('button', { name: 'Done' }));
}

const savedInterval = cycleFollow.intervalMs;

beforeEach(() => {
  invalidateDomainReads();
  Element.prototype.scrollIntoView = () => undefined;
  window.location.hash = '#/layers';
  // The follow's interval is shortened so the cases run in well under a
  // second; the bound on the number of reads is the shipped one.
  cycleFollow.intervalMs = 20;
});

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  cycleFollow.intervalMs = savedInterval;
  window.location.hash = '#/';
});

describe('the layer panel after Save and reingest', () => {
  it('states the result of the requested cycle once the registry records it, without a reload', async () => {
    const registry = stubRegistry(3);
    await saveRequire();
    await waitFor(() => {
      expect(lastIngest()).toContain('0m ago');
    });
    // The row reached the cycle's times through the follow, and the follow
    // ended when they moved: once the re-read that ended it has answered, no
    // further read is made.
    await new Promise((resolve) => setTimeout(resolve, cycleFollow.intervalMs * 2));
    const reads = registry.listReads();
    await new Promise((resolve) => setTimeout(resolve, cycleFollow.intervalMs * 5));
    expect(registry.listReads()).toBe(reads);
  });

  it('ends a follow whose cycle never records within the bound', async () => {
    const registry = stubRegistry(Infinity);
    await saveRequire();
    await waitFor(
      () => {
        expect(registry.listReads()).toBeGreaterThanOrEqual(cycleFollow.reads);
      },
      // The reads are 20ms apart, and a loaded runner can stretch each round
      // trip, so the wait is generous; a follow that never ended would still
      // fail the count after it.
      { timeout: 12000 },
    );
    const reads = registry.listReads();
    await new Promise((resolve) => setTimeout(resolve, cycleFollow.intervalMs * 6));
    // The bounded reads, the panel's re-read on the update, its re-read on
    // Done, and the re-read that ends the follow, and nothing after.
    expect(registry.listReads()).toBe(reads);
    expect(reads).toBeLessThanOrEqual(cycleFollow.reads + 4);
    expect(lastIngest()).toContain('3h ago');
  });

  it('ends the follow with the panel', async () => {
    const registry = stubRegistry(Infinity);
    await saveRequire();
    cleanup();
    const reads = registry.listReads();
    await new Promise((resolve) => setTimeout(resolve, cycleFollow.intervalMs * 6));
    expect(registry.listReads()).toBe(reads);
  });
});
