package store

import (
	"context"
	"errors"
	"fmt"
	"strconv"

	"github.com/lennylabs/podium/pkg/vector"
)

// KeyMigrationVectorKeys names the §13.4 key migration that keys the §4.7
// vectors by layer. On SQLite its one part records itself under the name; on
// Postgres each tenant's part records "vector-keys-1/<tenant-id>" and the key
// part, which runs after every tenant part, records "vector-keys-1/key".
//
// Spec: §13.4 (Key migrations)
const KeyMigrationVectorKeys = "vector-keys-1"

// vectorKeysKeyRecord is the record of the Postgres key part.
const vectorKeysKeyRecord = KeyMigrationVectorKeys + "/key"

// VectorKeyTarget is what the vector-keys-1 migration reaches of the
// collocated vector tables: the tables it found in the databases where it
// looks, and the databases it could not open or read. Every part captures the
// re-key work list of its tenants whatever the vector settings, because the
// entries wait harmlessly until a managed backend drains them. The zero value
// reaches every database and finds no table, which is right only where the
// store's databases hold none, such as the in-process memory store.
//
// Spec: §13.4 (Key migrations)
type VectorKeyTarget struct {
	// Tables are the collocated vector tables (pgvector, sqlite-vec) found
	// in the databases where the migration looks; each tenant part backfills
	// their rows in place and the key part rebuilds their keys.
	Tables []VectorTable
	// Unreachable holds, for each database where the migration looks and
	// that could not be opened or read, why. While a vector-keys-1 part
	// lacks its record, the run refuses and records no part; once every part
	// is recorded, the run skips those databases.
	Unreachable []error
}

// VectorTable is one collocated vector table the migration reached.
type VectorTable struct {
	// Migrator changes the table's rows and key.
	Migrator vector.KeyMigrator
	// SharesDatabase reports that the table lives in the metadata store's
	// SQLite database, so the part's claim, capture, and record join the
	// part's transaction there. Otherwise the part commits in the vector
	// database and then writes its record.
	SharesDatabase bool
	// SeparateDatabase reports that a Postgres table lives in a database
	// other than the metadata database, whose index layer-copies-1 drops in
	// a part of its own. A table in the metadata database belongs to the
	// public part.
	SeparateDatabase bool
}

// VectorUnavailableError reports a run that, while a vector-keys-1 part
// lacked its record, could not reach a database where the migration looks
// for a collocated vector table. The run recorded nothing (§6.10
// config.vector_store_unavailable).
//
// Spec: §13.4 (Key migrations)
type VectorUnavailableError struct {
	Record string
	Err    error
}

// Error names the part and the cause.
func (e *VectorUnavailableError) Error() string {
	return fmt.Sprintf("store: %s: %v", e.Record, e.Err)
}

// Unwrap returns the cause.
func (e *VectorUnavailableError) Unwrap() error { return e.Err }

// unavailable returns the refusal of a run that must record record while a
// database where the migration looks cannot be reached, or nil.
func (v VectorKeyTarget) unavailable(record string) error {
	if len(v.Unreachable) == 0 {
		return nil
	}
	return &VectorUnavailableError{Record: record, Err: errors.Join(v.Unreachable...)}
}

// The change names a vector-keys-1 part reports.
const (
	changeVectorBackfill = "vector layers"
	changeVectorRekey    = "vector_rekey entries"
)

// tenantVectorPlan is what a collocated tenant part changes: the rows that
// record no layer and the layer each receives, and the rows it deletes.
type tenantVectorPlan struct {
	tenantID string
	assign   []vector.LayerAssignment
	drop     []vector.RowKey
}

func (p tenantVectorPlan) changes() []string {
	if len(p.assign) == 0 && len(p.drop) == 0 {
		return nil
	}
	return []string{changeVectorBackfill + " (" + strconv.Itoa(len(p.assign)) + " assigned, " + strconv.Itoa(len(p.drop)) + " deleted)"}
}

