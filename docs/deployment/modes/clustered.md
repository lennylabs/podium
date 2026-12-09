---
title: Clustered
nav_order: 3
description: Deploy replicated Podium registries on Kubernetes behind a load balancer, backed by Postgres, object storage, and an OIDC identity provider, with per-org tenant isolation and high availability.
---

# Clustered

The clustered deployment mode runs the standard stack: Podium registry replicas behind a load balancer, backed by Postgres, object storage, and an OIDC identity provider. It fits organizations with 20 or more users, multi-tenant requirements, governed environments, or compliance constraints. This page covers the reference topology, what the mode adds over [single node](single-node), and the setup procedure with the Helm chart.

[Helm chart reference](helm-chart) documents the chart's values. To try the stack on one machine first, see [Docker Compose evaluation](docker-compose). To move an existing single-node deployment here, see [Moving between modes](migrating). For a staged on-ramp from a permissive deployment to enforced governance, see [Progressive adoption](../progressive-adoption).

---

## Reference topology

- **Stateless registry replicas.** Three or more replicas behind an HTTP load balancer that checks `/readyz`. [Stopping a replica behind a load balancer](#stopping-a-replica-behind-a-load-balancer) gives the check settings.
- **Postgres.** Managed (RDS, Cloud SQL, or Aurora) or self-run, with a primary and read replicas. It holds manifest metadata, dependency edges, layer config, and admin grants. It also holds embeddings when the default vector backend, pgvector, is in use.
- **Object storage.** S3-compatible: S3, GCS, MinIO, or R2.
- **Vector backend.** `pgvector` by default, collocated in the Postgres deployment with no separate service to run. The built-in `pinecone`, `weaviate-cloud`, and `qdrant-cloud` backends are selectable per deployment. [Vector backends](../services/vector-backends) has the per-backend recipes.
- **Embedding provider.** `openai` by default. The built-ins also include `voyage`, `cohere`, and `ollama`.
- **Identity provider.** An OIDC IdP that supports the device-code flow, such as Okta, Entra ID, Google Workspace, Auth0, or Keycloak. SCIM push is optional and recommended for group-based visibility.
- **Audit destinations.** Each replica writes its audit records to the destinations that `PODIUM_AUDIT_LOG_PATH` lists, and the Helm chart sets `stdout` by default. [Audit across replicas](#audit-across-replicas) describes the options.
- **Helm chart** at `deploy/helm/podium` in the repository, alongside the failure-scenario runbook at `deploy/runbook.md`.

[Backing services](../services/) lists each backing service with what ships by default and what can replace it.

---

## What clustered adds over single node

A clustered deployment runs several registry replicas against one Postgres store and one object store, so the registry stays available when a replica fails. During an object-store outage each replica's `/readyz` answers `200` with `mode: degraded`, so the load balancer keeps every replica in rotation for searches, inline loads, and cache revalidations, and only the loads that need object storage fail. A load balancer's health-check timeout must exceed 2 seconds for this, as [the `/readyz` reference](../../reference/http-api#readyz) describes. On Postgres, each org has its own schema, and cross-org tables use row-level security. A single node runs one process, and its SQLite store scopes each row by its tenant without schema-per-org isolation.

The governance features below run on a clustered deployment. Each of them also runs on a single-node deployment once it is configured for it.

| Feature | What it provides |
|:--|:--|
| [Multi-tenancy and quotas](#multi-tenancy-and-quotas) | Per-tenant layer lists, admin grants, audit streams, and quotas. |
| [Visibility against a verified identity](#visibility-against-a-verified-identity) | Layer visibility evaluated against a verified caller on every call. |
| [Audit across replicas](#audit-across-replicas) | A hash-chained audit stream from every replica, delivered to the destinations each replica lists. |
| [Change events across replicas](#change-events-across-replicas) | Every replica delivers every replica's change events, and a subscriber resumes on any replica after a reconnect. |
| [Freeze windows](#freeze-windows) | Ingest rejected during declared critical periods, with a two-approver override. |
| [Signing](#signing) | Every replica signs at ingest under one key mounted from one Secret. |
| [SCIM 2.0](#scim-20) | Group membership pushed from the IdP for layer visibility to reference. |
| [Outbound webhooks across replicas](#outbound-webhooks-across-replicas) | One set of receivers for the deployment, with each event delivered by whichever replica is running. |
| [GDPR erasure](#gdpr-erasure) | One command that unregisters a user's layers and redacts the user's identity in the audit records. |
| [Stopping a replica behind a load balancer](#stopping-a-replica-behind-a-load-balancer) | A stopping replica leaves the load balancer's rotation before it stops accepting connections, so a rolling restart refuses no connection. |
| [Session pins across replicas](#session-pins-across-replicas) | What a session's consistent `latest` snapshot needs from the load balancer. |

### Multi-tenancy and quotas

The tenant boundary is the org. Each tenant has its own layer list, admin grants, audit stream, and quotas. A registry started with `PODIUM_MULTI_TENANT=true` and an identity provider the registry verifies routes each request to the tenant its organization names. Without `PODIUM_MULTI_TENANT`, the registry serves one tenant, the `default` org. [Tenants and admins](../identity/tenants) covers both modes and provisioning.

Quotas are per-tenant limits on storage, search QPS, materialization rate, and audit volume. Search QPS, materialization rate, and audit volume are charged to the tenant each request resolves to. Requests that resolve to no tenant share one search QPS budget and one materialization rate budget at the deployment defaults, and their audit events count against no tenant.

#### Quotas across replicas

The search QPS and materialization rate limits are counted in requests per second and enforced by each replica on the requests it serves. Each replica keeps its own allowance per tenant, which holds up to one second of the limit and refills at the limit. A restart starts the allowance full.

- A deployment of N replicas admits up to N times each configured rate, and up to N times the burst, for a tenant whose requests reach every replica. A tenant whose requests a load balancer sends to one replica is admitted at the configured rate.
- To give a tenant a deployment-wide rate of D across N evenly loaded replicas, set its limit to D divided by N, and set it again when the replica count changes. With 3 replicas, a limit of 20 admits up to 60 searches per second across the deployment.
- A deployment that needs one global rate enforces it at the gateway or ingress in front of the replicas, which sees every request.

The daily audit-volume count is kept in the metadata store, one count per tenant and UTC day, so every replica refuses a reingest once the tenant's events across all replicas reach the cap, and a restart does not reset a spent budget. Each replica buffers the events it emits and adds them to the shared count every `PODIUM_AUDIT_VOLUME_FLUSH_INTERVAL` (default `10s`) and once at a graceful shutdown.

- A replica checks the shared count plus its own unflushed events. It does not see the events another replica emitted since that replica's last flush, so a tenant can exceed the cap by up to one flush interval of the other replicas' events.
- A replica that stops without a graceful shutdown loses the events it buffered since its last flush, and those events never count.
- A flush that fails, including one on a read-only registry, keeps the events for the next flush. A reingest whose replica cannot read the shared count is refused with `503 registry.unavailable`.

### Visibility against a verified identity

A clustered deployment sets the registry's own identity provider to `oidc-jwt` or `trusted-headers`. The registry then evaluates `public`, `organization`, OIDC `groups`, and `users` against a verified caller on every call.

Authoring rights stay in the Git provider's branch protection. That scope covers writing content into a source the registry already reads. Declaring a layer that makes the registry read a given filesystem path is authorized to a tenant admin, because the registry process reads that path with its own rights rather than with the registrant's. See [Access control](../content/access-control) and [Connecting layer sources](../content/layer-sources).

### Audit across replicas

Each replica chains its own audit records and delivers them to the destinations its list names, so a receiver that collects every replica's stream holds one chain per replica process.

The chart sets `config.auditLogPath`, which renders `PODIUM_AUDIT_LOG_PATH`, to `stdout` by default. Each pod then writes its audit records to the container log, and the cluster's log pipeline holds them under the platform's retention and outside the reach of erasure. A file path on a writable volume, an `http(s)` URL, or an `otlp+http(s)` URL replaces the default or joins it in a comma-separated list. [Audit destinations](../operations/observability#audit-destinations) covers each destination, including why a shipper should read a stdout, HTTP, or OTLP destination rather than tail the file.

Chain verification depends on whether the list includes a file destination:

- With the chart's `stdout` default, or any list without a file destination, the registry runs no local chain-head anchoring and no scheduled verification. The receiving system applies the `prev_hash` check to the shipped stream, as [Receiver checks](../../reference/audit-events#receiver-checks) describes.
- Local chain-head anchoring (`PODIUM_AUDIT_ANCHOR_INTERVAL_SECONDS`) runs only on a replica whose list includes a file destination, because the anchor and verify passes walk the file.

Each registry audit record carries a `tenant` attribute naming the org whose audit stream it belongs to, and a SIEM separates the per-tenant streams by filtering on it. The following records carry no tenant: records that describe the registry as a whole, operator `tenant.managed` records, records of requests that resolve to no provisioned tenant, and records written before the attribute existed.

### Change events across replicas

The registry records each change event in the Postgres store, and every replica delivers the [events stream](../../reference/http-api#events-stream) from that record. A `podium sync --watch` or an SDK subscriber that reaches any replica through the load balancer receives the events of every replica, in the order the store recorded them. A replica delivers the events it records itself at once, and reads the events of other replicas every `PODIUM_CHANGE_EVENT_POLL_INTERVAL`, one second by default.

Each event carries an `id`. A subscriber that reconnects, for example because a rolling restart stopped its replica, passes the last `id` it received and resumes on whichever replica the load balancer picks. `podium sync --watch` does this on its own. The registry keeps each event for `PODIUM_CHANGE_EVENT_RETENTION`, 24 hours by default, and a subscriber that resumes after an event it no longer keeps receives a `_resync` line and re-reads the state it follows. [Change events](../../reference/configuration#change-events) lists both settings.

### Background work across replicas

Every replica runs the registry's background passes against the one metadata store. Each pass either claims its work in the store or produces the same result however many replicas run it, and the audit event of one piece of work is recorded once, by the replica that did it.

- **Store retention sweep.** The sweep that purges expired deprecated versions, unregistered layers, and removed artifacts runs once per `PODIUM_STORE_RETENTION_INTERVAL_SECONDS` for the deployment. Each replica tries to claim the sweep at its start and every tenth of the interval, and the replica whose claim succeeds runs it and records its `layer.purge_deferred` events. A sweep starts between one interval and 1.1 intervals after the previous one while any replica runs. A restarted replica sweeps at its start only when one interval has passed since the last sweep. The `background_passes` table records the start of the last claimed sweep and the replica that claimed it. The replica's name is `PODIUM_REPLICA_NAME` when it is set, and otherwise its host name and an identifier the process generates at its start. The name is stored in the metadata store and written to the log at each claim, so set `PODIUM_REPLICA_NAME` where host names carry personal or internal names.
- **Vector outbox lag.** The lagging state of the outbox is one value in the `deployment_flags` table. A replica writes it only when the state it computes differs from the stored one, and the replica whose write changes it to lagging records `vector.outbox_lagging`, so one backlog records one event. Give every replica the same `PODIUM_VECTOR_OUTBOX_LAG_DEPTH` and `PODIUM_VECTOR_OUTBOX_LAG_AGE_SECONDS`: replicas whose thresholds differ disagree about the state and change it at their passes, and each change to lagging records an event, which also happens while a rolling change of the thresholds is under way.
- **Usage flush.** Each replica adds its own buffered usage counts to the stored totals. Adding is commutative, so the totals cover every replica.
- **Passes that every replica runs.** The usage retention, the change-event retention sweep, the vector outbox drain, the vector re-key drain, the semantic overlap sweep, and the start-time passes run on each replica. Their writes apply only while the state they read still holds, so a second run changes nothing and records nothing.
- **Per-replica state.** Audit retention, chain-head anchoring, and verification act on each replica's own audit file, and the read-only probe tracks each replica's own mode, so each replica records its own events for them.

A claim takes its time from the metadata store's clock: the database server's clock on Postgres, and on SQLite the clock of the host that runs every process of the store. The replicas' own clocks, and any skew between them, play no part in the claim. When the store's clock moves back, a start recorded before the move holds the sweep back for at most one interval.

### Freeze windows

A `freeze_windows:` list under `registry:` in `registry.yaml` rejects ingest with `ingest.frozen` during critical periods, such as year-end close and release cuts. The list has no environment variable, so the registry reads it only from a `registry.yaml` file, and the Helm chart has no value that mounts one.

`podium layer reingest --break-glass --justification <text> --approver <approver-id> --approver <approver-id> <layer-id>` overrides an active window. The override needs a justification and two distinct approvers, each named by its own `--approver` flag. The caller who runs the command does not count as an approver.

### Signing

The registry signs every artifact at ingest with its registry-managed key, Ed25519 or ML-DSA-87, by default, and every replica signs under the one key the chart mounts from one Secret, as [Deploy the registry](#2-deploy-the-registry) shows. [Delivery signing keys](../../signing-and-attestation/registry/delivery-keys) covers rotation across replicas and recovery.

### SCIM 2.0

An IdP that supports SCIM pushes group membership to the registry for layer visibility to reference. [Groups and SCIM](../identity/groups) covers the receiver and its configuration.

### Outbound webhooks across replicas

The registry keeps outbound webhook receivers, their pending deliveries, and their debounce windows in the metadata store. Every replica lists and updates the same receivers, any replica delivers an event that another replica recorded, and the deliveries of a replica that fails or is replaced are made by the others. A receiver deduplicates repeated deliveries on the `X-Podium-Delivery-Id` header. [Outbound webhooks](../operations/outbound-webhooks#receivers-across-replicas-and-restarts) describes the delivery rules.

### GDPR erasure

`podium admin erase --salt <tenant-salt> <user-id>` performs the erasure. It unregisters the user's user-defined layers and redacts the user's identity in the audit records of the tenant the request acts in, behind a `redacted-<sha384(user_id+salt)>` tombstone. It returns the purged layer ids plus the count of redacted audit events.

The same erasure replaces the user's identity in the change events the registry keeps in the store for the tenant and removes their groups, matching the user ID and the identities the audit records pair with it. Every replica then serves the replaced value, because the events live in the store.

What the erase rewrites depends on the destination list of the replica that serves the request:

- When that replica's list names a file destination, the erase rewrites that file.
- With a list that names no file destination, such as the chart's `stdout` default, the erase rewrites no record. The receiving system redacts the records already delivered to it.

In both cases, every destination of that replica's stream receives `user.erased`.

### Stopping a replica behind a load balancer

A replica that receives SIGTERM or SIGINT keeps serving for `PODIUM_SHUTDOWN_DRAIN_DELAY`, 5 seconds by default, while `/readyz` answers `503` with `mode: not_ready` and every response carries `Connection: close`. Only when the delay ends does it stop accepting connections and drain its requests in flight for up to `PODIUM_SHUTDOWN_TIMEOUT`. A load balancer that checks `/readyz` takes the replica out of rotation during the delay when its check interval times its failure threshold is shorter than the delay. For example, HAProxy with `option httpchk GET /readyz`, `inter 1s`, and `fall 2` marks a stopping replica down within 2 seconds. Give each check a timeout longer than 2 seconds, which is the registry's bound on its dependency probes. Raise the drain delay when the load balancer needs longer. On Kubernetes, a pod's endpoint is removed when the pod begins terminating, and the drain delay covers the time that removal takes to reach every node and load balancer. [Stopping and rolling out](helm-chart#stopping-and-rolling-out) gives the chart's settings.

A rolling restart or a rolling upgrade that stops one replica at a time behind such a load balancer refuses no connection. A request can still fail on the stopping replica in two cases: a request still running when the drain reaches `PODIUM_SHUTDOWN_TIMEOUT`, and a request a client sends on a kept-alive connection that carried nothing during the delay at the moment the registry closes it. HTTP clients resend such a request on a new connection when it is idempotent, as `GET` and `HEAD` requests are.

A stopping replica ends its open change-event streams when its drain delay begins and refuses new ones with `503`, so `podium sync --watch` and other subscribers reconnect through the load balancer to another replica and resume after the last event they received. [Change events across replicas](#change-events-across-replicas) describes the resume.

### Session pins across replicas

A `load_artifact` call that carries a `session_id` records the `latest` version it resolved as a session pin, so later calls in the session see the same version. Each replica keeps its own pins in memory. A session keeps one snapshot only while its calls reach one replica: a call that reaches another replica resolves `latest` there and records that replica's answer, so after a new version is ingested the session can see the new version on one replica and the old one on another. A restart drops the replica's pins, so a rolling restart ends every session's snapshot.

A load balancer that routes by `session_id` keeps each session on one replica. It hashes the `session_id` query parameter when a request carries one, and balances a request that carries none as it balances any other request, so the searches, domain loads, CLI calls, and web UI requests that carry no `session_id` still spread across the replicas. A load balancer that hashes an absent parameter as an empty key sends every such request to one replica. HAProxy's `balance url_param session_id` meets the requirement: it hashes the parameter and falls back to round robin when a request has none. A `load_artifact` request carries `session_id` in its query string. A bulk load is a `POST` that carries it in its JSON body, which most load balancers cannot read, so a bulk load is balanced as a request without one. The chart's Service has no session affinity, so without such routing a session's calls spread across the replicas. `PODIUM_SESSION_PIN_LIMIT` applies to each replica separately ([Session pins](../../reference/configuration#session-pins)).

On a registry started with `PODIUM_MULTI_TENANT=true`, the erase acts in the tenant the caller's organization selects and redacts only the audit records labeled with that tenant. Records that carry no tenant, such as those written before the `tenant` attribute existed, are left unchanged, and the response reports nothing about them. Operator `tenant.managed` records also carry no tenant. When the replica's list names a file destination, `podium admin erase --local --audit-path` redacts the records that carry no tenant in that file while the replica is stopped. With a list that names no file destination, the receiving system owns their redaction.

---

## Setup

The procedure below deploys the registry on Kubernetes with the Helm chart.

### Before you start

- A Kubernetes cluster, with `kubectl` and `helm` configured against it.
- A checkout of the Podium repository, which holds the chart at `deploy/helm/podium`.
- The `podium` CLI, which generates the signing key and administers the registry.

> [!IMPORTANT]
> A store that a v0.4.0 registry wrote needs the stored-row migration and the per-layer key migration before any pod of this release serves it. Follow [Upgrading the chart from v0.4.0](../operations/upgrade-notes#upgrading-the-chart-from-v040) instead of step 2 for such a store.

### 1. Provision dependencies and the IdP

Provision the backing services:

- Postgres with the pgvector extension, or the vector backend chosen instead.
- An object storage bucket on S3, GCS, MinIO, or R2.
- An OIDC IdP with device-code flow support.

Register the registry with the IdP by following the cookbook for the provider: [Okta](../identity/oidc/okta), [Entra ID](../identity/oidc/entra-id), [Google Workspace](../identity/oidc/google-workspace), [Auth0](../identity/oidc/auth0), or [Keycloak](../identity/oidc/keycloak). Each cookbook covers client registration, scopes and audience, group claim mapping, and optional SCIM push, and it produces the issuer and audience that step 2 puts in the secret.

The cookbooks write the registry's settings as `registry.yaml` keys. The chart configures the registry through environment variables instead, so put each setting in the secret under its variable: `identity_provider.issuer` is `PODIUM_OAUTH_ISSUER`, and `identity_provider.audience` is `PODIUM_OAUTH_AUDIENCE`. [Configuration](../../reference/configuration) lists the variable for each key. An environment variable takes precedence over the same key in a `registry.yaml`.

### 2. Deploy the registry

**Choose the tenancy mode.** A registry started without `PODIUM_MULTI_TENANT` is single-tenant: it serves the `default` org and resolves every authenticated caller to it. A multi-tenant registry routes each request to the tenant its organization names, and an instance operator provisions each tenant at runtime. [Tenants and admins](../identity/tenants) compares the modes. The choice sets which admin variables the install carries:

| Mode | Variables |
|:--|:--|
| Single-tenant | `PODIUM_BOOTSTRAP_ADMINS`, the identities granted the admin role in the `default` tenant at each start. Set it with `--set config.bootstrapAdmins=alice@acme.com` or in the secret. |
| Multi-tenant | `PODIUM_MULTI_TENANT=true`, and `PODIUM_OPERATOR_ADMINS`, the identities granted the instance-operator role at each start. The chart has no value for either, so put both in the secret. [Multi-tenant startup refusals](helm-chart#multi-tenant-startup-refusals) lists the configurations a multi-tenant registry refuses. |

Each identity is the subject the IdP's tokens carry, the `sub` claim unless `PODIUM_OAUTH_SUBJECT_CLAIM` names another claim.

**Generate the signing key.** The chart mounts one operator-supplied signing key from a Secret, so every replica signs under the same key. Write the key file in a scratch directory:

```bash
KEY_DIR="$(mktemp -d)"
podium admin signing-key generate --key-file "$KEY_DIR/registry-signing.key"
```

`podium admin signing-key generate` writes only the file `--key-file` names, with mode `0600`, and refuses to replace an existing file. Its first line is the registry's verification key set. The key is an ML-DSA-87 key, so the registry serves delivery record version 4, which consumers before 0.9.0 refuse. Add `--algorithm ed25519` when a consumer runs an earlier release, when an SDK consumer runs on Node 22 or on `cryptography` earlier than 48, or when the chart's image is 0.8.x, which refuses an ML-DSA-87 key file. Copy the key file into the deployment's backup, and delete `$KEY_DIR` after the Secret below is created. [Delivery signing keys](../../signing-and-attestation/registry/delivery-keys) covers why the key is shared, rotation across replicas, and recovery from a lost key.

**Extract the public key.** Every consumer of the deployment verifies under the public half:

```bash
awk '/^public:/{print $2}' "$KEY_DIR/registry-signing.key"
```

The output is the base64 text after the `public:` prefix, which is the form `PODIUM_SIGNATURE_VERIFY_KEY` requires, and the same key as the first line `generate` printed. Every consumer sets it in `PODIUM_SIGNATURE_VERIFY_KEY` (see [Configure your harness](../../consuming/configure-your-harness)).

**Create the Secrets and install the chart:**

```bash
kubectl create secret generic podium-signing-key \
  --from-file=registry-signing.key="$KEY_DIR/registry-signing.key"

kubectl create secret generic podium-secrets \
  --from-literal=PODIUM_BIND=0.0.0.0:8080 \
  --from-literal=PODIUM_POSTGRES_DSN="$POSTGRES_DSN" \
  --from-literal=PODIUM_S3_BUCKET=acme-podium \
  --from-literal=PODIUM_S3_REGION=us-east-1 \
  --from-literal=PODIUM_OAUTH_ISSUER=https://acme.okta.com/oauth2/default \
  --from-literal=PODIUM_OAUTH_AUDIENCE=https://podium.acme.com \
  --from-literal=OPENAI_API_KEY="$OPENAI_API_KEY"

helm install podium ./deploy/helm/podium \
  --set config.store.type=postgres \
  --set config.objectStore.type=s3 \
  --set config.vectorBackend.type=pgvector \
  --set config.identityProvider.type=oidc-jwt \
  --set existingSecret=podium-secrets \
  --set signing.secretName=podium-signing-key
```

The chart renders the backend selectors from the `config.*.type` values and reads every credential and per-backend setting from the secret that `existingSecret` names, which reaches the pod through `envFrom`. Add the following entries to the secret as further `--from-literal` arguments where they apply:

| Variable | When to set it |
|:--|:--|
| `PODIUM_PUBLIC_URL` | Always. It is the registry's external URL from step 3, such as `https://podium.acme.com`. |
| `PODIUM_S3_ACCESS_KEY_ID` and `PODIUM_S3_SECRET_ACCESS_KEY` | When the pods have no cloud credentials. With both unset, the registry reads the AWS credential chain: the environment, the shared credentials file, then the instance role. |
| `PODIUM_MULTI_TENANT` and `PODIUM_OPERATOR_ADMINS` | On a multi-tenant registry. |
| `PODIUM_BOOTSTRAP_ADMINS` | On a single-tenant registry, unless `config.bootstrapAdmins` carries the value. |

Hybrid search is off by default, because `config.vectorBackend.type` and `config.embeddingProvider.type` both default to `none`. The command above selects `pgvector`. To turn hybrid search on, also set `config.embeddingProvider.type`, for example to `openai`, which reads the `OPENAI_API_KEY` the secret carries.

The chart runs `ghcr.io/lennylabs/podium-server` at the chart's `appVersion`. [Helm chart reference](helm-chart) covers the image values, the signing values, which values reach the pod from `--set` and which from the secret, and the audit destination values.

### 3. Expose the registry

The chart's Service is `ClusterIP`, so the registry is reachable only inside the cluster, and the registry listens on plain HTTP. Expose it through an Ingress that terminates TLS. Write the Ingress values to a file:

```yaml
# podium-ingress.yaml
ingress:
  enabled: true
  className: nginx
  host: podium.acme.com
  tls:
    - hosts: [podium.acme.com]
      secretName: podium-tls
```

`podium-tls` is a `kubernetes.io/tls` Secret that holds the certificate for the host, created with `kubectl create secret tls` or issued by cert-manager through `ingress.annotations`. Apply the values to the release:

```bash
helm upgrade podium ./deploy/helm/podium --reuse-values -f podium-ingress.yaml
```

Point DNS for the host at the ingress controller, and confirm that `PODIUM_PUBLIC_URL` in the secret is the `https://` URL. [Exposing the registry](helm-chart#exposing-the-registry) describes the Ingress values and the `LoadBalancer` alternative.

### 4. Grant the first admin

The `podium admin` commands call the registry's admin API with the caller's token, so the caller runs `podium login` against the registry first. `podium login` completes the device-code flow against the IdP. The registry does not publish the IdP's endpoints, so set `PODIUM_OAUTH_CLIENT_ID`, `PODIUM_OAUTH_AUTHORIZATION_ENDPOINT`, and `PODIUM_OAUTH_TOKEN_URL` to the values the cookbook gives, then run `podium login --registry https://podium.acme.com`. The cookbook for each provider shows the full command.

On a single-tenant registry, every identity in `PODIUM_BOOTSTRAP_ADMINS` holds the admin role once the registry starts. An admin grants the role to further identities:

```bash
podium admin grant --registry https://podium.acme.com bob@acme.com
```

On a multi-tenant registry, an identity in `PODIUM_OPERATOR_ADMINS` provisions each tenant at runtime:

```bash
podium admin tenant create acme --registry https://podium.acme.com
```

`podium admin tenant create` derives the org ID from the name and is idempotent. [Tenants and admins](../identity/tenants#provisioning-tenants) lists the commands that list, update, and deactivate tenants.

The operator role confers no admin rights in a tenant. `podium admin grant` grants the admin role in the tenant the caller's organization selects, and only a caller that already holds the admin role there may run it. `PODIUM_BOOTSTRAP_ADMINS` seeds grants in the `default` tenant only, so neither variable grants the first admin of a tenant created at runtime, and the registry offers no other path that does. [Tenants and admins](../identity/tenants) describes this limit.

### 5. Register the tenant's layers

Each tenant has its own ordered list of admin-defined layers, with no fixed `org / team / user` hierarchy. On a multi-tenant registry, the layer endpoints act in the tenant the caller's organization selects, and a tenant's admin manages that tenant's list. Register each layer source with `podium layer register`, or with `POST /v1/layers` directly. Each registration appends the layer above the layers registered before it, so register the lowest-precedence layer first:

```bash
podium layer register --registry https://podium.acme.com --id org-defaults \
  --repo git@github.com:acme/podium-org-defaults.git --ref main --root artifacts/ \
  --organization
podium layer register --registry https://podium.acme.com --id team-finance \
  --repo git@github.com:acme/podium-finance.git --ref main \
  --group acme-finance --group acme-finance-leads
podium layer register --registry https://podium.acme.com --id platform-shared \
  --repo git@github.com:acme/podium-platform.git --ref main \
  --group acme-engineering --user security-lead@acme.com
podium layer register --registry https://podium.acme.com --id public-marketing \
  --repo git@github.com:acme/podium-public.git --ref main \
  --public
```

`podium layer update` patches a registered layer afterwards, and `podium layer reorder` changes the order. [Connecting layer sources](../content/layer-sources) covers each source type and private repositories, and [Layered composition](../content/layers) covers the composition rules. A `layers:` list in a `registry.yaml` declares layers for the `default` tenant at each start instead, and it needs a configuration file that the chart does not mount.

User-defined layers, which individual users register at runtime, sit above admin-defined layers in precedence. The workspace local overlay sits above those. The default cap is 3 user-defined layers per identity, configurable per tenant. `PODIUM_MAX_USER_LAYERS` sets the cap for a tenant whose own value is zero.

### 6. Set up Git webhooks

For each `git`-source layer, register the webhook URL and secret that `podium layer register` returned on the source repository. The registry validates the webhook signature and ingests on each merge to the tracked ref. On a multi-tenant registry the webhook URL carries the layer's tenant ID: `/v1/ingest/webhook/<tenant-id>/<layer-id>`.

[Keeping layers current](../content/layer-sources#keeping-layers-current) covers webhooks and the other ways to keep a layer current.

### 7. Configure CI

Each layer's source repo runs `podium lint` as a required check on PRs. Use the in-repo CI tooling, such as GitHub Actions, GitLab CI, or Buildkite. Podium runs as a CLI dependency within the existing CI framework.

### Next steps

- Follow the [authoring loop](#authoring-loop) to publish the first artifacts.
- Configure audit destinations, metrics, and tracing in [Audit and observability](../operations/observability).
- Plan capacity and backups with [Capacity and availability](../operations/capacity) and [Backup and restore](../operations/backup-restore).

---

## Identity flow

The MCP server, SDKs, and `podium sync` use the same identity providers:

- **`oauth-device-code`** for developer machines. The interactive device-code flow runs on first use, and tokens are cached in the OS keychain and refreshed transparently. The MCP server surfaces the verification URL via MCP elicitation, and the CLI prints it to stderr.
- **`injected-session-token`** for managed runtimes, such as Bedrock Agents, OpenAI Assistants, and custom orchestrators. The runtime issues a signed JWT per session, and the registry verifies the signature on every call.

The registry process reads its own `PODIUM_IDENTITY_PROVIDER` separately. Set it to `oidc-jwt` to verify the IdP-issued tokens developer machines present, or to `trusted-headers` when a gateway authenticates callers and forwards identity headers. Setting the registry's provider to `oauth-device-code` stops startup with `config.identity_provider_unverified`, because that value names the acquisition flow a consumer completes. See [Gateway (trusted headers)](../identity/trusted-headers) and [OIDC](../identity/oidc/).

Setting the registry's provider to `injected-session-token` also requires `PODIUM_RUNTIME_KEYS_PATH`, which names the JSON file holding the trusted runtime signing keys. Write a record into it with `podium admin runtime register --keys-file`, ship the same file to every replica, and restart the process to pick a new key up. On the chart, `runtimeKeys.enabled` and `runtimeKeys.secretName` mount the file from a Secret. A registry that cannot read or parse the file aborts startup with `config.runtime_keys_unavailable`, as does an `injected-session-token` registry whose key set is empty.

### Runtime key algorithms

Each record names the JWS algorithm the runtime signs with, and its public key meets the requirement of that algorithm:

| Algorithm | Public key |
| --- | --- |
| `RS256`, `RS384`, `RS512` | RSA, at least 2048 bits |
| `ES256`, `ES384`, `ES512` | ECDSA on P-256, P-384, or P-521, matching the algorithm |
| `EdDSA` | Ed25519 |
| `ML-DSA-87` | ML-DSA-87, as a PKIX `PUBLIC KEY` PEM block |

Use `ES384`, `RS256` with an RSA key of at least 2048 bits, or `ML-DSA-87`. The algorithm is written exactly as in the table. `podium admin runtime register` refuses a key that does not meet the requirement and leaves the file unchanged. A record that does not meet it, written by hand or by an earlier release, aborts the registry's startup with `config.runtime_keys_unavailable` under every identity provider, and the message names the record's issuer and the remedy: replace the record's key or remove the record. `podium admin runtime register --keys-file` with the record's issuer replaces it. The registry verifies a runtime's token only under the algorithm of its record, so a token whose `alg` header names another algorithm is rejected with `auth.untrusted_runtime`. An `ML-DSA-87` token carries the ML-DSA-87 signature over the JWS signing input with the empty context string, as RFC 9964 specifies for JOSE.

For each identity, the registry composes the caller's effective view from every layer that identity is entitled to see, in precedence order. When several layers hold the same artifact ID, each holds its own copy, and the caller is served the copy of the first layer of the caller's resolution order that holds the ID, as [Copies of one ID in several layers](../content/layers#copies-of-one-id-in-several-layers) describes.

---

## Authoring loop

Each author follows these steps:

1. Edit `SKILL.md` for a skill or `ARTIFACT.md` for other types, plus any overlay and bundled resources, in a checkout of the layer's Git repo.
2. Open a PR against the tracked ref. CI runs `podium lint` as a required check.
3. Reviewers approve per the team's branch protection rules.
4. Merge.
5. The Git provider fires a webhook to the registry. The registry fetches the new commit and walks the diff. It runs lint as defense in depth, validates immutability, hashes content, stores the manifest and bundled resources, and indexes metadata.

Each consumer is set up as follows:

- It authenticates via OIDC: `podium login` runs once, and tokens cache in the keychain.
- It runs with `PODIUM_SIGNATURE_PROVIDER=registry-managed`, the default, and `PODIUM_SIGNATURE_VERIFY_KEY` set to the registry's public key, extracted as [Deploy the registry](#2-deploy-the-registry) shows. Without it, and without `PODIUM_VERIFY_SIGNATURES=never`, `podium-mcp` refuses to start with `config.signature_provider_unavailable`.
- Its consumer paths run as in [Configure your harness](../../consuming/configure-your-harness).
- Its effective view composes the admin layers (visibility-filtered), the user-defined layers, and the workspace local overlay.

---

## Related pages

- [Helm chart reference](helm-chart): the chart's values and how they reach the pod.
- [Backing services](../services/): the backing services and their alternatives.
- [Connecting layer sources](../content/layer-sources): hooking Git repositories and local paths into a registry.
- [Layered composition](../content/layers): composing the catalog from several sources.
- [Access control](../content/access-control): declaring and debugging who can see what.
- [Audit and observability](../operations/observability): audit destinations, metrics, tracing, notifications, and alerts.
- [Operations](../operations/): signing keys, backup and restore, upgrades, capacity, security review, and troubleshooting.
- [Progressive adoption](../progressive-adoption): staged on-ramp for governance features.
- [Extending](../services/extending): SPI plugins, the forward-compatibility constraints, and external-extension patterns.
- [OIDC](../identity/oidc/): per-IdP setup recipes.
