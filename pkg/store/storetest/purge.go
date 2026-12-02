package storetest

import (
	"context"
	"errors"
	"time"

	"github.com/lennylabs/podium/pkg/store"
)

// PurgeExpired runs the store side of the §8.4 retention sweep, as the
// registry does with no vector backend: it purges each layer of every tenant
// soft-deleted before before, then the rows tombstoned before before whose
// layer is still registered. It returns the number of layers purged, and the
// errors joined.
func PurgeExpired(ctx context.Context, s store.Store, before time.Time) (int, error) {
	tenants, err := s.ListTenants(ctx)
	if err != nil {
		return 0, err
	}
	n := 0
	var errs []error
	for _, t := range tenants {
		deleted, err := s.ListDeletedLayerConfigs(ctx, t.ID)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		for _, cfg := range deleted {
			ok, err := s.PurgeExpiredLayer(ctx, t.ID, cfg.ID, before)
			if err != nil {
				errs = append(errs, err)
				continue
			}
			if ok {
				n++
			}
		}
	}
	for _, t := range tenants {
		rows, err := store.SelectExpiredRemovals(ctx, s, t.ID, before)
		if err == nil {
			_, err = s.PurgeExpiredArtifactRemovals(ctx, t.ID, rows)
		}
		if err != nil {
			errs = append(errs, err)
		}
	}
	return n, errors.Join(errs...)
}
