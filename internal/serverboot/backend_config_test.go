package serverboot

import (
	"bytes"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// Spec: §13.12 — `${ENV_VAR}` interpolation resolves the brace form only; a
// variable that holds no value is reported missing unless the reference
// carries a `:-` default; a bare `$` survives; a substituted value is not
// searched for further references.
func TestExpandEnvVars(t *testing.T) {
	t.Setenv("PODIUM_TEST_DSN", "postgres://u:p@h/db")
	t.Setenv("PODIUM_TEST_NESTED", "${PODIUM_TEST_DSN}")
	t.Setenv("PODIUM_TEST_BLANK", " \t ")
	cases := []struct {
		in, want string
		missing  []string
	}{
		{"${PODIUM_TEST_DSN}", "postgres://u:p@h/db", nil},
		{"${PODIUM_TEST_UNSET_XYZ}", "", []string{"PODIUM_TEST_UNSET_XYZ"}},
		{"${PODIUM_TEST_BLANK}", "", []string{"PODIUM_TEST_BLANK"}},
		{"${PODIUM_TEST_UNSET_XYZ:-fallback}", "fallback", nil},
		{"${PODIUM_TEST_BLANK:-}", "", nil},
		{"${PODIUM_TEST_DSN:-fallback}", "postgres://u:p@h/db", nil},
		{"p$ssw0rd", "p$ssw0rd", nil}, // bare $ is not the brace form
		{"${PODIUM_TEST_DSN}/${PODIUM_TEST_DSN}", "postgres://u:p@h/db/postgres://u:p@h/db", nil},
		{"${PODIUM_TEST_NESTED}", "${PODIUM_TEST_DSN}", nil}, // single pass
		{"$${PODIUM_TEST_DSN}", "${PODIUM_TEST_DSN}", nil},   // escaped
		{"a$${b", "a${b", nil},                               // escaped, no }
		{"${PODIUM_TEST_DSN}?q=$${X}", "postgres://u:p@h/db?q=${X}", nil},
		{"}{", "}{", nil}, // braces without a reference are text
	}
	for _, c := range cases {
		got, missing, err := expandEnvVars(c.in)
		if err != nil || got != c.want || strings.Join(missing, ",") != strings.Join(c.missing, ",") {
			t.Errorf("expandEnvVars(%q) = (%q, %v, %v), want (%q, %v)", c.in, got, missing, err, c.want, c.missing)
		}
	}
}

// Spec: §13.12 — a `${` that is not `${NAME}`, `${NAME:-default}`, or the
// `$${` escape is a syntax error, and so is a `}` outside a reference in a
// value that holds one. A nested default such as `${A:-${B}}` yielded the
// literal `${B` and a stray `}`, and `${X:-a}b}` yielded `ab}`, both
// accepted.
func TestExpandEnvVars_RefusesUnsupportedForms(t *testing.T) {
	t.Setenv("PODIUM_TEST_B", "b-value")
	for _, in := range []string{
		"${PODIUM_TEST_A:-${PODIUM_TEST_B}}",
		"${PODIUM_TEST_A:-a}b}",
		"${PODIUM_TEST_A-def}",
		"${PODIUM_TEST_A:=def}",
		"${ PODIUM_TEST_A }",
		"${}",
		"${1A}",
		"${PODIUM_TEST_A",
		"prefix ${PODIUM_TEST_A:-x",
	} {
		if got, _, err := expandEnvVars(in); err == nil {
			t.Errorf("expandEnvVars(%q) = %q, want a syntax error", in, got)
		}
	}
}

// Spec: §13.12 — readYAMLConfig refuses an unsupported reference with
// config.invalid naming the file and the line, and quotes no part of the
// value.
func TestReadYAMLConfig_UnsupportedReferenceRefuses(t *testing.T) {
	path := writeConfigFile(t, "registry:\n  store:\n    dsn: \"postgres://s3cret@${PODIUM_TEST_A:=db}\"\n")
	_, err := readYAMLConfig()
	if err == nil || !strings.HasPrefix(err.Error(), "config.invalid: registry configuration "+path+" line 3: ") {
		t.Fatalf("readYAMLConfig = %v, want the line-3 refusal", err)
	}
	if strings.Contains(err.Error(), "s3cret") {
		t.Errorf("the refusal quotes the value: %v", err)
	}
}

// interpolationLayer reads the declared layer of a registry.yaml that holds
// one git layer whose token key is tokenLine.
func interpolationLayer(t *testing.T, tokenLine string) yamlGitSource {
	t.Helper()
	writeConfigFile(t, "registry:\n  layers:\n    - id: team\n      source:\n        git:\n"+
		"          repo: https://git.acme.com/x.git\n          "+tokenLine+"\n          ref: main\n")
	y, err := readYAMLConfig()
	if err != nil {
		t.Fatalf("readYAMLConfig: %v", err)
	}
	if len(y.Layers) != 1 || y.Layers[0].Source.Git == nil {
		t.Fatalf("layers = %+v, want one git layer", y.Layers)
	}
	g := *y.Layers[0].Source.Git
	if g.Ref != "main" {
		t.Fatalf("ref = %q, want main: the substituted token changed the keys that follow it", g.Ref)
	}
	return g
}

// Spec: §13.12 — interpolation runs after parsing and replaces references
// inside scalar values only, so a token holding YAML syntax is stored exactly,
// in the quoted and the unquoted form, and changes no other key.
func TestReadYAMLConfig_InterpolationKeepsTheFileStructure(t *testing.T) {
	tokens := []string{
		"abc #s3cret",
		"ab'cd",
		`ab"cd`,
		"&anch s3cret",
		"*s3cretTail",
		"key: value",
		"line1\nline2",
		"- item",
		"[x, y]",
		"{a: b}",
		"~",
		"null",
	}
	for _, tok := range tokens {
		t.Setenv("PODIUM_TEST_GIT_TOKEN", tok)
		for _, form := range []string{"token: ${PODIUM_TEST_GIT_TOKEN}", "token: '${PODIUM_TEST_GIT_TOKEN}'", `token: "${PODIUM_TEST_GIT_TOKEN}"`} {
			g := interpolationLayer(t, form)
			got, err := declaredToken("team", &g)
			if err != nil || got != tok {
				t.Errorf("%s with %q: token = %q, %v; want the variable's exact value", form, tok, got, err)
			}
		}
	}
}

// Spec: §13.12 — a reference inside a larger value is replaced in place, a
// reference in a mapping key is left as written, an unquoted value takes the
// type its substituted text resolves to, and an empty `:-` default makes an
// unquoted value null and a quoted one empty.
func TestReadYAMLConfig_InterpolationTypesAndKeys(t *testing.T) {
	t.Setenv("PODIUM_TEST_HOST", "db.acme.com")
	t.Setenv("PODIUM_TEST_COUNT", "7")
	t.Setenv("PODIUM_TEST_FLAG", "true")
	t.Setenv("PODIUM_TEST_KEY", "endpoint")
	writeConfigFile(t, `registry:
  store:
    dsn: postgres://alice@${PODIUM_TEST_HOST}:5432/podium
  public_mode: ${PODIUM_TEST_FLAG}
  discovery:
    notable_count: ${PODIUM_TEST_COUNT}
  ${PODIUM_TEST_KEY}: https://wrong.acme.com
`)
	y, err := readYAMLConfig()
	if err != nil {
		t.Fatalf("readYAMLConfig: %v", err)
	}
	if y.Store.DSN != "postgres://alice@db.acme.com:5432/podium" {
		t.Errorf("dsn = %q, want the host substituted in place", y.Store.DSN)
	}
	if y.PublicMode == nil || !*y.PublicMode {
		t.Errorf("public_mode = %v, want true from the substituted boolean", y.PublicMode)
	}
	if y.Discovery.NotableCount != 7 {
		t.Errorf("notable_count = %d, want 7 from the substituted integer", y.Discovery.NotableCount)
	}
	if y.Endpoint != "" {
		t.Errorf("endpoint = %q, want empty: a reference in a key is not replaced", y.Endpoint)
	}

	g := interpolationLayer(t, "token: ${PODIUM_TEST_UNSET_TOKEN:-}")
	if g.Token.Kind != yaml.ScalarNode || g.Token.ShortTag() != "!!null" {
		t.Errorf("unquoted unset token = kind %v tag %s, want a null scalar", g.Token.Kind, g.Token.ShortTag())
	}
	g = interpolationLayer(t, "token: '${PODIUM_TEST_UNSET_TOKEN:-}'")
	if g.Token.ShortTag() != "!!str" || g.Token.Value != "" {
		t.Errorf("quoted unset token = tag %s value %q, want an empty string", g.Token.ShortTag(), g.Token.Value)
	}
	if _, err := declaredToken("team", &g); err == nil {
		t.Error("declaredToken accepted the empty token an empty default yields")
	}
}

// Spec: §13.12 — a `${NAME}` reference whose variable is unset, empty, or
// white space alone refuses the file with config.invalid naming the line and
// the variable, in any key. It expanded to the empty string, so an unset
// IDP_TYPE behind identity_provider.type started a registry with no identity
// provider.
func TestReadYAMLConfig_UnsetReferenceRefuses(t *testing.T) {
	for _, value := range []string{"", " \t "} {
		t.Setenv("PODIUM_TEST_IDP_TYPE", value)
		if value == "" {
			if err := os.Unsetenv("PODIUM_TEST_IDP_TYPE"); err != nil {
				t.Fatal(err)
			}
		}
		writeConfigFile(t, "registry:\n  bind: 127.0.0.1:9191\n  identity_provider:\n    type: \"${PODIUM_TEST_IDP_TYPE}\"\n")
		_, err := readYAMLConfig()
		if err == nil || !strings.HasPrefix(err.Error(), "config.invalid: registry configuration ") ||
			!strings.Contains(err.Error(), "line 4 references ${PODIUM_TEST_IDP_TYPE}, which holds no value") {
			t.Errorf("value %q: readYAMLConfig = %v, want the unset-reference refusal", value, err)
		}
		c := LoadConfig()
		if err := c.validate(); err == nil || !strings.Contains(err.Error(), "${PODIUM_TEST_IDP_TYPE}") {
			t.Errorf("value %q: validate = %v, want the refusal", value, err)
		}
	}
	t.Setenv("PODIUM_TEST_IDP_TYPE", "oidc-jwt")
	writeConfigFile(t, "registry:\n  identity_provider:\n    type: \"${PODIUM_TEST_IDP_TYPE}\"\n")
	if y, err := readYAMLConfig(); err != nil || y.Identity.Type != "oidc-jwt" {
		t.Errorf("set variable: readYAMLConfig = (%+v, %v), want oidc-jwt", y, err)
	}
}

// Spec: §13.12 — a value an alias repeats is substituted once, where its
// anchor defines it, so a variable whose value holds a reference is not
// expanded on the second visit.
func TestReadYAMLConfig_InterpolationExpandsAnAnchorOnce(t *testing.T) {
	t.Setenv("PODIUM_TEST_HOST", "db.acme.com")
	t.Setenv("PODIUM_TEST_INDIRECT", "${PODIUM_TEST_HOST}")
	writeConfigFile(t, `registry:
  store:
    dsn: &dsn ${PODIUM_TEST_INDIRECT}
  object_store:
    endpoint: *dsn
`)
	y, err := readYAMLConfig()
	if err != nil {
		t.Fatalf("readYAMLConfig: %v", err)
	}
	if y.Store.DSN != "${PODIUM_TEST_HOST}" || y.ObjectStore.Endpoint != "${PODIUM_TEST_HOST}" {
		t.Errorf("dsn = %q, endpoint = %q, want the variable's literal value in both", y.Store.DSN, y.ObjectStore.Endpoint)
	}
}

// Spec: §13.12 — an empty registry.yaml configures nothing and is not a
// refusal.
func TestReadYAMLConfig_EmptyFile(t *testing.T) {
	writeConfigFile(t, "")
	y, err := readYAMLConfig()
	if err != nil || y == nil {
		t.Fatalf("readYAMLConfig = %v, %v; want an empty configuration", y, err)
	}
}

// Spec: §13.12 — a registry.yaml
// written as the documented config-file example parses: the top-level
// `registry:` block, ${ENV_VAR} interpolation, section-relative store/object
// keys (`dsn` / `bucket` / `region` / `endpoint`), the vector_backend
// sub-keys, and the identity_provider object all reach the resolved Config.
func TestReadYAMLConfig_SpecExampleNestedBlock(t *testing.T) {
	// Interpolated secret + precedence guards (env unset → yaml is the source).
	clearOverlayEnv(t)
	t.Setenv("PODIUM_TEST_PG_DSN", "postgres://alice:pw@db/podium")
	t.Setenv("PINECONE_API_KEY", "pcn-secret")
	for _, k := range []string{
		"PODIUM_REGISTRY_STORE", "PODIUM_OBJECT_STORE", "PODIUM_VECTOR_BACKEND",
		"PODIUM_S3_REGION", "PODIUM_S3_BUCKET", "PODIUM_PINECONE_API_KEY",
		"PODIUM_PINECONE_INDEX", "PODIUM_PINECONE_NAMESPACE", "PODIUM_IDENTITY_PROVIDER",
		"PODIUM_OAUTH_AUDIENCE", "PODIUM_OAUTH_AUTHORIZATION_ENDPOINT", "PODIUM_OAUTH_ISSUER",
		"PODIUM_PUBLIC_URL",
	} {
		t.Setenv(k, "")
	}
	// §13.12: an empty PODIUM_VECTOR_BACKEND selects no backend over the
	// file, so the variable is unset for the file's type to apply.
	if err := os.Unsetenv("PODIUM_VECTOR_BACKEND"); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "registry.yaml")
	body := []byte(`registry:
  endpoint: https://podium.acme.com
  bind: 0.0.0.0:8080
  store:
    type: postgres
    dsn: ${PODIUM_TEST_PG_DSN}
  object_store:
    type: s3
    bucket: acme-podium
    region: us-west-2
    endpoint: https://minio.acme.com
  vector_backend:
    type: pinecone
    api_key: ${PINECONE_API_KEY}
    index: acme-prod
    namespace: tenant-acme
    inference_model: multilingual-e5-large
  identity_provider:
    type: oidc-jwt
    issuer: https://acme.okta.com/oauth2/default
    audience: https://podium.acme.com
  discovery:
    notable_count: 9
`)
	if err := os.WriteFile(path, body, 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	t.Setenv("PODIUM_CONFIG_FILE", path)
	y, err := readYAMLConfig()
	if err != nil {
		t.Fatalf("readYAMLConfig: %v", err)
	}
	if y == nil {
		t.Fatal("yamlConfig nil; the registry: block did not parse")
	}
	c := &Config{bind: "127.0.0.1:8080", storeType: "sqlite", objectStore: "filesystem"}
	applyYAML(c, y)

	// ${ENV_VAR} interpolation.
	if c.postgresDSN != "postgres://alice:pw@db/podium" {
		t.Errorf("postgresDSN = %q, want interpolated DSN", c.postgresDSN)
	}
	if c.pineconeKey != "pcn-secret" {
		t.Errorf("pineconeKey = %q, want interpolated PINECONE_API_KEY", c.pineconeKey)
	}
	// section-relative store/object keys under registry:.
	if c.publicURL != "https://podium.acme.com" {
		t.Errorf("publicURL = %q, want endpoint value", c.publicURL)
	}
	if c.storeType != "postgres" {
		t.Errorf("storeType = %q, want postgres", c.storeType)
	}
	if c.objectStore != "s3" || c.s3Bucket != "acme-podium" || c.s3Region != "us-west-2" || c.s3Endpoint != "https://minio.acme.com" {
		t.Errorf("object store = {%q %q %q %q}, want s3/acme-podium/us-west-2/https://minio.acme.com",
			c.objectStore, c.s3Bucket, c.s3Region, c.s3Endpoint)
	}
	// vector + identity sub-keys.
	if c.vectorBackend != "pinecone" || c.pineconeIndex != "acme-prod" || c.pineconeNS != "tenant-acme" {
		t.Errorf("vector = {%q index=%q ns=%q}, want pinecone/acme-prod/tenant-acme", c.vectorBackend, c.pineconeIndex, c.pineconeNS)
	}
	if c.vectorInferenceModel != "multilingual-e5-large" {
		t.Errorf("vectorInferenceModel = %q, want multilingual-e5-large", c.vectorInferenceModel)
	}
	if c.identityProvider != "oidc-jwt" || c.oauthIssuer != "https://acme.okta.com/oauth2/default" ||
		strings.Join(c.oauthAudiences, ",") != "https://podium.acme.com" {
		t.Errorf("identity = {%q issuer=%q aud=%q}", c.identityProvider, c.oauthIssuer, strings.Join(c.oauthAudiences, ","))
	}
	// the discovery block under registry: still reaches the defaults.
	if c.discoveryDefaults().NotableCount != 9 {
		t.Errorf("discovery NotableCount = %d, want 9", c.discoveryDefaults().NotableCount)
	}
}

// Spec: §13.12 — embedding_provider.api_key routes to the selected
// provider's key field.
func TestApplyEmbeddingYAML_RoutesAPIKey(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "")
	t.Setenv("VOYAGE_API_KEY", "from-env")
	c := &Config{embeddingProvider: "openai"}
	applyEmbeddingYAML(c, yamlEmbedCfg{Type: "openai", APIKey: "sk-from-yaml"})
	if c.openaiAPIKey != "sk-from-yaml" {
		t.Errorf("openaiAPIKey = %q, want sk-from-yaml", c.openaiAPIKey)
	}
	// An env-set key keeps precedence over the file key.
	c2 := &Config{embeddingProvider: "voyage", voyageAPIKey: "from-env"}
	applyEmbeddingYAML(c2, yamlEmbedCfg{APIKey: "from-yaml"})
	if c2.voyageAPIKey != "from-env" {
		t.Errorf("voyageAPIKey = %q, want from-env (env beats yaml)", c2.voyageAPIKey)
	}
}

