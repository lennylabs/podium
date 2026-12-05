// The trust floor page: the admin entry the navigation carries, the floor and
// the layers it makes invalid, the update control each listed layer carries
// where the layer panel's rule admits the update, how the page states a
// refused or failed read, and the layer panel's coverage link while the
// panel's own read is in flight or failed. Each case drives the page through
// its own API calls against a stubbed registry and asserts what it renders,
// because every value the page states is what the registry served.
//
// Spec: §13.10 (Trust floor, Layer panel), §7.3.1 (Trust floor read), §7.3.4

import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { App } from './App';
import type { FloorReason, LayerRecord } from './api';
import { invalidateDomainReads } from './api';
import { displayLimit } from './attestation';
import { parseRoute, routeAnnouncement, routeKey, routeTitle, trustFloorHref } from './route';
import type { LayerCapabilities } from './session';
import { LayerPanel } from './surfaces/LayerPanel';
import { TrustFloor } from './surfaces/TrustFloor';

import stylesheet from './index.css?raw';

import './index.css';

interface Stub {
  status?: number;
  body?: unknown;
  /** raw is a body sent as it stands, such as a gateway's HTML page. */
  raw?: string;
  /** hangs leaves the request unanswered. */
  hangs?: boolean;
  /** fails rejects the request as a network failure does. */
  fails?: boolean;
  /** after holds the answer until the promise settles. */
  after?: Promise<void>;
}

type Answer = Stub | ((init: RequestInit | undefined) => Stub);

let requests: { url: URL; init: RequestInit | undefined }[] = [];

/** stubRegistry answers each path from the table, and any other path with a
 * 404 envelope. A function answer reads the request, which is how a layer
 * update answers its PATCH apart from the list read on the same path. */
function stubRegistry(answers: Record<string, Answer>): void {
  vi.stubGlobal(
    'fetch',
    vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
      const url = new URL(String(input), 'http://registry.test');
      requests.push({ url, init });
      const answer = answers[url.pathname];
      const stub: Stub =
        answer === undefined
          ? { status: 404, body: { code: 'registry.not_found', message: 'no stub' } }
          : typeof answer === 'function'
            ? answer(init)
            : answer;
      if (stub.hangs === true) {
        return new Promise<Response>(() => undefined);
      }
      if (stub.fails === true) {
        return Promise.reject(new TypeError('Failed to fetch'));
      }
      const response = () =>
        new Response(stub.raw ?? JSON.stringify(stub.body ?? {}), {
          status: stub.status ?? 200,
          headers: { 'content-type': stub.raw === undefined ? 'application/json' : 'text/html' },
        });
      return stub.after === undefined ? Promise.resolve(response()) : stub.after.then(response);
    }),
  );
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

const admin: LayerCapabilities = { manage_any_layer: true };
const member: LayerCapabilities = { manage_any_layer: false };

/** floor is a read whose floor sets every part, with the given invalid
 * layers. */
function floor(layers: unknown[] = [], extra: Record<string, unknown> = {}) {
  return {
    source: 'deployment',
    trust_floor_mode: 'warn',
    trust_floor_require_types: ['hook', 'mcp-server'],
    trust_floor_signers: [
      {
        issuer: 'https://token.actions.githubusercontent.com',
        source_repository_owner: 'https://github.com/acme',
        source_repository_ref: 'refs/heads/main',
      },
    ],
    layers_invalid_under_floor: layers,
    ...extra,
  };
}

function layerRecord(id: string, fields: Partial<LayerRecord> = {}): LayerRecord {
  return { id, source_type: 'git', repo: `https://github.com/acme/${id}`, order: 0, ...fields };
}

function renderPage(
  read: Answer,
  layers: Answer,
  {
    caps = admin,
    subject = 'alice@acme.com',
    readOnly = false,
  }: { caps?: LayerCapabilities; subject?: string; readOnly?: boolean } = {},
): void {
  stubRegistry({ '/v1/layers/trust_floor': read, '/v1/layers': layers });
  render(<TrustFloor caps={caps} subject={subject} readOnly={readOnly} />);
}

/** entryOf is the listed layer whose ID reads `id`. */
function entryOf(id: string): HTMLElement {
  const entry = screen.getAllByTestId('floor-layer').find((item) => item.querySelector('.floor-layer-id')?.textContent === id);
  if (entry === undefined) {
    throw new Error(`no listed layer ${id}`);
  }
  return entry;
}

describe('the trust floor route', () => {
  it('addresses the page under the admin head', () => {
    expect(parseRoute(trustFloorHref)).toEqual({ name: 'trustFloor' });
    expect(parseRoute('#/admin/other')).toBeNull();
    const route = { name: 'trustFloor' } as const;
    expect(routeKey(route)).toBe('admin/trust');
    expect(routeTitle(route)).toBe('Trust');
    expect(routeAnnouncement(route)).toBe('Trust');
  });
});

