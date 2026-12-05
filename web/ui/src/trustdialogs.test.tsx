// The Trust section of the layer register and update dialogs. Each case
// renders a dialog against a stubbed registry, drives the section through its
// own controls, and asserts what the page states and what request it sends,
// because the section's job is to build the trust members of the §7.3.1 layer
// writes and to state the registry's answer where the reader changes them.
//
// Spec: §13.10, §7.3.1 (Layer trust policy), §4.7.11 (Requirements file,
// Policy rules, Re-evaluation)

import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { afterEach, describe, expect, it, vi } from 'vitest';

import type { LayerRecord } from './api';
import { DialogBoundary } from './components/DialogBoundary';
import { RegisterLayerForm } from './surfaces/RegisterLayerForm';
import { UpdateLayerForm } from './surfaces/UpdateLayerForm';

import './index.css';

interface Sent {
  url: string;
  method: string;
  body: Record<string, unknown>;
}

interface Answer {
  status?: number;
  body?: unknown;
}

/** stubWrites answers every write with `answer` and records what was sent. */
function stubWrites(answer: (sent: Sent) => Answer): Sent[] {
  const sent: Sent[] = [];
  vi.stubGlobal(
    'fetch',
    vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
      const call: Sent = {
        url: String(input),
        method: init?.method ?? 'GET',
        body: typeof init?.body === 'string' ? (JSON.parse(init.body) as Record<string, unknown>) : {},
      };
      sent.push(call);
      const reply = answer(call);
      return Promise.resolve(
        new Response(JSON.stringify(reply.body ?? {}), {
          status: reply.status ?? 200,
          headers: { 'content-type': 'application/json' },
        }),
      );
    }),
  );
  return sent;
}

const issuer = 'https://token.actions.githubusercontent.com';
const identity = 'https://github.com/acme/ops-skills/.github/workflows/podium-attest.yml@refs/heads/main';

/** storedRequirement is a requirement as the layer object reports it, with
 * the binding the registry derived. */
const storedRequirement = {
  signers: [
    {
      issuer,
      identity,
      source_repository: 'https://github.com/acme/ops-skills',
      source_repository_ref: 'refs/heads/main',
    },
  ],
};

/** fileOf writes requirements as a requirements file. */
function fileOf(requirements: unknown[]): string {
  return JSON.stringify({ trust_requirements: requirements }, null, 2);
}

/** opsLayer is an admin-defined git layer under warn with one requirement
 * and one required type. */
function opsLayer(overrides: Partial<LayerRecord> = {}): LayerRecord {
  return {
    id: 'team-ops',
    source_type: 'git',
    repo: 'https://github.com/acme/ops-skills',
    ref: 'main',
    order: 10,
    organization: true,
    trust_mode: 'warn',
    trust_requirements: [storedRequirement],
    trust_require_types: ['hook'],
    trust_layer_root: '',
    ...overrides,
  };
}

const admin = { manage_any_layer: true };
const member = { manage_any_layer: false };

function renderUpdate(layer: LayerRecord, caps = admin, subject = 'alice@acme.com'): void {
  render(
    <UpdateLayerForm
      layer={layer}
      caps={caps}
      subject={subject}
      readOnly={false}
      onUpdated={() => undefined}
      onClose={() => undefined}
    />,
  );
}

function renderRegister(caps = admin, subject = 'alice@acme.com'): void {
  render(
    <RegisterLayerForm
      subject={subject}
      caps={caps}
      knownGroups={[]}
      knownIDs={[]}
      onRegistered={() => undefined}
      onClose={() => undefined}
      readOnly={false}
    />,
  );
}

/** fillRegistration names the fields a git registration needs. */
function fillRegistration(): void {
  fireEvent.change(screen.getByLabelText('Layer ID'), { target: { value: 'team-ops' } });
  fireEvent.change(screen.getByLabelText('Repository'), { target: { value: 'https://github.com/acme/ops-skills' } });
  fireEvent.change(screen.getByLabelText('Ref'), { target: { value: 'main' } });
}

function trustSection(): HTMLElement {
  return screen.getByTestId('trust-section');
}

function requirementsField(): HTMLTextAreaElement {
  return within(trustSection()).getByLabelText('Requirements');
}

function setRequirements(text: string): void {
  fireEvent.change(requirementsField(), { target: { value: text } });
}

function answer(): HTMLElement {
  return screen.getByTestId('trust-answer');
}

function writes(sent: Sent[]): Sent[] {
  return sent.filter((call) => call.method !== 'GET');
}

const updated = (layer: LayerRecord) => (): Answer => ({ body: { layer } });

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

