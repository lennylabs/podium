// The layer panel's mark reset: the control beside the reingest control, the
// control beside a next step that names the reset, and the confirmation both
// open. Each case drives the panel through its own API calls against a
// stubbed registry, because the reset is a reingest that carries
// reset_attestation_mark and to_commit, and what the panel states after it is
// what the reingest response and the layer read carried.
//
// Spec: §13.10, §4.7.11 (Mark reset), §7.3.1

import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { afterEach, describe, expect, it, vi } from 'vitest';

import type { LayerCapabilities } from './session';
import type { LayerRecord } from './api';
import { ApiError } from './api';
import { layerAttestationTroubleshootingHref } from './docs';
import { LayerPanel } from './surfaces/LayerPanel';
import { ReingestStatus } from './surfaces/ReingestControl';
import { answersLineage, holdsAttestationRecord, nextSteps, resetVerdict, stepNamesReset } from './surfaces/trustfacts';

import './index.css';

interface Stub {
  status?: number;
  body?: unknown;
  /** hangs never answers, which is what a reingest the registry holds open
   * looks like to the page. */
  hangs?: boolean;
  /** held answers once the case settles it, which lets a case act while the
   * request is open and then choose what it returns. */
  held?: Promise<Stub>;
}

/** heldStub returns a stub whose answer the case settles later, and the
 * function that settles it. */
function heldStub(): { stub: Stub; answer: (stub: Stub) => void } {
  let answer: (stub: Stub) => void = () => undefined;
  const held = new Promise<Stub>((resolve) => {
    answer = resolve;
  });
  return { stub: { held }, answer };
}

interface Sent {
  url: string;
  method: string;
  body: string | undefined;
}

let sent: Sent[] = [];

/** stubRegistry answers the panel's reads and its reingest. Each read of
 * the layer list takes the next entry of `lists` and keeps the last one, so
 * a case states what the layer read returns before and after a write. */
function stubRegistry(lists: Record<string, unknown>[][], reingest?: Stub): void {
  let reads = 0;
  vi.stubGlobal(
    'fetch',
    vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      const method = init?.method ?? 'GET';
      sent.push({ url, method, body: typeof init?.body === 'string' ? init.body : undefined });
      let stub: Stub = { status: 404, body: { code: 'registry.not_found', message: 'no stub' } };
      if (url === '/v1/layers') {
        stub = { body: { layers: lists[Math.min(reads, lists.length - 1)] } };
        reads += 1;
      } else if (url.startsWith('/v1/layers?')) {
        stub = { body: { layers: [] } };
      } else if (url.startsWith('/v1/layers/reingest') && reingest !== undefined) {
        stub = reingest;
      }
      if (stub.hangs === true) {
        return new Promise<Response>(() => undefined);
      }
      const respond = (answer: Stub) =>
        new Response(JSON.stringify(answer.body ?? {}), {
          status: answer.status ?? 200,
          headers: { 'content-type': 'application/json' },
        });
      if (stub.held !== undefined) {
        return stub.held.then(respond);
      }
      return Promise.resolve(respond(stub));
    }),
  );
}

const admin: LayerCapabilities = { manage_any_layer: true };
const member: LayerCapabilities = { manage_any_layer: false };

function renderPanel(caps: LayerCapabilities = admin, readOnly = false, subject = 'alice@acme.com'): void {
  render(
    <LayerPanel
      subject={subject}
      caps={caps}
      postureAnswered
      publicMode={false}
      readOnly={readOnly}
      onCatalogChange={() => undefined}
      onReach={() => undefined}
    />,
  );
}

const commit40 = '4be71c2d9a0f3e5b6c7d8e9f0a1b2c3d4e5f6a7b';
const commit64 = `${commit40}0123456789abcdef01234567`;

/** staleLayer is an admin-defined git layer whose last check failed on the
 * mark, which is the record a reset clears. */
function staleLayer(id: string, overrides: Record<string, unknown> = {}): Record<string, unknown> {
  return {
    id,
    source_type: 'git',
    repo: `git@github.com:acme/${id}.git`,
    ref: 'main',
    order: 10,
    organization: true,
    trust_mode: 'warn',
    trust_requirements: null,
    trust_require_types: null,
    trust_layer_root: '',
    attestation_mark: '2026-11-30T10:00:00Z',
    attested_commit: commit40,
    attestation_status: 'ingest.attestation_stale',
    attestation_details: { constraint: 'mark' },
    attestation_checked_at: '2026-11-30T10:20:00Z',
    ...overrides,
  };
}

/** passedLayer is the same layer as the read after a reset returns it. */
function passedLayer(id: string): Record<string, unknown> {
  return staleLayer(id, {
    attestation_mark: '2026-11-29T09:00:00Z',
    attestation_status: 'ok',
    attestation_details: null,
  });
}

/** uncheckedLayer is a layer that no cycle has checked, which carries no
 * attestation record. */
function uncheckedLayer(id: string): Record<string, unknown> {
  return staleLayer(id, {
    trust_mode: 'none',
    attestation_mark: undefined,
    attested_commit: undefined,
    attestation_status: undefined,
    attestation_details: undefined,
    attestation_checked_at: undefined,
  });
}

