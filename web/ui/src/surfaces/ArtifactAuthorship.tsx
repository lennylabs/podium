// What the registry asserts about who built the version on screen, drawn in
// two places: the artifact viewer's Attestations tab, which states the outcome
// the registry serves, every attestation linked to the version, its package
// digest, and the command that checks the claim on the reader's machine; and
// the rail's short Authorship section, which states the outcome, the signer or
// the failure in one line, and links to the tab.
//
// Both render the registry's assertion and verify nothing. The browser holds
// no trusted root and no consumer policy, so a check made here would be a
// second, weaker claim drawn in the same place as the registry's. The
// positive outcome therefore names the registry as the party that verified,
// and the tab carries `podium verify`, which a reader runs under their own
// policy. The delivery hash and the delivery signature the same response
// carries are not drawn at all: they bind the response to the registry's key
// for a consumer that checks them, and shown on a page that does not check
// them they read as a verification that did not happen (§13.10).
//
// Every signer identity and predicate type either place draws is escaped,
// bounded, and isolated in its own bidirectional run, as the layer panel's
// trust detail draws them, because each comes from a signed statement or a
// certificate the registry does not author.

import type { ReactNode } from 'react';
import { useState } from 'react';

import type { AttestationOutcome, AttestationReference, AttestationSigner, LoadArtifactResponse } from '../api';
import { ApiError, loadAttestation } from '../api';
import { bundleFileName, escapeControls, failureSentence, predicateName, signerLine } from '../attestation';
import { BoundedValue, FailureStatement, OutcomeBadge, outcomeName } from '../components/AttestationMarks';
import { ContentHash } from '../components/ContentHash';
import { CopyButton, formatVersion } from '../components/primitives';
import { attestationTroubleshootingHref } from '../docs';
import { encodeLayerRef } from '../layerref';
import { since } from '../time';

/**
 * AttestationsTab is the viewer's Attestations tab. An unchecked version
 * shows the grey badge and nothing else: with no outcome the registry made no
 * claim about the links it holds, and listing them under "Not checked" would
 * invite a reader to take an unverified link for a weaker kind of verified
 * one.
 *
 * `latest` is the latest version of the copy on the page, or empty where the
 * page has not read it. `podium verify` takes no version, so the command
 * checks the latest version whatever version is on screen, and the tab says
 * which one that is. `layer` is the raw ID of the layer the page's address
 * names, empty where it names none, and the command names that layer's copy.
 *
 * Spec: §13.10 (Artifact viewer), §7.2
 */
export function AttestationsTab({
  artifact,
  latest,
  layer = '',
}: {
  artifact: LoadArtifactResponse;
  latest: string;
  layer?: string;
}) {
  const outcome = outcomeName(artifact.attestation_outcome?.outcome);
  const served = artifact.attestation_outcome;
  return (
    <div className="attest-tab" data-testid="attestations-tab">
      <div className="attest-tab-outcome">
        <OutcomeBadge outcome={outcome} />
        {outcome !== 'not_evaluated' && served !== undefined && (
          <OutcomeDetail outcome={served} layer={artifact.layer ?? ''} />
        )}
      </div>
      {outcome !== 'not_evaluated' && served !== undefined && (
        <>
          <AttestationList links={artifact.attestations ?? []} />
          {artifact.package_digest !== undefined && artifact.package_digest !== '' && (
            <PackageDigest digest={artifact.package_digest} />
          )}
          <VerifyCommand id={artifact.id} layer={layer} latest={latest} />
        </>
      )}
    </div>
  );
}

/** OutcomeDetail is what stands under the tab's badge: for a failed outcome
 * the sentence that says what went wrong with the code under it, linked to
 * the troubleshooting section that gives the fix, and for either outcome the
 * time the registry checked the version against its layer's policy, which is
 * the evaluation the badge reports rather than the time the page was
 * opened. */
function OutcomeDetail({ outcome, layer }: { outcome: AttestationOutcome; layer: string }) {
  const at = outcome.evaluated_at ?? '';
  const failure = outcome.failure;
  return (
    <>
      {outcome.outcome === 'failed' && (
        <FailureStatement
          code={failure?.code ?? ''}
          constraint={failure?.constraint ?? ''}
          requirement={failure?.requirement}
          href={attestationTroubleshootingHref}
        />
      )}
      {at !== '' && (
        <p className="quiet attest-note" data-testid="attest-evaluated">
          {layer === '' ? (
            'Checked against the layer’s trust policy '
          ) : (
            <>
              Checked against the trust policy of <BoundedValue text={layer} className="mono" />{' '}
            </>
          )}
          <span title={at}>{since(at, Date.now())}</span>.
        </p>
      )}
    </>
  );
}

