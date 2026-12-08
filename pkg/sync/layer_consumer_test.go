package sync

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	stdsync "sync"
	"testing"

	"github.com/lennylabs/podium/pkg/attest"
	"github.com/lennylabs/podium/pkg/version"
)

// copiesStub is a 0.8.0 registry stub that holds several copies of an ID.
// The sync manifest lists the serving copy of each ID; a load that names a
// layer reads that layer's copy and answers registry.not_found when the
// layer holds none, as a layer-qualified read does (§4.6). legacy makes
// every load answer as a registry before 0.8.0: the layer parameter and the
// record version header are ignored and a version 2 record is served.
type copiesStub struct {
	// serving maps an ID to the layer of its serving copy.
	serving map[string]string
	// copies maps a layer to the copies it holds, by ID.
	copies map[string]map[string]stubArtifact
	// overrides maps an ID to the overrides member of its manifest entry.
	overrides map[string][]string
	legacy    bool
	// v2IDs answers the load of each listed ID with a version 2 record, as
	// a request whose header a party on the path removed is answered.
	v2IDs map[string]bool
	// v2Loads, when it is greater than zero, answers that many of the first
	// loads with a version 2 record and every later load with version 3, as
	// a party on the path that removes the header from early requests.
	v2Loads int
	// loadServing, when it lists an ID, is the layer a legacy load serves
	// in place of serving, as when the registry's rows changed between the
	// manifest read and the load.
	loadServing map[string]string
	// omitMember leaves the layer member out of a version 2 response, and
	// emptyMember sends it as the empty string.
	omitMember  bool
	emptyMember bool
	// forceLayer, when set, is the layer every version 3 record frames,
	// whatever the request named.
	forceLayer string
	// v4 answers every load that is not legacy with a version 4 record, as
	// a registry whose signing key is ML-DSA-87 does.
	v4 bool

	mu    stdsync.Mutex
	loads []copiesLoad
}

// copiesLoad is one load_artifact request the stub received.
type copiesLoad struct {
	id, layer, recordHeader string
}

func (c *copiesStub) handler(t *testing.T) http.Handler {
	mux := http.NewServeMux()
	var base string
	mux.HandleFunc("/v1/sync/manifest", func(w http.ResponseWriter, r *http.Request) {
		base = "http://" + r.Host
		type entry struct {
			ID        string   `json:"id"`
			Type      string   `json:"type"`
			Version   string   `json:"version"`
			Layer     string   `json:"layer"`
			Overrides []string `json:"overrides,omitempty"`
		}
		var out struct {
			Artifacts []entry `json:"artifacts"`
		}
		// The entries are listed in ID order, so the loads run in a known
		// order.
		ids := make([]string, 0, len(c.serving))
		for id := range c.serving {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		for _, id := range ids {
			out.Artifacts = append(out.Artifacts, entry{ID: id, Type: "agent", Version: "1.0.0", Layer: c.serving[id], Overrides: c.overrides[id]})
		}
		writeJSONTest(w, out)
	})
	mux.HandleFunc("/v1/load_artifact", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		id, layer := q.Get("id"), q.Get("layer")
		c.mu.Lock()
		c.loads = append(c.loads, copiesLoad{id: id, layer: layer, recordHeader: r.Header.Get("X-Podium-Delivery-Record")})
		stripped := len(c.loads) <= c.v2Loads
		c.mu.Unlock()
		header := r.Header
		legacy := c.legacy || c.v2IDs[id] || stripped
		if c.legacy || layer == "" {
			layer = c.serving[id]
			if moved, ok := c.loadServing[id]; ok && c.legacy {
				layer = moved
			}
		}
		if legacy {
			header = http.Header{}
		}
		a, ok := c.copies[layer][id]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			writeJSONTest(w, map[string]string{"code": "registry.not_found", "message": "artifact not found"})
			return
		}
		a.layer = layer
		a.v4 = c.v4 && !legacy
		if !legacy && c.forceLayer != "" {
			a.layer = c.forceLayer
		}
		resp := stubLoadResponse(t, base, id, a, nil, header)
		// The layer member of a version 2 response lies outside the record,
		// so changing it leaves the delivery hash valid.
		switch {
		case legacy && c.omitMember:
			delete(resp, "layer")
		case legacy && c.emptyMember:
			resp["layer"] = ""
		}
		writeJSONTest(w, resp)
	})
	return mux
}

// start serves the stub and returns its URL.
func (c *copiesStub) start(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(c.handler(t))
	t.Cleanup(srv.Close)
	return srv.URL
}

