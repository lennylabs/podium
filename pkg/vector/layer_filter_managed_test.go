package vector_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/lennylabs/podium/pkg/vector"
)

// recordedRequest is one request a managed-backend fake received.
type recordedRequest struct {
	path string
	body []byte
}

// recordingServer answers every request with the response its path maps to
// (an empty JSON object otherwise) and records each request.
type recordingServer struct {
	mu   sync.Mutex
	reqs []recordedRequest
	srv  *httptest.Server
}

func newRecordingServer(t *testing.T, responses map[string]string) *recordingServer {
	t.Helper()
	rs := &recordingServer{}
	rs.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		rs.mu.Lock()
		rs.reqs = append(rs.reqs, recordedRequest{path: r.URL.Path, body: body})
		rs.mu.Unlock()
		if resp, ok := responses[r.URL.Path]; ok {
			_, _ = w.Write([]byte(resp))
			return
		}
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(rs.srv.Close)
	return rs
}

// last returns the JSON body of the most recent request to path, decoded.
func (rs *recordingServer) last(t *testing.T, path string) map[string]any {
	t.Helper()
	rs.mu.Lock()
	defer rs.mu.Unlock()
	for i := len(rs.reqs) - 1; i >= 0; i-- {
		if rs.reqs[i].path == path {
			var out map[string]any
			if err := json.Unmarshal(rs.reqs[i].body, &out); err != nil {
				t.Fatalf("decode %s body %q: %v", path, rs.reqs[i].body, err)
			}
			return out
		}
	}
	t.Fatalf("no request to %s", path)
	return nil
}

func (rs *recordingServer) count() int {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	return len(rs.reqs)
}

