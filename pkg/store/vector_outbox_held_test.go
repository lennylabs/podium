package store

import (
	"context"
	"strconv"
	"testing"
	"time"
)

// heldOutbox is the part of Store the held-row test exercises.
type heldOutbox interface {
	VectorOutbox
	CreateTenant(ctx context.Context, t Tenant) error
	PutLayerConfig(ctx context.Context, cfg LayerConfig) error
	DeleteLayerConfig(ctx context.Context, tenantID, id string) error
}

// checkHeldRows queues two rows of tenant, holds the older one, and checks
// that the outbox statistics leave it out until a failed attempt or a new
// enqueue clears the mark. The depth is compared with the depth before the
// test, so rows of other tenants in a shared database do not matter.
func checkHeldRows(t *testing.T, ob heldOutbox, tenant string, checkOldest bool) {
	t.Helper()
	ctx := context.Background()
	if err := ob.PutLayerConfig(ctx, LayerConfig{TenantID: tenant, ID: "team", SourceType: "local", LocalPath: "/x"}); err != nil {
		t.Fatal(err)
	}
	base, _, err := ob.VectorOutboxStats(ctx)
	if err != nil {
		t.Fatal(err)
	}
	old := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	young := old.Add(time.Hour)
	put := func(id string, at time.Time) {
		t.Helper()
		rec := ManifestRecord{TenantID: tenant, ArtifactID: id, Version: "1.0.0", ContentHash: "sha256:" + id,
			Type: "agent", Description: "d", Layer: "team"}
		if err := ob.PutManifestWithVectorPending(ctx, rec, VectorPending{TenantID: tenant, ArtifactID: id,
			Version: "1.0.0", Layer: "team", Text: "t", EnqueuedAt: at, NextRetryAt: at}, ""); err != nil {
			t.Fatal(err)
		}
	}
	want := func(step string, depth int, oldest time.Time) {
		t.Helper()
		d, o, err := ob.VectorOutboxStats(ctx)
		if err != nil || d-base != depth {
			t.Fatalf("%s: depth = %d (base %d), %v; want %d more", step, d, base, err, depth)
		}
		if checkOldest && !o.Equal(oldest) {
			t.Errorf("%s: oldest = %v, want %v", step, o, oldest)
		}
	}
	put("team/old", old)
	put("team/young", young)
	want("queued", 2, old)
	if err := ob.MarkVectorPendingHeld(ctx, tenant, "team", "team/old", "1.0.0", young, "held"); err != nil {
		t.Fatal(err)
	}
	want("held", 1, young)
	rows, _ := ob.ListVectorPending(ctx, 100, young.Add(time.Minute))
	held := false
	for _, r := range rows {
		if r.TenantID == tenant && r.ArtifactID == "team/old" {
			held = r.Attempts == 1 && r.LastError == "held"
		}
	}
	if !held {
		t.Errorf("held row not listed for the drain with its attempt and reason: %+v", rows)
	}
	if err := ob.MarkVectorPendingRetry(ctx, tenant, "team", "team/old", "1.0.0", young, "failed"); err != nil {
		t.Fatal(err)
	}
	want("retried", 2, old)
	if err := ob.MarkVectorPendingHeld(ctx, tenant, "team", "team/old", "1.0.0", young, "held"); err != nil {
		t.Fatal(err)
	}
	// Unregistering the layer soft-deletes the manifest; ingesting it again
	// enqueues the row anew, which clears the mark.
	if err := ob.DeleteLayerConfig(ctx, tenant, "team"); err != nil {
		t.Fatal(err)
	}
	put("team/old", old)
	want("re-enqueued", 2, old)
	for _, id := range []string{"team/old", "team/young"} {
		_ = ob.MarkVectorPendingDone(ctx, tenant, "team", id, "1.0.0")
	}
}

// Spec: §4.7 — a row the drain holds for an unregistered layer is left out of
// the outbox depth and the oldest-row age; a failed attempt or a new enqueue
// clears the mark.
func TestVectorOutbox_HeldRowsLeftOutOfStats(t *testing.T) {
	sq, err := OpenSQLite(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sq.Close() })
	for name, ob := range map[string]heldOutbox{"memory": NewMemory(), "sqlite": sq} {
		t.Run(name, func(t *testing.T) {
			if err := ob.CreateTenant(context.Background(), Tenant{ID: "t", Name: "t"}); err != nil {
				t.Fatal(err)
			}
			checkHeldRows(t, ob, "t", true)
		})
	}
}

// Spec: §4.7 — the Postgres outbox leaves held rows out of its statistics.
// It skips without PODIUM_POSTGRES_DSN.
func TestVectorOutbox_HeldRowsLeftOutOfStatsPostgres(t *testing.T) {
	tenant := "held-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	p, _ := openPostgresOrg(t, tenant)
	checkHeldRows(t, p, tenant, false)
}