async function row(id: string): Promise<HTMLElement> {
  const name = await screen.findByText(id, { selector: '.layer-name' });
  return name.closest('tr') as HTMLElement;
}

/** menuEntries opens a row's overflow menu and returns its entries, or an
 * empty list where the row draws no menu. */
async function menuEntries(id: string): Promise<HTMLElement[]> {
  const trigger = within(await row(id)).queryByRole('button', { name: `More actions for ${id}` });
  if (trigger === null) {
    return [];
  }
  fireEvent.click(trigger);
  return screen.getAllByRole('menuitem');
}

/** openFromMenu opens the reset's confirmation from the row's menu. */
async function openFromMenu(id: string): Promise<HTMLElement> {
  const entry = (await menuEntries(id)).find((item) => item.textContent === 'Reset attestation mark');
  if (entry === undefined) {
    throw new Error(`no reset entry on ${id}`);
  }
  fireEvent.click(entry);
  return screen.getByRole('dialog', { name: `Reset the attestation mark of ${id}?` });
}

/** openDetail opens a row's trust detail. */
async function openDetail(id: string): Promise<HTMLElement> {
  const cell = (await row(id)).querySelectorAll('td')[4] as HTMLElement;
  fireEvent.click(within(cell).getByRole('button'));
  return screen.getByLabelText(`Trust detail for ${id}`);
}

function confirmButton(dialog: HTMLElement): HTMLButtonElement {
  return within(dialog).getByRole('button', { name: /^Reset and reingest/ });
}

function typeInto(field: HTMLElement, value: string): void {
  fireEvent.change(field, { target: { value } });
}

function reingestBodies(): unknown[] {
  return sent
    .filter((request) => request.url.startsWith('/v1/layers/reingest'))
    .map((request) => (request.body === undefined ? undefined : JSON.parse(request.body)));
}

function layerReads(): number {
  return sent.filter((request) => request.url === '/v1/layers').length;
}

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  sent = [];
});

describe('posture gating', () => {
  it('offers the reset beside the reingest control to a caller the reingest rule admits', async () => {
    stubRegistry([[staleLayer('team-ops')]]);
    renderPanel(admin);
    const entries = await menuEntries('team-ops');
    expect(entries.map((entry) => entry.textContent)).toEqual(['Edit', 'Reset attestation mark', 'Unregister']);
    // The next step that names the reset carries the control beside the
    // command, and the command stays.
    fireEvent.keyDown(document, { key: 'Escape' });
    const detail = await openDetail('team-ops');
    const step = within(detail).getByTestId('trust-next-step').parentElement as HTMLElement;
    expect(step.textContent).toContain('podium layer reingest team-ops --reset-attestation-mark');
    expect(within(step).getByRole('button', { name: 'Reset the attestation mark of team-ops' })).toBeTruthy();
  });

  it('withholds the control from a caller the rule refuses and keeps the command in the next step', async () => {
    stubRegistry([[staleLayer('team-ops')]]);
    renderPanel(member);
    expect(await menuEntries('team-ops')).toEqual([]);
    expect(within(await row('team-ops')).queryByRole('button', { name: 'Reingest team-ops' })).toBeNull();
    const step = within(await openDetail('team-ops')).getByTestId('trust-next-step').parentElement as HTMLElement;
    expect(step.textContent).toContain('podium layer reingest team-ops --reset-attestation-mark');
    expect(within(step).queryByRole('button')).toBeNull();
  });

  it("offers the reset to the owner of a user-defined git layer and withholds it on the owner's local layer", async () => {
    stubRegistry([
      [
        staleLayer('alice-git', { user_defined: true, owner: 'alice@acme.com' }),
        staleLayer('alice-local', {
          user_defined: true,
          owner: 'alice@acme.com',
          source_type: 'local',
          repo: '',
          local_path: '/srv/alice',
        }),
      ],
    ]);
    renderPanel(member);
    expect((await menuEntries('alice-git')).map((entry) => entry.textContent)).toContain('Reset attestation mark');
    fireEvent.keyDown(document, { key: 'Escape' });
    // The local-source rule makes a reingest of a local layer a tenant
    // admin's operation, so the owner holds no reset there.
    expect((await menuEntries('alice-local')).map((entry) => entry.textContent)).not.toContain(
      'Reset attestation mark',
    );
  });

  // Spec: §13.10 (Layer panel), §7.3.1 (Local-source authorization) — the
  // panel reads a git layer's repository, so the owner of a git layer whose
  // repository resolves to the file transport holds neither Reingest nor the
  // reset, while the owner of one on a network repository holds both.
  it("withholds Reingest and the reset on the owner's git layer on the file transport", async () => {
    stubRegistry([
      [
        staleLayer('alice-net', { user_defined: true, owner: 'alice@acme.com', repo: 'https://github.com/alice/layer.git' }),
        staleLayer('alice-file', { user_defined: true, owner: 'alice@acme.com', repo: 'file:///srv/repos/alice.git' }),
      ],
    ]);
    renderPanel(member);
    expect(within(await row('alice-net')).queryByRole('button', { name: 'Reingest alice-net' })).not.toBeNull();
    expect(within(await row('alice-file')).queryByRole('button', { name: 'Reingest alice-file' })).toBeNull();
    expect((await menuEntries('alice-file')).map((entry) => entry.textContent)).not.toContain('Reset attestation mark');
  });

  it('offers no reset on a layer that carries no attestation record', async () => {
    stubRegistry([[uncheckedLayer('org-defaults')]]);
    renderPanel(admin);
    expect((await menuEntries('org-defaults')).map((entry) => entry.textContent)).toEqual(['Edit', 'Unregister']);
  });

  it('disables the present controls on a read-only registry', async () => {
    stubRegistry([[staleLayer('team-ops')]]);
    renderPanel(admin, true);
    const entry = (await menuEntries('team-ops')).find((item) => item.textContent === 'Reset attestation mark');
    expect(entry?.hasAttribute('disabled') || entry?.getAttribute('aria-disabled') === 'true').toBe(true);
    fireEvent.keyDown(document, { key: 'Escape' });
    const step = within(await openDetail('team-ops')).getByTestId('trust-next-step').parentElement as HTMLElement;
    expect(
      (within(step).getByRole('button', { name: 'Reset the attestation mark of team-ops' }) as HTMLButtonElement)
        .disabled,
    ).toBe(true);
  });
});

