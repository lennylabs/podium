package serverboot

import (
	"fmt"

	"github.com/lennylabs/podium/pkg/store"
	"github.com/lennylabs/podium/pkg/vector"
)

// vectorKeyTarget returns the collocated vector table that the vector-keys-1
// migration reaches. The table is found from the store's databases rather
// than from the vector settings, so a start or a command that runs with
// vectors disabled, with another backend, or without the vector DSN still
// migrates the table, or refuses to record its parts:
//
//   - A collocated backend the registry opened (pgvector, sqlite-vec) is used
//     as it is; sqlite-vec in the SQLite store's file shares its
//     transactions.
//   - Otherwise, on a SQLite store, the store's file is opened for its
//     sqlite-vec table, and on a Postgres store, the pgvector database, which
//     PODIUM_PGVECTOR_DSN names and PODIUM_POSTGRES_DSN names when it is
//     unset, is opened for vec_artifacts. The open runs no schema setup, so a
//     database that holds no vector table has nothing to change.
//   - A database that cannot be opened makes the target unavailable: every
//     part that must run fails without a record.
//
// A store whose parts are recorded still has the key of a table it reaches
// checked (store.MigrateKeys), so a record that a run without the right DSN
// wrote is caught at the next start or command that reaches the table. The
// returned func closes what this call opened.
//
// Spec: §13.4 (Key migrations)
func vectorKeyTarget(cfg *Config, vec vector.Provider) (store.VectorKeyTarget, func()) {
	sqliteFile := cfg.storeType == "sqlite" && cfg.sqlitePath != "" && cfg.sqlitePath != ":memory:"
	if km, ok := vec.(vector.KeyMigrator); ok {
		return store.VectorKeyTarget{Collocated: km, SharesDatabase: sqliteFile && vec.ID() == "sqlite-vec"}, func() {}
	}
	switch {
	case sqliteFile:
		keys, err := vector.OpenSQLiteVecForKeys(cfg.sqlitePath)
		if err != nil {
			return store.VectorKeyTarget{Unavailable: vectorDatabaseError("the SQLite file "+cfg.sqlitePath, "PODIUM_SQLITE_PATH", err)}, func() {}
		}
		return store.VectorKeyTarget{Collocated: keys, SharesDatabase: true}, func() { _ = keys.Close() }
	case cfg.storeType == "postgres":
		dsn, setting := cfg.pgvectorDSN, "PODIUM_PGVECTOR_DSN"
		if dsn == "" || dsn == cfg.postgresDSN {
			dsn, setting = cfg.postgresDSN, "PODIUM_POSTGRES_DSN, with PODIUM_PGVECTOR_DSN unset,"
		}
		keys, err := vector.OpenPgVectorForKeys(dsn)
		if err != nil {
			return store.VectorKeyTarget{Unavailable: vectorDatabaseError("the pgvector database", setting, err)}, func() {}
		}
		return store.VectorKeyTarget{Collocated: keys}, func() { _ = keys.Close() }
	}
	return store.VectorKeyTarget{}, func() {}
}

// vectorDatabaseError names the database the key migration could not open
// and the setting that locates it.
func vectorDatabaseError(what, setting string, err error) error {
	return fmt.Errorf("%s, which %s locates, did not open: %w", what, setting, err)
}
