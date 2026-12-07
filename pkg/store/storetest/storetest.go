// Package storetest is the conformance suite for RegistryStore
// implementations (spec §9.1, §9.3). Every backend (Memory, SQLite,
// Postgres, custom) imports this and runs Suite against itself.
//
// The suite exercises the documented contract: tenant isolation
// (§4.7.1), version immutability (§4.7), the dependency graph (§4.7.3),
// and admin grants (§4.7.2). Backends that pass here are interchangeable
// behind the Store SPI.
package storetest

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lennylabs/podium/pkg/store"
)

// Factory returns a fresh Store backed by the implementation under test.
// It is invoked once per sub-test so each case starts clean.
type Factory func(t *testing.T) store.Store

// Suite runs the full conformance set against the implementation that
// factory produces.
func Suite(t *testing.T, factory Factory) {
	t.Helper()
	t.Run("TenantIsolation", func(t *testing.T) { tenantIsolation(t, factory(t)) })
	t.Run("ImmutabilityInvariant", func(t *testing.T) { immutabilityInvariant(t, factory(t)) })
	t.Run("ImmutabilityIdempotent", func(t *testing.T) { immutabilityIdempotent(t, factory(t)) })
	t.Run("ConcurrentImmutabilityViolation", func(t *testing.T) { concurrentImmutabilityViolation(t, factory(t)) })
	t.Run("ListManifestsScopedToTenant", func(t *testing.T) { listManifestsScopedToTenant(t, factory(t)) })
	t.Run("ListManifestsIncludingDeletedScopedToTenant", func(t *testing.T) {
		listManifestsIncludingDeletedScopedToTenant(t, factory(t))
	})
	t.Run("RehashManifest", func(t *testing.T) { rehashManifest(t, factory(t)) })
	t.Run("RehashManifestSameHashSignsOnce", func(t *testing.T) { rehashManifestSameHashSignsOnce(t, factory(t)) })
	t.Run("RehashManifestSignatureCAS", func(t *testing.T) { rehashManifestSignatureCAS(t, factory(t)) })
	t.Run("DataMigrationMarker", func(t *testing.T) { dataMigrationMarker(t, factory(t)) })
	t.Run("VerifiedIdentityMarker", func(t *testing.T) { verifiedIdentityMarker(t, factory(t)) })
	t.Run("ListManifestsStableOrder", func(t *testing.T) { listManifestsStableOrder(t, factory(t)) })
	t.Run("DependencyEdges", func(t *testing.T) { dependencyEdges(t, factory(t)) })
	t.Run("DependentsScopedToTenant", func(t *testing.T) { dependentsScopedToTenant(t, factory(t)) })
	t.Run("DependencySources", func(t *testing.T) { dependencySources(t, factory(t)) })
	t.Run("AdminGrants", func(t *testing.T) { adminGrants(t, factory(t)) })
	t.Run("AdminGrantsAreOrgScoped", func(t *testing.T) { adminGrantsAreOrgScoped(t, factory(t)) })
	t.Run("RevokeAdmin", func(t *testing.T) { revokeAdmin(t, factory(t)) })
	t.Run("GetTenantNotFound", func(t *testing.T) { getTenantNotFound(t, factory(t)) })
	t.Run("QuotaRoundTrip", func(t *testing.T) { quotaRoundTrips(t, factory(t)) })
	t.Run("ScopePreviewFlagRoundTrip", func(t *testing.T) { scopePreviewFlagRoundTrips(t, factory(t)) })
	t.Run("CreateTenantIdempotentNoOverwrite", func(t *testing.T) { createTenantIdempotentNoOverwrite(t, factory(t)) })
	t.Run("TenantCreatedActiveByDefault", func(t *testing.T) { tenantCreatedActiveByDefault(t, factory(t)) })
	t.Run("TenantListIncludesCreated", func(t *testing.T) { tenantListIncludesCreated(t, factory(t)) })
	t.Run("TenantUpdateWritesMutableFields", func(t *testing.T) { tenantUpdateWritesMutableFields(t, factory(t)) })
	t.Run("TenantDeactivateIsSoft", func(t *testing.T) { tenantDeactivateIsSoft(t, factory(t)) })
	t.Run("TenantTrustFloorRoundTrip", func(t *testing.T) { tenantTrustFloorRoundTrip(t, factory(t)) })
	t.Run("TenantUpdateIfIsConditional", func(t *testing.T) { tenantUpdateIfIsConditional(t, factory(t)) })
	t.Run("OperatorGrantsRoundTrip", func(t *testing.T) { operatorGrantsRoundTrip(t, factory(t)) })
	t.Run("GetManifestNotFound", func(t *testing.T) { getManifestNotFound(t, factory(t)) })
	t.Run("LayerConfigCRUD", func(t *testing.T) { layerConfigCRUD(t, factory(t)) })
	t.Run("LayerRepoCredential", func(t *testing.T) { layerRepoCredential(t, factory(t)) })
	t.Run("LayerTrustPolicy", func(t *testing.T) { layerTrustPolicy(t, factory(t)) })
	t.Run("LayerWriteIfTrust", func(t *testing.T) { layerWriteIfTrust(t, factory(t)) })
	t.Run("LayerUpdateWithReset", func(t *testing.T) { layerUpdateWithReset(t, factory(t)) })
	t.Run("LayerRecordWriteComparesPolicy", func(t *testing.T) { layerRecordWriteComparesPolicy(t, factory(t)) })
	t.Run("LayerAttestationRecord", func(t *testing.T) { layerAttestationRecord(t, factory(t)) })
	t.Run("LayerAttestationMigration", func(t *testing.T) { layerAttestationMigration(t, factory(t)) })
	t.Run("LayerBootstrapVisibility", func(t *testing.T) { layerBootstrapVisibility(t, factory(t)) })
	t.Run("LayerVisibilityKeptAndConditional", func(t *testing.T) { layerVisibilityKeptAndConditional(t, factory(t)) })
	t.Run("LayerWriteConditionalOnVisibility", func(t *testing.T) { layerWriteConditionalOnVisibility(t, factory(t)) })
	t.Run("LayerLiveWritesKeepUnregistered", func(t *testing.T) { layerLiveWritesKeepUnregistered(t, factory(t)) })
	t.Run("LayerWritesKeepIngestRecord", func(t *testing.T) { layerWritesKeepIngestRecord(t, factory(t)) })
	t.Run("LayerUpdateSourceChange", func(t *testing.T) { layerUpdateSourceChange(t, factory(t)) })
	t.Run("LayerStartSourceChange", func(t *testing.T) { layerStartSourceChange(t, factory(t)) })
	t.Run("LayerWriteAfterStart", func(t *testing.T) { layerWriteAfterStart(t, factory(t)) })
	t.Run("LayerRegistrationFollowsTheRead", func(t *testing.T) { layerRegistrationFollowsTheRead(t, factory(t)) })
	t.Run("LayerReorderIsOneWrite", func(t *testing.T) { layerReorderIsOneWrite(t, factory(t)) })
	t.Run("LayerOrderScaleRunsOnce", func(t *testing.T) { layerOrderScaleRunsOnce(t, factory(t)) })
	t.Run("LayerAddressedRows", func(t *testing.T) { layerAddressedRows(t, factory(t)) })
	t.Run("KeyMigrationsOnANewStore", func(t *testing.T) { keyMigrationsOnANewStore(t, factory(t)) })
	t.Run("KeyMigrationsRecordTheFloor", func(t *testing.T) { keyMigrationsRecordTheFloor(t, factory(t)) })
	t.Run("VectorRekeyWorkList", func(t *testing.T) { vectorRekeyWorkList(t, factory(t)) })
	t.Run("ConcurrentIdenticalPuts", func(t *testing.T) { concurrentIdenticalPuts(t, factory(t)) })
	t.Run("ConcurrentCopiesOfOneVersion", func(t *testing.T) { concurrentCopiesOfOneVersion(t, factory(t)) })
	t.Run("ManifestPutsFollowTheClaim", func(t *testing.T) { manifestPutsFollowTheClaim(t, factory(t)) })
	t.Run("RegistrationTombstonesEarlierRows", func(t *testing.T) { registrationTombstonesEarlierRows(t, factory(t)) })
	t.Run("DomainRecordLifecycle", func(t *testing.T) { domainRecordLifecycle(t, factory(t)) })
	t.Run("DomainRecordsAnEarlierReleaseLeft", func(t *testing.T) { domainRecordsAnEarlierReleaseLeft(t, factory(t)) })
	t.Run("EdgesFollowTheirArtifact", func(t *testing.T) { edgesFollowTheirArtifact(t, factory(t)) })
	t.Run("AttestationStorage", func(t *testing.T) { attestationStorage(t, factory(t)) })
	t.Run("AttestationLinksBoundToLayerRows", func(t *testing.T) { attestationLinksBoundToLayerRows(t, factory(t)) })
	t.Run("AttestationLinksOfCopies", func(t *testing.T) { attestationLinksOfCopies(t, factory(t)) })
	t.Run("LayerConfigDelete", func(t *testing.T) { layerConfigDelete(t, factory(t)) })
	t.Run("LayerVisibilityEntries", func(t *testing.T) { layerVisibilityEntries(t, factory(t)) })
	t.Run("DeprecatedAtStampedAndPurged", func(t *testing.T) { deprecatedAtStampedAndPurged(t, factory(t)) })
	t.Run("LayerSoftDeleteRecovery", func(t *testing.T) { layerSoftDeleteRecovery(t, factory(t)) })
	t.Run("LayerDeletionPurgedAfterWindow", func(t *testing.T) { layerDeletionPurgedAfterWindow(t, factory(t)) })
	t.Run("RemovedArtifactLifecycle", func(t *testing.T) { removedArtifactLifecycle(t, factory(t)) })
	t.Run("SoftDeleteManyArtifacts", func(t *testing.T) { softDeleteManyArtifacts(t, factory(t)) })
	t.Run("LayerIngestClaim", func(t *testing.T) { layerIngestClaim(t, factory(t)) })
	t.Run("LayerRestoreKeepsRemovedArtifacts", func(t *testing.T) { layerRestoreKeepsRemovedArtifacts(t, factory(t)) })
	t.Run("SearchVisibilityRoundTrip", func(t *testing.T) { searchVisibilityRoundTrip(t, factory(t)) })
	t.Run("SkillRawRoundTrip", func(t *testing.T) { skillRawRoundTrip(t, factory(t)) })
	t.Run("PackageDigestRoundTrip", func(t *testing.T) { packageDigestRoundTrip(t, factory(t)) })
	t.Run("ResourcesRoundTrip", func(t *testing.T) { resourcesRoundTrip(t, factory(t)) })
	t.Run("DomainRecordRoundTrip", func(t *testing.T) { domainRecordRoundTrip(t, factory(t)) })
	t.Run("DomainPutReplacesPerLayer", func(t *testing.T) { domainPutReplacesPerLayer(t, factory(t)) })
	t.Run("OverlapRecordsReplaceByOwner", func(t *testing.T) { overlapRecordsReplaceByOwner(t, factory(t)) })
	t.Run("OverlapComputationEntries", func(t *testing.T) { overlapComputationEntries(t, factory(t)) })
	t.Run("OverlapRecordsScopedToTenant", func(t *testing.T) { overlapRecordsScopedToTenant(t, factory(t)) })
	t.Run("OverlapSupersededComputation", func(t *testing.T) { overlapSupersededComputation(t, factory(t)) })
	t.Run("OverlapConcurrentReplace", func(t *testing.T) { overlapConcurrentReplace(t, factory(t)) })
	t.Run("OverlapRecordsPerCopy", func(t *testing.T) { overlapRecordsPerCopy(t, factory(t)) })
	t.Run("PassRunClaims", func(t *testing.T) { passRunClaims(t, factory(t)) })
	t.Run("PassRunClaimConcurrent", func(t *testing.T) { passRunClaimConcurrent(t, factory(t)) })
	t.Run("DeploymentFlags", func(t *testing.T) { deploymentFlags(t, factory(t)) })
	t.Run("StoreClock", func(t *testing.T) { storeClock(t, factory(t)) })
	t.Run("DeploymentFlagConcurrent", func(t *testing.T) { deploymentFlagConcurrent(t, factory(t)) })
	t.Run("UsageCountsAdd", func(t *testing.T) { usageCountsAdd(t, factory(t)) })
	t.Run("UsageCountsScopedToTenant", func(t *testing.T) { usageCountsScopedToTenant(t, factory(t)) })
	t.Run("UsageCountsInvalid", func(t *testing.T) { usageCountsInvalid(t, factory(t)) })
	t.Run("UsageCountsDeleteBefore", func(t *testing.T) { usageCountsDeleteBefore(t, factory(t)) })
	t.Run("UsageCountsConcurrentAdd", func(t *testing.T) { usageCountsConcurrentAdd(t, factory(t)) })
	t.Run("UsageCountsPurgedWithLayer", func(t *testing.T) { usageCountsPurgedWithLayer(t, factory(t)) })
	t.Run("UsageLoadsSummed", func(t *testing.T) { usageLoadsSummed(t, factory(t)) })
	t.Run("UsageSummed", func(t *testing.T) { usageSummed(t, factory(t)) })
	t.Run("AuditVolumeAddReadDelete", func(t *testing.T) { auditVolumeAddReadDelete(t, factory(t)) })
	t.Run("AuditVolumeInvalid", func(t *testing.T) { auditVolumeInvalid(t, factory(t)) })
	t.Run("AuditVolumeConcurrentAdd", func(t *testing.T) { auditVolumeConcurrentAdd(t, factory(t)) })
	SCIMSuite(t, factory)
	WebhookSuite(t, factory)
	ChangeEventSuite(t, factory)
}

