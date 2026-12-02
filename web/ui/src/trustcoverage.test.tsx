// Attestation across the catalog: the outcome badge on search results and
// domain rows, the search's "Verified only" switch, and the trust coverage
// page. Each case drives the surface through its own API calls against a
// stubbed registry and asserts what the page renders and what it sent,
// because every outcome the page states is what the registry served.
//
// Spec: §13.10, §7.2, §7.3.5

import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { App } from './App';
import type { LayerCoverage } from './api';
import { invalidateDomainReads } from './api';
import { criticalFailures, failedClause, percentLabel, riskOrder, verifiedShare } from './coverage';
import { artifactHref, coverageHref, parseRoute, routeKey, routeTitle, searchHref } from './route';
import { ArtifactTable } from './surfaces/DomainAtScale';
import { DomainBrowser } from './surfaces/DomainBrowser';
import { LayerPanel } from './surfaces/LayerPanel';
import { SearchSurface } from './surfaces/SearchSurface';
import { TrustCoverage } from './surfaces/TrustCoverage';

import './index.css';

interface Stub {
  status?: number;
  body?: unknown;
  /** hangs leaves the request unanswered. */
  hangs?: boolean;
}

type Answer = Stub | ((url: URL) => Stub);

/** requests holds every URL the page asked for, in order. */
let requests: URL[] = [];

/** stubRegistry answers each path from the table, and any other path with a
 * 404 envelope. A function answer reads the request's query, which is how a
 * search answers the verified filter differently from the unfiltered one. */
function stubRegistry(answers: Record<string, Answer>): void {
  vi.stubGlobal(
    'fetch',
    vi.fn((input: RequestInfo | URL) => {
      const url = new URL(String(input), 'http://registry.test');
      requests.push(url);
      const answer = answers[url.pathname];
      const stub: Stub =
        answer === undefined
          ? { status: 404, body: { code: 'registry.not_found', message: 'no stub' } }
          : typeof answer === 'function'
            ? answer(url)
            : answer;
      if (stub.hangs === true) {
        return new Promise<Response>(() => undefined);
      }
      return Promise.resolve(
        new Response(JSON.stringify(stub.body ?? {}), {
          status: stub.status ?? 200,
          headers: { 'content-type': 'application/json' },
        }),
      );
    }),
  );
}

/** searches is the query of every search the page issued, in order. */
function searches(): URLSearchParams[] {
  return requests.filter((url) => url.pathname === '/v1/search_artifacts').map((url) => url.searchParams);
}

function coverageReads(): number {
  return requests.filter((url) => url.pathname === '/v1/attestation_coverage').length;
}

beforeEach(() => {
  requests = [];
  invalidateDomainReads();
  window.history.replaceState(null, '', '#/');
});

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

const verified = { outcome: 'verified', evaluated_at: '2026-11-30T10:00:00Z' };
const failed = {
  outcome: 'failed',
  evaluated_at: '2026-11-30T10:00:00Z',
  failure: { code: 'ingest.attestation_missing', scope: 'artifact', requirement: 0 },
};

/** results are three artifacts, one per outcome the registry serves, with
 * the unchecked one carrying no member as the registry sends it. */
const results = [
  { id: 'finance/ap/pay-invoice', type: 'skill', version: '1.2.0', attestation_outcome: verified },
  { id: 'ops/hooks/rotate-keys', type: 'hook', version: '0.4.0', attestation_outcome: failed },
  { id: 'finance/ap/match-po', type: 'skill', version: '2.0.1' },
];

/** rowOf is the list row that links to an artifact. */
function rowOf(id: string): HTMLElement {
  const link = screen.getByRole('link', { name: id });
  return link.closest('li, tr') as HTMLElement;
}

function searchSurface(verifiedSeed = false): void {
  render(<SearchSurface query="invoice" verified={verifiedSeed} onError={() => undefined} />);
}

