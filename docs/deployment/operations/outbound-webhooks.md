---
title: Outbound webhooks
nav_order: 8
description: "Send registry change events to webhook receivers: the events delivered, receiver registration, the receiver URL policy, and integrations such as a CI relay built on the events."
---

# Outbound webhooks

The registry sends change events to webhook receivers that a tenant admin registers. A receiver feeds a Slack channel, a ticket tracker, a deployment pipeline, or an internal dashboard. The registry emits the events, and the receiver decides what to do with them.

This page covers the operator side: which events a receiver gets, who can register a receiver, the URL policy that limits where the registry sends deliveries, and integrations built on the events. [HTTP API: Outbound webhooks](../../reference/http-api#outbound-webhooks) documents the event payload, the receiver object, and the batch envelope.

## Events

The registry delivers these events to a receiver whose filter matches them:

- `artifact.published`
- `artifact.deprecated`
- `domain.published`
- `layer.ingested`
- `layer.history_rewritten`

An ingest cycle sends `layer.ingested` when it records the layer's new reference. A cycle that detects a force-push sends `layer.history_rewritten` at the same point, beside its `layer.ingested`. A cycle that fails, or that a later cycle of the layer supersedes, sends neither, and the next cycle detects the force-push again.

The registry signs each delivery with the receiver's HMAC secret. Read events such as `domains.searched` are recorded in the audit log and are never delivered to a receiver.

## Outbound webhook receivers

An admin registers receivers per tenant through the receiver CRUD endpoints under `/v1/webhooks`. Each receiver belongs to the tenant whose admin registered it. The endpoints require the per-tenant admin role and return `auth.forbidden` to a caller without it, the same authorization as the admin-grant endpoints. [Receiver CRUD](../../reference/http-api#receiver-crud) lists the endpoints and the receiver fields.

The registry originates each delivery request, so a receiver URL is an outbound target that the registry reaches on a caller's behalf. The URL policy below limits those targets.

### Receivers across replicas and restarts

The registry keeps each tenant's receivers in its metadata store. Every replica that shares the store lists, updates, and delivers to the same receivers, and a receiver survives a restart of every replica. A change made through one replica applies to the next event that any replica delivers. An update writes only the fields its request names, so an update and a delivery result recorded on another replica at the same time keep each other's fields.

### How a delivery is made

Each event that belongs to a tenant is recorded in the metadata store:

- `artifact.published`, `artifact.deprecated`, `domain.published`, `layer.ingested`, and `layer.history_rewritten` are recorded in the same database transaction as the change they report, so a change of these kinds that commits always has its event recorded. The event is then delivered under the rules below.
- `layer.config_changed` is recorded right after its change commits. A registry process that ends between that commit and the record write loses the event. A record write that the store refuses also loses the event, and the registry logs a line that starts with `webhook: event` and names the event type, the trace ID, and the tenant.

Any replica then expands a recorded event into one delivery for each enabled receiver whose filter matches it, and attempts the deliveries. The receivers that an event reaches are those stored when the expansion runs, which is within one `PODIUM_WEBHOOK_POLL_INTERVAL` of the change and usually at once. Each attempt has these properties:

- It waits at most `PODIUM_WEBHOOK_ATTEMPT_TIMEOUT` (30 seconds by default) for the receiver.
- A response of 500 or above, a network error, and a timeout are retried after the next entry of `PODIUM_WEBHOOK_RETRY_BACKOFF`, on any replica.
- Any other non-2xx response, a target that the URL policy rejects, and a retryable failure with no backoff entry left fail the delivery. The failure adds one to the receiver's `failure_count`, and the receiver is disabled when the count reaches `PODIUM_WEBHOOK_MAX_FAILURES`.
- A delivery whose receiver is deleted or disabled before an attempt is dropped without a request.

### Delivery IDs and duplicates

Every request carries these headers:

- `X-Podium-Delivery-Id`: a random identifier of the delivery. Every attempt of one delivery sends the same identifier and the same body bytes, whichever replica makes it.
- `X-Podium-Signature`: `sha256=` followed by the lowercase hex HMAC-SHA256 of the body under the receiver's secret.
- `X-Podium-Signature-384`: `sha384=` followed by the lowercase hex HMAC-SHA-384 of the body under the same secret.

Each signature covers the body only.

Delivery is at least once for a receiver that answers with a 2xx response within the retry budget. A delivery the receiver accepted is sent again when the replica that sent it ends before it records the result, and when an attempt outlives its claim, which lasts twice the attempt timeout. A receiver that must act once per delivery keeps the delivery IDs it has accepted and ignores a repeated one. Deliveries are not ordered; a receiver that needs the order of events compares their `timestamp` values.

### Verify a delivery

A receiver verifies either signature header. A receiver that already verifies `X-Podium-Signature` keeps working, and a receiver that needs a CNSA 2.0 algorithm verifies `X-Podium-Signature-384`. A registry under `PODIUM_CRYPTO_PROFILE=cnsa2` omits `X-Podium-Signature` unless `PODIUM_CRYPTO_EXCEPTIONS` holds a bare `webhooks` entry, and a `webhooks:cnsa1` entry does not keep the header, so move every receiver to `X-Podium-Signature-384` before such a registry removes that entry ([Refusals at use](../../reference/configuration#refusals-at-use)). To verify a delivery, compute the HMAC of the raw request body under the receiver's secret, prefix it with the algorithm name, and compare the result with the header in constant time. Compute it over the bytes as received, before any JSON parsing.

The following Python receiver verifies the SHA-384 header:

```python
import hashlib
import hmac


def verified(body: bytes, header: str, secret: str) -> bool:
    expected = "sha384=" + hmac.new(secret.encode(), body, hashlib.sha384).hexdigest()
    return hmac.compare_digest(expected, header)
```

Pass the raw body and the value of `X-Podium-Signature-384`. Reject the request when the function returns `False`. The same check against a saved body runs with OpenSSL:

```bash
printf 'sha384=%s\n' "$(openssl dgst -sha384 -hmac "$SECRET" -r body.json | cut -d' ' -f1)"
```

The printed value equals the header of the delivery whose body is in `body.json`. The [notification webhook](observability#provider-settings) signs its requests the same way.

### Debounce windows across replicas

A debounce window is computed from the stored deliveries, so every replica sees the same window. The window opens with the first event a debounced receiver gets, closes one `debounce` after the time that event was recorded, and any replica sends its batch then. A batch has its own delivery ID, and its retries resend the same envelope. Replica clocks set the window times, so a clock difference between replicas moves a window's close by at most that difference.

### Shutdown and crashes

A stopping registry first keeps serving for the drain delay that follows the stop signal, `PODIUM_SHUTDOWN_DRAIN_DELAY`, and expands, claims, and delivers as usual during the delay. The shutdown begins when the delay ends, and from then on the registry expands and claims nothing more. An attempt already running continues until the shutdown deadline, `PODIUM_SHUTDOWN_TIMEOUT`. An attempt still unfinished at the deadline is cancelled and logged with a line that starts with `webhook: delivery` and names the delivery ID, the event type, the trace ID, and the receiver ID. It leaves the receiver's failure count and timestamps unchanged. Its delivery stays stored, and another replica, or this registry after it starts again, attempts it with the same delivery ID once its claim lapses.

A stop closes no debounce window early. An open window stays stored, and a replica that is running at its close time sends the batch. A process that crashes behaves the same way: its stored deliveries and open windows wait for another replica or for the next start, so a crash delays a delivery and does not lose it. On a deployment with one replica, a delivery or window that is due while the registry is stopped is sent after it starts again.

### Receiver URL policy

The registry validates a receiver URL at registration and checks it again at delivery. The policy prevents a caller who can register a receiver from pointing the registry at an internal endpoint the caller would not otherwise reach. By default, the registry applies these rules:

- It requires the `https` scheme.
- It rejects a URL that resolves to a loopback, link-local, or private address, for example `127.0.0.0/8`, `::1`, `169.254.0.0/16`, and the RFC 1918 ranges.
- It follows a redirect only when the redirect target passes the same policy.

A rejected target returns `registry.invalid_argument` naming the disallowed host.

### Allowing internal receivers

A deployment whose receiver is legitimately internal, such as an in-cluster relay, sets `PODIUM_WEBHOOK_ALLOWED_TARGETS`. The variable is a comma-separated allowlist of hosts or CIDRs that the policy permits in addition to public addresses.

- An entry is either a bare host, matched against the URL host, or a CIDR, matched against the resolved addresses.
- The allowlist lifts only the address rule. Every receiver URL still requires the `https` scheme.
- The variable is empty by default, which keeps the strict policy.
- A malformed entry aborts startup, so the registry fails closed rather than silently widening the policy.
- The startup log reports the allowlist in effect.

### Receiver registration on a deployment without authentication

A caller that the registry cannot authenticate resolves to the anonymous public identity, which fails the admin check. Receiver registration is therefore closed on a registry with no identity provider. `POST /v1/admin/grants` is itself admin-gated and cannot create the first admin on such a deployment.

To register receivers on such a deployment:

1. Seed the first admin at startup with `PODIUM_BOOTSTRAP_ADMINS`.
2. Configure an identity provider that the registry verifies: `injected-session-token`, `oidc-jwt`, or `trusted-headers`. [Identity providers](../identity/) compares them.
3. Have that admin present its credential when registering a receiver.

## Webhook-driven integrations

Common uses of the events include the following:

- Notify owners on `artifact.deprecated`.
- Page on-call on `layer.history_rewritten`.
- Start a downstream rebuild on `artifact.published` for artifacts that match certain paths.

### Triggering CI from a webhook (repository_dispatch relay)

A common receiver starts a CI job from a registry event. Marketplace publishing is one case: a receiver filtered to `layer.ingested` starts a CI job that runs `podium sync --config` against a `kind: marketplace` target. [Publishing marketplace repositories](../content/publishing) covers that target.

GitHub starts a workflow from an external system only through its authenticated REST API (`repository_dispatch` or `workflow_dispatch`). A Podium receiver posts an HMAC-signed event body, which GitHub's dispatch endpoint does not accept. A small operator relay bridges the two:

1. The receiver posts the signed event to the relay.
2. The relay verifies the HMAC against the receiver secret, and drops a request whose `X-Podium-Delivery-Id` it has already handled.
3. The relay calls `POST https://api.github.com/repos/<owner>/<repo>/dispatches` with `{"event_type":"podium-layer-ingested"}` and a GitHub token.
4. The workflow, which listens on `repository_dispatch`, runs.

Set the receiver's `debounce` field to coalesce a burst of `layer.ingested` events into one batch delivery and one CI dispatch. With `debounce` unset, the relay fires once per event, and the CI system's own concurrency control collapses the redundant runs. [Debounce and batch delivery](../../reference/http-api#debounce-and-batch-delivery) describes the batch envelope.

A relay that runs inside the cluster resolves to a private address, so the deployment lists it in `PODIUM_WEBHOOK_ALLOWED_TARGETS`, as [Allowing internal receivers](#allowing-internal-receivers) describes.
