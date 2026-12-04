// The artifact viewer's version combobox and the similarity note on an older
// version. The cases drive the shell through the UI's own API calls against a
// stubbed registry and assert the requests the page sends as well as what it
// draws.
//
// Spec: §13.10 (Artifact viewer, Similarity), §7.3.6 (Version list)

import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { App } from './App';
import { invalidateDomainReads } from './api';
import { artifactHref } from './route';
import type { SessionPosture } from './session';

import './index.css';

interface Stub {
  status?: number;
  body?: unknown;
  /** hangs never answers, which is a read still in flight. */
  hangs?: boolean;
  /** delay answers after this many milliseconds, and an aborted request
   * rejects as the browser rejects it. */
  delay?: number;
}

const requests: string[] = [];
/** signals holds the abort signal each request carried, by URL. */
const signals = new Map<string, AbortSignal | undefined>();

/** stubRegistry installs the registry the page reads. A whole URL takes
 * precedence over its path. A path with no stub answers 404. */
function stubRegistry(stubs: Record<string, Stub>): void {
  vi.stubGlobal(
    'fetch',
    vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      requests.push(url);
      signals.set(url, init?.signal ?? undefined);
      const stub = stubs[url] ??
        stubs[url.split('?')[0]] ?? { status: 404, body: { code: 'registry.not_found', message: 'no stub' } };
      if (stub.hangs === true) {
        return new Promise<Response>(() => undefined);
      }
      const answer = () =>
        new Response(JSON.stringify(stub.body ?? {}), {
          status: stub.status ?? 200,
          headers: { 'content-type': 'application/json' },
        });
      if (stub.delay !== undefined) {
        const signal = init?.signal ?? undefined;
        return new Promise<Response>((resolve, reject) => {
          const timer = setTimeout(() => {
            resolve(answer());
          }, stub.delay);
          signal?.addEventListener('abort', () => {
            clearTimeout(timer);
            reject(new DOMException('aborted', 'AbortError'));
          });
        });
      }
      return Promise.resolve(answer());
    }),
  );
}

const posture: SessionPosture = {
  identity_provider_configured: true,
  public_mode: false,
  browser_auth: { enabled: false },
  layer_capabilities: { manage_any_layer: false },
};

const id = 'finance/ap/pay-invoice';

function loadURL(version = '', layer = ''): string {
  const params = new URLSearchParams({ id });
  if (version !== '') params.set('version', version);
  if (layer !== '') params.set('layer', layer);
  return `/v1/load_artifact?${params.toString()}`;
}

/** versionsURL is the version list URL the page sends, in the parameter
 * order the client writes. A read of typed text asks for pages of 200. */
function versionsURL(params: { layer?: string; query?: string; cursor?: string } = {}): string {
  const search = new URLSearchParams({ id });
  if (params.layer !== undefined) search.set('layer', params.layer);
  if (params.query !== undefined) search.set('query', params.query);
  if (params.cursor !== undefined) search.set('cursor', params.cursor);
  if (params.query !== undefined) search.set('limit', '200');
  return `/v1/artifact_versions?${search.toString()}`;
}

/** autoPage is a page of registry-assigned versions, newest first. */
function autoPage(ns: number[], cursor: string | null, count = ns.length): Record<string, unknown> {
  return {
    id,
    layer: 'org-defaults',
    latest: `0.0.0-auto.${String(ns[0])}`,
    version_count: count,
    versions: ns.map((n) => ({ version: `0.0.0-auto.${String(n)}`, ingested_at: ago(1) })),
    next_cursor: cursor,
  };
}

/** settle waits out the filter delay and the reads it issues. */
async function settle(): Promise<void> {
  await new Promise((resolve) => setTimeout(resolve, 350));
}

function copyOf(layer: string, version: string): Record<string, unknown> {
  return {
    id,
    type: 'skill',
    version,
    content_hash: `sha256:${version}`,
    layer,
    manifest_body: `# Pay invoice from ${layer} at ${version}\n`,
    frontmatter: '---\nname: pay-invoice\ndescription: Pay an approved vendor invoice.\n---\n',
  };
}

const day = 86_400_000;

function ago(days: number): string {
  return new Date(Date.now() - days * day).toISOString();
}

/** firstPage is the first page of org-defaults' copy: four versions in all,
 * of which the page holds three. 2.0.0 is deprecated, so latest is 1.2.0. */
function firstPage(): Record<string, unknown> {
  return {
    id,
    layer: 'org-defaults',
    latest: '1.2.0',
    version_count: 4,
    versions: [
      { version: '2.0.0', ingested_at: ago(1), deprecated: true },
      { version: '1.2.0', ingested_at: ago(2), attestation_outcome: { outcome: 'verified' } },
      {
        version: '1.0.1',
        ingested_at: ago(9),
        attestation_outcome: { outcome: 'failed', failure: { code: 'ingest.attestation_missing', scope: 'artifact' } },
      },
    ],
    next_cursor: 'c1',
  };
}

const secondPage = {
  id,
  layer: 'org-defaults',
  latest: '1.2.0',
  version_count: 4,
  versions: [{ version: '1.0.0', ingested_at: ago(60) }],
  next_cursor: null,
};

const overlapEmpty: Stub = {
  body: { semantic_overlap: { state: 'off' }, diagnostics: [], counts: { error: 0, warning: 0, info: 0 } },
};

function shellStubs(): Record<string, Stub> {
  return {
    '/v1/ui/session': { body: posture },
    '/v1/dependents': { body: { edges: [] } },
    '/v1/layers': { body: { layers: [] } },
    '/v1/overlap': overlapEmpty,
    '/v1/usage': { status: 500, body: { code: 'registry.unavailable', message: 'down' } },
  };
}

async function openViewer(href: string, stubs: Record<string, Stub>): Promise<HTMLElement> {
  stubRegistry({ ...shellStubs(), ...stubs });
  window.location.hash = href;
  render(<App />);
  return screen.findByLabelText('Artifact viewer');
}

function versionReads(): string[] {
  return requests.filter((url) => url.startsWith('/v1/artifact_versions'));
}

