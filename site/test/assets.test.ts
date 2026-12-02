import { existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { join, resolve } from "node:path";

import { afterEach, describe, expect, it } from "vitest";

import {
  copyStatics,
  emitFonts,
  emitSearchIndex,
  emitStylesheet,
  ensureDir,
  iconVersion,
  searchIndexFiles,
  writeFile,
} from "../src/build/assets";
import { SITE_DIR } from "../src/build/config";
import type { SplitSearchIndex } from "../src/build/search";
import type { SearchIndexPart, SearchManifest } from "../src/client/search-index";
import { configFor } from "./support/corpus";

const TEMP_ROOT = resolve(SITE_DIR, "test/.tmp");
const disposals: Array<() => void> = [];

afterEach(() => {
  while (disposals.length > 0) disposals.pop()?.();
});

function scratch(): string {
  mkdirSync(TEMP_ROOT, { recursive: true });
  const root = mkdtempSync(join(TEMP_ROOT, "assets-"));
  disposals.push(() => rmSync(root, { recursive: true, force: true }));
  return root;
}

describe("ensureDir and writeFile", () => {
  it("creates every missing directory on the way to the file", () => {
    const root = scratch();
    const target = join(root, "a/b/c/page.html");

    writeFile(target, "<p>Body.</p>");

    expect(readFileSync(target, "utf8")).toBe("<p>Body.</p>");
  });

  it("overwrites a file that already exists", () => {
    const root = scratch();
    const target = join(root, "page.html");

    writeFile(target, "first");
    writeFile(target, "second");

    expect(readFileSync(target, "utf8")).toBe("second");
  });

  it("creates a directory that already exists without failing", () => {
    const root = scratch();

    ensureDir(join(root, "a"));
    ensureDir(join(root, "a"));

    expect(existsSync(join(root, "a"))).toBe(true);
  });
});

describe("emitFonts", () => {
  it("copies each declared weight and writes a rule naming it", () => {
    const root = scratch();
    const config = configFor(root, join(root, "docs"), {
      outDir: join(root, "out"),
      basePath: "/base",
    });

    const css = emitFonts(config);

    expect(css).toContain('font-family: "Space Grotesk";');
    expect(css).toContain('font-family: "JetBrains Mono";');
    expect(css).toContain('font-family: "Anton";');
    expect(css).toContain("font-display: swap;");
    expect(css).toContain(
      'src: url("/base/assets/fonts/space-grotesk-latin-400-normal.woff2") format("woff2");',
    );
    expect(
      existsSync(join(root, "out/assets/fonts/space-grotesk-latin-400-normal.woff2")),
    ).toBe(true);
  });

  it("serves fonts from the site's own origin rather than a font CDN", () => {
    const root = scratch();
    const config = configFor(root, join(root, "docs"), { outDir: join(root, "out") });

    expect(emitFonts(config)).not.toContain("//");
  });
});

describe("emitStylesheet", () => {
  it("writes one hashed file and returns its published URL", () => {
    const root = scratch();
    const config = configFor(root, join(root, "docs"), {
      outDir: join(root, "out"),
      basePath: "/base",
    });

    const href = emitStylesheet(config, "@font-face { font-family: X; }");

    expect(href).toMatch(/^\/base\/assets\/site-[0-9a-f]{8}\.css$/);
    expect(existsSync(join(root, "out/assets", href.split("/").pop()!))).toBe(true);
  });

  it("puts the token definitions ahead of the rules that read them", () => {
    const root = scratch();
    const config = configFor(root, join(root, "docs"), { outDir: join(root, "out") });

    const href = emitStylesheet(config, "");
    const css = readFileSync(join(root, "out/assets", href.split("/").pop()!), "utf8");

    expect(css.indexOf("--page:")).toBeLessThan(css.indexOf(".d-topbar"));
  });

  it("returns the same name for the same input", () => {
    const root = scratch();
    const config = configFor(root, join(root, "docs"), { outDir: join(root, "out") });

    expect(emitStylesheet(config, "a")).toBe(emitStylesheet(config, "a"));
  });

  it("returns a different name when the font rules change", () => {
    const root = scratch();
    const config = configFor(root, join(root, "docs"), { outDir: join(root, "out") });

    expect(emitStylesheet(config, "a")).not.toBe(emitStylesheet(config, "b"));
  });
});

describe("copyStatics", () => {
  it("publishes each file at the route it was discovered under", () => {
    const root = scratch();
    mkdirSync(join(root, "docs/assets/diagrams"), { recursive: true });
    writeFileSync(join(root, "docs/assets/diagrams/a.svg"), "<svg/>");
    writeFileSync(join(root, "docs/notes.md"), "# Notes\n");

    const config = configFor(root, join(root, "docs"), { outDir: join(root, "out") });

    copyStatics(config, [
      { route: "/assets/diagrams/a.svg", sourcePath: "docs/assets/diagrams/a.svg" },
      { route: "/notes.md", sourcePath: "docs/notes.md" },
    ]);

    expect(readFileSync(join(root, "out/assets/diagrams/a.svg"), "utf8")).toBe("<svg/>");
    expect(readFileSync(join(root, "out/notes.md"), "utf8")).toBe("# Notes\n");
  });

  it("copies nothing for an empty list", () => {
    const root = scratch();
    const config = configFor(root, join(root, "docs"), { outDir: join(root, "out") });

    copyStatics(config, []);

    expect(existsSync(join(root, "out"))).toBe(false);
  });
});

/** A split index with two sections, each holding one document. */
function split(guideText: string): SplitSearchIndex {
  const part = (id: string, term: string, position: number): SearchIndexPart => ({
    documentIds: { [position]: id },
    fieldLength: { [position]: [1] },
    storedFields: { [position]: {} },
    index: [[term, { 0: { [position]: 1 } }]],
    gaps: [position + 1],
  });
  return {
    manifest: {
      stats: {
        documentCount: 2,
        nextId: 2,
        fieldIds: { text: 0 },
        averageFieldLength: [1],
        dirtCount: 0,
        serializationVersion: 2,
      },
      termCount: 2,
    },
    parts: [
      { name: "guide", part: part("/guide/a.html", guideText, 0) },
      { name: "reference", part: part("/reference/b.html", "beta", 1) },
    ],
  };
}

describe("searchIndexFiles", () => {
  it("names each file after its contents so a stale index is never served", () => {
    const first = searchIndexFiles(split("alpha"));
    const again = searchIndexFiles(split("alpha"));
    const changed = searchIndexFiles(split("gamma"));

    expect(first).toEqual(again);
    expect(first.manifest.file).toMatch(/^search-manifest-[0-9a-f]{8}\.json$/);
    expect(first.sections.map((file) => file.file)).toEqual([
      expect.stringMatching(/^search-index-guide-[0-9a-f]{8}\.json$/),
      expect.stringMatching(/^search-index-reference-[0-9a-f]{8}\.json$/),
    ]);
    // A change to one section renames that section's file and the manifest,
    // and leaves the other section's file, which a browser may have cached.
    expect(changed.sections[0]?.file).not.toBe(first.sections[0]?.file);
    expect(changed.sections[1]?.file).toBe(first.sections[1]?.file);
    expect(changed.manifest.file).not.toBe(first.manifest.file);
  });

  it("lists every section file in the manifest by its name relative to the manifest", () => {
    const files = searchIndexFiles(split("alpha"));
    const manifest = JSON.parse(files.manifest.contents) as SearchManifest;

    expect(manifest.sections).toEqual(
      files.sections.map(({ name, file }) => ({ name, file })),
    );
    expect(manifest.termCount).toBe(2);
    expect(manifest.stats.documentCount).toBe(2);
  });
});

describe("emitSearchIndex", () => {
  it("writes every file under assets/ and returns the manifest's URL", () => {
    const root = scratch();
    const config = configFor(root, join(root, "docs"), { basePath: "/base" });
    const files = searchIndexFiles(split("alpha"));

    const url = emitSearchIndex(config, files);

    expect(url).toBe(`/base/assets/${files.manifest.file}`);
    for (const file of [files.manifest, ...files.sections]) {
      expect(readFileSync(join(config.outDir, "assets", file.file), "utf8")).toBe(file.contents);
    }
  });
});

describe("iconVersion", () => {
  it("changes only when an icon's bytes change", () => {
    const root = scratch();
    const config = configFor(root, join(root, "docs"));
    const icon = "docs/assets/logo/mark.svg";
    writeFile(join(root, icon), "<svg>one</svg>");

    const before = iconVersion(config, [icon]);
    expect(iconVersion(config, [icon])).toBe(before);

    writeFile(join(root, icon), "<svg>two</svg>");
    expect(iconVersion(config, [icon])).not.toBe(before);
  });

  it("ignores an icon that is not on disk rather than failing the build", () => {
    const root = scratch();
    const config = configFor(root, join(root, "docs"));

    expect(iconVersion(config, ["docs/assets/logo/absent.svg"])).toMatch(/^[0-9a-f]{8}$/);
  });
});
