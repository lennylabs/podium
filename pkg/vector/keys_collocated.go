package vector

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/lib/pq"
)

// The §13.4 vector-keys-1 migration changes a collocated backend (pgvector,
// sqlite-vec) in place: each tenant's part gives every vector that records no
// layer the layer of the manifest row it embeds and deletes the vectors no
// record holds, and the key part rebuilds the key, with the transitional
// unique index while layer-copies-1 is not recorded. layer-copies-1 drops that
// index. The metadata store decides what each part does; the backend supplies
// the transaction and the statements.

// ChangeTransitionalIndex is the key-part change that adds the transitional
// unique index over tenant, artifact, and version. The metadata store asks
// for it beside a key change only while layer-copies-1 is not recorded.
//
// Spec: §13.4 (Key migrations)
const ChangeTransitionalIndex = "transitional index"

// LayerAssignment names a row that records no layer and the layer the
// migration records on it.
type LayerAssignment struct {
	Row   RowKey
	Layer string
}

// KeyMigrator is the capability of a collocated backend whose rows the
// vector-keys-1 migration changes in place.
//
// Spec: §13.4 (Key migrations)
type KeyMigrator interface {
	// BeginKeyPart begins the transaction of one part in the vector
	// database. On pgvector it first takes a transaction-scoped advisory
	// lock on a fixed key, so a concurrent run waits there and then finds
	// the part's work done.
	BeginKeyPart(ctx context.Context) (KeyPartTx, error)
}

// KeyPartTx is the transaction of one vector-keys-1 part.
type KeyPartTx interface {
	// ExecContext, QueryContext, and QueryRowContext run a statement in the
	// transaction. The metadata store writes the part's record through them
	// when the vector tables live in its database.
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
	// Tenants returns every tenant that holds a row, sorted.
	Tenants(ctx context.Context) ([]string, error)
	// Rows returns the key of every row of the tenant.
	Rows(ctx context.Context, tenantID string) ([]RowKey, error)
	// Backfill records each assignment's layer on its row, which records no
	// layer, and deletes each row of drop.
	Backfill(ctx context.Context, tenantID string, assign []LayerAssignment, drop []RowKey) error
	// KeyChanges lists what the key part must change: the key, when it is
	// not the per-layer key. An absent transitional index is no change,
	// because a table the setup creates has none and layer-copies-1 drops it.
	KeyChanges(ctx context.Context) ([]string, error)
	// RebuildKey changes each item of changes: a change KeyChanges named,
	// or ChangeTransitionalIndex, which adds the transitional index.
	RebuildKey(ctx context.Context, changes []string) error
	// TransitionalIndex reports whether the table holds the transitional
	// unique index, which layer-copies-1 drops. A database that holds no
	// table holds no index.
	TransitionalIndex(ctx context.Context) (bool, error)
	// DropTransitionalIndex drops the transitional unique index when the
	// table holds it.
	DropTransitionalIndex(ctx context.Context) error
	Commit() error
	Rollback() error
}

// OpenPgVectorForKeys opens the pgvector database at dsn for the key
// migrations alone, when the registry did not open the backend, such as when
// its embedding provider did not open. It creates no table: on a database
// that holds vec_artifacts it adds the columns the schema setup adds, and on
// one that holds none the migrations find nothing to change. It creates no
// transitional index, as the setup creates none. The connection and every statement run
// under ctx, so a database that does not answer fails the open by the
// deadline of ctx rather than at the operating system's TCP timeout.
//
// Spec: §13.4 (Key migrations)
func OpenPgVectorForKeys(ctx context.Context, dsn string) (*PgVector, error) {
	connectTimeout := time.Duration(0)
	if deadline, ok := ctx.Deadline(); ok {
		connectTimeout = max(time.Until(deadline), time.Millisecond)
	}
	db, err := openPostgres(dsn, connectTimeout)
	if err != nil {
		return nil, err
	}
	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("%w: %v", ErrUnreachable, err)
	}
	p := &PgVector{db: db}
	var exists bool
	if err := db.QueryRowContext(ctx, `SELECT to_regclass('vec_artifacts') IS NOT NULL`).Scan(&exists); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("pgvector schema: %w", err)
	}
	if exists {
		for _, s := range []string{
			`ALTER TABLE vec_artifacts ADD COLUMN IF NOT EXISTS model_id TEXT NOT NULL DEFAULT ''`,
			`ALTER TABLE vec_artifacts ADD COLUMN IF NOT EXISTS layer TEXT NOT NULL DEFAULT ''`,
		} {
			if _, err := db.ExecContext(ctx, s); err != nil {
				_ = db.Close()
				return nil, fmt.Errorf("pgvector schema: %w (statement: %s)", err, s)
			}
		}
	}
	return p, nil
}

