// The region a wide table scrolls sideways in, and the frame that draws its
// focus ring.
//
// A region that scrolls must be reachable from the keyboard, so the scroll
// container is a named, focusable region. Its focus ring cannot be drawn on
// the container itself: the layer table and the recoverable layers pin
// columns with `position: sticky`, and a positioned cell paints after the
// container's own outline, so while the table scrolled the pinned cells hid
// the ring's right edge and part of its top. The frame around the container
// does not scroll, and it draws the ring on an overlay stacked above the
// pinned cells.

import type { ReactNode } from 'react';

/** TableRegion wraps a table in the focusable region it scrolls in and the
 * frame that draws the region's focus ring. */
export function TableRegion({ label, children }: { label: string; children: ReactNode }) {
  return (
    <div className="table-frame">
      <div className="table-scroll" tabIndex={0} role="region" aria-label={label}>
        {children}
      </div>
    </div>
  );
}
