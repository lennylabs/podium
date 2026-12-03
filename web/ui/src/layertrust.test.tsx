// The layer panel's attestation surfaces: the Trust column, the trust detail
// a row opens, and the attestation part of a reingest result. Each case drives
// the panel through its own API calls against a stubbed registry and asserts
// what the page renders, because every value the surfaces state is what the
// §7.3.1 layer object or the reingest response carried.
//
// Spec: §13.10

import { cleanup, fireEvent, render, screen, within } from '@testing-library/react';
import { afterEach, describe, expect, it, vi } from 'vitest';

import { bounded, signerLabel } from './attestation';
import { LayerPanel } from './surfaces/LayerPanel';

import './index.css';

interface Stub {
  status?: number;
  body?: unknown;
}

/** stubRegistry answers the panel's reads and its reingest. A path with no
 * stub answers 404, and the deleted-layer read is told apart from the layer
 * list by its query. */
function stubRegistry(layers: Record<string, unknown>[], reingest?: Stub): void {
  vi.stubGlobal(
    'fetch',
    vi.fn((input: RequestInfo | URL) => {
      const url = String(input);
      let stub: Stub = { status: 404, body: { code: 'registry.not_found', message: 'no stub' } };
      if (url === '/v1/layers') {
        stub = { body: { layers } };
      } else if (url.startsWith('/v1/layers?')) {
        stub = { body: { layers: [] } };
      } else if (url.startsWith('/v1/layers/reingest') && reingest !== undefined) {
        stub = reingest;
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

function renderPanel(): void {
  render(
    <LayerPanel
      subject="alice@acme.com"
      caps={{ manage_any_layer: true }}
      postureAnswered
      publicMode={false}
      readOnly={false}
      onCatalogChange={() => undefined}
      onReach={() => undefined}
    />,
  );
}

const issuer = 'https://token.actions.githubusercontent.com';
const attestIdentity = 'https://github.com/acme/ops-skills/.github/workflows/podium-attest.yml@refs/heads/main';
const commit = '4be71c2d9a0f3e5b6c7d8e9f0a1b2c3d4e5f6a7b';

/** gitLayer is an admin-defined git layer with the trust members a layer
 * object carries on every layer, overridden per case. */
function gitLayer(id: string, overrides: Record<string, unknown> = {}): Record<string, unknown> {
  return {
    id,
    source_type: 'git',
    repo: `git@github.com:acme/${id}.git`,
    ref: 'main',
    order: 10,
    organization: true,
    trust_mode: 'none',
    trust_requirements: null,
    trust_require_types: null,
    trust_layer_root: '',
    ...overrides,
  };
}

/** covering is a one-requirement policy signed by the layer's workflow. */
const covering = [{ signers: [{ issuer, identity: attestIdentity, source_repository_ref: 'refs/heads/main' }] }];

/** row is the table row of a layer. */
async function row(id: string): Promise<HTMLElement> {
  const name = await screen.findByText(id, { selector: '.layer-name' });
  return name.closest('tr') as HTMLElement;
}

/** trustCell is the Trust column's cell of a row, which is the fifth cell. */
async function trustCell(id: string): Promise<HTMLElement> {
  return (await row(id)).querySelectorAll('td')[4] as HTMLElement;
}

/** openDetail presses a row's Trust cell and returns the detail it opens. */
async function openDetail(id: string): Promise<HTMLElement> {
  fireEvent.click(within(await trustCell(id)).getByRole('button'));
  return screen.getByLabelText(`Trust detail for ${id}`);
}

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

describe('the Trust column', () => {
  it('holds the mode alone, as mono text with a state dot, for each mode', async () => {
    stubRegistry([
      gitLayer('org-defaults'),
      gitLayer('team-ops', { trust_mode: 'warn', trust_requirements: covering }),
      gitLayer('team-finance', { trust_mode: 'require', trust_requirements: covering }),
      gitLayer('team-misc', { trust_mode: '' }),
    ]);
    renderPanel();
    await row('org-defaults');
    const header = Array.from(document.querySelectorAll('table.layer-table thead th')).map((th) => th.textContent);
    expect(header).toContain('Trust');
    const cases: [string, string, string][] = [
      ['org-defaults', 'none', 'trust-mode-none'],
      ['team-ops', 'warn', 'trust-mode-warn'],
      ['team-finance', 'require', 'trust-mode-require'],
      ['team-misc', 'default', 'trust-mode-none'],
    ];
    for (const [id, text, tone] of cases) {
      const cell = await trustCell(id);
      const mark = within(cell).getByTestId('trust-mode');
      // The header names the fact, so the cell carries no "trust:" prefix.
      expect(mark.textContent).toBe(text);
      expect(mark.className).toContain(tone);
      expect(cell.textContent).not.toContain('trust:');
      expect(within(cell).queryByTestId('trust-failed')).toBeNull();
    }
    // An empty mode resolves through settings no layer read reports, so the
    // mark states the rule on its title rather than naming a mode.
    expect(within(await trustCell('team-misc')).getByTestId('trust-mode').title).toContain('tenant trust floor');
  });

  it('adds a failed last check in red text with the code on its title', async () => {
    stubRegistry([
      gitLayer('team-ops', {
        trust_mode: 'warn',
        trust_requirements: covering,
        attestation_status: 'ingest.attestation_stale',
        attestation_details: { constraint: 'mark' },
      }),
      gitLayer('team-finance', { trust_mode: 'require', trust_requirements: covering, attestation_status: 'ok' }),
    ]);
    renderPanel();
    const failed = within(await trustCell('team-ops')).getByTestId('trust-failed');
    expect(failed.textContent).toBe('Last check failed');
    expect(failed.className).toContain('attest-fail');
    expect(failed.title).toBe('ingest.attestation_stale');
    // A check that passed adds nothing to the cell.
    expect(within(await trustCell('team-finance')).queryByTestId('trust-failed')).toBeNull();
  });
});

// Spec: §13.10 (Layer panel). The table keeps its column widths and scrolls
// sideways below them, so at a phone's width the Trust column sits behind
// the pinned actions. The row repeats its trust marks under the layer name,
// which the stylesheet draws only while the table's container is narrow.
describe('the trust marks under the layer name', () => {
  it('states the mode and a failed last check under the name, hidden from assistive technology', async () => {
    stubRegistry([
      gitLayer('team-ops', { trust_mode: 'require', trust_requirements: covering, attestation_status: 'ingest.attestation_missing' }),
      gitLayer('team-docs', { trust_mode: '' }),
    ]);
    renderPanel();
    const nameCell = (await row('team-ops')).querySelectorAll('td')[1];
    const narrow = within(nameCell as HTMLElement).getByTestId('layer-trust-narrow');
    expect(narrow.getAttribute('aria-hidden')).toBe('true');
    expect(within(narrow).getByTestId('trust-mode-narrow').textContent).toBe('require');
    expect(narrow.textContent).toContain('Last check failed');
    const quiet = within((await row('team-docs')).querySelectorAll('td')[1] as HTMLElement).getByTestId(
      'layer-trust-narrow',
    );
    expect(quiet.textContent).toBe('default');
    // The Trust cell still holds the marks, once, as the column's own.
    expect(within(await trustCell('team-ops')).getAllByTestId('trust-mode')).toHaveLength(1);
  });
});

describe('the trust detail', () => {
  it('states a failed last check as a sentence, then its code linked to troubleshooting, then the next step', async () => {
    const checkedAt = new Date(Date.now() - 20 * 60 * 1000).toISOString();
    stubRegistry([
      gitLayer('team-ops', {
        trust_mode: 'warn',
        trust_requirements: covering,
        attestation_status: 'ingest.attestation_stale',
        attestation_details: { constraint: 'mark' },
        attested_commit: commit,
        attestation_dropped: 1,
        attestation_checked_at: checkedAt,
      }),
    ]);
    renderPanel();
    const toggle = within(await trustCell('team-ops')).getByRole('button');
    expect(toggle.getAttribute('aria-expanded')).toBe('false');
    const detail = await openDetail('team-ops');
    expect(toggle.getAttribute('aria-expanded')).toBe('true');
    expect(toggle.getAttribute('aria-controls')).toBe(detail.id);
    const check = within(detail).getByTestId('trust-last-check');
    const failure = within(check).getByTestId('attest-failure');
    const [sentence, codeLine] = Array.from(failure.children) as HTMLElement[];
    expect(sentence.textContent).toBe('The newest bundle is older than the one the registry last accepted.');
    expect(sentence.className).toContain('attest-fail');
    expect(codeLine.textContent).toBe('ingest.attestation_stale · mark · 20m ago');
    const link = within(codeLine).getByRole('link', { name: 'ingest.attestation_stale' });
    expect(link.getAttribute('href')).toBe(
      'https://lennylabs.github.io/podium/signing-and-attestation/troubleshooting#podium-layer-show-and-podium-layer-reingest',
    );
    // The next step is the text `podium layer show` prints, with the layer
    // named where the command names a placeholder.
    expect(within(check).getByTestId('trust-next-step').textContent).toBe(
      'The newest bundle on the tracked ref is older than the last accepted one. Run the signing workflow on the ' +
        "current tip of the main branch. After a change of the layer's source, reset the mark with " +
        '`podium layer reingest team-ops --reset-attestation-mark`.',
    );
    // A git layer on a host the UI can link to links its attested commit.
    const attested = within(check).getByRole('link', { name: '4be71c2' });
    expect(attested.getAttribute('href')).toBe(`https://github.com/acme/team-ops/commit/${commit}`);
    expect(within(check).getByTestId('trust-dropped').textContent).toContain('1 artifact');
  });

  it('states that required types have no effect while the mode is none', async () => {
    stubRegistry([
      gitLayer('legacy', { trust_mode: 'none', trust_requirements: covering, trust_require_types: ['hook', 'mcp-server'] }),
      gitLayer('team-ops', { trust_mode: 'warn', trust_requirements: covering, trust_require_types: ['hook'] }),
    ]);
    renderPanel();
    const legacy = within(await openDetail('legacy')).getByTestId('trust-policy');
    expect(legacy.textContent).toContain('hook, mcp-server');
    expect(within(legacy).getByTestId('trust-types-inert').textContent).toBe(
      'Required types have no effect while the mode is none.',
    );
    const ops = within(await openDetail('team-ops')).getByTestId('trust-policy');
    expect(within(ops).queryByTestId('trust-types-inert')).toBeNull();
  });

  it('lists one entry per requirement with its role, predicate type, and signers', async () => {
    stubRegistry([
      gitLayer('team-ops', {
        trust_mode: 'warn',
        trust_require_types: ['hook', 'mcp-server'],
        trust_requirements: [
          {
            covers_layer: true,
            predicate_type: 'https://slsa.dev/provenance/v1',
            signers: [{ issuer, identity: attestIdentity, source_repository_ref: 'refs/heads/main' }],
          },
          {
            optional: true,
            predicate_type: 'https://acme.example/review/v1',
            signers: [
              {
                issuer,
                identity: 'https://github.com/acme/ops-skills/.github/workflows/review.yml@refs/heads/main',
                any_ref: true,
              },
            ],
          },
          { signers: [{ issuer: 'https://accounts.google.com', identity: 'scanner@acme.com' }] },
        ],
      }),
    ]);
    renderPanel();
    const policy = within(await openDetail('team-ops')).getByTestId('trust-policy');
    const entries = within(policy).getAllByTestId('trust-requirement');
    expect(entries).toHaveLength(3);
    // Spec: §4.7.11. The registry names a requirement by its position counted
    // from zero, so the entries are numbered the same way.
    expect(entries.map((entry) => entry.querySelector('strong')?.textContent)).toEqual([
      'Requirement 0',
      'Requirement 1',
      'Requirement 2',
    ]);
    expect(entries[0].querySelector('.trust-req-role')?.textContent).toBe('Covers the layer · Build provenance');
    expect(entries[1].querySelector('.trust-req-role')?.textContent).toBe(
      'Optional · https://acme.example/review/v1',
    );
    expect(entries[2].querySelector('.trust-req-role')?.textContent).toBe('Required · any predicate type');
    const signer = within(entries[0]).getByTestId('trust-signer');
    const summary = signer.querySelector('summary') as HTMLElement;
    expect(summary.textContent).toBe('Signer 0: acme/ops-skills · podium-attest.yml @ main');
    // The full issuer and identity are on the line for a reader who hovers,
    // and in the signer's expanded detail for one who cannot.
    expect(summary.title).toBe(`${issuer}\n${attestIdentity}`);
    const facts = Array.from(signer.querySelectorAll('.rail-fact')).map((fact) => [
      fact.querySelector('dt')?.textContent,
      fact.querySelector('dd')?.textContent,
    ]);
    expect(facts).toEqual([
      ['issuer', issuer],
      ['identity', attestIdentity],
      ['source ref', 'refs/heads/main'],
    ]);
    // A binding that admits any ref is stated beside the signer it widens.
    expect(within(entries[1]).getByTestId('trust-signer').querySelector('summary')?.textContent).toBe(
      'Signer 0: acme/ops-skills · review.yml @ main (any ref)',
    );
    expect(within(entries[2]).getByTestId('trust-signer-label').textContent).toBe('scanner@acme.com');
    // Each entry is set off by a hairline rather than boxed.
    expect(policy.querySelector('.trust-reqs')).not.toBeNull();
  });

  it('numbers each signer within its requirement from zero, as the trust floor page does', async () => {
    // Spec: §7.3.1 (Trust floor read). A floor reason names a signer by its
    // position in its requirement's signers, counted from zero, so the trust
    // detail numbers the signers the same way and a reason such as "Signer 2
    // of requirement 1" leads to one entry.
    stubRegistry([
      gitLayer('team-ops', {
        trust_mode: 'require',
        trust_requirements: [
          { covers_layer: true, signers: [{ issuer, identity: attestIdentity }] },
          {
            signers: [
              { issuer: 'https://accounts.google.com', identity: 'alice@acme.com' },
              { issuer: 'https://accounts.google.com', identity: 'bob@acme.com' },
              { issuer: 'https://accounts.google.com', identity: 'carol@acme.com' },
            ],
          },
        ],
      }),
    ]);
    renderPanel();
    const entries = within(within(await openDetail('team-ops')).getByTestId('trust-policy')).getAllByTestId(
      'trust-requirement',
    );
    const positions = (entry: HTMLElement) =>
      within(entry)
        .getAllByTestId('trust-signer')
        .map((signer) => signer.querySelector('summary')?.textContent);
    expect(positions(entries[0])).toEqual(['Signer 0: acme/ops-skills · podium-attest.yml @ main']);
    expect(positions(entries[1])).toEqual([
      'Signer 0: alice@acme.com',
      'Signer 1: bob@acme.com',
      'Signer 2: carol@acme.com',
    ]);
    const position = within(entries[1]).getAllByTestId('trust-signer')[2].querySelector('.trust-signer-pos');
    expect(position?.getAttribute('title')).toBe("Its position in the requirement's signers, counted from zero");
  });

  it('bounds a long identity it draws and keeps the whole value on its title and in its detail', async () => {
    const identity = `https://ci.acme.example/pipelines/${'stage/'.repeat(50)}sign@main`;
    const longRepo = `https://github.com/acme/${'very-long-repository-name-'.repeat(6)}x/.github/workflows/podium-attest.yml@refs/heads/release/2026-q4`;
    stubRegistry([
      gitLayer('team-ops', {
        trust_mode: 'require',
        trust_requirements: [{ signers: [{ issuer: 'https://ci.acme.example', identity }, { issuer, identity: longRepo }] }],
      }),
    ]);
    renderPanel();
    const signers = within(await openDetail('team-ops')).getAllByTestId('trust-signer');
    const first = within(signers[0]).getByTestId('trust-signer-label');
    // The drawn label is cut to 96 characters with an ellipsis, as its own
    // bidirectional run.
    expect(first.tagName).toBe('BDI');
    expect(Array.from(first.textContent ?? '')).toHaveLength(96);
    expect(first.textContent).toBe(bounded(identity));
    expect(signers[0].querySelector('summary')?.title).toBe(`https://ci.acme.example\n${identity}`);
    expect(signers[0].textContent).toContain(identity);
    expect(window.getComputedStyle(signers[0]).overflowWrap).toBe('anywhere');
    const second = within(signers[1]).getByTestId('trust-signer-label');
    // A workflow label over the limit is cut inside the repository name, and
    // the owner, the workflow, and the ref stay whole.
    expect(second.textContent).toBe(signerLabel({ issuer, identity: longRepo }));
    expect(Array.from(second.textContent ?? '')).toHaveLength(96);
    expect(second.textContent?.startsWith('acme/very-long')).toBe(true);
    expect(second.textContent?.endsWith(' · podium-attest.yml @ release/2026-q4')).toBe(true);
    expect(signers[1].querySelector('summary')?.title).toBe(`${issuer}\n${longRepo}`);
  });

  it('states the visibility in force and a pending visibility waiting for a signed state', async () => {
    stubRegistry([
      gitLayer('team-ops', {
        organization: false,
        groups: ['acme-ops'],
        trust_mode: 'warn',
        trust_requirements: covering,
        visibility_source: 'declared',
        visibility_pending: { public: false, organization: true, groups: null, users: null },
      }),
      gitLayer('team-finance', { trust_mode: 'require', trust_requirements: covering }),
    ]);
    renderPanel();
    const visibility = within(await openDetail('team-ops')).getByTestId('trust-visibility');
    expect(visibility.textContent).toContain('group: acme-ops (declared)');
    expect(within(visibility).getByTestId('trust-visibility-pending').textContent).toBe(
      'organization until a signed state is accepted',
    );
    // A layer that --layer-path does not bootstrap carries neither member, and
    // its visibility is the row's own column.
    expect(within(await openDetail('team-finance')).queryByTestId('trust-visibility')).toBeNull();
  });
});

describe('the reingest result', () => {
  it('states a cycle refused under require as a sentence and its code, and that nothing was stored', async () => {
    stubRegistry([gitLayer('team-finance', { trust_mode: 'require', trust_requirements: covering })], {
      status: 422,
      body: {
        code: 'ingest.attestation_missing',
        message: 'ingest.attestation_missing: no bundle',
        retryable: false,
        details: { constraint: 'no_bundle' },
      },
    });
    renderPanel();
    await row('team-finance');
    fireEvent.click(screen.getByRole('button', { name: 'Reingest team-finance' }));
    const band = await screen.findByLabelText('Reingest refused');
    expect(within(band).getByText('The registry refused this reingest and stored nothing.')).toBeTruthy();
    const failure = within(band).getByTestId('attest-failure');
    expect(failure.children[0].textContent).toBe("The layer's attestation directory holds no bundle.");
    expect(failure.children[1].textContent).toBe('ingest.attestation_missing · no_bundle');
    expect(within(band).getByTestId('reingest-next-step').textContent).toBe(
      'Check that the tracked ref is the signed ref and that the last run of the signing workflow succeeded.',
    );
    expect(within(failure).getByRole('link').getAttribute('href')).toContain('signing-and-attestation/troubleshooting');
    // The envelope does not say the condition clears, so no retry is offered.
    expect(within(band).queryByRole('button', { name: 'Try again' })).toBeNull();
  });

  it('states a fetch that reached its deadline the way the trust detail states it', async () => {
    // Spec: §4.7.11 (Attestation record), §7.3.1 (Git fetch). The record
    // holds this failure as a failed check, so the refusal carries the same
    // sentence, the same linked code, and the same next step as the layer's
    // trust detail.
    const details = {
      constraint: 'fetch_deadline',
      setting: 'PODIUM_GIT_FETCH_TIMEOUT',
      operation: 'lineage_query',
      depth: 64,
    };
    stubRegistry(
      [
        gitLayer('team-finance', {
          trust_mode: 'require',
          trust_requirements: covering,
          attestation_status: 'ingest.source_unreachable',
          attestation_details: details,
          attestation_checked_at: new Date().toISOString(),
        }),
      ],
      {
        status: 502,
        body: {
          code: 'ingest.source_unreachable',
          message: 'ingest.source_unreachable: the Git fetch reached PODIUM_GIT_FETCH_TIMEOUT',
          retryable: false,
          details,
        },
      },
    );
    renderPanel();
    await row('team-finance');
    fireEvent.click(screen.getByRole('button', { name: 'Reingest team-finance' }));
    const band = await screen.findByLabelText('Reingest refused');
    // The cycle stored no artifact, but it wrote the failure into the layer's
    // attestation record, so the band does not say the layer is unchanged.
    expect(within(band).getByText('The registry refused this reingest and stored no artifact.')).toBeTruthy();
    expect(band.textContent).not.toContain('the layer is unchanged');
    const failure = within(band).getByTestId('attest-failure');
    expect(failure.children[0].textContent).toBe(
      'The Git fetch reached its deadline before the history answered the lineage check.',
    );
    expect(failure.children[1].textContent).toBe('ingest.source_unreachable · fetch_deadline');
    const href = within(failure).getByRole('link').getAttribute('href') ?? '';
    expect(href).toContain('signing-and-attestation/troubleshooting');
    const step = within(band).getByTestId('reingest-next-step').textContent ?? '';
    expect(step).toContain('Raise PODIUM_GIT_FETCH_TIMEOUT');
    // The trust detail of the same layer states the record in the same words.
    const detail = await openDetail('team-finance');
    const recorded = within(within(detail).getByTestId('trust-last-check')).getByTestId('attest-failure');
    expect(recorded.children[0].textContent).toBe(failure.children[0].textContent);
    expect(within(recorded).getByRole('link').getAttribute('href')).toBe(href);
    expect(within(detail).getByTestId('trust-next-step').textContent).toBe(step);
  });

  it('states a snapshot deadline on a none layer with no lineage check and no mark', async () => {
    // Spec: §7.3.1 (Git fetch: Deadline). The clone runs under every mode,
    // and a layer under none has no lineage check and no mark to reset.
    stubRegistry([gitLayer('team-docs', { trust_mode: 'none' })], {
      status: 502,
      body: {
        code: 'ingest.source_unreachable',
        message: 'git snapshot did not finish within PODIUM_GIT_FETCH_TIMEOUT (10m0s)',
        retryable: false,
        details: { constraint: 'fetch_deadline', setting: 'PODIUM_GIT_FETCH_TIMEOUT', operation: 'snapshot', depth: 8 },
      },
    });
    renderPanel();
    await row('team-docs');
    fireEvent.click(screen.getByRole('button', { name: 'Reingest team-docs' }));
    const band = await screen.findByLabelText('Reingest refused');
    expect(within(band).getByText('The registry refused this reingest and stored no artifact.')).toBeTruthy();
    const failure = within(band).getByTestId('attest-failure');
    expect(failure.children[0].textContent).toBe(
      "The Git clone of the layer's snapshot reached PODIUM_GIT_FETCH_TIMEOUT before it finished.",
    );
    expect(failure.children[1].textContent).toBe('ingest.source_unreachable · fetch_deadline');
    expect(within(failure).getByRole('link').getAttribute('href')).toContain('signing-and-attestation/troubleshooting');
    expect(within(band).getByTestId('reingest-next-step').textContent).toBe(
      'The Git snapshot of this layer did not finish within PODIUM_GIT_FETCH_TIMEOUT. Raise PODIUM_GIT_FETCH_TIMEOUT, or check the size of the repository and the network between the registry and the remote.',
    );
    expect(band.textContent).toContain('git snapshot did not finish within PODIUM_GIT_FETCH_TIMEOUT (10m0s)');
    expect(band.textContent).not.toContain('lineage');
    expect(band.textContent).not.toContain('reset');
    expect(band.textContent).not.toContain('the layer is unchanged');
  });

  it('states a deadline of an unknown operation in the registry message, with no next step', async () => {
    stubRegistry([gitLayer('team-docs', { trust_mode: 'warn', trust_requirements: covering })], {
      status: 502,
      body: {
        code: 'ingest.source_unreachable',
        message: 'git call did not finish within PODIUM_GIT_FETCH_TIMEOUT (10m0s)',
        retryable: false,
        details: { constraint: 'fetch_deadline', operation: 'archive' },
      },
    });
    renderPanel();
    await row('team-docs');
    fireEvent.click(screen.getByRole('button', { name: 'Reingest team-docs' }));
    const band = await screen.findByLabelText('Reingest refused');
    const failure = within(band).getByTestId('attest-failure');
    expect(failure.children[0].textContent).toBe('git call did not finish within PODIUM_GIT_FETCH_TIMEOUT (10m0s)');
    expect(failure.children[1].textContent).toBe('ingest.source_unreachable · fetch_deadline');
    expect(within(band).queryByTestId('reingest-next-step')).toBeNull();
    expect(band.textContent).not.toContain('lineage');
    expect(band.textContent).not.toContain('reset');
  });

  it('states a recorded snapshot deadline in the trust detail without a lineage check or a reset', async () => {
    stubRegistry([
      gitLayer('team-ops', {
        trust_mode: 'warn',
        trust_requirements: covering,
        attestation_status: 'ingest.source_unreachable',
        attestation_details: { constraint: 'fetch_deadline', operation: 'snapshot', depth: 8 },
        attestation_checked_at: new Date().toISOString(),
      }),
      gitLayer('team-docs', {
        trust_mode: 'warn',
        trust_requirements: covering,
        attestation_status: 'ingest.source_unreachable',
        attestation_details: { constraint: 'fetch_deadline' },
        attestation_checked_at: new Date().toISOString(),
      }),
    ]);
    renderPanel();
    const snapshot = within(await openDetail('team-ops')).getByTestId('trust-last-check');
    expect(within(snapshot).getByTestId('attest-failure').children[0].textContent).toBe(
      "The Git clone of the layer's snapshot reached PODIUM_GIT_FETCH_TIMEOUT before it finished.",
    );
    expect(within(snapshot).getByTestId('trust-next-step').textContent).toContain('Raise PODIUM_GIT_FETCH_TIMEOUT');
    expect(snapshot.textContent).not.toContain('reset');
    expect(within(snapshot).queryByRole('button', { name: /Reset the attestation mark/ })).toBeNull();
    // A record that names no operation states the deadline alone, with no
    // next step, because either step names a cause the record does not.
    const bare = within(await openDetail('team-docs')).getByTestId('trust-last-check');
    expect(within(bare).getByTestId('attest-failure').children[0].textContent).toBe(
      'The Git fetch for this layer reached PODIUM_GIT_FETCH_TIMEOUT.',
    );
    expect(within(bare).queryByTestId('trust-next-step')).toBeNull();
  });

  it('keeps the plain refusal for a source failure the attestation record does not hold', async () => {
    stubRegistry([gitLayer('team-finance', { trust_mode: 'require', trust_requirements: covering })], {
      status: 502,
      body: {
        code: 'ingest.source_unreachable',
        message: 'ingest.source_unreachable: the remote refused the connection',
        retryable: true,
      },
    });
    renderPanel();
    await row('team-finance');
    fireEvent.click(screen.getByRole('button', { name: 'Reingest team-finance' }));
    const band = await screen.findByLabelText('Reingest refused');
    expect(within(band).getByText('The registry refused this reingest and the layer is unchanged.')).toBeTruthy();
    expect(within(band).queryByTestId('attest-failure')).toBeNull();
  });

  it('states the drops of a cycle under warn and lists each dropped artifact', async () => {
    stubRegistry([gitLayer('team-ops', { trust_mode: 'warn', trust_requirements: covering })], {
      body: {
        layer: 'team-ops',
        accepted: 2,
        idempotent: 10,
        rejected: [
          {
            artifact_id: 'ops/hooks/rotate-keys',
            code: 'ingest.attestation_missing',
            reason: 'no accepted bundle of requirement 1 lists the artifact',
            details: { scope: 'artifact', requirement: 1 },
          },
          { artifact_id: 'ops/skills/other', code: 'ingest.collision', reason: 'collides with org-defaults' },
        ],
      },
    });
    renderPanel();
    await row('team-ops');
    fireEvent.click(screen.getByRole('button', { name: 'Reingest team-ops' }));
    const report = await screen.findByLabelText('Reingest result for team-ops');
    const attestation = within(report).getByTestId('reingest-attestation');
    expect(attestation.querySelector('p')?.textContent).toBe(
      'Finished with attestation failures. 12 artifacts stored, 1 dropped.',
    );
    // A rejection for another rule is the counts' business, not this list's.
    const drops = within(attestation).getAllByTestId('reingest-drop');
    expect(drops).toHaveLength(1);
    // Each drop states the cause as a sentence, then its code, linked to the
    // troubleshooting page, and the requirement it failed, counted from zero.
    const failure = within(drops[0]).getByTestId('attest-failure');
    expect(drops[0].textContent?.startsWith('ops/hooks/rotate-keys: dropped.')).toBe(true);
    expect(failure.children[0].textContent).toBe('No accepted bundle of a required attestation lists this artifact.');
    expect(failure.children[1].textContent).toBe('ingest.attestation_missing · requirement 1');
    expect(within(failure).getByRole('link', { name: 'ingest.attestation_missing' })).toBeTruthy();
    expect(within(attestation).getByText("Under warn, the layer's last check reports the layer step's result.")).toBeTruthy();
  });

  it('states a clean pass under require', async () => {
    stubRegistry([gitLayer('team-finance', { trust_mode: 'require', trust_requirements: covering })], {
      body: { layer: 'team-finance', accepted: 1, idempotent: 17, rejected: [] },
    });
    renderPanel();
    await row('team-finance');
    fireEvent.click(screen.getByRole('button', { name: 'Reingest team-finance' }));
    const report = await screen.findByLabelText('Reingest result for team-finance');
    expect(within(report).getByTestId('reingest-attestation').textContent).toBe(
      "Passed the attestation checks. 18 artifacts stored. Each met the layer's trust policy.",
    );
  });

  // The response carries no outcome for the versions a cycle stored, so a
  // cycle under warn that dropped nothing does not claim the checks passed.
  it('states a cycle under warn that dropped nothing without claiming it passed', async () => {
    stubRegistry([gitLayer('team-ops', { trust_mode: 'warn', trust_requirements: covering })], {
      body: { layer: 'team-ops', accepted: 0, idempotent: 1, rejected: [] },
    });
    renderPanel();
    await row('team-ops');
    fireEvent.click(screen.getByRole('button', { name: 'Reingest team-ops' }));
    const report = await screen.findByLabelText('Reingest result for team-ops');
    const attestation = within(report).getByTestId('reingest-attestation');
    expect(attestation.textContent).toBe(
      'No artifact was dropped for attestation. 1 artifact stored. Under warn a failed check stores the artifact ' +
        "as failed, and the layer's last check states the result of the layer step.",
    );
    expect(attestation.textContent).not.toContain('Passed');
  });
});

/** ruleFor returns the declaration block of the stylesheet rule whose
 * selector is exactly `selector`. jsdom resolves no custom property through
 * getComputedStyle, so the case reads the rule. */
function ruleFor(selector: string): CSSStyleDeclaration | null {
  for (const sheet of Array.from(document.styleSheets)) {
    for (const rule of Array.from(sheet.cssRules)) {
      if (rule instanceof CSSStyleRule && rule.selectorText.replace(/\s+/g, ' ') === selector) {
        return rule.style;
      }
    }
  }
  return null;
}

describe('the trust detail, other states', () => {
  // A check that passed is stated in the success tone, in the ink that holds
  // text contrast on the light grounds rather than the mark colour.
  it('states a passed last check in the success ink, with no next step', async () => {
    const checkedAt = new Date(Date.now() - 5 * 60 * 1000).toISOString();
    stubRegistry([
      gitLayer('team-finance', {
        trust_mode: 'require',
        trust_requirements: covering,
        attestation_status: 'ok',
        attestation_checked_at: checkedAt,
      }),
    ]);
    renderPanel();
    const check = within(await openDetail('team-finance')).getByTestId('trust-last-check');
    const passed = within(check).getByText('Passed');
    expect(passed.className).toBe('attest-ok');
    expect(check.textContent).toBe('Last checkPassed · 5m ago');
    expect(within(check).queryByTestId('trust-next-step')).toBeNull();
    expect(ruleFor('.attest-ok')?.getPropertyValue('color')).toBe('var(--ok-ink)');
    expect(ruleFor(':root, :root[data-theme="light"]')?.getPropertyValue('--ok-ink').trim()).toBe('#2f7a55');
  });

  // Spec: §7.3.1. No cycle writes the record under mode none, so a record
  // shown there is one an earlier mode left, and the detail says so in the
  // words `podium layer show` uses.
  it('states that no cycle updates the record while the mode is none', async () => {
    stubRegistry([
      gitLayer('org-defaults', {
        attestation_status: 'ingest.attestation_missing',
        attestation_details: { constraint: 'no_bundle' },
      }),
    ]);
    renderPanel();
    const check = within(await openDetail('org-defaults')).getByTestId('trust-last-check');
    expect(within(check).getByText('No cycle updates this record while the mode is none.')).toBeTruthy();
  });

  it('states the attested commit of a local layer as plain text, and its layer root', async () => {
    stubRegistry([
      {
        id: 'alice-local',
        source_type: 'local',
        local_path: '/srv/podium/alice',
        order: 10,
        organization: true,
        trust_mode: 'require',
        trust_requirements: covering,
        trust_layer_root: 'skills/finance',
        attestation_status: 'ok',
        attested_commit: commit,
      },
    ]);
    renderPanel();
    const detail = await openDetail('alice-local');
    const check = within(detail).getByTestId('trust-last-check');
    expect(within(check).queryByRole('link')).toBeNull();
    expect(within(check).getByTitle(commit).textContent).toBe('4be71c2');
    // A local layer's policy names the root its content was signed under.
    const policy = within(detail).getByTestId('trust-policy');
    const facts = Array.from(policy.querySelectorAll(':scope > .rail-facts > .rail-fact')).map(
      (fact) => fact.querySelector('dt')?.textContent,
    );
    expect(facts).toEqual(['mode', 'required types', 'layer root']);
    expect(policy.textContent).toContain('skills/finance');
  });

  it('states a policy that holds no requirement and a layer no cycle has checked', async () => {
    stubRegistry([gitLayer('org-defaults')]);
    renderPanel();
    const detail = await openDetail('org-defaults');
    const policy = within(detail).getByTestId('trust-policy');
    expect(within(policy).getByText('No requirement is set.')).toBeTruthy();
    expect(within(policy).queryAllByTestId('trust-requirement')).toHaveLength(0);
    // A git layer sets no layer root, so the fact is absent.
    expect(policy.textContent).not.toContain('layer root');
    expect(within(detail).getByText('No cycle has checked this layer.')).toBeTruthy();
  });

  // The disclosure is announced as one phrase that holds its visible text.
  it('names the disclosure by the mode and the failed check', async () => {
    stubRegistry([
      gitLayer('team-ops', {
        trust_mode: 'warn',
        trust_requirements: covering,
        attestation_status: 'ingest.attestation_stale',
      }),
      gitLayer('team-misc', { trust_mode: '' }),
    ]);
    renderPanel();
    expect(within(await trustCell('team-ops')).getByRole('button').getAttribute('aria-label')).toBe(
      'Trust of team-ops: mode warn, last check failed',
    );
    expect(within(await trustCell('team-misc')).getByRole('button').getAttribute('aria-label')).toBe(
      'Trust of team-misc: default mode',
    );
  });

  // Spec: §13.10. Only a github.com identity under the GitHub Actions issuer
  // drops its host, so an identity with the same layout on another host
  // never reads as the github.com one.
  it('keeps the host in the label of a workflow identity on another host', async () => {
    const spoof = 'https://evil.example/acme/ops-skills/.github/workflows/podium-attest.yml@refs/heads/main';
    stubRegistry([
      gitLayer('team-ops', {
        trust_mode: 'require',
        trust_requirements: [{ signers: [{ issuer, identity: spoof }, { issuer, identity: attestIdentity }] }],
      }),
    ]);
    renderPanel();
    const labels = within(await openDetail('team-ops'))
      .getAllByTestId('trust-signer-label')
      .map((label) => label.textContent);
    expect(labels).toEqual([
      'evil.example/acme/ops-skills · podium-attest.yml @ main',
      'acme/ops-skills · podium-attest.yml @ main',
    ]);
  });

  // A predicate type is drawn as its own bidirectional run, cut to the
  // display limit, with the whole type on its title.
  it('isolates and bounds a predicate type', async () => {
    const predicate = `https://acme.example/${'predicate/'.repeat(20)}v1`;
    stubRegistry([
      gitLayer('team-ops', {
        trust_mode: 'require',
        trust_requirements: [{ predicate_type: predicate, signers: covering[0].signers }],
      }),
    ]);
    renderPanel();
    const shown = within(await openDetail('team-ops')).getByTestId('trust-predicate');
    expect(shown.tagName).toBe('BDI');
    expect(shown.title).toBe(predicate);
    expect(shown.textContent).toBe(bounded(predicate));
    expect(Array.from(shown.textContent ?? '')).toHaveLength(96);
  });
});

describe('the reingest result, other states', () => {
  // ingest.attestation_root_stale clears once the registry refreshes its
  // trusted root, so its refusal offers the retry.
  it('offers a retry on a retryable attestation refusal', async () => {
    stubRegistry([gitLayer('team-finance', { trust_mode: 'require', trust_requirements: covering })], {
      status: 422,
      body: { code: 'ingest.attestation_root_stale', message: 'trusted root is stale', retryable: true },
    });
    renderPanel();
    await row('team-finance');
    fireEvent.click(screen.getByRole('button', { name: 'Reingest team-finance' }));
    const band = await screen.findByLabelText('Reingest refused');
    expect(within(band).getByTestId('attest-failure').children[0].textContent).toBe(
      "The registry's trusted root for the public-good instance is past its maximum age.",
    );
    expect(within(band).getByRole('button', { name: 'Try again' })).toBeTruthy();
  });
});