// asJSON normalizes v through a JSON round trip so it compares with a decoded
// request body.
func asJSON(t *testing.T, v any) any {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var out any
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// Spec: §4.7 — Pinecone stores the row's layer as metadata and applies the
// query's layer filter as a metadata filter, which it evaluates before it
// selects the top K. AnyLayer sends no filter, and a filter that matches no
// layer sends no request.
func TestPinecone_LayerFilter(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rs := newRecordingServer(t, map[string]string{
		"/query":                            `{"matches":[{"id":"a@1.0.0","score":0.9,"metadata":{"artifact_id":"a","version":"1.0.0","layer":"pub"}}]}`,
		"/records/namespaces/tenant/search": `{"result":{"hits":[{"_id":"a@1.0.0","_score":0.8,"fields":{"artifact_id":"a","version":"1.0.0","layer":"pub"}}]}}`,
	})
	p, err := vector.NewPinecone(vector.PineconeConfig{APIKey: "k", Host: rs.srv.URL, Dimensions: 2})
	if err != nil {
		t.Fatal(err)
	}
	p.Client = rs.srv.Client()

	if err := p.Put(ctx, "tenant", "pub", "a", "1.0.0", []float32{1, 0}); err != nil {
		t.Fatalf("Put: %v", err)
	}
	meta := rs.last(t, "/vectors/upsert")["vectors"].([]any)[0].(map[string]any)["metadata"].(map[string]any)
	if meta["layer"] != "pub" {
		t.Errorf("upsert metadata = %v, want layer pub", meta)
	}

	got, err := p.Query(ctx, "tenant", []float32{1, 0}, 3, vector.Layers("pub", "team"))
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	want := asJSON(t, map[string]any{"layer": map[string]any{"$in": []string{"pub", "team"}}})
	if f := rs.last(t, "/query")["filter"]; !reflect.DeepEqual(f, want) {
		t.Errorf("query filter = %v, want %v", f, want)
	}
	if len(got) != 1 || got[0].Layer != "pub" {
		t.Errorf("Query = %+v, want one match in layer pub", got)
	}
	if _, err := p.Query(ctx, "tenant", []float32{1, 0}, 3, vector.AnyLayer()); err != nil {
		t.Fatalf("Query(AnyLayer): %v", err)
	}
	if f, ok := rs.last(t, "/query")["filter"]; ok {
		t.Errorf("AnyLayer query sent filter %v, want none", f)
	}

	p.InferenceModel = "m"
	if err := p.PutText(ctx, "tenant", "pub", "a", "1.0.0", "text"); err != nil {
		t.Fatalf("PutText: %v", err)
	}
	if rec := rs.last(t, "/records/namespaces/tenant/upsert"); rec["layer"] != "pub" {
		t.Errorf("records upsert = %v, want layer pub", rec)
	}
	got, err = p.QueryText(ctx, "tenant", "q", 3, vector.Layers("pub"))
	if err != nil {
		t.Fatalf("QueryText: %v", err)
	}
	search := rs.last(t, "/records/namespaces/tenant/search")
	wantText := asJSON(t, map[string]any{"layer": map[string]any{"$in": []string{"pub"}}})
	if f := search["query"].(map[string]any)["filter"]; !reflect.DeepEqual(f, wantText) {
		t.Errorf("records search filter = %v, want %v", f, wantText)
	}
	if len(got) != 1 || got[0].Layer != "pub" {
		t.Errorf("QueryText = %+v, want one match in layer pub", got)
	}

	before := rs.count()
	if got, err := p.Query(ctx, "tenant", []float32{1, 0}, 3, vector.Layers()); err != nil || got != nil {
		t.Errorf("Query(Layers()) = %+v, %v; want nil, nil", got, err)
	}
	if got, err := p.QueryText(ctx, "tenant", "q", 3, vector.Filter{}); err != nil || got != nil {
		t.Errorf("QueryText(zero Filter) = %+v, %v; want nil, nil", got, err)
	}
	if rs.count() != before {
		t.Errorf("a filter that matches no layer sent %d request(s)", rs.count()-before)
	}
}

// Spec: §4.7 — Qdrant stores the row's layer in the point payload, indexes it
// as a keyword field, and applies the layer filter beside the tenant filter.
func TestQdrant_LayerFilter(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rs := newRecordingServer(t, map[string]string{
		"/collections/c/points/search": `{"result":[{"score":0.9,"payload":{"artifact_id":"a","version":"1.0.0","layer":"pub"}}]}`,
		"/collections/c/points/query":  `{"result":{"points":[{"score":0.9,"payload":{"artifact_id":"a","version":"1.0.0","layer":"pub"}}]}}`,
	})
	q, err := vector.NewQdrant(vector.QdrantConfig{URL: rs.srv.URL, Collection: "c", Dimensions: 2})
	if err != nil {
		t.Fatal(err)
	}
	q.Client = rs.srv.Client()

	if err := q.Put(ctx, "tenant", "pub", "a", "1.0.0", []float32{1, 0}); err != nil {
		t.Fatalf("Put: %v", err)
	}
	payload := rs.last(t, "/collections/c/points")["points"].([]any)[0].(map[string]any)["payload"].(map[string]any)
	if payload["layer"] != "pub" {
		t.Errorf("point payload = %v, want layer pub", payload)
	}
	var indexed []string
	rs.mu.Lock()
	for _, r := range rs.reqs {
		if r.path == "/collections/c/index" {
			var b map[string]any
			_ = json.Unmarshal(r.body, &b)
			indexed = append(indexed, b["field_name"].(string))
		}
	}
	rs.mu.Unlock()
	if !reflect.DeepEqual(indexed, []string{"tenant_id", "layer"}) {
		t.Errorf("payload indexes created = %v, want [tenant_id layer]", indexed)
	}

	got, err := q.Query(ctx, "tenant", []float32{1, 0}, 3, vector.Layers("pub", "team"))
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	want := asJSON(t, map[string]any{"must": []map[string]any{
		{"key": "tenant_id", "match": map[string]any{"value": "tenant"}},
		{"key": "layer", "match": map[string]any{"any": []string{"pub", "team"}}},
	}})
	if f := rs.last(t, "/collections/c/points/search")["filter"]; !reflect.DeepEqual(f, want) {
		t.Errorf("search filter = %v, want %v", f, want)
	}
	if len(got) != 1 || got[0].Layer != "pub" {
		t.Errorf("Query = %+v, want one match in layer pub", got)
	}
	if _, err := q.Query(ctx, "tenant", []float32{1, 0}, 3, vector.AnyLayer()); err != nil {
		t.Fatalf("Query(AnyLayer): %v", err)
	}
	wantAny := asJSON(t, map[string]any{"must": []map[string]any{
		{"key": "tenant_id", "match": map[string]any{"value": "tenant"}},
	}})
	if f := rs.last(t, "/collections/c/points/search")["filter"]; !reflect.DeepEqual(f, wantAny) {
		t.Errorf("AnyLayer search filter = %v, want %v", f, wantAny)
	}

	q.InferenceModel = "m"
	if err := q.PutText(ctx, "tenant", "pub", "a", "1.0.0", "text"); err != nil {
		t.Fatalf("PutText: %v", err)
	}
	got, err = q.QueryText(ctx, "tenant", "q", 3, vector.Layers("pub"))
	if err != nil {
		t.Fatalf("QueryText: %v", err)
	}
	wantText := asJSON(t, map[string]any{"must": []map[string]any{
		{"key": "tenant_id", "match": map[string]any{"value": "tenant"}},
		{"key": "layer", "match": map[string]any{"any": []string{"pub"}}},
	}})
	if f := rs.last(t, "/collections/c/points/query")["filter"]; !reflect.DeepEqual(f, wantText) {
		t.Errorf("query filter = %v, want %v", f, wantText)
	}
	if len(got) != 1 || got[0].Layer != "pub" {
		t.Errorf("QueryText = %+v, want one match in layer pub", got)
	}

	before := rs.count()
	if got, err := q.Query(ctx, "tenant", []float32{1, 0}, 3, vector.Layers()); err != nil || got != nil {
		t.Errorf("Query(Layers()) = %+v, %v; want nil, nil", got, err)
	}
	if got, err := q.QueryText(ctx, "tenant", "q", 3, vector.Filter{}); err != nil || got != nil {
		t.Errorf("QueryText(zero Filter) = %+v, %v; want nil, nil", got, err)
	}
	if rs.count() != before {
		t.Errorf("a filter that matches no layer sent %d request(s)", rs.count()-before)
	}
}

// Spec: §4.7 — Weaviate stores the row's layer in the `layer` property and
// applies the layer filter in the where clause beside the tenant. The string
// values are escaped as GraphQL string literals.
func TestWeaviate_LayerFilter(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rs := newRecordingServer(t, map[string]string{
		"/v1/graphql": `{"data":{"Get":{"C":[{"artifactId":"a","version":"1.0.0","layer":"pub","_additional":{"distance":0.1}}]}}}`,
	})
	w, err := vector.NewWeaviate(vector.WeaviateConfig{URL: rs.srv.URL, Collection: "C", Dimensions: 2})
	if err != nil {
		t.Fatal(err)
	}
	w.Client = rs.srv.Client()

	if err := w.Put(ctx, "tenant", "pub", "a", "1.0.0", []float32{1, 0}); err != nil {
		t.Fatalf("Put: %v", err)
	}
	var props map[string]any
	rs.mu.Lock()
	for _, r := range rs.reqs {
		if strings.HasPrefix(r.path, "/v1/objects") {
			var b map[string]any
			_ = json.Unmarshal(r.body, &b)
			props, _ = b["properties"].(map[string]any)
		}
	}
	rs.mu.Unlock()
	if props["layer"] != "pub" {
		t.Errorf("object properties = %v, want layer pub", props)
	}

	query := func() string {
		t.Helper()
		return rs.last(t, "/v1/graphql")["query"].(string)
	}
	got, err := w.Query(ctx, `t"x`, []float32{1, 0}, 3, vector.Layers("pub", `te"am`))
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	q := query()
	for _, want := range []string{
		`operator: And`,
		`{ path: ["tenantId"], operator: Equal, valueText: "t\"x" }`,
		`{ operator: Or, operands: [{ path: ["layer"], operator: Equal, valueText: "pub" }, { path: ["layer"], operator: Equal, valueText: "te\"am" }] }`,
	} {
		if !strings.Contains(q, want) {
			t.Errorf("GraphQL query lacks %s:\n%s", want, q)
		}
	}
	if len(got) != 1 || got[0].Layer != "pub" {
		t.Errorf("Query = %+v, want one match in layer pub", got)
	}

	if _, err := w.Query(ctx, "tenant", []float32{1, 0}, 3, vector.Layers("pub")); err != nil {
		t.Fatalf("Query: %v", err)
	}
	if q := query(); strings.Contains(q, "operator: Or") || !strings.Contains(q, `{ path: ["layer"], operator: Equal, valueText: "pub" }`) {
		t.Errorf("single-layer where clause:\n%s", q)
	}
	if _, err := w.Query(ctx, "tenant", []float32{1, 0}, 3, vector.AnyLayer()); err != nil {
		t.Fatalf("Query(AnyLayer): %v", err)
	}
	if q := query(); strings.Contains(q, `"layer"`) {
		t.Errorf("AnyLayer where clause names a layer:\n%s", q)
	}

	w.Vectorizer = "text2vec-openai"
	if err := w.PutText(ctx, "tenant", "pub", "a", "1.0.0", "text"); err != nil {
		t.Fatalf("PutText: %v", err)
	}
	if _, err := w.QueryText(ctx, "tenant", "q", 3, vector.Layers("pub")); err != nil {
		t.Fatalf("QueryText: %v", err)
	}
	if q := query(); !strings.Contains(q, "nearText") || !strings.Contains(q, `valueText: "pub"`) {
		t.Errorf("QueryText query:\n%s", q)
	}

	before := rs.count()
	if got, err := w.Query(ctx, "tenant", []float32{1, 0}, 3, vector.Layers()); err != nil || got != nil {
		t.Errorf("Query(Layers()) = %+v, %v; want nil, nil", got, err)
	}
	if got, err := w.QueryText(ctx, "tenant", "q", 3, vector.Filter{}); err != nil || got != nil {
		t.Errorf("QueryText(zero Filter) = %+v, %v; want nil, nil", got, err)
	}
	if rs.count() != before {
		t.Errorf("a filter that matches no layer sent %d request(s)", rs.count()-before)
	}
}

// Spec: §4.7 — the Filter values: Layers matches the named layers only,
// AnyLayer matches every layer including the empty one, and the zero Filter
// matches nothing.
func TestFilter_Semantics(t *testing.T) {
	t.Parallel()
	f := vector.Layers("a", "b")
	if !f.Matches("a") || f.Matches("c") || f.Matches("") || f.MatchesNone() {
		t.Errorf("Layers(a, b) semantics wrong")
	}
	if ids, ok := f.LayerIDs(); !ok || !reflect.DeepEqual(ids, []string{"a", "b"}) {
		t.Errorf("Layers(a, b).LayerIDs() = %v, %v", ids, ok)
	}
	any := vector.AnyLayer()
	if !any.Matches("") || !any.Matches("x") || any.MatchesNone() {
		t.Errorf("AnyLayer semantics wrong")
	}
	if ids, ok := any.LayerIDs(); ok || ids != nil {
		t.Errorf("AnyLayer().LayerIDs() = %v, %v; want nil, false", ids, ok)
	}
	var zero vector.Filter
	if zero.Matches("") || !zero.MatchesNone() || !vector.Layers().MatchesNone() {
		t.Errorf("zero Filter semantics wrong")
	}
}
