import type * as React from "react";

/*
 * The landing page's inline SVG artwork: the feature diagrams, the deployment
 * icons, and the server-side integration icons.
 *
 * The deployment and integration icons are transcribed from
 * web/design/site/podium-design-reference.html; the feature diagrams are
 * simplified from that reference (see the feature diagrams section).
 * The reference carries one copy per theme with hard-coded fills; this module
 * carries one copy whose colours come from classes defined in landing.css, so
 * a single set of markup serves both themes:
 *
 *   .l-dg-ink / .l-dg-ink-fill      primary shapes
 *   .l-dg-meta / .l-dg-meta-fill    connectors and de-emphasized shapes
 *   .l-dg-accent / .l-dg-accent-fill  selected and visible states
 *   .l-dg-tick                      a glyph drawn on top of an accent fill
 *   .l-dg-on-accent-fill            text set on top of an accent fill
 *   .l-dg-paper                     the panel colour behind a primary shape
 *
 * The diagrams carry no masks and no ids, so no id can collide when a diagram
 * renders more than once in a document.
 *
 * Every diagram is decorative and carries aria-hidden, because the card text
 * beside it states the same thing in prose.
 */

/** Names the diagram a feature card shows. */
export type FeatureDiagramKey =
  | "domains"
  | "materialization"
  | "layers"
  | "security"
  | "access"
  | "usage"
  | "overlap";

/** Names the icon a deployment card shows. */
export type DeploymentIconKey = "folder" | "database" | "asterisk";

/** Names the icon an integration row shows. */
export type IntegrationIconKey =
  | "cylinder"
  | "cube"
  | "nodes"
  | "sparkle"
  | "circles"
  | "padlock"
  | "seal"
  | "branch"
  | "scroll"
  | "pulse"
  | "bell";

/* --------------------------------------------------------- feature diagrams */

/*
 * The feature diagrams are single-glyph icons drawn from the left edge of the
 * viewBox, so they line up down the feature list. They are simpler than the
 * reference's diagrams: the list row is narrow, and a busy diagram competed
 * with the text beside it.
 */

/** A catalog that branches into domains, as a text tree. */
export function DomainsDiagram(): React.ReactElement {
  return (
    <svg className="l-dg" width="200" height="80" viewBox="0 0 240 96" aria-hidden="true">
      <g className="l-dg-mono" fontSize="15">
        <text className="l-dg-ink-fill" x="4" y="18" fontWeight="600">
          catalog
        </text>
        <path
          className="l-dg-meta"
          d="M12 26 V84 M12 42 H26 M12 63 H26 M12 84 H26"
          strokeWidth="1.6"
          fill="none"
        />
        <text className="l-dg-ink-fill" x="32" y="47">
          platform
        </text>
        <text className="l-dg-ink-fill" x="32" y="68">
          analytics
        </text>
        <text className="l-dg-ink-fill" x="32" y="89">
          finance
        </text>
      </g>
    </svg>
  );
}

/** The catalog's four tiles, the two in the accent copied into a workspace. */
const CATALOG_TILES = [
  { x: 16, y: 24, picked: false },
  { x: 50, y: 24, picked: true },
  { x: 16, y: 50, picked: true },
  { x: 50, y: 50, picked: false },
] as const;

/** Two artifacts picked out of a catalog and materialized into a workspace. */
export function MaterializationDiagram(): React.ReactElement {
  return (
    <svg className="l-dg" width="200" height="80" viewBox="0 0 240 96" aria-hidden="true">
      <rect
        className="l-dg-meta"
        x="6"
        y="14"
        width="84"
        height="68"
        rx="6"
        fill="none"
        strokeWidth="1.6"
        strokeDasharray="5 4"
      />
      {CATALOG_TILES.map((tile) =>
        tile.picked ? (
          <rect
            key={`${tile.x}-${tile.y}`}
            className="l-dg-accent-fill"
            x={tile.x}
            y={tile.y}
            width="30"
            height="22"
            rx="4"
          />
        ) : (
          <rect
            key={`${tile.x}-${tile.y}`}
            className="l-dg-meta"
            x={tile.x}
            y={tile.y}
            width="30"
            height="22"
            rx="4"
            fill="none"
            strokeWidth="1.4"
            opacity=".55"
          />
        ),
      )}
      <path
        className="l-dg-meta"
        d="M104 48h24m-6-5l6 5-6 5"
        strokeWidth="1.8"
        fill="none"
        strokeLinecap="round"
        strokeLinejoin="round"
      />
      <rect className="l-dg-accent-fill" x="142" y="24" width="30" height="22" rx="4" />
      <rect className="l-dg-accent-fill" x="142" y="50" width="30" height="22" rx="4" />
    </svg>
  );
}

