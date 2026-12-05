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

/** cursorReads is the cursor of every next-page read the page issued. */
function cursorReads(): string[] {
  return listings()
    .map((q) => q.get('cursor'))
    .filter((c): c is string => c !== null);
}

/** inReach is whether the sentinel under the last row lies within the
 * observer's root margin, which a test sets in place of scrolling. jsdom has
 * no IntersectionObserver and no layout. */
let inReach = false;

/** FakeObserver stands in for IntersectionObserver. Like a browser's, it
 * reports the target's state on its first callback after observe, and a test
 * reports later changes through reach and leave. */
class FakeObserver {
  static live = new Set<FakeObserver>();
  static built: FakeObserver[] = [];
  readonly options: IntersectionObserverInit | undefined;
  private readonly callback: IntersectionObserverCallback;
  private target: Element | null = null;

  constructor(callback: IntersectionObserverCallback, options?: IntersectionObserverInit) {
    this.callback = callback;
    this.options = options;
    FakeObserver.built.push(this);
  }

  observe(target: Element): void {
    this.target = target;
    FakeObserver.live.add(this);
    queueMicrotask(() => {
      this.report();
    });
  }

  unobserve(): void {
    FakeObserver.live.delete(this);
  }

  disconnect(): void {
    FakeObserver.live.delete(this);
  }

  takeRecords(): IntersectionObserverEntry[] {
    return [];
  }

  report(): void {
    if (!FakeObserver.live.has(this) || this.target === null) {
      return;
    }
    const entry = { isIntersecting: inReach, target: this.target } as IntersectionObserverEntry;
    this.callback([entry], this as unknown as IntersectionObserver);
  }
}

/** reach brings the sentinel within the margin, as scrolling to within a
 * screen of the last row does. */
async function reach(): Promise<void> {
  inReach = true;
  await act(async () => {
    for (const observer of [...FakeObserver.live]) {
      observer.report();
    }
    await Promise.resolve();
  });
}