function badge(): HTMLElement {
  return screen.getByRole('button', { name: /^Version / });
}

function combobox(): HTMLElement {
  return screen.getByRole('combobox', { name: 'Version' });
}

function options(): HTMLElement[] {
  return screen.queryAllByRole('option');
}

beforeEach(() => {
  invalidateDomainReads();
  requests.length = 0;
  signals.clear();
  Element.prototype.scrollIntoView = () => undefined;
  // jsdom implements no window scrolling, which a navigation to another
  // version asks for.
  window.scrollTo = () => undefined;
  window.location.hash = '#/';
});

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

describe('the version combobox', () => {
  // Spec: §13.10 (Artifact viewer), §7.3.6 — the list is read when the
  // control is first opened, without a layer on an address that names none,
  // newest first in the order of the read, and each row states the version,
  // the latest and deprecated tags, the outcome mark, and the ingest time.
  it('lists the serving copy when first opened and states each row', async () => {
    await openViewer(artifactHref(id), {
      [loadURL()]: { body: copyOf('org-defaults', '1.2.0') },
      [versionsURL()]: { body: firstPage() },
    });
    await screen.findByText('Pay invoice from org-defaults at 1.2.0');
    expect(versionReads()).toEqual([]);
    fireEvent.click(badge());
    await waitFor(() => {
      expect(options()).toHaveLength(3);
    });
    expect(versionReads()).toEqual([versionsURL()]);
    const [deprecated, latest, failed] = options();
    expect(options().map((o) => o.querySelector('.version-option-version')?.textContent)).toEqual([
      'v2.0.0',
      'v1.2.0',
      'v1.0.1',
    ]);
    expect(within(latest).getByText('latest')).toBeTruthy();
    expect(within(deprecated).getByText('deprecated')).toBeTruthy();
    expect(within(deprecated).queryByText('latest')).toBeNull();
    expect(latest.getAttribute('aria-label')).toBe('v1.2.0, latest, shown on this page, Verified at ingest, ingested 2d ago');
    expect(failed.getAttribute('aria-label')).toBe('v1.0.1, Attestation failed, ingested 9d ago');
    expect(deprecated.getAttribute('aria-label')).toBe('v2.0.0, deprecated, ingested 1d ago');
    // The marks take the search results' icon and word and no focus stop.
    expect(within(failed).getByTestId('option-outcome').textContent).toBe('Failed');
    expect(within(latest).getByTestId('option-outcome').querySelector('svg')).not.toBeNull();
    expect(within(deprecated).queryByTestId('option-outcome')).toBeNull();
    expect(screen.getByRole('listbox').querySelectorAll('button, a, [tabindex]')).toHaveLength(0);
    expect(screen.getByTestId('version-count').textContent).toBe('4 versions');
    // A second opening shows what was read rather than reading it again.
    fireEvent.keyDown(combobox(), { key: 'Escape' });
    fireEvent.click(badge());
    expect(options()).toHaveLength(3);
    expect(versionReads()).toEqual([versionsURL()]);
  });

  // Spec: §13.10 (Artifact viewer) — the version on screen carries a mark
  // that differs from the emphasis of the active row, and the arrow keys move
  // the active row while the mark stays.
  it('marks the version on screen apart from the active row', async () => {
    await openViewer(artifactHref(id), {
      [loadURL()]: { body: copyOf('org-defaults', '1.2.0') },
      [versionsURL()]: { body: firstPage() },
    });
    await screen.findByText('Pay invoice from org-defaults at 1.2.0');
    fireEvent.click(badge());
    await waitFor(() => {
      expect(options()).toHaveLength(3);
    });
    const [first, current] = options();
    expect(first.getAttribute('aria-selected')).toBe('true');
    expect(first.className).toContain('version-option-active');
    expect(first.className).not.toContain('version-option-current');
    expect(current.getAttribute('aria-selected')).toBe('false');
    expect(current.className).toContain('version-option-current');
    expect(current.className).not.toContain('version-option-active');
    expect(current.querySelector('.version-option-mark')?.textContent).toBe('✓');
    expect(first.querySelector('.version-option-mark')?.textContent).toBe('');
    expect(combobox().getAttribute('aria-activedescendant')).toBe(first.id);
    fireEvent.keyDown(combobox(), { key: 'ArrowDown' });
    expect(options()[1].getAttribute('aria-selected')).toBe('true');
    expect(combobox().getAttribute('aria-activedescendant')).toBe(options()[1].id);
    fireEvent.keyDown(combobox(), { key: 'ArrowUp' });
    fireEvent.keyDown(combobox(), { key: 'ArrowUp' });
    expect(options()[0].getAttribute('aria-selected')).toBe('true');
  });

  // Spec: §13.10 (Artifact viewer) — on an address that names a layer the
  // list is read with that layer, and Enter opens the active row's version
  // in that layer with the open tab kept.
  it('reads the copy of the address layer and opens a row in that layer and tab', async () => {
    const layered = versionsURL({ layer: 'team-finance' });
    await openViewer(artifactHref(id, { layer: 'team-finance', tab: 'frontmatter' }), {
      [loadURL('', 'team-finance')]: { body: copyOf('team-finance', '1.2.0') },
      [loadURL()]: { body: copyOf('org-defaults', '3.0.0') },
      [layered]: { body: { ...firstPage(), layer: 'team-finance' } },
    });
    await screen.findByText('description');
    fireEvent.click(badge());
    await waitFor(() => {
      expect(options()).toHaveLength(3);
    });
    expect(versionReads()).toEqual([layered]);
    fireEvent.keyDown(combobox(), { key: 'ArrowDown' });
    fireEvent.keyDown(combobox(), { key: 'ArrowDown' });
    const commit = fireEvent.keyDown(combobox(), { key: 'Enter' });
    expect(commit).toBe(false);
    expect(window.location.hash).toBe(artifactHref(id, { layer: 'team-finance', version: '1.0.1', tab: 'frontmatter' }));
    expect(screen.queryByRole('combobox')).toBeNull();
  });

  // Spec: §13.10 (Artifact viewer), §7.3.6 — typing reads the list with the
  // text in query, makes the first matching row the active row, emphasizes
  // the match, and states the matches beside the total.
  it('filters the list through query and emphasizes the match', async () => {
    await openViewer(artifactHref(id), {
      [loadURL()]: { body: copyOf('org-defaults', '1.2.0') },
      [versionsURL()]: { body: firstPage() },
      [versionsURL({ query: '1.0' })]: {
        body: {
          id,
          layer: 'org-defaults',
          latest: '1.2.0',
          version_count: 2,
          versions: [secondPage.versions[0], { version: '1.0.1', ingested_at: ago(9) }],
          next_cursor: null,
        },
      },
    });
    await screen.findByText('Pay invoice from org-defaults at 1.2.0');
    fireEvent.click(badge());
    await waitFor(() => {
      expect(options()).toHaveLength(3);
    });
    fireEvent.keyDown(combobox(), { key: 'ArrowDown' });
    fireEvent.change(combobox(), { target: { value: ' 1.0' } });
    await waitFor(() => {
      expect(screen.getByTestId('version-count').textContent).toBe('2 of 4 versions match');
    });
    expect(versionReads()).toContain(versionsURL({ query: '1.0' }));
    const rows = options();
    expect(rows.map((o) => o.querySelector('.version-option-version')?.textContent)).toEqual(['v1.0.0', 'v1.0.1']);
    expect(rows[0].getAttribute('aria-selected')).toBe('true');
    expect([...rows[1].querySelectorAll('strong')].map((m) => m.textContent)).toEqual(['1.0']);
    expect(rows[1].querySelector('.version-option-version')?.innerHTML).toBe(
      'v<strong class="version-option-match">1.0</strong>.1',
    );
    fireEvent.keyDown(combobox(), { key: 'Enter' });
    expect(window.location.hash).toBe(artifactHref(id, { version: '1.0.0' }));
  });

  // Spec: §13.10 (Artifact viewer) — the list reads the next page with the
  // response's cursor when the reader scrolls to its end, and when the arrow
  // keys reach the last row it holds.
  it('reads the next page at the end of the list', async () => {
    await openViewer(artifactHref(id), {
      [loadURL()]: { body: copyOf('org-defaults', '1.2.0') },
      [versionsURL()]: { body: firstPage() },
      [versionsURL({ cursor: 'c1' })]: { body: secondPage },
    });
    await screen.findByText('Pay invoice from org-defaults at 1.2.0');
    fireEvent.click(badge());
    await waitFor(() => {
      expect(options()).toHaveLength(3);
    });
    const list = screen.getByRole('listbox');
    Object.defineProperty(list, 'scrollHeight', { configurable: true, value: 300 });
    Object.defineProperty(list, 'clientHeight', { configurable: true, value: 272 });
    list.scrollTop = 0;
    fireEvent.scroll(list);
    expect(versionReads()).toEqual([versionsURL()]);
    list.scrollTop = 28;
    fireEvent.scroll(list);
    await waitFor(() => {
      expect(options()).toHaveLength(4);
    });
    expect(versionReads()).toEqual([versionsURL(), versionsURL({ cursor: 'c1' })]);
    // The last page carries no cursor, so the end reads nothing more.
    fireEvent.scroll(list);
    expect(versionReads()).toHaveLength(2);
  });

  it('reads the next page when the arrow keys reach the last row', async () => {
    await openViewer(artifactHref(id), {
      [loadURL()]: { body: copyOf('org-defaults', '1.2.0') },
      [versionsURL()]: { body: firstPage() },
      [versionsURL({ cursor: 'c1' })]: { body: secondPage },
    });
    await screen.findByText('Pay invoice from org-defaults at 1.2.0');
    fireEvent.click(badge());
    await waitFor(() => {
      expect(options()).toHaveLength(3);
    });
    fireEvent.keyDown(combobox(), { key: 'ArrowDown' });
    expect(versionReads()).toHaveLength(1);
    fireEvent.keyDown(combobox(), { key: 'ArrowDown' });
    await waitFor(() => {
      expect(options()).toHaveLength(4);
    });
    fireEvent.keyDown(combobox(), { key: 'ArrowDown' });
    expect(options()[3].getAttribute('aria-selected')).toBe('true');
  });

  // Spec: §13.10 (Artifact viewer) — where no version matches, the list says
  // so and Enter opens the typed text as a version; Escape closes the list
  // and returns the focus to the control.
  it('opens the typed text where no version matches, and Escape returns focus', async () => {
    await openViewer(artifactHref(id), {
      [loadURL()]: { body: copyOf('org-defaults', '1.2.0') },
      [versionsURL()]: { body: firstPage() },
      [versionsURL({ query: '9.9.9' })]: {
        body: { id, layer: 'org-defaults', latest: '1.2.0', version_count: 0, versions: [], next_cursor: null },
      },
    });
    await screen.findByText('Pay invoice from org-defaults at 1.2.0');
    fireEvent.click(badge());
    fireEvent.change(combobox(), { target: { value: '9.9.9' } });
    const empty = await screen.findByTestId('version-list-empty');
    expect(empty.textContent).toBe('No version matches. Press Enter to open 9.9.9 anyway.');
    expect(screen.getByTestId('version-count').textContent).toBe('0 of 4 versions match');
    expect(combobox().getAttribute('aria-expanded')).toBe('false');
    expect(combobox().getAttribute('aria-activedescendant')).toBeNull();
    fireEvent.keyDown(combobox(), { key: 'Escape' });
    expect(screen.queryByRole('combobox')).toBeNull();
    expect(document.activeElement).toBe(badge());
    fireEvent.click(badge());
    fireEvent.change(combobox(), { target: { value: '9.9.9' } });
    await screen.findByTestId('version-list-empty');
    fireEvent.keyDown(combobox(), { key: 'Enter' });
    expect(window.location.hash).toBe(artifactHref(id, { version: '9.9.9' }));
  });

  // Spec: §13.10 (Artifact viewer) — where the read fails or is refused,
  // registry.not_found included, the list says the versions could not be
  // read, Enter still opens the typed text, and nothing else on the page
  // changes.
  it.each([
    ['refused as not found', { status: 404, body: { code: 'registry.not_found', message: 'artifact not found' } }],
    ['unavailable', { status: 503, body: { code: 'registry.unavailable', message: 'down' } }],
  ])('states a read that was %s and still opens the typed text', async (_name, failure) => {
    await openViewer(artifactHref(id, { layer: 'team-finance' }), {
      [loadURL('', 'team-finance')]: { body: copyOf('team-finance', '1.2.0') },
      [loadURL()]: { body: copyOf('team-finance', '1.2.0') },
      [versionsURL({ layer: 'team-finance' })]: failure,
      [versionsURL({ layer: 'team-finance', query: '1.1.0' })]: failure,
    });
    await screen.findByText('Pay invoice from team-finance at 1.2.0');
    const before = screen.getByLabelText('Artifact viewer').querySelectorAll('[role="alert"], .banner').length;
    fireEvent.click(badge());
    const failed = await screen.findByTestId('version-list-failed');
    expect(failed.textContent).toBe('The versions could not be read. Type a version and press Enter to open it.');
    expect(failed.textContent).not.toContain('registry.');
    expect(screen.getByLabelText('Artifact viewer').querySelectorAll('[role="alert"], .banner')).toHaveLength(before);
    fireEvent.change(combobox(), { target: { value: '1.1.0' } });
    await waitFor(() => {
      expect(versionReads()).toContain(versionsURL({ layer: 'team-finance', query: '1.1.0' }));
    });
    await screen.findByTestId('version-list-failed');
    fireEvent.keyDown(combobox(), { key: 'Enter' });
    // A failed read decides no row, so Enter goes through the search, which
    // ends at the failure, and then opens the typed text.
    await waitFor(() => {
      expect(window.location.hash).toBe(artifactHref(id, { layer: 'team-finance', version: '1.1.0' }));
    });
  });
});

