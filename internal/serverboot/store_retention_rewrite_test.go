package serverboot

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/store"
	"github.com/lennylabs/podium/pkg/vector/vectortest"
)

// writeAfterPurge runs after a purge transaction commits what a registration
// and an ingest can do before the sweep's post-commit deletion: they store
// the purged key again and its outbox write puts its vector.
type writeAfterPurge struct {
	store.Store
	after func() error
}

func (w writeAfterPurge) PurgeExpiredLayer(ctx context.Context, tenant, layerID string, before time.Time) (bool, error) {
	ok, err := w.Store.PurgeExpiredLayer(ctx, tenant, layerID, before)
	if err == nil && ok {
		err = w.after()
	}
	return ok, err
}

func (w writeAfterPurge) PurgeExpiredArtifactRemovals(ctx context.Context, tenant string, due store.RemovedRows) (int, error) {
	n, err := w.Store.PurgeExpiredArtifactRemovals(ctx, tenant, due)
	if err == nil && n > 0 {
		err = w.after()
	}
	return n, err
}

// deleteHookVec runs beforeDelete once, before the first delete of a vector
// it has not run for yet, so a test can store a row again between the
// sweep's read of the rows and its delete.
type deleteHookVec struct {
	*vectortest.Managed
	beforeDelete *func()
}

func (v deleteHookVec) Delete(ctx context.Context, tenantID, layerID, artifactID, version string) error {
	if f := *v.beforeDelete; f != nil {
		*v.beforeDelete = nil
		f()
	}
	return v.Managed.Delete(ctx, tenantID, layerID, artifactID, version)
}

// recordingRewriter records the rows the sweep asks it to write again.
type recordingRewriter struct{ rows *[]string }

func (w recordingRewriter) RewriteServedVectors(_ context.Context, tenantID string, rows store.RemovedRows) []core.ReembedFailure {
	for _, m := range rows.Versions {
		*w.rows = append(*w.rows, tenantID+"/"+m.Layer+"/"+m.ArtifactID)
	}
	return nil
}

// Spec: §8.4, §13.4 (Key migrations) — a row stored again between the read
// that the post-purge deletion runs and its delete is written again: the
// sweep asks the registry to write the vector of every version it deleted
// again, and the registry writes those the store serves.
func TestStoreRetention_PostPurgeDeletionWritesARowStoredAgainMidway(t *testing.T) {
	ctx := context.Background()
	mem := store.NewMemory()
	if err := mem.CreateTenant(ctx, store.Tenant{ID: "t"}); err != nil {
		t.Fatal(err)
	}
	gone := time.Now().UTC().Add(-time.Hour)
	row := store.ManifestRecord{TenantID: "t", ArtifactID: "L/a", Version: "1.0.0", ContentHash: "sha256:a", Type: "agent", Description: "d", Layer: "L", DeletedAt: &gone}
	if err := mem.PutLayerConfig(ctx, store.LayerConfig{TenantID: "t", ID: "L", SourceType: "local", LocalPath: "/x"}); err != nil {
		t.Fatal(err)
	}
	if err := mem.PutManifest(ctx, row); err != nil {
		t.Fatal(err)
	}
	var hook func()
	vec := deleteHookVec{Managed: vectortest.NewManaged(8), beforeDelete: &hook}
	var rewritten []string
	st := writeAfterPurge{Store: mem, after: func() error {
		hook = func() {
			again := row
			again.DeletedAt, again.ContentHash = nil, "sha256:b"
			if err := mem.PutManifest(ctx, again); err != nil {
				t.Error(err)
			}
		}
		return nil
	}}
	now := time.Now().UTC().Add(time.Hour)
	storeRetention{st: st, vec: vec, rewrite: recordingRewriter{&rewritten}, layerWindow: time.Minute, now: func() time.Time { return now }}.runOnce(ctx)
	if fmt.Sprint(rewritten) != "[t/L/L/a t/L/L/a]" {
		t.Errorf("rows written again = %v, want L/a after the removal purge and after the post-purge deletion", rewritten)
	}
}

// Spec: §8.4, §13.4 (Key migrations) — the deletion that follows a purge on a
// managed backend deletes only the vectors of purged versions whose rows are
// still gone, so a version that a registration of the same layer ID and an
// ingest stored again after the purge committed keeps the vector its outbox
// write produced, after the purge of an unregistered layer and after the
// purge of removed versions.
func TestStoreRetention_PostPurgeDeletionKeepsALaterWrite(t *testing.T) {
	ctx := context.Background()
	gone := time.Now().UTC().Add(-time.Hour)
	var got []string
	for _, layerGone := range []bool{true, false} {
		mem := store.NewMemory()
		if err := mem.CreateTenant(ctx, store.Tenant{ID: "t"}); err != nil {
			t.Fatal(err)
		}
		vec := vectortest.NewManaged(8)
		if err := mem.PutLayerConfig(ctx, store.LayerConfig{TenantID: "t", ID: "L", SourceType: "local", LocalPath: "/x"}); err != nil {
			t.Fatal(err)
		}
		row := store.ManifestRecord{TenantID: "t", ArtifactID: "L/a", Version: "1.0.0", ContentHash: "sha256:a", Type: "agent", Description: "d", Layer: "L"}
		if !layerGone {
			row.DeletedAt = &gone
		}
		if err := mem.PutManifest(ctx, row); err != nil {
			t.Fatal(err)
		}
		if layerGone {
			if err := mem.DeleteLayerConfig(ctx, "t", "L"); err != nil {
				t.Fatal(err)
			}
		}
		st := writeAfterPurge{Store: mem, after: func() error {
			if layerGone {
				if err := mem.PutLayerConfig(ctx, store.LayerConfig{TenantID: "t", ID: "L", SourceType: "local", LocalPath: "/y"}); err != nil {
					return err
				}
			}
			again := row
			again.DeletedAt, again.ContentHash = nil, "sha256:b"
			if err := mem.PutManifest(ctx, again); err != nil {
				return err
			}
			return vec.Put(ctx, "t", "L", "L/a", "1.0.0", make([]float32, 8))
		}}
		now := time.Now().UTC().Add(time.Hour)
		storeRetention{st: st, vec: vec, layerWindow: time.Minute, now: func() time.Time { return now }}.runOnce(ctx)
		_, _, err := vec.StoredVector(ctx, "t", "L", "L/a", "1.0.0")
		got = append(got, fmt.Sprintf("layer purge=%v vector kept=%v", layerGone, err == nil))
	}
	if want := "[layer purge=true vector kept=true layer purge=false vector kept=true]"; fmt.Sprint(got) != want {
		t.Errorf("%v, want %s", got, want)
	}
}
