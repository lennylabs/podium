// Package store defines RegistryStore SPI (spec §9.1) plus the
// shared types every backend implementation works with: tenant
// identity, manifest metadata records, dependency edges, layer
// config rows, and admin grants. Built-ins cover Memory, SQLite,
// and Postgres backends.
package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"sort"
	"time"

	"github.com/lennylabs/podium/pkg/spi"
)

// nullBoolFromPtr converts an optional bool to a sql.NullBool for the SQL
// backends. A nil pointer persists as NULL so the tri-state survives a
// round trip (NULL = unset, distinct from an explicit false).
func nullBoolFromPtr(b *bool) sql.NullBool {
	if b == nil {
		return sql.NullBool{}
	}
	return sql.NullBool{Bool: *b, Valid: true}
}

// ptrFromNullBool is the inverse of nullBoolFromPtr: a NULL column reads
// back as a nil pointer.
func ptrFromNullBool(nb sql.NullBool) *bool {
	if !nb.Valid {
		return nil
	}
	v := nb.Bool
	return &v
}

// Errors returned by Store implementations. Each is a structured *spi.Error
// carrying its §6.10 code so the RegistryStore SPI conforms to the §9.3
// "Structured errors" constraint. The pointer is a package-level sentinel, so
// errors.Is matching through fmt.Errorf wrapping is unchanged.
var (
	// ErrNotFound is returned by Get* methods when the record is absent.
	ErrNotFound = &spi.Error{Code: "registry.not_found", Message: "store: not found"}
	// ErrImmutableViolation is returned when an ingest attempts to
	// re-write a (artifact_id, version) pair with different content
	// (§4.7 immutability invariant).
	ErrImmutableViolation = &spi.Error{Code: "ingest.immutable_violation", Message: "store: immutable_violation"}
	// ErrTenantNotFound signals that the tenant referenced by an
	// operation does not exist.
	ErrTenantNotFound = &spi.Error{Code: "registry.tenant_not_found", Message: "store: tenant_not_found"}
)

// ErrIngestSuperseded is returned by SoftDeleteArtifacts and
// RecordLayerIngest, which then change nothing, when the live layer does not
// hold the caller's ingest claim: a later cycle of the layer claimed it, or
// the layer was unregistered. The ingest pipeline handles it and never
// returns it to a client.
//
// Spec: §7.3.1 (Removed artifacts)
var ErrIngestSuperseded = errors.New("store: a later ingest cycle of the layer claimed it")

// Tenant identifies a Podium tenant (org). Tenant boundaries are the
// unit of multi-tenancy per §4.7.1.
type Tenant struct {
	ID    string
	Name  string
	Quota Quota
	// ExposeScopePreview is the §3.5 tenant gate for GET
	// /v1/scope/preview. A nil pointer selects the documented default
	// (true); a non-nil false disables the endpoint so the registry
	// answers 403 config.scope_preview_disabled. The tri-state distinguishes
	// "operator left it unset" from "operator set it false".
	ExposeScopePreview *bool
	// Active reports whether the tenant resolves. A deactivated tenant
	// (Active false) stops resolving and is treated as unprovisioned
	// (§4.7.1) while its data persists. A newly created tenant is active;
	// DeactivateTenant is the only path that sets it false. On the SQL
	// backends an `active` column defaulting to true backs the value, so a
	// tenant created without writing the column is active.
	Active bool
	// TrustFloor is the §4.7.11 tenant trust floor that the operator-only
	// §7.3.3 endpoints set on a multi-tenant registry. A single-tenant
	// registry takes the floor of its org from the deployment setting and
	// leaves this value empty.
	TrustFloor TrustFloor
}

// ScopePreviewEnabled resolves the §3.5 expose_scope_preview gate,
// defaulting to true when the tenant config leaves it unset.
func (t Tenant) ScopePreviewEnabled() bool {
	return t.ExposeScopePreview == nil || *t.ExposeScopePreview
}

// Quota is the per-tenant resource budget (§4.7.8). The JSON tags carry
// the §7.2.1 control-plane names, which are the names the §7.3.3 tenant
// object already uses for the same five numbers, so GET /v1/quota and
// GET /v1/admin/tenants share the field names. GET /v1/quota reports the
// enforced search_qps, materialize_rate, and audit_volume_per_day, which
// resolve a zero stored value to the deployment default and a negative one to
// 0, so they can differ from the stored values GET /v1/admin/tenants reports.
type Quota struct {
	StorageBytes      int64 `json:"storage_bytes"`
	SearchQPS         int   `json:"search_qps"`
	MaterializeRate   int   `json:"materialize_rate"`
	AuditVolumePerDay int64 `json:"audit_volume_per_day"`
	// MaxUserLayers is the §7.3.1 / §1.4 cap on user-defined layers per
	// identity ("Default cap: 3 user-defined layers per identity,
	// configurable per tenant"; §4.4 calls it the tenant's "default
	// user-layer cap"). Zero selects the deployment default (the
	// registry's WithMaxUserLayers value, which serverboot reads from
	// PODIUM_MAX_USER_LAYERS, or 3 when that is zero). A positive value is
	// enforced whatever the deployment default is, and a negative value
	// disables the cap. The register handler resolves and enforces it
	// (pkg/registry/server/layers.go).
	MaxUserLayers int `json:"max_user_layers"`
}

// ManifestRecord is the indexed metadata for one (artifact_id, version)
// pair. Body bytes live in the object store; this carries everything
// the registry indexes for search and listing.
type ManifestRecord struct {
	TenantID    string
	ArtifactID  string
	Version     string
	ContentHash string
	Type        string
	// Name is the §4.3 universal `name` field (from SKILL.md for
	// skills, ARTIFACT.md frontmatter otherwise). It feeds the §4.7
	// embedding text projection, which leads with `name`.
	Name        string
	Description string
	// WhenToUse is the §4.3 `when_to_use` list. The §4.7 embedding
	// projection joins it with newlines; the prose body is never
	// embedded.
	WhenToUse   []string
	Tags        []string
	Sensitivity string
	// SearchVisibility is the §4.3 universal field controlling whether
	// the artifact appears in search_artifacts results. "indexed" (the
	// default, also the empty string) appears normally; "direct-only"
	// is excluded from default search results and reachable only via
	// load_artifact. SearchArtifacts (§4.5.3) filters on it.
	SearchVisibility string
	Layer            string
	Deprecated       bool
	// ReplacedBy is the §4.7.4 upgrade target the manifest names
	// when deprecated. Empty when not set.
	ReplacedBy string
	// DeprecatedAt records when the §8.4 deprecation flag was set for
	// this version. Nil when the version is not deprecated. The
	// deprecated-version purge (§8.4 "90 days after the deprecation flag
	// is set") computes its window from this timestamp; PutManifest
	// stamps it from IngestedAt when Deprecated is true and it is unset.
	DeprecatedAt *time.Time
	// DeletedAt is the §8.4 soft-delete tombstone. A non-nil value marks
	// the manifest as recoverable-but-hidden: it was soft-deleted when
	// the layer it was ingested from was unregistered ("artifacts
	// soft-deleted, recoverable via admin"). Get/List exclude soft-deleted
	// rows; RestoreLayerConfig clears it within the recovery window; the
	// purge job hard-deletes rows whose DeletedAt predates the window.
	DeletedAt *time.Time
	// AuditRedact lists field names whose values must be replaced
	// with "[redacted]" in audit context for events that reference
	// this artifact (§8.2 manifest-declared redaction).
	AuditRedact []string
	IngestedAt  time.Time
	Frontmatter []byte
	Body        []byte
	// SkillRaw is the verbatim SKILL.md bytes for a type: skill artifact,
	// preserved so server-source delivery reproduces the authored skill file
	// exactly. The §11 filesystem ↔ server equivalence test requires the
	// materialized SKILL.md to be byte-identical across both consumers, and
	// the authored SKILL.md frontmatter (name, description, compatibility,
	// allowed-tools, and any other keys) cannot be reconstructed from the
	// indexed fields alone. Empty for non-skills.
	SkillRaw []byte
	// Signature is the §4.7.9 signature envelope produced at
	// ingest by the configured SignatureProvider. Empty when the
	// deployment has no signing provider configured. Consumers
	// verify via sign.EnforceVerification at materialize time
	// against PODIUM_VERIFY_SIGNATURES.
	Signature string
	// Resources lists the §4.4 bundled resources for this artifact
	// version, persisted at ingest so load_artifact can serve them
	// (§7.2 data plane). Each entry is content-addressed; small
	// resources carry their bytes inline (Inline) while large ones are
	// delivered from object storage by content hash. Empty when the
	// package bundles no resources.
	Resources []ResourceRef
	// PackageDigest is the §4.7.6 package digest of the version, written
	// sha256:<hex>. Ingest stores the digest the walk computed from the
	// files it read, and the §13.4 fill computes it for a row stored
	// without one. Empty for a row the fill has not reached or whose stored
	// files give no entry list. The registry serves it as the load_artifact
	// package_digest member and reads it nowhere else.
	PackageDigest string
	// AttestationOutcome, AttestationFailure, and AttestationEvaluatedAt are
	// the §4.7.11 attestation outcome of the version. Every read returns an
	// outcome; a write that leaves it empty stores not_evaluated, and a
	// failure is stored only with the outcome failed.
	AttestationOutcome     string
	AttestationFailure     *AttestationFailure
	AttestationEvaluatedAt *time.Time
}

