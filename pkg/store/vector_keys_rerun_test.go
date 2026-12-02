package store

import (
	"context"
	"errors"
	"fmt"
	"os"
	"testing"
)

// Spec: §13.4 (Key migrations) — a run that recorded vector-keys-1 without
// reaching the collocated table, as one without the vector DSN did, left the
// table in the old form; the next run that reaches it finds the old key
// although the record exists, refuses where it may not change the store, and
// otherwise runs the part again, after which a run writes nothing. On
// Postgres the key part also deletes the vectors of a tenant that has no org
// schema, whose rows no manifest row holds.
func TestVectorKeys_RecordedOverAnOldTableRunsAgain(t *testing.T) {
	ctx := context.Background()
	const tenant = "c9339ace-3628-5d75-9fce-9131b6e93305"
	path := loadSQLiteDump(t, "sqlite-0.7.0.sql")
	s, err := OpenSQLite(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	v := sqliteOldVectors(t, path, vkSeeds(tenant))
	if _, err := s.MigrateKeys(ctx, true, VectorKeyTarget{}); err != nil {
		t.Fatal(err)
	}
	target := VectorKeyTarget{Collocated: v, SharesDatabase: true}
	_, refused := s.MigrateKeys(ctx, false, target)
	report, err := s.MigrateKeys(ctx, true, target)
	again, againErr := s.MigrateKeys(ctx, false, target)
	got := fmt.Sprintf("refused=%v ran=%d %v rows=%s key=%v again=%d %v", errors.Is(refused, ErrLayerKeysMigrationRequired),
		len(report.Parts), err, vkRows(t, v.DB(), "vec_index"), vkKeyChanges(t, v), len(again.Parts), againErr)
	want := fmt.Sprintf("refused=true ran=1 <nil> rows=%s key=[] again=0 <nil>", vkWant(t, s.db, `?`, "manifests", tenant))
	if got != want {
		t.Errorf("SQLite:\n%s\nwant:\n%s", got, want)
	}
	if os.Getenv("PODIUM_POSTGRES_DSN") == "" {
		return
	}
	p := openPG(t, pgDatabase(t, "postgres-main.sql"))
	pv := pgOldVectors(t, pgDatabase(t, ""), []vkSeed{{"acme", "finance/ap/pay-invoice", "1.0.0"}, {"no-such-tenant", "x", "1.0.0"}})
	if _, err := p.MigrateKeys(ctx, true, VectorKeyTarget{}); err != nil {
		t.Fatal(err)
	}
	_, refused = p.MigrateKeys(ctx, false, VectorKeyTarget{Collocated: pv})
	report, err = p.MigrateKeys(ctx, true, VectorKeyTarget{Collocated: pv})
	again, againErr = p.MigrateKeys(ctx, false, VectorKeyTarget{Collocated: pv})
	var ran []string
	for _, pt := range report.Parts {
		ran = append(ran, fmt.Sprintf("%s%v", pt.Record, pt.Changes))
	}
	got = fmt.Sprintf("refused=%v ran=%v %v rows=%s key=%v again=%d %v", errors.Is(refused, ErrLayerKeysMigrationRequired),
		ran, err, vkRows(t, pv.DB(), "vec_artifacts"), vkKeyChanges(t, pv), len(again.Parts), againErr)
	want = "refused=true ran=[vector-keys-1/acme[vector layers (1 assigned, 0 deleted) vector_rekey entries] vector-keys-1/globex[] " +
		"vector-keys-1/key[no-such-tenant: vector layers (0 assigned, 1 deleted) vec_artifacts key]] <nil> " +
		"rows=acme org-defaults/finance/ap/pay-invoice@1.0.0 key=[] again=0 <nil>"
	if got != want {
		t.Errorf("Postgres:\n%s\nwant:\n%s", got, want)
	}
}
