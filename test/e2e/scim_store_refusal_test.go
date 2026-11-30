package e2e

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Spec: §6.3.1, §13.12 — a set PODIUM_SCIM_STORE_PATH that the registry
// cannot read or parse refuses startup with config.scim_store_unavailable and
// names the path, whether or not PODIUM_SCIM_TOKENS mounts the receiver. The
// refusal replaces the former in-memory fallback, which discarded every
// provisioned user at the next restart without telling the operator.
// Matrix: §6.10 (config.scim_store_unavailable)
func TestSCIMStore_UnusablePathRefusesStart(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		path  func(t *testing.T) string
		extra []string
	}{
		{
			name: "unparseable file with receiver mounted",
			path: func(t *testing.T) string {
				p := filepath.Join(t.TempDir(), "scim.json")
				if err := os.WriteFile(p, []byte("{not json"), 0o600); err != nil {
					t.Fatalf("write store: %v", err)
				}
				return p
			},
			extra: []string{"PODIUM_SCIM_TOKENS=tok"},
		},
		{
			name: "existing directory with receiver unmounted",
			path: func(t *testing.T) string {
				return t.TempDir()
			},
			// An empty value overrides an inherited token, which the
			// registry reads the same as an unset variable.
			extra: []string{"PODIUM_SCIM_TOKENS="},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			path := tc.path(t)
			env := append([]string{"PODIUM_SCIM_STORE_PATH=" + path}, tc.extra...)
			out := gwExpectStartupFailure(t, "config.scim_store_unavailable", env...)
			if !strings.Contains(out, path) {
				t.Errorf("refusal output does not name %s:\n%s", path, out)
			}
		})
	}
}

// scimMultiTenantEnv is the environment of a multi-tenant standalone
// registry under trusted-headers, which needs no identity provider process.
func scimMultiTenantEnv(extra ...string) []string {
	return append([]string{
		"PODIUM_MULTI_TENANT=true",
		"PODIUM_IDENTITY_PROVIDER=trusted-headers",
		"PODIUM_TRUSTED_PROXY_SECRET=scim-e2e-proxy-secret",
	}, extra...)
}

// Spec: §6.3.1, §13.12 — on a multi-tenant registry each PODIUM_SCIM_TOKENS
// entry binds its token to an organization as <org>=<token>. An entry that
// binds none refuses the start with config.invalid_scim_tokens, and the
// refusal does not repeat the token. Before the fix the registry accepted a
// bare token, which then authorized reads and writes of every tenant's
// directory.
// Matrix: §6.10 (config.invalid_scim_tokens)
func TestSCIMTokens_UnboundEntryRefusesMultiTenantStart(t *testing.T) {
	t.Parallel()
	for name, tokens := range map[string]string{
		"bare token":                 "acme=acme-scim-token-0001,unbound-secret-token",
		"base64 bare token":          "dG9rZW4tc2VjcmV0LXg==",
		"short token":                "acme=secret-token",
		"token for two orgs":         "acme=shared-secret-token,globex=shared-secret-token",
		"organization without token": "acme=",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			out := gwExpectStartupFailure(t, "config.invalid_scim_tokens",
				scimMultiTenantEnv("PODIUM_SCIM_TOKENS="+tokens)...)
			if strings.Contains(out, "secret-token") || strings.Contains(out, "dG9rZW4") {
				t.Errorf("refusal output repeats a token:\n%s", out)
			}
		})
	}
}

// Spec: §4.7.1, §6.3.1, §13.12 — a multi-tenant registry resolves a SCIM
// token's organization when a request presents it: a token bound to a
// provisioned org (by name alias) acts on that org's directory, and a token
// bound to an org that names no tenant is refused with 401. The store file
// records the tenant of each record.
func TestSCIMTokens_MultiTenantTokenActsOnItsTenant(t *testing.T) {
	t.Parallel()
	storePath := filepath.Join(t.TempDir(), "scim.json")
	reg := writeRegistry(t, map[string]string{"seed/ARTIFACT.md": agentArtifact("seed")})
	srv := startServerArgs(t, scimMultiTenantEnv(
		"HOME="+t.TempDir(),
		"PODIUM_SCIM_STORE_PATH="+storePath,
		"PODIUM_SCIM_TOKENS=default=default-scim-token-0001,acme=acme-scim-token-0001",
	), "serve", "--standalone", "--layer-path", reg)

	user := []byte(`{"userName":"alice@acme.com","active":true}`)
	st, body := oidcSCIMDo(t, http.MethodPost, srv.BaseURL+"/scim/v2/Users", "default-scim-token-0001", "application/scim+json", user)
	if st != http.StatusCreated {
		t.Fatalf("default-org token create = %d %s\nlog:\n%s", st, body, srv.log())
	}
	if st, body := oidcSCIMDo(t, http.MethodGet, srv.BaseURL+"/scim/v2/Users", "acme-scim-token-0001", "", nil); st != http.StatusUnauthorized {
		t.Errorf("token of an unprovisioned org = %d %s, want 401", st, body)
	}
	// The start warns about the organization that names no tenant, and the
	// log never carries a token.
	if log := srv.log(); !strings.Contains(log, `"acme"`) || !strings.Contains(log, "names no active tenant") || strings.Contains(log, "scim-token-0001") {
		t.Errorf("startup log does not warn about acme, or names a token:\n%s", log)
	}
	raw, err := os.ReadFile(storePath)
	if err != nil {
		t.Fatalf("read store: %v", err)
	}
	var snap struct {
		Users []struct{ TenantID, UserName string } `json:"users"`
	}
	if err := json.Unmarshal(raw, &snap); err != nil {
		t.Fatalf("decode store: %v", err)
	}
	if len(snap.Users) != 1 || snap.Users[0].TenantID == "" {
		t.Errorf("stored users = %+v, want one record that names its tenant", snap.Users)
	}
}

// Spec: §6.3.1, §13.12 — a SCIM store record that names no tenant, which an
// earlier release wrote, refuses a multi-tenant start with
// config.scim_store_unavailable, because the registry cannot tell which
// tenant's identity provider pushed it.
func TestSCIMStore_RecordWithoutTenantRefusesMultiTenantStart(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "scim.json")
	if err := os.WriteFile(path, []byte(`{"users":[{"ID":"u-1","UserName":"alice","Active":true}],"groups":[]}`), 0o600); err != nil {
		t.Fatalf("write store: %v", err)
	}
	out := gwExpectStartupFailure(t, "config.scim_store_unavailable",
		scimMultiTenantEnv("PODIUM_SCIM_STORE_PATH="+path, "PODIUM_SCIM_TOKENS=acme=acme-scim-token-0001")...)
	if !strings.Contains(out, path) || !strings.Contains(out, "names no tenant") {
		t.Errorf("refusal output does not name %s and the missing tenant:\n%s", path, out)
	}
}