// ResourceRef is one §4.4 bundled resource attached to a manifest
// record. The registry stores resource bytes content-addressed by
// SHA-256 in object storage and deduplicated across versions; this ref
// is the lightweight pointer the metadata store keeps so load_artifact
// can return the resource inline (below the §4.2 256 KB cutoff) or as a
// presigned URL (above it).
type ResourceRef struct {
	// Path is the package-relative resource path (slash-separated).
	Path string
	// ContentHash is the "sha256:<hex>" digest of the bytes. It is also
	// the object-store key (minus the "sha256:" prefix), which is what
	// makes identical bytes deduplicate across artifact versions.
	ContentHash string
	// Size is the resource length in bytes.
	Size int64
	// ContentType is the MIME type guessed from the path extension.
	ContentType string
	// Inline carries the bytes for a resource at or below the §4.2
	// inline cutoff so load_artifact returns it in the response body
	// without an object-store round-trip. It is nil for resources above
	// the cutoff, which the data plane delivers via a presigned URL.
	Inline []byte
}

// MarshalResources encodes a manifest's resource refs for the SQL
// backends' JSON column. An empty list encodes to nil so a row with no
// bundled resources stores NULL rather than a literal "null".
func MarshalResources(refs []ResourceRef) ([]byte, error) {
	if len(refs) == 0 {
		return nil, nil
	}
	return json.Marshal(refs)
}

// UnmarshalResources decodes the SQL backends' JSON resources column.
// Empty or NULL data decodes to a nil slice.
func UnmarshalResources(data []byte) ([]ResourceRef, error) {
	if len(data) == 0 {
		return nil, nil
	}
	var refs []ResourceRef
	if err := json.Unmarshal(data, &refs); err != nil {
		return nil, err
	}
	return refs, nil
}

// DomainRecord is the parsed DOMAIN.md for one (tenant, layer, domain
// path), persisted at ingest so load_domain can apply §4.5 domain
// composition (description, prose body, keywords, unlisted,
// include/exclude imports, per-domain discovery overrides). Raw holds
// the full DOMAIN.md source; the registry re-parses it via
// manifest.ParseDomain at load time and merges candidates for the same
// path across layers per §4.5.4. Keyed by (TenantID, Layer, Path);
// re-ingesting a layer replaces its record for a path. The store keeps the
// record's §8.4 tombstone apart from this value, and a read returns live
// records only.
type DomainRecord struct {
	TenantID string
	// Path is the canonical domain path (slash-separated, relative to
	// the layer root). The registry root has no DOMAIN.md, so Path is
	// never empty.
	Path  string
	Layer string
	Raw   []byte
}

// DependencyEdge is one cross-artifact relation indexed for impact
// analysis (§4.7.3).
type DependencyEdge struct {
	From string
	To   string
	Kind string // "delegates_to" | "mcpServers"
	// Layer is the layer whose version recorded the edge. The edge follows
	// that layer's lifecycle: an unregister tombstones it, a restore serves
	// it again, and the purge deletes it (§8.4). An edge an earlier release
	// stored names no layer.
	Layer string
}

// DependencySource is one artifact that depends on Target through a served
// §4.7.3 edge, with the layer whose version of From recorded the edge.
type DependencySource struct {
	Target string
	From   string
	Layer  string
}

// scanDependencySources reads the (target, source, layer) rows of a SQL
// store's DependencySources query and sorts them.
func scanDependencySources(rows *sql.Rows, err error) ([]DependencySource, error) {
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []DependencySource
	for rows.Next() {
		var src DependencySource
		if err := rows.Scan(&src.Target, &src.From, &src.Layer); err != nil {
			return nil, err
		}
		out = append(out, src)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	sortDependencySources(out)
	return out, nil
}

// sortDependencySources orders sources by target, source, and layer in byte
// order, the order DependencySources returns on every backend.
func sortDependencySources(out []DependencySource) {
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		switch {
		case a.Target != b.Target:
			return a.Target < b.Target
		case a.From != b.From:
			return a.From < b.From
		}
		return a.Layer < b.Layer
	})
}

// indexedEdgeKindsSQL is the predicate the SQL stores apply to every
// dependency read. A database written by an earlier release can hold edges of
// a kind §4.7.3 no longer defines, such as extends, and DependentsOf and
// DependencyInDegree return and count none of them. No stored edge is deleted.
//
// Spec: §4.7.3
const indexedEdgeKindsSQL = "kind IN ('delegates_to','mcpServers')"

// isIndexedEdgeKind reports whether kind is a §4.7.3 edge kind, the Memory
// store's form of indexedEdgeKindsSQL.
//
// Spec: §4.7.3
func isIndexedEdgeKind(kind string) bool {
	return kind == "delegates_to" || kind == "mcpServers"
}

// AdminGrant is one (identity, org_id, "admin") row (§4.7.2).
type AdminGrant struct {
	UserID  string
	OrgID   string
	Granted time.Time
}

