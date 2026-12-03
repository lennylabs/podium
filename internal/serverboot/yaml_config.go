package serverboot

import (
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/lennylabs/podium/internal/yamlsafe"
	"github.com/lennylabs/podium/pkg/audit"
	"github.com/lennylabs/podium/pkg/identity"
	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/registry/ingest"
)

// fileConfig is the top-level registry.yaml document. §13.12 nests every
// server-side key under a single `registry:` mapping, so the parser reads
// into this wrapper and hands callers the unwrapped Registry block.
// spec: §13.12 (config file format example).
type fileConfig struct {
	Registry yamlConfig `yaml:"registry"`
}

// yamlConfig mirrors the §13.12 `registry:` block. Each field is optional;
// loadConfig overlays a non-empty value on top of the env-derived default so
// env-var precedence remains (env beats yaml beats hardcoded default).
type yamlConfig struct {
	// Endpoint is the §13.12 `endpoint:` public-facing registry URL; it maps
	// to PODIUM_PUBLIC_URL (the presigned-URL / advertised base).
	Endpoint    string          `yaml:"endpoint,omitempty"`
	Bind        string          `yaml:"bind,omitempty"`
	PublicMode  *bool           `yaml:"public_mode,omitempty"`
	Identity    yamlIdentityCfg `yaml:"identity_provider,omitempty"`
	Store       yamlStoreCfg    `yaml:"store,omitempty"`
	ObjectStore yamlObjectCfg   `yaml:"object_store,omitempty"`
	Vector      yamlVectorCfg   `yaml:"vector_backend,omitempty"`
	Embedding   yamlEmbedCfg    `yaml:"embedding_provider,omitempty"`
	Discovery   yamlDiscovery   `yaml:"discovery,omitempty"`
	// Layers is the §4.6 per-tenant admin-defined layer list. Each entry
	// declares an id, a single source (git or local), and a visibility
	// block. Seeded into store.LayerConfig rows at startup.
	Layers []yamlLayerEntry `yaml:"layers,omitempty"`
	// LayerPath is the §13.10 standalone bootstrap path (a single
	// filesystem-registry root). Mirrors the PODIUM_LAYER_PATH env var and
	// the --layer-path flag; env wins per the standard precedence.
	LayerPath string `yaml:"layer_path,omitempty"`
	// DefaultLayerVisibility is the §4.6 fallback visibility for a layer
	// registered or declared without an explicit visibility block. Mirrors
	// PODIUM_DEFAULT_LAYER_VISIBILITY.
	DefaultLayerVisibility string `yaml:"default_layer_visibility,omitempty"`
	// GitFetchTimeout is the §13.12 deadline of one Git snapshot, as a Go
	// duration. Mirrors PODIUM_GIT_FETCH_TIMEOUT; env wins. LoadConfig
	// resolves and validates it rather than applyYAML, because the default
	// and the refusal apply when no file is read as well.
	GitFetchTimeout string `yaml:"git_fetch_timeout,omitempty"`
	// GitFetchDepth is the §13.12 starting depth of each call of the Git
	// source, an integer from 1 to 2147483646. Mirrors PODIUM_GIT_FETCH_DEPTH;
	// env wins. LoadConfig resolves and validates it, as it does
	// GitFetchTimeout.
	GitFetchDepth string `yaml:"git_fetch_depth,omitempty"`
	// Sigstore is the §13.12 `sigstore:` block: the §4.7.11 instances
	// besides public-good. LoadConfig resolves and validates it.
	Sigstore yamlSigstore `yaml:"sigstore,omitempty"`
	ReadOnly yamlReadOnly `yaml:"read_only,omitempty"`
	// Tenant is the §3.5 per-tenant config block (currently the
	// scope-preview gate). Config-file-only with an env override.
	Tenant yamlTenant `yaml:"tenant,omitempty"`
	// PIIRedaction is the §8.2 query-text scrub config (enable toggle and
	// custom patterns). Default-on when absent; PODIUM_PII_REDACTION wins.
	PIIRedaction audit.PIIRedactionConfig `yaml:"pii_redaction,omitempty"`
	// FreezeWindows is the §4.7.2 org-level freeze list. Each window blocks
	// the named operations for [start, end); ingest in an active window is
	// rejected as ingest.frozen unless the manual reingest path passes
	// break-glass. Config-file-only.
	FreezeWindows []yamlFreezeWindow `yaml:"freeze_windows,omitempty"`
	// TrustFloor is the §13.12 trust_floor key: the §4.7.11 trust floor of
	// a single-tenant registry. It is kept as a node, so LoadConfig refuses a
	// key the floor does not define. PODIUM_LAYER_TRUST_FLOOR_FILE wins.
	TrustFloor yaml.Node `yaml:"trust_floor,omitempty"`
	// ClientMinVersions is the §13.12 client_min_versions key: the §7.2.3
	// operator minimum of each client name. It is kept as a node, so
	// resolveClientFloor refuses a value that is not a string.
	// PODIUM_CLIENT_MIN_VERSIONS replaces it whole.
	ClientMinVersions yaml.Node `yaml:"client_min_versions,omitempty"`
	// ClientUpgradeMessage is the §13.12 client_upgrade_message key, the
	// §7.2.3 refusal message. PODIUM_CLIENT_UPGRADE_MESSAGE wins.
	ClientUpgradeMessage string `yaml:"client_upgrade_message,omitempty"`
}

// yamlFreezeWindow is one §4.7.2 freeze window in the `freeze_windows:` list.
type yamlFreezeWindow struct {
	Name           string    `yaml:"name"`
	Start          time.Time `yaml:"start"`
	End            time.Time `yaml:"end"`
	Blocks         []string  `yaml:"blocks,omitempty"`
	BreakGlassRole string    `yaml:"break_glass_role,omitempty"`
}

// yamlTenant mirrors the §3.5 `tenant:` block. ExposeScopePreview is
// tri-state (nil = default true) so an explicit false survives.
type yamlTenant struct {
	ExposeScopePreview *bool `yaml:"expose_scope_preview,omitempty"`
}

