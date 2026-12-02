import { readFileSync } from "node:fs";
import { dirname, resolve } from "node:path";
import { fileURLToPath } from "node:url";

import { TOP_LEVEL_SECTION, type SiteConfig } from "./types";

const SITE_DIR = resolve(dirname(fileURLToPath(import.meta.url)), "../..");
const REPO_ROOT = resolve(SITE_DIR, "..");

/**
 * Reads the version constant out of the Go source so the site and the binary
 * report the same number. A release overrides the constant with -ldflags, and
 * the site is rebuilt from the tagged tree, so reading the source is correct
 * at the point the site is generated.
 */
export function readVersion(repoRoot: string = REPO_ROOT): string {
  const source = readFileSync(
    resolve(repoRoot, "internal/buildinfo/buildinfo.go"),
    "utf8",
  );
  const match = source.match(/^\s*Version\s*=\s*"([^"]+)"/m);
  if (!match || match[1] === undefined) {
    throw new Error(
      "could not read the Version constant from internal/buildinfo/buildinfo.go",
    );
  }
  return match[1];
}

/**
 * The published site lives under a path prefix on GitHub Pages. Every emitted
 * URL carries it, and moving to a custom domain is a matter of setting it to
 * the empty string.
 */
export function loadConfig(overrides: Partial<SiteConfig> = {}): SiteConfig {
  const repoRoot = overrides.repoRoot ?? REPO_ROOT;
  const basePath = overrides.basePath ?? process.env.PODIUM_SITE_BASE_PATH ?? "/podium";

  return {
    siteUrl: process.env.PODIUM_SITE_URL ?? "https://lennylabs.github.io",
    basePath: basePath === "/" ? "" : basePath.replace(/\/$/, ""),
    repoRoot,
    docsDir: resolve(repoRoot, "docs"),
    outDir: resolve(SITE_DIR, "dist"),
    editBase: "https://github.com/lennylabs/podium/edit/main",
    repoUrl: "https://github.com/lennylabs/podium",
    version: overrides.version ?? readVersion(repoRoot),
    // The search index is published as a manifest and one file per top-level
    // documentation section (client/search-index.ts), and each file has its
    // own budget. The budgets are measured on the gzip-compressed files,
    // because that is what a reader downloads: GitHub Pages serves the files
    // gzipped, and the page prefetches them in idle time (client/search.ts).
    //
    // The index was a single file until it reached its 288kB budget at about
    // 286kB. Divided per section, the same corpus measured as follows, in kB
    // gzipped: deployment 112.3, reference 59.6, signing-and-attestation
    // 36.0, consuming 25.4, authoring 25.2, about 23.9, getting-started 16.6,
    // managing 15.3, the top-level pages 2.7, and the manifest 0.4, for 317kB
    // in all. The total exceeds the single file's size because a term that
    // occurs in several sections is written once per section, and each file
    // records where its terms sit in the single index. Each budget is its
    // section's measured size plus 20% or 4kB, whichever is larger, rounded
    // up to a whole kB, which leaves room for routine documentation growth.
    // A section that reaches its budget is divided again or its budget is
    // raised deliberately. A new top-level section needs an entry here before
    // the check passes.
    searchManifestLimitGzipBytes: 2 * 1024,
    searchSectionLimitsGzipBytes: {
      deployment: 135 * 1024,
      reference: 72 * 1024,
      "signing-and-attestation": 44 * 1024,
      consuming: 31 * 1024,
      authoring: 31 * 1024,
      about: 29 * 1024,
      "getting-started": 21 * 1024,
      managing: 20 * 1024,
      [TOP_LEVEL_SECTION]: 7 * 1024,
    },
    ...overrides,
  };
}

export { SITE_DIR, REPO_ROOT };