// planTenantVectors decides, for the tenant's vector rows, which keep their
// key, which receive a layer, and which go, from the keys of the tenant's
// manifest rows and DOMAIN.md records, soft-deleted ones included:
//
//   - A DOMAIN.md vector at the version "@domain", which a release before
//     per-layer DOMAIN.md vectors wrote and no read uses, is deleted.
//   - A DOMAIN.md vector at "@domain:<layer>" is kept while that layer's
//     record at the path exists, and receives the layer when it records none;
//     otherwise it is deleted.
//   - An artifact vector that records no layer receives the layer of the one
//     manifest row that holds its artifact ID and version, and is deleted
//     when no row or more than one row holds it, as a re-run can find once
//     the store admits copies; the next embedding of each copy writes its
//     vector.
//   - An artifact vector that records a layer is kept while a manifest row
//     of that layer holds it, and is deleted otherwise.
//
// Spec: §4.7 (Vectors written before per-layer keys), §13.4 (Key migrations)
func planTenantVectors(tenantID string, rows, manifests []vector.RowKey, domains map[[2]string]bool) tenantVectorPlan {
	plan := tenantVectorPlan{tenantID: tenantID}
	held := make(map[vector.RowKey]bool, len(manifests))
	layerOf := make(map[[2]string]string, len(manifests))
	copies := make(map[[2]string]int, len(manifests))
	for _, m := range manifests {
		held[m] = true
		layerOf[[2]string{m.ArtifactID, m.Version}] = m.Layer
		copies[[2]string{m.ArtifactID, m.Version}]++
	}
	for _, r := range rows {
		if r.Version == vector.LegacyDomainVersion {
			plan.drop = append(plan.drop, r)
			continue
		}
		if layer, ok := vector.DomainLayer(r.Version); ok {
			switch {
			case !domains[[2]string{layer, r.ArtifactID}] || (r.Layer != "" && r.Layer != layer):
				plan.drop = append(plan.drop, r)
			case r.Layer == "":
				plan.assign = append(plan.assign, vector.LayerAssignment{Row: r, Layer: layer})
			}
			continue
		}
		if r.Layer != "" {
			if !held[r] {
				plan.drop = append(plan.drop, r)
			}
			continue
		}
		layer, ok := layerOf[[2]string{r.ArtifactID, r.Version}]
		switch {
		case !ok || copies[[2]string{r.ArtifactID, r.Version}] > 1:
			plan.drop = append(plan.drop, r)
		case layer != "":
			plan.assign = append(plan.assign, vector.LayerAssignment{Row: r, Layer: layer})
		}
	}
	return plan
}

// tenantKeys reads the keys of the tenant's manifest rows and DOMAIN.md
// records, soft-deleted ones included, through q. manifests and domains name
// the tables; on SQLite they hold every tenant, so the reads filter by
// tenant.
func tenantKeys(ctx context.Context, q keyTx, dialect, manifests, domains, tenantID string) ([]vector.RowKey, map[[2]string]bool, error) {
	ph := placeholders(dialect, 1)[0]
	rows, err := q.QueryContext(ctx, `SELECT layer, artifact_id, version FROM `+manifests+` WHERE tenant_id = `+ph, tenantID)
	if err != nil {
		return nil, nil, err
	}
	var keys []vector.RowKey
	for rows.Next() {
		var k vector.RowKey
		if err := rows.Scan(&k.Layer, &k.ArtifactID, &k.Version); err != nil {
			_ = rows.Close()
			return nil, nil, err
		}
		keys = append(keys, k)
	}
	_ = rows.Close()
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	held := map[[2]string]bool{}
	if dialect == `$` {
		// An org schema that an earlier release provisioned in part may hold
		// no DOMAIN.md table, and then no DOMAIN.md vector has a record.
		exists, err := pgRelationExists(ctx, q, domains)
		if err != nil || !exists {
			return keys, held, err
		}
	}
	rows, err = q.QueryContext(ctx, `SELECT layer, path FROM `+domains+` WHERE tenant_id = `+ph, tenantID)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var layer, path string
		if err := rows.Scan(&layer, &path); err != nil {
			return nil, nil, err
		}
		held[[2]string{layer, path}] = true
	}
	return keys, held, rows.Err()
}

// planVectorTenant reads one tenant's rows through vtx and its keys through
// q, and returns its plan.
func planVectorTenant(ctx context.Context, vtx vector.KeyPartTx, q keyTx, dialect, manifests, domains, tenantID string) (tenantVectorPlan, error) {
	rows, err := vtx.Rows(ctx, tenantID)
	if err != nil {
		return tenantVectorPlan{}, fmt.Errorf("read the vectors of tenant %s: %w", tenantID, err)
	}
	keys, held, err := tenantKeys(ctx, q, dialect, manifests, domains, tenantID)
	if err != nil {
		return tenantVectorPlan{}, fmt.Errorf("read the keys of tenant %s: %w", tenantID, err)
	}
	return planTenantVectors(tenantID, rows, keys, held), nil
}

// applyVectorPlans backfills every plan through vtx and then changes the key,
// with the changes withTransitionalIndex chose.
func applyVectorPlans(ctx context.Context, vtx vector.KeyPartTx, plans []tenantVectorPlan, keyChanges []string) error {
	for _, p := range plans {
		if err := vtx.Backfill(ctx, p.tenantID, p.assign, p.drop); err != nil {
			return fmt.Errorf("backfill the vectors of tenant %s: %w", p.tenantID, err)
		}
	}
	if err := vtx.RebuildKey(ctx, keyChanges); err != nil {
		return fmt.Errorf("rebuild the vector key: %w", err)
	}
	return nil
}

// rollbackTx rolls back vtx, ignoring the error of a transaction that
// already ended.
func rollbackTx(vtx vector.KeyPartTx) { _ = vtx.Rollback() }
