// Reingesting a layer. The registry runs the whole §7.3.1 ingest pipeline
// inside the request, so the call can stay open for a long time and answers
// with a summary of what the snapshot accepted, what it rejected, and what it
// conflicted on. The control therefore carries states the row does not: a
// pending state while the request is open, the summary the reader dismisses
// once they have read it, the whole-snapshot rejection the registry answers
// with 409 ingest.immutable_violation, the freeze window the caller may
// override, and every other refusal, which is presented with the envelope's
// own message and remediation.
//
// The state lives on the panel rather than here, because the panel runs the
// fan-out across every layer and a row changes only when its own request
// returns.

import { Fragment, useEffect, useState } from 'react';
import type { RefObject } from 'react';

import type { TabCountTone, Tone } from '../components/primitives';
import { Badge, CopyButton, Modal, TabStrip } from '../components/primitives';
import type {
  BreakGlass,
  IngestAdvisory,
  IngestConflict,
  IngestedArtifact,
  IngestRejection,
  IngestSummary,
  MarkReset,
} from '../api';
import { ApiError } from '../api';
import {
  constraintOf,
  failureKey,
  failureSentence,
  fetchDeadlineOperation,
  isAttestationCode,
  isCheckFailure,
} from '../attestation';
import { FailureStatement } from '../components/AttestationMarks';
import { layerAttestationTroubleshootingHref } from '../docs';
import { abbreviateHash } from '../hash';
import { clock, elapsed, stopwatch } from '../time';
import { ReingestAttestation } from './LayerTrust';
import type { ResetVerdict } from './trustfacts';
import { nextStep } from './trustfacts';

/** immutableViolation is the §6.10 code the registry answers with when every
 * artifact in the snapshot collided with a published version. Nothing was
 * accepted and the layer is unchanged, so the reader is told that rather than
 * being handed a summary of zeroes. */
const immutableViolation = 'ingest.immutable_violation';

/** frozen is the §6.10 code an active §4.7.2 freeze window answers with. The
 * endpoint takes a break-glass override on the same request, so this arm
 * offers that override rather than only reporting the refusal. */
const frozen = 'ingest.frozen';

/** ReingestState is what one row's reingest is doing. Every arm is reached
 * from that row's own response. Each arm after idle carries the §4.7.11 mark
 * reset its request carried, if any. The report states that the reset was
 * applied, and a refusal states what the layer record read after it says
 * about the reset (`applied`) and offers the reset's confirmation again in
 * place of a retry, so no press resends a reset without the confirmation. */
export type ReingestState =
  | { kind: 'idle' }
  // The running arm carries when the request opened, because the pipeline
  // runs inside it and the caller's own clock is the only thing that can say
  // how long the reader has been waiting. `watching` is whether the wait is
  // held open over the page: a row's own press opens it, "Stop waiting"
  // closes it, and the fan-out never opens it, because the run reports every
  // layer at once rather than one dialog per layer.
  | { kind: 'running'; startedAt: number; watching: boolean; reset?: MarkReset }
  // The summary arm carries when the request opened and when it returned:
  // the pipeline runs inside the request, so how long the reader waited and
  // when the run finished are facts only the caller holds.
  | { kind: 'summary'; summary: IngestSummary; startedAt: number; finishedAt: number; reset?: MarkReset }
  | { kind: 'rejected'; error: ApiError; reset?: MarkReset; applied?: ResetVerdict }
  | { kind: 'frozen'; error: ApiError; reset?: MarkReset; applied?: ResetVerdict }
  | { kind: 'refused'; error: unknown; reset?: MarkReset; applied?: ResetVerdict };

export const idleReingest: ReingestState = { kind: 'idle' };

/** resetOf is the mark reset the state's request carried, if any. */
export function resetOf(state: ReingestState): MarkReset | undefined {
  return state.kind === 'idle' ? undefined : state.reset;
}

/** refusedReingest is whether the state is a refusal the row draws in danger
 * tokens. The panel stacks one Reingest button per layer and draws the
 * refusal banner in a full-width row under the layer it belongs to, so with
 * the trigger left in its ordinary tone nothing on the row says which control
 * produced the banner. The freeze window is not one of these: it answers with
 * a confirmation that offers the override rather than with a refusal the
 * reader can only dismiss. */
export function refusedReingest(state: ReingestState): boolean {
  return state.kind === 'refused' || state.kind === 'rejected';
}

/** reingestRefusal classifies what a reingest request failed with. The
 * whole-snapshot rejection and the freeze window each have a treatment of
 * their own, and every other code the pipeline answers with, including
 * ingest.history_rewritten, ingest.lint_failed, the quota codes,
 * ingest.public_mode_rejects_sensitive, ingest.source_unreachable, and
 * registry.unavailable, is presented with the envelope's own message and
 * remediation rather than a fixed line. */
export function reingestRefusal(err: unknown, reset?: MarkReset, applied?: ResetVerdict): ReingestState {
  if (err instanceof ApiError && err.code === immutableViolation) {
    return { kind: 'rejected', error: err, reset, applied };
  }
  if (err instanceof ApiError && err.code === frozen) {
    return { kind: 'frozen', error: err, reset, applied };
  }
  return { kind: 'refused', error: err, reset, applied };
}

/** ReingestButton is the trigger alone. The row's action bar holds a fixed
 * pair of controls, so the trigger and the states it opens are rendered
 * separately: the button sits in the bar, and ReingestStatus draws the states
 * it opens, either under the row's controls or, for the finished report, over
 * the page. */
export function ReingestButton({
  layerID,
  state,
  admitted,
  readOnly,
  held,
  onStart,
  buttonRef,
}: {
  /** layerID names the layer in the button's accessible name. The panel
   * stacks one trigger per row, so a reader moving control by control
   * rather than by table row hears the same word on every one of them and
   * cannot tell which layer a press would reingest. */
  layerID: string;
  state: ReingestState;
  /** admitted is whether the registry would take this layer's reingest from
   * this caller. A control the rule refuses is absent rather than drawn and
   * refused when it is pressed (§13.10). */
  admitted: boolean;
  readOnly: boolean;
  /** held is the panel's own in-flight guard: a fan-out across every layer is
   * open, and this row is one of the layers it reingests. Without it the row
   * trigger and the fan-out see only their own request, and a second POST for
   * the same layer runs the registry's whole ingest pipeline twice over one
   * source at once. */
  held?: boolean;
  onStart: (breakGlass?: BreakGlass) => void;
  /** buttonRef is how the row reaches the trigger it has to hand focus back
   * to. The button disables itself while its request is open, which blurs
   * it, and the banners the request resolves into take their dismissal
   * controls with them when they close. */
  buttonRef?: RefObject<HTMLButtonElement | null>;
}) {
  if (!admitted) {
    return null;
  }
  return (
    <button
      ref={buttonRef}
      type="button"
      // The refusal is drawn on the action that was attempted as well as on
      // the row, so the trigger carries the danger tone for as long as its
      // own refusal stands and clears it when the refusal is dismissed or
      // the next attempt opens.
      className={refusedReingest(state) ? 'action-refused' : undefined}
      aria-label={`Reingest ${layerID}`}
      disabled={readOnly || held === true || state.kind === 'running'}
      onClick={() => {
        onStart();
      }}
    >
      Reingest
    </button>
  );
}