// LayerConfig is one entry in a tenant's ordered layer list (§4.6).
// Admins manage admin-defined layers via the layer-config CLI; users
// register personal layers (which get implicit visibility:
// users:[<registrant>]). The JSON tags below are the wire encoding of
// the §7.3.1 layer object under the §7.2.1 control-plane conventions;
// the SQL backends bind their columns to the Go fields rather than to
// this encoding, so a tag here moves no stored row.
type LayerConfig struct {
	// TenantID is withheld from every response that marshals a
	// LayerConfig, per §7.2.1 and §7.3.1. LayerEndpoint binds one tenant
	// at construction and every handler scopes its store calls to it, so
	// the value is constant across every record a response carries, and
	// emitting it would republish the registry's stored tenant identifier
	// on a read that is not admin-gated (notably GET /v1/layers). The SQL
	// backends persist it through an explicit column, so the tag does not
	// affect storage.
	TenantID   string `json:"-"`
	ID         string `json:"id"`
	SourceType string `json:"source_type"` // "git" | "local"
	// Repo is the git remote in the form a response may report. A LayerConfig
	// returned by a Store read carries no URL userinfo here for a repo in the
	// split class (see SplitLayerRepo). A config built by a caller and not yet
	// read back, such as the one a registration or the boot seed writes, may
	// still carry userinfo, so a response and a log line pass it through
	// source.RedactRepo.
	Repo string `json:"repo"` // git source
	// RegisteredRepo is the git remote exactly as registered, userinfo
	// included. A Store read sets it for a repo in the split class and leaves
	// it empty otherwise. It is withheld from every response by the json:"-"
	// tag, on the model of WebhookSecret. The clone reads it through CloneRepo.
	//
	// Spec: §7.3.1 (Repository credentials)
	RegisteredRepo RegisteredRepo `json:"-"`
	Ref            string         `json:"ref"`        // git source
	Root           string         `json:"root"`       // optional subpath
	LocalPath      string         `json:"local_path"` // local source
	Order          int            `json:"order"`      // precedence within the tenant (lower = lower precedence)
	UserDefined    bool           `json:"user_defined"`
	Owner          string         `json:"owner"` // OIDC sub of the registrant for user-defined layers
	// Visibility fields (subset of layer.Visibility per §4.6).
	Public       bool     `json:"public"`
	Organization bool     `json:"organization"`
	Groups       []string `json:"groups"`
	Users        []string `json:"users"`
	// VisibilitySource and VisibilityPending are the §4.7.11 members of a
	// layer that --layer-path bootstraps: whether its visibility was last set
	// from a declaration or from the deployment default, and a directory
	// visibility a start or a cycle read and did not apply in full. Both are
	// empty on every other layer, and the layer object reports them as
	// read-only. Unlike the attestation record they are ordinary members of
	// the row, which PutLayerConfig writes as given.
	VisibilitySource  string           `json:"visibility_source,omitempty"`
	VisibilityPending *LayerVisibility `json:"visibility_pending,omitempty"`
	// WebhookSecret is the HMAC secret for a git source's inbound webhook
	// (§7.3.1). spec §7.3.1 frames it as a credential returned once at
	// registration ("podium layer register returns the webhook URL and HMAC
	// secret"). It is redacted from every API response that marshals a
	// LayerConfig (notably GET /v1/layers, which is not admin-gated) via the
	// json:"-" tag, mirroring the outbound-receiver masking in webhooks.go;
	// the secret reaches the caller only through the dedicated webhook_secret
	// field on the one-time register and rotate-secret responses.
	// The SQL backends persist it through explicit columns, so the tag does
	// not affect storage.
	WebhookSecret string `json:"-"`
	// GitProvider names the §9.1 GitProvider whose signature scheme
	// verifies this layer's inbound webhook deliveries (e.g. "github",
	// "gitlab", "bitbucket", or a custom provider registered via
	// webhook.Default.Register). Empty defaults to "github". spec §7.3.1.
	GitProvider string `json:"git_provider"`
	// LastIngestedRef records the source-specific reference (commit
	// SHA for git) of the most recent successful ingest. The ingest
	// pipeline reads it before snapshotting so the source provider can
	// detect history rewrites (§7.3.1 force-push tolerance).
	LastIngestedRef string `json:"last_ingested_ref"`
	// ForcePushPolicy governs what happens when a force-push is
	// detected for a git source. The empty string and "tolerant" both
	// proceed and emit a layer.history_rewritten audit event;
	// "strict" rejects the ingest with ingest.history_rewritten.
	// Settable per layer via the register/update API, the
	// `podium layer register/update --force-push-policy` CLI flag, and
	// the registry.yaml `source.git.force_push_policy` key (§7.3.1).
	ForcePushPolicy string `json:"force_push_policy,omitempty"`
	// TrustMode is the §4.7.11 trust mode: "none", "warn", "require", or
	// empty, which resolves to PODIUM_LAYER_TRUST_DEFAULT.
	TrustMode string `json:"trust_mode"`
	// TrustRequirements is the §4.7.11 requirement list. A signer's derived
	// source binding is stored here as the registry derived it.
	TrustRequirements []TrustRequirement `json:"trust_requirements"`
	// TrustRequireTypes lists the §4.7.11 artifact types whose failure drops
	// the artifact under warn as under require. Nil lists none.
	TrustRequireTypes []string `json:"trust_require_types"`
	// TrustLayerRoot is the §4.7.11 root under which a local layer's content
	// was signed. Empty expects the layer subject .podium/layer.
	TrustLayerRoot string `json:"trust_layer_root"`
	// LastIngestedAt records the wall-clock time of the most recent
	// successful ingest cycle for this layer. The §7.3.1 layer list
	// exposes it as `last_ingested_at` for staleness monitoring. Nil
	// until the layer has completed an ingest at least once.
	LastIngestedAt *time.Time `json:"last_ingested_at,omitempty"`
	CreatedAt      time.Time  `json:"created_at"`
	// DeletedAt is the §8.4 soft-delete tombstone for a layer
	// unregistered by its owner. A non-nil value hides the layer from
	// Get/List while keeping it (and its artifacts) recoverable via
	// RestoreLayerConfig for the 30-day window, after which the purge job
	// hard-deletes it. Nil for an active layer.
	DeletedAt *time.Time `json:"deleted_at"`
	// Declared records that a registry start wrote the row from a layer
	// declared in the registry configuration. The registration write
	// (PutLayerConfig) stores it as given, so a start sets it and a
	// registration through the layer endpoints clears it; every other layer
	// write keeps it. A start logs a registered layer that carries it and
	// that the declaration no longer names. It is withheld from every
	// response.
	//
	// Spec: §7.3.1 (Declared layers)
	Declared bool `json:"-"`
	// Revision counts the writes of the row that a register, an update, a
	// reorder, and a registry start made. A read returns it, every such
	// write increments it, and a write built from a row read earlier applies
	// only while the row carries the revision it read, so a write that
	// landed after the read is not overwritten. An ingest cycle's claim,
	// record, and visibility writes, the mark reset, the migration copy, an
	// unregister, and a restore leave it as stored. It is withheld from every
	// response.
	//
	// Spec: §7.3.1 (Concurrent writes of a layer)
	Revision int64 `json:"-"`
	// AttestationRecord holds the layer's §4.7.11 attestation record. A read
	// returns it as stored, and the layer object reports its members as
	// read-only. PutLayerConfig ignores it and keeps the stored record.
	AttestationRecord
}

// LayerOrderWrite is one layer's order in a ReorderLayerConfigs write, with
// the registration and the revision of the row the reorder read.
type LayerOrderWrite struct {
	ID        string
	Order     int
	CreatedAt time.Time
	Revision  int64
}

// LayerOrderStep is the gap between consecutive layer orders: a reorder
// writes the layers it names (i + 1) * LayerOrderStep, a registration places
// a new layer LayerOrderStep above the highest order, and a start seeds the
// declared layers and the --layer-path layers on the same scale. A reorder
// therefore writes no declared layer it does not name, so the declared
// order values stay as seeded; a layer it writes can still take the same
// value as a declared layer and tie with it, and a start does not undo the
// tie.
//
// Spec: §7.3.1 (Declared layers)
const LayerOrderStep = 10

// DataMigrationLayerOrderScale names the one-time start pass that multiplies
// every stored layer order by LayerOrderStep, so an earlier release's orders
// keep their precedence beside the declared orders a start now writes.
//
// Spec: §7.3.1 (Declared layers)
const DataMigrationLayerOrderScale = "layer-order-scale"

// stampDeprecation sets DeprecatedAt from IngestedAt (falling back to
// now) when a manifest is deprecated and the timestamp is unset, so the
// §8.4 deprecated-version purge window has an anchor.
//
// §8.4 specifies the window as "90 days after the deprecation flag is set".
// In this implementation `deprecated` is a per-version manifest frontmatter
// field, so a version's deprecated state is fixed when that version is
// ingested: deprecating an artifact means ingesting a manifest with
// `deprecated: true`, which produces a distinct record (new content hash)
// with its own IngestedAt. There is no in-place toggle that flips an
// already-stored version's flag, so IngestedAt of the deprecated record is
// the moment the flag was set, and anchoring DeprecatedAt to it matches the
// spec. Were a post-ingest deprecation path ever added, it would need to
// stamp DeprecatedAt at that transition instead of inheriting IngestedAt.
// Every backend's PutManifest calls this before persisting. spec: §8.4.
func stampDeprecation(rec *ManifestRecord) {
	// Spec: §4.7.11 (Attestation outcome) — every backend stores the
	// outcome in one form, which a write prepares here beside the stamp.
	normalizeOutcome(rec)
	if rec.Deprecated && rec.DeprecatedAt == nil {
		t := rec.IngestedAt
		if t.IsZero() {
			t = time.Now().UTC()
		}
		t = t.UTC()
		rec.DeprecatedAt = &t
	}
}

