// The usage report's figures as the UI states them: the counts of a list's
// artifacts read in one request, the names of the clients and harnesses,
// and the days and numbers the surfaces print.

import { useEffect, useMemo, useRef, useState } from 'react';

import type { UsageCounts, UsagePeriod, UsageReport } from './api';
import { usageReport } from './api';
import { useAsync } from './useAsync';

/** usageListDays is the window every artifact's usage line and rail section
 * covers (§13.10). */
export const usageListDays = 30;

/** The names the UI gives the report's counts, and the definitions their
 * tooltips state. The report's loads are on-demand loads: an agent, an SDK
 * program, a CLI command, or the web UI fetched the artifact when it needed
 * it. Its syncs
 * are preloads: podium sync wrote the artifact into a workspace ahead of
 * time, and the harness then reads the local copy, which the registry never
 * sees. The API, the CLI, and the docs keep the names loads and syncs. The
 * last loaded day is the latest one within the window read (§8.7). */
export const usageHints = {
  loads: 'Fetched from the registry when an agent, an SDK program, a CLI command, or the web UI needed it.',
  syncs:
    'Copied into a workspace ahead of time by podium sync. Each sync run counts once per artifact, and later use of the local copy is not counted.',
  searchHits: 'Appeared in the first 10 results of a search with a query.',
  allLoads: 'On-demand loads and preloads together.',
  lastLoaded:
    'The last day in this window on which an agent, an SDK program, a CLI command, or the web UI loaded the artifact on demand.',
} as const;

/** usageMaxArtifacts is the most artifacts one usage read names (§8.7); a
 * list that shows more reads them in several reads. */
export const usageMaxArtifacts = 500;

/** usagePageMax is the largest page the report returns (§8.7). */
const usagePageMax = 200;

/** UsageCell is the usage one row states: placeholders while the list's read
 * is in flight, or the counts it answered. A read that failed has no cell,
 * and the row leaves the line out (§13.10). */
export type UsageCell = { state: 'loading' } | { state: 'ready'; counts: UsageCounts };

const noCounts: UsageCounts = { loads: 0, syncs: 0, search_hits: 0 };

/** readArtifactUsage reads the last 30 days of each named artifact's counts.
 * It names at most usageMaxArtifacts artifacts and follows the report's
 * cursor until the list is complete, because a page holds at most 200 entries.
 * An artifact the report leaves out, which is how it answers one the caller
 * cannot see, is given no counts, so a hidden artifact and an unused one read
 * the same.
 *
 * Spec: §8.7, §13.10 */
export async function readArtifactUsage(ids: readonly string[]): Promise<Map<string, UsageCounts>> {
  const named = ids.slice(0, usageMaxArtifacts);
  const out = new Map<string, UsageCounts>();
  if (named.length === 0) {
    return out;
  }
  let cursor: string | undefined;
  // Five hundred artifacts fill at most three pages, so the loop stops there
  // even if a response kept answering a cursor.
  for (let pages = 0; pages < Math.ceil(usageMaxArtifacts / usagePageMax); pages++) {
    const page: UsageReport = await usageReport({
      days: usageListDays,
      artifacts: named,
      limit: usagePageMax,
      cursor,
    });
    for (const artifact of page.artifacts) {
      out.set(artifact.artifact_id, {
        loads: artifact.loads,
        syncs: artifact.syncs,
        search_hits: artifact.search_hits,
      });
    }
    if (page.next_cursor === null) {
      break;
    }
    cursor = page.next_cursor;
  }
  return out;
}

/** useArtifactUsage reads the usage of the artifacts a list shows and
 * answers each row's cell. It reads only the identifiers it has not read
 * before, once the list rendered them, so a list that grows by a page reads
 * that page's rows alone, and the rows already shown keep their figures
 * rather than turning back into placeholders. A list longer than
 * usageMaxArtifacts is read in several reads of at most that many, so every
 * row gets a figure. A row whose read is in flight is a placeholder, and a row
 * whose read failed has no cell, so no row states a count that was not read.
 *
 * Spec: §13.10, §8.7 */
export function useArtifactUsage(ids: readonly string[]): (id: string) => UsageCell | undefined {
  // known holds every answered identifier: its counts, or null where its read
  // failed. asked holds every identifier a read was issued for, so an
  // identifier is read once for the life of the list.
  const [known, setKnown] = useState<ReadonlyMap<string, UsageCounts | null>>(() => new Map());
  const asked = useRef(new Set<string>());
  const live = useRef(true);
  useEffect(() => {
    live.current = true;
    return () => {
      live.current = false;
    };
  }, []);
  const key = ids.join('\n');
  useEffect(() => {
    const unread = [...new Set(ids)].filter((id) => !asked.current.has(id));
    for (let start = 0; start < unread.length; start += usageMaxArtifacts) {
      const named = unread.slice(start, start + usageMaxArtifacts);
      for (const id of named) {
        asked.current.add(id);
      }
      const settle = (answer: (id: string) => UsageCounts | null) => {
        if (!live.current) {
          return;
        }
        setKnown((prior) => {
          const next = new Map(prior);
          for (const id of named) {
            next.set(id, answer(id));
          }
          return next;
        });
      };
      readArtifactUsage(named).then(
        (counts) => {
          settle((id) => counts.get(id) ?? noCounts);
        },
        () => {
          settle(() => null);
        },
      );
    }
    // The identifiers are what the read keys on, joined so a list that
    // re-renders with the same rows does not run the effect again.
  }, [key]);
  return useMemo(
    () => (id: string) => {
      const counts = known.get(id);
      if (counts === undefined) {
        return { state: 'loading' };
      }
      return counts === null ? undefined : { state: 'ready', counts };
    },
    [known],
  );
}

