package vector_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/lennylabs/podium/pkg/vector"
)

// Spec: §4.7, §8.4 — Pinecone deletes a layerless vector by its legacy
// `<id>@<version>` ID, which no vector written with a layer uses.
func TestPinecone_DeleteLayerless(t *testing.T) {
	t.Parallel()
	rs := newRecordingServer(t, nil)
	p, err := vector.NewPinecone(vector.PineconeConfig{APIKey: "k", Host: rs.srv.URL, Dimensions: 2})
	if err != nil {
		t.Fatal(err)
	}
	p.Client = rs.srv.Client()
	if !p.LayerlessKeySeparate() {
		t.Errorf("Pinecone LayerlessKeySeparate = false, want true")
	}
	if err := p.DeleteLayerless(context.Background(), "tenant", "team/a", "1.0.0"); err != nil {
		t.Fatal(err)
	}
	if ids := rs.last(t, "/vectors/delete")["ids"]; !reflect.DeepEqual(ids, []any{"team/a@1.0.0"}) {
		t.Errorf("deleted IDs = %v, want the legacy ID only", ids)
	}
}

// Spec: §4.7, §8.4 — Qdrant deletes the key's point only through a filter
// that also requires an empty layer, so a layered point under the same ID
// stays.
func TestQdrant_DeleteLayerless(t *testing.T) {
	t.Parallel()
	rs := newRecordingServer(t, nil)
	q, err := vector.NewQdrant(vector.QdrantConfig{URL: rs.srv.URL, Collection: "c", Dimensions: 2})
	if err != nil {
		t.Fatal(err)
	}
	q.Client = rs.srv.Client()
	if q.LayerlessKeySeparate() {
		t.Errorf("Qdrant LayerlessKeySeparate = true, want false")
	}
	if err := q.DeleteLayerless(context.Background(), "tenant", "team/a", "1.0.0"); err != nil {
		t.Fatal(err)
	}
	body := rs.last(t, "/collections/c/points/delete")
	if _, ok := body["points"]; ok {
		t.Errorf("delete by ID removes the point whatever its layer: %v", body)
	}
	must := body["filter"].(map[string]any)["must"].([]any)
	if len(must) != 2 || must[0].(map[string]any)["has_id"] == nil {
		t.Fatalf("filter = %v, want has_id and an empty-layer condition", body["filter"])
	}
	want := asJSON(t, map[string]any{"should": []map[string]any{
		{"is_empty": map[string]any{"key": "layer"}},
		{"key": "layer", "match": map[string]any{"value": ""}},
	}})
	if !reflect.DeepEqual(must[1], want) {
		t.Errorf("layer condition = %v, want %v", must[1], want)
	}
}

// weaviateFake models one Weaviate object and the endpoints DeleteLayerless
// uses: the schema read, the batch delete, which it evaluates against the
// object as it is at delete time, and the object read and delete.
type weaviateFake struct {
	mu        sync.Mutex
	nullState bool
	exists    bool
	layer     *string
	// writeAfter, when set, gives the object this layer right after the
	// request with that method and path prefix, as a concurrent write would.
	writeAfter, writeLayer string
	requests               []string
	schemaStatus           int
	// batchStatus, when set, answers the batch delete with that status, as
	// Weaviate does when it rejects a filter (422) or fails (500).
	batchStatus int
}

func strp(s string) *string { return &s }

