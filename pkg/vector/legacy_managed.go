package vector

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

// pineconeNoLayer is the metadata filter that matches a vector written with
// no layer field.
var pineconeNoLayer = map[string]any{"layer": map[string]any{"$exists": false}}

// HasRowsWithoutLayer asks the tenant's namespace for one vector with no
// layer metadata: a query with a $exists filter, through the records search
// when the index embeds text itself.
//
// Spec: §4.7
func (p *Pinecone) HasRowsWithoutLayer(ctx context.Context, tenantID string) (bool, error) {
	if p.SelfEmbeds() {
		body := map[string]any{
			"query":  map[string]any{"top_k": 1, "inputs": map[string]any{"text": "podium"}, "filter": pineconeNoLayer},
			"fields": []string{"artifact_id"},
		}
		path := "/records/namespaces/" + url.PathEscape(p.namespaceFor(tenantID)) + "/search"
		raw, err := p.doJSON(ctx, http.MethodPost, path, body)
		if err != nil {
			return false, err
		}
		var parsed struct {
			Result struct {
				Hits []json.RawMessage `json:"hits"`
			} `json:"result"`
		}
		if err := json.Unmarshal(raw, &parsed); err != nil {
			return false, fmt.Errorf("pinecone: decode: %w", err)
		}
		return len(parsed.Result.Hits) > 0, nil
	}
	probe := make([]float32, p.Dim)
	probe[0] = 1
	raw, err := p.doJSON(ctx, http.MethodPost, "/query", map[string]any{
		"namespace": p.namespaceFor(tenantID), "vector": probe, "topK": 1, "filter": pineconeNoLayer,
	})
	if err != nil {
		return false, err
	}
	var parsed struct {
		Matches []json.RawMessage `json:"matches"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return false, fmt.Errorf("pinecone: decode: %w", err)
	}
	return len(parsed.Matches) > 0, nil
}

// HasRowsWithoutLayer counts the tenant's points whose layer payload is
// empty or absent.
//
// Spec: §4.7
func (q *Qdrant) HasRowsWithoutLayer(ctx context.Context, tenantID string) (bool, error) {
	_ = q.ensureTenantIndex(ctx)
	body := map[string]any{
		"filter": map[string]any{"must": []map[string]any{
			{"key": "tenant_id", "match": map[string]any{"value": tenantID}},
			{"is_empty": map[string]any{"key": "layer"}},
		}},
		"exact": true,
	}
	raw, err := q.doJSON(ctx, http.MethodPost, fmt.Sprintf("/collections/%s/points/count", q.Collection), body)
	if err != nil {
		return false, err
	}
	var parsed struct {
		Result struct {
			Count int `json:"count"`
		} `json:"result"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return false, fmt.Errorf("qdrant: decode count: %w", err)
	}
	return parsed.Result.Count > 0, nil
}

// HasRowsWithoutLayer asks for one object of the tenant whose layer property
// is null. Weaviate answers an IsNull filter only when the collection indexes
// null state, which a collection the registry created does; on another
// collection it returns the GraphQL error.
//
// Spec: §4.7
func (w *Weaviate) HasRowsWithoutLayer(ctx context.Context, tenantID string) (bool, error) {
	query := fmt.Sprintf(`{ Get { %s(limit: 1, where: { operator: And, operands: [%s, { path: ["layer"], operator: IsNull, valueBoolean: true }] }) { artifactId } } }`,
		w.Collection, weaviateWhere(tenantID, AnyLayer()))
	rows, err := w.graphQLRows(ctx, query)
	if err != nil {
		return false, err
	}
	return len(rows) > 0, nil
}

// weaviateProperty is one property of a Weaviate class schema.
type weaviateProperty struct {
	Name         string         `json:"name"`
	DataType     []string       `json:"dataType"`
	Tokenization string         `json:"tokenization,omitempty"`
	ModuleConfig map[string]any `json:"moduleConfig,omitempty"`
}

// weaviateFieldProperties are the properties the registry filters on, which
// must match a whole value: field tokenization.
var weaviateFieldProperties = []string{"tenantId", "layer"}

// property returns the schema of a registry-written text property: field
// tokenization for a filtered one, and no vectorization of any but content
// when a vectorizer module is configured.
func (w *Weaviate) property(name string) weaviateProperty {
	p := weaviateProperty{Name: name, DataType: []string{"text"}}
	if name != "content" {
		p.Tokenization = "field"
		if w.Vectorizer != "" {
			p.ModuleConfig = map[string]any{w.Vectorizer: map[string]any{"skip": true}}
		}
	}
	return p
}

