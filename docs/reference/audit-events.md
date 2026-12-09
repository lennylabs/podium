---
title: Audit events
nav_order: 5
description: Reference for the audit record format, the event types, the destination list syntax, delivery and loss accounting, receiver checks, and the OTLP and ECS field mappings.
---

# Audit events

This page is the reference for Podium's audit records: their format, the event types, and the rules that govern how each destination receives them. [Audit and observability](../deployment/operations/observability#audit-destinations) describes how to configure the destinations, with examples.

The registry and `podium-mcp` each write their own audit stream. Each process chains every event into a hash chain once and writes the chained record to every destination its configuration lists.

---

## Record format

Every destination carries a record as one JSON object with the following members.

| Member | Content |
|:--|:--|
| `type` | The event type, such as `artifact.loaded` or `layer.ingested`. [Event types](#event-types) lists them. |
| `timestamp` | The event time in RFC 3339, in UTC, with up to nine fractional-second digits and trailing zeros omitted. |
| `trace_id` | The trace ID of the request that raised the event, taken from its W3C `traceparent` or its `X-Podium-Trace-Id` header, as [Trace ID header](http-api#trace-id-header) describes. |
| `caller` | An object with `identity`, `email`, `groups`, `network`, `public_mode`, and `client`. `email` is the caller's verified email, so it is absent for a token whose `email_verified` claim is not `true`, unless the registry sets `PODIUM_ACCEPT_UNVERIFIED_EMAIL`. `network` holds `source_ip` and `forwarded_user` and appears on public-mode events. `client` holds `name`, `version`, `host`, `host_version`, `harness`, and `purpose`, as described in [Client software](#client-software). |
| `target` | The artifact, domain, layer, or user the event concerns. |
| `context` | A map of event-specific string values, such as `version` on `artifact.loaded` or `superseded_head` on a closing event. |
| `tenant` | The org ID of the tenant the event concerns. |
| `resolved_layers` | The caller's effective layer composition on a read event. |
| `result_size` | The number of results a read event returned. |
| `schema_version` | The version of this record format, `1` or `2`. [Schema versions](#schema-versions) describes both. |
| `hash` | The hash of the record's body chained to `prev_hash`: SHA-256 with 64 hexadecimal digits in a version 1 record, and SHA-384 with 96 digits in a version 2 record. |
| `prev_hash` | The `hash` of the record before this one in the same chain. |

`type`, `timestamp`, and `hash` are always present. Every other member is omitted when its value is empty, false, or zero, so the first record of a chain carries no `prev_hash`.

```json
{"type":"artifact.loaded","timestamp":"2026-11-11T14:03:22.418273Z","trace_id":"4bf92f3577b34da6a3ce929d0e0e4736","caller":{"identity":"alice","email":"alice@acme.com","groups":["platform"],"client":{"name":"mcp","version":"0.7.0","host":"claude-code","host_version":"2.1.0","harness":"claude-code"}},"target":"platform/deploy-runbook","context":{"version":"1.2.0"},"tenant":"acme","resolved_layers":["org-defaults","team-platform"],"result_size":1,"schema_version":1,"hash":"9f2c4e7a1b8d3f60c5e2a9d4b7f1038e6c2d5a9b4e7f1c3a8d6b2e0f5a9c7d41","prev_hash":"3e8b1d6f0a4c7e2b9d5f8a1c4e7b0d3f6a9c2e5b8d1f4a7c0e3b6d9f2a5c8e10"}
```

`schema_version` increments when the record's members, their meaning, or the way `hash` is computed change. A new event type leaves it unchanged.

`schema_version` is part of the hashed body, and a record that lacks it adds nothing to that body. Records written before the release that added `schema_version` therefore lack the member, keep their hashes, and still verify. They predate the schemas and fall outside them, so skip them when validating a file destination against a schema.

### Schema versions

Both versions have the members in the table above. They differ in how `hash` and `prev_hash` are computed.

| Version | `hash` | `prev_hash` | JSON Schema |
|:--|:--|:--|:--|
| `1` | SHA-256 of the body followed by `prev_hash`, 64 lowercase hexadecimal digits | 64 digits | [`audit-event.v1.schema.json`](https://raw.githubusercontent.com/lennylabs/podium/main/pkg/audit/schema/audit-event.v1.schema.json) |
| `2` | SHA-384 of the body followed by `prev_hash`, 96 lowercase hexadecimal digits | 96 digits, or 64 when the record before it is a version 1 record or has no `schema_version` | [`audit-event.v2.schema.json`](https://raw.githubusercontent.com/lennylabs/podium/main/pkg/audit/schema/audit-event.v2.schema.json) |

A receiver validates each record against the schema its `schema_version` names, and a chain verifier hashes each record under its own version. A file can hold both versions: when a registry moves to version 2, its first version 2 record links to the last version 1 record with 64 digits.

**Which version a registry writes.** A registry's version is set per deployment by the audit marker, a record named `audit-schema-2` in the metadata store's table of completed data migrations. With the marker the registry writes version 2. Without it, the registry writes version 1 unless one of the rules below moves it to version 2, and each such rule records the marker. The version only rises:

- A deployment first started on 0.9.0 or later writes version 2. Its store holds no manifest row and no data-migration record when it is first opened, so the first command that records a rollback floor in it, whether a start, `podium-server layer-keys migrate`, or `sign-stored-rows`, records the marker in the same transaction.
- A deployment upgraded from an earlier release keeps writing version 1 to every destination, the `stdout`, HTTP, and OTLP destinations included, even when it holds no artifact.
- `PODIUM_AUDIT_SCHEMA=2` and the `cnsa2` [cryptography profile](configuration#cryptography-profile) each move a registry to version 2 and record the marker, so removing the setting or the profile later keeps version 2. A rollback leaves the marker in place.
- A registry whose file destination ends with a version 2 record writes version 2 and records the marker at its start. A `podium-mcp` set to version 2 on a file it shares with a registry, such as `~/.podium/audit.log`, therefore moves that registry, with every destination of its stream, to version 2 at the registry's next start.
- A metadata store that keeps nothing across restarts, such as the in-memory test store, counts as new at every start.
- `podium admin migrate-to-standard` sets the marker on its target when the source holds it and removes it when the source does not.
- A restore of a store backup taken before the marker was recorded returns the registry to version 1, while a file destination that ends with a version 2 record keeps it on version 2.

The registry logs the version it writes at startup, in a line such as `registry start: audit records use schema version 2 (audit-event.v2)`.

**`podium-mcp`.** `podium-mcp` has no metadata store, so it writes its local stream as version 1 unless `PODIUM_AUDIT_SCHEMA=2` or the `cnsa2` profile is set or its first record chains from a version 2 record in its file destination. A local stream with no file destination returns to version 1 when the setting and the profile are removed.

**Retention and erasure.** A retention or erasure rewrite of a file re-chains every record it keeps, and its closing event, under the higher of the file's highest version and the version of the process that runs it, and sets each record's `schema_version` to that version. An offline rewrite by `podium admin erase --local` or `podium admin retention` runs as version 2 when `PODIUM_AUDIT_SCHEMA=2` or the `cnsa2` profile is set and as version 1 otherwise. A version 2 offline rewrite of a registry's file moves that registry to version 2, so run the offline commands with the registry's own settings.

**Releases before 0.9.0.** A release before 0.9.0 reads a version 2 record as a hash-chain gap, appends version 1 records after version 2 records in a file it shares, and rewrites version 2 records with SHA-256 in a retention or erasure pass, after which the file no longer verifies. Upgrade every Podium binary that writes an audit file before that file holds a version 2 record.

### Client software

`caller.client` names the client software that sent the request, as the client stated it in the `X-Podium-Client` request header. Each of its members `name`, `version`, `host`, `host_version`, `harness`, and `purpose` appears only when it is non-empty. `name` is `mcp` for `podium-mcp`, `cli` for the `podium` CLI, `sdk` for the SDKs, or a name the caller chose. `purpose` is `sync` on a request from `podium sync`, and `preview` on a search the web UI runs before the reader submits the query.

The client reports `caller.client` itself, and the registry does not verify it. The registry never uses it for authentication, visibility, quotas, or tenant selection. The registry bounds and sanitizes the value and records the result as the client reported it. Neither the query-text PII scrub nor `podium admin erase` rewrites `caller.client`, so a value a client placed in a member stays in the record after an erasure.

Read events and the events of write and administrative requests, including `user.erased`, carry `caller.client` when the request named its client. The following events carry none:

- The events the ingest pipeline raises: `artifact.published`, `artifact.deprecated`, `artifact.signed`, `domain.published`, `layer.ingested`, `layer.history_rewritten`, `layer.attestation_verified`, `layer.attestation_failed`, `layer.attestation_mark_reset` and `layer.attestation_links_downgraded` when an ingest cycle records them, and `freeze.break_glass`. These pipeline events carry no `caller.client` even when a reingest or webhook request triggered the ingest. A `layer.attestation_mark_reset` that a layer update records is raised by the layer endpoint rather than the pipeline, and it carries `caller.client` when the request named its client.
- Events raised without a request, such as the `user.erased` that `podium admin erase --local` writes.
- Events about the registry as a whole, such as `audit.anchored`. This includes the `audit.anchored` the registry appends after an erasure while it serves the erase request.

The `podium-mcp` local events carry the `caller.client` value the MCP server builds for the call, which is the value it sends to the registry. They also carry it when the call sends no registry request: a load served from the workspace overlay, or from the content cache without revalidation in the `offline-first` or `offline-only` cache mode. A cache hit that the MCP server revalidates with the registry also produces a registry `artifact.loaded` event with `caller.client`. The revalidation is a HEAD request under the default `always-revalidate` cache mode, or a conditional GET answered with 304.

A record without `caller.client` keeps the hash it had before the member existed, so a log that mixes older and newer records verifies.

---

## Event types

The registry stream records the following events. Each carries the trace ID of the request that raised it.

| Event | Recorded when |
|:--|:--|
| `domain.loaded` | A caller invoked `load_domain`. |
| `domains.searched` | A caller invoked `search_domains`. |
| `artifacts.searched` | A caller invoked `search_artifacts`. When the call returned results, `context.results` holds them in result order as a JSON array of `{artifact_id, layer}` objects encoded in the string value. A search whose `caller.client.purpose` is `preview` counts no search hit in the usage report. |
| `artifact.loaded` | A caller invoked `load_artifact`. |
| `artifact.published` | A new `(artifact_id, version)` was ingested. |
| `artifact.deprecated` | An ingested manifest set `deprecated: true`, or, for a skill, the `deprecated` value that its `SKILL.md` `metadata` and `ARTIFACT.md` resolve to is `true`, while the ingesting layer held an earlier version of the ID that was not deprecated. A version of another layer is no earlier version, so the event is decided for each layer's copy alone. |
| `artifact.signed` | An artifact version was signed. |
| `domain.published` | A `DOMAIN.md` was added or changed. |
| `layer.ingested` | A layer completed an ingest cycle. |
| `layer.history_rewritten` | A force-push or history rewrite was detected on a `git`-source layer. |
| `layer.attestation_verified` | An ingest cycle passed the layer step of its trust policy. The context carries the snapshot reference, the layer attested time, the accepted bundles with their digest, predicate type, instance, issuer, identity, log index, and attested time, the counts of matched, mismatched, and missing artifacts, and the bundles no requirement accepted with their refusal reasons. |
| `layer.attestation_failed` | An ingest cycle's layer step failed, or its trust policy was invalid. The context carries the code, the constraint, the `details`, the mode, and the snapshot reference where known. |
| `layer.attestation_mark_reset` | A reingest or a layer update reset the layer's attestation mark. The context carries the previous mark, the previous commit, the commit the reset named, and the caller. |
| `layer.attestation_links_downgraded` | A re-evaluation changed attestation links of the layer to `unverified`, because no requirement of the layer's trust policy accepts their bundles any more. The context carries the cause, `cycle` for the re-evaluation an ingest cycle runs, `policy_change` for the one a register or an update that changed the policy runs, and `start` for the one a registry start runs, and the attestation digests of the links whose change applied as a JSON array. The event of a policy change names the caller who made the change. |
| `layer.config_changed` | An admin-defined layer was added, removed, restored, or patched, the tenant's layer order changed, or a start or an ingest cycle changed the visibility of a `--layer-path` layer. The visibility change carries `action: visibility`, `cause` (`start` or `cycle`), and `visibility`, `visibility_source`, and `visibility_pending` with their earlier values under the same names suffixed `_before`. |
| `layer.user_registered` | A personal layer was registered, unregistered, patched, restored, or erased. |
| `layer.purge_deferred` | The store retention sweep deferred the purge of an expired unregistered layer, or of a tenant's expired removed or deprecated versions, because the vector backend could not delete their vectors. The `purge` field is `layer`, `removed_versions`, `deprecated_versions`, or `registration`, the last for the deletion of a layer ID's vectors that a registration over an unregistered ID runs first. The event belongs to the tenant's audit stream and names the tenant, the layer, and the reason. The reason is the backend's error with credentials removed. With several replicas, only the replica that claimed the sweep records it, so each sweep records one event per deferred purge. |
| `admin.granted` | An admin grant was added or revoked. |
| `admin.visibility_override` | An admin read a layer's contents with a visibility override for diagnostics. |
| `tenant.managed` | An operator created, updated, or deactivated a tenant. |
| `visibility.denied` | A `load_artifact` request or a bulk-load item was answered as not found, whether the ID does not exist or is not visible to the caller. The record does not tell the two apart. |
| `freeze.break_glass` | An admin used break-glass during a freeze window. |
| `user.erased` | An admin ran the erasure command. |
| `registry.read_only_entered` | The registry entered read-only mode because the Postgres primary was unreachable. |
| `registry.read_only_exited` | The registry left read-only mode because the Postgres primary was restored. |
| `vector.outbox_lagging` | The external-vector-backend outbox fell behind: its depth or the age of its oldest row reached the configured threshold. Rows held for an unregistered layer, which wait for a restore or the purge, are not counted. The lagging state belongs to the deployment and is kept in the metadata store, so one entry records one event however many replicas drain the outbox, and a replica that starts while the outbox lags records none. The outbox leaves the state, with no event, when a drain pass finds the depth and the age both below their thresholds, and the next entry records the event again. |
| `audit.anchored` | The registry signed the chain head with the anchor key. |
| `audit.anchor_failed` | A periodic anchor attempt failed. |
| `audit.gap_detected` | The scheduled verification found a hash-chain gap in the file destination. |
| `audit.version_regressed` | The scheduled verification found a version 1 record that chains from a version 2 record, which a release before 0.9.0 appends to a file it shares with a later release. `target` holds the hash of that record. The registry records one event per such record and none for a record the file already names in an earlier event, so a later pass or a restart adds none. |
| `audit.retention_enforced` | A retention pass rewrote the file destination. |

The `podium-mcp` local stream records `domain.loaded`, `domains.searched`, `artifacts.searched`, and `artifact.loaded` for the calls it serves.

Events about the registry as a whole name no tenant. These include the `audit.*` events, the read-only mode events, and `vector.outbox_lagging`. Scheduled retention never drops `audit.anchored`, `audit.anchor_failed`, `audit.gap_detected`, `audit.version_regressed`, `audit.retention_enforced`, or `user.erased`.

---

## Destinations

`PODIUM_AUDIT_LOG_PATH` lists the registry stream's destinations, and `PODIUM_AUDIT_SINK` lists the `podium-mcp` local stream's destinations. The two lists are independent. Each is a comma-separated list, and whitespace around an element is ignored. An element is one of the following:

| Element | Destination | What it writes |
|:--|:--|:--|
| A file path | File | One JSON line per record, appended to the file. |
| `http://` or `https://` URL | HTTP | `POST` requests whose body has the media type `application/x-ndjson` and holds one record per line. |
| `otlp+http://` or `otlp+https://` URL | OTLP | OTLP/HTTP protobuf log export requests, described in [OTLP](#otlp). |
| `stdout` | Stdout | One JSON line per record on the process's standard output. The registry accepts it, and `podium-mcp` refuses it, because its standard output carries the MCP protocol. See [Stdout](#stdout). |

An unset or empty `PODIUM_AUDIT_LOG_PATH` resolves to the file `~/.podium/audit.log` under the home directory of the registry process. An unset `PODIUM_AUDIT_SINK` disables the local stream. `PODIUM_AUDIT_SINK` set to an empty value, or to the token `default`, names the file `~/.podium/audit.log`.

The following list rules apply to both variables:

- A list names at most one file destination and names no destination twice. Two URL elements name the same destination when they are equal after the scheme and the host are lowercased, a port equal to the scheme's default (80 for `http` and `otlp+http`, 443 for `https` and `otlp+https`) is removed, and an empty path is read as `/`.
- An empty element refuses startup, and so does a trailing comma, which leaves an empty last element.
- An element that carries a `scheme://` prefix other than `http://`, `https://`, `otlp+http://`, or `otlp+https://` refuses startup. So does an element with one of those prefixes that does not parse as a URL or whose URL names no host, as in `http://` or `https://:443/x`. An element that contains `://` is therefore never read as a file path.
- A file path that contains a comma cannot be listed, because the comma separates elements and the list has no escape syntax.

A list that these rules do not admit refuses startup with `config.audit_sink_unavailable`. The causes are listed in the [error code catalog](error-codes#config).

Manifest-declared redaction and the query-text PII scrub apply before an event is chained, and so does per-event-type sampling. Every destination therefore receives the same redacted record, and a sampled-out event reaches no destination.

The file destination is storage that Podium owns. Retention, erasure, anchoring, and verification act on it, and retention and erasure rewrite it by replacing the file through a rename. A deployment ships the stream to another system through a stdout, HTTP, or OTLP destination listed beside the file, rather than by tailing the file.

---

## Delivery

The file and stdout destinations are written before the operation that raised the event continues. A write that blocks, such as a write to a stalled reader of standard output, therefore delays that operation. The registry keeps running when a write to standard output fails.

The HTTP and OTLP destinations are written asynchronously. The process places the record in the destination's queue and continues, and a background sender delivers it. An operation never waits for, or fails because of, an HTTP or OTLP receiver. The process places a record in every HTTP and OTLP queue before it writes that record to the stdout destination, so a record whose stdout write blocks is already queued, or counted as dropped, for each HTTP and OTLP destination. A destination receives a process's records in the order the process chained them, apart from the repeats that retries cause.

The sender follows these rules:

- Each queue is bounded by `PODIUM_AUDIT_QUEUE_MAX_BYTES` bytes of serialized records, 64 MiB by default.
- The sender sends a batch when it holds 500 records or 1 MiB of serialized records, and at least once per second while records are queued and no retry delay is pending. While a retry delay is pending, the sender sends nothing until the delay ends or the shutdown flush stops the sender.
- Each request times out after 10 seconds, and redirects are never followed.
- A response with a 2xx status delivers the batch.
- A 400, 413, or 422 response splits the batch in half, and the sender sends each half again. A single record that is still refused is dropped with reason `rejected`.
- A network error and every other status, 3xx included, is retried after a delay drawn uniformly between zero and a cap. The cap starts at 1 second and doubles after each consecutive failure up to 60 seconds. A `Retry-After` header raises the delay to its value, up to 60 seconds, when that value is larger than the drawn delay, and never shortens the drawn delay.

A record leaves its queue only when it is delivered or counted as dropped. A batch the sender has sent without a 2xx response therefore stays queued and counts toward the bound. A persistent retryable failure drops nothing by itself: it holds the queue until `queue_full` drops begin, and the queue-depth gauge and a rate-limited log line report it.

The HTTP and OTLP queues live in process memory, and Podium keeps no spool on disk. Records still queued when a process exits abnormally are lost, and records still queued when the shutdown flush ends are dropped, as [Shutdown](#shutdown) states. A deployment that needs delivery to survive a process restart points the HTTP or OTLP destination at a local collector that keeps a persistent queue, as [Keep records across restarts](../deployment/operations/observability#keep-records-across-restarts) shows.

### Transport settings

The transport and queue settings are process-wide and apply to every HTTP and OTLP destination of the process. The registry reads them, and `podium-mcp` reads them only when `PODIUM_AUDIT_SINK` is set. Each is environment only.

| Variable | Content |
|:--|:--|
| `PODIUM_AUDIT_HEADERS_FILE` | A file of `Name: value` request headers, one per line. An `Authorization: Basic` line supplies HTTP Basic authentication. |
| `PODIUM_AUDIT_TLS_CA_FILE` | A PEM CA bundle that replaces the system trust store. |
| `PODIUM_AUDIT_TLS_CERT_FILE`, `PODIUM_AUDIT_TLS_KEY_FILE` | The PEM client certificate and its private key for mutual TLS. Set them together. |
| `PODIUM_AUDIT_QUEUE_MAX_BYTES` | The queue bound in bytes. Default `67108864` (64 MiB). |

Secrets come from files only, and a destination URL that carries userinfo refuses startup. The Helm chart sets the file variables from the Secret that `audit.transportSecret` names. A header value and URL userinfo are never logged, and a log line or an error names a destination by its scheme, host, and path. The [Configuration](configuration#audit) rows give each variable's refusals.

### Metrics and drop logging

Two series report delivery. The registry exports them at `/metrics`, and `podium-mcp` exports them on the metrics address that `PODIUM_MCP_METRICS_ADDR` names.

| Series | Type | Content |
|:--|:--|:--|
| `podium_audit_queue_depth{destination}` | Gauge | Records queued for the HTTP or OTLP destination. `destination` is `http` or `otlp`. |
| `podium_audit_dropped_total{destination,reason}` | Counter | Records dropped for a destination. `destination` is `file`, `stdout`, `http`, or `otlp`, and `reason` is `queue_full`, `rejected`, `shutdown`, or `write_error`. |

Each series is exported once a destination first reports a queued or dropped record. A process whose list names only a file destination never exports `podium_audit_queue_depth`, and exports `podium_audit_dropped_total` only after a file write fails.

Dropped records are also logged, whether or not metrics are enabled, in at most one line per destination and reason per minute. A log line names a destination by its file path, as `stdout`, or by its scheme, host, and path.

### Loss accounting

When the list names a file destination, an event is chained only when its record is written to the file. When that write fails:

- The chain head does not advance, and no other destination receives the record.
- The write's failure is reported to the operation that raised the event.
- The record is counted once, as dropped for the file destination with reason `write_error`.

No other destination's failure is reported to the operation that raised the event. A retention or erasure rewrite that fails leaves the file unchanged and emits no closing event.

Every record the process chains is written to the stdout destination and delivered at least once to each HTTP and OTLP destination in the list, or it is counted as dropped for that destination with exactly one of these reasons:

| Reason | Condition |
|:--|:--|
| `write_error` | The write to standard output failed, or, for the file destination, the write that would have chained the record failed. |
| `rejected` | The record is larger than 1 MiB, the receiver refused it in a request that held it alone, or it is among the records an OTLP receiver's partial-success response reports as rejected. |
| `queue_full` | The record is at most 1 MiB and did not fit in the destination's queue when the process chained it, including a record larger than `PODIUM_AUDIT_QUEUE_MAX_BYTES`. |
| `shutdown` | The record was still queued when the shutdown flush ended, or the process chained it after the shutdown flush started. |

A loss is counted in every case except the following:

- **Abnormal exit.** When the process exits abnormally, as [Shutdown](#shutdown) defines it, two kinds of record are lost uncounted. The first is a record it has chained whose write to its stdout destination has not returned, such as a write blocked on a stalled reader. The second is every record still queued for an HTTP or OTLP destination.
- **Rewrite by another process.** When another process also writes the file destination, a record can be lost from the file. This happens to a record a process appends after another process's retention or erasure rewrite has read the file and before that rewrite's rename. The record stays at the appending process's other destinations. A process keeps its own chain head across another process's rewrite, so the next record it chains can carry a `prev_hash` that the file no longer holds. Verification of the file reports that record as a gap whether or not a record was lost. When the appending process chains no later record, no check detects the loss.
- **Stored part of a failed write.** A write to the file destination that fails after it stored part of the record leaves that part in the file, and the failed record is counted with `write_error`. The next record written to the file joins that part in one line that cannot be parsed, so that record is missing from the file while it stays at the process's other destinations. Retention, erasure, anchoring, and verification of the file fail on that line until an operator removes the part.

Files with several writers include the following:

- The `podium-mcp` local file, which every `podium-mcp` process with the same `PODIUM_AUDIT_SINK` file appends to.
- The registry's file while `podium-server sign-stored-rows` runs beside a serving registry, because that command appends its `artifact.signed` records to the same `PODIUM_AUDIT_LOG_PATH` file.
- Any file that the offline `podium admin erase --local` and `podium admin retention` forms rewrite while a running registry or `podium-mcp` process appends to it.

A receiver keeps one copy per `hash`, and a record dropped for a destination appears to that destination's receiver as a missing record (see [Receiver checks](#receiver-checks)).

### Shutdown

A process flushes its queues once while it ends, after it has stopped taking new work and its work in flight has finished or its shutdown deadline has passed. It flushes however it ends, including a refusal to start or a stop on an error after its queues exist, except on an abnormal exit.

At that flush the process stops each background sender. It then sends the whole queue in chain order, a batch the sender sent without a 2xx response included, for up to 5 seconds, and drops the rest with reason `shutdown`. When the flush ends, the process seals its stream. A record it chains before the seal takes effect, including one it is chaining at that moment, is accounted for under [Loss accounting](#loss-accounting). The process chains no record after the seal, so an operation still running after the seal records no further audit event.

An abnormal exit is a crash, a signal that ends the process by its default action (SIGKILL included), or a forced termination such as a Windows `TerminateProcess` call.

Each process handles signals as follows:

- **Registry.** The first SIGINT or SIGTERM starts the drain delay, `PODIUM_SHUTDOWN_DRAIN_DELAY`, during which the registry keeps serving and recording audit events. The shutdown begins when the delay ends: the registry stops accepting connections, drains the requests in flight for up to `PODIUM_SHUTDOWN_TIMEOUT`, 15 seconds by default, and then flushes. A second SIGINT or SIGTERM ends the process at once with exit status 128 plus the signal number, without the flush, so the records still queued are lost without being counted, as on an abnormal exit.
- **`podium-mcp`.** The host ends the MCP server by closing its standard input or by sending SIGINT or SIGTERM. Once the server has finished starting, which it does before it reads its first request, it ends when its standard input reaches end-of-file and when it receives SIGINT or SIGTERM. A SIGINT or SIGTERM that arrives while the server is starting ends it by the signal's default action, before it has dispatched any request or written any audit record. On either signal after startup it dispatches no further request and does not wait for a tool call in progress. In each case it then flushes its local audit stream, when `PODIUM_AUDIT_SINK` enables one, and exits with status 0. A SIGINT or SIGTERM that arrives during the flush does not shorten it. SIGKILL and other forced terminations end the server without the flush. On Windows, a host that closes standard input and waits for the server to exit gets the flush, because a `TerminateProcess` call skips it.
- **`podium-server sign-stored-rows` and the offline `podium admin` forms.** These commands handle no signal, so SIGINT or SIGTERM ends them by the default action, which is an abnormal exit.

---

## Receiver checks

A receiving system checks the stream it collects with the following rules.

- **Deduplication.** `hash` identifies a record. A retried batch can deliver a record more than once, so a receiver keeps one copy per `hash`.
- **Gap check.** A receiver detects a missing record as a non-empty `prev_hash` that matches no `hash` it has received. The registry applies the same check to its file destination on the `PODIUM_AUDIT_VERIFY_INTERVAL_SECONDS` schedule. Each process chains its own records, so a receiver that collects several registry replicas or several `podium-mcp` processes holds one chain per process.
- **Link lengths.** A version 1 record's `prev_hash` has 64 digits, and a version 2 record's has 96, or 64 when it names a version 1 record. A record with another length, or with a `schema_version` above `2`, fails the check. A version 1 record whose `prev_hash` has 96 digits is a version regression rather than a gap: its own hash and link are still checked, and the check continues past it. The registry reports a regression in its log and with `audit.version_regressed`, and a file whose only finding is a regression verifies without an `audit.gap_detected` event. The remedy is a new file destination that no release before 0.9.0 writes.
- **Closing events.** Every retention or erasure rewrite of a file destination closes with an event that records the chain head the rewrite superseded as `context.superseded_head`. A retention pass that drops an event or ages out query text appends `audit.retention_enforced`, and an erasure appends `user.erased`. The closing event's `prev_hash` links to the rewritten file, so a receiver of another destination cannot resolve it. The receiver accepts it when it holds the record whose `hash` equals `superseded_head`.
- **Chain continued from a file.** When the list names a file destination, a starting process continues the chain from the last record in that file, which any process that writes the file may have appended. When the receiver never received that last record, the first record the process delivers carries an unresolvable `prev_hash` although no record was lost. Examples of such a last record are a record the offline `podium admin erase --local` form appended, the event that closed another process's rewrite, and any record in the file when an HTTP or OTLP destination is added to a list that already names the file. A receiver cannot tell this case from a record that follows a lost record. Without a file destination, the first record a process chains carries no `prev_hash`.
- **End of a process's records.** The check cannot detect records lost after the last record a destination delivered. [Loss accounting](#loss-accounting) states which losses the process counts and which it does not.

---

## OTLP

The OTLP destination sends OTLP/HTTP protobuf log export requests to the URL with the `otlp+` prefix removed. When that URL's path is empty or `/`, the requests go to the path `/v1/logs`, so `otlp+https://collector.acme.com:4318` sends to `https://collector.acme.com:4318/v1/logs`. Each record maps to one OpenTelemetry log record:

| Log record field | Value |
|:--|:--|
| `time_unix_nano`, `observed_time_unix_nano` | The record's `timestamp`. |
| `severity_number`, `severity_text` | `9`, `INFO`. |
| `event_name` | The record's `type`. |
| `trace_id` | The record's `trace_id` decoded from hexadecimal, or empty when it is not 32 hexadecimal characters. |
| `body` | A string holding the record's JSON, byte for byte as the file destination writes the line, without the line ending. |
| Attributes | `podium.audit.schema_version` as an integer value, and `podium.audit.hash`, `podium.audit.prev_hash` when it is non-empty, and `podium.tenant` when the record names a tenant, each as a string value. |

Caller identity stays in the body and is not copied into attributes. The body is the record's JSON exactly as the file destination writes it, so a verifier can parse it as a file line.

The resource carries `service.name`, which is `podium-registry` for the registry and `podium-mcp` for the MCP server, and `service.instance.id`, a random identifier the process generates when it opens the stream. The instrumentation scope name is `github.com/lennylabs/podium/audit`.

The OTLP destination reads no `OTEL_EXPORTER_OTLP_*` variable and runs independently of `PODIUM_TRACING`, so audit export works with tracing off and leaves span export unchanged.

---

## Stdout

The stdout destination is available to the registry only. It writes each record as one JSON line on the registry's standard output, before the operation that raised the event continues. A reader of standard output that stalls therefore delays audited requests, and it holds the registry's exit until the blocked write returns.

A second SIGINT or SIGTERM, which ends the process at once without the flush, or a SIGKILL ends that wait, and its losses are not counted, as [Shutdown](#shutdown) states. The registry writes the file destination and fills the HTTP and OTLP queues before it writes to standard output. A file destination in the list therefore already holds the blocked record, and the record is already queued, or counted as dropped, for each HTTP and OTLP destination.

When the list names `stdout`, the registry ignores SIGPIPE on platforms that have it. A reader that goes away then makes the write fail with a broken-pipe error, which is counted as dropped with reason `write_error`, and the registry keeps serving.

A list that names `stdout` refuses startup with `config.audit_sink_unavailable` while `PODIUM_TRACING=stdout` also writes spans to standard output, because a span and an audit record could interleave within one line.

`podium-server sign-stored-rows` prints its `plan:`, `dry-run:`, and `rehash:` summary lines on standard output. With `stdout` listed, its standard output carries those lines beside the `artifact.signed` audit lines. Each audit record stays one complete JSON line that begins with `{`, and a collector that parses JSON separates the two.

---

## Retention and erasure

Retention and erasure rewrite only the file destination. The receiving system of a stdout, HTTP, or OTLP destination owns the retention and redaction of the records it received, and that includes records a tailer shipped from the file.

An erasure replaces the user's identity with the tombstone `redacted-<sha384(user_id+salt)>`, the lowercase hexadecimal SHA-384 digest of the user ID followed by the salt, in records of either schema version and in the change events the registry keeps. A tombstone written by a release before 0.9.0 keeps its SHA-256 form, `redacted-` followed by 64 digits, so one user can carry a tombstone of each form, and a SIEM rule that matches tombstones matches both.

An erasure through the registry rewrites the registry stream's file destination when its list names one, and every destination of that stream receives the `user.erased` event. When the list names no file destination, such as the Helm chart's `stdout` default, the registry rewrites no record and records only the `user.erased` event, and the receiving system redacts the records already delivered to it. The offline `podium admin erase --local` form rewrites only the file it names, and its `user.erased` event reaches no other destination.

With a list that names no file destination, the registry also runs no local chain-head anchoring and no scheduled verification. The receiving system applies the [gap check](#receiver-checks) to the shipped stream.

[Retention and erasure](../deployment/operations/observability#retention-and-erasure) lists the retention settings and the erasure commands.

---

## ECS mapping

A receiver that stores records under the Elastic Common Schema maps the members as follows. Podium documents no OCSF mapping.

| Audit member | ECS field |
|:--|:--|
| `type` | `event.action` |
| `timestamp` | `@timestamp` |
| `trace_id` | `trace.id` |
| `caller.identity` | `user.id` |
| `caller.email` | `user.email` |
| `caller.groups` | `user.group.name` |
| `caller.network.source_ip` | `source.ip` |
| `tenant` | `organization.id` |
| `target` | `event.reference` |
| `hash` | `event.id` |
