package store

import (
	"context"
	"database/sql"
	"errors"
	"sort"
	"sync"
	"time"
)

// Memory is an in-memory Store implementation used by tests and
// standalone bootstrapping. Production code uses SQLite or Postgres.
type Memory struct {
	// changeEvents is the §7.6 change-event log, guarded by its own mutex.
	changeEvents memChangeEvents

	mu      sync.Mutex
	tenants map[string]Tenant
	// manifests is keyed by the per-layer key of a row (manifestKey).
	manifests map[manifestKey]ManifestRecord
	deps      map[string][]storedEdge
	admins    map[string]AdminGrant // key: userID + "/" + orgID
	// operators holds instance-level operator grants (§4.7.1 Operator
	// role), keyed by identity with no org scope.
	operators map[string]bool
	layers    map[string]LayerConfig // key: tenantID + "/" + id
	domains   map[domainKey]storedDomain
	// vectorPending is the §4.7.2 transactional vector outbox, keyed like
	// manifests.
	vectorPending map[manifestKey]VectorPending
	// vectorRekey is the §13.4 re-key work list of the managed vector
	// backends, keyed by tenant and row.
	vectorRekey map[vectorRekeyKey]VectorRekeyEntry
	// vectorRekeyMarked holds the entries a writer marked.
	vectorRekeyMarked map[vectorRekeyKey]bool
	// domainEmbeddingsPending names the DOMAIN.md embeddings whose deletion
	// is pending (§4.7).
	domainEmbeddingsPending map[domainKey]bool
	// migrations holds the §13.4 data-migration markers, keyed by name. It
	// is store-wide rather than per tenant, and mu guards it like every
	// other map here.
	migrations map[string]bool
	// newAtOpen is always true: an in-memory store keeps nothing across
	// restarts, so it is new at every start and its first floor record
	// carries the §8.6 audit marker.
	newAtOpen bool
	// background holds the §13.1.3 run claims and deployment flags, under
	// its own lock.
	background backgroundState
	// overlaps holds the §7.3.1 semantic overlap records per tenant, keyed by
	// the owner's copy and the peer's copy, and overlapRuns the computation
	// entries per tenant, keyed by copy.
	overlaps    map[string]map[overlapKey]OverlapRecord
	overlapRuns map[string]map[OverlapCopy]OverlapComputation
	// usage holds the §8.7 daily usage rows per tenant.
	usage map[string]map[usageKey]UsageCount
	// auditVolume holds the §4.7.8 daily audit-event counts by tenant and
	// then by UTC day.
	auditVolume map[string]map[string]int64
	// ingestClaims holds each layer's §7.3.1 ingest claim, keyed like layers.
	// It sits apart from layers so PutLayerConfig, which stores the caller's
	// config whole, keeps it.
	ingestClaims map[string]string
	// att holds the §4.7.11 bundles, links, and root records.
	att *memoryAttestations
	// scim holds the §6.3.1 SCIM directory of each tenant, with its own
	// per-tenant locks.
	scim memSCIM
	// hooks holds the §7.3.2 webhook receivers, event records, and delivery
	// records.
	hooks memWebhooks
}

// NewMemory returns a fresh in-memory Store.
func NewMemory() *Memory {
	return &Memory{
		tenants:       map[string]Tenant{},
		manifests:     map[manifestKey]ManifestRecord{},
		deps:          map[string][]storedEdge{},
		admins:        map[string]AdminGrant{},
		operators:     map[string]bool{},
		layers:        map[string]LayerConfig{},
		domains:       map[domainKey]storedDomain{},
		vectorPending: map[manifestKey]VectorPending{},
		migrations:    map[string]bool{},
		overlaps:      map[string]map[overlapKey]OverlapRecord{},
		overlapRuns:   map[string]map[OverlapCopy]OverlapComputation{},
		usage:         map[string]map[usageKey]UsageCount{},
		auditVolume:   map[string]map[string]int64{},
		ingestClaims:  map[string]string{},
		scim:          memSCIM{dirs: map[string]*memSCIMDir{}},
		hooks:         newMemWebhooks(),
		newAtOpen:     true,
	}
}

// manifestKey is the per-layer key of a manifest row and of its outbox row:
// the tenant, the layer, the artifact, and the version. Two layers' copies of
// one artifact version are two keys.
//
// Spec: §4.6 (Same-ID copies), §13.4 (Key migrations)
type manifestKey struct {
	tenant, layer, artifact, version string
}

// mkey returns the per-layer key of a row.
func mkey(tenantID, layerID, artifactID, version string) manifestKey {
	return manifestKey{tenant: tenantID, layer: layerID, artifact: artifactID, version: version}
}

// rowKey returns the per-layer key of rec.
func rowKey(rec ManifestRecord) manifestKey {
	return mkey(rec.TenantID, rec.Layer, rec.ArtifactID, rec.Version)
}

// CreateTenant inserts a new tenant. It is idempotent: creating an
// already-present ID is a no-op that leaves the stored tenant unchanged,
// matching the SQLite INSERT OR IGNORE and Postgres ON CONFLICT (id) DO
// NOTHING backends.
func (s *Memory) CreateTenant(_ context.Context, t Tenant) error {
	if err := checkTenantFloor(t); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.tenants[t.ID]; exists {
		return nil
	}
	// A created tenant is active. The SQL backends achieve this through the
	// active-column default; Memory sets it explicitly because the zero
	// value of Active is false (§4.7.1).
	t.Active = true
	t.TrustFloor = t.TrustFloor.Clone()
	s.tenants[t.ID] = t
	return nil
}

// GetTenant returns the tenant or ErrTenantNotFound.
func (s *Memory) GetTenant(_ context.Context, id string) (Tenant, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.tenants[id]
	if !ok {
		return Tenant{}, ErrTenantNotFound
	}
	t.TrustFloor = t.TrustFloor.Clone()
	return t, nil
}

