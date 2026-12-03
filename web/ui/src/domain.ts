// Labelling a §4.2 domain the catalog reports.

import type { DomainDescriptor } from './api';
import { pathUnder } from './route';

/** domainLabel is the label an entry under `parent` carries. A §4.5.5 sparse
 * chain is collapsed by the server into one entry whose path holds every
 * segment it crossed while its name holds only the last one, so a label drawn
 * from the name puts `finance/ap` on screen as `ap` under the root: it states
 * a position in the hierarchy that domain does not hold, and two domains that
 * end in the same segment become indistinguishable. The label is the whole
 * stretch of path the entry navigates across, which leaves an unfolded entry
 * on its own segment. */
export function domainLabel(path: string, parent: string): string {
  return pathUnder(path, parent);
}

/** splitDomainLabel cuts a label into the ancestry it crosses and the domain
 * it names. A §4.5.5 sparse chain arrives folded into one entry, so its label
 * is a whole stretch of path, and a row too narrow for it clips from the end:
 * `finance/accounting/payables/reconciliation/supplier/ledger` reaches a
 * 268px rail as `finance/accounting/payabl…`, which drops the only part of
 * the label that names the domain the row opens. The two halves are drawn
 * separately so the row yields the ancestry first and keeps the name. The
 * trailing separator stays on the lead, because the halves sit in adjacent
 * boxes and a separator on the name would be clipped away with the ancestry
 * it belongs to. */
export function splitDomainLabel(label: string): { lead: string; name: string } {
  const cut = label.lastIndexOf('/');
  if (cut === -1) {
    return { lead: '', name: label };
  }
  return { lead: label.slice(0, cut + 1), name: label.slice(cut + 1) };
}

/** marksCurrentDomain reports whether the tree entry at `path` under `parent`
 * is the row that holds the domain the reader is on. A §4.5.5 sparse chain is
 * collapsed by the server into one entry, so the levels between `parent` and
 * `path` have no row of their own: a route onto one of them belongs to the
 * chain entry that swallowed it, which is the only row on screen that states
 * where the reader is. Without this the sidebar marks nothing at all on those
 * levels while the chain's own endpoint marks correctly. */
export function marksCurrentDomain(path: string, parent: string, current: string | null): boolean {
  if (current === null) {
    return false;
  }
  if (current === path) {
    return true;
  }
  const prefix = parent === '' ? '' : `${parent}/`;
  return path.startsWith(`${current}/`) && current.startsWith(prefix) && current !== parent;
}

/** scopePaths expands the subtree a load_domain response returned under
 * `parent` into every domain path a scope filter can name. Two structures put
 * a domain somewhere other than an entry's own `path`. A §4.5.5 sparse chain
 * arrives folded into one entry, so a list drawn from the entry paths alone
 * offers `finance/ap` and never `finance`; and an entry that expanded carries
 * its children in its own `subdomains`, so a list drawn from the top level
 * alone offers `edge` and never `edge/child-one`. Both are domains the browser
 * navigates to and the search matches by prefix, so the walk descends into
 * every entry's subtree and each entry contributes its intermediate segments
 * as well as itself, in root-to-leaf order and without repeating a path two
 * entries share. */
export function scopePaths(
  subdomains: DomainDescriptor[],
  parent: string,
): string[] {
  const prefix = parent === '' ? '' : `${parent}/`;
  const seen = new Set<string>();
  const options: string[] = [];
  const walk = (entries: DomainDescriptor[]): void => {
    for (const entry of entries) {
      if (entry.path.startsWith(prefix)) {
        let held = parent;
        for (const segment of entry.path.slice(prefix.length).split('/')) {
          if (segment === '') {
            continue;
          }
          held = held === '' ? segment : `${held}/${segment}`;
          if (!seen.has(held)) {
            seen.add(held);
            options.push(held);
          }
        }
      }
      walk(entry.subdomains ?? []);
    }
  };
  walk(subdomains);
  return options;
}

/** catalogDepth is how many levels of §4.2 domain the catalog runs to, read
 * from the canonical IDs a §4.5.2 catalog answered. The last segment of an ID
 * names the artifact, so the segments before it are the domains that hold it
 * and the deepest such chain is the depth of the hierarchy.
 *
 * The figure comes from the catalog listing rather than from the sidebar tree
 * because that listing is the whole visible set under the scope and the
 * registry does not truncate it, while the tree is eager to a fixed number of
 * levels and reports the prefetch depth instead of the catalog's. */
export function catalogDepth(ids: string[]): number {
  let deepest = 0;
  for (const id of ids) {
    const levels = id.split('/').length - 1;
    if (levels > deepest) {
      deepest = levels;
    }
  }
  return deepest;
}
