package serverboot

import (
	"context"
	"testing"
	"time"

	"github.com/lennylabs/podium/pkg/store"
	"github.com/lennylabs/podium/pkg/vector/vectortest"
)

// drainDuringPurge runs during a purge transaction what a re-key drain pass
// can do between the sweep's vector deletion and the purge: it writes a
// purged row's vector under the row's new ID. With fail set, the backend's
// deletes fail from then on. It runs during the first purge only.
type drainDuringPurge struct {
	store.Store
	vec   *vectortest.Managed
	write func() error
	fail  bool
	done  *bool
}

func (d drainDuringPurge) during() error {
	if *d.done {
		return nil
	}
	*d.done = true
	if err := d.write(); err != nil {
		return err
	}
	if d.fail {
		d.vec.Fail["delete"] = errRetentionFault
	}
	return nil
}

func (d drainDuringPurge) PurgeExpiredLayer(ctx context.Context, tenant, layerID string, before time.Time) (bool, error) {
	if err := d.during(); err != nil {
		return false, err
	}
	return d.Store.PurgeExpiredLayer(ctx, tenant, layerID, before)
}

func (d drainDuringPurge) PurgeExpiredArtifactRemovals(ctx context.Context, tenant string, due store.RemovedRows) (int, error) {
	if err := d.during(); err != nil {
		return 0, err
	}
	return d.Store.PurgeExpiredArtifactRemovals(ctx, tenant, due)
}

// Spec: §8.4, §13.4 (Key migrations) — on a managed backend whose IDs the
// per-layer keys changed, a vector that the re-key drain writes under a
// purged row's new ID after the sweep deleted the row's vectors and before
// the purge removed the row is deleted once the purge commits, for the purge
// of an unregistered layer and for the purge of removed versions; a version
// an ingest stored again during the sweep keeps its vector while another
// version of the same purge is purged, and a delete that
// fails after the purge is logged and leaves the purge done.
func TestStoreRetention_VectorDrainedDuringThePurgeIsDeleted(t *testing.T) {
	ctx := context.Background()
	gone := time.Now().UTC().Add(-time.Hour)
	for _, tc := range []struct {
		name                              string
		layerGone, storedAgain, failAfter bool
		wantVector, wantRowPurged         bool
	}{
		{"unregistered layer", true, false, false, false, true},
		{"removed version", false, false, false, false, true},
		{"removed version stored again", false, true, false, true, false},
		{"delete fails after the purge", false, false, true, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mem := store.NewMemory()
			if err := mem.CreateTenant(ctx, store.Tenant{ID: "t"}); err != nil {
				t.Fatal(err)
			}
			vec := vectortest.NewManaged(8)
			if err := mem.PutLayerConfig(ctx, store.LayerConfig{TenantID: "t", ID: "L", SourceType: "local", LocalPath: "/x"}); err != nil {
				t.Fatal(err)
			}
			row := store.ManifestRecord{TenantID: "t", ArtifactID: "L/a", Version: "1.0.0",
				ContentHash: "sha256:a", Type: "agent", Description: "d", Layer: "L"}
			if !tc.layerGone {
				row.DeletedAt = &gone
			}
			other := row
			other.ArtifactID, other.DeletedAt = "L/b", &gone
			for _, m := range []store.ManifestRecord{row, other} {
				if err := mem.PutManifest(ctx, m); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := mem.MigrateKeys(ctx, true, store.VectorKeyTarget{}); err != nil {
				t.Fatal(err)
			}
			if tc.layerGone {
				if err := mem.DeleteLayerConfig(ctx, "t", "L"); err != nil {
					t.Fatal(err)
				}
			}
			st := drainDuringPurge{Store: mem, vec: vec, fail: tc.failAfter, done: new(bool), write: func() error {
				if tc.storedAgain {
					live := row
					live.DeletedAt = nil
					if err := mem.PutManifest(ctx, live); err != nil {
						return err
					}
				}
				return vec.Put(ctx, "t", "L", "L/a", "1.0.0", make([]float32, 8))
			}}
			now := time.Now().UTC().Add(time.Hour)
			storeRetention{st: st, vec: vec, layerWindow: time.Minute, now: func() time.Time { return now }}.runOnce(ctx)
			_, _, err := vec.StoredVector(ctx, "t", "L", "L/a", "1.0.0")
			_, rowErr := mem.GetManifest(ctx, "t", "L", "L/a", "1.0.0")
			if (err == nil) != tc.wantVector || (rowErr != nil) != tc.wantRowPurged {
				t.Errorf("vector present %v, row purged %v; want %v, %v", err == nil, rowErr != nil, tc.wantVector, tc.wantRowPurged)
			}
		})
	}
}