// Spec: §4.5.1 / §4.5.4 — DOMAIN.md is persisted per (tenant,
// layer, path) so LoadDomain can read it and merge candidates for the
// same path across layers. ListDomains is tenant-scoped and stable.
func domainRecordRoundTrip(t *testing.T, s store.Store) {
	t.Helper()
	ctx := context.Background()
	mustCreateTenant(t, s, "a")
	mustCreateTenant(t, s, "b")
	mustPutDomain(t, s, store.DomainRecord{TenantID: "a", Layer: "team", Path: "finance/ap", Raw: []byte("---\ndescription: AP\n---\n\n# AP\n")})
	mustPutDomain(t, s, store.DomainRecord{TenantID: "a", Layer: "org", Path: "finance/ap", Raw: []byte("---\nunlisted: true\n---\n")})
	mustPutDomain(t, s, store.DomainRecord{TenantID: "b", Layer: "team", Path: "ops", Raw: []byte("---\n---\n")})

	list, err := s.ListDomains(ctx, "a")
	if err != nil {
		t.Fatalf("ListDomains: %v", err)
	}
	if len(list) != 2 {
		t.Fatalf("ListDomains(a) = %d records, want 2 (tenant isolation): %+v", len(list), list)
	}
	// Both records share the path but come from distinct layers.
	for _, rec := range list {
		if rec.Path != "finance/ap" {
			t.Errorf("unexpected path %q", rec.Path)
		}
		if len(rec.Raw) == 0 {
			t.Errorf("raw bytes lost for layer %q", rec.Layer)
		}
	}
	// Stable order: path then layer (org < team).
	if list[0].Layer != "org" || list[1].Layer != "team" {
		t.Errorf("ListDomains order = [%s,%s], want [org,team]", list[0].Layer, list[1].Layer)
	}
}

// Spec: §4.5.1 — re-ingesting a layer replaces its DOMAIN.md
// record for a path rather than accumulating duplicates.
func domainPutReplacesPerLayer(t *testing.T, s store.Store) {
	t.Helper()
	ctx := context.Background()
	mustCreateTenant(t, s, "a")
	mustPutDomain(t, s, store.DomainRecord{TenantID: "a", Layer: "team", Path: "finance", Raw: []byte("v1")})
	mustPutDomain(t, s, store.DomainRecord{TenantID: "a", Layer: "team", Path: "finance", Raw: []byte("v2")})

	list, err := s.ListDomains(ctx, "a")
	if err != nil {
		t.Fatalf("ListDomains: %v", err)
	}
	if len(list) != 1 {
		t.Fatalf("expected 1 record after replace, got %d", len(list))
	}
	if string(list[0].Raw) != "v2" {
		t.Errorf("raw = %q, want v2 (upsert)", list[0].Raw)
	}
}

func mustPutDomain(t *testing.T, s store.Store, rec store.DomainRecord) {
	t.Helper()
	if err := s.PutDomain(context.Background(), rec, ""); err != nil {
		t.Fatalf("PutDomain %s/%s: %v", rec.Layer, rec.Path, err)
	}
}

// Spec: §4.3 universal fields — search_visibility persists on
// the manifest record and survives both GetManifest and ListManifests so
// SearchArtifacts can exclude direct-only artifacts. Without a backing
// column the SQLite and Postgres backends silently dropped the value.
func searchVisibilityRoundTrip(t *testing.T, s store.Store) {
	t.Helper()
	ctx := context.Background()
	mustCreateTenant(t, s, "a")
	rec := manifestRec("a", "secret-tool", "1.0.0", "sha:1")
	rec.SearchVisibility = "direct-only"
	mustPut(t, s, rec)

	got, err := s.GetManifest(ctx, "a", "test-layer", "secret-tool", "1.0.0")
	if err != nil {
		t.Fatalf("GetManifest: %v", err)
	}
	if got.SearchVisibility != "direct-only" {
		t.Errorf("GetManifest SearchVisibility = %q, want direct-only", got.SearchVisibility)
	}

	list, err := s.ListManifests(ctx, "a")
	if err != nil {
		t.Fatalf("ListManifests: %v", err)
	}
	if len(list) != 1 || list[0].SearchVisibility != "direct-only" {
		t.Errorf("ListManifests SearchVisibility not preserved: %+v", list)
	}
}

// Spec: §4.3.4 / §6.6 step 2 / §11 — the verbatim SKILL.md bytes (SkillRaw)
// are persisted on the manifest record and survive both GetManifest and
// ListManifests, so server-source delivery reproduces the authored skill file
// and the §6.6 content_hash (which covers SkillRaw) can be re-verified by the
// consumer. Without a backing column the SQLite and Postgres backends silently
// dropped the bytes, returning skill_raw="".
func skillRawRoundTrip(t *testing.T, s store.Store) {
	t.Helper()
	ctx := context.Background()
	mustCreateTenant(t, s, "a")
	rec := manifestRec("a", "skill/demo", "1.0.0", "sha:1")
	skillRaw := []byte("---\nname: demo\ndescription: a demo skill\n---\n\ndemo body.\n")
	rec.SkillRaw = skillRaw
	mustPut(t, s, rec)

	got, err := s.GetManifest(ctx, "a", "test-layer", "skill/demo", "1.0.0")
	if err != nil {
		t.Fatalf("GetManifest: %v", err)
	}
	if string(got.SkillRaw) != string(skillRaw) {
		t.Errorf("GetManifest SkillRaw = %q, want %q", got.SkillRaw, skillRaw)
	}

	list, err := s.ListManifests(ctx, "a")
	if err != nil {
		t.Fatalf("ListManifests: %v", err)
	}
	if len(list) != 1 || string(list[0].SkillRaw) != string(skillRaw) {
		t.Errorf("ListManifests SkillRaw not preserved: %+v", list)
	}
}

// Spec: §4.7.6, §13.4 — the package digest round-trips through PutManifest
// and the reads. SetPackageDigest writes it only while the row holds the
// caller's content hash, reaches a soft-deleted row, and touches one tenant's
// row, and a put that restores a tombstoned row writes the digest it states.
// The checks are combined into one assertion so the suite adds one branch.
func packageDigestRoundTrip(t *testing.T, s store.Store) {
	t.Helper()
	ctx := context.Background()
	mustCreateTenant(t, s, "a")
	mustCreateTenant(t, s, "b")
	rec := manifestRec("a", "x", "1.0.0", "sha:1")
	rec.PackageDigest = "sha256:put"
	mustPut(t, s, rec)
	mustPut(t, s, manifestRec("b", "x", "1.0.0", "sha:1"))
	put, err := s.GetManifest(ctx, "a", "test-layer", "x", "1.0.0")
	must(t, err)

	must(t, s.SetPackageDigest(ctx, "a", "test-layer", "x", "1.0.0", "sha:1", "sha256:filled"))
	filled, err := s.GetManifest(ctx, "a", "test-layer", "x", "1.0.0")
	must(t, err)
	staleErr := s.SetPackageDigest(ctx, "a", "test-layer", "x", "1.0.0", "sha:other", "sha256:stale")
	absentErr := s.SetPackageDigest(ctx, "a", "test-layer", "absent", "1.0.0", "sha:1", "sha256:absent")
	must(t, s.SoftDeleteArtifacts(ctx, "a", "test-layer", []string{"x"}, time.Now(), ""))
	must(t, s.SetPackageDigest(ctx, "a", "test-layer", "x", "1.0.0", "sha:1", "sha256:deleted"))
	deleted, err := s.ListManifestsIncludingDeleted(ctx, "a")
	must(t, err)
	rec.PackageDigest = "sha256:revived"
	mustPut(t, s, rec)
	revived, err := s.ListManifests(ctx, "a")
	must(t, err)
	other, err := s.GetManifest(ctx, "b", "test-layer", "x", "1.0.0")
	must(t, err)

	if put.PackageDigest != "sha256:put" || filled.PackageDigest != "sha256:filled" ||
		!errors.Is(staleErr, store.ErrImmutableViolation) || !errors.Is(absentErr, store.ErrNotFound) ||
		len(deleted) != 1 || deleted[0].PackageDigest != "sha256:deleted" ||
		len(revived) != 1 || revived[0].PackageDigest != "sha256:revived" || other.PackageDigest != "" {
		t.Errorf("put %q, filled %q, stale write %v, absent write %v, soft-deleted %+v, revived %+v, other tenant %q",
			put.PackageDigest, filled.PackageDigest, staleErr, absentErr, deleted, revived, other.PackageDigest)
	}
}

// Spec: §4.7.1 Tenancy — tenant boundaries isolate manifests.
func tenantIsolation(t *testing.T, s store.Store) {
	t.Helper()
	ctx := context.Background()
	mustCreateTenant(t, s, "a")
	mustCreateTenant(t, s, "b")
	mustPut(t, s, manifestRec("a", "x", "1.0.0", "sha:1"))

	if _, err := s.GetManifest(ctx, "b", "test-layer", "x", "1.0.0"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("expected ErrNotFound for cross-tenant read, got %v", err)
	}
	got, err := s.GetManifest(ctx, "a", "test-layer", "x", "1.0.0")
	if err != nil {
		t.Fatalf("GetManifest(a): %v", err)
	}
	if got.ContentHash != "sha:1" {
		t.Errorf("ContentHash = %q, want sha:1", got.ContentHash)
	}
}

// Spec: §4.7 Version immutability invariant — re-ingesting a
// (tenant, id, version) with a different content hash fails with
// ingest.immutable_violation.
func immutabilityInvariant(t *testing.T, s store.Store) {
	t.Helper()
	ctx := context.Background()
	mustCreateTenant(t, s, "a")
	mustPut(t, s, manifestRec("a", "x", "1.0.0", "sha:1"))
	err := s.PutManifest(ctx, manifestRec("a", "x", "1.0.0", "sha:2"))
	if !errors.Is(err, store.ErrImmutableViolation) {
		t.Fatalf("got %v, want ErrImmutableViolation", err)
	}
}

// Spec: §4.7 — the same (id, version) with the same content hash is
// idempotent (handles webhook retries).
func immutabilityIdempotent(t *testing.T, s store.Store) {
	t.Helper()
	ctx := context.Background()
	mustCreateTenant(t, s, "a")
	rec := manifestRec("a", "x", "1.0.0", "sha:1")
	for i := 0; i < 3; i++ {
		if err := s.PutManifest(ctx, rec); err != nil {
			t.Fatalf("Put #%d: %v", i, err)
		}
	}
}

// Spec: §4.7 Version immutability invariant — under concurrent
// ingest of different content for the same (tenant, id, version), the
// store accepts exactly one writer and reports every other writer as
// ErrImmutableViolation. No writer may leak a raw driver error: the
// ingest orchestrator maps only ErrImmutableViolation to a per-artifact
// conflict and aborts the whole batch on any other error
// (pkg/registry/ingest/ingest.go). A SELECT-then-INSERT pair lets two
// writers both pass the existence check under READ COMMITTED and then
// collide on the primary key, leaking the raw unique-violation error; an
// atomic INSERT ... ON CONFLICT DO NOTHING plus read-back keeps the
// conflict path deterministic. Memory serializes on a mutex and SQLite on
// a single connection, so they accept exactly one without ever leaking;
// Postgres exercises the true MVCC race.
func concurrentImmutabilityViolation(t *testing.T, s store.Store) {
	t.Helper()
	mustCreateTenant(t, s, "a")

	const writers = 64
	var accepted, violations atomic.Int64
	var mu sync.Mutex
	var leaks []error // any non-immutability error a writer saw

	ready := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < writers; i++ {
		wg.Add(1)
		// Each writer stores a distinct content hash for the same key, so
		// at most one can win; the rest are immutability violations.
		hash := fmt.Sprintf("sha:%d", i)
		go func() {
			defer wg.Done()
			<-ready
			switch err := s.PutManifest(context.Background(), manifestRec("a", "x", "1.0.0", hash)); {
			case err == nil:
				accepted.Add(1)
			case errors.Is(err, store.ErrImmutableViolation):
				violations.Add(1)
			default:
				mu.Lock()
				leaks = append(leaks, err)
				mu.Unlock()
			}
		}()
	}
	close(ready)
	wg.Wait()

	if len(leaks) > 0 {
		t.Fatalf("%d/%d writers leaked a non-immutability error under concurrency (want every "+
			"loser mapped to ErrImmutableViolation); first leak: %v", len(leaks), writers, leaks[0])
	}
	if accepted.Load() != 1 {
		t.Errorf("accepted = %d, want exactly 1 under concurrent conflicting writes", accepted.Load())
	}
	if got := accepted.Load() + violations.Load(); got != int64(writers) {
		t.Errorf("accepted (%d) + violations (%d) = %d, want %d (no writer lost or double-counted)",
			accepted.Load(), violations.Load(), got, writers)
	}

	// Exactly one set of bytes is durably stored and is one of the racers'.
	got, err := s.GetManifest(context.Background(), "a", "test-layer", "x", "1.0.0")
	if err != nil {
		t.Fatalf("GetManifest after race: %v", err)
	}
	if !strings.HasPrefix(got.ContentHash, "sha:") {
		t.Errorf("stored ContentHash = %q, want one of the racing hashes", got.ContentHash)
	}
}

