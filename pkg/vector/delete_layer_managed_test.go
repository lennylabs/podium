package vector_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync/atomic"
	"testing"

	"github.com/lennylabs/podium/pkg/vector"
)

// Spec: §8.4 — Pinecone deletes a purged layer's vectors with a delete by
// metadata filter in the tenant's namespace.
func TestPinecone_DeleteLayer(t *testing.T) {
	t.Parallel()
	rs := newRecordingServer(t, nil)
	p, err := vector.NewPinecone(vector.PineconeConfig{APIKey: "k", Host: rs.srv.URL, Dimensions: 2, Namespace: "g"})
	if err != nil {
		t.Fatal(err)
	}
	p.Client = rs.srv.Client()
	if err := p.DeleteLayer(context.Background(), "tenant", "gone"); err != nil {
		t.Fatalf("DeleteLayer: %v", err)
	}
	want := asJSON(t, map[string]any{"namespace": "g_tenant", "filter": map[string]any{"layer": map[string]any{"$eq": "gone"}}})
	if got := rs.last(t, "/vectors/delete"); !reflect.DeepEqual(any(got), want) {
		t.Errorf("delete body = %v, want %v", got, want)
	}
	if err := p.DeleteLayer(context.Background(), "tenant", ""); !errors.Is(err, vector.ErrInvalidArgument) {
		t.Errorf("DeleteLayer(empty) = %v, want ErrInvalidArgument", err)
	}
}

// Spec: §8.4 — Qdrant deletes a purged layer's points with a delete by the
// tenant and layer payload filter.
func TestQdrant_DeleteLayer(t *testing.T) {
	t.Parallel()
	rs := newRecordingServer(t, nil)
	q, err := vector.NewQdrant(vector.QdrantConfig{URL: rs.srv.URL, Collection: "c", Dimensions: 2})
	if err != nil {
		t.Fatal(err)
	}
	q.Client = rs.srv.Client()
	if err := q.DeleteLayer(context.Background(), "tenant", "gone"); err != nil {
		t.Fatalf("DeleteLayer: %v", err)
	}
	want := asJSON(t, map[string]any{"filter": map[string]any{"must": []map[string]any{
		{"key": "tenant_id", "match": map[string]any{"value": "tenant"}},
		{"key": "layer", "match": map[string]any{"any": []string{"gone"}}},
	}}})
	if got := rs.last(t, "/collections/c/points/delete"); !reflect.DeepEqual(any(got), want) {
		t.Errorf("delete body = %v, want %v", got, want)
	}
	if err := q.DeleteLayer(context.Background(), "", "gone"); !errors.Is(err, vector.ErrInvalidArgument) {
		t.Errorf("DeleteLayer(empty tenant) = %v, want ErrInvalidArgument", err)
	}
}

// Spec: §8.4 — Weaviate deletes a purged layer's objects through the batch
// delete endpoint, repeating the request while a response reaches the
// server's per-request limit, and reports objects the server failed to
// delete.
func TestWeaviate_DeleteLayer(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	var failed atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		if r.Method != http.MethodDelete || r.URL.Path != "/v1/batch/objects" {
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
		switch {
		case failed.Load():
			_, _ = w.Write([]byte(`{"results":{"matches":1,"limit":10000,"successful":0,"failed":1}}`))
		case n == 1:
			_, _ = w.Write([]byte(`{"results":{"matches":10000,"limit":10000,"successful":10000,"failed":0}}`))
		default:
			_, _ = w.Write([]byte(`{"results":{"matches":3,"limit":10000,"successful":3,"failed":0}}`))
		}
	}))
	t.Cleanup(srv.Close)
	w, err := vector.NewWeaviate(vector.WeaviateConfig{URL: srv.URL, Collection: "C", Dimensions: 2})
	if err != nil {
		t.Fatal(err)
	}
	w.Client = srv.Client()
	if err := w.DeleteLayer(context.Background(), "tenant", "gone"); err != nil {
		t.Fatalf("DeleteLayer: %v", err)
	}
	if calls.Load() != 2 {
		t.Errorf("batch delete requests = %d, want 2 (the first reached the limit)", calls.Load())
	}
	failed.Store(true)
	if err := w.DeleteLayer(context.Background(), "tenant", "gone"); !errors.Is(err, vector.ErrUnreachable) {
		t.Errorf("DeleteLayer with a failed object = %v, want ErrUnreachable", err)
	}
	if err := w.DeleteLayer(context.Background(), "tenant", ""); !errors.Is(err, vector.ErrInvalidArgument) {
		t.Errorf("DeleteLayer(empty) = %v, want ErrInvalidArgument", err)
	}
}

// Spec: §8.4 — the Weaviate batch delete names the tenant and the layer in
// its where filter.
func TestWeaviate_DeleteLayerBody(t *testing.T) {
	t.Parallel()
	rs := newRecordingServer(t, map[string]string{"/v1/batch/objects": `{"results":{"matches":0,"limit":10000}}`})
	w, err := vector.NewWeaviate(vector.WeaviateConfig{URL: rs.srv.URL, Collection: "C", Dimensions: 2})
	if err != nil {
		t.Fatal(err)
	}
	w.Client = rs.srv.Client()
	if err := w.DeleteLayer(context.Background(), "tenant", "gone"); err != nil {
		t.Fatalf("DeleteLayer: %v", err)
	}
	want := asJSON(t, map[string]any{
		"match": map[string]any{
			"class": "C",
			"where": map[string]any{"operator": "And", "operands": []map[string]any{
				{"path": []string{"tenantId"}, "operator": "Equal", "valueText": "tenant"},
				{"path": []string{"layer"}, "operator": "Equal", "valueText": "gone"},
			}},
		},
		"output": "minimal",
	})
	if got := rs.last(t, "/v1/batch/objects"); !reflect.DeepEqual(any(got), want) {
		t.Errorf("batch delete body = %v, want %v", got, want)
	}
}