// seen returns the load requests received so far.
func (c *copiesStub) seen() []copiesLoad {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]copiesLoad(nil), c.loads...)
}

// agentCopy is an agent copy whose body names the layer it came from.
func agentCopy(layer string) stubArtifact {
	return stubArtifact{typ: "agent", frontmatter: strings.Replace(agentArtifactSrc, "Glossary body.", "Body of "+layer+".", 1),
		manifestBody: "Body of " + layer + ".\n"}
}

// payInvoiceCopies serves finance/ap/pay-invoice from alice-personal, with a
// copy in team-finance, and finance/close from team-finance alone.
func payInvoiceCopies() *copiesStub {
	return &copiesStub{
		serving: map[string]string{"finance/ap/pay-invoice": "alice-personal", "finance/close": "team-finance"},
		copies: map[string]map[string]stubArtifact{
			"alice-personal": {"finance/ap/pay-invoice": agentCopy("alice-personal")},
			"team-finance":   {"finance/ap/pay-invoice": agentCopy("team-finance"), "finance/close": agentCopy("team-finance")},
		},
		overrides: map[string][]string{"finance/ap/pay-invoice": {"team-finance"}},
	}
}

// layersOf maps each materialized ID of res to its layer.
func layersOf(res *Result) map[string]string {
	out := map[string]string{}
	for _, a := range res.Artifacts {
		out[a.ID] = a.Layer
	}
	return out
}

// Spec: §7.5 — sync loads each manifest entry with the entry's layer as the
// request's layer and asks for a version 3 record, so the record it writes
// is the copy the manifest named; the --dry-run envelope carries the entry's
// overrides.
func TestRun_ServerSourceLoadsByManifestLayer(t *testing.T) {
	t.Parallel()
	stub := payInvoiceCopies()
	res, err := Run(Options{RegistryPath: stub.start(t), Delivery: neverDelivery, Target: t.TempDir(), AdapterID: "none"})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if got := layersOf(res); !reflect.DeepEqual(got, map[string]string{"finance/ap/pay-invoice": "alice-personal", "finance/close": "team-finance"}) {
		t.Errorf("layers = %v", got)
	}
	for _, l := range stub.seen() {
		if l.layer != stub.serving[l.id] || l.recordHeader != version.DeliveryRecordHeaderValue() {
			t.Errorf("load %+v, want the manifest layer and X-Podium-Delivery-Record: %s", l, version.DeliveryRecordHeaderValue())
		}
	}
	for _, a := range res.Artifacts {
		want := stub.overrides[a.ID]
		if !reflect.DeepEqual(a.Overrides, want) {
			t.Errorf("%s overrides = %v, want %v", a.ID, a.Overrides, want)
		}
	}
}

// Spec: §7.5, §4.7.10 (Record version negotiation) — the manifest entry's
// layer is an implicit layer name, so under the default setting sync
// accepts the version 2 record that a registry before 0.8.0 serves, after
// asking for version 3 with the entry's layer, writes it, and records the
// manifest's layer in the lock with no record version floor.
func TestRun_ServerSourceAcceptsVersion2ForManifestLayer(t *testing.T) {
	t.Parallel()
	stub := payInvoiceCopies()
	stub.legacy = true
	target := t.TempDir()
	res, err := Run(Options{RegistryPath: stub.start(t), Delivery: neverDelivery, Target: target, AdapterID: "none"})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(res.Dropped) != 0 {
		t.Fatalf("dropped %v, want every record accepted", res.Dropped)
	}
	if got := layersOf(res); !reflect.DeepEqual(got, map[string]string{"finance/ap/pay-invoice": "alice-personal", "finance/close": "team-finance"}) {
		t.Errorf("layers = %v, want the manifest's layers", got)
	}
	for _, l := range stub.seen() {
		if l.layer != stub.serving[l.id] || l.recordHeader != version.DeliveryRecordHeaderValue() {
			t.Errorf("load %+v, want the manifest layer and X-Podium-Delivery-Record: %s", l, version.DeliveryRecordHeaderValue())
		}
	}
	lock := mustLock(t, target)
	if lock.DeliveryRecord != 0 {
		t.Errorf("lock floor = %d, want none after version 2 records", lock.DeliveryRecord)
	}
	for _, a := range lock.Artifacts {
		if a.Layer != stub.serving[a.ID] {
			t.Errorf("lock entry %s layer %q, want the manifest's %q", a.ID, a.Layer, stub.serving[a.ID])
		}
	}
}