// OpenSQLiteVecForKeys opens the sqlite-vec index in the file at path for
// the key migrations alone, as OpenPgVectorForKeys does for pgvector: it
// creates no table and no transitional index, and on a file that holds
// vec_index it adds the columns the schema setup adds.
//
// Spec: §13.4 (Key migrations)
func OpenSQLiteVecForKeys(path string) (*SQLiteVec, error) {
	registerDriver()
	db, err := sql.Open("sqlite3-with-vec", path+"?_txlock=immediate&_busy_timeout=5000")
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}
	db.SetMaxOpenConns(1)
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'vec_index'`).Scan(&n); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("%w: %v", ErrUnreachable, err)
	}
	if n > 0 {
		if err := addVecIndexColumns(db); err != nil {
			_ = db.Close()
			return nil, err
		}
	}
	return &SQLiteVec{db: db}, nil
}

// keyBatch is how many rows one backfill statement covers.
const keyBatch = 1000

// batches calls fn with consecutive slices of at most keyBatch items.
func batches[T any](items []T, fn func([]T) error) error {
	for start := 0; start < len(items); start += keyBatch {
		if err := fn(items[start:min(start+keyBatch, len(items))]); err != nil {
			return err
		}
	}
	return nil
}

// scanStrings reads one text column.
func scanStrings(rows *sql.Rows, err error) ([]string, error) {
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// scanRowKeys reads (layer, artifact_id, version) rows.
func scanRowKeys(rows *sql.Rows, err error) ([]RowKey, error) {
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []RowKey
	for rows.Next() {
		var k RowKey
		if err := rows.Scan(&k.Layer, &k.ArtifactID, &k.Version); err != nil {
			return nil, err
		}
		out = append(out, k)
	}
	return out, rows.Err()
}

// pgKeyTx is the vector-keys-1 transaction of pgvector.
type pgKeyTx struct {
	*sql.Tx
	// absent reports a database that holds no vec_artifacts, which a
	// migration-only open leaves as it is, so the part has nothing to change.
	absent bool
}

// BeginKeyPart begins a transaction that lifts the statement timeout, as the
// metadata store's parts do, and takes the advisory lock of vector-keys-1.
//
// Spec: §13.4 (Key migrations)
func (p *PgVector) BeginKeyPart(ctx context.Context) (KeyPartTx, error) {
	tx, err := p.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	for _, stmt := range []string{
		`SET LOCAL statement_timeout = 0`,
		`SELECT pg_advisory_xact_lock(hashtext('podium.migrate'), hashtext('vector-keys-1'))`,
	} {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			_ = tx.Rollback()
			return nil, err
		}
	}
	var absent bool
	if err := tx.QueryRowContext(ctx, `SELECT to_regclass('vec_artifacts') IS NULL`).Scan(&absent); err != nil {
		_ = tx.Rollback()
		return nil, err
	}
	return pgKeyTx{Tx: tx, absent: absent}, nil
}

// Tenants returns the tenants that hold a row.
func (t pgKeyTx) Tenants(ctx context.Context) ([]string, error) {
	if t.absent {
		return nil, nil
	}
	return scanStrings(t.QueryContext(ctx, `SELECT DISTINCT tenant_id FROM vec_artifacts ORDER BY tenant_id`))
}

// Rows returns the keys of the tenant's rows.
func (t pgKeyTx) Rows(ctx context.Context, tenantID string) ([]RowKey, error) {
	if t.absent {
		return nil, nil
	}
	return scanRowKeys(t.QueryContext(ctx, `SELECT layer, artifact_id, version FROM vec_artifacts WHERE tenant_id = $1`, tenantID))
}

// Backfill updates and deletes the rows with one statement per batch.
func (t pgKeyTx) Backfill(ctx context.Context, tenantID string, assign []LayerAssignment, drop []RowKey) error {
	err := batches(assign, func(batch []LayerAssignment) error {
		ids, vers, layers := make([]string, len(batch)), make([]string, len(batch)), make([]string, len(batch))
		for i, a := range batch {
			ids[i], vers[i], layers[i] = a.Row.ArtifactID, a.Row.Version, a.Layer
		}
		_, err := t.ExecContext(ctx, `
			UPDATE vec_artifacts v SET layer = x.layer
			FROM unnest($2::text[], $3::text[], $4::text[]) AS x(artifact_id, version, layer)
			WHERE v.tenant_id = $1 AND v.layer = '' AND v.artifact_id = x.artifact_id AND v.version = x.version`,
			tenantID, pq.Array(ids), pq.Array(vers), pq.Array(layers))
		return err
	})
	if err != nil {
		return err
	}
	return batches(drop, func(batch []RowKey) error {
		ids, vers, layers := make([]string, len(batch)), make([]string, len(batch)), make([]string, len(batch))
		for i, r := range batch {
			ids[i], vers[i], layers[i] = r.ArtifactID, r.Version, r.Layer
		}
		_, err := t.ExecContext(ctx, `
			DELETE FROM vec_artifacts v
			USING unnest($2::text[], $3::text[], $4::text[]) AS x(artifact_id, version, layer)
			WHERE v.tenant_id = $1 AND v.layer = x.layer AND v.artifact_id = x.artifact_id AND v.version = x.version`,
			tenantID, pq.Array(ids), pq.Array(vers), pq.Array(layers))
		return err
	})
}

// pgVecKeyChange names the change of the key of vec_artifacts.
const pgVecKeyChange = "vec_artifacts key"

// KeyChanges compares the key of vec_artifacts, read from pg_constraint, with
// the per-layer key.
func (t pgKeyTx) KeyChanges(ctx context.Context) ([]string, error) {
	if t.absent {
		return nil, nil
	}
	_, cols, err := t.primaryKey(ctx)
	if err != nil {
		return nil, err
	}
	if slices.Equal(cols, pgVecKey) {
		return nil, nil
	}
	return []string{pgVecKeyChange}, nil
}

// TransitionalIndex reports whether vec_artifacts holds the transitional
// index.
//
// Spec: §13.4 (Key migrations)
func (t pgKeyTx) TransitionalIndex(ctx context.Context) (bool, error) {
	if t.absent {
		return false, nil
	}
	var index bool
	err := t.QueryRowContext(ctx, `SELECT to_regclass($1) IS NOT NULL`, pgVecTransitionalIndex).Scan(&index)
	return index, err
}

// DropTransitionalIndex drops the transitional index of vec_artifacts.
//
// Spec: §13.4 (Key migrations)
func (t pgKeyTx) DropTransitionalIndex(ctx context.Context) error {
	if t.absent {
		return nil
	}
	_, err := t.ExecContext(ctx, `DROP INDEX IF EXISTS `+pgVecTransitionalIndex)
	return err
}

// primaryKey returns the name and the columns, in key order, of the key of
// vec_artifacts.
func (t pgKeyTx) primaryKey(ctx context.Context) (string, []string, error) {
	var name string
	var cols []string
	err := t.QueryRowContext(ctx, `
		SELECT c.conname, array_agg(a.attname::text ORDER BY k.ord)
		FROM pg_constraint c
		CROSS JOIN LATERAL unnest(c.conkey) WITH ORDINALITY AS k(attnum, ord)
		JOIN pg_attribute a ON a.attrelid = c.conrelid AND a.attnum = k.attnum
		WHERE c.contype = 'p' AND c.conrelid = to_regclass('vec_artifacts')
		GROUP BY c.conname`).Scan(&name, pq.Array(&cols))
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil, nil
	}
	return name, cols, err
}

// RebuildKey replaces the key in place, so the table's privileges and the
// objects that depend on it stay, and creates the transitional index when
// changes names it. The constraint name is read rather than assumed to be
// vec_artifacts_pkey.
func (t pgKeyTx) RebuildKey(ctx context.Context, changes []string) error {
	for _, c := range changes {
		var stmt string
		switch c {
		case pgVecKeyChange:
			name, _, err := t.primaryKey(ctx)
			if err != nil {
				return err
			}
			stmt = `ALTER TABLE vec_artifacts ADD PRIMARY KEY (tenant_id, layer, artifact_id, version)`
			if name != "" {
				stmt = `ALTER TABLE vec_artifacts DROP CONSTRAINT ` + pq.QuoteIdentifier(name) + `, ADD PRIMARY KEY (tenant_id, layer, artifact_id, version)`
			}
		case ChangeTransitionalIndex:
			stmt = pgVecTransitionalIndexStmt
		default:
			// KeyChanges names only the changes of this switch, so a change it
			// does not know is a programming error.
			return fmt.Errorf("vector.pgvector: unknown key change %q", c)
		}
		if _, err := t.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("%s: %w", c, err)
		}
	}
	return nil
}

// sqliteKeyTx is the vector-keys-1 transaction of sqlite-vec.
type sqliteKeyTx struct {
	*sql.Tx
	// absent reports a file that holds no vec_index.
	absent bool
}

// BeginKeyPart begins a transaction. A file-backed database begins it as an
// immediate transaction under the busy timeout of the database's DSN, so a
// second run waits for the first and then finds the part's work done.
//
// Spec: §13.4 (Key migrations)
func (v *SQLiteVec) BeginKeyPart(ctx context.Context) (KeyPartTx, error) {
	tx, err := v.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'vec_index'`).Scan(&n); err != nil {
		_ = tx.Rollback()
		return nil, err
	}
	return sqliteKeyTx{Tx: tx, absent: n == 0}, nil
}