func (f *weaviateFake) start(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		req := r.Method + " " + r.URL.Path
		f.requests = append(f.requests, req)
		defer func() {
			if f.writeAfter != "" && strings.HasPrefix(req, f.writeAfter) {
				f.layer, f.writeAfter = strp(f.writeLayer), ""
			}
		}()
		switch {
		case r.URL.Path == "/v1/schema/C":
			if f.schemaStatus != 0 {
				w.WriteHeader(f.schemaStatus)
				return
			}
			_, _ = fmt.Fprintf(w, `{"class":"C","invertedIndexConfig":{"indexNullState":%v}}`, f.nullState)
		case r.URL.Path == "/v1/batch/objects" && f.batchStatus != 0:
			w.WriteHeader(f.batchStatus)
			_, _ = w.Write([]byte(`{"error":[{"message":"invalid filter"}]}`))
		case r.URL.Path == "/v1/batch/objects":
			var body struct {
				Match struct {
					Where struct {
						Operands []struct {
							Operands []struct {
								Operator  string `json:"operator"`
								ValueText string `json:"valueText"`
							} `json:"operands"`
						} `json:"operands"`
					} `json:"where"`
				} `json:"match"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			matched := 0
			for _, cond := range body.Match.Where.Operands[1].Operands {
				if f.exists && ((cond.Operator == "IsNull" && f.layer == nil) ||
					(cond.Operator == "Equal" && f.layer != nil && *f.layer == cond.ValueText)) {
					matched = 1
				}
			}
			if matched == 1 {
				f.exists = false
			}
			_, _ = fmt.Fprintf(w, `{"results":{"matches":%d,"limit":10000,"failed":0}}`, matched)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/objects/C/"):
			if !f.exists {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			if f.layer == nil {
				_, _ = w.Write([]byte(`{"properties":{"artifactId":"a"}}`))
				return
			}
			_, _ = fmt.Fprintf(w, `{"properties":{"layer":%q}}`, *f.layer)
		case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/v1/objects/C/"):
			f.exists = false
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// Spec: §4.7, §8.4, §13.12 — Weaviate deletes an object without a layer
// through a batch delete filtered on its ID and an empty or, with null-state
// indexing, absent layer, so an object a concurrent write gives a layer is
// kept; without null-state indexing an absent layer is read, then deleted.
func TestWeaviate_DeleteLayerless(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		fake        *weaviateFake
		wantDeleted bool
		wantErr     bool
	}{
		"null state, absent layer":        {&weaviateFake{nullState: true, exists: true}, true, false},
		"null state, empty layer":         {&weaviateFake{nullState: true, exists: true, layer: strp("")}, true, false},
		"null state, owned":               {&weaviateFake{nullState: true, exists: true, layer: strp("team")}, false, false},
		"null state, concurrent write":    {&weaviateFake{nullState: true, exists: true, writeAfter: "GET /v1/schema", writeLayer: "other"}, false, false},
		"no null state, empty layer":      {&weaviateFake{exists: true, layer: strp("")}, true, false},
		"no null state, absent layer":     {&weaviateFake{exists: true}, true, false},
		"no null state, owned":            {&weaviateFake{exists: true, layer: strp("team")}, false, false},
		"no null state, missing":          {&weaviateFake{}, false, false},
		"no null state, concurrent write": {&weaviateFake{exists: true, layer: strp(""), writeAfter: "GET /v1/schema", writeLayer: "other"}, false, false},
		"no collection":                   {&weaviateFake{schemaStatus: http.StatusNotFound, exists: true}, false, false},
		"schema read fails":               {&weaviateFake{schemaStatus: http.StatusInternalServerError, exists: true}, false, true},
		"filter rejected, empty layer":    {&weaviateFake{nullState: true, exists: true, layer: strp(""), batchStatus: http.StatusUnprocessableEntity}, true, false},
		"filter rejected, absent layer":   {&weaviateFake{exists: true, batchStatus: http.StatusBadRequest}, true, false},
		"filter rejected, owned":          {&weaviateFake{nullState: true, exists: true, layer: strp("team"), batchStatus: http.StatusUnprocessableEntity}, false, false},
		"batch delete fails":              {&weaviateFake{nullState: true, exists: true, layer: strp(""), batchStatus: http.StatusInternalServerError}, false, true},
	} {
		t.Run(name, func(t *testing.T) {
			f := tc.fake
			existed := f.exists
			srv := f.start(t)
			w, _ := vector.NewWeaviate(vector.WeaviateConfig{URL: srv.URL, Collection: "C", Dimensions: 2})
			w.Client = srv.Client()
			if w.LayerlessKeySeparate() {
				t.Errorf("Weaviate LayerlessKeySeparate = true, want false")
			}
			err := w.DeleteLayerless(context.Background(), "tenant", "team/a", "1.0.0")
			if (err != nil) != tc.wantErr {
				t.Errorf("DeleteLayerless = %v, want error %v", err, tc.wantErr)
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			if deleted := existed && !f.exists; deleted != tc.wantDeleted {
				t.Errorf("deleted = %v, want %v (requests %v)", deleted, tc.wantDeleted, f.requests)
			}
		})
	}
}

// Spec: §13.12 — a collection that indexes null state is remembered, so later
// deletes skip the schema read.
func TestWeaviate_DeleteLayerlessRemembersNullState(t *testing.T) {
	t.Parallel()
	f := &weaviateFake{nullState: true, exists: true}
	srv := f.start(t)
	w, _ := vector.NewWeaviate(vector.WeaviateConfig{URL: srv.URL, Collection: "C", Dimensions: 2})
	w.Client = srv.Client()
	for range 2 {
		if err := w.DeleteLayerless(context.Background(), "tenant", "team/a", "1.0.0"); err != nil {
			t.Fatal(err)
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	schemaReads := 0
	for _, r := range f.requests {
		if r == "GET /v1/schema/C" {
			schemaReads++
		}
	}
	if schemaReads != 1 {
		t.Errorf("schema reads = %d, want 1: %v", schemaReads, f.requests)
	}
}
