import { execFileSync } from "node:child_process";
import { existsSync, readFileSync, readdirSync, statSync } from "node:fs";
import { join, posix, relative, sep } from "node:path";

import {
  parseFrontmatter,
  splitFrontmatter,
  type Frontmatter,
  type Include,
} from "./content/frontmatter";
import type { BuildDiagnostic, SiteConfig, StaticFile } from "./types";

/** A markdown file carrying frontmatter, before its body has been parsed. */
export type DiscoveredPage = {
  /** docs-relative source path, e.g. "getting-started/quickstart.md". */
  source: string;
  /** Repository-relative path, used in diagnostics. */
  file: string;
  route: string;
  body: string;
  bodyStartLine: number;
  frontmatter: Frontmatter;
};

export type Discovery = {
  pages: DiscoveredPage[];
  statics: StaticFile[];
  diagnostics: BuildDiagnostic[];
};

/**
 * Jekyll excluded dotfiles and underscore-prefixed entries, and the published
 * site never carried them. Keeping that rule avoids publishing editor droppings
 * and build caches.
 */
function isSkipped(entry: string): boolean {
  return entry.startsWith(".") || entry.startsWith("_");
}

function walk(dir: string, acc: string[] = []): string[] {
  for (const entry of readdirSync(dir).sort()) {
    if (isSkipped(entry)) continue;
    const full = join(dir, entry);
    if (statSync(full).isDirectory()) walk(full, acc);
    else acc.push(full);
  }
  return acc;
}

/** Maps a docs-relative source path to its published route. */
export function routeForPage(source: string, permalink: string | null): string {
  if (permalink !== null) {
    if (permalink === "/") return "/index.html";
    return permalink.endsWith("/") ? `${permalink}index.html` : permalink;
  }
  return `/${source.replace(/\.md$/, ".html")}`;
}

/**
 * Reads the corpus and classifies every file.
 *
 * A markdown file with frontmatter is a page. A markdown file without it is not
 * a page: it is published verbatim at its source path, which is what the
 * previous build did, and it gets no navigation entry and no link rewriting.
 */
export function discover(config: SiteConfig): Discovery {
  const diagnostics: BuildDiagnostic[] = [];
  const pages: DiscoveredPage[] = [];
  const statics: StaticFile[] = [];

  for (const absolute of walk(config.docsDir)) {
    const source = relative(config.docsDir, absolute).split(sep).join(posix.sep);
    const file = relative(config.repoRoot, absolute).split(sep).join(posix.sep);

    if (!source.endsWith(".md")) {
      statics.push({ route: `/${source}`, sourcePath: file });
      continue;
    }

    const raw = readFileSync(absolute, "utf8");
    const split = splitFrontmatter(raw);
    if (split.frontmatter === null) {
      statics.push({ route: `/${source}`, sourcePath: file });
      continue;
    }

    const frontmatter = parseFrontmatter(split.frontmatter, file, diagnostics);
    if (frontmatter === null) continue;

    pages.push({
      source,
      file,
      route: routeForPage(source, frontmatter.permalink),
      body: appendInclude(split.body, frontmatter.include, config, file, diagnostics),
      bodyStartLine: split.bodyStartLine,
      frontmatter,
    });
  }

  reportDuplicateRoutes(pages, diagnostics);
  return { pages, statics, diagnostics };
}

function reportDuplicateRoutes(
  pages: DiscoveredPage[],
  diagnostics: BuildDiagnostic[],
): void {
  const seen = new Map<string, string>();
  for (const page of pages) {
    const previous = seen.get(page.route);
    if (previous !== undefined) {
      diagnostics.push({
        file: page.file,
        line: 1,
        column: 1,
        message: `route "${page.route}" is already published by ${previous}`,
      });
      continue;
    }
    seen.set(page.route, page.file);
  }
}

/**
 * Reads the last commit date for every file under docs/ in one pass.
 *
 * A shallow clone carries no history, so this returns an empty map and pages
 * render without a date rather than failing the build.
 */
export function lastModified(config: SiteConfig): Map<string, string> {
  const dates = new Map<string, string>();
  let output: string;
  try {
    output = execFileSync(
      "git",
      ["log", "--pretty=format:%cI", "--name-only", "--no-merges", "--", "docs"],
      { cwd: config.repoRoot, encoding: "utf8", maxBuffer: 32 * 1024 * 1024 },
    );
  } catch {
    return dates;
  }

  let current = "";
  for (const line of output.split("\n")) {
    if (line === "") continue;
    if (/^\d{4}-\d{2}-\d{2}T/.test(line)) {
      current = line;
      continue;
    }
    // Commits arrive newest first, so the first mention of a path is its most
    // recent change.
    if (!dates.has(line)) dates.set(line, current);
  }
  return dates;
}

