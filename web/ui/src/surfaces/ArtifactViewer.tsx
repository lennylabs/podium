// The artifact viewer. It renders the manifest body as a document through the
// sanitized rendering path, presents the frontmatter as a property table
// whose values are text, and links to the artifacts that depend on this one
// (§4.7.3), which §13.10 requires.
//
// The layout is two columns: the content column carries the header, the tabs,
// and whichever tab is open, and the rail beside it carries the metadata that
// arrived with the registry's response. The tabs are Rendered, Frontmatter,
// Authored source, Resources, and Similarity. Authored source and Resources
// disappear where the artifact carries nothing for them rather than standing
// an empty panel in the layout; Similarity stays, without a count, where
// nothing overlaps, because a hidden artifact and one with no overlap must
// read the same (§13.10).

import { Fragment, useEffect, useId, useMemo, useRef, useState } from 'react';

import type { ReactNode, RefObject } from 'react';

import { ArtifactBody } from '../components/ArtifactBody';
import { Breadcrumb } from '../components/Breadcrumb';
import { CodeBlock, codeLines } from '../components/CodeBlock';
import { ContentHash } from '../components/ContentHash';
import { usePopupDismiss } from '../components/focus';
import { Lead } from '../components/Lead';
import type { TabCountTone } from '../components/primitives';
import {
  CopyButton,
  DeprecatedBadge,
  EmptyState,
  ErrorPage,
  ErrorState,
  Loading,
  TabStrip,
  TypeBadge,
  formatVersion,
  isConcealedNotFound,
} from '../components/primitives';
import { BoundedValue } from '../components/AttestationMarks';
import { PropertyTable } from '../components/PropertyTable';
import { parseFrontmatter, splitDocument } from '../frontmatter';
import type { DependencyEdge, LargeResourceLink, LayerRecord, LoadArtifactResponse } from '../api';
import { dependentsOf, listLayers, loadArtifact } from '../api';
import type { ArtifactTab } from '../route';
import { artifactHref, domainHref, openTab, parseRoute, replaceRoute, useFailureTitle } from '../route';
import { since } from '../time';
import type { Async } from '../useAsync';
import { useAsync, useErrorReport } from '../useAsync';
import { AttestationsTab, Authorship } from './ArtifactAuthorship';
import { RailSimilarity, SimilarityTab, similarityCount } from './ArtifactSimilarity';
import { ingestedRef, visibilitySummary } from './layerfacts';
import type { OverlapRead } from './overlapread';
import { useOverlapRead } from './overlapread';
import { UsageSummary } from '../components/Usage';
import type { RailUsage } from '../usage';
import { useRailUsage } from '../usage';

type TabName = 'rendered' | 'frontmatter' | 'source' | 'resources' | 'similarity' | 'attestations';

/** fetchedDelivery is the delivery a file retrieved from object storage
 * carries. The rail groups on it and the resource table states it in its own
 * column. */
const fetchedDelivery = 'fetched on demand';

/** CopyRead is one answer of the page read, with the address it answered:
 * the ID, the version, and the layer the read named, the empty string where it
 * named none. The answer is kept with its address because the page holds an
 * earlier answer while a read is in flight or refused, and whether that answer
 * may stand under the address on screen depends on the copy it is of. */
interface CopyRead {
  id: string;
  version: string;
  layer: string;
  response: LoadArtifactResponse;
}

