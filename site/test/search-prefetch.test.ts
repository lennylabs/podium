// @vitest-environment jsdom
import MiniSearch from "minisearch";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import { searchIndexFiles } from "../src/build/assets";
import { splitSearchIndex } from "../src/build/search";
import { SEARCH_FIELDS, STORED_FIELDS, SEARCH_OPTIONS } from "../src/client/search-fields";
import { processTerm } from "../src/client/search-terms";

const OPTIONS = {
  fields: SEARCH_FIELDS,
  storeFields: STORED_FIELDS,
  processTerm,
  searchOptions: SEARCH_OPTIONS,
};

/** A single index over two pages in different sections. */
function singleIndex(): MiniSearch {
  const index = new MiniSearch(OPTIONS);
  index.add({ id: "/guide/install.html", page: "Install", title: "Install", text: "Install the podium binary." });
  index.add({ id: "/reference/cli.html", page: "CLI", title: "CLI", text: "Podium commands and podium flags." });
  return index;
}

/** The index published as the build publishes it: a manifest and a file per section. */
const FILES = searchIndexFiles(
  splitSearchIndex(singleIndex().toJSON(), (id) => (id.startsWith("/guide/") ? "guide" : "reference")),
);

const INDEX_URL = `/base/assets/${FILES.manifest.file}`;
const SECTION_PATHS = FILES.sections.map((file) => `/base/assets/${file.file}`);

/** Answers a request for one of the published files, and 404 for anything else. */
function serve(url: string): Response {
  const path = new URL(url, document.baseURI).pathname;
  if (path === INDEX_URL) return new Response(FILES.manifest.contents, { status: 200 });
  const section = FILES.sections.find((file) => path === `/base/assets/${file.file}`);
  if (section !== undefined) return new Response(section.contents, { status: 200 });
  return new Response("missing", { status: 404 });
}

/** The paths requested so far, in request order. */
function fetchedPaths(): string[] {
  return fetchMock.mock.calls.map(([url]) => new URL(String(url), document.baseURI).pathname);
}

/** How many loads have started: each load fetches the manifest once. */
function manifestFetches(): number {
  return fetchedPaths().filter((path) => path === INDEX_URL).length;
}

/** Loads a fresh copy of the module, so its index and loading state start empty. */
async function freshMountSearch(): Promise<(basePath: string) => void> {
  vi.resetModules();
  return (await import("../src/client/search")).mountSearch;
}

let idle: Array<() => void>;
let fetchMock: ReturnType<typeof vi.fn>;

beforeEach(() => {
  document.body.innerHTML = `<input data-search-input>`;
  document.body.dataset["searchIndex"] = INDEX_URL;
  idle = [];
  vi.stubGlobal("requestIdleCallback", (task: () => void) => {
    idle.push(task);
    return idle.length;
  });
  fetchMock = vi.fn(async (url: string) => serve(url));
  vi.stubGlobal("fetch", fetchMock);
});

afterEach(() => {
  vi.useRealTimers();
  vi.unstubAllGlobals();
  // Restores the prototype getter after a test that overrides the ready state.
  Reflect.deleteProperty(document, "readyState");
  Object.defineProperty(navigator, "connection", { value: undefined, configurable: true });
  document.body.innerHTML = "";
});

/** Opens the search overlay the way a reader's focus on the field does. */
function openSearch(): void {
  document.querySelector<HTMLInputElement>("[data-search-input]")?.dispatchEvent(new Event("focus"));
}

/** Types a query into the open overlay. */
function typeQuery(query: string): void {
  const input = document.querySelector<HTMLInputElement>("[data-search-overlay] input");
  expect(input).not.toBeNull();
  input!.value = query;
  input!.dispatchEvent(new Event("input"));
}

function resultsText(): string {
  return document.querySelector("[data-search-results]")?.textContent ?? "";
}

/** A response holding the manifest. */
function indexResponse(): Response {
  return serve(INDEX_URL);
}

/** A fetch that never answers and rejects only when its signal aborts. */
function hangingFetch(_url: string, init?: RequestInit): Promise<Response> {
  return new Promise<Response>((_resolve, reject) => {
    init?.signal?.addEventListener("abort", () =>
      reject(new DOMException("The operation was aborted.", "AbortError")),
    );
  });
}

