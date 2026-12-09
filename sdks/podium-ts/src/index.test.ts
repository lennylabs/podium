// Spec coverage: §7.6 SDK surface — TypeScript client mirrors the
// Python client and the registry HTTP API.

import { mkdir, mkdtemp, readdir, readFile, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";

import { describe, expect, it, vi } from "vitest";

import {
  BatchResult,
  Client,
  clientHeader,
  LoadedArtifact,
  MaterializeError,
  type MaterializeOptions,
  RegistryError,
} from "./index.js";
import { isSynthesizedSkillDocument, synthesizedSkillDocument } from "./skill_document.js";
import { isolateVerification, served, signEnvelope, VECTOR_KEY, VECTOR_PUBLIC_KEY } from "./test_support.js";

isolateVerification();

// replyWith answers every request with body as JSON.
const replyWith =
  (body: unknown): typeof fetch =>
  async () =>
    new Response(JSON.stringify(body), { status: 200 });

const enc = (s: string): Uint8Array => new TextEncoder().encode(s);

// recordClients wraps a fetcher so each request's X-Podium-Client header, or
// null when it is absent, is appended to clients.
const recordClients =
  (inner: typeof fetch, clients: (string | null)[]): typeof fetch =>
  async (input, init) => {
    clients.push(new Headers(init?.headers).get("X-Podium-Client"));
    return inner(input, init);
  };

// expectSdkClient asserts that an X-Podium-Client value names podium-ts and
// the release in its package.json.
const expectSdkClient = async (value: string | null | undefined): Promise<void> => {
  const pkg = JSON.parse(await readFile(new URL("../package.json", import.meta.url), "utf8")) as {
    version: string;
  };
  expect(value).toBeTruthy();
  const members = new URLSearchParams(value ?? "");
  expect([...members.keys()].sort()).toEqual(["name", "version"]);
  expect(members.get("name")).toBe("sdk");
  expect(members.get("version")).toBe(pkg.version);
};

describe("Client", () => {
  // Spec: §7.6 — searchArtifacts forwards to GET /v1/search_artifacts
  // and decodes the SearchResult envelope.
  it("searchArtifacts forwards the query", async () => {
    let observedURL = "";
    const fetcher: typeof fetch = async (input) => {
      observedURL = String(input);
      return new Response(
        JSON.stringify({
          query: "variance",
          total_matched: 1,
          results: [{ id: "finance/run-variance", type: "skill", version: "1.0.0" }],
        }),
        { status: 200 },
      );
    };
    const c = new Client({ registry: "http://reg", fetcher });
    const out = await c.searchArtifacts("variance", { topK: 5 });
    expect(observedURL).toContain("search_artifacts");
    expect(observedURL).toContain("query=variance");
    expect(out.total_matched).toBe(1);
    expect(out.results?.[0].id).toBe("finance/run-variance");
  });

  // Spec: §7.6.1 — a search_artifacts result carries the artifact's frontmatter
  // (the documented {id, type, version, score, frontmatter} schema), mapping
  // 1:1 with `podium search --json`.
  it("searchArtifacts surfaces a result's frontmatter", async () => {
    const fetcher: typeof fetch = async () =>
      new Response(
        JSON.stringify({
          query: "variance",
          total_matched: 1,
          results: [
            {
              id: "finance/run-variance",
              type: "skill",
              version: "1.0.0",
              frontmatter: "---\ntype: skill\nname: run-variance\n---\n",
            },
          ],
        }),
        { status: 200 },
      );
    const c = new Client({ registry: "http://reg", fetcher });
    const out = await c.searchArtifacts("variance", { topK: 5 });
    expect(out.results?.[0].frontmatter).toBe("---\ntype: skill\nname: run-variance\n---\n");
  });

  // Spec: §4.5.5 / §5.1 — loadDomain omits the depth query parameter
  // by default so the registry applies its configured default max_depth (3)
  // instead of the SDK forcing a single rendered level.
  it("loadDomain omits depth by default", async () => {
    let observedURL = "";
    const fetcher: typeof fetch = async (input) => {
      observedURL = String(input);
      return new Response(JSON.stringify({ path: "finance", subdomains: [], notable: [] }), {
        status: 200,
      });
    };
    const c = new Client({ registry: "http://reg", fetcher });
    await c.loadDomain("finance");
    expect(observedURL).toContain("load_domain");
    expect(observedURL).toContain("path=finance");
    expect(observedURL).not.toContain("depth");
  });

  // Spec: §4.5.5 / §5.1 — an explicit depth is forwarded so a caller
  // can still override the configured default.
  it("loadDomain forwards an explicit depth", async () => {
    let observedURL = "";
    const fetcher: typeof fetch = async (input) => {
      observedURL = String(input);
      return new Response(JSON.stringify({ path: "finance", subdomains: [], notable: [] }), {
        status: 200,
      });
    };
    const c = new Client({ registry: "http://reg", fetcher });
    await c.loadDomain("finance", 2);
    expect(observedURL).toContain("depth=2");
  });

  // Spec: §11 (Search browse mode test) — top_k > 50 is rejected client-side
  // with a structured registry.invalid_argument error before any request.
  it("searchArtifacts rejects topK over 50 before the request", async () => {
    let called = false;
    const fetcher: typeof fetch = async () => {
      called = true;
      return new Response("{}", { status: 200 });
    };
    const c = new Client({ registry: "http://reg", fetcher });
    await expect(c.searchArtifacts("variance", { topK: 51 })).rejects.toMatchObject({
      code: "registry.invalid_argument",
    });
    expect(called).toBe(false);
  });

  // Spec: §11 — the boundary value topK == 50 is accepted (cap is strictly > 50).
  it("searchArtifacts allows topK at 50", async () => {
    let observedURL = "";
    const fetcher: typeof fetch = async (input) => {
      observedURL = String(input);
      return new Response(JSON.stringify({ total_matched: 0, results: [] }), { status: 200 });
    };
    const c = new Client({ registry: "http://reg", fetcher });
    await c.searchArtifacts("q", { topK: 50 });
    expect(observedURL).toContain("top_k=50");
  });

  // Spec: §11 — searchDomains enforces the same client-side top_k cap.
  it("searchDomains rejects topK over 50 before the request", async () => {
    let called = false;
    const fetcher: typeof fetch = async () => {
      called = true;
      return new Response("{}", { status: 200 });
    };
    const c = new Client({ registry: "http://reg", fetcher });
    await expect(c.searchDomains("q", { topK: 200 })).rejects.toMatchObject({
      code: "registry.invalid_argument",
    });
    expect(called).toBe(false);
  });

  // Spec: §7.6 — loadArtifact returns the manifest body and resources.
  it("loadArtifact returns manifest and resources", async () => {
    const fetcher = replyWith(
      await served({
        id: "x",
        type: "skill",
        version: "1.0.0",
        manifest_body: "Body.",
        frontmatter: "---\ntype: skill\n---\n",
        resources: { "scripts/run.py": "print('run')\n" },
      }),
    );
    const c = new Client({ registry: "http://reg", fetcher });
    const out = await c.loadArtifact("x");
    expect(out.id).toBe("x");
    expect(out.manifest_body).toBe("Body.");
    expect(out.resources?.["scripts/run.py"]).toBe("print('run')\n");
  });

  // Spec: §6.6 — a manifest above the 256 KB inline cutoff arrives as a presigned
  // manifest_body_url; loadArtifact fetches it and restores the inline fields. For
  // a context the canonical document is the full ARTIFACT.md (frontmatter).
  it("loadArtifact resolves manifest_body_url for a context", async () => {
    const doc = "---\ntype: context\n---\n\nThe big body.\n";
    const fetcher = replyWith(
      await served(
        {
          id: "big/ctx",
          type: "context",
          version: "1.0.0",
          manifest_body: "",
          frontmatter: "",
          manifest_body_url: { presigned_url: "http://store/mb" },
        },
        { fetched: { "http://store/mb": enc(doc) } },
      ),
    );
    const objectStore: typeof fetch = async () => new Response(doc, { status: 200 });
    const c = new Client({ registry: "http://reg", fetcher });
    const out = await c.loadArtifact("big/ctx", undefined, { fetcher: objectStore });
    expect(out.frontmatter).toBe(doc);
    expect(out.manifest_body).toBe("The big body.\n");
  });

  // manifestBodyRegistry answers load_artifact with a manifest_body_url that
  // points at url, with the inline fields cleared, sealed over doc.
  const manifestBodyRegistry = async (url: string, doc: string): Promise<typeof fetch> =>
    replyWith(
      await served(
        {
          id: "big/ctx",
          type: "context",
          version: "1.0.0",
          manifest_body: "",
          frontmatter: "",
          manifest_body_url: { presigned_url: url },
        },
        { fetched: { [url]: enc(doc) } },
      ),
    );

  // objectRoute records the Authorization and X-Podium-Client headers of each
  // request and, when required is set, answers 404 without the credential, as
  // the filesystem backend's /objects route does for a caller it cannot see.
  const objectRoute = (doc: string, required = "") => {
    const auths: (string | null)[] = [];
    const clients: (string | null)[] = [];
    const fetcher: typeof fetch = async (_input, init) => {
      const headers = new Headers(init?.headers);
      const auth = headers.get("Authorization");
      auths.push(auth);
      clients.push(headers.get("X-Podium-Client"));
      if (required && auth !== required) return new Response("", { status: 404 });
      return new Response(doc, { status: 200 });
    };
    return { auths, clients, fetcher };
  };

  // Spec: §7.2.2, §7.6 — neither manifest_body_url link carries
  // X-Podium-Client. The /objects link still receives the Bearer credential,
  // so the link fetch and the control-plane request build their headers
  // separately.
  it("manifest_body_url links carry no X-Podium-Client", async () => {
    const doc = "---\ntype: context\n---\n\nThe big body.\n";
    const route = objectRoute(doc);
    const registryClients: (string | null)[] = [];
    for (const url of ["http://reg/objects/abc", "https://s3.example/abc?X-Amz-Signature=deadbeef"]) {
      const c = new Client({
        registry: "http://reg",
        token: "tok-9",
        fetcher: recordClients(await manifestBodyRegistry(url, doc), registryClients),
      });
      const out = await c.loadArtifact("big/ctx", undefined, { fetcher: route.fetcher });
      expect(out.frontmatter).toBe(doc);
    }
    expect(route.clients).toEqual([null, null]);
    expect(route.auths).toEqual(["Bearer tok-9", null]);
    expect(registryClients.length).toBe(2);
    for (const value of registryClients) await expectSdkClient(value);
  });

  // Spec: §7.2.2, §7.6 — a large-resource fetch through the injected fetcher
  // carries no X-Podium-Client, while the load_artifact request carries it.
  it("a large-resource fetch carries no X-Podium-Client", async () => {
    const registryClients: (string | null)[] = [];
    const fetcher = recordClients(
      replyWith(
        await served(
          {
            id: "big/res",
            type: "context",
            version: "1.0.0",
            manifest_body: "B",
            frontmatter: "---\ntype: context\n---\nB",
            large_resources: { "data/big.bin": { presigned_url: "http://reg/objects/big" } },
          },
          { fetched: { "http://reg/objects/big": enc("BIGDATA") } },
        ),
      ),
      registryClients,
    );
    const c = new Client({ registry: "http://reg", token: "tok-9", fetcher });
    const out = await c.loadArtifact("big/res");
    const route = objectRoute("BIGDATA");
    const dir = await mkdtemp(join(tmpdir(), "podium-client-hdr-"));
    try {
      await out.materialize(dir, { fetcher: route.fetcher });
      expect(await readFile(join(dir, "big", "res", "data", "big.bin"), "utf8")).toBe("BIGDATA");
    } finally {
      await rm(dir, { recursive: true, force: true });
    }
    expect(route.clients).toEqual([null]);
    expect(registryClients.length).toBe(1);
    await expectSdkClient(registryClients[0]);
  });

  // Spec: §13.12 — the manifest-body follower sends the client's token to a URL
  // that is not SigV4 presigned, which the /objects route requires.
  it("loadArtifact sends the token to a non-SigV4 manifest_body_url", async () => {
    const doc = "---\ntype: context\n---\n\nThe big body.\n";
    const route = objectRoute(doc, "Bearer tok-9");
    const c = new Client({
      registry: "http://reg",
      token: "tok-9",
      fetcher: await manifestBodyRegistry("http://reg/objects/abc", doc),
    });
    const out = await c.loadArtifact("big/ctx", undefined, { fetcher: route.fetcher });
    expect(out.frontmatter).toBe(doc);
    expect(out.manifest_body).toBe("The big body.\n");
  });

  // Spec: §13.12 — the follower sends no credential to a SigV4 presigned URL.
  it("loadArtifact sends no credential to a SigV4 manifest_body_url", async () => {
    const doc = "---\ntype: context\n---\n\nThe big body.\n";
    const route = objectRoute(doc);
    const c = new Client({
      registry: "http://reg",
      token: "tok-9",
      fetcher: await manifestBodyRegistry("https://s3.example/abc?X-Amz-Signature=deadbeef", doc),
    });
    const out = await c.loadArtifact("big/ctx", undefined, { fetcher: route.fetcher });
    expect(route.auths).toEqual([null]);
    expect(out.frontmatter).toBe(doc);
  });

  // Spec: §13.12 — a client with no token sends no Authorization header to the
  // non-SigV4 URL either.
  it("loadArtifact sends no Authorization without a token", async () => {
    const doc = "---\ntype: context\n---\n\nbody\n";
    const route = objectRoute(doc);
    const c = new Client({ registry: "http://reg", fetcher: await manifestBodyRegistry("http://reg/objects/abc", doc) });
    const out = await c.loadArtifact("big/ctx", undefined, { fetcher: route.fetcher });
    expect(route.auths).toEqual([null]);
    expect(out.manifest_body).toBe("body\n");
  });

  // Spec: §6.6 — for a skill the manifest_body_url delivers the verbatim SKILL.md
  // (skill_raw); the small inline ARTIFACT.md frontmatter is preserved.
  it("loadArtifact resolves manifest_body_url for a skill", async () => {
    const skillMd = "---\nname: big-skill\n---\n\nBig skill body.\n";
    const fetcher = replyWith(
      await served(
        {
          id: "eng/big-skill",
          type: "skill",
          version: "1.0.0",
          manifest_body: "",
          skill_raw: "",
          frontmatter: "---\ntype: skill\n---\n",
          manifest_body_url: { presigned_url: "http://store/skill" },
        },
        { fetched: { "http://store/skill": enc(skillMd) } },
      ),
    );
    const objectStore: typeof fetch = async () => new Response(skillMd, { status: 200 });
    const c = new Client({ registry: "http://reg", fetcher });
    const out = await c.loadArtifact("eng/big-skill", undefined, { fetcher: objectStore });
    expect(out.skill_raw).toBe(skillMd);
    expect(out.manifest_body).toBe("Big skill body.\n");
    expect(out.frontmatter).toBe("---\ntype: skill\n---\n");
  });

  // Spec: §7.2 — a single-load large resource (>256 KB) arrives with its URL under
  // `presigned_url`; loadArtifact copies it to the public `url` field so
  // materialize() resolves it instead of throwing on an undefined URL.
  it("loadArtifact copies a single-load large resource presigned_url to url", async () => {
    const fetcher = replyWith(
      await served(
        {
          id: "big/res",
          type: "context",
          version: "1.0.0",
          manifest_body: "B",
          frontmatter: "---\ntype: context\n---\nB",
          large_resources: { "data/big.bin": { presigned_url: "http://store/big" } },
        },
        { fetched: { "http://store/big": enc("BIGDATA") } },
      ),
    );
    const c = new Client({ registry: "http://reg", fetcher });
    const out = await c.loadArtifact("big/res");
    expect(out.large_resources?.["data/big.bin"]?.url).toBe("http://store/big");
    const dir = await mkdtemp(join(tmpdir(), "podium-mbu-"));
    try {
      const objectStore: typeof fetch = async () => new Response("BIGDATA", { status: 200 });
      await out.materialize(dir, { fetcher: objectStore });
      expect(await readFile(join(dir, "big", "res", "data", "big.bin"), "utf8")).toBe("BIGDATA");
    } finally {
      await rm(dir, { recursive: true, force: true });
    }
  });

  // Spec: §6.6 — a manifest_body_url without a URL is a malformed response;
  // loadArtifact throws rather than returning an empty manifest.
  it("loadArtifact throws when manifest_body_url has no URL", async () => {
    const fetcher = replyWith({
      id: "x",
      type: "context",
      version: "1.0.0",
      manifest_body: "",
      frontmatter: "",
      manifest_body_url: { content_hash: "sha256:abc" },
      delivery_record: 3,
      delivery_hash: "sha256:abc",
    });
    const c = new Client({ registry: "http://reg", fetcher });
    await expect(c.loadArtifact("x")).rejects.toMatchObject({ code: "materialize.content_hash_mismatch" });
  });

  // Spec: §6.6 — a failed manifest-body fetch surfaces as an error rather than a
  // silently empty manifest.
  it("loadArtifact throws when the manifest body fetch fails", async () => {
    const fetcher: typeof fetch = async () =>
      new Response(
        JSON.stringify({
          id: "x",
          type: "context",
          version: "1.0.0",
          manifest_body: "",
          frontmatter: "",
          manifest_body_url: { presigned_url: "http://store/mb" },
        }),
        { status: 200 },
      );
    const objectStore: typeof fetch = async () => new Response("nope", { status: 503 });
    const c = new Client({ registry: "http://reg", fetcher });
    await expect(
      c.loadArtifact("x", undefined, { fetcher: objectStore }),
    ).rejects.toBeInstanceOf(RegistryError);
  });

  // Spec: §6.6 — a canonical document without frontmatter yields an empty
  // manifest_body, matching the registry's own fallback.
  it("loadArtifact manifest_body_url without frontmatter yields an empty body", async () => {
    const fetcher = replyWith(
      await served(
        {
          id: "x",
          type: "context",
          version: "1.0.0",
          manifest_body: "",
          frontmatter: "",
          manifest_body_url: { presigned_url: "http://store/mb" },
        },
        { fetched: { "http://store/mb": enc("no frontmatter here") } },
      ),
    );
    const objectStore: typeof fetch = async () => new Response("no frontmatter here", { status: 200 });
    const c = new Client({ registry: "http://reg", fetcher });
    const out = await c.loadArtifact("x", undefined, { fetcher: objectStore });
    expect(out.frontmatter).toBe("no frontmatter here");
    expect(out.manifest_body).toBe("");
  });

  // Spec: §6.10 — error envelopes translate to RegistryError.
  it("error envelopes throw RegistryError", async () => {
    const fetcher: typeof fetch = async () =>
      new Response(
        JSON.stringify({ code: "registry.not_found", message: "missing" }),
        { status: 404 },
      );
    const c = new Client({ registry: "http://reg", fetcher });
    await expect(c.loadArtifact("missing")).rejects.toBeInstanceOf(RegistryError);
  });

  // Spec: §6.2 — fromEnv reads PODIUM_REGISTRY and provider env vars.
  it("fromEnv reads PODIUM_REGISTRY", async () => {
    process.env.PODIUM_REGISTRY = "http://localhost:8080";
    const c = await Client.fromEnv();
    expect(c.registry).toBe("http://localhost:8080");
  });

  // Spec: §7.6.2 — loadArtifacts POSTs to /v1/artifacts:batchLoad
  // and surfaces per-item envelopes; partial failures don't throw.
  // The request selects no harness, so the body carries only the
  // allowlisted keys even when a caller passes a harness option.
  it("loadArtifacts returns per-item envelopes", async () => {
    let body = "";
    const fetcher: typeof fetch = async (_input, init) => {
      body = String(init?.body ?? "");
      return new Response(JSON.stringify(batch), { status: 200 });
    };
    const batch = [
      await served({ id: "a", status: "ok", version: "1.0.0", content_hash: "sha256:a" }),
      { id: "b", status: "error", error: { code: "registry.not_found", message: "missing" } },
    ];
    const c = new Client({ registry: "http://reg", fetcher });
    // A stray harness option from an untyped caller never reaches the wire.
    const out = await c.loadArtifacts(["a", "b"], {
      sessionID: "s",
      harness: "claude-code",
    } as unknown as { sessionID: string });
    expect(JSON.parse(body)).toEqual({ ids: ["a", "b"], session_id: "s", delivery_record: 4 });
    expect(out.length).toBe(2);
    expect(out[0].status).toBe("ok");
    expect(out[1].status).toBe("error");
    expect(out[1].error?.code).toBe("registry.not_found");
  });

  // Spec: §4.7.10
  it("loadArtifact verifies the served delivery attestation", async () => {
    const signed = await served(
      { id: "finance/run", type: "prompt", version: "1.0.0", content_hash: "sha256:c" },
      { signWith: VECTOR_KEY },
    );
    let reply: Record<string, unknown> = signed;
    const fetcher: typeof fetch = async () => new Response(JSON.stringify(reply), { status: 200 });
    const c = new Client({ registry: "http://reg", fetcher, verifyKeys: VECTOR_PUBLIC_KEY });
    const art = await c.loadArtifact("finance/run");
    expect(c.verifySignatures).toBe("always");
    expect(art.delivery_hash).toBe(signed.delivery_hash);
    expect(art.delivery_signature).toBe(signed.delivery_signature);

    reply = { ...signed, delivery_hash: "sha256:" + "0".repeat(64) };
    await expect(c.loadArtifact("finance/run")).rejects.toMatchObject({
      code: "materialize.content_hash_mismatch",
    });
  });

  // Spec: §4.7.10
  it("loadArtifact returns an unsigned record under never", async () => {
    const unsigned = await served({ id: "finance/run", type: "prompt" });
    const c = new Client({ registry: "http://reg", fetcher: replyWith(unsigned) });
    const art = await c.loadArtifact("finance/run");
    expect(c.verifySignatures).toBe("never");
    expect(art.delivery_hash).toBe(unsigned.delivery_hash);
    expect(art.delivery_signature).toBeUndefined();
  });

  // Spec: §4.7.10
  it("loadArtifacts verifies each entry's delivery attestation", async () => {
    const a = await served({ id: "a", status: "ok" }, { signWith: VECTOR_KEY });
    const b = await served({ id: "b", status: "ok" });
    const tampered = { ...(await served({ id: "c", status: "ok" })), frontmatter: "changed" };
    const c = new Client({ registry: "http://reg", fetcher: replyWith([a, b, tampered]) });
    const out = await c.loadArtifacts(["a", "b", "c"]);
    expect(out.map((r) => [r.status, r.delivery_hash, r.delivery_signature])).toEqual([
      ["ok", a.delivery_hash, a.delivery_signature],
      ["ok", b.delivery_hash, undefined],
      ["error", undefined, undefined],
    ]);
    expect(out[2].error?.code).toBe("materialize.content_hash_mismatch");
  });

  // Spec: §4.7.10 — signEnvelope produces the envelope the registry signs.
  it("signs the delivery hash in the registry-managed envelope", async () => {
    const env = JSON.parse(await signEnvelope(VECTOR_KEY, "sha256:" + "ab".repeat(32)));
    expect(Object.keys(env).sort()).toEqual(["key_id", "signature"]);
  });

  // Spec: §7.6.2 — empty ids list short-circuits without making
  // an HTTP call.
  it("loadArtifacts short-circuits on empty input", async () => {
    let called = false;
    const fetcher: typeof fetch = async () => {
      called = true;
      return new Response("[]", { status: 200 });
    };
    const c = new Client({ registry: "http://reg", fetcher });
    const out = await c.loadArtifacts([]);
    expect(out).toEqual([]);
    expect(called).toBe(false);
  });

  // Spec: §7.6 — subscribe sends one repeated `type` query
  // parameter per event type (matching the server and the Python SDK), never a
  // comma-joined `types` parameter the server does not read.
  // Spec: §7.2.2, §7.6 — the /v1/events subscription names the SDK in
  // X-Podium-Client.
  it("subscribe sends repeated type params", async () => {
    let observedURL = "";
    let observedClient: string | null = null;
    const fetcher: typeof fetch = async (input, init) => {
      observedURL = String(input);
      observedClient = new Headers(init?.headers).get("X-Podium-Client");
      const body = new ReadableStream<Uint8Array>({
        start(controller) {
          controller.enqueue(new TextEncoder().encode('{"event":"artifact.published"}\n'));
          controller.close();
        },
      });
      return new Response(body, { status: 200 });
    };
    const c = new Client({ registry: "http://reg", fetcher });
    const it = c.subscribe(["artifact.published", "artifact.deprecated"]);
    await it.next();
    expect(observedURL).toContain("type=artifact.published");
    expect(observedURL).toContain("type=artifact.deprecated");
    expect(observedURL).not.toContain("types=");
    await expectSdkClient(observedClient);
  });

  // Spec: §7.6 (Resume) — subscribe sends opts.after as the `after` query
  // parameter and surfaces each event's id.
  it("subscribe sends after and yields the event id", async () => {
    const urls: string[] = [];
    const fetcher: typeof fetch = async (input) => {
      urls.push(String(input));
      const body = new ReadableStream<Uint8Array>({
        start(controller) {
          controller.enqueue(new TextEncoder().encode('{"event":"artifact.published","id":"0123456789abcdef0123456789abcdef"}\n'));
          controller.close();
        },
      });
      return new Response(body, { status: 200 });
    };
    const c = new Client({ registry: "http://reg", fetcher });
    const first = await c.subscribe(["artifact.published"], { after: "fedcba9876543210fedcba9876543210" }).next();
    expect(urls[0]).toContain("after=fedcba9876543210fedcba9876543210");
    expect((first.value as { id?: string }).id).toBe("0123456789abcdef0123456789abcdef");
    await c.subscribe(["artifact.published"]).next();
    expect(urls[1]).not.toContain("after=");
  });

  // Spec: §7.2.2, §7.6 — the SDK names itself sdk, omits the version member
  // when the release is unknown, and reports a program's own client name and
  // harness when the program configures them.
  it("clientHeader encodes the sdk members", () => {
    const withVersion = new URLSearchParams(clientHeader("1.2.3"));
    expect(withVersion.get("name")).toBe("sdk");
    expect(withVersion.get("version")).toBe("1.2.3");
    const without = new URLSearchParams(clientHeader(""));
    expect([...without.keys()].sort()).toEqual(["name"]);
    const named = new URLSearchParams(clientHeader("1.2.3", "acme-evals", "cursor"));
    expect(Object.fromEntries(named)).toEqual({ name: "acme-evals", version: "1.2.3", harness: "cursor" });
  });

  // Spec: §7.2.2, §8.7 — a Client configured with a client name and a
  // harness sends them on its control-plane requests.
  it("sends the configured client name and harness", async () => {
    let observed: string | null = null;
    const fetcher: typeof fetch = async (_input, init) => {
      observed = new Headers(init?.headers).get("X-Podium-Client");
      return new Response(JSON.stringify({ query: "q", total_matched: 0, results: [] }), { status: 200 });
    };
    const client = new Client({ registry: "http://example.test", fetcher, clientName: "acme-evals", harness: "cursor" });
    await client.searchArtifacts("q");
    const members = new URLSearchParams(observed ?? "");
    expect(members.get("name")).toBe("acme-evals");
    expect(members.get("harness")).toBe("cursor");
  });

  // Spec: §7.2.2, §7.6 — searchArtifacts, loadArtifact, and the batch-load
  // POST each send X-Podium-Client with name=sdk and the package.json
  // release.
  it("sends X-Podium-Client on control-plane requests", async () => {
    const load = await served({ id: "finance/run", type: "prompt", version: "1.0.0" });
    const entry = await served({ id: "a", status: "ok", type: "rule" });
    const replies: Record<string, unknown> = {
      "/v1/search_artifacts": { query: "q", total_matched: 0, results: [] },
      "/v1/load_artifact": load,
      "/v1/artifacts:batchLoad": [entry],
    };
    const paths: string[] = [];
    const clients: (string | null)[] = [];
    const route: typeof fetch = async (input) => {
      const path = new URL(String(input)).pathname;
      paths.push(path);
      return new Response(JSON.stringify(replies[path]), { status: 200 });
    };
    const c = new Client({ registry: "http://reg", fetcher: recordClients(route, clients) });
    await c.searchArtifacts("q");
    await c.loadArtifact("finance/run");
    await c.loadArtifacts(["a"]);
    expect(paths).toEqual(["/v1/search_artifacts", "/v1/load_artifact", "/v1/artifacts:batchLoad"]);
    expect(clients.length).toBe(3);
    for (const value of clients) await expectSdkClient(value);
  });

  // Spec: §7.2.2, §7.6 — when the SDK cannot read its package.json, the
  // request proceeds and X-Podium-Client carries no version member. The mock
  // forwards every other read to the real module, so the §4.7.9 verification
  // resolution still reads sync.yaml and the key file.
  it("omits the version member when package.json cannot be read", async () => {
    vi.resetModules();
    vi.doMock("node:fs/promises", async (importOriginal) => {
      const real = await importOriginal<typeof import("node:fs/promises")>();
      const forward = real.readFile as (...args: unknown[]) => Promise<unknown>;
      const readFile = ((path: unknown, ...rest: unknown[]) =>
        String(path).endsWith("package.json")
          ? Promise.reject(new Error("package.json unreadable"))
          : forward(path, ...rest)) as typeof real.readFile;
      return { ...real, readFile, default: { ...real, readFile } };
    });
    try {
      const fresh = await import("./index.js");
      let got: string | null = null;
      const fetcher: typeof fetch = async (_input, init) => {
        got = new Headers(init?.headers).get("X-Podium-Client");
        return new Response(JSON.stringify({ query: "q", total_matched: 0, results: [] }), {
          status: 200,
        });
      };
      const out = await new fresh.Client({ registry: "http://reg", fetcher }).searchArtifacts("q");
      expect(out.total_matched).toBe(0);
      const members = new URLSearchParams(got ?? "");
      expect(members.has("kind")).toBe(false);
      expect(members.get("name")).toBe("sdk");
      expect(members.has("version")).toBe(false);
    } finally {
      vi.doUnmock("node:fs/promises");
      vi.resetModules();
    }
  });

  // Spec: §7.6 — the client attaches its token as the Bearer
  // credential so it reaches the registry with the caller's identity.
  it("attaches the Bearer token on requests", async () => {
    let gotAuth: string | null = "unset";
    const fetcher: typeof fetch = async (_input, init) => {
      gotAuth = new Headers(init?.headers).get("Authorization");
      return new Response(
        JSON.stringify({ query: "q", total_matched: 0, results: [] }),
        { status: 200 },
      );
    };
    const c = new Client({ registry: "http://reg", fetcher, token: "tok-7" });
    await c.searchArtifacts("q");
    expect(gotAuth).toBe("Bearer tok-7");
  });

  // Spec: §7.6 — with no token configured no Authorization header
  // is sent.
  it("sends no Authorization header without a token", async () => {
    let gotAuth: string | null = "unset";
    const fetcher: typeof fetch = async (_input, init) => {
      gotAuth = new Headers(init?.headers).get("Authorization");
      return new Response(
        JSON.stringify({ query: "q", total_matched: 0, results: [] }),
        { status: 200 },
      );
    };
    const c = new Client({ registry: "http://reg", fetcher });
    await c.searchArtifacts("q");
    expect(gotAuth).toBeNull();
  });
});

// Spec: §2.2 / §7.6 — materialize writes the canonical layout; harness accepts only "none" and any other value throws before a file is written.
describe("LoadedArtifact.materialize", () => {
  async function withTempDir<T>(fn: (dir: string) => Promise<T>): Promise<T> {
    const dir = await mkdtemp(join(tmpdir(), "podium-mat-"));
    try {
      return await fn(dir);
    } finally {
      await rm(dir, { recursive: true, force: true });
    }
  }

  // Spec: §7.6
  it("writes ARTIFACT.md for a context and no SKILL.md", async () => {
    await withTempDir(async (dir) => {
      const art = new LoadedArtifact({
        id: "finance/close/run-variance",
        type: "context",
        version: "1.0.0",
        manifest_body: "# body\n",
        frontmatter: "---\ntype: context\n---\n\n# body\n",
      });
      const written = await art.materialize(dir, { harness: "none" });
      const artMd = join(dir, "finance", "close", "run-variance", "ARTIFACT.md");
      expect(await readFile(artMd, "utf8")).toBe("---\ntype: context\n---\n\n# body\n");
      expect(written).toContain(artMd);
      await expect(
        readFile(join(dir, "finance", "close", "run-variance", "SKILL.md"), "utf8"),
      ).rejects.toBeDefined();
    });
  });

  it("writes SKILL.md for a skill as frontmatter + manifest_body", async () => {
    await withTempDir(async (dir) => {
      const art = new LoadedArtifact({
        id: "eng/lint",
        type: "skill",
        version: "2.0.0",
        manifest_body: "Run the linter.\n",
        frontmatter: "---\ntype: skill\n---\n",
      });
      await art.materialize(dir);
      const root = join(dir, "eng", "lint");
      expect(await readFile(join(root, "ARTIFACT.md"), "utf8")).toBe("---\ntype: skill\n---\n");
      expect(await readFile(join(root, "SKILL.md"), "utf8")).toBe(
        "---\ntype: skill\n---\nRun the linter.\n",
      );
    });
  });

  // Spec: §4.3.4 / §11 — when the registry delivers skill_raw, SKILL.md is the
  // verbatim authored file (its own frontmatter preserved), not a reconstruction.
  it("writes SKILL.md verbatim from skill_raw when present", async () => {
    await withTempDir(async (dir) => {
      const skillMD = "---\nname: lint\ndescription: Run the project linter.\n---\n\nRun the linter.\n";
      const art = new LoadedArtifact({
        id: "eng/lint",
        type: "skill",
        version: "2.0.0",
        manifest_body: "Run the linter.\n",
        frontmatter: "---\ntype: skill\nversion: 2.0.0\n---\n",
        skill_raw: skillMD,
      });
      await art.materialize(dir);
      const root = join(dir, "eng", "lint");
      // ARTIFACT.md is the manifest frontmatter; SKILL.md is the authored file.
      expect(await readFile(join(root, "ARTIFACT.md"), "utf8")).toBe("---\ntype: skill\nversion: 2.0.0\n---\n");
      expect(await readFile(join(root, "SKILL.md"), "utf8")).toBe(skillMD);
    });
  });

  // The §4.3.4 synthesized document at 1.0.0, copied from the spec.
  const SYNTHESIZED_100 =
    "---\ntype: skill\nversion: 1.0.0\n---\n<!-- Synthesized by Podium: this skill has no ARTIFACT.md. -->\n";
  const GREET_SKILL = "---\nname: greet\ndescription: Greet the user.\n---\nGreet the user by name.\n";

  // Spec: §6.7, §7.6 — the canonical layout omits an ARTIFACT.md whose bytes
  // equal the §4.3.4 synthesized document for the version it names, and
  // writes every other document.
  it.each([
    { name: "the synthesized document", frontmatter: SYNTHESIZED_100, written: false },
    {
      name: "the synthesized document at an assigned version",
      frontmatter: SYNTHESIZED_100.replace("1.0.0", "0.0.0-auto.3"),
      written: false,
    },
    {
      name: "an authored document",
      frontmatter: "---\ntype: skill\nversion: 1.0.0\ntags: [greeting]\n---\n<!-- overlay -->\n",
      written: true,
    },
    { name: "a document one byte longer", frontmatter: SYNTHESIZED_100 + "\n", written: true },
    { name: "a document with a different comment", frontmatter: SYNTHESIZED_100.replace("Podium:", "Podium;"), written: true },
    { name: "a document with no pointer comment", frontmatter: "---\ntype: skill\nversion: 1.0.0\n---\n", written: true },
    {
      name: "a document whose version line carries another key",
      frontmatter: SYNTHESIZED_100.replace("1.0.0", "1.0.0\ntags: [x]"),
      written: true,
    },
  ])("writes ARTIFACT.md for $name only when it is authored", async ({ frontmatter, written }) => {
    await withTempDir(async (dir) => {
      const art = new LoadedArtifact({
        id: "team/greet",
        type: "skill",
        version: "1.0.0",
        manifest_body: "Greet the user by name.\n",
        frontmatter,
        skill_raw: GREET_SKILL,
      });
      const out = await art.materialize(dir);
      const root = join(dir, "team", "greet");
      expect(await readFile(join(root, "SKILL.md"), "utf8")).toBe(GREET_SKILL);
      if (written) {
        expect(await readFile(join(root, "ARTIFACT.md"), "utf8")).toBe(frontmatter);
      } else {
        expect(await readdir(root)).toEqual(["SKILL.md"]);
        expect(out).toEqual([join(root, "SKILL.md")]);
      }
    });
  });

  // Spec: §6.4, §6.7, §7.6 — a SKILL.md-only overlay package round-trips
  // through loadArtifact and materialize as a plain Agent Skills directory.
  it("round-trips a SKILL.md-only overlay package without an ARTIFACT.md", async () => {
    await withTempDir(async (dir) => {
      const pkg = join(dir, "overlay", "team", "greet");
      await mkdir(join(pkg, "scripts"), { recursive: true });
      await writeFile(join(pkg, "SKILL.md"), GREET_SKILL);
      await writeFile(join(pkg, "scripts", "run.sh"), "echo hi\n");
      const c = new Client({
        registry: "http://reg",
        overlayPath: join(dir, "overlay"),
        fetcher: async () => new Response("{}"),
      });
      const art = await c.loadArtifact("team/greet");
      const out = join(dir, "out");
      await art.materialize(out);
      const root = join(out, "team", "greet");
      expect((await readdir(root)).sort()).toEqual(["SKILL.md", "scripts"]);
      expect(await readFile(join(root, "SKILL.md"), "utf8")).toBe(GREET_SKILL);
      expect(await readFile(join(root, "scripts", "run.sh"), "utf8")).toBe("echo hi\n");
    });
  });

  // Spec: §4.3.4 — the helper produces the fixed bytes and refuses a version
  // that is neither major.minor.patch nor the reserved form.
  it("synthesizedSkillDocument builds the fixed bytes and refuses other versions", () => {
    expect(synthesizedSkillDocument("1.0.0")).toBe(SYNTHESIZED_100);
    expect(isSynthesizedSkillDocument(SYNTHESIZED_100)).toBe(true);
    for (const v of ["1.0", "0.0.0-auto.01", "1.0.0\ntags: [x]", ""]) {
      expect(() => synthesizedSkillDocument(v)).toThrow(/invalid version/);
    }
    expect(isSynthesizedSkillDocument("---\ntype: skill\n")).toBe(false);
  });

  // Spec: §4.3.4, §4.7.6 — N must fit a Go int, as manifest.IsAutoVersion
  // requires, so an overflowing N is neither synthesized nor recognized and
  // materialize() keeps such a document as the none adapter does.
  it("synthesizedSkillDocument refuses a 0.0.0-auto.<N> whose N overflows a Go int", () => {
    const max = "0.0.0-auto.9223372036854775807";
    const doc = (v: string): string =>
      `---\ntype: skill\nversion: ${v}\n---\n<!-- Synthesized by Podium: this skill has no ARTIFACT.md. -->\n`;
    expect(synthesizedSkillDocument(max)).toBe(doc(max));
    expect(isSynthesizedSkillDocument(doc(max))).toBe(true);
    for (const v of ["0.0.0-auto.9223372036854775808", "0.0.0-auto.99999999999999999999"]) {
      expect(() => synthesizedSkillDocument(v)).toThrow(/invalid version/);
      expect(isSynthesizedSkillDocument(doc(v))).toBe(false);
    }
  });

  it("writes inline resources at their relative path", async () => {
    await withTempDir(async (dir) => {
      const art = new LoadedArtifact({
        id: "a/b",
        type: "context",
        version: "1",
        manifest_body: "x",
        frontmatter: "---\ntype: context\n---\n",
        resources: { "data/table.csv": "1,2,3\n" },
      });
      await art.materialize(dir);
      expect(await readFile(join(dir, "a", "b", "data", "table.csv"), "utf8")).toBe("1,2,3\n");
    });
  });

  it("fetches large resources from presigned URLs", async () => {
    await withTempDir(async (dir) => {
      const calls: string[] = [];
      const fetcher: typeof fetch = async (input) => {
        calls.push(String(input));
        return new Response("BIGDATA", { status: 200 });
      };
      const art = new LoadedArtifact({
        id: "a/b",
        type: "context",
        version: "1",
        manifest_body: "x",
        frontmatter: "---\ntype: context\n---\n",
        large_resources: { "big.bin": { url: "https://store/presigned" } },
      });
      await art.materialize(dir, { fetcher });
      expect(await readFile(join(dir, "a", "b", "big.bin"), "utf8")).toBe("BIGDATA");
      expect(calls).toEqual(["https://store/presigned"]);
    });
  });

  it("rejects a resource path that escapes the destination root", async () => {
    await withTempDir(async (dir) => {
      const art = new LoadedArtifact({
        id: "a/b",
        type: "context",
        version: "1",
        manifest_body: "x",
        frontmatter: "---\ntype: context\n---\n",
        resources: { "../../escape.txt": "nope" },
      });
      await expect(art.materialize(dir)).rejects.toBeInstanceOf(MaterializeError);
    });
  });

  it("rejects an empty destination", async () => {
    const art = new LoadedArtifact({ id: "a", type: "context", version: "1" });
    await expect(art.materialize("")).rejects.toBeInstanceOf(MaterializeError);
  });

  // Spec: §7.6.2 — a batch result materializes ok items and refuses error items.
  it("BatchResult materializes ok items and throws on error items", async () => {
    await withTempDir(async (dir) => {
      const ok = new BatchResult({
        id: "a/b",
        status: "ok",
        type: "context",
        manifest_body: "x",
        frontmatter: "---\ntype: context\n---\n",
        resources: [{ path: "r.bin", presigned_url: "https://store/r" }],
      });
      await ok.materialize(dir, { fetcher: async () => new Response("R", { status: 200 }) });
      expect(await readFile(join(dir, "a", "b", "r.bin"), "utf8")).toBe("R");

      const bad = new BatchResult({
        id: "x/y",
        status: "error",
        error: { code: "visibility.denied", message: "no" },
      });
      await expect(bad.materialize(dir)).rejects.toBeInstanceOf(RegistryError);
    });
  });

  const throwingFetcher: typeof fetch = async (input) => {
    throw new Error(`unexpected fetch of ${String(input)}`);
  };
  const claudeCode = (fetcher?: typeof fetch) =>
    ({ harness: "claude-code", fetcher }) as unknown as MaterializeOptions;

  // Spec: §2.2 / §7.6
  it("LoadedArtifact rejects a non-none harness before any fetch or write", async () => {
    await withTempDir(async (dir) => {
      const art = new LoadedArtifact({
        id: "a/b",
        type: "context",
        version: "1",
        manifest_body: "x",
        frontmatter: "---\ntype: context\n---\n",
        large_resources: { "big.bin": { url: "https://store/presigned" } },
      });
      await expect(art.materialize(dir, claudeCode(throwingFetcher))).rejects.toThrow(
        /canonical layout only/,
      );
      expect(await readdir(dir)).toEqual([]);
    });
  });

  // Spec: §2.2 / §7.6
  it("BatchResult rejects a non-none harness before any fetch or write", async () => {
    await withTempDir(async (dir) => {
      const ok = new BatchResult({
        id: "a/b",
        status: "ok",
        type: "context",
        manifest_body: "x",
        frontmatter: "---\ntype: context\n---\n",
        resources: [{ path: "r.bin", presigned_url: "https://store/r" }],
      });
      await expect(ok.materialize(dir, claudeCode(throwingFetcher))).rejects.toThrow(
        /canonical layout only/,
      );
      expect(await readdir(dir)).toEqual([]);
    });
  });

  // Spec: §2.2 / §7.6
  it("BatchResult checks the harness before an error item's status", async () => {
    await withTempDir(async (dir) => {
      const bad = new BatchResult({
        id: "x/y",
        status: "error",
        error: { code: "visibility.denied", message: "no" },
      });
      await expect(bad.materialize(dir, claudeCode())).rejects.toThrow(/canonical layout only/);
      await expect(bad.materialize(dir, claudeCode())).rejects.not.toBeInstanceOf(RegistryError);
    });
  });

  // Spec: §4.1/§7.2 — materialize decodes a base64-flagged inline set
  // (resources_base64) back to raw bytes so a binary resource is uncorrupted.
  it("decodes base64 inline resources back to raw bytes", async () => {
    await withTempDir(async (dir) => {
      const blob = new Uint8Array([0xff, 0xfe, 0x00, 0x01, 0x02, 0xfd]);
      const art = new LoadedArtifact({
        id: "a/b",
        type: "context",
        version: "1",
        manifest_body: "x",
        frontmatter: "---\ntype: context\n---\n",
        resources: { "data/blob.bin": Buffer.from(blob).toString("base64") },
        resources_base64: true,
      });
      await art.materialize(dir);
      const got = await readFile(join(dir, "a", "b", "data", "blob.bin"));
      expect(new Uint8Array(got)).toEqual(blob);
    });
  });

  // Spec: §7.6.2 — a batch item materializes inline resources
  // delivered without an object store: a text resource as a literal string, a
  // binary one decoded from inline_base64. No presigned URL is fetched.
  it("BatchResult materializes inline resources without fetching", async () => {
    await withTempDir(async (dir) => {
      const blob = new Uint8Array([0xff, 0xfe, 0x10, 0x20]);
      const item = new BatchResult({
        id: "a/b",
        status: "ok",
        type: "context",
        manifest_body: "x",
        frontmatter: "---\ntype: context\n---\n",
        resources: [
          { path: "scripts/run.py", inline: "print('hi')\n" },
          { path: "data/blob.bin", inline: Buffer.from(blob).toString("base64"), inline_base64: true },
        ],
      });
      const fetcher: typeof fetch = async (input) => {
        throw new Error(`unexpected fetch of ${String(input)}`);
      };
      await item.materialize(dir, { fetcher });
      const root = join(dir, "a", "b");
      expect(await readFile(join(root, "scripts", "run.py"), "utf8")).toBe("print('hi')\n");
      expect(new Uint8Array(await readFile(join(root, "data", "blob.bin")))).toEqual(blob);
    });
  });
});

describe("Client cache modes (§7.4)", () => {
  // Spec: §7.4 — "podium sync and the SDKs apply the same cache modes."
  // offline-only "never contact the registry": every meta-tool call throws the
  // structured network.offline_cache_miss error before a request is issued.
  it("offline-only never contacts the registry", async () => {
    let called = false;
    const fetcher: typeof fetch = async () => {
      called = true;
      return new Response("{}", { status: 200 });
    };
    const c = new Client({ registry: "http://reg", fetcher, cacheMode: "offline-only" });
    await expect(c.searchArtifacts("variance")).rejects.toMatchObject({
      code: "network.offline_cache_miss",
    });
    expect(called).toBe(false);
  });

  // Spec: §7.4 — offline-only also gates the batch-load path, which does not
  // route through the private get helper.
  it("offline-only gates loadArtifacts", async () => {
    let called = false;
    const fetcher: typeof fetch = async () => {
      called = true;
      return new Response("[]", { status: 200 });
    };
    const c = new Client({ registry: "http://reg", fetcher, cacheMode: "offline-only" });
    await expect(c.loadArtifacts(["finance/run"])).rejects.toMatchObject({
      code: "network.offline_cache_miss",
    });
    expect(called).toBe(false);
  });

  // Spec: §7.4 — offline-first keeps no persistent cache in the SDK, so it
  // still fetches on every call.
  it("offline-first still fetches", async () => {
    let observedURL = "";
    const fetcher: typeof fetch = async (input) => {
      observedURL = String(input);
      return new Response(JSON.stringify({ total_matched: 0, results: [] }), { status: 200 });
    };
    const c = new Client({ registry: "http://reg", fetcher, cacheMode: "offline-first" });
    await c.searchArtifacts("q");
    expect(observedURL).toContain("search_artifacts");
  });

  // Spec: §6.2 — an unrecognized cache mode is rejected at construction.
  it("rejects an unknown cache mode", () => {
    expect(
      () => new Client({ registry: "http://reg", cacheMode: "bogus" as unknown as never }),
    ).toThrow();
  });

  // Spec: §7.4 / §6.10 — a transport-level fetch rejection
  // (connection refused, DNS failure) becomes the structured
  // network.registry_unreachable error rather than leaking the raw TypeError.
  // The SDK keeps no cache, so this is the always-revalidate no-cache miss.
  it("maps a rejected fetch to network.registry_unreachable", async () => {
    const fetcher: typeof fetch = async () => {
      throw new TypeError("fetch failed");
    };
    const c = new Client({ registry: "http://reg", fetcher });
    await expect(c.loadDomain("finance")).rejects.toMatchObject({
      code: "network.registry_unreachable",
      retryable: true,
    });
    const err = await c.loadDomain("finance").catch((e: RegistryError) => e);
    expect(err).toBeInstanceOf(RegistryError);
    expect((err as RegistryError).suggestedAction).not.toBe("");
  });

  // Spec: §7.4 — offline-first keeps no cache either, so an unreachable
  // registry is the same no-cache miss.
  it("maps a rejected fetch to unreachable in offline-first", async () => {
    const fetcher: typeof fetch = async () => {
      throw new TypeError("getaddrinfo ENOTFOUND reg");
    };
    const c = new Client({ registry: "http://reg", fetcher, cacheMode: "offline-first" });
    await expect(c.searchArtifacts("q")).rejects.toMatchObject({
      code: "network.registry_unreachable",
    });
  });

  // Spec: §7.4 — the batch path wraps fetch rejections too.
  it("maps a rejected fetch to unreachable on the batch path", async () => {
    const fetcher: typeof fetch = async () => {
      throw new TypeError("fetch failed");
    };
    const c = new Client({ registry: "http://reg", fetcher });
    await expect(c.loadArtifacts(["finance/x"])).rejects.toMatchObject({
      code: "network.registry_unreachable",
    });
  });

  // Spec: §7.4 / §6.10 — a reachable server returning a structured error is NOT
  // rewritten to unreachable; the envelope code is preserved and the full
  // envelope (details + suggested_action) reaches the caller.
  it("preserves a reachable server's structured error and full envelope", async () => {
    const fetcher: typeof fetch = async () =>
      new Response(
        JSON.stringify({
          code: "auth.untrusted_runtime",
          message: "Runtime is not registered.",
          details: { runtime_iss: "managed-runtime-x" },
          retryable: false,
          suggested_action: "Register the runtime's signing key.",
        }),
        { status: 403 },
      );
    const c = new Client({ registry: "http://reg", fetcher });
    await expect(c.loadArtifact("finance/x")).rejects.toMatchObject({
      code: "auth.untrusted_runtime",
      details: { runtime_iss: "managed-runtime-x" },
      suggestedAction: "Register the runtime's signing key.",
    });
  });
});
