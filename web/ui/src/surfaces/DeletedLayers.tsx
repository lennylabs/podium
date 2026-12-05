// What is still recoverable. Unregistering a layer removes its artifacts from
// every caller's effective view at once and soft-deletes the layer for a
// retention window, so the panel carries a surface for the layers that have
// not been erased. It is a page of its own rather than a section inside the
// panel, because it carries a table and the panel carries another: rendered
// together, the reader gets two stacked tables and the precedence label and
// the layer rows are pushed down by the height of this one.
//
// The question this surface answers is how long is left, so every row states
// the date it was unregistered, the date it is erased on, and how much of the
// window remains. A row inside the accent window says so, because that is the
// row a reader has to act on today.

import type { RefObject } from 'react';
import { useRef, useState } from 'react';

import { accentDays, daysLeft, erasesOn, recoveryDays, unregisteredOn } from './recovery';
import { EmptyState, ErrorState, Loading } from '../components/primitives';
import { layersHref } from '../route';
import { takeFocus } from '../components/focus';
import { LayerWarnings } from '../components/LayerWarnings';
import { SourceCell } from '../components/SourceCell';
import type { LayerCapabilities } from '../session';
import { mayTake } from './layerrights';
import type { LayerRecord } from '../api';
import { ApiError, listDeletedLayers, listLayers, restoreLayer } from '../api';
import { useAsync, useReachReport } from '../useAsync';
import { TableRegion } from '../components/TableRegion';

/** RecoveryHead is the surface's trail and title. The trail leads back to the
 * panel, which is where the reader came from and where the layer this surface
 * restores is listed again. The surface renders it whether or not the read
 * answered, so the page names itself in either state. */
function RecoveryHead({ heading }: { heading: RefObject<HTMLHeadingElement | null> }) {
  return (
    <>
      <nav className="breadcrumb" aria-label="Breadcrumb">
        <a href={layersHref}>Layers</a>
        <span className="breadcrumb-sep" aria-hidden="true">
          /
        </span>
        <span className="breadcrumb-here" aria-current="page">
          Recently unregistered
        </span>
      </nav>
      <h1 ref={heading}>Recently unregistered</h1>
      <p className="lead">A layer stays restorable for {recoveryDays} days, after which it is erased.</p>
    </>
  );
}