// yamlIdentityCfg mirrors the §13.12 `identity_provider:` mapping. The block is
// an object keyed by `type` plus the provider-specific keys below, so a scalar
// does not unmarshal here.
type yamlIdentityCfg struct {
	// AcceptUnverifiedEmail is the §4.6 / §13.12 unverified-email opt-out.
	// It is tri-state so an explicit false in the file is distinguishable
	// from an absent key, although both leave the default.
	AcceptUnverifiedEmail *bool        `yaml:"accept_unverified_email,omitempty"`
	Type                  string       `yaml:"type,omitempty"`
	Audience              audienceList `yaml:"audience,omitempty"`
	AuthorizationEndpoint string       `yaml:"authorization_endpoint,omitempty"`
	ExpectedOrganization  string       `yaml:"expected_organization,omitempty"` // §6.3.3 single-tenant organization restriction
	// §6.3.3 / §13.12 oidc-jwt keys.
	Issuer              string `yaml:"issuer,omitempty"`
	TokenHeader         string `yaml:"token_header,omitempty"`
	SubjectClaim        string `yaml:"subject_claim,omitempty"`
	GroupsClaim         string `yaml:"groups_claim,omitempty"`
	JWKSCacheTTLSeconds int    `yaml:"jwks_cache_ttl_seconds,omitempty"`
	// JWKSStaleGraceSeconds is read as text and resolved by
	// resolveJWKSStaleGrace, so a value such as 5m is refused with a
	// config.invalid that names the key, and an explicit 0 survives.
	JWKSStaleGraceSeconds string `yaml:"jwks_stale_grace_seconds,omitempty"`
}

// audienceList is the §13.12 identity_provider.audience value, resolved into
// the §6.3.3 accepted-audience set. The key accepts a scalar naming one
// audience and a sequence naming several.
//
// The custom decoder is required rather than stylistic. A plain []string field
// rejects the scalar form with a type error, readYAMLConfig turns it into a
// config.invalid error, and validate refuses the start, so every registry
// whose registry.yaml writes `audience: https://podium.acme.com` would fail
// to start.
type audienceList []string

// UnmarshalYAML decodes identity_provider.audience from a scalar or a
// sequence. A scalar is one audience verbatim and is never split on a
// separator, because the comma-separated form belongs to
// PODIUM_OAUTH_AUDIENCE alone. A sequence contributes one entry per element.
// Both arms normalize through identity.NormalizeAudiences, so entries are
// trimmed, blanks are dropped, and duplicates collapse keeping the first
// occurrence. A YAML null decodes to the empty string and is dropped, which
// leaves the set empty for the startup guard to refuse rather than failing the
// decode and discarding the config file. Any other node is a decode error
// naming the key and the YAML tag the operator wrote, because that error is
// reported through the single warning line that discards the config file.
func (a *audienceList) UnmarshalYAML(node *yaml.Node) error {
	switch node.Kind {
	case yaml.ScalarNode:
		var s string
		if err := yamlsafe.Decode(node, &s); err != nil {
			return fmt.Errorf("identity_provider.audience: %w", err)
		}
		*a = identity.NormalizeAudiences([]string{s})
		return nil
	case yaml.SequenceNode:
		var many []string
		if err := yamlsafe.Decode(node, &many); err != nil {
			return fmt.Errorf("identity_provider.audience: %w", err)
		}
		*a = identity.NormalizeAudiences(many)
		return nil
	default:
		return fmt.Errorf("identity_provider.audience: want a string or a list of strings, got %s", node.Tag)
	}
}

// yamlStoreCfg mirrors the §13.12 `store:` block. The DSN key is `dsn`
// (section-relative, per the config example) rather than `postgres_dsn`.
type yamlStoreCfg struct {
	Type       string `yaml:"type,omitempty"`
	SQLitePath string `yaml:"sqlite_path,omitempty"`
	DSN        string `yaml:"dsn,omitempty"`
}

// yamlObjectCfg mirrors the §13.12 `object_store:` block. The keys are
// section-relative (`bucket`, `region`, `endpoint`) per the config example
// rather than the `s3_`-prefixed env-var forms.
type yamlObjectCfg struct {
	Type           string `yaml:"type,omitempty"`
	FilesystemRoot string `yaml:"filesystem_root,omitempty"`
	Endpoint       string `yaml:"endpoint,omitempty"`
	Bucket         string `yaml:"bucket,omitempty"`
	Region         string `yaml:"region,omitempty"`
	// ForcePathStyle mirrors §13.12 PODIUM_S3_FORCE_PATH_STYLE as a
	// config-file key (snake-cased under the section per spec line 343).
	ForcePathStyle bool `yaml:"force_path_style,omitempty"`
	// AccessKeyID / SecretAccessKey mirror §13.12 PODIUM_S3_ACCESS_KEY_ID /
	// PODIUM_S3_SECRET_ACCESS_KEY: static S3 credentials so an
	// operator can configure them entirely in registry.yaml (typically via
	// ${ENV_VAR} interpolation) rather than only as env vars.
	AccessKeyID     string `yaml:"access_key_id,omitempty"`
	SecretAccessKey string `yaml:"secret_access_key,omitempty"`
	// PresignTTLSeconds mirrors §13.12 PODIUM_PRESIGN_TTL_SECONDS.
	PresignTTLSeconds int `yaml:"presign_ttl_seconds,omitempty"`
}

// yamlVectorCfg mirrors the §13.12 `vector_backend:` block. Beyond `type`,
// the config example carries the per-backend sub-keys api_key / index /
// namespace / inference_model; applyYAML routes them to the
// selected backend's config fields.
type yamlVectorCfg struct {
	Type           string `yaml:"type,omitempty"`
	APIKey         string `yaml:"api_key,omitempty"`
	Index          string `yaml:"index,omitempty"`
	Namespace      string `yaml:"namespace,omitempty"`
	InferenceModel string `yaml:"inference_model,omitempty"`
	// Collection is the §13.12 weaviate-cloud / qdrant-cloud collection name,
	// required for those backends. Routed by applyVectorYAML.
	Collection string `yaml:"collection,omitempty"`
	// Host mirrors §13.12 PODIUM_PINECONE_HOST and URL mirrors
	// PODIUM_WEAVIATE_URL / PODIUM_QDRANT_URL, so a managed backend
	// that marks the host/URL required can be configured entirely in
	// registry.yaml. applyVectorYAML routes them to the selected backend.
	Host string `yaml:"host,omitempty"`
	URL  string `yaml:"url,omitempty"`
}

