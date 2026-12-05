package server_test

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/registry/server"
	"github.com/lennylabs/podium/pkg/store"
)

// layerIDCallers are the callers a layer ID case drives, chosen per request
// by the X-Test-Caller header: erin is a tenant admin, bob owns the stored
// user-defined layer, and carol is a member of the group the admin-defined
// layer declares.
var layerIDCallers = map[string]layer.Identity{
	"erin":  {Sub: "erin", IsAuthenticated: true},
	"bob":   {Sub: "bob", IsAuthenticated: true},
	"carol": {Sub: "carol", IsAuthenticated: true, Groups: []string{"acme-finance"}},
}

// newLayerIDServer serves the layer and webhook routes over st, with erin as
// the only caller the admin arm admits.
func newLayerIDServer(t *testing.T, st store.Store) (api, hooks string) {
	t.Helper()
	e := server.NewLayerEndpoint(st, "t", server.NewModeTracker()).
		WithAdminAuth(func(r *http.Request) error {
			if r.Header.Get("X-Test-Caller") == "erin" {
				return nil
			}
			return server.ErrAdminRequired
		}).
		WithIdentityResolver(func(r *http.Request) (layer.Identity, error) {
			return layerIDCallers[r.Header.Get("X-Test-Caller")], nil
		})
	a := httptest.NewServer(e.Handler())
	t.Cleanup(a.Close)
	h := httptest.NewServer(e.WebhookHandler())
	t.Cleanup(h.Close)
	return a.URL, h.URL
}

// layerIDCall sends one request as caller and returns the status and body.
func layerIDCall(t *testing.T, caller, method, rawURL string, body any) (int, []byte) {
	t.Helper()
	var payload string
	if body != nil {
		b, _ := json.Marshal(body)
		payload = string(b)
	}
	return call(t, method, rawURL, payload, map[string]string{"X-Test-Caller": caller, "Content-Type": "application/json"})
}

// wantLayerIDRefusal asserts 400 registry.invalid_argument with
// details.constraint "layer_id".
func wantLayerIDRefusal(t *testing.T, op string, status int, body []byte) {
	t.Helper()
	if status != http.StatusBadRequest {
		t.Errorf("%s: status %d, want 400: %s", op, status, body)
		return
	}
	env := refusalEnvelope(t, body)
	if env.Code != "registry.invalid_argument" || env.Details["constraint"] != "layer_id" {
		t.Errorf("%s: %s %v, want registry.invalid_argument with constraint layer_id", op, env.Code, env.Details)
	}
}

// Spec: §7.3.1 (Layer IDs), §4.6 (Layer IDs) — a register request whose ID
// breaks the layer ID rule is refused with 400 registry.invalid_argument and
// details.constraint "layer_id" and stores nothing, and an ID that meets the
// rule registers.
func TestLayerRegister_LayerIDRule(t *testing.T) {
	t.Parallel()
	st := newLayerWriteStore(t)
	api, _ := newLayerIDServer(t, st)
	refused := []string{"Team", "team finance", "a/b", "a@b", "a%20b", "a~b", "café", ".x", "x.", "-x", "overlay",
		strings.Repeat("a", 65), "a\nb"}
	for _, id := range refused {
		status, body := layerIDCall(t, "erin", http.MethodPost, api+"/v1/layers",
			map[string]any{"id": id, "source_type": "git", "repo": "https://github.com/acme/a.git", "ref": "main"})
		wantLayerIDRefusal(t, "register "+id, status, body)
		if id != "overlay" && strings.Contains(string(body), id) {
			t.Errorf("register %q: the refusal echoes the ID: %s", id, body)
		}
	}
	accepted := []string{"a", "0", "team_finance.v2", strings.Repeat("b", 64)}
	for _, id := range accepted {
		status, body := layerIDCall(t, "erin", http.MethodPost, api+"/v1/layers",
			map[string]any{"id": id, "source_type": "git", "repo": "https://github.com/acme/a.git", "ref": "main"})
		if status != http.StatusCreated {
			t.Errorf("register %q: status %d, want 201: %s", id, status, body)
		}
	}
	layers, err := st.ListLayerConfigs(context.Background(), "t")
	if err != nil {
		t.Fatal(err)
	}
	if len(layers) != len(accepted) {
		t.Errorf("stored %d layers, want the %d accepted ones", len(layers), len(accepted))
	}
}

