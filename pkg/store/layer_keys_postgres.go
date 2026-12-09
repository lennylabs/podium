package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/lib/pq"
)

// On Postgres each org schema is one part of layer-keys-1, recorded as
// layer-keys-1/<tenant-id>, and public is one more, recorded as
// layer-keys-1/public. A part changes its tables in place in one transaction,
// which locks a fixed number of relations, so the number of tenants does not
// bear on the lock table.

// pgKeyedTables are the tables of an org schema whose key layer-keys-1
// changes, with the key in the new form.
var pgKeyedTables = []struct {
	table string
	key   []string
}{
	{"manifests", []string{"tenant_id", "layer", "artifact_id", "version"}},
	{"semantic_overlap_records", []string{"tenant_id", "owner_layer", "owner_id", "peer_layer", "peer_id"}},
	{"semantic_overlap_computations", []string{"tenant_id", "layer", "artifact_id"}},
	{"artifact_attestations", []string{"tenant_id", "layer_id", "artifact_id", "version", "predicate_type", "instance", "signer_issuer", "signer_identity"}},
}

// pgVectorPendingKey is the key of public.vector_pending in the new form.
var pgVectorPendingKey = []string{"tenant_id", "layer", "artifact_id", "version"}

// pgPrimaryKey returns the name and the columns, in key order, of the primary
// key of the relation rel, a qualified name, and whether rel exists.
func pgPrimaryKey(ctx context.Context, q queryRower, rel string) (string, []string, bool, error) {
	var exists bool
	if err := q.QueryRowContext(ctx, `SELECT to_regclass($1) IS NOT NULL`, rel).Scan(&exists); err != nil || !exists {
		return "", nil, false, err
	}
	var name string
	var cols []string
	err := q.QueryRowContext(ctx, `
		SELECT c.conname, array_agg(a.attname::text ORDER BY k.ord)
		FROM pg_constraint c
		CROSS JOIN LATERAL unnest(c.conkey) WITH ORDINALITY AS k(attnum, ord)
		JOIN pg_attribute a ON a.attrelid = c.conrelid AND a.attnum = k.attnum
		WHERE c.contype = 'p' AND c.conrelid = to_regclass($1)
		GROUP BY c.conname`, rel).Scan(&name, pq.Array(&cols))
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil, true, nil
	}
	return name, cols, true, err
}

// pgRelationExists reports whether the qualified relation rel exists.
func pgRelationExists(ctx context.Context, q queryRower, rel string) (bool, error) {
	var exists bool
	err := q.QueryRowContext(ctx, `SELECT to_regclass($1) IS NOT NULL`, rel).Scan(&exists)
	return exists, err
}

// pgOrgLayerKeysChanges lists what the part of the org schema ident (quoted)
// for tenantID must change.
//
// Spec: §13.4 (Key migrations)
func pgOrgLayerKeysChanges(ctx context.Context, q queryRower, ident, tenantID string) ([]string, error) {
	var out []string
	for _, k := range pgKeyedTables {
		_, cols, exists, err := pgPrimaryKey(ctx, q, ident+"."+k.table)
		if err != nil {
			return nil, err
		}
		if exists && !slices.Equal(cols, k.key) {
			out = append(out, k.table+" key")
		}
	}
	// An index is checked only on a table the schema holds: a schema an
	// earlier release provisioned in part gets its absent tables, in the new
	// form and with their indexes, on its first use. The transitional index
	// is no change of its own: the key change adds it, and layer-copies-1
	// drops it.
	for _, index := range []struct{ name, table string }{{depsFromIndex, "dependencies"}} {
		table, err := pgRelationExists(ctx, q, ident+"."+index.table)
		if err != nil {
			return nil, err
		}
		exists, err := pgRelationExists(ctx, q, ident+"."+index.name)
		if err != nil {
			return nil, err
		}
		if table && !exists {
			out = append(out, index.name)
		}
	}
	var unlayered bool
	if err := q.QueryRowContext(ctx, `SELECT EXISTS (`+pgUnlayeredOutboxRows(ident)+`)`, tenantID).Scan(&unlayered); err != nil {
		return nil, err
	}
	if unlayered {
		out = append(out, "vector_pending layers")
	}
	return out, nil
}