// Store is the SPI implementations satisfy. Methods take a
// context.Context first per §9.3.
type Store interface {
	// SCIMDirectoryStore holds the §6.3.1 SCIM directory of each tenant.
	SCIMDirectoryStore
	// WebhookStore holds the §7.3.2 outbound webhook receivers, event
	// records, and delivery records of each tenant.
	WebhookStore
	// KeyMigrations runs the §13.4 key migrations.
	KeyMigrations
	// ChangeEventLog holds the §7.6 change-event log.
	ChangeEventLog
	// BackgroundPasses holds the §13.1.3 run claims and deployment flags.
	BackgroundPasses

	// Tenants
	CreateTenant(ctx context.Context, t Tenant) error
	GetTenant(ctx context.Context, id string) (Tenant, error)
	// ListTenants returns every provisioned tenant. It is the only
	// cross-org tenant read (§7.3.3); on Postgres it re-scopes the FORCE'd
	// row-level-security policy on public.tenants through the
	// "*operator-list*" sentinel rather than a per-org org_id.
	ListTenants(ctx context.Context) ([]Tenant, error)
	// UpdateTenant writes a tenant's mutable configuration (Quota,
	// ExposeScopePreview, Active, and TrustFloor) and returns ErrTenantNotFound for an
	// unknown ID. It changes neither the ID nor the name; any Name on the
	// passed Tenant is ignored. It writes the whole mutable record, so the
	// PATCH handler overlays the supplied fields onto the current row
	// before calling it.
	UpdateTenant(ctx context.Context, t Tenant) error
	// UpdateTenantIf writes t's mutable record as UpdateTenant does, in one
	// store write, only while the stored mutable record (quota, the
	// scope-preview gate, the active state, and the trust floor) equals
	// expect's. It returns ErrTenantChanged, writing nothing, when they
	// differ, and ErrTenantNotFound for an unknown ID. The §7.3.3 PATCH
	// writes through it, so a PATCH cannot write back a floor that another
	// PATCH changed after the first one read the tenant. A floor that breaks
	// TrustFloor.Validate is refused by every tenant write.
	UpdateTenantIf(ctx context.Context, t Tenant, expect Tenant) error
	// DeactivateTenant sets a tenant's Active flag false without deleting
	// its data (§4.7.1 soft deactivation) and returns ErrTenantNotFound for
	// an unknown ID.
	DeactivateTenant(ctx context.Context, id string) error

	// Operator grants (§4.7.1 Operator role). An operator is an
	// instance-level identity authorized to manage tenants across the
	// instance. The grant carries no org id and lives outside any per-org
	// schema (a cross-org table on the SQL backends), read and written
	// through a privileged path rather than the per-org row-level-security
	// predicate.
	GrantOperator(ctx context.Context, identity string) error
	IsOperator(ctx context.Context, identity string) (bool, error)

	// Manifests
	PutManifest(ctx context.Context, rec ManifestRecord) error
	// PutManifestClaimed puts rec as PutManifest does, in one store write
	// that applies only while the live layer rec.Layer holds claim
	// (ClaimLayerIngest). It returns ErrIngestSuperseded, writing nothing,
	// otherwise, which covers a layer a later cycle claimed and one an
	// unregister soft-deleted, because DeleteLayerConfig clears the claim.
	// An empty claim puts unconditionally. An ingest cycle stores and
	// restores every version through it (§7.3.1 Removed artifacts).
	// The §7.3.2 events are recorded in the same write, and only when it
	// stores a new row or restores a removed one.
	PutManifestClaimed(ctx context.Context, rec ManifestRecord, claim string, events ...EventRecord) error
	// GetManifest and ListManifests return the live rows only: they exclude
	// a soft-deleted row and every row whose layer the store holds
	// soft-deleted (§8.4). GetManifest addresses one version of one layer's
	// copy, because a manifest row is keyed by tenant, layer, artifact, and
	// version (§13.4 Key migrations).
	GetManifest(ctx context.Context, tenantID, layerID, artifactID, version string) (ManifestRecord, error)
	ListManifests(ctx context.Context, tenantID string) ([]ManifestRecord, error)
	// ListLayerManifests returns the rows layerID contributed to tenantID,
	// ordered by artifact ID and then version. Without includeDeleted it
	// returns the live rows only, as ListManifests does; with it, every row
	// of the layer, soft-deleted ones included.
	ListLayerManifests(ctx context.Context, tenantID, layerID string, includeDeleted bool) ([]ManifestRecord, error)
	// ListManifestsInLayers returns the live rows of tenantID that the
	// layers in layerIDs contributed, of artifactID only when it is not
	// empty, ordered by artifact ID, version, and layer. It reads the key
	// ranges of the named layers alone, so an empty layerIDs returns no row.
	ListManifestsInLayers(ctx context.Context, tenantID string, layerIDs []string, artifactID string) ([]ManifestRecord, error)
	// RehashManifest replaces the content_hash and signature of one manifest
	// row, including a soft-deleted one, only when the stored content_hash
	// equals oldHash and the stored signature equals oldSignature. It returns
	// ErrNotFound when no row exists for the key and ErrImmutableViolation
	// when either condition fails. Its callers are the §13.4 stored-value
	// rewrite and the sign-stored-rows command, and the compare-and-swap
	// keeps a concurrent ingest, the same pass on a peer replica, or a second
	// command run from overwriting a hash or an envelope it did not read. A
	// call with oldSignature "" on an unchanged hash is the sign-once case: it
	// attaches a first envelope, and two replicas cannot both sign one row.
	// It is the only write to a stored content_hash after PutManifest, which
	// is the immutability anchor and refuses a differing hash for an
	// existing key, so no ingest path can repair a stored value.
	RehashManifest(ctx context.Context, tenantID, layerID, artifactID, version, oldHash, oldSignature, newHash, signature string) error
	// SetPackageDigest stores the §4.7.6 package digest of one manifest row,
	// including a soft-deleted one, only when the stored content_hash equals
	// contentHash, and changes no other column. It returns ErrNotFound when
	// no row exists for the key and ErrImmutableViolation when the stored
	// hash differs, so the §13.4 fill never writes a digest over a row whose
	// bytes changed after it read them.
	SetPackageDigest(ctx context.Context, tenantID, layerID, artifactID, version, contentHash, digest string) error
	// ListManifestsIncludingDeleted is ListManifests without the deleted_at
	// filter, so a migration reaches the rows a restored layer would serve.
	ListManifestsIncludingDeleted(ctx context.Context, tenantID string) ([]ManifestRecord, error)
	// PurgeDeprecatedVersions hard-deletes, in one tenant, each of the given
	// versions that is still deprecated with a DeprecatedAt before `before`,
	// implementing the §8.4 "Deprecated artifact versions: 90 days after the
	// deprecation flag is set" rule, with the §13.4 re-key entries of the
	// versions it removes. SelectExpiredDeprecated selects the versions; the
	// sweep deletes their vectors first. Returns the number of versions
	// removed.
	PurgeDeprecatedVersions(ctx context.Context, tenantID string, versions []ManifestRecord, before time.Time) (int, error)

	// Domains (§4.5 DOMAIN.md composition). A DOMAIN.md record follows the
	// lifecycle of the manifest rows of its layer (§7.3.1 Removed artifacts,
	// §8.4): DeleteLayerConfig tombstones the layer's records with the
	// layer, RestoreLayerConfig clears the tombstones the unregister set,
	// PurgeExpiredLayer deletes every record of a purged layer, and
	// PurgeExpiredArtifactRemovals every record of a registered layer
	// tombstoned before its cutoff.
	//
	// PutDomain upserts the record for a (tenant, layer, path) as a live
	// record. With a non-empty claim it applies only while the live layer
	// rec.Layer holds the claim, as PutManifestClaimed does, and returns
	// ErrIngestSuperseded, writing nothing, otherwise.
	// The §7.3.2 events are recorded in the same write.
	PutDomain(ctx context.Context, rec DomainRecord, claim string, events ...EventRecord) error
	// SoftDeleteDomains tombstones, at the given time, the live records of
	// layerID at paths: the records whose DOMAIN.md a completed ingest
	// cycle's snapshot no longer contains. With a non-empty claim it checks
	// the claim in the same store write and returns ErrIngestSuperseded,
	// changing nothing, when the live layer does not hold it.
	SoftDeleteDomains(ctx context.Context, tenantID, layerID string, paths []string, at time.Time, claim string) error
	// ListDomains returns every live domain record for the tenant so
	// LoadDomain can merge candidates across layers (§4.5.4). It excludes a
	// tombstoned record and every record of a layer the store holds
	// soft-deleted.
	ListDomains(ctx context.Context, tenantID string) ([]DomainRecord, error)
	// ListDomainsIncludingDeleted returns every DOMAIN.md record of the
	// tenant, live or tombstoned, with its tombstone, whatever its layer's
	// state: the §8.4 retention sweep reads it to delete the embeddings of the
	// records it purges.
	ListDomainsIncludingDeleted(ctx context.Context, tenantID string) ([]StoredDomain, error)

	// Dependencies
	//
	// PutDependency records edge. With a non-empty claim it applies only
	// while the live layer edge.Layer holds the claim, as PutManifestClaimed
	// does, and returns ErrIngestSuperseded, writing nothing, otherwise. The
	// reads below serve no edge that is tombstoned or whose layer is
	// soft-deleted (§8.4).
	PutDependency(ctx context.Context, tenantID string, edge DependencyEdge, claim string) error
	DependentsOf(ctx context.Context, tenantID, artifactID string) ([]DependencyEdge, error)
	// DependencySources returns each distinct (target, source, layer) of the
	// tenant's served edges of the §4.7.3 kinds delegates_to and mcpServers
	// whose target is one of targets, ordered by target, source, and layer,
	// for the "frequently-depended-on artifacts surface higher" ranking
	// signal. A search passes the IDs it ranks, so the read grows with those
	// IDs rather than with the tenant's edges, and an empty targets reads
	// nothing. The kind is dropped, so a source that names a target under
	// both kinds appears once per recording layer. A stored edge of any other
	// kind is not read. The registry counts the sources a caller's view
	// serves (§4.7.3 Visibility).
	DependencySources(ctx context.Context, tenantID string, targets []string) ([]DependencySource, error)

	// Admin grants
	GrantAdmin(ctx context.Context, g AdminGrant) error
	RevokeAdmin(ctx context.Context, userID, orgID string) error
	IsAdmin(ctx context.Context, userID, orgID string) (bool, error)
	// ListAdminGrants returns every admin grant for orgID, ordered by
	// UserID. Migration (§13.4 / §13.10 "admin grants ... are preserved")
	// enumerates grants here so they transfer to the target deployment.
	ListAdminGrants(ctx context.Context, orgID string) ([]AdminGrant, error)

	// Layer configs (§4.6 layer list, managed via the layer CLI).
	//
	// PutLayerConfig is the registration write. It inserts cfg, or replaces
	// the row the store holds for the layer, live or soft-deleted, with cfg,
	// DeletedAt included, so a registration under the ID of an unregistered
	// layer registers it again, and it increments the row's Revision. It
	// clears the layer's ingest claim, so a cycle of an earlier registration
	// stores and records nothing on this one (§7.3.1 Removed artifacts).
	// Besides RegisterLayerConfig, DeleteLayerConfig, RestoreLayerConfig, and
	// MigrateLayerConfig it is the only layer write that changes DeletedAt.
	// It applies whatever the row holds; a register and a registry start use
	// RegisterLayerConfig, which applies only to the row they read. A write
	// built from a row read earlier uses one of the writes below, which act
	// on a live row only (§7.3.1 Writes on an unregistered layer), apply only
	// while the row carries the Revision cfg carries, return ErrLayerChanged
	// otherwise (§7.3.1 Concurrent writes of a layer), and keep its
	// CreatedAt, LastIngestedRef, and LastIngestedAt as stored, because only
	// a cycle that holds the layer's claim records the last two (§7.3.1
	// Removed artifacts). The exception is a write that changes the stored
	// Ref of a git layer: in the same store write it empties LastIngestedRef
	// and clears the ingest claim, keeping LastIngestedAt (§7.3.1 Patch
	// semantics on the update body).
	PutLayerConfig(ctx context.Context, cfg LayerConfig) error
	// PutLayerConfigKeepingVisibility writes cfg over the live row of the
	// layer, except that the row keeps its visibility fields,
	// VisibilitySource, and VisibilityPending, so a write built from a row
	// read earlier does not put back a visibility another writer has changed
	// since. It keeps the row live whatever DeletedAt cfg carries, and it
	// returns ErrNotFound, writing nothing, when the store holds no live row
	// for the layer, absent or soft-deleted. Reorder and an update that
	// carries no visibility member use it (§4.7.11 Visibility of a
	// path-bootstrapped layer, §7.3.1 Writes on an unregistered layer).
	PutLayerConfigKeepingVisibility(ctx context.Context, cfg LayerConfig) error
	// PutDeclaredLayerConfig is the write a registry start makes over the
	// live row of a layer the registry configuration declares. It writes
	// every field of cfg that PutLayerConfig writes, the visibility fields
	// and Declared included, and keeps the row's CreatedAt, LastIngestedRef,
	// and LastIngestedAt as stored, so a start leaves the registration time
	// and the record of the last completed cycle, including one a cycle on
	// another replica records while the start runs. A write whose Ref, or
	// whose Repo compared without its URL userinfo, differs from the stored
	// one empties LastIngestedRef and clears the ingest claim in the same
	// store write, and keeps LastIngestedAt (§7.3.1 Declared layers). It
	// keeps the row live.
	// It returns ErrNotFound, writing nothing, when the store holds no live
	// row for the layer, and ErrLayerChanged, writing nothing, when the row
	// does not carry cfg's Revision, whatever its CreatedAt (§7.3.1 Declared
	// layers, Concurrent writes of a layer).
	PutDeclaredLayerConfig(ctx context.Context, cfg LayerConfig) error
	// RegisterLayerConfig is the registration write of a register and of a
	// registry start, applied only to the row the operation read. With read
	// nil it applies only while the store holds no row for the layer, live or
	// soft-deleted; with read set, only while the row carries read's Revision,
	// whether an unregister or a restore landed since or not. Otherwise it
	// returns ErrLayerChanged and writes nothing. With unlessLive it also
	// returns ErrLayerLive, writing nothing, when the row is live. It writes
	// cfg as PutLayerConfig does, tombstoning the rows still live under the
	// ID first when the row is not live, and reports whether it wrote over a
	// live row (§7.3.1 Concurrent writes of a layer, §8.4).
	RegisterLayerConfig(ctx context.Context, cfg LayerConfig, read *LayerConfig, unlessLive bool) (bool, error)
	// ReorderLayerConfigs writes the order of each layer orders names, and
	// nothing else of it, in one store write that applies only while each
	// named layer the store holds live, under the registration its CreatedAt
	// names, carries the Revision the reorder read. When one of them carries
	// another, it writes no order and returns ErrLayerChanged. A named layer
	// the store does not hold live, or holds under another registration, is
	// left as it is, and its ID is returned; the other layers are written
	// (§7.3.1 Concurrent writes of a layer, Writes on an unregistered layer).
	ReorderLayerConfigs(ctx context.Context, tenantID string, orders []LayerOrderWrite) ([]string, error)
	// SetLayerVisibilityIf sets the visibility members of the layer row,
	// live or soft-deleted, to next while they equal expect, and returns
	// ErrVisibilityChanged, changing nothing, otherwise, and ErrNotFound for
	// a row the store does not hold. Lists compare in their stored form.
	SetLayerVisibilityIf(ctx context.Context, tenantID, layerID string, expect, next VisibilityState) error
	// PutLayerConfigIf writes cfg over the live row of the layer, in one
	// store write, only while the row's visibility members equal expect. It
	// keeps the row live whatever DeletedAt cfg carries. It returns
	// ErrVisibilityChanged, writing nothing, when they differ, and
	// ErrNotFound, writing nothing, when the store holds no live row for the
	// layer. An update that carries a visibility member uses it, so a
	// refused write leaves the whole row as it was (§7.3.1).
	PutLayerConfigIf(ctx context.Context, cfg LayerConfig, expect VisibilityState) error
	// PutLayerConfigIfTrust writes cfg over the live row of the layer, in
	// one store write, only while the row's trust requirements equal expect
	// in their stored form, and returns ErrTrustRequirementsChanged, writing
	// nothing, when they differ, and ErrNotFound, writing nothing, when the
	// store holds no live row for the layer. With vis nil the write keeps the
	// held visibility members, as PutLayerConfigKeepingVisibility does; with
	// vis set it also applies only while they equal *vis, as
	// PutLayerConfigIf does. An update that carries
	// expected_trust_requirements uses it, so a requirement another writer
	// stored after the update's read is not dropped (§7.3.1).
	PutLayerConfigIfTrust(ctx context.Context, cfg LayerConfig, expect []TrustRequirement, vis *VisibilityState) error
	GetLayerConfig(ctx context.Context, tenantID, id string) (LayerConfig, error)
	ListLayerConfigs(ctx context.Context, tenantID string) ([]LayerConfig, error)
	// DeleteLayerConfig soft-deletes a layer per §8.4: the layer config
	// and every artifact ingested from it are tombstoned (DeletedAt set to
	// the current time) rather than hard-deleted, so they stay recoverable
	// for the 30-day window. Subsequent Get/List calls exclude them.
	DeleteLayerConfig(ctx context.Context, tenantID, id string) error
	// RestoreLayerConfig clears the soft-delete tombstone on a layer and
	// its artifacts, implementing the §8.4 admin recovery path. Returns
	// ErrNotFound when no soft-deleted layer matches.
	RestoreLayerConfig(ctx context.Context, tenantID, id string) error
	// ListDeletedLayerConfigs returns the tenant's soft-deleted layers so
	// an admin can see what is recoverable within the window.
	ListDeletedLayerConfigs(ctx context.Context, tenantID string) ([]LayerConfig, error)
	// TombstoneUnservedRows is the pass that each start and each retention
	// sweep run over the rows an earlier release left served (§8.4): across
	// every tenant, it tombstones each live row of rows that a layer the
	// store holds soft-deleted contributed, with that layer's unregister
	// time, and each live row of a layer the store does not hold, with at,
	// and returns the counts. It is idempotent.
	TombstoneUnservedRows(ctx context.Context, rows UnservedRows, at time.Time) (UnservedCount, error)
	// HasLegacyEdges reports whether the tenant holds a dependency edge that
	// names no layer and whose from artifact has no stored version naming no
	// layer: an edge an earlier release stored (§8.4).
	HasLegacyEdges(ctx context.Context, tenantID string) (bool, error)
	// RebuildLegacyEdges deletes those edges and records edges, each derived
	// from the stored version it names, with the version's layer and
	// soft-delete time as the version stands, and only when no edge with the
	// same endpoints, kind, and layer is stored, in one transaction (§8.4).
	// A tenant that holds no such edge by then is left unchanged.
	RebuildLegacyEdges(ctx context.Context, tenantID string, edges []VersionEdge) (LegacyEdgeRebuild, error)
	// PurgeExpiredLayer hard-deletes one layer soft-deleted before `before`:
	// its layer row, every row it contributed to the layer row tables (its
	// versions and dependency edges, live or soft-deleted), its §8.7 usage
	// counts, and its §4.7.2 vector outbox rows, and then the attestation
	// bundles no version links. It reports false, changing nothing, when the
	// layer is not soft-deleted before the cutoff. The §8.4 sweep calls it per
	// layer after the layer's vectors are deleted, so a layer whose vector
	// deletion fails is deferred alone.
	PurgeExpiredLayer(ctx context.Context, tenantID, layerID string, before time.Time) (bool, error)
	// PurgeExpiredArtifactRemovals hard-deletes, in one tenant, the versions
	// and DOMAIN.md records rows lists that are still soft-deleted in a layer
	// the store does not hold soft-deleted, and the dependency edges
	// tombstoned before rows.EdgesBefore in such a layer. The §8.4 sweep
	// selects the rows with SelectExpiredRemovals and deletes their vectors
	// first, so the purge acts on exactly the rows whose vectors it deleted.
	// Returns the number of versions removed.
	PurgeExpiredArtifactRemovals(ctx context.Context, tenantID string, rows RemovedRows) (int, error)
	// SetDomainEmbeddingPending marks or clears the pending deletion of one
	// layer's DOMAIN.md embedding at a path (§4.7).
	SetDomainEmbeddingPending(ctx context.Context, tenantID string, key DomainKey, pending bool) error
	// ListDomainEmbeddingsPending returns the tenant's marked embeddings.
	ListDomainEmbeddingsPending(ctx context.Context, tenantID string) ([]DomainKey, error)
	// VectorRekey reads and writes the §13.4 re-key work list.
	VectorRekey
	// SoftDeleteArtifacts tombstones, at the given time, every live manifest
	// row of tenantID that layerID contributed for one of artifactIDs: the
	// §7.3.1 removed-artifact case. Rows of other layers and rows already
	// tombstoned are unchanged. A later PutManifest of a tombstoned row's
	// (layer, artifact_id, version) with the same content hash restores the
	// row as that put states it, and a different hash is
	// ErrImmutableViolation; a put from another layer stores that layer's own
	// copy and leaves the tombstone as it is. When claim
	// is non-empty, the call first checks, in the transaction that tombstones,
	// that the live layer layerID holds claim (ClaimLayerIngest), and
	// otherwise returns ErrIngestSuperseded and changes nothing; it makes that
	// check even when artifactIDs is empty, which is how a cycle checks its
	// claim before it stores. An empty claim tombstones unconditionally.
	SoftDeleteArtifacts(ctx context.Context, tenantID, layerID string, artifactIDs []string, at time.Time, claim string) error
	// ClaimLayerIngest makes claim the live layer's ingest claim, superseding
	// the claim of every earlier §7.3.1 ingest cycle of the layer, and returns
	// the layer as stored and the claim it replaced, empty when the layer held
	// none. It returns ErrNotFound, claiming nothing, when no live layer
	// layerID exists. DeleteLayerConfig and the registration write clear the
	// claim, so a cycle in flight when the layer is unregistered never
	// matches again after a restore, and so does a write that changes the
	// layer's source (PutLayerConfig and PutDeclaredLayerConfig).
	ClaimLayerIngest(ctx context.Context, tenantID, layerID, claim string) (LayerConfig, string, error)
	// ReleaseLayerIngest hands a failed cycle's claim back: when the live
	// layer still holds claim, it holds previous again, so the cycle claim
	// displaced continues. A later claim, or an unregistered layer, is left
	// as it is.
	ReleaseLayerIngest(ctx context.Context, tenantID, layerID, claim, previous string) error
	// RecordLayerIngest sets the live layer's LastIngestedRef to ref and its
	// LastIngestedAt to at when the layer holds claim, and changes no other
	// field. It returns ErrIngestSuperseded, changing nothing, otherwise.
	// The §7.3.2 events are recorded in the same transaction, and only when
	// the record applies.
	RecordLayerIngest(ctx context.Context, tenantID, layerID, claim, ref string, at *time.Time, events ...EventRecord) error
	// WriteLayerAttestation writes the §4.7.11 attestation record of an ingest
	// cycle in one store write, while the live layer holds claim. A write that
	// advances the mark applies only while the stored mark and commit equal
	// the values the write read at its claim. It returns ErrIngestSuperseded,
	// changing nothing, when either condition fails.
	WriteLayerAttestation(ctx context.Context, tenantID, layerID, claim string, w AttestationWrite) error
	// WriteLayerVisibility applies w to the live layer while it holds claim
	// and its stored mark and commit equal mark and commit, the values the
	// cycle's attestation record write stored. It returns
	// ErrIngestSuperseded, changing nothing, when either condition fails.
	// It is the second visibility write of a cycle that passed the layer
	// step (§4.7.11 Visibility of a path-bootstrapped layer).
	WriteLayerVisibility(ctx context.Context, tenantID, layerID, claim string, mark time.Time, commit string, w VisibilityWrite) error
	// ClaimLayerIngestWithReset claims the live layer as ClaimLayerIngest
	// does and, in the same write, applies the §4.7.11 mark reset: it clears
	// the mark and sets the recorded commit to toCommit, empty for none. It
	// returns the layer as stored after the reset, the claim it replaced, and
	// the attestation record before the reset.
	ClaimLayerIngestWithReset(ctx context.Context, tenantID, layerID, claim, toCommit string) (LayerConfig, string, AttestationRecord, error)
	// PutLayerConfigWithReset writes cfg over the live row of the layer, as
	// PutLayerConfigIfTrust does under the conditions cond carries, and in
	// the same store write applies the §4.7.11 mark reset of a layer update:
	// it clears the mark and sets the recorded commit to toCommit, empty for
	// none, and keeps the rest of the record. It takes no ingest claim. A
	// write that changes the stored Ref of a git layer empties
	// LastIngestedRef and clears the claim as PutLayerConfig does, and any
	// other write keeps the claim, so a cycle that claimed the layer earlier
	// keeps it and its record write that advances the mark fails the
	// comparison of WriteLayerAttestation. It applies only while the row
	// carries cfg's Revision and increments it. It returns the attestation
	// record before the reset, and ErrNotFound, ErrLayerChanged,
	// ErrTrustRequirementsChanged, or ErrVisibilityChanged, writing nothing,
	// when the store holds no live row of cfg's registration, the row carries
	// another revision, or a condition fails (§7.3.1 Concurrent writes of a
	// layer, Patch semantics on the update body).
	PutLayerConfigWithReset(ctx context.Context, cfg LayerConfig, toCommit string, cond LayerWriteConditions) (AttestationRecord, error)
	// MigrateLayerConfig writes cfg as PutLayerConfig does and applies the
	// §13.4 copy rule to its attestation record in the same store write:
	// a target that holds no row for the layer, live or soft-deleted, takes
	// the mark and the commit of cfg.AttestationRecord, and a target record
	// takes them only under the rule migrationReplaces states.
	MigrateLayerConfig(ctx context.Context, cfg LayerConfig) (AttestationCopy, error)

	// WriteAttestations stores the bundles, links, and outcomes of w in one
	// store write (§4.7.11 Attestation storage). With a claim it applies only
	// while the live layer layerID holds claim, and returns
	// ErrIngestSuperseded, changing nothing, otherwise, which includes a
	// layer that no longer stores w.Policy; an empty claim applies the write
	// unconditionally and ignores layerID and w.Policy. The result names the
	// conditional link updates that applied.
	WriteAttestations(ctx context.Context, tenantID, layerID, claim string, w AttestationWrites) (AttestationWriteResult, error)
	// GetAttestation returns the stored bundle of digest, or ErrNotFound.
	GetAttestation(ctx context.Context, tenantID, digest string) (StoredAttestation, error)
	// ListAttestations returns every stored bundle of the tenant, by digest.
	ListAttestations(ctx context.Context, tenantID string) ([]StoredAttestation, error)
	// ListAttestationLinks returns the tenant's links that f selects, by
	// version, with the verified links of a version first.
	ListAttestationLinks(ctx context.Context, tenantID string, f LinkFilter) ([]AttestationLink, error)
	// ListRootRecords returns the §4.7.11 root record of every instance.
	ListRootRecords(ctx context.Context) ([]RootRecord, error)
	// ReplaceRootRecord writes next as the root record of its instance when
	// the stored record equals prev, nil for none, and reports whether it
	// wrote.
	ReplaceRootRecord(ctx context.Context, prev *RootRecord, next RootRecord) (bool, error)

	// Data-migration markers (§13.4). The §13.4 additive schema guarantee
	// does not cover the values stored under the schema, so a one-time
	// rewrite of stored values records that it has run and never runs twice
	// against one store.
	//
	// DataMigrationApplied reports whether the named one-time rewrite of
	// stored values has completed against this store. The marker is global
	// to the store rather than per tenant. The same table carries
	// deployment-level markers that are not data migrations, such as
	// DeploymentMarkerVerifiedIdentity.
	DataMigrationApplied(ctx context.Context, name string) (bool, error)
	// SetDataMigrationApplied records (applied true) or removes (applied
	// false) the named marker. Both directions are idempotent, so replicas
	// that finish the same pass together both succeed. The pass sets it.
	// podium admin migrate-to-standard, which copies rows another store
	// computed, removes it on the target so the rewrite runs again over the
	// copied rows: at the target's next start only when the target is the
	// SQLite store in the signing key file's directory, and otherwise
	// through sign-stored-rows.
	SetDataMigrationApplied(ctx context.Context, name string, applied bool) error
	// RecordRollbackFloor records the build's §13.4 floor record, leaving a
	// present record as it is, and in the same transaction the §8.6 audit
	// marker DeploymentMarkerAuditSchema2 when auditMarker is set or the
	// store was new when it was opened.
	RecordRollbackFloor(ctx context.Context, auditMarker bool) error
	// NewAtOpen reports whether the store held no manifest row and no
	// record in its table of completed data migrations when it was opened.
	// A run that finds its store new writes audit schema version 2 (§8.6).
	NewAtOpen() bool
	// ScaleLayerOrders multiplies the order of every stored layer of every
	// tenant, live or soft-deleted, by LayerOrderStep, in one transaction
	// that first claims the DataMigrationLayerOrderScale marker and changes
	// nothing when the marker is already set. It returns the number of
	// layers it scaled and whether it ran (§7.3.1 Declared layers).
	ScaleLayerOrders(ctx context.Context) (scaled int, ran bool, err error)

	// Semantic overlap records (§7.3.1). The registry derives them from the
	// search index and keeps them in the tenant's metadata store so a read
	// applies its threshold without querying the index.
	//
	// The records and computation entries are kept per copy (§4.6 Same-ID
	// copies): one layer's rows of an artifact ID.
	//
	// ReplaceOverlapRecords stores one successful computation of comp's
	// copy, comp.Layer and comp.ArtifactID: it removes every record of
	// tenantID that copy owns, stores recs, and upserts comp as the copy's
	// computation entry, in one transaction, so the copy's records always
	// come from one computation. Records other copies own, those of other
	// copies of the same ID included, are left in place, so a pair one side
	// found survives the other side's recomputation. Each record must be
	// owned by comp's copy and name a peer of another ID, or the call returns
	// ErrInvalidOverlapRecord and changes nothing. An empty recs leaves the
	// copy owning no record and still records the computation. When the
	// copy's stored entry is for another version and its ComputedAt is after
	// comp.ComputedAt, the call returns ErrOverlapSuperseded and changes
	// nothing, because a computation of a newer served version stored first.
	// Concurrent calls for one copy are serialized, so the copy's records
	// come from one of them.
	ReplaceOverlapRecords(ctx context.Context, tenantID string, comp OverlapComputation, recs []OverlapRecord) error
	// ListOverlapRecords returns every record of tenantID ordered by owner,
	// then peer, then the owner's layer and the peer's layer.
	ListOverlapRecords(ctx context.Context, tenantID string) ([]OverlapRecord, error)
	// ListOverlapComputations returns every computation entry of tenantID
	// ordered by artifact and then layer.
	ListOverlapComputations(ctx context.Context, tenantID string) ([]OverlapComputation, error)
	// DeleteOverlapArtifacts removes the records owned by and the computation
	// entries of each copy in copies, in one transaction, and leaves those of
	// every other copy of the same IDs. The sweep calls it for copies that
	// are no longer served; a record naming such a copy as its peer is
	// removed when its owner is recomputed.
	DeleteOverlapArtifacts(ctx context.Context, tenantID string, copies []OverlapCopy) error

	// Usage counts (§8.7): daily totals per layer, artifact, client,
	// and harness.
	//
	// AddUsageCounts adds each count's counters to the stored row of its
	// key, creating the row when none exists, in one transaction. Adding is
	// commutative, so replicas that flush to one store produce totals across
	// every replica. A count that names no day, layer, artifact, client
	// kind, or harness, carries a day that is not a YYYY-MM-DD date, or carries a
	// negative counter returns ErrInvalidUsageCount and changes nothing.
	AddUsageCounts(ctx context.Context, tenantID string, counts []UsageCount) error
	// ListUsageCounts returns the tenant's rows whose day lies from fromDay
	// to toDay, both YYYY-MM-DD dates and both included, ordered by day,
	// layer, artifact, client, and harness.
	ListUsageCounts(ctx context.Context, tenantID, fromDay, toDay string) ([]UsageCount, error)
	// SumUsageLoads returns the tenant's loads from fromDay to toDay, both
	// included, summed per layer and artifact across days, clients, and
	// harnesses. A pair with no loads in the range is absent, and the result
	// is ordered by layer and artifact.
	SumUsageLoads(ctx context.Context, tenantID, fromDay, toDay string) ([]UsageLoads, error)
	// SumUsage returns the tenant's rows that q selects, summed per group of
	// the key columns q names, with each group's latest day of loads and of
	// syncs, ordered by the grouped columns in byte order. A dimension
	// outside the UsageDim constants is an error. It returns sums rather than
	// rows, so its result is bounded by the number of groups rather than by
	// the number of stored rows in the range.
	SumUsage(ctx context.Context, tenantID string, q UsageSumQuery) ([]UsageSum, error)
	// DeleteUsageBefore removes the rows of every tenant whose day is before
	// day, a YYYY-MM-DD date, and returns the number removed.
	DeleteUsageBefore(ctx context.Context, day string) (int, error)

	// Audit volume (§4.7.8): one count of emitted audit events per tenant
	// and UTC day, shared by every replica.
	//
	// AddAuditVolume adds each day's events to the tenant's stored row of
	// that day, creating the row when none exists, in one transaction.
	// Adding is commutative, so replicas that flush to one store produce the
	// count across every replica. A day that is not a YYYY-MM-DD date or a
	// negative count returns ErrInvalidAuditVolume and changes nothing.
	AddAuditVolume(ctx context.Context, tenantID string, days []AuditVolumeDay) error
	// AuditVolume returns the tenant's stored count for day, a YYYY-MM-DD
	// date, or 0 when no row exists.
	AuditVolume(ctx context.Context, tenantID, day string) (int64, error)
	// DeleteAuditVolumeBefore removes the rows of every tenant whose day is
	// before day, a YYYY-MM-DD date, and returns the number removed.
	DeleteAuditVolumeBefore(ctx context.Context, day string) (int, error)
}

