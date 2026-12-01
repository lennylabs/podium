package store

import (
	"context"
	"errors"
	"time"
)

// purgeExpiredForTest runs the store side of the §8.4 retention sweep, as
// storetest.PurgeExpired does, for the tests of package store, which cannot
// import storetest.
func purgeExpiredForTest(ctx context.Context, s Store, before time.Time) (int, error) {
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
		rows, err := SelectExpiredRemovals(ctx, s, t.ID, before)
		if err == nil {
			_, err = s.PurgeExpiredArtifactRemovals(ctx, t.ID, rows)
		}
		if err != nil {
			errs = append(errs, err)
		}
	}
	return n, errors.Join(errs...)
}
