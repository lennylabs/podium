// The artifact viewer's Attestations tab and the rail's short Authorship
// section. The cases drive the viewer through the UI's own API calls against a
// stubbed registry, as the Surfaces cases do, and assert what the tab and the
// rail state for each served outcome, what the copy controls take, how a
// bundle download is read, how the address names the tab, and that the
// delivery signature the same response carries is never drawn.
//
// Spec: §13.10, §7.2, §7.3.5

import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { App } from './App';
import { invalidateDomainReads } from './api';
import { artifactHref } from './route';
import type { SessionPosture } from './session';

import './index.css';

interface Stub {
  status?: number;
  body?: unknown;
}

interface Recorded {
  url: string;
  headers: Headers;
}

const requests: Recorded[] = [];

/** stubRegistry installs the registry the page reads. A path with no stub
 * answers 404, which is how the side reads this file does not exercise, such
 * as the usage and overlap reads, answer. A whole URL takes precedence over
 * its path, which is how a pinned load is told apart from the default one. */
function stubRegistry(stubs: Record<string, Stub>): void {
  vi.stubGlobal(
    'fetch',
    vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      requests.push({ url, headers: new Headers(init?.headers) });
      const stub = stubs[url] ??
        stubs[url.split('?')[0]] ?? { status: 404, body: { code: 'registry.not_found', message: 'no stub' } };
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

const digestA = `sha256:${'a1'.repeat(32)}`;
const digestB = `sha256:${'b2'.repeat(32)}`;
const packageDigest = `sha256:9f2c41e07b3a${'0'.repeat(48)}d18a`;
const githubIdentity = 'https://github.com/acme/finance-skills/.github/workflows/podium-attest.yml@refs/heads/main';
const githubIssuer = 'https://token.actions.githubusercontent.com';
const deliveryHash = `sha256:${'d'.repeat(64)}`;
const deliverySignature = 'registry-managed:v1:delivery-signature-bytes';

function daysAgo(days: number): string {
  return new Date(Date.now() - days * 86400000).toISOString();
}

/** payInvoice is a load_artifact answer with the given attestation members,
 * and a delivery hash and signature beside them, which the viewer must not
 * draw. */
function payInvoice(members: Record<string, unknown> = {}): Record<string, unknown> {
  return {
    id: 'finance/ap/pay-invoice',
    type: 'skill',
    version: '1.2.0',
    content_hash: `sha256:${'c'.repeat(64)}`,
    layer: 'team-finance',
    manifest_body: '# Pay invoice\n',
    frontmatter: '---\nname: pay-invoice\n---\n',
    delivery_hash: deliveryHash,
    delivery_signature: deliverySignature,
    ...members,
  };
}

function verifiedLink(digest = digestA, identity = githubIdentity, issuer = githubIssuer): Record<string, unknown> {
  return {
    digest,
    predicate_type: 'https://slsa.dev/provenance/v1',
    verdict: 'verified',
    signer: { instance: 'public-good', issuer, identity },
    attested_at: daysAgo(3),
  };
}

const verified = {
  attestation_outcome: { outcome: 'verified', evaluated_at: daysAgo(3) },
  attestations: [verifiedLink()],
  package_digest: packageDigest,
};

/** openViewer opens the artifact's Attestations tab and returns the tab. */
async function openViewer(artifact: Record<string, unknown>, extra: Record<string, Stub> = {}): Promise<HTMLElement> {
  stubRegistry({
    '/v1/ui/session': { body: posture },
    '/v1/load_artifact': { body: artifact },
    '/v1/dependents': { body: { edges: [] } },
    '/v1/layers': { body: { layers: [] } },
    ...extra,
  });
  window.location.hash = artifactHref(String(artifact.id), { tab: 'attestations' });
  render(<App />);
  return screen.findByTestId('attestations-tab');
}

/** openRail opens the artifact on its default tab and returns the rail's
 * Authorship section. */
async function openRail(artifact: Record<string, unknown>): Promise<HTMLElement> {
  stubRegistry({
    '/v1/ui/session': { body: posture },
    '/v1/load_artifact': { body: artifact },
    '/v1/dependents': { body: { edges: [] } },
    '/v1/layers': { body: { layers: [] } },
  });
  window.location.hash = artifactHref(String(artifact.id));
  render(<App />);
  const rail = await screen.findByLabelText('Artifact details');
  return within(rail).getByRole('region', { name: 'Authorship' });
}

/** clipboardWrites installs a clipboard and returns what it was handed. */
function clipboardWrites(): string[] {
  const written: string[] = [];
  Object.defineProperty(navigator, 'clipboard', {
    configurable: true,
    value: {
      writeText: (value: string) => {
        written.push(value);
        return Promise.resolve();
      },
    },
  });
  return written;
}

/** blobText reads a blob as text. jsdom's Blob carries no text method, so
 * the case reads it the way a page without one would. */
function blobText(blob: Blob): Promise<string> {
  return new Promise((resolve, reject) => {
    const reader = new FileReader();
    reader.onload = () => {
      resolve(String(reader.result));
    };
    reader.onerror = () => {
      reject(reader.error ?? new Error('unreadable blob'));
    };
    reader.readAsText(blob);
  });
}

beforeEach(() => {
  invalidateDomainReads();
  requests.length = 0;
  Element.prototype.scrollIntoView = () => undefined;
});

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  window.location.hash = '#/';
});