const searchStubs = (search: Answer): Record<string, Answer> => ({
  '/v1/search_artifacts': search,
  '/v1/load_domain': { body: { path: '', subdomains: [], notable: [] } },
  '/v1/catalog': { body: { ids: results.map((r) => r.id) } },
});

describe('the outcome badge on a search result', () => {
  it('draws the short badge for a verified and a failed result and nothing for an unchecked one', async () => {
    stubRegistry(searchStubs({ body: { total_matched: 3, results } }));
    searchSurface();
    await screen.findByRole('link', { name: 'finance/ap/pay-invoice' });

    const ok = within(rowOf('finance/ap/pay-invoice')).getByTestId('row-outcome');
    expect(ok.querySelector('.outcome-badge-verified')?.textContent).toBe('Verified at ingest');
    // The full form is on the title, since the short form drops who checked.
    expect(ok.title).toBe('Verified by this registry at ingest');

    const bad = within(rowOf('ops/hooks/rotate-keys')).getByTestId('row-outcome');
    expect(bad.querySelector('.outcome-badge-failed')?.textContent).toBe('Failed');
    // The failure's sentence and its code follow the full form on the title.
    expect(bad.title).toBe(
      'Attestation failed\nNo accepted bundle of a required attestation lists this artifact.\ningest.attestation_missing',
    );

    // An unchecked result draws no badge at all, not a "Not checked" one.
    const unchecked = rowOf('finance/ap/match-po');
    expect(within(unchecked).queryByTestId('row-outcome')).toBeNull();
    expect(unchecked.textContent).not.toContain('Not checked');
  });

  it('names the mark for assistive technology without a visible prefix', async () => {
    stubRegistry(searchStubs({ body: { total_matched: 3, results } }));
    searchSurface();
    await screen.findByRole('link', { name: 'ops/hooks/rotate-keys' });
    const mark = within(rowOf('ops/hooks/rotate-keys')).getByTestId('row-outcome');
    expect(mark.textContent).toBe('Attestation: Failed');
    const prefix = mark.querySelector('.assistive-only');
    expect(prefix?.textContent).toBe('Attestation: ');
    // The visible badge carries no prefix.
    expect(mark.querySelector('.outcome-badge')?.textContent).toBe('Failed');
  });

  it('draws no badge for an outcome value the registry does not define', async () => {
    stubRegistry(
      searchStubs({
        body: {
          total_matched: 1,
          results: [{ id: 'finance/ap/odd', type: 'skill', attestation_outcome: { outcome: 'VERIFIED' } }],
        },
      }),
    );
    searchSurface();
    await screen.findByRole('link', { name: 'finance/ap/odd' });
    expect(within(rowOf('finance/ap/odd')).queryByTestId('row-outcome')).toBeNull();
  });
});

describe('the outcome badge on a domain row', () => {
  it('draws the badge on the notable rows of a domain listing', async () => {
    stubRegistry({
      '/v1/load_domain': {
        body: {
          path: 'finance',
          subdomains: [],
          notable: [
            { ...results[0], source: 'featured' },
            { ...results[1], source: 'signal' },
            { ...results[2], source: 'signal' },
          ],
        },
      },
      '/v1/catalog': { body: { ids: results.map((r) => r.id) } },
    });
    render(<DomainBrowser path="finance" onError={() => undefined} />);
    await screen.findByRole('link', { name: 'pay-invoice' });
    const row = (leaf: string) => screen.getByRole('link', { name: leaf }).closest('li') as HTMLElement;
    expect(within(row('pay-invoice')).getByTestId('row-outcome').textContent).toBe('Attestation: Verified at ingest');
    expect(within(row('rotate-keys')).getByTestId('row-outcome').textContent).toBe('Attestation: Failed');
    expect(within(row('match-po')).queryByTestId('row-outcome')).toBeNull();
  });

  it('draws the badge beside the identifier in the at-scale table', () => {
    render(<ArtifactTable artifacts={results} scope="" trimmed={false} withheld={null} />);
    const cell = (id: string) => screen.getByRole('link', { name: id }).closest('td') as HTMLElement;
    expect(within(cell('finance/ap/pay-invoice')).getByTestId('row-outcome').textContent).toContain(
      'Verified at ingest',
    );
    expect(within(cell('ops/hooks/rotate-keys')).getByTestId('row-outcome').textContent).toContain('Failed');
    expect(within(cell('finance/ap/match-po')).queryByTestId('row-outcome')).toBeNull();
    // The table gains no column for it.
    expect(screen.getAllByRole('columnheader').map((th) => th.textContent)).toEqual([
      'Artifact',
      'Type',
      'Version',
      'Tags',
      'Description',
    ]);
  });
});