export function ReingestStatus({
  layerID,
  trustMode,
  state,
  onStart,
  onReopenReset,
  onDismiss,
  onStopWaiting,
}: {
  layerID: string;
  /** trustMode is the layer's stored trust_mode, which says whether the
   * result has an attestation part to state and under which mode the drops
   * it reports were made. A caller with no layer record passes none. */
  trustMode?: string;
  state: ReingestState;
  /** onStart issues a plain reingest again, as a retry or a freeze-window
   * override. It never carries a mark reset. */
  onStart: (breakGlass?: BreakGlass) => void;
  /** onReopenReset opens the mark reset's confirmation again. A refusal of a
   * request that carried a reset offers it in place of a retry, because the
   * reset is the write the confirmation guards and the retry would send it
   * again without that confirmation. */
  onReopenReset?: () => void;
  onDismiss: () => void;
  /** onStopWaiting closes the wait the press opened. The request stays open,
   * so the row keeps its running annotation and its held trigger. */
  onStopWaiting: () => void;
}) {
  // A refusal of a request that carried a reset has a treatment of its own,
  // because the plain arms state that the layer is unchanged or that the
  // cycle stored nothing, and the reset can have changed the attestation
  // record before the cycle failed.
  if (
    (state.kind === 'rejected' || state.kind === 'frozen' || state.kind === 'refused') &&
    state.reset !== undefined
  ) {
    return (
      <ResetRefusedBanner
        layerID={layerID}
        error={state.error}
        reset={state.reset}
        applied={state.applied ?? 'unknown'}
        onReopen={onReopenReset}
        onDone={onDismiss}
      />
    );
  }
  return (
    <>
      {state.kind === 'running' && state.watching && (
        <ReingestWait layerID={layerID} startedAt={state.startedAt} onStopWaiting={onStopWaiting} />
      )}
      {state.kind === 'running' && !state.watching && (
        <p className="loading" role="status" data-testid={`reingest-running-${layerID}`}>
          <span className="spinner" aria-hidden="true" />
          Reingesting {layerID} for <RunningClock startedAt={state.startedAt} />. The registry runs the whole pipeline
          before it answers.
        </p>
      )}
      {state.kind === 'summary' && (
        <IngestReport
          layerID={layerID}
          trustMode={trustMode}
          summary={state.summary}
          startedAt={state.startedAt}
          finishedAt={state.finishedAt}
          reset={state.reset}
          onDone={onDismiss}
        />
      )}
      {state.kind === 'rejected' && <SnapshotRejected error={state.error} onDone={onDismiss} />}
      {state.kind === 'frozen' && (
        <BreakGlassConfirmation layerID={layerID} error={state.error} onOverride={onStart} onCancel={onDismiss} />
      )}
      {state.kind === 'refused' && (
        <ReingestRefused layerID={layerID} error={state.error} onRetry={onStart} onDone={onDismiss} />
      )}
    </>
  );
}

/** useTick re-renders once a second for as long as it is mounted. Every
 * running clock on this surface reads the caller's own start stamp, so the
 * clock advances only when something asks the component to render again. */
function useTick(): number {
  const [now, setNow] = useState(() => Date.now());
  useEffect(() => {
    const timer = setInterval(() => {
      setNow(Date.now());
    }, 1000);
    return () => {
      clearInterval(timer);
    };
  }, []);
  return now;
}

/** RunningClock is how long the open request has been running, ticking. */
export function RunningClock({ startedAt }: { startedAt: number }) {
  const now = useTick();
  return <span className="mono">{stopwatch(now - startedAt)}</span>;
}

/** ReingestWait is the wait itself. The registry runs the whole §7.3.1
 * pipeline inside the request and reports nothing until it returns, so a
 * press that can stay open for minutes is drawn as the surface the reader is
 * left on rather than as one line under a row: the spinner says the request
 * is open, the clock says how long it has been open and when it started, and
 * "Stop waiting" gives the reader a way off the dialog.
 *
 * Stopping the wait abandons the wait alone. The request is already with the
 * registry, which runs the pipeline to its end whatever this tab does, so the
 * row keeps its running annotation and its held trigger and still resolves
 * into the report when the response arrives. */
function ReingestWait({
  layerID,
  startedAt,
  onStopWaiting,
}: {
  layerID: string;
  startedAt: number;
  onStopWaiting: () => void;
}) {
  return (
    <Modal
      title={`Reingesting ${layerID}`}
      description="One request, held open until the pipeline finishes. Keep this tab open. Stopping the wait abandons the wait rather than the ingest."
      onClose={onStopWaiting}
    >
      <div className="reingest-wait modal-body" role="status" data-testid={`reingest-running-${layerID}`}>
        <span className="spinner spinner-large" aria-hidden="true" />
        <p className="wait-title">Running the ingest pipeline</p>
        <p className="wait-note">
          The registry reports nothing until the request returns. A large layer can take several minutes.
        </p>
        <p className="wait-clock mono">
          Elapsed <RunningClock startedAt={startedAt} />
          <span className="wait-clock-rule" aria-hidden="true" />
          started {clock(startedAt)}
        </p>
      </div>
      <div className="modal-foot">
        <span className="modal-foot-note quiet">Triggered from the layer&apos;s row.</span>
        <button type="button" className="button-plain" onClick={onStopWaiting}>
          Stop waiting
        </button>
      </div>
    </Modal>
  );
}

/** advisoryPreview is how many advisories the report lists before it holds
 * the rest behind "See all". A snapshot raises an advisory per artifact, so
 * the list is unbounded and an uncapped one buries the counts and the
 * rejections under it. */
const advisoryPreview = 2;

/** IngestDetail is the itemised list the reader opened. The report presents
 * the counts first, and only the counts the response itemises open anything:
 * `lint_failures` arrives as a bare number, so it is captioned and left
 * un-openable rather than offered as a list that does not exist. */
type IngestDetail = 'accepted' | 'rejected' | 'conflicts' | 'advisories';

/** IngestReport presents what the snapshot did. The counts come first
 * because they say whether anything needs acting on, and each count the
 * response itemises opens its own list, because a rejection carries a code
 * and a reason and a conflict names the version to bump.
 *
 * It resolves into a Modal because the report is a result the reader has to
 * read: an artifact id, a rejection reason, and an advisory message are all
 * full-width prose, and the row's actions cell is a fixed narrow column in a
 * grid every other row shares. Rendered into that cell the report widened the
 * table past its section, collapsed the source column, and clipped the
 * advisory text off the right edge. */
