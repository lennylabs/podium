package serverboot

import (
	"fmt"
	"math"
	"os"
	"strconv"
	"strings"

	"github.com/lennylabs/podium/internal/duration"
)

// securityEnvs are the server variables whose unset state is less safe than
// a refusal: the identity provider and what verifies it, the tokens and
// secrets that gate a route, the modes that bypass authentication or widen
// a bind, the signing and attestation settings, the webhook secret and
// target allowlist, the audit integrity settings, and the defaults that
// decide what a caller sees. envValue reads a value of white space alone as
// no value, so for these a white-space value would silently relax the
// setting; whiteSpaceErrors refuses it instead. PODIUM_IDP_GROUP_MAPPING
// belongs to the class too, and its own parse refuses a white-space table
// with config.invalid_idp_group_mapping, so it is not listed here.
//
// Spec: §13.12
var securityEnvs = []string{
	"PODIUM_CONFIG_FILE",
	"PODIUM_IDENTITY_PROVIDER",
	"PODIUM_OAUTH_ISSUER",
	"PODIUM_OAUTH_AUDIENCE",
	"PODIUM_OAUTH_TOKEN_HEADER",
	"PODIUM_OAUTH_SUBJECT_CLAIM",
	"PODIUM_OAUTH_GROUPS_CLAIM",
	"PODIUM_OAUTH_JWKS_CACHE_TTL_SECONDS",
	"PODIUM_OAUTH_JWKS_STALE_GRACE_SECONDS",
	"PODIUM_EXPECTED_ORGANIZATION",
	"PODIUM_ACCEPT_UNVERIFIED_EMAIL",
	"PODIUM_IDP_GROUP_MAPPING_STRICT",
	"PODIUM_RUNTIME_KEYS_PATH",
	"PODIUM_TRUSTED_PROXY_SECRET",
	"PODIUM_MULTI_TENANT",
	"PODIUM_SCIM_TOKENS",
	"PODIUM_OPERATOR_TOKEN",
	"PODIUM_METRICS",
	"PODIUM_METRICS_TOKEN",
	"PODIUM_METRICS_ADDR",
	"PODIUM_PUBLIC_MODE",
	"PODIUM_ALLOW_PUBLIC_BIND",
	"PODIUM_ALLOW_IDENTITY_PROVIDER_REMOVAL",
	"PODIUM_WEB_UI_AUTH",
	"PODIUM_WEB_UI_ALLOW_PUBLIC_BIND",
	"PODIUM_WEB_UI_OAUTH_CLIENT_SECRET",
	"PODIUM_WEB_UI_REDIRECT_URI",
	"PODIUM_DEFAULT_LAYER_VISIBILITY",
	"PODIUM_EXPOSE_SCOPE_PREVIEW",
	"PODIUM_ENFORCE_SANDBOX_PROFILE",
	"PODIUM_HOST_SANDBOXES",
	"PODIUM_SIGN",
	"PODIUM_SIGN_KEY_PATH",
	"PODIUM_LAYER_TRUST_DEFAULT",
	"PODIUM_LAYER_TRUST_FLOOR_FILE",
	"PODIUM_LAYER_TRUST_REQUIREMENTS_FILE",
	"PODIUM_ATTESTATION_TRUSTED_ROOT_FILE",
	"PODIUM_ATTESTATION_SIGNED_TIME_ALLOWANCE",
	"PODIUM_ATTESTATION_MAX_BYTES",
	"PODIUM_ATTESTATION_MAX_BUNDLES",
	"PODIUM_SIGSTORE_ROOT_REFRESH",
	"PODIUM_SIGSTORE_ROOT_REFRESH_TIMEOUT",
	"PODIUM_SIGSTORE_ROOT_MAX_AGE",
	"PODIUM_NOTIFICATION_WEBHOOK_SECRET",
	"PODIUM_WEBHOOK_ALLOWED_TARGETS",
	// Unset, notification email is sent without STARTTLS when the relay
	// does not offer it, so a blank value would drop a required STARTTLS.
	"PODIUM_NOTIFICATION_SMTP_TLS",
	"PODIUM_AUDIT_LOG_PATH",
	"PODIUM_AUDIT_HEADERS_FILE",
	"PODIUM_AUDIT_SIGNING_KEY_PATH",
	"PODIUM_AUDIT_TLS_CA_FILE",
	"PODIUM_AUDIT_TLS_CERT_FILE",
	"PODIUM_AUDIT_TLS_KEY_FILE",
	"PODIUM_AUDIT_SCHEMA",
	// A blank profile would run the registry as default under an operator
	// who meant cnsa2; cryptoprofile also refuses the empty string.
	"PODIUM_CRYPTO_PROFILE",
	"PODIUM_PII_REDACTION",
	// The endpoints whose unset default is a public service: a blank value
	// would send the API key and the content to it rather than to the
	// operator's gateway or private endpoint.
	"PODIUM_OPENAI_BASE_URL",
	"PODIUM_PINECONE_CONTROL_PLANE",
	"PODIUM_PINECONE_HOST",
	"PODIUM_S3_ENDPOINT",
	// Unset, the Ollama URL is whatever listens on localhost:11434 of the
	// registry host, which would receive the manifest and query text.
	"PODIUM_OLLAMA_URL",
}