// pgUnlayeredOutboxRows selects the tenant's outbox rows that record no layer
// and whose manifest row in the org schema ident names one.
func pgUnlayeredOutboxRows(ident string) string {
	return `SELECT 1 FROM public.vector_pending v JOIN ` + ident + `.manifests m
		ON m.tenant_id = v.tenant_id AND m.artifact_id = v.artifact_id AND m.version = v.version
		WHERE v.tenant_id = $1 AND v.layer = '' AND m.layer <> ''`
}

// pgPublicLayerKeysChanges lists what the public part must change.
func pgPublicLayerKeysChanges(ctx context.Context, q queryRower) ([]string, error) {
	var out []string
	_, cols, exists, err := pgPrimaryKey(ctx, q, "public.vector_pending")
	if err != nil {
		return nil, err
	}
	if exists && !slices.Equal(cols, pgVectorPendingKey) {
		out = append(out, "vector_pending key")
	}
	return out, nil
}

// pgKeyPart is one Postgres part: its record, and the org schema it changes,
// empty for public.
type pgKeyPart struct {
	record, ident, tenantID string
	// recorded marks a vector-keys-1 part that a table with the old key
	// makes run again although its record exists; it captures no entry.
	recorded bool
}

// pgLayerKeysParts lists the parts of layer-keys-1: one per org schema that
// holds a manifest table, by schema name, and then public.
func (p *Postgres) pgLayerKeysParts(ctx context.Context, q keyTx) ([]pgKeyPart, error) {
	rows, err := q.QueryContext(ctx, `
		SELECT n.nspname FROM pg_namespace n JOIN pg_class c ON c.relnamespace = n.oid
		WHERE n.nspname LIKE 'org\_%' ESCAPE '\' AND c.relname = 'manifests' AND c.relkind IN ('r', 'p')
		ORDER BY n.nspname`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var parts []pgKeyPart
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		tenant := strings.TrimPrefix(name, "org_")
		parts = append(parts, pgKeyPart{record: KeyMigrationLayerKeys + "/" + tenant, ident: quoteIdent(name), tenantID: tenant})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return append(parts, pgKeyPart{record: KeyMigrationLayerKeys + "/public"}), nil
}

// changes lists what part must change, read through q.
func (pt pgKeyPart) changes(ctx context.Context, q queryRower) ([]string, error) {
	if pt.ident == "" {
		return pgPublicLayerKeysChanges(ctx, q)
	}
	return pgOrgLayerKeysChanges(ctx, q, pt.ident, pt.tenantID)
}

// pgKeyMigrationRecords returns the names of the store's data-migration
// records.
func pgKeyMigrationRecords(ctx context.Context, q interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}) (map[string]bool, []string, error) {
	rows, err := q.QueryContext(ctx, `SELECT name FROM public.data_migrations`)
	if err != nil {
		return nil, nil, fmt.Errorf("store: read the data-migration records: %w", err)
	}
	defer func() { _ = rows.Close() }()
	set := map[string]bool{}
	var names []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, nil, err
		}
		set[name] = true
		names = append(names, name)
	}
	return set, names, rows.Err()
}