/**
 * Appends a repo-root file's markdown to a page body.
 *
 * A file such as CHANGELOG.md is maintained at the repository root, where the
 * release process edits it and where a reader on github.com finds it. Reading
 * it here publishes the same content as a page without a second copy to keep in
 * step, and the appended markdown goes through the rest of the pipeline like
 * any other body, so its headings, links, and fenced blocks are checked.
 *
 * Diagnostics are reported against the page that declared the include, since
 * that is the file an author would edit.
 */
function appendInclude(
  body: string,
  include: Include | null,
  config: SiteConfig,
  file: string,
  diagnostics: BuildDiagnostic[],
): string {
  if (include === null) return body;

  const source = join(config.repoRoot, include.file);
  if (!existsSync(source)) {
    diagnostics.push({
      file,
      line: null,
      column: null,
      message: `"include" names ${include.file}, which does not exist`,
    });
    return body;
  }

  const contents = rebaseLinks(transformInclude(readFileSync(source, "utf8"), include), {
    includeDir: posix.dirname(include.file),
    pageDir: posix.dirname(file),
    docsPrefix: relative(config.repoRoot, config.docsDir).split(sep).join(posix.sep),
  });
  return `${body.trimEnd()}\n\n${contents}`;
}

/** Where an included file's links resolve from and where they must resolve to. */
type LinkBase = {
  /** Repository-relative directory of the included file. */
  includeDir: string;
  /** Repository-relative directory of the page that includes it. */
  pageDir: string;
  /** Repository-relative documentation directory, "" when it is the root. */
  docsPrefix: string;
};

/**
 * Re-expresses an included file's links to documentation pages relative to the
 * page that includes it.
 *
 * CHANGELOG.md sits at the repository root, so it links a documentation page as
 * docs/deployment/operations/upgrade-notes.md, which resolves on github.com. On
 * the site the same markdown becomes part of docs/about/changelog.md, where that
 * link would resolve under docs/about/docs/. Rewriting each link that points
 * into the documentation directory relative to the including page keeps one
 * source that works in both places, and the rewritten link still goes through
 * the link check.
 *
 * Inline links, with or without a title, and reference definitions are
 * rewritten. Links in fenced blocks and in inline code spans, absolute URLs,
 * anchors, and links outside the documentation directory are left alone, since
 * a code sample quotes its link text as written.
 */
function rebaseLinks(contents: string, base: LinkBase): string {
  const inFence = fenceTracker();

  return contents
    .split("\n")
    .map((line) => {
      if (inFence(line)) return line;

      const definition = /^( {0,3}\[(?!\^)[^\]]+\]:[ \t]*)(<[^>]*>|\S+)(.*)$/.exec(line);
      if (definition !== null) {
        return `${definition[1] ?? ""}${rebaseTarget(definition[2] ?? "", base)}${definition[3] ?? ""}`;
      }

      return outsideCodeSpans(line, (text) =>
        text.replace(
          /\]\([ \t]*(<[^>]*>|[^\s)]+)((?:[ \t]+(?:"[^"]*"|'[^']*'|\([^()]*\)))?[ \t]*)\)/g,
          (_match, target: string, title: string) => `](${rebaseTarget(target, base)}${title})`,
        ),
      );
    })
    .join("\n");
}

/**
 * Rewrites one link destination that resolves into the documentation directory
 * relative to the including page, keeping angle brackets when it had them.
 * Every other destination comes back unchanged.
 */
function rebaseTarget(target: string, base: LinkBase): string {
  const angled = target.startsWith("<") && target.endsWith(">");
  const bare = angled ? target.slice(1, -1) : target;
  if (bare === "" || /^[a-z][a-z0-9+.-]*:/i.test(bare) || bare.startsWith("#") || bare.startsWith("/")) {
    return target;
  }

  const resolved = posix.normalize(posix.join(base.includeDir, bare));
  const insideDocs =
    base.docsPrefix === ""
      ? resolved !== ".." && !resolved.startsWith("../")
      : resolved === base.docsPrefix || resolved.startsWith(`${base.docsPrefix}/`);
  if (!insideDocs) return target;

  const rebased = posix.relative(base.pageDir, resolved);
  return angled ? `<${rebased}>` : rebased;
}

/**
 * Applies rewrite to the parts of one line that lie outside inline code spans.
 *
 * A code span opens on a run of backticks and closes on the next run of the
 * same length, as CommonMark reads it; a run with no partner is literal text.
 * Spans are matched within the line, so a span that a line break splits is
 * read as literal backticks on each line.
 */
