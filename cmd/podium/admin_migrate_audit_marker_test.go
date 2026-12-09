package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/lennylabs/podium/pkg/store"
)

// auditMarkerFault fails the write of the audit marker alone.
type auditMarkerFault struct{ store.Store }

func (s auditMarkerFault) SetDataMigrationApplied(ctx context.Context, name string, applied bool) error {
	if name == store.DeploymentMarkerAuditSchema2 {
		return errors.New("connection refused")
	}
	return s.Store.SetDataMigrationApplied(ctx, name, applied)
}

// TestMigrateToStandard_MatchesTheAuditMarker pins that the plan carries the
// source's audit marker and that the pump sets it on the target when the
// source holds it and removes it when the source does not, including from a
// new target whose floor record carried it; a failed write stops the pump
// before any row.
//
// Spec: §8.6 (Audit schema version), §13.10 (Upgrade path)
func TestMigrateToStandard_MatchesTheAuditMarker(t *testing.T) {
	ctx := context.Background()
	var got []string
	for _, marked := range []bool{false, true} {
		path := t.TempDir() + "/podium.db"
		src, err := store.OpenSQLite(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := src.SetDataMigrationApplied(ctx, store.DeploymentMarkerAuditSchema2, marked); err != nil {
			t.Fatal(err)
		}
		_ = src.Close()
		plan, err := planMigration(ctx, path)
		if err != nil {
			t.Fatal(err)
		}
		// A new target records the marker with its first floor record.
		target := store.NewMemory()
		if _, err := target.MigrateKeys(ctx, true, store.VectorKeyTarget{}); err != nil {
			t.Fatal(err)
		}
		if err := pumpStore(ctx, plan, target); err != nil {
			t.Fatal(err)
		}
		applied, err := target.DataMigrationApplied(ctx, store.DeploymentMarkerAuditSchema2)
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, fmt.Sprintf("source=%v plan=%v target=%v", marked, plan.auditSchema2, applied))
	}
	target := store.NewMemory()
	err := pumpStore(ctx, &migrationPlan{auditSchema2: true, tenants: []tenantPlan{{tenant: store.Tenant{ID: "default", Name: "default"}}}}, auditMarkerFault{Store: target})
	tenants, _ := target.ListTenants(ctx)
	got = append(got, fmt.Sprintf("failed write: %v tenants=%d", err, len(tenants)))
	want := "source=false plan=false target=false\nsource=true plan=true target=true\nfailed write: copy audit marker: connection refused tenants=0"
	if s := strings.Join(got, "\n"); s != want {
		t.Errorf("audit marker:\n%s\nwant:\n%s", s, want)
	}
}
