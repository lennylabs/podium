package e2e

// End-to-end coverage of the §13.10 surfaces the served bundle drives. The
// UI is a client of the HTTP API and reads the catalog and the layer list
// through the same endpoints an SDK would, so the endpoints its own client
// code calls have to be endpoints the running binary serves. Only the served
// bundle carries what the client calls, and only the running binary answers
// it, so this is the level where the two are compared.

import (
	"encoding/json"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"
)

// bundleAPIPathPattern matches a registry path the built bundle references.
// The bundler emits every path as a string literal, so a path the client
// calls appears verbatim in the served asset.
var bundleAPIPathPattern = regexp.MustCompile(`"(/v1/[a-z0-9_/-]*)"`)

// Spec: §13.10, §7.3.4 — every registry path the served bundle references is
// a path the running binary serves, and the bundle spells no authentication
// route path of its own: it takes the sign-in and sign-out paths from the
// posture read, which reports them only where the browser flow is enabled.
func TestWebUI_ServedBundleCallsResolve(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"my-skill/ARTIFACT.md": smallteamLowArtifact("ui artifact"),
	})
	srv := startServerArgs(t, []string{"HOME=" + t.TempDir(), "PODIUM_WEB_UI=true"},
		"serve", "--standalone", "--web-ui", "--layer-path", reg)

	st, index := getRaw(t, srv.BaseURL+"/app/")
	if st != 200 {
		t.Fatalf("GET /app/ status = %d, want 200\nlog:\n%s", st, srv.log())
	}
	called := bundleAPIPaths(t, srv, string(index))
	if len(called) == 0 {
		t.Fatalf("the served bundle references no registry path")
	}
	if !contains(called, "/v1/ui/session") {
		t.Errorf("the bundle references %v, want the posture read among them", called)
	}
	for _, path := range called {
		if strings.HasPrefix(path, "/v1/ui/auth/") {
			t.Errorf("the bundle spells the authentication route path %s; it reads the path from the posture read", path)
			continue
		}
		if segment, ok := bundlePrefixRoutes[path]; ok {
			assertPrefixRouteServed(t, srv, path, segment)
			continue
		}
		// A read the bundle drives with no arguments is refused as an
		// invalid argument rather than as an unregistered path, so the
		// assertion is that the registry serves the path at all.
		if st := getStatus(t, srv.BaseURL+path); st == 404 {
			t.Errorf("GET %s = 404; the bundle calls a path this binary does not serve\nlog:\n%s", path, srv.log())
		}
	}
}

// bundlePrefixRoutes are the paths the bundle spells as the prefix of a route
// that takes a path parameter, each with a placeholder for the segment it
// appends. The bare prefix is no route, so it is probed with the placeholder,
// which names nothing the registry stores.
//
// Spec: §7.3.5 — the bundle reads GET /v1/attestations/{digest}, which
// answers a digest the registry does not store with registry.not_found.
var bundlePrefixRoutes = map[string]string{
	"/v1/attestations": "/sha256:" + strings.Repeat("0", 64),
}

// assertPrefixRouteServed probes a prefix route with its placeholder segment.
// The route answers the placeholder with the registry.not_found envelope, and
// an unregistered path answers a 404 that carries no envelope, so the code
// tells a served route from a missing one where the status alone cannot.
func assertPrefixRouteServed(t *testing.T, srv *serverProc, path, segment string) {
	t.Helper()
	st, body := getRaw(t, srv.BaseURL+path+segment)
	var envelope struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(body, &envelope)
	if st != 404 || envelope.Code != "registry.not_found" {
		t.Errorf("GET %s%s = %d %q, want 404 registry.not_found; the bundle calls a route this binary does not serve\nlog:\n%s",
			path, segment, st, body, srv.log())
	}
}

// Spec: §13.10, §13.2.1, §7.3.4 — the served bundle reads the read-only
// marker off the registry's responses under the name the registry sets, and
// reads the §7.3.4 capability object under the name the posture read
// serializes, so the layer panel presents both states before a write is
// attempted. Each name is the whole contract between the two sides, and a
// rename on either side is silent: the marker returns the panel to one
// refusal per button press, and the capability reads undefined, which the
// client's predicate resolves closed and which withholds every control the
// rule governs from every caller.
func TestWebUI_ServedBundleReadsTheReadOnlyMarker(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"my-skill/ARTIFACT.md": smallteamLowArtifact("ui artifact"),
	})
	srv := startServerArgs(t, []string{"HOME=" + t.TempDir(), "PODIUM_WEB_UI=true"},
		"serve", "--standalone", "--web-ui", "--layer-path", reg)

	st, index := getRaw(t, srv.BaseURL+"/app/")
	if st != 200 {
		t.Fatalf("GET /app/ status = %d, want 200\nlog:\n%s", st, srv.log())
	}
	found := false
	capability := false
	for _, script := range bundleScripts(t, srv, string(index)) {
		if strings.Contains(script, readOnlyHeaderName) {
			found = true
		}
		if strings.Contains(script, "layer_capabilities") && strings.Contains(script, "manage_any_layer") {
			capability = true
		}
	}
	if !found {
		t.Errorf("the served bundle reads no %s header; the panel would learn the read-only state one refused write at a time", readOnlyHeaderName)
	}
	if !capability {
		t.Error("the served bundle reads no layer_capabilities.manage_any_layer; the panel would withhold every §7.3.1 control from every caller")
	}
}