describe('the admin entry', () => {
  const session = (caps: unknown) => ({
    body: {
      identity_provider_configured: true,
      public_mode: false,
      browser_auth: { enabled: false },
      subject: 'alice@acme.com',
      layer_capabilities: caps,
    },
  });
  const shell = { '/v1/load_domain': { body: { path: '', subdomains: [], notable: [] } }, '/v1/catalog': { body: { ids: [] } } };

  async function nav(): Promise<HTMLElement> {
    render(<App />);
    const sections = await screen.findByRole('navigation', { name: 'Sections' });
    await within(sections).findByRole('link', { name: /Layers/ });
    return sections;
  }

  // Spec: §13.10 (Trust floor). The posture read's manage_any_layer is true
  // exactly where the trust floor read admits the caller.
  it('stands in the navigation where manage_any_layer is true', async () => {
    stubRegistry({ ...shell, '/v1/ui/session': session({ manage_any_layer: true }) });
    const sections = await nav();
    const entry = await within(sections).findByRole('link', { name: 'Trust' });
    expect(entry.getAttribute('href')).toBe('#/admin/trust');
    expect(entry.getAttribute('aria-current')).toBeNull();
  });

  it('is absent where manage_any_layer is false', async () => {
    stubRegistry({ ...shell, '/v1/ui/session': session({ manage_any_layer: false }) });
    const sections = await nav();
    expect(within(sections).queryByRole('link', { name: 'Trust' })).toBeNull();
  });

  // A public-mode registry reports the member false for a browser, which
  // sends no operator token.
  it('is absent in public mode', async () => {
    stubRegistry({
      ...shell,
      '/v1/ui/session': {
        body: {
          identity_provider_configured: false,
          public_mode: true,
          browser_auth: { enabled: false },
          layer_capabilities: { manage_any_layer: false },
        },
      },
    });
    const sections = await nav();
    expect(within(sections).queryByRole('link', { name: 'Trust' })).toBeNull();
  });

  it('is absent where the posture read did not answer', async () => {
    stubRegistry({ ...shell, '/v1/ui/session': { status: 503, raw: 'unavailable' } });
    const sections = await nav();
    expect(within(sections).queryByRole('link', { name: 'Trust' })).toBeNull();
  });

  it('opens the page and marks its own entry current', async () => {
    stubRegistry({
      ...shell,
      '/v1/ui/session': session({ manage_any_layer: true }),
      '/v1/layers/trust_floor': { body: floor() },
      '/v1/layers': { body: { layers: [] } },
    });
    window.history.replaceState(null, '', trustFloorHref);
    const sections = await nav();
    await screen.findByTestId('floor-setting');
    expect(document.title).toBe('Trust · Podium');
    expect(within(sections).getByRole('link', { name: 'Trust' }).getAttribute('aria-current')).toBe('page');
    expect(within(sections).getByRole('link', { name: /Layers/ }).getAttribute('aria-current')).toBeNull();
  });
});