export function ArtifactViewer({
  id,
  viewing,
  layer = '',
  opened,
  onError,
}: {
  id: string;
  /** viewing is the version the route pins the read to. An empty version is
   * the default read, which the registry answers with the latest version. The
   * picker navigates to a pinned address rather than writing state here, so
   * the older version can be linked and the reader's back step returns to the
   * version they came from. The notice keys on the pair rather than on the
   * pin alone, because a reader who asks for the version the registry already
   * served is looking at the latest one. */
  viewing: string;
  /** layer is the raw ID of the layer whose copy the address reads, and the
   * empty string reads the copy of the reader's serving layer (§4.6). Every
   * read of the page's own copy names it, and every control that leads to
   * another version of that copy keeps it, because a pin applies within one
   * layer (§4.7.6). */
  layer?: string;
  /** opened is the tab the route names, and the empty string is the Rendered
   * tab. The address names the tab so a link can open the Attestations tab
   * of a version, and a move to another version keeps the open tab
   * (§13.10). */
  opened: ArtifactTab;
  onError: (err: unknown) => void;
}) {
  // The open tab is read here rather than in the tab set, because the header
  // above it and the rail beside it both read it: the Frontmatter tab already
  // stands the same pairs full width in the content column, so the rail's own
  // copy of them and the header's description paragraph would each put a value
  // the table already carries on the screen twice.
  const tab: TabName = opened === '' ? 'rendered' : opened;
  // Opening a tab rewrites the address on the history entry the page stands
  // on, so a link copied with a tab open opens that tab.
  const setTab = (next: TabName) => {
    openTab(artifactHref(id, { version: viewing, layer, tab: next === 'rendered' ? '' : next }));
  };
  // The tab the page shows can differ from the one the address names: a name
  // the viewer does not have reads as the Rendered tab, and so does a tab this
  // artifact does not carry, such as Resources on an artifact with no bundled
  // file. The address is then rewritten on the same history entry to the tab
  // on screen, so a copied link names what the reader sees. The rewrite also
  // runs when the address changes and the tab does not, such as `?tab=bogus`
  // reached from the Rendered tab, where the route reads the same tab as
  // before (§13.10). It rewrites only an address that reads as the route this
  // page renders: a navigation the route has not caught up with yet, such as
  // the version control's, names another route, and rewriting it would undo
  // the navigation.
  const shownTab = (shown: TabName) => {
    const at = parseRoute(window.location.hash);
    if (at === null || at.name !== 'artifact' || at.id !== id || at.version !== viewing || at.layer !== layer || at.tab !== opened) {
      return;
    }
    replaceRoute(artifactHref(id, { version: viewing, layer, tab: shown === 'rendered' ? '' : shown }));
  };
  const [latest, setLatest] = useState('');
  // The response the page is standing on. A version the registry cannot
  // resolve is refused, and the picker that asked for it lives on this page,
  // so the last response that did resolve is held and keeps the page drawn
  // while the refusal is presented beside the control that caused it. Without
  // it the reader loses the picker along with the rest of the surface, and
  // the route still names this artifact, so nothing is left to recover with.
  const [held, setHeld] = useState<CopyRead | null>(null);
  // The latest version belongs to the copy it was read for: the artifact and
  // the layer the address names. A route change from one viewer to another
  // reuses this component rather than remounting it, so without this the next
  // artifact, or another layer's copy of the same one, is compared against
  // the previous copy's latest version and its own is marked as an older one.
  // The remembered version starts over, the way the held response does.
  const copyKey = `${id}\n${layer}`;
  const [viewed, setViewed] = useState(copyKey);
  // The rail states who the artifact's layer is visible to and the run that
  // last ingested it, and load_artifact answers the layer's identifier alone,
  // so the layer list is read beside the artifact. Its outcome is not reported
  // to the shell: it is metadata standing beside the document rather than the
  // catalog read this surface is built on, so a refusal leaves those rows
  // unreported instead of replacing the artifact with a failure. Spec: §13.10.
  const layers = useAsync(listLayers, []);
  if (viewed !== copyKey) {
    setViewed(copyKey);
    setLatest('');
    // A layer list that was refused leaves the rail's visibility and ingested
    // rows unreported, and this component survives the route change from one
    // artifact to the next, so without re-issuing it here every later
    // artifact inherits a momentary outage for the rest of the session.
    if (layers.error !== null) {
      layers.reload();
    }
  }
  // The page read names the address's layer and sends no session_id, so an
  // address that names no layer reads the copy the reader is served now
  // (§13.10, §4.6 *Same-ID copies*).
  const artifact = useAsync(
    async (): Promise<CopyRead> => ({
      id,
      version: viewing,
      layer,
      response: await loadArtifact(id, viewing === '' ? undefined : viewing, layer === '' ? undefined : layer),
    }),
    [id, viewing, layer],
  );
  useErrorReport(artifact.error, onError);
  // An address that names a layer reads that layer's copy, and the response
  // to it names no other layer (§7.2), so the reader's serving layer is
  // learned from a second read beside it that names neither a layer nor a
  // version. Its outcome is not reported to the shell: the copy banner is the
  // only place that presents its failure (§13.10).
  const served = useAsync(
    async () => (layer === '' ? '' : ((await loadArtifact(id)).layer ?? '')),
    [id, layer],
  );
  if (artifact.value !== null && artifact.value !== held) {
    setHeld(artifact.value);
  }
  // An answer stands under the address when it is of the copy the address
  // names: an answer to a read that named the same ID and the same layer, or
  // none, and on an address that names a layer also an answer that holds that
  // layer's copy of the ID, whichever read brought it, which is what keeps
  // that copy on the page when the registry refuses a later read of it
  // (§13.10). Navigating to another artifact or another copy therefore starts
  // over rather than standing the previous copy's document under the new
  // address.
  const stands = (read: CopyRead | null): read is CopyRead =>
    read !== null &&
    read.id === id &&
    (read.layer === layer || (layer !== '' && (read.response.layer ?? '') === layer));
  const page = stands(artifact.value) ? artifact.value : stands(held) ? held : null;
  const body = page?.response ?? null;
  // The overlap of the copy on screen, read beside it with the report's
  // artifact parameter, and with its layer parameter where the address names
  // one, so a page of another layer's copy shows that copy's overlap. The tab,
  // its count, and the rail section all render this one read, so the
  // threshold the tab's control sets is the threshold the rail states. Its
  // outcome is not reported to the shell: it is a second read standing beside
  // the document, like the layer list above, so a failure is presented in the
  // tab and the rail section alone. Spec: §13.10.
  const overlap = useOverlapRead(id, undefined, layer);
  // The rail's usage section reads on a request of its own beside the
  // artifact read, so the page never waits on it, and it counts the uses of
  // the copy on screen: copy_layer is the address's layer, or on an address
  // that names none the layer of the response that serves the page, which the
  // read waits for. A response without a layer reads without copy_layer
  // (§13.10, §8.7).
  const railUsage = useRailUsage(id, {
    layer: layer !== '' ? layer : (body?.layer ?? ''),
    known: layer !== '' || body !== null,
  });
  // A manifest above the inline cutoff arrives as a presigned URL with the
  // inline body empty, so the document is fetched here and both columns read
  // the result: the fetch's own loading and failure states are confined to
  // the content column, because the rail's metadata came with the registry's
  // own response and is already there.
  const link = body?.manifest_body_url;
  const fetched = useAsync(async () => (link === undefined ? '' : fetchText(link)), [link?.presigned_url ?? '']);
  // A pinned address is reachable from a pasted link, a bookmark, and a step
  // back, so the reader can arrive on an older version without having been on
  // the latest one. The latest version is then read beside the pinned
  // document, because the notice that marks the document as an older one and
  // the control that leads back both name it. On an address that names a
  // layer it is the latest version of that layer's copy, read with the layer
  // named and no version, because a pin applies within one layer (§4.7.6). A
  // reader who arrived from the latest version already has it remembered, and
  // no second read is issued.
  const unknownLatest = viewing !== '' && latest === '';
  const latestRead = useAsync(
    async () => (unknownLatest ? (await loadArtifact(id, undefined, layer === '' ? undefined : layer)).version : ''),
    [id, layer, unknownLatest],
  );
  if (!latestRead.loading && latestRead.value !== null && latestRead.value !== '' && latest === '') {
    setLatest(latestRead.value);
  }
  // Every control that reads another version removes itself as it does so:
  // the picker's field is unmounted when it commits a pin, and the refusal
  // banner and the older-version notice both disappear once the pin is
  // dropped. The browser leaves focus on the document body each time, so a
  // keyboard reader is dumped at the top of the page. The header's version
  // control is the one they were operating, it is on the row those banners
  // refer to, and it survives the read, so it takes the focus back. The
  // handover is an effect following a counter rather than the pin itself,
  // because a reader can ask for the version already on screen, and
  // navigating to the address the window is already on renders nothing for
  // the handover to follow.
  const versionTrigger = useRef<HTMLButtonElement>(null);
  const [owedFocus, setOwedFocus] = useState(0);
  const returnFocus = () => {
    setOwedFocus((owed) => owed + 1);
  };
  // Reading another version is a navigation, so it goes through the address
  // and lands in the history stack: the reader's back step returns to the
  // version they came from, and the address they copy while an older version
  // is on screen opens that version. The address keeps its layer, so the
  // version is read in the copy on screen (§13.10).
  const readVersion = (version: string) => {
    returnFocus();
    window.location.hash = artifactHref(id, { version, layer, tab: opened });
  };
  const showLatest = () => {
    readVersion('');
  };
  useEffect(() => {
    if (owedFocus === 0) {
      return;
    }
    versionTrigger.current?.focus();
  }, [owedFocus]);

  // The rail's layer read is a second read this surface makes, and the outage
  // that refused it is the one the reader is retrying, so the control that
  // recovers the document re-issues it too. Retrying the document alone
  // returns a page whose provenance rows stay unreported.
  const retry = () => {
    artifact.reload();
    if (layers.error !== null) {
      layers.reload();
    }
  };

  if (body === null) {
    if (artifact.error !== null) {
      // An address that names a layer the registry answers with not-found
      // gets one message, drawn from the address alone: the registry gives
      // that answer for a layer that does not exist, one the reader cannot
      // see, one that is soft-deleted, and one with no row of the ID that
      // meets the pin, so a message that varied with anything else would tell
      // a hidden layer from a missing one (§13.10, §4.6).
      if (layer !== '' && isConcealedNotFound(artifact.error)) {
        return <NoSuchCopy id={id} layer={layer} version={viewing} />;
      }
      // Nothing of this surface loaded, so the failure is the page rather
      // than a banner over a page that is still there.
      //
      // A pinned address arrives cold from a link, a bookmark, or a reload of
      // the address the picker wrote after a pin the registry refused, and
      // there the failure is the pin rather than the artifact: the catalog
      // still holds the artifact at the versions it does have. The registry
      // reports the two conditions apart, so the page does too, names the pin
      // that failed, and offers the unpinned address the in-session refusal
      // already offers. Reporting the artifact absent because one pin missed
      // states something false about the catalog. Spec: §13.10.
      const pinned = viewing !== '';
      return (
        <ErrorPage
          error={artifact.error}
          title={pinned ? 'No such version' : 'No such artifact'}
          subject={pinned ? `${id}@${viewing}` : id}
          onRetry={retry}
          testID="artifact-failed"
        >
          {pinned && (
            <a className="button primary" href={artifactHref(id, { layer })} data-testid="pin-show-latest">
              Show latest
            </a>
          )}
        </ErrorPage>
      );
    }
    return artifact.loading ? <Loading label="Loading the artifact." /> : null;
  }
  // The latest version of the copy on screen is the version a read of that
  // copy answered with no version named. Only a settled answer to the address
  // on screen is taken: a held answer, or one still standing while the next
  // read is in flight, can be of another version.
  const current = artifact.value;
  if (
    !artifact.loading &&
    current !== null &&
    current.id === id &&
    current.layer === layer &&
    current.version === '' &&
    latest !== current.response.version
  ) {
    setLatest(current.response.version);
  }
  const older = latest !== '' && body.version !== latest;
  // A not-found answer to an address that names a layer is stated from the
  // address alone, as the message that replaces a page is (§13.10).
  const copyRefused = layer !== '' && artifact.error !== null && isConcealedNotFound(artifact.error);
  // The presigned channel delivers the canonical manifest document rather
  // than a body, and the response cleared the field that document
  // duplicates, so the client reconstitutes both halves from it: the body
  // reaches the rendering path and the frontmatter block reaches the
  // property table. The fences reach neither, and the response's own
  // frontmatter wins where it survived, which is the skill case, where the
  // fetched document is the authored skill file rather than the manifest.
  const split = splitDocument(fetched.value ?? '');
  const document: ManifestHalves =
    body.manifest_body_url === undefined
      ? { body: body.manifest_body, frontmatter: body.frontmatter }
      : { body: split.body, frontmatter: body.frontmatter === '' ? split.frontmatter : body.frontmatter };

  const description = descriptionOf(document.frontmatter, body.skill_raw ?? '');
  const frontmatterOpen = tab === 'frontmatter';

  return (
    <section className="surface artifact-viewer" aria-label="Artifact viewer">
      <div className="artifact-content">
        <Breadcrumb path={domainOf(body.id)} current={artifactName(body.id)} />
        {/* The header states the artifact's identity and the version being
            read. It carries no sensitivity badge: the registry stamps a
            classification on every artifact, so a badge here stands on every
            page, states what the rail's frontmatter table states a screen
            away, and pushes the version picker onto a second row under a long
            identifier. A search result keeps the badge, where a classification
            distinguishes one row from the rest. */}
        <div className="page-title">
          <h1>{artifactName(body.id)}</h1>
          <TypeBadge type={body.type} />
          <VersionPicker
            trigger={versionTrigger}
            current={body.version}
            viewing={viewing}
            onView={readVersion}
          />
          <DeprecatedBadge deprecated={body.deprecated} />
        </div>
        {/* Which copy is on the page stands under the title, ahead of the
            description, because it says whose artifact the rest of the page
            describes (§13.10). The served-from line belongs to an address
            that names no layer: a response to a read that names one carries
            no overrides, and a page held from an earlier bare read under such
            an address would otherwise state a serving layer beside the copy
            banner, which states the serving layer from the second read. */}
        {layer === '' && <ServedFrom artifact={body} id={id} />}
        {layer !== '' && <CopyBanner id={id} layer={layer} served={served} />}
        {/* The header states the description on every tab. It belongs to the
            artifact rather than to the body being read, so it stays put while
            the tabs below it change, and a reader who switches tabs does not
            watch the page reflow around a paragraph appearing and vanishing.
            The Frontmatter tab does restate the sentence in its `description`
            row, and that repetition is accepted: the row is the manifest
            reported verbatim, which is what that tab is for, while the header
            is the artifact's own identity.
            Spec: §13.10 */}
        <Lead text={description} />
        <DeprecationNotice artifact={body} />
        {artifact.loading && <Loading label="Loading the artifact." />}
        {copyRefused && (
          <div className="banner banner-danger" role="alert" data-testid="copy-refused">
            <p className="banner-title">
              The registry did not serve the copy in <BoundedValue className="mono" text={layer} />
              {viewing === '' ? '' : ` at version ${viewing}`}.
            </p>
            <p className="quiet">Still showing version {body.version}.</p>
            {viewing !== '' && (
              <button type="button" onClick={showLatest}>
                Show latest
              </button>
            )}
          </div>
        )}
        {artifact.error !== null && !copyRefused && (
          <ErrorState
            error={artifact.error}
            title="The registry did not serve that version."
            testID="version-refused"
          >
            <p className="quiet">Still showing version {body.version}.</p>
            {/* The way to the latest version drops the pin, so an address
                that names no version has none to drop: the control would
                write the address already on screen and change nothing. */}
            {viewing !== '' && (
              <button type="button" onClick={showLatest}>
                Show latest
              </button>
            )}
          </ErrorState>
        )}
        {older && (
          <div className="banner banner-accent version-notice" role="status" data-testid="older-version">
            <span className="version-notice-pin">Viewing {formatVersion(body.version)}</span>
            <span className="quiet">— not the latest.</span>
            {/* The way to the latest version drops the pin. A page that holds
                an older answer under an address that names no version is
                already on the latest version's address, whose read the
                registry refused or did not answer, so writing that address
                would change nothing. There the control issues that read again,
                which is the read of the latest version (§13.10). */}
            {viewing !== '' ? (
              <button type="button" className="version-notice-latest" onClick={showLatest}>
                Go to {formatVersion(latest)}
              </button>
            ) : (
              <button
                type="button"
                className="version-notice-latest"
                onClick={() => {
                  returnFocus();
                  retry();
                }}
              >
                Load the latest version
              </button>
            )}
          </div>
        )}
        {body.manifest_body_url !== undefined && fetched.loading && <Loading label="Fetching the artifact." />}
        {body.manifest_body_url !== undefined && fetched.error !== null && (
          <ErrorState error={fetched.error} onRetry={fetched.reload} />
        )}
        {(body.manifest_body_url === undefined || (!fetched.loading && fetched.error === null)) && (
          <Manifest
            artifact={body}
            document={document}
            tab={tab}
            onTab={setTab}
            overlap={overlap}
            description={description}
            latest={viewing === '' ? body.version : latest}
            layer={layer}
            address={window.location.hash}
            onShown={shownTab}
          />
        )}
      </div>
      <ArtifactRail
        artifact={body}
        layer={layerOf(layers.value, body)}
        frontmatter={document.frontmatter}
        showFrontmatter={!frontmatterOpen}
        overlap={overlap}
        usage={railUsage}
        description={description}
        attestationsHref={artifactHref(id, { version: viewing, layer, tab: 'attestations' })}
      />
    </section>
  );
}

