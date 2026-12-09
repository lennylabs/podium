---
title: Audit and observability
nav_order: 1
description: Configure where Podium writes its audit records, scrape its Prometheus metrics, export OpenTelemetry traces, send operational notifications, and set up alerts.
---

# Audit and observability

This page describes how to get audit records, metrics, traces, and operational notifications out of a Podium registry and out of the `podium-mcp` server. It is for operators of a [single-node](../modes/single-node) or [clustered](../modes/clustered) deployment. The [local](../modes/local) deployment mode runs no registry process, so only the `podium-mcp` settings on this page apply to it.

The following table summarizes each signal, the setting that turns it on, and the section that covers it. [Alerting](#alerting) gives a starting set of Prometheus alert rules over these signals.

| Signal | Produced by | Setting | Default | Section |
|:--|:--|:--|:--|:--|
| Audit records | Registry | `PODIUM_AUDIT_LOG_PATH` | The file `~/.podium/audit.log` | [Audit log](#audit-log), [Audit destinations](#audit-destinations) |
| Audit records | `podium-mcp` | `PODIUM_AUDIT_SINK` | Off | [Record local audit from podium-mcp](#record-local-audit-from-podium-mcp) |
| Prometheus metrics | Registry | `PODIUM_METRICS`, `PODIUM_METRICS_TOKEN`, `PODIUM_METRICS_ADDR` | On, at `/metrics` on a loopback bind | [Protect the metrics endpoint](#protect-the-metrics-endpoint) |
| Prometheus metrics | `podium-mcp` | `PODIUM_MCP_METRICS_ADDR` | Off | [podium-mcp metrics](#podium-mcp-metrics) |
| Traces | Registry and `podium-mcp` | `PODIUM_TRACING` or `OTEL_EXPORTER_OTLP_ENDPOINT` | Off | [Tracing](#tracing) |
| Notifications | Registry | `PODIUM_NOTIFICATION_PROVIDER` | Off | [Notifications](#notifications) |

The [audit events reference](../../reference/audit-events) holds the record format, the event types, and the exact delivery and loss-accounting rules. This page covers configuration.

---

## Audit log

The registry and `podium-mcp` each write their own audit stream. The registry records every meta-tool read, every ingest outcome, every layer, grant, and tenant change, its read-only mode transitions, and its own audit-chain maintenance. `podium-mcp` records the meta-tool calls it serves when `PODIUM_AUDIT_SINK` enables its local stream. Records from both streams carry the W3C trace ID of the request, so a trace and its audit records can be joined. [Event types](../../reference/audit-events#event-types) lists every event.

Each record is one JSON object. It names the event type, the time, the caller, the target, and the tenant, as [Record format](../../reference/audit-events#record-format) describes.

### Hash chain

Every record carries a `hash` and a `prev_hash`. The `hash` is the digest of the record's body chained to the `hash` of the record before it, and `prev_hash` holds that earlier `hash`. A deleted record that a later record links to therefore leaves a gap that a verifier detects. The digest is SHA-384 in a version 2 record, which a deployment first started on 0.9.0 or later writes, and SHA-256 in a version 1 record, which an upgraded deployment writes until `PODIUM_AUDIT_SCHEMA=2` moves it. [Schema versions](../../reference/audit-events#schema-versions) describes how a deployment's version is set.

Each process chains its own records. Registry replicas do not share a chain, and each `podium-mcp` process chains its own local records. A receiver that collects several processes holds one chain per process.

The registry checks the chain on a schedule when its stream lists a file destination:

- **Verification.** The registry verifies the file every `PODIUM_AUDIT_VERIFY_INTERVAL_SECONDS` seconds, 3600 by default. `0` disables it. A gap logs the line `audit integrity ALERT` and records an `audit.gap_detected` event. A version 1 record that chains from a version 2 record, which a `podium-mcp`, `podium` CLI, or registry of a release before 0.9.0 appends to a shared file, logs a warning and records one `audit.version_regressed` event per such record. It is not a gap, and the remedy is to upgrade every Podium binary that writes the file and point the destination at a new file.
- **Local chain-head anchoring.** When `PODIUM_AUDIT_ANCHOR_INTERVAL_SECONDS` is above `0`, the registry signs the chain head at that interval with a dedicated anchor key and appends an `audit.anchored` event. A failed periodic attempt records `audit.anchor_failed`. The default is `0`, which disables anchoring.
- **Anchor key.** `PODIUM_AUDIT_SIGNING_KEY_PATH` names the anchor key file, `~/.podium/standalone/audit.key` by default. The file uses the format of the registry signing key file and holds an Ed25519 key or an ML-DSA-87 key. When anchoring runs and the file is absent, the registry generates an ML-DSA-87 key file; to start with an Ed25519 anchor key, write the file with `podium admin signing-key generate --algorithm ed25519` before anchoring first runs. The anchor key must be a separate keypair from the registry signing key and from each of its `verify:` keys, whatever the algorithm of each. Keep its public half, because an auditor needs it to check the anchors.

Local anchoring submits nothing to a public transparency log. When the stream lists no file destination, the registry runs neither verification nor anchoring, and the receiving system applies the [gap check](../../reference/audit-events#receiver-checks) to the records it collects.

#### What an anchor signs

Each `audit.anchored` record names the anchored chain head in `target` and carries the signature envelope, a JSON text with `key_id` and `signature` members, in `context.envelope`. The signed message is the bytes that the head's hexadecimal digits encode: 32 bytes for a 64-digit head and 48 bytes for a 96-digit head. The timestamp and the other members of the record are not signed.

An ML-DSA-87 anchor signature carries the context string `podium/audit-anchor/v1`, which no other Podium signature uses, so it cannot be taken for an artifact or delivery signature. An Ed25519 anchor signature carries no context, so a verifier that trusted one Ed25519 key for both anchors and artifacts would accept an anchor signature as an artifact signature over the same bytes. The registry refuses to start with a shared key for that reason.

#### Replace the anchor key

The anchor key is not part of the registry's verification key set and is not rotated with `podium admin signing-key rotate`. Replace it with a new key file at a path that holds no file, because `podium admin signing-key generate` refuses to overwrite one:

```bash
podium admin signing-key generate --algorithm ml-dsa-87 --key-file /var/lib/podium/audit-mldsa.key
```

1. Run the command above. `--algorithm ed25519` writes an Ed25519 key instead. The first line it prints is the new public key.
2. Set `PODIUM_AUDIT_SIGNING_KEY_PATH` to the new path and restart the registry.
3. Give auditors the new public key. The first anchor under the new key covers the whole chain before it.
4. Keep the previous public key, because the anchors written before the change were signed with it.

A release before 0.9.0 refuses an ML-DSA-87 anchor key at start with `config.audit_anchor_key_unavailable`. Before rolling a registry back to such a release, point `PODIUM_AUDIT_SIGNING_KEY_PATH` at an Ed25519 key file.

#### Verify an anchor with OpenSSL

An auditor checks an anchor outside Podium with OpenSSL 3.5 or later, which implements ML-DSA-87. The commands below check the last anchor of a copy of the audit file, `audit.log`, against the anchor key's ML-DSA-87 public key, the base64 text of the key file's `public:` line, saved as `public.b64`:

```bash
# The last anchor record of the audit file.
grep '"type":"audit.anchored"' audit.log | tail -n 1 > anchored.json

# The SubjectPublicKeyInfo of the raw 2592-byte ML-DSA-87 public key.
{ printf '30820a32300b060960864801650304031303820a2100' | xxd -r -p
  base64 -d < public.b64; } > public.der
openssl pkey -pubin -inform DER -in public.der -out public.pem

# The signed message and the signature.
jq -r .target anchored.json | xxd -r -p > message.bin
jq -r .context.envelope anchored.json | jq -r .signature | base64 -d > signature.bin

openssl pkeyutl -verify -pubin -inkey public.pem -rawin \
  -in message.bin -sigfile signature.bin \
  -pkeyopt context-string:podium/audit-anchor/v1
```

The command prints `Signature Verified Successfully` for a valid signature. The same signature fails under any other context string, such as `podium/artifact/v1`. For an Ed25519 anchor key, build the public key from its 32 raw bytes and verify with no context string, reusing `message.bin` and `signature.bin`:

```bash
{ printf '302a300506032b6570032100' | xxd -r -p
  base64 -d < public.b64; } > public.der
openssl pkey -pubin -inform DER -in public.der -out public.pem
openssl pkeyutl -verify -pubin -inkey public.pem -rawin \
  -in message.bin -sigfile signature.bin
```

The `private:` line of an ML-DSA-87 key file holds only the 32-byte seed. [Verify a delivery signature with OpenSSL](../../signing-and-attestation/registry/delivery-keys#verify-a-delivery-signature-with-openssl) gives the commands that read the seed-only form and confirm that it derives the `public:` line. An anchor signature covers the chain head only. Check the chain itself as [Receiver checks](../../reference/audit-events#receiver-checks) describes.

### Redaction and sampling

The registry applies redaction and sampling before it chains an event, so every destination receives the same record:

- **Manifest-declared redaction.** An artifact manifest can name fields to redact from audit records. `podium-mcp` applies the same directives to its local stream.
- **Query-text scrub.** The free text of `search_artifacts` and `search_domains` queries is scrubbed of common PII patterns (social security numbers, credit-card numbers, email addresses, and phone numbers) before it is recorded.
- **Sampling.** `PODIUM_AUDIT_SAMPLE_RATES` takes comma-separated `<event-type>=<rate>` pairs, with each rate between `0` and `1`. For example, `domain.loaded=0.1` keeps one `domain.loaded` event in ten. A sampled-out event reaches no destination. An entry that does not parse is ignored.

### Retention and erasure

Retention and erasure act on the file destination only. The system that receives a stdout, HTTP, or OTLP destination owns the retention and redaction of the records it holds.

- **Scheduled retention.** The registry runs a retention pass at start and then every `PODIUM_AUDIT_RETENTION_INTERVAL_SECONDS` seconds, 86400 (one day) by default. The pass drops events older than `PODIUM_AUDIT_RETENTION_MAX_AGE_DAYS`, 365 by default. Query text is replaced with a placeholder after 7 days and removed after 30 days. Setting either variable to `0` disables the scheduled pass.
- **Offline retention.** [`podium admin retention`](../../reference/cli#podium-admin-retention) runs a pass against a file with explicit policies.
- **Erasure.** [`podium admin erase`](../../reference/cli#podium-admin-erase) redacts a user's identity for a right-to-erasure request and records a `user.erased` event.

A retention pass or an erasure rewrites the file by renaming a new file over the old one, and closes with an event that records the superseded chain head. [Retention and erasure](../../reference/audit-events#retention-and-erasure) gives the rules for each destination.

---

## Audit destinations

A destination is a place an audit stream writes to. Each process chains every record once and writes the same chained record to every destination in its list, so every destination carries the same records with the same `hash` values. A receiver can verify the copy it holds without access to the other destinations.

Two variables hold the destination lists:

| Variable | Stream | Unset |
|:--|:--|:--|
| `PODIUM_AUDIT_LOG_PATH` | The registry's audit stream. | The file `~/.podium/audit.log` under the registry process's home directory. |
| `PODIUM_AUDIT_SINK` | The `podium-mcp` local stream. | No local stream. |

Each variable takes a comma-separated list. Each element names one destination:

| Element | Destination | Behavior |
|:--|:--|:--|
| A file path | File | Appends one JSON line per record before the audited operation continues. Retention, erasure, anchoring, and verification act on it. |
| `http://` or `https://` URL | HTTP | Sends batches of records as NDJSON `POST` requests from an in-memory queue, retried with backoff. |
| `otlp+http://` or `otlp+https://` URL | OTLP | Sends OTLP/HTTP log export requests, such as an OpenTelemetry Collector accepts, from an in-memory queue. |
| `stdout` | Stdout | Writes one JSON line per record to standard output. The registry accepts it, and `podium-mcp` refuses it. |

The following lists are valid:

```text
PODIUM_AUDIT_LOG_PATH=/var/lib/podium/audit.log,otlp+https://collector.acme.com:4318
PODIUM_AUDIT_LOG_PATH=stdout
PODIUM_AUDIT_SINK=default,https://audit.acme.com/ingest
```

A list names at most one file destination and names no destination twice, comparing URLs with the scheme and host in lowercase, a default port removed, and an empty path read as `/`. An empty element, a trailing comma, an unknown `scheme://` prefix, and a URL that carries userinfo each refuse startup with `config.audit_sink_unavailable`. [Destinations](../../reference/audit-events#destinations) gives the complete list rules.

To ship the stream to another system, list a stdout, HTTP, or OTLP destination beside the file.

> [!WARNING]
> Do not tail the audit file to ship it. Retention and erasure replace the file through a rename, so a tailer re-ships or skips records, and the records it already shipped keep their unredacted identities.

### Write to a file

The file destination is the default for the registry. It is the destination that retention, erasure, anchoring, and scheduled verification act on.

1. Choose a path on persistent storage that the registry process can create and append to.
2. Set `PODIUM_AUDIT_LOG_PATH` to that path, alone or with other destinations in the list.
3. Restart the registry.

A file the registry cannot open, or cannot open for appending, refuses startup even when it is the only destination, because the registry would otherwise run with no audit stream.

### Send records to an HTTP receiver

The HTTP destination fits a SIEM or log service that accepts newline-delimited JSON over HTTP, and a local Vector or Fluent Bit agent.

Before you start, confirm that the receiver:

- Accepts `POST` requests whose body has the media type `application/x-ndjson`, with one record per line.
- Answers a 2xx status for a batch it accepted.
- Answers 400, 413, or 422 for a batch it refuses. Podium then splits the batch in half and resends each half, and drops a single record the receiver still refuses with reason `rejected`.
- Keeps one copy of each record per `hash`, because a retried batch can deliver a record twice.

To add the destination:

1. Write each request header the receiver needs to a headers file, one `Name: value` header per line. Lines that begin with `#` and blank lines are ignored. An `Authorization: Basic` line supplies HTTP Basic authentication.

   ```text
   # /etc/podium/audit/headers
   Authorization: Bearer <receiver-token>
   ```

2. Set `PODIUM_AUDIT_HEADERS_FILE` to the path of that file.
3. When the receiver's certificate is issued by a private CA, set `PODIUM_AUDIT_TLS_CA_FILE` to a PEM bundle of that CA. The bundle replaces the system trust store.
4. When the receiver requires mutual TLS, set `PODIUM_AUDIT_TLS_CERT_FILE` and `PODIUM_AUDIT_TLS_KEY_FILE` together to the PEM client certificate and its private key.
5. Add the receiver's URL to the destination list:

   ```text
   PODIUM_AUDIT_LOG_PATH=/var/lib/podium/audit.log,https://audit.acme.com/ingest
   ```

6. Restart the registry. A setting the registry cannot use refuses startup with `config.audit_sink_unavailable`, as [Troubleshooting](#troubleshooting) describes.
7. Check delivery with the `podium_audit_queue_depth{destination="http"}` and `podium_audit_dropped_total{destination="http"}` series under [Metrics](#metrics).

Secrets come from files only. A credential in the URL refuses startup, and no log line or error includes a header value or URL userinfo. The transport settings apply to every HTTP and OTLP destination of the process.

### Send records to an OpenTelemetry Collector

The OTLP destination sends OTLP/HTTP protobuf log export requests. Elasticsearch, S3, Splunk, and Loki are reached through the collector's own exporters, which the [OpenTelemetry Collector documentation](https://opentelemetry.io/docs/collector/) lists.

1. Run a collector with the `otlp` receiver's `http` protocol enabled, on port 4318 by default.
2. Add the collector's URL to the destination list with the `otlp+` prefix, for example `otlp+http://localhost:4318`. When the URL's path is empty or `/`, Podium sends to the path `/v1/logs`.
3. Set the transport variables from [Send records to an HTTP receiver](#send-records-to-an-http-receiver) when the collector requires headers or TLS.
4. Restart the registry.
5. Confirm that log records arrive with the `service.name` resource attribute `podium-registry`, or `podium-mcp` for the local stream.

Each audit record becomes one log record. Its `body` holds the record's JSON exactly as the file destination writes the line, so a verifier can parse it as a file line. [OTLP](../../reference/audit-events#otlp) lists the field mapping.

The OTLP destination reads no `OTEL_EXPORTER_OTLP_*` variable and runs independently of `PODIUM_TRACING`. Audit export works with tracing off, and it leaves span export unchanged.

### Keep records across restarts

The HTTP and OTLP queues live in process memory, and Podium keeps no spool on disk. Records still queued when a process exits abnormally are lost. To make delivery survive a restart, point the HTTP or OTLP destination at a local collector that keeps a persistent queue.

The following OpenTelemetry Collector configuration receives the OTLP destination on port 4318 and forwards the records through a sending queue that the `file_storage` extension keeps on disk. Set the registry's list to `otlp+http://localhost:4318`, or add that element to an existing list.

```yaml
extensions:
  file_storage:
    directory: /var/lib/otelcol/queue

receivers:
  otlp:
    protocols:
      http:
        endpoint: 0.0.0.0:4318

exporters:
  otlphttp:
    endpoint: https://logs.acme.com
    sending_queue:
      enabled: true
      storage: file_storage

service:
  extensions: [file_storage]
  pipelines:
    logs:
      receivers: [otlp]
      exporters: [otlphttp]
```

A Vector disk buffer and a Fluent Bit filesystem buffer provide the same restart durability for the HTTP destination.

### Write to standard output

The stdout destination writes each record as one JSON line on the registry's standard output, for a container log pipeline. Only the registry accepts it, because the standard output of `podium-mcp` carries the MCP protocol.

- The registry writes the line before the audited operation continues. A reader of standard output that stalls therefore delays audited requests.
- The registry ignores SIGPIPE while `stdout` is listed. A reader that goes away makes the write fail, the record is counted as dropped with reason `write_error`, and the registry keeps serving.
- `stdout` cannot be combined with `PODIUM_TRACING=stdout`, because a span and an audit record could interleave within one line. The combination refuses startup with `config.audit_sink_unavailable`.

[Stdout](../../reference/audit-events#stdout) describes the ordering between the stdout write and the other destinations.

### Configure the Helm chart

The Helm chart sets `config.auditLogPath`, which renders `PODIUM_AUDIT_LOG_PATH`, to `stdout` by default. Each registry pod then writes its audit records to the container log, where the cluster's log pipeline holds them under the platform's retention and outside the reach of erasure.

To change the default, set `config.auditLogPath` to one of the following, or to a comma-separated list that joins one of them to `stdout`:

- A file path on a writable volume, to keep a file destination.
- An `http(s)` URL, to send records to an HTTP receiver.
- An `otlp+http(s)` URL, to send records to a collector.

With the `stdout` default, or any list without a file destination, the registry runs no local chain-head anchoring and no scheduled verification. The receiving system then applies the `prev_hash` check to the shipped stream, as [Receiver checks](../../reference/audit-events#receiver-checks) describes.

For the HTTP and OTLP transport files, set `audit.transportSecret.name` to a Secret and list its keys in `audit.transportSecret.keys`. The chart mounts the Secret at `/etc/podium/audit` and sets the variable for each listed key:

| Key | Variable |
|:--|:--|
| `headers` | `PODIUM_AUDIT_HEADERS_FILE` |
| `ca.crt` | `PODIUM_AUDIT_TLS_CA_FILE` |
| `tls.crt` | `PODIUM_AUDIT_TLS_CERT_FILE` |
| `tls.key` | `PODIUM_AUDIT_TLS_KEY_FILE` |

List `tls.crt` and `tls.key` together or not at all. [Helm chart reference](../modes/helm-chart) covers the chart values in context.

### Record local audit from podium-mcp

`podium-mcp` writes a separate local stream of the meta-tool calls it serves. The stream is off until `PODIUM_AUDIT_SINK` is set. The `--audit-sink` flag and the `audit-sink` config-file key take the same list.

| `PODIUM_AUDIT_SINK` value | Result |
|:--|:--|
| Unset | No local stream. The registry still records each call that reaches it. |
| Empty, or `default` | The file `~/.podium/audit.log`. |
| A list | The listed file, HTTP, and OTLP destinations. `default` can appear in the list. |

The default file is user-wide, with one file across all workspaces, and every `podium-mcp` process on the machine appends to it. For per-project scoping, point the variable at a file in the workspace, such as `.podium/audit.log`. A relative path resolves against the directory the harness starts `podium-mcp` in, which the [harness reference](../../consuming/configure-your-harness#harness-reference) gives for the harnesses it covers.

`podium-mcp` reads the transport and queue variables only when `PODIUM_AUDIT_SINK` is set. It refuses `stdout` with `config.audit_sink_unavailable`. Its delivery metrics are served on the address that `PODIUM_MCP_METRICS_ADDR` names.

### Queue bound and dropped records

Each HTTP and OTLP destination has its own in-memory queue. An audited operation never waits for, or fails because of, an HTTP or OTLP receiver.

- `PODIUM_AUDIT_QUEUE_MAX_BYTES` bounds each queue in bytes of serialized records. The default is 67108864 (64 MiB).
- The sender sends a batch at 500 records or 1 MiB, and at least once per second while records are queued.
- A receiver that refuses or does not answer holds records in the queue. Once the queue is full, new records are dropped with reason `queue_full`.

Every record that does not reach a destination is counted in `podium_audit_dropped_total{destination,reason}` with one of these reasons:

| Reason | Meaning |
|:--|:--|
| `write_error` | A write to standard output failed, or the file write that would have chained the record failed. |
| `rejected` | The record is larger than 1 MiB, or the receiver refused it on its own. |
| `queue_full` | The record did not fit in the destination's queue. |
| `shutdown` | The record was still queued when the shutdown flush ended. |

Dropped records are also logged, whether or not metrics are enabled, in at most one line per destination and reason per minute. A failed file write is also reported to the operation that raised the event. [Loss accounting](../../reference/audit-events#loss-accounting) gives the exact conditions and the cases that are not counted.

### Shutdown flush

A process flushes its HTTP and OTLP queues once while it ends. The flush sends the queued records in chain order for up to 5 seconds and drops the rest with reason `shutdown`.

- **Registry.** The first SIGINT or SIGTERM starts the drain delay, `PODIUM_SHUTDOWN_DRAIN_DELAY`, during which the registry keeps serving. When the delay ends, the registry stops new connections, drains requests in flight for up to `PODIUM_SHUTDOWN_TIMEOUT`, 15 seconds by default, and then flushes. A second SIGINT or SIGTERM ends the process at once with exit status 128 plus the signal number, and the records still queued are lost without being counted.
- **`podium-mcp`.** The server flushes when its standard input closes and when it receives SIGINT or SIGTERM, and then exits with status 0.

SIGKILL, a crash, and other forced terminations skip the flush. [Shutdown](../../reference/audit-events#shutdown) gives the complete rules.

---

## Metrics

The registry serves Prometheus metrics at `/metrics` by default, under the protection rule in [Protect the metrics endpoint](#protect-the-metrics-endpoint). Set `PODIUM_METRICS=false` to remove the endpoint.

`podium-mcp` is a stdio process with no listener of its own. It serves metrics only when `PODIUM_MCP_METRICS_ADDR`, the `--metrics-addr` flag, or the `metrics-addr` config-file key names a bind address, such as `127.0.0.1:9090`.

The repository holds a reference Grafana dashboard at `deploy/grafana-dashboard.json`.

### Protect the metrics endpoint

The registry's metrics count activity in every tenant and every layer, including layers a given caller cannot see, so the registry does not serve them to every caller of its API. Two environment variables control where `/metrics` is served and who can read it:

| Variable | Effect |
|:--|:--|
| `PODIUM_METRICS_TOKEN` | A bearer token of at least 32 characters with no whitespace. `/metrics` answers only a request that carries `Authorization: Bearer <token>`, and refuses every other request with `403 auth.forbidden`. |
| `PODIUM_METRICS_ADDR` | A `host:port` address for a separate listener that serves `/metrics` and no other route. The main listener then serves no `/metrics`. The token applies on this listener when it is set, and an address that is not a loopback address requires it. |

With neither variable set, the main listener serves `/metrics` only when it binds a loopback address and the configuration declares no proxy in front of the registry. `PODIUM_IDENTITY_PROVIDER=trusted-headers`, `PODIUM_IDENTITY_PROVIDER=external`, and a set `PODIUM_TRUSTED_PROXY_SECRET` each declare one, because that proxy reaches the loopback bind and forwards `/metrics` to every client it admits. On any other bind, such as `0.0.0.0:8080` in a container, and behind a declared proxy, the registry serves no `/metrics` and logs a line at startup that names both variables.

A reverse proxy in the registry's network namespace that the configuration does not declare, such as a TLS proxy in front of a registry that verifies OIDC tokens itself, also forwards `/metrics` from the loopback bind. In that deployment, set `PODIUM_METRICS_TOKEN`, or have the proxy refuse the `/metrics` path. The registry's network namespace holds the processes that share its loopback interface. For a registry that runs directly on a host, those are the host's processes, apart from those in a container with its own network namespace. For a registry in a Kubernetes pod with its own network namespace, they are the containers of that pod, such as a sidecar. A registry in a pod with `hostNetwork: true`, or in a container started with the host network, such as `docker run --network host`, shares the host's network namespace, so every process in that namespace reaches its loopback bind. The Helm chart does not set `hostNetwork`. A process on the same host in another network namespace, such as a proxy outside a registry container that has its own network namespace, does not reach the loopback bind.

A token that is too short or holds whitespace, an address that is not `host:port`, and a non-loopback `PODIUM_METRICS_ADDR` without `PODIUM_METRICS_TOKEN` refuse the start with `config.invalid`. An address the registry cannot bind also refuses the start.

To scrape with a token, store it in a file that Prometheus reads and reference the file from the scrape configuration:

```yaml
scrape_configs:
  - job_name: podium
    authorization:
      type: Bearer
      credentials_file: /etc/prometheus/podium-metrics-token
    static_configs:
      - targets: ["podium.internal:8080"]
```

To scrape a separate listener instead, set `PODIUM_METRICS_ADDR` and point the target at that port. A Prometheus in the registry's network namespace, on the same host for a registry that runs directly on it or as a sidecar in the registry's pod, scrapes `PODIUM_METRICS_ADDR=127.0.0.1:9090` without a token. A loopback address inside a container or a pod is reachable only from that container's or pod's network namespace. A listener that other hosts reach, such as `0.0.0.0:9090` in a Kubernetes pod, needs `PODIUM_METRICS_TOKEN` as well, because every pod of the cluster reaches the pod address. The Helm chart renders no container port, Service port, or NetworkPolicy for the separate listener, so on the chart, scrape the main port with the token or add those objects yourself.

### Registry metrics

| Metric | Type | Description |
|:--|:--|:--|
| `podium_request_duration_seconds{endpoint}` | Histogram | Latency per endpoint. |
| `podium_request_total{endpoint}` | Counter | Requests per endpoint. |
| `podium_request_errors_total{endpoint}` | Counter | Responses with a status at or above 400, per endpoint. |
| `podium_visibility_denied_total` | Counter | `load_artifact` requests and bulk-load items answered as not found, whether the ID does not exist, is held only in layers the caller cannot see, or is outside the caller's read scope. |
| `podium_cache_hits_total`, `podium_cache_misses_total` | Counter | Hits and misses on the cache of `DOMAIN.md` import-glob expansions. |
| `podium_ingest_success_total`, `podium_ingest_failure_total` | Counter | Ingest attempts that succeeded or failed. |
| `podium_layer_purge_deferred_total` | Counter | Purges the retention sweep deferred because vectors could not be deleted: the purge of an expired unregistered layer, the purge of a tenant's expired removed versions, such as erased versions under a layer ID registered again, or the deletion of a layer ID's vectors that a registration over an unregistered ID runs first. It carries no labels; the `layer.purge_deferred` audit event names the tenant and the layer, and its `purge` field says which purge was deferred. Only the replica that claimed a sweep counts the sweep's deferrals, so sum the counter across replicas. |
| `podium_vector_outbox_depth` | Gauge | Pending rows in the external-vector-backend outbox. A row held for an unregistered layer, which waits for a restore or the purge, is not counted. |
| `podium_audit_queue_depth{destination}` | Gauge | Audit records queued for the `http` or `otlp` destination. |
| `podium_audit_dropped_total{destination,reason}` | Counter | Audit records dropped for the `file`, `stdout`, `http`, or `otlp` destination. |

The meta-tool endpoints carry these latency targets at p99:

| `endpoint` label | p99 target |
|:--|:--|
| `load_domain`, `search_domains`, `search_artifacts` | Under 200 ms each. |
| `load_artifact` | Under 500 ms for the manifest alone, and under 2 s when bundled resources are fetched on a cache miss. |
| `batch_load` | No target. The label covers the bulk route `/v1/artifacts:batchLoad`. |

Read the metrics as follows:

- **Error rate.** The per-endpoint error rate is `rate(podium_request_errors_total) / rate(podium_request_total)`.
- **Visibility denials.** The counter is informational. It moves alike for an ID that does not exist and for one the caller cannot see, so it carries no sign of hidden content. A sudden spike usually means a layer configuration error or a client requesting stale IDs. The `visibility.denied` audit event is recorded for both cases alike as well. To tell them apart, load the ID as a tenant admin with `as_admin=1`. That load tells whether the ID resolves now, not whether it resolved when the event was written.
- **Cache hit ratio.** The cache key combines the include and exclude patterns with a fingerprint of the caller's visible artifact-ID set. The ratio falls when ingest changes that set frequently, when callers see different subsets of the catalog, or when a domain's globs vary from request to request.
- **Ingest failures.** Flag a recent rise in `podium_ingest_failure_total`.
- **Vector outbox.** A rising depth means the drain worker is falling behind. The gauge reads 0 on a collocated backend, which uses no outbox. A row of an unregistered layer waits in the outbox for a restore or the purge; it is left out of the gauge and of `vector.outbox_lagging`, so a backlog of other rows still raises the event while it waits. Each replica publishes the depth it reads, and the event fires once per entry into the lagging state for the whole deployment.
- **Audit queue.** A depth that keeps rising means the receiver is refusing or not answering. `queue_full` drops follow once the queue reaches `PODIUM_AUDIT_QUEUE_MAX_BYTES`.

Both audit series export no series until a destination first reports a queued or dropped record. A registry whose list names only a file destination never exports `podium_audit_queue_depth`, and exports `podium_audit_dropped_total` only after a file write fails.

### podium-mcp metrics

| Metric | Type | Description |
|:--|:--|:--|
| `podium_mcp_requests_total{tool}` | Counter | Calls per meta-tool. |
| `podium_mcp_request_errors_total{tool}` | Counter | Calls per meta-tool that returned an error. |
| `podium_mcp_request_duration_seconds{tool}` | Histogram | Latency per meta-tool. |
| `podium_cache_hits_total`, `podium_cache_misses_total` | Counter | Hits and misses on the server's resolution cache. |
| `podium_audit_queue_depth{destination}`, `podium_audit_dropped_total{destination,reason}` | Gauge, Counter | Delivery of the local audit stream, with the same labels and reasons as the registry series. |

The audit series export nothing until a network destination of the local stream is first used or a file write fails.

---

## Tracing

The registry and `podium-mcp` export OpenTelemetry traces over OTLP/HTTP. Tracing is off by default.

| `PODIUM_TRACING` | Result |
|:--|:--|
| Unset | Off, unless `OTEL_EXPORTER_OTLP_ENDPOINT` or `OTEL_EXPORTER_OTLP_TRACES_ENDPOINT` is set, which turns on OTLP export. |
| `otlp` | Exports spans over OTLP/HTTP. |
| `stdout` | Writes spans to standard output for local inspection. |
| `off`, `none`, or `false` | Off, even when an `OTEL_EXPORTER_OTLP_*` endpoint is set. |

Any other value refuses startup with an error naming `PODIUM_TRACING`.

To export traces to a collector:

1. Set `PODIUM_TRACING=otlp`.
2. Set the standard OpenTelemetry exporter variables, such as `OTEL_EXPORTER_OTLP_ENDPOINT` or `OTEL_EXPORTER_OTLP_TRACES_ENDPOINT`. The exporter reads the standard `OTEL_EXPORTER_OTLP_*` environment.

   ```text
   PODIUM_TRACING=otlp
   OTEL_EXPORTER_OTLP_ENDPOINT=http://otel-collector.observability:4318
   ```

3. Restart the registry, and restart each `podium-mcp` that should export.
4. Confirm that spans arrive under the service name `podium-registry` or `podium-mcp`.

Each meta-tool call opens one root span, with child spans for the registry round trip, the object-storage fetch, adapter translation, and materialization. The registry opens a server span for each request, named by the operation.

### Trace context propagation

Both processes always install the W3C Trace Context propagator, even when export is off. With export on, `podium-mcp` sends the `traceparent` header on its registry calls, and the registry continues that trace. With export off, `podium-mcp` has no trace context to send, so it generates a trace ID for each meta-tool call and sends it in the `X-Podium-Trace-Id` header instead. That header names the ID for the audit records alone and has no effect on which registry spans are sampled. The registry takes a request's trace ID from a valid `traceparent`, otherwise from a valid `X-Podium-Trace-Id`, and otherwise generates one. The audit records of both streams carry the same trace ID in `trace_id`.

### What exported spans omit

No exported span carries a URL query component or fragment, the text of a `search_artifacts` or `search_domains` query, or a `session_id`. This applies to span names, attributes, events, links, and status descriptions.

- A span attribute that holds an `http` or `https` URL, such as `url.full`, shows the scheme, host, and path only. The signature of a presigned URL therefore stays out of the trace backend.
- A failed outbound call exports a status description that names the host and port and no URL.

---

## Notifications

The registry can send operational notifications to an operator through a notification provider. Notifications are off by default. `PODIUM_NOTIFICATION_PROVIDER` selects the provider.

| Value | Delivery |
|:--|:--|
| Unset, or `noop` | None. |
| `log` | One line per notification in the registry log. |
| `webhook` | A JSON `POST` to `PODIUM_NOTIFICATION_WEBHOOK_URL`. |
| `email`, or `smtp` | An email over SMTP. |
| `multi` | The log provider, plus the webhook provider when `PODIUM_NOTIFICATION_WEBHOOK_URL` is set, plus the email provider when `PODIUM_NOTIFICATION_SMTP_HOST` and `PODIUM_NOTIFICATION_SMTP_FROM` are set. |

The startup log names the wired provider in a `notification provider:` line. An unknown value, a `webhook` provider without a URL, and an `email` provider without a host or sender each log a warning at startup, and the registry runs with no notifier.

### Provider settings

| Variable | Provider | Meaning |
|:--|:--|:--|
| `PODIUM_NOTIFICATION_WEBHOOK_URL` | `webhook` | The URL that receives each notification. Required. |
| `PODIUM_NOTIFICATION_WEBHOOK_SECRET` | `webhook` | A key for the HMAC signatures of the request body. When set, the `X-Podium-Signature` header carries `sha256=` and the hex HMAC-SHA256, and the `X-Podium-Signature-384` header carries `sha384=` and the hex HMAC-SHA-384. A receiver verifies them as it [verifies an outbound webhook delivery](outbound-webhooks#verify-a-delivery). Under the `cnsa2` cryptography profile the request omits `X-Podium-Signature` unless `PODIUM_CRYPTO_EXCEPTIONS` holds a bare `webhooks` entry; a `webhooks:cnsa1` entry does not keep the header. When unset, the request carries neither header. |
| `PODIUM_NOTIFICATION_SMTP_HOST` | `email` | The SMTP relay host. Required. |
| `PODIUM_NOTIFICATION_SMTP_PORT` | `email` | The relay port. Default `587`. |
| `PODIUM_NOTIFICATION_SMTP_FROM` | `email` | The sender address. Required. |
| `PODIUM_NOTIFICATION_SMTP_TO` | `email` | A comma-separated list of recipient addresses. |
| `PODIUM_NOTIFICATION_SMTP_USERNAME`, `PODIUM_NOTIFICATION_SMTP_PASSWORD` | `email` | Credentials for PLAIN authentication, used when both are set. |
| `PODIUM_NOTIFICATION_SMTP_TLS` | `email` | `opportunistic` (the default) or `required`. See [STARTTLS for notification email](#starttls-for-notification-email). |

The webhook body is a JSON object with the members `severity`, `title`, `body`, `tags`, and `time`. The email subject has the form `[podium <severity>] <title>`, and the message body carries the notification body followed by one `name: value` line per tag.

### STARTTLS for notification email

`PODIUM_NOTIFICATION_SMTP_TLS` sets whether the `email` provider requires STARTTLS on its connection to the relay:

- `opportunistic`, the default, upgrades the connection with STARTTLS when the relay offers it and sends over the unencrypted connection when the relay does not.
- `required` sends a notification only over a connection that STARTTLS has upgraded. When the relay does not offer STARTTLS, the provider closes the session before it sends credentials, the sender, or a recipient, and the registry logs a `notification (email):` line, or a `notification (multi):` line under the `multi` provider, that says the relay does not offer STARTTLS.

Under either value, the relay certificate must verify for `PODIUM_NOTIFICATION_SMTP_HOST` against the system trust store, and a STARTTLS handshake that fails fails the delivery. The registry refuses to start with `config.invalid` when the variable holds any other value, including a value in another case such as `Required`, and when it holds white space alone. The empty string selects the default. The registry validates the value whichever notification provider is selected.

### What sends a notification

The registry sends a notification when a layer ingest fails, whether a manual reingest or an inbound Git webhook triggered it. The notification has severity `error`, the title `ingest failed for layer <layer-id>`, the ingest error as its body, and the tags `layer` and `tenant`. No other condition sends a notification in this release.

### Delivery

Delivery is best effort:

- Each provider makes one attempt per notification and does not retry.
- A failure, such as a webhook response at or above 400, a refused SMTP submission, a failed STARTTLS handshake, or a relay without STARTTLS under `PODIUM_NOTIFICATION_SMTP_TLS=required`, is logged as a `notification (<provider>):` line.
- A failed delivery does not change the outcome of the ingest. The reingest response carries the ingest error either way.
- The registry sends the notification before it answers the reingest request or the webhook delivery, so a slow notification target delays that response.
- The `multi` provider delivers to its providers concurrently. A failure in one does not stop the others.

Notifications are separate from the [outbound webhook receivers](outbound-webhooks#outbound-webhook-receivers) that carry catalog change events to tooling.

---

## Alerting

The following rules are a starting set, tuned for the baseline deployment that [Capacity planning](capacity#capacity-planning) describes:

```yaml
# Critical: page on-call
- alert: PodiumDown
  expr: up{job="podium-registry"} == 0
  for: 2m

- alert: PodiumLoadArtifactSLOBreached
  expr: histogram_quantile(0.99, rate(podium_request_duration_seconds_bucket{endpoint="load_artifact"}[5m])) > 0.5
  for: 5m

- alert: PodiumHighErrorRate
  expr: sum(rate(podium_request_errors_total[5m])) / sum(rate(podium_request_total[5m])) > 0.05
  for: 5m

# Warning: investigate within hours
- alert: PodiumIngestFailing
  expr: increase(podium_ingest_failure_total[1h]) > 5
  for: 15m

- alert: PodiumVectorOutboxBacklog
  expr: podium_vector_outbox_depth > 1000
  for: 10m

# Informational: review weekly
- alert: PodiumLowCacheHitRatio
  expr: sum(rate(podium_cache_hits_total[1h])) / (sum(rate(podium_cache_hits_total[1h])) + sum(rate(podium_cache_misses_total[1h]))) < 0.5
```

The chart at `deploy/helm/podium` does not carry alert rules. Add the rules to the deployment's own Prometheus rule set, and tune the thresholds to its SLOs.

For the audit stream, also alert on the following:

- Any increase in `podium_audit_dropped_total`.
- A `podium_audit_queue_depth` that keeps rising.
- The `audit integrity ALERT` log line and the `audit.gap_detected` event. Treat a gap as a security incident, as [When to escalate](troubleshooting#when-to-escalate) describes.
- The `audit.anchor_failed` event, when anchoring is on.

---

## Troubleshooting

### The process refuses to start with `config.audit_sink_unavailable`

The registry, `sign-stored-rows`, or `podium-mcp` cannot use its audit configuration. Every cause refuses startup whatever the anchoring setting. The error names the cause and the variable that holds the unusable setting. It names a destination by its scheme, host, and path, and it never includes a header value or URL userinfo.

| Cause | Fix |
|:--|:--|
| `PODIUM_AUDIT_LOG_PATH` holds an empty element, an element whose `scheme://` prefix is not `http`, `https`, `otlp+http`, or `otlp+https`, an element with one of those prefixes that does not parse as a URL or whose URL names no host, two file destinations, or an element named twice. | Correct the list. |
| A destination URL carries userinfo. | Move the credential from the URL into the `PODIUM_AUDIT_HEADERS_FILE` file. |
| `PODIUM_AUDIT_LOG_PATH` lists `stdout` while `PODIUM_TRACING=stdout` also writes spans to standard output. | Remove one of the two. |
| The registry cannot open the file destination: the path is a directory, a parent component is a regular file, the parent directory cannot be created, an existing log file cannot be read, or the home directory cannot be resolved for the default `~/.podium/audit.log`. A file the registry can read but cannot open for appending also refuses startup, even when it is the only destination. | Fix the path or its permissions. |
| `PODIUM_AUDIT_HEADERS_FILE` names a file that cannot be read, or the file holds a line without a colon, an empty name, or the name `Host`, `Content-Length`, or `Content-Type`. The error names the file and the line number. | Fix the file. |
| `PODIUM_AUDIT_TLS_CA_FILE` names a file that cannot be read or holds no certificate. | Fix the bundle. |
| Only one of `PODIUM_AUDIT_TLS_CERT_FILE` and `PODIUM_AUDIT_TLS_KEY_FILE` is set, or the pair cannot be loaded. | Set both to a matching pair, or neither. |
| `PODIUM_AUDIT_QUEUE_MAX_BYTES` is not empty and is not a positive base-10 integer. | Correct the value. |

`podium-mcp` refuses with the same code, naming `PODIUM_AUDIT_SINK` or the transport variable, when `PODIUM_AUDIT_SINK` lists `stdout`, names a list these rules do not admit, or names a file destination that cannot be opened or cannot be opened for appending. It also refuses when a transport or queue variable refuses its value while `PODIUM_AUDIT_SINK` is set.

### The registry refuses to start with `config.audit_anchor_key_unavailable`

This refusal applies only when `PODIUM_AUDIT_ANCHOR_INTERVAL_SECONDS` is above `0` and the registry stream lists a file destination.

- **Cause.** The key file at `PODIUM_AUDIT_SIGNING_KEY_PATH` exists and cannot be read, lacks a `private:` line, or does not decode, or the registry cannot generate it. A release before 0.9.0 also refuses an anchor key file that holds an ML-DSA-87 key.
- **Fix.** Restore the file, or move it aside so the registry generates a new keypair. Keep the old public key, because anchors written before the change were signed with it and anyone who checks them needs it.

### The registry refuses to start with `config.audit_anchor_key_shared`

- **Cause.** The anchor key is also the registry signing key or one of its `verify:` keys, or `PODIUM_AUDIT_SIGNING_KEY_PATH` names the `PODIUM_SIGN_KEY_PATH` file itself. The registry refuses a shared key of either algorithm. An Ed25519 anchor signature carries no context string, so an external verifier that trusts one key for both purposes would accept an anchor signature as an artifact signature.
- **Fix.** Generate a separate keypair for `PODIUM_AUDIT_SIGNING_KEY_PATH`, as [Replace the anchor key](#replace-the-anchor-key) describes.

### The audit queue keeps growing

- **Cause.** The HTTP or OTLP receiver refuses batches or does not answer. A persistent retryable failure drops nothing by itself. It holds the queue until `queue_full` drops begin, and a rate-limited log line reports it.
- **Fix.** Check the receiver's availability and the transport settings. Each request times out after 10 seconds and follows no redirect, so a receiver that answers with a 3xx status is retried until the queue fills.

---

## Related pages

- [Audit events](../../reference/audit-events): the record format, event types, and delivery rules.
- [Capacity and availability](capacity): the baseline deployment the alert thresholds assume, and read-only mode.
- [Troubleshooting](troubleshooting): symptoms and error codes across the registry, and when to escalate.
- [Configuration](../../reference/configuration#audit): every audit key and environment variable, with its default.