describe('the floor', () => {
  it('states the mode, the required types, and each signer entry by its members', async () => {
    renderPage({ body: floor() }, { body: { layers: [] } });
    const part = await screen.findByTestId('floor-setting');
    expect(within(part).getByTestId('floor-mode').textContent).toBe('warn');
    expect(within(part).getByTestId('floor-types').textContent).toBe('hook, mcp-server');
    const entry = within(part).getByTestId('floor-signer');
    const facts = [...entry.querySelectorAll('.rail-fact')].map((fact) => fact.textContent);
    expect(facts).toEqual([
      'issuerhttps://token.actions.githubusercontent.com',
      'source ownerhttps://github.com/acme',
      'source refrefs/heads/main',
    ]);
    expect(screen.queryByTestId('floor-none')).toBeNull();
  });

  // Spec: §13.10 (Trust floor). An empty mode with both lists empty is no
  // floor at all.
  it('states that the tenant sets no floor', async () => {
    renderPage(
      {
        body: {
          source: 'deployment',
          trust_floor_mode: '',
          trust_floor_require_types: null,
          trust_floor_signers: null,
          layers_invalid_under_floor: [],
        },
      },
      { body: { layers: [] } },
    );
    expect((await screen.findByTestId('floor-none')).textContent).toBe('The tenant sets no floor.');
    expect(screen.queryByTestId('floor-mode')).toBeNull();
    expect(screen.queryByText(/default/)).toBeNull();
  });

  // An empty mode beside a list that is not empty is a floor that sets no
  // minimum mode, which is not the `default` an empty layer mode reads as.
  it('states an empty mode beside a list as a floor that sets no minimum mode', async () => {
    renderPage(
      { body: floor([], { trust_floor_mode: '', trust_floor_require_types: null }) },
      { body: { layers: [] } },
    );
    expect((await screen.findByTestId('floor-mode')).textContent).toBe('The floor sets no minimum mode.');
    expect(screen.getByTestId('floor-types').textContent).toBe('none');
    expect(screen.getAllByTestId('floor-signer')).toHaveLength(1);
    expect(screen.queryByTestId('floor-none')).toBeNull();
    expect(screen.queryByTestId('trust-mode')).toBeNull();
  });

  it('states an empty signer list as one that admits every signer', async () => {
    renderPage({ body: floor([], { trust_floor_signers: null }) }, { body: { layers: [] } });
    expect((await screen.findByTestId('floor-signers')).textContent).toBe(
      'none listed, so the floor admits every signer',
    );
  });

  // Spec: §13.10 (Trust floor). The page links to the documentation of how an
  // operator changes the floor for each source, and states no procedure of
  // its own.
  it('links a deployment floor to the deployment setting and states no procedure', async () => {
    renderPage({ body: floor() }, { body: { layers: [] } });
    const change = await screen.findByTestId('floor-change');
    expect(change.textContent).toBe('How an operator changes the floor (opens in a new tab)');
    const link = within(change).getByRole('link', { name: 'How an operator changes the floor (opens in a new tab)' });
    // The note is for assistive technology alone.
    expect(link.querySelector('.assistive-only')?.textContent).toBe(' (opens in a new tab)');
    expect(link.getAttribute('href')).toBe(
      'https://lennylabs.github.io/podium/signing-and-attestation/registry/tenant-floor#on-a-single-tenant-registry',
    );
    expect(link.getAttribute('target')).toBe('_blank');
    const page = document.querySelector('.trust-floor')?.textContent ?? '';
    expect(page).not.toContain('PODIUM_LAYER_TRUST_FLOOR_FILE');
    expect(page).not.toContain('next start');
  });

  it('links a tenant floor to the tenant object and states no procedure', async () => {
    renderPage({ body: floor([], { source: 'tenant' }) }, { body: { layers: [] } });
    const change = await screen.findByTestId('floor-change');
    expect(change.textContent).toBe('How an operator changes the floor (opens in a new tab)');
    expect(within(change).getByRole('link').getAttribute('href')).toBe(
      'https://lennylabs.github.io/podium/signing-and-attestation/registry/tenant-floor#on-a-multi-tenant-registry',
    );
    expect(document.querySelector('.trust-floor')?.textContent).not.toContain('PATCH');
  });

  it('links a source it does not know to the section that covers both', async () => {
    renderPage({ body: floor([], { source: 'elsewhere' }) }, { body: { layers: [] } });
    const change = await screen.findByTestId('floor-change');
    expect(change.textContent).toBe('How an operator changes the floor (opens in a new tab)');
    expect(within(change).getByRole('link').getAttribute('href')).toBe(
      'https://lennylabs.github.io/podium/signing-and-attestation/registry/tenant-floor#set-the-floor',
    );
  });

  it('carries no intro sentence under its title', async () => {
    renderPage({ body: floor() }, { body: { layers: [] } });
    await screen.findByTestId('floor-setting');
    expect(document.querySelector('.trust-floor .lead')).toBeNull();
    expect(document.querySelector('.trust-floor')?.textContent).not.toContain('An operator sets the floor');
  });

  it('offers no control that changes the floor', async () => {
    renderPage({ body: floor() }, { body: { layers: [] } });
    const part = await screen.findByTestId('floor-setting');
    expect(within(part).queryAllByRole('button')).toHaveLength(0);
    expect(within(part).queryAllByRole('textbox')).toHaveLength(0);
  });
});

