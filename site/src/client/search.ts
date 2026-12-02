import type MiniSearchType from "minisearch";

import { NAVIGATE_EVENT } from "./router";
import {
  SEARCH_FIELDS,
  SEARCH_OPTIONS,
  STORED_FIELDS,
  describeHit,
  type StoredFields,
} from "./search-fields";
import {
  mergeSearchIndex,
  type SearchIndexPart,
  type SearchManifest,
  type SerializedIndex,
} from "./search-index";
import { processTerm } from "./search-terms";

let index: MiniSearchType<StoredFields> | null = null;
let loading: Promise<void> | null = null;

/**
 * How long loading the index may take before it is abandoned. A request that
 * hangs would otherwise hold the shared load forever, and every later search
 * would wait on it instead of retrying. A timed-out load counts as failed.
 */
const LOAD_TIMEOUT_MS = 15_000;

/** Shown in the results while the index cannot be loaded. */
const UNAVAILABLE = `<li class="search-empty">Search could not load. Type to try again.</li>`;

/**
 * Fetches the prebuilt index and the search engine. The page schedules this
 * when it is idle (prefetchWhenIdle), and the reader's first interaction with
 * the search field starts it if it has not run, so the first search rarely
 * waits on the download.
 */
async function load(basePath: string): Promise<void> {
  if (index !== null) return;
  // The engine is fetched alongside the index rather than in the page bundle,
  // so neither delays the page's first render.
  // The build writes the manifest under a hashed name and names it on the
  // body, and the manifest names the section files by their hashed names, so
  // every file is immutable and no fetch returns a stale corpus.
  const url =
    document.body.dataset["searchIndex"] ?? `${basePath}/assets/search-manifest.json`;
  const [{ default: MiniSearch }, serialized] = await Promise.all([
    import("minisearch"),
    fetchIndex(url),
  ]);
  index = MiniSearch.loadJS<StoredFields>(serialized, {
    fields: SEARCH_FIELDS,
    storeFields: STORED_FIELDS,
    processTerm,
    searchOptions: SEARCH_OPTIONS,
  });
}

/**
 * Fetches the manifest, then every section file at once, and reassembles the
 * single index. Every query is ranked against the whole corpus
 * (search-index.ts), so a search waits for all the section files rather than
 * for the ones its results come from.
 *
 * The load is abandoned after LOAD_TIMEOUT_MS. The abort also covers reading
 * the bodies, so a response that stalls midway fails the same way as one that
 * never starts, and one failed file fails the whole load.
 */
async function fetchIndex(manifestUrl: string): Promise<SerializedIndex> {
  const controller = new AbortController();
  const timer = window.setTimeout(() => controller.abort(), LOAD_TIMEOUT_MS);
  try {
    const manifest = await fetchJson<SearchManifest>(manifestUrl, controller.signal);
    // Section files are named relative to the manifest.
    const base = new URL(manifestUrl, document.baseURI);
    const parts = await Promise.all(
      manifest.sections.map(({ file }) =>
        fetchJson<SearchIndexPart>(new URL(file, base).href, controller.signal),
      ),
    );
    return mergeSearchIndex(manifest, parts);
  } finally {
    window.clearTimeout(timer);
  }
}

async function fetchJson<T>(url: string, signal: AbortSignal): Promise<T> {
  const response = await fetch(url, { signal });
  if (!response.ok) throw new Error(`search index: HTTP ${response.status}`);
  return (await response.json()) as T;
}

/**
 * Starts the load once and shares it. A failed load clears the shared promise,
 * so a prefetch that fails in the background, or a dropped connection, does
 * not leave search broken for the rest of the visit: the next interaction
 * retries.
 */
function ensureLoading(basePath: string): Promise<void> {
  loading ??= load(basePath).catch((error: unknown) => {
    loading = null;
    throw error;
  });
  return loading;
}

/** Runs task once the page has loaded and the browser reports idle time. */
function whenIdle(task: () => void): void {
  const schedule = (): void => {
    if (typeof window.requestIdleCallback === "function") {
      // The timeout bounds the wait on a page that never goes idle.
      window.requestIdleCallback(() => task(), { timeout: 5000 });
    } else {
      // A browser without requestIdleCallback waits a fixed delay instead.
      window.setTimeout(task, 2000);
    }
  };
  if (document.readyState === "complete") schedule();
  else window.addEventListener("load", schedule, { once: true });
}

/** Reports whether the reader's browser asks pages to reduce data use. */
function savesData(): boolean {
  const connection = (navigator as Navigator & { connection?: { saveData?: boolean } })
    .connection;
  return connection?.saveData === true;
}

/**
 * Downloads the index when the page is idle, so the reader's first search does
 * not wait on it. The download waits for the load event and idle time, so it
 * does not compete with the page's own resources, and the content-hashed files
 * let later pages reuse the cached copies. A browser that asks to save data
 * keeps the on-demand fetch.
 */