/** DeprecationNotice states the §4.7.4 lifecycle warning the registry serves
 * beside the artifact's bytes, and links the upgrade target the warning names.
 * The frontmatter table carries the same pair as text, which leaves the reader
 * to notice a row among a dozen and to retype the identifier it names, so the
 * notice stands under the header and the target is the link that opens it. An
 * artifact naming no replacement still gets the notice, because the state the
 * reader has to act on is the deprecation rather than the target. */
function DeprecationNotice({ artifact }: { artifact: LoadArtifactResponse }) {
  if (artifact.deprecated !== true) {
    return null;
  }
  const replacement = artifact.replaced_by ?? '';
  return (
    <div className="banner banner-accent" role="status" data-testid="deprecated-notice">
      <p className="banner-title">This artifact is deprecated.</p>
      {replacement === '' ? (
        <p className="quiet">The registry still serves it, and its manifest names no replacement.</p>
      ) : (
        <p className="quiet">
          The registry still serves it. Its replacement is{' '}
          <a className="mono" href={artifactHref(replacement)}>
            {replacement}
          </a>
          .
        </p>
      )}
    </div>
  );
}

/** ServedFrom states, under the title, the layer that serves the copy on
 * screen and the layers whose copies of the ID it overrides, in the order of
 * the response's `overrides` member, each a link to the address of that
 * layer's copy at its latest version. It is drawn only where the response
 * lists an overridden layer, because an artifact that one layer holds would
 * state the layer the rail already names. The viewer draws it only on an
 * address that names no layer: a read that names a layer is answered without
 * the member (§7.2), and on such an address the copy banner states the
 * serving layer.
 *
 * Spec: §13.10, §4.6 (Same-ID copies) */
