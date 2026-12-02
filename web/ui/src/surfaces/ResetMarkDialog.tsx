// The confirmation of a §4.7.11 mark reset. A reset is the one layer write
// that makes the registry accept content it refused: the next ingest accepts
// a signed state older than the one already accepted. It therefore carries
// the strongest confirmation the panel draws. It names that risk, states that
// the audit log records the reset under the caller's name, and holds its
// press until the reader has typed the layer's ID.
//
// The reset travels on the reingest request (§7.3.1), so the dialog sends a
// reingest that carries reset_attestation_mark and to_commit, and the row's
// own reingest state is the state of that request. The dialog reads that
// state while it is open: it states the wait, a refusal, and a freeze window
// in place, and it closes on the response, which the row presents as the
// result of a reingest. A reader who closes the dialog while the request is
// open leaves the row to present whatever the request returns.
//
// Spec: §13.10, §4.7.11 (Mark reset), §7.3.1

import { useId, useState } from 'react';

import type { BreakGlass, LayerRecord, MarkReset } from '../api';
import { ApiError } from '../api';
import { constraintOf, isAttestationCode } from '../attestation';
import { FailureStatement } from '../components/AttestationMarks';
import { Modal } from '../components/primitives';
import { layerAttestationTroubleshootingHref } from '../docs';
import type { ReingestState } from './ReingestControl';
import { BreakGlassFields, resetOf, RunningClock, useBreakGlass } from './ReingestControl';
import { answersLineage, fullCommitName } from './trustfacts';

/** preClaimRefusal reports whether a refusal is one the registry answers
 * before the cycle claims the layer, which applies no reset. The reingest
 * endpoint checks the request, the caller's authority, and the commit before
 * it claims the layer; every later failure follows the claim, and the claim
 * is the write that applies the reset (§4.7.11). */
function preClaimRefusal(error: unknown): boolean {
  return error instanceof ApiError && (error.code === 'registry.invalid_argument' || error.code.startsWith('auth.'));
}

/** ResetRefusal states a refused reset request the way the panel states
 * every failure: a sentence, then the code linked to the troubleshooting
 * section. An attestation code takes its own sentence and keeps the
 * registry's message under it. Any other code is a refusal of the request,
 * whose message is the sentence. A last line states whether the reset was
 * applied, which turns on whether the refusal came before the cycle claimed
 * the layer. */
function ResetRefusal({ error }: { error: unknown }) {
  const envelope = error instanceof ApiError ? error : null;
  const code = envelope?.label ?? 'registry.unavailable';
  const message = envelope !== null ? envelope.message : String(error);
  const attestation = envelope !== null && isAttestationCode(envelope.code);
  return (
    <div className="reset-refusal" role="alert" data-testid="reset-refusal">
      <FailureStatement
        code={code}
        constraint={constraintOf(envelope?.details)}
        href={layerAttestationTroubleshootingHref}
        sentence={attestation ? undefined : message}
      />
      {attestation && <p className="quiet">{message}</p>}
      <p className="quiet" data-testid="reset-refusal-applied">
        {preClaimRefusal(error)
          ? 'The registry refused the request before it claimed the layer, so it applied no reset.'
          : "The registry applies the reset when the cycle claims the layer, so a cycle that failed after its claim leaves the reset applied. The layer's last check shows the record."}
      </p>
    </div>
  );
}

/** ResetMarkDialog is the confirmation. `state` is the row's reingest state,
 * which belongs to this dialog's request only while it carries a reset. */
