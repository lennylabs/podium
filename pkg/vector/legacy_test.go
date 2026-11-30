package vector_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/lennylabs/podium/pkg/vector"
)

// Spec: §4.7 — a collocated store lists its rows that record no layer and
// records a layer on them, and never overwrites a layer a row already holds.
func TestLayerBackfiller_CollocatedStores(t *testing.T) {
	sqlite, err := vector.OpenSQLiteVec(vector.SQLiteVecConfig{Path: filepath.Join(t.TempDir(), "v.db"), Dimensions: 2})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlite.Close() })
	backends := map[string]interface {
		vector.Provider
		vector.LayerBackfiller
	}{"memory": vector.NewMemory(2), "sqlite-vec": sqlite}
	if _, ok := pgVectorDSN(); ok {
		scope := openPgSchema(t, 2)
		t.Cleanup(scope.close)
		backends["pgvector"] = scope.pg
	}
	for name, b := range backends {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			v := []float32{1, 0}
			_ = b.Put(ctx, "t", "", "old", "1.0.0", v)
			_ = b.Put(ctx, "t", "pub", "new", "1.0.0", v)
			_ = b.Put(ctx, "u", "", "other", "1.0.0", v)
			rows, err := b.RowsWithoutLayer(ctx, "t")
			if err != nil || !reflect.DeepEqual(rows, []vector.RowKey{{ArtifactID: "old", Version: "1.0.0"}}) {
				t.Fatalf("RowsWithoutLayer = %v, %v; want old only", rows, err)
			}
			if err := b.SetLayers(ctx, "t", []vector.LayerAssignment{
				{Row: rows[0], Layer: "pub"},
				{Row: vector.RowKey{ArtifactID: "new", Version: "1.0.0"}, Layer: "other"},
			}); err != nil {
				t.Fatal(err)
			}
			got, _ := b.Query(ctx, "t", v, 5, vector.Layers("pub"))
			if len(got) != 2 {
				t.Errorf("rows of layer pub after SetLayers = %+v, want old and new", got)
			}
			if rows, _ := b.RowsWithoutLayer(ctx, "t"); len(rows) != 0 {
				t.Errorf("rows without a layer after SetLayers = %v", rows)
			}
			checkBatchedRepair(t, b)
		})
	}
}

// checkBatchedRepair writes more layerless rows than one repair batch holds,
// assigns a layer to the first 1001 and deletes the rest, so both lists cross
// a batch boundary, and checks every row was reached. The assigned rows
// alternate between two layers so each query stays under a backend's row cap.
func checkBatchedRepair(t *testing.T, b interface {
	vector.Provider
	vector.LayerBackfiller
}) {
	t.Helper()
	ctx := context.Background()
	const n, assigned = 2*1000 + 3, 1000 + 1
	v := []float32{0, 1}
	var assign []vector.LayerAssignment
	var drop []vector.RowKey
	for i := range n {
		row := vector.RowKey{ArtifactID: "bulk/" + strconv.Itoa(i), Version: "1.0.0"}
		if err := b.Put(ctx, "bulk", "", row.ArtifactID, row.Version, v); err != nil {
			t.Fatal(err)
		}
		if i < assigned {
			assign = append(assign, vector.LayerAssignment{Row: row, Layer: "k" + strconv.Itoa(i%2)})
		} else {
			drop = append(drop, row)
		}
	}
	if err := b.SetLayers(ctx, "bulk", assign); err != nil {
		t.Fatalf("SetLayers: %v", err)
	}
	if err := b.DeleteRows(ctx, "bulk", drop); err != nil {
		t.Fatalf("DeleteRows: %v", err)
	}
	if rows, err := b.RowsWithoutLayer(ctx, "bulk"); err != nil || len(rows) != 0 {
		t.Fatalf("rows without a layer after the batched repair = %d, %v; want 0", len(rows), err)
	}
	for l, want := range map[string]int{"k0": 501, "k1": 500} {
		if got, err := b.Query(ctx, "bulk", v, 1000, vector.Layers(l)); err != nil || len(got) != want {
			t.Errorf("rows of layer %s = %d, %v; want %d", l, len(got), err, want)
		}
	}
}

