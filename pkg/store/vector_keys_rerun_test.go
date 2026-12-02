package store

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"testing"

	"github.com/lennylabs/podium/pkg/vector"
)

// Spec: §13.4 (Key migrations) — two runs that start at once over a separate
// pgvector database whose table holds the old key, after a run without that
// database recorded every part, both re-run the parts: each claims a part by
// deleting and inserting its record, the second waits on the first, finds
// the table in the new form, and changes nothing, and both succeed.
func TestVectorKeys_ConcurrentRerunsOnASeparateVectorDatabase(t *testing.T) {
	if os.Getenv("PODIUM_POSTGRES_DSN") == "" {
		t.Skip("PODIUM_POSTGRES_DSN unset")
	}
	ctx := context.Background()
	dsn := pgDatabase(t, "postgres-main.sql")
	vdsn := pgDatabase(t, "")
	v := pgOldVectors(t, vdsn, []vkSeed{{"acme", "finance/ap/pay-invoice", "1.0.0"}, {"acme", "ghost", "1.0.0"}})
	p := openPG(t, dsn)
	if _, err := p.MigrateKeys(ctx, true, VectorKeyTarget{}); err != nil {
		t.Fatal(err)
	}
	recorded := pgForm(t, p)
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			pi := openPG(t, dsn)
			vi, err := vector.OpenPgVectorForKeys(context.Background(), vdsn)
			if err != nil {
				errs[i] = err
				return
			}
			defer func() { _ = vi.Close() }()
			_, errs[i] = pi.MigrateKeys(ctx, true, VectorKeyTarget{Tables: []VectorTable{{Migrator: vi}}})
		}()
	}
	wg.Wait()
	got := fmt.Sprintf("runs=%v rows=%s key=%v same records=%v", errors.Join(errs...),
		vkRows(t, v.DB(), "vec_artifacts"), vkKeyChanges(t, v), pgForm(t, p) == recorded)
	want := "runs=<nil> rows=acme org-defaults/finance/ap/pay-invoice@1.0.0 key=[] same records=true"
	if got != want {
		t.Errorf("concurrent re-runs:\n%s\nwant:\n%s", got, want)
	}
}

// Spec: §13.4 (Key migrations) — a run that recorded vector-keys-1 without
// reaching the collocated table, as one without the vector DSN did, left the
// table in the old form; the next run that reaches it finds the old key
// although the record exists, refuses where it may not change the store, and
// otherwise runs the part again, after which a run writes nothing. The re-run
// captures no re-key entry, so the entries that writes removed stay gone. On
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
	// The writes have removed the entries the first run captured.
	if _, err := s.db.Exec(`DELETE FROM vector_rekey`); err != nil {
		t.Fatal(err)
	}
	target := VectorKeyTarget{Tables: []VectorTable{{Migrator: v, SharesDatabase: true}}}
	_, refused := s.MigrateKeys(ctx, false, target)
	report, err := s.MigrateKeys(ctx, true, target)
	again, againErr := s.MigrateKeys(ctx, false, target)
	entries, _ := s.ListVectorRekey(ctx, nil, 0)
	got := fmt.Sprintf("refused=%v ran=%d %v rows=%s key=%v again=%d %v entries=%d", errors.Is(refused, ErrLayerKeysMigrationRequired),
		len(report.Parts), err, vkRows(t, v.DB(), "vec_index"), vkKeyChanges(t, v), len(again.Parts), againErr, len(entries))
	want := fmt.Sprintf("refused=true ran=1 <nil> rows=%s key=[] again=0 <nil> entries=0", vkWant(t, s.db, `?`, "manifests", tenant))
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
	if _, err := p.db.Exec(`DELETE FROM public.vector_rekey`); err != nil {
		t.Fatal(err)
	}
	_, refused = p.MigrateKeys(ctx, false, VectorKeyTarget{Tables: []VectorTable{{Migrator: pv}}})
	report, err = p.MigrateKeys(ctx, true, VectorKeyTarget{Tables: []VectorTable{{Migrator: pv}}})
	again, againErr = p.MigrateKeys(ctx, false, VectorKeyTarget{Tables: []VectorTable{{Migrator: pv}}})
	var ran []string
	for _, pt := range report.Parts {
		ran = append(ran, fmt.Sprintf("%s%v", pt.Record, pt.Changes))
	}
	pgEntries, _ := p.ListVectorRekey(ctx, nil, 0)
	got = fmt.Sprintf("refused=%v ran=%v %v rows=%s key=%v again=%d %v entries=%d", errors.Is(refused, ErrLayerKeysMigrationRequired),
		ran, err, vkRows(t, pv.DB(), "vec_artifacts"), vkKeyChanges(t, pv), len(again.Parts), againErr, len(pgEntries))
	want = "refused=true ran=[vector-keys-1/acme[vector layers (1 assigned, 0 deleted)] vector-keys-1/globex[] " +
		"vector-keys-1/key[no-such-tenant: vector layers (0 assigned, 1 deleted) vec_artifacts key]] <nil> " +
		"rows=acme org-defaults/finance/ap/pay-invoice@1.0.0 key=[] again=0 <nil> entries=0"
	if got != want {
		t.Errorf("Postgres:\n%s\nwant:\n%s", got, want)
	}
}