export function ResetMarkDialog({
  layer,
  state,
  readOnly,
  onSubmit,
  onClose,
}: {
  layer: Pick<LayerRecord, 'id' | 'source_type'>;
  state: ReingestState;
  readOnly: boolean;
  onSubmit: (reset: MarkReset, breakGlass?: BreakGlass) => void;
  /** onClose leaves the dialog. While the request is open it abandons the
   * wait alone, because the registry runs the cycle to its end. */
  onClose: () => void;
}) {
  const [commit, setCommit] = useState('');
  const [typed, setTyped] = useState('');
  const override = useBreakGlass();
  const commitID = useId();
  const commitHelpID = useId();
  const commitErrorID = useId();
  const holdID = useId();
  const lineage = answersLineage(layer);
  const ours = resetOf(state) !== undefined;
  const running = ours && state.kind === 'running';
  const frozen = ours && state.kind === 'frozen' ? state.error : null;
  const refusal = ours && (state.kind === 'refused' || state.kind === 'rejected') ? state.error : null;
  // A pasted commit or ID often carries a trailing space or newline that the
  // field does not show, so both are compared with their edges trimmed. The
  // trimmed value still has to be the whole commit name or the whole ID.
  const toCommit = lineage ? commit.trim() : '';
  const commitInvalid = toCommit !== '' && !fullCommitName(toCommit);
  const entered = typed.trim();
  const held = entered !== layer.id;
  // The hold is stated once the reader has typed something that does not
  // match, so the dialog does not open on a sentence in the refusal colour.
  const stated = held && entered !== '';
  const ready = !held && !commitInvalid && !running && !readOnly && (frozen === null || override.value !== null);
  const submit = () => {
    if (!ready) {
      return;
    }
    onSubmit({ toCommit }, frozen !== null && override.value !== null ? override.value : undefined);
  };
  return (
    <Modal title={`Reset the attestation mark of ${layer.id}?`} onClose={onClose}>
      <div className="modal-body reset-mark">
        <p className="reset-risk" data-testid="reset-risk">
          <strong>The next ingest accepts a signed state older than the one already accepted.</strong> Do this only to
          roll the layer back on purpose. The audit log records the reset under your name.
        </p>
        {lineage ? (
          // The help and the error sit beside the label rather than inside
          // it, so the field's accessible name is the label alone and the
          // two are announced as its description.
          <div className="field">
            <label className="label" htmlFor={commitID}>
              Accept from commit (optional, full hex)
            </label>
            <input
              id={commitID}
              type="text"
              className="mono"
              value={commit}
              disabled={running}
              autoComplete="off"
              spellCheck={false}
              aria-invalid={commitInvalid ? true : undefined}
              aria-describedby={commitInvalid ? `${commitErrorID} ${commitHelpID}` : commitHelpID}
              onChange={(event) => {
                setCommit(event.target.value);
              }}
            />
            {commitInvalid && (
              <span className="field-note attest-fail" id={commitErrorID} data-testid="reset-commit-error">
                Enter the whole commit name: 40 or 64 lowercase hexadecimal characters.
              </span>
            )}
            <span className="field-note quiet" id={commitHelpID}>
              The next ingest accepts only a signed commit that equals this one or descends from it. Leave it empty to
              accept any signed state.
            </span>
          </div>
        ) : (
          <p className="field-note quiet" data-testid="reset-no-commit">
            A {layer.source_type} layer has no commit history the registry can query, so the reset cannot name a
            commit. The next ingest accepts any signed state.
          </p>
        )}
        <label className="field">
          <span className="label">Type {layer.id} to confirm</span>
          <input
            type="text"
            value={typed}
            disabled={running}
            autoComplete="off"
            spellCheck={false}
            aria-invalid={stated ? true : undefined}
            aria-describedby={stated ? holdID : undefined}
            onChange={(event) => {
              setTyped(event.target.value);
            }}
            // Enter commits only on the match the button gates on, so it
            // cannot send the reset from a half-typed ID.
            onKeyDown={(event) => {
              if (event.key === 'Enter') {
                submit();
              }
            }}
          />
        </label>
        {frozen !== null && (
          <div className="reset-frozen" role="alert" data-testid="reset-frozen">
            <FailureStatement
              code={frozen.label}
              href={layerAttestationTroubleshootingHref}
              sentence="A freeze window is open, so the registry applied no reset."
            />
            <p className="quiet">{frozen.message}</p>
            <p>
              Resetting now overrides the window. The override takes a justification and two distinct approvers, and
              the audit log records it.
            </p>
            <BreakGlassFields override={override} />
          </div>
        )}
        {refusal !== null && <ResetRefusal error={refusal} />}
        {running && state.kind === 'running' && (
          <p className="loading" role="status" data-testid="reset-running">
            <span className="spinner" aria-hidden="true" />
            Resetting the mark and reingesting {layer.id} for <RunningClock startedAt={state.startedAt} />. The
            registry runs the whole pipeline before it answers.
          </p>
        )}
      </div>
      <div className="modal-foot">
        {stated && (
          <span className="modal-foot-note modal-foot-hold" id={holdID} data-testid="reset-foot-note">
            Type the layer ID to confirm the reset.
          </span>
        )}
        {/* While the request is open the dialog cannot cancel it, because the
            registry runs the cycle to its end, so the control says what it
            does. */}
        <button type="button" onClick={onClose}>
          {running ? 'Stop waiting' : 'Cancel'}
        </button>
        <button
          type="button"
          className="button danger"
          disabled={!ready}
          aria-describedby={stated ? holdID : undefined}
          onClick={submit}
        >
          {frozen !== null ? 'Reset and reingest during the freeze' : 'Reset and reingest'}
        </button>
      </div>
    </Modal>
  );
}