describe('the confirmation', () => {
  it('names the risk and the audit record, and holds the press until the layer ID is typed', async () => {
    stubRegistry([[staleLayer('team-ops')]]);
    renderPanel();
    const dialog = await openFromMenu('team-ops');
    expect(within(dialog).getByTestId('reset-risk').textContent).toBe(
      'The next ingest accepts a signed state older than the one already accepted. Do this only to roll the layer back on purpose. The audit log records the reset under your name.',
    );
    const button = confirmButton(dialog);
    expect(button.textContent).toBe('Reset and reingest');
    expect(button.className).toContain('danger');
    expect(button.disabled).toBe(true);
    expect(within(dialog).getByRole('button', { name: 'Cancel' })).toBeTruthy();
    const confirm = within(dialog).getByLabelText('Type team-ops to confirm');
    // The dialog does not open on a stated hold.
    expect(within(dialog).queryByTestId('reset-foot-note')).toBeNull();
    typeInto(confirm, 'team-op');
    expect(button.disabled).toBe(true);
    expect(confirm.getAttribute('aria-invalid')).toBe('true');
    expect(within(dialog).getByTestId('reset-foot-note').textContent).toBe('Type the layer ID to confirm the reset.');
    typeInto(confirm, 'team-ops');
    expect(button.disabled).toBe(false);
    expect(confirm.getAttribute('aria-invalid')).toBeNull();
    expect(reingestBodies()).toEqual([]);
  });

  it('compares the typed ID with the layer ID exactly', async () => {
    stubRegistry([[staleLayer('team-ops'), staleLayer(' edge ', { order: 20 })]]);
    renderPanel();
    let dialog = await openFromMenu('team-ops');
    let confirm = within(dialog).getByLabelText('Type team-ops to confirm');
    // A text field drops line breaks from its value, so a pasted trailing
    // newline is no part of what is compared; spaces and tabs are.
    for (const typed of ['team-ops ', ' team-ops', '\tteam-ops', 'Team-ops']) {
      typeInto(confirm, typed);
      expect(confirmButton(dialog).disabled, JSON.stringify(typed)).toBe(true);
    }
    fireEvent.click(within(dialog).getByRole('button', { name: 'Cancel' }));
    // A layer whose ID carries edge white space is confirmed by typing the
    // ID as stored, which a trimmed comparison could never match.
    const trigger = screen.getByRole('button', { name: 'More actions for edge' });
    fireEvent.click(trigger);
    const entry = screen.getAllByRole('menuitem').find((item) => item.textContent === 'Reset attestation mark');
    fireEvent.click(entry as HTMLElement);
    dialog = screen.getByRole('dialog', { name: /^Reset the attestation mark of edge \?$/ });
    confirm = within(dialog).getByRole('textbox', { name: 'Type edge to confirm' });
    typeInto(confirm, 'edge');
    expect(confirmButton(dialog).disabled).toBe(true);
    typeInto(confirm, ' edge ');
    expect(confirmButton(dialog).disabled).toBe(false);
  });

  it('takes full lowercase hex of 40 or 64 digits, or nothing, for the commit', async () => {
    stubRegistry([[staleLayer('team-ops')]]);
    renderPanel();
    const dialog = await openFromMenu('team-ops');
    const field = within(dialog).getByLabelText('Accept from commit (optional, full hex)');
    typeInto(within(dialog).getByLabelText('Type team-ops to confirm'), 'team-ops');
    const button = confirmButton(dialog);
    const cases: [string, boolean][] = [
      ['', true],
      ['4be71c2', false],
      [commit40.toUpperCase(), false],
      [`${commit40}0`, false],
      [commit40.replace('4', 'g'), false],
      [commit40, true],
      [commit64, true],
      [`  ${commit40}\n`, true],
    ];
    for (const [value, valid] of cases) {
      typeInto(field, value);
      expect(button.disabled, value).toBe(!valid);
      expect(field.getAttribute('aria-invalid'), value).toBe(valid ? null : 'true');
      const error = within(dialog).queryByTestId('reset-commit-error');
      if (valid) {
        expect(error, value).toBeNull();
      } else {
        expect(error?.textContent).toBe('Enter the whole commit name: 40 or 64 lowercase hexadecimal characters.');
        expect(field.getAttribute('aria-describedby')).toContain(error?.id ?? 'missing');
      }
    }
  });

  it('takes no commit for a local layer and states why', async () => {
    stubRegistry([[staleLayer('ops-local', { source_type: 'local', repo: '', local_path: '/srv/ops' })]], {
      body: { layer: 'ops-local', accepted: 1 },
    });
    renderPanel();
    const dialog = await openFromMenu('ops-local');
    expect(within(dialog).queryByLabelText('Accept from commit (optional, full hex)')).toBeNull();
    expect(within(dialog).getByTestId('reset-no-commit').textContent).toBe(
      'A local layer has no commit history the registry can query, so the reset cannot name a commit. The next ingest accepts any signed state.',
    );
    typeInto(within(dialog).getByLabelText('Type ops-local to confirm'), 'ops-local');
    fireEvent.click(confirmButton(dialog));
    await screen.findByLabelText('Reingest result for ops-local');
    expect(reingestBodies()).toEqual([{ reset_attestation_mark: true }]);
  });
});

