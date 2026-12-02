package e2e

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

// Spec: §13.12 — PODIUM_EMBEDDING_PROVIDER set to the empty string disables
// embedding generation, and an env var beats the config file. A registry
// started with the empty variable and a registry.yaml `embedding_provider`
// of `openai` used OpenAI, so manifest text still reached the provider. It
// now starts BM25-only and sends nothing to the provider the file names.
func TestServe_EmptyEmbeddingProviderBeatsTheFile(t *testing.T) {
	t.Parallel()
	var calls atomic.Int64
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		http.Error(w, "unexpected embedding request", http.StatusTeapot)
	}))
	t.Cleanup(provider.Close)

	cfgFile := filepath.Join(t.TempDir(), "registry.yaml")
	body := "registry:\n" +
		"  embedding_provider:\n" +
		"    type: openai\n" +
		"    api_key: sk-acme\n" +
		"    base_url: " + provider.URL + "\n"
	if err := os.WriteFile(cfgFile, []byte(body), 0o600); err != nil {
		t.Fatalf("write registry.yaml: %v", err)
	}
	env := vbServerEnv(t,
		"PODIUM_CONFIG_FILE="+cfgFile,
		"PODIUM_EMBEDDING_PROVIDER=",
		"OPENAI_API_KEY=",
		"PODIUM_VECTOR_OUTBOX_INTERVAL_SECONDS=1",
	)

	table := configShowSettings(t, env)
	if v, src := settingRow(t, table, "embedding_provider"); v != "" || src != "PODIUM_EMBEDDING_PROVIDER" {
		t.Errorf("config show embedding_provider = (%q, %q), want the empty value from PODIUM_EMBEDDING_PROVIDER\n%s", v, src, table)
	}

	srv := startServerArgs(t, env, "serve", "--standalone", "--layer-path", vbReg(t))
	if st := getStatus(t, srv.BaseURL+"/healthz"); st != http.StatusOK {
		t.Fatalf("healthz = %d, want 200", st)
	}
	log := srv.log()
	if !strings.Contains(log, "embeddings disabled (BM25-only; no embedding provider)") {
		t.Errorf("startup log does not report embeddings disabled:\n%s", log)
	}
	if st := getStatus(t, srv.BaseURL+"/v1/search_artifacts?query=glossary"); st != http.StatusOK {
		t.Errorf("search = %d, want 200", st)
	}
	if n := calls.Load(); n != 0 {
		t.Errorf("the registry sent %d request(s) to the embedding provider the file names", n)
	}
}

// Spec: §13.12 — a file-backed integer variable that is not an integer of 0
// or more refuses the start with config.invalid naming the variable. It
// replaced the registry.yaml value with the default and the registry
// started.
func TestServe_UnparsableIntegerVariableRefusesStart(t *testing.T) {
	t.Parallel()
	cfgFile := filepath.Join(t.TempDir(), "registry.yaml")
	if err := os.WriteFile(cfgFile, []byte("registry:\n  read_only:\n    probe_interval_seconds: 10\n"), 0o600); err != nil {
		t.Fatalf("write registry.yaml: %v", err)
	}
	vbExpectRefuseToStart(t, vbReg(t), "PODIUM_READONLY_PROBE_INTERVAL",
		"PODIUM_CONFIG_FILE="+cfgFile, "PODIUM_READONLY_PROBE_INTERVAL=abc")
}

// Spec: §13.12 — a variable of white space alone outside the security class
// is no value. A PODIUM_OBJECT_STORE of white space named no object store
// and refused the start; the registry now starts on the default.
func TestServe_WhiteSpaceVariableIsUnset(t *testing.T) {
	t.Parallel()
	srv := startServerArgs(t, vbServerEnv(t, "PODIUM_OBJECT_STORE=  "), "serve", "--standalone", "--layer-path", vbReg(t))
	if st := getStatus(t, srv.BaseURL+"/healthz"); st != http.StatusOK {
		t.Fatalf("healthz = %d, want 200", st)
	}
}