// Spec: §4.7 — ListManifests returns only the requested tenant's
// records.
func listManifestsScopedToTenant(t *testing.T, s store.Store) {
	t.Helper()
	mustCreateTenant(t, s, "a")
	mustCreateTenant(t, s, "b")
	mustPut(t, s, manifestRec("a", "x", "1.0.0", "sha:1"))
	mustPut(t, s, manifestRec("a", "y", "1.0.0", "sha:2"))
	mustPut(t, s, manifestRec("b", "z", "1.0.0", "sha:3"))

	got, err := s.ListManifests(context.Background(), "a")
	if err != nil {
		t.Fatalf("ListManifests: %v", err)
	}
	if len(got) != 2 {
		t.Errorf("got %d manifests, want 2", len(got))
	}
	for _, m := range got {
		if m.TenantID != "a" {
			t.Errorf("tenant leak: %+v", m)
		}
	}
}

// Spec: §4.7.6 — RehashManifest is the one write to a stored content hash
// after PutManifest. It is a compare-and-swap on the stored hash, it reaches
// a soft-deleted row, and it is scoped to one tenant.
func rehashManifest(t *testing.T, s store.Store) {
	t.Helper()
	ctx := context.Background()
	mustCreateTenant(t, s, "a")
	mustCreateTenant(t, s, "b")
	mustPut(t, s, manifestRec("a", "x", "1.0.0", "sha:old"))
	mustPut(t, s, manifestRec("b", "x", "1.0.0", "sha:old"))

	must(t, s.RehashManifest(ctx, "a", "test-layer", "x", "1.0.0", "sha:old", "", "sha:new", "sig-1"))
	got, err := s.GetManifest(ctx, "a", "test-layer", "x", "1.0.0")
	must(t, err)
	if got.ContentHash != "sha:new" || got.Signature != "sig-1" {
		t.Fatalf("after rehash: hash %q signature %q, want sha:new and sig-1", got.ContentHash, got.Signature)
	}

	// The same call again names a hash the row no longer carries, so it is
	// the conflict rather than an idempotent repeat.
	if err := s.RehashManifest(ctx, "a", "test-layer", "x", "1.0.0", "sha:old", "sig-1", "sha:new", "sig-1"); !errors.Is(err, store.ErrImmutableViolation) {
		t.Errorf("repeat rehash = %v, want ErrImmutableViolation", err)
	}
	if err := s.RehashManifest(ctx, "a", "test-layer", "x", "1.0.0", "sha:stale", "sig-1", "sha:other", "sig-2"); !errors.Is(err, store.ErrImmutableViolation) {
		t.Errorf("stale rehash = %v, want ErrImmutableViolation", err)
	}
	got, err = s.GetManifest(ctx, "a", "test-layer", "x", "1.0.0")
	must(t, err)
	if got.ContentHash != "sha:new" || got.Signature != "sig-1" {
		t.Errorf("refused rehash moved the row: hash %q signature %q", got.ContentHash, got.Signature)
	}

	if err := s.RehashManifest(ctx, "a", "test-layer", "absent", "1.0.0", "sha:old", "", "sha:new", ""); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("rehash of a missing key = %v, want ErrNotFound", err)
	}
	other, err := s.GetManifest(ctx, "b", "test-layer", "x", "1.0.0")
	must(t, err)
	if other.ContentHash != "sha:old" || other.Signature != "" {
		t.Errorf("tenant b moved with tenant a: hash %q signature %q", other.ContentHash, other.Signature)
	}

	// §8.4 soft-deleted rows stay reachable, because a restore within the
	// window would otherwise serve a pre-migration hash.
	must(t, s.PutLayerConfig(ctx, store.LayerConfig{TenantID: "a", ID: "alice-personal", SourceType: "local", LocalPath: "/tmp/x"}))
	deletedRec := manifestRec("a", "y", "1.0.0", "sha:old")
	deletedRec.Layer = "alice-personal"
	mustPut(t, s, deletedRec)
	must(t, s.DeleteLayerConfig(ctx, "a", "alice-personal"))
	must(t, s.RehashManifest(ctx, "a", "alice-personal", "y", "1.0.0", "sha:old", "", "sha:new-y", "sig-y"))
	visible, err := s.ListManifests(ctx, "a")
	must(t, err)
	all, err := s.ListManifestsIncludingDeleted(ctx, "a")
	must(t, err)
	if hashOf(visible, "y") != "" || hashOf(all, "y") != "sha:new-y" {
		t.Errorf("soft-deleted row: ListManifests %q, ListManifestsIncludingDeleted %q, want \"\" and sha:new-y",
			hashOf(visible, "y"), hashOf(all, "y"))
	}
}

// Spec: §4.7, §4.7.6 — ListManifestsIncludingDeleted drops the tombstone
// filter and keeps the tenant filter, so the §13.4 migration enumerates one
// tenant's rows and no other tenant's.
func listManifestsIncludingDeletedScopedToTenant(t *testing.T, s store.Store) {
	t.Helper()
	ctx := context.Background()
	mustCreateTenant(t, s, "a")
	mustCreateTenant(t, s, "b")
	must(t, s.PutLayerConfig(ctx, store.LayerConfig{TenantID: "a", ID: "gone", SourceType: "local", LocalPath: "/tmp/x"}))
	kept := manifestRec("a", "x", "1.0.0", "sha:1")
	kept.Layer = "kept"
	mustPut(t, s, kept)
	tombstoned := manifestRec("a", "y", "1.0.0", "sha:2")
	tombstoned.Layer = "gone"
	mustPut(t, s, tombstoned)
	mustPut(t, s, manifestRec("b", "z", "1.0.0", "sha:3"))
	must(t, s.DeleteLayerConfig(ctx, "a", "gone"))

	got, err := s.ListManifestsIncludingDeleted(ctx, "a")
	must(t, err)
	leaked := ""
	for _, m := range got {
		if m.TenantID != "a" {
			leaked = m.TenantID + "/" + m.ArtifactID
		}
	}
	if len(got) != 2 || leaked != "" || hashOf(got, "y") != "sha:2" {
		t.Errorf("ListManifestsIncludingDeleted(a) returned %d records (leaked %q, soft-deleted hash %q), want 2, no leak, sha:2",
			len(got), leaked, hashOf(got, "y"))
	}
}

// Spec: §4.7.6 — a rewrite that leaves the hash in place and only attaches a
// first signature is a compare-and-swap on the signature, so two replicas
// running the migration together cannot both sign one row.
func rehashManifestSameHashSignsOnce(t *testing.T, s store.Store) {
	t.Helper()
	ctx := context.Background()
	mustCreateTenant(t, s, "a")
	mustPut(t, s, manifestRec("a", "x", "1.0.0", "sha:same"))

	first := s.RehashManifest(ctx, "a", "test-layer", "x", "1.0.0", "sha:same", "", "sha:same", "sig-first")
	signed, err := s.GetManifest(ctx, "a", "test-layer", "x", "1.0.0")
	must(t, err)
	second := s.RehashManifest(ctx, "a", "test-layer", "x", "1.0.0", "sha:same", "", "sha:same", "sig-second")
	after, err := s.GetManifest(ctx, "a", "test-layer", "x", "1.0.0")
	must(t, err)
	if first != nil || signed.Signature != "sig-first" || !errors.Is(second, store.ErrImmutableViolation) || after.Signature != "sig-first" {
		t.Errorf("same-hash rehash: first %v signature %q, second %v signature %q; want nil, sig-first, ErrImmutableViolation, sig-first",
			first, signed.Signature, second, after.Signature)
	}
}

// Spec: §4.7.6, §13.4 — the write also compares the stored signature, so
// sign-stored-rows re-signs a row only over the envelope it read, and a
// second run, or a peer that re-signed first, cannot be overwritten. A
// backend whose UPDATE omits the signature clause fails this case.
func rehashManifestSignatureCAS(t *testing.T, s store.Store) {
	t.Helper()
	ctx := context.Background()
	mustCreateTenant(t, s, "a")
	mustPut(t, s, manifestRec("a", "x", "1.0.0", "sha:h"))
	must(t, s.RehashManifest(ctx, "a", "test-layer", "x", "1.0.0", "sha:h", "", "sha:h", "sig-1"))

	resign := s.RehashManifest(ctx, "a", "test-layer", "x", "1.0.0", "sha:h", "sig-1", "sha:h", "sig-2")
	repeat := s.RehashManifest(ctx, "a", "test-layer", "x", "1.0.0", "sha:h", "sig-1", "sha:h", "sig-2")
	stale := s.RehashManifest(ctx, "a", "test-layer", "x", "1.0.0", "sha:h", "sig-stale", "sha:h2", "sig-3")
	got, err := s.GetManifest(ctx, "a", "test-layer", "x", "1.0.0")
	must(t, err)
	if resign != nil || !errors.Is(repeat, store.ErrImmutableViolation) || !errors.Is(stale, store.ErrImmutableViolation) ||
		got.ContentHash != "sha:h" || got.Signature != "sig-2" {
		t.Errorf("signature compare-and-swap: re-sign %v, repeat %v, stale %v, row %q/%q; want nil, ErrImmutableViolation, ErrImmutableViolation, sha:h/sig-2",
			resign, repeat, stale, got.ContentHash, got.Signature)
	}
}

// Spec: §13.4 — the data-migration marker records that a one-time rewrite of
// stored values has run against this store. It is store-wide, and both
// directions are idempotent so replicas finishing one pass together succeed.
func dataMigrationMarker(t *testing.T, s store.Store) {
	t.Helper()
	ctx := context.Background()
	const other = "some-other-migration"

	unknown, err := s.DataMigrationApplied(ctx, store.DataMigrationContentHashFraming)
	must(t, err)
	must(t, s.SetDataMigrationApplied(ctx, store.DataMigrationContentHashFraming, true))
	must(t, s.SetDataMigrationApplied(ctx, store.DataMigrationContentHashFraming, true))
	set, err := s.DataMigrationApplied(ctx, store.DataMigrationContentHashFraming)
	must(t, err)
	unrelated, err := s.DataMigrationApplied(ctx, other)
	must(t, err)
	must(t, s.SetDataMigrationApplied(ctx, store.DataMigrationContentHashFraming, false))
	must(t, s.SetDataMigrationApplied(ctx, store.DataMigrationContentHashFraming, false))
	cleared, err := s.DataMigrationApplied(ctx, store.DataMigrationContentHashFraming)
	must(t, err)
	if unknown || !set || unrelated || cleared {
		t.Errorf("marker: unknown %v, set %v, unrelated name %v, cleared %v; want false, true, false, false",
			unknown, set, unrelated, cleared)
	}
}

// Spec: §13.10 (Identity provider removed between starts) — the
// verified-identity record shares the marker table with the §13.4
// data-migration markers, and neither name sets or clears the other. A store
// that confused them would either refuse a start with no identity provider
// because the content-hash rewrite completed, or rerun the rewrite after an
// acknowledged identity-provider removal.
func verifiedIdentityMarker(t *testing.T, s store.Store) {
	t.Helper()
	ctx := context.Background()
	const identity = store.DeploymentMarkerVerifiedIdentity
	const migration = store.DataMigrationContentHashFraming

	must(t, s.SetDataMigrationApplied(ctx, migration, true))
	beforeSet, err := s.DataMigrationApplied(ctx, identity)
	must(t, err)
	must(t, s.SetDataMigrationApplied(ctx, identity, true))
	must(t, s.SetDataMigrationApplied(ctx, identity, true))
	set, err := s.DataMigrationApplied(ctx, identity)
	must(t, err)
	must(t, s.SetDataMigrationApplied(ctx, identity, false))
	cleared, err := s.DataMigrationApplied(ctx, identity)
	must(t, err)
	migrationKept, err := s.DataMigrationApplied(ctx, migration)
	must(t, err)
	if beforeSet || !set || cleared || !migrationKept {
		t.Errorf("verified-identity record: before set %v, set %v, cleared %v, content-hash marker kept %v; want false, true, false, true",
			beforeSet, set, cleared, migrationKept)
	}
}

