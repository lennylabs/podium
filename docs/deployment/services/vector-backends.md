---
title: Vector backends
nav_order: 1
description: Choose, configure, and migrate the vector backend a single-node or clustered registry uses for hybrid search.
---

# Vector backends

This page covers the vector backend behind the registry's hybrid search. It explains how to choose a backend, how to configure Pinecone, Weaviate Cloud, or Qdrant Cloud, and how to move a running deployment to another backend or embedding model. It is for operators of a single-node or clustered registry.

---

## How vector search runs

Vector search runs inside the registry process. `podium sync`, the SDKs, and the MCP server never connect to the registry's vector backend directly. They reach the registry over HTTP, and the registry queries its own vector store.

The MCP server opens a vector backend of its own only for the workspace-local overlay index. [Local-overlay search on the MCP server](#local-overlay-search-on-the-mcp-server) covers that path.

A filesystem-source registry has no registry-side vector search, because no registry process runs to answer a query.

### Layer filtering

Every vector the registry writes records the layer of the artifact or `DOMAIN.md` it embeds. On Pinecone, Weaviate Cloud, and Qdrant Cloud an ingest embeds no `DOMAIN.md`: it deletes a layer's embedding of a `DOMAIN.md` it stores new or changed, and `podium admin reembed` writes the embeddings. Until the deletion succeeds, the embedding is marked as pending deletion and `search_domains` does not read it; later ingests and the store retention sweep retry the deletion. A search asks the backend only for vectors of the layers the caller can see, and the backend applies that restriction before it selects the nearest vectors, so vectors of layers the caller cannot see do not change the caller's results. Each backend stores the layer as follows:

| Backend | Where the layer is stored |
|:--|:--|
| pgvector | The `layer` column of `vec_artifacts`, indexed with `tenant_id`. |
| sqlite-vec | The `layer` column of `vec_index`. |
| Pinecone | The `layer` metadata field, which the query filters with `$in`. |
| Weaviate Cloud | The `layer` text property of each object, with `field` tokenization. |
| Qdrant Cloud | The `layer` payload field. The registry creates keyword payload indexes on `tenant_id` and `layer` at startup. |

When the store retention sweep purges an unregistered layer at the end of its recovery window, it deletes that layer's vectors from the backend first, and purges the layer's records only after the deletion succeeds: a `DELETE` by layer on pgvector and sqlite-vec, a list of the vector IDs under the layer's prefix and a delete by ID on Pinecone (an index that does not list by prefix gets a delete by metadata filter), a delete by payload filter on Qdrant Cloud, and a batch delete on Weaviate Cloud. Weaviate Cloud deletes by layer only from a collection whose `layer` property has `field` tokenization. A layer whose deletion fails is deferred alone and retried on the next run; the other layers purge.

A search reads at most `PODIUM_VECTOR_SEARCH_MAX_ROWS` vectors, 1000 by default, across the requests it makes when the first request returns too few usable matches. The [configuration reference](../../reference/configuration) lists the variable.

### Vector keys

Each backend keys a vector by its tenant, its layer, its artifact ID, and its version, so the vectors of two layers never share a key. A `DOMAIN.md` vector takes the domain path as its artifact ID and `@domain:<layer>` as its version.

| Backend | Key of a vector |
|:--|:--|
| pgvector | The primary key of `vec_artifacts`: `(tenant_id, layer, artifact_id, version)`. |
| sqlite-vec | The primary key of `vec_index`: `(tenant_id, layer, artifact_id, version)`. |
| Pinecone | The vector ID `<tenant>/<layer>/<artifact>@<version>`, with the tenant and the layer URL-path-escaped. |
| Weaviate Cloud | The object ID: a UUID formed from the first 16 bytes of the SHA-256 digest of the Pinecone ID, with the version nibble set to 8. |
| Qdrant Cloud | The point ID, formed as on Weaviate Cloud. |

Until the per-layer keys admit two copies of one artifact version, pgvector and sqlite-vec also hold a unique index over tenant, artifact ID, and version, so a write under a second layer is refused and leaves the first layer's vector in place.

A vector written by a release before the per-layer keys matches no search until the key migration `vector-keys-1` moves it. On pgvector and sqlite-vec the migration gives each such vector the layer of the stored version that holds its artifact ID and version, deletes the vectors no stored version or `DOMAIN.md` record holds, and rebuilds the key, before the registry serves. On Pinecone, Weaviate Cloud, and Qdrant Cloud it records a work list of the stored versions before the registry serves, and after the registry serves a background pass, which runs with the outbox drain at `PODIUM_VECTOR_OUTBOX_INTERVAL_SECONDS`, moves each version's vector from its earlier ID to its per-layer ID. The pass queues a version for an embedding when its earlier vector is missing, and it never moves a vector over a newer one. The [upgrade notes](../operations/upgrade-notes#vector-search-restricted-to-visible-layers) give the steps.

---

## Choosing a backend

`PODIUM_VECTOR_BACKEND` selects the backend for a deployment. The default binary ships every backend in this table.

| Backend | `PODIUM_VECTOR_BACKEND` | Default |
|:--|:--|:--|
| pgvector, collocated with the Postgres metadata store | `pgvector` | When the metadata store is Postgres |
| sqlite-vec, collocated with the embedded SQLite metadata store | `sqlite-vec` | When the metadata store is not Postgres |
| Pinecone | `pinecone` | No |
| Weaviate Cloud | `weaviate-cloud` | No |
| Qdrant Cloud | `qdrant-cloud` | No |

The choice affects operations in these ways:

- The collocated backends need no external service. They tag each vector with its embedding model, so `podium admin reembed` can change the model in place.
- A managed backend needs a fresh index or collection for any embedding-model change. [Switching backends on a running deployment](#switching-backends-on-a-running-deployment) has the procedure.
- A managed backend can compute embeddings itself, which removes the need for an external embedding provider. [Self-embedding and storage-only modes](#self-embedding-and-storage-only-modes) explains the two modes.
- The managed service's costs, identity, and quotas are the operator's responsibility.

A custom backend registers through the `RegistrySearchProvider` SPI, which [Extending](extending#spis) covers.

The [local](../modes/local) deployment mode cannot use a managed vector backend, because `podium sync` materializes and never queries a vector store. For hybrid search against a managed backend without the full clustered stack, run `podium serve --standalone` against the same directory and configure the vector backend on that process.

---

## Self-embedding and storage-only modes

Each managed backend runs in one of two modes. The backend's inference-model variable selects the mode: set means self-embedding, unset means storage-only.

| Mode | What computes the embeddings | Embedding provider |
|:--|:--|:--|
| Self-embedding | The backend, from the text projection the registry submits. Pinecone Integrated Inference, Weaviate Cloud vectorizers, and Qdrant Cloud Inference all provide this. | Not required |
| Storage-only | The registry, through the configured `EmbeddingProvider`. The backend stores the vectors. | Required: `PODIUM_EMBEDDING_PROVIDER` set to `openai`, `voyage`, `cohere`, or `ollama` |

### Embedding-provider precedence

An explicitly configured embedding provider overrides the mode selection. When `PODIUM_EMBEDDING_PROVIDER` names a provider, or `registry.yaml` carries an `embedding_provider:` block, the registry builds that embedder. It opens the backend at the embedder's dimension and writes vectors it computed itself, even though the inference-model variable is set. The managed index is sized for the hosted model, so it rejects vectors of a different dimension.

On a self-embedding deployment, leave `PODIUM_EMBEDDING_PROVIDER` unset or set it to `none`. The per-mode default (`ollama` on a single node, `openai` on a clustered deployment) applies only while the variable is unset and no `embedding_provider:` block is present, so the default is not an override.

### Disabling embeddings

Setting `PODIUM_EMBEDDING_PROVIDER` to the empty string or to `none` disables the registry-side embedder. The effect depends on the backend:

- On a storage-only backend, search degrades to BM25 over manifest text.
- On a self-embedding backend (`pinecone`, `weaviate-cloud`, or `qdrant-cloud` with its inference-model or vectorizer variable set), the backend keeps embedding server-side, so hybrid search continues.

To force BM25-only search regardless of the configured backend, set `PODIUM_NO_EMBEDDINGS=true` or pass `--no-embeddings` to `podium serve`.

---

## Prerequisites for a managed backend

- A registry process, either on a [single node](../modes/single-node) through `podium serve --standalone` or on a [clustered](../modes/clustered) deployment.
- An account on the managed service, with an empty index or collection prepared as that service's documentation describes.
- The API key and endpoint for the index or collection.

---

## Pinecone

Set these variables in the registry's environment:

| Variable | Description | Default |
|:--|:--|:--|
| `PODIUM_VECTOR_BACKEND` | Set to `pinecone`. | — |
| `PODIUM_PINECONE_API_KEY` | Pinecone API key. | required |
| `PODIUM_PINECONE_INDEX` | Index name. | required |
| `PODIUM_PINECONE_HOST` | Index host URL (Pinecone serverless). | auto-resolved from the index name |
| `PODIUM_PINECONE_NAMESPACE` | Namespace prefix used per tenant. | `default` |
| `PODIUM_PINECONE_INFERENCE_MODEL` | Hosted model name to enable Integrated Inference. | unset (storage-only mode) |

### Single node with Pinecone

```bash
export PODIUM_VECTOR_BACKEND=pinecone
export PODIUM_PINECONE_API_KEY=pcn-...
export PODIUM_PINECONE_INDEX=podium-dev
export PODIUM_PINECONE_INFERENCE_MODEL=multilingual-e5-large  # optional

podium serve --standalone --layer-path ~/podium-artifacts/
```

This setup runs as a single binary with embedded SQLite metadata and filesystem object storage, and Pinecone holds the artifact embeddings. It requires no Postgres, and with self-embedding on it requires no separate embedding service.

For storage-only mode, omit `PODIUM_PINECONE_INFERENCE_MODEL` and configure an embedding provider:

```bash
export PODIUM_EMBEDDING_PROVIDER=openai
export OPENAI_API_KEY=sk-...
```

### Clustered with Pinecone

A clustered deployment configures the backend in the registry's config file, or, on the [Helm chart](#pinecone-on-the-helm-chart), through chart values and the chart's Secret.

The registry reads `~/.podium/registry.yaml` unless `PODIUM_CONFIG_FILE` names another path. The `podium-server` binary has no `--config` option. A hand-rolled clustered deployment that keeps the file at `/etc/podium/registry.yaml` therefore sets `PODIUM_CONFIG_FILE=/etc/podium/registry.yaml` in the registry's environment. `podium serve --config <path>` sets the same variable. Every server key nests under `registry:`, as [Configuration → File layout](../../reference/configuration#file-layout) states.

```yaml
registry:
  endpoint: https://podium.acme.com
  bind: 0.0.0.0:8080

  store:
    type: postgres
    dsn: ${PODIUM_POSTGRES_DSN}

  object_store:
    type: s3
    bucket: acme-podium
    region: us-east-1

  vector_backend:
    type: pinecone
    api_key: ${PODIUM_PINECONE_API_KEY}
    index: acme-prod
    namespace: acme  # prefix; the registry appends the tenant ID
    inference_model: multilingual-e5-large  # enables self-embedding

  # Omitted because the vector backend above self-embeds.
  # embedding_provider:
  #   type: openai
  #   api_key: ${OPENAI_API_KEY}
  #   model: text-embedding-3-large

  identity_provider:
    type: oidc-jwt
    issuer: https://acme.okta.com/oauth2/default
    audience: https://podium.acme.com
```

Environment variables and CLI flags override file values. Use `${ENV_VAR}` interpolation for secrets.

`PODIUM_SIGN_KEY_PATH` has no config-file key. Set it in the registry's environment to name the deployment's one signing key file, or set `PODIUM_SIGN=none`. The registry refuses to start with signing on, a Postgres store, and no key path. [Clustered → Deploy the registry](../modes/clustered#2-deploy-the-registry) shows how to generate the key file, and [Delivery signing keys](../../signing-and-attestation/registry/delivery-keys) covers backing it up and rotating it.

#### Pinecone on the Helm chart

The Helm chart configures the registry through environment variables and mounts no `registry.yaml`, so the config file above and `PODIUM_CONFIG_FILE` do not apply to a chart deployment. Select the backend in the chart values:

```yaml
# values.yaml overrides
config:
  vectorBackend:
    type: pinecone    # renders PODIUM_VECTOR_BACKEND
  embeddingProvider:
    type: none        # the chart default; Pinecone embeds with its hosted model
```

Put `PODIUM_PINECONE_API_KEY`, `PODIUM_PINECONE_INDEX`, and, as needed, `PODIUM_PINECONE_NAMESPACE`, `PODIUM_PINECONE_HOST`, and `PODIUM_PINECONE_INFERENCE_MODEL` in the Secret that `existingSecret` names. The chart passes that Secret to the pod through `envFrom`. A non-secret value such as the index name can go in `extraEnv` instead, which takes precedence over the Secret.

For storage-only mode, omit `PODIUM_PINECONE_INFERENCE_MODEL`, set `config.embeddingProvider.type` to `openai`, `voyage`, `cohere`, or `ollama`, and add that provider's key to the same Secret. A Weaviate Cloud or Qdrant Cloud backend follows the same pattern with `config.vectorBackend.type` set to `weaviate-cloud` or `qdrant-cloud` and that backend's variables in the Secret. [Helm chart reference → How values reach the pod](../modes/helm-chart#how-values-reach-the-pod) covers which values the chart renders and how they interact with the Secret.

---

## Weaviate Cloud

Set these variables in the registry's environment:

| Variable | Description | Default |
|:--|:--|:--|
| `PODIUM_VECTOR_BACKEND` | Set to `weaviate-cloud`. | — |
| `PODIUM_WEAVIATE_URL` | Cluster REST URL. | required |
| `PODIUM_WEAVIATE_API_KEY` | API key. | required |
| `PODIUM_WEAVIATE_COLLECTION` | Collection name. | required |
| `PODIUM_WEAVIATE_GRPC_URL` | gRPC endpoint. Reserved and not currently read; the Weaviate backend uses the REST data plane. | derived from the REST URL |
| `PODIUM_WEAVIATE_VECTORIZER` | Vectorizer module (`text2vec-openai`, `text2vec-weaviate`, and similar) to enable self-embedding. | unset (storage-only mode) |

At startup the registry creates the collection when it does not exist, with the `tenantId`, `artifactId`, `version`, and `layer` properties as `text` with `field` tokenization, a `content` property for the vectorizer, and null-state indexing. It adds a missing `tenantId` or `layer` property to an existing collection with `field` tokenization. A filter on a property with `word` tokenization matches any value that shares a word, so the registry logs a startup warning that names such a property. Weaviate cannot change the tokenization of an existing property: delete the collection and let the registry create it at the next start, or create it with the properties above, and then run `podium admin reembed` with no flags in every tenant.

### Single node with Weaviate Cloud

```bash
export PODIUM_VECTOR_BACKEND=weaviate-cloud
export PODIUM_WEAVIATE_URL=https://acme.weaviate.network
export PODIUM_WEAVIATE_API_KEY=wv-...
export PODIUM_WEAVIATE_COLLECTION=PodiumArtifacts
export PODIUM_WEAVIATE_VECTORIZER=text2vec-weaviate  # optional

podium serve --standalone --layer-path ~/podium-artifacts/
```

### Clustered with Weaviate Cloud

```yaml
  # Extract from registry.yaml; nests under the top-level `registry:` mapping.
  vector_backend:
    type: weaviate-cloud
    url: ${PODIUM_WEAVIATE_URL}
    api_key: ${PODIUM_WEAVIATE_API_KEY}
    collection: PodiumArtifacts
    inference_model: text2vec-weaviate  # the vectorizer module; enables self-embedding
```

The config-file key is `inference_model:` for every self-embedding backend. `PODIUM_WEAVIATE_VECTORIZER` is the environment-variable form of the same setting.

For storage-only mode, omit `inference_model:` and add an `embedding_provider:` block as in the Pinecone example.

---

## Qdrant Cloud

Set these variables in the registry's environment:

| Variable | Description | Default |
|:--|:--|:--|
| `PODIUM_VECTOR_BACKEND` | Set to `qdrant-cloud`. | — |
| `PODIUM_QDRANT_URL` | Cluster REST URL. | required |
| `PODIUM_QDRANT_API_KEY` | API key. | required |
| `PODIUM_QDRANT_COLLECTION` | Collection name. | required |
| `PODIUM_QDRANT_GRPC_PORT` | gRPC port. Reserved and not currently read; the Qdrant backend uses the REST data plane. | `6334` |
| `PODIUM_QDRANT_INFERENCE_MODEL` | Hosted Cloud Inference model name to enable self-embedding. | unset (storage-only mode) |

### Single node with Qdrant Cloud

```bash
export PODIUM_VECTOR_BACKEND=qdrant-cloud
export PODIUM_QDRANT_URL=https://acme.eu-central.aws.cloud.qdrant.io:6333
export PODIUM_QDRANT_API_KEY=qdr-...
export PODIUM_QDRANT_COLLECTION=podium_artifacts
export PODIUM_QDRANT_INFERENCE_MODEL=bge-small-en  # optional

podium serve --standalone --layer-path ~/podium-artifacts/
```

### Clustered with Qdrant Cloud

```yaml
  # Extract from registry.yaml; nests under the top-level `registry:` mapping.
  vector_backend:
    type: qdrant-cloud
    url: ${PODIUM_QDRANT_URL}
    api_key: ${PODIUM_QDRANT_API_KEY}
    collection: podium_artifacts
    inference_model: bge-small-en  # enables self-embedding
```

---

## Switching backends on a running deployment

Migration between backends works in either direction. When the configured backend or embedding model changes, run `podium admin reembed` to repopulate the vectors from the canonical text projections:

```bash
podium admin reembed --registry https://podium.acme.com
# or scope to a window
podium admin reembed --since 2026-01-01T00:00:00Z --registry https://podium.acme.com
```

With no `--artifact`, the command runs a tenant-wide pass, and `--only-missing` and `--since` compose to scope it. `--artifact` re-embeds a single artifact and requires `--version` alongside it. The registry emits `embedding.reembed_in_progress` events for progress monitoring.

The previous backend can stay in place during cut-over, or it can be torn down after re-embedding completes.

When the [semantic overlap](#semantic-overlap) check is on, a re-embed pass also recomputes the overlap records of every artifact it re-embeds. A pass scoped with `--only-missing` or `--since` recomputes no records and leaves them to the periodic sweep.

### Model changes on pgvector and sqlite-vec

Model versioning applies to the collocated backends only. `pgvector` and `sqlite-vec` tag each row with the embedding model. While a re-embed is in flight, they restrict a query to the current model. They drop the previous model's rows once a full pass completes without a failure. A full pass in which an embedding failed purges nothing, so each artifact whose new embedding failed keeps the row it had until a later full pass completes without a failure. A kept row is not searched under the new model: the artifact matches no vector search until a re-embed writes it, and the row serves a rollback to the previous model. While one artifact's embedding keeps failing, every full pass keeps the previous model's rows of the whole tenant. The `failed` list that `podium admin reembed` prints names each such artifact, its version, and the reason. Fix the artifact so that it embeds, or remove it from its layer, and run `podium admin reembed` with no flags; the pass that completes without a failure purges the previous model's rows. A pass scoped with `--only-missing` or `--since` purges nothing.

### Model changes on Pinecone, Weaviate Cloud, and Qdrant Cloud

The managed backends carry no model tag, so the registry neither filters their query results by model nor purges the previous model's vectors. Any embedding-model change on one of them needs a fresh index or collection, whether or not the change alters the dimension.

Every tenant shares the configured index or collection. Repointing the registry therefore affects every tenant at once, while a re-embed pass covers only the caller's tenant.

To change the embedding model on a managed backend:

1. Create a fresh index or collection for the new model's dimension and, on a self-embedding deployment, for its hosted model.
2. Point the registry at it through `PODIUM_PINECONE_INDEX`, `PODIUM_WEAVIATE_COLLECTION`, or `PODIUM_QDRANT_COLLECTION`. When `PODIUM_PINECONE_HOST` is set explicitly, point it at the new index as well.
3. Restart the registry.
4. In each provisioned tenant, run `podium admin reembed` with no scoping flag, as an identity that holds the `admin` role in that tenant. The command returns when the pass ends.
5. Check that the `failed` list in the result is empty. Re-run the command when it is not.
6. Delete the old index only after every tenant's pass reports an empty `failed` list. Until then, the old index is the only populated index to roll back to.

A new `PODIUM_PINECONE_NAMESPACE` prefix does not substitute for a new index, because every namespace lives in the same index and shares its dimension and hosted model.

### Search during a re-embed

| Situation | Search behavior |
|:--|:--|
| Fresh index, the tenant's pass is in progress | BM25 over the whole catalog, fused with vector matches from only the artifacts already re-embedded |
| Fresh index, the tenant's pass has not started | BM25 matches only |
| Existing managed index, dimension unchanged | Vectors from both models are scored together |
| Existing managed index, dimension changed | The index rejects the new vectors, and search runs BM25 only |

The search response reports none of these conditions (see [Operational notes](#operational-notes)).

### Write consistency on managed backends

Every managed service is a non-collocated backend. For these backends, ingest writes go through a transactional outbox. The manifest commit and a `vector_pending` row land in the same metadata-store transaction, and a background worker drives the write to the vector backend. The outbox keeps the metadata commit and the vector write consistent under failure. A row records the error of its last failed attempt, and the registry removes URL userinfo, URL query strings, the password of a key/value connection string (`password=...`), and every configured secret value from that text before it stores or logs it. A configured connection string also contributes its password as a secret value, so a DSN quoted only in part loses its password too.

---

## Semantic overlap

The `lint.semantic_overlap` check reads the search index this page configures. It is off by default, and `PODIUM_LINT_SEMANTIC_OVERLAP=on` turns it on. The check uses the backend and the embedding model that search uses, so it adds no second index and no second embedding of the catalog. Computing an artifact queries the index for the nearest rows of other served artifacts, widening the query past rows of earlier versions, and stores one overlap record per peer found in the `semantic_overlap_records` table of the metadata store. [Finding overlapping artifacts](../../managing/overlap#turn-on-the-semantic-check) describes the check, and [Lint](../../reference/configuration#lint) in the configuration reference lists its variables.

The widening asks no more rows than the backend accepts in one query: 1000 on `sqlite-vec` and Pinecone, 1000 as a conservative cap on Qdrant Cloud and Weaviate Cloud, and no limit on `pgvector`. A failed widened query keeps the peers the earlier queries found.

The registry queries with the artifact's stored vector on every backend that can return it. Every built-in backend returns stored vectors, a self-embedding Pinecone, Weaviate Cloud, or Qdrant Cloud index included, so scores are symmetric cosine similarities and identical texts score 1. A custom self-embedding backend that cannot return a stored vector is queried with the artifact's projection text, and its query-to-passage scores are asymmetric and stay below 1 for identical texts. A custom backend that can neither return a stored vector nor query with text fails the computation with an error, which the registry logs and counts as failed, and the artifact keeps its existing records. Every similarity is limited to the range 0 to 1. Each backend computes the similarity as follows:

- `pgvector` and `sqlite-vec` compute the cosine similarity from the stored vectors, whatever distance their nearest-neighbour index orders by.
- `sqlite-vec` orders candidates by Euclidean distance. With an embedding model that does not normalize its vectors, the candidate set can miss a close cosine neighbour. Any other index that orders by Euclidean distance has the same limit.
- A managed backend reports a score in the metric its index or collection was created with, and the registry takes one minus the reported distance as the similarity. That value is the cosine similarity only when the metric is cosine. Create the Pinecone index, the Weaviate Cloud collection, or the Qdrant Cloud collection with the cosine metric before turning the check on, and leave the check off on an index that uses another metric.

The check needs an embedding source. A registry with `PODIUM_LINT_SEMANTIC_OVERLAP=on`, a storage-only or collocated backend, and `PODIUM_EMBEDDING_PROVIDER` set to the empty string or `none` refuses to start with `config.invalid`, and the message names the configured value. A self-embedding backend is its own embedding source.

When the registry computes depends on the backend:

- On `pgvector` and `sqlite-vec`, an ingest computes each artifact it stores as a new version within the cycle and reports `lint.semantic_overlap` among its non-blocking advisories.
- On a managed backend, including a self-embedding one, the registry computes the artifacts an outbox pass wrote once that pass ends. An ingest on a managed backend therefore reports no `lint.semantic_overlap` diagnostic, and two artifacts of one cycle find each other once both vectors are written. The computation uses the vector the outbox row carries when it has one, so it reads nothing back. When it reads a stored vector that the backend does not return yet, as an eventually consistent backend such as Pinecone can right after a write, the outbox retries it on its next five passes and then leaves it to the sweep.
- The startup ingest computes no overlap. Once it completes, the registry runs one sweep pass in the background, whether or not the periodic sweep is on.
- On every backend, a sweep runs every `PODIUM_LINT_SEMANTIC_REFRESH_INTERVAL` (24 hours by default) and computes each served artifact whose last computation is missing or was for another version or embedding model, or that owns a record naming a version that is no longer served. It deletes the records of artifacts that are no longer served. Every replica runs the sweep and delays its periodic passes by a random offset from zero up to a tenth of the interval, drawn once at startup. Replicas that compute one artifact at once store the same result.
- Neither the startup pass nor the sweep runs when the check is off or no search index is configured.
- The startup pass and the sweep skip an artifact whose vector the outbox has not written, because the outbox write computes it. Such an artifact counts as neither computed nor failed, and the pass log reports it as `skipped N whose vectors the outbox has not written`.
- A full `podium admin reembed` pass recomputes every artifact it re-embeds, and `podium admin rebuild-overlap` attempts every served artifact of the tenant, including one whose vector is not written yet.

A failed index query leaves the artifact's existing records in place and does not fail the ingest. The registry logs the failure with the artifact ID and the step that failed, `stored-vector read`, `neighbour query`, or `scoring`, and the next sweep computes the artifact again. A record whose embedding model is not the configured model is not reported, so an embedding-model change hides the old records until the sweep or a re-embed replaces them. `podium admin migrate-to-standard` copies no overlap records, and the target registry's sweep computes them.

---

## Local-overlay search on the MCP server

The MCP server can use a managed vector backend independently of the registry, to improve semantic recall for the workspace-local overlay (`.podium/overlay/`). The same `PODIUM_VECTOR_BACKEND` and per-backend variables apply when the MCP server is configured with `LocalSearchProvider` against an external backend.

The overlay index also requires `PODIUM_EMBEDDING_PROVIDER` to name a provider, because the MCP server computes overlay vectors locally. The MCP server leaves the overlay BM25-only when either variable is unset or set to `none`. The self-embedding mode described above does not apply to this path.

This index is independent of the registry-side backend and affects only how local-overlay manifests are indexed. The MCP server merges registry-side `search_artifacts` results in by reciprocal rank fusion regardless. The MCP server still requires a server-backed registry, so this path does not add search to the [local](../modes/local) deployment mode.

---

## Operational notes

- Podium does not proxy credentials to the managed service and does not enforce per-tenant cost ceilings on the backend.
- If the configured vector backend is unreachable and no embedding provider is configured for storage-only fallback, search degrades to BM25 over manifest text.
- A caller cannot detect that fallback from the response. The `search_artifacts` and `search_domains` response bodies carry no degraded field, and no response header reports it.
- The registry records the condition in its startup log: `warning: vector search disabled: <error>` when the backend fails to open, and `keyword search: embeddings disabled (BM25-only; no embedding provider)` when no backend is wired.
- A backend that becomes unreachable after startup logs nothing per request, so alert on the backend service's own availability.
- Search QPS, latency, and recall depend on the backend's index configuration (shard count, replicas, and dimensionality). [Capacity](../operations/capacity) covers capacity planning across the registry as a whole.
