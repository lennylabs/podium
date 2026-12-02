package e2e

import (
	"net/http"
	"strings"
	"testing"
)

// trustFloorWireFields are the members of the trust floor read that the
// trust floor page reads and that the read of the test's floor carries.
var trustFloorWireFields = []string{
	"source", "trust_floor_mode", "trust_floor_require_types", "trust_floor_signers",
	"layers_invalid_under_floor", "declared", "reasons", "constraint", "trust_mode", "type",
}

// trustFloorPageFields adds the members the page reads that the test's floor
// does not carry: the positions of a signer reason, and the layer list's
// visibility_source, which marks a layer --layer-path bootstraps.
var trustFloorPageFields = append(append([]string{}, trustFloorWireFields...), "requirement", "signer", "visibility_source")

// Spec: §13.10 (Trust floor), §7.3.1 (Trust floor read), §7.3.4 — the served
// bundle reads the trust floor from the path and under the member names the
// running binary serves, and addresses the page at the route its navigation
// entry links to. The binary admits the uncredentialed caller of a registry
// with no identity provider, so the posture read reports manage_any_layer
// true, which is where the page's entry stands, and the read lists the
// declared layer the floor makes invalid. A member read under any other name
// yields nothing, which the page states as a floor that sets nothing or a
// list that names no layer, so the names are compared where only the binary
// answers them.
func TestWebUI_ServedBundleReadsTheTrustFloor(t *testing.T) {
	t.Parallel()
	srv, _ := floorServer(t, "  trust_floor:\n    mode: warn\n    require_types: [hook]\n", "PODIUM_WEB_UI=true")

	// tfrWantAdmission also asserts that the posture read's manage_any_layer
	// is true, which is where the page's navigation entry stands.
	body := tfrWantAdmission(t, srv, "uncredentialed caller", nil, http.StatusOK, "")
	for _, field := range trustFloorWireFields {
		if !strings.Contains(body, `"`+field+`"`) {
			t.Errorf("the trust floor read carries no %q member; the trust floor page reads one\nbody: %s", field, body)
		}
	}

	st, index := getRaw(t, srv.BaseURL+"/app/")
	if st != http.StatusOK {
		t.Fatalf("GET /app/ status = %d, want 200\nlog:\n%s", st, srv.log())
	}
	scripts := strings.Join(bundleScripts(t, srv, string(index)), "\n")
	if !strings.Contains(scripts, `"/v1/layers/trust_floor"`) {
		t.Errorf("the served bundle does not read /v1/layers/trust_floor")
	}
	if !strings.Contains(scripts, `"#/admin/trust"`) {
		t.Errorf("the served bundle does not address the trust floor page at #/admin/trust")
	}
	for _, field := range trustFloorPageFields {
		if !strings.Contains(scripts, `"`+field+`"`) && !strings.Contains(scripts, "."+field) && !strings.Contains(scripts, field+":") {
			t.Errorf("the served bundle references no %q member; the trust floor page reads it under some other name", field)
		}
	}
}
