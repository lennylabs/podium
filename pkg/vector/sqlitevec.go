package vector

import (
	"context"
	"database/sql"
	"encoding/binary"
	"fmt"
	"math"
	"strings"
	"sync"

	sqlite_vec "github.com/asg017/sqlite-vec-go-bindings/cgo"
	"github.com/mattn/go-sqlite3"
)

// SQLiteVec stores embeddings in SQLite via the sqlite-vec
// extension. The default backend for §13.10 standalone deployments;
// collocates with the metadata store so a single SQLite file holds
// manifests + vectors.
//
// The sqlite-vec extension is loaded automatically on each
// connection via a sql.Register-time callback. Operators do not need
// to install the extension separately; the cgo bindings statically
// link the C code.
type SQLiteVec struct {
	db  *sql.DB
	dim int
}

// SQLiteVecConfig is the constructor input.
type SQLiteVecConfig struct {
	// Path is the SQLite file path; ":memory:" for in-memory.
	Path string
	// Dimensions is the embedding vector size.
	Dimensions int
}

// driverRegister wraps the package-level call so we only register
// the extension-loading driver once.
var driverOnce sync.Once

// registerDriver registers a sqlite3 driver flavor that loads
// sqlite-vec on every connection. Idempotent across calls.
func registerDriver() {
	driverOnce.Do(func() {
		sqlite_vec.Auto()
		sql.Register("sqlite3-with-vec", &sqlite3.SQLiteDriver{
			ConnectHook: func(conn *sqlite3.SQLiteConn) error {
				// Auto() above registered the extension via the
				// global SQLite extension API; ConnectHook is here
				// for symmetry and future per-connection setup.
				_ = conn
				return nil
			},
		})
	})
}

// OpenSQLiteVec opens (or creates) a SQLite database at cfg.Path,
// loads sqlite-vec, and creates the vec_artifacts virtual table at
// the configured dimension.
func OpenSQLiteVec(cfg SQLiteVecConfig) (*SQLiteVec, error) {
	if cfg.Dimensions <= 0 {
		return nil, fmt.Errorf("vector.sqlite-vec: Dimensions must be > 0")
	}
	registerDriver()
	dsn := cfg.Path
	if dsn == "" {
		dsn = ":memory:"
	}
	// The backend shares its file with the SQLite metadata store, and its
	// transactions read before they write, so each starts with BEGIN
	// IMMEDIATE and waits for the store's writer under the busy timeout
	// rather than failing its lock upgrade at once.
	if dsn != ":memory:" {
		sep := "?"
		if strings.Contains(dsn, "?") {
			sep = "&"
		}
		dsn += sep + "_txlock=immediate"
	}
	db, err := sql.Open("sqlite3-with-vec", dsn)
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}
	// Single connection is fine for sqlite; multiple writers
	// serialize through the file lock anyway.
	db.SetMaxOpenConns(1)
	if err := db.Ping(); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("%w: %v", ErrUnreachable, err)
	}
	v := &SQLiteVec{db: db, dim: cfg.Dimensions}
	if err := v.applySchema(); err != nil {
		_ = db.Close()
		return nil, err
	}
	return v, nil
}

// sqliteVecTransitionalIndex names the transitional unique index over tenant,
// artifact, and version of vec_index, which the vector-keys-1 key part adds
// with the per-layer key while layer-copies-1 is not recorded and which
// layer-copies-1 drops.
//
// Spec: §13.4 (Key migrations)
const sqliteVecTransitionalIndex = "uq_vec_index_artifact_version"

// sqliteVecTransitionalIndexStmt creates the transitional index of vec_index.
const sqliteVecTransitionalIndexStmt = `CREATE UNIQUE INDEX IF NOT EXISTS ` + sqliteVecTransitionalIndex + `
			ON vec_index(tenant_id, artifact_id, version)`

// sqliteVecIndexTable creates the row-key table named name with the per-layer
// key. vec0 keys its rows by an opaque rowid and holds no compound key, so
// this table maps each row's key to its rowid.
//
// Spec: §4.7 (Vector keys)
func sqliteVecIndexTable(name string) string {
	return `CREATE TABLE IF NOT EXISTS ` + name + ` (
			tenant_id TEXT NOT NULL,
			artifact_id TEXT NOT NULL,
			version TEXT NOT NULL,
			rowid INTEGER NOT NULL,
			model_id TEXT NOT NULL DEFAULT '',
			layer TEXT NOT NULL DEFAULT '',
			PRIMARY KEY (tenant_id, layer, artifact_id, version)
		)`
}

