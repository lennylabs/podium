// The trust coverage page's arithmetic: the order its layers are listed in,
// the share each states, and the figures above the table. The page draws what
// these return, so the rules a reader relies on, which layer comes first and
// what a percentage rounds to, are stated once and tested apart from the
// markup.

import type { CoverageCounts, CoverageTotals, LayerCoverage } from './api';

/** criticalTypes are the types whose failure the page ranks first. A hook
 * runs on the harness's events and an MCP server runs as a process, so a
 * failed one of either runs code nobody verified, where a failed skill or
 * rule is text an agent reads. */
export const criticalTypes = ['hook', 'mcp-server'] as const;

/** criticalFailures counts the failed artifacts of the critical types. */
export function criticalFailures(totals: CoverageTotals): number {
  return criticalTypes.reduce((sum, type) => sum + (totals.by_type[type]?.failed ?? 0), 0);
}

/** verifiedShare is the share of the counted artifacts the registry serves
 * as verified, from 0 to 1, and null for a set that counts no artifact,
 * which has no share to state. */
export function verifiedShare(counts: CoverageCounts): number | null {
  return counts.artifacts === 0 ? null : counts.verified / counts.artifacts;
}

/** riskOrder lists the layers by risk: a layer with a failed hook or MCP
 * server first, then the lowest verified share, and a layer that counts no
 * artifact last, because it serves nothing to be at risk from. Layers that
 * tie keep the report's order, which is precedence order, so the order a
 * reader sees moves only where the risk differs.
 *
 * Spec: §13.10 */
export function riskOrder(layers: LayerCoverage[]): LayerCoverage[] {
  const rank = (layer: LayerCoverage): [number, number] => {
    const share = verifiedShare(layer);
    if (share === null) {
      return [2, 0];
    }
    return [criticalFailures(layer) > 0 ? 0 : 1, share];
  };
  return layers
    .map((layer, index) => ({ layer, index, key: rank(layer) }))
    .sort((a, b) => a.key[0] - b.key[0] || a.key[1] - b.key[1] || a.index - b.index)
    .map((entry) => entry.layer);
}

/** percentLabel states a share as a whole percentage. A share that is not
 * whole never rounds to a whole: 0.996 reads 99% rather than 100%, so a page
 * never says everything is verified while an artifact is not, and 0.004
 * reads <1% rather than 0%, so a verified artifact is never stated away. */
export function percentLabel(share: number): string {
  if (share > 0 && share < 0.01) {
    return '<1%';
  }
  const percent = Math.round(share * 100);
  if (percent === 100 && share < 1) {
    return '99%';
  }
  return `${String(percent)}%`;
}

/** failedClause names how many of the failed artifacts are hooks and MCP
 * servers, the types the page ranks first, as the text after "N failed". It
 * is empty where none is. */
export function failedClause(totals: CoverageTotals): string {
  const hooks = totals.by_type.hook?.failed ?? 0;
  const servers = totals.by_type['mcp-server']?.failed ?? 0;
  const hookWords = hooks === 1 ? 'a hook' : 'hooks';
  const serverWords = servers === 1 ? 'an MCP server' : 'MCP servers';
  if (hooks > 0 && servers > 0) {
    return `, ${String(hooks)} of them ${hookWords} and ${String(servers)} ${serverWords}`;
  }
  if (hooks > 0) {
    return `, ${String(hooks)} of them ${hookWords}`;
  }
  if (servers > 0) {
    return `, ${String(servers)} of them ${serverWords}`;
  }
  return '';
}
