package vector

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
)

// Preparer is the optional capability of a backend that checks or creates its
// schema at startup: the payload indexes a Qdrant collection filters on, or
// the field-tokenized properties of a Weaviate collection. A returned error
// is a warning the registry logs; search keeps running.
type Preparer interface {
	Prepare(ctx context.Context) error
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

// errWeaviateFilterRejected marks a batch delete that Weaviate refused as an
// invalid request, such as a filter it does not accept.
var errWeaviateFilterRejected = errors.New("weaviate: batch delete filter rejected")