describe('the Trust section of the layer dialogs', () => {
  // Spec: §13.10 — the mode is a choice of none, warn, and require, each with
  // a line that states what it does, and the registration carries the mode
  // the reader chose.
  it.each([
    ['none', 'nothing checked'],
    ['warn', 'serve, mark failures'],
    ['require', 'withhold failures'],
  ])('registers a layer under the mode %s, which states what it does', async (mode, help) => {
    const sent = stubWrites(() => ({ status: 201, body: { layer: { id: 'team-ops', source_type: 'git', order: 1 } } }));
    renderRegister();
    fillRegistration();
    const choice = within(trustSection()).getByRole('radio', { name: mode });
    expect(choice.getAttribute('aria-describedby')).not.toBeNull();
    expect(document.getElementById(choice.getAttribute('aria-describedby') ?? '')?.textContent).toBe(help);
    fireEvent.click(choice);
    setRequirements(fileOf([storedRequirement]));
    fireEvent.click(screen.getByRole('button', { name: 'Register' }));
    await waitFor(() => {
      expect(writes(sent)).toHaveLength(1);
    });
    expect(writes(sent)[0].body.trust_mode).toBe(mode);
    expect(writes(sent)[0].body.trust_requirements).toEqual([storedRequirement]);
  });

  // Spec: §13.10 — a registration carries a trust member only where the
  // reader set it, so an untouched section leaves the mode empty.
  it('registers with no trust member where the reader set none', async () => {
    const sent = stubWrites(() => ({ status: 201, body: { layer: { id: 'team-ops', source_type: 'git', order: 1 } } }));
    renderRegister();
    fillRegistration();
    for (const mode of ['none', 'warn', 'require']) {
      expect((within(trustSection()).getByRole('radio', { name: mode }) as HTMLInputElement).checked).toBe(false);
    }
    expect(within(trustSection()).getByTestId('trust-mode-default')).toBeTruthy();
    fireEvent.click(screen.getByRole('button', { name: 'Register' }));
    await waitFor(() => {
      expect(writes(sent)).toHaveLength(1);
    });
    const body = writes(sent)[0].body;
    expect(body).not.toHaveProperty('trust_mode');
    expect(body).not.toHaveProperty('trust_requirements');
    expect(body).not.toHaveProperty('trust_require_types');
  });

  // Spec: §13.10 — the update dialog opens on the stored mode and carries a
  // mode the reader changed.
  it('opens the update on the stored mode and sends the mode the reader chose', async () => {
    const sent = stubWrites(updated(opsLayer({ trust_mode: 'require' })));
    renderUpdate(opsLayer());
    expect((within(trustSection()).getByRole('radio', { name: 'warn' }) as HTMLInputElement).checked).toBe(true);
    fireEvent.click(within(trustSection()).getByRole('radio', { name: 'require' }));
    fireEvent.click(screen.getByRole('button', { name: 'Save and reingest' }));
    await waitFor(() => {
      expect(writes(sent)).toHaveLength(1);
    });
    const body = writes(sent)[0].body;
    expect(body.trust_mode).toBe('require');
    expect(body).not.toHaveProperty('trust_requirements');
    expect(body).not.toHaveProperty('trust_require_types');
  });

  // Spec: §13.10, §4.1 — one checkbox per first-class and built-in extension
  // type, and one for each other type the stored policy lists. The removed
  // types command and context are not offered.
  it('offers a checkbox per type the registry defines and keeps a stored extension type', () => {
    stubWrites(() => ({}));
    renderUpdate(opsLayer({ trust_require_types: ['hook', 'acme-widget'] }));
    const group = within(trustSection()).getByRole('group', { name: 'Required types' });
    const names = within(group)
      .getAllByRole('checkbox')
      .map((box) => box.getAttribute('aria-label') ?? box.closest('label')?.textContent);
    // The All box leads the row and is no type.
    expect(names).toEqual(['All', 'skill', 'agent', 'rule', 'hook', 'mcp-server', 'acme-widget']);
    expect((within(group).getByRole('checkbox', { name: 'hook' }) as HTMLInputElement).checked).toBe(true);
    expect((within(group).getByRole('checkbox', { name: 'acme-widget' }) as HTMLInputElement).checked).toBe(true);
    expect(within(group).queryByRole('checkbox', { name: 'command' })).toBeNull();
    expect(within(group).queryByRole('checkbox', { name: 'context' })).toBeNull();
  });

  // Spec: §13.10, §7.3.1 — a changed type list is sent in the order the
  // checkboxes draw it, and an unchanged one is not sent.
  it('sends the required types the reader changed', async () => {
    const sent = stubWrites(updated(opsLayer()));
    renderUpdate(opsLayer());
    const group = within(trustSection()).getByRole('group', { name: 'Required types' });
    fireEvent.click(within(group).getByRole('checkbox', { name: 'mcp-server' }));
    fireEvent.click(within(group).getByRole('checkbox', { name: 'skill' }));
    fireEvent.click(screen.getByRole('button', { name: 'Save and reingest' }));
    await waitFor(() => {
      expect(writes(sent)).toHaveLength(1);
    });
    const body = writes(sent)[0].body;
    expect(body.trust_require_types).toEqual(['skill', 'hook', 'mcp-server']);
    expect(body).not.toHaveProperty('trust_mode');
  });

  // Spec: §4.7.11 (Policy rules) — a policy that lists a type needs a mode
  // other than none, which the section states and holds the write on.
  it('refuses required types under the mode none', () => {
    stubWrites(() => ({}));
    renderUpdate(opsLayer());
    fireEvent.click(within(trustSection()).getByRole('radio', { name: 'none' }));
    expect(answer().textContent).toContain(
      'trust_require_types applies to a layer whose trust_mode is warn or require, and trust_mode is none.',
    );
    expect((screen.getByRole('button', { name: 'Save and reingest' }) as HTMLButtonElement).disabled).toBe(true);
  });

  // Spec: §13.10 — a valid file states the number of requirements and
  // signers, and the submit stays live.
  it('states a valid requirements file with its counts', () => {
    stubWrites(() => ({}));
    renderUpdate(opsLayer());
    expect(answer().textContent).toContain('Valid. 1 requirement, 1 signer.');
    setRequirements(
      fileOf([
        { ...storedRequirement, covers_layer: true },
        { optional: true, signers: [{ issuer: 'https://accounts.acme.com', identity: 'review-bot@acme.com' }, { issuer: 'https://accounts.acme.com', identity: 'scan-bot@acme.com' }] },
      ]),
    );
    expect(answer().textContent).toContain('Valid. 2 requirements, 3 signers.');
    expect(requirementsField().getAttribute('aria-invalid')).toBeNull();
    expect((screen.getByRole('button', { name: 'Save and reingest' }) as HTMLButtonElement).disabled).toBe(false);
  });

  // Spec: §4.7.11 (Requirements file) — a member a requirement does not
  // define is refused, so the format the requirements file does not use, such
  // as a requirement with a name, holds the write with the sentence inline.
  it('refuses a file with an undefined member inline and holds Save', () => {
    const sent = stubWrites(() => ({}));
    renderUpdate(opsLayer());
    setRequirements('[{"name":"build-provenance","covers":"layer"}]');
    expect(answer().textContent).toContain('The requirements file is an array, and it is a JSON object.');
    setRequirements('{"trust_requirements":[{"name":"build-provenance","signers":[]}]}');
    expect(answer().textContent).toContain('trust_requirements[0] holds the member "name", which it does not define.');
    expect(requirementsField().getAttribute('aria-invalid')).toBe('true');
    const save = screen.getByRole('button', { name: /^Save/ }) as HTMLButtonElement;
    expect(save.disabled).toBe(true);
    // A form submits on Enter from a field, which a disabled button does
    // not intercept, so the dialog holds that path too.
    fireEvent.submit(save.closest('form') as HTMLFormElement);
    expect(writes(sent)).toHaveLength(0);
  });

  // Spec: §4.7.11 (Policy rules) — a rule the policy settles alone is stated
  // with the registry's own wording, followed by the code it answers with,
  // linked to the troubleshooting page.
  it('states a broken policy rule with its code linked to troubleshooting', () => {
    stubWrites(() => ({}));
    renderUpdate(opsLayer());
    setRequirements(fileOf([storedRequirement, storedRequirement]));
    const statement = within(answer()).getByTestId('attest-failure');
    expect(statement.querySelector('.attest-fail')?.textContent).toBe(
      'trust_requirements holds 2 requirements and 0 of them set covers_layer; a policy with several requirements marks exactly one covering requirement.',
    );
    const code = within(statement).getByRole('link', { name: 'registry.invalid_argument' });
    expect(code.getAttribute('href')).toBe(
      'https://lennylabs.github.io/podium/signing-and-attestation/troubleshooting#a-refused-layer-trust-policy',
    );
    expect((screen.getByRole('button', { name: /^Save/ }) as HTMLButtonElement).disabled).toBe(true);
  });

  // Spec: §13.10, §7.3.1 — the registry decides the rules that read its
  // state, here the Sigstore instances it configures, and the dialog states
  // its refusal under the requirements in the same form and holds Save until
  // the reader changes the policy.
  it('states the registry’s refusal on save under the requirements and holds Save until an edit', async () => {
    const message =
      'layer trust policy: trust_requirements[0].signers[0] names the Sigstore instance "acme", which this registry does not configure';
    const sent = stubWrites(() => ({ status: 400, body: { code: 'registry.invalid_argument', message } }));
    renderUpdate(opsLayer());
    setRequirements(fileOf([{ signers: [{ ...storedRequirement.signers[0], instance: 'acme' }] }]));
    expect(answer().textContent).toContain('Valid. 1 requirement, 1 signer.');
    fireEvent.click(screen.getByRole('button', { name: 'Save and reingest' }));
    await waitFor(() => {
      expect(answer().textContent).toContain(
        'trust_requirements[0].signers[0] names the Sigstore instance "acme", which this registry does not configure.',
      );
    });
    expect(within(answer()).getByRole('link', { name: 'registry.invalid_argument' })).toBeTruthy();
    expect(screen.queryByRole('alert')).toBeNull();
    expect((screen.getByRole('button', { name: 'Save and reingest' }) as HTMLButtonElement).disabled).toBe(true);
    expect(writes(sent)).toHaveLength(1);
    setRequirements(
      fileOf([
        { ...storedRequirement, covers_layer: true },
        { optional: true, signers: [{ issuer: 'https://accounts.acme.com', identity: 'scan-bot@acme.com' }] },
      ]),
    );
    expect(answer().textContent).toContain('Valid. 2 requirements, 2 signers.');
    expect((screen.getByRole('button', { name: 'Save and reingest' }) as HTMLButtonElement).disabled).toBe(false);
  });

  // Spec: §13.10 — a registration the registry refuses for its policy is
  // stated under the requirements as well, and another refusal keeps the
  // banner at the head of the form.
  it('states the registry’s refusal of a registration’s policy under the requirements', async () => {
    const message = 'layer trust policy: trust_mode is below the tenant trust floor’s mode require';
    stubWrites(() => ({ status: 400, body: { code: 'registry.invalid_argument', message } }));
    renderRegister();
    fillRegistration();
    fireEvent.click(within(trustSection()).getByRole('radio', { name: 'warn' }));
    setRequirements(fileOf([storedRequirement]));
    fireEvent.click(screen.getByRole('button', { name: 'Register' }));
    await waitFor(() => {
      expect(answer().textContent).toContain('trust_mode is below the tenant trust floor’s mode require.');
    });
    expect(screen.queryByTestId('register-refusal')).toBeNull();
    expect((screen.getByRole('button', { name: 'Register' }) as HTMLButtonElement).disabled).toBe(true);
    expect(screen.getByTestId('register-foot-note').textContent).toBe('Correct the trust policy before registering.');
  });

  it('keeps a refusal of another member in the dialog’s banner', async () => {
    stubWrites(() => ({
      status: 400,
      body: { code: 'registry.invalid_argument', message: 'groups[0] is empty' },
    }));
    renderUpdate(opsLayer());
    fireEvent.click(within(trustSection()).getByRole('radio', { name: 'require' }));
    fireEvent.click(screen.getByRole('button', { name: 'Save and reingest' }));
    await screen.findByRole('alert');
    expect(answer().textContent).toContain('Valid. 1 requirement, 1 signer.');
  });

  // Spec: §4.7.11 (Re-evaluation), §13.10 — an update that changes the
  // policy requests an ingest cycle, which the submit names, and its patch
  // carries the requirements the dialog opened on as
  // expected_trust_requirements. An update that changes no trust member
  // carries none, so the floor does not check it.
  it('names the ingest cycle a policy change requests and carries only the changed members', async () => {
    const changedLayer = opsLayer({
      trust_requirements: [{ signers: [{ ...storedRequirement.signers[0], source_repository_ref: 'refs/heads/release' }] }],
    });
    const sent = stubWrites(updated(changedLayer));
    renderUpdate(opsLayer());
    expect(screen.getByRole('button', { name: 'Save changes' })).toBeTruthy();
    expect(requirementsField().value).toBe(`${fileOf([storedRequirement])}\n`);
    const changed = { signers: [{ ...storedRequirement.signers[0], source_repository_ref: 'refs/heads/release' }] };
    setRequirements(fileOf([changed]));
    fireEvent.click(screen.getByRole('button', { name: 'Save and reingest' }));
    await screen.findByText('Layer team-ops is updated. An ingest cycle under the new trust policy is requested.');
    const body = writes(sent)[0].body;
    expect(body.trust_requirements).toEqual([changed]);
    expect(body.expected_trust_requirements).toEqual([storedRequirement]);
    expect(body).not.toHaveProperty('trust_mode');
    expect(body).not.toHaveProperty('trust_require_types');
  });

  it('sends no trust member and keeps Save changes on an update of another member', async () => {
    const sent = stubWrites(updated(opsLayer()));
    renderUpdate(opsLayer());
    // A requirement written in other whitespace and with an explicit
    // public-good instance is the stored policy, so it is no change.
    setRequirements(JSON.stringify({ trust_requirements: [{ signers: [{ ...storedRequirement.signers[0], instance: 'public-good' }] }] }));
    fireEvent.change(screen.getByLabelText('Ref'), { target: { value: 'release' } });
    fireEvent.click(screen.getByRole('button', { name: 'Save changes' }));
    await screen.findByText('Layer team-ops is updated.');
    const body = writes(sent)[0].body;
    expect(body.ref).toBe('release');
    for (const member of ['trust_mode', 'trust_requirements', 'trust_require_types', 'expected_trust_requirements']) {
      expect(body).not.toHaveProperty(member);
    }
  });

  // Spec: §7.3.1 — an update that carries no trust member does not check the
  // stored policy, so a stored policy the section would refuse does not hold
  // an update of another member.
  it('does not hold an update that leaves a stored policy it would refuse', () => {
    stubWrites(() => ({}));
    renderUpdate(opsLayer({ trust_mode: 'none', trust_require_types: ['hook'] }));
    expect(answer().textContent).toContain('Valid. 1 requirement, 1 signer.');
    expect((screen.getByRole('button', { name: 'Save changes' }) as HTMLButtonElement).disabled).toBe(false);
    // A mode changed and changed back is no change, so the stored policy
    // stays unchecked.
    fireEvent.click(within(trustSection()).getByRole('radio', { name: 'warn' }));
    fireEvent.click(within(trustSection()).getByRole('radio', { name: 'none' }));
    expect((screen.getByRole('button', { name: 'Save changes' }) as HTMLButtonElement).disabled).toBe(false);
  });

  // Spec: §13.10, §7.3.1 — the section is drawn where the layer write rule
  // admits the caller on the dialog's target: the update on the stored class
  // and owner, the registration on the class it asks for and the registrant.
  it('draws the section only where the caller may set the layer’s trust policy', async () => {
    const sent = stubWrites(updated(opsLayer()));
    // A tenant admin on an admin-defined layer.
    renderUpdate(opsLayer(), admin);
    expect(screen.queryByTestId('trust-section')).not.toBeNull();
    cleanup();
    // The owner of a user-defined layer.
    renderUpdate(opsLayer({ user_defined: true, owner: 'alice@acme.com', users: ['alice@acme.com'] }), member);
    expect(screen.queryByTestId('trust-section')).not.toBeNull();
    cleanup();
    // Spec: §7.3.1 (Local-source authorization) — the owner who is no admin
    // of a layer whose stored source names a host path, a local layer or a
    // git repository on the file transport, gets no Trust section, because a
    // policy change requests a cycle that re-reads that source; the owner of
    // a git layer on a network repository and a tenant admin keep it.
    const own = { user_defined: true, owner: 'alice@acme.com', users: ['alice@acme.com'] };
    for (const [source, want] of [
      [{ source_type: 'local', local_path: '/home/alice/layer', repo: undefined }, false],
      [{ source_type: 'git', repo: 'file:///srv/repos/alice.git' }, false],
      [{ source_type: 'git', repo: '/srv/repos/alice.git' }, false],
      [{ source_type: 'git', repo: 'git@github.com:alice/layer.git' }, true],
    ] as const) {
      renderUpdate(opsLayer({ ...own, ...source }), member);
      expect(screen.queryByTestId('trust-section') !== null).toBe(want);
      cleanup();
    }
    renderUpdate(opsLayer({ ...own, source_type: 'local', local_path: '/home/alice/layer', repo: undefined }), admin);
    expect(screen.queryByTestId('trust-section')).not.toBeNull();
    cleanup();
    // A caller who is neither, on an admin-defined layer: the panel draws no
    // Edit there, and the dialog draws no Trust section or trust member.
    renderUpdate(opsLayer(), member);
    expect(screen.queryByTestId('trust-section')).toBeNull();
    fireEvent.click(screen.getByRole('button', { name: 'Save changes' }));
    await waitFor(() => {
      expect(writes(sent)).toHaveLength(1);
    });
    expect(Object.keys(writes(sent)[0].body).filter((k) => k.startsWith('trust') || k.startsWith('expected'))).toEqual([]);
    cleanup();
    // A registrant who resolves no subject and is no admin registers the
    // tenant's class, which the register rule does not admit.
    renderRegister(member, '');
    expect(screen.queryByTestId('trust-section')).toBeNull();
    cleanup();
    // A member registering their own layer.
    renderRegister(member, 'alice@acme.com');
    expect(screen.queryByTestId('trust-section')).not.toBeNull();
  });

  // Spec: §13.10 — the requirements are pasted or read from a local file.
  it('reads an uploaded requirements file into the field', async () => {
    stubWrites(() => ({}));
    renderUpdate(opsLayer({ trust_requirements: null, trust_require_types: null, trust_mode: 'none' }));
    expect(requirementsField().value).toBe('');
    expect(answer().textContent).toContain('No requirement.');
    const file = new File([fileOf([storedRequirement])], 'requirements.json', { type: 'application/json' });
    fireEvent.change(screen.getByLabelText('Upload a file'), { target: { files: [file] } });
    await waitFor(() => {
      expect(requirementsField().value).toBe(fileOf([storedRequirement]));
    });
    expect(answer().textContent).toContain('Valid. 1 requirement, 1 signer.');
    expect(screen.getByRole('button', { name: 'Save and reingest' })).toBeTruthy();
  });

  // Spec: §13.10 — every control of the section is labelled and reachable
  // from the keyboard: the modes are one named radio group, which the
  // browser moves through with the arrows, the types a named group of
  // checkboxes, the requirements a labelled field described by the answer,
  // which is a status region, and the upload a native file input in the Tab
  // order.
  it('labels every control and keeps each one in the keyboard order', () => {
    stubWrites(() => ({}));
    renderUpdate(opsLayer());
    const section = trustSection();
    const modes = within(section).getByRole('group', { name: 'Trust mode' });
    const radios = within(modes).getAllByRole('radio') as HTMLInputElement[];
    expect(radios.map((radio) => radio.value)).toEqual(['none', 'warn', 'require']);
    expect(new Set(radios.map((radio) => radio.name)).size).toBe(1);
    expect(radios.every((radio) => radio.tabIndex >= 0 && !radio.disabled)).toBe(true);
    expect(within(section).getByRole('group', { name: 'Required types' })).toBeTruthy();
    const field = requirementsField();
    expect(field.tagName).toBe('TEXTAREA');
    const described = document.getElementById(field.getAttribute('aria-describedby') ?? '');
    expect(described).toBe(answer());
    expect(described?.getAttribute('role')).toBe('status');
    const upload = screen.getByLabelText('Upload a file') as HTMLInputElement;
    expect(upload.type).toBe('file');
    expect(upload.tabIndex).toBeGreaterThanOrEqual(0);
    expect(upload.hidden).toBe(false);
    expect(getComputedStyle(upload).display).not.toBe('none');
    expect(getComputedStyle(upload).visibility).not.toBe('hidden');
    // A choice made from the keyboard is a change event on the radio, which
    // the section reads as a click does.
    radios[2].focus();
    fireEvent.click(radios[2]);
    expect(radios[2].checked).toBe(true);
    expect(document.activeElement).toBe(radios[2]);
  });
});