// MigrateKeys runs every part of layer-keys-1 that lacks its record, the org
// schemas first and public last, then every part of vector-keys-1 that lacks
// its record, the tenants first and the key part last, and then every part of
// layer-copies-1 that lacks its record or finds a transitional index, the org
// schemas first, then public, then a vector database of its own. A run that
// may not change the store checks every such part before it writes anything.
//
// Spec: §13.4 (Key migrations)
func (p *Postgres) MigrateKeys(ctx context.Context, allowChanges bool, vec VectorKeyTarget) (KeyMigrationReport, error) {
	db := p.faultable(p.db)
	recorded, names, err := pgKeyMigrationRecords(ctx, db)
	if err != nil {
		return KeyMigrationReport{}, err
	}
	if unknown := unknownKeyMigrations(names); len(unknown) > 0 {
		return KeyMigrationReport{}, &NewerReleaseError{Records: unknown}
	}
	parts, err := p.pgLayerKeysParts(ctx, db)
	if err != nil {
		return KeyMigrationReport{}, fmt.Errorf("store: list the parts of %s: %w", KeyMigrationLayerKeys, err)
	}
	missing := missingParts(parts, recorded)
	vkParts := pgVectorKeysParts(parts)
	vkMissing := missingParts(vkParts, recorded)
	schemas := schemaTenants(parts)
	copies := copiesRecorded(names)
	lcParts := pgLayerCopiesParts(parts, vec)
	// A part is recorded only after the run reached every database where it
	// looks for a vector table. A collocated table that still holds the old
	// key, as a run that could not see the table recorded its parts, runs
	// every part again.
	if len(vkMissing) > 0 {
		if err := vec.unavailable(vkMissing[0].record); err != nil {
			return KeyMigrationReport{}, err
		}
	}
	old, err := oldVectorKey(ctx, vec)
	if err != nil {
		return KeyMigrationReport{}, err
	}
	rerun := len(old) > 0
	if rerun {
		vkMissing = nil
		for _, pt := range vkParts {
			pt.recorded = recorded[pt.record]
			vkMissing = append(vkMissing, pt)
		}
	}
	if !allowChanges {
		if err := p.refuseKeyChanges(ctx, db, missing, vkMissing, vec, schemas, copies, lcParts); err != nil {
			return KeyMigrationReport{}, err
		}
	}
	var report KeyMigrationReport
	for _, pt := range missing {
		part, ran, err := p.runLayerKeysPart(ctx, pt, allowChanges)
		if err != nil {
			return report, err
		}
		if ran {
			report.Parts = append(report.Parts, part)
		}
	}
	for _, pt := range vkMissing {
		part, ran, err := p.runVectorKeysPart(ctx, pt, allowChanges, rerun, copies, vec, schemas)
		if err != nil {
			return report, err
		}
		if ran {
			report.Parts = append(report.Parts, part)
		}
	}
	ran, err := p.migrateCopies(ctx, lcParts, recorded, allowChanges)
	report.Parts = append(report.Parts, ran...)
	return report, err
}

// missingParts returns the parts whose record is absent.
func missingParts(parts []pgKeyPart, recorded map[string]bool) []pgKeyPart {
	var out []pgKeyPart
	for _, pt := range parts {
		if !recorded[pt.record] {
			out = append(out, pt)
		}
	}
	return out
}

// refuseKeyChanges returns a KeyMigrationRequiredError naming every missing
// part, and every layer-copies-1 part that finds a transitional index, that
// must change the store. The vector-keys-1 parts are checked only when no
// layer-keys-1 part has anything to change, because their checks read the
// tables in the per-layer form, and the layer-copies-1 parts only when no
// part before them has.
func (p *Postgres) refuseKeyChanges(ctx context.Context, db keyTx, lk, vk []pgKeyPart, vec VectorKeyTarget, schemas map[string]bool,
	copies bool, lc []pgCopiesPart) error {
	var pending []KeyPart
	for _, pt := range lk {
		changes, err := pt.changes(ctx, db)
		if err != nil {
			return fmt.Errorf("store: check %s: %w", pt.record, err)
		}
		pending = append(pending, KeyPart{Record: pt.record, Changes: changes})
	}
	if err := refuseChanges(pending); err != nil {
		return err
	}
	for _, pt := range vk {
		changes, err := p.pgVectorKeysChanges(ctx, pt, vec, schemas, copies)
		if err != nil {
			return fmt.Errorf("store: check %s: %w", pt.record, err)
		}
		pending = append(pending, KeyPart{Record: pt.record, Changes: changes})
	}
	if err := refuseChanges(pending); err != nil {
		return err
	}
	for _, pt := range lc {
		changes, err := pt.changes(ctx, db)
		if err != nil {
			return fmt.Errorf("store: check %s: %w", pt.record, err)
		}
		pending = append(pending, KeyPart{Record: pt.record, Changes: changes})
	}
	return refuseChanges(pending)
}

