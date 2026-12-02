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
import { Modal } from '../components/primitives';
import type { ReingestState } from './ReingestControl';
import { BreakGlassFields, ResetRefusal, resetOf, RunningClock, useBreakGlass } from './ReingestControl';
import { answersLineage, fullCommitName } from './trustfacts';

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
  // A refusal carries what the layer record read after it says about the
  // reset, which the panel compared with the record read before the request.
  const refusal =
    ours && (state.kind === 'refused' || state.kind === 'rejected' || state.kind === 'frozen')
      ? { error: state.error as unknown, applied: state.applied ?? 'unknown' }
      : null;
  const sentReset = resetOf(state);
  // A pasted commit often carries a trailing space or newline that the field
  // does not show, so the commit is compared with its edges trimmed; the
  // trimmed value still has to be the whole commit name.
  const toCommit = lineage ? commit.trim() : '';
  const commitInvalid = toCommit !== '' && !fullCommitName(toCommit);
  // The typed ID is compared exactly. The registry stores an ID with edge
  // white space as given, so a trimmed comparison would leave such a layer
  // with no way to confirm its reset.
  const held = typed !== layer.id;
  // The hold is stated once the reader has typed something that does not
  // match, so the dialog does not open on a sentence in the refusal colour.
  const stated = held && typed !== '';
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
        {refusal !== null && sentReset !== undefined && (
          <div
            className={frozen !== null ? 'reset-frozen' : 'reset-refusal'}
            role="alert"
            data-testid={frozen !== null ? 'reset-frozen' : 'reset-refusal'}
          >
            <ResetRefusal error={refusal.error} reset={sentReset} applied={refusal.applied} />
            {frozen !== null && (
              <>
                <p>
                  Resetting now overrides the window. The override takes a justification and two distinct approvers,
                  and the audit log records it.
                </p>
                <BreakGlassFields override={override} />
              </>
            )}
          </div>
        )}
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