// Tenants returns the tenants that hold a row.
func (t sqliteKeyTx) Tenants(ctx context.Context) ([]string, error) {
	if t.absent {
		return nil, nil
	}
	return scanStrings(t.QueryContext(ctx, `SELECT DISTINCT tenant_id FROM vec_index ORDER BY tenant_id`))
}

// Rows returns the keys of the tenant's rows.
func (t sqliteKeyTx) Rows(ctx context.Context, tenantID string) ([]RowKey, error) {
	if t.absent {
		return nil, nil
	}
	return scanRowKeys(t.QueryContext(ctx, `SELECT layer, artifact_id, version FROM vec_index WHERE tenant_id = ?`, tenantID))
}

// Backfill updates each assigned row and deletes each dropped row with its
// vec0 row, through prepared statements.
func (t sqliteKeyTx) Backfill(ctx context.Context, tenantID string, assign []LayerAssignment, drop []RowKey) error {
	for _, a := range assign {
		if _, err := t.ExecContext(ctx, `UPDATE vec_index SET layer = ?
			WHERE tenant_id = ? AND layer = '' AND artifact_id = ? AND version = ?`,
			a.Layer, tenantID, a.Row.ArtifactID, a.Row.Version); err != nil {
			return err
		}
	}
	for _, r := range drop {
		args := []any{tenantID, r.Layer, r.ArtifactID, r.Version}
		if _, err := t.ExecContext(ctx, `DELETE FROM vec_artifacts WHERE rowid IN (
			SELECT rowid FROM vec_index WHERE tenant_id = ? AND layer = ? AND artifact_id = ? AND version = ?)`, args...); err != nil {
			return err
		}
		if _, err := t.ExecContext(ctx, `DELETE FROM vec_index
			WHERE tenant_id = ? AND layer = ? AND artifact_id = ? AND version = ?`, args...); err != nil {
			return err
		}
	}
	return nil
}