// yamlEmbedCfg mirrors the §13.12 `embedding_provider:` block. The selector
// key is `type` (matching the config example) rather than `provider`, and the
// block carries an `api_key`.
type yamlEmbedCfg struct {
	Type   string `yaml:"type,omitempty"`
	APIKey string `yaml:"api_key,omitempty"`
	Model  string `yaml:"model,omitempty"`
	// BaseURL mirrors §13.12 PODIUM_OPENAI_BASE_URL, Org mirrors
	// PODIUM_OPENAI_ORG, and URL mirrors PODIUM_OLLAMA_URL.
	// applyEmbeddingYAML routes them to the selected provider.
	BaseURL string `yaml:"base_url,omitempty"`
	Org     string `yaml:"org,omitempty"`
	URL     string `yaml:"url,omitempty"`
}

// yamlDiscovery mirrors the §13.12 tenant-scope `discovery:` block. The
// pointer fields distinguish "unset" (leave the package default) from an
// explicit value, including the explicit false the gates need.
type yamlDiscovery struct {
	MaxDepth                int   `yaml:"max_depth,omitempty"`
	NotableCount            int   `yaml:"notable_count,omitempty"`
	FoldBelowArtifacts      int   `yaml:"fold_below_artifacts,omitempty"`
	FoldPassthroughChains   *bool `yaml:"fold_passthrough_chains,omitempty"`
	TargetResponseTokens    int   `yaml:"target_response_tokens,omitempty"`
	AllowPerDomainOverrides *bool `yaml:"allow_per_domain_overrides,omitempty"`
}

// yamlLayerEntry is one admin-defined layer in the §4.6 `layers:` list.
type yamlLayerEntry struct {
	ID         string              `yaml:"id"`
	Source     yamlLayerSource     `yaml:"source"`
	Visibility yamlLayerVisibility `yaml:"visibility,omitempty"`
	// TrustMode, TrustRequirements, TrustRequireTypes, and TrustLayerRoot are
	// the §4.7.11 layer trust policy, in the form of the §7.3.1 layer object
	// members of those names. TrustRequirements is a node so
	// declaredTrustRequirements can refuse an unknown key with its line.
	TrustMode         string    `yaml:"trust_mode,omitempty"`
	TrustRequirements yaml.Node `yaml:"trust_requirements,omitempty"`
	TrustRequireTypes []string  `yaml:"trust_require_types,omitempty"`
	TrustLayerRoot    string    `yaml:"trust_layer_root,omitempty"`
	// trustKeyErr records a misspelled trust key UnmarshalYAML found.
	trustKeyErr error
}

// UnmarshalYAML decodes a layer entry and records a key that reads as a
// trust policy member and is none, such as trust-mode or trust_mod, which
// declaredTrustPolicy refuses with config.invalid_layer_trust, so a
// misspelled policy key aborts the start instead of leaving the layer at the
// default mode. Every other key keeps the decode's reading.
//
// Spec: §7.3.1 (Layer trust policy)
func (e *yamlLayerEntry) UnmarshalYAML(value *yaml.Node) error {
	type plain yamlLayerEntry
	if err := yamlsafe.Decode(value, (*plain)(e)); err != nil {
		return err
	}
	keys, err := entryKeys(resolveAlias(value), 0)
	if err != nil {
		e.trustKeyErr = fmt.Errorf("%w (line %d)", err, value.Line)
		return nil
	}
	for _, key := range keys {
		if layer.IsTrustLikeName(key.Value) && !slices.Contains(layer.TrustMemberNames, key.Value) {
			e.trustKeyErr = fmt.Errorf("the key %q (line %d) is not a trust policy member; the members are %s",
				key.Value, key.Line, strings.Join(layer.TrustMemberNames, ", "))
			break
		}
	}
	return nil
}

// maxMergeDepth bounds the merge keys entryKeys follows, so a document that
// nests merges deeply cannot recurse without limit. yaml.v3 refuses an
// alias cycle before this runs. A deeper chain refuses the entry, because
// the decode applies merged keys at any depth and a key past the bound
// would otherwise escape the trust-prefix rule.
const maxMergeDepth = 16

// entryKeys returns the keys of a mapping node, including the keys it takes
// through a merge key (<<), whose value is a mapping, an alias of one, or a
// sequence of them. The trust-prefix rule reads merged keys, because the
// decode applies them as if written in place. A merge chain deeper than
// maxMergeDepth returns an error.
//
// Spec: §7.3.1 (Layer trust policy)
func entryKeys(m *yaml.Node, depth int) ([]*yaml.Node, error) {
	if m == nil || m.Kind != yaml.MappingNode {
		return nil, nil
	}
	if depth > maxMergeDepth {
		return nil, fmt.Errorf("the layer entry nests merge keys (<<) more than %d deep", maxMergeDepth)
	}
	var keys []*yaml.Node
	for i := 0; i+1 < len(m.Content); i += 2 {
		key, val := m.Content[i], resolveAlias(m.Content[i+1])
		if key.Value != "<<" {
			keys = append(keys, key)
			continue
		}
		sources := []*yaml.Node{val}
		if val.Kind == yaml.SequenceNode {
			sources = val.Content
		}
		for _, src := range sources {
			merged, err := entryKeys(resolveAlias(src), depth+1)
			if err != nil {
				return nil, err
			}
			keys = append(keys, merged...)
		}
	}
	return keys, nil
}

// yamlLayerSource is the §4.6 `source:` block. Exactly one of git or
// local is expected; bootstrap rejects an entry that sets neither or both.
type yamlLayerSource struct {
	Git   *yamlGitSource   `yaml:"git,omitempty"`
	Local *yamlLocalSource `yaml:"local,omitempty"`
}

