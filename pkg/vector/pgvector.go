package vector

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/lib/pq"

	"github.com/lennylabs/podium/pkg/outbound"
)

// PgVector stores embeddings in Postgres via the pgvector extension.
// The default backend for the §13.10 standard deployment; collocates
// with the metadata store so a single Postgres instance handles
// manifests + vectors.
type PgVector struct {
	db  *sql.DB
	dim int
}

// PgVectorConfig is the constructor input.
type PgVectorConfig struct {
	// DSN is the lib/pq connection string.
	DSN string
	// Dimensions is the embedding vector size; the schema is
	// created at this dimension on first connect. Switching
	// dimensions requires a full `podium admin reembed` pass and a
	// schema rebuild.
	Dimensions int
	// SetupTimeout bounds the schema setup at open, including the wait for
	// another process that holds the setup lock. Zero selects
	// DefaultPgVectorSetupTimeout.
	SetupTimeout time.Duration
}

// OpenPgVector dials Postgres, ensures the `vector` extension is
// installed (CREATE EXTENSION IF NOT EXISTS vector), and creates
// the vec_artifacts table at the configured dimension.
func OpenPgVector(cfg PgVectorConfig) (*PgVector, error) {
	if cfg.Dimensions <= 0 {
		return nil, fmt.Errorf("vector.pgvector: Dimensions must be > 0")
	}
	timeout := cfg.SetupTimeout
	if timeout <= 0 {
		timeout = DefaultPgVectorSetupTimeout
	}
	// The connection and the schema setup run under one deadline, so a
	// database that does not answer fails the open by the deadline rather
	// than at the operating system's TCP timeout.
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	db, err := openPostgres(cfg.DSN, timeout)
	if err != nil {
		return nil, err
	}
	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("%w: %v", ErrUnreachable, err)
	}
	p := &PgVector{db: db, dim: cfg.Dimensions}
	if err := p.applySchema(ctx); err != nil {
		_ = db.Close()
		return nil, err
	}
	return p, nil
}

// openPostgres opens the database at dsn with the establishment of each
// connection, the TCP connection and the startup handshake, bounded by
// connectTimeout when the DSN sets no connect_timeout. lib/pq does not
// watch the context during the handshake, so a server that accepts the
// connection and never answers would otherwise hold the open until the
// operating system's TCP timeout.
func openPostgres(dsn string, connectTimeout time.Duration) (*sql.DB, error) {
	cfg, err := pq.NewConfig(dsn)
	if err != nil {
		return nil, fmt.Errorf("open postgres: %w", err)
	}
	if cfg.ConnectTimeout <= 0 {
		cfg.ConnectTimeout = connectTimeout
	}
	c, err := outbound.Default().PostgresConnector(cfg)
	if err != nil {
		return nil, fmt.Errorf("open postgres: %w", err)
	}
	return sql.OpenDB(c), nil
}

// DefaultPgVectorSetupTimeout bounds the pgvector schema setup at open when
// the configuration sets no bound. A process that waits longer for another
// process's setup fails to open rather than hang the start.
const DefaultPgVectorSetupTimeout = 60 * time.Second

// pgVecTransitionalIndex names the transitional unique index over tenant,
// artifact, and version of vec_artifacts. The vector-keys-1 key part adds it
// with the per-layer key of a table in an earlier form while layer-copies-1 is
// not recorded, and layer-copies-1 drops it, after which two layers' copies
// of one artifact version each hold a vector.
//
// Spec: §13.4 (Key migrations)
const pgVecTransitionalIndex = "uq_vec_artifacts_artifact_version"

// pgVecKey is the key of vec_artifacts in the per-layer form.
var pgVecKey = []string{"tenant_id", "layer", "artifact_id", "version"}

