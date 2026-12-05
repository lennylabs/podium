// The web UI's serving layers: the layer mark on search and domain rows, and
// the artifact viewer's reads of one layer's copy. The cases drive the shell
// through the UI's own API calls against a stubbed registry, as the Surfaces
// cases do, and assert the requests the page sends as well as what it draws.
//
// Spec: §13.10, §4.2 (Layer-qualified references), §4.6 (Same-ID copies,
// Layer-qualified reads), §7.2 (Load request), §7.3.1, §8.7

import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { App } from './App';
import { invalidateDomainReads } from './api';
import { artifactHref, domainHref, searchHref, usageHref } from './route';
import type { SessionPosture } from './session';

import './index.css';

interface Stub {
  status?: number;
  body?: unknown;
  /** hangs never answers, which is a read still in flight. */
  hangs?: boolean;
  /** rejects fails the way the browser fails a request that never reached
   * the registry. */
  rejects?: boolean;
  /** later answers the next call after this stub answered once, and its own
   * later the call after that, so a chain states a registry whose answer to
   * one URL changes from read to read. The last stub of the chain answers
   * every remaining call. */
  later?: Stub;
}

interface Recorded {
  url: string;
  method: string;
  body: string;
}

const requests: Recorded[] = [];

/** stubRegistry installs the registry the page reads. A whole URL takes
 * precedence over its path, which is how a read that names a layer is told
 * apart from the bare read of the same ID. A path with no stub answers 404. */
