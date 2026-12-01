package serverboot

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"testing"

	"github.com/lennylabs/podium/pkg/store"
)

// TestScaleLayerOrders_KeepsStoredPrecedence starts over a store an earlier
// release wrote: declared layers at orders 1 and 2, an admin-registered layer
// at 12, ten above the highest order, and a soft-deleted layer at 5. The
// start's one-time pass and the declared seed together leave the registered
// layer above both declared layers, keep the soft-deleted layer soft-deleted
// on the new scale, and a second start changes nothing.
//
// Spec: §7.3.1 (Declared layers)
func TestScaleLayerOrders_KeepsStoredPrecedence(t *testing.T) {
	ctx := context.Background()
	st := newMemoryStoreWithTenant(t)
	cfg := &Config{declaredLayers: []yamlLayerEntry{
		{ID: "first", Source: yamlLayerSource{Local: &yamlLocalSource{Path: declaredLocalTree(t, "a")}}},
		{ID: "second", Source: yamlLayerSource{Local: &yamlLocalSource{Path: declaredLocalTree(t, "b")}}},
	}}
	for _, l := range []store.LayerConfig{
		{TenantID: "default", ID: "first", SourceType: "local", LocalPath: "/a", Order: 1},
		{TenantID: "default", ID: "second", SourceType: "local", LocalPath: "/b", Order: 2},
		{TenantID: "default", ID: "registered", SourceType: "local", LocalPath: "/r", Order: 12},
		{TenantID: "default", ID: "old", SourceType: "local", LocalPath: "/o", Order: 5},
	} {
		if err := st.PutLayerConfig(ctx, l); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.DeleteLayerConfig(ctx, "default", "old"); err != nil {
		t.Fatal(err)
	}
	var logs []string
	start := func() {
		if err := scaleLayerOrders(ctx, st, func(f string, a ...any) { logs = append(logs, fmt.Sprintf(f, a...)) }); err != nil {
			t.Fatal(err)
		}
		if _, err := bootstrapDeclaredLayers(st, "default", cfg, nil, nil, false, collocatedVectorIngest{}); err != nil {
			t.Fatal(err)
		}
	}
	view := func() string {
		live, err := st.ListLayerConfigs(ctx, "default")
		if err != nil {
			t.Fatal(err)
		}
		sort.Slice(live, func(i, j int) bool { return live[i].Order < live[j].Order })
		var parts []string
		for _, l := range live {
			parts = append(parts, fmt.Sprintf("%s@%d", l.ID, l.Order))
		}
		deleted, err := st.ListDeletedLayerConfigs(ctx, "default")
		if err != nil {
			t.Fatal(err)
		}
		for _, l := range deleted {
			parts = append(parts, fmt.Sprintf("deleted:%s@%d", l.ID, l.Order))
		}
		return strings.Join(parts, " ")
	}
	start()
	first := view()
	start()
	got := fmt.Sprintf("%s | again %s | logs=%d", first, view(), len(logs))
	want := "first@10 second@20 registered@120 deleted:old@50 | again first@10 second@20 registered@120 deleted:old@50 | logs=1"
	if got != want {
		t.Errorf("starts over an earlier release's orders:\n got %s\nwant %s", got, want)
	}
}

// scaleFault fails the store's rescale.
type scaleFault struct{ store.Store }

func (scaleFault) ScaleLayerOrders(context.Context) (int, bool, error) {
	return 0, false, errors.New("transient store failure")
}

// TestScaleLayerOrders_StoreFailureFailsTheStart pins that a rescale the
// store fails, which changed no order, fails the start and logs nothing, so
// the next start runs the pass.
//
// Spec: §7.3.1 (Declared layers)
func TestScaleLayerOrders_StoreFailureFailsTheStart(t *testing.T) {
	logs := 0
	err := scaleLayerOrders(context.Background(), scaleFault{Store: newMemoryStoreWithTenant(t)}, func(string, ...any) { logs++ })
	if err == nil || !strings.Contains(err.Error(), "layer order scale: transient store failure") || logs != 0 {
		t.Errorf("failed rescale: err=%v logs=%d", err, logs)
	}
}
