package vector_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/lennylabs/podium/pkg/vector"
)

// Spec: §8.4, §13.12 — Weaviate deletes by layer only from a collection whose
// layer property is field tokenized, where Equal matches the whole value. On
// a word-tokenized property, where "alice" also matches "alice-personal", it
// refuses and sends no delete; a collection or property that does not exist
// holds nothing to delete. A field-tokenized property is read once.
func TestWeaviate_DeleteLayerNeedsFieldTokenization(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, schema string
		status       int
		wantErr      string
		wantDeletes  int32
	}{
		{"word", `{"properties":[{"name":"layer","tokenization":"word"}]}`, http.StatusOK, "not field tokenized", 0},
		{"no property", `{"properties":[{"name":"tenantId","tokenization":"field"}]}`, http.StatusOK, "", 0},
		{"no collection", ``, http.StatusNotFound, "", 0},
		{"schema error", `boom`, http.StatusInternalServerError, "HTTP 500", 0},
		{"bad schema", `{`, http.StatusOK, "decode schema", 0},
		{"field", `{"properties":[{"name":"layer","tokenization":"field"}]}`, http.StatusOK, "", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var gets, deletes atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet {
					gets.Add(1)
					w.WriteHeader(tc.status)
					_, _ = w.Write([]byte(tc.schema))
					return
				}
				deletes.Add(1)
				_, _ = w.Write([]byte(`{"results":{"matches":0,"limit":10000}}`))
			}))
			t.Cleanup(srv.Close)
			w, _ := vector.NewWeaviate(vector.WeaviateConfig{URL: srv.URL, Collection: "C", Dimensions: 2})
			w.Client = srv.Client()
			var err error
			for range 2 {
				err = w.DeleteLayer(context.Background(), "tenant", "alice")
			}
			if tc.wantErr == "" && err != nil || tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)) {
				t.Errorf("DeleteLayer = %v, want error containing %q", err, tc.wantErr)
			}
			if deletes.Load() != tc.wantDeletes {
				t.Errorf("batch deletes = %d, want %d", deletes.Load(), tc.wantDeletes)
			}
			if tc.name == "field" && gets.Load() != 1 {
				t.Errorf("schema reads = %d, want 1 (the field tokenization is remembered)", gets.Load())
			}
		})
	}
}
