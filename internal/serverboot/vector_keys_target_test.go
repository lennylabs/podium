package serverboot

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lennylabs/podium/pkg/store"
	"github.com/lennylabs/podium/pkg/vector"
	"github.com/lennylabs/podium/pkg/vector/vectortest"
)

// Spec: §13.4 (Key migrations) — the key migration reaches the collocated
// vector table from the store's databases whatever the vector settings say:
// a collocated backend the registry opened is used as it is, and otherwise
// the SQLite store's file or the pgvector database (PODIUM_PGVECTOR_DSN, or
// PODIUM_POSTGRES_DSN when it is unset) is opened for its table, with vectors
// disabled or a managed backend configured as well. A database that cannot
// be opened makes the target unavailable, naming the setting to check.
func TestVectorKeyTarget(t *testing.T) {
	sqliteVec, err := vector.OpenSQLiteVec(vector.SQLiteVecConfig{Dimensions: 4})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqliteVec.Close() })
	file := filepath.Join(t.TempDir(), "podium.db")
	unreachable := "postgres://nobody@127.0.0.1:1/none?sslmode=disable&connect_timeout=1"
	for _, tc := range []struct {
		name string
		cfg  Config
		vec  vector.Provider
		want string
	}{
		{"sqlite-vec opened in the store's file", Config{storeType: "sqlite", sqlitePath: file, vectorBackend: "sqlite-vec"}, sqliteVec, "collocated shares=true"},
		{"sqlite-vec opened beside Postgres", Config{storeType: "postgres", vectorBackend: "sqlite-vec"}, sqliteVec, "collocated shares=false"},
		{"vectors disabled on SQLite", Config{storeType: "sqlite", sqlitePath: file, vectorBackend: "none"}, nil, "collocated shares=true"},
		{"managed backend on SQLite", Config{storeType: "sqlite", sqlitePath: file, vectorBackend: "qdrant-cloud"}, vectortest.NewManaged(4), "collocated shares=true"},
		{"unreachable pgvector database", Config{storeType: "postgres", pgvectorDSN: unreachable, vectorBackend: "none"}, nil, "unavailable PODIUM_PGVECTOR_DSN"},
		{"unreachable metadata database", Config{storeType: "postgres", postgresDSN: unreachable, pgvectorDSN: unreachable}, nil, "unavailable PODIUM_POSTGRES_DSN"},
		{"SQLite file in a missing directory", Config{storeType: "sqlite", sqlitePath: filepath.Join(t.TempDir(), "no", "podium.db")}, nil, "unavailable PODIUM_SQLITE_PATH"},
		{"memory store", Config{storeType: "memory", vectorBackend: "memory"}, vector.NewMemory(4), "none"},
	} {
		target, closeTarget := vectorKeyTarget(&tc.cfg, tc.vec)
		got := "none"
		switch {
		case target.Unavailable != nil:
			got = "unavailable"
			for _, setting := range []string{"PODIUM_PGVECTOR_DSN", "PODIUM_POSTGRES_DSN", "PODIUM_SQLITE_PATH"} {
				if strings.HasPrefix(target.Unavailable.Error(), "the ") && strings.Contains(target.Unavailable.Error(), "which "+setting) {
					got += " " + setting
				}
			}
		case target.Collocated != nil:
			got = fmt.Sprintf("collocated shares=%v", target.SharesDatabase)
		}
		closeTarget()
		if got != tc.want {
			t.Errorf("%s: %s, want %s (%v)", tc.name, got, tc.want, target.Unavailable)
		}
	}
}

// Spec: §13.4 (Key migrations) — a part that cannot reach its vector table
// refuses with one message that names the part, the database, the setting
// that locates it, and the next step, and says the run recorded nothing.
func TestKeyMigrationError_VectorUnavailable(t *testing.T) {
	cause := vectorDatabaseError("the pgvector database", "PODIUM_PGVECTOR_DSN", errors.New("connection refused"))
	err := KeyMigrationError("postgres", fmt.Errorf("wrapped: %w", &store.VectorUnavailableError{Record: "vector-keys-1/key", Err: cause}))
	want := "key migration vector-keys-1/key of the store postgres cannot run: the pgvector database, which PODIUM_PGVECTOR_DSN locates, did not open: connection refused. " +
		"The part is recorded only after it has checked the vector table, so this run recorded nothing; make the database reachable and start the registry again, or run podium-server layer-keys migrate"
	if err.Error() != want {
		t.Errorf("got  %s\nwant %s", err, want)
	}
}
