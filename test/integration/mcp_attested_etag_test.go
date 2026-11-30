package integration

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/lennylabs/podium/pkg/store"
)

// etagExchange is one GET /v1/load_artifact the bridge sent through an
// etagProxy: the If-None-Match it carried and the registry's status and
// entity tag.
type etagExchange struct {
	ifNoneMatch, etag string
	status            int
}

// etagProxy fronts a serving fixture as alice and records every GET
// /v1/load_artifact. It refuses HEAD, so the bridge's always-revalidate
// path cannot confirm the cached record through a HEAD match and
// revalidates with a conditional GET instead.
type etagProxy struct {
	next http.Handler
	// mu guards seen.
	mu   sync.Mutex
	seen []etagExchange
}

func (p *etagProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodHead {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	r.Header.Set(asUserHeader, "alice")
	rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
	p.next.ServeHTTP(rec, r)
	if r.URL.Path != "/v1/load_artifact" {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.seen = append(p.seen, etagExchange{ifNoneMatch: r.Header.Get("If-None-Match"), etag: w.Header().Get("ETag"), status: rec.status})
}

// exchanges returns the load_artifact GETs recorded so far.
func (p *etagProxy) exchanges() []etagExchange {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]etagExchange(nil), p.seen...)
}

// statusRecorder records the status a handler writes.
type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (s *statusRecorder) WriteHeader(code int) {
	s.status = code
	s.ResponseWriter.WriteHeader(code)
}

// Spec: §7.2 (entity tag), §6.5, §12 — podium-mcp keeps the entity tag the
// registry returned for an attested version, "<content_hash>+<fingerprint>",
// with the cached record and sends that tag back as If-None-Match, so the
// revalidation of an unchanged attested version is answered 304 and the
// bridge serves the cached record. The content-hash tag alone would be
// answered in full.
func TestPodiumMCP_AttestedVersionRevalidatesWith304(t *testing.T) {
	t.Parallel()
	f := newServingFixture(t, store.NewMemory())
	proxy := &etagProxy{next: f.ts.Config.Handler}
	ts := httptest.NewServer(proxy)
	t.Cleanup(ts.Close)
	bin := buildMCP(t)
	cache := t.TempDir()
	args := map[string]any{"id": "finance/pay", "version": "1.0.0"}

	for i := range 2 {
		res := loadArtifactWith(t, bin, ts.URL, cache, args)
		if res["code"] != nil || res["error"] != nil || !strings.Contains(asString(res["manifest_body"]), "Pay.") {
			t.Fatalf("load %d: %v", i+1, res)
		}
	}
	got := proxy.exchanges()
	if len(got) != 2 {
		t.Fatalf("load_artifact GETs = %+v, want 2", got)
	}
	first, second := got[0], got[1]
	if first.status != http.StatusOK || first.ifNoneMatch != "" || !strings.Contains(first.etag, "+") {
		t.Fatalf("first GET = %+v, want an unconditional 200 with an attested entity tag", first)
	}
	if second.ifNoneMatch != first.etag {
		t.Errorf("revalidation If-None-Match = %q, want the registry's tag %q", second.ifNoneMatch, first.etag)
	}
	if second.status != http.StatusNotModified {
		t.Errorf("revalidation status = %d, want 304", second.status)
	}
}

// asString returns v as a string, or "" when it is not one.
func asString(v any) string {
	s, _ := v.(string)
	return s
}
