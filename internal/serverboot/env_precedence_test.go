package serverboot

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lennylabs/podium/pkg/objectstore"
)

// precedenceCase is one setting that both a variable and a registry.yaml key
// set. fileWant is the value the file gives, set is a value of the variable
// that the overlay used to discard because it leaves the field at its zero
// value or equals a value the file then replaced, and setWant is what that
// variable resolves to.
type precedenceCase struct {
	env       string
	yaml      string
	got       func(*Config) string
	fileWant  string
	set       string
	setWant   string
	emptyWins bool // the empty string is a value of this variable (§13.12)
}

func precedenceCases() []precedenceCase {
	return []precedenceCase{
		{env: "PODIUM_BIND", yaml: "bind: 127.0.0.1:9191", got: func(c *Config) string { return c.bind }, fileWant: "127.0.0.1:9191", set: "127.0.0.1:7070", setWant: "127.0.0.1:7070"},
		{env: "PODIUM_PUBLIC_URL", yaml: "endpoint: https://podium.acme.com", got: func(c *Config) string { return c.publicURL }, fileWant: "https://podium.acme.com", set: "https://env.acme.com", setWant: "https://env.acme.com"},
		{env: "PODIUM_PUBLIC_MODE", yaml: "public_mode: true", got: func(c *Config) string { return boolStr(c.publicMode) }, fileWant: "true", set: "false", setWant: "false"},
		{env: "PODIUM_IDENTITY_PROVIDER", yaml: "identity_provider:\n    type: oidc-jwt", got: func(c *Config) string { return c.identityProvider }, fileWant: "oidc-jwt", set: "trusted-headers", setWant: "trusted-headers"},
		{env: "PODIUM_OAUTH_AUDIENCE", yaml: "identity_provider:\n    audience: https://a.acme.com", got: func(c *Config) string { return strings.Join(c.oauthAudiences, ",") }, fileWant: "https://a.acme.com", set: "https://b.acme.com", setWant: "https://b.acme.com"},
		{env: "PODIUM_OAUTH_AUTHORIZATION_ENDPOINT", yaml: "identity_provider:\n    authorization_endpoint: https://idp.acme.com/a", got: func(c *Config) string { return c.oauthAuthorizationEndpoint }, fileWant: "https://idp.acme.com/a", set: "https://idp.acme.com/b", setWant: "https://idp.acme.com/b"},
		{env: "PODIUM_OAUTH_ISSUER", yaml: "identity_provider:\n    issuer: https://idp.acme.com", got: func(c *Config) string { return c.oauthIssuer }, fileWant: "https://idp.acme.com", set: "https://idp.globex.com", setWant: "https://idp.globex.com"},
		{env: "PODIUM_OAUTH_TOKEN_HEADER", yaml: "identity_provider:\n    token_header: X-File", got: func(c *Config) string { return c.oauthTokenHeader }, fileWant: "X-File", set: "X-Env", setWant: "X-Env"},
		{env: "PODIUM_OAUTH_SUBJECT_CLAIM", yaml: "identity_provider:\n    subject_claim: upn", got: func(c *Config) string { return c.oauthSubjectClaim }, fileWant: "upn", set: "oid", setWant: "oid"},
		{env: "PODIUM_OAUTH_GROUPS_CLAIM", yaml: "identity_provider:\n    groups_claim: roles", got: func(c *Config) string { return c.oauthGroupsClaim }, fileWant: "roles", set: "teams", setWant: "teams"},
		{env: "PODIUM_ACCEPT_UNVERIFIED_EMAIL", yaml: "identity_provider:\n    accept_unverified_email: true", got: func(c *Config) string { return boolStr(c.acceptUnverifiedEmail) }, fileWant: "true", set: "false", setWant: "false"},
		{env: "PODIUM_EXPECTED_ORGANIZATION", yaml: "identity_provider:\n    expected_organization: acme", got: func(c *Config) string { return c.expectedOrganization }, fileWant: "acme", set: "globex", setWant: "globex"},
		{env: "PODIUM_OAUTH_JWKS_CACHE_TTL_SECONDS", yaml: "identity_provider:\n    jwks_cache_ttl_seconds: 600", got: func(c *Config) string { return intStr(c.oauthJWKSCacheTTLSeconds) }, fileWant: "600", set: "0", setWant: "0"},
		{env: "PODIUM_OAUTH_JWKS_STALE_GRACE_SECONDS", yaml: "identity_provider:\n    jwks_stale_grace_seconds: 60", got: func(c *Config) string { return c.jwksStaleGrace.display() }, fileWant: "60", set: "0", setWant: "0"},
		{env: "PODIUM_REGISTRY_STORE", yaml: "store:\n    type: postgres", got: func(c *Config) string { return c.storeType }, fileWant: "postgres", set: "sqlite", setWant: "sqlite"},
		{env: "PODIUM_SQLITE_PATH", yaml: "store:\n    sqlite_path: /srv/file.db", got: func(c *Config) string { return c.sqlitePath }, fileWant: "/srv/file.db", set: "/srv/env.db", setWant: "/srv/env.db"},
		{env: "PODIUM_POSTGRES_DSN", yaml: "store:\n    dsn: postgres://file/podium", got: func(c *Config) string { return c.postgresDSN }, fileWant: "postgres://file/podium", set: "postgres://env/podium", setWant: "postgres://env/podium"},
		{env: "PODIUM_OBJECT_STORE", yaml: "object_store:\n    type: s3", got: func(c *Config) string { return c.objectStore }, fileWant: "s3", set: "filesystem", setWant: "filesystem"},
		{env: "PODIUM_FILESYSTEM_ROOT", yaml: "object_store:\n    filesystem_root: /srv/file", got: func(c *Config) string { return c.filesystemRoot }, fileWant: "/srv/file", set: "/srv/env", setWant: "/srv/env"},
		{env: "PODIUM_S3_ENDPOINT", yaml: "object_store:\n    endpoint: https://file.s3", got: func(c *Config) string { return c.s3Endpoint }, fileWant: "https://file.s3", set: "https://env.s3", setWant: "https://env.s3"},
		{env: "PODIUM_S3_BUCKET", yaml: "object_store:\n    bucket: file-bucket", got: func(c *Config) string { return c.s3Bucket }, fileWant: "file-bucket", set: "env-bucket", setWant: "env-bucket"},
		{env: "PODIUM_S3_REGION", yaml: "object_store:\n    region: eu-west-1", got: func(c *Config) string { return c.s3Region }, fileWant: "eu-west-1", set: "us-east-2", setWant: "us-east-2"},
		{env: "PODIUM_S3_FORCE_PATH_STYLE", yaml: "object_store:\n    force_path_style: true", got: func(c *Config) string { return boolStr(c.s3ForcePathStyle) }, fileWant: "true", set: "false", setWant: "false"},
		{env: "PODIUM_S3_ACCESS_KEY_ID", yaml: "object_store:\n    access_key_id: file-key", got: func(c *Config) string { return c.s3AccessKey }, fileWant: "file-key", set: "env-key", setWant: "env-key"},
		{env: "PODIUM_S3_SECRET_ACCESS_KEY", yaml: "object_store:\n    secret_access_key: file-secret", got: func(c *Config) string { return c.s3SecretKey }, fileWant: "file-secret", set: "env-secret", setWant: "env-secret"},
		{env: "PODIUM_PRESIGN_TTL_SECONDS", yaml: "object_store:\n    presign_ttl_seconds: 600", got: func(c *Config) string { return c.presignTTL.String() }, fileWant: "10m0s", set: "0", setWant: objectstore.DefaultPresignTTL.String()},
		{env: "PODIUM_VECTOR_BACKEND", yaml: "vector_backend:\n    type: pgvector", got: func(c *Config) string { return c.vectorBackend }, fileWant: "pgvector", set: "sqlite-vec", setWant: "sqlite-vec", emptyWins: true},
		{env: "PODIUM_PINECONE_API_KEY", yaml: "vector_backend:\n    type: pinecone\n    api_key: file-key", got: func(c *Config) string { return c.pineconeKey }, fileWant: "file-key", set: "env-key", setWant: "env-key"},
		{env: "PODIUM_PINECONE_INDEX", yaml: "vector_backend:\n    type: pinecone\n    index: file-index", got: func(c *Config) string { return c.pineconeIndex }, fileWant: "file-index", set: "env-index", setWant: "env-index"},
		{env: "PODIUM_PINECONE_NAMESPACE", yaml: "vector_backend:\n    type: pinecone\n    namespace: file-ns", got: func(c *Config) string { return c.pineconeNS }, fileWant: "file-ns", set: "env-ns", setWant: "env-ns"},
		{env: "PODIUM_PINECONE_HOST", yaml: "vector_backend:\n    type: pinecone\n    host: https://file.pinecone", got: func(c *Config) string { return c.pineconeHost }, fileWant: "https://file.pinecone", set: "https://env.pinecone", setWant: "https://env.pinecone"},
		{env: "PODIUM_PINECONE_INFERENCE_MODEL", yaml: "vector_backend:\n    type: pinecone\n    inference_model: file-model", got: func(c *Config) string { return c.vectorInferenceModel }, fileWant: "file-model", set: "env-model", setWant: "env-model"},
		{env: "PODIUM_WEAVIATE_VECTORIZER", yaml: "vector_backend:\n    type: weaviate-cloud\n    inference_model: file-vectorizer", got: func(c *Config) string { return c.vectorInferenceModel }, fileWant: "file-vectorizer", set: "env-vectorizer", setWant: "env-vectorizer"},
		{env: "PODIUM_QDRANT_INFERENCE_MODEL", yaml: "vector_backend:\n    type: qdrant-cloud\n    inference_model: file-model", got: func(c *Config) string { return c.vectorInferenceModel }, fileWant: "file-model", set: "env-model", setWant: "env-model"},
		{env: "PODIUM_WEAVIATE_API_KEY", yaml: "vector_backend:\n    type: weaviate-cloud\n    api_key: file-key", got: func(c *Config) string { return c.weaviateKey }, fileWant: "file-key", set: "env-key", setWant: "env-key"},
		{env: "PODIUM_WEAVIATE_COLLECTION", yaml: "vector_backend:\n    type: weaviate-cloud\n    collection: File", got: func(c *Config) string { return c.weaviateColl }, fileWant: "File", set: "Env", setWant: "Env"},
		{env: "PODIUM_WEAVIATE_URL", yaml: "vector_backend:\n    type: weaviate-cloud\n    url: https://file.weaviate", got: func(c *Config) string { return c.weaviateURL }, fileWant: "https://file.weaviate", set: "https://env.weaviate", setWant: "https://env.weaviate"},
		{env: "PODIUM_QDRANT_API_KEY", yaml: "vector_backend:\n    type: qdrant-cloud\n    api_key: file-key", got: func(c *Config) string { return c.qdrantKey }, fileWant: "file-key", set: "env-key", setWant: "env-key"},
		{env: "PODIUM_QDRANT_COLLECTION", yaml: "vector_backend:\n    type: qdrant-cloud\n    collection: file", got: func(c *Config) string { return c.qdrantColl }, fileWant: "file", set: "env", setWant: "env"},
		{env: "PODIUM_QDRANT_URL", yaml: "vector_backend:\n    type: qdrant-cloud\n    url: https://file.qdrant", got: func(c *Config) string { return c.qdrantURL }, fileWant: "https://file.qdrant", set: "https://env.qdrant", setWant: "https://env.qdrant"},
		{env: "PODIUM_EMBEDDING_PROVIDER", yaml: "embedding_provider:\n    type: openai", got: func(c *Config) string { return c.embeddingProvider }, fileWant: "openai", set: "voyage", setWant: "voyage", emptyWins: true},
		{env: "PODIUM_EMBEDDING_MODEL", yaml: "embedding_provider:\n    model: file-model", got: func(c *Config) string { return c.embeddingModel }, fileWant: "file-model", set: "env-model", setWant: "env-model"},
		{env: "OPENAI_API_KEY", yaml: "embedding_provider:\n    type: openai\n    api_key: file-key", got: func(c *Config) string { return c.openaiAPIKey }, fileWant: "file-key", set: "env-key", setWant: "env-key"},
		{env: "PODIUM_OPENAI_BASE_URL", yaml: "embedding_provider:\n    type: openai\n    base_url: https://file.openai", got: func(c *Config) string { return c.openaiBaseURL }, fileWant: "https://file.openai", set: "https://env.openai", setWant: "https://env.openai"},
		{env: "PODIUM_OPENAI_ORG", yaml: "embedding_provider:\n    type: openai\n    org: file-org", got: func(c *Config) string { return c.openaiOrg }, fileWant: "file-org", set: "env-org", setWant: "env-org"},
		{env: "VOYAGE_API_KEY", yaml: "embedding_provider:\n    type: voyage\n    api_key: file-key", got: func(c *Config) string { return c.voyageAPIKey }, fileWant: "file-key", set: "env-key", setWant: "env-key"},
		{env: "COHERE_API_KEY", yaml: "embedding_provider:\n    type: cohere\n    api_key: file-key", got: func(c *Config) string { return c.cohereAPIKey }, fileWant: "file-key", set: "env-key", setWant: "env-key"},
		{env: "PODIUM_OLLAMA_URL", yaml: "embedding_provider:\n    type: ollama\n    url: http://file:11434", got: func(c *Config) string { return c.ollamaURL }, fileWant: "http://file:11434", set: "http://env:11434", setWant: "http://env:11434"},
		{env: "PODIUM_DEFAULT_LAYER_VISIBILITY", yaml: "default_layer_visibility: organization", got: func(c *Config) string { return c.defaultLayerVisibility }, fileWant: "organization", set: "private", setWant: "private"},
		{env: "PODIUM_LAYER_PATH", yaml: "layer_path: /srv/file-layers", got: func(c *Config) string { return c.layerPath }, fileWant: "/srv/file-layers", set: "/srv/env-layers", setWant: "/srv/env-layers"},
		{env: "PODIUM_EXPOSE_SCOPE_PREVIEW", yaml: "tenant:\n    expose_scope_preview: false", got: func(c *Config) string { return boolStr(c.exposeScopePreview == nil || *c.exposeScopePreview) }, fileWant: "false", set: "true", setWant: "true"},
		{env: "PODIUM_PII_REDACTION", yaml: "pii_redaction:\n    enabled: false", got: func(c *Config) string { return boolStr(c.piiRedaction.Active()) }, fileWant: "false", set: "true", setWant: "true"},
		{env: "PODIUM_READONLY_PROBE_FAILURES", yaml: "read_only:\n    probe_failures: 7", got: func(c *Config) string { return intStr(c.readOnlyProbeFailures) }, fileWant: "7", set: "0", setWant: "0"},
		{env: "PODIUM_READONLY_PROBE_INTERVAL", yaml: "read_only:\n    probe_interval_seconds: 10", got: func(c *Config) string { return intStr(c.readOnlyProbeInterval) }, fileWant: "10", set: "0", setWant: "5"},
		{env: "PODIUM_GIT_FETCH_TIMEOUT", yaml: "git_fetch_timeout: 2m", got: func(c *Config) string { return c.gitFetch.display() }, fileWant: "2m0s", set: "30s", setWant: "30s"},
		{env: "PODIUM_GIT_FETCH_DEPTH", yaml: "git_fetch_depth: 32", got: func(c *Config) string { return c.gitFetchDepth.display() }, fileWant: "32", set: "4", setWant: "4"},
	}
}