// hashOf returns the content hash of the named artifact in recs, or the empty
// string when no record carries that artifact ID.
func hashOf(recs []store.ManifestRecord, artifactID string) string {
	for _, rec := range recs {
		if rec.ArtifactID == artifactID {
			return rec.ContentHash
		}
	}
	return ""
}

// Spec: §4.7 — ListManifests returns records in stable order (artifact
// ID then version) so callers can rely on it for golden output.
func listManifestsStableOrder(t *testing.T, s store.Store) {
	t.Helper()
	mustCreateTenant(t, s, "a")
	mustPut(t, s, manifestRec("a", "z", "1.0.0", "sha:1"))
	mustPut(t, s, manifestRec("a", "a", "2.0.0", "sha:2"))
	mustPut(t, s, manifestRec("a", "a", "1.0.0", "sha:3"))

	got, err := s.ListManifests(context.Background(), "a")
	if err != nil {
		t.Fatalf("ListManifests: %v", err)
	}
	wantIDs := []string{"a", "a", "z"}
	wantVers := []string{"1.0.0", "2.0.0", "1.0.0"}
	if len(got) != len(wantIDs) {
		t.Fatalf("got %d, want %d", len(got), len(wantIDs))
	}
	for i := range wantIDs {
		if got[i].ArtifactID != wantIDs[i] || got[i].Version != wantVers[i] {
			t.Errorf("[%d] = (%s,%s), want (%s,%s)", i,
				got[i].ArtifactID, got[i].Version, wantIDs[i], wantVers[i])
		}
	}
}

// Spec: §4.7.3 Reverse Dependency Index — DependentsOf returns every
// delegates_to and mcpServers edge ending at the artifact. The extends edge
// is a legacy edge an earlier release stored, and it is not returned.
func dependencyEdges(t *testing.T, s store.Store) {
	t.Helper()
	mustCreateTenant(t, s, "a")
	ctx := context.Background()
	must(t, s.PutDependency(ctx, "a", store.DependencyEdge{From: "child", To: "parent", Kind: "extends"}, ""))
	must(t, s.PutDependency(ctx, "a", store.DependencyEdge{From: "agent1", To: "parent", Kind: "delegates_to"}, ""))
	must(t, s.PutDependency(ctx, "a", store.DependencyEdge{From: "skill", To: "parent", Kind: "mcpServers"}, ""))
	must(t, s.PutDependency(ctx, "a", store.DependencyEdge{From: "other", To: "elsewhere", Kind: "delegates_to"}, ""))

	got, err := s.DependentsOf(ctx, "a", "parent")
	if err != nil {
		t.Fatalf("DependentsOf: %v", err)
	}
	if len(got) != 2 {
		t.Errorf("got %d edges, want 2", len(got))
	}
}

// Spec: §4.7.3 "frequently-depended-on artifacts surface higher" —
// DependencySources lists each distinct (target, source, recording layer) of
// the tenant's served edges, tenant-scoped, collapsing two edge kinds from
// one source copy to one entry, keeping the two copies of one source ID in
// two layers apart, and reading no legacy extends edge. It reads only the
// edges whose target is one of the targets it is given, however many targets
// that is, returns each row once when the list repeats a target, and reads
// nothing for an empty target list.
func dependencySources(t *testing.T, s store.Store) {
	t.Helper()
	mustCreateTenant(t, s, "a")
	mustCreateTenant(t, s, "b")
	ctx := context.Background()
	must(t, s.PutDependency(ctx, "a", store.DependencyEdge{From: "child", To: "parent", Kind: "extends"}, ""))
	must(t, s.PutDependency(ctx, "a", store.DependencyEdge{From: "agent1", To: "parent", Kind: "delegates_to", Layer: "L2"}, ""))
	must(t, s.PutDependency(ctx, "a", store.DependencyEdge{From: "agent1", To: "parent", Kind: "mcpServers", Layer: "L2"}, ""))
	must(t, s.PutDependency(ctx, "a", store.DependencyEdge{From: "agent1", To: "parent", Kind: "delegates_to", Layer: "L1"}, ""))
	must(t, s.PutDependency(ctx, "a", store.DependencyEdge{From: "x", To: "lonely", Kind: "delegates_to"}, ""))
	must(t, s.PutDependency(ctx, "a", store.DependencyEdge{From: "z", To: "outside", Kind: "delegates_to"}, ""))
	must(t, s.PutDependency(ctx, "b", store.DependencyEdge{From: "y", To: "parent", Kind: "delegates_to"}, ""))
	// Many targets that hold no edge precede the ones that do, so a store
	// that reads the targets in parts reads more than one part. The list is
	// given twice, so the repeated targets fall in different parts.
	targets := make([]string, 0, 1003)
	for i := 0; i < 1000; i++ {
		targets = append(targets, fmt.Sprintf("none/%d", i))
	}
	targets = append(targets, "parent", "lonely", "child")
	got, err := s.DependencySources(ctx, "a", append(targets, targets...))
	must(t, err)
	none, err := s.DependencySources(ctx, "a", nil)
	must(t, err)
	want := []store.DependencySource{
		{Target: "lonely", From: "x"},
		{Target: "parent", From: "agent1", Layer: "L1"},
		{Target: "parent", From: "agent1", Layer: "L2"},
	}
	if fmt.Sprint(got) != fmt.Sprint(want) || len(none) != 0 {
		t.Errorf("DependencySources = %v and %v with no target, want %v and none", got, none, want)
	}
}

// dependentCount returns the number of distinct source IDs that
// DependencySources lists for target.
func dependentCount(t *testing.T, s store.Store, tenantID, target string) int {
	t.Helper()
	sources, err := s.DependencySources(context.Background(), tenantID, []string{target})
	must(t, err)
	from := map[string]bool{}
	for _, src := range sources {
		if src.Target == target {
			from[src.From] = true
		}
	}
	return len(from)
}

// Spec: §4.7.3 — DependentsOf is tenant-scoped.
func dependentsScopedToTenant(t *testing.T, s store.Store) {
	t.Helper()
	mustCreateTenant(t, s, "a")
	mustCreateTenant(t, s, "b")
	ctx := context.Background()
	must(t, s.PutDependency(ctx, "a", store.DependencyEdge{From: "x", To: "p", Kind: "delegates_to"}, ""))
	must(t, s.PutDependency(ctx, "b", store.DependencyEdge{From: "y", To: "p", Kind: "delegates_to"}, ""))

	got, err := s.DependentsOf(ctx, "a", "p")
	if err != nil {
		t.Fatalf("DependentsOf: %v", err)
	}
	if len(got) != 1 || got[0].From != "x" {
		t.Errorf("got %+v, want one edge from=x", got)
	}
}

// Spec: §4.7.2 — admin grants are persisted and queryable.
func adminGrants(t *testing.T, s store.Store) {
	t.Helper()
	ctx := context.Background()
	must(t, s.GrantAdmin(ctx, store.AdminGrant{UserID: "joan", OrgID: "acme"}))
	ok, err := s.IsAdmin(ctx, "joan", "acme")
	if err != nil {
		t.Fatalf("IsAdmin: %v", err)
	}
	if !ok {
		t.Errorf("expected admin grant to take effect")
	}
}

// Spec: §4.7.2 — admin grants do not leak across orgs.
func adminGrantsAreOrgScoped(t *testing.T, s store.Store) {
	t.Helper()
	ctx := context.Background()
	must(t, s.GrantAdmin(ctx, store.AdminGrant{UserID: "joan", OrgID: "acme"}))
	ok, err := s.IsAdmin(ctx, "joan", "other")
	if err != nil {
		t.Fatalf("IsAdmin: %v", err)
	}
	if ok {
		t.Errorf("admin grant leaked across orgs")
	}
}

// Spec: §4.7.2 — RevokeAdmin removes a previously-granted admin role.
func revokeAdmin(t *testing.T, s store.Store) {
	t.Helper()
	ctx := context.Background()
	must(t, s.GrantAdmin(ctx, store.AdminGrant{UserID: "alice", OrgID: "acme"}))
	must(t, s.RevokeAdmin(ctx, "alice", "acme"))
	ok, err := s.IsAdmin(ctx, "alice", "acme")
	if err != nil {
		t.Fatalf("IsAdmin: %v", err)
	}
	if ok {
		t.Errorf("RevokeAdmin did not remove the grant")
	}
}

// Spec: §7.3.1 — PutLayerConfig persists a layer config that
// GetLayerConfig retrieves and ListLayerConfigs enumerates.
func layerConfigCRUD(t *testing.T, s store.Store) {
	t.Helper()
	ctx := context.Background()
	mustCreateTenant(t, s, "t")
	// spec: §7.3.1 — force_push_policy and last_ingested_at persist on the
	// layer config.
	ingestedAt := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	cfg := store.LayerConfig{
		TenantID:        "t",
		ID:              "team-shared",
		SourceType:      "git",
		Repo:            "git@example/team.git",
		Ref:             "main",
		Order:           1,
		Organization:    true,
		Groups:          []string{"engineering"},
		ForcePushPolicy: "strict",
		LastIngestedAt:  &ingestedAt,
	}
	if err := s.PutLayerConfig(ctx, cfg); err != nil {
		t.Fatalf("PutLayerConfig: %v", err)
	}
	got, err := s.GetLayerConfig(ctx, "t", "team-shared")
	if err != nil {
		t.Fatalf("GetLayerConfig: %v", err)
	}
	if got.ID != cfg.ID || got.Repo != cfg.Repo {
		t.Errorf("got %+v", got)
	}
	if got.ForcePushPolicy != "strict" {
		t.Errorf("ForcePushPolicy = %q, want strict", got.ForcePushPolicy)
	}
	if got.LastIngestedAt == nil || !got.LastIngestedAt.Equal(ingestedAt) {
		t.Errorf("LastIngestedAt = %v, want %v", got.LastIngestedAt, ingestedAt)
	}
	list, err := s.ListLayerConfigs(ctx, "t")
	if err != nil {
		t.Fatalf("ListLayerConfigs: %v", err)
	}
	if len(list) != 1 || list[0].ID != "team-shared" {
		t.Errorf("ListLayerConfigs = %+v", list)
	}
}

// layerTrustView renders the trust policy of each config on one line, so a
// step compares every read with one assertion.
func layerTrustView(cfgs ...store.LayerConfig) string {
	lines := make([]string, 0, len(cfgs))
	for _, c := range cfgs {
		lines = append(lines, fmt.Sprintf("%s mode=%q root=%q types=%q reqs=%+v", c.ID, c.TrustMode, c.TrustLayerRoot, c.TrustRequireTypes, c.TrustRequirements))
	}
	return strings.Join(lines, "\n")
}

// Spec: §4.7.11 (Layer trust policy), §7.3.1 (Layer trust policy) — the trust
// policy survives a write and every layer read: get, list, the ingest claim,
// and a soft-delete with its restore. A rewrite that carries no policy
// stores none.
func layerTrustPolicy(t *testing.T, s store.Store) {
	t.Helper()
	ctx := context.Background()
	mustCreateTenant(t, s, "t")
	reqs := []store.TrustRequirement{{
		PredicateType: "https://slsa.dev/provenance/v1",
		Signers: []store.TrustSigner{{
			Issuer: "https://token.actions.githubusercontent.com", Identity: "https://github.com/acme/x/.github/workflows/a.yml@refs/heads/main",
			SourceRepository: "https://github.com/acme/x", SourceRepositoryOwner: "https://github.com/acme",
			SourceRepositoryID: "1", SourceRepositoryOwnerID: "2", SourceRepositoryRef: "refs/heads/main", Instance: "github",
		}, {Issuer: "https://accounts.google.com", Identity: "alice@acme.com", AnySource: true, AnyRef: true}},
		CoversLayer: true,
	}, {
		PredicateType: "https://acme.com/scan/v1", Optional: true,
		Signers: []store.TrustSigner{{Issuer: "https://accounts.google.com", Identity: "scanner@acme.com"}},
	}}
	cfg := store.LayerConfig{TenantID: "t", ID: "L", SourceType: "local", LocalPath: "/x",
		TrustMode: "warn", TrustRequirements: reqs, TrustRequireTypes: []string{"hook", "mcp-server"}, TrustLayerRoot: "skills/finance"}
	must(t, s.PutLayerConfig(ctx, cfg))
	want := layerTrustView(cfg)
	got, err := s.GetLayerConfig(ctx, "t", "L")
	must(t, err)
	list, err := s.ListLayerConfigs(ctx, "t")
	must(t, err)
	claimed, _, err := s.ClaimLayerIngest(ctx, "t", "L", "c1")
	must(t, err)
	must(t, s.DeleteLayerConfig(ctx, "t", "L"))
	deleted, err := s.ListDeletedLayerConfigs(ctx, "t")
	must(t, err)
	must(t, s.RestoreLayerConfig(ctx, "t", "L"))
	restored, err := s.GetLayerConfig(ctx, "t", "L")
	must(t, err)
	must(t, s.PutLayerConfig(ctx, store.LayerConfig{TenantID: "t", ID: "L", SourceType: "local", LocalPath: "/x"}))
	cleared, err := s.GetLayerConfig(ctx, "t", "L")
	must(t, err)
	reads := []store.LayerConfig{got, claimed, restored}
	reads = append(reads, list...)
	reads = append(reads, deleted...)
	if view := layerTrustView(reads...); len(reads) != 5 || view != strings.Repeat(want+"\n", 4)+want ||
		cleared.TrustMode != "" || cleared.TrustRequirements != nil || cleared.TrustRequireTypes != nil || cleared.TrustLayerRoot != "" {
		t.Errorf("reads:\n%s\nwant each:\n%s\ncleared: %s", view, want, layerTrustView(cleared))
	}
}

