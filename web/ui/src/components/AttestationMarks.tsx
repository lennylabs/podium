// The attestation marks: the outcome badge, the row outcome mark, the trust
// mode, and the failure statement. The outcome badge is the only filled mark
// the attestation design draws. Everything around it, such as the attestation
// lines of the viewer's Attestations tab and the layer panel's Trust column,
// takes its structure from type, spacing, and hairlines, so the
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
import { TooltipButton } from './Tooltip';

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

// The rail's form keeps the full form's glyph and its words for a failure
// and an unchecked version, and states a verification in the row's words.
const railText: Record<OutcomeName, string> = {
  verified: 'Verified at ingest',
  failed: 'Attestation failed',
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
export function OutcomeBadge({
  outcome,
  short = false,
  rail = false,
}: {
  outcome: OutcomeName;
  short?: boolean;
  /** rail is the form the viewer's rail draws: the glyph and the shorter
   * words of a verified outcome, which the rail's width holds on one line.
   * The tab beside it states the outcome in full. */
  rail?: boolean;
}) {
  const classes = ['outcome-badge', `outcome-badge-${outcome}`];
  if (short) {
    classes.push('outcome-badge-short');
  }
  let text = fullText[outcome];
  if (short) {
    text = shortText[outcome];
  } else if (rail) {
    text = railText[outcome];
  }
  return (
    <span className={classes.join(' ')} data-outcome={outcome}>
      {!short && <span aria-hidden="true">{glyph[outcome]}</span>}
      {text}
    </span>
  );
}

/**
 * RowOutcome is the outcome mark of an artifact row in a list: the search
 * results, the domain browser's rows, the curated rows, and the compact
 * table, which read the outcome from the result or the notable entry. A
 * verified outcome is a shield holding a tick, and a failed one a shield
 * holding a cross followed by the word "Failed", so the two differ in shape
 * and in text as well as in colour, and a failure stands out in a list of
 * verified rows while the common case stays quiet. An unchecked version
 * draws nothing, because a list where most rows carry "Not checked" buries
 * the two outcomes a reader scans for.
 *
 * The mark is a control in the focus order whose accessible name is the
 * outcome, and its tooltip, which is its accessible description, says what
 * the outcome means. The tooltip's bold head repeats the name for the eye and
 * stands outside the description, so a screen reader hears the outcome once
 * and then its sentence: for a verified outcome, that the registry checked the
 * version at ingest, and for a failed one the sentence of the failure and
 * its code. The artifact viewer's Attestations tab states them in full,
 * linked to the troubleshooting page. The code comes from the registry, so it
 * is escaped, bounded, and isolated as every other served value is.
 *
 * Spec: §13.10 (Search, Domain browser), §7.2
 */
export function RowOutcome({ outcome }: { outcome: AttestationOutcome | undefined }) {
  const name = outcomeName(outcome?.outcome);
  if (name === 'not_evaluated') {
    return null;
  }
  if (name === 'verified') {
    return (
      <TooltipButton
        className="outcome-mark outcome-mark-verified"
        label={shortText.verified}
        testID="row-outcome"
        head={shortText.verified}
        description="The registry checked this version against its layer’s trust policy when it ingested it."
      >
        <ShieldMark kind="verified" />
      </TooltipButton>
    );
  }
  const code = outcome?.failure?.code ?? '';
  return (
    <TooltipButton
      className="outcome-mark outcome-mark-failed"
      label={fullText.failed}
      testID="row-outcome"
      head={fullText.failed}
      description={
        <>
          {failureSentence(code, outcome?.failure?.constraint ?? '')}
          {code !== '' && (
            <>
              {' '}
              <BoundedValue text={code} className="mono tooltip-code" />
            </>
          )}
        </>
      }
    >
      <ShieldMark kind="failed" />
      <span className="outcome-mark-word" aria-hidden="true">
        {shortText.failed}
      </span>
    </TooltipButton>
  );
}

/**
 * OptionOutcome is the outcome mark of a row in a listbox, such as the version
 * control's list. It draws the icon and the word of the row mark, RowOutcome,
 * for the same outcome, and it is no control: the listbox keeps the focus in
 * its text box, so the mark is hidden from assistive technology and the row
 * adds optionOutcomeName to its own accessible name instead. An unchecked
 * version draws nothing, as RowOutcome draws nothing for it.
 *
 * Spec: §13.10 (Artifact viewer), §7.2
 */
export function OptionOutcome({ outcome }: { outcome: AttestationOutcome | undefined }) {
  const name = outcomeName(outcome?.outcome);
  if (name === 'not_evaluated') {
    return null;
  }
  return (
    <span className={`outcome-mark outcome-mark-${name}`} aria-hidden="true" data-testid="option-outcome">
      <ShieldMark kind={name} />
      {name === 'failed' && <span className="outcome-mark-word">{shortText.failed}</span>}
    </span>
  );
}

/** optionOutcomeName is the outcome as a listbox row's accessible name states
 * it, the name RowOutcome gives the same outcome, and the empty string for an
 * unchecked version. */
export function optionOutcomeName(outcome: AttestationOutcome | undefined): string {
  const name = outcomeName(outcome?.outcome);
  if (name === 'not_evaluated') {
    return '';
  }
  return name === 'verified' ? shortText.verified : fullText.failed;
}

/** ShieldMark is the shield a row's outcome mark draws, holding a tick for a
 * verified outcome and a cross for a failed one. It is drawn rather than
 * typed, takes its colour from the mark, and is hidden from assistive
 * technology, which reads the mark's name. */
function ShieldMark({ kind }: { kind: 'verified' | 'failed' }) {
  return (
    <svg
      className="outcome-shield"
      width="16"
      height="16"
      viewBox="0 0 16 16"
      fill="none"
      stroke="currentColor"
      strokeWidth="1.5"
      strokeLinejoin="round"
      strokeLinecap="round"
      aria-hidden="true"
      focusable="false"
    >
      <path d="M8 1.5 13.5 3.5v4c0 3.4-2.3 5.9-5.5 7-3.2-1.1-5.5-3.6-5.5-7v-4Z" />
      {kind === 'verified' ? <path d="m5.6 8 1.7 1.7 3.2-3.4" /> : <path d="m6.2 6.2 3.6 3.6m0-3.6-3.6 3.6" />}
    </svg>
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
 * The artifact viewer's Attestations tab, the layer panel's trust detail,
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
