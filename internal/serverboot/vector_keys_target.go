package serverboot

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/lennylabs/podium/pkg/store"
	"github.com/lennylabs/podium/pkg/vector"
)

// vectorKeyTarget returns the collocated vector tables that the
// vector-keys-1 migration reaches, and the databases where it looks that did
// not open. The migration looks in the store's databases whatever the vector
// settings say, so a start or a command that runs with vectors disabled, with
// another backend, or without the vector DSN still migrates a table there,
// or refuses to record its parts:
//
//   - A collocated backend the registry opened (pgvector, sqlite-vec) is used
//     as it is, so the checks read the table it serves; sqlite-vec in the
//     SQLite store's file shares its transactions.
//   - On a SQLite store, the store's file is opened for its sqlite-vec table.
//   - On a Postgres store, the metadata database (PODIUM_POSTGRES_DSN) and,
//     when it names another database, the PODIUM_PGVECTOR_DSN database are
//     opened for vec_artifacts.
//
// The opens run no schema setup, so a database that holds no vector table
// has nothing to change. A database that does not open is reported in
// Unreachable: while a vector-keys-1 part lacks its record the run refuses
// with config.vector_store_unavailable, and afterwards it skips the database.
// The returned func closes what this call opened.
//
// Spec: §13.4 (Key migrations)
func vectorKeyTarget(cfg *Config, vec vector.Provider) (store.VectorKeyTarget, func()) {
	var target store.VectorKeyTarget
	var closers []func()
	sqliteFile := cfg.storeType == "sqlite" && cfg.sqlitePath != "" && cfg.sqlitePath != ":memory:"
	opened := ""
	if km, ok := vec.(vector.KeyMigrator); ok {
		opened = openedDatabase(cfg, vec.ID())
		target.Tables = append(target.Tables, store.VectorTable{Migrator: km, SharesDatabase: sqliteFile && vec.ID() == "sqlite-vec",
			SeparateDatabase: separateDatabase(cfg, opened)})
	}
	for _, db := range vectorDatabases(cfg, sqliteFile) {
		if db.id == opened {
			continue
		}
		keys, err := db.open()
		if err != nil {
			target.Unreachable = append(target.Unreachable, vectorDatabaseError(db.what, db.setting, db.table, err))
			continue
		}
		target.Tables = append(target.Tables, store.VectorTable{Migrator: keys, SharesDatabase: db.shares,
			SeparateDatabase: separateDatabase(cfg, db.id)})
		closers = append(closers, func() { _ = keys.Close() })
	}
	return target, func() {
		for _, c := range closers {
			c()
		}
	}
}

// keyMigratorCloser is a vector table opened for the key migration alone.
type keyMigratorCloser interface {
	vector.KeyMigrator
	Close() error
}

// vectorDatabase is one database where the key migration looks for a
// collocated vector table.
type vectorDatabase struct {
	id, what, setting, table string
	shares                   bool
	open                     func() (keyMigratorCloser, error)
}

// vectorDatabases lists the databases where the key migration looks.
func vectorDatabases(cfg *Config, sqliteFile bool) []vectorDatabase {
	if sqliteFile {
		return []vectorDatabase{{id: "sqlite:" + cfg.sqlitePath, what: "the SQLite file " + cfg.sqlitePath, setting: "PODIUM_SQLITE_PATH",
			table: "vec_index", shares: true, open: func() (keyMigratorCloser, error) { return vector.OpenSQLiteVecForKeys(cfg.sqlitePath) }}}
	}
	if cfg.storeType != "postgres" {
		return nil
	}
	timeout := time.Duration(cfg.pgvectorSetupTimeout) * time.Second
	if timeout <= 0 {
		timeout = vector.DefaultPgVectorSetupTimeout
	}
	pg := func(dsn, what, setting string) vectorDatabase {
		return vectorDatabase{id: "pg:" + dsn, what: what, setting: setting, table: "vec_artifacts",
			open: func() (keyMigratorCloser, error) {
				// PODIUM_PGVECTOR_SETUP_TIMEOUT_SECONDS bounds the connection
				// and the statements, so a database that does not answer
				// does not hold the start until the TCP timeout.
				ctx, cancel := context.WithTimeout(context.Background(), timeout)
				defer cancel()
				return vector.OpenPgVectorForKeys(ctx, dsn)
			}}
	}
	out := []vectorDatabase{pg(cfg.postgresDSN, "the metadata database", "PODIUM_POSTGRES_DSN")}
	if cfg.pgvectorDSN != "" && cfg.pgvectorDSN != cfg.postgresDSN {
		out = append(out, pg(cfg.pgvectorDSN, "the pgvector database", "PODIUM_PGVECTOR_DSN"))
	}
	return out
}

// separateDatabase reports whether the database id names, as
// vectorDatabases names it, is a Postgres database other than the metadata
// database, whose transitional index layer-copies-1 drops in a part of its
// own (§13.4).
func separateDatabase(cfg *Config, id string) bool {
	return cfg.storeType == "postgres" && strings.HasPrefix(id, "pg:") && id != "pg:"+cfg.postgresDSN
}

// openedDatabase names the database a configured collocated backend opened,
// as vectorDatabases names it.
func openedDatabase(cfg *Config, backend string) string {
	if backend == "sqlite-vec" {
		return "sqlite:" + cfg.sqlitePath
	}
	return "pg:" + cfg.pgvectorDSN
}

// vectorDatabaseError names the database the key migration could not open,
// the setting that locates it, and the table it looks for.
func vectorDatabaseError(what, setting, table string, err error) error {
	return fmt.Errorf("%s, which %s locates and where the key migration looks for the %s table, did not open: %w", what, setting, table, err)
}
