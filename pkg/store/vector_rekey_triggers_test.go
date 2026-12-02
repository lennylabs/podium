package store

import (
	"context"
	"fmt"
	"os"
	"testing"
)

// Spec: §13.4 (Key migrations) — the drain's last step and the outbox enqueue
// report each statement that fails inside their transactions, and write
// nothing: the read of the entry, the read of its row, the removal of the
// entry, and the delete and the insert of the outbox row.
func TestVectorRekey_StatementFailuresInsideTheTransaction(t *testing.T) {
	ctx := context.Background()
	e := VectorRekeyEntry{TenantID: "t", Layer: "L", ArtifactID: "a", Version: "1.0.0", ContentHash: "h"}
	p := VectorPending{TenantID: "t", Layer: "L", ArtifactID: "a", Version: "1.0.0", Text: "x"}
	var got []string
	for _, tc := range []struct{ name, stmt string }{
		{"entry read", `DROP TABLE vector_rekey`},
		{"row read", `DROP TABLE manifests`},
		{"entry removal", `CREATE TRIGGER no_delete BEFORE DELETE ON vector_rekey BEGIN SELECT RAISE(FAIL, 'refused'); END`},
		{"outbox delete", `CREATE TRIGGER no_delete BEFORE DELETE ON vector_pending BEGIN SELECT RAISE(FAIL, 'refused'); END`},
		{"outbox insert", `CREATE TRIGGER no_insert BEFORE INSERT ON vector_pending BEGIN SELECT RAISE(FAIL, 'refused'); END`},
	} {
		s := openTestSQLite(t)
		if _, err := s.db.Exec(`INSERT INTO vector_rekey (tenant_id, layer, artifact_id, version, content_hash) VALUES ('t', 'L', 'a', '1.0.0', 'h')`); err != nil {
			t.Fatal(err)
		}
		if _, err := s.db.Exec(`INSERT INTO vector_pending (tenant_id, artifact_id, version, layer, text, enqueued_at, next_retry_at)
			VALUES ('t', 'a', '1.0.0', 'L', x'00', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`); err != nil {
			t.Fatal(err)
		}
		if _, err := s.db.Exec(tc.stmt); err != nil {
			t.Fatal(err)
		}
		_, finishErr := s.FinishVectorRekey(ctx, e, nil)
		enqueueErr := s.EnqueueVectorPending(ctx, p)
		got = append(got, fmt.Sprintf("%s:%v,%v", tc.name, finishErr != nil, enqueueErr != nil))
	}
	want := "[entry read:true,false row read:true,false entry removal:true,false outbox delete:false,true outbox insert:false,true]"
	if fmt.Sprint(got) != want {
		t.Errorf("failures (finish, enqueue) = %v, want %s", got, want)
	}
	if os.Getenv("PODIUM_POSTGRES_DSN") == "" {
		return
	}
	pg := openPG(t, pgDatabase(t, ""))
	if _, err := pg.db.Exec(`DROP TABLE public.vector_pending`); err != nil {
		t.Fatal(err)
	}
	if err := pg.EnqueueVectorPending(ctx, p); err == nil {
		t.Errorf("Postgres enqueue without an outbox table returned no error")
	}
}
