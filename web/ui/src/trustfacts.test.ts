// The words the layer panel states about a trust policy and an attestation
// record. The next step a failed check carries is the text `podium layer
// show` prints, so the case reads the command's table from its Go source and
// fails when the two drift apart. The signer and commit cases pin how a
// policy's identities and the attested commit are put in front of a reader.

import { describe, expect, it } from 'vitest';

// The CLI's source is read as text through Vite's raw import, so the case
// compares against the table the command compiles from.
import cliSource from '../../../cmd/podium/layer_attestation.go?raw';

import { bounded, escapeControls, failureSentence, predicateName, signerLine, workflowSigner } from './attestation';
import { commitHref, nextStep, nextSteps, requirementRole } from './surfaces/trustfacts';

const gitlabIssuer = 'https://gitlab.com';

/** cliNextSteps reads the attestationNextSteps table out of the CLI's Go
 * source, keyed the way trustfacts keys it. */
function cliNextSteps(): Record<string, string> {
  const table: Record<string, string> = {};
  const entry = /\{"(ingest\.[a-z_]+)", "([a-z_:]*)"\}:\s*"((?:[^"\\]|\\.)*)",/g;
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
    expect(nextStep('ingest.attestation_policy_invalid', 'unknown_instance')).toBe(
      nextSteps['ingest.attestation_policy_invalid|'],
    );
    expect(nextStep('ingest.attestation_stale', 'unknown_constraint')).toBe('');
    expect(nextStep('ok', '')).toBe('');
  });

  // Spec: §4.7.11 (Tenant trust floor), §7.3.1. A policy that the tenant
  // trust floor makes invalid gets a step that names the floor rather than
  // the generic step of the code.
  it('names the tenant trust floor for each floor constraint', () => {
    for (const constraint of ['below_floor', 'missing_required_type', 'signer_outside_floor']) {
      const step = nextStep('ingest.attestation_policy_invalid', constraint);
      expect(step).toContain('tenant trust floor');
      expect(step).toContain('GET /v1/layers/trust_floor');
    }
  });
});

