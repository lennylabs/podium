// The layer panel's attestation surfaces: the Trust column, the trust detail
// a row opens, and the attestation part of a reingest result. Each case drives
// the panel through its own API calls against a stubbed registry and asserts
// what the page renders, because every value the surfaces state is what the
// §7.3.1 layer object or the reingest response carried.
//
// Spec: §13.10

import { cleanup, fireEvent, render, screen, within } from '@testing-library/react';
import { afterEach, describe, expect, it, vi } from 'vitest';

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
    const failure = within(check).getByTestId('attestation-failure');
    const [sentence, codeLine] = Array.from(failure.children) as HTMLElement[];
    expect(sentence.textContent).toBe('The newest signed state is older than the one already accepted.');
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
    expect(entries[0].querySelector('.trust-req-role')?.textContent).toBe('Covers the layer · SLSA provenance v1');
    expect(entries[1].querySelector('.trust-req-role')?.textContent).toBe(
      'Optional · https://acme.example/review/v1',
    );
    expect(entries[2].querySelector('.trust-req-role')?.textContent).toBe('Required · any predicate type');
    const signer = within(entries[0]).getByTestId('trust-signer');
    expect(signer.textContent).toBe('acme/ops-skills · podium-attest.yml @ main');
    // The full issuer and identity are on the line for a reader who needs them.
    expect(signer.title).toBe(`${issuer}\n${attestIdentity}`);
    // A binding that admits any ref is stated beside the signer it widens.
    expect(within(entries[1]).getByTestId('trust-signer').textContent).toBe(
      'acme/ops-skills · review.yml @ main (any ref)',
    );
    expect(within(entries[2]).getByTestId('trust-signer').textContent).toBe('scanner@acme.com');
    // Each entry is set off by a hairline rather than boxed.
    expect(policy.querySelector('.trust-reqs')).not.toBeNull();
  });

  it('states a long identity whole when it is not a workflow identity, and wraps it', async () => {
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
    expect(signers[0].textContent).toBe(identity);
    expect(signers[0].className).toContain('trust-signer');
    expect(window.getComputedStyle(signers[0]).overflowWrap).toBe('anywhere');
    expect(signers[1].textContent).toBe(
      `acme/${'very-long-repository-name-'.repeat(6)}x · podium-attest.yml @ release/2026-q4`,
    );
    expect(signers[1].title).toBe(`${issuer}\n${longRepo}`);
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
    const failure = within(band).getByTestId('attestation-failure');
    expect(failure.children[0].textContent).toBe('The attestation directory on the tracked ref holds no bundle.');
    expect(failure.children[1].textContent).toBe('ingest.attestation_missing · no_bundle');
    expect(within(failure).getByRole('link').getAttribute('href')).toContain('signing-and-attestation/troubleshooting');
    // The envelope does not say the condition clears, so no retry is offered.
    expect(within(band).queryByRole('button', { name: 'Try again' })).toBeNull();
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
            reason: 'no accepted bundle lists the artifact',
            details: { constraint: 'incomplete' },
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
      'Finished with attestation failures. 12 artifacts stored. Under warn, 1 was dropped.',
    );
    const items = Array.from(attestation.querySelectorAll('li')).map((li) => li.textContent);
    // A rejection for another rule is the counts' business, not this list's.
    expect(items).toEqual(['ops/hooks/rotate-keys: dropped, missing attestation ingest.attestation_missing']);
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
