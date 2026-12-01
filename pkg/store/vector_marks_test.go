package store

import (
	"context"
	"strconv"
	"testing"
	"time"
)

// vectorMarkStore is the part of Store the mark test exercises.
type vectorMarkStore interface {
	CreateTenant(ctx context.Context, t Tenant) error
	SetVectorLayerMark(ctx context.Context, tenantID string, marked bool) error
	VectorLayerMark(ctx context.Context, tenantID string) (bool, error)
	SetVectorLayerRepaired(ctx context.Context, tenantID string, repaired bool) error
	VectorLayerRepaired(ctx context.Context, tenantID string) (bool, error)
}

// checkVectorLayerMark marks tenant a, leaves tenant b alone, re-marks a
// (idempotent), and clears it.
func checkVectorLayerMark(t *testing.T, s vectorMarkStore, a, b string) {
	t.Helper()
	ctx := context.Background()
	want := func(tenant string, marked bool) {
		t.Helper()
		got, err := s.VectorLayerMark(ctx, tenant)
		if err != nil || got != marked {
			t.Fatalf("VectorLayerMark(%s) = %v, %v; want %v", tenant, got, err, marked)
		}
	}
	want(a, false)
	for range 2 {
		if err := s.SetVectorLayerMark(ctx, a, true); err != nil {
			t.Fatal(err)
		}
	}
	want(a, true)
	want(b, false)
	if err := s.SetVectorLayerMark(ctx, a, false); err != nil {
		t.Fatal(err)
	}
	want(a, false)

	// The completed-repair record is a flag of its own.
	wantRepaired := func(tenant string, done bool) {
		t.Helper()
		got, err := s.VectorLayerRepaired(ctx, tenant)
		if err != nil || got != done {
			t.Fatalf("VectorLayerRepaired(%s) = %v, %v; want %v", tenant, got, err, done)
		}
	}
	wantRepaired(a, false)
	for range 2 {
		if err := s.SetVectorLayerRepaired(ctx, a, true); err != nil {
			t.Fatal(err)
		}
	}
	wantRepaired(a, true)
	wantRepaired(b, false)
	want(a, false)
	if err := s.SetVectorLayerRepaired(ctx, a, false); err != nil {
		t.Fatal(err)
	}
	wantRepaired(a, false)
}

// Spec: §4.7 — the layerless-vector mark is per tenant and idempotent in
// every store.
func TestVectorLayerMark(t *testing.T) {
	sq, err := OpenSQLite(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sq.Close() })
	for name, s := range map[string]vectorMarkStore{"memory": NewMemory(), "sqlite": sq} {
		t.Run(name, func(t *testing.T) {
			for _, id := range []string{"a", "b"} {
				if err := s.CreateTenant(context.Background(), Tenant{ID: id, Name: id}); err != nil {
					t.Fatal(err)
				}
			}
			checkVectorLayerMark(t, s, "a", "b")
		})
	}
}

// Spec: §4.7 — on Postgres the mark lives in each tenant's schema. It skips
// without PODIUM_POSTGRES_DSN.
func TestVectorLayerMark_Postgres(t *testing.T) {
	a := "vecmark-a-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	b := "vecmark-b-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	p, _ := openPostgresOrg(t, a)
	if err := p.CreateTenant(context.Background(), Tenant{ID: b, Name: b}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.DropOrg(context.Background(), b) })
	checkVectorLayerMark(t, p, a, b)
	if err := p.SetVectorLayerMark(context.Background(), "NOT a valid org!", true); err == nil {
		t.Errorf("marking an invalid tenant returned no error")
	}
	if _, err := p.VectorLayerMark(context.Background(), "NOT a valid org!"); err == nil {
		t.Errorf("reading the mark of an invalid tenant returned no error")
	}
	if err := p.SetVectorLayerRepaired(context.Background(), "NOT a valid org!", true); err == nil {
		t.Errorf("recording the repair of an invalid tenant returned no error")
	}
	if _, err := p.VectorLayerRepaired(context.Background(), "NOT a valid org!"); err == nil {
		t.Errorf("reading the repair of an invalid tenant returned no error")
	}
}
