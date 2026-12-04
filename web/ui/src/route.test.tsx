// The hash-routing case set. The address bar is the only record of where the
// reader is, so a hash the router cannot read must not leave the address
// saying one thing while the page draws another: the reader copies the link,
// bookmarks it, or steps back, and each of those carries the broken route on.
//
// Spec: §13.10

import { act, cleanup, render, screen } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";

import {
  artifactHref,
  domainHref,
  layersHref,
  parseRoute,
  routeKey,
  routeTitle,
  replaceRoute,
  routeAnnouncement,
  isolatedLayer,
  searchHref,
  usageHref,
  useRoute,
  useTopOfNewRoute,
} from "./route";

afterEach(() => {
  cleanup();
  window.location.hash = "";
});

/** Probe renders the key of the route `useRoute` reports, which is what a case
 * reads to learn which surface the shell would draw. */
function Probe(): React.ReactElement {
  return <div data-testid="route">{routeKey(useRoute())}</div>;
}

function drawnRoute(): string {
  return screen.getByTestId("route").textContent ?? "";
}

describe("parseRoute", () => {
  it("reads the registry root from the catalog address", () => {
    expect(parseRoute("#/")).toEqual({ name: "domain", path: "", subtree: false });
    expect(parseRoute("")).toEqual({ name: "domain", path: "", subtree: false });
  });

  // Spec: §13.10 (Domain browser) — the address carries the table's choice,
  // and an address without it reads "This domain".
  it("carries the domain table's Including subdomains choice in the address", () => {
    expect(domainHref("finance/ap", true)).toBe("#/domain/finance%2Fap?subdomains");
    expect(parseRoute(domainHref("finance/ap", true))).toEqual({ name: "domain", path: "finance/ap", subtree: true });
    expect(parseRoute(domainHref("", true))).toEqual({ name: "domain", path: "", subtree: true });
    expect(domainHref("", false)).toBe("#/");
    expect(parseRoute("#/domain/finance%2Fap")).toEqual({ name: "domain", path: "finance/ap", subtree: false });
    // A path whose own text ends in the mark's words arrives encoded, so it
    // does not read as the choice.
    expect(parseRoute(domainHref("x?subdomains"))).toEqual({ name: "domain", path: "x?subdomains", subtree: false });
    expect(routeKey(parseRoute(domainHref("finance", true))!)).toBe(routeKey(parseRoute(domainHref("finance"))!));
  });

  it("reads each addressable surface", () => {
    expect(parseRoute(domainHref("finance/ap"))).toEqual({
      name: "domain",
      path: "finance/ap",
      subtree: false,
    });
    expect(parseRoute(artifactHref("finance/ap/pay"))).toEqual({
      name: "artifact",
      id: "finance/ap/pay",
      version: "",
      layer: "",
      tab: "",
    });
    expect(parseRoute(searchHref("deploy"))).toEqual({
      name: "search",
      query: "deploy",
      verified: false,
    });
    expect(parseRoute(layersHref)).toEqual({ name: "layers", deleted: false });
  });

  // Reading an older version is a move between two drawn states of the same
  // artifact, so the version it pins is part of the address. A version held
  // outside the route cannot be linked or bookmarked, a reload drops back to
  // the latest version, and a back step leaves the artifact altogether.
  //
  // Spec: §13.10
  it("carries the version an artifact is pinned to in its address", () => {
    expect(artifactHref("finance/ap/pay", { version: "0.1.0" })).toBe(
      "#/artifact/finance%2Fap%2Fpay@0.1.0",
    );
    expect(parseRoute(artifactHref("finance/ap/pay", { version: "0.1.0" }))).toEqual({
      name: "artifact",
      id: "finance/ap/pay",
      version: "0.1.0",
      layer: "",
      tab: "",
    });
    // The two reads are separate addresses, so a history stack holds both.
    expect(artifactHref("finance/ap/pay", { version: "0.1.0" })).not.toBe(
      artifactHref("finance/ap/pay"),
    );
    // The identifier is percent-encoded, so a separator inside it is not read
    // as a pin.
    expect(parseRoute(artifactHref("finance/ap/pay@odd"))).toEqual({
      name: "artifact",
      id: "finance/ap/pay@odd",
      version: "",
      layer: "",
      tab: "",
    });
  });

  // Spec: §13.10 (Artifact viewer). The address names the open tab together
  // with the version, so a link can open the Attestations tab of a pinned
  // version or of the latest one.
  it("carries the open tab of an artifact in its address, beside the version", () => {
    expect(artifactHref("finance/ap/pay", { tab: "attestations" })).toBe(
      "#/artifact/finance%2Fap%2Fpay?tab=attestations",
    );
    expect(artifactHref("finance/ap/pay", { version: "0.1.0", tab: "attestations" })).toBe(
      "#/artifact/finance%2Fap%2Fpay@0.1.0?tab=attestations",
    );
    expect(parseRoute(artifactHref("finance/ap/pay", { version: "0.1.0", tab: "attestations" }))).toEqual({
      name: "artifact",
      id: "finance/ap/pay",
      version: "0.1.0",
      layer: "",
      tab: "attestations",
    });
    expect(parseRoute(artifactHref("finance/ap/pay", { tab: "frontmatter" }))).toEqual({
      name: "artifact",
      id: "finance/ap/pay",
      version: "",
      layer: "",
      tab: "frontmatter",
    });
    // The Rendered tab is the one the viewer opens on, so its address names
    // no tab.
    expect(artifactHref("finance/ap/pay")).toBe("#/artifact/finance%2Fap%2Fpay");
    // An identifier and a version are encoded, so a tab mark inside either
    // is not read as a tab.
    expect(parseRoute(artifactHref("finance/ap/pay?tab=attestations", { version: "1?tab=x" }))).toEqual({
      name: "artifact",
      id: "finance/ap/pay?tab=attestations",
      version: "1?tab=x",
      layer: "",
      tab: "",
    });
    // A tab the viewer does not have reads as the Rendered tab.
    expect(parseRoute("#/artifact/finance%2Fap%2Fpay?tab=nonsense")).toEqual({
      name: "artifact",
      id: "finance/ap/pay",
      version: "",
      layer: "",
      tab: "",
    });
  });

  it("answers null for a hash that names no surface", () => {
    expect(parseRoute("#/totally-unknown-route")).toBeNull();
    expect(parseRoute("#/layer")).toBeNull();
    expect(parseRoute("#//finance")).toBeNull();
  });
});

