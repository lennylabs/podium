package vector_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/lennylabs/podium/pkg/vector"
)

// Spec: §13.12 — Qdrant creates its payload indexes at Prepare.
func TestQdrant_Prepare(t *testing.T) {
	t.Parallel()
	rs := newRecordingServer(t, nil)
	q, err := vector.NewQdrant(vector.QdrantConfig{URL: rs.srv.URL, Collection: "c", Dimensions: 2})
	if err != nil {
		t.Fatal(err)
	}
	q.Client = rs.srv.Client()
	if err := q.Prepare(context.Background()); err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	if n := rs.count(); n != 2 {
		t.Errorf("Prepare sent %d requests, want the two index creations", n)
	}
}

// Spec: §13.12 — Qdrant retries the index creation on a filtered read until
// it has succeeded, and Prepare reports a failure.
func TestQdrant_PrepareFailureRetriedOnRead(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	fail := true
	var indexCalls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if strings.HasSuffix(r.URL.Path, "/index") {
			indexCalls++
			if fail {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
		}
		_, _ = w.Write([]byte(`{"result":[]}`))
	}))
	t.Cleanup(srv.Close)
	q, _ := vector.NewQdrant(vector.QdrantConfig{URL: srv.URL, Collection: "c", Dimensions: 2})
	q.Client = srv.Client()
	if err := q.Prepare(context.Background()); err == nil {
		t.Fatalf("Prepare with a failing index creation returned no error")
	}
	mu.Lock()
	fail = false
	mu.Unlock()
	for range 2 {
		if _, err := q.Query(context.Background(), "t", []float32{1, 0}, 1, vector.Layers("pub")); err != nil {
			t.Fatalf("Query: %v", err)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if indexCalls != 3 {
		t.Errorf("index creations = %d, want 1 failed and 2 on the first read only", indexCalls)
	}
}

// weaviateSchemaServer answers GET /v1/schema/C with schema (404 when empty)
// and records the schema writes.
func weaviateSchemaServer(t *testing.T, schema string) (*httptest.Server, *[]map[string]any) {
	t.Helper()
	var mu sync.Mutex
	writes := []map[string]any{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/v1/schema/C" {
			if schema == "" {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_, _ = w.Write([]byte(schema))
			return
		}
		var b map[string]any
		_ = json.NewDecoder(r.Body).Decode(&b)
		b["_path"] = r.URL.Path
		mu.Lock()
		writes = append(writes, b)
		mu.Unlock()
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(srv.Close)
	return srv, &writes
}

// Spec: §13.12 — Weaviate Prepare creates a missing collection with
// field-tokenized tenantId and layer and null-state indexing, adds a missing
// tenantId or layer property with field tokenization, and reports an
// existing property tokenized another way.
func TestWeaviate_Prepare(t *testing.T) {
	t.Parallel()
	t.Run("missing collection", func(t *testing.T) {
		srv, writes := weaviateSchemaServer(t, "")
		w, _ := vector.NewWeaviate(vector.WeaviateConfig{URL: srv.URL, Collection: "C", Vectorizer: "text2vec-openai"})
		w.Client = srv.Client()
		if err := w.Prepare(context.Background()); err != nil {
			t.Fatalf("Prepare: %v", err)
		}
		if len(*writes) != 1 || (*writes)[0]["_path"] != "/v1/schema" {
			t.Fatalf("schema writes = %v, want one class creation", *writes)
		}
		c := (*writes)[0]
		if c["vectorizer"] != "text2vec-openai" || !reflect.DeepEqual(c["invertedIndexConfig"], map[string]any{"indexNullState": true}) {
			t.Errorf("class = %v", c)
		}
		for _, p := range c["properties"].([]any) {
			prop := p.(map[string]any)
			name := prop["name"].(string)
			if name == "content" {
				if prop["tokenization"] != nil || prop["moduleConfig"] != nil {
					t.Errorf("content property = %v, want the defaults", prop)
				}
				continue
			}
			if prop["tokenization"] != "field" || prop["moduleConfig"] == nil {
				t.Errorf("property %s = %v, want field tokenization and no vectorization", name, prop)
			}
		}
	})
	t.Run("missing layer property", func(t *testing.T) {
		srv, writes := weaviateSchemaServer(t, `{"properties":[{"name":"tenantId","dataType":["text"],"tokenization":"field"}]}`)
		w, _ := vector.NewWeaviate(vector.WeaviateConfig{URL: srv.URL, Collection: "C", Dimensions: 2})
		w.Client = srv.Client()
		if err := w.Prepare(context.Background()); err != nil {
			t.Fatalf("Prepare: %v", err)
		}
		want := map[string]any{"_path": "/v1/schema/C/properties", "name": "layer", "dataType": []any{"text"}, "tokenization": "field"}
		if len(*writes) != 1 || !reflect.DeepEqual((*writes)[0], want) {
			t.Errorf("schema writes = %v, want %v", *writes, want)
		}
	})
	t.Run("word tokenization", func(t *testing.T) {
		srv, writes := weaviateSchemaServer(t, `{"properties":[{"name":"tenantId","dataType":["text"],"tokenization":"word"},{"name":"layer","dataType":["text"],"tokenization":"word"}]}`)
		w, _ := vector.NewWeaviate(vector.WeaviateConfig{URL: srv.URL, Collection: "C", Dimensions: 2})
		w.Client = srv.Client()
		err := w.Prepare(context.Background())
		if err == nil || !strings.Contains(err.Error(), "property layer uses \"word\" tokenization") || !strings.Contains(err.Error(), "property tenantId") {
			t.Errorf("Prepare = %v, want both properties reported", err)
		}
		if len(*writes) != 0 {
			t.Errorf("Prepare wrote %v to a collection it cannot fix", *writes)
		}
	})
}

// Spec: §13.12 — Weaviate Prepare reports a backend error, a schema that does
// not decode, and a schema write that fails, rather than reading any of them
// as a schema that is ready.
func TestWeaviate_PrepareReportsErrors(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, tc := range []struct {
		name, schema string
		status       int
	}{
		{"http error", "boom", http.StatusInternalServerError},
		{"bad json", "{", http.StatusOK},
		{"create fails", "", http.StatusNotFound},
		{"add property fails", `{"properties":[]}`, http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet {
					w.WriteHeader(tc.status)
					_, _ = w.Write([]byte(tc.schema))
					return
				}
				w.WriteHeader(http.StatusUnprocessableEntity)
			}))
			t.Cleanup(srv.Close)
			w, _ := vector.NewWeaviate(vector.WeaviateConfig{URL: srv.URL, Collection: "C", Dimensions: 2})
			w.Client = srv.Client()
			if err := w.Prepare(ctx); err == nil {
				t.Errorf("Prepare: no error")
			}
		})
	}
}