/** registryOf answers the layer list with `layers()`, read at each request,
 * and every write with `write`. */
function registryOf(layers: () => LayerRecord[], write: (sent: Sent) => Answer): Sent[] {
  return stubWrites((call) =>
    call.method === 'GET' && call.url === '/v1/layers' ? { body: { layers: layers() } } : write(call),
  );
}

function reads(sent: Sent[]): number {
  return sent.filter((call) => call.method === 'GET' && call.url === '/v1/layers').length;
}

describe('the Trust section after review', () => {
  // Spec: §13.10, §7.3.1 (Patch semantics on the update body) — the dialog
  // reads the layer again after a trust_requirements_changed refusal and
  // resets the section to that read, so the second save carries the
  // registry's current requirements as its expectation.
  it('re-reads the layer after a raced refusal and sends the fresh expectation on the next save', async () => {
    const other = { signers: [{ issuer: 'https://accounts.acme.com', identity: 'scan-bot@acme.com' }] };
    let stored: LayerRecord = opsLayer();
    let puts = 0;
    const sent = registryOf(
      () => [stored],
      (call) => {
        puts++;
        if (puts === 1) {
          // Another writer replaced the requirements after the dialog read
          // them.
          stored = opsLayer({ trust_requirements: [other] });
          return {
            status: 400,
            body: {
              code: 'registry.invalid_argument',
              message:
                'the trust requirements of layer team-ops changed since the client read them; read the layer again and repeat the update',
              details: { constraint: 'trust_requirements_changed' },
            },
          };
        }
        const requirements = call.body.trust_requirements as LayerRecord['trust_requirements'];
        return { body: { layer: opsLayer({ trust_requirements: requirements }) } };
      },
    );
    renderUpdate(opsLayer());
    await waitFor(() => {
      expect(reads(sent)).toBe(1);
    });
    const mine = { signers: [{ ...storedRequirement.signers[0], source_repository_ref: 'refs/heads/release' }] };
    setRequirements(fileOf([mine]));
    fireEvent.click(screen.getByRole('button', { name: 'Save and reingest' }));
    await screen.findByTestId('trust-notice');
    expect(reads(sent)).toBe(2);
    expect(requirementsField().value).toBe(`${fileOf([other])}\n`);
    setRequirements(fileOf([mine]));
    fireEvent.click(screen.getByRole('button', { name: 'Save and reingest' }));
    await screen.findByText('Layer team-ops is updated. An ingest cycle under the new trust policy is requested.');
    const saves = writes(sent);
    expect(saves).toHaveLength(2);
    expect(saves[0].body.expected_trust_requirements).toEqual([storedRequirement]);
    expect(saves[1].body.expected_trust_requirements).toEqual([other]);
  });

  // Spec: §13.10 — the dialog reads the layer when it opens, so a panel list
  // older than the stored policy does not become the expectation.
  it('opens on the policy the layer read reports rather than the panel’s copy', async () => {
    const other = { signers: [{ issuer: 'https://accounts.acme.com', identity: 'scan-bot@acme.com' }] };
    const sent = registryOf(
      () => [opsLayer({ trust_requirements: [other] })],
      () => ({ body: { layer: opsLayer() } }),
    );
    renderUpdate(opsLayer());
    await waitFor(() => {
      expect(requirementsField().value).toBe(`${fileOf([other])}\n`);
    });
    expect(screen.queryByTestId('trust-notice')).toBeNull();
    setRequirements(fileOf([storedRequirement]));
    fireEvent.click(screen.getByRole('button', { name: 'Save and reingest' }));
    await waitFor(() => {
      expect(writes(sent)).toHaveLength(1);
    });
    expect(writes(sent)[0].body.expected_trust_requirements).toEqual([other]);
  });

  // Spec: §13.10, §4.7.11 (Derived source binding) — the hand-written file
  // an operator first registered with derives to the stored requirements, so
  // it is no change: the control keeps Save changes, no trust member is sent,
  // and the outcome names no cycle.
  it('reads a hand-written file that derives to the stored policy as no change', async () => {
    const sent = registryOf(
      () => [opsLayer()],
      () => ({ body: { layer: opsLayer() } }),
    );
    renderUpdate(opsLayer());
    setRequirements(fileOf([{ signers: [{ issuer, identity }] }]));
    fireEvent.click(screen.getByRole('button', { name: 'Save changes' }));
    await screen.findByText('Layer team-ops is updated.');
    expect(screen.queryByText(/An ingest cycle/)).toBeNull();
    for (const member of ['trust_mode', 'trust_requirements', 'trust_require_types', 'expected_trust_requirements']) {
      expect(writes(sent)[0].body).not.toHaveProperty(member);
    }
  });

  // Spec: §13.10 — where the layer object carries no repository, the dialog
  // cannot derive the binding, so a changed list claims no cycle, and the
  // outcome states the cycle from the registry's answer, which here holds the
  // stored policy.
  it('labels the save Save where it cannot derive, and states the cycle from the registry’s answer', async () => {
    const noRepo = opsLayer({ repo: undefined });
    registryOf(
      () => [noRepo],
      () => ({ body: { layer: noRepo } }),
    );
    renderUpdate(noRepo);
    setRequirements(fileOf([{ signers: [{ issuer, identity }] }]));
    fireEvent.click(screen.getByRole('button', { name: 'Save' }));
    await screen.findByText('Layer team-ops is updated.');
    expect(screen.queryByText(/An ingest cycle/)).toBeNull();
  });

  // Spec: §13.10 — the registry's refusal of a registration's policy holds
  // the submit until the reader changes the policy, and a change to another
  // field does not release it.
  it('holds a refused registration until the policy changes', async () => {
    stubWrites(() => ({
      status: 400,
      body: {
        code: 'registry.invalid_argument',
        message: 'layer trust policy: trust_mode is below the tenant trust floor’s mode require',
      },
    }));
    renderRegister();
    fillRegistration();
    fireEvent.click(within(trustSection()).getByRole('radio', { name: 'warn' }));
    setRequirements(fileOf([storedRequirement]));
    fireEvent.click(screen.getByRole('button', { name: 'Register' }));
    await waitFor(() => {
      expect(answer().textContent).toContain('below the tenant trust floor');
    });
    fireEvent.change(screen.getByLabelText('Layer ID'), { target: { value: 'team-ops-2' } });
    expect((screen.getByRole('button', { name: 'Register' }) as HTMLButtonElement).disabled).toBe(true);
    expect(answer().textContent).toContain('below the tenant trust floor');
    fireEvent.click(within(trustSection()).getByRole('radio', { name: 'require' }));
    expect((screen.getByRole('button', { name: 'Register' }) as HTMLButtonElement).disabled).toBe(false);
  });

  // Spec: §13.10 — a chosen file is read only up to 1 MiB.
  it('refuses an uploaded file over 1 MiB and leaves the field as it was', async () => {
    stubWrites(() => ({}));
    renderUpdate(opsLayer());
    const before = requirementsField().value;
    const file = new File([new Uint8Array((1 << 20) + 1)], 'big.json', { type: 'application/json' });
    fireEvent.change(screen.getByLabelText('Upload a file'), { target: { files: [file] } });
    await screen.findByText(
      'The chosen file is larger than 1 MiB, so it is not read. A requirements file is a few kilobytes.',
    );
    expect(requirementsField().value).toBe(before);
  });

  // Spec: §13.10 — a member named twice, in any letter case, is refused with
  // a sentence and no code, because the file states no one value for it.
  it('refuses a member named twice with a sentence and no code', () => {
    stubWrites(() => ({}));
    renderUpdate(opsLayer());
    setRequirements(
      '{"trust_requirements":[{"signers":[{"issuer":"https://accounts.acme.com","identity":"a@acme.com"}],' +
        '"predicate_type":"https://slsa.dev/provenance/v1","predicate_type":null}]}',
    );
    expect(answer().textContent).toContain(
      'trust_requirements[0] holds the member predicate_type more than once, so the file states no one value for it.',
    );
    expect(within(answer()).queryByRole('link')).toBeNull();
    expect((screen.getByRole('button', { name: /^Save/ }) as HTMLButtonElement).disabled).toBe(true);
  });
});