// ListTenants returns every provisioned tenant, ordered by ID.
func (s *Memory) ListTenants(_ context.Context) ([]Tenant, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Tenant, 0, len(s.tenants))
	for _, t := range s.tenants {
		t.TrustFloor = t.TrustFloor.Clone()
		out = append(out, t)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// UpdateTenant writes a tenant's mutable configuration (Quota,
// ExposeScopePreview, Active, TrustFloor) and preserves the ID and name. An unknown ID
// returns ErrTenantNotFound.
func (s *Memory) UpdateTenant(_ context.Context, t Tenant) error {
	if err := checkTenantFloor(t); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.updateTenantLocked(t)
}

// UpdateTenantIf writes t only while the stored mutable record equals
// expect's.
//
// Spec: §7.3.3
func (s *Memory) UpdateTenantIf(_ context.Context, t Tenant, expect Tenant) error {
	if err := checkTenantFloor(t); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	cur, ok := s.tenants[t.ID]
	if !ok {
		return ErrTenantNotFound
	}
	if !sameMutableTenant(cur, expect) {
		return ErrTenantChanged
	}
	return s.updateTenantLocked(t)
}

// updateTenantLocked writes t's mutable record; s.mu is held.
func (s *Memory) updateTenantLocked(t Tenant) error {
	cur, ok := s.tenants[t.ID]
	if !ok {
		return ErrTenantNotFound
	}
	cur.Quota = t.Quota
	cur.ExposeScopePreview = t.ExposeScopePreview
	cur.Active = t.Active
	cur.TrustFloor = t.TrustFloor.Clone()
	s.tenants[t.ID] = cur
	return nil
}

// DeactivateTenant sets a tenant's Active flag false without deleting its
// data. An unknown ID returns ErrTenantNotFound.
func (s *Memory) DeactivateTenant(_ context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	cur, ok := s.tenants[id]
	if !ok {
		return ErrTenantNotFound
	}
	cur.Active = false
	s.tenants[id] = cur
	return nil
}

// PutManifest enforces the immutability invariant: the same
// (tenant, id, version) with a different content hash is rejected.
func (s *Memory) PutManifest(ctx context.Context, rec ManifestRecord) error {
	return s.PutManifestClaimed(ctx, rec, "")
}

// PutManifestClaimed puts rec as PutManifest does while the live layer
// rec.Layer holds claim, checked under the store lock. An empty claim puts
// unconditionally.
//
// Spec: §7.3.1 (Removed artifacts)
func (s *Memory) PutManifestClaimed(_ context.Context, rec ManifestRecord, claim string, events ...EventRecord) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if claim != "" && !s.holdsClaimLocked(rec.TenantID, rec.Layer, claim) {
		return ErrIngestSuperseded
	}
	return s.placeManifestLocked(rec, nil, events)
}

// placeManifestLocked is the put PutManifest and PutManifestWithVectorPending
// share, under the store lock. It stores rec, restores a
// tombstoned row of rec's layer with rec's hash, or classifies the row that
// holds the key. With pending set, it writes the outbox row when it stored or
// restored the manifest, and not on an idempotent put; the §7.3.2 event
// records follow the same rule.
func (s *Memory) placeManifestLocked(rec ManifestRecord, pending *VectorPending, events []EventRecord) error {
	write, err := s.putDecisionLocked(rec)
	if err != nil || !write {
		return err
	}
	if err := s.checkEventsLocked(events); err != nil {
		return err
	}
	s.writeManifestLocked(rec, pending)
	s.addEventsLocked(events)
	return nil
}

// putDecisionLocked classifies a put of rec against the row that holds its
// key: write is true for a free key and for a tombstoned row of rec's layer
// with rec's hash, which the put restores, and false for the same bytes put
// again on a live row, an idempotent no-op whose outbox row stands. A
// refused put returns the classification's error.
func (s *Memory) putDecisionLocked(rec ManifestRecord) (write bool, err error) {
	existing, ok := s.manifests[rowKey(rec)]
	if !ok {
		return true, nil
	}
	if err := classifyExistingManifest(rec, existing.ContentHash); err != nil {
		return false, err
	}
	// Spec: §7.3.1 (Removed artifacts) — the same bytes put again by the
	// layer that contributed a tombstoned row restore it as this put states
	// it, and a restored row is queued again, as a new one is.
	return existing.DeletedAt != nil, nil
}

// writeManifestLocked stores rec, and pending when it is set, under rec's key.
func (s *Memory) writeManifestLocked(rec ManifestRecord, pending *VectorPending) {
	stampDeprecation(&rec)
	key := rowKey(rec)
	s.manifests[key] = rec
	if pending != nil {
		p := *pending
		p.Layer = rec.Layer
		p.Held = false
		p.EnqueueID = newEnqueueID()
		s.vectorPending[key] = p
	}
}

// PutManifestWithVectorPending commits the manifest and the §4.7.2 outbox row
// atomically (under the single store lock). The pending row is written only
// when the manifest is newly inserted, so an idempotent re-ingest does not
// re-queue an unchanged artifact.
func (s *Memory) PutManifestWithVectorPending(_ context.Context, rec ManifestRecord, pending VectorPending, claim string, events ...EventRecord) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if claim != "" && !s.holdsClaimLocked(rec.TenantID, rec.Layer, claim) {
		return ErrIngestSuperseded
	}
	return s.placeManifestLocked(rec, &pending, events)
}

// ListVectorPending returns up to limit eligible outbox rows, oldest first.
func (s *Memory) ListVectorPending(_ context.Context, limit int, now time.Time) ([]VectorPending, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]VectorPending, 0, len(s.vectorPending))
	for _, p := range s.vectorPending {
		if !p.NextRetryAt.After(now) {
			out = append(out, p)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].EnqueuedAt.Before(out[j].EnqueuedAt) })
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// ListVectorPendingKeys returns the key of every outbox row of tenantID.
func (s *Memory) ListVectorPendingKeys(_ context.Context, tenantID string) ([]VectorPendingKey, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []VectorPendingKey
	for _, p := range s.vectorPending {
		if p.TenantID == tenantID {
			out = append(out, VectorPendingKey{Layer: p.Layer, ArtifactID: p.ArtifactID, Version: p.Version})
		}
	}
	return out, nil
}

