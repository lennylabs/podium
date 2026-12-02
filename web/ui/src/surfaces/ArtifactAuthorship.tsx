// The artifact viewer's Authorship section. It states what the registry
// asserts about who built the version on screen: the outcome the registry
// serves for it, one line for each attestation linked to it, its package
// digest, and the command that checks the claim independently.
//
// The section renders the registry's assertion and verifies nothing. The
// browser holds no trusted root and no consumer policy, so a check made here
// would be a second, weaker claim drawn in the same place as the registry's.
// The positive outcome therefore names the registry as the party that
// verified, and it stands beside `podium verify`, which a reader runs under
// their own policy. The delivery hash and the delivery signature the same
// response carries are not drawn at all: they bind the response to the
// registry's key for a consumer that checks them, and shown on a page that
// does not check them they read as a verification that did not happen
// (§13.10).
//
// Only the outcome badge is boxed. The lines under it are separated by
// hairlines and set apart by type, so the rail does not turn into a stack of
// cards with the outcome as one more among them.

import { useState } from 'react';

import type { AttestationOutcome, AttestationReference, AttestationSigner, LoadArtifactResponse } from '../api';
import { ApiError, loadAttestation } from '../api';
import { bounded, bundleFileName, failureSentence, predicateName, signerLabel } from '../attestation';
import { OutcomeBadge, outcomeName } from '../components/AttestationMarks';
import { ContentHash } from '../components/ContentHash';
import { CopyButton, formatVersion } from '../components/primitives';
import { attestationTroubleshootingHref } from '../docs';
import { since } from '../time';

/**
 * Authorship is the rail section. An unchecked version shows the grey badge
 * and nothing else: with no outcome the registry made no claim about the
 * links it holds, and listing them under "Not checked" would invite a reader
 * to take an unverified link for a weaker kind of verified one.
 *
 * `latest` is the latest version where the version on screen is an older
 * one, and empty otherwise. `podium verify` takes no version, so the command
 * beside an older version checks the latest one, and the section says so.
 *
 * Spec: §13.10, §7.2
 */
export function Authorship({ artifact, latest }: { artifact: LoadArtifactResponse; latest: string }) {
  const outcome = outcomeName(artifact.attestation_outcome?.outcome);
  return (
    <section aria-label="Authorship" className="rail-authorship" data-testid="rail-authorship">
      <p className="label">Authorship</p>
      <OutcomeBadge outcome={outcome} />
      {outcome !== 'not_evaluated' && artifact.attestation_outcome !== undefined && (
        <>
          <OutcomeDetail outcome={artifact.attestation_outcome} />
          <AttestationList links={artifact.attestations ?? []} />
          {artifact.package_digest !== undefined && artifact.package_digest !== '' && (
            <PackageDigest digest={artifact.package_digest} />
          )}
          {outcome === 'verified' && <VerifyCommand id={artifact.id} latest={latest} />}
        </>
      )}
    </section>
  );
}

/** OutcomeDetail is the line under the badge. A verified outcome states when
 * the registry checked it, which is the evaluation the badge reports rather
 * than the time the page was opened. A failed outcome leads with a sentence
 * that says what went wrong and puts the code under it in smaller type,
 * because the sentence is what a reader acts on and the code is what they
 * look up: it links to the troubleshooting section that gives the fix. */
function OutcomeDetail({ outcome }: { outcome: AttestationOutcome }) {
  if (outcome.outcome !== 'failed') {
    const at = outcome.evaluated_at ?? '';
    if (at === '') {
      return null;
    }
    return (
      <p className="quiet attest-note" data-testid="attest-evaluated">
        Checked against the layer’s trust policy <span title={at}>{since(at, Date.now())}</span>.
      </p>
    );
  }
  const failure = outcome.failure;
  return (
    <div className="attest-reason" data-testid="attest-failure">
      <p>{failureSentence(failure)}</p>
      {failure !== undefined && (
        <p className="attest-code">
          <a className="mono" href={attestationTroubleshootingHref} target="_blank" rel="noreferrer">
            {failure.code}
          </a>
          {failure.constraint !== undefined && failure.constraint !== '' && (
            <span className="mono"> · {failure.constraint}</span>
          )}
          {/* The position counts from zero, which is how the registry and
              `podium artifact show` report it, so the number matches the one
              a reader sees there. The title says how to read it. */}
          {failure.requirement !== undefined && (
            <span
              className="mono"
              title="The position of the requirement in the layer’s trust_requirements, counted from zero."
            >
              {' '}
              · requirement {failure.requirement}
            </span>
          )}
        </p>
      )}
    </div>
  );
}

/** AttestationList is one line for each linked attestation, in the order the
 * registry serves them, which puts the verified links first. */