describe('the request', () => {
  it('sends a reingest of the layer that carries reset_attestation_mark and to_commit', async () => {
    stubRegistry([[staleLayer('team-ops')]], { body: { layer: 'team-ops', accepted: 3 } });
    renderPanel();
    const dialog = await openFromMenu('team-ops');
    typeInto(within(dialog).getByLabelText('Accept from commit (optional, full hex)'), commit64);
    typeInto(within(dialog).getByLabelText('Type team-ops to confirm'), 'team-ops');
    fireEvent.click(confirmButton(dialog));
    await screen.findByLabelText('Reingest result for team-ops');
    const posted = sent.filter((request) => request.url.startsWith('/v1/layers/reingest'));
    expect(posted.map((request) => [request.method, request.url])).toEqual([
      ['POST', '/v1/layers/reingest?id=team-ops'],
    ]);
    expect(reingestBodies()).toEqual([{ reset_attestation_mark: true, to_commit: commit64 }]);
  });

  it('leaves to_commit out when the commit is empty, and sends on Enter in the confirmation field', async () => {
    stubRegistry([[staleLayer('team-ops')]], { body: { layer: 'team-ops', accepted: 3 } });
    renderPanel();
    const dialog = await openFromMenu('team-ops');
    const confirm = within(dialog).getByLabelText('Type team-ops to confirm');
    typeInto(confirm, 'team-op');
    fireEvent.keyDown(confirm, { key: 'Enter' });
    expect(reingestBodies()).toEqual([]);
    typeInto(confirm, 'team-ops');
    fireEvent.keyDown(confirm, { key: 'Enter' });
    await screen.findByLabelText('Reingest result for team-ops');
    expect(reingestBodies()).toEqual([{ reset_attestation_mark: true }]);
  });

  it('states the wait in the confirmation while the request is open', async () => {
    stubRegistry([[staleLayer('team-ops')]], { hangs: true });
    renderPanel();
    const dialog = await openFromMenu('team-ops');
    typeInto(within(dialog).getByLabelText('Type team-ops to confirm'), 'team-ops');
    fireEvent.click(confirmButton(dialog));
    const wait = await within(dialog).findByTestId('reset-running');
    expect(wait.getAttribute('role')).toBe('status');
    expect(wait.textContent).toContain('Resetting the mark and reingesting team-ops');
    expect(confirmButton(dialog).disabled).toBe(true);
    // The reingest wait dialog does not open over the confirmation.
    expect(screen.getAllByRole('dialog')).toHaveLength(1);
    // Leaving abandons the wait alone: the row keeps its running annotation.
    fireEvent.click(within(dialog).getByRole('button', { name: 'Stop waiting' }));
    expect(screen.queryByRole('dialog')).toBeNull();
    expect(screen.getByTestId('reingest-running-team-ops')).toBeTruthy();
  });
});

