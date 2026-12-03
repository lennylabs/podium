package serverboot

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lennylabs/podium/pkg/store"
	"github.com/lennylabs/podium/pkg/vector"
	"github.com/lennylabs/podium/pkg/vector/vectortest"
)

// Spec: §13.4 (Key migrations) — the key migration looks for the collocated
// vector table in the store's databases whatever the vector settings say: a
// collocated backend the registry opened is used as it is, the SQLite store's
// file is opened for its sqlite-vec table with vectors disabled or a managed
// backend configured, and on Postgres the metadata database and a separate
// PODIUM_PGVECTOR_DSN database are both opened, except the one the opened
// backend serves. A database that cannot be opened is reported, naming the
// setting that locates it and the table. A pgvector table in a database
// other than the metadata database is marked as one, whose transitional index
// layer-copies-1 drops in a part of its own.
func TestVectorKeyTarget(t *testing.T) {
	sqliteVec, err := vector.OpenSQLiteVec(vector.SQLiteVecConfig{Dimensions: 4})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqliteVec.Close() })
	file := filepath.Join(t.TempDir(), "podium.db")
	down := "postgres://nobody@127.0.0.1:1/none?sslmode=disable&connect_timeout=1"
	other := "postgres://nobody@127.0.0.1:1/other?sslmode=disable&connect_timeout=1"
	cases := []struct {
		name string
		cfg  Config
		vec  vector.Provider
		want string
	}{
		{"sqlite-vec opened in the store's file", Config{storeType: "sqlite", sqlitePath: file, vectorBackend: "sqlite-vec"}, sqliteVec, "tables=[true/false] unreachable=[]"},
		{"vectors disabled on SQLite", Config{storeType: "sqlite", sqlitePath: file, vectorBackend: "none"}, nil, "tables=[true/false] unreachable=[]"},
		{"managed backend on SQLite", Config{storeType: "sqlite", sqlitePath: file, vectorBackend: "qdrant-cloud"}, vectortest.NewManaged(4), "tables=[true/false] unreachable=[]"},
		{"SQLite file in a missing directory", Config{storeType: "sqlite", sqlitePath: filepath.Join(t.TempDir(), "no", "podium.db")}, nil, "tables=[] unreachable=[PODIUM_SQLITE_PATH vec_index]"},
		{"metadata database down", Config{storeType: "postgres", postgresDSN: down, vectorBackend: "none"}, nil, "tables=[] unreachable=[PODIUM_POSTGRES_DSN vec_artifacts]"},
		{"separate pgvector database down too", Config{storeType: "postgres", postgresDSN: down, pgvectorDSN: other}, nil,
			"tables=[] unreachable=[PODIUM_POSTGRES_DSN vec_artifacts PODIUM_PGVECTOR_DSN vec_artifacts]"},
		{"opened sqlite-vec beside a Postgres store", Config{storeType: "postgres", postgresDSN: down, vectorBackend: "sqlite-vec"}, sqliteVec,
			"tables=[false/false] unreachable=[PODIUM_POSTGRES_DSN vec_artifacts]"},
		{"memory store", Config{storeType: "memory", vectorBackend: "memory"}, vector.NewMemory(4), "tables=[] unreachable=[]"},
	}
	if dsn := os.Getenv("PODIUM_POSTGRES_DSN"); dsn != "" {
		pg, err := vector.OpenPgVectorForKeys(context.Background(), dsn)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = pg.Close() })
		cases = append(cases, struct {
			name string
			cfg  Config
			vec  vector.Provider
			want string
		}{"opened pgvector beside a metadata database that is down", Config{storeType: "postgres", postgresDSN: down, pgvectorDSN: dsn, vectorBackend: "pgvector"}, pg,
			"tables=[false/true] unreachable=[PODIUM_POSTGRES_DSN vec_artifacts]"}, struct {
			name string
			cfg  Config
			vec  vector.Provider
			want string
		}{"opened pgvector in the metadata database", Config{storeType: "postgres", postgresDSN: dsn, pgvectorDSN: dsn, vectorBackend: "pgvector"}, pg,
			"tables=[false/false] unreachable=[]"})
	}
	for _, tc := range cases {
		target, closeTarget := vectorKeyTarget(&tc.cfg, tc.vec)
		var shares, reasons []string
		for _, tb := range target.Tables {
			shares = append(shares, fmt.Sprintf("%v/%v", tb.SharesDatabase, tb.SeparateDatabase))
		}
		for _, err := range target.Unreachable {
			for _, setting := range []string{"PODIUM_SQLITE_PATH", "PODIUM_POSTGRES_DSN", "PODIUM_PGVECTOR_DSN"} {
				if strings.Contains(err.Error(), "which "+setting+" locates") {
					reasons = append(reasons, setting)
				}
			}
			for _, table := range []string{"vec_index", "vec_artifacts"} {
				if strings.Contains(err.Error(), "the "+table+" table") {
					reasons = append(reasons, table)
				}
			}
		}
		closeTarget()
		got := fmt.Sprintf("tables=[%s] unreachable=[%s]", strings.Join(shares, " "), strings.Join(reasons, " "))
		if got != tc.want {
			t.Errorf("%s: %s, want %s (%v)", tc.name, got, tc.want, target.Unreachable)
		}
	}
}

// Spec: §13.4 (Key migrations), §6.10 — a run that cannot reach a database
// where the key migration looks while a vector-keys-1 part lacks its record
// refuses with config.vector_store_unavailable, in one message that names
// the part, the database, the setting that locates it, the table, and the
// two remedies, and says the run wrote nothing; it does not send the operator
// to the command that refuses the same way.
// Matrix: §6.10 (config.vector_store_unavailable)
func TestKeyMigrationError_VectorStoreUnavailable(t *testing.T) {
	cause := vectorDatabaseError("the pgvector database", "PODIUM_PGVECTOR_DSN", "vec_artifacts", errors.New("connection refused"))
	err := KeyMigrationError("postgres", fmt.Errorf("wrapped: %w", &store.VectorUnavailableError{Record: "vector-keys-1/key", Err: cause}))
	want := "config.vector_store_unavailable: the key migration part vector-keys-1/key of the store postgres cannot run: " +
		"the pgvector database, which PODIUM_PGVECTOR_DSN locates and where the key migration looks for the vec_artifacts table, did not open: connection refused; " +
		"a part is recorded only after the run has checked every database where the key migration looks for a vector table, so this run wrote nothing; " +
		"make the database reachable, or correct or unset the variable that names it, such as PODIUM_PGVECTOR_DSN, when the deployment keeps no vector table there"
	if err.Error() != want {
		t.Errorf("got  %s\nwant %s", err, want)
	}
}