// Spec: §4.7.10 (Layer verification setting), §7.5 — an entry that names no
// layer is requested bare; a version 2 answer is accepted under false and
// refused under true, and a version 3 answer is accepted under true.
// Matrix: §6.10 (materialize.request_mismatch)
func TestRun_ServerSourceLayerVerificationSetting(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name     string
		legacy   bool
		required bool
		refused  bool
	}{
		{"false accepts version 2", true, false, false},
		{"true refuses version 2", true, true, true},
		{"true accepts version 3", false, true, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			stub := &copiesStub{serving: map[string]string{"team/x": ""},
				copies: map[string]map[string]stubArtifact{"": {"team/x": agentCopy("none")}}, legacy: c.legacy}
			required := c.required
			res, err := Run(Options{RegistryPath: stub.start(t), Delivery: neverDelivery, Target: t.TempDir(), AdapterID: "none",
				LayerVerification: func() (bool, error) { return required, nil }})
			if err != nil {
				t.Fatalf("Run: %v", err)
			}
			if got := len(res.Dropped) == 1; got != c.refused {
				t.Fatalf("dropped = %v, want refused %v", res.Dropped, c.refused)
			}
			if c.refused && res.Dropped[0].Details["constraint"] != attest.ConstraintDeliveryRecord {
				t.Errorf("drop %+v, want delivery_record", res.Dropped[0])
			}
			if l := stub.seen(); len(l) != 1 || l[0].layer != "" {
				t.Errorf("loads = %+v, want one bare load", l)
			}
		})
	}
}

// Spec: §4.7.10 (Layer verification setting), §7.5 — an invalid setting is
// a resolution failure before any request, which the CLI exits 2 on.
func TestRun_ServerSourceInvalidLayerVerificationSendsNothing(t *testing.T) {
	t.Parallel()
	stub := payInvoiceCopies()
	url := stub.start(t)
	_, err := Run(Options{RegistryPath: url, Delivery: neverDelivery, Target: t.TempDir(), AdapterID: "none",
		LayerVerification: NewLayerVerificationFunc("", "", func(string) string { return "yes" })})
	var cfg *DeliveryConfigError
	if !errors.As(err, &cfg) || !errors.Is(err, ErrInvalidLayerVerification) {
		t.Fatalf("err = %v, want a DeliveryConfigError for the setting", err)
	}
	if l := stub.seen(); len(l) != 0 {
		t.Errorf("loads = %v, want none", l)
	}
}

// Spec: §7.5.1 (Layer-qualified includes) — a qualified include selects the
// named layer's copy in place of the serving copy and loads it by naming
// the layer; a qualified include of a layer that holds no copy selects
// nothing; an unqualified include still selects the serving copy.
func TestRun_QualifiedIncludes(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name    string
		include []string
		want    map[string]string
	}{
		{"qualified copy", []string{"finance/**@layer:team-finance"},
			map[string]string{"finance/ap/pay-invoice": "team-finance", "finance/close": "team-finance"}},
		{"layer without the copy selects nothing", []string{"finance/ap/**@layer:org-defaults"}, map[string]string{}},
		{"bare include keeps the serving copy", []string{"finance/ap/**@layer:org-defaults", "finance/ap/**"},
			map[string]string{"finance/ap/pay-invoice": "alice-personal"}},
		{"encoded layer", []string{"finance/close@layer:team%2Dfinance"}, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			stub := payInvoiceCopies()
			res, err := Run(Options{RegistryPath: stub.start(t), Delivery: neverDelivery, Target: t.TempDir(), AdapterID: "none",
				Scope: ScopeFilter{Include: c.include}})
			if c.want == nil {
				var se *ScopeError
				if !errors.As(err, &se) || !strings.Contains(err.Error(), "config.invalid") {
					t.Fatalf("err = %v, want a config.invalid ScopeError", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("Run: %v", err)
			}
			if got := layersOf(res); !reflect.DeepEqual(got, c.want) {
				t.Errorf("layers = %v, want %v", got, c.want)
			}
		})
	}
}

