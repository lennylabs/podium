// Package vector implements the §4.7 RegistrySearchProvider SPI.
// Implementations persist (tenant_id, artifact_id, version,
// embedding) tuples and answer top-K cosine-similarity queries
// against a per-call query vector.
//
// Six built-in backends ship in this package:
//
//   - Memory:   in-process, used by tests and small standalone
//     deployments without a SQLite/Postgres-backed metadata store.
//   - PgVector: Postgres + pgvector extension. The default for the
//     standard deployment; collocated with the metadata store.
//   - SQLiteVec: SQLite + sqlite-vec extension. The default for
//     standalone; collocated with the metadata store.
//   - Pinecone:  managed cloud (REST API).
//   - Weaviate:  managed cloud (REST API).
//   - Qdrant:    managed cloud (REST API).
//
// Selection happens at the operator level via PODIUM_VECTOR_BACKEND.
// Switching backends requires a full `podium admin reembed` pass (no flags) because
// vectors are not portable across stores (cosine distance assumes
// the same embedding model + dimension on both ends).
package vector

import (
	"context"
	"errors"
)

// Errors returned by Provider implementations.
var (
	// ErrUnreachable wraps a transient backend failure.
	ErrUnreachable = errors.New("vector: backend unreachable")
	// ErrDimensionMismatch signals that the supplied vector
	// dimension does not match the backend's configured dimension.
	// Callers re-embed via the configured EmbeddingProvider when
	// this happens.
	ErrDimensionMismatch = errors.New("vector: dimension mismatch")
	// ErrInvalidArgument wraps malformed input (empty tenant id,
	// negative top_k, etc).
	ErrInvalidArgument = errors.New("vector: invalid argument")
)

// Match is one (artifact_id, version, distance) result returned by
// Query. Lower Distance is more similar; the conventional metric is
// cosine distance (1 - cosine similarity), bounded to [0, 2].
type Match struct {
	ArtifactID string
	Version    string
	// Layer is the layer the row was written for. It is empty for a row
	// written without one.
	Layer    string
	Distance float32
}

// Filter restricts a query to the rows of a set of layers. The backend
// applies it before it selects the top-K rows, so a row outside the set
// never takes the place of a row inside it (§4.7). The zero Filter matches no
// row, so a query that names no layers returns nothing; a maintenance path
// that reads every row of the tenant passes AnyLayer.
//
// Spec: §4.6, §4.7
type Filter struct {
	layers []string
	any    bool
}

// Layers returns the Filter that matches the rows of the named layers. With
// no names it matches no row.
func Layers(ids ...string) Filter {
	return Filter{layers: append([]string(nil), ids...)}
}

// AnyLayer returns the Filter that matches every row of the tenant, whatever
// its layer, including a row written without one. Only maintenance paths that
// act for the operator use it: re-embedding, the overlap computation, and a
// single-user local index.
func AnyLayer() Filter { return Filter{any: true} }

// Matches reports whether a row written for layerID passes the filter.
func (f Filter) Matches(layerID string) bool {
	if f.any {
		return true
	}
	for _, l := range f.layers {
		if l == layerID {
			return true
		}
	}
	return false
}

// MatchesNone reports whether the filter matches no row, so a backend can
// answer without a round trip.
func (f Filter) MatchesNone() bool { return !f.any && len(f.layers) == 0 }

// LayerIDs returns the layers the filter matches and true, or nil and false
// for AnyLayer.
func (f Filter) LayerIDs() ([]string, bool) {
	if f.any {
		return nil, false
	}
	return append([]string(nil), f.layers...), true
}

// Provider is the SPI implementations satisfy. All methods take a
// context first per §9.3 and are safe for concurrent use.
type Provider interface {
	// ID returns the backend identifier ("memory" | "pgvector" |
	// "sqlite-vec" | "pinecone" | "weaviate-cloud" | "qdrant-cloud").
	ID() string
	// Dimensions returns the configured vector dimension. Put and
	// Query reject vectors that don't match.
	Dimensions() int
	// Put inserts or updates the embedding for the (tenant, id,
	// version) tuple and records the layer the row belongs to. Re-Putting
	// the same tuple with a new vector is atomic per row (search continues
	// to return the prior vector until the upsert lands), and it replaces
	// the recorded layer.
	Put(ctx context.Context, tenantID, layerID, artifactID, version string, embedding []float32) error
	// Query returns the top-K nearest neighbours for vec among the
	// tenant's rows that filter matches. The backend applies the filter
	// before it selects the top K. Results are ordered by ascending
	// Distance.
	Query(ctx context.Context, tenantID string, vec []float32, topK int, filter Filter) ([]Match, error)
	// Delete removes the vector for the (tenant, id, version) tuple.
	// layerID is the layer the row was written for, empty for a row
	// written without one; a backend that keys its rows by layer (Pinecone)
	// needs it to find the row, and the others ignore it. Missing rows are
	// a no-op.
	Delete(ctx context.Context, tenantID, layerID, artifactID, version string) error
	// DeleteLayer removes every row of the tenant written for layerID,
	// artifact and domain rows alike, when the §8.4 purge removes the
	// layer. A layer with no rows is a no-op. An empty layerID is rejected
	// with ErrInvalidArgument, so the call never removes the rows that
	// record no layer.
	DeleteLayer(ctx context.Context, tenantID, layerID string) error
	// Close releases backend resources (DB pool, HTTP keep-alives,
	// etc). Safe to call more than once.
	Close() error
}