// layerRepoRows are the registered repo values the LayerRepoCredential case
// writes, each with the Repo a read returns and whether the read sets
// RegisteredRepo. The expectations are literals, because this package keeps
// the git source and its classifier out of its imports.
var layerRepoRows = []struct {
	id, registered, repo string
	split                bool
}{
	// A password and a path the canonical form re-escapes.
	{"cred", "https://alice-user:s3cr3tpw@git.acme.com/acme/a b.git", "https://git.acme.com/acme/a%20b.git", true},
	// Empty userinfo is still userinfo.
	{"empty-userinfo", "https://@git.acme.com/x.git", "https://git.acme.com/x.git", true},
	// The reported form carries '@' after its host. A backend that redacts
	// the value twice returns [redacted] here.
	{"at-in-path", "https://ghp_tok3n@git.acme.com/acme/a%40b c.git", "https://git.acme.com/acme/a@b%20c.git", true},
	// Values outside the split class read back unchanged.
	{"scp", "git@github.com:acme/x.git", "git@github.com:acme/x.git", false},
	{"path", "/srv/git/acme.git", "/srv/git/acme.git", false},
	{"fail-closed", "https://ghp_tok/3n@host/x.git", "https://ghp_tok/3n@host/x.git", false},
}

// layerRepoView renders the repo fields of each config on one line, sorted by
// layer ID, so a step compares a whole read with one assertion.
func layerRepoView(cfgs ...store.LayerConfig) string {
	lines := make([]string, 0, len(cfgs))
	for _, c := range cfgs {
		lines = append(lines, fmt.Sprintf("%s repo=%q split=%t clone=%q ref=%q",
			c.ID, c.Repo, c.RegisteredRepo.Present(), c.CloneRepo(), c.LastIngestedRef))
	}
	sort.Strings(lines)
	return strings.Join(lines, "\n")
}

// Spec: §7.3.1 (Repository credentials) — a layer read returns a repo in the
// split class as its reported form in Repo and the registered bytes in
// RegisteredRepo, and it returns every other value unchanged. The split
// survives a read-modify-write and a soft-delete. PutLayerConfig refuses a
// config whose RegisteredRepo does not redact to its Repo and writes nothing.
func layerRepoCredential(t *testing.T, s store.Store) {
	t.Helper()
	ctx := context.Background()
	mustCreateTenant(t, s, "t")

	// Fresh puts, read back through the get and the list.
	var gets, want []store.LayerConfig
	for i, row := range layerRepoRows {
		must(t, s.PutLayerConfig(ctx, store.LayerConfig{
			TenantID: "t", ID: row.id, SourceType: "git", Repo: row.registered, Ref: "main", Order: i,
		}))
		got, err := s.GetLayerConfig(ctx, "t", row.id)
		must(t, err)
		gets = append(gets, got)
		exp := store.LayerConfig{ID: row.id, Repo: row.repo}
		if row.split {
			exp.RegisteredRepo = store.RegisteredRepo(row.registered)
		}
		want = append(want, exp)
	}
	list, err := s.ListLayerConfigs(ctx, "t")
	must(t, err)
	if g, l, w := layerRepoView(gets...), layerRepoView(list...), layerRepoView(want...); g != w || l != w {
		t.Fatalf("fresh read:\nget:\n%s\nlist:\n%s\nwant:\n%s", g, l, w)
	}

	// Read-modify-write: the registered bytes survive a put of the config a
	// read returned.
	cred := gets[0]
	cred.LastIngestedRef = "abc123"
	must(t, s.PutLayerConfig(ctx, cred))
	stamped, err := s.GetLayerConfig(ctx, "t", "cred")
	must(t, err)
	wantCred := want[0]
	wantCred.LastIngestedRef = "abc123"
	if g, w := layerRepoView(stamped), layerRepoView(wantCred); g != w {
		t.Fatalf("read-modify-write:\ngot:  %s\nwant: %s", g, w)
	}

	// Error path: a Repo that the RegisteredRepo does not redact to is
	// refused, and the row is unchanged.
	bad := stamped
	bad.Repo = "https://git.acme.com/acme/other.git"
	putErr := s.PutLayerConfig(ctx, bad)
	after, err := s.GetLayerConfig(ctx, "t", "cred")
	must(t, err)
	if g, w := layerRepoView(after), layerRepoView(wantCred); !errors.Is(putErr, store.ErrRepoCredentialMismatch) || g != w {
		t.Fatalf("mismatched put: err = %v, want ErrRepoCredentialMismatch\nrow:  %s\nwant: %s", putErr, g, w)
	}

	// Soft-delete: the deleted list applies the same split.
	must(t, s.DeleteLayerConfig(ctx, "t", "cred"))
	deleted, err := s.ListDeletedLayerConfigs(ctx, "t")
	must(t, err)
	if g, w := layerRepoView(deleted...), layerRepoView(wantCred); g != w {
		t.Fatalf("deleted list:\ngot:  %s\nwant: %s", g, w)
	}
}

// Spec: §4.6 — a layer's groups and users entries read back exactly as
// written, white space and a carriage return included, and PutLayerConfig
// refuses an entry holding a line feed and writes nothing, so no backend can
// store an entry that reads back as several entries.
func layerVisibilityEntries(t *testing.T, s store.Store) {
	t.Helper()
	ctx := context.Background()
	mustCreateTenant(t, s, "t")
	stored := store.LayerConfig{
		TenantID: "t", ID: "team", SourceType: "local", LocalPath: "/tmp/x",
		Groups: []string{"Finance Team", " acme-eng "},
		Users:  []string{"alice@acme.com", "bob@acme.com\r"},
	}
	must(t, s.PutLayerConfig(ctx, stored))
	widened := stored
	widened.Users = []string{"alice@acme.com\nmallory@acme.com"}
	usersErr := s.PutLayerConfig(ctx, widened)
	widened.Users, widened.Groups = stored.Users, []string{"acme-eng\n"}
	groupsErr := s.PutLayerConfig(ctx, widened)
	got, err := s.GetLayerConfig(ctx, "t", "team")
	must(t, err)
	view := func(c store.LayerConfig) string { return fmt.Sprintf("groups=%q users=%q", c.Groups, c.Users) }
	if !errors.Is(usersErr, store.ErrLayerListEntry) || !errors.Is(groupsErr, store.ErrLayerListEntry) || view(got) != view(stored) {
		t.Fatalf("users err = %v, groups err = %v, want ErrLayerListEntry for both\nrow:  %s\nwant: %s",
			usersErr, groupsErr, view(got), view(stored))
	}
}

// Spec: §7.3.1 — DeleteLayerConfig removes a layer registration.
func layerConfigDelete(t *testing.T, s store.Store) {
	t.Helper()
	ctx := context.Background()
	mustCreateTenant(t, s, "t")
	cfg := store.LayerConfig{
		TenantID: "t", ID: "victim", SourceType: "local", LocalPath: "/tmp/x",
	}
	if err := s.PutLayerConfig(ctx, cfg); err != nil {
		t.Fatalf("PutLayerConfig: %v", err)
	}
	if err := s.DeleteLayerConfig(ctx, "t", "victim"); err != nil {
		t.Fatalf("DeleteLayerConfig: %v", err)
	}
	if _, err := s.GetLayerConfig(ctx, "t", "victim"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("expected ErrNotFound after delete, got %v", err)
	}
}

// Spec: §8.4 — a deprecated version is stamped with DeprecatedAt at put
// time, SelectExpiredDeprecated selects only those whose stamp predates the
// cutoff ("90 days after the deprecation flag is set"), and
// PurgeDeprecatedVersions removes only those among the versions it is given,
// so a non-deprecated version and a freshly deprecated one are left intact
// even when they are passed.
func deprecatedAtStampedAndPurged(t *testing.T, s store.Store) {
	t.Helper()
	ctx := context.Background()
	mustCreateTenant(t, s, "t")

	old := time.Now().UTC().Add(-100 * 24 * time.Hour)
	recent := time.Now().UTC().Add(-1 * 24 * time.Hour)

	oldDep := manifestRec("t", "skill/x", "1.0.0", "h1")
	oldDep.Deprecated = true
	oldDep.IngestedAt = old
	mustPut(t, s, oldDep)

	freshDep := manifestRec("t", "skill/x", "2.0.0", "h2")
	freshDep.Deprecated = true
	freshDep.IngestedAt = recent
	mustPut(t, s, freshDep)

	live := manifestRec("t", "skill/x", "3.0.0", "h3")
	live.IngestedAt = old
	mustPut(t, s, live)

	// DeprecatedAt is stamped from IngestedAt for deprecated versions only.
	got, err := s.GetManifest(ctx, "t", "test-layer", "skill/x", "1.0.0")
	if err != nil {
		t.Fatalf("GetManifest: %v", err)
	}
	if got.DeprecatedAt == nil {
		t.Fatalf("DeprecatedAt not stamped on deprecated version")
	}
	if liveRec, _ := s.GetManifest(ctx, "t", "test-layer", "skill/x", "3.0.0"); liveRec.DeprecatedAt != nil {
		t.Errorf("DeprecatedAt stamped on non-deprecated version: %v", liveRec.DeprecatedAt)
	}

	// Purge versions deprecated more than 90 days ago.
	cutoff := time.Now().UTC().Add(-90 * 24 * time.Hour)
	due, err := store.SelectExpiredDeprecated(ctx, s, "t", cutoff)
	if err != nil || len(due) != 1 || due[0].Version != "1.0.0" {
		t.Fatalf("SelectExpiredDeprecated = %+v, %v; want 1.0.0 alone", due, err)
	}
	n, err := s.PurgeDeprecatedVersions(ctx, "t", []store.ManifestRecord{oldDep, freshDep, live}, cutoff)
	if err != nil {
		t.Fatalf("PurgeDeprecatedVersions: %v", err)
	}
	if n != 1 {
		t.Errorf("purged = %d, want 1", n)
	}
	if _, err := s.GetManifest(ctx, "t", "test-layer", "skill/x", "1.0.0"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("old deprecated version survived purge: %v", err)
	}
	if _, err := s.GetManifest(ctx, "t", "test-layer", "skill/x", "2.0.0"); err != nil {
		t.Errorf("fresh deprecated version wrongly purged: %v", err)
	}
	if _, err := s.GetManifest(ctx, "t", "test-layer", "skill/x", "3.0.0"); err != nil {
		t.Errorf("live version wrongly purged: %v", err)
	}
}

