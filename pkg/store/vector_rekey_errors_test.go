package store

import (
	"context"
	"fmt"
	"os"
	"testing"
)

// rekeyCallsSilent calls every work-list method and the outbox enqueue of s
// for tenant, and returns the names of those that returned no error.
func rekeyCallsSilent(s Store, tenant string) []string {
	ctx := context.Background()
	e := VectorRekeyEntry{TenantID: tenant, Layer: "L", ArtifactID: "a", Version: "1.0.0", ContentHash: "h"}
	var silent []string
	note := func(name string, err error) {
		if err == nil {
			silent = append(silent, name)
		}
	}
	_, err := s.ListVectorRekey(ctx, nil, 1)
	note("ListVectorRekey", err)
	_, err = s.ListVectorRekey(ctx, nil, 0)
	note("ListVectorRekey all", err)
	_, err = s.ListLayerVectorRekey(ctx, tenant, "L")
	note("ListLayerVectorRekey", err)
	_, err = s.VectorRekeyPending(ctx, tenant, "L", "a", "1.0.0")
	note("VectorRekeyPending", err)
	note("DeleteVectorRekey", s.DeleteVectorRekey(ctx, tenant, "L", "a", "1.0.0"))
	_, err = s.VectorRekeyRowExists(ctx, e)
	note("VectorRekeyRowExists", err)
	note("MarkVectorRekey", s.MarkVectorRekey(ctx, tenant, "L", "a", "1.0.0"))
	_, err = s.FinishVectorRekey(ctx, e, nil)
	note("FinishVectorRekey", err)
	note("EnqueueVectorPending", s.(VectorOutbox).EnqueueVectorPending(ctx, VectorPending{TenantID: tenant, Layer: "L", ArtifactID: "a", Version: "1.0.0"}))
	return silent
}

// Spec: §13.4 (Key migrations) — every read and write of the re-key work list
// reports a store it cannot reach, on SQLite and on Postgres, including a
// Postgres tenant whose schema cannot be named.
func TestVectorRekey_UnreachableStoreIsReported(t *testing.T) {
	s := openTestSQLite(t)
	_ = s.Close()
	got := fmt.Sprint(rekeyCallsSilent(s, "t"))
	if got != "[]" {
		t.Errorf("SQLite calls that returned no error on a closed store: %s", got)
	}
	if os.Getenv("PODIUM_POSTGRES_DSN") == "" {
		return
	}
	p := openPG(t, pgDatabase(t, ""))
	ctx := context.Background()
	_, rowErr := p.VectorRekeyRowExists(ctx, VectorRekeyEntry{TenantID: "NOT a valid org!"})
	_, finishErr := p.FinishVectorRekey(ctx, VectorRekeyEntry{TenantID: "NOT a valid org!"}, nil)
	_ = p.Close()
	got = fmt.Sprint(rekeyCallsSilent(p, "t"))
	if got != "[]" || rowErr == nil || finishErr == nil {
		t.Errorf("Postgres calls that returned no error on a closed store: %s; invalid tenant: %v %v", got, rowErr, finishErr)
	}
}