describe('a refusal', () => {
  it('states a refusal that left the record unchanged as a reset that did not take effect', async () => {
    stubRegistry([[staleLayer('team-ops')]], {
      status: 400,
      body: {
        code: 'registry.invalid_argument',
        message: 'reset_attestation_mark needs the ingest pipeline, which this registry does not run',
      },
    });
    renderPanel();
    const dialog = await openFromMenu('team-ops');
    typeInto(within(dialog).getByLabelText('Type team-ops to confirm'), 'team-ops');
    fireEvent.click(confirmButton(dialog));
    const refusal = await within(dialog).findByTestId('reset-refusal');
    expect(refusal.getAttribute('role')).toBe('alert');
    const statement = within(refusal).getByTestId('attest-failure');
    expect(statement.querySelector('.attest-fail')?.textContent).toBe(
      'reset_attestation_mark needs the ingest pipeline, which this registry does not run',
    );
    const code = within(statement).getByRole('link', { name: 'registry.invalid_argument' });
    expect(code.getAttribute('href')).toBe(layerAttestationTroubleshootingHref);
    expect(within(refusal).getByTestId('reset-outcome').textContent).toBe(
      "The layer's attestation record reads as it did before the request, so the reset did not take effect.",
    );
    // The confirmation keeps what the reader entered, and the row does not
    // state the same refusal a second time under itself.
    expect((within(dialog).getByLabelText('Type team-ops to confirm') as HTMLInputElement).value).toBe('team-ops');
    expect(confirmButton(dialog).disabled).toBe(false);
    expect(screen.queryByRole('alert', { name: 'Reingest refused' })).toBeNull();
    expect(screen.queryByRole('alert', { name: 'Reset refused' })).toBeNull();
    // Cancel closes the refusal with the confirmation.
    fireEvent.click(within(dialog).getByRole('button', { name: 'Cancel' }));
    expect(screen.queryByRole('dialog')).toBeNull();
    expect(screen.queryByTestId('reset-refusal')).toBeNull();
    expect(screen.queryByRole('alert', { name: 'Reset refused' })).toBeNull();
  });

  // The review's first reproduction: a git layer stored with no ref is
  // refused with registry.invalid_argument by the source after the claim,
  // and the claim applied the reset.
  it('states a registry.invalid_argument that came after the claim as an applied reset', async () => {
    const noRef = staleLayer('noref', { ref: '' });
    stubRegistry(
      [[noRef], [staleLayer('noref', { ref: '', attestation_mark: undefined, attested_commit: commit40 })]],
      {
        status: 400,
        body: { code: 'registry.invalid_argument', message: 'source: invalid_config: git source requires ref' },
      },
    );
    renderPanel();
    const dialog = await openFromMenu('noref');
    typeInto(within(dialog).getByLabelText('Accept from commit (optional, full hex)'), commit40);
    typeInto(within(dialog).getByLabelText('Type noref to confirm'), 'noref');
    fireEvent.click(confirmButton(dialog));
    const refusal = await within(dialog).findByTestId('reset-refusal');
    expect(refusal.textContent).not.toContain('applied no reset');
    expect(within(refusal).getByTestId('reset-outcome').textContent).toBe(
      `The registry applied the reset before the cycle failed. The layer's attestation record now holds no mark and records commit ${commit40}.`,
    );
  });

  it('states a cycle refused after its claim in the attestation form and reads the layer again', async () => {
    stubRegistry(
      [[staleLayer('team-ops')], [staleLayer('team-ops', { attestation_mark: undefined, attested_commit: undefined })]],
      {
        status: 422,
        body: {
          code: 'ingest.attestation_missing',
          message: 'layer team-ops: no bundle of the covering requirement is accepted',
          details: { constraint: 'no_accepted_bundle' },
        },
      },
    );
    renderPanel();
    const dialog = await openFromMenu('team-ops');
    const before = layerReads();
    typeInto(within(dialog).getByLabelText('Type team-ops to confirm'), 'team-ops');
    fireEvent.click(confirmButton(dialog));
    const refusal = await within(dialog).findByTestId('reset-refusal');
    expect(refusal.querySelector('.attest-fail')?.textContent).toBe(
      'No signer of the covering requirement accepts a bundle.',
    );
    expect(refusal.textContent).toContain('ingest.attestation_missing · no_accepted_bundle');
    expect(refusal.textContent).toContain('layer team-ops: no bundle of the covering requirement is accepted');
    expect(within(refusal).getByTestId('reset-outcome').textContent).toBe(
      "The registry applied the reset before the cycle failed. The layer's attestation record now holds no mark and no attested commit.",
    );
    await waitFor(() => {
      expect(layerReads()).toBeGreaterThan(before);
    });
  });

  // The review's second reproduction: a freeze window that opens while the
  // cycle runs refuses it after the claim applied the reset. The
  // confirmation then offers the override in place.
  it('states a freeze window from the record, offers the override in place, and sends the reset with it', async () => {
    stubRegistry([[staleLayer('team-ops')], [staleLayer('team-ops', { attestation_mark: undefined })]], {
      status: 409,
      body: { code: 'ingest.frozen', message: 'window "evening" active' },
    });
    renderPanel();
    const dialog = await openFromMenu('team-ops');
    typeInto(within(dialog).getByLabelText('Accept from commit (optional, full hex)'), commit40);
    typeInto(within(dialog).getByLabelText('Type team-ops to confirm'), 'team-ops');
    fireEvent.click(confirmButton(dialog));
    const frozen = await within(dialog).findByTestId('reset-frozen');
    expect(frozen.querySelector('.attest-fail')?.textContent).toBe('A freeze window is open.');
    expect(frozen.textContent).toContain('window "evening" active');
    expect(frozen.textContent).not.toContain('applied no reset');
    expect(within(frozen).getByTestId('reset-outcome').textContent).toBe(
      `The registry applied the reset before the cycle failed. The layer's attestation record now holds no mark and records commit ${commit40}.`,
    );
    const button = confirmButton(dialog);
    expect(button.textContent).toBe('Reset and reingest during the freeze');
    expect(button.disabled).toBe(true);
    stubRegistry([[staleLayer('team-ops')]], { body: { layer: 'team-ops', accepted: 1 } });
    typeInto(within(frozen).getByLabelText('Justification'), 'roll back the bad release');
    typeInto(within(frozen).getByLabelText('First approver'), 'bob@acme.com');
    typeInto(within(frozen).getByLabelText('Second approver'), 'bob@acme.com');
    expect(button.disabled).toBe(true);
    typeInto(within(frozen).getByLabelText('Second approver'), 'carol@acme.com');
    expect(button.disabled).toBe(false);
    fireEvent.click(button);
    await screen.findByLabelText('Reingest result for team-ops');
    expect(reingestBodies()).toEqual([
      { reset_attestation_mark: true, to_commit: commit40 },
      {
        break_glass: true,
        justification: 'roll back the bad release',
        approvers: ['bob@acme.com', 'carol@acme.com'],
        reset_attestation_mark: true,
        to_commit: commit40,
      },
    ]);
  });
});