func (v *SQLiteVec) applySchema() error {
	stmts := []string{
		// vec0 is sqlite-vec's virtual-table module. The float32
		// embedding column is keyed by an opaque rowid; we maintain
		// our own (tenant, id, version) → rowid mapping in a
		// companion table because vec0 doesn't support compound PKs.
		fmt.Sprintf(`CREATE VIRTUAL TABLE IF NOT EXISTS vec_artifacts USING vec0(
			embedding float[%d]
		)`, v.dim),
		// A table the setup creates has the per-layer key; one in the form
		// of an earlier release keeps its key, which the §13.4 vector-keys-1
		// migration rebuilds.
		sqliteVecIndexTable("vec_index"),
		`CREATE INDEX IF NOT EXISTS idx_vec_index_rowid
			ON vec_index(rowid)`,
		// The setup creates no transitional index: once layer-copies-1
		// dropped it and copies stored their vectors, the unique index
		// could not be built and every open would fail (§13.4).
	}
	for _, s := range stmts {
		if _, err := v.db.Exec(s); err != nil {
			return fmt.Errorf("sqlite-vec schema: %w (statement: %s)", err, s)
		}
	}
	return addVecIndexColumns(v.db)
}

// addVecIndexColumns adds model_id, which §4.7 model versioning needs, and
// layer, which the §4.7 layer filter needs, to a vec_index created before the
// column existed. SQLite has no ADD COLUMN IF NOT EXISTS, so it ignores the
// duplicate-column error on an already-migrated database. A row written
// before layer existed keeps the empty layer, which no layer filter matches
// and the vector-keys-1 migration fills.
func addVecIndexColumns(db *sql.DB) error {
	for _, col := range []string{"model_id", "layer"} {
		if _, err := db.Exec(`ALTER TABLE vec_index ADD COLUMN ` + col + ` TEXT NOT NULL DEFAULT ''`); err != nil &&
			!strings.Contains(err.Error(), "duplicate column name") {
			return fmt.Errorf("sqlite-vec schema: add %s: %w", col, err)
		}
	}
	return nil
}

// ID returns "sqlite-vec".
func (*SQLiteVec) ID() string { return "sqlite-vec" }

// sqliteVecMaxK bounds the KNN candidate count a query asks the vec0 table
// for. A query returns at most this many rows whatever its topK, so a larger
// topK would come back short and read as an index with no further rows.
const sqliteVecMaxK = 1000

// MaxQueryRows returns sqliteVecMaxK, the most rows one query can return.
//
// Spec: §7.3.1
func (*SQLiteVec) MaxQueryRows() int { return sqliteVecMaxK }

// Dimensions returns the configured dimension.
func (v *SQLiteVec) Dimensions() int { return v.dim }

// Put upserts the embedding and records the row's layer. The model tag of
// an existing row is left as it is. Atomic per artifact.
func (v *SQLiteVec) Put(ctx context.Context, tenantID, layerID, artifactID, version string, vec []float32) error {
	return v.upsert(ctx, tenantID, layerID, artifactID, version, vec, nil)
}

