package vector_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lennylabs/podium/pkg/vector"
)

// Spec: §8.4 — DeleteLayer reports every failure, so the sweep defers the
// layer rather than purge it with vectors left behind: a Pinecone list that
// does not decode or a delete by ID that fails, a Weaviate batch delete that
// fails, does not decode, or never finishes, and a closed sqlite-vec store.
func TestDeleteLayer_ReportsFailures(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pine := func(t *testing.T, list string, deleteStatus int) error {
		t.Helper()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/vectors/list" {
				_, _ = w.Write([]byte(list))
				return
			}
			w.WriteHeader(deleteStatus)
		}))
		t.Cleanup(srv.Close)
		p, _ := vector.NewPinecone(vector.PineconeConfig{APIKey: "k", Host: srv.URL, Dimensions: 2})
		p.Client = srv.Client()
		return p.DeleteLayer(ctx, "t", "gone")
	}
	if err := pine(t, "{", http.StatusOK); err == nil || !strings.Contains(err.Error(), "decode list") {
		t.Errorf("Pinecone list that does not decode: %v", err)
	}
	if err := pine(t, `{"vectors":[{"id":"t/gone/a@1"}]}`, http.StatusServiceUnavailable); err == nil || !strings.Contains(err.Error(), "HTTP 503") {
		t.Errorf("Pinecone delete that fails: %v", err)
	}

	weav := func(t *testing.T, status int, body string) error {
		t.Helper()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodGet {
				_, _ = w.Write([]byte(`{"properties":[{"name":"layer","tokenization":"field"}]}`))
				return
			}
			w.WriteHeader(status)
			_, _ = w.Write([]byte(body))
		}))
		t.Cleanup(srv.Close)
		w, _ := vector.NewWeaviate(vector.WeaviateConfig{URL: srv.URL, Collection: "C", Dimensions: 2})
		w.Client = srv.Client()
		return w.DeleteLayer(ctx, "t", "gone")
	}
	if err := weav(t, http.StatusInternalServerError, "boom"); !errors.Is(err, vector.ErrUnreachable) {
		t.Errorf("Weaviate batch delete that fails: %v", err)
	}
	if err := weav(t, http.StatusOK, "{"); err == nil || !strings.Contains(err.Error(), "decode batch delete") {
		t.Errorf("Weaviate batch delete that does not decode: %v", err)
	}
	if err := weav(t, http.StatusOK, `{"results":{"matches":5,"limit":5}}`); err == nil || !strings.Contains(err.Error(), "did not finish") {
		t.Errorf("Weaviate batch delete that never finishes: %v", err)
	}

	s, err := vector.OpenSQLiteVec(vector.SQLiteVecConfig{Path: filepath.Join(t.TempDir(), "v.db"), Dimensions: 2})
	if err != nil {
		t.Fatal(err)
	}
	_ = s.Close()
	if err := s.DeleteLayer(ctx, "t", "gone"); err == nil {
		t.Errorf("sqlite-vec DeleteLayer on a closed store returned no error")
	}
}