describe('a refused reset the row states', () => {
  /** stopWaitingThenRefuse sends a reset, closes its wait, and then answers
   * the request with the given refusal. */
  async function stopWaitingThenRefuse(lists: Record<string, unknown>[][], refusal: Stub): Promise<HTMLElement> {
    const { stub, answer } = heldStub();
    stubRegistry(lists, stub);
    renderPanel();
    const dialog = await openFromMenu('team-ops');
    typeInto(within(dialog).getByLabelText('Type team-ops to confirm'), 'team-ops');
    fireEvent.click(confirmButton(dialog));
    await within(dialog).findByTestId('reset-running');
    fireEvent.click(within(dialog).getByRole('button', { name: 'Stop waiting' }));
    expect(screen.queryByRole('dialog')).toBeNull();
    answer(refusal);
    return screen.findByRole('alert', { name: 'Reset refused' });
  }

  it('states a failure after the claim from the record and offers the confirmation in place of a retry', async () => {
    const band = await stopWaitingThenRefuse(
      [[staleLayer('team-ops')], [staleLayer('team-ops', { attestation_mark: undefined, attested_commit: undefined })]],
      { status: 502, body: { code: 'ingest.source_unreachable', message: 'fetch failed', retryable: true } },
    );
    expect(band.textContent).not.toContain('the layer is unchanged');
    expect(band.textContent).not.toContain('stored nothing');
    expect(within(band).getByTestId('reset-outcome').textContent).toBe(
      "The registry applied the reset before the cycle failed. The layer's attestation record now holds no mark and no attested commit.",
    );
    expect(within(band).queryByRole('button', { name: 'Try again' })).toBeNull();
    fireEvent.click(within(band).getByRole('button', { name: 'Open the reset confirmation' }));
    const dialog = screen.getByRole('dialog', { name: 'Reset the attestation mark of team-ops?' });
    // The confirmation opens fresh: the reset is not sent again until the
    // layer ID is typed again.
    expect((within(dialog).getByLabelText('Type team-ops to confirm') as HTMLInputElement).value).toBe('');
    expect(confirmButton(dialog).disabled).toBe(true);
    expect(screen.queryByRole('alert', { name: 'Reset refused' })).toBeNull();
    expect(reingestBodies()).toEqual([{ reset_attestation_mark: true }]);
  });

  it('states an attestation refusal with an unchanged record without claiming nothing changed', async () => {
    const band = await stopWaitingThenRefuse([[staleLayer('team-ops')]], {
      status: 422,
      body: { code: 'ingest.attestation_missing', message: 'no bundle', details: { constraint: 'no_bundle' } },
    });
    expect(band.textContent).not.toContain('stored nothing');
    expect(within(band).getByTestId('reset-outcome').textContent).toBe(
      "The layer's attestation record reads as it did before the request, so the reset did not take effect.",
    );
    expect(within(band).getByRole('button', { name: 'Open the reset confirmation' })).toBeTruthy();
  });

  it('states a snapshot deadline by its cause and a deadline of an unknown operation by its message', async () => {
    // Spec: §7.3.1 (Git fetch: Deadline).
    const snapshot = await stopWaitingThenRefuse([[staleLayer('team-ops')]], {
      status: 502,
      body: {
        code: 'ingest.source_unreachable',
        message: 'git snapshot did not finish within PODIUM_GIT_FETCH_TIMEOUT (10m0s)',
        details: { constraint: 'fetch_deadline', operation: 'snapshot', depth: 8 },
      },
    });
    expect(within(snapshot).getByTestId('attest-failure').children[0].textContent).toBe(
      "The Git clone of the layer's snapshot reached PODIUM_GIT_FETCH_TIMEOUT before it finished.",
    );
    expect(snapshot.textContent).toContain('git snapshot did not finish within PODIUM_GIT_FETCH_TIMEOUT (10m0s)');
    expect(snapshot.textContent).not.toContain('lineage');
    cleanup();
    const unknown = await stopWaitingThenRefuse([[staleLayer('team-ops')]], {
      status: 502,
      body: {
        code: 'ingest.source_unreachable',
        message: 'git call did not finish within PODIUM_GIT_FETCH_TIMEOUT (10m0s)',
        details: { constraint: 'fetch_deadline' },
      },
    });
    expect(within(unknown).getByTestId('attest-failure').children[0].textContent).toBe(
      'git call did not finish within PODIUM_GIT_FETCH_TIMEOUT (10m0s)',
    );
    expect(unknown.textContent).not.toContain('lineage');
  });

  it('states a fetch that reached its deadline by its cause, as the trust detail does', async () => {
    // Spec: §4.7.11 (Attestation record), §7.3.1 (Git fetch).
    const band = await stopWaitingThenRefuse([[staleLayer('team-ops')]], {
      status: 502,
      body: {
        code: 'ingest.source_unreachable',
        message: 'the Git fetch reached PODIUM_GIT_FETCH_TIMEOUT',
        details: { constraint: 'fetch_deadline', operation: 'lineage_query', depth: 64 },
      },
    });
    const failure = within(band).getByTestId('attest-failure');
    expect(failure.children[0].textContent).toBe(
      'The Git fetch reached its deadline before the history answered the lineage check.',
    );
    expect(failure.children[1].textContent).toBe('ingest.source_unreachable · fetch_deadline');
    expect(band.textContent).toContain('the Git fetch reached PODIUM_GIT_FETCH_TIMEOUT');
  });
});

