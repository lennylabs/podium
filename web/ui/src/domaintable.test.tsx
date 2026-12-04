// The domain table: the one table of a domain's artifacts on every domain
// page. Each case drives the page through its own API calls against a stubbed
// registry and asserts what the page sent and what it renders, because every
// row, count, and order the table states is what the §7.3.6 domain listing
// answered.
//
// Spec: §13.10 (Domain browser, Usage), §7.3.6 (Domain listing)

import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { App } from './App';
import { invalidateDomainReads } from './api';
import { artifactHref, domainHref } from './route';

import './index.css';

interface Stub {
  status?: number;
  body?: unknown;
  /** text is a response body that is not an envelope. */
  text?: string;
  rejects?: boolean;
  hangs?: boolean;
}

type Answer = Stub | ((url: URL, body: string) => Stub);

let requests: { url: URL; body: string }[] = [];

function stubRegistry(answers: Record<string, Answer>): void {
  vi.stubGlobal(
    'fetch',
    vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
      const url = new URL(String(input), 'http://registry.test');
      const body = typeof init?.body === 'string' ? init.body : '';
      requests.push({ url, body });
      const answer = answers[url.pathname];
      const stub: Stub =
        answer === undefined
          ? { status: 404, body: { code: 'registry.not_found', message: 'no stub' } }
          : typeof answer === 'function'
            ? answer(url, body)
            : answer;
      if (stub.rejects === true) {
        return Promise.reject(new TypeError('Failed to fetch'));
      }
      if (stub.hangs === true) {
        return new Promise<Response>(() => undefined);
      }
      return Promise.resolve(
        new Response(stub.text ?? JSON.stringify(stub.body ?? {}), {
          status: stub.status ?? 200,
          headers: { 'content-type': stub.text === undefined ? 'application/json' : 'text/plain' },
        }),
      );
    }),
  );
}

/** listings is the query of every domain listing read the page issued. */
function listings(): URLSearchParams[] {
  return requests.filter((r) => r.url.pathname === '/v1/domain_artifacts').map((r) => r.url.searchParams);
}

