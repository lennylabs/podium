package store

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

// layerRowTables are the SQL tables whose rows a layer contributes and that
// follow the layer's lifecycle: each carries tenant_id, layer, and deleted_at,
// an unregister tombstones the layer's rows with the layer's stamp, a restore
// clears that stamp, and the purge deletes them.
//
// Spec: §8.4
var layerRowTables = []string{"manifests", "domains", "dependencies"}

// servedEdgeSQL is the predicate every dependency read applies: the edge is
// not tombstoned and its layer is not one the store holds soft-deleted. An
// edge an earlier release stored names no layer, so the layer arm passes it.
//
// Spec: §8.4, §4.7.3
var servedEdgeSQL = "deleted_at IS NULL AND " + layerNotUnregistered("dependencies")

// layerNotUnregistered returns the predicate that a row of table, which
// carries tenant_id and layer columns, belongs to no layer the store holds
// soft-deleted.
func layerNotUnregistered(table string) string {
	return `NOT EXISTS (
			SELECT 1 FROM layer_configs l
			WHERE l.tenant_id = ` + table + `.tenant_id AND l.id = ` + table + `.layer AND l.deleted_at IS NOT NULL)`
}

// removedArtifactRows are the tables whose rows a §7.3.1 removal of an
// artifact tombstones, each with the column that names the artifact: its
// versions, and the dependency edges those versions recorded.
//
// Spec: §7.3.1 (Removed artifacts), §8.4
var removedArtifactRows = []struct{ table, artifactColumn string }{
	{"manifests", "artifact_id"},
	{"dependencies", "from_artifact"},
}

// DataMigrationUnservedDomains names the one-time start pass over the
// DOMAIN.md records an earlier release left served.
//
// Spec: §8.4
const DataMigrationUnservedDomains = "unserved-layer-domains"

// UnservedRows names the rows of one table that TombstoneUnservedRows
// reaches.
type UnservedRows string

// The tables TombstoneUnservedRows reaches.
const (
	// UnservedManifestRows is the manifest rows.
	UnservedManifestRows UnservedRows = "manifests"
	// UnservedDomainRows is the DOMAIN.md records.
	UnservedDomainRows UnservedRows = "domains"
	// UnservedDependencyRows is the dependency edges. The pass first gives
	// each edge an earlier release stored with no layer the layer of a
	// stored version of its from artifact.
	UnservedDependencyRows UnservedRows = "dependencies"
)

// UnservedCount is what one TombstoneUnservedRows pass tombstoned.
type UnservedCount struct {
	// OnUnregisteredLayer counts the live rows of a layer the store holds
	// soft-deleted, stamped with the layer's unregister time.
	OnUnregisteredLayer int
	// WithoutLayer counts the live rows of a layer the store does not hold,
	// stamped with the pass's time.
	WithoutLayer int
	// LegacyLayered counts the edges that named no layer and took the layer
	// of a stored version of their from artifact.
	LegacyLayered int
	// LegacyDeleted counts the edges that named no layer and whose from
	// artifact has no stored version, which the pass deleted.
	LegacyDeleted int
}

// unservedTable maps an UnservedRows to its SQL table, refusing any other
// value so no caller-chosen string reaches a statement.
func unservedTable(rows UnservedRows) (string, error) {
	switch rows {
	case UnservedManifestRows, UnservedDomainRows, UnservedDependencyRows:
		return string(rows), nil
	}
	return "", fmt.Errorf("store: unknown row kind %q", rows)
}

// TombstoneUnservedRows tombstones the live rows of rows, across every
// tenant, that a layer the store holds soft-deleted contributed, with that
// layer's unregister time, and those of a layer the store does not hold,
// with at, in one transaction.
//
// Spec: §8.4
func (s *SQLite) TombstoneUnservedRows(ctx context.Context, rows UnservedRows, at time.Time) (UnservedCount, error) {
	table, err := unservedTable(rows)
	if err != nil {
		return UnservedCount{}, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return UnservedCount{}, err
	}
	defer func() { _ = tx.Rollback() }()
	out, err := tombstoneUnservedIn(ctx, tx, table, at.UTC().Format(time.RFC3339Nano), "?")
	if err != nil {
		return UnservedCount{}, err
	}
	return out, tx.Commit()
}

// TombstoneUnservedRows tombstones, in each tenant schema in its own
// transaction, the rows SQLite's TombstoneUnservedRows does.
//
// Spec: §8.4
func (p *Postgres) TombstoneUnservedRows(ctx context.Context, rows UnservedRows, at time.Time) (UnservedCount, error) {
	table, err := unservedTable(rows)
	if err != nil {
		return UnservedCount{}, err
	}
	idents, err := p.listOrgSchemas(ctx)
	if err != nil {
		return UnservedCount{}, err
	}
	var total UnservedCount
	for _, ident := range idents {
		n, err := p.tombstoneUnservedInSchema(ctx, ident, table, at.UTC())
		if err != nil {
			return total, err
		}
		total.OnUnregisteredLayer += n.OnUnregisteredLayer
		total.WithoutLayer += n.WithoutLayer
		total.LegacyLayered += n.LegacyLayered
		total.LegacyDeleted += n.LegacyDeleted
	}
	return total, nil
}