// readOnlyHeaderName is the §13.2.1 marker the read-only middleware sets on
// every response (pkg/registry/server/server.go).
const readOnlyHeaderName = "X-Podium-Read-Only"

// panelLayerFields are the layer-record members the layer panel reads: the
// identifier it keys a row on, the class and the order that place the row in
// the composition, the owner the ownership marker compares against, and the
// staleness stamp the row renders, plus the force-push policy the update
// form edits and the repo_credential presence member that gates the edit
// dialog's credential fields and marks a layer holding a credential. The
// registry answers the §7.3.1 layer object, so every member is lower
// snake_case. The bundle half of the assertion below is weak for
// "id" and "order", because both strings occur in unrelated bundle code; the
// wire half still pins their presence.
var panelLayerFields = []string{"id", "order", "user_defined", "owner", "last_ingested_at", "force_push_policy", "repo_credential"}

// panelLayerOmitted are the panel's members that a layer served from a local
// path leaves out of the wire object: the members whose json tag carries
// omitempty, and repo_credential, which the registry carries only on a git
// layer whose repo takes a credential. Their names are checked through the bundle alone.
//
// Spec: §7.3.1 (Setting, replacing, and removing a repository credential).
var panelLayerOmitted = map[string]bool{"last_ingested_at": true, "force_push_policy": true, "repo_credential": true}

// Spec: §7.2.1 / §7.3.1 / §13.10 — the served bundle reads a layer record under
// the member names the registry answers, which §7.3.1 fixes as lower
// snake_case. Reading a member under any other name yields undefined on every
// response, which renders as a permanently absent value rather than as a
// failure, so the correspondence is pinned against a layer the running binary
// returns.
func TestWebUI_ServedBundleReadsTheLayerRecordFields(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"my-skill/ARTIFACT.md": smallteamLowArtifact("ui artifact"),
	})
	srv := startServerArgs(t, []string{"HOME=" + t.TempDir(), "PODIUM_WEB_UI=true"},
		"serve", "--standalone", "--web-ui", "--layer-path", reg)

	st, body := getRaw(t, srv.BaseURL+"/v1/layers")
	if st != 200 {
		t.Fatalf("GET /v1/layers = %d, want 200\nbody: %s\nlog:\n%s", st, body, srv.log())
	}
	var listed struct {
		Layers []map[string]json.RawMessage `json:"layers"`
	}
	if err := json.Unmarshal(body, &listed); err != nil {
		t.Fatalf("decode the layer list: %v (%s)", err, body)
	}
	if len(listed.Layers) == 0 {
		t.Fatalf("the registry listed no layer to read the member names off\nbody: %s", body)
	}
	// The wire object is checked for the members that are always present.
	for _, field := range panelLayerFields {
		if panelLayerOmitted[field] {
			continue
		}
		if _, ok := listed.Layers[0][field]; !ok {
			t.Errorf("the layer record carries no %q member; the panel reads one\nbody: %s", field, body)
		}
	}

	st, index := getRaw(t, srv.BaseURL+"/app/")
	if st != 200 {
		t.Fatalf("GET /app/ status = %d, want 200\nlog:\n%s", st, srv.log())
	}
	scripts := strings.Join(bundleScripts(t, srv, string(index)), "\n")
	for _, field := range panelLayerFields {
		if !strings.Contains(scripts, `"`+field+`"`) && !strings.Contains(scripts, "."+field) {
			t.Errorf("the served bundle references no %q layer member; the panel reads it under some other name", field)
		}
	}
}

// similarityReportFields are the overlap-report members the similarity
// surface reads: the semantic state and the threshold it applied, the
// diagnostics with their artifact fields, code, and message, and each peer's
// score and computed time. The registry answers the §7.3.1 report, so every
// member is lower snake_case.
var similarityReportFields = []string{
	"semantic_overlap", "state", "threshold", "diagnostics", "artifact_id",
	"description", "type", "layer", "code", "message", "peers", "similarity", "computed_at",
}

// similarityCodes are the diagnostic codes the similarity surface branches
// on: the two overlap codes it combines into one entry and the
// description-length code the viewer states apart.
var similarityCodes = []string{"lint.semantic_overlap", "lint.colliding_descriptions", "lint.thin_description"}