describe('the result', () => {
  it('states a superseded cycle and that the reset was applied', async () => {
    stubRegistry([[staleLayer('team-ops')]], {
      body: { layer: 'team-ops', accepted: 2, idempotent: 1, superseded: true },
    });
    renderPanel();
    const dialog = await openFromMenu('team-ops');
    typeInto(within(dialog).getByLabelText('Accept from commit (optional, full hex)'), commit40);
    typeInto(within(dialog).getByLabelText('Type team-ops to confirm'), 'team-ops');
    fireEvent.click(confirmButton(dialog));
    const report = await screen.findByLabelText('Reingest result for team-ops');
    // The confirmation closes on the response and the report replaces it.
    expect(screen.queryByRole('dialog', { name: 'Reset the attestation mark of team-ops?' })).toBeNull();
    expect(within(report).getByTestId('reingest-superseded').textContent).toContain(
      'A later ingest of this layer, or a change to the layer, superseded this ingest before it finished',
    );
    expect(within(report).getByTestId('reingest-reset').textContent).toBe(
      `The attestation mark was reset to commit ${commit40} when this ingest claimed the layer, so a signed commit passes when it equals that commit or descends from it.`,
    );
    expect(within(report).getByTestId('reingest-attestation')).toBeTruthy();
  });

  it('refreshes the layer after the reset, so the trust detail states the new record', async () => {
    stubRegistry([[staleLayer('team-ops')], [passedLayer('team-ops')]], {
      body: { layer: 'team-ops', accepted: 4 },
    });
    renderPanel();
    const detail = await openDetail('team-ops');
    expect(within(detail).getByTestId('trust-next-step')).toBeTruthy();
    fireEvent.click(within(detail).getByRole('button', { name: 'Reset the attestation mark of team-ops' }));
    const dialog = screen.getByRole('dialog', { name: 'Reset the attestation mark of team-ops?' });
    const before = layerReads();
    typeInto(within(dialog).getByLabelText('Type team-ops to confirm'), 'team-ops');
    fireEvent.click(confirmButton(dialog));
    const report = await screen.findByLabelText('Reingest result for team-ops');
    expect(within(report).getByTestId('reingest-reset').textContent).toBe(
      'The attestation mark was reset when this ingest claimed the layer, so any signed state passes the mark.',
    );
    await waitFor(() => {
      expect(layerReads()).toBe(before + 1);
    });
    await waitFor(() => {
      expect(within(screen.getByLabelText('Trust detail for team-ops')).queryByTestId('trust-next-step')).toBeNull();
    });
    expect(screen.getByLabelText('Trust detail for team-ops').textContent).toContain('Passed');
  });
});

describe('keyboard and labels', () => {
  it('moves focus into the confirmation, traps Tab in it, and hands focus back on Escape', async () => {
    stubRegistry([[staleLayer('team-ops')]]);
    renderPanel();
    const detail = await openDetail('team-ops');
    const opener = within(detail).getByRole('button', { name: 'Reset the attestation mark of team-ops' });
    opener.focus();
    fireEvent.click(opener);
    const dialog = screen.getByRole('dialog', { name: 'Reset the attestation mark of team-ops?' });
    expect(dialog.getAttribute('aria-modal')).toBe('true');
    const commit = within(dialog).getByLabelText('Accept from commit (optional, full hex)');
    expect(document.activeElement).toBe(commit);
    // The commit field's help is announced with it.
    const help = document.getElementById(commit.getAttribute('aria-describedby') ?? '');
    expect(help?.textContent).toContain('Leave it empty to accept any signed state.');
    // Tab from the last stop wraps to the first, and Shift+Tab from the first
    // wraps to the last. The press is the last stop only once it is enabled.
    typeInto(within(dialog).getByLabelText('Type team-ops to confirm'), 'team-ops');
    const press = confirmButton(dialog);
    press.focus();
    fireEvent.keyDown(document, { key: 'Tab' });
    expect(dialog.contains(document.activeElement)).toBe(true);
    expect(document.activeElement).not.toBe(press);
    const first = document.activeElement as HTMLElement;
    fireEvent.keyDown(document, { key: 'Tab', shiftKey: true });
    expect(document.activeElement).toBe(press);
    expect(first).toBeTruthy();
    act(() => {
      fireEvent.keyDown(document, { key: 'Escape' });
    });
    expect(screen.queryByRole('dialog')).toBeNull();
    expect(document.activeElement).toBe(opener);
    expect(reingestBodies()).toEqual([]);
  });

  it('opens from the row menu and hands focus back to the menu trigger', async () => {
    stubRegistry([[staleLayer('team-ops')]]);
    renderPanel();
    const dialog = await openFromMenu('team-ops');
    fireEvent.click(within(dialog).getByRole('button', { name: 'Cancel' }));
    expect(screen.queryByRole('dialog')).toBeNull();
    expect(document.activeElement).toBe(screen.getByRole('button', { name: 'More actions for team-ops' }));
  });
});

