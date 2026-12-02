package store

import (
	"context"
	"strconv"
	"testing"
	"time"
)

// checkOutboxLayer queues a row of layer team through
// PutManifestWithVectorPending and checks that the outbox row records the
// manifest's layer, whatever layer the caller passed.
func checkOutboxLayer(t *testing.T, ob VectorOutbox, tenant string) {
	t.Helper()
	ctx := context.Background()
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	rec := ManifestRecord{TenantID: tenant, ArtifactID: "team/a", Version: "1.0.0", ContentHash: "sha256:a",
		Type: "agent", Description: "d", Layer: "team"}
	if err := ob.PutManifestWithVectorPending(ctx, rec, VectorPending{TenantID: tenant, ArtifactID: "team/a",
		Version: "1.0.0", Layer: "other", Text: "t", EnqueuedAt: now, NextRetryAt: now}, ""); err != nil {
		t.Fatal(err)
	}
	rows, err := ob.ListVectorPending(ctx, 1000, now.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		if r.TenantID == tenant && r.ArtifactID == "team/a" {
			if r.Layer != "team" {
				t.Errorf("outbox row layer = %q, want the manifest's layer team", r.Layer)
			}
			_ = ob.MarkVectorPendingDone(ctx, tenant, "other", "team/a", "1.0.0")
			return
		}
	}
	t.Errorf("no outbox row for team/a: %+v", rows)
}

// Spec: §4.7 — the outbox row records the layer of the manifest it was
// queued with, in every store.
func TestVectorOutbox_RowRecordsManifestLayer(t *testing.T) {
	for name, ob := range outboxBackends(t) {
		t.Run(name, func(t *testing.T) { checkOutboxLayer(t, ob, "default") })
	}
}

// Spec: §4.7 — the Postgres outbox row records the manifest's layer. It
// skips without PODIUM_POSTGRES_DSN.
func TestVectorOutbox_RowRecordsManifestLayerPostgres(t *testing.T) {
	tenant := "obl-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	p, _ := openPostgresOrg(t, tenant)
	checkOutboxLayer(t, p, tenant)
}
