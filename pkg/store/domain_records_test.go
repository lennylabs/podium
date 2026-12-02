package store

import (
	"context"
	"fmt"
	"testing"
	"time"
)

// Spec: §8.4 — ListDomainsIncludingDeleted returns the tenant's DOMAIN.md
// records, live and tombstoned, with their tombstones, including those of an
// unregistered layer, which ListDomains leaves out.
func TestListDomainsIncludingDeleted(t *testing.T) {
	tenant := fmt.Sprintf("doms-%d", time.Now().UnixNano())
	for name, s := range purgeStores(t, tenant) {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			for _, l := range []string{"live", "gone"} {
				if err := s.PutLayerConfig(ctx, LayerConfig{TenantID: tenant, ID: l, SourceType: "local", LocalPath: "/x/" + l}); err != nil {
					t.Fatal(err)
				}
				for _, p := range []string{l + "/a", l + "/b"} {
					if err := s.PutDomain(ctx, DomainRecord{TenantID: tenant, Layer: l, Path: p, Raw: []byte("x")}, ""); err != nil {
						t.Fatal(err)
					}
				}
			}
			removedAt := time.Now().UTC().Add(-time.Minute).Truncate(time.Microsecond)
			if err := s.SoftDeleteDomains(ctx, tenant, "live", []string{"live/b"}, removedAt, ""); err != nil {
				t.Fatal(err)
			}
			if err := s.DeleteLayerConfig(ctx, tenant, "gone"); err != nil {
				t.Fatal(err)
			}
			all, err := s.ListDomainsIncludingDeleted(ctx, tenant)
			if err != nil {
				t.Fatal(err)
			}
			state := map[string]string{}
			for _, d := range all {
				switch {
				case d.DeletedAt == nil:
					state[d.Path] = "live"
				case d.DeletedAt.Equal(removedAt):
					state[d.Path] = "removed"
				default:
					state[d.Path] = "unregistered"
				}
			}
			want := map[string]string{"live/a": "live", "live/b": "removed", "gone/a": "unregistered", "gone/b": "unregistered"}
			if fmt.Sprint(state) != fmt.Sprint(want) {
				t.Errorf("records = %v, want %v", state, want)
			}
			if served, _ := s.ListDomains(ctx, tenant); len(served) != 1 {
				t.Errorf("ListDomains = %+v, want live/a only", served)
			}
		})
	}
}
