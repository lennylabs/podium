import { readFileSync } from "node:fs";
import { dirname, resolve } from "node:path";
import { fileURLToPath } from "node:url";

import type { SiteConfig } from "./types";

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
    // The budget is measured on the gzip-compressed index, because that is
    // what a reader downloads: GitHub Pages serves the file gzipped, and the
    // page prefetches it in idle time (client/search.ts). The raw size grew
    // with every release and every reference section, so a raw limit had to be
    // raised repeatedly, from 600kB to 845kB. The compressed size is about a
    // quarter of the raw size and grows correspondingly more slowly. The
    // budget was 256kB until the Signing and attestation section added its
    // concept, tutorial, and troubleshooting pages, which took the index from
    // about 251kB to about 263kB; 288kB left room for routine
    // documentation growth. The per-layer vector keys took the index to
    // about 288.1kB after their prose had been trimmed of the passages the
    // upgrade notes and the backend page repeated, because what remains
    // documents new settings and refusals; 292kB keeps the margin small, so
    // the split below stays the next step. When the compressed index reaches it, split the
    // index per section, which is the other fix the check's own message
    // names.
    searchIndexLimitGzipBytes: 292 * 1024,
    ...overrides,
  };
}

export { SITE_DIR, REPO_ROOT };
