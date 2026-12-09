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
    // about 251kB to about 263kB, and then 288kB and 292kB as the per-layer
    // keys and the consumers of copies in several layers documented their
    // settings and refusals. The index measured 299,009 bytes (292.0kB) when
    // it passed 292kB, and the budget became 296kB. The attestation outcome of
    // search and domain listings and the coverage report then took the merged
    // index to 303,798 bytes (296.7kB), and the budget became 300kB. The
    // source-change rules of a git layer and the layer-qualified podium
    // verify argument then took the merged index to 307,500 bytes (300.3kB),
    // and 304kB leaves a small margin. The client version floor and the
    // JSON-RPC errors of MCP resource requests then took the merged index to
    // 311,586 bytes (304.3kB), and the budget became 308kB; that figure is
    // the CI toolchain's (Node 20), and a Node linked against an older zlib
    // compresses the same index to about 310.5kB, so a local check can fail
    // where CI passes; run the site check under Node 20. The layer ID rule,
    // the registry and client fix bundles, and the record version upgrade
    // notice then took the merged index to 315,532 bytes (308.1kB) under
    // Node 22, which CI also measured above 308kB, and the budget became
    // 320kB. The outbound webhook pages for receivers and deliveries shared
    // across replicas (delivery IDs, retries, windows across replicas, and
    // shutdown) then took the merged index to 328,117 bytes (320.4kB) under
    // Node 22, and the budget became 336kB, which leaves room for the rest
    // of the 0.8.0 high-availability pages without a raise per page. The
    // 0.9.0 CNSA 2.0 pages (ML-DSA-87 keys, record version 4, SHA-384
    // digests, audit schema version 2, identity keys, and the author keys
    // and Sigstore timestamp option) then took the merged index to about
    // 338kB under Node 22, and the budget became 352kB, which leaves room
    // for the rest of the 0.9.0 pages.
    // Raising the limit is the remedy for growth: splitting the index per
    // section was tried in #362 and dropped, because MiniSearch scores BM25
    // over statistics of the whole collection, so every query needs every
    // section file, and the split files together were about 11% larger than
    // the single index.
    searchIndexLimitGzipBytes: 352 * 1024,
    ...overrides,
  };
}

export { SITE_DIR, REPO_ROOT };