function ServedFrom({ artifact, id }: { artifact: LoadArtifactResponse; id: string }) {
  const overrides = artifact.overrides ?? [];
  if (overrides.length === 0) {
    return null;
  }
  return (
    <p className="serving-line" data-testid="served-from">
      Served from <LayerLabel layer={artifact.layer ?? ''} />. Overrides{' '}
      {overrides.map((overridden, index) => (
        // A layer appears once in the member, and the position keeps two
        // entries a malformed response repeats apart.
        <Fragment key={`${String(index)}:${overridden}`}>
          {index > 0 && ', '}
          {/* A layer with an empty ID has no layer-ref, so no address names
              its copy and it is stated without a link (§4.2). */}
          {overridden === '' ? (
            <LayerLabel layer="" />
          ) : (
            <a className="mono" href={artifactHref(id, { layer: overridden })}>
              <BoundedValue text={overridden} />
            </a>
          )}
        </Fragment>
      ))}
      .
    </p>
  );
}

/** LayerLabel is a layer ID as the viewer states it in a sentence: in mono,
 * isolated as its own bidirectional run, escaped, and bounded in length,
 * because the ID comes from the address or from the registry rather than from
 * the page. The empty ID, which rows an earlier release stored carry, is
 * stated as such rather than as an empty run. */
function LayerLabel({ layer }: { layer: string }) {
  return layer === '' ? <span>a layer with no ID</span> : <BoundedValue className="mono" text={layer} />;
}

/** CopyBanner states, on a page whose address names a layer, that the copy on
 * screen is not the copy the reader is served, and links to the address that
 * names the ID alone. The serving layer comes from the second read, which
 * names no layer and no version, and the banner is drawn once that read has
 * answered: nothing while it is pending, nothing where the two layers are
 * the same, and, where the read failed, was refused, or answered without a
 * layer, a banner that keeps the link and states that the serving copy could
 * not be determined, so a copy the reader is not served is never shown
 * without notice. The banner is the only place that failure is presented.
 *
 * Spec: §13.10, §4.6 (Same-ID copies) */
function CopyBanner({ id, layer, served }: { id: string; layer: string; served: Async<string> }) {
  if (served.loading) {
    return null;
  }
  const servedLayer = served.error === null ? (served.value ?? '') : '';
  if (servedLayer === layer) {
    return null;
  }
  return (
    <div className="banner banner-accent copy-notice" role="status" data-testid="copy-banner">
      <span>
        Reading the copy in <LayerLabel layer={layer} />.
      </span>
      {servedLayer === '' ? (
        <span className="quiet" data-testid="copy-banner-unknown">
          The page could not determine which copy you are served.
        </span>
      ) : (
        <span className="quiet">
          You are served the copy in <LayerLabel layer={servedLayer} />.
        </span>
      )}
      <a className="version-notice-latest" href={artifactHref(id)}>
        Go to your copy
      </a>
    </div>
  );
}

/** NoSuchCopy replaces the page when the registry answers the read of an
 * address that names a layer with not-found. Every part of it is drawn from
 * the address: the registry gives that answer for a layer that does not
 * exist, for one the reader cannot see, for one that is soft-deleted, and for
 * one that holds no row of the ID meeting the pin, and a page that varied with
 * anything the registry sent, or with the second read, would tell a layer the
 * reader cannot see from one that does not exist. It links to the address
 * that names the ID alone.
 *
 * Spec: §13.10, §4.6 (What a caller learns about other layers) */
function NoSuchCopy({ id, layer, version }: { id: string; layer: string; version: string }) {
  const title = 'No such copy';
  useFailureTitle(title);
  return (
    <section className="surface error-page" role="alert" aria-label="Failed" data-testid="no-such-copy">
      <div className="error-card">
        <p className="mono error-kind">NOT FOUND</p>
        <h1 className="error-title">{title}</h1>
        <p className="error-lead">
          The registry holds no copy of <bdi className="mono">{id}</bdi> in <LayerLabel layer={layer} />
          {version === '' ? '' : ' at version '}
          {version !== '' && <bdi className="mono">{version}</bdi>} that you can read.
        </p>
        <div className="error-actions">
          <a className="button primary" href={artifactHref(id)} data-testid="no-such-copy-served">
            Show the copy you are served
          </a>
          <a className="button" href={domainHref('')}>
            Back to catalog
          </a>
        </div>
        <p className="mono error-code">registry.not_found</p>
      </div>
    </section>
  );
}

/** artifactName is the page title: the last segment of the artifact's §4.2
 * path, which is what names the artifact itself. The domains above it are
 * the breadcrumb's, which is the one place the header states the path: a
 * second line spelling the whole identifier repeats the breadcrumb three
 * lines above it. */
function artifactName(id: string): string {
  const cut = id.lastIndexOf('/');
  return cut < 0 ? id : id.slice(cut + 1);
}

/** domainOf is the domain the artifact sits in, which is where the
 * breadcrumb above the title leads. An identifier carrying no separator sits
 * at the registry root. */
function domainOf(id: string): string {
  const cut = id.lastIndexOf('/');
  return cut < 0 ? '' : id.slice(0, cut);
}

/** descriptionOf is the artifact's own description, which the header states
 * under the title. load_artifact reports no description field of its own, so
 * it is read from the frontmatter the response carries. A skill omits the
 * field from its manifest and declares it in the authored SKILL.md instead
 * (§4.3.4), which the response carries separately, so that block is read
 * where the manifest declares none. An artifact declaring it in neither
 * yields nothing rather than a placeholder. */
function descriptionOf(frontmatter: string, skillRaw: string): string {
  const declared = declaredDescription(frontmatter);
  return declared === '' ? declaredDescription(skillRaw) : declared;
}

/** declaredDescription is the description a manifest document's frontmatter
 * block declares, or nothing where it declares none. */
function declaredDescription(document: string): string {
  const found = parseFrontmatter(document).properties.find((property) => property.key === 'description');
  return found?.value ?? '';
}

/** ManifestHalves is the manifest document split into the half the rendering
 * path renders and the half the property table renders. */
interface ManifestHalves {
  body: string;
  frontmatter: string;
}

/** VersionPicker takes the version the reader wants. load_artifact defaults
 * to the latest version and takes any other, and no response reports which
 * versions exist, so the picker takes one rather than listing a set the
 * registry does not serve.
 *
 * The closed control is the version badge in the header. Standing the field
 * and its button on a row of their own put a form under every artifact's
 * description, including the artifacts that carry one published version,
 * which is the common case and the one that has nothing to pick. The entry
 * field is disclosed from the badge instead, so the header states the version
 * and the reader who wants another one asks for it.
 *
 * Spec: §13.10
 */
function VersionPicker({
  trigger,
  current,
  viewing,
  onView,
}: {
  trigger: RefObject<HTMLButtonElement | null>;
  current: string;
  viewing: string;
  onView: (version: string) => void;
}) {
  const [open, setOpen] = useState(false);
  // aria-expanded alone states that something opened without stating what or
  // where, and the popover it discloses stands several elements away in the
  // document. The popover therefore takes a generated id the badge points
  // aria-controls at, and the badge names the kind it opens. The popover is a
  // labelled entry field with its own submit, which takes focus on opening,
  // returns it on Escape, and closes on a press outside it, so it is a
  // non-modal dialog and says so on both ends.
  const fieldId = useId();
  // The field is a transient popup, so it carries the dismissal paths the
  // other popups in this shell carry: Escape closes it and hands focus back to
  // the badge it was disclosed from, and a press or a focus move outside it
  // closes it. A reader who abandoned it on Escape was otherwise left on the
  // document body, at the top of the page, with the header row they were
  // reading gone from under them.
  const field = usePopupDismiss<HTMLSpanElement>(
    open,
    () => {
      setOpen(false);
    },
    trigger,
  );
  const label = formatVersion(current);
  return (
    <span className="version-picker">
      <button
        type="button"
        ref={trigger}
        className="badge version-picker-open"
        aria-expanded={open}
        aria-haspopup="dialog"
        aria-controls={fieldId}
        aria-label={`Version ${label === '' ? 'unstated' : label}. Read another version.`}
        onClick={() => {
          setOpen(!open);
        }}
      >
        {label === '' ? 'version' : label}
        <span aria-hidden="true" className="version-picker-caret">
          ▾
        </span>
      </button>
      {open && (
        <VersionField
          field={field}
          fieldId={fieldId}
          viewing={viewing}
          onView={(version) => {
            setOpen(false);
            onView(version);
          }}
        />
      )}
    </span>
  );
}