// Spec: §7.5.1 (Layer-qualified includes) — two qualified includes that
// select two layers for one ID refuse the run, naming the ID, and an
// exclude pattern with a qualifier is config.invalid.
func TestRun_QualifiedScopeRefusals(t *testing.T) {
	t.Parallel()
	stub := payInvoiceCopies()
	url := stub.start(t)
	_, err := Run(Options{RegistryPath: url, Delivery: neverDelivery, Target: t.TempDir(), AdapterID: "none",
		Scope: ScopeFilter{Include: []string{"finance/**@layer:team-finance", "finance/ap/*@layer:alice-personal"}}})
	var se *ScopeError
	if !errors.As(err, &se) || !strings.Contains(err.Error(), "finance/ap/pay-invoice") {
		t.Fatalf("err = %v, want a ScopeError naming the ID", err)
	}
	before := len(stub.seen())
	_, err = Run(Options{RegistryPath: url, Delivery: neverDelivery, Target: t.TempDir(), AdapterID: "none",
		Scope: ScopeFilter{Exclude: []string{"finance/close@layer:team-finance"}}})
	if !errors.As(err, &se) || !strings.Contains(err.Error(), "config.invalid") {
		t.Fatalf("err = %v, want a config.invalid ScopeError", err)
	}
	if len(stub.seen()) != before {
		t.Error("a refused exclude sent a request")
	}
	if _, _, err := SplitIncludePattern("finance/**@1.0.0"); err == nil {
		t.Error("an include with a pin was accepted")
	}
	if _, _, err := SplitIncludePattern("@layer:team-finance"); err == nil {
		t.Error("an include with no glob was accepted")
	}
}

// Spec: §7.5 — when the layer of an ID differs from the layer the target's
// previous lock records, the run reports the change and continues.
func TestRun_LayerChangeLine(t *testing.T) {
	t.Parallel()
	stub := payInvoiceCopies()
	url := stub.start(t)
	target := t.TempDir()
	if _, err := Run(Options{RegistryPath: url, Delivery: neverDelivery, Target: target, AdapterID: "none",
		Scope: ScopeFilter{Include: []string{"finance/ap/**@layer:team-finance"}}}); err != nil {
		t.Fatalf("first run: %v", err)
	}
	res, err := Run(Options{RegistryPath: url, Delivery: neverDelivery, Target: target, AdapterID: "none"})
	if err != nil {
		t.Fatalf("second run: %v", err)
	}
	want := []LayerChange{{ID: "finance/ap/pay-invoice", Layer: "alice-personal", Previous: "team-finance"}}
	if !reflect.DeepEqual(res.LayerChanges, want) {
		t.Fatalf("changes = %+v, want %+v", res.LayerChanges, want)
	}
	if layerChanges(res.Artifacts, nil) != nil {
		t.Error("a run with no previous lock reported a change")
	}
}

// Spec: §7.5.5, §7.5.3, §7.5.6 — --add <id>@layer:<layer-ref> records the
// layer on the toggles.add entry and writes that layer's copy; --remove
// takes a bare ID; save-as writes the toggle as a qualified include.
func TestOverride_QualifiedAdd(t *testing.T) {
	t.Parallel()
	stub := payInvoiceCopies()
	url := stub.start(t)
	target := t.TempDir()
	if _, err := Run(Options{RegistryPath: url, Delivery: neverDelivery, Target: target, AdapterID: "none",
		Scope: ScopeFilter{Include: []string{"finance/close"}}}); err != nil {
		t.Fatalf("Run: %v", err)
	}
	res, err := Override(OverrideOptions{Target: target, Add: []string{"finance/ap/pay-invoice@layer:team-finance"},
		RegistryPath: url, AdapterID: "none", Delivery: neverDelivery})
	if err != nil {
		t.Fatalf("Override: %v", err)
	}
	if got := res.Lock.Toggles.Add; len(got) != 1 || got[0].ID != "finance/ap/pay-invoice" || got[0].Layer != "team-finance" {
		t.Fatalf("toggles.add = %+v", got)
	}
	if got := layersOf(res.Materialized); got["finance/ap/pay-invoice"] != "team-finance" {
		t.Errorf("materialized layers = %v, want the team-finance copy", got)
	}
	again, err := Override(OverrideOptions{Target: target, Add: []string{"finance/ap/pay-invoice@layer:team-finance"}, DryRun: true})
	if err != nil || len(again.Warnings) != 1 || again.Changed {
		t.Errorf("repeated add = %+v, %v; want a no-op warning", again, err)
	}
	for _, bad := range [][]string{{"x@layer:a%2d"}, {"x@1.0.0"}} {
		if _, err := Override(OverrideOptions{Target: target, Add: bad, DryRun: true}); !errors.Is(err, ErrInvalidArtifactID) {
			t.Errorf("--add %v err = %v, want ErrInvalidArtifactID", bad, err)
		}
	}
	if _, err := Override(OverrideOptions{Target: target, Remove: []string{"finance/ap/pay-invoice@layer:team-finance"}, DryRun: true}); !errors.Is(err, ErrInvalidArtifactID) {
		t.Errorf("qualified --remove err = %v, want ErrInvalidArtifactID", err)
	}
	saved, err := SaveAs(SaveAsOptions{Target: target, Profile: "p", DryRun: true})
	if err != nil {
		t.Fatalf("SaveAs: %v", err)
	}
	if want := "finance/ap/pay-invoice@layer:team-finance"; !strings.Contains(strings.Join(saved.Profile.Include, " "), want) {
		t.Errorf("profile include = %v, want %q", saved.Profile.Include, want)
	}
	raw, err := os.ReadFile(LockFilePath(target))
	if err != nil || !strings.Contains(string(raw), "layer: team-finance") {
		t.Errorf("lock = %s (%v), want the toggle's layer", raw, err)
	}
}