describe('the version combobox after review', () => {
  // Spec: §13.10 (Artifact viewer) — typing makes the row whose version
  // equals the typed text the active row, where newer versions contain it.
  it('makes the row that equals the typed text active', async () => {
    const newest = Array.from({ length: 10 }, (_, i) => 19 - i);
    await openViewer(artifactHref(id), {
      [loadURL()]: { body: copyOf('org-defaults', '0.0.0-auto.19') },
      [versionsURL()]: { body: autoPage(newest, null) },
      [versionsURL({ query: '0.0.0-auto.1' })]: { body: autoPage([...newest, 1], null) },
    });
    await screen.findByText('Pay invoice from org-defaults at 0.0.0-auto.19');
    fireEvent.click(badge());
    await waitFor(() => {
      expect(options()).toHaveLength(10);
    });
    fireEvent.change(combobox(), { target: { value: '0.0.0-auto.1' } });
    await waitFor(() => {
      expect(options()).toHaveLength(11);
    });
    expect(options()[10].getAttribute('aria-selected')).toBe('true');
    expect(screen.getByText(/opens/).textContent).toContain('v0.0.0-auto.1');
    fireEvent.keyDown(combobox(), { key: 'Enter' });
    expect(window.location.hash).toBe(artifactHref(id, { version: '0.0.0-auto.1' }));
  });

  // Spec: §13.10 (Artifact viewer) — the exact row can lie on a later page of
  // the matches, and the control reads on until it holds it.
  it('reads on to the page that holds the row that equals the typed text', async () => {
    await openViewer(artifactHref(id), {
      [loadURL()]: { body: copyOf('org-defaults', '0.0.0-auto.19') },
      [versionsURL()]: { body: autoPage([19, 18], null) },
      [versionsURL({ query: '0.0.0-auto.1' })]: { body: autoPage([19, 18, 17], 'q2', 4) },
      [versionsURL({ query: '0.0.0-auto.1', cursor: 'q2' })]: { body: autoPage([1], null, 4) },
    });
    await screen.findByText('Pay invoice from org-defaults at 0.0.0-auto.19');
    fireEvent.click(badge());
    fireEvent.change(combobox(), { target: { value: '0.0.0-auto.1' } });
    await waitFor(() => {
      expect(options()).toHaveLength(4);
    });
    expect(versionReads()).toContain(versionsURL({ query: '0.0.0-auto.1', cursor: 'q2' }));
    expect(options()[3].getAttribute('aria-selected')).toBe('true');
  });

  // Spec: §13.10 (Artifact viewer) — a failed read is read again when the
  // list is opened again, so an outage that has passed leaves no stale state.
  it('reads a failed list again when the control is reopened', async () => {
    const shell = {
      [loadURL()]: { body: copyOf('org-defaults', '1.2.0') },
    };
    await openViewer(artifactHref(id), {
      ...shell,
      [versionsURL()]: { status: 503, body: { code: 'registry.unavailable', message: 'down' } },
    });
    await screen.findByText('Pay invoice from org-defaults at 1.2.0');
    fireEvent.click(badge());
    await screen.findByTestId('version-list-failed');
    fireEvent.keyDown(combobox(), { key: 'Escape' });
    stubRegistry({ ...shellStubs(), ...shell, [versionsURL()]: { body: firstPage() } });
    fireEvent.click(badge());
    await waitFor(() => {
      expect(options()).toHaveLength(3);
    });
    expect(versionReads()).toEqual([versionsURL(), versionsURL()]);
    expect(screen.queryByTestId('version-list-failed')).toBeNull();
  });

  // Spec: §13.10 (Artifact viewer) — typing in one burst reads the list once,
  // for the text the reader stopped on, and the keys act on the list as it
  // stands meanwhile.
  it('reads the typed text once after the reader pauses', async () => {
    await openViewer(artifactHref(id), {
      [loadURL()]: { body: copyOf('org-defaults', '1.2.0') },
      [versionsURL()]: { body: firstPage() },
      [versionsURL({ query: '1.0' })]: {
        body: { id, layer: 'org-defaults', latest: '1.2.0', version_count: 1, versions: [{ version: '1.0.1', ingested_at: ago(9) }], next_cursor: null },
      },
    });
    await screen.findByText('Pay invoice from org-defaults at 1.2.0');
    fireEvent.click(badge());
    await waitFor(() => {
      expect(options()).toHaveLength(3);
    });
    for (const text of ['1', '1.', '1.0']) {
      fireEvent.change(combobox(), { target: { value: text } });
    }
    // Before the pause the list is the held rows that contain the text.
    expect(options().map((o) => o.querySelector('.version-option-version')?.textContent)).toEqual(['v1.0.1']);
    await settle();
    expect(versionReads().filter((url) => url.includes('query='))).toEqual([versionsURL({ query: '1.0' })]);
  });

  // The visible label is set in capitals by the stylesheet, so the combobox
  // carries its name in its own attribute.
  it('names the combobox Version in its own attribute', async () => {
    await openViewer(artifactHref(id), {
      [loadURL()]: { body: copyOf('org-defaults', '1.2.0') },
      [versionsURL()]: { body: firstPage() },
    });
    await screen.findByText('Pay invoice from org-defaults at 1.2.0');
    fireEvent.click(badge());
    expect(combobox().getAttribute('aria-label')).toBe('Version');
  });
});

