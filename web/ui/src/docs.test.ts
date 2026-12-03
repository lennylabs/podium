// The documentation links the UI draws beside an attestation code. Each link
// names a section of the troubleshooting page, and a reader who follows it
// looks there for the row of the code on screen, so the case reads the page
// and pins both: the section exists, and it carries a row for every code the
// surface that links to it shows.

import { describe, expect, it } from 'vitest';

import tenantFloor from '../../../docs/signing-and-attestation/registry/tenant-floor.md?raw';
import troubleshooting from '../../../docs/signing-and-attestation/troubleshooting.md?raw';
import trustPolicy from '../../../docs/signing-and-attestation/registry/trust-policy.md?raw';
import {
  attestationTroubleshootingHref,
  docsHref,
  errorCodesHref,
  layerAttestationTroubleshootingHref,
  deploymentFloorHref,
  requirementsFileHref,
  tenantFloorHref,
  tenantObjectFloorHref,
  trustPolicyRefusalHref,
} from './docs';

const page = `${docsHref}/signing-and-attestation/troubleshooting`;

/** slug is the anchor the documentation site gives a heading: the heading's
 * text in lower case, with code marks and other punctuation dropped and each
 * space written as a hyphen, the way GitHub and the site both slug it. */
function slug(heading: string): string {
  return heading
    .toLowerCase()
    .replace(/[^\p{L}\p{N} _-]/gu, '')
    .replace(/ /g, '-');
}

/** sections maps each second-level heading's anchor to the text under it. */
function sections(markdown: string): Map<string, string> {
  const found = new Map<string, string>();
  const parts = markdown.split(/^## /m).slice(1);
  for (const part of parts) {
    const newline = part.indexOf('\n');
    found.set(slug(part.slice(0, newline).trim()), part.slice(newline + 1));
  }
  return found;
}

/** rowsOf lists the code and constraint of each table row in a section. */
function rowsOf(section: string): string[] {
  return [...section.matchAll(/^\| \[`([a-z_.]+)`\]\([^)]*\) \|([^|]*)\|/gm)].map(
    ([, code, constraint]) => `${code}|${constraint.trim()}`,
  );
}

/** anchorOf returns the section a link names on the troubleshooting page. */
function anchorOf(href: string): string {
  expect(href.startsWith(`${page}#`)).toBe(true);
  return href.slice(page.length + 1);
}

describe('the troubleshooting links', () => {
  const bySection = sections(troubleshooting);

  it('name sections the troubleshooting page has', () => {
    for (const href of [attestationTroubleshootingHref, layerAttestationTroubleshootingHref, trustPolicyRefusalHref]) {
      expect(bySection.has(anchorOf(href))).toBe(true);
    }
  });

  // Spec: §13.10, §7.3.1 (Layer trust policy). The layer dialogs' Trust
  // section links a refused policy's code to its section, and the registry
  // answers a refused policy with registry.invalid_argument, with the
  // constraint trust_requirements_changed for a raced replacement.
  it('carry a row for each refusal the Trust section links to', () => {
    const rows = rowsOf(bySection.get(anchorOf(trustPolicyRefusalHref)) ?? '');
    expect(rows).toContain('registry.invalid_argument|');
    expect(rows).toContain('registry.invalid_argument|`trust_requirements_changed`');
  });

  // Spec: §4.7.11 (Artifact step). The artifact step fails an artifact with
  // ingest.attestation_missing and no constraint, or with
  // ingest.attestation_mismatch and `digest` or `version`. The layer panel's
  // drop lines and the viewer's outcome both show those codes, so each
  // section either links to has a row for them.
  it('carry a row for each code of the artifact step in both linked sections', () => {
    const artifactStep = [
      'ingest.attestation_missing|',
      'ingest.attestation_mismatch|`digest`',
      'ingest.attestation_mismatch|`version`',
    ];
    for (const href of [attestationTroubleshootingHref, layerAttestationTroubleshootingHref]) {
      const rows = rowsOf(bySection.get(anchorOf(href)) ?? '');
      for (const row of artifactStep) {
        expect(rows).toContain(row);
      }
    }
  });
});

// Spec: §13.10 (Trust floor). The Trust page links to the documentation of
// how an operator changes the floor: the tenant endpoint for a tenant floor,
// the deployment setting for a deployment floor, and the section that covers
// both for a source it does not know. The code of a refused read links to the
// error code reference.
describe('the trust floor page links', () => {
  const base = `${docsHref}/signing-and-attestation/registry/tenant-floor#`;

  /** subsections maps each third-level heading's anchor to the text under it. */
  function subsections(markdown: string): Map<string, string> {
    const found = new Map<string, string>();
    for (const part of markdown.split(/^### /m).slice(1)) {
      const newline = part.indexOf('\n');
      found.set(slug(part.slice(0, newline).trim()), part.slice(newline + 1).split(/^#{2,3} /m)[0]);
    }
    return found;
  }

  it('name the section of the tenant floor page that states how the floor is set', () => {
    expect(tenantFloorHref.startsWith(base)).toBe(true);
    const section = sections(tenantFloor).get(tenantFloorHref.slice(base.length));
    expect(section).toBeDefined();
    expect(section).toContain('### On a single-tenant registry');
    expect(section).toContain('### On a multi-tenant registry');
  });

  it('name the part of that section for each source', () => {
    const parts = subsections(tenantFloor);
    expect(deploymentFloorHref.startsWith(base)).toBe(true);
    expect(tenantObjectFloorHref.startsWith(base)).toBe(true);
    const deployment = parts.get(deploymentFloorHref.slice(base.length)) ?? '';
    expect(deployment).toContain('PODIUM_LAYER_TRUST_FLOOR_FILE');
    expect(deployment).toContain('trust_floor');
    const tenant = parts.get(tenantObjectFloorHref.slice(base.length)) ?? '';
    expect(tenant).toContain('PATCH /v1/admin/tenants/{id}');
  });

  it('name the error code reference', () => {
    expect(errorCodesHref).toBe(`${docsHref}/reference/error-codes`);
  });
});

// Spec: §13.10, §4.7.11 (Requirements file). The info link beside the layer
// dialogs' requirements field opens the section that states the format of a
// requirements file.
describe('the requirements file link', () => {
  it('names the section of the trust policy page that states the file format', () => {
    const base = `${docsHref}/signing-and-attestation/registry/trust-policy#`;
    expect(requirementsFileHref.startsWith(base)).toBe(true);
    const anchor = requirementsFileHref.slice(base.length);
    const heading = trustPolicy.split('\n').find((line) => /^#{2,3} /.test(line) && slug(line.replace(/^#+ /, '')) === anchor);
    expect(heading).toBeDefined();
    const body = trustPolicy.slice(trustPolicy.indexOf(heading ?? '')).split(/^#{2,3} /m)[1];
    expect(body).toContain('`trust_requirements`');
    expect(body).toContain('`layer_roots`');
  });
});