// Spec: §8.4 — DeleteLayerConfig soft-deletes a layer and the artifacts
// ingested from it (hidden from Get/List but listed by
// ListDeletedLayerConfigs), and RestoreLayerConfig recovers both within
// the window.
func layerSoftDeleteRecovery(t *testing.T, s store.Store) {
	t.Helper()
	ctx := context.Background()
	mustCreateTenant(t, s, "t")
	cfg := store.LayerConfig{TenantID: "t", ID: "alice-personal", SourceType: "local", LocalPath: "/tmp/x", UserDefined: true, Owner: "alice"}
	if err := s.PutLayerConfig(ctx, cfg); err != nil {
		t.Fatalf("PutLayerConfig: %v", err)
	}
	art := manifestRec("t", "skill/a", "1.0.0", "ha")
	art.Layer = "alice-personal"
	mustPut(t, s, art)

	if err := s.DeleteLayerConfig(ctx, "t", "alice-personal"); err != nil {
		t.Fatalf("DeleteLayerConfig: %v", err)
	}
	// Layer and its artifact are hidden from normal reads.
	if _, err := s.GetLayerConfig(ctx, "t", "alice-personal"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("soft-deleted layer still visible: %v", err)
	}
	if _, err := s.GetManifest(ctx, "t", "alice-personal", "skill/a", "1.0.0"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("soft-deleted artifact still visible: %v", err)
	}
	if list, _ := s.ListManifests(ctx, "t"); len(list) != 0 {
		t.Errorf("ListManifests returned soft-deleted artifact: %+v", list)
	}
	// But recoverable: it shows up in the deleted list.
	deleted, err := s.ListDeletedLayerConfigs(ctx, "t")
	if err != nil {
		t.Fatalf("ListDeletedLayerConfigs: %v", err)
	}
	if len(deleted) != 1 || deleted[0].ID != "alice-personal" || deleted[0].DeletedAt == nil {
		t.Fatalf("ListDeletedLayerConfigs = %+v", deleted)
	}

	// Restore clears the tombstone on both layer and artifact.
	if err := s.RestoreLayerConfig(ctx, "t", "alice-personal"); err != nil {
		t.Fatalf("RestoreLayerConfig: %v", err)
	}
	if _, err := s.GetLayerConfig(ctx, "t", "alice-personal"); err != nil {
		t.Errorf("layer not recovered: %v", err)
	}
	if _, err := s.GetManifest(ctx, "t", "alice-personal", "skill/a", "1.0.0"); err != nil {
		t.Errorf("artifact not recovered: %v", err)
	}
	// Restoring a layer with no tombstone is ErrNotFound.
	if err := s.RestoreLayerConfig(ctx, "t", "alice-personal"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("restore of non-deleted layer = %v, want ErrNotFound", err)
	}
}

// Spec: §8.4 — the store side of the retention sweep hard-deletes soft-deleted
// layers and their artifacts past the 30-day recovery window, and leaves
// a recently soft-deleted layer recoverable.
func layerDeletionPurgedAfterWindow(t *testing.T, s store.Store) {
	t.Helper()
	ctx := context.Background()
	mustCreateTenant(t, s, "t")
	// A layer soft-deleted 40 days ago (past the window): inject the
	// tombstone directly via PutLayerConfig so the test controls the age.
	oldDeleted := time.Now().UTC().Add(-40 * 24 * time.Hour)
	expired := store.LayerConfig{TenantID: "t", ID: "expired", SourceType: "local", LocalPath: "/x", DeletedAt: &oldDeleted}
	if err := s.PutLayerConfig(ctx, expired); err != nil {
		t.Fatalf("PutLayerConfig: %v", err)
	}
	expiredArt := manifestRec("t", "skill/e", "1.0.0", "he")
	expiredArt.Layer = "expired"
	expiredArt.DeletedAt = &oldDeleted
	mustPut(t, s, expiredArt)

	// A layer soft-deleted 5 days ago (still recoverable).
	recentDeleted := time.Now().UTC().Add(-5 * 24 * time.Hour)
	recent := store.LayerConfig{TenantID: "t", ID: "recent", SourceType: "local", LocalPath: "/y", DeletedAt: &recentDeleted}
	if err := s.PutLayerConfig(ctx, recent); err != nil {
		t.Fatalf("PutLayerConfig: %v", err)
	}

	cutoff := time.Now().UTC().Add(-30 * 24 * time.Hour)
	n, err := PurgeExpired(ctx, s, cutoff)
	if err != nil {
		t.Fatalf("PurgeExpired: %v", err)
	}
	if n != 1 {
		t.Errorf("purged = %d, want 1", n)
	}
	// The expired layer's artifact is gone; the recent layer is still
	// recoverable.
	deleted, _ := s.ListDeletedLayerConfigs(ctx, "t")
	if len(deleted) != 1 || deleted[0].ID != "recent" {
		t.Errorf("after purge ListDeletedLayerConfigs = %+v", deleted)
	}
	if err := s.RestoreLayerConfig(ctx, "t", "recent"); err != nil {
		t.Errorf("recent layer should still be recoverable: %v", err)
	}
}

// Spec: §7.3.1 (Removed artifacts), §8.4, §4.6 (Same-ID copies) —
// SoftDeleteArtifacts tombstones the named artifacts' live rows in one layer
// and leaves other layers' rows served; the same bytes put again by that
// layer restore a row, a put of the same bytes from another layer stores that
// layer's own copy and leaves the tombstoned row as it is, and a different
// hash in the tombstoning layer is an immutability violation; the retention
// sweep removes a row tombstoned before the cutoff in a live layer, after
// which the layer stores other bytes under the freed version.
func removedArtifactLifecycle(t *testing.T, s store.Store) {
	t.Helper()
	ctx := context.Background()
	mustCreateTenant(t, s, "t")
	put := func(id, version, hash, layer string) store.ManifestRecord {
		rec := manifestRec("t", id, version, hash)
		rec.Layer = layer
		mustPut(t, s, rec)
		return rec
	}
	gone := put("ops/gone", "1.0.0", "hg1", "L")
	put("ops/gone", "2.0.0", "hg2", "L")
	put("ops/kept", "1.0.0", "hk", "L")
	put("ops/other", "1.0.0", "ho", "M")
	// An empty list tombstones nothing.
	must(t, s.SoftDeleteArtifacts(ctx, "t", "L", nil, time.Now().UTC(), ""))
	must(t, s.SoftDeleteArtifacts(ctx, "t", "L", []string{"ops/gone", "ops/other"}, time.Now().UTC(), ""))
	served := func() string {
		rows, err := s.ListManifests(ctx, "t")
		must(t, err)
		var out []string
		for _, r := range rows {
			out = append(out, r.ArtifactID+"@"+r.Version+"/"+r.Layer)
		}
		sort.Strings(out)
		return strings.Join(out, ",")
	}
	var got []string
	got = append(got, served())

	foreign := gone
	foreign.Layer = "M"
	got = append(got, fmt.Sprint(s.PutManifest(ctx, foreign)), served())
	changed := manifestRec("t", "ops/gone", "1.0.0", "changed")
	changed.Layer = "L"
	got = append(got, fmt.Sprint(errors.Is(s.PutManifest(ctx, changed), store.ErrImmutableViolation)))
	got = append(got, fmt.Sprint(s.PutManifest(ctx, gone)), served())

	old := time.Now().UTC().Add(-40 * 24 * time.Hour)
	must(t, s.SoftDeleteArtifacts(ctx, "t", "L", []string{"ops/kept"}, old, ""))
	_, err := PurgeExpired(ctx, s, time.Now().UTC().Add(-30*24*time.Hour))
	must(t, err)
	_, keptErr := s.GetManifest(ctx, "t", "L", "ops/kept", "1.0.0")
	fresh := manifestRec("t", "ops/kept", "1.0.0", "fresh")
	fresh.Layer = "L"
	got = append(got, fmt.Sprint(errors.Is(keptErr, store.ErrNotFound)), fmt.Sprint(s.PutManifest(ctx, fresh)))
	all, err := s.ListManifestsIncludingDeleted(ctx, "t")
	must(t, err)
	got = append(got, fmt.Sprint(len(all)))

	want := []string{
		"ops/kept@1.0.0/L,ops/other@1.0.0/M",
		"<nil>", "ops/gone@1.0.0/M,ops/kept@1.0.0/L,ops/other@1.0.0/M",
		"true",
		"<nil>", "ops/gone@1.0.0/L,ops/gone@1.0.0/M,ops/kept@1.0.0/L,ops/other@1.0.0/M",
		"true", "<nil>",
		"5",
	}
	if strings.Join(got, " | ") != strings.Join(want, " | ") {
		t.Errorf("removed-artifact lifecycle:\n got  %q\n want %q", got, want)
	}
}

// servedRows renders the tenant's served rows as sorted id@version/layer.
func servedRows(t *testing.T, s store.Store, tenant string) string {
	t.Helper()
	rows, err := s.ListManifests(context.Background(), tenant)
	must(t, err)
	out := make([]string, 0, len(rows))
	for _, r := range rows {
		out = append(out, r.ArtifactID+"@"+r.Version+"/"+r.Layer)
	}
	sort.Strings(out)
	return strings.Join(out, ",")
}

// Spec: §7.3.1 (Removed artifacts) — a cycle that removes more artifacts
// than one SQL statement can bind (here 70,000, above the SQLite and
// Postgres parameter limits) tombstones every named row of the layer, and
// leaves an unnamed row and another layer's row served.
func softDeleteManyArtifacts(t *testing.T, s store.Store) {
	t.Helper()
	mustCreateTenant(t, s, "t")
	for _, r := range [][2]string{{"ops/first", "L"}, {"ops/last", "L"}, {"ops/kept", "L"}, {"ops/other", "M"}} {
		rec := manifestRec("t", r[0], "1.0.0", "h"+r[0]+r[1])
		rec.Layer = r[1]
		mustPut(t, s, rec)
	}
	ids := make([]string, 70000)
	for i := range ids {
		ids[i] = fmt.Sprintf("ops/absent-%d", i)
	}
	ids[0], ids[1], ids[len(ids)-1] = "ops/first", "ops/other", "ops/last"
	must(t, s.SoftDeleteArtifacts(context.Background(), "t", "L", ids, time.Now().UTC(), ""))
	if got, want := servedRows(t, s, "t"), "ops/kept@1.0.0/L,ops/other@1.0.0/M"; got != want {
		t.Errorf("served after removing 70,000 IDs = %q, want %q", got, want)
	}
}

// Spec: §7.3.1 (Removed artifacts) — a later ClaimLayerIngest supersedes an
// earlier claim: SoftDeleteArtifacts and RecordLayerIngest under the earlier
// claim return ErrIngestSuperseded and change nothing, also for an empty
// list, and the latest claim tombstones and records only the ingest columns.
// A claim returns the claim it replaced, and ReleaseLayerIngest hands a claim
// back only while it is the latest. An update that leaves the source as
// stored keeps the claim, DeleteLayerConfig clears it so a restore does not
// revive it, and an absent or unregistered layer cannot be claimed.
func layerIngestClaim(t *testing.T, s store.Store) {
	t.Helper()
	ctx := context.Background()
	mustCreateTenant(t, s, "t")
	cfg := store.LayerConfig{TenantID: "t", ID: "L", SourceType: "git", Repo: "https://git.acme.com/x.git", Order: 3, WebhookSecret: "s1"}
	must(t, s.PutLayerConfig(ctx, cfg))
	rec := manifestRec("t", "ops/gone", "1.0.0", "hg")
	rec.Layer = "L"
	mustPut(t, s, rec)
	superseded := func(err error) bool { return errors.Is(err, store.ErrIngestSuperseded) }
	at := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)

	_, _, absentErr := s.ClaimLayerIngest(ctx, "t", "absent", "c0")
	claimed, first, err := s.ClaimLayerIngest(ctx, "t", "L", "c1")
	must(t, err)
	_, second, err := s.ClaimLayerIngest(ctx, "t", "L", "c2")
	must(t, err)
	// A failing cycle hands its claim back only while it is the latest: the
	// release of c1, which c2 replaced, changes nothing, and c9 hands c2 back.
	_, ninth, err := s.ClaimLayerIngest(ctx, "t", "L", "c9")
	must(t, err)
	must(t, s.ReleaseLayerIngest(ctx, "t", "L", "c1", "c0"))
	must(t, s.ReleaseLayerIngest(ctx, "t", "L", "c9", ninth))
	// A config update made between the claim and the record keeps the claim.
	update, err := s.GetLayerConfig(ctx, "t", "L")
	must(t, err)
	vis := update.VisibilityState()
	update.Public, update.WebhookSecret = true, "s2"
	must(t, s.PutLayerConfigIf(ctx, update, vis))
	got := []bool{
		errors.Is(absentErr, store.ErrNotFound),
		claimed.Order == 3 && first == "" && second == "c1" && ninth == "c2",
		superseded(s.SoftDeleteArtifacts(ctx, "t", "L", []string{"ops/gone"}, at, "c1")),
		superseded(s.SoftDeleteArtifacts(ctx, "t", "L", nil, at, "c1")),
		superseded(s.RecordLayerIngest(ctx, "t", "L", "c1", "r1", &at)),
		servedRows(t, s, "t") == "ops/gone@1.0.0/L",
		s.SoftDeleteArtifacts(ctx, "t", "L", nil, at, "c2") == nil,
		s.SoftDeleteArtifacts(ctx, "t", "L", []string{"ops/gone"}, at, "c2") == nil,
		servedRows(t, s, "t") == "",
		s.RecordLayerIngest(ctx, "t", "L", "c2", "r2", &at) == nil,
	}
	stored, err := s.GetLayerConfig(ctx, "t", "L")
	must(t, err)
	got = append(got, stored.LastIngestedRef == "r2" && stored.LastIngestedAt != nil && stored.LastIngestedAt.Equal(at) &&
		stored.Public && stored.WebhookSecret == "s2" && stored.Order == 3)

	// Handing back to no previous claim leaves the layer claimed by no cycle.
	_, _, err = s.ClaimLayerIngest(ctx, "t", "L", "c4")
	must(t, err)
	must(t, s.ReleaseLayerIngest(ctx, "t", "L", "c4", ""))
	got = append(got, superseded(s.SoftDeleteArtifacts(ctx, "t", "L", nil, at, "c4")))

	must(t, s.DeleteLayerConfig(ctx, "t", "L"))
	_, _, deletedErr := s.ClaimLayerIngest(ctx, "t", "L", "c3")
	got = append(got, errors.Is(deletedErr, store.ErrNotFound), superseded(s.RecordLayerIngest(ctx, "t", "L", "c2", "r3", &at)))
	must(t, s.RestoreLayerConfig(ctx, "t", "L"))
	got = append(got, superseded(s.SoftDeleteArtifacts(ctx, "t", "L", nil, at, "c2")))

	want := []bool{true, true, true, true, true, true, true, true, true, true, true, true, true, true, true}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("claim sequence = %v, want %v", got, want)
	}
}