describe('the version combobox, round two', () => {
  // The unfiltered first page holds the newest versions, among them
  // 0.0.0-auto.1950, which contains 0.0.0-auto.19.
  const held = autoPage([1951, 1950], null, 1952);
  const typedNineteen = versionsURL({ query: '0.0.0-auto.19' });

  async function openAuto(stubs: Record<string, Stub>): Promise<void> {
    await openViewer(artifactHref(id), {
      [loadURL()]: { body: copyOf('org-defaults', '0.0.0-auto.1951') },
      [versionsURL()]: { body: held },
      ...stubs,
    });
    await screen.findByText('Pay invoice from org-defaults at 0.0.0-auto.1951');
    fireEvent.click(badge());
    await waitFor(() => {
      expect(options()).toHaveLength(2);
    });
  }

  // Spec: §13.10 (Artifact viewer) — Enter pressed before the filter delay
  // has passed waits for the read of the typed text and opens the row that
  // equals it, although a newer held row contains the text.
  it('opens the equal row when Enter is pressed during the filter delay', async () => {
    await openAuto({ [typedNineteen]: { body: autoPage([1950, 19], null) } });
    fireEvent.change(combobox(), { target: { value: '0.0.0-auto.19' } });
    fireEvent.keyDown(combobox(), { key: 'Enter' });
    await waitFor(() => {
      expect(window.location.hash).toBe(artifactHref(id, { version: '0.0.0-auto.19' }));
    });
    expect(versionReads()).toContain(typedNineteen);
  });

  // Spec: §13.10 (Artifact viewer) — Enter pressed while the read of the
  // typed text is in flight waits for it as well.
  it('opens the equal row when Enter is pressed during the read', async () => {
    await openAuto({ [typedNineteen]: { body: autoPage([1950, 19], null), delay: 300 } });
    fireEvent.change(combobox(), { target: { value: '0.0.0-auto.19' } });
    await waitFor(() => {
      expect(versionReads()).toContain(typedNineteen);
    });
    fireEvent.keyDown(combobox(), { key: 'Enter' });
    expect(window.location.hash).toBe(artifactHref(id));
    await waitFor(() => {
      expect(window.location.hash).toBe(artifactHref(id, { version: '0.0.0-auto.19' }));
    });
  });

  // Spec: §13.10 (Artifact viewer) — where the read of the typed text fails,
  // the Enter that waited for it opens the typed text.
  it('opens the typed text when the awaited read fails', async () => {
    await openAuto({ [typedNineteen]: { status: 503, body: { code: 'registry.unavailable', message: 'down' } } });
    fireEvent.change(combobox(), { target: { value: '0.0.0-auto.19' } });
    fireEvent.keyDown(combobox(), { key: 'Enter' });
    await waitFor(() => {
      expect(window.location.hash).toBe(artifactHref(id, { version: '0.0.0-auto.19' }));
    });
  });

  // Spec: §13.10 (Artifact viewer) — the search pages on, with no bound,
  // until it holds the equal row: here it lies past 1,000 matches.
  it('finds the equal row past a thousand matches', async () => {
    const ns = [...Array.from({ length: 1061 }, (_, i) => 1950 - i), 1];
    const typed = '0.0.0-auto.1';
    const stubs: Record<string, Stub> = {};
    for (let page = 0; page * 200 < ns.length; page++) {
      const slice = ns.slice(page * 200, page * 200 + 200);
      const next = (page + 1) * 200 < ns.length ? `p${String(page + 1)}` : null;
      stubs[versionsURL({ query: typed, cursor: page === 0 ? undefined : `p${String(page)}` })] = {
        body: autoPage(slice, next, ns.length),
      };
    }
    await openAuto(stubs);
    fireEvent.change(combobox(), { target: { value: typed } });
    // Six pages and a thousand rows render slowly under jsdom on a loaded
    // runner, so this wait is longer than the shared one.
    await waitFor(
      () => {
        expect(options()).toHaveLength(1062);
      },
      { timeout: 25_000 },
    );
    expect(options()[1061].getAttribute('aria-selected')).toBe('true');
    fireEvent.keyDown(combobox(), { key: 'Enter' });
    expect(window.location.hash).toBe(artifactHref(id, { version: typed }));
  }, 40_000);

  // A changed text aborts the search of the old one, so only the current
  // text's chain reads.
  it('aborts the search of text the reader has changed', async () => {
    const first = versionsURL({ query: '0.0.0-auto.1' });
    await openAuto({
      [first]: { body: autoPage([1950], 'x', 2), delay: 1000 },
      [typedNineteen]: { body: autoPage([1950, 19], null) },
    });
    fireEvent.change(combobox(), { target: { value: '0.0.0-auto.1' } });
    await waitFor(() => {
      expect(versionReads()).toContain(first);
    });
    fireEvent.change(combobox(), { target: { value: '0.0.0-auto.19' } });
    await waitFor(() => {
      expect(versionReads()).toContain(typedNineteen);
    });
    expect(signals.get(first)?.aborted).toBe(true);
    expect(signals.get(typedNineteen)?.aborted).toBe(false);
  });
});

