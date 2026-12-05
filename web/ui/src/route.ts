// Hash routing. The bundle is served by a static file server that answers
// one document, so the location hash carries the route and no server-side
// rewrite is involved. An artifact ID is a directory path that nests to
// arbitrary depth, so every identifier in a route is encoded.

import { createContext, useContext, useEffect, useRef, useState } from 'react';
import type { RefObject } from 'react';

import { bounded, escapeControls } from './attestation';
import { heldRoute, takeFocus } from './components/focus';
import { encodeLayerRef, parseLayerRef } from './layerref';

export type Route =
  // subtree holds the domain table's "Including subdomains" choice, so the
  // address names the set the table lists, and an address without it reads
  // "This domain" (§13.10).
  | { name: 'domain'; path: string; subtree: boolean }
  // verified holds the search's "Verified only" switch, so the address
  // names the search on screen: the switch sends a filter to the registry and
  // changes the result set and its count.
  | { name: 'search'; query: string; verified: boolean }
  // version pins the artifact read to one stored version, and the empty
  // string is the default read the registry answers with the latest one.
  // Reading an older version is a move between two drawn states of the same
  // artifact, so it is addressed rather than held in the viewer alone: a
  // version held outside the route cannot be linked, survives neither a
  // reload nor a step back, and leaves the address stating the latest version
  // while the page states an older one.
  //
  // layer names the layer whose copy the address reads (§4.6 *Layer-qualified
  // reads*), as its raw ID, and the empty string reads the copy of the
  // reader's serving layer. The address writes it in the §4.2 canonical
  // encoding, so one layer has one address.
  //
  // tab names the viewer's open tab, and the empty string is the Rendered
  // tab the viewer opens on. The address names the tab so a link can open
  // the Attestations tab of a version, and a move to another version keeps
  // the tab the reader had open (§13.10).
  | { name: 'artifact'; id: string; version: string; layer: string; tab: ArtifactTab }
  // selected names the artifact the similarity page opens on, and the empty
  // string opens it on the first entry its list carries.
  | { name: 'similarity'; selected: string }
  // query is the artifact ID text the usage page's artifact list opens
  // filtered by, which is how the artifact viewer's "Open in Usage" link
  // lands on that artifact's row; the empty string opens it unfiltered.
  //
  // copy names the layer whose copy of the artifact `query` names the list
  // counts, as the raw layer ID, which the list reads as `copy_layer` (§8.7).
  // The artifact viewer's rail counts the copy on screen that way, so its
  // link lands on the figure it states. The empty string counts the ID in
  // every layer the reader can see.
  | { name: 'usage'; query: string; copy: string }
  // deleted selects the recovery surface, which is a page of its own under
  // the panel rather than a section inside it: it carries its own table, and
  // stacking that table above the panel's pushes the precedence label and the
  // layer rows off the first screen.
  | { name: 'layers'; deleted: boolean }
  // The trust coverage page hangs under the panel as the recovery page does,
  // and like the usage page it reads a report of its own.
  | { name: 'coverage' }
  // The trust floor page is an admin page, addressed under its own head
  // rather than under the panel: it reports the tenant's floor, which no
  // layer row carries.
  | { name: 'trustFloor' };

/** ArtifactTab is a tab of the artifact viewer the address can name. The
 * empty string is the Rendered tab, which the address leaves unnamed. */
export type ArtifactTab = '' | 'frontmatter' | 'source' | 'resources' | 'similarity' | 'attestations';

/** artifactTabs are the tab names the address carries. */
const artifactTabs: readonly ArtifactTab[] = ['frontmatter', 'source', 'resources', 'similarity', 'attestations'];

/** catalogRoute is the registry root, addressed by the empty path. It is the
 * route the page opens on and the one an unrecognized hash is corrected to. */
const catalogRoute: Route = { name: 'domain', path: '', subtree: false };

/** parseRoute reads the surface a hash addresses, and answers null when the
 * hash names no surface. A hash the router cannot read is not drawn as the
 * catalog, because the reader would then be looking at "All domains" under an
 * address that says something else, and copying the link, bookmarking it, or
 * stepping back all carry the broken route on. `useRoute` corrects such a hash
 * to the catalog's own address. */
