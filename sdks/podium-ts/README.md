# @lennylabs/podium-sdk

TypeScript client for the Podium registry.

```sh
npm install @lennylabs/podium-sdk
```

```ts
import { Client } from "@lennylabs/podium-sdk";

const client = await Client.fromEnv();
const results = await client.searchArtifacts("variance", { type: "skill" });
const artifact = await client.loadArtifact(results.results![0].id);
console.log(artifact.manifest_body);
```

The client runs the §4.7.10 delivery check on every registry-served
`loadArtifact` response and every `ok` `loadArtifacts` item (§7.6.3). It
recomputes `delivery_hash` under every policy and verifies `delivery_signature`
with the registry-managed verifier when the policy is `always`. The
`verifySignatures` option (`"never"` or `"always"`) sets the policy ahead of
`PODIUM_VERIFY_SIGNATURES` and `defaults.verify_signatures`, and the
`verifyKeys` option takes a comma-separated list of base64 public keys in place
of `PODIUM_SIGNATURE_VERIFY_KEY`, each an Ed25519 key or an ML-DSA-87 key, told
apart by length (§4.7.9). The default is `always` when a
verification key is configured, through `verifyKeys`,
`PODIUM_SIGNATURE_VERIFY_KEY`, `PODIUM_SIGN_KEY_PATH`, or a key file at
`~/.podium/standalone/registry-signing.key`, and `never` otherwise. The client
resolves the policy and keys in `Client.fromEnv()`, or before the first registry
request of a directly constructed client, and verifies through the Web Crypto
API with no added dependency. A key set that holds an ML-DSA-87 key needs Node
24.15.0 or a later Node 24 release, or Node 26 or later, because Node 22 has no
ML-DSA-87 in Web Crypto. On another runtime the client fails its resolution
with `config.signature_provider_unavailable` and a message that names the
requirement. Node 24 prints an `ExperimentalWarning` for ML-DSA-87 once per
process. A key set of Ed25519 keys alone runs on every release that `engines`
names. A registry generates an ML-DSA-87 key on its first run, so a client on
the registry's machine that reads the default key file needs Node 24.15.0 or
later; to run it on Node 22, write an Ed25519 key file with
`podium admin signing-key generate --algorithm ed25519` before the registry's
first start (§13.12).

The client reads `PODIUM_CRYPTO_PROFILE` and `PODIUM_CRYPTO_EXCEPTIONS` at
construction (§7.6.3, §13.12). Under `cnsa2` it refuses an `https` registry
URL without a `registry-client` entry, refuses each `https` request and each
request through an `https://` proxy on a surface without an entry, sends its
requests through `node:http` and `node:https` and follows redirects itself
under the §7.6.3 rules, refuses a `fetcher` unless the surfaces it serves have
entries, and refuses construction while Node's environment-proxy mode is on
and a proxy variable names an `https://` proxy. It also refuses an Ed25519 key
set, a version 3 record, a `sha256:` content pin, and a policy signer the
profile refuses, and applies the profile to each attestation bundle. Under
`default` it keeps the global `fetch`.

Every load names delivery record version 4, the highest version the client
implements, and the registry's signing key decides between version 3, which
carries an Ed25519 delivery signature, and version 4, which carries an
ML-DSA-87 one (§4.7.10). Both versions frame the serving layer, and the client
verifies each signature only under the keys of its algorithm. `loadArtifact(id, version, { layer })` loads the named layer's
copy of an ID, and `loadArtifacts(ids, { layerPins })` maps an ID to the layer
of its copy; an empty or absent value loads the copy of the caller's serving
layer. Every call refuses a version 2 record, which a registry before 0.8.0
serves, with `materialize.request_mismatch`, and a call that names a layer
refuses a record of another layer the same way.

A loaded artifact and an `ok` batch item name the copy they hold.
`deliveryRecord` is the delivery record version, `4` or `3`. `layer` is
the serving layer that the record frames, which the delivery hash covers. `overrides` lists the
visible layers below the serving layer that hold the ID, highest first, and is
`undefined` when the response omits the member. An overlay load carries none of
the three.

The client also runs the author attestation procedure of §4.7.11 and the
output ownership rule of §6.6 (§7.6.3). It refuses a requested ID that is not
well formed before any request, and a served record that does not answer its
request, under every mode. The `attestationPolicy` option sets a default mode
(`"none"`, `"warn"`, or `"require"`) and `attestationPolicyFile` names one or
more policy files, beside `PODIUM_ATTESTATION_POLICY`,
`PODIUM_ATTESTATION_POLICY_FILE`, and the `defaults.attestation` keys of the
`sync.yaml` scopes. A policy above `none` verifies Sigstore bundles with the
optional peer dependencies `@sigstore/verify`, `@sigstore/bundle`,
`@sigstore/protobuf-specs`, and `@sigstore/core`, at the exact versions
`package.json` names, which the client checks and loads on first use. The
embedded public-good root expires `PODIUM_SIGSTORE_ROOT_MAX_AGE` after the
release date that the publish job writes into `src/attest/root_date.ts`; a
checkout carries none, so its root counts as expired. These versions keep the behaviour that the
design measured: `@sigstore/verify` 4.1.4 matches a policy identity as an
unanchored regular expression, so the client passes it no identity policy and
compares the issuer, the identity, and the source and ref bindings on the raw
extensions of the leaf certificate itself. `materialize()` keeps the output
record `.podium/outputs.json` under its destination when the policy holds a
rule or a default above `none`.

`src/attest/fold_tables.ts` and `src/attest/public_good_root.ts` are
generated. Regenerate them with `node scripts/gen-fold-tables.mjs` and
`node scripts/gen-public-good-root.mjs` after the Go tables or the embedded
root change; the tests fail while a committed copy differs.

Run the tests with:

```sh
cd sdks/podium-ts
npm install
npm test
```