// Spec: §7.3.1 (Removed artifacts), §8.4 — restoring an unregistered layer
// serves again the artifacts the unregister soft-deleted and leaves an
// artifact an earlier ingest removed soft-deleted, with its own tombstone, so
// the purge still reaches it.
func layerRestoreKeepsRemovedArtifacts(t *testing.T, s store.Store) {
	t.Helper()
	ctx := context.Background()
	mustCreateTenant(t, s, "t")
	must(t, s.PutLayerConfig(ctx, store.LayerConfig{TenantID: "t", ID: "L", SourceType: "local", LocalPath: "/x"}))
	for _, id := range []string{"ops/kept", "ops/gone"} {
		rec := manifestRec("t", id, "1.0.0", "h"+id)
		rec.Layer = "L"
		mustPut(t, s, rec)
	}
	removedAt := time.Now().UTC().Add(-40 * 24 * time.Hour)
	must(t, s.SoftDeleteArtifacts(ctx, "t", "L", []string{"ops/gone"}, removedAt, ""))
	must(t, s.DeleteLayerConfig(ctx, "t", "L"))
	must(t, s.RestoreLayerConfig(ctx, "t", "L"))
	_, err := PurgeExpired(ctx, s, time.Now().UTC().Add(-30*24*time.Hour))
	must(t, err)
	all, err := s.ListManifestsIncludingDeleted(ctx, "t")
	must(t, err)
	if got, want := fmt.Sprintf("%s | %d", servedRows(t, s, "t"), len(all)), "ops/kept@1.0.0/L | 1"; got != want {
		t.Errorf("after an ingest removal, unregister, restore, and purge: served | stored = %q, want %q", got, want)
	}
}

// Spec: §4.7.1 — GetTenant on a missing tenant returns ErrTenantNotFound.
func getTenantNotFound(t *testing.T, s store.Store) {
	t.Helper()
	if _, err := s.GetTenant(context.Background(), "missing"); !errors.Is(err, store.ErrTenantNotFound) {
		t.Errorf("got %v, want ErrTenantNotFound", err)
	}
}

// Spec: §4.7.8 / §7.3.1 — the per-tenant Quota round-trips through
// CreateTenant/GetTenant on every backend, including the §7.3.1
// MaxUserLayers cap that the user-defined-layer enforcement reads.
// A backend that drops a quota field would let the cap fall
// back to its default and silently ignore the tenant override.
func quotaRoundTrips(t *testing.T, s store.Store) {
	t.Helper()
	ctx := context.Background()
	want := store.Quota{
		StorageBytes:      1 << 30,
		SearchQPS:         50,
		MaterializeRate:   25,
		AuditVolumePerDay: 100000,
		MaxUserLayers:     7,
	}
	if err := s.CreateTenant(ctx, store.Tenant{ID: "q", Name: "q", Quota: want}); err != nil {
		t.Fatalf("CreateTenant: %v", err)
	}
	got, err := s.GetTenant(ctx, "q")
	if err != nil {
		t.Fatalf("GetTenant: %v", err)
	}
	if got.Quota != want {
		t.Errorf("Quota round-trip = %+v, want %+v", got.Quota, want)
	}
}

// Spec: §3.5 — the tenant gate expose_scope_preview round-trips through
// CreateTenant/GetTenant as a tri-state on every backend: an unset flag
// reads back nil (ScopePreviewEnabled defaults true), an explicit false
// reads back false, and an explicit true reads back true. A backend that
// dropped the column would silently re-enable the endpoint a tenant
// disabled.
func scopePreviewFlagRoundTrips(t *testing.T, s store.Store) {
	t.Helper()
	ctx := context.Background()
	ptr := func(b bool) *bool { return &b }
	cases := []struct {
		id       string
		flag     *bool
		wantEnab bool
	}{
		{"unset", nil, true},
		{"off", ptr(false), false},
		{"on", ptr(true), true},
	}
	for _, c := range cases {
		if err := s.CreateTenant(ctx, store.Tenant{ID: c.id, Name: c.id, ExposeScopePreview: c.flag}); err != nil {
			t.Fatalf("CreateTenant(%s): %v", c.id, err)
		}
		got, err := s.GetTenant(ctx, c.id)
		if err != nil {
			t.Fatalf("GetTenant(%s): %v", c.id, err)
		}
		if c.flag == nil {
			if got.ExposeScopePreview != nil {
				t.Errorf("%s: ExposeScopePreview = %v, want nil (unset round-trips as NULL)", c.id, *got.ExposeScopePreview)
			}
		} else if got.ExposeScopePreview == nil || *got.ExposeScopePreview != *c.flag {
			t.Errorf("%s: ExposeScopePreview = %v, want %v", c.id, got.ExposeScopePreview, *c.flag)
		}
		if got.ScopePreviewEnabled() != c.wantEnab {
			t.Errorf("%s: ScopePreviewEnabled() = %v, want %v", c.id, got.ScopePreviewEnabled(), c.wantEnab)
		}
	}
}

// Spec: §4.7.1 — CreateTenant is idempotent. Re-creating an existing
// tenant ID is a no-op that preserves the stored row; it does not
// overwrite the name, quota, or scope-preview gate, and it is not an
// error. SQLite (INSERT OR IGNORE) and Postgres (ON CONFLICT (id) DO
// NOTHING) enforce this, and Memory must match. A backend that overwrote
// on re-create would let a duplicate create reset a tenant's quota or
// re-enable a gate the operator disabled.
func createTenantIdempotentNoOverwrite(t *testing.T, s store.Store) {
	t.Helper()
	ctx := context.Background()
	ptr := func(b bool) *bool { return &b }
	original := store.Tenant{
		ID:   "acme",
		Name: "Acme Corp",
		Quota: store.Quota{
			StorageBytes:      1 << 30,
			SearchQPS:         50,
			MaterializeRate:   25,
			AuditVolumePerDay: 100000,
			MaxUserLayers:     7,
		},
		ExposeScopePreview: ptr(false),
	}
	must(t, s.CreateTenant(ctx, original))
	// A second create with the same ID and different values must be an
	// idempotent no-op: no error and no overwrite.
	must(t, s.CreateTenant(ctx, store.Tenant{
		ID:   "acme",
		Name: "Globex",
		Quota: store.Quota{
			StorageBytes:      1,
			SearchQPS:         1,
			MaterializeRate:   1,
			AuditVolumePerDay: 1,
			MaxUserLayers:     99,
		},
		ExposeScopePreview: ptr(true),
	}))
	got, err := s.GetTenant(ctx, "acme")
	must(t, err)
	// One comparison over the mutable fields keeps a single failure
	// branch; the message prints every field so a regression still names
	// what was overwritten.
	gotPreview := got.ExposeScopePreview != nil && *got.ExposeScopePreview
	wantPreview := original.ExposeScopePreview != nil && *original.ExposeScopePreview
	if got.Name != original.Name || got.Quota != original.Quota || gotPreview != wantPreview {
		t.Errorf("re-create overwrote tenant: got {name=%q quota=%+v preview=%v}, want {name=%q quota=%+v preview=%v}",
			got.Name, got.Quota, gotPreview, original.Name, original.Quota, wantPreview)
	}
}

// Spec: §4.7.1 — a newly created tenant is active on every backend. The SQL
// backends rely on the active-column default; Memory sets Active explicitly
// because its zero value is false. A backend that created an inactive tenant
// would leave the default org and every provisioned tenant unresolvable.
func tenantCreatedActiveByDefault(t *testing.T, s store.Store) {
	t.Helper()
	ctx := context.Background()
	must(t, s.CreateTenant(ctx, store.Tenant{ID: "active-org", Name: "Active"}))
	got, err := s.GetTenant(ctx, "active-org")
	must(t, err)
	if !got.Active {
		t.Errorf("a newly created tenant is not Active; GetTenant returned %+v", got)
	}
}

// Spec: §7.3.3 — ListTenants returns every provisioned tenant with its fields
// and active flag. The assertion locates the created tenants rather than
// asserting an exact count so it is robust to a shared backend.
func tenantListIncludesCreated(t *testing.T, s store.Store) {
	t.Helper()
	ctx := context.Background()
	must(t, s.CreateTenant(ctx, store.Tenant{ID: "list-org-a", Name: "List A", Quota: store.Quota{StorageBytes: 100}}))
	must(t, s.CreateTenant(ctx, store.Tenant{ID: "list-org-b", Name: "List B"}))
	got, err := s.ListTenants(ctx)
	must(t, err)
	byID := make(map[string]store.Tenant, len(got))
	for _, tn := range got {
		byID[tn.ID] = tn
	}
	a, okA := byID["list-org-a"]
	b, okB := byID["list-org-b"]
	if !okA || !okB {
		t.Fatalf("ListTenants missing created tenants (a=%v b=%v) among %d listed", okA, okB, len(got))
	}
	if !a.Active || !b.Active || a.Name != "List A" || a.Quota.StorageBytes != 100 {
		t.Errorf("ListTenants returned wrong fields: a=%+v, b.Active=%v", a, b.Active)
	}
}

// Spec: §7.3.3 — UpdateTenant writes the whole mutable record (Quota,
// ExposeScopePreview, Active), preserves the ID and name, ignores any Name on
// the argument, and returns ErrTenantNotFound for an unknown ID.
func tenantUpdateWritesMutableFields(t *testing.T, s store.Store) {
	t.Helper()
	ctx := context.Background()
	must(t, s.CreateTenant(ctx, store.Tenant{ID: "update-org", Name: "Original", Quota: store.Quota{StorageBytes: 1, SearchQPS: 2}}))
	off := false
	must(t, s.UpdateTenant(ctx, store.Tenant{
		ID:                 "update-org",
		Name:               "Ignored",
		Quota:              store.Quota{StorageBytes: 999, SearchQPS: 50, MaxUserLayers: 7},
		ExposeScopePreview: &off,
		Active:             true,
	}))
	got, err := s.GetTenant(ctx, "update-org")
	must(t, err)
	espOff := got.ExposeScopePreview != nil && !*got.ExposeScopePreview
	if got.Name != "Original" || got.Quota.StorageBytes != 999 || got.Quota.SearchQPS != 50 || got.Quota.MaxUserLayers != 7 || !espOff {
		t.Errorf("UpdateTenant wrote the wrong record: got %+v (expose-off=%v), want name preserved, quota {999,50,_,_,7}, expose false", got, espOff)
	}
	if err := s.UpdateTenant(ctx, store.Tenant{ID: "update-missing"}); !errors.Is(err, store.ErrTenantNotFound) {
		t.Errorf("UpdateTenant(unknown) = %v, want ErrTenantNotFound", err)
	}
}

// Spec: §4.7.11 (Tenant trust floor) — a tenant's trust floor is written by
// CreateTenant and UpdateTenant and read back by GetTenant and ListTenants
// as written, and an update with the zero floor removes it.
func tenantTrustFloorRoundTrip(t *testing.T, s store.Store) {
	t.Helper()
	ctx := context.Background()
	floor := store.TrustFloor{Mode: "warn", RequireTypes: []string{"hook"}, Signers: []store.TrustFloorSigner{
		{Issuer: "https://token.actions.githubusercontent.com", SourceRepositoryOwner: "https://github.com/acme", SourceRepositoryRef: "refs/heads/main"},
		{Issuer: "https://issuer.acme.com", Instance: "acme-sigstore", SourceRepositoryOwnerID: "42", Identity: "ci@acme.com"},
	}}
	must(t, s.CreateTenant(ctx, store.Tenant{ID: "floor-org", Name: "Floor", TrustFloor: floor}))
	raised := floor.Clone()
	raised.Mode = "require"
	must(t, s.UpdateTenant(ctx, store.Tenant{ID: "floor-org", Active: true, TrustFloor: raised}))
	got, err := s.GetTenant(ctx, "floor-org")
	must(t, err)
	list, err := s.ListTenants(ctx)
	must(t, err)
	listed := store.TrustFloor{}
	for _, lt := range list {
		if lt.ID == "floor-org" {
			listed = lt.TrustFloor
		}
	}
	must(t, s.UpdateTenant(ctx, store.Tenant{ID: "floor-org", Active: true}))
	cleared, err := s.GetTenant(ctx, "floor-org")
	must(t, err)
	if !reflect.DeepEqual(got.TrustFloor, raised) || !reflect.DeepEqual(listed, raised) || !cleared.TrustFloor.IsZero() {
		t.Errorf("trust floor round trip: get %+v, list %+v, cleared %+v; want %+v and then the zero floor", got.TrustFloor, listed, cleared.TrustFloor, raised)
	}
}