// DataMigrationContentHashFraming names the one-time rewrite of every stored
// content hash onto the §4.7.6 framed canonical serialization. The registry's
// first start on the new binary runs the pass and sets the marker when the
// store is the SQLite store in the signing key file's directory or holds no
// manifest row; for every other store, sign-stored-rows runs the pass and
// sets the marker, and a start refuses until it has. podium admin
// migrate-to-standard clears the marker on its target so the rewrite runs
// again over the rows it copied, by the same rule.
const DataMigrationContentHashFraming = "content-hash-framing"

// DataMigrationPackageDigest names the one-time fill of the §4.7.6 package
// digest of every stored row. Every start whose listener binds runs the fill
// while the marker is absent and sets it once every row holds its digest.
// podium admin migrate-to-standard clears it on its target, so the target's
// next start fills the rows the source stored without a digest.
//
// Spec: §13.4
const DataMigrationPackageDigest = "package-digest"

// DeploymentMarkerVerifiedIdentity names the record that an earlier registry
// start installed a request-time identity verifier. It lives in the same
// store-global marker table as the data-migration markers, because that table
// is the store's one place for deployment-level state: one row per deployment
// rather than per tenant, outside the per-org schemas on Postgres. Every start
// with a verifier sets it, a start without one is refused while it is set, and
// the acknowledged removal clears it. The in-memory store keeps nothing across
// restarts, so the record never outlives the process there and the refusal
// never applies to it.
//
// Spec: §13.10 (Identity provider removed between starts)
const DeploymentMarkerVerifiedIdentity = "identity-verified"

