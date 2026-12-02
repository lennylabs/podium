package vector

import (
	"context"
	"database/sql"
	"strings"
	"testing"
)

// Spec: §13.4 — a pgvector setup that cannot take a connection for its lock
// fails with the schema prefix and runs no statement unlocked.
func TestPgVector_ApplySchemaWithoutAConnection(t *testing.T) {
	db, err := sql.Open("postgres", "postgres://nobody@127.0.0.1:1/none?sslmode=disable&connect_timeout=1")
	if err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	p := &PgVector{db: db, dim: 2}
	if err := p.applySchema(context.Background()); err == nil || !strings.HasPrefix(err.Error(), "pgvector schema: ") {
		t.Fatalf("applySchema on a closed pool = %v, want a pgvector schema: error", err)
	}
}
