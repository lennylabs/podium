package main

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/lennylabs/podium/pkg/store"
	"github.com/lennylabs/podium/pkg/store/storetest"
)

// Spec: §13.4 (Key migrations), §6.10 — a tenant creation on the target that
// §13.4 refuses, because the tenant's key-migration parts must change the
// store, is reported with config.layer_keys_migration_required and the
// command that runs the parts, and the pump stops there. The command runs the
// target's key migrations before it creates a tenant, so a run of the binary
// does not reach this refusal; the test drives the pump over a store that
// refuses CreateTenant.
// Matrix: §6.10 (config.layer_keys_migration_required)
func TestPumpTenant_KeyMigrationRefusalNamesTheCode(t *testing.T) {
	ctx := context.Background()
	refusal := &store.KeyMigrationRequiredError{Parts: []store.KeyPart{
		{Record: store.KeyMigrationVectorKeys + "/acme", Changes: []string{"vector_rekey entries"}},
	}}
	target := storetest.NewFaultStore(store.NewMemory())
	target.Err = refusal
	target.FailMethod("CreateTenant")
	plan := &migrationPlan{tenants: []tenantPlan{{tenant: store.Tenant{ID: "acme", Name: "acme.com"}}}}

	err := pumpStore(ctx, plan, target)
	if err == nil {
		t.Fatal("pumpStore over a refused tenant creation returned nil")
	}
	msg := err.Error()
	for _, want := range []string{
		"config.layer_keys_migration_required: the creation of tenant acme",
		"podium-server layer-keys migrate",
		"vector-keys-1/acme (vector_rekey entries)",
	} {
		if !strings.Contains(msg, want) {
			t.Errorf("error %q lacks %q", msg, want)
		}
	}
	var got *store.KeyMigrationRequiredError
	if !errors.As(err, &got) || got != refusal {
		t.Errorf("error %v does not wrap the store's KeyMigrationRequiredError", err)
	}
	if _, gerr := target.GetTenant(ctx, "acme"); !errors.Is(gerr, store.ErrTenantNotFound) {
		t.Errorf("GetTenant after the refusal = %v, want ErrTenantNotFound", gerr)
	}
}

// Spec: §13.10 — any other failed tenant creation keeps the operation and the
// tenant in the error and carries no §6.10 code.
func TestPumpTenant_OtherCreateFailure(t *testing.T) {
	target := storetest.NewFaultStore(store.NewMemory())
	target.FailMethod("CreateTenant")
	err := pumpTenant(context.Background(), tenantPlan{tenant: store.Tenant{ID: "acme", Name: "acme.com"}}, target)
	if err == nil || !strings.HasPrefix(err.Error(), "create tenant acme: ") ||
		strings.Contains(err.Error(), "config.layer_keys_migration_required") {
		t.Errorf("pumpTenant = %v, want a create tenant acme: error without the key-migration code", err)
	}
}
