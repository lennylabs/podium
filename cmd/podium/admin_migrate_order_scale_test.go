package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/lennylabs/podium/pkg/store"
)

// scaleRecordFault fails the write of the layer order scale record alone.
type scaleRecordFault struct{ store.Store }

func (s scaleRecordFault) SetDataMigrationApplied(ctx context.Context, name string, applied bool) error {
	if name == store.DataMigrationLayerOrderScale {
		return errors.New("connection refused")
	}
	return s.Store.SetDataMigrationApplied(ctx, name, applied)
}

// TestPumpStore_CopiesTheLayerOrderScaleRecord pins that the target holds the
// source's record of the order rescale, so its next start multiplies the
// copied orders only when the source's would have: a scaled source sets the
// record, an unscaled source clears one the target held, and a failed write
// stops the pump before any row.
//
// Spec: §7.3.1 (Declared layers)
func TestPumpStore_CopiesTheLayerOrderScaleRecord(t *testing.T) {
	ctx := context.Background()
	plan := func(scaled bool) *migrationPlan {
		return &migrationPlan{layerOrderScaled: scaled, tenants: []tenantPlan{{tenant: store.Tenant{ID: "default", Name: "default"}}}}
	}
	var got []string
	for _, scaled := range []bool{true, false} {
		target := store.NewMemory()
		if err := target.SetDataMigrationApplied(ctx, store.DataMigrationLayerOrderScale, !scaled); err != nil {
			t.Fatal(err)
		}
		if err := pumpStore(ctx, plan(scaled), target); err != nil {
			t.Fatal(err)
		}
		applied, err := target.DataMigrationApplied(ctx, store.DataMigrationLayerOrderScale)
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, fmt.Sprintf("source=%v target=%v", scaled, applied))
	}
	target := store.NewMemory()
	err := pumpStore(ctx, plan(true), scaleRecordFault{Store: target})
	tenants, _ := target.ListTenants(ctx)
	got = append(got, fmt.Sprintf("failed write: %v tenants=%d", err, len(tenants)))
	want := "source=true target=true\nsource=false target=false\nfailed write: copy layer order scale record: connection refused tenants=0"
	if s := strings.Join(got, "\n"); s != want {
		t.Errorf("layer order scale record:\n%s\nwant:\n%s", s, want)
	}
}

// TestBuildPlan_ReadsTheLayerOrderScaleRecord pins that the plan carries the
// source's record of the order rescale.
//
// Spec: §7.3.1 (Declared layers)
func TestBuildPlan_ReadsTheLayerOrderScaleRecord(t *testing.T) {
	ctx := context.Background()
	var got []string
	for _, scaled := range []bool{false, true} {
		path := t.TempDir() + "/podium.db"
		src, err := store.OpenSQLite(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := src.SetDataMigrationApplied(ctx, store.DataMigrationLayerOrderScale, scaled); err != nil {
			t.Fatal(err)
		}
		_ = src.Close()
		plan, err := planMigration(ctx, path)
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, fmt.Sprint(plan.layerOrderScaled))
	}
	if s := strings.Join(got, ","); s != "false,true" {
		t.Errorf("plan.layerOrderScaled = %s, want false,true", s)
	}
}
