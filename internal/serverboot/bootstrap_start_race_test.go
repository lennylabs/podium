package serverboot

import (
	"context"
	"fmt"
	"testing"

	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/store"
)

// unregisterAfterRead unregisters the layer once, right after the start's
// first read of it returns: the point at which an unregister from another
// replica lands between the start's read and its write.
type unregisterAfterRead struct {
	store.Store
	hook func()
}

func (s *unregisterAfterRead) GetLayerConfig(ctx context.Context, tenantID, id string) (store.LayerConfig, error) {
	cfg, err := s.Store.GetLayerConfig(ctx, tenantID, id)
	if h := s.hook; h != nil {
		s.hook = nil
		h()
	}
	return cfg, err
}

// TestStartVisibility_UnregisterBetweenReadAndWrite pins a --layer-path start
// that reads its layer live and meets it unregistered at its write: the start
// reads the row again and registers the layer again, with the visibility the
// row held, rather than failing.
//
// Spec: §7.3.1 (Writes on an unregistered layer), §4.7.11 (Visibility of a path-bootstrapped layer: Start write)
func TestStartVisibility_UnregisterBetweenReadAndWrite(t *testing.T) {
	ctx := context.Background()
	inner := newMemoryStoreWithTenant(t)
	if err := inner.PutLayerConfig(ctx, store.LayerConfig{TenantID: "default", ID: "team", SourceType: "local", Public: true}); err != nil {
		t.Fatal(err)
	}
	st := &unregisterAfterRead{Store: inner, hook: func() {
		if err := inner.DeleteLayerConfig(ctx, "default", "team"); err != nil {
			t.Errorf("DeleteLayerConfig: %v", err)
		}
	}}
	_, created, err := startVisibility(ctx, st, store.LayerConfig{TenantID: "default", ID: "team", SourceType: "local", LocalPath: "/x"},
		layer.TrustModeNone, directoryVisibility{vis: layer.Visibility{Public: true}}, layer.Visibility{Public: true}, nil)
	row, gerr := inner.GetLayerConfig(ctx, "default", "team")
	got := fmt.Sprintf("err=%v created=%v live=%v local_path=%s public=%v", err, created, gerr == nil, row.LocalPath, row.Public)
	if want := "err=<nil> created=false live=true local_path=/x public=true"; got != want {
		t.Errorf("start racing an unregister:\n got %s\nwant %s", got, want)
	}
}