// pendingLocked returns the outbox row of the per-layer key. The caller holds
// s.mu.
//
// Spec: §13.4 (Key migrations)
func (s *Memory) pendingLocked(tenantID, layerID, artifactID, version string) (VectorPending, bool) {
	p, ok := s.vectorPending[mkey(tenantID, layerID, artifactID, version)]
	return p, ok
}

// MarkVectorPendingDone removes a drained outbox row.
func (s *Memory) MarkVectorPendingDone(_ context.Context, tenantID, layerID, artifactID, version, enqueueID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if p, ok := s.pendingLocked(tenantID, layerID, artifactID, version); ok && p.EnqueueID == enqueueID {
		delete(s.vectorPending, mkey(tenantID, layerID, artifactID, version))
	}
	return nil
}

// MarkVectorPendingRetry records a failed drain attempt with backoff.
func (s *Memory) MarkVectorPendingRetry(_ context.Context, tenantID, layerID, artifactID, version string, nextRetryAt time.Time, errMsg string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := mkey(tenantID, layerID, artifactID, version)
	p, ok := s.pendingLocked(tenantID, layerID, artifactID, version)
	if !ok {
		return nil
	}
	p.Attempts++
	p.NextRetryAt = nextRetryAt
	p.LastError = errMsg
	p.Held = false
	s.vectorPending[key] = p
	return nil
}

// MarkVectorPendingHeld records that the drain held the row for an
// unregistered layer.
//
// Spec: §4.7
func (s *Memory) MarkVectorPendingHeld(_ context.Context, tenantID, layerID, artifactID, version string, nextRetryAt time.Time, reason string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := mkey(tenantID, layerID, artifactID, version)
	p, ok := s.pendingLocked(tenantID, layerID, artifactID, version)
	if !ok {
		return nil
	}
	p.Attempts++
	p.NextRetryAt = nextRetryAt
	p.LastError = reason
	p.Held = true
	s.vectorPending[key] = p
	return nil
}

// VectorOutboxStats returns the depth and the oldest enqueue time of the
// outbox rows that are not held.
func (s *Memory) VectorOutboxStats(_ context.Context) (int, time.Time, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var oldest time.Time
	depth := 0
	for _, p := range s.vectorPending {
		if p.Held {
			continue
		}
		depth++
		if oldest.IsZero() || p.EnqueuedAt.Before(oldest) {
			oldest = p.EnqueuedAt
		}
	}
	return depth, oldest, nil
}

// GetManifest returns the layer's copy of the version or ErrNotFound.
//
// Spec: §13.4 (Key migrations)
func (s *Memory) GetManifest(_ context.Context, tenantID, layerID, artifactID, version string) (ManifestRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, ok := s.manifests[mkey(tenantID, layerID, artifactID, version)]
	if !ok || rec.DeletedAt != nil || s.layerUnregisteredLocked(tenantID, rec.Layer) {
		// A soft-deleted manifest, and one of an unregistered layer, is
		// hidden from normal reads (§8.4).
		return ManifestRecord{}, ErrNotFound
	}
	return rec, nil
}

// layerUnregisteredLocked reports whether the store holds layerID's row
// soft-deleted. The caller holds s.mu.
//
// Spec: §8.4 — no read serves a row of an unregistered layer, whatever the
// state of the row itself.
func (s *Memory) layerUnregisteredLocked(tenantID, layerID string) bool {
	cfg, ok := s.layers[layerKey(tenantID, layerID)]
	return ok && cfg.DeletedAt != nil
}

// RehashManifest rewrites one row's content hash and signature under the
// compare-and-swap the Store interface documents. It reaches a soft-deleted
// row, because the §13.4 migration rewrites the rows a restore would bring
// back.
func (s *Memory) RehashManifest(_ context.Context, tenantID, layerID, artifactID, version, oldHash, oldSignature, newHash, signature string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := mkey(tenantID, layerID, artifactID, version)
	rec, ok := s.manifests[key]
	if !ok {
		return ErrNotFound
	}
	if rec.ContentHash != oldHash || rec.Signature != oldSignature {
		return ErrImmutableViolation
	}
	rec.ContentHash = newHash
	rec.Signature = signature
	s.manifests[key] = rec
	return nil
}

// SetPackageDigest stores one row's package digest under the content-hash
// condition the Store interface documents. It reaches a soft-deleted row,
// because the §13.4 fill covers the rows a restore would bring back.
func (s *Memory) SetPackageDigest(_ context.Context, tenantID, layerID, artifactID, version, contentHash, digest string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := mkey(tenantID, layerID, artifactID, version)
	rec, ok := s.manifests[key]
	if !ok {
		return ErrNotFound
	}
	if rec.ContentHash != contentHash {
		return ErrImmutableViolation
	}
	rec.PackageDigest = digest
	s.manifests[key] = rec
	return nil
}

// ListManifests returns every manifest for the tenant in stable order.
func (s *Memory) ListManifests(_ context.Context, tenantID string) ([]ManifestRecord, error) {
	return s.listManifests(tenantID, false)
}

// ListManifestsIncludingDeleted returns the tenant's manifests without the
// §8.4 tombstone filter, so the §13.4 stored-value migration reaches the rows
// a restored layer would serve.
func (s *Memory) ListManifestsIncludingDeleted(_ context.Context, tenantID string) ([]ManifestRecord, error) {
	return s.listManifests(tenantID, true)
}

// DataMigrationApplied reports whether the named §13.4 stored-value rewrite
// has completed against this store.
func (s *Memory) DataMigrationApplied(_ context.Context, name string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.migrations[name], nil
}

// SetDataMigrationApplied records or removes the named marker. Both
// directions are idempotent.
func (s *Memory) SetDataMigrationApplied(_ context.Context, name string, applied bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if applied {
		s.migrations[name] = true
		return nil
	}
	delete(s.migrations, name)
	return nil
}

