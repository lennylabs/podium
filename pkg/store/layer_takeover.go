package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
)

// takenVersions returns the versions of taken in ascending order.
func takenVersions(taken []TakenRow) []string {
	out := make([]string, 0, len(taken))
	for _, r := range taken {
		out = append(out, r.Version)
	}
	sort.Strings(out)
	return out
}

// TakeArtifact is the Memory form of the §4.6 takeover: under the store lock
// it deletes the rows of artifactID that a user-defined layer holds with
// everything kept under them, and places put, and it changes nothing when the
// put is refused.
//
// Spec: §4.6 (Collisions)
func (s *Memory) TakeArtifact(_ context.Context, tenantID, artifactID string, put *ManifestRecord, pending *VectorPending, claim LayerClaim) ([]TakenRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	// Spec: §7.3.1 (Removed artifacts), §4.6 — the takeover applies only
	// while the admin-defined layer holds the cycle's claim.
	if claim.Claim != "" && !s.holdsClaimLocked(tenantID, claim.Layer, claim.Claim) {
		return nil, ErrIngestSuperseded
	}
	var taken []TakenRow
	for _, rec := range s.manifests {
		if rec.TenantID == tenantID && rec.ArtifactID == artifactID && s.userDefinedLocked(tenantID, rec.Layer) {
			taken = append(taken, TakenRow{Layer: rec.Layer, Version: rec.Version})
		}
	}
	// Classify the put before anything is deleted, on the rows that stay once
	// the taken ones are gone, so a refusal changes nothing. A row of a
	// user-defined layer at the put's key is taken, which frees the key.
	write := put != nil
	if put != nil {
		key := mkey(put.TenantID, put.ArtifactID, put.Version)
		if existing, ok := s.manifests[key]; ok && !s.userDefinedLocked(tenantID, existing.Layer) {
			var err error
			if write, err = s.putDecisionLocked(*put); err != nil {
				return nil, err
			}
		}
	}
	s.deleteTakenLocked(tenantID, artifactID, taken)
	if write {
		s.writeManifestLocked(*put, pending)
	}
	return taken, nil
}

// userDefinedLocked reports whether the stored record of layerID, live or
// soft-deleted, is user-defined.
func (s *Memory) userDefinedLocked(tenantID, layerID string) bool {
	cfg, ok := s.layers[tenantID+"/"+layerID]
	return ok && cfg.UserDefined
}

// deleteTakenLocked deletes the taken rows of artifactID and what the store
// keeps under them: their outbox entries, the overlap records that name them
// as a peer, the overlap records and computation of the ID, the dependency
// edges of the ID that a user-defined layer recorded, and the attestation
// links no stored version holds.
func (s *Memory) deleteTakenLocked(tenantID, artifactID string, taken []TakenRow) {
	if len(taken) == 0 {
		return
	}
	for _, r := range taken {
		key := mkey(tenantID, artifactID, r.Version)
		delete(s.manifests, key)
		delete(s.vectorPending, key)
		for k, rec := range s.overlaps[tenantID] {
			if rec.Peer == artifactID && rec.PeerVersion == r.Version {
				delete(s.overlaps[tenantID], k)
			}
		}
	}
	ofID := func(owner OverlapCopy) bool { return owner.ArtifactID == artifactID }
	s.deleteOwnedLocked(tenantID, ofID)
	for c := range s.overlapRuns[tenantID] {
		if ofID(c) {
			delete(s.overlapRuns[tenantID], c)
		}
	}
	kept := s.deps[tenantID][:0]
	for _, e := range s.deps[tenantID] {
		if e.edge.From != artifactID || !s.userDefinedLocked(tenantID, e.edge.Layer) {
			kept = append(kept, e)
		}
	}
	s.deps[tenantID] = kept
	s.sweepAttestationsLocked()
}

// TakeArtifact is the SQLite form of the §4.6 takeover, in one transaction.
//
// Spec: §4.6 (Collisions)
func (s *SQLite) TakeArtifact(ctx context.Context, tenantID, artifactID string, put *ManifestRecord, pending *VectorPending, claim LayerClaim) ([]TakenRow, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	// Spec: §7.3.1 (Removed artifacts), §4.6 — the claim's no-op update is
	// the transaction's first statement and a write, so it takes the write
	// lock at once, and an unregister that cleared the claim leaves the
	// takeover nothing to change.
	if claim.Claim != "" {
		if err := sqliteLockClaim(ctx, tx, tenantID, claim.Layer, claim.Claim); err != nil {
			return nil, err
		}
	}
	taken, err := takeAndPlace(ctx, tx, sqliteTakeSQL, tenantID, artifactID, put, func() error {
		return sqlitePlaceManifest(ctx, tx, *put, pending)
	})
	if err != nil {
		return nil, err
	}
	return taken, tx.Commit()
}