// tombstoneUnservedInSchema runs the pass in one org schema.
func (p *Postgres) tombstoneUnservedInSchema(ctx context.Context, ident, table string, at time.Time) (UnservedCount, error) {
	conn, err := p.db.Conn(ctx)
	if err != nil {
		return UnservedCount{}, err
	}
	defer func() { _ = conn.Close() }()
	if _, err := conn.ExecContext(ctx, `SET search_path TO `+ident+`, public`); err != nil {
		return UnservedCount{}, err
	}
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return UnservedCount{}, err
	}
	defer func() { _ = tx.Rollback() }()
	out, err := tombstoneUnservedIn(ctx, tx, table, at, "$1")
	if err != nil {
		return UnservedCount{}, err
	}
	return out, tx.Commit()
}

// tombstoneUnservedIn runs the statements of the pass in tx; mark is the
// placeholder of at in the backend's dialect. A row that names no layer, which
// a release before layers stored, names no ID a registration can reuse, so
// the pass leaves it served.
func tombstoneUnservedIn(ctx context.Context, tx *sql.Tx, table string, at any, mark string) (UnservedCount, error) {
	var out UnservedCount
	if table == string(UnservedDependencyRows) {
		var err error
		if out, err = layerLegacyEdges(ctx, tx); err != nil {
			return UnservedCount{}, err
		}
	}
	onUnregistered, err := execCount(ctx, tx, `
		UPDATE `+table+` SET deleted_at = (
			SELECT l.deleted_at FROM layer_configs l
			WHERE l.tenant_id = `+table+`.tenant_id AND l.id = `+table+`.layer)
		WHERE deleted_at IS NULL AND NOT (`+layerNotUnregistered(table)+`)`)
	if err != nil {
		return UnservedCount{}, err
	}
	withoutLayer, err := execCount(ctx, tx, `
		UPDATE `+table+` SET deleted_at = `+mark+`
		WHERE deleted_at IS NULL AND layer <> '' AND NOT EXISTS (
			SELECT 1 FROM layer_configs l
			WHERE l.tenant_id = `+table+`.tenant_id AND l.id = `+table+`.layer)`, at)
	out.OnUnregisteredLayer, out.WithoutLayer = onUnregistered, withoutLayer
	return out, err
}

// claimLegacyEdgesSQL gives a layer that is being soft-deleted each edge that
// names no layer whose from artifact has a stored version in the layer and no
// served version in another layer, so the soft-delete that follows takes it.
// tenant and layer are the numbered placeholders of the two arguments in the
// backend's dialect.
//
// Spec: §8.4
func claimLegacyEdgesSQL(tenant, layer string) string {
	return `
		UPDATE dependencies SET layer = ` + layer + `
		WHERE tenant_id = ` + tenant + ` AND layer = '' AND from_artifact IN (
			SELECT m.artifact_id FROM manifests m WHERE m.tenant_id = ` + tenant + ` AND m.layer = ` + layer + `)
		AND NOT EXISTS (
			SELECT 1 FROM manifests o
			WHERE o.tenant_id = ` + tenant + ` AND o.artifact_id = dependencies.from_artifact
				AND o.layer <> ` + layer + ` AND o.layer <> '' AND o.deleted_at IS NULL)`
}

// legacyEdgeSource selects, for the dependency edge of the enclosing
// statement, the stored versions of its from artifact that name a layer.
const legacyEdgeSource = `FROM manifests m
		WHERE m.tenant_id = dependencies.tenant_id AND m.artifact_id = dependencies.from_artifact AND m.layer <> ''`

// layerLegacyEdges gives each edge that names no layer the layer of a stored
// version of its from artifact: a served version first, and otherwise the
// most recently soft-deleted one, whose time the edge then takes, so the edge
// follows that version's lifecycle. It then deletes each such edge whose from
// artifact has no stored version. An edge whose from artifact has only
// versions that name no layer stays as stored.
//
// Spec: §8.4
func layerLegacyEdges(ctx context.Context, tx *sql.Tx) (UnservedCount, error) {
	served, err := execCount(ctx, tx, `
		UPDATE dependencies SET layer = (
			SELECT m.layer `+legacyEdgeSource+` AND m.deleted_at IS NULL ORDER BY m.layer LIMIT 1)
		WHERE layer = '' AND EXISTS (SELECT 1 `+legacyEdgeSource+` AND m.deleted_at IS NULL)`)
	if err != nil {
		return UnservedCount{}, err
	}
	removed, err := execCount(ctx, tx, `
		UPDATE dependencies SET
			layer = (SELECT m.layer `+legacyEdgeSource+` ORDER BY m.deleted_at DESC, m.layer LIMIT 1),
			deleted_at = (SELECT m.deleted_at `+legacyEdgeSource+` ORDER BY m.deleted_at DESC, m.layer LIMIT 1)
		WHERE layer = '' AND EXISTS (SELECT 1 `+legacyEdgeSource+`)`)
	if err != nil {
		return UnservedCount{}, err
	}
	orphaned, err := execCount(ctx, tx, `
		DELETE FROM dependencies
		WHERE layer = '' AND NOT EXISTS (
			SELECT 1 FROM manifests m
			WHERE m.tenant_id = dependencies.tenant_id AND m.artifact_id = dependencies.from_artifact)`)
	return UnservedCount{LegacyLayered: served + removed, LegacyDeleted: orphaned}, err
}

// execCount runs one statement in tx and returns the number of rows it
// changed.
func execCount(ctx context.Context, tx *sql.Tx, query string, args ...any) (int, error) {
	res, err := tx.ExecContext(ctx, query, args...)
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	return int(n), err
}