describe('the Verified only switch', () => {
  /** filtered answers the unfiltered search with seven matches and the
   * verified one with three, as the registry counts each. */
  const filtered: Answer = (url) =>
    url.searchParams.get('attestation_outcome') === 'verified'
      ? { body: { total_matched: 3, results: [results[0]] } }
      : { body: { total_matched: 7, results } };

  it('sends attestation_outcome=verified and states the count the registry matched under it', async () => {
    stubRegistry(searchStubs(filtered));
    searchSurface();
    await waitFor(() => {
      expect(screen.getByTestId('result-count').textContent).toBe('Showing 3 of 7 matches');
    });
    expect(searches().at(-1)?.has('attestation_outcome')).toBe(false);

    const toggle = screen.getByRole('switch', { name: 'Verified only' });
    expect((toggle as HTMLInputElement).checked).toBe(false);
    fireEvent.click(toggle);
    await waitFor(() => {
      expect(screen.getByTestId('result-count').textContent).toBe('Showing 1 of 3 matches');
    });
    expect(searches().at(-1)?.get('attestation_outcome')).toBe('verified');
    // The query and the cap travel with it, so the filter narrows the same
    // request rather than a different one.
    expect(searches().at(-1)?.get('query')).toBe('invoice');
    expect(screen.queryByRole('link', { name: 'ops/hooks/rotate-keys' })).toBeNull();
    expect(screen.getByTestId('search-announcement').textContent).toBe('1 of 3 artifacts matched.');
    // The address names the search on screen, switch included.
    expect(window.location.hash).toBe(searchHref('invoice', true));

    fireEvent.click(toggle);
    await waitFor(() => {
      expect(screen.getByTestId('result-count').textContent).toBe('Showing 3 of 7 matches');
    });
    expect(searches().at(-1)?.has('attestation_outcome')).toBe(false);
    expect(window.location.hash).toBe(searchHref('invoice'));
  });

  it('opens on and sends the filter on its first read when the address carries it', async () => {
    stubRegistry(searchStubs(filtered));
    searchSurface(true);
    await waitFor(() => {
      expect(screen.getByTestId('result-count').textContent).toBe('Showing 1 of 3 matches');
    });
    expect(searches().every((params) => params.get('attestation_outcome') === 'verified')).toBe(true);
    expect((screen.getByRole('switch', { name: 'Verified only' }) as HTMLInputElement).checked).toBe(true);
  });

  it('opens the search route with the switch on from a link', async () => {
    stubRegistry({
      ...searchStubs(filtered),
      '/v1/ui/session': {
        body: {
          identity_provider_configured: false,
          public_mode: false,
          browser_auth: { enabled: false },
          layer_capabilities: {},
        },
      },
    });
    window.history.replaceState(null, '', searchHref('invoice', true));
    render(<App />);
    await waitFor(() => {
      expect(screen.getByTestId('result-count').textContent).toBe('Showing 1 of 3 matches');
    });
    expect((screen.getByRole('switch', { name: 'Verified only' }) as HTMLInputElement).checked).toBe(true);
  });

  it('offers turning the switch off when nothing verified matched', async () => {
    stubRegistry(
      searchStubs((url) =>
        url.searchParams.get('attestation_outcome') === 'verified'
          ? { body: { total_matched: 0 } }
          : { body: { total_matched: 3, results } },
      ),
    );
    searchSurface(true);
    await screen.findByText('Nothing matched');
    expect(screen.getByText('Widen the query or turn off Verified only.')).toBeTruthy();
    // The catalog holds artifacts, so the page does not state an empty one.
    expect(screen.queryByText('The catalog holds no artifacts')).toBeNull();
  });
});