// upsert writes one row in a transaction: it looks up an existing rowid for
// the (tenant, layer, id, version) key and updates the vec0 row and the index
// row in place, or inserts a fresh vec0 row and records the assigned rowid. A
// nil modelID leaves the model tag of an existing row unchanged and writes
// the empty tag on a new one. While the transitional index stands, a row of
// another layer at the same artifact version refuses the insert, so the write
// never replaces another layer's vector (§4.7).
func (v *SQLiteVec) upsert(ctx context.Context, tenantID, layerID, artifactID, version string, vec []float32, modelID *string) error {
	if tenantID == "" || artifactID == "" || version == "" {
		return ErrInvalidArgument
	}
	if err := validateDim(vec, v.dim); err != nil {
		return err
	}
	blob := serialize(vec)
	tx, err := v.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	row := tx.QueryRowContext(ctx, `
		SELECT rowid FROM vec_index
		WHERE tenant_id = ? AND layer = ? AND artifact_id = ? AND version = ?`,
		tenantID, layerID, artifactID, version)
	var rowid int64
	switch err := row.Scan(&rowid); err {
	case nil:
		if _, err := tx.ExecContext(ctx, `UPDATE vec_artifacts SET embedding = ? WHERE rowid = ?`, blob, rowid); err != nil {
			return err
		}
		// A NULL model argument keeps the row's model tag.
		if _, err := tx.ExecContext(ctx, `UPDATE vec_index SET model_id = COALESCE(?, model_id) WHERE rowid = ?`,
			modelID, rowid); err != nil {
			return err
		}
	case sql.ErrNoRows:
		res, err := tx.ExecContext(ctx, `INSERT INTO vec_artifacts (embedding) VALUES (?)`, blob)
		if err != nil {
			return err
		}
		newRowid, err := res.LastInsertId()
		if err != nil {
			return err
		}
		model := ""
		if modelID != nil {
			model = *modelID
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO vec_index (tenant_id, artifact_id, version, rowid, model_id, layer)
			VALUES (?, ?, ?, ?, ?, ?)`,
			tenantID, artifactID, version, newRowid, model, layerID); err != nil {
			return err
		}
	default:
		return err
	}
	return tx.Commit()
}

// knnQuery returns the KNN query over vec_artifacts, which takes the query
// vector as its first argument and the tenant as its second, followed by the
// arguments of where, a further condition on vec_index columns. The candidate
// rows are named to the vec0 table through `rowid IN (...)`, so sqlite-vec
// selects the k nearest among the tenant's rows that pass the condition rather
// than among every row of the table: a row of another tenant or of a layer
// outside the filter never takes the place of a row the caller may read.
//
// The KNN runs in a MATERIALIZED common table expression because SQLite
// otherwise flattens a FROM-clause subquery into the join, puts vec_index in
// the outer loop, and runs a full KNN scan once per tenant row: with a few
// thousand vectors one query then takes seconds where the materialized KNN
// takes milliseconds.
//
// Spec: §4.7
func knnQuery(k int, where string) string {
	return fmt.Sprintf(`
		WITH va AS MATERIALIZED (
			SELECT rowid, distance FROM vec_artifacts
			WHERE embedding MATCH ? AND k = %d
			  AND rowid IN (SELECT rowid FROM vec_index WHERE tenant_id = ?%s)
		)
		SELECT vi.artifact_id, vi.version, vi.layer, va.distance
		FROM va
		JOIN vec_index vi ON vi.rowid = va.rowid
		ORDER BY va.distance ASC`, k, where)
}

// layerCondition returns the vec_index condition and its arguments for
// filter: none for AnyLayer, and `layer IN (...)` otherwise.
func layerCondition(filter Filter) (string, []any) {
	ids, restricted := filter.LayerIDs()
	if !restricted {
		return "", nil
	}
	args := make([]any, len(ids))
	for i, id := range ids {
		args[i] = id
	}
	return ` AND layer IN (?` + strings.Repeat(`, ?`, len(ids)-1) + `)`, args
}

// Query returns the topK nearest rows of the tenant that filter matches.
// sqlite-vec's MATCH operator with its `k` parameter selects the top K among
// the rows the tenant and filter admit.
func (v *SQLiteVec) Query(ctx context.Context, tenantID string, vec []float32, topK int, filter Filter) ([]Match, error) {
	return v.QueryModel(ctx, tenantID, vec, topK, "", filter)
}

// PutModel upserts the embedding and tags the index row with modelID (§4.7
// model versioning). The fixed vec0 dimension is enforced as for Put; a genuine
// dimension change still requires a full reembed into a fresh store.
func (v *SQLiteVec) PutModel(ctx context.Context, tenantID, layerID, artifactID, version string, vec []float32, modelID string) error {
	return v.upsert(ctx, tenantID, layerID, artifactID, version, vec, &modelID)
}

// QueryModel runs the KNN query restricted to the rows filter matches whose
// model_id is modelID or empty, so a query during a model switch never scores
// the stale model's rows. An empty modelID places no model restriction. A topK
// above sqliteVecMaxK returns at most sqliteVecMaxK rows.
func (v *SQLiteVec) QueryModel(ctx context.Context, tenantID string, vec []float32, topK int, modelID string, filter Filter) ([]Match, error) {
	if tenantID == "" || topK < 1 {
		return nil, ErrInvalidArgument
	}
	if err := validateDim(vec, v.dim); err != nil {
		return nil, err
	}
	if filter.MatchesNone() {
		return nil, nil
	}
	where, args := layerCondition(filter)
	args = append([]any{serialize(vec), tenantID}, args...)
	if modelID != "" {
		where += ` AND (model_id = ? OR model_id = '')`
		args = append(args, modelID)
	}
	rows, err := v.db.QueryContext(ctx, knnQuery(min(topK, sqliteVecMaxK), where), args...)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUnreachable, err)
	}
	defer func() { _ = rows.Close() }()
	var out []Match
	for rows.Next() {
		var m Match
		var dist float64
		if err := rows.Scan(&m.ArtifactID, &m.Version, &m.Layer, &dist); err != nil {
			return nil, err
		}
		m.Distance = float32(dist)
		out = append(out, m)
	}
	return out, rows.Err()
}

// PurgeModelExcept deletes index rows (and their vec0 rows) whose model_id
// differs from modelID. An empty modelID purges nothing.
func (v *SQLiteVec) PurgeModelExcept(ctx context.Context, tenantID, modelID string) (int, error) {
	if modelID == "" {
		return 0, nil
	}
	tx, err := v.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	rows, err := tx.QueryContext(ctx, `
		SELECT rowid FROM vec_index WHERE tenant_id = ? AND model_id <> ?`,
		tenantID, modelID)
	if err != nil {
		return 0, err
	}
	var rowids []int64
	for rows.Next() {
		var r int64
		if err := rows.Scan(&r); err != nil {
			_ = rows.Close()
			return 0, err
		}
		rowids = append(rowids, r)
	}
	_ = rows.Close()
	for _, r := range rowids {
		if _, err := tx.ExecContext(ctx, `DELETE FROM vec_artifacts WHERE rowid = ?`, r); err != nil {
			return 0, err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM vec_index WHERE rowid = ?`, r); err != nil {
			return 0, err
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return len(rowids), nil
}

// Delete removes the (tenant, layer, id, version) row from both the index
// and the vec0 table.
func (v *SQLiteVec) Delete(ctx context.Context, tenantID, layerID, artifactID, version string) error {
	tx, err := v.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	row := tx.QueryRowContext(ctx, `
		SELECT rowid FROM vec_index
		WHERE tenant_id = ? AND layer = ? AND artifact_id = ? AND version = ?`,
		tenantID, layerID, artifactID, version)
	var rowid int64
	if err := row.Scan(&rowid); err != nil {
		if err == sql.ErrNoRows {
			return tx.Commit()
		}
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM vec_artifacts WHERE rowid = ?`, rowid); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
		DELETE FROM vec_index WHERE rowid = ?`, rowid); err != nil {
		return err
	}
	return tx.Commit()
}

// DeleteLayer removes every index row of the tenant written for layerID and
// its vec0 row, in one transaction.
//
// Spec: §8.4
func (v *SQLiteVec) DeleteLayer(ctx context.Context, tenantID, layerID string) error {
	if tenantID == "" || layerID == "" {
		return ErrInvalidArgument
	}
	tx, err := v.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `
		DELETE FROM vec_artifacts WHERE rowid IN (
			SELECT rowid FROM vec_index WHERE tenant_id = ? AND layer = ?)`,
		tenantID, layerID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
		DELETE FROM vec_index WHERE tenant_id = ? AND layer = ?`,
		tenantID, layerID); err != nil {
		return err
	}
	return tx.Commit()
}

// Close releases the underlying connection.
func (v *SQLiteVec) Close() error { return v.db.Close() }

// DB returns the underlying *sql.DB; tests use it for setup/teardown.
func (v *SQLiteVec) DB() *sql.DB { return v.db }

// serialize encodes a float32 slice as little-endian bytes, the form
// sqlite-vec's MATCH operator and INSERT path expect.
func serialize(vec []float32) []byte {
	buf := make([]byte, len(vec)*4)
	for i, f := range vec {
		binary.LittleEndian.PutUint32(buf[i*4:], math.Float32bits(f))
	}
	return buf
}

// quiet unused-import warning when sqlite-vec is conditionally
// excluded by future build tags.
var _ = strings.TrimSpace