func (s *Memory) listManifests(tenantID string, includeDeleted bool) ([]ManifestRecord, error) {
	return s.selectManifests(tenantID, includeDeleted, func(ManifestRecord) bool { return true }), nil
}

// selectManifests returns the tenant's rows that keep admits, live rows only
// unless includeDeleted, ordered by artifact ID, version, and layer.
func (s *Memory) selectManifests(tenantID string, includeDeleted bool, keep func(ManifestRecord) bool) []ManifestRecord {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []ManifestRecord
	for _, rec := range s.manifests {
		if rec.TenantID == tenantID && keep(rec) && (includeDeleted || (rec.DeletedAt == nil && !s.layerUnregisteredLocked(tenantID, rec.Layer))) {
			out = append(out, rec)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].ArtifactID != out[j].ArtifactID {
			return out[i].ArtifactID < out[j].ArtifactID
		}
		if out[i].Version != out[j].Version {
			return out[i].Version < out[j].Version
		}
		return out[i].Layer < out[j].Layer
	})
	return out
}

// domainKey identifies one DOMAIN.md record. It is a struct, so a layer ID
// and a path that both hold "/" cannot name the record of another layer, as
// "notes/x" with "y" and "notes" with "x/y" would in one joined string.
type domainKey struct {
	tenantID, layer, path string
}

// storedDomain is a DOMAIN.md record with its §8.4 tombstone.
type storedDomain struct {
	rec       DomainRecord
	deletedAt *time.Time
}

// PutDomain upserts the DOMAIN.md record for a (tenant, layer, path) as a
// live record while the live layer holds claim, checked under the store lock.
// An empty claim writes unconditionally.
func (s *Memory) PutDomain(_ context.Context, rec DomainRecord, claim string, events ...EventRecord) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if claim != "" && !s.holdsClaimLocked(rec.TenantID, rec.Layer, claim) {
		return ErrIngestSuperseded
	}
	if err := s.checkEventsLocked(events); err != nil {
		return err
	}
	s.domains[domainKey{rec.TenantID, rec.Layer, rec.Path}] = storedDomain{rec: rec}
	s.addEventsLocked(events)
	return nil
}

// SoftDeleteDomains tombstones the live DOMAIN.md records layerID holds at
// paths, while the live layer holds claim (§7.3.1 removed artifacts).
func (s *Memory) SoftDeleteDomains(_ context.Context, tenantID, layerID string, paths []string, at time.Time, claim string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if claim != "" && !s.holdsClaimLocked(tenantID, layerID, claim) {
		return ErrIngestSuperseded
	}
	at = at.UTC()
	for _, p := range paths {
		key := domainKey{tenantID, layerID, p}
		if d, ok := s.domains[key]; ok && d.deletedAt == nil {
			stamp := at
			d.deletedAt = &stamp
			s.domains[key] = d
		}
	}
	return nil
}

// ListDomains returns every live domain record for the tenant in a stable
// order (path, then layer). A tombstoned record and a record of an
// unregistered layer are left out (§8.4).
func (s *Memory) ListDomains(_ context.Context, tenantID string) ([]DomainRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []DomainRecord
	for k, d := range s.domains {
		if k.tenantID == tenantID && d.deletedAt == nil && !s.layerUnregisteredLocked(tenantID, k.layer) {
			out = append(out, d.rec)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Path != out[j].Path {
			return out[i].Path < out[j].Path
		}
		return out[i].Layer < out[j].Layer
	})
	return out, nil
}

// PutDependency records a dependency edge while the live layer edge.Layer
// holds claim, checked under the store lock. An empty claim records it
// unconditionally.
func (s *Memory) PutDependency(_ context.Context, tenantID string, edge DependencyEdge, claim string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if claim != "" && !s.holdsClaimLocked(tenantID, edge.Layer, claim) {
		return ErrIngestSuperseded
	}
	s.deps[tenantID] = append(s.deps[tenantID], storedEdge{edge: edge})
	return nil
}

// servedEdgesLocked returns the tenant's edges that are not tombstoned and
// whose layer is not soft-deleted. The caller holds s.mu.
//
// Spec: §8.4, §4.7.3
func (s *Memory) servedEdgesLocked(tenantID string) []DependencyEdge {
	var out []DependencyEdge
	for _, e := range s.deps[tenantID] {
		if e.deletedAt == nil && !s.layerUnregisteredLocked(tenantID, e.edge.Layer) {
			out = append(out, e.edge)
		}
	}
	return out
}

// DependentsOf returns every §4.7.3 edge ending at artifactID.
func (s *Memory) DependentsOf(_ context.Context, tenantID, artifactID string) ([]DependencyEdge, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []DependencyEdge
	for _, e := range s.servedEdgesLocked(tenantID) {
		if e.To == artifactID && isIndexedEdgeKind(e.Kind) {
			out = append(out, e)
		}
	}
	return out, nil
}

// DependencySources returns each distinct (target, source, layer) of the
// tenant's served §4.7.3 edges that end at one of targets (§4.7.3). An edge
// of a kind §4.7.3 does not define is not read.
func (s *Memory) DependencySources(_ context.Context, tenantID string, targets []string) ([]DependencySource, error) {
	want := make(map[string]bool, len(targets))
	for _, id := range targets {
		want[id] = true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	seen := map[DependencySource]bool{}
	var out []DependencySource
	for _, e := range s.servedEdgesLocked(tenantID) {
		src := DependencySource{Target: e.To, From: e.From, Layer: e.Layer}
		if !want[e.To] || !isIndexedEdgeKind(e.Kind) || seen[src] {
			continue
		}
		seen[src] = true
		out = append(out, src)
	}
	sortDependencySources(out)
	return out, nil
}

// RevokeAdmin removes the admin grant; missing key is a no-op.
func (s *Memory) RevokeAdmin(_ context.Context, userID, orgID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.admins, userID+"/"+orgID)
	return nil
}