// applySchema runs the idempotent setup. CREATE EXTENSION requires
// superuser or membership in pg_create_extension; managed Postgres
// services (RDS, Cloud SQL, Aurora) all support pgvector via either
// of those paths.
//
// The setup runs on one connection under a session advisory lock on a key of
// its own: two processes that create the extension or the table at once race
// on the catalog, and Postgres refuses one of them with a unique violation of
// pg_type_typname_nsp_index, so two registries starting on a new database
// would fail one start. The second process waits, up to the deadline of
// ctx, and finds everything in place. The key differs from the metadata store's public setup lock, so a
// registry whose vectors share that database takes the two in turn.
//
// A table that the setup creates has the per-layer key and no transitional
// index. A table in the form of an earlier release keeps its key, which the
// §13.4 vector-keys-1 migration changes; the setup only adds its columns. The
// setup never creates the transitional index: once layer-copies-1 dropped it
// and two layers stored vectors of one artifact version, the unique index
// could not be built, and every open would fail.
//
// Spec: §4.7, §13.4 (Key migrations)
func (p *PgVector) applySchema(ctx context.Context) error {
	conn, err := p.db.Conn(ctx)
	if err != nil {
		return fmt.Errorf("pgvector schema: %w", err)
	}
	defer func() { _ = conn.Close() }()
	if _, err := conn.ExecContext(ctx, `SELECT pg_advisory_lock(hashtext('podium.provision'), hashtext('vec_artifacts'))`); err != nil {
		return fmt.Errorf("pgvector schema: lock the setup: %w", err)
	}
	defer func() {
		_, _ = conn.ExecContext(context.WithoutCancel(ctx), `SELECT pg_advisory_unlock(hashtext('podium.provision'), hashtext('vec_artifacts'))`)
	}()
	stmts := []string{
		`CREATE EXTENSION IF NOT EXISTS vector`,
		fmt.Sprintf(`CREATE TABLE IF NOT EXISTS vec_artifacts (
			tenant_id TEXT NOT NULL,
			artifact_id TEXT NOT NULL,
			version TEXT NOT NULL,
			embedding vector(%d) NOT NULL,
			model_id TEXT NOT NULL DEFAULT '',
			layer TEXT NOT NULL DEFAULT '',
			PRIMARY KEY (tenant_id, layer, artifact_id, version)
		)`, p.dim),
		`CREATE INDEX IF NOT EXISTS idx_vec_artifacts_tenant
			ON vec_artifacts(tenant_id)`,
		// §4.7 model versioning: tag each row with the embedding model. ADD
		// COLUMN IF NOT EXISTS migrates a table created before this column.
		`ALTER TABLE vec_artifacts ADD COLUMN IF NOT EXISTS model_id TEXT NOT NULL DEFAULT ''`,
		// §4.7 layer filter: the layer each row belongs to, which a query
		// restricts to the caller's visible layers. A row written before this
		// column existed keeps the empty layer, which no layer filter matches
		// and the vector-keys-1 migration fills.
		`ALTER TABLE vec_artifacts ADD COLUMN IF NOT EXISTS layer TEXT NOT NULL DEFAULT ''`,
		`CREATE INDEX IF NOT EXISTS idx_vec_artifacts_tenant_layer
			ON vec_artifacts(tenant_id, layer)`,
	}
	for _, s := range stmts {
		if _, err := conn.ExecContext(ctx, s); err != nil {
			return fmt.Errorf("pgvector schema: %w (statement: %s)", err, s)
		}
	}
	return nil
}

// pgVecTransitionalIndexStmt creates the transitional index of vec_artifacts.
const pgVecTransitionalIndexStmt = `CREATE UNIQUE INDEX IF NOT EXISTS ` + pgVecTransitionalIndex + `
			ON vec_artifacts(tenant_id, artifact_id, version)`

// ID returns "pgvector".
func (*PgVector) ID() string { return "pgvector" }

// MaxQueryRows returns 0: a query is an exact ORDER BY over the tenant's rows
// with no approximate index, so its LIMIT returns any topK.
func (*PgVector) MaxQueryRows() int { return 0 }

// Dimensions returns the configured dimension.
func (p *PgVector) Dimensions() int { return p.dim }

// Put upserts the embedding of the (tenant, layer, id, version) row. Atomic
// per row via ON CONFLICT on the per-layer key; the model tag of an existing
// row is left as it is. While the transitional index stands, a row of another
// layer at the same artifact version refuses the write with a unique
// violation, so the write never replaces another layer's vector (§4.7).
func (p *PgVector) Put(ctx context.Context, tenantID, layerID, artifactID, version string, vec []float32) error {
	if tenantID == "" || artifactID == "" || version == "" {
		return ErrInvalidArgument
	}
	if err := validateDim(vec, p.dim); err != nil {
		return err
	}
	_, err := p.db.ExecContext(ctx, `
		INSERT INTO vec_artifacts (tenant_id, artifact_id, version, embedding, layer)
		VALUES ($1, $2, $3, $4::vector, $5)
		ON CONFLICT (tenant_id, layer, artifact_id, version) DO UPDATE
			SET embedding = EXCLUDED.embedding`,
		tenantID, artifactID, version, vecLiteral(vec), layerID)
	return err
}

// Query returns the topK nearest neighbours by cosine distance among the
// tenant's rows that filter matches. pgvector's `<=>` operator is cosine
// distance; the WHERE clause applies the filter before the ORDER BY selects
// the top K.
func (p *PgVector) Query(ctx context.Context, tenantID string, vec []float32, topK int, filter Filter) ([]Match, error) {
	return p.QueryModel(ctx, tenantID, vec, topK, "", filter)
}

