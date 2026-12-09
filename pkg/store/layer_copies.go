package store

import (
	"context"
	"fmt"
	"strings"

	"github.com/lennylabs/podium/pkg/vector"
)

// KeyMigrationLayerCopies names the §13.4 key migration that drops every
// transitional unique index over tenant, artifact ID, and version, after which
// two layers can each hold one artifact version (§4.6 Same-ID copies). It runs
// after every part of vector-keys-1. On SQLite its one part records itself
// under the name. On Postgres each org schema's part records
// "layer-copies-1/<tenant-id>", the public part, which also covers a vector
// table in the metadata database, records "layer-copies-1/public", and a
// vector table in a database of its own is the part "layer-copies-1/vectors".
//
// Spec: §13.4 (Key migrations)
const KeyMigrationLayerCopies = "layer-copies-1"

// The records of the Postgres parts that name no org schema.
const (
	layerCopiesPublicRecord  = KeyMigrationLayerCopies + "/public"
	layerCopiesVectorsRecord = KeyMigrationLayerCopies + "/vectors"
)

// changeVectorTransitionalIndex names the drop of a collocated vector
// table's transitional index in a part's changes.
const changeVectorTransitionalIndex = "vector transitional index"

// copiesRecorded reports whether names holds a record of layer-copies-1. A
// vector-keys-1 key part that rebuilds a table's key after it adds no
// transitional index, which layer-copies-1 would then have to drop again.
func copiesRecorded(names []string) bool {
	for _, n := range names {
		if n == KeyMigrationLayerCopies || strings.HasPrefix(n, KeyMigrationLayerCopies+"/") {
			return true
		}
	}
	return false
}

// withTransitionalIndex returns the changes of a vector-keys-1 key part: the
// key change keyChanges names, with the transitional index added while
// layer-copies-1 is not recorded. A table whose key needs no change gets no
// index, because a table the setup created has none and layer-copies-1 drops
// it.
//
// Spec: §13.4 (Key migrations)
func withTransitionalIndex(keyChanges []string, copies bool) []string {
	if len(keyChanges) == 0 || copies {
		return keyChanges
	}
	return append(keyChanges, vector.ChangeTransitionalIndex)
}

// tableCopiesChanges reports, without writing, whether a collocated vector
// table holds its transitional index.
func tableCopiesChanges(ctx context.Context, km vector.KeyMigrator) ([]string, error) {
	vtx, err := km.BeginKeyPart(ctx)
	if err != nil {
		return nil, err
	}
	defer rollbackTx(vtx)
	return vectorIndexChanges(ctx, vtx)
}

// vectorIndexChanges reads, in vtx, whether the table holds its transitional
// index.
func vectorIndexChanges(ctx context.Context, vtx vector.KeyPartTx) ([]string, error) {
	held, err := vtx.TransitionalIndex(ctx)
	if err != nil || !held {
		return nil, err
	}
	return []string{changeVectorTransitionalIndex}, nil
}

// runCopiesTable drops the transitional index of a collocated vector table in
// the table's own transaction, which on pgvector takes the migration's
// advisory lock first, and commits there. With allowChanges false a table
// that holds the index is refused.
//
// Spec: §13.4 (Key migrations)
func runCopiesTable(ctx context.Context, record string, allowChanges bool, tb VectorTable, floor func(context.Context) error) ([]string, error) {
	vtx, err := tb.Migrator.BeginKeyPart(ctx)
	if err != nil {
		return nil, fmt.Errorf("store: begin %s: %w", record, err)
	}
	defer rollbackTx(vtx)
	changes, err := vectorIndexChanges(ctx, vtx)
	if err != nil {
		return nil, fmt.Errorf("store: check %s: %w", record, err)
	}
	if len(changes) == 0 {
		return nil, nil
	}
	return changes, commitTablePart(ctx, vtx, KeyPart{Record: record, Changes: changes}, allowChanges, floor, func() error {
		return vtx.DropTransitionalIndex(ctx)
	})
}