// runLayerKeysPart runs one part in one transaction on a connection of its
// own: it claims the part by inserting its record, which makes a concurrent
// run wait on the insert and then find the record, checks the form of each
// table, changes what is still in the old form, and commits. It reports false
// when another run committed the record first.
func (p *Postgres) runLayerKeysPart(ctx context.Context, pt pgKeyPart, allowChanges bool) (KeyPart, bool, error) {
	part := KeyPart{Record: pt.record}
	tx, err := p.db.BeginTx(ctx, nil)
	if err != nil {
		return part, false, fmt.Errorf("store: begin %s: %w", pt.record, err)
	}
	defer func() { _ = tx.Rollback() }()
	ex := p.faultable(tx)
	// A statement timeout of the role or the database shorter than a large
	// key build would fail the part on every run, so the part lifts it for
	// its own transaction. It keeps any lock timeout: a part that waits on
	// a lock past it fails without writing, and the next run resumes.
	if _, err := ex.ExecContext(ctx, `SET LOCAL statement_timeout = 0`); err != nil {
		return part, false, fmt.Errorf("store: begin %s: %w", pt.record, err)
	}
	claimed, err := rowsChanged(ex.ExecContext(ctx, `
		INSERT INTO public.data_migrations (name, applied_at) VALUES ($1, $2) ON CONFLICT (name) DO NOTHING`,
		pt.record, recordStamp()))
	if err != nil || !claimed {
		return part, false, err
	}
	if err := recordFloor(ctx, ex, `$`, p.newAtOpen); err != nil {
		return part, false, err
	}
	if part.Changes, err = pt.changes(ctx, ex); err != nil {
		return part, false, fmt.Errorf("store: check %s: %w", pt.record, err)
	}
	if !allowChanges {
		if err := refuseChanges([]KeyPart{part}); err != nil {
			return part, false, err
		}
	}
	// A schema an earlier release wrote gets its additive columns on its first
	// use, which the start check precedes, so the part adds them in its own
	// transaction before it changes a key or an index over them.
	if pt.ident != "" && len(part.Changes) > 0 {
		if err := pgAddOrgColumns(ctx, ex, pt.ident); err != nil {
			return part, false, fmt.Errorf("store: %s: %w", pt.record, err)
		}
	}
	if err := pgApplyLayerKeys(ctx, ex, pt, part.Changes); err != nil {
		return part, false, fmt.Errorf("store: %s: %w", pt.record, err)
	}
	if err := beforeKeyPartCommit(pt.record); err != nil {
		return part, false, err
	}
	if err := tx.Commit(); err != nil {
		return part, false, fmt.Errorf("store: commit %s: %w", pt.record, err)
	}
	return part, true, nil
}