type yamlGitSource struct {
	Repo string `yaml:"repo"`
	Ref  string `yaml:"ref,omitempty"`
	Root string `yaml:"root,omitempty"`
	// ForcePushPolicy is the §7.3.1 per-layer force-push handling:
	// "" / "tolerant" preserve prior commits and emit
	// layer.history_rewritten; "strict" rejects a rewritten history.
	ForcePushPolicy string `yaml:"force_push_policy,omitempty"`
	// GitProvider names the §9.1 GitProvider whose signature scheme
	// verifies the layer's inbound webhook deliveries. It is the setter
	// for a declared layer, because the boot reconcile re-seeds every
	// declared entry from this file on each start. An omitted key
	// re-seeds the empty string, which resolves to "github" at the point
	// of use.
	GitProvider string `yaml:"git_provider,omitempty"`
	// Username is the §7.3.1 repository credential's username, under the
	// rules of the repo_username member. It is written as the provider
	// issues it and is never percent-encoded.
	Username string `yaml:"username,omitempty"`
	// Token is the §7.3.1 repository credential's token, under the rules of
	// the repo_token member. It is meant to be written as ${ENV_VAR}, which
	// interpolateScalars substitutes inside the parsed value, and it is never
	// percent-encoded. It is a yaml.Node because an unset variable in an
	// unquoted value leaves `token:` with a null value: yaml.v3 skips a
	// custom unmarshaler on a null node but sets a yaml.Node field, so a
	// present null stays apart from an absent key, which a string field
	// cannot tell apart.
	Token yaml.Node `yaml:"token,omitempty"`
}

type yamlLocalSource struct {
	Path string `yaml:"path"`
}

// yamlLayerVisibility is the §4.6 `visibility:` block.
type yamlLayerVisibility struct {
	Public       bool     `yaml:"public,omitempty"`
	Organization bool     `yaml:"organization,omitempty"`
	Groups       []string `yaml:"groups,omitempty"`
	Users        []string `yaml:"users,omitempty"`
}

type yamlReadOnly struct {
	ProbeFailures int `yaml:"probe_failures,omitempty"`
	ProbeInterval int `yaml:"probe_interval_seconds,omitempty"`
}

// envRefName matches the variable name of a §13.12 reference.
var envRefName = regexp.MustCompile(`\A[A-Za-z_][A-Za-z0-9_]*\z`)

// referenceSyntaxError reports a `${` that is not a §13.12 reference form.
// The message describes the form and quotes nothing of the value, which can
// hold a secret.
type referenceSyntaxError string

func (e referenceSyntaxError) Error() string { return string(e) }

// expandEnvVars resolves the §13.12 references in one scalar value in a
// single left-to-right pass:
//
//   - `${NAME}` is the value of NAME. A variable that holds no value, being
//     unset, empty, or white space alone, is reported missing, because a key
//     it leaves empty would configure nothing: a blank IDP_TYPE behind
//     `identity_provider.type` would start a registry with no identity
//     provider.
//   - `${NAME:-default}` is the value of NAME, or the default text when NAME
//     holds no value. The default is literal and may be empty; it cannot hold
//     `${`, so a nested reference is refused rather than read as text.
//   - `$${` is a literal `${`.
//
// Any other `${`, such as `${X-def}`, `${X:=def}`, `${ X }`, or one without
// its `}`, is a syntax error, and so is a `}` outside a reference in a value
// that holds a reference, which is how `${X:-a}b}` and `${A:-${B}}` would
// otherwise end early and leave the rest as text. A substituted value is
// not scanned again.
//
// Spec: §13.12
func expandEnvVars(value string) (string, []string, error) {
	var b strings.Builder
	var missing []string
	refs, strayBrace := 0, false
	for i := 0; i < len(value); {
		switch {
		case strings.HasPrefix(value[i:], "$${"):
			// The escaped text runs to its own }, which is literal too, so
			// `$${NAME}` reads as `${NAME}` beside a reference.
			b.WriteString("${")
			i += 3
			if end := strings.IndexByte(value[i:], '}'); end >= 0 {
				b.WriteString(value[i : i+end+1])
				i += end + 1
			}
		case strings.HasPrefix(value[i:], "${"):
			end := strings.IndexByte(value[i+2:], '}')
			if end < 0 {
				return "", nil, referenceSyntaxError("a ${ reference has no closing }")
			}
			v, name, err := resolveReference(value[i+2 : i+2+end])
			if err != nil {
				return "", nil, err
			}
			if name != "" {
				missing = append(missing, name)
			}
			b.WriteString(v)
			refs++
			i += end + 3
		default:
			if value[i] == '}' {
				strayBrace = true
			}
			b.WriteByte(value[i])
			i++
		}
	}
	if refs > 0 && strayBrace {
		return "", nil, referenceSyntaxError("a } outside a reference in a value that holds a ${ reference; a default cannot hold a reference or a }")
	}
	return b.String(), missing, nil
}

// resolveReference resolves the body of one `${...}` reference, the text
// between `${` and the first `}`. It returns the substituted text, the name
// of a variable that holds no value and has no default, or a syntax error.
//
// Spec: §13.12
func resolveReference(body string) (string, string, error) {
	name, def, hasDefault := strings.Cut(body, ":-")
	if !envRefName.MatchString(name) {
		return "", "", referenceSyntaxError("a ${ reference is not of the form ${NAME} or ${NAME:-default}")
	}
	if hasDefault && strings.Contains(def, "${") {
		return "", "", referenceSyntaxError("a ${NAME:-default} default holds a ${ reference, which is not supported")
	}
	if v := envValue(name); v != "" {
		return v, "", nil
	}
	if hasDefault {
		return def, "", nil
	}
	return "", name, nil
}

// unsetReferenceError is the config.invalid refusal of a `${NAME}` reference
// whose variable holds no value. It names the file, the line, and the
// variable, and no value, since there is none.
//
// Spec: §13.12
type unsetReferenceError struct {
	line int
	name string
}

func (e unsetReferenceError) Error() string {
	return fmt.Sprintf("line %d references ${%s}, which holds no value; set %s, or write ${%s:-default} for a value that may be absent", e.line, e.name, e.name, e.name)
}