function lastListing(): URLSearchParams {
  const all = listings();
  return all[all.length - 1];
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

interface Row {
  id: string;
  domain?: string;
  type?: string;
  version?: string;
  description?: string;
  layer?: string;
  featured?: boolean;
  folded_from?: string;
}

/** artifactsOf builds n rows named `<path>/a<i>`. */
function artifactsOf(path: string, n: number, from = 0): Row[] {
  return Array.from({ length: n }, (_, i) => ({ id: `${path}/a${String(i + from).padStart(2, '0')}` }));
}

/** listingAnswer answers the listing from a direct set and a subtree set,
 * honoring include_subdomains, query, and cursor the way the registry does:
 * the cursor is the index the next page starts at. */
function listingAnswer(path: string, direct: Row[], subtree: Row[]): (url: URL) => Stub {
  return (url) => {
    const sub = url.searchParams.get('include_subdomains') === 'true';
    const set = (sub ? subtree : direct).map((row) => ({
      type: 'skill',
      version: '1.0.0',
      description: `about ${row.id}`,
      tags: [],
      domain: path,
      ...row,
    }));
    const query = url.searchParams.get('query') ?? '';
    const matched = set.filter((row) => row.id.includes(query));
    const limit = Number(url.searchParams.get('limit') ?? '50');
    const start = Number(url.searchParams.get('cursor') ?? '0');
    const page = matched.slice(start, start + limit);
    return {
      body: {
        path,
        include_subdomains: sub,
        direct_count: direct.length,
        subtree_count: subtree.length,
        matched: matched.length,
        artifacts: page,
        next_cursor: start + limit < matched.length ? String(start + limit) : null,
      },
    };
  };
}

const usageEmpty: Stub = { body: { artifacts: [], next_cursor: null } };

/** apDomain is finance/ap with two subdomains: three artifacts of its own and
 * two more in its subdomains, one in accruals and one deeper in approvals. */
function apStubs(extra: Record<string, Answer> = {}): Record<string, Answer> {
  const direct: Row[] = [
    { id: 'finance/ap/pay-invoice', layer: 'team-finance', featured: true },
    { id: 'finance/ap/vendor-lookup' },
    { id: 'finance/ap/accruals/post', folded_from: 'accruals' },
  ];
  const subtree: Row[] = [
    { id: 'finance/ap/pay-invoice', layer: 'team-finance', featured: true },
    { id: 'finance/ap/vendor-lookup' },
    { id: 'finance/ap/accruals/post', domain: 'finance/ap/accruals' },
    { id: 'finance/ap/approvals/route/send', domain: 'finance/ap/approvals/route' },
    { id: 'shared/regex/iban', domain: 'finance/ap/approvals/route' },
  ];
  return {
    '/v1/load_domain': {
      body: {
        path: 'finance/ap',
        subdomains: [
          { path: 'finance/ap/accruals', name: 'accruals' },
          { path: 'finance/ap/approvals', name: 'approvals' },
        ],
        // The page lists artifacts in the table alone, so a notable entry the
        // response carries is drawn nowhere.
        notable: [{ id: 'finance/ap/notable-only', type: 'skill' }],
      },
    },
    '/v1/catalog': { body: { ids: subtree.map((r) => r.id) } },
    '/v1/domain_artifacts': listingAnswer('finance/ap', direct, subtree),
    '/v1/usage': usageEmpty,
    ...extra,
  };
}

async function openPage(hash: string): Promise<HTMLElement> {
  window.history.replaceState(null, '', hash);
  render(<App />);
  const browser = await screen.findByLabelText('Domain browser');
  return browser;
}

function table(): HTMLElement {
  return screen.getByRole('table', { name: 'Artifacts' });
}

function headers(): string[] {
  return within(table())
    .getAllByRole('columnheader')
    .map((th) => (th.textContent ?? '').replace(/ [↑↓]$/, ''));
}

describe('the domain table', () => {
  // Spec: §13.10 (Domain browser) — the subdomains are tiles above one table,
  // the page lists artifacts nowhere else, and an address without the choice
  // reads "This domain".
  it('draws the subdomain tiles above one table and lists artifacts nowhere else', async () => {
    stubRegistry(apStubs());
    const browser = await openPage(domainHref('finance/ap'));
    await within(table()).findByRole('link', { name: 'pay-invoice' });
    const tiles = within(browser).getByRole('list', { name: 'Subdomains' });
    expect(tiles.compareDocumentPosition(table()) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    expect(within(browser).queryByText('notable-only')).toBeNull();
    expect(browser.querySelector('.artifact-list, .artifact-row, .subdomain-grid')).toBeNull();
    expect(lastListing().get('include_subdomains')).toBe('false');
    expect(lastListing().get('path')).toBe('finance/ap');
    expect(lastListing().get('limit')).toBe('25');
    expect(headers()).toEqual(['Artifact', 'Type', 'Version', 'Loads', 'Description']);
  });

  // Spec: §13.10 — the Artifact cell shows the outcome mark, "from" and the
  // layer, that the row's domain features the artifact, and the subdomain a
  // folded artifact came from, and every row links to the address that names
  // no layer and no version.
  it('marks the artifact cell and links each row to the bare address', async () => {
    stubRegistry(apStubs());
    await openPage(domainHref('finance/ap'));
    const pay = (await within(table()).findByRole('link', { name: 'pay-invoice' })).closest('tr') as HTMLElement;
    expect(within(pay).getByTestId('row-layer').textContent).toBe('from team-finance');
    expect(within(pay).getByText('★ CURATED')).toBeTruthy();
    const post = within(table()).getByRole('link', { name: 'accruals/post' }).closest('tr') as HTMLElement;
    expect(within(post).getByText('↑ FROM accruals')).toBeTruthy();
    expect(within(post).queryByTestId('row-layer')).toBeNull();
    for (const link of within(table()).getAllByRole('link')) {
      const id = link.getAttribute('title') ?? '';
      expect(link.getAttribute('href')).toBe(artifactHref(id));
    }
  });

  // Spec: §13.10 — each segment shows its count, the address carries the
  // choice, and "Including subdomains" adds a Domain column relative to the
  // page that shows no path for the page's own domain.
  it('switches between the two sets from a segmented control the address carries', async () => {
    stubRegistry(apStubs());
    await openPage(domainHref('finance/ap'));
    await within(table()).findByRole('link', { name: 'pay-invoice' });
    const control = screen.getByRole('group', { name: 'Artifacts listed' });
    const segments = within(control).getAllByRole('button');
    expect(segments.map((s) => s.textContent)).toEqual(['This domain 3', 'Including subdomains 5']);
    expect(segments[0].getAttribute('aria-pressed')).toBe('true');

    fireEvent.click(segments[1]);
    await waitFor(() => {
      expect(window.location.hash).toBe(domainHref('finance/ap', true));
    });
    await within(table()).findByRole('link', { name: 'shared/regex/iban' });
    expect(lastListing().get('include_subdomains')).toBe('true');
    expect(lastListing().has('cursor')).toBe(false);
    expect(headers()).toEqual(['Artifact', 'Domain', 'Type', 'Version', 'Loads', 'Description']);
    const domainOf = (name: string) =>
      within(within(table()).getByRole('link', { name }).closest('tr') as HTMLElement).getByTestId('row-domain').textContent;
    expect(domainOf('pay-invoice')).toBe('');
    expect(domainOf('post')).toBe('accruals');
    expect(domainOf('send')).toBe('approvals/route');
    // An artifact a subdomain imports is named by its whole ID.
    expect(domainOf('shared/regex/iban')).toBe('approvals/route');
    expect(within(screen.getByRole('group', { name: 'Artifacts listed' })).getAllByRole('button')[1].getAttribute('aria-pressed')).toBe('true');

    fireEvent.click(within(screen.getByRole('group', { name: 'Artifacts listed' })).getAllByRole('button')[0]);
    await waitFor(() => {
      expect(window.location.hash).toBe(domainHref('finance/ap'));
    });
    await waitFor(() => {
      expect(headers()).toEqual(['Artifact', 'Type', 'Version', 'Loads', 'Description']);
    });
    expect(lastListing().get('include_subdomains')).toBe('false');
  });

  // A name such as close-calendar stays on one line beside the Domain column,
  // a name past 32 characters breaks within that bound, and the Description cell takes the width
  // the other columns leave rather than asking for its own, so it truncates.
  it('keeps the artifact name on one line and lets the description take the rest', async () => {
    stubRegistry(apStubs());
    await openPage(domainHref('finance/ap', true));
    const name = await within(table()).findByRole('link', { name: 'pay-invoice' });
    expect(name.className).toContain('artifact-name');
    // The name takes its own width up to 32 characters, which keeps a name of
    // normal length on one line and lets a longer one break within the bound.
    const style = window.getComputedStyle(name);
    expect(style.display).toBe('inline-block');
    expect(style.width).toBe('max-content');
    expect(style.maxWidth).toBe('32ch');
    expect(style.overflowWrap).toBe('anywhere');
    const description = within(name.closest('tr') as HTMLElement).getByText('about finance/ap/pay-invoice').closest('td') as HTMLElement;
    const cell = window.getComputedStyle(description);
    expect(cell.width).toBe('100%');
    expect(['0', '0px']).toContain(cell.maxWidth);
    expect(window.getComputedStyle(description.querySelector('.clipped') as HTMLElement).maxWidth).toBe('none');
  });

  // Spec: §13.10 — an address that names "Including subdomains" opens on the
  // subtree set.
  it('opens on the subtree set from an address that names it', async () => {
    stubRegistry(apStubs());
    await openPage(domainHref('finance/ap', true));
    await within(table()).findByRole('link', { name: 'send' });
    expect(listings()[0].get('include_subdomains')).toBe('true');
    expect(headers()).toContain('Domain');
  });

  // Spec: §13.10 — where subtree_count equals direct_count the page draws no
  // segmented control and lists the direct set without a Domain column,
  // reading the listing again as the direct set where the address carries
  // "Including subdomains".
  it('draws no control and lists the direct set where the two counts are equal', async () => {
    const rows = artifactsOf('ops', 2);
    stubRegistry({
      '/v1/load_domain': { body: { path: 'ops', subdomains: [], notable: [] } },
      '/v1/catalog': { body: { ids: rows.map((r) => r.id) } },
      '/v1/domain_artifacts': listingAnswer('ops', rows, rows),
      '/v1/usage': usageEmpty,
    });
    await openPage(domainHref('ops', true));
    await within(table()).findByRole('link', { name: 'a00' });
    await waitFor(() => {
      expect(lastListing().get('include_subdomains')).toBe('false');
    });
    expect(listings()[0].get('include_subdomains')).toBe('true');
    expect(screen.queryByRole('group', { name: 'Artifacts listed' })).toBeNull();
    expect(headers()).toEqual(['Artifact', 'Type', 'Version', 'Loads', 'Description']);
    await within(table()).findByRole('link', { name: 'a01' });
  });

  // Spec: §13.10 — the table reads 25 rows at a time, a control below it
  // reads the next page with the response's cursor and adds its rows, and the
  // table states how many of the matched artifacts it shows.
  it('reads the next page with the cursor and states how many of matched it shows', async () => {
    const rows = artifactsOf('big', 30);
    stubRegistry({
      '/v1/load_domain': { body: { path: 'big', subdomains: [], notable: [] } },
      '/v1/catalog': { body: { ids: rows.map((r) => r.id) } },
      '/v1/domain_artifacts': listingAnswer('big', rows, rows),
      '/v1/usage': usageEmpty,
    });
    await openPage(domainHref('big'));
    await within(table()).findByRole('link', { name: 'a24' });
    expect(within(table()).getAllByRole('link')).toHaveLength(25);
    expect(screen.getByTestId('domain-table-count').textContent).toBe('Showing 25 of 30');
    fireEvent.click(screen.getByRole('button', { name: 'Show the next 5' }));
    await within(table()).findByRole('link', { name: 'a29' });
    expect(lastListing().get('cursor')).toBe('25');
    expect(lastListing().get('limit')).toBe('25');
    expect(within(table()).getAllByRole('link')).toHaveLength(30);
    expect(screen.getByTestId('domain-table-count').textContent).toBe('Showing 30 of 30');
    expect(screen.queryByRole('button', { name: /^Show the next/ })).toBeNull();
  });

  // Spec: §13.10 — each column header orders the table by the listing's sort
  // key for that column, Artifact by id, in either order, and a change of the
  // order reads the table from its first page.
  it('orders the table from every header in either direction', async () => {
    stubRegistry(apStubs());
    await openPage(domainHref('finance/ap', true));
    await within(table()).findByRole('link', { name: 'send' });
    const press = (label: string) => {
      const th = within(table())
        .getAllByRole('columnheader')
        .find((h) => (h.textContent ?? '').startsWith(label)) as HTMLElement;
      fireEvent.click(within(th).getByRole('button'));
    };
    const expected: [string, string, string][] = [
      ['Artifact', 'id', 'desc'],
      ['Domain', 'domain', 'asc'],
      ['Domain', 'domain', 'desc'],
      ['Type', 'type', 'asc'],
      ['Version', 'version', 'asc'],
      ['Loads', 'loads', 'desc'],
      ['Loads', 'loads', 'asc'],
      ['Description', 'description', 'asc'],
      ['Artifact', 'id', 'asc'],
    ];
    expect(lastListing().get('sort')).toBe('id');
    expect(lastListing().get('order')).toBe('asc');
    for (const [label, sort, order] of expected) {
      press(label);
      await waitFor(() => {
        expect([lastListing().get('sort'), lastListing().get('order')]).toEqual([sort, order]);
      });
      expect(lastListing().has('cursor')).toBe(false);
      const th = within(table())
        .getAllByRole('columnheader')
        .find((h) => (h.textContent ?? '').startsWith(label)) as HTMLElement;
      expect(th.getAttribute('aria-sort')).toBe(order === 'asc' ? 'ascending' : 'descending');
      await within(table()).findByRole('link', { name: 'send' });
    }
  });

  // Spec: §13.10 — the filter sends its text as the listing's query, and a
  // change of the filter reads the table from its first page.
  it('sends the filter as the query and reads from the first page', async () => {
    const rows = artifactsOf('big', 30);
    stubRegistry({
      '/v1/load_domain': { body: { path: 'big', subdomains: [], notable: [] } },
      '/v1/catalog': { body: { ids: rows.map((r) => r.id) } },
      '/v1/domain_artifacts': listingAnswer('big', rows, rows),
      '/v1/usage': usageEmpty,
    });
    await openPage(domainHref('big'));
    await within(table()).findByRole('link', { name: 'a24' });
    fireEvent.click(screen.getByRole('button', { name: 'Show the next 5' }));
    await within(table()).findByRole('link', { name: 'a29' });
    fireEvent.change(screen.getByLabelText('Filter by ID, name, or tag'), { target: { value: 'a2' } });
    await waitFor(() => {
      expect(lastListing().get('query')).toBe('a2');
    });
    expect(lastListing().has('cursor')).toBe(false);
    await waitFor(() => {
      expect(screen.getByTestId('domain-table-count').textContent).toBe('Showing 10 of 10');
    });
    expect(within(table()).queryByRole('link', { name: 'a29' })).toBeTruthy();
    expect(within(table()).queryByRole('link', { name: 'a10' })).toBeNull();
    fireEvent.change(screen.getByLabelText('Filter by ID, name, or tag'), { target: { value: 'zzz' } });
    expect(await within(table()).findByText('Nothing matched')).toBeTruthy();
  });

  // Spec: §13.10 (Usage) — the Loads column shows each row's loads for the
  // last 30 days, read in one request for the rows on screen without
  // copy_layer.
  it('reads the loads of the rows on screen without copy_layer', async () => {
    stubRegistry(
      apStubs({
        '/v1/usage': {
          body: {
            artifacts: [{ artifact_id: 'finance/ap/pay-invoice', type: 'skill', layer: 'team-finance', loads: 1234, syncs: 3, search_hits: 0 }],
            next_cursor: null,
          },
        },
      }),
    );
    await openPage(domainHref('finance/ap'));
    const pay = (await within(table()).findByRole('link', { name: 'pay-invoice' })).closest('tr') as HTMLElement;
    await waitFor(() => {
      expect(within(pay).getByText('1,234')).toBeTruthy();
    });
    const vendor = within(table()).getByRole('link', { name: 'vendor-lookup' }).closest('tr') as HTMLElement;
    expect(vendor.textContent).toContain('0');
    const reads = requests.filter((r) => r.url.pathname === '/v1/usage').map((r) => JSON.parse(r.body) as Record<string, unknown>);
    expect(reads.length).toBeGreaterThan(0);
    for (const read of reads) {
      expect(read.copy_layer).toBeUndefined();
      expect(read.days).toBe(30);
    }
    expect(reads[reads.length - 1].artifacts).toEqual([
      'finance/ap/pay-invoice',
      'finance/ap/vendor-lookup',
      'finance/ap/accruals/post',
    ]);
  });

  // Spec: §13.10 (Usage) — a usage read that fails leaves the figures out
  // without an error.
  it('leaves the loads out without an error when the usage read fails', async () => {
    stubRegistry(apStubs({ '/v1/usage': { status: 503, body: { code: 'registry.unavailable', message: 'down' } } }));
    await openPage(domainHref('finance/ap'));
    const pay = (await within(table()).findByRole('link', { name: 'pay-invoice' })).closest('tr') as HTMLElement;
    await waitFor(() => {
      expect(pay.querySelector('[aria-busy="true"]')).toBeNull();
    });
    expect(screen.queryByRole('alert')).toBeNull();
    expect(headers()).toContain('Loads');
  });

  // Spec: §13.10 — a refusal of the listing read is stated in place of the
  // table as a sentence followed by its §6.10 code, and the subdomain tiles
  // stay on the page.
  it('states a refused listing read with its code in place of the table and keeps the tiles', async () => {
    stubRegistry(
      apStubs({
        '/v1/domain_artifacts': { status: 404, body: { code: 'domain.not_found', message: 'domain.not_found: finance/ap' } },
      }),
    );
    const browser = await openPage(domainHref('finance/ap'));
    const failure = await screen.findByTestId('domain-table-failure');
    expect(failure.getAttribute('role')).toBe('alert');
    expect(failure.textContent).toBe('The registry refused to list the artifacts of this domain. domain.not_found');
    expect(screen.queryByRole('table', { name: 'Artifacts' })).toBeNull();
    expect(within(browser).getByRole('list', { name: 'Subdomains' })).toBeTruthy();
    expect(within(browser).queryByTestId('domain-failed')).toBeNull();
  });

  // Spec: §13.10 — a failure is stated the same way, and a response that
  // carries no envelope states no code.
  it('states a failed listing read, with the code only where an envelope carried one', async () => {
    stubRegistry(apStubs({ '/v1/domain_artifacts': { status: 502, text: 'bad gateway' } }));
    await openPage(domainHref('finance/ap'));
    const failure = await screen.findByTestId('domain-table-failure');
    expect(failure.textContent).toBe('The artifacts of this domain did not load.');
    cleanup();
    stubRegistry(apStubs({ '/v1/domain_artifacts': { status: 503, body: { code: 'registry.unavailable', message: 'down' } } }));
    await openPage(domainHref('finance/ap'));
    expect((await screen.findByTestId('domain-table-failure')).textContent).toBe(
      'The artifacts of this domain did not load. registry.unavailable',
    );
  });

  // A next page that fails is stated under the rows already shown, and the
  // control reads it again.
  it('states a failed next page and reads it again', async () => {
    const rows = artifactsOf('big', 30);
    let fail = true;
    const answer = listingAnswer('big', rows, rows);
    stubRegistry({
      '/v1/load_domain': { body: { path: 'big', subdomains: [], notable: [] } },
      '/v1/catalog': { body: { ids: rows.map((r) => r.id) } },
      '/v1/domain_artifacts': (url) => {
        if (url.searchParams.has('cursor') && fail) {
          return { status: 503, body: { code: 'registry.unavailable', message: 'down' } };
        }
        return answer(url);
      },
      '/v1/usage': usageEmpty,
    });
    await openPage(domainHref('big'));
    await within(table()).findByRole('link', { name: 'a24' });
    fireEvent.click(screen.getByRole('button', { name: 'Show the next 5' }));
    expect((await screen.findByRole('alert')).textContent).toBe('The next artifacts did not load.');
    expect(within(table()).getAllByRole('link')).toHaveLength(25);
    fail = false;
    await act(async () => {
      fireEvent.click(screen.getByRole('button', { name: 'Try again' }));
    });
    await within(table()).findByRole('link', { name: 'a29' });
  });

  // A page asked for before the order changed belongs to a list no longer on
  // screen, so it is dropped rather than appended.
  it('drops a next page asked for before the order changed', async () => {
    const rows = artifactsOf('big', 30);
    const answer = listingAnswer('big', rows, rows);
    let release: () => void = () => undefined;
    const held = new Promise<void>((resolve) => {
      release = resolve;
    });
    stubRegistry({
      '/v1/load_domain': { body: { path: 'big', subdomains: [], notable: [] } },
      '/v1/catalog': { body: { ids: rows.map((r) => r.id) } },
      '/v1/domain_artifacts': answer,
      '/v1/usage': usageEmpty,
    });
    const fetchStub = globalThis.fetch as unknown as ReturnType<typeof vi.fn>;
    const plain = fetchStub.getMockImplementation() as (input: RequestInfo | URL, init?: RequestInit) => Promise<Response>;
    fetchStub.mockImplementation((input: RequestInfo | URL, init?: RequestInit) => {
      const url = new URL(String(input), 'http://registry.test');
      return url.searchParams.has('cursor') ? held.then(() => plain(input, init)) : plain(input, init);
    });
    await openPage(domainHref('big'));
    await within(table()).findByRole('link', { name: 'a24' });
    fireEvent.click(screen.getByRole('button', { name: 'Show the next 5' }));
    const typeHeader = within(table())
      .getAllByRole('columnheader')
      .find((h) => (h.textContent ?? '').startsWith('Type')) as HTMLElement;
    fireEvent.click(within(typeHeader).getByRole('button'));
    await waitFor(() => {
      expect(lastListing().get('sort')).toBe('type');
    });
    await within(table()).findByRole('link', { name: 'a24' });
    await act(async () => {
      release();
      await held;
    });
    expect(within(table()).getAllByRole('link')).toHaveLength(25);
  });
});