describe('a failure sentence', () => {
  it('states the cause for the code and the constraint, and the code alone otherwise', () => {
    expect(failureSentence('ingest.attestation_stale', 'mark')).toBe(
      'The newest bundle is older than the one the registry last accepted.',
    );
    expect(failureSentence('ingest.attestation_stale', 'not_descendant')).toBe(
      'The signed commit does not descend from the commit already accepted.',
    );
    expect(failureSentence('ingest.source_unreachable', 'fetch_deadline:lineage_query')).toBe(
      'The Git fetch reached its deadline before the history answered the lineage check.',
    );
    expect(failureSentence('ingest.source_unreachable', 'fetch_deadline:snapshot')).toBe(
      "The Git clone of the layer's snapshot reached PODIUM_GIT_FETCH_TIMEOUT before it finished.",
    );
    expect(failureSentence('ingest.source_unreachable', 'fetch_deadline')).toBe(
      'The Git fetch for this layer reached PODIUM_GIT_FETCH_TIMEOUT.',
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
    expect(
      workflowSigner({ issuer, identity: 'https://github.com/acme/x/.github/workflows/release.yml@refs/tags/v1.2.0' })
        ?.ref,
    ).toBe('v1.2.0');
  });

  // An identity that is not a workflow identity is stated whole, and a long
  // one is cut to the display limit with the whole value kept in `full`.
  it('states any other identity whole, bounded, with the whole value in full', () => {
    const identity = `https://ci.acme.example/pipelines/${'segment/'.repeat(40)}sign@main`;
    expect(identity.length).toBeGreaterThan(300);
    const line = signerLine({ issuer, identity });
    expect(line.label).toBe(bounded(identity));
    expect(Array.from(line.label)).toHaveLength(96);
    expect(line.full).toBe(`${issuer}\n${identity}`);
    expect(signerLine({ issuer: 'https://accounts.google.com', identity: 'alice@acme.com' }).label).toBe(
      'alice@acme.com',
    );
  });

  it('reads a GitLab CI identity on gitlab.com under the GitLab issuer as the project, the file, and the ref', () => {
    const identity = 'https://gitlab.com/acme/platform/ops-skills//ci/sign.gitlab-ci.yml@refs/heads/main';
    expect(signerLine({ issuer: gitlabIssuer, identity }).label).toBe(
      'acme/platform/ops-skills · ci/sign.gitlab-ci.yml @ main',
    );
  });

  // Spec: §13.10. The issuer decides the layout: the GitHub layout is read
  // only under the GitHub Actions issuer and the GitLab layout only under
  // GitLab's, and a host other than the forge's own stays in the label. An
  // identity under any other issuer, or one that breaks the strict layout,
  // is stated whole, so no crafted identity reads as a genuine one.
  it('keeps the host, or states the identity whole, for every spoof of the short form', () => {
    const genuine = 'acme/finance-skills · podium-attest.yml @ main';
    const label = (who: string, identity: string) => signerLine({ issuer: who, identity }).label;
    const path = 'acme/finance-skills/.github/workflows/podium-attest.yml@refs/heads/main';
    // The same layout on another host.
    expect(label(issuer, `https://evil.example/${path}`)).toBe(`evil.example/${genuine}`);
    // A GitHub Enterprise host under its own issuer, which no layout is read
    // under, is stated whole, and so is github.com under another issuer.
    expect(label('https://token.actions.ghe.acme.example', `https://ghe.acme.example/${path}`)).toBe(
      `https://ghe.acme.example/${path}`,
    );
    expect(label('https://evil.example', `https://github.com/${path}`)).toBe(`https://github.com/${path}`);
    // The GitLab layout under the GitHub issuer is stated whole, and on
    // another host under GitLab's issuer it keeps the host.
    expect(label(issuer, 'https://gitlab.com/acme/ops//.gitlab-ci.yml@refs/heads/main')).toBe(
      'https://gitlab.com/acme/ops//.gitlab-ci.yml@refs/heads/main',
    );
    expect(label(gitlabIssuer, 'https://gitlab.evil.example/acme/ops//.gitlab-ci.yml@refs/heads/main')).toBe(
      'gitlab.evil.example/acme/ops · .gitlab-ci.yml @ main',
    );
    // Userinfo, a host hidden behind userinfo, a port, a dot segment, an
    // encoded dot, a query, a backslash, and a ref outside refs/ break the
    // layout.
    for (const identity of [
      `https://user@github.com/${path}`,
      `https://github.com@evil.example/${path}`,
      `https://github.com:443/${path}`,
      'https://github.com/acme/../.github/workflows/podium-attest.yml@refs/heads/main',
      'https://github.com/acme/%2e%2e/.github/workflows/podium-attest.yml@refs/heads/main',
      'https://github.com/acme/x?y/.github/workflows/podium-attest.yml@refs/heads/main',
      'https://github.com/acme\\x/y/.github/workflows/podium-attest.yml@refs/heads/main',
      'https://github.com/acme/x/.github/workflows/podium-attest.yml@main',
    ]) {
      expect(workflowSigner({ issuer, identity })).toBeNull();
      expect(label(issuer, identity)).toBe(bounded(identity));
    }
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

  it('names a known predicate type, an absent one, and states any other as its URI', () => {
    expect(predicateName('https://slsa.dev/provenance/v1')).toBe('Build provenance');
    expect(predicateName('https://lennylabs.github.io/podium/attestation/subjects/v1')).toBe('Podium subjects v1');
    expect(predicateName(undefined)).toBe('any predicate type');
    expect(predicateName('')).toBe('any predicate type');
    expect(predicateName('https://acme.example/review/v1')).toBe('https://acme.example/review/v1');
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

  // A crafted repository cannot steer the path of the link: each owner and
  // repository segment is plain, and anything else is stated as text.
  it('is plain text for a repository whose segments are not plain', () => {
    for (const repo of [
      'https://github.com/../..',
      'https://github.com/acme/x?tab=1#',
      'https://github.com/acme/%2e%2e',
      'https://github.com/acme/x\\y',
      'https://github.com/./x',
      'https://user@github.com/acme/x',
      'https://github.com:8443/acme/x',
      'git@github.com:../x.git',
    ]) {
      expect(commitHref({ id: 'a', source_type: 'git', order: 1, repo }, sha)).toBe('');
    }
    expect(commitHref({ id: 'a', source_type: 'git', order: 1, repo: 'https://github.com/acme/x' }, sha.toUpperCase())).toBe(
      '',
    );
    expect(
      commitHref({ id: 'a', source_type: 'git', order: 1, repo: 'https://bitbucket.org/acme/x.git' }, `${sha}${sha.slice(0, 24)}`),
    ).toBe(`https://bitbucket.org/acme/x/commits/${sha}${sha.slice(0, 24)}`);
  });

  it('is plain text on another host, a local source, or a value that is no commit', () => {
    expect(commitHref({ id: 'a', source_type: 'git', order: 1, repo: 'https://git.acme.example/ops.git' }, sha)).toBe('');
    expect(commitHref({ id: 'a', source_type: 'local', order: 1, local_path: '/srv/ops' }, sha)).toBe('');
    expect(commitHref({ id: 'a', source_type: 'git', order: 1, repo: 'git@github.com:acme/ops.git' }, 'main')).toBe('');
  });
});