// interpolateScalars applies expandEnvVars to every scalar value under n,
// after the file has been parsed, so a substituted value cannot change the
// file's structure. Substituting into the raw text before parsing let a
// secret holding YAML syntax rewrite the document: `abc #s3cret` stored
// `abc`, a leading `*` read as an alias, and a `'` ended a single-quoted
// scalar early. Mapping keys keep their text, and an alias node is skipped
// because the node it names is visited where it is defined, so no value is
// expanded twice. It returns the first reference that holds no value.
//
// Spec: §13.12
func interpolateScalars(n *yaml.Node) error {
	switch n.Kind {
	case yaml.DocumentNode, yaml.SequenceNode:
		for _, c := range n.Content {
			if err := interpolateScalars(c); err != nil {
				return err
			}
		}
	case yaml.MappingNode:
		for i := 1; i < len(n.Content); i += 2 {
			if err := interpolateScalars(n.Content[i]); err != nil {
				return err
			}
		}
	case yaml.ScalarNode:
		return interpolateScalar(n)
	}
	return nil
}

// interpolateScalar expands the references in one scalar node. A quoted,
// block, or explicitly tagged scalar keeps its tag, so it stays a string. A
// plain scalar is resolved again from its new text, as if that text had been
// written unquoted, so `${PORT}` can still set an integer key; a non-empty
// result that would resolve to null is kept a string, so a value such as `~`
// is never read as an absent one. An empty plain result, which only a
// default such as `${NAME:-}` can produce, resolves to null, as an empty
// unquoted value does.
//
// Spec: §13.12
func interpolateScalar(n *yaml.Node) error {
	expanded, missing, err := expandEnvVars(n.Value)
	if err != nil {
		return fmt.Errorf("line %d: %w", n.Line, err)
	}
	if len(missing) > 0 {
		return unsetReferenceError{line: n.Line, name: missing[0]}
	}
	if expanded == n.Value {
		return nil
	}
	n.Value = expanded
	if n.Style&(yaml.TaggedStyle|yaml.DoubleQuotedStyle|yaml.SingleQuotedStyle|yaml.LiteralStyle|yaml.FoldedStyle) != 0 {
		return nil
	}
	n.Tag = ""
	if expanded != "" && n.ShortTag() == "!!null" {
		n.Tag = "!!str"
	}
	return nil
}

// readYAMLConfig loads ~/.podium/registry.yaml (or PODIUM_CONFIG_FILE
// override), parses it, resolves §13.12 ${ENV_VAR} interpolation inside the
// parsed scalar values, and unwraps the top-level `registry:` block. Missing
// file returns (nil, nil). A file that exists but cannot be read or does not
// decode returns a config.invalid error, which validate refuses the start
// with.
func readYAMLConfig() (*yamlConfig, error) {
	path := registryYAMLPath()
	if path == "" {
		return nil, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, configFileReadError(path, err)
	}
	var doc yaml.Node
	if err := yamlsafe.Unmarshal(data, &doc); err != nil {
		return nil, configFileParseError(path, err)
	}
	var out fileConfig
	if doc.Kind == 0 {
		// An empty file holds no document and configures nothing.
		return &out.Registry, nil
	}
	if err := interpolateScalars(&doc); err != nil {
		return nil, fmt.Errorf("config.invalid: registry configuration %s %w", path, err)
	}
	if err := yamlsafe.Decode(&doc, &out); err != nil {
		return nil, configFileParseError(path, err)
	}
	return &out.Registry, nil
}