function IngestReport({
  layerID,
  trustMode,
  summary,
  startedAt,
  finishedAt,
  reset,
  onDone,
}: {
  layerID: string;
  trustMode?: string;
  summary: IngestSummary;
  startedAt: number;
  finishedAt: number;
  /** reset is the §4.7.11 mark reset the request carried. The registry
   * applied it when the cycle claimed the layer, so the report states it
   * whatever the cycle went on to do. */
  reset?: MarkReset;
  onDone: () => void;
}) {
  const rejected = summary.rejected ?? [];
  const conflicts = summary.conflicts ?? [];
  const advisories = summary.advisories ?? [];
  const lintFailures = summary.lint_failures ?? 0;
  // The response itemises the pairs the snapshot left in the layer, carrying
  // both counts the report presents. Only the newly accepted ones back the
  // accepted count, so the rest are dropped rather than shown under a number
  // they are not part of.
  const accepted = (summary.artifacts ?? []).filter((a) => a.status === 'accepted');
  // A registry with no ingest runner wired records the request and answers
  // with the intent alone, so there is no summary to present.
  const recorded = summary.accepted === undefined;
  const [detail, setDetail] = useState<IngestDetail | null>(null);
  return (
    <Modal
      title="Reingest finished"
      description={`${layerID} · ${elapsed(finishedAt - startedAt)}`}
      onClose={onDone}
      wide
    >
      <section className="ingest-report modal-body" aria-label={`Reingest result for ${layerID}`}>
        {recorded && (
          <p data-testid="reingest-recorded">
            The request was recorded. This registry runs no ingest pipeline inside the request, so there is no result to
            read.
          </p>
        )}
        {!recorded && detail === null && (
          <>
            {reset !== undefined && <ResetApplied reset={reset} />}
            {summary.superseded === true && (
              <p data-testid="reingest-superseded">
                A later ingest of this layer, or a change to the layer, superseded this ingest before it finished, so
                this one stopped there and recorded no reference. The counts show what it did before it stopped; the
                layer's next ingest brings it up to date.
              </p>
            )}
            {/* The attestation part leads, because a drop it reports is the
                one rejection that says the layer's content failed its trust
                policy rather than a rule an author fixes in the source
                (§13.10). */}
            <ReingestAttestation summary={summary} mode={trustMode} />
            <div className="stats" aria-label="Ingest counts">
              <Stat
                label="accepted"
                count={summary.accepted ?? 0}
                tone="ok"
                onOpen={
                  accepted.length > 0
                    ? () => {
                        setDetail('accepted');
                      }
                    : undefined
                }
              />
              <Stat label="unchanged" count={summary.idempotent ?? 0} />
              <Stat
                label="rejected"
                count={rejected.length}
                tone="danger"
                onOpen={() => {
                  setDetail('rejected');
                }}
              />
              <Stat
                label="conflicts"
                count={conflicts.length}
                tone="accent"
                onOpen={() => {
                  setDetail('conflicts');
                }}
              />
              <Stat label="lint failures" count={lintFailures} caption="count only" />
            </div>
            <NeedsAttention
              rejected={rejected.length}
              conflictList={conflicts}
              lintFailures={lintFailures}
              onOpen={setDetail}
            />
            {advisories.length > 0 && (
              <AdvisoryList
                advisories={advisories.slice(0, advisoryPreview)}
                total={advisories.length}
                onSeeAll={
                  advisories.length > advisoryPreview
                    ? () => {
                        setDetail('advisories');
                      }
                    : undefined
                }
              />
            )}
          </>
        )}
        {detail !== null && (
          <IngestDetailTabs
            open={detail}
            onOpen={setDetail}
            accepted={accepted}
            rejected={rejected}
            conflicts={conflicts}
            advisories={advisories}
          />
        )}
      </section>
      <div className="modal-foot">
        <span className="modal-foot-note mono quiet">finished {clock(finishedAt)}</span>
        {!recorded && <CopyButton value={summaryText(layerID, summary, finishedAt, reset)} label="Copy summary" />}
        {detail !== null && <BackToSummary onBack={setDetail} />}
        {/* Done is the press that closes the report, so it carries the primary
            fill. Beside an identically outlined copy control neither button
            reads as the one that dismisses the dialog. */}
        <button type="button" className="button primary" onClick={onDone}>
          Done
        </button>
      </div>
    </Modal>
  );
}

/** resetText states the mark reset a reingest applied, with the commit it
 * recorded where it named one. The report and its copied text share it. */
function resetText(reset: MarkReset): string {
  if (reset.toCommit === '') {
    return 'The attestation mark was reset when this ingest claimed the layer, so any signed state passes the mark.';
  }
  return `The attestation mark was reset to commit ${reset.toCommit} when this ingest claimed the layer, so a signed commit passes when it equals that commit or descends from it.`;
}

/** ResetApplied states the §4.7.11 mark reset the reingest carried. The
 * registry applies the reset in the write that claims the layer, before the
 * cycle runs, so the statement holds for a superseded cycle as well, and the
 * attestation part below states what the cycle then accepted. */
function ResetApplied({ reset }: { reset: MarkReset }) {
  return (
    <p className="reset-applied" data-testid="reingest-reset">
      {resetText(reset)}
    </p>
  );
}

/** StatTone is the tone a count carries. It extends the shared tones with
 * the success tone, which only a count has a use for: a badge marks a state
 * that needs reading, and a snapshot that accepted artifacts needs none. */
type StatTone = Tone | 'ok';

/** Stat is one count. A count the response itemises carries a control that
 * opens that list; a count it does not carries a caption saying so, because
 * a number that looks like every other number and opens nothing reads as a
 * dead control. A tone is applied only where the count is non-zero, so a
 * clean snapshot is not tinted as though it needed acting on.
 *
 * The label is drawn beside the count rather than inside the control, so the
 * control names its category in an `aria-label`. Without it the whole
 * accessible name is a bare numeral, and a reader who cannot see the label
 * beside it reaches the tile as "1, button" with nothing saying what it counts
 * or what it opens. */
function Stat({
  label,
  count,
  tone = 'neutral',
  caption,
  onOpen,
}: {
  label: string;
  count: number;
  tone?: StatTone;
  caption?: string;
  onOpen?: () => void;
}) {
  const applied = count > 0 ? tone : 'neutral';
  return (
    <div className={`stat stat-${applied}`}>
      {onOpen !== undefined && count > 0 ? (
        <button
          type="button"
          className="stat-count stat-open"
          aria-label={`${label}, ${String(count)}, open the list`}
          onClick={onOpen}
        >
          {count}
        </button>
      ) : (
        <span className="stat-count">{count}</span>
      )}
      <span className="stat-label">{label}</span>
      {caption !== undefined && <span className="stat-caption">{caption}</span>}
    </div>
  );
}

/** REMOVED_VERSION_CAUSE explains a conflict on a removed version. Such a
 * version holds its (id, version) whatever the incoming content is, so equal
 * hashes are not a content difference. Only the layer that contributed it
 * serves it again: by a reingest of the same content, or, when that layer's
 * unregister removed it, by a restore of the layer. A version an ingest
 * removed before the unregister needs the restore and then a reingest. The
 * wording matches the server's ingest.immutable_violation message. */
const REMOVED_VERSION_CAUSE =
  "only the layer that contributed it serves again, by a reingest of the same content or, when the layer's unregister removed it, a restore of the layer, until the registry purges it.";

/** conflictCause names why the conflicts arose, distinguishing a version
 * published with different content from a removed version, as each entry's
 * `removed` member says. */
function conflictCause(conflicts: IngestConflict[]): string {
  const removed = conflicts.filter((conflict) => conflict.removed === true).length;
  if (removed === 0) {
    return 'a published version was republished with different content.';
  }
  if (removed === conflicts.length) {
    return `${removed === 1 ? 'the version is a removed version' : 'each version is a removed version'}, which ${REMOVED_VERSION_CAUSE}`;
  }
  return `a version was republished with different content, or is a removed version, which ${REMOVED_VERSION_CAUSE}`;
}

/** NeedsAttention states what the counts mean for the reader's next action.
 * A rejection and a conflict have different remedies, and lint failures have
 * no list to open, so each is named rather than left as a number in a row of
 * numbers. Nothing is drawn when the snapshot needs nothing. Each row leads
 * with a glyph in its own gutter and separates the count from the remedy with
 * an em dash, because the two clauses otherwise abut and read as one broken
 * sentence. */
function NeedsAttention({
  rejected,
  conflictList,
  lintFailures,
  onOpen,
}: {
  rejected: number;
  conflictList: IngestConflict[];
  lintFailures: number;
  onOpen: (detail: IngestDetail) => void;
}) {
  const conflicts = conflictList.length;
  if (rejected === 0 && conflicts === 0 && lintFailures === 0) {
    return null;
  }
  return (
    <section className="attention" aria-label="Needs attention">
      <p className="label">Needs attention</p>
      {rejected > 0 && (
        <div className="attention-row attention-danger">
          <span className="attention-glyph" aria-hidden="true">
            !
          </span>
          <p className="attention-text">
            <button
              type="button"
              className="stat-open"
              onClick={() => {
                onOpen('rejected');
              }}
            >
              {rejected} {rejected === 1 ? 'artifact' : 'artifacts'} rejected
            </button>
            {' — '}each carries its code and its reason.
          </p>
        </div>
      )}
      {conflicts > 0 && (
        <div className="attention-row attention-accent">
          <span className="attention-glyph" aria-hidden="true">
            ⇄
          </span>
          <p className="attention-text">
            <button
              type="button"
              className="stat-open"
              onClick={() => {
                onOpen('conflicts');
              }}
            >
              {conflicts} immutability {conflicts === 1 ? 'conflict' : 'conflicts'}
            </button>
            {' — '}
            {conflictCause(conflictList)} Bump the version and reingest.
          </p>
        </div>
      )}
      {lintFailures > 0 && (
        <div className="attention-row">
          <span className="attention-glyph" aria-hidden="true">
            ◎
          </span>
          <p className="attention-text">
            <strong>
              {lintFailures} lint {lintFailures === 1 ? 'failure' : 'failures'}.
            </strong>{' '}
            The response carries the count alone. The ingest log names them.
          </p>
        </div>
      )}
    </section>
  );
}