function prefetchWhenIdle(basePath: string): void {
  if (savesData()) return;
  whenIdle(() => {
    void ensureLoading(basePath).catch(() => {
      // The reader's first interaction retries; nothing to report here.
    });
  });
}

function ensureOverlay(): {
  overlay: HTMLElement;
  input: HTMLInputElement;
  results: HTMLElement;
} {
  const existing = document.querySelector<HTMLElement>("[data-search-overlay]");
  if (existing !== null) {
    return {
      overlay: existing,
      input: existing.querySelector("input") as HTMLInputElement,
      results: existing.querySelector("[data-search-results]") as HTMLElement,
    };
  }

  const overlay = document.createElement("div");
  overlay.setAttribute("data-search-overlay", "");
  overlay.setAttribute("role", "dialog");
  overlay.setAttribute("aria-modal", "true");
  overlay.setAttribute("aria-label", "Search the documentation");
  overlay.hidden = true;
  overlay.innerHTML = `
    <div class="search-panel">
      <input type="search" class="search-field" placeholder="Search artifacts, pages, CLI flags" aria-label="Search" autocomplete="off" />
      <ul class="search-results" data-search-results></ul>
    </div>
  `;
  document.body.append(overlay);

  const input = overlay.querySelector("input") as HTMLInputElement;
  const results = overlay.querySelector("[data-search-results]") as HTMLElement;

  overlay.addEventListener("click", (event) => {
    if (event.target === overlay) close(overlay);
  });

  return { overlay, input, results };
}

function close(overlay: HTMLElement): void {
  overlay.hidden = true;
  document.body.removeAttribute("data-search-open");
}

function open(overlay: HTMLElement, input: HTMLInputElement): void {
  overlay.hidden = false;
  document.body.setAttribute("data-search-open", "true");
  input.focus();
  input.select();
}

/** A search result: the stored fields plus the document ID, which is the route. */
type Hit = StoredFields & { id: string; score: number };

/**
 * The index keys each entry by its route as the site publishes it, without the
 * path prefix the site is served under, so every result href is joined with
 * the base path the page carries.
 */
function render(
  results: HTMLElement,
  basePath: string,
  hits: Hit[],
  lookup: (route: string) => StoredFields | undefined,
): void {
  if (hits.length === 0) {
    results.innerHTML = `<li class="search-empty">No matches.</li>`;
    return;
  }
  results.innerHTML = hits
    .slice(0, 12)
    .map((hit) => {
      const { label, context } = describeHit(hit, lookup);
      const href = escape(`${basePath}${hit.id}`);
      return `<li class="search-result"><a href="${href}"><span class="search-result-title">${escape(label)}</span><span class="search-result-context">${escape(context)}</span></a></li>`;
    })
    .join("");
}

function escape(value: string): string {
  return value.replace(/[&<>"]/g, (character) => {
    switch (character) {
      case "&":
        return "&amp;";
      case "<":
        return "&lt;";
      case ">":
        return "&gt;";
      default:
        return "&quot;";
    }
  });
}

/**
 * Wires the search field and the keyboard shortcut. Both open the same overlay,
 * which is the single entry point the design specifies.
 */
export function mountSearch(basePath: string): void {
  const fields = document.querySelectorAll<HTMLElement>("[data-search-input]");
  if (fields.length === 0) return;

  const { overlay, input, results } = ensureOverlay();

  const begin = (): void => {
    open(overlay, input);
    search();
  };

  // Runs the query once the index is present. Before that, it starts or joins
  // the load, so a query typed after a failed load retries it, and it reports
  // a failure in the results rather than leaving them blank.
  const search = (): void => {
    if (index !== null) {
      run();
      return;
    }
    ensureLoading(basePath).then(
      () => run(),
      () => {
        results.innerHTML = UNAVAILABLE;
      },
    );
  };

  const run = (): void => {
    if (index === null) return;
    const query = input.value.trim();
    if (query === "") {
      results.innerHTML = "";
      return;
    }
    render(
      results,
      basePath,
      index.search(query) as unknown as Hit[],
      (route) => index?.getStoredFields(route) as StoredFields | undefined,
    );
  };

  for (const field of fields) {
    field.addEventListener("click", begin);
    field.addEventListener("focus", begin);
  }

  input.addEventListener("input", search);

  // A result the router takes over never reloads the page, so the overlay is
  // closed here rather than by the navigation.
  document.addEventListener(NAVIGATE_EVENT, () => close(overlay));

  document.addEventListener("keydown", (event) => {
    if ((event.metaKey || event.ctrlKey) && event.key.toLowerCase() === "k") {
      event.preventDefault();
      begin();
      return;
    }
    if (event.key === "Escape" && !overlay.hidden) close(overlay);
  });

  prefetchWhenIdle(basePath);
}