/** AttestationList is one entry for each linked attestation, in the order the
 * registry serves them, which puts the verified links first. */
function AttestationList({ links }: { links: AttestationReference[] }) {
  if (links.length === 0) {
    return null;
  }
  return (
    <section className="attest-tab-part" aria-labelledby="attest-tab-links">
      <h2 className="label" id="attest-tab-links">
        Attestations
      </h2>
      <ul className="attest-list" data-testid="attest-list">
        {links.map((link) => (
          <AttestationLine key={link.digest} link={link} />
        ))}
      </ul>
    </section>
  );
}

/** AttestationLine names the predicate, the verdict the registry recorded for
 * the link, when it was signed, and the bundle download on its head line, and
 * under it the signer where the link is verified and the full predicate type.
 * An unverified link carries no signer, because the registry reports the
 * signer of a link a requirement accepted and of no other. */
function AttestationLine({ link }: { link: AttestationReference }) {
  const verified = link.verdict === 'verified';
  const type = link.predicate_type ?? '';
  return (
    <li className="attest-item">
      <div className="attest-item-head">
        <span className="attest-predicate">
          <BoundedValue text={predicateName(type)} full={type} />
          <span className={verified ? 'attest-verdict attest-verdict-ok' : 'attest-verdict attest-verdict-failed'}>
            {escapeControls(link.verdict)}
          </span>
        </span>
        <span className="quiet attest-meta">
          {link.attested_at !== undefined && link.attested_at !== '' && (
            <>
              Signed <span title={link.attested_at}>{since(link.attested_at, Date.now())}</span>
              {' · '}
            </>
          )}
          <BundleDownload digest={link.digest} />
        </span>
      </div>
      <dl className="attest-facts">
        {verified && link.signer !== undefined && <Signer signer={link.signer} />}
        {type !== '' && (
          <div>
            <dt className="mono">type</dt>
            <dd className="mono">
              <BoundedValue text={type} />
            </dd>
          </div>
        )}
      </dl>
    </li>
  );
}

/** Signer is one signer row, read as the layer panel's trust detail reads a
 * signer. A key signer names no issuer, and its identity is the key
 * identifier, so it is a "signing key" row with the identifier whole and a
 * copy control. A certificate signer is a disclosure: the line names it as
 * `owner/repo · workflow @ ref` for a workflow certificate under its forge's
 * issuer, with the host in front where it is not the forge's own, and the
 * identity whole for any other, and it opens to the instance, the issuer, and
 * the identity, with a copy control on the issuer and the identity. The line
 * carries the full issuer and identity on its title as well. The copy
 * controls take the value as the certificate holds it, because a consumer
 * policy's signer rule matches the identity exactly. */
function Signer({ signer }: { signer: AttestationSigner }) {
  const line = signerLine(signer);
  if ((signer.issuer ?? '') === '') {
    return (
      <div data-testid="attest-signer-key">
        <dt className="mono">signing key</dt>
        <dd className="mono attest-value-row">
          <BoundedValue text={signer.identity} />
          <CopyButton value={signer.identity} subject="signing key" />
        </dd>
      </div>
    );
  }
  return (
    <div>
      <dt className="mono">signer</dt>
      <dd className="mono">
        <details className="attest-signer">
          <summary title={line.full}>
            <BoundedValue text={line.label} />
          </summary>
          <dl className="attest-facts attest-signer-detail" data-testid="attest-signer-detail">
            {(signer.instance ?? '') !== '' && (
              <div>
                <dt className="mono">instance</dt>
                <dd className="mono">
                  <BoundedValue text={signer.instance} />
                </dd>
              </div>
            )}
            <div>
              <dt className="mono">issuer</dt>
              <dd className="mono attest-value-row">
                <BoundedValue text={signer.issuer} />
                <CopyButton value={signer.issuer} subject="signer issuer" />
              </dd>
            </div>
            <div>
              <dt className="mono">identity</dt>
              <dd className="mono attest-value-row">
                <BoundedValue text={signer.identity} />
                <CopyButton value={signer.identity} subject="signer identity" />
              </dd>
            </div>
          </dl>
        </details>
      </dd>
    </div>
  );
}

