// The trust coverage page. It answers one question per layer: how much of what
// the layer serves the registry verified at ingest, and what failed. Two reads
// back it. The §7.3.5 coverage report carries every count and the failed
// artifacts, and the §7.3.1 layer list carries each layer's trust mode, which
// the report does not. The report is the page's own read; the layer list is
// an addition to it, so a list that fails or answers no layers, as it answers
// an anonymous caller, leaves the page without the Mode column and the "mode
// none" figure rather than failing it (§13.10).

import { useEffect, useRef, useState } from 'react';

import type { AttestationCoverage, LayerCoverage, LayerRecord } from '../api';
import { attestationCoverage, listLayers } from '../api';
import { TrustModeMark } from '../components/AttestationMarks';
import { EmptyState, ErrorState, Loading } from '../components/primitives';
import { criticalTypes, failedClause, percentLabel, riskOrder, verifiedShare } from '../coverage';
import { artifactHref, layersHref } from '../route';
import { useAsync, useErrorReport } from '../useAsync';
import { TableRegion } from '../components/TableRegion';

/** failedShown is how many failed artifacts a layer's cell lists before it
 * offers the rest behind a control. The list wraps inside its cell, so on a
 * phone, where the Failed column starts off-screen, a longer list makes the
 * row tall while the reader cannot yet see why. */
export const failedShown = 3;

/** failedStep is how many more failed artifacts each press of the control
 * lists. The report does not cap a layer's failed artifacts, so listing all
 * of them in one press could put thousands of links into one cell. */
export const failedStep = 50;

/** modeWait is how long, in milliseconds, the page holds the table for the
 * layer list once the report has arrived. Within it the table is drawn once,
 * with the columns it keeps; past it the table is drawn without the Mode
 * column, which joins the table if the list answers later, so a list read
 * that stalls never holds the counts back. No existing constant covers a
 * read that one surface waits on for another. */
export const modeWait = 1000;

/** layerModes reads the layer list into each layer's stored trust mode, and
 * answers null where the list failed or holds no layer, which is how the page
 * knows to leave the modes out. */
async function layerModes(): Promise<Map<string, string> | null> {
  let layers: LayerRecord[];
  try {
    layers = await listLayers();
  } catch {
    return null;
  }
  if (layers.length === 0) {
    return null;
  }
  return new Map(layers.map((layer) => [layer.id, layer.trust_mode ?? '']));
}

/** TrustCoverage is the page at #/layers/coverage.
 *
 * Spec: §13.10, §7.3.5 (Attestation coverage) */
export function TrustCoverage({ onError }: { onError: (err: unknown) => void }) {
  const report = useAsync(() => attestationCoverage(), []);
  const modes = useAsync(() => layerModes(), []);
  // The report is a catalog read taken with the caller's identity, so its
  // outcome goes to the shell, where the catalog-scope rule decides what an
  // identity refusal renders.
  useErrorReport(report.error, onError);
  const [waited, setWaited] = useState(false);
  const reportArrived = report.value !== null;
  useEffect(() => {
    if (!reportArrived || !modes.loading) {
      return;
    }
    const timer = setTimeout(() => {
      setWaited(true);
    }, modeWait);
    return () => {
      clearTimeout(timer);
    };
  }, [reportArrived, modes.loading]);
  const drawn = report.value !== null && (!modes.loading || waited);
  return (
    <section className="surface coverage" aria-label="Trust coverage">
      <nav className="breadcrumb" aria-label="Breadcrumb">
        <a href={layersHref}>Layers</a>
        <span className="breadcrumb-sep" aria-hidden="true">
          /
        </span>
        <span className="breadcrumb-here" aria-current="page">
          Trust coverage
        </span>
      </nav>
      <h1>Trust coverage</h1>
      {report.error !== null && (
        <ErrorState error={report.error} title="The coverage report did not load." onRetry={report.reload} />
      )}
      {/* The page holds the table for the layer list for modeWait at most,
          so in the usual case the table is drawn once with the columns it
          keeps, and a stalled list leaves the counts readable without the
          modes. */}
      {report.error === null && !drawn && <Loading label="Loading the coverage report." />}
      {report.value !== null && drawn && (
        <CoverageBody report={report.value} modes={modes.loading ? null : modes.value} />
      )}
    </section>
  );
}

function CoverageBody({ report, modes }: { report: AttestationCoverage; modes: Map<string, string> | null }) {
  if (report.totals.artifacts === 0) {
    return (
      <EmptyState title="No artifacts to count">
        The layers you can see serve no artifacts, so there is nothing to verify.
      </EmptyState>
    );
  }
  const share = verifiedShare(report.totals) ?? 0;
  const modeNone = modes === null ? 0 : report.layers.filter((layer) => modes.get(layer.layer) === 'none').length;
  return (
    <>
      <ul className="coverage-figures" data-testid="coverage-figures">
        <li>
          <span className="coverage-figure">{percentLabel(share)}</span> of visible artifacts verified
        </li>
        <li>
          <span className="coverage-figure">{report.totals.failed}</span> failed
          {failedClause(report.totals)}
        </li>
        {modes !== null && (
          <li>
            <span className="coverage-figure">{modeNone}</span> {modeNone === 1 ? 'layer' : 'layers'} with mode
            none
          </li>
        )}
      </ul>
      <TableRegion label="Coverage by layer">
        <table className="data-table coverage-table">
          <caption className="assistive-only">
            Attestation coverage by layer, layers with a failed hook or MCP server first, then by lowest verified
            share
          </caption>
          <thead>
            <tr>
              <th scope="col" className="column-label">
                Layer
              </th>
              {modes !== null && (
                <th scope="col" className="column-label">
                  Mode
                </th>
              )}
              <th scope="col" className="column-label num">
                Artifacts
              </th>
              <th scope="col" className="column-label">
                Verified
              </th>
              <th scope="col" className="column-label">
                Failed
              </th>
            </tr>
          </thead>
          <tbody>
            {riskOrder(report.layers).map((layer) => (
              <CoverageRow key={layer.layer} layer={layer} modes={modes} />
            ))}
          </tbody>
        </table>
      </TableRegion>
    </>
  );
}