// TakeArtifact is the Postgres form of the §4.6 takeover, in one transaction
// in the tenant's schema; the outbox entries live in the public schema.
//
// Spec: §4.6 (Collisions)
func (p *Postgres) TakeArtifact(ctx context.Context, tenantID, artifactID string, put *ManifestRecord, pending *VectorPending, claim LayerClaim) ([]TakenRow, error) {
	conn, release, err := p.org(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	defer release()
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	// Spec: §8.4 — the locks in their one order: the per-tenant lock, shared
	// with other takeovers, then the claimed layer row, then the ID's lock.
	// A registration, an unregister, a restore, and the unserved-row pass
	// take the tenant lock exclusively first, so none of them holds a row
	// this transaction waits for while it waits for this one.
	if err := pgLockTenantLayersShared(ctx, tx); err != nil {
		return nil, err
	}
	if claim.Claim != "" {
		if err := postgresHoldsClaim(ctx, tx, tenantID, claim.Layer, claim.Claim); err != nil {
			return nil, err
		}
	}
	// Spec: §4.6, §4.7.11 (Link ownership) — the takeover and a link write of
	// the same ID take the ID's lock and so run one after the other.
	if err := lockArtifactIDs(ctx, tx, tenantID, artifactID); err != nil {
		return nil, err
	}
	taken, err := takeAndPlace(ctx, tx, postgresTakeSQL, tenantID, artifactID, put, func() error {
		return postgresPlaceManifest(ctx, tx, *put, pending)
	})
	if err != nil {
		return nil, err
	}
	return taken, tx.Commit()
}

// takeAttempts bounds the rounds of one takeover transaction. A round after
// the first runs only when a user-defined layer's put of the placed version
// committed between the round's deletion and its insert, which the deletion
// of the next round takes; the deleted row's lock then holds back a further
// put at that key until the transaction ends, so a second round settles it.
// The bound guards against a livelock and is not a deployment setting.
const takeAttempts = 3

// takeAndPlace runs the §4.6 takeover rounds in tx: each round deletes the
// rows of artifactID that a user-defined layer holds and then places put.
// When the store refuses put because a user-defined layer's row, committed
// after the round's deletion, holds its version, the next round takes that
// row as well. Under SQLite the transaction's first statement is a write, the
// claim's no-op update or else the deletion, so the transaction holds the
// write lock from the start and no other writer
// commits inside it; under Postgres's read committed isolation such a put can
// commit between two statements, which the rounds cover.
//
// Spec: §4.6 (Collisions)
func takeAndPlace(ctx context.Context, tx sqlExec, q takeSQL, tenantID, artifactID string, put *ManifestRecord, place func() error) ([]TakenRow, error) {
	var taken []TakenRow
	for round := 1; ; round++ {
		rows, err := takeRows(ctx, tx, q, tenantID, artifactID)
		if err != nil {
			return nil, err
		}
		taken = append(taken, rows...)
		if put == nil {
			return taken, nil
		}
		err = place()
		if err == nil {
			return taken, nil
		}
		if !errors.Is(err, ErrImmutableViolation) || round == takeAttempts {
			return nil, err
		}
		user, uerr := heldByUserLayer(ctx, tx, q, tenantID, *put)
		if uerr != nil {
			return nil, uerr
		}
		if !user {
			return nil, err
		}
	}
}

// heldByUserLayer reports whether the row that holds put's version belongs to
// a layer whose stored record is user-defined.
func heldByUserLayer(ctx context.Context, tx sqlExec, q takeSQL, tenantID string, put ManifestRecord) (bool, error) {
	var n int
	if err := tx.QueryRowContext(ctx, q.countUserHolder, tenantID, put.ArtifactID, put.Version, tenantID).Scan(&n); err != nil {
		return false, fmt.Errorf("store: read the holder of %s@%s: %w", put.ArtifactID, put.Version, err)
	}
	return n > 0, nil
}

// takeSQL holds the statements of the §4.6 takeover in one SQL dialect. Each
// statement takes the tenant and the artifact ID first; the per-version
// statements take the version third.
type takeSQL struct {
	deleteTaken, deleteEdges, deleteOwnedOverlaps, deleteComputation string
	deleteOutbox, deletePeerOverlaps, countUserHolder                string
	sweep                                                            func(context.Context, sqlExec) error
}

var sqliteTakeSQL = takeSQL{
	// The deletion is the transaction's first statement when the takeover
	// checks no claim, and the claim's no-op update precedes it otherwise;
	// either way SQLite takes the write lock under the busy timeout at once
	// rather than upgrading a read snapshot, which fails with SQLITE_BUSY once
	// another writer committed.
	deleteTaken: `DELETE FROM manifests WHERE tenant_id = ? AND artifact_id = ?
		AND layer IN (SELECT id FROM layer_configs WHERE tenant_id = ? AND user_defined = 1)
		RETURNING layer, version`,
	countUserHolder: `SELECT COUNT(*) FROM manifests WHERE tenant_id = ? AND artifact_id = ? AND version = ?
		AND layer IN (SELECT id FROM layer_configs WHERE tenant_id = ? AND user_defined = 1)`,
	deleteEdges: `DELETE FROM dependencies WHERE tenant_id = ? AND from_artifact = ?
		AND layer IN (SELECT id FROM layer_configs WHERE tenant_id = ? AND user_defined = 1)`,
	deleteOwnedOverlaps: `DELETE FROM semantic_overlap_records WHERE tenant_id = ? AND owner_id = ?`,
	deleteComputation:   `DELETE FROM semantic_overlap_computations WHERE tenant_id = ? AND artifact_id = ?`,
	deleteOutbox:        `DELETE FROM vector_pending WHERE tenant_id = ? AND artifact_id = ? AND version = ?`,
	deletePeerOverlaps:  `DELETE FROM semantic_overlap_records WHERE tenant_id = ? AND peer_id = ? AND peer_version = ?`,
	sweep:               sweepAttestations,
}

var postgresTakeSQL = takeSQL{
	deleteTaken: `DELETE FROM manifests WHERE tenant_id = $1 AND artifact_id = $2
		AND layer IN (SELECT id FROM layer_configs WHERE tenant_id = $3 AND user_defined)
		RETURNING layer, version`,
	countUserHolder: `SELECT COUNT(*) FROM manifests WHERE tenant_id = $1 AND artifact_id = $2 AND version = $3
		AND layer IN (SELECT id FROM layer_configs WHERE tenant_id = $4 AND user_defined)`,
	deleteEdges: `DELETE FROM dependencies WHERE tenant_id = $1 AND from_artifact = $2
		AND layer IN (SELECT id FROM layer_configs WHERE tenant_id = $3 AND user_defined)`,
	deleteOwnedOverlaps: `DELETE FROM semantic_overlap_records WHERE tenant_id = $1 AND owner_id = $2`,
	deleteComputation:   `DELETE FROM semantic_overlap_computations WHERE tenant_id = $1 AND artifact_id = $2`,
	deleteOutbox:        `DELETE FROM public.vector_pending WHERE tenant_id = $1 AND artifact_id = $2 AND version = $3`,
	deletePeerOverlaps:  `DELETE FROM semantic_overlap_records WHERE tenant_id = $1 AND peer_id = $2 AND peer_version = $3`,
	sweep:               pgSweepAttestations,
}

// takeRows deletes, in tx, the rows of artifactID that a user-defined layer
// holds and what the store keeps under them, and returns the deleted rows.
// The user-defined layers are read from the stored layer records in the same
// statement, so a row a racing cycle of such a layer committed is taken too.
func takeRows(ctx context.Context, tx sqlExec, q takeSQL, tenantID, artifactID string) ([]TakenRow, error) {
	rows, err := tx.QueryContext(ctx, q.deleteTaken, tenantID, artifactID, tenantID)
	if err != nil {
		return nil, fmt.Errorf("store: delete the rows of %s: %w", artifactID, err)
	}
	taken, err := scanTakenRows(rows)
	if err != nil {
		return nil, fmt.Errorf("store: read the rows of %s taken: %w", artifactID, err)
	}
	if len(taken) == 0 {
		return nil, nil
	}
	// Spec: §4.6 — the edges go with the user-defined layers' versions; the
	// admin-defined layer's own edges for the ID stay.
	if _, err := tx.ExecContext(ctx, q.deleteEdges, tenantID, artifactID, tenantID); err != nil {
		return nil, fmt.Errorf("store: delete what %s keeps: %w", artifactID, err)
	}
	for _, stmt := range []string{q.deleteOwnedOverlaps, q.deleteComputation} {
		if _, err := tx.ExecContext(ctx, stmt, tenantID, artifactID); err != nil {
			return nil, fmt.Errorf("store: delete what %s keeps: %w", artifactID, err)
		}
	}
	for _, v := range takenVersions(taken) {
		for _, stmt := range []string{q.deleteOutbox, q.deletePeerOverlaps} {
			if _, err := tx.ExecContext(ctx, stmt, tenantID, artifactID, v); err != nil {
				return nil, fmt.Errorf("store: delete what %s@%s keeps: %w", artifactID, v, err)
			}
		}
	}
	if err := q.sweep(ctx, tx); err != nil {
		return nil, err
	}
	return taken, nil
}

// scanTakenRows reads the (layer, version) rows of a takeover's deletion and
// closes rows. It reads every row before any other statement of the
// transaction runs, because SQLite keeps the statement open until then.
func scanTakenRows(rows *sql.Rows) ([]TakenRow, error) {
	defer func() { _ = rows.Close() }()
	var taken []TakenRow
	for rows.Next() {
		var r TakenRow
		if err := rows.Scan(&r.Layer, &r.Version); err != nil {
			return nil, err
		}
		taken = append(taken, r)
	}
	return taken, rows.Err()
}

// lockArtifactIDs takes, in tx, the Postgres transaction-scoped advisory lock
// of each (tenant, artifact ID), in the order given, which callers keep
// sorted. The §4.6 takeover and the §4.7.11 link write take it first, so they
// serialize on the ID whatever rows each then touches. Two IDs whose keys
// hash alike only wait for each other.
func lockArtifactIDs(ctx context.Context, tx sqlExec, tenantID string, ids ...string) error {
	for _, id := range ids {
		if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, tenantID+"|"+id); err != nil {
			return fmt.Errorf("store: lock %s: %w", id, err)
		}
	}
	return nil
}