describe("useRoute", () => {
  it("corrects an unrecognized hash the reader arrives on", () => {
    window.location.hash = "#/totally-unknown-route";
    render(<Probe />);
    expect(drawnRoute()).toBe("domain/");
    expect(window.location.hash).toBe(domainHref(""));
  });

  it("corrects an unrecognized hash the reader navigates to", () => {
    window.location.hash = artifactHref("finance/ap/pay");
    render(<Probe />);
    expect(drawnRoute()).toBe("artifact/finance/ap/pay");

    act(() => {
      window.location.hash = "#/nope";
      window.dispatchEvent(new HashChangeEvent("hashchange"));
    });
    expect(drawnRoute()).toBe("domain/");
    expect(window.location.hash).toBe(domainHref(""));
  });

  it("leaves a recognized hash alone", () => {
    window.location.hash = searchHref("deploy");
    render(<Probe />);
    expect(drawnRoute()).toBe("search/deploy");
    expect(window.location.hash).toBe(searchHref("deploy"));
  });
});

/** Reader draws the route the way `Probe` does and installs the scroll reset
 * beside it, which is how the shell holds the two. */
function Reader(): React.ReactElement {
  useTopOfNewRoute();
  return <Probe />;
}

/** navigate is a link followed: the browser pushes an entry the shell has
 * never been on and fires the hash change. */
function navigate(href: string): void {
  act(() => {
    window.history.pushState(null, "", href);
    window.dispatchEvent(new HashChangeEvent("hashchange"));
  });
}

/** stepBack is a history step: the entry the window lands on is one the shell
 * has already drawn a surface on, so it still carries its state. */
function stepBack(href: string, state: unknown): void {
  act(() => {
    window.history.replaceState(state, "", href);
    window.dispatchEvent(new HashChangeEvent("hashchange"));
  });
}