/** layerCoverage builds one layer entry of the report. */
function layerCoverage(
  layer: string,
  counts: { artifacts: number; verified: number; failed?: { id: string; type: string }[] },
): LayerCoverage {
  const failedList = counts.failed ?? [];
  const byType: LayerCoverage['by_type'] = {};
  for (const f of failedList) {
    const held = byType[f.type] ?? { artifacts: 0, verified: 0, failed: 0, not_evaluated: 0 };
    byType[f.type] = { ...held, artifacts: held.artifacts + 1, failed: held.failed + 1 };
  }
  return {
    layer,
    artifacts: counts.artifacts,
    verified: counts.verified,
    failed: failedList.length,
    not_evaluated: counts.artifacts - counts.verified - failedList.length,
    by_type: byType,
    failed_artifacts: failedList.map((f) => ({
      id: f.id,
      type: f.type,
      version: '1.0.0',
      failure: { code: 'ingest.attestation_missing', scope: 'artifact' },
    })),
  };
}

/** precedence is the report's layers in the precedence order the registry
 * returns them in, which is not the order of risk. */
const precedence = [
  layerCoverage('team-finance', { artifacts: 18, verified: 18 }),
  layerCoverage('org-defaults', { artifacts: 40, verified: 0 }),
  layerCoverage('team-ops', {
    artifacts: 12,
    verified: 9,
    failed: [
      { id: 'ops/hooks/rotate-keys', type: 'hook' },
      { id: 'ops/skills/drain-node', type: 'skill' },
      { id: 'ops/skills/restart-pool', type: 'skill' },
    ],
  }),
  layerCoverage('team-empty', { artifacts: 0, verified: 0 }),
];

function report(layers: LayerCoverage[] = precedence): Record<string, unknown> {
  const sum = (key: 'artifacts' | 'verified' | 'failed' | 'not_evaluated') =>
    layers.reduce((total, layer) => total + layer[key], 0);
  const byType: Record<string, { artifacts: number; verified: number; failed: number; not_evaluated: number }> = {};
  for (const layer of layers) {
    for (const [type, counts] of Object.entries(layer.by_type)) {
      const held = byType[type] ?? { artifacts: 0, verified: 0, failed: 0, not_evaluated: 0 };
      byType[type] = {
        artifacts: held.artifacts + counts.artifacts,
        verified: held.verified + counts.verified,
        failed: held.failed + counts.failed,
        not_evaluated: held.not_evaluated + counts.not_evaluated,
      };
    }
  }
  return {
    totals: {
      artifacts: sum('artifacts'),
      verified: sum('verified'),
      failed: sum('failed'),
      not_evaluated: sum('not_evaluated'),
      by_type: byType,
    },
    layers,
  };
}

const modes = [
  { id: 'team-finance', trust_mode: 'require' },
  { id: 'org-defaults', trust_mode: 'none' },
  { id: 'team-ops', trust_mode: 'warn' },
  { id: 'team-empty', trust_mode: 'none' },
];

function coveragePage(onError: (err: unknown) => void = () => undefined): void {
  render(<TrustCoverage onError={onError} />);
}

/** layerOrder is the layer of each table row, top to bottom. */
function layerOrder(): string[] {
  return screen.getAllByTestId('coverage-row').map((row) => within(row).getByRole('rowheader').textContent ?? '');
}

