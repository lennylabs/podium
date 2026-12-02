// The marks every surface draws for author attestation. The trust mode is
// plain mono text with a state dot rather than a filled badge, so a column of
// layers reads as text rather than as a column of pills, and a failure is a
// sentence in the danger tone with its code under it rather than a box. Only
// an outcome badge carries a fill. The words come from ../attestation, so a
// failure reads the same on every surface that states it.

import type { ReactNode } from 'react';

import { escapeControls, failureSentence, troubleshootingHref } from '../attestation';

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
export function TrustModeMark({ mode }: { mode: string | undefined }) {
  const stored = mode ?? '';
  const tone = stored === 'warn' || stored === 'require' ? stored : 'none';
  return (
    <span
      className={`trust-mode trust-mode-${tone}`}
      data-testid="trust-mode"
      title={stored === '' ? defaultModeNote : undefined}
    >
      {stored === '' ? 'default' : escapeControls(stored)}
    </span>
  );
}

/** AttestationFailure states a failed check as a sentence first and the code
 * under it in smaller type. The sentence names the cause in the reader's
 * terms, and the code is what the troubleshooting page, the error-code
 * reference, and the CLI all index the fix by, so it links to that page. The
 * constraint follows the code, because one code covers causes with different
 * fixes. `children` carries what the surface adds to the code line, such as
 * when the check ran. */
export function AttestationFailure({
  code,
  constraint,
  href = troubleshootingHref,
  children,
}: {
  code: string;
  constraint: string;
  /** href is the troubleshooting section for the place the code appears. */
  href?: string;
  children?: ReactNode;
}) {
  return (
    <div className="attest-reason" data-testid="attestation-failure">
      <span className="attest-fail">{failureSentence(code, constraint)}</span>
      <span className="attest-code">
        <a href={href} target="_blank" rel="noreferrer">
          {escapeControls(code)}
        </a>
        {constraint !== '' && <> · {escapeControls(constraint)}</>}
        {children}
      </span>
    </div>
  );
}