// A surface entered from a link is drawn into the document the reader was
// already scrolled inside, so an artifact opened from the relations rail
// would otherwise arrive with its title, breadcrumb, and property table above
// the viewport. Chrome fires `popstate` for a fragment push as well as for a
// history traversal, so the two are told apart by the mark the shell leaves
// on an entry it has been on.
//
// Spec: §13.10
describe("useTopOfNewRoute", () => {
  /** watchScroll replaces `window.scrollTo`, which jsdom does not implement,
   * with a recorder the cases read. */
  function watchScroll(): ReturnType<typeof vi.fn> {
    const scrollTo = vi.fn();
    Object.defineProperty(window, "scrollTo", {
      configurable: true,
      writable: true,
      value: scrollTo,
    });
    return scrollTo;
  }

  it("puts the reader at the top of a surface reached by a link", () => {
    window.location.hash = artifactHref("finance/ap/pay-invoice");
    const scrollTo = watchScroll();
    render(<Reader />);

    navigate(artifactHref("finance/ap/pay-invoice-eu"));
    expect(drawnRoute()).toBe("artifact/finance/ap/pay-invoice-eu");
    expect(scrollTo).toHaveBeenCalledWith(0, 0);
  });

  // The browser restores the offset a history entry was left at, and moving
  // the reader to the top of a page they stepped back to loses the place they
  // came from.
  it("leaves a history step where the browser puts it", () => {
    window.location.hash = artifactHref("finance/ap/pay-invoice");
    const scrollTo = watchScroll();
    render(<Reader />);
    const entered = window.history.state;

    navigate(artifactHref("finance/ap/pay-invoice-eu"));
    scrollTo.mockClear();

    stepBack(artifactHref("finance/ap/pay-invoice"), entered);
    expect(drawnRoute()).toBe("artifact/finance/ap/pay-invoice");
    expect(scrollTo).not.toHaveBeenCalled();
  });

  // A link followed after a history step is a new entry again, so the step
  // must not leave the reset switched off behind it.
  it("puts the reader at the top of a link followed after a history step", () => {
    window.location.hash = artifactHref("finance/ap/pay-invoice");
    const scrollTo = watchScroll();
    render(<Reader />);
    const entered = window.history.state;

    navigate(artifactHref("finance/ap/pay-invoice-eu"));
    stepBack(artifactHref("finance/ap/pay-invoice"), entered);
    scrollTo.mockClear();

    navigate(searchHref("deploy"));
    expect(scrollTo).toHaveBeenCalledTimes(1);
    expect(scrollTo).toHaveBeenCalledWith(0, 0);
  });

  // The search surface rewrites its own entry as the reader types, and an
  // entry that lost its mark would read as one the shell has never been on.
  it("keeps the entry's mark across a route the surface rewrote", () => {
    window.location.hash = searchHref("dep");
    const scrollTo = watchScroll();
    render(<Reader />);

    act(() => {
      replaceRoute(searchHref("deploy"));
    });
    // What the entry holds after the rewrite is what a step back to it
    // restores.
    stepBack(searchHref("deploy"), window.history.state);
    expect(scrollTo).not.toHaveBeenCalled();
  });
});

// The shell draws every surface into one document, so the document title is
// the only place the tab, the history entry, and a bookmark learn which
// surface the reader is on.
//
// Spec: §13.10
describe("routeTitle", () => {
  it("names each surface the way the surface heads its own page", () => {
    expect(routeTitle({ name: "domain", path: "", subtree: false })).toBe("All domains");
    expect(routeTitle({ name: "domain", path: "platform/ci", subtree: false })).toBe("ci");
    expect(routeTitle({ name: "search", query: "deploy", verified: false })).toBe("Search");
    expect(
      routeTitle({ name: "artifact", id: "platform/ci/deploy", version: "", layer: "", tab: "" }),
    ).toBe("deploy");
    expect(routeTitle({ name: "layers", deleted: false })).toBe("Layers");
    expect(routeTitle({ name: "layers", deleted: true })).toBe(
      "Recently unregistered",
    );
  });

  // An identifier with no last segment left the title at the separator alone,
  // so the tab read "· Podium" and named neither the surface nor what was
  // asked for.
  it("names a route whose identifier has no last segment", () => {
    expect(routeTitle({ name: "artifact", id: "eng/deploy/", version: "", layer: "", tab: "" })).toBe("eng/deploy/");
    expect(routeTitle({ name: "artifact", id: "", version: "", layer: "", tab: "" })).toBe("Artifact");
    expect(routeTitle({ name: "domain", path: "eng/deploy/", subtree: false })).toBe("eng/deploy/");
  });

  // The name comes from the route rather than from the read the surface
  // issues, so a pinned version does not retitle the artifact it pins.
  it("titles a pinned artifact by its name", () => {
    expect(
      routeTitle({ name: "artifact", id: "platform/ci/deploy", version: "2", layer: "", tab: "" }),
    ).toBe("deploy");
  });
});

