package serverboot

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/lennylabs/podium/pkg/store"
	"github.com/lennylabs/podium/pkg/vector/vectortest"
)

func (f retentionFaults) ListTenants(ctx context.Context) ([]store.Tenant, error) {
	if f.fail == "tenants" {
		return nil, errRetentionFault
	}
	return f.Store.ListTenants(ctx)
}

func (f retentionFaults) ListManifestsIncludingDeleted(ctx context.Context, tenant string) ([]store.ManifestRecord, error) {
	if f.fail == "manifests" {
		return nil, errRetentionFault
	}
	return f.Store.ListManifestsIncludingDeleted(ctx, tenant)
}

// markFails is a re-key work list whose mark fails.
type markFails struct{ *store.Memory }

func (markFails) MarkVectorRekey(context.Context, string, string, string, string) error {
	return errRetentionFault
}

// Spec: §8.4, §13.4 (Key migrations) — the purge of deprecated versions keeps
// every version when it cannot list the tenants or a tenant's versions, or
// when a shutdown cancelled the sweep; a re-read after the purge that fails
// is reported; and an outbox write whose mark of the re-key entry fails
// writes nothing and stays queued for its retry.
func TestStoreRetention_DeprecatedPurgeAndMarkFailures(t *testing.T) {
	ctx := context.Background()
	newStore := func() *store.Memory {
		st := store.NewMemory()
		if err := st.CreateTenant(ctx, store.Tenant{ID: "t"}); err != nil {
			t.Fatal(err)
		}
		if err := st.PutManifest(ctx, deprecatedRow("L", "a")); err != nil {
			t.Fatal(err)
		}
		return st
	}
	var got []string
	for _, tc := range []struct {
		name, fail string
		cancel     bool
	}{{"tenants", "tenants", false}, {"versions", "manifests", false}, {"cancelled", "", true}} {
		st := newStore()
		sweepCtx, cancel := context.WithCancel(ctx)
		if tc.cancel {
			cancel()
		}
		storeRetention{st: retentionFaults{Store: st, fail: tc.fail}, deprecatedWindow: 90 * 24 * time.Hour}.purgeExpiredDeprecated(sweepCtx, time.Now().Add(-90*24*time.Hour))
		cancel()
		rows, _ := st.ListManifestsIncludingDeleted(ctx, "t")
		got = append(got, fmt.Sprintf("%s kept=%d", tc.name, len(rows)))
	}
	reread := storeRetention{st: retentionFaults{Store: newStore(), fail: "manifests"}, vec: vectortest.NewManaged(8)}.
		deletePurgedVersions(ctx, "t", store.RemovedRows{Versions: []store.ManifestRecord{deprecatedRow("L", "a")}})
	got = append(got, fmt.Sprintf("re-read failed=%v", reread != nil))

	vec := vectortest.NewManaged(8)
	st := rekeyStore(t, vec, [2]string{"team", "team/a"})
	if err := st.EnqueueVectorPending(ctx, store.VectorPending{TenantID: "t", Layer: "team", ArtifactID: "team/a", Version: "1.0.0", Text: "a"}); err != nil {
		t.Fatal(err)
	}
	w := &vectorDrainWorker{outbox: st, vec: vec, embedder: fakeEmbedder{dim: 8}, interval: time.Second, batch: 50, layers: st, rekey: markFails{st}}
	w.runOnce(ctx, time.Now().UTC().Add(time.Minute))
	_, _, err := vec.StoredVector(ctx, "t", "team", "team/a", "1.0.0")
	left, _ := st.ListVectorPending(ctx, 10, time.Now().Add(time.Hour))
	got = append(got, fmt.Sprintf("mark failed: written=%v queued=%d", err == nil, len(left)))
	want := "[tenants kept=1 versions kept=1 cancelled kept=1 re-read failed=true mark failed: written=false queued=1]"
	if fmt.Sprint(got) != want {
		t.Errorf("failures:\n%v\nwant:\n%s", got, want)
	}
}