export function DeletedLayers({
  subject,
  caps,
  onRestored,
  readOnly,
  onReach,
}: {
  subject: string;
  /** caps is what this deployment's layer endpoints admit this caller on.
   * Restore is a §7.3.1 write, and the rule guards it on the tombstoned
   * record's own source and path, so a caller who owns a tombstoned local
   * layer reads the row and is offered no control on it. */
  caps: LayerCapabilities;
  onRestored: () => void;
  readOnly: boolean;
  /** onReach tells the shell that this read answered, so a shell read that
   * failed during the same outage is re-issued rather than leaving the
   * sidebar stating an outage this table has come back from. */
  onReach: () => void;
}) {
  const deleted = useAsync(() => listDeletedLayers(), []);
  useReachReport(!deleted.loading && deleted.error === null, onReach);
  const [refusal, setRefusal] = useState<unknown>(null);
  // What the last restore did. A restored row leaves the table, and the empty
  // state that follows reports nothing about the write that emptied it, so
  // the outcome is held here and stated the way the panel states a committed
  // reorder.
  const [restored, setRestored] = useState('');
  // The §7.3.1 unapplied-visibility warning the last restore returned. It is
  // held beside the outcome it qualifies and cleared with it.
  const [restoreWarnings, setRestoreWarnings] = useState<string[]>([]);
  // The restored row leaves the table with the button that restored it, so
  // the heading is where focus goes. Left where it was, focus falls to the
  // document body and the reader resumes at the top of the page.
  const heading = useRef<HTMLHeadingElement>(null);

  // The loading state stands in for the surface on the first read alone. A
  // restore re-reads the list, and swapping the whole surface out for the
  // reload unmounts the heading the write hands focus to and the region it
  // reports itself in, which drops both. The surface holds the rows it
  // already has until the reload answers.
  if (deleted.loading && deleted.value === null) {
    return <Loading label="Loading the recoverable layers." />;
  }
  // A refused read stands in for the table alone. The surface keeps its trail,
  // its heading, and the sentence stating the recovery window, because the
  // failure band names the outage and nothing else: a main region carrying a
  // banner and no heading leaves a reader who arrived by the skip link, and a
  // reader navigating by heading, with nothing naming the page they are on
  // (§13.10).
  if (deleted.error !== null) {
    return (
      <section className="surface" aria-label="Recently unregistered">
        <RecoveryHead heading={heading} />
        <ErrorState error={deleted.error} onRetry={deleted.reload} />
      </section>
    );
  }
  const rows = deleted.value ?? [];
  const restore = (id: string) => {
    restoreLayer(id).then(
      (result) => {
        setRefusal(null);
        setRestoreWarnings(result.warnings ?? []);
        deleted.reload();
        onRestored();
        takeFocus(heading.current);
        // The restore response carries the layer ID alone, so the precedence
        // the layer came back at is read from the layer list, which is the
        // same order the panel one link away displays. A list read that
        // fails reports the restore without a position rather than turning a
        // committed write into a refusal.
        listLayers().then(
          (layers) => {
            setRestored(restoredNote(id, layers));
          },
          () => {
            setRestored(restoredNote(id, null));
          },
        );
      },
      (err: unknown) => {
        setRestored('');
        setRestoreWarnings([]);
        setRefusal(err);
      },
    );
  };

  return (
    <section className="surface" aria-label="Recently unregistered">
      <RecoveryHead heading={heading} />
      {rows.length === 0 ? (
        // Restore is the only action this surface offers, and erasure is what
        // happens on its own when the window ends. Naming the empty state
        // after the erase titled it for an operation the reader cannot
        // perform here.
        <EmptyState title="No layers to restore">
          An unregistered layer waits here until its recovery window ends.
        </EmptyState>
      ) : (
        // The table keeps its designed column widths down to a floor and
        // scrolls sideways inside its own container below that, the way the
        // layer panel's table does. Squeezed below that floor, the
        // "Unregistered" header ran out of its cell and abutted "Erased on",
        // and the header row read as one token. The container is focusable so
        // a keyboard reaches the scroll it owns.
        <TableRegion label="Recoverable layers">
          <table className="data-table restore-table">
            <thead>
              <tr>
                {/* The layer panel this table sits one link away from labels its
                    own columns in the section-label style, so these carry the
                    same treatment. Sentence-case sans headers here put two
                    tables the reader crosses in one step into two type
                    systems. */}
                <th>
                  <span className="label">Layer</span>
                </th>
                <th>
                  <span className="label">Source</span>
                </th>
                {/* How much comes back on a restore is the second question
                    this surface answers, so the count has a column of its
                    own. No layer read carries it, so every cell states that
                    it is unreported rather than the column being left out:
                    a missing column reads as a datum that does not exist,
                    and an unreported cell reads as one the registry did not
                    send. */}
                <th>
                  <span className="label">Artifacts</span>
                </th>
                <th>
                  <span className="label">Unregistered</span>
                </th>
                <th>
                  <span className="label">Erased on</span>
                </th>
                {/* The restore column carries no header, on the same terms
                    as the layer panel: the control names itself. */}
                <th />
              </tr>
            </thead>
            <tbody>
              {rows.map((layer) => (
                <DeletedRow
                  key={layer.id}
                  layer={layer}
                  subject={subject}
                  caps={caps}
                  readOnly={readOnly}
                  onRestore={restore}
                />
              ))}
            </tbody>
          </table>
        </TableRegion>
      )}
      {/* The live region is rendered on every state of the surface, empty
          until a restore lands, and it becomes the visible outcome banner
          when it carries text. A region mounted at the moment its text
          arrives is not in the accessibility tree when the change happens,
          and the announcement is dropped. */}
      <p
        className={restored === '' ? 'assistive-only' : 'banner banner-accent'}
        role="status"
        aria-live="polite"
        data-testid="restore-announcement"
      >
        {restored}
      </p>
      {/* §7.3.1: the warning a restore returns is announced through a live
          region mounted on every state of the surface, for the reason the
          announcement above is, and the visible banner below it carries no
          role of its own so the text is not read out twice. */}
      <p className="assistive-only" role="status" aria-live="polite" data-testid="restore-warning-announcement">
        {restoreWarnings.join(' ')}
      </p>
      <LayerWarnings warnings={restoreWarnings} live={false} />
      {refusal !== null && <RestoreRefusal error={refusal} />}
      {/* Spec: §4.6 (Same-ID copies), §8.4. What a restore does, stated
          where the reader decides to press it: the precedence it returns to,
          and that its copies serve again beside the copies other layers
          stored meanwhile, which the button alone does not name. */}
      <p className="quiet">
        Restoring puts the layer back at its previous precedence. Its copies are served again beside the copies other
        layers stored meanwhile, by the same precedence.
      </p>
    </section>
  );
}

/** RestoreRefusal states a refused restore on the envelope's own terms, the
 * way the layer panel states a refused reingest: the code, the message the
 * registry wrote, and the remediation it suggested. A refusal names the
 * layer the ID collided with and the step that clears an expired session,
 * and the code alone carries neither, so the reader is left with a fact
 * they cannot act on and a surface that does not keep the promise its own
 * paragraph makes below it. */
function RestoreRefusal({ error }: { error: unknown }) {
  const envelope = error instanceof ApiError ? error : null;
  return (
    <div className="row-refusal" role="alert">
      <p>
        The registry refused that action and nothing changed.{' '}
        <span className="mono">{envelope?.label ?? 'registry.unavailable'}</span>{' '}
        {envelope !== null ? envelope.message : String(error)}
      </p>
      {envelope !== null && envelope.suggestedAction !== '' && <p>{envelope.suggestedAction}</p>}
    </div>
  );
}

