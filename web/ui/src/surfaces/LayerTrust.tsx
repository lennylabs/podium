// A layer's trust policy and attestation record on the layer panel: the
// Trust column's cell, the trust detail a row opens, and the attestation part
// of a reingest result. Every value is what the §7.3.1 layer object or the
// reingest response carried; the panel verifies no attestation itself and
// states the record the registry wrote (§13.10).
//
// Structure comes from type, spacing, and hairlines. The mode is mono text
// with a dot, a failure is text in the danger tone, and nothing here draws a
// box: on a table of layers a column of pills read as decoration rather than
// as the one fact per row the column carries.

import type { IngestSummary, LayerRecord, LayerVisibility, TrustSigner } from '../api';
import {
  bounded,
  constraintOf,
  escapeControls,
  failureKey,
  failureSentence,
  predicateName,
  signerLine,
} from '../attestation';
import { FailureStatement, TrustModeMark } from '../components/AttestationMarks';
import { layerAttestationTroubleshootingHref } from '../docs';
import { since } from '../time';
import { visibilitySummary } from './layerfacts';
import {
  attestationDrops,
  commitHref,
  failedCheck,
  nextStep,
  requirementRole,
  roleText,
  stepNamesReset,
} from './trustfacts';

/** ResetOffer is the mark reset control the trust detail draws beside a next
 * step that names the reset. The row passes it only where the §13.10 rule
 * admits the caller on the layer's reingest, and a caller it does not admit
 * reads the command in the step alone. */
export interface ResetOffer {
  onOpen: () => void;
  /** disabled is the §13.2.1 read-only marker, which disables the control
   * the rule leaves present. */
  disabled: boolean;
}

/** TrustCell is the Trust column's cell. The column header names the fact,
 * so the cell holds the mode alone, with no prefix. A failed last check adds
 * one line in the danger tone with the code on its title; the sentence and
 * the next step are in the detail, which the cell opens, because a column
 * this narrow holds a state and not an explanation.
 *
 * The cell is the disclosure for the detail. The mode is the summary of what
 * the detail expands, so the reader presses the fact they want explained, and
 * the row keeps its one action and its overflow control in the actions
 * column. */
export function TrustCell({
  layer,
  open,
  detailID,
  onToggle,
}: {
  layer: LayerRecord;
  open: boolean;
  detailID: string;
  onToggle: () => void;
}) {
  const status = layer.attestation_status ?? '';
  return (
    <button
      type="button"
      className="trust-toggle"
      aria-expanded={open}
      aria-controls={open ? detailID : undefined}
      aria-label={`Trust of ${layer.id}: ${trustSummary(layer)}`}
      onClick={onToggle}
    >
      <span className="trust-cell">
        <TrustModeMark mode={layer.trust_mode} />
        {failedCheck(layer) && (
          <span className="attest-fail trust-cell-fail" title={escapeControls(status)} data-testid="trust-failed">
            Last check failed
          </span>
        )}
      </span>
      <span className="trust-caret" aria-hidden="true">
        {open ? '▾' : '▸'}
      </span>
    </button>
  );
}

/** NarrowTrust repeats the Trust cell's marks under the layer name, where a
 * table narrower than its floor scrolls the Trust column out of view behind
 * the pinned actions: at a phone's width a row showed its name and its
 * controls and nothing of its trust mode or a failed check. The stylesheet
 * draws it only while the table's container is narrow. It is hidden from
 * assistive technology, because the Trust cell it repeats stays in the
 * table's reading order at every width.
 *
 * Spec: §13.10 (Layer panel) */
export function NarrowTrust({ layer }: { layer: LayerRecord }) {
  const status = layer.attestation_status ?? '';
  return (
    <div className="layer-trust-narrow" aria-hidden="true" data-testid="layer-trust-narrow">
      <TrustModeMark mode={layer.trust_mode} testID="trust-mode-narrow" />
      {failedCheck(layer) && (
        <span className="attest-fail trust-cell-fail" title={escapeControls(status)}>
          Last check failed
        </span>
      )}
    </div>
  );
}

/** trustSummary is the cell as one phrase, which is what the disclosure is
 * announced as. The control's own text is a mode word and a failure line set
 * apart by layout, and read out together they run into one another. */
function trustSummary(layer: LayerRecord): string {
  const mode = layer.trust_mode ?? '';
  const named = mode === '' ? 'default mode' : `mode ${mode}`;
  return failedCheck(layer) ? `${named}, last check failed` : named;
}

/** LayerTrustDetail is the trust detail a row opens: the trust policy on one
 * side, and the last check with the visibility of a path-bootstrapped layer
 * on the other. */
