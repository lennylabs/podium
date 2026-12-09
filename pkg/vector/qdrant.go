package vector

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"

	"github.com/lennylabs/podium/pkg/cryptoprofile"
	"github.com/lennylabs/podium/pkg/outbound"
)

// Qdrant is the §4.7 Qdrant Cloud vector backend. Uses Qdrant's
// REST API; the gRPC variant is faster but adds dependency weight.
//
// Per-tenant isolation uses a `tenant_id` payload filter combined
// with a single shared collection. Qdrant supports proper
// multi-tenant collections too; switching to the dedicated mode is
// a deployment-side configuration change.
type Qdrant struct {
	URL        string
	APIKey     string
	Collection string
	Dim        int
	// InferenceModel enables Qdrant Cloud Inference (§13.12
	// PODIUM_QDRANT_INFERENCE_MODEL). When set, points carry text + model
	// and Qdrant embeds them server-side; Dim is unused (0).
	InferenceModel string
	Client         *http.Client

	// tenantIndexMu guards tenantIndexDone, a per-process latch for the
	// best-effort creation of the tenant_id payload index. §4.7.1 isolation
	// filters every read by tenant_id, and Qdrant requires a keyword payload
	// index on a filtered field for the Cloud Inference query path; without it a
	// self-embedding query returns "Index required but not found for tenant_id".
	// The latch is set only after a successful create (which is idempotent), so a
	// transient failure on the first write retries on the next one rather than
	// permanently disabling indexing.
	tenantIndexMu   sync.Mutex
	tenantIndexDone bool
}

// QdrantConfig is the constructor input.
type QdrantConfig struct {
	URL        string
	APIKey     string
	Collection string
	Dimensions int
	// InferenceModel, when set, enables self-embedding (§13.12). The hosted
	// model determines the dimension, so Dimensions may be 0.
	InferenceModel string
}

// NewQdrant returns a configured Qdrant backend.
func NewQdrant(cfg QdrantConfig) (*Qdrant, error) {
	if cfg.URL == "" {
		return nil, fmt.Errorf("vector.qdrant: URL is required")
	}
	if cfg.Collection == "" {
		return nil, fmt.Errorf("vector.qdrant: Collection is required")
	}
	// §13.12: with Cloud Inference the hosted model fixes the dimension, so
	// a self-embedding backend needs no local dimension.
	if cfg.Dimensions <= 0 && cfg.InferenceModel == "" {
		return nil, fmt.Errorf("vector.qdrant: Dimensions must be > 0")
	}
	return &Qdrant{
		URL:            strings.TrimRight(cfg.URL, "/"),
		APIKey:         cfg.APIKey,
		Collection:     cfg.Collection,
		Dim:            cfg.Dimensions,
		InferenceModel: cfg.InferenceModel,
	}, nil
}

// ID returns "qdrant-cloud".
func (*Qdrant) ID() string { return "qdrant-cloud" }

// Dimensions returns the configured dimension (0 in self-embedding mode).
func (q *Qdrant) Dimensions() int { return q.Dim }

// SelfEmbeds reports whether Cloud Inference is configured.
func (q *Qdrant) SelfEmbeds() bool { return q.InferenceModel != "" }

func (q *Qdrant) client() *http.Client {
	if q.Client != nil {
		return q.Client
	}
	return outbound.Default().Client(cryptoprofile.Vector)
}

func (q *Qdrant) doJSON(ctx context.Context, method, path string, body any) ([]byte, error) {
	var rdr io.Reader
	if body != nil {
		buf, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		rdr = bytes.NewReader(buf)
	}
	req, err := http.NewRequestWithContext(ctx, method, q.URL+path, rdr)
	if err != nil {
		return nil, err
	}
	if q.APIKey != "" {
		req.Header.Set("api-key", q.APIKey)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	resp, err := q.client().Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUnreachable, err)
	}
	defer func() { _ = resp.Body.Close() }()
	respBody, _ := io.ReadAll(resp.Body)
	if resp.StatusCode/100 != 2 {
		return nil, fmt.Errorf("%w: HTTP %d: %s", ErrUnreachable, resp.StatusCode, string(respBody))
	}
	return respBody, nil
}

// pointID returns the point ID of the (tenant, layer, id, version) row: the
// per-layer key UUID (§4.7 Vector keys). Qdrant accepts a UUID string as a
// point ID.
func (q *Qdrant) pointID(tenantID, layerID, artifactID, version string) string {
	return keyUUID(tenantID, layerID, artifactID, version)
}

