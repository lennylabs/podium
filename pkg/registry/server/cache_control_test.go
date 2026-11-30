package server_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/lennylabs/podium/pkg/registry/server"
)

// Spec: §7.2 (Response caching) — every meta-tool response, a refusal
// included, carries the private directive, so a shared cache in front of the
// registry never serves one caller's visibility-filtered answer to another.
// /healthz and /readyz depend on no caller and are left alone.
func TestPrivateCaching_MetaToolResponses(t *testing.T) {
	t.Parallel()
	ts, _ := newHealthFixture(t)
	cases := []struct {
		path string
		want string
	}{
		{"/v1/load_artifact?id=missing", "private, no-cache"},
		{"/v1/load_artifact", "private, no-cache"},
		{"/v1/search_artifacts?query=x", "private, no-cache"},
		{"/v1/load_domain?path=", "private, no-cache"},
		{"/v1/quota", "private, no-cache"},
		{"/v1/attestations/sha256:00", "private, no-cache"},
		{"/healthz", ""},
		{"/readyz", ""},
	}
	for _, c := range cases {
		resp, err := http.Get(ts.URL + c.path)
		if err != nil {
			t.Fatalf("GET %s: %v", c.path, err)
		}
		_ = resp.Body.Close()
		if got := resp.Header.Get("Cache-Control"); got != c.want {
			t.Errorf("GET %s (%d) Cache-Control = %q, want %q", c.path, resp.StatusCode, got, c.want)
		}
	}
}

// Spec: §7.2 (Response caching) — the middleware sets the default before the
// wrapped handler runs, so a handler that fixes its own private policy keeps
// it, and a path outside the identity-dependent prefixes gets no header.
func TestPrivateCaching_HandlerOverrideAndExemptPaths(t *testing.T) {
	t.Parallel()
	h := server.PrivateCaching(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/objects/k" {
			w.Header().Set("Cache-Control", "private, max-age=31536000, immutable")
		}
		w.WriteHeader(http.StatusOK)
	}))
	cases := map[string]string{
		"/v1/layers":     "private, no-cache",
		"/scim/v2/Users": "private, no-cache",
		"/objects/k":     "private, max-age=31536000, immutable",
		"/app/index.js":  "",
		"/metrics":       "",
		"/":              "",
	}
	for path, want := range cases {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if got := rec.Header().Get("Cache-Control"); got != want {
			t.Errorf("%s Cache-Control = %q, want %q", path, got, want)
		}
	}
}