describe('the layers the floor makes invalid', () => {
  // Spec: §13.10 (Trust floor). Each reason is a sentence followed by its
  // constraint, with the values each case names.
  const cases: [FloorReason, string][] = [
    [{ constraint: 'below_floor', trust_mode: 'none' }, "Mode none is below the floor's warn."],
    [{ constraint: 'no_requirements' }, "The floor raises the layer's empty mode, and the layer has no requirement."],
    [
      { constraint: 'unknown_instance', requirement: 1, signer: 2 },
      "The floor raises the layer's empty mode, and signer 2 of requirement 1 names a Sigstore instance the registry does not configure.",
    ],
    [
      { constraint: 'policy_rule' },
      "The floor raises the layer's empty mode, and the policy breaks another policy rule, which the registry names when an update carries the policy.",
    ],
    [{ constraint: 'missing_required_type', type: 'hook' }, 'The floor requires hook, which the policy does not list.'],
    [
      { constraint: 'signer_outside_floor', requirement: 0, signer: 1 },
      'Signer 1 of requirement 0 matches no signer entry of the floor.',
    ],
    [{ constraint: 'some_future_case' }, "The floor makes the layer's policy invalid."],
  ];

  it('states each reason as a sentence followed by its constraint', async () => {
    renderPage(
      { body: floor([{ id: 'team-tools', declared: false, reasons: cases.map(([reason]) => reason) }]) },
      { body: { layers: [] } },
    );
    const reasons = await screen.findAllByTestId('floor-reason');
    expect(reasons).toHaveLength(cases.length);
    cases.forEach(([reason, sentence], index) => {
      const item = reasons[index];
      expect(item.querySelector('.floor-sentence')?.textContent).toBe(sentence);
      expect(within(item).getByTestId('floor-constraint').textContent).toBe(reason.constraint);
      // The constraint follows the sentence.
      expect(item.textContent).toBe(`${sentence} ${reason.constraint}`);
    });
    expect(screen.getByText(/numbered from zero/)).toBeTruthy();
  });

  it('lists the layers in the order of the response', async () => {
    renderPage(
      {
        body: floor([
          { id: 'zeta', declared: false, reasons: [{ constraint: 'no_requirements' }] },
          { id: 'alpha', declared: false, reasons: [{ constraint: 'no_requirements' }] },
        ]),
      },
      { body: { layers: [] } },
    );
    const ids = (await screen.findAllByTestId('floor-layer')).map((item) => item.querySelector('.floor-layer-id')?.textContent);
    expect(ids).toEqual(['zeta', 'alpha']);
    expect(screen.queryByText(/numbered from zero/)).toBeNull();
  });

  it('states that the floor makes no layer invalid where the list is empty', async () => {
    renderPage({ body: floor([]) }, { body: { layers: [] } });
    expect((await screen.findByTestId('floor-no-layers')).textContent).toBe(
      "The floor makes no layer's policy invalid.",
    );
    expect(screen.queryAllByTestId('floor-layer')).toHaveLength(0);
  });

  // Spec: §13.10 (Trust floor). A declared layer's policy is changed in
  // registry.yaml, so it carries no update control even where the caller
  // may update every layer.
  it('states that a declared layer is changed in registry.yaml and carries no control', async () => {
    renderPage(
      { body: floor([{ id: 'org-defaults', declared: true, reasons: [{ constraint: 'below_floor', trust_mode: 'none' }] }]) },
      { body: { layers: [layerRecord('org-defaults')] } },
    );
    const entry = await screen.findByTestId('floor-layer');
    await waitFor(() => {
      expect(requests.some((request) => request.url.pathname === '/v1/layers')).toBe(true);
    });
    expect(within(entry).getByTestId('floor-declared').textContent).toBe(
      'Declared in registry.yaml. Its policy is changed in its declaration there, which the registry applies at its next start.',
    );
    expect(within(entry).queryByRole('button')).toBeNull();
    expect(within(entry).queryByRole('link')).toBeNull();
  });

  // Spec: §13.10 (Trust floor). A layer --layer-path bootstraps carries
  // visibility_source once a start or a cycle sets it.
  it('warns that a bootstrapped layer takes the requirements file again at each start', async () => {
    renderPage(
      {
        body: floor([
          { id: 'workspace', declared: false, reasons: [{ constraint: 'no_requirements' }] },
          { id: 'team-tools', declared: false, reasons: [{ constraint: 'no_requirements' }] },
        ]),
      },
      {
        body: {
          layers: [
            layerRecord('workspace', { source_type: 'local', local_path: '/srv/layer', visibility_source: 'default' }),
            layerRecord('team-tools'),
          ],
        },
      },
    );
    await waitFor(() => {
      expect(within(entryOf('workspace')).queryByTestId('floor-bootstrap')).not.toBeNull();
    });
    expect(within(entryOf('workspace')).getByTestId('floor-bootstrap').textContent).toBe(
      'Where PODIUM_LAYER_TRUST_REQUIREMENTS_FILE is set, each start gives this layer the trust_requirements of that file again, so an update of its requirements lasts until the next start. Make a durable change in that file.',
    );
    expect(within(entryOf('team-tools')).queryByTestId('floor-bootstrap')).toBeNull();
  });
});