/** RailUsage is what the artifact rail's usage section draws: placeholders
 * while its read is in flight, or the counts, the daily series, and the last
 * days once it answered. A failed read has no value, and the section is not
 * rendered (§13.10). */
export type RailUsage =
  | { state: 'loading' }
  | {
      state: 'ready';
      counts: UsageCounts;
      series: UsagePeriod[];
      lastLoaded: string | null;
      lastSynced: string | null;
      today: string;
      /** copyLayer is the layer the figures were read with as `copy_layer`,
       * and the empty string where they were read without one. */
      copyLayer: string;
    };

/** RailCopy names the copy whose uses the rail counts. `layer` is sent as
 * `copy_layer`, so the figures count only the rows recorded under that layer
 * for the ID, and the empty string sends none. `known` is false until the
 * viewer knows which copy it displays: on an address that names no layer that
 * is the response serving the page, and no figure is read before it. */
export interface RailCopy {
  layer: string;
  known: boolean;
}

/** useRailUsage reads the last 30 days of the copy the viewer displays, by
 * day, on a request of its own, which the page issues beside the artifact
 * read rather than before it. An artifact the caller cannot see comes back as
 * no entry, which reads as no activity, the same as an artifact nobody used,
 * and a copy in a layer the caller cannot see is answered the same way.
 *
 * Spec: §13.10, §8.7 */
export function useRailUsage(id: string, copy: RailCopy = { layer: '', known: true }): RailUsage | undefined {
  const read = useAsync(
    async () =>
      copy.known
        ? usageReport({
            days: usageListDays,
            artifacts: [id],
            copy_layer: copy.layer === '' ? undefined : copy.layer,
            granularity: 'day',
            limit: 1,
          })
        : null,
    [id, copy.layer, copy.known],
  );
  return useMemo((): RailUsage | undefined => {
    if (read.loading || !copy.known) {
      return { state: 'loading' };
    }
    const report = read.value;
    if (report === null) {
      return undefined;
    }
    const entry = report.artifacts.find((artifact) => artifact.artifact_id === id);
    return {
      state: 'ready',
      counts: entry === undefined ? noCounts : entry,
      series: entry?.series ?? [],
      lastLoaded: entry?.last_loaded ?? null,
      lastSynced: entry?.last_synced ?? null,
      today: report.to,
      copyLayer: copy.layer,
    };
  }, [read.loading, read.value, id, copy.known, copy.layer]);
}

/** formatCount prints a count with thousands separators. */
export function formatCount(n: number): string {
  return n.toLocaleString('en-US');
}

/** relativeDay states a UTC day relative to today: "today", "yesterday", "N
 * days ago" within a month, and the date itself beyond, so the figure stays
 * readable without a calendar. A null day is an em dash. */
export function relativeDay(day: string | null, today: string): string {
  if (day === null || day === '') {
    return '—';
  }
  const ms = Date.parse(`${today}T00:00:00Z`) - Date.parse(`${day}T00:00:00Z`);
  const days = Math.round(ms / 86_400_000);
  if (Number.isNaN(days) || days < 0) {
    return day;
  }
  if (days === 0) {
    return 'today';
  }
  if (days === 1) {
    return 'yesterday';
  }
  return days < 31 ? `${String(days)} days ago` : day;
}

/** BreakdownPart is one named share of a breakdown bar. */
export interface BreakdownPart {
  name: string;
  count: number;
}

/** breakdownParts turns a breakdown into the parts a bar draws: each client's
 * or harness's loads plus syncs, largest first and named as the report names
 * it (§13.10), with the `other` part and then the `unknown` part last
 * whatever their size, and parts with nothing dropped. */
export function breakdownParts(breakdown: Record<string, UsageCounts>): BreakdownPart[] {
  const parts = Object.entries(breakdown)
    .map(([name, counts]) => ({ name, count: counts.loads + counts.syncs }))
    .filter((part) => part.count > 0)
    .sort((a, b) => b.count - a.count || a.name.localeCompare(b.name));
  const rank = (name: string) => (name === 'unknown' ? 2 : name === 'other' ? 1 : 0);
  return [...parts].sort((a, b) => rank(a.name) - rank(b.name));
}