// oldPointID returns the numeric point ID that a release before the
// per-layer keys gave the (tenant, id, version) row: FNV-64 of the tuple,
// with no layer. The vector-keys-1 drain reads and deletes the vectors under
// those IDs (§13.4).
func oldPointID(tenantID, artifactID, version string) uint64 {
	return fnv64(tenantID + "/" + artifactID + "@" + version)
}

// ensureTenantIndex creates the tenant_id and layer keyword payload indexes
// once per process. Qdrant rejects a filtered Cloud Inference query when a
// filtered field has no payload index ("Index required but not found for
// tenant_id"), and the indexes also speed the storage-only filters at scale.
// The PUT is idempotent: Qdrant treats a re-create of an existing index as a
// completed no-op. The success latch is set only after both creates return
// no error, so a transient outage retries on the next call rather than
// permanently disabling indexing. Prepare runs it at startup, and the writes
// and the filtered reads run it again until it has succeeded, so the
// constructor stays network-free.
func (q *Qdrant) ensureTenantIndex(ctx context.Context) error {
	q.tenantIndexMu.Lock()
	defer q.tenantIndexMu.Unlock()
	if q.tenantIndexDone {
		return nil
	}
	for _, field := range []string{"tenant_id", "layer"} {
		body := map[string]any{"field_name": field, "field_schema": "keyword"}
		if _, err := q.doJSON(ctx, http.MethodPut,
			fmt.Sprintf("/collections/%s/index?wait=true", q.Collection), body); err != nil {
			return fmt.Errorf("qdrant: create %s payload index: %w", field, err)
		}
	}
	q.tenantIndexDone = true
	return nil
}

// Prepare creates the tenant_id and layer payload indexes at startup (§13.12).
//
// Spec: §13.12
func (q *Qdrant) Prepare(ctx context.Context) error { return q.ensureTenantIndex(ctx) }

// Put upserts via PUT /collections/<col>/points with a single point whose
// payload carries the row's layer.
func (q *Qdrant) Put(ctx context.Context, tenantID, layerID, artifactID, version string, vec []float32) error {
	if tenantID == "" || artifactID == "" || version == "" {
		return ErrInvalidArgument
	}
	if err := validateDim(vec, q.Dim); err != nil {
		return err
	}
	return q.upsertPoint(ctx, tenantID, layerID, artifactID, version, vec)
}

// putVector upserts the point of the row with vec, whatever its dimension.
func (q *Qdrant) putVector(ctx context.Context, tenantID, layerID, artifactID, version string, vec []float32) error {
	return q.upsertPoint(ctx, tenantID, layerID, artifactID, version, vec)
}

// upsertPoint writes one point: vector is a []float32 for the storage-only
// path or a {text, model} document for Cloud Inference.
func (q *Qdrant) upsertPoint(ctx context.Context, tenantID, layerID, artifactID, version string, vector any) error {
	_ = q.ensureTenantIndex(ctx)
	body := map[string]any{
		"points": []map[string]any{{
			"id":     q.pointID(tenantID, layerID, artifactID, version),
			"vector": vector,
			"payload": map[string]string{
				"tenant_id":   tenantID,
				"artifact_id": artifactID,
				"version":     version,
				"layer":       layerID,
			},
		}},
	}
	_, err := q.doJSON(ctx, http.MethodPut,
		fmt.Sprintf("/collections/%s/points?wait=true", q.Collection), body)
	return err
}

// qdrantFilter returns the payload filter of a query: the tenant, and the
// layers filter names unless it is AnyLayer. Qdrant applies the filter during
// the search, so the top K come from the rows the filter admits.
//
// Spec: §4.7.1, §4.7
func qdrantFilter(tenantID string, filter Filter) map[string]any {
	must := []map[string]any{{
		"key":   "tenant_id",
		"match": map[string]any{"value": tenantID},
	}}
	if ids, restricted := filter.LayerIDs(); restricted {
		must = append(must, map[string]any{
			"key":   "layer",
			"match": map[string]any{"any": ids},
		})
	}
	return map[string]any{"must": must}
}

// qdrantPoint is one scored point of a Qdrant search or query response.
type qdrantPoint struct {
	Score   float64 `json:"score"`
	Payload struct {
		ArtifactID string `json:"artifact_id"`
		Version    string `json:"version"`
		Layer      string `json:"layer"`
	} `json:"payload"`
}

// qdrantMatches converts scored points to Match records. Qdrant returns cosine
// *similarity* in [-1, 1]; it is converted to cosine distance for SPI
// consistency.
func qdrantMatches(points []qdrantPoint) []Match {
	out := make([]Match, 0, len(points))
	for _, r := range points {
		out = append(out, Match{
			ArtifactID: r.Payload.ArtifactID,
			Version:    r.Payload.Version,
			Layer:      r.Payload.Layer,
			Distance:   float32(1 - r.Score),
		})
	}
	return out
}

