package integration

import (
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lennylabs/podium/pkg/store"
)

// lrWorld selects the copies of lwID that layers above org-defaults hold:
// team, team-finance's copy, which carol cannot see and which ranks above
// org-defaults for every caller who sees both; and bob, bob-personal's copy,
// which only bob sees.
type lrWorld struct {
	team, bob bool
}

// newLREnv stores the §4.6 example layers over a SQLite store and serves them.
// org-defaults holds lwID and tools/x, and each copy of lwID records an edge
// to tools/x. Every copy holds its own version, so the store's transitional
// index admits it: such copies exist today through restores and concurrent
// first ingests.
func newLREnv(t *testing.T, w lrWorld) *lwEnv {
	t.Helper()
	ctx := context.Background()
	st, err := store.OpenSQLite(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatalf("OpenSQLite: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.CreateTenant(ctx, store.Tenant{ID: lwTenant, Name: lwTenant}); err != nil {
		t.Fatalf("CreateTenant: %v", err)
	}
	if err := st.GrantAdmin(ctx, store.AdminGrant{UserID: "erin", OrgID: lwTenant}); err != nil {
		t.Fatalf("GrantAdmin: %v", err)
	}
	base, _ := time.Parse(time.RFC3339, lwRev1)
	rlvLayer(t, st, store.LayerConfig{TenantID: lwTenant, ID: "org-defaults", Order: 1, Organization: true})
	rlvLayer(t, st, store.LayerConfig{TenantID: lwTenant, ID: "team-finance", Order: 2, Groups: []string{lwFinance}})
	rlvLayer(t, st, store.LayerConfig{TenantID: lwTenant, ID: "alice-personal", Order: 1, UserDefined: true, Owner: "alice", Users: []string{"alice"}})
	rlvLayer(t, st, store.LayerConfig{TenantID: lwTenant, ID: "bob-personal", Order: 1, UserDefined: true, Owner: "bob", Users: []string{"bob"}})
	edge := func(layerID string) {
		if err := st.PutDependency(ctx, lwTenant, store.DependencyEdge{From: lwID, To: "tools/x", Kind: "delegates_to", Layer: layerID}, ""); err != nil {
			t.Fatalf("PutDependency: %v", err)
		}
	}
	rlvManifest(t, st, lwRow(lwID, "org-defaults", "1.0.0", "org\n", base))
	rlvManifest(t, st, lwRow("tools/x", "org-defaults", "1.0.0", "tool\n", base))
	rlvManifest(t, st, lwRow("alice/notes", "alice-personal", "0.1.0", "notes\n", base))
	edge("org-defaults")
	if w.team {
		rlvManifest(t, st, lwRow(lwID, "team-finance", "1.2.0", "team\n", base.Add(time.Hour)))
		edge("team-finance")
	}
	if w.bob {
		rlvManifest(t, st, lwRow(lwID, "bob-personal", "1.4.0", "bob\n", base.Add(2*time.Hour)))
		edge("bob-personal")
	}
	return serveLW(t, st)
}

// lrAnswers returns what user observes from every read whose answer the
// resolution of lwID reaches, and the audit events those reads record. A
// revalidation sends back the entity tag the first load returned.
func (e *lwEnv) lrAnswers(t *testing.T, user string) string {
	t.Helper()
	e.takeEvents(t)
	batch, _ := json.Marshal(map[string]any{"ids": []string{lwID}, "delivery_record": 3})
	bare := lwLoadPath(lwQuery())
	first := e.do(t, http.MethodGet, bare, user, nil, nil)
	responses := []lwResponse{
		first,
		e.do(t, http.MethodHead, bare, user, nil, nil),
		e.do(t, http.MethodGet, bare, user, map[string]string{"If-None-Match": first.header.Get("ETag")}, nil),
		e.do(t, http.MethodGet, bare, user, map[string]string{lwRecordHeader: "3"}, nil),
		e.do(t, http.MethodGet, lwLoadPath(lwQuery("session_id", "s-1")), user, nil, nil),
		e.do(t, http.MethodGet, lwLoadPath(lwQuery("version", "1.2.0")), user, nil, nil),
		e.do(t, http.MethodGet, lwLoadPath(lwQuery("version", "1.4.0")), user, nil, nil),
		e.do(t, http.MethodPost, "/v1/artifacts:batchLoad", user, nil, batch),
		e.do(t, http.MethodGet, "/v1/sync/manifest", user, nil, nil),
		e.do(t, http.MethodGet, "/v1/search_artifacts?query=invoice", user, nil, nil),
		e.do(t, http.MethodGet, "/v1/search_artifacts?query=", user, nil, nil),
		e.do(t, http.MethodGet, "/v1/load_domain?path=finance/ap", user, nil, nil),
		e.do(t, http.MethodGet, "/v1/catalog?scope=finance", user, nil, nil),
		e.do(t, http.MethodGet, "/v1/dependents?id=tools/x", user, nil, nil),
		e.do(t, http.MethodGet, "/v1/scope/preview", user, nil, nil),
		e.do(t, http.MethodGet, "/v1/quota", user, nil, nil),
		e.do(t, http.MethodGet, "/v1/attestation_coverage", user, nil, nil),
		e.do(t, http.MethodGet, "/v1/usage", user, nil, nil),
	}
	// Spec: §7.3.6 (Domain listing) — both sets list the serving copy. Each
	// read answers 200 with the listing, or the domain.not_found envelope for
	// a user who sees no domain at the path, so the comparison pins the
	// endpoint rather than two identical answers of a route that is missing.
	for _, path := range []string{
		"/v1/domain_artifacts?path=finance/ap",
		"/v1/domain_artifacts?path=finance&include_subdomains=true&sort=version&order=desc",
	} {
		r := e.do(t, http.MethodGet, path, user, nil, nil)
		listed := r.status == http.StatusOK && strings.Contains(string(r.body), `"subtree_count"`)
		unknown := r.status == http.StatusNotFound && strings.Contains(string(r.body), `"domain.not_found"`)
		if !listed && !unknown {
			t.Fatalf("%s as %s = %d %s, want 200 with the listing or 404 domain.not_found", path, user, r.status, r.body)
		}
		responses = append(responses, r)
	}
	var b strings.Builder
	for _, r := range responses {
		b.WriteString(r.comparable() + "\n---\n")
	}
	b.Write(e.takeEvents(t))
	return b.String()
}

// Spec: §4.6 (What a caller learns about other layers, Same-ID copies),
// §4.7.8, §4.7.3 (Visibility), §7.2 — oracle pairs for resolution: two worlds
// that differ only in whether layers a caller cannot see hold copies of an
// ID the caller loads, copies that would rank above the caller's serving
// layer, give the caller byte-identical answers from every read that resolves
// the ID, status and headers included, and byte-identical audit events.
// carol does not see team-finance, which ranks above org-defaults, or
// bob-personal; alice sees team-finance but not bob's personal layer. bob,
// who sees every copy, is the control: his own copy serves him, ahead of the
// admin copies, with both admin layers in overrides.
func TestLayerResolution_HiddenCopiesChangeNoAnswer(t *testing.T) {
	t.Parallel()
	control := lwDecode(t, newLREnv(t, lrWorld{team: true, bob: true}).do(t, http.MethodGet, lwLoadPath(lwQuery()), "bob", nil, nil))
	if control.Layer != "bob-personal" || strings.Join(control.Overrides, ",") != "team-finance,org-defaults" {
		t.Fatalf("bob is served %s from %s overriding %v, want bob-personal overriding team-finance and org-defaults",
			control.Version, control.Layer, control.Overrides)
	}
	for _, c := range []struct {
		user        string
		with        lrWorld
		wantVersion string
	}{
		{"carol", lrWorld{team: true, bob: true}, "1.0.0"},
		{"alice", lrWorld{bob: true}, "1.0.0"},
		{"dave", lrWorld{team: true, bob: true}, ""},
	} {
		without := newLREnv(t, lrWorld{}).lrAnswers(t, c.user)
		with := newLREnv(t, c.with).lrAnswers(t, c.user)
		if without != with {
			t.Errorf("hidden copies changed %s's answers:\n--- without\n%s\n--- with\n%s", c.user, without, with)
		}
		if c.wantVersion != "" && !strings.Contains(strings.Join(strings.Fields(without), ""), `"version":"`+c.wantVersion+`"`) {
			t.Errorf("%s is not served %s:\n%s", c.user, c.wantVersion, without)
		}
	}
}

// Spec: §7.2 (Other response members, Response caching), §7.6.2 (Delivery
// record), §7.5, §4.6 (Same-ID copies) — the load response, its HEAD, a batch
// entry, and the sync manifest name the overridden layers the caller sees in
// overrides, highest first; the entity tag covers overrides, so a lower layer
// that gains the ID answers a revalidation in full; and a load that names a
// layer carries no overrides.
func TestLayerResolution_OverridesOnTheWire(t *testing.T) {
	t.Parallel()
	e := newLREnv(t, lrWorld{team: true, bob: true})
	bare := lwLoadPath(lwQuery())
	get := e.do(t, http.MethodGet, bare, "bob", nil, nil)
	body := lwDecode(t, get)
	if body.Layer != "bob-personal" || body.Version != "1.4.0" || strings.Join(body.Overrides, ",") != "team-finance,org-defaults" {
		t.Fatalf("bob's bare load = %s from %s overriding %v, want 1.4.0 from bob-personal overriding team-finance and org-defaults",
			body.Version, body.Layer, body.Overrides)
	}
	if !strings.Contains(strings.Join(strings.Fields(string(get.body)), ""), `"overrides":["team-finance","org-defaults"]`) {
		t.Errorf("bob's load body does not carry the overrides array: %s", get.body)
	}
	head := e.do(t, http.MethodHead, bare, "bob", nil, nil)
	if head.header.Get("ETag") != get.header.Get("ETag") {
		t.Errorf("HEAD tag %s, GET tag %s", head.header.Get("ETag"), get.header.Get("ETag"))
	}
	qualified := e.do(t, http.MethodGet, lwLoadPath(lwQuery("layer", "bob-personal")), "bob", nil, nil)
	if strings.Contains(string(qualified.body), `"overrides"`) || qualified.header.Get("ETag") == get.header.Get("ETag") {
		t.Errorf("a load that names the layer = %s with tag %s, want no overrides and a tag other than %s",
			qualified.body, qualified.header.Get("ETag"), get.header.Get("ETag"))
	}
	carol := e.do(t, http.MethodGet, bare, "carol", nil, nil)
	if strings.Contains(string(carol.body), `"overrides"`) {
		t.Errorf("carol, who sees one copy, is served overrides: %s", carol.body)
	}

	batch, _ := json.Marshal(map[string]any{"ids": []string{lwID}})
	var entries []struct {
		Layer     string   `json:"layer"`
		Overrides []string `json:"overrides"`
	}
	if err := json.Unmarshal(e.do(t, http.MethodPost, "/v1/artifacts:batchLoad", "bob", nil, batch).body, &entries); err != nil ||
		len(entries) != 1 || entries[0].Layer != "bob-personal" || strings.Join(entries[0].Overrides, ",") != "team-finance,org-defaults" {
		t.Errorf("bob's batch entry = %+v (%v), want bob-personal overriding team-finance and org-defaults", entries, err)
	}
	pinned, _ := json.Marshal(map[string]any{"ids": []string{lwID}, "layer_pins": map[string]string{lwID: "team-finance"}})
	if b := e.do(t, http.MethodPost, "/v1/artifacts:batchLoad", "bob", nil, pinned).body; strings.Contains(string(b), `"overrides"`) {
		t.Errorf("a batch entry that layer_pins names carries overrides: %s", b)
	}
	var manifest struct {
		Artifacts []struct {
			ID        string   `json:"id"`
			Layer     string   `json:"layer"`
			Overrides []string `json:"overrides"`
		} `json:"artifacts"`
	}
	if err := json.Unmarshal(e.do(t, http.MethodGet, "/v1/sync/manifest", "bob", nil, nil).body, &manifest); err != nil {
		t.Fatalf("decode sync manifest: %v", err)
	}
	for _, a := range manifest.Artifacts {
		want := ""
		if a.ID == lwID {
			want = "team-finance,org-defaults"
		}
		if strings.Join(a.Overrides, ",") != want {
			t.Errorf("sync manifest entry %s from %s overrides %v, want %q", a.ID, a.Layer, a.Overrides, want)
		}
	}

	// A lower layer that gains the ID changes overrides, so bob's cached tag
	// no longer matches.
	tag := get.header.Get("ETag")
	if r := e.do(t, http.MethodGet, bare, "bob", map[string]string{"If-None-Match": tag}, nil); r.status != http.StatusNotModified {
		t.Fatalf("bob's revalidation before the change = %d, want 304", r.status)
	}
	if err := e.st.DeleteLayerConfig(context.Background(), lwTenant, "org-defaults"); err != nil {
		t.Fatalf("DeleteLayerConfig: %v", err)
	}
	r := e.do(t, http.MethodGet, bare, "bob", map[string]string{"If-None-Match": tag}, nil)
	if after := lwDecode(t, r); r.status != http.StatusOK || strings.Join(after.Overrides, ",") != "team-finance" {
		t.Errorf("bob's revalidation after org-defaults left = %d overriding %v, want 200 overriding team-finance", r.status, after.Overrides)
	}
}
