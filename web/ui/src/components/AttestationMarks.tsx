// The attestation marks: the outcome badge and its short form, the trust
// mode, and the failure statement. The outcome badge is the only filled mark
// the attestation design draws. Everything around it, such as the attestation
// lines of the viewer's Authorship section and the layer panel's Trust
// column, takes its structure from type, spacing, and hairlines, so the
// outcome is the one thing that reads as a box. The trust mode is plain mono
// text with a state dot, so a column of layers reads as text rather than as a
// column of pills, and a failure is a sentence with its code under it rather
// than a box. The words come from ../attestation, so a failure reads the same
// on every surface that states it.
//
// A mark states the registry's claim and never the page's own: the browser
// verifies nothing (§13.10). A positive outcome therefore names who verified
// it and when, "Verified by this registry at ingest", rather than standing as
// a bare check mark a reader would take for a check this page ran.

import type { ReactNode } from 'react';

import type { AttestationOutcome } from '../api';
import { bounded, escapeControls, failureSentence } from '../attestation';

/** OutcomeName is the outcome a badge states. `not_evaluated` is the outcome
 * of a response that carries no `attestation_outcome` member (§7.2). */
export type OutcomeName = 'verified' | 'failed' | 'not_evaluated';

/** outcomeName reads the served outcome member. An absent member is
 * `not_evaluated`. A value other than the two §7.2 names is read as not
 * evaluated too rather than as either of them, because a mark that states a
 * verification the registry did not report is the one error this badge must
 * not make. */
export function outcomeName(outcome: string | undefined): OutcomeName {
  return outcome === 'verified' || outcome === 'failed' ? outcome : 'not_evaluated';
}

// The text of each outcome, in the full form a page about one artifact draws
// and the short form a row in a list draws. A row has no room for the
// sentence, and the short form keeps the word that says what was checked.
const fullText: Record<OutcomeName, string> = {
  verified: 'Verified by this registry at ingest',
  failed: 'Attestation failed',
  not_evaluated: 'Not checked',
};

const shortText: Record<OutcomeName, string> = {
  verified: 'Verified at ingest',
  failed: 'Failed',
  not_evaluated: 'Not checked',
};

// The glyph leads the full form so the outcome reads before its words do. It
// is hidden from assistive technology, which reads the words.
const glyph: Record<OutcomeName, string> = {
  verified: '✓',
  failed: '✕',
  not_evaluated: '–',
};

/**
 * OutcomeBadge draws a served attestation outcome. The verified badge takes
 * the ok tone, the failed badge the danger tone, and the unchecked badge the
 * neutral chip, so an unchecked artifact reads as neither good nor bad. The
 * short form drops the glyph and the sentence for a row in a list.
 *
 * Spec: §13.10, §7.2
 */
export function OutcomeBadge({ outcome, short = false }: { outcome: OutcomeName; short?: boolean }) {
  const classes = ['outcome-badge', `outcome-badge-${outcome}`];
  if (short) {
    classes.push('outcome-badge-short');
  }
  return (
    <span className={classes.join(' ')} data-outcome={outcome}>
      {!short && <span aria-hidden="true">{glyph[outcome]}</span>}
      {short ? shortText[outcome] : fullText[outcome]}
    </span>
  );
}

/**
 * RowOutcome is the outcome mark of an artifact row in a list: the search
 * results and the domain browser's rows, which read the outcome from the
 * result or the notable entry. It draws the short badge for a verified or a
 * failed outcome and nothing for an unchecked one, because a list where most
 * rows carry "Not checked" buries the two outcomes a reader scans for.
 *
 * The short form drops the word that says what was checked, so the full form
 * is on the mark's title and leads it for assistive technology. A failed
 * outcome adds the sentence of its failure and its code to the title; the
 * artifact viewer states them in full, linked to the troubleshooting page.
 *
 * Spec: §13.10, §7.2
 */
export function RowOutcome({ outcome }: { outcome: AttestationOutcome | undefined }) {
  const name = outcomeName(outcome?.outcome);
  if (name === 'not_evaluated') {
    return null;
  }
  const failure = outcome?.failure;
  const title =
    name === 'failed'
      ? [
          fullText.failed,
          failureSentence(failure?.code ?? '', failure?.constraint ?? ''),
          failure?.code === undefined || failure.code === '' ? '' : escapeControls(failure.code),
        ]
          .filter((part) => part !== '')
          .join('\n')
      : fullText.verified;
  return (
    <span className="row-outcome" title={title} data-testid="row-outcome">
      <span className="assistive-only">Attestation: </span>
      <OutcomeBadge outcome={name} short />
    </span>
  );
}