describe('the trust coverage page', () => {
  it('lists the layers by risk: a failed hook or MCP server first, then the lowest verified share', async () => {
    stubRegistry({ '/v1/attestation_coverage': { body: report() }, '/v1/layers': { body: { layers: modes } } });
    coveragePage();
    await screen.findAllByTestId('coverage-row');
    expect(layerOrder()).toEqual(['team-ops', 'org-defaults', 'team-finance', 'team-empty']);
  });

  it('ranks a failed MCP server ahead of a layer with a lower verified share', async () => {
    const layers = [
      layerCoverage('unverified', { artifacts: 5, verified: 0 }),
      layerCoverage('mostly', {
        artifacts: 10,
        verified: 9,
        failed: [{ id: 'tools/mcp/db', type: 'mcp-server' }],
      }),
      layerCoverage('skills-failed', {
        artifacts: 4,
        verified: 3,
        failed: [{ id: 'docs/skills/a', type: 'skill' }],
      }),
    ];
    stubRegistry({ '/v1/attestation_coverage': { body: report(layers) }, '/v1/layers': { body: { layers: [] } } });
    coveragePage();
    await screen.findAllByTestId('coverage-row');
    // A failed skill is ranked by share alone, behind the unverified layer.
    expect(layerOrder()).toEqual(['mostly', 'unverified', 'skills-failed']);
  });

  it('states the verified share, the failures, and the layers with mode none', async () => {
    stubRegistry({ '/v1/attestation_coverage': { body: report() }, '/v1/layers': { body: { layers: modes } } });
    coveragePage();
    const figures = await screen.findByTestId('coverage-figures');
    const items = Array.from(figures.querySelectorAll('li')).map((li) => li.textContent);
    // 27 of 70 artifacts verified, which is 38.6%.
    expect(items).toEqual([
      '39% of visible artifacts verified',
      '3 failed, 1 of them a hook',
      '2 layers with mode none',
    ]);
  });

  it('draws each layer with its mode, its count, its verified bar, and its failed artifacts with their types', async () => {
    stubRegistry({ '/v1/attestation_coverage': { body: report() }, '/v1/layers': { body: { layers: modes } } });
    coveragePage();
    await screen.findAllByTestId('coverage-row');
    expect(screen.getAllByRole('columnheader').map((th) => th.textContent)).toEqual([
      'Layer',
      'Mode',
      'Artifacts',
      'Verified',
      'Failed',
    ]);
    const row = (layer: string) => screen.getByRole('rowheader', { name: layer }).closest('tr') as HTMLElement;
    const ops = within(row('team-ops')).getAllByRole('cell');
    expect(ops[0].textContent).toBe('warn');
    expect(ops[1].textContent).toBe('12');
    expect(within(ops[2]).getByRole('img').getAttribute('aria-label')).toBe('9 of 12 verified, 75%');
    expect(ops[2].textContent).toBe('9');
    expect(within(ops[3]).getAllByRole('listitem').map((li) => li.textContent)).toEqual([
      'ops/hooks/rotate-keys (hook)',
      'ops/skills/drain-node (skill)',
      'ops/skills/restart-pool (skill)',
    ]);
    expect(within(ops[3]).getByRole('link', { name: 'ops/hooks/rotate-keys' }).getAttribute('href')).toBe(
      artifactHref('ops/hooks/rotate-keys'),
    );
    // A layer the registry evaluated nothing in reads as unchecked rather
    // than as one with nothing failed.
    expect(within(row('org-defaults')).getAllByRole('cell')[3].textContent).toBe('not checked');
    expect(within(row('team-finance')).getAllByRole('cell')[3].textContent).toBe('none');
    expect(within(row('team-empty')).getByRole('img').getAttribute('aria-label')).toBe('No artifacts');
  });

  it('renders without the mode for a reader the layer list answers with no layers', async () => {
    stubRegistry({ '/v1/attestation_coverage': { body: report() }, '/v1/layers': { body: { layers: [] } } });
    coveragePage();
    await screen.findAllByTestId('coverage-row');
    expect(screen.getAllByRole('columnheader').map((th) => th.textContent)).toEqual([
      'Layer',
      'Artifacts',
      'Verified',
      'Failed',
    ]);
    expect(screen.queryByTestId('trust-mode')).toBeNull();
    const items = Array.from(screen.getByTestId('coverage-figures').querySelectorAll('li')).map((li) => li.textContent);
    expect(items).toEqual(['39% of visible artifacts verified', '3 failed, 1 of them a hook']);
    expect(layerOrder()).toEqual(['team-ops', 'org-defaults', 'team-finance', 'team-empty']);
  });

  it('renders without the mode when the layer list fails, and reports no failure for it', async () => {
    const onError = vi.fn();
    stubRegistry({
      '/v1/attestation_coverage': { body: report() },
      '/v1/layers': { status: 503, body: { code: 'registry.unavailable', message: 'down' } },
    });
    coveragePage(onError);
    await screen.findAllByTestId('coverage-row');
    expect(screen.queryByRole('columnheader', { name: 'Mode' })).toBeNull();
    expect(screen.queryByRole('alert')).toBeNull();
    expect(onError).toHaveBeenLastCalledWith(null);
  });

  it('draws the table once both reads settle, so the Mode column never arrives late', async () => {
    stubRegistry({ '/v1/attestation_coverage': { body: report() }, '/v1/layers': { hangs: true } });
    coveragePage();
    await waitFor(() => {
      expect(coverageReads()).toBe(1);
    });
    await screen.findByText('Loading the coverage report.');
    expect(screen.queryByRole('table')).toBeNull();
  });

  it('marks a layer the list did not return rather than stating a default mode', async () => {
    stubRegistry({
      '/v1/attestation_coverage': { body: report() },
      '/v1/layers': { body: { layers: modes.filter((m) => m.id !== 'team-ops') } },
    });
    coveragePage();
    await screen.findAllByTestId('coverage-row');
    const ops = screen.getByRole('rowheader', { name: 'team-ops' }).closest('tr') as HTMLElement;
    const mode = within(ops).getAllByRole('cell')[0];
    expect(mode.textContent).toBe('–');
    expect(within(mode).queryByTestId('trust-mode')).toBeNull();
  });

  it('states an empty catalog instead of a share of nothing', async () => {
    stubRegistry({
      '/v1/attestation_coverage': {
        body: { totals: { artifacts: 0, verified: 0, failed: 0, not_evaluated: 0, by_type: {} }, layers: [] },
      },
      '/v1/layers': { body: { layers: [] } },
    });
    coveragePage();
    await screen.findByText('No artifacts to count');
    expect(screen.queryByRole('table')).toBeNull();
    expect(screen.queryByTestId('coverage-figures')).toBeNull();
    expect(document.body.textContent).not.toContain('NaN');
  });

  it('reads a report whose lists arrive as null', async () => {
    stubRegistry({
      '/v1/attestation_coverage': {
        body: { totals: { artifacts: 0, verified: 0, failed: 0, not_evaluated: 0, by_type: null }, layers: null },
      },
      '/v1/layers': { body: { layers: null } },
    });
    coveragePage();
    await screen.findByText('No artifacts to count');
  });

  it('states a failed read, reports it to the shell, and reads again on retry', async () => {
    const onError = vi.fn();
    let fail = true;
    stubRegistry({
      '/v1/attestation_coverage': () =>
        fail
          ? { status: 503, body: { code: 'registry.unavailable', message: 'down', retryable: true } }
          : { body: report() },
      '/v1/layers': { body: { layers: modes } },
    });
    coveragePage(onError);
    await screen.findByText('The coverage report did not load.');
    await waitFor(() => {
      expect(onError).toHaveBeenLastCalledWith(expect.objectContaining({ code: 'registry.unavailable' }));
    });
    expect(screen.queryByRole('table')).toBeNull();
    fail = false;
    fireEvent.click(screen.getByRole('button', { name: /try again/i }));
    await screen.findAllByTestId('coverage-row');
    expect(coverageReads()).toBe(2);
    await waitFor(() => {
      expect(onError).toHaveBeenLastCalledWith(null);
    });
  });

  it('draws identifiers as text and addresses each through the encoded route', async () => {
    const hostileID = 'ops/<img src=x onerror=alert(1)>';
    const hostileLayer = '<b>team</b>';
    stubRegistry({
      '/v1/attestation_coverage': {
        body: report([
          layerCoverage(hostileLayer, { artifacts: 2, verified: 1, failed: [{ id: hostileID, type: '<i>hook</i>' }] }),
        ]),
      },
      '/v1/layers': { body: { layers: [] } },
    });
    coveragePage();
    const link = await screen.findByRole('link', { name: hostileID });
    expect(link.getAttribute('href')).toBe(artifactHref(hostileID));
    expect(link.getAttribute('href')).not.toContain('<');
    expect(screen.getByRole('rowheader').textContent).toBe(hostileLayer);
    expect(screen.getByText('(<i>hook</i>)')).toBeTruthy();
    expect(document.querySelector('img, b, i')).toBeNull();
  });

  it('gives the table its headers, a caption, and a text alternative for every bar', async () => {
    stubRegistry({ '/v1/attestation_coverage': { body: report() }, '/v1/layers': { body: { layers: modes } } });
    coveragePage();
    await screen.findAllByTestId('coverage-row');
    expect(screen.getByRole('heading', { level: 1 }).textContent).toBe('Trust coverage');
    const table = screen.getByRole('table');
    expect(table.querySelector('caption')?.textContent).toContain('Attestation coverage by layer');
    for (const th of Array.from(table.querySelectorAll('thead th'))) {
      expect(th.getAttribute('scope')).toBe('col');
    }
    expect(screen.getAllByRole('rowheader')).toHaveLength(precedence.length);
    const bars = screen.getAllByRole('img');
    expect(bars).toHaveLength(precedence.length);
    for (const bar of bars) {
      expect(bar.getAttribute('aria-label')).toMatch(/^(\d+ of \d+ verified, (<1|\d+)%|No artifacts)$/);
    }
    expect(screen.getByRole('list', { name: 'Failed artifacts in team-ops' })).toBeTruthy();
    // The scrolling region is reachable from the keyboard and named.
    const region = screen.getByRole('region', { name: 'Coverage by layer' });
    expect(region.tabIndex).toBe(0);
  });

  it('lists the first failed artifacts and offers the rest behind a control', async () => {
    const many = Array.from({ length: 8 }, (_, i) => ({ id: `ops/skills/s${String(i)}`, type: 'skill' }));
    stubRegistry({
      '/v1/attestation_coverage': {
        body: report([layerCoverage('team-ops', { artifacts: 8, verified: 0, failed: many })]),
      },
      '/v1/layers': { body: { layers: [] } },
    });
    coveragePage();
    const list = await screen.findByRole('list', { name: 'Failed artifacts in team-ops' });
    expect(within(list).getAllByRole('listitem')).toHaveLength(5);
    fireEvent.click(screen.getByRole('button', { name: 'Show 3 more' }));
    expect(within(list).getAllByRole('listitem')).toHaveLength(8);
    expect(screen.queryByRole('button', { name: /more/ })).toBeNull();
  });
});