describe('the version combobox, round three', () => {
  const held = autoPage([1951, 1950], null, 1952);
  const typedOne = versionsURL({ query: '0.0.0-auto.1' });
  const typedNineteen = versionsURL({ query: '0.0.0-auto.19' });
  const bare = artifactHref(id);

  async function openAuto(stubs: Record<string, Stub>): Promise<void> {
    await openViewer(bare, {
      [loadURL()]: { body: copyOf('org-defaults', '0.0.0-auto.1951') },
      [versionsURL()]: { body: held },
      ...stubs,
    });
    await screen.findByText('Pay invoice from org-defaults at 0.0.0-auto.1951');
    fireEvent.click(badge());
    await waitFor(() => {
      expect(options()).toHaveLength(2);
    });
  }

  async function pause(ms: number): Promise<void> {
    await new Promise((resolve) => setTimeout(resolve, ms));
  }

  // Spec: §13.10 (Artifact viewer) — a change of the text cancels an Enter
  // that waits on the search, so nothing opens for the old text when the
  // reader types again before its first page arrives.
  it('opens nothing for the old text when the text changes before the first page', async () => {
    await openAuto({
      [typedOne]: { body: autoPage([1950, 1], null), delay: 400 },
      [typedNineteen]: { body: autoPage([1950, 19], null) },
    });
    fireEvent.change(combobox(), { target: { value: '0.0.0-auto.1' } });
    fireEvent.keyDown(combobox(), { key: 'Enter' });
    fireEvent.change(combobox(), { target: { value: '0.0.0-auto.19' } });
    await pause(900);
    expect(window.location.hash).toBe(bare);
    expect(screen.getByRole('combobox')).toBeTruthy();
  });

  // Spec: §13.10 (Artifact viewer) — the same holds after the first page of
  // the old text arrived without the equal row: the aborted search opens
  // nothing, neither its newest match nor its text.
  it('opens nothing for the old text when the text changes after the first page', async () => {
    await openAuto({
      [typedOne]: { body: autoPage([1950], 'x', 2) },
      [versionsURL({ query: '0.0.0-auto.1', cursor: 'x' })]: { body: autoPage([1], null, 2), delay: 1000 },
      [typedNineteen]: { body: autoPage([1950, 19], null) },
    });
    fireEvent.change(combobox(), { target: { value: '0.0.0-auto.1' } });
    fireEvent.keyDown(combobox(), { key: 'Enter' });
    await waitFor(() => {
      expect(versionReads()).toContain(versionsURL({ query: '0.0.0-auto.1', cursor: 'x' }));
    });
    fireEvent.change(combobox(), { target: { value: '0.0.0-auto.19' } });
    await pause(600);
    expect(window.location.hash).toBe(bare);
  });

  // While Enter waits, the search decides what it opens, so the hint names
  // no row.
  it('states the search in the hint while Enter waits', async () => {
    await openAuto({ [typedNineteen]: { body: autoPage([1950, 19], null), delay: 400 } });
    fireEvent.change(combobox(), { target: { value: '0.0.0-auto.19' } });
    fireEvent.keyDown(combobox(), { key: 'Enter' });
    expect(screen.getByTestId('version-list-searching').textContent).toBe('Searching the versions…');
    expect(screen.queryByText(/opens/)).toBeNull();
    await waitFor(() => {
      expect(window.location.hash).toBe(artifactHref(id, { version: '0.0.0-auto.19' }));
    });
  });

  // Escape closes the popover, and the search it was running stops reading.
  it('stops the search when Escape closes the list', async () => {
    await openAuto({ [typedOne]: { body: autoPage([1950], 'x', 2), delay: 400 } });
    fireEvent.change(combobox(), { target: { value: '0.0.0-auto.1' } });
    await waitFor(() => {
      expect(versionReads()).toContain(typedOne);
    });
    fireEvent.keyDown(combobox(), { key: 'Escape' });
    expect(signals.get(typedOne)?.aborted).toBe(true);
    await pause(600);
    expect(versionReads()).not.toContain(versionsURL({ query: '0.0.0-auto.1', cursor: 'x' }));
  });
});

