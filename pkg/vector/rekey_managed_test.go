package vector_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/lennylabs/podium/pkg/vector"
)

// The per-layer IDs below were computed outside Go: the first 16 bytes of
// SHA-256 over the Pinecone ID, with the version nibble set to 8 and the
// RFC 9562 variant bits, in the 8-4-4-4-12 form. The old IDs are the FNV-64
// derivations of "tenant/a@1.0.0" that earlier releases used.
const (
	newIDTenantPubA = "d36b9206-a745-828a-a43c-c8b48f87ab7e"
	oldQdrantID     = "10879316420151518146"
	oldWeaviateID   = "96fb18a4-9e34-a3c2-96fb-18a49e34a3c2"
)

// requestLog records each request as "METHOD path?query body".
type requestLog struct {
	mu   sync.Mutex
	reqs []string
}

func (l *requestLog) add(r *http.Request, body string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	q := ""
	if r.URL.RawQuery != "" {
		q = "?" + r.URL.RawQuery
	}
	l.reqs = append(l.reqs, r.Method+" "+r.URL.Path+q+" "+strings.TrimSpace(body))
}

func (l *requestLog) all() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.Join(l.reqs, "\n")
}

// managedServer answers every request with the body respond returns for it
// and records it.
func managedServer(t *testing.T, respond func(r *http.Request) (int, string)) (*httptest.Server, *requestLog) {
	t.Helper()
	log := &requestLog{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		in, _ := io.ReadAll(r.Body)
		log.add(r, string(in))
		status, out := respond(r)
		w.WriteHeader(status)
		_, _ = w.Write([]byte(out))
	}))
	t.Cleanup(srv.Close)
	return srv, log
}

// Spec: §4.7 (Vector keys), §13.4 (Key migrations) — Qdrant keys a point by
// the per-layer UUID, reads and deletes the vector under the FNV-64 ID that
// earlier releases wrote, writes a moved vector whatever the configured
// dimension, and reports that DOMAIN.md writes delete their old IDs.
func TestQdrant_PerLayerAndOldIDs(t *testing.T) {
	t.Parallel()
	srv, log := managedServer(t, func(r *http.Request) (int, string) {
		if r.Method == http.MethodPost && r.URL.Path == "/collections/c/points" {
			return 200, `{"result":[{"vector":[0.5,0.5,0.5]}]}`
		}
		return 200, `{}`
	})
	q, err := vector.NewQdrant(vector.QdrantConfig{URL: srv.URL, Collection: "c", Dimensions: 2})
	if err != nil {
		t.Fatal(err)
	}
	q.Client = srv.Client()
	_ = q.Prepare(context.Background())
	ctx := context.Background()
	old, oerr := q.OldVector(ctx, "tenant", "pub", "a", "1.0.0")
	err = errors.Join(oerr,
		q.MoveVector(ctx, "tenant", "pub", "a", "1.0.0", old),
		q.DeleteOldID(ctx, "tenant", "pub", "a", "1.0.0"),
		q.Delete(ctx, "tenant", "pub", "a", "1.0.0"))
	got := log.all()
	for _, want := range []string{
		`POST /collections/c/points {"ids":[` + oldQdrantID + `],"with_payload":false,"with_vector":true}`,
		`"id":"` + newIDTenantPubA + `","payload":{"artifact_id":"a","layer":"pub","tenant_id":"tenant","version":"1.0.0"},"vector":[0.5,0.5,0.5]`,
		`POST /collections/c/points/delete?wait=true {"points":[` + oldQdrantID + `]}`,
		`POST /collections/c/points/delete?wait=true {"points":["` + newIDTenantPubA + `"]}`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("requests lack %s\n%s", want, got)
		}
	}
	if err != nil || len(old) != 3 || !q.DomainOldIDs() {
		t.Errorf("err=%v old=%v DomainOldIDs=%v", err, old, q.DomainOldIDs())
	}
}