describe('the layer dialogs under a deep file or a render error', () => {
  const deep = (levels: number) =>
    `{"trust_requirements":[${JSON.stringify(storedRequirement)}],"layer_roots":${'['.repeat(levels - 1)}${']'.repeat(levels - 1)}}`;

  // Spec: §13.10 — a pasted file nested 5000 levels deep, within the depth
  // the registry reads, leaves the dialog mounted and is read as valid.
  it('keeps the register dialog mounted when a 5000-level file is pasted', () => {
    stubWrites(() => ({}));
    renderRegister();
    fillRegistration();
    setRequirements(deep(5000));
    expect(screen.getByTestId('register-form')).toBeTruthy();
    expect(answer().textContent).toContain('Valid. 1 requirement, 1 signer.');
    expect((screen.getByRole('button', { name: 'Register' }) as HTMLButtonElement).disabled).toBe(false);
  });

  it('keeps the edit dialog mounted when a 9999-level file is pasted', () => {
    stubWrites(() => ({}));
    renderUpdate(opsLayer());
    setRequirements(deep(9999));
    expect(screen.getByRole('form', { name: 'Update team-ops' })).toBeTruthy();
    expect(answer().textContent).toContain('Valid. 1 requirement, 1 signer.');
  });

  // Spec: §13.10 — a render error inside a dialog closes into a statement of
  // it instead of unmounting the page.
  it('confines a render error to the dialog and closes it on request', () => {
    const closed = vi.fn();
    const Broken = (): never => {
      throw new Error('the section failed');
    };
    vi.spyOn(console, 'error').mockImplementation(() => undefined);
    render(
      <div>
        <p>panel underneath</p>
        <DialogBoundary title="Edit team-ops" onClose={closed}>
          <Broken />
        </DialogBoundary>
      </div>,
    );
    expect(screen.getByText('panel underneath')).toBeTruthy();
    const failure = screen.getByTestId('dialog-failure');
    expect(failure.textContent).toContain(
      "This dialog stopped because of an error in the page. Check the layer's current state before trying again.",
    );
    // The error can follow a request the dialog already sent, so the
    // statement makes no claim about whether one was sent.
    expect(failure.textContent).not.toMatch(/sent/);
    expect(failure.textContent).toContain('Error: the section failed');
    // The footer's Close, beside the dialog's own close control.
    fireEvent.click(screen.getByText('Close', { selector: '.modal-foot button' }));
    expect(closed).toHaveBeenCalledTimes(1);
  });
});

