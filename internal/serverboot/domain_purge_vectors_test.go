package serverboot

import (
	"context"
	"testing"
	"time"

	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/store"
	"github.com/lennylabs/podium/pkg/vector"
)

// putDomainWithVector stores the DOMAIN.md record of path in layerID and its
// domain embedding.
func putDomainWithVector(t *testing.T, st store.Store, vec *vector.Memory, layerID, path string) {
	t.Helper()
	ctx := context.Background()
	if err := st.PutDomain(ctx, store.DomainRecord{TenantID: "t", Layer: layerID, Path: path,
		Raw: []byte("---\ndescription: d\n---\n")}, ""); err != nil {
		t.Fatal(err)
	}
	v := make([]float32, 8)
	v[0] = 1
	if err := vec.Put(ctx, "t", layerID, path, core.DomainVectorVersion(layerID), v); err != nil {
		t.Fatal(err)
	}
}

// Spec: §8.4, §4.7 — on every path that soft-deletes a DOMAIN.md record, the
// record's domain embedding goes with the record's purge: removal from the
// source, an unregister, a registration over the layer's ID, and the
// unserved-row pass. A live layer's record and its embedding stay. Before
// the fix the removals purge deleted the records and left their embeddings.
func TestStoreRetention_PurgeDeletesDomainEmbeddingsOnEveryPath(t *testing.T) {
	for name, st := range reregStores(t) {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			vec := vector.NewMemory(8)
			for _, l := range []string{"src", "gone", "rereg", "keep"} {
				if err := st.PutLayerConfig(ctx, store.LayerConfig{TenantID: "t", ID: l, SourceType: "local", LocalPath: "/x/" + l}); err != nil {
					t.Fatal(err)
				}
			}
			putDomainWithVector(t, st, vec, "src", "hr")
			putDomainWithVector(t, st, vec, "gone", "fin")
			putDomainWithVector(t, st, vec, "rereg", "ops")
			putDomainWithVector(t, st, vec, "keep", "eng")
			// A replica of an earlier release left a record of a layer the
			// store never held; the pass soft-deletes it.
			putDomainWithVector(t, st, vec, "stray", "misc")

			// Removal from the source.
			if err := st.SoftDeleteDomains(ctx, "t", "src", []string{"hr"}, time.Now().UTC(), ""); err != nil {
				t.Fatal(err)
			}
			// Unregister.
			if err := st.DeleteLayerConfig(ctx, "t", "gone"); err != nil {
				t.Fatal(err)
			}
			// Registration over the layer's ID.
			if err := st.DeleteLayerConfig(ctx, "t", "rereg"); err != nil {
				t.Fatal(err)
			}
			if err := st.PutLayerConfig(ctx, store.LayerConfig{TenantID: "t", ID: "rereg", SourceType: "local", LocalPath: "/y"}); err != nil {
				t.Fatal(err)
			}
			time.Sleep(2 * time.Millisecond)
			// The sweep's pass soft-deletes the stray record; the record ends
			// its window at the next sweep.
			r := storeRetention{st: st, vec: vec, layerWindow: time.Nanosecond}
			r.runOnce(ctx)
			time.Sleep(2 * time.Millisecond)
			r.runOnce(ctx)

			got := layersOfRows(t, vec)
			for _, k := range []string{"hr@" + core.DomainVectorVersion("src"), "fin@" + core.DomainVectorVersion("gone"),
				"ops@" + core.DomainVectorVersion("rereg"), "misc@" + core.DomainVectorVersion("stray")} {
				if _, ok := got[k]; ok {
					t.Errorf("domain embedding %s survived the purge of its record", k)
				}
			}
			if got["eng@"+core.DomainVectorVersion("keep")] != "keep" {
				t.Errorf("the live record's embedding was deleted: %v", got)
			}
			records, _ := st.ListDomainsIncludingDeleted(ctx, "t")
			if len(records) != 1 || records[0].Path != "eng" {
				t.Errorf("records after the purge = %+v, want keep's eng only", records)
			}
		})
	}
}

// Spec: §8.4 — a domain embedding the vector store cannot delete defers the
// tenant's purge of removed rows, with its record kept for the next sweep.
func TestStoreRetention_DomainEmbeddingDeleteFailureDefers(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemory()
	if err := st.CreateTenant(ctx, store.Tenant{ID: "t"}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutLayerConfig(ctx, store.LayerConfig{TenantID: "t", ID: "src", SourceType: "local", LocalPath: "/x"}); err != nil {
		t.Fatal(err)
	}
	mem := vector.NewMemory(8)
	putDomainWithVector(t, st, mem, "src", "hr")
	if err := st.SoftDeleteDomains(ctx, "t", "src", []string{"hr"}, time.Now().UTC(), ""); err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * time.Millisecond)
	deferred := 0
	storeRetention{st: st, vec: deleteFails{mem}, onDeferred: func() { deferred++ }, layerWindow: time.Nanosecond}.runOnce(ctx)
	if records, _ := st.ListDomainsIncludingDeleted(ctx, "t"); len(records) != 1 || deferred != 1 {
		t.Errorf("records = %+v, deferrals = %d; want the record kept and one deferral", records, deferred)
	}
	storeRetention{st: st, vecOpenFailed: true, onDeferred: func() { deferred++ }, layerWindow: time.Nanosecond}.runOnce(ctx)
	if deferred != 2 {
		t.Errorf("deferrals with the backend not open = %d, want 2", deferred)
	}
}