// Spec: §13.10, §7.3.1 — the served bundle reads the catalog overlap report
// under the member names and the diagnostic codes the running binary
// answers. A member or a code read under any other name yields nothing on
// every response, which renders as a catalog with no overlap rather than as
// a failure, so the correspondence is pinned against a report the binary
// returns.
func TestWebUI_ServedBundleReadsTheOverlapReport(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"fin/pay/ARTIFACT.md":    smallteamLowArtifact("pay an approved vendor invoice from the payables queue"),
		"fin/submit/ARTIFACT.md": smallteamLowArtifact("submit an approved vendor invoice from the payables queue"),
		"fin/close/ARTIFACT.md":  smallteamLowArtifact("close"),
	})
	srv := startServerArgs(t, []string{"HOME=" + t.TempDir(), "PODIUM_WEB_UI=true"},
		"serve", "--standalone", "--web-ui", "--layer-path", reg)

	st, body := getRaw(t, srv.BaseURL+"/v1/overlap")
	if st != 200 {
		t.Fatalf("GET /v1/overlap = %d, want 200\nbody: %s\nlog:\n%s", st, body, srv.log())
	}
	wire := string(body)
	for _, code := range []string{"lint.colliding_descriptions", "lint.thin_description"} {
		if !strings.Contains(wire, `"`+code+`"`) {
			t.Errorf("the report carries no %s diagnostic to read the members off\nbody: %s", code, body)
		}
	}
	// computed_at is carried by a semantic peer alone, and a registry with
	// the check off answers none, so the wire half checks the rest.
	for _, field := range similarityReportFields {
		if field == "computed_at" {
			continue
		}
		if !strings.Contains(wire, `"`+field+`"`) {
			t.Errorf("the overlap report carries no %q member; the similarity surface reads one\nbody: %s", field, body)
		}
	}

	st, index := getRaw(t, srv.BaseURL+"/app/")
	if st != 200 {
		t.Fatalf("GET /app/ status = %d, want 200\nlog:\n%s", st, srv.log())
	}
	scripts := strings.Join(bundleScripts(t, srv, string(index)), "\n")
	for _, field := range similarityReportFields {
		if !strings.Contains(scripts, `"`+field+`"`) && !strings.Contains(scripts, "."+field) {
			t.Errorf("the served bundle references no %q overlap member; the surface reads it under some other name", field)
		}
	}
	for _, code := range similarityCodes {
		if !strings.Contains(scripts, code) {
			t.Errorf("the served bundle references no %q; the surface branches on the code the registry writes", code)
		}
	}
}

// identityRefusalCodes are the §6.10 codes the identity middleware answers a
// read with when it could not verify the caller
// (pkg/registry/server/identity_verify.go). The page renders the refused arm
// of the catalog-scope rule on these and on no other refusal.
var identityRefusalCodes = []string{"auth.token_expired", "auth.untrusted_token", "auth.untrusted_runtime"}

// verifiedRefusalCode is answered with the same status by the tenant router,
// for a caller whose token verified and whose organization maps to no
// provisioned tenant (pkg/registry/server/server.go). A page keying the
// refused arm on the status would tell that caller their session ended.
const verifiedRefusalCode = "auth.tenant_unknown"

// Spec: §13.10, §6.10, §4.6 — the served bundle keys the refused arm of the
// catalog-scope rule on the codes the identity middleware writes rather than
// on the status those refusals share with a refusal that verified the caller.
// The codes are the whole contract between the two sides, so they are read off
// the served asset against the catalog the registry writes.
func TestWebUI_ServedBundleKeysOnTheIdentityRefusalCodes(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"my-skill/ARTIFACT.md": smallteamLowArtifact("ui artifact"),
	})
	srv := startServerArgs(t, []string{"HOME=" + t.TempDir(), "PODIUM_WEB_UI=true"},
		"serve", "--standalone", "--web-ui", "--layer-path", reg)

	st, index := getRaw(t, srv.BaseURL+"/app/")
	if st != 200 {
		t.Fatalf("GET /app/ status = %d, want 200\nlog:\n%s", st, srv.log())
	}
	scripts := strings.Join(bundleScripts(t, srv, string(index)), "\n")
	for _, code := range identityRefusalCodes {
		if !strings.Contains(scripts, code) {
			t.Errorf("the served bundle references no %q; the refused arm reads the code the middleware writes", code)
		}
	}
	if strings.Contains(scripts, verifiedRefusalCode) {
		t.Errorf("the served bundle references %q; that refusal verified the caller and takes the surface's own error state", verifiedRefusalCode)
	}
}

