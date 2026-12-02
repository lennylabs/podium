// The Trust section's reading of a requirements file and of the policy rules
// it applies before the registry does. The section holds a dialog's submit on
// what it refuses, so a rule it applied more strictly than the registry would
// stop a policy the registry stores, and one it applied more loosely would
// state a policy valid that the registry refuses. The shared cases pin both
// directions against the registry's own reading of the same text
// (TestTrustPolicyMirror_RegistryAnswers in pkg/layer).
//
// Spec: §13.10, §4.7.11 (Requirements file, Policy rules)

import { describe, expect, it, vi } from 'vitest';

import mirror from '../../../pkg/layer/testdata/trust_policy_mirror.json?raw';
import { ApiError } from './api';
import {
  deriveSourceBinding,
  isTrustRefusal,
  parseRequirements,
  policyRefusal,
  refusalSentence,
  requirementsEqual,
  requirementsFileText,
  sameTypes,
} from './surfaces/trustpolicy';

interface MirrorCase {
  name: string;
  text: string;
  mode: string;
  types: string[];
  want: 'admit' | 'refuse' | 'registry' | 'client_refuses';
  reason?: string;
}

/** deferred are the rules the section leaves to the registry, which a
 * registry case names as its reason. */
const deferred = new Set(['instance', 'public_key', 'uri_binding']);

const cases = (JSON.parse(mirror) as { cases: MirrorCase[] }).cases;

/** sectionRefuses reports whether the section refuses a case's policy. */
function sectionRefuses(c: MirrorCase): boolean {
  const parsed = parseRequirements(c.text);
  if (!parsed.ok) {
    return true;
  }
  return policyRefusal({ mode: c.mode, requirements: parsed.requirements, types: c.types }) !== null;
}

