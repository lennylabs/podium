package vector_test

import (
	"context"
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

// weaviateObjectServer answers the object read with status and body and
// records the methods it receives.
type weaviateObjectServer struct {
	mu      sync.Mutex
	methods []string
}

func (s *weaviateObjectServer) start(t *testing.T, status int, body string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.methods = append(s.methods, r.Method)
		s.mu.Unlock()
		if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/objects/C/") {
			w.WriteHeader(status)
			_, _ = w.Write([]byte(body))
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// Spec: §4.7, §8.4 — Weaviate reads the key's object and deletes it only when
// its layer property is empty or absent; it needs no null-state index.
func TestWeaviate_DeleteLayerless(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		status  int
		body    string
		want    []string
		wantErr bool
	}{
		"no layer":    {http.StatusOK, `{"properties":{"artifactId":"a"}}`, []string{"GET", "DELETE"}, false},
		"empty layer": {http.StatusOK, `{"properties":{"layer":""}}`, []string{"GET", "DELETE"}, false},
		"owned":       {http.StatusOK, `{"properties":{"layer":"team"}}`, []string{"GET"}, false},
		"missing":     {http.StatusNotFound, `{}`, []string{"GET"}, false},
		"read fails":  {http.StatusInternalServerError, `boom`, []string{"GET"}, true},
		"undecodable": {http.StatusOK, `not json`, []string{"GET"}, true},
	} {
		t.Run(name, func(t *testing.T) {
			s := &weaviateObjectServer{}
			srv := s.start(t, tc.status, tc.body)
			w, _ := vector.NewWeaviate(vector.WeaviateConfig{URL: srv.URL, Collection: "C", Dimensions: 2})
			w.Client = srv.Client()
			if w.LayerlessKeySeparate() {
				t.Errorf("Weaviate LayerlessKeySeparate = true, want false")
			}
			err := w.DeleteLayerless(context.Background(), "tenant", "team/a", "1.0.0")
			if (err != nil) != tc.wantErr {
				t.Errorf("DeleteLayerless = %v, want error %v", err, tc.wantErr)
			}
			s.mu.Lock()
			defer s.mu.Unlock()
			if !reflect.DeepEqual(s.methods, tc.want) {
				t.Errorf("requests = %v, want %v", s.methods, tc.want)
			}
		})
	}
}