// PutModel upserts the embedding tagged with modelID (§4.7 model versioning).
func (p *PgVector) PutModel(ctx context.Context, tenantID, layerID, artifactID, version string, vec []float32, modelID string) error {
	if tenantID == "" || artifactID == "" || version == "" {
		return ErrInvalidArgument
	}
	if err := validateDim(vec, p.dim); err != nil {
		return err
	}
	_, err := p.db.ExecContext(ctx, `
		INSERT INTO vec_artifacts (tenant_id, artifact_id, version, embedding, model_id, layer)
		VALUES ($1, $2, $3, $4::vector, $5, $6)
		ON CONFLICT (tenant_id, layer, artifact_id, version) DO UPDATE
			SET embedding = EXCLUDED.embedding, model_id = EXCLUDED.model_id`,
		tenantID, artifactID, version, vecLiteral(vec), modelID, layerID)
	return err
}

// QueryModel returns the topK nearest rows that filter matches and whose
// model_id is modelID or empty, so a model switch never scores the stale
// model's vectors. An empty modelID places no model restriction.
func (p *PgVector) QueryModel(ctx context.Context, tenantID string, vec []float32, topK int, modelID string, filter Filter) ([]Match, error) {
	if tenantID == "" || topK < 1 {
		return nil, ErrInvalidArgument
	}
	if err := validateDim(vec, p.dim); err != nil {
		return nil, err
	}
	if filter.MatchesNone() {
		return nil, nil
	}
	q, args := pgQuery(vecLiteral(vec), tenantID, topK, modelID, filter)
	rows, err := p.db.QueryContext(ctx, q, args...)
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

// pgQuery builds the nearest-neighbour statement and its arguments: the
// tenant's rows, restricted to the layers filter names and to modelID (or
// untagged) rows when modelID is set, ordered by cosine distance and limited
// to topK.
//
// Spec: §4.7
func pgQuery(literal, tenantID string, topK int, modelID string, filter Filter) (string, []any) {
	q := `
		SELECT artifact_id, version, layer, embedding <=> $1::vector AS distance
		FROM vec_artifacts
		WHERE tenant_id = $2`
	args := []any{literal, tenantID}
	if ids, restricted := filter.LayerIDs(); restricted {
		args = append(args, pq.Array(ids))
		q += ` AND layer = ANY($` + strconv.Itoa(len(args)) + `)`
	}
	if modelID != "" {
		args = append(args, modelID)
		q += ` AND (model_id = $` + strconv.Itoa(len(args)) + ` OR model_id = '')`
	}
	args = append(args, topK)
	q += ` ORDER BY embedding <=> $1::vector ASC LIMIT $` + strconv.Itoa(len(args))
	return q, args
}

// PurgeModelExcept deletes rows whose model_id differs from modelID. An empty
// modelID purges nothing.
func (p *PgVector) PurgeModelExcept(ctx context.Context, tenantID, modelID string) (int, error) {
	if modelID == "" {
		return 0, nil
	}
	res, err := p.db.ExecContext(ctx, `
		DELETE FROM vec_artifacts WHERE tenant_id = $1 AND model_id <> $2`,
		tenantID, modelID)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}

// Delete removes the (tenant, layer, id, version) vector. Missing key is a
// no-op.
func (p *PgVector) Delete(ctx context.Context, tenantID, layerID, artifactID, version string) error {
	_, err := p.db.ExecContext(ctx, `
		DELETE FROM vec_artifacts
		WHERE tenant_id = $1 AND layer = $2 AND artifact_id = $3 AND version = $4`,
		tenantID, layerID, artifactID, version)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	return nil
}

// DeleteLayer removes every row of the tenant written for layerID.
//
// Spec: §8.4
func (p *PgVector) DeleteLayer(ctx context.Context, tenantID, layerID string) error {
	if tenantID == "" || layerID == "" {
		return ErrInvalidArgument
	}
	_, err := p.db.ExecContext(ctx, `
		DELETE FROM vec_artifacts WHERE tenant_id = $1 AND layer = $2`,
		tenantID, layerID)
	return err
}

// Close releases the connection pool.
func (p *PgVector) Close() error { return p.db.Close() }

// DB returns the underlying *sql.DB. Test fixtures use it to manage
// per-suite state (TRUNCATE between runs). Production callers should
// not need it.
func (p *PgVector) DB() *sql.DB { return p.db }

// vecLiteral renders a float32 slice as the pgvector text literal
// `'[1.0,2.0,3.0]'`. lib/pq accepts text-form vectors on the wire.
func vecLiteral(vec []float32) string {
	parts := make([]string, len(vec))
	for i, f := range vec {
		parts[i] = strconv.FormatFloat(float64(f), 'g', -1, 32)
	}
	return "[" + strings.Join(parts, ",") + "]"
}
