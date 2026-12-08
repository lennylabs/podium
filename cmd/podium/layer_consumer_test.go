package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/lennylabs/podium/internal/testharness"
	"github.com/lennylabs/podium/pkg/sync"
	"github.com/lennylabs/podium/pkg/version"
)

// Spec: §7.6.1 — podium artifact show forwards --layer as the layer
// parameter and prints the serving layer and the overridden layers to
// standard error, omitting the parenthesis when no layer is overridden; the
// --json envelope carries layer and overrides instead.
func TestArtifactShow_Layer(t *testing.T) {
	var gotLayer atomic.Value
	overrides := []string{"team-finance", "org-defaults"}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotLayer.Store(r.URL.Query().Get("layer"))
		body := map[string]any{"id": "finance/ap/pay-invoice", "version": "1.3.0", "layer": "alice-personal",
			"frontmatter": "---\nname: x\n---\n", "manifest_body": "body\n"}
		if r.URL.Query().Get("layer") == "" {
			body["overrides"] = overrides
		} else {
			body["layer"] = r.URL.Query().Get("layer")
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(body)
	}))
	defer ts.Close()
	stderr := captureStderr(t, func() {
		captureStdout(t, func() {
			if rc := artifactShow([]string{"--registry", ts.URL, "finance/ap/pay-invoice"}); rc != 0 {
				t.Errorf("rc = %d", rc)
			}
		})
	})
	if !strings.Contains(stderr, "layer: alice-personal (overrides team-finance, org-defaults)\n") {
		t.Errorf("stderr = %q, want the layer line", stderr)
	}
	stderr = captureStderr(t, func() {
		captureStdout(t, func() {
			if rc := artifactShow([]string{"--registry", ts.URL, "--layer", "team finance", "finance/ap/pay-invoice"}); rc != 0 {
				t.Errorf("rc = %d", rc)
			}
		})
	})
	if gotLayer.Load() != "team finance" {
		t.Errorf("layer parameter = %v, want the raw layer ID", gotLayer.Load())
	}
	if !strings.Contains(stderr, "layer: team finance\n") {
		t.Errorf("stderr = %q, want a layer line without a parenthesis", stderr)
	}
	out := captureStdout(t, func() {
		if rc := artifactShow([]string{"--registry", ts.URL, "--json", "finance/ap/pay-invoice"}); rc != 0 {
			t.Errorf("rc = %d", rc)
		}
	})
	var env struct {
		Layer     string   `json:"layer"`
		Overrides []string `json:"overrides"`
	}
	if err := json.Unmarshal([]byte(out), &env); err != nil || env.Layer != "alice-personal" || len(env.Overrides) != 2 {
		t.Errorf("--json = %s (%v), want layer and overrides", out, err)
	}
	var buf bytes.Buffer
	printLayer(&buf, []byte(`{"layer":"evil\u001b[2J\nlayer","overrides":["a\tb"]}`))
	if strings.ContainsAny(buf.String(), "\x1b\t") || strings.Count(buf.String(), "\n") != 1 {
		t.Errorf("printLayer wrote a control character: %q", buf.String())
	}
	buf.Reset()
	printLayer(&buf, []byte(`{"id":"x"}`))
	if buf.Len() != 0 {
		t.Errorf("a response with no layer printed %q", buf.String())
	}
}

// layerVerifyStub serves one sealed load_artifact record for podium verify,
// signed under priv, as a 0.8.0 registry when v3 is set and as a release
// before 0.8.0 otherwise. hits counts the requests and header records the
// last delivery record header.
func layerVerifyStub(t *testing.T, v3 bool, signer func(string) string) (*httptest.Server, *atomic.Int32, *atomic.Value) {
	t.Helper()
	var hits atomic.Int32
	var header atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		header.Store(r.Header.Get("X-Podium-Delivery-Record"))
		h := http.Header{}
		if v3 {
			h = r.Header
		}
		resp := testharness.SealDelivery(testharness.NegotiateDelivery(h, map[string]any{
			"id": "finance/pay", "type": "agent", "version": "1.0.0", "layer": "team-finance",
			"content_hash": "sha256:" + strings.Repeat("a", 64),
			"frontmatter":  "---\ntype: agent\nversion: 1.0.0\n---\nbody\n", "manifest_body": "body\n",
		}, "team-finance"))
		resp["delivery_signature"] = signer(resp["delivery_hash"].(string))
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(resp)
	}))
	t.Cleanup(srv.Close)
	return srv, &hits, &header
}