/** VersionField is one opening of the picker's entry field. It is mounted
 * only while the popover is open, so the string the reader last submitted is
 * discarded with it rather than reappearing with the caret at its end. A pin
 * the registry refused stays the version the page asked for, so the field
 * still opens on it, and the seeded text is selected on mount: the next
 * keystroke replaces the refused pin instead of extending it into a longer
 * one the registry refuses again.
 *
 * Spec: §13.10
 */
function VersionField({
  field,
  fieldId,
  viewing,
  onView,
}: {
  field: RefObject<HTMLSpanElement | null>;
  /** fieldId is the id the badge points aria-controls at. */
  fieldId: string;
  viewing: string;
  onView: (version: string) => void;
}) {
  const [typed, setTyped] = useState(viewing);
  const view = () => {
    onView(typed.trim());
  };
  // Selecting on mount rather than from an inline ref callback: React
  // reattaches an inline callback on every render, which would reselect the
  // whole field after each keystroke.
  const input = useRef<HTMLInputElement>(null);
  useEffect(() => {
    input.current?.select();
  }, []);
  return (
    <span className="version-picker-field" id={fieldId} role="dialog" aria-label="Read another version" ref={field}>
      <label className="label" htmlFor="version-picker-input">
        Version
      </label>
      <input
        id="version-picker-input"
        type="text"
        value={typed}
        placeholder="latest"
        ref={input}
        autoFocus
        onChange={(event) => {
          setTyped(event.target.value);
        }}
        // A single-field entry control takes Enter as its commit, because a
        // reader who typed a version reaches for the return key before the
        // adjacent button. Escape is the disclosure's own dismissal and is
        // handled with the rest of them. The commit is the key's whole
        // meaning here, so its default action is refused: the commit hands
        // the focus back to the badge while the press is still being
        // processed, and the browser would otherwise carry the same Enter on
        // to that button and disclose the field again.
        onKeyDown={(event) => {
          if (event.key === 'Enter') {
            event.preventDefault();
            view();
          }
        }}
      />
      <button type="button" onClick={view}>
        View
      </button>
    </span>
  );
}

/** Manifest is the content column's tabbed body: the manifest rendered as a
 * document, its frontmatter as a full-width property table, the authored
 * skill file where the artifact carries one, and the bundled files. A tab
 * whose artifact carries nothing is not drawn, so the set can shrink without
 * leaving a hole. */
function Manifest({
  artifact,
  document,
  tab,
  onTab,
  overlap,
  description,
  latest,
  layer,
  address,
  onShown,
}: {
  artifact: LoadArtifactResponse;
  document: ManifestHalves;
  tab: TabName;
  onTab: (tab: TabName) => void;
  overlap: OverlapRead;
  description: string;
  /** latest is the latest version, or empty where a pinned page has not
   * read it yet. The Attestations tab's command note names it, because
   * `podium verify` checks the latest version whatever version is on
   * screen. */
  latest: string;
  /** layer is the raw ID of the layer the page's address names, and the
   * empty string where it names none. The Attestations tab's command names
   * it, so the command checks the copy on the page (§13.10). */
  layer: string;
  /** address is the location hash the page stands under. The tab
   * correction runs again whenever it changes, because two addresses can
   * read as the same tab: an unknown tab name reads as the Rendered tab. */
  address: string;
  /** onShown reports the tab the strip shows, which corrects an address
   * that names a tab the page cannot show. */
  onShown: (shown: TabName) => void;
}) {
  const { body, frontmatter } = document;
  const skillRaw = artifact.skill_raw ?? '';
  // Both memos hold across a re-render that leaves the response alone, so the
  // rendered body is not re-sanitized every time a tab changes.
  const resources = useMemo(() => resourceRows(artifact), [artifact]);
  const resourceNames = useMemo(() => resources.map((row) => row.name), [resources]);
  // The frontmatter block is parsed here rather than inside the panel,
  // because the tab badge reports the parse failure and the tab is drawn
  // before the panel it opens.
  const invalid = parseFrontmatter(frontmatter).error !== '';
  // The selected file lives here rather than in the table, because a §4.4
  // prose reference in the body opens the Resources tab on the file it names
  // and the table is mounted by that press.
  const [selected, setSelected] = useState('');
  const tabs: { name: TabName; label: string; count: string; countTone?: TabCountTone }[] = [
    { name: 'rendered', label: 'Rendered', count: '' },
    { name: 'frontmatter', label: 'Frontmatter', count: invalid ? '!' : '', countTone: invalid ? 'danger' : 'quiet' },
    ...(skillRaw === '' ? [] : [{ name: 'source' as TabName, label: 'Authored source', count: '' }]),
    ...(resources.length === 0
      ? []
      : [{ name: 'resources' as TabName, label: 'Resources', count: String(resources.length) }]),
    // The figure is a warning: each artifact it counts may keep search and
    // load_domain from telling this one apart.
    { name: 'similarity', label: 'Similarity', count: similarityCount(overlap, artifact.id), countTone: 'warning' },
    // The tab is present under every outcome, an unchecked version included,
    // where it states that the registry did not check it (§13.10).
    { name: 'attestations', label: 'Attestations', count: '' },
  ];
  // A tab can disappear between renders, which is what happens when the
  // manifest arrives by link and the authored source it carried is cleared.
  const open = tabs.some((entry) => entry.name === tab) ? tab : 'rendered';
  useEffect(() => {
    onShown(open);
    // onShown is rebuilt on every render of the viewer and rewrites only an
    // address that differs, so the effect keys on the tab shown and on the
    // version read, which a move to another artifact or version changes, and
    // on the address, which can change while both stay.
  }, [open, artifact.id, artifact.version, address]);

  return (
    <TabStrip
      label="Artifact views"
      tabs={tabs}
      open={open}
      onOpen={onTab}
      revealKey={`${artifact.id}@${artifact.version}`}
    >
      <>
        {open === 'rendered' && (
          <ArtifactBody
            body={body}
            resources={resourceNames}
            onResource={(name) => {
              setSelected(name);
              onTab('resources');
            }}
          />
        )}
        {open === 'frontmatter' && <PropertyTable raw={frontmatter} offerRaw />}
        {open === 'source' && <AuthoredSource name="SKILL.md" value={skillRaw} />}
        {open === 'resources' && <ResourceTable rows={resources} selected={selected} onSelect={setSelected} />}
        {open === 'similarity' && (
          <SimilarityTab read={overlap} id={artifact.id} description={description} now={Date.now()} />
        )}
        {open === 'attestations' && <AttestationsTab artifact={artifact} latest={latest} layer={layer} />}
      </>
    </TabStrip>
  );
}

/** AuthoredSource is the authored file laid out as a file view: a line
 * stating what the tab holds with the take-away controls beside it, then a
 * bordered block whose header names the file and its extent, over a numbered
 * gutter. The reader reaches this tab to quote a line or to take the file
 * away, so the numbering and the download are what the panel is for. */