/** BundleDownload saves one linked bundle. The bytes are read through the
 * §7.3.5 bundle read on the same request path as every other read of the
 * page, so the download carries the reader's identity and is refused exactly
 * where the registry refuses that reader; no second way to authenticate is
 * involved. A refusal is reported on the line by its code, because the
 * control that caused it is there. */
function BundleDownload({ digest }: { digest: string }) {
  const [state, setState] = useState<{ busy: boolean; error: string }>({ busy: false, error: '' });
  const download = () => {
    setState({ busy: true, error: '' });
    loadAttestation(digest).then(
      (bytes) => {
        saveBytes(bytes, bundleFileName(digest));
        setState({ busy: false, error: '' });
      },
      (err: unknown) => {
        setState({ busy: false, error: err instanceof ApiError ? err.label : 'unreadable response' });
      },
    );
  };
  return (
    <>
      <button
        type="button"
        className="text-action"
        aria-label={`Download bundle ${digest}`}
        disabled={state.busy}
        onClick={download}
      >
        Download bundle
      </button>
      {state.error !== '' && (
        <span className="attest-download-failure" role="alert">
          {' '}
          Not downloaded: <span className="mono">{state.error}</span>
        </span>
      )}
    </>
  );
}

/** saveBytes hands bytes the page already holds to the browser as a file. The
 * object URL is released once the anchor has been followed, because each one
 * pins its bytes in memory for the life of the document. */
function saveBytes(bytes: Uint8Array<ArrayBuffer>, name: string): void {
  const href = URL.createObjectURL(new Blob([bytes], { type: 'application/json' }));
  const anchor = window.document.createElement('a');
  anchor.href = href;
  anchor.download = name;
  anchor.click();
  setTimeout(() => {
    URL.revokeObjectURL(href);
  }, 0);
}

/** PackageDigest is the §4.7.6 package digest the attestation subjects name,
 * whole, because the tab has the content column's width, with a copy control:
 * it is the value a reader compares against the subject of a bundle they
 * downloaded. */
function PackageDigest({ digest }: { digest: string }) {
  return (
    <section className="attest-tab-part" aria-labelledby="attest-tab-package">
      <h2 className="label" id="attest-tab-package">
        Package
      </h2>
      <dl className="attest-facts">
        <div>
          <dt className="mono">digest</dt>
          <dd className="mono attest-value-row" data-testid="attest-package">
            <BoundedValue text={digest} />
            <CopyButton value={digest} subject="Package digest" />
          </dd>
        </div>
      </dl>
    </section>
  );
}

/** VerifyCommand is the command that checks the registry's claim on the
 * reader's machine, under the reader's own consumer trust policy. It takes
 * the artifact ID and no version, because `podium verify` reads the latest
 * version and accepts no pin. Where the page's address names a layer, the ID
 * carries `@layer:` and that layer's canonical layer-ref, so the command
 * reads the copy on the page rather than the reader's serving copy. The
 * command is a padded box that wraps inside itself, with a break opportunity
 * after each `/` of the ID, and its copy control stands at the box's top
 * right.
 *
 * Spec: §13.10 (Artifact viewer), §4.2 (Layer-qualified references), §4.7.9 */
function VerifyCommand({ id, layer, latest }: { id: string; layer: string; latest: string }) {
  const command = layer === '' ? `podium verify ${id}` : `podium verify ${id}@layer:${encodeLayerRef(layer)}`;
  return (
    <section className="attest-tab-part" aria-labelledby="attest-tab-verify" data-testid="attest-verify">
      <h2 className="label" id="attest-tab-verify">
        Client-side verification
      </h2>
      <div className="attest-command">
        <code data-testid="attest-command">{breakAfterSlashes(escapeControls(command))}</code>
        <span className="attest-command-take">
          <CopyButton value={command} subject="podium verify command" />
        </span>
      </div>
      {latest !== '' && (
        <p className="quiet attest-note">The command checks the latest version, {formatVersion(latest)}.</p>
      )}
    </section>
  );
}

/** breakAfterSlashes returns the text with a word-break opportunity after
 * each `/`. The opportunity adds no character, so a selection of the drawn
 * command copies the command as written. */