// SuiteName is the canonical name of the conformance suite (§9.3).
// Implementations import test/conformance/store and reference this
// constant in their test names so suite discovery is deterministic.
const SuiteName = "store.RegistryStore"

// VectorPending is one row in the §4.7.2 transactional vector outbox. It holds
// the composed embedding text for a (tenant, artifact, version) whose vector
// has not yet been written to an external backend, plus the retry bookkeeping
// the drain worker maintains.
type VectorPending struct {
	TenantID   string
	ArtifactID string
	Version    string
	// Layer is the layer of the manifest the row was queued with. The drain
	// worker records it on the vector row, which the §4.7 vector query
	// filters on. The store writes the manifest's layer whatever the value
	// the caller passes. A row queued by a release that kept no layer reads
	// back empty.
	Layer string
	// Text is the composed embedding text the drain worker embeds and puts to
	// the external backend.
	Text string
	// EnqueuedAt is when the row was committed alongside the manifest. The
	// drain worker uses the oldest EnqueuedAt to compute outbox age for the
	// vector.outbox_lagging signal.
	EnqueuedAt time.Time
	// Attempts counts drain attempts so the worker can back off and, after a
	// ceiling, surface a stuck row.
	Attempts int
	// NextRetryAt gates when the worker may try the row again (exponential
	// backoff). A row is eligible when NextRetryAt is not after now.
	NextRetryAt time.Time
	// LastError is the most recent drain failure, retained for diagnostics.
	LastError string
	// Held marks a row the drain worker keeps for a layer that is
	// unregistered but not purged (§4.7). VectorOutboxStats leaves held rows
	// out, so they never raise vector.outbox_lagging.
	Held bool
	// EnqueueID identifies the enqueue that wrote the row. Each enqueue of
	// the row writes a new one, and MarkVectorPendingDone removes the row
	// only while it still carries the identity the attempt read, so a row
	// queued again during an attempt stays queued (§4.7). A row an earlier
	// build queued reads back empty.
	EnqueueID string
}