/** summaryText is the report as plain text, for a reader who carries the
 * outcome into an issue or a chat message. It states the counts and itemises
 * what the response itemised, so the copied text says what the surface says
 * rather than a subset of it. */
export function summaryText(
  layerID: string,
  summary: IngestSummary,
  finishedAt: number,
  reset?: MarkReset,
): string {
  const rejected = summary.rejected ?? [];
  const conflicts = summary.conflicts ?? [];
  const advisories = summary.advisories ?? [];
  const lines = [
    `Reingest ${layerID} finished ${clock(finishedAt)}`,
    `${summary.accepted ?? 0} accepted, ${summary.idempotent ?? 0} unchanged, ${rejected.length} rejected, ${conflicts.length} conflicts, ${summary.lint_failures ?? 0} lint failures, ${advisories.length} advisories`,
  ];
  if (reset !== undefined) {
    lines.push(resetText(reset));
  }
  if (summary.superseded === true) {
    lines.push('superseded by a later ingest or a change to the layer before it finished; this ingest stopped there and recorded no reference');
  }
  for (const rejection of rejected) {
    lines.push(`rejected ${rejection.artifact_id} ${rejection.code}: ${rejection.reason}`);
  }
  for (const conflict of conflicts) {
    lines.push(`conflict ${conflict.artifact_id}@${conflict.version} ${conflict.code}${conflict.removed === true ? " removed version" : ""}`);
  }
  for (const advisory of advisories) {
    lines.push(`${advisory.severity} ${advisory.artifact_id} ${advisory.code}: ${advisory.message}`);
  }
  return lines.join('\n');
}

/** BackToSummary is the way out of the itemised half. It sits in the footer
 * beside the control that closes the dialog, because both are ways out of
 * what the reader is looking at, and a back control standing over the list it
 * leaves reads as part of that list. */
function BackToSummary({ onBack }: { onBack: (detail: IngestDetail | null) => void }) {
  return (
    <button
      type="button"
      onClick={() => {
        onBack(null);
      }}
    >
      Back to summary
    </button>
  );
}

/** IngestDetailTabs is the itemised half of the report. The response
 * itemises four independent lists over one run, and the reader arrives at one
 * of them from a count and then compares it with the others, so they are
 * drawn as a tab set over the same panel rather than as one list reached by
 * leaving the counts. Only a list the response actually carries gets a tab,
 * because a tab that opens onto nothing is a control that does nothing.
 *
 * Each list opens with a line saying what the entries mean for the layer,
 * because the tab names the list and does not say whether the snapshot
 * applied it.
 *
 * Spec: §7.3.1
 */
function IngestDetailTabs({
  open,
  onOpen,
  accepted,
  rejected,
  conflicts,
  advisories,
}: {
  open: IngestDetail;
  onOpen: (detail: IngestDetail) => void;
  accepted: IngestedArtifact[];
  rejected: IngestRejection[];
  conflicts: IngestConflict[];
  advisories: IngestAdvisory[];
}) {
  type DetailTab = { name: IngestDetail; label: string; count: string; countTone?: TabCountTone };
  const listed = (name: IngestDetail, label: string, count: number, countTone?: TabCountTone): DetailTab[] =>
    count === 0 ? [] : [{ name, label, count: String(count), countTone }];
  const tabs: DetailTab[] = [
    ...listed('accepted', 'Accepted', accepted.length),
    ...listed('rejected', 'Rejected', rejected.length, 'danger'),
    ...listed('conflicts', 'Conflicts', conflicts.length, 'accent'),
    ...listed('advisories', 'Advisories', advisories.length),
  ];
  // A count opens its own tab, so the open one is always among them. The
  // fallback stands for a response whose list is empty behind a count that is
  // not, which leaves the panel on a tab that exists.
  const current = tabs.some((entry) => entry.name === open) ? open : (tabs[0]?.name ?? open);
  if (tabs.length === 0) {
    return null;
  }
  return (
    <TabStrip label="Ingest result lists" tabs={tabs} open={current} onOpen={onOpen}>
      <>
        {current === 'accepted' && <AcceptedList artifacts={accepted} />}
        {current === 'rejected' && <RejectionList rejections={rejected} />}
        {current === 'conflicts' && <ConflictList conflicts={conflicts} />}
        {current === 'advisories' && <AdvisoryList advisories={advisories} total={advisories.length} inTab />}
      </>
    </TabStrip>
  );
}

/** AcceptedList names the (artifact_id, version) pairs the snapshot newly
 * stored. It is what the accepted count opens, because "184 accepted" does
 * not say which versions are now live and the reader's next action is to
 * check one of them. */
function AcceptedList({ artifacts }: { artifacts: IngestedArtifact[] }) {
  return (
    <section className="ingest-detail" aria-label="Accepted artifacts">
      <p className="ingest-detail-lede">Newly stored by the snapshot. Each version is now live in the layer.</p>
      <ul className="ingest-entries">
        {artifacts.map((artifact) => (
          <li className="ingest-entry" key={`${artifact.id}:${artifact.version}`}>
            <p className="ingest-entry-head">
              <span className="mono">
                {artifact.id}@{artifact.version}
              </span>
            </p>
          </li>
        ))}
      </ul>
    </section>
  );
}

/** RejectionList names what the snapshot dropped, with the §6.10 code and the
 * reason the pipeline gave, because the reader's next action is a fix in the
 * source repository and the reason is what names it. */
function RejectionList({ rejections }: { rejections: IngestRejection[] }) {
  return (
    <section className="ingest-detail" aria-label="Rejected artifacts">
      <p className="ingest-detail-lede">Dropped by the snapshot. Everything else in the layer was applied.</p>
      <ul className="ingest-entries">
        {rejections.map((rejection) => (
          <li className="ingest-entry" key={`${rejection.artifact_id}:${rejection.code}`}>
            <p className="ingest-entry-head">
              <span className="mono">{rejection.artifact_id}</span>
              <Badge tone="danger">{rejection.code}</Badge>
            </p>
            <p className="ingest-entry-text">{rejection.reason}</p>
          </li>
        ))}
      </ul>
    </section>
  );
}

/** ConflictList names the artifact, the version that collided, and both
 * hashes, because a published version is immutable and the author's next
 * action is to bump it. The two hashes are set as a labelled pair rather than
 * inline, because they differ in the middle of a long unbreakable run and a
 * reader comparing them has to find where. Each is elided the way every other
 * hash in this UI is, with a wider lead than the artifact rail takes because
 * two hashes read against each other need more digest before they part. The
 * whole hash stays on the title, so a reader who needs to copy it has it.
 * An entry the server marks `removed` is held by a removed version, whose
 * hash can equal the incoming one, so the lede and the entry name the removal
 * and its hash is labelled removed rather than stored. */
