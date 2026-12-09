---
title: CNSA 2.0 profile
nav_order: 10
description: "Run Podium under the CNSA 2.0 cryptography profile: what the profile covers, the steps before and while enabling it, configuration recipes for common deployments, the TLS front end and server settings that select SecP384r1MLKEM1024 and AES-256-GCM, OpenSSL configuration for SDK processes, and the limits that external parties set today."
---

# CNSA 2.0 profile

This page describes how to run a Podium deployment under the `cnsa2` cryptography profile, which accepts only the algorithms of the NSA Commercial National Security Algorithm Suite 2.0: ML-KEM-1024 for key establishment, ML-DSA-87 for signatures, SHA-384 or SHA-512 for hashing, and AES-256 for encryption. It covers the preparation, the configuration of common deployments, the TLS settings of the servers around Podium, and the surfaces where an external party prevents CNSA 2.0 today. The settings themselves are in [Cryptography profile](../../reference/configuration#cryptography-profile) in the configuration reference.

## What the profile covers

`PODIUM_CRYPTO_PROFILE=cnsa2` makes a process refuse cryptography outside CNSA 2.0 on every surface that `PODIUM_CRYPTO_EXCEPTIONS` does not name. Each process reads its own profile: the registry, `podium-mcp`, every `podium` command, and the Python and TypeScript SDKs. The registry never sends its profile to a consumer, because consumer-side verification protects the consumer from the registry.

The profile constrains algorithms alone. Whether a connection uses TLS, whether a consumer verifies signatures, and which address the registry binds stay with their own settings. A plain-HTTP URL, `sslmode=disable`, and a consumer whose verification policy is `never` run as configured, and the posture reports each as `no cryptography`.

An exception entry names a surface, such as `identity` or `objectstore`, and admits other cryptography on that surface alone. A bare entry admits what the surface does under `default`, and a `:cnsa1` entry admits the CNSA 1.0 algorithms (ECDSA and ECDH on P-384, RSA of at least 3072 bits, SHA-384, and AES-256) where the surface allows it. [Surfaces](../../reference/configuration#surfaces) lists every surface with the levels it takes and the hashes that the posture reports as fixed by a peer's protocol.

Several CNSA 2.0 algorithms apply under the `default` profile as well, from 0.9.0 on:

- A new registry generates ML-DSA-87 signing and audit anchor keys, and an existing registry rotates its Ed25519 key with [Rotate the key to ML-DSA-87](../../signing-and-attestation/registry/delivery-keys#rotate-the-key-to-ml-dsa-87).
- A deployment first started on 0.9.0 writes `audit-event.v2` records, whose hash chain uses SHA-384, as [Schema versions](../../reference/audit-events#schema-versions) describes.
- Delivery records, attestation subjects, content pins, and lock files carry SHA-384 digests.
- Outbound webhook deliveries carry `X-Podium-Signature-384` beside the SHA-256 header, as [Outbound webhooks](outbound-webhooks#verify-a-delivery) describes.
- Podium's own TLS clients offer the hybrid group `SecP384r1MLKEM1024`.
- Each release publishes an ML-DSA-87 signature over its `SHA384SUMS` file, as [Verifying a release](verifying-releases) describes.

## Before enabling the profile

Move each part of the deployment to its CNSA 2.0 form first, so the profile has as little to refuse as possible:

1. Upgrade every registry process and every consumer to 0.9.0 or later, and run each verifying SDK consumer on a runtime with ML-DSA-87, as [Verification dependencies](../../signing-and-attestation/consumers/sdks#verification-dependencies) states.
2. Rotate the registry signing key to ML-DSA-87, so the registry serves delivery record version 4, which a `cnsa2` consumer requires. Replace an Ed25519 audit anchor key with an ML-DSA-87 key.
3. Tell external audit receivers about `audit-event.v2`. Under `cnsa2` the registry writes version 2 and records the audit marker, which keeps it on version 2 after the profile is removed.
4. Replace `sha256:` content pins in artifact references and requests with `sha384:` pins.
5. Move each webhook and notification receiver to the `X-Podium-Signature-384` header. Under `cnsa2` the SHA-256 header is omitted unless `webhooks` has a bare entry.
6. Replace certificate signers and ECDSA P-256 key-based signers in trust policies with ML-DSA-87 key-based signers, or with ECDSA P-384 signers at `attestation:cnsa1`, as [Sign with an ML-DSA-87 key](../../signing-and-attestation/authors/other-environments#sign-with-an-ml-dsa-87-key) and [Retire a P-256 key](../../signing-and-attestation/authors/other-environments#retire-a-p-256-key) describe.

## Enabling the profile

1. Set `PODIUM_CRYPTO_PROFILE=cnsa2`, and set `PODIUM_CRYPTO_EXCEPTIONS` to an entry for each surface whose peer lacks CNSA 2.0 support. The recipes below give a starting list for common deployments.
2. Start the registry. When its own configuration uses cryptography the profile refuses, it refuses to start with `config.crypto_profile_violation` and one message that lists every violation with the entry that admits it, as [Startup refusal](../../reference/configuration#startup-refusal) describes. Fix each violation or add its entry.
3. Read the posture table that the registry logs at start. A line for an excepted surface that ends with `(the entry covers no startup violation)` names an entry that startup did not need. Remove such an entry when its surface is decided at startup alone, such as `signing`.
4. Remove an entry for a surface that connects to a peer only after the peer is known to support CNSA 2.0. The startup refusal cannot see a peer's TLS, so the first sign of a peer without CNSA 2.0 support is a refusal at run time, which [Refusals at use](../../reference/configuration#refusals-at-use) describes.

To leave the profile, unset `PODIUM_CRYPTO_PROFILE`. The refusals stop and the SHA-256 webhook header returns. The audit chain stays on version 2.

## Reading the posture

The registry and `podium-mcp` log one `posture:` line per surface at start, under both profiles. Under `cnsa2` each line carries a state: `cnsa2`, `excepted:cnsa1`, `excepted`, `by protocol`, `no cryptography`, or `unanchored`. The `inbound` line reads `outside Podium`, because Podium terminates no inbound TLS and cannot observe the front end that does. Under both profiles the table warns about each configured use of a 256-bit elliptic curve, such as an Ed25519 registry key or an ECDSA P-256 signer, and about a registry audit chain on version 1. [Posture](../../reference/configuration#posture) lists the states and the warnings.

## Configuration recipes

### Default deployment

A deployment that keeps the `default` profile changes no setting. A registry first started on 0.9.0 generates ML-DSA-87 keys and writes `audit-event.v2` records. An upgraded registry logs warnings about its Ed25519 key and its version 1 audit chain until its operator rotates the key and sets `PODIUM_AUDIT_SCHEMA=2`.

### Kubernetes with SaaS dependencies

A Helm chart install that uses a SaaS identity provider, S3, a managed Postgres over TLS, GitHub layers with push webhooks, and the workflow that `podium attest init` writes starts from these values:

```yaml
crypto:
  profile: cnsa2
  exceptions: identity,objectstore,postgres,git-transport,attestation,sigstore,url-probes
```

The chart renders them as `PODIUM_CRYPTO_PROFILE` and `PODIUM_CRYPTO_EXCEPTIONS`, as [Helm chart reference](../modes/helm-chart) describes. Adjust the list:

- Drop `postgres` with the bundled evaluation Postgres, which connects without TLS.
- Add `signing` while the registry still holds an Ed25519 key, and remove it after the rotation.
- Add `content-pin` while requests or artifact references use `sha256:` content pins, or while scripts run `podium sign --content-hash` or `podium verify --content-hash` with `sha256:` values.
- Add `webhooks`, `smtp`, `audit-export`, `tracing`, `embedding`, or `vector` for each of those surfaces that the deployment configures against a peer without CNSA 2.0 key exchange.
- Set `PODIUM_INGEST_OFFLINE=true` in place of `url-probes` when the registry need not check the URLs in artifact prose at ingest.

### Self-hosted dependencies

A deployment reaches the shortest exception list when its identity provider signs ML-DSA-87 tokens, its Postgres server and every other peer sit behind an OpenSSL 3.5 or later front end configured as [Selecting the CNSA groups on a server](#selecting-the-cnsa-groups-on-a-server) describes, its registry and anchor keys are ML-DSA-87 keys, and its authors sign attestations with ML-DSA-87 keys. Postgres authenticates the registry by an ML-DSA-87 client certificate, or by `scram-sha-256` password authentication, which the posture reports as `by protocol`.

Such a deployment still names `url-probes`, or sets `PODIUM_INGEST_OFFLINE=true`, when artifacts link public URLs, and names `content-pin` while it uses `sha256:` content pins. A peer that runs a Go TLS server, such as MinIO, the OpenTelemetry Collector, Caddy, or Traefik, selects AES-128-GCM, so it needs an OpenSSL front end or an entry. Every peer chain also needs a certificate authority with a P-384 key and an entry at `:cnsa1`, for the reason [Limits today](#limits-today) gives.

### Single machine

A workstation registry first started on 0.9.0 generates ML-DSA-87 keys under either profile. Under `cnsa2` it names these entries as they apply:

- `url-probes`, or it sets `PODIUM_INGEST_OFFLINE=true`;
- `content-pin` while it uses `sha256:` content pins or signs `sha256:` values;
- `objectstore` for an S3-compatible store without CNSA 2.0 TLS;
- `git-transport` for a Git host without CNSA 2.0 TLS, and always for Git over SSH.

A registry first started before 0.9.0 names `signing` until it rotates its key. Its bind and the bind guards behave as they do without the profile.

### Consumers

A `podium-mcp` or `podium sync` consumer under `cnsa2` names these entries as they apply:

- `registry-client` when its registry sits behind a front end without CNSA 2.0 support, which includes every Ingress controller built on Go, and `registry-client:cnsa1` behind a front end configured as [A CNSA 2.0 front end for the registry](#a-cnsa-20-front-end-for-the-registry) describes;
- `objectstore` for presigned fetches from a cloud object store;
- `signing` while its registry serves version 3 records and its key set holds the Ed25519 key;
- `content-pin` while it loads references with `sha256:` pins;
- `identity` when it signs in against a SaaS identity provider;
- `attestation` and `sigstore` when its attestation policy accepts certificate signers.

### SDK applications

A Python or TypeScript SDK application under `cnsa2` names a bare entry for every TLS surface it uses, whatever the peer's algorithms: `registry-client`, and `objectstore`, `identity`, and `sigstore` where it uses them. The SDKs cannot restrict the TLS of their runtime to CNSA 2.0 on one connection, so they refuse every TLS connection on a surface without an entry and refuse a `:cnsa1` entry on a TLS surface. They name `signing`, `content-pin`, and `attestation` as a consumer does. [Cryptography profile](../../consuming/custom-via-sdk#cryptography-profile) in the SDK guide lists every rule. An SDK reads both variables from the process environment, so a shell that exports them for `podium-mcp` applies them to an SDK application started from the same shell.

## TLS

### What Podium's clients offer

Under `default`, Podium's own TLS clients keep the Go defaults. They offer `X25519MLKEM768` and the CNSA hybrid group `SecP384r1MLKEM1024` among others, send key shares for `X25519MLKEM768` and `X25519`, and offer AES-128-GCM before AES-256-GCM. Under `cnsa2`, a surface without a bare entry offers TLS 1.3 alone with the groups `SecP384r1MLKEM1024` and `MLKEM1024`, plus P-384 at `:cnsa1`, and checks the negotiated session after each handshake, as [Outbound TLS](../../reference/configuration#outbound-tls) describes. A Go client always offers AES-128-GCM, so a server passes the check only when it selects `TLS_AES_256_GCM_SHA384` itself.

### Selecting the CNSA groups on a server

A server selects `SecP384r1MLKEM1024` from a Podium client under `default` when it ranks that group in a preference tier of its own, above the groups the client sent key shares for. The client then repeats its hello with a key share for the group, at the cost of one round trip. A server that lists the group first within one tier picks a group the client already sent a share for. A server selects AES-256-GCM when it offers only that TLS 1.3 cipher suite, or when it ranks it first and applies its own cipher preference.

In OpenSSL 3.5 or later, a `/` separates preference tiers in a group list. These OpenSSL configuration commands make a server select the CNSA group and cipher suite from a Podium client under either profile, and still connect a client that offers neither group:

```text
MinProtocol = TLSv1.3
Groups = SecP384r1MLKEM1024:MLKEM1024/X25519MLKEM768:X25519
Ciphersuites = TLS_AES_256_GCM_SHA384:TLS_AES_128_GCM_SHA256
Options = ServerPreference
```

A server that must accept CNSA 2.0 sessions alone sets `Groups = SecP384r1MLKEM1024:MLKEM1024` and `Ciphersuites = TLS_AES_256_GCM_SHA384`. A server for a surface at `:cnsa1` may add `P-384` to the group list. The server's leaf certificate holds an ML-DSA-87 or ECDSA P-384 key under a certificate authority whose key is ECDSA P-384, and the Podium surface that reaches it names a `:cnsa1` entry, for the reason [Limits today](#limits-today) gives.

### A CNSA 2.0 front end for the registry

The registry serves plain HTTP and terminates no TLS. A TLS front end built on OpenSSL 3.5 or later serves it with the CNSA settings, and a consumer under `cnsa2` then reaches it with a `registry-client:cnsa1` entry in place of a bare one. The `:cnsa1` level is needed while the front end's certificate authority holds a P-384 key, as [Limits today](#limits-today) describes. Place the front end beside the registry, on the same host or in the same pod, so the plaintext hop between them stays inside that host or pod. This nginx configuration, for nginx built against OpenSSL 3.5 or later, serves a registry bound to `127.0.0.1:8080`:

```text
server {
    listen 443 ssl;
    server_name podium.acme.com;

    # An ML-DSA-87 or ECDSA P-384 leaf key, issued by a certificate authority with an ECDSA P-384 key.
    ssl_certificate     /etc/podium-tls/podium.acme.com.crt;
    ssl_certificate_key /etc/podium-tls/podium.acme.com.key;

    ssl_protocols TLSv1.3;
    ssl_conf_command Groups SecP384r1MLKEM1024:MLKEM1024;
    ssl_conf_command Ciphersuites TLS_AES_256_GCM_SHA384;
    ssl_prefer_server_ciphers on;

    location / {
        proxy_pass http://127.0.0.1:8080;
        proxy_set_header Host $host;
    }
}
```

`ssl_conf_command` passes each command to OpenSSL as the configuration commands above do, so another OpenSSL-based proxy takes the same values through its own settings.

A front end that forwards remote callers to a loopback bind makes them reach the registry as a local process would. The loopback rules then no longer describe who can reach it: a registry with no identity provider, in public mode, or under `trusted-headers` without a proxy secret admits every caller that reaches a loopback bind, and the registry serves `/metrics` without a credential on a loopback bind. Configure the registry as for a non-loopback bind:

- Configure an identity provider, and do not rely on public mode or on a registry with no identity provider.
- Under `trusted-headers`, set `PODIUM_TRUSTED_PROXY_SECRET`, as [Gateway (trusted headers)](../identity/trusted-headers) describes.
- Set `PODIUM_METRICS_TOKEN`, or have the front end refuse `/metrics`, as [Protect the metrics endpoint](observability#protect-the-metrics-endpoint) describes.

A Helm chart install reaches the registry through the cluster's Ingress controller, which terminates TLS outside Podium. An Ingress controller built on OpenSSL 3.5 or later takes the same group, cipher-suite, and certificate settings. A controller built on Go, such as Traefik, cannot select AES-256-GCM, and its consumers name `registry-client`. The chart renders no front end inside the pod.

### Front ends for default deployments

A front end for a deployment that keeps the `default` profile offers `X25519MLKEM768` and `SecP384r1MLKEM1024`, with a P-384 or RSA certificate that browsers and every client accept. The settings in [Selecting the CNSA groups on a server](#selecting-the-cnsa-groups-on-a-server) that keep the classical groups in the second tier serve such clients and select the CNSA group for Podium's clients.

### Go-based servers

A TLS 1.3 server built on Go selects AES-128-GCM whenever the client offers it, and every Go client and browser offers it. A Go-based proxy therefore cannot serve a CNSA 2.0 session to a Podium client, and neither can MinIO, the OpenTelemetry Collector, Caddy, or Traefik when they terminate TLS themselves. Put an OpenSSL 3.5 or later front end in front of such a server, or name its surface in `PODIUM_CRYPTO_EXCEPTIONS`.

### SDK processes

Both SDKs use their runtime's TLS groups. Node 22.22, 24.15, and 26, and Python on OpenSSL 3.5 or later, offer `X25519MLKEM768` by default and omit `SecP384r1MLKEM1024`. Point `OPENSSL_CONF` at this file to make a Node or Python process also offer `SecP384r1MLKEM1024`:

```text
nodejs_conf = podium_tls
openssl_conf = podium_tls

[podium_tls]
ssl_conf = podium_ssl

[podium_ssl]
system_default = podium_system_default

[podium_system_default]
Groups = DEFAULT:SecP384r1MLKEM1024
```

Node reads the `nodejs_conf` section and Python reads the `openssl_conf` section, so one file serves both. The file replaces the system OpenSSL configuration for every process that reads it. The setting applies to every connection of the process, because Python cannot restrict TLS 1.3 groups or cipher suites on one connection. To restrict a Python process to CNSA 2.0 TLS as a whole, set `MinProtocol = TLSv1.3`, `Groups = SecP384r1MLKEM1024:MLKEM1024`, and `Ciphersuites = TLS_AES_256_GCM_SHA384` in the `podium_system_default` section; every TLS connection of the process then needs a peer with CNSA 2.0 support. An SDK under `cnsa2` still requires its entries, because it cannot confirm the restriction from inside the process.

## Git over SSH

No SSH library or forge offers an ML-KEM-1024 key exchange, so Git over SSH needs a bare `git-transport` entry under `cnsa2`. Without one, a declared layer whose source uses SSH refuses the start, and each fetch over SSH of a layer registered at run time fails before it connects with `ingest.source_unreachable`, with a log line that names the host and the `git-transport` surface. Key exchange with GitHub, GitLab, and Bitbucket uses the hybrid `mlkem768x25519-sha256`, so the classical part that remains is host-key authentication. The registry checks host keys against the `known_hosts` files that `SSH_KNOWN_HOSTS` names, or `~/.ssh/known_hosts` and `/etc/ssh/ssh_known_hosts` of the registry process's user, and it prefers an `ecdsa-sha2-nistp256` host key when the file lists several for a host. List only the forge's RSA host key for each forge host, checked against the fingerprints the forge publishes, or a P-384 or ML-DSA-87 host key for a self-hosted server.

## Limits today

These limits come from external parties, and an entry or a setting covers each:

- **Certificate chains.** The Go 1.27 TLS client offers no ML-DSA scheme in `signature_algorithms_cert`, and OpenSSL 3.6 then refuses to send a certificate that an ML-DSA-87 key signed. A peer with an ML-DSA-87 leaf certificate therefore needs a certificate authority whose key is ECDSA P-384 and signs with SHA-384, and the surface needs a `:cnsa1` entry. A chain made of ML-DSA-87 certificates alone does not connect.
- **Web UI sign-in.** An ML-DSA-87 access token exceeds the 4096 bytes that a browser stores for one cookie, so the browser drops the web UI session cookie of an identity provider that signs with ML-DSA-87, and the browser session stays anonymous, as [Signing key minimum](../identity/oidc/#signing-key-minimum) describes. CLI, SDK, and gateway callers send the token in a header and are not affected.
- **SaaS identity providers.** The major identity providers sign RS256 tokens with RSA-2048 keys, so a deployment that uses one names a bare `identity` entry.
- **Public TLS endpoints.** GitHub, GitLab, Bitbucket, S3, the Sigstore services, and the other public endpoints tested in December 2026 accept no `SecP384r1MLKEM1024`, so the surfaces that reach them need entries.
- **Sigstore.** Keyless signing and certificate signers on the `public-good` and `github` instances use ECDSA P-256 certificates and log keys, so a policy that accepts them needs a bare `attestation` entry, and the TLS to those services needs `sigstore`.
- **SDK TLS.** The SDKs cannot restrict TLS on one connection, as [SDK applications](#sdk-applications) describes.
- **Recorded sessions with GitHub.** A Git credential sent in a classical TLS session that an attacker records stays usable until it expires. A GitHub App installation token expires after one hour, so it limits what such a recording exposes; the registry does not refresh it, and [Rotating and removing a credential](../content/layer-sources#rotating-and-removing-a-credential) gives the rotation.
- **Release provenance.** The build provenance attestations of the release binaries, npm provenance, and PyPI attestations use Sigstore with classical keys. The release's `SHA384SUMS` carries an ML-DSA-87 signature, which [Verifying a release](verifying-releases) checks.