// Prepare creates the collection when it is absent, with field-tokenized
// tenantId and layer properties and null-state indexing, and adds either
// property to an existing collection that lacks it. An existing property with
// another tokenization matches a filter by word token, which the operator
// fixes by re-creating the collection; Prepare reports it as an error for the
// startup log.
//
// Spec: §13.12
func (w *Weaviate) Prepare(ctx context.Context) error {
	status, raw, err := w.doStatus(ctx, http.MethodGet, "/v1/schema/"+w.Collection, nil)
	if status == http.StatusNotFound {
		return w.createClass(ctx)
	}
	if err != nil {
		return err
	}
	var class struct {
		Properties []weaviateProperty `json:"properties"`
	}
	if err := json.Unmarshal(raw, &class); err != nil {
		return fmt.Errorf("weaviate: decode schema: %w", err)
	}
	have := map[string]weaviateProperty{}
	for _, p := range class.Properties {
		have[p.Name] = p
	}
	var errs []error
	for _, name := range weaviateFieldProperties {
		p, ok := have[name]
		if !ok {
			if _, err := w.doJSON(ctx, http.MethodPost, "/v1/schema/"+w.Collection+"/properties", w.property(name)); err != nil {
				errs = append(errs, fmt.Errorf("weaviate: add property %s: %w", name, err))
			}
			continue
		}
		if p.Tokenization != "field" {
			errs = append(errs, fmt.Errorf("weaviate: collection %s property %s uses %q tokenization, so a filter on it matches by word token; re-create the collection and run a full re-embed", w.Collection, name, p.Tokenization))
		}
	}
	return errors.Join(errs...)
}

// errWeaviateLayerTokenized refuses a delete by layer on a collection whose
// layer property is not field tokenized: its Equal filter matches by word
// token, so it would also delete the vectors of every layer whose identifier
// shares a word with the purged one.
var errWeaviateLayerTokenized = errors.New("weaviate: the collection's layer property is not field tokenized, so a delete by layer could reach other layers; re-create the collection")

