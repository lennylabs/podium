// The rail's elided digest. The artifact viewer's provenance rows state the
// content hash and the Authorship section names a key-based signer by its key
// identifier, and both are longer than the rail is wide, so both draw through
// this one component and elide the same way.

import { splitHash } from '../hash';

/** ContentHash draws a §6.4 content hash as the three runs the rail elides it
 * through: the lead, which names the algorithm and opens the digest, the
 * middle, which the rail takes out, and the last digest characters, which stay
 * drawn because they are the other end a reader compares against another copy.
 * The runs together are the whole hash, so a reader who has to check the
 * digest gets it out of the page by selecting or copying the row.
 *
 * The elided run is in the document at no width, and the marker beside it is
 * what says the digest was cut. Left to the container's own ellipsis the run
 * had to hold a width that drew the ellipsis and nothing else, and against a
 * 173px rail no width did both (§13.10). The marker is out of the
 * accessibility tree because the run it marks is read out whole. */
export function ContentHash({ hash }: { hash: string }) {
  const runs = splitHash(hash);
  return (
    <>
      <span className="rail-hash-lead">
        <bdi>{runs.lead}</bdi>
      </span>
      <span className="rail-hash-middle">
        <bdi>{runs.middle}</bdi>
      </span>
      {/* A digest short enough to stand whole leaves the elided run empty,
          and a marker over nothing states a cut that did not happen. */}
      {runs.middle !== '' && (
        <span className="rail-hash-ellipsis" aria-hidden="true">
          …
        </span>
      )}
      <span className="rail-hash-tail">
        <bdi>{runs.tail}</bdi>
      </span>
    </>
  );
}