// Spec: §13.12 — every security variable set to white space alone refuses
// the start with config.invalid naming it. The registry read such a value as
// unset and started with the setting relaxed: no identity provider, an open
// /metrics, an operator token or a trusted proxy secret that no longer
// gated anything.
func TestServe_WhiteSpaceSecurityVariableRefusesStart(t *testing.T) {
	t.Parallel()
	reg := vbReg(t)
	for _, name := range []string{
		"PODIUM_IDENTITY_PROVIDER", "PODIUM_OAUTH_ISSUER", "PODIUM_OAUTH_AUDIENCE",
		"PODIUM_OAUTH_TOKEN_HEADER", "PODIUM_OAUTH_SUBJECT_CLAIM", "PODIUM_OAUTH_GROUPS_CLAIM",
		"PODIUM_OAUTH_JWKS_CACHE_TTL_SECONDS", "PODIUM_OAUTH_JWKS_STALE_GRACE_SECONDS",
		"PODIUM_EXPECTED_ORGANIZATION", "PODIUM_ACCEPT_UNVERIFIED_EMAIL", "PODIUM_IDP_GROUP_MAPPING_STRICT",
		"PODIUM_RUNTIME_KEYS_PATH", "PODIUM_TRUSTED_PROXY_SECRET", "PODIUM_MULTI_TENANT",
		"PODIUM_SCIM_TOKENS", "PODIUM_OPERATOR_TOKEN", "PODIUM_METRICS", "PODIUM_METRICS_TOKEN",
		"PODIUM_METRICS_ADDR", "PODIUM_PUBLIC_MODE", "PODIUM_ALLOW_PUBLIC_BIND",
		"PODIUM_ALLOW_IDENTITY_PROVIDER_REMOVAL", "PODIUM_WEB_UI_AUTH", "PODIUM_WEB_UI_ALLOW_PUBLIC_BIND",
		"PODIUM_WEB_UI_OAUTH_CLIENT_SECRET", "PODIUM_WEB_UI_REDIRECT_URI", "PODIUM_DEFAULT_LAYER_VISIBILITY",
		"PODIUM_EXPOSE_SCOPE_PREVIEW", "PODIUM_ENFORCE_SANDBOX_PROFILE", "PODIUM_HOST_SANDBOXES",
		"PODIUM_SIGN", "PODIUM_SIGN_KEY_PATH", "PODIUM_LAYER_TRUST_DEFAULT", "PODIUM_LAYER_TRUST_FLOOR_FILE",
		"PODIUM_LAYER_TRUST_REQUIREMENTS_FILE", "PODIUM_ATTESTATION_TRUSTED_ROOT_FILE",
		"PODIUM_ATTESTATION_SIGNED_TIME_ALLOWANCE", "PODIUM_ATTESTATION_MAX_BYTES",
		"PODIUM_ATTESTATION_MAX_BUNDLES", "PODIUM_SIGSTORE_ROOT_REFRESH", "PODIUM_SIGSTORE_ROOT_REFRESH_TIMEOUT",
		"PODIUM_SIGSTORE_ROOT_MAX_AGE", "PODIUM_NOTIFICATION_WEBHOOK_SECRET", "PODIUM_WEBHOOK_ALLOWED_TARGETS",
		"PODIUM_AUDIT_SIGNING_KEY_PATH", "PODIUM_AUDIT_TLS_CA_FILE", "PODIUM_AUDIT_TLS_CERT_FILE",
		"PODIUM_AUDIT_TLS_KEY_FILE", "PODIUM_PII_REDACTION",
		"PODIUM_CONFIG_FILE", "PODIUM_AUDIT_LOG_PATH", "PODIUM_AUDIT_HEADERS_FILE",
		"PODIUM_OPENAI_BASE_URL", "PODIUM_PINECONE_CONTROL_PLANE", "PODIUM_PINECONE_HOST", "PODIUM_S3_ENDPOINT",
		"PODIUM_OLLAMA_URL",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			vbExpectRefuseToStart(t, reg, name+" is set to white space alone", name+"= \t ")
		})
	}
	// PODIUM_IDP_GROUP_MAPPING refuses a white-space table through its own
	// parse, with its own code.
	t.Run("PODIUM_IDP_GROUP_MAPPING", func(t *testing.T) {
		t.Parallel()
		vbExpectRefuseToStart(t, reg, "config.invalid_idp_group_mapping", "PODIUM_IDP_GROUP_MAPPING=   ")
	})
}

// Spec: §13.12 — a ${NAME} reference in registry.yaml whose variable is
// unset, empty, or white space alone refuses the start, in a security key
// and in any other key. The registry substituted the empty string, so
// identity_provider.type: "${IDP_TYPE}" with IDP_TYPE unset or blank
// started with no identity provider.
func TestServe_UnsetInterpolationRefusesStart(t *testing.T) {
	t.Parallel()
	reg := vbReg(t)
	for _, tc := range []struct{ name, body, env string }{
		{"identity type unset", "registry:\n  identity_provider:\n    type: \"${PODIUM_E2E_IDP_TYPE}\"\n", ""},
		{"identity type blank", "registry:\n  identity_provider:\n    type: \"${PODIUM_E2E_IDP_TYPE}\"\n", "PODIUM_E2E_IDP_TYPE=  "},
		{"identity type empty", "registry:\n  identity_provider:\n    type: \"${PODIUM_E2E_IDP_TYPE}\"\n", "PODIUM_E2E_IDP_TYPE="},
		{"any key", "registry:\n  discovery:\n    notable_count: ${PODIUM_E2E_NOTABLE}\n", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cfgFile := filepath.Join(t.TempDir(), "registry.yaml")
			if err := os.WriteFile(cfgFile, []byte(tc.body), 0o600); err != nil {
				t.Fatalf("write registry.yaml: %v", err)
			}
			extra := []string{"PODIUM_CONFIG_FILE=" + cfgFile}
			if tc.env != "" {
				extra = append(extra, tc.env)
			}
			vbExpectRefuseToStart(t, reg, "which holds no value", extra...)
		})
	}
}