function ConflictList({ conflicts }: { conflicts: IngestConflict[] }) {
  const removed = conflicts.filter((conflict) => conflict.removed === true).length;
  let lede = 'Each version already exists with different content.';
  if (removed === conflicts.length) {
    lede = `Each version is a removed version, which ${REMOVED_VERSION_CAUSE}`;
  } else if (removed > 0) {
    lede = `Each version already exists with different content or is a removed version, which ${REMOVED_VERSION_CAUSE}`;
  }
  return (
    <section className="ingest-detail" aria-label="Immutability conflicts">
      <p className="ingest-detail-lede">
        {lede} A published version is immutable, so bump the version and reingest.
      </p>
      <ul className="ingest-entries">
        {conflicts.map((conflict) => (
          <li className="ingest-entry ingest-entry-accent" key={`${conflict.artifact_id}:${conflict.version}`}>
            <p className="ingest-entry-head">
              <span className="mono">
                {conflict.artifact_id}@{conflict.version}
              </span>
              <Badge tone="accent">{conflict.code}</Badge>
              {conflict.removed === true && <Badge tone="quiet">removed version</Badge>}
            </p>
            <dl className="ingest-hashes mono">
              <dt className="quiet">{conflict.removed === true ? 'removed' : 'stored'}</dt>
              <dd title={conflict.old_hash}>{abbreviateHash(conflict.old_hash ?? '', 8)}</dd>
              <dt className="quiet">incoming</dt>
              <dd title={conflict.new_hash}>{abbreviateHash(conflict.new_hash ?? '', 8)}</dd>
            </dl>
          </li>
        ))}
      </ul>
    </section>
  );
}

/** AdvisoryList carries the flags the pipeline raised without blocking the
 * snapshot. The severity leads each row so a reader can tell an advisory
 * apart from a rejection, the artifact id and the code sit on their own line
 * above the message, and the caller decides how many rows to pass. */
function AdvisoryList({
  advisories,
  total,
  onSeeAll,
  inTab = false,
}: {
  advisories: IngestAdvisory[];
  total: number;
  onSeeAll?: () => void;
  inTab?: boolean;
}) {
  return (
    <section className="advisories" aria-label="Advisories">
      {/* Under its own tab the count is already on the tab, so the heading
          states what the entries mean for the layer instead of repeating it. */}
      {inTab ? (
        <p className="ingest-detail-lede">
          Raised without blocking the snapshot. Everything listed was applied to the layer.
        </p>
      ) : (
        <p className="label">
          Advisories · non-blocking · {total}
          {onSeeAll !== undefined && (
            <>
              {' '}
              <button type="button" className="stat-open" onClick={onSeeAll}>
                See all {total}
              </button>
            </>
          )}
        </p>
      )}
      <ul className="ingest-entries">
        {advisories.map((advisory) => (
          <li className="ingest-entry" key={`${advisory.artifact_id}:${advisory.code}`}>
            <p className="advisory-head">
              <Badge tone={severityTone(advisory.severity)}>{severityLabel(advisory.severity)}</Badge>{' '}
              <span className="mono">{advisory.artifact_id}</span>{' '}
              <span className="mono quiet">{advisory.code}</span>
            </p>
            <p className="advisory-message">{advisory.message}</p>
          </li>
        ))}
      </ul>
    </section>
  );
}

/** severityLabel is what the severity badge reads. The pipeline names its
 * severities in full and the badge is a fixed narrow marker beside a
 * full-width artifact id, so `warning` is abbreviated to the WARN the rest of
 * the surface uses. A severity with no abbreviation is uppercased as it
 * stands, which keeps a severity the linter gains readable without a change
 * here. */
function severityLabel(severity: string): string {
  const abbreviated: Record<string, string> = { warning: 'WARN' };
  return abbreviated[severity.toLowerCase()] ?? severity.toUpperCase();
}

/** severityTone marks a warning apart from the rest. The pipeline raises
 * advisories at more than one severity and only a warning asks the reader to
 * look, so anything else is drawn quiet. */
function severityTone(severity: string): Tone {
  return severity.toLowerCase().startsWith('warn') ? 'accent' : 'quiet';
}

/** SnapshotRejected is the 409 arm: every artifact collided with a published
 * version, so nothing was accepted and the layer is unchanged. The condition
 * does not clear on its own, which is what the envelope's retry signal says,
 * so the surface offers no retry. */
function SnapshotRejected({ error, onDone }: { error: ApiError; onDone: () => void }) {
  const conflicts = (error.details.conflicts ?? []) as IngestConflict[];
  return (
    <div className="banner banner-danger" role="alert" aria-label="Reingest rejected">
      <p className="banner-title">Nothing was ingested</p>
      <p className="mono banner-code">{error.code}</p>
      <p>Every artifact in the snapshot collided with a published version, so the layer is unchanged.</p>
      <p>{error.message}</p>
      {conflicts.length > 0 && <ConflictList conflicts={conflicts} />}
      <p className="quiet">Bump the versions in the source and reingest.</p>
      <button type="button" onClick={onDone}>
        Close
      </button>
    </div>
  );
}

/** BreakGlassOverride is the §4.7.2 override as the reader is filling it in:
 * the three fields and the override they make, which is null until the
 * justification is set and the two approvers are given and distinct. */
export interface BreakGlassOverride {
  justification: string;
  first: string;
  second: string;
  setJustification: (value: string) => void;
  setFirst: (value: string) => void;
  setSecond: (value: string) => void;
  value: BreakGlass | null;
}

/** useBreakGlass holds the fields of a freeze-window override. The reingest
 * control's own confirmation and the mark reset's confirmation both take the
 * override, and both hold the request until it is complete. */
export function useBreakGlass(): BreakGlassOverride {
  const [justification, setJustification] = useState('');
  const [first, setFirst] = useState('');
  const [second, setSecond] = useState('');
  const approvers = [first.trim(), second.trim()].filter((approver) => approver !== '');
  const complete = justification.trim() !== '' && approvers.length === 2 && approvers[0] !== approvers[1];
  return {
    justification,
    first,
    second,
    setJustification,
    setFirst,
    setSecond,
    value: complete ? { justification: justification.trim(), approvers } : null,
  };
}

/** BreakGlassFields are the justification and the two approvers an override
 * of a freeze window takes. */
export function BreakGlassFields({ override, disabled = false }: { override: BreakGlassOverride; disabled?: boolean }) {
  return (
    <>
      <label className="field">
        <span className="label">Justification</span>
        <input
          type="text"
          value={override.justification}
          disabled={disabled}
          onChange={(event) => {
            override.setJustification(event.target.value);
          }}
        />
      </label>
      <label className="field">
        <span className="label">First approver</span>
        <input
          type="text"
          value={override.first}
          disabled={disabled}
          onChange={(event) => {
            override.setFirst(event.target.value);
          }}
        />
      </label>
      <label className="field">
        <span className="label">Second approver</span>
        <input
          type="text"
          value={override.second}
          disabled={disabled}
          onChange={(event) => {
            override.setSecond(event.target.value);
          }}
        />
      </label>
    </>
  );
}

/** BreakGlassConfirmation is the freeze-window arm. §4.7.2 lets an operator
 * run inside a freeze window with a justification and two distinct approvers,
 * and the endpoint reads all three off the same request, so the refusal
 * offers the override rather than leaving the reader with no next action. The
 * override is recorded in the audit log, so the confirmation states that
 * before it is sent. */
function BreakGlassConfirmation({
  layerID,
  error,
  onOverride,
  onCancel,
}: {
  layerID: string;
  error: ApiError;
  onOverride: (breakGlass: BreakGlass) => void;
  onCancel: () => void;
}) {
  const override = useBreakGlass();
  return (
    <div className="confirm" role="dialog" aria-label={`Reingest ${layerID} during a freeze window`}>
      <p className="banner-title">A freeze window is open</p>
      <p className="mono banner-code">{error.code}</p>
      <p>{error.message}</p>
      <p>
        Reingesting {layerID} now overrides that window. It takes a justification and two distinct approvers, and the
        registry records the override in the audit log.
      </p>
      <BreakGlassFields override={override} />
      <button
        type="button"
        disabled={override.value === null}
        onClick={() => {
          if (override.value !== null) {
            onOverride(override.value);
          }
        }}
      >
        Reingest during the freeze
      </button>
      <button type="button" onClick={onCancel}>
        Cancel
      </button>
    </div>
  );
}

