// Following the ingest cycle a layer update requests. An update that changes
// a layer's trust policy requests a cycle under the new policy (§4.7.11), and
// the registry answers the update before the cycle ends, so the layer list
// the panel re-reads on that answer still carries the times of the previous
// cycle. The panel would then state "Last ingest 3h ago" beside a layer whose
// cycle finished a second later, until the page was loaded again.
//
// The follow re-reads the layer list on a short interval until the layer's
// last check or last ingest moves, and then has the surface read again, so
// the row states the result of the cycle the update started. The follow is
// bounded: a cycle that takes longer, or one the registry refuses, ends it
// after a few seconds with the same re-read, and the row then states what
// the registry holds at that time.

import { useCallback, useEffect, useRef } from 'react';

import type { LayerRecord } from '../api';
import { listLayers } from '../api';

/** CycleWatch names the layer an update requested a cycle of, with the two
 * times a finished cycle moves, as the registry reported them in its answer
 * to the update. */
export interface CycleWatch {
  id: string;
  checkedAt: string;
  ingestedAt: string;
}

/** cycleFollow bounds the follow: the interval between two reads of the
 * layer list, and the number of reads before it gives up. Together they
 * hold the follow to four seconds. */
export const cycleFollow = { intervalMs: 500, reads: 8 };

/** cycleWatch is the watch for a layer the registry returned from an
 * update. */
export function cycleWatch(layer: LayerRecord): CycleWatch {
  return {
    id: layer.id,
    checkedAt: layer.attestation_checked_at ?? '',
    ingestedAt: layer.last_ingested_at ?? '',
  };
}

/** cycleMoved reports whether a listed layer's last check or last ingest
 * differs from the watch, which is what a finished cycle changes. */
export function cycleMoved(row: LayerRecord, watch: CycleWatch): boolean {
  return (row.attestation_checked_at ?? '') !== watch.checkedAt || (row.last_ingested_at ?? '') !== watch.ingestedAt;
}

/**
 * useCycleFollow returns the function that starts a follow. `settle` is the
 * surface's own re-read, which runs once when the watched layer's cycle has
 * moved, when the layer is no longer listed, when a read fails, or when the
 * bound is reached. Follows of different layers run on their own, so two
 * updates of two layers follow both. A second update of the same layer
 * replaces the follow of the first: the second update's answer carries the
 * times its own cycle moves, and two follows of one layer would read the list
 * twice as often for nothing. The follows end when the surface unmounts, and
 * no read they issued settles anything after that.
 *
 * Spec: §13.10 (Layer panel), §4.7.11 (Re-evaluation)
 */
export function useCycleFollow(settle: () => void): (watch: CycleWatch) => void {
  // The latest settle is read when a follow ends, so a follow started on one
  // render re-reads through the surface as it is when the follow ends.
  const latest = useRef(settle);
  latest.current = settle;
  // running maps a layer ID to the stop of the follow running for it.
  const running = useRef(new Map<string, () => void>());
  useEffect(() => {
    const follows = running.current;
    return () => {
      for (const stop of follows.values()) {
        stop();
      }
      follows.clear();
    };
  }, []);
  return useCallback((watch: CycleWatch) => {
    running.current.get(watch.id)?.();
    let live = true;
    let timer: ReturnType<typeof setTimeout> | undefined;
    const stop = () => {
      live = false;
      clearTimeout(timer);
    };
    running.current.set(watch.id, stop);
    const end = () => {
      if (!live) {
        return;
      }
      stop();
      running.current.delete(watch.id);
      latest.current();
    };
    const read = (left: number) => {
      timer = setTimeout(() => {
        listLayers().then(
          (rows) => {
            if (!live) {
              return;
            }
            const row = rows.find((candidate) => candidate.id === watch.id);
            if (row === undefined || cycleMoved(row, watch) || left <= 1) {
              end();
              return;
            }
            read(left - 1);
          },
          () => {
            end();
          },
        );
      }, cycleFollow.intervalMs);
    };
    read(cycleFollow.reads);
  }, []);
}