func loadPrecedence(t *testing.T, yaml string) *Config {
	t.Helper()
	path := filepath.Join(t.TempDir(), "registry.yaml")
	if err := os.WriteFile(path, []byte("registry:\n  "+yaml+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PODIUM_CONFIG_FILE", path)
	c := LoadConfig()
	if err := c.ConfigFileError(); err != nil {
		t.Fatalf("config file: %v", err)
	}
	return c
}

// Spec: §13.12 — CLI flag > env var > config file. A variable that holds a
// value wins over its config-file key whatever the value. The file replaced
// a variable whose value left its field at the zero value, such as
// PODIUM_OAUTH_JWKS_CACHE_TTL_SECONDS=0 against a file 600 and
// PODIUM_READONLY_PROBE_INTERVAL=0 against a file 10.
func TestLoadConfig_SetVariableBeatsTheFile(t *testing.T) {
	for _, tc := range precedenceCases() {
		t.Run(tc.env, func(t *testing.T) {
			unsetServerEnv(t)
			if got := tc.got(loadPrecedence(t, tc.yaml)); got != tc.fileWant {
				t.Fatalf("unset %s: got %q, want the file value %q", tc.env, got, tc.fileWant)
			}
			t.Setenv(tc.env, tc.set)
			if got := tc.got(loadPrecedence(t, tc.yaml)); got != tc.setWant {
				t.Errorf("%s=%q: got %q, want %q over the file value %q", tc.env, tc.set, got, tc.setWant, tc.fileWant)
			}
		})
	}
}

// Spec: §13.12 — a variable set to the empty string, or to white space
// alone, counts as unset and the config-file key applies, except
// PODIUM_EMBEDDING_PROVIDER and PODIUM_VECTOR_BACKEND, whose empty or
// white-space value selects no provider and no backend. An empty PODIUM_EMBEDDING_PROVIDER
// with a file `type: openai` sent manifest text to OpenAI.
func TestLoadConfig_EmptyVariable(t *testing.T) {
	for _, tc := range precedenceCases() {
		t.Run(tc.env, func(t *testing.T) {
			for _, v := range []string{"", "  "} {
				unsetServerEnv(t)
				t.Setenv(tc.env, v)
				want := tc.fileWant
				if tc.emptyWins {
					want = ""
				}
				if got := tc.got(loadPrecedence(t, tc.yaml)); got != want {
					t.Errorf("%s=%q: got %q, want %q", tc.env, v, got, want)
				}
			}
		})
	}
}

// Spec: §13.12 — `podium config show --server` reports the empty
// PODIUM_EMBEDDING_PROVIDER as the source of the empty provider, and the
// registry opens no embedder.
func TestLoadConfig_EmptyEmbeddingProviderOpensNoEmbedder(t *testing.T) {
	unsetServerEnv(t)
	t.Setenv("PODIUM_EMBEDDING_PROVIDER", "")
	c := loadPrecedence(t, "embedding_provider:\n    type: openai\n    api_key: sk-acme")
	if s := settingsByName(c.Settings())["embedding_provider"]; s.Value != "" || s.Source != "PODIUM_EMBEDDING_PROVIDER" {
		t.Errorf("embedding_provider = %+v, want the empty value from PODIUM_EMBEDDING_PROVIDER", s)
	}
	emb, err := openEmbedder(c)
	if err != nil || emb != nil {
		t.Errorf("openEmbedder = (%v, %v), want no embedder", emb, err)
	}
}

// clearOverlayEnv leaves every variable that a registry.yaml key backs
// without a value, so a test that applies a file reads the file whatever
// the environment exports, such as the PODIUM_POSTGRES_DSN and PODIUM_S3_*
// a CI job sets. The two variables whose empty value is a choice are unset.
func clearOverlayEnv(t *testing.T) {
	t.Helper()
	for _, tc := range precedenceCases() {
		t.Setenv(tc.env, "")
		if tc.emptyWins {
			if err := os.Unsetenv(tc.env); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// Spec: §13.12 — a value of white space alone is no value for a server
// setting outside the security class, with or without a config-file key.
// Without a file key, PODIUM_BIND and PODIUM_REGISTRY_STORE kept the white
// space.
func TestEnvValue_WhiteSpaceIsUnsetWithoutAFile(t *testing.T) {
	unsetServerEnv(t)
	t.Setenv("PODIUM_CONFIG_FILE", "")
	for _, name := range []string{"PODIUM_BIND", "PODIUM_REGISTRY_STORE", "PODIUM_OBJECT_STORE", "PODIUM_OLLAMA_URL"} {
		t.Setenv(name, " \t ")
	}
	c := LoadConfig()
	if err := c.validate(); err != nil {
		t.Fatalf("validate = %v, want the start a configuration without the variables makes", err)
	}
	for name, got := range map[string]string{
		"bind":       c.bind,
		"store":      c.storeType,
		"object":     c.objectStore,
		"ollama url": c.ollamaURL,
	} {
		want := map[string]string{
			"bind": "127.0.0.1:8080", "store": "sqlite", "object": "filesystem", "ollama url": "http://localhost:11434",
		}[name]
		if got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
	if got := envValue("PODIUM_BIND"); got != "" {
		t.Errorf("envValue of white space = %q, want empty", got)
	}
	t.Setenv("PODIUM_BIND", " 0.0.0.0:9090 ")
	if got := envValue("PODIUM_BIND"); got != " 0.0.0.0:9090 " {
		t.Errorf("envValue = %q, want the value as written", got)
	}
}

// Spec: §13.12 — an integer or duration server variable that does not parse
// or lies outside its range refuses the start with config.invalid naming the
// variable. Such a value took the setting's default, or was treated as 0.
func TestLoadConfig_InvalidNumberRefusesStart(t *testing.T) {
	rows := map[string]string{
		"PODIUM_OAUTH_JWKS_CACHE_TTL_SECONDS": "identity_provider.jwks_cache_ttl_seconds",
		"PODIUM_READONLY_PROBE_FAILURES":      "read_only.probe_failures",
		"PODIUM_READONLY_PROBE_INTERVAL":      "read_only.probe_interval_seconds",
		"PODIUM_MAX_USER_LAYERS":              "layers.max_user_layers",
	}
	type invalid struct{ name, raw string }
	var cases []invalid
	for _, e := range intEnvs {
		for _, raw := range []string{"abc", "-1", "1.5"} {
			cases = append(cases, invalid{e.name, raw})
		}
	}
	cases = append(cases, invalid{"PODIUM_NOTIFICATION_SMTP_PORT", "65536"})
	for _, name := range durationEnvs {
		cases = append(cases, invalid{name, "soon"}, invalid{name, "0s"})
	}
	cases = append(cases, invalid{"PODIUM_WEBHOOK_RETRY_BACKOFF", "1s,soon"}, invalid{"PODIUM_WEBHOOK_RETRY_BACKOFF", "-1s"})
	for _, tc := range cases {
		unsetServerEnv(t)
		t.Setenv(tc.name, tc.raw)
		c := loadPrecedence(t, "identity_provider:\n    jwks_cache_ttl_seconds: 600\n  read_only:\n    probe_failures: 7\n    probe_interval_seconds: 10\n  object_store:\n    presign_ttl_seconds: 600")
		want := "config.invalid: " + tc.name + " "
		if err := c.validate(); err == nil || !strings.HasPrefix(err.Error(), want) {
			t.Errorf("%s=%q: validate = %v, want %q", tc.name, tc.raw, err, want)
		}
		found := false
		for _, err := range c.SettingErrors() {
			found = found || strings.HasPrefix(err.Error(), want)
		}
		if !found {
			t.Errorf("%s=%q: SettingErrors lacks the refusal", tc.name, tc.raw)
		}
		if row := rows[tc.name]; row != "" {
			if s := settingsByName(c.Settings())[row]; s.Value != tc.raw+" (invalid)" || s.Source != tc.name {
				t.Errorf("%s=%q: %s = %+v, want the value marked invalid from %s", tc.name, tc.raw, row, s, tc.name)
			}
		}
	}
	// A value in range starts.
	unsetServerEnv(t)
	t.Setenv("PODIUM_CONFIG_FILE", "")
	t.Setenv("PODIUM_NOTIFICATION_SMTP_PORT", "587")
	t.Setenv("PODIUM_WEBHOOK_RETRY_BACKOFF", "0s,5s")
	if err := LoadConfig().validate(); err != nil {
		t.Errorf("validate = %v, want nil for values in range", err)
	}
}

// Spec: §13.12 — a security variable set to white space alone refuses the
// start with config.invalid naming it, because reading it as unset would
// relax the setting: PODIUM_IDENTITY_PROVIDER=" " started with no identity
// provider and PODIUM_METRICS_TOKEN=" " served /metrics without a token.
func TestLoadConfig_WhiteSpaceSecurityVariableRefusesStart(t *testing.T) {
	for _, name := range securityEnvs {
		unsetServerEnv(t)
		t.Setenv("PODIUM_CONFIG_FILE", "")
		t.Setenv(name, " \t ")
		c := LoadConfig()
		want := "config.invalid: " + name + " is set to white space alone"
		if err := c.validate(); err == nil || !strings.HasPrefix(err.Error(), want) {
			t.Errorf("%s: validate = %v, want %q", name, err, want)
		}
		found := false
		for _, err := range c.SettingErrors() {
			found = found || strings.HasPrefix(err.Error(), want)
		}
		if !found {
			t.Errorf("%s: SettingErrors lacks the refusal", name)
		}
	}
	// The empty string is still unset.
	unsetServerEnv(t)
	t.Setenv("PODIUM_CONFIG_FILE", "")
	t.Setenv("PODIUM_IDENTITY_PROVIDER", "")
	if err := LoadConfig().validate(); err != nil {
		t.Errorf("validate with an empty PODIUM_IDENTITY_PROVIDER = %v, want nil", err)
	}
}