describe('the update control', () => {
  const invalid = (id: string) => ({ id, declared: false, reasons: [{ constraint: 'no_requirements' }] });

  it('stands where the caller may update every layer', async () => {
    renderPage({ body: floor([invalid('team-tools')]) }, { body: { layers: [layerRecord('team-tools')] } });
    const control = await screen.findByRole('button', { name: 'Update policy of team-tools' });
    expect(control.textContent).toBe('Update policy');
    expect((control as HTMLButtonElement).disabled).toBe(false);
  });

  // Spec: §7.3.1 (Layer IDs), §13.10 (Trust floor). The floor read lists a
  // live layer whose ID breaks the layer ID rule, and the registry refuses
  // every update of it, so its entry carries no Update policy control and
  // says why, while a valid layer keeps the control.
  it('is absent on a layer whose ID breaks the rule, for a tenant admin', async () => {
    renderPage(
      { body: floor([invalid('Team Finance'), invalid('team-tools')]) },
      { body: { layers: [layerRecord('Team Finance', { invalid_id: true }), layerRecord('team-tools')] } },
    );
    await screen.findByRole('button', { name: 'Update policy of team-tools' });
    expect(within(entryOf('Team Finance')).queryByRole('button')).toBeNull();
    expect(within(entryOf('Team Finance')).getByTestId('floor-invalid-id').textContent).toContain('breaks the layer ID rule');
  });

  // Spec: §13.10 (Layer panel). The owner of a user-defined layer may update
  // it on the owner arm, and the same caller may not update an admin-defined
  // layer.
  it('stands on a user-defined layer the caller owns, and on no other, where the caller is no admin', async () => {
    renderPage(
      { body: floor([invalid('alice-personal'), invalid('bob-personal'), invalid('team-tools')]) },
      {
        body: {
          layers: [
            layerRecord('alice-personal', { user_defined: true, owner: 'alice@acme.com' }),
            layerRecord('bob-personal', { user_defined: true, owner: 'bob@acme.com' }),
            layerRecord('team-tools', { owner: 'alice@acme.com' }),
          ],
        },
      },
      { caps: member },
    );
    await screen.findByRole('button', { name: 'Update policy of alice-personal' });
    expect(within(entryOf('bob-personal')).queryByRole('button')).toBeNull();
    expect(within(entryOf('team-tools')).queryByRole('button')).toBeNull();
  });

  // Spec: §13.10, §7.3.1 (Local-source authorization) — a policy change
  // requests an ingest cycle that re-reads the stored source, so a local
  // layer, or a git layer whose repository is on the file transport, carries
  // no control for its owner who is no admin, while a git layer on a network
  // repository does, and a tenant admin keeps it on every one of them.
  it('is absent on a host-path layer the caller owns and is no admin of', async () => {
    renderPage(
      { body: floor([invalid('alice-local'), invalid('alice-file'), invalid('alice-net')]) },
      {
        body: {
          layers: [
            layerRecord('alice-local', { source_type: 'local', local_path: '/home/alice/layer', user_defined: true, owner: 'alice@acme.com' }),
            layerRecord('alice-file', { source_type: 'git', repo: 'file:///srv/repos/alice.git', user_defined: true, owner: 'alice@acme.com' }),
            layerRecord('alice-net', { source_type: 'git', repo: 'https://github.com/alice/layer.git', user_defined: true, owner: 'alice@acme.com' }),
          ],
        },
      },
      { caps: member },
    );
    await screen.findByRole('button', { name: 'Update policy of alice-net' });
    expect(within(entryOf('alice-local')).queryByRole('button')).toBeNull();
    expect(within(entryOf('alice-file')).queryByRole('button')).toBeNull();
  });

  it('stands on a local layer for a tenant admin', async () => {
    renderPage(
      { body: floor([invalid('alice-local')]) },
      {
        body: {
          layers: [
            layerRecord('alice-local', {
              source_type: 'local',
              local_path: '/home/alice/layer',
              user_defined: true,
              owner: 'alice@acme.com',
            }),
          ],
        },
      },
      { caps: { manage_any_layer: true } },
    );
    expect(await screen.findByRole('button', { name: 'Update policy of alice-local' })).toBeTruthy();
  });

  it('is absent for a layer the layer list does not return', async () => {
    renderPage({ body: floor([invalid('team-tools'), invalid('gone')]) }, { body: { layers: [layerRecord('team-tools')] } });
    await screen.findByRole('button', { name: 'Update policy of team-tools' });
    expect(within(entryOf('gone')).queryByRole('button')).toBeNull();
  });

  it('is absent while the layer list is in flight, and where it failed', async () => {
    renderPage({ body: floor([invalid('team-tools')]) }, { hangs: true });
    await screen.findByTestId('floor-layer');
    expect(screen.queryByRole('button', { name: /Update policy/ })).toBeNull();
    cleanup();
    renderPage(
      { body: floor([invalid('team-tools')]) },
      { status: 500, body: { code: 'registry.unavailable', message: 'down' } },
    );
    await screen.findByTestId('floor-layer');
    await waitFor(() => {
      expect(requests.filter((request) => request.url.pathname === '/v1/layers')).toHaveLength(2);
    });
    expect(screen.queryByRole('button', { name: /Update policy/ })).toBeNull();
  });

  it('is disabled on a read-only registry', async () => {
    renderPage({ body: floor([invalid('team-tools')]) }, { body: { layers: [layerRecord('team-tools')] } }, { readOnly: true });
    const control = await screen.findByRole('button', { name: 'Update policy of team-tools' });
    expect((control as HTMLButtonElement).disabled).toBe(true);
  });

  it("opens the layer panel's update dialog for that layer", async () => {
    renderPage({ body: floor([invalid('team-tools')]) }, { body: { layers: [layerRecord('team-tools')] } });
    fireEvent.click(await screen.findByRole('button', { name: 'Update policy of team-tools' }));
    const dialog = await screen.findByRole('dialog', { name: 'Edit team-tools' });
    // The caller may set the layer's policy, so the dialog carries its Trust
    // section.
    expect(within(dialog).getByTestId('trust-section')).toBeTruthy();
  });

  // An update that meets the floor takes the layer off the list, so the
  // control that opened the dialog is gone when it closes, and focus moves to
  // the list's heading rather than the document body.
  it('re-reads the floor after an update and moves focus to the list when the layer leaves it', async () => {
    let fixed = false;
    stubRegistry({
      '/v1/layers/trust_floor': () => ({ body: floor(fixed ? [] : [invalid('team-tools')]) }),
      '/v1/layers': { body: { layers: [layerRecord('team-tools')] } },
      '/v1/layers/update': (init) => {
        fixed = init?.method === 'PUT';
        return { body: { layer: layerRecord('team-tools', { trust_mode: 'warn' }) } };
      },
    });
    render(<TrustFloor caps={admin} subject="alice@acme.com" readOnly={false} />);
    fireEvent.click(await screen.findByRole('button', { name: 'Update policy of team-tools' }));
    const dialog = await screen.findByRole('dialog', { name: 'Edit team-tools' });
    fireEvent.submit(dialog.querySelector('form') as HTMLFormElement);
    await screen.findByTestId('floor-no-layers');
    const done = await screen.findByRole('dialog', { name: 'Layer updated' });
    fireEvent.click(within(done).getByRole('button', { name: 'Done' }));
    await waitFor(() => {
      expect(screen.queryByRole('dialog')).toBeNull();
    });
    expect(document.activeElement?.textContent).toBe('Layers the floor makes invalid');
  });

  /** updateThenFail opens the update dialog, submits it, and presses Done,
   * where the floor read answers the first time and then fails with
   * `failure`, so the re-read after the update takes the list away. */
  async function updateThenFail(failure: Stub): Promise<void> {
    let reads = 0;
    stubRegistry({
      '/v1/layers/trust_floor': () => {
        reads++;
        return reads === 1 ? { body: floor([invalid('team-tools')]) } : failure;
      },
      '/v1/layers': { body: { layers: [layerRecord('team-tools')] } },
      '/v1/layers/update': () => ({ body: { layer: layerRecord('team-tools', { trust_mode: 'warn' }) } }),
    });
    render(<TrustFloor caps={admin} subject="alice@acme.com" readOnly={false} />);
    fireEvent.click(await screen.findByRole('button', { name: 'Update policy of team-tools' }));
    const dialog = await screen.findByRole('dialog', { name: 'Edit team-tools' });
    fireEvent.submit(dialog.querySelector('form') as HTMLFormElement);
    await screen.findByTestId('floor-failed');
    const done = await screen.findByRole('dialog', { name: 'Layer updated' });
    fireEvent.click(within(done).getByRole('button', { name: 'Done' }));
    await waitFor(() => {
      expect(screen.queryByRole('dialog')).toBeNull();
    });
  }

  // A re-read that fails after the update replaces the list with the
  // failure, so the list's heading is gone too, and focus moves to the retry
  // the failure offers rather than to the document body.
  it('moves focus to the retry when the re-read after an update fails', async () => {
    await updateThenFail({ status: 503, body: { code: 'registry.unavailable', message: 'down', retryable: true } });
    expect(document.activeElement).toBe(screen.getByRole('button', { name: 'Try again' }));
  });

  it('moves focus to the page heading when the failed re-read offers no retry', async () => {
    await updateThenFail({ status: 403, body: { code: 'auth.forbidden', message: 'refused' } });
    expect(screen.queryByRole('button', { name: 'Try again' })).toBeNull();
    expect(document.activeElement).toBe(screen.getByRole('heading', { level: 1, name: 'Trust' }));
  });
});