describe('the version combobox, round four', () => {
  const held = autoPage([1951, 1950], null, 1952);
  const typedNineteen = versionsURL({ query: '0.0.0-auto.19' });
  const nineteenAnswer: Stub = { body: autoPage([1950, 1919, 19], null) };

  async function openAuto(stubs: Record<string, Stub>): Promise<void> {
    await openViewer(artifactHref(id), {
      [loadURL()]: { body: copyOf('org-defaults', '0.0.0-auto.1951') },
      [versionsURL()]: { body: held },
      ...stubs,
    });
    await screen.findByText('Pay invoice from org-defaults at 0.0.0-auto.1951');
    fireEvent.click(badge());
    await waitFor(() => {
      expect(options()).toHaveLength(2);
    });
  }

  function nineteenReads(): number {
    return versionReads().filter((url) => url === typedNineteen).length;
  }

  // Spec: §13.10 (Artifact viewer) — a first page aborted by a change of the
  // text leaves the text unread, so returning to it reads it again and
  // draws its matches rather than an empty, finished read.
  it('reads a text again after a change of the text aborted its first page', async () => {
    await openAuto({
      [typedNineteen]: { body: autoPage([1950, 1919, 19], null), delay: 400 },
      [versionsURL({ query: '0.0.0-auto.199' })]: { body: autoPage([1999], null) },
    });
    fireEvent.change(combobox(), { target: { value: '0.0.0-auto.19' } });
    await waitFor(() => {
      expect(nineteenReads()).toBe(1);
    });
    fireEvent.change(combobox(), { target: { value: '0.0.0-auto.199' } });
    await waitFor(() => {
      expect(signals.get(typedNineteen)?.aborted).toBe(true);
    });
    fireEvent.change(combobox(), { target: { value: '0.0.0-auto.19' } });
    expect(screen.queryByTestId('version-list-empty')).toBeNull();
    await waitFor(() => {
      expect(nineteenReads()).toBe(2);
    });
    await waitFor(() => {
      expect(options().map((o) => o.querySelector('.version-option-version')?.textContent)).toEqual([
        'v0.0.0-auto.1950',
        'v0.0.0-auto.1919',
        'v0.0.0-auto.19',
      ]);
    });
    expect(options()[2].getAttribute('aria-selected')).toBe('true');
  });

  // Spec: §13.10 (Artifact viewer) — the same holds when Escape aborted the
  // first page: the reopened control reads the text again.
  it('reads a text again after Escape aborted its first page', async () => {
    await openAuto({ [typedNineteen]: { body: autoPage([1950, 1919, 19], null), delay: 400 } });
    fireEvent.change(combobox(), { target: { value: '0.0.0-auto.19' } });
    await waitFor(() => {
      expect(nineteenReads()).toBe(1);
    });
    fireEvent.keyDown(combobox(), { key: 'Escape' });
    expect(signals.get(typedNineteen)?.aborted).toBe(true);
    stubRegistry({
      ...shellStubs(),
      [loadURL()]: { body: copyOf('org-defaults', '0.0.0-auto.1951') },
      [versionsURL()]: { body: held },
      [typedNineteen]: nineteenAnswer,
    });
    fireEvent.click(badge());
    fireEvent.change(combobox(), { target: { value: '0.0.0-auto.19' } });
    expect(screen.queryByTestId('version-list-empty')).toBeNull();
    await waitFor(() => {
      expect(options()).toHaveLength(3);
    });
    expect(nineteenReads()).toBe(2);
    expect(options()[2].getAttribute('aria-selected')).toBe('true');
    fireEvent.keyDown(combobox(), { key: 'Enter' });
    expect(window.location.hash).toBe(artifactHref(id, { version: '0.0.0-auto.19' }));
  });
});

