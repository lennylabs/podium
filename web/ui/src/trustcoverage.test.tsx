// Attestation across the catalog: the outcome badge on search results and
// domain rows, the search's "Verified only" switch, and the trust coverage
// page. Each case drives the surface through its own API calls against a
// stubbed registry and asserts what the page renders and what it sent,
// because every outcome the page states is what the registry served.
//
// Spec: §13.10, §7.2, §7.3.5

import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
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
import { TrustCoverage, failedShown, failedStep, modeWait } from './surfaces/TrustCoverage';

import stylesheet from './index.css?raw';

import './index.css';

interface Stub {
  status?: number;
  body?: unknown;
  /** hangs leaves the request unanswered. */
  hangs?: boolean;
  /** after holds the answer until the promise settles. */
  after?: Promise<void>;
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
      const response = () =>
        new Response(JSON.stringify(stub.body ?? {}), {
          status: stub.status ?? 200,
          headers: { 'content-type': 'application/json' },
        });
      return stub.after === undefined ? Promise.resolve(response()) : stub.after.then(response);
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

/** PointerEvent is absent from jsdom, so a pointer event a case fires
 * carries no pointer type. The stand-in carries the one the case names,
 * which is what the tooltip tells a tap from a mouse by. */
if (typeof window.PointerEvent === 'undefined') {
  class StandInPointerEvent extends MouseEvent {
    pointerType: string;
    constructor(type: string, init: PointerEventInit = {}) {
      super(type, init);
      this.pointerType = init.pointerType ?? '';
    }
  }
  (window as unknown as { PointerEvent: unknown }).PointerEvent = StandInPointerEvent;
}

describe('the outcome mark on a search result', () => {
  // Spec: §13.10 (Search). A verified outcome is an icon, and a failed one a
  // different icon followed by the word "Failed". The mark's accessible name
  // is the outcome and the tooltip text is its description.
  it('draws a shield for a verified result, a shield and "Failed" for a failed one, and nothing for an unchecked one', async () => {
    stubRegistry(searchStubs({ body: { total_matched: 3, results } }));
    searchSurface();
    await screen.findByRole('link', { name: 'finance/ap/pay-invoice' });

    const ok = within(rowOf('finance/ap/pay-invoice')).getByRole('button', { name: 'Verified at ingest' });
    expect(ok.querySelector('svg')).not.toBeNull();
    expect(ok.textContent).toBe('');
    expect(ok.className).toContain('outcome-mark-verified');
    expect(within(rowOf('finance/ap/pay-invoice')).getByRole('button', { name: 'Verified at ingest' })).toHaveProperty(
      'tagName',
      'BUTTON',
    );
    expect(ok.getAttribute('aria-describedby')).not.toBeNull();
    expect(document.getElementById(ok.getAttribute('aria-describedby') ?? '')?.textContent).toBe(
      'The registry checked this version against its layer’s trust policy when it ingested it.',
    );

    const bad = within(rowOf('ops/hooks/rotate-keys')).getByRole('button', { name: 'Attestation failed' });
    expect(bad.querySelector('svg')).not.toBeNull();
    expect(bad.textContent).toBe('Failed');
    expect(bad.className).toContain('outcome-mark-failed');
    const described = document.getElementById(bad.getAttribute('aria-describedby') ?? '');
    const tip = described?.closest('[role="tooltip"]');
    expect(tip?.textContent).toBe(
      'Attestation failed No accepted bundle of a required attestation lists this artifact. ingest.attestation_missing',
    );
    // The two marks differ in shape as well as colour.
    expect(ok.querySelectorAll('path')[1]?.getAttribute('d')).not.toBe(bad.querySelectorAll('path')[1]?.getAttribute('d'));
    // No native title stands in for the tooltip.
    expect(ok.closest('[title]')).toBeNull();

    // An unchecked result draws no mark at all, not a "Not checked" one.
    const unchecked = rowOf('finance/ap/match-po');
    expect(within(unchecked).queryByTestId('row-outcome')).toBeNull();
    expect(unchecked.textContent).not.toContain('Not checked');
  });

  // Spec: §13.10 (Search). Each mark is in the keyboard focus order, and its
  // tooltip opens on hover, on focus, and on a tap, stays open while the
  // pointer is over the mark or the tooltip or the mark holds the focus, and
  // closes on Escape and on a second tap.
  it('opens its tooltip on focus and closes it on Escape', async () => {
    stubRegistry(searchStubs({ body: { total_matched: 3, results } }));
    searchSurface();
    await screen.findByRole('link', { name: 'ops/hooks/rotate-keys' });
    const mark = within(rowOf('ops/hooks/rotate-keys')).getByRole('button', { name: 'Attestation failed' });
    const tip = document.getElementById(mark.getAttribute('aria-describedby') ?? '')?.closest(
      '[role="tooltip"]',
    ) as HTMLElement;
    expect(mark.tabIndex).toBe(0);
    expect(tip.hasAttribute('data-open')).toBe(false);
    expect(getComputedStyle(tip).visibility).toBe('hidden');
    fireEvent.focus(mark);
    expect(tip.hasAttribute('data-open')).toBe(true);
    expect(getComputedStyle(tip).visibility).toBe('visible');
    fireEvent.keyDown(document, { key: 'Escape' });
    expect(tip.hasAttribute('data-open')).toBe(false);
    // A dismissed tooltip stays closed while the focus stays, and opens again
    // on the next approach.
    fireEvent.blur(mark);
    fireEvent.focus(mark);
    expect(tip.hasAttribute('data-open')).toBe(true);
    fireEvent.blur(mark);
    expect(tip.hasAttribute('data-open')).toBe(false);
  });

  it('keeps its tooltip open while the pointer is over the mark or the tooltip', async () => {
    stubRegistry(searchStubs({ body: { total_matched: 3, results } }));
    searchSurface();
    await screen.findByRole('link', { name: 'finance/ap/pay-invoice' });
    const anchor = within(rowOf('finance/ap/pay-invoice')).getByTestId('row-outcome');
    const mark = within(anchor).getByRole('button');
    const tip = within(anchor).getByRole('tooltip', { hidden: true });
    fireEvent.pointerOver(mark, { pointerType: 'mouse' });
    expect(tip.hasAttribute('data-open')).toBe(true);
    // Leaving the mark for the tooltip crosses the gap between them, and the
    // tooltip holds through it.
    fireEvent.pointerOut(mark, { pointerType: 'mouse', relatedTarget: document.body });
    fireEvent.pointerOver(tip, { pointerType: 'mouse', relatedTarget: document.body });
    await new Promise((resolve) => setTimeout(resolve, 250));
    expect(tip.hasAttribute('data-open')).toBe(true);
    fireEvent.pointerOut(tip, { pointerType: 'mouse', relatedTarget: document.body });
    await waitFor(() => {
      expect(tip.hasAttribute('data-open')).toBe(false);
    });
    // A mouse press leaves the hover's tooltip open.
    fireEvent.pointerOver(mark, { pointerType: 'mouse' });
    fireEvent.pointerDown(mark, { pointerType: 'mouse' });
    fireEvent.click(mark);
    expect(tip.hasAttribute('data-open')).toBe(true);
  });

  it('opens its tooltip on a tap and closes it on a second tap or a tap elsewhere', async () => {
    stubRegistry(searchStubs({ body: { total_matched: 3, results } }));
    searchSurface();
    await screen.findByRole('link', { name: 'finance/ap/pay-invoice' });
    const anchor = within(rowOf('finance/ap/pay-invoice')).getByTestId('row-outcome');
    const mark = within(anchor).getByRole('button');
    const tip = within(anchor).getByRole('tooltip', { hidden: true });
    const tap = () => {
      fireEvent.pointerOver(mark, { pointerType: 'touch' });
      fireEvent.pointerDown(mark, { pointerType: 'touch' });
      fireEvent.click(mark);
    };
    tap();
    expect(tip.hasAttribute('data-open')).toBe(true);
    tap();
    expect(tip.hasAttribute('data-open')).toBe(false);
    tap();
    expect(tip.hasAttribute('data-open')).toBe(true);
    fireEvent.pointerDown(document.body, { pointerType: 'touch' });
    expect(tip.hasAttribute('data-open')).toBe(false);
  });

  // In Chromium a tap focuses the mark between the pointer's release and the
  // click, and the focus opens the tooltip before the click runs. The click
  // toggles from the state the press began in, so the first tap opens the
  // tooltip and the second closes it.
  it('opens its tooltip on the first tap when the tap focuses the mark before the click', async () => {
    stubRegistry(searchStubs({ body: { total_matched: 3, results } }));
    searchSurface();
    await screen.findByRole('link', { name: 'finance/ap/pay-invoice' });
    const anchor = within(rowOf('finance/ap/pay-invoice')).getByTestId('row-outcome');
    const mark = within(anchor).getByRole('button');
    const tip = within(anchor).getByRole('tooltip', { hidden: true });
    const tap = () => {
      fireEvent.pointerDown(mark, { pointerType: 'touch' });
      fireEvent.pointerUp(mark, { pointerType: 'touch' });
      // The focus commits before the click, as it does in the browser, where
      // the two arrive as separate tasks.
      if (document.activeElement !== mark) {
        act(() => {
          mark.focus();
        });
      }
      fireEvent.click(mark);
    };
    tap();
    expect(document.activeElement).toBe(mark);
    expect(tip.hasAttribute('data-open')).toBe(true);
    tap();
    expect(tip.hasAttribute('data-open')).toBe(false);
    tap();
    expect(tip.hasAttribute('data-open')).toBe(true);
  });

  // Spec: §13.10 (Search). The mark's accessible name is the outcome and the
  // tooltip's text is its description. A browser computes the description
  // from the whole of the element aria-describedby names, aria-hidden parts
  // included, so the case reads that element's own text: it holds the
  // sentence, and the code of a failure, and no repeat of the name.
  it('describes the mark by an element that holds its sentence alone', async () => {
    stubRegistry(searchStubs({ body: { total_matched: 3, results } }));
    searchSurface();
    await screen.findByRole('link', { name: 'finance/ap/pay-invoice' });
    const describedBy = (mark: HTMLElement) => document.getElementById(mark.getAttribute('aria-describedby') ?? '');
    const ok = within(rowOf('finance/ap/pay-invoice')).getByRole('button', { name: 'Verified at ingest' });
    const okText = describedBy(ok)?.textContent ?? '';
    expect(okText).toBe('The registry checked this version against its layer’s trust policy when it ingested it.');
    expect(okText).not.toContain('Verified at ingest');
    const bad = within(rowOf('ops/hooks/rotate-keys')).getByRole('button', { name: 'Attestation failed' });
    const badText = describedBy(bad)?.textContent ?? '';
    expect(badText).toBe('No accepted bundle of a required attestation lists this artifact. ingest.attestation_missing');
    expect(badText).not.toContain('Attestation failed');
    // The described element is inside the tooltip, which still draws the
    // head for the eye.
    expect(describedBy(bad)?.closest('[role="tooltip"]')?.querySelector('strong')?.textContent).toBe(
      'Attestation failed',
    );
  });

  // One tooltip is open at a time: pointing at a second mark closes the
  // tooltip of the mark that holds the focus.
  it('closes an open tooltip when another opens', async () => {
    stubRegistry(searchStubs({ body: { total_matched: 3, results } }));
    searchSurface();
    await screen.findByRole('link', { name: 'finance/ap/pay-invoice' });
    const first = within(rowOf('finance/ap/pay-invoice')).getByTestId('row-outcome');
    const second = within(rowOf('ops/hooks/rotate-keys')).getByTestId('row-outcome');
    fireEvent.focus(within(first).getByRole('button'));
    expect(within(first).getByRole('tooltip', { hidden: true }).hasAttribute('data-open')).toBe(true);
    fireEvent.pointerOver(within(second).getByRole('button'), { pointerType: 'mouse' });
    expect(within(second).getByRole('tooltip', { hidden: true }).hasAttribute('data-open')).toBe(true);
    expect(within(first).getByRole('tooltip', { hidden: true }).hasAttribute('data-open')).toBe(false);
    expect(document.querySelectorAll('.tooltip[data-open]')).toHaveLength(1);
  });

  // Spec: §13.10 (Search). The tooltip closes when its mark scrolls out of
  // view under the page's top bar, so an open tooltip never covers the bar,
  // and it opens again on the next focus of its mark.
  it('closes the tooltip of a mark scrolled out of view under the top bar, and reopens it on the next focus', async () => {
    stubRegistry(searchStubs({ body: { total_matched: 3, results } }));
    searchSurface();
    await screen.findByRole('link', { name: 'finance/ap/pay-invoice' });
    const anchor = within(rowOf('finance/ap/pay-invoice')).getByTestId('row-outcome');
    const mark = within(anchor).getByRole('button');
    const tip = within(anchor).getByRole('tooltip', { hidden: true });
    let top = 300;
    vi.spyOn(mark, 'getBoundingClientRect').mockImplementation(
      () => ({ top, bottom: top + 16, left: 100, right: 116, width: 16, height: 16, x: 100, y: top }) as DOMRect,
    );
    fireEvent.focus(mark);
    expect(tip.hasAttribute('data-open')).toBe(true);
    top = -43;
    fireEvent.scroll(window);
    expect(tip.hasAttribute('data-open')).toBe(false);
    // The reader did not dismiss it, so the next focus opens it again.
    top = 300;
    fireEvent.blur(mark);
    fireEvent.focus(mark);
    expect(tip.hasAttribute('data-open')).toBe(true);
  });

  // Spec: §13.10 (Search). The tooltip closes when its mark scrolls out of
  // view past the bottom of the viewport, and opens again on the next hover.
  it('closes the tooltip of a mark scrolled past the bottom of the viewport, and reopens it on the next hover', async () => {
    stubRegistry(searchStubs({ body: { total_matched: 3, results } }));
    searchSurface();
    await screen.findByRole('link', { name: 'finance/ap/pay-invoice' });
    const anchor = within(rowOf('finance/ap/pay-invoice')).getByTestId('row-outcome');
    const mark = within(anchor).getByRole('button');
    const tip = within(anchor).getByRole('tooltip', { hidden: true });
    let top = 300;
    vi.spyOn(mark, 'getBoundingClientRect').mockImplementation(
      () => ({ top, bottom: top + 16, left: 100, right: 116, width: 16, height: 16, x: 100, y: top }) as DOMRect,
    );
    fireEvent.focus(mark);
    expect(tip.hasAttribute('data-open')).toBe(true);
    top = window.innerHeight + 10;
    fireEvent.scroll(window);
    expect(tip.hasAttribute('data-open')).toBe(false);
    top = 300;
    fireEvent.pointerOver(mark, { pointerType: 'mouse' });
    expect(tip.hasAttribute('data-open')).toBe(true);
  });

  // Spec: §13.10 (Search). A tooltip closed because another opened opens
  // again on the next hover of its mark.
  it('reopens a tooltip closed by another one on the next hover of its mark', async () => {
    stubRegistry(searchStubs({ body: { total_matched: 3, results } }));
    searchSurface();
    await screen.findByRole('link', { name: 'finance/ap/pay-invoice' });
    const a = within(rowOf('finance/ap/pay-invoice')).getByTestId('row-outcome');
    const b = within(rowOf('ops/hooks/rotate-keys')).getByTestId('row-outcome');
    const tipA = within(a).getByRole('tooltip', { hidden: true });
    const tipB = within(b).getByRole('tooltip', { hidden: true });
    fireEvent.focus(within(a).getByRole('button'));
    expect(tipA.hasAttribute('data-open')).toBe(true);
    fireEvent.pointerOver(within(b).getByRole('button'), { pointerType: 'mouse' });
    expect(tipB.hasAttribute('data-open')).toBe(true);
    expect(tipA.hasAttribute('data-open')).toBe(false);
    fireEvent.pointerOut(within(b).getByRole('button'), { pointerType: 'mouse', relatedTarget: document.body });
    fireEvent.pointerOver(within(a).getByRole('button'), { pointerType: 'mouse' });
    expect(tipA.hasAttribute('data-open')).toBe(true);
    expect(tipB.hasAttribute('data-open')).toBe(false);
  });

  // Spec: §13.10 (Search). The close conditions list no keyboard press, so
  // pressing a mark from the keyboard only ever opens its tooltip, and Escape
  // is the keyboard's close. A keyboard press is a click with no pointer
  // before it.
  it('keeps the tooltip open through Enter and Space, and closes it on Escape', async () => {
    stubRegistry(searchStubs({ body: { total_matched: 3, results } }));
    searchSurface();
    await screen.findByRole('link', { name: 'ops/hooks/rotate-keys' });
    const anchor = within(rowOf('ops/hooks/rotate-keys')).getByTestId('row-outcome');
    const mark = within(anchor).getByRole('button');
    const tip = within(anchor).getByRole('tooltip', { hidden: true });
    act(() => {
      mark.focus();
    });
    expect(tip.hasAttribute('data-open')).toBe(true);
    // Enter
    fireEvent.keyDown(mark, { key: 'Enter' });
    fireEvent.click(mark);
    expect(tip.hasAttribute('data-open')).toBe(true);
    // Space
    fireEvent.keyDown(mark, { key: ' ' });
    fireEvent.keyUp(mark, { key: ' ' });
    fireEvent.click(mark);
    expect(tip.hasAttribute('data-open')).toBe(true);
    fireEvent.keyDown(mark, { key: 'Escape' });
    expect(tip.hasAttribute('data-open')).toBe(false);
    // A keyboard press opens it again after Escape.
    fireEvent.click(mark);
    expect(tip.hasAttribute('data-open')).toBe(true);
  });

  // Spec: §13.10 (Search). A tooltip closed because another opened, or
  // because its mark left the view, opens again on the next focus of its
  // mark. The pointer rests on the mark throughout, so no new hover reopens
  // it and nothing blurs it first: only the focus does.
  it('reopens a tooltip on the focus of its mark while the pointer rests on it, after another opened', async () => {
    stubRegistry(searchStubs({ body: { total_matched: 3, results } }));
    searchSurface();
    await screen.findByRole('link', { name: 'finance/ap/pay-invoice' });
    const a = within(rowOf('finance/ap/pay-invoice')).getByTestId('row-outcome');
    const b = within(rowOf('ops/hooks/rotate-keys')).getByTestId('row-outcome');
    const markA = within(a).getByRole('button');
    const tipA = within(a).getByRole('tooltip', { hidden: true });
    fireEvent.pointerOver(markA, { pointerType: 'mouse' });
    expect(tipA.hasAttribute('data-open')).toBe(true);
    // The keyboard focuses the other mark while the pointer stays on this one.
    fireEvent.focus(within(b).getByRole('button'));
    expect(tipA.hasAttribute('data-open')).toBe(false);
    fireEvent.blur(within(b).getByRole('button'));
    fireEvent.focus(markA);
    expect(tipA.hasAttribute('data-open')).toBe(true);
  });

  it('reopens a tooltip on the focus of its mark while the pointer rests on it, after the mark left the view', async () => {
    stubRegistry(searchStubs({ body: { total_matched: 3, results } }));
    searchSurface();
    await screen.findByRole('link', { name: 'finance/ap/pay-invoice' });
    const anchor = within(rowOf('finance/ap/pay-invoice')).getByTestId('row-outcome');
    const mark = within(anchor).getByRole('button');
    const tip = within(anchor).getByRole('tooltip', { hidden: true });
    let top = 300;
    vi.spyOn(mark, 'getBoundingClientRect').mockImplementation(
      () => ({ top, bottom: top + 16, left: 100, right: 116, width: 16, height: 16, x: 100, y: top }) as DOMRect,
    );
    fireEvent.pointerOver(mark, { pointerType: 'mouse' });
    expect(tip.hasAttribute('data-open')).toBe(true);
    top = window.innerHeight + 10;
    fireEvent.scroll(window);
    expect(tip.hasAttribute('data-open')).toBe(false);
    top = 300;
    fireEvent.scroll(window);
    expect(tip.hasAttribute('data-open')).toBe(false);
    fireEvent.focus(mark);
    expect(tip.hasAttribute('data-open')).toBe(true);
  });

  // A touch on a mark that turns into a scroll is cancelled, and no click
  // follows it. The next keyboard press is a keyboard press, which only opens
  // the tooltip, rather than the end of that touch.
  it('takes a keyboard press after a cancelled touch for a keyboard press', async () => {
    stubRegistry(searchStubs({ body: { total_matched: 3, results } }));
    searchSurface();
    await screen.findByRole('link', { name: 'ops/hooks/rotate-keys' });
    const anchor = within(rowOf('ops/hooks/rotate-keys')).getByTestId('row-outcome');
    const mark = within(anchor).getByRole('button');
    const tip = within(anchor).getByRole('tooltip', { hidden: true });
    act(() => {
      mark.focus();
    });
    expect(tip.hasAttribute('data-open')).toBe(true);
    fireEvent.pointerDown(mark, { pointerType: 'touch' });
    fireEvent.pointerCancel(mark, { pointerType: 'touch' });
    fireEvent.keyDown(mark, { key: 'Enter' });
    fireEvent.click(mark);
    expect(tip.hasAttribute('data-open')).toBe(true);
    fireEvent.click(mark);
    expect(tip.hasAttribute('data-open')).toBe(true);
  });

  // An Escape is the reader's own dismissal, so a hover of the mark that
  // still holds the focus does not undo it.
  it('keeps a tooltip closed by Escape closed on the next hover while its mark holds the focus', async () => {
    stubRegistry(searchStubs({ body: { total_matched: 3, results } }));
    searchSurface();
    await screen.findByRole('link', { name: 'finance/ap/pay-invoice' });
    const anchor = within(rowOf('finance/ap/pay-invoice')).getByTestId('row-outcome');
    const mark = within(anchor).getByRole('button');
    const tip = within(anchor).getByRole('tooltip', { hidden: true });
    fireEvent.focus(mark);
    fireEvent.keyDown(document, { key: 'Escape' });
    expect(tip.hasAttribute('data-open')).toBe(false);
    fireEvent.pointerOver(mark, { pointerType: 'mouse' });
    expect(tip.hasAttribute('data-open')).toBe(false);
  });

  // The ceiling is the bottom of the sticky top bar, so a mark still inside
  // the viewport but under the bar closes its tooltip too, and a mark below
  // the bar keeps it.
  it('closes the tooltip of a mark under the top bar while the mark is still in the viewport', async () => {
    stubRegistry(searchStubs({ body: { total_matched: 3, results } }));
    searchSurface();
    await screen.findByRole('link', { name: 'finance/ap/pay-invoice' });
    const bar = document.createElement('header');
    bar.className = 'topbar';
    vi.spyOn(bar, 'getBoundingClientRect').mockImplementation(
      () => ({ top: 0, bottom: 52, left: 0, right: 1280, width: 1280, height: 52, x: 0, y: 0 }) as DOMRect,
    );
    document.body.prepend(bar);
    try {
      const anchor = within(rowOf('finance/ap/pay-invoice')).getByTestId('row-outcome');
      const mark = within(anchor).getByRole('button');
      const tip = within(anchor).getByRole('tooltip', { hidden: true });
      let top = 60;
      vi.spyOn(mark, 'getBoundingClientRect').mockImplementation(
        () => ({ top, bottom: top + 16, left: 100, right: 116, width: 16, height: 16, x: 100, y: top }) as DOMRect,
      );
      fireEvent.focus(mark);
      expect(tip.hasAttribute('data-open')).toBe(true);
      // The mark's bottom edge, at 46, is under the bar's bottom edge at 52.
      top = 30;
      fireEvent.scroll(window);
      expect(tip.hasAttribute('data-open')).toBe(false);
    } finally {
      bar.remove();
    }
  });

  it('escapes and bounds the code in a failed mark’s tooltip', async () => {
    const code = `ingest.\u202e${'x'.repeat(200)}`;
    stubRegistry(
      searchStubs({
        body: {
          total_matched: 1,
          results: [
            {
              id: 'ops/hooks/odd',
              type: 'hook',
              attestation_outcome: { outcome: 'failed', failure: { code, scope: 'artifact' } },
            },
          ],
        },
      }),
    );
    searchSurface();
    await screen.findByRole('link', { name: 'ops/hooks/odd' });
    const tip = within(rowOf('ops/hooks/odd')).getByRole('tooltip', { hidden: true });
    const drawn = tip.querySelector('bdi');
    expect(drawn?.textContent).not.toContain('\u202e');
    expect(drawn?.textContent).toContain('\\u202e');
    expect(Array.from(drawn?.textContent ?? '').length).toBe(96);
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

describe('the outcome mark on a domain row', () => {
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
    // Spec: §13.10 (Domain browser). A domain row shows the outcome as the
    // search results do, a curated row included.
    expect(within(row('pay-invoice')).getByRole('button', { name: 'Verified at ingest' })).toBeTruthy();
    expect(within(row('rotate-keys')).getByRole('button', { name: 'Attestation failed' }).textContent).toBe('Failed');
    expect(within(row('match-po')).queryByTestId('row-outcome')).toBeNull();
  });

  it('draws the badge beside the identifier in the at-scale table', () => {
    render(<ArtifactTable artifacts={results} scope="" trimmed={false} withheld={null} />);
    const cell = (id: string) => screen.getByRole('link', { name: id }).closest('td') as HTMLElement;
    expect(within(cell('finance/ap/pay-invoice')).getByRole('button', { name: 'Verified at ingest' })).toBeTruthy();
    expect(within(cell('ops/hooks/rotate-keys')).getByRole('button', { name: 'Attestation failed' }).textContent).toBe(
      'Failed',
    );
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

/** checkboxSelectors lists every selector of the stylesheet that names a
 * checkbox, with its pseudo-element removed, because an element matches the
 * rule that paints its pseudo-element through the selector before it. */
function checkboxSelectors(): string[] {
  const selectors: string[] = [];
  const walk = (rules: CSSRuleList) => {
    for (const rule of Array.from(rules)) {
      if (rule instanceof CSSStyleRule) {
        for (const part of rule.selectorText.split(',')) {
          if (part.includes('checkbox')) {
            selectors.push(part.trim().replace(/::?(after|before)$/, ''));
          }
        }
      } else if ('cssRules' in rule) {
        walk((rule as CSSGroupingRule).cssRules);
      }
    }
  };
  for (const sheet of Array.from(document.styleSheets)) {
    walk(sheet.cssRules);
  }
  return selectors;
}

/** luminance is the WCAG relative luminance of a #rrggbb colour. */
function luminance(hex: string): number {
  const channels = [1, 3, 5].map((at) => parseInt(hex.slice(at, at + 2), 16) / 255);
  const [r, g, b] = channels.map((c) => (c <= 0.04045 ? c / 12.92 : ((c + 0.055) / 1.055) ** 2.4));
  return 0.2126 * r + 0.7152 * g + 0.0722 * b;
}

function contrast(a: string, b: string): number {
  const [hi, lo] = [luminance(a), luminance(b)].sort((x, y) => y - x);
  return (hi + 0.05) / (lo + 0.05);
}

/** tokenValues reads each definition of a token from the stylesheet source,
 * in source order: the light theme, then the dark theme under the colour
 * scheme query, then the dark theme the toggle sets. */
function tokenValues(token: string): string[] {
  return Array.from(stylesheet.matchAll(new RegExp(`--${token}: (#[0-9a-f]{6});`, 'g')), (m) => m[1]);
}

/** declarationIn returns a declaration of the rule with exactly this
 * selector in the stylesheet source. */
function declarationIn(selector: string, property: string): string {
  const at = stylesheet.indexOf(`\n${selector} {`);
  const body = stylesheet.slice(at, stylesheet.indexOf('}', at));
  return new RegExp(`\\n  ${property}: ([^;]+);`).exec(body)?.[1] ?? '';
}

describe('the Verified only switch', () => {
  // WCAG 1.4.11: the knob against its track and the track against the page
  // reach 3:1 in both states and both themes.
  it('draws a knob and a track that stand 3:1 apart and from the page', () => {
    expect(declarationIn('.verified-switch input', 'background')).toBe('var(--meta)');
    expect(declarationIn('.verified-switch input:checked', 'background')).toBe('var(--ok-ink)');
    expect(declarationIn('.verified-switch input::after', 'background')).toBe('var(--surf)');
    const page = tokenValues('page');
    const surf = tokenValues('surf');
    const off = tokenValues('meta');
    const on = tokenValues('ok-ink');
    expect(page).toHaveLength(3);
    for (const theme of [0, 1, 2]) {
      for (const track of [off[theme], on[theme]]) {
        expect(contrast(track, page[theme])).toBeGreaterThanOrEqual(3);
        expect(contrast(surf[theme], track)).toBeGreaterThanOrEqual(3);
      }
    }
  });

  // The page paints every checkbox itself, and the switch is a checkbox in the
  // switch role with a track and a knob of its own. A checkbox rule that also
  // reached it drew the accent ring and the tick over the knob, so no rule
  // outside the switch's own may match it in either state.
  it('is painted by its own rules alone, in both states', async () => {
    stubRegistry(searchStubs({ body: { total_matched: 3, results } }));
    searchSurface();
    const input = (await screen.findByRole('switch', { name: 'Verified only' })) as HTMLInputElement;
    const selectors = checkboxSelectors();
    expect(selectors.length).toBeGreaterThan(0);
    for (const checked of [false, true]) {
      input.checked = checked;
      const leaking = selectors.filter((selector) => !selector.includes('verified-switch') && input.matches(selector));
      expect(leaking).toEqual([]);
    }
    // An ordinary checkbox still takes the global rules.
    const plain = document.createElement('input');
    plain.type = 'checkbox';
    document.body.append(plain);
    expect(selectors.some((selector) => plain.matches(selector))).toBe(true);
    plain.remove();
  });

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

  it('draws the table without the modes once a stalled layer list passes the bound', async () => {
    stubRegistry({ '/v1/attestation_coverage': { body: report() }, '/v1/layers': { hangs: true } });
    coveragePage();
    await waitFor(() => {
      expect(coverageReads()).toBe(1);
    });
    // Within the bound the page holds the table for the list.
    expect(screen.getByText('Loading the coverage report.')).toBeTruthy();
    expect(screen.queryByRole('table')).toBeNull();
    // Past it the counts are drawn without the modes.
    await screen.findAllByTestId('coverage-row', undefined, { timeout: modeWait + 2000 });
    expect(screen.queryByText('Loading the coverage report.')).toBeNull();
    expect(screen.queryByRole('columnheader', { name: 'Mode' })).toBeNull();
    expect(layerOrder()).toEqual(['team-ops', 'org-defaults', 'team-finance', 'team-empty']);
  });

  it('adds the modes when the layer list answers after the bound', async () => {
    let answer: () => void = () => undefined;
    const late = new Promise<void>((resolve) => {
      answer = resolve;
    });
    stubRegistry({
      '/v1/attestation_coverage': { body: report() },
      '/v1/layers': { body: { layers: modes }, after: late },
    });
    coveragePage();
    await screen.findAllByTestId('coverage-row', undefined, { timeout: modeWait + 2000 });
    expect(screen.queryByRole('columnheader', { name: 'Mode' })).toBeNull();
    answer();
    await screen.findByRole('columnheader', { name: 'Mode' });
    const ops = screen.getByRole('rowheader', { name: 'team-ops' }).closest('tr') as HTMLElement;
    expect(within(ops).getAllByRole('cell')[0].textContent).toBe('warn');
    const items = Array.from(screen.getByTestId('coverage-figures').querySelectorAll('li')).map((li) => li.textContent);
    expect(items).toContain('2 layers with mode none');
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
    expect(within(mode).queryByTestId('trust-mode')).toBeNull();
    // Spec: §13.10. The page states that the layer list does not include the
    // layer as text a screen reader reaches, rather than only as a title on
    // a dash that no keyboard or touch reader can open.
    const statement = within(mode).getByText('The layer list does not include this layer.');
    expect(statement.className).toBe('assistive-only');
    expect(statement.closest('[aria-hidden="true"]')).toBeNull();
    const dash = within(mode).getByText('–');
    expect(dash.getAttribute('aria-hidden')).toBe('true');
    expect(mode.textContent).toBe('–The layer list does not include this layer.');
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

  it('keeps a failed cell to the first few artifacts until the control is pressed', async () => {
    const many = Array.from({ length: 8 }, (_, i) => ({ id: `ops/skills/s${String(i)}`, type: 'skill' }));
    stubRegistry({
      '/v1/attestation_coverage': {
        body: report([layerCoverage('team-ops', { artifacts: 8, verified: 0, failed: many })]),
      },
      '/v1/layers': { body: { layers: [] } },
    });
    coveragePage();
    const list = await screen.findByRole('list', { name: 'Failed artifacts in team-ops' });
    expect(failedShown).toBe(3);
    expect(within(list).getAllByRole('listitem')).toHaveLength(3);
    fireEvent.click(screen.getByRole('button', { name: 'Show 5 more' }));
    expect(within(list).getAllByRole('listitem')).toHaveLength(8);
    expect(screen.queryByRole('button', { name: /more/ })).toBeNull();
  });

  it('moves focus to the first artifact a press lists', async () => {
    const many = Array.from({ length: 8 }, (_, i) => ({ id: `ops/skills/s${String(i)}`, type: 'skill' }));
    stubRegistry({
      '/v1/attestation_coverage': {
        body: report([layerCoverage('team-ops', { artifacts: 8, verified: 0, failed: many })]),
      },
      '/v1/layers': { body: { layers: [] } },
    });
    coveragePage();
    const control = await screen.findByRole('button', { name: 'Show 5 more' });
    control.focus();
    fireEvent.click(control);
    await waitFor(() => {
      expect(document.activeElement).toBe(screen.getByRole('link', { name: 'ops/skills/s3' }));
    });
  });

  it('lists a long failed list in steps, with the count on the control', async () => {
    const many = Array.from({ length: 120 }, (_, i) => ({
      id: `ops/skills/s${String(i).padStart(3, '0')}`,
      type: 'skill',
    }));
    stubRegistry({
      '/v1/attestation_coverage': {
        body: report([layerCoverage('team-ops', { artifacts: 120, verified: 0, failed: many })]),
      },
      '/v1/layers': { body: { layers: [] } },
    });
    coveragePage();
    const list = await screen.findByRole('list', { name: 'Failed artifacts in team-ops' });
    expect(failedStep).toBe(50);
    expect(within(list).getAllByRole('link')).toHaveLength(3);
    fireEvent.click(screen.getByRole('button', { name: 'Show 50 more of 117' }));
    expect(within(list).getAllByRole('link')).toHaveLength(53);
    await waitFor(() => {
      expect(document.activeElement).toBe(screen.getByRole('link', { name: 'ops/skills/s003' }));
    });
    fireEvent.click(screen.getByRole('button', { name: 'Show 50 more of 67' }));
    expect(within(list).getAllByRole('link')).toHaveLength(103);
    await waitFor(() => {
      expect(document.activeElement).toBe(screen.getByRole('link', { name: 'ops/skills/s053' }));
    });
    fireEvent.click(screen.getByRole('button', { name: 'Show 17 more' }));
    expect(within(list).getAllByRole('link')).toHaveLength(120);
    await waitFor(() => {
      expect(document.activeElement).toBe(screen.getByRole('link', { name: 'ops/skills/s103' }));
    });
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

  // The coverage link lengthens the panel's action row, which ran past the
  // right edge of a phone's page when it could not wrap.
  it('lets the layer panel action row wrap and shrink', () => {
    expect(declarationIn('.panel-actions', 'flex-wrap')).toBe('wrap');
    expect(declarationIn('.panel-actions', 'flex')).toBe('0 1 auto');
    expect(declarationIn('.panel-actions', 'max-width')).toBe('100%');
  });

  // On a phone the Failed column starts off-screen, so it holds a width of its
  // own and lists one artifact per line rather than wrapping each identifier
  // over many lines in a squeezed column.
  it('keeps the Failed column wide and its list one artifact per line', () => {
    expect(declarationIn('.coverage-table td:last-child', 'min-width')).toBe('18rem');
    expect(declarationIn('.coverage-failed-list', 'flex-direction')).toBe('column');
    expect(declarationIn('.coverage-failed', 'flex-direction')).toBe('column');
    expect(stylesheet).toMatch(
      /@media \(max-width: 900px\) \{\n {2}\.coverage-failed-list li \{\n {4}white-space: nowrap;/,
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