describe("the artifact viewer's Attestations tab", () => {
  it("states a verified outcome as the registry's claim beside the podium verify command", async () => {
    const section = await openViewer(payInvoice(verified));
    const badge = section.querySelector('.outcome-badge');
    expect(badge?.textContent).toBe('✓Verified by this registry at ingest');
    expect(badge?.getAttribute('data-outcome')).toBe('verified');
    expect(within(section).getByTestId('attest-evaluated').textContent).toBe(
      'Checked against the trust policy of team-finance 3d ago.',
    );
    const list = within(section).getByTestId('attest-list');
    const line = within(list).getByRole('listitem');
    expect(line.querySelector('.attest-predicate')?.textContent).toBe('Build provenanceverified');
    // The predicate keeps its URI one hover away where its name was shortened.
    expect(within(line).getByText('Build provenance').getAttribute('title')).toBe('https://slsa.dev/provenance/v1');
    const signer = line.querySelector('.attest-signer > summary');
    expect(signer?.textContent).toBe('acme/finance-skills · podium-attest.yml @ main');
    expect(signer?.getAttribute('title')).toBe(`${githubIssuer}\n${githubIdentity}`);
    expect(line.textContent).toContain('Signed 3d ago');
    // The full predicate type stands under the name on its own row.
    expect(line.textContent).toContain('typehttps://slsa.dev/provenance/v1');
    // The tab has the content column's width, so the digest is drawn whole.
    expect(within(section).getByTestId('attest-package').querySelector('bdi')?.textContent).toBe(packageDigest);
    expect(within(section).getByTestId('attest-command').textContent).toBe('podium verify finance/ap/pay-invoice');
    // No pin: podium verify refuses an ID that carries a version.
    expect(within(section).getByTestId('attest-verify').textContent).not.toContain('@');
  });

  it('leads a failure under warn with a sentence and puts the linked code under it', async () => {
    const section = await openViewer(
      payInvoice({
        attestation_outcome: {
          outcome: 'failed',
          evaluated_at: daysAgo(5),
          failure: {
            code: 'ingest.attestation_missing',
            scope: 'artifact',
            constraint: 'link_downgraded',
            requirement: 0,
          },
        },
        attestations: [
          { digest: digestB, predicate_type: 'https://slsa.dev/provenance/v1', verdict: 'unverified' },
        ],
        package_digest: packageDigest,
      }),
    );
    expect(section.querySelector('.outcome-badge')?.textContent).toBe('✕Attestation failed');
    const failure = within(section).getByTestId('attest-failure');
    const [sentence, codeLine] = [...failure.querySelectorAll('p')];
    expect(sentence.textContent).toBe(
      "A re-evaluation under the layer's trust policy, the trusted roots, or the tenant trust floor left a requirement without a verified attestation for this version.",
    );
    expect(codeLine.textContent).toBe('ingest.attestation_missing · link_downgraded · requirement 0');
    expect(within(codeLine).getByRole('link', { name: 'ingest.attestation_missing' }).getAttribute('href')).toBe(
      'https://lennylabs.github.io/podium/signing-and-attestation/troubleshooting#a-podium-artifact-show-outcome',
    );
    // An unverified link carries no signer. The tab still states when the
    // registry checked, and still offers the command.
    const line = within(within(section).getByTestId('attest-list')).getByRole('listitem');
    expect(line.querySelector('.attest-predicate')?.textContent).toBe('Build provenanceunverified');
    expect(line.querySelector('.attest-signer')).toBeNull();
    expect(within(section).getByTestId('attest-evaluated').textContent).toBe(
      'Checked against the trust policy of team-finance 5d ago.',
    );
    expect(within(section).getByTestId('attest-command').textContent).toBe('podium verify finance/ap/pay-invoice');
  });

  // The viewer and the layer panel state a failure through one component, so
  // the sentence takes the danger tone on both, and a failed outcome served
  // without its failure object reads as a failed check with no code line.
  it('states a failure the way the layer panel does, with or without a failure object', async () => {
    const withCode = await openViewer(
      payInvoice({
        attestation_outcome: {
          outcome: 'failed',
          failure: { code: 'ingest.attestation_stale', scope: 'layer', constraint: 'not_descendant' },
        },
      }),
    );
    const failure = within(withCode).getByTestId('attest-failure');
    const [sentence, codeLine] = [...failure.querySelectorAll('p')];
    expect(sentence.className).toBe('attest-fail');
    expect(sentence.textContent).toBe('The signed commit does not descend from the commit already accepted.');
    expect(codeLine.className).toBe('attest-code');
    expect(codeLine.textContent).toBe('ingest.attestation_stale · not_descendant');
    cleanup();
    const bare = await openViewer(payInvoice({ attestation_outcome: { outcome: 'failed' } }));
    const statement = within(bare).getByTestId('attest-failure');
    expect([...statement.querySelectorAll('p')].map((p) => p.textContent)).toEqual(['The attestation check failed.']);
  });

  it.each([
    ['absent', {}],
    ['not_evaluated', { attestation_outcome: { outcome: 'not_evaluated' } }],
  ])('shows an outcome that is %s as the grey Not checked badge and nothing else', async (_name, outcome) => {
    const section = await openViewer(
      payInvoice({
        ...outcome,
        // Under none a version can still hold unverified links and a package
        // digest, and neither is listed under "Not checked".
        attestations: [
          { digest: digestB, predicate_type: 'https://slsa.dev/provenance/v1', verdict: 'unverified' },
        ],
        package_digest: packageDigest,
      }),
    );
    const badge = section.querySelector('.outcome-badge');
    expect(badge?.textContent).toBe('–Not checked');
    expect(badge?.getAttribute('data-outcome')).toBe('not_evaluated');
    // The tab is present under this outcome and states nothing else.
    expect(section.textContent).toBe('–Not checked');
  });

  it('lists every linked attestation, with an unknown predicate type kept whole', async () => {
    const section = await openViewer(
      payInvoice({
        ...verified,
        attestations: [
          verifiedLink(digestA),
          {
            ...verifiedLink(digestB),
            predicate_type: 'https://acme.example/review/v1',
          },
        ],
      }),
    );
    const lines = within(within(section).getByTestId('attest-list')).getAllByRole('listitem');
    expect(lines.map((line) => line.querySelector('.attest-predicate')?.textContent)).toEqual([
      'Build provenanceverified',
      'https://acme.example/review/v1verified',
    ]);
    expect(within(section).getAllByRole('button', { name: /^Download bundle / })).toHaveLength(2);
  });

  it('shows an identity that is no workflow identity whole', async () => {
    const section = await openViewer(
      payInvoice({ ...verified, attestations: [verifiedLink(digestA, 'alice@acme.com')] }),
    );
    expect(section.querySelector('.attest-signer > summary')?.textContent).toBe('alice@acme.com');
  });

  it('bounds a long subgroup identity on the line and in the detail, and keeps it whole on the titles', async () => {
    const identity = `https://gitlab.com/acme/platform/${'nested-group/'.repeat(8)}skills//ci/attest.gitlab-ci.yml@refs/heads/release-candidate`;
    const section = await openViewer(
      payInvoice({ ...verified, attestations: [verifiedLink(digestA, identity, 'https://gitlab.com')] }),
    );
    const summary = section.querySelector<HTMLElement>('.attest-signer > summary');
    // Spec: §13.10 (Artifact viewer). The tab bounds every signer identity it
    // draws, and the whole identity stays on the line's title and in the copy
    // control.
    expect(Array.from(summary?.textContent ?? '')).toHaveLength(96);
    expect(summary?.getAttribute('title')).toBe(`https://gitlab.com\n${identity}`);
    // The detail bounds every value from the certificate, as the trust
    // detail and the trust floor page do, and keeps the whole identity on
    // the value's title; the copy control beside it copies it whole.
    const detail = within(section).getByTestId('attest-signer-detail');
    const value = [...detail.querySelectorAll('dd')].find((dd) => dd.querySelector('bdi')?.title === identity);
    expect(value).toBeDefined();
    expect(Array.from(value?.querySelector('bdi')?.textContent ?? '')).toHaveLength(96);
    expect(window.getComputedStyle(value as HTMLElement).overflowWrap).toBe('anywhere');
    expect(window.getComputedStyle(summary as HTMLElement).overflowWrap).toBe('anywhere');
  });

  it('names the host of a workflow on another host and isolates the identity', async () => {
    const identity = 'https://github.evil.example/acme/finance-skills/.github/workflows/podium-attest.yml@refs/heads/main';
    const section = await openViewer(payInvoice({ ...verified, attestations: [verifiedLink(digestA, identity)] }));
    const summary = section.querySelector('.attest-signer > summary');
    expect(summary?.textContent).toBe('github.evil.example/acme/finance-skills · podium-attest.yml @ main');
    // The label and every value from the certificate sit in bdi, so a
    // bidirectional control inside one reorders nothing around it.
    expect(summary?.firstElementChild?.tagName).toBe('BDI');
    const values = [...within(section).getByTestId('attest-signer-detail').querySelectorAll('dd')];
    expect(values.map((dd) => dd.firstElementChild?.tagName)).toEqual(['BDI', 'BDI', 'BDI']);
  });

  it('shows the GitHub layout under another issuer whole', async () => {
    const section = await openViewer(
      payInvoice({ ...verified, attestations: [verifiedLink(digestA, githubIdentity, 'https://evil.example')] }),
    );
    expect(section.querySelector('.attest-signer > summary')?.textContent).toBe(githubIdentity);
  });

  it('bounds and isolates a long predicate type, keeping it whole on the title', async () => {
    // The version at the end of a predicate type is what tells one revision
    // of a predicate from the next, so the cut takes the middle.
    const type = `https://acme.example/predicates/\u202E${'x'.repeat(200)}/review/v3`;
    const section = await openViewer(
      payInvoice({ ...verified, attestations: [{ ...verifiedLink(), predicate_type: type }] }),
    );
    const name = section.querySelector('.attest-predicate > bdi');
    expect(Array.from(name?.textContent ?? '')).toHaveLength(96);
    expect(name?.textContent?.startsWith('https://acme.example/predicates/')).toBe(true);
    expect(name?.textContent?.endsWith('/review/v3')).toBe(true);
    expect(name?.getAttribute('title')).toBe(type.replace('\u202E', '\\u202e'));
  });

  it('escapes control characters in the certificate values and the predicate type, text and titles', async () => {
    // Spec: §4.7.11 (Reported strings), §13.10. A bdi isolates a value from
    // its neighbours, but a U+202E inside the value still reorders the value
    // itself, so each control character is written as its escape, the way
    // the layer panel's trust detail and the trust floor page write it.
    const controls = ['\u202E', '\u2066', '\u0007', '\u2028', '\u200F'];
    const escapes = ['\\u202e', '\\u2066', '\\u0007', '\\u2028', '\\u200f'];
    const raw = controls.join('');
    const identity = `alice${raw}@acme.com`;
    const issuer = `https://issuer.acme.example/${raw}`;
    const instance = `public${raw}-good`;
    const type = `https://acme.example/review${raw}/v1`;
    const written = clipboardWrites();
    const section = await openViewer(
      payInvoice({
        ...verified,
        attestations: [
          {
            ...verifiedLink(digestA, identity, issuer),
            predicate_type: type,
            signer: { instance, issuer, identity },
          },
        ],
      }),
    );
    const titles = [...section.querySelectorAll('[title]')].map((el) => el.getAttribute('title') ?? '');
    for (const control of controls) {
      expect(section.textContent).not.toContain(control);
      for (const title of titles) {
        expect(title).not.toContain(control);
      }
    }
    const escaped = escapes.join('');
    const predicate = section.querySelector('.attest-predicate > bdi');
    expect(predicate?.textContent).toBe(`https://acme.example/review${escaped}/v1`);
    // The line shows the escaped type whole, so it carries no title.
    expect(predicate?.getAttribute('title')).toBeNull();
    const summary = section.querySelector('.attest-signer > summary');
    expect(summary?.textContent).toBe(`alice${escaped}@acme.com`);
    expect(summary?.getAttribute('title')).toBe(`https://issuer.acme.example/${escaped}\nalice${escaped}@acme.com`);
    const values = [...within(section).getByTestId('attest-signer-detail').querySelectorAll('dd > bdi')].map(
      (bdi) => bdi.textContent,
    );
    expect(values).toEqual([
      `public${escaped}-good`,
      `https://issuer.acme.example/${escaped}`,
      `alice${escaped}@acme.com`,
    ]);
    // The copy controls take the value as the certificate holds it, because a
    // consumer policy's signer rule matches it exactly.
    fireEvent.click(within(section).getByRole('button', { name: 'Copy signer identity' }));
    await waitFor(() => {
      expect(written).toEqual([identity]);
    });
  });

  it('bounds a long signer instance, issuer, and identity in the detail, whole and escaped on each title', async () => {
    const identity = `${'a'.repeat(150)}\u202E@acme.com`;
    const issuer = `https://issuer.acme.example/${'b'.repeat(150)}`;
    const instance = `inst-${'c'.repeat(150)}`;
    const section = await openViewer(
      payInvoice({ ...verified, attestations: [{ ...verifiedLink(), signer: { instance, issuer, identity } }] }),
    );
    const values = [...within(section).getByTestId('attest-signer-detail').querySelectorAll('dd > bdi')];
    expect(values.map((bdi) => Array.from(bdi.textContent ?? '').length)).toEqual([96, 96, 96]);
    expect(values.map((bdi) => bdi.getAttribute('title'))).toEqual([
      instance,
      issuer,
      identity.replace('\u202E', '\\u202e'),
    ]);
  });

  it('copies the package digest, the command, and the signer issuer and identity whole', async () => {
    const written = clipboardWrites();
    const section = await openViewer(payInvoice(verified));
    fireEvent.click(within(section).getByRole('button', { name: 'Copy Package digest' }));
    fireEvent.click(within(section).getByRole('button', { name: 'Copy podium verify command' }));
    fireEvent.click(within(section).getByRole('button', { name: 'Copy signer issuer' }));
    fireEvent.click(within(section).getByRole('button', { name: 'Copy signer identity' }));
    await waitFor(() => {
      expect(written).toEqual([
        packageDigest,
        'podium verify finance/ap/pay-invoice',
        githubIssuer,
        githubIdentity,
      ]);
    });
  });

  it('downloads a bundle through the bundle read as the reader and saves its decoded bytes', async () => {
    const bundle = '{"mediaType":"application/vnd.dev.sigstore.bundle.v0.3+json"}';
    const saved: Blob[] = [];
    const names: string[] = [];
    // jsdom implements no object URLs, so the pair is installed for the case
    // and records the blob the page hands over.
    Object.defineProperty(URL, 'createObjectURL', {
      configurable: true,
      value: (blob: Blob) => {
        saved.push(blob);
        return 'blob:bundle';
      },
    });
    Object.defineProperty(URL, 'revokeObjectURL', { configurable: true, value: () => undefined });
    vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(function record(this: HTMLAnchorElement) {
      names.push(this.download);
    });
    const section = await openViewer(payInvoice(verified), {
      [`/v1/attestations/${encodeURIComponent(digestA)}`]: { body: { bundle: btoa(bundle) } },
    });
    fireEvent.click(within(section).getByRole('button', { name: `Download bundle ${digestA}` }));
    await waitFor(() => {
      expect(names).toEqual([`sha256-${'a1'.repeat(32)}.sigstore.json`]);
    });
    const read = requests.filter((r) => r.url.startsWith('/v1/attestations/'));
    expect(read.map((r) => r.url)).toEqual([`/v1/attestations/${encodeURIComponent(digestA)}`]);
    // The read is the page's own request: it carries the web client header
    // every other read carries and no credential of its own.
    expect(read[0].headers.get('X-Podium-Client')).toBe('name=web');
    expect(read[0].headers.get('Authorization')).toBeNull();
    expect(saved[0].type).toBe('application/json');
    expect(await blobText(saved[0])).toBe(bundle);
  });

  it('reports a refused download on the line by its code', async () => {
    const section = await openViewer(payInvoice(verified), {
      [`/v1/attestations/${encodeURIComponent(digestA)}`]: {
        status: 404,
        body: { code: 'registry.not_found', message: 'not found' },
      },
    });
    fireEvent.click(within(section).getByRole('button', { name: `Download bundle ${digestA}` }));
    expect((await within(section).findByRole('alert')).textContent).toBe(' Not downloaded: registry.not_found');
  });

  it('never draws the delivery hash or the delivery signature', async () => {
    await openViewer(payInvoice(verified));
    const page = document.body.textContent ?? '';
    expect(page).not.toContain(deliverySignature);
    expect(page).not.toContain(deliveryHash);
    expect(page).not.toContain('d'.repeat(16));
    const attributes = [...document.body.querySelectorAll('*')].flatMap((element) =>
      [...element.attributes].map((attribute) => attribute.value),
    );
    expect(attributes.some((value) => value.includes(deliverySignature) || value.includes('d'.repeat(16)))).toBe(
      false,
    );
  });

  it('says the command checks the latest version beside an older one, and keeps the tab on a version move', async () => {
    stubRegistry({
      '/v1/ui/session': { body: posture },
      '/v1/load_artifact?id=finance%2Fap%2Fpay-invoice&version=1.1.0': {
        body: payInvoice({ ...verified, version: '1.1.0' }),
      },
      '/v1/load_artifact': { body: payInvoice(verified) },
      '/v1/dependents': { body: { edges: [] } },
    });
    window.location.hash = artifactHref('finance/ap/pay-invoice', { version: '1.1.0', tab: 'attestations' });
    render(<App />);
    const section = await screen.findByTestId('attestations-tab');
    await waitFor(() => {
      expect(within(section).getByTestId('attest-verify').textContent).toContain(
        'The command checks the latest version, v1.2.0.',
      );
    });
    // Spec: §13.10 (Artifact viewer). A move to another version keeps the
    // open tab.
    fireEvent.click(await screen.findByRole('button', { name: 'Go to v1.2.0' }));
    await waitFor(() => {
      expect(window.location.hash).toBe(artifactHref('finance/ap/pay-invoice', { tab: 'attestations' }));
    });
    expect(await screen.findByTestId('attestations-tab')).toBeTruthy();
    expect(screen.getByRole('tab', { name: 'Attestations' }).getAttribute('aria-selected')).toBe('true');
  });
});

