// The Trust section's reading of a requirements file and of the policy rules
// it applies before the registry does. The section holds a dialog's submit on
// what it refuses, so a rule it applied more strictly than the registry would
// stop a policy the registry stores, and one it applied more loosely would
// state a policy valid that the registry refuses. The shared cases pin both
// directions against the registry's own reading of the same text
// (TestTrustPolicyMirror_RegistryAnswers in pkg/layer).
//
// Spec: §13.10, §4.7.11 (Requirements file, Policy rules)

import { describe, expect, it } from 'vitest';

import mirror from '../../../pkg/layer/testdata/trust_policy_mirror.json?raw';
import { ApiError } from './api';
import {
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
  want: 'admit' | 'refuse' | 'registry';
}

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
  // Spec: §4.7.11 (Requirements file, Policy rules) — the section refuses
  // what the registry refuses on a rule the policy settles alone, admits what
  // the registry admits, and leaves the rules that read the registry's state
  // to the registry.
  it.each(cases.map((c) => [c.name, c] as const))('answers "%s" as the registry does', (_name, c) => {
    expect(sectionRefuses(c)).toBe(c.want === 'refuse');
  });

  it('reads the shared cases', () => {
    expect(cases.length).toBeGreaterThan(20);
    expect(new Set(cases.map((c) => c.want))).toEqual(new Set(['admit', 'refuse', 'registry']));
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