function AttestationList({ links }: { links: AttestationReference[] }) {
  if (links.length === 0) {
    return null;
  }
  return (
    <ul className="attest-list" data-testid="attest-list">
      {links.map((link) => (
        <AttestationLine key={link.digest} link={link} />
      ))}
    </ul>
  );
}

/** AttestationLine names the predicate, the verdict the registry recorded for
 * the link, the signer and the attested time where the link is verified, and
 * the bundle download. An unverified link carries no signer, because the
 * registry reports the signer of a link a requirement accepted and of no
 * other. The predicate URI stays on the name's title where the name was
 * shortened or bounded, so the exact type is one hover away. The type is
 * isolated in `bdi`, because it comes from the signed statement and a
 * bidirectional control inside it would otherwise reorder the verdict beside
 * it. */
function AttestationLine({ link }: { link: AttestationReference }) {
  const verified = link.verdict === 'verified';
  const name = bounded(predicateName(link.predicate_type));
  return (
    <li className="attest-item">
      <span className="attest-predicate">
        <bdi title={name === link.predicate_type ? undefined : link.predicate_type}>{name}</bdi>
        <span className={verified ? 'attest-verdict attest-verdict-ok' : 'attest-verdict attest-verdict-failed'}>
          {link.verdict}
        </span>
      </span>
      {verified && link.signer !== undefined && <Signer signer={link.signer} />}
      <span className="quiet attest-meta">
        {link.attested_at !== undefined && link.attested_at !== '' && (
          <>
            Signed <span title={link.attested_at}>{since(link.attested_at, Date.now())}</span>
            {' · '}
          </>
        )}
        <BundleDownload digest={link.digest} />
      </span>
    </li>
  );
}

/** Signer names who signed in one line, `owner/repo · workflow @ ref` for a
 * workflow certificate under its forge's issuer, with the host in front where
 * it is not the forge's own, and the identity whole for any other, and it
 * discloses the full issuer and identity beneath it with a copy control on
 * each. The line also carries both on its title, so a pointer reader reads
 * them without opening anything. The line is bounded in length, and the
 * disclosure is what a reader copies into a consumer policy, because a signer
 * rule matches the identity exactly. Every value from the certificate is
 * isolated in `bdi`, so a bidirectional control inside it reorders nothing
 * around it. */
function Signer({ signer }: { signer: AttestationSigner }) {
  const title = signer.issuer === '' ? signer.identity : `${signer.issuer}\n${signer.identity}`;
  return (
    <details className="attest-signer">
      <summary className="mono" title={title}>
        <bdi>{signerLabel(signer)}</bdi>
      </summary>
      <dl className="attest-signer-detail" data-testid="attest-signer-detail">
        {signer.instance !== '' && (
          <div>
            <dt className="mono">instance</dt>
            <dd className="mono">
              <bdi>{signer.instance}</bdi>
            </dd>
          </div>
        )}
        {signer.issuer !== '' && (
          <div>
            <dt className="mono">issuer</dt>
            <dd className="mono">
              <bdi>{signer.issuer}</bdi> <CopyButton value={signer.issuer} subject="signer issuer" />
            </dd>
          </div>
        )}
        <div>
          <dt className="mono">identity</dt>
          <dd className="mono">
            <bdi>{signer.identity}</bdi> <CopyButton value={signer.identity} subject="signer identity" />
          </dd>
        </div>
      </dl>
    </details>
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
 * drawn the way the provenance rows draw the content hash and carrying the
 * same copy control, because it is the value a reader compares against the
 * subject of a bundle they downloaded. */
function PackageDigest({ digest }: { digest: string }) {
  return (
    <dl className="rail-facts">
      <div className="rail-fact rail-hash-fact">
        <dt className="mono">package</dt>
        <dd className="mono rail-hash" title={digest} data-testid="attest-package">
          <ContentHash hash={digest} />
          <CopyButton value={digest} subject="Package digest" />
        </dd>
      </div>
    </dl>
  );
}

/** VerifyCommand is the command that checks the registry's claim on the
 * reader's machine, under the reader's own consumer trust policy. It takes
 * the artifact ID alone, because `podium verify` reads the version the
 * registry serves by default and accepts no pin. */
function VerifyCommand({ id, latest }: { id: string; latest: string }) {
  const command = `podium verify ${id}`;
  return (
    <div className="attest-verify" data-testid="attest-verify">
      <p className="quiet">Check it yourself</p>
      <p className="attest-command">
        <code>{command}</code> <CopyButton value={command} subject="podium verify command" />
      </p>
      {latest !== '' && (
        <p className="quiet attest-note">The command checks the latest version, {formatVersion(latest)}.</p>
      )}
    </div>
  );
}