export function LayerTrustDetail({ layer, id, reset }: { layer: LayerRecord; id: string; reset?: ResetOffer }) {
  return (
    <section className="trust-detail" id={id} aria-label={`Trust detail for ${layer.id}`}>
      <TrustPolicy layer={layer} />
      <div className="trust-detail-col">
        <LastCheck layer={layer} reset={reset} />
        <PendingVisibility layer={layer} />
      </div>
    </section>
  );
}

/** TrustPolicy states the mode, the required types, and one entry per
 * requirement, each entry set off by a hairline. A requirement carries no
 * name in the policy, so an entry leads with its role, which is what the
 * reader compares across entries: which one covers the layer and which one a
 * missing bundle does not fail. */
function TrustPolicy({ layer }: { layer: LayerRecord }) {
  const requirements = layer.trust_requirements ?? [];
  const types = layer.trust_require_types ?? [];
  return (
    <div className="trust-detail-col" data-testid="trust-policy">
      <p className="label">Trust policy</p>
      <dl className="rail-facts">
        <div className="rail-fact">
          <dt className="mono">mode</dt>
          <dd>
            <TrustModeMark mode={layer.trust_mode} />
          </dd>
        </div>
        <div className="rail-fact">
          <dt className="mono">required types</dt>
          <dd className="mono">{types.length === 0 ? 'none' : types.map(escapeControls).join(', ')}</dd>
        </div>
        {(layer.trust_layer_root ?? '') !== '' && (
          <div className="rail-fact">
            <dt className="mono">layer root</dt>
            <dd className="mono">{escapeControls(layer.trust_layer_root ?? '')}</dd>
          </div>
        )}
      </dl>
      {/* Spec: §4.7.11 (Policy rules). The registry refuses a policy that
          lists required types under mode none, so this is a row the rules
          did not check, such as one an earlier release stored. The types
          read as enforced beside a mode that enforces nothing, so the detail
          says they are not. */}
      {layer.trust_mode === 'none' && types.length > 0 && (
        <p className="quiet trust-note" data-testid="trust-types-inert">
          Required types have no effect while the mode is none.
        </p>
      )}
      {requirements.length === 0 ? (
        <p className="quiet trust-note">No requirement is set.</p>
      ) : (
        <ul className="trust-reqs" aria-label="Requirements">
          {requirements.map((requirement, index) => (
            <li key={index} data-testid="trust-requirement">
              {/* Spec: §4.7.11. The registry names a requirement by its
                  position in trust_requirements counted from zero, in
                  details.requirement and in its messages, so the entry is
                  numbered the same way and a reader comparing it with a
                  failure reads one number for one requirement. */}
              <strong title="Its position in the policy, counted from zero">Requirement {index}</strong>
              <span className="trust-req-role">
                {roleText[requirementRole(requirements, index)]} · <PredicateText type={requirement.predicate_type} />
              </span>
              {(requirement.signers ?? []).map((signer, at) => (
                <SignerText key={at} signer={signer} position={at} />
              ))}
            </li>
          ))}
        </ul>
      )}
    </div>
  );
}

/** PredicateText states a requirement's predicate type, isolated as its own
 * bidirectional run and bounded in length, with the whole type on its title.
 * The type is set by whoever writes the policy, so it is a string the panel
 * draws without trusting its length or its direction. */
function PredicateText({ type }: { type: string | undefined }) {
  const text = escapeControls(predicateName(type));
  return (
    <bdi title={text} data-testid="trust-predicate">
      {bounded(text)}
    </bdi>
  );
}

/** signerFacts are the members of a signer its expanded detail states, in
 * the order a reader compares them with a certificate. */
const signerFacts: [keyof TrustSigner, string][] = [
  ['issuer', 'issuer'],
  ['identity', 'identity'],
  ['source_repository', 'source repository'],
  ['source_repository_owner', 'source owner'],
  ['source_repository_id', 'source repository ID'],
  ['source_repository_owner_id', 'source owner ID'],
  ['source_repository_ref', 'source ref'],
  ['instance', 'instance'],
  ['public_key', 'public key'],
];

/** SignerText states one signer under the short-form rule of signerLine, as
 * a disclosure whose summary is the signer's position and its label and whose
 * body is every member the signer names, whole. The position counts from
 * zero within the requirement's signers, as the trust floor page and
 * `podium layer show` count it, so a reason such as "Signer 2 of requirement
 * 0" leads to one entry here (§7.3.1, Trust floor read). The full issuer and identity are on the summary's
 * title as well, and the body is what a keyboard or touch reader reaches and
 * copies, because a title is only on hover. Each drawn value is isolated as
 * its own bidirectional run. A binding that widens the signer to any source
 * or any ref is stated beside the label, because it is the part of the policy
 * that admits more than the identity suggests. */