// Query runs /points/search with the tenant and layer filter.
func (q *Qdrant) Query(ctx context.Context, tenantID string, vec []float32, topK int, filter Filter) ([]Match, error) {
	if tenantID == "" || topK < 1 {
		return nil, ErrInvalidArgument
	}
	if err := validateQueryDim(vec, q.Dim); err != nil {
		return nil, err
	}
	if filter.MatchesNone() {
		return nil, nil
	}
	// A filtered query needs the payload indexes; see ensureTenantIndex.
	_ = q.ensureTenantIndex(ctx)
	body := map[string]any{
		"vector":       vec,
		"limit":        topK,
		"filter":       qdrantFilter(tenantID, filter),
		"with_payload": true,
	}
	respBody, err := q.doJSON(ctx, http.MethodPost,
		fmt.Sprintf("/collections/%s/points/search", q.Collection), body)
	if err != nil {
		return nil, err
	}
	var parsed struct {
		Result []qdrantPoint `json:"result"`
	}
	if err := json.Unmarshal(respBody, &parsed); err != nil {
		return nil, fmt.Errorf("qdrant: decode: %w", err)
	}
	return qdrantMatches(parsed.Result), nil
}

// PutText upserts a point whose vector is a {text, model} document, so
// Qdrant Cloud Inference embeds it server-side. spec: §13.12
// PODIUM_QDRANT_INFERENCE_MODEL.
func (q *Qdrant) PutText(ctx context.Context, tenantID, layerID, artifactID, version, text string) error {
	if tenantID == "" || artifactID == "" || version == "" {
		return ErrInvalidArgument
	}
	return q.upsertPoint(ctx, tenantID, layerID, artifactID, version,
		map[string]any{"text": text, "model": q.InferenceModel})
}

// QueryText runs the Query API with a {text, model} document so Qdrant
// embeds the query server-side, with the tenant and layer filter. spec:
// §13.12.
func (q *Qdrant) QueryText(ctx context.Context, tenantID, text string, topK int, filter Filter) ([]Match, error) {
	if tenantID == "" || topK < 1 {
		return nil, ErrInvalidArgument
	}
	if filter.MatchesNone() {
		return nil, nil
	}
	// A filtered query needs the payload indexes; see ensureTenantIndex.
	_ = q.ensureTenantIndex(ctx)
	body := map[string]any{
		"query":        map[string]any{"text": text, "model": q.InferenceModel},
		"limit":        topK,
		"filter":       qdrantFilter(tenantID, filter),
		"with_payload": true,
	}
	respBody, err := q.doJSON(ctx, http.MethodPost,
		fmt.Sprintf("/collections/%s/points/query", q.Collection), body)
	if err != nil {
		return nil, err
	}
	var parsed struct {
		Result struct {
			Points []qdrantPoint `json:"points"`
		} `json:"result"`
	}
	if err := json.Unmarshal(respBody, &parsed); err != nil {
		return nil, fmt.Errorf("qdrant: decode: %w", err)
	}
	return qdrantMatches(parsed.Result.Points), nil
}

// Delete removes the point of the (tenant, layer, id, version) row.
func (q *Qdrant) Delete(ctx context.Context, tenantID, layerID, artifactID, version string) error {
	return q.deletePoints(ctx, []any{q.pointID(tenantID, layerID, artifactID, version)})
}

// deletePoints deletes the points by ID; a missing point is a no-op.
func (q *Qdrant) deletePoints(ctx context.Context, ids []any) error {
	body := map[string]any{"points": ids}
	_, err := q.doJSON(ctx, http.MethodPost,
		fmt.Sprintf("/collections/%s/points/delete?wait=true", q.Collection), body)
	return err
}

// DeleteLayer removes every point of the tenant whose `layer` payload is
// layerID, through a delete by filter.
//
// Spec: §8.4
func (q *Qdrant) DeleteLayer(ctx context.Context, tenantID, layerID string) error {
	if tenantID == "" || layerID == "" {
		return ErrInvalidArgument
	}
	body := map[string]any{"filter": qdrantFilter(tenantID, Layers(layerID))}
	_, err := q.doJSON(ctx, http.MethodPost,
		fmt.Sprintf("/collections/%s/points/delete?wait=true", q.Collection), body)
	return err
}

// Close is a no-op for HTTP-backed providers.
func (*Qdrant) Close() error { return nil }