/** Runs every queued idle task and lets the loads they start settle. */
async function runIdle(): Promise<void> {
  for (const task of idle.splice(0)) task();
  await vi.waitFor(() => expect(fetchMock).toHaveBeenCalled());
  await new Promise((resolve) => setTimeout(resolve, 0));
}

describe("search index prefetch", () => {
  it("downloads the index once the page is idle, before any interaction", async () => {
    const mountSearch = await freshMountSearch();
    mountSearch("/base");
    expect(fetchMock).not.toHaveBeenCalled();
    expect(idle).toHaveLength(1);
    await runIdle();
    expect(manifestFetches()).toBe(1);
    expect(fetchMock.mock.calls[0]?.[0]).toBe(INDEX_URL);
    // The manifest names the section files relative to itself, so they are
    // requested under the same path prefix.
    await vi.waitFor(() => expect(fetchedPaths()).toEqual([INDEX_URL, ...SECTION_PATHS]));
  });

  it("requests every section file at once after the manifest", async () => {
    const pending: Array<() => void> = [];
    fetchMock.mockImplementation(async (url: string) => {
      if (url === INDEX_URL) return serve(url);
      return new Promise<Response>((resolve) => pending.push(() => resolve(serve(url))));
    });
    const mountSearch = await freshMountSearch();
    mountSearch("/base");
    openSearch();
    typeQuery("podium");

    // Both section requests are in flight before either answers.
    await vi.waitFor(() => expect(pending).toHaveLength(SECTION_PATHS.length));
    expect(resultsText()).toBe("");

    for (const release of pending) release();
    await vi.waitFor(() => expect(resultsText()).toContain("CLI"));
  });

  it("ranks results from different sections against each other as the single index does", async () => {
    const mountSearch = await freshMountSearch();
    mountSearch("/base");
    openSearch();
    typeQuery("podium");

    const expected = singleIndex()
      .search("podium")
      .map((hit) => hit["title"] as string);
    expect(expected).toEqual(["CLI", "Install"]);
    await vi.waitFor(() => {
      const titles = [...document.querySelectorAll(".search-result-title")].map(
        (node) => node.textContent,
      );
      expect(titles).toEqual(expected);
    });
  });

  it("fails the load when one section file fails, and retries every file on the next query", async () => {
    const failing = `/base/assets/${FILES.sections[1]!.file}`;
    let failures = 1;
    fetchMock.mockImplementation(async (url: string) => {
      if (new URL(url, document.baseURI).pathname === failing && failures-- > 0) {
        return new Response("unavailable", { status: 503 });
      }
      return serve(url);
    });
    const mountSearch = await freshMountSearch();
    mountSearch("/base");
    openSearch();
    await vi.waitFor(() => expect(resultsText()).toContain("Search could not load"));

    typeQuery("install");
    await vi.waitFor(() => expect(resultsText()).toContain("Install"));
    expect(manifestFetches()).toBe(2);
    expect(fetchedPaths().filter((path) => path === failing)).toHaveLength(2);
  });

  it("does not download the index again when the reader then opens search", async () => {
    const mountSearch = await freshMountSearch();
    mountSearch("/base");
    await runIdle();
    document.querySelector<HTMLInputElement>("[data-search-input]")?.dispatchEvent(new Event("focus"));
    const input = document.querySelector<HTMLInputElement>("[data-search-overlay] input");
    expect(input).not.toBeNull();
    input!.value = "install";
    input!.dispatchEvent(new Event("input"));
    await vi.waitFor(() =>
      expect(document.querySelector("[data-search-results]")?.textContent).toContain("Install"),
    );
    expect(manifestFetches()).toBe(1);
    expect(fetchMock).toHaveBeenCalledTimes(1 + SECTION_PATHS.length);
  });

  it("retries on the next interaction after a failed prefetch", async () => {
    fetchMock.mockImplementationOnce(async () => new Response("missing", { status: 404 }));
    const mountSearch = await freshMountSearch();
    mountSearch("/base");
    await runIdle();
    expect(manifestFetches()).toBe(1);
    document.querySelector<HTMLInputElement>("[data-search-input]")?.dispatchEvent(new Event("focus"));
    await vi.waitFor(() => expect(manifestFetches()).toBe(2));
  });

  it("shares the in-flight prefetch when the reader opens search before it finishes", async () => {
    let release: () => void = () => undefined;
    fetchMock.mockImplementationOnce(
      () =>
        new Promise<Response>((resolve) => {
          release = () => resolve(indexResponse());
        }),
    );
    const mountSearch = await freshMountSearch();
    mountSearch("/base");
    for (const task of idle.splice(0)) task();
    expect(manifestFetches()).toBe(1);

    openSearch();
    typeQuery("install");
    expect(manifestFetches()).toBe(1);

    release();
    await vi.waitFor(() => expect(resultsText()).toContain("Install"));
    expect(manifestFetches()).toBe(1);
  });

  it("waits for the load event when the page is still loading", async () => {
    Object.defineProperty(document, "readyState", { value: "loading", configurable: true });
    const mountSearch = await freshMountSearch();
    mountSearch("/base");
    expect(idle).toHaveLength(0);

    Reflect.deleteProperty(document, "readyState");
    window.dispatchEvent(new Event("load"));
    expect(idle).toHaveLength(1);
    // The listener is registered once, so a second load event schedules nothing.
    window.dispatchEvent(new Event("load"));
    expect(idle).toHaveLength(1);

    await runIdle();
    expect(manifestFetches()).toBe(1);
  });

  it("shows a message after a failed load and retries when the reader types", async () => {
    fetchMock
      .mockImplementationOnce(async () => new Response("missing", { status: 404 }))
      .mockImplementationOnce(async () => new Response("missing", { status: 503 }));
    const mountSearch = await freshMountSearch();
    mountSearch("/base");
    await runIdle();
    expect(manifestFetches()).toBe(1);

    openSearch();
    await vi.waitFor(() => expect(resultsText()).toContain("Search could not load"));
    expect(manifestFetches()).toBe(2);

    typeQuery("install");
    await vi.waitFor(() => expect(resultsText()).toContain("Install"));
    expect(manifestFetches()).toBe(3);
    expect(resultsText()).not.toContain("Search could not load");
  });

  it("abandons a hung index request after its timeout and retries on the next query", async () => {
    fetchMock.mockImplementationOnce(hangingFetch);
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
    const mountSearch = await freshMountSearch();
    mountSearch("/base");
    openSearch();
    expect(manifestFetches()).toBe(1);
    const signal = (fetchMock.mock.calls[0]?.[1] as RequestInit | undefined)?.signal;
    expect(signal).toBeDefined();

    await vi.advanceTimersByTimeAsync(14_999);
    expect(signal?.aborted).toBe(false);
    await vi.advanceTimersByTimeAsync(1);
    expect(signal?.aborted).toBe(true);

    vi.useRealTimers();
    await vi.waitFor(() => expect(resultsText()).toContain("Search could not load"));

    typeQuery("install");
    await vi.waitFor(() => expect(resultsText()).toContain("Install"));
    expect(manifestFetches()).toBe(2);
  });

  it("keeps the on-demand fetch when the browser asks to save data", async () => {
    Object.defineProperty(navigator, "connection", { value: { saveData: true }, configurable: true });
    const mountSearch = await freshMountSearch();
    mountSearch("/base");
    expect(idle).toHaveLength(0);
    expect(fetchMock).not.toHaveBeenCalled();
    document.querySelector<HTMLInputElement>("[data-search-input]")?.dispatchEvent(new Event("focus"));
    await vi.waitFor(() => expect(manifestFetches()).toBe(1));
  });

  it("waits a fixed delay when the browser has no requestIdleCallback", async () => {
    vi.stubGlobal("requestIdleCallback", undefined);
    // Only the timer functions are faked. The default set also installs a fake
    // requestIdleCallback, which would put the idle path back in place and
    // leave the fallback untested.
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
    try {
      const mountSearch = await freshMountSearch();
      mountSearch("/base");
      expect(fetchMock).not.toHaveBeenCalled();
      vi.advanceTimersByTime(1999);
      expect(fetchMock).not.toHaveBeenCalled();
      vi.advanceTimersByTime(1);
      expect(manifestFetches()).toBe(1);
    } finally {
      vi.useRealTimers();
    }
  });
});