export function parseRoute(hash: string): Route | null {
  // A percent sequence that does not decode, such as a truncated escape or an
  // escape of bytes that are not UTF-8, makes decodeURIComponent throw. Such an
  // address names no surface, so it is corrected to the catalog rather than
  // taking the shell down with the exception.
  try {
    return readRoute(hash);
  } catch {
    return null;
  }
}

/** readRoute is parseRoute's reading of a hash, which throws where an encoded
 * part does not decode. */
function readRoute(hash: string): Route | null {
  const raw = hash.replace(/^#\/?/, '');
  if (raw === '') {
    return catalogRoute;
  }
  const [head, ...rest] = raw.split('/');
  const tail = decodeURIComponent(rest.join('/'));
  switch (head) {
    case 'search':
      return searchRoute(rest.join('/'));
    case 'artifact':
      return artifactRoute(rest.join('/'));
    case 'layers':
      return tail === 'coverage' ? { name: 'coverage' } : { name: 'layers', deleted: tail === 'deleted' };
    case 'similarity':
      return { name: 'similarity', selected: tail };
    case 'usage':
      return usageRoute(rest.join('/'));
    case 'domain':
      return domainRoute(rest.join('/'));
    case 'admin':
      return tail === 'trust' ? { name: 'trustFloor' } : null;
    default:
      return null;
  }
}

/** subtreeMark follows the encoded path of a domain address whose table
 * lists the subtree set. The path is percent-encoded and `encodeURIComponent`
 * escapes `?`, so the mark cannot occur inside it. */
const subtreeMark = '?subdomains';

/** domainRoute reads a domain address. The mark is split off before the path
 * is decoded, as the search address splits off its switch. */
function domainRoute(encoded: string): Route {
  const subtree = encoded.endsWith(subtreeMark);
  const path = subtree ? encoded.slice(0, -subtreeMark.length) : encoded;
  return { name: 'domain', path: decodeURIComponent(path), subtree };
}

/** domainHref addresses a domain page, with its table on "Including
 * subdomains" where `subtree` is. The registry root without the choice is
 * the catalog's own address. */
export function domainHref(path: string, subtree = false): string {
  if (!subtree) {
    return path === '' ? '#/' : `#/domain/${encodeURIComponent(path)}`;
  }
  return `#/domain/${encodeURIComponent(path)}${subtreeMark}`;
}

/** atCatalogRoute reports whether `hash` already addresses the registry root,
 * which is where `domainHref('')` leads. A control that offers the reader the
 * catalog from the catalog navigates to where they are and leaves the screen
 * unchanged, which reads as an action that failed. The registry root is
 * addressed by more than one hash, so the answer comes from the parsed route
 * rather than from a string comparison against `#/`. */
export function atCatalogRoute(hash: string): boolean {
  const route = parseRoute(hash);
  return route !== null && route.name === 'domain' && route.path === '';
}

/** versionMark opens each part of an artifact address after the ID: the
 * layer part and the version part, as the §4.2 reference grammar
 * `<id>@layer:<layer-ref>@<pin>` writes them. The ID and the version are
 * percent-encoded and the layer is a canonical layer-ref, and none of the
 * three encodings writes `@` literally, so each literal `@` opens a part. */
const versionMark = '@';

/** layerMark opens the layer part of an artifact address. It is lowercase
 * only, as the §4.2 qualifier is. No encoded version begins with it, because
 * encodeURIComponent escapes the `:` it ends in. */
const layerMark = 'layer:';

/** tabMark follows the parts of an artifact address whose open tab is not the
 * Rendered tab, as `?verified` follows a search line. `encodeURIComponent`
 * and the canonical layer-ref encoding both escape `?` and `=`, so the mark
 * cannot occur inside the ID, the layer, or the version. */
const tabMark = '?tab=';

/** artifactRoute reads an artifact address. It first takes the tab behind the
 * tab mark where one is named; a tab name the viewer does not have reads as
 * the Rendered tab, which is where the viewer opens. It then splits the rest
 * at every literal `@`: the first part is the ID, a part that begins with the
 * layer mark is the layer, and any other part is the version, which comes
 * last. An address with two layer parts, two version parts, a layer part
 * after the version part, an empty version part, or a layer part that is
 * empty or is not a canonical layer-ref is malformed, and so is one whose ID
 * or version does not decode; parseRoute answers null for each, and useRoute
 * corrects it to the catalog. The parts are decoded after the split rather
 * than before it, so an encoded `@` inside the ID or the version opens no
 * part.
 *
 * Spec: §13.10, §4.2 (Layer-qualified references) */
function artifactRoute(encoded: string): Route | null {
  const at = encoded.indexOf(tabMark);
  const named = at === -1 ? '' : encoded.slice(at + tabMark.length);
  const tab = artifactTabs.find((candidate) => candidate === named) ?? '';
  const rest = at === -1 ? encoded : encoded.slice(0, at);
  const [head, ...parts] = rest.split(versionMark);
  let layer: string | null = null;
  let version: string | null = null;
  for (const part of parts) {
    if (part.startsWith(layerMark)) {
      if (layer !== null || version !== null) {
        return null;
      }
      layer = parseLayerRef(part.slice(layerMark.length));
      if (layer === null) {
        return null;
      }
      continue;
    }
    if (version !== null || part === '') {
      return null;
    }
    version = decodeURIComponent(part);
  }
  return { name: 'artifact', id: decodeURIComponent(head), version: version ?? '', layer: layer ?? '', tab };
}

/** ArtifactAddress is the part of an artifact address after the identifier:
 * the layer whose copy the read names, empty or absent for the copy of the
 * reader's serving layer; the version the read is pinned to, empty or absent
 * for the latest one; and the open tab, empty or absent for the Rendered tab.
 * The parts are named rather than positional, so one part cannot bind to a
 * caller's other part. */
export interface ArtifactAddress {
  layer?: string;
  version?: string;
  tab?: ArtifactTab;
}

/** artifactHref addresses an artifact, in the copy of the layer named or of
 * the reader's serving layer where none is, at the version named or at the
 * latest one where none is, with the tab named open or the Rendered tab where
 * none is. The layer is written as its canonical layer-ref rather than
 * through encodeURIComponent, which leaves `!`, `'`, `(`, `)`, and `*`
 * unescaped and so writes a second address for one layer.
 *
 * Spec: §13.10, §4.2 (Layer-qualified references) */
export function artifactHref(id: string, { layer = '', version = '', tab = '' }: ArtifactAddress = {}): string {
  let address = `#/artifact/${encodeURIComponent(id)}`;
  if (layer !== '') {
    address += `${versionMark}${layerMark}${encodeLayerRef(layer)}`;
  }
  if (version !== '') {
    address += `${versionMark}${encodeURIComponent(version)}`;
  }
  return tab === '' ? address : `${address}${tabMark}${tab}`;
}

/** artifactLeaf is the artifact's own name inside its §4.2 path, which is
 * what a row states when the domains above it are already on the page. An
 * identifier that ends in a separator has no last segment to state, and a
 * reader shown nothing where a name belongs cannot tell what the page is
 * about, so such an identifier is stated whole. */
export function artifactLeaf(id: string): string {
  const cut = id.lastIndexOf('/');
  const leaf = cut < 0 ? id : id.slice(cut + 1);
  return leaf === '' ? id : leaf;
}

/** pathUnder is the stretch of a §4.2 path that lies below `parent`, which is
 * what a name states when the levels above it are already on the page. A path
 * that does not hang under the parent is stated whole, because a partial
 * identifier that names no position is worse than a long one. */
export function pathUnder(path: string, parent: string): string {
  const prefix = parent === '' ? '' : `${parent}/`;
  return path.startsWith(prefix) ? path.slice(prefix.length) : path;
}

/** artifactDomain is the §4.2 domain the artifact hangs under, which is where
 * the sidebar tree puts an open artifact. An artifact registered at the root
 * carries no domain above it, so the answer there is the empty path. */
export function artifactDomain(id: string): string {
  const cut = id.lastIndexOf('/');
  return cut < 0 ? '' : id.slice(0, cut);
}

/** verifiedMark follows the encoded query line of a search whose "Verified
 * only" switch is on. The line is percent-encoded and `encodeURIComponent`
 * escapes `?`, so the mark cannot occur inside it. */
const verifiedMark = '?verified';

/** searchRoute reads a search address. The mark is split off before the
 * line is decoded, so a query whose text ends in the mark's words, which
 * arrives encoded, does not read as the switch. */
function searchRoute(encoded: string): Route {
  const verified = encoded.endsWith(verifiedMark);
  const line = verified ? encoded.slice(0, -verifiedMark.length) : encoded;
  return { name: 'search', query: decodeURIComponent(line), verified };
}

/** searchHref addresses a search, with its "Verified only" switch on where
 * `verified` is. */
export function searchHref(query: string, verified = false): string {
  return `#/search/${encodeURIComponent(query)}${verified ? verifiedMark : ''}`;
}

/** similarityHref addresses the similarity page, opened on the entry for the
 * artifact named, or on its first entry where none is. */
export function similarityHref(selected = ''): string {
  return selected === '' ? '#/similarity' : `#/similarity/${encodeURIComponent(selected)}`;
}

/** usageHref addresses the usage page, with its artifact list filtered by
 * the ID text given, or unfiltered where none is. A copy layer follows the ID
 * as the artifact address writes one, `@layer:` and the layer's canonical
 * layer-ref, and the list then counts that layer's copy of the ID. The ID is
 * percent-encoded, which escapes each `@` it holds, so the first literal `@`
 * opens the layer part. */
export function usageHref(query = '', copy = ''): string {
  if (query === '') {
    return '#/usage';
  }
  const layerPart = copy === '' ? '' : `${versionMark}${layerMark}${encodeLayerRef(copy)}`;
  return `#/usage/${encodeURIComponent(query)}${layerPart}`;
}

/** usageRoute reads a usage address. A layer part that does not decode to a
 * layer ID names no copy, and the list counts the ID in every layer. */
function usageRoute(encoded: string): Route {
  const at = encoded.indexOf(versionMark);
  if (at < 0) {
    return { name: 'usage', query: decodeURIComponent(encoded), copy: '' };
  }
  const part = encoded.slice(at + versionMark.length);
  const copy = part.startsWith(layerMark) ? parseLayerRef(part.slice(layerMark.length)) : null;
  return { name: 'usage', query: decodeURIComponent(encoded.slice(0, at)), copy: copy ?? '' };
}

/** domainTitle is what a domain page is titled. The breadcrumb above the
 * title already carries the ancestry, so repeating the whole slash-separated
 * path in the h1 states the reader's position twice and runs the title off the
 * content column on a deep domain.
 *
 * The registry root has no leaf and is named for what it holds. §4.5.5 records
 * that the root carries no description and no author-curated entries, so a
 * title that named the position alone would head a screen whose every other
 * part is a domain-shaped absence, and the entry screen would read as an empty
 * domain instead of the top of the hierarchy. */
export function domainTitle(path: string): string {
  return path === '' ? 'All domains' : artifactLeaf(path);
}

/** titledLayer is a layer ID as a document title states it: each control
 * character escaped and its length bounded. The address takes the ID from
 * whoever wrote the link, so its text is not the registry's to vouch for. A
 * title carries no isolate characters, because a window title, a bookmark, or
 * a history list can draw them as boxes.
 *
 * Spec: §13.10 */
export function titledLayer(layer: string): string {
  return bounded(escapeControls(layer));
}

/** isolatedLayer is a layer ID as a live region states it: the title's text
 * held in a first-strong isolate, so a layer ID cannot reorder the words
 * around it.
 *
 * Spec: §13.10 */
export function isolatedLayer(layer: string): string {
  return `\u2068${titledLayer(layer)}\u2069`;
}

export const layersHref = '#/layers';

/** deletedLayersHref addresses the recovery surface. It hangs under the panel
 * because a restore is a layer write and the trail above it leads back there. */
export const deletedLayersHref = '#/layers/deleted';

/** coverageHref addresses the trust coverage page, which hangs under the
 * panel because it reports on the layers the panel lists. */
export const coverageHref = '#/layers/coverage';

/** trustFloorHref addresses the trust floor page. */
export const trustFloorHref = '#/admin/trust';

/**
 * replaceRoute rewrites the current history entry to `href` without pushing a
 * new one and without firing `hashchange`, so a surface can hold its state in
 * the address bar as the reader edits it. Following a link stays a push, and
 * the reader's back step returns to where they came from rather than to the
 * previous keystroke.
 */
export function replaceRoute(href: string): void {
  if (window.location.hash === href) {
    return;
  }
  window.history.replaceState(window.history.state, '', href);
}

/** openTab moves the address to another tab of the page on screen. The move
 * replaces the history entry rather than adding one, because a tab is a view
 * of the page rather than a page: a reader who pressed through four tabs
 * steps back to the page they came from in one step, not through the tabs.
 * The route still follows, because the replacement is announced as the
 * address change it is. The route key leaves the tab out, so the shell does
 * not treat the move as entering a surface: focus stays on the tab and
 * nothing is announced. */
export function openTab(href: string): void {
  if (window.location.hash === href) {
    return;
  }
  window.history.replaceState(window.history.state, '', href);
  window.dispatchEvent(new HashChangeEvent('hashchange'));
}

/** openAddress moves the address to `href` as following a link does. When
 * the address already holds `href`, the browser fires no `hashchange`, so the
 * move is announced here instead: a surface that wrote a draft into the
 * address with `replaceRoute` still hears that the reader opened it. */
export function openAddress(href: string): void {
  if (window.location.hash === href) {
    window.dispatchEvent(new HashChangeEvent('hashchange'));
    return;
  }
  window.location.hash = href;
}

/** routeKey names the surface a route selects. `useRoute` parses a fresh
 * object on every hash event, so the object's identity moves even when the
 * reader stayed where they were; an effect that has to run once per entered
 * surface keys on this instead. */
export function routeKey(route: Route): string {
  switch (route.name) {
    case 'domain':
      return `domain/${route.path}`;
    case 'search':
      return route.verified ? `search/${route.query}${verifiedMark}` : `search/${route.query}`;
    case 'artifact': {
      // The copy of a named layer is another surface than the copy the reader
      // is served, so the key carries the layer, in the encoding the address
      // writes it in, which holds no separator.
      const copy = route.layer === '' ? route.id : `${route.id}${versionMark}${layerMark}${encodeLayerRef(route.layer)}`;
      return route.version === '' ? `artifact/${copy}` : `artifact/${copy}${versionMark}${route.version}`;
    }
    case 'layers':
      return route.deleted ? 'layers/deleted' : 'layers';
    case 'coverage':
      return 'layers/coverage';
    case 'trustFloor':
      return 'admin/trust';
    case 'similarity':
      return `similarity/${route.selected}`;
    case 'usage':
      return route.copy === '' ? `usage/${route.query}` : `usage/${route.query}${versionMark}${layerMark}${encodeLayerRef(route.copy)}`;
  }
}

/** siteTitle is what every document title ends in, and it is the whole title
 * of the served entry document. The bundle's `index.html` carries it alone,
 * which is the title the server and the embed tests read out of the built
 * bundle, so the route-named title is written over it once the shell runs. */
const siteTitle = 'Podium';

/** routeTitle names the surface a route selects, in the words the surface
 * itself heads the page with. Every surface is drawn into one document, so a
 * title left at the site name alone names none of them: the browser tab, the
 * history entry, and a bookmark all read "Podium" whichever of the §13.10
 * surfaces the reader is on.
 *
 * The name is taken from the route rather than from the read the surface
 * issues, so the title is correct while the read is in flight. A read that
 * resolved nothing is named by `useDocumentTitle` from the failure the
 * surface renders instead. */
export function routeTitle(route: Route): string {
  switch (route.name) {
    case 'domain':
      return domainTitle(route.path);
    case 'search':
      return 'Search';
    case 'artifact': {
      // An address carrying no identifier at all names nothing to state, and
      // a title of the separator alone reads as a defect in the tab strip, so
      // the surface names itself instead. The copy of a named layer is
      // another page than the copy the reader is served, so the title names
      // the layer as the page does.
      const name = route.id === '' ? 'Artifact' : artifactLeaf(route.id);
      return route.layer === '' ? name : `${name} in ${titledLayer(route.layer)}`;
    }
    case 'layers':
      return route.deleted ? 'Recently unregistered' : 'Layers';
    case 'coverage':
      return 'Trust coverage';
    case 'trustFloor':
      return 'Trust';
    case 'similarity':
      return 'Similarity analysis';
    case 'usage':
      return 'Usage';
  }
}

/** ReportFailureTitle is how a surface whose read resolved nothing names the
 * document for what it renders. The shell holds it, because one document
 * draws every surface and one writer owns its title; a surface that wrote the
 * title itself would be overwritten by the shell's own write on the next
 * route change, or would leave a failure named over the surface that
 * followed it. Reporting `null` withdraws the name.
 *
 * Spec: §13.10 */
export const ReportFailureTitle = createContext<(name: string | null) => void>(() => {});

/** useFailureTitle hands the shell the failure the caller renders, for as
 * long as it is on screen. The identity of the reporting function moves with
 * the route, so a surface that goes on rendering a stale failure while the
 * next read is in flight re-reports under the route it is now on rather than
 * naming the previous one. */
export function useFailureTitle(name: string): void {
  const report = useContext(ReportFailureTitle);
  useEffect(() => {
    report(name);
    return () => {
      report(null);
    };
  }, [name, report]);
}

/** useDocumentTitle names the current surface in the document title. A route
 * that resolved nothing is named by the failure the surface renders instead
 * of by the identifier that did not resolve: the tab, the history entry, and
 * a bookmark otherwise name a thing the page underneath says is not there.
 *
 * Spec: §13.10 */
export function useDocumentTitle(route: Route, failure: string | null): void {
  const name = failure ?? routeTitle(route);
  useEffect(() => {
    document.title = `${name} · ${siteTitle}`;
  }, [name]);
}

/** useRoute tracks the location hash. A dialog that withholds every dismissal
 * route withholds the history step with it: the reader's Back gesture fires no
 * key and no press the dialog can see, and leaving the route unmounts the
 * surface the dialog is rendered from, which for the one-time webhook secret
 * discards a credential recoverable only by rotating it. While such a dialog
 * holds, the route it opened on is written back over the entry the gesture
 * landed on and the shell stays where it was. `replaceState` fires no
 * `hashchange`, so the correction does not re-enter this handler. */
export function useRoute(): Route {
  const [route, setRoute] = useState<Route>(() => parseRoute(window.location.hash) ?? catalogRoute);
  useEffect(() => {
    // A hash naming no surface is corrected on arrival as well as on change,
    // because a reader reaches one from a pasted link or a bookmark, and the
    // first paint under such a hash is already the catalog.
    if (parseRoute(window.location.hash) === null) {
      replaceRoute(domainHref(''));
    }
    const onChange = () => {
      const held = heldRoute();
      if (held !== null) {
        if (window.location.hash !== held) {
          window.history.replaceState(window.history.state, '', held === '' ? '#/' : held);
        }
        return;
      }
      const next = parseRoute(window.location.hash);
      if (next === null) {
        replaceRoute(domainHref(''));
        setRoute(catalogRoute);
        return;
      }
      setRoute(next);
    };
    window.addEventListener('hashchange', onChange);
    return () => {
      window.removeEventListener('hashchange', onChange);
    };
  }, []);
  return route;
}

/** entryMark is the key a visited history entry carries. Chrome fires
 * `popstate` for a fragment push as well as for a history traversal, so the
 * event does not say which of the two happened. An entry the shell has
 * already drawn a surface on carries this mark; an entry a link has just
 * pushed does not. */
const entryMark = 'podiumVisited';

/** entryState is the state the current history entry carries, as an object.
 * An entry nothing has written state to carries none, and what a browser
 * reports for one is not fixed, so anything other than an object reads as an
 * entry with no state on it. */
function entryState(): Record<string, unknown> {
  const state: unknown = window.history.state;
  return typeof state === 'object' && state !== null ? (state as Record<string, unknown>) : {};
}

/** markVisited stamps the current history entry, leaving its address and any
 * state a surface holds beside the mark untouched. */
function markVisited(): void {
  window.history.replaceState({ ...entryState(), [entryMark]: true }, '');
}

/** visitedEntry reports whether the entry the window is on is one the shell
 * has already been on, which is what a history step lands on. */
function visitedEntry(): boolean {
  return entryState()[entryMark] === true;
}

/** useTopOfNewRoute returns the window to the top of the document when the
 * reader follows a link. The shell draws one document and swaps the surface
 * inside it, so the window keeps whatever offset the previous surface was
 * scrolled to: an artifact opened from the relations rail would otherwise
 * arrive with its title, breadcrumb, type badge, and property table above the
 * viewport, and the reader would have to scroll up to see what they opened.
 *
 * A history step is left where the browser puts it. The browser restores the
 * offset the entry was left at, and moving the reader to the top of a page
 * they stepped back to loses the place they came from.
 *
 * Spec: §13.10 */
export function useTopOfNewRoute(): void {
  useEffect(() => {
    markVisited();
    const onChange = () => {
      // A dialog that holds the route writes the hash back over the step and
      // the shell stays on the surface it was drawing, so no surface was
      // entered to put the reader at the top of.
      if (heldRoute() !== null || visitedEntry()) {
        return;
      }
      markVisited();
      window.scrollTo(0, 0);
    };
    window.addEventListener('hashchange', onChange);
    return () => {
      window.removeEventListener('hashchange', onChange);
    };
  }, []);
}

/** routeAnnouncement is what a live region states when the reader enters a
 * surface. It names the surface by the identifier that addresses it, so two
 * routes never state the same sentence: a live region whose text is unchanged
 * is not read out a second time, and a reader who moved between two artifacts
 * that share a leaf name would be told nothing.
 *
 * Spec: §13.10 */
export function routeAnnouncement(route: Route): string {
  switch (route.name) {
    case 'domain':
      return route.path === '' ? domainTitle('') : `Domain ${route.path}`;
    case 'search': {
      const sentence = route.query === '' ? 'Search' : `Search results for ${route.query}`;
      return route.verified ? `${sentence}, verified only` : sentence;
    }
    case 'artifact': {
      const name = route.id === '' ? 'Artifact' : `Artifact ${route.id}`;
      const copy = route.layer === '' ? name : `${name} in layer ${isolatedLayer(route.layer)}`;
      return route.version === '' ? copy : `${copy} at ${route.version}`;
    }
    case 'layers':
    case 'coverage':
    case 'trustFloor':
      return routeTitle(route);
    case 'similarity':
      return route.selected === '' ? routeTitle(route) : `${routeTitle(route)} for ${route.selected}`;
    case 'usage': {
      if (route.query === '') {
        return routeTitle(route);
      }
      const sentence = `${routeTitle(route)} for ${route.query}`;
      return route.copy === '' ? sentence : `${sentence} in layer ${isolatedLayer(route.copy)}`;
    }
  }
}

/**
 * useEnteredSurface hands a route change to a reader who cannot see one. The
 * shell draws every surface into one document, so following a link replaces
 * the content in place: nothing is loaded, no heading is reached, and the
 * browser announces nothing. The link the reader activated is part of the
 * surface being replaced, so it unmounts under their focus and leaves focus
 * on the document body, from where the next Tab restarts at the top of the
 * shell.
 *
 * The entered surface is announced through the returned sentence, which the
 * shell renders into a live region, and focus moves to the content region
 * when the surface that was replaced took the reader's focus down with it.
 * Focus that is still on a control the route change did not remove, such as
 * a sidebar link the reader navigated from, is left where the reader put it.
 *
 * Spec: §13.10 */
export function useEnteredSurface(route: Route, content: RefObject<HTMLElement | null>): string {
  const entered = routeKey(route);
  const [announced, setAnnounced] = useState('');
  // The sentence is read through a ref so the effect keys on the entered
  // surface alone. `useRoute` parses a fresh object on every hash event, and
  // an effect that also depended on the sentence would still run once per
  // surface, but a re-render that leaves the route where it is would re-enter
  // it and re-announce a surface the reader never left.
  const sentence = useRef('');
  sentence.current = routeAnnouncement(route);
  // The surface the shell opens on was not entered from anywhere. A reader
  // arriving at it has the document load itself as the signal, and moving
  // focus off the top of a page nobody navigated within takes the skip link
  // out of reach of the first Tab.
  const opened = useRef(true);
  useEffect(() => {
    if (opened.current) {
      opened.current = false;
      return;
    }
    setAnnounced(sentence.current);
    const held = document.activeElement;
    if (held === null || held === document.body) {
      takeFocus(content.current);
    }
  }, [entered]);
  return announced;
}