// The artifact address names a layer's copy with the §4.2 qualifier and the
// layer's layer-ref, which is the layer ID as it is under the §4.6 rule. Each literal `@` opens a part, so the parser
// splits at every one, and a malformed address opens the catalog rather than
// a page that reads something the address does not say.
//
// Spec: §13.10, §4.2 (Layer-qualified references)
describe("the layer-qualified artifact address", () => {
  const id = "finance/ap/pay-invoice";

  it.each([
    ["finance%2Fap%2Fpay-invoice", { version: "", layer: "" }],
    ["finance%2Fap%2Fpay-invoice@1.2.0", { version: "1.2.0", layer: "" }],
    ["finance%2Fap%2Fpay-invoice@layer:team-finance", { version: "", layer: "team-finance" }],
    ["finance%2Fap%2Fpay-invoice@layer:team-finance@1.2.0", { version: "1.2.0", layer: "team-finance" }],
    ["finance%2Fap%2Fpay-invoice@layer:acme.legal@1.x", { version: "1.x", layer: "acme.legal" }],
    ["finance%2Fap%2Fpay-invoice@layer:team_finance@sha256%3A9f", { version: "sha256:9f", layer: "team_finance" }],
    // The qualifier is lowercase only, so `Layer:` opens a version part.
    ["finance%2Fap%2Fpay-invoice@Layer:x", { version: "Layer:x", layer: "" }],
  ])("reads #/artifact/%s", (tail, want) => {
    expect(parseRoute(`#/artifact/${tail}`)).toEqual({ name: "artifact", id, tab: "", ...want });
  });

  it("writes the address the spec's example names", () => {
    expect(artifactHref(id, { version: "1.2.0", layer: "team-finance" })).toBe(
      "#/artifact/finance%2Fap%2Fpay-invoice@layer:team-finance@1.2.0",
    );
    expect(artifactHref(id, { layer: "team-finance" })).toBe("#/artifact/finance%2Fap%2Fpay-invoice@layer:team-finance");
    expect(artifactHref(id, { version: "1.2.0" })).toBe("#/artifact/finance%2Fap%2Fpay-invoice@1.2.0");
  });

  // A layer ID is its own layer-ref. An ID the rule refuses is escaped, so
  // the address carries none of its characters raw and opens no layer.
  it("writes the layer ID as it is and escapes an ID the rule refuses", () => {
    expect(artifactHref(id, { layer: "acme.legal_2" })).toBe("#/artifact/finance%2Fap%2Fpay-invoice@layer:acme.legal_2");
    const refused = artifactHref(id, { layer: "it's (new)*!" });
    expect(refused).toBe("#/artifact/finance%2Fap%2Fpay-invoice@layer:it%27s%20%28new%29%2A%21");
    expect(parseRoute(refused)).toBeNull();
  });

  // Spec: §13.10 (Artifact viewer). The page address names the open tab
  // beside the version pin, and an address that names a layer's copy keeps
  // its layer part before both, so a link can open the Attestations tab of a
  // named layer's copy, pinned or latest.
  it("composes the layer part with the version and the open tab", () => {
    expect(artifactHref(id, { layer: "team-finance", tab: "attestations" })).toBe(
      "#/artifact/finance%2Fap%2Fpay-invoice@layer:team-finance?tab=attestations",
    );
    expect(artifactHref(id, { version: "1.2.0", layer: "team-finance", tab: "attestations" })).toBe(
      "#/artifact/finance%2Fap%2Fpay-invoice@layer:team-finance@1.2.0?tab=attestations",
    );
    expect(parseRoute("#/artifact/finance%2Fap%2Fpay-invoice@layer:team-finance@1.2.0?tab=attestations")).toEqual({
      name: "artifact",
      id,
      version: "1.2.0",
      layer: "team-finance",
      tab: "attestations",
    });
    expect(parseRoute("#/artifact/finance%2Fap%2Fpay-invoice@layer:team-finance?tab=source")).toEqual({
      name: "artifact",
      id,
      version: "",
      layer: "team-finance",
      tab: "source",
    });
    // A layer ID cannot hold `?` or `=`, and the encoder escapes them in an
    // ID the rule refuses, so such a value opens no layer and no tab.
    expect(parseRoute(artifactHref(id, { layer: "a?tab=attestations", tab: "frontmatter" }))).toBeNull();
    // The open tab is not part of the surface key, so a tab move under a
    // named layer does not enter another surface.
    expect(routeKey(parseRoute(artifactHref(id, { layer: "team-finance", tab: "attestations" }))!)).toBe(
      routeKey(parseRoute(artifactHref(id, { layer: "team-finance" }))!),
    );
  });

  it.each([
    ["a layer part after the version part", "x@1.0.0@layer:a?tab=attestations"],
    ["two layer parts", "x@layer:a@layer:b?tab=attestations"],
    ["an empty layer part", "x@layer:?tab=attestations"],
  ])("answers null for %s even with a tab named", (_, tail) => {
    expect(parseRoute(`#/artifact/${tail}`)).toBeNull();
  });

  it.each([
    ["a@b:c/d e!'()*", "team-finance", "1.0.0@x:y"],
    ["platform/ci/deploy", "acme.legal", ""],
    ["finance/ap/pay-invoice", "team_finance.v2", "sha256:9f"],
    ["x", "0", "^1.2"],
    ["x", "", "1.0.0"],
  ])("round-trips the ID %j in the layer %j at the version %j", (rawID, layer, version) => {
    expect(parseRoute(artifactHref(rawID, { version, layer }))).toEqual({
      name: "artifact",
      id: rawID,
      version,
      layer,
      tab: "",
    });
  });

  it.each([
    ["two layer parts", "x@layer:a@layer:b"],
    ["two version parts", "x@1.0.0@2.0.0"],
    ["a layer part after the version part", "x@1.0.0@layer:a"],
    ["an empty version part", "x@"],
    ["an empty version part before the layer", "x@@layer:a"],
    ["an empty version part after the layer", "x@layer:a@"],
    ["an empty layer part", "x@layer:"],
    ["a layer with a lowercase escape", "x@layer:acme%2flegal"],
    ["a percent-encoded layer", "x@layer:team%20finance"],
    ["a layer with an uppercase letter", "x@layer:Team-Finance"],
    ["a layer with a tilde", "x@layer:a~b"],
    ["the reserved layer ID", "x@layer:overlay"],
    ["a layer that escapes an unreserved byte", "x@layer:team%2Dfinance"],
    ["a layer with a truncated escape", "x@layer:team%2"],
    ["a layer with a reserved byte unescaped", "x@layer:it's"],
    ["a layer with a space unescaped", "x@layer:a b"],
    ["a layer whose bytes are not UTF-8", "x@layer:%FF"],
    ["an ID that does not decode", "%E0%A4%A@1.0.0"],
    ["an ID that is not UTF-8", "%FF"],
    ["a version that does not decode", "x@layer:a@%E0%A4%A"],
  ])("answers null for %s", (_, tail) => {
    expect(parseRoute(`#/artifact/${tail}`)).toBeNull();
  });

  // A percent sequence that does not decode threw out of the parser before,
  // which took the shell down with it on any route.
  it("answers null for any route whose tail does not decode", () => {
    expect(parseRoute("#/domain/%E0%A4%A")).toBeNull();
    expect(parseRoute("#/search/%")).toBeNull();
    expect(parseRoute("#/usage/%FF")).toBeNull();
  });

  // Spec: §13.10 (Usage), §4.2 — the usage address carries the copy whose
  // figures the artifact viewer's rail states, as the artifact address writes
  // a layer, so its "Open in Usage" link opens the list on that copy.
  it("reads and writes the copy of a usage address", () => {
    const id = "finance/ap/pay-invoice";
    expect(usageHref(id, "org-defaults")).toBe("#/usage/finance%2Fap%2Fpay-invoice@layer:org-defaults");
    expect(usageHref(id, "acme.legal")).toBe("#/usage/finance%2Fap%2Fpay-invoice@layer:acme.legal");
    expect(usageHref(id)).toBe("#/usage/finance%2Fap%2Fpay-invoice");
    expect(usageHref("", "org-defaults")).toBe("#/usage");
    expect(parseRoute(usageHref(id, "acme.legal"))).toEqual({ name: "usage", query: id, copy: "acme.legal" });
    expect(parseRoute(usageHref(id, "a b"))).toEqual({ name: "usage", query: id, copy: "" });
    expect(parseRoute(usageHref("x@y", "l"))).toEqual({ name: "usage", query: "x@y", copy: "l" });
    expect(parseRoute(usageHref(id))).toEqual({ name: "usage", query: id, copy: "" });
    // A layer part that is no canonical layer-ref names no copy.
    expect(parseRoute(`#/usage/x@layer:a b`)).toEqual({ name: "usage", query: "x", copy: "" });
    expect(parseRoute(`#/usage/x@1.0.0`)).toEqual({ name: "usage", query: "x", copy: "" });
    const copy = parseRoute(usageHref(id, "org-defaults"));
    const bare = parseRoute(usageHref(id));
    if (copy === null || bare === null) {
      throw new Error("unparsed");
    }
    expect(routeKey(copy)).not.toBe(routeKey(bare));
    expect(routeTitle(copy)).toBe("Usage");
    expect(routeAnnouncement(copy)).toBe(`Usage for ${id} in layer \u2068org-defaults\u2069`);
  });

  it("corrects a malformed address to the catalog", () => {
    window.location.hash = "#/artifact/x@1.0.0@layer:a";
    render(<Probe />);
    expect(drawnRoute()).toBe("domain/");
    expect(window.location.hash).toBe(domainHref(""));

    act(() => {
      window.location.hash = "#/artifact/x@layer:a%2d";
      window.dispatchEvent(new HashChangeEvent("hashchange"));
    });
    expect(drawnRoute()).toBe("domain/");
    expect(window.location.hash).toBe(domainHref(""));
  });

  it("keys, titles, and announces the copy of a named layer apart from the served one", () => {
    const bare = { name: "artifact" as const, id, version: "", layer: "", tab: "" as const };
    const copy = { ...bare, layer: "team-finance" };
    const pinned = { ...copy, version: "1.2.0" };
    expect(routeKey(bare)).toBe("artifact/finance/ap/pay-invoice");
    expect(routeKey(copy)).toBe("artifact/finance/ap/pay-invoice@layer:team-finance");
    expect(routeKey(pinned)).toBe("artifact/finance/ap/pay-invoice@layer:team-finance@1.2.0");
    expect(routeKey({ ...bare, layer: "a b" })).toBe("artifact/finance/ap/pay-invoice@layer:a%20b");
    expect(
      new Set([routeKey(bare), routeKey(copy), routeKey(pinned), routeKey({ ...bare, version: "1.2.0" })]).size,
    ).toBe(4);

    expect(routeTitle(bare)).toBe("pay-invoice");
    expect(routeTitle(copy)).toBe("pay-invoice in team-finance");
    expect(routeTitle({ ...copy, id: "" })).toBe("Artifact in team-finance");

    expect(routeAnnouncement(bare)).toBe("Artifact finance/ap/pay-invoice");
    expect(routeAnnouncement(copy)).toBe("Artifact finance/ap/pay-invoice in layer ⁨team-finance⁩");
    expect(routeAnnouncement(pinned)).toBe(
      "Artifact finance/ap/pay-invoice in layer ⁨team-finance⁩ at 1.2.0",
    );
  });

  // The layer comes from whoever wrote the link, so the title and the live
  // region state it escaped and bounded: a right-to-left override in it cannot
  // reorder the words around it, and a kilobyte of name cannot fill the tab
  // strip. The live region holds it in an isolate as well. The title carries
  // no isolate characters, which a window title or a bookmark can draw as
  // boxes.
  it("escapes and bounds the layer it titles and announces, and isolates it in the announcement", () => {
    const hostile = { name: "artifact" as const, id, version: "", layer: "‮evil‬", tab: "" as const };
    expect(routeTitle(hostile)).toBe("pay-invoice in \\u202eevil\\u202c");
    expect(routeTitle(hostile)).not.toMatch(/[\u2068\u2069]/);
    expect(routeTitle({ ...hostile, layer: "x".repeat(500) })).toBe(`pay-invoice in ${"x".repeat(48)}…${"x".repeat(47)}`);
    expect(routeAnnouncement(hostile)).toContain("⁨\\u202eevil\\u202c⁩");
    expect(isolatedLayer("x".repeat(500))).toBe(`⁨${"x".repeat(48)}…${"x".repeat(47)}⁩`);
  });
});