describe('the coverage arithmetic', () => {
  it('never rounds a partial share to all or nothing', () => {
    expect(percentLabel(0)).toBe('0%');
    expect(percentLabel(0.004)).toBe('<1%');
    expect(percentLabel(0.714)).toBe('71%');
    expect(percentLabel(0.996)).toBe('99%');
    expect(percentLabel(1)).toBe('100%');
  });

  it('has no share for a set that counts nothing', () => {
    expect(verifiedShare({ artifacts: 0, verified: 0, failed: 0, not_evaluated: 0 })).toBeNull();
    expect(verifiedShare({ artifacts: 4, verified: 1, failed: 0, not_evaluated: 3 })).toBe(0.25);
  });

  it('names the failed hooks and MCP servers', () => {
    const totals = (hook: number, server: number) => ({
      artifacts: 10,
      verified: 0,
      failed: hook + server,
      not_evaluated: 10 - hook - server,
      by_type: {
        hook: { artifacts: hook, verified: 0, failed: hook, not_evaluated: 0 },
        'mcp-server': { artifacts: server, verified: 0, failed: server, not_evaluated: 0 },
      },
    });
    expect(failedClause(totals(0, 0))).toBe('');
    expect(failedClause(totals(1, 0))).toBe(', 1 of them a hook');
    expect(failedClause(totals(2, 0))).toBe(', 2 of them hooks');
    expect(failedClause(totals(0, 1))).toBe(', 1 of them an MCP server');
    expect(failedClause(totals(1, 2))).toBe(', 1 of them a hook and 2 MCP servers');
    expect(criticalFailures(totals(1, 2))).toBe(3);
  });

  it('keeps precedence order among layers of equal risk', () => {
    const a = layerCoverage('a', { artifacts: 2, verified: 1 });
    const b = layerCoverage('b', { artifacts: 4, verified: 2 });
    const c = layerCoverage('c', { artifacts: 1, verified: 0 });
    expect(riskOrder([a, b, c]).map((l) => l.layer)).toEqual(['c', 'a', 'b']);
    expect(riskOrder([b, a, c]).map((l) => l.layer)).toEqual(['c', 'b', 'a']);
  });
});