beforeEach(() => {
  requests = [];
  invalidateDomainReads();
  window.history.replaceState(null, '', '#/');
  inReach = false;
  FakeObserver.live.clear();
  FakeObserver.built = [];
  vi.stubGlobal('IntersectionObserver', FakeObserver);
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
    // Spec: §13.10 — the cell carries the floor that holds the 32-character
    // name and its layer mark (index.css, layout.test.ts).
    expect((name.closest('td') as HTMLElement).className).toContain('artifact-cell');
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

  // Spec: §13.10 — the table reads 25 rows at a time, and when the reader
  // scrolls to within one screen of its last row it reads the next page with
  // the response's cursor and adds its rows, offering no control that reads
  // the next page. It states how many of the matched artifacts it shows.
  it('reads the next page when the reader scrolls to within a screen of the last row', async () => {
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
    expect(screen.queryByRole('button', { name: /^Show the next/ })).toBeNull();
    // The sentinel is out of reach, so nothing more is read.
    await waitFor(() => {
      expect(FakeObserver.live.size).toBe(1);
    });
    expect([...FakeObserver.live][0].options?.rootMargin).toBe('0px 0px 100% 0px');
    expect(cursorReads()).toEqual([]);
    await reach();
    await within(table()).findByRole('link', { name: 'a29' });
    expect(cursorReads()).toEqual(['25']);
    expect(lastListing().get('limit')).toBe('25');
    expect(within(table()).getAllByRole('link')).toHaveLength(30);
    expect(screen.getByTestId('domain-table-count').textContent).toBe('Showing 30 of 30');
    // The list ended, so the sentinel and its observer are gone.
    expect(screen.queryByTestId('domain-table-sentinel')).toBeNull();
    expect(FakeObserver.live.size).toBe(0);
  });

  // Spec: §13.10 — the table reads one page at a time: while a page read is in
  // flight it states below its last row that it is loading and starts no
  // other read.
  it('reads one page at a time and states the read in flight', async () => {
    const rows = artifactsOf('big', 60);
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
    // sent records each next-page read as it leaves, before its answer.
    const sent: string[] = [];
    fetchStub.mockImplementation((input: RequestInfo | URL, init?: RequestInit) => {
      const url = new URL(String(input), 'http://registry.test');
      const cursor = url.searchParams.get('cursor');
      if (cursor !== null) {
        sent.push(cursor);
      }
      return cursor === '25' ? held.then(() => plain(input, init)) : plain(input, init);
    });
    await openPage(domainHref('big'));
    await within(table()).findByRole('link', { name: 'a24' });
    await waitFor(() => {
      expect(FakeObserver.live.size).toBe(1);
    });
    const observer = [...FakeObserver.live][0];
    inReach = true;
    await act(async () => {
      observer.report();
      observer.report();
      observer.report();
      await Promise.resolve();
    });
    const loading = await screen.findByTestId('domain-table-loading');
    expect(loading.textContent).toBe('Loading more artifacts…');
    expect(loading.getAttribute('role')).toBe('status');
    // The line stands below the last row.
    expect(table().compareDocumentPosition(loading) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    await reach();
    expect(sent).toEqual(['25']);
    // No observer watches while the read is in flight.
    expect(FakeObserver.live.size).toBe(0);
    inReach = false;
    await act(async () => {
      release();
      await held;
    });
    await within(table()).findByRole('link', { name: 'a49' });
    expect(screen.queryByTestId('domain-table-loading')).toBeNull();
    expect(sent).toEqual(['25']);
  });

  // Spec: §13.10 — a first page too short to fill the screen leaves the
  // sentinel in reach, so the table keeps reading until it leaves the margin
  // or the list ends, one page at a time, and stops there.
  it('keeps filling a short first page until the list ends, and then stops', async () => {
    const rows = artifactsOf('big', 60);
    stubRegistry({
      '/v1/load_domain': { body: { path: 'big', subdomains: [], notable: [] } },
      '/v1/catalog': { body: { ids: rows.map((r) => r.id) } },
      '/v1/domain_artifacts': listingAnswer('big', rows, rows),
      '/v1/usage': usageEmpty,
    });
    inReach = true;
    await openPage(domainHref('big'));
    await within(table()).findByRole('link', { name: 'a59' });
    expect(cursorReads()).toEqual(['25', '50']);
    expect(screen.getByTestId('domain-table-count').textContent).toBe('Showing 60 of 60');
    await act(async () => {
      await new Promise((resolve) => setTimeout(resolve, 20));
    });
    expect(cursorReads()).toEqual(['25', '50']);
  });

  // Spec: §13.10 — the fill stops once the sentinel leaves the margin, and a
  // page whose cursor is the one it was read with ends the list rather than
  // reading that page again in a loop.
  it('stops filling when the sentinel leaves the margin and on a repeated cursor', async () => {
    const rows = artifactsOf('big', 90);
    const answer = listingAnswer('big', rows, rows);
    let pages = 0;
    stubRegistry({
      '/v1/load_domain': { body: { path: 'big', subdomains: [], notable: [] } },
      '/v1/catalog': { body: { ids: rows.map((r) => r.id) } },
      '/v1/domain_artifacts': (url) => {
        if (url.searchParams.has('cursor')) {
          pages += 1;
          // The second page pushes the sentinel out of reach.
          inReach = false;
        }
        return answer(url);
      },
      '/v1/usage': usageEmpty,
    });
    inReach = true;
    await openPage(domainHref('big'));
    await within(table()).findByRole('link', { name: 'a49' });
    await act(async () => {
      await new Promise((resolve) => setTimeout(resolve, 20));
    });
    expect(pages).toBe(1);
    cleanup();
    requests = [];
    const stuck = listingAnswer('big', rows, rows);
    stubRegistry({
      '/v1/load_domain': { body: { path: 'big', subdomains: [], notable: [] } },
      '/v1/catalog': { body: { ids: rows.map((r) => r.id) } },
      '/v1/domain_artifacts': (url) => {
        const stub = stuck(url);
        const cursor = url.searchParams.get('cursor');
        if (cursor !== null) {
          (stub.body as { next_cursor: string | null }).next_cursor = cursor;
        }
        return stub;
      },
      '/v1/usage': usageEmpty,
    });
    inReach = true;
    await openPage(domainHref('big'));
    await within(table()).findByRole('link', { name: 'a49' });
    await act(async () => {
      await new Promise((resolve) => setTimeout(resolve, 20));
    });
    expect(cursorReads()).toEqual(['25']);
    expect(screen.queryByTestId('domain-table-sentinel')).toBeNull();
  });

  // Spec: §13.10 — without IntersectionObserver the table still grows as the
  // reader scrolls, with no next-page control: passive scroll and resize
  // listeners run the same within-one-screen check, once at once as well, so
  // a short first page fills.
  it('grows on scroll without IntersectionObserver', async () => {
    vi.stubGlobal('IntersectionObserver', undefined);
    const rows = artifactsOf('big', 60);
    stubRegistry({
      '/v1/load_domain': { body: { path: 'big', subdomains: [], notable: [] } },
      '/v1/catalog': { body: { ids: rows.map((r) => r.id) } },
      '/v1/domain_artifacts': listingAnswer('big', rows, rows),
      '/v1/usage': usageEmpty,
    });
    let sentinelTop = 5000;
    const rect = HTMLElement.prototype.getBoundingClientRect;
    const spy = vi.spyOn(HTMLElement.prototype, 'getBoundingClientRect').mockImplementation(function (this: HTMLElement) {
      if (this.dataset.testid === 'domain-table-sentinel') {
        return { top: sentinelTop, bottom: sentinelTop + 1, left: 0, right: 0, width: 0, height: 1, x: 0, y: sentinelTop, toJSON: () => ({}) } as DOMRect;
      }
      return rect.call(this);
    });
    try {
      await openPage(domainHref('big'));
      await within(table()).findByRole('link', { name: 'a24' });
      await act(async () => {
        window.dispatchEvent(new Event('scroll'));
        await Promise.resolve();
      });
      // The sentinel lies more than a screen below the viewport.
      expect(cursorReads()).toEqual([]);
      expect(screen.queryByRole('button', { name: /^Show/ })).toBeNull();
      sentinelTop = window.innerHeight + 100;
      await act(async () => {
        window.dispatchEvent(new Event('scroll'));
        await Promise.resolve();
      });
      await within(table()).findByRole('link', { name: 'a59' });
      // The sentinel stayed in reach, so the table read on to the end, one
      // page at a time, and stopped there.
      expect(cursorReads()).toEqual(['25', '50']);
      expect(screen.getByTestId('domain-table-count').textContent).toBe('Showing 60 of 60');
    } finally {
      spy.mockRestore();
    }
  });

  // Spec: §13.10 — "Try again" pressed from the keyboard keeps the reader's
  // place: when its page arrives, focus moves to the link of the first row the
  // page added; when the retry fails again, focus returns to the control. A
  // pointer press leaves focus alone.
  it('moves focus after a keyboard "Try again" to the first added row, or back to the control', async () => {
    const rows = artifactsOf('big', 30);
    let failures = 2;
    const answer = listingAnswer('big', rows, rows);
    stubRegistry({
      '/v1/load_domain': { body: { path: 'big', subdomains: [], notable: [] } },
      '/v1/catalog': { body: { ids: rows.map((r) => r.id) } },
      '/v1/domain_artifacts': (url) => {
        if (url.searchParams.has('cursor') && failures > 0) {
          failures -= 1;
          return { status: 503, body: { code: 'registry.unavailable', message: 'down' } };
        }
        return answer(url);
      },
      '/v1/usage': usageEmpty,
    });
    await openPage(domainHref('big'));
    await within(table()).findByRole('link', { name: 'a24' });
    await reach();
    inReach = false;
    const first = await screen.findByRole('button', { name: 'Try again' });
    first.focus();
    // A keyboard activation fires a click whose detail is 0.
    await act(async () => {
      fireEvent.click(first, { detail: 0 });
    });
    const again = await screen.findByRole('button', { name: 'Try again' });
    await waitFor(() => {
      expect(document.activeElement).toBe(again);
    });
    await act(async () => {
      fireEvent.click(again, { detail: 0 });
    });
    const added = await within(table()).findByRole('link', { name: 'a25' });
    await waitFor(() => {
      expect(document.activeElement).toBe(added);
    });
  });

  it.each([
    ['a pointer released on the control', (button: HTMLElement) => {
      fireEvent.pointerDown(button);
      fireEvent.pointerUp(button);
      fireEvent.click(button, { detail: 1 });
    }],
    ['a click that names a mouse as its pointer', (button: HTMLElement) => {
      const click = new MouseEvent('click', { bubbles: true, cancelable: true, detail: 1 });
      Object.defineProperty(click, 'pointerType', { value: 'mouse' });
      fireEvent(button, click);
    }],
  ])('leaves focus alone after "Try again" pressed by %s', async (_name, activate) => {
    const rows = artifactsOf('big', 30);
    let failures = 1;
    const answer = listingAnswer('big', rows, rows);
    stubRegistry({
      '/v1/load_domain': { body: { path: 'big', subdomains: [], notable: [] } },
      '/v1/catalog': { body: { ids: rows.map((r) => r.id) } },
      '/v1/domain_artifacts': (url) => {
        if (url.searchParams.has('cursor') && failures > 0) {
          failures -= 1;
          return { status: 503, body: { code: 'registry.unavailable', message: 'down' } };
        }
        return answer(url);
      },
      '/v1/usage': usageEmpty,
    });
    await openPage(domainHref('big'));
    await within(table()).findByRole('link', { name: 'a24' });
    await reach();
    inReach = false;
    const button = await screen.findByRole('button', { name: 'Try again' });
    await act(async () => {
      activate(button);
    });
    const added = await within(table()).findByRole('link', { name: 'a25' });
    await act(async () => {
      await new Promise((resolve) => setTimeout(resolve, 20));
    });
    expect(document.activeElement).not.toBe(added);
  });


  // An assistive tool that activates "Try again" sends a full click, whose
  // detail is 1 as a pointer's is, with no pointer released on the control.
  // A touch swipe that starts on the control ends in pointercancel, and a
  // mouse press released outside it ends with no pointerup on it; neither
  // leaves a pointer press behind for a later assistive click. A click the
  // browser delivers as a pointer event names its input, and an empty
  // pointerType is a key or an assistive activation.
  it.each([
    ['an assistive full click', (button: HTMLElement) => {
      fireEvent.click(button, { detail: 1 });
    }],
    ['an assistive click after a touch swipe that started on the control', async (button: HTMLElement) => {
      fireEvent.pointerDown(button, { pointerType: 'touch' });
      fireEvent.pointerCancel(button, { pointerType: 'touch' });
      await new Promise((resolve) => setTimeout(resolve, 0));
      fireEvent.click(button, { detail: 1 });
    }],
    ['an assistive click after a mouse press released outside the control', async (button: HTMLElement) => {
      fireEvent.pointerDown(button, { pointerType: 'mouse' });
      fireEvent.pointerUp(document.body, { pointerType: 'mouse' });
      await new Promise((resolve) => setTimeout(resolve, 0));
      fireEvent.click(button, { detail: 1 });
    }],
    ['an assistive click a task after a pointer was released on the control', async (button: HTMLElement) => {
      fireEvent.pointerUp(button, { pointerType: 'mouse' });
      await new Promise((resolve) => setTimeout(resolve, 0));
      fireEvent.click(button, { detail: 1 });
    }],
    ['a click whose pointerType is empty', (button: HTMLElement) => {
      const click = new MouseEvent('click', { bubbles: true, cancelable: true, detail: 1 });
      Object.defineProperty(click, 'pointerType', { value: '' });
      fireEvent(button, click);
    }],
  ])('moves focus to the first added row after %s on "Try again"', async (_name, activate) => {
    const rows = artifactsOf('big', 30);
    let failures = 1;
    const answer = listingAnswer('big', rows, rows);
    stubRegistry({
      '/v1/load_domain': { body: { path: 'big', subdomains: [], notable: [] } },
      '/v1/catalog': { body: { ids: rows.map((r) => r.id) } },
      '/v1/domain_artifacts': (url) => {
        if (url.searchParams.has('cursor') && failures > 0) {
          failures -= 1;
          return { status: 503, body: { code: 'registry.unavailable', message: 'down' } };
        }
        return answer(url);
      },
      '/v1/usage': usageEmpty,
    });
    await openPage(domainHref('big'));
    await within(table()).findByRole('link', { name: 'a24' });
    await reach();
    inReach = false;
    const button = await screen.findByRole('button', { name: 'Try again' });
    button.focus();
    await act(async () => {
      await activate(button);
    });
    const added = await within(table()).findByRole('link', { name: 'a25' });
    await waitFor(() => {
      expect(document.activeElement).toBe(added);
    });
  });

  // Spec: §13.10 — when a page adds rows, the page announces the number of
  // artifacts the table shows to assistive technology.
  it('announces the shown count through a polite live region when a page adds rows', async () => {
    const rows = artifactsOf('big', 30);
    stubRegistry({
      '/v1/load_domain': { body: { path: 'big', subdomains: [], notable: [] } },
      '/v1/catalog': { body: { ids: rows.map((r) => r.id) } },
      '/v1/domain_artifacts': listingAnswer('big', rows, rows),
      '/v1/usage': usageEmpty,
    });
    await openPage(domainHref('big'));
    await within(table()).findByRole('link', { name: 'a24' });
    const region = screen.getByTestId('domain-table-announcement');
    expect(region.getAttribute('role')).toBe('status');
    expect(region.getAttribute('aria-live')).toBe('polite');
    expect(region.textContent).toBe('');
    await reach();
    await within(table()).findByRole('link', { name: 'a29' });
    expect(region.textContent).toBe('Showing 30 of 30 artifacts.');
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
    await reach();
    await within(table()).findByRole('link', { name: 'a29' });
    inReach = false;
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

  // Spec: §13.10 (Domain browser) — the table's count reaches a reader who
  // cannot see it: a change of the filter announces the rows shown and the
  // rows matched through the live region, "0 of 0" included.
  it('announces the count through the live region when the filter changes', async () => {
    const rows = artifactsOf('big', 30);
    stubRegistry({
      '/v1/load_domain': { body: { path: 'big', subdomains: [], notable: [] } },
      '/v1/catalog': { body: { ids: rows.map((r) => r.id) } },
      '/v1/domain_artifacts': listingAnswer('big', rows, rows),
      '/v1/usage': usageEmpty,
    });
    await openPage(domainHref('big'));
    await within(table()).findByRole('link', { name: 'a24' });
    const region = screen.getByTestId('domain-table-announcement');
    expect(region.textContent).toBe('');
    fireEvent.change(screen.getByLabelText('Filter by ID, name, or tag'), { target: { value: 'a2' } });
    await waitFor(() => {
      expect(region.textContent).toBe('Showing 10 of 10 artifacts.');
    });
    fireEvent.change(screen.getByLabelText('Filter by ID, name, or tag'), { target: { value: 'zzz' } });
    await waitFor(() => {
      expect(region.textContent).toBe('Showing 0 of 0 artifacts.');
    });
    fireEvent.change(screen.getByLabelText('Filter by ID, name, or tag'), { target: { value: '' } });
    await waitFor(() => {
      expect(region.textContent).toBe('Showing 25 of 30 artifacts.');
    });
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

  // Spec: §13.10 (Usage), §8.7 — every row of a list longer than one usage
  // read can name gets the figure the report answered for it, and a row is
  // never drawn as 0 before its read answered.
  it('states the read loads of a row past the 500th', async () => {
    const rows = artifactsOf('bulk', 520);
    const reads: string[][] = [];
    stubRegistry({
      '/v1/load_domain': { body: { path: 'bulk', subdomains: [], notable: [] } },
      '/v1/catalog': { body: { ids: rows.map((r) => r.id) } },
      '/v1/domain_artifacts': (url) => {
        // One page holds the whole domain, so a single answer puts 520 rows
        // on screen at once.
        url.searchParams.set('limit', '600');
        return listingAnswer('bulk', rows, rows)(url);
      },
      '/v1/usage': (_url, body) => {
        const named = (JSON.parse(body) as { artifacts: string[] }).artifacts;
        reads.push(named);
        const answered = named.filter((id) => id === 'bulk/a510' || id === 'bulk/a07');
        return {
          body: {
            artifacts: answered.map((id) => ({ artifact_id: id, type: 'skill', layer: 'org', loads: id === 'bulk/a510' ? 5 : 2, syncs: 0, search_hits: 0 })),
            next_cursor: null,
          },
        };
      },
    });
    await openPage(domainHref('bulk'));
    const late = (await within(table()).findByRole('link', { name: 'a510' })).closest('tr') as HTMLElement;
    const loads = () => late.querySelectorAll('td')[3];
    await waitFor(() => {
      expect(loads().textContent).toBe('5');
    });
    expect(reads.flat()).toContain('bulk/a510');
    expect(new Set(reads.flat()).size).toBe(520);
    for (const named of reads) {
      expect(named.length).toBeLessThanOrEqual(500);
    }
  });

  // Spec: §13.10 (Usage) — the figures are read for the artifacts on screen,
  // so a page added by scrolling reads its own rows alone, and the rows
  // already shown keep their figures while it is read.
  it('reads the usage of an added page alone and keeps the shown figures', async () => {
    const rows = artifactsOf('big', 30);
    const reads: string[][] = [];
    let release: () => void = () => undefined;
    const held = new Promise<void>((resolve) => {
      release = resolve;
    });
    stubRegistry({
      '/v1/load_domain': { body: { path: 'big', subdomains: [], notable: [] } },
      '/v1/catalog': { body: { ids: rows.map((r) => r.id) } },
      '/v1/domain_artifacts': listingAnswer('big', rows, rows),
      '/v1/usage': (_url, body) => {
        const named = (JSON.parse(body) as { artifacts: string[] }).artifacts;
        reads.push(named);
        return {
          body: {
            artifacts: named.map((id) => ({ artifact_id: id, type: 'skill', layer: 'org', loads: 7, syncs: 0, search_hits: 0 })),
            next_cursor: null,
          },
        };
      },
    });
    const fetchStub = globalThis.fetch as unknown as ReturnType<typeof vi.fn>;
    const plain = fetchStub.getMockImplementation() as (input: RequestInfo | URL, init?: RequestInit) => Promise<Response>;
    fetchStub.mockImplementation((input: RequestInfo | URL, init?: RequestInit) => {
      const url = new URL(String(input), 'http://registry.test');
      // The second usage read, the added page's, is held so the test can look
      // at the rows already shown while it is in flight.
      return url.pathname === '/v1/usage' && reads.length >= 1 ? held.then(() => plain(input, init)) : plain(input, init);
    });
    await openPage(domainHref('big'));
    const firstRow = (await within(table()).findByRole('link', { name: 'a00' })).closest('tr') as HTMLElement;
    await waitFor(() => {
      expect(firstRow.querySelectorAll('td')[3].textContent).toBe('7');
    });
    await reach();
    inReach = false;
    await within(table()).findByRole('link', { name: 'a29' });
    expect(firstRow.querySelector('[aria-busy="true"]')).toBeNull();
    expect(firstRow.querySelectorAll('td')[3].textContent).toBe('7');
    const added = within(table()).getByRole('link', { name: 'a29' }).closest('tr') as HTMLElement;
    expect(added.querySelector('[aria-busy="true"]')).not.toBeNull();
    await act(async () => {
      release();
      await held;
    });
    await waitFor(() => {
      expect(added.querySelectorAll('td')[3].textContent).toBe('7');
    });
    expect(reads).toHaveLength(2);
    expect(reads[0]).toEqual(rows.slice(0, 25).map((r) => r.id));
    expect(reads[1]).toEqual(rows.slice(25).map((r) => r.id));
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

  // Spec: §13.10 — a failed next-page read is stated below the rows the table
  // already shows, which stay, with a control that reads that page again.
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
    await reach();
    const alert = await screen.findByRole('alert');
    expect(alert.textContent).toBe('The next artifacts did not load.');
    expect(table().compareDocumentPosition(alert) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    expect(within(table()).getAllByRole('link')).toHaveLength(25);
    // A failed page is not read again on its own, though the sentinel stays
    // in reach: the reader's control retries it.
    await act(async () => {
      await new Promise((resolve) => setTimeout(resolve, 20));
    });
    expect(cursorReads()).toEqual(['25']);
    fail = false;
    await act(async () => {
      fireEvent.click(screen.getByRole('button', { name: 'Try again' }));
    });
    await within(table()).findByRole('link', { name: 'a29' });
    expect(cursorReads()).toEqual(['25', '25']);
    expect(screen.queryByRole('alert')).toBeNull();
  });

  // Spec: §13.10 — a change of the order reads the table from its first page,
  // so a page read in flight for the old order is dropped rather than
  // appended.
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
    await reach();
    expect(await screen.findByTestId('domain-table-loading')).toBeTruthy();
    inReach = false;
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
    expect(screen.getByTestId('domain-table-count').textContent).toBe('Showing 25 of 30');
    expect(screen.getByTestId('domain-table-announcement').textContent).toBe('');
  });
});