// GrantAdmin records an admin grant.
func (s *Memory) GrantAdmin(_ context.Context, g AdminGrant) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if g.Granted.IsZero() {
		g.Granted = time.Now().UTC()
	}
	s.admins[g.UserID+"/"+g.OrgID] = g
	return nil
}

// IsAdmin checks the admin grant table.
func (s *Memory) IsAdmin(_ context.Context, userID, orgID string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.admins[userID+"/"+orgID]
	return ok, nil
}

// ListAdminGrants returns every grant for orgID, ordered by UserID.
func (s *Memory) ListAdminGrants(_ context.Context, orgID string) ([]AdminGrant, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []AdminGrant
	for _, g := range s.admins {
		if g.OrgID == orgID {
			out = append(out, g)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].UserID < out[j].UserID })
	return out, nil
}

// GrantOperator records an instance-level operator grant (§4.7.1 Operator
// role). The key is an identity with no org scope.
func (s *Memory) GrantOperator(_ context.Context, identity string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.operators[identity] = true
	return nil
}

// IsOperator reports whether the identity holds an operator grant.
func (s *Memory) IsOperator(_ context.Context, identity string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.operators[identity], nil
}

func layerKey(tenantID, id string) string { return tenantID + "/" + id }

// PutLayerConfig is the registration write: it inserts the row, or replaces
// the held row, live or soft-deleted, with cfg, its tombstone included. The
// map holds the registered bytes in Repo and no RegisteredRepo. The memory store has no
// repo_userinfo slot and nothing reads its map but this file, so it does not
// take the two-column form the SQL stores write.
//
// Spec: §7.3.1 (Repository credentials)
func (s *Memory) PutLayerConfig(_ context.Context, cfg LayerConfig) error {
	_, err := s.registerLayer(cfg, func(LayerConfig, bool) error { return nil })
	return err
}

// RegisterLayerConfig is the registration write of the row the operation
// read, under the store lock.
//
// Spec: §7.3.1 (Concurrent writes of a layer), §8.4
func (s *Memory) RegisterLayerConfig(_ context.Context, cfg LayerConfig, read *LayerConfig, unlessLive bool) (bool, error) {
	return s.registerLayer(cfg, func(held LayerConfig, ok bool) error {
		return registrationRefusal(held, ok, read, unlessLive)
	})
}

// registrationRefusal applies RegisterLayerConfig's condition to the row the
// store holds, held when ok, and the row the operation read.
//
// Spec: §7.3.1 (Concurrent writes of a layer)
func registrationRefusal(held LayerConfig, ok bool, read *LayerConfig, unlessLive bool) error {
	switch {
	case read == nil && ok, read != nil && (!ok || held.Revision != read.Revision):
		return ErrLayerChanged
	case unlessLive && ok && held.DeletedAt == nil:
		return ErrLayerLive
	}
	return nil
}