function breakAfterSlashes(text: string): ReactNode[] {
  return text
    .split('/')
    .flatMap((part, index, parts) => (index < parts.length - 1 ? [part, '/', <wbr key={index} />] : [part]));
}

/**
 * Authorship is the rail's short section. It states the outcome the tab
 * states, one line under it, and the link to the tab. Under a verified
 * outcome the line names the signer of the first verified attestation the
 * way the tab names it, and how many other distinct signers verified, compared
 * by instance, issuer, and identity, with the time of the check. Under a
 * failed outcome the line is the failure's sentence. An unchecked version
 * states that it was not checked and carries no link, because the tab has
 * nothing more to state about it.
 *
 * Spec: §13.10 (Artifact viewer), §7.2
 */
export function Authorship({ artifact, detailsHref }: { artifact: LoadArtifactResponse; detailsHref: string }) {
  const outcome = outcomeName(artifact.attestation_outcome?.outcome);
  const served = artifact.attestation_outcome;
  return (
    <section aria-label="Authorship" className="rail-authorship" data-testid="rail-authorship">
      <p className="label">Authorship</p>
      <OutcomeBadge outcome={outcome} rail />
      {outcome === 'verified' && served !== undefined && (
        <RailVerified links={artifact.attestations ?? []} at={served.evaluated_at ?? ''} />
      )}
      {outcome === 'failed' && served !== undefined && (
        <p className="quiet attest-note" data-testid="rail-failure">
          {failureSentence(served.failure?.code ?? '', served.failure?.constraint ?? '')}
        </p>
      )}
      {outcome !== 'not_evaluated' && served !== undefined && (
        <a className="usage-summary-link" href={detailsHref} data-testid="rail-authorship-link">
          Authorship details →
        </a>
      )}
    </section>
  );
}

/** RailVerified is the verified outcome's line in the rail: who signed, and
 * when the registry checked. A response that lists no verified attestation
 * names no signer. */
function RailVerified({ links, at }: { links: AttestationReference[]; at: string }) {
  const signers = distinctSigners(links);
  const first = signers[0];
  if (first === undefined && at === '') {
    return null;
  }
  return (
    <dl className="rail-facts">
      {first !== undefined && (
        <div className="rail-fact">
          <dt className="mono">signed by</dt>
          <dd className="rail-signer" data-testid="rail-signer">
            <RailSignerName signer={first} />
            {signers.length > 1 && <span className="rail-signer-more"> and {signers.length - 1} more</span>}
          </dd>
        </div>
      )}
      {at !== '' && (
        <div className="rail-fact">
          <dt className="mono">checked</dt>
          <dd title={at}>{since(at, Date.now())}</dd>
        </div>
      )}
    </dl>
  );
}

/** RailSignerName is the signer's name as the tab draws it, in the width the
 * rail has. A key identifier is drawn through the rail's digest elision, so
 * it opens with the algorithm and the first characters and closes with the
 * last ones, the way the rail draws the content hash; a certificate signer's
 * line is clipped at the rail's edge. Both carry the full issuer and identity
 * on the title and are escaped, bounded, and isolated. */
function RailSignerName({ signer }: { signer: AttestationSigner }) {
  const line = signerLine(signer);
  if ((signer.issuer ?? '') === '') {
    return (
      <span className="mono rail-hash rail-signer-key" title={line.full}>
        <ContentHash hash={line.label} />
      </span>
    );
  }
  return (
    <span className="mono rail-signer-line" title={line.full}>
      <BoundedValue text={line.label} />
    </span>
  );
}

/** distinctSigners lists the signers of the verified attestations, in the
 * order the registry serves them, once each. Two attestations signed by one
 * signer name the same instance, issuer, and identity, and a reader counting
 * signers counts that signer once. */
function distinctSigners(links: AttestationReference[]): AttestationSigner[] {
  const seen = new Set<string>();
  const out: AttestationSigner[] = [];
  for (const link of links) {
    if (link.verdict !== 'verified' || link.signer === undefined) {
      continue;
    }
    const key = JSON.stringify([link.signer.instance ?? '', link.signer.issuer ?? '', link.signer.identity ?? '']);
    if (!seen.has(key)) {
      seen.add(key);
      out.push(link.signer);
    }
  }
  return out;
}