describe('a retry from the row', () => {
  it('offers the reset confirmation in place of a retry or an override for a request that carried a reset', () => {
    const onStart = vi.fn();
    const onReopenReset = vi.fn();
    const reset = { toCommit: commit40 };
    const { unmount } = render(
      <ReingestStatus
        layerID="team-ops"
        state={{
          kind: 'refused',
          error: new ApiError(503, 'registry.unavailable', 'busy', true, ''),
          reset,
          applied: 'unknown',
        }}
        onStart={onStart}
        onReopenReset={onReopenReset}
        onDismiss={() => undefined}
        onStopWaiting={() => undefined}
      />,
    );
    let band = screen.getByRole('alert', { name: 'Reset refused' });
    expect(within(band).queryByRole('button', { name: 'Try again' })).toBeNull();
    expect(within(band).getByTestId('reset-outcome').textContent).toBe(
      "The layer's record does not show whether the registry applied the reset. The trust detail shows the record as it stands.",
    );
    fireEvent.click(within(band).getByRole('button', { name: 'Open the reset confirmation' }));
    expect(onReopenReset).toHaveBeenCalledTimes(1);
    unmount();
    render(
      <ReingestStatus
        layerID="team-ops"
        state={{ kind: 'frozen', error: new ApiError(409, 'ingest.frozen', 'frozen', false, ''), reset }}
        onStart={onStart}
        onReopenReset={onReopenReset}
        onDismiss={() => undefined}
        onStopWaiting={() => undefined}
      />,
    );
    expect(screen.queryByRole('dialog', { name: 'Reingest team-ops during a freeze window' })).toBeNull();
    band = screen.getByRole('alert', { name: 'Reset refused' });
    fireEvent.click(within(band).getByRole('button', { name: 'Open the reset confirmation' }));
    expect(onReopenReset).toHaveBeenCalledTimes(2);
    expect(onStart).not.toHaveBeenCalled();
  });
});

describe('where the trust detail offers the reset', () => {
  it('offers it beside exactly the next steps that name the reset', () => {
    const naming = Object.entries(nextSteps)
      .filter(([, step]) => stepNamesReset(step))
      .map(([key]) => key)
      .sort();
    expect(naming).toEqual([
      'ingest.attestation_stale|mark',
      'ingest.attestation_stale|not_descendant',
      'ingest.source_unreachable|fetch_deadline:lineage_query',
    ]);
  });

  it('reads the attestation record and the lineage source from the layer object', () => {
    const layer = (fields: Partial<LayerRecord>): LayerRecord => ({ id: 'a', source_type: 'git', ...fields }) as LayerRecord;
    expect(holdsAttestationRecord(layer({}))).toBe(false);
    expect(holdsAttestationRecord(layer({ attestation_mark: '2026-11-30T10:00:00Z' }))).toBe(true);
    expect(holdsAttestationRecord(layer({ attested_commit: commit40 }))).toBe(true);
    expect(holdsAttestationRecord(layer({ attestation_status: 'ok' }))).toBe(true);
    expect(answersLineage({ source_type: 'git' })).toBe(true);
    expect(answersLineage({ source_type: 'local' })).toBe(false);
    expect(answersLineage({ source_type: 's3' })).toBe(false);
  });

  it('judges a refused reset from the record before and after it', () => {
    const before = { attestation_mark: '2026-11-30T10:00:00Z', attested_commit: commit40 };
    // The record changed to the values the reset writes.
    expect(resetVerdict(before, { attestation_mark: '', attested_commit: '' }, '')).toBe('applied');
    expect(resetVerdict(before, {}, '')).toBe('applied');
    expect(resetVerdict(before, { attested_commit: commit64 }, commit64)).toBe('applied');
    // The record reads as before.
    expect(resetVerdict(before, { ...before }, commit64)).toBe('unchanged');
    // The record cannot tell the two apart: a failed read, a record that
    // already held the reset's values, and a record that changed to other
    // values.
    expect(resetVerdict(before, undefined, '')).toBe('unknown');
    expect(resetVerdict(undefined, before, '')).toBe('unknown');
    expect(resetVerdict({ attested_commit: commit40 }, { attested_commit: commit40 }, commit40)).toBe('unknown');
    expect(resetVerdict(before, { attestation_mark: '2026-12-01T00:00:00Z', attested_commit: commit64 }, '')).toBe(
      'unknown',
    );
  });
});
