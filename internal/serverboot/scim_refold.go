package serverboot

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"strings"
	"unicode"

	"github.com/lennylabs/podium/pkg/scim"
	"github.com/lennylabs/podium/pkg/store"
)

// dataMigrationSCIMNameFold prefixes the data-migration marker that records
// the Unicode version the stored SCIM userName keys were computed under.
const dataMigrationSCIMNameFold = "scim-name-fold-unicode:"

// refoldSCIMUserNames recomputes the folded userName keys of each tenant when
// the store does not record that they were computed under the running
// binary's Unicode version (unicode.Version), and then records it. A tenant
// whose recomputed keys collide is held: its keys stay, the hold is recorded
// (scim.FoldHoldMarker) so the receiver refuses the tenant's writes, and the
// start logs config.scim_name_fold_collision with each user and continues.
// A tenant that no longer collides has its hold released. soleTenant is the
// single-tenant registry's tenant, refolded even when the tenant list does
// not name it. Only a store failure refuses the start.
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
	var rekeyed, held []string
	changed := 0
	for _, tenant := range tenants {
		n, wasHeld, err := refoldTenant(ctx, st, tenant)
		if err != nil {
			return err
		}
		switch {
		case wasHeld:
			held = append(held, tenant)
		case n > 0:
			rekeyed, changed = append(rekeyed, tenant), changed+n
		}
	}
	if err := st.SetDataMigrationApplied(ctx, marker, true); err != nil {
		return err
	}
	if len(rekeyed)+len(held) > 0 {
		log.Printf("SCIM directory: folded userName keys under Unicode %s: rekeyed tenants: %s (%d keys); held tenants: %s",
			unicode.Version, listOrNone(rekeyed), changed, listOrNone(held))
	}
	return nil
}

// refoldTenant recomputes one tenant's keys. A collision records and logs
// the tenant's hold and reports it; a refold without one releases any hold.
func refoldTenant(ctx context.Context, st store.Store, tenant string) (int, bool, error) {
	n, err := scim.RefoldUserNames(ctx, st, tenant)
	var coll *scim.FoldCollisionError
	if errors.As(err, &coll) {
		if err := st.SetDataMigrationApplied(ctx, scim.FoldHoldMarker(tenant), true); err != nil {
			return 0, false, err
		}
		log.Printf("ERROR: config.scim_name_fold_collision: under Unicode %s, %v. This tenant's keys were left as stored, and its SCIM writes answer HTTP 503 until one of these users is deleted with `podium admin scim users --org <org> --delete <id>`; reads and group checks keep working", unicode.Version, coll)
		return 0, true, nil
	}
	if err != nil {
		return 0, false, fmt.Errorf("recompute the SCIM userName keys of tenant %s: %w", tenant, err)
	}
	if err := st.SetDataMigrationApplied(ctx, scim.FoldHoldMarker(tenant), false); err != nil {
		return 0, false, err
	}
	return n, false, nil
}

func listOrNone(tenants []string) string {
	if len(tenants) == 0 {
		return "none"
	}
	return strings.Join(tenants, ", ")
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

// SCIMUsersUsage is the usage text of `podium admin scim users`.
const SCIMUsersUsage = `usage: podium admin scim users --org <org> --delete <id>

Delete a user from the named tenant's SCIM directory in the registry's
metadata store, and recompute that tenant's folded userName keys. Use it to
resolve a config.scim_name_fold_collision hold: when no collision remains,
the hold is released and the running registry accepts the tenant's SCIM
writes again. <org> is an org ID or an org name. The command reads the
registry's configuration and opens its metadata store directly.
`

// RunSCIMUsers runs `podium admin scim users --org <org> --delete <id>`.
//
// Spec: §6.3.1
func RunSCIMUsers(ctx context.Context, args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("admin scim users", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	org := fs.String("org", "", "org ID or org name of the tenant")
	del := fs.String("delete", "", "id of the user to delete")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return err
		}
		return fmt.Errorf("%w: %v", errSCIMImportUsage, err)
	}
	if *org == "" || *del == "" || fs.NArg() != 0 {
		return fmt.Errorf("%w: --org and --delete are required", errSCIMImportUsage)
	}
	cfg, err := loadBootConfig()
	if err != nil {
		return err
	}
	st, err := openStore(cfg)
	if err != nil {
		return fmt.Errorf("open the metadata store: %w", err)
	}
	if c, ok := st.(io.Closer); ok {
		defer func() { _ = c.Close() }()
	}
	return deleteSCIMUser(ctx, st, *org, *del, stdout)
}

// deleteSCIMUser deletes user id from the directory of the tenant org
// resolves to and recomputes the tenant's keys, releasing its hold when no
// collision remains.
func deleteSCIMUser(ctx context.Context, st store.Store, org, id string, stdout io.Writer) error {
	tenant, ok := tenantResolver(st)(ctx, org)
	if !ok {
		return fmt.Errorf("organization %q names no active tenant", org)
	}
	if _, err := st.GetSCIMUser(ctx, tenant.ID, id); err != nil {
		return fmt.Errorf("user %s of tenant %s: %w", id, tenant.ID, err)
	}
	if err := st.DeleteSCIMUser(ctx, tenant.ID, id); err != nil {
		return fmt.Errorf("delete user %s: %w", id, err)
	}
	n, err := scim.RefoldUserNames(ctx, st, tenant.ID)
	var coll *scim.FoldCollisionError
	if errors.As(err, &coll) {
		return fmt.Errorf("deleted user %s, but a collision remains, so the hold stays: %v", id, coll)
	}
	if err != nil {
		return err
	}
	if err := st.SetDataMigrationApplied(ctx, scim.FoldHoldMarker(tenant.ID), false); err != nil {
		return err
	}
	_, err = fmt.Fprintf(stdout, "deleted user %s from tenant %s (%s); recomputed %d folded userName keys; the tenant has no fold collision, so any hold is released and SCIM writes are accepted\n", id, tenant.Name, tenant.ID, n)
	return err
}
