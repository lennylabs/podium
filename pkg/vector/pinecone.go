package vector

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// Pinecone is the §4.7 Pinecone vector backend. Uses Pinecone's
// REST data plane (the gRPC plane is faster but adds a heavy dep;
// REST suffices for Podium's QPS).
//
// Per-tenant isolation uses Pinecone namespaces: each tenant gets
// its own namespace within a single Pinecone index. Operators size
// the index for their fleet (Pinecone's serverless tier scales
// transparently).
type Pinecone struct {
	APIKey    string
	Host      string // e.g. https://my-index-xxxxxxx.svc.aped-4627-b74a.pinecone.io
	Namespace string // optional global prefix; combined with tenant
	Dim       int
	// InferenceModel enables Pinecone Integrated Inference (§13.12
	// PODIUM_PINECONE_INFERENCE_MODEL). When set, the backend embeds raw
	// text server-side via the records API and Dim is unused (0).
	InferenceModel string
	Client         *http.Client
}

// PineconeConfig is the constructor input.
type PineconeConfig struct {
	APIKey     string
	Host       string
	Namespace  string
	Dimensions int
	// InferenceModel, when set, enables self-embedding (§13.12). The hosted
	// model determines the dimension, so Dimensions may be 0.
	InferenceModel string
}

// PineconeControlPlane is the default Pinecone control-plane base used to
// resolve a serverless index's data-plane host from its name (§13.12:
// PODIUM_PINECONE_HOST default "auto-resolved from index name"). It is
// overridable so tests and private deployments can point elsewhere.
const PineconeControlPlane = "https://api.pinecone.io"