// Spec: §4.7.10 (Layer verification setting), §4.7.9 — podium verify
// <artifact> asks for a version 3 record and resolves the setting from the
// variable and defaults.require_layer_verification: under true a version 2
// record fails the command with status 1 and materialize.request_mismatch,
// under false it passes, a version 3 record passes under true, and an
// invalid value exits 2 before the request.
// Matrix: §6.10 (materialize.request_mismatch)
func TestVerifyCmd_LayerVerification(t *testing.T) {
	priv, _ := writeRegistryKeyFile(t)
	sign := func(h string) string { return signWith(t, priv, h) }
	for _, c := range []struct {
		name, setting string
		v3            bool
		want          int
		stdout        string
	}{
		{"false accepts version 2", "false", false, 0, "request binding: ok"},
		{"true refuses version 2", "true", false, 1, "materialize.request_mismatch (delivery_record)"},
		{"true accepts version 3", "true", true, 0, "request binding: ok"},
	} {
		t.Run(c.name, func(t *testing.T) {
			srv, hits, header := layerVerifyStub(t, c.v3, sign)
			t.Setenv("PODIUM_REQUIRE_LAYER_VERIFICATION", c.setting)
			var code int
			var stdout string
			withStderr(t, func() {
				stdout = captureStdout(t, func() { code = verifyCmd([]string{"--registry", srv.URL, "finance/pay"}) })
			})
			if code != c.want || !strings.Contains(stdout, c.stdout) {
				t.Errorf("verify = %d, stdout %q; want %d and %q", code, stdout, c.want, c.stdout)
			}
			if hits.Load() != 1 || header.Load() != version.DeliveryRecordHeaderValue() {
				t.Errorf("hits = %d, header = %v; want one request naming the highest implemented version", hits.Load(), header.Load())
			}
		})
	}
	srv, hits, _ := layerVerifyStub(t, true, sign)
	t.Setenv("PODIUM_REQUIRE_LAYER_VERIFICATION", "yes")
	var code int
	stderr := captureStderr(t, func() { code = verifyCmd([]string{"--registry", srv.URL, "finance/pay"}) })
	if code != 2 || hits.Load() != 0 || !strings.Contains(stderr, "PODIUM_REQUIRE_LAYER_VERIFICATION") {
		t.Errorf("invalid setting: code %d, hits %d, stderr %q; want 2 before any request", code, hits.Load(), stderr)
	}
}

// Spec: §7.5, §7.5.1 — the CLI writes each layer change on standard error
// and exits 2 on a scope the run refuses as configuration.
func TestSyncCLI_LayerChangeAndScopeError(t *testing.T) {
	var buf bytes.Buffer
	reportLayerChanges(&buf, []sync.LayerChange{{ID: "finance/ap/pay-invoice", Layer: "alice-personal", Previous: "team-finance"}})
	if buf.String() != "finance/ap/pay-invoice: served from alice-personal (was team-finance)\n" {
		t.Errorf("line = %q", buf.String())
	}
	buf.Reset()
	reportLayerChanges(&buf, []sync.LayerChange{{ID: "a", Layer: "evil\x1b[2J\nlayer", Previous: "old\u202elayer"}})
	if got := buf.String(); strings.ContainsAny(got, "\x1b\u202e") || strings.Count(got, "\n") != 1 {
		t.Errorf("layer-change line %q carries a control or format character", got)
	}
	var reported bool
	stderr := captureStderr(t, func() {
		reported = reportDeliveryConfigError(&sync.ScopeError{Err: os.ErrInvalid}, "target t: ")
	})
	if !reported || !strings.HasPrefix(stderr, "target t: error: ") {
		t.Errorf("reported %v, stderr %q", reported, stderr)
	}
	if reportDeliveryConfigError(os.ErrNotExist, "") {
		t.Error("another error was reported as configuration")
	}
	if got := formatToggles([]sync.LockToggle{{ID: "a", Layer: "team finance"}, {ID: "b"}}); got != "a@layer:team%20finance, b" {
		t.Errorf("formatToggles = %q", got)
	}
}

// copyVerifyStub serves one sealed load_artifact record for podium verify
// from the layer served, as a 0.8.0 registry when v3 is set and as a release
// before 0.8.0 otherwise, and records the query of each request.
func copyVerifyStub(t *testing.T, v3 bool, served string, signer func(string) string) (*httptest.Server, *[]string) {
	t.Helper()
	var queries []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		queries = append(queries, r.URL.RawQuery)
		h := http.Header{}
		if v3 {
			h = r.Header
		}
		resp := testharness.SealDelivery(testharness.NegotiateDelivery(h, map[string]any{
			"id": "finance/pay", "type": "agent", "version": "1.0.0", "layer": served,
			"content_hash": "sha256:" + strings.Repeat("a", 64),
			"frontmatter":  "---\ntype: agent\nversion: 1.0.0\n---\nbody\n", "manifest_body": "body\n",
		}, served))
		resp["delivery_signature"] = signer(resp["delivery_hash"].(string))
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(resp)
	}))
	t.Cleanup(srv.Close)
	return srv, &queries
}