/** Three small stacked layers, the topmost in the accent, with their names. */
export function LayersDiagram(): React.ReactElement {
  return (
    <svg className="l-dg" width="200" height="80" viewBox="0 0 240 96" aria-hidden="true">
      <g className="l-dg-paper l-dg-ink" strokeWidth="1.6" strokeLinejoin="round">
        <path d="M8 72 L40 62 L72 72 L40 82 Z" />
        <path d="M8 48 L40 38 L72 48 L40 58 Z" />
      </g>
      <path
        className="l-dg-accent-fill l-dg-ink"
        d="M8 24 L40 14 L72 24 L40 34 Z"
        strokeWidth="1.6"
        strokeLinejoin="round"
      />
      <g className="l-dg-mono l-dg-ink-fill" fontSize="15">
        <text x="88" y="29">
          personal
        </text>
        <text x="88" y="53">
          team
        </text>
        <text x="88" y="77">
          org
        </text>
      </g>
    </svg>
  );
}

/** A padlock with an accent keyhole. */
export function AccessDiagram(): React.ReactElement {
  return (
    <svg className="l-dg" width="200" height="80" viewBox="0 0 240 96" aria-hidden="true">
      <path
        className="l-dg-ink"
        d="M20 44 V32 a18 18 0 0 1 36 0 V44"
        fill="none"
        strokeWidth="2"
        strokeLinecap="round"
      />
      <rect className="l-dg-paper l-dg-ink" x="10" y="44" width="56" height="44" rx="6" strokeWidth="2" />
      <circle className="l-dg-accent-fill" cx="38" cy="62" r="5" />
      <path className="l-dg-accent" d="M38 66 V76" strokeWidth="3" strokeLinecap="round" />
    </svg>
  );
}

/**
 * A gauge: a half-circle track, its filled share in the accent, and a needle
 * from the hub. The accent arc ends 135 degrees round the 40-unit radius, and
 * the needle points along the same angle.
 */
export function UsageDiagram(): React.ReactElement {
  return (
    <svg className="l-dg" width="200" height="80" viewBox="0 0 240 96" aria-hidden="true">
      <path
        className="l-dg-meta"
        d="M10 80 A40 40 0 0 1 90 80"
        fill="none"
        strokeWidth="10"
        opacity=".3"
      />
      <path className="l-dg-accent" d="M10 80 A40 40 0 0 1 78.3 51.7" fill="none" strokeWidth="10" />
      <path className="l-dg-ink" d="M50 80 L71 59" strokeWidth="3" strokeLinecap="round" />
      <circle className="l-dg-ink-fill" cx="50" cy="80" r="5" />
    </svg>
  );
}

/** Two overlapping cards, the shared area in the accent. */
export function OverlapDiagram(): React.ReactElement {
  return (
    <svg className="l-dg" width="200" height="80" viewBox="0 0 240 96" aria-hidden="true">
      <rect className="l-dg-paper" x="8" y="10" width="100" height="56" rx="6" />
      <rect className="l-dg-paper" x="60" y="30" width="100" height="56" rx="6" />
      <rect className="l-dg-accent-fill" x="60" y="30" width="48" height="36" />
      <g className="l-dg-ink" fill="none" strokeWidth="1.8">
        <rect x="8" y="10" width="100" height="56" rx="6" />
        <rect x="60" y="30" width="100" height="56" rx="6" />
      </g>
    </svg>
  );
}

/** A shield outline carrying a check in the accent. */
export function SecurityDiagram(): React.ReactElement {
  return (
    <svg className="l-dg" width="200" height="80" viewBox="0 0 240 96" aria-hidden="true">
      <path
        className="l-dg-paper l-dg-ink"
        d="M38 6 L72 17 V44 C72 66 57 81 38 90 C19 81 4 66 4 44 V17 Z"
        strokeWidth="2"
        strokeLinejoin="round"
      />
      <path
        className="l-dg-accent"
        d="M23 47l10 10 21-22"
        fill="none"
        strokeWidth="3.5"
        strokeLinecap="round"
        strokeLinejoin="round"
      />
    </svg>
  );
}

/** The diagram each feature card names, keyed by the content model's value. */
export const featureDiagrams: Record<FeatureDiagramKey, () => React.ReactElement> = {
  domains: DomainsDiagram,
  materialization: MaterializationDiagram,
  layers: LayersDiagram,
  security: SecurityDiagram,
  access: AccessDiagram,
  usage: UsageDiagram,
  overlap: OverlapDiagram,
};

/* -------------------------------------------------------- deployment icons */