// registryYAMLPath is the registry.yaml the registry reads: the file
// PODIUM_CONFIG_FILE names, or ~/.podium/registry.yaml. It is empty when the
// variable is unset and the home directory cannot be resolved.
func registryYAMLPath() string {
	if path := envValue("PODIUM_CONFIG_FILE"); path != "" {
		return path
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return home + "/.podium/registry.yaml"
}

// configFileReadError is the refusal for a registry.yaml that exists but
// cannot be read. It carries the operating system's reason, such as
// "permission denied", which holds no file content.
//
// Spec: §13.12
func configFileReadError(path string, err error) error {
	var pathErr *os.PathError
	if errors.As(err, &pathErr) {
		err = pathErr.Err
	}
	return fmt.Errorf("config.invalid: registry configuration %s cannot be read: %w", path, err)
}

// yamlErrorLine finds the line number the YAML parser reports at the start of
// its message: "yaml: line N: ..." for a syntax error and "yaml: unmarshal
// errors:\n  line N: ..." for a type error. Only that prefix is matched, so
// no digit from the quoted remainder is read.
var yamlErrorLine = regexp.MustCompile(`\Ayaml: (?:unmarshal errors:\n\s*)?line (\d+):`)

// configFileParseError is the refusal for a registry.yaml that does not
// decode. It names the file and the line the parser reports, and quotes no
// other part of the parser's message: a type error quotes the value it could
// not decode, and that value can be a secret written in the file or one
// ${ENV_VAR} interpolation substituted.
//
// Spec: §13.12
func configFileParseError(path string, err error) error {
	if m := yamlErrorLine.FindStringSubmatch(err.Error()); m != nil {
		return fmt.Errorf("config.invalid: registry configuration %s does not parse at line %s", path, m[1])
	}
	return fmt.Errorf("config.invalid: registry configuration %s does not parse", path)
}

// applyYAML overlays values from the YAML config onto c. Env-set
// fields keep precedence; YAML fills in missing values only.
func applyYAML(c *Config, y *yamlConfig) {
	if y == nil {
		return
	}
	// §13.12 precedence (env beats config file): consult PODIUM_BIND directly
	// rather than comparing c.bind against the loopback default literal. An
	// operator who sets PODIUM_BIND=127.0.0.1:8080 explicitly (a value that
	// happens to equal the default) keeps it; the config-file bind only fills
	// an unset env var. The --bind flag also routes through
	// PODIUM_BIND (cmd/podium/serve.go), so the flag still wins over the file.
	if envUnset("PODIUM_BIND") && y.Bind != "" {
		c.bind = y.Bind
		c.setFromFile("bind", "bind")
	}
	// §13.12 endpoint: the advertised public URL (PODIUM_PUBLIC_URL). It is
	// defaulted to http://<bind> later in LoadConfig only when still empty.
	if envUnset("PODIUM_PUBLIC_URL") && y.Endpoint != "" {
		c.publicURL = y.Endpoint
	}
	if y.PublicMode != nil && envUnset("PODIUM_PUBLIC_MODE") {
		c.publicMode = *y.PublicMode
		c.setFromFile("public_mode", "public_mode")
	}
	applyIdentityYAML(c, y.Identity)
	// §13.12: the environment value wins, and resolveJWKSStaleGrace carries
	// an invalid file value as a refusal naming the key.
	if y.Identity.JWKSStaleGraceSeconds != "" {
		c.jwksStaleGrace = resolveJWKSStaleGrace(envValue(jwksStaleGraceEnv), y.Identity.JWKSStaleGraceSeconds)
	}
	applyStoreYAML(c, y.Store, y.ObjectStore)
	if envAbsent("PODIUM_VECTOR_BACKEND") && y.Vector.Type != "" {
		c.vectorBackend = y.Vector.Type
		c.setFromFile("vector_backend", "vector_backend.type")
	}
	applyVectorYAML(c, y.Vector)
	if envAbsent("PODIUM_EMBEDDING_PROVIDER") && y.Embedding.Type != "" {
		c.embeddingProvider = y.Embedding.Type
		c.setFromFile("embedding_provider", "embedding_provider.type")
	}
	if envUnset("PODIUM_EMBEDDING_MODEL") && y.Embedding.Model != "" {
		c.embeddingModel = y.Embedding.Model
		c.setFromFile("embedding_model", "embedding_provider.model")
	}
	applyEmbeddingYAML(c, y.Embedding)
	if envUnset("PODIUM_DEFAULT_LAYER_VISIBILITY") && y.DefaultLayerVisibility != "" {
		c.defaultLayerVisibility = y.DefaultLayerVisibility
		c.setFromFile("layers.default_visibility", "default_layer_visibility")
	}
	if envUnset("PODIUM_LAYER_PATH") && y.LayerPath != "" {
		c.layerPath = y.LayerPath
		c.setFromFile("layers.path", "layer_path")
	}
	// §4.6 declarative layer list is config-file-only (no env equivalent),
	// so it overlays directly when present.
	if len(y.Layers) > 0 {
		c.declaredLayers = y.Layers
	}
	// §13.12 / §4.5.5 tenant discovery block is config-file-only, so it
	// overlays directly. AllowPerDomainOverrides is tri-state (nil =
	// default true); the others are zero-means-unset in resolveKnobs.
	c.discovery = y.Discovery
	c.allowPerDomainOverrides = y.Discovery.AllowPerDomainOverrides
	// §3.5 scope-preview gate: env (PODIUM_EXPOSE_SCOPE_PREVIEW) wins; the
	// yaml value fills in only when the env var left it unset.
	if envUnset("PODIUM_EXPOSE_SCOPE_PREVIEW") && y.Tenant.ExposeScopePreview != nil {
		c.exposeScopePreview = y.Tenant.ExposeScopePreview
		c.setFromFile("tenant.expose_scope_preview", "tenant.expose_scope_preview")
	}
	// §8.2 pii_redaction: env PODIUM_PII_REDACTION wins for the enable
	// toggle; the yaml value fills it in only when the env left it unset.
	// Custom patterns are config-file-only, so they overlay directly.
	if envUnset("PODIUM_PII_REDACTION") && y.PIIRedaction.Enabled != nil {
		c.piiRedaction.Enabled = y.PIIRedaction.Enabled
		c.setFromFile("pii_redaction.enabled", "pii_redaction.enabled")
	}
	if len(y.PIIRedaction.Patterns) > 0 {
		c.piiRedaction.Patterns = y.PIIRedaction.Patterns
	}
	// §13.2.1: env keeps precedence. A negative value is the "env unset"
	// sentinel (an explicit 0 from env disables the probe and is preserved),
	// so registry.yaml only fills in a still-unset threshold; the spec default
	// is applied later in LoadConfig.
	if envUnset("PODIUM_READONLY_PROBE_FAILURES") && y.ReadOnly.ProbeFailures > 0 {
		c.readOnlyProbeFailures = y.ReadOnly.ProbeFailures
		c.setFromFile("read_only.probe_failures", "read_only.probe_failures")
	}
	if envUnset("PODIUM_READONLY_PROBE_INTERVAL") && y.ReadOnly.ProbeInterval > 0 {
		c.readOnlyProbeInterval = y.ReadOnly.ProbeInterval
		c.setFromFile("read_only.probe_interval_seconds", "read_only.probe_interval_seconds")
	}
	// §4.7.2 freeze windows are config-file-only, so they overlay directly.
	if len(y.FreezeWindows) > 0 {
		c.freezeWindows = freezeWindowsFromYAML(y.FreezeWindows)
	}
}

// envUnset reports whether none of the named variables holds a value, which
// is when a registry.yaml key supplies the setting. §13.12 puts the
// environment above the file: a variable that holds a value wins whatever
// the value, including a 0 that leaves its field at the zero value, so the
// overlay tests the variable rather than the field. A variable set to the
// empty string or to white space alone holds no value and counts as unset.
//
// Spec: §13.12
func envUnset(names ...string) bool {
	for _, name := range names {
		if envValue(name) != "" {
			return false
		}
	}
	return true
}

// envValue is the value of a server setting's environment variable, and
// every server setting reads its variable through it. A value of white
// space alone is no value, so it reads as the empty string, which every
// reader takes as unset, and the setting behaves as it does without the
// variable. A value with other characters is returned as written.
//
// Spec: §13.12
func envValue(name string) string {
	v := os.Getenv(name)
	if strings.TrimSpace(v) == "" {
		return ""
	}
	return v
}

// envAbsent reports whether the variable is not set at all. It decides the
// file overlay of PODIUM_EMBEDDING_PROVIDER and PODIUM_VECTOR_BACKEND, whose
// empty value §13.12 defines as a choice, so a set empty or white-space value
// wins over the file as any other value does.
//
// Spec: §13.12
func envAbsent(name string) bool {
	_, set := os.LookupEnv(name)
	return !set
}

// setFromFile records that applyYAML set the value of the setting that
// `podium config show --server` prints as name from the registry.yaml key, so
// the row names the key as the value's source. A record is needed because
// the overlay cannot be read back from the value: an environment value such
// as PODIUM_OAUTH_JWKS_CACHE_TTL_SECONDS=0 leaves the field at its zero
// value, and the file value then replaces it. The record is keyed by the
// printed name because one key can feed several rows, as
// embedding_provider.api_key feeds the selected provider's key alone.
//
// Spec: §13.12
func (c *Config) setFromFile(name, key string) {
	if c.fileKeys == nil {
		c.fileKeys = map[string]string{}
	}
	c.fileKeys[name] = key
}

// fileSource is the source `podium config show --server` reports for a value
// registry.yaml set: the file and the dotted key, joined by a colon so the
// source stays one word in the printed table, as a variable name is.
//
// Spec: §13.12
func fileSource(key string) string {
	return "registry.yaml:" + key
}

// applyIdentityYAML overlays the §13.12 `identity_provider:` keys. Env values
// keep precedence; PODIUM_TRUSTED_PROXY_SECRET has no config-file equivalent
// and is read from the environment only.
func applyIdentityYAML(c *Config, id yamlIdentityCfg) {
	if envUnset("PODIUM_IDENTITY_PROVIDER") && id.Type != "" {
		c.identityProvider = id.Type
		c.setFromFile("identity_provider", "identity_provider.type")
	}
	if envUnset("PODIUM_OAUTH_AUDIENCE") && len(id.Audience) > 0 {
		c.oauthAudiences = id.Audience
		c.setFromFile("oauth_audience", "identity_provider.audience")
	}
	if envUnset("PODIUM_OAUTH_AUTHORIZATION_ENDPOINT") && id.AuthorizationEndpoint != "" {
		c.oauthAuthorizationEndpoint = id.AuthorizationEndpoint
		c.setFromFile("identity_provider.authorization_endpoint", "identity_provider.authorization_endpoint")
	}
	// §6.3.3 / §13.12 oidc-jwt keys.
	if envUnset("PODIUM_OAUTH_ISSUER") && id.Issuer != "" {
		c.oauthIssuer = id.Issuer
		c.setFromFile("identity_provider.issuer", "identity_provider.issuer")
	}
	if envUnset("PODIUM_OAUTH_TOKEN_HEADER") && id.TokenHeader != "" {
		c.oauthTokenHeader = id.TokenHeader
		c.setFromFile("identity_provider.token_header", "identity_provider.token_header")
	}
	if envUnset("PODIUM_OAUTH_SUBJECT_CLAIM") && id.SubjectClaim != "" {
		c.oauthSubjectClaim = id.SubjectClaim
		c.setFromFile("identity_provider.subject_claim", "identity_provider.subject_claim")
	}
	if envUnset("PODIUM_OAUTH_GROUPS_CLAIM") && id.GroupsClaim != "" {
		c.oauthGroupsClaim = id.GroupsClaim
		c.setFromFile("identity_provider.groups_claim", "identity_provider.groups_claim")
	}
	if id.AcceptUnverifiedEmail != nil && envUnset("PODIUM_ACCEPT_UNVERIFIED_EMAIL") {
		c.acceptUnverifiedEmail = *id.AcceptUnverifiedEmail
		c.setFromFile("identity_provider.accept_unverified_email", "identity_provider.accept_unverified_email")
	}
	if org := strings.TrimSpace(id.ExpectedOrganization); envUnset("PODIUM_EXPECTED_ORGANIZATION") && org != "" {
		c.expectedOrganization = org
		c.setFromFile("identity_provider.expected_organization", "identity_provider.expected_organization")
	}
	if envUnset("PODIUM_OAUTH_JWKS_CACHE_TTL_SECONDS") && id.JWKSCacheTTLSeconds != 0 {
		c.oauthJWKSCacheTTLSeconds = id.JWKSCacheTTLSeconds
		c.setFromFile("identity_provider.jwks_cache_ttl_seconds", "identity_provider.jwks_cache_ttl_seconds")
	}
}

// applyStoreYAML overlays the §13.12 `store:` and `object_store:` keys. Env
// values keep precedence.
func applyStoreYAML(c *Config, st yamlStoreCfg, obj yamlObjectCfg) {
	if envUnset("PODIUM_REGISTRY_STORE") && st.Type != "" {
		c.storeType = st.Type
		c.setFromFile("store.type", "store.type")
	}
	if envUnset("PODIUM_SQLITE_PATH") && st.SQLitePath != "" {
		c.sqlitePath = st.SQLitePath
		c.setFromFile("store.sqlite_path", "store.sqlite_path")
	}
	if envUnset("PODIUM_POSTGRES_DSN") && st.DSN != "" {
		c.postgresDSN = st.DSN
		c.setFromFile("store.postgres_dsn", "store.dsn")
	}
	if envUnset("PODIUM_OBJECT_STORE") && obj.Type != "" {
		c.objectStore = obj.Type
		c.setFromFile("object_store.type", "object_store.type")
	}
	if envUnset("PODIUM_FILESYSTEM_ROOT") && obj.FilesystemRoot != "" {
		c.filesystemRoot = obj.FilesystemRoot
		c.setFromFile("object_store.filesystem_root", "object_store.filesystem_root")
	}
	if envUnset("PODIUM_S3_ENDPOINT") && obj.Endpoint != "" {
		c.s3Endpoint = obj.Endpoint
		c.setFromFile("object_store.s3_endpoint", "object_store.endpoint")
	}
	if envUnset("PODIUM_S3_BUCKET") && obj.Bucket != "" {
		c.s3Bucket = obj.Bucket
		c.setFromFile("object_store.s3_bucket", "object_store.bucket")
	}
	if envUnset("PODIUM_S3_REGION") && obj.Region != "" {
		c.s3Region = obj.Region
		c.setFromFile("object_store.s3_region", "object_store.region")
	}
	if envUnset("PODIUM_S3_FORCE_PATH_STYLE") && obj.ForcePathStyle {
		c.s3ForcePathStyle = true
		c.setFromFile("object_store.s3_force_path_style", "object_store.force_path_style")
	}
	// §13.12: static S3 credentials. The env-derived fields are
	// empty when PODIUM_S3_ACCESS_KEY_ID / PODIUM_S3_SECRET_ACCESS_KEY are
	// unset, so a non-empty target already encodes env precedence.
	if envUnset("PODIUM_S3_ACCESS_KEY_ID") && obj.AccessKeyID != "" {
		c.s3AccessKey = obj.AccessKeyID
	}
	if envUnset("PODIUM_S3_SECRET_ACCESS_KEY") && obj.SecretAccessKey != "" {
		c.s3SecretKey = obj.SecretAccessKey
	}
	// §13.12: presigned-URL TTL. LoadConfig reads the env var and
	// applies the package default after applyYAML, so set the duration here only
	// when the env var is unset; the later env read still overrides a file value.
	if envUnset("PODIUM_PRESIGN_TTL_SECONDS") && obj.PresignTTLSeconds > 0 {
		c.presignTTL = time.Duration(obj.PresignTTLSeconds) * time.Second
	}
}

// freezeWindowsFromYAML converts the parsed registry.yaml freeze list into the
// ingest pipeline's §4.7.2 FreezeWindow values. A window with no explicit
// `blocks` defaults to blocking ingest.
func freezeWindowsFromYAML(in []yamlFreezeWindow) []ingest.FreezeWindow {
	out := make([]ingest.FreezeWindow, 0, len(in))
	for _, w := range in {
		blocks := w.Blocks
		if len(blocks) == 0 {
			blocks = []string{"ingest"}
		}
		out = append(out, ingest.FreezeWindow{
			Name:   w.Name,
			Start:  w.Start.UTC(),
			End:    w.End.UTC(),
			Blocks: blocks,
		})
	}
	return out
}

// applyVectorYAML routes the §13.12 `vector_backend:` sub-keys to the selected
// backend's config fields. api_key maps to the backend's key;
// index / namespace / inference_model are the Pinecone-scoped keys the config
// example documents. The inference-model value is captured for the §13.12.6
// self-embedding path. Env values keep precedence.
func applyVectorYAML(c *Config, v yamlVectorCfg) {
	switch c.vectorBackend {
	case "pinecone":
		if envUnset("PODIUM_PINECONE_API_KEY") && v.APIKey != "" {
			c.pineconeKey = v.APIKey
		}
		if envUnset("PODIUM_PINECONE_INDEX") && v.Index != "" {
			c.pineconeIndex = v.Index
			c.setFromFile("vector_backend.index", "vector_backend.index")
		}
		if envUnset("PODIUM_PINECONE_NAMESPACE") && v.Namespace != "" {
			c.pineconeNS = v.Namespace
			c.setFromFile("vector_backend.namespace", "vector_backend.namespace")
		}
		// §13.12: PODIUM_PINECONE_HOST as a config-file key.
		if envUnset("PODIUM_PINECONE_HOST") && v.Host != "" {
			c.pineconeHost = v.Host
		}
	case "weaviate-cloud":
		if envUnset("PODIUM_WEAVIATE_API_KEY") && v.APIKey != "" {
			c.weaviateKey = v.APIKey
		}
		if envUnset("PODIUM_WEAVIATE_COLLECTION") && v.Collection != "" {
			c.weaviateColl = v.Collection
		}
		// §13.12: PODIUM_WEAVIATE_URL as a config-file key, so a
		// weaviate-cloud deployment can be configured entirely in registry.yaml.
		if envUnset("PODIUM_WEAVIATE_URL") && v.URL != "" {
			c.weaviateURL = v.URL
		}
	case "qdrant-cloud":
		if envUnset("PODIUM_QDRANT_API_KEY") && v.APIKey != "" {
			c.qdrantKey = v.APIKey
		}
		if envUnset("PODIUM_QDRANT_COLLECTION") && v.Collection != "" {
			c.qdrantColl = v.Collection
		}
		// §13.12: PODIUM_QDRANT_URL as a config-file key.
		if envUnset("PODIUM_QDRANT_URL") && v.URL != "" {
			c.qdrantURL = v.URL
		}
	}
	if envUnset("PODIUM_PINECONE_INFERENCE_MODEL", "PODIUM_WEAVIATE_VECTORIZER", "PODIUM_QDRANT_INFERENCE_MODEL") && v.InferenceModel != "" {
		c.vectorInferenceModel = v.InferenceModel
		c.setFromFile("vector_backend.inference_model", "vector_backend.inference_model")
	}
}

// applyEmbeddingYAML routes the §13.12 `embedding_provider` sub-keys to the
// selected provider's config fields: api_key for every
// provider, plus base_url / org for openai and url for ollama. Env values keep
// precedence (a non-empty target is left untouched; PODIUM_OLLAMA_URL is read
// directly because it carries a non-empty env default).
func applyEmbeddingYAML(c *Config, e yamlEmbedCfg) {
	switch c.embeddingProvider {
	case "openai":
		if envUnset("OPENAI_API_KEY") && e.APIKey != "" {
			c.openaiAPIKey = e.APIKey
			c.setFromFile("openai_api_key", "embedding_provider.api_key")
		}
		if envUnset("PODIUM_OPENAI_BASE_URL") && e.BaseURL != "" {
			c.openaiBaseURL = e.BaseURL
		}
		if envUnset("PODIUM_OPENAI_ORG") && e.Org != "" {
			c.openaiOrg = e.Org
		}
	case "voyage":
		if envUnset("VOYAGE_API_KEY") && e.APIKey != "" {
			c.voyageAPIKey = e.APIKey
			c.setFromFile("voyage_api_key", "embedding_provider.api_key")
		}
	case "cohere":
		if envUnset("COHERE_API_KEY") && e.APIKey != "" {
			c.cohereAPIKey = e.APIKey
			c.setFromFile("cohere_api_key", "embedding_provider.api_key")
		}
	case "ollama":
		if envUnset("PODIUM_OLLAMA_URL") && e.URL != "" {
			c.ollamaURL = e.URL
			c.setFromFile("ollama_url", "embedding_provider.url")
		}
	}
}