// whiteSpaceErrors are the config.invalid refusals of the security
// variables set to white space alone. It reads the raw value, because
// envValue already reads such a value as unset.
//
// Spec: §13.12
func whiteSpaceErrors() []error {
	var errs []error
	for _, name := range securityEnvs {
		if raw := os.Getenv(name); raw != "" && strings.TrimSpace(raw) == "" {
			errs = append(errs, fmt.Errorf("config.invalid: %s is set to white space alone; it is a security setting, so set a value or unset the variable", name))
		}
	}
	return errs
}

// intEnv is an integer server setting and the range it accepts.
type intEnv struct {
	name     string
	min, max int64
}

// intEnvs are the integer server settings that envInt and envInt64 read.
// Each accepts the range envInt has always applied, from 0 up, apart from
// the SMTP port, which is a port number, and the two vector settings §13.12
// gives as a positive integer. A value outside the range or that
// does not parse refuses the start rather than taking the default.
//
// Spec: §13.12
var intEnvs = []intEnv{
	{"PODIUM_OAUTH_JWKS_CACHE_TTL_SECONDS", 0, math.MaxInt32},
	{"PODIUM_READONLY_PROBE_FAILURES", 0, math.MaxInt32},
	{"PODIUM_READONLY_PROBE_INTERVAL", 0, math.MaxInt32},
	{"PODIUM_PRESIGN_TTL_SECONDS", 0, math.MaxInt32},
	{"PODIUM_MAX_USER_LAYERS", 0, math.MaxInt32},
	{"PODIUM_QUOTA_SEARCH_QPS", 0, math.MaxInt32},
	{"PODIUM_QUOTA_MATERIALIZE_RATE", 0, math.MaxInt32},
	{"PODIUM_QUOTA_AUDIT_VOLUME_PER_DAY", 0, math.MaxInt64},
	{"PODIUM_AUDIT_ANCHOR_INTERVAL_SECONDS", 0, math.MaxInt32},
	{"PODIUM_AUDIT_VERIFY_INTERVAL_SECONDS", 0, math.MaxInt32},
	{"PODIUM_AUDIT_RETENTION_INTERVAL_SECONDS", 0, math.MaxInt32},
	{"PODIUM_AUDIT_RETENTION_MAX_AGE_DAYS", 0, math.MaxInt32},
	{"PODIUM_STORE_RETENTION_INTERVAL_SECONDS", 0, math.MaxInt32},
	{"PODIUM_DEPRECATED_RETENTION_DAYS", 0, math.MaxInt32},
	{"PODIUM_LAYER_RECOVERY_DAYS", 0, math.MaxInt32},
	{"PODIUM_VECTOR_OUTBOX_INTERVAL_SECONDS", 0, math.MaxInt32},
	{"PODIUM_VECTOR_OUTBOX_BATCH", 0, math.MaxInt32},
	{"PODIUM_VECTOR_OUTBOX_LAG_DEPTH", 0, math.MaxInt32},
	{"PODIUM_VECTOR_OUTBOX_LAG_AGE_SECONDS", 0, math.MaxInt32},
	{"PODIUM_VECTOR_REKEY_TIMEOUT_SECONDS", 1, math.MaxInt32},
	{"PODIUM_PGVECTOR_SETUP_TIMEOUT_SECONDS", 1, math.MaxInt32},
	{"PODIUM_VECTOR_SEARCH_MAX_ROWS", 1, math.MaxInt32},
	{"PODIUM_WEBHOOK_MAX_FAILURES", 0, math.MaxInt32},
	{"PODIUM_NOTIFICATION_SMTP_PORT", 0, 65535},
}