/** A folder, marking the deployment that is one directory on disk. */
export function FolderIcon(): React.ReactElement {
  return (
    <svg className="l-dg" width="17" height="15" viewBox="0 0 20 17" aria-hidden="true">
      <path className="l-dg-accent" d="M1 4.5h6l2 2.5h10V16H1z" fill="none" strokeWidth="1.6" />
    </svg>
  );
}

/** A database cylinder, marking the deployment that runs one server. */
export function DatabaseIcon(): React.ReactElement {
  return (
    <svg className="l-dg" width="16" height="17" viewBox="0 0 18 19" aria-hidden="true">
      <g className="l-dg-accent" fill="none" strokeWidth="1.6">
        <ellipse cx="9" cy="4" rx="6.6" ry="2.7" />
        <path d="M2.4 4v11c0 1.5 3 2.7 6.6 2.7s6.6-1.2 6.6-2.7V4" />
        <path d="M2.4 9.5c0 1.5 3 2.7 6.6 2.7s6.6-1.2 6.6-2.7" />
      </g>
    </svg>
  );
}

/** A six-spoke asterisk, marking the deployment that runs several replicas. */
export function AsteriskIcon(): React.ReactElement {
  return (
    <svg className="l-dg" width="17" height="17" viewBox="0 0 18 18" aria-hidden="true">
      <g className="l-dg-accent" strokeWidth="1.6" strokeLinecap="round">
        <path d="M9 2.2v13.6M3.1 5.6l11.8 6.8M14.9 5.6L3.1 12.4" />
      </g>
      <g className="l-dg-accent-fill">
        <circle cx="9" cy="2.6" r="1.7" />
        <circle cx="9" cy="15.4" r="1.7" />
        <circle cx="3.4" cy="5.8" r="1.7" />
        <circle cx="14.6" cy="12.2" r="1.7" />
        <circle cx="14.6" cy="5.8" r="1.7" />
        <circle cx="3.4" cy="12.2" r="1.7" />
      </g>
    </svg>
  );
}

/** The icon each deployment card names, keyed by the content model's value. */
export const deploymentIcons: Record<DeploymentIconKey, () => React.ReactElement> = {
  folder: FolderIcon,
  database: DatabaseIcon,
  asterisk: AsteriskIcon,
};

/* ------------------------------------------------------- integration icons */

/** A cylinder, for the metadata store row. */
export function CylinderIcon(): React.ReactElement {
  return (
    <svg className="l-dg" width="15" height="15" viewBox="0 0 16 16" aria-hidden="true">
      <g className="l-dg-meta" fill="none" strokeWidth="1.5">
        <ellipse cx="8" cy="4" rx="6" ry="2.4" />
        <path d="M2 4v8c0 1.3 2.7 2.4 6 2.4s6-1.1 6-2.4V4" />
        <path d="M2 8.4c0 1.3 2.7 2.4 6 2.4s6-1.1 6-2.4" />
      </g>
    </svg>
  );
}

/** A cube, for the object storage row. */
export function CubeIcon(): React.ReactElement {
  return (
    <svg className="l-dg" width="15" height="16" viewBox="0 0 16 17" aria-hidden="true">
      <g className="l-dg-meta" fill="none" strokeWidth="1.5">
        <path d="M8 1.2l6 3v8.6l-6 3-6-3V4.2z" />
        <path d="M2 4.2l6 3 6-3M8 7.2v8.6" />
      </g>
    </svg>
  );
}

/** Three linked nodes, for the vector index row. */
export function NodesIcon(): React.ReactElement {
  return (
    <svg className="l-dg" width="15" height="15" viewBox="0 0 16 16" aria-hidden="true">
      <g className="l-dg-meta" fill="none" strokeWidth="1.5">
        <circle cx="8" cy="2.6" r="1.8" />
        <circle cx="2.6" cy="13" r="1.8" />
        <circle cx="13.4" cy="13" r="1.8" />
      </g>
      <path
        className="l-dg-meta"
        d="M7 4.2L3.6 11.3M9 4.2l3.4 7.1M4.5 13h7"
        fill="none"
        strokeWidth="1.4"
      />
    </svg>
  );
}

/** Two sparkles, for the embeddings row. */
export function SparkleIcon(): React.ReactElement {
  return (
    <svg className="l-dg" width="15" height="15" viewBox="0 0 16 16" aria-hidden="true">
      <g className="l-dg-meta-fill">
        <path d="M4 1.5l1.2 2.8L8 5.5 5.2 6.7 4 9.5 2.8 6.7 0 5.5l2.8-1.2z" />
        <path d="M11 7l.9 2.1 2.1.9-2.1.9-.9 2.1-.9-2.1L8 10l2.1-.9z" />
      </g>
    </svg>
  );
}

