import { describe, expect, it } from "vitest";

import { Client, ClientVersionUnsupported, RegistryError, registryErrorFromEnvelope } from "./index";
import { errorFromResponse, renderFloorMessage } from "./errors.js";
import { isolateVerification } from "./test_support.js";

isolateVerification();

const refusal = {
  code: "registry.client_version_unsupported",
  message: "Your current version (0.7.0) is no longer supported. Please update podium.",
  details: { client: "sdk", version: "0.7.0", minimum: "0.8.0" },
  retryable: false,
  suggested_action: "Update the client to version 0.8.0 or later.",
};

describe("client version floor (§7.2.3)", () => {
  // spec: §7.2.3, §7.6 — a refused request rejects with
  // ClientVersionUnsupported, a RegistryError carrying the message, the
  // details, and the suggested action; its message is the notice alone.
  it("raises ClientVersionUnsupported for a refusal", async () => {
    const fetcher: typeof fetch = async () => new Response(JSON.stringify(refusal), { status: 400 });
    const c = new Client({ registry: "http://reg", fetcher });
    const err = await c.searchArtifacts("variance").then(
      () => undefined,
      (e: unknown) => e,
    );
    expect(err).toBeInstanceOf(ClientVersionUnsupported);
    expect(err).toBeInstanceOf(RegistryError);
    const e = err as ClientVersionUnsupported;
    expect(e.code).toBe("registry.client_version_unsupported");
    expect(e.message).toBe(refusal.message);
    expect(e.name).toBe("ClientVersionUnsupported");
    expect(e.details).toEqual(refusal.details);
    expect(e.suggestedAction).toBe(refusal.suggested_action);
    expect(e.retryable).toBe(false);
  });

  // spec: §7.2.3, §7.6, §4.6 (Layer-qualified reads) — a refused load that
  // names one layer's copy, and a refused batch load with a layer pin,
  // reject with ClientVersionUnsupported, and each request carried its layer.
  it("raises ClientVersionUnsupported from layer-qualified loads", async () => {
    const seen: string[] = [];
    const fetcher: typeof fetch = async (input, init) => {
      seen.push(`${String(input)} ${typeof init?.body === "string" ? init.body : ""}`);
      return new Response(JSON.stringify(refusal), { status: 400 });
    };
    const c = new Client({ registry: "http://reg", fetcher });
    const single = await c.loadArtifact("team/x", undefined, { layer: "team-finance" }).then(
      () => undefined,
      (e: unknown) => e,
    );
    expect(single).toBeInstanceOf(ClientVersionUnsupported);
    expect(seen.at(-1)).toContain("layer=team-finance");
    const batch = await c.loadArtifacts(["team/x"], { layerPins: { "team/x": "team-finance" } }).then(
      () => undefined,
      (e: unknown) => e,
    );
    expect(batch).toBeInstanceOf(ClientVersionUnsupported);
    expect(seen.at(-1)).toContain('"layer_pins":{"team/x":"team-finance"}');
  });

  // spec: §7.2.3, §7.6 — the event stream raises the same error: a refused
  // subscribe() rejects with ClientVersionUnsupported, and another refusal
  // of the stream keeps the envelope's code.
  it("raises ClientVersionUnsupported from subscribe()", async () => {
    const fetcher: typeof fetch = async () => new Response(JSON.stringify(refusal), { status: 400 });
    const c = new Client({ registry: "http://reg", fetcher });
    const err = await (async () => {
      for await (const _ of c.subscribe(["artifact.published"])) {
        return undefined;
      }
      return undefined;
    })().then(
      () => undefined,
      (e: unknown) => e,
    );
    expect(err).toBeInstanceOf(ClientVersionUnsupported);
    expect((err as Error).message).toBe(refusal.message);
    expect((err as ClientVersionUnsupported).details).toEqual(refusal.details);

    const expired: typeof fetch = async () =>
      new Response(JSON.stringify({ code: "auth.token_expired", message: "The authenticated token has expired." }), { status: 401 });
    const other = new Client({ registry: "http://reg", fetcher: expired });
    const otherErr = await (async () => {
      for await (const _ of other.subscribe(["artifact.published"])) return undefined;
      return undefined;
    })().then(
      () => undefined,
      (e: unknown) => e,
    );
    expect(otherErr).toBeInstanceOf(RegistryError);
    expect((otherErr as RegistryError).code).toBe("auth.token_expired");

    const bare: typeof fetch = async () => new Response("bad gateway", { status: 502 });
    const unparsed = await (async () => {
      for await (const _ of new Client({ registry: "http://reg", fetcher: bare }).subscribe(["artifact.published"])) return undefined;
      return undefined;
    })().then(
      () => undefined,
      (e: unknown) => e,
    );
    expect((unparsed as RegistryError).code).toBe("registry.unavailable");
    expect((unparsed as RegistryError).message).toContain("subscribe HTTP 502");
  });

  // spec: §7.2.3 — an error body is read up to 64 KiB, as the Go consumer
  // reads it: a longer body is no envelope, and a body that never ends does
  // not hold the call.
  it("caps the error body it reads", async () => {
    const padded = JSON.stringify({ ...refusal, padding: "x".repeat(70 * 1024) });
    const big = await errorFromResponse(new Response(padded, { status: 400 }), "registry.unavailable", "fallback");
    expect(big).not.toBeInstanceOf(ClientVersionUnsupported);
    expect(big.code).toBe("registry.unavailable");

    let pulled = 0;
    const endless = new ReadableStream<Uint8Array>({
      pull(controller) {
        pulled++;
        controller.enqueue(new Uint8Array(4096).fill(0x20));
      },
    });
    const err = await errorFromResponse(new Response(endless, { status: 400 }), "registry.unavailable", "fallback");
    expect(err.code).toBe("registry.unavailable");
    expect(pulled).toBeLessThan(40);

    const small = await errorFromResponse(new Response(JSON.stringify(refusal), { status: 400 }), "registry.unavailable", "fallback");
    expect(small).toBeInstanceOf(ClientVersionUnsupported);
  });

  // spec: §7.2.3 — the message is rendered whatever the registry sends:
  // control characters removed and invalid UTF-8 replaced.
  it("renders the message it receives", async () => {
    const body = new Uint8Array([
      ...new TextEncoder().encode('{"code":"registry.client_version_unsupported","message":"\\u001b[2JUpdate\\u009b31m '),
      0xff,
      ...new TextEncoder().encode(' podium.\\r\\n"}'),
    ]);
    const fetcher: typeof fetch = async () => new Response(body, { status: 400 });
    const c = new Client({ registry: "http://reg", fetcher });
    await expect(c.loadDomain("finance")).rejects.toThrow(/^\[2JUpdate31m \uFFFD podium\.$/);
  });

  // spec: §7.2.3 — an empty result becomes the code, a lone surrogate is
  // replaced, and the rendered message keeps 1024 code points.
  it("bounds the rendered message", () => {
    expect(renderFloorMessage("\u001b\u0000\u007f")).toBe("registry.client_version_unsupported");
    expect(renderFloorMessage(undefined)).toBe("registry.client_version_unsupported");
    expect(renderFloorMessage("a\ud800b")).toBe("a\uFFFDb");
    expect(Array.from(renderFloorMessage("é".repeat(2000)))).toHaveLength(1024);
    expect(renderFloorMessage("café «ok» {version}")).toBe("café «ok» {version}");
  });

  // spec: §6.10 — another code keeps mapping to the base error.
  it("maps only the floor code to ClientVersionUnsupported", () => {
    expect(registryErrorFromEnvelope({ code: "registry.invalid_argument", message: "x" })).not.toBeInstanceOf(
      ClientVersionUnsupported,
    );
    const bare = registryErrorFromEnvelope({ code: "registry.client_version_unsupported" });
    expect(bare).toBeInstanceOf(ClientVersionUnsupported);
    expect(bare.message).toBe("registry.client_version_unsupported");
    expect(bare.suggestedAction).toBe("");
  });
});
