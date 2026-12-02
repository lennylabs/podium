package vector

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
)

// The managed backends implement VectorReader in both modes, so the §7.3.1
// semantic overlap check queries them with an artifact's stored vector rather
// than embedding its projection a second time. A self-embedding index returns
// the vector its hosted model computed: Pinecone's fetch returns the values of
// an integrated-inference record, Qdrant returns the point's vector under
// with_vector, and Weaviate returns the object's vector under include=vector.
// The query is then symmetric cosine, where a text query would report an
// asymmetric query-to-passage score. They record no model per row (§4.7), so
// the model they report is empty.

// StoredVector fetches the (tenant, layer, id, version) vector through
// GET /vectors/fetch in the tenant's namespace.
func (p *Pinecone) StoredVector(ctx context.Context, tenantID, layerID, artifactID, version string) ([]float32, string, error) {
	vec, err := p.fetchVector(ctx, tenantID, pineconeID(tenantID, layerID, artifactID, version))
	return vec, "", err
}

// fetchVector returns the values of the vector id in the tenant's namespace,
// or ErrNotFound.
func (p *Pinecone) fetchVector(ctx context.Context, tenantID, id string) ([]float32, error) {
	q := url.Values{}
	q.Set("ids", id)
	q.Set("namespace", p.namespaceFor(tenantID))
	body, err := p.doRaw(ctx, http.MethodGet, "/vectors/fetch?"+q.Encode(), "", nil)
	if err != nil {
		return nil, err
	}
	var parsed struct {
		Vectors map[string]struct {
			Values []float32 `json:"values"`
		} `json:"vectors"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, fmt.Errorf("pinecone: decode fetch: %w", err)
	}
	row, ok := parsed.Vectors[id]
	if !ok || len(row.Values) == 0 {
		return nil, ErrNotFound
	}
	return row.Values, nil
}

// StoredVector retrieves the (tenant, layer, id, version) point with its
// vector through POST /collections/<col>/points.
func (q *Qdrant) StoredVector(ctx context.Context, tenantID, layerID, artifactID, version string) ([]float32, string, error) {
	vec, err := q.retrieveVector(ctx, q.pointID(tenantID, layerID, artifactID, version))
	return vec, "", err
}

// retrieveVector returns the vector of the point id, or ErrNotFound.
func (q *Qdrant) retrieveVector(ctx context.Context, id any) ([]float32, error) {
	body := map[string]any{
		"ids":          []any{id},
		"with_vector":  true,
		"with_payload": false,
	}
	respBody, err := q.doJSON(ctx, http.MethodPost,
		fmt.Sprintf("/collections/%s/points", q.Collection), body)
	if err != nil {
		return nil, err
	}
	var parsed struct {
		Result []struct {
			Vector []float32 `json:"vector"`
		} `json:"result"`
	}
	if err := json.Unmarshal(respBody, &parsed); err != nil {
		return nil, fmt.Errorf("qdrant: decode retrieve: %w", err)
	}
	if len(parsed.Result) == 0 || len(parsed.Result[0].Vector) == 0 {
		return nil, ErrNotFound
	}
	return parsed.Result[0].Vector, nil
}

// StoredVector reads the (tenant, layer, id, version) object with its vector
// through GET /v1/objects/<class>/<id>?include=vector. A missing object
// answers 404.
func (w *Weaviate) StoredVector(ctx context.Context, tenantID, layerID, artifactID, version string) ([]float32, string, error) {
	vec, err := w.objectVector(ctx, w.objectID(tenantID, layerID, artifactID, version))
	return vec, "", err
}

// objectVector returns the vector of the object id, or ErrNotFound.
func (w *Weaviate) objectVector(ctx context.Context, id string) ([]float32, error) {
	status, respBody, err := w.doStatus(ctx, http.MethodGet,
		fmt.Sprintf("/v1/objects/%s/%s?include=vector", w.Collection, id), nil)
	if err != nil {
		if weaviateObjectMissing(status, respBody) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	var parsed struct {
		Vector  []float32            `json:"vector"`
		Vectors map[string][]float32 `json:"vectors"`
	}
	if err := json.Unmarshal(respBody, &parsed); err != nil {
		return nil, fmt.Errorf("weaviate: decode object: %w", err)
	}
	vec := parsed.Vector
	// A collection configured with one named vector, which a vectorizer set
	// through the collection API produces, returns it under vectors. A
	// nearVector query targets it without naming it only when it is the sole
	// named vector, so more than one is treated as no usable vector.
	if len(vec) == 0 && len(parsed.Vectors) == 1 {
		for _, v := range parsed.Vectors {
			vec = v
		}
	}
	if len(vec) == 0 {
		return nil, ErrNotFound
	}
	return vec, nil
}

// HostedModel returns the Pinecone Integrated Inference model, or "" when the
// index is storage-only.
func (p *Pinecone) HostedModel() string { return p.InferenceModel }

// HostedModel returns the Qdrant Cloud Inference model, or "" when the
// collection is storage-only.
func (q *Qdrant) HostedModel() string { return q.InferenceModel }

// HostedModel returns the Weaviate vectorizer module, or "" when the class is
// storage-only.
func (w *Weaviate) HostedModel() string { return w.Vectorizer }

// MaxQueryRows returns the largest topK a Pinecone query accepts with
// metadata included.
func (*Pinecone) MaxQueryRows() int { return managedMaxQueryRows }

// MaxQueryRows returns the conservative topK limit the managed backends share.
func (*Qdrant) MaxQueryRows() int { return managedMaxQueryRows }

// MaxQueryRows returns the conservative topK limit the managed backends share.
func (*Weaviate) MaxQueryRows() int { return managedMaxQueryRows }