/** Two overlapping circles, for the overlap detection row. */
export function CirclesIcon(): React.ReactElement {
  return (
    <svg className="l-dg" width="15" height="15" viewBox="0 0 16 16" aria-hidden="true">
      <g className="l-dg-meta" fill="none" strokeWidth="1.5">
        <circle cx="5.8" cy="8" r="4.6" />
        <circle cx="10.2" cy="8" r="4.6" />
      </g>
    </svg>
  );
}

/** A padlock, for the identity row. */
export function PadlockIcon(): React.ReactElement {
  return (
    <svg className="l-dg" width="14" height="16" viewBox="0 0 15 17" aria-hidden="true">
      <g className="l-dg-meta" fill="none" strokeWidth="1.5">
        <rect x="2" y="7" width="11" height="8.5" rx="2" />
        <path d="M4.8 7V5a2.7 2.7 0 015.4 0v2" />
      </g>
    </svg>
  );
}

/** A shield with a check, for the author attestation row. */
export function SealIcon(): React.ReactElement {
  return (
    <svg className="l-dg" width="14" height="16" viewBox="0 0 15 17" aria-hidden="true">
      <g className="l-dg-meta" fill="none" strokeWidth="1.5" strokeLinejoin="round" strokeLinecap="round">
        <path d="M7.5 1.2 13 3.1v4.6c0 3.6-2.4 6.2-5.5 7.9C4.4 13.9 2 11.3 2 7.7V3.1z" />
        <path d="M5 8.2l1.8 1.8 3.3-3.4" />
      </g>
    </svg>
  );
}

/** A branch, for the layer sources row. */
export function BranchIcon(): React.ReactElement {
  return (
    <svg className="l-dg" width="15" height="16" viewBox="0 0 16 17" aria-hidden="true">
      <g className="l-dg-meta" fill="none" strokeWidth="1.5">
        <circle cx="4" cy="3.2" r="2.1" />
        <circle cx="4" cy="13.8" r="2.1" />
        <circle cx="12" cy="8.5" r="2.1" />
      </g>
      <path
        className="l-dg-meta"
        d="M4 5.3v6.4M6.1 4.2c3 .6 3.9 2 3.9 4.3M6.1 12.8c3-.6 3.9-2 3.9-4.3"
        fill="none"
        strokeWidth="1.4"
      />
    </svg>
  );
}

/** A page with ruled lines, for the audit log row. */
export function ScrollIcon(): React.ReactElement {
  return (
    <svg className="l-dg" width="15" height="15" viewBox="0 0 16 16" aria-hidden="true">
      <path
        className="l-dg-meta"
        d="M3.5 2h8.3a1.5 1.5 0 0 1 1.5 1.5V14H5a1.5 1.5 0 0 1-1.5-1.5z"
        fill="none"
        strokeWidth="1.5"
      />
      <path className="l-dg-meta" d="M6.2 5.6h4.6M6.2 8.4h4.6M6.2 11.2h2.8" strokeWidth="1.4" />
    </svg>
  );
}

/** A pulse line, for the tracing row. */
export function PulseIcon(): React.ReactElement {
  return (
    <svg className="l-dg" width="15" height="15" viewBox="0 0 16 16" aria-hidden="true">
      <path
        className="l-dg-meta"
        d="M1 8.5h3.2l2-5.3 3.2 9.6 2-4.3H15"
        fill="none"
        strokeWidth="1.5"
        strokeLinejoin="round"
        strokeLinecap="round"
      />
    </svg>
  );
}

/** A bell, for the notifications row. */
export function BellIcon(): React.ReactElement {
  return (
    <svg className="l-dg" width="15" height="15" viewBox="0 0 16 16" aria-hidden="true">
      <path
        className="l-dg-meta"
        d="M4 11.3V7.2a4 4 0 0 1 8 0v4.1l1.4 1.5H2.6z"
        fill="none"
        strokeWidth="1.5"
        strokeLinejoin="round"
      />
      <path
        className="l-dg-meta"
        d="M6.4 14.4a1.7 1.7 0 0 0 3.2 0"
        fill="none"
        strokeWidth="1.5"
        strokeLinecap="round"
      />
    </svg>
  );
}

/** The icon each integration row names, keyed by the content model's value. */
export const integrationIcons: Record<IntegrationIconKey, () => React.ReactElement> = {
  cylinder: CylinderIcon,
  cube: CubeIcon,
  nodes: NodesIcon,
  sparkle: SparkleIcon,
  circles: CirclesIcon,
  padlock: PadlockIcon,
  seal: SealIcon,
  branch: BranchIcon,
  scroll: ScrollIcon,
  pulse: PulseIcon,
  bell: BellIcon,
};
