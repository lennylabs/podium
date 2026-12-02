package serverboot

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/store"
	"github.com/lennylabs/podium/pkg/vector"
)

// failingBackfill is the in-memory backend whose SetLayers or DeleteRows fails.
type failingBackfill struct {
	*vector.Memory
	setErr, delErr error
}

func (f failingBackfill) SetLayers(ctx context.Context, tenant string, rows []vector.LayerAssignment) error {
	if f.setErr != nil {
		return f.setErr
	}
	return f.Memory.SetLayers(ctx, tenant, rows)
}

func (f failingBackfill) DeleteRows(ctx context.Context, tenant string, rows []vector.RowKey) error {
	if f.delErr != nil {
		return f.delErr
	}
	return f.Memory.DeleteRows(ctx, tenant, rows)
}

// layerlessRows lists the tenant's rows without a layer, failing the test on
// an error.
func layerlessRows(t *testing.T, bf vector.LayerBackfiller, tenant string) []vector.RowKey {
	t.Helper()
	rows, err := bf.RowsWithoutLayer(context.Background(), tenant)
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

type deletedListFails struct{ store.Store }

func (deletedListFails) ListDeletedLayerConfigs(context.Context, string) ([]store.LayerConfig, error) {
	return nil, errors.New("db down")
}

// Spec: §4.7 — the backfill reports a backend write that fails and a store
// that cannot list unregistered layers; a backend with neither repair
// capability is left alone; and a domain re-embed that cannot run is logged.
func TestRepairLegacyVectors_FailurePaths(t *testing.T) {
	ctx := context.Background()
	for name, vec := range map[string]failingBackfill{
		"set layer": {Memory: vector.NewMemory(8), setErr: errors.New("write failed")},
		"delete":    {Memory: vector.NewMemory(8), delErr: errors.New("write failed")},
	} {
		st := store.NewMemory()
		legacyFixture(t, st, vec)
		if _, err := backfillVectorLayers(ctx, st, vec, "t", layerlessRows(t, vec, "t"), nil); err == nil || !strings.Contains(err.Error(), "write failed") {
			t.Errorf("%s: backfill = %v, want the write error", name, err)
		}
	}
	mem := vector.NewMemory(8)
	v := make([]float32, 8)
	v[0] = 1
	if err := mem.Put(ctx, "t", "", "a", "1.0.0", v); err != nil {
		t.Fatal(err)
	}
	if _, err := backfillVectorLayers(ctx, deletedListFails{store.NewMemory()}, mem, "t", layerlessRows(t, mem, "t"), nil); err == nil {
		t.Errorf("backfill with a failing unregistered-layer listing returned no error")
	}
	// A backend with neither capability: nothing to do, nothing changes.
	repairLegacyVectors(ctx, legacyRepair{st: store.NewMemory(), vec: plainProvider{mem}, reg: core.New(store.NewMemory(), "t", nil)})
	if rows, _ := mem.RowsWithoutLayer(ctx, "t"); len(rows) != 1 {
		t.Errorf("rows changed through a backend with no repair capability: %v", rows)
	}
	reembedDomainsAfterRepair(ctx, core.New(store.NewMemory(), "t", nil), "t")
}

// Spec: §4.7 — on a backend that records no model per row, the artifact write
// goes through Put and records the layer.
func TestCollocatedVectorPut_PlainBackend(t *testing.T) {
	ctx := context.Background()
	mem := vector.NewMemory(8)
	civ := buildCollocatedVectorIngest(plainProvider{mem}, topicEmbedder{}, false)
	v := make([]float32, 8)
	v[0] = 1
	if err := civ.VectorPut(ctx, "t", "pub", "a", "1.0.0", v); err != nil {
		t.Fatalf("VectorPut: %v", err)
	}
	got, err := mem.Query(ctx, "t", v, 1, vector.Layers("pub"))
	if err != nil || len(got) != 1 || got[0].ArtifactID != "a" {
		t.Fatalf("rows of layer pub = %+v, %v; want a", got, err)
	}
}