/** BoundedValue draws one value from a response or a certificate as its own
 * bidirectional run, with each control character escaped and its length
 * bounded, and the whole escaped value on its title where the drawn text
 * differs from it. `full` is the value the title carries where it is not the
 * drawn one, such as the predicate type behind the name a predicate is drawn
 * by. A `bdi` keeps a value from reordering the text around it, and the
 * escape keeps a control inside the value from reordering the value itself,
 * so both are needed (§4.7.11, Reported strings). */
export function BoundedValue({
  text,
  full = text,
  className,
}: {
  text: string;
  full?: string;
  className?: string;
}) {
  const shown = bounded(escapeControls(text));
  const whole = escapeControls(full);
  return (
    <bdi className={className} title={shown === whole ? undefined : whole}>
      {shown}
    </bdi>
  );
}

/** defaultModeNote is what an empty trust_mode means. The layer read does not
 * report what it resolves to, so the mark states the rule rather than a mode
 * the response did not carry (§4.7.11). */
export const defaultModeNote =
  'The mode is empty, so it resolves to the stricter of the tenant trust floor and the registry default.';

/** TrustModeMark is a §4.7.11 trust mode as plain mono text with a dot whose
 * tone names the state: none is neutral, warn is the accent, and require is
 * the success tone. An empty mode is drawn as `default` with the rule it
 * resolves by on its title, and a stored value outside the three is drawn as
 * it stands with the neutral dot, because the registry refuses a policy that
 * holds one and the mark reports what the record carries. */
export function TrustModeMark({ mode, testID = 'trust-mode' }: { mode: string | undefined; testID?: string }) {
  const stored = mode ?? '';
  const tone = stored === 'warn' || stored === 'require' ? stored : 'none';
  return (
    <span
      className={`trust-mode trust-mode-${tone}`}
      data-testid={testID}
      title={stored === '' ? defaultModeNote : undefined}
    >
      {stored === '' ? 'default' : escapeControls(stored)}
    </span>
  );
}

/**
 * FailureStatement states a failed check as a sentence first and the code
 * under it in smaller type. The sentence names the cause in the reader's
 * terms and carries the danger tone, and the code is what the troubleshooting
 * page, the error-code reference, and the CLI index the fix by, so it links
 * to the section of that page for the place the code appears. The constraint
 * follows the code, because one code covers causes with different fixes, and
 * the requirement position follows that, counted from zero as the registry
 * and `podium artifact show` count it. `children` carries what a surface adds
 * to the code line, such as when the check ran. A failure that names no code,
 * such as a failed outcome served without its failure object, states the
 * sentence alone.
 *
 * The artifact viewer's Authorship section, the layer panel's trust detail,
 * and its reingest result all draw a failure through it, so the three state
 * one failure the same way. The layer dialogs' Trust section draws a refused
 * policy through it too, and passes `sentence` with the refusal's own text,
 * because a policy refusal names the member and the rule it broke rather
 * than a cause the table of attestation sentences holds.
 *
 * Spec: §13.10
 */
export function FailureStatement({
  code,
  constraint = '',
  requirement,
  href,
  sentence,
  children,
}: {
  code: string;
  constraint?: string;
  requirement?: number;
  /** href is the troubleshooting section for the place the code appears. */
  href: string;
  /** sentence replaces the attestation sentence for a failure whose code is
   * no attestation check, such as a refused request or a refused trust
   * policy, whose own message is the sentence that states it. */
  sentence?: string;
  children?: ReactNode;
}) {
  return (
    <div className="attest-reason" data-testid="attest-failure">
      <p className="attest-fail">{sentence ?? failureSentence(code, constraint)}</p>
      {code !== '' && (
        <p className="attest-code">
          <a className="mono" href={href} target="_blank" rel="noreferrer">
            {escapeControls(code)}
          </a>
          {constraint !== '' && <span className="mono"> · {escapeControls(constraint)}</span>}
          {requirement !== undefined && (
            <span
              className="mono"
              title="The position of the requirement in the layer’s trust_requirements, counted from zero."
            >
              {' '}
              · requirement {requirement}
            </span>
          )}
          {children}
        </p>
      )}
    </div>
  );
}