// Spec: §7.5.5 — a toggle that names a layer holding no copy of the ID adds
// nothing.
func TestSelectRecords_ToggleLayerWithoutCopy(t *testing.T) {
	t.Parallel()
	all := []materialRecord{{ID: "a", LayerID: "org"}}
	got := selectRecords(ScopeFilter{Include: []string{"zzz"}}, all, LockToggles{Add: []LockToggle{{ID: "a", Layer: "team"}}})
	if len(got) != 0 {
		t.Errorf("selected %v, want nothing", got)
	}
	got = selectRecords(ScopeFilter{Include: []string{"zzz"}}, all, LockToggles{Add: []LockToggle{{ID: "a", Layer: "org"}}})
	if len(got) != 1 {
		t.Errorf("selected %v, want the org copy", got)
	}
}

// Spec: §7.8, §4.7.10 (Layer verification setting) — a render loads
// through the load path of podium sync and applies the setting the process
// resolves.
// Matrix: §6.10 (materialize.request_mismatch)
func TestRender_AppliesLayerVerification(t *testing.T) {
	t.Parallel()
	stub := &copiesStub{serving: map[string]string{"team/x": ""},
		copies: map[string]map[string]stubArtifact{"": {"team/x": agentCopy("none")}}, legacy: true}
	_, err := Render(t.Context(), RenderOptions{OutputID: "acme", Registry: stub.start(t), Workdir: t.TempDir(),
		Harnesses: []string{"claude-code"}, Delivery: neverDelivery,
		LayerVerification: func() (bool, error) { return true, nil }})
	if err == nil || !strings.Contains(err.Error(), "delivery_record") {
		t.Fatalf("Render err = %v, want the delivery_record refusal", err)
	}
}

// writeLayerConfig writes a sync.yaml whose defaults block holds value under
// require_layer_verification, as raw YAML.
func writeLayerConfig(t *testing.T, dir, value string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(dir, ".podium"), 0o755); err != nil {
		t.Fatal(err)
	}
	body := "defaults:\n  require_layer_verification: " + value + "\n"
	if err := os.WriteFile(filepath.Join(dir, ".podium", "sync.yaml"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// Spec: §4.7.10 (Layer verification setting), §7.5.2 — the setting resolves
// from the variable, then defaults.require_layer_verification across the
// file scopes, then false. The values are true and false; an empty value
// counts as unset; any other value fails resolution and names its source.
func TestResolveLayerVerification(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, env, file string
		want            bool
		bad             string
	}{
		{name: "default", want: false},
		{name: "env true", env: "true", want: true},
		{name: "env false beats file", env: "false", file: "true", want: false},
		{name: "file bool", file: "true", want: true},
		{name: "file title case bool", file: "True", want: true},
		{name: "file quoted string", file: `"true"`, want: true},
		{name: "file null is unset", file: "null", want: false},
		{name: "file empty string is unset", file: `""`, want: false},
		{name: "env empty is unset", env: "", file: "true", want: true},
		{name: "env invalid", env: "TRUE", bad: "PODIUM_REQUIRE_LAYER_VERIFICATION"},
		{name: "file yes", file: "yes", bad: "defaults.require_layer_verification"},
		{name: "file number", file: "1", bad: "defaults.require_layer_verification"},
		{name: "file sequence", file: "[true]", bad: "sequence"},
		{name: "file mapping", file: "{a: 1}", bad: "mapping"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			ws := t.TempDir()
			if c.file != "" {
				writeLayerConfig(t, ws, c.file)
			}
			got, err := ResolveLayerVerification(c.env, ws, "")
			if c.bad != "" {
				if !errors.Is(err, ErrInvalidLayerVerification) || !strings.Contains(err.Error(), c.bad) {
					t.Fatalf("err = %v, want an invalid-setting error naming %q", err, c.bad)
				}
				return
			}
			if err != nil || got != c.want {
				t.Fatalf("= %v, %v; want %v", got, err, c.want)
			}
		})
	}
}