function AuthoredSource({ name, value }: { name: string; value: string }) {
  const lines = codeLines(value);
  const bytes = new TextEncoder().encode(value).length;
  return (
    <section className="source-pane">
      <div className="source-actions">
        <span className="source-lede">
          The authored file, byte for byte. The Rendered tab shows the parsed body.
        </span>
        {/* The two take-away controls stand together as one group, because
            they take the same file and differ only in where it lands. The
            copy report is reserved from the first render so no press reflows
            the row, and inside the group it is placed ahead of the pair so
            the empty slot does not stand between them. */}
        <div className="source-take">
          <CopyButton value={value} />
          <button
            type="button"
            onClick={() => {
              downloadFile(inlineHref(value, false), name);
            }}
          >
            Download {name}
          </button>
        </div>
      </div>
      {/* The split lines rather than the value, because a trailing newline
          draws a line the gutter does not number and pulls the two columns
          out of register. Copy and Download carry the value itself. */}
      <CodeBlock name={name} extra={formatSize(bytes)} lines={lines} />
    </section>
  );
}

async function fetchText(link: LargeResourceLink): Promise<string> {
  const response = await fetch(link.presigned_url);
  if (!response.ok) {
    throw new Error(`the manifest body fetch answered ${response.status}`);
  }
  return response.text();
}

/** ArtifactRail carries what came with the registry's response: where the
 * artifact came from, who the registry says built it, its frontmatter, what depends on it, and what it
 * bundles. Each section has an absent state, and the frontmatter section is
 * the exception the design fixes: where the response yields no pairs, or
 * where the Frontmatter tab is already showing the same pairs full width in
 * the content column, the section drops its header along with its table, so
 * the rail reads as provenance followed directly by relations. */
function ArtifactRail({
  artifact,
  layer,
  frontmatter,
  showFrontmatter,
  overlap,
  usage,
  description,
  attestationsHref,
}: {
  artifact: LoadArtifactResponse;
  layer: LayerRecord | null;
  frontmatter: string;
  showFrontmatter: boolean;
  overlap: OverlapRead;
  /** usage is the rail's usage section, absent where its read failed. */
  usage: RailUsage | undefined;
  description: string;
  /** attestationsHref addresses the Attestations tab of the version on
   * screen, which the Authorship section links to. */
  attestationsHref: string;
}) {
  const pairs = parseFrontmatter(frontmatter);
  const hasFrontmatter = showFrontmatter && (pairs.error !== '' || pairs.properties.length > 0);
  const resources = resourceRows(artifact);
  return (
    <aside className="artifact-rail" aria-label="Artifact details">
      <section aria-label="Provenance">
        <p className="label">Provenance</p>
        {/* Provenance is a borderless label and value list, so the bordered
            containers below it carry the sections the reader opens and
            closes. Drawing it as a table like the frontmatter beneath makes
            the two sections read as the same kind of object and flattens the
            rail. The hash is 71 characters against a rail that is far
            narrower, so the row clips it the way the layer table's source
            column clips a path: the whole digest stays in the document and
            the elision is the container's, so selecting the row, copying it,
            or hearing it read out yields the digest a reader checks against
            a build rather than the ends of it (§13.10). */}
        <dl className="rail-facts" data-testid="rail-provenance">
          <div className="rail-fact">
            <dt className="mono">layer</dt>
            <dd>{layerName(artifact) === '' ? 'unreported' : <BoundedValue text={layerName(artifact)} />}</dd>
          </div>
          <div className="rail-fact">
            <dt className="mono">visibility</dt>
            <dd>{layer === null ? 'unreported' : visibilitySummary(layer)}</dd>
          </div>
          <div className="rail-fact">
            <dt className="mono">ingested</dt>
            <dd title={layer?.last_ingested_at ?? undefined}>{ingestedLine(layer)}</dd>
          </div>
          <div className="rail-fact rail-hash-fact">
            <dt className="mono">hash</dt>
            <dd className="mono rail-hash" title={artifact.content_hash}>
              <ContentHash hash={artifact.content_hash} />
              {/* The runs are laid out as separate boxes, so a selection
                  across them carries a line break between each pair and a
                  digest pasted into a comparison does not match. The control
                  takes the value itself, on the terms every other value a
                  reader has to take away with them is copied on. */}
              <CopyButton value={artifact.content_hash} subject="Content hash" />
            </dd>
          </div>
        </dl>
      </section>
      {/* Authorship follows provenance because both state where the bytes
          came from: provenance names the layer and the run that ingested
          them, and authorship states what the registry asserts about who
          built them (§13.10). */}
      <Authorship artifact={artifact} detailsHref={attestationsHref} />
      {/* The usage and similarity sections follow provenance on every tab,
          because how the artifact is used and what it overlaps are properties
          of the artifact rather than of the panel being read. A usage read
          that failed draws no section, and the rail closes up (§13.10). */}
      <UsageSummary id={artifact.id} usage={usage} />
      <RailSimilarity read={overlap} id={artifact.id} description={description} />
      {hasFrontmatter && (
        <section aria-label="Frontmatter">
          <p className="label">Frontmatter</p>
          {/* The rail clips a scalar value, because the relation links stand
              under this table in the same scrolling column and a long
              description otherwise pushes them thousands of pixels below the
              fold. The Frontmatter panel's line about a value wrapping is
              scoped to that panel, which carries no links under it (§13.10). */}
          <PropertyTable raw={frontmatter} testID="rail-frontmatter-table" clampValues />
        </section>
      )}
      <Relations id={artifact.id} />
      <section aria-label="Bundled resources">
        {/* The count stands on the header's far edge, so the extent of the
            section is read off the header rather than by counting rows. */}
        <div className="rail-section-head">
          <p className="label">Resources</p>
          {resources.length > 0 && (
            <p className="label rail-section-count" data-testid="rail-resource-count">
              {resources.length}
            </p>
          )}
        </div>
        {resources.length === 0 ? (
          <EmptyState scope="inline">This artifact bundles no files.</EmptyState>
        ) : (
          <>
            {/* The rail splits the two deliveries, because a file that
                arrived with the response and one that is fetched on demand
                cost the reader different things to open. The tab keeps them
                as one list under a delivery column. */}
            <RailResourceGroup
              label="Inline"
              rows={resources.filter((row) => row.delivery !== fetchedDelivery)}
              absent="No file arrived with the response."
              fetched={false}
            />
            <RailResourceGroup
              label="Fetched on demand"
              rows={resources.filter((row) => row.delivery === fetchedDelivery)}
              absent="No file is fetched on demand."
              fetched
            />
          </>
        )}
      </section>
    </aside>
  );
}

/** RailResourceGroup is one delivery's files in the rail. An empty group
 * states its absence rather than disappearing, because the two groups
 * together are what tell the reader how this artifact's files arrive. Each
 * file stands on its own bordered row carrying its size, the figure that
 * says what opening it costs, and a file fetched on demand carries the
 * retrieval action on that figure because the bytes are not in the page. */
function RailResourceGroup({
  label,
  rows,
  absent,
  fetched,
}: {
  label: string;
  rows: ResourceRow[];
  absent: string;
  fetched: boolean;
}) {
  return (
    <div className="rail-group">
      <p className="label quiet">{label}</p>
      {rows.length === 0 ? (
        <EmptyState scope="inline">{absent}</EmptyState>
      ) : (
        <ul className="rail-list">
          {rows.map((row) => (
            <li key={row.name} className={fetched ? 'resource-chip fetched' : 'resource-chip'}>
              <ResourcePath name={row.name} />
              {fetched ? (
                <a
                  className="mono quiet resource-size"
                  href={row.href}
                  download={row.name}
                  aria-label={`Download ${row.name}`}
                >
                  {formatSize(row.size)} ↓
                </a>
              ) : (
                <span className="mono quiet resource-size">{formatSize(row.size)}</span>
              )}
            </li>
          ))}
        </ul>
      )}
    </div>
  );
}

