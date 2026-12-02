// The attestation marks and the wording they share: the outcome badge in its
// full and short forms, the signer line read from a certificate identity, the
// predicate name, and the failure sentence. The viewer's wiring of them is
// driven through the registry in authorship.test.tsx.
//
// Spec: §13.10, §7.2

import { cleanup, render } from '@testing-library/react';
import { afterEach, describe, expect, it } from 'vitest';

import { bundleFileName, failureSentence, predicateName, signerLabel, workflowSigner } from './attestation';
import { OutcomeBadge, outcomeName } from './components/AttestationMarks';

import './index.css';

afterEach(() => {
  cleanup();
});

describe('the outcome badge', () => {
  it.each([
    ['verified', false, '✓Verified by this registry at ingest'],
    ['failed', false, '✕Attestation failed'],
    ['not_evaluated', false, '–Not checked'],
    ['verified', true, 'Verified at ingest'],
    ['failed', true, 'Failed'],
  ] as const)('draws %s (short: %s) as %s', (outcome, short, text) => {
    const { container } = render(<OutcomeBadge outcome={outcome} short={short} />);
    const badge = container.querySelector('.outcome-badge');
    expect(badge?.textContent).toBe(text);
    expect(badge?.classList.contains('outcome-badge-short')).toBe(short);
    // The glyph is decoration; the words are what is read out.
    expect(badge?.querySelector('[aria-hidden="true"]') !== null).toBe(!short);
  });

  it('reads an absent or unknown outcome as not checked, never as verified', () => {
    expect(outcomeName(undefined)).toBe('not_evaluated');
    expect(outcomeName('not_evaluated')).toBe('not_evaluated');
    expect(outcomeName('VERIFIED')).toBe('not_evaluated');
    expect(outcomeName('verified')).toBe('verified');
    expect(outcomeName('failed')).toBe('failed');
  });
});

describe('the signer line', () => {
  it.each([
    [
      'https://github.com/acme/finance-skills/.github/workflows/podium-attest.yml@refs/heads/main',
      'acme/finance-skills · podium-attest.yml @ main',
    ],
    ['https://github.com/acme/ops/.github/workflows/release.yml@refs/tags/v1.4.0', 'acme/ops · release.yml @ v1.4.0'],
    [
      'https://github.com/acme/ops/.github/workflows/release.yml@refs/pull/7/merge',
      'acme/ops · release.yml @ refs/pull/7/merge',
    ],
    [
      'https://ghe.acme.com/acme/ops/.github/workflows/release.yml@refs/heads/main',
      'acme/ops · release.yml @ main',
    ],
    [
      'https://gitlab.com/acme/platform/skills//.gitlab-ci.yml@refs/heads/main',
      'acme/platform/skills · .gitlab-ci.yml @ main',
    ],
  ])('reads %s as %s', (identity, label) => {
    expect(signerLabel(identity)).toBe(label);
  });

  it.each([
    'alice@acme.com',
    `sha256:${'e'.repeat(64)}`,
    'https://acme.example/signers/build',
    'https://github.com/acme/ops/.github/workflows/release.yml',
  ])('shows %s whole', (identity) => {
    expect(workflowSigner(identity)).toBeNull();
    expect(signerLabel(identity)).toBe(identity);
  });
});

describe('the predicate name', () => {
  it.each([
    ['https://slsa.dev/provenance/v1', 'Build provenance'],
    ['https://slsa.dev/provenance/v0.2', 'Build provenance'],
    ['https://acme.example/review/v1', 'https://acme.example/review/v1'],
    ['https://slsa.dev/verification_summary/v1', 'https://slsa.dev/verification_summary/v1'],
  ])('names %s as %s', (type, name) => {
    expect(predicateName(type)).toBe(name);
  });
});

describe('the failure sentence', () => {
  it('states a code and constraint, a code alone, and an unknown code', () => {
    expect(failureSentence({ code: 'ingest.attestation_stale', scope: 'layer', constraint: 'mark' })).toBe(
      'The newest bundle is older than the one the registry last accepted.',
    );
    expect(failureSentence({ code: 'ingest.attestation_missing', scope: 'artifact', requirement: 1 })).toBe(
      'No accepted bundle of a required attestation lists this artifact.',
    );
    expect(
      failureSentence({ code: 'ingest.attestation_policy_invalid', scope: 'layer', constraint: 'below_floor' }),
    ).toBe("The layer's trust policy is invalid, so the registry serves this version as failed.");
    expect(failureSentence({ code: 'ingest.attestation_future', scope: 'layer' })).toBe(
      'The registry did not accept the attestations of this version.',
    );
    expect(failureSentence(undefined)).toBe('The registry did not accept the attestations of this version.');
  });
});

describe('the bundle file name', () => {
  it('names the file by the digest without its colon', () => {
    expect(bundleFileName(`sha256:${'a'.repeat(64)}`)).toBe(`sha256-${'a'.repeat(64)}.sigstore.json`);
  });
});