// seedInvalidLayers stores the layers an earlier release admitted: an
// admin-defined layer "Team Finance" that declares the group carol is in, and
// a user-defined layer "Bob's" that bob owns, beside a valid layer.
func seedInvalidLayers(t *testing.T, st store.Store) {
	t.Helper()
	now := time.Now().UTC()
	for _, cfg := range []store.LayerConfig{
		{TenantID: "t", ID: "Team Finance", SourceType: "git", Repo: "https://github.com/acme/fin.git", Ref: "main",
			Groups: []string{"acme-finance"}, Order: 10, CreatedAt: now, WebhookSecret: "s"},
		{TenantID: "t", ID: "Bob's", SourceType: "git", Repo: "https://github.com/bob/p.git", Ref: "main",
			UserDefined: true, Owner: "bob", Users: []string{"bob"}, Order: 20, CreatedAt: now},
		{TenantID: "t", ID: "team-finance", SourceType: "git", Repo: "https://github.com/acme/fin.git", Ref: "main",
			Groups: []string{"acme-finance"}, Order: 30, CreatedAt: now, WebhookSecret: "s"},
	} {
		seedLayer(t, st, cfg)
	}
}

// listedIDs reads GET /v1/layers as caller and returns each ID with its
// invalid_id member.
func listedIDs(t *testing.T, api, caller string) map[string]bool {
	t.Helper()
	status, body := layerIDCall(t, caller, http.MethodGet, api+"/v1/layers", nil)
	if status != http.StatusOK {
		t.Fatalf("list as %s: %d %s", caller, status, body)
	}
	var resp struct {
		Layers []struct {
			ID        string `json:"id"`
			InvalidID *bool  `json:"invalid_id"`
		} `json:"layers"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		t.Fatal(err)
	}
	out := map[string]bool{}
	for _, l := range resp.Layers {
		out[l.ID] = l.InvalidID != nil && *l.InvalidID
		if l.InvalidID != nil && !*l.InvalidID {
			t.Errorf("layer %q carries invalid_id: false; the member is omitted on a valid layer", l.ID)
		}
	}
	return out
}

// Spec: §7.3.1 (Layer read visibility, The layer object), §4.6 (Stored
// layers whose ID breaks the rule) — the list read returns a stored layer
// whose ID breaks the rule, with invalid_id: true, to a tenant admin and to
// the owner of a user-defined layer, and to no other caller, a member of the
// layer's group included.
func TestLayerList_InvalidStoredIDs(t *testing.T) {
	t.Parallel()
	st := newLayerWriteStore(t)
	seedInvalidLayers(t, st)
	api, _ := newLayerIDServer(t, st)

	if got := listedIDs(t, api, "erin"); len(got) != 3 || !got["Team Finance"] || !got["Bob's"] || got["team-finance"] {
		t.Errorf("admin list = %v, want both invalid layers flagged and team-finance unflagged", got)
	}
	if got := listedIDs(t, api, "bob"); len(got) != 1 || !got["Bob's"] {
		t.Errorf("owner list = %v, want only Bob's, flagged", got)
	}
	got := listedIDs(t, api, "carol")
	if _, ok := got["team-finance"]; !ok || len(got) != 1 {
		t.Errorf("group member list = %v, want team-finance alone", got)
	}
}

// Spec: §7.3.1 (Layer IDs, Write refusals for a layer the caller cannot
// see), §4.6 (Stored layers whose ID breaks the rule) — update, reorder,
// reingest, and restore refuse a stored layer whose ID breaks the rule with
// constraint layer_id; a caller that does not see the layer reads 404;
// unregister takes it by its stored ID; and a webhook delivery that names it
// is refused as one that names no layer.
func TestLayerWrites_InvalidStoredIDs(t *testing.T) {
	t.Parallel()
	st := newLayerWriteStore(t)
	seedInvalidLayers(t, st)
	api, hooks := newLayerIDServer(t, st)
	q := url.QueryEscape("Team Finance")

	status, body := layerIDCall(t, "erin", http.MethodPut, api+"/v1/layers/update?id="+q, map[string]any{"ref": "dev"})
	wantLayerIDRefusal(t, "update", status, body)
	status, body = layerIDCall(t, "erin", http.MethodPost, api+"/v1/layers/reorder", map[string]any{"order": []string{"team-finance", "Team Finance"}})
	wantLayerIDRefusal(t, "reorder", status, body)
	status, body = layerIDCall(t, "erin", http.MethodPost, api+"/v1/layers/reingest?id="+q, nil)
	wantLayerIDRefusal(t, "reingest", status, body)
	status, body = layerIDCall(t, "bob", http.MethodPut, api+"/v1/layers/update?id="+url.QueryEscape("Bob's"), map[string]any{"ref": "dev"})
	wantLayerIDRefusal(t, "owner update", status, body)

	// carol is in the layer's group, yet the list read withholds the layer
	// from her, so every write answers as for a missing ID.
	for _, op := range []struct{ method, path string }{
		{http.MethodPut, "/v1/layers/update?id=" + q},
		{http.MethodPost, "/v1/layers/reingest?id=" + q},
		{http.MethodDelete, "/v1/layers?id=" + q},
	} {
		status, body := layerIDCall(t, "carol", op.method, api+op.path, map[string]any{"ref": "dev"})
		if status != http.StatusNotFound || errCode(t, body) != "registry.not_found" {
			t.Errorf("carol %s %s: %d %s, want 404 registry.not_found", op.method, op.path, status, body)
		}
	}

	// A correctly signed delivery that names the layer is refused as one
	// that names no layer, and the same delivery to a valid layer with the
	// same secret is accepted.
	for _, c := range []struct {
		id   string
		want int
	}{{"Team Finance", http.StatusUnauthorized}, {"team-finance", http.StatusOK}} {
		payload := `{"ref":"refs/heads/main"}`
		mac := hmac.New(sha256.New, []byte("s"))
		_, _ = mac.Write([]byte(payload))
		req, _ := http.NewRequest(http.MethodPost, hooks+"/v1/ingest/webhook/"+url.PathEscape(c.id), strings.NewReader(payload))
		req.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != c.want {
			t.Errorf("signed webhook delivery to %q: %d, want %d", c.id, resp.StatusCode, c.want)
		}
	}

	status, body = layerIDCall(t, "erin", http.MethodDelete, api+"/v1/layers?id="+q, nil)
	if status/100 != 2 {
		t.Fatalf("unregister by the stored ID: %d %s", status, body)
	}
	if _, err := st.GetLayerConfig(context.Background(), "t", "Team Finance"); err == nil {
		t.Error("the layer is still live after unregister")
	}
	status, body = layerIDCall(t, "erin", http.MethodPost, api+"/v1/layers/restore?id="+q, nil)
	wantLayerIDRefusal(t, "restore", status, body)
	if strings.Contains(string(body), "unregister") {
		t.Errorf("the restore refusal of an unregistered layer suggests an unregister: %s", body)
	}
	status, body = layerIDCall(t, "bob", http.MethodDelete, api+"/v1/layers?id="+url.QueryEscape("Bob's"), nil)
	if status/100 != 2 {
		t.Errorf("owner unregister: %d %s", status, body)
	}
}