/** ReingestRefused presents every other refusal on the terms the envelope
 * states them: its code, its message, and the remediation it carries. The
 * pipeline answers with codes whose next action differs, so the surface
 * carries the envelope's own words rather than one line that fits none of
 * them, and it offers a retry where the envelope says the condition clears.
 *
 * The refusal annotates one row of the panel, so it is drawn as a row
 * annotation: a leading REFUSED marker, the statement and the envelope's
 * words beside it, and the recovery at the band's right edge on the
 * statement's own line. Stacking those under each other gave one row's
 * refusal the height and the weight of a page-level failure. */
function ReingestRefused({
  layerID,
  error,
  onRetry,
  onDone,
}: {
  layerID: string;
  error: unknown;
  onRetry: () => void;
  onDone: () => void;
}) {
  const envelope = error instanceof ApiError ? error : null;
  if (envelope !== null && isCheckFailure(envelope.code, envelope.details)) {
    return <AttestationRefused layerID={layerID} error={envelope} onRetry={onRetry} onDone={onDone} />;
  }
  if (envelope !== null && fetchDeadlineOperation(envelope.code, envelope.details) !== null) {
    return <FetchDeadlineRefused error={envelope} onRetry={onRetry} onDone={onDone} />;
  }
  return (
    <div className="banner banner-danger banner-annotation" role="alert" aria-label="Reingest refused">
      <Badge tone="danger">REFUSED</Badge>
      <div className="banner-text">
        <p className="banner-title">The registry refused this reingest and the layer is unchanged.</p>
        <p className="banner-detail">
          <span className="mono banner-code">{envelope?.label ?? 'registry.unavailable'}</span>{' '}
          {envelope !== null ? envelope.message : String(error)}
        </p>
        {envelope !== null && envelope.suggestedAction !== '' && (
          <p className="banner-detail">{envelope.suggestedAction}</p>
        )}
      </div>
      <div className="banner-actions">
        {(envelope === null || envelope.retryable) && (
          <button
            type="button"
            onClick={() => {
              onRetry();
            }}
          >
            Try again
          </button>
        )}
        {/* Dismiss closes the band and changes nothing, so it is drawn
            without a border beside the bordered recovery. */}
        <button type="button" className="button-plain" onClick={onDone}>
          Dismiss
        </button>
      </div>
    </div>
  );
}

/** AttestationRefused is a reingest the §4.7.11 layer step refused under
 * `require`, one whose trust policy could not be applied, or one whose
 * lineage query reached PODIUM_GIT_FETCH_TIMEOUT. It states the failure the way the
 * layer's trust detail does: the sentence first, the code under it linked to
 * the page that gives the fix, and the next step `podium layer show` prints
 * for the same code and constraint. The envelope's message is the registry's
 * own wording of the same failure, and it stays on the band for a reader
 * comparing it with a log line (§13.10).
 *
 * Apart from the attestation record, an attestation refusal stored nothing,
 * so the band says that. A lineage query that reached its deadline stored
 * no artifact either, and the served artifacts are unaffected (§7.3.1), but
 * under `warn` or `require` the cycle wrote the layer's attestation record
 * with the failure (§4.7.11), so the band does not say the layer is
 * unchanged. */
function AttestationRefused({
  layerID,
  error,
  onRetry,
  onDone,
}: {
  layerID: string;
  error: ApiError;
  onRetry: () => void;
  onDone: () => void;
}) {
  const constraint = constraintOf(error.details);
  const key = failureKey(error.code, error.details);
  const step = nextStep(error.code, key).replaceAll('<id>', layerID);
  return (
    <div className="banner banner-danger banner-annotation" role="alert" aria-label="Reingest refused">
      <Badge tone="danger">REFUSED</Badge>
      <div className="banner-text">
        <p className="banner-title">
          {isAttestationCode(error.code)
            ? 'The registry refused this reingest and stored nothing.'
            : 'The registry refused this reingest and stored no artifact.'}
        </p>
        <FailureStatement
          code={error.code}
          constraint={constraint}
          sentence={failureSentence(error.code, key)}
          href={layerAttestationTroubleshootingHref}
        />
        {step !== '' && (
          <p className="banner-detail" data-testid="reingest-next-step">
            {step}
          </p>
        )}
        <p className="banner-detail quiet">{error.message}</p>
      </div>
      <RefusalActions retryable={error.retryable} onRetry={onRetry} onDone={onDone} />
    </div>
  );
}

/** FetchDeadlineRefused is a reingest whose snapshot clone reached
 * PODIUM_GIT_FETCH_TIMEOUT, or whose deadline names an operation this UI does
 * not know. A clone runs under every trust mode, so the band names no lineage
 * check and no mark: a snapshot deadline is stated by its cause with the next
 * step `podium layer show` prints for it, and a deadline of an unknown
 * operation is stated in the registry's own message. The cycle stored no
 * artifact. Under `warn` or `require` it wrote the failure into the layer's
 * attestation record (§4.7.11), so the band does not say the layer is
 * unchanged.
 *
 * Spec: §7.3.1 (Git fetch: Deadline), §13.10 */
function FetchDeadlineRefused({
  error,
  onRetry,
  onDone,
}: {
  error: ApiError;
  onRetry: () => void;
  onDone: () => void;
}) {
  const known = fetchDeadlineOperation(error.code, error.details) === 'snapshot';
  const key = failureKey(error.code, error.details);
  const step = known ? nextStep(error.code, key) : '';
  return (
    <div className="banner banner-danger banner-annotation" role="alert" aria-label="Reingest refused">
      <Badge tone="danger">REFUSED</Badge>
      <div className="banner-text">
        <p className="banner-title">The registry refused this reingest and stored no artifact.</p>
        <FailureStatement
          code={error.code}
          constraint={constraintOf(error.details)}
          sentence={known ? failureSentence(error.code, key) : error.message}
          href={layerAttestationTroubleshootingHref}
        />
        {step !== '' && (
          <p className="banner-detail" data-testid="reingest-next-step">
            {step}
          </p>
        )}
        {known && <p className="banner-detail quiet">{error.message}</p>}
      </div>
      <RefusalActions retryable={error.retryable} onRetry={onRetry} onDone={onDone} />
    </div>
  );
}

/** RefusalActions is the recovery of a refusal band that states a failure:
 * a retry where the envelope says the condition clears, and Dismiss. */
function RefusalActions({
  retryable,
  onRetry,
  onDone,
}: {
  retryable: boolean;
  onRetry: () => void;
  onDone: () => void;
}) {
  return (
    <div className="banner-actions">
      {retryable && (
        <button
          type="button"
          onClick={() => {
            onRetry();
          }}
        >
          Try again
        </button>
      )}
      <button type="button" className="button-plain" onClick={onDone}>
        Dismiss
      </button>
    </div>
  );
}

/** resetOutcomeText states what the layer record read after a refused reset
 * says about the reset. The refusal code does not settle it, because the
 * registry applies the reset in the write that claims the layer and some
 * refusals come after that write, so the panel states what the record
 * shows (§4.7.11). */
export function resetOutcomeText(applied: ResetVerdict, reset: MarkReset): string {
  if (applied === 'applied') {
    return reset.toCommit === ''
      ? "The registry applied the reset before the cycle failed. The layer's attestation record now holds no mark and no attested commit."
      : `The registry applied the reset before the cycle failed. The layer's attestation record now holds no mark and records commit ${reset.toCommit}.`;
  }
  if (applied === 'unchanged') {
    return "The layer's attestation record reads as it did before the request, so the reset did not take effect.";
  }
  return "The layer's record does not show whether the registry applied the reset. The trust detail shows the record as it stands.";
}

/** ResetRefusal states a refused request that carried a mark reset: the
 * failure as a sentence with its code linked to the troubleshooting section,
 * and then what the layer record read after the refusal says about the
 * reset. An attestation code, a lineage query that reached its deadline, and
 * a snapshot clone that reached its deadline take their own sentence and keep
 * the registry's message under it, a freeze window is named as one, and any
 * other code, including a deadline of an operation this UI does not know, is
 * a refusal whose message is the sentence. The reset's confirmation and the row's refusal band both draw
 * it, so a refused reset reads the same in both. */
