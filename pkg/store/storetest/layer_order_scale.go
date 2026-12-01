package storetest

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/lennylabs/podium/pkg/store"
)

// layerOrderScaleRunsOnce covers the one-time order rescale: across two
// tenants it multiplies every stored order, live and soft-deleted, by
// LayerOrderStep and records the migration; a second pass changes nothing;
// and of passes that overlap on a fresh store exactly one runs, so no order
// is multiplied twice.
//
// Spec: §7.3.1 (Declared layers)
func layerOrderScaleRunsOnce(t *testing.T, s store.Store) {
	t.Helper()
	ctx := context.Background()
	seed := func(tenants ...string) {
		for _, tn := range tenants {
			mustCreateTenant(t, s, tn)
			for i, id := range []string{"a", "b", "c"} {
				must(t, s.PutLayerConfig(ctx, store.LayerConfig{TenantID: tn, ID: id, SourceType: "local", LocalPath: "/" + id, Order: i + 1}))
			}
			must(t, s.DeleteLayerConfig(ctx, tn, "c"))
		}
	}
	orders := func(tenants ...string) string {
		var parts []string
		for _, tn := range tenants {
			live, err := s.ListLayerConfigs(ctx, tn)
			must(t, err)
			deleted, err := s.ListDeletedLayerConfigs(ctx, tn)
			must(t, err)
			for _, l := range append(live, deleted...) {
				parts = append(parts, fmt.Sprintf("%s/%s@%d", tn, l.ID, l.Order))
			}
		}
		return strings.Join(parts, " ")
	}
	seed("t1", "t2")
	var got []string
	n, ran, err := s.ScaleLayerOrders(ctx)
	must(t, err)
	got = append(got, fmt.Sprintf("first n=%d ran=%v %s", n, ran, orders("t1", "t2")))
	n, ran, err = s.ScaleLayerOrders(ctx)
	must(t, err)
	applied, err := s.DataMigrationApplied(ctx, store.DataMigrationLayerOrderScale)
	must(t, err)
	got = append(got, fmt.Sprintf("second n=%d ran=%v applied=%v %s", n, ran, applied, orders("t1", "t2")))

	// Overlapping passes on a store whose record is cleared again.
	must(t, s.SetDataMigrationApplied(ctx, store.DataMigrationLayerOrderScale, false))
	var wg sync.WaitGroup
	var mu sync.Mutex
	runs, failures := 0, []string{}
	for range 6 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, ran, err := s.ScaleLayerOrders(ctx)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				failures = append(failures, err.Error())
			}
			if ran {
				runs++
			}
		}()
	}
	wg.Wait()
	got = append(got, fmt.Sprintf("overlapping runs=%d failures=%v %s", runs, failures, orders("t1")))
	want := strings.Join([]string{
		"first n=6 ran=true t1/a@10 t1/b@20 t1/c@30 t2/a@10 t2/b@20 t2/c@30",
		"second n=0 ran=false applied=true t1/a@10 t1/b@20 t1/c@30 t2/a@10 t2/b@20 t2/c@30",
		"overlapping runs=1 failures=[] t1/a@100 t1/b@200 t1/c@300",
	}, "\n")
	if s := strings.Join(got, "\n"); s != want {
		t.Errorf("layer order rescale:\n%s\nwant:\n%s", s, want)
	}
}
