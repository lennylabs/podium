package vector_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/lennylabs/podium/pkg/vector"
)

// Spec: §8.4, §13.12 — Pinecone deletes a purged layer's vectors by listing
// the IDs under the layer's prefix, page by page, and deleting them by ID,
// which a serverless index accepts. A vector's ID carries the tenant and the
// layer; one written with no layer keeps the "<id>@<version>" form.
func TestPinecone_DeleteLayer(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var lists []string
	var deletes []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch r.URL.Path {
		case "/vectors/list":
			lists = append(lists, r.URL.RawQuery)
			if r.URL.Query().Get("paginationToken") == "" {
				_, _ = w.Write([]byte(`{"vectors":[{"id":"tenant/gone/a@1.0.0"}],"pagination":{"next":"p2"}}`))
				return
			}
			_, _ = w.Write([]byte(`{"vectors":[{"id":"tenant/gone/b@1.0.0"}]}`))
		case "/vectors/delete":
			var b map[string]any
			_ = json.NewDecoder(r.Body).Decode(&b)
			deletes = append(deletes, b)
			_, _ = w.Write([]byte(`{}`))
		case "/vectors/upsert", "/vectors/fetch":
			_, _ = w.Write([]byte(`{"vectors":{"tenant/pub/a@1.0.0":{"values":[1,0]}}}`))
		default:
			t.Errorf("unexpected %s", r.URL.Path)
		}
	}))
	t.Cleanup(srv.Close)
	p, err := vector.NewPinecone(vector.PineconeConfig{APIKey: "k", Host: srv.URL, Dimensions: 2, Namespace: "g"})
	if err != nil {
		t.Fatal(err)
	}
	p.Client = srv.Client()
	ctx := context.Background()
	if err := p.DeleteLayer(ctx, "tenant", "gone"); err != nil {
		t.Fatalf("DeleteLayer: %v", err)
	}
	if err := p.DeleteOldID(ctx, "tenant", "pub", "legacy", "1.0.0"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if err := p.Delete(ctx, "tenant", "a/b", "x", "1.0.0"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	vec, _, err := p.StoredVector(ctx, "tenant", "pub", "a", "1.0.0")
	if err != nil || len(vec) != 2 {
		t.Errorf("StoredVector by the prefixed ID = %v, %v", vec, err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(lists) != 2 || !strings.Contains(lists[0], "prefix=tenant%2Fgone%2F") || !strings.Contains(lists[1], "paginationToken=p2") {
		t.Errorf("list requests = %v, want two pages under the prefix tenant/gone/", lists)
	}
	want := []any{
		asJSON(t, map[string]any{"namespace": "g_tenant", "ids": []string{"tenant/gone/a@1.0.0", "tenant/gone/b@1.0.0"}}),
		asJSON(t, map[string]any{"namespace": "g_tenant", "ids": []string{"legacy@1.0.0"}}),
		asJSON(t, map[string]any{"namespace": "g_tenant", "ids": []string{"tenant/a%2Fb/x@1.0.0"}}),
	}
	got := make([]any, len(deletes))
	for i, d := range deletes {
		got[i] = any(d)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("delete bodies = %v, want %v", got, want)
	}
	if err := p.DeleteLayer(ctx, "tenant", ""); !errors.Is(err, vector.ErrInvalidArgument) {
		t.Errorf("DeleteLayer(empty) = %v, want ErrInvalidArgument", err)
	}
}

// Spec: §8.4 — an index that does not list by prefix (a pod-based index
// answers the list call with a client error) is purged with a delete by
// metadata filter; a server error fails the deletion.
func TestPinecone_DeleteLayerFallsBackToMetadataFilter(t *testing.T) {
	t.Parallel()
	status := http.StatusBadRequest
	var mu sync.Mutex
	var filterDelete map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.URL.Path == "/vectors/list" {
			w.WriteHeader(status)
			return
		}
		_ = json.NewDecoder(r.Body).Decode(&filterDelete)
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(srv.Close)
	p, _ := vector.NewPinecone(vector.PineconeConfig{APIKey: "k", Host: srv.URL, Dimensions: 2})
	p.Client = srv.Client()
	if err := p.DeleteLayer(context.Background(), "tenant", "gone"); err != nil {
		t.Fatalf("DeleteLayer: %v", err)
	}
	want := asJSON(t, map[string]any{"namespace": "tenant", "filter": map[string]any{"layer": map[string]any{"$eq": "gone"}}})
	mu.Lock()
	if !reflect.DeepEqual(any(filterDelete), want) {
		t.Errorf("fallback delete = %v, want %v", filterDelete, want)
	}
	status = http.StatusServiceUnavailable
	mu.Unlock()
	if err := p.DeleteLayer(context.Background(), "tenant", "gone"); !errors.Is(err, vector.ErrUnreachable) {
		t.Errorf("DeleteLayer with a failing list = %v, want ErrUnreachable", err)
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
		if r.Method == http.MethodGet && r.URL.Path == "/v1/schema/C" {
			_, _ = w.Write([]byte(`{"properties":[{"name":"layer","dataType":["text"],"tokenization":"field"}]}`))
			return
		}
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
	rs := newRecordingServer(t, map[string]string{
		"/v1/batch/objects": `{"results":{"matches":0,"limit":10000}}`,
		"/v1/schema/C":      `{"properties":[{"name":"layer","dataType":["text"],"tokenization":"field"}]}`,
	})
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
