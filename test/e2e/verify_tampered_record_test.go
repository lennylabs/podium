package e2e

// End-to-end coverage for the §4.7.10 step 7 comparison in podium verify
// <artifact>: a tampering proxy in front of a 0.8.0 registry alters the
// load_artifact exchange, and the command refuses every altered record before
// it binds it, as podium-mcp, the SDKs, and podium sync refuse it.

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

// tamperProxy forwards every request to base and lets rewrite alter the
// query of a load_artifact request and the decoded members of its 200
// response. Every other exchange passes through unchanged.
func tamperProxy(t *testing.T, base string, rewriteQuery func(url.Values), rewriteBody func(map[string]any)) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		isLoad := r.URL.Path == "/v1/load_artifact"
		if isLoad && rewriteQuery != nil {
			rewriteQuery(q)
		}
		req, err := http.NewRequestWithContext(r.Context(), r.Method, base+r.URL.Path+"?"+q.Encode(), r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		req.Header = r.Header.Clone()
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		defer func() { _ = resp.Body.Close() }()
		body, _ := io.ReadAll(resp.Body)
		if isLoad && resp.StatusCode == http.StatusOK && rewriteBody != nil {
			var members map[string]any
			dec := json.NewDecoder(bytes.NewReader(body))
			dec.UseNumber()
			if err := dec.Decode(&members); err == nil {
				rewriteBody(members)
				body, _ = json.Marshal(members)
			}
		}
		w.Header().Set("Content-Type", resp.Header.Get("Content-Type"))
		w.WriteHeader(resp.StatusCode)
		_, _ = w.Write(body)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// Spec: §4.7.9, §4.7.10 (step 7), §4.7.11 (Request binding) — podium verify
// <artifact> recomputes delivery_hash from the record it decoded and compares
// it with the served value before it binds the record. A version 3 record of
// one layer relabelled as another layer's copy, an edited manifest body, and
// a dropped delivery_record member each fail the command with exit status 1
// and materialize.content_hash_mismatch, the binding is not reported as
// passed, and nothing on standard error reads as success. The untampered
// exchange through the same proxy passes.
// Matrix: §6.10 (materialize.content_hash_mismatch)
func TestVerify_RefusesTamperedRecord_E2E(t *testing.T) {
	t.Parallel()
	base, home, bob := lcE2EServer(t)
	env := lcClientEnv(t, home, bob, "PODIUM_VERIFY_SIGNATURES=always")

	clean := tamperProxy(t, base, nil, nil)
	res := runPodium(t, "", env, "verify", "--registry", clean, "finance/secret/ledger@layer:restricted")
	if res.Exit != 0 || !strings.Contains(res.Stdout, "request binding: ok") || !strings.Contains(res.Stderr, "verify ok") {
		t.Fatalf("untampered verify exit=%d stdout=%s stderr=%s, want 0", res.Exit, res.Stdout, res.Stderr)
	}

	for _, c := range []struct {
		name     string
		arg      string
		query    func(url.Values)
		body     func(map[string]any)
		wantNote string
	}{
		{
			name: "a record of the shared layer relabelled as the restricted layer's copy",
			arg:  "finance/ap/pay-invoice@layer:restricted",
			query: func(q url.Values) {
				if q.Get("layer") == "restricted" {
					q.Set("layer", "shared")
				}
			},
			body: func(m map[string]any) { m["layer"] = "restricted" },
		},
		{
			name: "an edited manifest body, bare form",
			arg:  "finance/ap/pay-invoice",
			body: func(m map[string]any) { m["manifest_body"] = "do something else\n" },
		},
		{
			name: "an edited manifest body, qualified form",
			arg:  "finance/secret/ledger@layer:restricted",
			body: func(m map[string]any) { m["manifest_body"] = "do something else\n" },
		},
		{
			name: "a dropped delivery_record member, bare form",
			arg:  "finance/ap/pay-invoice",
			body: func(m map[string]any) { delete(m, "delivery_record") },
		},
		{
			name: "an edited content_hash member",
			arg:  "finance/ap/pay-invoice",
			body: func(m map[string]any) { m["content_hash"] = "sha256:" + strings.Repeat("0", 64) },
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			proxy := tamperProxy(t, base, c.query, c.body)
			res := runPodium(t, "", env, "verify", "--registry", proxy, c.arg)
			if res.Exit != 1 {
				t.Errorf("verify %s exit=%d stdout=%s stderr=%s, want 1", c.arg, res.Exit, res.Stdout, res.Stderr)
			}
			if !strings.Contains(res.Stderr, "materialize.content_hash_mismatch") {
				t.Errorf("stderr = %s, want materialize.content_hash_mismatch", res.Stderr)
			}
			if strings.Contains(res.Stdout, "request binding: ok") || strings.Contains(res.Stderr, "verify ok") {
				t.Errorf("a tampered record reported success: stdout=%s stderr=%s", res.Stdout, res.Stderr)
			}
		})
	}
}

// Spec: §4.7.9, §4.7.11 (Request binding) — a record whose delivery
// signature verifies and whose binding refuses it fails podium verify with
// exit status 1, and standard error carries a failure line rather than
// verify ok: a proxy that rewrites the layer parameter alone makes the
// registry serve the shared layer's untampered version 3 record for a request
// that names the restricted layer.
// Matrix: §6.10 (materialize.request_mismatch)
func TestVerify_RefusedBindingPrintsNoSuccess_E2E(t *testing.T) {
	t.Parallel()
	base, home, bob := lcE2EServer(t)
	env := lcClientEnv(t, home, bob)
	proxy := tamperProxy(t, base, func(q url.Values) {
		if q.Get("layer") == "restricted" {
			q.Set("layer", "shared")
		}
	}, nil)
	res := runPodium(t, "", env, "verify", "--registry", proxy, "finance/ap/pay-invoice@layer:restricted")
	if res.Exit != 1 || !strings.Contains(res.Stdout, "materialize.request_mismatch (layer)") {
		t.Errorf("verify exit=%d stdout=%s stderr=%s, want 1 and the layer refusal", res.Exit, res.Stdout, res.Stderr)
	}
	if strings.Contains(res.Stderr, "verify ok") || !strings.Contains(res.Stderr, "verify failed") {
		t.Errorf("stderr = %s, want a failure line and no verify ok", res.Stderr)
	}
}