// Spec: §13.12 — a ${NAME:-default} reference takes its default when the
// variable holds no value, so the registry starts.
func TestServe_InterpolationDefaultStarts(t *testing.T) {
	t.Parallel()
	cfgFile := filepath.Join(t.TempDir(), "registry.yaml")
	if err := os.WriteFile(cfgFile, []byte("registry:\n  discovery:\n    notable_count: ${PODIUM_E2E_NOTABLE:-4}\n"), 0o600); err != nil {
		t.Fatalf("write registry.yaml: %v", err)
	}
	srv := startServerArgs(t, vbServerEnv(t, "PODIUM_CONFIG_FILE="+cfgFile), "serve", "--standalone", "--layer-path", vbReg(t))
	if st := getStatus(t, srv.BaseURL+"/healthz"); st != http.StatusOK {
		t.Fatalf("healthz = %d, want 200", st)
	}
}

// Spec: §13.12 — PODIUM_VECTOR_SEARCH_MAX_ROWS,
// PODIUM_VECTOR_REKEY_TIMEOUT_SECONDS, and PODIUM_PGVECTOR_SETUP_TIMEOUT_SECONDS
// take a positive integer, so 0 refuses the start. 0 selected the default.
func TestServe_ZeroVectorSettingRefusesStart(t *testing.T) {
	t.Parallel()
	reg := vbReg(t)
	for _, name := range []string{"PODIUM_VECTOR_SEARCH_MAX_ROWS", "PODIUM_VECTOR_REKEY_TIMEOUT_SECONDS", "PODIUM_PGVECTOR_SETUP_TIMEOUT_SECONDS"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			vbExpectRefuseToStart(t, reg, name+" must be an integer of 1 or more", name+"=0")
		})
	}
}

// Spec: §13.12 — a ${ that is not ${NAME}, ${NAME:-default}, or the $${
// escape refuses the start with config.invalid naming the line, and so does
// a } outside a reference in a value that holds one. A nested default
// ${A:-${B}} and ${X:-a}b} were accepted and left stray text.
func TestServe_UnsupportedReferenceRefusesStart(t *testing.T) {
	t.Parallel()
	reg := vbReg(t)
	for name, value := range map[string]string{
		"nested default":      "${PODIUM_E2E_A:-${PODIUM_E2E_B}}",
		"brace after default": "${PODIUM_E2E_A:-a}b}",
		"dash form":           "${PODIUM_E2E_A-def}",
		"assign form":         "${PODIUM_E2E_A:=def}",
		"spaced name":         "${ PODIUM_E2E_A }",
		"unterminated":        "${PODIUM_E2E_A",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cfgFile := filepath.Join(t.TempDir(), "registry.yaml")
			body := "registry:\n  identity_provider:\n    expected_organization: \"" + value + "\"\n"
			if err := os.WriteFile(cfgFile, []byte(body), 0o600); err != nil {
				t.Fatalf("write registry.yaml: %v", err)
			}
			vbExpectRefuseToStart(t, reg, "line 3:", "PODIUM_CONFIG_FILE="+cfgFile, "PODIUM_E2E_B=b")
		})
	}
}

// Spec: §13.12 — $${ is a literal ${, so a value that needs the text ${
// starts and keeps it.
func TestServe_EscapedReferenceStarts(t *testing.T) {
	t.Parallel()
	cfgFile := filepath.Join(t.TempDir(), "registry.yaml")
	if err := os.WriteFile(cfgFile, []byte("registry:\n  layer_path: \"/srv/$${not-a-reference}\"\n"), 0o600); err != nil {
		t.Fatalf("write registry.yaml: %v", err)
	}
	table := configShowSettings(t, []string{"HOME=" + t.TempDir(), "PODIUM_CONFIG_FILE=" + cfgFile, "PODIUM_LAYER_PATH="})
	if v, src := settingRow(t, table, "layers.path"); v != "/srv/${not-a-reference}" || src != "registry.yaml:layer_path" {
		t.Errorf("layers.path = (%q, %q), want the literal ${ from registry.yaml:layer_path\n%s", v, src, table)
	}
}