describe('the version combobox, round five', () => {
  // Spec: §13.10 (Artifact viewer) — Enter opens the active row's version.
  // An arrow key cancels an Enter that waits on the search, so the row the
  // reader then chooses by hand opens at once, and the search opens nothing
  // when it settles.
  it('opens the row the arrow keys chose over a waiting Enter', async () => {
    const typed = versionsURL({ query: '0.0.0-auto.19' });
    await openViewer(artifactHref(id), {
      [loadURL()]: { body: copyOf('org-defaults', '0.0.0-auto.1951') },
      [versionsURL()]: { body: autoPage([1951, 1950], null, 1952) },
      [typed]: { body: autoPage([1951, 1950, 19], null), delay: 400 },
    });
    await screen.findByText('Pay invoice from org-defaults at 0.0.0-auto.1951');
    fireEvent.click(badge());
    await waitFor(() => {
      expect(options()).toHaveLength(2);
    });
    fireEvent.change(combobox(), { target: { value: '0.0.0-auto.19' } });
    fireEvent.keyDown(combobox(), { key: 'Enter' });
    expect(screen.getByTestId('version-list-searching')).toBeTruthy();
    fireEvent.keyDown(combobox(), { key: 'ArrowDown' });
    expect(screen.queryByTestId('version-list-searching')).toBeNull();
    expect(options()[1].getAttribute('aria-selected')).toBe('true');
    fireEvent.keyDown(combobox(), { key: 'Enter' });
    expect(window.location.hash).toBe(artifactHref(id, { version: '0.0.0-auto.1950' }));
    await new Promise((resolve) => setTimeout(resolve, 700));
    expect(window.location.hash).toBe(artifactHref(id, { version: '0.0.0-auto.1950' }));
  });
});

