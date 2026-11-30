package e2e

import (
	"net/http"
	"regexp"
	"strings"
	"testing"
)

var tenantUUIDRE = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)

// Spec: §7.3.1 (Write refusals for a layer the caller cannot see, Inbound
// webhook refusals) — the layer write routes answer a layer the list read
// withholds from the caller exactly as an ID that names no layer, and the
// webhook route answers every refused delivery alike, so neither discloses a
// layer identifier the list read withholds. A layer the caller sees and may
// not write is still refused with 403, and that refusal names no tenant.
func TestLayerWrites_WithheldLayerReadsAsMissing(t *testing.T) {
	t.Parallel()
	srv, _ := gwTrustedHeadersRegistry(t, "PODIUM_BOOTSTRAP_ADMINS=carol@acme.com")
	bob := http.Header{}
	bob.Set("X-Podium-User-Sub", "bob@acme.com")

	st, body := apiDoAs(t, http.MethodGet, srv.BaseURL+"/v1/layers", bob, nil)
	if st != http.StatusOK || strings.Contains(string(body), "eng-layer") {
		t.Fatalf("bob's layer list = %d %s, want 200 without eng-layer", st, body)
	}

	type probe struct {
		name   string
		method string
		url    func(id string) string
		body   func(id string) any
	}
	probes := []probe{
		{"unregister", http.MethodDelete, func(id string) string { return "/v1/layers?id=" + id }, nil},
		{"update", http.MethodPut, func(id string) string { return "/v1/layers/update?id=" + id },
			func(string) any { return map[string]any{"ref": "main"} }},
		{"reingest", http.MethodPost, func(id string) string { return "/v1/layers/reingest?id=" + id }, nil},
		{"reorder", http.MethodPost, func(string) string { return "/v1/layers/reorder" },
			func(id string) any { return map[string]any{"order": []string{id}} }},
	}
	normalized := func(b []byte, id string) string {
		return strings.ReplaceAll(strings.TrimSpace(string(b)), id, "<id>")
	}
	for _, p := range probes {
		send := func(id string) (int, string) {
			var reqBody any
			if p.body != nil {
				reqBody = p.body(id)
			}
			st, b := apiDoAs(t, p.method, srv.BaseURL+p.url(id), bob, reqBody)
			return st, normalized(b, id)
		}
		stHidden, bHidden := send("eng-layer")
		stMissing, bMissing := send("no-such-layer")
		if stHidden != http.StatusNotFound || stHidden != stMissing || bHidden != bMissing {
			t.Errorf("%s: hidden layer -> %d %s; missing layer -> %d %s; want the same 404",
				p.name, stHidden, bHidden, stMissing, bMissing)
		}
		// bob sees the public layer and holds no admin grant, so the write
		// rule refuses him with 403, naming no tenant identifier.
		st, b := send("public-layer")
		if st != http.StatusForbidden || !strings.Contains(b, `"auth.forbidden"`) {
			t.Errorf("%s on the visible public-layer: %d %s, want 403 auth.forbidden", p.name, st, b)
		}
		// The standalone tenant ID is a UUID.
		if tenantUUIDRE.MatchString(b) {
			t.Errorf("%s refusal names the tenant: %s", p.name, b)
		}
	}

	webhook := func(id string) (int, string) {
		st, b := apiDoAs(t, http.MethodPost, srv.BaseURL+"/v1/ingest/webhook/"+id, nil, map[string]any{})
		return st, normalized(b, id)
	}
	stLocal, bLocal := webhook("eng-layer")
	stMissing, bMissing := webhook("no-such-layer")
	if stLocal != http.StatusUnauthorized || stLocal != stMissing || bLocal != bMissing {
		t.Errorf("webhook: existing local layer -> %d %s; missing layer -> %d %s; want the same 401",
			stLocal, bLocal, stMissing, bMissing)
	}
	if strings.Contains(bLocal, "git source") {
		t.Errorf("webhook refusal names the source type: %s", bLocal)
	}
}
