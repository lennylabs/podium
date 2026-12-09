---
title: Building custom consumers with the SDK
nav_order: 5
description: Build programmatic registry consumers, such as LangChain, Bedrock, and OpenAI Assistants integrations, custom orchestrators, and eval harnesses, with podium-py or podium-ts.
---

# Building custom consumers with the SDK

This page shows how to build a programmatic consumer of a Podium registry with the Python SDK (`podium-py`) or the TypeScript SDK (`podium-ts`). It is for developers who connect the registry to LangChain, Bedrock, or OpenAI Assistants applications, custom orchestrators, eval harnesses, build pipelines, or notebooks.

---

## How the SDKs work

The SDKs are thin HTTP clients for the same registry API the MCP server uses. A client reaches the registry with the same identity, and the registry applies the same layer composition, visibility filtering, and audit it applies to the MCP path.

> [!IMPORTANT]
> The SDKs require a Podium server. They speak HTTP and do not work against a filesystem-source registry. A consumer that reads a filesystem-source registry uses `podium sync` directly.

The SDKs differ from the MCP server in these ways:

- **Loading and writing are separate.** The MCP server writes every resource to disk during `load_artifact`. The SDK holds the result in memory and writes files only when the program calls `materialize()`.
- **The output is the canonical layout.** The SDK does not embed the harness adapters, so `materialize()` writes the same files as the `none` adapter. Use `podium sync --harness <name>`, or load through the MCP server, when the consumer needs harness-native files.
- **There are no meta-tool semantics.** The SDKs do not implement the agent-driven lazy materialization of the MCP meta-tools. A programmatic consumer knows which artifacts it wants and does not need an LLM-mediated browse interface. A consumer that wants lazy loading calls `load_artifact` lazily in its own code.
- **There is no content cache.** The consumer is responsible for any caching it needs. [Edge cases and troubleshooting](#edge-cases-and-troubleshooting) lists how the cache modes behave.

---

## Install the SDK

| SDK | Install | Import | Use for |
|:--|:--|:--|:--|
| `podium-py` | `pip install 'podium-sdk[verify,attest]'` | `from podium import …` | Python orchestrators, LangChain consumers, OpenAI Assistants integrations, build and eval pipelines, and notebooks. |
| `podium-ts` | `npm install @lennylabs/podium-sdk` | `import { Client } from "@lennylabs/podium-sdk"` | TypeScript and Node orchestrators, Bedrock Agents, custom Node-based agent runtimes, and Edge runtime integrations. |

The `verify` extra of the Python package installs the library that checks signatures, and the `attest` extra installs the Sigstore library that checks author attestations. [Verification dependencies](../signing-and-attestation/consumers/sdks#verification-dependencies) and [The Python SDK](../signing-and-attestation/consumers/sdks#the-python-sdk) explain when a client needs each.

The TypeScript package runs on Node.js 22.22.2 or later in the 22 line, 24.15.0 or later in the 24 line, or 26 or later, the releases that its optional `@sigstore` peer dependencies support. [The TypeScript SDK](../signing-and-attestation/consumers/sdks#the-typescript-sdk) lists those packages and their releases.

A registry whose signing key is an ML-DSA-87 key needs a client runtime that verifies ML-DSA-87: Node 24.15.0 or later, or Node 26, for the TypeScript package, and `cryptography` 48 or later with OpenSSL 3.5 or later for the Python package. Node 22 and earlier `cryptography` releases verify only Ed25519 keys. [Verification dependencies](../signing-and-attestation/consumers/sdks#verification-dependencies) describes the check the client runs.

---

## TypeScript differences

The examples on this page use the Python SDK. The TypeScript SDK exposes the same operations with these differences:

- Every method that calls the registry returns a `Promise`, and `materialize()` is asynchronous as well.
- `Client.fromEnv()` is asynchronous, and the constructor takes one options object, such as `new Client({ registry, token, overlayPath, verifySignatures, verifyKeys })`.
- Method names and option names are camelCase. The keyword arguments of a Python method become an options object.
- `loadArtifact` takes the version as its second positional argument, where Python takes `version=` as a keyword.
- `subscribe()` returns an async iterable, which a consumer reads with `for await`.
- Response objects keep the wire field names, such as `manifest_body`, `frontmatter`, and `total_matched`.

| Python | TypeScript |
|:--|:--|
| `Client.from_env()` | `await Client.fromEnv()` |
| `client.load_domain(path, depth)` | `client.loadDomain(path, depth)` |
| `client.search_domains(query, scope=..., top_k=...)` | `client.searchDomains(query, { scope, topK })` |
| `client.search_artifacts(query, type=..., tags=..., scope=..., top_k=..., session_id=...)` | `client.searchArtifacts(query, { type, tags, scope, topK, sessionID })` |
| `client.load_artifact(id, version=..., session_id=..., layer=...)` | `client.loadArtifact(id, version, { sessionID, layer })` |
| `client.load_artifacts(ids, session_id=..., version_pins=..., layer_pins=...)` | `client.loadArtifacts(ids, { sessionID, versionPins, layerPins })` |
| `artifact.materialize(to=..., harness="none")` | `artifact.materialize(to, { harness: "none" })` |
| `client.dependents_of(id)` | `client.dependentsOf(id)` |
| `client.subscribe(event_types)` | `client.subscribe(eventTypes)` |
| `client.start_login()` and `client.finish_login(pending)` | `client.startLogin()` and `client.finishLogin(pending)` |

A `session_id` is at most 256 bytes. The registry refuses a longer one with `registry.invalid_argument`, which the client raises.

### Copies in several layers

An artifact ID can exist in several registry layers, and a load that names no layer returns the copy of the caller's serving layer, in the order [Copies of one ID in several layers](../deployment/content/layers#copies-of-one-id-in-several-layers) gives. A pinned version resolves within that copy.

- `load_artifact(id, layer="team-finance")` in Python and `loadArtifact(id, undefined, { layer: "team-finance" })` in TypeScript load the named layer's copy, and the version resolves within that copy. The client sends the raw layer ID in the `layer` query parameter. An empty value loads the serving copy.
- `load_artifacts(ids, layer_pins={...})` in Python and `loadArtifacts(ids, { layerPins })` in TypeScript map an ID to the layer of its copy, and the client sends the map as `layer_pins`. A `layer_pins` or `version_pins` key that `ids` does not list raises `RegistryError` with `registry.invalid_argument` naming the key before any request is sent.
- Every single load sends `X-Podium-Delivery-Record: 4`, and every bulk load sends `delivery_record: 4`, naming version 4, the highest delivery record version the client implements. A registry whose signing key is an Ed25519 key serves version 3, and one whose signing key is an ML-DSA-87 key serves version 4, whatever the request names. Both versions frame the layer.
- Every load and every bulk-load item refuses a version 2 record, which a registry before 0.8.0 serves, with `materialize.request_mismatch`, the constraint `delivery_record`, `served: 2`, and `required: 3`. A load that names a layer refuses a record of another layer with the constraint `layer`.
- A loaded artifact and a bulk-load item carry the serving layer, the record version, and the overridden layers. The Python fields are `layer`, `delivery_record`, and `overrides`, and `overrides` is an empty list when the response omits it. The TypeScript fields are `layer`, `deliveryRecord`, and `overrides`, and a member the response omits is `undefined`. The layer is the layer the record frames. The overridden layers lie outside the delivery record, so the delivery check does not cover them.
- A workspace overlay package replaces the registry's copy of its ID on a load that names no layer. A load that names a layer is answered by that layer's copy, and the overlay does not answer it.
- A load that the overlay answers carries the layer `overlay`, whatever the overlay directory is called, and no record version or overridden layers: in Python `delivery_record` is `0` and `overrides` is an empty list, and in TypeScript `deliveryRecord` and `overrides` are `undefined`. A bulk load reads the registry alone, and the overlay answers none of its items.

---

## Create a client

Construct a client from the environment, or pass the settings explicitly. The comments in the example list the variables and files `Client.from_env()` reads.

```python
from podium import Client

# from_env reads PODIUM_REGISTRY (falling back to defaults.registry in the
# workspace .podium/sync.local.yaml, the workspace .podium/sync.yaml, then
# ~/.podium/sync.yaml), PODIUM_IDENTITY_PROVIDER, PODIUM_OVERLAY_PATH,
# PODIUM_SESSION_TOKEN, PODIUM_CACHE_MODE, PODIUM_VERIFY_SIGNATURES,
# PODIUM_SIGNATURE_VERIFY_KEY, and PODIUM_SIGN_KEY_PATH. The direct constructor
# below reads PODIUM_OVERLAY_PATH, which an explicit overlay_path argument
# overrides, and also resolves the signature policy and key material, which
# the verify_signatures and verify_keys arguments override.
client = Client.from_env()

# Or pass explicitly:
client = Client(
    registry="https://podium.acme.com",
    identity_provider="oauth-device-code",
    overlay_path="./.podium/overlay/",   # workspace local overlay
)

# Authenticate (oauth-device-code path). login() prints the verification URL
# and the user code to stderr, then blocks until the flow completes or the
# timeout (10 minutes by default) expires.
client.login()
```

### Name the client in the usage report

The SDK names itself to the registry in the `X-Podium-Client` header on every control-plane request. A resource fetch that follows a presigned link carries no header. By default it sends the client name `sdk` and no harness, so the [usage report](../managing/usage#built-in-usage-report) counts every SDK program under `sdk` and its harness under `unknown`. Set `client_name` and `harness` to count a program's calls under its own name and the harness it serves:

```python
client = Client(
    registry="https://podium.acme.com",
    client_name="acme-evals",
    harness="cursor",
)
```

The TypeScript SDK takes the same values as `clientName` and `harness`:

```ts
const client = new Client({
  registry: "https://podium.acme.com",
  clientName: "acme-evals",
  harness: "cursor",
});
```

The client name is free-form. The registry replaces characters outside its allowed set and keeps at most 64 bytes, as [Client identification](../reference/http-api#client-identification) describes. The registry does not verify either value, and it records both in the `caller.client` member of the audit records. The constructor's `harness` only names the harness to the registry. It does not change the layout `materialize()` writes, whose own `harness` argument accepts only `none`.

### Unsupported client version

A registry can refuse an SDK release older than a minimum version, as [Client version floor](../reference/http-api#client-version-floor) describes. The refusal raises `ClientVersionUnsupported`, a subclass of `RegistryError`, so code that catches `RegistryError` also catches it. Its message is the registry's upgrade notice with control characters removed, and its `details` carries `client`, `version`, and `minimum`:

```python
from podium import ClientVersionUnsupported

try:
    client.search_artifacts("variance analysis")
except ClientVersionUnsupported as err:
    print(err)  # the upgrade notice alone
    print(err.details["minimum"])
```

In TypeScript, the rejection is a `ClientVersionUnsupported` whose `message` is the notice alone. The registry applies the minimum to the client name `sdk` only, so a program that sets `client_name` (`clientName`) to its own name is not refused. A Python pre-release or development build reports a PEP 440 version such as `0.8.0rc1`, which the registry does not compare and so admits. A TypeScript SDK used from a source checkout or through `npm link` reports `0.0.0-dev`, which is lower than every minimum, so the registry refuses it whenever `sdk` has a minimum.

### Unsupported record version

A registry of a later release can serve a delivery record version that this SDK release does not implement. The load then raises `RecordVersionUnsupported`, a subclass of `RegistryError` with the code `materialize.record_version_unsupported`, before the SDK reads any other member of the record. Its message and its string form in Python, and its `message` in TypeScript, are the upgrade notice alone. Its `details` carry `served`, the served version, and `implemented`, the highest version the SDK implements, and it is not retryable. A bulk-load item that carries such a record is returned with `status: "error"` and the same error. The refusal reaches a program that sets its own `client_name`, which the client version floor does not refuse. [Later record versions](../reference/http-api#later-record-versions) describes the rule.

### Cryptography profile

Both SDKs read `PODIUM_CRYPTO_PROFILE` and `PODIUM_CRYPTO_EXCEPTIONS` from the process environment at construction, as [Cryptography profile](../reference/configuration#cryptography-profile) describes for the other processes. A profile other than `default` and `cnsa2`, the empty string included, fails construction with `config.invalid`. The SDKs read the entries of their own surfaces, `registry-client`, `identity`, `objectstore`, `sigstore`, `signing`, `content-pin`, and `attestation`, and ignore every other entry. A `:cnsa1` entry on `registry-client`, `identity`, `objectstore`, or `sigstore` fails construction with `config.invalid`, because an SDK cannot restrict the TLS of its runtime to CNSA 1.0, and `attestation:cnsa1` is accepted.

Under `cnsa2`, an SDK refuses every TLS connection on a surface without an entry:

- Construction fails with `config.crypto_profile_violation` when the registry URL uses `https` and `registry-client` has no entry.
- A request to an `https` URL on a surface without an entry, such as a discovered identity endpoint (`identity`), a presigned URL or a `manifest_body_url` on an origin other than the registry's (`objectstore`), a Python trusted root refresh (`sigstore`), or the target of a redirect, is refused with `materialize.crypto_profile_violation` before it is sent. A presigned URL on the registry's own origin, such as the filesystem backend's `/objects` route, is on `registry-client`. So is a request through an `https://` proxy on such a surface. A plain-HTTP URL needs no entry.
- The SDK follows redirects itself and checks each hop. A redirect target keeps the surface of the request. Credentials and cookies are dropped when the origin or the scheme changes. A 303, and a 301 or 302 to a POST, become a GET without a body, and a 307 or 308 keeps the method and the body. A redirect from `https` to `http`, a cross-origin 307 or 308 of a request with a body, and a chain past 20 redirects are refused.
- A caller-supplied fetch function, the TypeScript `fetcher` and the Python `opener` and `fetch` arguments, is refused with `config.crypto_profile_violation` unless every surface it serves has an entry. The Python SDK sends every other request through an opener of its own, so an opener installed with `urllib.request.install_opener` does not apply. The TypeScript SDK sends its requests through `node:http` and `node:https` instead of the global `fetch`.
- The TypeScript SDK treats Node's environment-proxy mode as on when `NODE_USE_ENV_PROXY` holds a value other than empty and `0`, or the text `--use-env-proxy` appears anywhere in a Node argument or in `NODE_OPTIONS` after each `_` is replaced with `-`, so a form with a value, with quotes, or with underscores, such as `--use-env-proxy=true`, `"--use-env-proxy"`, or `--use_env_proxy`, counts. The SDK can treat the mode as on when Node leaves it off, and then refuses construction rather than admit a proxy whose TLS it cannot restrict. While the mode is on, construction fails with `config.crypto_profile_violation` when any of `https_proxy`, `HTTPS_PROXY`, `http_proxy`, and `HTTP_PROXY` names an `https://` proxy.
- Before each request on a surface without a bare entry, the TypeScript SDK checks that the global agent of `node:http` or `node:https` that the request would use is Node's own, and refuses the request with `materialize.crypto_profile_violation` when it is not. An agent that a proxy library such as `global-agent` installs fails the check, as does Node's agent with a replaced `createConnection` or `addRequest`, because such an agent can send the request through a proxy the SDK did not check. Use Node's environment-proxy mode with an `http://` proxy instead, or add a bare entry for the surface. A library that wraps the request functions of `node:http`, as monitoring agents do, passes the check.
- A client whose signature policy is above `never` refuses an Ed25519 key in its key set with `config.crypto_profile_violation`, and a version 3 delivery record with `materialize.crypto_profile_violation`, unless `signing` has an entry. A `sha256:` content pin in `load_artifact` or in the version pins of a bulk load is refused before the request unless `content-pin` has an entry; pin the version with its `sha384:` content digest. A policy file that names a signer the profile refuses fails the client where it loads the policy, and the attestation check applies the profile to each bundle, as [Attestation policy](../signing-and-attestation/consumers/attestation-policy#cryptography-profile) describes.

Under `default`, each SDK keeps its library's transport and redirect handling.

---

## Authenticate

Custom identity providers register through the same interface as the MCP server's. Most consumers use one of the built-in providers.

| Provider | How it works | Use for |
|:--|:--|:--|
| `oauth-device-code` | `Client.login()` runs the device-code flow, prints the verification URL and the user code to stderr, and keeps the returned access token on the client instance for the life of the client. The SDK does not persist the token. `Client.start_login()` and `Client.finish_login()` split the same flow, as [Non-blocking login](#non-blocking-login) describes. | Interactive programs and notebooks. |
| `injected-session-token` | The runtime issues a signed JWT, and the client sends it on every request. | Managed agent runtimes, such as Bedrock Agents, OpenAI Assistants, and custom orchestrators, where the runtime issues credentials per session. |

The SDK does not persist the token. `podium login` stores its token in the OS keychain.

### Session tokens from a managed runtime

Pass the runtime's token to the client in either of these ways:

- Construct the client with the token: `Client(registry="https://podium.acme.com", token=...)`.
- Export `PODIUM_SESSION_TOKEN` and construct the client with `Client.from_env()`.

The SDK attaches the token as the `Authorization: Bearer` credential on every request. The registry verifies the token's signature on every call.

The registry trusts a runtime's signing key only when the deployment configures it at startup. `PODIUM_RUNTIME_KEYS_PATH` names the trusted-keys file, which `podium admin runtime register --keys-file` writes.

### Non-blocking login

Use the non-blocking pair when the application shows the verification URL and the user code in its own interface. `Client.start_login()` in Python and `client.startLogin()` in TypeScript request a device code and return a pending-login handle. The start call prints nothing and does not poll.

The handle carries the following values:

- The verification URL.
- The complete verification URL, when the IdP supplies one.
- The user code.
- The code's lifetime.
- The initial poll interval.

Show the URL and the code in the application's interface, then call the finish call.

```python
import threading
from podium import Client, DeviceCodeError

client = Client(registry="https://podium.acme.com")
pending = client.start_login()
show_in_ui(pending.verification_uri, pending.user_code)

cancel = threading.Event()   # set from another thread to stop waiting
try:
    client.finish_login(pending, timeout=300, cancel=cancel)
except DeviceCodeError as err:
    report(err.reason)
```

```ts
import { Client, DeviceCodeError } from "@lennylabs/podium-sdk";

const client = new Client({ registry: "https://podium.acme.com" });
const pending = await client.startLogin();
showInUi(pending.verificationUri, pending.userCode);

const controller = new AbortController();
try {
  await client.finishLogin(pending, { timeoutMs: 300_000, signal: controller.signal });
} catch (err) {
  if (err instanceof DeviceCodeError) report(err.reason);
}
```

The finish call follows these rules:

- A handle is single-use. The first finish call consumes it whatever its outcome.
- The code's lifetime runs from the start call. A finish call on an expired handle sends no token request.
- The timeout runs from the finish call and defaults to 10 minutes. The SDK checks the timeout, the code's lifetime, and cancellation between token requests.
- Python cancels through a `threading.Event`, and TypeScript cancels through an `AbortSignal`. Python stops at the next check and does not interrupt a token request in flight.
- On success, the finish call stores the access token on the client it was called on. Finish a handle on the client that started it.
- The token stays in memory for the life of the client. The SDK neither persists nor refreshes it.
- Until a finish call succeeds, the client sends anonymous requests and sees public visibility only.

A failed finish call raises `DeviceCodeError`, and its `reason` names the cause:

| `reason` | Cause |
|:--|:--|
| `denied` | The IdP reports that the user denied the request. |
| `expired` | The code's lifetime ran out before the flow completed. |
| `timeout` | The finish call's timeout elapsed. |
| `cancelled` | The `threading.Event` was set or the `AbortSignal` fired. |
| `consumed` | An earlier finish call already used the handle. |
| `failed` | Discovery, device authorization, or transport failed, or the IdP returned an unrecognized error. |

The access token expires after 15 minutes by default. Requests then fail with `auth.token_expired`. Run the pair or `login()` again to obtain a new token.

`client.login()` runs both calls, prints the URL and the code to stderr, and blocks until the flow ends.

---

## Discover artifacts

The client exposes the discovery operations of the registry: browsing a domain, searching domains, and searching artifacts with filters. A search with a scope and no query lists the artifacts in a domain.

```python
# Browse hierarchically
domains = client.load_domain("finance/close-reporting")

# Find candidate domains by query
candidates = client.search_domains("vendor payments", top_k=5)

# Find artifacts by query, with filters
results = client.search_artifacts(
    "variance analysis",
    type="skill",
    tags=["finance", "close"],
    scope="finance/close-reporting",
    top_k=10,
    session_id=session_id,
)

# Browse: no query, scope only — list artifacts in a domain
browse = client.search_artifacts(scope="finance/ap", top_k=50)
print(f"showing {len(browse.results)} of {browse.total_matched}")

# Type-specific lookups
agents = client.search_artifacts("payment workflow", type="agent")
skills = client.search_artifacts("style guide", type="skill")
mcp_servers = client.search_artifacts(type="mcp-server")
```

Each search result carries `layer`, the serving layer of the result, which is `overlay` for every result whose ID the workspace overlay holds, and which is `""` in Python and absent in TypeScript when the registry names no layer, as for a row an earlier release stored with no layer or a registry before 0.8.0. A result whose ID the overlay holds describes the overlay's copy, whether or not the overlay's text matches the query. Each `load_domain` notable entry that the overlay serves carries `layer: "overlay"`. Each search result also carries `attestation_outcome`, the outcome the registry serves for the result's version, as the registry sends it: a mapping in Python and an object in TypeScript with `outcome`, `failure` on a failed outcome, and `evaluated_at`. It is `None` in Python and absent in TypeScript for a version the registry has not evaluated and for a workspace-overlay hit. The registry asserts the value, and the SDK checks attestations at load under the consumer attestation policy it is configured with. See [Attestation outcome of a listed artifact](../reference/http-api#attestation-outcome-of-a-listed-artifact).

The same operations are available to shell pipelines as read-only CLI commands: `podium search`, `podium domain show`, `podium domain search`, and `podium artifact show`. See [Reference → CLI](../reference/cli).

---

## Load and materialize an artifact

Load an artifact to read it in memory, then call `materialize()` to write it to disk.

```python
# Load an artifact's manifest in memory
artifact = client.load_artifact("finance/close-reporting/run-variance-analysis")
print(artifact.manifest_body)

# Write the artifact to disk in the canonical layout
artifact.materialize(to="./artifacts/")
```

### What `load_artifact` returns

`load_artifact` returns the manifest body and the bundled resources that travel inline. A resource that travels by URL arrives as a reference, which `materialize()` fetches. [Resource transport](handling-artifact-responses#resource-transport) states which resources take each route. A manifest that travels by URL is fetched during `load_artifact`, so `artifact.manifest_body` is populated whatever the manifest's size. [Inline content and materialized files](handling-artifact-responses#inline-content-and-materialized-files) describes the model both consumer paths share.

The response also carries manifest fields beyond the prose body, such as hints, the sandbox profile, runtime requirements, MCP server registrations, and dependency edges. [Handling artifact responses](handling-artifact-responses) describes each field and what the consumer does with it.

### What `materialize()` writes

`materialize(to=...)` writes the canonical layout under `<to>/<id>/` and fetches each referenced resource. The layout contains the following files:

- `SKILL.md`, for a skill.
- `ARTIFACT.md`, unless the registry synthesized it (see below).
- Each bundled resource, at its package-relative path.

The registry synthesizes an `ARTIFACT.md` for a skill that has none. `materialize()` does not write that synthesized document, and it also skips an authored file that is byte-identical to it. Such a skill materializes as a plain Agent Skills directory.

The `harness` argument of `materialize()` accepts only `none`. Any other value raises an argument error before a file is written: `ValueError` in Python and `Error` in TypeScript.

`materialize()` refuses an artifact whose canonical ID or resource path has a segment that names `.git`, such as `.git`, `.GIT`, or the NTFS short name `GIT~1`, because a written `.git/config` can set a command that Git runs. It raises `MaterializeError` before it fetches a resource or writes a file. The SDKs also skip a workspace overlay that holds a package whose canonical ID has a segment that names `.git` or `.podium`, with a warning that names the overlay path: a `RuntimeWarning` in Python and a process warning in TypeScript.

---

## Load artifacts in bulk

`load_artifact` loads one ID at a time. `load_artifacts` loads a known set in one HTTP request, with one auth check, one visibility composition pass, and one transactional snapshot. Eval harnesses, batch workflows, and custom orchestrators use it to fetch their working set up front.

```python
artifacts = client.load_artifacts(
    ids=[
        "finance/close-reporting/run-variance-analysis",
        "finance/close-reporting/policy-doc",
        "finance/ap/pay-invoice",
    ],
    session_id=session_id,        # honors the same `latest`-resolution semantics
)

for result in artifacts:
    if result.status == "ok":
        result.materialize(to="./artifacts/")
    else:
        log.warning("skip %s: %s", result.id, result.error.code)
```

The bulk call behaves as follows:

- A request carries at most 50 IDs. The SDK splits a larger set into 50-ID chunks transparently.
- Each item carries its own status, and a partial failure does not fail the batch.
- Visibility is identical to `load_artifact`. An item the caller cannot see comes back as `status: "error"` with `visibility.denied`, which reveals nothing about whether the artifact exists in a hidden layer.
- Each item counts as one load against the tenant's materialization rate.

The bulk endpoint is not an MCP meta-tool. Bulk loading serves programmatic runtimes and does not belong in an agent's tool list.

---

## Subscribe to change events

Long-running consumers, such as sync watchers and downstream rebuild triggers, subscribe to registry change events:

```python
for event in client.subscribe(["artifact.published", "artifact.deprecated"]):
    handle_event(event)
```

The subscription delivers only the events whose layer the client's identity can see. For artifact and domain events, the client's path-scoped OAuth scopes narrow the set further.

The iteration yields every line of the stream, including the `_heartbeat` keepalive and the `_resync` line, and it ends when the connection ends. The SDKs do not reconnect. Each change event carries an `id`, and a consumer resumes by calling `subscribe` again with `after` set to the last `id` it received, on any registry replica. A `_resync` line means the registry no longer holds that event, so events after it can be missing and the consumer re-reads the state it follows:

```python
import time

from podium import RegistryError

last_id = None
while True:
    try:
        for event in client.subscribe(["artifact.published"], after=last_id):
            if event["event"] == "_resync":
                rebuild_from_catalog()
            elif "id" in event:
                handle_event(event)
                last_id = event["id"]
    except RegistryError:
        time.sleep(5)
    time.sleep(1)
```

In TypeScript, pass the cursor as `client.subscribe(["artifact.published"], { after: lastId })`.

Outbound webhooks carry the same event types to the receivers of the event's tenant, which a tenant admin configures. Within that tenant, a receiver's event filter is the only narrowing applied to it.

---

## Find dependent artifacts

`dependents_of()` returns the artifacts that depend on a given artifact through `delegates_to:` or `mcpServers:` references. Use it for impact analysis before deprecating an artifact, or to build a "what breaks if I change this?" check.

```python
deps = client.dependents_of("finance/ap/pay-invoice")
```

Dependency edges key on the unpinned canonical ID. Pass the ID without an `@version` suffix, because a query that carries one matches no edge.

---

## Patterns

### Programmatic curation (semantic discovery + scoped sync)

In this pattern, a script selects artifacts based on context and then runs `podium sync` with `--include` flags to materialize the selection. The context can be the current task, recent work, an upstream ticket, or a semantic match against a query. The script owns the discovery logic. Podium owns the materialization, which covers visibility filtering, harness adaptation, and audit. The on-disk result is reproducible from the include list.

```python
from podium import Client
import subprocess

client = Client.from_env()

# Discovery: whatever logic the team wants. Here, semantic match + a score floor.
results = client.search_artifacts(
    "month-end close OR variance analysis",
    type="skill",
    top_k=15,
)
ids = [r.id for r in results.results if r.score > 0.5]

# Materialization: hand the chosen ids to `podium sync` so the on-disk view is
# auditable and reproducible from the include list.
subprocess.run(
    [
        "podium", "sync",
        "--harness", "claude-code",
        "--target", "/Users/me/.claude/",
        *sum((["--include", artifact_id] for artifact_id in ids), []),
    ],
    check=True,
)
```

The selection logic can take other inputs. A script can read recent files in the workspace and search for related artifacts, follow `dependents_of()` from a starting artifact, or consult an external system such as a ticket tracker or a calendar. In every case, `podium sync` performs the write.

This pattern serves a catalog of thousands of artifacts when a harness needs only around 30 of them in context for a session. The script curates the set, and `podium sync` materializes it.

### Custom consumer with no harness adapter

A runtime that fits no built-in harness, such as a specialized agent framework, an internal orchestrator, or an evaluation harness, consumes the registry directly:

```python
client = Client.from_env()
artifact = client.load_artifact("evals/regression-suite/run-week-42")

# Read the manifest in memory; nothing is written until materialize().
manifest = artifact.frontmatter
body = artifact.manifest_body

# Write the canonical layout when the runtime wants files on disk:
# SKILL.md for skills, ARTIFACT.md unless the registry synthesized it,
# and bundled resources.
artifact.materialize(to="./artifacts/", harness="none")
```

Identity, visibility, layer composition, and audit are unchanged. The custom consumer is responsible for caching and for any translation into its runtime's native format.

### Eval pipeline

```python
suite = client.search_artifacts(type="eval", tags=["regression"], top_k=50)
for descriptor in suite.results:
    artifact = client.load_artifact(descriptor.id)
    artifact.materialize(to=f"./runs/{descriptor.id}/", harness="none")
    run_eval(f"./runs/{descriptor.id}/")
```

`type: eval` is an example extension type identifier (see [Artifact types → Extension types](../authoring/artifact-types)). Podium does not ship an implementation. A deployment that uses it registers the schema and lint rules through `TypeProvider`.

---

## Verify deliveries and attestations

Both SDKs recompute the delivery hash of every response, check the registry's delivery signature when a verification key is configured, and check author attestations under a consumer attestation policy, as [Verification in the SDKs](../signing-and-attestation/consumers/sdks) describes.

---

## Edge cases and troubleshooting

### Cache modes

The SDKs keep no content cache of their own, so the cache modes behave as follows:

| Cache mode | SDK behavior |
|:--|:--|
| `always-revalidate` | Fetches from the registry on every call. |
| `offline-first` | Fetches from the registry on every call. |
| `offline-only` | Raises `network.offline_cache_miss`, because there is no cached content to serve. |

### Configuration edge cases

- `PODIUM_SESSION_TOKEN_FILE` and `PODIUM_SESSION_TOKEN_ENV` are read by the MCP server and the CLI. The SDKs do not read them.
- A `verify_signatures` or `verifySignatures` argument other than `never` or `always` fails construction with `ValueError` in Python and `Error` in TypeScript.
- A `PODIUM_VERIFY_SIGNATURES` or `defaults.verify_signatures` value other than `never` or `always` fails resolution with an error that names the value and its source. The SDK never treats an invalid value as unset.
- A variable set to the empty string counts as unset.
- The default policy does not depend on whether the configured key material decodes. `PODIUM_SIGNATURE_VERIFY_KEY=not-base64` selects `always`, and the client then refuses.

### Bulk loading and the materialization rate

The tenant's materialization rate can refuse an item in a `load_artifacts` request. That item, and every item after it in the same request, comes back as `status: "error"` with `quota.materialize_rate_exceeded`, and its error carries `retryable: true`. The SDK still posts the remaining 50-ID chunks after a refusal, and their items are charged and reported on their own.

### Resources and manifests

- A manifest document above the inline cutoff is fetched during `load_artifact` and verified as the fetched bytes. The SDK returns it as text decoded as UTF-8, with each invalid sequence replaced by U+FFFD, and `materialize()` writes that text. For a document that is not valid UTF-8, the SDK's file therefore differs from the bytes `podium sync` writes.
- A batch response body that is not well-formed JSON under the verification procedure fails the whole `load_artifacts` call with `materialize.content_hash_mismatch` and returns no items.

### Troubleshooting

| Symptom | Cause | Fix |
|:--|:--|:--|
| Every signed load fails with `materialize.signature_invalid`. | A key file at the default path, `~/.podium/standalone/registry-signing.key`, is left over from an earlier standalone registry. It counts as a configured key whether or not it holds the key of the registry the client reaches, so the policy resolves to `always` with an unrelated key. | Give the client the registry's key through `verify_keys` or `PODIUM_SIGNATURE_VERIFY_KEY`, or set the policy to `never`. |
| The client fails with `config.signature_provider_unavailable` before any request. | The policy is `always` and no usable key resolves, or the Python `podium-sdk[verify]` extra is missing. | Configure a verification key, or install the SDK with `pip install 'podium-sdk[verify]'`. |
| The client fails with `config.signature_provider_unavailable`, and the message names an ML-DSA-87 key and a runtime requirement. | The key set holds an ML-DSA-87 key, and the runtime does not verify ML-DSA-87: Node 22, or `cryptography` earlier than 48. | Run the TypeScript SDK on Node 24.15.0 or later, or Node 26, or install `cryptography` 48 or later with `pip install 'cryptography>=48'`. |
| Every load fails with `materialize.signature_invalid`, and the message says the key set holds no ML-DSA-87 key or no Ed25519 key. | The registry signs under a key of the other algorithm, for example after a rotation to ML-DSA-87, and the client's key set does not hold it. | Add the key set the rotation printed to `verify_keys` or `PODIUM_SIGNATURE_VERIFY_KEY`. |
| Requests fail with `ClientVersionUnsupported`. | The registry's minimum version for the SDK is above the installed release. | Upgrade the SDK to the version in `err.details["minimum"]` or later. |
| Loads fail with `RecordVersionUnsupported`. | The registry runs a later release and served a delivery record version that the installed SDK does not implement. | Upgrade the SDK to a release that implements the version in `err.details["served"]`. |
| Requests fail with `auth.token_expired`. | The device-code access token expired. The SDK does not refresh it. | Run `login()`, or the start and finish pair, again. |
| `finish_login` fails with reason `consumed`. | A handle is single-use, and an earlier finish call used it. | Call `start_login()` again to obtain a new handle. |

---

## Related pages

- [Handling artifact responses](handling-artifact-responses): what the consumer does with each manifest field.
- [Browsing the catalog](browsing-the-catalog): the MCP meta-tools that agents use for discovery.
- [Reference → HTTP API](../reference/http-api): the registry endpoints the SDKs call.