// sqliteVecKeyChange names the rebuild of vec_index with the per-layer key.
const sqliteVecKeyChange = "vec_index key"

// sqliteVecKey is the key of vec_index in the per-layer form.
var sqliteVecKey = []string{"tenant_id", "layer", "artifact_id", "version"}

// KeyChanges compares the key of vec_index with the per-layer key.
func (t sqliteKeyTx) KeyChanges(ctx context.Context) ([]string, error) {
	if t.absent {
		return nil, nil
	}
	var key string
	if err := t.QueryRowContext(ctx, `SELECT COALESCE(group_concat(name, ','), '') FROM
			(SELECT name FROM pragma_table_info('vec_index') WHERE pk > 0 ORDER BY pk)`).Scan(&key); err != nil {
		return nil, err
	}
	if key == strings.Join(sqliteVecKey, ",") {
		return nil, nil
	}
	return []string{sqliteVecKeyChange}, nil
}

// TransitionalIndex reports whether vec_index holds the transitional index.
//
// Spec: §13.4 (Key migrations)
func (t sqliteKeyTx) TransitionalIndex(ctx context.Context) (bool, error) {
	if t.absent {
		return false, nil
	}
	var n int
	err := t.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND name = ?`, sqliteVecTransitionalIndex).Scan(&n)
	return n > 0, err
}

// DropTransitionalIndex drops the transitional index of vec_index.
//
// Spec: §13.4 (Key migrations)
func (t sqliteKeyTx) DropTransitionalIndex(ctx context.Context) error {
	if t.absent {
		return nil
	}
	_, err := t.ExecContext(ctx, `DROP INDEX IF EXISTS `+sqliteVecTransitionalIndex)
	return err
}

// RebuildKey rebuilds vec_index with the per-layer key (create, copy, drop,
// rename, and index again), which SQLite needs because it cannot change a
// table's key in place, and creates the transitional index when changes names
// it. The vec0 rows keep their rowids, so the copy keeps every mapping.
func (t sqliteKeyTx) RebuildKey(ctx context.Context, changes []string) error {
	for _, c := range changes {
		var stmts []string
		switch c {
		case sqliteVecKeyChange:
			stmts = []string{
				sqliteVecIndexTable("vec_index_vk1"),
				`INSERT INTO vec_index_vk1 (tenant_id, artifact_id, version, rowid, model_id, layer)
					SELECT tenant_id, artifact_id, version, rowid, model_id, layer FROM vec_index`,
				`DROP TABLE vec_index`,
				`ALTER TABLE vec_index_vk1 RENAME TO vec_index`,
				`CREATE INDEX IF NOT EXISTS idx_vec_index_rowid ON vec_index(rowid)`,
			}
		case ChangeTransitionalIndex:
			stmts = []string{sqliteVecTransitionalIndexStmt}
		default:
			// KeyChanges names only the changes of this switch, so a change it
			// does not know is a programming error.
			return fmt.Errorf("vector.sqlite-vec: unknown key change %q", c)
		}
		for _, stmt := range stmts {
			if _, err := t.ExecContext(ctx, stmt); err != nil {
				return fmt.Errorf("%s: %w", c, err)
			}
		}
	}
	return nil
}