// bundleAPIPaths returns the registry paths the bundle's own client code
// references, read off the scripts the served index names.
func bundleAPIPaths(t *testing.T, srv *serverProc, index string) []string {
	t.Helper()
	seen := map[string]bool{}
	for _, script := range bundleScripts(t, srv, index) {
		for _, m := range bundleAPIPathPattern.FindAllStringSubmatch(script, -1) {
			seen[m[1]] = true
		}
	}
	paths := make([]string, 0, len(seen))
	for path := range seen {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	return paths
}

// bundleScripts returns the bodies of the scripts the served index names,
// which is where the bundler puts the client code the browser runs.
func bundleScripts(t *testing.T, srv *serverProc, index string) []string {
	t.Helper()
	scripts := []string{}
	for _, ref := range bundleAssetRefPattern.FindAllStringSubmatch(index, -1) {
		if !strings.HasSuffix(ref[1], ".js") {
			continue
		}
		url, ok := bundleAssetURL(srv.BaseURL, ref[1])
		if !ok {
			t.Errorf("asset reference %q is rooted outside the /app/ mount", ref[1])
			continue
		}
		st, body := getRaw(t, url)
		if st != 200 {
			t.Fatalf("GET %s status = %d, want 200\nlog:\n%s", url, st, srv.log())
		}
		scripts = append(scripts, string(body))
	}
	return scripts
}

func contains(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

// usageReportFields are the usage-report members the usage surface reads: the
// window and the served granularity, the totals with their breakdowns and
// series, the layers, one page of artifacts with their type, layer, and last
// days, the list's length, and its cursor. The registry answers the §8.7
// report, so every member is lower snake_case.
var usageReportFields = []string{
	"to", "granularity", "totals", "layers", "artifacts", "artifact_count", "next_cursor",
	"loads", "syncs", "search_hits", "by_client", "by_harness", "series", "start",
	"layer", "artifact_id", "type", "last_loaded", "last_synced",
}

// usageQueryFields are the POST /v1/usage body members the usage surface
// sends: the window, the series granularity, the named artifacts of a list,
// the table's ID text, type, and layer filters, its sort and order, and the
// page size and cursor.
var usageQueryFields = []string{
	"days", "granularity", "artifacts", "query", "types", "layers", "sort", "order", "limit", "cursor",
}

// Spec: §13.10, §8.7 — the served bundle reads the usage report under the
// member names the running binary answers and sends the body members the
// binary accepts. A member read under any other name yields nothing on every
// response, which renders as a catalog nobody used rather than as a failure,
// and a body member sent under another name is refused by the binary's
// unknown-field check, which the list rows absorb without an error, so the
// correspondence is pinned against the running binary.
func TestWebUI_ServedBundleReadsTheUsageReport(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"fin/pay/ARTIFACT.md": smallteamLowArtifact("pay an approved vendor invoice from the payables queue"),
	})
	srv := startServerArgs(t, []string{"HOME=" + t.TempDir(), "PODIUM_WEB_UI=true", "PODIUM_USAGE_FLUSH_INTERVAL=1s"},
		"serve", "--standalone", "--web-ui", "--layer-path", reg)
	if st, body := getRaw(t, srv.BaseURL+"/v1/load_artifact?id=fin/pay"); st != 200 {
		t.Fatalf("load fin/pay = %d\nbody: %s\nlog:\n%s", st, body, srv.log())
	}
	var wire string
	deadline := time.Now().Add(15 * time.Second)
	for {
		st, body := postJSON(t, srv.BaseURL+"/v1/usage", json.RawMessage(
			`{"days":30,"granularity":"day","artifacts":["fin/pay"],"query":"fin/","types":["skill","agent"],"sort":"loads","order":"desc","limit":1}`))
		if st != 200 {
			t.Fatalf("POST /v1/usage = %d\nbody: %s", st, body)
		}
		wire = string(body)
		if strings.Contains(wire, `"last_loaded": "`) || strings.Contains(wire, `"last_loaded":"`) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the flushed load never reached the report\nbody: %s\nlog:\n%s", body, srv.log())
		}
		time.Sleep(200 * time.Millisecond)
	}
	for _, field := range usageReportFields {
		if !strings.Contains(wire, `"`+field+`"`) {
			t.Errorf("the usage report carries no %q member; the usage surface reads one\nbody: %s", field, wire)
		}
	}

	st, index := getRaw(t, srv.BaseURL+"/app/")
	if st != 200 {
		t.Fatalf("GET /app/ status = %d, want 200\nlog:\n%s", st, srv.log())
	}
	scripts := strings.Join(bundleScripts(t, srv, string(index)), "\n")
	for _, field := range append(append([]string{}, usageReportFields...), usageQueryFields...) {
		if !strings.Contains(scripts, `"`+field+`"`) && !strings.Contains(scripts, "."+field) && !strings.Contains(scripts, field+":") {
			t.Errorf("the served bundle references no %q usage member; the surface reads or sends it under some other name", field)
		}
	}
}