// Spec: §7.5.2 — the workspace's sync.local.yaml beats its sync.yaml, which
// beats the home file, and a file that does not decode contributes nothing.
func TestLayerVerificationSetting_Scopes(t *testing.T) {
	t.Parallel()
	ws, home := t.TempDir(), t.TempDir()
	writeLayerConfig(t, home, "true")
	if got, _ := ResolveLayerVerification("", ws, home); !got {
		t.Error("home true did not apply")
	}
	writeLayerConfig(t, ws, "false")
	if got, _ := ResolveLayerVerification("", ws, home); got {
		t.Error("workspace false did not beat home true")
	}
	local := filepath.Join(ws, ".podium", "sync.local.yaml")
	if err := os.WriteFile(local, []byte("defaults:\n  require_layer_verification: true\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, _, path, err := LayerVerificationSetting(ws, home)
	if err != nil || path != local {
		t.Errorf("deciding file = %q, %v; want %q", path, err, local)
	}
	if err := os.WriteFile(local, []byte("defaults: [\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got, _ := ResolveLayerVerification("", ws, home); got {
		t.Error("a local file that does not decode did not fall through to the workspace false")
	}
	if err := CheckKnownKeys([]byte("defaults:\n  require_layer_verification: true\n")); err != nil {
		t.Errorf("CheckKnownKeys refused the key: %v", err)
	}
}

// Spec: §4.7.10 (Layer verification setting) — the resolver reads once per
// invocation, wraps a failure for the CLI's exit status 2, and reads a nil
// function as the default.
func TestNewLayerVerificationFunc(t *testing.T) {
	t.Parallel()
	calls := 0
	f := NewLayerVerificationFunc("", "", func(k string) string {
		calls++
		if k != RequireLayerVerificationEnv {
			t.Errorf("read %q", k)
		}
		return "true"
	})
	for range 2 {
		if got, err := f(); !got || err != nil {
			t.Fatalf("f() = %v, %v", got, err)
		}
	}
	if calls != 1 {
		t.Errorf("getenv calls = %d, want 1", calls)
	}
	if got, err := layerVerification(nil); got || err != nil {
		t.Errorf("nil = %v, %v; want false", got, err)
	}
	if _, set, err := ParseLayerVerification("", "x"); set || err != nil {
		t.Errorf("empty = %v, %v; want unset", set, err)
	}
}

// Spec: §7.5 — the dry-run envelope's overrides survive JSON encoding of the
// result, and an entry with none omits them.
func TestArtifactResultOverridesEncode(t *testing.T) {
	t.Parallel()
	b, _ := json.Marshal(ArtifactResult{ID: "a", Overrides: []string{"team-finance"}})
	if !strings.Contains(string(b), "team-finance") {
		t.Errorf("encoded %s", b)
	}
}

// Spec: §7.5.1, §7.5.5 — a qualified load, by include or by toggle, that
// fails with anything other than registry.not_found fails the run, naming
// the qualified reference.
func TestRun_QualifiedLoadFailure(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/sync/manifest", func(w http.ResponseWriter, _ *http.Request) {
		writeJSONTest(w, map[string]any{"artifacts": []map[string]string{{"id": "team/x", "type": "agent", "version": "1.0.0", "layer": "org"}}})
	})
	mux.HandleFunc("/v1/load_artifact", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		writeJSONTest(w, map[string]string{"code": "auth.forbidden", "message": "no"})
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	for _, opts := range []Options{
		{Scope: ScopeFilter{Include: []string{"team/**@layer:team"}}},
		{PreserveToggles: true},
	} {
		target := t.TempDir()
		if opts.PreserveToggles {
			if err := WriteLock(target, &LockFile{Version: LockVersion, Toggles: LockToggles{Add: []LockToggle{{ID: "team/x", Layer: "team"}}}}); err != nil {
				t.Fatal(err)
			}
		}
		opts.RegistryPath, opts.Delivery, opts.Target, opts.AdapterID = srv.URL, neverDelivery, target, "none"
		_, err := Run(opts)
		if err == nil || !strings.Contains(err.Error(), "team/x@layer:team") || !strings.Contains(err.Error(), "auth.forbidden") {
			t.Errorf("err = %v, want the qualified load's failure", err)
		}
	}
}

// renderedPath returns the path of the one rendered file whose name holds
// part, failing when none or several match.
func renderedPath(t *testing.T, res *RenderResult, part string) string {
	t.Helper()
	var found []string
	for _, f := range res.Files {
		if strings.Contains(f, part) {
			found = append(found, f)
		}
	}
	if len(found) != 1 {
		t.Fatalf("rendered files %v hold %d matching %q, want 1", res.Files, len(found), part)
	}
	return found[0]
}

// Spec: §7.8, §7.5.1 (Layer-qualified includes) — a plugin include with a
// layer qualifier renders that layer's copy, which the render loads by
// naming the layer, in place of the serving copy.
func TestRender_QualifiedPluginInclude(t *testing.T) {
	t.Parallel()
	stub := payInvoiceCopies()
	workdir := t.TempDir()
	res, err := Render(t.Context(), RenderOptions{OutputID: "acme", Registry: stub.start(t), Workdir: workdir,
		Harnesses: []string{"claude-code"}, Delivery: neverDelivery,
		Plugins: []PluginFilter{{Name: "p", Include: []string{"finance/ap/pay-invoice@layer:team-finance"}}}})
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	body, err := os.ReadFile(filepath.Join(workdir, renderedPath(t, res, "pay-invoice")))
	if err != nil || !strings.Contains(string(body), "Body of team-finance") {
		t.Errorf("rendered %q (%v), want the team-finance copy", body, err)
	}
	named := false
	for _, l := range stub.seen() {
		named = named || (l.id == "finance/ap/pay-invoice" && l.layer == "team-finance")
	}
	if !named {
		t.Errorf("loads = %+v, want a load that names team-finance", stub.seen())
	}
	for _, f := range res.Files {
		if strings.Contains(f, "close") {
			t.Errorf("rendered %s, which no plugin selects", f)
		}
	}
}

// Spec: §7.8 (Plugin composition), §7.5.1 (Layer-qualified includes) — each
// plugin's includes resolve independently: a plugin with an unqualified
// include renders the serving copy of an ID that another plugin's qualified
// include names in another layer, whichever plugin is declared first, and the
// plugin that the ID is assigned to renders the copy its own includes select.
func TestRender_PluginIncludesResolveIndependently(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name    string
		plugins []PluginFilter
		want    string
	}{
		{"unqualified plugin first", []PluginFilter{
			{Name: "wide", Include: []string{"finance/**"}},
			{Name: "pinned", Include: []string{"finance/ap/pay-invoice@layer:team-finance"}},
		}, "Body of alice-personal"},
		{"qualified plugin first", []PluginFilter{
			{Name: "pinned", Include: []string{"finance/ap/pay-invoice@layer:team-finance"}},
			{Name: "wide", Include: []string{"finance/**"}},
		}, "Body of team-finance"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			stub := payInvoiceCopies()
			workdir := t.TempDir()
			res, err := Render(t.Context(), RenderOptions{OutputID: "acme", Registry: stub.start(t), Workdir: workdir,
				Harnesses: []string{"claude-code"}, Delivery: neverDelivery, Plugins: c.plugins})
			if err != nil {
				t.Fatalf("Render: %v", err)
			}
			path := renderedPath(t, res, "pay-invoice")
			if !strings.Contains(path, "/"+c.plugins[0].Name+"/") {
				t.Errorf("pay-invoice rendered at %s, want under the first plugin %s", path, c.plugins[0].Name)
			}
			body, err := os.ReadFile(filepath.Join(workdir, path))
			if err != nil || !strings.Contains(string(body), c.want) {
				t.Errorf("rendered %q (%v), want %q", body, err, c.want)
			}
			// finance/close is selected by the wide plugin alone, from its
			// serving copy.
			renderedPath(t, res, "close")
		})
	}
}