/** ResourcePath is a bundled file's path in the rail. The rail is narrower
 * than a nested path, so the path is handed to the browser one segment at a
 * time with a break opportunity between them and none inside them: a path
 * that does not fit wraps at a directory boundary and each name stays whole.
 * Left to break wherever it fits, `resources/attributes.json` ends its first
 * line as `resources/attributes.js` and `good-trace.json` splits at its
 * hyphen, both of which read as files that do not exist. */
function ResourcePath({ name }: { name: string }) {
  const segments = name.split('/');
  return (
    <span className="mono">
      {segments.map((segment, index) => (
        // The path is fixed for the row, so the position is the only key a
        // repeated segment can take.
        <Fragment key={index}>
          <span className="resource-segment">{index === 0 ? segment : `/${segment}`}</span>
          {index < segments.length - 1 ? <wbr /> : null}
        </Fragment>
      ))}
    </span>
  );
}

/** layerName is the layer the artifact was served from, empty where the
 * response reports none. The rail states that absence rather than standing an
 * empty value in the section. */
function layerName(artifact: LoadArtifactResponse): string {
  return artifact.layer ?? '';
}

/** layerOf is the record for the layer the artifact was served from. The
 * layer list is a second read, so it is absent while that read is in flight
 * and after one that failed, and a layer the caller cannot see is absent from
 * a list that did answer. Each case leaves the rows it feeds unreported. */
function layerOf(layers: LayerRecord[] | null, artifact: LoadArtifactResponse): LayerRecord | null {
  const id = artifact.layer ?? '';
  if (layers === null || id === '') {
    return null;
  }
  return layers.find((record) => record.id === id) ?? null;
}

/** ingestedLine states when the artifact's layer was last ingested and the
 * reference the run landed on, which is the pair that says which revision of
 * the source the bytes above came from. The age is what the row displays and
 * the exact stamp stays on the row's title, the same discipline the layer
 * panel's ingest column and the abbreviated hash below follow. */
function ingestedLine(layer: LayerRecord | null): string {
  if (layer === null) {
    return 'unreported';
  }
  const at = layer.last_ingested_at ?? '';
  const age = at === '' ? 'never' : since(at, Date.now());
  const ref = ingestedRef(layer);
  return ref === '' ? age : `${age} · ${ref}`;
}

/** inboundLabel names an edge from the perspective of the artifact it ends
 * at. Every edge the dependents endpoint serves arrives at this artifact
 * (§4.7.3: the reverse index holds the edges whose `to` is this artifact,
 * and `from` is the artifact that declared the relation), so the raw edge
 * kind beside the `from` link would state the relationship backwards: it
 * would read as this artifact delegating to the one that delegates to it.
 * Each label therefore reads in the passive direction, and an edge kind this
 * UI does not know still reads inbound rather than inverted. */
function inboundLabel(kind: string): string {
  switch (kind) {
    case 'delegates_to':
      return 'delegated to by';
    case 'mcpServers':
      return 'referenced by';
    default:
      return `${kind} by`;
  }
}

/** RelationChip is one artifact named by a relation group: the reference as
 * the edge states it, and the viewer route it opens. */
interface RelationChip {
  href: string;
  text: string;
}

/** RailGroup is one labelled band of the relations rail. It carries the label
 * so a band that reports a state other than its members, such as a read that
 * failed or a reverse index with no edges, still names the relation it stands
 * for. */
function RailGroup({ label, children }: { label: string; children: ReactNode }) {
  return (
    <div className="rail-group">
      <p className="label quiet">{label}</p>
      {children}
    </div>
  );
}

/** RailRelationGroup draws the dependent artifacts that declared one relation
 * to this artifact. A group is drawn only when it has members, so its list is
 * never empty. The count stands beside the label once a group holds more than
 * one member, where a single chip already counts itself. */
function RailRelationGroup({ label, chips }: { label: string; chips: RelationChip[] }) {
  return (
    <RailGroup label={chips.length > 1 ? `${label} · ${chips.length}` : label}>
      <ul className="relation-list">
        {chips.map((chip) => (
          <li key={chip.text} className="relation-chip">
            <span className="relation-dot" aria-hidden="true" />
            <a className="mono" href={chip.href}>
              {chip.text}
            </a>
          </li>
        ))}
      </ul>
    </RailGroup>
  );
}

/** inboundGroups splits the reverse-index edges into one group per relation,
 * in the order the registry served them. A relation nobody declared stands no
 * group of its own. */
function inboundGroups(edges: DependencyEdge[]): { label: string; chips: RelationChip[] }[] {
  const groups = new Map<string, RelationChip[]>();
  for (const edge of edges) {
    const label = inboundLabel(edge.kind);
    const chips = groups.get(label) ?? [];
    chips.push({ href: artifactHref(edge.from), text: edge.from });
    groups.set(label, chips);
  }
  return [...groups].map(([label, chips]) => ({ label, chips }));
}

/** dependentsLabel heads the band that stands for the dependents as a whole:
 * the absent state when the reverse index holds no edges, and the failure
 * band when the read does not answer. §13.10 puts the dependent artifacts on
 * this surface, so the reader has to be told when there are none and when
 * they went unreported. */
const dependentsLabel = 'dependents';

/** Relations lists the artifacts that depend on this one (§4.7.3), as §13.10
 * requires. The reverse-index edges arrive on their own request, so an
 * artifact with no edges is a state of the dependents band rather than of the
 * page. */
function Relations({ id }: { id: string }) {
  const edges = useAsync(() => dependentsOf(id), [id]);
  const groups = edges.value === null ? [] : inboundGroups(edges.value);
  return (
    <section aria-label="Relations">
      <p className="label">Relations</p>
      {edges.loading && <Loading label="Loading relations." />}
      {edges.error !== null && (
        <RailGroup label={dependentsLabel}>
          <ErrorState error={edges.error} onRetry={edges.reload} />
        </RailGroup>
      )}
      {edges.value !== null && groups.length === 0 && (
        <RailGroup label={dependentsLabel}>
          <EmptyState scope="inline">Nothing depends on this artifact.</EmptyState>
        </RailGroup>
      )}
      {groups.map((group) => (
        <RailRelationGroup key={group.label} label={group.label} chips={group.chips} />
      ))}
    </section>
  );
}

/** ResourceRow is one bundled file. The registry splits them one by one, so a
 * single artifact can carry inline files beside fetched ones, and they are
 * one list distinguished by the delivery column rather than two lists. Every
 * row is retrievable: nothing is previewed, so the row's own action is the
 * only path to the file. */
interface ResourceRow {
  name: string;
  format: string;
  delivery: string;
  size: number;
  href: string;
  // The media type the registry recorded for the file. Only a fetched file
  // carries one, so an inline file leaves it empty and the detail card states
  // that the registry recorded none rather than dropping the row.
  contentType: string;
}

function resourceRows(artifact: LoadArtifactResponse): ResourceRow[] {
  const base64 = artifact.resources_base64 === true;
  const inline = Object.entries(artifact.resources ?? {}).map(([name, value]) => ({
    name,
    format: formatOf(name),
    delivery: base64 ? 'inline, base64' : 'inline',
    // One binary file puts the whole inline set into base64, so the size the
    // row states is the file's own byte count rather than the length of the
    // encoding it arrived in.
    size: base64 ? base64Bytes(value) : new TextEncoder().encode(value).length,
    href: inlineHref(value, base64),
    contentType: '',
  }));
  const fetched = Object.entries(artifact.large_resources ?? {}).map(([name, link]) => ({
    name,
    format: formatOf(name, link.content_type),
    delivery: fetchedDelivery,
    size: link.size,
    href: link.presigned_url,
    contentType: link.content_type ?? '',
  }));
  return [...inline, ...fetched];
}

