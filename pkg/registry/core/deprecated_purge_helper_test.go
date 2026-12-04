package core_test

import (
	"context"
	"time"

	"github.com/lennylabs/podium/pkg/store"
)

// purgeDeprecated runs the store side of the §8.4 deprecated-version purge in
// every tenant, without the vector deletion the sweep runs first, and returns
// the number of versions it purged.
func purgeDeprecated(ctx context.Context, st store.Store, before time.Time) (int, error) {
	tenants, err := st.ListTenants(ctx)
	if err != nil {
		return 0, err
	}
	total := 0
	for _, t := range tenants {
		due, err := store.SelectExpiredDeprecated(ctx, st, t.ID, before)
		if err != nil {
			return total, err
		}
		n, err := st.PurgeDeprecatedVersions(ctx, t.ID, due, before)
		if err != nil {
			return total, err
		}
		total += n
	}
	return total, nil
}