describe('a refused or failed read', () => {
  // Spec: §13.10 (Trust floor). A refusal is a sentence followed by its code
  // where the response carries an envelope, and the page shows no floor and
  // no layer.
  it('states a refusal with its code and shows no floor', async () => {
    renderPage(
      { status: 403, body: { code: 'auth.forbidden', message: 'the trust floor read requires the tenant admin role' } },
      { body: { layers: [] } },
    );
    const failed = await screen.findByTestId('floor-failed');
    expect(failed.getAttribute('role')).toBe('alert');
    expect(within(failed).getByText('The registry does not admit this reader to the trust floor read.')).toBeTruthy();
    const code = within(failed).getByRole('link', { name: 'auth.forbidden' });
    expect(code.getAttribute('href')).toBe('https://lennylabs.github.io/podium/reference/error-codes');
    // The read's refusal is stated rather than concealed as a not-found.
    expect(failed.textContent).not.toContain('not_found');
    expect(within(failed).queryByRole('button', { name: 'Try again' })).toBeNull();
    expect(screen.queryByTestId('floor-setting')).toBeNull();
    expect(screen.queryByTestId('floor-invalid')).toBeNull();
  });

  it('states a failure with its code and offers the retry the envelope allows', async () => {
    let answered = false;
    renderPage(
      () => {
        if (answered) {
          return { body: floor() };
        }
        answered = true;
        return { status: 500, body: { code: 'registry.unavailable', message: 'read the floor', retryable: true } };
      },
      { body: { layers: [] } },
    );
    const failed = await screen.findByTestId('floor-failed');
    expect(failed.textContent).toContain('The registry could not read the trust floor or the layers.');
    expect(failed.textContent).toContain('registry.unavailable');
    fireEvent.click(within(failed).getByRole('button', { name: 'Try again' }));
    await screen.findByTestId('floor-setting');
    expect(screen.queryByTestId('floor-failed')).toBeNull();
  });

  it('states a refusal that carried no envelope by its status and with no code', async () => {
    renderPage({ status: 502, raw: '<html>Bad gateway</html>' }, { body: { layers: [] } });
    const failed = await screen.findByTestId('floor-failed');
    expect(failed.textContent).toContain('The trust floor read was answered with HTTP 502 and no error code.');
    expect(within(failed).queryByRole('link')).toBeNull();
    expect(failed.querySelector('.attest-code')).toBeNull();
  });

  it('states a read that never reached the registry with no code', async () => {
    renderPage({ fails: true }, { body: { layers: [] } });
    const failed = await screen.findByTestId('floor-failed');
    expect(failed.textContent).toContain('The registry could not be reached from this browser.');
    expect(failed.textContent).not.toContain('registry.unavailable');
    expect(within(failed).getByRole('button', { name: 'Try again' })).toBeTruthy();
  });

  it.each([
    ['auth.tenant_unknown', 401, 'The registry refused the trust floor read.'],
    ['auth.token_expired', 401, "The registry could not verify this reader's credential."],
    ['registry.invalid_argument', 400, 'The registry refused the trust floor read.'],
    ['registry.internal', 500, 'The registry failed to answer the trust floor read.'],
  ])('states %s as a sentence with its code', async (code, status, sentence) => {
    renderPage({ status, body: { code, message: 'refused' } }, { body: { layers: [] } });
    const failed = await screen.findByTestId('floor-failed');
    expect(failed.querySelector('.attest-fail')?.textContent).toBe(sentence);
    expect(within(failed).getByRole('link', { name: code })).toBeTruthy();
  });
});