// durationEnvs are the duration server settings that envPositiveDuration
// reads. Each takes a Go duration above zero.
//
// Spec: §13.12
var durationEnvs = []string{
	"PODIUM_MIGRATION_OBJECT_READ_TIMEOUT",
	"PODIUM_WEB_UI_AUTH_TRANSACTION_TTL",
	"PODIUM_WEB_UI_OAUTH_EXCHANGE_TIMEOUT",
	"PODIUM_WEBHOOK_ATTEMPT_TIMEOUT",
	"PODIUM_WEBHOOK_POLL_INTERVAL",
}

// intEnvError is the config.invalid refusal of an integer setting whose
// value does not parse, as written, or lies outside its range, or nil.
//
// Spec: §13.12
func intEnvError(e intEnv) error {
	raw := envValue(e.name)
	if raw == "" {
		return nil
	}
	if n, err := strconv.ParseInt(raw, 10, 64); err != nil || n < e.min || n > e.max {
		if e.max == math.MaxInt32 || e.max == math.MaxInt64 {
			return fmt.Errorf("config.invalid: %s must be an integer of %d or more, got %q", e.name, e.min, raw)
		}
		return fmt.Errorf("config.invalid: %s must be an integer from %d to %d, got %q", e.name, e.min, e.max, raw)
	}
	return nil
}

// numericEnvErrors are the refusals of every integer and duration server
// setting that envInt, envInt64, and envPositiveDuration read, and of the
// webhook retry schedule. The settings with their own resolvers, such as
// PODIUM_GIT_FETCH_TIMEOUT, refuse through those.
//
// Spec: §13.12
func numericEnvErrors() []error {
	var errs []error
	for _, e := range intEnvs {
		if err := intEnvError(e); err != nil {
			errs = append(errs, err)
		}
	}
	for _, name := range durationEnvs {
		if raw := envValue(name); raw != "" {
			if d, err := duration.Parse(raw); err != nil || d <= 0 {
				errs = append(errs, fmt.Errorf("config.invalid: %s must be a duration above zero, such as 10s, got %q", name, raw))
			}
		}
	}
	if err := retryBackoffError(envValue("PODIUM_WEBHOOK_RETRY_BACKOFF")); err != nil {
		errs = append(errs, err)
	}
	return errs
}

// retryBackoffError refuses a PODIUM_WEBHOOK_RETRY_BACKOFF entry that is not
// a duration of zero or more, which parseDurationList would drop.
func retryBackoffError(raw string) error {
	for _, p := range splitCSVTrim(raw) {
		if d, err := duration.Parse(p); err != nil || d < 0 {
			return fmt.Errorf("config.invalid: PODIUM_WEBHOOK_RETRY_BACKOFF entries must be durations of zero or more, such as 1s,5s,30s, got %q", raw)
		}
	}
	return nil
}

// intDisplay is the value `podium config show --server` prints for an
// integer setting: the value in effect, or the value as set marked invalid
// when the registry refuses to start with it.
func intDisplay(name, effective string) string {
	for _, e := range intEnvs {
		if e.name == name && intEnvError(e) != nil {
			return envValue(name) + " (invalid)"
		}
	}
	return effective
}

// The reasons a server variable is outside the security class and the
// number rule, for exemptEnvs.
const (
	exemptSafeUnset        = "unset is no less safe than a refused start"
	exemptStorage          = "unset selects local storage, or validate names the missing value of the selected backend; storage decides no admission"
	exemptEmbedding        = "unset selects no embedding provider, the per-mode default, or a missing value that validate names"
	exemptNotification     = "unset sends no notification"
	exemptOwnResolver      = "a number whose own resolver refuses a value it cannot use"
	exemptRefusedElsewhere = "the web UI sign-in guard refuses the start when sign-in is on and the value is missing"
	exemptRequiredEndpoint = "the endpoint of its backend has no default; validate refuses the start when the backend is selected and the value is missing"
	exemptLint             = "the §13.12 exception: podium lint reads the same variable, so a bad value keeps its default and logs a warning"
)