// Spec: §4.7 — Pinecone looks for one vector with no layer metadata through a
// $exists filter, by vector query or by records search.
func TestPinecone_HasRowsWithoutLayer(t *testing.T) {
	t.Parallel()
	rs := newRecordingServer(t, map[string]string{
		"/query":                            `{"matches":[{"id":"a@1.0.0","score":0.5}]}`,
		"/records/namespaces/tenant/search": `{"result":{"hits":[]}}`,
	})
	p, err := vector.NewPinecone(vector.PineconeConfig{APIKey: "k", Host: rs.srv.URL, Dimensions: 2})
	if err != nil {
		t.Fatal(err)
	}
	p.Client = rs.srv.Client()
	has, err := p.HasRowsWithoutLayer(context.Background(), "tenant")
	if err != nil || !has {
		t.Fatalf("HasRowsWithoutLayer = %v, %v; want true", has, err)
	}
	want := asJSON(t, map[string]any{"layer": map[string]any{"$exists": false}})
	if f := rs.last(t, "/query")["filter"]; !reflect.DeepEqual(f, want) {
		t.Errorf("query filter = %v, want %v", f, want)
	}
	p.InferenceModel = "m"
	has, err = p.HasRowsWithoutLayer(context.Background(), "tenant")
	if err != nil || has {
		t.Fatalf("HasRowsWithoutLayer (records) = %v, %v; want false", has, err)
	}
	if f := rs.last(t, "/records/namespaces/tenant/search")["query"].(map[string]any)["filter"]; !reflect.DeepEqual(f, want) {
		t.Errorf("records search filter = %v, want %v", f, want)
	}
}

// Spec: §4.7, §13.12 — Qdrant creates its payload indexes at Prepare and
// counts the tenant's points with an empty layer.
func TestQdrant_PrepareAndHasRowsWithoutLayer(t *testing.T) {
	t.Parallel()
	rs := newRecordingServer(t, map[string]string{"/collections/c/points/count": `{"result":{"count":3}}`})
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
	has, err := q.HasRowsWithoutLayer(context.Background(), "tenant")
	if err != nil || !has {
		t.Fatalf("HasRowsWithoutLayer = %v, %v; want true", has, err)
	}
	want := asJSON(t, map[string]any{"must": []map[string]any{
		{"key": "tenant_id", "match": map[string]any{"value": "tenant"}},
		{"is_empty": map[string]any{"key": "layer"}},
	}})
	if f := rs.last(t, "/collections/c/points/count")["filter"]; !reflect.DeepEqual(f, want) {
		t.Errorf("count filter = %v, want %v", f, want)
	}
	if e := rs.last(t, "/collections/c/points/count")["exact"]; e != true {
		t.Errorf("count exact = %v, want true: an estimate can under-report a few layerless points", e)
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
	if _, err := q.Query(context.Background(), "t", []float32{1, 0}, 1, vector.Layers("pub")); err != nil {
		t.Fatalf("Query: %v", err)
	}
	if _, err := q.Query(context.Background(), "t", []float32{1, 0}, 1, vector.Layers("pub")); err != nil {
		t.Fatalf("Query: %v", err)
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

// Spec: §4.7 — Weaviate looks for one object of the tenant with a null layer,
// and a GraphQL error, which Weaviate returns with HTTP 200, is an error.
func TestWeaviate_HasRowsWithoutLayerAndGraphQLErrors(t *testing.T) {
	t.Parallel()
	rs := newRecordingServer(t, map[string]string{"/v1/graphql": `{"data":{"Get":{"C":[{"artifactId":"a"}]}}}`})
	w, _ := vector.NewWeaviate(vector.WeaviateConfig{URL: rs.srv.URL, Collection: "C", Dimensions: 2})
	w.Client = rs.srv.Client()
	has, err := w.HasRowsWithoutLayer(context.Background(), "tenant")
	if err != nil || !has {
		t.Fatalf("HasRowsWithoutLayer = %v, %v; want true", has, err)
	}
	if q := rs.last(t, "/v1/graphql")["query"].(string); !strings.Contains(q, `{ path: ["layer"], operator: IsNull, valueBoolean: true }`) {
		t.Errorf("query lacks the IsNull filter: %s", q)
	}
	errSrv := newRecordingServer(t, map[string]string{"/v1/graphql": `{"errors":[{"message":"no such prop with name 'layer'"}]}`})
	w.URL, w.Client = errSrv.srv.URL, errSrv.srv.Client()
	if _, err := w.Query(context.Background(), "tenant", []float32{1, 0}, 3, vector.Layers("pub")); err == nil || !strings.Contains(err.Error(), "no such prop") {
		t.Errorf("Query with a GraphQL error = %v, want the error", err)
	}
	if _, err := w.HasRowsWithoutLayer(context.Background(), "tenant"); err == nil {
		t.Errorf("HasRowsWithoutLayer with a GraphQL error returned no error")
	}
}
