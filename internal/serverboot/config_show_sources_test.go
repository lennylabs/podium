package serverboot

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// unsetServerEnv unsets every PODIUM_* variable and the embedding providers'
// API key variables for the test, so LoadConfig reads only the file the test
// writes and the defaults.
func unsetServerEnv(t *testing.T) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		if strings.HasPrefix(name, "PODIUM_") || strings.HasSuffix(name, "_API_KEY") {
			t.Setenv(name, "")
			if err := os.Unsetenv(name); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// loadWithFile writes body as registry.yaml, points PODIUM_CONFIG_FILE at it,
// and returns the loaded settings by name.
func loadWithFile(t *testing.T, body string) map[string]Setting {
	t.Helper()
	path := filepath.Join(t.TempDir(), "registry.yaml")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PODIUM_CONFIG_FILE", path)
	c := LoadConfig()
	if err := c.ConfigFileError(); err != nil {
		t.Fatalf("config file: %v", err)
	}
	return settingsByName(c.Settings())
}

func settingsByName(rows []Setting) map[string]Setting {
	out := make(map[string]Setting, len(rows))
	for _, s := range rows {
		out[s.Name] = s
	}
	return out
}

// everyKeyYAML sets every registry.yaml key that `podium config show
// --server` prints a row for, apart from the sigstore instances, which
// attestation_roots_test.go covers because they need a trusted root file.
const everyKeyYAML = `registry:
  bind: 127.0.0.1:9191
  public_mode: false
  identity_provider:
    type: oidc-jwt
    audience: https://podium.acme.com
    authorization_endpoint: https://idp.acme.com/authorize
    issuer: https://idp.acme.com
    token_header: X-Acme-Token
    subject_claim: upn
    groups_claim: roles
    jwks_cache_ttl_seconds: 120
    jwks_stale_grace_seconds: 60
    accept_unverified_email: true
    expected_organization: acme
  store:
    type: postgres
    sqlite_path: /srv/podium/podium.db
    dsn: postgres://podium@db.acme.com/podium
  object_store:
    type: s3
    filesystem_root: /srv/podium/objects
    endpoint: https://s3.acme.com
    bucket: acme-podium
    region: eu-west-1
    force_path_style: true
  vector_backend:
    type: pinecone
    index: acme-prod
    namespace: acme
    inference_model: multilingual-e5-large
  embedding_provider:
    type: openai
    api_key: sk-acme
    model: text-embedding-3-large
  default_layer_visibility: organization
  layer_path: /srv/podium/layers
  git_fetch_timeout: 2m
  git_fetch_depth: 32
  trust_floor:
    mode: warn
  read_only:
    probe_failures: 4
    probe_interval_seconds: 7
  tenant:
    expose_scope_preview: false
  pii_redaction:
    enabled: false
`

// Spec: §13.12 — `podium config show --server` names the registry.yaml key
// as the source of every value the file sets, and reports default for every
// other row when no environment variable is set. A value from the file was
// reported as default for bind, public_mode, the store, the object store, the
// default layer visibility, and the probe settings, and a row the file did
// not set was reported as registry.yaml.
func TestSettings_FileValuesNameTheirKey(t *testing.T) {
	unsetServerEnv(t)
	got := loadWithFile(t, everyKeyYAML)
	want := map[string]string{
		"bind":              "bind",
		"public_mode":       "public_mode",
		"identity_provider": "identity_provider.type",
		"oauth_audience":    "identity_provider.audience",
		"identity_provider.authorization_endpoint":   "identity_provider.authorization_endpoint",
		"identity_provider.issuer":                   "identity_provider.issuer",
		"identity_provider.token_header":             "identity_provider.token_header",
		"identity_provider.subject_claim":            "identity_provider.subject_claim",
		"identity_provider.groups_claim":             "identity_provider.groups_claim",
		"identity_provider.jwks_cache_ttl_seconds":   "identity_provider.jwks_cache_ttl_seconds",
		"identity_provider.jwks_stale_grace_seconds": "identity_provider.jwks_stale_grace_seconds",
		"identity_provider.accept_unverified_email":  "identity_provider.accept_unverified_email",
		"identity_provider.expected_organization":    "identity_provider.expected_organization",
		"store.type":                       "store.type",
		"store.sqlite_path":                "store.sqlite_path",
		"store.postgres_dsn":               "store.dsn",
		"object_store.type":                "object_store.type",
		"object_store.filesystem_root":     "object_store.filesystem_root",
		"object_store.s3_endpoint":         "object_store.endpoint",
		"object_store.s3_bucket":           "object_store.bucket",
		"object_store.s3_region":           "object_store.region",
		"object_store.s3_force_path_style": "object_store.force_path_style",
		"vector_backend":                   "vector_backend.type",
		"vector_backend.index":             "vector_backend.index",
		"vector_backend.namespace":         "vector_backend.namespace",
		"vector_backend.inference_model":   "vector_backend.inference_model",
		"embedding_provider":               "embedding_provider.type",
		"embedding_model":                  "embedding_provider.model",
		"openai_api_key":                   "embedding_provider.api_key",
		"layers.default_visibility":        "default_layer_visibility",
		"layers.path":                      "layer_path",
		"git_fetch_timeout":                "git_fetch_timeout",
		"git_fetch_depth":                  "git_fetch_depth",
		"layers.trust_floor":               "trust_floor",
		"read_only.probe_failures":         "read_only.probe_failures",
		"read_only.probe_interval_seconds": "read_only.probe_interval_seconds",
		"tenant.expose_scope_preview":      "tenant.expose_scope_preview",
		"pii_redaction.enabled":            "pii_redaction.enabled",
	}
	for name, key := range want {
		s, ok := got[name]
		if !ok {
			t.Errorf("config show has no %s row", name)
			continue
		}
		if s.Source != "registry.yaml:"+key {
			t.Errorf("%s = (%q, %q), want the source registry.yaml:%s", name, s.Value, s.Source, key)
		}
	}
	for name, s := range got {
		if _, fromFile := want[name]; !fromFile && s.Source != "default" {
			t.Errorf("%s = (%q, %q), want the source default", name, s.Value, s.Source)
		}
	}
}

// Spec: §13.12 — with no environment variable and no registry.yaml, every row
// reports default. Rows that also have a config-file key reported
// registry.yaml, and rows read from the environment alone reported an empty
// source.
func TestSettings_UnsetValuesReportDefault(t *testing.T) {
	unsetServerEnv(t)
	t.Setenv("PODIUM_CONFIG_FILE", "")
	for _, s := range LoadConfig().Settings() {
		if s.Source != "default" {
			t.Errorf("%s = (%q, %q), want the source default", s.Name, s.Value, s.Source)
		}
	}
}

// Spec: §13.12 — a key that feeds the selected provider's row alone is
// reported on that row: embedding_provider.api_key sets the Voyage key under
// voyage and leaves the OpenAI key at its default, and embedding_provider.url
// sets the Ollama URL under ollama.
func TestSettings_ProviderKeysNameTheSelectedRow(t *testing.T) {
	unsetServerEnv(t)
	got := loadWithFile(t, "registry:\n  embedding_provider:\n    type: voyage\n    api_key: va-acme\n")
	if s := got["voyage_api_key"]; s.Source != "registry.yaml:embedding_provider.api_key" {
		t.Errorf("voyage_api_key = %+v, want the source registry.yaml:embedding_provider.api_key", s)
	}
	if s := got["openai_api_key"]; s.Source != "default" {
		t.Errorf("openai_api_key = %+v, want the source default", s)
	}
	got = loadWithFile(t, "registry:\n  embedding_provider:\n    type: cohere\n    api_key: co-acme\n")
	if s := got["cohere_api_key"]; s.Source != "registry.yaml:embedding_provider.api_key" {
		t.Errorf("cohere_api_key = %+v, want the source registry.yaml:embedding_provider.api_key", s)
	}
	got = loadWithFile(t, "registry:\n  embedding_provider:\n    type: ollama\n    url: http://ollama.acme.com:11434\n")
	if s := got["ollama_url"]; s.Value != "http://ollama.acme.com:11434" || s.Source != "registry.yaml:embedding_provider.url" {
		t.Errorf("ollama_url = %+v, want the file URL from registry.yaml:embedding_provider.url", s)
	}
}

// Spec: §13.12 — the source names what set the value shown. A variable whose
// value leaves its field at the zero value is replaced by the file value, so
// the row names the file key; a variable that wins names itself.
func TestSettings_SourceFollowsTheValueShown(t *testing.T) {
	unsetServerEnv(t)
	t.Setenv("PODIUM_OAUTH_JWKS_CACHE_TTL_SECONDS", "0")
	t.Setenv("PODIUM_BIND", "127.0.0.1:7070")
	got := loadWithFile(t, "registry:\n  bind: 127.0.0.1:9191\n  identity_provider:\n    jwks_cache_ttl_seconds: 120\n")
	if s := got["identity_provider.jwks_cache_ttl_seconds"]; s.Value != "120" || s.Source != "registry.yaml:identity_provider.jwks_cache_ttl_seconds" {
		t.Errorf("jwks_cache_ttl_seconds = %+v, want 120 from registry.yaml:identity_provider.jwks_cache_ttl_seconds", s)
	}
	if s := got["bind"]; s.Value != "127.0.0.1:7070" || s.Source != "PODIUM_BIND" {
		t.Errorf("bind = %+v, want 127.0.0.1:7070 from PODIUM_BIND", s)
	}
}

// Spec: §13.12 — a trust floor from PODIUM_LAYER_TRUST_FLOOR_FILE names the
// variable as its source, over a trust_floor key in registry.yaml.
func TestSettings_TrustFloorFileNamesTheVariable(t *testing.T) {
	unsetServerEnv(t)
	floor := filepath.Join(t.TempDir(), "floor.json")
	if err := os.WriteFile(floor, []byte(`{"mode":"warn"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(layerTrustFloorFileEnv, floor)
	got := loadWithFile(t, "registry:\n  trust_floor:\n    mode: require\n")
	if s := got["layers.trust_floor"]; s.Value != layerTrustFloorFileEnv+" "+floor || s.Source != layerTrustFloorFileEnv {
		t.Errorf("layers.trust_floor = %+v, want the file from %s", s, layerTrustFloorFileEnv)
	}
}

// Spec: §9.1, §13.12 — PODIUM_NO_EMBEDDINGS sets the vector backend and the
// embedding provider to none over the file, and a provider variable set to
// the empty string is the source of the empty value it selects.
func TestSettings_EmbeddingSources(t *testing.T) {
	unsetServerEnv(t)
	t.Setenv("PODIUM_NO_EMBEDDINGS", "true")
	got := loadWithFile(t, "registry:\n  vector_backend:\n    type: pgvector\n  embedding_provider:\n    type: openai\n")
	for _, name := range []string{"vector_backend", "embedding_provider"} {
		if s := got[name]; s.Value != "none" || s.Source != "PODIUM_NO_EMBEDDINGS" {
			t.Errorf("%s = %+v, want none from PODIUM_NO_EMBEDDINGS", name, s)
		}
	}
	unsetServerEnv(t)
	t.Setenv("PODIUM_EMBEDDING_PROVIDER", "")
	got = loadWithFile(t, "registry:\n  bind: 127.0.0.1:9191\n")
	if s := got["embedding_provider"]; s.Value != "" || s.Source != "PODIUM_EMBEDDING_PROVIDER" {
		t.Errorf("embedding_provider = %+v, want the empty value from PODIUM_EMBEDDING_PROVIDER", s)
	}
	if s := got["vector_backend"]; s.Value != "sqlite-vec" || s.Source != "default" {
		t.Errorf("vector_backend = %+v, want sqlite-vec from default", s)
	}
}

// Spec: §6.3.3, §7.3.1, §13.12 — a setting whose zero or empty value selects
// a default shows the value that takes effect. The JWKS cache TTL and the
// user-defined-layer cap showed 0, and the claim names, the token header,
// and the embedding model showed nothing.
func TestSettings_ValuesShowTheEffectiveDefault(t *testing.T) {
	unsetServerEnv(t)
	t.Setenv("PODIUM_CONFIG_FILE", "")
	t.Setenv("PODIUM_OAUTH_JWKS_CACHE_TTL_SECONDS", "0")
	got := settingsByName(LoadConfig().Settings())
	for name, want := range map[string]Setting{
		"identity_provider.jwks_cache_ttl_seconds": {Value: "300", Source: "PODIUM_OAUTH_JWKS_CACHE_TTL_SECONDS"},
		"layers.max_user_layers":                   {Value: "3", Source: "default"},
		"identity_provider.subject_claim":          {Value: "sub", Source: "default"},
		"identity_provider.groups_claim":           {Value: "groups", Source: "default"},
		"identity_provider.token_header":           {Value: "Authorization", Source: "default"},
		"embedding_model":                          {Value: "nomic-embed-text", Source: "default"},
	} {
		if s := got[name]; s.Value != want.Value || s.Source != want.Source {
			t.Errorf("%s = (%q, %q), want (%q, %q)", name, s.Value, s.Source, want.Value, want.Source)
		}
	}
}

// Spec: §13.12 — the embedding model row shows the model the selected
// provider uses: its per-provider variable over embedding_provider.model,
// and the file key over the provider's default.
func TestSettings_EmbeddingModelFollowsTheProvider(t *testing.T) {
	unsetServerEnv(t)
	got := loadWithFile(t, "registry:\n  embedding_provider:\n    type: openai\n    model: text-embedding-3-large\n")
	if s := got["embedding_model"]; s.Value != "text-embedding-3-large" || s.Source != "registry.yaml:embedding_provider.model" {
		t.Errorf("embedding_model = %+v, want the file model", s)
	}
	t.Setenv("PODIUM_OPENAI_MODEL", "text-embedding-ada-002")
	got = loadWithFile(t, "registry:\n  embedding_provider:\n    type: openai\n    model: text-embedding-3-large\n")
	if s := got["embedding_model"]; s.Value != "text-embedding-ada-002" || s.Source != "PODIUM_OPENAI_MODEL" {
		t.Errorf("embedding_model = %+v, want text-embedding-ada-002 from PODIUM_OPENAI_MODEL", s)
	}
	for provider, model := range map[string]string{"voyage": "voyage-3", "cohere": "embed-v4"} {
		got = loadWithFile(t, "registry:\n  embedding_provider:\n    type: "+provider+"\n")
		if s := got["embedding_model"]; s.Value != model || s.Source != "default" {
			t.Errorf("%s embedding_model = %+v, want %s from default", provider, s, model)
		}
	}
	t.Setenv("PODIUM_EMBEDDING_PROVIDER", "none")
	got = loadWithFile(t, "registry:\n  bind: 127.0.0.1:9191\n")
	if s := got["embedding_model"]; s.Value != "" {
		t.Errorf("embedding_model under none = %+v, want empty", s)
	}
}

// Spec: §9.1, §13.12 — on a backend that embeds itself with no explicit
// provider, the registry builds no embedder, so the provider row says so and
// the model row shows the backend's inference model. The rows named the
// per-mode default provider and its model.
func TestSettings_SelfEmbeddingBackendShowsItsModel(t *testing.T) {
	unsetServerEnv(t)
	got := loadWithFile(t, "registry:\n  vector_backend:\n    type: pinecone\n    inference_model: multilingual-e5-large\n")
	if s := got["embedding_provider"]; s.Value != "none (vector backend embeds)" || s.Source != "default" {
		t.Errorf("embedding_provider = %+v, want none (vector backend embeds) from default", s)
	}
	if s := got["embedding_model"]; s.Value != "multilingual-e5-large" || s.Source != "registry.yaml:vector_backend.inference_model" {
		t.Errorf("embedding_model = %+v, want the backend's model from registry.yaml:vector_backend.inference_model", s)
	}

	unsetServerEnv(t)
	t.Setenv("PODIUM_VECTOR_BACKEND", "weaviate-cloud")
	t.Setenv("PODIUM_WEAVIATE_VECTORIZER", "text2vec-weaviate")
	got = settingsByName(LoadConfig().Settings())
	if s := got["embedding_model"]; s.Value != "text2vec-weaviate" || s.Source != "PODIUM_WEAVIATE_VECTORIZER" {
		t.Errorf("embedding_model = %+v, want text2vec-weaviate from PODIUM_WEAVIATE_VECTORIZER", s)
	}

	// An explicit provider overrides the backend's model, so it is built.
	unsetServerEnv(t)
	t.Setenv("PODIUM_EMBEDDING_PROVIDER", "openai")
	got = loadWithFile(t, "registry:\n  vector_backend:\n    type: qdrant-cloud\n    inference_model: qdrant-model\n")
	if s := got["embedding_provider"]; s.Value != "openai" || s.Source != "PODIUM_EMBEDDING_PROVIDER" {
		t.Errorf("embedding_provider = %+v, want openai from PODIUM_EMBEDDING_PROVIDER", s)
	}
	if s := got["embedding_model"]; s.Value != "text-embedding-3-small" {
		t.Errorf("embedding_model = %+v, want the openai default", s)
	}
}

// Spec: §13.12 — a negative or non-integer PODIUM_MAX_USER_LAYERS is treated
// as 0. The row shows the cap that applies marked invalid, and the value is
// reported as a warning. The row showed 3 sourced from the variable with no
// sign that the value was dropped.
func TestSettings_InvalidMaxUserLayersIsMarked(t *testing.T) {
	for raw, want := range map[string]string{
		"-2":  `3 (invalid "-2" treated as 0)`,
		"abc": `3 (invalid "abc" treated as 0)`,
		"5":   "5",
	} {
		unsetServerEnv(t)
		t.Setenv("PODIUM_CONFIG_FILE", "")
		t.Setenv("PODIUM_MAX_USER_LAYERS", raw)
		c := LoadConfig()
		if s := settingsByName(c.Settings())["layers.max_user_layers"]; s.Value != want || s.Source != "PODIUM_MAX_USER_LAYERS" {
			t.Errorf("%q: layers.max_user_layers = %+v, want %q from PODIUM_MAX_USER_LAYERS", raw, s, want)
		}
		warnings := c.SettingWarnings()
		if wantWarn := raw != "5"; wantWarn != (len(warnings) == 1) {
			t.Errorf("%q: warnings = %q", raw, warnings)
		}
	}
}