// registerLayer is the registration write, after check accepts the row the
// store holds; it reports whether it wrote over a live row.
func (s *Memory) registerLayer(cfg LayerConfig, check func(LayerConfig, bool) error) (bool, error) {
	cfg, err := storedLayerForm(cfg)
	if err != nil {
		return false, err
	}
	// Spec: §7.3.1 (Writes on an unregistered layer) — a registration stamps
	// created_at, as the SQL stores do, so a write built from a row of an
	// earlier registration of the ID never matches it.
	if cfg.CreatedAt.IsZero() {
		cfg.CreatedAt = time.Now().UTC()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	held, ok := s.layers[layerKey(cfg.TenantID, cfg.ID)]
	if err := check(held, ok); err != nil {
		return false, err
	}
	// Spec: §8.4 — a registration over a layer the store holds no live row
	// for first tombstones the rows still live under the ID.
	switch {
	case !ok:
		s.tombstoneLayerRowsLocked(cfg.TenantID, cfg.ID, time.Now().UTC())
	case held.DeletedAt != nil:
		s.tombstoneLayerRowsLocked(cfg.TenantID, cfg.ID, *held.DeletedAt)
	}
	s.putLayerLocked(cfg)
	// Spec: §7.3.1 (Removed artifacts) — a register under the ID of a stored
	// layer clears its claim, so a cycle of the earlier registration stores
	// and records nothing on the new one.
	delete(s.ingestClaims, layerKey(cfg.TenantID, cfg.ID))
	return ok && held.DeletedAt == nil, nil
}

// storedLayerForm applies the write rules to cfg and returns the form the map
// holds.
func storedLayerForm(cfg LayerConfig) (LayerConfig, error) {
	repo, err := registeredLayerRepo(cfg)
	if err != nil {
		return LayerConfig{}, err
	}
	if err := checkLayerLists(cfg); err != nil {
		return LayerConfig{}, err
	}
	cfg.Repo, cfg.RegisteredRepo = repo, ""
	cfg.TrustRequirements = cloneTrustRequirements(cfg.TrustRequirements)
	cfg.TrustRequireTypes = cloneRequireTypes(cfg.TrustRequireTypes)
	cfg.VisibilityPending = clonePending(cfg.VisibilityPending)
	return cfg, nil
}

// putLayerLocked stores cfg, its tombstone included: the registration write.
// The caller holds s.mu.
//
// Spec: §4.7.11 (Attestation record) — the write keeps the stored record, of
// a live row or a soft-deleted one, whatever the caller passes.
func (s *Memory) putLayerLocked(cfg LayerConfig) {
	key := layerKey(cfg.TenantID, cfg.ID)
	held, ok := s.layers[key]
	cfg.AttestationRecord = held.AttestationRecord
	// Spec: §7.3.1 (Concurrent writes of a layer) — every write through
	// here is a register, an update, a reorder, or a start's write. A new
	// row starts at zero, as the SQL stores' column default does.
	cfg.Revision = 0
	if ok {
		cfg.Revision = held.Revision + 1
	}
	s.layers[key] = cfg
}

// liveLayerLocked returns the live row of cfg's layer, after checking that
// it is the registration cfg was read from, which created_at tells apart, and
// that no guarded write landed since, which the revision tells. The caller
// holds s.mu.
//
// Spec: §7.3.1 (Writes on an unregistered layer, Concurrent writes of a layer)
func (s *Memory) liveLayerLocked(cfg LayerConfig) (LayerConfig, error) {
	held, ok := s.layers[layerKey(cfg.TenantID, cfg.ID)]
	switch {
	case !ok || held.DeletedAt != nil || !sameRegistration(held.CreatedAt, cfg.CreatedAt):
		return LayerConfig{}, ErrNotFound
	case held.Revision != cfg.Revision:
		return LayerConfig{}, ErrLayerChanged
	}
	return held, nil
}

// sameRegistration reports whether a held row and a row a writer read belong
// to one registration of the layer ID. A registration stamps created_at, and
// every other layer write carries the value it read, so an unregister followed
// by a registration under the same ID changes it.
//
// Spec: §7.3.1 (Writes on an unregistered layer)
func sameRegistration(held, read time.Time) bool {
	return held.Equal(read)
}

// putLiveLayerLocked is the write of an update: it stores cfg over a live row
// and keeps that row live, whatever tombstone cfg carries, and keeps its
// declared marker: only an unregister, a restore, and a registration change
// them. The caller holds s.mu and has checked that the row is live.
//
// Spec: §7.3.1 (Writes on an unregistered layer)
func (s *Memory) putLiveLayerLocked(cfg LayerConfig) {
	// Spec: §7.3.1 (Declared layers) — only a registration writes the
	// declared marker.
	cfg.Declared = s.layers[layerKey(cfg.TenantID, cfg.ID)].Declared
	s.putHeldLayerLocked(cfg, sourceRuleUpdate)
}

// putHeldLayerLocked stores cfg over a live row, keeps that row live
// whatever tombstone cfg carries, and keeps its registration time and ingest
// record: a write of a live row acts on the registration it read, and only a
// cycle that holds the layer's claim records the last ingested reference and
// time. A write that changes the layer's source under rule empties the
// reference and clears the claim instead, and keeps the time. The caller
// holds s.mu and has checked that the row is live.
//
// Spec: §7.3.1 (Writes on an unregistered layer, Removed artifacts, Patch semantics on the update body, Declared layers)
func (s *Memory) putHeldLayerLocked(cfg LayerConfig, rule sourceRule) {
	key := layerKey(cfg.TenantID, cfg.ID)
	held := s.layers[key]
	cfg.DeletedAt = nil
	cfg.CreatedAt = held.CreatedAt
	cfg.LastIngestedRef, cfg.LastIngestedAt = held.LastIngestedRef, held.LastIngestedAt
	if sourceChanged(held, cfg, rule) {
		cfg.LastIngestedRef = ""
		delete(s.ingestClaims, key)
	}
	s.putLayerLocked(cfg)
}

// PutDeclaredLayerConfig writes the start's declaration over the live row of
// a declared layer, the declared marker included, and keeps the row's
// registration time and ingest record, under the store lock. A declaration
// that changes the layer's source empties the reference and clears the claim.
//
// Spec: §7.3.1 (Declared layers)
func (s *Memory) PutDeclaredLayerConfig(_ context.Context, cfg LayerConfig) error {
	cfg, err := storedLayerForm(cfg)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	switch held, ok := s.layers[layerKey(cfg.TenantID, cfg.ID)]; {
	case !ok || held.DeletedAt != nil:
		return ErrNotFound
	case held.Revision != cfg.Revision:
		return ErrLayerChanged
	}
	s.putHeldLayerLocked(cfg, sourceRuleStart)
	return nil
}

// ReorderLayerConfigs writes the orders of the reorder in one write under
// the store lock.
//
// Spec: §7.3.1 (Concurrent writes of a layer)
func (s *Memory) ReorderLayerConfigs(_ context.Context, tenantID string, orders []LayerOrderWrite) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var skipped []string
	var write []LayerOrderWrite
	for _, o := range orders {
		switch _, err := s.liveLayerLocked(LayerConfig{TenantID: tenantID, ID: o.ID, CreatedAt: o.CreatedAt, Revision: o.Revision}); {
		case errors.Is(err, ErrNotFound):
			skipped = append(skipped, o.ID)
		case err != nil:
			return nil, err
		default:
			write = append(write, o)
		}
	}
	for _, o := range write {
		key := layerKey(tenantID, o.ID)
		row := s.layers[key]
		row.Order = o.Order
		row.Revision++
		s.layers[key] = row
	}
	return skipped, nil
}

// GetLayerConfig returns the layer or ErrNotFound.
func (s *Memory) GetLayerConfig(_ context.Context, tenantID, id string) (LayerConfig, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cfg, ok := s.layers[layerKey(tenantID, id)]
	if !ok || cfg.DeletedAt != nil {
		// Soft-deleted layers are hidden from normal reads (§8.4).
		return LayerConfig{}, ErrNotFound
	}
	return splitStoredLayer(cfg), nil
}

// splitStoredLayer applies the layer read rule to a copy of a stored config.
// The memory store has no repo_userinfo column, so the rule reads Repo alone.
// The trust requirements are copied so a caller that edits the returned
// policy does not edit the stored one.
//
// Spec: §7.3.1 (Repository credentials)
func splitStoredLayer(cfg LayerConfig) LayerConfig {
	cfg.Repo, cfg.RegisteredRepo = SplitLayerRepo(cfg.Repo, sql.NullString{})
	cfg.TrustRequirements = cloneTrustRequirements(cfg.TrustRequirements)
	cfg.TrustRequireTypes = cloneRequireTypes(cfg.TrustRequireTypes)
	cfg.AttestationRecord = copyAttestationRecord(cfg.AttestationRecord)
	cfg.VisibilityPending = clonePending(cfg.VisibilityPending)
	return cfg
}