describe('the Trust section’s reading of a policy', () => {
  // Spec: §4.7.11 (Requirements file, Policy rules), §13.10 — the section
  // refuses what the registry refuses on a rule the policy settles alone,
  // admits what the registry admits, leaves the rules that read the
  // registry's state to the registry, and refuses a file that names one
  // member twice, which the registry's file reader reads.
  it.each(cases.map((c) => [c.name, c] as const))('answers "%s" as the shared case states', (_name, c) => {
    expect(sectionRefuses(c)).toBe(c.want === 'refuse' || c.want === 'client_refuses');
    if (c.want === 'registry') {
      expect(deferred.has(c.reason ?? '')).toBe(true);
    }
  });

  it('reads the shared cases', () => {
    expect(cases.length).toBeGreaterThan(20);
    expect(new Set(cases.map((c) => c.want))).toEqual(new Set(['admit', 'refuse', 'registry', 'client_refuses']));
  });

  // Spec: §13.10 — an empty text holds no requirement, which is how the
  // section removes the stored requirements.
  it('reads an empty text as no requirement', () => {
    expect(parseRequirements('  \n')).toEqual({ ok: true, requirements: [] });
  });

  // Spec: §4.7.11 (Requirements file) — member names that differ in letter
  // case name the defined member, and the request carries the defined name.
  it('reads a member in another letter case under its defined name', () => {
    expect(parseRequirements('{"TRUST_REQUIREMENTS":[{"Signers":[{"ISSUER":"i","identity":"a@acme.com"}],"Optional":true}]}')).toEqual({
      ok: true,
      requirements: [{ signers: [{ issuer: 'i', identity: 'a@acme.com' }], optional: true }],
    });
  });

  it('names the member and the value a refused file holds', () => {
    expect(parseRequirements('{"trust_requirements":[{"signers":[{"issuer":5}]}]}')).toEqual({
      ok: false,
      message: 'trust_requirements[0].signers[0].issuer is a number, and it holds a string.',
    });
    expect(parseRequirements('{"trust_requirements":[],"name":"x"}')).toEqual({
      ok: false,
      message:
        'The requirements file holds the member "name", which it does not define. Its members are trust_requirements, and layer_roots.',
    });
  });

  // Spec: §7.3.1 (The layer lifecycle event follows what the write changed)
  // — the section compares requirements as the registry does, with an empty
  // instance equal to public-good, so a restated policy is no change.
  it('compares requirements as the registry does', () => {
    const signer = { issuer: 'i', identity: 'a@acme.com' };
    expect(requirementsEqual([{ signers: [signer] }], [{ signers: [{ ...signer, instance: 'public-good' }] }])).toBe(true);
    expect(requirementsEqual([{ signers: [signer] }], [{ signers: [{ ...signer, instance: 'github' }] }])).toBe(false);
    expect(requirementsEqual([{ signers: [signer] }], [{ signers: [signer], optional: true }])).toBe(false);
    expect(requirementsEqual([], [])).toBe(true);
    expect(sameTypes(['hook', 'skill'], ['skill', 'hook'])).toBe(true);
    expect(sameTypes(['hook'], ['hook', 'skill'])).toBe(false);
  });

  // Spec: §7.3.1 (Layer CLI) — the update dialog opens on the stored
  // requirements written as the file `podium layer show --requirements`
  // writes, and on the empty text where the layer stores none.
  it('writes stored requirements as a requirements file', () => {
    const reqs = [{ signers: [{ issuer: 'i', identity: 'a@acme.com' }] }];
    expect(requirementsFileText(reqs)).toBe(`${JSON.stringify({ trust_requirements: reqs }, null, 2)}\n`);
    expect(requirementsFileText(null)).toBe('');
    expect(requirementsFileText([])).toBe('');
  });

  it('states a refusal as a sentence without the policy prefix', () => {
    expect(refusalSentence('layer trust policy: trust_requirements[0] names no signer')).toBe(
      'trust_requirements[0] names no signer.',
    );
    expect(refusalSentence('Read the layer again.')).toBe('Read the layer again.');
  });

  // Spec: §7.3.1 (Layer trust policy) — the registry answers a refused trust
  // policy with registry.invalid_argument and a message naming the member,
  // and a raced replacement with the constraint trust_requirements_changed.
  it('tells a trust policy refusal from another refusal', () => {
    const refusal = (code: string, message: string, details: Record<string, unknown> = {}) =>
      new ApiError(400, code, message, false, '', details);
    expect(isTrustRefusal(refusal('registry.invalid_argument', 'layer trust policy: trust_requirements[0] names no signer'))).toBe(true);
    expect(isTrustRefusal(refusal('registry.invalid_argument', 'the trust policy of layer x is declared in registry.yaml'))).toBe(true);
    expect(
      isTrustRefusal(
        refusal('registry.invalid_argument', 'the requirements changed', { constraint: 'trust_requirements_changed' }),
      ),
    ).toBe(true);
    expect(isTrustRefusal(refusal('registry.invalid_argument', 'groups[0] is empty'))).toBe(false);
    expect(isTrustRefusal(refusal('auth.untrusted_token', 'untrusted token'))).toBe(false);
    expect(isTrustRefusal(new Error('trust_mode'))).toBe(false);
  });
});

