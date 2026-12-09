# podium-py

Thin HTTP client for the Podium registry.

Distributed on PyPI as `podium-sdk`; the import name is `podium`:

```sh
pip install 'podium-sdk[verify,attest]'
```

```python
from podium import Client

client = Client.from_env()
results = client.search_artifacts("variance", type="skill")
artifact = client.load_artifact(results.results[0].id)
print(artifact.manifest_body)
```

The client covers the meta-tool surface (`search_artifacts`,
`load_artifact`, `load_artifacts`, `search_domains`, `load_domain`,
`dependents_of`, `preview_scope`, and `subscribe`). `Client.from_env()`
resolves the registry from `PODIUM_REGISTRY` and the `sync.yaml` scopes
(§7.5.2). `search_artifacts` and `load_artifact` merge the workspace overlay
client-side (§6.4). `client.login()` runs the `oauth-device-code` flow and
attaches the access token as the `Authorization: Bearer` credential on every
request (§6.3). `client.start_login()` returns a single-use pending handle
carrying the verification URL and the user code without printing or polling,
and `client.finish_login(handle)` polls until the flow completes and installs
the token on the client (§6.3).

The client runs the §4.7.10 delivery check on every registry-served
`load_artifact` response and every `ok` `load_artifacts` item (§7.6.3). It
recomputes `delivery_hash` under every policy and verifies `delivery_signature`
with the registry-managed verifier when the policy is `always`. The
`verify_signatures` argument (`"never"` or `"always"`) sets the policy ahead of
`PODIUM_VERIFY_SIGNATURES` and `defaults.verify_signatures`, and the
`verify_keys` argument takes a comma-separated list of base64 public keys in
place of `PODIUM_SIGNATURE_VERIFY_KEY`, each an Ed25519 key or an ML-DSA-87
key, told apart by length (§4.7.9). The default is `always` when a
verification key is configured, through `verify_keys`,
`PODIUM_SIGNATURE_VERIFY_KEY`, `PODIUM_SIGN_KEY_PATH`, or a key file at
`~/.podium/standalone/registry-signing.key`, and `never` otherwise. Signature
verification needs the `podium-sdk[verify]` extra, and a client that resolves
`always` without it raises `config.signature_provider_unavailable` at
construction. A key set that holds an ML-DSA-87 key also needs `cryptography`
48 or later built against OpenSSL 3.5 or later (`pip install
'cryptography>=48'`); on an earlier release the constructor raises
`config.signature_provider_unavailable` with a message that names the
requirement. A key set of Ed25519 keys alone works with every release the
extra admits. A registry generates an ML-DSA-87 key on its first run, so a
client on the registry's machine that reads the default key file needs
`cryptography` 48 or later; to run it on an earlier release, write an Ed25519
key file with `podium admin signing-key generate --algorithm ed25519` before
the registry's first start (§13.12).

Several layers can hold a copy of one artifact ID. `load_artifact(id,
layer="team-finance")` loads the named layer's copy, and
`load_artifacts(ids, layer_pins={"<id>": "<layer-id>"})` names the layer of an
ID's copy in a bulk load. Every load names delivery record version 4, the
highest version the client implements, and the registry's signing key decides
between version 3, signed under Ed25519, and version 4, signed under ML-DSA-87.
Both versions frame the serving layer, and the result reports it in `layer`, the record
version in `delivery_record`, and the overridden layers that the registry names
in `overrides`, which the delivery record does not cover. Every load refuses a version 2
record, which a registry before 0.8.0 serves, with `materialize.request_mismatch`,
and a load that names a layer refuses a record of another layer the same way.

The client checks author attestations under the consumer trust policy of
§4.7.11 (§7.6.3). On every registry-served record it applies the well-formed
rule and the request binding, under every mode: a requested ID such as
`GIT~1` raises `materialize.request_mismatch` before any request, and a
record that does not answer its request raises the same code. When the
requested ID resolves to `warn` or `require`, the client verifies the
record's Sigstore bundles, fetched from `GET /v1/attestations/{digest}`,
against the policy's signers and the package digest it computes from the
record. Under `require` a failure raises the §6.10 code, and under `warn` it
is raised as an `AttestationWarning`. The `attestation_policy_file` argument
names policy files and the `attestation_policy` argument sets a default mode,
beside `PODIUM_ATTESTATION_POLICY_FILE`, `PODIUM_ATTESTATION_POLICY`, and the
`defaults.attestation` block of `~/.podium/sync.yaml` and the workspace
`sync.yaml`, which the client parses with PyYAML by the rules `podium sync`
applies. Certificate signers need the `podium-sdk[attest]` extra, which
installs the Sigstore project's `sigstore` library, and an instance without a
transparency log, such as `github`, is refused at construction because that
library requires a log entry. Key-based signers need only `cryptography`.

`materialize()` keeps the output record `.podium/outputs.json` of its `to`
directory when the policy holds a rule above `none`, and refuses with
`materialize.output_conflict` an artifact whose output would replace or join
the output of an artifact under a stricter rule (§6.6.1, §6.6.2).

The client reads `PODIUM_CRYPTO_PROFILE` and `PODIUM_CRYPTO_EXCEPTIONS` at
construction (§7.6.3, §13.12). Under `cnsa2` it refuses an `https` registry
URL without a `registry-client` entry, refuses each `https` request and each
request through an `https://` proxy on a surface without an entry, follows
redirects itself under the §7.6.3 rules, sends every request through its own
opener rather than one installed with `urllib.request.install_opener`, and
refuses a caller-supplied `opener` or `fetch` unless the surfaces it serves
have entries. It also refuses an Ed25519 key set, a version 3 record, a
`sha256:` content pin, and a policy signer the profile refuses, and applies the
profile to each attestation bundle.

## Test

```sh
cd sdks/podium-py
pip install -e '.[verify,attest]'
pytest
```