// layerFilterExact reports whether the collection holds a layer property, and
// returns errWeaviateLayerTokenized when that property matches by token. A
// collection or a property that does not exist holds no object of any layer,
// so there is nothing to delete. A field-tokenized property is remembered.
//
// Spec: §8.4, §13.12
func (w *Weaviate) layerFilterExact(ctx context.Context) (bool, error) {
	w.layerFieldMu.Lock()
	defer w.layerFieldMu.Unlock()
	if w.layerFieldOK {
		return true, nil
	}
	status, raw, err := w.doStatus(ctx, http.MethodGet, "/v1/schema/"+w.Collection, nil)
	if status == http.StatusNotFound {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var class struct {
		Properties []weaviateProperty `json:"properties"`
	}
	if err := json.Unmarshal(raw, &class); err != nil {
		return false, fmt.Errorf("weaviate: decode schema: %w", err)
	}
	for _, p := range class.Properties {
		if p.Name != "layer" {
			continue
		}
		if p.Tokenization != "field" {
			return false, errWeaviateLayerTokenized
		}
		w.layerFieldOK = true
		return true, nil
	}
	return false, nil
}

// createClass creates the collection with the registry's properties.
func (w *Weaviate) createClass(ctx context.Context) error {
	vectorizer := w.Vectorizer
	if vectorizer == "" {
		vectorizer = "none"
	}
	props := []weaviateProperty{}
	for _, name := range []string{"tenantId", "artifactId", "version", "layer", "content"} {
		props = append(props, w.property(name))
	}
	_, err := w.doJSON(ctx, http.MethodPost, "/v1/schema", map[string]any{
		"class":               w.Collection,
		"vectorizer":          vectorizer,
		"invertedIndexConfig": map[string]any{"indexNullState": true},
		"properties":          props,
	})
	if err != nil {
		return fmt.Errorf("weaviate: create collection %s: %w", w.Collection, err)
	}
	return nil
}

// DeleteLayerless deletes the vector an earlier release wrote under the
// legacy `<id>@<version>` ID. Every vector written with a layer has an ID
// prefixed with its tenant and layer, so that ID names only a layerless one.
//
// Spec: §4.7, §8.4
func (p *Pinecone) DeleteLayerless(ctx context.Context, tenantID, artifactID, version string) error {
	return p.Delete(ctx, tenantID, "", artifactID, version)
}

// LayerlessKeySeparate is true: a layerless vector has an ID of its own.
func (*Pinecone) LayerlessKeySeparate() bool { return true }

// DeleteLayerless deletes the key's point through a delete by filter that
// also requires an empty or absent layer payload, so a point a layer owns
// under the same ID is kept.
//
// Spec: §4.7, §8.4
func (q *Qdrant) DeleteLayerless(ctx context.Context, tenantID, artifactID, version string) error {
	body := map[string]any{"filter": map[string]any{"must": []map[string]any{
		{"has_id": []uint64{q.pointID(tenantID, artifactID, version)}},
		{"should": []map[string]any{
			{"is_empty": map[string]any{"key": "layer"}},
			{"key": "layer", "match": map[string]any{"value": ""}},
		}},
	}}}
	_, err := q.doJSON(ctx, http.MethodPost,
		fmt.Sprintf("/collections/%s/points/delete?wait=true", q.Collection), body)
	return err
}

// LayerlessKeySeparate is false: the point ID ignores the layer.
func (*Qdrant) LayerlessKeySeparate() bool { return false }

// DeleteLayerless deletes the key's object only when it records no layer,
// through a batch delete filtered on the object ID and on a layer that is
// empty or, on a collection that indexes null state, absent. The filter is
// evaluated by Weaviate at delete time, so an object a concurrent write gives
// a layer is kept. A collection without null-state indexing, such as one
// 0.7.0 created, cannot filter on an absent property; there an object whose
// layer is absent is read and then deleted by ID, which leaves a window
// between the two requests.
//
// Spec: §4.7, §8.4, §13.12
func (w *Weaviate) DeleteLayerless(ctx context.Context, tenantID, artifactID, version string) error {
	id := w.objectID(tenantID, artifactID, version)
	exists, nullState, err := w.indexesNullState(ctx)
	if err != nil || !exists {
		return err
	}
	empty := []map[string]any{{"path": []string{"layer"}, "operator": "Equal", "valueText": ""}}
	if nullState {
		empty = append(empty, map[string]any{"path": []string{"layer"}, "operator": "IsNull", "valueBoolean": true})
	}
	where := map[string]any{"operator": "And", "operands": []map[string]any{
		{"path": []string{"id"}, "operator": "Equal", "valueText": id},
		{"operator": "Or", "operands": empty},
	}}
	_, err = w.batchDelete(ctx, where)
	switch {
	case errors.Is(err, errWeaviateFilterRejected):
		// The filter itself was refused (an empty valueText, for example):
		// fall back to reading the object rather than deferring the purge.
		return w.deleteIfLayerless(ctx, id)
	case err != nil:
		return err
	case nullState:
		return nil
	}
	return w.deleteIfLayerless(ctx, id)
}

// errWeaviateFilterRejected marks a batch delete that Weaviate refused as an
// invalid request, such as a filter it does not accept.
var errWeaviateFilterRejected = errors.New("weaviate: batch delete filter rejected")

// indexesNullState reports whether the collection exists and whether it
// indexes null state. A true answer is remembered.
func (w *Weaviate) indexesNullState(ctx context.Context) (exists, nullState bool, err error) {
	w.nullStateMu.Lock()
	defer w.nullStateMu.Unlock()
	if w.nullStateOK {
		return true, true, nil
	}
	status, raw, err := w.doStatus(ctx, http.MethodGet, "/v1/schema/"+w.Collection, nil)
	if status == http.StatusNotFound {
		return false, false, nil
	}
	if err != nil {
		return false, false, err
	}
	var class struct {
		InvertedIndexConfig struct {
			IndexNullState bool `json:"indexNullState"`
		} `json:"invertedIndexConfig"`
	}
	if err := json.Unmarshal(raw, &class); err != nil {
		return false, false, fmt.Errorf("weaviate: decode schema: %w", err)
	}
	w.nullStateOK = class.InvertedIndexConfig.IndexNullState
	return true, w.nullStateOK, nil
}

// deleteIfLayerless reads the object and deletes it by ID when its layer is
// empty or absent, on a collection that cannot filter on an absent layer or
// that rejected the filter.
func (w *Weaviate) deleteIfLayerless(ctx context.Context, id string) error {
	path := fmt.Sprintf("/v1/objects/%s/%s", w.Collection, id)
	status, raw, err := w.doStatus(ctx, http.MethodGet, path, nil)
	if status == http.StatusNotFound {
		return nil
	}
	if err != nil {
		return err
	}
	var obj struct {
		Properties struct {
			Layer *string `json:"layer"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(raw, &obj); err != nil {
		return fmt.Errorf("weaviate: decode object: %w", err)
	}
	if obj.Properties.Layer != nil && *obj.Properties.Layer != "" {
		return nil
	}
	_, err = w.doJSON(ctx, http.MethodDelete, path, nil)
	if err != nil && strings.Contains(err.Error(), "HTTP 404") {
		return nil
	}
	return err
}

// LayerlessKeySeparate is false: the object ID ignores the layer.
func (*Weaviate) LayerlessKeySeparate() bool { return false }