// Spec: §4.2 (Layer-qualified references), §4.7.9, §4.7.10 (Record version
// negotiation) — the <artifact> argument of podium verify accepts the layer
// qualifier with no pin. The command reads that layer's copy with the raw
// layer ID in the layer parameter and binds the record to that layer as an
// explicit request: a version 3 record of that layer passes, a version 2
// record and a record of another layer fail with status 1 and
// materialize.request_mismatch, whatever the layer verification setting. A
// pin, with or without a layer, and a layer-ref that breaks the §4.6 layer ID
// rule, a percent-encoded one included, are refused before any request. Standard error reads verify ok only when the
// command exits 0, so a refused binding beside a delivery signature that
// verifies does not read as success.
// Matrix: §6.10 (materialize.request_mismatch)
func TestVerifyCmd_LayerQualifiedArgument(t *testing.T) {
	priv, _ := writeRegistryKeyFile(t)
	sign := func(h string) string { return signWith(t, priv, h) }
	t.Setenv("PODIUM_REQUIRE_LAYER_VERIFICATION", "false")
	for _, c := range []struct {
		name, arg, served string
		v3                bool
		want              int
		stdout, query     string
	}{
		{"a version 3 record of the layer", "finance/pay@layer:team-finance", "team-finance", true, 0,
			"request binding: ok", "id=finance%2Fpay&layer=team-finance"},
		{"a layer ID with a dot and an underscore", "finance/pay@layer:acme.legal_2", "acme.legal_2", true, 0,
			"request binding: ok", "id=finance%2Fpay&layer=acme.legal_2"},
		{"a version 2 record", "finance/pay@layer:team-finance", "team-finance", false, 1,
			"materialize.request_mismatch (delivery_record)", "id=finance%2Fpay&layer=team-finance"},
		{"a record of another layer", "finance/pay@layer:team-finance", "org-defaults", true, 1,
			"materialize.request_mismatch (layer)", "id=finance%2Fpay&layer=team-finance"},
		{"a bare ID", "finance/pay", "team-finance", false, 0, "request binding: ok", "id=finance%2Fpay"},
	} {
		t.Run(c.name, func(t *testing.T) {
			srv, queries := copyVerifyStub(t, c.v3, c.served, sign)
			var code int
			var stdout string
			stderr := captureStderr(t, func() {
				stdout = captureStdout(t, func() { code = verifyCmd([]string{"--registry", srv.URL, c.arg}) })
			})
			if code != c.want || !strings.Contains(stdout, c.stdout) {
				t.Errorf("verify %s = %d, stdout %q; want %d and %q", c.arg, code, stdout, c.want, c.stdout)
			}
			// The delivery signature verifies in every case, so the result
			// line is the only part that tells a refused binding apart.
			if wantOK := c.want == 0; strings.Contains(stderr, "verify ok") != wantOK {
				t.Errorf("verify %s stderr %q; want verify ok only when the command exits 0", c.arg, stderr)
			}
			if len(*queries) != 1 || (*queries)[0] != c.query {
				t.Errorf("queries = %q; want one request with %q", *queries, c.query)
			}
		})
	}
	for _, arg := range []string{"finance/pay@layer:team-finance@1.0.0", "finance/pay@1.0.0", "finance/pay@layer:team%2dfinance", "finance/pay@layer:", "finance/pay@layer:acme%2Flegal", "finance/pay@layer:Team-Finance", "finance/pay@layer:overlay"} {
		t.Run("refuses "+arg, func(t *testing.T) {
			srv, queries := copyVerifyStub(t, true, "team-finance", sign)
			var code int
			stderr := captureStderr(t, func() {
				_ = captureStdout(t, func() { code = verifyCmd([]string{"--registry", srv.URL, arg}) })
			})
			if code != 1 || len(*queries) != 0 || !strings.Contains(stderr, "materialize.request_mismatch") {
				t.Errorf("verify %s = %d, %d requests, stderr %q; want 1 before any request", arg, code, len(*queries), stderr)
			}
		})
	}
}