// VectorPendingKey identifies one row of a tenant's §4.7.2 vector outbox by
// the layer, artifact, and version whose vector is not yet written. A row a
// release before the per-layer keys queued, and that no manifest row named
// when the key migration ran, keeps an empty Layer.
//
// Spec: §13.4 (Key migrations)
type VectorPendingKey struct {
	Layer      string
	ArtifactID string
	Version    string
}

// VectorOutbox is the §4.7.2 transactional-outbox capability a RegistryStore
// backend may implement so ingest against an external vector backend commits
// the manifest and a vector_pending row atomically, and a background worker
// reconciles the backend without ingest blocking on it. Collocated backends
// (pgvector, sqlite-vec) keep the inline fast path and do not need this. A
// caller probes for it with a type assertion on the Store.
type VectorOutbox interface {
	// PutManifestWithVectorPending commits the manifest and the vector_pending
	// row in a single transaction, so a crash never leaves a stored artifact
	// without a queued embedding. It enforces the same immutability invariant
	// as PutManifest; on an idempotent re-ingest (same content hash) the row is
	// upserted so a previously-drained artifact is re-queued only when its
	// content actually changed. A non-empty claim makes the transaction
	// conditional on it as PutManifestClaimed is, returning
	// ErrIngestSuperseded and writing nothing when the live layer rec.Layer
	// does not hold it.
	PutManifestWithVectorPending(ctx context.Context, rec ManifestRecord, pending VectorPending, claim string, events ...EventRecord) error
	// ListVectorPending returns up to limit rows eligible for a drain attempt
	// (NextRetryAt not after now), oldest first.
	ListVectorPending(ctx context.Context, limit int, now time.Time) ([]VectorPending, error)
	// ListVectorPendingKeys returns the key of every row of tenantID's
	// outbox, whatever its NextRetryAt, in no particular order. The §7.3.1
	// startup pass and sweep read it once per pass to skip the artifacts
	// whose vectors the outbox has not written yet.
	ListVectorPendingKeys(ctx context.Context, tenantID string) ([]VectorPendingKey, error)
	// MarkVectorPendingDone removes the row after a successful backend write,
	// only while the row still carries enqueueID, the EnqueueID the attempt
	// read. The row is addressed by its key, whose layer is the Layer
	// ListVectorPending returned for it.
	MarkVectorPendingDone(ctx context.Context, tenantID, layerID, artifactID, version, enqueueID string) error
	// MarkVectorPendingRetry records a failed attempt: it increments Attempts,
	// sets NextRetryAt, and stores the error.
	MarkVectorPendingRetry(ctx context.Context, tenantID, layerID, artifactID, version string, nextRetryAt time.Time, errMsg string) error
	// MarkVectorPendingHeld records that the drain held the row for an
	// unregistered layer: it increments Attempts, sets NextRetryAt, stores
	// the reason, and sets Held. MarkVectorPendingRetry and a new enqueue of
	// the row clear Held (§4.7).
	MarkVectorPendingHeld(ctx context.Context, tenantID, layerID, artifactID, version string, nextRetryAt time.Time, reason string) error
	// EnqueueVectorPending queues one row for an embedding, replacing the
	// version's row: a new row with no attempt, held false, and the given
	// times, which default to now. The §13.4 re-key drain queues through it
	// a row whose vector it cannot move or may have replaced.
	EnqueueVectorPending(ctx context.Context, p VectorPending) error
	// VectorOutboxStats returns the current outbox depth and the oldest
	// EnqueuedAt across pending rows that are not held (zero time when there
	// are none), for the §13.8 depth gauge and the vector.outbox_lagging
	// threshold.
	VectorOutboxStats(ctx context.Context) (depth int, oldest time.Time, err error)
}

// classifyExistingManifest decides a put that found rec's (tenant, layer,
// artifact, version) already stored and did not revive it. The key names the
// layer, so the stored row is rec's layer's copy of the version: a different
// content hash is an immutability violation, and the same bytes put again are
// a no-op. A row of another layer never holds the key, so two layers can each
// hold one artifact version with different bytes.
//
// Spec: §4.7 (Version immutability invariant), §7.3.1 (Ingest cases, Rows of
// other layers)
func classifyExistingManifest(rec ManifestRecord, hash string) error {
	if hash != rec.ContentHash {
		return ErrImmutableViolation
	}
	return nil
}
