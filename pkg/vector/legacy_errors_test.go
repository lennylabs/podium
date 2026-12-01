package vector_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/lennylabs/podium/pkg/vector"
)

// fixedServer answers every request with status and body.
func fixedServer(t *testing.T, status int, body string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv
}

// Spec: §4.7, §13.12 — the startup checks report a backend error and a
// response that does not decode, rather than reading either as "no layerless
// vectors" or "schema ready".
func TestManagedStartupChecks_ReportErrors(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, tc := range []struct {
		name   string
		status int
		body   string
	}{{"http error", http.StatusInternalServerError, "boom"}, {"bad json", http.StatusOK, "{"}} {
		t.Run(tc.name, func(t *testing.T) {
			srv := fixedServer(t, tc.status, tc.body)
			p, _ := vector.NewPinecone(vector.PineconeConfig{APIKey: "k", Host: srv.URL, Dimensions: 2})
			p.Client = srv.Client()
			if _, err := p.HasRowsWithoutLayer(ctx, "t"); err == nil {
				t.Errorf("Pinecone query check: no error")
			}
			p.InferenceModel = "m"
			if _, err := p.HasRowsWithoutLayer(ctx, "t"); err == nil {
				t.Errorf("Pinecone records check: no error")
			}
			q, _ := vector.NewQdrant(vector.QdrantConfig{URL: srv.URL, Collection: "c", Dimensions: 2})
			q.Client = srv.Client()
			if _, err := q.HasRowsWithoutLayer(ctx, "t"); err == nil {
				t.Errorf("Qdrant count check: no error")
			}
			w, _ := vector.NewWeaviate(vector.WeaviateConfig{URL: srv.URL, Collection: "C", Dimensions: 2})
			w.Client = srv.Client()
			if err := w.Prepare(ctx); err == nil {
				t.Errorf("Weaviate Prepare: no error")
			}
			if _, err := w.HasRowsWithoutLayer(ctx, "t"); err == nil {
				t.Errorf("Weaviate check: no error")
			}
		})
	}
}

// Spec: §13.12 — Weaviate Prepare reports a schema write that fails.
func TestWeaviate_PrepareReportsSchemaWriteFailures(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for name, schema := range map[string]string{"create": "", "add property": `{"properties":[]}`} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet {
					if schema == "" {
						w.WriteHeader(http.StatusNotFound)
						return
					}
					_, _ = w.Write([]byte(schema))
					return
				}
				w.WriteHeader(http.StatusUnprocessableEntity)
			}))
			t.Cleanup(srv.Close)
			w, _ := vector.NewWeaviate(vector.WeaviateConfig{URL: srv.URL, Collection: "C", Dimensions: 2})
			w.Client = srv.Client()
			if err := w.Prepare(ctx); err == nil {
				t.Errorf("Prepare with a failing schema write returned no error")
			}
		})
	}
}