describe('the coverage route', () => {
  it('addresses the page under the layer panel', () => {
    expect(coverageHref).toBe('#/layers/coverage');
    const route = parseRoute(coverageHref);
    expect(route).toEqual({ name: 'coverage' });
    expect(routeTitle({ name: 'coverage' })).toBe('Trust coverage');
    expect(routeKey({ name: 'coverage' })).toBe('layers/coverage');
  });

  it('carries the switch in a search address without reading query text as it', () => {
    expect(searchHref('type:skill invoice', true)).toBe('#/search/type%3Askill%20invoice?verified');
    expect(parseRoute(searchHref('type:skill invoice', true))).toEqual({
      name: 'search',
      query: 'type:skill invoice',
      verified: true,
    });
    // Query text that spells the mark arrives encoded and stays query text.
    expect(parseRoute(searchHref('what?verified'))).toEqual({
      name: 'search',
      query: 'what?verified',
      verified: false,
    });
    expect(routeKey({ name: 'search', query: 'a', verified: true })).not.toBe(
      routeKey({ name: 'search', query: 'a', verified: false }),
    );
  });

  it('opens the page from the panel and keeps the Layers row current', async () => {
    stubRegistry({
      '/v1/ui/session': {
        body: {
          identity_provider_configured: false,
          public_mode: false,
          browser_auth: { enabled: false },
          layer_capabilities: {},
        },
      },
      '/v1/attestation_coverage': { body: report() },
      '/v1/layers': { body: { layers: modes } },
      '/v1/load_domain': { body: { path: '', subdomains: [], notable: [] } },
      '/v1/catalog': { body: { ids: [] } },
    });
    window.history.replaceState(null, '', coverageHref);
    render(<App />);
    await screen.findAllByTestId('coverage-row');
    expect(document.title).toBe('Trust coverage · Podium');
    const nav = screen.getByRole('navigation', { name: 'Sections' });
    expect(within(nav).getByRole('link', { name: /Layers/ }).getAttribute('aria-current')).toBe('page');
    expect(within(screen.getByRole('navigation', { name: 'Breadcrumb' })).getByRole('link').getAttribute('href')).toBe(
      '#/layers',
    );
  });

  it('is linked from the layer panel', async () => {
    stubRegistry({ '/v1/layers': { body: { layers: modes } } });
    render(
      <LayerPanel
        subject=""
        caps={{ manage_any_layer: false }}
        postureAnswered
        publicMode={false}
        readOnly={false}
        onCatalogChange={() => undefined}
        onReach={() => undefined}
      />,
    );
    const link = await screen.findByTestId('coverage-link');
    expect(link.textContent).toBe('Trust coverage');
    expect(link.getAttribute('href')).toBe(coverageHref);
  });
});
