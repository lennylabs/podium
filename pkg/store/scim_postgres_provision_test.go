package store

import (
	"context"
	"fmt"
	"sync"
	"testing"
)

// TestPostgres_ConcurrentFirstSCIMWritesToAFreshTenant pins that replicas
// whose first SCIM write to a tenant arrives at once, on a database that
// holds no schema for that tenant, all succeed. Each handle has its own
// provisioning state, as separate replicas do, so each provisions the
// tenant's schema; ensureOrg's session lock on the schema orders them, and
// the SCIM store path needs no retry.
//
// Spec: §4.7.1, §6.3.1
func TestPostgres_ConcurrentFirstSCIMWritesToAFreshTenant(t *testing.T) {
	p, _ := pgForUnserved(t)
	ctx := context.Background()
	const replicas = 8
	errs := make([]error, replicas)
	var wg sync.WaitGroup
	for i := range replicas {
		s := &Postgres{db: p.db, provisioned: map[string]bool{}}
		wg.Go(func() {
			id := fmt.Sprintf("u-%d", i)
			_, errs[i] = s.CreateSCIMUser(ctx, SCIMUser{TenantID: "fresh", ID: id, UserName: id, UserNameKey: id, Active: true})
		})
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Errorf("replica %d: first SCIM write: %v", i, err)
		}
	}
	users, err := p.ListSCIMUsers(ctx, "fresh")
	if err != nil || len(users) != replicas {
		t.Fatalf("users after the writes = %d, %v; want %d", len(users), err, replicas)
	}
}
