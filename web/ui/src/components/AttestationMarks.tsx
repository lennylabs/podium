// The attestation marks: the outcome badge and its short form. They are the
// only filled marks the attestation design draws. Everything around them,
// such as the attestation lines of the viewer's Authorship section, takes its
// structure from type, spacing, and hairlines, so the outcome is the one
// thing on the rail that reads as a box.
//
// The badge states the registry's claim and never the page's own: the
// browser verifies nothing (§13.10). A positive outcome therefore names who
// verified it and when, "Verified by this registry at ingest", rather than
// standing as a bare check mark a reader would take for a check this page
// ran.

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