// TextVectorizer is the optional capability a vector backend implements
// when it embeds raw text server-side: Pinecone Integrated Inference, a
// Weaviate vectorizer module, or Qdrant Cloud Inference (§13.12). When a
// backend self-embeds, the registry sends text through PutText / QueryText
// and no separate embedding.Provider is required; the hosted model
// determines the vector dimension, so Dimensions reports 0 and the
// dimension checks are skipped on the text path.
type TextVectorizer interface {
	// SelfEmbeds reports whether server-side embedding is active (an
	// inference-model / vectorizer name is configured). A backend that
	// implements this interface but is configured storage-only returns
	// false, and the registry uses the precomputed-vector path instead.
	SelfEmbeds() bool
	// PutText upserts the (tenant, id, version) row of layerID from raw
	// text; the backend embeds it with the configured hosted model.
	PutText(ctx context.Context, tenantID, layerID, artifactID, version, text string) error
	// QueryText embeds text server-side and returns the top-K nearest rows
	// of the tenant that filter matches, ordered by ascending Distance.
	QueryText(ctx context.Context, tenantID, text string, topK int, filter Filter) ([]Match, error)
}

// SelfEmbeds reports whether v is a TextVectorizer with server-side
// embedding active. Nil-safe: a nil provider or a backend that does not
// self-embed returns false.
func SelfEmbeds(v Provider) bool {
	tv, ok := v.(TextVectorizer)
	return ok && tv.SelfEmbeds()
}

// ModelVersioned is the optional §4.7 "Model versioning and re-embedding"
// capability a backend implements to record the embedding model per row and
// restrict queries to the currently-configured model. The collocated backends
// (memory, sqlite-vec, pgvector) implement it so a model switch runs as an
// online re-embed: PutModel tags each new row with the current model id,
// QueryModel returns only current-model rows (plus legacy untagged rows, so an
// upgrade with no model change keeps serving), and PurgeModelExcept drops the
// stale model's rows once the re-embed completes. A managed backend that
// re-indexes per model need not implement it; the registry falls back to the
// plain Put / Query.
type ModelVersioned interface {
	// PutModel upserts the (tenant, id, version) row of layerID and tags it
	// with modelID.
	PutModel(ctx context.Context, tenantID, layerID, artifactID, version string, embedding []float32, modelID string) error
	// QueryModel returns the top-K nearest rows that filter matches and whose
	// model_id is modelID or is empty (a legacy row ingested before model
	// versioning), so a query during re-embed never scores a stale model's
	// vectors. An empty modelID matches every row (no restriction).
	QueryModel(ctx context.Context, tenantID string, vec []float32, topK int, modelID string, filter Filter) ([]Match, error)
	// PurgeModelExcept removes rows whose model_id differs from modelID,
	// returning the count purged. Called after a full re-embed completes to
	// drop the stale model's vectors. An empty modelID purges nothing.
	PurgeModelExcept(ctx context.Context, tenantID, modelID string) (int, error)
}

// ModelVersionedOf returns v as a ModelVersioned backend when it implements the
// capability. Nil-safe.
func ModelVersionedOf(v Provider) (ModelVersioned, bool) {
	mv, ok := v.(ModelVersioned)
	return mv, ok
}

// QueryRowLimiter is the optional capability a backend implements to report
// the largest topK it accepts in one Query, QueryModel, or QueryText call. A
// computation that widens its query, such as the §7.3.1 overlap computation,
// asks no more rows than this, because a larger request fails on a backend
// that enforces the limit, or comes back short on one that clamps it and so
// reads as an index with no further rows.
type QueryRowLimiter interface {
	// MaxQueryRows returns the per-query row limit, or 0 when the backend
	// accepts any topK.
	MaxQueryRows() int
}

// MaxQueryRowsOf returns v's per-query row limit, or 0 when v does not
// implement QueryRowLimiter or accepts any topK. Nil-safe.
//
// Spec: §7.3.1
func MaxQueryRowsOf(v Provider) int {
	if l, ok := v.(QueryRowLimiter); ok {
		return max(l.MaxQueryRows(), 0)
	}
	return 0
}

// managedMaxQueryRows is the topK limit the managed backends report. Pinecone
// accepts a topK of at most 1,000 on a query that includes metadata, which
// its /query call does, and its /records search returns the same fields. The
// Qdrant `limit` and the Weaviate `limit` have no fixed maximum in their
// clients here (Weaviate's server caps results at its QUERY_MAXIMUM_RESULTS
// setting), so they report the same conservative figure: a request of up to
// 1,000 rows stays within the limits a hosted instance applies by default.
const managedMaxQueryRows = 1000

// validateQueryDim checks a query vector against the configured dimension. A
// self-embedding backend opened with no local dimension (dim 0) accepts a
// non-empty vector of any length: its hosted model fixes the dimension, and
// the §7.3.1 overlap computation queries it with a vector the index itself
// returned (VectorReader).
func validateQueryDim(v []float32, dim int) error {
	if len(v) == 0 {
		return ErrDimensionMismatch
	}
	if dim == 0 {
		return nil
	}
	return validateDim(v, dim)
}

// validateDim returns ErrDimensionMismatch when v's length doesn't
// match the configured dimension. Backends call this on every Put /
// Query so the error surface is consistent.
func validateDim(v []float32, dim int) error {
	if len(v) != dim {
		return ErrDimensionMismatch
	}
	return nil
}