// The cases of TestDeriveSourceBinding_URLForms, _CharacterSet, and
// _OutsideTheForm in pkg/layer, read through the section's mirror of the
// derivation, which decides whether an update changes the policy.
describe('the Trust section’s derivation of a source binding', () => {
  const issuer = 'https://token.actions.githubusercontent.com';
  const workflow = (repo: string) => `${repo}/.github/workflows/podium-attest.yml@refs/heads/main`;
  const derivedFor = (repo: string, identity = workflow('https://github.com/acme/finance')) =>
    deriveSourceBinding('git', repo, [{ signers: [{ issuer, identity }] }])?.[0].signers?.[0];

  // Spec: §4.7.11 (Derived source binding) — the URL forms that derive and
  // those that derive nothing.
  it.each([
    ['https://github.com/acme/finance', 'https://github.com/acme/finance'],
    ['https://github.com/acme/finance.git', 'https://github.com/acme/finance'],
    ['https://github.com/acme/finance/', 'https://github.com/acme/finance'],
    ['https://alice@github.com/acme/finance', ''],
    ['https://github.com:443/acme/finance', ''],
    ['https://github.com/acme/finance?x=1', ''],
    ['https://github.com/acme/finance?', ''],
    ['https://github.com/acme/finance#main', ''],
    ['https://github.com/acme/finance#', ''],
    ['ssh://git@github.com/acme/finance.git', ''],
    ['git@github.com:acme/finance.git', ''],
    ['http://github.com/acme/finance', ''],
    ['https://github.com/acme', ''],
    ['https://github.com/acme/finance/sub', ''],
    ['https://github.com//finance', ''],
    ['https://github.com/acme/fin%61nce', ''],
    ['https:///acme/finance', ''],
    ['https://github.com/acme/finance.git/', ''],
    ['https://github.com:/acme/finance', ''],
    ['https://github.com./acme/finance', ''],
    ['https://github.com/acme/fin ance', ''],
    ['https://github.com/acme/finance.GIT', ''],
    ['https://github.com/acme/finance.Git', ''],
    ['https://git_hub.com/acme/finance', ''],
    ['https://github.com/ac+me/finance', ''],
  ])('derives %s as %s', (repo, want) => {
    const got = derivedFor(repo);
    expect(got?.source_repository ?? '').toBe(want);
    expect(got?.source_repository_ref ?? '').toBe(want === '' ? '' : 'refs/heads/main');
  });

  it('keeps the letter case of the stated form', () => {
    const repo = 'https://GitHub.com/Acme/Fin_ance-2.x';
    expect(derivedFor(repo, workflow(repo))?.source_repository).toBe(repo);
  });

  it.each([
    'https://github.com/acme/..',
    'https://github.com/../x',
    'https://github.com/./x',
    'https://github.com/acme/.',
    'https://github..com/acme/x',
    'https://-github.com/acme/x',
    'https://github-.com/acme/x',
    'https://.github.com/acme/x',
  ])('derives nothing from %s', (repo) => {
    expect(derivedFor(repo, workflow(repo))?.source_repository ?? '').toBe('');
  });

  it('derives nothing for a bound signer, any_source, a local layer, and an unknown repository', () => {
    const repo = 'https://github.com/acme/finance';
    const reqs = [
      {
        signers: [
          { issuer, identity: workflow(repo), source_repository_id: '1', source_repository_ref: 'refs/heads/x' },
          { issuer, identity: workflow(repo), any_source: true },
          { issuer, identity: workflow(repo), any_ref: true },
        ],
      },
    ];
    const got = deriveSourceBinding('git', repo, reqs)?.[0].signers ?? [];
    expect(got[0].source_repository).toBeUndefined();
    expect(got[1].source_repository).toBeUndefined();
    expect(got[2]).toEqual({ issuer, identity: workflow(repo), any_ref: true, source_repository: repo });
    expect(deriveSourceBinding('local', repo, reqs)).toEqual(reqs);
    expect(deriveSourceBinding('git', undefined, reqs)).toBeNull();
    expect(reqs[0].signers[2]).not.toHaveProperty('source_repository');
  });
});

// A file may nest as deep as Go reads it, and the section reads it during
// the dialog's render, so neither a deep file nor an exception the reader
// did not expect may throw out of it.
describe('the Trust section’s reading of a deep or unreadable file', () => {
  const signer = { issuer: 'https://accounts.acme.com', identity: 'a@acme.com' };
  const deep = (levels: number) =>
    `{"trust_requirements":[{"signers":[${JSON.stringify(signer)}]}],"layer_roots":${'['.repeat(levels - 1)}${']'.repeat(levels - 1)}}`;

  // Spec: §4.7.11 (Requirements file), §13.10 — a file nested up to Go's
  // limit reads to its requirements, and one past it is refused.
  it.each([3000, 5000, 9999, 10000])('reads a file nested %i levels deep', (levels) => {
    expect(parseRequirements(deep(levels))).toEqual({ ok: true, requirements: [{ signers: [signer] }] });
  });

  it('refuses a file nested 10001 levels deep', () => {
    expect(parseRequirements(deep(10001))).toEqual({
      ok: false,
      message: 'The requirements file nests deeper than 10000 levels.',
    });
  });

  // Spec: §13.10 — an exception the reader did not expect refuses the text
  // rather than escaping the render.
  it('refuses the text when the reader throws an exception it did not expect', () => {
    const parse = JSON.parse.bind(JSON);
    const spy = vi.spyOn(JSON, 'parse');
    spy.mockImplementationOnce(parse).mockImplementationOnce(() => {
      throw new RangeError('Maximum call stack size exceeded');
    });
    const parsed = parseRequirements(deep(2));
    spy.mockRestore();
    expect(parsed).toEqual({
      ok: false,
      message:
        'This page cannot read the requirements file (RangeError: Maximum call stack size exceeded), so it is not sent.',
    });
  });
});
