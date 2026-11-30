package serverboot

import (
	"context"
	"errors"
	"fmt"
	"log"
	"unicode"

	"github.com/lennylabs/podium/pkg/scim"
	"github.com/lennylabs/podium/pkg/store"
)

// dataMigrationSCIMNameFold prefixes the data-migration marker that records
// the Unicode version the stored SCIM userName keys were computed under.
const dataMigrationSCIMNameFold = "scim-name-fold-unicode:"

// refoldSCIMUserNames recomputes every tenant's folded userName keys when
// the store does not record that they were computed under the running
// binary's Unicode version (unicode.Version), and then records it. Keys that
// would give two users of one tenant one key refuse the start with
// config.scim_name_fold_collision, naming the tenant and the users, and
// change nothing. soleTenant is the single-tenant registry's tenant, which
// is refolded even when the tenant list does not name it.
//
// Spec: §6.3.1
func refoldSCIMUserNames(ctx context.Context, st store.Store, soleTenant string) error {
	marker := dataMigrationSCIMNameFold + unicode.Version
	done, err := st.DataMigrationApplied(ctx, marker)
	if err != nil || done {
		return err
	}
	tenants, err := refoldTenants(ctx, st, soleTenant)
	if err != nil {
		return err
	}
	changed := 0
	for _, tenant := range tenants {
		n, err := scim.RefoldUserNames(ctx, st, tenant)
		var coll *scim.FoldCollisionError
		if errors.As(err, &coll) {
			return fmt.Errorf("config.scim_name_fold_collision: under Unicode %s, %v; no key was changed. Delete or rename one of these users with the earlier podium release, or through the identity provider, and start again", unicode.Version, coll)
		}
		if err != nil {
			return fmt.Errorf("recompute the SCIM userName keys of tenant %s: %w", tenant, err)
		}
		changed += n
	}
	if err := st.SetDataMigrationApplied(ctx, marker, true); err != nil {
		return err
	}
	if changed > 0 {
		log.Printf("SCIM directory: recomputed %d folded userName keys under Unicode %s", changed, unicode.Version)
	}
	return nil
}

// refoldTenants lists every tenant whose directory the refold covers.
func refoldTenants(ctx context.Context, st store.Store, soleTenant string) ([]string, error) {
	tenants, err := st.ListTenants(ctx)
	if err != nil {
		return nil, fmt.Errorf("list tenants: %w", err)
	}
	out := make([]string, 0, len(tenants)+1)
	seen := map[string]bool{}
	for _, t := range tenants {
		out, seen[t.ID] = append(out, t.ID), true
	}
	if soleTenant != "" && !seen[soleTenant] {
		out = append(out, soleTenant)
	}
	return out, nil
}
