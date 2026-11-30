package e2e

// End-to-end coverage for the §6.3.1 IdpGroupMapping adapter. For IdPs without
// SCIM, the adapter reads raw OIDC group claims from the verified token and
// maps them to layer group names per a registry-side configuration
// (PODIUM_IDP_GROUP_MAPPING). This test mints a token whose `groups` claim
// carries the raw IdP group value (an opaque Okta/Entra group id), and proves
// the server maps it to the friendly group name before evaluating §4.6
// visibility, so the caller sees a groups-restricted layer. A token whose
// group has no mapping entry passes through unchanged and stays out of the
// restricted layer. A caller whose group claim arrives as a plain string,
// which an IdP emits for a caller in exactly one group (§6.3.1), reaches the
// same layer.
//
// No existing test drives PODIUM_IDP_GROUP_MAPPING through the verifier; the
// mapping's unit behavior is covered in pkg/identity but the wired path was a
// genuine e2e gap. SCIM is intentionally left unset so the mapping path is
// isolated from the SCIM directory path.
//
// Identifiers here are prefixed idpmap* so they do not collide with sibling
// auth tests in package e2e.

import (
	"crypto/rsa"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// idpmapRawGroup is an opaque IdP group id of the form an Okta/Entra token
// carries, distinct from the friendly layer group name it maps to.
const (
	idpmapRawGroup  = "00g1financeOID"
	idpmapLayerName = "finance"
	// idpmapArtifactURL loads the one artifact of the finance layer.
	idpmapArtifactURL = "/v1/load_artifact?id=finance/forecast"
)

// Spec: §6.3.1 — "the IdpGroupMapping adapter reads OIDC group claims from the
// token and maps them to group names per a registry-side configuration." A
// verified token carrying the raw IdP group value reaches a layer restricted
// to the mapped friendly name; an unmapped group value does not.
func TestAuthIdpGroupMapping_RawClaimMapsToLayerGroup(t *testing.T) {
	t.Parallel()
	srv, priv := idpmapServer(t)

	// alice's token carries the RAW IdP group id, not the friendly name. The
	// verifier applies the mapping (00g1financeOID -> finance) before
	// visibility evaluation, so the finance layer is visible.
	mappedClaims := injClaims("alice@acme.com")
	mappedClaims["groups"] = []string{idpmapRawGroup}
	mappedToken := injSignJWT(t, priv, mappedClaims)
	if status, body := injGet(t, srv.BaseURL+idpmapArtifactURL, mappedToken); status != http.StatusOK {
		t.Fatalf("mapped-group caller load = %d, want 200 (raw id should map to %q)\nbody: %s\nlog:\n%s",
			status, idpmapLayerName, body, srv.log())
	}

	// A caller whose group has no mapping entry passes through unchanged. The
	// unmapped value is not the layer's group, so the layer stays invisible.
	unmappedClaims := injClaims("bob@acme.com")
	unmappedClaims["groups"] = []string{"00gUNMAPPEDxyz"}
	unmappedToken := injSignJWT(t, priv, unmappedClaims)
	if status, _ := injGet(t, srv.BaseURL+idpmapArtifactURL, unmappedToken); status != http.StatusNotFound {
		t.Errorf("unmapped-group caller load = %d, want 404 (no mapping, no visibility)", status)
	}

	// A caller presenting the already-friendly name when only the raw id is
	// mapped: the friendly name has no mapping entry, so it passes through as
	// "finance" and still matches the layer. This confirms pass-through leaves
	// an already-correct value intact rather than dropping it.
	directClaims := injClaims("carol@acme.com")
	directClaims["groups"] = []string{idpmapLayerName}
	directToken := injSignJWT(t, priv, directClaims)
	if status, body := injGet(t, srv.BaseURL+idpmapArtifactURL, directToken); status != http.StatusOK {
		t.Errorf("friendly-name caller load = %d, want 200 (pass-through preserves %q)\nbody: %s",
			status, idpmapLayerName, body)
	}

	// §6.3.1: an IdP emits the group claim as a plain string for a caller in
	// exactly one group. The whole value is one group name, so it reaches the
	// mapping and the finance layer the same way the array form does.
	singleClaims := injClaims("dave@acme.com")
	singleClaims["groups"] = idpmapRawGroup
	singleToken := injSignJWT(t, priv, singleClaims)
	if status, body := injGet(t, srv.BaseURL+idpmapArtifactURL, singleToken); status != http.StatusOK {
		t.Errorf("single-string-group caller load = %d, want 200 (string claim is one group)\nbody: %s",
			status, body)
	}
}

// idpmapServer starts an injected-session-token registry with one layer
// restricted to idpmapLayerName and PODIUM_IDP_GROUP_MAPPING mapping
// idpmapRawGroup to it, plus extraEnv, and returns the server and the runtime
// signing key its tokens are signed with.
func idpmapServer(t *testing.T, extraEnv ...string) (*serverProc, *rsa.PrivateKey) {
	t.Helper()
	home := t.TempDir()
	priv, pemPath := injKeyPair(t)

	// A layer restricted to the friendly group name "finance".
	layerRoot := writeRegistry(t, map[string]string{
		"finance/forecast/ARTIFACT.md": "---\ntype: agent\nversion: 1.0.0\ndescription: finance forecast\n---\n\nbody\n",
	})
	cfgPath := filepath.Join(home, "registry.yaml")
	cfg := "" +
		"registry:\n" +
		"  layers:\n" +
		"    - id: finance\n" +
		"      source:\n" +
		"        local:\n" +
		"          path: " + layerRoot + "\n" +
		"      visibility:\n" +
		"        groups: [" + idpmapLayerName + "]\n"
	if err := os.WriteFile(cfgPath, []byte(cfg), 0o644); err != nil {
		t.Fatalf("write registry.yaml: %v", err)
	}
	env := append([]string{
		"HOME=" + home,
		"PODIUM_CONFIG_FILE=" + cfgPath,
		"PODIUM_INGEST_OFFLINE=true",
		"PODIUM_IDENTITY_PROVIDER=injected-session-token",
		"PODIUM_OAUTH_AUDIENCE=" + injAudience,
		"PODIUM_RUNTIME_KEYS_PATH=" + injSeedRuntimeKeys(t, pemPath),
		// Map the raw IdP group id to the friendly layer group name. SCIM is
		// deliberately unset so visibility can only come from this mapping.
		"PODIUM_IDP_GROUP_MAPPING=" + idpmapRawGroup + "=" + idpmapLayerName,
	}, extraEnv...)
	return startServerArgs(t, env, "serve", "--standalone"), priv
}

// Spec: §6.3.1, §13.12 — under PODIUM_IDP_GROUP_MAPPING_STRICT=true the
// adapter drops a group claim value that has no table entry, so a verified
// token whose raw claim equals the mapped friendly name no longer reaches the
// layer, while the mapped raw IdP value still does.
func TestAuthIdpGroupMapping_StrictDropsUnmappedValue(t *testing.T) {
	t.Parallel()
	srv, priv := idpmapServer(t, "PODIUM_IDP_GROUP_MAPPING_STRICT=true")

	direct := injClaims("carol@acme.com")
	direct["groups"] = []string{idpmapLayerName}
	if status, body := injGet(t, srv.BaseURL+idpmapArtifactURL, injSignJWT(t, priv, direct)); status != http.StatusNotFound {
		t.Errorf("strict: friendly-name caller load = %d, want 404 (unmapped value dropped)\nbody: %s", status, body)
	}
	mapped := injClaims("alice@acme.com")
	mapped["groups"] = []string{idpmapRawGroup}
	if status, body := injGet(t, srv.BaseURL+idpmapArtifactURL, injSignJWT(t, priv, mapped)); status != http.StatusOK {
		t.Errorf("strict: mapped-group caller load = %d, want 200\nbody: %s\nlog:\n%s", status, body, srv.log())
	}
}

// Spec: §6.3.1, §13.12 — PODIUM_IDP_GROUP_MAPPING_STRICT=true with no mapping
// table fails startup with config.invalid_idp_group_mapping.
// Matrix: §6.10 (config.invalid_idp_group_mapping)
func TestAuthIdpGroupMapping_StrictWithoutTableRefused(t *testing.T) {
	out := gwExpectStartupFailure(t, "config.invalid_idp_group_mapping",
		"PODIUM_IDP_GROUP_MAPPING=",
		"PODIUM_IDP_GROUP_MAPPING_STRICT=true",
	)
	if !strings.Contains(out, "PODIUM_IDP_GROUP_MAPPING_STRICT") {
		t.Errorf("refusal does not name PODIUM_IDP_GROUP_MAPPING_STRICT:\n%s", out)
	}
}

// Spec: §13.12 — a PODIUM_IDP_GROUP_MAPPING_STRICT value that is neither a
// true nor a false spelling fails startup with config.invalid_idp_group_mapping
// naming the value, rather than starting with strict mode off.
// Matrix: §6.10 (config.invalid_idp_group_mapping)
func TestAuthIdpGroupMapping_StrictUnrecognizedValueRefused(t *testing.T) {
	out := gwExpectStartupFailure(t, "config.invalid_idp_group_mapping",
		"PODIUM_IDP_GROUP_MAPPING="+idpmapRawGroup+"="+idpmapLayerName,
		"PODIUM_IDP_GROUP_MAPPING_STRICT=enabled",
	)
	if !strings.Contains(out, `"enabled"`) {
		t.Errorf("refusal does not name the value:\n%s", out)
	}
}

// Spec: §13.12 — `podium config show --server` prints a refusal of the
// group-mapping settings as a warning on standard error and exits 0, for a
// strict setting with no table and for a malformed table.
func TestAuthIdpGroupMapping_ConfigShowWarnsOnRefusal(t *testing.T) {
	t.Parallel()
	for _, env := range [][]string{
		{"PODIUM_IDP_GROUP_MAPPING=", "PODIUM_IDP_GROUP_MAPPING_STRICT=true"},
		{"PODIUM_IDP_GROUP_MAPPING=finance", "PODIUM_IDP_GROUP_MAPPING_STRICT="},
	} {
		res := runPodium(t, "", append([]string{
			"PODIUM_CONFIG_FILE=" + filepath.Join(t.TempDir(), "absent.yaml"),
		}, env...), "config", "show", "--server")
		if res.Exit != 0 {
			t.Fatalf("%v: config show --server exit=%d stderr=%s", env, res.Exit, res.Stderr)
		}
		if !strings.Contains(res.Stderr, "warning: config.invalid_idp_group_mapping") {
			t.Errorf("%v: config show --server printed no group-mapping warning:\n%s", env, res.Stderr)
		}
	}
}