/** inlineHref is what the row's download action retrieves for a file that
 * arrived in the response. The bytes are already in the page, so the action
 * points at a data URL carrying them: it needs no second request and, unlike
 * an object URL, no revocation once the reader leaves the row. */
function inlineHref(value: string, base64: boolean): string {
  if (base64) {
    return `data:application/octet-stream;base64,${value}`;
  }
  return `data:text/plain;charset=utf-8,${encodeURIComponent(value)}`;
}

/** base64Bytes is how many bytes a base64 string decodes to. It is derived
 * from the encoding's own arithmetic rather than by decoding, because the row
 * states a size and has no other use for the bytes. */
function base64Bytes(value: string): number {
  const encoded = value.replace(/[\s=]+$/, '');
  return Math.floor((encoded.length * 3) / 4);
}

/** extensionFormats names the format a filename suffix carries. The suffix
 * itself is already the end of the file cell, so a column that restated it
 * would carry nothing: `checklist.md` is markdown and `otel-dump.tar.gz` is an
 * archive. A suffix with no entry here has no better name than itself. */
const extensionFormats: Record<string, string> = {
  md: 'markdown',
  markdown: 'markdown',
  ndjson: 'ndjson',
  jsonl: 'ndjson',
  yml: 'yaml',
  txt: 'text',
  gz: 'archive',
  tgz: 'archive',
  tar: 'archive',
  zip: 'archive',
  bz2: 'archive',
  xz: 'archive',
  zst: 'archive',
};

/** contentTypeFormats names the format a media type carries, for a fetched
 * file whose suffix names none. The media type itself has its own row in the
 * detail card, so printing it in the format column would state one value
 * twice and name the format nowhere. */
const contentTypeFormats: Record<string, string> = {
  'text/markdown': 'markdown',
  'text/plain': 'text',
  'text/csv': 'csv',
  'application/json': 'json',
  'application/x-ndjson': 'ndjson',
  'application/gzip': 'archive',
  'application/zip': 'archive',
  'application/x-tar': 'archive',
  'application/octet-stream': 'binary',
};

/** formatOf is the row's format column: what kind of file the row is, drawn
 * from the file's suffix and, for a fetched file whose suffix names no known
 * format, from the media type the registry recorded. */
function formatOf(name: string, contentType?: string): string {
  const dot = name.lastIndexOf('.');
  const extension = dot <= 0 ? '' : name.slice(dot + 1).toLowerCase();
  const named = extensionFormats[extension];
  if (named !== undefined) {
    return named;
  }
  const mediaType = (contentType ?? '').split(';')[0].trim().toLowerCase();
  const fromType = contentTypeFormats[mediaType];
  if (fromType !== undefined) {
    return fromType;
  }
  return extension === '' ? 'unknown' : extension;
}

/** ResourceTable lists every bundled file as one set distinguished by its
 * delivery column. Nothing is previewed, so the row's action is the only path
 * to the file, and the control above the table takes the whole set at once.
 * Selecting a row opens the detail card under the table. */
function ResourceTable({
  rows,
  selected,
  onSelect,
}: {
  rows: ResourceRow[];
  selected: string;
  onSelect: (name: string) => void;
}) {
  const detail = rows.find((row) => row.name === selected) ?? null;
  const total = rows.reduce((sum, row) => sum + row.size, 0);
  return (
    <>
      <button
        type="button"
        className="download-all"
        data-testid="download-all"
        onClick={() => {
          for (const row of rows) {
            downloadFile(row.href, row.name);
          }
        }}
      >
        Download all ↓ {formatSize(total)}
      </button>
      <table className="data-table" aria-label="Resources">
        <thead>
          <tr>
            <th className="column-label">File</th>
            <th className="column-label">Format</th>
            <th className="column-label">Size</th>
            <th className="column-label">Delivery</th>
            {/* The download column carries no header; the button in it
                names itself. */}
            <th />
          </tr>
        </thead>
        <tbody>
          {rows.map((row) => (
            <tr
              key={row.name}
              className={row.name === selected ? 'row-selected' : ''}
              onClick={() => {
                onSelect(row.name);
              }}
            >
              <td className="mono">
                {/* The file name is a button so the selection that drives the
                    detail card has an input path that is not a pointer click
                    on the row. A row carries no role a keyboard reaches, so
                    without the button the card below the table is unreachable
                    without a mouse. The row's own click handler stays for the
                    pointer, so a click anywhere in the row still selects it. */}
                <button
                  type="button"
                  className="resource-name"
                  aria-pressed={row.name === selected}
                  onClick={() => {
                    onSelect(row.name);
                  }}
                >
                  {row.name}
                </button>
              </td>
              <td className="mono">{row.format}</td>
              <td className="mono">{formatSize(row.size)}</td>
              <td>
                <span className="badge badge-quiet">{row.delivery}</span>
              </td>
              <td>
                {/* The selected row's action is the primary one on the page:
                    the detail card below states that file's attributes, so
                    the two controls that retrieve it read as one pair rather
                    than as the card's action and an outlined row control
                    that happens to do the same thing. */}
                <a
                  className={row.name === selected ? 'button primary' : 'button'}
                  href={row.href}
                  download={row.name}
                >
                  Download ↓
                </a>
              </td>
            </tr>
          ))}
        </tbody>
      </table>
      {detail !== null && (
        <div className="resource-detail" data-testid="resource-detail">
          <div className="resource-detail-head">
            <p className="label">Selected</p>
            <p className="mono">{detail.name}</p>
          </div>
          {/* The file's attributes are a labelled property grid rather than
              one dot-joined line, so each value is read against the name of
              the attribute it answers and the card states the same set for
              every file. The grid reuses the rail's fact list, because both
              present the same kind of label and value pairs. */}
          <div className="resource-detail-body">
            <dl className="rail-facts" data-testid="resource-detail-facts">
              <div className="rail-fact">
                <dt className="mono">format</dt>
                <dd>{detail.format}</dd>
              </div>
              <div className="rail-fact">
                <dt className="mono">size</dt>
                <dd>{formatSize(detail.size)}</dd>
              </div>
              <div className="rail-fact">
                <dt className="mono">delivery</dt>
                <dd>{detail.delivery}</dd>
              </div>
              <div className="rail-fact">
                <dt className="mono">content type</dt>
                <dd className={detail.contentType === '' ? 'quiet' : undefined}>
                  {detail.contentType === '' ? 'not recorded' : detail.contentType}
                </dd>
              </div>
            </dl>
            <a className="button primary" href={detail.href} download={detail.name}>
              Download ↓
            </a>
          </div>
        </div>
      )}
    </>
  );
}

/** downloadFile retrieves one file without leaving the page. An inline file
 * is already in the document as a data URL and a fetched one is a presigned
 * URL, so both are taken by the same anchor. */
function downloadFile(href: string, name: string): void {
  const anchor = window.document.createElement('a');
  anchor.href = href;
  anchor.download = name;
  anchor.click();
}

/** formatSize states a byte count the way the control above the table does.
 * The unit is chosen from the count so a bundle of a few kilobytes and one of
 * a few hundred megabytes read the same way. */
export function formatSize(bytes: number): string {
  if (bytes < 1024) {
    return `${String(bytes)} B`;
  }
  if (bytes < 1024 * 1024) {
    return `${(bytes / 1024).toFixed(1)} KB`;
  }
  return `${(bytes / (1024 * 1024)).toFixed(1)} MB`;
}