// ResolvePineconeHost looks up the data-plane host for a serverless index via
// the Pinecone control-plane describe-index endpoint
// (GET {controlPlane}/indexes/{name} with the Api-Key header) and returns the
// `host` field. A bare host is normalized to an https URL. An empty
// controlPlane falls back to PineconeControlPlane and a nil client to
// http.DefaultClient. A transport failure or non-2xx response is wrapped with
// ErrUnreachable so the caller can degrade to BM25 rather than fail hard.
// spec: §13.12 (PODIUM_PINECONE_HOST auto-resolution).
func ResolvePineconeHost(ctx context.Context, controlPlane, apiKey, index string, client *http.Client) (string, error) {
	if apiKey == "" {
		return "", fmt.Errorf("vector.pinecone: APIKey is required to resolve the index host")
	}
	if index == "" {
		return "", fmt.Errorf("vector.pinecone: index name is required to resolve the host")
	}
	if controlPlane == "" {
		controlPlane = PineconeControlPlane
	}
	if client == nil {
		client = http.DefaultClient
	}
	u := strings.TrimRight(controlPlane, "/") + "/indexes/" + url.PathEscape(index)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Api-Key", apiKey)
	req.Header.Set("Accept", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrUnreachable, err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode/100 != 2 {
		return "", fmt.Errorf("%w: control-plane HTTP %d: %s", ErrUnreachable, resp.StatusCode, string(body))
	}
	var parsed struct {
		Host string `json:"host"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return "", fmt.Errorf("vector.pinecone: decode describe-index: %w", err)
	}
	if parsed.Host == "" {
		return "", fmt.Errorf("vector.pinecone: control-plane returned no host for index %q", index)
	}
	host := parsed.Host
	if !strings.Contains(host, "://") {
		host = "https://" + host
	}
	return host, nil
}

// NewPinecone returns a configured Pinecone backend. Validation
// happens lazily on first call so a misconfigured Host fails on the
// first Put rather than at startup.
func NewPinecone(cfg PineconeConfig) (*Pinecone, error) {
	if cfg.APIKey == "" {
		return nil, fmt.Errorf("vector.pinecone: APIKey is required")
	}
	if cfg.Host == "" {
		return nil, fmt.Errorf("vector.pinecone: Host is required")
	}
	// §13.12: with Integrated Inference the hosted model fixes the
	// dimension, so a self-embedding backend needs no local dimension.
	if cfg.Dimensions <= 0 && cfg.InferenceModel == "" {
		return nil, fmt.Errorf("vector.pinecone: Dimensions must be > 0")
	}
	return &Pinecone{
		APIKey:         cfg.APIKey,
		Host:           strings.TrimRight(cfg.Host, "/"),
		Namespace:      cfg.Namespace,
		Dim:            cfg.Dimensions,
		InferenceModel: cfg.InferenceModel,
	}, nil
}

// ID returns "pinecone".
func (*Pinecone) ID() string { return "pinecone" }

// Dimensions returns the configured dimension (0 in self-embedding mode).
func (p *Pinecone) Dimensions() int { return p.Dim }

// SelfEmbeds reports whether Integrated Inference is configured.
func (p *Pinecone) SelfEmbeds() bool { return p.InferenceModel != "" }

// namespaceFor combines the optional global Namespace prefix with
// the per-tenant tag. Pinecone treats namespaces as opaque strings.
func (p *Pinecone) namespaceFor(tenantID string) string {
	if p.Namespace == "" {
		return tenantID
	}
	return p.Namespace + "_" + tenantID
}

func (p *Pinecone) client() *http.Client {
	if p.Client != nil {
		return p.Client
	}
	return http.DefaultClient
}

func (p *Pinecone) doJSON(ctx context.Context, method, path string, body any) ([]byte, error) {
	var raw []byte
	if body != nil {
		buf, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		raw = buf
	}
	return p.doRaw(ctx, method, path, "application/json", raw)
}

// doRaw issues a request with a caller-supplied content type and body, used
// for both the JSON data plane and the NDJSON records (Integrated Inference)
// API. A nil body sends no content.
func (p *Pinecone) doRaw(ctx context.Context, method, path, contentType string, raw []byte) ([]byte, error) {
	var rdr io.Reader
	if raw != nil {
		rdr = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, p.Host+path, rdr)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Api-Key", p.APIKey)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	req.Header.Set("Accept", "application/json")
	resp, err := p.client().Do(req)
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

// Put upserts a single vector under the (tenant, id, version) key.
// Pinecone supports batch upsert via /vectors/upsert; we send one
// vector per call for simplicity. The vector ID is the canonical
// "<artifactID>@<version>" form, and the row's layer is stored as the
// `layer` metadata field that a query filters on.
func (p *Pinecone) Put(ctx context.Context, tenantID, layerID, artifactID, version string, vec []float32) error {
	if tenantID == "" || artifactID == "" || version == "" {
		return ErrInvalidArgument
	}
	if err := validateDim(vec, p.Dim); err != nil {
		return err
	}
	body := map[string]any{
		"namespace": p.namespaceFor(tenantID),
		"vectors": []map[string]any{{
			"id":     artifactID + "@" + version,
			"values": vec,
			"metadata": map[string]string{
				"artifact_id": artifactID,
				"version":     version,
				"layer":       layerID,
			},
		}},
	}
	_, err := p.doJSON(ctx, http.MethodPost, "/vectors/upsert", body)
	return err
}

// pineconeLayerFilter returns the metadata filter that restricts a query to
// the layers filter names, or nil for AnyLayer. Pinecone applies a metadata
// filter before it selects the top K.
//
// Spec: §4.7
func pineconeLayerFilter(filter Filter) map[string]any {
	ids, restricted := filter.LayerIDs()
	if !restricted {
		return nil
	}
	return map[string]any{"layer": map[string]any{"$in": ids}}
}

// Query runs a /query against the tenant's namespace, restricted to the
// layers filter names, and unpacks the metadata back into Match records.
func (p *Pinecone) Query(ctx context.Context, tenantID string, vec []float32, topK int, filter Filter) ([]Match, error) {
	if tenantID == "" || topK < 1 {
		return nil, ErrInvalidArgument
	}
	if err := validateQueryDim(vec, p.Dim); err != nil {
		return nil, err
	}
	if filter.MatchesNone() {
		return nil, nil
	}
	body := map[string]any{
		"namespace":       p.namespaceFor(tenantID),
		"vector":          vec,
		"topK":            topK,
		"includeMetadata": true,
	}
	if f := pineconeLayerFilter(filter); f != nil {
		body["filter"] = f
	}
	respBody, err := p.doJSON(ctx, http.MethodPost, "/query", body)
	if err != nil {
		return nil, err
	}
	var parsed struct {
		Matches []struct {
			ID       string  `json:"id"`
			Score    float64 `json:"score"`
			Metadata struct {
				ArtifactID string `json:"artifact_id"`
				Version    string `json:"version"`
				Layer      string `json:"layer"`
			} `json:"metadata"`
		} `json:"matches"`
	}
	if err := json.Unmarshal(respBody, &parsed); err != nil {
		return nil, fmt.Errorf("pinecone: decode: %w", err)
	}
	out := make([]Match, 0, len(parsed.Matches))
	for _, m := range parsed.Matches {
		// Pinecone returns cosine *similarity* in [-1, 1]; convert
		// to cosine distance for SPI consistency.
		out = append(out, Match{
			ArtifactID: m.Metadata.ArtifactID,
			Version:    m.Metadata.Version,
			Layer:      m.Metadata.Layer,
			Distance:   float32(1 - m.Score),
		})
	}
	return out, nil
}

// PutText upserts raw text via the Integrated Inference records API
// (POST /records/namespaces/{ns}/upsert, NDJSON body). Pinecone embeds the
// record field its index field_map points the embed field at. spec: §13.12
// PODIUM_PINECONE_INFERENCE_MODEL.
//
// The text is written under both `text` and `chunk_text` so the upsert succeeds
// whichever record field the index's field_map names. A Serverless integrated
// index created with the embed field as `text` (the Pinecone default,
// field_map {"text": "text"}) reads `text`; one created against the Pinecone
// quickstart convention (field_map {"text": "chunk_text"}) reads `chunk_text`.
// The hosted model embeds only the mapped field; the other is stored as
// metadata. QueryText submits its input under the `text` embed-field key, which
// is the field_map key in both layouts, so search stays consistent.
func (p *Pinecone) PutText(ctx context.Context, tenantID, layerID, artifactID, version, text string) error {
	if tenantID == "" || artifactID == "" || version == "" {
		return ErrInvalidArgument
	}
	rec := map[string]any{
		"_id":         artifactID + "@" + version,
		"text":        text,
		"chunk_text":  text,
		"artifact_id": artifactID,
		"version":     version,
		"layer":       layerID,
	}
	line, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	path := "/records/namespaces/" + url.PathEscape(p.namespaceFor(tenantID)) + "/upsert"
	_, err = p.doRaw(ctx, http.MethodPost, path, "application/x-ndjson", append(line, '\n'))
	return err
}

// QueryText runs a server-side embedded search via the records API
// (POST /records/namespaces/{ns}/search), restricted to the layers filter
// names. spec: §13.12.
func (p *Pinecone) QueryText(ctx context.Context, tenantID, text string, topK int, filter Filter) ([]Match, error) {
	if tenantID == "" || topK < 1 {
		return nil, ErrInvalidArgument
	}
	if filter.MatchesNone() {
		return nil, nil
	}
	query := map[string]any{"top_k": topK, "inputs": map[string]any{"text": text}}
	if f := pineconeLayerFilter(filter); f != nil {
		query["filter"] = f
	}
	body := map[string]any{
		"query":  query,
		"fields": []string{"artifact_id", "version", "layer"},
	}
	path := "/records/namespaces/" + url.PathEscape(p.namespaceFor(tenantID)) + "/search"
	respBody, err := p.doJSON(ctx, http.MethodPost, path, body)
	if err != nil {
		return nil, err
	}
	var parsed struct {
		Result struct {
			Hits []struct {
				ID     string  `json:"_id"`
				Score  float64 `json:"_score"`
				Fields struct {
					ArtifactID string `json:"artifact_id"`
					Version    string `json:"version"`
					Layer      string `json:"layer"`
				} `json:"fields"`
			} `json:"hits"`
		} `json:"result"`
	}
	if err := json.Unmarshal(respBody, &parsed); err != nil {
		return nil, fmt.Errorf("pinecone: decode: %w", err)
	}
	out := make([]Match, 0, len(parsed.Result.Hits))
	for _, h := range parsed.Result.Hits {
		out = append(out, Match{
			ArtifactID: h.Fields.ArtifactID,
			Version:    h.Fields.Version,
			Layer:      h.Fields.Layer,
			Distance:   float32(1 - h.Score),
		})
	}
	return out, nil
}

// Delete removes the (tenant, id, version) vector.
func (p *Pinecone) Delete(ctx context.Context, tenantID, artifactID, version string) error {
	body := map[string]any{
		"namespace": p.namespaceFor(tenantID),
		"ids":       []string{artifactID + "@" + version},
	}
	_, err := p.doJSON(ctx, http.MethodPost, "/vectors/delete", body)
	return err
}

// DeleteLayer removes every vector of the tenant's namespace whose `layer`
// metadata is layerID, through a delete by metadata filter.
//
// Spec: §8.4
func (p *Pinecone) DeleteLayer(ctx context.Context, tenantID, layerID string) error {
	if tenantID == "" || layerID == "" {
		return ErrInvalidArgument
	}
	body := map[string]any{
		"namespace": p.namespaceFor(tenantID),
		"filter":    map[string]any{"layer": map[string]any{"$eq": layerID}},
	}
	_, err := p.doJSON(ctx, http.MethodPost, "/vectors/delete", body)
	return err
}

// Close is a no-op for HTTP-backed providers.
func (*Pinecone) Close() error { return nil }