// pgApplyLayerKeys changes, in tx, each item changes names in the part pt.
// The constraint name of a primary key is read from pg_constraint rather than
// assumed to be <table>_pkey.
func pgApplyLayerKeys(ctx context.Context, tx keyTx, pt pgKeyPart, changes []string) error {
	q := func(table string) string {
		if pt.ident == "" {
			return "public." + table
		}
		return pt.ident + "." + table
	}
	for _, c := range changes {
		var stmts []string
		switch c {
		case "manifests key":
			stmts = []string{strings.Replace(manifestsTransitionalIndexStmt, "ON manifests", "ON "+q("manifests"), 1)}
			swap, err := pgSwapKey(ctx, tx, q("manifests"), "tenant_id, layer, artifact_id, version")
			if err != nil {
				return err
			}
			stmts = append(stmts, swap)
		case "vector_pending key":
			stmts = []string{pgVectorPendingTransitionalIndexStmt}
			swap, err := pgSwapKey(ctx, tx, "public.vector_pending", "tenant_id, layer, artifact_id, version")
			if err != nil {
				return err
			}
			stmts = append(stmts, swap)
		case "semantic_overlap_records key":
			// The overlap tables are emptied and re-keyed in place, as the
			// other tables are, so their privileges and the objects that
			// depend on them stay; the startup pass computes the records
			// again.
			swap, err := pgSwapKey(ctx, tx, q("semantic_overlap_records"), "tenant_id, owner_layer, owner_id, peer_layer, peer_id")
			if err != nil {
				return err
			}
			stmts = []string{
				`TRUNCATE ` + q("semantic_overlap_records"),
				`ALTER TABLE ` + q("semantic_overlap_records") + ` ADD COLUMN IF NOT EXISTS owner_layer TEXT NOT NULL DEFAULT '',
					ADD COLUMN IF NOT EXISTS peer_layer TEXT NOT NULL DEFAULT ''`,
				swap,
			}
		case "semantic_overlap_computations key":
			swap, err := pgSwapKey(ctx, tx, q("semantic_overlap_computations"), "tenant_id, layer, artifact_id")
			if err != nil {
				return err
			}
			stmts = []string{
				`TRUNCATE ` + q("semantic_overlap_computations"),
				`ALTER TABLE ` + q("semantic_overlap_computations") + ` ADD COLUMN IF NOT EXISTS layer TEXT NOT NULL DEFAULT ''`,
				swap,
			}
		case "artifact_attestations key":
			swap, err := pgSwapKey(ctx, tx, q("artifact_attestations"),
				"tenant_id, layer_id, artifact_id, version, predicate_type, instance, signer_issuer, signer_identity")
			if err != nil {
				return err
			}
			stmts = []string{
				`ALTER TABLE ` + q("artifact_attestations") + ` ADD COLUMN IF NOT EXISTS layer_id TEXT NOT NULL DEFAULT ''`,
				`UPDATE ` + q("artifact_attestations") + ` l SET layer_id = m.layer FROM ` + q("manifests") + ` m
					WHERE m.tenant_id = l.tenant_id AND m.artifact_id = l.artifact_id AND m.version = l.version`,
				swap,
			}
		case depsFromIndex:
			stmts = []string{strings.Replace(depsFromIndexStmt, "ON dependencies", "ON "+q("dependencies"), 1)}
		case "vector_pending layers":
			stmts = []string{`UPDATE public.vector_pending v SET layer = m.layer FROM ` + q("manifests") + ` m
				WHERE v.tenant_id = '` + strings.ReplaceAll(pt.tenantID, "'", "''") + `' AND v.layer = '' AND m.tenant_id = v.tenant_id
					AND m.artifact_id = v.artifact_id AND m.version = v.version AND m.layer <> ''`}
		default:
			// The checks above name only the changes of this switch, so a
			// change it does not know is a programming error.
			return fmt.Errorf("unknown change %q", c)
		}
		for _, stmt := range stmts {
			if _, err := tx.ExecContext(ctx, stmt); err != nil {
				return fmt.Errorf("%s: %w", c, err)
			}
		}
	}
	return nil
}

// pgSwapKey returns the statement that replaces the primary key of rel with
// one over cols.
func pgSwapKey(ctx context.Context, tx keyTx, rel, cols string) (string, error) {
	name, _, _, err := pgPrimaryKey(ctx, tx, rel)
	if err != nil {
		return "", err
	}
	if name == "" {
		return `ALTER TABLE ` + rel + ` ADD PRIMARY KEY (` + cols + `)`, nil
	}
	return `ALTER TABLE ` + rel + ` DROP CONSTRAINT ` + quoteIdent(name) + `, ADD PRIMARY KEY (` + cols + `)`, nil
}

// pgAddOrgColumns adds, in tx, each §13.4 additive column of a table the org
// schema ident holds. A table the schema does not hold is skipped by a check
// rather than by the error of its ALTER, which would abort tx.
func pgAddOrgColumns(ctx context.Context, tx keyTx, ident string) error {
	for _, c := range additiveColumns {
		exists, err := pgRelationExists(ctx, tx, ident+"."+c.table)
		if err != nil {
			return err
		}
		if !exists {
			continue
		}
		stmt := `ALTER TABLE ` + ident + `.` + c.table + ` ADD COLUMN IF NOT EXISTS ` + c.pgDef
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("schema: %s: %w", stmt, err)
		}
	}
	return nil
}