describe('the Attestations tab after the redesign', () => {
  const keyID = `sha256:${'f1'.repeat(32)}`;
  const keyLink = (digest = digestA, identity = keyID): Record<string, unknown> => ({
    ...verifiedLink(digest),
    predicate_type: 'https://lennylabs.github.io/podium/attestation/subjects/v1',
    signer: { instance: '', issuer: '', identity },
  });

  // Spec: §13.10 (Artifact viewer). The tab stands beside the viewer's other
  // tabs under every outcome, and the address names it.
  it.each([
    ['verified', verified],
    ['failed', { attestation_outcome: { outcome: 'failed' } }],
    ['not checked', {}],
  ])('stands as a tab under a %s outcome', async (_name, members) => {
    await openRail(payInvoice(members));
    const tab = screen.getByRole('tab', { name: 'Attestations' });
    expect(screen.getAllByRole('tab').at(-1)).toBe(tab);
    fireEvent.click(tab);
    await screen.findByTestId('attestations-tab');
    // Opening a tab rewrites the address of the entry the page stands on, and
    // an unpinned address stays unpinned.
    expect(window.location.hash).toBe('#/artifact/finance%2Fap%2Fpay-invoice?tab=attestations');
  });

  it('carries the tab beside a pin where the address has one', async () => {
    stubRegistry({
      '/v1/ui/session': { body: posture },
      '/v1/load_artifact': { body: payInvoice({ ...verified, version: '1.1.0' }) },
      '/v1/dependents': { body: { edges: [] } },
    });
    window.location.hash = artifactHref('finance/ap/pay-invoice', { version: '1.1.0' });
    render(<App />);
    fireEvent.click(await screen.findByRole('tab', { name: 'Attestations' }));
    expect(window.location.hash).toBe('#/artifact/finance%2Fap%2Fpay-invoice@1.1.0?tab=attestations');
    fireEvent.click(screen.getByRole('tab', { name: 'Rendered' }));
    expect(window.location.hash).toBe('#/artifact/finance%2Fap%2Fpay-invoice@1.1.0');
  });

  // A tab is a view of the page, so opening one replaces the history entry
  // rather than adding one: Back leaves the page in one step.
  it('replaces the history entry when a tab opens', async () => {
    await openRail(payInvoice(verified));
    const push = vi.spyOn(window.history, 'pushState');
    const replace = vi.spyOn(window.history, 'replaceState');
    const length = window.history.length;
    fireEvent.click(screen.getByRole('tab', { name: 'Attestations' }));
    await screen.findByTestId('attestations-tab');
    fireEvent.click(screen.getByRole('tab', { name: 'Frontmatter' }));
    fireEvent.click(screen.getByRole('tab', { name: 'Attestations' }));
    expect(push).not.toHaveBeenCalled();
    expect(replace).toHaveBeenCalled();
    expect(window.history.length).toBe(length);
    expect(window.location.hash).toBe('#/artifact/finance%2Fap%2Fpay-invoice?tab=attestations');
  });

  // The route key leaves the tab out, so opening a tab is not entering a
  // surface: the shell announces nothing and moves no focus, and the focus
  // stays on the tab the reader pressed.
  it('keeps the focus on the tab that opened, and announces no surface', async () => {
    await openRail(payInvoice(verified));
    const announcement = screen.getByTestId('route-announcement');
    const before = announcement.textContent;
    const tab = screen.getByRole('tab', { name: 'Attestations' });
    tab.focus();
    fireEvent.click(tab);
    await screen.findByTestId('attestations-tab');
    await new Promise((resolve) => setTimeout(resolve, 50));
    expect(document.activeElement).toBe(screen.getByRole('tab', { name: 'Attestations' }));
    // The arrow keys move the focus with the selection, and the address
    // follows without taking the focus away.
    fireEvent.keyDown(screen.getByRole('tablist'), { key: 'ArrowLeft' });
    await new Promise((resolve) => setTimeout(resolve, 50));
    expect(document.activeElement).toBe(screen.getByRole('tab', { name: 'Similarity' }));
    expect(window.location.hash).toBe('#/artifact/finance%2Fap%2Fpay-invoice?tab=similarity');
    expect(announcement.textContent).toBe(before);
  });

  // An address that names a tab the page cannot show is rewritten, on the
  // same history entry, to the tab on screen.
  it.each([
    ['an unknown name', '?tab=bogus'],
    ['a name in another case', '?tab=Attestations'],
    ['a name with more after it', '?tab=attestations&x=1'],
    ['a tab this artifact does not carry', '?tab=resources'],
  ])('rewrites an address that names %s to the Rendered tab', async (_name, suffix) => {
    stubRegistry({
      '/v1/ui/session': { body: posture },
      '/v1/load_artifact': { body: payInvoice(verified) },
      '/v1/dependents': { body: { edges: [] } },
    });
    window.location.hash = `#/artifact/finance%2Fap%2Fpay-invoice${suffix}`;
    const length = window.history.length;
    render(<App />);
    await screen.findByLabelText('Artifact details');
    await waitFor(() => {
      expect(window.location.hash).toBe('#/artifact/finance%2Fap%2Fpay-invoice');
    });
    expect(window.history.length).toBe(length);
    expect(screen.getByRole('tab', { name: 'Rendered' }).getAttribute('aria-selected')).toBe('true');
  });

  it('keeps a version pin when it rewrites an unknown tab', async () => {
    stubRegistry({
      '/v1/ui/session': { body: posture },
      '/v1/load_artifact': { body: payInvoice({ ...verified, version: '1.1.0' }) },
      '/v1/dependents': { body: { edges: [] } },
    });
    window.location.hash = '#/artifact/finance%2Fap%2Fpay-invoice@1.1.0?tab=bogus';
    render(<App />);
    await screen.findByLabelText('Artifact details');
    await waitFor(() => {
      expect(window.location.hash).toBe('#/artifact/finance%2Fap%2Fpay-invoice@1.1.0');
    });
  });

  // At a phone's width the five tabs are wider than the column, so the strip
  // scrolls inside itself, and a tab the address opens is scrolled into view
  // rather than left past the strip's edge.
  it('scrolls the strip to the tab the address opens', async () => {
    const geometry: [string, (el: HTMLElement) => number][] = [
      ['offsetLeft', (el) => (el.getAttribute('role') === 'tab' ? [...(el.parentElement?.children ?? [])].indexOf(el) * 110 : 0)],
      ['offsetWidth', (el) => (el.getAttribute('role') === 'tab' ? 100 : 0)],
      ['clientWidth', (el) => (el.getAttribute('role') === 'tablist' ? 315 : 0)],
    ];
    const saved = geometry.map(([name]) => [name, Object.getOwnPropertyDescriptor(HTMLElement.prototype, name)] as const);
    for (const [name, value] of geometry) {
      Object.defineProperty(HTMLElement.prototype, name, {
        configurable: true,
        get(this: HTMLElement) {
          return value(this);
        },
      });
    }
    try {
      await openViewer(payInvoice(verified), {
        '/v1/load_artifact?id=finance%2Fap%2Fmatch-po': {
          body: payInvoice({ ...verified, id: 'finance/ap/match-po' }),
        },
      });
      const strip = screen.getByRole('tablist');
      // The artifact carries no authored source, so the Attestations tab is
      // the fourth: it spans 330 to 430 in a strip 315 wide, and the strip
      // scrolls by 115 to show its right edge.
      expect(screen.getAllByRole('tab')).toHaveLength(4);
      expect(strip.scrollLeft).toBe(115);
      fireEvent.click(screen.getByRole('tab', { name: 'Rendered' }));
      expect(strip.scrollLeft).toBe(0);
      // A move to another artifact with the same tab open scrolls the strip
      // to that tab again, after the reader scrolled it back by hand.
      fireEvent.click(screen.getByRole('tab', { name: 'Attestations' }));
      expect(strip.scrollLeft).toBe(115);
      strip.scrollLeft = 0;
      window.location.hash = artifactHref('finance/ap/match-po', { tab: 'attestations' });
      await waitFor(() => {
        expect(screen.getByRole('heading', { level: 1 }).textContent).toBe('match-po');
      });
      await waitFor(() => {
        expect(screen.getByRole('tablist').scrollLeft).toBe(115);
      });
    } finally {
      for (const [name, descriptor] of saved) {
        if (descriptor !== undefined) {
          Object.defineProperty(HTMLElement.prototype, name, descriptor);
        }
      }
    }
  });

  // A key signer names no issuer, so the tab draws it by its whole identity
  // in a "signing key" row with a copy control, and no disclosure.
  it('draws a key signer as a signing key row with the whole identifier', async () => {
    const written = clipboardWrites();
    const section = await openViewer(payInvoice({ ...verified, attestations: [keyLink()] }));
    const row = within(section).getByTestId('attest-signer-key');
    expect(row.querySelector('dt')?.textContent).toBe('signing key');
    expect(row.querySelector('dd bdi')?.textContent).toBe(keyID);
    expect(section.querySelector('details')).toBeNull();
    expect((section.textContent ?? '').split(keyID).length - 1).toBe(1);
    fireEvent.click(within(row).getByRole('button', { name: 'Copy signing key' }));
    await waitFor(() => {
      expect(written).toEqual([keyID]);
    });
  });

  it('labels the command Client-side verification, with no explanatory sentence, and copies it', async () => {
    const section = await openViewer(payInvoice(verified));
    const block = within(section).getByTestId('attest-verify');
    expect(within(block).getByRole('heading', { name: 'Client-side verification' })).toBeTruthy();
    expect(block.textContent).not.toContain('consumer trust policy');
    expect(block.textContent).not.toContain('Check it yourself');
    const command = within(block).getByTestId('attest-command');
    // The ID wraps after a slash rather than inside a word.
    expect(command.querySelectorAll('wbr')).toHaveLength(2);
    // The copy control stands in the command's box, beside the command.
    const box = command.parentElement as HTMLElement;
    expect(box.className).toBe('attest-command');
    expect(within(box).getByRole('button', { name: 'Copy podium verify command' })).toBeTruthy();
    expect(block.textContent).toContain('The command checks the latest version, v1.2.0.');
  });

  it('shows no package digest under an unchecked outcome', async () => {
    const section = await openViewer(payInvoice({ package_digest: packageDigest }));
    expect(within(section).queryByTestId('attest-package')).toBeNull();
    expect(section.textContent).not.toContain(packageDigest);
  });
});