/** restoredNote states what a committed restore did, in the same terms the
 * layer panel states a committed reorder: the layer, and its position counted
 * down the whole table, which is the precedence order the panel is about. The
 * layer list is the order the catalog composes in, so the restored layer's
 * index in it is the precedence it came back at. A list the read did not
 * return, or one the layer is absent from, leaves the position unstated. */
function restoredNote(id: string, layers: LayerRecord[] | null): string {
  if (layers === null) {
    return `${id} is restored.`;
  }
  const at = layers.findIndex((layer) => layer.id === id);
  if (at < 0) {
    return `${id} is restored.`;
  }
  return `${id} is restored at order ${String(at + 1)} of ${String(layers.length)}.`;
}

function DeletedRow({
  layer,
  subject,
  caps,
  readOnly,
  onRestore,
}: {
  layer: LayerRecord;
  subject: string;
  caps: LayerCapabilities;
  readOnly: boolean;
  onRestore: (id: string) => void;
}) {
  const window = recoveryWindow(layer);
  // Spec: §7.3.1 (Layer IDs). The registry refuses the restore of a layer
  // whose ID breaks the layer ID rule, so its row offers none and says why.
  const invalidID = layer.invalid_id === true;
  const mayRestore = !invalidID && mayTake('restore', layer, caps, subject);
  return (
    <tr>
      <td className="mono layer-name">{layer.id}</td>
      <td className="source-col">
        <SourceCell layer={layer} />
      </td>
      {/* The layer read the surface is built on carries no artifact count on
          an active or a tombstoned layer, so the cell states the datum is
          unreported the way the unregistered date does where the record
          carries no tombstone time. */}
      <td className="mono quiet" data-testid={`artifact-count-${layer.id}`}>
        unreported
      </td>
      <td className="mono quiet">{window === null ? 'unreported' : window.unregistered}</td>
      <td>
        {window === null ? (
          // The record carries no tombstone time, so the row states that
          // rather than computing a date from a value it does not hold.
          <span className="quiet">The registry reported no erase date.</span>
        ) : (
          // The cell is a clock: the deadline, how much of the window is
          // left drawn between them, and the count. Stacked, the bar sat
          // directly under the date and read as an underline of it rather
          // than as a gauge of anything.
          <span className="erase-clock">
            {/* The date, the count, and the bar carry the same urgency, so a
                row about to be erased reads as one accented unit rather than
                as a bar that is accent on every row. Off the threshold all
                three are quiet, because a date set in ink on every row is the
                loudest thing in the cell and leaves the accent nothing to
                contrast against. */}
            <span className={window.urgent ? 'mono accent' : 'mono quiet'}>{window.erases}</span>
            <span
              className={window.urgent ? 'depleting depleting-urgent' : 'depleting'}
              role="presentation"
              style={{ ['--remaining' as string]: `${String(window.remaining)}%` }}
            />
            {/* The count is compact enough to sit inside the column beside
                the bar, and the phrase it stands for is carried for a reader
                who hears the row rather than sees the gauge. */}
            <span
              className={window.urgent ? 'mono accent' : 'mono quiet'}
              data-testid={`days-left-${layer.id}`}
              aria-hidden="true"
            >
              {window.left}d{window.urgent ? ' left' : ''}
            </span>
            <span className="assistive-only">{window.left} days left</span>
          </span>
        )}
      </td>
      <td>
        {/* The table repeats one control down its rows, so the visible word
            is read out of its row by a screen reader and every button sounds
            alike. The accessible name carries the layer the way the layer
            panel's per-row controls do. */}
        {invalidID && (
          <span className="quiet" data-testid={`restore-invalid-id-${layer.id}`}>
            Its ID breaks the layer ID rule, so it cannot be restored.
          </span>
        )}
        {mayRestore && (
          <button
            type="button"
            aria-label={`Restore ${layer.id}`}
            disabled={readOnly}
            onClick={() => {
              onRestore(layer.id);
            }}
          >
            Restore
          </button>
        )}
      </td>
    </tr>
  );
}

interface RecoveryWindow {
  unregistered: string;
  erases: string;
  left: number;
  /** remaining is how much of the window is left, as a percentage, which is
   * what the depleting bar draws. */
  remaining: number;
  /** urgent is whether the window is inside the accent threshold, which the
   * date, the count, and the bar all read to decide their tone. */
  urgent: boolean;
}

/** recoveryWindow derives the row's dates from the tombstone the record
 * carries, or null where it carries none. */
function recoveryWindow(layer: LayerRecord): RecoveryWindow | null {
  if (layer.deleted_at === undefined || layer.deleted_at === null || layer.deleted_at === '') {
    return null;
  }
  const at = new Date(layer.deleted_at);
  if (Number.isNaN(at.getTime())) {
    return null;
  }
  const now = Date.now();
  const left = daysLeft(at, now);
  return {
    unregistered: unregisteredOn(at, now),
    erases: erasesOn(at),
    left,
    remaining: Math.round((left / recoveryDays) * 100),
    urgent: left <= accentDays,
  };
}