// Spec: §4.7 (Vector keys), §13.4 (Key migrations) — Weaviate keys an object
// by the per-layer UUID and reads and deletes the vector under the FNV-64
// object ID that earlier releases wrote; a missing old object reads as
// ErrNotFound.
func TestWeaviate_PerLayerAndOldIDs(t *testing.T) {
	t.Parallel()
	srv, log := managedServer(t, func(r *http.Request) (int, string) {
		switch {
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, oldWeaviateID):
			return 200, `{"vector":[1,0,0]}`
		case r.Method == http.MethodGet:
			return 404, `{}`
		}
		return 200, `{}`
	})
	w, err := vector.NewWeaviate(vector.WeaviateConfig{URL: srv.URL, Collection: "C", Dimensions: 2})
	if err != nil {
		t.Fatal(err)
	}
	w.Client = srv.Client()
	ctx := context.Background()
	old, oerr := w.OldVector(ctx, "tenant", "pub", "a", "1.0.0")
	_, missing := w.OldVector(ctx, "tenant", "pub", "b", "1.0.0")
	err = errors.Join(oerr,
		w.MoveVector(ctx, "tenant", "pub", "a", "1.0.0", old),
		w.DeleteOldID(ctx, "tenant", "pub", "a", "1.0.0"))
	got := log.all()
	for _, want := range []string{
		"GET /v1/objects/C/" + oldWeaviateID + "?include=vector",
		"PUT /v1/objects/C/" + newIDTenantPubA + ` {"class":"C","id":"` + newIDTenantPubA + `","properties":{"artifactId":"a","layer":"pub","tenantId":"tenant","version":"1.0.0"},"vector":[1,0,0]}`,
		"DELETE /v1/objects/C/" + oldWeaviateID,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("requests lack %s\n%s", want, got)
		}
	}
	if err != nil || len(old) != 3 || !errors.Is(missing, vector.ErrNotFound) || !w.DomainOldIDs() {
		t.Errorf("err=%v old=%v missing=%v DomainOldIDs=%v", err, old, missing, w.DomainOldIDs())
	}
}

// Spec: §4.7 (Vector keys), §13.4 (Key migrations) — Pinecone keeps the
// prefixed per-layer ID, reads and deletes the vector under the layerless
// "<id>@<version>" ID of 0.7.0, and reports that DOMAIN.md writes need no
// old-ID delete, because earlier builds wrote those under the prefixed ID.
func TestPinecone_PerLayerAndOldIDs(t *testing.T) {
	t.Parallel()
	srv, log := managedServer(t, func(r *http.Request) (int, string) {
		if r.URL.Path == "/vectors/fetch" {
			return 200, `{"vectors":{"a@1.0.0":{"values":[1,0,0]}}}`
		}
		return 200, `{}`
	})
	p, err := vector.NewPinecone(vector.PineconeConfig{APIKey: "k", Host: srv.URL, Dimensions: 2})
	if err != nil {
		t.Fatal(err)
	}
	p.Client = srv.Client()
	ctx := context.Background()
	old, oerr := p.OldVector(ctx, "tenant", "pub", "a", "1.0.0")
	err = errors.Join(oerr,
		p.MoveVector(ctx, "tenant", "pub", "a", "1.0.0", old),
		p.DeleteOldID(ctx, "tenant", "pub", "a", "1.0.0"))
	got := log.all()
	for _, want := range []string{
		"GET /vectors/fetch?ids=a%401.0.0&namespace=tenant",
		`"id":"tenant/pub/a@1.0.0"`,
		`POST /vectors/delete {"ids":["a@1.0.0"],"namespace":"tenant"}`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("requests lack %s\n%s", want, got)
		}
	}
	if err != nil || len(old) != 3 || p.DomainOldIDs() {
		t.Errorf("err=%v old=%v DomainOldIDs=%v", err, old, p.DomainOldIDs())
	}
}

// Spec: §4.7 (Vector keys) — the per-layer UUID escapes the tenant and the
// layer, so a "/" inside either names another row than the split it
// resembles.
func TestManaged_PerLayerIDEscapesTenantAndLayer(t *testing.T) {
	t.Parallel()
	srv, log := managedServer(t, func(*http.Request) (int, string) { return 200, `{}` })
	q, _ := vector.NewQdrant(vector.QdrantConfig{URL: srv.URL, Collection: "c", Dimensions: 3})
	q.Client = srv.Client()
	if err := q.Delete(context.Background(), "a/b", "l x", "finance/ap", vector.DomainVersionPrefix+"l x"); err != nil {
		t.Fatal(err)
	}
	if got := log.all(); !strings.Contains(got, `{"points":["7d77770c-a511-858d-bcc8-61ebe356d330"]}`) {
		t.Errorf("delete of the escaped key: %s", got)
	}
	if _, ok := vector.OldIDsOf(vector.NewMemory(2)); ok {
		t.Errorf("the memory backend reports old IDs")
	}
}