describe("the rail's short Authorship section", () => {
  const keyID = `sha256:f10b32d0${'2'.repeat(52)}fe907707`;
  const keySigner = (identity = keyID) => ({ instance: '', issuer: '', identity });

  // Spec: §13.10 (Artifact viewer). Under a verified outcome the rail names
  // the signer of the first verified element as the tab shows it, and the
  // number of other distinct signers, and links to the tab.
  it('names the first verified signer, the time of the check, and links to the tab', async () => {
    const section = await openRail(
      payInvoice({ ...verified, attestations: [{ ...verifiedLink(), signer: keySigner() }] }),
    );
    const badge = section.querySelector('.outcome-badge');
    expect(badge?.textContent).toBe('✓Verified at ingest');
    const signer = within(section).getByTestId('rail-signer');
    // The identifier is drawn through the rail's digest elision: whole in
    // the document, with its lead and tail drawn and the marker of the cut
    // hidden from assistive technology.
    expect(signer.textContent).toBe(`${keyID.slice(0, -4)}…${keyID.slice(-4)}`);
    expect(signer.querySelector('.rail-hash-ellipsis')?.getAttribute('aria-hidden')).toBe('true');
    expect(signer.querySelector('.rail-hash-lead')?.textContent).toBe('sha256:f10b');
    expect(signer.querySelector('.rail-hash-tail')?.textContent).toBe('7707');
    expect(signer.querySelector('[title]')?.getAttribute('title')).toBe(keyID);
    expect(section.textContent).toContain('checked3d ago');
    const link = within(section).getByRole('link', { name: 'Authorship details →' });
    expect(link.getAttribute('href')).toBe('#/artifact/finance%2Fap%2Fpay-invoice?tab=attestations');
    // The rail draws no attestation list, digest, or command of its own.
    expect(within(section).queryByTestId('attest-list')).toBeNull();
    expect(within(section).queryByTestId('attest-verify')).toBeNull();
    expect(section.textContent).not.toContain('Download bundle');
  });

  it('names a certificate signer by its line, bounded and isolated', async () => {
    const section = await openRail(payInvoice(verified));
    const line = within(section).getByTestId('rail-signer').querySelector('.rail-signer-line');
    expect(line?.textContent).toBe('acme/finance-skills · podium-attest.yml @ main');
    expect(line?.firstElementChild?.tagName).toBe('BDI');
    expect(line?.getAttribute('title')).toBe(`${githubIssuer}\n${githubIdentity}`);
    cleanup();
    const long = `${'a'.repeat(150)}@acme.com`;
    const bounded = await openRail(
      payInvoice({ ...verified, attestations: [verifiedLink(digestA, long, 'https://issuer.acme.example')] }),
    );
    const drawn = within(bounded).getByTestId('rail-signer').querySelector('bdi');
    expect(Array.from(drawn?.textContent ?? '')).toHaveLength(96);
  });

  // Other signers are counted as distinct signers, compared by instance,
  // issuer, and identity, and the count is stated only where it is above
  // zero.
  it('counts the other distinct verified signers', async () => {
    const section = await openRail(
      payInvoice({
        ...verified,
        attestations: [
          { ...verifiedLink(digestA), signer: keySigner() },
          { ...verifiedLink(digestB), signer: keySigner() },
          { ...verifiedLink(`sha256:${'c3'.repeat(32)}`), signer: keySigner(`sha256:${'9'.repeat(64)}`) },
          verifiedLink(`sha256:${'d4'.repeat(32)}`),
          { ...verifiedLink(`sha256:${'e5'.repeat(32)}`), verdict: 'unverified', signer: keySigner('x') },
        ],
      }),
    );
    const drawn = (el: HTMLElement) => (el.textContent ?? '').replace('…', '');
    expect(drawn(within(section).getByTestId('rail-signer'))).toBe(`${keyID} and 2 more`);
    cleanup();
    const one = await openRail(
      payInvoice({
        ...verified,
        attestations: [
          { ...verifiedLink(digestA), signer: keySigner() },
          { ...verifiedLink(digestB), signer: keySigner() },
        ],
      }),
    );
    expect(drawn(within(one).getByTestId('rail-signer'))).toBe(keyID);
  });

  // Spec: §13.10 (Artifact viewer). Signers are compared by instance,
  // issuer, and identity, so two signers that share an identity under
  // another issuer, or another instance, are two signers.
  it('counts signers that share an identity under another issuer or instance as other signers', async () => {
    const identity = 'release@acme.com';
    const section = await openRail(
      payInvoice({
        ...verified,
        attestations: [
          { ...verifiedLink(digestA), signer: { instance: 'public-good', issuer: 'https://accounts.acme.com', identity } },
          {
            ...verifiedLink(digestB),
            signer: { instance: 'public-good', issuer: 'https://login.acme.example', identity },
          },
          {
            ...verifiedLink(`sha256:${'c3'.repeat(32)}`),
            signer: { instance: 'acme-private', issuer: 'https://accounts.acme.com', identity },
          },
          {
            ...verifiedLink(`sha256:${'d4'.repeat(32)}`),
            signer: { instance: 'public-good', issuer: 'https://accounts.acme.com', identity },
          },
        ],
      }),
    );
    expect(within(section).getByTestId('rail-signer').textContent).toBe(`${identity} and 2 more`);
  });

  it('names no signer where no element is verified', async () => {
    const section = await openRail(
      payInvoice({
        ...verified,
        attestations: [{ digest: digestA, predicate_type: 'https://slsa.dev/provenance/v1', verdict: 'unverified' }],
      }),
    );
    expect(within(section).queryByTestId('rail-signer')).toBeNull();
    expect(section.textContent).toContain('checked3d ago');
  });

  // Spec: §13.10 (Artifact viewer). Under a failed outcome the rail states
  // the failure's sentence, whether or not a verified element exists.
  it('states the failure sentence under a failed outcome', async () => {
    const section = await openRail(
      payInvoice({
        attestation_outcome: {
          outcome: 'failed',
          failure: { code: 'ingest.attestation_policy_invalid', scope: 'layer', constraint: 'missing_required_type' },
        },
        attestations: [verifiedLink()],
      }),
    );
    expect(section.querySelector('.outcome-badge')?.textContent).toBe('✕Attestation failed');
    expect(within(section).getByTestId('rail-failure').textContent).not.toBe('');
    expect(within(section).queryByTestId('rail-signer')).toBeNull();
    expect(within(section).getByRole('link', { name: 'Authorship details →' })).toBeTruthy();
  });

  it('states Not checked and carries no link under an unchecked outcome', async () => {
    const section = await openRail(payInvoice({ attestations: [verifiedLink()], package_digest: packageDigest }));
    expect(section.textContent).toBe('Authorship–Not checked');
    expect(within(section).queryByRole('link')).toBeNull();
  });
});