/** notListed is what the Mode column states for a layer the report names and
 * the layer list does not. */
const notListed = 'The layer list does not include this layer.';

function CoverageRow({ layer, modes }: { layer: LayerCoverage; modes: Map<string, string> | null }) {
  const mode = modes?.get(layer.layer);
  return (
    <tr data-testid="coverage-row">
      <th scope="row" className="mono coverage-layer">
        {layer.layer}
      </th>
      {modes !== null && (
        <td>
          {mode === undefined ? (
            // The list answered other layers and not this one, which a write
            // between the two reads can cause. Drawing the empty mode would
            // state `default`, a mode the list did not report. The statement
            // is text in the cell, because a title on a dash reaches neither
            // a keyboard nor a touch reader nor most screen readers; the dash
            // is hidden from assistive technology, which reads the statement
            // (§13.10).
            <>
              <span className="quiet" aria-hidden="true" title={notListed}>
                –
              </span>
              <span className="assistive-only" data-testid="coverage-mode-unlisted">
                {notListed}
              </span>
            </>
          ) : (
            <TrustModeMark mode={mode} />
          )}
        </td>
      )}
      <td className="mono num">{layer.artifacts}</td>
      <td>
        <VerifiedCell layer={layer} />
      </td>
      <td>
        <FailedCell layer={layer} />
      </td>
    </tr>
  );
}

/** VerifiedCell is a bar of the layer's verified share and the verified
 * count. The bar is an image whose text alternative states the count, the
 * total, and the share, so a reader who cannot see the bar hears it. */
function VerifiedCell({ layer }: { layer: LayerCoverage }) {
  const share = verifiedShare(layer);
  const label =
    share === null
      ? 'No artifacts'
      : `${String(layer.verified)} of ${String(layer.artifacts)} verified, ${percentLabel(share)}`;
  return (
    <span className="coverage-verified">
      <span className="coverage-bar" role="img" aria-label={label} title={label}>
        <span className="coverage-bar-fill" style={{ width: `${((share ?? 0) * 100).toFixed(1)}%` }} />
      </span>
      <span className="mono" aria-hidden="true">
        {layer.verified}
      </span>
    </span>
  );
}

/** FailedCell is the failed count and each failed artifact with its type,
 * linked to the artifact viewer, which states the failure. A layer that
 * failed nothing reads "none", or "not checked" where the registry evaluated
 * none of its artifacts, so a layer under mode none does not read as one
 * that passed. */
function FailedCell({ layer }: { layer: LayerCoverage }) {
  const [count, setCount] = useState(failedShown);
  // The index of the first artifact a press listed. The control that was
  // pressed leaves the page once the list is complete, and the press listed
  // links the reader has not reached, so focus moves to the first of them, as
  // the search page's continuation moves it to the first appended result.
  const [focusFrom, setFocusFrom] = useState<number | null>(null);
  const list = useRef<HTMLUListElement>(null);
  useEffect(() => {
    if (focusFrom === null) {
      return;
    }
    setFocusFrom(null);
    list.current?.querySelectorAll<HTMLAnchorElement>('a')[focusFrom]?.focus();
  }, [focusFrom]);
  if (layer.failed === 0) {
    const unchecked = layer.artifacts > 0 && layer.not_evaluated === layer.artifacts;
    return <span className="quiet">{unchecked ? 'not checked' : 'none'}</span>;
  }
  const listed = layer.failed_artifacts.slice(0, count);
  const rest = layer.failed_artifacts.length - listed.length;
  const next = Math.min(failedStep, rest);
  return (
    <span className="coverage-failed">
      <span className="mono coverage-failed-count">{layer.failed}</span>
      <ul className="coverage-failed-list" ref={list} aria-label={`Failed artifacts in ${layer.layer}`}>
        {listed.map((artifact) => (
          <li key={artifact.id}>
            <a className="mono" href={artifactHref(artifact.id)}>
              {artifact.id}
            </a>{' '}
            <span
              className={
                (criticalTypes as readonly string[]).includes(artifact.type) ? 'coverage-type-critical' : 'quiet'
              }
            >
              ({artifact.type})
            </span>
          </li>
        ))}
      </ul>
      {rest > 0 && (
        <button
          type="button"
          className="coverage-more"
          onClick={() => {
            setFocusFrom(listed.length);
            setCount(listed.length + next);
          }}
        >
          {next === rest ? `Show ${String(rest)} more` : `Show ${String(next)} more of ${String(rest)}`}
        </button>
      )}
    </span>
  );
}