export function ResetRefusal({
  error,
  reset,
  applied,
}: {
  error: unknown;
  reset: MarkReset;
  applied: ResetVerdict;
}) {
  const envelope = error instanceof ApiError ? error : null;
  const code = envelope?.label ?? 'registry.unavailable';
  const message = envelope !== null ? envelope.message : String(error);
  const keyed =
    envelope !== null &&
    (isCheckFailure(envelope.code, envelope.details) ||
      fetchDeadlineOperation(envelope.code, envelope.details) === 'snapshot');
  let sentence = envelope?.code === frozen ? 'A freeze window is open.' : message;
  if (keyed) {
    sentence = failureSentence(envelope.code, failureKey(envelope.code, envelope.details));
  }
  return (
    <>
      <FailureStatement
        code={code}
        constraint={constraintOf(envelope?.details)}
        href={layerAttestationTroubleshootingHref}
        sentence={sentence}
      />
      {(keyed || envelope?.code === frozen) && <p className="quiet">{message}</p>}
      <p data-testid="reset-outcome">{resetOutcomeText(applied, reset)}</p>
    </>
  );
}

/** ResetRefusedBanner is the row's band for a refused request that carried
 * a mark reset, which the row draws when the reader closed the reset's
 * confirmation before the request returned. It states the refusal the way
 * the confirmation does. It offers the confirmation again in place of a
 * retry, so a reset is never sent again without the typed confirmation, and
 * a freeze window's override is taken there as well. */
function ResetRefusedBanner({
  layerID,
  error,
  reset,
  applied,
  onReopen,
  onDone,
}: {
  layerID: string;
  error: unknown;
  reset: MarkReset;
  applied: ResetVerdict;
  onReopen?: () => void;
  onDone: () => void;
}) {
  return (
    <div className="banner banner-danger banner-annotation" role="alert" aria-label="Reset refused">
      <Badge tone="danger">REFUSED</Badge>
      <div className="banner-text reset-refusal-band">
        <p className="banner-title">The registry refused the reset and reingest of {layerID}.</p>
        <ResetRefusal error={error} reset={reset} applied={applied} />
      </div>
      <div className="banner-actions">
        {onReopen !== undefined && (
          <button type="button" onClick={onReopen}>
            Open the reset confirmation
          </button>
        )}
        <button type="button" className="button-plain" onClick={onDone}>
          Dismiss
        </button>
      </div>
    </div>
  );
}

/** ReingestOutcome is what one layer's request in a fan-out returned. The
 * fan-out reports the whole run at once, so each layer's answer is collected
 * rather than resolved into a report of its own. */
export type ReingestOutcome =
  | { layerID: string; kind: 'summary'; summary: IngestSummary }
  | { layerID: string; kind: 'refused'; error: unknown };

/** progressLine states what one finished layer's response carried, in the
 * compact form the run's progress rows read at a glance. The finished report
 * states the full breakdown; a row in a list the reader is watching tick
 * carries the two counts that say whether the layer needs acting on. */
function progressLine(outcome: ReingestOutcome): string {
  if (outcome.kind === 'refused') {
    return 'refused';
  }
  if (outcome.summary.accepted === undefined) {
    return 'recorded';
  }
  const rejected = (outcome.summary.rejected ?? []).length;
  return `${String(outcome.summary.accepted)} accepted · ${String(rejected)} rejected`;
}

/** ReingestRunProgress is the fan-out while it is still running. The registry
 * runs the whole §7.3.1 pipeline inside each request and answers one layer at
 * a time, so a run over several layers holds the page for as long as the
 * layers take together, and the press that started it has to say what it is
 * doing before it ends. Every layer in the run is listed: the ones that have
 * answered carry what their own response returned, the one whose request is
 * open is marked running, and the ones the run has not reached yet are marked
 * queued. Nothing is drawn as progress inside a layer, because the request
 * reports nothing until it returns.
 *
 * "Stop waiting" closes this dialog alone. The requests are already with the
 * registry, which runs each pipeline to its end whatever this tab does, and
 * the run still resolves into its report when the last one answers. */
export function ReingestRunProgress({
  targets,
  outcomes,
  startedAt,
  onStopWaiting,
}: {
  /** targets is every layer the run will reingest, in the order it issues
   * them, so a layer is listed before its own request is opened. */
  targets: string[];
  /** outcomes are the layers that have answered, in the order they answered.
   * The run issues one request at a time, so the layer at this length is the
   * one whose request is open. */
  outcomes: ReingestOutcome[];
  startedAt: number;
  onStopWaiting: () => void;
}) {
  const done = outcomes.length;
  const layerWord = targets.length === 1 ? 'layer' : 'layers';
  return (
    <Modal
      title={`Reingesting ${String(targets.length)} ${layerWord}`}
      description="One request per layer, run in sequence. Keep this tab open. Closing it abandons the wait rather than the ingest already in flight."
      onClose={onStopWaiting}
    >
      <div className="run-progress modal-body" aria-label="Reingest all progress">
        <ul className="run-rows">
          {targets.map((layerID, at) => {
            const outcome = outcomes[at];
            const running = at === done;
            return (
              <li
                key={layerID}
                className={running ? 'run-row run-row-running' : 'run-row'}
                data-testid={`reingest-progress-${layerID}`}
              >
                {outcome === undefined ? (
                  <span
                    className={running ? 'spinner' : 'run-mark run-mark-queued'}
                    aria-hidden="true"
                  />
                ) : (
                  <span className="run-mark run-mark-done" aria-hidden="true">
                    ✓
                  </span>
                )}
                <span className="mono run-row-id">{layerID}</span>
                <span className="run-row-state mono quiet">
                  <span className="run-row-part">
                    {outcome === undefined ? (running ? 'running' : 'queued') : progressLine(outcome)}
                  </span>
                </span>
              </li>
            );
          })}
        </ul>
        <p className="run-progress-foot quiet">
          <span className="mono">
            Elapsed <RunningClock startedAt={startedAt} />
          </span>
          <span className="wait-clock-rule" aria-hidden="true" />
          {/* The count is the one part of the footer that moves when the run
              moves, so it is what is announced. The clock beside it advances
              every second and would otherwise be read out with it. */}
          <span role="status">
            {String(done)} of {String(targets.length)} done
          </span>
          <span className="wait-clock-rule" aria-hidden="true" />
          <span>A layer reports nothing until its request returns.</span>
        </p>
      </div>
      <div className="modal-foot">
        <span className="modal-foot-note quiet">Started {clock(startedAt)}.</span>
        <button type="button" className="button-plain" onClick={onStopWaiting}>
          Stop waiting
        </button>
      </div>
    </Modal>
  );
}

/** counted adds up what the run's summaries carried. A layer the registry
 * only recorded contributes nothing, because it reports no counts. The
 * itemised rows are gathered rather than tallied, so the run report can open
 * the same lists the single-layer report opens instead of presenting a total
 * with nothing behind it. */
function counted(outcomes: ReingestOutcome[]) {
  let accepted = 0;
  let idempotent = 0;
  let lintFailures = 0;
  const rejected: IngestRejection[] = [];
  const conflicts: IngestConflict[] = [];
  const advisories: IngestAdvisory[] = [];
  for (const outcome of outcomes) {
    if (outcome.kind !== 'summary') {
      continue;
    }
    accepted += outcome.summary.accepted ?? 0;
    idempotent += outcome.summary.idempotent ?? 0;
    lintFailures += outcome.summary.lint_failures ?? 0;
    rejected.push(...(outcome.summary.rejected ?? []));
    conflicts.push(...(outcome.summary.conflicts ?? []));
    advisories.push(...(outcome.summary.advisories ?? []));
  }
  return { accepted, idempotent, rejected, conflicts, advisories, lintFailures };
}