// Spec: §7.8, §7.5 (Record version floor) — a render is one
// materialization, so a version 2 record of its serving view is refused when
// a plugin's own view received version 3, although each view alone is
// uniform.
// Matrix: §6.10 (materialize.request_mismatch)
func TestRender_RecordVersionsAcrossPluginViews(t *testing.T) {
	t.Parallel()
	stub := payInvoiceCopies()
	stub.v2Loads = 2 // the serving view's two loads lose the header
	_, err := Render(t.Context(), RenderOptions{OutputID: "acme", Registry: stub.start(t), Workdir: t.TempDir(),
		Harnesses: []string{"claude-code"}, Delivery: neverDelivery,
		Plugins: []PluginFilter{{Name: "pinned", Include: []string{"finance/ap/pay-invoice@layer:team-finance"}}}})
	if err == nil || !strings.Contains(err.Error(), "served version 3 to other requests of this materialization") {
		t.Fatalf("err = %v, want the in-materialization refusal across the plugin views", err)
	}
}

// Spec: §7.8 (Plugin composition) — a plugin selects from its own view, so a
// plugin whose view does not hold an ID, as when the registry's view changed
// between two loads of the render, is passed over for that ID and the next
// plugin that selects it takes it.
func TestAssignPlugins_PluginViewWithoutTheID(t *testing.T) {
	t.Parallel()
	rec := materialRecord{ID: "finance/pay", LayerID: "team"}
	plugins := []PluginFilter{{Name: "first"}, {Name: "second"}}
	got := assignPlugins([]materialRecord{rec}, [][]materialRecord{nil, {rec}}, plugins)
	if len(got) != 1 || got[0].plugin.Name != "second" || got[0].source.ID != "finance/pay" {
		t.Fatalf("assignments = %+v, want finance/pay under second", got)
	}
}