describe('the Trust section after the browser review', () => {
  function typesGroup(): HTMLElement {
    return within(trustSection()).getByRole('group', { name: 'Required types' });
  }

  function allBox(): HTMLInputElement {
    return within(typesGroup()).getByRole('checkbox', { name: 'All' }) as HTMLInputElement;
  }

  function typeBoxes(): HTMLInputElement[] {
    return (within(typesGroup()).getAllByRole('checkbox') as HTMLInputElement[]).filter((box) => box !== allBox());
  }

  // Spec: §13.10 (Layer panel). The All box is checked where every type is,
  // mixed where some are, and clear where none are, and it exposes the mixed
  // state to assistive technology as mixed. A native checkbox exposes its
  // `indeterminate` property as aria-checked="mixed", so the property is
  // what the case pins.
  it('states All as checked, mixed, or clear from the type boxes', () => {
    stubWrites(() => ({}));
    renderUpdate(opsLayer({ trust_require_types: ['hook'] }));
    expect(allBox().getAttribute('type')).toBe('checkbox');
    expect(allBox().checked).toBe(false);
    expect(allBox().indeterminate).toBe(true);
    // The mixed state is the property alone: an aria-checked attribute would
    // contradict it on the native checkbox.
    expect(allBox().hasAttribute('aria-checked')).toBe(false);
    for (const box of typeBoxes().filter((candidate) => candidate.checked)) {
      fireEvent.click(box);
    }
    expect(allBox().checked).toBe(false);
    expect(allBox().indeterminate).toBe(false);
    for (const box of typeBoxes()) {
      fireEvent.click(box);
    }
    expect(allBox().checked).toBe(true);
    expect(allBox().indeterminate).toBe(false);
  });

  // Spec: §13.10 (Layer panel). A press checks every type, or clears every
  // type when all are checked.
  it('checks every type from a mixed or clear state, and clears every type when all are checked', () => {
    stubWrites(() => ({}));
    renderUpdate(opsLayer({ trust_require_types: ['hook'] }));
    fireEvent.click(allBox());
    expect(typeBoxes().every((box) => box.checked)).toBe(true);
    expect(allBox().checked).toBe(true);
    fireEvent.click(allBox());
    expect(typeBoxes().some((box) => box.checked)).toBe(false);
    expect(allBox().checked).toBe(false);
    fireEvent.click(allBox());
    expect(typeBoxes().every((box) => box.checked)).toBe(true);
  });

  // Spec: §13.10 (Layer panel), §7.3.1. The dialog sends the checked types in
  // the order their boxes are drawn, whichever control checked them, and
  // never the All box itself.
  it('sends every type in the drawn order after All', async () => {
    const sent = stubWrites(updated(opsLayer()));
    renderUpdate(opsLayer({ trust_require_types: ['hook', 'acme-widget'] }));
    fireEvent.click(allBox());
    fireEvent.click(screen.getByRole('button', { name: 'Save and reingest' }));
    await waitFor(() => {
      expect(writes(sent)).toHaveLength(1);
    });
    expect(writes(sent)[0].body.trust_require_types).toEqual([
      'skill',
      'agent',
      'rule',
      'hook',
      'mcp-server',
      'acme-widget',
    ]);
  });

  it('sends an empty type list after All clears every type', async () => {
    const sent = stubWrites(updated(opsLayer()));
    renderUpdate(opsLayer());
    fireEvent.click(allBox());
    fireEvent.click(allBox());
    fireEvent.click(screen.getByRole('button', { name: 'Save and reingest' }));
    await waitFor(() => {
      expect(writes(sent)).toHaveLength(1);
    });
    expect(writes(sent)[0].body.trust_require_types).toEqual([]);
  });

  it('keeps All in the keyboard order ahead of the types', () => {
    stubWrites(() => ({}));
    renderUpdate(opsLayer());
    const boxes = within(typesGroup()).getAllByRole('checkbox');
    expect(boxes[0]).toBe(allBox());
    expect(allBox().tabIndex).toBeGreaterThanOrEqual(0);
    allBox().focus();
    fireEvent.click(allBox());
    expect(document.activeElement).toBe(allBox());
  });

  // Spec: §13.10 (Layer panel), §4.7.11 (Requirements file). A link beside
  // the requirements field leads to the documentation of the format, and its
  // accessible name names the format. It opens a new tab and says so.
  it('links the requirements label to the requirements file format', () => {
    stubWrites(() => ({}));
    renderUpdate(opsLayer());
    const link = within(trustSection()).getByRole('link', { name: 'Requirements file format (opens in a new tab)' });
    expect(link.getAttribute('href')).toBe(
      'https://lennylabs.github.io/podium/signing-and-attestation/registry/trust-policy#requirements-file',
    );
    expect(link.getAttribute('target')).toBe('_blank');
    expect(link.getAttribute('rel')).toContain('noreferrer');
    // The mark is the ⓘ the Usage page's tips draw, hidden from assistive
    // technology, which reads the link's name and that it opens a new tab.
    expect(link.classList.contains('info-tip-button')).toBe(true);
    expect(link.querySelector('[aria-hidden="true"]')?.textContent).toBe('ⓘ');
    // The link stands beside the label and leaves the field's own name alone.
    expect(requirementsField().id).toBe(
      link.closest('.trust-group-head')?.querySelector('label')?.getAttribute('for'),
    );
  });

  // Spec: §13.10 (Layer panel). The register dialog carries the same link.
  it('carries the same link in the register dialog', () => {
    stubWrites(() => ({}));
    renderRegister();
    expect(within(trustSection()).getByRole('link', { name: 'Requirements file format (opens in a new tab)' })).toBeTruthy();
  });

  // The radios draw themselves from the accent token as the checkboxes do,
  // rather than in the browser's own blue and grey. The dialog's field rule
  // paints text inputs, and it must leave the radios to their own rule.
  it('draws the mode radios as round accent controls inside their labels', () => {
    stubWrites(() => ({}));
    renderUpdate(opsLayer());
    const radio = within(trustSection()).getByRole('radio', { name: 'warn' }) as HTMLInputElement;
    const style = getComputedStyle(radio);
    expect(style.appearance).toBe('none');
    expect(style.borderRadius).toBe('50%');
    expect(style.paddingLeft).toBe('0px');
    expect(style.backgroundColor === 'var(--acc)' || style.background.includes('var(--acc)')).toBe(true);
    expect(radio.closest('label')?.classList.contains('trust-mode-label')).toBe(true);
  });

  // The update dialog's Visibility group draws no box, as the register
  // dialog's Visibility group and the Trust group draw none, so dark mode
  // shows no browser-default border around it.
  it('draws the update dialog’s Visibility group without a border', () => {
    stubWrites(() => ({}));
    renderUpdate(opsLayer());
    const group = screen.getByRole('group', { name: 'Visibility' });
    expect(group.classList.contains('visibility')).toBe(true);
    const style = getComputedStyle(group);
    expect(style.borderTopWidth === '0px' || style.borderTopStyle === 'none').toBe(true);
    expect(style.paddingLeft).toBe('0px');
    // The space the border and padding held under the last member field goes
    // to the bottom margin, so the rotation control under the group keeps its
    // distance from that field.
    expect(style.marginBottom).toBe('22px');
  });

  // Spec: §13.10 (Layer panel), §4.7.11 (Re-evaluation). A policy change
  // requests an ingest cycle the registry runs after it answers, so the
  // dialog hands the panel the layer's times to follow the cycle by, and the
  // panel reads its layers again when the dialog closes.
  it('hands the surface the watch of the requested cycle, and reads again on Done', async () => {
    const after = opsLayer({
      trust_mode: 'require',
      attestation_checked_at: '2026-12-01T10:00:00Z',
      last_ingested_at: '2026-12-01T09:59:00Z',
    });
    stubWrites(updated(after));
    const onUpdated = vi.fn();
    const onClose = vi.fn();
    render(
      <UpdateLayerForm
        layer={opsLayer()}
        caps={admin}
        subject="alice@acme.com"
        readOnly={false}
        onUpdated={onUpdated}
        onClose={onClose}
      />,
    );
    fireEvent.click(within(trustSection()).getByRole('radio', { name: 'require' }));
    fireEvent.click(screen.getByRole('button', { name: 'Save and reingest' }));
    await screen.findByText('Layer team-ops is updated. An ingest cycle under the new trust policy is requested.');
    expect(onUpdated.mock.calls).toEqual([
      [{ id: 'team-ops', checkedAt: '2026-12-01T10:00:00Z', ingestedAt: '2026-12-01T09:59:00Z' }],
    ]);
    fireEvent.click(screen.getByRole('button', { name: 'Done' }));
    expect(onClose).toHaveBeenCalledTimes(1);
    expect(onUpdated.mock.calls[1]).toEqual([null]);
  });

  it('hands no watch for an update that requests no cycle', async () => {
    stubWrites(updated(opsLayer({ root: 'skills' })));
    const onUpdated = vi.fn();
    render(
      <UpdateLayerForm
        layer={opsLayer()}
        caps={admin}
        subject="alice@acme.com"
        readOnly={false}
        onUpdated={onUpdated}
        onClose={() => undefined}
      />,
    );
    fireEvent.change(screen.getByLabelText('Root'), { target: { value: 'skills' } });
    fireEvent.click(screen.getByRole('button', { name: 'Save changes' }));
    await screen.findByText('Layer team-ops is updated.');
    expect(onUpdated.mock.calls).toEqual([[null]]);
  });
});