/** ReingestRunReport is what "Reingest all" resolves into. The fan-out issues
 * one request per layer, and reporting each one in its own dialog stacked N
 * dialogs over the page, each naming a single layer and none saying which of
 * how many, with a refused layer left as a banner under the stack. The run is
 * one press, so it answers with one surface: the combined counts, a row per
 * layer with what its own response carried, and the layers the registry
 * refused. A refusal that takes a further decision, such as a freeze window,
 * is named here and reingested from its own row, where that decision has its
 * confirmation.
 *
 * The fan-out is client-side, so every layer's rejections, conflicts, and
 * advisories are already in hand. The run report therefore states what needs
 * attention and lists the advisories on the same terms the single-layer
 * report does, and each layer's line carries its own lint failures, so the
 * aggregate lint count is attributable to a layer rather than being a total
 * the reader can only recover from the copied text. */
export function ReingestRunReport({
  outcomes,
  startedAt,
  finishedAt,
  onDone,
  trigger,
}: {
  outcomes: ReingestOutcome[];
  startedAt: number;
  finishedAt: number;
  onDone: () => void;
  /** trigger is the control the run was started from. The report opens over
   * the run's progress dialog and replaces it, so the progress dialog is what
   * held focus when the report mounted; handing focus back to it would hand
   * it to a node that has left the document, and the reader would resume on
   * the document body a whole shell away from the table. */
  trigger: RefObject<HTMLElement | null>;
}) {
  const totals = counted(outcomes);
  const refused = outcomes.filter((outcome) => outcome.kind === 'refused');
  const layerWord = outcomes.length === 1 ? 'layer' : 'layers';
  const [detail, setDetail] = useState<IngestDetail | null>(null);
  return (
    <Modal
      title="Reingest all finished"
      description={`${String(outcomes.length)} ${layerWord} · ${elapsed(finishedAt - startedAt)}`}
      onClose={onDone}
      handBack={() => trigger.current}
      wide
    >
      <section className="ingest-report modal-body" aria-label="Reingest all result">
        {detail !== null && (
          <IngestDetailTabs
            open={detail}
            onOpen={setDetail}
            accepted={[]}
            rejected={totals.rejected}
            conflicts={totals.conflicts}
            advisories={totals.advisories}
          />
        )}
        {detail === null && (
          <>
            <div className="stats" aria-label="Ingest counts across the run">
              <Stat label="accepted" count={totals.accepted} tone="ok" />
              <Stat label="unchanged" count={totals.idempotent} />
              <Stat
                label="rejected"
                count={totals.rejected.length}
                tone="danger"
                onOpen={() => {
                  setDetail('rejected');
                }}
              />
              <Stat
                label="conflicts"
                count={totals.conflicts.length}
                tone="accent"
                onOpen={() => {
                  setDetail('conflicts');
                }}
              />
              <Stat label="lint failures" count={totals.lintFailures} caption="count only" />
            </div>
            <NeedsAttention
              rejected={totals.rejected.length}
              conflictList={totals.conflicts}
              lintFailures={totals.lintFailures}
              onOpen={setDetail}
            />
            {refused.length > 0 && (
              <section className="attention" aria-label="Refused layers">
                <p className="label">Refused · {refused.length}</p>
                {refused.map((outcome) => (
                  <div key={outcome.layerID} className="attention-row attention-stack attention-danger">
                    <p className="attention-head">
                      <span className="mono attention-id">{outcome.layerID}</span>
                      <Badge tone="quiet">{refusalCode(outcome)}</Badge>
                    </p>
                    <p className="attention-text">{refusalMessage(outcome)}</p>
                  </div>
                ))}
                <p className="quiet">
                  Reingest a refused layer from its own row, which carries the remediation its refusal states.
                </p>
              </section>
            )}
            {totals.advisories.length > 0 && (
              <AdvisoryList
                advisories={totals.advisories.slice(0, advisoryPreview)}
                total={totals.advisories.length}
                onSeeAll={
                  totals.advisories.length > advisoryPreview
                    ? () => {
                        setDetail('advisories');
                      }
                    : undefined
                }
              />
            )}
            <section aria-label="What each layer returned">
              <p className="label">Layers · {outcomes.length}</p>
              <ul className="run-rows run-report-rows">
                {outcomes.map((outcome) => {
                  const refusedLayer = outcome.kind === 'refused';
                  return (
                    <li key={outcome.layerID} className="run-row" data-testid={`reingest-layer-${outcome.layerID}`}>
                      <span
                        className={refusedLayer ? 'run-mark run-mark-refused' : 'run-mark run-mark-done'}
                        aria-hidden="true"
                      >
                        {refusedLayer ? '!' : '✓'}
                      </span>
                      <span className="mono run-row-id">{outcome.layerID}</span>
                      <span className="run-row-state mono quiet">
                        {layerParts(outcome).map((part, at) => (
                          <Fragment key={part}>
                            {at > 0 && <span className="run-row-sep"> · </span>}
                            <span className="run-row-part">{part}</span>
                          </Fragment>
                        ))}
                      </span>
                    </li>
                  );
                })}
              </ul>
            </section>
          </>
        )}
      </section>
      <div className="modal-foot">
        <span className="modal-foot-note mono quiet">finished {clock(finishedAt)}</span>
        <CopyButton value={runText(outcomes, finishedAt)} label="Copy summary" />
        {detail !== null && <BackToSummary onBack={setDetail} />}
        <button type="button" className="button primary" onClick={onDone}>
          Done
        </button>
      </div>
    </Modal>
  );
}

/** refusalCode and refusalMessage read a refused layer's envelope. A refusal
 * that carries no envelope is a transport failure, which is the code the API
 * surface answers with for one. */
function refusalCode(outcome: ReingestOutcome): string {
  const envelope = outcome.kind === 'refused' && outcome.error instanceof ApiError ? outcome.error : null;
  return envelope?.label ?? 'registry.unavailable';
}

function refusalMessage(outcome: ReingestOutcome): string {
  if (outcome.kind !== 'refused') {
    return '';
  }
  return outcome.error instanceof ApiError ? outcome.error.message : String(outcome.error);
}

/** layerParts states what one layer's response carried, in the same words the
 * single-layer report's cards use. Each count is returned on its own so the
 * row can keep it unbroken: set as one string, the breakdown wrapped inside a
 * count and left "0" on one line with "lint failures" on the next. */
function layerParts(outcome: ReingestOutcome): string[] {
  if (outcome.kind === 'refused') {
    return ['refused'];
  }
  const summary = outcome.summary;
  if (summary.accepted === undefined) {
    return ['recorded', 'this registry runs no pipeline inside the request'];
  }
  return [
    `${String(summary.accepted)} accepted`,
    `${String(summary.idempotent ?? 0)} unchanged`,
    `${String((summary.rejected ?? []).length)} rejected`,
    `${String((summary.conflicts ?? []).length)} conflicts`,
    `${String(summary.lint_failures ?? 0)} lint failures`,
  ];
}

/** runText is the whole run as plain text, for a reader who carries the
 * outcome into an issue or a chat message. Each layer contributes what the
 * single-layer copy states, and a refused layer contributes its code and its
 * message. */
export function runText(outcomes: ReingestOutcome[], finishedAt: number): string {
  const totals = counted(outcomes);
  const lines = [
    `Reingest all finished ${clock(finishedAt)}: ${String(outcomes.length)} ${outcomes.length === 1 ? 'layer' : 'layers'}`,
    `${String(totals.accepted)} accepted, ${String(totals.idempotent)} unchanged, ${String(totals.rejected.length)} rejected, ${String(totals.conflicts.length)} conflicts, ${String(totals.lintFailures)} lint failures`,
  ];
  for (const outcome of outcomes) {
    if (outcome.kind === 'refused') {
      lines.push(`refused ${outcome.layerID} ${refusalCode(outcome)}: ${refusalMessage(outcome)}`);
      continue;
    }
    lines.push(summaryText(outcome.layerID, outcome.summary, finishedAt));
  }
  return lines.join('\n');
}