// Spec: §7.3.3, §4.7.11 (Tenant trust floor) — UpdateTenantIf writes only
// while the stored mutable record equals the one the caller read: a write
// from a stale read is refused with ErrTenantChanged and stores nothing, so
// it cannot write back a floor another write changed, and an unknown ID is
// ErrTenantNotFound. A floor that breaks the floor rules the store decides
// is refused by every tenant write.
func tenantUpdateIfIsConditional(t *testing.T, s store.Store) {
	t.Helper()
	ctx := context.Background()
	must(t, s.CreateTenant(ctx, store.Tenant{ID: "cas-org", Name: "CAS"}))
	read, err := s.GetTenant(ctx, "cas-org")
	must(t, err)
	raised := read
	raised.TrustFloor = store.TrustFloor{Mode: "require", RequireTypes: []string{"hook"}}
	must(t, s.UpdateTenantIf(ctx, raised, read))
	stale := read
	stale.Quota.StorageBytes = 5
	staleErr := s.UpdateTenantIf(ctx, stale, read)
	missingErr := s.UpdateTenantIf(ctx, store.Tenant{ID: "cas-missing"}, store.Tenant{ID: "cas-missing"})
	bad := raised
	bad.TrustFloor = store.TrustFloor{Mode: "REQUIRE"}
	badErrs := []error{s.UpdateTenant(ctx, bad), s.UpdateTenantIf(ctx, bad, raised),
		s.CreateTenant(ctx, store.Tenant{ID: "cas-bad", TrustFloor: store.TrustFloor{RequireTypes: []string{"hook"}}})}
	got, err := s.GetTenant(ctx, "cas-org")
	must(t, err)
	_, absentErr := s.GetTenant(ctx, "cas-bad")
	if !errors.Is(staleErr, store.ErrTenantChanged) || !errors.Is(missingErr, store.ErrTenantNotFound) ||
		badErrs[0] == nil || badErrs[1] == nil || badErrs[2] == nil || !errors.Is(absentErr, store.ErrTenantNotFound) ||
		got.Quota.StorageBytes != 0 || got.TrustFloor.Mode != "require" {
		t.Errorf("conditional tenant write: stale %v, missing %v, refusals %v, absent %v, stored %+v", staleErr, missingErr, badErrs, absentErr, got)
	}
}

// Spec: §4.7.1 — DeactivateTenant is soft: it flips Active false, keeps the
// tenant's data, and returns ErrTenantNotFound for an unknown ID. UpdateTenant
// with Active true reactivates it.
func tenantDeactivateIsSoft(t *testing.T, s store.Store) {
	t.Helper()
	ctx := context.Background()
	must(t, s.CreateTenant(ctx, store.Tenant{ID: "deactivate-org", Name: "Deact", Quota: store.Quota{StorageBytes: 42}}))
	must(t, s.DeactivateTenant(ctx, "deactivate-org"))
	got, err := s.GetTenant(ctx, "deactivate-org")
	must(t, err) // soft: the row still exists
	if got.Active || got.Name != "Deact" || got.Quota.StorageBytes != 42 {
		t.Errorf("DeactivateTenant: got %+v, want inactive with data preserved", got)
	}
	must(t, s.UpdateTenant(ctx, store.Tenant{ID: "deactivate-org", Quota: got.Quota, ExposeScopePreview: got.ExposeScopePreview, Active: true}))
	got2, err := s.GetTenant(ctx, "deactivate-org")
	must(t, err)
	if !got2.Active {
		t.Errorf("UpdateTenant Active:true did not reactivate the tenant")
	}
	if err := s.DeactivateTenant(ctx, "deactivate-missing"); !errors.Is(err, store.ErrTenantNotFound) {
		t.Errorf("DeactivateTenant(unknown) = %v, want ErrTenantNotFound", err)
	}
}

// Spec: §4.7.1 Operator role — GrantOperator records an instance-level grant
// keyed by identity (idempotent), IsOperator reports it, and a grant does not
// leak to another identity.
func operatorGrantsRoundTrip(t *testing.T, s store.Store) {
	t.Helper()
	ctx := context.Background()
	ok, err := s.IsOperator(ctx, "alice@acme.com")
	must(t, err)
	if ok {
		t.Errorf("IsOperator(ungranted) = true, want false")
	}
	must(t, s.GrantOperator(ctx, "alice@acme.com"))
	must(t, s.GrantOperator(ctx, "alice@acme.com")) // idempotent
	gotAlice, err := s.IsOperator(ctx, "alice@acme.com")
	must(t, err)
	gotBob, err := s.IsOperator(ctx, "bob@acme.com")
	must(t, err)
	if !gotAlice || gotBob {
		t.Errorf("after grant: IsOperator(alice)=%v (want true), IsOperator(bob)=%v (want false; grants must not leak)", gotAlice, gotBob)
	}
}

// Spec: §4.7 — GetManifest on a missing manifest returns ErrNotFound.
func getManifestNotFound(t *testing.T, s store.Store) {
	t.Helper()
	mustCreateTenant(t, s, "a")
	if _, err := s.GetManifest(context.Background(), "a", "test-layer", "missing", "1.0.0"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("got %v, want ErrNotFound", err)
	}
}

// Spec: §7.2 / §4.4 — bundled resource refs persist on the manifest
// record and survive GetManifest and ListManifests so the data plane can
// serve them. Inline bytes (small resources), the content hash, size,
// and content type all round-trip; without a backing column the SQL
// backends would silently drop them.
func resourcesRoundTrip(t *testing.T, s store.Store) {
	t.Helper()
	ctx := context.Background()
	mustCreateTenant(t, s, "a")
	rec := manifestRec("a", "finance/run", "1.0.0", "sha:1")
	rec.Resources = []store.ResourceRef{
		{
			Path:        "scripts/run.py",
			ContentHash: "sha256:aaaa",
			Size:        12,
			ContentType: "text/x-python",
			Inline:      []byte("print('hi')\n"),
		},
		{
			// A large resource carries no inline bytes (served from object storage).
			Path:        "data/big.bin",
			ContentHash: "sha256:bbbb",
			Size:        9_000_000,
			ContentType: "application/octet-stream",
		},
	}
	mustPut(t, s, rec)

	check := func(label string, got store.ManifestRecord) {
		if len(got.Resources) != 2 {
			t.Fatalf("%s: Resources len = %d, want 2 (%+v)", label, len(got.Resources), got.Resources)
		}
		small := got.Resources[0]
		if small.Path != "scripts/run.py" || small.ContentHash != "sha256:aaaa" ||
			small.Size != 12 || small.ContentType != "text/x-python" ||
			string(small.Inline) != "print('hi')\n" {
			t.Errorf("%s: small ref not preserved: %+v", label, small)
		}
		large := got.Resources[1]
		if large.Path != "data/big.bin" || large.ContentHash != "sha256:bbbb" ||
			large.Size != 9_000_000 || large.Inline != nil {
			t.Errorf("%s: large ref not preserved (inline must be nil): %+v", label, large)
		}
	}

	got, err := s.GetManifest(ctx, "a", "test-layer", "finance/run", "1.0.0")
	if err != nil {
		t.Fatalf("GetManifest: %v", err)
	}
	check("GetManifest", got)

	list, err := s.ListManifests(ctx, "a")
	if err != nil {
		t.Fatalf("ListManifests: %v", err)
	}
	if len(list) != 1 {
		t.Fatalf("ListManifests len = %d, want 1", len(list))
	}
	check("ListManifests", list[0])

	// A record with no bundled resources round-trips to an empty/nil slice.
	bare := manifestRec("a", "finance/bare", "1.0.0", "sha:2")
	mustPut(t, s, bare)
	gotBare, err := s.GetManifest(ctx, "a", "test-layer", "finance/bare", "1.0.0")
	if err != nil {
		t.Fatalf("GetManifest(bare): %v", err)
	}
	if len(gotBare.Resources) != 0 {
		t.Errorf("bare record Resources = %+v, want none", gotBare.Resources)
	}
}

// ----- helpers --------------------------------------------------------------

func manifestRec(tenant, id, version, hash string) store.ManifestRecord {
	return store.ManifestRecord{
		TenantID:    tenant,
		ArtifactID:  id,
		Version:     version,
		ContentHash: hash,
		Type:        "skill",
		Description: "desc " + id,
		Tags:        []string{"t1", "t2"},
		Sensitivity: "low",
		Layer:       "test-layer",
		Frontmatter: []byte("---\ntype: skill\n---\n"),
		Body:        []byte("body of " + id),
	}
}

func mustCreateTenant(t *testing.T, s store.Store, id string) {
	t.Helper()
	if err := s.CreateTenant(context.Background(), store.Tenant{ID: id, Name: id}); err != nil {
		t.Fatalf("CreateTenant(%s): %v", id, err)
	}
}

func mustPut(t *testing.T, s store.Store, rec store.ManifestRecord) {
	t.Helper()
	if err := s.PutManifest(context.Background(), rec); err != nil {
		t.Fatalf("PutManifest(%s/%s@%s): %v", rec.TenantID, rec.ArtifactID, rec.Version, err)
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

// Spec: §7.3.1 (Patch semantics on the update body) — a layer write
// conditional on the stored trust requirements applies while they equal the
// expected ones, keeping the held visibility without a visibility condition
// and writing it with one; it refuses a changed requirement list and a
// changed visibility, writing nothing, and a row the store does not hold.
func layerWriteIfTrust(t *testing.T, s store.Store) {
	t.Helper()
	ctx := context.Background()
	mustCreateTenant(t, s, "t")
	alice := []store.TrustRequirement{{Signers: []store.TrustSigner{{Issuer: "i", Identity: "alice@acme.com", AnySource: true, AnyRef: true}}}}
	bob := []store.TrustRequirement{{Signers: []store.TrustSigner{{Issuer: "i", Identity: "bob@acme.com", AnySource: true, AnyRef: true}}}}
	base := store.LayerConfig{TenantID: "t", ID: "L", SourceType: "local", LocalPath: "/x", Groups: []string{"g"}, TrustMode: "warn", TrustRequirements: alice,
		CreatedAt: time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)}
	must(t, s.PutLayerConfig(ctx, base))
	held, err := s.GetLayerConfig(ctx, "t", "L")
	must(t, err)
	next := base
	next.Ref, next.Groups, next.TrustRequirements = "r1", nil, bob
	var got []string
	note := func(label string, err error) {
		cfg, gerr := s.GetLayerConfig(ctx, "t", "L")
		must(t, gerr)
		got = append(got, fmt.Sprintf("%s: %v ref=%q groups=%v reqs=%s", label, err, cfg.Ref, cfg.Groups, cfg.TrustRequirements[0].Signers[0].Identity))
	}
	note("changed", s.PutLayerConfigIfTrust(ctx, next, bob, nil))
	state := held.VisibilityState()
	state.Visibility.Organization = true
	note("visibility changed", s.PutLayerConfigIfTrust(ctx, next, alice, &state))
	note("keep", s.PutLayerConfigIfTrust(ctx, next, alice, nil))
	next.Ref, next.TrustRequirements = "r2", alice
	held, err = s.GetLayerConfig(ctx, "t", "L")
	must(t, err)
	next.Revision = held.Revision
	state = held.VisibilityState()
	note("with visibility", s.PutLayerConfigIfTrust(ctx, next, bob, &state))
	absent := next
	absent.ID = "absent"
	got = append(got, fmt.Sprint(errors.Is(s.PutLayerConfigIfTrust(ctx, absent, nil, nil), store.ErrNotFound)))
	want := []string{
		"changed: " + store.ErrTrustRequirementsChanged.Error() + ` ref="" groups=[g] reqs=alice@acme.com`,
		"visibility changed: " + store.ErrVisibilityChanged.Error() + ` ref="" groups=[g] reqs=alice@acme.com`,
		`keep: <nil> ref="r1" groups=[g] reqs=bob@acme.com`,
		`with visibility: <nil> ref="r2" groups=[] reqs=alice@acme.com`,
		"true",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("got:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}