function SignerText({ signer, position }: { signer: TrustSigner; position: number }) {
  const line = signerLine(signer);
  const widened = [signer.any_source === true ? 'any source' : '', signer.any_ref === true ? 'any ref' : ''].filter(
    (part) => part !== '',
  );
  return (
    <details className="trust-signer" data-testid="trust-signer">
      <summary title={line.full}>
        <span className="trust-signer-pos" title="Its position in the requirement's signers, counted from zero">
          Signer {position}
        </span>
        {': '}
        <bdi data-testid="trust-signer-label">{line.label}</bdi>
        {widened.length > 0 && <span className="quiet"> ({widened.join(', ')})</span>}
      </summary>
      <dl className="rail-facts trust-signer-facts">
        {signerFacts
          .filter(([member]) => typeof signer[member] === 'string' && signer[member] !== '')
          .map(([member, label]) => (
            <div className="rail-fact" key={member}>
              <dt className="mono">{label}</dt>
              <dd>
                <bdi>{escapeControls(String(signer[member]))}</bdi>
              </dd>
            </div>
          ))}
      </dl>
    </details>
  );
}

/** LastCheck states the attestation record. A failure leads with its sentence
 * and its code, then the facts the record carries, then the next step that
 * `podium layer show` prints for the same status and constraint. A step that
 * names the mark reset carries the reset control beside its command where the
 * row offers one. */
function LastCheck({ layer, reset }: { layer: LayerRecord; reset?: ResetOffer }) {
  const status = layer.attestation_status ?? '';
  const checkedAt = layer.attestation_checked_at ?? '';
  const commit = layer.attested_commit ?? '';
  const dropped = layer.attestation_dropped ?? 0;
  const constraint = constraintOf(layer.attestation_details);
  // A fetch deadline is keyed by its operation as well, so a snapshot clone
  // that timed out is not stated as a lineage check with a mark to reset.
  const key = failureKey(status, layer.attestation_details);
  const when = checkedAt === '' ? '' : since(checkedAt, Date.now());
  const step = failedCheck(layer) ? nextStep(status, key).replaceAll('<id>', layer.id) : '';
  return (
    <div className="trust-detail-part" data-testid="trust-last-check">
      <p className="label">Last check</p>
      {status === '' && <p className="quiet">No cycle has checked this layer.</p>}
      {status === 'ok' && (
        <p>
          <span className="attest-ok">Passed</span>
          {when !== '' && <span className="quiet" title={checkedAt}> · {when}</span>}
        </p>
      )}
      {failedCheck(layer) && (
        <FailureStatement
          code={status}
          constraint={constraint}
          sentence={failureSentence(status, key)}
          href={layerAttestationTroubleshootingHref}
        >
          {when !== '' && <span title={checkedAt}> · {when}</span>}
        </FailureStatement>
      )}
      {(commit !== '' || dropped > 0) && (
        <dl className="rail-facts">
          {commit !== '' && (
            <div className="rail-fact">
              <dt className="mono">attested commit</dt>
              <dd className="mono">
                <AttestedCommit layer={layer} commit={commit} />
              </dd>
            </div>
          )}
          {dropped > 0 && (
            <div className="rail-fact">
              <dt className="mono">dropped</dt>
              <dd data-testid="trust-dropped">
                {dropped} {dropped === 1 ? 'artifact' : 'artifacts'}{' '}
                <span className="quiet">in the last cycle; a reingest lists each with its code.</span>
              </dd>
            </div>
          )}
        </dl>
      )}
      {step !== '' && (
        // The step is the text `podium layer show` prints, so it stands as
        // its own run, and the control follows it in the same line.
        <p className="trust-note">
          <span data-testid="trust-next-step">{step}</span>
          {reset !== undefined && stepNamesReset(step) && (
            <>
              {' '}
              <button
                type="button"
                className="trust-reset"
                aria-label={`Reset the attestation mark of ${layer.id}`}
                disabled={reset.disabled}
                onClick={reset.onOpen}
              >
                Reset the attestation mark
              </button>
            </>
          )}
        </p>
      )}
      {/* Spec: §7.3.1. Under mode none no cycle writes the record, so a
          record the panel shows there is the one an earlier mode left, and
          `podium layer show` says so in the same words. */}
      {layer.trust_mode === 'none' && status !== '' && (
        <p className="quiet trust-note">No cycle updates this record while the mode is none.</p>
      )}
    </div>
  );
}

/** AttestedCommit links the commit to its page where the layer's source is a
 * repository on a git host the UI can link to, and states it as text
 * otherwise. The short form is drawn and the full name is on the title. */
function AttestedCommit({ layer, commit }: { layer: LayerRecord; commit: string }) {
  const shown = escapeControls(/^[0-9a-f]{12,}$/.test(commit) ? commit.slice(0, 7) : commit);
  const href = commitHref(layer, commit);
  if (href === '') {
    return <span title={escapeControls(commit)}>{shown}</span>;
  }
  return (
    <a href={href} target="_blank" rel="noreferrer" title={commit}>
      {shown}
    </a>
  );
}