// Spec: §13.12 line 347 — a selected backend missing required
// values is a hard startup error naming the missing keys; an unset/none/empty
// selection, an unknown backend, and a fully-supplied backend are not.
func TestValidate_MissingBackendValues(t *testing.T) {
	cases := []struct {
		name    string
		cfg     Config
		wantErr bool
		wantKey string
	}{
		{"s3 without bucket", Config{objectStore: "s3", s3Region: "r"}, true, "PODIUM_S3_BUCKET"},
		// §13.12 marks the region required for s3.
		{"s3 without region", Config{objectStore: "s3", s3Bucket: "b"}, true, "PODIUM_S3_REGION"},
		{"s3 with bucket+region ok", Config{objectStore: "s3", s3Bucket: "b", s3Region: "us-east-1"}, false, ""},
		{"pinecone without key", Config{vectorBackend: "pinecone", pineconeHost: "h"}, true, "PODIUM_PINECONE_API_KEY"},
		{"pinecone key+host ok", Config{vectorBackend: "pinecone", pineconeKey: "k", pineconeHost: "h"}, false, ""},
		{"pinecone key+index ok", Config{vectorBackend: "pinecone", pineconeKey: "k", pineconeIndex: "i"}, false, ""},
		{"pinecone key but no host/index", Config{vectorBackend: "pinecone", pineconeKey: "k"}, true, "PODIUM_PINECONE_INDEX"},
		{"weaviate without url", Config{vectorBackend: "weaviate-cloud", weaviateKey: "k", weaviateColl: "c"}, true, "PODIUM_WEAVIATE_URL"},
		// §13.12 marks the collection required for weaviate-cloud.
		{"weaviate without collection", Config{vectorBackend: "weaviate-cloud", weaviateURL: "u", weaviateKey: "k"}, true, "PODIUM_WEAVIATE_COLLECTION"},
		{"weaviate ok", Config{vectorBackend: "weaviate-cloud", weaviateURL: "u", weaviateKey: "k", weaviateColl: "c"}, false, ""},
		{"qdrant without key", Config{vectorBackend: "qdrant-cloud", qdrantURL: "u", qdrantColl: "c"}, true, "PODIUM_QDRANT_API_KEY"},
		// §13.12 marks the collection required for qdrant-cloud.
		{"qdrant without collection", Config{vectorBackend: "qdrant-cloud", qdrantURL: "u", qdrantKey: "k"}, true, "PODIUM_QDRANT_COLLECTION"},
		{"qdrant ok", Config{vectorBackend: "qdrant-cloud", qdrantURL: "u", qdrantKey: "k", qdrantColl: "c"}, false, ""},
		{"openai without key", Config{embeddingProvider: "openai"}, true, "OPENAI_API_KEY"},
		{"openai ok", Config{embeddingProvider: "openai", openaiAPIKey: "sk"}, false, ""},
		// §13.12: a self-embedding backend makes the embedding
		// provider optional, so a missing embedder key is not an error (the
		// provider here is the inherited default, not an explicit override).
		{"self-embedding makes embedder optional", Config{vectorBackend: "pinecone", pineconeKey: "k", pineconeHost: "h", vectorInferenceModel: "m", embeddingProvider: "openai"}, false, ""},
		// §9.1 / §4.7: an explicit EmbeddingProvider override on a
		// self-embedding backend is built, so its missing key is a hard error.
		{"self-embedding explicit override needs key", Config{vectorBackend: "pinecone", pineconeKey: "k", pineconeHost: "h", vectorInferenceModel: "m", embeddingProvider: "openai", embeddingProviderExplicit: true}, true, "OPENAI_API_KEY"},
		// §9.1 / §4.7: the override with its key present starts.
		{"self-embedding explicit override with key ok", Config{vectorBackend: "pinecone", pineconeKey: "k", pineconeHost: "h", vectorInferenceModel: "m", embeddingProvider: "openai", openaiAPIKey: "sk", embeddingProviderExplicit: true}, false, ""},
		// §9.1 / §13.12: a storage-only backend cannot self-embed even
		// with a stray *_INFERENCE_MODEL set, so the embedder key stays required
		// and a missing key is named even though an inference model is present.
		{"storage-only with stray inference model still needs key", Config{vectorBackend: "pgvector", pgvectorDSN: "dsn", vectorInferenceModel: "stray", embeddingProvider: "openai"}, true, "OPENAI_API_KEY"},
		{"unknown vector backend is not a missing-value error", Config{vectorBackend: "nope"}, false, ""},
		{"empty embedding provider is intentional disable", Config{embeddingProvider: ""}, false, ""},
		{"none selections", Config{vectorBackend: "none", objectStore: "none"}, false, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.cfg.validate()
			if tc.wantErr && err == nil {
				t.Fatalf("validate() = nil, want error naming %s", tc.wantKey)
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("validate() = %v, want nil", err)
			}
			if tc.wantErr && !strings.Contains(err.Error(), tc.wantKey) {
				t.Errorf("validate() error %q does not name %s", err, tc.wantKey)
			}
		})
	}
}

