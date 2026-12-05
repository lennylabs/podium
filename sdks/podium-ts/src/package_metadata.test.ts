import { readFileSync } from "node:fs";
import { createRequire } from "node:module";
import { dirname, join } from "node:path";
import { describe, expect, it } from "vitest";
import { LIBRARY_VERSIONS } from "./attest/verify.js";

// The package metadata against the Sigstore releases the client verifies
// with, and the Node.js releases the documentation names for the package and
// for its attestation path. The published package runs on Node.js 20 or
// later, while the exact @sigstore releases it pins as optional peers declare
// a narrower range, so the documents state both and this suite keeps them in
// step with the installed packages.

interface PackageJson {
  name?: string;
  version?: string;
  engines?: { node?: string };
  peerDependencies?: Record<string, string>;
  peerDependenciesMeta?: Record<string, { optional?: boolean }>;
  devDependencies?: Record<string, string>;
}

const pkg = JSON.parse(readFileSync(new URL("../package.json", import.meta.url), "utf-8")) as PackageJson;

const doc = (path: string): string => readFileSync(new URL(`../../../${path}`, import.meta.url), "utf-8");

// The documents that name the Node.js releases of the package and of its
// attestation path.
const NODE_DOCS = [
  "docs/signing-and-attestation/consumers/sdks.md",
  "docs/consuming/custom-via-sdk.md",
  "docs/deployment/operations/upgrade-notes.md",
  "README.md",
  "CONTRIBUTING.md",
  "docs/about/contributing.md",
];

// SIGSTORE_NODE_RANGE is the engines range of the pinned @sigstore/verify,
// @sigstore/bundle, and @sigstore/core releases, the narrowest of the four
// (@sigstore/protobuf-specs 0.5.2 admits Node.js 20.5 and later), and
// SIGSTORE_NODE_PROSE is the way the documents state it. A new pin that
// changes the range changes both, together with the documents.
const SIGSTORE_NODE_RANGE = "^22.22.2 || ^24.15.0 || >=26.0.0";
const SIGSTORE_NODE_PROSE = /22\.22\.2 or later in\s+the 22 line, 24\.15\.0 or later in\s+the 24 line, (and|or) 26 or later/;

// installedManifest reads the package.json of an installed @sigstore package,
// resolving @sigstore/core through @sigstore/verify as checkLibraryVersions
// does.
function installedManifest(name: string): PackageJson {
  const req = createRequire(import.meta.url);
  const from = name === "@sigstore/core" ? createRequire(req.resolve("@sigstore/verify")) : req;
  for (let dir = dirname(from.resolve(name)); ; dir = dirname(dir)) {
    try {
      const m = JSON.parse(readFileSync(join(dir, "package.json"), "utf-8")) as PackageJson;
      if (m.name === name) return m;
    } catch {
      // keep walking up
    }
    if (dirname(dir) === dir) throw new Error(`no package.json for ${name}`);
  }
}

describe("package metadata", () => {
  // Spec: §7.6.3 — the client verifies with the Sigstore libraries at the
  // exact releases the package names as optional peer dependencies.
  it("pins the optional Sigstore peers to the releases the client verifies with", () => {
    expect(Object.keys(pkg.peerDependencies ?? {}).sort()).toEqual(Object.keys(LIBRARY_VERSIONS).sort());
    for (const [name, version] of Object.entries(LIBRARY_VERSIONS)) {
      expect(pkg.peerDependencies?.[name], name).toBe(version);
      expect(pkg.peerDependenciesMeta?.[name]?.optional, name).toBe(true);
      expect(pkg.devDependencies?.[name], name).toBe(version);
      expect(installedManifest(name).version, name).toBe(version);
    }
  });

  // Spec: §7.6.3 — a client under no policy loads no Sigstore library, so
  // the package admits Node.js 20, and the documents name the narrower range
  // of the pinned Sigstore releases for a policy above none.
  it("names Node.js 20 for the package and the Sigstore range for attestation in every document", () => {
    expect(pkg.engines?.node).toBe(">=20");
    for (const name of ["@sigstore/verify", "@sigstore/bundle", "@sigstore/core"]) {
      expect(installedManifest(name).engines?.node, name).toBe(SIGSTORE_NODE_RANGE);
    }
    for (const path of NODE_DOCS) {
      const text = doc(path);
      expect(text, path).toMatch(/Node\.js 20 or later/);
      expect(text, path).toMatch(SIGSTORE_NODE_PROSE);
    }
  });
});