// Spec: §7.8 (Plugin composition), §7.5.1 (Layer-qualified includes) — a
// plugin exclude with a qualifier is config.invalid before any request, two
// qualified includes of one plugin that select two layers for one ID refuse
// the render, and qualified includes of two plugins do not.
func TestRender_QualifiedPluginRefusals(t *testing.T) {
	t.Parallel()
	stub := payInvoiceCopies()
	url := stub.start(t)
	_, err := Render(t.Context(), RenderOptions{OutputID: "acme", Registry: url, Workdir: t.TempDir(),
		Harnesses: []string{"claude-code"}, Delivery: neverDelivery,
		Plugins: []PluginFilter{{Name: "p", Include: []string{"finance/**"}, Exclude: []string{"finance/close@layer:team-finance"}}}})
	var se *ScopeError
	if !errors.As(err, &se) || !strings.Contains(err.Error(), "config.invalid") {
		t.Fatalf("qualified exclude err = %v, want a config.invalid ScopeError", err)
	}
	if n := len(stub.seen()); n != 0 {
		t.Errorf("a refused plugin filter sent %d loads", n)
	}
	_, err = Render(t.Context(), RenderOptions{OutputID: "acme", Registry: url, Workdir: t.TempDir(),
		Harnesses: []string{"claude-code"}, Delivery: neverDelivery,
		Plugins: []PluginFilter{
			{Name: "a", Include: []string{"finance/**@layer:team-finance", "finance/ap/*@layer:alice-personal"}},
		}})
	if !errors.As(err, &se) || !strings.Contains(err.Error(), "finance/ap/pay-invoice") || !strings.Contains(err.Error(), `plugin "a"`) {
		t.Fatalf("two layers for one ID in one plugin err = %v, want a ScopeError naming the plugin and the ID", err)
	}
	if _, err = Render(t.Context(), RenderOptions{OutputID: "acme", Registry: url, Workdir: t.TempDir(),
		Harnesses: []string{"claude-code"}, Delivery: neverDelivery,
		Plugins: []PluginFilter{
			{Name: "a", Include: []string{"finance/**@layer:team-finance"}},
			{Name: "b", Include: []string{"finance/ap/*@layer:alice-personal"}},
		}}); err != nil {
		t.Fatalf("two layers for one ID in two plugins err = %v, want the render to pass", err)
	}
	out := ResolvedOutput{ID: "acme", Harnesses: []string{"claude-code"},
		Plugins: []PluginFilter{{Name: "p", Include: []string{"finance/**"}, Exclude: []string{"finance/close@layer:team-finance"}}}}
	if err := ValidateOutput(out); !errors.Is(err, ErrConfigInvalid) || !strings.Contains(err.Error(), "layer qualifier") {
		t.Errorf("ValidateOutput = %v, want config.invalid naming the qualifier", err)
	}
	out.Plugins = []PluginFilter{{Name: "p", Include: []string{"finance/**@layer:team%2dfinance"}}}
	if err := ValidateOutput(out); !errors.Is(err, ErrConfigInvalid) {
		t.Errorf("ValidateOutput of a malformed qualifier = %v, want config.invalid", err)
	}
}