describe('values from the response', () => {
  // Spec: §13.10 (Trust floor). Each drawn value is its own bidirectional
  // run with its control characters escaped and its length bounded.
  it('escapes control characters and isolates each value', async () => {
    const spoof = 'evil‮txt.exe';
    renderPage(
      {
        body: floor(
          [{ id: spoof, declared: false, reasons: [{ constraint: 'missing_required_type', type: `hook⁦x` }] }],
          { trust_floor_require_types: [`skill‏`], trust_floor_signers: [{ issuer: `https://issuer‮.test` }] },
        ),
      },
      { body: { layers: [] } },
    );
    const entry = await screen.findByTestId('floor-layer');
    const id = entry.querySelector('.floor-layer-id bdi');
    expect(id?.textContent).toBe('evil\\u202etxt.exe');
    const type = entry.querySelector('.floor-sentence bdi');
    expect(type?.textContent).toBe('hook\\u2066x');
    expect(screen.getByTestId('floor-types').querySelector('bdi')?.textContent).toBe('skill\\u200f');
    expect(screen.getByTestId('floor-signer').querySelector('dd bdi')?.textContent).toBe('https://issuer\\u202e.test');
    expect(document.body.textContent).not.toMatch(/[‮⁦‏]/);
    for (const constraint of screen.getAllByTestId('floor-constraint')) {
      expect(constraint.querySelector('bdi')).not.toBeNull();
    }
  });

  it('bounds a long value and keeps it whole on its title', async () => {
    const long = `layer-${'x'.repeat(300)}`;
    renderPage(
      { body: floor([{ id: long, declared: false, reasons: [{ constraint: 'no_requirements' }] }]) },
      { body: { layers: [] } },
    );
    const id = (await screen.findByTestId('floor-layer')).querySelector('.floor-layer-id bdi');
    expect(Array.from(id?.textContent ?? '')).toHaveLength(displayLimit);
    expect(id?.textContent).toContain('…');
    expect(id?.getAttribute('title')).toBe(long);
  });
});