function stubRegistry(stubs: Record<string, Stub>): void {
  vi.stubGlobal(
    'fetch',
    vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      const method = init?.method ?? 'GET';
      requests.push({ url, method, body: typeof init?.body === 'string' ? init.body : '' });
      const listed = stubs[url] ??
        stubs[url.split('?')[0]] ?? { status: 404, body: { code: 'registry.not_found', message: 'no stub' } };
      const calls = requests.filter((r) => r.url === url).length;
      let stub = listed;
      for (let call = 1; call < calls && stub.later !== undefined; call++) {
        stub = stub.later;
      }
      if (stub.hangs === true) {
        return new Promise<Response>(() => undefined);
      }
      if (stub.rejects === true) {
        return Promise.reject(new TypeError('Failed to fetch'));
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

const posture: SessionPosture = {
  identity_provider_configured: true,
  public_mode: false,
  browser_auth: { enabled: false },
  layer_capabilities: { manage_any_layer: false },
};

const id = 'finance/ap/pay-invoice';
const encodedID = 'finance%2Fap%2Fpay-invoice';

/** loadURL is the load_artifact URL the page sends for a read of the ID, in
 * the parameter order the client writes. */
function loadURL(version = '', layer = ''): string {
  const params = new URLSearchParams({ id });
  if (version !== '') params.set('version', version);
  if (layer !== '') params.set('layer', layer);
  return `/v1/load_artifact?${params.toString()}`;
}

/** copyOf is a load_artifact answer for one layer's copy of the ID. */
function copyOf(layer: string | undefined, version: string, extra: Record<string, unknown> = {}): Record<string, unknown> {
  return {
    id,
    type: 'skill',
    version,
    content_hash: `sha256:${version}`,
    ...(layer === undefined ? {} : { layer }),
    manifest_body: `# Pay invoice from ${layer ?? 'nowhere'} at ${version}\n`,
    frontmatter: '---\nname: pay-invoice\n---\n',
    ...extra,
  };
}

const notFound: Stub = { status: 404, body: { code: 'registry.not_found', message: 'artifact not found' } };

/** shellStubs are the reads every case's shell makes beside the viewer. */
function shellStubs(): Record<string, Stub> {
  return {
    '/v1/ui/session': { body: posture },
    '/v1/dependents': { body: { edges: [] } },
    '/v1/layers': { body: { layers: [] } },
    '/v1/overlap': overlapEmpty,
    '/v1/usage': usageEmpty,
  };
}

const overlapEmpty: Stub = {
  body: { semantic_overlap: { state: 'off' }, diagnostics: [], counts: { error: 0, warning: 0, info: 0 } },
};

const usageEmpty: Stub = {
  body: {
    days: 30,
    from: '2026-11-03',
    to: '2026-12-02',
    granularity: 'day',
    totals: { loads: 0, syncs: 0, search_hits: 0, by_client: {}, by_harness: {} },
    layers: [],
    artifacts: [],
    artifact_count: 0,
    next_cursor: null,
  },
};

function loads(): Recorded[] {
  return requests.filter((r) => r.url.startsWith('/v1/load_artifact'));
}

function usageBodies(): Record<string, unknown>[] {
  return requests
    .filter((r) => r.url === '/v1/usage' && r.method === 'POST')
    .map((r) => JSON.parse(r.body) as Record<string, unknown>);
}

/** overlapParams are the parameters of each overlap read of one artifact.
 * The sidebar's count reads the whole report beside every page, and that
 * read names no artifact. */
function overlapParams(): URLSearchParams[] {
  return requests
    .filter((r) => r.url.startsWith('/v1/overlap'))
    .map((r) => new URLSearchParams(r.url.split('?')[1] ?? ''))
    .filter((params) => params.has('artifact'));
}

async function openViewer(href: string, stubs: Record<string, Stub>): Promise<HTMLElement> {
  stubRegistry({ ...shellStubs(), ...stubs });
  window.location.hash = href;
  render(<App />);
  return screen.findByLabelText('Artifact viewer');
}

/** navigate follows a link to `href`, delivering the one `hashchange` a
 * browser fires for it at once. Setting `location.hash` would also make jsdom
 * fire its own event a task later, and the page reads each event as another
 * address opened, which would start the usage list over under the case. */
function navigate(href: string): void {
  act(() => {
    window.history.pushState(window.history.state, '', href);
    window.dispatchEvent(new HashChangeEvent('hashchange'));
  });
}

beforeEach(() => {
  invalidateDomainReads();
  requests.length = 0;
  Element.prototype.scrollIntoView = () => undefined;
  window.location.hash = '#/';
});

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

describe('the served-from line', () => {
  it('names the serving layer and links each overridden layer in the order of overrides', async () => {
    const viewer = await openViewer(artifactHref(id), {
      [loadURL()]: { body: copyOf('alice-personal', '1.3.0', { overrides: ['team-finance', 'org-defaults'] }) },
    });
    const line = await within(viewer).findByTestId('served-from');
    expect(line.textContent).toBe('Served from alice-personal. Overrides team-finance, org-defaults.');
    const links = within(line).getAllByRole('link');
    expect(links.map((a) => [a.textContent, a.getAttribute('href')])).toEqual([
      ['team-finance', '#/artifact/finance%2Fap%2Fpay-invoice@layer:team-finance'],
      ['org-defaults', '#/artifact/finance%2Fap%2Fpay-invoice@layer:org-defaults'],
    ]);
    // A bare address makes no second read and draws no copy banner.
    expect(loads().map((r) => r.url)).toEqual([loadURL()]);
    expect(within(viewer).queryByTestId('copy-banner')).toBeNull();
  });

  it('draws the line only where overrides lists a layer', async () => {
    const listed = await openViewer(artifactHref(id), {
      [loadURL()]: { body: copyOf('alice-personal', '1.3.0', { overrides: ['team-finance'] }) },
    });
    expect((await within(listed).findByTestId('served-from')).textContent).toBe(
      'Served from alice-personal. Overrides team-finance.',
    );

    cleanup();
    requests.length = 0;
    const viewer = await openViewer(artifactHref(id), { [loadURL()]: { body: copyOf('alice-personal', '1.3.0') } });
    await within(viewer).findByText('Pay invoice from alice-personal at 1.3.0');
    expect(within(viewer).queryByTestId('served-from')).toBeNull();
    // The rail still names the layer that served the copy.
    expect(within(screen.getByTestId('rail-provenance')).getByText('alice-personal')).toBeTruthy();

    cleanup();
    requests.length = 0;
    const empty = await openViewer(artifactHref(id), {
      [loadURL()]: { body: copyOf('alice-personal', '1.3.0', { overrides: [] }) },
    });
    await within(empty).findByText('Pay invoice from alice-personal at 1.3.0');
    expect(within(empty).queryByTestId('served-from')).toBeNull();
  });

  // Rows an earlier release stored carry the empty layer, which has no
  // layer-ref, so no address names that copy and it gets no link.
  it('states a layer with an empty ID without a link', async () => {
    const viewer = await openViewer(artifactHref(id), {
      [loadURL()]: { body: copyOf('', '1.0.0', { overrides: ['team-finance', ''] }) },
    });
    const line = await within(viewer).findByTestId('served-from');
    expect(line.textContent).toBe('Served from a layer with no ID. Overrides team-finance, a layer with no ID.');
    expect(within(line).getAllByRole('link')).toHaveLength(1);
  });

  it('escapes, isolates, and bounds the layer names it draws', async () => {
    const long = 'L'.repeat(300);
    const viewer = await openViewer(artifactHref(id), {
      [loadURL()]: { body: copyOf('‮evil', '1.0.0', { overrides: [long] }) },
    });
    const line = await within(viewer).findByTestId('served-from');
    const runs = line.querySelectorAll('bdi');
    expect(runs).toHaveLength(2);
    expect(runs[0].textContent).toBe('\\u202eevil');
    expect(runs[1].textContent).toHaveLength(96);
    expect(runs[1].getAttribute('title')).toBe(long);
    // The link still addresses the whole layer.
    expect(within(line).getByRole('link').getAttribute('href')).toBe(artifactHref(id, { layer: long }));
  });
});

describe('the copy of a named layer', () => {
  it('reads that layer without a session_id and learns the serving layer from a bare read', async () => {
    const viewer = await openViewer(artifactHref(id, { layer: 'team-finance' }), {
      [loadURL('', 'team-finance')]: { body: copyOf('team-finance', '1.2.0') },
      [loadURL()]: { body: copyOf('alice-personal', '1.3.0', { overrides: ['team-finance'] }) },
    });
    const banner = await within(viewer).findByTestId('copy-banner');
    expect(banner.textContent).toBe(
      'Reading the copy in team-finance.You are served the copy in alice-personal.Go to your copy',
    );
    expect(banner.getAttribute('role')).toBe('status');
    expect(within(banner).getByRole('link', { name: 'Go to your copy' }).getAttribute('href')).toBe(
      `#/artifact/${encodedID}`,
    );
    expect(within(viewer).getByText('Pay invoice from team-finance at 1.2.0')).toBeTruthy();
    // The page reads the copy the address names, and the second read names
    // neither a layer nor a version.
    expect(loads().map((r) => r.url).sort()).toEqual([loadURL(), loadURL('', 'team-finance')].sort());
    expect(loads().every((r) => !r.url.includes('session_id'))).toBe(true);
    // The qualified response carries no overrides, so no served-from line is
    // drawn on this page, though the bare read carried one.
    expect(within(viewer).queryByTestId('served-from')).toBeNull();
    expect(document.title).toBe('pay-invoice in team-finance · Podium');
  });

  it('draws no banner where the serving layer is the layer the address names', async () => {
    const viewer = await openViewer(artifactHref(id, { layer: 'team-finance' }), {
      [loadURL('', 'team-finance')]: { body: copyOf('team-finance', '1.2.0') },
      [loadURL()]: { body: copyOf('team-finance', '1.2.0', { overrides: ['org-defaults'] }) },
    });
    await within(viewer).findByText('Pay invoice from team-finance at 1.2.0');
    await waitFor(() => {
      expect(loads()).toHaveLength(2);
    });
    // Let the second read settle before asserting nothing was drawn for it.
    await act(async () => {
      await new Promise((resolve) => setTimeout(resolve, 20));
    });
    expect(within(viewer).queryByTestId('copy-banner')).toBeNull();
  });

  // The answer to the read of the address is the page, whatever layer member
  // it carries, so a response that names no layer still draws rather than
  // leaving the page blank.
  it('draws the answer to the read of the address although it names no layer', async () => {
    const viewer = await openViewer(artifactHref(id, { layer: 'team-finance' }), {
      [loadURL('', 'team-finance')]: { body: copyOf(undefined, '1.2.0') },
      [loadURL()]: { body: copyOf('alice-personal', '1.3.0') },
    });
    expect(await within(viewer).findByText('Pay invoice from nowhere at 1.2.0')).toBeTruthy();
  });

  it('draws no banner while the second read is pending', async () => {
    const viewer = await openViewer(artifactHref(id, { layer: 'team-finance' }), {
      [loadURL('', 'team-finance')]: { body: copyOf('team-finance', '1.2.0') },
      [loadURL()]: { hangs: true },
    });
    await within(viewer).findByText('Pay invoice from team-finance at 1.2.0');
    await act(async () => {
      await new Promise((resolve) => setTimeout(resolve, 20));
    });
    expect(within(viewer).queryByTestId('copy-banner')).toBeNull();
  });

  it.each<[string, Stub]>([
    ['fails', { status: 500, body: { code: 'registry.unavailable', message: 'down', retryable: true } }],
    ['is refused', notFound],
    ['never reaches the registry', { rejects: true }],
    ['answers without a layer', { body: copyOf(undefined, '1.3.0') }],
  ])('keeps the banner and its link where the second read %s', async (_, second) => {
    const viewer = await openViewer(artifactHref(id, { layer: 'team-finance' }), {
      [loadURL('', 'team-finance')]: { body: copyOf('team-finance', '1.2.0') },
      [loadURL()]: second,
    });
    const banner = await within(viewer).findByTestId('copy-banner');
    expect(banner.textContent).toBe(
      'Reading the copy in team-finance.The page could not determine which copy you are served.Go to your copy',
    );
    expect(within(banner).getByRole('link', { name: 'Go to your copy' }).getAttribute('href')).toBe(artifactHref(id));
    // The banner is the only place the failure is presented, and the page
    // shows the copy the address names.
    expect(within(viewer).getByText('Pay invoice from team-finance at 1.2.0')).toBeTruthy();
    expect(within(viewer).queryByRole('alert')).toBeNull();
  });

  it('keeps the version picker in the address layer', async () => {
    const viewer = await openViewer(artifactHref(id, { layer: 'team-finance' }), {
      [loadURL('', 'team-finance')]: { body: copyOf('team-finance', '2.0.0') },
      [loadURL('1.0.0', 'team-finance')]: { body: copyOf('team-finance', '1.0.0') },
      [loadURL()]: { body: copyOf('alice-personal', '3.0.0') },
    });
    await within(viewer).findByText('Pay invoice from team-finance at 2.0.0');
    fireEvent.click(within(viewer).getByRole('button', { name: /^Version / }));
    fireEvent.change(within(viewer).getByLabelText('Version'), { target: { value: '1.0.0' } });
    fireEvent.keyDown(within(viewer).getByLabelText('Version'), { key: 'Enter' });
    // The list read for the typed text is refused here, so Enter waits for it
    // and then opens the typed text.
    await waitFor(() => {
      expect(window.location.hash).toBe(`#/artifact/${encodedID}@layer:team-finance@1.0.0`);
    });
    const notice = await within(viewer).findByTestId('older-version');
    // The latest version is that layer's, not the 3.0.0 the reader is served.
    expect(within(notice).getByRole('button', { name: 'Go to v2.0.0' })).toBeTruthy();
    expect(loads().map((r) => r.url)).toContain(loadURL('1.0.0', 'team-finance'));
    fireEvent.click(within(notice).getByRole('button', { name: 'Go to v2.0.0' }));
    expect(window.location.hash).toBe(`#/artifact/${encodedID}@layer:team-finance`);
  });

  it('reads the latest version of a pinned copy in that layer', async () => {
    const viewer = await openViewer(artifactHref(id, { version: '1.0.0', layer: 'team-finance' }), {
      [loadURL('1.0.0', 'team-finance')]: { body: copyOf('team-finance', '1.0.0') },
      [loadURL('', 'team-finance')]: { body: copyOf('team-finance', '2.0.0') },
      [loadURL()]: { body: copyOf('alice-personal', '3.0.0') },
    });
    const notice = await within(viewer).findByTestId('older-version');
    expect(notice.textContent).toContain('Viewing v1.0.0');
    expect(within(notice).getByRole('button', { name: 'Go to v2.0.0' })).toBeTruthy();
    expect(loads().map((r) => r.url)).toContain(loadURL('', 'team-finance'));
    // The refusal page's way back keeps the layer as well.
    fireEvent.click(within(notice).getByRole('button', { name: 'Go to v2.0.0' }));
    expect(window.location.hash).toBe(artifactHref(id, { layer: 'team-finance' }));
  });

  // The viewer survives the move from one copy to another, so a latest
  // version remembered for the served copy would mark another layer's copy
  // as an older one.
  it('keys the latest version by layer', async () => {
    const viewer = await openViewer(artifactHref(id), {
      [loadURL()]: { body: copyOf('alice-personal', '3.0.0', { overrides: ['team-finance'] }) },
      [loadURL('', 'team-finance')]: { body: copyOf('team-finance', '2.0.0') },
      [loadURL('2.0.0', 'team-finance')]: { body: copyOf('team-finance', '2.0.0') },
    });
    await within(viewer).findByText('Pay invoice from alice-personal at 3.0.0');
    const link = within(within(viewer).getByTestId('served-from')).getByRole('link', { name: 'team-finance' });
    expect(link.getAttribute('href')).toBe(artifactHref(id, { layer: 'team-finance' }));
    // The pinned version is the latest of that layer, so the page is not an
    // older version, although the copy the reader left was at 3.0.0.
    navigate(artifactHref(id, { version: '2.0.0', layer: 'team-finance' }));
    // The page is drawn anew for the other copy, so it is found again.
    await screen.findByText('Pay invoice from team-finance at 2.0.0');
    await screen.findByTestId('copy-banner');
    await waitFor(() => {
      expect(loads().map((r) => r.url)).toContain(loadURL('', 'team-finance'));
    });
    await act(async () => {
      await new Promise((resolve) => setTimeout(resolve, 20));
    });
    expect(screen.queryByTestId('older-version')).toBeNull();
  });
});

describe('no such copy', () => {
  /** noSuchCopy opens an address whose layer read the registry answers with
   * `answer`, beside a second read that answers `second`, and returns what
   * the page drew in place of the artifact and the document title. */
  async function noSuchCopy(href: string, answer: Stub, second: Stub): Promise<[string, string]> {
    stubRegistry({
      ...shellStubs(),
      '/v1/load_artifact': answer,
      [loadURL()]: second,
    });
    window.location.hash = href;
    render(<App />);
    const message = await screen.findByTestId('no-such-copy');
    await waitFor(() => {
      expect(loads().some((r) => r.url === loadURL())).toBe(true);
    });
    await act(async () => {
      await new Promise((resolve) => setTimeout(resolve, 20));
    });
    const drawn: [string, string] = [screen.getByLabelText('Failed').outerHTML, document.title];
    expect(message.isConnected).toBe(true);
    cleanup();
    requests.length = 0;
    return drawn;
  }

  it('draws one message from the address alone for a hidden and a missing layer', async () => {
    const href = artifactHref(id, { layer: 'alice-personal' });
    const hidden = await noSuchCopy(
      href,
      { status: 404, body: { code: 'registry.not_found', message: 'layer hidden', suggested_action: 'ask alice' } },
      { body: copyOf('team-finance', '1.2.0') },
    );
    const missing = await noSuchCopy(
      href,
      { status: 404, body: { code: 'registry.not_found', message: 'no such layer', retryable: true } },
      { status: 500, body: { code: 'registry.unavailable', message: 'down' } },
    );
    const refused = await noSuchCopy(
      href,
      { status: 403, body: { code: 'auth.forbidden', message: 'not yours' } },
      { body: copyOf('alice-personal', '1.3.0') },
    );
    expect(missing).toEqual(hidden);
    expect(refused).toEqual(hidden);
    expect(hidden[1]).toBe('No such copy · Podium');
    const page = document.createElement('div');
    page.innerHTML = hidden[0];
    expect(page.querySelector('h1')?.textContent).toBe('No such copy');
    expect(page.querySelector('.error-lead')?.textContent).toBe(
      'The registry holds no copy of finance/ap/pay-invoice in alice-personal that you can read.',
    );
    expect(page.querySelector('[data-testid="no-such-copy-served"]')?.getAttribute('href')).toBe(artifactHref(id));
    expect(page.textContent).not.toContain('layer hidden');
    expect(page.textContent).not.toContain('ask alice');
  });

  it('names the version where the address names one', async () => {
    const [drawn] = await noSuchCopy(artifactHref(id, { version: '9.9.9', layer: 'team-finance' }), notFound, { body: copyOf('alice-personal', '1.3.0') });
    const page = document.createElement('div');
    page.innerHTML = drawn;
    expect(page.querySelector('.error-lead')?.textContent).toBe(
      'The registry holds no copy of finance/ap/pay-invoice in team-finance at version 9.9.9 that you can read.',
    );

    // An address that names no layer keeps the page it had.
    stubRegistry({ ...shellStubs(), [loadURL('9.9.9')]: notFound, [loadURL()]: { body: copyOf('alice-personal', '3.0.0') } });
    window.location.hash = artifactHref(id, { version: '9.9.9' });
    render(<App />);
    const failed = await screen.findByTestId('artifact-failed');
    expect(failed.querySelector('h1')?.textContent).toBe('No such version');
    expect(screen.queryByTestId('no-such-copy')).toBeNull();
  });

  it('keeps a held copy of the same layer and states that the registry did not serve the copy', async () => {
    const viewer = await openViewer(artifactHref(id, { layer: 'team-finance' }), {
      [loadURL('', 'team-finance')]: { body: copyOf('team-finance', '2.0.0') },
      [loadURL('9.9.9', 'team-finance')]: { status: 404, body: { code: 'registry.not_found', message: 'layer hidden' } },
      [loadURL()]: { body: copyOf('team-finance', '2.0.0') },
    });
    await within(viewer).findByText('Pay invoice from team-finance at 2.0.0');
    navigate(artifactHref(id, { version: '9.9.9', layer: 'team-finance' }));
    const refusal = await within(viewer).findByTestId('copy-refused');
    expect(within(refusal).getByText(/did not serve/).textContent).toBe(
      'The registry did not serve the copy in team-finance at version 9.9.9.',
    );
    expect(refusal.textContent).toContain('Still showing version 2.0.0.');
    expect(refusal.textContent).not.toContain('layer hidden');
    expect(within(viewer).getByText('Pay invoice from team-finance at 2.0.0')).toBeTruthy();
    expect(screen.queryByTestId('no-such-copy')).toBeNull();
    fireEvent.click(within(refusal).getByRole('button', { name: 'Show latest' }));
    expect(window.location.hash).toBe(artifactHref(id, { layer: 'team-finance' }));
  });

  // The page held the served copy, which is that layer's copy, so it already
  // shows that layer's copy of the ID when the read naming the layer is
  // answered with not-found.
  it('keeps a held copy of that layer that a bare read brought', async () => {
    const viewer = await openViewer(artifactHref(id), {
      [loadURL()]: { body: copyOf('team-finance', '2.0.0') },
      [loadURL('', 'team-finance')]: notFound,
    });
    await within(viewer).findByText('Pay invoice from team-finance at 2.0.0');
    navigate(artifactHref(id, { layer: 'team-finance' }));
    const refusal = await within(viewer).findByTestId('copy-refused');
    expect(within(refusal).getByText(/did not serve/).textContent).toBe(
      'The registry did not serve the copy in team-finance.',
    );
    expect(screen.queryByTestId('no-such-copy')).toBeNull();
  });

  it('replaces a held copy of another layer with the message', async () => {
    const viewer = await openViewer(artifactHref(id, { layer: 'team-finance' }), {
      [loadURL('', 'team-finance')]: { body: copyOf('team-finance', '2.0.0') },
      [loadURL('', 'org-defaults')]: notFound,
      [loadURL()]: { body: copyOf('alice-personal', '3.0.0') },
    });
    await within(viewer).findByText('Pay invoice from team-finance at 2.0.0');
    navigate(artifactHref(id, { layer: 'org-defaults' }));
    const message = await screen.findByTestId('no-such-copy');
    expect(message.textContent).toContain('in org-defaults that you can read.');
    expect(screen.queryByText('Pay invoice from team-finance at 2.0.0')).toBeNull();
  });

});

describe('the figures of the copy on screen', () => {
  it('reads the overlap and the usage of the named layer on an address that names one', async () => {
    const viewer = await openViewer(artifactHref(id, { layer: 'team-finance' }), {
      [loadURL('', 'team-finance')]: { body: copyOf('team-finance', '1.2.0') },
      [loadURL()]: { body: copyOf('alice-personal', '1.3.0') },
      '/v1/overlap': overlapEmpty,
      '/v1/usage': usageEmpty,
    });
    await within(viewer).findByText('Pay invoice from team-finance at 1.2.0');
    await waitFor(() => {
      expect(overlapParams()).toHaveLength(1);
      expect(usageBodies()).toHaveLength(1);
    });
    expect(Object.fromEntries(overlapParams()[0])).toEqual({ artifact: id, layer: 'team-finance' });
    expect(usageBodies()[0]).toMatchObject({ artifacts: [id], copy_layer: 'team-finance' });
    expect(usageBodies()[0]).not.toHaveProperty('layers');
  });

  it('reads the overlap without a layer and the usage of the served layer on a bare address', async () => {
    const viewer = await openViewer(artifactHref(id), {
      [loadURL()]: { body: copyOf('alice-personal', '1.3.0', { overrides: ['team-finance'] }) },
      '/v1/overlap': overlapEmpty,
      '/v1/usage': usageEmpty,
    });
    await within(viewer).findByText('Pay invoice from alice-personal at 1.3.0');
    await waitFor(() => {
      expect(usageBodies()).toHaveLength(1);
    });
    expect(Object.fromEntries(overlapParams()[0])).toEqual({ artifact: id });
    expect(usageBodies()[0]).toMatchObject({ artifacts: [id], copy_layer: 'alice-personal' });

    // A response without a layer reads the usage without copy_layer.
    cleanup();
    requests.length = 0;
    const unlayered = await openViewer(artifactHref(id), { [loadURL()]: { body: copyOf(undefined, '1.3.0') } });
    await within(unlayered).findByText('Pay invoice from nowhere at 1.3.0');
    await waitFor(() => {
      expect(usageBodies()).toHaveLength(1);
    });
    expect(usageBodies()[0]).not.toHaveProperty('copy_layer');
    expect(usageBodies()[0]).toMatchObject({ artifacts: [id] });
  });

  // Spec: §13.10 (Usage), §8.7 — the usage page opens on one copy from an
  // address that names the ID and a layer as <id>@layer:<layer-ref>, reads the
  // report with artifacts set to the ID and copy_layer set to the layer,
  // states which copy it counts, and offers a control that counts every layer
  // again. The viewer's link names the layer whose figures the rail shows.
  it('links the rail to the Usage page on the copy it counts, and the page reads that copy', async () => {
    const daily = Array.from({ length: 30 }, (_, i) => ({
      start: `2026-11-${String(i + 1).padStart(2, '0')}`,
      end: `2026-11-${String(i + 1).padStart(2, '0')}`,
      loads: i === 29 ? 13 : 0,
      syncs: 0,
      search_hits: 0,
    }));
    const copyUsage: Stub = {
      body: {
        ...(usageEmpty.body as Record<string, unknown>),
        artifacts: [
          {
            artifact_id: id,
            type: 'skill',
            layer: 'org-defaults',
            loads: 13,
            syncs: 0,
            search_hits: 0,
            by_client: {},
            by_harness: {},
            series: daily,
            last_loaded: '2026-11-30',
            last_synced: null,
          },
        ],
        artifact_count: 1,
      },
    };
    const viewer = await openViewer(artifactHref(id, { layer: 'org-defaults' }), {
      [loadURL('', 'org-defaults')]: { body: copyOf('org-defaults', '1.3.0') },
      [loadURL()]: { body: copyOf('team-finance', '2.2.0') },
      '/v1/usage': copyUsage,
    });
    const section = await within(viewer).findByTestId('rail-usage');
    await waitFor(() => {
      expect(section.textContent).toContain('13');
    });
    const link = within(section).getByRole('link', { name: 'Open in Usage →' });
    expect(link.getAttribute('href')).toBe(`#/usage/${encodedID}@layer:org-defaults`);

    requests.length = 0;
    navigate(link.getAttribute('href') ?? '');
    const note = await screen.findByTestId('usage-copy');
    expect(note.textContent).toContain('Counting the copy in org-defaults.');
    const list = await screen.findByRole('table', { name: 'Usage by artifact' });
    await within(list).findByText('org-defaults');
    // The table sits in the card it scrolls sideways in.
    expect((list.parentElement as HTMLElement).classList.contains('usage-table-scroll')).toBe(true);
    const listReads = usageBodies().filter((body) => body.granularity === undefined);
    expect(listReads.length).toBeGreaterThan(0);
    for (const body of listReads) {
      expect(body).toMatchObject({ artifacts: [id], copy_layer: 'org-defaults' });
      expect(body).not.toHaveProperty('layers');
      expect(body).not.toHaveProperty('query');
    }

    // Leaving the copy lists the ID across every layer again.
    requests.length = 0;
    fireEvent.click(within(note).getByRole('button', { name: 'Count every layer' }));
    await waitFor(() => {
      expect(usageBodies().some((body) => body.query === id)).toBe(true);
    });
    expect(usageBodies().every((body) => !('copy_layer' in body))).toBe(true);
    expect(screen.queryByTestId('usage-copy')).toBeNull();
    await waitFor(() => {
      expect(window.location.hash).toBe(`#/usage/${encodedID}`);
    });
  });

  it('reads no usage on a bare address until the page response arrives', async () => {
    stubRegistry({ ...shellStubs(), [loadURL()]: { hangs: true }, '/v1/overlap': overlapEmpty, '/v1/usage': usageEmpty });
    window.location.hash = artifactHref(id);
    render(<App />);
    await screen.findByText('Loading the artifact.');
    await waitFor(() => {
      expect(overlapParams()).toHaveLength(1);
    });
    await act(async () => {
      await new Promise((resolve) => setTimeout(resolve, 20));
    });
    expect(usageBodies()).toHaveLength(0);
  });

});

describe("the usage page's view of one copy", () => {
  async function openUsage(layer: string): Promise<HTMLElement> {
    stubRegistry(shellStubs());
    window.location.hash = usageHref(id, layer);
    render(<App />);
    return screen.findByTestId('usage-copy');
  }

  // Spec: §13.10 (Usage), §4.6 (Layer IDs) — the page states which copy it
  // counts, drawing the layer as its own isolated run. The layer comes from
  // whoever wrote the link, and a layer part that breaks the layer ID rule,
  // such as a bidirectional override or an over-long value, names no layer,
  // so the page counts the serving copy and states no copy.
  it('states a valid layer and refuses one that breaks the rule', async () => {
    const note = await openUsage('team-finance');
    expect((note.querySelector('bdi') as HTMLElement).textContent).toBe('team-finance');
    expect(note.textContent).toContain('Counting the copy in team-finance.');

    for (const hostile of ['\u202eevil', 'a'.repeat(3000), 'Team-Finance']) {
      cleanup();
      stubRegistry(shellStubs());
      window.location.hash = usageHref(id, hostile);
      render(<App />);
      await screen.findByRole('heading', { name: 'Usage' });
      expect(screen.queryByTestId('usage-copy')).toBeNull();
      expect(document.body.textContent).not.toContain('\u202e');
    }
  });
});

describe('the usage page follows the address', () => {
  const twoRows: Stub = {
    body: {
      ...(usageEmpty.body as Record<string, unknown>),
      artifacts: ['finance/ap/pay-invoice', 'finance/ap/match-po'].map((artifact) => ({
        artifact_id: artifact,
        type: 'skill',
        layer: 'org-defaults',
        loads: 1,
        syncs: 0,
        search_hits: 0,
        by_client: {},
        by_harness: {},
        last_loaded: null,
        last_synced: null,
      })),
      artifact_count: 2,
      layers: [{ layer: 'org-defaults', loads: 2, syncs: 0, search_hits: 0, by_client: {}, by_harness: {} }],
    },
  };

  function filterField(): HTMLInputElement {
    return screen.getByLabelText('Filter by artifact id');
  }

  /** listReads are the bodies of the artifact list's reads, which carry no
   * granularity, unlike the summary read above the list. */
  function listReads(): Record<string, unknown>[] {
    return usageBodies().filter((body) => body.granularity === undefined);
  }

  async function openUsage(href: string): Promise<void> {
    stubRegistry({ ...shellStubs(), '/v1/usage': twoRows });
    window.location.hash = href;
    render(<App />);
    await screen.findByTestId('usage-count');
  }

  async function expectFullList(): Promise<void> {
    await waitFor(() => {
      expect(screen.getByTestId('usage-count').textContent).toBe('Showing 2 of 2');
    });
    expect(screen.queryByTestId('usage-copy')).toBeNull();
    expect(filterField().value).toBe('');
    expect(listReads().length).toBeGreaterThan(0);
    for (const body of listReads()) {
      expect(body).not.toHaveProperty('artifacts');
      expect(body).not.toHaveProperty('copy_layer');
      expect(body).not.toHaveProperty('query');
    }
  }

  // Spec: §13.10 (Usage), §8.7 — a page opened on a copy states which copy it
  // counts. The sidebar's address names none, so following it from a copy's
  // address lists every artifact and states no copy, and the page sends no
  // read for an empty artifact ID.
  it("leaves the copy for the sidebar's address", async () => {
    await openUsage(usageHref(id, 'org-defaults'));
    expect((await screen.findByTestId('usage-copy')).textContent).toContain('Counting the copy in org-defaults.');
    expect(filterField().value).toBe(id);

    requests.length = 0;
    navigate(usageHref());
    await expectFullList();
    expect(window.location.hash).toBe('#/usage');
  });

  // Spec: §13.10 (Usage), §8.7 — an address that names a copy opens the list
  // on it whether the page was already open or not.
  it("counts the copy a later address names", async () => {
    await openUsage(usageHref());
    await expectFullList();

    requests.length = 0;
    navigate(usageHref(id, 'org-defaults'));
    const note = await screen.findByTestId('usage-copy');
    expect(note.textContent).toContain('Counting the copy in org-defaults.');
    expect(filterField().value).toBe(id);
    await waitFor(() => {
      expect(listReads().length).toBeGreaterThan(0);
    });
    for (const body of listReads()) {
      expect(body).toMatchObject({ artifacts: [id], copy_layer: 'org-defaults' });
    }
  });

  // Spec: §13.10 (Usage) — the page writes the typed filter into the address
  // without a navigation, so the route the shell last parsed still reads
  // `#/usage`. Following the sidebar's link back to it opens the full list
  // that address names.
  it('clears a typed filter when the reader opens the address it was typed on', async () => {
    await openUsage(usageHref());
    fireEvent.change(filterField(), { target: { value: 'match' } });
    await waitFor(() => {
      expect(window.location.hash).toBe('#/usage/match');
    });
    await waitFor(() => {
      expect(listReads().some((body) => body.query === 'match')).toBe(true);
    });

    requests.length = 0;
    navigate(usageHref());
    await expectFullList();
    expect(window.location.hash).toBe('#/usage');
  });
});

describe('the usage page restarts from the address in place', () => {
  const report: Stub = {
    body: {
      ...(usageEmpty.body as Record<string, unknown>),
      layers: [{ layer: 'org-defaults', loads: 0, syncs: 0, search_hits: 0, by_client: {}, by_harness: {} }],
    },
  };

  function filterField(): HTMLInputElement {
    return screen.getByLabelText('Filter by artifact id');
  }

  function listReads(): Record<string, unknown>[] {
    return usageBodies().filter((body) => body.granularity === undefined);
  }

  async function openUsage(href: string): Promise<void> {
    stubRegistry({ ...shellStubs(), '/v1/usage': report });
    window.location.hash = href;
    render(<App />);
    await screen.findByTestId('usage-count');
  }

  function sidebarUsage(): HTMLElement {
    return within(screen.getByRole('navigation', { name: 'Sections' })).getByRole('link', { name: 'Usage' });
  }

  // Spec: §13.10 (Usage) — the browser fires no hashchange for a link to the
  // address it is on, so the sidebar's row announces it. Followed on
  // `#/usage`, the row opens the full list that address names, whether the
  // reader changed a menu the address does not carry or typed a filter the
  // page had not yet written into the address.
  it("opens the full list from the sidebar's row on the address it names", async () => {
    await openUsage(usageHref());
    const menu = screen.getByLabelText<HTMLSelectElement>('Layer');
    fireEvent.change(menu, { target: { value: 'org-defaults' } });
    await waitFor(() => {
      expect(listReads().some((body) => JSON.stringify(body.layers) === '["org-defaults"]')).toBe(true);
    });
    expect(window.location.hash).toBe('#/usage');
    fireEvent.click(sidebarUsage());
    await waitFor(() => {
      expect(screen.getByLabelText<HTMLSelectElement>('Layer').value).toBe('');
    });

    // A filter typed within the debounce has not reached the address yet.
    fireEvent.change(filterField(), { target: { value: 'match' } });
    expect(window.location.hash).toBe('#/usage');
    fireEvent.click(sidebarUsage());
    await waitFor(() => {
      expect(filterField().value).toBe('');
    });
    requests.length = 0;
    await act(async () => {
      await new Promise((resolve) => setTimeout(resolve, 400));
    });
    expect(window.location.hash).toBe('#/usage');
    expect(listReads().every((body) => !('query' in body))).toBe(true);
  });

  // Spec: §13.10 (Usage), §8.7 — a failed summary read takes the list off
  // the page, and the retry draws it again. The list then stands on the
  // address the reader left, here the ID with a suffix typed after leaving
  // the copy, rather than on the copy's address the page opened on.
  it('keeps the filter and the copy the reader left across a retried summary read', async () => {
    await openUsage(usageHref(id, 'org-defaults'));
    fireEvent.click(within(await screen.findByTestId('usage-copy')).getByRole('button', { name: 'Count every layer' }));
    fireEvent.change(filterField(), { target: { value: `${id}-x` } });
    await waitFor(() => {
      expect(window.location.hash).toBe(usageHref(`${id}-x`));
    });

    const answering = globalThis.fetch;
    vi.stubGlobal('fetch', (input: RequestInfo | URL, init?: RequestInit) => {
      if (typeof init?.body === 'string' && init.body.includes('"granularity"')) {
        return Promise.resolve(
          new Response(JSON.stringify({ code: 'registry.unavailable', message: 'down', retryable: true }), {
            status: 503,
            headers: { 'content-type': 'application/json' },
          }),
        );
      }
      return answering(input, init);
    });
    fireEvent.click(screen.getByRole('button', { name: '7d' }));
    await screen.findByText('The usage report did not load.');
    expect(screen.queryByTestId('usage-count')).toBeNull();

    vi.stubGlobal('fetch', answering);
    requests.length = 0;
    fireEvent.click(screen.getByRole('button', { name: 'Try again' }));
    await screen.findByTestId('usage-count');
    expect(filterField().value).toBe(`${id}-x`);
    expect(screen.queryByTestId('usage-copy')).toBeNull();
    await waitFor(() => {
      expect(listReads().length).toBeGreaterThan(0);
    });
    for (const body of listReads()) {
      expect(body).toMatchObject({ query: `${id}-x` });
      expect(body).not.toHaveProperty('copy_layer');
      expect(body).not.toHaveProperty('artifacts');
    }
    expect(window.location.hash).toBe(usageHref(`${id}-x`));
  });
});

describe('the usage tables', () => {
  let wide = false;
  const observers: (() => void)[] = [];
  class FakeResizeObserver {
    private readonly callback: () => void;
    constructor(callback: () => void) {
      this.callback = callback;
    }
    observe(): void {
      observers.push(this.callback);
    }
    unobserve(): void {}
    disconnect(): void {}
  }

  beforeEach(() => {
    wide = false;
    observers.length = 0;
    vi.stubGlobal('ResizeObserver', FakeResizeObserver);
    // jsdom performs no layout, so the region's widths come from the case:
    // a 940px table inside a 313px card while the window is narrow.
    Object.defineProperty(HTMLElement.prototype, 'scrollWidth', {
      configurable: true,
      get(this: HTMLElement) {
        return this.classList.contains('usage-table-scroll') ? (wide ? 940 : 313) : 0;
      },
    });
    Object.defineProperty(HTMLElement.prototype, 'clientWidth', {
      configurable: true,
      get(this: HTMLElement) {
        return this.classList.contains('usage-table-scroll') ? 313 : 0;
      },
    });
  });

  afterEach(() => {
    Reflect.deleteProperty(HTMLElement.prototype, 'scrollWidth');
    Reflect.deleteProperty(HTMLElement.prototype, 'clientWidth');
  });

  // Spec: §13.10 (Usage) — a list with no match says so where the reader
  // looks: the message spans the card under the scroll region rather than
  // the table's minimum width, which put it off screen at 375px, and the card
  // clips the scrolled header to its corners.
  it('states an empty list across the card rather than inside the scrolled table', async () => {
    stubRegistry(shellStubs());
    window.location.hash = usageHref('zzz-nothing');
    render(<App />);
    const message = await screen.findByText('No artifacts match.');
    const list = screen.getByRole('table', { name: 'Usage by artifact' });
    const region = list.closest('.usage-table-scroll') as HTMLElement;
    const card = region.parentElement as HTMLElement;
    expect(region.contains(message)).toBe(false);
    expect(list.contains(message)).toBe(false);
    expect(card.classList.contains('usage-table-card')).toBe(true);
    expect(card.contains(message)).toBe(true);
    expect(window.getComputedStyle(card).overflow).toBe('hidden');
    const empty = message.closest('.empty') as HTMLElement;
    expect(empty.parentElement).toBe(card);
  });

  // Spec: §13.10 (Usage) — a table that scrolls sideways sits in a named
  // region in the tab order, so a keyboard reader can scroll it, and a table
  // that fits its card is neither a tab stop nor named as scrolling.
  it('makes the card a named tab stop only while the table overflows it', async () => {
    stubRegistry(shellStubs());
    window.location.hash = usageHref(id);
    render(<App />);
    const list = await screen.findByRole('table', { name: 'Usage by artifact' });
    const card = list.parentElement as HTMLElement;
    expect(screen.queryByRole('region', { name: 'Usage by artifact, scrolls sideways' })).toBeNull();
    expect(card.hasAttribute('tabindex')).toBe(false);

    wide = true;
    act(() => {
      for (const report of observers) report();
    });
    const region = screen.getByRole('region', { name: 'Usage by artifact, scrolls sideways' });
    expect(region).toBe(card);
    expect(region.tabIndex).toBe(0);

    wide = false;
    act(() => {
      for (const report of observers) report();
    });
    expect(screen.queryByRole('region', { name: 'Usage by artifact, scrolls sideways' })).toBeNull();
    expect(card.hasAttribute('tabindex')).toBe(false);
  });
});

describe('the layer mark', () => {
  it('names the serving layer on a search row and on no row without one', async () => {
    stubRegistry({
      '/v1/ui/session': { body: posture },
      '/v1/search_artifacts': {
        body: {
          total_matched: 2,
          results: [
            { id, type: 'skill', version: '1.3.0', layer: 'alice-personal', score: 2 },
            { id: 'finance/ap/match-po', type: 'skill', version: '2.0.1', score: 1 },
          ],
        },
      },
      '/v1/usage': usageEmpty,
    });
    window.location.hash = searchHref('pay invoice');
    render(<App />);
    const surface = await screen.findByLabelText('Search');
    const marks = await within(surface).findAllByTestId('row-layer');
    expect(marks.map((mark) => mark.textContent)).toEqual(['from alice-personal']);
    const rows = within(surface).getAllByRole('listitem').filter((row) => row.classList.contains('artifact-row'));
    expect(within(rows[1]).queryByTestId('row-layer')).toBeNull();
    // The row's link opens the copy the reader is served, which is the copy
    // the mark names.
    expect(within(rows[0]).getByRole('link', { name: id }).getAttribute('href')).toBe(artifactHref(id));
    // The search rows read the usage without copy_layer.
    await waitFor(() => {
      expect(usageBodies().length).toBeGreaterThan(0);
    });
    expect(usageBodies().every((body) => !('copy_layer' in body))).toBe(true);
  });

  // Spec: §13.10 (Domain browser, Usage) — the Artifact cell of the domain
  // table names the row's layer as "from" and the layer, a row without the
  // member names none, and the Loads column reads the usage without
  // copy_layer.
  it('names the serving layer on a domain table row', async () => {
    stubRegistry({
      '/v1/ui/session': { body: posture },
      '/v1/load_domain': { body: { path: 'finance/ap', subdomains: [], notable: [] } },
      '/v1/domain_artifacts': {
        body: {
          path: 'finance/ap',
          include_subdomains: false,
          direct_count: 2,
          subtree_count: 2,
          matched: 2,
          artifacts: [
            { id, type: 'skill', version: '1.3.0', layer: 'alice-personal', description: '', tags: [], domain: 'finance/ap' },
            { id: 'finance/ap/match-po', type: 'skill', version: '2.0.1', description: '', tags: [], domain: 'finance/ap' },
          ],
          next_cursor: null,
        },
      },
      '/v1/usage': usageEmpty,
    });
    window.location.hash = domainHref('finance/ap');
    render(<App />);
    const browser = await screen.findByLabelText('Domain browser');
    const marks = await within(browser).findAllByTestId('row-layer');
    expect(marks.map((mark) => mark.textContent)).toEqual(['from alice-personal']);
    const table = within(browser).getByRole('table', { name: 'Artifacts' });
    const match = within(table).getByRole('link', { name: 'match-po' }).closest('tr') as HTMLElement;
    expect(within(match).queryByTestId('row-layer')).toBeNull();
    // The row's link opens the copy the reader is served.
    expect(within(table).getByRole('link', { name: 'pay-invoice' }).getAttribute('href')).toBe(artifactHref(id));
    await waitFor(() => {
      expect(usageBodies().length).toBeGreaterThan(0);
    });
    expect(usageBodies().every((body) => !('copy_layer' in body))).toBe(true);
  });
  it('escapes, isolates, and bounds the layer name', async () => {
    const long = `${'a'.repeat(200)}‮`;
    stubRegistry({
      '/v1/ui/session': { body: posture },
      '/v1/search_artifacts': {
        body: { total_matched: 1, results: [{ id, type: 'skill', version: '1.3.0', layer: long, score: 1 }] },
      },
      '/v1/usage': usageEmpty,
    });
    window.location.hash = searchHref('pay');
    render(<App />);
    const mark = await screen.findByTestId('row-layer');
    const run = mark.querySelector('bdi');
    expect(run).not.toBeNull();
    expect(Array.from(run?.textContent ?? '')).toHaveLength(96);
    expect(run?.textContent).toMatch(/\\u202e$/);
    expect(run?.textContent).not.toContain('‮');
    expect(run?.getAttribute('title')).toBe(`${'a'.repeat(200)}\\u202e`);
  });
});

// Findings of the review of #385. A control that leads to the latest version
// drops the pin, so it is offered only where the address names one, and the
// served-from line is drawn only on an address that names no layer, where the
// copy banner does not state the serving layer beside it.
//
// Spec: §13.10
describe('a held page', () => {
  it('offers no way to the latest version where the address names none', async () => {
    const viewer = await openViewer(artifactHref(id), {
      [loadURL()]: { body: copyOf('team-finance', '2.0.0') },
      [loadURL('', 'team-finance')]: notFound,
    });
    await within(viewer).findByText('Pay invoice from team-finance at 2.0.0');
    navigate(artifactHref(id, { layer: 'team-finance' }));
    const refusal = await within(viewer).findByTestId('copy-refused');
    expect(within(refusal).queryByRole('button', { name: 'Show latest' })).toBeNull();

    // The refusal of an address that names no layer follows the same rule.
    cleanup();
    requests.length = 0;
    const pinned = await openViewer(artifactHref(id, { version: '1.0.0' }), {
      [loadURL('1.0.0')]: { body: copyOf('team-finance', '1.0.0') },
      [loadURL()]: { status: 500, body: { code: 'registry.unavailable', message: 'down', retryable: true } },
    });
    await within(pinned).findByText('Pay invoice from team-finance at 1.0.0');
    navigate(artifactHref(id));
    const refused = await within(pinned).findByTestId('version-refused');
    expect(within(refused).queryByRole('button', { name: 'Show latest' })).toBeNull();
  });

  it('draws no served-from line under an address that names a layer', async () => {
    const viewer = await openViewer(artifactHref(id), {
      [loadURL()]: { body: copyOf('team-finance', '2.0.0', { overrides: ['org-defaults'] }) },
      [loadURL('', 'team-finance')]: notFound,
    });
    expect((await within(viewer).findByTestId('served-from')).textContent).toBe(
      'Served from team-finance. Overrides org-defaults.',
    );
    navigate(artifactHref(id, { layer: 'team-finance' }));
    await within(viewer).findByTestId('copy-refused');
    // The page holds the bare answer, which carries overrides, and the copy
    // banner states the serving layer from the second read.
    expect(within(viewer).getByText('Pay invoice from team-finance at 2.0.0')).toBeTruthy();
    expect(within(viewer).queryByTestId('served-from')).toBeNull();
  });

  it('offers the read of the latest version on a held page under a layer address that names no version', async () => {
    const viewer = await openViewer(artifactHref(id, { version: '1.0.0', layer: 'multi' }), {
      [loadURL('1.0.0', 'multi')]: { body: copyOf('multi', '1.0.0') },
      [loadURL('', 'multi')]: { body: copyOf('multi', '2.0.0'), later: { ...notFound, later: { body: copyOf('multi', '2.0.0') } } },
      [loadURL()]: { body: copyOf('team-finance', '3.0.0') },
    });
    const notice = await within(viewer).findByTestId('older-version');
    expect(within(notice).getByRole('button', { name: 'Go to v2.0.0' })).toBeTruthy();
    navigate(artifactHref(id, { layer: 'multi' }));
    await within(viewer).findByTestId('copy-refused');
    const held = within(viewer).getByTestId('older-version');
    expect(held.textContent).toContain('Viewing v1.0.0');
    // The address names no version, so the control that leads to the latest
    // version reads the address on screen again rather than writing it.
    expect(within(held).queryByRole('button', { name: /^Go to/ })).toBeNull();
    const reads = loads().filter((r) => r.url === loadURL('', 'multi')).length;
    fireEvent.click(within(held).getByRole('button', { name: 'Load the latest version' }));
    await within(viewer).findByText('Pay invoice from multi at 2.0.0');
    expect(loads().filter((r) => r.url === loadURL('', 'multi'))).toHaveLength(reads + 1);
    expect(window.location.hash).toBe(artifactHref(id, { layer: 'multi' }));
    expect(within(viewer).queryByTestId('older-version')).toBeNull();
    expect(within(viewer).queryByTestId('copy-refused')).toBeNull();
  });

  it('offers the read of the latest version on a held page under a bare address whose read failed', async () => {
    const viewer = await openViewer(artifactHref(id, { version: '1.0.0' }), {
      [loadURL('1.0.0')]: { body: copyOf('team-finance', '1.0.0') },
      [loadURL()]: {
        body: copyOf('team-finance', '2.0.0'),
        later: {
          status: 503,
          body: { code: 'registry.unavailable', message: 'down', retryable: true },
          later: { body: copyOf('team-finance', '2.0.0') },
        },
      },
    });
    const notice = await within(viewer).findByTestId('older-version');
    expect(within(notice).getByRole('button', { name: 'Go to v2.0.0' })).toBeTruthy();
    navigate(artifactHref(id));
    await within(viewer).findByTestId('version-refused');
    const held = within(viewer).getByTestId('older-version');
    expect(held.textContent).toContain('Viewing v1.0.0');
    expect(within(held).queryByRole('button', { name: /^Go to/ })).toBeNull();
    const reads = loads().filter((r) => r.url === loadURL()).length;
    fireEvent.click(within(held).getByRole('button', { name: 'Load the latest version' }));
    await within(viewer).findByText('Pay invoice from team-finance at 2.0.0');
    expect(loads().filter((r) => r.url === loadURL())).toHaveLength(reads + 1);
    expect(window.location.hash).toBe(artifactHref(id));
    expect(within(viewer).queryByTestId('older-version')).toBeNull();
    expect(within(viewer).queryByTestId('version-refused')).toBeNull();
    // The control removed itself, so the version control takes the focus.
    await waitFor(() => {
      expect(document.activeElement).toBe(within(viewer).getByRole('button', { name: /^Version / }));
    });
  });

  // A held page under an address that names no version, which
  // already shows the latest version, has no older-version notice and no pin
  // to drop. The banner for a failed read offers "Try again", which reads the
  // address on screen again, so the outage is recoverable without a reload.
  it('retries a failed read on a held page that already shows the latest version', async () => {
    const viewer = await openViewer(artifactHref(id, { version: '2.0.0' }), {
      [loadURL('2.0.0')]: { body: copyOf('team-finance', '2.0.0') },
      [loadURL()]: {
        body: copyOf('team-finance', '2.0.0'),
        later: {
          status: 503,
          body: { code: 'registry.unavailable', message: 'down', retryable: true },
          later: { body: copyOf('team-finance', '2.0.0') },
        },
      },
    });
    await within(viewer).findByText('Pay invoice from team-finance at 2.0.0');
    navigate(artifactHref(id));
    const refused = await within(viewer).findByTestId('version-refused');
    expect(within(viewer).queryByTestId('older-version')).toBeNull();
    expect(within(refused).queryByRole('button', { name: 'Show latest' })).toBeNull();
    // The control follows the line that states what the page still shows.
    const still = within(refused).getByText('Still showing version 2.0.0.');
    const again = within(refused).getByRole('button', { name: 'Try again' });
    expect(still.compareDocumentPosition(again) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    const reads = loads().filter((r) => r.url === loadURL()).length;
    again.focus();
    fireEvent.click(again);
    await waitFor(() => {
      expect(within(viewer).queryByTestId('version-refused')).toBeNull();
    });
    expect(loads().filter((r) => r.url === loadURL())).toHaveLength(reads + 1);
    expect(window.location.hash).toBe(artifactHref(id));
    expect(within(viewer).getByText('Pay invoice from team-finance at 2.0.0')).toBeTruthy();
    // The read answered and removed the control, so the version control takes
    // the focus, as it does after "Load the latest version".
    await waitFor(() => {
      expect(document.activeElement).toBe(within(viewer).getByRole('button', { name: /^Version / }));
    });
  });

  // A pinned address's banner holds both controls in one row after the line
  // that states what the page still shows, rather than one control above that
  // line and the other below it.
  it('puts "Try again" and "Show latest" in one row after the held version', async () => {
    const viewer = await openViewer(artifactHref(id, { version: '1.0.0' }), {
      [loadURL('1.0.0')]: {
        body: copyOf('team-finance', '1.0.0'),
        later: { status: 503, body: { code: 'registry.unavailable', message: 'down', retryable: true } },
      },
      [loadURL()]: { body: copyOf('team-finance', '2.0.0') },
    });
    await within(viewer).findByText('Pay invoice from team-finance at 1.0.0');
    navigate(artifactHref(id, { version: '2.0.0' }));
    navigate(artifactHref(id, { version: '1.0.0' }));
    const refused = await within(viewer).findByTestId('version-refused');
    const again = within(refused).getByRole('button', { name: 'Try again' });
    const latest = within(refused).getByRole('button', { name: 'Show latest' });
    expect(again.parentElement).toBe(latest.parentElement);
    expect(again.parentElement?.className).toBe('banner-actions');
    expect(refused.lastElementChild).toBe(again.parentElement);
  });

  // Where the older-version notice already offers "Load the
  // latest version", which issues the same read, the banner offers no second
  // control for it.
  it('offers no second retry beside the read of the latest version', async () => {
    const viewer = await openViewer(artifactHref(id, { version: '1.0.0' }), {
      [loadURL('1.0.0')]: { body: copyOf('team-finance', '1.0.0') },
      [loadURL()]: {
        body: copyOf('team-finance', '2.0.0'),
        later: { status: 503, body: { code: 'registry.unavailable', message: 'down', retryable: true } },
      },
    });
    await within(viewer).findByTestId('older-version');
    navigate(artifactHref(id));
    const refused = await within(viewer).findByTestId('version-refused');
    expect(within(viewer).getByRole('button', { name: 'Load the latest version' })).toBeTruthy();
    expect(within(refused).queryByRole('button', { name: 'Try again' })).toBeNull();
  });
});

// The serving-layer reads of #385 and the Attestations tab of #392 meet on one
// page: the address names a layer's copy and the open tab together, the tab
// and the rail describe the copy on screen, and every control that moves the
// address keeps both parts.
//
// Spec: §13.10 (Artifact viewer), §4.2 (Layer-qualified references), §4.6 (Same-ID copies)
describe('the Attestations tab of a copy', () => {
  const verifiedCopy = {
    attestation_outcome: { outcome: 'verified', evaluated_at: '2026-11-30T10:00:00Z' },
    attestations: [
      {
        digest: `sha256:${'ab'.repeat(32)}`,
        predicate_type: 'https://slsa.dev/provenance/v1',
        verdict: 'verified',
        signer: {
          instance: 'public-good',
          issuer: 'https://token.actions.githubusercontent.com',
          identity: 'https://github.com/acme/skills/.github/workflows/podium-attest.yml@refs/heads/main',
        },
        attested_at: '2026-11-30T09:00:00Z',
      },
    ],
  };

  it('opens on the tab under an address that names a layer, beside the copy banner', async () => {
    const viewer = await openViewer(artifactHref(id, { layer: 'team-finance', tab: 'attestations' }), {
      [loadURL('', 'team-finance')]: { body: copyOf('team-finance', '1.2.0', verifiedCopy) },
      [loadURL()]: { body: copyOf('alice-personal', '1.3.0', { overrides: ['team-finance'] }) },
    });
    const tab = await within(viewer).findByTestId('attestations-tab');
    expect(screen.getByRole('tab', { name: 'Attestations' }).getAttribute('aria-selected')).toBe('true');
    expect(tab.textContent).toContain('Verified by this registry at ingest');
    expect(tab.textContent).toContain('Checked against the trust policy of team-finance');
    // The banner states the copy on screen and the copy the reader is served,
    // and the rail names the layer that served the copy on screen.
    const banner = await within(viewer).findByTestId('copy-banner');
    expect(banner.textContent).toContain('Reading the copy in team-finance.');
    expect(banner.textContent).toContain('You are served the copy in alice-personal.');
    expect(within(screen.getByTestId('rail-provenance')).getByText('team-finance')).toBeTruthy();
    // The response to a qualified read carries no overrides, so no served-from
    // line stands beside the banner.
    expect(within(viewer).queryByTestId('served-from')).toBeNull();
    // The rail's Authorship link opens the tab of the same copy.
    expect(screen.getByTestId('rail-authorship-link').getAttribute('href')).toBe(
      `#/artifact/${encodedID}@layer:team-finance?tab=attestations`,
    );
    expect(loads().map((r) => r.url).sort()).toEqual([loadURL(), loadURL('', 'team-finance')].sort());
  });

  it('keeps the layer when another tab opens and keeps the tab when the version moves', async () => {
    const viewer = await openViewer(artifactHref(id, { layer: 'team-finance', tab: 'attestations' }), {
      [loadURL('', 'team-finance')]: { body: copyOf('team-finance', '2.0.0', verifiedCopy) },
      [loadURL('1.0.0', 'team-finance')]: { body: copyOf('team-finance', '1.0.0', verifiedCopy) },
      [loadURL()]: { body: copyOf('alice-personal', '3.0.0') },
    });
    await within(viewer).findByTestId('attestations-tab');
    fireEvent.click(screen.getByRole('tab', { name: 'Frontmatter' }));
    expect(window.location.hash).toBe(`#/artifact/${encodedID}@layer:team-finance?tab=frontmatter`);
    fireEvent.click(screen.getByRole('tab', { name: 'Attestations' }));
    expect(window.location.hash).toBe(`#/artifact/${encodedID}@layer:team-finance?tab=attestations`);
    // The version control stays in the layer and keeps the open tab.
    fireEvent.click(within(viewer).getByRole('button', { name: /^Version / }));
    fireEvent.change(within(viewer).getByLabelText('Version'), { target: { value: '1.0.0' } });
    fireEvent.keyDown(within(viewer).getByLabelText('Version'), { key: 'Enter' });
    // The list read for the typed text is refused here, so Enter waits for it
    // and then opens the typed text.
    await waitFor(() => {
      expect(window.location.hash).toBe(`#/artifact/${encodedID}@layer:team-finance@1.0.0?tab=attestations`);
    });
    const notice = await screen.findByTestId('older-version');
    expect(await screen.findByTestId('attestations-tab')).toBeTruthy();
    expect(screen.getByTestId('rail-authorship-link').getAttribute('href')).toBe(
      `#/artifact/${encodedID}@layer:team-finance@1.0.0?tab=attestations`,
    );
    expect(loads().map((r) => r.url)).toContain(loadURL('1.0.0', 'team-finance'));
    // The way back to the latest version stays in the layer with the tab.
    fireEvent.click(within(notice).getByRole('button', { name: 'Go to v2.0.0' }));
    expect(window.location.hash).toBe(`#/artifact/${encodedID}@layer:team-finance?tab=attestations`);
  });

  // Spec: §13.10 (Artifact viewer), §4.2 (Layer-qualified references),
  // §4.7.9 — the command names the copy on the page: on an address that names
  // a layer it carries `@layer:` and the layer ID, and its note
  // names the latest version of that copy rather than of the copy the reader
  // is served.
  it('names the copy on the page in the verify command and its note', async () => {
    const viewer = await openViewer(artifactHref(id, { version: '1.0.0', layer: 'acme.legal', tab: 'attestations' }), {
      [loadURL('1.0.0', 'acme.legal')]: { body: copyOf('acme.legal', '1.0.0', verifiedCopy) },
      [loadURL('', 'acme.legal')]: { body: copyOf('acme.legal', '2.0.0', verifiedCopy) },
      [loadURL()]: { body: copyOf('alice-personal', '3.0.0', verifiedCopy) },
    });
    await within(viewer).findByTestId('attestations-tab');
    expect(screen.getByTestId('attest-command').textContent).toBe('podium verify finance/ap/pay-invoice@layer:acme.legal');
    await waitFor(() => {
      expect(screen.getByTestId('attest-verify').textContent).toContain('The command checks the latest version, v2.0.0.');
    });
    expect(screen.getByTestId('attest-verify').textContent).not.toContain('v3.0.0');

    cleanup();
    requests.length = 0;
    const latest = await openViewer(artifactHref(id, { layer: 'team-finance', tab: 'attestations' }), {
      [loadURL('', 'team-finance')]: { body: copyOf('team-finance', '2.0.0', verifiedCopy) },
      [loadURL()]: { body: copyOf('alice-personal', '3.0.0', verifiedCopy) },
    });
    await within(latest).findByTestId('attestations-tab');
    expect(screen.getByTestId('attest-command').textContent).toBe('podium verify finance/ap/pay-invoice@layer:team-finance');
    expect(screen.getByTestId('attest-verify').textContent).toContain('The command checks the latest version, v2.0.0.');
  });

  // Spec: §13.10 (Artifact viewer) — the UI reads a tab name the viewer does
  // not have as the Rendered tab and rewrites the address to the tab it
  // shows, also when the reader reaches that address from the Rendered tab,
  // where the route reads the same tab as before.
  it.each([
    ['names a layer', { layer: 'team-finance' }],
    ['names no layer', {}],
  ])('rewrites an unknown tab name reached from the Rendered tab on an address that %s', async (_, address) => {
    const viewer = await openViewer(artifactHref(id, address), {
      [loadURL('', 'team-finance')]: { body: copyOf('team-finance', '2.0.0') },
      [loadURL()]: { body: copyOf('team-finance', '2.0.0') },
    });
    await within(viewer).findByText('Pay invoice from team-finance at 2.0.0');
    const canonical = artifactHref(id, address);
    expect(window.location.hash).toBe(canonical);
    navigate(`${canonical}?tab=bogus`);
    await waitFor(() => {
      expect(window.location.hash).toBe(canonical);
    });
    expect(screen.getByRole('tab', { name: 'Rendered' }).getAttribute('aria-selected')).toBe('true');
  });

  it('keeps the bare command on an address that names no layer', async () => {
    const viewer = await openViewer(artifactHref(id, { tab: 'attestations' }), {
      [loadURL()]: { body: copyOf('alice-personal', '1.3.0', verifiedCopy) },
    });
    await within(viewer).findByTestId('attestations-tab');
    expect(screen.getByTestId('attest-command').textContent).toBe('podium verify finance/ap/pay-invoice');
    expect(screen.getByTestId('attest-verify').textContent).toContain('The command checks the latest version, v1.3.0.');
  });

  it('draws the served-from line beside the tab under an address that names no layer', async () => {
    const viewer = await openViewer(artifactHref(id, { tab: 'attestations' }), {
      [loadURL()]: { body: copyOf('alice-personal', '1.3.0', { ...verifiedCopy, overrides: ['team-finance'] }) },
    });
    await within(viewer).findByTestId('attestations-tab');
    const line = await within(viewer).findByTestId('served-from');
    expect(line.textContent).toBe('Served from alice-personal. Overrides team-finance.');
    expect(within(line).getByRole('link', { name: 'team-finance' }).getAttribute('href')).toBe(
      artifactHref(id, { layer: 'team-finance' }),
    );
    expect(within(viewer).queryByTestId('copy-banner')).toBeNull();
    expect(screen.getByTestId('rail-authorship-link').getAttribute('href')).toBe(
      `#/artifact/${encodedID}?tab=attestations`,
    );
  });
});

// A row carries the outcome of its latest version and the layer that serves
// the reader the artifact, and the two marks stand together.
//
// Spec: §13.10 (Search, Domain browser)
describe('the outcome and layer marks of one row', () => {
  it('draws both marks on a search row, and the layer mark alone on an unchecked row', async () => {
    stubRegistry({
      '/v1/ui/session': { body: posture },
      '/v1/search_artifacts': {
        body: {
          total_matched: 2,
          results: [
            {
              id,
              type: 'skill',
              version: '1.3.0',
              layer: 'alice-personal',
              attestation_outcome: { outcome: 'failed', failure: { code: 'attestation.unsigned' } },
              score: 2,
            },
            { id: 'finance/ap/match-po', type: 'skill', version: '2.0.1', layer: 'team-finance', score: 1 },
          ],
        },
      },
      '/v1/usage': usageEmpty,
    });
    window.location.hash = searchHref('pay invoice');
    render(<App />);
    const surface = await screen.findByLabelText('Search');
    await within(surface).findAllByTestId('row-layer');
    const rows = within(surface).getAllByRole('listitem').filter((row) => row.classList.contains('artifact-row'));
    expect(within(rows[0]).getByTestId('row-outcome').textContent).toContain('Failed');
    expect(within(rows[0]).getByTestId('row-layer').textContent).toBe('from alice-personal');
    expect(within(rows[1]).queryByTestId('row-outcome')).toBeNull();
    expect(within(rows[1]).getByTestId('row-layer').textContent).toBe('from team-finance');
  });

  it('draws both marks on a row of the domain table', async () => {
    stubRegistry({
      '/v1/ui/session': { body: posture },
      '/v1/load_domain': { body: { path: 'platform', subdomains: [], notable: [] } },
      '/v1/domain_artifacts': {
        body: {
          path: 'platform',
          include_subdomains: false,
          direct_count: 2,
          subtree_count: 2,
          matched: 2,
          artifacts: [
            { id: 'platform/lint', type: 'rule', version: '1.0.0', layer: 'team-platform', attestation_outcome: { outcome: 'verified' }, description: '', tags: [], domain: 'platform' },
            { id: 'platform/triage', type: 'skill', version: '1.0.0', description: '', tags: [], domain: 'platform' },
          ],
          next_cursor: null,
        },
      },
      '/v1/usage': usageEmpty,
    });
    window.location.hash = domainHref('platform');
    render(<App />);
    const browser = await screen.findByLabelText('Domain browser');
    const table = within(browser).getByRole('table', { name: 'Artifacts' });
    const lint = (await within(table).findByRole('link', { name: 'lint' })).closest('tr') as HTMLElement;
    expect(within(lint).getByTestId('row-outcome')).toBeTruthy();
    expect(within(lint).getByTestId('row-layer').textContent).toBe('from team-platform');
  });
});