/** PendingVisibility states the visibility of a layer that --layer-path
 * bootstraps: the visibility in force with where it was last set from, and a
 * directory visibility that waits for a signed state. Every other layer
 * carries neither member, and its visibility is the row's own column. */
function PendingVisibility({ layer }: { layer: LayerRecord }) {
  const source = layer.visibility_source ?? '';
  const pending = layer.visibility_pending ?? null;
  if (source === '' && pending === null) {
    return null;
  }
  return (
    <div className="trust-detail-part" data-testid="trust-visibility">
      <p className="label">Visibility</p>
      <dl className="rail-facts">
        <div className="rail-fact">
          <dt className="mono">in force</dt>
          <dd>
            {visibilitySummary(layer)}
            {source !== '' && <span className="quiet"> ({escapeControls(source)})</span>}
          </dd>
        </div>
        {pending !== null && (
          <div className="rail-fact">
            <dt className="mono">waiting</dt>
            <dd data-testid="trust-visibility-pending">
              {pendingSummary(layer, pending)} <span className="quiet">until a signed state is accepted</span>
            </dd>
          </div>
        )}
      </dl>
      {pending !== null && (
        <p className="quiet trust-note">
          A wider visibility takes effect when a cycle passes the layer step, or through an update once .layer-config
          holds it.
        </p>
      )}
    </div>
  );
}

/** pendingSummary states the pending visibility in the terms the visibility
 * column uses, by reading it through the same summary as a layer record. */
function pendingSummary(layer: LayerRecord, pending: LayerVisibility): string {
  return visibilitySummary({
    ...layer,
    public: pending.public,
    organization: pending.organization,
    groups: pending.groups,
    users: pending.users,
  });
}

/** ReingestAttestation is the attestation part of a reingest result. The
 * response reports the artifacts the §4.7.11 artifact step dropped among its
 * rejections, with an attestation code, and it carries no outcome for the
 * artifacts it stored, so the section states the drops and the stored count
 * and leaves the outcome of the stored versions to the layer's last check.
 * A layer whose mode is none is checked by no cycle, and the section is
 * absent there. */
export function ReingestAttestation({ summary, mode }: { summary: IngestSummary; mode: string | undefined }) {
  const drops = attestationDrops(summary.rejected ?? []);
  const stored = (summary.accepted ?? 0) + (summary.idempotent ?? 0);
  const resolved = mode ?? '';
  if (resolved === 'none' || (drops.length === 0 && resolved === '')) {
    return null;
  }
  const storedText = `${String(stored)} ${stored === 1 ? 'artifact' : 'artifacts'} stored.`;
  // The drop sentence names the stored count and the drops in one clause, as
  // the design's result reads: "12 artifacts stored, 1 dropped."
  const storedCount = `${String(stored)} ${stored === 1 ? 'artifact' : 'artifacts'}`;
  if (drops.length === 0) {
    return (
      <section className="trust-result" aria-label="Attestation" data-testid="reingest-attestation">
        <p>
          {resolved === 'require' ? (
            <>
              <span className="attest-ok">Passed the attestation checks.</span> {storedText} Each met the layer&apos;s
              trust policy.
            </>
          ) : (
            <>
              <span className="attest-ok">No artifact was dropped for attestation.</span> {storedText} Under{' '}
              <span className="mono">warn</span> a failed check stores the artifact as failed, and the layer&apos;s
              last check states the result of the layer step.
            </>
          )}
        </p>
      </section>
    );
  }
  return (
    <section className="trust-result" aria-label="Attestation" data-testid="reingest-attestation">
      <p>
        <span className="attest-fail">Finished with attestation failures.</span> {storedCount} stored,{' '}
        {drops.length} dropped.
      </p>
      <ul className="trust-drops">
        {drops.map((drop) => (
          <li key={`${drop.artifact_id}:${drop.code}`} data-testid="reingest-drop">
            <span className="mono">{escapeControls(drop.artifact_id)}</span>: dropped.
            <FailureStatement
              code={drop.code}
              constraint={constraintOf(drop.details)}
              requirement={requirementOf(drop.details)}
              href={layerAttestationTroubleshootingHref}
            />
          </li>
        ))}
      </ul>
      {resolved === 'warn' && (
        <p className="quiet trust-note">Under warn, the layer&apos;s last check reports the layer step&apos;s result.</p>
      )}
    </section>
  );
}

/** requirementOf reads which requirement a drop failed from
 * `details.requirement`, the position of the requirement in the policy
 * counted from zero, which the trust detail numbers the same way. A drop
 * whose details carry no position names none. */
function requirementOf(details: Record<string, unknown> | undefined): number | undefined {
  const position = details?.requirement;
  return typeof position === 'number' ? position : undefined;
}