// Spec: §13.10 / §13.12 — endpoint-registered layers default to
// `public` in a standalone deployment (no identity provider) and `private`
// once an identity provider gates access; an explicit value wins.
func TestLoadConfig_StandaloneDefaultVisibility(t *testing.T) {
	t.Setenv("PODIUM_CONFIG_FILE", filepath.Join(t.TempDir(), "missing.yaml"))

	t.Run("standalone (no idp) defaults public", func(t *testing.T) {
		t.Setenv("PODIUM_IDENTITY_PROVIDER", "")
		t.Setenv("PODIUM_DEFAULT_LAYER_VISIBILITY", "")
		if got := LoadConfig().defaultLayerVisibility; got != "public" {
			t.Errorf("defaultLayerVisibility = %q, want public", got)
		}
	})
	t.Run("with idp defaults private", func(t *testing.T) {
		t.Setenv("PODIUM_IDENTITY_PROVIDER", "injected-session-token")
		t.Setenv("PODIUM_DEFAULT_LAYER_VISIBILITY", "")
		if got := LoadConfig().defaultLayerVisibility; got != "private" {
			t.Errorf("defaultLayerVisibility = %q, want private", got)
		}
	})
	t.Run("explicit env wins in standalone", func(t *testing.T) {
		t.Setenv("PODIUM_IDENTITY_PROVIDER", "")
		t.Setenv("PODIUM_DEFAULT_LAYER_VISIBILITY", "organization")
		if got := LoadConfig().defaultLayerVisibility; got != "organization" {
			t.Errorf("defaultLayerVisibility = %q, want organization", got)
		}
	})
}

// Spec: §13.12 — the undocumented `memory` store/vector backends
// stay accepted but log a non-durable warning so an operator is not surprised.
func TestOpenStore_MemoryWarns(t *testing.T) {
	var buf bytes.Buffer
	old := log.Writer()
	log.SetOutput(&buf)
	defer log.SetOutput(old)
	st, err := openStore(&Config{storeType: "memory"})
	if err != nil || st == nil {
		t.Fatalf("openStore(memory) = (%v, %v), want a store", st, err)
	}
	if !strings.Contains(buf.String(), "non-durable") {
		t.Errorf("expected a non-durable warning, got: %q", buf.String())
	}
}

func TestOpenVectorBackend_MemoryWarns(t *testing.T) {
	var buf bytes.Buffer
	old := log.Writer()
	log.SetOutput(&buf)
	defer log.SetOutput(old)
	v, err := openVectorBackend(&Config{vectorBackend: "memory"}, 8)
	if err != nil || v == nil {
		t.Fatalf("openVectorBackend(memory) = (%v, %v), want a backend", v, err)
	}
	if !strings.Contains(buf.String(), "non-durable") {
		t.Errorf("expected a non-durable warning, got: %q", buf.String())
	}
}