describe('accessibility', () => {
  it('names the page, its parts, and the list by headings', async () => {
    renderPage(
      { body: floor([{ id: 'team-tools', declared: false, reasons: [{ constraint: 'no_requirements' }] }]) },
      { body: { layers: [layerRecord('team-tools')] } },
    );
    const page = await screen.findByRole('region', { name: 'Trust' });
    expect(within(page).getByRole('heading', { level: 1, name: 'Trust' })).toBeTruthy();
    expect(within(page).getByRole('region', { name: 'Floor' })).toBeTruthy();
    const listPart = within(page).getByRole('region', { name: 'Layers the floor makes invalid' });
    expect(within(listPart).getByRole('list', { name: 'Layers the floor makes invalid' })).toBeTruthy();
    expect(within(listPart).getByRole('list', { name: 'Reasons for team-tools' })).toBeTruthy();
    // The control's name opens with its visible label, which is what voice
    // control matches.
    const control = await within(listPart).findByRole('button', { name: 'Update policy of team-tools' });
    expect(control.getAttribute('aria-label')?.startsWith(control.textContent ?? '')).toBe(true);
  });

  it('announces the read in flight', async () => {
    renderPage({ hangs: true }, { body: { layers: [] } });
    expect((await screen.findByRole('status')).textContent).toBe('Loading the trust floor.');
  });

  // The floor and the list sit side by side on a wide screen and stack on a
  // phone, so neither is squeezed to a few words a line.
  it('stacks the floor and the list on a narrow screen', () => {
    expect(stylesheet).toMatch(/\.floor-grid \{\n {2}display: grid;\n {2}grid-template-columns: minmax\(0, 2fr\) minmax\(0, 3fr\);/);
    expect(stylesheet).toMatch(
      /@media \(max-width: 900px\) \{\n {2}\.floor-grid \{\n {4}grid-template-columns: minmax\(0, 1fr\);/,
    );
    // A signer entry stands under its label, so its values keep the width of
    // the column rather than a few characters a line beside two labels.
    expect(stylesheet).toMatch(/\n\.floor-fact-stack \{\n {2}flex-direction: column;/);
  });

  it('stacks the signer entries under their label', async () => {
    renderPage({ body: floor() }, { body: { layers: [] } });
    const signers = await screen.findByTestId('floor-signers');
    expect(signers.parentElement?.classList.contains('floor-fact-stack')).toBe(true);
  });
});

describe("the layer panel's coverage link", () => {
  function panel(): void {
    render(
      <LayerPanel
        subject=""
        caps={member}
        postureAnswered
        publicMode={false}
        readOnly={false}
        onCatalogChange={() => undefined}
        onReach={() => undefined}
      />,
    );
  }

  it('stands while the layer list is in flight', async () => {
    stubRegistry({ '/v1/layers': { hangs: true } });
    panel();
    await screen.findByText('Loading the layers.');
    expect(screen.getByRole('heading', { level: 1, name: 'Layers' })).toBeTruthy();
    expect(screen.getByTestId('coverage-link').getAttribute('href')).toBe('#/layers/coverage');
  });

  // The "Layer panel" region names the panel with its rows, so a reader or a
  // case that waits for it waits for the list. The heading and the link
  // stand in a busy section that carries no such name until the list
  // answers.
  it('names no Layer panel region until the list answers', async () => {
    stubRegistry({ '/v1/layers': { hangs: true } });
    panel();
    const loading = await screen.findByText('Loading the layers.');
    expect(screen.queryByLabelText('Layer panel')).toBeNull();
    expect(loading.closest('section')?.getAttribute('aria-busy')).toBe('true');
  });

  // A keyboard reader who reaches the link while the list loads keeps focus
  // on it when the list answers: the head draws the link in one slot in
  // every state, so the panel keeps the same node rather than mounting a new
  // one and leaving focus on the document body.
  it('keeps the same focused link when the layer list answers', async () => {
    let release: () => void = () => undefined;
    const held = new Promise<void>((resolve) => {
      release = resolve;
    });
    stubRegistry({ '/v1/layers': { body: { layers: [{ id: 'team-tools', source_type: 'git', order: 0 }] }, after: held } });
    panel();
    await screen.findByText('Loading the layers.');
    const link = screen.getByTestId('coverage-link');
    link.focus();
    expect(document.activeElement).toBe(link);
    release();
    await screen.findByLabelText('Layer panel');
    await screen.findByTestId('recoverable-link');
    expect(screen.getByTestId('coverage-link')).toBe(link);
    expect(document.activeElement).toBe(link);
  });

  it('stands where the layer list failed', async () => {
    stubRegistry({ '/v1/layers': { status: 500, body: { code: 'registry.unavailable', message: 'down' } } });
    panel();
    await screen.findByRole('alert');
    expect(screen.getByTestId('coverage-link').getAttribute('href')).toBe('#/layers/coverage');
    expect(screen.queryByTestId('recoverable-link')).toBeNull();
  });
});
