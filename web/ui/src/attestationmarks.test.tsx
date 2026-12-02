// The attestation marks and the wording they share: the outcome badge in its
// full and short forms, the signer line read from a certificate identity, the
// predicate name, and the failure sentence. The viewer's wiring of them is
// driven through the registry in authorship.test.tsx.
//
// Spec: §13.10, §7.2

import { cleanup, render } from '@testing-library/react';
import { afterEach, describe, expect, it } from 'vitest';

import {
  bounded,
  bundleFileName,
  displayLimit,
  escapeControls,
  failureSentence,
  predicateName,
  signerLabel,
  workflowSigner,
} from './attestation';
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

// The issuers of the two forges whose workflow layout the signer line reads.
const github = 'https://token.actions.githubusercontent.com';
const gitlab = 'https://gitlab.com';

describe('the signer line', () => {
  it.each([
    [
      github,
      'https://github.com/acme/finance-skills/.github/workflows/podium-attest.yml@refs/heads/main',
      'acme/finance-skills · podium-attest.yml @ main',
    ],
    [github, 'https://github.com/acme/ops/.github/workflows/release.yml@refs/tags/v1.4.0', 'acme/ops · release.yml @ v1.4.0'],
    [
      github,
      'https://github.com/acme/ops/.github/workflows/release.yml@refs/pull/7/merge',
      'acme/ops · release.yml @ refs/pull/7/merge',
    ],
    [
      gitlab,
      'https://gitlab.com/acme/platform/skills//.gitlab-ci.yml@refs/heads/main',
      'acme/platform/skills · .gitlab-ci.yml @ main',
    ],
  ])('reads a %s identity %s as %s', (issuer, identity, label) => {
    expect(signerLabel({ issuer, identity })).toBe(label);
  });

  // Each identity the review crafted against the first parser. Every one of
  // them read as acme/finance-skills · podium-attest.yml @ main.
  it.each([
    // Another forge's layout under the GitHub issuer is no GitHub workflow.
    [github, 'https://gitlab.com/acme/finance-skills//podium-attest.yml@refs/heads/main'],
    // Any URI with a double slash under an issuer that is no forge's.
    ['https://evil.example', 'https://evil.example/acme/finance-skills//podium-attest.yml@main'],
    // The GitHub layout under another issuer.
    ['https://evil.example', 'https://github.com/acme/finance-skills/.github/workflows/podium-attest.yml@refs/heads/main'],
    // Userinfo before the host.
    [github, 'https://user@github.com/acme/finance-skills/.github/workflows/podium-attest.yml@refs/heads/main'],
    // An extra @ inside the ref.
    [github, 'https://github.com/acme/finance-skills/.github/workflows/podium-attest.yml@refs/heads/main@evil'],
    // A dot-dot segment, percent-encoding, a Cyrillic look-alike, and a
    // right-to-left override.
    [github, 'https://github.com/acme/../finance-skills/.github/workflows/podium-attest.yml@refs/heads/main'],
    [github, 'https://github.com/acme%2Ffinance-skills/x/.github/workflows/podium-attest.yml@refs/heads/main'],
    [github, 'https://github.com/аcme/finance-skills/.github/workflows/podium-attest.yml@refs/heads/main'],
    [github, 'https://github.com/acme/finance-skills/.github/workflows/podium‮attest.yml@refs/heads/main'],
    // A GitLab identity whose project path holds a double slash of its own.
    [gitlab, 'https://gitlab.com/acme//finance-skills//podium-attest.yml@refs/heads/main'],
    // A GitHub Enterprise issuer is no listed issuer.
    [
      'https://token.actions.ghe.acme.com',
      'https://ghe.acme.com/acme/finance-skills/.github/workflows/podium-attest.yml@refs/heads/main',
    ],
    // Neither form of signer is a workflow.
    ['https://accounts.google.com', 'alice@acme.com'],
    ['', `sha256:${'e'.repeat(64)}`],
    [github, 'https://github.com/acme/ops/.github/workflows/release.yml'],
  ])('shows a %s identity %s whole', (issuer, identity) => {
    expect(workflowSigner({ issuer, identity })).toBeNull();
    // The label writes a control character as an escape, so the identity
    // with the right-to-left override reads with `\u202e` in its place.
    expect(signerLabel({ issuer, identity })).toBe(escapeControls(identity));
  });

  it('puts the host in front of a workflow on a host that is not the forge’s own', () => {
    expect(
      signerLabel({
        issuer: github,
        identity: 'https://github.evil.example/acme/finance-skills/.github/workflows/podium-attest.yml@refs/heads/main',
      }),
    ).toBe('github.evil.example/acme/finance-skills · podium-attest.yml @ main');
    expect(
      signerLabel({ issuer: gitlab, identity: 'https://gitlab.evil.example/acme/skills//.gitlab-ci.yml@refs/heads/main' }),
    ).toBe('gitlab.evil.example/acme/skills · .gitlab-ci.yml @ main');
  });

  it('bounds a long identity in its middle, keeping both ends', () => {
    const identity = `https://acme.example/${'a'.repeat(300)}/signer@refs/heads/main`;
    const label = signerLabel({ issuer: '', identity });
    expect(Array.from(label)).toHaveLength(displayLimit);
    const [head, tail] = label.split('…');
    expect(identity.startsWith(head)).toBe(true);
    expect(identity.endsWith(tail)).toBe(true);
    expect(label.endsWith('/signer@refs/heads/main')).toBe(true);
    expect(bounded('short')).toBe('short');
  });

  // The workflow and the ref tell a release from an unreviewed branch, so a
  // label over the limit is cut inside the repository part alone.
  it('cuts a long repository and keeps the workflow and the ref whole', () => {
    const repository = `acme/${'r'.repeat(70)}`;
    const label = signerLabel({
      issuer: github,
      identity: `https://github.com/${repository}/.github/workflows/podium-attest.yml@refs/heads/feature-unreviewed`,
    });
    expect(Array.from(label)).toHaveLength(displayLimit);
    expect(label.endsWith(' · podium-attest.yml @ feature-unreviewed')).toBe(true);
    const [head, tail] = label.split(' · ')[0].split('…');
    expect(repository.startsWith(head)).toBe(true);
    expect(repository.endsWith(tail)).toBe(true);
  });

  it('shows a long GitLab subgroup chain as its whole identity', () => {
    const identity = `https://gitlab.com/acme/platform/${'nested-group/'.repeat(8)}skills//ci/attest.gitlab-ci.yml@refs/heads/release-candidate`;
    expect(signerLabel({ issuer: gitlab, identity })).toBe(identity);
  });

  // A subgroup can have members of its own, so two projects that differ in a
  // subgroup in the middle of the chain must not read the same. Cut in the
  // middle, both read acme/shared-platform-group/shared-plat…il-group/….
  it('never makes two projects that differ in a hidden subgroup read the same', () => {
    const identityOf = (subgroup: string) =>
      `https://gitlab.com/acme/shared-platform-group/shared-platform-group/${subgroup}/shared-tail-group/shared-tail-group/skills//.gitlab-ci.yml@refs/heads/main`;
    const finance = signerLabel({ issuer: gitlab, identity: identityOf('finance') });
    const sandbox = signerLabel({ issuer: gitlab, identity: identityOf('sandbox') });
    expect(finance).not.toBe(sandbox);
    expect(finance).toBe(identityOf('finance'));
    expect(sandbox).toBe(identityOf('sandbox'));
  });

  it('cuts a long GitLab project directly under its top-level group in its middle', () => {
    const label = signerLabel({
      issuer: gitlab,
      identity: `https://gitlab.com/acme/${'p'.repeat(90)}//ci/attest.gitlab-ci.yml@refs/heads/release-candidate`,
    });
    expect(Array.from(label)).toHaveLength(displayLimit);
    expect(label.startsWith('acme/ppp')).toBe(true);
    expect(label.endsWith('ppp · ci/attest.gitlab-ci.yml @ release-candidate')).toBe(true);
    expect(label).toContain('…');
  });

  // Cut from the end, this label read `… @ main…`: the repository is as long
  // as puts the cut right after the branch's first word.
  it('never reads a branch main-unreviewed as main', () => {
    const label = signerLabel({
      issuer: github,
      identity: `https://github.com/acme/${'m'.repeat(63)}/.github/workflows/podium-attest.yml@refs/heads/main-unreviewed`,
    });
    expect(label.endsWith(' @ main-unreviewed')).toBe(true);
    expect(label).not.toContain('main…');
  });

  // Each identity below fell back to a middle cut of the whole identity, and
  // each cut hid the part a reader decides by. A parsed workflow identity is
  // bounded by the forge's own limits, so the fallback shows it uncut.
  it.each([
    // Two owners that differ only at their end read alike once it is cut.
    [
      'an owner that differs at its end',
      'https://github.com/acme-corporation-finance-platform-evil/finance-skills/.github/workflows/podium-attest-release-pipeline.yml@refs/heads/release/2026-q4-hotfix',
    ],
    // The visible end of the cut read as the ref refs/heads/main.
    [
      'a branch whose end reads as another ref',
      `https://github.com/acme/finance-skills/.github/workflows/podium-attest.yml@refs/heads/${'a'.repeat(60)}/refs/heads/main`,
    ],
    // The cut hid the prefix that says what the branch is.
    [
      'a branch whose prefix says what it is',
      `https://github.com/acme/finance-skills/.github/workflows/podium-attest.yml@refs/heads/release/unreviewed-experimental-fork-of-${'x'.repeat(20)}/main`,
    ],
  ])('shows %s as its whole identity when the owner, the workflow, and the ref do not fit', (_case, identity) => {
    expect(signerLabel({ issuer: github, identity })).toBe(identity);
  });

  it('keeps the owner whole and cuts the path after it', () => {
    const owner = 'acme-corporation-finance-platform-team';
    const label = signerLabel({
      issuer: github,
      identity: `https://github.com/${owner}/${'finance-skills-'.repeat(4)}x/.github/workflows/podium-attest.yml@refs/heads/main`,
    });
    expect(Array.from(label)).toHaveLength(displayLimit);
    expect(label.startsWith(`${owner}/finance-`)).toBe(true);
    expect(label.endsWith('-x · podium-attest.yml @ main')).toBe(true);
    expect(label).toContain('…');
  });

  it('keeps the host and the owner whole on another host', () => {
    const label = signerLabel({
      issuer: github,
      identity: `https://github.acme-corporation-mirror.example/acme/${'r'.repeat(80)}/.github/workflows/podium-attest.yml@refs/heads/main`,
    });
    expect(label.startsWith('github.acme-corporation-mirror.example/acme/rrr')).toBe(true);
    expect(label.endsWith(' · podium-attest.yml @ main')).toBe(true);
    expect(label).toContain('…');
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
  // A local layer has no tracked ref, so the sentence names the directory
  // every layer under a trust mode reads its bundles from.
  it('states a missing bundle in words that fit a local layer', () => {
    expect(failureSentence('ingest.attestation_missing', 'no_bundle')).toBe(
      "The layer's attestation directory holds no bundle.",
    );
  });

  it('states a code and constraint, a code alone, and an unknown code', () => {
    expect(failureSentence('ingest.attestation_stale', 'mark')).toBe(
      'The newest bundle is older than the one the registry last accepted.',
    );
    expect(failureSentence('ingest.attestation_missing', '')).toBe(
      'No accepted bundle of a required attestation lists this artifact.',
    );
    expect(failureSentence('ingest.attestation_mismatch', '')).toBe(
      'The signed content differs from the content the registry ingested.',
    );
    expect(failureSentence('ingest.attestation_mismatch', 'digest')).toBe(
      "The signed package digest differs from this version's package.",
    );
    // The floor constraints name the floor, which is the remedy the
    // troubleshooting page gives for them.
    expect(failureSentence('ingest.attestation_policy_invalid', 'below_floor')).toBe(
      "The layer's trust policy does not meet the tenant trust floor.",
    );
    expect(failureSentence('ingest.attestation_policy_invalid', 'unknown_instance')).toBe(
      "The layer's trust policy cannot be applied.",
    );
    // An unknown code, and a failed outcome served with no failure object,
    // read as a failed check rather than as nothing.
    expect(failureSentence('ingest.attestation_future', '')).toBe('The attestation check failed.');
    expect(failureSentence('', '')).toBe('The attestation check failed.');
  });
});

describe('the bundle file name', () => {
  it('names the file by the digest without its colon', () => {
    expect(bundleFileName(`sha256:${'a'.repeat(64)}`)).toBe(`sha256-${'a'.repeat(64)}.sigstore.json`);
  });
});