function outsideCodeSpans(line: string, rewrite: (text: string) => string): string {
  const runs = [...line.matchAll(/`+/g)].map((match) => ({ start: match.index, length: match[0].length }));
  let out = "";
  let textStart = 0;

  for (let i = 0; i < runs.length; i++) {
    const open = runs[i];
    if (open === undefined || open.start < textStart) continue;
    const closeIndex = runs.findIndex((run, j) => j > i && run.length === open.length);
    const close = runs[closeIndex];
    if (close === undefined) continue;

    out += rewrite(line.slice(textStart, open.start)) + line.slice(open.start, close.start + close.length);
    textStart = close.start + close.length;
    i = closeIndex;
  }

  return out + rewrite(line.slice(textStart));
}

/**
 * Returns a reader that takes a file's lines in order and reports whether each
 * one belongs to a fenced code block, its opening and closing lines included.
 *
 * It follows CommonMark's fence rules as they read outside any container. An
 * opening fence is a run of three or more backticks or tildes at up to three
 * spaces of indentation, and a backtick fence's info string holds no backtick,
 * which keeps a line such as ```` ```x``` ```` inline code. The block closes
 * only on a run of the same character at least as long as the opening one, at
 * up to three spaces of indentation and followed by nothing but white space,
 * so a shorter run or the other character inside the block is content.
 *
 * Indentation counts from the start of the line rather than from a list item's
 * content column. A fence indented four or more spaces, such as one nested two
 * list levels deep, is therefore read as text on both its opening and closing
 * lines, which keeps the reader in step with itself.
 */
function fenceTracker(): (line: string) => boolean {
  let open: { marker: string; length: number } | null = null;

  return (line) => {
    if (open === null) {
      const opening = /^ {0,3}(`{3,}|~{3,})(.*)$/.exec(line);
      const run = opening?.[1] ?? "";
      if (run === "" || (run.startsWith("`") && (opening?.[2] ?? "").includes("`"))) return false;
      open = { marker: run.charAt(0), length: run.length };
      return true;
    }

    const closing = /^ {0,3}(`{3,}|~{3,})[ \t]*$/.exec(line)?.[1] ?? "";
    if (closing.charAt(0) === open.marker && closing.length >= open.length) open = null;
    return true;
  };
}

/**
 * Drops the sections an include excludes and pushes the rest down.
 *
 * A standalone file opens at h1 and runs its own outline from there. Inside a
 * page that outline has to nest under the page's own headings, which is what
 * demote does, and it also decides how much of the file reaches the rail on the
 * right, since that rail lists a fixed depth range.
 *
 * Fenced blocks are tracked so a comment opening with a hash is not read as a
 * heading.
 */
function transformInclude(contents: string, include: Include): string {
  const lines = stripLeadingTitle(contents).split("\n");
  const kept: string[] = [];
  const inFence = fenceTracker();
  let skippingBelow: number | null = null;

  for (const line of lines) {
    const heading = inFence(line) ? null : /^(#{1,6})(\s+)(.*)$/.exec(line);
    if (heading === null) {
      if (skippingBelow === null) kept.push(line);
      continue;
    }

    const depth = heading[1]?.length ?? 0;
    // A section ends at the next heading that is no deeper than its own.
    if (skippingBelow !== null && depth <= skippingBelow) skippingBelow = null;
    if (skippingBelow === null && include.skipSections.includes(headingTitle(heading[3] ?? ""))) {
      skippingBelow = depth;
      continue;
    }
    if (skippingBelow !== null) continue;

    const level = Math.min(6, depth + include.demote);
    kept.push(`${"#".repeat(level)}${heading[2] ?? " "}${heading[3] ?? ""}`);
  }

  return kept.join("\n").trim();
}

/** A heading's text with link brackets removed, which is what a skip matches. */
function headingTitle(text: string): string {
  return text
    .replace(/\[([^\]]*)\]\([^)]*\)/g, "$1")
    .replace(/\[([^\]]*)\]/g, "$1")
    .trim();
}

/**
 * Drops an included file's opening h1.
 *
 * A standalone file such as CHANGELOG.md opens with its own title, which the
 * including page already supplies from its frontmatter. Keeping both puts a
 * second h1 partway down the page, which breaks the heading outline the build
 * checks.
 */
function stripLeadingTitle(contents: string): string {
  const trimmed = contents.trimStart();
  if (!trimmed.startsWith("# ")) return trimmed;
  const newline = trimmed.indexOf("\n");
  return newline === -1 ? "" : trimmed.slice(newline + 1).trimStart();
}
