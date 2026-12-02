// The words the layer panel states about a trust policy and an attestation
// record. The next step a failed check carries is the text `podium layer
// show` prints, so the case reads the command's table from its Go source and
// fails when the two drift apart. The signer and commit cases pin how a
// policy's identities and the attested commit are put in front of a reader.

import { describe, expect, it } from 'vitest';

// The CLI's source is read as text through Vite's raw import, so the case
// compares against the table the command compiles from.
import cliSource from '../../../cmd/podium/layer_attestation.go?raw';

import { escapeControls, failureSentence, signerLine, workflowIdentity } from './attestation';
import { commitHref, nextStep, nextSteps, predicateText, requirementRole } from './surfaces/trustfacts';

/** cliNextSteps reads the attestationNextSteps table out of the CLI's Go
 * source, keyed the way trustfacts keys it. */
function cliNextSteps(): Record<string, string> {
  const table: Record<string, string> = {};
  const entry = /\{"(ingest\.[a-z_]+)", "([a-z_]*)"\}:\s*"((?:[^"\\]|\\.)*)",/g;
  for (const match of cliSource.matchAll(entry)) {
    table[`${match[1]}|${match[2]}`] = JSON.parse(`"${match[3]}"`) as string;
  }
  return table;
}

describe('the next step of a failed check', () => {
  // Spec: §7.3.1. `podium layer show` prints the next step keyed by the
  // status and the constraint, and the panel states the same text, so a
  // reader who checks the layer in both places is not given two remedies.
  it('is the text podium layer show prints, for every status and constraint', () => {
    const cli = cliNextSteps();
    expect(Object.keys(cli).length).toBeGreaterThan(10);
    expect(nextSteps).toEqual(cli);
  });

  it('falls back to the status keyed alone, the way the command does', () => {
    expect(nextStep('ingest.attestation_policy_invalid', 'below_floor')).toBe(
      nextSteps['ingest.attestation_policy_invalid|'],
    );
    expect(nextStep('ingest.attestation_stale', 'unknown_constraint')).toBe('');
    expect(nextStep('ok', '')).toBe('');
  });
});

describe('a failure sentence', () => {
  it('states the cause for the code and the constraint, and the code alone otherwise', () => {
    expect(failureSentence('ingest.attestation_stale', 'mark')).toBe(
      'The newest signed state is older than the one already accepted.',
    );
    expect(failureSentence('ingest.attestation_policy_invalid', 'unknown_instance')).toBe(
      "The layer's trust policy cannot be applied.",
    );
    expect(failureSentence('ingest.something_new', '')).toBe('The attestation check failed.');
  });
});

describe('a signer', () => {
  const issuer = 'https://token.actions.githubusercontent.com';

  it('reads a workflow identity as the repository, the workflow file, and the ref', () => {
    const line = signerLine({
      issuer,
      identity: 'https://github.com/acme/finance-skills/.github/workflows/podium-attest.yml@refs/heads/main',
    });
    expect(line.label).toBe('acme/finance-skills · podium-attest.yml @ main');
    expect(line.full).toBe(
      `${issuer}\nhttps://github.com/acme/finance-skills/.github/workflows/podium-attest.yml@refs/heads/main`,
    );
    expect(workflowIdentity('https://github.com/acme/x/.github/workflows/release.yml@refs/tags/v1.2.0')?.ref).toBe(
      'v1.2.0',
    );
  });

  // A long identity is stated whole where it does not parse as a workflow
  // identity, so nothing a reader compares against a certificate is cut.
  it('states an identity that is not a workflow identity whole, however long', () => {
    const identity = `https://ci.acme.example/pipelines/${'segment/'.repeat(40)}sign@main`;
    expect(identity.length).toBeGreaterThan(300);
    expect(signerLine({ issuer, identity }).label).toBe(identity);
    expect(signerLine({ issuer: 'https://accounts.google.com', identity: 'alice@acme.com' }).label).toBe(
      'alice@acme.com',
    );
  });

  it('names a key-based signer by its kind', () => {
    expect(signerLine({ public_key: '-----BEGIN PUBLIC KEY-----\nAAAA\n-----END PUBLIC KEY-----' }).label).toBe(
      'Key-based signer',
    );
  });

  // Spec: §4.7.11 (Reported strings). A bidirectional control would reorder
  // what the page draws, so a crafted identity could read as a trusted one.
  it('writes a control character in an identity as an escape', () => {
    const identity = 'https://github.com/acme/x/.github/workflows/a‮yml.podium@refs/heads/main';
    expect(signerLine({ issuer, identity }).label).toContain('\\u202e');
    expect(escapeControls('a\u0000b\u{e0001}c')).toBe('a\\u0000b\\udb40\\udc01c');
  });
});

describe('a requirement', () => {
  it('names the covering, additional, and optional roles', () => {
    const one = [{ signers: [] }];
    expect(requirementRole(one, 0)).toBe('covering');
    const several = [{ signers: [] }, { covers_layer: true }, { optional: true }];
    expect(requirementRole(several, 0)).toBe('additional');
    expect(requirementRole(several, 1)).toBe('covering');
    expect(requirementRole(several, 2)).toBe('optional');
  });

  it('names a known predicate type and states any other as its URI', () => {
    expect(predicateText('https://slsa.dev/provenance/v1')).toBe('SLSA provenance v1');
    expect(predicateText(undefined)).toBe('any predicate type');
    expect(predicateText('https://acme.example/review/v1')).toBe('https://acme.example/review/v1');
  });
});

describe('the attested commit', () => {
  const sha = '4be71c2d9a0f3e5b6c7d8e9f0a1b2c3d4e5f6a7b';

  it('links to the commit on a git host the UI can link to', () => {
    expect(commitHref({ id: 'a', source_type: 'git', order: 1, repo: 'git@github.com:acme/ops-skills.git' }, sha)).toBe(
      `https://github.com/acme/ops-skills/commit/${sha}`,
    );
    expect(commitHref({ id: 'a', source_type: 'git', order: 1, repo: 'https://gitlab.com/acme/ops.git' }, sha)).toBe(
      `https://gitlab.com/acme/ops/-/commit/${sha}`,
    );
  });

  it('is plain text on another host, a local source, or a value that is no commit', () => {
    expect(commitHref({ id: 'a', source_type: 'git', order: 1, repo: 'https://git.acme.example/ops.git' }, sha)).toBe('');
    expect(commitHref({ id: 'a', source_type: 'local', order: 1, local_path: '/srv/ops' }, sha)).toBe('');
    expect(commitHref({ id: 'a', source_type: 'git', order: 1, repo: 'git@github.com:acme/ops.git' }, 'main')).toBe('');
  });
});