// ListLayerConfigs returns every layer for the tenant in declared
// order (Order ascending; ties break alphabetical by ID).
func (s *Memory) ListLayerConfigs(_ context.Context, tenantID string) ([]LayerConfig, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []LayerConfig{}
	for _, cfg := range s.layers {
		if cfg.TenantID == tenantID && cfg.DeletedAt == nil {
			out = append(out, splitStoredLayer(cfg))
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Order != out[j].Order {
			return out[i].Order < out[j].Order
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

// DeleteLayerConfig soft-deletes a layer and the artifacts ingested from
// it (§8.4): both are tombstoned with the current time and excluded from
// normal reads, but recoverable via RestoreLayerConfig for 30 days.
func (s *Memory) DeleteLayerConfig(_ context.Context, tenantID, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	cfg, ok := s.layers[layerKey(tenantID, id)]
	if !ok || cfg.DeletedAt != nil {
		return nil
	}
	now := time.Now().UTC()
	cfg.DeletedAt = &now
	s.layers[layerKey(tenantID, id)] = cfg
	delete(s.ingestClaims, layerKey(tenantID, id))
	s.tombstoneLayerRowsLocked(tenantID, id, now)
	return nil
}

// RestoreLayerConfig clears the soft-delete tombstone on a layer and on the
// artifacts its unregister tombstoned (§8.4 admin recovery). DeleteLayerConfig
// stamps the layer and those artifacts with one time, so a row whose
// tombstone differs was removed by an earlier ingest and stays removed.
//
// Spec: §7.3.1 (Removed artifacts), §8.4
func (s *Memory) RestoreLayerConfig(_ context.Context, tenantID, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	cfg, ok := s.layers[layerKey(tenantID, id)]
	if !ok || cfg.DeletedAt == nil {
		return ErrNotFound
	}
	unregisteredAt := *cfg.DeletedAt
	cfg.DeletedAt = nil
	s.layers[layerKey(tenantID, id)] = cfg
	s.restoreLayerRowsLocked(tenantID, id, unregisteredAt)
	return nil
}

// ListDeletedLayerConfigs returns the tenant's soft-deleted layers.
func (s *Memory) ListDeletedLayerConfigs(_ context.Context, tenantID string) ([]LayerConfig, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []LayerConfig{}
	for _, cfg := range s.layers {
		if cfg.TenantID == tenantID && cfg.DeletedAt != nil {
			out = append(out, splitStoredLayer(cfg))
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// SoftDeleteArtifacts tombstones the live rows layerID contributed for each
// of artifactIDs (§7.3.1 removed artifacts). With a claim, it checks under
// the store lock that the live layer holds it.
func (s *Memory) SoftDeleteArtifacts(_ context.Context, tenantID, layerID string, artifactIDs []string, at time.Time, claim string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if claim != "" && !s.holdsClaimLocked(tenantID, layerID, claim) {
		return ErrIngestSuperseded
	}
	ids := make(map[string]bool, len(artifactIDs))
	for _, id := range artifactIDs {
		ids[id] = true
	}
	at = at.UTC()
	for key, rec := range s.manifests {
		if rec.TenantID == tenantID && rec.Layer == layerID && rec.DeletedAt == nil && ids[rec.ArtifactID] {
			stamp := at
			rec.DeletedAt = &stamp
			s.manifests[key] = rec
		}
	}
	// Spec: §7.3.1 (Removed artifacts) — the edges the removed versions
	// recorded take the same time.
	for i, e := range s.deps[tenantID] {
		if e.edge.Layer == layerID && e.deletedAt == nil && ids[e.edge.From] {
			stamp := at
			s.deps[tenantID][i].deletedAt = &stamp
		}
	}
	return nil
}

// holdsClaimLocked reports whether the live layer holds claim. The caller
// holds s.mu.
func (s *Memory) holdsClaimLocked(tenantID, layerID, claim string) bool {
	key := layerKey(tenantID, layerID)
	cfg, ok := s.layers[key]
	return ok && cfg.DeletedAt == nil && s.ingestClaims[key] == claim
}

// ClaimLayerIngest makes claim the live layer's ingest claim (§7.3.1) and
// returns the claim it replaced.
func (s *Memory) ClaimLayerIngest(_ context.Context, tenantID, layerID, claim string) (LayerConfig, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := layerKey(tenantID, layerID)
	cfg, ok := s.layers[key]
	if !ok || cfg.DeletedAt != nil {
		return LayerConfig{}, "", ErrNotFound
	}
	previous := s.ingestClaims[key]
	s.ingestClaims[key] = claim
	return splitStoredLayer(cfg), previous, nil
}

// ReleaseLayerIngest puts previous back as the layer's ingest claim when the
// live layer still holds claim (§7.3.1).
func (s *Memory) ReleaseLayerIngest(_ context.Context, tenantID, layerID, claim, previous string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.holdsClaimLocked(tenantID, layerID, claim) {
		return nil
	}
	key := layerKey(tenantID, layerID)
	if previous == "" {
		delete(s.ingestClaims, key)
		return nil
	}
	s.ingestClaims[key] = previous
	return nil
}

// RecordLayerIngest sets the ingest reference and time of the live layer that
// holds claim (§7.3.1), leaving every other field as stored.
func (s *Memory) RecordLayerIngest(_ context.Context, tenantID, layerID, claim, ref string, at *time.Time, events ...EventRecord) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.holdsClaimLocked(tenantID, layerID, claim) {
		return ErrIngestSuperseded
	}
	if err := s.checkEventsLocked(events); err != nil {
		return err
	}
	key := layerKey(tenantID, layerID)
	cfg := s.layers[key]
	cfg.LastIngestedRef = ref
	if at != nil {
		stamp := at.UTC()
		at = &stamp
	}
	cfg.LastIngestedAt = at
	s.layers[key] = cfg
	s.addEventsLocked(events)
	return nil
}

// deleteLayerUsageLocked removes the §8.7 usage rows of one layer. The
// caller holds s.mu.
func (s *Memory) deleteLayerUsageLocked(tenantID, layerID string) {
	for k, c := range s.usage[tenantID] {
		if c.Layer == layerID {
			delete(s.usage[tenantID], k)
		}
	}
}

// ReplaceOverlapRecords removes the records the computed copy owns, stores
// recs, and records the computation, under the store lock so the swap is
// atomic and concurrent calls for one copy store one call's records. It
// returns ErrOverlapSuperseded, changing nothing, when the copy's stored
// entry supersedes comp.
func (s *Memory) ReplaceOverlapRecords(_ context.Context, tenantID string, comp OverlapComputation, recs []OverlapRecord) error {
	comp, norm, err := normalizeOverlapComputation(tenantID, comp, recs)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if prev, ok := s.overlapRuns[tenantID][comp.Copy()]; ok && supersededBy(prev, comp) {
		return ErrOverlapSuperseded
	}
	bucket := s.overlaps[tenantID]
	if bucket == nil {
		bucket = map[overlapKey]OverlapRecord{}
		s.overlaps[tenantID] = bucket
	}
	s.deleteOwnedLocked(tenantID, func(owner OverlapCopy) bool { return owner == comp.Copy() })
	for _, r := range norm {
		bucket[r.key()] = r
	}
	runs := s.overlapRuns[tenantID]
	if runs == nil {
		runs = map[OverlapCopy]OverlapComputation{}
		s.overlapRuns[tenantID] = runs
	}
	runs[comp.Copy()] = comp
	return nil
}

// deleteOwnedLocked removes the records of the tenant whose owner copy owned
// reports. The caller holds s.mu.
func (s *Memory) deleteOwnedLocked(tenantID string, owned func(OverlapCopy) bool) {
	for k := range s.overlaps[tenantID] {
		if owned(k.owner) {
			delete(s.overlaps[tenantID], k)
		}
	}
}

// ListOverlapRecords returns the tenant's records ordered by owner, peer, and
// their layers.
func (s *Memory) ListOverlapRecords(_ context.Context, tenantID string) ([]OverlapRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]OverlapRecord, 0, len(s.overlaps[tenantID]))
	for _, r := range s.overlaps[tenantID] {
		out = append(out, r)
	}
	sortOverlapRecords(out)
	return out, nil
}

// ListOverlapComputations returns the tenant's computation entries ordered by
// artifact and layer.
func (s *Memory) ListOverlapComputations(_ context.Context, tenantID string) ([]OverlapComputation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]OverlapComputation, 0, len(s.overlapRuns[tenantID]))
	for _, c := range s.overlapRuns[tenantID] {
		out = append(out, c)
	}
	sortOverlapComputations(out)
	return out, nil
}

// DeleteOverlapArtifacts removes the records owned by and the computation
// entries of each named copy, under the store lock.
func (s *Memory) DeleteOverlapArtifacts(_ context.Context, tenantID string, copies []OverlapCopy) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, c := range copies {
		s.deleteOwnedLocked(tenantID, func(owner OverlapCopy) bool { return owner == c })
		delete(s.overlapRuns[tenantID], c)
	}
	return nil
}

// AddUsageCounts adds the counts to the tenant's rows under the store lock,
// so a call applies whole.
func (s *Memory) AddUsageCounts(_ context.Context, tenantID string, counts []UsageCount) error {
	norm, err := normalizeUsageCounts(tenantID, counts)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	bucket := s.usage[tenantID]
	if bucket == nil {
		bucket = map[usageKey]UsageCount{}
		s.usage[tenantID] = bucket
	}
	for _, c := range norm {
		row := bucket[c.key()]
		if row.TenantID == "" {
			row = UsageCount{TenantID: tenantID, Day: c.Day, Layer: c.Layer, ArtifactID: c.ArtifactID, Client: c.Client, Harness: c.Harness}
		}
		row.Loads += c.Loads
		row.Syncs += c.Syncs
		row.SearchHits += c.SearchHits
		bucket[c.key()] = row
	}
	return nil
}

// ListUsageCounts returns the tenant's rows from fromDay to toDay, ordered by
// day, layer, artifact, client, and harness.
func (s *Memory) ListUsageCounts(_ context.Context, tenantID, fromDay, toDay string) ([]UsageCount, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []UsageCount{}
	for _, c := range s.usage[tenantID] {
		if c.Day >= fromDay && c.Day <= toDay {
			out = append(out, c)
		}
	}
	sortUsageCounts(out)
	return out, nil
}

// SumUsage returns the tenant's rows that q selects, summed per group.
//
// Spec: §8.7
func (s *Memory) SumUsage(_ context.Context, tenantID string, q UsageSumQuery) ([]UsageSum, error) {
	if err := q.validate(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rows := make([]UsageCount, 0, len(s.usage[tenantID]))
	for _, c := range s.usage[tenantID] {
		rows = append(rows, c)
	}
	return sumUsageRows(rows, q), nil
}

// SumUsageLoads returns the tenant's loads from fromDay to toDay per layer and
// artifact.
func (s *Memory) SumUsageLoads(_ context.Context, tenantID, fromDay, toDay string) ([]UsageLoads, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	type pair struct{ layer, artifact string }
	sums := map[pair]int64{}
	for _, c := range s.usage[tenantID] {
		if c.Day >= fromDay && c.Day <= toDay && c.Loads > 0 {
			sums[pair{c.Layer, c.ArtifactID}] += c.Loads
		}
	}
	out := make([]UsageLoads, 0, len(sums))
	for k, n := range sums {
		out = append(out, UsageLoads{Layer: k.layer, ArtifactID: k.artifact, Loads: n})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Layer != out[j].Layer {
			return out[i].Layer < out[j].Layer
		}
		return out[i].ArtifactID < out[j].ArtifactID
	})
	return out, nil
}

// DeleteUsageBefore removes every tenant's rows dated before day.
func (s *Memory) DeleteUsageBefore(_ context.Context, day string) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, bucket := range s.usage {
		for k, c := range bucket {
			if c.Day < day {
				delete(bucket, k)
				n++
			}
		}
	}
	return n, nil
}