// sqliteCopiesIndexes lists the transitional indexes the SQLite metadata
// store holds, read through q.
func sqliteCopiesIndexes(ctx context.Context, q keyTx) ([]string, error) {
	var out []string
	for _, index := range []string{manifestsTransitionalIndex, vectorPendingTransitionalIndex} {
		var n int
		if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND name = ?`, index).Scan(&n); err != nil {
			return nil, err
		}
		if n > 0 {
			out = append(out, index)
		}
	}
	return out, nil
}

// sqliteDropCopiesIndexes drops, through q, each transitional index the
// metadata store holds, and returns what it dropped.
func sqliteDropCopiesIndexes(ctx context.Context, q keyTx) ([]string, error) {
	held, err := sqliteCopiesIndexes(ctx, q)
	if err != nil {
		return nil, err
	}
	for _, index := range held {
		if _, err := q.ExecContext(ctx, `DROP INDEX IF EXISTS `+index); err != nil {
			return nil, fmt.Errorf("drop %s: %w", index, err)
		}
	}
	return held, nil
}

// copiesChanges lists, without writing, what the SQLite store's part of
// layer-copies-1 must change: every transitional index the metadata store
// and the collocated vector tables the run reached hold.
//
// Spec: §13.4 (Key migrations)
func (s *SQLite) copiesChanges(ctx context.Context, vec VectorKeyTarget) ([]string, error) {
	changes, err := sqliteCopiesIndexes(ctx, s.faultable(s.db))
	if err != nil {
		return nil, err
	}
	for _, tb := range vec.Tables {
		c, err := tableCopiesChanges(ctx, tb.Migrator)
		if err != nil {
			return nil, err
		}
		changes = append(changes, c...)
	}
	return changes, nil
}

// runLayerCopiesPart runs the SQLite store's one part of layer-copies-1. A
// table in a database of its own drops its index there first. Then, with
// sqlite-vec in the store's database, the claim, the drops, and the record
// are one transaction of that database; without it, one store transaction
// claims, drops, and records. recorded runs the part again although its
// record exists, as a transitional index that an earlier build's schema
// setup or a vector-keys-1 re-run created requires.
//
// Spec: §13.4 (Key migrations)
func (s *SQLite) runLayerCopiesPart(ctx context.Context, allowChanges, recorded bool, vec VectorKeyTarget) (KeyPart, bool, error) {
	part := KeyPart{Record: KeyMigrationLayerCopies}
	var earlier []string
	for _, tb := range vec.Tables {
		if tb.SharesDatabase {
			continue
		}
		c, err := runCopiesTable(ctx, part.Record, allowChanges, tb, s.recordFloorNow)
		if err != nil {
			return part, false, err
		}
		earlier = append(earlier, c...)
	}
	shared := vec.sharedTable()
	if shared == nil {
		return s.runRecordPart(ctx, part, allowChanges, recorded, func(ex keyTx) ([]string, error) {
			dropped, err := sqliteDropCopiesIndexes(ctx, ex)
			return append(earlier, dropped...), err
		})
	}
	vtx, err := shared.Migrator.BeginKeyPart(ctx)
	if err != nil {
		return part, false, fmt.Errorf("store: begin %s: %w", part.Record, err)
	}
	defer rollbackTx(vtx)
	q := s.faultable(vtx)
	claimed, err := claimPart(ctx, q, `?`, part.Record, recorded, s.newAtOpen)
	if err != nil || !claimed {
		return part, false, err
	}
	meta, err := sqliteCopiesIndexes(ctx, q)
	if err != nil {
		return part, false, fmt.Errorf("store: check %s: %w", part.Record, err)
	}
	table, err := vectorIndexChanges(ctx, vtx)
	if err != nil {
		return part, false, fmt.Errorf("store: check %s: %w", part.Record, err)
	}
	part.Changes = append(append(earlier, meta...), table...)
	err = commitTablePart(ctx, vtx, part, allowChanges, nil, func() error {
		if _, err := sqliteDropCopiesIndexes(ctx, q); err != nil {
			return err
		}
		return vtx.DropTransitionalIndex(ctx)
	})
	return part, err == nil, err
}

// pgCopiesPart is one Postgres part of layer-copies-1: an org schema's, which
// drops the schema's manifest index; the public part, which drops the outbox
// index and the index of every collocated vector table in the metadata
// database; or the vectors part, which drops the index of every collocated
// vector table in a database of its own.
type pgCopiesPart struct {
	record, ident string
	// tables are the collocated vector tables the part drops the index of.
	tables []VectorTable
}

// pgLayerCopiesParts lists the parts of layer-copies-1: one per org schema
// that holds a manifest table, then public, then, when the run reached a
// vector table in a database other than the metadata database, the vectors
// part.
func pgLayerCopiesParts(lk []pgKeyPart, vec VectorKeyTarget) []pgCopiesPart {
	var parts []pgCopiesPart
	for _, pt := range lk {
		if pt.ident != "" {
			parts = append(parts, pgCopiesPart{record: KeyMigrationLayerCopies + "/" + pt.tenantID, ident: pt.ident})
		}
	}
	public := pgCopiesPart{record: layerCopiesPublicRecord}
	vectors := pgCopiesPart{record: layerCopiesVectorsRecord}
	for _, tb := range vec.Tables {
		if tb.SeparateDatabase {
			vectors.tables = append(vectors.tables, tb)
		} else {
			public.tables = append(public.tables, tb)
		}
	}
	parts = append(parts, public)
	if len(vectors.tables) > 0 {
		parts = append(parts, vectors)
	}
	return parts
}

// metadataIndex returns the qualified name of the transitional index the
// part drops in the metadata database, empty for the vectors part.
func (pt pgCopiesPart) metadataIndex() string {
	switch {
	case pt.ident != "":
		return pt.ident + "." + manifestsTransitionalIndex
	case pt.record == layerCopiesPublicRecord:
		return "public." + vectorPendingTransitionalIndex
	}
	return ""
}

// metadataChanges reads, through q, whether the part's metadata index exists.
func (pt pgCopiesPart) metadataChanges(ctx context.Context, q queryRower) ([]string, error) {
	index := pt.metadataIndex()
	if index == "" {
		return nil, nil
	}
	held, err := pgRelationExists(ctx, q, index)
	if err != nil || !held {
		return nil, err
	}
	return []string{index}, nil
}

// changes lists, without writing, every transitional index the part must
// drop.
func (pt pgCopiesPart) changes(ctx context.Context, q queryRower) ([]string, error) {
	changes, err := pt.metadataChanges(ctx, q)
	if err != nil {
		return nil, err
	}
	for _, tb := range pt.tables {
		c, err := tableCopiesChanges(ctx, tb.Migrator)
		if err != nil {
			return nil, err
		}
		changes = append(changes, c...)
	}
	return changes, nil
}

// runCopiesPart runs one Postgres part of layer-copies-1: each of its vector
// tables drops its index in the vector database first, and then one metadata
// transaction claims the part, drops the metadata index, and records the
// part. recorded runs the part again although its record exists.
//
// Spec: §13.4 (Key migrations)
func (p *Postgres) runCopiesPart(ctx context.Context, pt pgCopiesPart, allowChanges, recorded bool) (KeyPart, bool, error) {
	part := KeyPart{Record: pt.record}
	var earlier []string
	for _, tb := range pt.tables {
		c, err := runCopiesTable(ctx, pt.record, allowChanges, tb, p.recordFloorNow)
		if err != nil {
			return part, false, err
		}
		earlier = append(earlier, c...)
	}
	return p.runPgRecordPart(ctx, part, allowChanges, recorded, func(ex keyTx) ([]string, error) {
		dropped, err := pt.metadataChanges(ctx, ex)
		if err != nil {
			return nil, err
		}
		for _, index := range dropped {
			if _, err := ex.ExecContext(ctx, `DROP INDEX IF EXISTS `+index); err != nil {
				return nil, fmt.Errorf("drop %s: %w", index, err)
			}
		}
		return append(earlier, dropped...), nil
	})
}

// migrateCopies runs every part of layer-copies-1 whose record is absent or
// that finds a transitional index, in order, and returns the parts it
// committed. A part whose record exists runs again, claimed by deleting and
// inserting its record, only when it finds an index, which an earlier build's
// schema setup or a vector-keys-1 re-run in this run created.
//
// Spec: §13.4 (Key migrations)
func (p *Postgres) migrateCopies(ctx context.Context, parts []pgCopiesPart, recorded map[string]bool, allowChanges bool) ([]KeyPart, error) {
	var out []KeyPart
	for _, pt := range parts {
		pending, err := pt.changes(ctx, p.faultable(p.db))
		if err != nil {
			return out, fmt.Errorf("store: check %s: %w", pt.record, err)
		}
		if recorded[pt.record] && len(pending) == 0 {
			continue
		}
		part, ran, err := p.runCopiesPart(ctx, pt, allowChanges, recorded[pt.record])
		if err != nil {
			return out, err
		}
		if ran {
			out = append(out, part)
		}
	}
	return out, nil
}

// runTenantKeyParts runs the tenant's part of each key migration, in order,
// before a tenant creation writes the tenant's records, so a schema that an
// earlier failed creation left in the old form is migrated and a failure
// leaves no tenant. The layer-keys-1 part changes what it finds. The
// vector-keys-1 part runs only without work, which holds while the schema
// holds no manifest row: a creation does not reach the vector store, and a
// part is recorded only after its run has checked the vector tables, so a
// schema that holds rows refuses with KeyMigrationRequiredError and a run of
// the migrations with the vector store runs the part. The layer-copies-1
// part runs once the tenant's vector-keys-1 part is recorded, because the
// capture of that part relies on the transitional index this part drops.
//
// Spec: §13.4 (Key migrations)
func (p *Postgres) runTenantKeyParts(ctx context.Context, ident, tenantID string) error {
	lk := pgKeyPart{record: KeyMigrationLayerKeys + "/" + tenantID, ident: ident, tenantID: tenantID}
	if _, _, err := p.runLayerKeysPart(ctx, lk, true); err != nil {
		return err
	}
	vk := pgKeyPart{record: KeyMigrationVectorKeys + "/" + tenantID, ident: ident, tenantID: tenantID}
	if _, _, err := p.runPgRecordPart(ctx, KeyPart{Record: vk.record}, false, false, func(ex keyTx) ([]string, error) {
		return pgCapture(ctx, ex, vk, true)
	}); err != nil {
		return err
	}
	recorded, _, err := pgKeyMigrationRecords(ctx, p.faultable(p.db))
	if err != nil {
		return err
	}
	_, err = p.migrateCopies(ctx, []pgCopiesPart{{record: KeyMigrationLayerCopies + "/" + tenantID, ident: ident}}, recorded, true)
	return err
}