// exemptEnvs are the server variables outside the security class and the
// number rule, each with the reason. Together with securityEnvs, intEnvs,
// durationEnvs, and PODIUM_WEBHOOK_RETRY_BACKOFF they classify every
// variable the registry reads; TestEnvClassification_EveryVariable checks
// that against the source.
//
// Spec: §13.12
var exemptEnvs = map[string]string{
	"PODIUM_LOCK_STALE_AFTER":                    "read by podium sync and podium-mcp; the registry process does not read it",
	"PODIUM_LINT_CONTENT_SIMILARITY":             exemptLint,
	"PODIUM_LINT_DESCRIPTION_SIMILARITY":         exemptLint,
	"PODIUM_LINT_DOMAIN_BODY_WARN_TOKENS":        exemptLint,
	"PODIUM_LINT_MANIFEST_ERROR_TOKENS":          exemptLint,
	"PODIUM_LINT_MIN_DESCRIPTION_CHARS":          exemptLint,
	"PODIUM_LINT_MIN_DESCRIPTION_WORDS":          exemptLint,
	"PODIUM_LINT_PER_FILE_SOFT_CAP_BYTES":        exemptLint,
	"PODIUM_LINT_PER_PACKAGE_SOFT_CAP_BYTES":     exemptLint,
	"PODIUM_LINT_SEMANTIC_NEIGHBORS":             exemptLint,
	"PODIUM_LINT_SEMANTIC_OVERLAP":               exemptLint,
	"PODIUM_LINT_SEMANTIC_REFRESH_INTERVAL":      exemptLint,
	"PODIUM_LINT_SEMANTIC_SIMILARITY":            exemptLint,
	"PODIUM_LINT_SKILL_BODY_WARN_LINES":          exemptLint,
	"PODIUM_LINT_SKILL_BODY_WARN_TOKENS":         exemptLint,
	"PODIUM_LINT_URL_CONCURRENCY":                exemptLint,
	"PODIUM_IDP_GROUP_MAPPING":                   "in the security class; its parse refuses a white-space table with config.invalid_idp_group_mapping",
	"PODIUM_ACCESS_LOG":                          "unset turns the access log on; " + exemptSafeUnset,
	"PODIUM_AUDIT_QUEUE_MAX_BYTES":               "a number that pkg/audit refuses with config.audit_sink_unavailable",
	"PODIUM_AUDIT_SAMPLE_RATES":                  "unset samples nothing, so every audit record is kept",
	"PODIUM_AUDIT_SINK":                          "not read; pkg/audit names it in a refusal",
	"PODIUM_BIND":                                "unset binds the loopback address",
	"PODIUM_BOOTSTRAP_ADMINS":                    "unset grants no admin",
	"PODIUM_OPERATOR_ADMINS":                     "unset grants no operator",
	"PODIUM_INGEST_OFFLINE":                      "unset lints online; " + exemptSafeUnset,
	"PODIUM_LAYER_PATH":                          "unset bootstraps no layer",
	"PODIUM_NO_AUTOSTANDALONE":                   "read as a boolean, so white space reads as false, as before",
	"PODIUM_STANDALONE":                          "read as a boolean; unset does not force standalone mode",
	"PODIUM_OAUTH_AUTHORIZATION_ENDPOINT":        "advertised to clients only; token verification does not read it",
	"PODIUM_PUBLIC_URL":                          "unset advertises http://<bind>",
	"PODIUM_SCIM_STORE_PATH":                     "unset imports no earlier directory file",
	"PODIUM_WEBHOOK_STORE_PATH":                  "not read; a start where it holds a value logs that its receivers are not registered",
	"PODIUM_TRACING":                             "unset exports no traces",
	"PODIUM_WEB_UI":                              "unset serves no web UI",
	"PODIUM_WEB_UI_OAUTH_SCOPES":                 "unset requests the default scope set",
	"PODIUM_WEB_UI_OAUTH_AUTHORIZATION_ENDPOINT": exemptRefusedElsewhere,
	"PODIUM_WEB_UI_OAUTH_CLIENT_ID":              exemptRefusedElsewhere,
	"PODIUM_WEB_UI_OAUTH_TOKEN_ENDPOINT":         exemptRefusedElsewhere,
	"PODIUM_SCIM_MAX_BODY_BYTES":                 exemptOwnResolver,
	"PODIUM_REQUEST_MAX_BODY_BYTES":              exemptOwnResolver,
	"PODIUM_SHUTDOWN_TIMEOUT":                    exemptOwnResolver,
	"PODIUM_REPLICA_NAME":                        exemptOwnResolver,
	"PODIUM_SHUTDOWN_DRAIN_DELAY":                exemptOwnResolver,
	"PODIUM_SESSION_PIN_LIMIT":                   exemptOwnResolver,
	"PODIUM_SESSION_PIN_IDLE_TIMEOUT":            exemptOwnResolver,
	"PODIUM_CRYPTO_EXCEPTIONS":                   "unset or white space lists no exception, the strictest list",
	"PODIUM_CLIENT_MIN_VERSIONS":                 exemptSafeUnset,
	"PODIUM_CLIENT_UPGRADE_MESSAGE":              exemptSafeUnset,
	"PODIUM_CHANGE_EVENT_POLL_INTERVAL":          exemptOwnResolver,
	"PODIUM_CHANGE_EVENT_RETENTION":              exemptOwnResolver,
	"PODIUM_USAGE_FLUSH_INTERVAL":                exemptOwnResolver,
	"PODIUM_AUDIT_VOLUME_FLUSH_INTERVAL":         exemptOwnResolver,
	"PODIUM_USAGE_MAX_CLIENT_KEYS":               exemptOwnResolver,
	"PODIUM_USAGE_RETENTION_DAYS":                exemptOwnResolver,
	"PODIUM_GIT_FETCH_TIMEOUT":                   exemptOwnResolver,
	"PODIUM_GIT_FETCH_DEPTH":                     exemptOwnResolver,
	"PODIUM_NOTIFICATION_PROVIDER":               exemptNotification,
	"PODIUM_NOTIFICATION_SMTP_FROM":              exemptNotification,
	"PODIUM_NOTIFICATION_SMTP_HOST":              exemptNotification,
	"PODIUM_NOTIFICATION_SMTP_PASSWORD":          exemptNotification,
	"PODIUM_NOTIFICATION_SMTP_TO":                exemptNotification,
	"PODIUM_NOTIFICATION_SMTP_USERNAME":          exemptNotification,
	"PODIUM_NOTIFICATION_WEBHOOK_URL":            exemptNotification,
	"PODIUM_FILESYSTEM_ROOT":                     exemptStorage,
	"PODIUM_OBJECT_STORE":                        exemptStorage,
	"PODIUM_POSTGRES_DSN":                        exemptStorage,
	"PODIUM_REGISTRY_STORE":                      exemptStorage,
	"PODIUM_SQLITE_PATH":                         exemptStorage,
	"PODIUM_S3_ACCESS_KEY_ID":                    exemptStorage,
	"PODIUM_S3_BUCKET":                           exemptStorage,
	"PODIUM_S3_FORCE_PATH_STYLE":                 exemptStorage,
	"PODIUM_S3_REGION":                           exemptStorage,
	"PODIUM_S3_SECRET_ACCESS_KEY":                exemptStorage,
	"PODIUM_EMBEDDING_MODEL":                     exemptEmbedding,
	"PODIUM_EMBEDDING_PROVIDER":                  exemptEmbedding,
	"PODIUM_NO_EMBEDDINGS":                       exemptEmbedding,
	"PODIUM_VECTOR_BACKEND":                      exemptEmbedding,
	"PODIUM_PGVECTOR_DSN":                        exemptEmbedding,
	"PODIUM_COHERE_MODEL":                        exemptEmbedding,
	"PODIUM_OLLAMA_MODEL":                        exemptEmbedding,
	"PODIUM_OPENAI_MODEL":                        exemptEmbedding,
	"PODIUM_OPENAI_ORG":                          exemptEmbedding,
	"PODIUM_VOYAGE_MODEL":                        exemptEmbedding,
	"PODIUM_PINECONE_API_KEY":                    exemptEmbedding,
	"PODIUM_PINECONE_INDEX":                      exemptEmbedding,
	"PODIUM_PINECONE_INFERENCE_MODEL":            exemptEmbedding,
	"PODIUM_PINECONE_NAMESPACE":                  exemptEmbedding,
	"PODIUM_QDRANT_API_KEY":                      exemptEmbedding,
	"PODIUM_QDRANT_COLLECTION":                   exemptEmbedding,
	"PODIUM_QDRANT_INFERENCE_MODEL":              exemptEmbedding,
	"PODIUM_QDRANT_URL":                          exemptRequiredEndpoint,
	"PODIUM_WEAVIATE_API_KEY":                    exemptEmbedding,
	"PODIUM_WEAVIATE_COLLECTION":                 exemptEmbedding,
	"PODIUM_WEAVIATE_URL":                        exemptRequiredEndpoint,
	"PODIUM_WEAVIATE_VECTORIZER":                 exemptEmbedding,
}