describe('the version popover in the page', () => {
  // The badge can stand near the viewport's right edge, at phone width it
  // always does, and the popover then shifts left until it keeps the page's
  // 16px gutter, so the page never pans sideways.
  it('keeps the popover inside the viewport with its gutter', async () => {
    const rect = Element.prototype.getBoundingClientRect;
    Object.defineProperty(document.documentElement, 'clientWidth', { configurable: true, value: 375 });
    // The badge's left edge is at 300px, so a 320px popover drawn from it
    // runs to 620px.
    Element.prototype.getBoundingClientRect = function box(this: Element) {
      if (this instanceof HTMLElement && this.classList.contains('version-picker-field')) {
        const left = 300 + parseFloat(this.style.left || '0');
        return { left, right: left + 320, top: 0, bottom: 0, width: 320, height: 0, x: left, y: 0, toJSON: () => ({}) } as DOMRect;
      }
      return rect.call(this);
    };
    try {
      await openViewer(artifactHref(id), {
        [loadURL()]: { body: copyOf('org-defaults', '1.2.0') },
        [versionsURL()]: { body: firstPage() },
      });
      await screen.findByText('Pay invoice from org-defaults at 1.2.0');
      fireEvent.click(badge());
      const popover = screen.getByRole('dialog', { name: 'Read another version' });
      // 375 - 16 = 359 is the right bound, and 620 - 359 = 261.
      expect(popover.style.left).toBe('-261px');
    } finally {
      Element.prototype.getBoundingClientRect = rect;
      delete (document.documentElement as { clientWidth?: number }).clientWidth;
    }
  });

  // The popover is placed in page coordinates and its text box is focused
  // without scrolling only after it is placed. Focusing a box past the right
  // edge scrolls the page sideways, and a placement measured in the scrolled
  // page shifted the popover too little: here the page stands scrolled by
  // 125px, and the shift must still bring the popover's right edge, at 938px
  // of the page, inside 768 - 16 = 752.
  it('places the popover in page coordinates and focuses it without scrolling', async () => {
    const rect = Element.prototype.getBoundingClientRect;
    const focus = HTMLElement.prototype.focus;
    const calls: { options: FocusOptions | undefined; left: string }[] = [];
    Object.defineProperty(document.documentElement, 'clientWidth', { configurable: true, value: 768 });
    Object.defineProperty(window, 'scrollX', { configurable: true, value: 125 });
    Element.prototype.getBoundingClientRect = function box(this: Element) {
      if (this instanceof HTMLElement && this.classList.contains('version-picker-field')) {
        const left = 618 - 125 + parseFloat(this.style.left || '0');
        return { left, right: left + 320, top: 0, bottom: 0, width: 320, height: 0, x: left, y: 0, toJSON: () => ({}) } as DOMRect;
      }
      return rect.call(this);
    };
    HTMLElement.prototype.focus = function spy(this: HTMLElement, options?: FocusOptions) {
      if (this.classList.contains('version-picker-input')) {
        calls.push({ options, left: this.closest<HTMLElement>('.version-picker-field')?.style.left ?? '' });
      }
      focus.call(this, options);
    };
    try {
      await openViewer(artifactHref(id), {
        [loadURL()]: { body: copyOf('org-defaults', '1.2.0') },
        [versionsURL()]: { body: firstPage() },
      });
      await screen.findByText('Pay invoice from org-defaults at 1.2.0');
      fireEvent.click(badge());
      const popover = screen.getByRole('dialog', { name: 'Read another version' });
      expect(popover.style.left).toBe('-186px');
      expect(calls[0]).toEqual({ options: { preventScroll: true }, left: '-186px' });
      expect(document.activeElement).toBe(combobox());
    } finally {
      Element.prototype.getBoundingClientRect = rect;
      HTMLElement.prototype.focus = focus;
      delete (document.documentElement as { clientWidth?: number }).clientWidth;
      delete (window as { scrollX?: number }).scrollX;
    }
  });

  // A change of the page's address, a step back or forward or a link to
  // another version, closes the popover and stops its search.
  it('closes the popover and stops its search when the address changes', async () => {
    const typed = versionsURL({ query: '1.0' });
    await openViewer(artifactHref(id), {
      [loadURL()]: { body: copyOf('org-defaults', '1.2.0') },
      [loadURL('1.1.0')]: { body: copyOf('org-defaults', '1.1.0') },
      [versionsURL()]: { body: firstPage() },
      [typed]: { body: firstPage(), delay: 2000 },
    });
    await screen.findByText('Pay invoice from org-defaults at 1.2.0');
    fireEvent.click(badge());
    fireEvent.change(combobox(), { target: { value: '1.0' } });
    await waitFor(() => {
      expect(versionReads()).toContain(typed);
    });
    act(() => {
      window.location.hash = artifactHref(id, { version: '1.1.0' });
      window.dispatchEvent(new HashChangeEvent('hashchange'));
    });
    await screen.findByText('Pay invoice from org-defaults at 1.1.0');
    expect(screen.queryByRole('combobox')).toBeNull();
    expect(signals.get(typed)?.aborted).toBe(true);
  });
});

describe('the similarity note on an older version', () => {
  function railNote(): HTMLElement | null {
    const rail = screen.getByRole('complementary', { name: 'Artifact details' });
    return within(rail).queryByTestId('similarity-scope');
  }

  // Spec: §13.10 (Similarity) — on a page whose address names a version other
  // than the latest one, the tab and the rail state that their figures
  // describe the latest version, name both versions, and link to the latest
  // version's address, which keeps the layer and names no version.
  it('names both versions and links to the latest in the tab and the rail', async () => {
    await openViewer(artifactHref(id, { layer: 'team-finance', version: '1.0.0', tab: 'similarity' }), {
      [loadURL('1.0.0', 'team-finance')]: { body: copyOf('team-finance', '1.0.0') },
      [loadURL('', 'team-finance')]: { body: copyOf('team-finance', '1.1.0') },
      [loadURL()]: { body: copyOf('team-finance', '1.1.0') },
    });
    const tab = await screen.findByText(/These figures describe the latest version,/);
    await waitFor(() => {
      expect(tab.textContent).toBe('These figures describe the latest version, v1.1.0. This page shows v1.0.0.');
    });
    const href = artifactHref(id, { layer: 'team-finance', tab: 'similarity' });
    expect(within(tab).getByRole('link', { name: 'v1.1.0' }).getAttribute('href')).toBe(href);
    const rail = railNote();
    expect(rail?.textContent).toBe('For the latest version, v1.1.0. This page shows v1.0.0.');
    expect(within(rail as HTMLElement).getByRole('link').getAttribute('href')).toBe(href);
  });

  // Spec: §13.10 (Similarity) — while the read of the latest version is
  // pending, and where it fails, the note names no version.
  it.each([
    ['pending', { hangs: true }],
    ['failed', { status: 503, body: { code: 'registry.unavailable', message: 'down' } }],
  ])('names no version while the latest read is %s', async (_name, latest) => {
    await openViewer(artifactHref(id, { version: '1.0.0', tab: 'similarity' }), {
      [loadURL('1.0.0')]: { body: copyOf('org-defaults', '1.0.0') },
      [loadURL()]: latest,
    });
    const tab = await screen.findByText(/These figures describe the/);
    expect(tab.textContent).toBe('These figures describe the latest version of this copy.');
    expect(within(tab).getByRole('link', { name: 'latest version' }).getAttribute('href')).toBe(
      artifactHref(id, { tab: 'similarity' }),
    );
    expect(railNote()?.textContent).toBe('For the latest version of this copy.');
  });

  // Spec: §13.10 (Similarity) — a page of the latest version, pinned or not,
  // draws no note.
  it('draws no note on the latest version', async () => {
    await openViewer(artifactHref(id, { version: '1.1.0', tab: 'similarity' }), {
      [loadURL('1.1.0')]: { body: copyOf('org-defaults', '1.1.0') },
      [loadURL()]: { body: copyOf('org-defaults', '1.1.0') },
    });
    await screen.findByTestId('similarity-tab-empty');
    await waitFor(() => {
      expect(requests).toContain(loadURL());
    });
    await waitFor(() => {
      expect(screen.queryByTestId('similarity-scope')).toBeNull();
    });
    cleanup();
    await openViewer(artifactHref(id, { tab: 'similarity' }), {
      [loadURL()]: { body: copyOf('org-defaults', '1.1.0') },
    });
    await screen.findByTestId('similarity-tab-empty');
    expect(screen.queryByTestId('similarity-scope')).toBeNull();
  });
});
